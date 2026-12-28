package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const outsideOddsSession = "session-asks-at-odds"

func withOutsideListener(t *testing.T) func(*testServerOptions) {
	t.Helper()
	listener, _ := newFakeListener(t, nil, []map[string]any{{
		"session_id": outsideOddsSession, "title": "Asks at odds", "dir": "/work", "machine_id": "host", "state": "live", "last_seen": time.Now().UnixMilli(),
	}})
	return func(options *testServerOptions) { options.envoyURL = listener }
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

	priority := createTestPriority(t, rig.handler, map[string]any{"id": "odds", "title": "Asks at odds", "owner": "alice"}, "alice").ID
	for _, name := range []string{"open row", "open node", "plain"} {
		key := issues[name]
		alice.must(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"advances": []string{priority}, "advances_revision": readTestIssue(t, rig.handler, key).AdvancesRevision}, http.StatusOK)
	}
	for _, fill := range []string{"priority_members_fill", "priority_members_fields_fill", "priority_members_order_fill", "issue_resolved_fill"} {
		seedExec(t, rig.database, "the end of "+fill, `update `+fill+` set done = true`)
	}
	filled := http.NewServeMux()
	testcleanup.Add(t, Register(filled, t.Context(), rig.deps).Wait)
	servers := map[string]http.Handler{"that waits for the priority fills": rig.handler, "whose priority fills are done": filled}
	type counted struct {
		Key      string `json:"key"`
		OpenAsks int    `json:"open_asks"`
	}
	type page struct {
		Items []counted `json:"items"`
	}
	for target, want := range map[string]map[string]int{
		"/api/v1/issues?project=ODDS":                {"closed issue": 0, "open row": 1, "open node": 0, "plain": 1},
		"/api/v1/issues?advances=" + priority:        {"open row": 1, "open node": 0, "plain": 1},
		"/api/v2/issues?project=ODDS":                {"closed issue": 0, "open row": 1, "open node": 0, "plain": 1},
		"/api/v2/issues?project=ODDS&open_asks=true": {"open row": 1, "plain": 1},
	} {
		for state, server := range servers {
			var listed []counted
			if strings.HasPrefix(target, "/api/v1") {
				listed = outsideRead[[]counted](t, server, target)
			} else {
				listed = outsideRead[page](t, server, target).Items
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
				t.Errorf("GET %s of a server %s counts the open asks %v, want %v", target, state, counts, want)
			}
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
	want = map[string]int{"project ODDS": 4, "session " + outsideOddsSession: 4}
	for state, server := range servers {
		want["priority odds of a server "+state] = 2
		for _, held := range outsideRead[struct {
			Priorities []struct {
				ID   string `json:"id"`
				Work struct {
					OpenAsks int `json:"open_asks"`
				} `json:"work"`
			} `json:"priorities"`
		}](t, server, "/api/v1/priorities").Priorities {
			totals["priority "+held.ID+" of a server "+state] = held.Work.OpenAsks
		}
	}
	if asJSON(t, totals) != asJSON(t, want) {
		t.Errorf("once the issue of the open node is closed, the open asks count %v, want those whose rows are open, %v", totals, want)
	}
}

func TestEachWriteKeepsItsOwnTestOfOpenWhereAnAsksRowAndNodeDisagree(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t, withOutsideListener(t))
	seedPeople(t, rig.database, mentionBob, mentionCarol)
	deps := rig.deps
	deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: rig.database}, ids)
	}
	naming := http.NewServeMux()
	testcleanup.Add(t, Register(naming, t.Context(), deps).Wait)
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

	var states []string
	for _, event := range outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "comment.created") {
		states = append(states, names[event.Payload.AskID]+" "+event.Payload.AskState)
	}
	if want := []string{"open row answered", "open node open", "plain open"}; !slices.Equal(states, want) {
		t.Errorf("the events of the three comments call their asks %q, want %q", states, want)
	}

	withdrawn := []string{openRow, plain}
	slices.Sort(withdrawn)
	for _, move := range []struct {
		status, asks, issue string
		told                []string
	}{
		{status: "done", asks: "ask.resolved", issue: "issue.closed", told: []string{}},
		{status: "todo", asks: "ask.opened", issue: "issue.updated", told: []string{mentionBob}},
	} {
		before := len(outsideEventsOf(t, rig.handler, issue.Key))
		alice.must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": move.status}, http.StatusOK)
		events := outsideEventsOf(t, rig.handler, issue.Key)[before:]
		lines := make([]string, len(events))
		for index, event := range events {
			lines[index] = strings.TrimSpace(event.Type + " " + names[event.Payload.ID])
		}
		want := []string{move.asks + " " + names[withdrawn[0]], move.asks + " " + names[withdrawn[1]], move.issue}
		if !slices.Equal(lines, want) {
			t.Fatalf("the move to %s appends %q, want the asks in the order of their ids and then the issue, %q", move.status, lines, want)
		}
		if told := events[len(events)-1].Payload.ThreadLogins; asJSON(t, told) != asJSON(t, move.told) {
			t.Errorf("the issue's own event of the move to %s names %q, want %q", move.status, told, move.told)
		}
	}
}
