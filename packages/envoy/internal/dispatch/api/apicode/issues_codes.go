package apicode

import (
	"net/http"
)

var (
	// AdvancesInput refuses an `advances` input no relation can be written from, as
	// BlockedByInput refuses a blocker list beside it: more ids than the cap holds, an id no
	// priority row names, a priority whose state is gone, and a relation whose issue does not
	// exist. Each of the four is a 400 naming the key it refuses.
	AdvancesInput = both("ADVANCES_INPUT", http.StatusBadRequest)
	// AdvancesRevision refuses an `advances` write the revision rule does not let through: the
	// one refusal of that field that is not a 400.
	AdvancesRevision = both("ADVANCES_REVISION", http.StatusConflict)
)

var (
	AmbiguousIssueRef = both("AMBIGUOUS_ISSUE_REF", http.StatusBadRequest)
)

var (
	AssigneeNotAllowed = both("ASSIGNEE_NOT_ALLOWED", http.StatusBadRequest)
)

var (
	BlockedByInput = both("BLOCKED_BY_INPUT", http.StatusBadRequest)
)

var (
	ClaimContended = both("CLAIM_CONTENDED", http.StatusConflict)
)

var (
	ComponentsInput = both("COMPONENTS_INPUT", http.StatusBadRequest)
)

var (
	// DueDateInput refuses a due_date that is neither JSON null nor a calendar date in
	// YYYY-MM-DD form, from 0001-01-01 to 9999-12-31, that formats back to the original string
	// without trimming. This applies to POST /api/v1/issues and /api/v2/issues and PATCH on
	// their /{key} paths. The request writes nothing and appends no event.
	DueDateInput = both("DUE_DATE_INPUT", http.StatusBadRequest)
)

var (
	ExternalLinkTaken       = both("EXTERNAL_LINK_TAKEN", http.StatusConflict)
	ExternalProjectMismatch = both("EXTERNAL_PROJECT_MISMATCH", http.StatusBadRequest)
)

var (
	ForeignChildOpen = both("FOREIGN_CHILD_OPEN", http.StatusConflict)
)

var (
	InvalidAdvances = both("INVALID_ADVANCES", http.StatusBadRequest)
)

var (
	InvalidClosedBefore = both("INVALID_CLOSED_BEFORE", http.StatusBadRequest)
	InvalidClosedSince  = both("INVALID_CLOSED_SINCE", http.StatusBadRequest)
	InvalidClosedWindow = both("INVALID_CLOSED_WINDOW", http.StatusBadRequest)
)

var (
	InvalidIssue    = both("INVALID_ISSUE", http.StatusBadRequest)
	InvalidIssueRef = both("INVALID_ISSUE_REF", http.StatusBadRequest)
)

var (
	InvalidPriority = both("INVALID_PRIORITY", http.StatusBadRequest)
)

var (
	InvalidRouteStatus = both("INVALID_ROUTE_STATUS", http.StatusBadRequest)
)

var (
	InvalidStatus = both("INVALID_STATUS", http.StatusBadRequest)
)

var (
	InvalidURL = both("INVALID_URL", http.StatusBadRequest)
)

var (
	IssueChanged = both("ISSUE_CHANGED", http.StatusConflict)
	IssueClaimed = both("ISSUE_CLAIMED", http.StatusConflict)
	IssueClosed  = both("ISSUE_CLOSED", http.StatusConflict)
)

var (
	// IssueNotFound also answers a caller that cannot see an issue, as AskNotFound (NotFound under
	// /api/v1) and ThreadNotFound answer one that cannot see an ask: the status, body and headers
	// of a row that does not exist, with nothing written (withinSeenTarget in api's
	// seen_target.go). Each route whose path names an ask by its id is held to it (every route
	// under /api/v1/asks/{id}, /api/v2/asks/{id} and /api/v1/me/asks/{id}, the marks of an ask and
	// of its thread at /api/v2/me/marks/ask/{id} and /api/v2/me/marks/thread/{id}, and
	// PUT /api/v1/me/threads/{id}/read), as is a comment's create on an issue (POST
	// /api/v1/issues/{key}/comments and its /api/v2 path), a reply in an ask's thread among them.
	// Who can see an ask or an issue is the access package's rule of that row
	// (access.ItemOwnerClause, access.IssueProjectClause): an ask by the project of its issue or
	// its document, and an ask on a file of an agent's conversation, which no project owns, by
	// that conversation's session. The check marks the request just inside the prefix layer and
	// runs the route as before; each read of the marked ask or issue by its id or key answers it
	// as one no row has, so every refusal made before that read is the missing one's, and the
	// Idempotency-Key layer records and replays the missing one's 404. A short ask id is held to
	// the same rule: one only such asks carry answers NotFound as a short id no ask has, and one
	// it shares with an ask the caller sees names that ask alone, never ID_AMBIGUOUS (refs'
	// andReads). A body that names the ask answers alike: an ask or a thread item of PATCH
	// /api/v2/me/marks, a reply: row of POST /api/v1/me/inbox/dismiss (a row the caller does not
	// hold), and a Define of an ask (POST /definitions with ask_id), which calls no model. A
	// project-scoped broker token whose person cannot see the project gets [ProjectScope], the
	// answer that token gets for an ask or an issue that does not exist. The lists are not held
	// to this check yet: the Inbox lists (GET /api/v1/me/replies, GET /api/v2/me/threads) still
	// show a person who once wrote in a private ask's thread that thread, with the ask's subject
	// and the first line of each later reply, and GET /api/v2/me/marks still lists that person's
	// marks on the ask and its thread, until row security covers those lists.
	IssueNotFound = both("ISSUE_NOT_FOUND", http.StatusNotFound)
	// IssueCreateScopeRequired refuses an issue create, in either API version, while
	// DISPATCH_ISSUE_CREATE_SCOPE is on, to a credential that holds neither the person scope nor
	// issue-create, or that holds issue-create without person and names a project other than the
	// create's, whatever actor the body names, and the opening of a project's outage issue that
	// DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS does not grant (refuseIssueCreateWithoutScope); its
	// challenge names issue-create. Nothing is written, so the request key is released
	// (storedAnswer).
	IssueCreateScopeRequired = both("ISSUE_CREATE_SCOPE_REQUIRED", http.StatusForbidden)
)

var (
	LabelsInput             = both("LABELS_INPUT", http.StatusBadRequest)
	LegionLabelNotPermitted = both("LEGION_LABEL_NOT_PERMITTED", http.StatusForbidden)
)

var (
	NearCopyCheckIDInput  = both("NEAR_COPY_CHECK_ID_INPUT", http.StatusBadRequest)
	NearCopyCheckNotFound = both("NEAR_COPY_CHECK_NOT_FOUND", http.StatusNotFound)
	NeedsInput            = both("NEEDS_INPUT", http.StatusBadRequest)
)

var (
	// The refusals of the lists of issues' continuations (GET /api/v2/issues and GET
	// /api/v2/projects/{key}/issues): a later page read by its
	// page_token, and an offset beside it or beside a first page's continuation=true.
	//
	// PageTokenInvalid is a page_token that does not decode, names no continuation, names another
	// route or project path, or names a place outside its list.
	PageTokenInvalid = v2Only("PAGE_TOKEN_INVALID", http.StatusBadRequest)
	// PageTokenFilters is a page_token another filter set made: the request's filters or its
	// options moved and include are not those its first page read the list with.
	PageTokenFilters = v2Only("PAGE_TOKEN_FILTERS", http.StatusBadRequest)
	// PageTokenCaller is a page_token another caller made: another key owner's continuation.
	PageTokenCaller = v2Only("PAGE_TOKEN_CALLER", http.StatusBadRequest)
	// PageTokenOffset is a query that holds the key offset, whatever its value, beside page_token
	// or beside continuation=true: the token's place is the page's offset.
	PageTokenOffset = v2Only("PAGE_TOKEN_OFFSET", http.StatusBadRequest)
	// PageTokenExpired is a page_token whose list is past its expiry, 15 minutes after its first
	// page, whether or not the server still holds it, whose first page's reader saw a project the
	// caller does not see now, or whose list holds an issue the caller may no longer read: the list
	// is gone for the caller, as a 410 says, and the reader starts again from the first page.
	PageTokenExpired = v2Only("PAGE_TOKEN_EXPIRED", http.StatusGone)
)

var (
	// ParentContended is a PATCH whose issue's parent a concurrent reparent moved at every lock
	// attempt. The Legion daemon retries a status write it refuses rather than dropping it
	// (packages/daemon/internal/dispatch/types.go, ParentContended, which PermanentRefusal
	// reads), so the two spellings change together: no mechanism shares a value between the two
	// Go modules.
	ParentContended         = both("PARENT_CONTENDED", http.StatusConflict)
	ParentStatusConflict    = both("PARENT_STATUS_CONFLICT", http.StatusConflict)
	StatusChangeInput       = both("STATUS_CHANGE_INPUT", http.StatusBadRequest)
	StatusWriteInput        = both("STATUS_WRITE_INPUT", http.StatusBadRequest)
	StatusWriteNotPermitted = both("STATUS_WRITE_NOT_PERMITTED", http.StatusForbidden)
)

var (
	PossibleDuplicate = both("POSSIBLE_DUPLICATE", http.StatusConflict)
)

var (
	// WriteIDTaken refuses a marked status write (POST /api/v2/issues/{key}/status-writes) whose
	// write_id an event already carries, on that issue or another: Dispatch stores a given UUID on
	// at most one event (event_write_ids), so the write writes nothing. The Legion daemon names it
	// too (packages/daemon/internal/dispatch/types.go, WriteIDTaken) and reads the issue's log for
	// the event that carries its UUID, so the two spellings change together: no mechanism shares a
	// value between the two Go modules.
	WriteIDTaken = both("WRITE_ID_TAKEN", http.StatusConflict)
)

var (
	// RankContended refuses a board move with nothing applied: one between equal neighbours while
	// a live process of an earlier release serves (boardrank.ProbeOlderRelease), or any move whose
	// placement changed three times under it. The caller can retry.
	RankContended = both("RANK_CONTENDED", http.StatusConflict)
	// RankInput refuses a move to a place the order does not have, which is the code and the
	// wording the issue board's own drag is refused with (the api package's issue_rank.go).
	RankInput = both("RANK_INPUT", http.StatusBadRequest)
)

var (
	TreeNodeTooLarge = v2Only("TREE_NODE_TOO_LARGE", http.StatusRequestEntityTooLarge)
)

var (
	RouteInvalid = both("ROUTE_INVALID", http.StatusBadRequest)
)

var (
	// ParentInput is a parent the request names that cannot be the issue's parent: a value that is
	// no issue key or is blank, the issue itself, or an issue that does not exist, which is also
	// how an issue of a private project answers a credential that names another project.
	ParentInput = both("PARENT_INPUT", http.StatusBadRequest)
	// ParentCycle is a parent that would make the issue its own ancestor (validateIssueParent).
	// /api/v2 answers a loop through parents and a loop through dependencies with one code (R7).
	ParentCycle = renamed("PARENT_INPUT", http.StatusConflict, "ISSUE_CYCLE")
	// ParentTooDeep is a parent that would put an issue more links below its root than the cap
	// (refuseParentTooDeep), which /api/v1 answered under the parent loop's code.
	ParentTooDeep = renamed("PARENT_INPUT", http.StatusConflict, "PARENT_TOO_DEEP")
	// DependencyCycle is a blocked_by or parent link that would make an issue wait on itself, or
	// a dependency graph deeper than the walk that looks for one (assertNoWaitPath).
	DependencyCycle = renamed("DEPENDENCY_CYCLE", http.StatusConflict, "ISSUE_CYCLE")
)

var (
	MapTooLarge = both("MAP_TOO_LARGE", http.StatusUnprocessableEntity)
)
