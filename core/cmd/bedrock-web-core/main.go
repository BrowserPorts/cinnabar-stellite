//go:build js

//go:debug x509usefallbackroots=1

// Command bedrock-web-core is the core built into the page, with no relay behind it.
//
// The native client talks to the core over a local socket, and a browser client talks to a
// relay that runs the core for it. This build runs the same relay code inside the page: it
// serves the relay's control and play channels on streams the page hands it, signs in to
// Microsoft from the page, and joins servers from the page. Every socket it opens is a Wisp
// stream: RakNet rides UDP streams, and HTTPS rides TCP streams under Go's own TLS, so the
// Wisp server carries the account's traffic as ciphertext and holds none of its credentials.
//
// It runs in a worker, started by web/stellite/core-worker.js, which owns the page's side:
//
//	self.cinnabarCore = {
//	  wisp,              the Wisp endpoint, a ws: or wss: URL
//	  userAgent,
//	  trace,             whether to log every Wisp stream's packets to the console
//	  deliver(id, bytes) bytes the core wrote to stream id
//	  ended(id)          the core finished stream id
//	  refused(reason)    the Wisp server would not open a game connection: "no-udp" when it
//	                     carries no UDP streams, "blocked" when it bars the address or port
//	  ready()            the functions below are installed
//	  open(id, channel)  the page opened a "control" or "play" stream
//	  send(id, bytes)    bytes the page wrote to stream id
//	  close(id)          the page closed stream id
//	  taken(id)          the client consumed one delivery from stream id
//	}
//
// The client reads a stream in its own time and holds only a few deliveries waiting, so each
// stream delivers within a window and the core's writes wait on what the client has taken.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"syscall/js"
	"time"

	"github.com/hashimthearab/rust-mcbe/core/internal/corelog"
	"github.com/hashimthearab/rust-mcbe/core/internal/wisp"
	"github.com/hashimthearab/rust-mcbe/core/webrelay"

	// A page has no system certificate store, so the roots are compiled in.
	_ "golang.org/x/crypto/x509roots/fallback"
)

func main() {
	// Cap Go's soft memory limit on browser Wasm without lowering GOGC below default
	// so single-threaded Wasm avoids GC thrashing during RakNet and TLS traffic.
	debug.SetMemoryLimit(160 << 20)
	page := js.Global().Get("cinnabarCore")
	logger := corelog.New(console{}, "bedrock-web-core", slog.LevelInfo)
	slog.SetDefault(logger)
	endpoint := page.Get("wisp").String()
	if page.Get("trace").Truthy() {
		started := time.Now()
		wisp.Trace = func(format string, args ...any) {
			js.Global().Get("console").Call("log", fmt.Sprintf("wisp %6dms ", time.Since(started).Milliseconds())+fmt.Sprintf(format, args...))
		}
	}
	dialer := &wisp.Dialer{Open: func(ctx context.Context) (wisp.Link, error) {
		return wisp.OpenWebSocket(ctx, endpoint)
	}}
	// Go's HTTP client would otherwise use the browser's fetch, which the sign-in services
	// refuse a page. A transport with a dialer keeps to Go's own HTTP and TLS, over Wisp.
	http.DefaultTransport = &http.Transport{
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   20 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	relay := webrelay.New(webrelay.Config{Logger: logger, Dialer: gameDialer{dialer, page}, Page: true})
	ctx := context.Background()
	go relay.Run(ctx)

	streams := &streams{page: page, open: map[int]*stream{}}
	userAgent := page.Get("userAgent").String()
	page.Set("open", js.FuncOf(func(_ js.Value, args []js.Value) any {
		id, channel := args[0].Int(), args[1].String()
		near, far := net.Pipe()
		opened := streams.add(id, near)
		go relay.ServeStream(ctx, far, channel, userAgent)
		go opened.deliver()
		go opened.accept()
		return nil
	}))
	page.Set("send", js.FuncOf(func(_ js.Value, args []js.Value) any {
		bytes := make([]byte, args[1].Get("byteLength").Int())
		js.CopyBytesToGo(bytes, args[1])
		streams.send(args[0].Int(), bytes)
		return nil
	}))
	page.Set("close", js.FuncOf(func(_ js.Value, args []js.Value) any {
		streams.close(args[0].Int())
		return nil
	}))
	page.Set("taken", js.FuncOf(func(_ js.Value, args []js.Value) any {
		if found := streams.find(args[0].Int()); found != nil {
			select {
			case found.window <- struct{}{}:
			default:
			}
		}
		return nil
	}))
	page.Call("ready")
	select {}
}

// gameDialer tells the page when the Wisp server itself is why a game connection cannot open.
// The session reports every failed join alike, and this one is the player's to fix, by choosing
// a Wisp server that carries Bedrock's UDP.
type gameDialer struct {
	*wisp.Dialer
	page js.Value
}

func (dialer gameDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := dialer.Dialer.DialContext(ctx, network, address)
	if err != nil && strings.HasPrefix(network, "udp") {
		var closed *wisp.CloseError
		switch {
		case errors.Is(err, wisp.ErrNoUDP):
			dialer.page.Call("refused", "no-udp")
		case errors.As(err, &closed) && closed.Reason == wisp.ReasonBlocked:
			dialer.page.Call("refused", "blocked")
		}
	}
	return conn, err
}

// console writes log lines to the browser console.
type console struct{}

func (console) Write(line []byte) (int, error) {
	js.Global().Get("console").Call("log", string(line))
	return len(line), nil
}

// streams is every stream the page has open on the core.
type streams struct {
	page js.Value
	mu   sync.Mutex
	open map[int]*stream
}

// stream joins one page stream to the relay. The page's handlers run on the event loop and may
// not wait, so what the page sends is queued for a goroutine to write.
type stream struct {
	owner   *streams
	id      int
	conn    net.Conn
	mu      sync.Mutex
	pending [][]byte
	wake    chan struct{}
	// window holds one token for each delivery the client may still be given.
	window chan struct{}
	done   chan struct{}
	closed bool
}

// deliveryWindow is how many deliveries a stream may have waiting on the client, half of what
// the client will hold before it gives the stream up.
const deliveryWindow = 8

func (all *streams) add(id int, conn net.Conn) *stream {
	opened := &stream{owner: all, id: id, conn: conn, wake: make(chan struct{}, 1),
		window: make(chan struct{}, deliveryWindow), done: make(chan struct{})}
	for range deliveryWindow {
		opened.window <- struct{}{}
	}
	all.mu.Lock()
	all.open[id] = opened
	all.mu.Unlock()
	return opened
}

func (all *streams) find(id int) *stream {
	all.mu.Lock()
	defer all.mu.Unlock()
	return all.open[id]
}

func (all *streams) send(id int, bytes []byte) {
	if found := all.find(id); found != nil {
		found.mu.Lock()
		found.pending = append(found.pending, bytes)
		found.mu.Unlock()
		found.signal()
	}
}

func (all *streams) close(id int) {
	if found := all.find(id); found != nil {
		found.finish(false)
	}
}

func (s *stream) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// accept writes what the page sent into the relay, in order.
func (s *stream) accept() {
	for range s.wake {
		for {
			s.mu.Lock()
			if s.closed || len(s.pending) == 0 {
				closed := s.closed
				s.mu.Unlock()
				if closed {
					return
				}
				break
			}
			next := s.pending[0]
			s.pending = s.pending[1:]
			s.mu.Unlock()
			if _, err := s.conn.Write(next); err != nil {
				s.finish(true)
				return
			}
		}
	}
}

// deliver hands what the relay wrote to the page until the relay ends the stream.
func (s *stream) deliver() {
	buffer := make([]byte, 64<<10)
	for {
		count, err := s.conn.Read(buffer)
		if count > 0 {
			select {
			case <-s.window:
			case <-s.done:
				return
			}
			view := js.Global().Get("Uint8Array").New(count)
			js.CopyBytesToJS(view, buffer[:count])
			s.owner.page.Call("deliver", s.id, view)
		}
		if err != nil {
			s.finish(true)
			return
		}
	}
}

// finish closes the stream once, telling the page when the core ended it.
func (s *stream) finish(tell bool) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.pending = nil
	close(s.done)
	s.mu.Unlock()
	s.owner.mu.Lock()
	delete(s.owner.open, s.id)
	s.owner.mu.Unlock()
	_ = s.conn.Close()
	s.signal()
	if tell {
		s.owner.page.Call("ended", s.id)
	}
}
