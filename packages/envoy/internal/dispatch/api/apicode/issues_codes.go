package apicode

import (
	"net/http"
)

var (
	AdvancesInput = both("ADVANCES_INPUT", http.StatusBadRequest, "The advances input names more ids than its cap, a priority that does not exist or is gone, or an issue that does not exist.")

	AdvancesRevision = both("ADVANCES_REVISION", http.StatusConflict, "The advances write carries a revision the issue no longer holds, or carries none and changes more than one relation. Read the issue again and write against its revision.")
)

var (
	AmbiguousIssueRef = both("AMBIGUOUS_ISSUE_REF", http.StatusBadRequest, "The external issue reference is linked to more than one Dispatch issue.")
)

var (
	AssigneeNotAllowed = both("ASSIGNEE_NOT_ALLOWED", http.StatusBadRequest, "The assignee has not signed in to Dispatch, is not an available assignee on the project or cannot read the project that an ask is about, or a project's default assignee is not a full member who has signed in.")
)

var (
	BlockedByInput = both("BLOCKED_BY_INPUT", http.StatusBadRequest, "The blocked_by, needs_add or needs_remove input is invalid: for example an issue is in both lists, blocked_by or needs is sent beside the other two, a list holds more keys than the cap, a key names the issue itself or no issue the caller sees, or the issue would have more blockers than its cap.")
)

var (
	ClaimContended = both("CLAIM_CONTENDED", http.StatusConflict, "The issue's claim moved to another holder while the request ran; the answer carries the current claim.")
)

var (
	CloseInput           = v2Only("CLOSE_INPUT", http.StatusBadRequest, "The close's input is invalid: request_id is not a UUID, expected_revision is missing or negative, or a supplied reason has no visible character (a letter, digit, punctuation mark or symbol) or holds a NUL character.")
	CloseCallerForbidden = v2Only("CLOSE_CALLER_FORBIDDEN", http.StatusForbidden, "The caller may not close the issue: a close without a reason takes a person or the issue's proven project daemon, and a close with a reason takes a person, or the proven architect of the current managing parent or, when the issue has no other proven architect, of the nearest issue above it in its Legion tree that has one. That walk stops at an ancestor whose key is the issue's tree, and before an ancestor whose tree, its own report or else that of its nearest reporting ancestor, differs from the issue's or, while the issue's tree is known, is unknown. The parent's architect may not cancel an issue that reports itself as a tree root, whose key is its own tree, or whose tree differs from the parent's.")
	CloseRevisionStale   = v2Only("CLOSE_REVISION_STALE", http.StatusConflict, "The issue's revision is not the expected_revision the close names. Read the issue again and close it at its current revision under a new request_id.")
	CloseChildOpen       = v2Only("CLOSE_CHILD_OPEN", http.StatusConflict, "The issue has a direct child that is not done, so it stays open; the answer names the children the caller may read and says without a number that there are others.")
	ClosePullRequestOpen = v2Only("CLOSE_PULL_REQUEST_OPEN", http.StatusConflict, "The issue has an attributed pull request that is still open, so the issue stays open.")
	CloseDeliveryMissing = v2Only("CLOSE_DELIVERY_MISSING", http.StatusConflict, "The issue's delivery requirements are not met: for example a required task or planned step has not delivered, a merge's identity, inclusion or protected finalization is missing, mismatched or unconfirmed, or no pull request has delivered and an attributed merged pull request went to another branch, has no merge commit, awaits a joining pull request or has no recorded default branch. Verification checks do not replace that pending delivery. With neither a qualifying merge nor pending merged delivery, document-only work needs at least one Verification check.")
	CloseCheckFailed     = v2Only("CLOSE_CHECK_FAILED", http.StatusConflict, "A Verification check has a standing failure, so the issue stays open.")
	CloseCheckPending    = v2Only("CLOSE_CHECK_PENDING", http.StatusConflict, "A Verification check has no standing pass, so the issue stays open.")
	CloseDefectOpen      = v2Only("CLOSE_DEFECT_OPEN", http.StatusConflict, "A defect still needs tasks, for example a recorded task defect or an unretracted failing check result recorded after the issue's verified close. At least one task must name each defect, and every task naming it must be delivered or cancelled with a recorded reason, so the issue stays open.")
	CloseAskOpen         = v2Only("CLOSE_ASK_OPEN", http.StatusConflict, "The issue has an ask that is still open, neither answered nor resolved, so the issue stays open.")
	CloseRequestReused   = v2Only("CLOSE_REQUEST_REUSED", http.StatusConflict, "The request_id already names a close with a different actor, expected revision or reason. Nothing changed; send a new request_id.")
)

var (
	ComponentsInput = both("COMPONENTS_INPUT", http.StatusBadRequest, "The components input is invalid: for example it is not null or an object with mode inherit, explicit or none; mode explicit names no ids, too many, one that is not a component id, or one the project's architecture model lacks or marks external; or mode none gives no reason.")
)

var (
	DueDateInput = both("DUE_DATE_INPUT", http.StatusBadRequest, "The due_date is neither null nor a calendar day written YYYY-MM-DD, from 0001-01-01 to 9999-12-31. Nothing is written.")
)

var (
	ExternalLinkTaken       = both("EXTERNAL_LINK_TAKEN", http.StatusConflict, "The external link is already linked from another issue.")
	ExternalProjectMismatch = both("EXTERNAL_PROJECT_MISMATCH", http.StatusBadRequest, "The external reference is already linked to another project, so it is not imported into this one.")
)

var (
	ForeignChildOpen = both("FOREIGN_CHILD_OPEN", http.StatusConflict, "The write set refuse_open_foreign_children with status retro or done, and the issue has a child in another project that is neither done nor in icebox; the answer lists those the caller sees.")
)

var (
	InvalidAdvances = both("INVALID_ADVANCES", http.StatusBadRequest, "An advances filter value is empty; each value is a priority id, none or any.")
)

var (
	InvalidClosedBefore = both("INVALID_CLOSED_BEFORE", http.StatusBadRequest, "An issue list's closed_before is not an RFC 3339 time.")
	InvalidClosedSince  = both("INVALID_CLOSED_SINCE", http.StatusBadRequest, "An issue list's closed_since is not an RFC 3339 time.")
	InvalidClosedWindow = both("INVALID_CLOSED_WINDOW", http.StatusBadRequest, "The closed window is empty: its start, closed_since or closed_from, is not before its end, closed_before or closed_to.")
)

var (
	InvalidIssue    = both("INVALID_ISSUE", http.StatusBadRequest, "The issue's input is invalid: for example its assignee is not a person's email or null, unassigned is set beside an assignee, or external is set with no project.")
	InvalidIssueRef = both("INVALID_ISSUE_REF", http.StatusBadRequest, "The external issue reference is not of a form Dispatch reads.")
)

var (
	InvalidPriority = both("INVALID_PRIORITY", http.StatusBadRequest, "The priority is not an integer from 0 to 3 or null, or a priority filter value is not 0 to 3 or the word for unset.")
)

var (
	InvalidRouteStatus = both("INVALID_ROUTE_STATUS", http.StatusBadRequest, "An issue list's route_status is not live, holder_unresponsive, no_holder or unknown.")
)

var (
	InvalidStatus = both("INVALID_STATUS", http.StatusBadRequest, "The status is not one of the Legion lifecycle's statuses.")
)

var (
	InvalidURL = both("INVALID_URL", http.StatusBadRequest, "The external link's URL is not an absolute HTTP or HTTPS URL.")
)

var (
	IssueChanged = both("ISSUE_CHANGED", http.StatusConflict, "The issue's state does not match the write's basis: for example it changed after the caller's read, no longer qualifies for admission, or a workflow wait conflicts with a reused id, another wait for the ask revision, a deadline that is not due, a different answer event or disposition, or a declaration that is no longer current.")
	IssueClaimed = both("ISSUE_CLAIMED", http.StatusConflict, "Another holder holds the issue's claim; the answer carries the claim.")
	IssueClosed  = both("ISSUE_CLOSED", http.StatusConflict, "The issue is closed, so the write does not apply to it.")
)

var (
	IssueNotFound = both("ISSUE_NOT_FOUND", http.StatusNotFound, "No issue has the key the request names, or the caller cannot see it.")

	IssueCreateScopeRequired = both("ISSUE_CREATE_SCOPE_REQUIRED", http.StatusForbidden, "Issue creation is limited on this server, and the credential holds neither the person scope nor issue-create, holds issue-create for another project, or opens an outage issue the project's outage grant does not cover. Nothing is written.")
)

var (
	LabelsInput             = both("LABELS_INPUT", http.StatusBadRequest, "The labels are invalid: labels and labels_add are both set, there are more than the cap, or a label is empty or longer than its limit.")
	LegionLabelNotPermitted = both("LEGION_LABEL_NOT_PERMITTED", http.StatusForbidden, "The issue keeps its legion label: only a person or its project's controller removes it.")
)

var (
	NearCopyCheckNotFound = v2Only("NEAR_COPY_CHECK_NOT_FOUND", http.StatusNotFound, "No near-copy check has the id the request names.")
	NeedsInput            = both("NEEDS_INPUT", http.StatusBadRequest, "The needs list is invalid: for example it is not an array of issue keys, holds more keys than the cap, or names the issue itself or no issue the caller sees.")
)

var (
	// ParentContended refuses a write when every attempt finds that the issues it needs to lock have
	// changed. The Legion daemon retries a status write it refuses rather
	// than dropping it (packages/daemon/internal/dispatch/types.go, ParentContended, which
	// PermanentRefusal reads), so the two spellings change together: each Go module holds its own.
	ParentContended         = both("PARENT_CONTENDED", http.StatusConflict, "The issue's parent, or the issues the write must lock, changed at every attempt to lock them, so nothing was applied. Read the issue and retry.")
	ParentStatusConflict    = both("PARENT_STATUS_CONFLICT", http.StatusConflict, "The write would leave a done parent above an open issue: for example it closes an issue with open issues below it, or creates or moves an open issue under a done parent; the answer lists the issues.")
	StatusChangeInput       = both("STATUS_CHANGE_INPUT", http.StatusBadRequest, "The status change's options are invalid: for example it names no status, sets include_children and unlink_children together, previews a close's basis without dry_run or with a status other than done, or, on /api/v2, sends status-change options beside other fields.")
	StatusWriteInput        = both("STATUS_WRITE_INPUT", http.StatusBadRequest, "The issue write lacks required status-write input: for example a marked status write names no status or expected_sequence, its write_id is not a UUID, or a PATCH sets check_admission without expected_sequence.")
	StatusWriteNotPermitted = both("STATUS_WRITE_NOT_PERMITTED", http.StatusForbidden, "The issue's management rule does not let this writer write its status or parent; the error says why.")
)

var (
	PossibleDuplicate = both("POSSIBLE_DUPLICATE", http.StatusConflict, "The new issue, by its title and spec, is a near copy of an open issue of the same project that is not its ancestor; the answer lists the candidates.")
)

var (
	// WriteIDTaken refuses a marked status write (POST /api/v2/issues/{key}/status-writes) whose
	// write_id an event already carries, on that issue or another: Dispatch stores a given UUID on
	// at most one event (event_write_ids), so the write writes nothing. The Legion daemon names it
	// too (packages/daemon/internal/dispatch/types.go, WriteIDTaken) and reads the issue's log for
	// the event that carries its UUID, so the two spellings change together: each Go module holds
	// its own.
	WriteIDTaken = v2Only("WRITE_ID_TAKEN", http.StatusConflict, "An event, on this issue or another, already carries the marked status write's write_id, and Dispatch stores a UUID on at most one event, so the write wrote nothing.")
)

var (
	// RankContended refuses a board move with nothing applied: one that gives other issues new ranks
	// (between equal neighbours, or where too few ranks fit) while a live process of an earlier
	// release serves (boardrank.ProbeOlderRelease), or that other writes keep from a lock or row it
	// needs until 5 seconds after it first read that it must give other issues new ranks, or any
	// move whose placement changed three times under it; and an issue create that, on each of its
	// three tries, would take the rank of an issue of its project made after the try began
	// (boardrank.ErrMadeLater). The caller can retry.
	RankContended = both("RANK_CONTENDED", http.StatusConflict, "The board move or issue create applied nothing: the move gives other issues new ranks while a process of an earlier release serves, or other writes held a lock or row it needs for 5 seconds, or the issues around it kept changing; or each of the create's three tries met an issue of its project and rank made after the try began. Retry.")

	RankInput = both("RANK_INPUT", http.StatusBadRequest, "The move names a place the order does not have: a neighbour that is the issue itself, that does not exist, or neighbours out of order, or no neighbour at all.")
)

var (
	TreeNodeTooLarge = v2Only("TREE_NODE_TOO_LARGE", http.StatusRequestEntityTooLarge, "A node of the issue tree cannot fit on one page.")
)

var (
	RouteInvalid = both("ROUTE_INVALID", http.StatusBadRequest, "The issue's route is invalid, or it is an agent or a role that what its limited writer says does not reach.")
)

var (
	ParentInput = both("PARENT_INPUT", http.StatusBadRequest, "The parent named cannot be the issue's parent: it is not an issue key or is blank, it is the issue itself, or no such issue exists, as an issue of a private project answers a credential that names another project.")
	ParentCycle = renamed("PARENT_INPUT", http.StatusConflict, "ISSUE_CYCLE", "The parent would make the issue its own ancestor.")

	ParentTooDeep = renamed("PARENT_INPUT", http.StatusConflict, "PARENT_TOO_DEEP", "The parent would put an issue more links below its root than the cap allows.")

	DependencyCycle = renamed("DEPENDENCY_CYCLE", http.StatusConflict, "ISSUE_CYCLE", "The dependency graph would make an issue wait on itself, for example through blocked_by, parent links or plan dependencies, or the chain is deeper than the walk that checks for such a loop.")
)

var (
	MapTooLarge = both("MAP_TOO_LARGE", http.StatusUnprocessableEntity, "The issue map's walk found more issues than its limit; the answer gives the count and the limit.")
)

var (
	// The refusals of a later page of a list read by its page_token, which holds the place of the page
	// before it or, on the two lists of issues, names a continuation: and of an offset beside it or
	// beside a first page's continuation=true.
	//
	// PageTokenInvalid is a page_token that does not decode, that another list or path made, that names
	// no continuation or carries an expiry its continuation does not have, or that names a place outside
	// its list.
	PageTokenInvalid = v2Only("PAGE_TOKEN_INVALID", http.StatusBadRequest, "The page_token is no token of this list: it does not decode, another list or path made it, it names no continuation or carries an expiry its continuation does not have, or it names a place outside its list.")
	// PageTokenFilters is a page_token another query made: the request's filters, their values and
	// order, its sort, or its options moved and include are not those its first page read the list
	// with.
	PageTokenFilters = v2Only("PAGE_TOKEN_FILTERS", http.StatusBadRequest, "The page_token was made with another query: the request's filters, their values and order, its sort, or its options moved and include are not those its first page read the list with.")
	// PageTokenCaller is a page_token another caller made: another key owner's continuation.
	PageTokenCaller = v2Only("PAGE_TOKEN_CALLER", http.StatusBadRequest, "The page_token is another caller's: another key owner made the continuation.")
	// PageTokenOffset is a query that holds the key offset, whatever its value, beside page_token
	// or beside continuation=true: the token's place is the page's offset.
	PageTokenOffset = v2Only("PAGE_TOKEN_OFFSET", http.StatusBadRequest, "The query holds offset beside page_token or beside continuation=true: the token's place is the page's offset.")
	// PageTokenExpired is a page_token whose token or list is past its expiry, 15 minutes after its
	// first page, whether or not the server still holds it, whose list's saved keys are gone, whose
	// first page's reader saw a project the caller does not see now, or whose list holds an issue the
	// caller may no longer read: the list is gone for the caller, as a 410 says, and the reader
	// starts again from the first page.
	PageTokenExpired = v2Only("PAGE_TOKEN_EXPIRED", http.StatusGone, "The page_token's list is gone for the caller: the token or its list is past its expiry, 15 minutes after its first page, the list's saved keys are gone, its first page's reader saw a project the caller does not see now, or it holds an issue the caller may no longer read. Start again from the first page.")
)
