package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestAProjectOrderThatArrivesAfterTheNextOneOnTheOtherLaneChangesNothing publishes the project's
// order at revision 1 on one lane and at revision 2 on the other. Dispatch refuses the read of the
// first until the second is applied, so the first stays unread until then.
func TestAProjectOrderThatArrivesAfterTheNextOneOnTheOtherLaneChangesNothing(t *testing.T) {
	t.Parallel()
	const public = "notifications.dispatch.project.LEGION.project.updated"
	const private = "private.LEGION." + public
	const olderID, newerID = 81, 82
	olderKeys, newerKeys := []string{"LEGION-1", "LEGION-2"}, []string{"LEGION-2", "LEGION-1"}
	for _, tc := range []struct {
		name                string
		scoped              bool
		before, after       string
		beforeAs, afterAs   string
		beforeRev, afterRev int64
	}{
		{name: "made private, the default daemon", before: public, beforeAs: "public", after: private, afterAs: "private", afterRev: 1},
		{name: "made private, a scoped daemon", scoped: true, before: public, beforeAs: "public", after: private, afterAs: "private", afterRev: 1},
		{name: "made public, the default daemon", before: private, beforeAs: "private", beforeRev: 1, after: public, afterAs: "public", afterRev: 2},
		{name: "made public, a scoped daemon", scoped: true, before: private, beforeAs: "private", beforeRev: 1, after: public, afterAs: "public", afterRev: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool, records := isolatedOutboxPool(t), record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			event := func(id, revision int64, keys []string) map[string]any {
				return map[string]any{"id": id, "issue_key": nil, "artifact_id": nil, "project": "LEGION", "seq": revision, "type": "project.updated",
					"actor": map[string]any{"kind": "user", "id": "smoke"}, "notify": false,
					"payload": map[string]any{"key": "LEGION", "rank_revision": revision, "rank_order": map[string]any{"revision": revision, "keys": keys}}}
			}
			encode := func(value any) json.RawMessage {
				t.Helper()
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			older, newer := event(olderID, 1, olderKeys), event(newerID, 2, newerKeys)
			stored := map[int64]json.RawMessage{olderID: encode(older), newerID: encode(newer)}
			var newerApplied atomic.Bool
			refused := make(chan struct{}, 1)

			js := testnats.JetStream(t)
			testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>", "private.*.notifications.>"}})
			consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
				Project: "LEGION", Scoped: tc.scoped, AckWait: time.Minute, NakDelay: 10 * time.Millisecond, NakDelayCap: 40 * time.Millisecond,
				Logger: quietLogger(), ReadDispatchEvent: (&nativeStopBoard{}).IssueEvent,
				ReadDispatchProjectEvent: func(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
					if id == olderID && !newerApplied.Load() {
						select {
						case refused <- struct{}{}:
						default:
						}
						return nil, false, errors.New("the project's events are not read yet")
					}
					raw, found := stored[id]
					return raw, found && project == "LEGION", nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer consumers.Close()
			if err := consumers.StartDispatch(ctx, admit.New(records, engine, 1, "LEGION", quietLogger())); err != nil {
				t.Fatal(err)
			}
			publish := func(subject string, id int64, event map[string]any, visibility string, revision int64) {
				t.Helper()
				event["sent_visibility"], event["sent_revision"] = visibility, revision
				if _, err := js.Publish(ctx, subject, encode(dispatchEnvelope(subject, id, encode(event)))); err != nil {
					t.Fatalf("publish on %s: %v", subject, err)
				}
			}
			waitApplied := func(id int64) {
				t.Helper()
				marker := "rank:LEGION:" + intake.DispatchEventID(id)
				testwait.Eventually(t, "the project's event "+marker+" to be marked as processed", func() bool {
					applied, err := intake.Applied(ctx, pool, "dispatch", []string{marker})
					if err != nil {
						t.Fatal(err)
					}
					return applied[marker]
				})
			}
			assertNewerStands := func(when string) {
				t.Helper()
				state, err := store.ReadOnly(ctx, pool, "read the committed order", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
					return records.RankState(ctx, tx, "LEGION")
				})
				if err != nil {
					t.Fatal(err)
				}
				if state.Unread != nil || state.Decision == nil || state.Decision.Committed == nil ||
					state.Decision.Committed.Revision != 2 || !slices.Equal(state.Decision.Committed.Keys, newerKeys) {
					t.Fatalf("%s the rank state is %+v with decision %+v, want the order %v at revision 2", when, state, state.Decision, newerKeys)
				}
			}

			publish(tc.before, olderID, older, tc.beforeAs, tc.beforeRev)
			testwait.Receive(t, "the first refused read of the older order", refused)
			publish(tc.after, newerID, newer, tc.afterAs, tc.afterRev)
			waitApplied(newerID)
			assertNewerStands("after the newer order")
			newerApplied.Store(true)
			waitApplied(olderID)
			assertNewerStands("after the older order arrived late")

			testwait.Eventually(t, "the refused reads of the older order to leave no failure", func() bool {
				var open int
				if err := pool.QueryRow(ctx, `select count(*) from intake_failures`).Scan(&open); err != nil {
					t.Fatal(err)
				}
				return open == 0
			})
		})
	}
}
