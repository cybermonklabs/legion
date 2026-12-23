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

// RoleRun reads one claim's run of issue as the store holds it (RunKey): the claim with token, and
// the queued supervise rows of that claim of role (rows that name it, or name none where it is the
// role's own claim). RoleRuns owns the query shape, so the one-claim caller and a state-report batch
// share it.
func (s *Postgres) RoleRun(ctx context.Context, tx pgx.Tx, token claim.Token, issue Issue, role claim.Role) (RoleRun, error) {
	runs, err := s.RoleRuns(ctx, tx, []RoleRunKey{RunKey(token, issue, role)})
	if err != nil {
		return RoleRun{}, err
	}
	return runs[token], nil
}

// roleRunIdentity is a candidate role run as an outbox supervise row names it: its issue, the
// payload's role and generation exactly as Postgres renders them (`payload->>'role'`,
// `payload->>'generation'`), whether the row is a start, and the claim the payload names, "" for a
// row that names none and so stands for the role's own claim, so a row is matched before it is
// decoded. A key names two: its starts at the generation a start of the role serves, and its other
// rows at the issue's own generation (RoleRunKey).
type roleRunIdentity struct {
	issue      string
	role       string
	generation string
	start      bool
	named      claim.Token
}

// RoleRuns reads the queued supervise rows and the claims of keys in two bounded queries. The
// outbox query reads the selected issues' supervise rows by the outbox_issue index with each
// payload's role and generation as text, whether it is a start and the claim it names, each row's
// age in the store's own clock (QueuedSupervise.Age) and whether a live lease holds the row at that
// same now() (QueuedSupervise.Running), and decodes only the rows of keys' runs: a start at the
// generation its key gives starts, every other row at the issue's own generation (RoleRunKey). A
// row is a key's when it names the claim SuperviseClaimNamed names for the key's token: none where
// that token is the role's own, else the token. A key it refuses fails the read. The project of
// that rule is the project token of the issue's key (claim.ProjectToken of keyProject), which is
// the project of every row a daemon runs (claim.KeyOfProject, dueRowsSQL), and the spelling
// internal/store takes for a row's own claim (heldMessageForNoClaimThisPodAnswers in
// store/idle.go, QueuedUpdateAsks in store/update_asks.go). Only matching rows are decoded, so a
// row that does not decode fails only a read of its own run. A token read under two roles, the
// claim of an agent whose key names steps of two roles that run at one time, has one run holding
// the queued rows of each of its keys, and a rule over one role's entry reads that role's rows of
// it alone (workflow.OwedEntry): each key's rows are matched, where reading the token's first key
// alone left the other role's rows unread.
//
// The rows are read first and the claims second, and that order is what makes the two answers
// safe to judge together under a READ COMMITTED transaction, which every fact handler's is
// (intake.ApplyFact opens it with the default options): there the two statements share no
// snapshot, each takes one of its own, and a writer may commit between them. A caller that reads
// under REPEATABLE READ has one snapshot for both statements and no such gap at all, as the
// boot's report of the claims nothing will wake does (internal/daemon's reportStranded, then
// workflow.Stranded). Every writer that turns a queued start into claim state commits the claim
// before it deletes the row — the outbox runs the row through the claim's machine, which
// persists the claim's new state, and finishes the row in a transaction after that
// (internal/daemon's outbox: supervise, then settle, then finish) — so a row the first statement
// misses was deleted before the second one ran, and the second one reads the claim state that
// delete stands for. Reading the rows first is therefore what keeps a caller from ever seeing a
// queued start gone beside a claim that has not yet moved, which is the one pair a rule that
// weighs a claim against rows it has read would take for a worker nothing is starting again
// (workflow.StartFor, for admit's resumeSlottedWorkers and startMidPhaseMembers; RoleClaims
// says what the same order means for a caller that reads the claims alone).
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
		token, wanted := candidates[roleRunIdentity{issue: row.Issue, role: role, generation: generation, start: start, named: named}]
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

// RoleClaims reads the claims of tokens and nothing else, keyed by token: RoleRuns' second
// statement alone, for a caller that judges a role run by its claim and never reads the queued
// starts beside it (admit's finishFencedStarts, through stopOutlivedStart; the outbox's
// check_look row after a project's pause, internal/daemon's lookBoundAfterPause; the workflow's
// move into merging, which reads the merger's launch, workflow's askMergerAtEntry; the owner
// walk's read of the architect claims of a tree's issues, ArchitectRuns; the boot's pass over
// the open production checks, workflow's RepairOpenChecks; and a close's read of the claims it
// keeps, workflow's tellKeptTurns). A token the store holds no claim for is absent from the
// answer, which is the nil claim RoleRuns reports for it. It saves admit's caller RoleRuns' first
// statement, which selects and strictly decodes every supervise row of every issue that owes a
// start, once per admission pass.
//
// Nothing of the ordering RoleRuns sets out is given up, and admit's caller leans on it: these
// claims must be read after the owed rows they are judged against, so that a stop made between
// the two reads is in the claim read here and the rule acts on this pass rather than the next.
// The mark it weighs each owed row against is RoleClaim.RetiredAtWriteMark, taken in store's
// putClaim, whose doc holds what the sequence behind it orders. That is where the call sits —
// the pass reads its owed rows into record.LineFacts first, and weighs them here after.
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

// readRoleClaims hands each claim of tokens to found, in no order: the one statement RoleRuns and
// RoleClaims share, with the task pending on each claim read beside it (the two tables are
// written apart and read together, as claimSelect reads them). The task's id is read with it,
// since the id is what says a delivery is the daemon's own delivery of a relaunch's record, which
// a reader of a role run reads as no work (supervise.Delivery.Relaunch; workflow's owed and
// readyWorkerTask). So is whether the task is one of news alone (supervise.Delivery.NewsOnly),
// read from the delivery's own column (pending_task_deliveries.news_only), which is no task of its
// phase to any reader of a role run (supervise.Delivery.StillWorked, supervise.HoldsWork) and no
// task of an entry, so it holds no sweep's start back (workflow.ArchitectStartPending). So is the
// production check look the task was queued for and that look's id (check_look, check_opened_at,
// look_id; zero and "" for a task of no look, and "" for a look task an older daemon queued): a
// look's task whose look no longer holds (LookHolds) is no work to the ready of a phase worker
// (workflow's readyWorkerTask), and the boot reads it to judge whether an open look gets a new
// look id and a new task (workflow.Engine.RepairOpenChecks). The id is read for those two tests
// alone, and nothing logs it. So are the retro run the task is of (retro_run, 0 for a task of no
// retro) and the retro run and production check look the claim was left serving
// (serving_retro_run, serving_check_look, serving_check_opened_at): their one reader is the
// close's notice to a kept turn, which tells no turn of a retro or of an open look that its phase
// work stops (workflow's phaseTurn).
// So is the run of the owner step the task carries (supervise.Delivery.OwnerStep, owner_step,
// read only under the task's own delivery id): the owner-step rule passes over an owner holding,
// unconfirmed, the boot's task of that run (workflow's ownerHoldsAcceptanceTask), so the catch-up
// at its relaunch's ready does not tell the step a second time.
//
// The task is read as the entry it is of, the two moments of its handshake — queued when the
// delivery was written, confirmed when a turn of the claim's worker took it — and whether a let-go
// took it back from a turn (interrupted), with the moment the claim's agent last said it was ready
// (last_ready) and the claim's own handshake of the last entry it was queued a task of
// (handshake_*), whose queued moment is when that entry's task was first queued, however many
// times it was queued again, and whose confirmed moment is when a turn first confirmed one. Those
// are what say an architect took nothing — the task of the entry its row names, standing
// unconfirmed, counted while the claim's agent is up from the later of that entry's first
// queueing and the agent's ready — and when the bound of a root slow before its gate starts,
// which the admission pass reads of every root it weighs (admit's architectStalls).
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
		coalesce(d.retro_run, 0), d.owner_step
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
		// owner_step is nullable (migration 20261223015237_delivery_plugin_contract_floor): only the
		// boot's start of an owner step for an architect on an older plugin writes it, under its
		// delivery's id (supervise.OwnerStepOf).
		var ownerStep []byte
		// last_ready is nullable (migration 20261029121000_claim_death_and_start_causes): a claim
		// whose agent has never said it was ready has none, and the zero time is what says so.
		var ready *time.Time
		// Both handshake moments are nullable (migration 20261114020537_claim_entry_handshake): a
		// claim queued no task of an entry has neither, and one no turn confirmed such a task of
		// has no confirmed moment. The zero time left in each is what says so.
		var handshakeQueued, handshakeConfirmed *time.Time
		// Both step columns are nullable (migration 20261107052815_claim_step_record): a claim
		// whose agent has neither stepped nor begun a turn has neither, and the zero time left
		// in the step record is what says so to its reader (supervise.StepRecord.LastStep).
		var stepped, turnStarted *time.Time
		// The three activity moments are nullable (migrations 20261101214123_claim_session_activity
		// and 20261220044941_claim_background_since): a session that has reported nothing has no
		// activity_at, one that armed no reminder has no activity_next_reminder_at, and one whose
		// newest report says nothing runs has no activity_background_since. The zero time left in
		// each is what says so to the rule that reads them (workflow.SilentPhaseWorker,
		// workflow.BackgroundStalledWorker).
		var reported, reminder, backgroundSince *time.Time
		// serving_check_opened_at is nullable (migration 20261105231916_production_check_role_and_wake):
		// a claim that served no look has none, and the zero time left in its look is what says so.
		var servingOpened *time.Time
		var servingRetro, taskRetro uint64
		if err := rows.Scan(&token, &held.State, &held.Launch, &held.Tree, &held.SuspendedBy, &held.LastStartRow, &held.RetiredAtWriteMark,
			&held.Role, &held.GivenEntry, &roleEntries, &ready, &held.Handshake.Entry, &held.Handshake.Generation, &handshakeQueued, &handshakeConfirmed,
			&held.UpdateRound, &stepped, &turnStarted, &reported, &held.ActivityBackground, &backgroundSince, &reminder,
			&servingRetro, &held.ServingCheckLook.Look, &servingOpened,
			&held.Session, &held.CompletedPhase.Session, &held.CompletedPhase.Generation, &held.CompletedPhase.Phase, &held.CompletedPhase.PlanTask, &held.CompletedPhase.Entry,
			&held.WorkRevision, &held.CompletedPhase.Revision,
			&pending, &task.ID, &task.Generation, &task.Phase, &task.Entry, &task.Role, &queued, &confirmed, &task.Interrupted, &task.NewsOnly,
			&task.CheckLook.Look, &lookOpened, &task.LookID, &taskRetro, &ownerStep); err != nil {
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
