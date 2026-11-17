package wisp

import (
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// Stream is one TCP or UDP stream. A TCP stream reads as a byte stream; a UDP stream returns
// one datagram to each Read and sends one for each Write.
type Stream struct {
	client   *Client
	id       uint32
	datagram bool
	remote   net.Addr

	mu      sync.Mutex
	queue   [][]byte
	credit  uint32
	err     error
	changed chan struct{} // closed and replaced whenever the queue, the credit or err changes
	opened  chan struct{}
	isOpen  bool
	ended   chan struct{}

	readDeadline  deadline
	writeDeadline deadline
	writing       sync.Mutex
}

// newStream prepares a stream before its id is known.
func newStream(client *Client, datagram bool, host string, port int) *Stream {
	stream := &Stream{
		client:   client,
		datagram: datagram,
		credit:   client.credit,
		changed:  make(chan struct{}),
		opened:   make(chan struct{}),
		ended:    make(chan struct{}),
	}
	// The server resolves names, so a name has no address here; an address literal keeps its own.
	ip := net.ParseIP(host)
	if datagram {
		stream.remote = &net.UDPAddr{IP: ip, Port: port}
	} else {
		stream.remote = &net.TCPAddr{IP: ip, Port: port}
	}
	stream.readDeadline.init()
	stream.writeDeadline.init()
	return stream
}

// wake releases everything waiting on the stream's state; the caller holds mu.
func (stream *Stream) wake() {
	close(stream.changed)
	stream.changed = make(chan struct{})
}

// receive queues bytes the server sent for this stream.
func (stream *Stream) receive(payload []byte) {
	stream.mu.Lock()
	if stream.datagram && len(stream.queue) >= udpQueue {
		stream.queue = stream.queue[1:]
	}
	stream.queue = append(stream.queue, payload)
	stream.wake()
	stream.mu.Unlock()
}

// grant records a CONTINUE: the stream is open, and may send that many more packets.
func (stream *Stream) grant(credit uint32) {
	stream.mu.Lock()
	stream.credit = credit
	if !stream.isOpen {
		stream.isOpen = true
		trace("stream %d: open", stream.id)
		close(stream.opened)
	}
	stream.wake()
	stream.mu.Unlock()
}

// end closes the stream with the error its readers and writers will see.
func (stream *Stream) end(err error) {
	stream.mu.Lock()
	if stream.err == nil {
		stream.err = err
		close(stream.ended)
		stream.wake()
	}
	stream.mu.Unlock()
}

// failure is why the stream ended.
func (stream *Stream) failure() error {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	return stream.err
}

// Read returns queued bytes, waiting for some unless the stream has ended.
func (stream *Stream) Read(buffer []byte) (int, error) {
	for {
		stream.mu.Lock()
		if len(stream.queue) > 0 {
			head := stream.queue[0]
			count := copy(buffer, head)
			// What a datagram does not fit is lost, as it is on a socket.
			if stream.datagram || count == len(head) {
				stream.queue = stream.queue[1:]
			} else {
				stream.queue[0] = head[count:]
			}
			stream.mu.Unlock()
			return count, nil
		}
		if err := stream.err; err != nil {
			stream.mu.Unlock()
			if closed, ok := err.(*CloseError); ok && closed.Reason == reasonVoluntary && !stream.datagram {
				return 0, io.EOF
			}
			return 0, err
		}
		changed := stream.changed
		stream.mu.Unlock()
		select {
		case <-changed:
		case <-stream.readDeadline.wait():
			return 0, os.ErrDeadlineExceeded
		}
	}
}

// Write sends bytes in order, waiting for credit on a TCP stream.
func (stream *Stream) Write(data []byte) (int, error) {
	stream.writing.Lock()
	defer stream.writing.Unlock()
	if stream.datagram {
		if err := stream.failure(); err != nil {
			return 0, err
		}
		trace("stream %d: sent %d bytes", stream.id, len(data))
		if err := stream.client.link.Write(packet(packetData, stream.id, data)); err != nil {
			return 0, err
		}
		return len(data), nil
	}
	written := 0
	for len(data) > 0 {
		if err := stream.spend(); err != nil {
			return written, err
		}
		chunk := data[:min(len(data), tcpChunkBytes)]
		if err := stream.client.link.Write(packet(packetData, stream.id, chunk)); err != nil {
			return written, err
		}
		written += len(chunk)
		data = data[len(chunk):]
	}
	return written, nil
}

// spend takes one credit, waiting for the server's next CONTINUE when none is left.
func (stream *Stream) spend() error {
	for {
		stream.mu.Lock()
		if err := stream.err; err != nil {
			stream.mu.Unlock()
			return err
		}
		if stream.credit > 0 {
			stream.credit--
			stream.mu.Unlock()
			return nil
		}
		changed := stream.changed
		stream.mu.Unlock()
		select {
		case <-changed:
		case <-stream.writeDeadline.wait():
			return os.ErrDeadlineExceeded
		}
	}
}

// Close tells the server the stream is finished and releases its waiters.
func (stream *Stream) Close() error {
	stream.mu.Lock()
	already := stream.err != nil
	stream.mu.Unlock()
	if already {
		return nil
	}
	stream.client.forget(stream.id)
	stream.end(net.ErrClosed)
	return stream.client.link.Write(packet(packetClose, stream.id, []byte{reasonVoluntary}))
}

// LocalAddr is an unspecified address of the stream's kind: the socket is the server's.
func (stream *Stream) LocalAddr() net.Addr {
	if stream.datagram {
		return &net.UDPAddr{}
	}
	return &net.TCPAddr{}
}

// RemoteAddr is the destination, with its address when the caller dialed one.
func (stream *Stream) RemoteAddr() net.Addr { return stream.remote }

// SetDeadline sets both deadlines.
func (stream *Stream) SetDeadline(at time.Time) error {
	stream.readDeadline.set(at)
	stream.writeDeadline.set(at)
	return nil
}

// SetReadDeadline bounds reads in progress and to come.
func (stream *Stream) SetReadDeadline(at time.Time) error {
	stream.readDeadline.set(at)
	return nil
}

// SetWriteDeadline bounds writes waiting for credit, in progress and to come.
func (stream *Stream) SetWriteDeadline(at time.Time) error {
	stream.writeDeadline.set(at)
	return nil
}

// deadline is a settable deadline whose channel closes when it passes.
type deadline struct {
	mu     sync.Mutex
	timer  *time.Timer
	cancel chan struct{}
}

func (d *deadline) init() { d.cancel = make(chan struct{}) }

// set moves the deadline; the zero time removes it.
func (d *deadline) set(at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil && !d.timer.Stop() {
		// The timer fired, so its close has happened or is about to; start from a fresh channel.
		<-d.cancel
	}
	d.timer = nil
	select {
	case <-d.cancel:
		d.cancel = make(chan struct{})
	default:
	}
	if at.IsZero() {
		return
	}
	if remaining := time.Until(at); remaining > 0 {
		cancel := d.cancel
		d.timer = time.AfterFunc(remaining, func() { close(cancel) })
		return
	}
	close(d.cancel)
}

// wait is closed once the deadline has passed.
func (d *deadline) wait() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cancel
}
