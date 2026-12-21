package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// awaitingRoot is askRoot waiting on question ask-q, from the hand-back at since.
func awaitingRoot(since int64) record.Issue {
	root := askRoot()
	root.Phase = phase.AwaitingPerson
	root.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: since}}
	return root
}

// seedQuestion records the mirror row of a tree question of LEGION-208 at seq, with the person.
func seedQuestion(t *testing.T, pool *pgxpool.Pool, ask string, seq int64) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutRootAsk(context.Background(), tx, record.RootAsk{
			Issue: "LEGION-208", Ask: ask, Kind: record.AskQuestion, Open: true, Seq: seq, WaitingOn: "human", WaitingOnSeq: seq, ByTree: true})
	})
}

// declaredSeq is what LEGION-208's record holds as its architect's newest hand-back.
func declaredSeq(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	return recordedRoot(t, pool).DeclaredSeq
}

// A question a session of the root's own tree opens is the architect handing work to the person,
// and is recorded as the hand-back the next admission pass decides on. A question anyone else
// opens, and an approval request, hand back nothing: the root is not waiting on either.
func TestOnlyATreeSessionsQuestionDeclaresAHandBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.DispatchAskOpened
		want int64
	}{
		{"a tree session's question", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion,
			AuthorSession: askArchitect.ID, Mark: askSeq(5)}, 5},
		{"a question opened outside the tree", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion,
			AuthorSession: askOutsider.ID, Mark: askSeq(5)}, 0},
		{"the gate's approval request", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval,
			AuthorSession: askArchitect.ID, Mark: askSeq(5)}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			apply("opened", tc.fact)
			if got := declaredSeq(t, pool); got != tc.want {
				t.Fatalf("declared_seq = %d, want %d", got, tc.want)
			}
			if got := recordedRoot(t, pool).Phase; got != phase.Admitted {
				t.Fatalf("phase = %s, want the root left admitted: the mirror decides nothing", got)
			}
		})
	}
}

// A hand-back is the newest one the architect made since the daemon last gave it work: the wait
// that follows begins there, so a question answered before it does not answer the wait the next
// question starts (round 22's declared_seq finding).
func TestTheNewestHandBackIsTheOneTheWaitBeginsAt(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	apply("q1", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q1", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(5)})
	apply("q2", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q2", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(9)})
	if got := declaredSeq(t, pool); got != 9 {
		t.Fatalf("declared_seq = %d, want the newest hand-back 9", got)
	}
}

// A hand-back at or below the root's last handout belongs to work the daemon already handed out
// again — a redelivered event of the generation before, or of the turn the handout started — and
// declares nothing.
func TestALateHandBackAtOrBelowTheHandoutDeclaresNothing(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().StartHandout(context.Background(), tx, "LEGION-208") })
	// The root's record holds sequence 1, so the handout stands there.
	apply("old", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-old", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(1)})
	if got := declaredSeq(t, pool); got != 0 {
		t.Fatalf("declared_seq = %d, want nothing declared at or below the handout", got)
	}
	apply("fresh", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-new", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(2)})
	if got := declaredSeq(t, pool); got != 2 {
		t.Fatalf("declared_seq = %d, want the hand-back past the handout", got)
	}
}

// Only a question opened by the tree can hand its work back to the person.
// Even a deploy with a legacy gate row must not wait on an approval request.
func TestAReplyOnAnAskTheRootCannotWaitOnDeclaresNothing(t *testing.T) {
	t.Parallel()
	approved := 2
	for _, tc := range []struct {
		name string
		seed record.RootAsk
		gate *record.DesignGate
		want int64
	}{
		{"a question of the root's own tree", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion,
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, ByTree: true, Seq: 4}, nil, 6},
		{"a question the root's tree did not open", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion,
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, Seq: 4}, nil, 0},
		{"an approval request no gate names", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskApproval, Artifact: "artifact-208",
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, ByTree: true, Seq: 4}, nil, 0},
		{"the request of the root's closed gate", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskApproval, Artifact: "artifact-208",
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, Seq: 4}, &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2}, 0},
		{"a request of another document than the gate's", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskApproval, Artifact: "artifact-other",
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, Seq: 4}, &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2}, 0},
		{"the request of a gate already open", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskApproval, Artifact: "artifact-208",
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, Seq: 4}, &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2,
			ApprovedVersion: &approved}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			row := tc.seed
			seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutRootAsk(context.Background(), tx, row) })
			if tc.gate != nil {
				seedGate(t, pool, *tc.gate)
			}
			apply("hand-back", intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", WaitingOn: "human", Actor: askArchitect, Mark: askSeq(6)})
			if got := declaredSeq(t, pool); got != tc.want {
				t.Fatalf("declared_seq = %d, want %d", got, tc.want)
			}
		})
	}
}

// Dispatch's settlement restoring an ask is nobody's act: it declares no hand-back. A restoration
// that leaves the root's awaited question closed takes it away from the person, and with nothing
// else with them the wait is answered by the retraction it restored.
func TestARestoredAskDeclaresNothingAndCanEndTheWait(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
	seedQuestion(t, pool, "ask-q", 4)
	apply("restored", intake.DispatchAskRestored{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: false, Mark: askSeq(7)})
	root := recordedRoot(t, pool)
	if root.DeclaredSeq != 0 {
		t.Fatalf("declared_seq = %d, want a restoration to declare nothing", root.DeclaredSeq)
	}
	if root.Awaiting == nil || root.Awaiting.AnsweredAt == nil || root.Awaiting.AnsweredBy != record.AnsweredByClosed {
		t.Fatalf("awaiting = %+v, want the wait answered by the ask being closed", root.Awaiting)
	}
}

// A person's act on any ask of the root answers its wait the moment it arrives, and the act is
// named in the record: the architect may have asked the question it answers in another thread.
// An act Dispatch recorded at or before the wait began is one the person gave before the work was
// handed back to them, and answers nothing.
func TestOnlyAPersonsActAfterTheWaitBeganAnswersIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		ask    string
		mark   record.EventMark
		answer record.Answer
	}{
		{"on the awaited question", "ask-q", askSeq(8), record.AnsweredByAsk},
		{"on another ask of the root", "ask-other", askSeq(8), record.AnsweredByReply},
		{"recorded before the wait began", "ask-q", askSeq(2), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
			seedQuestion(t, pool, "ask-q", 4)
			seedQuestion(t, pool, "ask-other", 4)
			apply("answered", intake.DispatchAskClosed{Key: "LEGION-208", Ask: tc.ask, Kind: record.AskQuestion, State: "answered",
				Actor: askPerson, Mark: tc.mark})
			awaiting := recordedRoot(t, pool).Awaiting
			if tc.answer == "" {
				if awaiting == nil || awaiting.AnsweredAt != nil {
					t.Fatalf("awaiting = %+v, want the root still waiting", awaiting)
				}
				return
			}
			if awaiting == nil || awaiting.AnsweredAt == nil || awaiting.AnsweredBy != tc.answer || awaiting.AnsweredDetail != tc.ask {
				t.Fatalf("awaiting = %+v, want it answered by %s on %s", awaiting, tc.answer, tc.ask)
			}
		})
	}
}

// When an item of the wait leaves the person by an act that is nobody's answer, the wait moves to
// what is still with them, and is answered only once nothing is. Here a session of the tree hands
// the awaited question back to the agent while a second question is still with the person: the
// wait moves to that question, and the person's answer of it ends the wait.
func TestAnItemLeavingThePersonMovesTheWait(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
	seedQuestion(t, pool, "ask-q", 4)
	seedQuestion(t, pool, "ask-second", 5)
	apply("note", intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", WaitingOn: "agent", Actor: askArchitect, Mark: askSeq(8)})
	moved := recordedRoot(t, pool).Awaiting
	if moved == nil || moved.AnsweredAt != nil || moved.Ask != "ask-second" {
		t.Fatalf("awaiting = %+v, want the wait moved to ask-second and unanswered", moved)
	}
	apply("answered", intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-second", Kind: record.AskQuestion, State: "answered",
		Actor: askPerson, Mark: askSeq(9)})
	answered := recordedRoot(t, pool).Awaiting
	if answered == nil || answered.AnsweredAt == nil || answered.AnsweredBy != record.AnsweredByAsk {
		t.Fatalf("awaiting = %+v, want the moved wait answered", answered)
	}
}

// A session handing the last question of the wait to the agent's turn leaves the person asked
// nothing, so the wait is answered: the architect looks again rather than waiting for good.
func TestASessionHandingTheLastQuestionToTheAgentAnswersTheWait(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
	seedQuestion(t, pool, "ask-q", 4)
	apply("note", intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", WaitingOn: "agent", Actor: askArchitect, Mark: askSeq(8)})
	awaiting := recordedRoot(t, pool).Awaiting
	if awaiting == nil || awaiting.AnsweredAt == nil || awaiting.AnsweredBy != record.AnsweredByTurn {
		t.Fatalf("awaiting = %+v, want the wait answered by the turn moving to the agent", awaiting)
	}
}

// A close of the awaited question by anyone who is not a person ends the wait when nothing else is
// with the person, named by who closed it, so the resume task can say so.
func TestACloseOfTheAwaitedQuestionAnswersTheWaitWithItsCloser(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		actor  dispatch.Actor
		answer record.Answer
		detail string
	}{
		{"a session of the root's tree", askArchitect, record.AnsweredByClosed, "a session of your tree"},
		{"a session outside it", askOutsider, record.AnsweredByClosed, "someone outside your tree"},
		{"Dispatch's settlement", dispatch.SettlementActor, record.AnsweredByRetraction, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
			seedQuestion(t, pool, "ask-q", 4)
			apply("closed", intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, State: "resolved",
				Actor: tc.actor, Mark: askSeq(8)})
			awaiting := recordedRoot(t, pool).Awaiting
			if awaiting == nil || awaiting.AnsweredAt == nil || awaiting.AnsweredBy != tc.answer || awaiting.AnsweredDetail != tc.detail {
				t.Fatalf("awaiting = %+v, want it answered by %s (%q)", awaiting, tc.answer, tc.detail)
			}
		})
	}
}

func TestDesignEventsLeaveAnOrdinaryQuestionAndItsLegacyGateAlone(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
	seedQuestion(t, pool, "ask-q", 4)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2, ApprovedVersion: new(2)})
	for _, kind := range []intake.DispatchArtifactKind{intake.DispatchArtifactVersion, intake.DispatchArtifactApproved, intake.DispatchArtifactChangesRequested} {
		apply(string(kind), intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: kind, Version: 3,
			Mark: askSeq(8), Actor: askPerson, Reason: "say more", Issue: &dispatch.Issue{Key: "LEGION-208", PrimaryArtifactID: "artifact-208"}})
		waiting := recordedRoot(t, pool).Awaiting
		if waiting == nil || waiting.Ask != "ask-q" || waiting.AnsweredAt != nil {
			t.Fatalf("%s: wait = %+v, want the question still open", kind, waiting)
		}
		gate := recordedGate(t, pool)
		if gate == nil || gate.LatestVersion != 2 || gate.ApprovedVersion == nil || *gate.ApprovedVersion != 2 || gate.ToldChangesVersion != nil {
			t.Fatalf("%s: legacy gate = %+v, want unchanged approval of version 2", kind, gate)
		}
	}
	var approved bool
	if err := pool.QueryRow(t.Context(), `select exists (
		select 1 from design_approvals where issue = 'LEGION-208' and document = 'artifact-208' and version = 3
	)`).Scan(&approved); err != nil || !approved {
		t.Fatalf("approval of version 3 = %t, %v; want the evidence recorded separately from the question and the old gate", approved, err)
	}
	apply("answer", intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, State: "answered", Actor: askPerson, Mark: askSeq(10)})
	if got := recordedRoot(t, pool).Awaiting; got == nil || got.AnsweredBy != record.AnsweredByAsk {
		t.Fatalf("wait = %+v, want answered by the person on ask-q", got)
	}
}

func TestAHandBackRecordsWhenTheWaitBegins(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	at := time.Date(2026, 9, 23, 1, 2, 3, 0, time.UTC)
	apply("q", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, AuthorSession: askArchitect.ID,
		Mark: record.EventMark{Seq: 5, At: at}})
	if root := recordedRoot(t, pool); root.DeclaredSeq != 5 || !root.DeclaredAt.Equal(at) {
		t.Fatalf("declared = %d at %s, want 5 at %s", root.DeclaredSeq, root.DeclaredAt, at)
	}
}

func TestLeavingPreservesTheLegacyChangesReview(t *testing.T) {
	t.Parallel()
	pool, _ := askRig(t)
	root := awaitingRoot(3)
	answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy = &answered, record.AnsweredByChanges
	root.Awaiting.AnsweredDetail = `version 2: "say more"`
	seedAt(t, pool, root, phase.AwaitingPerson)
	mark := record.EventMark{Seq: 8}
	seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: "artifact-208", LatestVersion: 2,
		ToldChangesVersion: new(2), ToldChangesReason: "say more", ToldChangesMark: mark})
	closeIssue(t, pool, testEngine(config.DesignGateRootIssues, nil), root.Key, "", "backlog", 20)
	if got := recordedRoot(t, pool); got.Phase != phase.Done || !got.Lingers() || got.Awaiting != nil {
		t.Fatalf("root phase = %s, linger = %t, wait = %+v; want done, lingering and no wait", got.Phase, got.Lingers(), got.Awaiting)
	}
	var shown string
	if err := pool.QueryRow(t.Context(), `select status from dispatch_issues where key = $1 and dispatch_seq = $2`, root.Key, 20).Scan(&shown); err != nil || shown != "backlog" {
		t.Fatalf("Dispatch showed %q at event 20: %v; want backlog", shown, err)
	}
	if gate := recordedGate(t, pool); gate == nil || gate.ToldChangesVersion == nil || *gate.ToldChangesVersion != 2 ||
		gate.ToldChangesReason != "say more" || gate.ToldChangesMark.Seq != 8 {
		t.Fatalf("legacy gate = %+v, want unchanged changes review", gate)
	}
}

func TestAHeldChildDoesNotStartWhileItsRootWaitsOnAPerson(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := awaitingRoot(3)
	answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	root.Generation = 4
	root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy, root.Awaiting.AnsweredDetail = &answered, record.AnsweredByApproval, "version 3"
	seedAt(t, pool, root, phase.AwaitingPerson)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedAdmittedChild(t, pool, "LEGION-209")
	seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
	seedMirror(t, pool, "LEGION-300", "done")

	startUnblockedChildren(t, pool, testEngine(config.DesignGateRootIssues, nil))
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the child = %s, want it admitted until its root resumes", got)
	}
	assertOutboxKinds(t, pool, []string{})
}

// The same holds for a root the waiting line carries: a root handed to Legion that a person
// answered, and that holds no slot again yet, is a candidate record.Waiting lists, so a judgement
// that read liveness alone would start its children before the root resumes.
func TestAHeldChildDoesNotStartWhileItsHandedOverRootWaitsOnAPerson(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := awaitingRoot(3)
	answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	root.Generation = 4
	root.Status, root.HandedOver = "todo", true
	root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy, root.Awaiting.AnsweredDetail = &answered, record.AnsweredByApproval, "version 3"
	seedAt(t, pool, root, phase.AwaitingPerson)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedAdmittedChild(t, pool, "LEGION-209")
	seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
	seedMirror(t, pool, "LEGION-300", "done")

	startUnblockedChildren(t, pool, testEngine(config.DesignGateRootIssues, nil))
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the child = %s, want it admitted until its root resumes", got)
	}
	assertOutboxKinds(t, pool, []string{})
}

func TestLegacyDesignWaitReconcilesWithoutApproval(t *testing.T) {
	t.Parallel()
	for _, question := range []bool{false, true} {
		t.Run(fmt.Sprintf("question=%t", question), func(t *testing.T) {
			pool := migratedPool(t)
			root := awaitingRoot(5)
			root.Awaiting.Ask = ""
			root.Awaiting.Artifact, root.Awaiting.GateVersion = "artifact-208", 3
			seedAt(t, pool, root, phase.AwaitingPerson)
			seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: "artifact-208", LatestVersion: 3})
			if question {
				seedQuestion(t, pool, "ask-q", 4)
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, changed, err := engine.ReconcileAwaiting(t.Context(), tx, "LEGION", []record.Issue{root}, nil)
				if err == nil && !changed {
					t.Error("admission did not resolve the retired approval wait")
				}
				return err
			})
			got := recordedRoot(t, pool)
			if question {
				if got.Awaiting == nil || got.Awaiting.Ask != "ask-q" || got.Awaiting.GateVersion != 0 || got.Answered() || got.Awaiting.Since.Seq != 5 {
					t.Fatalf("wait = %#v, want an unanswered wait on ask-q from sequence 5", got.Awaiting)
				}
				return
			}
			if !got.Answered() || got.Awaiting.AnsweredBy == record.AnsweredByApproval {
				t.Fatalf("wait = %#v, want ended without recording approval", got.Awaiting)
			}
		})
	}
}

func TestAQuestionWaitRemainsOnItsOwnQuestion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		older bool
	}{
		{name: "an older question also with the person", older: true},
		{name: "no question with the person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := askRoot()
			root.Phase = phase.AwaitingPerson
			root.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 7}}
			seedAt(t, pool, root, phase.AwaitingPerson)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3})
			if tc.older {
				seedQuestion(t, pool, "ask-older", 4)
				seedQuestion(t, pool, "ask-q", 7)
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, changed, err := engine.ReconcileAwaiting(t.Context(), tx, "LEGION", []record.Issue{root}, nil)
				if changed {
					t.Error("admission reported a change to the question wait")
				}
				return err
			})
			got := recordedRoot(t, pool)
			if got.Awaiting == nil || got.Awaiting.Ask != "ask-q" || got.Awaiting.GateVersion != 0 || got.Answered() || got.Awaiting.Since.Seq != 7 {
				t.Fatalf("wait = %#v, want it left on ask-q from 7, unanswered", got.Awaiting)
			}
		})
	}
}
