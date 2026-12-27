package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A stop of an issue reaches its open descendants at every depth, across projects (R36). Each
// project's daemon walks its own tree from its own store, and that walk cannot see a descendant
// another project's daemon records: `stopTreesBeneath` reads `RootsBeneath(ctx, tx, issue.Project,
// ...)` and writes local records only. Dispatch is the one writer that sees every project, so it is
// the one that tells each other project's daemon which of its issues a stop reached.
//
// The walk below is the subtree walk of issueMapWalkStatement — recursive, capped at
// parentDepthCapSQL, guarded against cycles by its path — filtered to open issues. It carries, for
// each issue, the project of the nearest issue above it that its own daemon would walk from, and a
// notification goes to every issue whose project differs from that one. So in P1 -> P2 -> P1 the P2
// child is notified, and so is the P1 grandchild beneath it, which P1's daemon cannot reach: its
// walk does not cross the P2 link.
// "Open" here is the reading the rest of this package already uses for a descendant of another
// project, `refuseOpenForeignChildren`'s `status not in ('done', 'icebox')`, and not merely
// `closed_at is null`. A fixture whose only excluded descendant is closed cannot tell the two
// apart, which is how an icebox descendant would have been notified with no case noticing; the
// fixture now carries one of each.
const stopFanoutOpenSQL = `i.closed_at is null and i.status not in ('done', 'icebox')`

var stopFanoutWalkStatement = `
	with recursive reached as (
		select i.key, i.project_key, $2::text as walked_from, 1 as depth, array[$1::text, i.key] as path
		from issues i where i.parent_key = $1 and i.key <> $1 and ` + stopFanoutOpenSQL + `
		union all
		select i.key, i.project_key,
		       case when r.project_key <> r.walked_from then r.project_key else r.walked_from end,
		       r.depth + 1, r.path || i.key
		from reached r
		join lateral (
			select i.key, i.project_key from issues i where i.parent_key = r.key and ` + stopFanoutOpenSQL + `
			offset 0
		) i on true
		where r.depth < ` + parentDepthCapSQL + ` and not (i.key = any(r.path))
	)
	select key from reached where project_key <> walked_from order by key`

// stopNotice is the payload of a stop notification. BySeq is not set here: the event insert fills
// it from the stopped issue's row inside the same statement batch, after the stopping event has
// moved that row's sequence (events.stopSourceSeqPayload).
type stopNotice struct {
	By    string `json:"by"`
	Cause string `json:"cause"`
	BySeq int64  `json:"by_seq"`
}

func (n stopNotice) StopSourceIssue() string { return n.By }

// stopCauseOf names the stop a write makes of its issue, if it makes one: a status move into the
// backlog, a close as cancelled, or a removal of the legion label from a labelled issue. A write
// that does none of those stops nothing and notifies nobody.
func stopCauseOf(before, after model.Issue, cancelled bool) (string, bool) {
	switch {
	case cancelled && before.Status != after.Status && after.Status == "done":
		return contracts.DispatchStopCauseCancelled, true
	case before.Status != after.Status && isBacklogStatus(after.Status) && !isBacklogStatus(before.Status):
		return contracts.DispatchStopCauseBacklog, true
	case carriesLegion(before.Labels) && !carriesLegion(after.Labels):
		return contracts.DispatchStopCauseLabelRemoved, true
	}
	return "", false
}

func isBacklogStatus(status string) bool {
	return status == "backlog" || status == "icebox" || status == "triage"
}

// queueCrossProjectStops queues, in the ledger of the write that stops `stopped`, one stop
// notification on each open descendant whose project's daemon cannot reach it by its own walk.
// It must be called after the stopping event is queued: the notification's by_seq is that event's
// sequence, read from the stopped issue's row when the notification is inserted. Queued on the
// same ledger, the notifications commit with the stop or not at all.
func (s *server) queueCrossProjectStops(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, stopped model.Issue, cause string,
) ([]*model.Event, error) {
	if !contracts.IsDispatchStopCause(cause) {
		return nil, fmt.Errorf("queue the stop of %s: unknown cause %q", stopped.Key, cause)
	}
	rows, err := tx.Query(ctx, stopFanoutWalkStatement, stopped.Key, stopped.Project)
	if err != nil {
		return nil, fmt.Errorf("walk the open descendants of %s: %w", stopped.Key, err)
	}
	recipients, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("walk the open descendants of %s: %w", stopped.Key, err)
	}
	queued := make([]*model.Event, 0, len(recipients))
	for _, recipient := range recipients {
		event, err := s.queueEvent(ledger, issueOwner(recipient).event(contracts.DispatchIssueStopped, actor,
			stopNotice{By: stopped.Key, Cause: cause}))
		if err != nil {
			return nil, fmt.Errorf("queue the stop of %s on %s: %w", stopped.Key, recipient, err)
		}
		queued = append(queued, event)
	}
	return queued, nil
}
