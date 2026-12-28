package admit

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestNativeVerifyingRootKeepsVerifiedAndManualCloseDistinct(t *testing.T) {
	for _, verified := range []bool{false, true} {
		name := "manual"
		if verified {
			name = "verified"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			admission.engine.UseTaskSynchronize()
			const root = "LEGION-CLOSE-KIND"
			putIssue(t, pool, record.Issue{
				Key: root, Tree: root, Project: testProject, Title: name, Rank: "A", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Phase: phase.Verifying, OwnState: record.IssueVerifying, Generation: 3,
				Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 15,
			})
			var requestID int64
			inTx(t, pool, func(tx pgx.Tx) {
				var err error
				requestID, err = record.NewStore().PutDefect(t.Context(), tx, record.Defect{
					Issue: root, Generation: 3, Kind: record.DefectKindRequest,
					Text: "A separately kept request", Role: record.RequesterPerson, Person: "alice", ReportedAt: fixedNow,
				})
				if err != nil {
					t.Fatal(err)
				}
			})
			fact := intake.DispatchIssue{
				Key: root, Type: "issue.closed", Seq: 16, Status: "done", StatusChanged: true, Title: name, Rank: "A",
				HandedOver: true, ResolvedRepo: "acme/widgets", PersonActor: "alice",
			}
			if verified {
				fact.VerifiedCloseAt = new(fixedNow)
			}
			apply(t, pool, admission, "dispatch-16", fact, admission.engine)
			if got := issue(t, pool, root); got.Status != "done" || (got.ClosedOnChecksAt != nil) != verified {
				t.Fatalf("close status or disposition was lost: %+v", got)
			}
			var manualNotice bool
			for _, effect := range effects(t, pool) {
				post, ok := effect.payload.(record.MessagePost)
				manualNotice = manualNotice || ok && strings.Contains(post.Body, "A person closed "+root)
			}
			var open bool
			inTx(t, pool, func(tx pgx.Tx) {
				defect, err := record.NewStore().Defect(context.Background(), tx, root, requestID)
				if err != nil || defect == nil {
					t.Fatalf("read the existing request: %+v, %v", defect, err)
				}
				open = defect.Open()
			})
			if manualNotice == verified || open != verified {
				t.Fatalf("%s close produced a manual notice=%t and left the request open=%t", name, manualNotice, open)
			}
		})
	}
}

func TestNativeNextChangeRootManualCloseIsAppliedOnce(t *testing.T) {
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.engine.UseTaskSynchronize()
	const root = "LEGION-507"
	putIssue(t, pool, record.Issue{
		Key: root, Tree: root, Project: testProject, Title: root, Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Phase: phase.Implementing, OwnState: record.IssueAdmitted, Generation: 3, NextChange: 3,
		ClosedOnChecksAt: new(fixedNow), Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 15,
	})
	records := record.NewStore()
	requests := make(map[string]int64)
	inTx(t, pool, func(tx pgx.Tx) {
		for _, person := range []string{"alice", "bob"} {
			id, err := records.PutDefect(t.Context(), tx, record.Defect{
				Issue: root, Generation: 3, Kind: record.DefectKindRequest,
				Text: person + "'s request", Role: record.RequesterPerson, Person: person, ReportedAt: fixedNow,
			})
			if err != nil {
				t.Fatal(err)
			}
			requests[person] = id
		}
	})
	const closeEvent = `{
		"id":116,"seq":16,"type":"issue.closed","issue_key":"LEGION-507","notify":false,
		"actor":{"kind":"user","id":"alice"},
		"payload":{"key":"LEGION-507","status":"done","title":"LEGION-507","rank":"A","labels":["legion"],
			"resolved_repo":"acme/widgets","closed_at":"2026-12-10T12:00:00Z",
			"close":{"disposition":"ordinary","request_id":null}}
	}`
	fact, unread, err := intake.DecodeDispatchEvent(testProject, root, []byte(closeEvent))
	if err != nil || fact == nil || len(unread) != 0 {
		t.Fatalf("decode close event: fact=%+v, unread=%v, err=%v", fact, unread, err)
	}
	for _, receipt := range []string{"dispatch-116", "replay-dispatch-116"} {
		result, err := applyRankedFact(t, t.Context(), pool, "dispatch", receipt, fact, admission.engine, admission)
		if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
			t.Fatalf("apply close receipt %s: %+v, %v", receipt, result, err)
		}
		notices := 0
		for _, effect := range effects(t, pool) {
			if post, ok := effect.payload.(record.MessagePost); ok && effect.issue == root && strings.Contains(post.Body, "A person closed "+root) {
				notices++
			}
		}
		if notices != 1 {
			t.Fatalf("manual close yielded %d notices after receipt %s, want 1", notices, receipt)
		}
	}
	if got := issue(t, pool, root); got.Status != record.DoneStatus || got.ClosedOnChecksAt != nil || got.NextChange != 0 {
		t.Fatalf("manual close left status=%s, verified close=%v, next change=%d", got.Status, got.ClosedOnChecksAt, got.NextChange)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		own, err := records.Defect(t.Context(), tx, root, requests["alice"])
		if err != nil || own == nil || own.WithdrawnAt == nil || own.WithdrawReason != record.DefectClosedByPerson {
			t.Fatalf("closer's request = %+v, %v, want withdrawn by the person", own, err)
		}
		other, err := records.Defect(t.Context(), tx, root, requests["bob"])
		if err != nil || other == nil || !other.Open() {
			t.Fatalf("other person's request = %+v, %v, want still open", other, err)
		}
	})
}
