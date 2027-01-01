package apicode

var (
	CloseInputInvalid         = Condition{"verified close body names no request_id UUID or expected_revision"}
	CloseCallerNotPermitted   = Condition{"close request by a caller without the issue's close right for the requested disposition"}
	CloseRevisionMoved        = Condition{"verified close of an issue whose revision moved since its caller read it"}
	CloseChildNotDone         = Condition{"verified close of an issue with a child that is not done"}
	ClosePullRequestStillOpen = Condition{"verified close of an issue with an attributed pull request still open"}
	CloseDeliveryAbsent       = Condition{"verified close of an issue with a planned merge not delivered, or with no protected merge and no approved check"}
)

var (
	CloseDefectRecorded = Condition{"verified close of an issue with an open defect"}
	CloseAskNotSettled  = Condition{"verified close of an issue with an ask neither answered nor resolved"}
	CloseRequestChanged = Condition{"verified close whose request_id names another expected_revision or actor"}
)

var (
	IssueMissing = Condition{"issue missing"}
)

var (
	NearCopyCheckMissing = Condition{"near-copy check missing"}
)

// The conditions of an issue's tree.
var (
	TreeQueryInvalid        = Condition{"invalid issue tree query or continuation"}
	TreeBranchMissing       = Condition{"no visible issue tree branch of that identity"}
	TreeNodeTooLargeForPage = Condition{"first issue tree node exceeds the page bounds"}
)

var (
	// MapWalkTooLarge is an issue map walk that reads more descendants than its bound.
	MapWalkTooLarge = Condition{"issue map walk too large"}
	// OwnerIssueClosed is a write a closed issue refuses, into the issue or a row it owns.
	OwnerIssueClosed = Condition{"issue closed"}
	// OwnerBusy is a write that waited as long as a request may for other writes of its issue, document
	// or project, or that found as many waiting as may.
	OwnerBusy = Condition{"issue, document or project busy"}
)

var (
	// DeliveryRankBodyInvalid is a delivery rank read missing an array, naming a non-key or a key
	// twice, or naming a waiting key that is not a key of its line.
	DeliveryRankBodyInvalid = Condition{"delivery rank body invalid"}
)

var (
	// IssuePartNotAlone is a write of a part of an issue, such as its check-in, with a member beside
	// it other than actor.
	IssuePartNotAlone = Condition{"a part of an issue written beside another member"}
	// CheckInFilterInvalid is an issue list's check_in filter that is no session id Envoy routes, or
	// that comes beside changed_after.
	CheckInFilterInvalid = Condition{"a check_in filter that is no session id, or beside changed_after"}
)

var (
	// IssueCreateWithoutScope is issue creation under enforcement by a credential holding
	// neither person nor issue-create, or holding issue-create but not person and naming a project
	// other than the create's, independent of the actor the request body names.
	IssueCreateWithoutScope = Condition{"issue creation without the person or issue-create scope, or with issue-create bound to another project"}
)

var (
	// PriorityZeroWithoutP0Scope is an issue write, a create or a change, that makes the issue's own
	// priority 0 from a credential that does not hold the p0 scope (RefuseP0WithoutScope).
	PriorityZeroWithoutP0Scope = Condition{"issue priority 0 written without the p0 scope"}
)

var (
	// IssueRefAmbiguous is an issue reference that names more than one issue.
	IssueRefAmbiguous = Condition{"issue reference ambiguous"}
)

var (
	AdvancesInvalid          = Condition{"advances invalid"}
	AdvancesRevisionMoved    = Condition{"advances revision moved"}
	AssigneeNotSignedIn      = Condition{"assignee nobody signed in as"}
	BlockedByInvalid         = Condition{"blocked_by invalid"}
	NeedsInvalid             = Condition{"needs invalid"}
	ComponentsInvalid        = Condition{"components invalid"}
	DueDateInvalid           = Condition{"due_date invalid"}
	IssueInputInvalid        = Condition{"issue input invalid"}
	PriorityInvalid          = Condition{"priority invalid"}
	LabelsInvalid            = Condition{"labels invalid"}
	ParentInvalid            = Condition{"parent invalid"}
	ParentChainTooDeep       = Condition{"parent chain too deep"}
	IssueRefInvalid          = Condition{"issue reference invalid"}
	ExternalOfAnotherProject = Condition{"external reference linked to another project"}
	TitleNearCopy            = Condition{"title a near copy of another issue's"}
	// IssueProjectOutOfReach is the project a create names (POST /api/v2/issues) when the
	// request's credential names one project and the named project is another: one that does not
	// exist, or a private one the credential does not name, which is refused as a project that does
	// not exist, 404 NOT_FOUND, as POST /api/v1/issues answers it (readIssueCreate, projectVisibility).
	IssueProjectOutOfReach = Condition{"project of a new issue that the credential does not reach"}
)

var (
	ExternalLinkHeld = Condition{"external link held by another issue"}
	// IssueStatusInvalid is an issue status a patch or a search names that is none of the
	// statuses.
	IssueStatusInvalid         = Condition{"issue status invalid"}
	ExternalURLInvalid         = Condition{"external url invalid"}
	IssueSequenceMoved         = Condition{"issue sequence moved"}
	ParentLockContended        = Condition{"parent lock contended"}
	ParentStatusRuleBroken     = Condition{"parent status would be out of line with child status"}
	StatusChangeOptionsInvalid = Condition{"status change options or fields invalid"}
	// StatusWriterNotPermitted is a write the management rule refuses its writer: in a listed project,
	// a status change of a Legion child, a move of a Legion root to backlog, or a reopen of a closed
	// Legion child; and where the project's proven sessions are on, a move of Legion work to triage,
	// icebox, backlog or done, or a change of its parent, by a writer that is no person or controller,
	// apart from the daemon's status writes, which only the listed-project rule judges, a proven
	// managing architect's backlog of a child of its own in flight (in_progress, testing,
	// needs_review or retro, model.IssueStatusesInFlight), which a listed project and a project with
	// proven sessions on both allow and which a child still waiting in todo is outside, and its
	// move of an issue it manages under another issue of its own tree.
	StatusWriterNotPermitted = Condition{"status or parent write by a writer the management rule does not allow"}
	// LegionLabelRemovalNotPermitted is a removal of the legion label by a writer that is neither a
	// person nor the project's proven controller.
	LegionLabelRemovalNotPermitted = Condition{"legion label removal by a writer that is no person or controller"}
	// StatusWriteInputInvalid is a marked status write's body (POST
	// /api/v2/issues/{key}/status-writes) without status or expected_sequence, or whose write_id
	// is no UUID: the write stores write_id on its own event, so it writes nothing without the
	// three.
	StatusWriteInputInvalid = Condition{"marked status write without status, expected sequence or a uuid write id"}
	// AdmissionCheckUnfenced is an issue patch that sends check_admission without expected_sequence.
	AdmissionCheckUnfenced = Condition{"issue admission check without an expected sequence"}
	// WriteIDCarried is a marked status write whose write_id an event already carries, on that
	// issue or another: the unique key of event_write_ids, which the write's own transaction meets,
	// refuses it, so the transaction writes no event.
	WriteIDCarried = Condition{"marked status write whose uuid an event already carries"}
	// RankInvalid is a rank a write refuses: an issue's rank, or a priority's, naming no neighbour
	// or one it cannot land beside.
	RankInvalid = Condition{"rank invalid"}
	// RankPlacementContended is a board move refused with nothing applied: one between equal
	// neighbours while a process of an earlier release serves, or any move whose placement changed
	// three times under it (apicode.RankContended).
	RankPlacementContended = Condition{"rank placement contended"}
	IssueRouteInvalid      = Condition{"issue route invalid"}
	AdvancesFilterInvalid  = Condition{"advances filter invalid"}
	ClosedWindowInverted   = Condition{"closed window inverted"}
	// ClaimHolderMoved is a claim write whose holder changed twice while it ran.
	ClaimHolderMoved = Condition{"claim holder moved"}
	// IssueHeldByAnother is a claim or a release the caller may not make over the holder.
	IssueHeldByAnother = Condition{"issue held by another"}
	// ForceWithoutPersonScope is a forced claim from a credential that does not hold the person
	// scope.
	ForceWithoutPersonScope = Condition{"forced claim without the person scope"}
)

var (
	// ParentLoop is a parent that would make an issue its own ancestor.
	ParentLoop = Condition{"parent loop"}
	// DependencyLoop is a dependency that would make an issue wait on itself.
	DependencyLoop = Condition{"dependency loop"}
	// OpenForeignChild is an acceptance write that asked for the open-child check while a child of
	// another project is open (RefuseOpenForeignChildren, #4884).
	OpenForeignChild = Condition{"open foreign child"}
)
