package api

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// This fixture records part heads and join results through the store. Git ancestry and execution
// of the join are exercised by the whole-daemon test; this test exercises the API's report fence.
func TestSubOwnerCompletionChecksJoinEpochClaimAndRetry(t *testing.T) {
	w := newPlanWorld(t, true)
	w.h.handoffs.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 2, Slug: "plan-md"}
	w.h.handoffs.givePlan(childDoc, 1, nestedPlanBlocks(false)...)
	w.h.handoffs.givePlan(childDoc, 2, nestedPlanBlocks(true)...)
	if answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1); answer.Code != http.StatusOK {
		t.Fatalf("root registers plan = %d %s", answer.Code, answer.Body)
	}
	f, fRun := ownerClaim(t, w, "f", "sub-owner-2")
	g, gRun := ownerClaim(t, w, "g", "sub-owner-3")
	if answer := registerOwnerVersion(w.h, f.grant(t), fRun.ID.String(), 2); answer.Code != http.StatusOK {
		t.Fatalf("F registers parts = %d %s", answer.Code, answer.Body)
	}
	head := strings.Repeat("c", 40)
	var first, current record.OwnerJoin
	if err := store.Transact(context.Background(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		for _, part := range []string{"f1", "f2"} {
			id := storedTaskID(t, tx, records, f.issue, 1, part)
			if err := records.SetPassedHead(ctx, tx, f.issue, 1, part, strings.Repeat("a", 40)); err != nil {
				return err
			}
			if err := records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskDone); err != nil {
				return err
			}
		}
		var made bool
		var err error
		first, made, err = records.BeginOwnerJoin(ctx, tx, fRun.ID, f.token, "legion/f", record.OwnerJoinConfig{})
		if err != nil || !made {
			t.Fatalf("begin first join: made=%v err=%v", made, err)
		}
		first.Head = head
		if applied, err := records.ApplyOwnerJoin(ctx, tx, first, record.OwnerJoinConfig{}); err != nil || !applied {
			t.Fatalf("apply first join: applied=%v err=%v", applied, err)
		}
		current, made, err = records.BeginOwnerJoin(ctx, tx, fRun.ID, f.token, "legion/f-new", record.OwnerJoinConfig{})
		if err != nil || !made {
			t.Fatalf("begin next join: made=%v err=%v", made, err)
		}
		current.Head = head
		if applied, err := records.ApplyOwnerJoin(ctx, tx, current, record.OwnerJoinConfig{}); err != nil || !applied {
			t.Fatalf("apply next join: applied=%v err=%v", applied, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("record join fixtures: %v", err)
	}
	if first.Attempt == current.Attempt {
		t.Fatal("two join results have the same attempt")
	}
	fGrant := f.grant(t)
	request := HandoffCompleteRequest{GrantID: fGrant, OwnerRunID: fRun.ID.String(), OwnerJoinAttempt: current.Attempt,
		Summary: "Parts joined.", Verdict: "pass", Commit: head}
	beforeVersions, beforeTasks := w.versionsOf(t, 1), w.tasksOf(t, 1)
	countOutbox := func() int {
		t.Helper()
		var n int
		if err := w.h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = 'LEGION-209'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	beforeOutbox := countOutbox()
	for _, tc := range []struct {
		name string
		req HandoffCompleteRequest
	}{
		{"old join at same head", func() HandoffCompleteRequest { r := request; r.OwnerJoinAttempt = first.Attempt; return r }()},
		{"sibling grant", func() HandoffCompleteRequest { r := request; r.GrantID = g.grant(t); return r }()},
		{"sibling run ID", func() HandoffCompleteRequest { r := request; r.OwnerRunID = gRun.ID.String(); return r }()},
		{"missing ID", func() HandoffCompleteRequest { r := request; r.OwnerRunID = ""; return r }()},
		{"malformed ID", func() HandoffCompleteRequest { r := request; r.OwnerRunID = "not-an-owner-run"; return r }()},
		{"unrelated handoff record", func() HandoffCompleteRequest { r := request; r.HandoffID = "unrelated"; r.HandoffVersion = 1; return r }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := w.h.requestUnsettled(http.MethodPost, "/legion/v1/handoff/complete", tc.req, nil)
			if answer.Code < 400 || answer.Code >= 500 {
				t.Fatalf("completion = %d %s, want refusal", answer.Code, answer.Body)
			}
			if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, beforeVersions) {
				t.Fatalf("refusal changed plan versions: %+v", got)
			}
			if got := w.tasksOf(t, 1); !reflect.DeepEqual(got, beforeTasks) {
				t.Fatalf("refusal changed tasks: %q", got)
			}
			if got := countOutbox(); got != beforeOutbox {
				t.Fatalf("refusal changed outbox count from %d to %d", beforeOutbox, got)
			}
		})
	}
	answer := w.h.requestUnsettled(http.MethodPost, "/legion/v1/handoff/complete", request, nil)
	if answer.Code != http.StatusOK {
		t.Fatalf("current completion = %d %s, want 200", answer.Code, answer.Body)
	}
	afterOutbox := countOutbox()
	answer = w.h.requestUnsettled(http.MethodPost, "/legion/v1/handoff/complete", request, nil)
	if answer.Code != http.StatusOK || countOutbox() != afterOutbox {
		t.Fatalf("exact retry = %d %s, outbox %d want %d", answer.Code, answer.Body, countOutbox(), afterOutbox)
	}
	request.Summary = "A different report."
	answer = w.h.requestUnsettled(http.MethodPost, "/legion/v1/handoff/complete", request, nil)
	if answer.Code < 400 || answer.Code >= 500 || countOutbox() != afterOutbox {
		t.Fatalf("changed retry = %d %s, outbox %d want %d", answer.Code, answer.Body, countOutbox(), afterOutbox)
	}
}
