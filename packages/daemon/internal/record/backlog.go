<<<<<<< A
=======
package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// BacklogStatus is the Dispatch status that pauses an issue (R36): an issue in the workflow moved
// to it keeps its generation, plan, tasks, steps and claims, its work is saved to origin, and a
// todo brings it back at the same place once admission gives it a slot.
const BacklogStatus = "backlog"

// BacklogPause is an issue's pause by a move to backlog (Issue.Backlog). At is the move. SavedAt
// is when every working copy's unsaved work was on origin and its claims were stopped; nil while
// the save has still to succeed. ReleasedAt is when the close of its pod found nothing unsaved
// and gave its slot back; nil until then, during which the issue keeps its slot
// (Issue.PauseHoldsSlot, SlotRule.KeepsSlot). SaveFailure is why the pause's work is not yet safe
// on origin: the last save failed, or the pod holds work made after the save; "" before either and
// once the pod is gone. SavedHeads are the working-copy commits the save pushed, which origin then
// holds, so the last read of the pod leaves them out.
type BacklogPause struct {
	At          time.Time
	SavedAt     *time.Time
	ReleasedAt  *time.Time
	SaveFailure string
	SavedHeads  []string
}

// SavingForBacklog is whether a move to backlog paused issue and its save has still to succeed.
func (i Issue) SavingForBacklog() bool {
	return i.Backlog != nil && i.Backlog.SavedAt == nil
}

// PauseHoldsSlot is whether a move to backlog paused issue and its admission slot is still its
// own: until the close of its pod finds nothing unsaved, its work may not be safe (R36).
func (i Issue) PauseHoldsSlot() bool {
	return i.Backlog != nil && i.Backlog.ReleasedAt == nil
}

// StoppedForBacklog is whether a move to backlog paused issue and its save succeeded: its agents
// stand stopped with their sessions kept until admission brings it back.
func (i Issue) StoppedForBacklog() bool {
	return i.Backlog != nil && i.Backlog.SavedAt != nil
}

<<<<<<< A
// ReturnsFromBacklog is whether a person brought a pause back into the workflow: the issue stands
// in the line (Waiting, LineReturnedFromBacklog), and its promotion starts its claims where they
// stopped, on the slot admission gives it. A root whose legion label is off (LabelOff) comes back
// only once the label is back on it, and an issue below one that stops it (AncestorStopped) only
// once that issue is back in the workflow with its label.
=======
// ReturnsFromBacklog is whether a todo brought a saved pause back into the workflow: the issue
// stands in the line (Waiting, LineReturnedFromBacklog), and its promotion starts its claims where
// they stopped, at once on the slot it still holds, or on the slot admission gives it.
>>>>>>> A-target
func (i Issue) ReturnsFromBacklog() bool {
	return i.returnsOfItsOwn() && !i.AncestorStopped
}

// StopsBelow is whether issue stops the work at and below it (rule 2 of INFRA-6532's tree model,
// its blocksB, over an issue the daemon records, which is of a project it runs): its status holds
// work — out of the workflow, done excepted, since a closed issue stops nothing below it — or it is
// a root whose legion label is off (LabelOff). The store reads the same rule over an issue's
// recorded ancestors in SQL (ancestorStoppedColumn); ChainStops reads it over the chain Dispatch
// shows, recorded or not.
func (i Issue) StopsBelow() bool {
	return HoldStatus(i.Status) || i.LabelOff()
}

// HoldStatus says whether status holds the work at and below its issue: a status out of the
// workflow (OutOfWorkflowStatuses) other than done.
func HoldStatus(status string) bool {
	return OutOfWorkflow(status) && status != DoneStatus
}

// AncestorState is one issue above an issue as Dispatch shows it (its issue payload's
// ancestor_states): its key and project, whether its status holds work (HoldStatus), and whether it
// carries the legion label as Dispatch reads it, on itself or on an issue of its own project above
// it with no issue of another project between.
type AncestorState struct {
	Key      string `json:"key"`
	Project  string `json:"project"`
	Held     bool   `json:"held"`
	Labelled bool   `json:"labelled"`
}

// ChainStops is rule 2 of INFRA-6532's tree model over chain, an issue's ancestors as Dispatch
// shows them (Cores/Tree/Model.lean's blocksB on each): an ancestor stops the work below it when
// it is held, in any project, or when runs says the deployment runs its project and it carries no
// legion label. An ancestor of a project the deployment does not run is never read for its label,
// so a root under another project's unlabelled epic runs, and a closed ancestor stops nothing.
func ChainStops(chain []AncestorState, runs func(project string) bool) bool {
	return slices.ContainsFunc(chain, func(above AncestorState) bool {
		return above.Held || (runs(above.Project) && !above.Labelled)
	})
}

// returnsOfItsOwn is whether issue's saved pause comes back by its own status and label, whatever
// stands above it.
func (i Issue) returnsOfItsOwn() bool {
	return i.StoppedForBacklog() && InWorkflow(i) && !i.LabelOff()
}

// LabelOff is whether issue is a root whose legion label is off (HandedOver): nothing hands it to
// Legion, so the daemon runs nothing of it, and taking the label off a root whose run started
// pauses it as a move to backlog does (workflow's labelMove).
func (i Issue) LabelOff() bool {
	return claim.IsTreeRoot(i.Key, i.Tree) && !i.HandedOver
}

func backlogPauseOf(at, savedAt, releasedAt *time.Time, failure string, heads []string) *BacklogPause {
	if at == nil {
		return nil
	}
	pause := &BacklogPause{At: at.UTC(), SaveFailure: failure, SavedHeads: heads}
	if savedAt != nil {
		utc := savedAt.UTC()
		pause.SavedAt = &utc
	}
	if releasedAt != nil {
		utc := releasedAt.UTC()
		pause.ReleasedAt = &utc
	}
	return pause
}

func (s *Postgres) PauseForBacklog(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	tag, err := tx.Exec(ctx, `update issues set backlog_paused_at = $2, backlog_saved_at = null, backlog_released_at = null,
			backlog_save_failure = '', backlog_saved_heads = '{}'
		where key = $1`, issue, at.UTC())
	if err != nil {
		return fmt.Errorf("pause %s for backlog: %w", issue, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("pause %s for backlog: issue not found", issue)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) BacklogSaved(ctx context.Context, tx pgx.Tx, issue string, generation uint64, heads []string, at time.Time) error {
	tag, err := tx.Exec(ctx, `update issues set backlog_saved_at = $2, backlog_save_failure = '', backlog_saved_heads = $3,
			saved_work_generation = case when cardinality($3::text[]) > 0 then $4 else saved_work_generation end
		where key = $1 and backlog_paused_at is not null`, issue, at.UTC(), append([]string{}, heads...), int64(generation))
	if err != nil {
		return fmt.Errorf("record the backlog save of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) BacklogSaveFailed(ctx context.Context, tx pgx.Tx, issue, failure string) (bool, error) {
	var before string
	err := tx.QueryRow(ctx, `select backlog_save_failure from issues
		where key = $1 and backlog_paused_at is not null for update`, issue).Scan(&before)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("record the failed backlog save of %s: %w", issue, err)
	}
	tag, err := tx.Exec(ctx, `update issues set backlog_save_failure = $2 where key = $1`, issue, failure)
	if err != nil {
		return false, fmt.Errorf("record the failed backlog save of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return before == "", nil
}

func (s *Postgres) BacklogReleased(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	tag, err := tx.Exec(ctx, `update issues set backlog_released_at = $2, backlog_save_failure = ''
		where key = $1 and backlog_saved_at is not null and backlog_released_at is null`, issue, at.UTC())
	if err != nil {
		return fmt.Errorf("record the release of the backlog pause of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) EndBacklogPause(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `update issues set backlog_paused_at = null, backlog_saved_at = null, backlog_released_at = null,
			backlog_save_failure = '', backlog_saved_heads = '{}'
		where key = $1 and backlog_paused_at is not null`, issue)
	if err != nil {
		return fmt.Errorf("end the backlog pause of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) PutChainStopped(ctx context.Context, tx pgx.Tx, issue string, stopped bool) error {
	tag, err := tx.Exec(ctx, `update issues set chain_stopped = $2 where key = $1 and chain_stopped is distinct from $2`, issue, stopped)
	if err != nil {
		return fmt.Errorf("record whether the chain above %s stops it: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
>>>>>>> A-target
