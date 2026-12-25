package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

var scrum = dispatch.Actor{Kind: "session", ID: "scrum"}

func parkedRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	parkRoot(t, pool, "LEGION-ROOT")
}

func parkRoot(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	parkedRootAt(t, pool, key, "backlog")
}

func parkedRootAt(t *testing.T, pool *pgxpool.Pool, key, status string) {
	t.Helper()
	until := fixedNow.Add(72 * time.Hour)
	putIssue(t, pool, record.Issue{Key: key, Tree: key, Project: testProject, Title: "root", Phase: phase.Done,
		Generation: 1, Status: status, Rank: "A", HandedOver: true, LingerUntil: &until, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
}

func assertNoDecisionControllerNotice(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if got := controllerNotices(t, pool); len(got) != 0 {
		t.Fatalf("controller notices = %#v, want none for the decision", got)
	}
}

func architectStartRows(t *testing.T, pool *pgxpool.Pool) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, effect := range effects(t, pool) {
		if start, ok := effect.payload.(record.SuperviseRequest); ok && start.Op == "start" && start.Role == claim.RoleArchitect {
			starts = append(starts, start)
		}
	}
	return starts
}

func architectStartTasks(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var tasks []string
	for _, start := range architectStartRows(t, pool) {
		tasks = append(tasks, start.Task)
	}
	return tasks
}

func readmitRoot(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	readmit(t, pool, admission, "LEGION-ROOT")
}

func readmit(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	apply(t, pool, admission, "readmitted", intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "A", HandedOver: true}, admission.engine)
}

func TestAnAnswerOnAParkedRootChangesNoStatus(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkedRootAt(t, pool, "LEGION-ROOT", status)
			fact := intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: record.AskQuestion, State: "answered", Actor: alice}
			for _, duplicate := range []bool{false, true} {
				got, err := applyRankedFact(t, t.Context(), pool, "dispatch", "dispatch-41", fact, admission.engine, admission)
				if err != nil || got.Refusal != nil || got.Duplicate != duplicate {
					t.Fatalf("apply the answer: %+v, %v; want no error or refusal and duplicate=%t", got, err, duplicate)
				}
			}
			if root := issue(t, pool, fact.Key); root.Status != status || root.Phase != phase.Done {
				t.Fatalf("answer moved root to %s at %s; want %s at done", root.Status, root.Phase, status)
			}
			for _, row := range effects(t, pool) {
				switch row.kind {
				case record.OutboxKindDispatchStatus, record.OutboxKindSupervise:
					t.Fatalf("answer queued %s (%+v); want no status write or start", row.kind, row.payload)
				}
			}
			assertNoDecisionControllerNotice(t, pool)
		})
	}
}

func TestNoRestartAskIsOpenedForAnyAnswer(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			const key = "LEGION-820"
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkedRootAt(t, pool, key, status)
			for i, fact := range []intake.Fact{
				intake.DispatchAskClosed{Key: key, Ask: "ask-q", Kind: record.AskQuestion, State: "answered", Actor: alice},
				intake.DispatchAskClosed{Key: key, Ask: "ask-r", Kind: record.AskQuestion, State: "resolved", Actor: alice},
				intake.DispatchAskClosed{Key: key, Ask: "ask-a", Kind: record.AskApproval, State: "answered", Actor: alice},
				intake.DispatchAskReply{Key: key, Ask: "ask-r", WaitingOn: "agent", Actor: alice, Comment: "reply-1"},
			} {
				if _, err := applyRankedFact(t, t.Context(), pool, "dispatch", fmt.Sprintf("dispatch-%d", 40+i), fact, admission.engine, admission); err != nil {
					t.Fatal(err)
				}
			}
			var count int
			if err := pool.QueryRow(t.Context(), "select count(*) from outbox where issue = $1 and kind = 'person_ask'", key).Scan(&count); err != nil || count != 0 {
				t.Fatalf("decisions queued %d Dispatch asks, %v; want none", count, err)
			}
		})
	}
}

func TestAPersonsAnswerOnAParkedTreeIsKeptWithoutNotifyingTheController(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		actor    dispatch.Actor
		kind     string
		wantKept int
	}{
		{"session is not a person", scrum, record.AskQuestion, 0},
		{"person", alice, record.AskQuestion, 1},
		{"approval is handled by the gate", alice, record.AskApproval, 0},
		{"unknown ask kind", alice, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkedRoot(t, pool)
			const key, ask = "LEGION-ROOT", "ask-1"
			fact := intake.DispatchAskClosed{Key: key, Ask: ask, Kind: tc.kind, State: "answered", Actor: tc.actor}
			for range 2 {
				if _, err := applyRankedFact(t, t.Context(), pool, "dispatch", "dispatch-41", fact, admission.engine, admission); err != nil {
					t.Fatal(err)
				}
			}
			inTx(t, pool, func(tx pgx.Tx) {
				kept, err := record.NewStore().ParkedDecisions(t.Context(), tx, key)
				if err != nil || len(kept) != tc.wantKept {
					t.Fatalf("kept decisions = %+v, %v; want %d", kept, err, tc.wantKept)
				}
				if len(kept) > 0 && (kept[0].Ref != "dispatch://LEGION-ROOT/ask/ask-1" || kept[0].Decision != record.DecisionAskAnswered) {
					t.Fatalf("kept decision = %+v; want the person's answer on ask-1", kept[0])
				}
			})
			assertNoDecisionControllerNotice(t, pool)
		})
	}
}

func TestAPersonsResolutionAndRepliesAreKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	parkedRoot(t, pool)
	for id, fact := range map[string]intake.Fact{
		"dispatch-51": intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: "question", State: "resolved", Actor: alice},
		"dispatch-52": intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-2", WaitingOn: "agent", Actor: alice, Comment: "c-2"},
		"dispatch-53": intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-3", WaitingOn: "agent", Actor: alice},
		"dispatch-54": intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-4", WaitingOn: "", Actor: alice, Comment: "c-4"},
		"dispatch-55": intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-5", WaitingOn: "human", Actor: alice, Comment: "c-5"},
	} {
		if _, err := applyRankedFact(t, ctx, pool, "dispatch", id, fact, admission.engine, admission); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
	}
	assertNoDecisionControllerNotice(t, pool)
	kept := keptDecisionsOfTree(t, pool, "LEGION-ROOT")
	got := make(map[string]record.DecisionKind, len(kept))
	for _, decision := range kept {
		if decision.Issue != "LEGION-ROOT" || decision.Actor != "user:alice" {
			t.Fatalf("kept decision = %+v, want a decision by alice on LEGION-ROOT", decision)
		}
		got[decision.Ref] = decision.Decision
	}
	want := map[string]record.DecisionKind{
		"dispatch://LEGION-ROOT/ask/ask-1":   record.DecisionAskResolved,
		"dispatch://LEGION-ROOT/comment/c-2": record.DecisionAskReply,
		"dispatch://LEGION-ROOT/ask/ask-3":   record.DecisionAskReply,
		"dispatch://LEGION-ROOT/comment/c-4": record.DecisionAskReply,
	}
	if len(kept) != len(want) || !reflect.DeepEqual(got, want) {
		t.Fatalf("kept = %v, want %v: a reply naming no comment is kept under its ask", got, want)
	}
}

func TestAPersonsReplyOnAParkedChildIsKeptUnderTheChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	parkedRoot(t, pool)
	root := "LEGION-ROOT"
	putIssue(t, pool, record.Issue{Key: "LEGION-KID", Tree: root, Parent: &root, Project: testProject, Title: "kid", Phase: phase.Planning,
		Generation: 1, Status: "in_progress", Rank: "B", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "dispatch-61",
		intake.DispatchAskReply{Key: "LEGION-KID", Ask: "ask-9", WaitingOn: "agent", Actor: alice, Comment: "c-9"}, admission.engine, admission); err != nil {
		t.Fatalf("apply the reply: %v", err)
	}
	assertNoDecisionControllerNotice(t, pool)
	kept := keptDecisionsOfTree(t, pool, root)
	if len(kept) != 1 || kept[0].Issue != "LEGION-KID" || kept[0].Ref != "dispatch://LEGION-KID/comment/c-9" ||
		kept[0].Decision != record.DecisionAskReply || kept[0].Actor != "user:alice" {
		t.Fatalf("kept decisions = %+v; want the person's reply under LEGION-KID", kept)
	}
}

func TestAnAnswerOnARunningTreeKeepsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	seedSlotted(t, pool, "LEGION-ROOT", "A")
	for id, fact := range map[string]intake.Fact{
		"dispatch-71": intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice},
		"dispatch-72": intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-1", WaitingOn: "agent", Actor: scrum, Comment: "c-1"},
		"dispatch-73": intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-1", WaitingOn: "agent", Actor: alice, Comment: "c-2"},
	} {
		if _, err := applyRankedFact(t, ctx, pool, "dispatch", id, fact, admission.engine, admission); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
	}
	assertNoDecisionControllerNotice(t, pool)
	if got := keptDecisionsOfTree(t, pool, "LEGION-ROOT"); len(got) != 0 {
		t.Fatalf("kept decisions = %+v; want none on a running tree", got)
	}
}

func TestABacklogRootSetToTodoStartsItsArchitectOnceWithTheKeptAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	parkedRoot(t, pool)
	if _, err := applyRankedFact(t, ctx, pool, "dispatch", "dispatch-41",
		intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice}, admission.engine, admission); err != nil {
		t.Fatalf("apply the answer: %v", err)
	}
	readmitRoot(t, pool, admission)
	readmitRoot(t, pool, admission)
	starts := architectStartRows(t, pool)
	if len(starts) != 1 || starts[0].Task != architectStart(t, pool, admission, "LEGION-ROOT",
		"While nobody in LEGION-ROOT's tree could hear it, a person decided on the tree: "+
			"dispatch://LEGION-ROOT/ask/ask-1 (ask-answered by user:alice). Read each before you continue.") {
		t.Fatalf("architect starts %#v, want one naming dispatch://LEGION-ROOT/ask/ask-1", starts)
	}
	if kept := starts[0].Kept; kept == nil || len(kept.Decisions) != 1 || kept.Decisions[0].Ref != "dispatch://LEGION-ROOT/ask/ask-1" ||
		!kept.Decisions[0].At.Equal(fixedNow) || kept.Approved != 0 {
		t.Fatalf("the start's kept record %#v, want the one decision it named, at %s", kept, fixedNow)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if kept, err := record.NewStore().ParkedDecisions(ctx, tx, "LEGION-ROOT"); err != nil || len(kept) != 1 {
			t.Fatalf("kept after the start %#v, %v; want the decision still kept until the start is delivered", kept, err)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestADecisionWhileARootWaitsForItsSlotIsNamedAtItsStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(&logged, nil)))
	seedSlotted(t, pool, "LEGION-751", "A")
	parkedRoot(t, pool)
	readmitRoot(t, pool, admission)
	if tasks := architectStartTasks(t, pool); len(tasks) != 0 {
		t.Fatalf("architect starts' tasks %q, want none while the root waits for its slot", tasks)
	}
	for id, fact := range map[string]intake.Fact{
		"dispatch-81": intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-1", WaitingOn: "agent", Actor: alice, Comment: "c-1"},
		"dispatch-82": intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-1", WaitingOn: "agent", Actor: scrum, Comment: "c-2"},
	} {
		if _, err := applyRankedFact(t, ctx, pool, "dispatch", id, fact, admission.engine, admission); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
	}
	assertNoDecisionControllerNotice(t, pool)
	if n := strings.Count(logged.String(), `msg="workflow: a person's decision is kept for the next architect start"`); n != 1 {
		t.Fatalf("log %q; want the person's reply logged as kept once", logged.String())
	}
	apply(t, pool, admission, "busy-parked", intake.DispatchIssue{Key: "LEGION-751", ResolvedRepo: "acme/widgets", Seq: 7, Type: "issue.updated",
		Status: "backlog", Title: "LEGION-751", Rank: "A", HandedOver: true}, admission.engine)
	tasks := architectStartTasks(t, pool)
	if len(tasks) != 1 || tasks[0] != architectStart(t, pool, admission, "LEGION-ROOT",
		"While nobody in LEGION-ROOT's tree could hear it, a person decided on the tree: "+
			"dispatch://LEGION-ROOT/comment/c-1 (ask-reply by user:alice). Read each before you continue.") {
		t.Fatalf("architect starts' tasks %q, want one naming dispatch://LEGION-ROOT/comment/c-1", tasks)
	}
}

const tokenRoot = "LEGION-901"

func closedThroughToken(t *testing.T, ask, kind string, seq int64, actor map[string]any) intake.Fact {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"id": 900 + seq, "issue_key": tokenRoot, "seq": seq, "type": "ask.resolved", "notify": true,
		"created_at": "2026-12-22T00:00:00Z", "actor": actor, "payload": map[string]any{"id": ask, "kind": record.AskQuestion, "state": "resolved",
			"resolution": map[string]any{"kind": kind, "reason": "Settled in the call.", "actor": actor, "at": "2026-12-22T00:00:00Z"}}})
	if err != nil {
		t.Fatal(err)
	}
	fact, unread, err := intake.DecodeDispatchEvent(testProject, tokenRoot, raw)
	if err != nil || fact == nil || len(unread) != 0 {
		t.Fatalf("the ask.resolved of %s decodes to %#v, unread %q, %v; want a close", ask, fact, unread, err)
	}
	return fact
}

func TestAPersonsCloseThroughTheirTokenIsKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	person := map[string]any{"kind": "user", "id": "alice", "proven": true,
		"act": map[string]any{"session": "ses-alice-agent", "session_proven": true, "scopes": []string{"person"}}}
	session := map[string]any{"kind": "session", "id": scrum.ID}
	assertKeptClose := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		assertNoDecisionControllerNotice(t, pool)
		kept := keptDecisionsOfTree(t, pool, tokenRoot)
		if len(kept) != 1 || kept[0].Issue != tokenRoot || kept[0].Ref != "dispatch://"+tokenRoot+"/ask/ask-1" ||
			kept[0].Decision != record.DecisionAskResolved || kept[0].Actor != "user:alice" {
			t.Fatalf("kept decisions = %+v; want only alice's close of ask-1 on %s", kept, tokenRoot)
		}
	}
	t.Run("a parked tree", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		parkRoot(t, pool, tokenRoot)
		for id, fact := range map[string]intake.Fact{
			"dispatch-91": closedThroughToken(t, "ask-1", "resolved", 91, person),
			"dispatch-92": closedThroughToken(t, "ask-2", "retracted", 92, session),
		} {
			if _, err := applyRankedFact(t, ctx, pool, "dispatch", id, fact, admission.engine, admission); err != nil {
				t.Fatalf("apply %s: %v", id, err)
			}
		}
		assertKeptClose(t, pool)
	})
	t.Run("a root that waits for its slot", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		seedSlotted(t, pool, "LEGION-751", "A")
		parkRoot(t, pool, tokenRoot)
		readmit(t, pool, admission, tokenRoot)
		for id, fact := range map[string]intake.Fact{
			"dispatch-93": closedThroughToken(t, "ask-1", "retracted", 93, person),
			"dispatch-94": closedThroughToken(t, "ask-2", "resolved", 94, session),
		} {
			if _, err := applyRankedFact(t, ctx, pool, "dispatch", id, fact, admission.engine, admission); err != nil {
				t.Fatalf("apply %s: %v", id, err)
			}
		}
		assertKeptClose(t, pool)
	})
}

func TestADecisionOnARootThatWaitsForNoSlotKeepsNothing(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-ROOT", Tree: "LEGION-ROOT", Project: testProject, Title: "root", Generation: 1,
		Status: "todo", Rank: "A", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	awaiting := root
	awaiting.Phase, awaiting.Awaiting = phase.AwaitingPerson, &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 3}}
	slotted := root
	slotted.Phase = phase.Admitted
	for _, tc := range []struct {
		name  string
		issue record.Issue
		slot  bool
	}{
		{"a root waiting on a person that a person set to todo", awaiting, false},
		{"a slotted root still at todo", slotted, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			putIssue(t, pool, tc.issue)
			if tc.slot {
				inTx(t, pool, func(tx pgx.Tx) {
					if err := record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: tc.issue.Key, Index: 0, AdmittedAt: fixedNow}); err != nil {
						t.Fatalf("give the root its slot: %v", err)
					}
				})
			}
			for _, step := range []struct {
				id   string
				fact intake.Fact
			}{
				{"dispatch-91", intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-1", WaitingOn: "agent", Actor: alice, Comment: "c-1"}},
				{"dispatch-92", intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-2", Kind: "question", State: "answered", Actor: alice}},
			} {
				if _, err := applyRankedFact(t, ctx, pool, "dispatch", step.id, step.fact, admission.engine, admission); err != nil {
					t.Fatalf("apply %s: %v", step.id, err)
				}
			}
			assertNoDecisionControllerNotice(t, pool)
			if got := keptDecisionsOfTree(t, pool, "LEGION-ROOT"); len(got) != 0 {
				t.Fatalf("kept decisions = %+v; want none for a root that waits for no slot", got)
			}
		})
	}
}

func TestARetriedRowTellsTheArchitectEachKeptDecisionOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	parkedRoot(t, pool)
	refs := []string{"dispatch://LEGION-ROOT/ask/ask-1", "dispatch://LEGION-ROOT/comment/c-1"}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		for i, ref := range refs {
			if err := records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-ROOT", Ref: ref,
				Decision: record.DecisionAskAnswered, Actor: "user:alice", At: fixedNow.Add(time.Duration(i) * time.Minute)}); err != nil {
				t.Fatalf("keep the decision %s: %v", ref, err)
			}
		}
	})
	readmitRoot(t, pool, admission)

	var id int64
	if err := pool.QueryRow(ctx, `select id from outbox where kind = 'supervise' and issue = 'LEGION-ROOT'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`).Scan(&id); err != nil {
		t.Fatalf("read the architect start row: %v", err)
	}
	row, claimed := keptClaim(t, pool, id)
	if !claimed {
		t.Fatalf("the lane could not claim the architect start %d", id)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().RetryOutbox(ctx, tx, id, row.LeaseToken, fixedNow, "a delivery is already pending", nil); err != nil {
			t.Fatalf("leave the architect start row for its backoff: %v", err)
		}
	})
	apply(t, pool, admission, "another-pass", intake.DispatchIssue{Key: "LEGION-OTHER", ResolvedRepo: "acme/widgets",
		Seq: 1, Type: "issue.updated", Status: "todo", Title: "not Legion's", Rank: "Z"}, admission.engine)

	starts := architectStartRows(t, pool)
	if len(starts) != 1 {
		t.Fatalf("architect starts %#v, want the one retried row", starts)
	}
	for _, ref := range refs {
		if named := strings.Count(starts[0].Task, ref); named != 1 {
			t.Fatalf("the retried row's task names %s %d times, want once:\n%q", ref, named, starts[0].Task)
		}
	}
	if kept := starts[0].Kept; kept == nil || len(kept.Decisions) != len(refs) {
		t.Fatalf("the retried row's kept record %#v, want one mark for each of %v", kept, refs)
	}
	var attempts int
	if err := pool.QueryRow(ctx, `select attempts from outbox where id = $1`, id).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("the row's attempts = %d, %v; want the one retry this test made", attempts, err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		decisions, _, err := record.NewStore().UnclaimedKept(ctx, tx, "LEGION-ROOT")
		if err != nil || len(decisions) != 0 {
			t.Fatalf("unclaimed decisions of the tree = %#v, %v; want none: the retried row holds them all", decisions, err)
		}
	})
}

func TestARootReadmittedOnAnOlderApprovalIsToldBothVersions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		approved int
		gate     config.DesignGate
		decision bool
	}{
		{"an approval of an older version, kept", 3, config.DesignGateRootIssues, true},
		{"an approval of an older version, found by the walk", 3, config.DesignGateRootIssues, false},
		{"an approval of the latest version", 4, config.DesignGateRootIssues, true},
		{"gates.design off", 3, config.DesignGateOff, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: func() time.Time { return fixedNow }, Steps: tc.gate.Steps()}, nil, workflowtest.Core)
			admission := New(record.NewStore(), engine, 1, testProject, nil)
			admission.now = func() time.Time { return fixedNow }
			parkedRoot(t, pool)
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				if err := records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(tc.approved)}); err != nil {
					t.Fatalf("put the gate: %v", err)
				}
				if tc.decision {
					if err := records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-ROOT", Ref: "dispatch://LEGION-ROOT/spec",
						Decision: record.DecisionDesignApproved, Actor: "user:alice", At: fixedNow}); err != nil {
						t.Fatalf("keep the decision: %v", err)
					}
				}
			})
			readmitRoot(t, pool, admission)
			starts := architectStartRows(t, pool)
			wantApproved, wantLatest := 3, 4
			if tc.approved == 4 || tc.gate == config.DesignGateOff {
				wantApproved, wantLatest = 0, 0
			}
			assertStartApproval(t, starts, record.DesignStepSpec, wantApproved, wantLatest)
			if !strings.HasSuffix(starts[0].Task, architectStart(t, pool, admission, "LEGION-ROOT", "")) {
				t.Fatalf("start task lost the root's first task: %q", starts[0].Task)
			}
			if strings.Contains(starts[0].Task, "dispatch://LEGION-ROOT/spec (design-approved by user:alice)") != tc.decision {
				t.Fatalf("start task %q: want the kept approval = %t", starts[0].Task, tc.decision)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				if gates, err := records.GatesOf(ctx, tx, "LEGION-ROOT"); err != nil || len(gates) != 0 {
					t.Fatalf("gates after the re-admission = %#v, %v; want them cleared with the old generation", gates, err)
				}
				if approved, latest, err := records.ReadmittedApproval(ctx, tx, "LEGION-ROOT"); err != nil || approved != wantApproved || latest != wantLatest {
					t.Fatalf("kept approval after the start = %d, %d, %v; want %d, %d, which only the start's delivery forgets",
						approved, latest, err, wantApproved, wantLatest)
				}
			})
		})
	}
}

func TestAReadmissionKeepsOrDropsTheApprovalAnEarlierKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		policy config.DesignGate
		gate   *record.DesignGate
		keeps  bool
	}{
		{"an armed gate approved at its latest version", config.DesignGateRootIssues,
			&record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(4)}, false},
		{"an armed gate approved at no version", config.DesignGateRootIssues, &record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4}, false},
		{"an armed policy and no gate", config.DesignGateRootIssues, nil, true},
		{"gates.design off and no gate", config.DesignGateOff, nil, false},
		{"gates.design off and a stale approval", config.DesignGateOff,
			&record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(3)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: func() time.Time { return fixedNow }, Steps: tc.policy.Steps()}, nil, workflowtest.Core)
			admission := New(record.NewStore(), engine, 1, testProject, nil)
			admission.now = func() time.Time { return fixedNow }
			parkedRoot(t, pool)
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				if err := records.KeepReadmittedApproval(ctx, tx, "LEGION-ROOT", record.KeptApproval{Step: record.DesignStepSpec, Approved: 2, Latest: 3}); err != nil {
					t.Fatalf("keep the earlier re-admission's pair: %v", err)
				}
				if tc.gate != nil {
					if err := records.PutGate(ctx, tx, *tc.gate); err != nil {
						t.Fatalf("put the gate: %v", err)
					}
				}
			})
			readmitRoot(t, pool, admission)
			want := 0
			if tc.keeps {
				want = 2
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if approved, _, err := record.NewStore().ReadmittedApproval(ctx, tx, "LEGION-ROOT"); err != nil || approved != want {
					t.Fatalf("kept approval after the re-admission = %d, %v; want %d", approved, err, want)
				}
			})
		})
	}
}

func TestARootReadmittedTwiceWithNoStartDeliveredIsStillToldBothVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }, Steps: config.DesignGateRootIssues.Steps()}, nil, workflowtest.Core)
	admission := New(record.NewStore(), engine, 1, testProject, nil)
	admission.now = func() time.Time { return fixedNow }
	parkedRoot(t, pool)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(3)}); err != nil {
			t.Fatalf("put the gate: %v", err)
		}
	})
	readmitRoot(t, pool, admission)
	assertStartApproval(t, architectStartRows(t, pool), record.DesignStepSpec, 3, 4)
	if _, err := pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("finish the first start without delivering: %v", err)
	}
	if _, err := pool.Exec(ctx, "delete from slots"); err != nil {
		t.Fatalf("free the slot: %v", err)
	}
	parkedRoot(t, pool)
	apply(t, pool, admission, "readmitted-again", intake.DispatchIssue{Key: "LEGION-ROOT", ResolvedRepo: "acme/widgets", Seq: 9, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "A", HandedOver: true}, admission.engine)
	assertStartApproval(t, architectStartRows(t, pool), record.DesignStepSpec, 3, 4)
}

func assertStartApproval(t *testing.T, starts []record.SuperviseRequest, step record.DesignStep, approved, latest int) {
	t.Helper()
	if len(starts) != 1 {
		t.Fatalf("architect starts = %d, want 1", len(starts))
	}
	start := starts[0]
	if approved == 0 {
		if start.Kept != nil && start.Kept.Approved != 0 || strings.Contains(start.Task, "A person approved version") {
			t.Fatalf("unexpected stale approval: %+v in %q", start.Kept, start.Task)
		}
		return
	}
	if kept := start.Kept; kept == nil || kept.Step.OrSpec() != step || kept.Approved != approved || kept.Latest != latest {
		t.Fatalf("kept approval = %+v, want %s versions %d and %d", kept, step, approved, latest)
	}
	for _, detail := range []string{step.Document(), fmt.Sprintf("version %d", approved), fmt.Sprintf("version %d", latest), "dispatch request-approval"} {
		if !strings.Contains(start.Task, detail) {
			t.Errorf("start task %q omits %q", start.Task, detail)
		}
	}
}

func TestTheKeptApprovalOfAReadmittedRootIsThePersonsAndNotTheBasis(t *testing.T) {
	t.Parallel()
	basis := record.GateBasis{Issue: "LEGION-UP", ArtifactID: "artifact-up", Version: 3, Approval: record.EventMark{Seq: 40, At: fixedNow},
		Approver: "user:alice", RegisteredAt: fixedNow}
	personal := record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(2),
		ApprovedMark: record.EventMark{Seq: 3, At: fixedNow}}
	closed := record.CloseBasis(record.OpenOnBasis(personal, basis))
	closed.LatestVersion = 5
	for _, tc := range []struct {
		name     string
		gate     record.DesignGate
		latest   int
		approved int
	}{
		{"a step open on a basis that keeps the person's approval of version 2", record.OpenOnBasis(personal, basis), 4, 2},
		{"a step open on a basis with no person's approval",
			record.OpenOnBasis(record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4}, basis), 0, 0},
		{"a step whose basis a new version closed", closed, 5, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: func() time.Time { return fixedNow }, Steps: config.DesignGateRootIssues.Steps()}, nil, workflowtest.Core)
			admission := New(record.NewStore(), engine, 1, testProject, nil)
			admission.now = func() time.Time { return fixedNow }
			parkedRoot(t, pool)
			seedGate(t, pool, tc.gate)

			readmitRoot(t, pool, admission)

			assertStartApproval(t, architectStartRows(t, pool), record.DesignStepSpec, tc.approved, tc.latest)
			inTx(t, pool, func(tx pgx.Tx) {
				if approved, _, err := record.NewStore().ReadmittedApproval(ctx, tx, "LEGION-ROOT"); err != nil || approved != tc.approved {
					t.Fatalf("kept approval after the re-admission = %d, %v; want %d", approved, err, tc.approved)
				}
			})
		})
	}
}

func assertGateNotice(t *testing.T, pool *pgxpool.Pool, key string, kind record.NoticeKind, actor, ref string) record.Notice {
	t.Helper()
	got := gateNotices(t, pool, key, kind)
	if len(got) != 1 || got[0].Actor != actor || got[0].Ref != ref {
		t.Fatalf("%s notices of %s = %#v, want one naming actor %q and ref %q", kind, key, got, actor, ref)
	}
	return got[0]
}

func TestAGateOpenedByPolicyNamesNoPerson(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }, Steps: config.DesignGateOff.Steps()}, nil, workflowtest.Core)
	admission := New(record.NewStore(), engine, 1, testProject, nil)
	admission.now = func() time.Time { return fixedNow }
	seedSlotted(t, pool, "LEGION-4020", "A")
	if _, err := applyRankedFact(t, context.Background(), pool, "api", "registered-off",
		intake.GateRegistered{Issue: "LEGION-4020", ArtifactID: "artifact-root", Version: 3, ApprovedVersion: 3, ReviewedBy: alice}, engine, admission); err != nil {
		t.Fatalf("register the gate: %v", err)
	}
	assertGateNotice(t, pool, "LEGION-4020", "design-approved", "", "dispatch://LEGION-4020/spec")
}

func TestARegistrationAlreadyReviewedNamesTheReviewer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.GateRegistered
		kind record.NoticeKind
	}{
		{"approved", intake.GateRegistered{Issue: "LEGION-4021", ArtifactID: "artifact-root", Version: 3, ApprovedVersion: 3, ReviewedBy: alice}, "design-approved"},
		{"changes requested", intake.GateRegistered{Issue: "LEGION-4021", ArtifactID: "artifact-root", Version: 3, ChangesRequestedVersion: 3,
			ChangesReason: "name the rollback path", ReviewedBy: alice}, "design-changes-requested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			seedSlotted(t, pool, "LEGION-4021", "A")
			if _, err := applyRankedFact(t, context.Background(), pool, "api", "registered", tc.fact, admission.engine, admission); err != nil {
				t.Fatalf("register the gate: %v", err)
			}
			assertGateNotice(t, pool, "LEGION-4021", tc.kind, "user:alice", "dispatch://LEGION-4021/spec")
		})
	}
}

func TestASpecDecisionNoticeNamesWhoMadeItAndWhere(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.DispatchArtifact
		kind record.NoticeKind
	}{
		{"approved", intake.DispatchArtifact{Key: "LEGION-4022", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 3, Actor: alice}, "design-approved"},
		{"changes requested", intake.DispatchArtifact{Key: "LEGION-4022", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 3,
			Reason: "name the rollback path", Actor: alice}, "design-changes-requested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			seedSlotted(t, pool, "LEGION-4022", "A")
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutGate(context.Background(), tx, record.DesignGate{Issue: "LEGION-4022", ArtifactID: "artifact-root", LatestVersion: 3}); err != nil {
					t.Fatalf("put the gate: %v", err)
				}
			})
			if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "review", tc.fact, admission.engine, admission); err != nil {
				t.Fatalf("apply the review: %v", err)
			}
			notice := assertGateNotice(t, pool, "LEGION-4022", tc.kind, "user:alice", "dispatch://LEGION-4022/spec")
			if notice.Version != 3 || (tc.fact.Reason != "" && notice.Reason != tc.fact.Reason) {
				t.Fatalf("notice %#v, want version 3 and the person's reason %q", notice, tc.fact.Reason)
			}
		})
	}
}

func TestARootManuallyRestartedAfterApprovalIsToldNoStaleApproval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	parkedRoot(t, pool)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 3,
			ApprovedVersion: new(2)}); err != nil {
			t.Fatalf("put the gate: %v", err)
		}
	})
	approval := intake.DispatchArtifact{Key: "LEGION-ROOT", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved,
		Version: 3, Mark: record.EventMark{Seq: 4, At: fixedNow}, Actor: alice}
	if _, err := applyRankedFact(t, ctx, pool, "dispatch", "approved", approval, admission.engine, admission); err != nil {
		t.Fatalf("apply the person's approval: %v", err)
	}
	if root := issue(t, pool, "LEGION-ROOT"); root.Status != "backlog" || root.Phase != phase.Done {
		t.Fatalf("root after approval stands at %s in %s; want backlog at done", root.Status, root.Phase)
	}
	if writes := statusWritesOf(t, pool, "LEGION-ROOT"); len(writes) != 0 {
		t.Fatalf("approval queued status writes for LEGION-ROOT = %#v; want none", writes)
	}
	if starts := architectStartRows(t, pool); len(starts) != 0 {
		t.Fatalf("approval queued architect starts %#v; want none before the person sets todo", starts)
	}
	assertNoDecisionControllerNotice(t, pool)
	readmitRoot(t, pool, admission)
	starts := architectStartRows(t, pool)
	if len(starts) != 1 {
		t.Fatalf("architect starts %#v, want one", starts)
	}
	if starts[0].Task != architectStart(t, pool, admission, "LEGION-ROOT", "") || (starts[0].Kept != nil && starts[0].Kept.Approved != 0) {
		t.Fatalf("the start's task %q (kept %#v) names an approval pair, want the root's own first task alone: the person approved the latest version",
			starts[0].Task, starts[0].Kept)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if approved, latest, err := record.NewStore().ReadmittedApproval(ctx, tx, "LEGION-ROOT"); err != nil || approved != 0 || latest != 0 {
			t.Fatalf("kept approval after the re-admission = %d, %d, %v; want none", approved, latest, err)
		}
	})
}
