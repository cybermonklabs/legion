package envoybus

import (
	"context"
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
	options := []bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(environment), bus.WithInboxPrefix(inboxPrefix),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection()}
	if clocks.Window != nil {
		options = append(options, bus.WithWindowClock(clocks.Window))
	}
	if clocks.Acknowledgement != nil {
		options = append(options, bus.WithPublishAcknowledgementClock(clocks.Acknowledgement))
	}
	if clocks.KeepPeriod > 0 {
		options = append(options, bus.WithKeepInterval(clocks.KeepPeriod))
	}
	return connectPublisher(urls, options...)
}

// ConnectCommand opens a command's connection and answers the error of a hub it cannot reach, so
// the command ends rather than waiting for one.
func ConnectCommand(name string, urls []string, environment func(string) (string, bool), inboxPrefix string) (*Publisher, error) {
	return connectPublisher(urls, bus.WithName(name), bus.WithEnvironment(environment), bus.WithInboxPrefix(inboxPrefix))
}

// IntakeWriteDeadline bounds socket writes while an intake holds its durable's fence.
const IntakeWriteDeadline time.Duration = 5 * time.Second

// ConnectIntake opens a background connection for one held intake. Its own write bound lets
// shutdown settle or sever hand-backs without a stalled socket retaining the fence indefinitely.
func ConnectIntake(name string, urls []string, environment func(string) (string, bool), inboxPrefix string) (*Publisher, error) {
	return connectPublisher(urls, bus.WithName(name), bus.WithEnvironment(environment), bus.WithInboxPrefix(inboxPrefix),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithWriteDeadline(IntakeWriteDeadline))
}

func connectPublisher(urls []string, options ...bus.ConnectOption) (*Publisher, error) {
	client, err := bus.Connect(urls, options...)
	if err != nil {
		return nil, err
	}
	return &Publisher{client: client}, nil
}

// ConnectionUp reads the connection's status within ConnLockWait, and answers the last status
// nats.go reported while a reconnect or a stalled write holds the connection's lock. It is not
// the flag of the last connection event that Connected answers.
func (p *Publisher) ConnectionUp() bool {
	return bus.ConnectionUp(p.client.Connection())
}

// AwaitConnected waits until the hub is connected, and answers false when ctx ends first.
func (p *Publisher) AwaitConnected(ctx context.Context) bool {
	return p.client.AwaitConnected(ctx)
}

// StreamExists reads whether the hub holds the notification stream. It creates nothing.
func (p *Publisher) StreamExists(ctx context.Context) (bool, error) {
	return p.client.StreamExists(ctx)
}
