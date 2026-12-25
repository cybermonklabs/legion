package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type IssueReleased struct {
	Issue, Tree                     string
	IssueGeneration, TreeGeneration uint64
	Row                             int64
}

type ReleaseAct int

const (
	ReleaseOver ReleaseAct = iota
	ReleaseCancel
	ReleaseActs
)

func (a ReleaseAct) String() string {
	switch a {
	case ReleaseOver:
		return "over"
	case ReleaseCancel:
		return "cancel"
	case ReleaseActs:
		return "acts"
	}
	return "unknown"
}

type ReleaseCause int

const (
	ReleaseCauseNone ReleaseCause = iota
	ReleaseCauseOvertaken
	ReleaseCauseUnauthorized
	ReleaseCausePaused
	ReleaseCausePauseStopped
)

func (c ReleaseCause) String() string {
	switch c {
	case ReleaseCauseOvertaken:
		return "overtaken"
	case ReleaseCauseUnauthorized:
		return "unauthorized"
	case ReleaseCausePaused:
		return "paused"
	case ReleaseCausePauseStopped:
		return "pause_stopped"
	}
	return "none"
}

type ReleaseDecision struct {
	Act            ReleaseAct
	Cause          ReleaseCause
	Release        int64
	Suspended      []ReleasedClaim
	SuspendsNoRole bool
	PodTaken       bool
	Committed      bool
	Teardown       ReleaseTeardown
	MarkedAt       time.Time
}

type ReleasedClaim struct {
	Token claim.Token
	Role  claim.Role
}

type ReleaseTeardown string

const (
	TeardownNotReached ReleaseTeardown = ""
	TeardownReached    ReleaseTeardown = "reached"
)

type releaseMark struct {
	id                             int64
	first, boundary, last, started int64
	wake                           int64
	checkStart                     int64
	turn                           *time.Time
	suspended                      []ReleasedClaim
	kind                           string
	released                       int64
	committed                      bool
	teardown                       ReleaseTeardown
	markedAt                       time.Time
}

func (m releaseMark) holds(row int64) bool { return row >= m.first && row <= m.last }

func (m releaseMark) decision() ReleaseDecision {
	return ReleaseDecision{Release: m.id, Suspended: m.suspended, SuspendsNoRole: m.suspendsNoRole(), Teardown: m.teardown, MarkedAt: m.markedAt}
}

func readReleaseMark(ctx context.Context, tx pgx.Tx, project, issue string, row int64) (mark releaseMark, held bool, err error) {
	var tokens, roles []string
	err = tx.QueryRow(ctx, `select m.id, m.first_row, m.boundary_row, m.last_row, m.started_row, m.wake_row, m.suspended,
		array(select coalesce(c.role, '') from unnest(m.suspended) with ordinality t(token, n)
			left join claims c on c.token = t.token order by t.n),
		m.kind, m.committed, m.turn_start, m.teardown, m.marked_at,
		coalesce((select p.id from pod_releases p where p.issue_release_id = m.id), 0), coalesce(m.check_start_row, 0)
		from issue_releases m where m.project = $1 and m.issue = $2`, project, issue).Scan(&mark.id, &mark.first,
		&mark.boundary, &mark.last, &mark.started, &mark.wake, &tokens, &roles, &mark.kind, &mark.committed,
		&mark.turn, &mark.teardown, &mark.markedAt, &mark.released, &mark.checkStart)
	if errors.Is(err, pgx.ErrNoRows) {
		return releaseMark{}, false, nil
	}
	if err != nil {
		return releaseMark{}, false, err
	}
	for i, token := range tokens {
		c := ReleasedClaim{Token: claim.Token(token)}
		if i < len(roles) {
			c.Role = claim.Role(roles[i])
		}
		mark.suspended = append(mark.suspended, c)
	}
	if !mark.holds(row) {
		return releaseMark{}, false, nil
	}
	return mark, true, nil
}

func (m releaseMark) suspendedTokens() []string {
	tokens := make([]string, len(m.suspended))
	for i, c := range m.suspended {
		tokens[i] = string(c.Token)
	}
	return tokens
}

func (m releaseMark) suspendsNoRole() bool { return m.kind == releaseKindUnowned }

type ReleaseCheckLook func(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, look supervise.CheckLook, lookID string) (bool, error)

func (s *Store) ReadReleaseCheckLookWith(read ReleaseCheckLook) {
	s.releaseCheckLook.Store(&read)
}

func checkStartNeedsRelease(ctx context.Context, tx pgx.Tx, project, issue string, start int64, read *ReleaseCheckLook) (bool, error) {
	if read == nil || *read == nil {
		return false, nil
	}
	var role, lookID string
	var look supervise.CheckLook
	err := tx.QueryRow(ctx, `select c.role, c.looks, c.opened_at, c.look_id
		from outbox o
		join issues i on i.key = o.issue
		join production_checks c on c.issue = i.key and c.generation = i.generation and c.tree = i.tree
		where o.id = $3 and i.key = $2 and lower(i.project) = $1 and `+pods.StartWaitsForPodSQL("o")+`
		and o.payload->>'tree' = i.tree and (o.payload->>'generation')::bigint = i.generation
		and c.opened_at = (o.payload->>'checkOpenedAt')::timestamptz and c.looks = (o.payload->>'checkLook')::integer
		and c.role = o.payload->>'role' and c.look_id = o.payload->>'lookId'
		and c.look_id_opened_at = c.opened_at and c.look_id_look = c.looks
		and c.task <> '' and c.merge_sha <> '' and c.opened_generation <> 0 and c.closed_at is null and c.look_open
		and not exists (select 1 from project_pauses where lower(project) = $1 and ended_at is null)
		and not exists (select 1 from project_pause_pod_holds where lower(project) = $1 and issue = $2 and ended_at is null)
		and not exists (select 1 from claims where project = $1 and issue = $2
			and (`+claimMayRun+` or (state = 'suspended' and suspended_by in ('operator', 'controller'))))`,
		project, issue, start).Scan(&role, &look.Look, &look.OpenedAt, &lookID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the production check that needs the pod of %s replaced: %w", issue, err)
	}
	holds, err := (*read)(ctx, tx, issue, claim.Role(role), look, lookID)
	if err != nil {
		return false, fmt.Errorf("read whether the production check still needs the pod of %s replaced: %w", issue, err)
	}
	return holds, nil
}

func releaseOvertaken(ctx context.Context, tx pgx.Tx, project, issue string, mark releaseMark) (bool, error) {
	var overtaken bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from pod_resumes where project = $1 and issue = $2 and id > $3
		and not (claim = any(coalesce($4::text[], '{}'))))`,
		project, issue, mark.wake, mark.suspendedTokens()).Scan(&overtaken); err != nil || overtaken {
		return overtaken, err
	}
	err := tx.QueryRow(ctx, string(overtakenClaimsQuery), project, issue, mark.started, mark.suspendedTokens(), mark.turn).Scan(&overtaken)
	return overtaken, err
}

var overtakenClaimsQuery = builtSQL(`select exists (
	select 1 from claims where project = $1 and issue = $2
	and (last_start_row > $3 or ` + claimWorkedSince(`coalesce($5::timestamptz, '-infinity')`) + `
		or (token = any($4) and not (state = 'suspended' and suspended_by = 'released'))))`)

func claimWorkedSince(since string) string {
	return `(last_turn_start > ` + since + ` or ` + claimInTurn + `)`
}

const claimInTurn = `state not in ('ready', 'idle', 'suspended', 'failed', 'retired')`

func (s *Store) IssueReleaseStop(ctx context.Context, project, issue string, row int64) (ReleaseDecision, error) {
	if project == "" || issue == "" || row <= 0 {
		return ReleaseDecision{}, errors.New("a release's role stop requires its project, its issue and its outbox row")
	}
	var decision ReleaseDecision
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		decision = ReleaseDecision{}
		mark, held, err := readReleaseMark(ctx, tx, project, issue, row)
		if err != nil || !held {
			return err
		}
		decision = mark.decision()
		overtaken, err := releaseOvertaken(ctx, tx, project, issue, mark)
		if err != nil {
			return err
		}
		if !overtaken && row == mark.boundary {
			if err := tx.QueryRow(ctx, `select exists (
				select 1 from outbox where issue = $1 and `+string(idleWaitingRow)+` and (id < $3 or id > $4))`,
				issue, idleWaitingKinds, mark.first, mark.last).Scan(&overtaken); err != nil {
				return err
			}
		}
		if overtaken {
			decision.Act, decision.Cause = ReleaseCancel, ReleaseCauseOvertaken
			return nil
		}
		decision.Act = ReleaseActs
		return nil
	})
	if err != nil {
		return ReleaseDecision{}, fmt.Errorf("authorize the role stop of %s's release: %w", issue, err)
	}
	return decision, nil
}

func (s *Store) ReleaseSuspendedClaim(ctx context.Context, project, issue string, token claim.Token, row int64) error {
	if project == "" || issue == "" || token == "" || row <= 0 {
		return errors.New("recording a claim a release suspended requires its project, its issue, the claim's token and its outbox row")
	}
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, held, err := readReleaseMark(ctx, tx, project, issue, row)
		if err != nil || !held {
			return err
		}
		_, err = tx.Exec(ctx, `update issue_releases set suspended = suspended || $3::text
			where project = $1 and issue = $2 and not ($3 = any(suspended))`, project, issue, string(token))
		return err
	})
	if err != nil {
		return fmt.Errorf("record the claim %s of %s the release suspended: %w", token, issue, err)
	}
	return nil
}

func (s *Store) IssueReleaseCheck(ctx context.Context, project, issue string, row int64) (ReleaseDecision, error) {
	if project == "" || issue == "" || row <= 0 {
		return ReleaseDecision{}, errors.New("a release's workspace check requires its project, its issue and its outbox row")
	}
	var decision ReleaseDecision
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		decision = ReleaseDecision{}
		mark, held, err := readReleaseMark(ctx, tx, project, issue, row)
		if err != nil || !held {
			return err
		}
		decision = mark.decision()
		decision.Act = ReleaseActs
		_, paused, err := readOpenPauseByToken(ctx, tx, project, "")
		if err != nil {
			return err
		}
		if paused {
			decision.Act, decision.Cause = ReleaseCancel, ReleaseCausePaused
			return nil
		}
		if mark.checkStart != 0 {
			stands, err := checkStartNeedsRelease(ctx, tx, project, issue, mark.checkStart, s.releaseCheckLook.Load())
			if err != nil {
				return err
			}
			if !stands {
				decision.Act, decision.Cause = ReleaseCancel, ReleaseCauseUnauthorized
				return nil
			}
		}
		overtaken, err := releaseOvertaken(ctx, tx, project, issue, mark)
		if err != nil {
			return err
		}
		if overtaken {
			decision.Act, decision.Cause = ReleaseCancel, ReleaseCauseOvertaken
		}
		return nil
	})
	if err != nil {
		return ReleaseDecision{}, fmt.Errorf("authorize the workspace check of %s's release: %w", issue, err)
	}
	return decision, nil
}

func NoteConfirmedIssueReleaseTx(ctx context.Context, tx pgx.Tx, project, issue string, checkRow int64, fence PauseStopFence) (bool, error) {
	if err := treelock.Ensure(ctx, tx); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `select 1 from issue_releases where project = $1 and issue = $2 for update`,
		project, issue); err != nil {
		return false, fmt.Errorf("lock the release mark of %s: %w", issue, err)
	}
	mark, held, err := readReleaseMark(ctx, tx, project, issue, checkRow)
	if err != nil || !held {
		return false, err
	}
	if mark.committed || mark.released != 0 {
		return false, nil
	}
	stopped, err := fence.refusesTx(ctx, tx, project, issue)
	if err != nil || stopped {
		return false, err
	}
	result, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{readConfirmed}', 'true'::jsonb)
		where id = $1 and issue = $2 and kind = 'issue_release'`, mark.last, issue)
	if err != nil {
		return false, fmt.Errorf("note the confirmed workspace check of %s's release: %w", issue, err)
	}
	return result.RowsAffected() == 1, nil
}

func (s *Store) IssueRelease(ctx context.Context, project string, release IssueReleased, outOfWorkflow func(status string) bool) (ReleaseDecision, error) {
	return s.issueRelease(ctx, project, release, outOfWorkflow, nil)
}

func (s *Store) CommitIssueRelease(ctx context.Context, project string, release IssueReleased, fence PauseStopFence, outOfWorkflow func(status string) bool) (ReleaseDecision, error) {
	return s.issueRelease(ctx, project, release, outOfWorkflow, &fence)
}

func (s *Store) issueRelease(ctx context.Context, project string, release IssueReleased, outOfWorkflow func(status string) bool, commit *PauseStopFence) (ReleaseDecision, error) {
	if release.Issue == "" || release.Tree == "" || release.IssueGeneration == 0 || release.TreeGeneration == 0 || release.Row <= 0 {
		return ReleaseDecision{}, errors.New("issue release requires issue, tree, both generations and its outbox row")
	}
	var decision ReleaseDecision
	mode := pgx.ReadOnly
	if commit != nil {
		mode = pgx.ReadWrite
	}
	err := transactScoped(ctx, s.pool, "issue release", treelock.Exclusive(), mode, func(ctx context.Context, tx pgx.Tx) error {
		decision = ReleaseDecision{}
		if commit != nil {
			if _, err := tx.Exec(ctx, `select 1 from issue_releases where project = $1 and issue = $2 for update`,
				project, release.Issue); err != nil {
				return fmt.Errorf("lock the release mark of %s: %w", release.Issue, err)
			}
		}
		mark, held, err := readReleaseMark(ctx, tx, project, release.Issue, release.Row)
		if err != nil || !held {
			return err
		}
		decision = mark.decision()
		if mark.released != 0 {
			decision.Act, decision.PodTaken = ReleaseActs, true
			return nil
		}
		if mark.committed {
			decision.Act, decision.Committed = ReleaseActs, true
			return nil
		}
		decision.Act, decision.Cause = ReleaseCancel, ReleaseCauseUnauthorized
		var issueGeneration, rootGeneration int64
		var issuePhase, status, rootPhase, rootStatus string
		var lingering, rootLingering, retroHolds, checkOpen bool
		err = tx.QueryRow(ctx, `select i.generation, i.phase, i.status, i.linger_until is not null,
			root.tree_generation, root.phase, root.status, root.linger_until is not null, `+string(retroHoldsPod)+`, `+checkHoldsPod+`
			from issues i join issues root on root.key = i.tree where i.key = $1 and i.tree = $2`,
			release.Issue, release.Tree).Scan(&issueGeneration, &issuePhase, &status, &lingering,
			&rootGeneration, &rootPhase, &rootStatus, &rootLingering, &retroHolds, &checkOpen)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if uint64(issueGeneration) != release.IssueGeneration || uint64(rootGeneration) != release.TreeGeneration {
			return nil
		}
		if mark.checkStart != 0 {
			stands, err := checkStartNeedsRelease(ctx, tx, project, release.Issue, mark.checkStart, s.releaseCheckLook.Load())
			if err != nil {
				return err
			}
			if !stands {
				return nil
			}
		} else if phase.Phase(issuePhase) == phase.Verifying || !pods.InWorkflowNotLingering(
			pods.Standing{Phase: phase.Phase(issuePhase), Status: status, Lingers: lingering, RetroHolds: retroHolds, CheckOpen: checkOpen},
			pods.Standing{Phase: phase.Phase(rootPhase), Status: rootStatus, Lingers: rootLingering},
			outOfWorkflow) {
			return nil
		}
		overtaken, err := releaseOvertaken(ctx, tx, project, release.Issue, mark)
		if err != nil {
			return err
		}
		if !overtaken {
			if err := tx.QueryRow(ctx, `select exists (
				select 1 from outbox where issue = $1 and `+string(idleWaitingRow)+` and (id < $4 or id > $3)
					and kind = 'supervise' and payload->>'op' = 'start'
					and not (`+wakeStartRow+` and `+startNamesClaimIn("coalesce($5::text[], '{}')")+`
						and exists (select 1 from pod_resumes woken where woken.project = $6 and woken.issue = $1
							and woken.id > $7 and `+startNamesClaim("woken.claim")+`)))`,
				release.Issue, idleWaitingKinds, mark.last, mark.first, mark.suspendedTokens(), project, mark.wake).Scan(&overtaken); err != nil {
				return err
			}
		}
		if overtaken {
			decision.Cause = ReleaseCauseOvertaken
			return nil
		}
		may, err := issueStopFences(ctx, tx, project, release.Issue, release.Tree, "release", release.Row, release.IssueGeneration)
		if err != nil {
			return err
		}
		if !may {
			return nil
		}
		if decision.SuspendsNoRole {
			var updating bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from claims c
				join project_pause_pod_holds h on lower(h.project) = c.project and h.issue = c.issue and h.ended_at is null
				where c.project = $1 and c.issue = $2 and c.update_round <> '')`, project, release.Issue).Scan(&updating); err != nil {
				return err
			}
			if updating {
				decision.Cause = ReleaseCauseOvertaken
				return nil
			}
		}
		var checking bool
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from outbox where issue = $1 and kind = 'issue_bundle' and id >= $2 and id <= $3)`,
			release.Issue, mark.first, mark.last).Scan(&checking); err != nil {
			return err
		}
		if checking {
			return wait.Errorf("issue %s release waits for its workspace check", release.Issue)
		}
		if commit == nil {
			decision.Act, decision.Cause = ReleaseActs, ReleaseCauseNone
			return nil
		}
		stopped, err := commit.refusesTx(ctx, tx, project, release.Issue)
		if err != nil {
			return err
		}
		if stopped {
			decision.Cause = ReleaseCausePauseStopped
			return nil
		}
		decision.Act, decision.Cause = ReleaseActs, ReleaseCauseNone
		if _, err := tx.Exec(ctx, `update issue_releases set committed = true where project = $1 and issue = $2`,
			project, release.Issue); err != nil {
			return fmt.Errorf("mark the release of %s committed: %w", release.Issue, err)
		}
		decision.Committed = true
		return nil
	})
	if err != nil {
		return ReleaseDecision{}, fmt.Errorf("authorize issue release: %w", err)
	}
	return decision, nil
}
