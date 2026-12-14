package admit

import (
	"bytes"
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// scrum is a session outside every tree; alice, the person, is awaiting_person_answers_test.go's.
var scrum = dispatch.Actor{Kind: "session", ID: "scrum"}

// parkedRoot records LEGION-ROOT as a root a person parked: out of the workflow, lingering.
func parkedRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	until := fixedNow.Add(72 * time.Hour)
	putIssue(t, pool, record.Issue{Key: "LEGION-ROOT", Tree: "LEGION-ROOT", Project: testProject, Title: "root", Phase: phase.Done,
		Generation: 1, Status: "backlog", Rank: "A", HandedOver: true, LingerUntil: &until, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
}

// parkedDecisionNotices is every parked-decision controller notice in the outbox, oldest first.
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

// architectStartRows is every architect start in the outbox, oldest first.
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

// architectStartTasks is the task of every architect start in the outbox, oldest first.
func architectStartTasks(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var tasks []string
	for _, start := range architectStartRows(t, pool) {
		tasks = append(tasks, start.Task)
	}
	return tasks
}

// readmitRoot sets the parked LEGION-ROOT back to todo, as a person or the controller does.
func readmitRoot(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	apply(t, pool, admission, "readmitted", intake.DispatchIssue{Key: "LEGION-ROOT", ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "A", HandedOver: true}, admission.engine)
}

// A person's answer on an ask of a parked tree goes to the controller, once however often its
// event is replayed; a session's reply sends nothing and is logged, on the agent's turn and under
// a closed ask alike, a reply that leaves the turn with the human sends nothing, and an answer to
// an approval ask (the gate relays that decision) sends nothing.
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
	want := []effect{{kind: record.OutboxKindControllerNotice, issue: "LEGION-ROOT", payload: record.ControllerNotice{
		Kind: record.ParkedDecisionNotice, Decision: record.DecisionAskAnswered, Root: "LEGION-ROOT", Ref: "dispatch://LEGION-ROOT/ask/ask-1", Actor: "user:alice"}}}
	if got := parkedDecisionNotices(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("parked-decision notices = %#v, want %#v", got, want)
	}
	if n := strings.Count(logged.String(), `msg="workflow: a session's reply on a parked tree is not relayed"`); n != 2 || !strings.Contains(logged.String(), "actor=session:scrum") ||
		!strings.Contains(logged.String(), "ask=ask-1") || !strings.Contains(logged.String(), "ask=ask-3") {
		t.Fatalf("log %q; want both session replies logged, naming session:scrum, ask-1 and ask-3", logged.String())
	}
	if n := strings.Count(logged.String(), `msg="workflow: a person's decision on a parked tree goes to the controller"`); n != 1 ||
		!strings.Contains(logged.String(), "decision=ask-answered ref=dispatch://LEGION-ROOT/ask/ask-1 actor=user:alice") {
		t.Fatalf("log %q; want the relay logged once with its decision, ref and actor", logged.String())
	}
}

// A person's resolution of a question on a parked tree is relayed as ask-resolved, and a person's
// agent-turn reply, or reply under a closed ask, as ask-reply naming the comment.
func TestAPersonsResolutionAndReplyAreRelayed(t *testing.T) {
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
	got := map[string]record.DecisionKind{}
	for _, row := range parkedDecisionNotices(t, pool) {
		notice := row.payload.(record.ControllerNotice)
		got[notice.Ref] = notice.Decision
	}
	want := map[string]record.DecisionKind{
		"dispatch://LEGION-ROOT/ask/ask-1":   record.DecisionAskResolved,
		"dispatch://LEGION-ROOT/comment/c-2": record.DecisionAskReply,
		"dispatch://LEGION-ROOT/ask/ask-3":   record.DecisionAskReply,
		"dispatch://LEGION-ROOT/comment/c-4": record.DecisionAskReply,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("relayed = %v, want %v: a reply naming no comment falls back to its ask", got, want)
	}
}

// A person's reply on an ask of a parked child goes to the controller on the child's issue, naming
// the tree's root.
func TestAPersonsReplyOnAParkedChildNamesItsRoot(t *testing.T) {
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
	want := []effect{{kind: record.OutboxKindControllerNotice, issue: "LEGION-KID", payload: record.ControllerNotice{
		Kind: record.ParkedDecisionNotice, Decision: record.DecisionAskReply, Root: "LEGION-ROOT", Ref: "dispatch://LEGION-KID/comment/c-9", Actor: "user:alice"}}}
	if got := parkedDecisionNotices(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("parked-decision notices = %#v, want %#v", got, want)
	}
}

// On a running tree its architect hears every answer and reply, so nothing goes to the controller,
// and a session's reply there is no parked tree's to log.
func TestAnAnswerOnARunningTreeSendsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(&logged, nil)))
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
	if got := parkedDecisionNotices(t, pool); len(got) != 0 {
		t.Fatalf("parked-decision notices = %#v, want none on a running tree", got)
	}
	if strings.Contains(logged.String(), "parked tree") {
		t.Fatalf("log %q; want no parked-tree line on a running tree", logged.String())
	}
}

// A root re-admitted after the daemon relayed a person's decision on it starts its architect with
// a task naming that decision's ref, and the start row names the row it read, which its delivery
// forgets (the outbox's start): until then the decision stays kept, so a start that never reaches
// its architect is not the last word on it.
func TestARootReadmittedAfterARelayedDecisionStartsItsArchitectNamingIt(t *testing.T) {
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
	starts := architectStartRows(t, pool)
	if len(starts) != 1 || starts[0].Task != architectStart(t, pool, admission, "LEGION-ROOT",
		"While nobody in LEGION-ROOT's tree could hear it, a person decided on the tree: "+
			"dispatch://LEGION-ROOT/ask/ask-1 (ask-answered by user:alice). Read each before you continue.") {
		t.Fatalf("architect starts %#v, want one naming dispatch://LEGION-ROOT/ask/ask-1", starts)
	}
	if kept := starts[0].Kept; kept == nil || len(kept.Decisions) != 1 || kept.Decisions[0].Ref != "dispatch://LEGION-ROOT/ask/ask-1" ||
		!kept.Decisions[0].At.Equal(fixedNow) {
		t.Fatalf("the start's kept record %#v, want the one decision it named, at %s", kept, fixedNow)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if kept, err := record.NewStore().ParkedDecisions(ctx, tx, "LEGION-ROOT"); err != nil || len(kept) != 1 {
			t.Fatalf("kept after the start %#v, %v; want the decision still kept until the start is delivered", kept, err)
		}
	})
}

// A re-admitted root that waits for its slot has no architect yet, so a person's answer or reply on
// its asks is kept for its start, not sent to the controller: the tree already runs again. A
// session's reply there keeps nothing. When the slot frees, the architect's start task names it.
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
	if len(tasks) != 1 || tasks[0] != architectStart(t, pool, admission, "LEGION-ROOT",
		"While nobody in LEGION-ROOT's tree could hear it, a person decided on the tree: "+
			"dispatch://LEGION-ROOT/comment/c-1 (ask-reply by user:alice). Read each before you continue.") {
		t.Fatalf("architect starts' tasks %q, want one naming dispatch://LEGION-ROOT/comment/c-1", tasks)
	}
}

// Two roots stand at todo, handed over, with nobody in their tree parked: one waiting on a person,
// whose answer resumes it with a task of its own (workflow's ResumeAwaitedRoot), and one that holds
// its slot and runs. Neither waits for a slot (record.WaitsForSlot), so a person's reply and a
// person's answer on either keep nothing and tell the controller nothing — the first fails if the
// wait on a person stops being a term of the rule, the second if the slot it holds does.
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
			if got := parkedDecisionNotices(t, pool); len(got) != 0 {
				t.Fatalf("parked-decision notices = %#v, want none: the tree hears the person itself", got)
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

// A root first admitted keeps nothing, so its architect's start names no decision: it carries the
// root's own first task alone, which every admission of a queued root carries
// (workflow.ArchitectStartTask).
func TestAFirstAdmissionStartsItsArchitectWithItsOwnTaskAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	apply(t, pool, admission, "first", intake.DispatchIssue{Key: "LEGION-NEW", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created",
		Status: "todo", Title: "new", Rank: "A", HandedOver: true}, admission.engine)
	starts := architectStartRows(t, pool)
	if len(starts) != 1 || starts[0].Task != architectStart(t, pool, admission, "LEGION-NEW", "") || starts[0].Kept != nil {
		t.Fatalf("architect starts %#v, want one carrying the root's own first task and naming no decision", starts)
	}
}

// Whatever shape of first task a root's record gives it, what a person decided on its tree while
// nobody in it could hear them leads that task: the decided text, a blank line, then the shape's
// own words (workflow.ArchitectStartTask). A root whose earlier generation ended in no phase of
// its own and whose architect never claimed it owes the whole first act, so it reads as a tree
// nobody has architected; one whose architect ran at the generation before is told that its tree
// ran then and that re-admission cleared the old design gate. Both carry the first-task
// instruction, which a narrowing of a decision that leaves the tree keeps, since the start is of
// the entry its promotion raised (workflow.NarrowRootTask).
func TestAKeptDecisionLeadsTheArchitectTaskOfARootAdmissionStarts(t *testing.T) {
	t.Parallel()
	const decided = "While nobody in LEGION-ROOT's tree could hear it, a person decided on the tree: " +
		"dispatch://LEGION-ROOT/ask/ask-1 (ask-answered by user:alice). Read each before you continue."
	for _, tc := range []struct {
		name  string
		ran   bool
		label string
	}{
		{"a tree nobody has architected", false, workflow.ArchitectFreshTreeLabel},
		{"a tree whose architect ran at the generation before", true, workflow.ArchitectReadmittedLabel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkedRoot(t, pool)
			if tc.ran {
				putEarlierRootArchitect(t, pool)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-ROOT",
					Ref: "dispatch://LEGION-ROOT/ask/ask-1", Decision: record.DecisionAskAnswered, Actor: "user:alice", At: fixedNow}); err != nil {
					t.Fatalf("keep the decision: %v", err)
				}
			})
			readmitRoot(t, pool, admission)
			tasks := architectStartTasks(t, pool)
			if len(tasks) != 1 || !strings.HasPrefix(tasks[0], decided+"\n\n") {
				t.Fatalf("architect start tasks %q, want one led by %q", tasks, decided)
			}
			if !strings.Contains(tasks[0], tc.label) {
				t.Fatalf("the start's task %q, want the shape labelled %q", tasks[0], tc.label)
			}
		})
	}
}

// The start row claims what it names of what the tree is owed, so a row left for its backoff and
// run again tells the architect each decision once and no pass composes a second telling
// (workflow.EnqueueNaming, record.Store.ClaimKeptDecisions): the rows it holds are claimed, so
// the next pass finds nothing unclaimed to name.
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
	// The lane took the row, waited behind the architect's pending delivery and left it for its
	// backoff, which is the retry. The row's own counters are written here, because the start
	// waits behind the issue's branch row and so is claimable by no lease of this test
	// (record.Store.ClaimRow, over outboxInOrder).
	if _, err := pool.Exec(ctx, `update outbox set attempts = attempts + 1, next_at = $2, last_error = $3,
		lease_token = '', lease_until = null where id = $1`, id, fixedNow, "a delivery is already pending"); err != nil {
		t.Fatalf("leave the architect start row for its backoff: %v", err)
	}
	// A pass of its own, which admits nothing: the root this one carries is not handed to Legion.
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
		decisions, err := record.NewStore().UnclaimedKept(ctx, tx, "LEGION-ROOT")
		if err != nil || len(decisions) != 0 {
			t.Fatalf("unclaimed decisions of the tree = %#v, %v; want none: the retried row holds them all", decisions, err)
		}
	})
}

// putEarlierRootArchitect records the architect claim LEGION-ROOT's close left, which served the
// generation before, the run record.Store.ArchitectServed reads. The claim token is written here
// rather than minted (putWorkerClaim), because LEGION-ROOT is no issue key.
func putEarlierRootArchitect(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, serving_generation, last_start_row, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ('claim-root-architect', $1, 'LEGION-ROOT', 'LEGION-ROOT', $2, 1, 'ses_architect', '/sessions/ses_architect.jsonl',
		$3, 1, 0, 0, 0, 0, 0, $4)`,
		testProject, string(claim.RoleArchitect), string(supervise.StateSuspended), string(supervise.SuspendedByDaemon)); err != nil {
		t.Fatalf("record the architect claim of the generation before: %v", err)
	}
}

// One function writes every root architect's first task. The task admission put on the start row
// and the task the derivation gives for the record admission wrote are the same string, for a
// re-admission whose architect never ran and for one whose architect ran at the generation
// before, so no site composes a wording of its own (workflow.ArchitectStartTask).
func TestEveryStartsArchitectTaskIsTheDerivationOverItsRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ran  bool
	}{
		{"a re-admission whose architect never ran", false},
		{"a re-admission whose architect ran at the generation before", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkedRoot(t, pool)
			if tc.ran {
				putEarlierRootArchitect(t, pool)
			}
			readmitRoot(t, pool, admission)

			want := architectStart(t, pool, admission, "LEGION-ROOT", "")
			if want == "" {
				t.Fatal("the derivation gives this record no task, so the start has nothing to equal")
			}
			starts := architectStartRows(t, pool)
			if len(starts) != 1 || starts[0].Task != want {
				t.Fatalf("architect starts %#v, want one whose task is the derivation's own %q", starts, want)
			}
		})
	}
}

// assertNotice fails unless key's one notice of kind names actor and ref.
func assertNotice(t *testing.T, pool *pgxpool.Pool, key string, kind record.NoticeKind, actor, ref string) record.Notice {
	t.Helper()
	got := issueNotices(t, pool, key, kind)
	if len(got) != 1 || got[0].Actor != actor || got[0].Ref != ref {
		t.Fatalf("%s notices of %s = %#v, want one naming actor %q and ref %q", kind, key, got, actor, ref)
	}
	return got[0]
}

// A person's review of a root's primary document reaches the architect naming who made it and
// where: an approval on design-approved, a changes request on design-changes-requested with its
// reason. The approval's notice carries the daemon's own words, which this test does not read.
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
			seedApproval(t, pool, record.DesignApproval{Issue: "LEGION-4022", ArtifactID: "artifact-root"})
			if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "review", tc.fact, admission.engine, admission); err != nil {
				t.Fatalf("apply the review: %v", err)
			}
			notice := assertNotice(t, pool, "LEGION-4022", tc.kind, "user:alice", "dispatch://LEGION-4022/spec")
			if notice.Version != 3 || (tc.fact.Reason != "" && notice.Reason != tc.fact.Reason) {
				t.Fatalf("notice %#v, want version 3 and the person's reason %q", notice, tc.fact.Reason)
			}
		})
	}
}

// A person who approves the latest version of a parked labelled root's spec hands the root over
// (sjawhar/legion#2619): the daemon queues its todo, writes no notice and keeps no decision, so the
// re-admission that todo brings starts the architect with the root's own first task alone. The
// record cached the approval of version 2 before the park, and the person has now approved 3. A
// start that named a kept approval would tell the new architect to request approval of the version
// the person just approved, and send the person an ask they have already answered.
func TestARootAPersonsApprovalHandsOverStartsWithItsOwnTaskAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	parkedRoot(t, pool)
	seedApproval(t, pool, record.DesignApproval{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", ApprovedVersion: new(2)})
	view := &dispatch.Issue{Key: "LEGION-ROOT", Project: testProject, Title: "root", Status: "backlog", Labels: []string{dispatch.LegionLabel},
		HandedOver: true, PrimaryArtifactID: "artifact-root"}
	approval := intake.DispatchArtifact{Key: "LEGION-ROOT", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved,
		Version: 3, Mark: record.EventMark{Seq: 4, At: fixedNow}, Actor: alice, Issue: view}
	if _, err := applyRankedFact(t, ctx, pool, "dispatch", "approved", approval, admission.engine, admission); err != nil {
		t.Fatalf("apply the person's approval: %v", err)
	}
	if told := issueNotices(t, pool, "LEGION-ROOT", "design-approved"); len(told) != 0 {
		t.Fatalf("design-approved notices for LEGION-ROOT = %#v, want none: the approval is the person's handover", told)
	}
	var handovers []record.StatusWrite
	for _, effect := range effects(t, pool) {
		if write, ok := effect.payload.(record.StatusWrite); ok && effect.issue == "LEGION-ROOT" {
			handovers = append(handovers, write)
		}
	}
	if want := []record.StatusWrite{record.PersonHandoverStatusWrite("todo", "backlog")}; !reflect.DeepEqual(handovers, want) {
		t.Fatalf("status writes for LEGION-ROOT = %#v, want the person's handover %#v", handovers, want)
	}
	readmitRoot(t, pool, admission)
	starts := architectStartRows(t, pool)
	if len(starts) != 1 {
		t.Fatalf("architect starts %#v, want one", starts)
	}
	if starts[0].Task != architectStart(t, pool, admission, "LEGION-ROOT", "") || starts[0].Kept != nil {
		t.Fatalf("the start's task %q (kept %#v) names a kept decision, want the root's own first task alone: the person approved the latest version",
			starts[0].Task, starts[0].Kept)
	}
}
