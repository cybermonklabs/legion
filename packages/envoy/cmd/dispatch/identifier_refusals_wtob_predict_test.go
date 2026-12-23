package main

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// identifierWToBPrediction is the write_recipients value one B write answer must carry, predicted
// from the case's own inputs and its route's class, never from B's answer or B's rows.
type identifierWToBPrediction struct {
	// Known is false only where the case's inputs make B's interest reads fail (InterestReadsFailed)
	// or the route's class answers an unknown audience (an interrupt, a deploy's create, a started
	// rewrite).
	Known bool
	// Items are the value's items in B's order (per event: routed sessions, the event's attempts, then
	// person inboxes; api/write_recipients.go:247-273). An attempt's ItemID is the id of the comment or
	// message the case's own answer or seed names.
	Items []expectedRecipientItem
	// Events are the events the write appends, in id order, each by its kind. Their ids are the one
	// value the case cannot know before the write.
	Events []identifierWToBPredictedEvent
}

// identifierWToBPredictedEvent is one event a write appends: its events.type, and the payload
// members its row holds (Match), the case's own values such as the answer's id, where the write
// appends more than one event of Kind; nil where Kind alone names one row.
type identifierWToBPredictedEvent struct {
	Kind  string
	Match map[string]string
}

// errWtobUnpredicted is a write answer whose case predicts no recipients for it.
var errWtobUnpredicted = errors.New("no predicted recipients")

func wtobPredictNoEvent() identifierWToBPrediction { return identifierWToBPrediction{Known: true} }

func wtobPredictEvents(events ...identifierWToBPredictedEvent) identifierWToBPrediction {
	return identifierWToBPrediction{Known: true, Events: slices.Clone(events)}
}

// wtobPredictedEventOf is an event of kind whose payload holds match, given as key, value pairs.
func wtobPredictedEventOf(kind string, match ...string) identifierWToBPredictedEvent {
	if len(match)%2 != 0 {
		panic("wtobPredictedEventOf: match is key, value pairs")
	}
	ev := identifierWToBPredictedEvent{Kind: kind}
	for i := 0; i < len(match); i += 2 {
		if ev.Match == nil {
			ev.Match = map[string]string{}
		}
		ev.Match[match[i]] = match[i+1]
	}
	return ev
}

func (p identifierWToBPrediction) with(items ...expectedRecipientItem) identifierWToBPrediction {
	p.Items = append(slices.Clone(p.Items), items...)
	p.Events = slices.Clone(p.Events)
	return p
}

func (p identifierWToBPrediction) Unknown() identifierWToBPrediction {
	p = p.with()
	p.Known = false
	return p
}

func (p identifierWToBPrediction) Routed(sessions ...string) identifierWToBPrediction {
	for _, session := range sessions {
		p = p.with(expectedRecipientItem{Kind: "session", ID: session, State: "routed"})
	}
	return p
}

func (p identifierWToBPrediction) Subscribed(sessions ...string) identifierWToBPrediction {
	for _, session := range sessions {
		p = p.with(expectedRecipientItem{Kind: "session", ID: session, State: "subscribed"})
	}
	return p
}

func (p identifierWToBPrediction) Attempted(session string, attempts ...expectedRecipientAttempt) identifierWToBPrediction {
	return p.with(expectedRecipientItem{Kind: "session", ID: session, State: "attempted", Attempts: slices.Clone(attempts)})
}

func (p identifierWToBPrediction) RoleAttempt(role, holder string, attempts ...expectedRecipientAttempt) identifierWToBPrediction {
	return p.with(expectedRecipientItem{Kind: "role", ID: role, State: "attempted", SessionID: &holder, Attempts: slices.Clone(attempts)})
}

func (p identifierWToBPrediction) RolePending(role, holder string) identifierWToBPrediction {
	return p.with(expectedRecipientItem{Kind: "role", ID: role, State: "pending", SessionID: &holder})
}

func (p identifierWToBPrediction) RoleKept(role string) identifierWToBPrediction {
	return p.with(expectedRecipientItem{Kind: "role", ID: role, State: "will_keep"})
}

func (p identifierWToBPrediction) Person(logins ...string) identifierWToBPrediction {
	for _, login := range logins {
		p = p.with(expectedRecipientItem{Kind: "person", ID: login, State: "inbox"})
	}
	return p
}

// wtobPredictedWant is the want a positive-contract builder judges B's write answer by: the case's
// fixture recipients where it gives them, otherwise its prediction for c.Answer with its events
// bound to B's window rows (wtobPredictedEventIDs). Rows of kinds the prediction does not name are
// not read, so an event B's answer names beyond the prediction fails the comparison. A case that
// predicts nothing for c.Answer is errWtobUnpredicted.
func wtobPredictedWant(c *identifierWToBCase) (expectedWriteRecipients, error) {
	if want, ok := wtobFixtureRecipients(c); ok {
		return want, nil
	}
	p, ok := c.Fixture.Predicted[c.Answer]
	if !ok {
		return expectedWriteRecipients{}, errWtobUnpredicted
	}
	want := expectedWriteRecipients{Known: p.Known, Items: slices.Clone(p.Items), EventIDs: []int64{}}
	if want.Items == nil {
		want.Items = []expectedRecipientItem{}
	}
	ids, err := wtobPredictedEventIDs(c, p.Events)
	if err != nil {
		return want, err
	}
	want.EventIDs = ids
	return want, nil
}

// wtobPredictedEventIDs binds events, a prediction's events, each to the id of an events row of its
// kind (and Match) B's own request effects show its window appended, in id order. A predicted kind
// that matches another number of rows than the prediction names is an error naming the kind.
func wtobPredictedEventIDs(c *identifierWToBCase, events []identifierWToBPredictedEvent) ([]int64, error) {
	ids := []int64{}
	if len(events) == 0 {
		return ids, nil
	}
	d := c.B.RequestEffects
	if !identifierRequestEffectsObserved(d) {
		return ids, errors.New("B's request effects were not observed")
	}
	appended, err := wtobAppendedEvents(d)
	if err != nil {
		return ids, err
	}
	predicted := map[string]int{}
	byKey := map[string]identifierWToBPredictedEvent{}
	for _, ev := range events {
		key := ev.String()
		predicted[key]++
		byKey[key] = ev
	}
	for _, key := range slices.Sorted(maps.Keys(predicted)) {
		var matched []int64
		for _, row := range appended {
			if byKey[key].matches(row) {
				matched = append(matched, row.id)
			}
		}
		if len(matched) != predicted[key] {
			return ids, fmt.Errorf("B's window appended %d events of %s, where the case predicts %d", len(matched), key, predicted[key])
		}
		ids = append(ids, matched...)
	}
	slices.Sort(ids)
	return ids, nil
}

func (ev identifierWToBPredictedEvent) matches(row wtobEvent) bool {
	if row.kind != ev.Kind {
		return false
	}
	for key, value := range ev.Match {
		if v, ok := row.payload[key]; !ok || fmt.Sprint(v) != value {
			return false
		}
	}
	return true
}

func (ev identifierWToBPredictedEvent) String() string {
	var match []string
	for _, key := range slices.Sorted(maps.Keys(ev.Match)) {
		match = append(match, key+"="+ev.Match[key])
	}
	if len(match) == 0 {
		return ev.Kind
	}
	return ev.Kind + "{" + strings.Join(match, ",") + "}"
}

// TestIdentifierWToBPredictedWant holds the predictor's binding: each predicted event takes the id of
// the one row of its kind B's window appended, rows of other kinds are not read, and a case with no
// prediction has no want. WB-1 then holds B's answer to the prediction: another item, another event
// id, or an extra event of a kind the prediction does not name fails.
func TestIdentifierWToBPredictedWant(t *testing.T) {
	t.Parallel()
	write := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues", "/api/v1/issues")
	w := wtobTestAnswer(0, 201, `{"key":"K-1"}`+"\n", nil)
	w.RequestEffects = wtobTestDelta(0, nil, nil)
	answer := func(recipients string, events ...r4TableRow) identifierObservedAnswer {
		b := wtobTestAnswer(1, 201, `{"key":"K-1","write_recipients":`+recipients+`}`+"\n", nil)
		b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": events}, nil)
		return b
	}
	predicted := func(p identifierWToBPrediction) identifierWToBFixture {
		return identifierWToBFixture{Predicted: map[string]identifierWToBPrediction{"": p}}
	}
	created := wtobTestEvent(7, "issue.created", nil)
	delivery := wtobTestEvent(8, "comment.delivery", map[string]any{"comment_id": "c-1"})
	comment := func(id int64, comment string) r4TableRow {
		return wtobTestEvent(id, "comment.created", map[string]any{"id": comment})
	}
	issueOnly := wtobPredictEvents(wtobPredictedEventOf("issue.created"))

	t.Run("binding", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			c       identifierWToBCase
			want    []int64
			wantErr string
		}{
			{"one-event", wtobTestCase(write, w, answer("{}", created), predicted(issueOnly)), []int64{7}, ""},
			{"a-row-of-an-unpredicted-kind-is-not-read", wtobTestCase(write, w, answer("{}", created, delivery), predicted(issueOnly)), []int64{7}, ""},
			{"the-case's-own-row-by-its-payload", wtobTestCase(write, w, answer("{}", comment(7, "c-1"), comment(8, "c-2")),
				predicted(wtobPredictEvents(wtobPredictedEventOf("comment.created", "id", "c-2")))), []int64{8}, ""},
			{"no-event", wtobTestCase(write, w, answer("{}"), predicted(wtobPredictNoEvent())), []int64{}, ""},
			{"a-predicted-kind-with-no-row", wtobTestCase(write, w, answer("{}", created), predicted(wtobPredictEvents(wtobPredictedEventOf("comment.created")))), nil,
				"appended 0 events of comment.created, where the case predicts 1"},
			{"two-rows-of-a-kind-predicted-once", wtobTestCase(write, w, answer("{}", comment(7, "c-1"), comment(8, "c-2")),
				predicted(wtobPredictEvents(wtobPredictedEventOf("comment.created")))), nil, "appended 2 events of comment.created, where the case predicts 1"},
			{"no-prediction", wtobTestCase(write, w, answer("{}", created), identifierWToBFixture{}), nil, errWtobUnpredicted.Error()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := tc.c
				got, err := wtobPredictedWant(&c)
				switch {
				case tc.wantErr != "":
					if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
						t.Fatalf("want an error naming %q, got %v", tc.wantErr, err)
					}
				case err != nil:
					t.Fatalf("predicted want: %v", err)
				case !slices.Equal(got.EventIDs, tc.want):
					t.Fatalf("event ids %v, want %v", got.EventIDs, tc.want)
				}
			})
		}
		t.Run("fixture-recipients-are-taken-as-given", func(t *testing.T) {
			fixed := expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{42}}
			c := wtobTestCase(write, w, answer("{}", created), identifierWToBFixture{Recipients: &fixed, Predicted: map[string]identifierWToBPrediction{"": issueOnly}})
			if got, err := wtobPredictedWant(&c); err != nil || !slices.Equal(got.EventIDs, []int64{42}) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	})

	t.Run("wb-1", func(t *testing.T) {
		routed := issueOnly.Routed("ses-a")
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"the-predicted-value", wtobTestCase(write, w, answer(`{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}`, created), predicted(routed)), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"another-session", wtobTestCase(write, w, answer(`{"known":true,"items":[{"kind":"session","id":"ses-b","state":"routed"}],"event_ids":[7]}`, created), predicted(routed)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"another-event-id", wtobTestCase(write, w, answer(`{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[9]}`, created), predicted(routed)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"an-extra-event-of-an-unpredicted-kind", wtobTestCase(write, w, answer(`{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7,8]}`, created, delivery), predicted(routed)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"no-item-predicted", wtobTestCase(write, w, answer(`{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}`, created), predicted(issueOnly)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		})
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH,
			wtobTestCase(write, w, answer(`{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}`, created), predicted(routed)), wtobWB1Answer))
	})

	t.Run("constructors", func(t *testing.T) {
		holder := "ses-h"
		attempt := expectedRecipientAttempt{ItemID: "c-1", Target: "role:r", SessionID: &holder, State: "pending", Delivery: "aside", Attempt: 1}
		base := wtobPredictEvents(wtobPredictedEventOf("comment.created", "id", "c-1"))
		p := base.Routed("ses-a").RoleAttempt("r", holder, attempt).Person("ada")
		if len(base.Items) != 0 {
			t.Fatal("a constructor changed the prediction it was called on")
		}
		kinds := make([]string, len(p.Items))
		for i, item := range p.Items {
			kinds[i] = item.Kind + ":" + item.State
		}
		if !slices.Equal(kinds, []string{"session:routed", "role:attempted", "person:inbox"}) || !p.Known || p.Unknown().Known {
			t.Fatalf("got %v known=%t", kinds, p.Known)
		}
	})
}
