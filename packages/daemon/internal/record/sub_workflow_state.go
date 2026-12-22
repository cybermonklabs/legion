package record

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/stateevent"
)

// SubWorkflowReadiness reads the readiness of the selected plan's owner-declared tasks, by
// task ID. Nil means the plan has no such declarations. The state read and its event use the
// same binding and merge checks.
func SubWorkflowReadiness(ctx context.Context, tx pgx.Tx, records Store, issue string, generation uint64) (map[string]stateevent.SubWorkflowState, error) {
	stored, err := records.Plan(ctx, tx, issue, generation)
	if err != nil || stored == nil {
		return nil, err
	}
	bindings, err := TaskBindings(ctx, tx, records, stored)
	if err != nil {
		return nil, err
	}
	var readiness map[string]stateevent.SubWorkflowState
	for i := range stored.Tasks {
		task := &stored.Tasks[i]
		if task.Owner == "" {
			continue
		}
		if readiness == nil {
			readiness = make(map[string]stateevent.SubWorkflowState)
		}
		state := stateevent.SubWorkflowState{
			Generation: stored.Version.Generation,
			BlockID:    task.BlockID,
			WorkReady:  TaskWorkReady(stored, task.Task, bindings),
		}
		binding := bindings[task.Task]
		if binding.Started && binding.ReportCurrent && !binding.View && len(binding.ReportedHeads) != 0 {
			state.Inclusion, err = recordedSubWorkflowInclusion(ctx, tx, records, binding)
			if err != nil {
				return nil, err
			}
		}
		readiness[task.Task] = state
	}
	return readiness, nil
}

func recordedSubWorkflowInclusion(ctx context.Context, tx pgx.Tx, records Store, binding SubWorkflow) (*stateevent.SubWorkflowInclusion, error) {
	child, err := records.Issue(ctx, tx, binding.Child)
	if err != nil || child == nil || child.Generation != binding.ReportedGeneration || child.Merge.Base == "" {
		return nil, err
	}
	inclusions, err := records.SubWorkflowMerges(ctx, tx, child.Key)
	if err != nil {
		return nil, err
	}
	merge := child.Merge
	for _, inclusion := range inclusions {
		if inclusion.Generation == child.Generation && len(inclusion.RequiredHeads) != 0 &&
			inclusion.Number == merge.Number && strings.EqualFold(inclusion.Repo, merge.Repo) {
			return &stateevent.SubWorkflowInclusion{
				Child: child.Key, Repo: inclusion.Repo, Number: inclusion.Number, Base: merge.Base, MergeCommit: inclusion.MergeCommit,
			}, nil
		}
	}
	return nil, nil
}

// QueueSubWorkflowState queues a replacement snapshot in the same transaction as the change
// to readiness, after the writes that settle it. The caller supplies the declaring issue's
// current generation, including when a change clears the last declaration. With publication
// off it reads and queues nothing.
func (s *Postgres) QueueSubWorkflowState(ctx context.Context, tx pgx.Tx, issue Issue, due time.Time) error {
	state := s.state.Load()
	if state == nil {
		return nil
	}
	readiness, err := SubWorkflowReadiness(ctx, tx, s, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	value, err := json.Marshal(readiness)
	if err != nil {
		return fmt.Errorf("encode sub-workflow readiness of %s: %w", issue.Key, err)
	}
	return s.queueStateChange(ctx, tx, state, issue.Project, issue.Key,
		[]StateFieldChange{{Field: StateFieldSubWorkflows, Old: stateevent.Null, New: value}}, due)
}
