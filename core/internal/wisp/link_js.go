//go:build js

package wisp

import (
	"context"
	"errors"
	"sync"
	"syscall/js"
)

// socketLink is a browser WebSocket. Its handlers run on the event loop, so they only queue;
// readers wait on the queue from their own goroutines.
type socketLink struct {
	socket js.Value
	funcs  []js.Func

	mu      sync.Mutex
	queue   [][]byte
	err     error
	changed chan struct{}
	opened  chan struct{}
}

// OpenWebSocket connects to a Wisp endpoint, offering Wisp v2.
func OpenWebSocket(ctx context.Context, url string) (Link, error) {
	link := &socketLink{changed: make(chan struct{}), opened: make(chan struct{})}
	var socket js.Value
	if err := try(func() { socket = js.Global().Get("WebSocket").New(url, Subprotocol) }); err != nil {
		return nil, err
	}
	link.socket = socket
	socket.Set("binaryType", "arraybuffer")
	link.on("open", func(js.Value) { close(link.opened) })
	link.on("message", func(event js.Value) {
		data := event.Get("data")
		if !data.InstanceOf(js.Global().Get("ArrayBuffer")) {
			return
		}
		view := js.Global().Get("Uint8Array").New(data)
		message := make([]byte, view.Get("byteLength").Int())
		js.CopyBytesToGo(message, view)
		link.mu.Lock()
		link.queue = append(link.queue, message)
		link.wake()
		link.mu.Unlock()
	})
	link.on("close", func(js.Value) { link.fail(errors.New("wisp: socket closed")) })
	link.on("error", func(js.Value) { link.fail(errors.New("wisp: socket failed")) })
	select {
	case <-link.opened:
		return link, nil
	case <-link.ended():
		link.release()
		return nil, link.failure()
	case <-ctx.Done():
		_ = link.Close()
		return nil, ctx.Err()
	}
}

// try runs a browser call that throws, such as a constructor refused by the page's policy.
func try(call func()) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = errors.New("wisp: the browser refused the socket")
		}
	}()
	call()
	return nil
}

// on registers one event handler and keeps it to release later.
func (link *socketLink) on(event string, handle func(js.Value)) {
	callback := js.FuncOf(func(_ js.Value, args []js.Value) any {
		handle(args[0])
		return nil
	})
	link.funcs = append(link.funcs, callback)
	link.socket.Set("on"+event, callback)
}

// wake releases waiting readers; the caller holds mu.
func (link *socketLink) wake() {
	close(link.changed)
	link.changed = make(chan struct{})
}

// fail records the first reason the socket stopped.
func (link *socketLink) fail(err error) {
	link.mu.Lock()
	if link.err == nil {
		link.err = err
		link.wake()
	}
	link.mu.Unlock()
}

func (link *socketLink) failure() error {
	link.mu.Lock()
	defer link.mu.Unlock()
	return link.err
}

// ended is closed once the socket has stopped; it is checked again after every wake.
func (link *socketLink) ended() <-chan struct{} {
	link.mu.Lock()
	defer link.mu.Unlock()
	if link.err != nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return link.changed
}

// Read returns the next message, delivering what arrived before the socket stopped first.
func (link *socketLink) Read(ctx context.Context) ([]byte, error) {
	for {
		link.mu.Lock()
		if len(link.queue) > 0 {
			message := link.queue[0]
			link.queue = link.queue[1:]
			link.mu.Unlock()
			return message, nil
		}
		if err := link.err; err != nil {
			link.mu.Unlock()
			return nil, err
		}
		changed := link.changed
		link.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Write sends one binary message.
func (link *socketLink) Write(message []byte) error {
	if err := link.failure(); err != nil {
		return err
	}
	view := js.Global().Get("Uint8Array").New(len(message))
	js.CopyBytesToJS(view, message)
	return try(func() { link.socket.Call("send", view) })
}

// Close closes the socket and frees its handlers.
func (link *socketLink) Close() error {
	link.fail(errors.New("wisp: socket closed"))
	_ = try(func() { link.socket.Call("close") })
	link.release()
	return nil
}

// release detaches the handlers so the browser can no longer call into freed functions.
func (link *socketLink) release() {
	for _, name := range []string{"onopen", "onmessage", "onclose", "onerror"} {
		link.socket.Set(name, js.Null())
	}
	for _, callback := range link.funcs {
		callback.Release()
	}
	link.funcs = nil
}
