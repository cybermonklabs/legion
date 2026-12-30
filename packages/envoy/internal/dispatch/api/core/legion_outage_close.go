package core

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type outageEndWrite struct {
	project  string
	issue    string
	input    LegionOutageInput
	recovery RecoveryHandle[OutageRecovery]
}

func (o *outageEndWrite) prepare(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(o.project)); err != nil {
		return false, err
	}
	current, _, found, err := ReadOutageItem(ctx, tx, o.project, o.input.Item)
	if err != nil {
		return false, err
	}
	if !found || current != issue {
		return false, fmt.Errorf("outage item %s/%d has no matching issue: %w", o.project, o.input.Item, pgx.ErrNoRows)
	}
	seen, err := ReadOutageEffect(ctx, tx, o.project, o.input)
	if err != nil || !seen {
		return false, err
	}
	answer := LegionOutageRecord{Project: o.project, Item: o.input.Item, Issue: issue, Ended: true}
	return true, o.recovery.Bind(ctx, tx, OutageRecovery{Answer: answer})
}

func (o *outageEndWrite) queue(ctx context.Context, b *store.WriteBatch) error {
	b.Queue("end outage item", `update core_outage_items set ended = true, closed_at = coalesce(closed_at, now()) where project = $1 and item = $2`, o.project, o.input.Item)
	QueueOutageEffect(b, o.project, o.input)
	return o.recovery.Queue(ctx, b, OutageRecovery{Answer: LegionOutageRecord{Project: o.project, Item: o.input.Item, Issue: o.issue, Ended: true}})
}

func (s *Server) OutageEnd(w http.ResponseWriter, r *http.Request, project string, input LegionOutageInput, writer IssueWriter, recovery RecoveryHandle[OutageRecovery]) {
	ctx := r.Context()
	issue, _, found, err := ReadOutageItem(ctx, s.Deps.Store.Pool, project, input.Item)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !found || issue == "" {
		s.WriteHandlerError(w, r, Errorf(apicode.OutageNotReady, "outage item %d of %s has not opened yet; this end lands once its join has", input.Item, project))
		return
	}
	status := "done"
	_, err = s.WriteIssue(ctx, IssueWriteCall{
		Writer: writer, Key: issue, Fields: UpdateIssueInput{Status: &status},
		Outliving: OutlivingTheClient(r), AdviceRoute: RouteName(ctx),
		outageEnd: &outageEndWrite{project: project, issue: issue, input: input, recovery: recovery},
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, LegionOutageRecord{Project: project, Item: input.Item, Issue: issue, Ended: true})
}
