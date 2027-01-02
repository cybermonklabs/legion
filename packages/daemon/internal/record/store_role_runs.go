package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *Postgres) RoleRun(ctx context.Context, tx pgx.Tx, token claim.Token, issue Issue, role claim.Role) (RoleRun, error) {
	runs, err := s.RoleRuns(ctx, tx, []RoleRunKey{RunKey(token, issue, role)})
	if err != nil {
		return RoleRun{}, err
	}
	return runs[token], nil
}

type roleRunIdentity struct {
	issue      string
	role       string
	generation string
	start      bool
	named      claim.Token
}

func (s *Postgres) RoleRuns(ctx context.Context, tx pgx.Tx, keys []RoleRunKey) (map[claim.Token]RoleRun, error) {
	runs := make(map[claim.Token]RoleRun, len(keys))
	if len(keys) == 0 {
		return runs, nil
	}
	tokens := make([]string, 0, len(keys))
	issues := make([]string, 0, len(keys))
	seenIssues := make(map[string]struct{}, len(keys))
	candidates := make(map[roleRunIdentity]claim.Token, 2*len(keys))
	for _, key := range keys {
		project, err := claim.ProjectToken(keyProject(key.issue))
		if err != nil {
			return nil, fmt.Errorf("read the run of %s's %s claim %s: %w", key.issue, key.role, key.token, err)
		}
		named, err := SuperviseClaimNamed(project, key.issue, key.role, key.token)
		if err != nil {
			return nil, fmt.Errorf("read the run of %s's %s claim %s: %w", key.issue, key.role, key.token, err)
		}
		candidates[roleRunIdentity{issue: key.issue, role: string(key.role), generation: strconv.FormatUint(key.starts, 10), start: true, named: named}] = key.token
		if key.allStarts {
			candidates[roleRunIdentity{issue: key.issue, role: string(key.role), start: true, named: named}] = key.token
		}
		candidates[roleRunIdentity{issue: key.issue, role: string(key.role), generation: strconv.FormatUint(key.others, 10), named: named}] = key.token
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
		identity := roleRunIdentity{issue: row.Issue, role: role, generation: generation, start: start, named: named}
		token, wanted := candidates[identity]
		if !wanted && start {
			identity.generation = ""
			token, wanted = candidates[identity]
		}
		if !wanted {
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
		c.tree, c.last_start_row, c.stopped_start_row, c.role, c.given_entry, c.role_entries,
		c.last_ready, c.handshake_entry, c.handshake_generation, c.handshake_queued_at, c.handshake_confirmed_at,
		c.update_round, c.serving_retro_run, c.serving_check_look, c.serving_check_opened_at,
		c.session, c.completed_phase_session, c.completed_phase_generation, c.completed_phase_name, c.completed_phase_task, c.completed_phase_entry,
		c.work_revision, c.completed_phase_revision, c.release_stopped,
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
		var servingOpened *time.Time
		var servingRetro, taskRetro uint64
		var assignmentID string
		if err := rows.Scan(&token, &held.State, &held.Launch, &held.Tree, &held.LastStartRow, &held.StoppedStartRow,
			&held.Role, &held.GivenEntry, &roleEntries, &ready, &held.Handshake.Entry, &held.Handshake.Generation, &handshakeQueued, &handshakeConfirmed,
			&held.UpdateRound, &servingRetro, &held.ServingCheckLook.Look, &servingOpened,
			&held.Session, &held.CompletedPhase.Session, &held.CompletedPhase.Generation, &held.CompletedPhase.Phase, &held.CompletedPhase.PlanTask, &held.CompletedPhase.Entry,
			&held.WorkRevision, &held.CompletedPhase.Revision, &held.ProjectReleaseStopped,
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

func (s *Postgres) JoinStartDeliveries(ctx context.Context, tx pgx.Tx, id int64, deliveries []string) (bool, error) {
	joining := StartDeliveries(deliveries...).IDs()
	var carried []string
	err := tx.QueryRow(ctx, `select deliveries from outbox
		where id = $1 and kind = $2 and payload->>'op' = 'start'
		for update`, id, string(OutboxKindSupervise)).Scan(&carried)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the start row %d to join the deliveries %v: %w", id, joining, err)
	}
	joined := StartDeliveries(append(slices.Clone(carried), joining...)...).IDs()
	for _, delivery := range joining {
		if !slices.Contains(joined, delivery) {
			return false, nil
		}
	}
	if slices.Equal(joined, carried) {
		return true, nil
	}
	if _, err := tx.Exec(ctx, `update outbox set deliveries = $2 where id = $1`, id, joined); err != nil {
		return false, fmt.Errorf("join the deliveries %v to the start row %d: %w", joining, id, err)
	}
	return true, nil
}

// LockArchitectStartCauses serializes a role's wake decisions with later notices and retries.
func LockArchitectStartCauses(ctx context.Context, tx pgx.Tx, architect claim.Token) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.architect_start_causes'), hashtext($1))`, string(architect)); err != nil {
		return fmt.Errorf("lock the starts of architect %s: %w", architect, err)
	}
	return nil
}

type StartCauseKind string

const (
	DeliveryStartCause StartCauseKind = "delivery"
	NoticeStartCause   StartCauseKind = "notice"
	TaskStartCause     StartCauseKind = "task"
)

// UnlinkedStartDeliveries returns only deliveries that have not already caused a start of this architect.
func UnlinkedStartDeliveries(ctx context.Context, tx pgx.Tx, architect claim.Token, deliveries []string) ([]string, error) {
	ids := StartDeliveries(deliveries...).IDs()
	if len(ids) == 0 {
		return nil, nil
	}
	var unlinked []string
	err := tx.QueryRow(ctx, `select array(select id from unnest($2::text[]) with ordinality d(id, position)
		where not exists (select from architect_start_causes where architect = $1 and kind = 'delivery' and cause = d.id)
		order by d.position)`, string(architect), ids).Scan(&unlinked)
	return unlinked, err
}

func ArchitectStartForCause(ctx context.Context, tx pgx.Tx, architect claim.Token, kind StartCauseKind, cause string) (int64, error) {
	var start int64
	err := tx.QueryRow(ctx, `select start_row from architect_start_causes where architect = $1 and kind = $2 and cause = $3`,
		string(architect), string(kind), cause).Scan(&start)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return start, err
}

// RememberArchitectStartCauses records the association in the same transaction that creates or joins the start.
// An exact retry may record the association again. The association survives removal of the outbox row.
func RememberArchitectStartCauses(ctx context.Context, tx pgx.Tx, architect claim.Token, start int64, kind StartCauseKind, causes ...string) error {
	if len(causes) == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `insert into architect_start_causes (architect, kind, cause, start_row)
		select $1, $2, cause, $3 from unnest($4::text[]) cause
		on conflict (architect, kind, cause) do update set start_row = excluded.start_row
		where architect_start_causes.start_row = excluded.start_row`, string(architect), string(kind), start, causes)
	if err != nil {
		return fmt.Errorf("record the causes of architect %s's start row %d: %w", architect, start, err)
	}
	if tag.RowsAffected() != int64(len(causes)) {
		return fmt.Errorf("a cause of architect %s's start row %d is already linked to another start", architect, start)
	}
	return nil
}

// ReleaseArchitectStartCauses lets a later wake claim deliveries that an unstarted row left pending.
func ReleaseArchitectStartCauses(ctx context.Context, tx pgx.Tx, architect claim.Token, start int64) error {
	_, err := tx.Exec(ctx, `delete from architect_start_causes where architect = $1 and start_row = $2`, string(architect), start)
	return err
}

// AcceptArchitectStartNotice keeps the actual accepted wire ID with the notice that caused the start.
// The derived ID is an alias when the accepting listener stored the copy under its own event ID.
func AcceptArchitectStartNotice(ctx context.Context, tx pgx.Tx, architect claim.Token, cause, event, alias, holder string) (int64, error) {
	var start int64
	err := tx.QueryRow(ctx, `update architect_start_causes
		set accepted_event = $3, accepted_alias = $4, accepted_holder = $5
		where architect = $1 and kind = 'notice' and cause = $2 and accepted_event is null
		returning start_row`, string(architect), cause, event, alias, holder).Scan(&start)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	ids := StartDeliveries(event, alias).IDs()
	return start, RememberArchitectStartCauses(ctx, tx, architect, start, DeliveryStartCause, ids...)
}
