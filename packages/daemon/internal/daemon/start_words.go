package daemon

import (
	"cmp"
	"context"
	"encoding/json"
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

// taskOfStartRow is the task of a start row as the machine takes it, without its news and its kept decisions.
func taskOfStartRow(row int64, token claim.Token, payload record.SuperviseRequest) supervise.RequestDeliver {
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

type renderedStartWords struct {
	supervise.Delivery
	approvals []record.KeptApproval
}

// startWords is what a start by command says itself, beside the news: nothing where the agent's task or its catch-up
// says it. It also says why its words no longer hold, or "". Of words that are written already it says only that.
func (r *outbox) startWords(ctx context.Context, row int64, of record.StartOf, machine *supervise.Machine, written string) (d renderedStartWords, why string, err error) {
	payload, task := of.Request, taskOfStartRow(row, of.Agent, of.Request)
	if written != "" {
		task.Task = written
	} else if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		switch {
		case payload.Awaiting != nil:
			task.Task, err = workflow.ResumeAwaitedRootTask(ctx, tx, r.records, payload.Tree, *payload.Awaiting, r.gatedSteps)
		case payload.Kept != nil:
			task.Task, d.approvals, err = r.treeStartWithoutKept(ctx, tx, payload)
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
	if d.Delivery, why, err = machine.DeliveryHolds(ctx, task, written == ""); errors.Is(err, supervise.ErrMachineBusy) {
		err = wait.Errorf("the words of a start wait for the machine of %s: %w", of.Agent, err)
	}
	return d, why, err
}

func (r *outbox) treeStartWithoutKept(ctx context.Context, tx pgx.Tx, payload record.SuperviseRequest) (string, []record.KeptApproval, error) {
	if payload.Entry == 0 {
		return "", nil, nil
	}
	root, err := r.records.Issue(ctx, tx, payload.Tree)
	if err != nil || root == nil {
		return "", nil, err
	}
	start, err := workflow.ArchitectStartOf(ctx, tx, r.records, r.engine.RepositoryRenames(), r.gatedSteps, *root)
	if err != nil {
		return "", nil, err
	}
	return workflow.NarrowRootTask(start, payload.Entry, ""), start.ReportedGateApprovals(), nil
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
	if !r.claimByCommand(c) && !supervise.RunsNothingState(held.State) {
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

// startText saves the start's words and owed news. A gate approval report credits its news after a send is confirmed,
// so it can be composed again if the approval is withdrawn while the words are still unsent.
func (r *outbox) startText(ctx context.Context, row record.OutboxRow, of record.StartOf, machine *supervise.Machine) (record.FirstPublish, error) {
	inOrder := func(ctx context.Context, tx pgx.Tx) error {
		_, before, err := waitingStarts(ctx, tx, row.Issue, of.Agent, row.ID)
		if err == nil && before {
			err = wait.Routine(wait.Errorf("the words of a start wait for an earlier message to %s", of.Agent))
		}
		return err
	}
	said := ""
	if first := row.FirstPublish; first != nil {
		if said = first.Message; said == "" || first.Payload != noNews {
			return *first, nil
		}
	} else if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, inOrder); err != nil {
		return record.FirstPublish{}, err
	}
	d, why, err := r.startWords(ctx, row.ID, of, machine, said)
	if err != nil {
		return record.FirstPublish{}, err
	}
	payload := of.Request
	payload.Task = d.Task
	if why != "" {
		r.log.Info("the words of a start no longer hold", "row", row.ID, "claim", of.Agent, "why", why)
		payload.News, payload.RoundNamed = true, false
	}
	if said != "" {
		if why != "" {
			return record.FirstPublish{}, nil
		}
		return *row.FirstPublish, nil
	}
	var written record.FirstPublish
	if err := store.TransactScoped(ctx, r.pool, "write what a start says", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := inOrder(ctx, tx); err != nil {
			return err
		}
		issue, err := r.records.Issue(ctx, tx, row.Issue)
		if err != nil {
			return err
		}
		words := startNews{task: d.Task}
		if of.News && issue != nil {
			if words, err = r.newsOfStart(ctx, tx, *issue, payload, of.Agent); err != nil {
				return err
			}
		}
		if payload.News && !words.says {
			words = startNews{}
		}
		if d.RetroRun > 0 || d.Phase == phase.Retro {
			words.task += d.StepGuidance()
		}
		composed := record.FirstPublish{Message: words.task, Payload: cmp.Or(string(words.news), noNews), DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt)}
		if len(d.approvals) != 0 && why == "" && words.task != "" {
			encoded, err := json.Marshal(d.approvals)
			if err != nil {
				return fmt.Errorf("encode the approvals in the words of the start: %w", err)
			}
			composed.GateApprovals = string(encoded)
		}
		written, err = r.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, composed, nil)
		if err != nil || written != composed || len(words.news) == 0 || written.GateApprovals != "" {
			return err
		}
		return store.TellDesignNews(ctx, tx, fmt.Sprintf("outbox row %d", row.ID), words.news, r.now().UTC())
	}); err != nil {
		return record.FirstPublish{}, fmt.Errorf("write what the start of outbox row %d says: %w", row.ID, err)
	}
	return written, nil
}

func (r *outbox) startGateRecipient(ctx context.Context, row record.OutboxRow, first record.FirstPublish,
	candidate string, approvals []record.KeptApproval) (session string, bound bool, err error) {
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		bound = false
		err := tx.QueryRow(ctx, `select coalesce(first_publish->>'start_session', '') from outbox
			where id = $1 and lease_token = $2 and first_publish->>'dedupe_key' = $3 for no key update`,
			row.ID, row.LeaseToken, first.DedupeKey).Scan(&session)
		if errors.Is(err, pgx.ErrNoRows) {
			return record.ErrOutboxLeaseLost
		}
		if err != nil || session != "" || candidate == "" {
			return err
		}
		for _, approval := range approvals {
			withdrawn, err := r.records.KeptApprovalWithdrawn(ctx, tx, approval)
			if err != nil {
				return err
			}
			if withdrawn {
				_, err = tx.Exec(ctx, `update outbox set first_publish = null where id = $1 and lease_token = $2`, row.ID, row.LeaseToken)
				return err
			}
		}
		_, err = tx.Exec(ctx, `update outbox set first_publish = first_publish || jsonb_build_object('start_session', $3::text)
			where id = $1 and lease_token = $2`, row.ID, row.LeaseToken, candidate)
		if err == nil {
			session = candidate
			bound = true
		}
		return err
	})
	if err != nil {
		return "", false, fmt.Errorf("keep the recipient of the start of %s: %w", row.Issue, err)
	}
	return session, bound, nil
}

func (r *outbox) clearRefusedStartRecipient(ctx context.Context, row record.OutboxRow, session string) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update outbox set first_publish = first_publish - 'start_session'
			where id = $1 and lease_token = $2 and first_publish->>'start_session' = $3`, row.ID, row.LeaseToken, session)
		return err
	})
}

func (r *outbox) sendStartWords(ctx context.Context, first record.FirstPublish, session string) error {
	return r.reportSender(ctx, notify.Message{Target: session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
		Text: first.Message, IdempotencyKey: first.DedupeKey, LiveOnly: true, ConnectedOnly: first.GateApprovals != ""})
}

func startGateApprovals(first record.FirstPublish) ([]record.KeptApproval, error) {
	if first.GateApprovals == "" {
		return nil, nil
	}
	var approvals []record.KeptApproval
	if err := json.Unmarshal([]byte(first.GateApprovals), &approvals); err != nil {
		return nil, fmt.Errorf("read the approvals in a saved start under %s: %w", first.DedupeKey, err)
	}
	return approvals, nil
}

func (r *outbox) recordStartWordsTold(ctx context.Context, row record.OutboxRow, first record.FirstPublish,
	token claim.Token, session string, approvals []record.KeptApproval) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := r.records.MarkProcessed(ctx, tx, record.KeptToldSource, first.DedupeKey)
		if err != nil || !recorded {
			return err
		}
		if first.Payload != noNews {
			if err := store.TellDesignNews(ctx, tx, fmt.Sprintf("outbox row %d", row.ID), []byte(first.Payload), r.now().UTC()); err != nil {
				return err
			}
		}
		_, err = record.TellTakenBackOfCatchUpWithGateApprovals(ctx, tx, r.records, row.Issue, first.DedupeKey, string(token), session,
			record.KeptDecisions{}, approvals, r.now())
		return err
	})
}

func (r *outbox) retryStartWordsTo(ctx context.Context, row record.OutboxRow, first record.FirstPublish, token claim.Token, session string) error {
	approvals, err := startGateApprovals(first)
	if err != nil {
		return err
	}
	told, err := store.ReadOnly(ctx, r.pool, "check whether the start's words were already told", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return r.records.Processed(ctx, tx, record.KeptToldSource, first.DedupeKey)
	})
	if err != nil || told {
		return err
	}
	if err := r.sendStartWords(ctx, first, session); err != nil {
		if errors.Is(err, notify.ErrNoHolder) {
			return nil
		}
		return err
	}
	return r.recordStartWordsTold(ctx, row, first, token, session, approvals)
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
	if first := row.FirstPublish; first != nil && first.GateApprovals != "" {
		session, _, err := r.startGateRecipient(ctx, row, *first, "", nil)
		if err != nil {
			return err
		}
		if session != "" {
			return r.retryStartWordsTo(ctx, row, *first, token, session)
		}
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
		first := record.FirstPublish{Message: message.Text, DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt)}
		if of != nil {
			if first, err = r.startText(ctx, row, *of, machine); err != nil {
				return err
			}
		}
		if first.Message == "" {
			r.log.Info("the words of a start end unsent, because it has nothing to say", "row", row.ID, "claim", token)
			return nil
		}
		approvals, err := startGateApprovals(first)
		if err != nil {
			return err
		}
		session := held.Session
		var bound bool
		err = machine.SendReportReturn(ctx, row.Issue, held.Generation, held.Session, func() error {
			if len(approvals) != 0 {
				session, bound, err = r.startGateRecipient(ctx, row, first, held.Session, approvals)
				if err != nil {
					return err
				}
				if session == "" {
					return wait.Routine(wait.Errorf("the words of %s's start will be composed again after an approval was taken back", token))
				}
			}
			sent = true
			return r.sendStartWords(ctx, first, session)
		})
		if err == nil && sent && len(approvals) != 0 {
			return r.recordStartWordsTold(ctx, row, first, token, session, approvals)
		}
		if sent && bound && (errors.Is(err, notify.ErrNoHolder) || errors.Is(err, notify.ErrRefused)) {
			if clearErr := r.clearRefusedStartRecipient(ctx, row, session); clearErr != nil {
				return errors.Join(err, clearErr)
			}
		}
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
		if of != nil && afterCloseStart(of.Request) {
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
