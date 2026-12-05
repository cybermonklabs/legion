package daemon

import (
	"bytes"
	"context"
	"encoding/json"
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

// The tester's red test of INFRA-4730 at dc42fa9c, for ruling
// dispatch://INFRA-4730/comment/e5082925-c761-4013-a0ac-391d17ef3727 item 4: "the daemon's own move
// does not change what the caller decided on, so the row writes at the newest sequence, as its
// comment says. No row of a call ends unwritten without a refusal and a notice to the caller."
// The controller's set_status backlog on LEGION-840, in implementing, is counted at its reading,
// sequence 5. A status write of the daemon's own that was already at Dispatch (the move to
// testing) lands at sequence 6 by the daemon's session. The controller's row then writes backlog
// at sequence 6. The echo of sequence 6 (the daemon's testing) and of sequence 7 (the
// controller's backlog) then leave the record at backlog, out of Legion's work.
func TestAStatusCallsWriteGoesOnOverTheDaemonsOwnStatusMoveInFlight(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const key = "LEGION-840"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	putOutboxIssue(t, pool, records, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing, Generation: 1,
		Status: "backlog", DispatchStatus: "in_progress",
		LastDispatchSeq: 5, SeenSeq: 5, HandedOver: true,
	})
	payload := record.OrdinaryStatusWrite("backlog", "in_progress", "")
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
			Key: key, Project: "LEGION", Status: "testing", Title: key, ResolvedRepo: "acme/widgets", LastSeq: 6, HandedOver: true,
		}},
		events: []json.RawMessage{
			issueEvent(key, 6, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, map[string]any{"changed": []string{"status"}}),
		},
	}
	var logs bytes.Buffer
	runner := &outbox{
		pool: pool, records: records, dispatch: client,
		handlers: []intake.Handler{engine, admission},
		log:      slog.New(slog.NewJSONHandler(&logs, nil)),
	}
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("execute the controller's row: %v", err)
	}
	after := recordOf(t, pool, records, key)
	t.Logf("after the controller's row: Dispatch was sent %v at %v and shows %s at %d; the record of %s stands at %s %s (Dispatch %s)",
		client.statuses, client.at, client.issue.Status, client.issue.LastSeq, key, after.Phase, after.Status, after.DispatchStatus)
	if len(client.statuses) != 1 || client.statuses[0] != "backlog" || len(client.at) != 1 || client.at[0] != 6 {
		t.Errorf("the controller's backlog on %s, counted at its reading 5, was sent %v at %v over the daemon's own testing at 6: want it written once, backlog at 6 (the newest sequence)",
			key, client.statuses, client.at)
	}
	echo := func(id string, status string, seq int64) {
		t.Helper()
		fact := intake.OwnStatusWrite(dispatch.Issue{Key: key, Project: "LEGION", Status: status, Title: key, ResolvedRepo: "acme/widgets", LastSeq: seq, HandedOver: true}, "", "")
		if _, err := intake.ApplyFact(ctx, pool, "dispatch", id, fact, engine, admission); err != nil {
			t.Fatalf("apply the echo of %s at %d: %v", status, seq, err)
		}
		got := recordOf(t, pool, records, key)
		t.Logf("after the echo of %s at %d: the record of %s stands at %s %s (Dispatch %s)", status, seq, key, got.Phase, got.Status, got.DispatchStatus)
		if got.Status != "backlog" || record.InLegionsWork(got) {
			t.Errorf("after the echo of %s at sequence %d, the record of %s stands at %s %s: want backlog, out of Legion's work, as the controller decided", status, seq, key, got.Phase, got.Status)
		}
	}
	echo("echo-6-testing", "testing", 6)
	if client.issue.LastSeq >= 7 {
		echo("echo-7-backlog", client.issue.Status, client.issue.LastSeq)
	}
}
