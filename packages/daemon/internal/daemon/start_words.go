package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func startCarriesNews(payload record.SuperviseRequest) bool {
	return payload.News || payload.Entry != 0 && !payload.LevelResume()
}

// noNews is the payload of a start's stored text that holds no news of the design.
const noNews = "null"

// startTask is the task of a start row as the machine takes it, without its news and its kept decisions.
func startTask(row int64, token claim.Token, payload record.SuperviseRequest) supervise.RequestDeliver {
	generation, id := payload.Generation, fmt.Sprintf("%s%d", outboxDeliveryPrefix, row)
	if payload.RetroWake {
		generation, id = 0, supervise.RetroWakeTaskID(id)
	}
	task := supervise.RequestDeliver{Claim: token, Task: payload.Task, MinPluginContract: payload.MinPluginContract,
		Phase: payload.Phase, Generation: generation,
		Entry: payload.Entry, Role: payload.Role, ResendEntry: payload.ResendEntry, RoundNamed: payload.RoundNamed,
		LookID:   payload.LookID,
		RetroRun: supervise.RetroRun(payload.RetroRun), Agent: payload.Agent,
		ID: id, Row: row, Reason: wakeReason(payload.WakeKind, payload.WakeDetail), NewsOnly: payload.News, PlanTask: payload.PlanTask, Branch: payload.Branch, WaitID: payload.WaitID}
	if payload.CheckLook > 0 {
		task.CheckLook = supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}
	}
	if step := payload.OwnerStep; step != nil {
		run := supervise.OwnerStepRun(*step)
		task.OwnerStep = &run
	}
	task.PhaseAssignment = payload.Phase != "" && !payload.News && payload.WakeKind == "" &&
		payload.CheckLook == 0 && payload.RetroRun == 0 && !payload.RetroWake &&
		(payload.Entry > 0 || payload.LevelResume())
	if task.PhaseAssignment {
		task.PhaseAssignmentEntry = payload.Entry
	}
	if payload.LevelResume() {
		task.Entry = 0
	}
	return task
}

// startWords is what a start by command says itself, beside the news: nothing where the agent's task or its catch-up
// says it. It also says why its words no longer hold, or "". Of words that are written already it says only that.
func (r *outbox) startWords(ctx context.Context, row int64, of record.StartOf, machine *supervise.Machine, written string) (d supervise.Delivery, why string, err error) {
	payload, task := of.Request, startTask(row, of.Agent, of.Request)
	if written != "" {
		task.Task = written
	} else if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		switch {
		case payload.Awaiting != nil:
			task.Task, err = workflow.ResumeAwaitedRootTask(ctx, tx, r.records, payload.Tree, *payload.Awaiting, r.gatedSteps)
		case payload.Kept != nil:
			task.Task, err = r.treeStartWithoutKept(ctx, tx, payload)
		case task.PhaseAssignment && payload.Role != claim.RoleArchitect:
			var held bool
			if held, err = taskClaimHeldTx(ctx, tx, of.Agent); held {
				task.Task = ""
			}
		}
		return err
	}); err != nil {
		return d, "", fmt.Errorf("read what the start of %s says beside its task: %w", of.Agent, err)
	}
	if task.Task == "" {
		return d, "", nil
	}
	if d, why, err = machine.DeliveryHolds(ctx, task, written == "" || startTextFault("repeat-reads-again")); errors.Is(err, supervise.ErrMachineBusy) {
		err = wait.Errorf("the words of a start wait for the machine of %s: %w", of.Agent, err)
	}
	return d, why, err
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

func (r *outbox) startMessage(issue string, payload record.SuperviseRequest, token claim.Token) (record.OutboxRow, error) {
	return record.NewOutboxRow(issue, record.AgentMessage{Role: payload.Role, Claim: payload.Claim, Start: true,
		Of: &record.StartOf{Agent: token, News: startCarriesNews(payload), Request: payload}}, r.now().UTC())
}

func (r *outbox) queueStartWords(row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) error {
	message, err := r.startMessage(row.Issue, payload, token)
	if err != nil {
		return fmt.Errorf("outbox row %d: queue what its start says: %w", row.ID, err)
	}
	message.CreatedAt = row.CreatedAt
	return &finishedWith{successor: message}
}

// takesTasksByCommand answers from the record, because the look at the news holds the tree lock and may take no machine's.
func (r *outbox) takesTasksByCommand(agent record.OwedHolder) bool {
	held := agent.Run.Claim
	if held == nil {
		return false
	}
	c := supervise.Claim{Token: agent.Token, Role: held.Role, Generation: held.Launch, Pending: held.Pending}
	if !r.claimByCommand(c) && !supervise.RunsNothingState(held.State) && !startTextFault("setting-alone") {
		// A process that still runs keeps its way when its role leaves the setting.
		c.Locator = &runtime.Locator{}
	}
	return r.claimByCommand(c)
}

func (r *outbox) claimByCommand(c supervise.Claim) bool {
	return r.supervisor != nil && r.supervisor.deps.TaskByCommand != nil && r.supervisor.deps.TaskByCommand(c)
}

// waitingStarts says of the messages of an agent's starts, beside message row: whether one that carries news is not
// written yet, and whether one has to end before row is written, because it is older or written already.
func waitingStarts(ctx context.Context, tx pgx.Tx, issue string, agent claim.Token, row int64) (news, before bool, err error) {
	if err := tx.QueryRow(ctx, `select coalesce(bool_or(first_publish is null and payload->'of' ? 'news'), false),
		coalesce(bool_or(id < $4 or first_publish is not null), false)
		from outbox where issue = $1 and kind = $2 and payload->'of'->>'agent' = $3 and id <> $4`,
		issue, string(record.OutboxKindAgentMessage), string(agent), row).Scan(&news, &before); err != nil {
		return false, false, fmt.Errorf("read which messages of a start wait for %s: %w", agent, err)
	}
	return news, before, nil
}

// startText is the text of a start's message, or "" where it has nothing to say. It is written once: the start's own
// words while they hold, and the news its agent is owed at that moment, together with the marks that the agent was
// told of it. Every later try has the same text, unless it holds words of the start alone that hold no more.
func (r *outbox) startText(ctx context.Context, row record.OutboxRow, of record.StartOf, machine *supervise.Machine) (string, error) {
	inOrder := func(ctx context.Context, tx pgx.Tx) error {
		_, before, err := waitingStarts(ctx, tx, row.Issue, of.Agent, row.ID)
		if err == nil && before && !startTextFault("no-order") {
			err = wait.Routine(wait.Errorf("the words of a start wait for an earlier message to %s", of.Agent))
		}
		return err
	}
	said := ""
	if first := row.FirstPublish; first != nil {
		if said = first.Message; said == "" || first.Payload != noNews {
			return said, nil
		}
	} else if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, inOrder); err != nil && !startTextFault("composes-behind") {
		return "", err
	}
	d, why, err := r.startWords(ctx, row.ID, of, machine, said)
	if err != nil {
		return "", err
	}
	payload := of.Request
	payload.Task = d.Task
	if why != "" {
		r.log.Info("the words of a start no longer hold", "row", row.ID, "claim", of.Agent, "why", why)
		payload.News, payload.RoundNamed = true, false
	}
	if said != "" {
		if why != "" {
			if !startTextFault("repeat-not-checked") {
				return "", nil
			}
		}
		if startTextFault("repeat-composed-again") {
			d, _, err = r.startWords(ctx, row.ID, of, machine, "")
			return d.Task + d.StepGuidance(), err
		}
		return said, nil
	}
	var written record.FirstPublish
	if err := store.TransactScoped(ctx, r.pool, "write what a start says", faultLock(treelock.Exclusive()), func(ctx context.Context, tx pgx.Tx) error {
		if err := inOrder(ctx, tx); err != nil {
			return err
		}
		issue, err := r.records.Issue(ctx, tx, row.Issue)
		if err != nil {
			return err
		}
		words := startNews{task: d.Task}
		if of.News && issue != nil && !(why != "" && startTextFault("news-dropped-with-words")) {
			if words, err = r.newsOfStart(ctx, tx, *issue, payload, of.Agent); err != nil {
				return err
			}
		}
		if payload.News && !words.says {
			words = startNews{}
		}
		if d.RetroRun > 0 || d.Phase == phase.Retro {
			if !startTextFault("no-guidance") {
				words.task += d.StepGuidance()
			}
		}
		composed := record.FirstPublish{Message: words.task, Payload: cmp.Or(string(words.news), noNews), DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt)}
		written, err = r.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, composed, nil)
		if err != nil || written != composed || len(words.news) == 0 || startTextFault("marks-lost") {
			return err
		}
		return store.TellDesignNews(ctx, tx, fmt.Sprintf("outbox row %d", row.ID), words.news, r.now().UTC())
	}); err != nil {
		return "", fmt.Errorf("write what the start of outbox row %d says: %w", row.ID, err)
	}
	return written.Message, nil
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
	held, sent, of := machine.Claim(), false, message.Of
	if supervise.SaidReady(held.State) {
		text := message.Text
		if of != nil {
			if text, err = r.startText(ctx, row, *of, machine); err != nil {
				return err
			}
		}
		if text == "" {
			r.log.Info("the words of a start end unsent, because it has nothing to say", "row", row.ID, "claim", token)
			return nil
		}
		err := machine.SendReportReturn(ctx, row.Issue, held.Generation, held.Session, func() error {
			sent = true
			return r.reportSender(ctx, notify.Message{Target: held.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
				Text: text, IdempotencyKey: record.OutboxPublishKey(row.ID, row.CreatedAt), LiveOnly: true})
		})
		switch {
		case errors.Is(err, supervise.ErrMachineBusy):
			return wait.Errorf("the words of a start wait for the machine of %s: %w", token, err)
		case err != nil || sent:
			return err
		}
	}
	over, err := r.overClaimsOf(ctx, row.Issue)
	if err != nil {
		return err
	}
	if over[token] || supervise.ClaimOver(&held) {
		ended := true
		if of != nil && afterCloseStart(of.Request) && !startTextFault("retro-over-at-once") {
			_, why, err := r.startWords(ctx, row.ID, *of, machine, of.Request.Task)
			if err != nil {
				return err
			}
			ended = why != ""
		}
		if ended {
			r.log.Info("the words of a start end unsent, because its claim is over", "row", row.ID, "claim", token)
			return nil
		}
	}
	return wait.Routine(wait.Errorf("the words of a start wait for the session of claim %s, which is %s", token, held.State))
}
