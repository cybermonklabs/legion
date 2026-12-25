package record

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *Postgres) RoleRun(ctx context.Context, tx pgx.Tx, token claim.Token, issue Issue, role claim.Role) (RoleRun, error) {
	return s.roleRun(ctx, tx, RunKey(token, issue, role), false)
}

func (s *Postgres) NoticeRoleRun(ctx context.Context, tx pgx.Tx, token claim.Token, issue Issue, role claim.Role) (RoleRun, error) {
	return s.roleRun(ctx, tx, RunKey(token, issue, role), true)
}

func (s *Postgres) roleRun(ctx context.Context, tx pgx.Tx, key RoleRunKey, includeOtherRoleStarts bool) (RoleRun, error) {
	runs, err := s.roleRuns(ctx, tx, []RoleRunKey{key}, includeOtherRoleStarts)
	if err != nil {
		return RoleRun{}, err
	}
	return runs[key.token], nil
}

type roleRunIdentity struct {
	issue      string
	role       string
	generation string
	start      bool
	named      claim.Token
}

func (s *Postgres) RoleRuns(ctx context.Context, tx pgx.Tx, keys []RoleRunKey) (map[claim.Token]RoleRun, error) {
	return s.roleRuns(ctx, tx, keys, false)
}

func (s *Postgres) roleRuns(ctx context.Context, tx pgx.Tx, keys []RoleRunKey, includeOtherRoleStarts bool) (map[claim.Token]RoleRun, error) {
	runs := make(map[claim.Token]RoleRun, len(keys))
	if len(keys) == 0 {
		return runs, nil
	}
	tokens := make([]string, 0, len(keys))
	issues := make([]string, 0, len(keys))
	seenIssues := make(map[string]struct{}, len(keys))
	candidates := make(map[roleRunIdentity]int, 3*len(keys))
	for i := range keys {
		key := &keys[i]
		project, err := claim.ProjectToken(keyProject(key.issue))
		if err != nil {
			return nil, fmt.Errorf("read the run of %s's %s claim %s: %w", key.issue, key.role, key.token, err)
		}
		named, err := SuperviseClaimNamed(project, key.issue, key.role, key.token)
		if err != nil {
			return nil, fmt.Errorf("read the run of %s's %s claim %s: %w", key.issue, key.role, key.token, err)
		}
		if includeOtherRoleStarts && key.token != "" {
			candidates[roleRunIdentity{issue: key.issue, start: true, named: key.token}] = i
		}
		if !includeOtherRoleStarts || named == "" {
			candidates[roleRunIdentity{issue: key.issue, role: string(key.role), generation: strconv.FormatUint(key.startGeneration(key.role), 10),
				start: true, named: named}] = i
		}
		candidates[roleRunIdentity{issue: key.issue, role: string(key.role), generation: strconv.FormatUint(key.generation, 10), named: named}] = i
		if _, seen := seenIssues[key.issue]; !seen {
			seenIssues[key.issue] = struct{}{}
			issues = append(issues, key.issue)
		}
		if _, exists := runs[key.token]; exists {
			continue
		}
		runs[key.token] = RoleRun{}
		tokens = append(tokens, string(key.token))
	}

	rows, err := tx.Query(ctx, `select `+outboxColumns+`, coalesce(payload->>'role', ''), coalesce(payload->>'generation', ''),
		coalesce(payload->>'claim', ''),
		coalesce(payload->>'op', '') = 'start', now() - created_at, coalesce(lease_token <> '' and lease_until > now(), false)
		from outbox where kind = $1 and issue = any($2) order by id`, string(OutboxKindSupervise), issues)
	if err != nil {
		return nil, fmt.Errorf("read the queued role runs of %d issues: %w", len(issues), err)
	}
	for rows.Next() {
		var role, generation string
		var named claim.Token
		var start bool
		var age time.Duration
		var running bool
		row, err := scanOutbox(rows, &role, &generation, &named, &start, &age, &running)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the queued role runs of %d issues: %w", len(issues), err)
		}
		identity := roleRunIdentity{issue: row.Issue, start: start, named: named}
		claimWideStart := includeOtherRoleStarts && start && named != ""
		if !claimWideStart {
			identity.role, identity.generation = role, generation
		}
		i, wanted := candidates[identity]
		if !wanted {
			continue
		}
		key := &keys[i]
		if claimWideStart && generation != strconv.FormatUint(key.startGeneration(claim.Role(role)), 10) {
			continue
		}
		decoded, err := DecodeOutboxPayload(row)
		if err != nil {
			rows.Close()
			return nil, err
		}
		request, ok := decoded.(SuperviseRequest)
		if !ok {
			rows.Close()
			return nil, fmt.Errorf("outbox row %d of kind %s decodes to %T", row.ID, row.Kind, decoded)
		}
		if start && (request.Op != "start" || request.Claim != named ||
			request.Generation != key.startGeneration(request.Role) || !claimWideStart && request.Role != key.role) {
			continue
		}
		token := key.token
		run := runs[token]
		run.Queued = append(run.Queued, QueuedSupervise{ID: row.ID, Request: request, Attempts: row.Attempts,
			Running: running, Age: age, QueuedAt: row.CreatedAt})
		runs[token] = run
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("read the queued role runs of %d issues: %w", len(issues), err)
	}
	rows.Close()

	if err := readRoleClaims(ctx, tx, tokens, func(token claim.Token, held *RoleClaim) {
		run := runs[token]
		run.Claim = held
		runs[token] = run
	}); err != nil {
		return nil, err
	}
	return runs, nil
}

func (s *Postgres) RoleClaims(ctx context.Context, tx pgx.Tx, tokens []claim.Token) (map[claim.Token]*RoleClaim, error) {
	held := make(map[claim.Token]*RoleClaim, len(tokens))
	if len(tokens) == 0 {
		return held, nil
	}
	names := make([]string, 0, len(tokens))
	for _, token := range tokens {
		names = append(names, string(token))
	}
	if err := readRoleClaims(ctx, tx, names, func(token claim.Token, c *RoleClaim) {
		held[token] = c
	}); err != nil {
		return nil, err
	}
	return held, nil
}

func readRoleClaims(ctx context.Context, tx pgx.Tx, tokens []string, found func(claim.Token, *RoleClaim)) error {
	rows, err := tx.Query(ctx, `select c.token, c.state, c.generation,
		c.tree, c.suspended_by, c.last_start_row, c.retired_at_write_mark, c.role, c.given_entry, c.role_entries,
		c.last_ready, c.handshake_entry, c.handshake_generation, c.handshake_queued_at, c.handshake_confirmed_at,
		c.update_round, c.step_at, c.turn_started_at,
		c.activity_at, c.activity_background, c.activity_background_since, c.activity_next_reminder_at,
		c.serving_retro_run, c.serving_check_look, c.serving_check_opened_at,
		c.session, c.completed_phase_session, c.completed_phase_generation, c.completed_phase_name, c.completed_phase_task, c.completed_phase_entry,
		c.work_revision, c.completed_phase_revision,
		d.claim_token is not null, coalesce(d.delivery_id, ''), coalesce(d.generation, 0), coalesce(d.phase, ''), coalesce(d.entry, 0),
		coalesce(d.role, ''), d.queued_at, d.confirmed_at,
		coalesce(d.interrupted, false), coalesce(d.news_only, false), coalesce(d.check_look, 0), d.check_opened_at, coalesce(d.look_id, ''),
		coalesce(d.retro_run, 0), coalesce(d.task <> '', false), coalesce(d.plan_task, ''), coalesce(d.branch, ''),
		coalesce(d.phase_assignment_id, ''), coalesce(d.phase_assignment_entry, 0), d.owner_step
		from claims c left join pending_task_deliveries d on d.claim_token = c.token where c.token = any($1)`, tokens)
	if err != nil {
		return fmt.Errorf("read the claims of %d role runs: %w", len(tokens), err)
	}
	defer rows.Close()
	for rows.Next() {
		var token string
		var roleEntries []byte
		var held RoleClaim
		var pending bool
		var task supervise.Delivery
		var queued, confirmed, lookOpened *time.Time
		var ownerStep []byte
		var ready *time.Time
		var handshakeQueued, handshakeConfirmed *time.Time
		var stepped, turnStarted *time.Time
		var reported, reminder, backgroundSince *time.Time
		var servingOpened *time.Time
		var servingRetro, taskRetro uint64
		var assignmentID string
		if err := rows.Scan(&token, &held.State, &held.Launch, &held.Tree, &held.SuspendedBy, &held.LastStartRow, &held.RetiredAtWriteMark,
			&held.Role, &held.GivenEntry, &roleEntries, &ready, &held.Handshake.Entry, &held.Handshake.Generation, &handshakeQueued, &handshakeConfirmed,
			&held.UpdateRound, &stepped, &turnStarted, &reported, &held.ActivityBackground, &backgroundSince, &reminder,
			&servingRetro, &held.ServingCheckLook.Look, &servingOpened,
			&held.Session, &held.CompletedPhase.Session, &held.CompletedPhase.Generation, &held.CompletedPhase.Phase, &held.CompletedPhase.PlanTask, &held.CompletedPhase.Entry,
			&held.WorkRevision, &held.CompletedPhase.Revision,
			&pending, &task.ID, &task.Generation, &task.Phase, &task.Entry, &task.Role, &queued, &confirmed, &task.Interrupted, &task.NewsOnly,
			&task.CheckLook.Look, &lookOpened, &task.LookID, &taskRetro,
			&held.PendingHasText, &task.PlanTask, &task.Branch, &assignmentID, &task.PhaseAssignmentEntry, &ownerStep); err != nil {
			return fmt.Errorf("read the claims of %d role runs: %w", len(tokens), err)
		}
		roles, err := supervise.DecodeRoleEntries(roleEntries)
		if err != nil {
			return fmt.Errorf("read the claim %s of a role run: %w", token, err)
		}
		held.RoleEntries = roles
		if ready != nil {
			held.LastReady = ready.UTC()
		}
		if handshakeQueued != nil {
			held.Handshake.QueuedAt = handshakeQueued.UTC()
		}
		if handshakeConfirmed != nil {
			held.Handshake.ConfirmedAt = handshakeConfirmed.UTC()
		}
		if stepped != nil {
			held.Step.At = *stepped
		}
		if turnStarted != nil {
			held.Step.TurnStartedAt = *turnStarted
		}
		if reported != nil {
			held.ActivityAt = *reported
		}
		if reminder != nil {
			held.ActivityNextReminderAt = *reminder
		}
		if backgroundSince != nil {
			held.ActivityBackgroundSince = *backgroundSince
		}
		held.ServingRetroRun = supervise.RetroRun(servingRetro)
		if servingOpened != nil {
			held.ServingCheckLook.OpenedAt = *servingOpened
		}
		if pending {
			if queued != nil {
				task.QueuedAt = queued.UTC()
			}
			if confirmed != nil {
				task.ConfirmedAt = *confirmed
			}
			if lookOpened != nil {
				task.CheckLook.OpenedAt = *lookOpened
			}
			task.RetroRun = supervise.RetroRun(taskRetro)
			task.PhaseAssignment = assignmentID != "" && assignmentID == task.ID
			if task.OwnerStep, err = supervise.OwnerStepOf(ownerStep, task.ID); err != nil {
				return fmt.Errorf("read the claim %s of a role run: %w", token, err)
			}
			held.Pending = &task
		}
		found(claim.Token(token), &held)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the claims of %d role runs: %w", len(tokens), err)
	}
	return nil
}
