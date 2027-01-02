package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	"reflect"
	"slices"
=======
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

var scrum = dispatch.Actor{Kind: "session", ID: "scrum"}

func parkedRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	parkRoot(t, pool, "LEGION-ROOT", "backlog")
}

func parkRoot(t *testing.T, pool *pgxpool.Pool, key, status string) {
	t.Helper()
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	parkRootIn(t, pool, key, "backlog")
=======
	until := fixedNow.Add(72 * time.Hour)
	putIssue(t, pool, record.Issue{Key: key, Tree: key, Project: testProject, Title: "root", Phase: phase.Done,
		Generation: 1, Status: status, Rank: "A", HandedOver: true, LingerUntil: &until, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
}

func parkRootIn(t *testing.T, pool *pgxpool.Pool, key, status string) {
	t.Helper()
	until := fixedNow.Add(72 * time.Hour)
	putIssue(t, pool, record.Issue{Key: key, Tree: key, Project: testProject, Title: "root", Phase: phase.Done,
		Generation: 1, Status: status, Rank: "A", HandedOver: true, LingerUntil: &until, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
}

// keptOf names each decision kept for tree as its issue, ref, kind and actor, in order.
func keptOf(t *testing.T, pool *pgxpool.Pool, tree string) []string {
	t.Helper()
	var kept []string
	inTx(t, pool, func(tx pgx.Tx) {
		decisions, err := record.NewStore().ParkedDecisions(context.Background(), tx, tree)
		if err != nil {
			t.Fatalf("read the decisions kept for %s: %v", tree, err)
		}
		for _, decision := range decisions {
			kept = append(kept, fmt.Sprintf("%s %s %s %s", decision.Issue, decision.Ref, decision.Decision, decision.Actor))
		}
	})
	slices.Sort(kept)
	return kept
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
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		Status: "todo", Title: "root", Rank: "A", HandedOver: true, StatusChanged: true}, admission.engine)
}

// If this test fails because it is brittle, delete it.
func TestAPersonsAnswerOnAParkedTreeIsKeptForItsArchitect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(&logged, nil)))
	parkedRoot(t, pool)
	for _, step := range []struct {
		id   string
		fact intake.Fact
	}{
		{"dispatch-41", intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice}},
		{"dispatch-41", intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice}},
		{"dispatch-42", intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-1", WaitingOn: "agent", Actor: scrum, Comment: "c-1"}},
		{"dispatch-43", intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-1", WaitingOn: "human", Actor: alice, Comment: "c-2"}},
		{"dispatch-44", intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-approval", Kind: "approval", State: "answered", Actor: alice}},
		{"dispatch-45", intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-2", Kind: "", State: "answered", Actor: alice}},
		{"dispatch-46", intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-3", Kind: "question", State: "resolved", Actor: scrum}},
		{"dispatch-47", intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-3", WaitingOn: "", Actor: scrum, Comment: "c-3"}},
	} {
		if _, err := applyRankedFact(t, ctx, pool, "dispatch", step.id, step.fact, admission.engine, admission); err != nil {
			t.Fatalf("apply %s: %v", step.id, err)
		}
	}
	if got, want := keptOf(t, pool, "LEGION-ROOT"), []string{"LEGION-ROOT dispatch://LEGION-ROOT/ask/ask-1 ask-answered user:alice"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kept decisions = %q, want %q", got, want)
	}
	if got := controllerNotices(t, pool); len(got) != 0 {
		t.Fatalf("controller notices = %#v, want none: the tree's architect is told at its next start", got)
	}
	if n := strings.Count(logged.String(), `msg="workflow: a session's reply on a parked tree is not relayed"`); n != 2 || !strings.Contains(logged.String(), "actor=session:scrum") ||
		!strings.Contains(logged.String(), "ask=ask-1") || !strings.Contains(logged.String(), "ask=ask-3") {
		t.Fatalf("log %q; want both session replies logged, naming session:scrum, ask-1 and ask-3", logged.String())
	}
	if n := strings.Count(logged.String(), `msg="workflow: a person's decision on a parked tree is kept for its tree's next start"`); n != 1 ||
		!strings.Contains(logged.String(), "decision=ask-answered ref=dispatch://LEGION-ROOT/ask/ask-1 actor=user:alice") {
		t.Fatalf("log %q; want the kept decision logged once with its decision, ref and actor", logged.String())
	}
}

func TestAPersonsResolutionAndReplyAreKept(t *testing.T) {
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
	} {
		if _, err := applyRankedFact(t, ctx, pool, "dispatch", id, fact, admission.engine, admission); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
	}
	want := []string{
		"LEGION-ROOT dispatch://LEGION-ROOT/ask/ask-1 ask-resolved user:alice",
		"LEGION-ROOT dispatch://LEGION-ROOT/ask/ask-3 ask-reply user:alice",
		"LEGION-ROOT dispatch://LEGION-ROOT/comment/c-2 ask-reply user:alice",
		"LEGION-ROOT dispatch://LEGION-ROOT/comment/c-4 ask-reply user:alice",
	}
	if got := keptOf(t, pool, "LEGION-ROOT"); !reflect.DeepEqual(got, want) {
		t.Fatalf("kept = %q, want %q: a reply naming no comment falls back to its ask", got, want)
	}
}

func TestAPersonsReplyOnAParkedChildIsKeptForItsTree(t *testing.T) {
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
	if got, want := keptOf(t, pool, root), []string{"LEGION-KID dispatch://LEGION-KID/comment/c-9 ask-reply user:alice"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kept decisions = %q, want %q", got, want)
	}
	if got := controllerNotices(t, pool); len(got) != 0 {
		t.Fatalf("controller notices = %#v, want none", got)
	}
}

func TestARootReadmittedAfterAKeptDecisionStartsItsArchitectNamingIt(t *testing.T) {
	t.Parallel()
	for _, parked := range []string{"backlog", "icebox"} {
		t.Run(parked, func(t *testing.T) {
=======
		Status: "todo", Title: "root", Rank: "A", HandedOver: true, PersonActor: alice.ID, StatusChanged: true}, admission.engine)
}

func TestAnAnswerOnAParkedTreeQueuesNoDecisionCopy(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkRoot(t, pool, "LEGION-ROOT", status)
			for _, step := range []struct {
				id   string
				fact intake.Fact
			}{
				{"dispatch-41", intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice}},
				{"dispatch-41", intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice}},
				{"dispatch-42", intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-1", WaitingOn: "agent", Actor: scrum, Comment: "c-1"}},
				{"dispatch-43", intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-1", WaitingOn: "human", Actor: alice, Comment: "c-2"}},
				{"dispatch-44", intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-approval", Kind: "approval", State: "answered", Actor: alice}},
				{"dispatch-45", intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-2", Kind: "", State: "answered", Actor: alice}},
				{"dispatch-46", intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-3", Kind: "question", State: "resolved", Actor: scrum}},
				{"dispatch-47", intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-3", WaitingOn: "", Actor: scrum, Comment: "c-3"}},
			} {
				if _, err := applyRankedFact(t, ctx, pool, "dispatch", step.id, step.fact, admission.engine, admission); err != nil {
					t.Fatalf("apply %s: %v", step.id, err)
				}
			}
			if got := parkedDecisionNotices(t, pool); len(got) != 0 {
				t.Fatalf("parked-decision notices = %#v, want none", got)
			}
		})
	}
}

func TestAPersonsResolutionAndReplyOnAParkedTreeQueueNoDecisionCopy(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkRoot(t, pool, "LEGION-ROOT", status)
			for id, fact := range map[string]intake.Fact{
				"dispatch-51": intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: "question", State: "resolved", Actor: alice},
				"dispatch-52": intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-2", WaitingOn: "agent", Actor: alice, Comment: "c-2"},
				"dispatch-53": intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-3", WaitingOn: "agent", Actor: alice},
				"dispatch-54": intake.DispatchAskReply{Key: "LEGION-ROOT", Ask: "ask-4", WaitingOn: "", Actor: alice, Comment: "c-4"},
			} {
				if _, err := applyRankedFact(t, ctx, pool, "dispatch", id, fact, admission.engine, admission); err != nil {
					t.Fatalf("apply %s: %v", id, err)
				}
			}
			if got := parkedDecisionNotices(t, pool); len(got) != 0 {
				t.Fatalf("parked-decision notices = %#v, want none", got)
			}
		})
	}
}

func TestAPersonsReplyOnAParkedTreesChildQueuesNoDecisionCopy(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkRoot(t, pool, "LEGION-ROOT", status)
			root := "LEGION-ROOT"
			putIssue(t, pool, record.Issue{Key: "LEGION-KID", Tree: root, Parent: &root, Project: testProject, Title: "kid", Phase: phase.Planning,
				Generation: 1, Status: "in_progress", Rank: "B", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "dispatch-61",
				intake.DispatchAskReply{Key: "LEGION-KID", Ask: "ask-9", WaitingOn: "agent", Actor: alice, Comment: "c-9"}, admission.engine, admission); err != nil {
				t.Fatalf("apply the reply: %v", err)
			}
			if got := parkedDecisionNotices(t, pool); len(got) != 0 {
				t.Fatalf("parked-decision notices = %#v, want none", got)
			}
		})
	}
}

func TestARootReadmittedAfterAnAnswerStartsItsArchitectWithoutAnAnswerCopy(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
			t.Parallel()
			ctx := context.Background()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
			parkRootIn(t, pool, "LEGION-ROOT", parked)
=======
			parkRoot(t, pool, "LEGION-ROOT", status)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
			if _, err := applyRankedFact(t, ctx, pool, "dispatch", "dispatch-41",
				intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice}, admission.engine, admission); err != nil {
				t.Fatalf("apply the answer: %v", err)
			}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
			if got := effects(t, pool); len(got) != 0 {
				t.Fatalf("the answer on the %s root queued %#v, want no row: no start, no controller notice and no other row", parked, got)
			}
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
=======
			readmitRoot(t, pool, admission)
			starts := architectStartRows(t, pool)
			if len(starts) != 1 || !strings.Contains(starts[0].Task, "LEGION-ROOT") ||
				strings.Contains(starts[0].Task, "ask-1") || starts[0].Kept != nil {
				t.Fatalf("architect starts %#v, want one naming the root without the answered ask", starts)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if kept, err := record.NewStore().ParkedDecisions(ctx, tx, "LEGION-ROOT"); err != nil || len(kept) != 0 {
					t.Fatalf("kept after the start %#v, %v; want no copy of the parked answer", kept, err)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
				}
			})
		})
	}
}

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
	if got := controllerNotices(t, pool); len(got) != 0 {
		t.Fatalf("controller notices = %#v, want none", got)
	}
	if strings.Contains(logged.String(), "parked tree") || strings.Count(logged.String(),
		`msg="workflow: a person's decision on a tree waiting for its slot is kept for its architect's start"`) != 1 {
		t.Fatalf("log %q; want the person's reply logged as kept once and no parked-tree line", logged.String())
	}
	apply(t, pool, admission, "busy-parked", intake.DispatchIssue{Key: "LEGION-751", ResolvedRepo: "acme/widgets", Seq: 7, Type: "issue.updated",
		Status: "backlog", Title: "LEGION-751", Rank: "A", HandedOver: true}, admission.engine)
	want := "While nobody in LEGION-ROOT's tree could hear it, a person decided on the tree: " +
		"dispatch://LEGION-ROOT/comment/c-1 (ask-reply by user:alice). Read each before you continue.\n\n" + readmittedRootTask(true)
	if tasks := architectStartTasks(t, pool); len(tasks) != 1 || tasks[0] != want {
		t.Fatalf("architect starts' tasks %q, want one: %q", tasks, want)
	}
}

// readmittedRootTask is the first task of LEGION-ROOT's architect once a person's todo re-admits the
// parked root at generation 2 with no gate row left; gated says whether the deployment gates its spec.
func readmittedRootTask(gated bool) string {
	ask := "request approval of its primary document and register that step of its design gate."
	if !gated {
		ask = "register that spec at its current version, which opens the design gate with no approval."
	}
	return "LEGION-ROOT is yours and its tree is open at generation 2, holding an admission slot while nothing in it runs. " +
		"Take it up in this turn, as your role says: claim it in Dispatch, have its root spec written and the work divided " +
		"into tasks or necessary independent children, then " + ask + " Nothing else starts this tree, and no message is coming. " +
		"Read the tree's questions, answers and approvals in Dispatch before continuing."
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

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
func TestAPersonsCloseThroughTheirTokenIsKept(t *testing.T) {
=======
func TestAPersonsCloseThroughTheirTokenIsKeptOnlyWhileWaitingForASlot(t *testing.T) {
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	t.Parallel()
	ctx := context.Background()
	person := map[string]any{"kind": "user", "id": "alice", "proven": true,
		"act": map[string]any{"session": "ses-alice-agent", "session_proven": true, "scopes": []string{"person"}}}
	session := map[string]any{"kind": "session", "id": scrum.ID}
	for _, status := range []string{"backlog", "icebox"} {
		t.Run("a parked tree in "+status, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkRoot(t, pool, tokenRoot, status)
			for id, fact := range map[string]intake.Fact{
				"dispatch-91": closedThroughToken(t, "ask-1", "resolved", 91, person),
				"dispatch-92": closedThroughToken(t, "ask-2", "retracted", 92, session),
			} {
				if _, err := applyRankedFact(t, ctx, pool, "dispatch", id, fact, admission.engine, admission); err != nil {
					t.Fatalf("apply %s: %v", id, err)
				}
			}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		}
		if got, want := keptOf(t, pool, tokenRoot), []string{tokenRoot + " dispatch://" + tokenRoot + "/ask/ask-1 ask-resolved user:alice"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("kept decisions = %q, want %q: the person's close alone", got, want)
		}
		if got := controllerNotices(t, pool); len(got) != 0 {
			t.Fatalf("controller notices = %#v, want none: the tree's architect is told at its next start", got)
		}
	})
=======
			if got := parkedDecisionNotices(t, pool); len(got) != 0 {
				t.Fatalf("parked-decision notices = %#v, want none", got)
			}
		})
	}
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	t.Run("a root that waits for its slot", func(t *testing.T) {
		pool := migratedPool(t)
		var logged bytes.Buffer
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(&logged, nil)))
		seedSlotted(t, pool, "LEGION-751", "A")
		parkRoot(t, pool, tokenRoot, "backlog")
		readmit(t, pool, admission, tokenRoot)
		for id, fact := range map[string]intake.Fact{
			"dispatch-93": closedThroughToken(t, "ask-1", "retracted", 93, person),
			"dispatch-94": closedThroughToken(t, "ask-2", "resolved", 94, session),
		} {
			if _, err := applyRankedFact(t, ctx, pool, "dispatch", id, fact, admission.engine, admission); err != nil {
				t.Fatalf("apply %s: %v", id, err)
			}
		}
		if got := controllerNotices(t, pool); len(got) != 0 {
			t.Fatalf("controller notices = %#v, want none", got)
		}
		if kept, dropped := strings.Count(logged.String(), `msg="workflow: a person's decision on a tree waiting for its slot is kept for its architect's start"`),
			strings.Count(logged.String(), `msg="workflow: a session's decision on a tree waiting for its slot is not kept"`); kept != 1 || dropped != 1 ||
			!strings.Contains(logged.String(), "ref=dispatch://"+tokenRoot+"/ask/ask-1 actor=user:alice") {
			t.Fatalf("log %q; want the person's close kept once, naming user:alice, and the session's not kept", logged.String())
		}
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
			if got := controllerNotices(t, pool); len(got) != 0 {
				t.Fatalf("controller notices = %#v, want none: the tree hears the person itself", got)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				kept, err := record.NewStore().ParkedDecisions(ctx, tx, "LEGION-ROOT")
				if err != nil || len(kept) != 0 {
					t.Fatalf("kept %#v, %v; want nothing kept for a root that waits for no slot", kept, err)
				}
			})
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
		{"an approval of an older version, relayed", 3, config.DesignGateRootIssues, true},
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
						t.Fatalf("keep the relayed decision: %v", err)
					}
				}
			})
			readmitRoot(t, pool, admission)
			starts := architectStartRows(t, pool)
			wantApproved, wantLatest := 3, 4
			if tc.approved == 4 || tc.gate == config.DesignGateOff {
				wantApproved, wantLatest = 0, 0
			}
			assertStartApproval(t, starts, record.DesignStepSpec, "primary document", wantApproved, wantLatest)
			if want := readmittedRootTask(tc.gate != config.DesignGateOff); !strings.HasSuffix(starts[0].Task, want) {
				t.Fatalf("start task %q does not end with the root's first task %q", starts[0].Task, want)
			}
			if strings.Contains(starts[0].Task, "dispatch://LEGION-ROOT/spec (design-approved by user:alice)") != tc.decision {
				t.Fatalf("start task %q: want the relayed approval = %t", starts[0].Task, tc.decision)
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
		step   record.DesignStep
	}{
		{"an armed gate approved at its latest version", config.DesignGateRootIssues,
			&record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(4)}, false, record.DesignStepSpec},
		{"an armed gate approved at no version", config.DesignGateRootIssues, &record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4}, false, record.DesignStepSpec},
		{"an armed policy and no gate", config.DesignGateRootIssues, nil, true, record.DesignStepSpec},
		{"gates.design off and no gate", config.DesignGateOff, nil, false, record.DesignStepSpec},
		{"gates.design off and a stale approval", config.DesignGateOff,
			&record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(3)}, false, record.DesignStepSpec},
		{"the approval of the criteria, whose gate is approved at its latest version, and no gate of the spec", config.DesignGateRootIssues,
			&record.DesignGate{Issue: "LEGION-ROOT", Step: record.DesignStepCriteria, ArtifactID: "artifact-criteria", LatestVersion: 4, ApprovedVersion: new(4)},
			false, record.DesignStepCriteria},
		{"the approval of the spec, which has no gate, and a gate of the criteria", config.DesignGateRootIssues,
			&record.DesignGate{Issue: "LEGION-ROOT", Step: record.DesignStepCriteria, ArtifactID: "artifact-criteria", LatestVersion: 4, ApprovedVersion: new(4)},
			true, record.DesignStepSpec},
		{"the approval of the criteria, which have no gate, and a gate of the spec", config.DesignGateRootIssues,
			&record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(4)}, true, record.DesignStepCriteria},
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
				if err := records.KeepReadmittedApproval(ctx, tx, "LEGION-ROOT", record.KeptApproval{Step: tc.step, Approved: 2, Latest: 3}); err != nil {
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

// One pass of admission starts LEGION-900 and then LEGION-300. The start of LEGION-300's earlier run holds the approval of
// that root, a decision of it and one whose issue has moved to LEGION-900, and confirms its task at that moment.
func TestAPassThatStartsTwoRootsAndTheConfirmationOfAStartBothEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedWaiting(t, pool, "LEGION-900", "A")
	seedWaiting(t, pool, "LEGION-300", "B")
	seedNoRankRoute(t, pool)
	child := record.Issue{Key: "LEGION-301", Tree: "LEGION-300", Project: testProject, Title: "child", Phase: phase.Done, Generation: 1, Status: "done",
		Rank: "C", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	putIssue(t, pool, child)
	kept := record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-root", Approved: 3, Latest: 4}}
	for _, issue := range []string{"LEGION-300", child.Key} {
		kept.Decisions = append(kept.Decisions, record.DecisionMark{Issue: issue, Ref: "dispatch://" + issue + "/ask/ask-1", At: fixedNow,
			Decision: record.DecisionAskAnswered, Actor: "user:alice"})
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.KeepReadmittedApproval(ctx, tx, "LEGION-300", kept.KeptApproval); err != nil {
			t.Fatalf("keep the approval: %v", err)
		}
		for _, decision := range kept.Decisions {
			if err := records.AddParkedDecision(ctx, tx, decision.Parked()); err != nil {
				t.Fatalf("keep the decision on %s: %v", decision.Issue, err)
			}
		}
	})
	claims, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer claims.Close()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	architect := supervise.Claim{Token: awaitingArchitect(t, "LEGION-300"), Project: project, Tree: "LEGION-300", Issue: "LEGION-300",
		Role: claim.RoleArchitect, Generation: 1, State: supervise.StateReady}
	task := supervise.Delivery{ID: "outbox:1", Task: "a person decided", Generation: 1, QueuedAt: fixedNow, Kept: encoded}
	if _, err := claims.PutClaimAndDelivery(ctx, architect, task); err != nil {
		t.Fatalf("queue the start's task: %v", err)
	}
	task.DeliveredAt, task.ConfirmedAt = fixedNow, fixedNow
	child.Tree = "LEGION-900"
	putIssue(t, pool, child)

	stop, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stop.Rollback(ctx) }()
	if _, err := stop.Exec(ctx, "select 1 from readmitted_approvals where issue = 'LEGION-300' for update"); err != nil {
		t.Fatalf("hold the approval: %v", err)
	}
	ended := make(chan error, 2)
	for i, run := range []func() error{
		func() error { return claims.PutDelivery(ctx, architect.Token, task) },
		func() error {
			return store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
				return err
			})
		},
	} {
		go func() { ended <- run() }()
		testwait.Eventually(t, []string{"the confirmation to wait", "the pass to wait"}[i], func() bool {
			var blocked int
			err := claims.Pool().QueryRow(ctx, lockwaittest.CountWaiting).Scan(&blocked)
			return err == nil && blocked == i+1
		})
	}
	if err := stop.Commit(ctx); err != nil {
		t.Fatalf("let the approval go: %v", err)
	}
	for range 2 {
		if err := testwait.Receive(t, "the confirmation and the pass to end", ended); err != nil {
			t.Error(err)
		}
	}
	for _, root := range []string{"LEGION-900", "LEGION-300"} {
		if starts := architectStarts(t, pool, root); starts != 1 {
			t.Errorf("the pass queued %d starts for the architect of %s, want one", starts, root)
		}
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
	assertStartApproval(t, architectStartRows(t, pool), record.DesignStepSpec, "primary document", 3, 4)
	if _, err := pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("finish the first start without delivering: %v", err)
	}
	if _, err := pool.Exec(ctx, "delete from slots"); err != nil {
		t.Fatalf("free the slot: %v", err)
	}
	parkedRoot(t, pool)
	apply(t, pool, admission, "readmitted-again", intake.DispatchIssue{Key: "LEGION-ROOT", ResolvedRepo: "acme/widgets", Seq: 9, Type: "issue.updated",
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		Status: "todo", Title: "root", Rank: "A", HandedOver: true, StatusChanged: true}, admission.engine)
	assertStartApproval(t, architectStartRows(t, pool), record.DesignStepSpec, 3, 4)
=======
		Status: "todo", Title: "root", Rank: "A", HandedOver: true}, admission.engine)
	assertStartApproval(t, architectStartRows(t, pool), record.DesignStepSpec, "primary document", 3, 4)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
}

// assertStartApproval checks that the one architect start keeps a person's approval of version approved of
// step's document, now at version latest. The caller types document as the start task names it.
func assertStartApproval(t *testing.T, starts []record.SuperviseRequest, step record.DesignStep, document string, approved, latest int) {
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
	for _, detail := range []string{
		fmt.Sprintf("A person approved version %d of the %s, and the %s is now at version %d.", approved, document, document, latest),
		fmt.Sprintf("Request approval of version %d with `dispatch request-approval`.", latest),
	} {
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

			assertStartApproval(t, architectStartRows(t, pool), record.DesignStepSpec, "primary document", tc.approved, tc.latest)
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

func TestARootReadmittedAfterAnApprovalIsToldNoStaleApproval(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkRoot(t, pool, "LEGION-ROOT", status)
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
			if told := gateNotices(t, pool, "LEGION-ROOT", "design-approved"); len(told) != 0 {
				t.Fatalf("design-approved notices for LEGION-ROOT = %#v, want none while parked", told)
			}
			var handovers []record.StatusWrite
			for _, effect := range effects(t, pool) {
				if write, ok := effect.payload.(record.StatusWrite); ok && effect.issue == "LEGION-ROOT" {
					handovers = append(handovers, write)
				}
			}
			if len(handovers) != 0 {
				t.Fatalf("status writes for LEGION-ROOT = %#v, want none", handovers)
			}
			readmitRoot(t, pool, admission)
			starts := architectStartRows(t, pool)
			if len(starts) != 1 {
				t.Fatalf("architect starts %#v, want one", starts)
			}
			task := starts[0].Task
			for _, want := range []string{"LEGION-ROOT", "Read the tree's questions, answers and approvals in Dispatch before continuing."} {
				if !strings.Contains(task, want) {
					t.Errorf("the start's task %q omits %q", task, want)
				}
			}
			for _, stale := range []string{"version", "artifact-root"} {
				if strings.Contains(task, stale) {
					t.Errorf("the start's task %q names %q; the person approved the latest version, so it owes no approval pair", task, stale)
				}
			}
			if kept := starts[0].Kept; kept != nil && kept.Approved != 0 {
				t.Errorf("the start's kept record %#v names an approval pair; the person approved the latest version", kept)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if approved, latest, err := record.NewStore().ReadmittedApproval(ctx, tx, "LEGION-ROOT"); err != nil || approved != 0 || latest != 0 {
					t.Fatalf("kept approval after the re-admission = %d, %d, %v; want none", approved, latest, err)
				}
			})
		})
	}
}
