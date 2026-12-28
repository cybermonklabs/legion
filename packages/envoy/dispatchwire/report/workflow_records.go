package report

import "time"

// PlanTask describes a selected role task or a list of positional steps. A nil
// Needs or Attesters means the old plan did not state that list, not that it
// requires none. An explicitly empty list is a non-nil pointer to an empty slice.
type PlanTask struct {
	ID          string          `json:"id"`
	BlockID     string          `json:"block_id,omitempty"`
	Steps       []string        `json:"steps,omitempty"`
	Needs       *[]string       `json:"needs"`
	Attesters   *[]PlanAttester `json:"attesters"`
	Role        string          `json:"role,omitempty"`
	Type        string          `json:"type,omitempty"`
	Agent       string          `json:"agent,omitempty"`
	Model       string          `json:"model,omitempty"`
	Attests     []string        `json:"attests,omitempty"`
	Workspace   *string         `json:"workspace,omitempty" enum:"issue,worktree,pod"`
	Merges      *bool           `json:"merges,omitempty"`
	Repository  string          `json:"repository,omitempty"`
	PullRequest int             `json:"pull_request,omitempty"`
	FixesDefect string          `json:"fixes_defect,omitempty" format:"uuid"`
}

// AttemptPlanTask is the definition saved with an attempt. Unlike a selected
// plan answer, it omits needs and attesters that the saved plan did not state.
type AttemptPlanTask struct {
	ID          string          `json:"id"`
	BlockID     string          `json:"block_id,omitempty"`
	Steps       []string        `json:"steps,omitempty"`
	Needs       *[]string       `json:"needs,omitempty"`
	Attesters   *[]PlanAttester `json:"attesters,omitempty"`
	Role        string          `json:"role,omitempty"`
	Type        string          `json:"type,omitempty"`
	Agent       string          `json:"agent,omitempty"`
	Model       string          `json:"model,omitempty"`
	Attests     []string        `json:"attests,omitempty"`
	Workspace   *string         `json:"workspace,omitempty"`
	Merges      *bool           `json:"merges,omitempty"`
	Repository  string          `json:"repository,omitempty"`
	PullRequest int             `json:"pull_request,omitempty"`
	FixesDefect string          `json:"fixes_defect,omitempty"`
}

// PlanAttester identifies a positional attesting step, counted from one.
type PlanAttester struct {
	Task  string `json:"task"`
	Place int    `json:"place"`
}

// PlanRecord is the selected plan of an issue's run. ArtifactID and Version are
// nil for a run that uses the default plan rather than the owner's document.
type PlanRecord struct {
	ID         string     `json:"id"`
	Issue      string     `json:"issue"`
	Generation int64      `json:"generation"`
	Source     string     `json:"source" enum:"default,owner"`
	PlanGroup  string     `json:"plan_group,omitempty" enum:"owner,default,owner-alone"`
	ArtifactID *string    `json:"artifact_id"`
	Version    *int       `json:"version"`
	Tasks      []PlanTask `json:"tasks"`
}

// StepRecord is the existing positional step read. A workflow snapshot includes
// it only for a legacy attempt; task-form attempts hold their definition directly.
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
