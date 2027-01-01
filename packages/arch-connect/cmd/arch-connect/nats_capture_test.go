package main

import (
	"slices"
	"strings"
	"testing"
)

// A JetStream consumer reads only the subjects its stream declares. The listener's durable
// (cmd/listener/durable.go:120) filters notifications.envoy.brokerwake.> on ENVOY_NOTIFICATIONS,
// whose config (bus/stream.go:1094-1096) leaves that lane out, so the secrets broker's wake
// publish does not reach it. A filter that shares no
// subject with its stream is open and names the missing capture; a publish a filter covers but its
// stream does not store joins no reader through it, and says so; a stream no definition settles
// is not checked.
func TestNATSJetStreamJoinNeedsTheStreamToCaptureTheSubject(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func handleKept(*nats.Msg)  {}
func handleWake(*nats.Msg)  {}
func handleWide(*nats.Msg)  {}
func handleOther(*nats.Msg) {}

func Define(js nats.JetStreamContext) {
	js.AddStream(&nats.StreamConfig{Name: "EVENTS", Subjects: []string{"events.kept.>"}})
}

func Listen(js nats.JetStreamContext) {
	js.Subscribe("events.kept.>", handleKept, nats.Durable("kept"), nats.BindStream("EVENTS"))
	js.Subscribe("events.wake.>", handleWake, nats.Durable("wake"), nats.BindStream("EVENTS"))
	js.Subscribe("events.>", handleWide, nats.Durable("wide"), nats.BindStream("EVENTS"))
	js.Subscribe("other.x", handleOther, nats.Durable("other"), nats.BindStream("UNDECLARED"))
}

func Send(js nats.JetStreamContext) {
	js.Publish("events.kept.one", nil)
	js.Publish("events.wake.one", nil)
	js.Publish("other.x", nil)
}
`)
	rows := natsRows(w)
	if got := natsEndNames(t, natsRowAt(t, rows, `js.Publish("events.kept.one", nil)`)); !slices.Equal(got, []string{"handleKept", "handleWide"}) {
		t.Fatalf("a captured subject's readers: %v, want [handleKept handleWide]", got)
	}
	wake := natsRowAt(t, rows, `js.Publish("events.wake.one", nil)`)
	open, ok := wake.To.(openEnd)
	if !ok || !strings.Contains(open.Reason, "stream EVENTS's declared subjects (events.kept.>") || !strings.Contains(open.Reason, "do not capture events.wake.one") {
		t.Fatalf("an uncaptured publish must stay open and name the missing capture, got %+v", wake.To)
	}
	sub := natsRowAt(t, rows, `js.Subscribe("events.wake.>", handleWake, nats.Durable("wake"), nats.BindStream("EVENTS"))`)
	if len(sub.Via) != 1 || sub.Via[0].Name != "" || !strings.Contains(sub.Via[0].Open, "do not capture filter events.wake.>") || !strings.Contains(sub.Via[0].How, "filter events.wake.>") {
		t.Fatalf("a filter its stream does not capture must be open and keep the filter in its how: %+v", sub.Via)
	}
	if got := natsEndNames(t, natsRowAt(t, rows, `js.Publish("other.x", nil)`)); !slices.Equal(got, []string{"handleOther"}) {
		t.Fatalf("a stream no definition settles is not checked: %v, want [handleOther]", got)
	}
}

// A send through bus.Sender goes through window.sendMessage, which refuses a subject no stream
// captures (internal/bus/async.go:314-315): nothing is sent, so no reader takes it, a core
// subscriber included. The dispatch outbox's role topic is such a send: it does not join the
// listener's core role lane. A captured subject still joins its core subscriber.
func TestNATSSenderRefusesUncapturedSubject(t *testing.T) {
	w := fixtureModule(t, busPkg, natsResourceDeps, `
import (
	"errors"
	"strings"

	"github.com/nats-io/nats.go"
)

const Stream = "FIXTURE_EVENTS"

type Envelope struct{ Topic string }

type Sender interface {
	PublishAsync(Envelope) <-chan error
	PublishStoredAsync(string, Envelope, string) <-chan error
}

func StreamCaptures(topic string) bool { return strings.HasPrefix(topic, "fixture.kept.") }

type window struct{}

func (w *window) sendMessage(subject string) error {
	if !StreamCaptures(subject) {
		return errors.New("not captured")
	}
	return nil
}

func (w *window) PublishAsync(item Envelope) <-chan error {
	w.sendMessage(item.Topic)
	return nil
}

func (w *window) PublishStoredAsync(subject string, item Envelope, id string) <-chan error {
	w.sendMessage(subject)
	return nil
}

func Define(js nats.JetStreamContext) {
	js.AddStream(&nats.StreamConfig{Name: Stream, Subjects: []string{"fixture.kept.>"}})
}

func handleRole(*nats.Msg) {}
func handleKept(*nats.Msg) {}

func Listen(nc *nats.Conn) {
	nc.Subscribe("fixture.role.>", handleRole)
	nc.Subscribe("fixture.kept.>", handleKept)
}

func Publish(sender Sender) {
	sender.PublishAsync(Envelope{Topic: "fixture.role.lead"})
	sender.PublishAsync(Envelope{Topic: "fixture.kept.one"})
	sender.PublishStoredAsync("fixture.role.other", Envelope{}, "id")
}
`)
	rows := natsRows(w)
	for _, expr := range []string{`sender.PublishAsync(Envelope{Topic: "fixture.role.lead"})`, `sender.PublishStoredAsync("fixture.role.other", Envelope{}, "id")`} {
		r := natsRowAt(t, rows, expr)
		if _, open := r.To.(openEnd); !open {
			t.Fatalf("%s: a subject the sender refuses must reach no reader, got %+v", expr, r.To)
		}
		if len(r.Via) != 1 || r.Via[0].Name != "" || r.Via[0].Pattern ||
			!strings.Contains(r.Via[0].Open, "bus.Sender refuses a subject no stream captures") ||
			!strings.Contains(r.Via[0].Open, "stream FIXTURE_EVENTS's declared subjects (fixture.kept.>") ||
			!strings.Contains(r.Via[0].Open, "fixture.go:") ||
			!strings.Contains(r.Via[0].How, "; subject fixture.role.") {
			t.Fatalf("%s: the refused subject must be open with the refusal and stay in how: %+v", expr, r.Via)
		}
	}
	if got := natsEndNames(t, natsRowAt(t, rows, `sender.PublishAsync(Envelope{Topic: "fixture.kept.one"})`)); !slices.Equal(got, []string{"handleKept"}) {
		t.Fatalf("a captured subject's readers: %v, want [handleKept]", got)
	}
}
