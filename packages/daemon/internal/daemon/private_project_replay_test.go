package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheTextOfAProjectUpdateKeptFromBeforeItsProjectWasPrivateStaysInItsRecord keeps a public
// project.updated of another project that this daemon refuses, sends one on the project's private
// subject, then replays the kept one.
func TestTheTextOfAProjectUpdateKeptFromBeforeItsProjectWasPrivateStaysInItsRecord(t *testing.T) {
	t.Parallel()
	const marked, later = "marked-title-of-a-project-now-private", "title-written-after-the-switch"
	const subject = "notifications.dispatch.project.OTHER.project.updated"
	const privateSubject = "private.OTHER." + subject
	const barrier = "notifications.dispatch.project.THIRD.project.updated"
	for _, tc := range []struct {
		name  string
		order func(text string) map[string]any
	}{
		{name: "an order at no revision", order: func(text string) map[string]any { return map[string]any{"revision": 0, "keys": []string{text}} }},
		{name: "an order whose keys are text", order: func(text string) map[string]any { return map[string]any{"revision": 4, "keys": text} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			r := newStateRig(t)
			if _, err := r.pool.Exec(ctx, `insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at)
				values ('legion', $1, 1, 'ses-controller', $2, now())`, []byte("capability"), []byte("secret")); err != nil {
				t.Fatalf("register the controller: %v", err)
			}
			r.publisher.holds(legionController, "ses-controller")
			js := testnats.JetStream(t)
			testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>", "private.*.notifications.>"}})
			spec := intake.ConsumerSpec{Project: "LEGION", AckWait: time.Minute, Logger: quietLogger(),
				ReadDispatchEvent:        (&nativeStopBoard{}).IssueEvent,
				ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the replay of a project update kept from before its project was private")}
			consumers, err := intake.OpenConsumers(ctx, js, r.pool, spec)
			if err != nil {
				t.Fatal(err)
			}
			defer consumers.Close()
			if err := consumers.SetRankProjects(ctx, []string{"OTHER", "THIRD"}); err != nil {
				t.Fatal(err)
			}
			if err := consumers.StartDispatch(ctx); err != nil {
				t.Fatal(err)
			}
			publish := func(on, project string, id int64, text string) {
				t.Helper()
				event, err := json.Marshal(map[string]any{"id": id, "issue_key": nil, "artifact_id": nil, "project": project, "seq": 2,
					"type": "project.updated", "actor": map[string]any{"kind": "user", "id": "smoke"}, "notify": false,
					"payload": map[string]any{"key": project, "name": text, "rank_order": tc.order(text)}})
				if err != nil {
					t.Fatal(err)
				}
				data, err := json.Marshal(dispatchEnvelope(on, id, event))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := js.Publish(ctx, on, data); err != nil {
					t.Fatalf("publish on %s: %v", on, err)
				}
			}
			keptOn := func(on string) (id int64, kept []byte) {
				t.Helper()
				testwait.Eventually(t, "the refused project update on "+on+" to be kept as a give-up", func() bool {
					return r.pool.QueryRow(ctx, `select id, payload from intake_failures where subject = $1 and given_up_at is not null`,
						[]byte(on)).Scan(&id, &kept) == nil
				})
				return id, kept
			}
			publish(subject, "OTHER", 71, marked)
			id, kept := keptOn(subject)
			if !bytes.Contains(kept, []byte(marked)) {
				t.Fatalf("control: the kept message %s lacks the marked text", kept)
			}
			publish(privateSubject, "OTHER", 72, later)
			publish(barrier, "THIRD", 73, "a-public-title")
			keptOn(barrier)
			rows, err := r.pool.Query(ctx, `select subject || payload from intake_failures`)
			if err != nil {
				t.Fatal(err)
			}
			failures, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
			if err != nil {
				t.Fatal(err)
			}
			for _, failure := range failures {
				if bytes.Contains(failure, []byte(later)) {
					t.Fatalf("the stored failures hold an event written after the switch: %s", failure)
				}
			}

			assertUnsaid := func(when string) {
				t.Helper()
				state := r.getState(t)
				if !bytes.Contains(state, []byte(subject)) {
					t.Fatalf("control: the state answer %s lists no give-up on %s", when, subject)
				}
				if bytes.Contains(state, []byte(marked)) || bytes.Contains(state, []byte(later)) {
					t.Fatalf("the state answer %s says %s", when, state)
				}
				r.runner.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
				r.runner.coreNow = r.runner.now
				if err := r.runner.RunOnce(ctx); err != nil {
					t.Fatalf("run the outbox %s: %v", when, err)
				}
				r.drain(t)
				published := r.publisher.publishes()
				if len(published) == 0 {
					t.Fatalf("control: the daemon published nothing of the give-up %s", when)
				}
				for _, message := range published {
					payload, err := json.Marshal(message.payload)
					if err != nil {
						t.Fatal(err)
					}
					said := message.topic + message.message + string(payload)
					if strings.Contains(said, marked) || strings.Contains(said, later) {
						t.Fatalf("the daemon published %s with %s on %s %s", message.message, payload, message.topic, when)
					}
				}
			}
			r.serveState(t, source{runtime: "tmux", admissionCap: 1, startedAt: time.Now()})
			assertUnsaid("before the replay")

			giveUps, err := intake.NewGiveUps(intake.Records{Pool: r.pool, Spec: spec})
			if err != nil {
				t.Fatal(err)
			}
			answer, err := giveUps.Replay(ctx, record.IntakeSelector{ID: id}, "operator")
			if err != nil {
				t.Fatalf("replay give-up %d: %v", id, err)
			}
			if len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayFailed || answer.Replayed[0].Error == "" {
				t.Fatalf("the replay answered %+v, want the one record refused again with its reason", answer)
			}
			if said := fmt.Sprintf("%+v", answer); strings.Contains(said, marked) {
				t.Fatalf("the replay answered %s", said)
			}
			assertUnsaid("after the replay")
		})
	}
}
