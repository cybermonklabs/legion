package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type TaskLaunchExecutionClient interface {
	PutTaskLaunchExecution(context.Context, string, string, uint64, report.LaunchExecution) error
}

// TaskHandbackClient gives a held task back open in one Dispatch write, after its team stops before
// the one launch it reserved starts. The act is the open of the task with the hand_back member.
type TaskHandbackClient interface {
	HandBackTaskRelease(context.Context, string, string, TaskReleaseHandback) (TaskRelease, error)
}

// taskHandbackMismatchCode is Dispatch's refusal of a hand back whose held attempt, launches or
// binding differ from what the team names. Dispatch wrote nothing.
const taskHandbackMismatchCode = "TASK_HANDBACK_MISMATCH"

// taskReleaseConflictCode is Dispatch's refusal of a task release whose state differs. A Dispatch
// that serves the hand back never answers it to the act while the team holds the task.
const taskReleaseConflictCode = "RUN_REPORT_CONFLICT"

// HandbackMismatch reports whether Dispatch refused a hand back because its held state differs.
func HandbackMismatch(err error) bool {
	var refusal *Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusConflict && refusal.Code == taskHandbackMismatchCode
}

// HandbackUnread reports whether Dispatch answered a hand back with RUN_REPORT_CONFLICT. A Dispatch
// that predates the act ignores the hand_back member and reads a plain open, which it refuses so
// for a task the team holds open under another release. Dispatch did not run the hand back.
func HandbackUnread(err error) bool {
	var refusal *Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusConflict && refusal.Code == taskReleaseConflictCode
}

type WorkflowSnapshotReader interface {
	WorkflowSnapshot(context.Context, string) (WorkflowSnapshot, error)
}

type TaskWorkflowClient interface {
	WorkflowSnapshotReader
	TakeTask(context.Context, string, string, TaskTake) (TaskGrant, error)
	ConfirmTaskLaunch(context.Context, string, string, uint64, report.Binding) (report.Confirmation, error)
	TaskLaunchEligible(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (bool, error)
	CloseTaskRelease(context.Context, string, string, TaskReleaseClose) (TaskRelease, error)
	OpenTaskRelease(context.Context, string, string, TaskReleaseOpen) (TaskRelease, error)
}

type TaskIssueClient interface {
	TaskWorkflowClient
	OutsideTaskGrants(context.Context, string) ([]OutsideTaskGrant, error)
}

type TaskPlanClient interface {
	WorkflowSnapshotReader
	PutTaskPlan(context.Context, string, string, TaskPlanWrite) (WorkflowPlan, error)
}

type TaskPlanWrite struct {
	Generation        uint64 `json:"generation"`
	Source            string `json:"source"`
	Group             string `json:"plan_group,omitempty"`
	PreviousVersion   *int   `json:"previous_version,omitempty"`
	PassesOverVersion *int   `json:"passes_over_version,omitempty"`
	PlanAttempt       string `json:"plan_attempt,omitempty"`
	ArchitectSession  string `json:"architect_session,omitempty"`
	*PlanDocument
	Tasks         []WorkflowTask                `json:"tasks"`
	Cancellations []report.PlanTaskCancellation `json:"cancellations,omitempty"`
	Transfers     []report.PlanTaskTransfer     `json:"transfers,omitempty"`
	Archives      []report.TaskArchive          `json:"archives,omitempty"`
}

func (c *HTTPClient) PutTaskPlan(ctx context.Context, issue, id string, plan TaskPlanWrite) (WorkflowPlan, error) {
	var selected WorkflowPlan
	err := c.request(ctx, http.MethodPut, workflowIssuePath(issue)+"/plans/"+url.PathEscape(id), struct {
		TaskPlanWrite
		Actor actor `json:"actor"`
	}{TaskPlanWrite: plan, Actor: c.actor(issue)}, &selected)
	ownerSelected := plan.Source == "default" && selected.Source == "owner" && selected.Generation >= int64(plan.Generation)
	if err == nil && !ownerSelected && (selected.ID != id || selected.Generation != int64(plan.Generation)) {
		err = fmt.Errorf("Dispatch returned another task plan for %s", issue)
	}
	return selected, err
}

type WorkflowSnapshot struct {
	Issue                  string                          `json:"issue"`
	Project                string                          `json:"project"`
	Revision               int64                           `json:"revision"`
	Repository             *string                         `json:"repository,omitempty"`
	OpeningPullRequest     *report.ResultPullRequest       `json:"opening_pull_request"`
	OpeningGitHubReference *WorkflowOpeningGitHubReference `json:"opening_github_reference,omitempty"`
	Open                   bool                            `json:"open"`
	Status                 string                          `json:"status"`
	Labeled                bool                            `json:"labeled"`
	Approval               WorkflowApprovalBasis           `json:"approval"`
	Parent                 *WorkflowTaskReference          `json:"parent"`
	Children               []WorkflowChild                 `json:"children"`
	Asks                   []WorkflowAsk                   `json:"asks"`
	Admission              WorkflowAdmission               `json:"admission"`
	Plan                   *WorkflowPlan                   `json:"plan"`
	PlanTask               *WorkflowTaskSlot               `json:"plan_task"`
	Tasks                  []WorkflowTaskSlot              `json:"tasks"`
	Attempts               []WorkflowAttempt               `json:"attempts"`
	FailureRounds          []WorkflowFailureRound          `json:"failure_rounds"`
	Checks                 []WorkflowCheckSet              `json:"checks"`
	PullRequests           []WorkflowPull                  `json:"pull_requests"`
	Defects                []WorkflowDefect                `json:"defects"`
	CIFailures             []WorkflowCIFailure             `json:"ci_failures"`
	People                 *WorkflowPeople                 `json:"people,omitempty"`
	Lifecycle              *report.TaskLifecycle           `json:"lifecycle,omitempty"`
}

type WorkflowOpeningGitHubReference struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Kind       string `json:"kind,omitempty"`
}

type WorkflowTaskReference struct {
	Issue   string `json:"issue"`
	TaskKey string `json:"task_key"`
}

type WorkflowIssueState struct {
	Issue  string `json:"issue"`
	Status string `json:"status"`
	Open   bool   `json:"open"`
}

type WorkflowChild struct {
	WorkflowIssueState
	TaskKey string `json:"task_key"`
	Labeled bool   `json:"labeled"`
}

type WorkflowApprovalBasis struct {
	Required bool                    `json:"required"`
	Approved bool                    `json:"approved"`
	Cited    []WorkflowApprovalInput `json:"cited"`
	Revision int64                   `json:"revision"`
}

type WorkflowApprovalInput struct {
	ArtifactID string `json:"artifact_id"`
	Name       string `json:"name"`
	Version    int    `json:"version"`
	Approved   bool   `json:"approved"`
}

// PositionalPlan reports whether the selected workflow uses the earlier step-based wire.
func (s WorkflowSnapshot) PositionalPlan() bool {
	return s.Plan != nil && len(s.Plan.Tasks) != 0 &&
		!slices.ContainsFunc(s.Plan.Tasks, func(task WorkflowTask) bool { return task.Role != "" })
}

// NativePlan returns the selected plan when Dispatch owns task custody.
func (s WorkflowSnapshot) NativePlan() *WorkflowPlan {
	if s.PositionalPlan() {
		return nil
	}
	return s.Plan
}

type WorkflowAdmission struct {
	Eligible  bool     `json:"eligible"`
	Rank      *string  `json:"rank"`
	BlockedBy []string `json:"blocked_by"`
}

type WorkflowPlan struct {
	ID                  string               `json:"id"`
	Generation          int64                `json:"generation"`
	Source              string               `json:"source"`
	Group               string               `json:"plan_group"`
	ArtifactID          *string              `json:"artifact_id"`
	Version             *int                 `json:"version"`
	TextEditBaseVersion *int                 `json:"text_edit_base_version,omitempty"`
	Tasks               []WorkflowTask       `json:"tasks"`
	Attempts            []PlanAttemptSummary `json:"attempts,omitempty"`
}

type PlanAttemptSummary struct {
	Task    string `json:"task"`
	TaskKey string `json:"task_key"`
	Attempt string `json:"attempt"`
	State   string `json:"state"`
}

type WorkflowTask struct {
	ID               string                    `json:"id"`
	BlockID          string                    `json:"block_id,omitempty"`
	Role             string                    `json:"role"`
	Type             string                    `json:"type,omitempty"`
	Agent            string                    `json:"agent,omitempty"`
	Model            string                    `json:"model,omitempty"`
	Needs            []string                  `json:"needs"`
	QualifiedNeeds   []WorkflowQualifiedNeed   `json:"qualified_needs,omitempty"`
	DependencyInputs []WorkflowDependencyInput `json:"dependency_inputs,omitempty"`
	ChildIssue       string                    `json:"child_issue,omitempty"`
	Attests          []string                  `json:"attests,omitempty"`
	Workspace        *string                   `json:"workspace,omitempty"`
	Merges           *bool                     `json:"merges,omitempty"`
	Repository       string                    `json:"repository,omitempty"`
	PullRequest      int                       `json:"pull_request,omitempty"`

	Text        string               `json:"text,omitempty"`
	Guidance    WorkflowTaskGuidance `json:"guidance,omitzero"`
	RolePrompt  *string              `json:"role_prompt,omitempty"`
	FixesDefect string               `json:"fixes_defect,omitempty"`
}

type WorkflowQualifiedNeed struct {
	Reference string `json:"reference"`
	Issue     string `json:"issue"`
	TaskKey   string `json:"task_key,omitempty"`
}

type WorkflowDependencyInput struct {
	Issue      string `json:"issue"`
	TaskKey    string `json:"task_key,omitempty"`
	Attempt    string `json:"attempt,omitempty"`
	Repository string `json:"repository,omitempty"`
	Revision   string `json:"revision,omitempty"`
	Evidence   string `json:"evidence,omitempty"`
}

type WorkflowTaskGuidance struct {
	Skills string `json:"skills"`
	Docs   string `json:"docs"`
}

// WorkflowTaskCancellation names the committed plan write that cancelled a slot: the plan and the
// version of it whose registration cancelled the task. Dispatch clears it when a later version
// restores the slot, so it is absent on a slot that is not cancelled. Version zero is a default
// plan's own version, so a nil Version, never a zero one, is a version Dispatch did not name.
type WorkflowTaskCancellation struct {
	PlanID  string `json:"plan_id"`
	Version *int64 `json:"version"`
}

// WorkflowTaskSlot is a task of the workflow. ChildClosedSeq is the sequence of the issue.closed
// event that closed its done Child, which names that one closure; an older Dispatch leaves it nil.
type WorkflowTaskSlot struct {
	ID                     string                    `json:"id"`
	Key                    string                    `json:"key"`
	Role                   string                    `json:"role"`
	TakeRepository         string                    `json:"take_repository,omitempty"`
	Authored               bool                      `json:"authored,omitempty"`
	State                  string                    `json:"state,omitempty"`
	LastMovedAt            *time.Time                `json:"last_moved_at,omitempty"`
	Serves                 *string                   `json:"serves"`
	MergeOccurrence        *string                   `json:"merge_occurrence"`
	ReadinessRevision      int64                     `json:"readiness_revision"`
	Attempt                string                    `json:"attempt,omitempty"`
	TeamRun                string                    `json:"team_run,omitempty"`
	ReleaseID              string                    `json:"release_id,omitempty"`
	ReleaseRequired        bool                      `json:"release_required,omitempty"`
	ClosedAt               *time.Time                `json:"closed_at,omitempty"`
	CompletedWithoutCommit bool                      `json:"completed_without_commit,omitempty"`
	DeliveryReady          *bool                     `json:"delivery_ready,omitempty"`
	Cancelled              bool                      `json:"cancelled"`
	CancelReason           *string                   `json:"cancel_reason"`
	Cancellation           *WorkflowTaskCancellation `json:"cancellation,omitempty"`
	Ready                  bool                      `json:"ready"`
	LaunchReady            bool                      `json:"launch_ready"`
	Child                  *WorkflowIssueState       `json:"child"`
	ChildClosedSeq         *int64                    `json:"child_closed_seq,omitempty"`
	DependencyInputs       []WorkflowDependencyInput `json:"dependency_inputs,omitempty"`
}

type WorkflowAttempt struct {
	ID                string                 `json:"id"`
	Task              string                 `json:"task"`
	TaskKey           string                 `json:"task_key"`
	TeamRun           string                 `json:"team_run"`
	TeamProject       string                 `json:"team_project"`
	TeamIssue         string                 `json:"team_issue,omitempty"`
	PlanID            string                 `json:"plan_id"`
	PlanVersion       int                    `json:"plan_version"`
	Definition        WorkflowTask           `json:"definition"`
	RoleType          string                 `json:"role_type,omitempty"`
	Previous          string                 `json:"previous_attempt,omitempty"`
	HeldWork          *string                `json:"held_work,omitempty"`
	CustodyPrevious   *string                `json:"custody_previous,omitempty"`
	FixCheck          string                 `json:"fix_check,omitempty"`
	Inputs            []WorkflowInput        `json:"inputs"`
	Launches          []WorkflowLaunch       `json:"launches"`
	StartedAt         *time.Time             `json:"started_at,omitempty"`
	PreparedPlacement *report.Placement      `json:"prepared_placement,omitempty"`
	LegacyReviewID    int64                  `json:"legacy_review_id,omitempty"`
	Report            *report.Receipt        `json:"report,omitempty"`
	Decision          string                 `json:"decision,omitempty"`
	CheckSerial       int64                  `json:"check_serial,omitempty"`
	TestedCommit      string                 `json:"tested_commit,omitempty"`
	ChecksNotPassed   []string               `json:"checks_not_passed,omitempty"`
	FailureRound      string                 `json:"failure_round,omitempty"`
	RoundState        *report.TaskRoundState `json:"round_state,omitempty"`
	Current           bool                   `json:"current"`
	PassStands        bool                   `json:"pass_stands"`
	Delivered         bool                   `json:"delivered"`
	Independent       []string               `json:"independent_for"`
	Findings          []string               `json:"findings"`

	BoundPull *report.ResultPullRequest `json:"bound_pull,omitempty"`
}

type WorkflowInput = report.AttemptInput

type WorkflowLaunch struct {
	Number           uint64            `json:"number"`
	Session          string            `json:"session,omitempty"`
	Retired          bool              `json:"retired"`
	Agent            string            `json:"agent_key,omitempty"`
	Placement        *report.Placement `json:"placement,omitempty"`
	EndedAt          *time.Time        `json:"ended_at,omitempty"`
	ScopeEndedAt     *time.Time        `json:"scope_ended_at,omitempty"`
	BindingID        string            `json:"binding_id,omitempty"`
	RoleType         string            `json:"role_type,omitempty"`
	EndResult        string            `json:"result,omitempty"`
	ReportWriteRoute string            `json:"report_write_route,omitempty"`
	WorkerKeyBound   bool              `json:"worker_key_bound,omitempty"`
}

type WorkflowFailureRound = report.TaskFailureRound

type WorkflowCheckSet struct {
	Repository string          `json:"repository"`
	Head       string          `json:"head"`
	Serial     int64           `json:"serial"`
	Current    bool            `json:"current"`
	Checks     []WorkflowCheck `json:"checks"`
}

type WorkflowCheck struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Reason string `json:"reason"`
	CI     string `json:"ci_case,omitempty"`
	Cursor int64  `json:"event_cursor"`
}

type WorkflowPull struct {
	Repository      string                  `json:"repository"`
	Number          int                     `json:"number"`
	RepositoryID    int64                   `json:"repository_id,omitempty"`
	PullID          int64                   `json:"pull_id,omitempty"`
	Head            string                  `json:"head"`
	Merge           string                  `json:"merge,omitempty"`
	State           string                  `json:"state"`
	Base            string                  `json:"base"`
	BaseCommit      string                  `json:"base_commit,omitempty"`
	Protected       bool                    `json:"protected"`
	GitHubReadiness *report.GitHubReadiness `json:"github_readiness,omitempty"`
}

type PreparedPullCheck struct {
	Repository string            `json:"repository"`
	Branch     string            `json:"branch"`
	Number     int               `json:"number,omitempty"`
	Head       string            `json:"head,omitempty"`
	Task       string            `json:"task"`
	Generation uint64            `json:"generation"`
	Attempt    int               `json:"attempt"`
	Inputs     map[string]string `json:"inputs"`
}

type PreparedPull struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
	Base       string `json:"base_ref"`
}

type PreparedPullAnswer struct {
	Reason                     string        `json:"reason,omitempty"`
	Pull                       *PreparedPull `json:"pull,omitempty"`
	PreparedPlacementSupported bool          `json:"prepared_placement_supported,omitempty"`
}

func (c *HTTPClient) CheckPreparedPull(ctx context.Context, issue string, check PreparedPullCheck) (PreparedPullAnswer, error) {
	var answer PreparedPullAnswer
	err := c.request(ctx, http.MethodPost, workflowIssuePath(issue)+"/workflow/prepared-pull-check", check, &answer)
	return answer, err
}

type WorkflowDefect struct {
	Attempt string `json:"attempt"`
	Receipt string `json:"receipt"`
}

type WorkflowCIFailure = report.TaskCIFailure

type WorkflowPeople struct {
	Status  WorkflowStatus   `json:"status"`
	Asks    []WorkflowAsk    `json:"asks"`
	Waits   []WorkflowWait   `json:"waits"`
	Notices []WorkflowNotice `json:"notices"`
}

type WorkflowStatus struct {
	Value         string                `json:"value"`
	IssueRevision int64                 `json:"issue_revision"`
	Changed       *WorkflowPeopleSource `json:"changed"`
	WriteID       *string               `json:"write_id,omitempty"`
	WriterRole    *string               `json:"writer_role,omitempty"`
}

type WorkflowPeopleSource struct {
	EventID  int64     `json:"event_id"`
	Sequence int64     `json:"sequence"`
	At       time.Time `json:"at"`
	Actor    Actor     `json:"actor"`
}

type WorkflowAsk struct {
	ID         string                 `json:"id"`
	Link       string                 `json:"link"`
	Kind       string                 `json:"kind"`
	State      string                 `json:"state"`
	Revision   int64                  `json:"revision"`
	Author     Actor                  `json:"author"`
	WaitingOn  string                 `json:"waiting_on,omitempty"`
	Opened     *WorkflowPeopleSource  `json:"opened"`
	Answered   *WorkflowPeopleSource  `json:"answered"`
	Answer     *WorkflowAskAnswer     `json:"answer"`
	Resolution *WorkflowAskResolution `json:"resolution"`
	Wait       *WorkflowWait          `json:"wait"`
}

type WorkflowAskAnswer struct {
	ID       string    `json:"id,omitempty"`
	User     string    `json:"user"`
	Selected []string  `json:"selected"`
	Text     *string   `json:"text"`
	At       time.Time `json:"at"`
}

type WorkflowAskResolution struct {
	Kind   string    `json:"kind"`
	Reason string    `json:"reason"`
	Actor  Actor     `json:"actor"`
	At     time.Time `json:"at"`
}

type WorkflowWait struct {
	ID                  string                 `json:"id"`
	AskID               string                 `json:"ask_id"`
	AskRevision         int64                  `json:"ask_revision"`
	TaskKey             *string                `json:"task_key"`
	Attempt             *string                `json:"attempt"`
	Deadline            *time.Time             `json:"deadline,omitempty"`
	Link                string                 `json:"link"`
	Current             bool                   `json:"current"`
	Declared            *WorkflowPeopleSource  `json:"declared"`
	Answered            *WorkflowPeopleSource  `json:"answered"`
	Answer              *WorkflowAskAnswer     `json:"answer"`
	Resolution          *WorkflowAskResolution `json:"resolution"`
	Acknowledged        *WorkflowPeopleSource  `json:"acknowledged"`
	AcknowledgedEventID *int64                 `json:"acknowledged_event_id,omitempty"`
	Disposition         string                 `json:"disposition,omitempty"`
	TaskWait            *report.TaskWait       `json:"task_wait,omitempty"`
}

type WorkflowNotice struct {
	ID              string    `json:"id"`
	Kind            string    `json:"kind"`
	Recipient       string    `json:"recipient"`
	Session         string    `json:"session,omitempty"`
	SourceID        string    `json:"source_id"`
	SourceEvent     *int64    `json:"source_event_id,omitempty"`
	OwedAt          time.Time `json:"owed_at"`
	State           string    `json:"state"`
	OriginalSession string    `json:"original_session,omitempty"`
	Attempt         int       `json:"attempt,omitempty"`
	Sequence        *int64    `json:"sequence,omitempty"`
	ThreadVersion   *int64    `json:"thread_version,omitempty"`
}

type TaskTake struct {
	TeamRun           string                    `json:"team_run"`
	RequestID         string                    `json:"request_id"`
	ReadinessRevision int64                     `json:"readiness_revision"`
	TeamIssue         string                    `json:"team_issue,omitempty"`
	ArchitectSession  string                    `json:"architect_session,omitempty"`
	HeldAttempt       string                    `json:"held_attempt,omitempty"`
	Capability        *TaskCapability           `json:"capability,omitempty"`
	DependencyInputs  []WorkflowDependencyInput `json:"dependency_inputs,omitempty"`
	Retry             *report.TaskRetry         `json:"retry,omitempty"`
}

type TaskCapability struct {
	Repository string `json:"repository"`
	Role       string `json:"role"`
}

type TaskGrant struct {
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	TeamRun string `json:"team_run"`
}

type TaskReleaseClose struct {
	TeamRun   string `json:"team_run,omitempty"`
	Attempt   string `json:"attempt,omitempty"`
	ReleaseID string `json:"release_id,omitempty"`
}

type TaskReleaseOpen struct {
	TeamRun   string               `json:"team_run,omitempty"`
	ReleaseID string               `json:"release_id"`
	Ended     []TaskLaunchEnd      `json:"ended"`
	HandBack  *report.TaskHandback `json:"hand_back,omitempty"`
}

// TaskReleaseHandback names the five fields of a hand back: HandBackTaskRelease sends them as an
// open with an empty ended list and the hand_back member.
type TaskReleaseHandback struct {
	TeamRun   string
	Attempt   string
	Launch    uint64
	BindingID string
	ReleaseID string
}

type TaskRelease struct {
	Task              string          `json:"task"`
	ReleaseID         string          `json:"release_id"`
	ClosedAt          *time.Time      `json:"closed_at"`
	Launches          []TaskLaunchEnd `json:"launches"`
	RetiredWithoutEnd []TaskLaunchEnd `json:"retired_without_end,omitempty"`
	ScopeEndCensus    bool            `json:"scope_end_census,omitempty"`
}

type TaskLaunchEnd struct {
	Attempt   string `json:"attempt"`
	Number    uint64 `json:"number"`
	BindingID string `json:"binding_id,omitempty"`
}

type OutsideTaskGrant struct {
	Issue     string `json:"issue"`
	Revision  int64  `json:"revision"`
	Task      string `json:"task"`
	Attempt   string `json:"attempt"`
	TeamRun   string `json:"team_run"`
	TeamIssue string `json:"team_issue"`
}

func (c *HTTPClient) OutsideTaskGrants(ctx context.Context, project string) ([]OutsideTaskGrant, error) {
	var response struct {
		Grants []OutsideTaskGrant `json:"grants"`
	}
	path := "/api/v2/projects/" + url.PathEscape(project) + "/outside-task-grants"
	if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
		return nil, err
	}
	if response.Grants == nil {
		return nil, fmt.Errorf("Dispatch returned no grant roster for %s", project)
	}
	for _, grant := range response.Grants {
		if !claim.IsIssueKey(grant.Issue) || !claim.IsIssueKey(grant.TeamIssue) ||
			grant.Issue == grant.TeamIssue || !claim.KeyOfProject(project, grant.TeamIssue) ||
			grant.Revision <= 0 || grant.Task == "" || grant.Attempt == "" || grant.TeamRun == "" {
			return nil, fmt.Errorf("Dispatch returned an invalid outside grant for %s in project %s", grant.Issue, project)
		}
	}
	return response.Grants, nil
}

func (c *HTTPClient) taskWorkflowRequest(ctx context.Context, method, path string, body, into any) error {
	headers := http.Header{report.TaskReturnModeHeader: {report.GroupedTaskReturnMode}}
	_, err := c.exchangeWithHeaders(ctx, c.httpClient, method, path, "", body, into, headers)
	return err
}

func (c *HTTPClient) WorkflowSnapshot(ctx context.Context, issue string) (WorkflowSnapshot, error) {
	var snapshot WorkflowSnapshot
	if err := c.taskWorkflowRequest(ctx, http.MethodGet, workflowIssuePath(issue)+"/workflow", nil, &snapshot); err != nil {
		return WorkflowSnapshot{}, err
	}
	if issue == "" || snapshot.Issue != issue || snapshot.Project == "" || snapshot.Revision < 0 {
		return WorkflowSnapshot{}, fmt.Errorf("Dispatch returned an invalid workflow snapshot for %s", issue)
	}
	return snapshot, nil
}

// IssuePullRequest is one pull request Dispatch credits to an issue, under one spelling of its
// name, with that spelling's state: open, closed or merged.
type IssuePullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state"`
}

// IssuePullRequests reads every pull request Dispatch credits to the issue, closed ones included.
// It names a pull request attributed to the issue that no task names yet, which the workflow
// snapshot leaves out. Each page names the revision of the whole list it was cut from, and the
// read starts again when a page names another revision than the first page did.
func (c *HTTPClient) IssuePullRequests(ctx context.Context, issue string) ([]IssuePullRequest, error) {
	path := workflowIssuePath(issue) + "/pull-requests"
	for range listWalks {
		pulls, whole, err := c.issuePullRequestPages(ctx, path)
		if err != nil || whole {
			return pulls, err
		}
	}
	return nil, failedRead(path, "the list changed while its pages were read",
		fmt.Errorf("read the Dispatch list %s: its revision changed between two of its pages in each of %d reads", path, listWalks))
}

type legacyTaskTakeKey struct{}

// WithLegacyTaskTake keeps an ordinary Take reserved before grouped Return support on its original wire contract.
func WithLegacyTaskTake(ctx context.Context) context.Context {
	return context.WithValue(ctx, legacyTaskTakeKey{}, true)
}

func (c *HTTPClient) TakeTask(ctx context.Context, issue, task string, take TaskTake) (TaskGrant, error) {
	var grant TaskGrant
	path := workflowIssuePath(issue) + "/tasks/" + url.PathEscape(task) + "/take"
	if take.Retry != nil {
		path += "?return=true"
	}
	var err error
	if take.Retry == nil && ctx.Value(legacyTaskTakeKey{}) == true {
		err = c.request(ctx, http.MethodPost, path, take, &grant)
	} else {
		err = c.taskWorkflowRequest(ctx, http.MethodPost, path, take, &grant)
	}
	if err == nil && (grant.Task != task || grant.TeamRun != take.TeamRun || grant.Attempt == "" ||
		take.HeldAttempt != "" && grant.Attempt != take.HeldAttempt) {
		err = fmt.Errorf("Dispatch returned another grant for %s task %s", issue, task)
	}
	return grant, err
}

func (c *HTTPClient) PutTaskLaunchExecution(ctx context.Context, issue, attempt string, launch uint64, execution report.LaunchExecution) error {
	if execution.ScopeEnd == nil {
		return c.request(ctx, http.MethodPut, workflowLaunchPath(issue, attempt, launch)+"/execution", execution, nil)
	}
	var receipt report.LaunchExecutionReceipt
	if err := c.request(ctx, http.MethodPut, workflowLaunchPath(issue, attempt, launch)+"/execution", execution, &receipt); err != nil {
		return err
	}
	proof, answer := execution.ScopeEnd, receipt.ScopeEnd
	if answer == nil || answer.Kind != proof.Kind || answer.Session != proof.Session ||
		answer.Generation != proof.Generation || !answer.At.Equal(proof.At) {
		return fmt.Errorf("Dispatch did not acknowledge scope evidence for %s attempt %s launch %d", issue, attempt, launch)
	}
	return nil
}

func (c *HTTPClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, launch uint64, binding report.Binding) (report.Confirmation, error) {
	var result report.Confirmation
	if err := c.requireDurableReportRoute(ctx); err != nil {
		return result, err
	}
	query := durableReportLaunchQuery
	if binding.WorkerKey != nil {
		query = "?report_write_route=" + report.WorkerKeyWriteRoute
	}
	path := workflowLaunchPath(issue, attempt, launch) + query
	if err := c.request(ctx, http.MethodPut, path, binding, &result); err != nil {
		return report.Confirmation{}, err
	}
	if result.ReportWriteRoute != report.DurableWriteRoute {
		return report.Confirmation{}, fmt.Errorf("Dispatch did not confirm the durable report binding for %s attempt %s launch %d", issue, attempt, launch)
	}
	if result.Placement == nil {
		return report.Confirmation{}, fmt.Errorf("Dispatch confirmed no placement for %s attempt %s launch %d", issue, attempt, launch)
	}
	return result, nil
}

// TaskLaunchTextClient reads what Dispatch holds of a launch's task text beside its word on the
// launch. The answers of the launcher of an agent run need both: a launcher may start no task whose
// text Dispatch has not saved.
type TaskLaunchTextClient interface {
	TaskLaunchText(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (TaskLaunchWord, error)
}

// TaskLaunchNoticeClient records a notice or recovers its exact receipt without creating one.
type TaskLaunchNoticeClient interface {
	PostTaskLaunchNotice(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof, string, string) (report.TaskLaunchNoticeReceipt, error)
	ReplayTaskLaunchNotice(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof, string, string) (report.TaskLaunchNoticeReceipt, error)
}

// TaskLaunchWord is what Dispatch says of one launch: whether it may receive work, and what it holds
// of its task text. A Dispatch that keeps no task texts names no text, and so does a launch whose
// text was never saved.
type TaskLaunchWord struct {
	Eligible bool
	TaskText *report.SavedTaskText
}

func (c *HTTPClient) TaskLaunchEligible(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	word, err := c.TaskLaunchText(ctx, launch, session, proof)
	return word.Eligible, err
}

// TaskLaunchText asks Dispatch about one launch and keeps what it says of the launch's task text.
func (c *HTTPClient) TaskLaunchText(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (TaskLaunchWord, error) {
	if session == "" || proof.TeamRun == "" || proof.BindingID == "" {
		return TaskLaunchWord{}, fmt.Errorf("the current claim has no exact task launch proof")
	}
	headers := taskLaunchHeaders(session, proof)
	path := workflowLaunchPath(launch.Issue, launch.Attempt, launch.Launch) + "?task=" + url.QueryEscape(launch.Task)
	payload, _, err := c.callWithHeaders(ctx, c.httpClient, http.MethodGet, path, "", nil, true, headers)
	if err != nil {
		return TaskLaunchWord{}, err
	}
	var answer report.TaskLaunchEligibility
	if err := c.decode(payload, &answer); err != nil {
		return TaskLaunchWord{}, fmt.Errorf("decode the task launch authorization: %w", err)
	}
	return TaskLaunchWord{Eligible: answer.Eligible, TaskText: answer.TaskText}, nil
}

// PostTaskLaunchNotice submits or retries a notice for one current binding.
func (c *HTTPClient) PostTaskLaunchNotice(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
	return c.taskLaunchNotice(ctx, http.MethodPost, launch, session, proof, key, text)
}

// ReplayTaskLaunchNotice reads the existing receipt without admitting a notice or starting a retry.
func (c *HTTPClient) ReplayTaskLaunchNotice(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
	return c.taskLaunchNotice(ctx, http.MethodPut, launch, session, proof, key, text)
}

func (c *HTTPClient) taskLaunchNotice(ctx context.Context, method string, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
	if session == "" || proof.TeamRun == "" || proof.BindingID == "" {
		return report.TaskLaunchNoticeReceipt{}, fmt.Errorf("the current claim has no exact task launch proof")
	}
	path := workflowLaunchPath(launch.Issue, launch.Attempt, launch.Launch) + "/notices"
	input := report.TaskLaunchNotice{Task: launch.Task, NoticeKey: key, Text: text}
	payload, _, err := c.callWithHeaders(ctx, c.httpClient, method, path, "", input, true, taskLaunchHeaders(session, proof))
	if err != nil {
		return report.TaskLaunchNoticeReceipt{}, err
	}
	var receipt report.TaskLaunchNoticeReceipt
	if err := c.decode(payload, &receipt); err != nil {
		return report.TaskLaunchNoticeReceipt{}, fmt.Errorf("decode the task launch notice receipt: %w", err)
	}
	if receipt.MessageID == "" || receipt.Issue != launch.Issue || receipt.Run != launch.Attempt || receipt.Launch != launch.Launch ||
		receipt.Task != launch.Task || receipt.Session != session || receipt.TeamRun != proof.TeamRun ||
		receipt.BindingID != proof.BindingID || receipt.NoticeKey != key {
		return report.TaskLaunchNoticeReceipt{}, fmt.Errorf("Dispatch returned a different notice receipt for launch %d of %s's %s", launch.Launch, launch.Issue, launch.Task)
	}
	if (receipt.DeliveryState == report.TaskNoticeSent || receipt.DeliveryState == report.TaskNoticeQueued) && receipt.EnvelopeID == "" {
		return report.TaskLaunchNoticeReceipt{}, fmt.Errorf("Dispatch returned no listener receipt for notice %s", key)
	}
	return receipt, nil
}

func taskLaunchHeaders(session string, proof claim.TaskLaunchProof) http.Header {
	headers := http.Header{}
	headers.Set("X-Dispatch-Task-Session", session)
	headers.Set("X-Dispatch-Task-Team", proof.TeamRun)
	headers.Set("X-Dispatch-Task-Binding", proof.BindingID)
	return headers
}

func (c *HTTPClient) CloseTaskRelease(ctx context.Context, issue, task string, close TaskReleaseClose) (TaskRelease, error) {
	return c.taskRelease(ctx, issue, task, "close", close)
}

func (c *HTTPClient) OpenTaskRelease(ctx context.Context, issue, task string, open TaskReleaseOpen) (TaskRelease, error) {
	return c.taskRelease(ctx, issue, task, "open", open)
}

// HandBackTaskRelease asks for the hand-back act: the task's open with the hand_back member. A
// Dispatch that predates the act ignores the member; see HandbackUnread.
func (c *HTTPClient) HandBackTaskRelease(ctx context.Context, issue, task string, handback TaskReleaseHandback) (TaskRelease, error) {
	return c.taskRelease(ctx, issue, task, "open", TaskReleaseOpen{
		TeamRun: handback.TeamRun, ReleaseID: handback.ReleaseID, Ended: []TaskLaunchEnd{},
		HandBack: &report.TaskHandback{Attempt: handback.Attempt, Launch: int64(handback.Launch), BindingID: handback.BindingID},
	})
}

func (c *HTTPClient) taskRelease(ctx context.Context, issue, task, operation string, input any) (TaskRelease, error) {
	var released TaskRelease
	err := c.request(ctx, http.MethodPost, workflowIssuePath(issue)+"/tasks/"+url.PathEscape(task)+"/release/"+operation, input, &released)
	if err == nil && (released.Task != task || released.ReleaseID == "") {
		err = fmt.Errorf("Dispatch returned another %s result for %s task %s", operation, issue, task)
	}
	return released, err
}

func workflowIssuePath(issue string) string {
	return "/api/v2/issues/" + url.PathEscape(issue)
}
