package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

type wtobV3RoleAttempt struct {
	item, delivery, state, session string
	n                              int64
	kept                           bool
}

func wtobV3RoleValue(known bool, routed []string, role, state, session string, attempts []wtobV3RoleAttempt, events []int64) (string, expectedWriteRecipients) {
	ptr := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	quoteSession := func(s string) string {
		if s == "" {
			return ""
		}
		return fmt.Sprintf(`,"session_id":%q`, s)
	}
	want := expectedWriteRecipients{Known: known, EventIDs: events}
	var items []string
	for _, id := range routed {
		items = append(items, `{"kind":"session","id":"`+id+`","state":"routed"}`)
		want.Items = append(want.Items, expectedRecipientItem{Kind: "session", ID: id, State: "routed"})
	}
	item := expectedRecipientItem{Kind: "role", ID: role, State: state, SessionID: ptr(session)}
	var wire []string
	for _, a := range attempts {
		item.Attempts = append(item.Attempts, expectedRecipientAttempt{ItemID: a.item, Target: "role:" + role, State: a.state, Delivery: a.delivery,
			SessionID: ptr(a.session), Kept: a.kept, Attempt: a.n})
		wire = append(wire, fmt.Sprintf(`{"item_id":%q,"target":%q%s,"state":%q,"kept":%t,"attempt":%d,"delivery":%q}`,
			a.item, "role:"+role, quoteSession(a.session), a.state, a.kept, a.n, a.delivery))
	}
	want.Items = append(want.Items, item)
	attemptsWire := ""
	if len(attempts) > 0 {
		attemptsWire = `,"attempts":[` + strings.Join(wire, ",") + `]`
	}
	items = append(items, `{"kind":"role","id":"`+role+`","state":"`+state+`"`+quoteSession(session)+attemptsWire+`}`)
	ids := make([]string, len(events))
	for i, id := range events {
		ids[i] = fmt.Sprint(id)
	}
	return fmt.Sprintf(`{"known":%t,"items":[%s],"event_ids":[%s]}`, known, strings.Join(items, ","), strings.Join(ids, ",")), want
}

func wtobV3RoleCase(route wtobTestRequest, answer, value string, want expectedWriteRecipients, table, minted string, events []r4TableRow, fixture identifierWToBFixture) identifierWToBCase {
	const body = `{"id":"p-1"`
	b := wtobTestAnswer(1, 201, body+`,"write_recipients":`+value+"}\n", nil)
	b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{table: {wtobFxRow("id="+minted, "added", nil, map[string]any{"id": minted})}, "events": events}, nil)
	fixture.AnswerRecipients = map[string]expectedWriteRecipients{answer: want}
	c := wtobTestCase(route, wtobTestAnswer(0, 201, body+"}\n", nil), b, fixture)
	c.Answer = answer
	return c
}

func wtobV3TestWB1UnresolvedRole(t *testing.T) {
	const role, holder = "r4-d09-bucket-open-role", "r4-d09-holder-ordinary"
	comment := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues/{key}/comments", "/api/v1/issues/K-1/comments")
	withheld := identifierWToBRoleRoute{Issue: "K-1", Role: role, Claim: wtobRoleUnresolved, Holder: holder}
	build := func(known bool, state, session string, route identifierWToBRoleRoute) identifierWToBCase {
		value, want := wtobV3RoleValue(known, nil, role, state, session, nil, []int64{9})
		return wtobV3RoleCase(comment, "comment", value, want, "comments", "c-1", []r4TableRow{wtobTestEvent(9, "comment.created", nil)},
			identifierWToBFixture{RoleRoutes: map[string]identifierWToBRoleRoute{"comment": route}})
	}
	claimed := withheld
	claimed.Claim = wtobRoleClaimed
	recorded := build(false, "unknown", holder, withheld)
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-recorded-unknown-role", recorded, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"the-same-value-where-the-bucket-was-not-withheld", build(false, "unknown", holder, claimed), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"another-holder", build(false, "unknown", "r4-d09-other", withheld), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"no-holder", build(false, "unknown", "", withheld), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"known-true", build(true, "unknown", holder, withheld), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"a-role-state-other-than-unknown", build(false, "pending", holder, withheld), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
	})
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB1Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
}

func wtobV3TestWB1PlannedRoleAttempts(t *testing.T) {
	message := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues/{key}/messages", "/api/v1/issues/K-1/messages")
	comment := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues/{key}/comments", "/api/v1/issues/K-1/comments")
	created, receipt := wtobTestEvent(11, "message.created", nil), wtobTestEvent(12, "message.delivery", nil)
	plan := func(role, holder, state string, kept bool) map[string][]identifierWToBPlannedAttempt {
		return map[string][]identifierWToBPlannedAttempt{"message": {{Attempt: 1, Delivery: "aside", State: state, Kept: kept, Role: role, Holder: holder}}}
	}
	send := func(known bool, role, session string, a wtobV3RoleAttempt, events []r4TableRow, plans map[string][]identifierWToBPlannedAttempt, routes map[string]identifierWToBRoleRoute) identifierWToBCase {
		ids := make([]int64, len(events))
		for i, ev := range events {
			ids[i], _ = wtobFxInt(wtobFxImage(ev, "after")["id"])
		}
		value, want := wtobV3RoleValue(known, nil, role, "attempted", session, []wtobV3RoleAttempt{a}, ids)
		return wtobV3RoleCase(message, "message", value, want, "messages", "m-1", events, identifierWToBFixture{AttemptPlans: plans, RoleRoutes: routes})
	}
	attempt := func(state, session string, kept bool) wtobV3RoleAttempt {
		return wtobV3RoleAttempt{item: "m-1", delivery: "aside", state: state, session: session, n: 1, kept: kept}
	}

	t.Run("moved-role-send", func(t *testing.T) {
		const role, holder = "r4-d33-moved-role", "r4-d33-clean"
		recorded := send(true, role, holder, attempt("failed", holder, false), []r4TableRow{created, receipt}, plan(role, holder, "failed", false), nil)
		another := attempt("failed", holder, false)
		another.item = "m-2"
		twoValue, twoWant := wtobV3RoleValue(true, nil, role, "attempted", holder,
			[]wtobV3RoleAttempt{attempt("failed", holder, false), {item: "m-1", delivery: "aside", state: "failed", session: holder, n: 2}}, []int64{11, 12})
		unplanned := wtobV3RoleCase(message, "message", twoValue, twoWant, "messages", "m-1", []r4TableRow{created, receipt},
			identifierWToBFixture{AttemptPlans: plan(role, holder, "failed", false)})
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"the-recorded-failed-attempt", recorded, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"another-holder", send(true, role, "r4-d33-other", attempt("failed", "r4-d33-other", false), []r4TableRow{created, receipt}, plan(role, holder, "failed", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"another-attempt-state", send(true, role, holder, attempt("sent", holder, false), []r4TableRow{created, receipt}, plan(role, holder, "failed", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"a-kept-attempt", send(true, role, holder, attempt("failed", holder, true), []r4TableRow{created, receipt}, plan(role, holder, "failed", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"a-create-with-no-role-plan", send(true, role, holder, attempt("failed", holder, false), []r4TableRow{created, receipt}, nil, nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"an-answer-naming-another-message", send(true, role, holder, another, []r4TableRow{created, receipt}, plan(role, holder, "failed", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"no-receipt-for-the-failed-attempt", send(true, role, holder, attempt("failed", holder, false), []r4TableRow{created}, plan(role, holder, "failed", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"an-attempt-not-planned", unplanned, wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		})
		c := send(true, role, holder, another, []r4TableRow{created, receipt}, plan(role, holder, "failed", false), nil)
		wtobTestClassify(t, &c, wtobShapeObject)
		if _, _, err := wtobContractWant(&c, wtobWB1Patterns); err == nil || !strings.Contains(err.Error(), "the attempt's item m-2 is no message or comment B's window added") {
			t.Fatalf("an answer naming another message must fail naming it, got %v", err)
		}
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB1Answer))
		wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	})

	t.Run("holder-unrecorded", func(t *testing.T) {
		const role, holder = "r4-slotd-read-role", "r4-slotd-read-holder-ordinary"
		unrecorded := map[string]identifierWToBRoleRoute{"message": {Role: role, Claim: wtobRoleHolderUnrecorded, Holder: holder}}
		claimed := map[string]identifierWToBRoleRoute{"message": {Role: role, Claim: wtobRoleClaimed, Holder: holder}}
		recorded := send(false, role, "", attempt("failed", "", false), []r4TableRow{created, receipt}, plan(role, "", "failed", false), unrecorded)
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"the-recorded-message", recorded, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"the-same-value-where-a-session-holds-the-role", send(false, role, "", attempt("failed", "", false), []r4TableRow{created, receipt}, plan(role, "", "failed", false), claimed), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"the-state-set-where-the-plan-resolves-the-role-to-a-session", send(false, role, "", attempt("failed", "", false), []r4TableRow{created, receipt}, plan(role, holder, "failed", false), unrecorded), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"known-true", send(true, role, "", attempt("failed", "", false), []r4TableRow{created, receipt}, plan(role, "", "failed", false), unrecorded), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"an-attempt-pinned-to-a-session", send(false, role, "", attempt("failed", holder, false), []r4TableRow{created, receipt}, plan(role, "", "failed", false), unrecorded), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"a-kept-attempt", send(false, role, "", attempt("failed", "", true), []r4TableRow{created, receipt}, plan(role, "", "failed", false), unrecorded), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		})
		value, want := wtobV3RoleValue(false, []string{"r4-e2e1"}, role, "attempted", "", []wtobV3RoleAttempt{{item: "c-1", delivery: "aside", state: "pending", n: 1}}, []int64{9})
		mention := func(events []r4TableRow) identifierWToBCase {
			return wtobV3RoleCase(comment, "comment", value, want, "comments", "c-1", events, identifierWToBFixture{
				AttemptPlans: map[string][]identifierWToBPlannedAttempt{"comment": {{Attempt: 1, Delivery: "aside", State: "pending", Role: role}}},
				RoleRoutes:   map[string]identifierWToBRoleRoute{"comment": {Role: role, Claim: wtobRoleHolderUnrecorded, Holder: holder}},
			})
		}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"the-recorded-comment", mention([]r4TableRow{wtobTestEvent(9, "comment.created", nil)}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		})
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB1Answer))
		wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	})

	t.Run("claimed-holder-receipt-modes", func(t *testing.T) {
		const role, holder = "r4-d27-rnk-pref-role", "r4-d27-rnk-pref"
		pending := send(true, role, holder, attempt("pending", holder, false), []r4TableRow{created}, plan(role, holder, "pending", false), nil)
		stored := send(true, role, holder, attempt("failed", holder, false), []r4TableRow{created, receipt}, plan(role, holder, "failed", false), nil)
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"role-not-kept-pending-with-no-receipt", pending, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"maybe-stored-failed-with-its-receipt", stored, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"a-pending-plan-answered-failed", send(true, role, holder, attempt("failed", holder, false), []r4TableRow{created, receipt}, plan(role, holder, "pending", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"a-failed-plan-answered-pending", send(true, role, holder, attempt("pending", holder, false), []r4TableRow{created}, plan(role, holder, "failed", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"a-receipt-event-on-a-pending-plan", send(true, role, holder, attempt("pending", holder, false), []r4TableRow{created, receipt}, plan(role, holder, "pending", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"another-holder", send(true, role, "r4-d27-other", attempt("pending", "r4-d27-other", false), []r4TableRow{created}, plan(role, holder, "pending", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"an-attempt-pinned-to-another-session", send(true, role, holder, attempt("pending", "r4-d27-other", false), []r4TableRow{created}, plan(role, holder, "pending", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"a-window-answer-with-no-role-plan", send(true, role, holder, attempt("pending", holder, false), []r4TableRow{created}, nil, nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		})
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, pending, wtobWB1Answer))
		wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, pending))
	})

	t.Run("comment-receipt-outside-the-request", func(t *testing.T) {
		const role, holder = "r4-d27-comment-role", "r4-d27-comment-holder"
		mention := func(events ...r4TableRow) identifierWToBCase {
			ids := make([]int64, len(events))
			for i, ev := range events {
				ids[i], _ = wtobFxInt(wtobFxImage(ev, "after")["id"])
			}
			value, want := wtobV3RoleValue(true, nil, role, "attempted", holder, []wtobV3RoleAttempt{{item: "c-1", delivery: "aside", state: "failed", session: holder, n: 1}}, ids)
			return wtobV3RoleCase(comment, "comment", value, want, "comments", "c-1", events, identifierWToBFixture{
				AttemptPlans: map[string][]identifierWToBPlannedAttempt{"comment": {{Attempt: 1, Delivery: "aside", State: "failed", Role: role, Holder: holder}}}})
		}
		commented := wtobTestEvent(9, "comment.created", nil)
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"a-failed-mention-with-the-comment's-event-alone", mention(commented), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"a-failed-mention-with-a-receipt-among-the-write's-events", mention(commented, wtobTestEvent(10, "comment.delivery", nil)), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"a-failed-message-with-its-receipt", send(true, role, holder, attempt("failed", holder, false), []r4TableRow{created, receipt}, plan(role, holder, "failed", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"a-failed-message-without-its-receipt", send(true, role, holder, attempt("failed", holder, false), []r4TableRow{created}, plan(role, holder, "failed", false), nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		})
	})
}
