package workflow

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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

func seedGateRequest(t *testing.T, pool *pgxpool.Pool, seq int64) {
	t.Helper()
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: gateDoc, LatestVersion: 2})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutRootAsk(context.Background(), tx, record.RootAsk{Issue: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval,
			Artifact: gateDoc, Open: true, WaitingOn: "agent", WaitingOnSeq: seq, Seq: seq})
	})
}

func seedRequestWithThePerson(t *testing.T, pool *pgxpool.Pool, key, document string, seq int64) {
	t.Helper()
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: document, LatestVersion: 2})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutRootAsk(context.Background(), tx, record.RootAsk{Issue: key, Ask: "ask-approval", Kind: record.AskApproval,
			Artifact: document, Open: true, Seq: seq, WaitingOn: "human", WaitingOnSeq: seq, ByTree: true})
	})
}

func requestHandBack(mark record.EventMark) intake.DispatchAskReply {
	return intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-approval", WaitingOn: "human", Actor: askArchitect, Mark: mark}
}

func TestAnOpenedAskDeclaresNoHandBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.DispatchAskOpened
	}{
		{"a tree session's question", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion,
			AuthorSession: askArchitect.ID, Mark: askSeq(5)}},
		{"a question opened outside the tree", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion,
			AuthorSession: askOutsider.ID, Mark: askSeq(5)}},
		{"the gate's approval request", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval,
			AuthorSession: askArchitect.ID, Mark: askSeq(5)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			apply("opened", tc.fact)
			if got := declaredSeq(t, pool); got != 0 {
				t.Fatalf("declared_seq = %d, want nothing declared: only the architect's declared wait defers its start", got)
			}
			if got := mirroredAsk(t, pool, tc.fact.Ask); got == nil || !got.WithHuman() {
				t.Fatalf("mirror row = %#v, want the ask mirrored with the person", got)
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
	seedGateRequest(t, pool, 4)
	apply("first", requestHandBack(askSeq(5)))
	apply("note", intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-approval", WaitingOn: "agent", Actor: askArchitect, Mark: askSeq(7)})
	apply("second", requestHandBack(askSeq(9)))
	if got := declaredSeq(t, pool); got != 9 {
		t.Fatalf("declared_seq = %d, want the newest hand-back 9", got)
	}
}

func TestALateHandBackAtOrBelowTheHandoutDeclaresNothing(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedGateRequest(t, pool, 2)
	if _, err := pool.Exec(context.Background(), `update issues set last_dispatch_seq = 3 where key = 'LEGION-208'`); err != nil {
		t.Fatal(err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().StartHandout(context.Background(), tx, "LEGION-208") })
	apply("old", requestHandBack(askSeq(3)))
	if got := declaredSeq(t, pool); got != 0 {
		t.Fatalf("declared_seq = %d, want nothing declared at or below the handout", got)
	}
	apply("note", intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-approval", WaitingOn: "agent", Actor: askArchitect, Mark: askSeq(4)})
	apply("fresh", requestHandBack(askSeq(5)))
	if got := declaredSeq(t, pool); got != 5 {
		t.Fatalf("declared_seq = %d, want the hand-back past the handout", got)
	}
}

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
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, ByTree: true, Seq: 4}, nil, 0},
		{"a question the root's tree did not open", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion,
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, Seq: 4}, nil, 0},
		{"an approval request no gate names", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskApproval, Artifact: "artifact-208",
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, ByTree: true, Seq: 4}, nil, 0},
		{"the request of the root's closed gate", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskApproval, Artifact: "artifact-208",
			Open: true, WaitingOn: "agent", WaitingOnSeq: 4, Seq: 4}, &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2}, 6},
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
	seedRequestWithThePerson(t, pool, "LEGION-208", gateDoc, 6)
	apply("note", intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", WaitingOn: "agent", Actor: askArchitect, Mark: askSeq(8)})
	moved := recordedRoot(t, pool).Awaiting
	if moved == nil || moved.AnsweredAt != nil || moved.Ask != "" || moved.GateVersion != 2 || moved.Artifact != gateDoc || moved.Since.Seq != 3 {
		t.Fatalf("awaiting = %+v, want the wait moved to the approval request of %s version 2 from 3 and unanswered, not to the question ask-second",
			moved, gateDoc)
	}
	apply("changes", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: gateDoc, Kind: intake.DispatchArtifactChangesRequested,
		Version: 2, Reason: "say more", Mark: askSeq(9)})
	answered := recordedRoot(t, pool).Awaiting
	if answered == nil || answered.AnsweredAt == nil || answered.AnsweredBy != record.AnsweredByChanges || answered.AnsweredDocument == nil ||
		answered.AnsweredDocument.Artifact != gateDoc || answered.AnsweredDocument.Version != 2 {
		t.Fatalf("awaiting = %+v, want the moved wait answered by the person's changes request on %s version 2", answered, gateDoc)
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

func TestAnotherQuestionLeavingThePersonLeavesAnOldQuestionWaitAsItIs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.Fact
	}{
		{"the architect's close of the other question", intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q2", Kind: record.AskQuestion,
			State: "resolved", Actor: askArchitect, Mark: askSeq(8)}},
		{"a session's note handing the other question to the agent", intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q2",
			WaitingOn: "agent", Actor: askArchitect, Mark: askSeq(8)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
			seedQuestion(t, pool, "ask-q", 4)
			seedQuestion(t, pool, "ask-q2", 5)
			apply("left", tc.fact)
			awaiting := recordedRoot(t, pool).Awaiting
			if awaiting == nil || awaiting.AnsweredAt != nil || awaiting.Ask != "ask-q" || awaiting.GateVersion != 0 || awaiting.Since.Seq != 3 {
				t.Fatalf("awaiting = %+v, want the wait on ask-q from 3 left unanswered: ask-q2 is not what it waits on, and ask-q is still with the person", awaiting)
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
		detail          string
	}{
		{"a person's resolve through their token", "ask.resolved", person, question("resolved", resolution("resolved", person)), record.AnsweredByAsk, ""},
		{"a person's retract through their token", "ask.resolved", person, question("resolved", resolution("retracted", person)), record.AnsweredByAsk, ""},
		{"a person's answer through their token", "ask.answered", person,
			question("answered", map[string]any{"answer": map[string]any{"user": "alice", "selected": []string{"Yes"}, "act": person["act"]}}), record.AnsweredByAsk, ""},
		{"a person's decline through their token", "ask.resolved", person,
			question("resolved", map[string]any{"resolution": map[string]any{"kind": intake.ResolutionDeclined, "reason": "", "dispatch_words": "declined",
				"actor": person, "at": "2026-12-22T00:00:00Z"}}), record.AnsweredByDecline, ""},
		{"a person's approval of the spec through their token", "artifact.approved", person,
			map[string]any{"artifact_id": "artifact-208", "version": 2, "kind": "person", "actor": person}, record.AnsweredByApproval, ""},
		{"the asking architect's retract of its own question", "ask.resolved", architect, question("resolved", resolution("retracted", architect)),
			record.AnsweredByClosed, "a session of your tree"},
		{"a person's pod's resolve of the question", "ask.resolved", pod, question("resolved", resolution("resolved", pod)),
			record.AnsweredByClosed, "someone outside your tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
			seedQuestion(t, pool, "ask-q", 4)
			seedQuestion(t, pool, "ask-second", 5)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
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
			if awaiting == nil || awaiting.AnsweredAt == nil || awaiting.AnsweredBy != tc.answer {
				t.Fatalf("awaiting = %+v, want it answered by %s", awaiting, tc.answer)
			}
			if tc.detail != "" && awaiting.AnsweredDetail != tc.detail {
				t.Fatalf("awaiting = %+v, want it closed by %q: no person acted, so the wait ends as closed", awaiting, tc.detail)
			}
			if awaiting.Ask != "ask-q" || awaiting.GateVersion != 0 {
				t.Fatalf("awaiting = %+v, want it kept on ask-q: a wait never moves to another question such as ask-second", awaiting)
			}
		})
	}
}

func TestAPersonsReviewOfTheSpecAnswersAQuestionWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		kind   intake.DispatchArtifactKind
		mark   record.EventMark
		answer record.Answer
	}{
		{"an approval", intake.DispatchArtifactApproved, askSeq(8), record.AnsweredByApproval},
		{"a changes request", intake.DispatchArtifactChangesRequested, askSeq(8), record.AnsweredByChanges},
		{"a review given before the wait began", intake.DispatchArtifactApproved, askSeq(2), ""},
		{"a new version of the spec", intake.DispatchArtifactVersion, askSeq(8), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
			seedQuestion(t, pool, "ask-q", 4)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
			review := intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: tc.kind, Version: 2,
				Reason: "say more", Mark: tc.mark}
			if tc.kind == intake.DispatchArtifactApproved {
				review.Actor = askPerson
			}
			apply("review", review)
			awaiting := recordedRoot(t, pool).Awaiting
			if tc.answer == "" {
				if awaiting == nil || awaiting.AnsweredAt != nil {
					t.Fatalf("awaiting = %+v, want the root still waiting", awaiting)
				}
				return
			}
			if awaiting == nil || awaiting.AnsweredAt == nil || awaiting.AnsweredBy != tc.answer || awaiting.AnsweredDocument == nil ||
				awaiting.AnsweredDocument.Version != 2 {
				t.Fatalf("awaiting = %+v, want it answered by %s, of version 2", awaiting, tc.answer)
			}
		})
	}
}

func TestAChangesRequestThatAnswersAWaitIsNotAlsoToldAsANotice(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
	seedQuestion(t, pool, "ask-q", 4)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
	before := outboxRows(t, pool)
	apply("changes", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactChangesRequested,
		Version: 2, Reason: "say more", Mark: askSeq(8)})
	if got := outboxRows(t, pool); got != before {
		t.Fatalf("outbox rows = %d, want no notice beside the answered wait (%d)", got, before)
	}
}

func TestAChangesRequestToldByNoticeIsAHandout(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedGateRequest(t, pool, 4)
	apply("handed back", requestHandBack(askSeq(5)))
	if got := declaredSeq(t, pool); got != 5 {
		t.Fatalf("declared_seq = %d, want the hand-back recorded", got)
	}
	apply("changes", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactChangesRequested,
		Version: 2, Reason: "say more", Mark: askSeq(8)})
	root := recordedRoot(t, pool)
	if root.DeclaredSeq != 0 {
		t.Fatalf("declared_seq = %d, want the notice to clear what was handed back", root.DeclaredSeq)
	}
	if root.HandoutSeq < 8 {
		t.Fatalf("handout_seq = %d, want it at the notice's review (8) or past it", root.HandoutSeq)
	}
}

func TestALateChangesRequestKeepsANewerHandBack(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedGateRequest(t, pool, 4)
	apply("handed back", requestHandBack(askSeq(20)))
	apply("changes", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactChangesRequested,
		Version: 2, Reason: "say more", Mark: askSeq(18)})
	root := recordedRoot(t, pool)
	if root.DeclaredSeq != 20 || root.HandoutSeq != 18 {
		t.Fatalf("declared_seq = %d, handout_seq = %d; want the hand-back at 20 kept and the handout at the review's 18",
			root.DeclaredSeq, root.HandoutSeq)
	}
}

func TestAHandBackRecordsWhenTheWaitBegins(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedGateRequest(t, pool, 4)
	at := time.Date(2026, 9, 23, 1, 2, 3, 0, time.UTC)
	apply("handed back", requestHandBack(record.EventMark{Seq: 5, At: at}))
	if root := recordedRoot(t, pool); root.DeclaredSeq != 5 || !root.DeclaredAt.Equal(at) {
		t.Fatalf("declared = %d at %s, want 5 at %s", root.DeclaredSeq, root.DeclaredAt, at)
	}
}

func TestAnAnswerADeclaredWaitOwnsWakesNoOtherWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		waiting string
		owned   *DeclaredAnswer
		want    string
	}{
		{"the root's wait on the same ask", "ask-q", &DeclaredAnswer{Revision: 4, Answered: 8}, "ended"},
		{"the root's wait on another ask", "ask-other", &DeclaredAnswer{Revision: 4, Answered: 8}, "kept"},
		{"an earlier act the declared wait's newest answer covers", "ask-q", &DeclaredAnswer{Revision: 4, Answered: 9}, "ended"},
		{"an answer no declared wait owns", "ask-q", nil, "answered"},
		{"an answer after the declared wait's answer", "ask-q", &DeclaredAnswer{Revision: 4, Answered: 7}, "answered"},
		{"an answer before the revision the wait was declared on", "ask-q", &DeclaredAnswer{Revision: 8, Answered: 9}, "answered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, askRoot())
			seedClaimSession(t, pool, "architect-claim", askArchitect.ID)
			engine := testEngine(config.DesignGateRootIssues, nil)
			root := awaitingRoot(3)
			root.Awaiting.Ask = tc.waiting
			seedAt(t, pool, root, phase.AwaitingPerson)
			seedQuestion(t, pool, "ask-q", 4)
			seedQuestion(t, pool, "ask-other", 4)
			bootBefore(t, pool, engine)
			ctx := context.Background()
			if tc.owned != nil {
				ctx = WithDeclaredAnswers(ctx, "LEGION-208", map[string]DeclaredAnswer{"ask-q": *tc.owned})
			}
			fact := intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, State: "answered", Actor: askPerson, Mark: askSeq(8)}
			if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "answered", fact,
				custodyResume{engine.store}, historicalPlanWriter{engine}, admissionStub{}, custodyStopNotice{engine.store}); err != nil {
				t.Fatalf("apply the answer: %v", err)
			}
			factLeft(t, pool)
			got := recordedRoot(t, pool)
			switch tc.want {
			case "ended":
				if got.Awaiting != nil || got.Phase == phase.AwaitingPerson || got.HandoutSeq < 8 {
					t.Fatalf("root = phase %s awaiting %+v handout_seq %d, want its wait ended without an answer and the answer taken in", got.Phase, got.Awaiting, got.HandoutSeq)
				}
			case "kept":
				if got.Awaiting == nil || got.Awaiting.Ask != "ask-other" || got.Awaiting.AnsweredAt != nil || got.Phase != phase.AwaitingPerson {
					t.Fatalf("root = phase %s awaiting %+v, want its wait on ask-other left unanswered", got.Phase, got.Awaiting)
				}
			default:
				if got.Awaiting == nil || got.Awaiting.AnsweredAt == nil || got.Awaiting.AnsweredBy != record.AnsweredByAsk {
					t.Fatalf("root awaiting %+v, want its wait answered by the ask", got.Awaiting)
				}
			}
			ask := mirroredAsk(t, pool, "ask-q")
			recorded := int64(8)
			if tc.want != "answered" {
				recorded = 0
			}
			if ask == nil || ask.PersonActSeq() != recorded {
				t.Fatalf("ask-q mirrored as %+v, want its person act recorded at %d: an act a declared wait owns is no act a later reconcile reads", ask, recorded)
			}
		})
	}
}

func TestAnOffGateStillTellsAnOlderChangesRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAdmittedTree(t, pool, 1)
	v := 2
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-1", ArtifactID: "artifact-1", LatestVersion: 2, ApprovedVersion: &v})
	apply := applyFacts(t, pool, testEngine(config.DesignGateOff, nil))
	apply("changes-v1", intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1", Kind: intake.DispatchArtifactChangesRequested,
		Version: 1, Reason: "name the rollback path", Mark: record.EventMark{Seq: 5}})
	told := 0
	for _, payload := range noticeRows(t, pool) {
		if notice, ok := payload.(record.Notice); ok && notice.Kind == "design-changes-requested" {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("design-changes-requested notices = %d, want the person's words told once under gates.design: off", told)
	}
}

func TestAnUnsequencedChangesReadThenItsLiveEventTellsTheReviewOnce(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	pool, apply := askRig(t)
	root := awaitingRoot(3)
	root.Awaiting.Since.At = t0
	seedAt(t, pool, root, phase.AwaitingPerson)
	seedQuestion(t, pool, "ask-q", 3)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
	at := t0.Add(time.Minute)
	apply("read", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactChangesRequested,
		Version: 2, Reason: "say more", Mark: record.EventMark{At: at}})
	if awaiting := recordedRoot(t, pool).Awaiting; awaiting == nil || awaiting.AnsweredAt != nil {
		t.Fatalf("awaiting after the unsequenced read = %+v, want it unanswered", awaiting)
	}
	apply("live", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactChangesRequested,
		Version: 2, Reason: "say more", Mark: record.EventMark{Seq: 8, At: at}})
	awaiting := recordedRoot(t, pool).Awaiting
	if awaiting == nil || awaiting.AnsweredBy != record.AnsweredByChanges {
		t.Fatalf("awaiting after the live event = %+v, want it answered by the changes request", awaiting)
	}
	for _, payload := range noticeRows(t, pool) {
		if notice, ok := payload.(record.Notice); ok && notice.Kind == "design-changes-requested" {
			t.Fatalf("notice %+v, want the review told by the resume task alone", notice)
		}
	}
}

func TestARewordedChangesDetailDoesNotChangeWhetherTheResumeNamesTheReview(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
	seedQuestion(t, pool, "ask-q", 3)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
	apply("changes", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactChangesRequested,
		Version: 2, Reason: "say more", Mark: record.EventMark{Seq: 8, At: time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)}})
	answered := recordedRoot(t, pool).Awaiting
	if answered == nil || answered.AnsweredBy != record.AnsweredByChanges {
		t.Fatalf("awaiting after the changes request = %+v, want it answered by the request", answered)
	}
	reworded := *answered
	reworded.AnsweredDetail = "the review of the second version, which says \"say more\""
	approvedVersion := 2
	approved := record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2, ApprovedVersion: &approvedVersion,
		ApprovedMark: record.EventMark{Seq: 9, At: time.Date(2026, 11, 13, 9, 5, 0, 0, time.UTC)}}
	closed := record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2}
	olderVersion := 1
	olderApproved := record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2, ApprovedVersion: &olderVersion,
		ApprovedMark: record.EventMark{Seq: 9, At: time.Date(2026, 11, 13, 9, 5, 0, 0, time.UTC)}}
	for _, waiting := range []record.Awaiting{*answered, reworded} {
		if task := resumeTask("LEGION-208", waiting, record.DesignStepSpec, specGates(approved), nil, true); !strings.Contains(task, "asks for no revision now") ||
			strings.Contains(task, "revise the primary document as they ask") {
			t.Errorf("resume task with the detail %q = %q, want the review the approval followed to ask for no revision", waiting.AnsweredDetail, task)
		}
		if task := resumeTask("LEGION-208", waiting, record.DesignStepSpec, specGates(closed), nil, true); !strings.Contains(task, "revise the primary document as they ask") {
			t.Errorf("control: resume task with the detail %q and no approval = %q, want the review named", waiting.AnsweredDetail, task)
		}
		if task := resumeTask("LEGION-208", waiting, record.DesignStepSpec, specGates(olderApproved), nil, true); !strings.Contains(task, "revise the primary document as they ask") ||
			strings.Contains(task, "asks for no revision now") {
			t.Errorf("resume task with the detail %q and an approval of version 1 after it = %q, want the review of version 2 named: "+
				"an approval of an older version answers nothing of it", waiting.AnsweredDetail, task)
		}
	}
}

func TestAnUnplaceableChangesRequestIsNeitherToldNorRecorded(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedAt(t, pool, awaitingRoot(3), phase.AwaitingPerson)
	seedQuestion(t, pool, "ask-q", 4)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
	before := outboxRows(t, pool)
	apply("changes", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactChangesRequested,
		Version: 2, Reason: "say more", Mark: record.EventMark{At: time.Time{}}})
	if got := outboxRows(t, pool); got != before {
		t.Fatalf("outbox rows = %d, want the unplaceable request told to nobody (%d)", got, before)
	}
	if gate := recordedGate(t, pool); gate == nil || gate.ToldChangesVersion != nil {
		t.Fatalf("gate = %+v, want the request not recorded as told", gate)
	}
}

func TestAChangesRequestARootNeverResumedForIsNotRecordedAsTold(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	root := awaitingRoot(3)
	answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy = &answered, record.AnsweredByChanges
	root.Awaiting.AnsweredDetail = "version 2: \"say more\""
	seedAt(t, pool, root, phase.AwaitingPerson)
	version := 2
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2,
		ToldChangesVersion: &version, ToldChangesReason: "say more"})
	apply("parked", intake.DispatchIssue{Key: "LEGION-208", Seq: 20, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"})
	if gate := recordedGate(t, pool); gate == nil || gate.ToldChangesVersion != nil {
		t.Fatalf("gate = %+v, want the told record cleared with the root's leaving", gate)
	}
}

func gateWaitRoot(t *testing.T, pool *pgxpool.Pool, since int64) {
	t.Helper()
	root := askRoot()
	root.Phase = phase.AwaitingPerson
	root.Awaiting = &record.Awaiting{GateVersion: 2, Artifact: "artifact-208", Since: record.EventMark{Seq: since}}
	seedAt(t, pool, root, phase.AwaitingPerson)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutRootAsk(context.Background(), tx, record.RootAsk{Issue: "LEGION-208", Ask: "ask-approval",
			Kind: record.AskApproval, Artifact: "artifact-208", Open: true, WaitingOn: "human", WaitingOnSeq: since, Seq: since})
	})
}

func TestTheGatesRequestLeavingThePersonMovesOrAnswersTheWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		question bool
		fact     intake.Fact
		by       record.Answer
	}{
		{"a session's note, a question still with the person", true,
			intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-approval", WaitingOn: "agent", Actor: askOutsider, Mark: askSeq(9)}, record.AnsweredByTurn},
		{"a session's note, nothing else with the person", false,
			intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-approval", WaitingOn: "agent", Actor: askOutsider, Mark: askSeq(9)}, record.AnsweredByTurn},
		{"a session's close, nothing else with the person", false,
			intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, State: "resolved", Actor: askOutsider, Mark: askSeq(9)},
			record.AnsweredByClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			gateWaitRoot(t, pool, 5)
			if tc.question {
				seedQuestion(t, pool, "ask-q", 6)
			}
			apply("left", tc.fact)
			waiting := recordedRoot(t, pool).Awaiting
			switch {
			case waiting == nil:
				t.Fatal("the root's wait is gone, want it kept")
			case waiting.AnsweredAt == nil || waiting.AnsweredBy != tc.by || waiting.Ask != "ask-approval" || waiting.GateVersion != 0 || waiting.Since.Seq != 5:
				t.Fatalf("wait = %+v, want it answered by %s on the request ask-approval from 5: a question starts no wait, so the wait moves to none",
					waiting, tc.by)
			}
			if !tc.question {
				return
			}
			task := renderedResume(t, pool, "LEGION-208", *waiting)
			for _, want := range []string{"Still with the person: ask ask-q.", "An approval request you hand to the person starts your next wait.",
				"A question you hand back starts no wait by itself: to wait for its answer, call declare_wait with the legion tool"} {
				if !strings.Contains(task, want) {
					t.Errorf("resume task = %q, want it to name %q", task, want)
				}
			}
		})
	}
}

func TestANewerVersionAnswersAGateWaitOnlyWhenItFollowsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fact     intake.DispatchArtifact
		answered bool
	}{
		{"its event after the wait began", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208",
			Kind: intake.DispatchArtifactVersion, Version: 3, Mark: askSeq(9)}, true},
		{"its event before the wait began", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208",
			Kind: intake.DispatchArtifactVersion, Version: 3, Mark: askSeq(4)}, false},
		{"the seed's read, the request with the agent", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208",
			Kind: intake.DispatchArtifactVersion, Version: 3, RequestWaitsOnAgent: true}, true},
		{"the seed's read, the request with the person", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208",
			Kind: intake.DispatchArtifactVersion, Version: 3}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			gateWaitRoot(t, pool, 5)
			apply("version", tc.fact)
			waiting := recordedRoot(t, pool).Awaiting
			if waiting == nil || waiting.GateVersion != 3 {
				t.Fatalf("wait = %+v, want it on version 3", waiting)
			}
			if got := waiting.AnsweredAt != nil && waiting.AnsweredBy == record.AnsweredByVersion; got != tc.answered {
				t.Fatalf("wait = %+v, answered by the version = %t, want %t", waiting, got, tc.answered)
			}
		})
	}
}

func TestALaterChangesRequestARootNeverResumedForIsNotRecordedAsTold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		seq     int64
		cleared bool
	}{{"placed after the wait began", 7, true}, {"placed before it", 2, false}} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			root := awaitingRoot(3)
			answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
			root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy, root.Awaiting.AnsweredDetail = &answered, record.AnsweredByAsk, "ask-q"
			seedAt(t, pool, root, phase.AwaitingPerson)
			version := 2
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2,
				ToldChangesVersion: &version, ToldChangesReason: "say more", ToldChangesMark: record.EventMark{Seq: tc.seq}})
			apply("parked", intake.DispatchIssue{Key: "LEGION-208", Seq: 20, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"})
			gate := recordedGate(t, pool)
			if gate == nil || (gate.ToldChangesVersion == nil) != tc.cleared {
				t.Fatalf("gate = %+v, want the told record cleared = %v", gate, tc.cleared)
			}
		})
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

func TestAGateWaitIsDecidedOnceTheGateIsSwitchedOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		question bool
	}{
		{name: "nothing else with the person"},
		{name: "a question still with the person", question: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := askRoot()
			root.Phase = phase.AwaitingPerson
			root.Awaiting = &record.Awaiting{GateVersion: 3, Artifact: "artifact-208", Since: record.EventMark{Seq: 5}}
			seedAt(t, pool, root, phase.AwaitingPerson)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutRootAsk(context.Background(), tx, record.RootAsk{Issue: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval,
					Artifact: "artifact-208", Open: true, Seq: 5, WaitingOn: "human", WaitingOnSeq: 5, ByTree: true})
			})
			if tc.question {
				seedQuestion(t, pool, "ask-q", 4)
			}
			changed := reconcileGateOff(t, pool)
			if !changed {
				t.Errorf("the pass reported no change, want it to report the wait it decided")
			}
			got := recordedRoot(t, pool)
			if !got.Answered() || got.Awaiting.AnsweredBy != record.AnsweredByApproval {
				t.Fatalf("wait = %#v, want it answered: a question starts no wait, so the gate's wait moves to none", got.Awaiting)
			}
			if tc.question {
				task := resumeTask("LEGION-208", *got.Awaiting, record.DesignStepSpec,
					specGates(record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3}), []record.RootAsk{{Issue: "LEGION-208",
						Ask: "ask-q", Kind: record.AskQuestion, Open: true, Seq: 4, WaitingOn: "human", WaitingOnSeq: 4, ByTree: true}}, false)
				for _, want := range []string{"Still with the person: ask ask-q.", "call declare_wait"} {
					if !strings.Contains(task, want) {
						t.Errorf("resume task = %q, want it to name %q", task, want)
					}
				}
				return
			}
			task := resumeTask("LEGION-208", *got.Awaiting, record.DesignStepSpec,
				specGates(record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3}), nil, false)
			for _, want := range []string{"no approval of your primary document version 3 is asked for", "holds nothing at version 3", "there is nothing to register"} {
				if !strings.Contains(task, want) {
					t.Errorf("resume task = %q, want it to name %q", task, want)
				}
			}
			for _, not := range []string{"is registered", "register_gate", "request approval"} {
				if strings.Contains(task, not) {
					t.Errorf("resume task = %q, want no %q: the gate is closed, and no approval is asked for", task, not)
				}
			}
		})
	}
}

func TestAQuestionWaitEndsAtTheFirstReconcileAndTellsTheArchitectToDeclareOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	root := askRoot()
	root.Phase = phase.AwaitingPerson
	root.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 5}}
	seedAt(t, pool, root, phase.AwaitingPerson)
	seedQuestion(t, pool, "ask-q", 5)
	seedQuestion(t, pool, "ask-q2", 6)
	engine := testEngine(config.DesignGateRootIssues, nil)
	reconcile := func() bool {
		changed := false
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			_, changed, err = engine.ReconcileAwaiting(ctx, tx, "LEGION", []record.Issue{recordedRoot(t, pool)}, nil)
			return err
		}); err != nil {
			t.Fatalf("reconcile the roots waiting on a person: %v", err)
		}
		return changed
	}
	if !reconcile() {
		t.Errorf("the pass reported no change, want it to report the question wait it ended")
	}
	got := recordedRoot(t, pool)
	if !got.Answered() || got.Awaiting.AnsweredBy != record.AnsweredByTurn || got.Awaiting.Ask != "ask-q" {
		t.Fatalf("wait = %#v, want the wait on ask-q ended at the first reconcile, with no person's answer", got.Awaiting)
	}
	var task string
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		task, err = ResumeAwaitedRootTask(ctx, tx, record.NewStore(), "LEGION-208", *got.Awaiting, config.DesignGateRootIssues.Steps())
		return err
	}); err != nil {
		t.Fatalf("write the resume task: %v", err)
	}
	for _, want := range []string{"Your wait on question ask-q of LEGION-208 ended with no answer", "call declare_wait with the legion tool",
		"Still with the person: ask ask-q, ask ask-q2."} {
		if !strings.Contains(task, want) {
			t.Errorf("resume task = %q, want it to name %q", task, want)
		}
	}
	if n := strings.Count(task, "declare_wait"); n != 1 {
		t.Errorf("resume task = %q names declare_wait %d times, want once", task, n)
	}
	if reconcile() {
		t.Errorf("the second pass reported a change, want the ended wait left as it is")
	}
}

func TestAWithdrawnApprovalRequestPassesItsWaitToNoOlderQuestion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	root := askRoot()
	root.Phase = phase.AwaitingPerson
	root.Awaiting = &record.Awaiting{GateVersion: 2, Artifact: gateDoc, Since: record.EventMark{Seq: 7}}
	seedAt(t, pool, root, phase.AwaitingPerson)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: gateDoc, LatestVersion: 2})
	seedQuestion(t, pool, "ask-q", 5)
	request := record.RootAsk{Issue: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: gateDoc, Open: true,
		Seq: 6, WaitingOn: "human", WaitingOnSeq: 7, ByTree: true}
	withdrawn := request
	withdrawn.Open, withdrawn.ClosedBy, withdrawn.ClosedSeq = false, record.ClosedByTree, 8
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutRootAsk(ctx, tx, withdrawn) })
	engine := testEngine(config.DesignGateRootIssues, nil)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.itemLeft(ctx, tx, recordedRoot(t, pool), request, withdrawn, record.AnsweredByClosed, "a session of your tree")
	}); err != nil {
		t.Fatalf("withdraw the approval request: %v", err)
	}
	got := recordedRoot(t, pool)
	if !got.Answered() || got.Awaiting.Ask != "ask-approval" || got.Awaiting.AnsweredBy != record.AnsweredByClosed {
		t.Fatalf("wait = %#v, want the gate's wait ended by the withdrawal, not moved to ask-q, which was handed to the person before it", got.Awaiting)
	}
}

func reconcileGateOff(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	engine := testEngine(config.DesignGateOff, nil)
	changed := false
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		_, changed, err = engine.ReconcileAwaiting(ctx, tx, "LEGION", []record.Issue{recordedRoot(t, pool)}, nil)
		return err
	}); err != nil {
		t.Fatalf("reconcile the wait with the gate off: %v", err)
	}
	return changed
}

func TestAGateWaitTheGateOffAnsweredClaimsNoApprovalOnceTheGateIsOnAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := askRoot()
	root.Phase = phase.AwaitingPerson
	root.Awaiting = &record.Awaiting{GateVersion: 3, Artifact: "artifact-208", Since: record.EventMark{Seq: 5}}
	seedAt(t, pool, root, phase.AwaitingPerson)
	gate := record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3}
	seedGate(t, pool, gate)
	reconcileGateOff(t, pool)
	got := recordedRoot(t, pool)
	if !got.Answered() || got.Awaiting.AnsweredBy != record.AnsweredByApproval {
		t.Fatalf("wait = %#v, want it answered, as approved on the wire", got.Awaiting)
	}
	task := resumeTask("LEGION-208", *got.Awaiting, record.DesignStepSpec, specGates(gate), nil, true)
	for _, want := range []string{"design gate on LEGION-208 was off", "no person approved your primary document version 3 then;",
		"Your primary document is not approved at version 3", "request approval again"} {
		if !strings.Contains(task, want) {
			t.Errorf("resume task = %q, want it to name %q", task, want)
		}
	}
	for _, not := range []string{"was approved", "That approval no longer stands"} {
		if strings.Contains(task, not) {
			t.Errorf("resume task = %q, want no %q: no person approved the spec", task, not)
		}
	}
}

func TestAQuestionWaitUnderGateOffIsLeftAsItIs(t *testing.T) {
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
			changed := reconcileGateOff(t, pool)
			got := recordedRoot(t, pool)
			if !tc.older {
				if changed || got.Awaiting == nil || got.Awaiting.Ask != "ask-q" || got.Awaiting.GateVersion != 0 || got.Answered() || got.Awaiting.Since.Seq != 7 {
					t.Fatalf("wait = %#v, pass changed = %t; want it left on ask-q from 7, unanswered: the mirror holds no question ask-q to end it by",
						got.Awaiting, changed)
				}
				return
			}
			if !changed {
				t.Errorf("the pass reported no change, want it to report the question wait it ended")
			}
			if got.Awaiting == nil || !got.Answered() || got.Awaiting.AnsweredBy != record.AnsweredByTurn || got.Awaiting.Ask != "ask-q" ||
				got.Awaiting.GateVersion != 0 || got.Awaiting.Since.Seq != 7 {
				t.Fatalf("wait = %#v, want the wait on ask-q from 7 ended at the first reconcile with no person's answer, and moved to no older question",
					got.Awaiting)
			}
			var task string
			seedRecord(t, pool, func(tx pgx.Tx) error {
				var err error
				task, err = ResumeAwaitedRootTask(context.Background(), tx, record.NewStore(), "LEGION-208", *got.Awaiting, config.DesignGateOff.Steps())
				return err
			})
			for _, want := range []string{"Your wait on question ask-q of LEGION-208 ended with no answer", "call declare_wait with the legion tool",
				"Still with the person: ask ask-older, ask ask-q."} {
				if !strings.Contains(task, want) {
					t.Errorf("resume task = %q, want it to name %q", task, want)
				}
			}
			if n := strings.Count(task, "declare_wait"); n != 1 {
				t.Errorf("resume task = %q names declare_wait %d times, want once", task, n)
			}
		})
	}
}

func TestAnOpenGateAnswersAGateWaitUnderGateOffBeforeAnyQuestionMovesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := askRoot()
	root.Phase = phase.AwaitingPerson
	root.Awaiting = &record.Awaiting{GateVersion: 3, Artifact: "artifact-208", Since: record.EventMark{Seq: 5}}
	seedAt(t, pool, root, phase.AwaitingPerson)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedQuestion(t, pool, "ask-q", 4)
	if !reconcileGateOff(t, pool) {
		t.Errorf("the pass reported no change, want it to report the wait it answered")
	}
	got := recordedRoot(t, pool)
	if !got.Answered() || got.Awaiting.AnsweredBy != record.AnsweredByApproval || got.Awaiting.GateVersion != 3 ||
		got.Awaiting.AnsweredDocument == nil || got.Awaiting.AnsweredDocument.Version != 3 {
		t.Fatalf("wait = %#v, want it answered by the open gate at version 3", got.Awaiting)
	}
}
