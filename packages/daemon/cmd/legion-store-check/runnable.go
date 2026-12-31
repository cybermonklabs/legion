package main

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func readRunnable(ctx context.Context, conn *pgx.Conn) ([]string, error) {
	rows, err := conn.Query(ctx, "select id, kind, issue, payload from outbox where kind = 'supervise' and payload->>'op' in ('start', 'end_session')")
	if err != nil {
		return nil, err
	}
	queued, err := pgx.CollectRows(rows, func(from pgx.CollectableRow) (record.OutboxRow, error) {
		var row record.OutboxRow
		err := from.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload)
		return row, err
	})
	if err != nil {
		return nil, err
	}
	sessions, err := readSessionNames(ctx, conn)
	if err != nil {
		return nil, err
	}
	runnable := []string{}
	for _, row := range queued {
		runs := false
		err := guarded(func() error {
			return store.TransactWith(ctx, conn, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				runs, err = outboxRuns(ctx, tx, row, sessions)
				return err
			})
		})
		if err != nil && serverFault(err) {
			return nil, err
		}
		if err == nil && runs {
			runnable = append(runnable, strconv.FormatInt(row.ID, 10))
		}
	}
	return runnable, nil
}

func outboxRuns(ctx context.Context, tx pgx.Tx, row record.OutboxRow, sessions *sessionNames) (bool, error) {
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return false, err
	}
	payload, _ := decoded.(record.SuperviseRequest)
	token, named := agentOf(row.Issue, payload.Role, payload.Claim)
	issue, err := record.NewStore().Issue(ctx, tx, row.Issue)
	if err != nil || issue == nil || !named || payload.Tree != issue.Tree || payload.Generation != issue.GenerationOf(payload.Op, payload.Role) {
		return false, err
	}
	var stored bool
	var held supervise.Claim
	if err := tx.QueryRow(ctx, "select exists (select from claims where token = $1)", string(token)).Scan(&stored); err != nil {
		return false, err
	}
	if stored {
		if held, err = store.ClaimTx(ctx, tx, token); err != nil {
			return false, err
		}
	}
	if payload.Op == "end_session" {
		return stored && stopReaches(payload, held) && (held.State == supervise.StateQueued || !held.RunsNothing()) && workflow.StopActs(row.ID, payload, held.LastStartRow, nil), nil
	}
	if stop, err := store.ClaimStartStop(ctx, tx, token, row.ID); err != nil || stop != 0 || !reachesItsAgent(row.ID, payload, held) || !sessions.belongTo(held) {
		return false, err
	}
	if launches, err := canLaunch(ctx, tx, *issue, payload.Role); err != nil || !launches {
		return false, err
	}
	if works, err := issueTakesStart(ctx, tx, *issue, payload, held); err != nil || !works || payload.Phase == "" {
		return works, err
	}
	return stepTakesStart(ctx, tx, *issue, token, payload)
}

func stopReaches(payload record.SuperviseRequest, held supervise.Claim) bool {
	return payload.Phase == "" && payload.PodUID == "" &&
		(payload.TurnStart == nil || !held.LastTurnStart.Truncate(time.Microsecond).After(*payload.TurnStart))
}

func canLaunch(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) (bool, error) {
	if _, err := issue.Repository(); err != nil {
		return false, err
	}
	if !claim.IsBuiltin(role) {
		if _, found, err := record.NewStore().PlanRoleOf(ctx, tx, issue.Key, string(role)); err != nil || !found {
			return false, err
		}
	}
	project, err := claim.ProjectToken(claim.ProjectOfKey(issue.Key))
	if err != nil {
		return false, err
	}
	tree, found, err := treelifecycle.Read(ctx, tx, project, issue.Tree)
	return found && !tree.CleanupStarted, err
}

func hasItsOwnCondition(payload record.SuperviseRequest) bool {
	return payload.FirstMessage || payload.News || payload.CheckLook != 0 || !payload.CheckOpenedAt.IsZero() || payload.RetroRun != 0 ||
		payload.RetroWake || payload.WaitID != "" || payload.OwnerStep != nil || payload.AfterSignOff || payload.Awaiting != nil || payload.Kept != nil ||
		payload.MinPluginContract != 0
}

func reachesItsAgent(row int64, payload record.SuperviseRequest, held supervise.Claim) bool {
	given := payload.Entry > 0 && !payload.ResendEntry && payload.Entry <= held.GivenEntryOf(payload.Role) || slices.Contains(held.DeliveredRows, row)
	superseded := row < held.LastStartRow && held.SessionOfAnotherAgent(payload.Agent)
	if given || superseded || held.State == supervise.StateFailed && payload.RuleResume {
		return false
	}
	return payload.Phase == "" || held.Pending == nil || held.HoldsEntryOf(payload.Role, payload.Entry) ||
		!held.Pending.StillWorked(payload.Generation, payload.Phase, supervise.StateQueued)
}

func issueTakesStart(ctx context.Context, tx pgx.Tx, issue record.Issue, payload record.SuperviseRequest, held supervise.Claim) (bool, error) {
	if hasItsOwnCondition(payload) || payload.CanStartReleasedAcceptanceArchitect(issue) ||
		payload.Role == claim.RoleArchitect && (payload.Phase != "" || issue.Phase == phase.Admitted && !held.Launched()) {
		return false, nil
	}
	records := record.NewStore()
	root, err := records.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil || !pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow) {
		return false, err
	}
	if record.HeldFor(issue, record.HoldTaskStopped) {
		if stopped, err := workflow.StoppedStepRole(ctx, records, tx, issue, payload.PlanTask); err != nil || stopped == payload.Role {
			return false, err
		}
	}
	if payload.Agent != "" || held.State != supervise.StateQueued || held.SessionAgent == "" {
		return true, nil
	}
	role, agent, stands, err := workflow.StandingStepAgent(ctx, records, tx, issue)
	return err == nil && (!stands || role != payload.Role || !held.SessionOfAnotherAgent(agent)), err
}

func stepTakesStart(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token, payload record.SuperviseRequest) (bool, error) {
	records := record.NewStore()
	if payload.Phase == phase.Retro {
		retros, err := records.RetrosOfRun(ctx, tx, issue.Key, payload.Generation)
		if err != nil || slices.ContainsFunc(retros, record.RunRetro.Open) {
			return false, err
		}
	}
	stands, err := records.StepStands(ctx, tx, issue.Key, payload.Generation, token, payload.Phase, payload.PlanTask)
	if err != nil || !stands {
		return false, err
	}
	run, _, err := records.RunOfClaim(ctx, tx, issue.Key, payload.Generation, token)
	return err == nil && payload.Entry == run.Entry.Entry && (payload.PlanTask == "" || payload.PlanTask == run.Ref.Task().String()) && payload.Role == run.Role, err
}
