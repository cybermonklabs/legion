package api

import (
	"fmt"
	"net/http"
)

var issuePriorityFields = fmt.Sprintf("priority, the issue's own, null where it sets none; resolved_priority, the priority it works at: its own, else that of the nearest issue above it on its parent chain that has one, in any project and within %d links, else null; and priority_from, the key of the issue resolved_priority comes from, null where it is the issue's own or there is none. resolved_priority and priority_from are always present, null included", parentDepthCap)

const issueHandoverFields = "status_seq, the sequence (seq) of the issue's event that last changed its status, null where Dispatch does not know it; legion_label_seq, the sequence of its event that last added the legion label; and legion_label_by, the kind of that event's actor: user, session or system. legion_label_seq and legion_label_by are null while the issue does not carry the label. Where the issue carries the label and Dispatch does not know which event added it, legion_label_seq is null and legion_label_by is unknown, and Legion does not take the label as a person's handover until the label is set again. The three are always present, null included"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Read an issue with its open asks, primary document, children, and progress: {tasks, children}, its spec's task-list items (`- [ ]` / `- [x]`, nested lists included) and its direct children as {done, total}, each null when it has none. It carries " + issuePriorityFields + ". It carries " + issueHandoverFields + ". blocks is the keys of the issues whose blocked_by names this one, sorted, [] when none; GET /api/v1/issues lists no blocks. comment_count is how many comments GET /api/v1/issues/{key}/comments lists, left out when the issue holds none. referenced_by_count is how many references to the issue stand; ?referenced_by_count=none reads no such count and answers it null, for a caller that shows none. artifacts=documents omits files and images and adds artifact_count, the count of all live artifacts. versions=latest returns only the latest and most recently reviewed versions of each artifact, with version_count for the full history. An invalid or repeated read form is 400 INVALID_QUERY.",
	Handler:     (*server).getIssue,
	Successor:   successorIs(http.MethodGet, "/issues/{key}"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the issue from its newest state event at or before the cut, with the asks, the documents and the children that existed then. progress.tasks counts the task items of the primary document's newest version at the cut. An issue made after the cut is 404."},
	Shape:       routeShape{Status: http.StatusOK, Response: issueDetail{}, Params: issueReadQuery{}},
})
