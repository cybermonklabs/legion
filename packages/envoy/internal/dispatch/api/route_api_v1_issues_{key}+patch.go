package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPatch,
	Pattern: "/api/v1/issues/{key}",
	Auth:    authAny,
	Description: fmt.Sprintf("Update title (over %d characters is 400 CAP_EXCEEDED), status, priority, labels (or labels_add, which adds to the labels the issue holds when the write commits rather than replacing them; not with labels), route, parent, rank, assignee (the email of a person who has signed in, or null; anyone may reassign), repo, due_date (YYYY-MM-DD, 0001-01-01 to 9999-12-31, or null to clear; a day in the past is taken; any other value is 400 DUE_DATE_INPUT; refused 409 ISSUE_CLOSED on a closed issue), advances, or components ({mode: inherit|explicit|none, ids, reason}; allowed on a closed issue). "+
		"blocked_by_add and blocked_by_remove are each a list of issue keys (at most %d) whose blocked-by links the write adds or removes when it commits, keeping every other link the issue holds. Neither goes with blocked_by, and a key in both, or a write that would leave the issue more than %d links, is 400 BLOCKED_BY_INPUT. Only an added key is checked: a key no issue holds or that the request's credential does not see, and the issue itself, are 400 BLOCKED_BY_INPUT, and a key that would make the issue wait on itself is 409 DEPENDENCY_CYCLE; a removed key is not checked. A closed issue refuses both (409 ISSUE_CLOSED). A write of either alone that changes no link appends no event. The answer to a write that carries either holds blocked_by_change {added, removed}: the keys the write added and the keys it removed, each sorted, [] when none, also when the write changed nothing. The answer to any other write has no blocked_by_change. "+
		"A priority of 0 needs the p0 scope or the project's registered controller on its own broker credential when the write makes the issue's own priority 0. Without either, the write is 403 OAUTH_SCOPE_REQUIRED naming p0, under a WWW-Authenticate challenge for p0, before every refusal that reads the issue (409 ISSUE_CHANGED and 409 ISSUE_CLOSED among them), and writes no field of the issue and no event of it. "+
		"An issue with no priority of its own takes the priority of the nearest issue above it that has one (resolved_priority). "+
		"A move under a parent that changes the issue from non-P0 to inherited P0 needs the p0 scope unless the written project's registered controller uses its own broker credential. "+
		"A clear of the issue's own priority (priority null) needs the p0 scope when the issue goes from non-P0 to inherited P0, unless the written project's registered controller uses its own broker credential. "+
		"Non-P0 means a resolved priority of 1 to 3 or none. Each descendant that takes its priority through the issue also becomes P0. The controller's credential must prove the registered session. "+
		"Without either authority, Dispatch refuses such a move or clear at the same step as setting priority 0. It returns 403 OAUTH_SCOPE_REQUIRED with a WWW-Authenticate challenge for p0 and writes no issue field or event. The check reads the whole chain above the issue as the write leaves it, its issues of projects the credential cannot see included. "+
		"A move that leaves each resolved priority as it was needs no scope, as a move of an issue that keeps a priority of its own does, and a move that sets no parent (parent null) needs no p0 either, since a detach only turns a priority that the issue took from above into none. "+
		"For a close that names priority 0, clears the issue's own priority or names a parent, from a credential without p0, the PATCH checks the issue's priorities and controller authority before it settles the issue's documents. If the priority or controller changes after that read, a close can settle the documents and then be refused. "+
		"A person at a browser holds p0, a personal token holds it only where its maker gave it, a Dispatch sign-in's token only where its person ticked it, and a write that keeps priority 0 on an issue that holds it, lowers it or sets 1 to 3 needs no scope; a priority that an issue above the issue has is none of its own. "+
		"advances is the issue's whole list of its own priorities, which replaces the list it holds ([] clears it; an inherited entry is no relation of the issue and no write states or retracts one): more than %d ids, counted before duplicates are removed, an id no priority carries, and one whose priority is gone are each 400 ADVANCES_INPUT. advances_revision is the advances_revision of the issue read the write answers: a write whose advances_revision is not the revision the issue holds is 409 ADVANCES_REVISION naming the one it holds, and a write that names no revision may assert or retract one relation, so one that would change two or more is 409 ADVANCES_REVISION too, naming the revision held. A closed issue refuses advances (409 ISSUE_CLOSED). Closing the issue (status done) withdraws every open ask it holds, each recorded resolved with resolution kind withdrawn naming the closer; reopening it opens those asks again. The exception is a withdrawn approval request whose covered document breaks the form of The Spec. That request stays resolved, with resolution kind resolved and the findings as its reason. The reopen still answers 200. expected_sequence makes the write conditional: 409 ISSUE_CHANGED when the issue's last event is no longer that sequence. With DISPATCH_PARENT_STATUS_RULE on, a status or a parent that would leave a parent out of line with its children (a done parent) is 409 PARENT_STATUS_CONFLICT {code, error, issues: [{key, title, status, relation}]}, relation parent or child, issues naming each issue that holds the rule. issues and error leave out an issue of a private project that the request's credential does not name, so issues can be empty. refuse_open_foreign_children, beside a status of retro or done, asks for the check of an acceptance write, and with any other status or none it is 400 INVALID_ISSUE. While the issue has a child of another project in any status but done and icebox, such a write is 409 FOREIGN_CHILD_OPEN {code, error, issues: [{key, project, status}]}, the children in key order, after the parent status rule. issues and error leave out a child of a private project that the request's credential does not name, so issues can be empty, and the write is refused all the same. With DISPATCH_LEGION_STATUS_SCOPE on, three writes of a Legion issue need a credential that holds the person scope or legion-status. A Legion issue carries the legion label in any case, or is under an issue of its own project that does. The three writes are a status write (the status the issue holds included) where the issue is a Legion issue before the call or after it, the removal of its legion label, and a move after which it is no longer a Legion issue (a move out from under every labelled issue). A credential that holds neither scope is 403 LEGION_STATUS_SCOPE_REQUIRED for each, with an insufficient_scope challenge naming legion-status, and the call writes no field of the issue and no event of it; a refused close (status done) can still settle the issue's documents, which the PATCH does before it judges the write. The one exception is the owning architect's status write: a broker-issued token whose session the Legion daemon's own token published as the architect of an issue above the issue, of the issue's own project, before the call and after it, writes the status done, backlog, icebox or triage, while the removal of the label and the move stay refused to it. On an issue Legion runs, a close, a reopen and a labels or parent write that takes the issue out of Legion are 403 DOCUMENT_WRITER_NOT_ARCHITECT from a session that is no person, no architect of the issue or of an issue above it, and not the session of the project's Legion daemon. A move under a parent, after which Legion runs the issue, is 403 DOCUMENT_WRITER_NOT_ARCHITECT from a session that is no person and no architect of the new parent or of an issue above it. A move under a parent of another project is judged as a root of the issue's own project, which this check does not judge. When Legion runs the issue, or an issue under it, before the move, the move is 403 DOCUMENT_WRITER_NOT_ARCHITECT too, wherever the new parent is, from a session that is no person and no architect of each such issue or of an issue above it where it stands: the issue itself when Legion runs it, and else each issue under it with the label legion that it reaches through parents of its own project. An issue's chain ends at the first parent of another project, as at a root. Neither check of a move passes the session of the project's Legion daemon."+
		" Update external_links with the issue’s external links. Set repo to null to clear its own "+
		"repository. An invalid due_date changes nothing and writes no event. A closed issue refuses due_date "+
		"with 409 ISSUE_CLOSED, even with rank, components or external_links. Reopen it before setting or "+
		"clearing its date. PATCH /api/v2/issues/{key} returns 400 STATUS_CHANGE_INPUT for due_date with a "+
		"status-change option that is true. parent can name an issue in another project. A missing or hidden "+
		"private parent returns 400 PARENT_INPUT. A parent that would create an ancestor cycle or exceed the "+
		"parent-depth limit returns 409 PARENT_INPUT. A parent in another project does not pass down its "+
		"repository, components or legion label. Dispatch trims title and measures it in UTF-16 units. The P0 "+
		"check compares the issue’s resolved priority before and after the write. After the write, the issue "+
		"uses its own priority or, if it has none, the new parent’s resolved priority. Descendants that "+
		"inherit through the issue use the same result. An insufficient P0 credential returns 403 "+
		"OAUTH_SCOPE_REQUIRED with WWW-Authenticate: Bearer error=\"insufficient_scope\", scope=\"p0\". A close "+
		"refused by the spec-writer check can also settle documents first. A priority or parent PATCH takes "+
		"the deployment dependency lock before any owner lock. Creation under a parent and each status-change "+
		"unlink take the same lock. It keeps priority and parent links stable until commit, including the "+
		"inputs to each descendant’s issue.updated event. The Legion daemon’s broker token holds "+
		"legion-status. The shared token, personal tokens without person and other project broker tokens do "+
		"not hold either scope. The parent status rule checks only pairs that change. A changed status checks "+
		"the issue against its parent and direct children. A changed parent checks the issue against its new "+
		"parent. Repeating its current status does not change a pair. This route ignores the cascade and "+
		"dry-run options of POST /api/v1/issues/{key}/status-change. The Legion daemon sends this flag on "+
		"sign_off and close_root. If Legion does not run the moved issue, the source-side check covers "+
		"descendants with the legion label reached through the same project, up to %d levels down. The "+
		"separate parent write that takes the issue out of Legion without choosing a new parent is parent: "+
		"null. A move that names a new parent uses the source-side and destination-side move checks. The "+
		"closer is the resolution actor. The reason is Withdrawn by the close of <KEY>. Dispatch emits one "+
		"ask.resolved per withdrawn ask before issue.closed. The live document reflects the resolved state. "+
		"During a mixed-version rollout, Dispatch writes state=\"resolved\" to the live ask block. The next "+
		"settlement saves the live write and creates a version if the rendered text changes. Settlement can "+
		"save a closed issue’s document. It does not open or change asks, send edit notices or carry "+
		"approvals. Repair events use the settlement actor. Settlement records the author of a new ask block "+
		"on a closed issue without creating an ask. While an older build still needs the stored attributes, "+
		"it saves the block as resolved. Closing an issue leaves answered and resolved asks unchanged. It "+
		"records no new answer or approval. Reopening to a status other than done restores the withdrawn asks "+
		"to the Inbox, subject to the approval form check. Dispatch emits one ask.opened per restored ask "+
		"before issue.updated. On reopen, Dispatch checks the versions the request will name after reopening. "+
		"If those versions fail the form check, the request stays resolved with kind resolved. The reopener "+
		"is the resolution actor. The reason records the findings. Dispatch emits one ask.resolved after the "+
		"ask.opened events. A later version write or settlement moves the open request without a form check. "+
		"The request goes back to the agent. Only a settlement that stores byte-for-byte the same text keeps "+
		"the person’s existing turn. A named version or upload moves it to the agent even if the text "+
		"matches. Dispatch refuses approval of a version that fails the form of The Spec. The repair pass "+
		"applies the same form check to issues reopened by an older build. Reopening schedules settlement for "+
		"documents whose ask blocks need reconciliation. Settlement opens new asks in their recorded authors’ "+
		"names. It retracts restored asks whose blocks were removed while closed and restores retracted asks "+
		"whose blocks returned. It applies wording edits made while the issue was closed. If the latest "+
		"document version includes all stored edits, reopening moves its open approval request to that "+
		"version and carries forward any applicable approval. If stored edits are not yet versioned, the next "+
		"settlement saves them, moves the request and carries the approval instead.",
		contracts.IssueTitleMax, contracts.MaxIssueBlockers, contracts.MaxIssueBlockers, contracts.MaxIssueAdvances, refs.IssueDepthCap,
	),
	Handler:    (*server).patchIssue,
	Successor:  successorIs(http.MethodPatch, "/issues/{key}"),
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: issuePatchAnswer{}, Request: updateIssueInput{}, Advice: writeAdvice{},
		Refusals: []routeAnswer{
			// An acceptance write that asks for the open-child check (refuse_open_foreign_children)
			// over an open child of another project (refuseOpenForeignChildren).
			{Status: http.StatusConflict, Body: foreignChildOpenError{}},
			// With DISPATCH_PARENT_STATUS_RULE on, a status or a parent that breaks the rule.
			{Status: http.StatusConflict, Body: parentStatusConflictBody{}},
		},
	},
})
