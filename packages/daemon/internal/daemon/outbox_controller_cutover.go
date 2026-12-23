package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var retiredControllerNoticeKinds = []string{
	string(record.TickNotice), string(record.TriageNotice), string(record.TodoNotice), string(record.SlotFreeNotice),
	string(record.ProjectPausedNotice), string(record.ProjectResumedNotice), "worker-died",
}

func isRetiredControllerNotice(kind record.NoticeKind) bool {
	return slices.Contains(retiredControllerNoticeKinds, string(kind))
}

const controllerWithdrawalBatch = 100

type controllerNoticeWithdrawer interface {
	CanWithdraw() bool
	Withdraw(context.Context, string, []string) error
}

// withdrawRetiredControllerNotices retries a failed batch at the next sweep. The
// listener can reject a former deployment's credential or fail independently of
// the daemon. Neither case prevents startup or delivery of ordinary messages.
func (r *outbox) withdrawRetiredControllerNotices(ctx context.Context) {
	sender, ok := r.notices.(controllerNoticeWithdrawer)
	if !ok || !sender.CanWithdraw() || r.dispatchProject == "" || r.project == "" {
		return
	}
	role := string(claim.ControllerToken(r.project))
	for {
		keys, err := store.PendingControllerWithdrawals(ctx, r.pool, r.dispatchProject, retiredControllerNoticeKinds, r.now().UTC(), controllerWithdrawalBatch)
		if err == nil && len(keys) == 0 {
			return
		}
		if err == nil {
			err = sender.Withdraw(ctx, role, keys)
		}
		if err == nil {
			err = store.MarkControllerWithdrawn(ctx, r.pool, keys)
		}
		if err != nil {
			if ctx.Err() == nil {
				r.log.Warn("outbox: could not withdraw retired controller notices; will retry",
					"role", role, "error", err)
			}
			return
		}
		if len(keys) < controllerWithdrawalBatch {
			return
		}
	}
}

// Settling held todos before the lanes start never makes a placeholder publishable.
func (r *outbox) settleHeldControllerTodos(ctx context.Context) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for {
			row, err := record.HeldTodoWake(ctx, tx, r.dispatchProject)
			if err != nil || row.ID == 0 {
				return err
			}
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				return err
			}
			controller, ok := payload.(record.ControllerNotice)
			if !ok {
				return fmt.Errorf("held controller todo row %d decoded as %T", row.ID, payload)
			}
			if !isRetiredControllerNotice(controller.Kind) {
				return fmt.Errorf("held controller todo row %d has non-retired kind %q", row.ID, controller.Kind)
			}
			finished, err := r.records.DropOutboxRow(ctx, tx, row)
			if err != nil {
				return err
			}
			if !finished {
				return fmt.Errorf("held controller todo row %d was not finished", row.ID)
			}
		}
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
	if isRetiredControllerNotice(original.Notice.Kind) {
		pg.OnCommit(ctx, func() {
			h.log.Info("controller delivery report matched a retired notice", "issue", issue, "kind", original.Notice.Kind, "key", letter.Key)
		})
	}
	return intake.Result{}, nil
}
