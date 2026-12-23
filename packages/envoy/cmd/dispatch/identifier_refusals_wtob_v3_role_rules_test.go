package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// wtobV3RoleAttempt is a role attempt as a test writes it: its item, number, mode, state and kept
// flag, and the session it is pinned to, "" for none.
type wtobV3RoleAttempt struct {
	item, delivery, state, session string
	n                              int64
	kept                           bool
}

// wtobV3RoleValue is the write_recipients value of a role item, with routed sessions before it,
// and its expected value as a fixture fixes it: known, the item of role in state naming session (""
// for none) with attempts, beside events.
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

// wtobV3RoleCase is the W-to-B case of answer, a write on route whose B answer carries value, its
// window adding minted to table and appending events, under fixture with want as the answer's
// fixed recipients.
func wtobV3RoleCase(route wtobTestRequest, answer, value string, want expectedWriteRecipients, table, minted string, events []r4TableRow, fixture identifierWToBFixture) identifierWToBCase {
	const body = `{"id":"p-1"`
	b := wtobTestAnswer(1, 201, body+`,"write_recipients":`+value+"}\n", nil)
	b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{table: {wtobFxRow("id="+minted, "added", nil, map[string]any{"id": minted})}, "events": events}, nil)
	fixture.AnswerRecipients = map[string]expectedWriteRecipients{answer: want}
	c := wtobTestCase(route, wtobTestAnswer(0, 201, body+"}\n", nil), b, fixture)
	c.Answer = answer
	return c
}

// wtobV3TestWB1UnresolvedRole holds WB-1's unresolved-role amendment to r4/target-read/
// holder-bucket-open as R4Predict's draft (a) records it from r4-native-2 at d5bc8e20 (run
// 20261221T180859Z-d5bc8e20b209-5e07): the case routed its issue to a role, seeded the role's
// claim for its holder and withheld the listener's session bucket, so B answers the comment with
// an unknown audience whose one item is that role, unknown, naming the seeded holder. Each near
// miss fails, and so do the same rules in B-to-H and no rule.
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

// wtobV3TestWB1PlannedRoleAttempts holds WB-1's planned attempts, extended to role targets, to the
// cases of R4Predict's drafts (b) to (d), from r4-native-2 at d5bc8e20 (run
// 20261221T180859Z-d5bc8e20b209-5e07): a message create whose role the stub resolves to the holder
// it names and whose send the case cuts (moved-role-send, failed with its receipt); a role claimed
// for a holder no session registration names (slot-d/read: the mention pending, the message
// failed, the audience unknown, no session pinned); and a role resolving to its claimed holder
// whose send the listener refuses role_not_kept (pending, no receipt) or maybe_stored (failed,
// its receipt). Every value is the plan's, the item the one message or comment the request
// minted; each near miss fails, and so do the same rules in B-to-H and no rule.
func wtobV3TestWB1PlannedRoleAttempts(t *testing.T) {
	message := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues/{key}/messages", "/api/v1/issues/K-1/messages")
	comment := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues/{key}/comments", "/api/v1/issues/K-1/comments")
	created, receipt := wtobTestEvent(11, "message.created", nil), wtobTestEvent(12, "message.delivery", nil)
	plan := func(role, holder, state string, kept bool) map[string][]identifierWToBPlannedAttempt {
		return map[string][]identifierWToBPlannedAttempt{"message": {{Attempt: 1, Delivery: "aside", State: state, Kept: kept, Role: role, Holder: holder}}}
	}
	// send is the message create whose B answer names role resolving to session with one attempt a,
	// its window minting m-1 and appending events, under plans and routes.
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
		// The comment's mention stays pending and appends no receipt, after the session the
		// comment's route names.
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
		// A comment mention's receipt is appended by B's relay after the commit, outside the
		// request, so a comment plan's failed attempt leaves the comment's created event alone
		// among the write's events, where a message plan's failed attempt keeps its receipt.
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
