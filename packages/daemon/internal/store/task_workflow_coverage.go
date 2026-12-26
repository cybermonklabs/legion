package store

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/commitid"
)

type LegacyTaskAttestation struct {
	Generation int64  `json:"generation"`
	Task       string `json:"task"`
	Attester   string `json:"attester"`
	Position   int    `json:"position"`
	Entry      int64  `json:"entry"`
	SourceHead string `json:"source_head"`
}

type legacyReviewTask struct {
	ID         string   `json:"id"`
	Generation int64    `json:"generation"`
	Task       string   `json:"legacy_task"`
	BlockID    string   `json:"block_id"`
	Place      int      `json:"legacy_place"`
	Attests    []string `json:"attests"`
}

// StartedNoLaterThan compares the start times used by the retained input selector.
func (r LegacyTaskRun) StartedNoLaterThan(other LegacyTaskRun) bool {
	return r.StartedAt != nil && other.StartedAt != nil && !r.StartedAt.After(*other.StartedAt)
}

// HasAttestationInput identifies the positional input attempt, independently of the review checkout.
func (s LegacyTaskSource) HasAttestationInput(check, input LegacyTaskRun) bool {
	for _, a := range s.Attestations {
		if a.Generation == check.Generation && a.Task == input.Task && a.Attester == check.Task && a.Position == check.Place && a.Entry == check.Entry {
			return a.SourceHead != "" && a.SourceHead == cmp.Or(input.EndCommit, input.Record.EndCommit)
		}
	}
	return check.StartCommit != "" && check.StartCommit == cmp.Or(input.EndCommit, input.Record.EndCommit)
}

// RequireReviewInputCoverage uses the same equality and retained-join proof accepted by positional completion.
func (s LegacyTaskSource) RequireReviewInputCoverage(check, input LegacyTaskRun, head string) error {
	source := cmp.Or(input.EndCommit, input.Record.EndCommit)
	if commitid.Valid(source) && commitid.Valid(head) {
		if source == head || slices.ContainsFunc(s.Tasks, func(join LegacyTaskState) bool {
			return join.Task == check.Task && join.Generation == check.Generation && join.JoinedHead == head && join.JoinedInputs[input.Task] == source
		}) {
			return nil
		}
	}
	return fmt.Errorf("review head %s has no verified coverage of retained input %s at %s", head, input.Task, source)
}

func (s LegacyTaskSource) retainedReviewInputs(raw json.RawMessage, taskID string, check LegacyTaskRun, head string) ([]LegacyTaskRun, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var tasks []legacyReviewTask
	if err := json.Unmarshal(raw, &tasks); err != nil {
		return nil, fmt.Errorf("read retained review inputs: %w", err)
	}
	var generation int64
	for _, task := range tasks {
		generation = max(generation, task.Generation)
	}
	byID := make(map[string]legacyReviewTask)
	blocks := make(map[string]string)
	for _, task := range tasks {
		if task.Generation == generation {
			byID[task.ID] = task
			if task.BlockID != "" {
				blocks[task.Task] = task.BlockID
			}
		}
	}
	checkTask, found := byID[taskID]
	if !found {
		return nil, fmt.Errorf("review has no selected task %s in the retained graph", taskID)
	}
	var inputs []LegacyTaskRun
	for _, id := range checkTask.Attests {
		input, found := byID[id]
		if !found {
			return nil, fmt.Errorf("review head %s has no retained input task %s", head, id)
		}
		var best *LegacyTaskRun
		for i := range s.Runs {
			run := &s.Runs[i]
			if run.Generation != check.Generation || run.Kind != "step" || run.Starts < 1 || run.Place != input.Place ||
				run.Record.Result != "passed" || !run.StartedNoLaterThan(check) || !s.HasAttestationInput(check, *run) {
				continue
			}
			if block, retained := blocks[input.Task], s.retainedTaskBlock(*run); block != "" && retained != "" {
				if block != retained {
					continue
				}
			} else if input.Task != run.Task {
				continue
			}
			if best == nil || best.StartedNoLaterThan(*run) {
				best = run
			}
		}
		if best == nil {
			return nil, fmt.Errorf("review head %s has no exact retained completion for input %s", head, id)
		}
		if err := s.RequireReviewInputCoverage(check, *best, head); err != nil {
			return nil, err
		}
		inputs = append(inputs, *best)
	}
	return inputs, nil
}

// RequireRetainedReviewCoverage checks that the selected task's declared inputs still have their original attempts.
func (s LegacyTaskSource) RequireRetainedReviewCoverage(raw json.RawMessage, issue, taskID string,
	check LegacyTaskRun, head string, attested []string,
) error {
	normalized, err := s.WithEndedReports(issue)
	if err != nil {
		return err
	}
	s = normalized
	inputs, err := s.retainedReviewInputs(raw, taskID, check, head)
	if err != nil {
		return err
	}
	for _, input := range inputs {
		if id := input.ID(issue); !slices.Contains(attested, id) {
			return fmt.Errorf("review head %s has no imported attempt for retained input %s", head, id)
		}
	}
	for _, id := range attested {
		if err := s.RequireReviewAttemptCoverage(issue, id, check, head); err != nil {
			return err
		}
	}
	return nil
}

// RequireFrozenReviewCoverage checks the input attempts in the exact saved import.
func (s LegacyTaskSource) RequireFrozenReviewCoverage(raw, payload json.RawMessage, issue, attempt string, check LegacyTaskRun, head string) error {
	if len(payload) == 0 {
		return fmt.Errorf("review has no frozen import for attempt %s", attempt)
	}
	var frozen struct {
		Attempts []struct {
			ID     string `json:"id"`
			Task   string `json:"task"`
			Inputs []struct {
				Attempt string `json:"attempt"`
				Attests bool   `json:"attests"`
			} `json:"inputs"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(payload, &frozen); err != nil {
		return fmt.Errorf("read frozen review inputs: %w", err)
	}
	for _, run := range frozen.Attempts {
		if run.ID != attempt {
			continue
		}
		var attested []string
		for _, edge := range run.Inputs {
			if edge.Attests {
				attested = append(attested, edge.Attempt)
			}
		}
		return s.RequireRetainedReviewCoverage(raw, issue, run.Task, check, head, attested)
	}
	return fmt.Errorf("review has no original attempt %s in the frozen import", attempt)
}

// RequireReviewAttemptCoverage verifies a particular graph edge against its original positional input.
func (s LegacyTaskSource) RequireReviewAttemptCoverage(issue, attempt string, check LegacyTaskRun, head string) error {
	i := slices.IndexFunc(s.Runs, func(input LegacyTaskRun) bool { return input.ID(issue) == attempt })
	if i < 0 {
		return fmt.Errorf("review head %s has no exact retained input attempt %s", head, attempt)
	}
	input := s.Runs[i]
	if input.Generation != check.Generation || input.Kind != "step" || input.Starts < 1 || input.Record.Result != "passed" ||
		!input.StartedNoLaterThan(check) || !s.HasAttestationInput(check, input) {
		return fmt.Errorf("review head %s has no exact retained input attempt %s", head, attempt)
	}
	return s.RequireReviewInputCoverage(check, input, head)
}
