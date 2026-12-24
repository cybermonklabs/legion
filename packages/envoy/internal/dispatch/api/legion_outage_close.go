package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type outageEndWrite struct {
	project string
	issue   string
	input   legionOutageInput
}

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
	return true, bindRequestKeyRecovery(ctx, tx, outageRecovery{Answer: answer})
}

func (o *outageEndWrite) queue(ctx context.Context, b *store.WriteBatch) error {
	b.Queue("end outage item", `update core_outage_items set ended = true, closed_at = coalesce(closed_at, now()) where project = $1 and item = $2`, o.project, o.input.Item)
	queueOutageEffect(b, o.project, o.input)
	return queueRequestKeyRecovery(ctx, b, outageRecovery{Answer: legionOutageRecord{Project: o.project, Item: o.input.Item, Issue: o.issue, Ended: true}})
}

func (s *server) outageEnd(w http.ResponseWriter, r *http.Request, project string, input legionOutageInput, writer issueWriter) {
	ctx := r.Context()
	issue, _, found, err := readOutageItem(ctx, s.deps.Store.Pool, project, input.Item)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !found || issue == "" {
		s.writeHandlerError(w, r, errorf(apicode.OutageNotReady, "outage item %d of %s has not opened yet; this end lands once its join has", input.Item, project))
		return
	}
	status := "done"
	// Document settlement can commit even if the outage end is refused. Only the end
	// transaction may mark this request's key committed and record its recovery point.
	settlementCtx := store.WithoutBeforeCommit(outlivingTheClient(r))
	_, err = s.writeIssue(ctx, issueWriteCall{
		writer: writer, key: issue, fields: updateIssueInput{Status: &status},
		outliving: settlementCtx, adviceRoute: routeName(ctx),
		outageEnd: &outageEndWrite{project: project, issue: issue, input: input},
	})
	if refusal, ok := errors.AsType[*apiError](err); ok && refusal.code == apicode.AskKindFixed {
		err = errorf(apicode.OutageNotReady, "%s", refusal.Error())
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, legionOutageRecord{Project: project, Item: input.Item, Issue: issue, Ended: true})
}
