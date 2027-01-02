package workflowstore

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// WithNativeEnds gives a step that no record of its own ends, and that runs on as a native attempt of
// the same id since a continued import brought it, the end of that attempt once it has one, and answers
// the ids of the steps that such an attempt carries on. The daemon writes the end of such a run to the
// attempt alone. The step keeps its place and its attempt number, and each fact that the attempt does
// not name.
func WithNativeEnds(steps []StepRead, native []model.StepRecord) ([]StepRead, map[string]bool) {
	attempts := make(map[string]model.StepRecord, len(native))
	for _, run := range native {
		attempts[run.ID] = run
	}
	joined, carried := slices.Clone(steps), map[string]bool{}
	for index := range joined {
		step := &joined[index]
		run, held := attempts[step.ID]
		if !held || step.ended() {
			continue
		}
		carried[step.ID] = true
		if run.EndedAt != nil || run.Result != "" {
			step.endAs(run)
		}
	}
	return joined, carried
}

func (step StepRead) ended() bool { return step.EndedAt != nil || step.Result != "" }

func (step *StepRead) endAs(run model.StepRecord) {
	step.EndedAt, step.Result = run.EndedAt, run.Result
	for _, fact := range []struct {
		held  *string
		named *string
	}{
		{&step.Agent, &run.Agent}, {&step.Session, &run.Session}, {&step.Model, &run.Model}, {&step.Report, run.Report},
		{&step.StartCommit, run.StartCommit}, {&step.EndCommit, run.EndCommit},
	} {
		if fact.named != nil && *fact.named != "" {
			*fact.held = *fact.named
		}
	}
	if run.Rating != nil && run.RatingReason != nil {
		step.Rating = &StepRating{Rating: *run.Rating, Reason: *run.RatingReason}
	}
	if run.Repo != nil && run.PullRequest != nil {
		step.PullRequest = &StepPullRequest{Repo: *run.Repo, Number: *run.PullRequest}
	}
}

// WithEnds is WithNativeEnds for the steps of the listed issues. It reads the native attempts of the
// steps alone that have no end.
func (read ListedNativeStepRead) WithEnds(ctx context.Context, q store.Queryer, runs map[string]IssueFirstRuns) error {
	type open struct {
		Issue string    `json:"issue"`
		Run   uuid.UUID `json:"run"`
	}
	var opens []open
	for issue, held := range runs {
		if len(read.generations[issue]) == 0 {
			continue
		}
		for _, step := range held.Steps {
			if run, err := uuid.Parse(step.ID); err == nil && !step.ended() {
				opens = append(opens, open{issue, run})
			}
		}
	}
	if len(opens) == 0 {
		return nil
	}
	native, _, err := read.picked(ctx, q, `
		select i.key as issue, k.id, k.started_at, bound.launch
		from jsonb_to_recordset($1::jsonb) b(issue text, run uuid)
		join issues i on i.key = b.issue
		join workflow_task_attempt_keys k on k.issue_key = i.key and k.id = b.run `+listedNativeStepLaunch+`
		where `+listedNativeStepVisible, opens)
	if err != nil {
		return err
	}
	for issue, workflow := range native {
		held := runs[issue]
		held.Steps, _ = WithNativeEnds(held.Steps, listedNativeStepRecords(workflow.Attempts, nil))
		runs[issue] = held
	}
	return nil
}
