package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// carryLeftMessages queues each message that the earlier release stored for an agent, and that no session took, as the words of the
// start it was written for. They reach the agent's next session once that is ready.
func (r *outbox) carryLeftMessages(ctx context.Context, st *store.Store) error {
	return st.TakeLeftMessages(ctx, r.project, func(ctx context.Context, tx pgx.Tx, left store.LeftMessage) error {
		if left.Claim.Role == claim.RoleController {
			pg.OnCommit(ctx, func() {
				r.log.Error("the controller did not take a task before the daemon was updated, and no start brings it again; send it again",
					"claim", left.Claim.Token, "reason", left.Reason, "task", left.Task.Task)
			})
			return nil
		}
		request, err := startOfLeftMessage(r.project, left)
		if err != nil {
			return err
		}
		row, err := r.startMessage(left.Claim.Issue, request, left.Claim.Token)
		if err != nil {
			return err
		}
		row.CreatedAt = left.QueuedAt
		id, err := r.records.EnqueueID(ctx, tx, row)
		if err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			r.log.Info("a message that the earlier release left for an agent goes to its next session", "row", id,
				"issue", left.Claim.Issue, "claim", left.Claim.Token, "reason", left.Reason)
		})
		return nil
	})
}

// startOfLeftMessage is the start that taskOfStartRow reads as the task of the message.
func startOfLeftMessage(project string, left store.LeftMessage) (record.SuperviseRequest, error) {
	c, task := left.Claim, left.Task
	named, err := record.SuperviseClaimNamed(project, c.Issue, task.Role, c.Token)
	if err != nil {
		return record.SuperviseRequest{}, err
	}
	request := record.SuperviseRequest{Op: "start", Tree: c.Tree, Role: task.Role, Claim: named, Task: task.Task, WaitID: task.WaitID,
		PlanTask: task.PlanTask, Generation: task.Generation, Phase: task.Phase, Entry: task.Entry, News: task.NewsOnly,
		RoundNamed: left.RoundNamed, CheckLook: task.CheckLook.Look, CheckOpenedAt: task.CheckLook.OpenedAt, LookID: task.LookID,
		RetroRun: uint64(task.RetroRun), RetroWake: task.RetroWake}
	if wake, woken := strings.CutPrefix(left.Reason, "wake "); woken {
		request.WakeKind, request.WakeDetail, _ = strings.Cut(wake, ": ")
	}
	if task.PhaseAssignment && task.Entry == 0 {
		request.Entry, request.ResumeTask, request.ResendEntry = task.PhaseAssignmentEntry, true, true
	}
	if task.OwnerStep != nil {
		step := record.NoticeStep(*task.OwnerStep)
		request.OwnerStep = &step
	}
	if left.Kept != nil {
		if err := json.Unmarshal(left.Kept, &request.Kept); err != nil {
			return record.SuperviseRequest{}, fmt.Errorf("read the decisions it names: %w", err)
		}
	}
	if left.Awaiting != nil {
		if err := json.Unmarshal(left.Awaiting, &request.Awaiting); err != nil {
			return record.SuperviseRequest{}, fmt.Errorf("read the wait it answers: %w", err)
		}
	}
	return request, nil
}
