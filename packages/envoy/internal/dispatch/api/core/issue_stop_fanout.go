package core

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// Every open descendant gets its own notice, whatever its project and whatever the cause. Dispatch
// cannot know which rows a daemon's own walk will reach, so it infers no reach from a shared
// project:
//   - the stopped issue's own daemon walks only through rows it records (`rootsBeneathSQL` joins
//     recorded rows), so an intermediate it never recorded, such as one with no legion label,
//     hides every row beneath it from that walk;
//   - a notified issue's daemon walks beneath it only when it records the issue and the issue is
//     in the workflow (`stopReached` returns before any walk otherwise), which an icebox, backlog
//     or triage row is not;
//   - a cancelled close walks no tree at all: leaveCancelledChild ends the child's own work and
//     the sessions of its own tree's members beneath it, and leaves every descendant's record in
//     the workflow.
//
// So a daemon can reach one row twice, by its own walk and by the row's notice, in either order.
// What it does with the second is measured by the daemon's tests, not assumed here.
//
// "Open" is `closed_at is null` and a status other than done: the verified-close guard counts an
// icebox child as open for the same reason.
const stopFanoutOpenSQL = `i.closed_at is null and i.status <> 'done'`

var stopFanoutWalkStatement = `
	with recursive reached as (
		select i.key, i.is_open, 1 as depth, array[$1::text, i.key] as path
		from (select i.key, (` + stopFanoutOpenSQL + `) as is_open
		      from issues i where i.parent_key = $1 and i.key <> $1) i
		union all
		select i.key, i.is_open, r.depth + 1, r.path || i.key
		from reached r
		join lateral (
			select i.key, (` + stopFanoutOpenSQL + `) as is_open from issues i where i.parent_key = r.key
			offset 0
		) i on true
		where r.depth < ` + ParentDepthCapSQL + ` and not (i.key = any(r.path))
	)
	select key from reached where is_open order by key`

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

// stopFanoutRecipients reads the keys in the same order before and after locking
// so the patch can compare the lists directly.
func StopFanoutRecipients(ctx context.Context, tx pgx.Tx, key string) ([]string, error) {
	var recipients []string
	if err := store.AsOwnerIn(ctx, tx, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		rows, err := q.Query(ctx, stopFanoutWalkStatement, key)
		if err != nil {
			return err
		}
		recipients, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return nil, fmt.Errorf("walk the open descendants of %s: %w", key, err)
	}
	return recipients, nil
}

// queueDescendantStops uses the stopping event's ledger so the notices commit
// with the stop or roll back with it. It returns the notices on the descendants the caller sees.
func (s *Server) queueDescendantStops(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, stopped, cause string, recipients []string,
) ([]*model.Event, error) {
	if !contracts.IsDispatchStopCause(cause) {
		return nil, fmt.Errorf("queue the stop of %s: unknown cause %q", stopped, cause)
	}
	seen, err := SeenIssues(ctx, tx, recipients)
	if err != nil {
		return nil, err
	}
	queued := make([]*model.Event, 0, len(recipients))
	for _, recipient := range recipients {
		event, err := s.queueOwnerEvent(ledger, IssueOwner(recipient).Event(contracts.DispatchIssueStopped, actor,
			stopNotice{By: stopped, Cause: cause}))
		if err != nil {
			return nil, fmt.Errorf("queue the stop of %s on %s: %w", stopped, recipient, err)
		}
		if seen[recipient] {
			queued = append(queued, event)
		}
	}
	return queued, nil
}
