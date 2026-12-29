package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

func withOutsideListener(t *testing.T) func(*testServerOptions) {
	t.Helper()
	listener, _ := newFakeListener(t, nil, []map[string]any{{
		"session_id": outsideOddsSession, "title": "Asks at odds", "dir": "/work", "machine_id": "host", "state": "live", "last_seen": time.Now().UnixMilli(),
	}})
	return func(options *testServerOptions) { options.envoyURL, options.clock = listener, clocktest.Held() }
}

type outsideCount struct {
	Key      string `json:"key"`
	OpenAsks int    `json:"open_asks"`
}

func TestEachListKeepsItsOwnTestOfOpenWhereAnAsksRowAndNodeDisagree(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t, withOutsideListener(t))
	alice, session := outsidePerson("alice"), outsideSession(outsideOddsSession)
	seeded := seedAsksAtOdds(t, rig.handler, rig.database, "ODDS")
	document := createProjectDocument(t, rig.handler, "ODDS", "Design notes", "# Design notes\n").ID
	ask := func(owner, question string) outsideAsk {
		return decodeBody[outsideAsk](t, session.must(t, rig.handler, http.MethodPost, "/api/v2"+owner+"/asks", map[string]any{"question": question}, http.StatusCreated))
	}
	plain := createOutsideIssue(t, rig.handler, "ODDS", "A question like any other", "A spec.\n")
	onDocument := map[string]outsideAsk{}
	for _, name := range []string{"document open row", "document open node", "document plain"} {
		onDocument[name] = ask("/artifacts/"+document, "The "+name+"?")
	}
	alice.must(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments",
		map[string]any{"ask_id": onDocument["document open node"].ID, "body": "What does it cost?"}, http.StatusCreated)
	alice.must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+onDocument["document open node"].ID+"/state",
		map[string]any{"state": "answered", "text": "Answered.", "expected_edited_at": nil}, http.StatusOK)
	putAsksAtOdds(t, rig.database, onDocument["document open node"].ID, onDocument["document open row"].ID)
	issues := map[string]string{
		"closed issue": seeded.closedIssue.issue.Key, "open row": seeded.openRow.issue.Key, "open node": seeded.openNode.issue.Key, "plain": plain.Key,
	}
	asks := map[string]string{
		"closed issue": seeded.closedIssue.ask.ID, "open row": seeded.openRow.ask.ID, "open node": seeded.openNode.ask.ID,
		"plain": ask("/issues/"+plain.Key, "A question like any other?").ID,
	}
	for name, held := range onDocument {
		asks[name] = held.ID
	}

	for _, list := range []struct {
		target string
		want   []string
	}{
		{"/api/v1/asks/open?project=ODDS", []string{"document plain", "plain"}},
		{"/api/v2/asks?project=ODDS&state=open", []string{"document plain", "plain"}},
		{"/api/v2/asks?project=ODDS&state=answered", []string{"document open row", "open row"}},
		{"/api/v1/inbox", []string{"document plain", "plain"}},
		{"/api/v2/me/inbox", []string{"document plain", "plain"}},
		{"/api/v1/issues/" + issues["closed issue"] + "/asks?state=open", []string{"closed issue"}},
		{"/api/v2/issues/" + issues["closed issue"] + "/asks?state=open", []string{"closed issue"}},
		{"/api/v1/issues/" + issues["open row"] + "/asks?state=open", nil},
		{"/api/v2/issues/" + issues["open row"] + "/asks?state=open", nil},
		{"/api/v1/issues/" + issues["open row"] + "/asks?state=answered", []string{"open row"}},
		{"/api/v2/issues/" + issues["open row"] + "/asks?state=answered", []string{"open row"}},
		{"/api/v1/issues/" + issues["open node"] + "/asks?state=open", []string{"open node"}},
		{"/api/v2/issues/" + issues["open node"] + "/asks?state=open", []string{"open node"}},
		{"/api/v1/issues/" + issues["open node"] + "/asks?state=answered", nil},
		{"/api/v2/issues/" + issues["open node"] + "/asks?state=answered", nil},
		{"/api/v1/issues/" + issues["open row"] + "/asks?order=activity&state=open", nil},
		{"/api/v1/issues/" + issues["open node"] + "/asks?order=activity&state=open", []string{"open node"}},
		{"/api/v1/issues/" + issues["open row"] + "/asks?state=all&include_issue_open=1&document=" + seeded.openRow.issue.Spec, nil},
		{"/api/v1/issues/" + issues["open node"] + "/asks?state=all&include_issue_open=1&document=" + seeded.openNode.issue.Spec, []string{"open node"}},
		{"/api/v1/artifacts/" + document + "/asks?state=open", []string{"document open node", "document plain"}},
		{"/api/v2/artifacts/" + document + "/asks?state=open", []string{"document open node", "document plain"}},
		{"/api/v1/artifacts/" + document + "/asks?state=answered", []string{"document open row"}},
		{"/api/v2/artifacts/" + document + "/asks?state=answered", []string{"document open row"}},
	} {
		body := alice.must(t, rig.handler, http.MethodGet, list.target, nil, http.StatusOK).Body.String()
		var listed []string
		for name, id := range asks {
			if strings.Contains(body, id) {
				listed = append(listed, name)
			}
		}
		slices.Sort(listed)
		if !slices.Equal(listed, list.want) {
			t.Errorf("GET %s lists the asks %q, want %q", list.target, listed, list.want)
		}
	}

	type count struct {
		Count int `json:"count"`
	}
	waiting := map[string]int{
		"/api/v1/projects/ODDS/asks/waiting-count": outsideRead[count](t, rig.handler, "/api/v1/projects/ODDS/asks/waiting-count").Count,
		"/api/v2/projects/ODDS/asks/waiting-count": outsideRead[count](t, rig.handler, "/api/v2/projects/ODDS/asks/waiting-count").Count,
		"/api/v2/me/asks/waiting-count":            outsideRead[count](t, rig.handler, "/api/v2/me/asks/waiting-count").Count,
		"/api/v2/me/inbox?shape=counts": outsideRead[struct {
			Counts struct {
				AsksWaiting int `json:"asks_waiting"`
			} `json:"counts"`
		}](t, rig.handler, "/api/v2/me/inbox?shape=counts").Counts.AsksWaiting,
	}
	for _, held := range outsideRead[struct {
		Sessions []struct {
			SessionID    string `json:"session_id"`
			WaitingOnYou int    `json:"waiting_on_you"`
		} `json:"sessions"`
	}](t, rig.handler, "/api/v2/me/asks/by-session").Sessions {
		waiting["/api/v2/me/asks/by-session of "+held.SessionID] = held.WaitingOnYou
	}
	want := map[string]int{
		"/api/v1/projects/ODDS/asks/waiting-count": 2, "/api/v2/projects/ODDS/asks/waiting-count": 2, "/api/v2/me/asks/waiting-count": 2,
		"/api/v2/me/inbox?shape=counts": 2, "/api/v2/me/asks/by-session of " + outsideOddsSession: 2,
	}
	if asJSON(t, waiting) != asJSON(t, want) {
		t.Errorf("the counts of the asks that wait on alice are %v, want %v", waiting, want)
	}
	type turns struct {
		Human int `json:"waiting_on_human"`
		Agent int `json:"waiting_on_agent"`
	}
	if counts, want := outsideRead[turns](t, rig.handler, "/api/v2/asks?project=ODDS&state=all"), (turns{Human: 4, Agent: 1}); counts != want {
		t.Errorf("the asks in every state wait %+v, want those whose nodes are open, %+v", counts, want)
	}

	type page struct {
		Items []outsideCount `json:"items"`
	}
	for target, want := range map[string]map[string]int{
		"/api/v1/issues?project=ODDS":                {"closed issue": 0, "open row": 1, "open node": 0, "plain": 1},
		"/api/v2/issues?project=ODDS":                {"closed issue": 0, "open row": 1, "open node": 0, "plain": 1},
		"/api/v2/issues?project=ODDS&open_asks=true": {"open row": 1, "plain": 1},
	} {
		var listed []outsideCount
		if strings.HasPrefix(target, "/api/v1") {
			listed = outsideRead[[]outsideCount](t, rig.handler, target)
		} else {
			listed = outsideRead[page](t, rig.handler, target).Items
		}
		counts := map[string]int{}
		for _, issue := range listed {
			for name, key := range issues {
				if key == issue.Key {
					counts[name] = issue.OpenAsks
				}
			}
		}
		if asJSON(t, counts) != asJSON(t, want) {
			t.Errorf("GET %s counts the open asks %v, want %v", target, counts, want)
		}
	}

	alice.must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issues["open node"], map[string]any{"status": "done"}, http.StatusOK)
	totals := map[string]int{}
	for _, project := range outsideRead[page](t, rig.handler, "/api/v2/projects").Items {
		totals["project "+project.Key] = project.OpenAsks
	}
	for _, held := range outsideRead[[]struct {
		SessionID string `json:"session_id"`
		OpenAsks  int    `json:"open_asks"`
	}](t, rig.handler, "/api/v1/agents") {
		totals["session "+held.SessionID] = held.OpenAsks
	}
	if want := map[string]int{"project ODDS": 4, "session " + outsideOddsSession: 4}; asJSON(t, totals) != asJSON(t, want) {
		t.Errorf("once the issue of the open node is closed, the open asks count %v, want those whose rows are open, %v", totals, want)
	}
}

func TestTheAsksAboutOneDocumentAreListedByTheStateTheirNodesHold(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := createOutsideIssue(t, rig.handler, "ABOUT", "Questions about the spec", "The quick brown fox.\n")
	names := map[string]string{}
	ask := func(name, quote string) string {
		id := decodeBody[outsideAsk](t, outsideSession(outsideOddsSession).must(t, rig.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks",
			map[string]any{"question": "Why " + quote + "?", "anchor": map[string]any{"artifact": "spec", "quote": quote}}, http.StatusCreated)).ID
		names[id] = name
		return id
	}
	openRow, openNode := ask("open row", "quick"), ask("open node", "brown")
	outsidePerson("alice").must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+openNode+"/state",
		map[string]any{"state": "answered", "text": "Answered.", "expected_edited_at": nil}, http.StatusOK)
	putAsksAtOdds(t, rig.database, openNode, openRow)

	for state, want := range map[string][]string{"open": {"open node"}, "answered": {"open row"}, "all": {"open row", "open node"}} {
		var listed []string
		for _, held := range outsideRead[[]outsideAsk](t, rig.handler, "/api/v1/issues/"+issue.Key+"/asks?state="+state+"&document="+issue.Spec) {
			listed = append(listed, names[held.ID])
		}
		if !slices.Equal(listed, want) {
			t.Errorf("the %s asks about the spec are %q, want %q", state, listed, want)
		}
	}
}

func TestAPriorityCountsTheAsksOpenInTheirRows(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	seeded := seedAsksAtOdds(t, rig.handler, rig.database, "ODDS")
	closing := createOutsideIssue(t, rig.handler, "ODDS", "An open ask on an issue that closes", "A spec.\n")
	outsideSession(outsideOddsSession).must(t, rig.handler, http.MethodPost, "/api/v2/issues/"+closing.Key+"/asks", map[string]any{"question": "Which way?"}, http.StatusCreated)
	issues := map[string]string{"open-in-row": seeded.openRow.issue.Key, "open-in-node": seeded.openNode.issue.Key, "closed": closing.Key}
	for priority, key := range issues {
		createTestPriority(t, rig.handler, map[string]any{"id": priority, "title": priority, "owner": "alice"}, "alice")
		outsidePerson("alice").must(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"advances": []string{priority}, "advances_revision": readTestIssue(t, rig.handler, key).AdvancesRevision}, http.StatusOK)
	}
	closeOverItsOpenAsk(t, rig.database, closing.Key)
	want := map[string]int{
		"the issue under open-in-row": 1, "the issue under open-in-node": 0, "the issue under closed": 0,
		"the priority open-in-row": 1, "the priority open-in-node": 0, "the priority closed": 0,
	}
	counts := map[string]int{}
	for priority, key := range issues {
		for _, issue := range outsideRead[[]outsideCount](t, rig.handler, "/api/v1/issues?advances="+priority) {
			if issue.Key == key {
				counts["the issue under "+priority] = issue.OpenAsks
			}
		}
	}
	for _, held := range outsideRead[struct {
		Priorities []struct {
			ID   string       `json:"id"`
			Work outsideCount `json:"work"`
		} `json:"priorities"`
	}](t, rig.handler, "/api/v1/priorities").Priorities {
		counts["the priority "+held.ID] = held.Work.OpenAsks
	}
	if asJSON(t, counts) != asJSON(t, want) {
		t.Errorf("the open asks count %v, want %v", counts, want)
	}
}

func TestEachWriteKeepsItsOwnTestOfOpenWhereAnAsksRowAndNodeDisagree(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t, withOutsideListener(t))
	seedPeople(t, rig.database, mentionBob, mentionCarol)
	deps := rig.deps
	deps.ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: rig.database}, ids)
	}
	naming := serveOutside(t, deps)
	alice, session := outsidePerson("alice"), outsideSession(outsideOddsSession)
	issue := createOutsideIssue(t, rig.handler, "BESIDE", "Three questions", "A spec.\n")
	ask := func(question string) string {
		return decodeBody[outsideAsk](t, session.must(t, rig.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks",
			map[string]any{"question": question}, http.StatusCreated)).ID
	}
	openRow, openNode, plain := ask("Can "+bobLink+" take it?"), ask("Can "+carolLink+" take it?"), ask("Is it ready?")
	outsidePerson(mentionCarol).must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+openNode+"/state",
		map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil}, http.StatusOK)
	putAsksAtOdds(t, rig.database, openNode, openRow)
	names := map[string]string{openRow: "open row", openNode: "open node", plain: "plain"}

	for _, asked := range []struct {
		ask, turn string
		told      bool
	}{{openRow, "human", false}, {openNode, "", false}, {plain, "human", true}} {
		answer := decodeBody[struct {
			Turn         string        `json:"turn"`
			AskWaitingOn string        `json:"ask_waiting_on"`
			Advice       outsideAdvice `json:"advice"`
			Recipients   struct {
				Known bool `json:"known"`
				Items []struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				} `json:"items"`
			} `json:"write_recipients"`
		}](t, session.must(t, naming, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"ask_id": asked.ask, "body": "One more fact."}, http.StatusCreated))
		if answer.Turn != asked.turn || answer.AskWaitingOn != asked.turn {
			t.Errorf("a comment on the %s ask gives the turn to %q and leaves the ask waiting on %q, want %q", names[asked.ask], answer.Turn, answer.AskWaitingOn, asked.turn)
		}
		told := false
		for _, item := range answer.Recipients.Items {
			told = told || item.Kind == "person" && item.ID == "alice"
		}
		if !answer.Recipients.Known || told != asked.told {
			t.Errorf("a comment on the %s ask tells %s; alice, whom it asks, is told: %v, want %v", names[asked.ask], asJSON(t, answer.Recipients), told, asked.told)
		}
		var open []string
		for _, held := range answer.Advice.YourOpenAsks {
			open = append(open, names[held.ID])
		}
		if want := []string{"open node", "plain"}; !slices.Equal(open, want) {
			t.Errorf("a comment on the %s ask answers the session's open asks %q, want %q", names[asked.ask], open, want)
		}
	}

	var comments []string
	for _, event := range outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "comment.created") {
		comments = append(comments, fmt.Sprintf("%s: %s, turn %q, waiting on %q", names[event.Payload.AskID], event.Payload.AskState, event.Payload.Turn, event.Payload.AskWaitingOn))
	}
	if want := []string{
		`open row: answered, turn "human", waiting on "human"`, `open node: open, turn "", waiting on ""`, `plain: open, turn "human", waiting on "human"`,
	}; !slices.Equal(comments, want) {
		t.Errorf("the events of the three comments hold %q, want %q", comments, want)
	}

	withdrawn := []string{openRow, plain}
	slices.Sort(withdrawn)
	for _, move := range []struct {
		status, askEvent, issueEvent string
		told                         []string
	}{
		{status: "done", askEvent: "ask.resolved", issueEvent: "issue.closed", told: []string{}},
		{status: "todo", askEvent: "ask.opened", issueEvent: "issue.updated", told: []string{mentionBob}},
	} {
		before := len(outsideEventsOf(t, rig.handler, issue.Key))
		alice.must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": move.status}, http.StatusOK)
		events := outsideEventsOf(t, rig.handler, issue.Key)[before:]
		lines := make([]string, len(events))
		for index, event := range events {
			lines[index] = strings.TrimSpace(event.Type + " " + names[event.Payload.ID])
		}
		want := []string{move.askEvent + " " + names[withdrawn[0]], move.askEvent + " " + names[withdrawn[1]], move.issueEvent}
		if !slices.Equal(lines, want) {
			t.Fatalf("the move to %s appends %q, want the asks in the order of their ids and then the issue, %q", move.status, lines, want)
		}
		if told := events[len(events)-1].Payload.ThreadLogins; asJSON(t, told) != asJSON(t, move.told) {
			t.Errorf("the issue's own event of the move to %s names %q, want %q", move.status, told, move.told)
		}
	}
}

// Of asks whose issues have one priority, those that wait on a person come first, and then the one
// that was asked or replied to last.
func TestTheAsksOfV2ComeByTurnThenByTheirLastReply(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t, withOutsideListener(t))
	alice, session := outsidePerson("alice"), outsideSession(outsideOddsSession)
	issue := createOutsideIssue(t, rig.handler, "TURN", "Four questions", "A spec.\n").Key
	ids := map[string]string{}
	for _, name := range []string{"first", "second", "third", "fourth"} {
		ids[name] = decodeBody[outsideAsk](t, session.must(t, rig.handler, http.MethodPost, "/api/v2/issues/"+issue+"/asks",
			map[string]any{"question": "The " + name + " question?"}, http.StatusCreated)).ID
	}
	for _, name := range []string{"second", "first"} {
		alice.must(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"ask_id": ids[name], "body": "What does it cost?"}, http.StatusCreated)
	}

	want := []string{ids["fourth"], ids["third"], ids["first"], ids["second"]}
	for _, sorted := range []struct {
		query      string
		descending bool
		from, to   int
	}{
		{"", false, 0, 4}, {"&sort=-priority", true, 0, 4},
		{"&limit=2", false, 0, 2}, {"&limit=2&offset=2", false, 2, 4}, {"&sort=-priority&limit=2", true, 0, 2},
		{"&waiting_on=none&limit=2", false, 0, 0},
	} {
		var got []string
		for _, ask := range outsideRead[outsideAskPage](t, rig.handler, "/api/v2/asks?project=TURN"+sorted.query).Items {
			got = append(got, ask.ID)
		}
		order := slices.Clone(want)
		if sorted.descending {
			slices.Reverse(order)
		}
		if order = order[sorted.from:sorted.to]; !slices.Equal(got, order) {
			t.Errorf("GET /api/v2/asks?project=TURN%s lists %v, want %v", sorted.query, got, order)
		}
	}
}

func TestTheOpenQuestionsOfASpecLeaveOutTheAnsweredOnes(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := createOutsideIssue(t, rig.handler, "SPEC", "A spec with questions",
		"A spec.\n\n"+outsideAskBlock("asked", "Which way?")+"\n"+outsideAskBlock("answered", "How far?")+"\n"+outsideAskBlock("resolved", "How soon?"))
	rig.settle(t, issue.Spec)
	asks := outsideAsksOf(t, rig.handler, issue.Key, "open")
	for block, ended := range map[string]map[string]any{
		"answered": {"state": "answered", "text": "Two miles.", "expected_edited_at": nil},
		"resolved": {"state": "resolved", "reason": "Found out."},
	} {
		outsidePerson("alice").must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+outsideAskOfBlock(t, asks, block).ID+"/state", ended, http.StatusOK)
	}
	rig.settle(t, issue.Spec)
	for _, target := range []string{"/api/v1/issues/" + issue.Key + "/decisions", "/api/v2/issues/" + issue.Key + "/decisions?include=open_questions"} {
		var listed []string
		for _, ask := range outsideRead[struct {
			OpenQuestions []outsideAsk `json:"open_questions"`
		}](t, rig.handler, target).OpenQuestions {
			listed = append(listed, ask.Question)
		}
		if want := []string{"Which way?"}; !slices.Equal(listed, want) {
			t.Errorf("GET %s lists the open questions %q, want %q", target, listed, want)
		}
	}
}
