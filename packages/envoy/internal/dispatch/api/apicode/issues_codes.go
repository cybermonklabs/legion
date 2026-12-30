package apicode

import (
	"net/http"
)

var (
	AdvancesInput = both("ADVANCES_INPUT", http.StatusBadRequest)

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
	CloseInput           = v2Only("CLOSE_INPUT", http.StatusBadRequest)
	CloseCallerForbidden = v2Only("CLOSE_CALLER_FORBIDDEN", http.StatusForbidden)
	CloseRevisionStale   = v2Only("CLOSE_REVISION_STALE", http.StatusConflict)
	CloseChildOpen       = v2Only("CLOSE_CHILD_OPEN", http.StatusConflict)
	ClosePullRequestOpen = v2Only("CLOSE_PULL_REQUEST_OPEN", http.StatusConflict)
	CloseDeliveryMissing = v2Only("CLOSE_DELIVERY_MISSING", http.StatusConflict)
	CloseCheckFailed     = v2Only("CLOSE_CHECK_FAILED", http.StatusConflict)
	CloseCheckPending    = v2Only("CLOSE_CHECK_PENDING", http.StatusConflict)
	CloseDefectOpen      = v2Only("CLOSE_DEFECT_OPEN", http.StatusConflict)
	CloseAskOpen         = v2Only("CLOSE_ASK_OPEN", http.StatusConflict)
	CloseRequestReused   = v2Only("CLOSE_REQUEST_REUSED", http.StatusConflict)
)

var (
	ComponentsInput = both("COMPONENTS_INPUT", http.StatusBadRequest)
)

var (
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
	IssueNotFound = both("ISSUE_NOT_FOUND", http.StatusNotFound)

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
	// ParentContended refuses a write when every attempt finds that the issues it needs to lock have
	// changed. The Legion daemon retries a status write it refuses rather
	// than dropping it (packages/daemon/internal/dispatch/types.go, ParentContended, which
	// PermanentRefusal reads), so the two spellings change together: each Go module holds its own.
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
	// the event that carries its UUID, so the two spellings change together: each Go module holds
	// its own.
	WriteIDTaken = both("WRITE_ID_TAKEN", http.StatusConflict)
)

var (
	// RankContended refuses a board move with nothing applied: one that gives other issues new ranks
	// (between equal neighbours, or where too few ranks fit) while a live process of an earlier
	// release serves (boardrank.ProbeOlderRelease), or that other writes keep from a lock or row it
	// needs until 5 seconds after it first read that it must give other issues new ranks, or any
	// move whose placement changed three times under it; and an issue create that, on each of its three tries, would take the rank of
	// an issue of its project made after the try began (boardrank.ErrMadeLater). The caller can
	// retry.
	RankContended = both("RANK_CONTENDED", http.StatusConflict)

	RankInput = both("RANK_INPUT", http.StatusBadRequest)
)

var (
	TreeNodeTooLarge = v2Only("TREE_NODE_TOO_LARGE", http.StatusRequestEntityTooLarge)
)

var (
	RouteInvalid = both("ROUTE_INVALID", http.StatusBadRequest)
)

var (
	ParentInput = both("PARENT_INPUT", http.StatusBadRequest)
	ParentCycle = renamed("PARENT_INPUT", http.StatusConflict, "ISSUE_CYCLE")

	ParentTooDeep = renamed("PARENT_INPUT", http.StatusConflict, "PARENT_TOO_DEEP")

	DependencyCycle = renamed("DEPENDENCY_CYCLE", http.StatusConflict, "ISSUE_CYCLE")
)

var (
	MapTooLarge = both("MAP_TOO_LARGE", http.StatusUnprocessableEntity)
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
