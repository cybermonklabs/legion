package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func startCarriesNews(payload record.SuperviseRequest) bool {
	return payload.News || payload.Entry != 0 && !payload.LevelResume()
}

func (r *outbox) startWords(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, token claim.Token, assignment bool, news startNews) (startNews, error) {
	said := payload.Task
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		switch {
		case payload.Awaiting != nil:
			said, err = workflow.ResumeAwaitedRootTask(ctx, tx, r.records, payload.Tree, *payload.Awaiting, r.gatedSteps)
		case payload.Kept != nil:
			said, err = r.treeStartWithoutKept(ctx, tx, payload)
		case assignment && payload.Role != claim.RoleArchitect:
			var held bool
			if held, err = taskClaimHeldTx(ctx, tx, token); held {
				said = ""
			}
		}
		return err
	}); err != nil {
		return startNews{}, fmt.Errorf("read what the start of %s's %s says beside its task: %w", issue.Key, payload.Role, err)
	}
	if said == payload.Task {
		return news, nil
	}
	payload.Task = said
	if !startCarriesNews(payload) {
		return startNews{task: said}, nil
	}
	return r.newsForStart(ctx, issue, payload, token)
}

func (r *outbox) treeStartWithoutKept(ctx context.Context, tx pgx.Tx, payload record.SuperviseRequest) (string, error) {
	if payload.Entry == 0 {
		return "", nil
	}
	root, err := r.records.Issue(ctx, tx, payload.Tree)
	if err != nil || root == nil {
		return "", err
	}
	start, err := workflow.ArchitectStartOf(ctx, tx, r.records, r.engine.RepositoryRenames(), r.gatedSteps, *root)
	if err != nil {
		return "", err
	}
	return workflow.NarrowRootTask(start, payload.Entry, ""), nil
}

func (r *outbox) queueStartWords(row record.OutboxRow, payload record.SuperviseRequest, task *supervise.RequestDeliver, words startNews) error {
	text := words.task
	if task.RetroRun > 0 || task.Phase == phase.Retro {
		text += supervise.Delivery{RetroRun: task.RetroRun, Phase: task.Phase, PhaseAssignment: task.PhaseAssignment}.StepGuidance()
	}
	message, err := record.NewOutboxRow(row.Issue, record.AgentMessage{Role: payload.Role, Claim: payload.Claim, Start: true, Text: text,
		Holds: &record.StartHolds{WaitID: payload.WaitID, Phase: payload.Phase, Generation: task.Generation, Entry: task.Entry,
			PlanTask: payload.PlanTask, OwnerStep: payload.OwnerStep, CheckLook: payload.CheckLook, CheckOpenedAt: payload.CheckOpenedAt,
			LookID: payload.LookID, RetroRun: payload.RetroRun, RetroWake: payload.RetroWake}}, r.now().UTC())
	if err != nil {
		return fmt.Errorf("outbox row %d: queue what its start says: %w", row.ID, err)
	}
	message.CreatedAt = row.CreatedAt
	finished := &finishedWith{successor: message}
	if len(words.news) == 0 {
		return finished
	}
	finished.told = func(ctx context.Context, tx pgx.Tx) error {
		return store.TellDesignNews(ctx, tx, fmt.Sprintf("outbox row %d", row.ID), words.news, r.now().UTC())
	}
	return finished
}

func (r *outbox) agentMessage(ctx context.Context, row record.OutboxRow, message record.AgentMessage) error {
	if !message.Start {
		return fmt.Errorf("no executor sends a message for a released agent of %s", row.Issue)
	}
	if r.reportSender == nil || r.supervisor == nil {
		return errors.New("the executor of a start's words has no Envoy sender or no claim supervisor")
	}
	token, _, err := claim.ResolveSlot(r.project, row.Issue, message.Role, message.Claim)
	if err != nil {
		return err
	}
	machine, release, found, err := r.supervisor.MachineOf(ctx, token)
	if err != nil {
		return err
	}
	if !found {
		r.log.Info("the words of a start end unsent, because no claim holds its role", "row", row.ID, "claim", token)
		return nil
	}
	defer release()
	held, sent := machine.Claim(), false
	why, err := machine.DeliveryHolds(ctx, startDelivery(row.ID, message.Role, message.Holds))
	switch {
	case errors.Is(err, supervise.ErrMachineBusy):
		return wait.Errorf("the words of a start wait for the machine of %s: %w", token, err)
	case err != nil:
		return err
	case why != "":
		r.log.Info("the words of a start end unsent, because they no longer hold", "row", row.ID, "claim", token, "why", why)
		return nil
	}
	if supervise.SaidReady(held.State) {
		err := machine.SendReportReturn(ctx, row.Issue, held.Generation, held.Session, func() error {
			sent = true
			return r.reportSender(ctx, notify.Message{Target: held.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
				Text: message.Text, IdempotencyKey: record.OutboxPublishKey(row.ID, row.CreatedAt), LiveOnly: true})
		})
		switch {
		case errors.Is(err, supervise.ErrMachineBusy):
			return wait.Errorf("the words of a start wait for the machine of %s: %w", token, err)
		case err != nil || sent:
			return err
		}
	}
	if held.ProjectReleased() && !held.StopHolds() {
		leaves, err := r.bootLeaves(ctx, []store.ProjectReleaseClaim{{Token: token, Issue: row.Issue, Role: held.Role}})
		if err != nil {
			return err
		}
		if !leaves[token] {
			return wait.Routine(wait.Errorf("the words of a start wait for the next boot to start claim %s, which a project release stopped", token))
		}
	}
	over, err := r.overClaimsOf(ctx, row.Issue)
	if err != nil {
		return err
	}
	if over[token] || supervise.ClaimOver(&held) {
		r.log.Info("the words of a start end unsent, because its claim is over", "row", row.ID, "claim", token)
		return nil
	}
	return wait.Routine(wait.Errorf("the words of a start wait for the session of claim %s, which is %s", token, held.State))
}

func startDelivery(row int64, role claim.Role, holds *record.StartHolds) supervise.Delivery {
	d := supervise.Delivery{ID: fmt.Sprintf("%s%d", outboxDeliveryPrefix, row), Role: role}
	if holds == nil {
		d.CheckLook.Look = 1
		return d
	}
	if holds.RetroWake {
		d.ID = supervise.RetroWakeTaskID(d.ID)
	}
	d.WaitID, d.Phase, d.Generation, d.Entry, d.PlanTask = holds.WaitID, holds.Phase, holds.Generation, holds.Entry, holds.PlanTask
	d.CheckLook, d.LookID = supervise.CheckLook{Look: holds.CheckLook, OpenedAt: holds.CheckOpenedAt}, holds.LookID
	d.RetroRun = supervise.RetroRun(holds.RetroRun)
	if holds.OwnerStep != nil {
		step := supervise.OwnerStepRun(*holds.OwnerStep)
		d.OwnerStep = &step
	}
	return d
}
