package main

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func readRunnable(ctx context.Context, conn *pgx.Conn, derived []string) ([]string, error) {
	rows, err := conn.Query(ctx, "select id, kind, issue, payload from outbox where kind = 'supervise' and payload->>'op' in ('start', 'end_session') and first_publish is null")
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
		id, runs := strconv.FormatInt(row.ID, 10), false
		err := guarded(func() error {
			return store.TransactWith(ctx, conn, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				runs, err = outboxRuns(ctx, tx, row, slices.Contains(derived, id), sessions)
				return err
			})
		})
		if err != nil && serverFault(err) {
			return nil, err
		}
		if err == nil && runs {
			runnable = append(runnable, id)
		}
	}
	return runnable, nil
}

func outboxRuns(ctx context.Context, tx pgx.Tx, row record.OutboxRow, derived bool, sessions *sessionNames) (bool, error) {
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return false, err
	}
	payload, _ := decoded.(record.SuperviseRequest)
	token, named := agentOf(row.Issue, payload.Role, payload.Claim)
	issue, err := record.NewStore().Issue(ctx, tx, row.Issue)
	if err != nil || issue == nil || !named || !saysOnlyJudgedFields(row, payload.Op, derived) ||
		payload.Tree != issue.Tree || payload.Generation != issue.GenerationOf(payload.Op, payload.Role) {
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
	if fits, err := textCanBeSent(ctx, tx, *issue, payload, held.Pending); err != nil || !fits {
		return false, err
	}
	if works, err := issueTakesStart(ctx, tx, *issue, payload, held); err != nil || !works {
		return false, err
	}
	if payload.Phase != "" {
		if works, err := stepTakesStart(ctx, tx, *issue, token, payload); err != nil || !works {
			return false, err
		}
	}
	waits, err := waitsForAPerson(ctx, tx, *issue, token, payload, stored, held)
	return !waits, err
}

func stopReaches(payload record.SuperviseRequest, held supervise.Claim) bool {
	return payload.TurnStart == nil || !held.LastTurnStart.Truncate(time.Microsecond).After(*payload.TurnStart)
}

func canLaunch(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) (bool, error) {
	if _, err := issue.Repository(); err != nil {
		return false, err
	}
	planned, found, err := record.NewStore().PlanRoleOf(ctx, tx, issue.Key, string(role))
	if err != nil || !found && !claim.IsBuiltin(role) {
		return false, err
	}
	if !fitsOneFrame(planned.Prompt) {
		return false, nil
	}
	project, err := claim.ProjectToken(claim.ProjectOfKey(issue.Key))
	if err != nil {
		return false, err
	}
	tree, found, err := treelifecycle.Read(ctx, tx, project, issue.Tree)
	return found && !tree.CleanupStarted, err
}

func fitsOneFrame(text string) bool {
	length, err := shimwire.FrameLen(shimwire.LauncherStart{Files: map[string]string{runtime.SystemPromptFile: text}})
	return err == nil && length <= shimwire.MaxFrameBytes/2
}

func textCanBeSent(ctx context.Context, tx pgx.Tx, issue record.Issue, payload record.SuperviseRequest, unread *supervise.Delivery) (bool, error) {
	plan, err := record.NewStore().Plan(ctx, tx, issue.Key, payload.Generation)
	if err != nil {
		return false, err
	}
	waiting := []supervise.Delivery{{Task: payload.Task, PlanTask: payload.PlanTask, Phase: payload.Phase, Generation: payload.Generation}}
	if unread != nil {
		waiting = append(waiting, *unread)
	}
	for _, sent := range waiting {
		text := sent.Task
		if plan != nil && sent.Phase != "" && sent.Generation != 0 {
			text = workflow.SentTask(text, sent.PlanTask, plan)
		}
		var reports, news string
		if err := tx.QueryRow(ctx, `select coalesce((select string_agg(body, '') from shared_return_reports where issue = $1 and generation = $2 and task = $3), ''),
			coalesce((select string_agg(to_jsonb(c)::text, '') from design_changes c
				join design_gates g on g.artifact_id = c.artifact_id and g.approved_version = c.to_version where g.issue = $4), '')`,
			issue.Key, int64(payload.Generation), sent.PlanTask, issue.Tree).Scan(&reports, &news); err != nil || !fitsOneFrame(text+reports+news) {
			return false, err
		}
	}
	return true, nil
}

func reachesItsAgent(row int64, payload record.SuperviseRequest, held supervise.Claim) bool {
	superseded := row < held.LastStartRow && held.SessionOfAnotherAgent(payload.Agent)
	if superseded || slices.Contains(held.DeliveredRows, row) || supervise.IsGone(held.State) && payload.RuleResume {
		return false
	}
	unread := held.Pending
	if unread == nil {
		return true
	}
	if held.NeedsPluginContract(unread.MinPluginContract) || unread.TaskLaunch != nil && payload.Task != "" {
		return false
	}
	return payload.Phase == "" || !unread.StillWorked(payload.Generation, payload.Phase, supervise.StateQueued) ||
		held.HoldsEntryOf(payload.Role, payload.Entry) && isTheTaskOf(payload, held.Issue, *unread)
}

func isTheTaskOf(payload record.SuperviseRequest, issue string, unread supervise.Delivery) bool {
	if unread.Relaunch() || unread.RetroWake() || unread.UpdateAsk() {
		return false
	}
	start := supervise.Delivery{Task: payload.Task, RoundNamed: payload.RoundNamed, PlanTask: payload.PlanTask, Agent: payload.Agent,
		Branch: cmp.Or(payload.Branch, claim.IssueBranch(issue)), PhaseAssignmentEntry: payload.Entry,
		ID: unread.ID, Reason: unread.Reason, MinPluginContract: unread.MinPluginContract, Generation: unread.Generation, Entry: unread.Entry,
		Role: unread.Role, Phase: unread.Phase, PhaseAssignment: unread.PhaseAssignment, PhaseAssignmentRevision: unread.PhaseAssignmentRevision,
		QueuedAt: unread.QueuedAt, DeliveredAt: unread.DeliveredAt, MarkedBy: unread.MarkedBy, Interrupted: unread.Interrupted,
		Prompted: unread.Prompted, OutOfMemory: unread.OutOfMemory, SendFailures: unread.SendFailures,
		LastSendFailureAt: unread.LastSendFailureAt, LastSendError: unread.LastSendError, AnsweredFailures: unread.AnsweredFailures,
		AnsweredTold: unread.AnsweredTold, IssuedSends: unread.IssuedSends, ShimRecord: unread.ShimRecord,
		ProviderErrorRetries: unread.ProviderErrorRetries, ProviderErrorNote: unread.ProviderErrorNote}
	if payload.StartAt != nil {
		start.StartAt = supervise.StartAt(*payload.StartAt)
	}
	unread.PlanTask, unread.Agent, unread.Branch = cmp.Or(unread.PlanTask, start.PlanTask), cmp.Or(unread.Agent, start.Agent), unread.BranchOf(issue)
	unread.PhaseAssignmentEntry, unread.StartAt = cmp.Or(unread.PhaseAssignmentEntry, start.PhaseAssignmentEntry), cmp.Or(unread.StartAt, start.StartAt)
	return reflect.DeepEqual(unread, start)
}

func issueTakesStart(ctx context.Context, tx pgx.Tx, issue record.Issue, payload record.SuperviseRequest, held supervise.Claim) (bool, error) {
	if payload.CanStartReleasedAcceptanceArchitect(issue) {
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
	if payload.Agent != "" || held.SessionAgent == "" {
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
