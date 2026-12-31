package bus

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASendSaysBeforeItGoesOutThatItsCopyLosesItsOrigin(t *testing.T) {
	t.Parallel()
	const maxPayload = 4096
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithReplicas(1), WithMaxPayloadCap(maxPayload))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	store := func(ctx context.Context, item contracts.Envelope, msgID string, keep Keep) error {
		_, err := client.PublishStoredAckKeptFor(ctx, item.Topic, item, msgID, keep)
		return err
	}
	forward := func(ctx context.Context, item contracts.Envelope, msgID string, keep Keep) error {
		pending, err := client.StartRequestStoredWithin(ctx, item.Topic, item, msgID, keep)
		if err == nil {
			_, err = pending.Wait()
		}
		return err
	}
	long := strings.Repeat("f", 200)
	stored, unheard := contracts.LegacyAgentSubject("ses_origin_dropped"), "test.origin.dropped"
	for _, row := range []struct {
		name, on, origin string
		send             func(context.Context, contracts.Envelope, string, Keep) error
		fits, ended      bool
		said             int
		fails            error
	}{
		{name: "a store", on: stored, origin: "test.first." + long, send: store, said: 1},
		{name: "a forward", on: stored, origin: "test.first." + long, send: forward, said: 1},
		{name: "a store that never goes out", on: stored, origin: "test.first." + long, send: store, ended: true, said: 1, fails: context.Canceled},
		{name: "a forward that no stream takes", on: unheard, origin: "test.first." + long, send: forward, said: 1, fails: ErrForwardNotStored},
		{name: "a store that keeps its origin", on: stored, origin: "test.first." + long, send: store, fits: true},
		{name: "a store that may not lose its origin", on: stored, origin: contracts.RoleTopicPrefix + "ACME." + long, send: store, fails: ErrTooLarge},
	} {
		t.Run(row.name, func(t *testing.T) {
			msgID := "origin-dropped-" + strings.ReplaceAll(row.name, " ", "-")
			item := contracts.Envelope{EventID: msgID, Source: "agent", Topic: row.on, PayloadSummary: "a sized copy"}
			bare, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			if !row.fits {
				item.Payload = strings.Repeat("m", maxPayload-len(bare)-MessageBytes(&nats.Msg{Header: withMsgID(nil, physicalMessageID(msgID))})-64)
			}
			ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
			defer cancel()
			if row.ended {
				cancel()
			}
			said := 0
			keep := ForwardKeep(row.origin, Keep{})
			keep.OriginDropped = func(sent contracts.Envelope) {
				if said++; sent.EventID != item.EventID || sent.Source != item.Source {
					t.Errorf("the send names %s of %s, want the envelope it sends, %s of %s", sent.EventID, sent.Source, item.EventID, item.Source)
				}
			}
			if err := row.send(ctx, item, msgID, keep); (err == nil) != (row.fails == nil) || !errors.Is(err, row.fails) {
				t.Fatalf("the send ended with %v, want %v", err, row.fails)
			}
			if said != row.said {
				t.Errorf("the send said %d times that its copy loses its origin, want %d", said, row.said)
			}
			if row.fails != nil {
				return
			}
			copied, err := client.LastStoredMessage(testwait.Context(t), row.on)
			if err != nil || copied.MsgID != msgID {
				t.Fatalf("the stream's last copy on %s is %q (%v), want %s", row.on, copied.MsgID, err, msgID)
			}
			if carries := copied.Keep.Origin == row.origin; carries != row.fits {
				t.Errorf("the stored copy names %s as its origin, want %s on it: %t", copied.Keep.Origin, row.origin, row.fits)
			}
		})
	}
}
