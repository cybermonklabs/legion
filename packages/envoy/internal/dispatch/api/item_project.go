package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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

// itemProjectsBy are the statements documentsHiddenFrom reads the projects of items by, each by the
// key an item's address names (itemAddressOf): an issue by its key, and an ask, a comment and a
// message by its own id, whatever issue the reference writes beside it, as the graph reads a whole
// id. An item of no project is not read, and so is not hidden.
var itemProjectsBy = map[string]string{
	"issue": `select key, project_key from issues where key = any($1::text[])`,
	"ask": `select item.id::text, coalesce(issue.project_key, document.project_key) from asks item
		left join issues issue on issue.key = item.issue_key left join artifacts document on document.id = item.artifact_id
		where item.id = any($1::uuid[]) and coalesce(issue.project_key, document.project_key) is not null`,
	"comment": `select item.id::text, coalesce(issue.project_key, document.project_key) from comments item
		left join issues issue on issue.key = item.issue_key left join artifacts document on document.id = item.artifact_id
		where item.id = any($1::uuid[]) and coalesce(issue.project_key, document.project_key) is not null`,
	"message": `select item.id::text, issue.project_key from messages item join issues issue on issue.key = item.issue_key
		where item.id = any($1::uuid[])`,
}

// itemAddressOf is the item ref names and its kind: the issue, the ask, the comment or the message
// itself, or the one a block of it belongs to, by the key itemProjectsBy reads it by. An item id
// written short is no address: its candidates are held to the caller's projects where the prefix is
// resolved (wholeID, wholeReferences). A reference to anything else names none.
func itemAddressOf(ref text.Ref) (kind, key string, named bool) {
	kind = ref.Kind
	if kind == "block" {
		kind = ref.Item
	}
	switch kind {
	case "issue":
		return kind, ref.ID, ref.ID != ""
	case "ask", "comment", "message":
		id, err := uuid.Parse(ref.ID)
		return kind, id.String(), err == nil
	}
	return "", "", false
}

// hiddenItemRefs answers, for each of references, whether it names an item (itemAddressOf) of a
// project its reader does not read now (documentsHiddenSeenBy), the rule withinSeenItem holds a
// route's path to; nil where none of them is hidden.
func (s *server) hiddenItemRefs(ctx context.Context, seen readerProjects, references []text.Ref) ([]bool, error) {
	keys := map[string][]string{}
	for _, ref := range references {
		if kind, key, named := itemAddressOf(ref); named {
			keys[kind] = append(keys[kind], key)
		}
	}
	hiddenAt := map[string]map[string]bool{}
	for kind, named := range keys {
		hidden, err := s.documentsHiddenSeenBy(ctx, seen, itemProjectsBy[kind], named)
		if err != nil {
			return nil, err
		}
		hiddenAt[kind] = hidden
	}
	var hidden []bool
	for index, ref := range references {
		if kind, key, named := itemAddressOf(ref); named && hiddenAt[kind][key] {
			if hidden == nil {
				hidden = make([]bool, len(references))
			}
			hidden[index] = true
		}
	}
	return hidden, nil
}

// hiddenRefs answers, for each of references, whether it names a document (hiddenDocumentRefs) or
// an item (hiddenItemRefs) of a project caller does not read now: what a graph read whose query
// names its targets by their addresses answers as targets that do not exist. Both halves read one
// viewer (callerViewerOnce), which the caller may read again for the short ids of the same set. It
// answers nil where none of them is hidden.
func (s *server) hiddenRefs(ctx context.Context, seen readerProjects, references []text.Ref) ([]bool, error) {
	documents, err := s.hiddenDocumentRefsSeenBy(ctx, seen, references)
	if err != nil {
		return nil, err
	}
	items, err := s.hiddenItemRefs(ctx, seen, references)
	switch {
	case err != nil:
		return nil, err
	case documents == nil:
		return items, nil
	}
	for index := range items {
		documents[index] = documents[index] || items[index]
	}
	return documents, nil
}

// missingReferencedItem is what readReferences answers ref, a reference to an item or to a block of
// one, where no item stands at its address: the 404 of the node it names, and for a block, of its
// item (itemBlockReferenceNode).
func missingReferencedItem(query refs.Query, ref text.Ref) error {
	if ref.Kind == "block" {
		return errorf(apicode.NotFound, "no %s %s", ref.Item, ref.ID)
	}
	return errorf(apicode.NotFound, "no %s at %s", query.Kind, query.ID)
}

// seenProjectClause passes a row of the project projectExpr names when the viewer bound at param
// (access.VisibilityArgument) reads it, and every row of no project: the rule in SQL for a list
// whose path names no owner to hold its caller to, where withinSeenItem holds a route's path. A
// row of no project is held by the list's own rules, as it always was.
func seenProjectClause(projectExpr, param string) string {
	return `(` + projectExpr + ` is null or ` + access.ProjectClause(projectExpr, param) + `)`
}

// callerProjects is the projects the caller of r reads now, as the argument a statement binds for
// seenProjectClause.
func (s *server) callerProjects(r *http.Request) ([]byte, error) {
	viewer, err := s.callerViewer(r)
	if err != nil {
		return nil, err
	}
	return access.VisibilityArgument(viewer), nil
}

// refuseAskedOfWhoCannotSee refuses an ask addressed to a person who does not read the project it
// is opened on: nothing of the question would reach them - the Inbox and the lists hold every ask
// to the reader's projects (seenProjectClause), and the ask's own routes answer them as a missing
// one (withinSeenItem) - while its text would stand in their name. The refusal names the person
// and the project, as the refusal of a login nobody signed in under names the login
// (allowedLogin). An ask on an owner of no project, a file of an agent's conversation, is open to
// anyone, as it always was.
func (s *server) refuseAskedOfWhoCannotSee(ctx context.Context, of owner, person string) error {
	project, err := s.ownerProject(ctx, of)
	if err != nil || project == "" {
		return err
	}
	// The person's own viewer, as a stored author's is read (access.RecordedViewer): they make no
	// request here, and the credential they would read with is not this one.
	viewer, err := access.RecordedViewer(asof.WithoutCut(ctx), s.deps.Store.Pool, model.Actor{Kind: "user", ID: person})
	if err != nil || viewerReads(viewer, project) {
		return err
	}
	return errorf(apicode.AssigneeNotAllowed, "%s does not read the project %s, so this question would not reach them", person, project)
}

// ownerProject is the project the owner of a question belongs to: the issue's, the document's, or
// the project itself, and "" for an owner no project owns, a file of an agent's conversation.
func (s *server) ownerProject(ctx context.Context, of owner) (string, error) {
	switch {
	case of.IssueKey != nil:
		project, _, err := issueProject(asof.WithoutCut(ctx), s.deps.Store.Pool, *of.IssueKey)
		return project, err
	case of.ArtifactID != nil:
		project, _, err := artifactProject(asof.WithoutCut(ctx), s.deps.Store.Pool, *of.ArtifactID)
		return project, err
	case of.ProjectKey != nil:
		return *of.ProjectKey, nil
	}
	return "", nil
}
