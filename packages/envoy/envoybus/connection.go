package envoybus

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

// Publisher stores messages in the notification stream for Dispatch, on a connection of its own.
type Publisher struct {
	client *bus.Client
}

// PublisherClocks sets the clocks of a publication window and of its acknowledgements, and the period
// of a stream keeper. A nil clock keeps the wall clock, and a zero KeepPeriod the default. No Publisher
// owns the stream, so none runs a keeper, and a short KeepPeriod shows a test at once one that does.
type PublisherClocks struct {
	Window          clock.Clock
	Acknowledgement clock.Clock
	KeepPeriod      time.Duration
}

// ConnectPublisher connects in the background, with the credentials in environment or WithCredential's. The stream's
// acknowledgements arrive under inboxPrefix (natsgrant.DispatchPublisherReplyPrefix). It refuses an empty
// one: under nats.go's own _INBOX. each grant that publishes there can acknowledge a message that no
// stream holds.
func ConnectPublisher(name string, urls []string, environment func(string) (string, bool), inboxPrefix string, clocks PublisherClocks, connect ...ConnectOption) (*Publisher, error) {
	if !bus.ConcreteSubject(inboxPrefix) {
		return nil, fmt.Errorf("reply prefix %q refused: the stream's acknowledgements need Dispatch's own", inboxPrefix)
	}
	options := append(connectOptions(name, environment), bus.WithInboxPrefix(inboxPrefix))
	credential, err := credentialOf(connect)
	if err != nil {
		return nil, err
	}
	if credential != nil {
		options = append(options, credential)
	}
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
