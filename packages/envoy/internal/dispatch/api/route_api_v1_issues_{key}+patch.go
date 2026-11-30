package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPatch,
	Pattern:     "/api/v1/issues/{key}",
	Auth:        authAny,
	Description: fmt.Sprintf("Update title (over %d characters is 400 CAP_EXCEEDED), status, priority, labels (or labels_add, which adds to the labels the issue holds when the write commits rather than replacing them; not with labels), route, parent, rank, assignee (the email of a person who has signed in, or null; anyone may reassign), advances, or components ({mode: inherit|explicit|none, ids, reason}; allowed on a closed issue). A priority of 0 needs the p0 scope when the write makes the issue's own priority 0, from none or from another value: from a credential that does not hold p0 it is 403 OAUTH_SCOPE_REQUIRED naming p0, under a WWW-Authenticate challenge for p0, before every refusal that reads the issue (409 ISSUE_CHANGED and 409 ISSUE_CLOSED among them), and writes no field of the issue and no event of it. An issue with no priority of its own takes the priority of the nearest issue above it that has one (resolved_priority), and so does each issue under it that has none, so a move under a parent needs p0 where it makes the issue, or an issue under it that takes its priority from it, go from a resolved priority of 1 to 3, or none, to P0. A clear of the issue's own priority (priority null) needs p0 in the same way, where the issue would then take P0 from an issue above it. From a credential that does not hold p0, such a move or clear is 403 OAUTH_SCOPE_REQUIRED naming p0 at the same step as a priority of 0, and writes nothing; the check reads the whole chain above the issue as the write leaves it, its issues of projects the credential cannot see included. A move that leaves each resolved priority as it was needs no scope, as a move of an issue that keeps a priority of its own does, and a move that sets no parent (parent null) needs no p0 either, since a detach only turns a priority that the issue took from above into none. For a close that names priority 0, clears the issue's own priority or names a parent, from a credential without p0, the PATCH reads the issue's priorities first, and where the write would make work P0 it refuses the close before it settles the issue's documents; a close whose priorities move between that read and the owner's lock can settle the documents and is then refused. A person at a browser holds p0, a personal token holds it only where its maker gave it, a Dispatch sign-in's token only where its person ticked it, and a write that keeps priority 0 on an issue that holds it, lowers it or sets 1 to 3 needs no scope; a priority that an issue above the issue has is none of its own. advances is the issue's whole list of its own priorities, which replaces the list it holds ([] clears it; an inherited entry is no relation of the issue and no write states or retracts one): more than %d ids, counted before duplicates are removed, an id no priority carries, and one whose priority is gone are each 400 ADVANCES_INPUT. advances_revision is the advances_revision of the issue read the write answers: a write whose advances_revision is not the revision the issue holds is 409 ADVANCES_REVISION naming the one it holds, and a write that names no revision may assert or retract one relation, so one that would change two or more is 409 ADVANCES_REVISION too, naming the revision held. A closed issue refuses advances (409 ISSUE_CLOSED). Closing the issue (status done) withdraws every open ask it holds, each recorded resolved with resolution kind withdrawn naming the closer; reopening it opens those asks again. The exception is a withdrawn approval request whose covered document breaks the form of The Spec. That request stays resolved, with resolution kind resolved and the findings as its reason. The reopen still answers 200. expected_sequence makes the write conditional: 409 ISSUE_CHANGED when the issue's last event is no longer that sequence. With DISPATCH_PARENT_STATUS_RULE on, a status or a parent that would leave a parent out of line with its children is 409 PARENT_STATUS_CONFLICT {code, error, issues: [{key, title, status, relation}]}, relation parent or child, issues naming each issue that holds the rule. issues and error leave out an issue of a private project that the request's credential does not name, so issues can be empty. refuse_open_foreign_children, beside a status of retro or done, asks for the check of an acceptance write, and with any other status or none it is 400 INVALID_ISSUE. While the issue has a child of another project in any status but done and icebox, such a write is 409 FOREIGN_CHILD_OPEN {code, error, issues: [{key, project, status}]}, the children in key order, after the parent status rule. issues and error leave out a child of a private project that the request's credential does not name, so issues can be empty, and the write is refused all the same.", contracts.IssueTitleMax, contracts.MaxIssueAdvances),
	Handler:     (*server).patchIssue,
	Successor:   successorIs(http.MethodPatch, "/issues/{key}"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: model.Issue{}, Request: updateIssueInput{}, Advice: writeAdvice{},
		Refusals: []routeAnswer{
			// An acceptance write that asks for the open-child check (refuse_open_foreign_children)
			// over an open child of another project (refuseOpenForeignChildren).
			{Status: http.StatusConflict, Body: foreignChildOpenError{}},
			// With DISPATCH_PARENT_STATUS_RULE on, a status or a parent that breaks the rule.
			{Status: http.StatusConflict, Body: parentStatusConflictBody{}},
		},
	},
})
