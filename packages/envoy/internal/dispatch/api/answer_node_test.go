package api

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// heldValue is one value an ask's node holds now: the value, and the event its tuple carries.
type heldValue struct {
	value string
	event int64
}

// requireTheAnswerOnTheNode fails unless the node of askID holds the answer state its asks row
// holds, after the write what names: the row names its node; answer_state is the row's state and
// carries the newest event of eventType that names the ask; an answer the row holds is on the node
// as its words (absent for an answer of none), its selection and its time, with answered_by and
// decided_by at its person, each carrying that event where the write was an answer; no answer
// leaves none of them; and the resolution likewise.
func requireTheAnswerOnTheNode(t *testing.T, database *store.Store, what, askID, eventType string) {
	t.Helper()
	ctx := context.Background()
	var state string
	var answerJSON, resolutionJSON []byte
	var marked bool
	if err := database.Pool.QueryRow(ctx, `
		select state, answer, resolution, node_kind is not null from asks where id = $1::uuid
	`, askID).Scan(&state, &answerJSON, &resolutionJSON, &marked); err != nil {
		t.Fatalf("%s: read the row of ask %s: %v", what, askID, err)
	}
	if !marked {
		t.Fatalf("%s: the row of ask %s names no node", what, askID)
	}
	var event int64
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(max(id), 0) from events where type = $1 and payload->>'id' = $2
	`, eventType, askID).Scan(&event); err != nil || event == 0 {
		t.Fatalf("%s: read the %s of ask %s: event %d, %v", what, eventType, askID, event, err)
	}
	values := map[string]heldValue{}
	rows, err := database.Pool.Query(ctx, `
		select kind, to_id, source_event from (
			select distinct on (kind) kind, to_id, source_event, asserted from graph_tuples
			where from_kind = $1 and from_id = $2 and to_kind = $3
			order by kind, seq desc) newest
		where asserted
	`, graphstore.KindAsk, askID, graphstore.KindValue)
	if err != nil {
		t.Fatalf("%s: read the values of ask %s: %v", what, askID, err)
	}
	for rows.Next() {
		var kind string
		var held heldValue
		if err := rows.Scan(&kind, &held.value, &held.event); err != nil {
			t.Fatalf("%s: read a value of ask %s: %v", what, askID, err)
		}
		values[kind] = held
	}
	rows.Close()
	relations, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindAsk, askID,
		[]string{graphstore.TupleAnsweredBy, graphstore.TupleDecidedBy})
	if err != nil {
		t.Fatalf("%s: read the relations of ask %s: %v", what, askID, err)
	}
	related := map[string][]string{}
	for _, relation := range relations {
		related[relation.Kind] = append(related[relation.Kind], relation.ToKind+"/"+relation.ToID)
	}
	t.Logf("%s: ask %s row state=%s answer=%s resolution=%s; node %v %v; %s %d",
		what, askID, state, answerJSON, resolutionJSON, values, related, eventType, event)

	if got := values[graphstore.TupleAnswerState]; got.value != state || got.event != event {
		t.Errorf("%s: the node's answer_state is %q under event %d, want the row's %q under the %s %d", what, got.value, got.event, state, eventType, event)
	}
	requireValue := func(kind, want string, cause bool) {
		t.Helper()
		got, held := values[kind]
		if !held || got.value != want {
			t.Errorf("%s: the node's %s is %q (held %t), want the row's %q", what, kind, got.value, held, want)
		}
		if cause && got.event != event {
			t.Errorf("%s: the node's %s carries event %d, want the %s %d that wrote it", what, kind, got.event, eventType, event)
		}
	}
	requireNone := func(kind string) {
		t.Helper()
		if got, held := values[kind]; held {
			t.Errorf("%s: the node holds %s %q, which the row holds none of", what, kind, got.value)
		}
	}
	answeredNow := eventType == "ask.answered"
	if len(answerJSON) > 0 && string(answerJSON) != "null" {
		var answer model.AskAnswer
		if err := json.Unmarshal(answerJSON, &answer); err != nil {
			t.Fatalf("%s: decode the answer of ask %s: %v", what, askID, err)
		}
		if answer.Text != nil {
			requireValue(graphstore.TupleAnswer, *answer.Text, answeredNow)
		} else {
			requireNone(graphstore.TupleAnswer)
		}
		requireValue(graphstore.TupleSelected, asks.SelectedValue(answer.Selected), answeredNow)
		requireValue(graphstore.TupleAnsweredAt, asks.AnsweredAtValue(answer.At), answeredNow)
		person := []string{graphstore.KindPerson + "/" + model.CanonicalLogin(answer.User)}
		for _, kind := range []string{graphstore.TupleAnsweredBy, graphstore.TupleDecidedBy} {
			if !slices.Equal(related[kind], person) {
				t.Errorf("%s: the node's %s is %v, want the answer's person %v", what, kind, related[kind], person)
			}
		}
	} else {
		for _, kind := range []string{graphstore.TupleAnswer, graphstore.TupleSelected, graphstore.TupleAnsweredAt} {
			requireNone(kind)
		}
		for _, kind := range []string{graphstore.TupleAnsweredBy, graphstore.TupleDecidedBy} {
			if len(related[kind]) > 0 {
				t.Errorf("%s: the node's %s is %v, and the row holds no answer", what, kind, related[kind])
			}
		}
	}
	if len(resolutionJSON) > 0 && string(resolutionJSON) != "null" {
		var resolution model.AskResolution
		if err := json.Unmarshal(resolutionJSON, &resolution); err != nil {
			t.Fatalf("%s: decode the resolution of ask %s: %v", what, askID, err)
		}
		want, err := asks.ResolutionValue(resolution)
		if err != nil {
			t.Fatal(err)
		}
		requireValue(graphstore.TupleResolution, want, eventType == "ask.resolved")
	} else {
		requireNone(graphstore.TupleResolution)
	}
}
