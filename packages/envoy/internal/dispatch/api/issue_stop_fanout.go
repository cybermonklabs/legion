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
// parentDepthCapSQL, guarded against cycles by its path. It passes through every row, closed ones
// included, because R36 names open descendants at every depth and the local traversal does the
// same: `rootsBeneathSQL` follows parent links through closed rows (measured,
// TestTheLocalStopPassesAClosedIntermediate). A closed row is passed through and never notified.
//
// For each row it carries the project whose daemon's own walk already reaches that row — `walk` —
// or NULL where none does. For a backlog stop and a label removal, the stopped issue's project
// walks from the stopped issue; each notified recipient's project walks from that recipient. A
// daemon's walk reaches a row only along an unbroken path of its own project's rows
// (`rootsBeneathSQL` joins `under.project = $1` at every step), so:
//
//   - a row whose project is the carried walk's is covered, and passes that walk on unchanged,
//     whether it is open or closed;
//   - an open row that is not covered is notified, and its own project's walk starts from it;
//   - a closed row that is not covered starts no walk — nobody notifies it — so it carries NULL,
//     and an open row beneath it is notified whatever its project.
//
// So in P1 -> P2 -> P1 the P2 child is notified, and so is the P1 grandchild beneath it, which
// P1's walk cannot reach across the P2 link; and in P1 -> P2(closed) -> P2 the open P2 grandchild is
// notified, because no P2 walk ever starts from a closed row that was not notified.
//
// A cancelled close is the one cause whose own project walks nothing: the daemon's cancelled close
// (leaveCancelledChild) ends the child's own work and the sessions of its own tree's members beneath
// it, and leaves every descendant's record in the workflow. So for cause=cancelled the walk starts
// with no covered project ($2 is NULL), and every open descendant whose path no notified
// recipient's walk covers is notified, the cancelled child's own project included. Each daemon then
// applies the notification as it applies any other.
//
// The verified-close guard counts icebox children as open because their status differs from
// done. The daemon's local walk follows parent links through every status, so Dispatch also
// includes icebox descendants when it sends stops across projects.
const stopFanoutOpenSQL = `i.closed_at is null and i.status <> 'done'`

var stopFanoutWalkStatement = `
	with recursive reached as (
		select i.key, i.is_open, coalesce(i.project_key = $2, false) as covered,
		       case when i.project_key = $2 then $2::text when i.is_open then i.project_key end as walk,
		       1 as depth, array[$1::text, i.key] as path
		from (select i.key, i.project_key, (` + stopFanoutOpenSQL + `) as is_open
		      from issues i where i.parent_key = $1 and i.key <> $1) i
		union all
		select i.key, i.is_open, coalesce(i.project_key = r.walk, false),
		       case when i.project_key = r.walk then r.walk when i.is_open then i.project_key end,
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
// notification on each open descendant whose project's daemon cannot reach it by its own walk.
// For a cancelled close no project's walk starts at `stopped`, so every open descendant that no
// notified recipient's walk reaches is notified, `stopped`'s own project included.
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
