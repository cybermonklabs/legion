package record

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// OwnerSlotWriteBack is the supervise slot_credential row of issue's owner, its own architect
// (OwnerClaim): the write of the owner's slot back to the App of its own role, which the end of
// each act the owner did as a role of another App queues, in the owner's tree at issue's
// generation. ok is false for an issue whose key makes no claim token, which has no owner.
func OwnerSlotWriteBack(issue Issue) (SuperviseRequest, bool) {
	owner, err := OwnerClaim(issue)
	if err != nil {
		return SuperviseRequest{}, false
	}
	return SuperviseRequest{Op: "slot_credential", Tree: issue.Tree, Role: claim.RoleArchitect, Claim: owner, Generation: issue.Generation}, true
}

// ownerStepRowOf is the filter of the outbox rows of one owner-step's run: $1 the notice kind, $2
// the issue, $3 OwnerStepNotice, and $4 to $7 the task, kind, place and starts of the run's
// NoticeStep, which encodes each of the four on every row (OwnerStepPending, DropOwnerSteps).
const ownerStepRowOf = `kind = $1 and issue = $2 and payload->>'kind' = $3
	and payload->'ownerStep'->>'task' = $4 and payload->'ownerStep'->>'kind' = $5
	and (payload->'ownerStep'->>'place')::int = $6 and (payload->'ownerStep'->>'starts')::bigint = $7`

// DropOwnerSteps deletes every owner-step of the run step names that issue's outbox still holds and
// no runner has leased (a row whose lease_token is set may be publishing, and its finish settles
// it): the close of an issue whose retro's owner-step reached no session tells the retro after the
// close in its place, and the end of a merge forward a step of the owner's waited for tells that
// step again with the head it goes on at, so the owner is told once.
func (s *Postgres) DropOwnerSteps(ctx context.Context, tx pgx.Tx, issue string, step NoticeStep) error {
	tag, err := tx.Exec(ctx, `delete from outbox where `+ownerStepRowOf+` and lease_token = ''`,
		string(OutboxKindNotice), issue, string(OwnerStepNotice), step.Task, step.Kind, step.Place, step.Starts)
	if err != nil {
		return fmt.Errorf("drop the queued owner-steps of %s's %s/%s/%d run %d: %w", issue, step.Task, step.Kind, step.Place, step.Starts, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// SlotWritePending says whether the outbox still holds a supervise slot_credential row of the
// claim token queued before the row before, on token's own issue: the write of an owner's slot
// back to its own App, which a later notice to that claim waits for (the daemon's deliverNotice).
// A token of no issue has none.
func (s *Postgres) SlotWritePending(ctx context.Context, tx pgx.Tx, token claim.Token, before int64) (bool, error) {
	issue, ok := token.IssueKey()
	if !ok {
		return false, nil
	}
	var pending bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and id < $2 and kind = $3
		and payload->>'op' = 'slot_credential' and payload->>'claim' = $4)`, issue, before, string(OutboxKindSupervise), string(token)).Scan(&pending); err != nil {
		return false, fmt.Errorf("read whether %s's slot has a write pending before row %d: %w", token, before, err)
	}
	return pending, nil
}

// MarkMergeForwardTold writes told as whom the record's merge-forward ask of issue reached
// (MergeForward.Told, OwnerTold), where that ask is of head, reached agent and has not landed: an
// ask a newer one replaced, or one that landed, is left as it is. It writes the jsonb in place,
// which changes nothing of whether the ask is open or whose it is, so no write of the pull
// request's record through the workflow is made for it. Every pull request row of issue whose
// merge forward is that ask is marked: the ask names its head, and one head is the head of one
// branch.
func (s *Postgres) MarkMergeForwardTold(ctx context.Context, tx pgx.Tx, issue, head string, agent claim.Token, told OwnerTold) error {
	mark, err := json.Marshal(told)
	if err != nil {
		return fmt.Errorf("encode whom the merge-forward ask of %s at %s reached: %w", issue, head, err)
	}
	tag, err := tx.Exec(ctx, `update pull_requests set merge_forward = jsonb_set(merge_forward, '{told}', $4::jsonb)
		where issue = $1 and merge_forward->>'head' = $2 and merge_forward->>'agent' = $3 and coalesce(merge_forward->>'landed', '') = ''`,
		issue, head, string(agent), string(mark))
	if err != nil {
		return fmt.Errorf("record whom the merge-forward ask of %s at %s reached: %w", issue, head, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
