package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
// route's path names (itemPathOf), as withinSeenDocument runs it for documents: a caller that does
// not read the item's project now is served the route's own answer for an item that does not
// exist, by running the handler for a target no row can hold and writing the caller's own value
// back into the answer (readsDocumentProjectOf, serveAsAbsent). The handler checks its input in its
// own order, so a malformed body, a bad query value or a credential it does not take is refused as
// for a missing item, and it cannot read the hidden row. routeLayers wraps it around the route's
// handler alone, so every other layer answers such a request as it answers one for an item no row
// holds. An item of no project, a direct message or an item of an agent's conversation file, is
// the handler's to answer, by the rules it always had. Whether a route names an item is decided
// once, at mount, and every other route is returned unchanged and pays nothing. A route of an
// issue whose {id} is an ask, a comment or a message of that issue (idRoute.Kind) runs for an id
// no row holds as well, so its handler, which may read that item before it reads the issue, reads
// neither.
func (s *server) withinSeenItem(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	of := itemPathOf(route)
	resolve, named := s.resolverOf(of)
	if !named {
		return handler
	}
	absent := func(w http.ResponseWriter, r *http.Request) {
		s.serveAsAbsent(w, r, absentTarget{wildcard: "id", kind: absentUUID}, handler)
	}
	if of == projectPathIssue {
		inner := handler
		if route.IDs != nil && slices.Contains([]string{"ask", "comment", "message"}, route.IDs.Kind) {
			inner = absent
		}
		absent = func(w http.ResponseWriter, r *http.Request) {
			s.serveAsAbsent(w, r, absentTarget{wildcard: "key", kind: absentIssueKey}, inner)
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r, ok := s.readsDocumentProjectOf(w, r, resolve, absent); ok {
			handler(w, r)
		}
	}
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
