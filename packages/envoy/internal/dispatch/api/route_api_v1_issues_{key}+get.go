package api

import (
	"fmt"
	"net/http"
)

// issuePriorityFields says what an issue read's three priority fields are, in the words the issue
// read and the listing both give them (refs.IssuePriorityTerms resolves the second and the third).
var issuePriorityFields = fmt.Sprintf("priority, the issue's own, null where it sets none; resolved_priority, the priority it works at: its own, else that of the nearest issue above it on its parent chain that has one, in any project and within %d links, else null; and priority_from, the key of the issue resolved_priority comes from, null where it is the issue's own or there is none. resolved_priority and priority_from are always present, null included, and "+hiddenPriorityText, parentDepthCap)

// hiddenPriorityText is what each description that states resolved_priority and priority_from says
// of a priority that comes from an issue the caller does not see (keptPriority): one definition,
// since the emitter writes every description into the committed OpenAPI document.
const hiddenPriorityText = "a priority from an issue the caller does not see reads as null in resolved_priority and priority_from"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Read an issue with its open asks, primary document, children, and progress: {tasks, children}, its spec's task-list items (`- [ ]` / `- [x]`, nested lists included) and its direct children as {done, total}, each null when it has none. It carries " + issuePriorityFields + ". blocks is the keys of the issues whose blocked_by names this one, sorted, [] when none; GET /api/v1/issues lists no blocks. comment_count is how many comments GET /api/v1/issues/{key}/comments lists, left out when the issue holds none. referenced_by_count is how many references to the issue stand; ?referenced_by_count=none reads no such count and answers it null, for a caller that shows none. Any other value of referenced_by_count, an empty one or the key given twice is 400 INVALID_QUERY.",
	Handler:     (*server).getIssue,
	Successor:   successorIs(http.MethodGet, "/issues/{key}"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the issue from its newest state event at or before the cut, with the asks, the documents and the children that existed then. progress.tasks counts the task items of the primary document's newest version at the cut. An issue made after the cut is 404."},
	Shape:       routeShape{Status: http.StatusOK, Response: issueDetail{}, Params: issueReadQuery{}},
})
