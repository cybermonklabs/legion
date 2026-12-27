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
// the one that tells each daemon which of its issues a stop reached.
//
// The walk below is the subtree walk of issueMapWalkStatement — recursive, capped at
// parentDepthCapSQL, guarded against cycles by its path. It passes through every row, closed ones
// included, because R36 names open descendants at every depth. A done row is passed through and
// never notified.
//
// One daemon walk is certain to run: the stopped issue's own project's, from the stopped issue,
// for a backlog stop and a label removal. It reaches a row only along an unbroken path of its own
// project's rows (`rootsBeneathSQL` joins `under.project = $1` at every step) and passes through a
// closed one (measured, TestTheLocalStopPassesAClosedIntermediate). So `walk` carries the stopped
// issue's project down that path, and a row on it is covered: its own daemon reaches it, and it gets
// no notice. Once the path leaves that project, `walk` is NULL for good, and every open row below
// gets a notice, whatever its project.
//
// A notified issue starts no coverage of its own. Its daemon walks beneath it only when it records
// that issue and the issue is in the workflow (`stopReached` returns before any walk otherwise), and
// Dispatch cannot see either: an icebox, backlog or triage recipient, or one its daemon never
// recorded, would leave every row beneath it unstopped. So each open row off the stopped issue's own
// path gets its own notice, and a daemon that reaches a row twice applies the second stop to an
// issue already out of the workflow.
//
// A cancelled close starts no walk at all: the daemon's cancelled close (leaveCancelledChild) ends
// the child's own work and the sessions of its own tree's members beneath it, and leaves every
// descendant's record in the workflow. So for cause=cancelled no row is covered ($2 is NULL), and
// every open descendant gets a notice, the cancelled child's own project included.
//
// "Open" is `closed_at is null` and a status other than done: the verified-close guard counts an
// icebox child as open for the same reason.
const stopFanoutOpenSQL = `i.closed_at is null and i.status <> 'done'`

var stopFanoutWalkStatement = `
	with recursive reached as (
		select i.key, i.is_open, coalesce(i.project_key = $2, false) as covered,
		       case when i.project_key = $2 then $2::text end as walk,
		       1 as depth, array[$1::text, i.key] as path
		from (select i.key, i.project_key, (` + stopFanoutOpenSQL + `) as is_open
		      from issues i where i.parent_key = $1 and i.key <> $1) i
		union all
		select i.key, i.is_open, coalesce(i.project_key = r.walk, false),
		       case when i.project_key = r.walk then r.walk end,
		       r.depth + 1, r.path || i.key
		from reached r
		join lateral (
			select i.key, i.project_key, (` + stopFanoutOpenSQL + `) as is_open from issues i where i.parent_key = r.key
			offset 0
		) i on true
		where r.depth < ` + parentDepthCapSQL + ` and not (i.key = any(r.path))
	)
	select key from reached where is_open and not covered order by key`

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
// notification on each open descendant off `stopped`'s own unbroken project path. For a cancelled
// close nothing is on that path, so every open descendant is notified, `stopped`'s own project
// included.
// It must be called after the stopping event is queued: the notification's by_seq is that event's
// sequence, read from the stopped issue's row when the notification is inserted. Queued on the
// same ledger, the notifications commit with the stop or not at all.
func (s *server) queueCrossProjectStops(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, stopped model.Issue, cause string,
) ([]*model.Event, error) {
	if !contracts.IsDispatchStopCause(cause) {
		return nil, fmt.Errorf("queue the stop of %s: unknown cause %q", stopped.Key, cause)
	}
	covered := &stopped.Project
	if cause == contracts.DispatchStopCauseCancelled {
		covered = nil
	}
	rows, err := tx.Query(ctx, stopFanoutWalkStatement, stopped.Key, covered)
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
