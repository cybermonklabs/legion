package api

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-agents holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-agents",
	"GET /api/v1/agents/states",
	"GET /api/v1/agents/{session_id}/stream/history",
	"GET /api/v2/agents",
	"GET /api/v2/agents/states",
	"GET /api/v2/agents/{session_id}/answers",
	"GET /api/v2/agents/{session_id}/stream/history",
	"GET /api/v2/known-sessions",
	"POST /api/v1/agents/{session_id}/interrupts",
	"POST /api/v1/agents/{session_id}/stream/_test/publish",
	"POST /api/v2/_test/agents/{session_id}/stream/publish",
	"POST /api/v2/agents/{session_id}/interrupts",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1/agents/states": {target: "/api/v1/agents/states?id=$session", statement: statementOf(`\bleft\s+join\s+route_roster\s+r\s+on\s+true\b`)},
	"GET /api/v1/agents/{session_id}/stream/history": {
		target:     "/api/v1/agents/" + plannerSessionID + "/stream/history?before=probe",
		fromMemory: "it relays the session's own answer without reading Postgres; this fixture has no relay",
		status:     http.StatusServiceUnavailable, readOnlyRefused: true,
	},
	"GET /api/v2/agents/{session_id}/stream/history": {
		target:     "/api/v2/agents/" + plannerSessionID + "/stream/history?before=probe",
		fromMemory: "it relays the session's own answer without reading Postgres; this fixture has no relay",
		status:     http.StatusServiceUnavailable, readOnlyRefused: true,
	},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/agents":                      {from: "GET /api/v1/agents"},
	"GET /api/v2/agents/states":               {from: "GET /api/v1/agents/states"},
	"GET /api/v2/agents/{session_id}/answers": {from: "GET /api/v1/agents/{session_id}/answers", target: "/api/v2/agents/$session/answers?from=$answersSince"},
	"GET /api/v2/known-sessions":              {from: "GET /api/v1/agents/known", target: "/api/v2/known-sessions?id=$session"},
})

var _ = AddPostCalls(map[string]postCall{
	"POST /api/v1/agents/{session_id}/stream/_test/publish": noObject,
})

var _ = AddV2CreateCalls(map[string]v2CreateCall{
	// Stop can mark existing delivery attempts, but does not create a project-owned object.
	"POST /api/v2/agents/{session_id}/interrupts": {postCall: noObject},
})

var _ = AddTestHookNames([]string{
	"POST /api/v1/agents/{session_id}/stream/_test/publish",
})

var _ = AddGoingMutatingRoutesWithNoTool([]string{
	// The stop belongs to the live view, not the command bar's graph operations.
	"POST /api/v1/agents/{session_id}/interrupts",
})

var _ = AddV1TaggedReads([]string{
	"GET /api/v1/agents/states",
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v1/agents/states":                      "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/agents/{session_id}/stream/history": "a live session that answers its cursor through the agent stream relay (NATS)",
	"GET /api/v2/agents":                             "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/agents/states":                      "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/agents/{session_id}/stream/history": "a live session that answers its cursor through the agent stream relay (NATS)",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"GET /api/v2/agents/{session_id}/answers": {
		{Name: "a session_id that is no session id", Change: refusalPath("session_id", "no session"), Code: apicode.InvalidSessionID},
	},
	"GET /api/v2/agents/{session_id}/stream/history": {
		{Name: "a session_id that is not a UUID", Change: refusalPath("session_id", "no session"), Code: apicode.SessionIDInput},
		{Name: "an empty cursor", Change: refusalQueryReplaced("before", ""), Code: apicode.InvalidQuery},
		{Name: "a cursor the session did not answer", Change: refusalQueryReplaced("before", "unanswered"), Code: apicode.AgentHistoryNoAnswer},
	},
	"GET /api/v2/known-sessions": {
		{Name: "an id that is no session id", Change: refusalQuery("id", "no session"), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/agents/{session_id}/interrupts": {
		{Name: "an id that is no uuid", Change: refusalPath("session_id", "not-a-uuid"), Code: apicode.SessionIDInput},
		{Name: "an empty turn id", Change: refusalBody("turn_id", ""), Code: apicode.InterruptInput},
		{Name: "no session answers", Change: refusalPath("session_id", "cccccccc-cccc-4ccc-accc-cccccccccccc"), Code: apicode.AgentNoAnswer},
		{Name: "a person-scoped broker token naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v1/agents/states", class: noVersion, handler: "(*server).listAgentStates"},
	{route: "GET /api/v1/agents/{session_id}/stream/history", class: noVersion, handler: "(*server).getAgentStreamHistory"},
	{route: "GET /api/v2/agents", class: noVersion, handler: "(*server).listAgentsV2"},
	{route: "GET /api/v2/agents/states", class: noVersion, handler: "(*server).listAgentStates"},
	{route: "GET /api/v2/agents/{session_id}/answers", class: noVersion, handler: "(*server).listSessionAnswersV2"},
	{route: "GET /api/v2/agents/{session_id}/stream/history", class: noVersion, handler: "(*server).getAgentStreamHistory"},
	{route: "GET /api/v2/known-sessions", class: noVersion, handler: "(*server).listKnownSessionsV2"},
})

var _ = AddTourSteps("misc-agents", miscAgentsTourSteps)

// miscAgentsTourSteps are the route tour's steps of the agent routes: the sessions, their states,
// a session's answers and its stream's history, and the known sessions.
func miscAgentsTourSteps() []tourStep {
	alice := tourPerson("alice")
	asAlice := func(query url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(*testing.T, *routeTour) tourRequest { return tourRequest{Query: query, As: alice} }
	}
	window := func() (string, string) {
		return time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/agents", Status: http.StatusOK,
			Setup: asAlice(url.Values{"limit": {"5"}}),
		},
		{
			// The tour's recipient session by id and a role no session holds; the tour's listener
			// lists no session, so the read answers no item.
			Method: http.MethodGet, Pattern: "/agents/states", Status: http.StatusOK,
			Setup: asAlice(url.Values{"id": {tourRecipient}, "role": {"tour-role"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/answers", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				from, to := window()
				return tourRequest{
					Path:  map[string]string{"session_id": tourRecipient},
					Query: url.Values{"from": {from}, "to": {to}, "max_chars": {"1000"}, "limit": {"10"}},
					As:    alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/stream/history", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *routeTour) tourRequest {
				tour.agentStream.SetHistory(plannerSessionID, "probe", agentstream.Frame(agentHistoryEmptyPage))
				return tourRequest{
					Path: map[string]string{"session_id": plannerSessionID}, Query: url.Values{"before": {"probe"}}, As: alice,
				}
			},
		},
		{
			// The tour's recipient session and one no record names, which is answered no row.
			Method: http.MethodGet, Pattern: "/known-sessions", Status: http.StatusOK,
			Setup: asAlice(url.Values{"id": {tourRecipient, "session-nobody-recorded"}}),
		},
	}
}

var _ = AddTourSteps("threads-agents", threadsAgentsTourSteps)

// threadsAgentsTourSteps is the route tour's step of a session's interrupt.
func threadsAgentsTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/interrupts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"session_id": interruptTestSession},
					Body: map[string]any{"turn_id": "turn-already-ended"}, As: alice,
				}
			},
		},
	}
}
