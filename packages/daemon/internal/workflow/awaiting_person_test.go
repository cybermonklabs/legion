package workflow

import (
	"context"
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func awaitingRoot(since int64) record.Issue {
	root := askRoot()
	root.Phase = phase.AwaitingPerson
	root.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: since}}
	return root
}

func seedQuestion(t *testing.T, pool *pgxpool.Pool, ask string, seq int64) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutRootAsk(context.Background(), tx, record.RootAsk{
			Issue: "LEGION-208", Ask: ask, Kind: record.AskQuestion, Open: true, Seq: seq, WaitingOn: "human", WaitingOnSeq: seq, ByTree: true})
	})
}

func declaredSeq(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	return recordedRoot(t, pool).DeclaredSeq
}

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
		{"an approval request", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval,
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

func TestTheNewestHandBackIsTheOneTheWaitBeginsAt(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	apply("q1", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q1", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(5)})
	apply("q2", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q2", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(9)})
	if got := declaredSeq(t, pool); got != 9 {
		t.Fatalf("declared_seq = %d, want the newest hand-back 9", got)
	}
}

func TestALateHandBackAtOrBelowTheHandoutDeclaresNothing(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().StartHandout(context.Background(), tx, "LEGION-208") })
	apply("old", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-old", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(1)})
	if got := declaredSeq(t, pool); got != 0 {
		t.Fatalf("declared_seq = %d, want nothing declared at or below the handout", got)
	}
	apply("fresh", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-new", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(2)})
	if got := declaredSeq(t, pool); got != 2 {
		t.Fatalf("declared_seq = %d, want the hand-back past the handout", got)
	}
}

func TestAReplyOnAnAskTheRootCannotWaitOnDeclaresNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed record.RootAsk
		want int64
	}{
		{"a question of the root's own tree", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion,
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, ByTree: true, Seq: 4}, 6},
		{"a question the root's tree did not open", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion,
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, Seq: 4}, 0},
		{"an approval request of the root's tree", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskApproval, Artifact: "artifact-208",
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, ByTree: true, Seq: 4}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			row := tc.seed
			seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutRootAsk(context.Background(), tx, row) })
			apply("hand-back", intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", WaitingOn: "human", Actor: askArchitect, Mark: askSeq(6)})
			if got := declaredSeq(t, pool); got != tc.want {
				t.Fatalf("declared_seq = %d, want %d", got, tc.want)
			}
		})
	}
}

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

func TestAPersonsActThroughTheirTokenAnswersTheWait(t *testing.T) {
	t.Parallel()
	person := map[string]any{"kind": "user", "id": "alice", "proven": true,
		"act": map[string]any{"session": "ses-alice-agent", "session_proven": true, "scopes": []string{"person"}}}
	architect := map[string]any{"kind": "session", "id": askArchitect.ID}
	pod := map[string]any{"kind": "session", "id": "session-alice-pod"}
	question := func(state string, fields map[string]any) map[string]any {
		payload := map[string]any{"id": "ask-q", "kind": record.AskQuestion, "state": state}
		maps.Copy(payload, fields)
		return payload
	}
	resolution := func(kind string, actor map[string]any) map[string]any {
		return map[string]any{"resolution": map[string]any{"kind": kind, "reason": "Settled in the call.", "actor": actor, "at": "2026-12-22T00:00:00Z"}}
	}
	for _, tc := range []struct {
		name, eventType string
		actor, payload  map[string]any
		answer          record.Answer
	}{
		{"a person's resolve through their token", "ask.resolved", person, question("resolved", resolution("resolved", person)), record.AnsweredByAsk},
		{"a person's retract through their token", "ask.resolved", person, question("resolved", resolution("retracted", person)), record.AnsweredByAsk},
		{"a person's answer through their token", "ask.answered", person,
			question("answered", map[string]any{"answer": map[string]any{"user": "alice", "selected": []string{"Yes"}, "act": person["act"]}}), record.AnsweredByAsk},
		{"a person's decline through their token", "ask.resolved", person,
			question("resolved", map[string]any{"resolution": map[string]any{"kind": intake.ResolutionDeclined, "reason": "", "dispatch_words": "declined",
				"actor": person, "at": "2026-12-22T00:00:00Z"}}), record.AnsweredByDecline},
		{"the asking architect's retract of its own question", "ask.resolved", architect, question("resolved", resolution("retracted", architect)), ""},
		{"a person's pod's resolve of the question", "ask.resolved", pod, question("resolved", resolution("resolved", pod)), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
			seedQuestion(t, pool, "ask-q", 4)
			seedQuestion(t, pool, "ask-second", 5)
			raw, err := json.Marshal(map[string]any{"id": 80, "issue_key": "LEGION-208", "seq": 8, "type": tc.eventType, "notify": true,
				"created_at": "2026-12-22T00:00:00Z", "actor": tc.actor, "payload": tc.payload})
			if err != nil {
				t.Fatal(err)
			}
			fact, unread, err := intake.DecodeDispatchEvent("LEGION", "LEGION-208", raw)
			if err != nil || fact == nil || len(unread) != 0 {
				t.Fatalf("the %s decodes to %#v, unread %q, %v; want a fact", tc.eventType, fact, unread, err)
			}
			apply("act", fact)
			awaiting := recordedRoot(t, pool).Awaiting
			if tc.answer == "" {
				if awaiting == nil || awaiting.AnsweredAt != nil || awaiting.Ask != "ask-second" {
					t.Fatalf("awaiting = %+v, want the wait moved to ask-second and unanswered", awaiting)
				}
				return
			}
			if awaiting == nil || awaiting.AnsweredAt == nil || awaiting.AnsweredBy != tc.answer {
				t.Fatalf("awaiting = %+v, want it answered by %s", awaiting, tc.answer)
			}
		})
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

func TestAHeldChildDoesNotStartWhileItsRootWaitsOnAPerson(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := awaitingRoot(3)
	answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	root.Generation = 4
	root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy, root.Awaiting.AnsweredDetail = &answered, record.AnsweredByAsk, "ask-q"
	seedAt(t, pool, root, phase.AwaitingPerson)
	seedAdmittedChild(t, pool, "LEGION-209")
	seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
	seedMirror(t, pool, "LEGION-300", "done")

	startUnblockedChildren(t, pool, testEngine(nil))
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the child = %s, want it admitted until its root resumes", got)
	}
	assertOutboxKinds(t, pool, []string{})
}

func TestAHeldChildDoesNotStartWhileItsHandedOverRootWaitsOnAPerson(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := awaitingRoot(3)
	answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	root.Generation = 4
	root.Status, root.HandedOver = "todo", true
	root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy, root.Awaiting.AnsweredDetail = &answered, record.AnsweredByAsk, "ask-q"
	seedAt(t, pool, root, phase.AwaitingPerson)
	seedAdmittedChild(t, pool, "LEGION-209")
	seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
	seedMirror(t, pool, "LEGION-300", "done")

	startUnblockedChildren(t, pool, testEngine(nil))
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the child = %s, want it admitted until its root resumes", got)
	}
	assertOutboxKinds(t, pool, []string{})
}

func reconcileWait(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	engine := testEngine(nil)
	changed := false
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		_, changed, err = engine.ReconcileAwaiting(ctx, tx, "LEGION", []record.Issue{recordedRoot(t, pool)}, nil)
		return err
	}); err != nil {
		t.Fatalf("reconcile the wait: %v", err)
	}
	return changed
}

func TestTheReconcileLeavesAQuestionWaitAsItIs(t *testing.T) {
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
			if tc.older {
				seedQuestion(t, pool, "ask-older", 4)
				seedQuestion(t, pool, "ask-q", 7)
			}
			reconcileWait(t, pool)
			got := recordedRoot(t, pool)
			if got.Awaiting == nil || got.Awaiting.Ask != "ask-q" || got.Answered() || got.Awaiting.Since.Seq != 7 {
				t.Fatalf("wait = %#v, want it left on ask-q from 7, unanswered", got.Awaiting)
			}
		})
	}
}
