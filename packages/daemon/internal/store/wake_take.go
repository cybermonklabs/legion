package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

func (s *Store) TakePodWake(ctx context.Context, project, issue string, token claim.Token, role claim.Role, kind string, at time.Time, mark int64) (bool, error) {
	records := &PodRecords{store: s, project: project}
	var taken bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		pause, _, err := records.PauseOfWake(ctx, tx, issue, token, mark)
		if err != nil {
			return err
		}
		taken, err = records.TakePodWake(ctx, tx, issue, token, role, kind, at, pause)
		return err
	})
	return taken, err
}

type DeliveryWake struct {
	Taken           bool
	InRelease       bool
	StartQueued     bool
	NotReleased     bool
	OpenResumePause int64
	WakeStartQueued bool
}

func (s *Store) TakeDeliveryWake(ctx context.Context, project, issue string, token claim.Token, role claim.Role, generation uint64, at time.Time, mark int64) (DeliveryWake, error) {
	records := &PodRecords{store: s, project: project}
	var wake DeliveryWake
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		wake = DeliveryWake{}
		var err error
		if wake.InRelease, err = lockReleaseMark(ctx, tx, project, issue); err != nil || wake.InRelease {
			return err
		}
		if role == claim.RoleMerger {
			if wake.StartQueued, err = SignOffStartQueued(ctx, tx, issue, token, generation); err != nil || wake.StartQueued {
				return err
			}
		}
		_, _, open, err := openPodResume(ctx, tx, project, issue, token)
		if err != nil {
			return err
		}
		if !open {
			if wake.StartQueued, err = StartQueuedTx(ctx, tx, issue, token, generation); err != nil || wake.StartQueued {
				return err
			}
		}
		held, _, err := records.PauseOfWake(ctx, tx, issue, token, mark)
		if err != nil {
			return err
		}
		var released bool
		err = tx.QueryRow(ctx, `select state = 'suspended' and suspended_by = 'released' from claims
			where project = $1 and token = $2 for update`, project, string(token)).Scan(&released)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read whether %s is still released: %w", token, err)
		}
		if wake.NotReleased = !released; wake.NotReleased {
			return nil
		}
		if wake.Taken, err = records.TakePodWake(ctx, tx, issue, token, role, pods.WakeDelivery, at, held); err != nil || wake.Taken {
			return err
		}
		_, pause, open, err := openPodResume(ctx, tx, project, issue, token)
		if err != nil || !open {
			return err
		}
		wake.OpenResumePause = pause
		wake.WakeStartQueued, err = wakeStartQueued(ctx, tx, issue, token, generation)
		return err
	})
	return wake, err
}

const resumeStartRow = `outbox.kind = 'supervise' and outbox.payload->>'op' = 'start'
	and coalesce(outbox.payload->>'phase', '') = '' and coalesce(outbox.payload->>'needsSlot', '') <> 'true'`

const wakeStartRow = resumeStartRow + ` and coalesce(outbox.payload->>'wakeKind', '') <> ''`

func ownTokenSQL(project, issue, role string) string {
	return `'legion-' || ` + project + ` || '-' || lower(` + issue + `) || '-' || ` + role
}

func startNamesClaim(token string) string {
	return `(outbox.payload->>'claim' = ` + token + ` or (coalesce(outbox.payload->>'claim', '') = '' and ` + token + ` = ` + string(startOwnTokenSQL) + `))`
}

var startOwnTokenSQL = builtSQL(ownTokenSQL("lower(split_part(outbox.issue, '-', 1))", "outbox.issue", "coalesce(outbox.payload->>'role', '')"))

func startNamesClaimIn(tokens string) string {
	return `(outbox.payload->>'claim' = any(` + tokens + `) or (coalesce(outbox.payload->>'claim', '') = ''
		and ` + string(startOwnTokenSQL) + ` = any(` + tokens + `)))`
}

func (p *PodRecords) StartQueued(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, generation uint64) (bool, error) {
	return StartQueuedTx(ctx, tx, issue, token, generation)
}

func StartQueuedTx(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, generation uint64) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and `+resumeStartRow+`
		and coalesce(outbox.payload->>'checkLook', '') = '' and coalesce(outbox.payload->>'news', '') <> 'true'
		and payload @> jsonb_build_object('generation', $3::bigint) and `+startNamesClaim("$2")+`)`,
		issue, string(token), int64(generation)).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether a start of %s's claim %s is queued: %w", issue, token, err)
	}
	return queued, nil
}

func SignOffStartQueued(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, generation uint64) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1
		and kind = 'supervise' and payload->>'op' = 'start'
		and payload @> jsonb_build_object('role', 'merger', 'afterSignOff', true, 'generation', $3::bigint)
		and `+startNamesClaim("$2")+`)`, issue, string(token), int64(generation)).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether a marked merger start of %s's claim %s is queued: %w", issue, token, err)
	}
	return queued, nil
}

func wakeStartQueued(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, generation uint64) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and `+wakeStartRow+`
		and payload @> jsonb_build_object('generation', $3::bigint) and `+startNamesClaim("$2")+`)`,
		issue, string(token), int64(generation)).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether a wake's start of %s's claim %s is queued: %w", issue, token, err)
	}
	return queued, nil
}

func lockReleaseMark(ctx context.Context, tx pgx.Tx, project, issue string) (bool, error) {
	var one int
	err := tx.QueryRow(ctx, `select 1 from issue_releases where project = $1 and issue = $2 for share`,
		project, issue).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock the release mark of %s: %w", issue, err)
	}
	return true, nil
}

func (p *PodRecords) TakePodWake(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, role claim.Role, kind string, at time.Time, pause int64) (bool, error) {
	if _, err := lockReleaseMark(ctx, tx, p.project, issue); err != nil {
		return false, err
	}
	var release int64
	if pause == 0 {
		var err error
		if release, err = LatestPodRelease(ctx, tx, p.project, issue); err != nil {
			return false, err
		}
	}
	_, taken, err := RecordPodWakeTx(ctx, tx, PodResume{Release: release, Project: p.project, Issue: issue,
		Role: string(role), Claim: string(token), Kind: kind, At: at, Pause: pause})
	if err != nil || !taken {
		return false, err
	}
	return true, CancelPodBackstops(ctx, tx, p.project, issue, token)
}

func (p *PodRecords) PauseOfWake(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, mark int64) (held, stopping int64, err error) {
	if _, err := lockReleaseMark(ctx, tx, p.project, issue); err != nil {
		return 0, 0, err
	}
	open, _, err := LockOpenPauseByTokenTx(ctx, tx, p.project)
	if err != nil {
		return 0, 0, err
	}
	if err := lockStandingPausePodHold(ctx, tx, p.project, issue); err != nil {
		return 0, 0, err
	}
	if stopping, err = StoppingPauseTx(ctx, tx, p.project, issue, token); err != nil {
		return 0, 0, err
	}
	return cmp.Or(open.ID, mark, stopping), stopping, nil
}

func lockStandingPausePodHold(ctx context.Context, tx pgx.Tx, project, issue string) error {
	if _, err := tx.Exec(ctx, `select 1 from project_pause_pod_holds where lower(project) = $1 and issue = $2
		and ended_at is null for share`, project, issue); err != nil {
		return fmt.Errorf("lock the pause hold of %s's pod: %w", issue, err)
	}
	return nil
}

func (p *PodRecords) LockReleaseMark(ctx context.Context, tx pgx.Tx, issue string) error {
	_, err := lockReleaseMark(ctx, tx, p.project, issue)
	return err
}

func (p *PodRecords) ClosePodGoneResume(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (newest int64, closed bool, err error) {
	if _, err := lockReleaseMark(ctx, tx, p.project, issue); err != nil {
		return 0, false, err
	}
	if newest, err = newestPodRelease(ctx, tx, p.project, issue); err != nil {
		return 0, false, err
	}
	tag, err := tx.Exec(ctx, `update pod_resumes r set closed_at = now()
		where r.project = $1 and r.issue = $2 and r.claim = $3 and r.first_turn_at is null and r.closed_at is null
		and (r.seen_release < $4 or exists (select 1 from pod_release_give_ups g
			where g.project = $1 and g.issue = $2 and g.at > r.at))`, p.project, issue, string(token), newest)
	if err != nil {
		return 0, false, fmt.Errorf("close the stale resume of %s's claim %s: %w", issue, token, err)
	}
	if tag.RowsAffected() == 0 {
		return 0, false, nil
	}
	return newest, true, nil
}
