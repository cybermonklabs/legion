package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tester's red test of INFRA-4730 at 18e43fc9, on item 4 of ruling
// dispatch://INFRA-4730/comment/e5082925-c761-4013-a0ac-391d17ef3727, which 0d054e453 made: a
// status call's write goes on over the daemon's own status move in flight. At 19287708 the
// same case wrote nothing (TestBR8DCallFencePersonMoveDaemonEchoAndSecondControllerCall's
// second_controller_call_different_status_recorded passed there).

// Item 4 of ruling e5082925 against a later call of the same controller, whose write the daemon
// makes in its own session. The controller's set_status backlog on LEGION-842 (call 1) is counted
// at its reading, 5, and its row is in flight. The controller then sets icebox (call 2): the
// record counts icebox, call 2's stop drops call 1's row from the outbox (a leased row included),
// and call 2's write lands at 6 in the daemon's own session. Call 1's run goes on. The daemon's
// own move here is the caller's later decision, so call 1 must not write its backlog over it; and
// after the echoes the record and Dispatch must agree, or the controller be told.
func TestAnEarlierCallsRowInFlightWritesNothingOverTheControllersLaterCall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ first, second string }{{"backlog", "icebox"}, {"icebox", "backlog"}} {
		t.Run(tc.first+"_then_"+tc.second, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			const key = "LEGION-842"
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
			admission := admit.New(records, engine, 1, "LEGION", quietLogger())
			putOutboxIssue(t, pool, records, record.Issue{
				Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing, Generation: 1,
				Status: tc.second, DispatchStatus: "in_progress",
				LastDispatchSeq: 5, SeenSeq: 5, HandedOver: true,
			})
			payload := record.OrdinaryStatusWrite(tc.first, "in_progress", "")
			payload.Controller, payload.ObservedSeq, payload.Call, payload.Caller = true, 5, "set_status", "controller session ses_c1"
			var row record.OutboxRow
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				row, err = record.NewFencedRow(ctx, tx, records, key, payload, time.Now())
				return err
			}); err != nil {
				t.Fatalf("new fenced row: %v", err)
			}
			client := &fencedDispatch{
				outboxDispatch: outboxDispatch{issue: dispatch.Issue{
					Key: key, Project: "LEGION", Status: tc.second, Title: key, ResolvedRepo: "acme/widgets", LastSeq: 6, HandedOver: true,
				}},
				events: []json.RawMessage{issueEvent(key, 6, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)},
					map[string]any{"changed": []string{"status"}})},
			}
			var logs bytes.Buffer
			runner := &outbox{pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine, admission},
				log: slog.New(slog.NewJSONHandler(&logs, nil))}
			execErr := runner.execute(ctx, row)
			after := recordOf(t, pool, records, key)
			t.Logf("after call 1's run (err %v): Dispatch was sent %v at %v and shows %s at %d; the record stands at %s %s (Dispatch %s)",
				execErr, client.statuses, client.at, client.issue.Status, client.issue.LastSeq, after.Phase, after.Status, after.DispatchStatus)
			if len(client.statuses) != 0 {
				t.Errorf("call 1's %s, counted at 5 and dropped by call 2, was written %v at %v over call 2's %s at 6: the controller's later decision is overwritten",
					tc.first, client.statuses, client.at, tc.second)
			}
			for _, e := range []struct {
				status string
				seq    int64
			}{{tc.second, 6}, {client.issue.Status, client.issue.LastSeq}} {
				if e.seq <= 6 && e.status != tc.second {
					continue
				}
				fact := intake.OwnStatusWrite(dispatch.Issue{Key: key, Project: "LEGION", Status: e.status, Title: key, ResolvedRepo: "acme/widgets", LastSeq: e.seq, HandedOver: true}, "", "")
				fact.StatusMove = false
				if _, err := intake.ApplyFact(ctx, pool, "dispatch", fmt.Sprintf("echo-%s-%d", e.status, e.seq), fact, engine, admission); err != nil {
					t.Fatalf("apply the echo of %s at %d: %v", e.status, e.seq, err)
				}
			}
			var told int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'controller_notice' and issue = $1`, key).Scan(&told); err != nil {
				t.Fatal(err)
			}
			final := recordOf(t, pool, records, key)
			t.Logf("after the echoes: the record stands at %s %s (Dispatch view %s); Dispatch shows %s; controller notices %d",
				final.Phase, final.Status, final.DispatchStatus, client.issue.Status, told)
			if final.Status != client.issue.Status && told == 0 {
				t.Errorf("after the echoes the record holds %s while Dispatch shows %s, and the controller was told nothing", final.Status, client.issue.Status)
			}
		})
	}
}
