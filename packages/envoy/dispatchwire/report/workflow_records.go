package report

import (
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// PlanTask describes a selected role task or a list of positional steps. A nil
// Needs or Attesters means the old plan did not state that list, not that it
// requires none. An explicitly empty list is a non-nil pointer to an empty slice.
type PlanTask struct {
	ID               string                 `json:"id"`
	BlockID          string                 `json:"block_id,omitempty"`
	Steps            []string               `json:"steps,omitempty"`
	Needs            *[]string              `json:"needs"`
	Attesters        *[]PlanAttester        `json:"attesters"`
	Role             string                 `json:"role,omitempty"`
	Type             string                 `json:"type,omitempty"`
	Agent            string                 `json:"agent,omitempty"`
	Model            string                 `json:"model,omitempty"`
	Attests          []string               `json:"attests,omitempty"`
	Workspace        *string                `json:"workspace,omitempty" enum:"issue,worktree,pod"`
	Merges           *bool                  `json:"merges,omitempty"`
	MergeOf          string                 `json:"merge_of,omitempty"`
	Check            *PlanCheck             `json:"check,omitempty"`
	Repository       string                 `json:"repository,omitempty"`
	PullRequest      int                    `json:"pull_request,omitempty"`
	ChildIssue       string                 `json:"child_issue,omitempty"`
	QualifiedNeeds   []TaskNeed             `json:"qualified_needs,omitempty"`
	DependencyInputs []TaskDependencyResult `json:"dependency_inputs,omitempty"`
	FixesDefect      string                 `json:"fixes_defect,omitempty" format:"uuid"`

	Text       string           `json:"text,omitempty"`
	Guidance   PlanTaskGuidance `json:"guidance"`
	RolePrompt *string          `json:"role_prompt" nullable:"true"`
}

// PlanTaskGuidance is the skills and docs text a plan gives one task.
type PlanTaskGuidance struct {
	Skills string `json:"skills"`
	Docs   string `json:"docs"`
}

// TaskNeed names the original task occurrence, or the issue's delivery when TaskKey is empty.
type TaskNeed struct {
	Reference string `json:"reference"`
	Issue     string `json:"issue"`
	TaskKey   string `json:"task_key,omitempty"`
}

// TaskDependencyResult is the exact Dispatch evidence used to grant an attempt.
type TaskDependencyResult struct {
	Issue        string `json:"issue"`
	TaskKey      string `json:"task_key,omitempty"`
	Attempt      string `json:"attempt,omitempty"`
	Repository   string `json:"repository,omitempty"`
	Revision     string `json:"revision,omitempty"`
	Evidence     string `json:"evidence,omitempty"`
	RepositoryID int64  `json:"repository_id,omitempty"`
	PullRequest  int    `json:"pull_request,omitempty"`
	PullID       int64  `json:"pull_id,omitempty"`
}

// DependencyCheckoutRevision returns the one valid, nonzero revision named
// by inputs in repository, or an empty string if none agree on one.
func DependencyCheckoutRevision(inputs []TaskDependencyResult, repository string) string {
	var revision string
	for i := range inputs {
		input := &inputs[i]
		if !strings.EqualFold(input.Repository, repository) || !contracts.ValidCommitID(input.Revision) || contracts.ZeroCommitID(input.Revision) {
			continue
		}
		if revision != "" && revision != input.Revision {
			return ""
		}
		revision = input.Revision
	}
	return revision
}

// CheckDelivery finds the protected delivery bound to an authored check attempt.
func CheckDelivery(inputs []TaskDependencyResult) *TaskDependencyResult {
	for i := range inputs {
		if inputs[i].PullID > 0 {
			return &inputs[i]
		}
	}
	return nil
}

// PlanCheck identifies an approved Verification check and its named delivery task.
type PlanCheck struct {
	Reference       string `json:"reference"`
	Issue           string `json:"issue"`
	Artifact        string `json:"artifact"`
	Block           string `json:"block"`
	ApprovedVersion int    `json:"approved_version"`
	BlockVersion    int    `json:"block_version"`
	Words           string `json:"words"`
	Repository      string `json:"repository,omitempty"`
	Merger          string `json:"merger"`
}

// AttemptPlanTask is the definition saved with an attempt. Unlike a selected
// plan answer, it omits needs and attesters that the saved plan did not state.
// SlotKey, when set, is the custody key the task keeps from an earlier plan
// version. The plan stores it beside its tasks; it is never part of this JSON.
type AttemptPlanTask struct {
	ID               string                 `json:"id"`
	BlockID          string                 `json:"block_id,omitempty"`
	Steps            []string               `json:"steps,omitempty"`
	Needs            *[]string              `json:"needs,omitempty"`
	Attesters        *[]PlanAttester        `json:"attesters,omitempty"`
	Role             string                 `json:"role,omitempty"`
	Type             string                 `json:"type,omitempty"`
	Agent            string                 `json:"agent,omitempty"`
	Model            string                 `json:"model,omitempty"`
	Attests          []string               `json:"attests,omitempty"`
	Workspace        *string                `json:"workspace,omitempty" enum:"issue,worktree,pod"`
	Merges           *bool                  `json:"merges,omitempty"`
	MergeOf          string                 `json:"merge_of,omitempty"`
	Check            *PlanCheck             `json:"check,omitempty"`
	Repository       string                 `json:"repository,omitempty"`
	PullRequest      int                    `json:"pull_request,omitempty"`
	ChildIssue       string                 `json:"child_issue,omitempty"`
	QualifiedNeeds   []TaskNeed             `json:"qualified_needs,omitempty"`
	DependencyInputs []TaskDependencyResult `json:"dependency_inputs,omitempty"`
	FixesDefect      string                 `json:"fixes_defect,omitempty"`

	Text       string           `json:"text,omitempty"`
	Guidance   PlanTaskGuidance `json:"guidance"`
	RolePrompt *string          `json:"role_prompt" nullable:"true"`

	SlotKey string `json:"-"`
}

// PlanAttester identifies a positional attesting step, counted from one.
type PlanAttester struct {
	Task  string `json:"task"`
	Place int    `json:"place"`
}

// PlanRecord is the selected plan of an issue's run. ArtifactID and Version are
// nil for a run that uses the default plan rather than the owner's document.
type PlanRecord struct {
	ID                  string               `json:"id"`
	Issue               string               `json:"issue"`
	Generation          int64                `json:"generation"`
	Source              string               `json:"source" enum:"default,owner"`
	PlanGroup           string               `json:"plan_group,omitempty" enum:"owner,default,owner-alone"`
	MergeMode           string               `json:"merge_mode,omitempty" enum:"explicit"`
	ArtifactID          *string              `json:"artifact_id"`
	Version             *int                 `json:"version"`
	TextEditBaseVersion *int                 `json:"text_edit_base_version,omitempty"`
	Tasks               []PlanTask           `json:"tasks"`
	Attempts            []PlanAttemptSummary `json:"attempts,omitempty"`
}

// PlanAttemptSummary names the attempt of one plan task and whether it is running or waiting.
type PlanAttemptSummary struct {
	Task    string `json:"task"`
	TaskKey string `json:"task_key"`
	Attempt string `json:"attempt"`
	State   string `json:"state" enum:"running,waiting"`
}

// StepRecord describes a positional step or a confirmed native task attempt.
// Native workflow snapshots keep the attempt's full task definition beside it.
type StepRecord struct {
	PlanDocument *StepPlanDocument `json:"plan_document"`
	ID           string            `json:"id"`
	Issue        string            `json:"issue"`
	Task         string            `json:"task"`
	Step         int               `json:"step"`
	Kind         string            `json:"kind" enum:"step,retro,merge"`
	Role         string            `json:"role"`
	Type         string            `json:"type"`
	Agent        string            `json:"agent"`
	Session      string            `json:"session"`
	Model        string            `json:"model"`
	SetModel     string            `json:"set_model"`
	Answers      []StepAnswer      `json:"answers"`
	Profile      *string           `json:"profile"`
	Generation   int64             `json:"generation"`
	Attempt      int               `json:"attempt"`
	StartedAt    *time.Time        `json:"started_at"`
	EndedAt      *time.Time        `json:"ended_at"`
	Result       string            `json:"result" enum:",passed,failed,stopped"`
	ReturnedTo   *int              `json:"returned_to"`
	Report       *string           `json:"report"`
	Rating       *int              `json:"rating"`
	RatingReason *string           `json:"rating_reason"`
	Experiment   *string           `json:"experiment"`
	Variant      *string           `json:"variant"`
	StartCommit  *string           `json:"start_commit"`
	EndCommit    *string           `json:"end_commit"`
	FixCheck     *string           `json:"fix_check"`
	Repo         *string           `json:"repo"`
	PullRequest  *int              `json:"pull_request"`
}

// StepAnswer names the model that answered and its count of calls during the step.
type StepAnswer struct {
	Model string `json:"model"`
	Calls int64  `json:"calls"`
}

// StepPlanDocument identifies the document and version used by a legacy step.
type StepPlanDocument struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}
