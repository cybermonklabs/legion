package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type PodRelease struct {
	ID          int64
	Project     string
	Issue       string
	PodUID      string
	Generation  uint64
	Roles       []string
	Claims      []string
	At          time.Time
	BundleBytes int
	WakeTask    func(kind, detail, task string) string
	Release     int64
}

type PodResume struct {
	ID          int64
	Release     int64
	Project     string
	Issue       string
	Role        string
	Claim       string
	Kind        string
	At          time.Time
	ClockAt     time.Time
	Pause       int64
	PodReadyAt  time.Time
	FirstTurnAt time.Time
	Stuck       bool
}

type PodHold struct {
	ID      int64
	Project string
	Issue   string
	Reason  string
	Detail  string
	FirstAt time.Time
	At      time.Time
	Passes  int64
}

type PodReleaseRecords struct {
	Releases []PodRelease
	Resumes  []PodResume
	Holds    []PodHold
}

func (s *Store) RecordPodRelease(ctx context.Context, rel PodRelease) (id int64, wrote bool, err error) {
	if rel.Project == "" || rel.Issue == "" {
		return 0, false, errors.New("a pod release record needs its project and issue")
	}
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		id, wrote = 0, false
		named, last, recorded, err := lockMarkForRecord(ctx, tx, rel.Project, rel.Issue, rel.Release)
		if err != nil {
			return err
		}
		if recorded != 0 {
			id = recorded
			return nil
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
		rows, err := tx.Query(ctx, `with pointed as (update pod_resumes r set release_id = case when r.pause_id is null then $3::bigint else 0 end,
			seen_release = $3, at = greatest(r.at, $4), clock_at = greatest(r.clock_at, $4)
			from issue_releases m where m.project = $1 and m.issue = $2 and `+wakeTakenUnderMark+`
			returning r.claim)
			select distinct claim from pointed`,
			rel.Project, rel.Issue, id, rel.At)
		if err != nil {
			return fmt.Errorf("point the wakes taken during the release at it: %w", err)
		}
		woken, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("point the wakes taken during the release at it: %w", err)
		}
		if err := retellWakesUnderRelease(ctx, tx, rel.Issue, woken, last, rel.WakeTask); err != nil {
			return err
		}
		if err := s.queuePodReleased(ctx, tx, rel, named); err != nil {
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

func (s *Store) SettleUnrecordedRelease(ctx context.Context, rel PodRelease) (recorded bool, unqueued, err error) {
	if rel.Project == "" || rel.Issue == "" {
		return false, nil, errors.New("settling the wakes of an unrecorded release needs its project and issue")
	}
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		recorded, unqueued = false, nil
		named, last, record, err := lockMarkForRecord(ctx, tx, rel.Project, rel.Issue, rel.Release)
		if err != nil {
			return err
		}
		if record != 0 {
			recorded = true
			return nil
		}
		rows, err := tx.Query(ctx, `with settled as (update pod_resumes r set release_id = 0,
			at = greatest(r.at, $3), clock_at = greatest(r.clock_at, $3)
			from issue_releases m where m.project = $1 and m.issue = $2 and `+wakeTakenUnderMark+`
			returning r.claim)
			select distinct claim from settled`,
			rel.Project, rel.Issue, rel.At)
		if err != nil {
			return fmt.Errorf("settle the wakes taken during the release: %w", err)
		}
		woken, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("settle the wakes taken during the release: %w", err)
		}
		if err := retellWakesUnderRelease(ctx, tx, rel.Issue, woken, last, rel.WakeTask); err != nil {
			return err
		}
		if err := endPodHoldStreaks(ctx, tx, rel.Project, rel.Issue, ""); err != nil {
			return err
		}
		unqueued = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			return s.queuePodReleased(ctx, tx, rel, named)
		})
		if err := recordReleaseGiveUp(ctx, tx, rel.Project, rel.Issue, rel.At); err != nil {
			return err
		}
		return deleteIssueRelease(ctx, tx, rel.Project, rel.Issue)
	})
	if err != nil {
		return false, nil, fmt.Errorf("settle the wakes of the unrecorded release of %s: %w", rel.Issue, err)
	}
	return recorded, unqueued, nil
}

const wakeTakenUnderMark = `r.project = m.project and r.issue = m.issue
	and r.id > m.wake_row and (m.kind = 'unowned' or r.claim = any(m.suspended)) and r.first_turn_at is null and r.closed_at is null`

func lockMarkForRecord(ctx context.Context, tx pgx.Tx, project, issue string, release int64) (named, last, recorded int64, err error) {
	var mark int64
	err = tx.QueryRow(ctx, `select id, last_row from issue_releases where project = $1 and issue = $2 for update`,
		project, issue).Scan(&mark, &last)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, 0, fmt.Errorf("lock the release mark: %w", err)
	}
	named = release
	if named == 0 {
		named = mark
	}
	if named != 0 {
		err := tx.QueryRow(ctx, `select id from pod_releases where issue_release_id = $1`, named).Scan(&recorded)
		if err == nil {
			return named, last, recorded, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, 0, 0, fmt.Errorf("read the record of the release's mark: %w", err)
		}
	}
	if _, _, err := LockOpenPauseByTokenTx(ctx, tx, project); err != nil {
		return 0, 0, 0, err
	}
	return named, last, 0, nil
}

func recordReleaseGiveUp(ctx context.Context, tx pgx.Tx, project, issue string, at time.Time) error {
	if _, err := tx.Exec(ctx, `insert into pod_release_give_ups (project, issue, issue_release_id, at)
		select project, issue, id, $3 from issue_releases where project = $1 and issue = $2`, project, issue, at); err != nil {
		return fmt.Errorf("record the give-up of the release of %s: %w", issue, err)
	}
	return nil
}

func retellWakesUnderRelease(ctx context.Context, tx pgx.Tx, issue string, claims []string, last int64, retell func(kind, detail, task string) string) error {
	if retell == nil || len(claims) == 0 {
		return nil
	}
	return retellStarts(ctx, tx, issue, retell, `where outbox.issue = $1 and outbox.id > $2 and `+wakeStartRow+`
		and `+startNamesClaimIn("$3::text[]"), issue, last, claims)
}

func retellStarts(ctx context.Context, tx pgx.Tx, issue string, retell func(kind, detail, task string) string, choose string, args ...any) error {
	const startsToRetell = `select outbox.id, outbox.payload->>'role', coalesce(outbox.payload->>'task', ''),
		outbox.payload->>'wakeKind', outbox.payload->>'wakeDetail' from outbox `
	rows, err := tx.Query(ctx, startsToRetell+choose+` order by outbox.id`, args...)
	if err != nil {
		return fmt.Errorf("read the starts of %s's wakes to tell again: %w", issue, err)
	}
	type retold struct {
		id   int64
		task string
	}
	var writes []retold
	for rows.Next() {
		var id int64
		var role, task, kind string
		var detail *string
		if err := rows.Scan(&id, &role, &task, &kind, &detail); err != nil {
			rows.Close()
			return fmt.Errorf("read the starts of %s's wakes to tell again: %w", issue, err)
		}
		if task == "" {
			continue
		}
		if detail == nil {
			logStartWithoutDetail(ctx, issue, id, role, kind, task, "its task is kept as it is")
			continue
		}
		if told := retell(kind, *detail, task); told != task {
			writes = append(writes, retold{id: id, task: told})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the starts of %s's wakes to tell again: %w", issue, err)
	}
	for _, w := range writes {
		if _, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{task}', to_jsonb($2::text)) where id = $1`,
			w.id, w.task); err != nil {
			return fmt.Errorf("rewrite the task of outbox row %d, the start of a wake of %s: %w", w.id, issue, err)
		}
	}
	return nil
}

func logStartWithoutDetail(ctx context.Context, issue string, id int64, role, kind, task, what string) {
	log := pg.LoggerOf(ctx)
	pg.OnCommit(ctx, func() {
		log.Warn("store: the start of a wake that an earlier daemon queued carries no detail, so its task cannot be told again; "+what,
			"issue", issue, "row", id, "role", role, "kind", kind, "task", task)
	})
}

func (s *Store) MarkPodResumeReady(ctx context.Context, id int64, at time.Time) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_resumes set pod_ready_at = $2 where id = $1 and pod_ready_at is null`, id, at)
		return err
	})
	if err != nil {
		return fmt.Errorf("stamp pod resume %d ready: %w", id, err)
	}
	return nil
}

func (s *Store) MarkPodResumeFirstTurn(ctx context.Context, id int64, at time.Time) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_resumes set first_turn_at = $2 where id = $1 and first_turn_at is null`, id, at)
		return err
	})
	if err != nil {
		return fmt.Errorf("stamp pod resume %d with its first turn: %w", id, err)
	}
	return nil
}

func (s *Store) MarkPodResumeStuck(ctx context.Context, id int64) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_resumes set stuck = true where id = $1`, id)
		return err
	})
	if err != nil {
		return fmt.Errorf("mark pod resume %d stuck: %w", id, err)
	}
	return nil
}

func (s *Store) StuckPodResumes(ctx context.Context, project string, before time.Time) ([]PodResume, error) {
	return ReadOnly(ctx, s.pool, "read the unfinished resumes of "+project, func(ctx context.Context, tx pgx.Tx) ([]PodResume, error) {
		return podResumesWithoutAFirstTurn(ctx, tx, project, before, true)
	})
}

func (s *Store) UnfinishedPodResumesTx(ctx context.Context, tx pgx.Tx, project string, before time.Time) ([]PodResume, error) {
	return podResumesWithoutAFirstTurn(ctx, tx, project, before, false)
}

func podResumesWithoutAFirstTurn(ctx context.Context, tx pgx.Tx, project string, before time.Time, unmarked bool) ([]PodResume, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, podResumesWithoutAFirstTurnQuery(unmarked), project, before)
	if err != nil {
		return nil, fmt.Errorf("read the unfinished resumes of %s: %w", project, err)
	}
	defer rows.Close()
	var out []PodResume
	for rows.Next() {
		var r PodResume
		if err := rows.Scan(&r.ID, &r.Release, &r.Project, &r.Issue, &r.Role, &r.Claim, &r.Kind, &r.At, &r.ClockAt, &r.Pause, &r.Stuck); err != nil {
			return nil, fmt.Errorf("read the unfinished resumes of %s: %w", project, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func podResumesWithoutAFirstTurnQuery(unmarked bool) string {
	query := `select id, release_id, project, issue, role, claim, kind, at, clock_at, coalesce(pause_id, 0), stuck
		from pod_resumes r where project = $1 and first_turn_at is null and closed_at is null and clock_at <= $2
		and not queued and not exists (select 1 from project_pauses p where lower(p.project) = r.project and p.ended_at is null)`
	if unmarked {
		query += ` and not stuck`
	} else {
		query += ` and (release_id = (select max(id) from pod_releases
			where project = r.project and issue = r.issue and roles <> '')
			or (pause_id is not null and not exists (select 1 from pod_releases
				where project = r.project and issue = r.issue and roles <> '' and id > r.seen_release)))`
	}
	return query + ` order by id`
}

func (s *Store) RecordPodHold(ctx context.Context, hold PodHold) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return RecordPodHoldTx(ctx, tx, hold)
	}); err != nil {
		return fmt.Errorf("record the hold of %s: %w", hold.Issue, err)
	}
	return nil
}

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

func (s *Store) OpenPodHold(ctx context.Context, project, issue string) (bool, error) {
	return ReadOnly(ctx, s.pool, "read whether a hold streak of "+issue+" is running", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return openPodHold(ctx, tx, project, issue)
	})
}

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

func endPodHoldStreaks(ctx context.Context, tx pgx.Tx, project, issue, except string) error {
	_, err := tx.Exec(ctx, `update pod_holds set ended = true
		where project = $1 and issue = $2 and reason <> $3 and not ended`, project, issue, except)
	return err
}

func (s *Store) PodReleaseRecords(ctx context.Context, project string, since time.Time) (PodReleaseRecords, error) {
	return ReadOnly(ctx, s.pool, "read the pod release records of "+project, func(ctx context.Context, tx pgx.Tx) (PodReleaseRecords, error) {
		return podReleaseRecords(ctx, tx, project, since)
	})
}

func podReleaseRecords(ctx context.Context, tx pgx.Tx, project string, since time.Time) (PodReleaseRecords, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return PodReleaseRecords{}, err
	}
	var out PodReleaseRecords
	releases, err := tx.Query(ctx, `select id, project, issue, generation, roles, claims, at, bundle_bytes, coalesce(issue_release_id, 0)
		from pod_releases where project = $1 and at >= $2 order by id`, project, since)
	if err != nil {
		return out, fmt.Errorf("read the release records of %s: %w", project, err)
	}
	for releases.Next() {
		var r PodRelease
		var generation int64
		var roles, claims string
		if err := releases.Scan(&r.ID, &r.Project, &r.Issue, &generation, &roles, &claims, &r.At, &r.BundleBytes, &r.Release); err != nil {
			releases.Close()
			return out, fmt.Errorf("read the release records of %s: %w", project, err)
		}
		r.Generation = uint64(generation)
		if roles != "" {
			r.Roles = strings.Split(roles, ",")
		}
		if claims != "" {
			r.Claims = strings.Split(claims, ",")
		}
		out.Releases = append(out.Releases, r)
	}
	releases.Close()
	if err := releases.Err(); err != nil {
		return out, fmt.Errorf("read the release records of %s: %w", project, err)
	}

	resumes, err := tx.Query(ctx, `select id, release_id, project, issue, role, claim, kind, at, clock_at, coalesce(pause_id, 0),
		pod_ready_at, first_turn_at, stuck
		from pod_resumes where project = $1 and at >= $2 order by id`, project, since)
	if err != nil {
		return out, fmt.Errorf("read the resume records of %s: %w", project, err)
	}
	for resumes.Next() {
		var r PodResume
		var ready, first *time.Time
		if err := resumes.Scan(&r.ID, &r.Release, &r.Project, &r.Issue, &r.Role, &r.Claim, &r.Kind, &r.At, &r.ClockAt, &r.Pause,
			&ready, &first, &r.Stuck); err != nil {
			resumes.Close()
			return out, fmt.Errorf("read the resume records of %s: %w", project, err)
		}
		if ready != nil {
			r.PodReadyAt = *ready
		}
		if first != nil {
			r.FirstTurnAt = *first
		}
		out.Resumes = append(out.Resumes, r)
	}
	resumes.Close()
	if err := resumes.Err(); err != nil {
		return out, fmt.Errorf("read the resume records of %s: %w", project, err)
	}

	holds, err := tx.Query(ctx, `select `+podHoldColumns+` from pod_holds
		where project = $1 and at >= $2 order by id`, project, since)
	if err != nil {
		return out, fmt.Errorf("read the hold records of %s: %w", project, err)
	}
	defer holds.Close()
	for holds.Next() {
		var h PodHold
		if err := scanPodHold(holds, &h); err != nil {
			return out, fmt.Errorf("read the hold records of %s: %w", project, err)
		}
		out.Holds = append(out.Holds, h)
	}
	return out, holds.Err()
}
