package dispatch

import (
	"context"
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

type TaskWorkflowClient interface {
	WorkflowSnapshot(context.Context, string) (WorkflowSnapshot, error)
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
	WorkflowSnapshot(context.Context, string) (WorkflowSnapshot, error)
	PutTaskPlan(context.Context, string, string, report.PlanWrite) (WorkflowPlan, error)
}

func (c *HTTPClient) PutTaskPlan(ctx context.Context, issue, id string, plan report.PlanWrite) (WorkflowPlan, error) {
	var selected WorkflowPlan
	err := c.request(ctx, http.MethodPut, workflowIssuePath(issue)+"/plans/"+url.PathEscape(id), struct {
		report.PlanWrite
		Actor actor `json:"actor"`
	}{PlanWrite: plan, Actor: c.actor(issue)}, &selected)
	ownerSelected := *plan.Source == "default" && selected.Source == "owner" && selected.Generation >= *plan.Generation
	if err == nil && !ownerSelected && (selected.ID != id || selected.Generation != *plan.Generation) {
		err = fmt.Errorf("Dispatch returned another task plan for %s", issue)
	}
	return selected, err
}

type (
	WorkflowOpeningGitHubReference = report.OpeningGitHubReference
	WorkflowTaskReference          = report.WorkflowParentTask
	WorkflowIssueState             = report.TaskChild
	WorkflowChild                  = report.WorkflowChildSnapshot
	WorkflowAdmission              = report.WorkflowAdmissionFacts
	WorkflowPlan                   = report.PlanRecord
	PlanAttemptSummary             = report.PlanAttemptSummary
	WorkflowTask                   = report.PlanTask
	WorkflowQualifiedNeed          = report.TaskNeed
	WorkflowDependencyInput        = report.TaskDependencyResult
	WorkflowTaskGuidance           = report.PlanTaskGuidance
	WorkflowTaskSlot               = report.TaskSlot
	WorkflowAttempt                = report.TaskAttempt
	WorkflowInput                  = report.AttemptInput
	WorkflowLaunch                 = report.AttemptLaunch
	WorkflowFailureRound           = report.TaskFailureRound
	WorkflowCheckSet               = report.TaskCheckSet
	WorkflowCheck                  = report.TaskCheck
	WorkflowPull                   = report.TaskPull
	WorkflowDefect                 = report.TaskDefect
	WorkflowCIFailure              = report.TaskCIFailure
	TaskTake                       = report.TaskTake
	TaskCapability                 = report.TaskCapability
	TaskGrant                      = report.TaskGrant
	TaskReleaseClose               = report.TaskCloseInput
	TaskReleaseOpen                = report.TaskOpenInput
	TaskRelease                    = report.TaskRelease
	TaskLaunchEnd                  = report.LaunchEnd
)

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

func (c *HTTPClient) WorkflowSnapshot(ctx context.Context, issue string) (WorkflowSnapshot, error) {
	var snapshot WorkflowSnapshot
	if err := c.request(ctx, http.MethodGet, workflowIssuePath(issue)+"/workflow", nil, &snapshot); err != nil {
		return WorkflowSnapshot{}, err
	}
	if issue == "" || snapshot.Issue != issue || snapshot.Project == "" || snapshot.Revision < 0 {
		return WorkflowSnapshot{}, fmt.Errorf("Dispatch returned an invalid workflow snapshot for %s", issue)
	}
	return snapshot, nil
}

func (c *HTTPClient) TakeTask(ctx context.Context, issue, task string, take TaskTake) (TaskGrant, error) {
	var grant TaskGrant
	err := c.request(ctx, http.MethodPost, workflowIssuePath(issue)+"/tasks/"+url.PathEscape(task)+"/take", take, &grant)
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
	path := workflowLaunchPath(issue, attempt, launch) + durableReportLaunchQuery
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
// The route never answers with the text itself: the worker reads that on its own route, and the
// times here say only when it was saved and when it was first read.
func (c *HTTPClient) TaskLaunchText(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (TaskLaunchWord, error) {
	if session == "" || proof.TeamRun == "" || proof.BindingID == "" {
		return TaskLaunchWord{}, fmt.Errorf("the current claim has no exact task launch proof")
	}
	headers := http.Header{}
	headers.Set("X-Dispatch-Task-Session", session)
	headers.Set("X-Dispatch-Task-Team", proof.TeamRun)
	headers.Set("X-Dispatch-Task-Binding", proof.BindingID)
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

func (c *HTTPClient) CloseTaskRelease(ctx context.Context, issue, task string, close TaskReleaseClose) (TaskRelease, error) {
	return c.taskRelease(ctx, issue, task, "close", close)
}

func (c *HTTPClient) OpenTaskRelease(ctx context.Context, issue, task string, open TaskReleaseOpen) (TaskRelease, error) {
	return c.taskRelease(ctx, issue, task, "open", open)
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
