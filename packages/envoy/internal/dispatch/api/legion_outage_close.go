package api

import (
	"context"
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

func (o *outageEndWrite) answer() legionOutageRecord {
	return legionOutageRecord{Project: o.project, Item: o.input.Item, Issue: o.issue, Ended: true}
}

func (o *outageEndWrite) prepare(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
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
	return true, bindRequestKeyRecovery(ctx, tx, outageRecovery{Answer: o.answer()})
}

func (o *outageEndWrite) queue(ctx context.Context, b *store.WriteBatch) error {
	b.Queue("end outage item", `update core_outage_items set ended = true, closed_at = coalesce(closed_at, now()) where project = $1 and item = $2`, o.project, o.input.Item)
	queueOutageEffect(b, o.project, o.input)
	return queueRequestKeyRecovery(ctx, b, outageRecovery{Answer: o.answer()})
}

func (s *server) replaySavedOutageEnd(ctx context.Context, end *outageEndWrite) (bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwners(ctx, tx, store.ProjectOwner(end.project)); err != nil {
		return false, err
	}
	replayed, err := end.prepare(ctx, tx, end.issue)
	if err != nil || !replayed {
		return replayed, err
	}
	return true, tx.Commit(ctx)
}

func (s *server) outageEnd(w http.ResponseWriter, r *http.Request, project string, input legionOutageInput, writer issueWriter) {
	ctx := r.Context()
	issue, ended, found, err := readOutageItem(ctx, s.deps.Store.Pool, project, input.Item)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !found || issue == "" {
		s.writeHandlerError(w, r, errorf(apicode.OutageNotReady, "outage item %d of %s has not opened yet; this end lands once its join has", input.Item, project))
		return
	}
	end := &outageEndWrite{project: project, issue: issue, input: input}
	if ended {
		replayed, err := s.replaySavedOutageEnd(ctx, end)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if replayed {
			WriteJSON(w, http.StatusOK, end.answer())
			return
		}
	}
	status := "done"
	_, err = s.writeIssue(ctx, issueWriteCall{
		writer: writer, key: issue, fields: updateIssueInput{Status: &status},
		outliving: outlivingTheClient(r), adviceRoute: routeName(ctx),
		outageEnd: end,
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, end.answer())
}
