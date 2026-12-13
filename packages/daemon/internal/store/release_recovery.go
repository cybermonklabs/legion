package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The workflow owns lifecycle, generation and start coverage; the store owns the atomic debt.
type ReleaseRecoveryRow func(ctx context.Context, tx pgx.Tx, c supervise.Claim, run IssueRun, held int64) (row IdleReleaseRow, owed bool, err error)

type StandingReleaseMark struct {
	Issue     string
	Tree      string
	Committed bool
	Recorded  bool
}

func (s *Store) StandingReleaseMarks(ctx context.Context, project string) ([]StandingReleaseMark, error) {
	return ReadOnly(ctx, s.pool, "read the standing release marks of "+project, func(ctx context.Context, tx pgx.Tx) ([]StandingReleaseMark, error) {
		rows, err := tx.Query(ctx, `select m.issue, coalesce(i.tree, ''), m.committed,
			exists (select 1 from pod_releases p where p.issue_release_id = m.id)
			from issue_releases m left join issues i on i.key = m.issue
			where m.project = $1 order by m.issue`, project)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (StandingReleaseMark, error) {
			var m StandingReleaseMark
			err := row.Scan(&m.Issue, &m.Tree, &m.Committed, &m.Recorded)
			return m, err
		})
	})
}

func (s *Store) IssuesWithReleasedClaims(ctx context.Context, project string) ([]string, error) {
	return ReadOnly(ctx, s.pool, "read the issues with released claims of "+project, func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select distinct issue from claims where project = $1 and not retired and state = $2 and suspended_by = $3 order by issue`,
			project, string(supervise.StateSuspended), string(supervise.SuspendedByReleased))
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

// RecoverIssueRelease joins its caller's transaction so teardown can retain the mark's provenance
// until the recovery starts and its final clear or settle commit together. finishing is only for
// that teardown's completion; boot recovery leaves standing marks to their cancel or teardown.
//
// A later unowned release must not hide a pause stop: it took a pod, not this claim's suspension.
func (s *Store) RecoverIssueRelease(ctx context.Context, project, issue string, finishing bool, at time.Time, build ReleaseRecoveryRow) (int, error) {
	if project == "" || issue == "" || build == nil || at.IsZero() {
		return 0, errors.New("recovering the claims a release suspended needs the project, the issue, the row builder and the moment")
	}
	var queued int
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		queued = 0
		if err := treelifecycle.Serialize(ctx, tx); err != nil {
			return err
		}
		lock := " for share"
		if finishing {
			lock = " for update"
		}
		var suspended []string
		err := tx.QueryRow(ctx, `select suspended from issue_releases where project = $1 and issue = $2`+lock,
			project, issue).Scan(&suspended)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			suspended = nil
		case err != nil:
			return fmt.Errorf("lock the release mark of %s: %w", issue, err)
		case !finishing:
			return nil
		}
		candidates, err := recoveryCandidates(ctx, tx, project, issue, suspended)
		if err != nil || len(candidates) == 0 {
			return err
		}
		var run IssueRun
		var generation, treeGeneration int64
		err = tx.QueryRow(ctx, `select tree, generation, tree_generation from issues where key = $1`, issue).
			Scan(&run.Tree, &generation, &treeGeneration)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s for the recovery of its released claims: %w", issue, err)
		}
		run.Generation, run.TreeGeneration = uint64(generation), uint64(treeGeneration)
		if err := LockIssueForPause(ctx, tx, issue); err != nil {
			return err
		}
		held, open, err := LockOpenPauseByTokenTx(ctx, tx, project)
		if err != nil {
			return err
		}
		var pause int64
		if open {
			pause = held.ID
		}
		records := &PodRecords{store: s, project: project}
		for _, c := range candidates {
			exists, err := startQueued(ctx, tx, issue, c.Token, run.StartOf(issue, c.Role))
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			row, owed, err := build(ctx, tx, c, run, pause)
			if err != nil {
				return fmt.Errorf("build the recovery of %s's claim %s: %w", issue, c.Token, err)
			}
			if !owed {
				continue
			}
			if open {
				taken, err := heldRecoveryLaunch(ctx, tx, records, held, c, at)
				if err != nil {
					return err
				}
				if !taken {
					continue
				}
			} else {
				worker, err := s.workerClaimTx(ctx, tx, project, issue, c.Role)
				if err != nil {
					return err
				}
				if OwnsBackstop(c.Token, worker) {
					if err := CancelPodBackstops(ctx, tx, project, issue, c.Role); err != nil {
						return err
					}
				}
			}
			if _, err := insertOutboxRow(ctx, tx, project, issue, row); err != nil {
				return err
			}
			queued++
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("recover the claims a release of %s suspended: %w", issue, err)
	}
	return queued, nil
}

func heldRecoveryLaunch(ctx context.Context, tx pgx.Tx, records *PodRecords, held Pause, c supervise.Claim, at time.Time) (bool, error) {
	first, err := RecordPauseStopTx(ctx, tx, PauseStopRecord{Pause: held, Stop: PauseStopClaim{Claim: c.Token, Tree: c.Tree,
		Issue: c.Issue, Role: c.Role, Generation: c.Generation}, At: at, LaunchOwed: true})
	if err != nil {
		return false, err
	}
	if first {
		if _, err := CloseRoleOpenResumeTx(ctx, tx, records.project, c.Issue, c.Token, at); err != nil {
			return false, err
		}
	}
	return records.TakePodWake(ctx, tx, c.Issue, c.Role, c.Token, pods.WakePause, at, held.ID)
}

func recoveryCandidates(ctx context.Context, tx pgx.Tx, project, issue string, suspended []string) ([]supervise.Claim, error) {
	if suspended == nil {
		suspended = []string{}
	}
	candidates, err := readClaims(ctx, tx, `
		where c.project = $1 and c.issue = $2 and c.state = $4 and c.suspended_by = $5
		and not coalesce((select s.ended_as = $6 and s.ended_at > coalesce(c.last_ready, '-infinity'::timestamptz)
			from project_pause_stops s where s.claim = c.token order by s.id desc limit 1), false)
		and (c.token = any($3)
			or exists (select 1 from pod_releases r where r.project = $1 and r.issue = $2
				and c.token = any(string_to_array(nullif(r.claims, ''), ',')))
			or exists (select 1 from pod_releases r where r.project = $1 and r.issue = $2
				and r.claims = '' and c.role = any(string_to_array(nullif(r.roles, ''), ',')))
			or exists (select 1 from pod_release_give_ups g where g.project = $1 and g.issue = $2))`,
		project, issue, suspended, string(supervise.StateSuspended), string(supervise.SuspendedByReleased), string(PauseStopStopped))
	if err != nil {
		return nil, fmt.Errorf("read the recovery candidates of %s: %w", issue, err)
	}
	return candidates, nil
}
