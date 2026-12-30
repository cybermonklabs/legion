package report

import "time"

// TaskTake requests custody at the readiness revision returned by the snapshot.
type TaskTake struct {
	TeamRun           string                 `json:"team_run" required:"true"`
	RequestID         string                 `json:"request_id" required:"true"`
	ReadinessRevision int64                  `json:"readiness_revision" required:"true" minimum:"1"`
	TeamIssue         string                 `json:"team_issue,omitempty"`
	ArchitectSession  string                 `json:"architect_session,omitempty"`
	HeldAttempt       string                 `json:"held_attempt,omitempty"`
	Capability        *TaskCapability        `json:"capability,omitempty"`
	DependencyInputs  []TaskDependencyResult `json:"dependency_inputs,omitempty"`
}

// TaskCapability is the repository and role that a take names for execution.
type TaskCapability struct {
	Repository string `json:"repository" required:"true"`
	Role       string `json:"role" required:"true"`
}

// TaskAuthority is the team authority saved with an attempt at take. A replayed
// or later take must name the same authority.
type TaskAuthority struct {
	TeamIssue       string          `json:"team_issue,omitempty"`
	TeamPlanAttempt string          `json:"team_plan_attempt,omitempty"`
	Capability      *TaskCapability `json:"execution_capability,omitempty"`
}

// TaskGrant names the exact attempt the team holds.
type TaskGrant struct {
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	TeamRun string `json:"team_run"`
}

// TaskCloseInput stops one attempt from accepting further work. Without a team
// run and attempt, it closes a selected task that no team holds.
type TaskCloseInput struct {
	TeamRun   string `json:"team_run,omitempty"`
	Attempt   string `json:"attempt,omitempty"`
	ReleaseID string `json:"release_id,omitempty"`
}

// TaskOpenInput names the close and every launch the caller confirms has ended.
type TaskOpenInput struct {
	TeamRun          string      `json:"team_run,omitempty"`
	ReleaseID        string      `json:"release_id" required:"true"`
	Ended            []LaunchEnd `json:"ended" required:"true" nullable:"false"`
	VerifiedTeamStop bool        `json:"verified_team_stop,omitempty"`
}

// TaskHandbackInput gives a held task back, open, after its team stops before the one launch it
// reserved starts. The team names its run, the attempt it holds, that launch with its binding ID,
// and the release ID it uses to retry.
type TaskHandbackInput struct {
	TeamRun   string `json:"team_run" required:"true"`
	Attempt   string `json:"attempt" required:"true"`
	Launch    int64  `json:"launch" required:"true" minimum:"1"`
	BindingID string `json:"binding_id" required:"true"`
	ReleaseID string `json:"release_id" required:"true"`
}

// TaskRelease names the close, and while closed, the launches the caller must stop.
type TaskRelease struct {
	Task              string      `json:"task"`
	ReleaseID         string      `json:"release_id"`
	ClosedAt          *time.Time  `json:"closed_at,omitempty"`
	Launches          []LaunchEnd `json:"launches" nullable:"false"`
	RetiredWithoutEnd []LaunchEnd `json:"retired_without_end,omitempty" nullable:"false"`
	ScopeEndCensus    bool        `json:"scope_end_census,omitempty"`
	StopProofLaunches []LaunchEnd `json:"stop_proof_launches,omitempty" nullable:"false"`
}

// LaunchEnd identifies one confirmed launch within the task's attempt history.
type LaunchEnd struct {
	Attempt   string `json:"attempt" required:"true"`
	Number    int64  `json:"number" required:"true" minimum:"1"`
	Result    string `json:"result,omitempty" enum:"checkout_mismatch"`
	BindingID string `json:"binding_id,omitempty"`
}

// TaskLaunchQuery identifies the task the authenticated worker asks about.
type TaskLaunchQuery struct {
	Task string `query:"task" required:"true"`
}

// TaskLaunchEligibility confirms that the exact bound launch may receive work.
type TaskLaunchEligibility struct {
	Eligible bool           `json:"eligible"`
	TaskText *SavedTaskText `json:"task_text,omitempty" description:"When the launch's task text was saved and first read. It never holds the text."`
}

// IssueWorkflowSnapshot is the answer to GET /api/v2/issues/{key}/workflow.
type IssueWorkflowSnapshot struct {
	*TaskWorkflow
	WorkflowIssueFacts
	Plan *PlanRecord `json:"plan"`
}

// WorkflowIssueFacts holds admission and relationship facts for a snapshot reader.
type WorkflowIssueFacts struct {
	Status    string                  `json:"status" closedset:"issue_status"`
	Labeled   bool                    `json:"labeled"`
	Parent    *WorkflowParentTask     `json:"parent"`
	Children  []WorkflowChildSnapshot `json:"children" nullable:"false"`
	Admission WorkflowAdmissionFacts  `json:"admission"`
}

// WorkflowParentTask identifies the task that owns this issue.
type WorkflowParentTask struct {
	Issue   string `json:"issue"`
	TaskKey string `json:"task_key"`
}

// WorkflowChildSnapshot identifies a child issue and its managing task.
type WorkflowChildSnapshot struct {
	TaskChild
	TaskKey string `json:"task_key"`
	Labeled bool   `json:"labeled"`
}

// WorkflowAdmissionFacts describes the issue's eligibility and visible blockers.
type WorkflowAdmissionFacts struct {
	Eligible  bool     `json:"eligible"`
	Rank      *string  `json:"rank"`
	BlockedBy []string `json:"blocked_by" nullable:"false"`
}

// TaskWorkflow is the custody and evidence portion of one workflow snapshot.
type TaskWorkflow struct {
	Issue                  string                  `json:"issue"`
	Project                string                  `json:"project"`
	Revision               int64                   `json:"revision"`
	Repository             *string                 `json:"repository,omitempty"`
	Open                   bool                    `json:"open"`
	PlanCustody            *TaskSlot               `json:"plan_task"`
	Tasks                  []TaskSlot              `json:"tasks" nullable:"false"`
	Attempts               []TaskAttempt           `json:"attempts" nullable:"false"`
	FailureRounds          []TaskFailureRound      `json:"failure_rounds" nullable:"false"`
	Checks                 []TaskCheckSet          `json:"checks" nullable:"false"`
	PullRequests           []TaskPull              `json:"pull_requests" nullable:"false"`
	Defects                []TaskDefect            `json:"defects" nullable:"false"`
	CIFailures             []TaskCIFailure         `json:"ci_failures" nullable:"false"`
	OpeningGitHubReference *OpeningGitHubReference `json:"opening_github_reference,omitempty"`
}

// OpeningGitHubReference records the native import's original GitHub subject.
type OpeningGitHubReference struct {
	Repository   string `json:"repository"`
	Number       int    `json:"number"`
	Kind         string `json:"kind,omitempty"`
	RepositoryID int64  `json:"repository_id,omitempty" minimum:"1"`
	PullID       int64  `json:"pull_id,omitempty" minimum:"1"`
}

func (r *OpeningGitHubReference) PullRequest() *ResultPullRequest {
	if r == nil || r.Kind != "pull_request" {
		return nil
	}
	return &ResultPullRequest{Repository: r.Repository, Number: r.Number, RepositoryID: r.RepositoryID, PullID: r.PullID}
}

// TaskSlot holds the selected attempt and the conditions for taking or launching it.
type TaskSlot struct {
	ID                     string                 `json:"id"`
	Key                    string                 `json:"key"`
	Role                   string                 `json:"role"`
	Authored               bool                   `json:"authored,omitempty"`
	State                  string                 `json:"state,omitempty" enum:"waiting,running,held,passed,done,stopped,left"`
	LastMovedAt            *time.Time             `json:"last_moved_at,omitempty"`
	Serves                 *string                `json:"serves" nullable:"true"`
	MergeOccurrence        *string                `json:"merge_occurrence" nullable:"true"`
	ReadinessRevision      int64                  `json:"readiness_revision"`
	Attempt                string                 `json:"attempt,omitempty"`
	TeamRun                string                 `json:"team_run,omitempty"`
	ReleaseID              string                 `json:"release_id,omitempty"`
	ReleaseRequired        bool                   `json:"release_required,omitempty"`
	ClosedAt               *time.Time             `json:"closed_at,omitempty"`
	CompletedWithoutCommit bool                   `json:"completed_without_commit,omitempty"`
	DeliveryReady          *bool                  `json:"delivery_ready,omitempty"`
	Cancelled              bool                   `json:"cancelled"`
	CancelReason           *string                `json:"cancel_reason"`
	Cancellation           *TaskCancellation      `json:"cancellation,omitempty"`
	Ready                  bool                   `json:"ready"`
	LaunchReady            bool                   `json:"launch_ready"`
	Child                  *TaskChild             `json:"child" nullable:"true"`
	Archive                *TaskArchive           `json:"archive,omitempty"`
	DependencyInputs       []TaskDependencyResult `json:"dependency_inputs,omitempty"`
	DelegatedResult        *TaskDependencyResult  `json:"delegated_result,omitempty"`
}

// TaskChild describes the issue bound to a task, not an arbitrary issue child. ClosedSeq is the
// sequence of the issue.closed event that closed the child to done, while it is done: it names
// that one closure, so a child that is reopened and closes again names a new one, while a write
// that leaves a done child done names the same. It is absent where the child is not done, or where
// no issue.closed event of the child is recorded.
type TaskChild struct {
	Issue     string `json:"issue"`
	Status    string `json:"status" closedset:"issue_status"`
	Open      bool   `json:"open"`
	ClosedSeq *int64 `json:"closed_seq,omitempty"`
}

// TaskCancellation names the committed plan write that cancelled a slot: the plan and its version.
// The pair names one decision, and a replay of the write names the same pair; where the write
// named a reason, Dispatch keeps its answer under the same pair. Every removal names its write,
// with or without a reason, and a default plan's version is zero. A slot cancelled before
// Dispatch recorded the pair has none unless a single recorded cancellation names it.
type TaskCancellation struct {
	PlanID  string `json:"plan_id" format:"uuid"`
	Version int64  `json:"version"`
}

// TaskArchive identifies the remote tag that retains a cancelled task's revision.
type TaskArchive struct {
	Task       string `json:"task" required:"true"`
	Repository string `json:"repository" required:"true"`
	Tag        string `json:"tag" required:"true"`
	Commit     string `json:"commit" required:"true"`
}

// AttemptInput names an exact input attempt and whether this attempt attests it.
type AttemptInput struct {
	Attempt string `json:"attempt"`
	Attests bool   `json:"attests"`
}

// AttemptLaunch names one saved launch and its bound worker and placement.
type AttemptLaunch struct {
	Number            int64             `json:"number"`
	Session           string            `json:"session,omitempty"`
	Retired           bool              `json:"retired"`
	Agent             string            `json:"agent_key,omitempty"`
	Placement         *Placement        `json:"placement,omitempty"`
	EndResult         string            `json:"result,omitempty" enum:"checkout_mismatch"`
	ReadinessRevision int64             `json:"readiness_revision,omitempty"`
	ExecutionModel    *string           `json:"execution_model" required:"true"`
	EndedAt           *time.Time        `json:"ended_at" required:"true"`
	ScopeEndedAt      *time.Time        `json:"scope_ended_at,omitempty"`
	RoleType          string            `json:"role_type,omitempty"`
	ReportWriteRoute  string            `json:"report_write_route,omitempty" enum:"reports"`
	ReviewBase        string            `json:"-"`
	BindingID         string            `json:"binding_id,omitempty"`
	ReviewComparison  *ReviewComparison `json:"-"`
}

// TaskDecision is Dispatch's judgement, distinct from an agent's submitted verdict.
type TaskDecision string

const (
	TaskPass    TaskDecision = "pass"
	TaskFail    TaskDecision = "fail"
	TaskWaiting TaskDecision = "waiting"
	TaskStale   TaskDecision = "stale"
)

// TaskAttempt carries the saved definition, exact inputs and evidence of one attempt.
type TaskAttempt struct {
	ID                string                 `json:"id"`
	Task              string                 `json:"task"`
	TaskKey           string                 `json:"task_key"`
	TeamRun           string                 `json:"team_run,omitempty"`
	TeamProject       string                 `json:"team_project,omitempty"`
	TeamIssue         string                 `json:"team_issue,omitempty"`
	Authority         TaskAuthority          `json:"-"`
	PlanID            string                 `json:"plan_id,omitempty"`
	PlanVersion       int                    `json:"plan_version,omitempty"`
	Definition        AttemptPlanTask        `json:"definition"`
	RoleType          string                 `json:"role_type,omitempty"`
	Previous          string                 `json:"previous_attempt,omitempty"`
	CustodyPrevious   *string                `json:"custody_previous,omitempty"`
	StartedAt         *time.Time             `json:"started_at,omitempty"`
	FixCheck          string                 `json:"fix_check,omitempty"`
	Inputs            []AttemptInput         `json:"inputs" nullable:"false"`
	Launches          []AttemptLaunch        `json:"launches" nullable:"false"`
	PreparedPlacement *Placement             `json:"prepared_placement,omitempty"`
	LegacyReviewID    int64                  `json:"legacy_review_id,omitempty"`
	Report            *Receipt               `json:"report,omitempty"`
	Decision          TaskDecision           `json:"decision,omitempty"`
	CheckSerial       int64                  `json:"check_serial,omitempty"`
	Current           bool                   `json:"current"`
	PassStands        bool                   `json:"pass_stands"`
	Delivered         bool                   `json:"delivered"`
	Independent       []string               `json:"independent_for" nullable:"false"`
	Findings          []string               `json:"findings" nullable:"false"`
	ReviewChecks      []ReviewCheckReadiness `json:"review_checks,omitempty"`
	Step              *StepRecord            `json:"step,omitempty"`
}

// ReviewCheckReadiness is the readiness of the checks at one pull request head that a review covers.
type ReviewCheckReadiness struct {
	Repository string   `json:"repository"`
	Number     int      `json:"number"`
	Head       string   `json:"head"`
	Reason     string   `json:"reason"`
	Checks     []string `json:"checks,omitempty"`
}

// LatestLaunch returns the last launch, or nil when none was confirmed.
func (a *TaskAttempt) LatestLaunch() *AttemptLaunch {
	if len(a.Launches) == 0 {
		return nil
	}
	return &a.Launches[len(a.Launches)-1]
}

// TaskFailureRound holds the failed input attempts and the checks that owe a report.
type TaskFailureRound struct {
	ID       string   `json:"id"`
	Inputs   []string `json:"inputs" nullable:"false"`
	Members  []string `json:"members" nullable:"false"`
	Failed   []string `json:"failed" nullable:"false"`
	Reports  []string `json:"reports" nullable:"false"`
	Released []string `json:"released" nullable:"false"`
}

// TaskCheck describes one applicable check and its recorded evidence cursor.
type TaskCheck struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Reason string `json:"reason"`
	CI     string `json:"ci_case,omitempty"`
	Cursor int64  `json:"event_cursor"`
}

// TaskCheckSet holds the checks that apply at one repository and revision.
type TaskCheckSet struct {
	Repository string      `json:"repository"`
	Head       string      `json:"head"`
	Serial     int64       `json:"serial"`
	Current    bool        `json:"current"`
	Checks     []TaskCheck `json:"checks" nullable:"false"`
}

// TaskPull holds an attributed pull request's exact base and head, and its merge when known.
type TaskPull struct {
	Repository      string           `json:"repository"`
	Number          int              `json:"number"`
	RepositoryID    int64            `json:"repository_id,omitempty" minimum:"1"`
	PullID          int64            `json:"pull_id,omitempty" minimum:"1"`
	Head            string           `json:"head"`
	Merge           string           `json:"merge,omitempty"`
	State           string           `json:"state"`
	Base            string           `json:"base"`
	BaseCommit      string           `json:"base_commit,omitempty"`
	Protected       bool             `json:"protected"`
	HeadRepository  string           `json:"head_repository,omitempty"`
	OriginalAuthor  string           `json:"original_author,omitempty"`
	OriginalBranch  string           `json:"original_branch,omitempty"`
	GitHubReadiness *GitHubReadiness `json:"github_readiness,omitempty"`
}

// TaskDefect connects delivered work to the receipt that found a defect in it.
type TaskDefect struct {
	Attempt string `json:"attempt"`
	Receipt string `json:"receipt"`
}

// TaskCIFailure identifies the exact check failure and the fix opened for it.
type TaskCIFailure struct {
	Source     string  `json:"source"`
	Fix        string  `json:"fix"`
	Round      string  `json:"round"`
	Repository string  `json:"repository"`
	Head       string  `json:"head"`
	Check      string  `json:"check"`
	Serial     int64   `json:"serial"`
	LogURL     *string `json:"log_url"`
	JobName    *string `json:"job_name"`
}
