package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheRoleLimitLeavesOtherSendsAlone(t *testing.T) {
	t.Parallel()
	const session, role = "s-outage", "reviewer"
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		session: {title: "outage", capabilities: []string{"steer"}, answer: readAsBeforeOutage},
	}, map[string]string{role: session})
	rig := newIntentRig(t, "LIM", listener, nil, testServerOptions{})
	relay := rig.served.background().RelayIntent

	mention := func(target string) func(*testing.T, string) string {
		return func(t *testing.T, body string) string {
			id, _ := rig.mention(t, body, target)
			return id
		}
	}
	message := func(target string) func(*testing.T, string) string {
		return func(t *testing.T, body string) string { return rig.issueMessage(t, body, target) }
	}
	broadcast := func(t *testing.T, body string) string {
		sent := postBroadcast(t, rig.handler, map[string]any{"body": body, "delivery": "steer", "session_ids": []string{session}}, "alice")
		if sent.Code != http.StatusCreated {
			t.Fatalf("broadcast: status=%d body=%s", sent.Code, sent.Body.String())
		}
		return decodeBody[broadcastResponse](t, sent).Recipients[0].Message.ID
	}
	const day, aDayAfterItsWrite = 24 * time.Hour, "within 24 hours of its write"
	for _, row := range []struct {
		name  string
		write func(t *testing.T, body string) string
		tried bool
		waits bool
	}{
		{name: "a mention of a session", write: mention("session:" + session), tried: true},
		{name: "a message to a session", write: message("session:" + session), tried: true},
		{name: "a broadcast", write: broadcast, tried: true},
		{name: "a mention of a role, never tried", write: mention("role:" + role)},
		{name: "a message to a role, never tried", write: message("role:" + role)},
		{name: "a mention of a role, tried", write: mention("role:" + role), tried: true, waits: true},
		{name: "a message to a role, tried", write: message("role:" + role), tried: true, waits: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			post, sends := row.write(t, t.Name()), 0
			if row.tried {
				outcome, err := relay(t.Context(), intentOfPost(t, rig.database, post), nil, model.Fence{})
				if err != nil || !outcome.Retry {
					t.Fatalf("the first try answered %+v, %v; want it to be tried again", outcome, err)
				}
				sends++
			}
			var ends time.Time
			if err := rig.database.Pool.QueryRow(t.Context(), `
				update delivery_intents
				set created_at = created_at - interval '1441 minutes', first_tried_at = first_tried_at - interval '1 hour',
				    next_attempt_at = null, last_error = null
				where post_id = $1
				returning `+model.IntentRetryDeadlineSQL("delivery_intents"), post).Scan(&ends); err != nil {
				t.Fatalf("put the write a day and a minute back: %v", err)
			}
			intent := intentOfPost(t, rig.database, post)
			want := intent.CreatedAt.Add(day)
			if row.waits {
				want = intent.FirstTriedAt.Add(3 * day)
				sends++
			}
			if deadline := intent.RetryDeadline(); !deadline.Equal(want) || !ends.Equal(want) {
				t.Errorf("the relay stops at %v, and at %v by the database, want %v for both", deadline, ends, want)
			}
			outcome, err := relay(t.Context(), intent, nil, model.Fence{})
			if err != nil || outcome.Retry != row.waits || outcome.Settled == row.waits {
				t.Fatalf("a day after its write the relay answered %+v, %v; want it tried again: %t", outcome, err, row.waits)
			}
			if got := len(rig.listened.sendsOf(t.Name())); got != sends {
				t.Errorf("the listener took %d sends, want %d", got, sends)
			}
			if failure := deref(intentOfPost(t, rig.database, post).LastError); !row.waits && !strings.Contains(failure, aDayAfterItsWrite) {
				t.Errorf("the post ended with %q, want it to say %q", failure, aDayAfterItsWrite)
			}
		})
	}
}
