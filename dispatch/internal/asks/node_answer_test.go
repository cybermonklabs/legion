package asks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/asks/rows"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func TestReadRefusesEachValueOfTheNodeThatDoesNotParse(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ kind, value string }{
		{graphstore.TupleAnswerState, "half-answered"},
		{graphstore.TupleAnswerState, ""},
		{graphstore.TupleSelected, "Yes, No"},
		{graphstore.TupleAnsweredAt, "next Tuesday"},
		{graphstore.TupleResolution, "declined"},
	} {
		var node NodeAnswer
		err := node.Read(test.kind, test.value)
		if !IsAnswerKind(test.kind) || !errors.Is(err, ErrNodeAnswerUnreadable) {
			t.Errorf("Read(%s, %q) = %v (an answer kind %t), want the kind an answer kind and ErrNodeAnswerUnreadable", test.kind, test.value, err, IsAnswerKind(test.kind))
		}
	}
	var node NodeAnswer
	if err := node.Read(graphstore.TupleDecidedBy, "alice"); IsAnswerKind(graphstore.TupleDecidedBy) || err != nil || node.AnsweredBy != "" || node.State != "" {
		t.Errorf("Read(decided_by) = %v, leaving %+v (an answer kind %t), want a kind it leaves to its caller", err, node, IsAnswerKind(graphstore.TupleDecidedBy))
	}
}

func TestReadNodeAnswerDecodesTheColumnAndApplyToLaysItOverTheRow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 0, 0, 123456000, time.UTC)
	node, err := readNodeAnswer(nil)
	if err != nil || node.Named {
		t.Fatalf("readNodeAnswer(null) = %+v, %v, want an answer that names no node", node, err)
	}
	row := Ask{State: StateAnswered, Answer: &model.AskAnswer{User: "bob", At: at}}
	node.ApplyTo(&row)
	if row.State != StateAnswered || row.Answer == nil || row.Answer.User != "bob" {
		t.Errorf("a row that names no node reads %+v, want it as it was", row)
	}

	node, err = readNodeAnswer([]byte(`[
		{"kind": "answer_state", "to_kind": "value", "to_id": "answered"},
		{"kind": "answer", "to_kind": "value", "to_id": "Ship it."},
		{"kind": "selected", "to_kind": "value", "to_id": "[\"Yes\"]"},
		{"kind": "answered_at", "to_kind": "value", "to_id": "` + AnsweredAtValue(at) + `"},
		{"kind": "answered_by", "to_kind": "person", "to_id": "alice"}]`))
	if err != nil || !node.Named {
		t.Fatalf("readNodeAnswer(facts) = %+v, %v, want an answer that names its node", node, err)
	}
	row = Ask{State: StateOpen}
	node.ApplyTo(&row)
	if row.State != StateAnswered || row.Answer == nil || row.Answer.User != "alice" || !row.Answer.At.Equal(at) ||
		row.Answer.Text == nil || *row.Answer.Text != "Ship it." || len(row.Answer.Selected) != 1 || row.Answer.Selected[0] != "Yes" {
		t.Errorf("the row reads %+v with the answer %+v, want alice's answer as the node holds it", row, row.Answer)
	}

	if _, err := readNodeAnswer([]byte(`[{"kind": "answer_state", "to_kind": "value", "to_id": "half-answered"}]`)); !errors.Is(err, ErrNodeAnswerUnreadable) {
		t.Errorf("readNodeAnswer(an answer state outside the three) = %v, want ErrNodeAnswerUnreadable", err)
	}
}

func TestANewAsksAnswerPlanNeedsNoStoredRowAndKeepsItsMark(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	actor := model.Actor{Kind: "user", ID: "alice"}
	for _, marked := range []bool{false, true} {
		answer := model.AskAnswer{User: "alice", Text: new("Ship it."), Selected: []string{}, At: at}
		change := Answered(answer)
		change.Who, change.At = actor, at
		settled, err := planSettle("queued-ask", change, heldAnswer{marked: marked})
		if err != nil {
			t.Fatalf("plan a new ask's answer (marked %t): %v", marked, err)
		}
		resolution := model.AskResolution{Kind: "withdrawn", Reason: "Issue closed.", Actor: actor, At: at}
		change = Resolved(resolution)
		change.Who, change.At = actor, at
		resolved, err := planSettleAfter(settled, change)
		if err != nil {
			t.Fatalf("plan withdrawal after the queued answer: %v", err)
		}
		if resolved.Ask.State != StateResolved || resolved.Ask.Answer == nil || resolved.Ask.Answer.Text == nil || *resolved.Ask.Answer.Text != "Ship it." || resolved.Ask.Resolution == nil || resolved.Ask.Resolution.Kind != "withdrawn" {
			t.Fatalf("queued answer then withdrawal = %+v, want the answer kept with withdrawal", resolved.Ask)
		}
		if (len(resolved.Held.Tuples) > 0) != marked {
			t.Fatalf("marked %t produces withdrawal tuples %+v", marked, resolved.Held.Tuples)
		}
		reopened, err := planSettleAfter(resolved, Reopened())
		if err != nil {
			t.Fatalf("plan reopening after queued withdrawal: %v", err)
		}
		if reopened.Ask.State != StateOpen || reopened.Ask.Answer != nil || reopened.Ask.Resolution != nil {
			t.Fatalf("reopened queued ask = %+v, want no answer or resolution", reopened.Ask)
		}
		var clearedAnswer, clearedResolution bool
		for _, tuple := range reopened.Held.Tuples {
			if !tuple.Asserted && tuple.Name() == graphstore.TupleAnswer && tuple.ToID == "Ship it." {
				clearedAnswer = true
			}
			if !tuple.Asserted && tuple.Name() == graphstore.TupleResolution {
				clearedResolution = true
			}
		}
		if marked && (!clearedAnswer || !clearedResolution) {
			t.Fatalf("reopening lost queued answer or resolution retractions: %+v", reopened.Held.Tuples)
		}
	}
}

func TestAnAnswerIsThePersonsOwnOnlyWhereItsRowConfirmsThatNoAgentGaveIt(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	for _, test := range []struct {
		name string
		act  *model.ActorAct
		then string
		want bool
	}{
		{name: "the person's answer", want: true},
		{name: "a session's answer for the person", act: &model.ActorAct{Session: "worker"}},
		{name: "a token's answer for the person", act: &model.ActorAct{TokenID: "t1", TokenName: "laptop"}},
		{name: "the person's answer on an ask with no node", then: `update asks set node_kind = null, node_address = null where id = $1`, want: true},
		{
			name: "a session's answer on an ask with no node", act: &model.ActorAct{Session: "worker"},
			then: `update asks set node_kind = null, node_address = null where id = $1`,
		},
		{
			name: "a node's answer where the row holds one of another time", act: &model.ActorAct{Session: "worker"},
			then: `update asks set answer = (answer - 'act') || '{"at": "2026-11-19T09:00:00Z"}' where id = $1`,
		},
		{
			name: "a node's answer where the row holds none", act: &model.ActorAct{Session: "worker"},
			then: `update asks set state = 'open', answer = null where id = $1`,
		},
		{name: "an answer that only the row still holds", then: `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select from_kind, from_id, kind, to_kind, to_id, at, who, source_event, false from graph_tuples
			where from_kind = 'ask' and from_id = $1::uuid::text and kind in ('answer_state', 'answer', 'selected', 'answered_at', 'answered_by')`},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := seedAsk(t, database, question("Who follows?"))
			words := "The crew."
			settleAsk(t, database, id, NowAnswered(model.AskAnswer{
				User: alice.ID, Selected: []string{}, Text: &words, At: followLockAt, Act: test.act,
			}, alice, nil))
			if test.then != "" {
				if _, err := database.Pool.Exec(ctx, test.then, id); err != nil {
					t.Fatal(err)
				}
			}
			var state string
			var answer, nodeAnswer []byte
			if err := database.Pool.QueryRow(ctx, `select a.row_state, a.row_answer, a.node_answer from `+
				rows.Judged(rows.ID, rows.RowState, rows.RowAnswer, rows.NodeAnswer)+` a where a.id = $1`, id).Scan(&state, &answer, &nodeAnswer); err != nil {
				t.Fatal(err)
			}
			if own, err := PersonsOwn(id, state, answer, nodeAnswer); err != nil || own != test.want {
				t.Errorf("PersonsOwn = %t, %v, want %t; the row holds %s %s and the node %s", own, err, test.want, state, answer, nodeAnswer)
			}
		})
	}
}
