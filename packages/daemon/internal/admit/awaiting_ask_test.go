package admit

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The tests below pin a root waiting on a person after its architect handed them the work: the
// wait keeps the root's slot (workflow's ReconcileAwaiting), and every way it is answered or moves,
// a person's review of the root's design document among them.

var (
	alice     = dispatch.Actor{Kind: "user", ID: "alice"}
	architect = dispatch.Actor{Kind: "session", ID: "session-architect"}
	outsider  = dispatch.Actor{Kind: "session", ID: "session-elsewhere"}
	settler   = dispatch.Actor{Kind: "system", ID: "document-settlement"}
)

// handBack is the architect's hand-back of the work whose event Dispatch appended at seq, its
// transaction begun at handedBackAt: the wait it starts begins there.
var (
	handedBackAt = fixedNow.Add(-time.Hour)
	handBack     = record.EventMark{Seq: 10, At: handedBackAt}
)

// architectToken is the claim token of the root architect of the tree rooted at root.
func architectToken(t *testing.T, root string) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	token, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("architect token of %s: %v", root, err)
	}
	return token
}

// seedArchitectSession records session as the architect of the tree rooted at root, running a
// turn it has taken its task for: the session SessionClaimsTree finds within that tree, and an
// architect that owes nothing (workflow's owed), so the root may wait on a person.
//
// It holds the architect's phases row at entry 1 with its claim given and serving that entry,
// which is where every architect this release started stands: the admission that starts one
// raises its entry (workflow.Engine.EnterArchitect) and the delivery records it as given. An
// architect claim beside a row that names no entry is the one shape the sweep hands an entry to
// (admit's resumeSlottedWorkers), so a running architect seeded without it would be sent a first
// task here.
func seedArchitectSession(t *testing.T, pool *pgxpool.Pool, root, session string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, served_entry)
			values ($1, 'LEGION', $2, $2, 'architect', 1, $3, '', 'working', 0, 0, 0, 0, 1, 1)
			on conflict (token) do update set session = excluded.session, state = excluded.state`,
			string(architectToken(t, root)), root, session); err != nil {
			t.Fatalf("seed architect claim: %v", err)
		}
		if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: root,
			Role: claim.RoleArchitect, Claim: architectToken(t, root), Entry: 1,
			EntryTask: root + " is yours.", EntryRaisedAt: fixedNow}); err != nil {
			t.Fatalf("seed the architect's phases row of %s: %v", root, err)
		}
	})
}

// setArchitectState moves root's architect claim to state.
func setArchitectState(t *testing.T, pool *pgxpool.Pool, root string, state supervise.ClaimState) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `update claims set state = $2 where token = $1`, string(architectToken(t, root)), string(state)); err != nil {
			t.Fatalf("set the architect's state: %v", err)
		}
	})
}

// giveArchitectTask records task as delivered to root's architect, confirmed (taken) or not.
func giveArchitectTask(t *testing.T, pool *pgxpool.Pool, root, task string, confirmed bool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, delivered_at, confirmed_at)
			values ($1, 'delivery-1', $2, now(), now(), case when $3 then now() end)
			on conflict (claim_token) do update set task = excluded.task, confirmed_at = excluded.confirmed_at`,
			string(architectToken(t, root)), task, confirmed); err != nil {
			t.Fatalf("give the architect its task: %v", err)
		}
	})
}

// runQueuedArchitectStarts stands in for the outbox running root's queued architect starts: each
// is taken off the queue, and its task (the last start's) is delivered to the claim unconfirmed,
// a resume's written from the record as it stands at that delivery (startText), as its send
// writes it. It reports whether a start was queued.
func runQueuedArchitectStarts(t *testing.T, pool *pgxpool.Pool, root string) bool {
	t.Helper()
	var last *record.SuperviseRequest
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := tx.Query(context.Background(), `delete from outbox where kind = 'supervise' and issue = $1
			and payload->>'role' = 'architect' and payload->>'op' = 'start' returning payload`, root)
		if err != nil {
			t.Fatalf("run the architect's starts: %v", err)
		}
		for rows.Next() {
			var payload []byte
			if err := rows.Scan(&payload); err != nil {
				t.Fatalf("run the architect's starts: %v", err)
			}
			var request record.SuperviseRequest
			if err := json.Unmarshal(payload, &request); err != nil {
				t.Fatalf("decode the architect's start: %v", err)
			}
			last = &request
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("run the architect's starts: %v", err)
		}
	})
	if last != nil {
		giveArchitectTask(t, pool, root, startText(t, pool, root, *last), false)
	}
	return last != nil
}

// takeArchitectTask stands in for root's architect taking the work it was last given: its queued
// starts run, and the task they deliver is confirmed in the turn it works.
func takeArchitectTask(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	runQueuedArchitectStarts(t, pool, root)
	setArchitectState(t, pool, root, supervise.StateWorking)
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `update pending_task_deliveries set confirmed_at = now() where claim_token = $1`,
			string(architectToken(t, root))); err != nil {
			t.Fatalf("confirm the architect's task: %v", err)
		}
	})
}

// architectOps is every supervise operation the outbox holds for root's architect, in order.
func architectOps(t *testing.T, pool *pgxpool.Pool, root string) []string {
	t.Helper()
	var ops []string
	for _, effect := range effects(t, pool) {
		if request, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == root && request.Role == claim.RoleArchitect {
			ops = append(ops, string(request.Op))
		}
	}
	return ops
}

// lastArchitectTask is the task of the last architect start the outbox holds for root, "" for none.
func lastArchitectTask(t *testing.T, pool *pgxpool.Pool, root string) string {
	t.Helper()
	task := ""
	for _, effect := range effects(t, pool) {
		if start, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == root && start.Op == "start" && start.Role == claim.RoleArchitect {
			task = startText(t, pool, root, start)
		}
	}
	return task
}

// assertResumed asserts that LEGION-100's wait has ended and admission resumed it in the fact
// that answered it: nothing of the wait is left on its record, it stands where that resume
// leaves it — at admitted, or already in planning where its design is complete and the same pass
// started its own first phase on the row it holds — and its architect's resume task names each
// of says.
//
// A root the daemon started keeps its row through its wait on a person (record.KeepsSlot), so
// its promotion takes no second row and the cap holds its resume back for nothing: the
// promotion of the answered root runs in the pass that records the answer. Its record.Awaiting
// goes with that resume, so what answered the wait is no longer on the record afterwards: the
// resume task is where it is said, and that task is what a person and the architect actually
// read.
func assertResumed(t *testing.T, pool *pgxpool.Pool, says ...string) {
	t.Helper()
	got := issue(t, pool, "LEGION-100")
	if got.Awaiting != nil || got.Phase != phase.Admitted && got.Phase != phase.Planning {
		t.Fatalf("root = %#v, want it resumed with its wait ended", got)
	}
	task := lastArchitectTask(t, pool, "LEGION-100")
	for _, phrase := range says {
		if !strings.Contains(task, phrase) {
			t.Fatalf("resume task = %q, want it to name %q", task, phrase)
		}
	}
}

// mirrorAsk writes ask's mirror row on root as given.
func mirrorAsk(t *testing.T, pool *pgxpool.Pool, ask record.RootAsk) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutRootAsk(context.Background(), tx, ask); err != nil {
			t.Fatalf("mirror ask %s: %v", ask.Ask, err)
		}
	})
}

// assertNoArchitectSuspension fails when an awaiting or resumed root queues a daemon suspension
// for its architect.
func assertNoArchitectSuspension(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	for _, op := range architectOps(t, pool, root) {
		if op == "suspend" {
			t.Fatalf("architect operations = %v, want no suspension while %s remains in the workflow", architectOps(t, pool, root), root)
		}
	}
}

// runningRoot records LEGION-100 holding the one row with its architect running a turn it took,
// and LEGION-755 waiting for a row of its own.
func runningRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedSlotted(t, pool, "LEGION-100", "A")
	seedWaiting(t, pool, "LEGION-755", "B")
	seedArchitectSession(t, pool, "LEGION-100", architect.ID)
}

func seqMark(seq int64) record.EventMark { return record.EventMark{Seq: seq} }

// openedBy is the architect's question ask on LEGION-100 at seq.
func openedBy(ask string, seq int64) intake.DispatchAskOpened {
	return intake.DispatchAskOpened{Key: "LEGION-100", Ask: ask, Kind: "question", AuthorSession: architect.ID, Mark: seqMark(seq)}
}

// answeredBy is alice's answer of the question ask on LEGION-100 at seq.
func answeredBy(ask string, seq int64) intake.DispatchAskClosed {
	return intake.DispatchAskClosed{Key: "LEGION-100", Ask: ask, Kind: "question", State: "answered", Actor: alice, Mark: seqMark(seq)}
}

// requestHandedBack is the architect's hand-back of the approval request ask-approval at seq.
func requestHandedBack(seq int64) intake.DispatchAskReply {
	return intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", Kind: "approval", Artifact: "artifact-root", WaitingOn: "human", Actor: architect, Mark: seqMark(seq)}
}

// nextFinished closes LEGION-755, the root that waits behind LEGION-100 for a row.
func nextFinished(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	apply(t, pool, admission, "next-finished", intake.DispatchIssue{Key: "LEGION-755", ResolvedRepo: "acme/widgets", Seq: 1,
		Type: "issue.closed", Status: "done", Title: "LEGION-755", Rank: "B", HandedOver: true}, admission.engine)
}

// seedChild records LEGION-752 under LEGION-100 in phase at.
func seedChild(t *testing.T, pool *pgxpool.Pool, at phase.Phase) {
	t.Helper()
	parent := "LEGION-100"
	putIssue(t, pool, record.Issue{Key: "LEGION-752", Tree: "LEGION-100", Parent: &parent, Project: testProject, Title: "child",
		Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C", LastDispatchSeq: 1, HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
}

// backlogChild is a person moving LEGION-752 to the backlog, out of the workflow.
func backlogChild(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	apply(t, pool, admission, "child-backlog", intake.DispatchIssue{Key: "LEGION-752", ResolvedRepo: "acme/widgets", Seq: 30,
		Type: "issue.updated", Status: "backlog", Title: "child", Rank: "C", Parent: "LEGION-100", HandedOver: true}, admission.engine)
}

func assertAdmittedInItsSlot(t *testing.T, pool *pgxpool.Pool, why string) record.Issue {
	t.Helper()
	got := issue(t, pool, "LEGION-100")
	if got.Phase != phase.Admitted || got.Awaiting != nil {
		t.Fatalf("root after %s = %#v, want it admitted with no wait", why, got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
	return got
}

// personHoldsTheClaim records a person holding LEGION-100's Dispatch claim in the mirror of
// Dispatch's issues, so the root could not resume in its own session.
func personHoldsTheClaim(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedDispatchClaim(t, pool, "LEGION-100", "user:bob")
}

// applyThroughMirror applies a Dispatch fact through the mirror of Dispatch's issues, then the
// engine and admission, as the daemon's handlers run (applyAsTheDaemon): a claim reaches the
// record through that mirror alone.
func applyThroughMirror(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string, fact intake.Fact) {
	t.Helper()
	applyAsTheDaemon(t, pool, admission, "dispatch", id, fact, admission.engine)
}

// awaitingRoot records LEGION-100 waiting on waiting, holding the row it took at its admission
// and keeps through the wait (record.KeepsSlot), beside LEGION-759 holding one of its own. Its
// tree lifecycle stands open under the workflow, as a tree whose architect has run must: that
// is what says the tree is live now that a row counts one issue the daemon has started, and a
// root of no live tree recorded at a running status is one the INFRA-129 net takes out of the
// workflow (admit's unslotted).
func awaitingRoot(t *testing.T, pool *pgxpool.Pool, waiting record.Awaiting) {
	t.Helper()
	seedSlotted(t, pool, "LEGION-759", "A")
	putIssue(t, pool, record.Issue{
		Key: "LEGION-100", Tree: "LEGION-100", Project: testProject, Title: "root", Phase: phase.AwaitingPerson,
		Generation: 1, Status: "in_progress", Rank: "B", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Awaiting: &waiting,
	})
	seedLifecycle(t, pool, "LEGION-100")
	takeSlot(t, pool, "LEGION-100")
}

// seedRequested records artifact-root as root's primary document in the record's cache
// (seedApproval), with no version a person approved, and the approval request ask-approval of it
// as the mirror knows it from the request's own events: an approval ask of that document, its
// state left to the facts each test applies.
func seedRequested(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	seedApproval(t, pool, record.DesignApproval{Issue: root, ArtifactID: "artifact-root"})
	mirrorAsk(t, pool, record.RootAsk{Issue: root, Ask: "ask-approval", Kind: record.AskApproval, Artifact: "artifact-root"})
}

// handBackAQuestion leaves LEGION-100 waiting on its architect's question ask-q from handBack,
// keeping its slot while LEGION-755 waits in the line, with its primary document requested of the
// person (seedRequested).
func handBackAQuestion(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	seedSlotted(t, pool, "LEGION-100", "A")
	seedWaiting(t, pool, "LEGION-755", "B")
	seedArchitectSession(t, pool, "LEGION-100", architect.ID)
	seedRequested(t, pool, "LEGION-100")
	applyFact(t, pool, admission, "hand-back", intake.DispatchAskOpened{Key: "LEGION-100", Ask: "ask-q", Kind: "question",
		AuthorSession: architect.ID, Mark: handBack})
	if waiting := issue(t, pool, "LEGION-100"); waiting.Phase != phase.AwaitingPerson || waiting.Answered() || waiting.Awaiting.Since.Seq != handBack.Seq {
		t.Fatalf("root after its architect asked the person = %#v, want it waiting unanswered from the hand-back", waiting)
	}
}

// resumedTask closes LEGION-759, a fact whose admission pass resumes the answered LEGION-100 on
// the slot it holds, and returns the task its architect resumes with.
func resumedTask(t *testing.T, pool *pgxpool.Pool, admission *Admission) string {
	t.Helper()
	apply(t, pool, admission, "run-finished", intake.DispatchIssue{
		Key: "LEGION-759", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.closed", Status: "done", Title: "LEGION-759", Rank: "A", HandedOver: true,
	}, admission.engine)
	return lastArchitectTask(t, pool, "LEGION-100")
}

// assertNoAwaitingEffects fails when key's architect was suspended or the controller was told
// anything of key. A root that enters the wait on a person tells the controller nothing either
// (#4065), so a caller reads the wait itself from the record.
func assertNoAwaitingEffects(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	for _, effect := range effects(t, pool) {
		if effect.issue != key {
			continue
		}
		switch payload := effect.payload.(type) {
		case record.SuperviseRequest:
			if payload.Op == "suspend" {
				t.Fatalf("outbox effects = %#v, want no suspend of %s", effects(t, pool), key)
			}
		case record.ControllerNotice:
			t.Fatalf("outbox effects = %#v, want no controller notice for %s, and this one is %s", effects(t, pool), key, payload.Kind)
		}
	}
}

// The architect asks Q1 and Q2 in one turn, the person answers Q1, and the root resumes with Q2
// still with the person. Neither the architect's own claim event nor a parked child sends the
// resumed root back to awaiting_person: the resume is a handout, and only a hand-back after it
// starts the next wait.
func TestAResumedRootIsNotSentBackByAClaimEventOrAMemberLeave(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		after func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "the architect's own claim event", after: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			applyFact(t, pool, admission, "claim-again", intake.DispatchClaim{Key: "LEGION-100", Seq: 40, ClaimedBy: "session:" + architect.ID})
		}},
		{name: "a parked child", after: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			backlogChild(t, pool, admission)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			runningRoot(t, pool)
			seedChild(t, pool, phase.Admitted)
			applyFact(t, pool, admission, "q1", openedBy("ask-q1", 10))
			applyFact(t, pool, admission, "q2", openedBy("ask-q2", 11))
			if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() || got.Awaiting.Ask != "ask-q1" {
				t.Fatalf("root after two questions = %#v, want it waiting on ask-q1", got)
			}
			applyFact(t, pool, admission, "answer-q1", answeredBy("ask-q1", 20))
			nextFinished(t, pool, admission)
			assertAdmittedInItsSlot(t, pool, "the resume")
			if task := lastArchitectTask(t, pool, "LEGION-100"); !strings.Contains(task, "ask ask-q2") {
				t.Fatalf("resume task = %q, want it to name ask-q2 still with the person", task)
			}

			tc.after(t, pool, admission)
			assertAdmittedInItsSlot(t, pool, tc.name)
			takeArchitectTask(t, pool, "LEGION-100")
			applyFact(t, pool, admission, "tick", intake.ControllerTick{})
			assertAdmittedInItsSlot(t, pool, "the resume task taken")
			assertNoArchitectSuspension(t, pool, "LEGION-100")
		})
	}
}

// A person's answer ends the root's wait, and the resume tells the architect. While the resume's
// start is queued, its claim is launching, or its task is not yet taken, a member's leave and a
// fresh hand-back do not start the next wait. Once the task is taken, the next fact starts the
// wait the hand-back declared.
func TestAResumeKeepsItsHandBackUntilItsTaskIsTaken(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	seedChild(t, pool, phase.Admitted)
	applyFact(t, pool, admission, "question", openedBy("ask-q", 10))
	applyFact(t, pool, admission, "answer", answeredBy("ask-q", 11))
	nextFinished(t, pool, admission)
	assertAdmittedInItsSlot(t, pool, "the resume")

	assertHeld := func(stage string) {
		t.Helper()
		assertAdmittedInItsSlot(t, pool, stage)
		assertNoArchitectSuspension(t, pool, "LEGION-100")
	}
	backlogChild(t, pool, admission)
	applyFact(t, pool, admission, "fresh-hand-back", openedBy("ask-q2", 13))
	assertHeld("with the resume's start queued")

	runQueuedArchitectStarts(t, pool, "LEGION-100")
	setArchitectState(t, pool, "LEGION-100", supervise.StateLaunching)
	applyFact(t, pool, admission, "tick-launching", intake.ControllerTick{})
	assertHeld("with the claim launching")

	setArchitectState(t, pool, "LEGION-100", supervise.StateReady)
	applyFact(t, pool, admission, "tick-unconfirmed", intake.ControllerTick{})
	assertHeld("with the task delivered, not yet taken")

	takeArchitectTask(t, pool, "LEGION-100")
	applyFact(t, pool, admission, "tick-taken", intake.ControllerTick{})
	got := issue(t, pool, "LEGION-100")
	if !got.AwaitingPerson() || got.Answered() || got.Awaiting.Ask != "ask-q2" || got.Awaiting.Since.Seq != 13 {
		t.Fatalf("root once its task was taken = %#v, want it waiting on ask-q2 from the hand-back at 13", got)
	}
}

// Round 21 second-review P2-2, same-model P3-1: a hand-back a guard kept from starting a wait starts
// it on whatever path clears the guard, since each such path reaches admission's pass (the pass
// rule, Admission.Apply).
func TestAHandedBackWaitStartsOnEveryGuardClearingPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		guard func(t *testing.T, pool *pgxpool.Pool)
		clear func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
		again func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "a member leaves the workflow",
			guard: func(t *testing.T, pool *pgxpool.Pool) { seedChild(t, pool, phase.Implementing) },
			clear: backlogChild},
		{name: "a member set back to todo re-enters at admitted",
			guard: func(t *testing.T, pool *pgxpool.Pool) { seedChild(t, pool, phase.Implementing) },
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				apply(t, pool, admission, "child-todo", intake.DispatchIssue{Key: "LEGION-752", ResolvedRepo: "acme/widgets", Seq: 30,
					Type: "issue.updated", Status: "todo", Title: "child", Rank: "C", Parent: "LEGION-100", HandedOver: true}, admission.engine)
			}},
		{name: "the legion label is put back",
			guard: func(t *testing.T, pool *pgxpool.Pool) {
				root := issue(t, pool, "LEGION-100")
				root.HandedOver, root.DispatchStatus = false, "in_progress"
				putIssue(t, pool, root)
			},
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				apply(t, pool, admission, "label-back", intake.DispatchIssue{Key: "LEGION-100", ResolvedRepo: "acme/widgets", Seq: 30,
					Type: "issue.updated", Status: "in_progress", Title: "LEGION-100", Rank: "A", HandedOver: true}, admission.engine)
			}},
		{name: "a claim release first seen on an issue event, then its issue.released",
			guard: personHoldsTheClaim,
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				applyThroughMirror(t, pool, admission, "released-on-an-edit", intake.DispatchIssue{Key: "LEGION-100", ResolvedRepo: "acme/widgets", Seq: 30,
					Type: "issue.updated", Status: "in_progress", Title: "LEGION-100, renamed", Rank: "A", HandedOver: true, ClaimKnown: true})
			},
			again: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				applyThroughMirror(t, pool, admission, "released", intake.DispatchClaim{Key: "LEGION-100", Seq: 30})
			}},
		{name: "issue.released", guard: personHoldsTheClaim,
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				applyThroughMirror(t, pool, admission, "released", intake.DispatchClaim{Key: "LEGION-100", Seq: 30})
			}},
		{name: "a tick, once the architect took its task",
			guard: func(t *testing.T, pool *pgxpool.Pool) {
				giveArchitectTask(t, pool, "LEGION-100", "plan the tree", false)
			},
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				takeArchitectTask(t, pool, "LEGION-100")
				applyFact(t, pool, admission, "tick", intake.ControllerTick{})
			}},
		{name: "the boot's reconcile, once the architect took its task",
			guard: func(t *testing.T, pool *pgxpool.Pool) {
				giveArchitectTask(t, pool, "LEGION-100", "plan the tree", false)
			},
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				takeArchitectTask(t, pool, "LEGION-100")
				reconcile(t, pool, admission, nil)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			runningRoot(t, pool)
			tc.guard(t, pool)
			applyFact(t, pool, admission, "hand-back", openedBy("ask-q", 10))
			assertAdmittedInItsSlot(t, pool, "a hand-back the guard held")

			tc.clear(t, pool, admission)
			if tc.again != nil {
				tc.again(t, pool, admission)
			}
			got := issue(t, pool, "LEGION-100")
			if !got.AwaitingPerson() || got.Answered() || got.Awaiting.Ask != "ask-q" || got.Awaiting.Since.Seq != 10 {
				t.Fatalf("root once the guard cleared = %#v, want it waiting on ask-q from the hand-back", got)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
			assertNoArchitectSuspension(t, pool, "LEGION-100")
		})
	}
}

// Round 21 second-review P2-1, rewritten for round 22's newest hand-back: a member of the tree is
// mid-phase while the architect hands the person one question and then another, and a person
// answers a third ask; then the member leaves. The wait begins at the newest hand-back, so only a
// person's act Dispatch recorded after it is told to the architect where it stands. An act
// between the two hand-backs is one the architect read before it handed the turn back the second
// time: it answers nothing, and the root waits from the newest hand-back.
func TestAWaitHeldByAGuardIsToldDespiteAnActOnAnotherAsk(t *testing.T) {
	t.Parallel()
	t.Run("the act after the newest hand-back", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		runningRoot(t, pool)
		seedChild(t, pool, phase.Implementing)
		applyFact(t, pool, admission, "hand-back", openedBy("ask-q1", 10))
		applyFact(t, pool, admission, "question", openedBy("ask-q", 11))
		applyFact(t, pool, admission, "answer-q0", answeredBy("ask-q0", 12))
		assertAdmittedInItsSlot(t, pool, "the person's act on another ask")
		backlogChild(t, pool, admission)

		got := assertAdmittedInItsSlot(t, pool, "the member's leave")
		if got.DeclaredSeq != 0 {
			t.Fatalf("root told in place = %#v, want its hand-backs taken in by the handout", got)
		}
		task := lastArchitectTask(t, pool, "LEGION-100")
		for _, want := range []string{"ask ask-q0", "ask ask-q1", "ask ask-q", "Still with the person"} {
			if !strings.Contains(task, want) {
				t.Fatalf("task told in place = %q, want it to name %q", task, want)
			}
		}
		assertNoArchitectSuspension(t, pool, "LEGION-100")
	})
	t.Run("the act between the two hand-backs", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		runningRoot(t, pool)
		seedChild(t, pool, phase.Implementing)
		applyFact(t, pool, admission, "hand-back", openedBy("ask-q1", 10))
		applyFact(t, pool, admission, "answer-q0", answeredBy("ask-q0", 11))
		applyFact(t, pool, admission, "question", openedBy("ask-q", 12))
		backlogChild(t, pool, admission)

		got := issue(t, pool, "LEGION-100")
		if !got.AwaitingPerson() || got.Answered() || got.Awaiting.Since.Seq != 12 {
			t.Fatalf("root once the member left = %#v, want it waiting unanswered from the newest hand-back 12", got)
		}
		if task := lastArchitectTask(t, pool, "LEGION-100"); task != "" {
			t.Fatalf("architect told %q, want no task for an act it read before its newest hand-back", task)
		}
	})
}

// Round 21 second-review P2-1: two hand-backs and the person's act on another ask, delivered in
// any order while a member runs, give the architect the same task once the member leaves.
func TestTheSameEventsInAnyOrderGiveTheArchitectTheSameTask(t *testing.T) {
	t.Parallel()
	events := []intake.Fact{openedBy("ask-q1", 10), openedBy("ask-q", 11), answeredBy("ask-q0", 12)}
	orders := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	var first string
	for _, order := range orders {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			runningRoot(t, pool)
			seedChild(t, pool, phase.Implementing)
			for _, i := range order {
				applyFact(t, pool, admission, fmt.Sprintf("event-%d", i), events[i])
			}
			backlogChild(t, pool, admission)
			assertAdmittedInItsSlot(t, pool, "the member's leave")
			task := lastArchitectTask(t, pool, "LEGION-100")
			if task == "" {
				t.Fatal("no task told in place")
			}
			if first == "" {
				first = task
			}
			if task != first {
				t.Fatalf("task for order %v = %q, want the same as the first order's %q", order, task, first)
			}
		})
	}
}

// Round 21 outside-whole P3-B: a question delivered after a later one, while the root waits, is
// still named at the resume.
func TestAnOutOfOrderQuestionIsListedAtTheResume(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	applyFact(t, pool, admission, "q1", openedBy("ask-q1", 10))
	applyFact(t, pool, admission, "q3", openedBy("ask-q3", 12))
	applyFact(t, pool, admission, "q2", openedBy("ask-q2", 11))
	applyFact(t, pool, admission, "answer-q1", answeredBy("ask-q1", 20))
	nextFinished(t, pool, admission)
	task := lastArchitectTask(t, pool, "LEGION-100")
	for _, want := range []string{"ask ask-q2", "ask ask-q3"} {
		if !strings.Contains(task, want) {
			t.Fatalf("resume task = %q, want it to name %q", task, want)
		}
	}
}

// Round 21 outside-whole P3-A: a root waits on its question while the approval request of its
// primary document is with the person. The person's answer of the request is a review, which its
// artifact.approved event applies: the answer of the request answers nothing, and the review
// answers the wait, in either order of the two events.
func TestAnApprovalAnswerWaitsForItsReview(t *testing.T) {
	t.Parallel()
	answer := intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-approval", Kind: "approval", State: "answered", Actor: alice, Mark: seqMark(21)}
	review := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 4, Mark: seqMark(21), Actor: alice}
	for _, tc := range []struct {
		name   string
		order  []intake.Fact
		before bool
	}{
		{name: "the answer, then the review", order: []intake.Fact{answer, review}},
		{name: "the review, then the answer", order: []intake.Fact{review, answer}, before: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-q", Since: seqMark(10)})
			seedRequested(t, pool, "LEGION-100")
			applyFact(t, pool, admission, "first", tc.order[0])
			if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() != tc.before {
				t.Fatalf("root after the first of the two = %#v, want its wait ended %t", got, tc.before)
			}
			applyFact(t, pool, admission, "second", tc.order[1])
			assertResumed(t, pool, "was approved")
			if task := lastArchitectTask(t, pool, "LEGION-100"); strings.Contains(task, "not approved") {
				t.Fatalf("resume task = %q, want it told of the approval", task)
			}
		})
	}
}

// Round 20 same-model P2-1: a person's answer of the root's approval request answers a wait on a
// question when the request is of no design document of the root; when it is, its review event
// answers it.
func TestAPersonsAnswerOfTheApprovalRequest(t *testing.T) {
	t.Parallel()
	answer := intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-approval", Kind: "approval", State: "answered", Actor: alice, Mark: seqMark(11)}
	review := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 4, Mark: seqMark(11), Actor: alice}
	for _, tc := range []struct {
		name string
		// requested says the request is of the root's primary document (seedRequested).
		requested bool
	}{
		{name: "a request of no design document of the root"},
		{name: "a request of the root's primary document", requested: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-root", Since: handBack})
			if tc.requested {
				seedRequested(t, pool, "LEGION-100")
			}
			applyFact(t, pool, admission, "approval-answered", answer)
			if !tc.requested {
				// The root holds the row it took at its admission, so the pass that reads the
				// answer resumes it.
				assertResumed(t, pool)
				return
			}
			if got := issue(t, pool, "LEGION-100"); got.Awaiting == nil || got.Answered() {
				t.Fatalf("root after the person answered the approval request = %#v, want it still waiting unanswered", got)
			}
			applyFact(t, pool, admission, "approved", review)
			assertResumed(t, pool)
		})
	}
}

// Round 21 second-review P3-5: a session's progress note that moves the question a root waits on to
// the agent's turn leaves nothing with the person there, so it answers the wait, and the resume
// task says so.
func TestANoteHandingTheAwaitedAskToTheAgentAnswersTheWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	applyFact(t, pool, admission, "question", openedBy("ask-q", 10))
	if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() || got.Answered() {
		t.Fatalf("root after its question = %#v, want it waiting", got)
	}
	applyFact(t, pool, admission, "note", intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-q", WaitingOn: "agent", Actor: outsider, Mark: seqMark(11)})
	// The root holds the row it took at its admission, so the pass that reads the answer
	// resumes it there and then, and what answered the wait is said in the resume task.
	assertResumed(t, pool, "to your turn", "ask-q")
}

// Round 18 outside-whole P1-1: the architect resolves the question its root waits on while another
// of its questions is still with the person. Nobody will answer the closed one, so the wait moves to
// the other, unanswered; the person's answer of that one answers it.
func TestASessionsCloseOfTheAwaitedAskMovesTheWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	applyFact(t, pool, admission, "q", openedBy("ask-q", 10))
	applyFact(t, pool, admission, "q2", openedBy("ask-q2", 11))
	applyFact(t, pool, admission, "resolved", intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-q", Kind: "question", State: "resolved",
		Actor: architect, Mark: seqMark(12)})
	got := issue(t, pool, "LEGION-100")
	if !got.AwaitingPerson() || got.Answered() || got.Awaiting.Ask != "ask-q2" || got.Awaiting.Since.Seq != 10 {
		t.Fatalf("root after its architect closed the awaited question = %#v, want it waiting on ask-q2 from 10", got)
	}
	applyFact(t, pool, admission, "answer-q2", answeredBy("ask-q2", 13))
	// The answer resumes the root in its own pass, and the resume task names the ask answered.
	assertResumed(t, pool, "ask-q2")
}

// Round 18 outside-whole P1-1: a person's reply on the approval request, handing it to the agent,
// answers a root waiting on its question: the person acted on an ask of the root.
func TestAPersonsReplyOnTheRequestAnswersAQuestionWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	awaitingRoot(t, pool, record.Awaiting{Ask: "ask-q", Since: seqMark(10)})
	seedRequested(t, pool, "LEGION-100")
	applyFact(t, pool, admission, "reply", intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice, Mark: seqMark(11)})
	assertResumed(t, pool, "ask-approval")
}

// Round 18 outside-whole P1-1: the architect's edit replaces its question's ask block with
// another, so Dispatch opens the new ask and settlement retracts the old one. The root keeps
// waiting, on the new ask.
func TestARetractionThatOpensAnotherAskKeepsTheRootWaiting(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	applyFact(t, pool, admission, "q", openedBy("ask-q", 10))
	applyFact(t, pool, admission, "q2", openedBy("ask-q2", 11))
	applyFact(t, pool, admission, "retracted", intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-q", Kind: "question", State: "resolved",
		Actor: settler, Mark: seqMark(12)})
	got := issue(t, pool, "LEGION-100")
	if !got.AwaitingPerson() || got.Answered() || got.Awaiting.Ask != "ask-q2" {
		t.Fatalf("root after the retraction = %#v, want it still waiting, on ask-q2", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
}

// A changes request Dispatch recorded before the root's wait began answers nothing: the person gave
// it before the work was handed back to them. One recorded after it answers the wait, also when
// its transaction began before the hand-back's and committed after it, so that its time is the
// earlier one: the issue's event sequence, not Dispatch's time, orders the two. A review carrying
// no sequence was recorded before Dispatch kept one (its migration 0118), so before every wait,
// whatever its time says.
func TestAChangesRequestGivenBeforeTheWaitBeganAnswersNothingOnTheLivePath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		mark     record.EventMark
		answered bool
	}{
		{name: "a review whose event precedes the hand-back's", mark: record.EventMark{Seq: 9, At: handedBackAt.Add(-time.Minute)}},
		{name: "a review after the hand-back", mark: record.EventMark{Seq: 11, At: handedBackAt.Add(time.Minute)}, answered: true},
		{name: "a review whose transaction began before the hand-back's and committed after it",
			mark: record.EventMark{Seq: 11, At: handedBackAt.Add(-time.Millisecond)}, answered: true},
		{name: "a review with no sequence, given before the hand-back", mark: record.EventMark{At: handedBackAt.Add(-time.Minute)}},
		{name: "a review with no sequence, whatever its time", mark: record.EventMark{At: handedBackAt.Add(time.Minute)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			handBackAQuestion(t, pool, admission)
			applyFact(t, pool, admission, "changes-v4", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
				Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path", Mark: tc.mark})
			if tc.answered {
				// The root holds its row, so the pass that reads the answer resumes it.
				assertResumed(t, pool, "requested changes")
			} else if got := issue(t, pool, "LEGION-100"); got.Phase != phase.AwaitingPerson || got.Answered() {
				t.Fatalf("root after %s = %#v, want it still waiting unanswered", tc.name, got)
			}
		})
	}
}

// A person's reply on any ask of a root waiting on a person hands the turn to its architect, the
// tree's only agent while it waits, and so does a person's answer to a question on it: the root is
// answered. A session's reply, whatever turn it leaves, a person's hand-back, and a person's answer
// of the approval request of the root's primary document (a review, whose artifact event answers
// the wait after it) leave it waiting.
func TestAPersonsReplyOnTheRootWakesARootWaitingOnAPerson(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fact  intake.Fact
		wakes bool
	}{
		{name: "a person's reply on the approval request", fact: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice}, wakes: true},
		{name: "a person's answer to a question", fact: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-question", Kind: "question", State: "answered", Actor: alice}, wakes: true},
		{name: "a session's progress note", fact: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: outsider}},
		{name: "the architect's own reply", fact: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "human", Actor: architect}},
		{name: "a person's hand-back", fact: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "human", Actor: alice}},
		{name: "a person's review", fact: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-approval", Kind: "approval", Artifact: "artifact-root", State: "answered", Actor: alice, Mark: seqMark(9)}},
		{name: "a session's resolution of a question", fact: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-question", Kind: "question", State: "resolved", Actor: architect}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-other"})
			seedRequested(t, pool, "LEGION-100")
			applyFact(t, pool, admission, "act", tc.fact)
			if tc.wakes {
				// The root holds its row, so the pass that reads the answer resumes it.
				assertResumed(t, pool)
			} else if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() || got.Answered() {
				t.Fatalf("root after %s = %#v, want it still waiting unanswered", tc.name, got)
			}
		})
	}
}

// The architect hands a question on its admitted root back to the person: the root waits on the
// ask itself and keeps the row it took at its admission. The question here is one the architect's
// tree opened before its last handout and the person moved to the agent's turn, so only the reply
// hands it back. A hand-back by a session outside the tree, or by a person, changes nothing.
func TestAnArchitectsHandBackKeepsItsRowAndWaitsOnThePerson(t *testing.T) {
	t.Parallel()
	since := record.EventMark{Seq: 10}
	for _, tc := range []struct {
		name  string
		reply intake.DispatchAskReply
		want  *record.Awaiting
	}{
		{name: "a human-turn reply on a question",
			reply: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-question", WaitingOn: "human", Actor: architect, Mark: since},
			want:  &record.Awaiting{Ask: "ask-question", Since: since}},
		{name: "a reply from outside the tree",
			reply: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-question", WaitingOn: "human", Actor: outsider, Mark: since}},
		{name: "a person's own hand-back",
			reply: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-question", WaitingOn: "human", Actor: alice, Mark: since}},
		{name: "the architect's progress note",
			reply: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-question", WaitingOn: "agent", Actor: architect, Mark: since}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			seedSlotted(t, pool, "LEGION-100", "A")
			seedWaiting(t, pool, "LEGION-NEXT", "B")
			seedArchitectSession(t, pool, "LEGION-100", architect.ID)
			mirrorAsk(t, pool, record.RootAsk{Issue: "LEGION-100", Ask: "ask-question", Kind: "question", Open: true, WaitingOn: "agent", WaitingOnSeq: 4, Seq: 4, ByTree: true, PersonSeq: 4})
			applyFact(t, pool, admission, "hand-back", tc.reply)

			root := issue(t, pool, "LEGION-100")
			if tc.want == nil {
				if root.Phase != phase.Admitted || root.Awaiting != nil {
					t.Fatalf("root after %s = %#v, want it still admitted", tc.name, root)
				}
				assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
				assertNoAwaitingEffects(t, pool, "LEGION-100")
				return
			}
			if root.Phase != phase.AwaitingPerson || root.Awaiting == nil || root.Awaiting.Ask != tc.want.Ask || root.Awaiting.Since != tc.want.Since ||
				root.Awaiting.AnsweredAt != nil {
				t.Fatalf("root after %s = %#v, want awaiting_person on %#v", tc.name, root, *tc.want)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

// A root waiting on its architect's question is answered by the person's review of its primary
// document too: an approval, or a changes request of its latest version, given after the wait
// began. The root takes the next slot, and the architect's task names the review: the approval, or
// the changes request with its version and reason. A newer version answers no question, nor does a
// changes request given before the question was opened.
func TestAPersonsReviewOfTheSpecAnswersARootWaitingOnItsQuestion(t *testing.T) {
	t.Parallel()
	after := record.EventMark{Seq: 11, At: handedBackAt.Add(time.Minute)}
	for _, tc := range []struct {
		name string
		fact intake.Fact
		// answered says the review answers the root's wait, which the pass that reads it then
		// resumes the root on: it holds the row it kept through the wait, so the cap holds
		// nothing back.
		answered bool
		task     []string
	}{
		{name: "an approval", answered: true, task: []string{"primary document version 4", "was approved"},
			fact: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 4, Mark: after, Actor: alice}},
		{name: "a changes request", answered: true, task: []string{"requested changes", "version 4", "name the rollback path"},
			fact: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 4,
				Reason: "name the rollback path", Mark: after}},
		{name: "a newer version",
			fact: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactVersion, Version: 5, Mark: after}},
		{name: "a changes request given before the question",
			fact: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 4,
				Reason: "name the rollback path", Mark: record.EventMark{Seq: 9, At: handedBackAt.Add(-time.Minute)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-question", Since: handBack})
			seedRequested(t, pool, "LEGION-100")
			applyFact(t, pool, admission, "review", tc.fact)
			if tc.answered {
				assertResumed(t, pool)
			} else if got := issue(t, pool, "LEGION-100"); got.Answered() || got.Awaiting == nil {
				t.Fatalf("root waiting on its question after %s = %#v, want it still waiting unanswered", tc.name, got)
			}
			if !tc.answered {
				return
			}
			task := resumedTask(t, pool, admission)
			for _, want := range tc.task {
				if !strings.Contains(task, want) {
					t.Fatalf("resumed architect's task = %q, want it to name %q", task, want)
				}
			}
		})
	}
}

// A person's act answers only a wait it follows. Dispatch's intake retries a delivery, so an
// answer or a reply given before the architect handed the work back can reach the daemon after
// the wait began; it is the act the architect already read, and the root waits on the person's
// next one, which answers.
func TestAPersonsActRecordedBeforeTheWaitBeganAnswersNoWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stale intake.Fact
		fresh intake.Fact
	}{
		{
			name:  "a reply",
			stale: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice, Mark: record.EventMark{Seq: 19}},
			fresh: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice, Mark: record.EventMark{Seq: 21}},
		},
		{
			name:  "an answered ask",
			stale: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-question", Kind: "question", State: "answered", Actor: alice, Mark: record.EventMark{Seq: 19}},
			fresh: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-question", Kind: "question", State: "answered", Actor: alice, Mark: record.EventMark{Seq: 21}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-other", Since: record.EventMark{Seq: 20}})
			seedRequested(t, pool, "LEGION-100")

			applyFact(t, pool, admission, "act-before-the-wait", tc.stale)
			if got := issue(t, pool, "LEGION-100"); got.Answered() {
				t.Fatalf("root after an act Dispatch recorded before the wait began = %#v, want it still waiting", got)
			}
			applyFact(t, pool, admission, "act-after-the-wait", tc.fresh)
			assertResumed(t, pool)
		})
	}
}

// Dispatch's intake retries a delivery and the daemon naks a failed fact while its consumer moves
// on, so a person's act can reach the daemon before the event that starts the wait it answers. The
// root records the act, and the late event starts no wait: the root keeps its slot and its running
// architect, which already has the act. That holds for a person's reply before the question it
// replies to, and for a reply or an answer on another ask, or a changes request, before the
// question: a changes request the architect was told of while the root ran is never waited on,
// where no later read would ever answer that wait. An act Dispatch recorded before the wait's
// start leaves the wait to start.
func TestAPersonsActDeliveredBeforeTheEventThatStartsItsWaitStartsNoWait(t *testing.T) {
	t.Parallel()
	act := record.EventMark{Seq: 11, At: handedBackAt.Add(time.Minute)}
	early := record.EventMark{Seq: 9, At: handedBackAt.Add(-time.Minute)}
	opened := intake.DispatchAskOpened{Key: "LEGION-100", Ask: "ask-question", Kind: "question", AuthorSession: architect.ID, Mark: handBack}
	changes := func(mark record.EventMark) intake.DispatchArtifact {
		return intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested,
			Version: 4, Reason: "name the rollback path", Mark: mark}
	}
	for _, tc := range []struct {
		name  string
		act   intake.Fact
		waits bool
	}{
		{name: "a person's reply before the question it replies to",
			act: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-question", WaitingOn: "agent", Actor: alice, Mark: act}},
		{name: "a person's reply on another ask before the question",
			act: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice, Mark: act}},
		{name: "a person's answer of another ask before the question",
			act: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-other", Kind: "question", State: "answered", Actor: alice, Mark: act}},
		{name: "a changes request before the question", act: changes(act)},
		{name: "a person's reply Dispatch recorded before the question",
			act: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice, Mark: early}, waits: true},
		{name: "a changes request Dispatch recorded before the question", act: changes(early), waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			seedSlotted(t, pool, "LEGION-100", "A")
			seedWaiting(t, pool, "LEGION-NEXT", "B")
			seedArchitectSession(t, pool, "LEGION-100", architect.ID)
			seedRequested(t, pool, "LEGION-100")

			applyFact(t, pool, admission, "act-delivered-first", tc.act)
			applyFact(t, pool, admission, "wait-start-retried-later", opened)
			got := issue(t, pool, "LEGION-100")
			if tc.waits {
				if !got.AwaitingPerson() || got.Answered() {
					t.Fatalf("root after an act before its wait's start = %#v, want it waiting unanswered", got)
				}
				return
			}
			if got.Phase != phase.Admitted || got.Awaiting != nil {
				t.Fatalf("root after %s = %#v, want it admitted with no wait", tc.name, got)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
			assertNoAwaitingEffects(t, pool, "LEGION-100")
		})
	}
}

// Round 22 same-model P2-1: a person opens an ask to the architect, the architect replies leaving
// the turn with the person, and the person replies handing it back — an ask the root could never
// wait on, so the architect's reply declared nothing. The architect then hands a question to the
// person: the wait begins at that hand-back, and the person's earlier reply, which the architect
// already had, answers nothing.
func TestAnAnsweredHandBackDoesNotStartTheNextWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	applyFact(t, pool, admission, "p-open", intake.DispatchAskOpened{Key: "LEGION-100", Ask: "ask-p", Kind: "question", Mark: seqMark(5)})
	applyFact(t, pool, admission, "a-reply", intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-p", WaitingOn: "human", Actor: architect, Mark: seqMark(6)})
	applyFact(t, pool, admission, "p-reply", intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-p", WaitingOn: "agent", Actor: alice, Mark: seqMark(7)})
	assertAdmittedInItsSlot(t, pool, "a reply on an ask the root cannot wait on")
	applyFact(t, pool, admission, "hand-back", openedBy("ask-q", 20))
	got := issue(t, pool, "LEGION-100")
	if !got.AwaitingPerson() || got.Answered() || got.Awaiting.Ask != "ask-q" || got.Awaiting.Since.Seq != 20 {
		t.Fatalf("root = %#v, task %q, want it waiting on ask-q from 20, unanswered", got, lastArchitectTask(t, pool, "LEGION-100"))
	}
	if task := lastArchitectTask(t, pool, "LEGION-100"); task != "" {
		t.Fatalf("architect told %q, want no task in place", task)
	}
}

// Round 22 second-review P2-1: the architect hands its approval request back and opens a question;
// a person answers the request with a changes request. Whatever order the events arrive in, and
// whether a member of the tree holds the slot meanwhile, the architect hears of that changes
// request once: by the design-changes-requested notice when the root holds its slot, a handout
// that takes in what it handed back before, or by the resume task when the request answered the
// root's wait — never both.
func TestAChangesRequestToldByNoticeIsNotToldAgainInPlace(t *testing.T) {
	t.Parallel()
	request := intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-approval", Kind: "approval", State: "answered", Actor: alice, Mark: seqMark(12)}
	changes := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 4,
		Reason: "name the rollback path", Mark: seqMark(13)}
	for _, tc := range []struct {
		name    string
		guarded bool
		events  []intake.Fact
	}{
		{name: "in sequence, no guard", events: []intake.Fact{requestHandedBack(10), openedBy("ask-q", 11), request, changes}},
		{name: "in sequence, a member mid-phase", guarded: true, events: []intake.Fact{requestHandedBack(10), openedBy("ask-q", 11), request, changes}},
		{name: "reordered by a nak, no guard", events: []intake.Fact{changes, request, requestHandedBack(10), openedBy("ask-q", 11)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			runningRoot(t, pool)
			if tc.guarded {
				seedChild(t, pool, phase.Implementing)
			}
			seedRequested(t, pool, "LEGION-100")
			for i, event := range tc.events {
				applyFact(t, pool, admission, fmt.Sprintf("event-%d", i), event)
			}
			if tc.guarded {
				backlogChild(t, pool, admission)
			}
			if issue(t, pool, "LEGION-100").Answered() {
				nextFinished(t, pool, admission)
			}
			told := len(issueNotices(t, pool, "LEGION-100", "design-changes-requested"))
			if strings.Contains(lastArchitectTask(t, pool, "LEGION-100"), "requested changes") {
				told++
			}
			if told != 1 {
				t.Fatalf("the changes request reached the architect %d times (notices %#v, task %q), want once",
					told, issueNotices(t, pool, "LEGION-100", "design-changes-requested"), lastArchitectTask(t, pool, "LEGION-100"))
			}
		})
	}
}

// A person's approval that answers the wait of a root waiting on its architect's question answers
// it once, by that approval, and the architect hears of it once, from its resume: no
// design-approved notice beside it, and a later admission pass answers nothing more.
func TestAnApprovalAnsweringARootsWaitIsToldOnceByItsResume(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	handBackAQuestion(t, pool, admission)
	applyFact(t, pool, admission, "approved", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
		Kind: intake.DispatchArtifactApproved, Version: 4, Mark: record.EventMark{Seq: 11, At: handedBackAt.Add(time.Minute)}, Actor: alice})
	// The root holds its row, so it resumes in that same fact and its wait, with what answered it,
	// goes with the resume: the task is where the answer is said.
	assertResumed(t, pool, "was approved")
	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	assertResumed(t, pool, "was approved")
	if approvals := issueNotices(t, pool, "LEGION-100", "design-approved"); len(approvals) != 0 {
		t.Fatalf("design-approved notices = %#v, want none for a root its resume tells", approvals)
	}
	nextFinished(t, pool, admission)
	if task := lastArchitectTask(t, pool, "LEGION-100"); !strings.Contains(task, "was approved") {
		t.Fatalf("resume task = %q, want it to say the spec was approved", task)
	}
	starts := 0
	for _, op := range architectOps(t, pool, "LEGION-100") {
		if op == "start" {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("architect starts = %d, want one resume", starts)
	}
}

// A changes request delivered after a newer hand-back takes in only what was handed back at or
// before its review: the question handed back after the review still stands, so once the member
// holding the slot leaves, the root waits from that hand-back, as it would had the events arrived
// in order.
func TestALateChangesRequestKeepsANewerHandBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	seedChild(t, pool, phase.Implementing)
	seedRequested(t, pool, "LEGION-100")
	applyFact(t, pool, admission, "hand-back", openedBy("ask-q", 20))
	applyFact(t, pool, admission, "changes", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
		Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path", Mark: seqMark(18)})
	if got := assertAdmittedInItsSlot(t, pool, "a guard holding the slot"); got.DeclaredSeq != 20 || got.HandoutSeq != 18 {
		t.Fatalf("declared_seq = %d, handout_seq = %d; want the hand-back at 20 kept and the handout at the review's 18", got.DeclaredSeq, got.HandoutSeq)
	}
	backlogChild(t, pool, admission)
	if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() || got.Answered() || got.Awaiting.Ask != "ask-q" || got.Awaiting.Since.Seq != 20 {
		t.Fatalf("root once the member left = %#v, want it waiting on ask-q from 20", got)
	}
}
