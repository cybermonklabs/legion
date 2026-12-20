package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// outageEndWrite keeps an end's mapping and recovery in the standard issue-close transaction.
type outageEndWrite struct {
	project  string
	issue    string
	input    legionOutageInput
	recovery recoveryHandle[outageRecovery]
}

// prepare holds the project lock before writeIssue takes the issue lock. A repeated end records
// the HTTP request's recovery point in this transaction and needs no second issue close.
func (o *outageEndWrite) prepare(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(o.project)); err != nil {
		return false, err
	}
	current, _, found, err := readOutageItem(ctx, tx, o.project, o.input.Item)
	if err != nil {
		return false, err
	}
	if !found || current != issue {
		return false, fmt.Errorf("outage item %s/%d has no matching issue: %w", o.project, o.input.Item, pgx.ErrNoRows)
	}
	seen, err := readOutageEffect(ctx, tx, o.project, o.input)
	if err != nil || !seen {
		return false, err
	}
	answer := legionOutageRecord{Project: o.project, Item: o.input.Item, Issue: issue, Ended: true}
	return true, o.recovery.bind(ctx, tx, outageRecovery{Answer: answer})
}

func (o *outageEndWrite) queue(ctx context.Context, b *store.WriteBatch) error {
	b.Queue("end outage item", `update core_outage_items set ended = true, closed_at = coalesce(closed_at, now()) where project = $1 and item = $2`, o.project, o.input.Item)
	queueOutageEffect(b, o.project, o.input)
	return o.recovery.queue(ctx, b, outageRecovery{Answer: legionOutageRecord{Project: o.project, Item: o.input.Item, Issue: o.issue, Ended: true}})
}

func (s *server) outageEnd(w http.ResponseWriter, r *http.Request, project string, input legionOutageInput, writer issueWriter, recovery recoveryHandle[outageRecovery]) {
	ctx := r.Context()
	issue, _, found, err := readOutageItem(ctx, s.deps.Store.Pool, project, input.Item)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !found || issue == "" {
		// An end that arrives before its item's join opened the issue waits for it: answered
		// ended, it would leave the issue the join then opens open forever. The refusal releases
		// the request key (apicode.OutageNotReady), so the same end under the same key closes the
		// issue once the join has opened it.
		s.writeHandlerError(w, r, errorf(apicode.OutageNotReady, "outage item %d of %s has not opened yet; this end lands once its join has", input.Item, project))
		return
	}
	status := "done"
	_, err = s.writeIssue(ctx, issueWriteCall{
		writer: writer, key: issue, fields: updateIssueInput{Status: &status},
		outliving: outlivingTheClient(r), adviceRoute: routeName(ctx),
		outageEnd: &outageEndWrite{project: project, issue: issue, input: input, recovery: recovery},
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, legionOutageRecord{Project: project, Item: input.Item, Issue: issue, Ended: true})
}
