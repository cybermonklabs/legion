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

type LegacyTaskState struct {
	Task         string            `json:"task"`
	Generation   int64             `json:"generation"`
	JoinedHead   string            `json:"joined_head"`
	JoinedInputs map[string]string `json:"joined_inputs"`
	JoinReported []int             `json:"join_reported"`
	JoinReturnTo int               `json:"join_return_to"`
}

type legacyReviewTask struct {
	ID         string   `json:"id"`
	Generation int64    `json:"generation"`
	Task       string   `json:"legacy_task"`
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

// RequireRetainedReviewCoverage checks all declared attesting edges without changing their input attempts.
func (s LegacyTaskSource) RequireRetainedReviewCoverage(raw json.RawMessage, check LegacyTaskRun, head string) error {
	if len(raw) == 0 {
		return nil
	}
	var tasks []legacyReviewTask
	if err := json.Unmarshal(raw, &tasks); err != nil {
		return fmt.Errorf("read retained review inputs: %w", err)
	}
	byID := make(map[string]legacyReviewTask)
	var generation int64
	for _, task := range tasks {
		generation = max(generation, task.Generation)
	}
	var checkTask legacyReviewTask
	for _, task := range tasks {
		if task.Generation != generation {
			continue
		}
		byID[task.ID] = task
		if task.Task == check.Task && task.Place == check.Place {
			checkTask = task
		}
	}
	for _, id := range checkTask.Attests {
		input, found := byID[id]
		if !found {
			return fmt.Errorf("review head %s has no retained input task %s", head, id)
		}
		var best *LegacyTaskRun
		for i := range s.Runs {
			run := &s.Runs[i]
			if run.Generation != check.Generation || run.Kind != "step" || run.Starts < 1 || run.Task != input.Task || run.Place != input.Place ||
				run.Record.Result != "passed" || !run.StartedNoLaterThan(check) || !s.HasAttestationInput(check, *run) {
				continue
			}
			if best == nil || best.StartedNoLaterThan(*run) {
				best = run
			}
		}
		if best == nil {
			return fmt.Errorf("review head %s has no exact retained completion for input %s", head, id)
		}
		if err := s.RequireReviewInputCoverage(check, *best, head); err != nil {
			return err
		}
	}
	return nil
}

// RequireFrozenReviewCoverage checks the input attempts in the exact saved import.
func (s LegacyTaskSource) RequireFrozenReviewCoverage(payload json.RawMessage, issue, attempt string, check LegacyTaskRun, head string) error {
	if len(payload) == 0 {
		return nil
	}
	var frozen struct {
		Attempts []struct {
			ID     string `json:"id"`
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
		for _, edge := range run.Inputs {
			if edge.Attests {
				if err := s.RequireReviewAttemptCoverage(issue, edge.Attempt, check, head); err != nil {
					return err
				}
			}
		}
		return nil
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
