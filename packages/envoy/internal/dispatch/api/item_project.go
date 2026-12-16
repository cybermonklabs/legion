package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// itemPathOf is the object whose project decides who reads what a route's path names beside the
// documents documentPathOf names: the issue of /issues/{key} and of every route under it, and the
// ask, the comment or the message of /asks/{id}, /comments/{id} or /messages/{id} and of every
// route under each, at either version and for a person's own state of one (/me/issues/{key},
// /me/asks/{id}) as for any other route. An issue's message by its id stands under its issue, so
// the issue's project holds it. It reads the route's own pattern, so a route added under one of
// those paths is held without being named anywhere.
func itemPathOf(route apiRoute) projectPath {
	if documentPathOf(route) != projectPathNone {
		return projectPathNone
	}
	switch {
	case holdsSegments(route.Pattern, "/issues/{key}"):
		return projectPathIssue
	case holdsSegments(route.Pattern, "/asks/{id}"):
		return projectPathAsk
	case holdsSegments(route.Pattern, "/comments/{id}"):
		return projectPathComment
	case holdsSegments(route.Pattern, "/messages/{id}"):
		return projectPathMessage
	}
	return projectPathNone
}

// withinSeenItem runs the project check of the issue, the ask, the comment or the message a
// route's path names (itemPathOf): a caller that does not read the item's project now
// (readsDocumentProjectOf) is answered what the route answers an item that does not exist
// (hiddenItemAnswer), and its handler does not run. register puts it around the handler, where
// the handler would look the item up, so such a request meets every layer that a request for an
// item that does not exist meets, and the keyed layer keeps and echoes the one answer as it does
// that one's. An item of no project, a direct message or an item of an agent's conversation file,
// is the handler's to answer, by the rules it always had. The route that answers no 404 for an id
// it does not hold (idRoute.NoNotFound) answers every id alike, and changes nothing but the
// caller's own row, so it is left unwrapped.
func (s *server) withinSeenItem(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	of := itemPathOf(route)
	resolve, named := s.resolverOf(of)
	if !named || route.IDs != nil && route.IDs.NoNotFound {
		return handler
	}
	hidden := hiddenItemAnswer(route, of)
	return func(w http.ResponseWriter, r *http.Request) {
		if r, ok := s.readsDocumentProjectOf(w, r, resolve, hidden); ok {
			handler(w, r)
		}
	}
}

// hiddenItemAnswer is what route answers an item it names that does not exist, which is the
// answer of an item its caller may not read: the route's handlers answer a missing one in more
// than one way, so it is chosen here, at mount, from the route's facts, and
// TestAPrivateProjectsItemAnswersAsAMissingOne holds every route to it.
//
// A row of /api/v2, at either path it is served at (apiRoute.columns), answers a missing issue 404
// ISSUE_NOT_FOUND naming it, and a missing ask, comment or message the 404 its IDs column names
// with "no <kind> has the id <id>". A route file of /api/v1 answers the 404 NOT_FOUND "not found" a
// row nobody holds gets (writeHandlerError), or, where its IDs column names an ask's, a comment's or
// a message's own code, "<kind> not found". The routes of /api/v1 whose handlers answer otherwise
// are named in hiddenIssueAnswersV1.
func hiddenItemAnswer(route apiRoute, of projectPath) http.HandlerFunc {
	if of == projectPathIssue {
		if answer, named := hiddenIssueAnswersV1[route.Method+" "+route.Pattern]; named {
			return answer
		}
		if strings.HasSuffix(route.Pattern, "/issues/{key}/map") {
			return answerError(apicode.IssueNotFound, func(*http.Request) string { return "issue not found" })
		}
		if route.columns {
			return answerError(apicode.IssueNotFound, func(r *http.Request) string { return "no issue " + r.PathValue("key") })
		}
		return answerError(apicode.NotFound, func(*http.Request) string { return "not found" })
	}
	code, kind := apicode.NotFound, map[projectPath]string{projectPathAsk: "ask", projectPathComment: "comment", projectPathMessage: "message"}[of]
	if route.IDs != nil && !route.IDs.NotFound.IsZero() {
		code = route.IDs.NotFound
	}
	switch {
	case code == apicode.NotFound:
		return answerError(code, func(*http.Request) string { return "not found" })
	case route.columns:
		return answerError(code, func(r *http.Request) string { return "no " + kind + " has the id " + r.PathValue("id") })
	}
	return answerError(code, func(*http.Request) string { return kind + " not found" })
}

// hiddenIssueAnswersV1 are the routes of /api/v1 whose handlers answer an issue that does not
// exist other than with 404 NOT_FOUND "not found": a list of the issue's rows, which reads none,
// the Decisions read, which reads none of its parts, and the routes whose handler words its own 404.
var hiddenIssueAnswersV1 = map[string]http.HandlerFunc{
	"GET /api/v1/issues/{key}/asks":     answerEmptyList,
	"GET /api/v1/issues/{key}/comments": answerEmptyList,
	"GET /api/v1/issues/{key}/events":   answerEmptyList,
	"GET /api/v1/issues/{key}/handoffs": answerEmptyList,
	"GET /api/v1/issues/{key}/messages": answerEmptyList,
	"GET /api/v1/issues/{key}/decisions": func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, issueDecisions{Entries: []decisionEntry{}, OpenQuestions: []issueAskRow{}, Decisions: []displaymodel.Decision{}})
	},
	"GET /api/v1/issues/{key}/constraints":  answerError(apicode.NotFound, func(*http.Request) string { return "issue not found" }),
	"GET /api/v1/issues/{key}/coverage":     answerError(apicode.NotFound, func(*http.Request) string { return "issue not found" }),
	"GET /api/v1/issues/{key}/proposed":     answerError(apicode.NotFound, func(*http.Request) string { return "issue not found" }),
	"GET /api/v1/issues/{key}/results":      answerError(apicode.NotFound, func(*http.Request) string { return "issue not found" }),
	"GET /api/v1/issues/{key}/role-holders": answerError(apicode.IssueNotFound, func(r *http.Request) string { return "no issue " + r.PathValue("key") }),
	"GET /api/v1/issues/{key}/subscribers":  answerError(apicode.IssueNotFound, func(r *http.Request) string { return "no issue " + r.PathValue("key") }),
	"GET /api/v1/issues/{key}/handoffs/{phase}/latest": answerError(apicode.HandoffNotFound, func(r *http.Request) string {
		return "issue " + r.PathValue("key") + " has no " + r.PathValue("phase") + " handoff"
	}),
	"POST /api/v1/issues/{key}/nodes/{id}/settle": answerError(apicode.NotFound, func(r *http.Request) string {
		return fmt.Sprintf("no node %q under %s", r.PathValue("id"), r.PathValue("key"))
	}),
}

// answerError answers the refusal coded code with the message message makes of the request.
func answerError(code apicode.Code, message func(*http.Request) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { writeError(w, r, code, message(r)) }
}

// answerEmptyList answers a list that holds nothing.
func answerEmptyList(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, []struct{}{})
}
