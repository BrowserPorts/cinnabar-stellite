// Package wisp opens TCP and UDP streams through a wisp-rust server over one WebSocket.
//
// It speaks Wisp v2 as wisp-rust's WebSocket transport does. The server opens with INFO, the
// client answers with the extensions it wants, and the server sends the first CONTINUE:
//
//	[type:u8][stream:u32 LE][payload]
//
//	CONNECT  0x01  [kind:u8][port:u16 LE][hostname]
//	DATA     0x02  [bytes]
//	CONTINUE 0x03  [credit:u32 LE]
//	CLOSE    0x04  [reason:u8]
//	INFO     0x05  [major:u8][minor:u8] ([id:u8][len:u32 LE][payload])*
//
// UDP streams exist only once the UDP extension is agreed, which a server gives to a client
// that offered the wisp-v2 subprotocol. Each UDP DATA packet is one datagram and takes no
// credit. A TCP stream spends one credit per DATA packet and waits at zero for the stream's
// next CONTINUE. With open confirmation agreed, the server also sends a CONTINUE as soon as the
// destination has answered, so a dial fails where the connection did, not on the first read.
package wisp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
)

// Subprotocol is the WebSocket subprotocol a client offers to be given Wisp v2.
const Subprotocol = "wisp-v2"

const (
	packetConnect  = 0x01
	packetData     = 0x02
	packetContinue = 0x03
	packetClose    = 0x04
	packetInfo     = 0x05

	streamTCP = 0x01
	streamUDP = 0x02

	extensionUDP              = 0x01
	extensionOpenConfirmation = 0x05

	reasonVoluntary = 0x02
	// ReasonBlocked is the close reason of a destination the server's policy does not allow.
	ReasonBlocked = 0x48

	headerBytes = 5
	// tcpChunkBytes keeps one DATA packet well inside the server's binary frame limit.
	tcpChunkBytes = 32 << 10
	// udpQueue is how many datagrams a stream holds for a reader before the oldest is dropped,
	// as a socket buffer would drop them.
	udpQueue = 1024
)

// Trace, when set, is told of every stream opened and every packet a stream sends or receives,
// for following a connection that will not come up. It is called from many goroutines.
var Trace func(format string, args ...any)

// trace reports one event to Trace.
func trace(format string, args ...any) {
	if report := Trace; report != nil {
		report(format, args...)
	}
}

// ErrNoUDP reports a server that did not agree to carry UDP streams.
var ErrNoUDP = errors.New("wisp: server does not carry UDP streams")

// CloseError is the reason a server gave for refusing or ending a stream.
type CloseError struct{ Reason byte }

func (err *CloseError) Error() string {
	switch err.Reason {
	case 0x02:
		return "wisp: stream closed"
	case 0x03:
		return "wisp: network error"
	case 0x42:
		return "wisp: host unreachable"
	case 0x43:
		return "wisp: no response from host"
	case 0x44:
		return "wisp: connection refused"
	case 0x47:
		return "wisp: transfer timed out"
	case 0x48:
		return "wisp: destination blocked by the server"
	case 0x49:
		return "wisp: throttled by the server"
	}
	return fmt.Sprintf("wisp: stream closed (0x%02x)", err.Reason)
}

// Link is one WebSocket carrying binary messages. Read returns whole messages in order.
type Link interface {
	Read(ctx context.Context) ([]byte, error)
	Write(message []byte) error
	Close() error
}

// Client is one Wisp conversation and the streams open on it.
type Client struct {
	link Link
	udp  bool
	// confirm is whether the server reports each stream's open with a CONTINUE.
	confirm bool
	credit  uint32

	mu      sync.Mutex
	streams map[uint32]*Stream
	next    uint32
	err     error
	done    chan struct{}
}

// Handshake completes the v2 exchange on a freshly opened link and starts reading it.
func Handshake(ctx context.Context, link Link) (*Client, error) {
	client := &Client{link: link, streams: map[uint32]*Stream{}, next: 1, done: make(chan struct{})}
	first, err := link.Read(ctx)
	if err != nil {
		return nil, err
	}
	kind, stream, payload, err := split(first)
	if err != nil {
		return nil, err
	}
	if kind == packetInfo {
		if stream != 0 || len(payload) < 2 || payload[0] != 2 {
			return nil, errors.New("wisp: unsupported server version")
		}
		offered, err := extensions(payload[2:])
		if err != nil {
			return nil, err
		}
		reply := []byte{packetInfo, 0, 0, 0, 0, 2, 0}
		for _, id := range []byte{extensionUDP, extensionOpenConfirmation} {
			if offered[id] {
				reply = append(reply, id, 0, 0, 0, 0)
			}
		}
		client.udp, client.confirm = offered[extensionUDP], offered[extensionOpenConfirmation]
		if err := link.Write(reply); err != nil {
			return nil, err
		}
		if first, err = link.Read(ctx); err != nil {
			return nil, err
		}
		if kind, stream, payload, err = split(first); err != nil {
			return nil, err
		}
	}
	if kind != packetContinue || stream != 0 || len(payload) < 4 {
		return nil, errors.New("wisp: server did not open the conversation")
	}
	client.credit = binary.LittleEndian.Uint32(payload)
	go client.read()
	return client, nil
}

// split separates a packet's header from its payload.
func split(packet []byte) (kind byte, stream uint32, payload []byte, err error) {
	if len(packet) < headerBytes {
		return 0, 0, nil, errors.New("wisp: short packet")
	}
	return packet[0], binary.LittleEndian.Uint32(packet[1:]), packet[headerBytes:], nil
}

// extensions lists the extension ids an INFO payload names.
func extensions(payload []byte) (map[byte]bool, error) {
	offered := map[byte]bool{}
	for len(payload) > 0 {
		if len(payload) < 5 {
			return nil, errors.New("wisp: malformed extension list")
		}
		size := binary.LittleEndian.Uint32(payload[1:])
		if uint64(size) > uint64(len(payload)-5) {
			return nil, errors.New("wisp: malformed extension list")
		}
		offered[payload[0]] = true
		payload = payload[5+size:]
	}
	return offered, nil
}

// packet builds one packet around payload.
func packet(kind byte, stream uint32, payload []byte) []byte {
	out := make([]byte, headerBytes+len(payload))
	out[0] = kind
	binary.LittleEndian.PutUint32(out[1:], stream)
	copy(out[headerBytes:], payload)
	return out
}

// read hands every packet to its stream until the link ends, then ends every stream.
func (client *Client) read() {
	var failure error
	for {
		message, err := client.link.Read(context.Background())
		if err != nil {
			failure = err
			break
		}
		kind, id, payload, err := split(message)
		if err != nil {
			failure = err
			break
		}
		client.mu.Lock()
		stream := client.streams[id]
		client.mu.Unlock()
		if stream == nil {
			continue
		}
		switch kind {
		case packetData:
			trace("stream %d: received %d bytes", id, len(payload))
			stream.receive(payload)
		case packetContinue:
			if len(payload) >= 4 {
				stream.grant(binary.LittleEndian.Uint32(payload))
			}
		case packetClose:
			reason := byte(0x01)
			if len(payload) > 0 {
				reason = payload[0]
			}
			trace("stream %d: closed by the server, reason 0x%02x", id, reason)
			client.forget(id)
			stream.end(&CloseError{Reason: reason})
		}
	}
	client.fail(failure)
}

// fail ends the conversation and every stream on it with one error.
func (client *Client) fail(err error) {
	client.mu.Lock()
	if client.err != nil {
		client.mu.Unlock()
		return
	}
	client.err = fmt.Errorf("wisp: connection lost: %w", err)
	streams := client.streams
	client.streams = map[uint32]*Stream{}
	close(client.done)
	client.mu.Unlock()
	_ = client.link.Close()
	for _, stream := range streams {
		stream.end(client.err)
	}
}

// Close ends the conversation and every stream on it.
func (client *Client) Close() error {
	client.fail(net.ErrClosed)
	return nil
}

// Done is closed once the conversation has ended.
func (client *Client) Done() <-chan struct{} { return client.done }

// forget drops a stream the server or the caller has closed.
func (client *Client) forget(id uint32) {
	client.mu.Lock()
	delete(client.streams, id)
	client.mu.Unlock()
}

// DialContext opens a stream to address. network names TCP or UDP as net.Dial does.
func (client *Client) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	kind := byte(streamTCP)
	switch {
	case strings.HasPrefix(network, "udp"):
		if !client.udp {
			return nil, ErrNoUDP
		}
		kind = streamUDP
	case !strings.HasPrefix(network, "tcp"):
		return nil, net.UnknownNetworkError(network)
	}
	host, service, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(service, 10, 16)
	if err != nil || port == 0 || host == "" || len(host) > 255 {
		return nil, &net.AddrError{Err: "invalid address", Addr: address}
	}
	stream := newStream(client, kind == streamUDP, host, int(port))
	client.mu.Lock()
	if client.err != nil {
		client.mu.Unlock()
		return nil, client.err
	}
	stream.id = client.next
	client.next++
	client.streams[stream.id] = stream
	client.mu.Unlock()

	connect := make([]byte, 3+len(host))
	connect[0] = kind
	binary.LittleEndian.PutUint16(connect[1:], uint16(port))
	copy(connect[3:], host)
	trace("stream %d: connect %s %s", stream.id, network, address)
	if err := client.link.Write(packet(packetConnect, stream.id, connect)); err != nil {
		client.forget(stream.id)
		return nil, err
	}
	// A UDP open is always answered, and a TCP open is when confirmation was agreed.
	if kind == streamTCP && !client.confirm {
		return stream, nil
	}
	select {
	case <-stream.opened:
		return stream, nil
	case <-stream.ended:
		return nil, stream.failure()
	case <-ctx.Done():
		_ = stream.Close()
		return nil, ctx.Err()
	}
}
