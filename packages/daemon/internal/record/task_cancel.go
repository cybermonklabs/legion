package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// TaskDisposition is the disposition of a task the workflow core cancelled (its cancel_task, R16's
// cancellation, design row 1 of INFRA-3570): the repository (owner/name) the task's pushed head is
// kept in, that head, the archival tag that keeps it there (ArchivalTag of WorkID and Head), the
// reason, which is the defect's text the core cancelled the task for, and when the cancellation
// committed. It is keyed by the original task, its issue, generation and id, and kept in
// task_dispositions (store migration 20261215212918_task_cancellations), which no deletion of a
// plan or a task removes: it is the record of a tag Legion keeps on GitHub and neither rewrites nor
// deletes (R16).
type TaskDisposition struct {
	Issue      string
	Generation uint64
	Task       string
	// WorkID is the task's opaque work id, the one the archival tag's namespace takes in place of
	// the issue key, which may be private (R16): a random (version 4) uuid the cancel_task carrier
	// mints where the task holds none (Store.CancelWorkID).
	WorkID      string
	Repository  string
	Head        string
	Tag         string
	Reason      string
	CancelledAt time.Time
}

// archivalTagPrefix is the namespace of every archival tag (R16).
const archivalTagPrefix = "refs/tags/legion-cancelled/"

// ArchivalTag is the lightweight tag that keeps head, a cancelled task's head, under workID, the
// task's opaque work id: refs/tags/legion-cancelled/<work id>/<head> (R16). The daemon pushes it
// before the cancellation commits, and a tag of that name at another commit is refused, never
// overwritten.
func ArchivalTag(workID, head string) string {
	return archivalTagPrefix + workID + "/" + head
}

// ValidWorkID says whether workID is a work id a cancellation takes: a random (version 4) uuid of
// RFC 4122 in its canonical lower-case spelling, the spelling its archival tag names. An issue key
// is none, so no private key reaches a tag's name.
func ValidWorkID(workID string) bool {
	parsed, err := uuid.Parse(workID)
	return err == nil && parsed.Version() == 4 && parsed.Variant() == uuid.RFC4122 && parsed.String() == workID
}

// NewWorkID is a new opaque work id for a task that holds none (Store.CancelWorkID): a random
// (version 4) uuid, which ValidWorkID takes.
func NewWorkID() string {
	return uuid.NewString()
}

// validCancellation refuses a cancellation, a task_cancel row's or its commit's, that names no
// task, no work id a cancellation takes (ValidWorkID), no repository as owner/name, no head as
// GitHub spells one (reviewround.IsHead) or no reason.
func validCancellation(task, workID, repository, head, reason string) error {
	switch {
	case task == "":
		return errors.New("a cancellation names the task it cancels")
	case !ValidWorkID(workID):
		return fmt.Errorf("a cancellation names its task's opaque work id, a random uuid; %q is none", workID)
	case !reviewround.IsHead(head):
		return fmt.Errorf("a cancellation names the head it keeps as a full commit id; %q is none", head)
	case strings.TrimSpace(reason) == "":
		return errors.New("a cancellation names its reason, the defect's text")
	}
	if _, err := ghrepo.Parse("the repository of a cancellation", repository); err != nil {
		return err
	}
	return nil
}

// cancellableStates is each state the commit of a cancellation takes a task out of: running and
// passed, the two states of a task the core's head_failed cancels, and held, which a failed claim
// can write on such a task before the commit. A task in any other state moved on after the core's
// step: it is done, left, stopped, waiting again under a later version, or cancelled already.
var cancellableStates = []TaskState{TaskRunning, TaskPassed, TaskHeld}

// CancelTask commits the cancellation d in tx (R16, INFRA-3570): it writes d, the task's disposition,
// and the task cancelled at the place it stands, its hold and its stop's reason ended, its passed
// head, joined head and joined inputs cleared, and its step's wait ended with what its start kept for
// after that wait and the core's mark of that wait, as the core's step left the task. It answers
// whether it cancelled the task. A task that is not running, passed or held (cancellableStates) is
// left as it stands and nothing is written: one done or left, or stopped, or cancelled already, a
// second cancellation at another head among them, whose first disposition stands. A cancellation that
// names no archival tag of its own work id and head, or that validCancellation refuses, and a task
// the plan does not hold, are refused, naming it. The daemon calls it only once the tag reaches the
// head on the repository, so the record holds no cancellation without its tag.
func (s *Postgres) CancelTask(ctx context.Context, tx pgx.Tx, d TaskDisposition) (bool, error) {
	describe := fmt.Sprintf("cancel task %s of %s at generation %d", d.Task, d.Issue, d.Generation)
	if err := validCancellation(d.Task, d.WorkID, d.Repository, d.Head, d.Reason); err != nil {
		return false, fmt.Errorf("%s: %w", describe, err)
	}
	if want := ArchivalTag(d.WorkID, d.Head); d.Tag != want {
		return false, fmt.Errorf("%s: its disposition names the tag %q, not its archival tag %q", describe, d.Tag, want)
	}
	var state TaskState
	err := tx.QueryRow(ctx, `select state from plan_tasks where issue = $1 and generation = $2 and task = $3 for update`,
		d.Issue, int64(d.Generation), d.Task).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("%s: the plan holds no such task", describe)
	}
	if err != nil {
		return false, fmt.Errorf("%s: %w", describe, err)
	}
	if !slices.Contains(cancellableStates, state) {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `insert into task_dispositions (issue, generation, task, work_id, repository, head, tag, reason, cancelled_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, d.Issue, int64(d.Generation), d.Task, d.WorkID, d.Repository, d.Head, d.Tag,
		d.Reason, d.CancelledAt); err != nil {
		return false, fmt.Errorf("%s: write its disposition: %w", describe, err)
	}
	if _, err := tx.Exec(ctx, `update plan_tasks set state = 'cancelled', stopped_reason = '', hold_reason = '', hold_origin_unknown = false,
		passed_head = '', joined_head = '', joined_inputs = '{}', agent_wait_effect = 0, `+endsStepWait+`
		where issue = $1 and generation = $2 and task = $3`, d.Issue, int64(d.Generation), d.Task); err != nil {
		return false, fmt.Errorf("%s: %w", describe, err)
	}
	noteRecordWrite(ctx)
	// The issue is named as written, so the settle of the commit's transaction settles it: the
	// cancelled task stands in no step, its run ends there, and a next change can start then
	// (INFRA-3570 R16, R22).
	noteIssueWrite(ctx, d.Issue)
	return true, nil
}

// TaskDisposition is the disposition of task of issue at generation that a cancellation committed
// (CancelTask), nil for a task with none.
func (s *Postgres) TaskDisposition(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (*TaskDisposition, error) {
	d := TaskDisposition{Issue: issue, Generation: generation, Task: task}
	err := tx.QueryRow(ctx, `select work_id, repository, head, tag, reason, cancelled_at from task_dispositions
		where issue = $1 and generation = $2 and task = $3`, issue, int64(generation), task).
		Scan(&d.WorkID, &d.Repository, &d.Head, &d.Tag, &d.Reason, &d.CancelledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the disposition of task %s of %s at generation %d: %w", task, issue, generation, err)
	}
	d.CancelledAt = d.CancelledAt.UTC()
	return &d, nil
}

// CancelWorkID is the work id a cancellation of task of issue at generation holds already, which the
// cancel_task carrier reads before it mints one, so the task keeps one work id however often the
// core cancels it: the id of a task_cancel row still queued for the task, else the id the task's
// disposition holds (CancelTask), else "". queued says a row still queued for the task keeps head,
// so a second carry at that head queues nothing.
func (s *Postgres) CancelWorkID(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string) (workID string, queued bool, err error) {
	describe := fmt.Sprintf("read the work id of the cancellation of task %s of %s at generation %d", task, issue, generation)
	err = tx.QueryRow(ctx, `select payload->>'workId', bool_or(payload->>'head' = $5) from outbox
		where issue = $1 and kind = $2 and (payload->>'generation')::bigint = $3 and payload->>'task' = $4
		group by payload->>'workId' order by min(id) limit 1`,
		issue, string(OutboxKindTaskCancel), int64(generation), task, head).Scan(&workID, &queued)
	if err == nil {
		return workID, queued, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, fmt.Errorf("%s: %w", describe, err)
	}
	err = tx.QueryRow(ctx, `select work_id from task_dispositions where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task).Scan(&workID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("%s: %w", describe, err)
	}
	return workID, false, nil
}
