package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// TestIdentifierWToBListV3Entries holds each list v3 entry, pending its approval, to the
// difference census 21 recorded for it: the recorded pair passes under its builder's rules alone,
// the same rules in a B-to-H comparison fail, and each near miss the entry does not name fails.
func TestIdentifierWToBListV3Entries(t *testing.T) {
	t.Parallel()
	t.Run("WB-1-amendment", wtobV3TestWB1)
	t.Run("WB-1-interest-reads-failed", wtobV3TestWB1InterestReadsFailed)
	t.Run("WB-1-held-role-attempt", wtobV3TestWB1HeldRoleAttempt)
	t.Run("WB-1-planned-attempts", wtobV3TestWB1PlannedAttempts)
	t.Run("WB-1-pending-retry", wtobV3TestWB1PendingRetry)
	t.Run("WB-1-planned-role-attempts", wtobV3TestWB1PlannedRoleAttempts)
	t.Run("WB-1-unresolved-role", wtobV3TestWB1UnresolvedRole)
	t.Run("WB-1-nested-reads", wtobV3TestWB1NestedReads)
	t.Run("WB-1-direct-reply", wtobV3TestWB1DirectReply)
	t.Run("WB-4b-in-flight", wtobV3TestWB4bInFlight)
	t.Run("WB-4b-reread-replay", wtobV3TestWB4bRereadReplay)
	t.Run("WB-4c-replay", wtobV3TestWB4cReplay)
	t.Run("WB-5-direct-reply-replay", wtobV3TestWB5DirectReplyReplay)
	t.Run("WB-5-issue-reply-replay", wtobV3TestWB5IssueReplyReplay)
	t.Run("WB-6a-amendment", wtobV3TestWB6a)
	t.Run("WB-9d", wtobV3TestWB9d)
	t.Run("WB-10a-amendment", wtobV3TestWB10a)
	t.Run("WB-12b-repeat", wtobV3TestWB12bRepeat)
	t.Run("WB-12e", wtobV3TestWB12e)
	t.Run("WB-13-amendment", wtobV3TestWB13)
	t.Run("WB-17-amendment", wtobV3TestWB17)
	t.Run("WB-16-17-amendment", wtobV3TestWB16WB17Stored)
	t.Run("WB-18-amendment", wtobV3TestWB18)
	t.Run("WB-24", wtobV3TestWB24)
	t.Run("WB-24-error-texts", wtobV3TestWB24ErrorTexts)
	t.Run("WB-25", wtobV3TestWB25)
	t.Run("WB-26", wtobV3TestWB26)
	t.Run("WB-27", wtobV3TestWB27)
	t.Run("WB-29", wtobV3TestWB29)
	t.Run("WB-33", wtobV3TestWB33)
	t.Run("WB-34-35", wtobV3TestWB34WB35)
	t.Run("WB-36", wtobV3TestWB36)
	t.Run("WB-36-size-cap", wtobV3TestWB36SizeCap)
	t.Run("WB-39", wtobV3TestWB39)
	t.Run("WB-40", wtobV3TestWB40)
	t.Run("WB-41", wtobV3TestWB41)
	t.Run("WB-42", wtobV3TestWB42)
	t.Run("WB-43", wtobV3TestWB43)
	t.Run("WB-43-capture", wtobV3TestWB43Capture)
	t.Run("WB-44", wtobV3TestWB44)
	t.Run("WB-45", wtobV3TestWB45)
	t.Run("WB-48", wtobV3TestWB48)
	t.Run("WB-49", wtobV3TestWB49)
	t.Run("WB-50", wtobV3TestWB50)
	t.Run("WB-51", wtobV3TestWB51)
	t.Run("WB-52", wtobV3TestWB52)
	t.Run("WB-52-rewrite", wtobV3TestWB52Rewrite)
	t.Run("WB-53", wtobV3TestWB53)
	t.Run("WB-54", wtobV3TestWB54)
	t.Run("WB-55", wtobV3TestWB55)
	t.Run("WB-55-head", wtobV3TestWB55Head)
	t.Run("WB-55-stored", wtobV3TestWB55Stored)
	t.Run("WB-55-migrated", wtobV3TestWB55Migrated)
	t.Run("WB-56", wtobV3TestWB56)
	t.Run("WB-57", wtobV3TestWB57)
	t.Run("WB-58", wtobV3TestWB58)
	t.Run("WB-59", wtobV3TestWB59)
	t.Run("WB-60", wtobV3TestWB60)
	t.Run("WB-61", wtobV3TestWB61)
	t.Run("WB-62", wtobV3TestWB62)
	t.Run("WB-62-status-session", wtobV3TestWB62StatusSession)
	t.Run("WB-63", wtobV3TestWB63)
	t.Run("WB-64", wtobV3TestWB64)
	t.Run("WB-65", wtobV3TestWB65)
	t.Run("WB-66", wtobV3TestWB66)
	t.Run("WB-67", wtobV3TestWB67)
	t.Run("WB-68", wtobV3TestWB68)
	t.Run("WB-69", wtobV3TestWB69)
	t.Run("WB-70", wtobV3TestWB70)
	t.Run("WB-71", wtobV3TestWB71)
	t.Run("WB-72", wtobV3TestWB72)
	t.Run("WB-73", wtobV3TestWB73)
	t.Run("WB-74", wtobV3TestWB74)
	t.Run("WB-75", wtobV3TestWB75)
	t.Run("WB-76", wtobV3TestWB76)
	t.Run("WB-77", wtobV3TestWB77)
	t.Run("WB-79", wtobV3TestWB79)
	t.Run("WB-80", wtobV3TestWB80)
	t.Run("WB-81", wtobV3TestWB81)
	t.Run("WB-82", wtobV3TestWB82)
	t.Run("WB-83", wtobV3TestWB83)
	t.Run("WB-85", wtobV3TestWB85)
	t.Run("WB-85-b-to-h", wtobV3TestWB85BToH)
	t.Run("WB-86", wtobV3TestWB86)
	t.Run("WB-84", wtobV3TestWB84)
	t.Run("WB-87", wtobV3TestWB87)
	t.Run("WB-88", wtobV3TestWB88)
	t.Run("WB-89", wtobV3TestWB89)
	t.Run("WB-90", wtobV3TestWB90)
	t.Run("WB-91", wtobV3TestWB91)
}

// wtobV3TestWB1DirectReply holds WB-1's person-inbox read (2) as 03c2c5a9f2 (#11330) changed it to
// the successor branch of reply-controls/reply-message-v1: the case sent its old session a direct
// message as ada and had its new session reply. At ccd91893, B names ada for that reply, though
// the message targets the old session. The root comes from the values the case sends.
func wtobV3TestWB1DirectReply(t *testing.T) {
	const ada, replier = "ada@example.test", "ar1-rp1-successor-new"
	reply := wtobTestUnkeyed(http.MethodPost, "/api/v1/messages/{id}/reply", "/api/v1/messages/m-1/reply")
	w := wtobTestAnswer(0, 201, `{"id":"m-2"}`+"\n", nil)
	w.RequestEffects = wtobTestDelta(0, nil, nil)
	answered := func(issue string) r4TableRow {
		row := wtobTestEvent(7, "message.answered", map[string]any{"id": "m-2"})
		after := row.Columns["after"].(map[string]any)
		after["actor"] = map[string]any{"kind": "session", "id": replier}
		if issue != "" {
			after["issue_key"] = issue
		}
		return row
	}
	persons := func(logins ...string) string {
		items := make([]string, len(logins))
		for i, login := range logins {
			items[i] = `{"kind":"person","id":"` + login + `","state":"inbox"}`
		}
		return `{"known":true,"items":[` + strings.Join(items, ",") + `],"event_ids":[7]}`
	}
	recordedRoot := identifierWToBDirectRoot{Author: ada, Target: "session:ar1-rp1-successor-old", Body: "Reply branch direct message."}
	root := func(edit func(*identifierWToBDirectRoot)) *identifierWToBDirectRoot {
		r := recordedRoot
		if edit != nil {
			edit(&r)
		}
		return &r
	}
	// build is the case whose reply appends ev, predicted by the selection model from the reply's
	// event and the direct root the case gives (wtobRootAuthor).
	build := func(recipients string, ev r4TableRow, root *identifierWToBDirectRoot) identifierWToBCase {
		b := wtobTestAnswer(1, 201, `{"id":"m-2","write_recipients":`+recipients+`}`+"\n", nil)
		b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": {ev}}, nil)
		_, onIssue := ev.Columns["after"].(map[string]any)["issue_key"]
		predicted, err := identifierSeededPrediction(identifierRecipientSeeds{
			Events:     []identifierSelectEvent{{Kind: "message.answered", OnIssue: onIssue}},
			Actor:      identifierSelectActor{Kind: "session", ID: replier},
			DirectRoot: root,
		})
		if err != nil {
			t.Fatal(err)
		}
		return wtobTestCase(reply, w, b, identifierWToBFixture{Predicted: map[string]identifierWToBPrediction{"": predicted}})
	}
	recorded := build(persons(ada), answered(""), root(nil))
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-recorded-reply", recorded, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"the-author's-login-folded", build(persons(ada), answered(""), root(func(r *identifierWToBDirectRoot) { r.Author = "Ada@Example.test" })), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"a-command-not-taken-as-a-turn", build(persons(ada), answered(""), root(func(r *identifierWToBDirectRoot) { r.Body = "/compact" })), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"the-person-absent-where-predicted", build(persons(), answered(""), root(nil)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		{"the-person-named-for-a-slash-command-taken-as-a-turn", build(persons(ada), answered(""), root(func(r *identifierWToBDirectRoot) { r.Body, r.TakenAsTurn = "/compact", true })), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		{"the-person-named-for-a-bang-command-taken-as-a-turn", build(persons(ada), answered(""), root(func(r *identifierWToBDirectRoot) { r.Body, r.TakenAsTurn = "!stop", true })), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		{"another-recipient", build(persons("bob@example.test"), answered(""), root(nil)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		{"another-author-in-the-case", build(persons(ada), answered(""), root(func(r *identifierWToBDirectRoot) { r.Author = "bob@example.test" })), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		{"a-root-to-a-role", build(persons(ada), answered(""), root(func(r *identifierWToBDirectRoot) { r.Target = "role:ar1rpsucc-1" })), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		{"a-reply-on-an-issue", build(persons(ada), answered("K-1"), root(nil)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		{"no-root-in-the-case", build(persons(ada), answered(""), nil), wtobShapeObject, wtobWB1Answer, wtobTestFails},
	})
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB1Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
}

// wtobV3TestWB4bRereadReplay holds WB-4b's amendment to the replay of the successor branch's first
// reply of reply-controls/reply-message-v1 as the focused run at 6fe5f3cb recorded it (run
// 20261221T162106Z-6fe5f3cb99e7-41b0, B 58d974a3): POST /api/v1/messages/{id}/reply re-reads its
// post on a replay, so B sends the Vary its key's row stored, the handler's two lines, where its
// first answer merged them; every other keyed route's replay keeps the merged line.
func wtobV3TestWB4bRereadReplay(t *testing.T) {
	const pattern = "/api/v1/messages/{id}/reply"
	rereads := map[identifierWToBRouteKey]bool{{http.MethodPost, pattern}: true}
	stored := http.Header{"Vary": wtobVaryLines}
	replay := func(pattern, path string) wtobTestRequest {
		return wtobTestKeyed(http.MethodPost, pattern, path, "k-1").with(func(r *wtobTestRequest) { r.replay = wtobReplayBCreated })
	}
	reply := replay(pattern, "/api/v1/messages/m-1/reply")
	comment := replay("/api/v1/issues/{key}/comments", "/api/v1/issues/K-1/comments")
	answer := func(side int, vary []string) identifierObservedAnswer {
		return wtobTestAnswer(side, 201, `{"id":"m-2"}`+"\n", wtobTestHeaders("Vary", vary, "Idempotency-Replayed", wtobReplayedLine))
	}
	build := func(r wtobTestRequest, bVary []string, fixture identifierWToBFixture) identifierWToBCase {
		return wtobTestCase(r, answer(0, wtobVaryLines), answer(1, bVary), fixture)
	}
	fixture := identifierWToBFixture{RereadRoutes: rereads, StoredHeaders: stored}
	recorded := build(reply, wtobVaryLines, fixture)
	// The runner's passing case also asks that B answering as W fail, which holds only where the
	// entry says B differs; on a reread replay B sends W's two lines, so its pass is held below.
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"a-merged-line-on-a-reread-replay", build(reply, wtobVaryMerged, fixture), wtobShapeObject, wtobWB4bAnswer, wtobTestFails},
		{"two-lines-on-a-replay-outside-the-reread-routes", build(comment, wtobVaryLines, fixture), wtobShapeObject, wtobWB4bAnswer, wtobTestFails},
		{"the-merged-line-on-a-replay-outside-the-reread-routes", build(comment, wtobVaryMerged, fixture), wtobShapeObject, wtobWB4bAnswer, wtobTestPasses},
		{"another-vary-value", build(reply, []string{"Accept-Encoding"}, fixture), wtobShapeObject, wtobWB4bAnswer, wtobTestFails},
		{"another-stored-value", build(reply, wtobVaryLines, identifierWToBFixture{RereadRoutes: rereads, StoredHeaders: http.Header{"Vary": wtobVaryMerged}}), wtobShapeObject, wtobWB4bAnswer, wtobTestFails},
		{"no-stored-headers", build(reply, wtobVaryLines, identifierWToBFixture{RereadRoutes: rereads}), wtobShapeObject, wtobWB4bAnswer, wtobTestRefused},
		{"the-route-table-not-read", build(reply, wtobVaryLines, identifierWToBFixture{StoredHeaders: stored}), wtobShapeObject, wtobWB4bAnswer, wtobTestFails},
	})
	wtobFxExpect(t, "the stored lines on a reread replay", true, wtobFxAnswers(compareWToB, recorded, wtobWB4bAnswer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB4bAnswer))
	// W sends the same two lines on its replay, so the pair is equal with no rule at all: the
	// amendment's work is the merged line WB-4b demands without it (the-route-table-not-read).
	wtobFxExpect(t, "no rule", true, wtobFxAnswers(compareWToB, recorded))
}

// wtobV3TestWB5DirectReplyReplay holds WB-5's amendment to the replay of the successor branch's
// first reply of reply-controls/reply-message-v1 as the focused run at 6fe5f3cb recorded it (run
// 20261221T162106Z-6fe5f3cb99e7-41b0, B 58d974a3): B answers the replay of the key it created with
// ada, whom the first write's stored audience names under WB-1's read (2), beside the first write's
// event id. The audience is the fixture's, from the first write's stored rows and the case's direct
// root, never from the replay's own answer.
func wtobV3TestWB5DirectReplyReplay(t *testing.T) {
	const ada = "ada@example.test"
	replay := wtobTestKeyed(http.MethodPost, "/api/v1/messages/{id}/reply", "/api/v1/messages/m-1/reply", "k-1").with(func(r *wtobTestRequest) {
		r.replay = wtobReplayBCreated
	})
	fresh := wtobTestKeyed(http.MethodPost, "/api/v1/messages/{id}/reply", "/api/v1/messages/m-1/reply", "k-1")
	w := wtobTestAnswer(0, 201, `{"id":"m-2"}`+"\n", wtobTestHeaders("Idempotency-Replayed", wtobReplayedLine))
	b := func(recipients string) identifierObservedAnswer {
		a := wtobTestAnswer(1, 201, `{"id":"m-2","write_recipients":`+recipients+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", wtobReplayedLine))
		a.RequestEffects = wtobTestDelta(1, nil, nil)
		return a
	}
	value := func(ids string, logins ...string) string {
		items := make([]string, len(logins))
		for i, login := range logins {
			items[i] = `{"kind":"person","id":"` + login + `","state":"inbox"}`
		}
		return `{"known":true,"items":[` + strings.Join(items, ",") + `],"event_ids":` + ids + `}`
	}
	stored := func(login string) *expectedWriteRecipients {
		return &expectedWriteRecipients{Known: true, EventIDs: []int64{25}, Items: []expectedRecipientItem{{Kind: "person", ID: login, State: "inbox"}}}
	}
	root := func(edit func(*identifierWToBDirectRoot)) *identifierWToBDirectRoot {
		r := identifierWToBDirectRoot{Author: ada, Target: "session:ar1-rp1-successor-old", Body: "Reply branch direct message."}
		if edit != nil {
			edit(&r)
		}
		return &r
	}
	build := func(r wtobTestRequest, recipients string, audience *expectedWriteRecipients, root *identifierWToBDirectRoot) identifierWToBCase {
		return wtobTestCase(r, w, b(recipients), identifierWToBFixture{Recipients: audience, DirectRoot: root})
	}
	recorded := build(replay, value("[25]", ada), stored(ada), root(nil))
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-recorded-replay", recorded, wtobShapeObject, wtobWB5Answer, wtobTestPasses},
		{"the-person-absent", build(replay, value("[25]"), stored(ada), root(nil)), wtobShapeObject, wtobWB5Answer, wtobTestFails},
		{"the-person-named-for-a-slash-command-taken-as-a-turn", build(replay, value("[25]", ada), stored(ada), root(func(r *identifierWToBDirectRoot) { r.Body, r.TakenAsTurn = "/compact", true })), wtobShapeObject, wtobWB5Answer, wtobTestRefused},
		{"the-person-named-for-a-bang-command-taken-as-a-turn", build(replay, value("[25]", ada), stored(ada), root(func(r *identifierWToBDirectRoot) { r.Body, r.TakenAsTurn = "!stop", true })), wtobShapeObject, wtobWB5Answer, wtobTestRefused},
		{"another-login-in-the-answer", build(replay, value("[25]", "bob@example.test"), stored(ada), root(nil)), wtobShapeObject, wtobWB5Answer, wtobTestFails},
		{"another-login-in-the-stored-audience", build(replay, value("[25]", "bob@example.test"), stored("bob@example.test"), root(nil)), wtobShapeObject, wtobWB5Answer, wtobTestRefused},
		{"event-ids-other-than-the-first-write's", build(replay, value("[26]", ada), stored(ada), root(nil)), wtobShapeObject, wtobWB5Answer, wtobTestFails},
		{"no-root-in-the-case", build(replay, value("[25]", ada), stored(ada), nil), wtobShapeObject, wtobWB5Answer, wtobTestRefused},
		{"a-fresh-key", build(fresh, value("[25]", ada), stored(ada), root(nil)), wtobShapeObject, wtobWB5Answer, wtobTestNoRule},
	})
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB5Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
}

func wtobV3TestWB1(t *testing.T) {
	const role, holder = "r4-d32-outbox-role-ordinary", "OBXCTRL"
	noRule := func(t *testing.T, c identifierWToBCase) {
		t.Helper()
		wtobTestClassify(t, &c, wtobShapeObject)
		if res := wtobTestCompare(c.W, c.B, identifierWToBRules{}, compareWToB); res.Equal {
			t.Fatal("the value with no rule must fail")
		}
	}
	onlyWB1 := func(t *testing.T, c identifierWToBCase) {
		t.Helper()
		wtobTestClassify(t, &c, wtobShapeObject)
		if _, _, err := wtobContractWant(&c, wtobCensus10Patterns); err == nil || errors.Is(err, errWtobGap) {
			t.Fatalf("the census-10 patterns alone must not hold the value, got %v", err)
		}
	}

	t.Run("kept-role", func(t *testing.T) {
		// The route PATCH of r4/outputs/outbox-holder as OutputsHarness3's runs at B e8e1d26b
		// recorded it: the issue's route becomes role:<name> before the case seeds any claim of the
		// role, and B answers that the outbox will keep the issue.updated copy for the role.
		route := wtobTestUnkeyed(http.MethodPatch, "/api/v1/issues/{key}", "/api/v1/issues/K-1").with(func(r *wtobTestRequest) {
			r.cred, r.body = credPersonCookie, `{"route":"role:`+role+`"}`
		})
		issue := `{"key":"K-1","route":"role:` + role + `"`
		w := wtobTestAnswer(0, 200, issue+"}\n", nil)
		w.RequestEffects = wtobTestDelta(0, nil, nil)
		event := func(issueKey string) r4TableRow {
			return r4TableRow{Key: "id=3", Columns: map[string]any{"operation": "added", "after": map[string]any{
				"id": json.Number("3"), "type": "issue.updated", "issue_key": issueKey, "notify": true, "payload": map[string]any{"key": issueKey},
				"published_destinations": []any{wtobTestSubjectKey, wtobTestSubjectProject},
			}}}
		}
		b := func(recipients string, ev r4TableRow) identifierObservedAnswer {
			a := wtobTestAnswer(1, 200, issue+`,"write_recipients":`+recipients+"}\n", nil)
			a.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": {ev}}, map[string][]map[string]any{
				"listener": {wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject)},
			})
			return a
		}
		kept := `{"known":true,"items":[{"kind":"role","id":"` + role + `","state":"will_keep"}],"event_ids":[3]}`
		routed := strings.Replace(kept, "will_keep", `routed","session_id":"`+holder, 1)
		none := `{"known":true,"items":[],"event_ids":[3]}`
		// build is the route PATCH answering recipients for an event on issueKey, whose case routed
		// K-1 to the role with claim (routes) or gave no route: the case predicts the role item its
		// claim gives (will_keep unless it seeded a holder, then pending), beside the issue.updated of
		// K-1.
		build := func(recipients, issueKey, claim string, routes bool) identifierWToBCase {
			predicted := wtobPredictEvents(wtobPredictedEventOf("issue.updated", "key", "K-1"))
			fixture := identifierWToBFixture{}
			if routes {
				seeded, item := "", expectedRecipientItem{Kind: "role", ID: role, State: "will_keep"}
				if claim == wtobRoleClaimed {
					seeded, item = holder, expectedRecipientItem{Kind: "role", ID: role, State: "pending", SessionID: &seeded}
				}
				predicted.Items = []expectedRecipientItem{item}
				fixture.RoleRoutes = map[string]identifierWToBRoleRoute{"setup:route": {Issue: "K-1", Role: role, Claim: claim, Holder: seeded}}
			}
			fixture.Predicted = map[string]identifierWToBPrediction{"setup:route": predicted}
			c := wtobTestCase(route, w, b(recipients, event(issueKey)), fixture)
			c.Answer = "setup:route"
			return c
		}
		recorded := build(kept, "K-1", wtobRoleUnclaimed, true)
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"the-recorded-kept-role", recorded, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"a-role-item-where-no-role-route-exists", build(kept, "K-1", wtobRoleUnclaimed, false), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"a-role-item-on-another-issue's-event", build(kept, "K-2", wtobRoleUnclaimed, true), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"a-kept-state-where-the-case-held-a-claim", build(kept, "K-1", wtobRoleClaimed, true), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"a-routed-state-where-the-case-held-no-claim", build(routed, "K-1", wtobRoleUnclaimed, true), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"a-missing-role-item", build(none, "K-1", wtobRoleUnclaimed, true), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"another-claim-state", build(kept, "K-1", "lapsed", true), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		})
		t.Run("no-rule", func(t *testing.T) { noRule(t, recorded) })
		t.Run("only-wb-1-admits-it", func(t *testing.T) { onlyWB1(t, recorded) })
	})

	// The setup comments of r4/outputs/held and r4/outputs/outbox-holder are sent outside any
	// window, so their values come from the fixture OutputsHarness3's cases build from their setup
	// inputs, as OutputsHarness3's runs at B e8e1d26b recorded them.
	comment := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues/{key}/comments", "/api/v1/issues/K-1/comments").with(func(r *wtobTestRequest) {
		r.cred, r.body = credPersonCookie, `{"body":"D32 outbox event on role-routed issue"}`
	})
	const body = `{"id":"c-1","issue_key":"K-1"`
	commentW := wtobTestAnswer(0, 201, body+"}\n", nil)
	commentCase := func(recipients string, fixture identifierWToBFixture) identifierWToBCase {
		c := wtobTestCase(comment, commentW, wtobTestAnswer(1, 201, body+`,"write_recipients":`+recipients+"}\n", nil), fixture)
		c.Answer = "setup:comment"
		return c
	}
	session := func(id string) *string { return &id }

	t.Run("pending-role", func(t *testing.T) {
		pending := expectedRecipientItem{Kind: "role", ID: role, State: "pending", SessionID: session(holder)}
		fixture := func(item expectedRecipientItem, claim, seeded string) identifierWToBFixture {
			return identifierWToBFixture{
				AnswerRecipients: map[string]expectedWriteRecipients{"setup:comment": {Known: true, EventIDs: []int64{9}, Items: []expectedRecipientItem{item}}},
				RoleRoutes:       map[string]identifierWToBRoleRoute{"setup:comment": {Issue: "K-1", Role: role, Claim: claim, Holder: seeded}},
			}
		}
		value := func(sessionID, extra string) string {
			return `{"known":true,"items":[{"kind":"role","id":"` + role + `","state":"pending","session_id":"` + sessionID + `"` + extra + `}],"event_ids":[9]}`
		}
		recorded := commentCase(value(holder, ""), fixture(pending, wtobRoleClaimed, holder))
		other := pending
		other.SessionID = session("ses-other")
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"the-recorded-pending-role", recorded, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"a-session-id-other-than-the-seeded-holder", commentCase(value("ses-other", ""), fixture(pending, wtobRoleClaimed, holder)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"attempts-on-the-pending-role", commentCase(value(holder, `,"attempts":[{"item_id":"c-1","target":"role:`+role+`","state":"pending","delivery":"aside","session_id":"`+holder+`","kept":false,"attempt":1}]`),
				fixture(pending, wtobRoleClaimed, holder)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"an-extra-item", commentCase(strings.Replace(value(holder, ""), `}],`, `},{"kind":"session","id":"ses-x","state":"routed"}],`, 1), fixture(pending, wtobRoleClaimed, holder)),
				wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"a-fixture-holder-other-than-the-seeded-one", commentCase(value("ses-other", ""), fixture(other, wtobRoleClaimed, holder)), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"a-pending-role-where-the-case-held-no-claim", commentCase(value(holder, ""), fixture(pending, wtobRoleUnclaimed, "")), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		})
		t.Run("no-rule", func(t *testing.T) { noRule(t, recorded) })
		t.Run("only-wb-1-admits-it", func(t *testing.T) { onlyWB1(t, recorded) })
	})

	t.Run("routed-then-attempted", func(t *testing.T) {
		routedItem := expectedRecipientItem{Kind: "session", ID: "ses-creator", State: "routed"}
		attemptedItem := expectedRecipientItem{Kind: "session", ID: "r4-d36-sess", State: "attempted", Attempts: []expectedRecipientAttempt{{
			ItemID: "c-1", Target: "session:r4-d36-sess", SessionID: session("r4-d36-sess"), State: "pending", Kept: false, Attempt: 1, Delivery: "aside",
		}}}
		fixture := func(items ...expectedRecipientItem) identifierWToBFixture {
			return identifierWToBFixture{AnswerRecipients: map[string]expectedWriteRecipients{"setup:comment": {Known: true, EventIDs: []int64{9}, Items: items}}}
		}
		routedJSON := `{"kind":"session","id":"ses-creator","state":"routed"}`
		attemptedJSON := `{"kind":"session","id":"r4-d36-sess","state":"attempted","attempts":[{"item_id":"c-1","target":"session:r4-d36-sess","state":"pending","delivery":"aside","session_id":"r4-d36-sess","kept":false,"attempt":1}]}`
		value := func(items ...string) string {
			return `{"known":true,"items":[` + strings.Join(items, ",") + `],"event_ids":[9]}`
		}
		recorded := commentCase(value(routedJSON, attemptedJSON), fixture(routedItem, attemptedItem))
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"the-recorded-routed-then-attempted", recorded, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"the-order-swapped-on-b", commentCase(value(attemptedJSON, routedJSON), fixture(routedItem, attemptedItem)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"an-extra-item", commentCase(value(routedJSON, attemptedJSON, `{"kind":"session","id":"ses-x","state":"routed"}`), fixture(routedItem, attemptedItem)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"the-order-swapped-in-the-fixture", commentCase(value(attemptedJSON, routedJSON), fixture(attemptedItem, routedItem)), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		})
		t.Run("no-rule", func(t *testing.T) { noRule(t, recorded) })
		t.Run("only-wb-1-admits-it", func(t *testing.T) { onlyWB1(t, recorded) })
	})
}

// wtobV3TestWB1InterestReadsFailed holds WB-1's unknown audience where B's listener read failed to the
// setup step `d04-unreach create issue D04 unreachable #1` of r4/client-target/unreachable-and-outages
// as the pairing census at eff2cf14 recorded it (run 20261221T110306Z-eff2cf14f2d7-37ce): the
// stack's Envoy URL is a closed port, so B's interest read of the issue.created event fails and B
// answers the event's id with an unknown audience. The same census recorded the forms' 503
// send_retry, whose stub answered every interest read: B lists beside the unknown audience the
// attempt its window's delivery row holds, and the value must be that row's.
func wtobV3TestWB1InterestReadsFailed(t *testing.T) {
	create := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues", "/api/v1/issues").with(func(r *wtobTestRequest) {
		r.cred, r.body = credPersonCookie, `{"title":"D04 unreachable"}`
	})
	const issue = `{"key":"IDRF-1","title":"D04 unreachable"`
	w := wtobTestAnswer(0, 201, issue+"}\n", nil)
	w.RequestEffects = wtobTestDelta(0, nil, nil)
	event := r4TableRow{Key: "id=2", Columns: map[string]any{"operation": "added", "after": map[string]any{
		"id": json.Number("2"), "type": "issue.created", "issue_key": "IDRF-1", "notify": true, "payload": map[string]any{"key": "IDRF-1"},
		"published_destinations": []any{wtobTestSubjectKey, wtobTestSubjectProject},
	}}}
	// build is the create answering recipients, on a stack whose interest reads fail where refused:
	// the case predicts the issue.created event, and an unknown audience on the refused stack.
	build := func(recipients string, refused bool) identifierWToBCase {
		b := wtobTestAnswer(1, 201, issue+`,"write_recipients":`+recipients+"}\n", nil)
		b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": {event}}, nil)
		predicted := wtobPredictEvents(wtobPredictedEventOf("issue.created"))
		predicted.Known = !refused
		fixture := identifierWToBFixture{Predicted: map[string]identifierWToBPrediction{"setup": predicted}}
		if refused {
			fixture.InterestReadsFailed = map[string]bool{"setup": true}
		}
		c := wtobTestCase(create, w, b, fixture)
		c.Answer = "setup"
		return c
	}
	unknown := `{"known":false,"items":[],"event_ids":[2]}`
	recorded := build(unknown, true)
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-recorded-unknown-audience", recorded, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"known-false-on-a-stack-whose-envoy-answers", build(unknown, false), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		{"an-item-in-the-value", build(`{"known":false,"items":[{"kind":"session","id":"ses-x","state":"subscribed"}],"event_ids":[2]}`, true), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		{"event-ids-other-than-the-window's", build(`{"known":false,"items":[],"event_ids":[3]}`, true), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		{"known-true-on-the-refused-stack", build(`{"known":true,"items":[],"event_ids":[2]}`, true), wtobShapeObject, wtobWB1Answer, wtobTestFails},
	})
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB1Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	t.Run("only-wb-1-admits-it", func(t *testing.T) {
		c := recorded
		wtobTestClassify(t, &c, wtobShapeObject)
		if _, _, err := wtobContractWant(&c, wtobCensus10Patterns); err == nil || errors.Is(err, errWtobGap) {
			t.Fatalf("the census-10 patterns alone must not hold the value, got %v", err)
		}
	})
	retry := wtobTestUnkeyed(http.MethodPost, "/api/v1/messages/{id}/deliveries", "/api/v1/messages/m-1/deliveries").with(func(r *wtobTestRequest) {
		r.cred, r.body = credPersonCookie, `{"delivery":"aside"}`
	})
	const session = "r4-d04-seed-clean"
	receipt := r4TableRow{Key: "id=8", Columns: map[string]any{"operation": "added", "after": map[string]any{
		"id": json.Number("8"), "type": "message.delivery", "issue_key": "IDRF-1", "notify": false,
		"payload":                map[string]any{"message_id": "m-1", "attempt": json.Number("2"), "target": "session:" + session},
		"published_destinations": []any{wtobTestSubjectKey},
	}}}
	delivery := r4TableRow{Key: "message_id=m-1,attempt=2", Columns: map[string]any{"operation": "added", "after": map[string]any{
		"message_id": "m-1", "attempt": json.Number("2"), "state": "failed", "delivery": "aside", "session_id": session,
	}}}
	retryValue := func(attempt int) string {
		return fmt.Sprintf(`{"known":false,"items":[{"kind":"session","id":%q,"state":"attempted","attempts":[{"item_id":"m-1","target":"session:%s","session_id":%q,"state":"failed","kept":false,"attempt":%d,"delivery":"aside"}]}],"event_ids":[8]}`, session, session, session, attempt)
	}
	// buildRetry is the retry answering recipients: the case predicts its one attempt, failed in mode
	// aside as the stub's 503 makes it, and the receipt, unknown on the refused stack.
	buildRetry := func(recipients string, refused bool) identifierWToBCase {
		w := wtobTestAnswer(0, 201, `{"id":"m-1"}`+"\n", nil)
		w.RequestEffects = wtobTestDelta(0, nil, nil)
		b := wtobTestAnswer(1, 201, `{"id":"m-1","write_recipients":`+recipients+"}\n", nil)
		b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": {receipt}, "message_deliveries": {delivery}}, nil)
		id := session
		predicted := wtobPredictEvents(wtobPredictedEventOf("message.delivery"))
		predicted.Known = !refused
		predicted.Items = []expectedRecipientItem{{Kind: "session", ID: session, State: "attempted", Attempts: []expectedRecipientAttempt{{
			ItemID: "m-1", Target: "session:" + session, SessionID: &id, State: "failed", Delivery: "aside", Attempt: 2,
		}}}}
		fixture := identifierWToBFixture{Predicted: map[string]identifierWToBPrediction{"send_retry": predicted}}
		if refused {
			fixture.InterestReadsFailed = map[string]bool{"send_retry": true}
		}
		c := wtobTestCase(retry, w, b, fixture)
		c.Answer = "send_retry"
		return c
	}
	t.Run("send-retry", func(t *testing.T) {
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"the-window's-attempt", buildRetry(retryValue(2), true), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"another-attempt-than-the-window's-row", buildRetry(retryValue(3), true), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"on-a-stack-whose-interest-reads-pass", buildRetry(retryValue(2), false), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		})
	})
}

// wtobV3TestWB1HeldRoleAttempt holds WB-1's routed session then the held role's attempt to the
// setup comment of r4/client-refusal-log/named-consumers as the pairing census at eff2cf14 recorded
// it (run 20261221T110306Z-eff2cf14f2d7-37ce): the issue's creator routed, then the handover role's
// attempt to the holder the case seeded, pending and not kept. The role and holder come from the
// case's RoleRoutes, which the case builds from the variables its request and stand-ins use.
func wtobV3TestWB1HeldRoleAttempt(t *testing.T) {
	const role, holder = "r4-d31-handover-role", "r4-d31-target"
	comment := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues/{key}/comments", "/api/v1/issues/K-1/comments").with(func(r *wtobTestRequest) {
		r.cred, r.body = credPersonCookie, `{"body":"d31 comment handover","delivery":"aside","mentions":[{"target":"role:`+role+`"}]}`
	})
	const body = `{"id":"c-1","issue_key":"K-1"`
	session := func(id string) *string { return &id }
	routed := expectedRecipientItem{Kind: "session", ID: "ses-creator", State: "routed"}
	type held struct {
		role, session, state string
		kept                 bool
		attempts             int
	}
	recordedHeld := held{role: role, session: holder, state: "pending", attempts: 1}
	item := func(h held) expectedRecipientItem {
		var attempts []expectedRecipientAttempt
		for i := range h.attempts {
			attempts = append(attempts, expectedRecipientAttempt{ItemID: "c-1", Target: "role:" + h.role, SessionID: session(h.session), State: h.state, Kept: h.kept, Attempt: int64(i + 1), Delivery: "aside"})
		}
		return expectedRecipientItem{Kind: "role", ID: h.role, State: "attempted", SessionID: session(h.session), Attempts: attempts}
	}
	value := func(h held, events string) string {
		var attempts []string
		for i := range h.attempts {
			attempts = append(attempts, fmt.Sprintf(`{"item_id":"c-1","target":"role:%s","state":%q,"delivery":"aside","session_id":%q,"kept":%t,"attempt":%d}`, h.role, h.state, h.session, h.kept, i+1))
		}
		return `{"known":true,"items":[{"kind":"session","id":"ses-creator","state":"routed"},{"kind":"role","id":"` + h.role + `","state":"attempted","session_id":"` + h.session +
			`","attempts":[` + strings.Join(attempts, ",") + `]}],"event_ids":` + events + `}`
	}
	// answered is the case whose fixture predicts the recorded attempt from the case's inputs while
	// B answers h with events.
	answered := func(h held, events string, route identifierWToBRoleRoute) identifierWToBCase {
		fixture := identifierWToBFixture{
			AnswerRecipients: map[string]expectedWriteRecipients{"setup:handover_comment": {Known: true, EventIDs: []int64{9}, Items: []expectedRecipientItem{routed, item(recordedHeld)}}},
			RoleRoutes:       map[string]identifierWToBRoleRoute{"setup:handover_comment": route},
		}
		c := wtobTestCase(comment, wtobTestAnswer(0, 201, body+"}\n", nil), wtobTestAnswer(1, 201, body+`,"write_recipients":`+value(h, events)+"}\n", nil), fixture)
		c.Answer = "setup:handover_comment"
		return c
	}
	build := func(h held, route identifierWToBRoleRoute) identifierWToBCase {
		fixture := identifierWToBFixture{
			AnswerRecipients: map[string]expectedWriteRecipients{"setup:handover_comment": {Known: true, EventIDs: []int64{9}, Items: []expectedRecipientItem{routed, item(h)}}},
			RoleRoutes:       map[string]identifierWToBRoleRoute{"setup:handover_comment": route},
		}
		c := wtobTestCase(comment, wtobTestAnswer(0, 201, body+"}\n", nil), wtobTestAnswer(1, 201, body+`,"write_recipients":`+value(h, "[9]")+"}\n", nil), fixture)
		c.Answer = "setup:handover_comment"
		return c
	}
	route := identifierWToBRoleRoute{Issue: "K-1", Role: role, Claim: wtobRoleClaimed, Holder: holder}
	with := func(edit func(*held)) held {
		h := recordedHeld
		edit(&h)
		return h
	}
	otherRoute := route
	otherRoute.Role = "r4-d31-other-role"
	unclaimed := route
	unclaimed.Claim, unclaimed.Holder = wtobRoleUnclaimed, ""
	recorded := build(recordedHeld, route)
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-recorded-held-role-attempt", recorded, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"the-case's-role-changed", build(recordedHeld, otherRoute), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"another-role", build(with(func(h *held) { h.role = "r4-d31-other-role" }), route), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"another-session", build(with(func(h *held) { h.session = "ses-other" }), route), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"a-second-attempt", build(with(func(h *held) { h.attempts = 2 }), route), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"kept", build(with(func(h *held) { h.kept = true }), route), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"another-state", build(with(func(h *held) { h.state = "sent" }), route), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"no-claim-seeded", build(recordedHeld, unclaimed), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		// The values B's rows hold at the end of the window, after the mention's send: the attempt
		// queued and kept, and the send's comment.delivery event beside the comment's.
		{"the-rows'-queued-attempt", answered(with(func(h *held) { h.state, h.kept = "queued", true }), "[9]", route), wtobShapeObject, wtobWB1Answer, wtobTestFails},
		{"the-rows'-delivery-event", answered(recordedHeld, "[9,10]", route), wtobShapeObject, wtobWB1Answer, wtobTestFails},
	})
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB1Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
}

// wtobV3TestWB1PlannedAttempts holds WB-1's planned attempts to the retry of the stranded message
// of r4/delivery-title/receipt/all-producers/ordinary as the pairing census at eff2cf14 recorded it
// (run 20261221T110310Z-eff2cf14f2d7-1b26): the case staged attempt 1 pending in mode btw, and its
// retry in mode aside, which the session advertises, superseded it as failed and the listener kept
// attempt 2, queued. The plan comes from the modes and capabilities the case sends and registers.
func wtobV3TestWB1PlannedAttempts(t *testing.T) {
	const session = "r4-p05-rcp-ordinary"
	retry := wtobTestUnkeyed(http.MethodPost, "/api/v1/messages/{id}/deliveries", "/api/v1/messages/m-1/deliveries").with(func(r *wtobTestRequest) {
		r.cred, r.body = credPersonCookie, `{"delivery":"aside"}`
	})
	const body = `{"id":"m-1"`
	type attempt struct {
		n               int64
		delivery, state string
		kept            bool
	}
	recordedAttempts := []attempt{{1, "btw", "failed", false}, {2, "aside", "queued", true}}
	item := func(as []attempt) expectedRecipientItem {
		var attempts []expectedRecipientAttempt
		for _, a := range as {
			id := session
			attempts = append(attempts, expectedRecipientAttempt{ItemID: "m-1", Target: "session:" + session, SessionID: &id, State: a.state, Kept: a.kept, Attempt: a.n, Delivery: a.delivery})
		}
		return expectedRecipientItem{Kind: "session", ID: session, State: "attempted", Attempts: attempts}
	}
	value := func(as []attempt) string {
		var attempts []string
		for _, a := range as {
			attempts = append(attempts, fmt.Sprintf(`{"item_id":"m-1","target":"session:%s","session_id":%q,"state":%q,"kept":%t,"attempt":%d,"delivery":%q}`, session, session, a.state, a.kept, a.n, a.delivery))
		}
		return `{"known":true,"items":[{"kind":"session","id":"` + session + `","state":"attempted","attempts":[` + strings.Join(attempts, ",") + `]}],"event_ids":[11,12]}`
	}
	recordedPlan := []identifierWToBPlannedAttempt{{Attempt: 1, Delivery: "btw", State: "failed"}, {Attempt: 2, Delivery: "aside", State: "queued", Kept: true}}
	build := func(as []attempt, plan []identifierWToBPlannedAttempt) identifierWToBCase {
		fixture := identifierWToBFixture{
			AnswerRecipients: map[string]expectedWriteRecipients{"retry": {Known: true, EventIDs: []int64{11, 12}, Items: []expectedRecipientItem{item(as)}}},
		}
		if plan != nil {
			fixture.AttemptPlans = map[string][]identifierWToBPlannedAttempt{"retry": plan}
		}
		c := wtobTestCase(retry, wtobTestAnswer(0, 201, body+"}\n", nil), wtobTestAnswer(1, 201, body+`,"write_recipients":`+value(as)+"}\n", nil), fixture)
		c.Answer = "retry"
		return c
	}
	with := func(edit func([]attempt) []attempt) []attempt {
		return edit(slices.Clone(recordedAttempts))
	}
	steerPlan := slices.Clone(recordedPlan)
	steerPlan[1] = identifierWToBPlannedAttempt{Attempt: 2, Delivery: "steer", State: "failed"}
	recorded := build(recordedAttempts, recordedPlan)
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-recorded-planned-attempts", recorded, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"the-case's-retry-mode-changed", build(recordedAttempts, steerPlan), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"another-delivery", build(with(func(as []attempt) []attempt { as[1].delivery = "steer"; return as }), recordedPlan), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"another-attempt-number", build(with(func(as []attempt) []attempt { as[1].n = 3; return as }), recordedPlan), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"one-attempt-fewer", build(with(func(as []attempt) []attempt { return as[1:] }), recordedPlan), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"a-third-attempt", build(with(func(as []attempt) []attempt { return append(as, attempt{3, "aside", "queued", true}) }), recordedPlan), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"the-order-swapped", build(with(func(as []attempt) []attempt { return []attempt{as[1], as[0]} }), recordedPlan), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"another-state", build(with(func(as []attempt) []attempt { as[1].state, as[1].kept = "sent", false; return as }), recordedPlan), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"kept-where-not-predicted", build(with(func(as []attempt) []attempt { as[0].kept = true; return as }), recordedPlan), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"no-plan", build(recordedAttempts, nil), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
	})
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB1Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	t.Run("only-wb-1-admits-it", func(t *testing.T) {
		c := recorded
		wtobTestClassify(t, &c, wtobShapeObject)
		if _, _, err := wtobContractWant(&c, wtobCensus10Patterns); err == nil || errors.Is(err, errWtobGap) {
			t.Fatalf("the census-10 patterns alone must not hold the value, got %v", err)
		}
	})
}

// wtobV3TestWB1PendingRetry holds WB-1's planned attempts to a message Retry whose attempt B's relay
// still tries, as the retry answers of r4/listener-reason/recognized-prefixes-and-opaque recorded it
// at 7617cf1f (run 20261223T211541Z-7617cf1f8ca5-dbae): the Retry appended no event, so B's answer
// names nobody. The plan is the case's: attempt 2 pending, which its 503 reason makes B retry.
func wtobV3TestWB1PendingRetry(t *testing.T) {
	retry := wtobTestUnkeyed(http.MethodPost, "/api/v1/messages/{id}/deliveries", "/api/v1/messages/m-1/deliveries").with(func(r *wtobTestRequest) {
		r.cred, r.body = credPersonCookie, `{"delivery":"aside"}`
	})
	create := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues/{key}/messages", "/api/v1/issues/K-1/messages").with(func(r *wtobTestRequest) {
		r.cred, r.body = credPersonCookie, `{"body":"b","target":"session:s","delivery":"aside"}`
	})
	const body = `{"message_id":"m-1","attempt":2,"delivery":"aside","state":"pending","error":null`
	pending := []identifierWToBPlannedAttempt{{Attempt: 2, Delivery: "aside", State: "pending"}}
	build := func(req wtobTestRequest, plan []identifierWToBPlannedAttempt, value string, predicted expectedWriteRecipients) identifierWToBCase {
		fixture := identifierWToBFixture{AnswerRecipients: map[string]expectedWriteRecipients{"retry": predicted}}
		if plan != nil {
			fixture.AttemptPlans = map[string][]identifierWToBPlannedAttempt{"retry": plan}
		}
		c := wtobTestCase(req, wtobTestAnswer(0, 201, body+"}\n", nil), wtobTestAnswer(1, 201, body+`,"write_recipients":`+value+"}\n", nil), fixture)
		c.Answer = "retry"
		return c
	}
	const nobody = `{"known":true,"items":[],"event_ids":[]}`
	recorded := build(retry, pending, nobody, expectedWriteRecipients{Known: true})
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-recorded-pending-retry", recorded, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"a-plan-whose-attempt-settles", build(retry, []identifierWToBPlannedAttempt{{Attempt: 2, Delivery: "aside", State: "failed"}}, nobody, expectedWriteRecipients{Known: true}),
			wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"a-message-create-naming-nobody", build(create, pending, nobody, expectedWriteRecipients{Known: true}), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
		{"an-event-of-the-retry", build(retry, pending, `{"known":true,"items":[],"event_ids":[12]}`, expectedWriteRecipients{Known: true, EventIDs: []int64{12}}),
			wtobShapeObject, wtobWB1Answer, wtobTestRefused},
	})
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB1Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
}

func wtobV3TestWB9d(t *testing.T) {
	const path = "/api/v1/me/agreements"
	vary := []string{"Accept-Encoding", "Dispatch-Trees"}
	index := []string{`</api/v2>; rel="successor-version"`}
	read := wtobTestUnkeyed(http.MethodGet, path, path).with(func(r *wtobTestRequest) { r.query, r.cred = "session=ses-a", credPersonalPerson })
	noRoute := func(p string) identifierObservedAnswer {
		return wtobTestAnswer(0, 404, `{"code":"NOT_FOUND","error":"no route for GET `+p+`","hint":"GET /api/v1 lists every route"}`+"\n", wtobTestHeaders("Link", index))
	}
	b := func(status int, body string, headers ...any) identifierObservedAnswer {
		return wtobTestAnswer(1, status, body+"\n", wtobTestHeaders(append([]any{"Vary", vary, "Link", index}, headers...)...))
	}
	refusal := `{"code":"ACTOR_SESSION_MISMATCH","error":"` + wtobSessionParamText + `"}`
	limited := read.with(func(r *wtobTestRequest) { r.query = "session=ses-a&limit=10" })
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"empty-page", wtobTestCase(read, noRoute(path), b(200, wtobWB9dEmptyPage), identifierWToBFixture{}), wtobShapeNone, wtobWB9dAnswer, wtobTestPasses},
		{"session-mismatch", wtobTestCase(read, noRoute(path), b(403, refusal), identifierWToBFixture{}), wtobShapeNone, wtobWB9dAnswer, wtobTestPasses},
		{"a-page-with-a-row", wtobTestCase(read, noRoute(path), b(200, `{"rows":[{"ask_id":"a-1"}],"total":1,"limit":50,"offset":0}`), identifierWToBFixture{}), wtobShapeNone, wtobWB9dAnswer, wtobTestFails},
		{"another-limit", wtobTestCase(read, noRoute(path), b(200, `{"rows":[],"total":0,"limit":100,"offset":0}`), identifierWToBFixture{}), wtobShapeNone, wtobWB9dAnswer, wtobTestFails},
		{"another-refusal-text", wtobTestCase(read, noRoute(path), b(403, `{"code":"ACTOR_SESSION_MISMATCH","error":"x"}`), identifierWToBFixture{}), wtobShapeNone, wtobWB9dAnswer, wtobTestFails},
		{"no-vary-on-b", wtobTestCase(read, noRoute(path), wtobTestAnswer(1, 200, wtobWB9dEmptyPage+"\n", wtobTestHeaders("Link", index)), identifierWToBFixture{}), wtobShapeNone, wtobWB9dAnswer, wtobTestFails},
		{"a-request-naming-a-limit", wtobTestCase(limited, noRoute(path), b(200, `{"rows":[],"total":0,"limit":10,"offset":0}`), identifierWToBFixture{}), wtobShapeNone, wtobWB9dAnswer, wtobTestNoRule},
		{"a-500", wtobTestCase(read, noRoute(path), b(500, `{"code":"INTERNAL","error":"x"}`), identifierWToBFixture{}), wtobShapeNone, wtobWB9dAnswer, wtobTestNoRule},
		{"w-not-the-router", wtobTestCase(read, noRoute("/api/v1/me/other"), b(200, wtobWB9dEmptyPage), identifierWToBFixture{}), wtobShapeNone, wtobWB9dAnswer, wtobTestNoRule},
	})

	t.Run("broker-proof", func(t *testing.T) {
		takeOuts := func(c *identifierWToBCase, out *identifierWToBRules) error {
			var rules identifierWToBRules
			err := wtobWB9dAnswer(c, &rules)
			out.TakeOuts = append(out.TakeOuts, rules.TakeOuts...)
			return err
		}
		broker := read.with(func(r *wtobTestRequest) { r.cred = credBrokerPerson })
		build := func(htu string, introspections int) identifierWToBCase {
			c := wtobTestCase(broker, noRoute(path), b(200, wtobWB9dEmptyPage), identifierWToBFixture{})
			var calls []map[string]any
			for range introspections {
				calls = append(calls, identifierProbeCall(http.MethodPost, "/v1/oauth/introspect", http.StatusOK, &identifierCapturedRequest{Host: "broker", EscapedPath: "/v1/oauth/introspect", RequestURI: "/v1/oauth/introspect", Header: map[string]any{}}))
			}
			c.W.RequestEffects = wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"dpop_proofs": {}}, map[string][]map[string]any{"broker-introspection": {}}, nil)
			c.B.RequestEffects = wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"dpop_proofs": {wtobFxRow("jti=1", "added", nil, map[string]any{"jti": "1", "htu": htu})}},
				map[string][]map[string]any{"broker-introspection": calls}, nil)
			return c
		}
		own := "http://127.0.0.1:9" + path
		wtobFxExpect(t, "the request's own proof and introspection", true, wtobFxEffects(compareWToB, build(own, 1), takeOuts))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, build(own, 1), takeOuts))
		wtobFxExpect(t, "a proof of another path", false, wtobFxEffects(compareWToB, build("http://127.0.0.1:9/api/v1/me/asks/by-session", 1), takeOuts))
		wtobFxExpect(t, "two introspections", false, wtobFxEffects(compareWToB, build(own, 2), takeOuts))
	})
}

func wtobV3TestWB24(t *testing.T) {
	call := func(agent string, version []any, query string, extra ...string) map[string]any {
		headers := wtobFxHeaders(append([]string{"Accept", "application/vnd.github+json", "User-Agent", agent}, extra...)...)
		if version != nil {
			headers["X-Github-Api-Version"] = version
		}
		uri := "/app/installations"
		if query != "" {
			uri += "?" + query
		}
		return map[string]any{"method": http.MethodGet, "escaped_path": "/app/installations", "path": "/app/installations", "headers": headers,
			"raw_query": []byte(query), "request_uri": []byte(uri), "status": json.Number("200")}
	}
	recordedVersion := []any{wtobWB24APIVersion}
	build := func(w, b map[string]any) identifierWToBCase {
		wd := wtobFxDelta(wtobFxLWin, nil, map[string][]map[string]any{"github": {w}}, nil)
		bd := wtobFxDelta(wtobFxRWin, nil, map[string][]map[string]any{"github": {b}}, nil)
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/ci-refusal/webhook/data-refusal", Answer: "window:drive",
			W: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, wd, nil), B: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, bd, nil)}
	}
	w := call(wtobWB24AgentW, nil, "per_page=100&page=1")
	recorded := build(w, call(wtobWB24AgentB, recordedVersion, "page=1&per_page=100"))
	wtobFxExpect(t, "go-github's headers and a name-ordered page query", true, wtobFxEffects(compareWToB, recorded, wtobWB24Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB24Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	wtobFxExpect(t, "a call with no query", true, wtobFxEffects(compareWToB, build(call(wtobWB24AgentW, nil, ""), call(wtobWB24AgentB, recordedVersion, "")), wtobWB24Answer))
	listing := build(call(wtobWB24AgentW, nil, "name=spec-report&per_page=100&page=1"), call(wtobWB24AgentB, recordedVersion, "name=spec-report&page=1&per_page=100"))
	wtobFxExpect(t, "a filter member before the page members", true, wtobFxEffects(compareWToB, listing, wtobWB24Answer))
	for name, b := range map[string]map[string]any{
		"another go-github release":        call("go-github/v94.0.0", recordedVersion, "page=1&per_page=100"),
		"no API version header on B":       call(wtobWB24AgentB, nil, "page=1&per_page=100"),
		"another API version":              call(wtobWB24AgentB, []any{"2026-03-10"}, "page=1&per_page=100"),
		"another page on B":                call(wtobWB24AgentB, recordedVersion, "page=2&per_page=100"),
		"an extra query member on B":       call(wtobWB24AgentB, recordedVersion, "extra=1&page=1&per_page=100"),
		"B's members in no order of names": call(wtobWB24AgentB, recordedVersion, "per_page=100&page=1&x=1"),
		"another header on B":              call(wtobWB24AgentB, recordedVersion, "page=1&per_page=100", "Accept-Encoding", "gzip"),
	} {
		wtobFxExpect(t, name, false, wtobFxEffects(compareWToB, build(w, b), wtobWB24Answer))
	}

	const wireKey = "between GET /app/installations?page=1&per_page=100"
	wireRow := func(agent string, version []any, target string, extra ...string) r4TableRow {
		headers := wtobFxHeaders(append([]string{"Accept", "application/vnd.github+json", "User-Agent", agent}, extra...)...)
		if version != nil {
			headers["X-Github-Api-Version"] = version
		}
		return r4TableRow{Key: wireKey, Columns: map[string]any{
			"method": http.MethodGet, "target": target, "headers": headers, "request": "", "status": float64(http.StatusOK)}}
	}
	wire := func(w, b r4TableRow) identifierWToBObservationCase {
		return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/github/workflow/all-failures/404-check-response",
			W: r4Observation{Tables: map[string][]r4TableRow{"github_wire": {w}}}, B: r4Observation{Tables: map[string][]r4TableRow{"github_wire": {b}}}}
	}
	noRule := func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
	wWire := wireRow(wtobWB24AgentW, nil, "/app/installations?per_page=100&page=1")
	stood := wire(wWire, wireRow(wtobWB24AgentB, recordedVersion, "/app/installations?page=1&per_page=100"))
	wtobFxExpect(t, "github_wire: go-github's headers and a name-ordered target", true, wtobFxR4(compareWToB, stood, wtobWB24Observation))
	wtobFxExpect(t, "github_wire: the same rules in B-to-H", false, wtobFxR4(compareBToH, stood, wtobWB24Observation))
	wtobFxExpect(t, "github_wire: no rule", false, wtobFxR4(compareWToB, stood, noRule))
	for name, b := range map[string]r4TableRow{
		"github_wire: another go-github release":        wireRow("go-github/v94.0.0", recordedVersion, "/app/installations?page=1&per_page=100"),
		"github_wire: no API version header on B":       wireRow(wtobWB24AgentB, nil, "/app/installations?page=1&per_page=100"),
		"github_wire: another page on B":                wireRow(wtobWB24AgentB, recordedVersion, "/app/installations?page=2&per_page=100"),
		"github_wire: an extra query member on B":       wireRow(wtobWB24AgentB, recordedVersion, "/app/installations?extra=1&page=1&per_page=100"),
		"github_wire: B's members in no order of names": wireRow(wtobWB24AgentB, recordedVersion, "/app/installations?per_page=100&page=1&x=1"),
		"github_wire: another path on B":                wireRow(wtobWB24AgentB, recordedVersion, "/app/installation?page=1&per_page=100"),
		"github_wire: another header on B":              wireRow(wtobWB24AgentB, recordedVersion, "/app/installations?page=1&per_page=100", "Accept-Encoding", "gzip"),
	} {
		wtobFxExpect(t, name, false, wtobFxR4(compareWToB, wire(wWire, b), wtobWB24Observation))
	}
}

func wtobV3TestWB25(t *testing.T) {
	const stream = "access|comment_create"
	line := func(msg string, attrs ...string) r4LogEntry {
		return wtobFxLogLine("INFO", msg, append([]string{"method", "POST", "status", "201", "roster_wait_ms", "0"}, attrs...)...)
	}
	build := func(w, b r4LogEntry) identifierWToBObservationCase {
		return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/delivery-title/resolve-error/lf",
			W: r4Observation{Logs: map[string][]r4LogEntry{stream: {w}}}, B: r4Observation{Logs: map[string][]r4LogEntry{stream: {b}}}}
	}
	recorded := build(line(identifierAccessLogMessage), line(identifierAccessLogMessage, "github_calls", "0"))
	wtobFxExpect(t, "github_calls=0 on B's access line", true, wtobFxR4(compareWToB, recorded, wtobWB25Observation))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB25Observation))
	wtobFxExpect(t, "a nonzero count", false, wtobFxR4(compareWToB, build(line(identifierAccessLogMessage), line(identifierAccessLogMessage, "github_calls", "3")), wtobWB25Observation))
	wtobFxExpect(t, "another attribute that differs", false, wtobFxR4(compareWToB,
		build(line(identifierAccessLogMessage), line(identifierAccessLogMessage, "github_calls", "0", "status", "500")), wtobWB25Observation))
	wtobFxExpect(t, "the attribute on a line that is no access line", false, wtobFxR4(compareWToB, build(line("dispatch: other"), line("dispatch: other", "github_calls", "0")), wtobWB25Observation))
}

func wtobV3TestWB26(t *testing.T) {
	const at = "2026-12-20T19:52:54.932754+00:00"
	source := func(lastSync any, extra map[string]any) map[string]any {
		out := map[string]any{"project_key": "R4AT", "id": json.Number("1"), "last_sync_at": lastSync, "last_error": nil}
		maps.Copy(out, extra)
		return out
	}
	build := func(bBefore, bAfter map[string]any) identifierWToBCase {
		w := wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"architecture_sources": {wtobFxRow("project_key=R4AT,id=1", "changed", source(nil, nil), source(at, nil))}}, nil, nil)
		b := wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"architecture_sources": {wtobFxRow("project_key=R4AT,id=1", "changed", bBefore, bAfter)}}, nil, nil)
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/architecture-title/api-tree", Answer: "sync-1",
			W: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, w, nil), B: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, b, nil)}
	}
	recorded := build(source(nil, map[string]any{"succeeded_at": nil}), source(at, map[string]any{"succeeded_at": at}))
	wtobFxExpect(t, "null before the first sync and last_sync_at after it", true, wtobFxEffects(compareWToB, recorded, wtobWB26Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB26Answer))
	wtobFxExpect(t, "a succeeded_at that is not the image's last_sync_at", false, wtobFxEffects(compareWToB,
		build(source(nil, map[string]any{"succeeded_at": nil}), source(at, map[string]any{"succeeded_at": "2026-12-20T18:00:00+00:00"})), wtobWB26Answer))
	wtobFxExpect(t, "another column on B", false, wtobFxEffects(compareWToB,
		build(source(nil, map[string]any{"succeeded_at": nil}), source(at, map[string]any{"succeeded_at": at, "read_after": at})), wtobWB26Answer))
	observe := func(succeeded any) identifierWToBObservationCase {
		return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/architecture-title/api-tree",
			W: r4Observation{Tables: map[string][]r4TableRow{"architecture_sources": {{Key: "project_key=R4AT,id=1", Columns: source(at, nil)}}}},
			B: r4Observation{Tables: map[string][]r4TableRow{"architecture_sources": {{Key: "project_key=R4AT,id=1", Columns: source(at, map[string]any{"succeeded_at": succeeded})}}}}}
	}
	wtobFxExpect(t, "an observation's own row", true, wtobFxR4(compareWToB, observe(at), wtobWB26Observation))
	wtobFxExpect(t, "an observation's row whose succeeded_at is another time", false, wtobFxR4(compareWToB, observe("2026-12-20T18:00:00+00:00"), wtobWB26Observation))
}

// wtobV3RankCase is a window that created project IDRF on each side: its project_rank_orders row,
// W's rank order null and B's bOrder, B's revision row at revision, and each side's project.created
// event, B's carrying rank_revision bRank where it is not nil.
func wtobV3RankCase(bOrder any, revision int64, revisionProject string, eventType string, bRank any) identifierWToBCase {
	order := func(v any) r4TableRow {
		return wtobFxRow("project_key=IDRF", "added", nil, map[string]any{"project_key": "IDRF", "rank_order": v})
	}
	event := func(rank any) r4TableRow {
		payload := map[string]any{"key": "IDRF", "name": "Identifier refusals"}
		if rank != nil {
			payload["rank_revision"] = rank
		}
		return wtobFxRow("id=2", "added", nil, map[string]any{"id": json.Number("2"), "type": eventType, "payload": payload})
	}
	w := wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"project_rank_orders": {order(nil)}, "events": {event(nil)}}, nil, nil)
	bTables := map[string][]r4TableRow{"project_rank_orders": {order(bOrder)}, "events": {event(bRank)}}
	if revision > 0 {
		bTables["delivery_rank_project_revisions"] = []r4TableRow{wtobFxRow("project_key="+revisionProject, "added", nil,
			map[string]any{"project_key": revisionProject, "revision": wtobFxNum(revision)})}
	}
	b := wtobFxDelta(wtobFxRWin, bTables, nil, nil)
	return identifierWToBCase{Mode: compareWToB, CaseID: "r4/architecture-title/reference-head", Answer: "window:reference-issue",
		W: wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, w, nil), B: wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, b, nil)}
}

func wtobV3TestWB27(t *testing.T) {
	recorded := wtobV3RankCase(wtobWB27RankOrder, 1, "IDRF", "project.created", wtobFxNum(1))
	wtobFxExpect(t, "one board order and its revision row", true, wtobFxEffects(compareWToB, recorded, wtobWB17Answer, wtobWB27Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB17Answer, wtobWB27Answer))
	wtobFxExpect(t, "another rank order", false, wtobFxEffects(compareWToB, wtobV3RankCase("priority_first", 1, "IDRF", "project.created", wtobFxNum(1)), wtobWB17Answer, wtobWB27Answer))
	wtobFxExpect(t, "a revision row at 2", false, wtobFxEffects(compareWToB, wtobV3RankCase(wtobWB27RankOrder, 2, "IDRF", "project.created", wtobFxNum(1)), wtobWB17Answer, wtobWB27Answer))
	wtobFxExpect(t, "a revision row of another project", false, wtobFxEffects(compareWToB, wtobV3RankCase(wtobWB27RankOrder, 1, "OTHER", "project.created", wtobFxNum(1)), wtobWB17Answer, wtobWB27Answer))
	changed := wtobV3RankCase(wtobWB27RankOrder, 1, "IDRF", "project.created", wtobFxNum(1))
	for _, side := range []*identifierRequestEffectDelta{changed.W.RequestEffects, changed.B.RequestEffects} {
		row := side.Tables["project_rank_orders"][0]
		row.Columns = maps.Clone(row.Columns)
		row.Columns["operation"], row.Columns["before"] = "changed", map[string]any{"project_key": "IDRF", "rank_order": nil}
		side.Tables["project_rank_orders"] = []r4TableRow{row}
	}
	wtobFxExpect(t, "a project the window did not create", false, wtobFxEffects(compareWToB, changed, wtobWB17Answer, wtobWB27Answer))
}

// wtobV3Snapshot is a snapshot table of rows, each given column by column in JSON.
func wtobV3Snapshot(rows ...map[string]string) identifierSnapshotTable {
	out := identifierSnapshotTable{Rows: map[string]map[string]json.RawMessage{}}
	for index, row := range rows {
		columns := map[string]json.RawMessage{}
		for column, value := range row {
			columns[column] = json.RawMessage(value)
		}
		out.Rows[strconv.Itoa(index)] = columns
	}
	return out
}

// wtobV3ExpectNamed expects res to fail with a difference that names want.
func wtobV3ExpectNamed(t *testing.T, name, want string, res identifierComparisonResult) {
	t.Helper()
	if res.Equal || !strings.Contains(strings.Join(res.Differences, "\n"), want) {
		t.Errorf("%s: the comparison must fail naming %q: passed=%v %v", name, want, res.Equal, res.Differences)
	}
}

// wtobV3Update is a PATCH /api/v2/projects/{key} as probe 20261221T013434Z-49b414c6e154-73b0
// recorded it: each side's answer is the project and its window moves the project's row from its
// last_seq (wSeq, bSeq) and adds its project.updated, W's carrying rank_order and B's
// rank_revision. W's project_rank_orders row stores wOrder (JSON); B's revision row after the
// window is at revision, none where it is 0, and the window wrote it where written.
type wtobV3Update struct {
	wOrder        string
	bRank         any
	revision      int64
	written       bool
	wSeq, bSeq    int64
	wRankInAnswer string
}

func (u wtobV3Update) build() identifierWToBCase {
	const key = "AR4A46CB66"
	project := func(member string, v any) map[string]any {
		p := map[string]any{"key": key, "name": "Identifier Refusals Seed", "open_asks": wtobFxNum(0), "gated_steps": []any{"spec"}, "proven_sessions": false}
		if member != "" {
			p[member] = v
		}
		return p
	}
	row := func(seq int64) map[string]any {
		return map[string]any{"key": key, "name": "Identifier Refusals Seed", "last_seq": wtobFxNum(seq)}
	}
	side := func(win identifierTimeWindow, seq int64, member string, v any) *identifierRequestEffectDelta {
		event := wtobFxRow("id=3", "added", nil, map[string]any{"id": wtobFxNum(3), "type": "project.updated", "payload": project(member, v)})
		return wtobFxDelta(win, map[string][]r4TableRow{"projects": {wtobFxRow("key="+key, "changed", row(seq), row(seq+1))}, "events": {event}}, nil, nil)
	}
	w, b := side(wtobFxLWin, u.wSeq, "rank_order", "priority_first"), side(wtobFxRWin, u.bSeq, "rank_revision", u.bRank)
	if u.written {
		b.Tables["delivery_rank_project_revisions"] = []r4TableRow{wtobFxRow("project_key="+key, "changed",
			map[string]any{"project_key": key, "revision": wtobFxNum(1)}, map[string]any{"project_key": key, "revision": wtobFxNum(u.revision)})}
	}
	body := func(member string, v any) string {
		text, _ := json.Marshal(project(member, v))
		return string(text) + "\n"
	}
	wRank := u.wRankInAnswer
	if wRank == "" {
		wRank = "priority_first"
	}
	c := identifierWToBCase{Mode: compareWToB, CaseID: "TestIdentifierRefusalsLive/refusal-build/r01-patch-api-v2-projects-key-actor-id/ordinary", Answer: "answer",
		W: wtobFxAnswer(http.MethodPatch, http.StatusOK, body("rank_order", wRank), nil, w, nil), B: wtobFxAnswer(http.MethodPatch, http.StatusOK, body("", nil), nil, b, nil),
		LeftAfter:  map[string]identifierSnapshotTable{"project_rank_orders": wtobV3Snapshot(map[string]string{"project_key": `"` + key + `"`, "rank_order": u.wOrder})},
		RightAfter: map[string]identifierSnapshotTable{"delivery_rank_project_revisions": wtobV3Snapshot()}}
	if u.revision > 0 {
		c.RightAfter["delivery_rank_project_revisions"] = wtobV3Snapshot(map[string]string{"project_key": `"` + key + `"`, "revision": strconv.FormatInt(u.revision, 10)})
	}
	return c
}

// wtobV3Create is a POST /api/v1/projects as the same probe recorded it: both windows add the
// project and its project_rank_orders row, W's null and B's one_board_order, and B's window adds
// the project's revision row at added, none where it is 0; W's answer carries rank_order
// priority_first and B's rank_revision bRank.
func wtobV3Create(bRank any, added int64) identifierWToBCase {
	const key = "APE2437C51"
	project := map[string]any{"key": key, "name": "Created project " + key, "last_seq": wtobFxNum(1)}
	side := func(win identifierTimeWindow, order any) *identifierRequestEffectDelta {
		return wtobFxDelta(win, map[string][]r4TableRow{"projects": {wtobFxRow("key="+key, "added", nil, project)},
			"project_rank_orders": {wtobFxRow("project_key="+key, "added", nil, map[string]any{"project_key": key, "rank_order": order})}}, nil, nil)
	}
	w, b := side(wtobFxLWin, nil), side(wtobFxRWin, wtobWB27RankOrder)
	if added > 0 {
		b.Tables["delivery_rank_project_revisions"] = []r4TableRow{wtobFxRow("project_key="+key, "added", nil, map[string]any{"project_key": key, "revision": wtobFxNum(added)})}
	}
	body := func(member string, v any) string {
		text, _ := json.Marshal(map[string]any{"key": key, "name": "Created project " + key, "open_asks": 0, "gated_steps": []any{}, "proven_sessions": false, member: v})
		return string(text) + "\n"
	}
	return identifierWToBCase{Mode: compareWToB, CaseID: "TestIdentifierRefusalsLive/refusal-build/r01-post-api-v1-projects-actor-id/ordinary", Answer: "answer",
		W: wtobFxAnswer(http.MethodPost, http.StatusCreated, body("rank_order", "priority_first"), nil, w, nil),
		B: wtobFxAnswer(http.MethodPost, http.StatusCreated, body("rank_revision", bRank), nil, b, nil)}
}

func wtobV3TestWB17(t *testing.T) {
	both := []wtobFxBuilder{wtobWB17Answer, wtobWB27Answer}
	wtobFxExpect(t, "project.created's rank_revision 1 bound to its revision row", true,
		wtobFxEffects(compareWToB, wtobV3RankCase(wtobWB27RankOrder, 1, "IDRF", "project.created", wtobFxNum(1)), both...))
	wtobV3ExpectNamed(t, "rank_revision 1 with no revision row in the window", "whose revision row the window did not add",
		wtobFxEffects(compareWToB, wtobV3RankCase(nil, 0, "", "project.created", wtobFxNum(1)), both...))
	wtobV3ExpectNamed(t, "rank_revision 1 on a project.updated whose revision row the window added", "whose revision row the window wrote",
		wtobFxEffects(compareWToB, wtobV3RankCase(wtobWB27RankOrder, 1, "IDRF", "project.updated", wtobFxNum(1)), both...))
	wtobFxExpect(t, "rank_revision 2", false,
		wtobFxEffects(compareWToB, wtobV3RankCase(wtobWB27RankOrder, 1, "IDRF", "project.created", wtobFxNum(2)), both...))
	issue := wtobV3RankCase(wtobWB27RankOrder, 1, "IDRF", "issue.created", wtobFxNum(1))
	wtobV3ExpectNamed(t, "rank_revision 1 on an issue event", "only on a project's own serialization", wtobFxEffects(compareWToB, issue, both...))

	t.Run("project.updated", func(t *testing.T) {
		all := []wtobFxBuilder{wtobWB17Answer, wtobWB34Answer}
		recorded := wtobV3Update{wOrder: "null", bRank: wtobFxNum(1), revision: 1, wSeq: 1, bSeq: 1}
		wtobFxExpect(t, "the recorded PATCH: its answer and its project.updated", true, wtobFxAnswers(compareWToB, recorded.build(), all...))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded.build(), all...))
		for _, tc := range []struct {
			name, want string
			update     func(u *wtobV3Update)
		}{
			{"1 with no revision row", "of a project with no revision row", func(u *wtobV3Update) { u.revision = 0 }},
			{"a row at 2 with 1 in the payload", "whose revision row is at 2", func(u *wtobV3Update) { u.revision = 2 }},
			{"a row changed inside the window", "whose revision row the window wrote", func(u *wtobV3Update) { u.written = true }},
			{"1 on a project B created before its cutover", "B's cutover appended its project.updated", func(u *wtobV3Update) { u.bSeq = 2 }},
			{"W's payload rank_order differing from its row's value", `W's project_rank_orders row of that project stores board_rank_alone`,
				func(u *wtobV3Update) { u.wOrder = `"board_rank_alone"` }},
			{"W's answer rank_order differing from its row's value", `W's rank_order is board_rank_alone`,
				func(u *wtobV3Update) { u.wRankInAnswer = "board_rank_alone" }},
		} {
			u := recorded
			tc.update(&u)
			wtobV3ExpectNamed(t, tc.name, tc.want, wtobFxAnswers(compareWToB, u.build(), all...))
		}
		noSetting := recorded.build()
		noSetting.LeftAfter = nil
		wtobV3ExpectNamed(t, "W's rows with no project_rank_orders", "W's rows hold no project_rank_orders setting", wtobFxAnswers(compareWToB, noSetting, all...))
	})

	t.Run("POST answer", func(t *testing.T) {
		all := []wtobFxBuilder{wtobWB17Answer, wtobWB27Answer, wtobWB34Answer}
		wtobFxExpect(t, "the recorded create: rank_revision 1 bound to the row its window added", true, wtobFxAnswers(compareWToB, wtobV3Create(wtobFxNum(1), 1), all...))
		wtobV3ExpectNamed(t, "1 where the window added no revision row", "whose revision row the window did not add", wtobFxAnswers(compareWToB, wtobV3Create(wtobFxNum(1), 0), all...))
		wtobV3ExpectNamed(t, "1 where the window added the row at 2", "whose revision row the window added at 2", wtobFxAnswers(compareWToB, wtobV3Create(wtobFxNum(1), 2), all...))
		wtobFxExpect(t, "rank_revision 2", false, wtobFxAnswers(compareWToB, wtobV3Create(wtobFxNum(2), 1), all...))
	})

	t.Run("R4 own rows", func(t *testing.T) {
		// observe is an R4 observation whose own events row is eventType, B's carrying rank, with B's
		// revision row after its windows at afterRevision, none where it is 0, and each side's
		// projects row after them at its last_seq.
		observe := func(eventType string, rank any, afterRevision, wSeq, bSeq int64) identifierWToBObservationCase {
			row := func(rank any) r4TableRow {
				payload := map[string]any{"key": "IDRF"}
				if rank != nil {
					payload["rank_revision"] = rank
				}
				return r4TableRow{Key: "id=2", Columns: map[string]any{"id": json.Number("2"), "type": eventType, "payload": payload}}
			}
			projects := func(seq int64) identifierSnapshotTable {
				return wtobV3Snapshot(map[string]string{"key": `"IDRF"`, "last_seq": strconv.FormatInt(seq, 10)})
			}
			c := identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/architecture-title/delivery-live",
				W: r4Observation{Tables: map[string][]r4TableRow{"events": {row(nil)}}}, B: r4Observation{Tables: map[string][]r4TableRow{"events": {row(rank)}}},
				LeftAfter:  map[string]identifierSnapshotTable{"projects": projects(wSeq)},
				RightAfter: map[string]identifierSnapshotTable{"projects": projects(bSeq), "delivery_rank_project_revisions": wtobV3Snapshot()}}
			if afterRevision > 0 {
				c.RightAfter["delivery_rank_project_revisions"] = wtobV3Snapshot(map[string]string{"project_key": `"IDRF"`, "revision": strconv.FormatInt(afterRevision, 10)})
			}
			return c
		}
		wtobFxExpect(t, "a project.created at 1 whose row after the windows is at 1", true, wtobFxR4(compareWToB, observe("project.created", wtobFxNum(1), 1, 1, 1), wtobWB17Observation))
		wtobV3ExpectNamed(t, "a project.created at 1 with no row after the windows", "has no revision row after the case's windows",
			wtobFxR4(compareWToB, observe("project.created", wtobFxNum(1), 0, 1, 1), wtobWB17Observation))
		wtobV3ExpectNamed(t, "a project.created at 1 whose row after the windows is at 2", "revision row is at 2 after the case's windows",
			wtobFxR4(compareWToB, observe("project.created", wtobFxNum(1), 2, 1, 1), wtobWB17Observation))
		wtobFxExpect(t, "a project.updated at 1 bound to its row and W's last_seq", true, wtobFxR4(compareWToB, observe("project.updated", wtobFxNum(1), 1, 2, 2), wtobWB17Observation))
		wtobV3ExpectNamed(t, "a project.updated at 1 with no row", "of a project with no revision row",
			wtobFxR4(compareWToB, observe("project.updated", wtobFxNum(1), 0, 2, 2), wtobWB17Observation))
		wtobV3ExpectNamed(t, "a project.updated at 1 of a project B created before its cutover", "B's cutover appended its project.updated",
			wtobFxR4(compareWToB, observe("project.updated", wtobFxNum(1), 1, 2, 3), wtobWB17Observation))
	})
}

// wtobV3StoredStatusChange is the keyed status change of r4/refusal/structured-exceptions as the
// outputs collect run 20261221T060701Z-8812c7026d56-e426 recorded its setup step: each side's
// window adds its key's request_keys row, whose recovery point holds the answer's issue, and the
// step's request_key_steps row, whose entry holds it, B's issue carrying needs and rank_revision.
type wtobV3StoredStatusChange struct {
	needs, rank any
	// place is the step row's column B's issue is in: entry, as recorded.
	place string
	// op is the operation of B's step row: added, as recorded.
	op string
}

func (s wtobV3StoredStatusChange) build() identifierWToBCase {
	const key = "login=ada@example.test,idempotency_key=r4-d38-status-change-key"
	issue := func(stamped bool) map[string]any {
		out := map[string]any{"key": "IDRF-1", "project": "IDRF", "status": "in_progress", "blocked_by": []any{}}
		if stamped {
			out["needs"], out["rank_revision"] = s.needs, s.rank
		}
		return out
	}
	tables := func(stamped bool, place, op string) map[string][]r4TableRow {
		return map[string][]r4TableRow{
			"request_keys": {wtobFxRow(key, "added", nil, map[string]any{"idempotency_key": "r4-d38-status-change-key",
				"recovery": map[string]any{"events": []any{}, "finished": true, "issue": issue(stamped), "withdrawn": []any{}}})},
			"request_key_steps": {wtobFxRow(key+",id=1", op, nil, map[string]any{"idempotency_key": "r4-d38-status-change-key",
				place: map[string]any{"issue": issue(stamped), "key": "IDRF-1", "status": "in_progress"}})},
		}
	}
	return identifierWToBCase{Mode: compareWToB, CaseID: "r4/refusal/structured-exceptions", Answer: "setup:status-change",
		W: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, wtobFxDelta(wtobFxLWin, tables(false, "entry", "added"), nil, nil), nil),
		B: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, wtobFxDelta(wtobFxRWin, tables(true, s.place, s.op), nil, nil), nil)}
}

func wtobV3TestWB16WB17Stored(t *testing.T) {
	recorded := wtobV3StoredStatusChange{needs: []any{}, rank: wtobFxNum(0), place: "entry", op: "added"}
	both := []wtobFxBuilder{wtobWB16Answer, wtobWB17Answer}
	wtobFxExpect(t, "the recorded rows: needs [] and rank_revision 0 in the recovery point and the step's entry", true,
		wtobFxEffects(compareWToB, recorded.build(), both...))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, recorded.build(), both...))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded.build()))
	wtobV3ExpectNamed(t, "WB-16 alone", "rank_revision", wtobFxEffects(compareWToB, recorded.build(), wtobWB16Answer))
	wtobV3ExpectNamed(t, "WB-17 alone", "needs", wtobFxEffects(compareWToB, recorded.build(), wtobWB17Answer))
	for _, tc := range []struct {
		name, want string
		edit       func(*wtobV3StoredStatusChange)
	}{
		{"needs naming an issue", "B's needs is [IDRF-2], where the entry permits only []", func(s *wtobV3StoredStatusChange) { s.needs = []any{"IDRF-2"} }},
		{"needs null", "B's needs is <nil>, where the entry permits only []", func(s *wtobV3StoredStatusChange) { s.needs = nil }},
		{"rank_revision 2", "B's rank_revision is 2, where the entry permits only 0", func(s *wtobV3StoredStatusChange) { s.rank = wtobFxNum(2) }},
		{"rank_revision 1 on the stored issue", "rank_revision is 1 on an object of an answer that is no project", func(s *wtobV3StoredStatusChange) { s.rank = wtobFxNum(1) }},
		{"the issue in another column of the step row", "].after.moved", func(s *wtobV3StoredStatusChange) { s.place = "moved" }},
		{"a changed step row", "request_key_steps[", func(s *wtobV3StoredStatusChange) { s.op = "changed" }},
	} {
		s := recorded
		tc.edit(&s)
		wtobV3ExpectNamed(t, tc.name, tc.want, wtobFxEffects(compareWToB, s.build(), both...))
	}
}

// wtobV3TestWB4bInFlight holds WB-4b to its state: r4/refusal/structured-exceptions' in-flight
// repeat, as the outputs collect run 20261221T060701Z-8812c7026d56-e426 recorded it, is a 409
// KEY_IN_FLIGHT that the keyed layer writes itself, with Vary as two lines on both sides.
func wtobV3TestWB4bInFlight(t *testing.T) {
	lines, merged := []string{"Accept-Encoding", "Dispatch-Trees"}, []string{"Accept-Encoding, Dispatch-Trees"}
	repeat := wtobTestKeyed(http.MethodPost, "/api/v1/issues/{key}/status-change", "/api/v1/issues/IDRF-1/status-change", "r4-d38-status-change-key").
		with(func(r *wtobTestRequest) { r.replay = wtobReplayBCreated })
	build := func(code string, bVary []string) (identifierWToBCase, identifierWToBRules) {
		answer := func(side int, vary []string) identifierObservedAnswer {
			return wtobTestAnswer(side, http.StatusConflict, `{"code":"`+code+`","error":"the first request is still running"}`+"\n",
				wtobTestHeaders("Vary", vary, "Retry-After", []string{"1"}))
		}
		c := wtobTestCase(repeat, answer(0, lines), answer(1, bVary), identifierWToBFixture{})
		wtobTestClassify(t, &c, wtobShapeRefusal)
		var rules identifierWToBRules
		if err := wtobWB4bAnswer(&c, &rules); err != nil {
			t.Fatalf("builder: %v", err)
		}
		return c, rules
	}
	c, rules := build("KEY_IN_FLIGHT", lines)
	if len(rules.Answer) != 0 {
		t.Fatalf("KEY_IN_FLIGHT is the keyed layer's own refusal, in no state of WB-4b, got %d rules", len(rules.Answer))
	}
	if res := wtobTestCompare(c.W, c.B, rules, compareWToB); !res.Equal {
		t.Fatalf("the recorded in-flight repeat must compare equal: %v", res.Differences)
	}
	c, rules = build("KEY_IN_FLIGHT", merged)
	wtobV3ExpectNamed(t, "an in-flight repeat with Vary merged on B", "Vary", wtobTestCompare(c.W, c.B, rules, compareWToB))
	c, rules = build("CONFLICT", lines)
	wtobV3ExpectNamed(t, "a route's own refusal with Vary as two lines on B", "WB-4b", wtobTestCompare(c.W, c.B, rules, compareWToB))
}

// wtobV3Replay is r4/refusal/structured-exceptions' replay of its keyed status change as the
// outputs collect run 20261221T060701Z-8812c7026d56-e426 recorded it: both sides answer 200 from
// the recovery point, B's issue objects carrying needs and rank_revision (WB-16, WB-17) and its
// answer ending in write_recipients, and B reads the interests of reads.
type wtobV3Replay struct {
	recipients string
	reads      []string
	subjects   []string
	// answered is the recipients the case's setup recorded for the replay, nil for none.
	answered *expectedWriteRecipients
	// bLength, where not "", is B's Content-Length in place of its body's length.
	bLength string
}

const (
	wtobV3ReplayKeyOnly = "notifications.dispatch.issue.IDRF-1.issue.updated"
	wtobV3ReplayProject = "notifications.dispatch.issue.IDRF.IDRF-1.issue.updated"
)

func wtobV3RecordedReplay() wtobV3Replay {
	return wtobV3Replay{
		recipients: `{"known":true,"items":[],"event_ids":[3]}`,
		reads:      []string{wtobV3ReplayKeyOnly, wtobV3ReplayProject},
		subjects:   []string{wtobV3ReplayKeyOnly, wtobV3ReplayProject},
		answered:   &expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{3}},
	}
}

func (r wtobV3Replay) build() identifierWToBCase {
	request := wtobTestKeyed(http.MethodPost, "/api/v1/issues/{key}/status-change", "/api/v1/issues/IDRF-1/status-change", "r4-d38-status-change-key").
		with(func(q *wtobTestRequest) { q.replay, q.origin = wtobReplayRecovered, wtobReplayBCreated })
	issue := func(stamped string) string {
		return `{"key":"IDRF-1","status":"done","blocked_by":[]` + stamped + `}`
	}
	body := func(stamped, tail string) string {
		return `{"issue":` + issue(stamped) + `,"changed":[{"issue":` + issue(stamped) + `}]` + tail + "}\n"
	}
	replayed := []string{"?1"}
	w := wtobTestAnswer(0, http.StatusOK, body("", ""), wtobTestHeaders("Idempotency-Replayed", replayed))
	w.RequestEffects = wtobFxDelta(wtobTestWindows[0], nil, map[string][]map[string]any{"listener": {}}, map[string]int64{"listener_requests": 0})
	b := wtobTestAnswer(1, http.StatusOK, body(`,"needs":[],"rank_revision":0`, `,"write_recipients":`+r.recipients), wtobTestHeaders("Idempotency-Replayed", replayed))
	if r.bLength != "" {
		b.Header.Set("Content-Length", r.bLength)
	}
	reads := make([]map[string]any, len(r.reads))
	for i, subject := range r.reads {
		reads[i] = wtobTestRead(subject)
	}
	b.RequestEffects = wtobFxDelta(wtobTestWindows[1], nil, map[string][]map[string]any{"listener": reads}, map[string]int64{"listener_requests": int64(len(reads))})
	fixture := identifierWToBFixture{EventSubjects: map[int64][]string{3: r.subjects}}
	if r.answered != nil {
		fixture.AnswerRecipients = map[string]expectedWriteRecipients{"window:replay": *r.answered}
	}
	c := wtobTestCase(request, w, b, fixture)
	c.CaseID, c.Answer = "r4/refusal/structured-exceptions", "window:replay"
	return c
}

func wtobV3TestWB6a(t *testing.T) {
	all := []wtobFxBuilder{wtobWB6aAnswer, wtobWB16Answer, wtobWB17Answer}
	recorded := wtobV3RecordedReplay()
	wtobFxExpect(t, "the recorded replay: write_recipients, two interests reads and B's own Content-Length", true,
		wtobFxAnswers(compareWToB, recorded.build(), all...))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded.build(), all...))
	wtobV3ExpectNamed(t, "no WB-6a rule", "write_recipients", wtobFxAnswers(compareWToB, recorded.build(), wtobWB16Answer, wtobWB17Answer))
	for _, tc := range []struct {
		name, want string
		edit       func(*wtobV3Replay)
	}{
		{"another event id", "WB-6a positive contract at $.write_recipients", func(r *wtobV3Replay) { r.recipients = `{"known":true,"items":[],"event_ids":[4]}` }},
		{"a recipient", "WB-6a positive contract at $.write_recipients", func(r *wtobV3Replay) {
			r.recipients = `{"known":true,"items":[{"kind":"session","id":"ses-a","state":"subscribed"}],"event_ids":[3]}`
		}},
		{"an unknown audience", "WB-6a positive contract at $.write_recipients", func(r *wtobV3Replay) { r.recipients = `{"known":false,"items":[],"event_ids":[3]}` }},
		{"no recipients the setup recorded for the replay", "the case's setup must record the replay's recipients", func(r *wtobV3Replay) { r.answered = nil }},
		{"a third read", "listener", func(r *wtobV3Replay) { r.reads = append(r.reads, wtobV3ReplayKeyOnly) }},
		{"one read missing", "B read the interests of 1 of stored event 3's 2 owner subjects", func(r *wtobV3Replay) { r.reads = r.reads[:1] }},
		{"a read for another subject", "B read the interests of 1 of stored event 3's 2 owner subjects", func(r *wtobV3Replay) {
			r.reads = []string{wtobV3ReplayKeyOnly, "notifications.dispatch.issue.IDRF.IDRF-2.issue.updated"}
		}},
		{"an event with the key-only subject alone", "the stored event's owner subjects are", func(r *wtobV3Replay) {
			r.reads, r.subjects = r.reads[:1], r.subjects[:1]
		}},
		{"a Content-Length off by one", "Content-Length", func(r *wtobV3Replay) {
			r.bLength = strconv.Itoa(len(r.build().B.Body) + 1)
		}},
	} {
		r := wtobV3RecordedReplay()
		tc.edit(&r)
		wtobV3ExpectNamed(t, tc.name, tc.want, wtobFxAnswers(compareWToB, r.build(), all...))
	}
}

func wtobV3TestWB18(t *testing.T) {
	t.Run("server_process_rank_lock_order", func(t *testing.T) {
		const instance = "fe0eab53-68f5-43d1-a73e-8b5f1e23b875"
		const stopped = "server_processes registry: the stopped process's row deleted"
		change := func(text string) r4TableRow {
			return wtobFxRow(text, "added", nil, map[string]any{"change": text})
		}
		vectors := wtobFxRow("instance="+instance, "deleted", map[string]any{"instance": instance, "keyword_spec_vectors": wtobFxNum(1)}, nil)
		build := func(op string, order int64, changes ...string) identifierWToBCase {
			var rows []r4TableRow
			for _, text := range changes {
				rows = append(rows, change(text))
			}
			tables := func() map[string][]r4TableRow {
				return map[string][]r4TableRow{identifierProcessChangesTable: rows, "server_process_keyword_spec_vectors": {vectors}}
			}
			image := map[string]any{"instance": instance, "rank_lock_order": wtobFxNum(order)}
			lock := wtobFxRow("instance="+instance, op, image, nil)
			if op == "added" {
				lock = wtobFxRow("instance="+instance, op, nil, image)
			}
			bTables := tables()
			bTables["server_process_rank_lock_order"] = []r4TableRow{lock}
			return identifierWToBCase{Mode: compareWToB, CaseID: "r4/roster/drain", Answer: "drain|v1",
				W: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, wtobFxDelta(wtobFxLWin, tables(), nil, nil), nil),
				B: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, wtobFxDelta(wtobFxRWin, bTables, nil, nil), nil)}
		}
		recorded := build("deleted", 1, stopped)
		wtobFxExpect(t, "the stopped process's row deleted", true, wtobFxEffects(compareWToB, recorded, wtobWB18Answer))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB18Answer))
		wtobFxExpect(t, "another rank lock order", false, wtobFxEffects(compareWToB, build("deleted", 2, stopped), wtobWB18Answer))
		wtobFxExpect(t, "a deleted row with no registry removal", false, wtobFxEffects(compareWToB, build("deleted", 1), wtobWB18Answer))
		wtobFxExpect(t, "an added row whose instance's process row the window deleted", false,
			wtobFxEffects(compareWToB, build("added", 1, "server_processes registry: the launched process's row inserted"), wtobWB18Answer))
	})
	t.Run("server_process_version_forms", func(t *testing.T) {
		// A process B ccd91893 launches registers its version forms in the statement that inserts its
		// registry row (processes/processes.go:600 at B ccd91893), beside its keyword vectors.
		const instance = "6b7c2f0e-2a51-4d7f-9a43-0c1b9d1e5f21"
		const launched = "server_processes registry: the launched process's row inserted"
		build := func(op string, forms int64, extra map[string]any, changes ...string) identifierWToBCase {
			var rows []r4TableRow
			for _, text := range changes {
				rows = append(rows, wtobFxRow(text, "added", nil, map[string]any{"change": text}))
			}
			vectors := wtobFxRow("instance="+instance, "added", nil, map[string]any{"instance": instance, "keyword_spec_vectors": wtobFxNum(1)})
			tables := func() map[string][]r4TableRow {
				return map[string][]r4TableRow{identifierProcessChangesTable: rows, "server_process_keyword_spec_vectors": {vectors}}
			}
			image := map[string]any{"instance": instance, "version_forms": wtobFxNum(forms)}
			maps.Copy(image, extra)
			row := wtobFxRow("instance="+instance, op, nil, image)
			if op == "deleted" {
				row = wtobFxRow("instance="+instance, op, image, nil)
			}
			bTables := tables()
			bTables["server_process_version_forms"] = []r4TableRow{row}
			return identifierWToBCase{Mode: compareWToB, CaseID: "r4/roster/drain", Answer: "drain|v1",
				W: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, wtobFxDelta(wtobFxLWin, tables(), nil, nil), nil),
				B: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, wtobFxDelta(wtobFxRWin, bTables, nil, nil), nil)}
		}
		recorded := build("added", 2, nil, launched)
		wtobFxExpect(t, "the launched process's row", true, wtobFxEffects(compareWToB, recorded, wtobWB18Answer))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB18Answer))
		wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
		for name, tc := range map[string]struct {
			c    identifierWToBCase
			want string
		}{
			"another version forms": {build("added", 1, nil, launched), "server_process_version_forms: a row is not exactly instance and version_forms 2"},
			"another column":        {build("added", 2, map[string]any{"rank_lock_order": wtobFxNum(1)}, launched), "a row is not exactly instance and version_forms 2"},
			"no registry insert":    {build("added", 2, nil), `a row was added in a window whose registry changes hold no "server_processes registry: the launched process's row inserted"`},
			"a deleted row with the launched process's insert": {build("deleted", 2, nil, launched), "server_processes registry: the stopped process's row deleted"},
		} {
			res := wtobFxEffects(compareWToB, tc.c, wtobWB18Answer)
			wtobV3ExpectNamed(t, name, "compat rule", res)
			wtobV3ExpectNamed(t, name, tc.want, res)
		}
	})
	t.Run("artifact_version_counts", func(t *testing.T) {
		const doc = "be0f6f2e-8141-4043-a6b2-0bc50dbae069"
		build := func(artifact string, count int64, op string) identifierWToBCase {
			tables := func() map[string][]r4TableRow {
				return map[string][]r4TableRow{
					"artifacts":         {wtobFxRow("id="+doc, "added", nil, map[string]any{"id": doc, "slug": "spec"})},
					"artifact_versions": {wtobFxRow("id=v1", "added", nil, map[string]any{"id": "v1", "artifact_id": doc, "number": wtobFxNum(1)})},
				}
			}
			bTables := tables()
			image := map[string]any{"artifact_id": artifact, "version_count": wtobFxNum(count)}
			row := wtobFxRow("artifact_id="+artifact, op, nil, image)
			if op == "changed" {
				row = wtobFxRow("artifact_id="+artifact, op, map[string]any{"artifact_id": artifact, "version_count": wtobFxNum(count - 1)}, image)
			}
			bTables["artifact_version_counts"] = []r4TableRow{row}
			return identifierWToBCase{Mode: compareWToB, CaseID: "r4/architecture-title/reference-head", Answer: "window:reference-issue",
				W: wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxLWin, tables(), nil, nil), nil),
				B: wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxRWin, bTables, nil, nil), nil)}
		}
		recorded := build(doc, 1, "added")
		wtobFxExpect(t, "the count of a document the window created", true, wtobFxEffects(compareWToB, recorded, wtobWB18Answer))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB18Answer))
		wtobFxExpect(t, "a count other than the versions added", false, wtobFxEffects(compareWToB, build(doc, 2, "added"), wtobWB18Answer))
		wtobFxExpect(t, "a count of another document", false, wtobFxEffects(compareWToB, build("00000000-0000-4000-8000-000000000001", 1, "added"), wtobWB18Answer))
		wtobFxExpect(t, "a changed count", false, wtobFxEffects(compareWToB, build(doc, 2, "changed"), wtobWB18Answer))
	})
	t.Run("artifact_version_counts/commit", func(t *testing.T) {
		// The second version's commit of r4/outputs/key-paths/control/ordinary as OutputsHarness's
		// collect run at f553142d recorded it: B's count of the document moves from 1 to 2.
		const doc, slug, issue = "06006a67-d51b-4fd9-9289-103169b5bd44", "keyordaa-clean-keyordbb-md", "IDRF-1"
		type commit struct {
			before, after        int64
			bVersions, wVersions int
			stored               int
			op                   string
			extra                map[string]any
			wSlug                string
			noAfter              bool
		}
		recorded := commit{before: 1, after: 2, bVersions: 1, wVersions: 1, stored: 2, op: "changed", wSlug: slug}
		build := func(c commit) identifierWToBCase {
			versions := func(n int) []r4TableRow {
				var rows []r4TableRow
				for i := range n {
					id := fmt.Sprintf("v%d", i+2)
					rows = append(rows, wtobFxRow("id="+id, "added", nil, map[string]any{"id": id, "artifact_id": doc, "number": wtobFxNum(int64(i + 2))}))
				}
				return rows
			}
			image := func(count int64) map[string]any {
				return map[string]any{"artifact_id": doc, "version_count": wtobFxNum(count)}
			}
			after := image(c.after)
			maps.Copy(after, c.extra)
			var row r4TableRow
			switch c.op {
			case "changed":
				row = wtobFxRow("artifact_id="+doc, "changed", image(c.before), after)
			case "deleted":
				row = wtobFxRow("artifact_id="+doc, "deleted", image(c.before), nil)
			}
			snapshot := func(slug string, stored int) map[string]identifierSnapshotTable {
				var rows []map[string]string
				for i := range stored {
					rows = append(rows, map[string]string{"id": fmt.Sprintf(`"v%d"`, i+1), "artifact_id": `"` + doc + `"`})
				}
				return map[string]identifierSnapshotTable{
					"artifacts":         wtobV3Snapshot(map[string]string{"id": `"` + doc + `"`, "issue_key": `"` + issue + `"`, "slug": `"` + slug + `"`}),
					"artifact_versions": wtobV3Snapshot(rows...),
				}
			}
			bTables := map[string][]r4TableRow{"artifact_versions": versions(c.bVersions), "artifact_version_counts": {row}}
			wTables := map[string][]r4TableRow{"artifact_versions": versions(c.wVersions)}
			out := identifierWToBCase{Mode: compareWToB, CaseID: "r4/outputs/key-paths/control/ordinary", Answer: "setup:commit",
				W:         wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxLWin, wTables, nil, nil), nil),
				B:         wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxRWin, bTables, nil, nil), nil),
				LeftAfter: snapshot(c.wSlug, c.stored), RightAfter: snapshot(slug, c.stored)}
			if c.noAfter {
				out.RightAfter = nil
			}
			return out
		}
		with := func(edit func(*commit)) identifierWToBCase {
			c := recorded
			edit(&c)
			return build(c)
		}
		wtobFxExpect(t, "the count the commit's version moved", true, wtobFxEffects(compareWToB, build(recorded), wtobWB18Answer))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, build(recorded), wtobWB18Answer))
		wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, build(recorded)))
		wtobV3ExpectNamed(t, "a count off by one", "a count moved from 1 to 3, where the window added 1 versions",
			wtobFxEffects(compareWToB, with(func(c *commit) { c.after = 3 }), wtobWB18Answer))
		wtobV3ExpectNamed(t, "a changed count with no added version", "a count changed in a window that added no version to its document",
			wtobFxEffects(compareWToB, with(func(c *commit) { c.bVersions, c.wVersions = 0, 0 }), wtobWB18Answer))
		wtobV3ExpectNamed(t, "another column changed", "a changed count changes a column other than version_count",
			wtobFxEffects(compareWToB, with(func(c *commit) { c.extra = map[string]any{"updated_at": "2026-12-21T03:23:41Z"} }), wtobWB18Answer))
		wtobV3ExpectNamed(t, "a deleted row whose document stays", "a deleted count whose document's artifacts row the window did not delete",
			wtobFxEffects(compareWToB, with(func(c *commit) { c.op = "deleted" }), wtobWB18Answer))
		wtobV3ExpectNamed(t, "W adding a different number of versions", "W's window added 2 versions to the document, where B's added 1",
			wtobFxEffects(compareWToB, with(func(c *commit) { c.wVersions = 2 }), wtobWB18Answer))
		wtobV3ExpectNamed(t, "a before row off by one with the delta right", "a count of 3 is not the 2 versions of its document in B's rows after the window",
			wtobFxEffects(compareWToB, with(func(c *commit) { c.before, c.after = 2, 3 }), wtobWB18Answer))
		wtobV3ExpectNamed(t, "no rows after B's window", "B's rows after the window hold no artifact_versions",
			wtobFxEffects(compareWToB, with(func(c *commit) { c.noAfter = true }), wtobWB18Answer))
		wtobV3ExpectNamed(t, "W's document at another slug", "has no document of the same issue and slug in W's rows after the window",
			wtobFxEffects(compareWToB, with(func(c *commit) { c.wSlug = "other-md" }), wtobWB18Answer))
	})
	t.Run("artifact_version_counts/edit", func(t *testing.T) {
		// The edit of refusal-build's r01-post-api-v2-artifacts-id-edits-actor-id as the pairing
		// census's r01-post-3 shard recorded it (run 20261221T110304Z-eff2cf14f2d7-76c1): each build
		// adds version 2 to the document it seeded, and that route's capture reads no artifacts
		// row, so each side's own request names its document.
		const bDoc, wDoc = "1352adb3-a89b-4df6-a8a8-b48bcaf64e93", "548ef052-dfcd-4612-8993-462cf519581c"
		sent := func(pattern, doc string) *identifierSentRequest {
			return &identifierSentRequest{Method: http.MethodPost, Pattern: pattern, Path: strings.Replace(pattern, "{id}", doc, 1)}
		}
		const edits = "/api/v2/artifacts/{id}/edits"
		version := func(doc string) r4TableRow {
			return wtobFxRow("id=v2-"+doc, "added", nil, map[string]any{"id": "v2-" + doc, "artifact_id": doc, "number": wtobFxNum(2)})
		}
		after := func(doc string) map[string]identifierSnapshotTable {
			return map[string]identifierSnapshotTable{"artifact_versions": wtobV3Snapshot(
				map[string]string{"id": `"v1"`, "artifact_id": `"` + doc + `"`}, map[string]string{"id": `"v2"`, "artifact_id": `"` + doc + `"`})}
		}
		count := wtobFxRow("artifact_id="+bDoc, "changed", map[string]any{"artifact_id": bDoc, "version_count": wtobFxNum(1)},
			map[string]any{"artifact_id": bDoc, "version_count": wtobFxNum(2)})
		build := func(wSent, bSent *identifierSentRequest) identifierWToBCase {
			return identifierWToBCase{Mode: compareWToB, CaseID: "TestIdentifierRefusalsLive/refusal-build/r01-post-api-v2-artifacts-id-edits-actor-id/ordinary", Answer: "answer",
				W: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"artifact_versions": {version(wDoc)}}, nil, nil), wSent),
				B: wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", nil, wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{
					"artifact_versions": {version(bDoc)}, "artifact_version_counts": {count}}, nil, nil), bSent),
				LeftAfter: after(wDoc), RightAfter: after(bDoc)}
		}
		rule := func(c identifierWToBCase) (identifierWToBRules, error) {
			var rules identifierWToBRules
			err := wtobWB18Answer(&c, &rules)
			return rules, err
		}
		rules, err := rule(build(sent(edits, wDoc), sent(edits, bDoc)))
		if err != nil || !slices.ContainsFunc(rules.TakeOuts, func(o identifierWToBTakeOut) bool { return o.Table == "artifact_version_counts" }) {
			t.Fatalf("each side's edit of the document its own request names must take B's count out: err=%v take-outs=%+v", err, rules.TakeOuts)
		}
		for name, tc := range map[string]struct {
			c    identifierWToBCase
			want string
		}{
			"W's request naming another document": {build(sent(edits, "w-other"), sent(edits, bDoc)), "W's window added 0 versions to the document, where B's added 1"},
			"W keeping no request":                {build(nil, sent(edits, bDoc)), "has no document of the same issue and slug in W's rows after the window"},
			"W's request on another route":        {build(sent("/api/v1/artifacts/{id}/edits", wDoc), sent(edits, bDoc)), "has no document of the same issue and slug in W's rows after the window"},
			"a route that names no document":      {build(sent("/api/v2/comments/{id}/state", wDoc), sent("/api/v2/comments/{id}/state", bDoc)), "has no document of the same issue and slug in W's rows after the window"},
		} {
			if _, err := rule(tc.c); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s must fail naming %q, got %v", name, tc.want, err)
			}
		}
	})
	t.Run("artifact_version_counts/deleted", func(t *testing.T) {
		// The delete of refusal-build's r01-delete-api-v1-artifacts-id-actor-id as the pairing
		// census's r01-other-1 shard recorded it (run 20261221T110306Z-eff2cf14f2d7-37ce): B removes
		// the document's artifacts row and its one version, and the count row goes with them.
		const doc = "9d6cbf0f-057a-493a-8e5b-5d5e528be47b"
		count := func(artifact string, prior int64) r4TableRow {
			return wtobFxRow("artifact_id="+artifact, "deleted", map[string]any{"artifact_id": artifact, "version_count": wtobFxNum(prior)}, nil)
		}
		build := func(row r4TableRow, documentDeleted bool, versions int) identifierWToBCase {
			bTables := map[string][]r4TableRow{"artifact_version_counts": {row}, "artifacts": {}, "artifact_versions": {}}
			if documentDeleted {
				bTables["artifacts"] = []r4TableRow{wtobFxRow("id="+doc, "deleted", map[string]any{"id": doc, "issue_key": "AR0945A1E1-1"}, nil)}
			}
			for i := range versions {
				id := fmt.Sprintf("v%d", i+1)
				bTables["artifact_versions"] = append(bTables["artifact_versions"], wtobFxRow("id="+id, "deleted", map[string]any{"id": id, "artifact_id": doc}, nil))
			}
			wTables := map[string][]r4TableRow{"artifacts": {}, "artifact_versions": {}}
			return identifierWToBCase{Mode: compareWToB, CaseID: "TestIdentifierRefusalsLive/refusal-build/r01-delete-api-v1-artifacts-id-actor-id/crlf", Answer: "answer",
				W: wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, wtobFxDelta(wtobFxLWin, wTables, nil, nil), nil),
				B: wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, wtobFxDelta(wtobFxRWin, bTables, nil, nil), nil)}
		}
		recorded := build(count(doc, 1), true, 1)
		rules, errs := wtobFxRules(recorded, wtobWB18Answer)
		if len(errs) > 0 || !slices.ContainsFunc(rules.TakeOuts, func(o identifierWToBTakeOut) bool { return o.Table == "artifact_version_counts" }) {
			t.Fatalf("the count the document's delete removed must be taken out: take-outs %+v errors %v", rules.TakeOuts, errs)
		}
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB18Answer))
		for name, tc := range map[string]struct {
			c    identifierWToBCase
			want string
		}{
			"a deleted count whose artifacts row stays":      {build(count(doc, 1), false, 1), "a deleted count whose document's artifacts row the window did not delete"},
			"a before version_count off by one":              {build(count(doc, 2), true, 1), "a deleted count of 2 is not the 1 versions of its document the window deleted"},
			"a deleted count of another document":            {build(count("other-doc", 1), true, 1), "a deleted count whose document's artifacts row the window did not delete"},
			"a deleted count whose versions the window kept": {build(count(doc, 1), true, 0), "a deleted count of 1 is not the 0 versions of its document the window deleted"},
		} {
			if _, errs := wtobFxRules(tc.c, wtobWB18Answer); !slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, tc.want) }) {
				t.Errorf("%s must fail naming %q, got %v", name, tc.want, errs)
			}
		}
	})
	t.Run("artifact_version_counts/refused-write", func(t *testing.T) {
		// The accept of r01-put-api-v2-comments-id-state-actor-id-state-accepted's suggestion as run
		// 20261221T075957Z-eeb922d96daf-21a1 at B afce0e52 recorded it in every form: W refuses 403
		// OAUTH_SCOPE_REQUIRED and writes nothing, and B's accept adds version 2 of the document in
		// its transaction 800, whose insert trigger moves the document's count from 1 to 2.
		const docTopic = "notifications.dispatch.document.P.plan.suggestion.accepted"
		type change struct {
			before, after    int64
			xmin             string
			bVersion, wAlike bool
			stored           int
			wTable           bool
		}
		recorded := change{before: 1, after: 2, xmin: "800", bVersion: true, stored: 2}
		build := func(ch change) identifierWToBCase {
			version := wtobFxRow("artifact_id=doc-1,number=2", "added", nil,
				map[string]any{"artifact_id": "doc-1", "number": wtobFxNum(2), "renderer_version": wtobFxNum(wtobWB19RendererB), "markdown": "# Plan\n\nomega\n"})
			count := func(n int64) map[string]any {
				return map[string]any{"artifact_id": "doc-1", "version_count": wtobFxNum(n)}
			}
			f := wtobFxRefused{
				method: http.MethodPost, pattern: "/api/v1/comments/{id}/accept", path: "/api/v1/comments/c1/accept", credential: credSharedAgent,
				body:    `{"actor":{"kind":"session","id":"sess-a"}}`,
				wAnswer: wtobFxScopeRefusal(),
				bAnswer: wtobFxAnswer(http.MethodPost, http.StatusOK, `{"id":"c1","resolved":true}`+"\n", http.Header{"Content-Type": {"application/json"}}, nil, nil),
				bTables: map[string][]r4TableRow{
					"events": {wtobFxRow("id=7", "added", nil, map[string]any{"id": wtobFxNum(7), "artifact_id": "doc-1", "issue_key": nil, "project_key": "P",
						"seq": wtobFxNum(5), "type": "suggestion.accepted", "actor": map[string]any{"kind": "session", "id": "sess-a"}, "published_destinations": []any{docTopic}})},
					"artifacts": {wtobFxRow("id=doc-1", "changed", map[string]any{"id": "doc-1", "issue_key": "K-1", "last_seq": wtobFxNum(4)},
						map[string]any{"id": "doc-1", "issue_key": "K-1", "last_seq": wtobFxNum(5)})},
					"comments":                {wtobFxRow("id=c1", "changed", map[string]any{"id": "c1", "artifact_id": "doc-1", "resolved": false}, map[string]any{"id": "c1", "artifact_id": "doc-1", "resolved": true})},
					"artifact_version_counts": {wtobFxRow("artifact_id=doc-1", "changed", count(ch.before), count(ch.after))},
				},
				xmins: map[string]map[string]map[string]string{
					"events": {"id=7": {"after": "900"}}, "artifacts": {"id=doc-1": {"after": "800"}}, "comments": {"id=c1": {"after": "800"}},
					"artifact_versions": {"artifact_id=doc-1,number=2": {"after": "800"}}, "artifact_version_counts": {"artifact_id=doc-1": {"after": ch.xmin}},
				},
				bCalls: map[string][]map[string]any{
					"nats":     {wtobFxOutboxNote(1, 7, docTopic, docTopic, `{"id":7,"type":"suggestion.accepted"}`)},
					"listener": {wtobFxInterestCall(docTopic)},
				},
				bProbes: map[string]int64{"nats_stream_head": 1, "listener_requests": 1},
			}
			if ch.bVersion {
				f.bTables["artifact_versions"] = []r4TableRow{version}
			}
			versions := make([]map[string]any, ch.stored)
			for i := range versions {
				versions[i] = map[string]any{"artifact_id": "doc-1", "number": i + 1}
			}
			f.after = wtobTestSnapshot(t, map[string][]map[string]any{"artifacts": {{"id": "doc-1", "issue_key": "K-1", "is_primary": false}}, "artifact_versions": versions})
			c := f.build()
			if !ch.wTable {
				delete(c.W.RequestEffects.Tables, "artifact_version_counts")
			}
			if ch.wAlike {
				c.W.RequestEffects.Tables["artifact_versions"] = []r4TableRow{version}
			}
			return c
		}
		with := func(edit func(*change)) identifierWToBCase {
			ch := recorded
			edit(&ch)
			return build(ch)
		}
		wtobFxExpect(t, "the count the accepted version moved", true, wtobFxEffects(compareWToB, build(recorded), wtobWB11bAnswer, wtobWB18Answer))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, build(recorded), wtobWB11bAnswer, wtobWB18Answer))
		wtobFxExpect(t, "WB-11b alone", false, wtobFxEffects(compareWToB, build(recorded), wtobWB11bAnswer))
		wtobV3ExpectNamed(t, "a count off by one", "a count moved from 1 to 3, where the write added 1 versions to its document",
			wtobFxEffects(compareWToB, with(func(ch *change) { ch.after = 3 }), wtobWB11bAnswer, wtobWB18Answer))
		wtobV3ExpectNamed(t, "a change with no version added", "a count changed in a window whose write added no version to its document",
			wtobFxEffects(compareWToB, with(func(ch *change) { ch.bVersion = false }), wtobWB11bAnswer, wtobWB18Answer))
		wtobV3ExpectNamed(t, "the same change on W", "W's window added 1 versions, where a write W refused adds none",
			wtobFxEffects(compareWToB, with(func(ch *change) { ch.wAlike = true }), wtobWB11bAnswer, wtobWB18Answer))
		wtobV3ExpectNamed(t, "a change in another transaction", "a count's change is not in the transaction of the write W refused and B accepted",
			wtobFxEffects(compareWToB, with(func(ch *change) { ch.xmin = "850" }), wtobWB11bAnswer, wtobWB18Answer))
		wtobV3ExpectNamed(t, "a before row off by one with the delta right", "a count of 3 is not the 2 versions of its document in B's rows after the window",
			wtobFxEffects(compareWToB, with(func(ch *change) { ch.before, ch.after = 2, 3 }), wtobWB11bAnswer, wtobWB18Answer))
		wtobFxExpect(t, "a count W's window carries too", false, wtobFxEffects(compareWToB, with(func(ch *change) { ch.wTable = true }), wtobWB11bAnswer, wtobWB18Answer))
	})
}

func wtobV3TestWB29(t *testing.T) {
	const session = "r4p-bc-ok-0"
	subject := contracts.AgentTopicPrefix + session
	copyNote := wtobFxOutboxNote(1, 7, subject, "agent", `{"body":"R4 broadcast fixture 0"}`)
	key := "legion.wake.agent." + session + ".dispatch-7"
	wake := func(key, kind, msgID string) map[string]any {
		report := fmt.Sprintf(`{"kind":%q,"session":%q}`, kind, session)
		event := identifierKeyedEventID(key)
		headers := map[string]any{}
		if msgID != "" {
			headers["Nats-Msg-Id"] = []any{msgID}
		}
		return map[string]any{"subject": identifierSharedWakeSubject, "headers": headers,
			"data": identifierEffectPayload([]byte(fmt.Sprintf(`{"event_id":%q,"source_event_id":%q,"dedupe_key":%q,"source":"legion","payload":%q}`, event, event, key, report)))}
	}
	buildSent := func(sent []map[string]any, bGap ...map[string]any) identifierWToBCase {
		calls := func(gap []map[string]any) map[string][]map[string]any {
			return map[string][]map[string]any{"nats": sent, identifierHeldWakeLog: gap}
		}
		head := map[string]int64{"nats_stream_head": int64(len(sent))}
		return identifierWToBCase{Mode: compareWToB, CaseID: "refusal-build/r15-post-api-v1-broadcasts-session-ids/ordinary", Answer: "answer",
			W: wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxLWin, nil, calls(nil), head), nil),
			B: wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxRWin, nil, calls(bGap), head), nil)}
	}
	build := func(bGap ...map[string]any) identifierWToBCase { return buildSent([]map[string]any{copyNote}, bGap...) }
	recorded := build(wake(key, identifierAgentWakeKind, key))
	wtobFxExpect(t, "B's gap holds the wake of the window's held copy", true, wtobFxEffects(compareWToB, recorded, wtobWB29Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB29Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	other := "legion.wake.agent." + session + ".dispatch-6"
	wtobFxExpect(t, "a wake of a copy the window did not send", false, wtobFxEffects(compareWToB, build(wake(other, identifierAgentWakeKind, other)), wtobWB29Answer))
	wtobFxExpect(t, "a second wake of one copy", false, wtobFxEffects(compareWToB, build(wake(key, identifierAgentWakeKind, key), wake(key, identifierAgentWakeKind, key)), wtobWB29Answer))
	wtobFxExpect(t, "a report of another kind", false, wtobFxEffects(compareWToB, build(wake(key, "role", key)), wtobWB29Answer))
	wtobFxExpect(t, "a wake with no Nats-Msg-Id", false, wtobFxEffects(compareWToB, build(wake(key, identifierAgentWakeKind, "")), wtobWB29Answer))
	t.Run("envoy-receipt", func(t *testing.T) {
		// B acknowledges an envoy receipt at once and owes it no wake (envoyReceipt,
		// cmd/listener/consumer_hold.go:170-172,244-246 at B ccd91893). The receipt carries the
		// listener's keyed event id of its key (keptRoleReceipt, cmd/listener/role_keep.go:2638-2644).
		const receiptKey = "envoy.receipt.0195d1a0-3242-7000-8000-000000000001"
		receipt := wtobFxNote(2, subject, map[string]any{"event_id": identifierKeyedEventID(receiptKey), "source": "envoy", "source_event_id": "dispatch-7",
			"dedupe_key": receiptKey, "payload": "{}"}, wtobFxHeaders("Nats-Msg-Id", receiptKey))
		sent := []map[string]any{copyNote, receipt}
		receiptWake := "legion.wake.agent." + session + "." + receiptKey
		wtobFxExpect(t, "the held copy's wake beside a receipt the window sent", true,
			wtobFxEffects(compareWToB, buildSent(sent, wake(key, identifierAgentWakeKind, key)), wtobWB29Answer))
		wtobV3ExpectNamed(t, "a wake for the receipt", "names no copy B's window sent on its session's agent subject",
			wtobFxEffects(compareWToB, buildSent(sent, wake(key, identifierAgentWakeKind, key), wake(receiptWake, identifierAgentWakeKind, receiptWake)), wtobWB29Answer))
	})
}

func wtobV3TestWB33(t *testing.T) {
	const live, key, broadcastID = "idref-field-bcast-live", "k-1", "7b3c9a52-0d2e-4f61-9c11-2a6f3e8d4b10"
	const wBody = `{"id":"` + broadcastID + `","author":{"kind":"user","id":"idref-person@example.test"},"body":"Row15 broadcast","delivery":"btw",` +
		`"created_at":"2026-12-20T19:00:00.123456Z","recipients":["idref-field-bcast-live"],"excluded":[{"session_id":"x"}]}` + "\n"
	// W's row holds the answer's created_at as the capture spells a time.
	broadcast := func(id string) map[string]any {
		return map[string]any{"id": id, "author": map[string]any{"kind": "user", "id": "idref-person@example.test"}, "body": "Row15 broadcast", "delivery": "btw",
			"created_at": "2026-12-20T19:00:00.123456+00:00"}
	}
	jsonHeader := func(body []byte) http.Header {
		return http.Header{"Content-Type": {"application/json"}, "Content-Length": {fmt.Sprint(len(body))}}
	}
	keyRow := func(status string, body []byte, committed, recovery any) r4TableRow {
		response := map[string]any{"raw": body, "json": identifierDecodedBody(identifierObservedAnswer{Body: body})}
		return wtobFxRow("idempotency_key="+key, "added", nil, map[string]any{"idempotency_key": key, "status": json.Number(status), "response": response,
			"committed_at": committed, "recovery": recovery})
	}
	type shape struct {
		pattern    string
		ids        []string
		wAnswer    string
		broadcasts int
		bBody      []byte
		bWrote     string
		wExtra     string
		sends      int
		copyTo     string
		copies     int
	}
	build := func(s shape) identifierWToBCase {
		body, err := json.Marshal(map[string]any{"body": "Row15 broadcast", "delivery": "btw", "session_ids": s.ids})
		if err != nil {
			t.Fatal(err)
		}
		wTables := map[string][]r4TableRow{"request_keys": {keyRow("201", []byte(s.wAnswer), "2026-12-20T19:00:00Z", map[string]any{"broadcast_id": "b", "excluded": []any{}})}}
		bTables := map[string][]r4TableRow{"request_keys": {keyRow("400", s.bBody, nil, nil)}}
		const message = "86b71005-7286-4f30-b900-5489b99b3783"
		for i, table := range wtobWB33Tables {
			bTables[table] = []r4TableRow{}
			if table == "broadcasts" {
				wTables[table] = []r4TableRow{}
				for n := range s.broadcasts {
					id := broadcastID
					if n > 0 {
						id = fmt.Sprintf("7b3c9a52-0d2e-4f61-9c11-2a6f3e8d4b1%d", n)
					}
					wTables[table] = append(wTables[table], wtobFxRow("id="+id, "added", nil, broadcast(id)))
				}
				continue
			}
			after := map[string]any{"id": wtobFxNum(int64(41 + i))}
			if table == "messages" {
				after = map[string]any{"id": message, "target": "session:" + live}
			}
			wTables[table] = []r4TableRow{wtobFxRow(fmt.Sprintf("id=%v", after["id"]), "added", nil, after)}
		}
		if s.bWrote != "" {
			bTables[s.bWrote] = []r4TableRow{wtobFxRow("id=9", "added", nil, map[string]any{"id": json.Number("9")})}
		}
		if s.wExtra != "" {
			wTables[s.wExtra] = []r4TableRow{wtobFxRow("id=8", "added", nil, map[string]any{"id": json.Number("8")})}
			bTables[s.wExtra] = []r4TableRow{}
		}
		resolve := wtobFxListenerCall(http.MethodGet, "/v1/sessions/"+live, nil)
		listener := []map[string]any{resolve, resolve, resolve}
		for range s.sends {
			listener = append(listener, wtobFxListenerCall(http.MethodPost, "/v1/messages/send", nil))
		}
		var nats []map[string]any
		for range s.copies {
			dedupe := "agent." + live + "." + message + ":btw"
			nats = append(nats, wtobFxNote(int64(len(nats)+1), contracts.AgentTopicPrefix+s.copyTo,
				map[string]any{"event_id": "c7764f3fd6752b986f14b853de451efa", "dedupe_key": dedupe, "source": "dispatch", "payload": "{}"},
				wtobFxHeaders("Nats-Msg-Id", dedupe+":"+contracts.AgentTopicPrefix+s.copyTo)))
		}
		w := wtobFxDelta(wtobFxLWin, wTables, map[string][]map[string]any{"nats": nats, "listener": listener},
			map[string]int64{"nats_stream_head": int64(len(nats)), "listener_requests": int64(len(listener)), "listener_sends": int64(s.sends)})
		b := wtobFxDelta(wtobFxRWin, bTables, map[string][]map[string]any{"nats": {}, "listener": {}}, map[string]int64{"nats_stream_head": 0, "listener_requests": 0, "listener_sends": 0})
		return identifierWToBCase{Mode: compareWToB, CaseID: "refusal-build/r15-post-api-v1-broadcasts-session-ids/interior", Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodPost, Pattern: s.pattern, Path: s.pattern, Body: body, IdempotencyKey: key, Credential: credPersonCookie},
			W:       wtobFxAnswer(http.MethodPost, http.StatusCreated, s.wAnswer, jsonHeader([]byte(s.wAnswer)), w, nil),
			B:       wtobFxAnswer(http.MethodPost, http.StatusBadRequest, string(s.bBody), jsonHeader(s.bBody), b, nil)}
	}
	recorded := func(id string) shape {
		return shape{pattern: "/api/v1/broadcasts", ids: []string{live, id}, wAnswer: wBody, broadcasts: 1, bBody: wtobWB33Refusal(id), sends: 1, copyTo: live, copies: 1}
	}
	interior := recorded("FLA1B2C3L\rFRD4E5F6R")
	if n := len(interior.bBody); n != 158 {
		t.Fatalf("B's refusal of the interior form's id is %d bytes, census 21 recorded 158", n)
	}
	if n := len(wtobWB33Refusal("FLA1B2C3L\r\nFRD4E5F6R")); n != 161 {
		t.Fatalf("B's refusal of the crlf form's id is %d bytes, census 21 recorded 161", n)
	}
	wtobFxExpect(t, "the interior form", true, wtobFxAnswers(compareWToB, build(interior), wtobWB33Answer))
	wtobFxExpect(t, "the lf form", true, wtobFxAnswers(compareWToB, build(recorded("FLA1B2C3L\nFRD4E5F6R")), wtobWB33Answer))
	wtobFxExpect(t, "the crlf form on /api/v2", true, wtobFxAnswers(compareWToB, build(func() shape {
		s := recorded("FLA1B2C3L\r\nFRD4E5F6R")
		s.pattern = "/api/v2/broadcasts"
		return s
	}()), wtobWB33Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, build(interior), wtobWB33Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, build(interior)))
	near := func(edit func(*shape)) identifierWToBCase {
		s := interior
		edit(&s)
		return build(s)
	}
	for name, c := range map[string]identifierWToBCase{
		"a refusal naming another id": near(func(s *shape) { s.bBody = wtobWB33Refusal("FLA1B2C3L\rFRD4E5F6X") }),
		"a leading CR that trimming drops": near(func(s *shape) {
			s.ids = []string{live, "\rFLA1B2C3L-FRD4E5F6R"}
			s.bBody = wtobWB33Refusal("FLA1B2C3L-FRD4E5F6R")
		}),
		"another route":                       near(func(s *shape) { s.pattern = "/api/v1/messages" }),
		"B wrote a broadcast":                 near(func(s *shape) { s.bWrote = "broadcasts" }),
		"W wrote an issue":                    near(func(s *shape) { s.wExtra = "issues" }),
		"W sent twice":                        near(func(s *shape) { s.sends = 2 }),
		"a copy on another session's subject": near(func(s *shape) { s.copyTo = "idref-field-bcast-other" }),
		"two copies of one message":           near(func(s *shape) { s.copies = 2 }),
	} {
		wtobFxExpect(t, name, false, wtobFxAnswers(compareWToB, c, wtobWB33Answer))
	}
	const otherID = "7b3c9a52-0d2e-4f61-9c11-2a6f3e8d4b11"
	answering := func(old, replacement string) func(*shape) {
		return func(s *shape) { s.wAnswer = strings.Replace(wBody, old, replacement, 1) }
	}
	for _, c := range []struct {
		name, want string
		edit       func(*shape)
	}{
		{"W's 201 naming another id", `its id is "` + otherID + `", where the broadcasts row its window added holds "` + broadcastID + `"`,
			answering(broadcastID, otherID)},
		{"W's 201 with another body", `its body is "Row15 broadcast again", where the broadcasts row its window added holds "Row15 broadcast"`,
			answering(`"body":"Row15 broadcast"`, `"body":"Row15 broadcast again"`)},
		{"W's 201 created a second later", `its created_at is "2026-12-20T19:00:01.123456Z", where the broadcasts row its window added holds "2026-12-20T19:00:00.123456+00:00"`,
			answering("19:00:00.123456Z", "19:00:01.123456Z")},
		{"no broadcasts row added by W's window", "the one broadcasts row its window added, where its window added 0", func(s *shape) { s.broadcasts = 0 }},
		{"two broadcasts rows added by W's window", "the one broadcasts row its window added, where its window added 2", func(s *shape) { s.broadcasts = 2 }},
	} {
		wtobV3ExpectNamed(t, c.name, c.want, wtobFxAnswers(compareWToB, near(c.edit), wtobWB33Answer))
	}
}

func wtobV3TestWB34WB35(t *testing.T) {
	const w, b = `{"key":"IDRF","name":"Seed","rank_order":"priority_first"}`, `{"key":"IDRF","name":"Seed","rank_revision":0,"visibility":"public"}`
	effects := func(kind, wPayload, bPayload string) identifierWToBCase {
		row := func(payload string) r4TableRow {
			var p map[string]any
			if err := json.Unmarshal([]byte(payload), &p); err != nil {
				t.Fatal(err)
			}
			return wtobFxRow("id=2", "added", nil, map[string]any{"id": wtobFxNum(2), "type": kind, "payload": p})
		}
		subject := "notifications.dispatch.project.IDRF." + kind
		side := func(win identifierTimeWindow, payload string) *identifierRequestEffectDelta {
			note := wtobFxOutboxNote(1, 2, subject, subject, fmt.Sprintf(`{"id":2,"type":%q,"payload":%s,"notify":true}`, kind, payload))
			return wtobFxDelta(win, map[string][]r4TableRow{"events": {row(payload)}}, map[string][]map[string]any{"nats": {note}}, nil)
		}
		// W's project_rank_orders row of the project stores no setting, so W reads priority_first.
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/architecture-title/reference-head", Answer: "window:reference-issue",
			W: wtobFxNeutral(side(wtobFxLWin, wPayload), nil), B: wtobFxNeutral(side(wtobFxRWin, bPayload), nil),
			LeftAfter: map[string]identifierSnapshotTable{"project_rank_orders": wtobV3Snapshot(map[string]string{"project_key": `"IDRF"`, "rank_order": "null"})}}
	}
	all := []wtobFxBuilder{wtobWB17Answer, wtobWB34Answer, wtobWB35Answer}
	recorded := effects("project.created", w, b)
	wtobFxExpect(t, "the recorded project.created row and its notification", true, wtobFxEffects(compareWToB, recorded, all...))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, recorded, all...))
	wtobFxExpect(t, "no WB-34", false, wtobFxEffects(compareWToB, recorded, wtobWB17Answer, wtobWB35Answer))
	wtobFxExpect(t, "no WB-35", false, wtobFxEffects(compareWToB, recorded, wtobWB17Answer, wtobWB34Answer))
	for name, c := range map[string]identifierWToBCase{
		"another visibility":             effects("project.created", w, `{"key":"IDRF","name":"Seed","rank_revision":0,"visibility":"private"}`),
		"another rank_order on W":        effects("project.created", `{"key":"IDRF","name":"Seed","rank_order":"board_rank_alone"}`, b),
		"rank_order present on B":        effects("project.created", w, `{"key":"IDRF","name":"Seed","rank_order":"one_board_order","rank_revision":0,"visibility":"public"}`),
		"visibility present on W":        effects("project.created", `{"key":"IDRF","name":"Seed","rank_order":"priority_first","visibility":"private"}`, b),
		"the members on project.updated": effects("project.updated", w, b),
	} {
		wtobFxExpect(t, name, false, wtobFxEffects(compareWToB, c, all...))
	}

	observed := func(kind string, wPayload, bPayload map[string]any) identifierWToBObservationCase {
		row := func(p map[string]any) r4TableRow {
			return r4TableRow{Key: "id=2", Columns: map[string]any{"id": wtobFxNum(2), "type": kind, "payload": p}}
		}
		return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/architecture-title/delivery-live",
			W: r4Observation{Tables: map[string][]r4TableRow{"events": {row(wPayload)}}}, B: r4Observation{Tables: map[string][]r4TableRow{"events": {row(bPayload)}}},
			LeftAfter: map[string]identifierSnapshotTable{"project_rank_orders": wtobV3Snapshot(map[string]string{"project_key": `"IDRF"`, "rank_order": "null"})}}
	}
	both := func(c *identifierWToBObservationCase, out *identifierWToBRules) error {
		if err := wtobWB34Observation(c, out); err != nil {
			return err
		}
		return wtobWB35Observation(c, out)
	}
	wPayload := map[string]any{"key": "IDRF", "rank_order": "priority_first"}
	bPayload := map[string]any{"key": "IDRF", "visibility": "public"}
	wtobFxExpect(t, "an R4 events row's project.created", true, wtobFxR4(compareWToB, observed("project.created", wPayload, bPayload), both))
	wtobFxExpect(t, "an R4 events row's project.created in B-to-H", false, wtobFxR4(compareBToH, observed("project.created", wPayload, bPayload), both))
	wtobFxExpect(t, "an R4 events row's other visibility", false,
		wtobFxR4(compareWToB, observed("project.created", wPayload, map[string]any{"key": "IDRF", "visibility": "private"}), both))
	wtobFxExpect(t, "an R4 events row of another type", false, wtobFxR4(compareWToB, observed("issue.created", wPayload, bPayload), both))
}

func wtobV3TestWB36(t *testing.T) {
	const head = "reconcile deploy workflow runs: list deploy workflow runs: .github/workflows/deploy.yaml workflow runs for acme/deploy in [2026-12-20T22:47:54Z, 2026-12-20T23:47:55Z]: "
	const w, b = head + "page 1 (after 3 attempts): status 422: R4P10CAL1REPAIRSHRINKS", head + "list workflow runs (page 1): status 422: R4P10CAL1REPAIRSHRINKS"
	read := func(wText, bText string) identifierWToBCase {
		body := func(text string) string {
			raw, err := json.Marshal(map[string]any{"last_error": text, "freshness": map[string]any{"last_error": text}})
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/last-error/repair-shrinks", Answer: "repair-shrinks|copy|/api/v2/settings/delivery",
			W: wtobFxAnswer(http.MethodGet, http.StatusOK, body(wText), nil, nil, nil), B: wtobFxAnswer(http.MethodGet, http.StatusOK, body(bText), nil, nil, nil)}
	}
	wtobFxExpect(t, "the recorded read", true, wtobFxAnswers(compareWToB, read(w, b), wtobWB36Answer))
	wtobFxExpect(t, "the read in B-to-H", false, wtobFxAnswers(compareBToH, read(w, b), wtobWB36Answer))
	wtobFxExpect(t, "the read with no rule", false, wtobFxAnswers(compareWToB, read(w, b)))
	for name, bText := range map[string]string{
		"go-github's mint words":    head + "mint installation token for workflow runs (page 1): status 422: R4P10CAL1REPAIRSHRINKS",
		"another page":              head + "list workflow runs (page 2): status 422: R4P10CAL1REPAIRSHRINKS",
		"another error after it":    head + "list workflow runs (page 1): status 500: R4P10CAL1REPAIRSHRINKS",
		"two pages where W has one": head + "list workflow runs (page 1): list workflow runs (page 1): status 422: R4P10CAL1REPAIRSHRINKS",
	} {
		wtobFxExpect(t, name, false, wtobFxAnswers(compareWToB, read(w, bText), wtobWB36Answer))
	}
	wtobFxExpect(t, "W after 2 attempts", false, wtobFxAnswers(compareWToB, read(head+"page 1 (after 2 attempts): status 422: R4P10CAL1REPAIRSHRINKS", b), wtobWB36Answer))
	// The live frame of the delivery read keeps the read's snapshot under body, beside the frame's
	// own members, as census 22's r02-put-1 shard recorded r4/last-error/repair-shrinks's
	// "repair-shrinks|copy|live timeline" answer.
	live := func(wText, bText string) identifierWToBCase {
		frame := func(text string) string {
			raw, err := json.Marshal(map[string]any{"type": "snapshot", "seq": 3, "sub": "delivery", "revs": map[string]any{}, "changed_at": "2026-12-20T23:47:55Z",
				"body": map[string]any{"freshness": map[string]any{"last_error": text}, "measures": map[string]any{"freshness": map[string]any{"last_error": text}}}})
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/last-error/repair-shrinks", Answer: "repair-shrinks|copy|live timeline",
			W: wtobFxAnswer(http.MethodGet, http.StatusOK, frame(wText), nil, nil, nil), B: wtobFxAnswer(http.MethodGet, http.StatusOK, frame(bText), nil, nil, nil)}
	}
	wtobFxExpect(t, "the live frame", true, wtobFxAnswers(compareWToB, live(w, b), wtobWB36Answer))
	wtobFxExpect(t, "the live frame in B-to-H", false, wtobFxAnswers(compareBToH, live(w, b), wtobWB36Answer))
	wtobFxExpect(t, "the live frame with another page", false, wtobFxAnswers(compareWToB, live(w, head+"list workflow runs (page 2): status 422: R4P10CAL1REPAIRSHRINKS"), wtobWB36Answer))
	wtobFxExpect(t, "the live frame with another status", false, wtobFxAnswers(compareWToB, live(w, head+"list workflow runs (page 1): status 500: R4P10CAL1REPAIRSHRINKS"), wtobWB36Answer))
	const (
		mintW   = head + "page 1: mint installation token: GET http://github-stand-in/repos/acme/deploy/installation: status 422: UNLISTAA"
		mintB   = head + "mint installation token for workflow runs (page 1): GET http://github-stand-in/repos/acme/deploy/installation: status 422: UNLISTAA"
		mintB2  = head + "mint installation token for workflow runs (page 2): GET http://github-stand-in/repos/acme/deploy/installation: status 422: UNLISTAA"
		decodeW = head + "decode page 1: invalid character 'i' looking for beginning of object key string"
		decodeB = head + "decode workflow runs (page 1): invalid character 'i' looking for beginning of object key string"
	)
	wtobFxExpect(t, "the recorded mint read", true, wtobFxAnswers(compareWToB, read(mintW, mintB), wtobWB36Answer))
	wtobFxExpect(t, "the recorded decode read", true, wtobFxAnswers(compareWToB, read(decodeW, decodeB), wtobWB36Answer))
	wtobFxExpect(t, "W's mint words where B names a decode", false, wtobFxAnswers(compareWToB, read(mintW, decodeB), wtobWB36Answer))
	wtobFxExpect(t, "the mint read on another page", false, wtobFxAnswers(compareWToB, read(mintW, mintB2), wtobWB36Answer))
	healthz := func(wText, bText string) identifierWToBCase {
		body := func(text string) string {
			raw, err := json.Marshal(map[string]any{"github": map[string]any{"delivery_reconcile": map[string]any{"cause": text}}})
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/github/workflow/all-failures/404-check-response", Answer: "healthz",
			W: wtobFxAnswer(http.MethodGet, http.StatusOK, body(wText), nil, nil, nil), B: wtobFxAnswer(http.MethodGet, http.StatusOK, body(bText), nil, nil, nil)}
	}
	wtobFxExpect(t, "the recorded healthz delivery reconcile cause", true, wtobFxAnswers(compareWToB, healthz(w, b), wtobWB36Answer))
	wtobFxExpect(t, "the healthz delivery reconcile cause on another page", false,
		wtobFxAnswers(compareWToB, healthz(w, head+"list workflow runs (page 2): status 422: R4P10CAL1REPAIRSHRINKS"), wtobWB36Answer))

	window := func(wText, bText string) identifierWToBCase {
		row := func(text string) r4TableRow {
			return wtobFxRow("singleton=true", "changed", map[string]any{"singleton": true, "last_error": nil}, map[string]any{"singleton": true, "last_error": text})
		}
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/last-error/repair-shrinks", Answer: "window:repair-shrinks|calibration pass",
			W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"delivery_settings": {row(wText)}}, nil, nil), nil),
			B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"delivery_settings": {row(bText)}}, nil, nil), nil)}
	}
	wtobFxExpect(t, "the recorded window row", true, wtobFxEffects(compareWToB, window(w, b), wtobWB36Answer))
	wtobFxExpect(t, "the window row with another page", false, wtobFxEffects(compareWToB, window(w, head+"list workflow runs (page 2): status 422: R4P10CAL1REPAIRSHRINKS"), wtobWB36Answer))

	observed := func(wText, bText string) identifierWToBObservationCase {
		rows := func(text string) map[string][]r4TableRow {
			return map[string][]r4TableRow{"repair-shrinks|healthz": {{Key: "read=delivery_reconcile", Columns: map[string]any{"read": "delivery_reconcile", "cause": text}}}}
		}
		return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/last-error/repair-shrinks", W: r4Observation{Tables: rows(wText)}, B: r4Observation{Tables: rows(bText)}}
	}
	wtobFxExpect(t, "the recorded healthz row", true, wtobFxR4(compareWToB, observed(w, b), wtobWB36Observation))
	wtobFxExpect(t, "the healthz row in B-to-H", false, wtobFxR4(compareBToH, observed(w, b), wtobWB36Observation))
	wtobFxExpect(t, "the healthz row with go-github's mint words", false,
		wtobFxR4(compareWToB, observed(w, head+"mint installation token for workflow runs (page 1): status 422: R4P10CAL1REPAIRSHRINKS"), wtobWB36Observation))
	for table, columns := range map[string]func(text string) map[string]any{
		"pass_log":         func(text string) map[string]any { return map[string]any{"step": "runs/deploy", "error": text} },
		"diagnostics":      func(text string) map[string]any { return map[string]any{"copy": "cause", "text": text} },
		"named":            func(text string) map[string]any { return map[string]any{"read": "delivery_reconcile", "cause": text} },
		"freshness_notify": func(text string) map[string]any { return map[string]any{"last_error": text} },
		"live_frame": func(text string) map[string]any {
			return map[string]any{"freshness": map[string]any{"last_error": text}}
		},
		"backfill_log": func(text string) map[string]any { return map[string]any{"line": "window", "error": text} },
	} {
		rows := func(text string) map[string][]r4TableRow {
			return map[string][]r4TableRow{"r4/github|" + table: {{Key: "row", Columns: columns(text)}}}
		}
		pair := func(wText, bText string) identifierWToBObservationCase {
			return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/github/named-vs-unlisted-shared-error/lone-cr", W: r4Observation{Tables: rows(wText)}, B: r4Observation{Tables: rows(bText)}}
		}
		wtobFxExpect(t, "the recorded "+table+" row", true, wtobFxR4(compareWToB, pair(mintW, mintB), wtobWB36Observation))
		wtobFxExpect(t, "the "+table+" row on another page", false, wtobFxR4(compareWToB, pair(mintW, mintB2), wtobWB36Observation))
	}

	const (
		jobsW      = "list jobs of acme/r4permjobs run 8101 (page 1): workflow run not found or gone: status 404: PERMJOBAA\rPERMJOBBB"
		jobsB      = "workflow run not found or gone: list jobs of acme/r4permjobs run 8101 (page 1): status 404: PERMJOBAA\rPERMJOBBB"
		jobsOther  = "workflow run not found or gone: list jobs of acme/r4permjobs run 8102 (page 1): status 404: PERMJOBAA\rPERMJOBBB"
		jobsPage2  = "workflow run not found or gone: list jobs of acme/r4permjobs run 8101 (page 2): status 404: PERMJOBAA\rPERMJOBBB"
		jobsInSitu = "list jobs of acme/r4permjobs run 8101 (page 1): status 404: workflow run not found or gone: PERMJOBAA\rPERMJOBBB"
	)
	runs := func(wText, bText string) identifierWToBObservationCase {
		rows := func(text string) map[string][]r4TableRow {
			return map[string][]r4TableRow{"r4/github|delivery_runs": {{Key: "run=1", Columns: map[string]any{"run_id": wtobFxNum(8101), "jobs_unfetchable_reason": text}}}}
		}
		return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/github/permanent-jobs/interior-and-split-crlf/interior-cr", W: r4Observation{Tables: rows(wText)}, B: r4Observation{Tables: rows(bText)}}
	}
	wtobFxExpect(t, "the recorded jobs not-found reason", true, wtobFxR4(compareWToB, runs(jobsW, jobsB), wtobWB36Observation))
	wtobFxExpect(t, "the jobs not-found reason in B-to-H", false, wtobFxR4(compareBToH, runs(jobsW, jobsB), wtobWB36Observation))
	wtobFxExpect(t, "the jobs not-found reason of another run", false, wtobFxR4(compareWToB, runs(jobsW, jobsOther), wtobWB36Observation))
	wtobFxExpect(t, "the jobs not-found reason on another page", false, wtobFxR4(compareWToB, runs(jobsW, jobsPage2), wtobWB36Observation))
	wtobFxExpect(t, "the not-found words moved elsewhere in B's text", false, wtobFxR4(compareWToB, runs(jobsW, jobsInSitu), wtobWB36Observation))
	jobsWindow := func(wText, bText string) identifierWToBCase {
		row := func(text string) r4TableRow {
			return wtobFxRow("repo=acme/r4permjobs,run_id=8101", "changed", map[string]any{"run_id": wtobFxNum(8101), "jobs_unfetchable_reason": nil},
				map[string]any{"run_id": wtobFxNum(8101), "jobs_unfetchable_reason": text})
		}
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/github/permanent-jobs/interior-and-split-crlf/interior-cr", Answer: "window:pass",
			W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"delivery_runs": {row(wText)}}, nil, nil), nil),
			B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"delivery_runs": {row(bText)}}, nil, nil), nil)}
	}
	wtobFxExpect(t, "the recorded jobs not-found reason a window wrote", true, wtobFxEffects(compareWToB, jobsWindow(jobsW, jobsB), wtobWB36Answer))
	wtobFxExpect(t, "the jobs not-found reason a window wrote, of another run", false, wtobFxEffects(compareWToB, jobsWindow(jobsW, jobsOther), wtobWB36Answer))
	t.Run("pull-request-gone", wtobV3TestWB36PullRequests)

	for _, stream := range []string{"repair-shrinks|error-log", "pass-log", "backfill-log|backfill/runs/deploy"} {
		t.Run(stream, func(t *testing.T) { wtobV3TestWB36Lines(t, stream, w, b, head) })
	}
	t.Run("search-page", wtobV3TestWB36SearchPage)
}

// wtobV3TestWB36SearchPage holds WB-36's search-page wording (f4e9cc8cca) to the delivery
// reconcile's last_error r4/last-error/search writes once GitHub answers its merged-pull-request
// search 422: W's text with the attempts note, B's without it, at the read's body and at the
// window's delivery_settings row.
func wtobV3TestWB36SearchPage(t *testing.T) {
	const head = "reconcile merged pull requests: search merged pull requests of acme/search in [2026-12-20T22:47:54Z, 2026-12-20T23:47:55Z]: "
	const tail = "status 422: R4LASTSEARCHAA"
	const w, b = head + `page after "" (after 3 attempts): ` + tail, head + `page after "": ` + tail
	read := func(wText, bText string) identifierWToBCase {
		body := func(text string) string {
			raw, err := json.Marshal(map[string]any{"last_error": text})
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/last-error/search/ordinary", Answer: "search|copy|/api/v2/settings/delivery",
			W: wtobFxAnswer(http.MethodGet, http.StatusOK, body(wText), nil, nil, nil), B: wtobFxAnswer(http.MethodGet, http.StatusOK, body(bText), nil, nil, nil)}
	}
	window := func(wText, bText string) identifierWToBCase {
		row := func(text string) r4TableRow {
			return wtobFxRow("singleton=true", "changed", map[string]any{"singleton": true, "last_error": nil}, map[string]any{"singleton": true, "last_error": text})
		}
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/last-error/search/ordinary", Answer: "window:search|delivery reconcile",
			W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"delivery_settings": {row(wText)}}, nil, nil), nil),
			B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"delivery_settings": {row(bText)}}, nil, nil), nil)}
	}
	wtobFxExpect(t, "the predicted read", true, wtobFxAnswers(compareWToB, read(w, b), wtobWB36Answer))
	wtobFxExpect(t, "the predicted window row", true, wtobFxEffects(compareWToB, window(w, b), wtobWB36Answer))
	wtobFxExpect(t, "a cursor that is not empty", true, wtobFxAnswers(compareWToB,
		read(head+`page after "Y3Vyc29y" (after 3 attempts): `+tail, head+`page after "Y3Vyc29y": `+tail), wtobWB36Answer))
	wtobFxExpect(t, "the read in B-to-H", false, wtobFxAnswers(compareBToH, read(w, b), wtobWB36Answer))
	wtobFxExpect(t, "the read with no rule", false, wtobFxAnswers(compareWToB, read(w, b)))
	wtobFxExpect(t, "the window row with no rule", false, wtobFxEffects(compareWToB, window(w, b)))
	wtobFxExpect(t, "another cursor", false, wtobFxAnswers(compareWToB, read(w, head+`page after "Y3Vyc29y": `+tail), wtobWB36Answer))
	wtobFxExpect(t, "another count on W", false, wtobFxAnswers(compareWToB, read(head+`page after "" (after 2 attempts): `+tail, b), wtobWB36Answer))
	wtobFxExpect(t, "B's words on W", false, wtobFxAnswers(compareWToB, read(b, b+"; "+b), wtobWB36Answer))
	wtobFxExpect(t, "another error after it", false, wtobFxAnswers(compareWToB, read(w, head+`page after "": status 500: R4LASTSEARCHAA`), wtobWB36Answer))
	wtobV3ExpectNamed(t, "two pages where W has one", `B's text names 2 failed pages in B's words`,
		wtobFxAnswers(compareWToB, read(w, head+`page after "": page after "": `+tail), wtobWB36Answer))

	// A search page whose answer names a GraphQL error is in every build's words, which are B's for
	// a failed page, beside the runs page each side names in its own words, as
	// r4/last-error/repair-shrinks wrote it at H 3d119549 (run 20261223T061300Z-3d1195491db5-021c).
	const searched = "reconcile merged pull requests: search merged pull requests: 1 of 1 installations failed: installation 1 (acme): search merged PRs for acme/deploy in [2026-12-20T22:47:54Z, 2026-12-20T23:47:55Z]: "
	const runs = "; reconcile deploy workflow runs: list deploy workflow runs: .github/workflows/deploy.yaml workflow runs for acme/deploy in [2026-12-20T22:47:54Z, 2026-12-20T23:47:55Z]: "
	const graphQL, runsTail = `page after "": R4P10CAL0REPAIRSHRINKS`, "status 422: R4P10CAL1REPAIRSHRINKS"
	wRuns, bRuns := searched+graphQL+runs+"page 1 (after 3 attempts): "+runsTail, searched+graphQL+runs+"list workflow runs (page 1): "+runsTail
	wtobFxExpect(t, "a GraphQL error's search page in every build's words beside the runs page", true, wtobFxAnswers(compareWToB, read(wRuns, bRuns), wtobWB36Answer))
	wtobFxExpect(t, "the same text in the window row", true, wtobFxEffects(compareWToB, window(wRuns, bRuns), wtobWB36Answer))
	wtobV3ExpectNamed(t, "every build's search words on B where W's text names no search page", `B's text names 1 failed pages in B's words`,
		wtobFxAnswers(compareWToB, read(searched+"R4P10CAL0REPAIRSHRINKS"+runs+"page 1 (after 3 attempts): "+runsTail, bRuns), wtobWB36Answer))
	wtobV3ExpectNamed(t, "another cursor in every build's search words", `B's failed page "Y3Vyc29y" is not W's page ""`,
		wtobFxAnswers(compareWToB, read(wRuns, searched+`page after "Y3Vyc29y": R4P10CAL0REPAIRSHRINKS`+runs+"list workflow runs (page 1): "+runsTail), wtobWB36Answer))
	// Run 20261223T061300Z-3d1195491db5-021c, r4/cause/delivery_reconcile/held-last-try: the cause
	// family's loop-log line of the search step GitHub answered 502 three times.
	const heldTry = "POST http://github-stand-in/graphql: status 502: R4HELDTRY3"
	t.Run("loop-log", func(t *testing.T) {
		wtobV3TestWB36Lines(t, "loop-log", head+`page after "" (after 3 attempts): `+heldTry, head+`page after "": `+heldTry, head)
	})
	t.Run("a-stream-it-does-not-name", func(t *testing.T) {
		observe := func(text string) r4Observation {
			return r4Observation{Logs: map[string][]r4LogEntry{"sweep-log": {wtobFxLogLine("ERROR", "dispatch: delivery reconcile failed", "error", text)}}}
		}
		c := identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/cause/delivery_reconcile/held-last-try",
			W: observe(head + `page after "" (after 3 attempts): ` + heldTry), B: observe(head + `page after "": ` + heldTry)}
		wtobFxExpect(t, "the line on a stream WB-36 does not name", false, wtobFxR4(compareWToB, c, wtobWB36Observation))
	})
}

// wtobV3TestWB36PullRequests holds WB-36's words for a pull request GitHub answered gone to the
// text B writes from the answer its own GitHub stand-in recorded, at each place the case reads it:
// the R4 observation's db_reason, the timeline read's prs and the unfetchable_reason the pass
// window wrote. Every side records the same answers, as the stand-in's handler is the case's, and
// holds beside it another pull request whose error both sides word alike, which the rule leaves
// to the comparison.
func wtobV3TestWB36PullRequests(t *testing.T) {
	const (
		target = "/repos/acme/r4prunfetch/pulls/9042"
		gone   = `{"message":"PR gone"}`
		textW  = "fetch acme/r4prunfetch PR #9042: pull request not found or gone (status 404)"
		headB  = "fetch acme/r4prunfetch PR #9042: pull request not found or gone: status 404: "
		noInst = "mint installation token for acme/r4deletedrepo PR #9043: the GitHub App is not installed on acme/r4deletedrepo"
	)
	recorded := func(target, body string) []r4TableRow {
		return []r4TableRow{{Key: "GET " + target, Columns: map[string]any{"method": http.MethodGet, "target": target, "status": float64(http.StatusNotFound), "answer": body}}}
	}
	observed := func(mode identifierComparisonMode, wText, bText string, answers []r4TableRow) identifierWToBObservationCase {
		side := func(text string, win identifierTimeWindow) r4Observation {
			timeline, err := json.Marshal(map[string]any{"prs": []any{
				map[string]any{"repo": "acme/r4prunfetch", "number": 9042, "unfetchable_reason": text},
				map[string]any{"repo": "acme/r4deletedrepo", "number": 9043, "unfetchable_reason": noInst},
			}})
			if err != nil {
				t.Fatal(err)
			}
			row := func(key, text string) r4TableRow {
				return wtobFxRow(key, "changed", map[string]any{"unfetchable_reason": nil}, map[string]any{"unfetchable_reason": text})
			}
			return r4Observation{
				Tables: map[string][]r4TableRow{
					"delivery_pull_requests": {{Key: "pr=404", Columns: map[string]any{"db_reason": text}}, {Key: "pr=no_inst", Columns: map[string]any{"db_reason": noInst}}},
					"github_answers":         answers,
				},
				Answers: map[string]identifierObservedAnswer{
					"timeline": wtobFxAnswer(http.MethodGet, http.StatusOK, string(timeline), http.Header{"Content-Type": {"application/json"}}, nil, nil),
					"window:pass": wtobFxNeutral(wtobFxDelta(win, map[string][]r4TableRow{"delivery_pull_requests": {
						row("repo=acme/r4prunfetch,number=9042", text), row("repo=acme/r4deletedrepo,number=9043", noInst),
					}}, nil, nil), nil),
				},
			}
		}
		return identifierWToBObservationCase{Mode: mode, CaseID: "r4/github/pr-unfetchable-unchanged", W: side(wText, wtobFxLWin), B: side(bText, wtobFxRWin)}
	}
	// expect compares c at each place, each answer as a case of its own, as the registry runs it
	// (identifierWToBObservationAnswer), and where named is not "" requires each difference to name
	// it.
	expect := func(name string, pass bool, named string, c identifierWToBObservationCase) {
		t.Helper()
		results := map[string]identifierComparisonResult{"db_reason": wtobFxR4(c.Mode, c, wtobWB36Observation)}
		for _, answer := range []string{"timeline", "window:pass"} {
			ac, ok := identifierWToBObservationAnswer(c, answer)
			if !ok {
				t.Fatalf("%s: the observation lacks answer %s", name, answer)
			}
			if answer == "timeline" {
				results[answer] = wtobFxAnswers(c.Mode, ac, wtobWB36Answer)
			} else {
				results[answer] = wtobFxEffects(c.Mode, ac, wtobWB36Answer)
			}
		}
		for _, place := range slices.Sorted(maps.Keys(results)) {
			wtobFxExpect(t, name+" at "+place, pass, results[place])
			if named != "" {
				wtobV3ExpectNamed(t, name+" at "+place, named, results[place])
			}
		}
	}
	long := `{"message":"` + strings.Repeat("a", 600) + `"}`
	expect("the recorded pull request not-found reason", true, "", observed(compareWToB, textW, headB+gone, recorded(target, gone)))
	expect("a recorded answer longer than the cut, with B's text cut as B cuts it", true, "",
		observed(compareWToB, textW, headB+long[:512]+"… (614 bytes)", recorded(target, long)))
	expect("a B text whose body differs from the recorded answer", false, "compat rule WB-36",
		observed(compareWToB, textW, headB+`{"message":"PR moved"}`, recorded(target, gone)))
	expect("a recorded answer longer than the cut with B's text uncut", false, "compat rule WB-36",
		observed(compareWToB, textW, headB+long, recorded(target, long)))
	expect("an answer recorded for another pull request alone", false, "compat rule WB-36",
		observed(compareWToB, textW, headB+gone, recorded("/repos/acme/r4prunfetch/pulls/9043", gone)))
	expect("the B form on W", false, "", observed(compareWToB, headB+`{"message":"Not Found"}`, headB+gone, recorded(target, gone)))
	expect("the W form on B", false, "", observed(compareWToB, textW, "fetch acme/r4prunfetch PR #9042: pull request not found or gone (status 410)", recorded(target, gone)))
	expect("the rule reached in B-to-H", false, "", observed(compareBToH, textW, headB+gone, recorded(target, gone)))
}

// wtobV3TestWB36Lines holds WB-36 to the error attribute of stream's lines, which the case judges
// by a run-scoped check, exact here, that the entry's path rule must reach before it.
func wtobV3TestWB36Lines(t *testing.T, stream, w, b, head string) {
	exact := func(left, right string) error {
		if left != right {
			return fmt.Errorf("differs outside its window fragments")
		}
		return nil
	}
	compare := func(mode identifierComparisonMode, wText, bText string) identifierComparisonResult {
		observe := func(text string) r4Observation {
			return r4Observation{Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{}, Probes: map[string]int64{},
				Logs: map[string][]r4LogEntry{stream: {wtobFxLogLine("ERROR", "dispatch: delivery reconcile failed", "error", text)}}}
		}
		c := identifierWToBObservationCase{Mode: mode, CaseID: "r4/last-error/repair-shrinks", W: observe(wText), B: observe(bText)}
		var rules identifierWToBRules
		var errs []string
		if err := wtobWB36Observation(&c, &rules); err != nil {
			errs = append(errs, "compat rule: "+err.Error())
		}
		cfg := r4ComparisonConfig{Mode: mode, LogRunScopedAttrs: map[string]func(left, right string) error{stream + ".error": exact}}
		identifierWToBApplyR4(&cfg, identifierWToBObservationRules{Observation: rules}, errs)
		return compareR4ObservationsUnrecorded(c.W, c.B, cfg)
	}
	wtobFxExpect(t, "the recorded line", true, compare(compareWToB, w, b))
	wtobFxExpect(t, "the line in B-to-H", false, compare(compareBToH, w, b))
	wtobFxExpect(t, "the line with another page", false, compare(compareWToB, w, head+"list workflow runs (page 2): status 422: R4P10CAL1REPAIRSHRINKS"))
}

func wtobV3TestWB39(t *testing.T) {
	// The members both builds' /healthz answers carry on a healthy start, and B's missing_streams.
	const w = `{"ok":true,"db":true,"nats":true,"files":null,"signin":null,"service_tokens":null,"github":null,"commit":null,"fleet_commit":null,"schema_version":null,"outbox_publisher":true,"idempotency_keys":true}`
	withStreams := func(body, streams string) string {
		return strings.Replace(body, `"nats":true,`, `"nats":true,"missing_streams":`+streams+`,`, 1)
	}
	build := func(pattern, wBody, bBody string) identifierWToBCase {
		answer := func(win identifierTimeWindow, body string) identifierObservedAnswer {
			a := wtobFxAnswer(http.MethodGet, http.StatusOK, body+"\n", nil, nil, nil)
			a.Window = win
			return a
		}
		return identifierWToBCase{Mode: compareWToB, CaseID: "TestIdentifierRefusalsLive/r4/native/healthz", Answer: "healthz",
			Request: identifierWToBRequest{Method: http.MethodGet, Pattern: pattern, Path: pattern}, W: answer(wtobFxLWin, wBody), B: answer(wtobFxRWin, bBody)}
	}
	recorded := build("/healthz", w, withStreams(w, "[]"))
	wtobFxExpect(t, "the recorded /healthz: B's missing_streams []", true, wtobFxAnswers(compareWToB, recorded, wtobWB39Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB39Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	wtobV3ExpectNamed(t, "the notification stream missing", `B's missing_streams is ["ENVOY_NOTIFICATIONS"]`,
		wtobFxAnswers(compareWToB, build("/healthz", w, withStreams(w, `["ENVOY_NOTIFICATIONS"]`)), wtobWB39Answer))
	wtobV3ExpectNamed(t, "presence unknown", "B's missing_streams is null", wtobFxAnswers(compareWToB, build("/healthz", w, withStreams(w, "null")), wtobWB39Answer))
	wtobFxExpect(t, "another member that differs", false,
		wtobFxAnswers(compareWToB, build("/healthz", w, strings.Replace(withStreams(w, "[]"), `"nats":true`, `"nats":false`, 1)), wtobWB39Answer))
	wtobFxExpect(t, "the member on another route", false, wtobFxAnswers(compareWToB, build("/api/v1/me", w, withStreams(w, "[]")), wtobWB39Answer))
	noRule := func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

	t.Run("metric gauge", func(t *testing.T) {
		// The series of the 13 r4/outputs cases OutputsHarness's collect run at f553142d compared,
		// beside one both builds serve.
		const gauge = `envoy_dispatch_nats_stream_missing{stream="ENVOY_NOTIFICATIONS"}`
		common := map[string]any{`envoy_dispatch_outbox_published_total{topic="notifications"}`: "3"}
		with := func(series, value string) map[string]any {
			attrs := maps.Clone(common)
			attrs[series] = value
			return attrs
		}
		observe := func(wAttrs, bAttrs map[string]any) identifierWToBObservationCase {
			return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/outputs/destination",
				W: r4Observation{Logs: map[string][]r4LogEntry{"metrics": {{Attrs: wAttrs}}}}, B: r4Observation{Logs: map[string][]r4LogEntry{"metrics": {{Attrs: bAttrs}}}}}
		}
		recorded := observe(common, with(gauge, "0"))
		wtobFxExpect(t, "the recorded gauge", true, wtobFxR4(compareWToB, recorded, wtobWB39Observation))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB39Observation))
		wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, recorded, noRule))
		wtobV3ExpectNamed(t, "another value", "is 1, where the entry permits only 0", wtobFxR4(compareWToB, observe(common, with(gauge, "1")), wtobWB39Observation))
		wtobV3ExpectNamed(t, "another label set", "where the entry permits only the label set",
			wtobFxR4(compareWToB, observe(common, with(`envoy_dispatch_nats_stream_missing{stream="OTHER"}`, "0")), wtobWB39Observation))
		wtobV3ExpectNamed(t, "present on W", "W's scrape holds", wtobFxR4(compareWToB, observe(with(gauge, "0"), with(gauge, "0")), wtobWB39Observation))
		wtobFxExpect(t, "another series", false, wtobFxR4(compareWToB, observe(common, with(`envoy_dispatch_other_total`, "0")), wtobWB39Observation))
	})
}

func wtobV3TestWB13(t *testing.T) {
	noRule := func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
	base := map[string]any{"Nats-Msg-Id": []any{"dispatch-7"}}
	with := func(extra map[string]any) map[string]any {
		headers := maps.Clone(base)
		maps.Copy(headers, extra)
		return headers
	}
	stream := map[string]any{"Nats-Expected-Stream": []any{"ENVOY_NOTIFICATIONS"}}
	for _, surface := range []struct{ name, table, caseID, key string }{
		// The headers of the published envelopes of the 19 r4/architecture-failure cases, as
		// PreparedSubsets' runs recorded them: W absent, B ["ENVOY_NOTIFICATIONS"].
		{"published envelope", "published", "r4/architecture-failure/other-source-event", "event_id=7"},
		// The key-only envelope of r4/outputs/outbox-holder's comment event the stream stored, as
		// run 20261221T075957Z-eeb922d96daf-21a1 at B afce0e52 recorded it in every form.
		{"stored envelope", wtobFxStoredEnvelopes, "r4/outputs/outbox-holder/lone-cr", "envelope=0"},
	} {
		t.Run(surface.name, func(t *testing.T) {
			observe := func(table string, wHeaders, bHeaders map[string]any) identifierWToBObservationCase {
				row := func(headers map[string]any) r4TableRow {
					return r4TableRow{Key: surface.key, Columns: map[string]any{"subject": "notifications.dispatch.issue.K-1.comment.created", "headers": headers}}
				}
				return identifierWToBObservationCase{Mode: compareWToB, CaseID: surface.caseID,
					W: r4Observation{Tables: map[string][]r4TableRow{table: {row(wHeaders)}}}, B: r4Observation{Tables: map[string][]r4TableRow{table: {row(bHeaders)}}}}
			}
			recorded := observe(surface.table, base, with(stream))
			wtobFxExpect(t, "the recorded envelope", true, wtobFxR4(compareWToB, recorded, wtobWB13Observation))
			wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB13Observation))
			wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, recorded, noRule))
			wtobFxExpect(t, "WB-39 alone", false, wtobFxR4(compareWToB, recorded, wtobWB39Observation))
			wtobV3ExpectNamed(t, "another header value", `Nats-Expected-Stream is ["OTHER"]`,
				wtobFxR4(compareWToB, observe(surface.table, base, with(map[string]any{"Nats-Expected-Stream": []any{"OTHER"}})), wtobWB13Observation))
			wtobV3ExpectNamed(t, "absent on B", "B's envelope carries no Nats-Expected-Stream", wtobFxR4(compareWToB, observe(surface.table, base, base), wtobWB13Observation))
			wtobV3ExpectNamed(t, "the header on W", "W's envelope carries Nats-Expected-Stream", wtobFxR4(compareWToB, observe(surface.table, with(stream), with(stream)), wtobWB13Observation))
			wtobFxExpect(t, "another header beside it", false,
				wtobFxR4(compareWToB, observe(surface.table, base, with(map[string]any{"Nats-Expected-Stream": []any{"ENVOY_NOTIFICATIONS"}, "Nats-Expected-Last-Sequence": []any{"5"}})), wtobWB13Observation))
			wtobFxExpect(t, "the header on another table", false, wtobFxR4(compareWToB, observe("events", base, with(stream)), wtobWB13Observation))
		})
	}
}

// wtobV3ScrapeCommon is a series both builds serve, which every scrape below holds on each side.
var wtobV3ScrapeCommon = map[string]any{`envoy_dispatch_outbox_published_total{topic="notifications"}`: "3"}

// wtobV3Scrape is r4/outputs/destination/ordinary in a W-to-B comparison whose metrics scrapes
// hold w's and b's series.
func wtobV3Scrape(w, b map[string]any) identifierWToBObservationCase {
	return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/outputs/destination/ordinary",
		W: r4Observation{Logs: map[string][]r4LogEntry{"metrics": {{Attrs: w}}}}, B: r4Observation{Logs: map[string][]r4LogEntry{"metrics": {{Attrs: b}}}}}
}

// wtobV3Series is one scrape's series, from each of parts.
func wtobV3Series(parts ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, part := range parts {
		maps.Copy(out, part)
	}
	return out
}

// wtobV3Histogram is the series of one label set of histogram name as a scrape writes them: the
// bucket of each bound holding its count, its _sum and its _count.
func wtobV3Histogram(name, labels string, bounds []string, counts []int, sum string, count int) map[string]any {
	out := map[string]any{}
	for i, le := range bounds {
		out[name+"_bucket{"+labels+`,le="`+le+`"}`] = strconv.Itoa(counts[i])
	}
	out[name+"_sum{"+labels+"}"] = sum
	out[name+"_count{"+labels+"}"] = strconv.Itoa(count)
	return out
}

func wtobV3TestWB40(t *testing.T) {
	const total, seconds = "envoy_dispatch_github_requests_total", "envoy_dispatch_github_request_seconds"
	noRule := func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
	// The series OutputsHarness's collect run at f553142d recorded on B alone in each of its 13
	// r4/outputs cases: the rate reading's two calls and the webhook redelivery read's one, each
	// signed by the stand-in App's JWT and refused 4xx.
	bounds := []string{"0.05", "0.1", "0.25", "0.5", "1", "2.5", "5", "10", "20", "+Inf"}
	calls := func(caller string, n int) map[string]any {
		out := wtobV3Histogram(seconds, `resource="none",caller="`+caller+`"`, bounds, slices.Repeat([]int{n}, len(bounds)), "0.0042", n)
		out[total+`{installation="app-Iv1.idrefe2e",resource="none",caller="`+caller+`",status_class="4xx"}`] = strconv.Itoa(n)
		return out
	}
	recordedB := wtobV3Series(wtobV3ScrapeCommon, calls("rate_reading", 2), calls("webhook_redelivery", 1))
	recorded := wtobV3Scrape(wtobV3ScrapeCommon, recordedB)
	b := func(edit func(series map[string]any)) identifierWToBObservationCase {
		series := maps.Clone(recordedB)
		edit(series)
		return wtobV3Scrape(wtobV3ScrapeCommon, series)
	}
	const rateBucket = seconds + `_bucket{resource="none",caller="rate_reading",le="0.5"}`
	wtobFxExpect(t, "the recorded series", true, wtobFxR4(compareWToB, recorded, wtobWB40Observation))
	wtobFxExpect(t, "a call under the stand-in's installation token, answered", true, wtobFxR4(compareWToB, b(func(s map[string]any) {
		s[total+`{installation="1",resource="none",caller="api",status_class="2xx"}`] = "1"
	}), wtobWB40Observation))
	for _, caller := range []string{"parent_pull_requests", "merge_state"} {
		wtobFxExpect(t, "a call under B's caller "+caller, true, wtobFxR4(compareWToB, b(func(s map[string]any) {
			maps.Copy(s, calls(caller, 1))
		}), wtobWB40Observation))
	}
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB40Observation))
	wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, recorded, noRule))
	wtobV3ExpectNamed(t, "present on W", "W's scrape holds",
		wtobFxR4(compareWToB, wtobV3Scrape(wtobV3Series(wtobV3ScrapeCommon, calls("rate_reading", 2)), recordedB), wtobWB40Observation))
	wtobV3ExpectNamed(t, "a count's caller outside its set", `names caller "nightly"`, wtobFxR4(compareWToB, b(func(s map[string]any) {
		s[total+`{installation="app-Iv1.idrefe2e",resource="none",caller="nightly",status_class="4xx"}`] = "1"
	}), wtobWB40Observation))
	wtobV3ExpectNamed(t, "a timing's resource outside its set", `names resource "core"`, wtobFxR4(compareWToB, b(func(s map[string]any) {
		maps.Copy(s, wtobV3Histogram(seconds, `resource="core",caller="api"`, bounds, slices.Repeat([]int{1}, len(bounds)), "0.01", 1))
	}), wtobWB40Observation))
	wtobV3ExpectNamed(t, "a count's label set with another label", "has the labels", wtobFxR4(compareWToB, b(func(s map[string]any) {
		s[total+`{installation="app-Iv1.idrefe2e",repo="acme/widgets",resource="none",caller="api",status_class="4xx"}`] = "1"
	}), wtobWB40Observation))
	wtobV3ExpectNamed(t, "a count that is no integer", "where the entry permits only a non-negative integer", wtobFxR4(compareWToB, b(func(s map[string]any) {
		s[total+`{installation="app-Iv1.idrefe2e",resource="none",caller="rate_reading",status_class="4xx"}`] = "1.5"
	}), wtobWB40Observation))
	wtobV3ExpectNamed(t, "a non-monotone bucket", `bucket le="0.5" holds 1, fewer than le="0.25"'s 2`,
		wtobFxR4(compareWToB, b(func(s map[string]any) { s[rateBucket] = "1" }), wtobWB40Observation))
	wtobV3ExpectNamed(t, "a +Inf bucket that is not the _count", "+Inf bucket holds 2, where its _count is 3", wtobFxR4(compareWToB, b(func(s map[string]any) {
		s[seconds+`_count{resource="none",caller="rate_reading"}`] = "3"
	}), wtobWB40Observation))
	wtobV3ExpectNamed(t, "a timing with no _sum", "has no _sum", wtobFxR4(compareWToB, b(func(s map[string]any) {
		delete(s, seconds+`_sum{resource="none",caller="rate_reading"}`)
	}), wtobWB40Observation))
	wtobFxExpect(t, "another series", false, wtobFxR4(compareWToB, b(func(s map[string]any) {
		s[`envoy_dispatch_github_graphql_points_total{installation="app-Iv1.idrefe2e",caller="api"}`] = "0"
	}), wtobWB40Observation))
	t.Run("graphql-pool-waits", func(t *testing.T) {
		// B ccd91893's start adds 0 to each lane, which creates no series (store/pool.go:973-975,
		// internal/metrics/metrics.go:103-106 at B ccd91893): a scrape holds a lane only once a
		// query of it waited.
		const waits = "envoy_dispatch_github_graphql_pool_waits_total"
		lanes := map[string]any{waits + `{lane="targeted"}`: "2", waits + `{lane="bulk"}`: "1"}
		withLanes := func(edit func(series map[string]any)) identifierWToBObservationCase {
			series := wtobV3Series(recordedB, lanes)
			edit(series)
			return wtobV3Scrape(wtobV3ScrapeCommon, series)
		}
		keep := func(map[string]any) {}
		zero := `is 0, where B serves a series of ` + waits + ` only once it counts one`
		wtobFxExpect(t, "no lane series", true, wtobFxR4(compareWToB, wtobV3Scrape(wtobV3ScrapeCommon, recordedB), wtobWB40Observation))
		wtobFxExpect(t, "both lanes that waited beside the recorded calls", true, wtobFxR4(compareWToB, withLanes(keep), wtobWB40Observation))
		wtobFxExpect(t, "one lane that waited", true, wtobFxR4(compareWToB, withLanes(func(s map[string]any) { delete(s, waits+`{lane="targeted"}`) }), wtobWB40Observation))
		wtobFxExpect(t, "the lanes in B-to-H", false, wtobFxR4(compareBToH, withLanes(keep), wtobWB40Observation))
		wtobFxExpect(t, "the lanes with no rule", false, wtobFxR4(compareWToB, withLanes(keep), noRule))
		wtobV3ExpectNamed(t, "the lanes on W", "W's scrape holds",
			wtobFxR4(compareWToB, wtobV3Scrape(wtobV3Series(wtobV3ScrapeCommon, lanes), wtobV3Series(recordedB, lanes)), wtobWB40Observation))
		wtobV3ExpectNamed(t, "both lanes at 0", zero, wtobFxR4(compareWToB, withLanes(func(s map[string]any) {
			s[waits+`{lane="targeted"}`], s[waits+`{lane="bulk"}`] = "0", "0"
		}), wtobWB40Observation))
		wtobV3ExpectNamed(t, "a lane at 0 beside one that waited", zero, wtobFxR4(compareWToB, withLanes(func(s map[string]any) { s[waits+`{lane="bulk"}`] = "0" }), wtobWB40Observation))
		wtobV3ExpectNamed(t, "another lane", `names lane "slow"`, wtobFxR4(compareWToB, withLanes(func(s map[string]any) { s[waits+`{lane="slow"}`] = "1" }), wtobWB40Observation))
		wtobV3ExpectNamed(t, "another label", "has the labels", wtobFxR4(compareWToB, withLanes(func(s map[string]any) {
			s[waits+`{lane="bulk",installation="1"}`] = "1"
		}), wtobWB40Observation))
		wtobV3ExpectNamed(t, "a value that is no integer", "where the entry permits only a non-negative integer",
			wtobFxR4(compareWToB, withLanes(func(s map[string]any) { s[waits+`{lane="targeted"}`] = "0.5" }), wtobWB40Observation))
	})
}

func wtobV3TestWB41(t *testing.T) {
	const name = "envoy_dispatch_http_request_duration_seconds"
	noRule := func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
	bounds := []string{"0.005", "0.01", "0.025", "0.05", "0.075", "0.1", "0.15", "0.2", "0.25", "0.3", "0.4", "0.5", "0.75",
		"1", "1.5", "2", "2.5", "3", "4", "5", "7.5", "10", "15", "20", "30", "60", "+Inf"}
	request := func(method, route, code string, n int) map[string]any {
		counts := slices.Repeat([]int{n}, len(bounds))
		counts[0], counts[1] = 0, 0
		return wtobV3Histogram(name, `method="`+method+`",route="`+route+`",code="`+code+`"`, bounds, counts, "0.0213", n)
	}
	// The requests OutputsHarness's collect run at f553142d recorded on B alone in
	// r4/outputs/destination/ordinary: the stack's sign-in and seed, and the case's ask and answer.
	recordedB := wtobV3Series(wtobV3ScrapeCommon,
		request("GET", "/auth/start", "3xx", 1), request("GET", "/auth/callback", "3xx", 1),
		request("POST", "/api/v1/me/agent-tokens", "2xx", 2), request("POST", "/api/v1/projects", "2xx", 1),
		request("POST", "/api/v1/issues", "2xx", 1), request("POST", "/api/v1/issues/{key}/asks", "2xx", 1),
		request("POST", "/api/v1/asks/{id}/answer", "2xx", 1))
	recorded := wtobV3Scrape(wtobV3ScrapeCommon, recordedB)
	with := func(parts ...map[string]any) identifierWToBObservationCase {
		return wtobV3Scrape(wtobV3ScrapeCommon, wtobV3Series(append([]map[string]any{recordedB}, parts...)...))
	}
	wtobFxExpect(t, "the recorded series", true, wtobFxR4(compareWToB, recorded, wtobWB41Observation))
	wtobFxExpect(t, "an unmatched path under a method no route mounts", true, wtobFxR4(compareWToB, with(request("other", "unmatched", "4xx", 1)), wtobWB41Observation))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB41Observation))
	wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, recorded, noRule))
	wtobV3ExpectNamed(t, "present on W", "W's scrape holds",
		wtobFxR4(compareWToB, wtobV3Scrape(wtobV3Series(wtobV3ScrapeCommon, request("POST", "/api/v1/projects", "2xx", 1)), recordedB), wtobWB41Observation))
	wtobV3ExpectNamed(t, "a method outside its set", `names method "TRACE"`, wtobFxR4(compareWToB, with(request("TRACE", "/api/v1/projects", "4xx", 1)), wtobWB41Observation))
	wtobV3ExpectNamed(t, "a route no router mounts", `names route "/api/v1/nowhere"`, wtobFxR4(compareWToB, with(request("GET", "/api/v1/nowhere", "4xx", 1)), wtobWB41Observation))
	wtobV3ExpectNamed(t, "a status that is no class", `names code "200"`, wtobFxR4(compareWToB, with(request("GET", "/api/v1/projects", "200", 1)), wtobWB41Observation))
	projects := func(edit func(series map[string]any)) identifierWToBObservationCase {
		series := maps.Clone(recordedB)
		edit(series)
		return wtobV3Scrape(wtobV3ScrapeCommon, series)
	}
	const labels = `method="POST",route="/api/v1/projects",code="2xx"`
	wtobV3ExpectNamed(t, "a non-monotone bucket", `bucket le="0.05" holds 0, fewer than le="0.025"'s 1`,
		wtobFxR4(compareWToB, projects(func(s map[string]any) { s[name+"_bucket{"+labels+`,le="0.05"}`] = "0" }), wtobWB41Observation))
	wtobV3ExpectNamed(t, "a +Inf bucket that is not the _count", "+Inf bucket holds 1, where its _count is 2",
		wtobFxR4(compareWToB, projects(func(s map[string]any) { s[name+"_count{"+labels+"}"] = "2" }), wtobWB41Observation))
	wtobV3ExpectNamed(t, "a negative _sum", "where the entry permits only a non-negative number",
		wtobFxR4(compareWToB, projects(func(s map[string]any) { s[name+"_sum{"+labels+"}"] = "-0.1" }), wtobWB41Observation))
	wtobV3ExpectNamed(t, "a histogram with no +Inf bucket", "has no +Inf bucket",
		wtobFxR4(compareWToB, projects(func(s map[string]any) { delete(s, name+"_bucket{"+labels+`,le="+Inf"}`) }), wtobWB41Observation))
	wtobFxExpect(t, "another series", false, wtobFxR4(compareWToB, with(map[string]any{"envoy_dispatch_http_requests_in_flight": "0"}), wtobWB41Observation))
}

func wtobV3TestWB42(t *testing.T) {
	// The seed upload of r4/outputs/key-paths/control/ordinary as OutputsHarness's collect run at
	// f553142d recorded it: each window adds the document's first version, and W's alone the
	// version's display tree, keyed by the markdown's SHA-256 at W's parser version 8.
	const markdown = "# D11 control\n"
	const sum = `\xb6ea24a7a623cf6fa29ee829ec8996d38f4a7284bdb8db546e96ae16106a9efd`
	const tree = `\x7b2274797065223a22646f63222c22636f6e74656e74223a5b7b2274797065223a2268656164696e67222c22636f6e74656e74223a5b7b2274797065223a2274657874222c2274657874223a2244313120636f6e74726f6c227d5d7d5d7d`
	at := wtobFxLWin.Start.Add(170 * time.Millisecond).Format(time.RFC3339Nano)
	version := func(text string) r4TableRow {
		return wtobFxRow("id=v-1", "added", nil, map[string]any{"id": "v-1", "artifact_id": "d-1", "number": wtobFxNum(1), "markdown": text})
	}
	treeRow := func(sum string, mode, parser int64, at string) r4TableRow {
		return wtobFxRow(fmt.Sprintf("sum=%s,mode=%d,version=%d", sum, mode, parser), "added", nil,
			map[string]any{"sum": sum, "mode": wtobFxNum(mode), "version": wtobFxNum(parser), "tree": tree, "created_at": at})
	}
	build := func(wTrees, bTrees []r4TableRow, extra map[string][]r4TableRow) identifierWToBCase {
		wTables := map[string][]r4TableRow{"artifact_versions": {version(markdown)}}
		bTables := map[string][]r4TableRow{"artifact_versions": {version(markdown)}}
		if wTrees != nil {
			wTables["text_trees"] = wTrees
		}
		if bTrees != nil {
			bTables["text_trees"] = bTrees
		}
		maps.Copy(wTables, extra)
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/outputs/key-paths/control/ordinary", Answer: "setup:upload",
			W: wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxLWin, wTables, nil, nil), nil),
			B: wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxRWin, bTables, nil, nil), nil)}
	}
	own := []r4TableRow{treeRow(sum, 0, 8, at)}
	recorded := build(own, nil, nil)
	wtobFxExpect(t, "the version's tree on W alone", true, wtobFxEffects(compareWToB, recorded, wtobWB42Answer))
	// refusal-build's r01-post-api-v1-projects-key-artifacts-* uploads, as the pairing census's
	// r01-post-3 shard recorded them: B's capture read text_trees and its window changed no row.
	// W keeps the table with its tree taken out, so the two tables' presence compares equal.
	readEmpty := build(own, []r4TableRow{}, nil)
	wtobFxExpect(t, "the version's tree on W beside B's read table that holds no row", true, wtobFxEffects(compareWToB, readEmpty, wtobWB42Answer))
	wtobV3ExpectNamed(t, "B's read table without the rule", "table:text_trees", wtobFxEffects(compareWToB, readEmpty))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB42Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	wtobFxExpect(t, "another table", false, wtobFxEffects(compareWToB, build(own, nil,
		map[string][]r4TableRow{"text_tree_rebuild": {wtobFxRow("version=8", "added", nil, map[string]any{"version": wtobFxNum(8), "done": false})}}), wtobWB42Answer))
	wtobV3ExpectNamed(t, "a W row of another version", "is the tree of no version the write stored",
		wtobFxEffects(compareWToB, build([]r4TableRow{treeRow(`\x`+strings.Repeat("ab", 32), 0, 8, at)}, nil, nil), wtobWB42Answer))
	wtobV3ExpectNamed(t, "a B row", "where the entry permits B none",
		wtobFxEffects(compareWToB, build(own, []r4TableRow{treeRow(sum, 0, 10, wtobFxRWin.Start.Add(time.Second).Format(time.RFC3339Nano))}, nil), wtobWB42Answer))
	wtobV3ExpectNamed(t, "more than one W row for the version", "more than one row for one version's text",
		wtobFxEffects(compareWToB, build([]r4TableRow{treeRow(sum, 0, 8, at), treeRow(sum, 1, 8, at)}, nil, nil), wtobWB42Answer))
	wtobV3ExpectNamed(t, "a tree at another parser version", "is not the version's latest-mode tree at version 8",
		wtobFxEffects(compareWToB, build([]r4TableRow{treeRow(sum, 0, 10, at)}, nil, nil), wtobWB42Answer))
	wtobV3ExpectNamed(t, "a tree stored outside W's window", "outside W's window",
		wtobFxEffects(compareWToB, build([]r4TableRow{treeRow(sum, 0, 8, wtobFxLWin.End.Add(time.Second).Format(time.RFC3339Nano))}, nil, nil), wtobWB42Answer))
	noVersion := build(own, nil, nil)
	delete(noVersion.W.RequestEffects.Tables, "artifact_versions")
	delete(noVersion.B.RequestEffects.Tables, "artifact_versions")
	wtobFxExpect(t, "a window that stored no version", false, wtobFxEffects(compareWToB, noVersion, wtobWB42Answer))
}

func wtobV3TestWB10a(t *testing.T) {
	// The comment event of r4/outputs/outbox-holder as OutputsHarness3's runs at B e8e1d26b stored
	// it: W's stream holds the key-only envelope, and B's that one and its project-keyed copy.
	keyOnly := contracts.LegacyDispatchIssueSubject("K-1", "comment.created")
	project := contracts.DispatchIssueSubject("P1", "K-1", "comment.created")
	event := func(dests ...string) r4TableRow {
		listed := make([]any, len(dests))
		for i, d := range dests {
			listed[i] = d
		}
		return r4TableRow{Key: "id=7", Columns: map[string]any{"id": json.Number("7"), "type": "comment.created", "issue_key": "K-1", "published_destinations": listed}}
	}
	envelope := func(place int, subject, msgID string, payload map[string]any) r4TableRow {
		return r4TableRow{Key: fmt.Sprintf("envelope=%d", place), Columns: map[string]any{
			"subject": subject,
			"headers": map[string]any{"Nats-Msg-Id": []any{msgID}, "Nats-Expected-Stream": []any{"ENVOY_NOTIFICATIONS"}},
			"data":    map[string]any{"source": "dispatch", "source_event_id": "7", "event_id": "dispatch-7", "topic": subject, "payload": payload},
		}}
	}
	payload := map[string]any{"id": "c-1", "body": "D32 outbox event on role-routed issue"}
	legacy := envelope(0, keyOnly, "dispatch-7", payload)
	copied := envelope(1, project, bus.ForwardMsgID("dispatch-7", project), payload)
	observe := func(bEnvelopes ...r4TableRow) identifierWToBObservationCase {
		return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/outputs/outbox-holder/ordinary",
			W: r4Observation{Tables: map[string][]r4TableRow{"events": {event(keyOnly)}, wtobFxStoredEnvelopes: {legacy}}},
			B: r4Observation{Tables: map[string][]r4TableRow{"events": {event(keyOnly, project)}, wtobFxStoredEnvelopes: bEnvelopes}}}
	}
	noRule := func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
	recorded := observe(legacy, copied)
	wtobFxExpect(t, "the project-keyed copy B stored", true, wtobFxR4(compareWToB, recorded, wtobWB10aObservation))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB10aObservation))
	wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, recorded, noRule))
	wtobV3ExpectNamed(t, "an extra envelope on another subject", "B's envelopes once its project-keyed copies are taken out",
		wtobFxR4(compareWToB, observe(legacy, copied, envelope(2, "notifications.dispatch.issue.K-1.other", "dispatch-7:other", payload)), wtobWB10aObservation))
	second := envelope(2, project, bus.ForwardMsgID("dispatch-7", project), payload)
	wtobV3ExpectNamed(t, "two extra envelopes", "B stored 2 envelopes of event 7 on its project-keyed subject",
		wtobFxR4(compareWToB, observe(legacy, copied, second), wtobWB10aObservation))
	wtobV3ExpectNamed(t, "a payload that differs", "the project-keyed copy's envelope is not the key-only one's",
		wtobFxR4(compareWToB, observe(legacy, envelope(1, project, bus.ForwardMsgID("dispatch-7", project), map[string]any{"id": "c-1", "body": "another"})), wtobWB10aObservation))
	wtobV3ExpectNamed(t, "a copy whose Nats-Msg-Id names the key-only subject", "Nats-Msg-Id is not its event's on its subject",
		wtobFxR4(compareWToB, observe(legacy, envelope(1, project, "dispatch-7", payload)), wtobWB10aObservation))
}

// wtobV3MigrationSets is W's and B's migration sets as testdata/identifier-refusals/
// wtob-migration-sets.json records them, read from W's signed build's commit and from B's.
func wtobV3MigrationSets(t *testing.T) (w, b wtobMigrationSet) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "identifier-refusals", "wtob-migration-sets.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sets struct{ W, B wtobMigrationSet }
	if err := json.Unmarshal(data, &sets); err != nil {
		t.Fatal(err)
	}
	if sets.W.Commit != "6cece6d2631cdcae657df24b08c873a9acc6e08d" || sets.B.Commit != "d00d0711341df8d9c0551ca3261a506646c8ac75" {
		t.Fatalf("the migration sets are W %s and B %s, want W's signed build 6cece6d2 and B d00d0711", sets.W.Commit, sets.B.Commit)
	}
	return sets.W, sets.B
}

// with is s with one more migration.
func (s wtobMigrationSet) with(name string, statements wtobMigrationStatements) wtobMigrationSet {
	out := wtobMigrationSet{Commit: s.Commit, Migrations: maps.Clone(s.Migrations)}
	out.Migrations[name] = statements
	return out
}

// wtobV3TestWB49 holds W's lack of the kept backlink counts' tables to WB-49: W's and B's migration
// sets leave no absence of its family unexplained, and WB-43 judges none of it; the judge fails by
// name in B-to-H, where B's set lacks 848e8ab9fd's migration and where a W migration creates one of
// its tables, and names a fifth backlink_* table. B's tables that W's window lacks are taken out of
// B's side, each recorded with WB-49, and the same take-out fails in B-to-H, with no rule and where
// W's window holds the table.
func wtobV3TestWB49(t *testing.T) {
	const file = "20261221015400_backlink_counts.up.sql"
	w, b := wtobV3MigrationSets(t)
	if unexplained, err := wtobWB49Judge(compareWToB, w, b); err != nil || len(unexplained) != 0 {
		t.Fatalf("W's and B's migration sets: unexplained %v, error %v; want WB-49 to explain every absence of its family", unexplained, err)
	}
	if !slices.Contains(wtobSchemaAbsences(w, b), "backlink_counts") {
		t.Fatal("with no rule, W's lack of backlink_counts must be named")
	}
	extra := b.with("20261222000000_backlink_extra.up.sql", wtobMigrationStatements{Creates: []string{"backlink_extra"}})
	if unexplained, err := wtobWB43Judge(compareWToB, w, extra); err != nil || len(unexplained) != 0 {
		t.Fatalf("WB-43 must judge none of WB-49's family, got %v %v", unexplained, err)
	}
	if unexplained, err := wtobWB49Judge(compareWToB, w, extra); err != nil || !slices.Equal(unexplained, []string{"backlink_extra"}) {
		t.Fatalf("a fifth backlink_* table must be named, got %v %v", unexplained, err)
	}
	if _, err := wtobWB49Judge(compareBToH, w, b); err == nil || !strings.Contains(err.Error(), "WB-49 judges W's schema against B's, not a b-to-h comparison") {
		t.Fatalf("the same rule in B-to-H must fail by name, got %v", err)
	}
	missing := wtobMigrationSet{Commit: b.Commit, Migrations: maps.Clone(b.Migrations)}
	delete(missing.Migrations, file)
	if _, err := wtobWB49Judge(compareWToB, w, missing); err == nil || !strings.Contains(err.Error(), "WB-49: 848e8ab9fd's migration "+file+" is not in B's set less W's") {
		t.Fatalf("B's set without 848e8ab9fd's migration must fail naming WB-49, got %v", err)
	}
	created := w.with("20261201000000_backlink_counts_early.up.sql", wtobMigrationStatements{Creates: []string{"backlink_counts"}})
	if _, err := wtobWB49Judge(compareWToB, created, b); err == nil || !strings.Contains(err.Error(), "WB-49: W's migration 20261201000000_backlink_counts_early.up.sql creates backlink_counts") {
		t.Fatalf("a W migration that creates one of the tables must fail naming WB-49, got %v", err)
	}

	count := wtobFxRow("target_kind=ask,target_id=0b6f1e52-7c3a-4d8e-9f10-2a3b4c5d6e7f", "added", nil, map[string]any{
		"target_kind": "ask", "target_id": "0b6f1e52-7c3a-4d8e-9f10-2a3b4c5d6e7f", "definition": "d", "storage": "s",
		"count": json.Number("0"), "keys": []any{}, "deltas": []any{}, "counted_at": wtobFxRWin.Start.Add(time.Second).Format(time.RFC3339Nano)})
	build := func(mode identifierComparisonMode, wHolds bool) identifierWToBCase {
		wTables := map[string][]r4TableRow{"issues": {}}
		bTables := map[string][]r4TableRow{"issues": {}, "backlink_counts": {count}, "backlink_marks": {}, "backlink_pending": {}, "backlink_count_epochs": {}}
		if wHolds {
			wTables["backlink_counts"] = []r4TableRow{}
		}
		return identifierWToBCase{Mode: mode, CaseID: "refusal-build/r01-post-api-v1-issues-key-asks-actor-id/ordinary", Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/asks", Path: "/api/v1/issues/K7-1/asks", Credential: credSharedAgent},
			W:       wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxLWin, wTables, nil, nil), nil),
			B:       wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxRWin, bTables, nil, nil), nil)}
	}
	res := wtobFxEffects(compareWToB, build(compareWToB, false), wtobWB49Answer)
	wtobFxExpect(t, "B's four tables beside W's window that lacks them", true, res)
	recorded := 0
	for _, binding := range res.Bindings {
		if strings.Contains(binding.Source, "WB-49: W's schema lacks the table (848e8ab9fd") {
			recorded++
		}
	}
	if recorded != 4 {
		t.Errorf("each of the four tables must be recorded with WB-49, got %d records: %+v", recorded, res.Bindings)
	}
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, build(compareBToH, false), wtobWB49Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, build(compareWToB, false)))
	wtobFxExpect(t, "W's window holding backlink_counts", false, wtobFxEffects(compareWToB, build(compareWToB, true), wtobWB49Answer))
}

// wtobV3TestWB45 holds the commit-set refusals to WB-45: each step commit form W and B refuse,
// on either commit, passes with W's and B's rule texts, its answer and its fresh key's stored copy,
// and the same rules fail in B-to-H and with no rule; another word change, W's words on B, B's
// words on W, another field or value, a length off by one, a member B adds and B's stored copy in
// W's words each fail naming WB-45, and another route takes no rule.
func wtobV3TestWB45(t *testing.T) {
	const (
		key     = "r4-stepinput-fresh-step-commit"
		pattern = "/api/v2/issues/{key}/steps/{id}/commit-set"
		path    = "/api/v2/issues/IDRF-1/steps/5b0f4f1e-8d2a-5c3e-9a41-0c6e2f7d8b19/commit-set"
		wWords  = "40 lowercase hexadecimal digits"
		bWords  = "40 lowercase hex characters, or 64 for a SHA-256 repository"
	)
	// prefixed is a refusal whose error text starts with prefix; refusal is the one each build
	// writes, under ErrStepInput's "step input: ".
	prefixed := func(prefix, field, value, words string) string {
		text, err := json.Marshal(map[string]string{"code": "STEP_INPUT", "error": prefix + fmt.Sprintf("%s %q is not a commit: %s", field, value, words)})
		if err != nil {
			t.Fatal(err)
		}
		return string(text) + "\n"
	}
	refusal := func(field, value, words string) string {
		return prefixed("step input: ", field, value, words)
	}
	// pair is one W and B refusal: bLength and bStored, where set, are the Content-Length B sends
	// and the answer its key stores, in place of its body's.
	type pair struct {
		mode                  identifierComparisonMode
		pattern, field, value string
		w, b, bStored         string
		bLength               int
		replay                identifierWToBReplay
	}
	build := func(p pair) identifierWToBCase {
		body, err := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": "legion-daemon:IDRF"}, "task": "default", "step": 1,
			"kind": "step", "role": "implementer", "type": "implementation", "generation": 1, p.field: p.value})
		if err != nil {
			t.Fatal(err)
		}
		row := func(stored string) map[string][]r4TableRow {
			return map[string][]r4TableRow{"request_keys": {wtobFxRow("idempotency_key="+key, "added", nil,
				map[string]any{"idempotency_key": key, "status": json.Number("400"), "response": identifierEffectPayload([]byte(stored))})}}
		}
		header := func(length int) http.Header {
			return http.Header{"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(length)}}
		}
		bLength, bStored := p.bLength, p.bStored
		if bLength == 0 {
			bLength = len(p.b)
		}
		if bStored == "" {
			bStored = p.b
		}
		return identifierWToBCase{Mode: p.mode, CaseID: "r4/refusal/write-ids/fresh/step-commit", Answer: "ans",
			Request: identifierWToBRequest{Method: http.MethodPut, Pattern: p.pattern, Path: path, Body: body, IdempotencyKey: key,
				Credential: credSharedAgent, Replay: p.replay, KeyOrigin: p.replay},
			W: wtobFxAnswer(http.MethodPut, http.StatusBadRequest, p.w, header(len(p.w)), wtobFxDelta(wtobFxLWin, row(p.w), nil, nil), nil),
			B: wtobFxAnswer(http.MethodPut, http.StatusBadRequest, p.b, header(bLength), wtobFxDelta(wtobFxRWin, row(bStored), nil, nil), nil)}
	}
	recorded := func(field, value string) pair {
		return pair{mode: compareWToB, pattern: pattern, field: field, value: value, w: refusal(field, value, wWords), b: refusal(field, value, bWords)}
	}
	named := func(name, want string, res identifierComparisonResult) {
		t.Helper()
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, want) }) {
			t.Errorf("%s must fail naming %q: %v", name, want, res.Differences)
		}
	}

	forms := []struct{ name, value string }{
		{"lone-cr", "SIP07AA\rSIP07BB"}, {"mixed", "SIP07MXAA\rSIP07MXMID\r\nSIP07MXBB"}, {"lf", "SIP07LFAA\nSIP07LFBB"},
		{"crlf", "SIP07CLAA\r\nSIP07CLBB"}, {"literal", `SIP07BSAA\r SIP07BSBB`}, {"ordinary", "SIP07ORDAA SIP07ORDBB"},
	}
	for _, field := range []string{"start_commit", "end_commit"} {
		for _, form := range forms {
			p := recorded(field, form.value)
			if n := len(p.b) - len(p.w); n != 28 {
				t.Fatalf("%s/%s: B's refusal is %d bytes longer than W's, want the words' 28", field, form.name, n)
			}
			res := wtobFxAnswers(compareWToB, build(p), wtobWB45Answer)
			wtobFxExpect(t, field+"/"+form.name, true, res)
			if bound := slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool { return b.Source == "WB-45" && b.Path == "$.error" }); !bound {
				t.Errorf("%s/%s: the pair must record WB-45's binding of $.error, got %+v", field, form.name, res.Bindings)
			}
		}
	}
	ordinary := recorded("start_commit", "SIP07ORDAA SIP07ORDBB")
	loneCR := recorded("start_commit", "SIP07AA\rSIP07BB")
	toHead := func(p pair) pair {
		p.mode = compareWToH
		return p
	}
	wtobFxExpect(t, "the ordinary form W-to-H", true, wtobFxAnswers(compareWToH, build(toHead(ordinary)), wtobWB45Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, build(loneCR), wtobWB45Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, build(loneCR)))
	wtobFxExpect(t, "a repeat of W's key, which B answers with W's bytes", true, wtobFxAnswers(compareWToB, build(func() pair {
		p := loneCR
		p.b, p.replay = p.w, wtobReplayWCreated
		return p
	}()), wtobWB45Answer))

	near := func(edit func(*pair)) identifierWToBCase {
		p := loneCR
		edit(&p)
		return build(p)
	}
	for _, tc := range []struct {
		name, want string
		c          identifierWToBCase
	}{
		{"another word change on B", "WB-45 requires B's refusal of start_commit to be B's text",
			near(func(p *pair) { p.b = refusal(p.field, p.value, "40 lowercase hex characters") })},
		{"W's words on B", "WB-45 requires B's refusal of start_commit to be B's text", near(func(p *pair) { p.b = p.w })},
		{"B's words on W", "WB-45 requires W's refusal of start_commit to be W's text", near(func(p *pair) { p.w = p.b })},
		{"another field on B", "WB-45 requires B's refusal of start_commit to be B's text",
			near(func(p *pair) { p.b = refusal("end_commit", p.value, bWords) })},
		{"another value on B", "WB-45 requires B's refusal of start_commit to be B's text",
			near(func(p *pair) { p.b = refusal(p.field, p.value+"X", bWords) })},
		{"a Content-Length one byte off on B", "compat rule WB-45 header:Content-Length", near(func(p *pair) { p.bLength = len(p.b) + 1 })},
		{"a member B adds", "WB-45 requires B's", near(func(p *pair) { p.b = strings.Replace(p.b, `{`, `{"hint":"x",`, 1) })},
		{"B's stored copy in W's words", "stored answer: WB-45 requires B's refusal of start_commit to be B's text", near(func(p *pair) { p.bStored = p.w })},
		{"the head naming the lone-CR value as B does, W-to-H", "WB-45 requires B's refusal of start_commit to be B's text",
			build(toHead(loneCR))},
		{"both refusals without the step input prefix", "WB-45 requires W's refusal of start_commit to be W's text",
			near(func(p *pair) {
				p.w, p.b = prefixed("", p.field, p.value, wWords), prefixed("", p.field, p.value, bWords)
			})},
		{"W's refusal without the step input prefix", "WB-45 requires W's refusal of start_commit to be W's text",
			near(func(p *pair) { p.w = prefixed("", p.field, p.value, wWords) })},
		{"B's refusal without the step input prefix", "WB-45 requires B's refusal of start_commit to be B's text",
			near(func(p *pair) { p.b = prefixed("", p.field, p.value, bWords) })},
		{"B's refusal under another prefix", "WB-45 requires B's refusal of start_commit to be B's text",
			near(func(p *pair) { p.b = prefixed("attestation input: ", p.field, p.value, bWords) })},
	} {
		named(tc.name, tc.want, wtobFxAnswers(tc.c.Mode, tc.c, wtobWB45Answer))
	}
	anotherRoute := near(func(p *pair) { p.pattern = "/api/v2/issues/{key}/steps/{id}" })
	if res := wtobFxAnswers(compareWToB, anotherRoute, wtobWB45Answer); res.Equal ||
		slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool { return b.Source == "WB-45" }) {
		t.Errorf("another route must take no WB-45 rule and fail: %v", res.Differences)
	}
}

// wtobV3TestWB43Journal holds W's answer to the merge bot's journal to WB-43: W's router 404 is
// recorded as W's absence of the route, and each other answer fails naming the entry.
func wtobV3TestWB43Journal(t *testing.T) {
	routerAnswer := `{"code":"NO_ROUTE","error":"no route for GET /api/v2/merge-bot/journal","hint":"GET /api/v2 lists every route"}` + "\n"
	record, err := wtobWB43JournalAbsence(http.StatusNotFound, []byte(routerAnswer))
	if err != nil || record.Path != "route:GET /api/v2/merge-bot/journal" || record.Kind != "w-absence" || !strings.HasPrefix(record.Source, "WB-43: W mounts no merge-bot route") {
		t.Fatalf("W's router 404 must be recorded as WB-43's absence of the route, got %+v, %v", record, err)
	}
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"journal-on-w", http.StatusOK, `{"entries":[]}` + "\n"},
		{"v1-not-found", http.StatusNotFound, `{"code":"NOT_FOUND","error":"no route for GET /api/v2/merge-bot/journal","hint":"GET /api/v1 lists every route"}` + "\n"},
		{"another-path", http.StatusNotFound, strings.Replace(routerAnswer, "journal", "shadow", 1)},
		{"another-member", http.StatusNotFound, strings.Replace(routerAnswer, `}`, `,"route":"journal"}`, 1)},
		{"route-refusal", http.StatusNotFound, `{"code":"FEATURE_OFF","error":"this Dispatch holds no merge bot records"}` + "\n"},
		{"not-json", http.StatusNotFound, "404 page not found\n"},
	} {
		_, err := wtobWB43JournalAbsence(tc.status, []byte(tc.body))
		if err == nil || !strings.HasPrefix(err.Error(), "WB-43: W answered GET /api/v2/merge-bot/journal with "+strconv.Itoa(tc.status)) {
			t.Errorf("%s: W's answer must fail naming WB-43 and its status, got %v", tc.name, err)
		}
	}
}

func wtobV3TestWB43(t *testing.T) {
	t.Run("journal", wtobV3TestWB43Journal)
	w, b := wtobV3MigrationSets(t)
	if unexplained, err := wtobWB43Judge(compareWToB, w, b); err != nil || len(unexplained) != 0 {
		t.Fatalf("W's and B's migration sets: unexplained %v, error %v; want WB-43 to explain every absence", unexplained, err)
	}
	if absences := wtobSchemaAbsences(w, b); len(absences) == 0 {
		t.Fatal("with no rule, W's lack of the merge bot's tables must be named")
	} else {
		t.Logf("no-rule control: %d absences named, among them %v", len(absences), absences[:3])
	}
	if _, err := wtobWB43Judge(compareBToH, w, b); err == nil || !strings.Contains(err.Error(), "not a b-to-h comparison") {
		t.Fatalf("the same rule in B-to-H must fail by name, got %v", err)
	}
	created := w.with("20261201000000_merge_bot_groups_early.up.sql", wtobMigrationStatements{Creates: []string{"merge_bot_groups"}})
	if _, err := wtobWB43Judge(compareWToB, created, b); err == nil || !strings.Contains(err.Error(), "creates merge_bot_groups, a table the entry says W's schema lacks") {
		t.Fatalf("a W migration that creates one of the tables must fail by name, got %v", err)
	}
	extraTable := b.with("20261221000000_merge_bot_extra.up.sql", wtobMigrationStatements{Creates: []string{"merge_bot_extra"}})
	if unexplained, err := wtobWB43Judge(compareWToB, w, extraTable); err != nil || !slices.Equal(unexplained, []string{"merge_bot_extra"}) {
		t.Fatalf("a table outside the set must be named, got %v %v", unexplained, err)
	}
	extraColumn := b.with("20261221000001_merge_window_repositories_extra.up.sql", wtobMigrationStatements{Adds: []string{"merge_window_repositories.extra"}})
	if unexplained, err := wtobWB43Judge(compareWToB, w, extraColumn); err != nil || !slices.Equal(unexplained, []string{"merge_window_repositories.extra"}) {
		t.Fatalf("a column outside the set must be named, got %v %v", unexplained, err)
	}
	missing := wtobMigrationSet{Commit: b.Commit, Migrations: maps.Clone(b.Migrations)}
	delete(missing.Migrations, "20261218172426_merge_bot_merges.up.sql")
	if _, err := wtobWB43Judge(compareWToB, w, missing); err == nil || !strings.Contains(err.Error(), "20065cea41's migration 20261218172426_merge_bot_merges.up.sql is not in B's set less W's") {
		t.Fatalf("a migration of the entry missing from B's set must fail by name, got %v", err)
	}
	const refusals = "20261221010251_merge_bot_merges_refusals.up.sql"
	noRefusedAt := b.with(refusals, wtobMigrationStatements{Adds: []string{"merge_bot_merges.refused_kind", "merge_bot_merges.failure_posted_at"}})
	if _, err := wtobWB43Judge(compareWToB, w, noRefusedAt); err == nil || !strings.Contains(err.Error(), "WB-43: 9d2a3f77f6's migration "+refusals+" adds no column merge_bot_merges.refused_at") {
		t.Fatalf("B's set whose %s lacks merge_bot_merges.refused_at must fail naming 9d2a3f77f6, got %v", refusals, err)
	}
	noClaims := wtobMigrationSet{Commit: b.Commit, Migrations: maps.Clone(b.Migrations)}
	delete(noClaims.Migrations, "20261221220000_merge_bot_pull_request_claims.up.sql")
	if _, err := wtobWB43Judge(compareWToB, w, noClaims); err == nil || !strings.Contains(err.Error(), "06895a7b63's migration 20261221220000_merge_bot_pull_request_claims.up.sql is not in B's set less W's") {
		t.Fatalf("B's set without the claims' migration must fail naming 06895a7b63, got %v", err)
	}
	const runner = "20261222054128_merge_bot_runner_events.up.sql"
	threeRunnerTables := b.with(runner, wtobMigrationStatements{Creates: []string{"merge_bot_runner_event_positions", "merge_bot_runner_events", "merge_bot_runner_events_parked"}})
	if _, err := wtobWB43Judge(compareWToB, w, threeRunnerTables); err == nil || !strings.Contains(err.Error(), "WB-43: 629b2dfbb7's migration "+runner+" creates no table merge_bot_runner_event_failures") {
		t.Fatalf("B's set whose %s lacks merge_bot_runner_event_failures must fail naming 629b2dfbb7, got %v", runner, err)
	}
	const private, forcePushes = "20261222135801_merge_window_repositories_private.up.sql", "20261222175400_merge_window_base_force_pushes.up.sql"
	noPrivate := wtobMigrationSet{Commit: b.Commit, Migrations: maps.Clone(b.Migrations)}
	delete(noPrivate.Migrations, private)
	if _, err := wtobWB43Judge(compareWToB, w, noPrivate); err == nil || !strings.Contains(err.Error(), "WB-43: 58b8850a58's migration "+private+" is not in B's set less W's") {
		t.Fatalf("B's set without %s must fail naming 58b8850a58, got %v", private, err)
	}
	oneForcePushTable := b.with(forcePushes, wtobMigrationStatements{Creates: []string{"merge_window_base_force_pushes"}})
	if _, err := wtobWB43Judge(compareWToB, w, oneForcePushTable); err == nil || !strings.Contains(err.Error(), "WB-43: 5c6a79d7ef's migration "+forcePushes+" creates no table merge_window_file_bootstrap_budget") {
		t.Fatalf("B's set whose %s lacks merge_window_file_bootstrap_budget must fail naming 5c6a79d7ef, got %v", forcePushes, err)
	}
	if absences := wtobSchemaAbsences(w, b); !slices.Contains(absences, "merge_window_repositories.private") || !slices.Contains(absences, "merge_window_base_force_pushes") ||
		!slices.Contains(absences, "merge_window_file_bootstrap_budget") {
		t.Fatalf("with no rule, W's lack of the B'' merge window table and columns must be named, got %v", absences)
	}
	journalKept := wtobMigrationSet{Commit: b.Commit, Migrations: maps.Clone(b.Migrations)}
	delete(journalKept.Migrations, "20261221220100_merge_bot_drop_person_order_journal.up.sql")
	if unexplained, err := wtobWB43Judge(compareWToB, w, journalKept); err != nil || !slices.Equal(unexplained, []string{"merge_bot_person_order_journal"}) {
		t.Fatalf("B's set that keeps merge_bot_person_order_journal must name it unexplained, since 1c7439509c drops it, got %v %v", unexplained, err)
	}
	records := wtobWB43Records([]string{"merge_bot_groups", "merge_window_post_attempts", "merge_bot_staging_left"})
	if len(records) != 2 || records[0].Path != "table:merge_bot_groups" || !strings.HasPrefix(records[0].Source, "WB-43: W's schema lacks the table (67d27b26a9") ||
		records[1].Path != "table:merge_bot_staging_left" {
		t.Fatalf("the records must name WB-43 for the tables W lacks alone, got %+v", records)
	}
}

func wtobV3TestWB48(t *testing.T) {
	pass := func(table string, w, b []r4TableRow) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/github/permanent-jobs/interior-and-split-crlf/interior-cr", Answer: "window:pass",
			W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{table: w}, nil, nil), nil),
			B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{table: b}, nil, nil), nil)}
	}
	with := func(image map[string]any, members ...any) map[string]any {
		out := maps.Clone(image)
		for i := 0; i+1 < len(members); i += 2 {
			out[members[i].(string)] = members[i+1]
		}
		return out
	}
	without := func(image map[string]any, member string) map[string]any {
		out := maps.Clone(image)
		delete(out, member)
		return out
	}
	run := func(complete bool) map[string]any {
		return map[string]any{"repo": "acme/r4permjobs", "run_id": wtobFxNum(8101), "run_attempt": wtobFxNum(2), "jobs_complete": complete,
			"jobs_unfetchable_reason": "list jobs of acme/r4permjobs run 8101 (page 1): workflow run not found or gone: status 404: PERMJOBAA"}
	}
	runs := func(w, b map[string]any) identifierWToBCase {
		return pass("delivery_runs", []r4TableRow{wtobFxRow("repo=acme/r4permjobs,run_id=8101", "changed", w, w)},
			[]r4TableRow{wtobFxRow("repo=acme/r4permjobs,run_id=8101", "changed", b, b)})
	}
	wtobFxExpect(t, "the recorded run: null where no jobs write landed", true,
		wtobFxEffects(compareWToB, runs(run(false), with(run(false), "jobs_complete_attempt", nil)), wtobWB48Answer))
	wtobFxExpect(t, "a run whose jobs were written for its attempt", true,
		wtobFxEffects(compareWToB, runs(run(true), with(run(true), "jobs_complete_attempt", wtobFxNum(2))), wtobWB48Answer))
	wtobFxExpect(t, "the run in B-to-H", false, wtobFxEffects(compareBToH, runs(run(false), with(run(false), "jobs_complete_attempt", nil)), wtobWB48Answer))
	wtobFxExpect(t, "the run with no rule", false, wtobFxEffects(compareWToB, runs(run(false), with(run(false), "jobs_complete_attempt", nil))))
	for name, tc := range map[string]struct {
		w, b map[string]any
		want string
	}{
		"a non-null where null is predicted":   {run(false), with(run(false), "jobs_complete_attempt", wtobFxNum(2)), "where WB-48 predicts null"},
		"a value other than the predicted one": {run(true), with(run(true), "jobs_complete_attempt", wtobFxNum(1)), "where WB-48 predicts 2"},
		"the column on W": {with(run(false), "jobs_complete_attempt", nil), with(run(false), "jobs_complete_attempt", wtobFxNum(2)),
			"W's delivery_runs row holds jobs_complete_attempt"},
	} {
		res := wtobFxEffects(compareWToB, runs(tc.w, tc.b), wtobWB48Answer)
		wtobV3ExpectNamed(t, name, "compat rule WB-48", res)
		wtobV3ExpectNamed(t, name, tc.want, res)
	}

	pr := map[string]any{"repo": "acme/r4prunfetch", "number": wtobFxNum(9042), "attribution_title_keys": nil, "attribution_inputs_stale": false,
		"unfetchable_reason": "fetch acme/r4prunfetch PR #9042: pull request not found or gone (status 404)"}
	added := with(pr, "attribution_head_repo", nil, "attribution_gone_since", nil, "attribution_retry_after", nil)
	prs := func(w, b map[string]any) identifierWToBCase {
		return pass("delivery_pull_requests", []r4TableRow{wtobFxRow("repo=acme/r4prunfetch,number=9042", "changed", w, w)},
			[]r4TableRow{wtobFxRow("repo=acme/r4prunfetch,number=9042", "changed", b, b)})
	}
	wtobFxExpect(t, "the recorded pull request: null where B stored no inputs and none is stale", true, wtobFxEffects(compareWToB, prs(pr, added), wtobWB48Answer))
	for name, tc := range map[string]struct {
		b    map[string]any
		want string
	}{
		"a head repository where B stored no inputs":    {with(added, "attribution_head_repo", "acme/fork"), "where WB-48 predicts null"},
		"a back-off where the inputs are not stale":     {with(added, "attribution_gone_since", "2026-12-21T12:07:18Z"), "where WB-48 predicts null"},
		"a head repository on a row with stored inputs": {with(added, "attribution_title_keys", []any{"IDRF-1"}), "head repository WB-48 predicts nothing for"},
		"the column absent on B":                        {without(added, "attribution_head_repo"), "B's delivery_pull_requests row lacks attribution_head_repo"},
	} {
		w := pr
		if _, has := tc.b["attribution_title_keys"]; has {
			w = with(pr, "attribution_title_keys", tc.b["attribution_title_keys"])
		}
		res := wtobFxEffects(compareWToB, prs(w, tc.b), wtobWB48Answer)
		wtobV3ExpectNamed(t, name, "compat rule WB-48", res)
		wtobV3ExpectNamed(t, name, tc.want, res)
	}
}

func wtobV3TestWB44(t *testing.T) {
	// The plan write of r01-put-api-v2-issues-key-plans-id-actor-id/ordinary as run
	// 20261221T075957Z-eeb922d96daf-21a1 at B afce0e52 recorded it: B's one task carries attesters
	// null, W's none.
	const key, plan = "ARBA36AAEA-1", "66dd0332-589c-4ca4-b92e-dfe893a3dfb6"
	write := wtobTestUnkeyed(http.MethodPut, "/api/v2/issues/{key}/plans/{id}", "/api/v2/issues/"+key+"/plans/"+plan).with(func(r *wtobTestRequest) {
		r.cred, r.body = credSharedAgent, `{"generation":1,"source":"default","tasks":[{"id":"t1","steps":["implement"]}],"actor":{"kind":"session","id":"legion-daemon:ARBA36AAEA"}}`
	})
	record := func(tasks ...string) string {
		return `{"id":"` + plan + `","issue":"` + key + `","generation":1,"source":"default","artifact_id":null,"version":null,"tasks":[` + strings.Join(tasks, ",") + "]}\n"
	}
	const (
		wTask     = `{"id":"t1","steps":["implement"],"needs":null}`
		bTask     = `{"id":"t1","steps":["implement"],"needs":null,"attesters":null}`
		wSecond   = `{"id":"t2","steps":["review"],"needs":["t1"]}`
		bSecond   = `{"id":"t2","steps":["review"],"needs":["t1"],"attesters":null}`
		bAttested = `{"id":"t1","steps":["implement"],"needs":null,"attesters":[{"task":"t2","place":1}]}`
		bOther    = `{"id":"t1","steps":["review"],"needs":null,"attesters":null}`
	)
	written := func(r wtobTestRequest, wBody, bBody string) identifierWToBCase {
		w, b := wtobTestAnswer(0, http.StatusOK, wBody, nil), wtobTestAnswer(1, http.StatusOK, bBody, nil)
		w.RequestEffects, b.RequestEffects = wtobTestDelta(0, nil, nil), wtobTestDelta(1, nil, nil)
		return wtobTestCase(r, w, b, identifierWToBFixture{})
	}
	steps := write.with(func(r *wtobTestRequest) {
		r.pattern, r.path = "/api/v2/issues/{key}/steps/{id}", "/api/v2/issues/"+key+"/steps/"+plan
	})
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-recorded-null-attesters", written(write, record(wTask), record(bTask)), wtobShapeObject, wtobWB44Answer, wtobTestPasses},
		{"each-task's-null-attesters", written(write, record(wTask, wSecond), record(bTask, bSecond)), wtobShapeObject, wtobWB44Answer, wtobTestPasses},
		{"a-named-attester", written(write, record(wTask), record(bAttested)), wtobShapeObject, wtobWB44Answer, wtobTestFails},
		{"attesters-on-w", written(write, record(bTask), record(bTask)), wtobShapeObject, wtobWB44Answer, wtobTestFails},
		{"another-member", written(write, record(wTask), record(bOther)), wtobShapeObject, wtobWB44Answer, wtobTestFails},
		{"a-task-w-lacks", written(write, record(wTask), record(bTask, bSecond)), wtobShapeObject, wtobWB44Answer, wtobTestFails},
		{"another-route", written(steps, record(wTask), record(bTask)), wtobShapeObject, wtobWB44Answer, wtobTestNoRule},
	})
	t.Run("a-named-attester-fails-by-name", func(t *testing.T) {
		c := written(write, record(wTask), record(bAttested))
		res := wtobTestCompare(c.W, c.B, wtobTestBuild(t, c, wtobShapeObject, wtobWB44Answer), compareWToB)
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool {
			return strings.Contains(d, "compat rule WB-44") && strings.Contains(d, "a plan that names an attester is outside the entry")
		}) {
			t.Fatalf("a task that names an attester must fail naming WB-44's scope: %v", res.Differences)
		}
	})
	t.Run("kept-answer", func(t *testing.T) {
		keyed := write.with(func(r *wtobTestRequest) { r.key, r.replay = "k-p", wtobReplayFresh })
		stored := func(body string) map[string]any {
			return map[string]any{"status": json.Number("200"), "response": identifierEffectPayload([]byte(body))}
		}
		for _, tc := range []struct {
			name, bBody string
			pass        bool
		}{
			{"null-attesters", record(bTask), true},
			{"a-named-attester", record(bAttested), false},
			{"another-member", record(bOther), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := written(keyed, record(wTask), tc.bBody)
				c.W.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-p", stored(record(wTask)))}
				c.B.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-p", stored(tc.bBody))}
				rules := wtobTestBuild(t, c, wtobShapeObject, wtobWB44Answer)
				at := wtobKeyPath("login=alice,idempotency_key=k-p", "response")
				equal, err := wtobTestApplyPaths(t, rules, at, identifierEffectPayload([]byte(record(wTask))), identifierEffectPayload([]byte(tc.bBody)))
				if (err == nil && equal) != tc.pass {
					t.Fatalf("kept answer equal=%v err=%v, want pass %v", equal, err, tc.pass)
				}
			})
		}
	})
}

// wtobV3TestWB50 holds the agreement write W has no route for to W's router 404 beside B's
// agreement write, as the pairing census's r02-put-1 shard recorded refusal-build's
// r02-put-api-v1-asks-id-agreement-q-session-* (run 20261221T110313Z-eff2cf14f2d7-5fd8): B's 200
// mark or its 403 to a broker token naming another session, its two Vary lines, its one mark row
// and the broker token's one proof and introspection pass; anything else on either side fails.
func wtobV3TestWB50(t *testing.T) {
	const ask = "325fdf3b-2f82-4893-b9ee-5ca20842c94e"
	const path = "/api/v1/asks/" + ask + "/agreement"
	const body = `{"answer_event_id":37,"agreed":true}`
	routerBody := `{"code":"NOT_FOUND","error":"no route for PUT ` + path + `","hint":"GET /api/v1 lists every route"}` + "\n"
	routerHeader := func() http.Header {
		return http.Header{"Content-Type": {"application/json"}, "Link": {wtobLinkV1Index}}
	}
	bHeader := func(vary ...string) http.Header {
		h := routerHeader()
		h["Vary"] = vary
		return h
	}
	// Both stacks capture the same call logs, so W's holds the broker's introspection log with no
	// call, as the census recorded it. W's snapshot reads no table its schema lacks, so W's window
	// holds no answer_agreements table.
	wDelta := func(tables map[string][]r4TableRow, calls map[string][]map[string]any) *identifierRequestEffectDelta {
		if tables == nil {
			tables = map[string][]r4TableRow{"dpop_proofs": {}}
		}
		if calls == nil {
			calls = map[string][]map[string]any{"broker-introspection": {}}
		}
		return wtobFxDelta(wtobFxLWin, tables, calls, nil)
	}
	mark := func(askID string, event int64) r4TableRow {
		return wtobFxRow(fmt.Sprintf("login=alice,answer_event_id=%d", event), "added", nil, map[string]any{"login": "alice", "ask_id": askID, "answer_event_id": wtobFxNum(event)})
	}
	introspection := map[string]any{"escaped_path": "/v1/oauth/introspect"}
	bDelta := func(marks []r4TableRow, calls map[string][]map[string]any) *identifierRequestEffectDelta {
		if calls == nil {
			calls = map[string][]map[string]any{"broker-introspection": {introspection}}
		}
		return wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"answer_agreements": marks,
			"dpop_proofs": {wtobFxRow("jti=j-1", "added", nil, map[string]any{"jti": "j-1", "htu": "http://127.0.0.1:8080" + path})}}, calls, nil)
	}
	build := func(query string, wStatus int, wBody string, wHeader http.Header, w *identifierRequestEffectDelta, bStatus int, bBody string, bHeader http.Header, b *identifierRequestEffectDelta) identifierWToBCase {
		sent := &identifierSentRequest{Method: http.MethodPut, Pattern: wtobWB50Pattern, Path: path, RawQuery: query, Body: []byte(body), Credential: credBrokerPerson}
		return identifierWToBCase{Mode: compareWToB, CaseID: "TestIdentifierRefusalsLive/refusal-build/r02-put-api-v1-asks-id-agreement-q-session-broker-own-session/crlf", Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodPut, Pattern: wtobWB50Pattern, Path: path, RawQuery: query, Body: []byte(body), Credential: credBrokerPerson, ProvedSession: wtobFxBrokerSession},
			W:       wtobFxAnswer(http.MethodPut, wStatus, wBody, wHeader, w, sent),
			B:       wtobFxAnswer(http.MethodPut, bStatus, bBody, bHeader, b, sent)}
	}
	inWindow := wtobFxRWin.Start.Add(time.Second).Format(time.RFC3339Nano)
	agreed := func(session, agreedAt, extra string) string {
		return `{"ask_id":"` + ask + `","answer_event_id":37,"agreed":true,"agreed_at":"` + agreedAt + `","through_token":{"session":"` + session + `"},` +
			`"write_recipients":{"known":true,"items":[],"event_ids":[]}` + extra + `}` + "\n"
	}
	mismatch := `{"code":"ACTOR_SESSION_MISMATCH","error":"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session"}` + "\n"
	const own, other = "session=" + wtobFxBrokerSession, "session=ses-other"
	vary := bHeader("Accept-Encoding", "Dispatch-Trees")
	marks := []r4TableRow{mark(ask, 37)}
	mine := agreed(wtobFxBrokerSession, inWindow, "")
	recorded := build(own, http.StatusNotFound, routerBody, routerHeader(), wDelta(nil, nil), http.StatusOK, mine, vary, bDelta(marks, nil))
	wtobFxExpect(t, "W's router 404 beside B's agreement", true, wtobFxAnswers(compareWToB, recorded, wtobWB50Answer))
	wtobFxExpect(t, "W's router 404 beside B's session refusal", true,
		wtobFxAnswers(compareWToB, build(other, http.StatusNotFound, routerBody, routerHeader(), wDelta(nil, nil), http.StatusForbidden, mismatch, vary, bDelta(nil, nil)), wtobWB50Answer))
	wtobFxExpect(t, "a W window that holds the table, empty, beside B's agreement", true, wtobFxAnswers(compareWToB,
		build(own, http.StatusNotFound, routerBody, routerHeader(), wDelta(map[string][]r4TableRow{"answer_agreements": {}, "dpop_proofs": {}}, nil), http.StatusOK, mine, vary, bDelta(marks, nil)), wtobWB50Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB50Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	withVary := routerHeader()
	withVary.Set("Vary", "Accept-Encoding")
	withoutLink := routerHeader()
	withoutLink.Del("Link")
	bSide := func(wStatus int, wBody string, wHeader http.Header, w *identifierRequestEffectDelta) identifierWToBCase {
		return build(own, wStatus, wBody, wHeader, w, http.StatusOK, mine, vary, bDelta(marks, nil))
	}
	wSide := func(query string, bStatus int, bBody string, bHeader http.Header, b *identifierRequestEffectDelta) identifierWToBCase {
		return build(query, http.StatusNotFound, routerBody, routerHeader(), wDelta(nil, nil), bStatus, bBody, bHeader, b)
	}
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"W answering other than the router's 404": {bSide(http.StatusForbidden, mismatch, routerHeader(), wDelta(nil, nil)), "not the router's 404"},
		"W's 404 naming another route":            {bSide(http.StatusNotFound, strings.Replace(routerBody, "/agreement", "/agreements", 1), routerHeader(), wDelta(nil, nil)), "not the router's 404"},
		"W's 404 with Vary":                       {bSide(http.StatusNotFound, routerBody, withVary, wDelta(nil, nil)), "carries Vary"},
		"W's 404 without the index Link":          {bSide(http.StatusNotFound, routerBody, withoutLink, wDelta(nil, nil)), "not the index's"},
		"a row on W": {bSide(http.StatusNotFound, routerBody, routerHeader(), wDelta(map[string][]r4TableRow{
			"answer_agreements": {wtobFxRow("login=alice,ask_id=a-1", "added", nil, map[string]any{"login": "alice"})}}, nil)), "W's router 404 changed answer_agreements row"},
		"a call on W": {bSide(http.StatusNotFound, routerBody, routerHeader(), wDelta(nil, map[string][]map[string]any{"broker-introspection": {introspection}})),
			"W's router 404 made 1 broker-introspection calls"},
		"B's 500":                         {wSide(own, http.StatusInternalServerError, `{"code":"INTERNAL"}`+"\n", vary, bDelta(marks, nil)), "where its agreement answers 200"},
		"another member on B":             {wSide(own, http.StatusOK, agreed(wtobFxBrokerSession, inWindow, `,"extra":1`), vary, bDelta(marks, nil)), "WB-50 requires B's answer to be"},
		"another maker":                   {wSide(own, http.StatusOK, agreed("ses-other", inWindow, ""), vary, bDelta(marks, nil)), "WB-50 requires B's answer to be"},
		"an agreed_at outside B's window": {wSide(own, http.StatusOK, agreed(wtobFxBrokerSession, wtobFxStart.Format(time.RFC3339Nano), ""), vary, bDelta(marks, nil)), "agreed_at inside B's window"},
		"a second mark":                   {wSide(own, http.StatusOK, mine, vary, bDelta(append(slices.Clone(marks), mark(ask, 38)), nil)), "changed 2 answer_agreements rows"},
		"a mark of another ask":           {wSide(own, http.StatusOK, mine, vary, bDelta([]r4TableRow{mark("a-2", 37)}, nil)), "not the ask and answer the request names"},
		"a refusal with a mark":           {wSide(other, http.StatusForbidden, mismatch, vary, bDelta(marks, nil)), "B's refusal changed answer_agreements row"},
		"another Vary on B":               {wSide(own, http.StatusOK, mine, bHeader("Accept-Encoding"), bDelta(marks, nil)), "compat rule WB-50 header:Vary"},
		"a second introspection": {wSide(own, http.StatusOK, mine, vary, bDelta(marks, map[string][]map[string]any{"broker-introspection": {introspection, introspection}})),
			"B made 2 broker token introspections"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB50Answer))
	}
	published := wSide(own, http.StatusOK, mine, vary, bDelta(marks, map[string][]map[string]any{"broker-introspection": {introspection}, "nats": {{"subject": "notifications.dispatch.ask"}}}))
	wtobFxExpect(t, "a publish on B", false, wtobFxAnswers(compareWToB, published, wtobWB50Answer))
	another := recorded
	another.Request.Pattern, another.Request.Path = "/api/v1/asks/{id}/answers", strings.Replace(path, "/agreement", "/answers", 1)
	wtobFxExpect(t, "another route", false, wtobFxAnswers(compareWToB, another, wtobWB50Answer))
}

// wtobV3TestWB55Head holds WB-55 on a HEAD of the agent-token list, whose tokens are in its paired
// GETs: B's paired GET's expires_at passes under the entry alone, so WB-23 derives the HEADs'
// lengths from the GETs so compared, as reads-head recorded the pair at H 3d119549 (run
// 20261223T061030Z-3d1195491db5-2942, reads/r02-head-api-v1-me-agent-tokens-*).
func wtobV3TestWB55Head(t *testing.T) {
	const created, expires = "2026-12-17T12:01:00.5Z", "2027-03-17T12:01:00.5Z"
	list := func(expiry string) string {
		token := `{"id":"t-1","name":"idref-person","prefix":"dsp_ab12","scopes":["person"],"created_at":"` + created + `","last_used_at":null,"revoked_at":null`
		if expiry != "" {
			token += `,"expires_at":"` + expiry + `"`
		}
		return "[" + token + "}]\n"
	}
	const route = "/api/v1/me/agent-tokens"
	sent := &identifierSentRequest{Method: http.MethodHead, Pattern: route, Path: route, Credential: credPersonCookie}
	head := func(win identifierTimeWindow, getBody string, length int) identifierObservedAnswer {
		get := wtobFxAnswer(http.MethodGet, http.StatusOK, getBody, http.Header{"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(len(getBody))}}, nil, nil)
		get.Window = win
		return identifierObservedAnswer{Method: http.MethodHead, Status: http.StatusOK, Window: win, Sent: sent, PairedGET: &get,
			Header: http.Header{"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(length)}}}
	}
	heads := func(bGet string, bLength int) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodHead, Pattern: route, Path: route, Credential: credPersonCookie},
			W:       head(wtobFxLWin, list(""), len(list(""))), B: head(wtobFxRWin, bGet, bLength)}
	}
	recorded := heads(list(expires), len(list(expires)))
	wtobFxExpect(t, "a HEAD whose paired GETs differ by B's expires_at", true, wtobFxAnswers(compareWToB, recorded, wtobWB55Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB55Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	wtobV3ExpectNamed(t, "another expiry in B's paired GET", "90 days after created_at",
		wtobFxAnswers(compareWToB, heads(list("2027-03-16T12:01:00.5Z"), len(list("2027-03-16T12:01:00.5Z"))), wtobWB55Answer))
	wtobV3ExpectNamed(t, "B's HEAD length off its paired GET", "outside allowed lengths",
		wtobFxAnswers(compareWToB, heads(list(expires), len(list(expires))+1), wtobWB55Answer))
}

// wtobV3TestWB43Capture holds WB-43's design-gate tables in a capture, which W's schema lacks, to
// B's design-gate write, as r01-other-2 recorded refusal-build/r01-put-api-v1-issues-key-design-gates-actor-id
// at H 3d119549 (run 20261223T060800Z-3d1195491db5-1d97): B's one publication row and one change
// row, and the open and published_at of B's answer; and an empty table of a request that writes no
// gate, as r01-patch-api-v2-issues-key-actor-id-plain recorded it.
func wtobV3TestWB43Capture(t *testing.T) {
	at := wtobFxRWin.Start.Add(time.Second).UTC()
	stamp := func(at time.Time) string { return at.Format("2006-01-02T15:04:05.999999") + "+00:00" }
	gate := wtobFxRow("issue=K-1,step=spec", "added", nil, map[string]any{"issue": "K-1", "step": "spec", "artifact_id": "a-1", "holds": nil})
	publication := func(issue string, published time.Time, open any) r4TableRow {
		return wtobFxRow("issue="+issue, "added", nil, map[string]any{"issue": issue, "published_at": stamp(published), "open": open, "open_present": false,
			"published_by": map[string]any{"kind": "session", "id": "s-1"}})
	}
	change := wtobFxRow("id=3", "added", nil, map[string]any{"id": wtobFxNum(3), "issue": "K-1", "changed_at": stamp(at)})
	const body = `{"actor":{"kind":"session","id":"s-1"},"gates":[{"step":"spec","artifact_id":"a-1"}]}`
	put := func(answered time.Time, wTables, bTables map[string][]r4TableRow) identifierWToBCase {
		const route, path = "/api/v1/issues/{key}/design-gates", "/api/v1/issues/K-1/design-gates"
		sent := &identifierSentRequest{Method: http.MethodPut, Pattern: route, Path: path, Body: []byte(body)}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodPut, Pattern: route, Path: path, Body: []byte(body)},
			W:       wtobFxAnswer(http.MethodPut, http.StatusOK, `{"issue":"K-1","gates":[]}`+"\n", nil, wtobFxDelta(wtobFxLWin, wTables, nil, nil), sent),
			B: wtobFxAnswer(http.MethodPut, http.StatusOK, `{"issue":"K-1","gates":[],"open":null,"published_at":"`+answered.Format(time.RFC3339Nano)+`"}`+"\n", nil,
				wtobFxDelta(wtobFxRWin, bTables, nil, nil), sent)}
	}
	written := func(publications ...r4TableRow) map[string][]r4TableRow {
		return map[string][]r4TableRow{"design_gates": {gate}, "design_gate_publications": publications, "design_gate_changes": {change}}
	}
	w := map[string][]r4TableRow{"design_gates": {gate}}
	recorded := put(at, w, written(publication("K-1", at, nil)))
	wtobFxExpect(t, "B's publication and change rows and its answer's publication", true, wtobFxAnswers(compareWToB, recorded, wtobWB43Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB43Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))

	const patchRoute, patchPath = "/api/v2/issues/{key}", "/api/v2/issues/K-1"
	patch := func(body string, bTables map[string][]r4TableRow) identifierWToBCase {
		sent := &identifierSentRequest{Method: http.MethodPatch, Pattern: patchRoute, Path: patchPath, Body: []byte(body)}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodPatch, Pattern: patchRoute, Path: patchPath, Body: []byte(body)},
			W:       wtobFxAnswer(http.MethodPatch, http.StatusOK, `{"key":"K-1"}`+"\n", nil, wtobFxDelta(wtobFxLWin, nil, nil, nil), sent),
			B:       wtobFxAnswer(http.MethodPatch, http.StatusOK, `{"key":"K-1"}`+"\n", nil, wtobFxDelta(wtobFxRWin, bTables, nil, nil), sent)}
	}
	empty := map[string][]r4TableRow{"design_gate_publications": {}, "design_gate_changes": {}}
	wtobFxExpect(t, "empty tables of a patch that writes no gate", true, wtobFxAnswers(compareWToB, patch(`{"title":"t"}`, empty), wtobWB43Answer))
	wtobFxExpect(t, "empty tables with no rule", false, wtobFxAnswers(compareWToB, patch(`{"title":"t"}`, empty)))

	later := wtobFxRWin.End.Add(time.Hour)
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a publication of another issue": {put(at, w, written(publication("K-2", at, nil))), "names issue"},
		"a publication after B's window": {put(later, w, written(publication("K-1", later, nil))), "is outside B's window"},
		"a publication holding open":     {put(at, w, written(publication("K-1", at, true))), "where a writer that is not the issue's daemon stores null"},
		"two publications":               {put(at, w, written(publication("K-1", at, nil), publication("K-1", at, nil))), "where a design-gate write writes one of its issue"},
		"an answer's other time":         {put(at.Add(time.Millisecond), w, written(publication("K-1", at, nil))), "not its row's"},
		"a change with no gate changed": {put(at, nil, map[string][]r4TableRow{"design_gate_publications": {publication("K-1", at, nil)}, "design_gate_changes": {change}}),
			"whose design_gates rows the window did not change"},
		"rows of a patch that writes no gate": {patch(`{"title":"t"}`, written(publication("K-1", at, nil))), "which writes no design gate"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB43Answer))
	}
}

// wtobV3TestWB55Stored holds WB-55 on the answer B's keyed agent-token write stored in its key's
// row, as r02-delete-patch-2 recorded refusal-build/r02-patch-api-v1-me-agent-tokens-id-q-session-person-token
// at H 3d119549 (run 20261223T061613Z-3d1195491db5-0722): B's stored token's expires_at, 90 days
// after its created_at, cut from the stored JSON and bytes, where W's stored token lacks it.
func wtobV3TestWB55Stored(t *testing.T) {
	const created, expires = "2026-12-17T12:01:00.5Z", "2027-03-17T12:01:00.5Z"
	token := func(expiry string) string {
		out := `{"id":"t-1","name":"renamed","prefix":"dsp_ab12","scopes":["person"],"created_at":"` + created + `","last_used_at":null,"revoked_at":null`
		if expiry != "" {
			out += `,"expires_at":"` + expiry + `"`
		}
		return out + "}\n"
	}
	const route, path, key = "/api/v1/me/agent-tokens/{id}", "/api/v1/me/agent-tokens/t-1", "k-1"
	const body = `{"name":"renamed"}`
	keyed := func(win identifierTimeWindow, stored string) *identifierRequestEffectDelta {
		decoded, err := decodeStrictJSON([]byte(stored))
		if err != nil {
			t.Fatal(err)
		}
		row := wtobFxRow("idempotency_key="+key, "added", nil, map[string]any{"idempotency_key": key,
			"response": map[string]any{"raw": identifierRawJSONBytes(stored), "json": decoded}})
		return wtobFxDelta(win, map[string][]r4TableRow{"request_keys": {row}}, nil, nil)
	}
	write := func(wStored, bAnswer, bStored string) identifierWToBCase {
		sent := &identifierSentRequest{Method: http.MethodPatch, Pattern: route, Path: path, Body: []byte(body), IdempotencyKey: key, Credential: credPersonCookie}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodPatch, Pattern: route, Path: path, Body: []byte(body), IdempotencyKey: key, Credential: credPersonCookie},
			W:       wtobFxAnswer(http.MethodPatch, http.StatusOK, token(""), wtobV3JSONHeader(), keyed(wtobFxLWin, wStored), sent),
			B:       wtobFxAnswer(http.MethodPatch, http.StatusOK, bAnswer, wtobV3JSONHeader(), keyed(wtobFxRWin, bStored), sent)}
	}
	recorded := write(token(""), token(expires), token(expires))
	wtobFxExpect(t, "a keyed rename's stored token", true, wtobFxAnswers(compareWToB, recorded, wtobWB55Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB55Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	wtobV3ExpectNamed(t, "another stored expiry", "B's stored answer",
		wtobFxAnswers(compareWToB, write(token(""), token(expires), token("2027-03-16T12:01:00.5Z")), wtobWB55Answer))
	wtobV3ExpectNamed(t, "the stored member on W", "W's token carries expires_at",
		wtobFxAnswers(compareWToB, write(token(expires), token(expires), token(expires)), wtobWB55Answer))
}

// wtobV3TestWB55Migrated holds WB-55 on a token row the database held before B's migration ran on
// it, as keyed recorded legacy-refusal-replay/T33/s3-label-backslash-r at H 3d119549 (run
// 20261223T061908Z-3d1195491db5-0b13): the row W created at 06:35:19.13921 holds expires_at
// 2027-03-23T07:01:18.955291, 90 days after an instant of the migrating process's launch.
func wtobV3TestWB55Migrated(t *testing.T) {
	created := time.Date(2026, 12, 23, 6, 35, 19, 139210000, time.UTC)
	ran := time.Date(2026, 12, 23, 7, 1, 18, 955291000, time.UTC)
	migrated := identifierTimeWindow{Start: ran.Add(-2 * time.Second), End: ran.Add(time.Second)}
	image := func(expiry string) map[string]any {
		row := map[string]any{"id": "t-1", "owner": wtobFxPersonLogin, "name": "fam replay", "created_at": created.Format(time.RFC3339Nano), "last_used_at": nil}
		if expiry != "" {
			row["expires_at"] = expiry
		}
		return row
	}
	stamped := func(bExpiry string, span identifierTimeWindow) identifierWToBCase {
		row := func(expiry string) r4TableRow {
			return wtobFxRow("id=t-1", "changed", image(expiry), image(expiry))
		}
		b := wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"agent_tokens": {row(bExpiry)}}, nil, nil)
		b.MigratedAt = span
		return identifierWToBCase{Mode: compareWToB,
			W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"agent_tokens": {row("")}}, nil, nil), nil),
			B: wtobFxNeutral(b, nil)}
	}
	expiry := func(at time.Time) string { return at.AddDate(0, 0, 90).Format(time.RFC3339Nano) }
	recorded := stamped(expiry(ran), migrated)
	wtobFxExpect(t, "a row older than the migration, its expiry 90 days after the migration", true, wtobFxEffects(compareWToB, recorded, wtobWB55Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB55Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"an expiry before the migration's launch": {stamped(expiry(migrated.Start.Add(-time.Millisecond)), migrated), "is not 90 days after an instant of the migration"},
		"an expiry after its first ready answer":  {stamped(expiry(migrated.End.Add(time.Millisecond)), migrated), "is not 90 days after an instant of the migration"},
		"no migration recorded":                   {stamped(expiry(ran), identifierTimeWindow{}), "no process is recorded migrating the database"},
		"a migration before the row's creation": {stamped(expiry(created.Add(-time.Second)), identifierTimeWindow{Start: created.Add(-time.Minute), End: created.Add(time.Minute)}),
			"before the row's created_at"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, tc.c, wtobWB55Answer))
	}
}

// wtobV3TestWB62StatusSession holds WB-62's amendment to the controller writes r03-on-2 recorded
// at H 3d119549 (run 20261223T061843Z-3d1195491db5-b5ec), whose body names status_session with
// session null: a person's write B refuses 403 ROLE_HOLDER_FORBIDDEN, a daemon's value with a
// leading blank B refuses 400 INVALID_PROJECT, a daemon's well-formed value B stores, each key's
// stored answer beside it; and B's stored answer of a write that names none.
func wtobV3TestWB62StatusSession(t *testing.T) {
	const pattern, path = "/api/v2/projects/{key}/controller", "/api/v2/projects/P7/controller"
	const key = "k-62"
	stored := func(status int, body string, committed any) map[string]any {
		decoded, err := decodeStrictJSON([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		return map[string]any{"idempotency_key": key, "status": wtobFxNum(int64(status)), "committed_at": committed, "recovery": nil,
			"response": map[string]any{"raw": identifierRawJSONBytes(body), "json": decoded}}
	}
	type side struct {
		status int
		body   string
		rows   []r4TableRow
		key    map[string]any
	}
	write := func(reqBody string, cred identifierCredentialKind, w, b side) identifierWToBCase {
		sent := &identifierSentRequest{Method: http.MethodPut, Pattern: pattern, Path: path, Body: []byte(reqBody), IdempotencyKey: key, Credential: cred}
		delta := func(win identifierTimeWindow, s side) *identifierRequestEffectDelta {
			tables := map[string][]r4TableRow{"project_controllers": s.rows}
			if s.key != nil {
				tables["request_keys"] = []r4TableRow{wtobFxRow("idempotency_key="+key, "added", nil, s.key)}
			}
			return wtobFxDelta(win, tables, nil, nil)
		}
		header := func(body string) http.Header {
			return http.Header{"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(len(body))}}
		}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodPut, Pattern: pattern, Path: path, Body: []byte(reqBody), IdempotencyKey: key, Credential: cred},
			W:       wtobFxAnswer(http.MethodPut, w.status, w.body, header(w.body), delta(wtobFxLWin, w), sent),
			B:       wtobFxAnswer(http.MethodPut, b.status, b.body, header(b.body), delta(wtobFxRWin, b), sent)}
	}
	const value = "FL1A2B3CL\r\nFR4D5E6FR"
	named := func(v string) string {
		return `{"session":null,"status_session":"` + strings.ReplaceAll(v, "\r\n", `\r\n`) + `","revision":1}`
	}
	record := func(revision string) string {
		return `{"session":null,"written_at":null,"revision":` + revision + "}\n"
	}
	refusal := func(code, text string) string { return `{"code":"` + code + `","error":"` + text + `"}` + "\n" }
	forbidden, invalid := refusal("ROLE_HOLDER_FORBIDDEN", wtobWB62DaemonText), refusal("INVALID_PROJECT", wtobWB62InvalidText)
	controller := func(project string, extra map[string]any) r4TableRow {
		after := map[string]any{"project_key": project, "session": nil, "written_at": nil, "publication_revision": wtobFxNum(1), "published_session": nil}
		maps.Copy(after, extra)
		return wtobFxRow("project_key="+project, "added", nil, after)
	}

	person := write(named(value), credPersonCookie, side{status: http.StatusOK, body: record("null"), key: stored(http.StatusOK, record("null"), nil)},
		side{status: http.StatusForbidden, body: forbidden, key: stored(http.StatusForbidden, forbidden, nil)})
	wtobFxExpect(t, "a person's write B refuses, with its stored refusal", true, wtobFxAnswers(compareWToB, person, wtobWB62Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, person, wtobWB62Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, person))

	blank := write(named(" "+value), credUnauthenticated, side{status: http.StatusOK, body: record("1"), rows: []r4TableRow{controller("P7", nil)}},
		side{status: http.StatusBadRequest, body: invalid})
	wtobFxExpect(t, "a daemon's value with a leading blank B refuses, W's row taken out", true, wtobFxAnswers(compareWToB, blank, wtobWB62Answer))

	bStored := `{"session":null,"status_session":"` + strings.ReplaceAll(value, "\r\n", `\r\n`) + `","written_at":null,"revision":1}` + "\n"
	daemon := func(bValue string) identifierWToBCase {
		bBody := `{"session":null,"status_session":"` + strings.ReplaceAll(bValue, "\r\n", `\r\n`) + `","written_at":null,"revision":1}` + "\n"
		return write(named(value), credUnauthenticated,
			side{status: http.StatusOK, body: record("1"), rows: []r4TableRow{controller("P7", nil)}, key: stored(http.StatusOK, record("1"), "2026-12-17T12:00:00.5Z")},
			side{status: http.StatusOK, body: bBody, rows: []r4TableRow{controller("P7", map[string]any{"status_session": bValue, "published_status_session": bValue})},
				key: stored(http.StatusOK, bStored, "2026-12-17T12:00:00.5Z")})
	}
	wtobFxExpect(t, "a daemon's value B stores, in its answer, row and stored answer", true, wtobFxAnswers(compareWToB, daemon(value), wtobWB62Answer))

	plain := func(bStatus string) identifierWToBCase {
		const body = `{"session":"ses-a","revision":1}`
		wBody := `{"session":"ses-a","written_at":null,"revision":1}` + "\n"
		bBody := `{"session":"ses-a","status_session":"ses-a","written_at":null,"revision":1}` + "\n"
		return write(body, credUnauthenticated, side{status: http.StatusOK, body: wBody, key: stored(http.StatusOK, wBody, nil)},
			side{status: http.StatusOK, body: bBody, key: stored(http.StatusOK, `{"session":"ses-a","status_session":"`+bStatus+`","written_at":null,"revision":1}`+"\n", nil)})
	}
	wtobFxExpect(t, "the stored answer of a write naming no status_session", true, wtobFxAnswers(compareWToB, plain("ses-a"), wtobWB62Answer))

	committed := person
	committed.B.RequestEffects = wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"project_controllers": nil,
		"request_keys": {wtobFxRow("idempotency_key="+key, "added", nil, stored(http.StatusForbidden, forbidden, "2026-12-17T12:01:00.5Z"))}}, nil, nil)
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a person's write B accepts": {write(named(value), credPersonCookie, side{status: http.StatusOK, body: record("null")},
			side{status: http.StatusOK, body: bStored}), "where B' refuses it 403 ROLE_HOLDER_FORBIDDEN"},
		"another refusal code": {write(named(value), credPersonCookie, side{status: http.StatusOK, body: record("null")},
			side{status: http.StatusForbidden, body: refusal("FORBIDDEN", wtobWB62DaemonText)}), "requires B's exact 403 ROLE_HOLDER_FORBIDDEN refusal"},
		"a W row of another project": {write(named(" "+value), credUnauthenticated, side{status: http.StatusOK, body: record("1"), rows: []r4TableRow{controller("P8", nil)}},
			side{status: http.StatusBadRequest, body: invalid}), "not its write of project P7's null session"},
		"a daemon's value B stores as another": {daemon("ses-other"), "not the body's status_session"},
		"a committed refusal":                  {committed, "not committed, with no recovery point"},
		"another stored status_session":        {plain("ses-b"), "B's stored answer"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB62Answer))
	}
}
