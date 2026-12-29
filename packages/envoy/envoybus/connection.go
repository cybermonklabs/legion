package envoybus

import (
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

// Publisher owns one of Dispatch's connections to the hub and the named operations it carries.
type Publisher struct {
	client *bus.Client
}

// PublisherClocks sets the clocks of a publication window and of its acknowledgements, and the
// period of a stream keeper. A nil clock keeps the wall clock, and a zero KeepPeriod the default.
// No Publisher owns the notification stream, so none runs a keeper; a test sets a short KeepPeriod
// so that a connection that came to own the stream shows it at once.
type PublisherClocks struct {
	Window          clock.Clock
	Acknowledgement clock.Clock
	KeepPeriod      time.Duration
}

// ConnectPublisher opens a server's connection in the background using the credentials in
// environment, as ConnectRooms does, and does not wait for the hub. An empty inboxPrefix keeps
// nats.go's own reply inboxes.
func ConnectPublisher(name string, urls []string, environment func(string) (string, bool), inboxPrefix string, clocks PublisherClocks) (*Publisher, error) {
	options := append(connectOptions(name, environment), bus.WithInboxPrefix(inboxPrefix))
	if clocks.Window != nil {
		options = append(options, bus.WithWindowClock(clocks.Window))
	}
	if clocks.Acknowledgement != nil {
		options = append(options, bus.WithPublishAcknowledgementClock(clocks.Acknowledgement))
	}
	if clocks.KeepPeriod > 0 {
		options = append(options, bus.WithKeepInterval(clocks.KeepPeriod))
	}
	client, err := bus.Connect(urls, options...)
	if err != nil {
		return nil, err
	}
	return &Publisher{client: client}, nil
}
