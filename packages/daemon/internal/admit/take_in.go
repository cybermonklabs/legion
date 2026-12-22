package admit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (a *operation) reserveTakeIn(ctx context.Context, tx pgx.Tx, f intake.TakeIn) ([]string, *intake.Refusal, error) {
	if f.Operation == "" {
		return nil, nil, nil
	}
	earlier, err := a.store.TakeIn(ctx, tx, f.Operation)
	if err != nil {
		return nil, nil, err
	}
	claimed, err := a.store.TaskClaim(ctx, tx, f.Operation)
	if err != nil {
		return nil, nil, err
	}
	if len(f.Tasks) > 0 {
		if earlier != nil {
			return nil, intake.TakeInRefused(f.Issue.Key, f.Tree, "OPERATION_REUSED", "the operation belongs to a different take-in request"), nil
		}
		tasks, refused, err := a.engine.ClaimTasks(ctx, tx, f, claimed)
		if err != nil || refused != nil || claimed != nil || tasks.State != record.TakeInPending {
			return nil, refused, err
		}
		return nil, nil, a.enqueue(ctx, tx, tasks.Issue, record.TakeInWrite{Operation: tasks.Operation, Architect: tasks.Architect}, a.now())
	}
	if claimed != nil {
		return nil, intake.TakeInRefused(f.Issue.Key, f.Tree, "OPERATION_REUSED", "the operation belongs to a subset claim"), nil
	}
	if earlier != nil && earlier.State != record.TakeInAcknowledged {
		if earlier.Issue != f.Issue.Key || earlier.Tree != f.Tree || earlier.Parent != f.Parent ||
			earlier.Session != f.Session || earlier.Task != f.Task || earlier.IncludeChildren != f.IncludeChildren {
			return nil, intake.TakeInRefused(f.Issue.Key, f.Tree, "OPERATION_REUSED", "the operation belongs to a different take-in request"), nil
		}
		return nil, nil, nil
	}
	take, refused, err := a.engine.TakeIn(ctx, tx, f, earlier)
	if err != nil || refused != nil || take.State == record.TakeInTaken {
		return nil, refused, err
	}
	if err := a.store.PutTakeIn(ctx, tx, take); err != nil {
		return nil, nil, err
	}
	return nil, nil, a.enqueue(ctx, tx, take.Issue, record.TakeInWrite{Operation: take.Operation, Architect: f.Architect}, a.now())
}

func (a *operation) settleTakeIn(ctx context.Context, tx pgx.Tx, f intake.TakeInSettled) ([]string, *intake.Refusal, error) {
	if f.Operation == "" {
		return nil, nil, nil
	}
	take, err := a.store.TakeIn(ctx, tx, f.Operation)
	if err != nil {
		return nil, nil, err
	}
	if take == nil {
		claimed, err := a.store.TaskClaim(ctx, tx, f.Operation)
		if err != nil || claimed == nil || claimed.State != record.TakeInPending {
			return nil, nil, err
		}
		return nil, nil, a.engine.SettleTaskClaim(ctx, tx, *claimed, f.Taken, f.Refusal)
	}
	if take.State != record.TakeInPending {
		return nil, nil, err
	}
	if !f.Taken {
		if f.Refusal == nil || f.Refusal.Code == "" {
			return nil, nil, fmt.Errorf("refused take-in %s has no Dispatch refusal", f.Operation)
		}
		take.State, take.RefusalCode, take.RefusalMessage = record.TakeInRefused, f.Refusal.Code, f.Refusal.Message
		if err := a.store.SettleTakeIn(ctx, tx, *take, nil); err != nil {
			return nil, nil, err
		}
		recipient := take.Parent
		if recipient == "" {
			recipient = take.Tree
		}
		return nil, nil, a.enqueue(ctx, tx, recipient, record.Notice{Kind: record.TakeInRefusedNotice, Claim: f.Architect,
			Reason: fmt.Sprintf("Take-in of %s was refused: %s. %s", take.Issue, take.RefusalCode, take.RefusalMessage)}, a.now())
	}
	if take.Kind == record.TakeInKindTakeover {
		take.Issues = f.Issues
		moved, err := a.engine.TakeOver(ctx, tx, *take, f.Architect, f.Readings)
		if err != nil {
			return nil, nil, err
		}
		take.State = record.TakeInTaken
		return nil, nil, a.store.SettleTakeIn(ctx, tx, *take, moved)
	}
	root, err := a.store.Issue(ctx, tx, take.Tree)
	if err != nil {
		return nil, nil, err
	}
	if root == nil {
		return nil, nil, fmt.Errorf("take-in %s has no record of destination tree %s", take.Operation, take.Tree)
	}
	readings := make(map[string]intake.DispatchIssue, len(f.Readings))
	for _, reading := range f.Readings {
		readings[reading.Key] = reading
	}
	moved, released, err := a.engine.AdoptTakenIn(ctx, tx, *root, *take, readings)
	if err != nil {
		return nil, nil, err
	}
	movedKeys := make([]string, 0, len(moved))
	for key := range moved {
		movedKeys = append(movedKeys, key)
	}
	if err := a.store.DeleteIssueManagers(ctx, tx, movedKeys); err != nil {
		return nil, nil, err
	}
	take.State = record.TakeInTaken
	return released, nil, a.store.SettleTakeIn(ctx, tx, *take, moved)
}
