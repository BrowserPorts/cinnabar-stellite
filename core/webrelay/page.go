package webrelay

import (
	"context"
	"net"
	"net/netip"
	"time"

	"github.com/hashimthearab/rust-mcbe/core/internal/bridgecontract"
)

// pageClient is the one peer a relay inside a page serves: the page itself.
var pageClient = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// ServeStream serves one channel of the relay protocol on a stream that is already connected,
// as the WebSocket fallback serves one on a socket. It is how the core runs with no relay
// behind it: built into the page, it is handed the page's own streams, so the client speaks the
// same Hello, account and play framing to it that it would speak to a relay across the network.
// channel is the channel the caller opened the stream for, and the peer's Hello must name it.
// It returns when the channel ends, and closes conn.
func (relay *Relay) ServeStream(ctx context.Context, conn net.Conn, channel, userAgent string) {
	defer conn.Close()
	release, err := relay.admit(pageClient, time.Now())
	if err != nil {
		return
	}
	defer release()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopRelay := context.AfterFunc(relay.ctx, cancel)
	defer stopRelay()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()
	request, err := readHello(conn, channel)
	if err != nil {
		return
	}
	if channel == bridgecontract.RelayChannelPlay {
		relay.runPlay(ctx, conn, pageClient, nil, request)
		return
	}
	controller, detach, err := relay.openControl(pageClient, request.Resume, time.Now(), request.browserUserAgent(userAgent), request.AppleMobile)
	if err != nil {
		_ = writeJSON(ctx, conn, controlEvent{Type: bridgecontract.RelayEventError, Error: refusal(err)})
		return
	}
	defer func() { detach(time.Now()) }()
	stopController := context.AfterFunc(controller.ctx, cancel)
	defer stopController()
	relay.runControl(ctx, conn, pageClient, controller)
}
