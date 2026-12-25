package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var scrum = dispatch.Actor{Kind: "session", ID: "scrum"}

func parkedRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	parkRoot(t, pool, "LEGION-99999049")
}

func parkRoot(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	until := fixedNow.Add(72 * time.Hour)
	putIssue(t, pool, record.Issue{Key: key, Tree: key, Project: testProject, Title: "root", Phase: phase.Done,
		Generation: 1, Status: "backlog", Rank: "A", HandedOver: true, LingerUntil: &until, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
}

func parkedDecisionNotices(t *testing.T, pool *pgxpool.Pool) []effect {
	t.Helper()
	var got []effect
	for _, row := range controllerNotices(t, pool) {
		if row.payload.(record.ControllerNotice).Kind == record.ParkedDecisionNotice {
			got = append(got, row)
		}
	}
	return got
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
	readmit(t, pool, admission, "LEGION-99999049")
}

func readmit(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	apply(t, pool, admission, "readmitted", intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "A", HandedOver: true}, admission.engine)
}

// If this test fails because it is brittle, delete it.
func TestAPersonsAnswerOnAParkedTreeGoesToTheController(t *testing.T) {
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
		{"dispatch-41", intake.DispatchAskClosed{Key: "LEGION-99999049", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice}},
		{"dispatch-41", intake.DispatchAskClosed{Key: "LEGION-99999049", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice}},
		{"dispatch-42", intake.DispatchAskReply{Key: "LEGION-99999049", Ask: "ask-1", WaitingOn: "agent", Actor: scrum, Comment: "c-1"}},
		{"dispatch-43", intake.DispatchAskReply{Key: "LEGION-99999049", Ask: "ask-1", WaitingOn: "human", Actor: alice, Comment: "c-2"}},
		{"dispatch-44", intake.DispatchAskClosed{Key: "LEGION-99999049", Ask: "ask-approval", Kind: "approval", State: "answered", Actor: alice}},
		{"dispatch-45", intake.DispatchAskClosed{Key: "LEGION-99999049", Ask: "ask-2", Kind: "", State: "answered", Actor: alice}},
		{"dispatch-46", intake.DispatchAskClosed{Key: "LEGION-99999049", Ask: "ask-3", Kind: "question", State: "resolved", Actor: scrum}},
		{"dispatch-47", intake.DispatchAskReply{Key: "LEGION-99999049", Ask: "ask-3", WaitingOn: "", Actor: scrum, Comment: "c-3"}},
	} {
		if _, err := applyRankedFact(t, ctx, pool, "dispatch", step.id, step.fact, admission.engine, admission); err != nil {
			t.Fatalf("apply %s: %v", step.id, err)
		}
	}
	want := []effect{{kind: record.OutboxKindControllerNotice, issue: "LEGION-99999049", payload: record.ControllerNotice{
		Kind: record.ParkedDecisionNotice, Decision: record.DecisionAskAnswered, Root: "LEGION-99999049", Ref: "dispatch://LEGION-99999049/ask/ask-1", Actor: "user:alice"}}}
	if got := parkedDecisionNotices(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("parked-decision notices = %#v, want %#v", got, want)
	}
	if n := strings.Count(logged.String(), `msg="workflow: a session's reply on a parked tree is not relayed"`); n != 2 || !strings.Contains(logged.String(), "actor=session:scrum") ||
		!strings.Contains(logged.String(), "ask=ask-1") || !strings.Contains(logged.String(), "ask=ask-3") {
		t.Fatalf("log %q; want both session replies logged, naming session:scrum, ask-1 and ask-3", logged.String())
	}
	if n := strings.Count(logged.String(), `msg="workflow: a person's decision on a parked tree goes to the controller"`); n != 1 ||
		!strings.Contains(logged.String(), "decision=ask-answered ref=dispatch://LEGION-99999049/ask/ask-1 actor=user:alice") {
		t.Fatalf("log %q; want the relay logged once with its decision, ref and actor", logged.String())
	}
}

func TestAPersonsResolutionAndReplyAreRelayed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	parkedRoot(t, pool)
	for id, fact := range map[string]intake.Fact{
		"dispatch-51": intake.DispatchAskClosed{Key: "LEGION-99999049", Ask: "ask-1", Kind: "question", State: "resolved", Actor: alice},
		"dispatch-52": intake.DispatchAskReply{Key: "LEGION-99999049", Ask: "ask-2", WaitingOn: "agent", Actor: alice, Comment: "c-2"},
		"dispatch-53": intake.DispatchAskReply{Key: "LEGION-99999049", Ask: "ask-3", WaitingOn: "agent", Actor: alice},
		"dispatch-54": intake.DispatchAskReply{Key: "LEGION-99999049", Ask: "ask-4", WaitingOn: "", Actor: alice, Comment: "c-4"},
	} {
		if _, err := applyRankedFact(t, ctx, pool, "dispatch", id, fact, admission.engine, admission); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
	}
	got := map[string]record.DecisionKind{}
	for _, row := range parkedDecisionNotices(t, pool) {
		notice := row.payload.(record.ControllerNotice)
		got[notice.Ref] = notice.Decision
	}
	want := map[string]record.DecisionKind{
		"dispatch://LEGION-99999049/ask/ask-1":   record.DecisionAskResolved,
		"dispatch://LEGION-99999049/comment/c-2": record.DecisionAskReply,
		"dispatch://LEGION-99999049/ask/ask-3":   record.DecisionAskReply,
		"dispatch://LEGION-99999049/comment/c-4": record.DecisionAskReply,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("relayed = %v, want %v: a reply naming no comment falls back to its ask", got, want)
	}
}

func TestAPersonsReplyOnAParkedChildNamesItsRoot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	parkedRoot(t, pool)
	root := "LEGION-99999049"
	putIssue(t, pool, record.Issue{Key: "LEGION-KID", Tree: root, Parent: &root, Project: testProject, Title: "kid", Phase: phase.Planning,
		Generation: 1, Status: "in_progress", Rank: "B", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "dispatch-61",
		intake.DispatchAskReply{Key: "LEGION-KID", Ask: "ask-9", WaitingOn: "agent", Actor: alice, Comment: "c-9"}, admission.engine, admission); err != nil {
		t.Fatalf("apply the reply: %v", err)
	}
	want := []effect{{kind: record.OutboxKindControllerNotice, issue: "LEGION-KID", payload: record.ControllerNotice{
		Kind: record.ParkedDecisionNotice, Decision: record.DecisionAskReply, Root: "LEGION-99999049", Ref: "dispatch://LEGION-KID/comment/c-9", Actor: "user:alice"}}}
	if got := parkedDecisionNotices(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("parked-decision notices = %#v, want %#v", got, want)
	}
}

func TestARootReadmittedAfterARelayedDecisionStartsItsArchitectNamingIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	parkedRoot(t, pool)
	if _, err := applyRankedFact(t, ctx, pool, "dispatch", "dispatch-41",
		intake.DispatchAskClosed{Key: "LEGION-99999049", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice}, admission.engine, admission); err != nil {
		t.Fatalf("apply the answer: %v", err)
	}
	readmitRoot(t, pool, admission)
	starts := architectStartRows(t, pool)
	if len(starts) != 1 || starts[0].Task != architectStart(t, pool, admission, "LEGION-99999049",
		"While nobody in LEGION-99999049's tree could hear it, a person decided on the tree: "+
			"dispatch://LEGION-99999049/ask/ask-1 (ask-answered by user:alice). Read each before you continue.") {
		t.Fatalf("architect starts %#v, want one naming dispatch://LEGION-99999049/ask/ask-1", starts)
	}
	if kept := starts[0].Kept; kept == nil || len(kept.Decisions) != 1 || kept.Decisions[0].Ref != "dispatch://LEGION-99999049/ask/ask-1" ||
		!kept.Decisions[0].At.Equal(fixedNow) {
		t.Fatalf("the start's kept record %#v, want the one decision it named, at %s", kept, fixedNow)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if kept, err := record.NewStore().ParkedDecisions(ctx, tx, "LEGION-99999049"); err != nil || len(kept) != 1 {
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
		"dispatch-81": intake.DispatchAskReply{Key: "LEGION-99999049", Ask: "ask-1", WaitingOn: "agent", Actor: alice, Comment: "c-1"},
		"dispatch-82": intake.DispatchAskReply{Key: "LEGION-99999049", Ask: "ask-1", WaitingOn: "agent", Actor: scrum, Comment: "c-2"},
	} {
		if _, err := applyRankedFact(t, ctx, pool, "dispatch", id, fact, admission.engine, admission); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
	}
	if got := parkedDecisionNotices(t, pool); len(got) != 0 {
		t.Fatalf("parked-decision notices = %#v, want none for a tree that already runs again", got)
	}
	if strings.Contains(logged.String(), "parked tree") || strings.Count(logged.String(),
		`msg="workflow: a person's decision on a tree waiting for its slot is kept for its architect's start"`) != 1 {
		t.Fatalf("log %q; want the person's reply logged as kept once and no parked-tree line", logged.String())
	}
	apply(t, pool, admission, "busy-parked", intake.DispatchIssue{Key: "LEGION-751", ResolvedRepo: "acme/widgets", Seq: 7, Type: "issue.updated",
		Status: "backlog", Title: "LEGION-751", Rank: "A", HandedOver: true}, admission.engine)
	tasks := architectStartTasks(t, pool)
	if len(tasks) != 1 || tasks[0] != architectStart(t, pool, admission, "LEGION-99999049",
		"While nobody in LEGION-99999049's tree could hear it, a person decided on the tree: "+
			"dispatch://LEGION-99999049/comment/c-1 (ask-reply by user:alice). Read each before you continue.") {
		t.Fatalf("architect starts' tasks %q, want one naming dispatch://LEGION-99999049/comment/c-1", tasks)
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

func TestAPersonsCloseThroughTheirTokenIsRelayedOrKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	person := map[string]any{"kind": "user", "id": "alice", "proven": true,
		"act": map[string]any{"session": "ses-alice-agent", "session_proven": true, "scopes": []string{"person"}}}
	session := map[string]any{"kind": "session", "id": scrum.ID}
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
		want := []effect{{kind: record.OutboxKindControllerNotice, issue: tokenRoot, payload: record.ControllerNotice{
			Kind: record.ParkedDecisionNotice, Decision: record.DecisionAskResolved, Root: tokenRoot, Ref: "dispatch://" + tokenRoot + "/ask/ask-1", Actor: "user:alice"}}}
		if got := parkedDecisionNotices(t, pool); !reflect.DeepEqual(got, want) {
			t.Fatalf("parked-decision notices = %#v, want %#v: the person's close alone", got, want)
		}
	})
	t.Run("a root that waits for its slot", func(t *testing.T) {
		pool := migratedPool(t)
		var logged bytes.Buffer
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(&logged, nil)))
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
		if got := parkedDecisionNotices(t, pool); len(got) != 0 {
			t.Fatalf("parked-decision notices = %#v, want none for a tree that already runs again", got)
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
	root := record.Issue{Key: "LEGION-99999049", Tree: "LEGION-99999049", Project: testProject, Title: "root", Generation: 1,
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
				{"dispatch-91", intake.DispatchAskReply{Key: "LEGION-99999049", Ask: "ask-1", WaitingOn: "agent", Actor: alice, Comment: "c-1"}},
				{"dispatch-92", intake.DispatchAskClosed{Key: "LEGION-99999049", Ask: "ask-2", Kind: "question", State: "answered", Actor: alice}},
			} {
				if _, err := applyRankedFact(t, ctx, pool, "dispatch", step.id, step.fact, admission.engine, admission); err != nil {
					t.Fatalf("apply %s: %v", step.id, err)
				}
			}
			if got := parkedDecisionNotices(t, pool); len(got) != 0 {
				t.Fatalf("parked-decision notices = %#v, want none: the tree hears the person itself", got)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				kept, err := record.NewStore().ParkedDecisions(ctx, tx, "LEGION-99999049")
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
	refs := []string{"dispatch://LEGION-99999049/ask/ask-1", "dispatch://LEGION-99999049/comment/c-1"}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		for i, ref := range refs {
			if err := records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-99999049", Ref: ref,
				Decision: record.DecisionAskAnswered, Actor: "user:alice", At: fixedNow.Add(time.Duration(i) * time.Minute)}); err != nil {
				t.Fatalf("keep the decision %s: %v", ref, err)
			}
		}
	})
	readmitRoot(t, pool, admission)

	var id int64
	if err := pool.QueryRow(ctx, `select id from outbox where kind = 'supervise' and issue = 'LEGION-99999049'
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
	apply(t, pool, admission, "another-pass", intake.DispatchIssue{Key: "LEGION-99999038", ResolvedRepo: "acme/widgets",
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
		decisions, err := record.NewStore().UnclaimedKept(ctx, tx, "LEGION-99999049")
		if err != nil || len(decisions) != 0 {
			t.Fatalf("unclaimed decisions of the tree = %#v, %v; want none: the retried row holds them all", decisions, err)
		}
	})
}
