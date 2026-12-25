package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type TaskWorkflowClient interface {
	WorkflowSnapshot(context.Context, string) (WorkflowSnapshot, error)
	TakeTask(context.Context, string, string, TaskTake) (TaskGrant, error)
	ConfirmTaskLaunch(context.Context, string, string, uint64, report.Binding) (report.Confirmation, error)
	TaskLaunchEligible(context.Context, claim.TaskLaunch, string) (bool, error)
	CloseTaskRelease(context.Context, string, string, TaskReleaseClose) (TaskRelease, error)
	OpenTaskRelease(context.Context, string, string, TaskReleaseOpen) (TaskRelease, error)
}

type WorkflowSnapshot struct {
	Issue        string                `json:"issue"`
	Project      string                `json:"project"`
	Revision     int64                 `json:"revision"`
	Repository   *string               `json:"repository,omitempty"`
	Open         bool                  `json:"open"`
	Plan         *WorkflowPlan         `json:"plan"`
	Tasks        []WorkflowTaskSlot    `json:"tasks"`
	Attempts     []WorkflowAttempt     `json:"attempts"`
	FailureRounds []WorkflowFailureRound `json:"failure_rounds"`
	Checks       []WorkflowCheckSet    `json:"checks"`
	PullRequests []WorkflowPull        `json:"pull_requests"`
	Defects      []WorkflowDefect      `json:"defects"`
	CIFailures   []WorkflowCIFailure   `json:"ci_failures"`
	People       *WorkflowPeople       `json:"people,omitempty"`
}

type WorkflowPlan struct {
	ID         string             `json:"id"`
	Generation int64              `json:"generation"`
	Source     string             `json:"source"`
	Group      string             `json:"plan_group"`
	ArtifactID *string            `json:"artifact_id"`
	Version    *int               `json:"version"`
	Tasks      []WorkflowTask     `json:"tasks"`
}

type WorkflowTask struct {
	ID          string   `json:"id"`
	BlockID     string   `json:"block_id,omitempty"`
	Role        string   `json:"role"`
	Type        string   `json:"type,omitempty"`
	Agent       string   `json:"agent,omitempty"`
	Model       string   `json:"model,omitempty"`
	Needs       []string `json:"needs"`
	Attests     []string `json:"attests,omitempty"`
	Workspace   *string  `json:"workspace,omitempty"`
	Merges      *bool    `json:"merges,omitempty"`
	Repository  string   `json:"repository,omitempty"`
	PullRequest int      `json:"pull_request,omitempty"`
}

type WorkflowTaskSlot struct {
	ID                string     `json:"id"`
	Key               string     `json:"key"`
	ReadinessRevision int64      `json:"readiness_revision"`
	Attempt           string     `json:"attempt,omitempty"`
	TeamRun           string     `json:"team_run,omitempty"`
	ReleaseID         string     `json:"release_id,omitempty"`
	ClosedAt          *time.Time `json:"closed_at,omitempty"`
	Cancelled         bool       `json:"cancelled"`
	Ready             bool       `json:"ready"`
}

type WorkflowAttempt struct {
	ID          string           `json:"id"`
	Task        string           `json:"task"`
	TaskKey     string           `json:"task_key"`
	TeamRun     string           `json:"team_run"`
	TeamProject string           `json:"team_project"`
	PlanID      string           `json:"plan_id"`
	PlanVersion int              `json:"plan_version"`
	Definition  WorkflowTask     `json:"definition"`
	Previous    string           `json:"previous_attempt,omitempty"`
	FixCheck    string           `json:"fix_check,omitempty"`
	Inputs      []WorkflowInput  `json:"inputs"`
	Launches    []WorkflowLaunch `json:"launches"`
	Report      *report.Receipt  `json:"report,omitempty"`
	Decision    string           `json:"decision,omitempty"`
	CheckSerial int64            `json:"check_serial,omitempty"`
	Current     bool             `json:"current"`
	PassStands  bool             `json:"pass_stands"`
	Delivered   bool             `json:"delivered"`
	Independent []string         `json:"independent_for"`
	Findings    []string         `json:"findings"`
}

type WorkflowInput struct {
	Attempt string `json:"attempt"`
	Attests bool   `json:"attests"`
}

type WorkflowLaunch struct {
	Number    uint64            `json:"number"`
	Session   string            `json:"session,omitempty"`
	Retired   bool              `json:"retired"`
	Agent     string            `json:"agent_key,omitempty"`
	Placement *report.Placement `json:"placement,omitempty"`
}

type WorkflowFailureRound struct {
	ID       string   `json:"id"`
	Inputs   []string `json:"inputs"`
	Members  []string `json:"members"`
	Failed   []string `json:"failed"`
	Reports  []string `json:"reports"`
	Released []string `json:"released"`
}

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
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
	Merge      string `json:"merge,omitempty"`
	State      string `json:"state"`
	Base       string `json:"base"`
	Protected  bool   `json:"protected"`
}

type WorkflowDefect struct {
	Attempt string `json:"attempt"`
	Receipt string `json:"receipt"`
}

type WorkflowCIFailure struct {
	Source     string `json:"source"`
	Fix        string `json:"fix"`
	Round      string `json:"round"`
	Repository string `json:"repository"`
	Head       string `json:"head"`
	Check      string `json:"check"`
	Serial     int64  `json:"serial"`
}

type WorkflowPeople struct {
	Status    WorkflowStatus     `json:"status"`
	Approvals []WorkflowApproval `json:"approvals"`
	Waits     []WorkflowWait     `json:"waits"`
	Notices   []WorkflowNotice   `json:"notices"`
}

type WorkflowStatus struct {
	Value         string `json:"value"`
	IssueRevision int64  `json:"issue_revision"`
}

type WorkflowApproval struct {
	ArtifactID    string    `json:"artifact_id"`
	LatestVersion int       `json:"latest_version"`
	Review        *Approval `json:"review"`
	Sequence      *int64    `json:"sequence"`
	Retired       bool      `json:"retired"`
}

type WorkflowWait struct {
	ID                  string    `json:"id"`
	Link                string    `json:"link"`
	Current             bool      `json:"current"`
	AcknowledgedEventID *int64    `json:"acknowledged_event_id,omitempty"`
	Disposition         string    `json:"disposition,omitempty"`
}

type WorkflowNotice struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`
	Recipient   string    `json:"recipient"`
	Session     string    `json:"session,omitempty"`
	SourceID    string    `json:"source_id"`
	SourceEvent *int64    `json:"source_event_id,omitempty"`
	OwedAt      time.Time `json:"owed_at"`
	State       string    `json:"state"`
}

type TaskTake struct {
	TeamRun           string `json:"team_run"`
	RequestID         string `json:"request_id"`
	ReadinessRevision int64  `json:"readiness_revision"`
}

type TaskGrant struct {
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	TeamRun string `json:"team_run"`
}

type TaskReleaseClose struct {
	TeamRun string `json:"team_run"`
	Attempt string `json:"attempt"`
}

type TaskReleaseOpen struct {
	TeamRun   string          `json:"team_run"`
	ReleaseID string          `json:"release_id"`
	Ended     []TaskLaunchEnd `json:"ended"`
}

type TaskRelease struct {
	Task      string          `json:"task"`
	ReleaseID string          `json:"release_id"`
	ClosedAt  *time.Time      `json:"closed_at"`
	Launches  []TaskLaunchEnd `json:"launches"`
}

type TaskLaunchEnd struct {
	Attempt string `json:"attempt"`
	Number  uint64 `json:"number"`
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
	if err == nil && (grant.Task != task || grant.TeamRun != take.TeamRun || grant.Attempt == "") {
		err = fmt.Errorf("Dispatch returned another grant for %s task %s", issue, task)
	}
	return grant, err
}

func (c *HTTPClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, launch uint64, binding report.Binding) (report.Confirmation, error) {
	var result report.Confirmation
	path := workflowLaunchPath(issue, attempt, launch)
	err := c.request(ctx, http.MethodPut, path, binding, &result)
	if err == nil && result.Placement == nil {
		err = fmt.Errorf("Dispatch confirmed no placement for %s attempt %s launch %d", issue, attempt, launch)
	}
	return result, err
}

func (c *HTTPClient) TaskLaunchEligible(ctx context.Context, launch claim.TaskLaunch, session string) (bool, error) {
	query := url.Values{"task": []string{launch.Task}}
	if session != "" {
		query.Set("session", session)
	}
	var answer struct {
		Eligible bool `json:"eligible"`
	}
	path := workflowLaunchPath(launch.Issue, launch.Attempt, launch.Launch) + "?" + query.Encode()
	err := c.request(ctx, http.MethodGet, path, nil, &answer)
	return answer.Eligible, err
}

func workflowLaunchPath(issue, attempt string, launch uint64) string {
	return workflowIssuePath(issue) + "/runs/" + url.PathEscape(attempt) + "/launches/" + strconv.FormatUint(launch, 10)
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
