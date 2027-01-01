package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// wakeRefusedClose takes the due close-inputs marks of issue (store.OweCloseInputs) in a
// transaction of its own under the issue's owner lock, as a close takes it. While the issue's close
// still stands refused at the issue's revision, it appends issue.close_inputs_changed there, naming
// the inputs that the marks name. The event moves the revision, so the daemon's project stream
// wakes a pass that sends the close again under a new request id. A close that no longer stands
// refused takes the marks and no event.
func (c *checkStatesSettler) wakeRefusedClose(ctx context.Context, issue string) error {
	var due bool
	if err := c.pool.QueryRow(ctx, `
		select exists (select 1 from check_states_owed where issue_key = $1 and close_input is not null and due_at <= now())`, issue).Scan(&due); err != nil {
		return fmt.Errorf("read the close-inputs marks of %s: %w", issue, err)
	}
	if !due {
		return nil
	}
	tx, err := duty.BeginFenced(ctx, c.pool, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin the wake of the refused close of %s: %w", issue, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tx = docs.FenceTransactionSchema(ctx, tx)
	owner := core.IssueOwner(issue)
	if err := c.events.LockOwners(ctx, tx, owner.Event(model.CheckStatesActor)); err != nil {
		return err
	}
	var inputs []string
	var request, code *string
	if err := tx.QueryRow(ctx, `
		with taken as (
			delete from check_states_owed
			where issue_key = $1 and close_input is not null and due_at <= now()
			returning close_input
		)
		select array(select distinct close_input from taken order by close_input), refused.request_id, refused.code
		from (select 1) one
		left join lateral (
			select r.request_id::text, r.code
			from issue_close_requests r
			join issues i on i.key = r.issue_key and r.revision = i.last_seq and i.status <> 'done'
			where r.issue_key = $1 and r.outcome = 'refused' and r.code = any($2::text[])
			order by r.answered_at desc
			limit 1
		) refused on true`, issue, store.CloseRefusedCodes).Scan(&inputs, &request, &code); err != nil {
		return fmt.Errorf("take the close-inputs marks of %s: %w", issue, err)
	}
	if len(inputs) == 0 {
		return nil
	}
	var woken *model.Event
	if request != nil && code != nil {
		event, err := c.events.Append(ctx, tx, model.IssueCloseInputsChanged.New(owner.Event(model.CheckStatesActor), model.CheckStatesActor,
			model.IssueCloseInputsChangedEventPayload{Key: issue, Inputs: inputs, RequestID: *request, Code: *code}))
		if err != nil {
			return fmt.Errorf("wake the refused close of %s: %w", issue, err)
		}
		woken = &event
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the wake of the refused close of %s: %w", issue, err)
	}
	if woken != nil {
		c.events.Publish(*woken)
	}
	return nil
}
