package api

import (
	"fmt"
	"net/http"
)

var issuePriorityFields = fmt.Sprintf("priority, the issue's own, null where it sets none; resolved_priority, the priority it works at: its own, else that of the nearest issue above it on its parent chain that has one, in any project and within %d links, else null; and priority_from, the key of the issue resolved_priority comes from, null where it is the issue's own or there is none. resolved_priority and priority_from are always present, null included", parentDepthCap)

// issueReferencedByCountForms says what the read's referenced_by_count is with no form and in each
// form the route's referenced_by_count parameter names (issueReadQuery).
const issueReferencedByCountForms = "referenced_by_count is how many references to the issue stand. " +
	"With no referenced_by_count, it is the count kept in the background, of this build's definition, where one is stored for the issue, and the live count where none is; the stored count can trail a change of a link until it is counted again. " +
	"?referenced_by_count=stored_or_live answers the same. " +
	"?referenced_by_count=stored answers that stored count, or null where none is stored, and sends no count statement. " +
	"?referenced_by_count=none reads no such count and answers it null, for a caller that shows none. " +
	"At a cut the answer leaves referenced_by_count out in every form."

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Read an issue with its open asks, primary document, children, and progress: {tasks, children}, its spec's task-list items (`- [ ]` / `- [x]`, nested lists included) and its direct children as {done, total}, each null when it has none. It carries " + issuePriorityFields + ". blocks is the keys of the issues whose blocked_by names this one, sorted, [] when none; GET /api/v1/issues lists no blocks. comment_count is how many comments GET /api/v1/issues/{key}/comments lists, left out when the issue holds none. " + issueReferencedByCountForms + " artifacts=documents omits files and images and adds artifact_count, the count of all live artifacts. versions=latest returns only the latest and most recently reviewed versions of each artifact, with version_count for the full history. An invalid or repeated read form is 400 INVALID_QUERY.",
	Handler:     (*server).getIssue,
	Successor:   successorIs(http.MethodGet, "/issues/{key}"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the issue from its newest state event at or before the cut, with the asks, the documents and the children that existed then. progress.tasks counts the task items of the primary document's newest version at the cut. An issue made after the cut is 404."},
	Shape:       routeShape{Status: http.StatusOK, Response: issueDetail{}, Params: issueReadQuery{}},
})
