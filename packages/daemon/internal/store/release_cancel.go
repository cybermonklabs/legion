package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type DroppedWake struct {
	Kind, Detail, Task string
	RetroRun           uint64
	RetroWake          bool
	WaitID             string
	CheckOpenedAt      time.Time
}

type ReleaseWokenRow func(token claim.Token, role claim.Role, run IssueRun, wake DroppedWake) (IdleReleaseRow, error)

type IssueRun struct {
	Tree           string
	Generation     uint64
	TreeGeneration uint64
}

func (r IssueRun) StartOf(issue string, role claim.Role) uint64 {
	return claim.StartGeneration(role, issue, r.Tree, r.Generation, r.TreeGeneration)
}

func (s *Store) CancelIssueRelease(ctx context.Context, project, issue string, woken ReleaseWokenRow,
	outOfWorkflow func(status string) bool, paused ReleaseCancelPause) (ReleaseCancelled, error) {
	return s.cancelIssueRelease(ctx, project, issue, woken, outOfWorkflow, paused, nil)
}

func (s *Store) DeclineIssueRelease(ctx context.Context, project, issue string, decline IdleReleaseDecline, woken ReleaseWokenRow,
	outOfWorkflow func(status string) bool, paused ReleaseCancelPause) (ReleaseCancelled, error) {
	if err := decline.check(issue); err != nil {
		return ReleaseCancelled{}, err
	}
	var told bool
	cancelled, err := s.cancelIssueRelease(ctx, project, issue, woken, outOfWorkflow, paused, func(ctx context.Context, tx pgx.Tx) (err error) {
		told, err = recordDecline(ctx, tx, project, issue, decline)
		return err
	})
	cancelled.Told = told && cancelled.Declined
	return cancelled, err
}

func (s *Store) cancelIssueRelease(ctx context.Context, project, issue string, woken ReleaseWokenRow,
	outOfWorkflow func(status string) bool, paused ReleaseCancelPause, declined func(ctx context.Context, tx pgx.Tx) error) (ReleaseCancelled, error) {
	if project == "" || issue == "" || woken == nil || outOfWorkflow == nil {
		return ReleaseCancelled{}, errors.New("cancelling a release needs its project, its issue, the row that resumes a claim and the workflow's own rule for a status")
	}
	if paused.At.IsZero() {
		return ReleaseCancelled{}, errors.New("cancelling a release needs the moment a pause's stops would carry (ReleaseCancelPause.At), from the caller's clock")
	}
	if err := paused.checkBackstopRules(); err != nil {
		return ReleaseCancelled{}, err
	}
	var cancelled ReleaseCancelled
	err := TransactScoped(ctx, s.pool, "cancel issue release", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		cancelled = ReleaseCancelled{}
		var first, wake, last, recorded int64
		var suspended []string
		var kind string
		var committed bool
		err := tx.QueryRow(ctx, `select suspended, kind, first_row, wake_row, last_row, committed,
			coalesce((select p.id from pod_releases p where p.issue_release_id = issue_releases.id), 0) from issue_releases
			where project = $1 and issue = $2 for update`, project, issue).Scan(&suspended, &kind, &first, &wake, &last, &committed, &recorded)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if recorded != 0 {
			return fmt.Errorf("the release of %s took its pod and was recorded as release %d, so it cannot be cancelled: its teardown finishes it", issue, recorded)
		}
		if committed {
			return fmt.Errorf("the release of %s was authorized to take its pod, so it cannot be cancelled: its teardown finishes it", issue)
		}
		cancelled.SuspendsNoRole = kind == releaseKindUnowned
		if declined != nil {
			if err := declined(ctx, tx); err != nil {
				return err
			}
			cancelled.Declined = true
		}
		claims, err := stillReleasedClaims(ctx, tx, project, issue, suspended)
		if err != nil {
			return err
		}
		stillReleased := releasedTokens(claims)
		unrecorded, err := unrecordedStops(ctx, tx, issue, first, last, suspended)
		if err != nil {
			return err
		}
		unrecordedReleased, err := stillReleasedClaims(ctx, tx, project, issue, unrecorded)
		if err != nil {
			return err
		}
		paired := releasedTokens(unrecordedReleased)
		var takenOver []string
		for _, token := range slices.Concat(suspended, unrecorded) {
			if !slices.Contains(stillReleased, token) && !slices.Contains(paired, token) {
				takenOver = append(takenOver, token)
			}
		}
		var standing issueStanding
		if len(claims) > 0 || len(unrecordedReleased) > 0 {
			if standing, err = resumeStanding(ctx, tx, issue, outOfWorkflow); err != nil {
				return err
			}
		}
		var held Pause
		var open bool
		if len(suspended) > 0 || len(unrecorded) > 0 {
			if err := LockIssueForPause(ctx, tx, issue); err != nil {
				return err
			}
			if held, open, err = LockOpenPauseByTokenTx(ctx, tx, project); err != nil {
				return err
			}
		}
		for _, r := range unrecordedReleased {
			queued, err := StartQueuedTx(ctx, tx, issue, r.token, standing.run.StartOf(issue, r.role))
			if err != nil {
				return err
			}
			if !queued {
				claims = append(claims, r)
			}
		}
		if err := retellWakesOf(ctx, tx, project, issue, slices.Concat(takenOver, paired), wake, last, paused.TakenOverWakeTask); err != nil {
			return err
		}
		if err := pairUnrecordedWakesWithNoRelease(ctx, tx, project, issue, paired, wake); err != nil {
			return err
		}
		if err := dropTakenOverWakes(ctx, tx, project, issue, takenOver, wake); err != nil {
			return err
		}
		if len(claims) > 0 && open && standing.live {
			if err := stopReleasedForPause(ctx, tx, project, issue, held, claims, standing, paused); err != nil {
				return err
			}
			if err := holdWakesUnderPause(ctx, tx, project, issue, stillReleased, wake, held.ID); err != nil {
				return err
			}
			if err := retellWakesOf(ctx, tx, project, issue, stillReleased, wake, last, paused.WakeTask); err != nil {
				return err
			}
			cancelled.Pause = held.ID
			for _, r := range claims {
				cancelled.Stopped = append(cancelled.Stopped, r.role)
			}
			return deleteIssueRelease(ctx, tx, project, issue)
		}
		dropped, err := dropWakesUnderRelease(ctx, tx, project, issue, stillReleased, wake, last)
		if err != nil {
			return err
		}
		if !standing.live {
			claims = nil
		}
		for _, r := range claims {
			row, err := woken(r.token, r.role, standing.run, standing.retroMarks(r, dropped[r.token]))
			if err != nil {
				return err
			}
			if _, err := insertOutboxRow(ctx, tx, project, issue, row); err != nil {
				return err
			}
			cancelled.Resumed = append(cancelled.Resumed, r.role)
		}
		return deleteIssueRelease(ctx, tx, project, issue)
	})
	if err != nil {
		return ReleaseCancelled{}, fmt.Errorf("cancel the release of %s: %w", issue, err)
	}
	return cancelled, nil
}

type ReleaseCancelPause struct {
	At                time.Time
	Backstop          time.Duration
	OpenWorkers       func(ctx context.Context, tx pgx.Tx, issue string) ([]claim.Token, error)
	GetsBackstop      func(ctx context.Context, tx pgx.Tx, at phase.Phase, generation uint64, c supervise.Claim) (bool, error)
	WakeTask          func(kind, detail, task string) string
	TakenOverWakeTask func(kind, detail, task string) string
}

func (p ReleaseCancelPause) checkBackstopRules() error {
	if p.Backstop <= 0 {
		return nil
	}
	var missing []string
	if p.OpenWorkers == nil {
		missing = append(missing, "ReleaseCancelPause.OpenWorkers, the workflow's rule of which claims work an issue's open steps")
	}
	if p.GetsBackstop == nil {
		missing = append(missing, "ReleaseCancelPause.GetsBackstop, the rule of whether that worker gets a backstop")
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("cancelling a release with a backstop of %s needs %s", p.Backstop, strings.Join(missing, ", and "))
}

type ReleaseCancelled struct {
	Resumed        []claim.Role
	SuspendsNoRole bool
	Pause          int64
	Stopped        []claim.Role
	Declined       bool
	Told           bool
}

func stopReleasedForPause(ctx context.Context, tx pgx.Tx, project, issue string, held Pause, claims []releasedClaimRow,
	standing issueStanding, paused ReleaseCancelPause) error {
	at := paused.At.UTC()
	var workers []claim.Token
	if paused.Backstop > 0 {
		var err error
		if workers, err = paused.OpenWorkers(ctx, tx, issue); err != nil {
			return fmt.Errorf("read the workers of %s's open steps: %w", issue, err)
		}
	}
	for _, r := range claims {
		_, _, owed, err := openPodResume(ctx, tx, project, issue, r.token)
		if err != nil {
			return err
		}
		rec := PauseStopRecord{Pause: held, Stop: PauseStopClaim{Claim: r.token, Tree: r.tree, Issue: issue,
			Role: r.role, Generation: r.generation}, At: at, LaunchOwed: owed, HoldPod: true}
		if !owed && slices.Contains(workers, r.token) {
			c, err := ClaimTx(ctx, tx, r.token)
			if err != nil {
				return err
			}
			gets, err := paused.GetsBackstop(ctx, tx, standing.phase, standing.run.StartOf(issue, r.role), c)
			if err != nil {
				return err
			}
			if gets {
				rec.Backstop = &PodWakeBackstop{Project: project, Issue: issue, Claim: r.token, Role: r.role, ArmedAt: at, DueAt: at.Add(paused.Backstop)}
			}
		}
		if _, err := RecordPauseStopTx(ctx, tx, rec); err != nil {
			return err
		}
	}
	return nil
}

func holdWakesUnderPause(ctx context.Context, tx pgx.Tx, project, issue string, claims []string, wake, pause int64) error {
	if len(claims) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `update pod_resumes set pause_id = $5, release_id = 0
		where project = $1 and issue = $2 and id > $3 and claim = any($4) and pause_id is null`,
		project, issue, wake, claims, pause); err != nil {
		return fmt.Errorf("make the wakes taken while the release of %s stood held wakes of pause %d: %w", issue, pause, err)
	}
	return nil
}

func unrecordedStops(ctx context.Context, tx pgx.Tx, issue string, first, last int64, suspended []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct t.token from outbox o
		cross join lateral (select o.payload->>'claim' as token where coalesce(o.payload->>'claim', '') <> ''
			union all select `+ownTokenSQL(`lower(split_part(o.issue, '-', 1))`, "o.issue", `coalesce(o.payload->>'role', '')`)+` where coalesce(o.payload->>'claim', '') = '') t
		where o.issue = $1 and o.id between $2 and $3 and o.kind = 'supervise' and o.payload->>'op' = 'release'
			and not (t.token = any(coalesce($4::text[], '{}')))
		order by 1`, issue, first, last, suspended)
	if err != nil {
		return nil, fmt.Errorf("read the stops of the release of %s that its mark does not record: %w", issue, err)
	}
	defer rows.Close()
	tokens, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the stops of the release of %s that its mark does not record: %w", issue, err)
	}
	return tokens, nil
}

func retellWakesOf(ctx context.Context, tx pgx.Tx, project, issue string, claims []string, wake, last int64,
	retell func(kind, detail, task string) string) error {
	if retell == nil || len(claims) == 0 {
		return nil
	}
	return retellStarts(ctx, tx, issue, retell, `join lateral (select 1 from pod_resumes r where r.project = $1 and r.issue = $2 and r.id > $3
			and `+startNamesClaim("r.claim")+` limit 1) woken on true
		where outbox.issue = $2 and outbox.id > $5 and `+wakeStartRow+` and `+startNamesClaimIn("$4::text[]"),
		project, issue, wake, claims, last)
}

type issueStanding struct {
	run       IssueRun
	phase     phase.Phase
	live      bool
	retroOnly bool
	retros    map[claim.Token]uint64
	checks    map[claim.Role]time.Time
}

func resumeStanding(ctx context.Context, tx pgx.Tx, issue string, outOfWorkflow func(status string) bool) (issueStanding, error) {
	var tree string
	var generation, treeGeneration int64
	var issuePhase, status, rootPhase, rootStatus string
	var lingering, rootLingering, retroHolds, checkOpen bool
	err := tx.QueryRow(ctx, `select i.tree, i.generation, i.tree_generation, i.phase, i.status, i.linger_until is not null,
		root.phase, root.status, root.linger_until is not null, `+string(retroHoldsPod)+`, `+checkHoldsPod+`
		from issues i join issues root on root.key = i.tree
		where i.key = $1`, issue).Scan(
		&tree, &generation, &treeGeneration, &issuePhase, &status, &lingering, &rootPhase, &rootStatus, &rootLingering,
		&retroHolds, &checkOpen)
	if errors.Is(err, pgx.ErrNoRows) {
		return issueStanding{}, nil
	}
	if err != nil {
		return issueStanding{}, fmt.Errorf("read %s for the resumes of its cancelled release: %w", issue, err)
	}
	own := pods.Standing{Phase: phase.Phase(issuePhase), Status: status, Lingers: lingering}
	root := pods.Standing{Phase: phase.Phase(rootPhase), Status: rootStatus, Lingers: rootLingering}
	ordinary := pods.InWorkflowNotLingering(own, root, outOfWorkflow)
	own.RetroHolds, own.CheckOpen = retroHolds, checkOpen
	live := pods.InWorkflowNotLingering(own, root, outOfWorkflow)
	run := IssueRun{Tree: tree, Generation: uint64(generation), TreeGeneration: uint64(treeGeneration)}
	standing := issueStanding{run: run, phase: phase.Phase(issuePhase), live: live, retroOnly: retroHolds && !ordinary}
	if retroHolds {
		rows, err := tx.Query(ctx, `select agent, max(generation) from retro_lifecycles
			where issue = $1 and opened_at is not null and ended_at is null group by agent`, issue)
		if err != nil {
			return issueStanding{}, err
		}
		defer rows.Close()
		standing.retros = make(map[claim.Token]uint64)
		for rows.Next() {
			var agent claim.Token
			var generation int64
			if err := rows.Scan(&agent, &generation); err != nil {
				return issueStanding{}, err
			}
			standing.retros[agent] = uint64(generation)
		}
		if err := rows.Err(); err != nil {
			return issueStanding{}, err
		}
		rows.Close()
	}
	if checkOpen && !ordinary {
		rows, err := tx.Query(ctx, `select distinct on (role) role, opened_at from production_checks
			where issue = $1 and closed_at is null and not look_open order by role, opened_at`, issue)
		if err != nil {
			return issueStanding{}, err
		}
		defer rows.Close()
		standing.checks = make(map[claim.Role]time.Time)
		for rows.Next() {
			var role string
			var opened time.Time
			if err := rows.Scan(&role, &opened); err != nil {
				return issueStanding{}, err
			}
			standing.checks[claim.Role(role)] = opened
		}
		if err := rows.Err(); err != nil {
			return issueStanding{}, err
		}
	}
	return standing, nil
}

func (s issueStanding) retroMarks(r releasedClaimRow, wake DroppedWake) DroppedWake {
	wake.CheckOpenedAt = s.checks[r.role]
	retroRun := s.retros[r.token]
	if retroRun != 0 {
		wake.CheckOpenedAt = time.Time{}
	}
	if !s.retroOnly {
		wake.RetroWake = false
		return wake
	}
	wake.RetroRun = retroRun
	return wake
}

type releasedClaimRow struct {
	token      claim.Token
	tree       string
	role       claim.Role
	generation uint64
}

func stillReleasedClaims(ctx context.Context, tx pgx.Tx, project, issue string, suspended []string) ([]releasedClaimRow, error) {
	if len(suspended) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select token, tree, role, generation from claims where project = $1 and issue = $2
		and token = any($3) and state = 'suspended' and suspended_by = 'released' order by token`,
		project, issue, suspended)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claims []releasedClaimRow
	for rows.Next() {
		var r releasedClaimRow
		var token, role string
		var generation int64
		if err := rows.Scan(&token, &r.tree, &role, &generation); err != nil {
			return nil, err
		}
		r.token, r.role, r.generation = claim.Token(token), claim.Role(role), uint64(generation)
		claims = append(claims, r)
	}
	return claims, rows.Err()
}

func releasedTokens(claims []releasedClaimRow) []string {
	tokens := make([]string, 0, len(claims))
	for _, r := range claims {
		tokens = append(tokens, string(r.token))
	}
	return tokens
}

func dropTakenOverWakes(ctx context.Context, tx pgx.Tx, project, issue string, takenOver []string, wake int64) error {
	if len(takenOver) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `delete from pod_resumes where project = $1 and issue = $2 and id > $3 and claim = any($4)
		and kind <> $5`, project, issue, wake, takenOver, pods.WakePause); err != nil {
		return fmt.Errorf("delete the wakes taken while the release of %s stood of claims another path took over: %w", issue, err)
	}
	return nil
}

func pairUnrecordedWakesWithNoRelease(ctx context.Context, tx pgx.Tx, project, issue string, paired []string, wake int64) error {
	if len(paired) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `update pod_resumes set release_id = 0
		where project = $1 and issue = $2 and id > $3 and claim = any($4) and pause_id is null`,
		project, issue, wake, paired); err != nil {
		return fmt.Errorf("pair the wakes taken while the release of %s stood of claims its mark does not record with no release: %w", issue, err)
	}
	return nil
}

func dropWakesUnderRelease(ctx context.Context, tx pgx.Tx, project, issue string, claims []string, wake, last int64) (map[claim.Token]DroppedWake, error) {
	if len(claims) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `with woken as (
			delete from pod_resumes where project = $1 and issue = $2 and id > $3 and claim = any($4) returning id, claim, role),
		started as (
			delete from outbox using woken w where outbox.issue = $2 and outbox.id > $5 and `+wakeStartRow+`
				and `+startNamesClaim("w.claim")+`
			returning outbox.id, w.claim as claim, outbox.payload->>'wakeKind' as kind,
				coalesce(outbox.payload->>'task', '') as task, outbox.payload->>'wakeDetail' as detail,
				coalesce((outbox.payload->>'retroWake')::boolean, false) as retro_wake,
				coalesce(outbox.payload->>'waitId', '') as wait_id)
		select w.claim, w.role, coalesce(s.kind, ''), coalesce(s.id, 0), coalesce(s.task, ''), s.detail, coalesce(s.retro_wake, false), coalesce(s.wait_id, '')
		from woken w left join started s on s.claim = w.claim
		order by w.id desc, s.id desc`,
		project, issue, wake, claims, last)
	if err != nil {
		return nil, fmt.Errorf("delete the wakes taken while the release of %s stood: %w", issue, err)
	}
	defer rows.Close()
	dropped := map[claim.Token]DroppedWake{}
	for rows.Next() {
		var token, role string
		var start int64
		var detail *string
		var got DroppedWake
		if err := rows.Scan(&token, &role, &got.Kind, &start, &got.Task, &detail, &got.RetroWake, &got.WaitID); err != nil {
			return nil, fmt.Errorf("delete the wakes taken while the release of %s stood: %w", issue, err)
		}
		if _, seen := dropped[claim.Token(token)]; seen {
			continue
		}
		switch {
		case got.Task != "" && detail == nil:
			logStartWithoutDetail(ctx, issue, start, role, got.Kind, got.Task, "the cancel's resume carries no task of that wake")
			got = DroppedWake{}
		case detail != nil:
			got.Detail = *detail
		}
		dropped[claim.Token(token)] = got
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("delete the wakes taken while the release of %s stood: %w", issue, err)
	}
	return dropped, nil
}
