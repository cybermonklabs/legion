package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type replyPathAt bus.ReplyPathStatus

func (s replyPathAt) Status() bus.ReplyPathStatus { return bus.ReplyPathStatus(s) }

// /healthz and /readyz answer from the reply path's status alone (outboxProbe). A server confirmed
// once is ready, through a lost connection, a reconnect's pending life and a later refusal. Before
// that, a refusal is not ready, also once its connection is lost, and with nothing settled a
// subscription sent and not yet confirmed is not ready and one not yet sent is. With no
// reply path, as with NATS off, the server is ready and the four outbox fields are null. /readyz
// with no database names database, and outbox_inbox beside it where the reply path is not ready.
func TestTheProbesFollowTheReplyPathUntilItsFirstConfirmation(t *testing.T) {
	t.Parallel()
	const refusal = `nats: permissions violation for subscription to "_INBOX_envoy.dispatch.host-1.outbox.>"`
	for _, row := range []struct {
		name   string
		status *bus.ReplyPathStatus
		alone  bool
		ready  bool
		body   string
	}{
		{
			name:  "no reply path, NATS off",
			ready: true,
			body:  `{"outbox_nats":null,"outbox_inbox":null,"outbox_inbox_refused":null,"outbox_one_at_a_time":null}`,
		},
		{
			name:   "nothing settled, the subscription not yet sent while NATS is down",
			status: &bus.ReplyPathStatus{State: bus.ReplyNotSubscribed},
			ready:  true,
			body:   `{"outbox_nats":false,"outbox_inbox":"not_subscribed","outbox_inbox_refused":null,"outbox_one_at_a_time":false}`,
		},
		{
			name:   "nothing settled, the subscription sent and not yet confirmed",
			status: &bus.ReplyPathStatus{Up: true, State: bus.ReplyPending},
			body:   `{"outbox_nats":true,"outbox_inbox":"pending","outbox_inbox_refused":null,"outbox_one_at_a_time":false}`,
		},
		{
			name:   "settled confirmed, the current life's subscription pending",
			status: &bus.ReplyPathStatus{Up: true, State: bus.ReplyPending, Settled: bus.ConfirmedOutcome{}, EverConfirmed: true},
			ready:  true,
			body:   `{"outbox_nats":true,"outbox_inbox":"pending","outbox_inbox_refused":null,"outbox_one_at_a_time":false}`,
		},
		{
			name:   "settled refused after a confirmation, the grant withdrawn from a running Dispatch",
			status: &bus.ReplyPathStatus{Up: true, State: bus.ReplyRefused, Settled: bus.RefusedOutcome{Reason: refusal}, EverConfirmed: true},
			ready:  true,
			body:   `{"outbox_nats":true,"outbox_inbox":"refused","outbox_inbox_refused":` + quoted(t, refusal) + `,"outbox_one_at_a_time":false}`,
		},
		{
			name:   "settled refused, never confirmed",
			status: &bus.ReplyPathStatus{Up: true, State: bus.ReplyRefused, Settled: bus.RefusedOutcome{Reason: refusal}},
			body:   `{"outbox_nats":true,"outbox_inbox":"refused","outbox_inbox_refused":` + quoted(t, refusal) + `,"outbox_one_at_a_time":false}`,
		},
		{
			name:   "settled refused, never confirmed, its connection lost since",
			status: &bus.ReplyPathStatus{State: bus.ReplyNotSubscribed, Settled: bus.RefusedOutcome{Reason: refusal}},
			body:   `{"outbox_nats":false,"outbox_inbox":"not_subscribed","outbox_inbox_refused":` + quoted(t, refusal) + `,"outbox_one_at_a_time":false}`,
		},
		{
			name:   "the connection lost, ConfirmedOutcome settled",
			status: &bus.ReplyPathStatus{State: bus.ReplyNotSubscribed, Settled: bus.ConfirmedOutcome{}, EverConfirmed: true},
			ready:  true,
			body:   `{"outbox_nats":false,"outbox_inbox":"not_subscribed","outbox_inbox_refused":null,"outbox_one_at_a_time":false}`,
		},
		{
			name:   "settled confirmed, an outbox that sends one publish at a time",
			status: &bus.ReplyPathStatus{Up: true, State: bus.ReplyConfirmed, Settled: bus.ConfirmedOutcome{}, EverConfirmed: true},
			alone:  true,
			ready:  true,
			body:   `{"outbox_nats":true,"outbox_inbox":"confirmed","outbox_inbox_refused":null,"outbox_one_at_a_time":true}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var path outboxStatus
			if row.status != nil {
				path = replyPathAt(*row.status)
			}
			ready, body := outboxProbe(path, row.alone)
			if ready != row.ready {
				t.Errorf("outboxProbe(%+v) ready = %t, want %t", row.status, ready, row.ready)
			}
			if got, want := jsonFields(t, body), jsonFields(t, json.RawMessage(row.body)); !maps.Equal(got, want) {
				t.Errorf("outboxProbe(%+v) body = %v, want %v", row.status, got, want)
			}
			var want []string
			if !row.ready {
				want = []string{"outbox_inbox"}
			}
			if missing := outboxMissing(path); !slices.Equal(missing, want) {
				t.Errorf("/readyz under %+v names %v missing, want %v", row.status, missing, want)
			}
			want = append([]string{"database"}, want...)
			if code, body := readyzOf(t, nil, path); code != http.StatusServiceUnavailable || !slices.Equal(body.Missing, want) {
				t.Errorf("/readyz with no database under %+v = %d naming %v missing, want 503 naming %v", row.status, code, body.Missing, want)
			}
		})
	}
}

func jsonFields(t *testing.T, value any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %+v: %v", value, err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	return fields
}

func quoted(t *testing.T, text string) string {
	t.Helper()
	encoded, err := json.Marshal(text)
	if err != nil {
		t.Fatalf("encode %q: %v", text, err)
	}
	return string(encoded)
}
