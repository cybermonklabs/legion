package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// If this test fails because it is brittle, delete it.
func TestPresentAskReadsDoNotUseEventsAskState(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	probe := newRelationProbe()
	handler, db, _, _ := newRegisteredTestServer(t, testServerOptions{tracer: probe})
	issue := createInteractionIssue(t, handler, "APIX", "One ask to read", "")
	noise := asOfIssue(t, handler, map[string]any{"project": "APIX", "title": "Other asks"})
	list := "/api/v1/issues/" + issue.Key + "/asks"
	ask := decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, list,
		map[string]any{"question": "Which plan reads the history?"}))
	one := "/api/v1/asks/" + ask.ID
	edited := decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPatch, one,
		map[string]any{"question": "Which index reads the history?"}))
	asOfWrite(t, handler, http.MethodPost, one+"/answer", map[string]any{
		"text": "An index keyed by ask ID.", "expected_edited_at": edited.EditedAt,
	}, "alice")

	tag, err := db.Pool.Exec(ctx, `update events set published_destinations = array[$2::text]
		where type = 'ask.answered' and payload->>'id' = $1`, ask.ID, contracts.LegacyAgentSubject(asOfAgentSession))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark the answer delivered: %s, %v", tag, err)
	}
	// The follower reads search comment and follow events too. Without rows of those types, their small partial
	// indexes cost less than the ids that the functions give.
	types := append(asof.AskStateTypes(), "comment.created", "ask.follower_added")
	seedExec(t, db, "outside asks and the event types that an ask's reads search", `
		with other_asks as (
			insert into asks (id, issue_key, author, question, options)
			select md5('outside ask ' || n)::uuid, $1, '{"kind":"user","id":"alice"}', 'An unrelated ask', '[]'
			from generate_series(1, 4000) n returning id
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select i.key, i.last_seq + row_number() over (), s.type, '{"kind":"user","id":"alice"}',
		       jsonb_build_object('id', a.id, 'ask_id', a.id), false
		from issues i cross join other_asks a cross join unnest($2::text[]) as s(type)
		where i.key = $1`, noise.Key, types)
	if err := testdb.ExecSetupMaintenance(ctx, db.Pool, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}

	answers := "/api/v1/agents/" + asOfAgentSession + "/answers"
	const singleAskRoute = "GET /api/v1/asks/{id}"
	routes := []asOfProbeRead{
		{route: "GET /api/v1/issues/{key}/asks", target: list + "?state=all&thread=1", caller: "alice"},
		{route: singleAskRoute, target: one, caller: "alice"},
		{route: "GET /api/v1/agents/{session_id}/answers", target: answers, caller: "alice"},
	}
	for _, read := range routes {
		r := httptest.NewRequestWithContext(context.WithValue(ctx, probedRead{}, read), http.MethodGet, read.target, nil)
		r.Header.Set("X-Dispatch-User", read.caller)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", read.route, response.Code, response.Body)
		}
		if read.target == answers {
			feed := decodeBody[displaymodel.SessionAnswersResponse](t, response)
			if len(feed.Items) != 1 || feed.Items[0].ID != ask.ID || feed.Items[0].Kind != model.SessionAnswerKindAnswer {
				t.Fatalf("%s: want the seeded answer, got %+v", read.route, feed.Items)
			}
		}
	}
	statements := probe.recorded()
	requirePresentKeys := func(t testing.TB, plan json.RawMessage, subject string) {
		t.Helper()
		if keys := calledEventKeys(t, plan); !slices.Contains(keys, "dispatch_ask_event_keys") || slices.Contains(keys, "dispatch_ask_state_event_keys") {
			t.Errorf("%s finds its events by %v, want dispatch_ask_event_keys, which searches events_ask_payload_id, and not dispatch_ask_state_event_keys:\n%s",
				subject, keys, plan)
		}
	}
	readEvents := map[string]int{}
	for _, s := range statements {
		if !planned(s.sql) || !strings.Contains(s.sql, "events") {
			continue
		}
		plan := explaintest.AnalyzedPlanUnder(t, ctx, db.Pool, s.sql, requestSettings, dismissedScaleArgs(s.args)...)
		if !slices.ContainsFunc(explaintest.Nodes(t, plan), func(node explaintest.Node) bool { return node.Relation == "events" }) {
			continue
		}
		readEvents[s.read.route]++
		subject := s.read.route + ": " + s.sql
		keys := calledEventKeys(t, plan)
		// An approval's follower can begin with the hand-back of its ask, a type that events_ask_state alone holds.
		if !strings.Contains(s.sql, asof.FollowerActorSQL("f")) && (s.read.route == singleAskRoute || len(keys) > 0) {
			requirePresentKeys(t, plan, subject)
		}
		if s.read.route == singleAskRoute {
			requireEventsByKeys(t, plan, subject, keys...)
		}
	}
	for _, read := range routes {
		if readEvents[read.route] == 0 {
			t.Errorf("%s: no recorded statement planned an events read", read.route)
		}
	}
	if readEvents[singleAskRoute] < 3 {
		t.Errorf("%s: %d statements read events, want at least 3", singleAskRoute, readEvents[singleAskRoute])
	}

	atCut := planAsRequest(t, db, `select e.id from `+asof.AskEventsAtCut("$1::text[]", "now()"), []string{ask.ID})
	explaintest.RequireControlFails(t, "the read of an ask's events at a cut", "the control", "a present read from a read at a cut",
		atCut, func(t testing.TB) { requirePresentKeys(t, atCut, "the read at a cut") })
}
