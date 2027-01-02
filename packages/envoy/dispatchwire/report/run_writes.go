package report

import "time"

// StepIdentity names a run of a task's step. A write that makes the run names each member; a later
// write may leave one out.
type StepIdentity struct {
	Task       *string `json:"task,omitempty" nullable:"true"`
	Step       *int    `json:"step,omitempty" nullable:"true"`
	Kind       *string `json:"kind,omitempty" nullable:"true" enum:"step,retro,merge"`
	Role       *string `json:"role,omitempty" nullable:"true"`
	Type       *string `json:"type,omitempty" nullable:"true"`
	Agent      *string `json:"agent,omitempty" nullable:"true"`
	Generation *int64  `json:"generation,omitempty" nullable:"true"`
}

// StepRun is what a write states of a run. A nil member leaves what Dispatch holds.
type StepRun struct {
	StepIdentity
	Session     *string            `json:"session,omitempty" nullable:"true"`
	Model       *string            `json:"model,omitempty" nullable:"true"`
	SetModel    *string            `json:"set_model,omitempty" nullable:"true"`
	Profile     *string            `json:"profile,omitempty" nullable:"true"`
	Answers     *[]StepAnswerInput `json:"answers,omitempty" nullable:"true"`
	StartedAt   *time.Time         `json:"started_at,omitempty" nullable:"true"`
	EndedAt     *time.Time         `json:"ended_at,omitempty" nullable:"true"`
	Result      *string            `json:"result,omitempty" nullable:"true" enum:"passed,failed,stopped"`
	ReturnedTo  *int               `json:"returned_to,omitempty" nullable:"true"`
	Report      *string            `json:"report,omitempty" nullable:"true"`
	Repo        *string            `json:"repo,omitempty" nullable:"true"`
	PullRequest *int               `json:"pull_request,omitempty" nullable:"true"`
}

// StepAnswerInput names a model that answered and its count of calls during the run.
type StepAnswerInput struct {
	Model string `json:"model" required:"true"`
	Calls int64  `json:"calls" required:"true"`
}

// StepWrite is the body of a run's own write, without the member actor, which names its writer.
type StepWrite struct {
	StepRun
	EndCommit    *string `json:"end_commit,omitempty" nullable:"true"`
	StartOrdinal *int64  `json:"start_ordinal,omitempty" nullable:"true" minimum:"1"`
}

// StepRatingWrite is a retro's rating of the plan, without the member actor, which names its writer.
type StepRatingWrite struct {
	StepRun
	Rating       *int    `json:"rating" required:"true"`
	RatingReason *string `json:"rating_reason" required:"true"`
}

// StepExperimentWrite is the experiment and the variant of a run's issue, without the member actor,
// which names its writer.
type StepExperimentWrite struct {
	StepRun
	Experiment *string `json:"experiment" required:"true"`
	Variant    *string `json:"variant" required:"true"`
}

// StepCommitsWrite is the commits that a run started and ended on, without the member actor, which
// names its writer.
type StepCommitsWrite struct {
	StepIdentity
	StartCommit *string `json:"start_commit,omitempty" nullable:"true"`
	EndCommit   *string `json:"end_commit,omitempty" nullable:"true"`
	FixCheck    *string `json:"fix_check,omitempty" nullable:"true"`
}

// AttestationWrite is what an attesting step read of a task, without the member actor, which names
// its writer.
type AttestationWrite struct {
	TaskBlockID     string  `json:"task_block_id,omitempty"`
	AttesterBlockID string  `json:"attester_block_id,omitempty"`
	Step            *string `json:"step" required:"true"`
	Entry           *int64  `json:"entry" required:"true"`
	Attempt         *int64  `json:"attempt" required:"true"`
	SourceHead      *string `json:"source_head" required:"true"`
	ReadHead        *string `json:"read_head" required:"true"`
	Verdict         *string `json:"verdict" enum:"pass,fail,read" required:"true"`
	Report          *string `json:"report,omitempty" nullable:"true"`
}

// PlanWrite selects the plan of an issue's run, without the member actor, which names its writer.
// With TasksFromDocument, Dispatch reads the tasks from the document version, and Tasks is null.
type PlanWrite struct {
	Generation        *int64                 `json:"generation" required:"true"`
	Source            *string                `json:"source" enum:"default,owner" required:"true"`
	ArtifactID        *string                `json:"artifact_id,omitempty" nullable:"true"`
	Version           *int                   `json:"version,omitempty" nullable:"true"`
	PreviousVersion   *int                   `json:"previous_version,omitempty"`
	PassesOverVersion *int                   `json:"passes_over_version,omitempty"`
	Tasks             []PlanTaskInput        `json:"tasks" required:"true"`
	TasksFromDocument bool                   `json:"tasks_from_document,omitempty"`
	Archives          []TaskArchive          `json:"archives,omitempty"`
	PlanGroup         string                 `json:"plan_group,omitempty" enum:"owner,default,owner-alone"`
	Cancellations     []PlanTaskCancellation `json:"cancellations,omitempty"`
	Transfers         []PlanTaskTransfer     `json:"transfers,omitempty"`
	PlanAttempt       string                 `json:"plan_attempt,omitempty"`
	ArchitectSession  string                 `json:"architect_session,omitempty"`
}

// PlanSelection is PlanWrite with the id of the plan, for the address that holds the issue alone.
type PlanSelection struct {
	ID    string      `json:"id,omitempty" doc:"The plan's UUID. A repeat names it again."`
	Actor *PlanWriter `json:"actor,omitempty" doc:"Who writes the plan. A credential that proves its session needs no name here."`
	PlanWrite
}

// PlanWriter names the session that writes a plan, for a credential that proves none.
type PlanWriter struct {
	Kind string `json:"kind,omitempty"`
	ID   string `json:"id,omitempty"`
}

// PlanTaskInput is a task of a plan that a write selects. A nil Needs or Attesters means that the
// plan did not state that list.
type PlanTaskInput struct {
	ID          string          `json:"id" required:"true"`
	BlockID     string          `json:"block_id,omitempty"`
	Steps       []string        `json:"steps,omitempty"`
	Needs       *[]string       `json:"needs,omitempty" nullable:"true"`
	Attesters   *[]PlanAttester `json:"attesters,omitempty" nullable:"true"`
	Role        string          `json:"role,omitempty"`
	Type        string          `json:"type,omitempty"`
	Agent       string          `json:"agent,omitempty"`
	Model       string          `json:"model,omitempty"`
	Attests     []string        `json:"attests,omitempty"`
	Workspace   *string         `json:"workspace,omitempty" enum:"issue,worktree,pod"`
	Merges      *bool           `json:"merges,omitempty"`
	Repository  string          `json:"repository,omitempty"`
	PullRequest int             `json:"pull_request,omitempty"`
	ChildIssue  string          `json:"child_issue,omitempty"`
	FixesDefect string          `json:"fixes_defect,omitempty" format:"uuid"`
}

// PlanTaskCancellation ends a task of the plan with a reason.
type PlanTaskCancellation struct {
	Task   string `json:"task" required:"true"`
	Reason string `json:"reason" required:"true"`
}

// PlanTaskTransfer moves a selected task to a new binding in the same issue.
type PlanTaskTransfer struct {
	Task    string `json:"task" required:"true"`
	Binding string `json:"binding" required:"true"`
}
