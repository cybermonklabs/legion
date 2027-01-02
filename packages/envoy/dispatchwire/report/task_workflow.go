package report

import (
	"cmp"
	"strings"
	"time"
)

// TaskReturnModeHeader identifies the Return behavior supported by the caller.
const TaskReturnModeHeader = "Legion-Task-Return"

// GroupedTaskReturnMode tells Dispatch that the daemon sends explicit grouped Returns.
const GroupedTaskReturnMode = "grouped"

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
	Retry             *TaskRetry             `json:"retry,omitempty"`
}

// TaskRetry compares the failed attempt and the evidence on which its holder decided to return it.
type TaskRetry struct {
	Attempt  string            `json:"attempt" required:"true"`
	Receipt  string            `json:"receipt" required:"true"`
	Inputs   []AttemptInput    `json:"inputs" nullable:"false"`
	Round    *TaskFailureRound `json:"round,omitempty"`
	Findings []string          `json:"findings" nullable:"false"`
	CI       []TaskCIResult    `json:"ci,omitempty"`
}

// TaskCIResult identifies a failed job in the applicable check set of the producer's pull and head.
type TaskCIResult struct {
	Repository   string `json:"repository"`
	Number       int    `json:"number"`
	RepositoryID int64  `json:"repository_id,omitempty"`
	PullID       int64  `json:"pull_id,omitempty"`
	Head         string `json:"head"`
	Check        string `json:"check"`
	Serial       int64  `json:"serial"`
	Cursor       int64  `json:"cursor"`
	Result       string `json:"result,omitempty"`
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

// TaskOpenInput names the close and every launch the caller confirms has ended. With HandBack it
// asks for the hand-back act instead: the team names no ended launch, and the open ends its custody
// of a task whose one launch never started.
type TaskOpenInput struct {
	TeamRun          string        `json:"team_run,omitempty"`
	ReleaseID        string        `json:"release_id" required:"true"`
	Ended            []LaunchEnd   `json:"ended" required:"true" nullable:"false"`
	VerifiedTeamStop bool          `json:"verified_team_stop,omitempty"`
	HandBack         *TaskHandback `json:"hand_back,omitempty" description:"Asks for the hand-back act, which gives a held task back open, in one write, after its team stops before the one launch it reserved starts. Only the executing team's proven daemon sends it, with its team run, an empty ended list and the release ID it uses on a retry."`
}

// TaskHandback is the hand-back act an open asks for: the attempt the team holds and the one launch
// it reserved, with that launch's binding ID. The open's team_run and release_id complete it.
type TaskHandback struct {
	Attempt   string `json:"attempt" required:"true"`
	Launch    int64  `json:"launch" required:"true" minimum:"1"`
	BindingID string `json:"binding_id" required:"true"`
}

// The states of TaskReleaseInput.
const (
	TaskClosed = "closed"
	TaskOpened = "open"
)

// TaskReleaseInput closes a task, or opens a closed one for a fresh take under the same release. A close
// of a held task names its team run and attempt. An open of one names its team run and each launch that
// has ended. Each of them leaves these out for a task that no team took.
type TaskReleaseInput struct {
	State            string      `json:"state" required:"true" enum:"closed,open"`
	TeamRun          string      `json:"team_run,omitempty"`
	Attempt          string      `json:"attempt,omitempty" doc:"The attempt that a close ends."`
	ReleaseID        string      `json:"release_id,omitempty" doc:"The id of the release. A daemon can name it in the close, so that it can repeat the close. An open names the one that stands."`
	Ended            []LaunchEnd `json:"ended,omitempty" doc:"The launches that have ended, which an open proves. Empty where the release has none."`
	VerifiedTeamStop bool        `json:"verified_team_stop,omitempty" doc:"A signed-in person states that the daemon of the team and the processes of the task have stopped."`
}

// TaskHandBackInput gives a held task back open, for a team that stopped before the one launch that it
// reserved has started.
type TaskHandBackInput struct {
	TeamRun   string `json:"team_run,omitempty" doc:"The run of the team that holds the task."`
	Attempt   string `json:"attempt,omitempty" doc:"The attempt that the team holds."`
	Launch    int64  `json:"launch,omitempty" doc:"The number of the one launch that the team reserved."`
	BindingID string `json:"binding_id,omitempty" doc:"The binding of that launch."`
	ReleaseID string `json:"release_id,omitempty" doc:"The id of the release, which a repeat names again."`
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
	Result    string `json:"result,omitempty" enum:"checkout_mismatch,repository_corrected"`
	BindingID string `json:"binding_id,omitempty"`
}

// TaskLaunchQuery identifies the task the authenticated worker asks about.
type TaskLaunchQuery struct {
	Task string `query:"task" required:"true"`
}

// TaskLaunchEligibility confirms that the exact bound launch may receive work.
type TaskLaunchEligibility struct {
	Eligible bool           `json:"eligible"`
	TaskText *SavedTaskText `json:"task_text,omitempty" description:"When the task text was saved and first read. Includes the saved text for the executing daemon with exact launch proof." doc:"When the task text was saved and first read. Includes the saved text for the executing daemon with exact launch proof."`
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
	Lifecycle *TaskLifecycle          `json:"lifecycle,omitempty"`
}

// TaskLifecycle shows the stop boundary and whether that stop still holds the issue.
type TaskLifecycle struct {
	Last             *TaskLifecycleEvent    `json:"last"`
	Holding          *TaskLifecycleEvent    `json:"holding"`
	Resumed          *TaskLifecycleEvent    `json:"resumed"`
	HoldSeq          int64                  `json:"hold_sequence,omitempty"`
	CloseSeq         int64                  `json:"close_sequence,omitempty"`
	UnattributedTodo *TaskLifecycleEventRef `json:"unattributed_todo,omitempty"`
	Readmission      *TaskReadmission       `json:"readmission,omitempty"`
}

// TaskReadmission is the close, its surviving Todo, and the closed-period receipts at the snapshot revision.
type TaskReadmission struct {
	Close                *TaskLifecycleEventRef  `json:"close,omitempty"`
	CloseWasRoot         bool                    `json:"close_was_root,omitempty"`
	PreviousRootCloseSeq int64                   `json:"previous_verified_root_close_seq,omitempty"`
	ParentChangeSeq      int64                   `json:"parent_change_seq,omitempty"`
	RootStartFenceSeq    int64                   `json:"root_start_fence_seq,omitempty"`
	InvalidRootMoveSeq   int64                   `json:"invalid_root_move_seq,omitempty"`
	CloseClear           *TaskLifecycleEventRef  `json:"close_clear,omitempty"`
	Todo                 *TaskLifecycleEventRef  `json:"todo,omitempty"`
	Failures             []TaskLifecycleEventRef `json:"failures,omitempty"`
	Retractions          []TaskLifecycleEventRef `json:"retractions,omitempty"`
	WithdrawnFailures    []TaskLifecycleEventRef `json:"withdrawn_failures,omitempty"`
	ReachedStops         []TaskLifecycleEventRef `json:"reached_stops,omitempty"`
}

// TaskLifecycleEventRef names the stored event without assigning it an effect on the hold.
type TaskLifecycleEventRef struct {
	ID  int64 `json:"event_id"`
	Seq int64 `json:"sequence"`
}

// TaskLifecycleEvent identifies the committed stop or Todo in the issue's own sequence.
type TaskLifecycleEvent struct {
	ID           int64              `json:"event_id"`
	Seq          int64              `json:"sequence"`
	Cause        string             `json:"cause,omitempty"`
	By           string             `json:"by,omitempty"`
	BySeq        int64              `json:"by_seq,omitempty"`
	Actor        TaskLifecycleActor `json:"actor"`
	WriterRole   string             `json:"writer_role,omitempty"`
	Status       string             `json:"status,omitempty" closedset:"issue_status"`
	Parent       string             `json:"parent,omitempty"`
	Labeled      bool               `json:"labeled"`
	StopProof    int64              `json:"todo_after_stop,omitempty"`
	ExplicitStop bool               `json:"explicit_stop,omitempty"`
	ClearsSeq    int64              `json:"clears_sequence,omitempty"`
}

// TaskLifecycleActor identifies the person or session that wrote a stop or Todo.
type TaskLifecycleActor struct {
	Kind string `json:"kind,omitempty"`
	ID   string `json:"id,omitempty"`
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
	TakeRepository         string                 `json:"take_repository,omitempty"`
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
	CancelReason           *string                `json:"cancel_reason" description:"The reason for the most recent cancellation. It stays on the slot when a plan restores the task. Null means no reason is stored. Use cancelled for the current status."`
	Cancellation           *TaskCancellation      `json:"cancellation,omitempty"`
	Ready                  bool                   `json:"ready"`
	LaunchReady            bool                   `json:"launch_ready"`
	Child                  *TaskChild             `json:"child"`
	ChildClosedSeq         *int64                 `json:"child_closed_seq,omitempty" description:"The sequence of the issue.closed event that closed the child to done, while the child is done. It names that one closure: a write that leaves the done child done keeps it, and a reopen and a second close give a new one. It is absent while the child is not done, and where no issue.closed event of the child is recorded."`
	Archive                *TaskArchive           `json:"archive,omitempty"`
	DependencyInputs       []TaskDependencyResult `json:"dependency_inputs,omitempty"`
	DelegatedResult        *TaskDependencyResult  `json:"delegated_result,omitempty"`
}

// TaskChild describes the issue bound to a task, not an arbitrary issue child.
type TaskChild struct {
	Issue  string `json:"issue"`
	Status string `json:"status" closedset:"issue_status"`
	Open   bool   `json:"open"`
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

// InputRevision gives the saved report and inputs of an attempt for checkout selection.
type InputRevision struct {
	Head       string
	Repository string
	Inputs     []AttemptInput
	Delivered  bool
}

// ReportingInputRepository identifies the checkout repository independently of the report's output pull.
func ReportingInputRepository(placement *Placement, definition, issue string, output *ResultPullRequest) string {
	var checkout, pullRepository string
	if placement != nil {
		checkout = placement.Repository
	}
	if output != nil {
		pullRepository = output.Repository
	}
	return cmp.Or(checkout, definition, issue, pullRepository)
}

type inputRevisionBasis struct {
	repository   string
	required     map[string]bool
	lastReported string
}

func attestedRevisionBasis(inputs []AttemptInput, repository string, lookup func(string) (InputRevision, bool)) (inputRevisionBasis, bool) {
	basis := inputRevisionBasis{repository: repository, required: map[string]bool{}}
	for _, input := range inputs {
		if !input.Attests {
			continue
		}
		source, reported := lookup(input.Attempt)
		if reported {
			basis.lastReported = source.Head
		}
		if source.Delivered || source.Head == "" {
			continue
		}
		if basis.repository == "" {
			basis.repository = source.Repository
		} else if !inputRevisionInRepository(source, basis.repository) {
			return inputRevisionBasis{}, false
		}
		basis.required[source.Head] = true
	}
	return basis, true
}

func inputRevisionInRepository(source InputRevision, repository string) bool {
	return source.Repository == "" || strings.EqualFold(repository, source.Repository)
}

func containedInputRevisions(attempt, repository string, lookup func(string) (InputRevision, bool)) map[string]bool {
	seen, contained := map[string]bool{}, map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		source, _ := lookup(id)
		if !inputRevisionInRepository(source, repository) {
			return
		}
		if !source.Delivered && source.Head != "" {
			contained[source.Head] = true
		}
		for _, edge := range source.Inputs {
			visit(edge.Attempt)
		}
	}
	visit(attempt)
	return contained
}

func containsInputRevisions(contained, required map[string]bool) bool {
	for head := range required {
		if !contained[head] {
			return false
		}
	}
	return true
}

// CoveringInputRevision selects a saved revision that contains every undelivered attested revision.
// A needed input can supply that revision. If all reports have landed, use the last attested report.
func CoveringInputRevision(inputs []AttemptInput, repository string, lookup func(string) (InputRevision, bool)) (string, bool) {
	basis, compatible := attestedRevisionBasis(inputs, repository, lookup)
	if !compatible {
		return "", false
	}
	switch len(basis.required) {
	case 0:
		return basis.lastReported, true
	case 1:
		for revision := range basis.required {
			return revision, true
		}
	}
	type candidate struct {
		head     string
		contains map[string]bool
	}
	var candidates []candidate
	for _, input := range inputs {
		source, _ := lookup(input.Attempt)
		if source.Delivered || source.Head == "" {
			continue
		}
		contained := containedInputRevisions(input.Attempt, basis.repository, lookup)
		if containsInputRevisions(contained, basis.required) {
			candidates = append(candidates, candidate{source.Head, contained})
		}
	}

	var revision string
	for _, candidate := range candidates {
		covers := true
		for _, other := range candidates {
			covers = covers && candidate.contains[other.head]
		}
		if covers {
			if revision != "" && revision != candidate.head {
				return "", false
			}
			revision = candidate.head
		}
	}
	return revision, revision != ""
}

// InputRevisionCovers checks a confirmed head against saved inputs and their outstanding attestation work.
func InputRevisionCovers(inputs []AttemptInput, repository, head string, lookup func(string) (InputRevision, bool)) bool {
	basis, compatible := attestedRevisionBasis(inputs, repository, lookup)
	if head == "" || !compatible {
		return false
	}
	for _, input := range inputs {
		source, reported := lookup(input.Attempt)
		if !reported || source.Head != head {
			continue
		}
		if len(basis.required) == 0 {
			if input.Attests || inputRevisionInRepository(source, repository) {
				return true
			}
			continue
		}
		if !inputRevisionInRepository(source, basis.repository) {
			continue
		}
		contained := containedInputRevisions(input.Attempt, basis.repository, lookup)
		contained[head] = true
		if containsInputRevisions(contained, basis.required) {
			return true
		}
	}
	return false
}

// AttemptLaunch names one saved launch and its bound worker and placement.
type AttemptLaunch struct {
	Number            int64             `json:"number"`
	Session           string            `json:"session,omitempty"`
	Retired           bool              `json:"retired"`
	Agent             string            `json:"agent_key,omitempty"`
	Placement         *Placement        `json:"placement,omitempty"`
	EndResult         string            `json:"result,omitempty" enum:"checkout_mismatch,repository_corrected"`
	ReadinessRevision int64             `json:"readiness_revision,omitempty"`
	ExecutionModel    *string           `json:"execution_model" required:"true"`
	EndedAt           *time.Time        `json:"ended_at" required:"true"`
	ScopeEndedAt      *time.Time        `json:"scope_ended_at,omitempty"`
	RoleType          string            `json:"role_type,omitempty"`
	ReportWriteRoute  string            `json:"report_write_route,omitempty" enum:"reports"`
	WorkerKeyBound    bool              `json:"worker_key_bound,omitempty" description:"The launch requires its original worker's key. The thumbprint is not included."`
	ReviewBase        string            `json:"-"`
	BindingID         string            `json:"binding_id,omitempty"`
	ReviewComparison  *ReviewComparison `json:"-"`
	// ConfirmedAt is when Dispatch confirmed the launch, or nil for a launch that it confirmed before
	// it kept the time, or that an import brought.
	ConfirmedAt *time.Time `json:"-"`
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
	HeldWork          *string                `json:"held_work,omitempty" description:"For a merger's attempt: the attempt id of the work that the merger holds from a separate CI fix now, or empty when it holds none. Absent for any other attempt."`
	CustodyPrevious   *string                `json:"custody_previous,omitempty"`
	StartedAt         *time.Time             `json:"started_at,omitempty"`
	FixCheck          string                 `json:"fix_check,omitempty"`
	Inputs            []AttemptInput         `json:"inputs" nullable:"false"`
	Launches          []AttemptLaunch        `json:"launches" nullable:"false"`
	PreparedPlacement *Placement             `json:"prepared_placement,omitempty"`
	BoundPull         *ResultPullRequest     `json:"bound_pull,omitempty" description:"The assigned pull's recorded GitHub IDs and its newest observed repository name. The name is empty when no current observation can be shown for those IDs."`
	LegacyReviewID    int64                  `json:"legacy_review_id,omitempty"`
	Report            *Receipt               `json:"report,omitempty"`
	FailureRound      string                 `json:"failure_round,omitempty"`
	Decision          TaskDecision           `json:"decision,omitempty"`
	CheckSerial       int64                  `json:"check_serial,omitempty"`
	RoundState        *TaskRoundState        `json:"round_state,omitempty"`
	TestedCommit      string                 `json:"tested_commit,omitempty" description:"For a testing task's report: the commit whose checks decide it. That is the commit the report names, or else the head of the task's pull request when the report arrived."`
	ChecksNotPassed   []string               `json:"checks_not_passed,omitempty" description:"For a testing task's report that the checks failed: each applicable check, other than CI, that did not pass at the tested commit."`
	Current           bool                   `json:"current"`
	PassStands        bool                   `json:"pass_stands"`
	Delivered         bool                   `json:"delivered"`
	Independent       []string               `json:"independent_for" nullable:"false"`
	Findings          []string               `json:"findings" nullable:"false"`
	ReviewChecks      []ReviewCheckReadiness `json:"review_checks,omitempty"`
	Step              *StepRecord            `json:"step,omitempty"`

	// BranchPull is Dispatch's own reading, not a reported fact: for a producing task's report that
	// names no pull request, from a launch that names none, the pull request of the issue that the
	// task's own branch holds at the reported commit. The workflow reader sets it; it is not sent.
	BranchPull *ResultPullRequest `json:"-"`
}

// TaskRoundState describes an attempt's individual standing in a retained failure round.
type TaskRoundState struct {
	Selected      string   `json:"selected,omitempty"`
	Excused       bool     `json:"excused,omitempty"`
	LeftHead      bool     `json:"left_head,omitempty"`
	Failed        []string `json:"failed,omitempty"`
	InputsChanged bool     `json:"inputs_changed,omitempty"`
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
	ID         string   `json:"id"`
	Inputs     []string `json:"inputs" nullable:"false"`
	Members    []string `json:"members" nullable:"false"`
	Failed     []string `json:"failed" nullable:"false"`
	Reports    []string `json:"reports" nullable:"false"`
	Released   []string `json:"released" nullable:"false"`
	Superseded bool     `json:"superseded,omitempty"`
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
	Source      string        `json:"source"`
	Fix         string        `json:"fix"`
	Round       string        `json:"round"`
	Repository  string        `json:"repository"`
	Head        string        `json:"head"`
	Check       string        `json:"check"`
	Serial      int64         `json:"serial"`
	LogURL      *string       `json:"log_url"`
	JobName     *string       `json:"job_name"`
	Current     *TaskCIResult `json:"current,omitempty"`
	EventCursor int64         `json:"-"`
	ResultID    string        `json:"-"`
}
