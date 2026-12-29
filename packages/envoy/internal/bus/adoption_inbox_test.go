package bus

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPushCandidateIsAdoptedOnlyUnderItsConnectionsOwnInboxPrefix(t *testing.T) {
	t.Parallel()
	const edge, otherEdge, listener = "_INBOX_envoy_edge_m", "_INBOX_envoy_edge_n", "_INBOX_envoy.listener.m.notifications"
	_, uri := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	js, err := jetstream.New(owner.Connection(), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	push := func(name, deliver string) jetstream.ConsumerConfig {
		return jetstream.ConsumerConfig{Durable: name, DeliverSubject: deliver, AckPolicy: jetstream.AckExplicitPolicy, FilterSubjects: StreamSubjects()}
	}
	for i, c := range []struct {
		name    string
		prefix  string
		adopts  string
		held    string
		adopted bool
	}{
		{name: "an edge client's own candidate", prefix: edge, held: edge + ".PRECREATED", adopted: true},
		{name: "control: a default client's own candidate", held: "_INBOX.PRECREATED", adopted: true},
		{name: "a candidate under the default prefix, at an edge client", prefix: edge, held: "_INBOX.PRECREATED"},
		{name: "a candidate under another edge machine's prefix", prefix: edge, held: otherEdge + ".PRECREATED"},
		{name: "two tokens under the edge client's own prefix", prefix: edge, held: edge + ".PRECREATED.TWO"},
		{name: "control: an edge candidate at a default client", held: edge + ".PRECREATED"},
		{name: "a durable of the release before at a listener", prefix: listener, adopts: "_INBOX", held: "_INBOX.PRECREATED", adopted: true},
		{name: "a listener with a candidate of its own", prefix: listener, adopts: "_INBOX", held: listener + ".PRECREATED", adopted: true},
		{name: "an edge candidate at a listener", prefix: listener, adopts: "_INBOX", held: edge + ".PRECREATED"},
		{name: "two tokens under the prefix of the release before", prefix: listener, adopts: "_INBOX", held: "_INBOX.PRECREATED.TWO"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var options []ConnectOption
			if c.prefix != "" {
				options = append(options, WithInboxPrefix(c.prefix))
			}
			if c.adopts != "" {
				options = append(options, WithAdoptedInbox(c.adopts))
			}
			client, err := Connect([]string{uri}, options...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			name := fmt.Sprintf("adoption-inbox-%d", i)
			if _, err := js.CreatePushConsumer(testwait.Context(t), Stream, push(name, c.held)); err != nil {
				t.Fatalf("create %s delivering to %s: %v", name, c.held, err)
			}
			err = client.ConsumerAdoptable(testwait.Context(t), name, push(name, client.Connection().NewInbox()))
			if c.adopted {
				if err != nil {
					t.Fatalf("the adoption of %s delivering to %s, by a client of prefix %q = %v; want it adopted", name, c.held, c.prefix, err)
				}
				return
			}
			if !errors.Is(err, consumernames.ErrUnexpectedConsumer) || !strings.Contains(err.Error(), `deliver_subject "`+c.held+`"`) {
				t.Fatalf("the adoption of %s delivering to %s, by a client of prefix %q = %v; want ErrUnexpectedConsumer naming its deliver subject", name, c.held, c.prefix, err)
			}
		})
	}
}
