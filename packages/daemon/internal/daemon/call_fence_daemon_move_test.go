package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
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

// The tester's test of INFRA-4730 at 19287708 for the call fence of 404c18e6d (readingOvertaken): a
// status call's queued write is refused at its caller's reading only for a status move by someone
// other than the daemon. No test of the head drove a status move by the daemon after the caller's
// reading: call_fence_test.go's only daemon event is a claim release, which moves no status, so
// dropping the DaemonActor clause of readingOvertaken (the tester's control f6357a) failed no
// test. A person's status move after the reading refuses the write and tells the controller; the
// daemon's own status move after it does not refuse the write, which goes on at the newest
// sequence.
func TestAStatusCallsWriteIsRefusedByAPersonsStatusMoveAfterItsReadingAndNotByTheDaemons(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	runCase := func(t *testing.T, recorded bool, recordStatus, recordDispatch, payloadStatus, observedStatus string,
		dispatchStatus string, dispatchSeq int64, events []json.RawMessage) (*fencedDispatch, *store.Pool, record.Store, string) {
		t.Helper()
		const key = "LEGION-840"
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
		admission := admit.New(records, engine, 1, "LEGION", quietLogger())
		if recorded {
			putOutboxIssue(t, pool, records, record.Issue{
				Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing, Generation: 1,
				Status: recordStatus, DispatchStatus: recordDispatch,
				LastDispatchSeq: 5, SeenSeq: dispatchSeq, HandedOver: true,
			})
		}
		payload := record.OrdinaryStatusWrite(payloadStatus, observedStatus, "")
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
				Key: key, Project: "LEGION", Status: dispatchStatus, Title: key,
				ResolvedRepo: "acme/widgets", LastSeq: dispatchSeq,
			}},
			events: events,
		}
		var logs bytes.Buffer
		runner := &outbox{
			pool: pool, records: records, dispatch: client,
			handlers: []intake.Handler{engine, admission},
			log:      slog.New(slog.NewJSONHandler(&logs, nil)),
		}
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("execute row: %v", err)
		}
		return client, pool, records, logs.String()
	}

	t.Run("person_status_move_refused", func(t *testing.T) {
		t.Parallel()
		const key = "LEGION-840"
		client, pool, _, _ := runCase(t, true, "backlog", "in_progress", "backlog", "in_progress", "icebox", 6, []json.RawMessage{
			issueEvent(key, 6, "issue.updated", dispatch.Actor{Kind: "user", ID: "person"}, map[string]any{"changed": []string{"status"}}),
		})
		if !slices.Equal(client.at, []int64{5}) || len(client.statuses) != 0 || client.issue.Status != "icebox" {
			t.Fatalf("person move: at=%v statuses=%v final=%s, want at=[5] statuses=[] final=icebox", client.at, client.statuses, client.issue.Status)
		}
		var notices int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where kind='controller_notice' and issue=$1 and payload->>'reason' like '%ISSUE_CHANGED%'`, key).Scan(&notices); err != nil {
			t.Fatalf("count notices: %v", err)
		}
		if notices != 1 {
			t.Fatalf("notices=%d, want 1", notices)
		}
	})

	t.Run("daemon_own_echo_not_refused", func(t *testing.T) {
		t.Parallel()
		const key = "LEGION-840"
		client, _, _, _ := runCase(t, true, "backlog", "in_progress", "backlog", "in_progress", "in_progress", 6, []json.RawMessage{
			issueEvent(key, 6, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, map[string]any{"changed": []string{"status"}}),
		})
		if !slices.Equal(client.at, []int64{6}) || !slices.Equal(client.statuses, []string{"backlog"}) {
			t.Fatalf("daemon echo: at=%v statuses=%v, want at=[6] statuses=[backlog]", client.at, client.statuses)
		}
	})

}
