package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// PodRelease is one release of an issue pod.
type PodRelease struct {
	// ID is the row's own id, which the store fills.
	ID int64
	// Project and Issue name the pod.
	Project string
	Issue   string
	// Generation is the issue's generation at the release.
	Generation uint64
	// At is when the release completed.
	At time.Time
	// Release is the id of the release's mark (issue_releases.id) the record stands for,
	// pod_releases.issue_release_id; zero for a record that names no mark. Where it is zero,
	// RecordPodRelease names the issue's mark it locks, if one stands. A release is recorded once
	// per mark (RecordPodRelease), and a record read back names the mark it was written with.
	Release int64
}

// PodHold is one streak of the idle rule keeping a pod past the idle period for one reason:
// when the rule first read that reason for that pod, when it last did, and how many passes it
// has made. Holds are what tell a deployment whether release is working: a pod held for
// background work is working as designed, and one held by an old image or an unsent report is
// not. A streak is one row because a pod can be held for days and the tick runs every minute,
// which would otherwise be 1,440 rows a day saying the same thing.
//
// A streak ends when the pod is released (RecordPodRelease), when the rule reads another reason
// for that pod, when a pass of the rule holds it for no reason worth a row (EndPodHoldStreaks), and
// when a project release deletes the pod (internal/daemon's stopAndDelete, through
// EndPodHoldStreaks): the next pass of that reason then opens a streak of its own, with its own
// FirstAt and Passes. That is what makes the rows of a window the holds of that window, rather
// than one row per pod and reason carrying every hold there has ever been.
type PodHold struct {
	ID      int64
	Project string
	Issue   string
	// Reason is the idle rule's own name for what held the pod (workflow.IdleHold's String).
	// Detail is what that one word leaves out, empty for a reason that has nothing to add: a
	// background-work hold carries the kinds the session reported, which is what separates a pod
	// kept by a subagent from one kept by a background job. The reason itself stays the rule's
	// own word, so a reader can group holds by it.
	Reason string
	Detail string
	// FirstAt is the first pass of the streak and At the newest; Passes counts them. A streak
	// still running reads in every window whose end is at or after At, FirstAt and Passes
	// included, so a reader sees how long a pod has been held rather than only that it is.
	FirstAt time.Time
	At      time.Time
	Passes  int64
}

// RecordPodRelease writes one release and answers the row's id. It ends every hold streak of that
// pod: the pod is gone, so whatever was keeping it is over.
//
// The transaction locks the mark `for update` before it inserts the release's row.
//
// The record is the mark's one-way step: the row it inserts names the release's mark
// (pod_releases.issue_release_id). The teardown records the release once the runtime has answered
// it without an error, before the teardown's own later steps (internal/daemon's releaseIssue), so
// a mark that a record names is a release whose pod is gone. A teardown that runs again after one
// of those steps failed reads it: IssueRelease answers ReleaseActs and the runtime is not asked
// again, and a cancel refuses the mark (CancelIssueRelease). A step of the runtime that fails
// after the pod is gone comes before the record; the mark's commit (CommitIssueRelease) keeps
// that release from being cancelled.
//
// A record names the mark rel.Release names, or, where that is zero, the issue's mark it locks. A
// record with neither names no mark, as a record a test writes alone does, and each such call
// writes a row. A mark is recorded once (pod_releases_one_per_issue_release): the teardown records
// the release and clears the mark in transactions of their own, so a teardown that failed, or
// whose daemon died, between the two runs again and records the release again. That second record
// takes the record that names the mark, under the mark's lock, and writes nothing: it answers the
// first record's id with wrote false and ends no streak. The index and the insert's `on conflict`
// are the second guard, for a record whose mark no longer stands. wrote is true where this call
// wrote the row, which a record that names no mark always does.
func (s *Store) RecordPodRelease(ctx context.Context, rel PodRelease) (id int64, wrote bool, err error) {
	if rel.Project == "" || rel.Issue == "" {
		return 0, false, errors.New("a pod release record needs its project and issue")
	}
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		id, wrote = 0, false
		var mark int64
		err := tx.QueryRow(ctx, `select id from issue_releases where project = $1 and issue = $2 for update`,
			rel.Project, rel.Issue).Scan(&mark)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lock the release mark: %w", err)
		}
		named := rel.Release
		if named == 0 {
			named = mark
		}
		err = tx.QueryRow(ctx, `insert into pod_releases (project, issue, generation, at, issue_release_id)
			values ($1, $2, $3, $4, nullif($5::bigint, 0))
			on conflict (issue_release_id) where issue_release_id is not null do nothing returning id`,
			rel.Project, rel.Issue, int64(rel.Generation), rel.At, named).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return tx.QueryRow(ctx, `select id from pod_releases where issue_release_id = $1`, named).Scan(&id)
		}
		if err != nil {
			return err
		}
		wrote = true
		return endPodHoldStreaks(ctx, tx, rel.Project, rel.Issue, "")
	})
	if err != nil {
		return 0, false, fmt.Errorf("record the release of %s: %w", rel.Issue, err)
	}
	return id, wrote, nil
}

// RecordPodHold records one pass of the idle rule that kept a pod past the idle period, as the
// first pass of a streak or as another pass of the one that is running: the row is keyed by the
// pod and the rule's reason, so a reason read again only moves the streak's end on and counts
// the pass. greatest keeps At the newest pass read, so a pass recorded out of order never moves
// the streak's end backwards.
//
// Every streak of that pod under another reason ends in the same transaction: the rule reads one
// reason per pass — the first condition that held the pod — so a pass that reads a new reason is
// a pass that no longer reads the old one.
func (s *Store) RecordPodHold(ctx context.Context, hold PodHold) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return RecordPodHoldTx(ctx, tx, hold)
	}); err != nil {
		return fmt.Errorf("record the hold of %s: %w", hold.Issue, err)
	}
	return nil
}

// RecordPodHoldTx records hold inside the caller's transaction.
func RecordPodHoldTx(ctx context.Context, tx pgx.Tx, hold PodHold) error {
	if hold.Project == "" || hold.Issue == "" || hold.Reason == "" {
		return errors.New("a pod hold record needs its project, issue and reason")
	}
	if err := endPodHoldStreaks(ctx, tx, hold.Project, hold.Issue, hold.Reason); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `insert into pod_holds (project, issue, reason, detail, first_at, at, passes)
		values ($1, $2, $3, $4, $5, $5, 1)
		on conflict (project, issue, reason) where not ended do update
		set detail = excluded.detail, at = greatest(pod_holds.at, excluded.at), passes = pod_holds.passes + 1`,
		hold.Project, hold.Issue, hold.Reason, hold.Detail, hold.At)
	return err
}

// EndPodHoldStreaks ends every hold streak of a pod: the daemon's own call for a pass of the
// idle rule that held the pod for no reason worth a row — it was released, it is not idle yet,
// or it has no pod at all — after which the next pass that does read a reason opens a streak of
// its own. A pass that reads a reason records it instead (RecordPodHold), which ends the
// streaks of every other reason in the same transaction. The project release calls it too, for each
// pod it deletes (internal/daemon's stopAndDelete).
func (s *Store) EndPodHoldStreaks(ctx context.Context, project, issue string) error {
	if project == "" || issue == "" {
		return errors.New("ending a pod's hold streaks needs its project and issue")
	}
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return endPodHoldStreaks(ctx, tx, project, issue, "")
	}); err != nil {
		return fmt.Errorf("end the hold streaks of %s: %w", issue, err)
	}
	return nil
}

// OpenPodHold is whether a hold streak of the pod is running. The release of a pod no claim owns
// needs it before it opens its decision transaction, because an issue whose Sandbox the runtime
// no longer holds still has a streak to end. The answer bounds a write and nothing else: a pod
// with no streak is left alone, since an update that matches no row costs a write transaction all
// the same.
func (s *Store) OpenPodHold(ctx context.Context, project, issue string) (bool, error) {
	return ReadOnly(ctx, s.pool, "read whether a hold streak of "+issue+" is running", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return openPodHold(ctx, tx, project, issue)
	})
}

// openPodHold is the question that both OpenPodHold and readIdleView ask, through the transaction
// they each own. One predicate for both keeps a view's Holding and this answer from reading two
// different questions.
func openPodHold(ctx context.Context, tx pgx.Tx, project, issue string) (bool, error) {
	var holding bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from pod_holds where project = $1 and issue = $2 and not ended)`,
		project, issue).Scan(&holding); err != nil {
		return false, fmt.Errorf("read whether a hold streak of %s is running: %w", issue, err)
	}
	return holding, nil
}

const podHoldColumns = `id, project, issue, reason, detail, first_at, at, passes`

func scanPodHold(row pgx.Row, hold *PodHold) error {
	return row.Scan(&hold.ID, &hold.Project, &hold.Issue, &hold.Reason, &hold.Detail, &hold.FirstAt, &hold.At, &hold.Passes)
}

// StandingPodHoldsTx is the standing hold of each pod of project, keyed by its issue, read
// through the caller's transaction: the hold streak of that pod that no pass, release or other
// reason has ended. The state route reads it in its own snapshot, so the holds it shows and every
// other fact of that state come from one moment, and it is one statement for the whole project
// rather than one read per issue.
//
// A pod holds one running streak at most, because RecordPodHold ends every other reason's
// streak in the transaction that records a reason. The rows that were running when
// 20261102154500_pod_hold_streaks gave a streak its end were all left running, one per reason a
// pod was ever held for, so a pod may still carry more than one; the read answers the streak of
// the newest pass, which is the reason the rule read last. A row's detail is answered whole:
// what of it a reader is shown is that reader's to cut.
func (s *Store) StandingPodHoldsTx(ctx context.Context, tx pgx.Tx, project string) (map[string]PodHold, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select distinct on (issue) `+podHoldColumns+`
		from pod_holds where project = $1 and not ended order by issue, at desc, id desc`, project)
	if err != nil {
		return nil, fmt.Errorf("read the standing pod holds of %s: %w", project, err)
	}
	defer rows.Close()
	holds := map[string]PodHold{}
	for rows.Next() {
		var h PodHold
		if err := scanPodHold(rows, &h); err != nil {
			return nil, fmt.Errorf("read the standing pod holds of %s: %w", project, err)
		}
		holds[h.Issue] = h
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the standing pod holds of %s: %w", project, err)
	}
	return holds, nil
}

// StandingPodHoldTx reads one issue's hold using the same newest-pass rule as StandingPodHoldsTx.
func (s *Store) StandingPodHoldTx(ctx context.Context, tx pgx.Tx, project, issue string) (PodHold, bool, error) {
	var hold PodHold
	err := scanPodHold(tx.QueryRow(ctx, `select `+podHoldColumns+`
		from pod_holds where project = $1 and issue = $2 and not ended order by at desc, id desc limit 1`,
		project, issue), &hold)
	if errors.Is(err, pgx.ErrNoRows) {
		return PodHold{}, false, nil
	}
	if err != nil {
		return PodHold{}, false, fmt.Errorf("read the standing pod hold of %s: %w", issue, err)
	}
	return hold, true, nil
}

// endPodHoldStreaks marks the running streaks of the pod ended through the caller's transaction.
// A streak already ended is left as it is, so its first_at, at and passes stay what the passes
// of that streak made them.
func endPodHoldStreaks(ctx context.Context, tx pgx.Tx, project, issue, except string) error {
	_, err := tx.Exec(ctx, `update pod_holds set ended = true
		where project = $1 and issue = $2 and reason <> $3 and not ended`, project, issue, except)
	return err
}
