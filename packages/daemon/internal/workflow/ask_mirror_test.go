package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var (
	askPerson    = dispatch.Actor{Kind: "user", ID: "alice"}
	askArchitect = dispatch.Actor{Kind: "session", ID: "session-architect"}
	askOutsider  = dispatch.Actor{Kind: "session", ID: "session-elsewhere"}
)

func askSeq(seq int64) record.EventMark { return record.EventMark{Seq: seq} }

func askRoot() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
}

func askRig(t *testing.T) (*pgxpool.Pool, func(id string, fact intake.Fact)) {
	t.Helper()
	pool := migratedPool(t)
	seedIssue(t, pool, askRoot())
	seedClaimSession(t, pool, "architect-claim", askArchitect.ID)
	apply := applyFacts(t, pool, testEngine(nil))
	return pool, func(id string, fact intake.Fact) {
		t.Helper()
		if result := apply(id, fact); result.Refusal != nil {
			t.Fatalf("%s refused: %#v", id, result.Refusal)
		}
	}
}

func mirroredAsk(t *testing.T, pool *pgxpool.Pool, ask string) *record.RootAsk {
	t.Helper()
	var row *record.RootAsk
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		row, err = record.NewStore().RootAsk(context.Background(), tx, "LEGION-208", ask)
		return err
	})
	return row
}

func outboxRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox`).Scan(&rows); err != nil {
		t.Fatalf("count outbox rows: %v", err)
	}
	return rows
}

func recordedRoot(t *testing.T, pool *pgxpool.Pool) record.Issue {
	t.Helper()
	var issue *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(context.Background(), tx, "LEGION-208")
		return err
	})
	return *issue
}

func TestAsksOfARootAreMirroredWhateverTheirOrder(t *testing.T) {
	t.Parallel()
	events := []intake.Fact{
		intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(5)},
		intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", WaitingOn: "agent", Actor: askPerson, Mark: askSeq(6)},
		intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", WaitingOn: "human", Actor: askArchitect, Mark: askSeq(7)},
		intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q", State: "resolved", Actor: askArchitect, Mark: askSeq(8)},
	}
	want := record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: false, Seq: 8, WaitingOn: "human", WaitingOnSeq: 7,
		ClosedBy: record.ClosedByTree, ClosedSeq: 8, ByTree: true, PersonSeq: 6}
	for _, tc := range []struct {
		order    []int
		declared int64
	}{{[]int{0, 1, 2, 3}, 7}, {[]int{3, 2, 1, 0}, 0}, {[]int{1, 3, 0, 2}, 7}} {
		order := tc.order
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			pool, apply := askRig(t)
			before := recordedRoot(t, pool)
			for _, i := range order {
				apply(fmt.Sprintf("event-%d", i), events[i])
			}
			got := mirroredAsk(t, pool, "ask-q")
			if got == nil {
				t.Fatal("the ask has no mirror row")
			}
			if *got != want {
				t.Fatalf("mirror row = %#v, want %#v", *got, want)
			}
			after := recordedRoot(t, pool)
			if after.DeclaredSeq != tc.declared {
				t.Fatalf("declared_seq = %d, want %d", after.DeclaredSeq, tc.declared)
			}
			after.DeclaredSeq = before.DeclaredSeq
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("the root's record moved on ask events beyond its hand-back: %#v, want %#v", after, before)
			}
			if rows := outboxRows(t, pool); rows != 0 {
				t.Fatalf("ask events queued %d outbox rows, want none", rows)
			}
		})
	}
}

func TestAClosedAskKeepsItsTurnAndARestoredAskReopensOnIt(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	apply("opened", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(5)})
	apply("note", intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", WaitingOn: "agent", Actor: askArchitect, Mark: askSeq(6)})
	apply("retracted", intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q", State: "resolved", Actor: dispatch.SettlementActor, Mark: askSeq(7)})
	if got := mirroredAsk(t, pool, "ask-q"); got.Open || got.WaitingOn != "agent" || got.ClosedBy != record.ClosedBySettlement {
		t.Fatalf("retracted ask = %#v, want it closed by settlement on the agent's turn it last had", got)
	}
	apply("restored", intake.DispatchAskRestored{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: true, Mark: askSeq(8)})
	want := record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: true, Seq: 8, WaitingOn: "agent", WaitingOnSeq: 6,
		ClosedBy: record.ClosedBySettlement, ClosedSeq: 7, ByTree: true}
	if got := mirroredAsk(t, pool, "ask-q"); *got != want {
		t.Fatalf("restored ask = %#v, want %#v", *got, want)
	}

	apply("closed-only", intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-r", State: "resolved", Actor: dispatch.SettlementActor, Mark: askSeq(9)})
	apply("restored-r", intake.DispatchAskRestored{Key: "LEGION-208", Ask: "ask-r", Open: true, Mark: askSeq(10)})
	if got := mirroredAsk(t, pool, "ask-r"); !got.WithHuman() || got.PersonActSeq() != 0 {
		t.Fatalf("restored ask with no turn = %#v, want it open on the person's turn with no person's act", got)
	}
	apply("re-answered", intake.DispatchAskRestored{Key: "LEGION-208", Ask: "ask-q", Mark: askSeq(11)})
	if got := mirroredAsk(t, pool, "ask-q"); got.Open || got.WaitingOn != "agent" || got.ClosedBy != record.ClosedByOther || got.PersonActSeq() != 0 {
		t.Fatalf("ask closed again by a restore = %#v, want it closed on its turn with no person's act", got)
	}
}

const gateDoc = "artifact-208"

func TestAPersonsActIsRecordedWhereverItWouldAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		act   intake.Fact
		acted bool
	}{
		{name: "an answer of a question", act: intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-x", Kind: record.AskQuestion, State: "answered", Actor: askPerson, Mark: askSeq(20)}, acted: true},
		{name: "a resolution of a question", act: intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-x", Kind: record.AskQuestion, State: "resolved", Actor: askPerson, Mark: askSeq(20)}, acted: true},
		{name: "an answer of another document's request", act: intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-x", Kind: record.AskApproval, Artifact: "artifact-plan", State: "answered", Actor: askPerson, Mark: askSeq(20)}, acted: true},
		{name: "a comment on a closed ask", act: intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-x", Actor: askPerson, Mark: askSeq(20)}, acted: true},
		{name: "a reply handing the ask to the agent", act: intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-x", WaitingOn: "agent", Actor: askPerson, Mark: askSeq(20)}, acted: true},
		{name: "a person's reply on their own turn", act: intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-x", WaitingOn: "human", Actor: askPerson, Mark: askSeq(20)}},
		{name: "a session's answer", act: intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-x", Kind: record.AskQuestion, State: "answered", Actor: askOutsider, Mark: askSeq(20)}},
		{name: "settlement's retraction", act: intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-x", Kind: record.AskQuestion, State: "resolved", Actor: dispatch.SettlementActor, Mark: askSeq(20)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, apply := askRig(t)
			seedAt(t, pool, awaitingRoot(15), phase.AwaitingPerson)
			apply("act", tc.act)
			got := mirroredAsk(t, pool, "ask-x")
			if got == nil {
				t.Fatal("the act left no mirror row")
			}
			if acted := got.PersonActSeq() == 20; acted != tc.acted {
				t.Fatalf("%s left the newest person's act at %d, want a person's act recorded: %t", tc.name, got.PersonActSeq(), tc.acted)
			}
			if answered := recordedRoot(t, pool).Awaiting.AnsweredAt != nil; answered != tc.acted {
				t.Fatalf("%s answered the root's wait: %t, want %t", tc.name, answered, tc.acted)
			}
		})
	}
}

func TestAnAskOfUnknownKindIsMirroredWithNoKind(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	apply("opened", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-old", Kind: "action", Mark: askSeq(5)})
	apply("answered", intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-old", Kind: "action", State: "answered", Actor: askPerson, Mark: askSeq(6)})
	want := record.RootAsk{Issue: "LEGION-208", Ask: "ask-old", Seq: 6, WaitingOn: "human", WaitingOnSeq: 5, ClosedBy: record.ClosedByPerson,
		ClosedSeq: 6, PersonAnswerSeq: 6}
	if got := mirroredAsk(t, pool, "ask-old"); got == nil || *got != want {
		t.Fatalf("ask of an unknown kind = %#v, want %#v", got, want)
	}
}

func TestOnlyARootsAsksAreMirrored(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	parent := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "V"})
	apply("child-ask", intake.DispatchAskOpened{Key: "LEGION-209", Ask: "ask-child", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(5)})
	apply("unrecorded-ask", intake.DispatchAskOpened{Key: "LEGION-300", Ask: "ask-elsewhere", Kind: record.AskQuestion, Mark: askSeq(5)})
	apply("child-move", intake.DispatchApprovalMoved{Key: "LEGION-209", Ask: "ask-child-approval", Artifact: "artifact-209", Mark: askSeq(6)})
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from root_asks`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("mirror rows = %d, %v; want none", rows, err)
	}
}

func TestAVersionMovesTheRequestThroughItsOwnEdit(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	apply("open", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: gateDoc, AuthorSession: askArchitect.ID, Mark: askSeq(10)})
	apply("old-move", intake.DispatchApprovalMoved{Key: "LEGION-208", Ask: "ask-approval", Artifact: gateDoc, Mark: askSeq(9)})
	apply("version", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: gateDoc, Kind: intake.DispatchArtifactVersion, Version: 3})
	if got := mirroredAsk(t, pool, "ask-approval"); !got.WithHuman() || got.WaitingOnSeq != 10 {
		t.Fatalf("request row after an older move and the document's version event = %#v, want it with the person since 10", got)
	}
	apply("move", intake.DispatchApprovalMoved{Key: "LEGION-208", Ask: "ask-approval", Artifact: gateDoc, Mark: askSeq(12)})
	if got := mirroredAsk(t, pool, "ask-approval"); !got.Open || got.Seq != 10 || got.WaitingOn != "agent" || got.WaitingOnSeq != 12 {
		t.Fatalf("request row after its move = %#v, want it open since 10 and on the agent's turn since 12", got)
	}
}

func TestAMoveReachingARequestWithNoRowRecordsOnlyItsTurn(t *testing.T) {
	t.Parallel()
	move := intake.DispatchApprovalMoved{Key: "LEGION-208", Ask: "ask-approval", Artifact: gateDoc, Mark: askSeq(12)}
	opened := intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: gateDoc, AuthorSession: askArchitect.ID, Mark: askSeq(10)}
	want := record.RootAsk{Issue: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: gateDoc, Open: true, Seq: 10, WaitingOn: "agent",
		WaitingOnSeq: 12, ByTree: true}
	for name, facts := range map[string][]intake.Fact{"move-first": {move, opened}, "opened-first": {opened, move}} {
		pool, apply := askRig(t)
		apply(fmt.Sprintf("%s-0", name), facts[0])
		if name == "move-first" {
			if got := mirroredAsk(t, pool, "ask-approval"); got == nil || got.Open || got.Seq != 0 || got.WaitingOn != "agent" || got.WithHuman() {
				t.Fatalf("request row after the move alone = %#v, want only the agent's turn at 12", got)
			}
		}
		apply(fmt.Sprintf("%s-1", name), facts[1])
		if got := mirroredAsk(t, pool, "ask-approval"); got == nil || *got != want {
			t.Fatalf("%s: request row = %#v, want %#v", name, got, want)
		}
	}
}

func TestARestoredAskIsMirroredButDeclaresNothing(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutRootAsk(context.Background(), tx, record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion,
			Seq: 6, WaitingOn: "human", WaitingOnSeq: 5, ClosedBy: record.ClosedBySettlement, ClosedSeq: 6, ByTree: true})
	})
	before := recordedRoot(t, pool)
	apply("restored", intake.DispatchAskRestored{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: true, Mark: askSeq(15)})
	if got := mirroredAsk(t, pool, "ask-q"); !got.WithHuman() || got.Seq != 15 || got.ClosedBy != record.ClosedBySettlement || got.ClosedSeq != 6 ||
		got.PersonActSeq() != 0 {
		t.Fatalf("restored ask = %#v, want it open with the person at 15, its close at 6 kept, and no person's act", got)
	}
	if after := recordedRoot(t, pool); !reflect.DeepEqual(after, before) || outboxRows(t, pool) != 0 {
		t.Fatalf("the restore moved the root (%#v, want %#v) or queued work", after, before)
	}
}

func TestAReplyDeliveredBeforeItsAsksCloseLeavesTheCloseToIt(t *testing.T) {
	t.Parallel()
	events := []intake.Fact{
		intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(10)},
		intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, State: "answered", Actor: askPerson, Mark: askSeq(11)},
		intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", Actor: askArchitect, Mark: askSeq(12)},
	}
	rows := map[string]record.RootAsk{}
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {2, 1, 0}} {
		pool, apply := askRig(t)
		for _, i := range order {
			apply(fmt.Sprintf("event-%d", i), events[i])
		}
		row := mirroredAsk(t, pool, "ask-q")
		if row.Open || row.ClosedBy != record.ClosedByPerson || row.ClosedSeq != 11 {
			t.Fatalf("order %v: row = %#v, want it closed by the person at 11", order, *row)
		}
		rows[fmt.Sprint(order)] = *row
	}
	if rows["[0 1 2]"] != rows["[0 2 1]"] || rows["[0 1 2]"] != rows["[2 1 0]"] {
		t.Fatalf("the same three events leave different rows: %#v", rows)
	}
}

func TestARestoredAskReopensOnItsNewestTurnWhateverTheOrder(t *testing.T) {
	t.Parallel()
	events := []intake.Fact{
		intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(5)},
		intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", WaitingOn: "agent", Actor: askPerson, Mark: askSeq(6)},
		intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q", State: "resolved", Actor: dispatch.SettlementActor, Mark: askSeq(7)},
		intake.DispatchAskRestored{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: true, Mark: askSeq(8)},
	}
	for _, order := range [][]int{{0, 1, 2, 3}, {0, 2, 1, 3}, {2, 3, 0, 1}, {3, 2, 1, 0}} {
		pool, apply := askRig(t)
		for _, i := range order {
			apply(fmt.Sprintf("event-%d", i), events[i])
		}
		if row := mirroredAsk(t, pool, "ask-q"); !row.Open || row.WaitingOn != "agent" || row.WithHuman() {
			t.Fatalf("order %v: restored row = %#v, want it open on the agent's turn", order, *row)
		}
	}
}

func TestARestoredAskAfterAReplyOnItsCloseReopensWithThePerson(t *testing.T) {
	t.Parallel()
	events := []intake.Fact{
		intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, AuthorSession: askArchitect.ID, Mark: askSeq(5)},
		intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", WaitingOn: "agent", Actor: askPerson, Mark: askSeq(6)},
		intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q", State: "resolved", Actor: dispatch.SettlementActor, Mark: askSeq(7)},
		intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", Actor: askArchitect, Mark: askSeq(8)},
		intake.DispatchAskRestored{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: true, Mark: askSeq(9)},
	}
	for _, order := range [][]int{{0, 1, 2, 3, 4}, {0, 1, 2, 4, 3}, {4, 3, 2, 1, 0}, {3, 0, 4, 1, 2}} {
		pool, apply := askRig(t)
		for _, i := range order {
			apply(fmt.Sprintf("event-%d", i), events[i])
		}
		if row := mirroredAsk(t, pool, "ask-q"); !row.WithHuman() || row.WaitingOnSeq != 8 || row.Seq != 9 {
			t.Errorf("order %v: restored row = %#v, want it open since 9 with the person since 8", order, *row)
		}
	}
}

func parkedAskRoot() record.Issue {
	until := time.Date(2026, 9, 26, 0, 0, 0, 0, time.UTC)
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "U",
		HandedOver: true, LastDispatchSeq: 1, LingerUntil: &until}
}

func keptDecision(t *testing.T, pool *pgxpool.Pool, ref string) *record.ParkedDecision {
	t.Helper()
	var kept *record.ParkedDecision
	seedRecord(t, pool, func(tx pgx.Tx) error {
		decisions, err := record.NewStore().ParkedDecisions(context.Background(), tx, "LEGION-208")
		for _, decision := range decisions {
			if decision.Ref == ref {
				kept = &decision
			}
		}
		return err
	})
	return kept
}

func parkedDecisionRefs(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	return outboxStrings(t, pool, "select (payload->>'decision') || ' ' || (payload->>'ref') from outbox where kind = 'controller_notice' and payload->>'kind' = $1 order by id",
		string(record.ParkedDecisionNotice))
}

func TestALateAskCloseLeavesTheNewerParkedDecision(t *testing.T) {
	t.Parallel()
	at := func(seq int64) record.EventMark {
		return record.EventMark{Seq: seq, At: time.Date(2026, 9, 22, 12, 0, int(seq), 0, time.UTC)}
	}
	const ref = "dispatch://LEGION-208/ask/ask-q"
	for _, tc := range []struct {
		name    string
		late    intake.Fact
		relayed []string
	}{
		{name: "an earlier close of the question",
			late:    intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, State: "answered", Actor: askPerson, Mark: at(5)},
			relayed: []string{"ask-resolved " + ref}},
		{name: "an earlier reply naming no comment",
			late:    intake.DispatchAskReply{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, WaitingOn: "agent", Actor: askPerson, Mark: at(4)},
			relayed: []string{"ask-resolved " + ref, "ask-reply " + ref}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, parkedAskRoot(), phase.Done)
			apply := applyFacts(t, pool, testEngine(nil))
			apply("opened", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Mark: at(3)})
			apply("restored", intake.DispatchAskRestored{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: true, Mark: at(6)})
			apply("resolved", intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, State: "resolved", Actor: askPerson, Mark: at(7)})
			if _, err := pool.Exec(context.Background(), `update parked_decisions set claimed_by = (select max(id) from outbox) where issue = 'LEGION-208'`); err != nil {
				t.Fatalf("claim the kept resolution: %v", err)
			}
			newer := keptDecision(t, pool, ref)
			if newer == nil || newer.Decision != record.DecisionAskResolved || newer.ClaimedBy == 0 {
				t.Fatalf("the kept decision before the late fact = %+v, want the claimed resolution", newer)
			}

			apply("late", tc.late)

			if got := keptDecision(t, pool, ref); got == nil || got.Decision != newer.Decision || !got.At.Equal(newer.At) || got.ClaimedBy != newer.ClaimedBy {
				t.Fatalf("the kept decision after the late %T = %+v, want the newer %+v as it stood, claimed", tc.late, got, *newer)
			}
			if got := parkedDecisionRefs(t, pool); !slices.Equal(got, tc.relayed) {
				t.Fatalf("the parked-decision notices = %q, want %q", got, tc.relayed)
			}
		})
	}
}
