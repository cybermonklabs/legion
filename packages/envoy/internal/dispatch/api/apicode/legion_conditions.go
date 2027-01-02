package apicode

var (
	HandoffMissing          = shared("handoff missing", HandoffNotFound)
	RunReportInputInvalid   = Condition{"run report input invalid"}
	RunReportCallerWrong    = Condition{"caller is not the issue daemon or the launch's worker as required"}
	RunReportAbsent         = shared("run, launch binding, or report receipt missing", RunReportMissing)
	RunReportDoesNotStand   = Condition{"launch is stale or the receipt state does not permit this write"}
	RunReportPullUnproved   = Condition{"Dispatch lacks the required pull request observation or evidence establishing the repository ID"}
	NoTaskIsReady           = Condition{"the session has no open launch that is ready"}
	NewestLaunchTaken       = Condition{"the session's newest launch was taken from it"}
	TaskNeedsFleetUnshared  = Condition{"task needs another issue's work before its deployment confirms compatible serving processes"}
	WorkflowWaitAbsent      = shared("this issue does not hold the wait", WorkflowWaitMissing)
	WorkflowWaitCallerWrong = Condition{"caller is not the issue's current proven architect"}
	WorkflowWaitChanged     = Condition{"request does not match the recorded wait or its answer"}
	WorkflowWaitNotOnPerson = Condition{"declared ask is not with a person and holds no matching person answer"}

	// TaskHandbackCensusDiffers is a hand back of a task that is closed or held by another
	// attempt, or whose launches or binding differ from the one unstarted launch it names.
	TaskHandbackCensusDiffers = Condition{"task closed, held by another attempt, or its launches or binding differ from the hand back"}
)

// The conditions of the plan version an issue's workflow selected, which a close, a check read and
// an approval each read.
var (
	// SelectedPlanVersionMissing is that version with no row: the workflow names it, not the request.
	SelectedPlanVersionMissing = Condition{"the selected plan version has no row"}
	SelectedPlanMalformed      = Condition{"the selected plan version is no valid document"}
)

var (
	// StepMissing is a step record's {id} (PUT /api/v2/issues/{key}/steps/{id}, its /rating and
	// its /experiment) that no record holds, under a write that does not name the run's identity:
	// the first write of a run makes its record, so only a write that cannot make it meets a
	// missing step.
	StepMissing = shared("step missing", StepNotFound)
)

// The conditions of a project's pod view.
var (
	PodViewNotConfigured = Condition{"pod view project configured without pod locations"}
	PodSeriesUnreadable  = Condition{"pods' series unreadable in Cloud Monitoring"}
)

// The conditions of a raise of a project's Legion fence, and of a write of an issue's role-holder
// set that names the revision it replaces.
var (
	// FenceRaisedByAnother is a raise of a project's fence by a caller that is not the project's
	// daemon (FenceWriter).
	FenceRaisedByAnother = Condition{"fence raised by another than the project's daemon"}
	// FenceEpochInvalid is a raise whose epoch is no integer literal from 1 to 9223372036854775807
	// (FenceInput).
	FenceEpochInvalid = Condition{"fence epoch invalid"}
	// FenceGateHeld is a raise whose wait for a lock outlasted its bound: the gate, held by a
	// daemon write's transaction or another raise, or the activation lock, held or waited for by a
	// server process's registration (FenceBusy).
	FenceGateHeld = Condition{"fence gate held past the raise's bound"}
	// FenceUncheckedBuildServes is a raise while a server process of a build that does not check
	// the fence may still serve (FenceNotChecked).
	FenceUncheckedBuildServes = Condition{"a build that does not check the fence may serve"}
	// RoleHoldersRevised is a write of an issue's role-holder set whose expected_revision is not
	// the stored set's revision (RoleHoldersChanged).
	RoleHoldersRevised = Condition{"role holders revised since the expected revision"}
)

var (
	// HandoffInputInvalid is a handoff's phase that is no lowercase slug, or a body that is not one
	// JSON object as a string.
	HandoffInputInvalid = Condition{"handoff input invalid"}
)

var (
	// RoleHoldersInvalid is a role-holder set the write refuses: holders left out,
	// a session that is no session id, a session or a claim named twice, a claim that is no claim
	// token of the issue, works_step with no claim, or a role named twice where the route folds to
	// one session per role.
	RoleHoldersInvalid = Condition{"role holders invalid"}
)

var (
	// HandoffFromCookie is a handoff a cookie caller writes.
	HandoffFromCookie = Condition{"handoff from a cookie caller"}
	// RoleHolderNotTheDaemon is a role-holder set written by any actor but its project's Legion
	// daemon session.
	RoleHolderNotTheDaemon = Condition{"role holders from another than the project's daemon"}
)

var (
	ParentApprovalNotOwningArchitect = Condition{"approval from another than the child's parent architect"}
	ParentApprovalExceedsAuthority   = Condition{"the child design needs a person's approval"}
	// OutageNotYet is an outage write the project's state does not take yet: a join of an item
	// while another item's outage is open, and an end of an item whose join has not opened its
	// issue. Each is answered again by the same write once the other has landed, so its answer
	// releases the request key rather than being kept for a repeat under it.
	OutageNotYet = Condition{"outage write the project's state does not take yet"}
	// OutageIssueWithoutGrant is the opening of a project's outage issue by its proven daemon while
	// issue creation is enforced and the deployment grants that project no outage issue
	// (DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS). It writes nothing and releases the request key, so
	// the same join opens the issue once the grant is on.
	OutageIssueWithoutGrant = Condition{"outage issue opened under issue-create enforcement without the project's outage grant"}
	// ControllerClearNotTheDaemonOrAPerson is a project controller's binding cleared by any
	// credential but its project's Legion daemon's and a person's.
	ControllerClearNotTheDaemonOrAPerson = Condition{"controller clear from another than the project's daemon or a person"}
	// RoleHolderSessionUnproven is a role-holder set written, on a project whose proven-sessions
	// setting is on, by a credential that does not prove the daemon's session.
	RoleHolderSessionUnproven = Condition{"role holders on a credential that does not prove the daemon's session"}
)

var (
	StepInputInvalid       = Condition{"step input invalid"}
	StepOfAnotherIssue     = Condition{"step of another issue"}
	StepWriterNotTheDaemon = Condition{"step or plan written by another than the project's daemon"}
	// DesignGateWriterNotTheDaemon is the documents of a design gate written by any caller but the
	// Legion daemon of the issue's project.
	DesignGateWriterNotTheDaemon = Condition{"design gates written by another than the project's daemon"}
	// GatedStepsWriterNotTheDaemon is a project's gated steps written by any caller but the Legion
	// daemon of that project.
	GatedStepsWriterNotTheDaemon = Condition{"gated steps written by another than the project's daemon"}
	PlanInputInvalid             = Condition{"plan input invalid"}
	PlanOfAnotherIssue           = Condition{"plan of another issue"}
)

var (
	// DesignGateChangesDayInvalid is GET /api/v2/design-gate-changes's day that is missing or no
	// UTC date, YYYY-MM-DD.
	DesignGateChangesDayInvalid = Condition{"design gate changes day invalid"}
	// WorkflowChangesDayInvalid is GET /api/v2/workflow-changes's day that is missing or no UTC
	// date, YYYY-MM-DD.
	WorkflowChangesDayInvalid = Condition{"workflow changes day invalid"}
)
