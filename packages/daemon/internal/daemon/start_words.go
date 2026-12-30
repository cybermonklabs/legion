package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// startCarriesNews says whether the start also says the news of the approved design its agent is owed.
func startCarriesNews(payload record.SuperviseRequest) bool {
	return payload.News || payload.Entry != 0 && !payload.LevelResume()
}

// startWords answers what a start row says that an agent which takes its tasks by command hears from
// nothing else. The step of a worker that holds a launch of a task is in that task. The decisions kept
// for a root are in its catch-up, so the start of a tree is read again without them.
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

// queueStartWords answers the finish of a start row that leaves its words to a message for the agent.
// The message takes the row's place under its id, so a daemon that dies before the finish runs the
// start again and one that dies after it holds the message.
func (r *outbox) queueStartWords(row record.OutboxRow, payload record.SuperviseRequest, words startNews) error {
	message, err := record.NewOutboxRow(row.Issue, record.AgentMessage{Role: payload.Role, Claim: payload.Claim, Start: true, Text: words.task}, r.now().UTC())
	if err != nil {
		return fmt.Errorf("outbox row %d: queue what its start says: %w", row.ID, err)
	}
	message.CreatedAt = row.CreatedAt
	finished := &finishedWith{successor: message}
	if len(words.news) == 0 {
		return finished
	}
	var carried record.DeliveryNews
	if err := json.Unmarshal(words.news, &carried); err != nil {
		return fmt.Errorf("outbox row %d: decode the news its start says: %w", row.ID, err)
	}
	finished.told = func(ctx context.Context, tx pgx.Tx) error { return r.newsTold(ctx, tx, carried) }
	return finished
}

func (r *outbox) newsTold(ctx context.Context, tx pgx.Tx, carried record.DeliveryNews) error {
	for _, listener := range listenersOf(carried) {
		items := make([]record.NewsItem, len(listener.items))
		for i, at := range listener.items {
			items[i] = carried.Items[at].NewsItem()
		}
		if len(items) > 0 {
			if err := r.records.RaiseTold(ctx, tx, listener.issue, listener.audience, listener.agent, items, r.now().UTC()); err != nil {
				return err
			}
		}
		if listener.opening != nil {
			if err := r.records.SettleOpening(ctx, tx, listener.issue, listener.audience, listener.agent, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// agentMessage sends the words of a start to the session its claim runs, once that session answered.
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
