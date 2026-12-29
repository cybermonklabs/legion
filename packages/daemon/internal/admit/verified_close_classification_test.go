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
		for _, person := range []string{"alice", "bob", "carol"} {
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

	const parkEvent = `{
		"id":117,"seq":17,"type":"issue.updated","issue_key":"LEGION-507","notify":true,
		"actor":{"kind":"user","id":"bob"},
		"payload":{"key":"LEGION-507","status":"icebox","title":"LEGION-507","rank":"A","labels":["legion"],
			"resolved_repo":"acme/widgets","changed":["status"],"status_move_seq":17}
	}`
	secondClose := strings.NewReplacer(`"id":116`, `"id":118`, `"seq":16`, `"seq":18`, `"id":"alice"`, `"id":"bob"`).Replace(closeEvent)
	for _, step := range []struct {
		id, event, status string
		open              bool
	}{
		{id: "dispatch-117", event: parkEvent, status: "icebox", open: true},
		{id: "dispatch-118", event: secondClose, status: record.DoneStatus},
	} {
		fact, unread, err := intake.DecodeDispatchEvent(testProject, root, []byte(step.event))
		if err != nil || fact == nil || len(unread) != 0 {
			t.Fatalf("decode Bob's %s: fact=%+v, unread=%v, err=%v", step.status, fact, unread, err)
		}
		if result, err := applyRankedFact(t, t.Context(), pool, "dispatch", step.id, fact, admission.engine, admission); err != nil ||
			result.Refusal != nil || result.Unspent || result.Duplicate {
			t.Fatalf("apply Bob's %s: %+v, %v", step.status, result, err)
		}
		if got := issue(t, pool, root); got.DispatchStatus != step.status || got.Generation != 3 || got.NextChange != 0 {
			t.Fatalf("after Bob's %s the record stands at %s, generation %d, next change %d", step.status, got.DispatchStatus, got.Generation, got.NextChange)
		}
		inTx(t, pool, func(tx pgx.Tx) {
			request, err := records.Defect(t.Context(), tx, root, requests["bob"])
			if err != nil || request == nil || request.Open() != step.open {
				t.Fatalf("after Bob's %s his request = %+v, %v, want open=%t", step.status, request, err, step.open)
			}
			if !step.open && (request.WithdrawnAt == nil || request.WithdrawReason != record.DefectClosedByPerson) {
				t.Fatalf("after Bob's close his request = %+v, want withdrawn by the person", request)
			}
			other, err := records.Defect(t.Context(), tx, root, requests["carol"])
			if err != nil || other == nil || !other.Open() {
				t.Fatalf("after Bob's %s Carol's request = %+v, %v, want it still open", step.status, other, err)
			}
		})
	}
}

func TestANativeChildCloseWithdrawsOnlyItsClosingPersonsRequest(t *testing.T) {
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const parent, child = "LEGION-508", "LEGION-509"
	seedSlotted(t, pool, parent, "A")
	putIssue(t, pool, record.Issue{
		Key: child, Tree: parent, Parent: new(parent), Project: testProject, Title: child, Rank: "B",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Phase: phase.Implementing, OwnState: record.IssueAdmitted, Generation: 2, NextChanges: 1,
		Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 15,
	})
	records := record.NewStore()
	requests := make(map[string]int64)
	inTx(t, pool, func(tx pgx.Tx) {
		for _, person := range []string{"bob", "carol"} {
			id, err := records.PutDefect(t.Context(), tx, record.Defect{
				Issue: child, Generation: 1, CarriedBy: 2, Kind: record.DefectKindRequest,
				Role: record.RequesterPerson, Person: person, Text: person + "'s request", ReportedAt: fixedNow,
			})
			if err != nil {
				t.Fatalf("record %s's request: %v", person, err)
			}
			requests[person] = id
		}
	})

	for _, step := range []struct {
		receipt, kind, status, person string
		seq                           int64
		bobOpen                       bool
	}{
		{"alice-close", "issue.closed", record.DoneStatus, "alice", 16, true},
		{"bob-park", "issue.updated", "icebox", "bob", 17, true},
		{"bob-close", "issue.closed", record.DoneStatus, "bob", 18, false},
	} {
		fact := intake.DispatchIssue{
			Key: child, Parent: parent, Seq: step.seq, Type: step.kind, Status: step.status, PersonActor: step.person,
			Title: child, Rank: "B", ResolvedRepo: "acme/widgets", StatusChanged: true, StatusMoveSeq: step.seq,
		}
		result, err := applyRankedFact(t, t.Context(), pool, "dispatch", step.receipt, fact, admission.engine, admission)
		if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
			t.Fatalf("apply %s: %+v, %v", step.receipt, result, err)
		}
		got := issue(t, pool, child)
		if got.DispatchStatus != step.status || got.Generation != 2 || got.NextChanges != 1 || got.Parent == nil || *got.Parent != parent {
			t.Fatalf("%s left the child at %+v, want Dispatch status %s in its original change and under %s", step.receipt, got, step.status, parent)
		}
		inTx(t, pool, func(tx pgx.Tx) {
			bob, err := records.Defect(t.Context(), tx, child, requests["bob"])
			if err != nil || bob == nil || bob.Open() != step.bobOpen {
				t.Fatalf("%s left Bob's request at %+v, %v, want open=%t", step.receipt, bob, err, step.bobOpen)
			}
			if !step.bobOpen && bob.WithdrawReason != record.DefectClosedByPerson {
				t.Fatalf("%s withdrew Bob's request with reason %q, want %q", step.receipt, bob.WithdrawReason, record.DefectClosedByPerson)
			}
			carol, err := records.Defect(t.Context(), tx, child, requests["carol"])
			if err != nil || carol == nil || !carol.Open() {
				t.Fatalf("%s left Carol's request at %+v, %v, want it open", step.receipt, carol, err)
			}
		})
	}
}
