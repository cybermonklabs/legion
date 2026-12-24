package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = moduleRoutes("dispatch-asks",
	"DELETE /api/v2/asks/{id}/followers/{session_id}",
	"GET /api/v1/asks/{id}/rewrites/stream",
	"GET /api/v1/me/asks/by-session",
	"GET /api/v1/me/asks/waiting-count",
	"GET /api/v1/projects/{key}/asks/waiting-count",
	"GET /api/v2/artifacts/{id}/asks",
	"GET /api/v2/asks",
	"GET /api/v2/asks/{id}",
	"GET /api/v2/asks/{id}/rewrites/stream",
	"GET /api/v2/issues/{key}/asks",
	"GET /api/v2/me/answers",
	"GET /api/v2/me/asks/by-session",
	"GET /api/v2/me/asks/waiting-count",
	"GET /api/v2/me/inbox",
	"GET /api/v2/me/marks",
	"GET /api/v2/me/marks/{kind}/{id}",
	"GET /api/v2/me/threads",
	"GET /api/v2/projects/{key}/asks/waiting-count",
	"PATCH /api/v2/asks/{id}",
	"PATCH /api/v2/me/marks",
	"PATCH /api/v2/me/marks/{kind}/{id}",
	"POST /api/v1/asks/{id}/instructed-rewrites",
	"POST /api/v1/asks/{id}/rewrites",
	"POST /api/v1/issues/{key}/_test/ask-repair",
	"POST /api/v2/_test/issues/{key}/ask-repair",
	"POST /api/v2/artifacts/{id}/approval-requests",
	"POST /api/v2/artifacts/{id}/asks",
	"POST /api/v2/asks/{id}/instructed-rewrites",
	"POST /api/v2/asks/{id}/rewrites",
	"POST /api/v2/issues/{key}/asks",
	"PUT /api/v2/asks/{id}/followers/{session_id}",
	"PUT /api/v2/asks/{id}/state",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v2/me/inbox": {target: "/api/v2/me/inbox", statement: statementOf(`\bfrom\s+ask_followers\s+where\s+ask_id\s*=\s*any\b`),
		alsoStatement: gateVersionProbe},
	"GET /api/v1/me/asks/waiting-count": {target: "/api/v1/me/asks/waiting-count", statement: inboxCountsStatement},
	"GET /api/v1/me/asks/by-session":    {target: "/api/v1/me/asks/by-session", statement: inboxCountsStatement},
	"GET /api/v1/projects/{key}/asks/waiting-count": {target: "/api/v1/projects/$project/asks/waiting-count",
		statement: inboxCountsStatement},
	"GET /api/v1/asks/{id}/rewrites/stream": {target: "/api/v1/asks/$ask/rewrites/stream", statement: askRewriteDraftRead},
	"GET /api/v2/asks/{id}/rewrites/stream": {target: "/api/v2/asks/$ask/rewrites/stream", statement: askRewriteDraftRead},
	"GET /api/v2/asks":                      {target: "/api/v2/asks?project=$project&include=thread&limit=10", statement: statementOf(`\bfrom\s+asks\s+a\b`), volatile: []volatileMember{{"as_of", readTime}}},
	"GET /api/v2/asks/{id}":                 {target: "/api/v2/asks/$ask?include=thread", statement: statementOf(`\bfrom\s+ask_followers\s+where\s+ask_id\s*=\s*any\b`)},
	"GET /api/v2/me/marks":                  {target: "/api/v2/me/marks?kind=issue", statement: statementOf(`\bfrom\s+user_issue_state\b`)},
	"GET /api/v2/me/marks/{kind}/{id}":      {target: "/api/v2/me/marks/document/$notes", statement: statementOf(`\bfrom\s+user_document_reads\b`)},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/me/answers":                        {from: "GET /api/v1/me/answers"},
	"GET /api/v2/me/asks/by-session":                {from: "GET /api/v1/me/asks/by-session"},
	"GET /api/v2/me/asks/waiting-count":             {from: "GET /api/v1/me/asks/waiting-count"},
	"GET /api/v2/projects/{key}/asks/waiting-count": {from: "GET /api/v1/projects/{key}/asks/waiting-count"},
	"GET /api/v2/artifacts/{id}/asks":               {from: "GET /api/v1/artifacts/{id}/asks", target: "/api/v2/artifacts/$guide/asks?include=thread&limit=10"},
	"GET /api/v2/issues/{key}/asks":                 {from: "GET /api/v1/issues/{key}/asks", target: "/api/v2/issues/$issue/asks?include=thread&limit=10"},
	"GET /api/v2/me/threads":                        {from: "GET /api/v1/me/replies", target: "/api/v2/me/threads?state=inbox"},
})

var _ = AddPostCalls(map[string]postCall{
	"POST /api/v1/asks/{id}/rewrites":            noObject,
	"POST /api/v1/asks/{id}/instructed-rewrites": noObject,
	"POST /api/v1/issues/{key}/_test/ask-repair": noObject,
})

var _ = AddV2CreateCalls(map[string]v2CreateCall{
	"POST /api/v2/issues/{key}/asks":                {postCall: postCalls["POST /api/v1/issues/{key}/asks"]},
	"POST /api/v2/artifacts/{id}/asks":              {postCall: postCalls["POST /api/v1/artifacts/{id}/asks"]},
	"POST /api/v2/artifacts/{id}/approval-requests": {postCall: postCalls["POST /api/v1/artifacts/{id}/approval-requests"]},
})

var _ = AddAsOfEqualityRows([]asOfRow{
	{route: "GET /api/v2/me/inbox", reads: asOfOne(func(*asOfWorld) string { return "/api/v2/me/inbox" }), window: meInboxWindow},
})

var _ = AddDeletedRoutes(map[string]deletedRoute{
	"GET /api/v2/artifacts/{id}/asks":               byID("v2", "/asks", nil),
	"POST /api/v2/artifacts/{id}/asks":              byID("v2", "/asks", fixed(walkAsk)),
	"POST /api/v2/artifacts/{id}/approval-requests": byID("v2", "/approval-requests", fixed(map[string]any{"summary": "Approve the walk."})),
	"GET /api/v2/me/marks/{kind}/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/me/marks/document/" + s.artifact.ID
	}, nil),
	"PATCH /api/v2/me/marks/{kind}/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/me/marks/document/" + s.artifact.ID
	}, fixed(map[string]any{"read_version": 1})),
	"GET /api/v2/me/marks": sentAt(bothDocuments, fixedTarget("/api/v2/me/marks?kind=document"), nil),
	"PATCH /api/v2/me/marks": sentAt(bothDocuments, fixedTarget("/api/v2/me/marks"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"items": []map[string]any{{"kind": "document", "id": s.artifact.ID, "read_version": 1}}}
	}),
	"GET /api/v2/issues/{key}/asks": sentAt(issueDocument, issueTarget("v2", "/asks"), nil),
	"PATCH /api/v2/asks/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v2/asks/" + s.ask },
		fixed(map[string]any{"question": "Which store keeps the walk's records, reworded again?"})),
	"POST /api/v1/asks/{id}/rewrites": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask + "/rewrites" }, nil),
	"POST /api/v2/asks/{id}/rewrites": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v2/asks/" + s.ask + "/rewrites" }, nil),
	"POST /api/v1/asks/{id}/instructed-rewrites": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/asks/" + s.ask + "/instructed-rewrites"
	},
		fixed(map[string]any{"instructions": "Make it shorter."})),
	"POST /api/v2/asks/{id}/instructed-rewrites": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/asks/" + s.ask + "/instructed-rewrites"
	},
		fixed(map[string]any{"instructions": "Make it shorter."})),
	"PUT /api/v2/asks/{id}/state": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v2/asks/" + s.ask + "/state" },
		fixed(map[string]any{"state": "answered", "selected": []string{"Postgres"}, "expected_edited_at": nil})),
	"POST /api/v2/issues/{key}/asks": sentAt(issueDocument, issueTarget("v2", "/asks"), anchored(walkAsk)),
})

var _ = AddDeletedListings(map[string]struct {
	listed listing
	before bool
}{
	"GET /api/v2/me/marks": {listedIn("items"), true},
})

var _ = AddDeletedDocumentAnswers(map[string]deletedDocumentAnswer{
	"GET /api/v2/artifacts/{id}/asks":               answerLive,
	"POST /api/v2/artifacts/{id}/asks":              answer410,
	"POST /api/v2/artifacts/{id}/approval-requests": answer410,
	"GET /api/v2/me/marks/{kind}/{id}":              answer410,
	"PATCH /api/v2/me/marks/{kind}/{id}":            answer410,
	"GET /api/v2/me/marks":                          answerListed,
	"PATCH /api/v2/me/marks":                        answer410,
	"GET /api/v2/issues/{key}/asks":                 answerLive,
	"PUT /api/v2/asks/{id}/state":                   answer410,
	"PATCH /api/v2/asks/{id}":                       answer410,
	"POST /api/v1/asks/{id}/rewrites":               answer410,
	"POST /api/v2/asks/{id}/rewrites":               answer410,
	"POST /api/v1/asks/{id}/instructed-rewrites":    answer410,
	"POST /api/v2/asks/{id}/instructed-rewrites":    answer410,
	"POST /api/v2/issues/{key}/asks":                answer410,
})

var _ = AddRoutesWithTheirOwnValidator(map[string]bool{
	"GET /api/v2/me/inbox": true,
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"POST /api/v2/artifacts/{id}/asks": {
		{Name: "a recipient who has not signed in", Change: refusalBody("asked_of", "unknown@example.com"), Code: apicode.AssigneeNotAllowed},
		{Name: "a quote the document does not hold", Change: refusalDocumentAnchor("quote", "words the tour never wrote"), Code: apicode.TargetNotFound},
		{Name: "a quote the document holds in several places", Change: refusalDocumentAnchor("quote", "a"), Code: apicode.TargetAmbiguous},
		{Name: "a mark_id the document does not hold", Change: refusalDocumentAnchor("mark_id", "mark-the-tour-never-made"), Code: apicode.AnchorMissing},
	},
	"POST /api/v2/issues/{key}/asks": {
		{Name: "a recipient who has not signed in", Change: refusalBody("asked_of", "unknown@example.com"), Code: apicode.AssigneeNotAllowed},
		{Name: "a quote the spec does not hold", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "words the tour never wrote"}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "a"}), Code: apicode.TargetAmbiguous},
		{Name: "an anchor naming no document of the issue", Change: refusalBody("anchor", map[string]any{"artifact": "no-such-document", "quote": "a"}), Code: apicode.NotFound},
	},
})

var _ = AddStoredTextReads(map[string]storedTextRead{
	"GET /api/v2/asks/{id}": {also: []string{"/api/v2/asks/$resolvedAsk?include=thread"}, why: "the drive names an answered ask, which carries no resolution"},
})

var _ = AddNoTextAtPath(map[string]map[string]string{
	"GET /api/v2/me/inbox": {
		"items.[].ask.answer.selected":            noAnswerOnAnOpenAsk,
		"items.[].ask.answer.text":                noAnswerOnAnOpenAsk,
		"items.[].ask.resolution.reason":          noAnswerOnAnOpenAsk,
		"items.[].ask.thread.answers.[].selected": noAnswerOnAnOpenAsk,
		"items.[].ask.thread.answers.[].text":     noAnswerOnAnOpenAsk,
	},
	"GET /api/v2/asks": {
		"items.[].answer.selected":            noAnswerOnAnOpenAsk,
		"items.[].answer.text":                noAnswerOnAnOpenAsk,
		"items.[].resolution.reason":          noAnswerOnAnOpenAsk,
		"items.[].thread.answers.[].selected": noAnswerOnAnOpenAsk,
		"items.[].thread.answers.[].text":     noAnswerOnAnOpenAsk,
	},
})

var _ = AddTourSteps("asks", asksTourSteps)

func asksTourSteps() []tourStep {
	alice := tourPerson("alice")
	askMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}}
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	onAsk := func(query url.Values, body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": tour.ask(t, tour.issue(t))}, Query: query, Body: body, As: alice}
		}
	}
	follower := func(session func(*testing.T, *routeTour) string) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": tour.ask(t, tour.issue(t)), "session_id": session(t, tour)}, As: alice}
		}
	}
	state := func(name string, body map[string]any) tourStep {
		return tourStep{
			Method: http.MethodPut, Pattern: "/asks/{id}/state", Name: name, Status: http.StatusOK,
			Setup: onAsk(nil, body), Missing: askMissing,
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/asks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.ask(t, tour.issue(t))
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/asks", Name: "waiting on me, with the thread and the mark", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.ask(t, issue)
				project, _, _ := strings.Cut(issue.Key, "-")
				return tourRequest{Query: url.Values{
					"waiting_on": {"me"}, "include": {"thread,mark"}, "state": {"all"},
					"project": {project}, "sort": {"-created_at"},
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/asks", Name: "a source's question map", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"source": {"artifact:" + tour.issue(t).Document}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}", Status: http.StatusOK,
			Setup: onAsk(nil, nil), Missing: askMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}", Name: "with the thread and the mark", Status: http.StatusOK,
			Setup: onAsk(url.Values{"include": {"thread,mark"}}, nil), Missing: askMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/asks/{id}", Name: "a reword", Status: http.StatusOK,
			Setup: onAsk(nil, map[string]any{"question": "Which way does the tour go now?", "urgency": "high"}), Missing: askMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/asks/{id}", Name: "a hand-on", Status: http.StatusOK,
			Setup: onAsk(nil, map[string]any{"asked_of": "alice"}), Missing: askMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/asks/{id}/followers/{session_id}", Status: http.StatusNoContent,
			Setup:   follower(func(*testing.T, *routeTour) string { return tourSession }),
			Missing: askMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/asks/{id}/followers/{session_id}", Status: http.StatusOK,
			Setup:   follower(func(*testing.T, *routeTour) string { return "session-tour-follower-" + uuid.NewString()[:8] }),
			Missing: askMissing,
		},
		state("answered", map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil}),
		state("resolved", map[string]any{"state": "resolved", "reason": "Settled on the issue."}),
		state("retracted", map[string]any{"state": "retracted", "reason": "Asked in the wrong place."}),
		state("declined", map[string]any{"state": "declined", "reason": "Decide it yourself."}),
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/asks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.ask(t, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/asks", Name: "the open ones, with the thread and the mark", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.ask(t, issue)
				return tourRequest{
					Path: map[string]string{"key": issue.Key}, Query: url.Values{"state": {"open"}, "include": {"thread,mark"}}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/asks", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.issue(t).Key},
					Body: map[string]any{"question": "Does the tour open asks?", "options": []map[string]any{{"label": "Yes"}, {"label": "No"}}},
					As:   alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/me/asks/waiting-count", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.ask(t, tour.issue(t))
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/asks/waiting-count", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.ask(t, issue)
				project, _, _ := strings.Cut(issue.Key, "-")
				return tourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/me/asks/by-session", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.ask(t, tour.issue(t))
				return tourRequest{As: alice}
			},
		},
	}
}

var _ = AddTourSteps("documents-asks", documentsAsksTourSteps)

func documentsAsksTourSteps() []tourStep {
	alice := tourPerson("alice")
	documentMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}
	onSpec := func(query url.Values, body func(*testing.T, *routeTour, tourIssue) any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			request := tourRequest{Path: map[string]string{"id": issue.Document}, Query: query, As: alice}
			if body != nil {
				request.Body = body(t, tour, issue)
			}
			return request
		}
	}
	onProjectDocument := func(query url.Values, body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": tour.document(t)}, Query: query, Body: body, As: alice}
		}
	}
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Status: http.StatusCreated,
			Setup: onSpec(nil, func(*testing.T, *routeTour, tourIssue) any {
				return map[string]any{"summary": "The tour asks for the spec's approval."}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/asks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				document := tour.document(t)
				tour.documentAsk(t, document)
				return tourRequest{Path: map[string]string{"id": document}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/asks", Name: "the open ones, with the thread and the mark", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				document := tour.document(t)
				tour.documentAsk(t, document)
				return tourRequest{
					Path: map[string]string{"id": document}, Query: url.Values{"state": {"open"}, "include": {"thread,mark"}}, As: alice,
				}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/asks", Status: http.StatusCreated,
			Setup:   onProjectDocument(nil, map[string]any{"question": "Does the tour ask on a document?"}),
			Missing: documentMissing,
		},
	}
}

var _ = AddTourSteps("logs-asks", logsAsksTourSteps)

func logsAsksTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/me/threads", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"kind": {"reply,agent"}, "state": {"inbox"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/threads", Name: "the dismissed threads below a position", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				before := time.Now().UTC().Format(time.RFC3339Nano) + "," + uuid.NewString()
				return tourRequest{Query: url.Values{"state": {"dismissed"}, "before": {before}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/inbox", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"state": {"unread"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/inbox", Name: "the counts alone", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"shape": {"counts"}}, As: alice}
			},
		},
	}
}

var _ = AddTourSteps("rewrite", rewriteTourSteps)

func rewriteTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/asks/{id}/rewrites", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.ask(t, tour.issue(t))}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/asks/{id}/instructed-rewrites", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"id": tour.ask(t, tour.issue(t))},
					Body: map[string]any{"instructions": "Make it shorter."}, As: alice,
				}
			},
			Missing:           []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
			RefusesUndeclared: true,
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}/rewrites/stream", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.ask(t, tour.issue(t))}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
		},
	}
}

var _ = AddTourSteps("me-asks", meAsksTourSteps)

func meAsksTourSteps() []tourStep {
	alice := tourPerson("alice")
	targets := []struct {
		kind    string
		target  func(*testing.T, *routeTour) string
		missing []tourMissing
	}{
		{"issue", func(t *testing.T, tour *routeTour) string { return tour.issue(t).Key }, []tourMissing{
			{Param: "id", Value: "NOPE-1", Code: apicode.IssueNotFound},
		}},
		{"agent", func(*testing.T, *routeTour) string { return tourRecipient }, nil},
		{"document", func(t *testing.T, tour *routeTour) string { return tour.document(t) }, []tourMissing{
			{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound},
		}},
		{"thread", func(t *testing.T, tour *routeTour) string { return tour.comment(t, tour.issue(t)) }, []tourMissing{
			{Param: "id", Value: uuid.NewString(), Code: apicode.ThreadNotFound},
		}},
		{"message", func(t *testing.T, tour *routeTour) string { return tour.directMessage(t) }, []tourMissing{
			{Param: "id", Value: uuid.NewString(), Code: apicode.MessageNotFound},
		}},
		{"ask", func(t *testing.T, tour *routeTour) string { return tour.ask(t, tour.issue(t)) }, []tourMissing{
			{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound},
		}},
	}
	writes := map[string]func(t *testing.T, tour *routeTour, target string) any{
		"issue": func(*testing.T, *routeTour, string) any {
			return map[string]any{"pinned": true, "last_read_seq": 1, "pinned_items": []string{"pinned_items:event:1"}}
		},
		"agent":    func(*testing.T, *routeTour, string) any { return map[string]any{"pinned": true} },
		"document": func(*testing.T, *routeTour, string) any { return map[string]any{"read_version": 1} },
		"thread": func(*testing.T, *routeTour, string) any {
			return map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}
		},
		"message": func(*testing.T, *routeTour, string) any { return map[string]any{"dismissed": false} },
		"ask": func(*testing.T, *routeTour, string) any {
			return map[string]any{"snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
		},
	}
	onMark := func(kind string, target func(*testing.T, *routeTour) string, body func(*testing.T, *routeTour, string) any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			id := target(t, tour)
			request := tourRequest{Path: map[string]string{"kind": kind, "id": id}, As: alice}
			if body != nil {
				request.Body = body(t, tour, id)
			}
			return request
		}
	}
	thread := func(t *testing.T, tour *routeTour) string { return tour.comment(t, tour.issue(t)) }
	ask := func(t *testing.T, tour *routeTour) string { return tour.ask(t, tour.issue(t)) }
	now := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }
	steps := []tourStep{
		{
			Method: http.MethodGet, Pattern: "/me/answers", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
		{
			Method: http.MethodGet, Pattern: "/me/marks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.pinIssue(t)
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/marks", Name: "one kind on the targets named", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"kind": {"issue"}, "id": {tour.pinIssue(t), "NOPE-1"}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks", Name: "named marks of several kinds", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				comment := thread(t, tour)
				return tourRequest{Body: map[string]any{"items": []map[string]any{
					{"kind": "issue", "id": tour.issue(t).Key, "pinned": true},
					{"kind": "agent", "id": tourRecipient, "read_through": now()},
					{"kind": "thread", "id": comment, "dismissed": true, "version": tour.threadVersion(t, comment)},
					{"kind": "ask", "id": ask(t, tour), "snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
				}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks", Name: "the narrowing read", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				thread(t, tour)
				return tourRequest{Body: map[string]any{"filter": map[string]any{"kind": []string{"reply"}}, "set": map[string]any{"read_through": now()}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks", Name: "the narrowing dismissed", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				thread(t, tour)
				return tourRequest{Body: map[string]any{"set": map[string]any{"dismissed_through": now()}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks", Name: "the narrowing put back", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"filter": map[string]any{}, "set": map[string]any{"dismissed": false}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Name: "thread dismissed under its version", Status: http.StatusOK,
			Setup: onMark("thread", thread, func(t *testing.T, tour *routeTour, id string) any {
				return map[string]any{"dismissed": true, "version": tour.threadVersion(t, id)}
			}),
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ThreadNotFound}},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Name: "thread put back", Status: http.StatusOK,
			Setup:   onMark("thread", thread, func(*testing.T, *routeTour, string) any { return map[string]any{"dismissed": false} }),
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ThreadNotFound}},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Name: "message dismissed as the page drew it", Status: http.StatusOK,
			Setup: onMark("message", func(t *testing.T, tour *routeTour) string { return tour.directMessage(t) },
				func(*testing.T, *routeTour, string) any {
					return map[string]any{"dismissed": true, "newest_reply": uuid.NewString(), "unread_replies": []string{}}
				}),
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.MessageNotFound}},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Name: "ask un-snoozed", Status: http.StatusOK,
			Setup:   onMark("ask", ask, func(*testing.T, *routeTour, string) any { return map[string]any{"snoozed_until": nil} }),
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}},
		},
	}
	for _, target := range targets {
		steps = append(steps,
			tourStep{
				Method: http.MethodGet, Pattern: "/me/marks/{kind}/{id}", Name: target.kind, Status: http.StatusOK,
				Setup: onMark(target.kind, target.target, nil), Missing: target.missing,
			},
			tourStep{
				Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Name: target.kind, Status: http.StatusOK,
				Setup: onMark(target.kind, target.target, writes[target.kind]), Missing: target.missing,
			},
		)
	}
	return steps
}
