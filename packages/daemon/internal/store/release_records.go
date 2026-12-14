package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// PodRelease is one release of an issue pod no claim owns: the run it released and when.
type PodRelease struct {
	// ID is the row's own id, which the store fills.
	ID int64
	// Project and Issue name the pod.
	Project string
	Issue   string
	// Generation is the issue's generation at the release.
	Generation uint64
	// Roles and Claims are the roles and tokens of the claims the release suspended. The release of
	// a pod no claim owns suspends none, so both are empty for every release this daemon records;
	// the columns stay because a rollback runs the release before over this table.
	Roles  []string
	Claims []string
	// At is when the release completed.
	At time.Time
	// BundleBytes is pod_releases.bundle_bytes, which no release writes any more but zero; the
	// column stays for the same rollback.
	BundleBytes int
	// Release is the id of the release's mark (issue_releases.id) the record stands for,
	// pod_releases.issue_release_id; zero for a record that names no mark. Where it is zero,
	// RecordPodRelease names the issue's mark it locks, if one stands. A release is recorded once
	// per mark.
	Release int64
}

// PodHold is one streak of the pod rule keeping a pod past the quiet period for one reason: when
// the rule first read that reason for that pod, when it last did, and how many passes it has made.
// A streak is one row because a pod can be held for days and the tick runs every minute, which
// would otherwise be 1,440 rows a day saying the same thing.
//
// A streak ends when the pod is released (RecordPodRelease), when the rule reads another reason
// for that pod, and when a pass of the rule holds it for no reason worth a row
// (EndPodHoldStreaks): the next pass of that reason then opens a streak of its own, with its own
// FirstAt and Passes.
type PodHold struct {
	ID      int64
	Project string
	Issue   string
	// Reason is the pod rule's own name for what held the pod (workflow.IdleHold's String).
	// Detail is what that one word leaves out, empty for a reason that has nothing to add. The
	// reason itself stays the rule's own word, so a reader can group holds by it.
	Reason string
	Detail string
	// FirstAt is the first pass of the streak and At the newest; Passes counts them.
	FirstAt time.Time
	At      time.Time
	Passes  int64
}

// RecordPodRelease writes one release and answers the row's id. It ends every hold streak of that
// pod: the pod is gone, so whatever was keeping it is over.
//
// The record is the mark's one-way step: the row it inserts names the release's mark
// (pod_releases.issue_release_id). The teardown records the release once the runtime has answered
// it without an error, before the teardown's own later steps (internal/daemon's releaseIssue), so
// a mark that a record names is a release whose pod is gone. A teardown that runs again after one
// of those steps failed reads it: IssueRelease answers ReleaseActs and the runtime is not asked
// again, and a cancel refuses the mark (CancelIssueRelease).
//
// A mark is recorded once (pod_releases_one_per_issue_release): a teardown that failed between the
// record and the clear of the mark runs again and records the release again, and that second record
// finds the first under the mark's lock and writes nothing: it answers the first record's id with
// wrote false. wrote is true where this call wrote the row, which a record that names no mark always
// does.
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
		err = tx.QueryRow(ctx, `insert into pod_releases (project, issue, generation, roles, claims, at, bundle_bytes, issue_release_id)
			values ($1, $2, $3, $4, $5, $6, $7, nullif($8::bigint, 0))
			on conflict (issue_release_id) where issue_release_id is not null do nothing returning id`,
			rel.Project, rel.Issue, int64(rel.Generation), strings.Join(rel.Roles, ","), strings.Join(rel.Claims, ","),
			rel.At, rel.BundleBytes, named).Scan(&id)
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

// RecordPodHold records one pass of the pod rule that kept a pod past the quiet period, as the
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

// EndPodHoldStreaks ends every hold streak of a pod: the daemon's own call for a pass of the pod
// rule that held the pod for no reason worth a row — it was released, it is not quiet yet, or it
// has no pod at all — after which the next pass that does read a reason opens a streak of its own.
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
// no longer holds still has a streak to end. The answer bounds a write and nothing else.
func (s *Store) OpenPodHold(ctx context.Context, project, issue string) (bool, error) {
	return ReadOnly(ctx, s.pool, "read whether a hold streak of "+issue+" is running", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return openPodHold(ctx, tx, project, issue)
	})
}

// openPodHold is the question that both OpenPodHold and readIdleView ask, through the transaction
// they each own, so a view's Holding and this answer read one question.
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
// other fact of that state come from one moment.
//
// A pod holds one running streak at most, because RecordPodHold ends every other reason's streak
// in the transaction that records a reason; rows older than that rule may leave more than one, and
// the read answers the streak of the newest pass.
func (s *Store) StandingPodHoldsTx(ctx context.Context, tx pgx.Tx, project string) (map[string]PodHold, error) {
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
