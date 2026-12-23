package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// DispatchIssueRow is one row of the daemon's copy of Dispatch's issues: what the readings of
// Dispatch said about an issue of the project, whether or not the daemon records the issue itself.
// Each of its five values, Status, Parent, Blockers, Labels and Rank, is the one shown by the
// reading of the highest sequence that carried it, the first such reading where two share that
// sequence, and keeps that reading's sequence beside it in the table (PutDispatchIssue); Seq is
// the highest sequence of any reading the row took. Blockers are the keys the issue waits on, in
// Dispatch's own order, Parent the key of its Dispatch parent ("" for none), Labels its labels and
// Rank its board rank. A value no reading has written holds its column's default: "", no parent,
// or no keys or labels. ClaimedBy is who Dispatch showed holding the issue's claim, `<kind>:<id>`
// ("" for nobody), and ClaimSeq the sequence of the reading that showed it, 0 when none has. The
// claim is kept apart from the row, with a fence of its own, since a claim event says nothing of
// the issue's values and may arrive before the issue's first reading (PutDispatchClaim).
// Merge holds current evidence for this issue. Accepted lists the blockers the issue accepted
// in AcceptedGeneration, with each acceptance's kind, so admission can detect a generation
// change even when it reuses the mirror row. The off store supplies neither evidence nor acceptances.
type DispatchIssueRow struct {
	Key                string
	Project            string
	Status             string
	Blockers           []string
	Seq                int64
	ClaimedBy          string
	ClaimSeq           int64
	Parent             string
	Labels             []string
	Rank               string
	Merge              *BlockerMerge
	Accepted           map[string]string
	AcceptedGeneration uint64
}

// Carried is one value a reading of Dispatch carries; its zero value is a value the reading does
// not carry, which the write leaves as the copy holds it.
type Carried[T any] struct {
	Value   T
	Carried bool
}

// Carry is value, carried.
func Carry[T any](value T) Carried[T] { return Carried[T]{Value: value, Carried: true} }

// DispatchReading is one reading of a Dispatch issue at Seq, the sequence Dispatch had run to when
// it was read: the values it carries, and the claim it showed (ClaimSeq above zero). Applied says
// the reading is an issue fact the daemon applies through its handlers — an issue event, or a view
// intake let through — rather than a reading that decides nothing: a listing, the periodic turn's
// re-read, or the release's read of the children it adopts.
type DispatchReading struct {
	Key, Project string
	Seq          int64
	Status       Carried[string]
	Parent       Carried[string] // Value "" is Dispatch showing no parent
	Blockers     Carried[[]string]
	Labels       Carried[[]string]
	Rank         Carried[string]
	ClaimedBy    string
	ClaimSeq     int64
	Applied      bool
}

func (s *Postgres) PutDispatchIssue(ctx context.Context, tx pgx.Tx, reading DispatchReading) error {
	if !reading.Status.Carried && !reading.Parent.Carried && !reading.Blockers.Carried &&
		!reading.Labels.Carried && !reading.Rank.Carried {
		return fmt.Errorf("put the Dispatch copy of %s: the reading at %d carries no value", reading.Key, reading.Seq)
	}
	// A zero sequence is no reading of Dispatch's at all: it is a fact the daemon minted from its
	// own record. Written, it would put a value the daemon means into the copy as Dispatch's, on a
	// new row or over a value no reading has written yet, which any reading fills (sequence 0).
	// Such a fact writes nothing, and the next event, the periodic turn or the next boot writes
	// what Dispatch says.
	if reading.Seq == 0 {
		return nil
	}
	// A value the reading does not carry goes into a new row as its column's default, and a nil
	// list it carries as the empty list, since neither list column takes null; a parent of none
	// is null.
	status, rank := carriedOr(reading.Status, ""), carriedOr(reading.Rank, "")
	blockers, labels := carriedOr(reading.Blockers, nil), carriedOr(reading.Labels, nil)
	if blockers == nil {
		blockers = []string{}
	}
	if labels == nil {
		labels = []string{}
	}
	parent := ParentOf(carriedOr(reading.Parent, ""))
	// Each value carried is inserted at the reading's sequence, and each one not carried at 0.
	// Over a row that exists, each value the reading carries changes, with its sequence, only where
	// no reading has written it (0) or an older one did. The applied sequence rises to the
	// reading's own only for an applied reading, and only where it stands lower: an issue fact is
	// applied at a sequence the values may already hold, from a turn's re-read or a listing that
	// read the issue after the fact was published, so it is fenced apart from them. The where clause
	// skips a reading that would replace no value and raise no applied sequence, so the project and
	// the row's sequence move only with one of those.
	tag, err := tx.Exec(ctx, `insert into dispatch_issues as held (key, project, dispatch_seq,
			status, status_seq, parent, parent_seq, blockers, blockers_seq, labels, labels_seq, rank, rank_seq, applied_seq)
		values ($1, $2, $3::bigint,
			$4, case when $5 then $3 else 0 end,
			$6, case when $7 then $3 else 0 end,
			$8, case when $9 then $3 else 0 end,
			$10, case when $11 then $3 else 0 end,
			$12, case when $13 then $3 else 0 end,
			case when $14 then $3 else 0 end)
		on conflict (key) do update set project = excluded.project,
			dispatch_seq = greatest(held.dispatch_seq, excluded.dispatch_seq),
			status = case when $5 and (held.status_seq = 0 or held.status_seq < $3) then excluded.status else held.status end,
			status_seq = case when $5 and (held.status_seq = 0 or held.status_seq < $3) then $3 else held.status_seq end,
			parent = case when $7 and (held.parent_seq = 0 or held.parent_seq < $3) then excluded.parent else held.parent end,
			parent_seq = case when $7 and (held.parent_seq = 0 or held.parent_seq < $3) then $3 else held.parent_seq end,
			blockers = case when $9 and (held.blockers_seq = 0 or held.blockers_seq < $3) then excluded.blockers else held.blockers end,
			blockers_seq = case when $9 and (held.blockers_seq = 0 or held.blockers_seq < $3) then $3 else held.blockers_seq end,
			labels = case when $11 and (held.labels_seq = 0 or held.labels_seq < $3) then excluded.labels else held.labels end,
			labels_seq = case when $11 and (held.labels_seq = 0 or held.labels_seq < $3) then $3 else held.labels_seq end,
			rank = case when $13 and (held.rank_seq = 0 or held.rank_seq < $3) then excluded.rank else held.rank end,
			rank_seq = case when $13 and (held.rank_seq = 0 or held.rank_seq < $3) then $3 else held.rank_seq end,
			applied_seq = greatest(held.applied_seq, excluded.applied_seq)
		where ($5 and (held.status_seq = 0 or held.status_seq < $3))
			or ($7 and (held.parent_seq = 0 or held.parent_seq < $3))
			or ($9 and (held.blockers_seq = 0 or held.blockers_seq < $3))
			or ($11 and (held.labels_seq = 0 or held.labels_seq < $3))
			or ($13 and (held.rank_seq = 0 or held.rank_seq < $3))
			or ($14 and held.applied_seq < $3)`,
		reading.Key, reading.Project, reading.Seq,
		status, reading.Status.Carried,
		parent, reading.Parent.Carried,
		blockers, reading.Blockers.Carried,
		labels, reading.Labels.Carried,
		rank, reading.Rank.Carried,
		reading.Applied)
	if err != nil {
		return fmt.Errorf("put the Dispatch copy of %s: %w", reading.Key, err)
	}
	// A reading the fences refuse whole writes no row, so it changes nothing a pass reads.
	noteRowsWritten(ctx, tag)
	noteMirrorWrite(ctx, tag, reading.Key)
	return s.PutDispatchClaim(ctx, tx, reading.Key, reading.ClaimedBy, reading.ClaimSeq)
}

// carriedOr is the value a reading carries, or none when it does not carry one.
func carriedOr[T any](value Carried[T], none T) T {
	if value.Carried {
		return value.Value
	}
	return none
}

func (s *Postgres) TakeDispatchRefill(ctx context.Context, tx pgx.Tx, project string) ([]string, bool, error) {
	tag, err := tx.Exec(ctx, `update dispatch_issue_refills set refilled_at = now()
		where project = $1 and refilled_at is null`, project)
	if err != nil {
		return nil, false, fmt.Errorf("take the Dispatch copy's refill mark of %s: %w", project, err)
	}
	if tag.RowsAffected() == 0 {
		return nil, false, nil
	}
	rows, err := tx.Query(ctx, `with removed as (delete from dispatch_issues where project = $1 returning key)
		select key from removed order by key`, project)
	if err != nil {
		return nil, false, fmt.Errorf("empty the Dispatch copy of %s: %w", project, err)
	}
	removed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, fmt.Errorf("empty the Dispatch copy of %s: %w", project, err)
	}
	if len(removed) > 0 {
		noteRecordWrite(ctx)
	}
	return removed, true, nil
}

func (s *Postgres) PutDispatchClaim(ctx context.Context, tx pgx.Tx, key, holder string, seq int64) error {
	if seq <= 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `insert into dispatch_claims (key, claimed_by, claim_seq) values ($1, $2, $3)
		on conflict (key) do update set claimed_by = excluded.claimed_by, claim_seq = excluded.claim_seq
		where dispatch_claims.claim_seq < excluded.claim_seq`,
		key, holder, seq)
	if err != nil {
		return fmt.Errorf("put the Dispatch claim of %s: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) DispatchIssueApplied(ctx context.Context, tx pgx.Tx, key string) (int64, error) {
	var seq int64
	err := tx.QueryRow(ctx, `select applied_seq from dispatch_issues where key = $1`, key).Scan(&seq)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read the sequence of the newest issue fact of %s the daemon applied: %w", key, err)
	}
	return seq, nil
}

func (s *Postgres) DispatchClaim(ctx context.Context, tx pgx.Tx, key string) (string, error) {
	var holder string
	err := tx.QueryRow(ctx, `select claimed_by from dispatch_claims where key = $1`, key).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the Dispatch claim of %s: %w", key, err)
	}
	return holder, nil
}

const dispatchIssueColumns = `select i.key, i.project, i.status, i.blockers, i.dispatch_seq,
	coalesce(c.claimed_by, ''), coalesce(c.claim_seq, 0), coalesce(i.parent, ''), i.labels, i.rank`

const dispatchIssueFrom = ` from dispatch_issues i left join dispatch_claims c on c.key = i.key`

const dispatchIssueWithoutMerges = dispatchIssueColumns + `, null::jsonb, null::timestamptz, null::jsonb, 0::bigint` + dispatchIssueFrom

// The local generation can advance before the daemon's status write reaches Dispatch.
const dispatchIssueWithMerges = dispatchIssueColumns + `, m.evidence, m.read_at,
	(select jsonb_object_agg(a.blocker, a.kind) from blocker_merge_acceptances a
		where a.dependent = i.key and a.generation = r.generation),
	coalesce(r.generation, 0)` + dispatchIssueFrom + `
	left join issues r on r.key = i.key
	left join blocker_merge_reads m on m.project = $2 and m.issue = i.key
		and m.dispatch_seq >= i.dispatch_seq and m.read_at >= $3
		and (r.project is distinct from $2 or m.evidence->>'localGeneration' = r.generation::text)`

func (s *Postgres) DispatchIssues(ctx context.Context, tx pgx.Tx, project string) ([]DispatchIssueRow, error) {
	mirrored, err := queryDispatchIssues(ctx, tx, dispatchIssueWithoutMerges+` where i.project = $1 order by i.key`, project)
	if err != nil {
		return nil, fmt.Errorf("list the Dispatch mirror of %s: %w", project, err)
	}
	return mirrored, nil
}

// DispatchIssuesOf reads the keys a judgement names and every key their rows wait on in one
// statement: the set is built first, from the keys and the blockers of their rows, and the rows are
// then read by primary key, so the read never scans the project's mirror.
//
// It names no project at all: a key the judgement asks for is read whatever project it is in,
// since an issue may wait on an issue of another project and a blocker whose row the judgement
// cannot read counts as unfinished for ever (blockers.Blocked), which would hold its slot back
// for good. The table is keyed by the issue alone, so a key names one row and project is the
// row's own. DispatchIssues keeps its project term, since it is the daemon's listing of its own
// project; DispatchChildren names no project either, since a parent's children may be of any.
func (s *Postgres) DispatchIssuesOf(ctx context.Context, tx pgx.Tx, keys []string) ([]DispatchIssueRow, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	const selection = ` where i.key = any(array(
		select unnest($1::text[])
		union select unnest(judged.blockers) from dispatch_issues judged where judged.key = any($1)))
		order by i.key`
	mirrored, err := s.queryDispatchIssues(ctx, tx, keys, dispatchIssueWithoutMerges+selection, dispatchIssueWithMerges+selection)
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch mirror of %v: %w", keys, err)
	}
	return mirrored, nil
}

// DispatchChildren groups the mirror's children of each of parents under the parent they name, in
// every project. A later step reads it to decide whether a parent's own first phase waits for a
// child of its own that is still open, which is a question about every child Dispatch knows of,
// recorded here or not, so it is the mirror that answers it rather than the daemon's records. A
// child of another project is a child as well: Dispatch takes a parent of any project, the
// controller tick writes such a child's row under its own project (workflowRuntime.readObserved),
// and the parent waits for it as for a child of its own (ChildOpen).
func (s *Postgres) DispatchChildren(ctx context.Context, tx pgx.Tx, parents []string) (map[string][]DispatchIssueRow, error) {
	children := make(map[string][]DispatchIssueRow, len(parents))
	if len(parents) == 0 {
		return children, nil
	}
	const selection = ` where i.parent = any($1) order by i.key`
	mirrored, err := s.queryDispatchIssues(ctx, tx, parents, dispatchIssueWithoutMerges+selection, dispatchIssueWithMerges+selection)
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch children of %v: %w", parents, err)
	}
	for _, row := range mirrored {
		children[row.Parent] = append(children[row.Parent], row)
	}
	return children, nil
}

// HasDispatchChildren answers whether the mirror holds a child of parent, in any project as
// DispatchChildren reads them, in one exists query.
func (s *Postgres) HasDispatchChildren(ctx context.Context, tx pgx.Tx, parent string) (bool, error) {
	var has bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from dispatch_issues where parent = $1)`, parent).Scan(&has); err != nil {
		return false, fmt.Errorf("read whether %s has a Dispatch child: %w", parent, err)
	}
	return has, nil
}

// WaitsEndedBy is each recorded run of project whose wait one of keys can have ended, ordered by
// key, where keys are the issues one fact wrote or mirrored (IssuesWritten, IssuesMirrored), and
// keepsSlotIn the phases where the pass's rule keeps a slot (SlotRule.KeepsSlotIn of the rule the
// pass runs). It is the one statement of when a wait ends: the pass rule runs the fact's pass in
// its own transaction where this finds a run, so the run takes its row back in the transaction
// that ended its wait, and every other fact owes its pass (admit's Admission.Apply). It finds two
// kinds:
//
//   - a run the pass gives its row back to (admit's restoreContinuations, after childrenWaits has
//     taken a parent back): an issue of project with permission for its current generation
//     (Continues) that holds no row and either stands in a phase of keepsSlotIn (read at StandsAt,
//     so a parent held before its retro stands at the retro it goes back to) or waits in
//     awaiting_children for the step it goes back to; whose blocked-by links, as its row of the
//     copy holds them, are all done (blockers.Unfinished), save in accepting, retro and merging,
//     where a link is no wait (PastReviewSlotPhase); and none of whose children by the copy is
//     open, each judged by the daemon's record of it as the pass judges it (closedByRecord, then
//     ChildOpen). A key of keys is the run itself, a child of it by the copy or a link of it the
//     copy shows done: the close of its last unfinished link, the removal of that link from its
//     own row, the close or the merge (verifying) of its last open child. A key whose close leaves
//     another link or child of the run open ends no wait;
//   - a key of keys that waits on a person (awaiting_person) with its wait answered, as
//     Issue.Answered reads it: a person's answer of the ask it waits on, their approval of the
//     design document its gate waits on, or any other act that answers the wait, which the fact
//     that applies the act writes on the root's own record (workflow's answerWait), so the root is
//     a key of that fact's.
//
// It reads the candidate runs in one statement and makes no read of the project's live records
// (LiveIssues): the keys' own rows of the copy and their records are read by primary key, and the
// project's unfinished records are searched for the runs whose links name a key only where the
// copy shows that key done, so a fact that closes nothing costs the read of its own keys' rows.
// The children of the candidates that wait in a phase are then read by the copy's parent column
// with their records, and judged in Go by the rule the pass uses (closedByRecord, ChildOpen), so
// the rule of an open child is stated once. No keys read nothing.
//
// This filters candidates without the reads the pass needs to judge them. A tree no longer live,
// a root's linger (NeedsSlot), a catch-up hold held only in memory, or a held parent's unfinished
// work or resting roots can leave a candidate waiting: one project read in that fact ends nothing.
// It can miss a run at retro or merging whose open child does not hold it, or an admitted run
// whose design gate is closed.
// Such a run takes its row back without a free slot at the next owed pass, one rest later.
func (s *Postgres) WaitsEndedBy(ctx context.Context, tx pgx.Tx, project string, keys []string, keepsSlotIn []phase.Phase) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `with done as (
			select key from dispatch_issues where key = any($2) and status = 'done'
		), named as (
			select unnest($2::text[]) as key
			union select parent from dispatch_issues where key = any($2) and parent is not null
			union select linked.key from issues linked join dispatch_issues links on links.key = linked.key
			where exists (select 1 from done) and linked.project = $1 and linked.phase <> 'done'
				and links.blockers && array(select key from done)
		)
		select run.key, false from issues run
			left join dispatch_issues links on links.key = run.key
			cross join lateral (select case when run.phase = 'held' and run.held_from is not null
				then case when run.hold_reason = $4 then 'retro' else run.held_from end
				else run.phase end as at) stands
		where run.key in (select key from named) and run.project = $1 and run.run_permit_generation = run.generation
			and run.phase <> 'done' and run.status <> all($3)
			and (stands.at = any($5) or run.phase = 'awaiting_children')
			and not exists (select 1 from slots where slots.issue = run.key)
			and (stands.at = any($6) or not exists (select 1 from unnest(links.blockers) as link (key)
				left join dispatch_issues blocker on blocker.key = link.key where blocker.status is distinct from 'done'))
		union
		select answered.key, true from issues answered
		where answered.key = any($2) and answered.project = $1 and answered.run_permit_generation = answered.generation
			and answered.phase = 'awaiting_person' and answered.awaiting_answered_at is not null and answered.status <> all($3)
		order by 1`, project, keys, OutOfWorkflowStatuses, string(HoldForChildren), keepsSlotIn, pastReviewSlotPhases[:])
	if err != nil {
		return nil, fmt.Errorf("read the runs of %s whose wait %v ended: %w", project, keys, err)
	}
	type candidate struct {
		key      string
		answered bool
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		return c, row.Scan(&c.key, &c.answered)
	})
	if err != nil {
		return nil, fmt.Errorf("read the runs of %s whose wait %v ended: %w", project, keys, err)
	}
	var waiting []string
	for _, c := range candidates {
		if !c.answered {
			waiting = append(waiting, c.key)
		}
	}
	children, err := s.DispatchChildren(ctx, tx, waiting)
	if err != nil {
		return nil, err
	}
	var childKeys []string
	for _, rows := range children {
		for _, row := range rows {
			childKeys = append(childKeys, row.Key)
		}
	}
	recorded, err := s.IssuesOf(ctx, tx, project, childKeys)
	if err != nil {
		return nil, err
	}
	records := make(map[string]*Issue, len(recorded))
	for i := range recorded {
		records[recorded[i].Key] = &recorded[i]
	}
	var runs []string
	for _, c := range candidates {
		open := slices.ContainsFunc(children[c.key], func(row DispatchIssueRow) bool {
			kept := records[row.Key]
			return !closedByRecord(row, kept) && ChildOpen(row, kept)
		})
		if c.answered || !open {
			runs = append(runs, c.key)
		}
	}
	return runs, nil
}

func (s *Postgres) queryDispatchIssues(ctx context.Context, tx pgx.Tx, keys []string, plain, withEvidence string) ([]DispatchIssueRow, error) {
	if !s.BlockerMergesEnabled() {
		return queryDispatchIssues(ctx, tx, plain, keys)
	}
	return queryDispatchIssues(ctx, tx, withEvidence, keys, s.blockerMergeProject, s.blockerMergeNow().Add(-s.blockerMergeMaxAge))
}

// queryDispatchIssues is every row of the copy query selects with args, in its order; an empty
// list of blockers or labels reads as an empty list.
func queryDispatchIssues(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]DispatchIssueRow, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var mirrored []DispatchIssueRow
	for rows.Next() {
		var row DispatchIssueRow
		var readAt *time.Time
		if err := rows.Scan(&row.Key, &row.Project, &row.Status, &row.Blockers, &row.Seq,
			&row.ClaimedBy, &row.ClaimSeq, &row.Parent, &row.Labels, &row.Rank,
			&row.Merge, &readAt, &row.Accepted, &row.AcceptedGeneration); err != nil {
			return nil, err
		}
		if row.Merge != nil {
			row.Merge.Issue, row.Merge.ReadAt = row.Key, *readAt
		}
		mirrored = append(mirrored, row)
	}
	return mirrored, rows.Err()
}
