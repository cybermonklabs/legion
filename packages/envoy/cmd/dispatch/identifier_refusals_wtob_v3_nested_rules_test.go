package main

import (
	"net/http"
	"testing"
)

func wtobV3TestWB1NestedReads(t *testing.T) {
	const issue, project = "IDRF-1", "IDRF"
	subjects := func(kind string) []string {
		return []string{"notifications.dispatch.issue." + issue + "." + kind, "notifications.dispatch.issue." + project + "." + issue + "." + kind}
	}
	create := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues/{key}/messages", "/api/v1/issues/"+issue+"/messages")
	build := func(events []r4TableRow, reads []string, predicted map[string]identifierWToBPrediction) identifierWToBCase {
		calls := make([]map[string]any, len(reads))
		for i, subject := range reads {
			calls[i] = wtobTestRead(subject)
		}
		w := wtobTestAnswer(0, 201, `{"id":"m-1"}`+"\n", nil)
		w.RequestEffects = wtobFxDelta(wtobTestWindows[0], map[string][]r4TableRow{"events": events},
			map[string][]map[string]any{"listener": {}}, map[string]int64{"listener_requests": 0})
		b := wtobTestAnswer(1, 201, `{"id":"m-1","write_recipients":{"known":true,"items":[],"event_ids":[11,12]}}`+"\n", nil)
		b.RequestEffects = wtobFxDelta(wtobTestWindows[1], map[string][]r4TableRow{"events": events},
			map[string][]map[string]any{"listener": calls}, map[string]int64{"listener_requests": int64(len(calls))})
		c := wtobTestCase(create, w, b, identifierWToBFixture{Predicted: predicted, Nested: map[string][]string{"create": {"reply"}}})
		c.Answer = "create"
		return c
	}
	created := wtobTestEvent(11, "message.created", map[string]any{"id": "m-1"}, subjects("message.created")...)
	delivered := wtobTestEvent(12, "message.delivery", map[string]any{"message_id": "m-1"}, subjects("message.delivery")...)
	answered := wtobTestEvent(13, "message.answered", map[string]any{"id": "m-2"}, subjects("message.answered")...)
	both := map[string]identifierWToBPrediction{
		"create": wtobPredictEvents(wtobPredictedEventOf("message.created"), wtobPredictedEventOf("message.delivery")),
		"reply":  wtobPredictEvents(wtobPredictedEventOf("message.answered")),
	}
	ownReads := append(subjects("message.created"), subjects("message.delivery")...)
	recorded := build([]r4TableRow{created, delivered, answered}, append(append([]string{}, subjects("message.answered")...), ownReads...), both)
	wtobFxExpect(t, "the two reads of the nested event", true, wtobFxAnswers(compareWToB, recorded, wtobWB1Answer))
	third := build([]r4TableRow{created, delivered, answered}, append(append(subjects("message.answered"), ownReads...), subjects("message.answered")[0]), both)
	wtobV3ExpectNamed(t, "a third read of a nested subject", "pairs with no call of the left side", wtobFxAnswers(compareWToB, third, wtobWB1Answer))
	wtobV3ExpectNamed(t, "a third read of a nested subject moves listener_requests", "listener_requests", wtobFxAnswers(compareWToB, third, wtobWB1Answer))
	unpredicted := build([]r4TableRow{created, delivered, answered}, append(subjects("message.answered"), ownReads...),
		map[string]identifierWToBPrediction{"create": both["create"]})
	wtobV3ExpectNamed(t, "a nested answer with no prediction", "WB-1: nested answer reply: no predicted recipients", wtobFxAnswers(compareWToB, unpredicted, wtobWB1Answer))
	unappended := build([]r4TableRow{created, delivered}, ownReads, both)
	wtobV3ExpectNamed(t, "a nested kind B's window did not append", "B's window appended 0 events of message.answered", wtobFxAnswers(compareWToB, unappended, wtobWB1Answer))
	unnested := recorded
	unnested.Fixture.Nested = nil
	wtobV3ExpectNamed(t, "the nested reads with no nested answer named", "pairs with no call of the left side", wtobFxAnswers(compareWToB, unnested, wtobWB1Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB1Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
}
