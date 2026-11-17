package wisp

import (
	"context"
	"net"
	"sync"
)

// Dialer opens streams on one Wisp conversation, and opens a new conversation when the last
// one has been lost. It is a net.Dialer's DialContext for everything the core sends: RakNet
// over UDP streams, and HTTPS, which Go's own TLS runs over TCP streams, so the server carries
// ciphertext only.
type Dialer struct {
	// Open connects the WebSocket of a new conversation.
	Open func(ctx context.Context) (Link, error)

	mu     sync.Mutex
	client *Client
}

// DialContext opens a TCP or UDP stream to address.
func (dialer *Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	client, err := dialer.conversation(ctx)
	if err != nil {
		return nil, err
	}
	return client.DialContext(ctx, network, address)
}

// conversation returns the live conversation, opening one if there is none.
func (dialer *Dialer) conversation(ctx context.Context) (*Client, error) {
	dialer.mu.Lock()
	defer dialer.mu.Unlock()
	if dialer.client != nil {
		select {
		case <-dialer.client.Done():
			dialer.client = nil
		default:
			return dialer.client, nil
		}
	}
	link, err := dialer.Open(ctx)
	if err != nil {
		return nil, err
	}
	client, err := Handshake(ctx, link)
	if err != nil {
		_ = link.Close()
		return nil, err
	}
	dialer.client = client
	return client, nil
}

// Close ends the conversation; a later dial opens another.
func (dialer *Dialer) Close() error {
	dialer.mu.Lock()
	client := dialer.client
	dialer.client = nil
	dialer.mu.Unlock()
	if client != nil {
		return client.Close()
	}
	return nil
}
