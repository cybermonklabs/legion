package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func convertRetiredNotice(_ context.Context, _ pgx.Tx, _ string, notice record.ControllerNotice, _ *int64) (handled bool, err error) {
	switch notice.Kind {
	case record.TickNotice, record.TriageNotice, record.TodoNotice, record.SlotFreeNotice,
		record.ProjectPausedNotice, record.ProjectResumedNotice, "worker-died":
		return true, nil
	default:
		return false, nil
	}
}

// The old admission placeholder had no runnable due time. Make it eligible for normal
// lease and finish in just this project, so a daemon on an older build cannot send it.
func (r *outbox) expediteRetiredTodo(ctx context.Context) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		row, _, err := record.HeldTodoWake(ctx, tx, r.dispatchProject)
		if err != nil || row.ID == 0 {
			return err
		}
		_, err = r.records.ExpediteOutbox(ctx, tx, row, r.now().UTC())
		return err
	})
}

type controllerNoticeDeadLetters struct {
	project string
	log     *slog.Logger
}

func (h controllerNoticeDeadLetters) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	letter, ok := fact.(intake.ControllerNoticeDeadLetter)
	if !ok {
		return intake.Result{}, nil
	}
	id, _, ok := record.ParseOutboxKey(letter.Key)
	if !ok {
		return intake.Result{}, nil
	}
	// A dead letter contains text for the sender, not the notice. The full, time-bearing key
	// must identify a publish of this project, since restored stores can reuse an outbox ID.
	var issue string
	var payload []byte
	err := tx.QueryRow(ctx, `select issue, payload from published_controller_notices
		where project = $1 and id = $2 and payload->>'key' = $3`, h.project, id, letter.Key).Scan(&issue, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return intake.Result{}, nil
	}
	if err != nil {
		return intake.Result{}, fmt.Errorf("read the controller publish for %s: %w", letter.Key, err)
	}
	var original markedNotice
	if err := json.Unmarshal(payload, &original); err != nil {
		return intake.Result{}, fmt.Errorf("decode the controller publish for %s: %w", letter.Key, err)
	}
	notice := record.ControllerNotice(original.Notice)
	handled, err := convertRetiredNotice(ctx, tx, issue, notice, &id)
	if handled && err == nil {
		pg.OnCommit(ctx, func() {
			h.log.Info("retired controller notice settled from its dead letter", "issue", issue, "kind", notice.Kind, "key", letter.Key)
		})
	}
	return intake.Result{}, err
}
