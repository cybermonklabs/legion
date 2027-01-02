package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	Accepted         = "accepted"
	Applied          = "applied"
	Returned         = "returned"
	Historical       = "historical"
	Event            = "workflow.report.accepted"
	TaskChangedEvent = "workflow.task.changed"
)

const TaskDependencyChangedEvent = "workflow.task.dependency_changed"

const TaskGitHubReadinessChangedEvent = "workflow.task.github_readiness.changed"

// IssueUpdate is what an issue.updated event says of a change of its issue's work.
type IssueUpdate struct {
	Changed           []string `json:"changed"`
	Status            string   `json:"status"`
	StatusRights      *bool    `json:"status_rights"`
	LegionLabelChange string   `json:"legion_label_change"`
}

// ChangesIssueTasks reports whether an event of an issue can end, stop or ready a task of it. The daemon
// that holds such a task for an issue of another project does not read the event, so Dispatch wakes that
// issue at each of them.
func ChangesIssueTasks(event string, update IssueUpdate) bool {
	switch event {
	case TaskChangedEvent, TaskGitHubReadinessChangedEvent, Event, "plan.recorded", "pull_request.finalized",
		"issue.closed", contracts.DispatchIssueStopped, "issue.pull_request_attribution_changed",
		"check.state_changed", "artifact.approved", "artifact.changes_requested":
		return true
	case "issue.updated":
		repeatedPark := update.Status == "backlog" && update.StatusRights != nil && *update.StatusRights
		return slices.Contains(update.Changed, "status") || slices.Contains(update.Changed, "blocked_by") ||
			update.LegionLabelChange == "removed" || repeatedPark
	}
	return false
}

const (
	GitHubReadinessYes     = "YES"
	GitHubReadinessNo      = "NO"
	GitHubReadinessStale   = "STALE"
	GitHubReadinessUnknown = "UNKNOWN"
)

type GitHubReadiness struct {
	Head  string `json:"head"`
	State string `json:"state" enum:"YES,NO,STALE,UNKNOWN"`
}

type TaskGitHubReadinessWake struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
}

const CheckoutMismatch = "checkout_mismatch"

// RepositoryCorrected records the end of a launch's authority when its issue changes repository.
const RepositoryCorrected = "repository_corrected"

type Facts struct {
	Summary      string             `json:"summary" required:"true"`
	Verdict      string             `json:"verdict,omitempty"`
	Commit       string             `json:"commit,omitempty"`
	Body         string             `json:"body"`
	ReturnTo     *int               `json:"return_to,omitempty"`
	FailedTasks  []string           `json:"failed_tasks,omitempty"`
	PullRequest  *ResultPullRequest `json:"pull_request,omitempty"`
	Rating       *int               `json:"rating,omitempty" nullable:"true" minimum:"1" maximum:"5"`
	RatingReason *string            `json:"rating_reason,omitempty" nullable:"true" minLength:"1" maxLength:"2000"`
}

type ResultPullRequest struct {
	Repository   string `json:"repository" required:"true"`
	Number       int    `json:"number" required:"true" minimum:"1"`
	RepositoryID int64  `json:"repository_id,omitempty" minimum:"1"`
	PullID       int64  `json:"pull_id,omitempty" minimum:"1"`
	MergeCommit  string `json:"merge_commit,omitempty"`
}

func (p ResultPullRequest) MatchesIdentity(repositoryID, pullID int64) bool {
	return (p.RepositoryID == 0 || p.RepositoryID == repositoryID) && (p.PullID == 0 || p.PullID == pullID)
}

func (f Facts) SameAs(other Facts) bool {
	return f.Summary == other.Summary && f.Verdict == other.Verdict && f.Commit == other.Commit &&
		f.Body == other.Body && slices.Equal(f.FailedTasks, other.FailedTasks) &&
		sameOptional(f.ReturnTo, other.ReturnTo) && sameOptional(f.Rating, other.Rating) &&
		sameOptional(f.RatingReason, other.RatingReason) && sameOptional(f.PullRequest, other.PullRequest)
}

func sameOptional[T comparable](left, right *T) bool {
	return left == right || left != nil && right != nil && *left == *right
}

type Binding struct {
	Session           string    `json:"session,omitempty"`
	Start             int64     `json:"start,omitempty" minimum:"1"`
	BindingID         string    `json:"binding_id" required:"true"`
	TeamRun           string    `json:"team_run,omitempty"`
	AgentKey          string    `json:"agent_key,omitempty"`
	Repository        string    `json:"repository,omitempty"`
	Revision          string    `json:"revision,omitempty"`
	PullRequest       int       `json:"pull_request,omitempty"`
	ReadinessRevision int64     `json:"readiness_revision,omitempty" minimum:"1"`
	RoleType          string    `json:"role_type,omitempty"`
	TaskText          *TaskText `json:"task_text,omitempty" description:"For a task: the text that the launch's worker reads. A launch that has a text keeps it, and the answer gives it."`
	WorkerKey         *string   `json:"worker_key_thumbprint,omitempty" pattern:"^[A-Za-z0-9_-]{43}$" description:"The worker key thumbprint that the broker confirmed for this session. Omit it when reserving a launch or confirming a legacy worker."`
}

// TaskText is the text of a task for one launch, with the plan and the review inputs that the
// executing daemon wrote it from.
type TaskText struct {
	Text             string            `json:"text" required:"true"`
	PlanID           string            `json:"plan_id,omitempty" description:"The ID of the issue's selected plan. Absent for an issue that has none."`
	PlanVersion      int               `json:"plan_version,omitempty" minimum:"1" description:"The version of the plan's document. Absent for a plan with no document."`
	ReviewBase       string            `json:"review_base,omitempty" description:"The review_base of the confirmation that the text was written from."`
	ReviewComparison *ReviewComparison `json:"review_comparison,omitempty" description:"The review_comparison of the confirmation that the text was written from."`
}

// TaskTextStale is Dispatch's refusal of a text that the launch's plan or review inputs have outgrown. Nothing was bound.
const TaskTextStale = "the task text was written from a plan or from review inputs that this launch does not have now"

// SavedTaskText is what Dispatch holds of a launch's task text. It is empty for a launch that has none.
type SavedTaskText struct {
	Text    string     `json:"text,omitempty"`
	BoundAt *time.Time `json:"bound_at,omitempty" description:"When Dispatch saved the text with the launch." doc:"When Dispatch saved the text with the launch."`
	ReadAt  *time.Time `json:"read_at,omitempty" description:"When the worker first asked for the text. It proves neither that the text arrived nor that the worker started or still works." doc:"When the worker first asked for the text. It proves neither that the text arrived nor that the worker started or still works."`
}

// AgentTask is the task that a session's worker is to do now, with the identity that its report and its
// wait name. ReadAt is the time of the first read.
type AgentTask struct {
	Issue     string    `json:"issue"`
	TaskKey   string    `json:"task_key"`
	Attempt   string    `json:"attempt" description:"The run of the task, a UUID. It is the run in the path of the report."`
	Launch    uint64    `json:"launch" minimum:"1" description:"The number of this start of the worker in the attempt."`
	BindingID string    `json:"binding_id"`
	TeamRun   string    `json:"team_run" description:"The run of the team that took the task, a UUID. The team can be one of another project."`
	Text      string    `json:"text"`
	ReadAt    time.Time `json:"read_at" description:"When the worker first asked for the text. It proves neither that the text arrived nor that the worker started or still works."`
}

type Placement struct {
	Workspace    string `json:"workspace" enum:"issue,worktree,pod"`
	PlaceKey     string `json:"place_key"`
	Repository   string `json:"repository,omitempty"`
	Revision     string `json:"revision,omitempty"`
	PullRequest  int    `json:"pull_request,omitempty"`
	RepositoryID int64  `json:"repository_id,omitempty" minimum:"1"`
	PullID       int64  `json:"pull_id,omitempty" minimum:"1"`
}

const DurableWriteRoute = "reports"

// WorkerKeyWriteRoute is a confirmation request value, not a report receiver route.
const WorkerKeyWriteRoute = "reports-worker-key"

type Confirmation struct {
	Placement        *Placement        `json:"placement,omitempty"`
	ReviewBase       string            `json:"review_base,omitempty"`
	ReviewComparison *ReviewComparison `json:"review_comparison,omitempty"`
	PrecedingReview  *Receipt          `json:"preceding_review,omitempty"`
	ReportWriteRoute string            `json:"report_write_route,omitempty" enum:"reports"`
	TaskText         *SavedTaskText    `json:"task_text,omitempty" description:"What Dispatch holds of the launch's task text. Every answer to a task confirmation has it: a Dispatch that omits it keeps no task texts."`
}

const (
	ReviewComparisonProved      = "proved"
	ReviewComparisonAmbiguous   = "ambiguous"
	ReviewComparisonUnavailable = "unavailable"
)

// ReviewComparison binds an authoritative Git comparison to the confirmed pull and previous report.
// Absence of the whole record means the launch predates comparison evidence.
type ReviewComparison struct {
	Repository       string `json:"repository"`
	RepositoryID     int64  `json:"repository_id,omitempty"`
	PullRequest      int    `json:"pull_request"`
	Base             string `json:"base,omitempty"`
	Head             string `json:"head"`
	PreviousReceipt  string `json:"previous_receipt,omitempty"`
	Previous         string `json:"previous,omitempty"`
	State            string `json:"state" enum:"proved,ambiguous,unavailable"`
	MergeBase        string `json:"merge_base,omitempty"`
	PreviousAncestor *bool  `json:"previous_is_ancestor,omitempty"`
}

// Matches names the exact checkout subject this evidence was issued for.
func (c ReviewComparison) Matches(p Placement, base string) bool {
	return p.PullRequest > 0 && c.PullRequest == p.PullRequest && c.Head == p.Revision && c.Base == base &&
		p.Repository != "" && strings.EqualFold(c.Repository, p.Repository)
}

// ProvesFull reports whether the record proves one exact comparison from a unique merge base.
func (c ReviewComparison) ProvesFull() bool {
	return c.State == ReviewComparisonProved && c.RepositoryID > 0 &&
		contracts.ValidCommitID(c.Base) && !contracts.ZeroCommitID(c.Base) &&
		contracts.ValidCommitID(c.Head) && !contracts.ZeroCommitID(c.Head) &&
		contracts.ValidCommitID(c.MergeBase) && !contracts.ZeroCommitID(c.MergeBase) &&
		len(c.Base) == len(c.Head) && len(c.MergeBase) == len(c.Head)
}

// SameReviewComparison compares confirmation evidence across independent wire decodes.
func SameReviewComparison(left, right *ReviewComparison) bool {
	if left == nil || right == nil {
		return left == right
	}
	a, b := *left, *right
	a.PreviousAncestor, b.PreviousAncestor = nil, nil
	return a == b && sameOptional(left.PreviousAncestor, right.PreviousAncestor)
}

type LaunchExecution struct {
	BindingID      string        `json:"binding_id" required:"true"`
	TeamRun        string        `json:"team_run" required:"true"`
	ExecutionModel *string       `json:"execution_model,omitempty"`
	EndedAt        *time.Time    `json:"ended_at,omitempty"`
	ScopeEnd       *TaskScopeEnd `json:"scope_end,omitempty"`
}

const (
	TaskScopeStopped    = "stopped"
	TaskScopeNotStarted = "not_started"
)

type TaskScopeEnd struct {
	Kind       string    `json:"kind" enum:"stopped,not_started"`
	Session    string    `json:"session,omitempty"`
	Generation uint64    `json:"generation,omitempty" minimum:"1"`
	At         time.Time `json:"at"`
}

func (e TaskScopeEnd) Valid() bool {
	return !e.At.IsZero() && (e.Kind == TaskScopeStopped && e.Generation > 0 ||
		e.Kind == TaskScopeNotStarted && e.Generation == 0 && e.Session == "")
}

type LaunchExecutionReceipt struct {
	ScopeEnd *TaskScopeEnd `json:"scope_end,omitempty"`
}

type Submission struct {
	Launch       uint64          `json:"launch" required:"true" minimum:"1"`
	BindingID    string          `json:"binding_id" required:"true"`
	AfterReceipt string          `json:"after_receipt,omitempty"`
	Session      string          `json:"session,omitempty"`
	SavedAt      json.RawMessage `json:"saved_at,omitempty" description:"When the worker saved the report. It does not change the report's facts."`
	Facts
}

type Receipt struct {
	ID             string `json:"id"`
	Issue          string `json:"issue"`
	Run            string `json:"run"`
	Launch         uint64 `json:"launch"`
	Session        string `json:"session"`
	HandoffID      string `json:"handoff_id,omitempty"`
	HandoffVersion int    `json:"handoff_version,omitempty"`
	Status         string `json:"status" enum:"accepted,returned,applied,historical"`
	Reason         string `json:"reason,omitempty"`
	Notice         string `json:"notice,omitempty" description:"What Dispatch tells the reporting agent about how it used the report. A tester that gives a verdict learns that the recorded checks decide its task." doc:"What Dispatch tells the reporting agent about how it used the report. A tester that gives a verdict learns that the recorded checks decide its task."`
	// ReceivedAt is nil where Dispatch sends no time: json decodes a missing key to nil, and
	// omitempty encodes nil as no key, so a reader never takes a zero time for a receipt time.
	ReceivedAt *time.Time `json:"received_at,omitempty" description:"When Dispatch received the report (workflow_run_reports.received_at), the time from which its tester wait notice counts. Dispatch sets it when it stores the report and ignores a value that a write, such as an import, sends. The workflow snapshot sends it with each attempt's report. An older Dispatch and the other answers that carry a receipt send none: a reader takes its absence as no known time, never as a zero time." doc:"When Dispatch received the report (workflow_run_reports.received_at), the time from which its tester wait notice counts. Dispatch sets it when it stores the report and ignores a value that a write, such as an import, sends. The workflow snapshot sends it with each attempt's report. An older Dispatch and the other answers that carry a receipt send none: a reader takes its absence as no known time, never as a zero time."`
	Facts
}

func (r Receipt) ForLaunch(issue, run string, launch uint64, session string) bool {
	return r.ID != "" && r.Issue == issue && r.Run == run && r.Launch == launch && r.Session == session
}

// Settlement says what became of an accepted report: applied, or returned to its worker with the reason.
type Settlement struct {
	State  string `json:"state" required:"true" enum:"applied,returned"`
	Reason string `json:"reason,omitempty" doc:"Why the report is returned, which its worker reads. A return needs it."`
}

// The states of LaunchStop, beside CheckoutMismatch.
const (
	LaunchRetired   = "retired"
	LaunchCancelled = "cancelled"
	LaunchSealed    = "sealed"
)

// LaunchStop ends the right of a launch to report, and says why.
type LaunchStop struct {
	State     string `json:"state" required:"true" enum:"retired,cancelled,checkout_mismatch,sealed"`
	BindingID string `json:"binding_id,omitempty" doc:"The binding of the launch. checkout_mismatch needs it, and no other state takes it."`
}

type Retirement struct {
	Receipt *Receipt `json:"receipt,omitempty"`
	Result  string   `json:"result,omitempty" enum:"checkout_mismatch,repository_corrected"`
	Retired bool     `json:"retired,omitempty"`
}

type Wake struct {
	Run     string `json:"run"`
	Receipt string `json:"receipt"`
}

type TaskChanged struct {
	Task string `json:"task"`
}

// TaskDependencyWake identifies a source receipt and the issue that must read its current facts.
// Seq is 1 in every wake: a daemon that runs issues by steps reports a broken delivery for an event
// without a Seq above 0, a Notify or an object as Payload, and the source event's own Seq would tell
// a reader of IssueKey about an issue that it may not see. A session that follows IssueKey is shown
// an unreadable event unless Actor is there, and nothing where the event is quiet.
type TaskDependencyWake struct {
	ID       int64     `json:"id"`
	IssueKey string    `json:"issue_key"`
	Project  string    `json:"project"`
	Seq      int64     `json:"seq"`
	Type     string    `json:"type"`
	Actor    WakeActor `json:"actor"`
	Notify   bool      `json:"notify"`
	Quiet    bool      `json:"quiet"`
	Payload  struct{}  `json:"payload"`
}

// WakeActor names the writer of a wake.
type WakeActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// NewTaskDependencyWake answers the quiet wake of issue, in project, by the event source. A system
// actor writes it: whoever wrote the source event did not act on issue, and a reader of issue may
// not see that writer.
func NewTaskDependencyWake(source int64, issue, project string) TaskDependencyWake {
	return TaskDependencyWake{ID: source, IssueKey: issue, Project: project, Seq: 1,
		Type: TaskDependencyChangedEvent, Actor: WakeActor{Kind: "system", ID: "dispatch-task-dependency"}, Quiet: true}
}

type Refusal struct {
	Code    string
	Message string
}

func HandoffPhase(role string) string {
	if role == "joiner" {
		role = "implementer"
	}
	return legacyHandoffPhase(role)
}

func legacyHandoffPhase(role string) string {
	switch role {
	case "planner":
		return "plan"
	case "implementer":
		return "implement"
	case "tester":
		return "test"
	case "reviewer":
		return "review"
	default:
		return ""
	}
}

func Validate(role string, planRole bool, facts Facts) *Refusal {
	if refusal := ValidateFields(role, planRole, facts); refusal != nil {
		return refusal
	}
	if refusal := ValidateReturnTo(facts.ReturnTo, facts.Verdict == "fail", "this report"); refusal != nil {
		return refusal
	}
	word := legacyHandoffPhase(role)
	if facts.Body == "" && word != "" {
		return &Refusal{"HANDOFF_REPORT_REQUIRED", fmt.Sprintf("the %s's completion requires its %s report as one JSON object", role, word)}
	}
	if facts.Body != "" && word == "" {
		return &Refusal{"HANDOFF_REPORT_UNEXPECTED", fmt.Sprintf("a %s completion does not carry handoff text", role)}
	}
	if facts.Body == "" {
		return nil
	}
	return ValidateBody(facts.Body)
}

func ValidateFields(role string, planRole bool, facts Facts) *Refusal {
	switch {
	case strings.TrimSpace(facts.Summary) == "":
		return &Refusal{"MISSING_FIELD", "summary is required"}
	case (role == "implementer" || role == "merger" || planRole) && strings.TrimSpace(facts.Commit) == "":
		return &Refusal{"MISSING_FIELD", "commit is required"}
	case role == "tester" && facts.Verdict != "pass" && facts.Verdict != "fail":
		return &Refusal{"TESTER_VERDICT_REQUIRED", "tester verdict must be pass or fail"}
	case planRole && facts.Verdict != "pass" && facts.Verdict != "fail":
		return &Refusal{"STEP_VERDICT_REQUIRED", fmt.Sprintf("a step of the role %s reports the verdict pass or fail; nothing was recorded", role)}
	case role != "tester" && !planRole && facts.Verdict != "":
		return &Refusal{"VERDICT_ROLE_FORBIDDEN", "only a tester or a role of the issue's plan reports a verdict"}
	default:
		return nil
	}
}

func ValidateRating(retro bool, facts Facts) *Refusal {
	switch {
	case facts.Rating == nil && facts.RatingReason == nil:
		return nil
	case !retro:
		return &Refusal{"PLAN_RATING_ROLE_FORBIDDEN", "only a retro report carries rating and rating_reason"}
	case facts.Rating == nil || facts.RatingReason == nil:
		return &Refusal{"PLAN_RATING_INPUT", "rating and rating_reason must come together"}
	}
	switch contracts.CheckPlanRating(*facts.Rating, *facts.RatingReason) {
	case contracts.PlanRatingOffScale:
		return &Refusal{"PLAN_RATING_INPUT", fmt.Sprintf("rating must be a whole number from %d to %d", contracts.PlanRatingLeast, contracts.PlanRatingMost)}
	case contracts.PlanReasonBlank:
		return &Refusal{"PLAN_RATING_INPUT", "rating_reason must not be blank"}
	case contracts.PlanReasonLong:
		return &Refusal{"PLAN_RATING_INPUT", fmt.Sprintf("rating_reason must hold at most %d Unicode code points", contracts.PlanReasonMax)}
	}
	return nil
}

func ValidateReturnTo(place *int, fail bool, what string) *Refusal {
	if place == nil {
		return nil
	}
	if *place < 1 {
		return &Refusal{"INVALID_RETURN_TO", fmt.Sprintf("returnTo is %d, and it names a step of the task by its place, 1 for its first; nothing was recorded", *place)}
	}
	if !fail {
		return &Refusal{"RETURN_TO_NEEDS_FAIL", what + " names returnTo, and only the completion of a step that failed, with the verdict fail, names the step its task returns to: send it again without returnTo; nothing was recorded"}
	}
	return nil
}

func ValidateBody(body string) *Refusal {
	body = lineending.ToLF(body)
	if len(body) > contracts.DispatchHandoffBodyMax {
		return &Refusal{"HANDOFF_REPORT_INVALID", fmt.Sprintf("the report is %d bytes, over the %d-byte limit of a handoff: shorten it and complete again; nothing was recorded", len(body), contracts.DispatchHandoffBodyMax)}
	}
	if !strings.HasPrefix(strings.TrimLeft(body, " \t\n"), "{") || !json.Valid([]byte(body)) {
		return &Refusal{"HANDOFF_REPORT_INVALID", "the report is not one JSON object: send the handoff as one JSON object written as text and complete again; nothing was recorded"}
	}
	return nil
}

func IsReviewTaskRole(role, roleType string) bool {
	switch {
	case role == "acceptance", role == "tester", roleType == "testing":
		return false
	default:
		return role == "reviewer" || roleType == "review" || roleType == "reviewing"
	}
}

// IsProducerTask reports whether a task is assigned to produce work.
func IsProducerTask(role, roleType string, attests []string) bool {
	return len(attests) == 0 && (role == "implementer" || role == "joiner" || roleType == "implementation" || roleType == "joining")
}

var (
	taskBranchSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	laterTaskGive  = regexp.MustCompile(`^([2-9]|[1-9][0-9]+)$`)
)

// isTaskSlug reports whether a task's id stands in its branch as it is: 1 to 40 lowercase letters,
// digits and hyphens that start with a letter or a digit, and none of "lock", "removing" and
// "join", which the daemon's other branches take.
func isTaskSlug(id string) bool {
	return taskBranchSlug.MatchString(id) && !slices.Contains([]string{"lock", "removing", "join"}, id)
}

// TaskSlug is how the id of a task stands in its branch, for the daemon and Dispatch alike
// (packages/daemon/internal/plan.TaskSlug returns it): id where it is a task slug (isTaskSlug) that
// is not "t-" and 12 hex digits; else "t-" and the first 6 bytes of the SHA-256 of id in hex.
func TaskSlug(id string) string {
	digits, hashed := strings.CutPrefix(id, "t-")
	if isTaskSlug(id) && !(hashed && len(digits) == 12 && strings.Trim(digits, "0123456789abcdef") == "") {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "t-" + hex.EncodeToString(sum[:6])
}

// TaskBranch is the branch that the task id of issue gives in the plan of generation, as the daemon
// names it (packages/daemon/internal/taskbranch.Of returns it): legion/<issue>.<slug> (TaskSlug),
// with ".<generation>" after it from generation 2 on.
func TaskBranch(issue, id string, generation int64) string {
	branch := "legion/" + issue + "." + TaskSlug(id)
	if generation > 1 {
		branch += "." + strconv.FormatInt(generation, 10)
	}
	return branch
}

// IsIssueBranch reports whether branch is a branch of issue as the daemon reads one
// (packages/daemon/internal/claim.BranchTask, whose test in taskbranch pins the two as one):
// legion/<issue>, or legion/<issue>.<slug> where the slug is a task slug, with a later give
// (".2" on) or none.
func IsIssueBranch(issue, branch string) bool {
	name, ok := strings.CutPrefix(branch, "legion/"+issue)
	if !ok || name == "" {
		return ok
	}
	part, ok := strings.CutPrefix(name, ".")
	if !ok {
		return false
	}
	slug, give, given := strings.Cut(part, ".")
	return isTaskSlug(slug) && (!given || laterTaskGive.MatchString(give))
}

// IsTaskBranch reports whether branch can hold the work of the task id of issue: the issue's own
// branch legion/<issue>, or a branch of issue (IsIssueBranch) whose slug is the task's (TaskSlug) in
// any generation.
func IsTaskBranch(issue, id, branch string) bool {
	if branch == "legion/"+issue {
		return true
	}
	if !IsIssueBranch(issue, branch) {
		return false
	}
	slug, _, _ := strings.Cut(strings.TrimPrefix(branch, "legion/"+issue+"."), ".")
	return slug == TaskSlug(id)
}

// TaskBranchStart is one launch of a task of an issue, as the daemon names the task's branch at it
// (packages/daemon/internal/taskbranch.Choose): the task's key and plan, its id and its plan's
// generation at that launch, the place that the launch was confirmed on, whether that placement
// assigns a pull request, whose head branch the launch then works on, and whether the task pushes
// work (IsProducerTask), as the daemon names a branch only for such a task.
type TaskBranchStart struct {
	TaskKey     string
	Plan        string
	ID          string
	Generation  int64
	Place       string
	PullRequest bool
	Produces    bool
}

// TaskBranchOwner is a task of a plan: its key and the plan.
type TaskBranchOwner struct {
	TaskKey string
	Plan    string
}

// TaskBranches names the branch of each task of issue from its launches, in the order they
// started, as the daemon names it. A task that a launch was placed on a branch of the issue
// (IsIssueBranch) keeps that branch. Else the first launch of the task in its plan that pushes work
// on no assigned pull request gives it the branch of its id at that launch (TaskBranch), or the
// branch of its key where another task already holds that branch, as after a rename gave a new task
// the old task's id. So a rename, a later launch and a task added later move no task to another
// branch. A task that pushes no work, such as a tester, holds no branch but one it was placed on.
func TaskBranches(issue string, starts []TaskBranchStart) map[TaskBranchOwner]string {
	branches := make(map[TaskBranchOwner]string)
	held := make(map[string]string)
	hold := func(owner TaskBranchOwner, branch string) {
		branches[owner] = branch
		if _, taken := held[branch]; !taken {
			held[branch] = owner.TaskKey
		}
	}
	for _, start := range starts {
		owner := TaskBranchOwner{start.TaskKey, start.Plan}
		if _, named := branches[owner]; !named && IsIssueBranch(issue, start.Place) {
			hold(owner, start.Place)
		}
	}
	for _, start := range starts {
		owner := TaskBranchOwner{start.TaskKey, start.Plan}
		if _, named := branches[owner]; named || start.PullRequest || !start.Produces {
			continue
		}
		branch := TaskBranch(issue, start.ID, start.Generation)
		if holder, taken := held[branch]; taken && holder != start.TaskKey {
			branch = TaskBranch(issue, start.TaskKey, start.Generation)
		}
		hold(owner, branch)
	}
	return branches
}

// IsLegacyProducerLaunch reports whether an older daemon launched a built-in producer without a role type.
func IsLegacyProducerLaunch(role, roleType string) bool {
	return roleType == "" && IsProducerTask(role, "", nil)
}
