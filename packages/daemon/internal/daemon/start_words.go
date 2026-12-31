package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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
	says := func(words startNews) (record.OutboxRow, error) {
		message, err := r.startMessage(row.Issue, payload, task, words)
		if err != nil {
			return record.OutboxRow{}, fmt.Errorf("outbox row %d: queue what its start says: %w", row.ID, err)
		}
		message.CreatedAt = row.CreatedAt
		return message, nil
	}
	message, err := says(words)
	if err != nil {
		return err
	}
	if len(words.news) == 0 {
		return &finishedWith{successor: message}
	}
	return &finishedWith{news: func(ctx context.Context, tx pgx.Tx) error {
		token, _, err := claim.ResolveSlot(r.project, row.Issue, payload.Role, payload.Claim)
		if err != nil {
			return err
		}
		waits, err := r.newsWaits(ctx, tx, row.Issue, token)
		if err != nil {
			return err
		}
		next := message
		if waits && !(judgeFault("task-ignores-waiting-news") && words.own != "") {
			if words.own == "" || payload.News || judgeFault("own-words-dropped") {
				return nil
			}
			if next, err = says(startNews{task: words.own, roundNamed: payload.RoundNamed}); err != nil {
				return err
			}
		}
		_, err = r.records.EnqueueUnder(ctx, tx, row.ID, next)
		return err
	}}
}

func (r *outbox) newsLooksAgain(tree string) error {
	return &finishedWith{news: func(ctx context.Context, tx pgx.Tx) error { return r.queueNewsLook(ctx, tx, tree) }}
}

func (r *outbox) queueNewsLook(ctx context.Context, tx pgx.Tx, tree string) error {
	look, err := record.NewOutboxRow(tree, record.DesignNewsReconcile{}, r.now().UTC())
	if err != nil {
		return err
	}
	if judgeFault("a-look-joins-one-that-ran") {
		return record.QueueDesignNews(ctx, r.records, tx, tree, r.now().UTC())
	}
	return r.records.Enqueue(ctx, tx, look)
}

func (r *outbox) lookAfterNews(ctx context.Context, tx pgx.Tx, row record.OutboxRow, alsoOfNewsAlone bool) error {
	if row.Kind != record.OutboxKindAgentMessage {
		return nil
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	message, ok := payload.(record.AgentMessage)
	if !ok || message.Holds == nil || len(message.Holds.News) == 0 || message.Holds.NewsOnly && !alsoOfNewsAlone || judgeFault("no-look-after-a-task-with-news") && !message.Holds.NewsOnly {
		return nil
	}
	issue, err := r.records.Issue(ctx, tx, row.Issue)
	if err != nil || issue == nil {
		return err
	}
	return r.queueNewsLook(ctx, tx, issue.Tree)
}

func (r *outbox) startMessage(issue string, payload record.SuperviseRequest, task *supervise.RequestDeliver, words startNews) (record.OutboxRow, error) {
	news, err := words.storedNews()
	if err != nil {
		return record.OutboxRow{}, err
	}
	return record.NewOutboxRow(issue, record.AgentMessage{Role: payload.Role, Claim: payload.Claim, Start: true, Text: words.task,
		Holds: &record.StartHolds{WaitID: payload.WaitID, Phase: payload.Phase, Generation: task.Generation, Entry: task.Entry,
			PlanTask: payload.PlanTask, OwnerStep: payload.OwnerStep, CheckLook: payload.CheckLook, CheckOpenedAt: payload.CheckOpenedAt,
			LookID: payload.LookID, RetroRun: payload.RetroRun, RetroWake: payload.RetroWake, News: news, NewsOnly: payload.News,
			RoundNamed: words.roundNamed, PhaseAssignment: task.PhaseAssignment}}, r.now().UTC())
}

func (n startNews) storedNews() ([]byte, error) {
	return withTree(n.news, &record.DeliveryTree{})
}

func withTree(news []byte, tree *record.DeliveryTree) ([]byte, error) {
	if len(news) == 0 {
		return nil, nil
	}
	var carried record.DeliveryNews
	if err := json.Unmarshal(news, &carried); err != nil {
		return nil, fmt.Errorf("read the news that a start's words carry: %w", err)
	}
	carried.Tree = tree
	return json.Marshal(carried)
}

func newsAsLastSent(news []byte, last *record.FirstPublish) ([]byte, error) {
	if last == nil || len(news) == 0 {
		return news, nil
	}
	var sent record.DeliveryNews
	if err := json.Unmarshal([]byte(last.Payload), &sent); err != nil {
		return nil, fmt.Errorf("read the news of the last send of a start's words: %w", err)
	}
	if sent.Tree == nil || judgeFault("the-tree-is-read-again") {
		return news, nil
	}
	return withTree(news, sent.Tree)
}

func (r *outbox) wordsToSend(ctx context.Context, row record.OutboxRow, text string, news []byte) (record.FirstPublish, error) {
	last := row.FirstPublish
	if last != nil && last.Message == text {
		return *last, nil
	}
	if last != nil && judgeFault("other-words-keep-the-key") {
		return record.FirstPublish{Message: text, Payload: string(news), DedupeKey: last.DedupeKey}, nil
	}
	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
	said := text
	if last != nil && !judgeFault("the-key-forgets-the-key-before") {
		said = last.DedupeKey + "\n" + text
	}
	sum := sha256.Sum256([]byte(said))
	words := record.FirstPublish{Message: text, Payload: "null", DedupeKey: key + ":" + hex.EncodeToString(sum[:8])}
	if len(news) > 0 {
		words.Payload = string(news)
	}
	keeping, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	if err := store.Transact(keeping, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.KeepLastPublish(ctx, tx, row, words)
	}); err != nil {
		return record.FirstPublish{}, fmt.Errorf("keep the words of outbox row %d before they are sent: %w", row.ID, err)
	}
	return words, nil
}

func (r *outbox) stoppedByCommand(start record.OwedHolder) bool {
	held := start.Run.Claim
	if judgeFault("a-stop-is-not-seen-by-the-look") {
		return false
	}
	return held.StopHolds() && r.supervisor != nil && r.supervisor.deps.TaskByCommand != nil &&
		r.supervisor.deps.TaskByCommand(supervise.Claim{Token: start.Token, Role: held.Role, Generation: held.Launch, Pending: held.Pending})
}

func (r *outbox) queueNewsMessage(ctx context.Context, tx pgx.Tx, facts record.NewsFacts, start record.OwedHolder, request record.SuperviseRequest) error {
	words, err := r.newsOfStart(ctx, tx, facts, start.Issue, request, start.Token)
	if err != nil || !words.says {
		return err
	}
	if judgeFault("news-of-a-stopped-agent-is-not-marked-as-news-alone") {
		request.News = false
	}
	message, err := r.startMessage(start.Issue.Key, request, &supervise.RequestDeliver{Generation: request.Generation}, words)
	if err != nil {
		return fmt.Errorf("queue the news of the design for %s, which a person or the controller stopped: %w", start.Token, err)
	}
	return r.records.Enqueue(ctx, tx, message)
}

func saysOf(d supervise.Delivery) string {
	if d.RetroRun > 0 || d.Phase == phase.Retro {
		return d.Task + d.StepGuidance()
	}
	return d.Task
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
	stored, last := startDelivery(row.ID, message), row.FirstPublish
	news := stored.News
	if stored.News, err = newsAsLastSent(news, last); err != nil {
		return err
	}
	d, why, err := machine.DeliveryHolds(ctx, stored)
	if err == nil && why == "" && last != nil && saysOf(d) != last.Message && !judgeFault("an-old-picture-under-new-words") {
		stored.News = news
		d, why, err = machine.DeliveryHolds(ctx, stored)
	}
	if err == nil && why == "" && (stored.NewsOnly || judgeFault("a-task-is-replaced-by-newer-news")) && len(stored.News) > 0 {
		why, err = r.newsReplaced(ctx, held.Tree, row.Issue, message, token)
	}
	switch {
	case errors.Is(err, supervise.ErrMachineBusy):
		return wait.Errorf("the words of a start wait for the machine of %s: %w", token, err)
	case err != nil:
		return err
	case why != "" && (len(stored.News) == 0 || !record.ClaimEnded(held.State) || judgeFault("news-of-a-failed-agent-ends")):
		r.log.Info("the words of a start end unsent, because they no longer hold", "row", row.ID, "claim", token, "why", why)
		return nil
	}
	if supervise.SaidReady(held.State) {
		words, err := r.wordsToSend(ctx, row, saysOf(d), d.News)
		if err != nil {
			return err
		}
		err = machine.SendReportReturn(ctx, row.Issue, held.Generation, held.Session, func() error {
			sent = true
			return r.reportSender(ctx, notify.Message{Target: held.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
				Text: words.Message, IdempotencyKey: words.DedupeKey, LiveOnly: true})
		})
		switch {
		case errors.Is(err, supervise.ErrMachineBusy):
			return wait.Errorf("the words of a start wait for the machine of %s: %w", token, err)
		case err != nil:
			return err
		case sent && len(d.News) > 0:
			return &finishedWith{news: func(ctx context.Context, tx pgx.Tx) error {
				if judgeFault("told-of-the-news-of-now") {
					return store.TellDesignNews(ctx, tx, fmt.Sprintf("outbox row %d", row.ID), d.News, r.now().UTC())
				}
				return store.TellDesignNews(ctx, tx, fmt.Sprintf("outbox row %d", row.ID), []byte(words.Payload), r.now().UTC())
			}}
		case sent:
			return nil
		}
	}
	over, err := r.overClaimsOf(ctx, row.Issue)
	if err != nil {
		return err
	}
	ended := over[token] || supervise.ClaimOver(&held)
	if ended || held.ProjectReleased() && !held.StopHolds() {
		leaves, err := r.bootLeaves(ctx, []store.ProjectReleaseClaim{{Token: token, Issue: row.Issue, Role: held.Role}})
		if err != nil {
			return err
		}
		if !leaves[token] {
			return wait.Routine(wait.Errorf("the words of a start wait while claim %s, which is %s, still has work that can start it again", token, held.State))
		}
		if ended {
			r.log.Info("the words of a start end unsent, because its claim is over", "row", row.ID, "claim", token)
			return nil
		}
	}
	return wait.Routine(wait.Errorf("the words of a start wait for the session of claim %s, which is %s", token, held.State))
}

func (r *outbox) newsReplaced(ctx context.Context, tree, issue string, message record.AgentMessage, token claim.Token) (why string, err error) {
	var carried record.DeliveryNews
	if err := json.Unmarshal(message.Holds.News, &carried); err != nil {
		return "", fmt.Errorf("read the news that a message for %s carries: %w", token, err)
	}
	var items []record.DeliveryNewsItem
	var openings []record.DeliveryOpening
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, tree)
		if err != nil {
			return err
		}
		member, err := r.records.Issue(ctx, tx, issue)
		if err != nil || member == nil {
			return err
		}
		items, openings, err = r.owedToClaim(ctx, tx, facts, *member, message.Role, token)
		return err
	}); err != nil {
		return "", fmt.Errorf("read the news that %s is owed: %w", token, err)
	}
	newer := slices.ContainsFunc(items, func(owed record.DeliveryNewsItem) bool {
		return slices.ContainsFunc(carried.Items, func(item record.DeliveryNewsItem) bool {
			return item.Issue == owed.Issue && item.Audience == owed.Audience && item.Agent == owed.Agent &&
				item.Step == owed.Step && item.Artifact == owed.Artifact && item.To != owed.To
		})
	}) || !judgeFault("a-newer-opening-replaces-nothing") && slices.ContainsFunc(openings, func(owed record.DeliveryOpening) bool {
		return slices.ContainsFunc(carried.Openings, func(opening record.DeliveryOpening) bool {
			return opening.Issue == owed.Issue && opening.Audience == owed.Audience && opening.Agent == owed.Agent && opening.Seq != owed.Seq
		})
	})
	if newer {
		return "newer news of the approved design took the place of what it carries", nil
	}
	return "", nil
}

func (r *outbox) newsWaits(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (bool, error) {
	rows, err := tx.Query(ctx, `select distinct payload->>'role', coalesce(payload->>'claim', '') from outbox
		where issue = $1 and kind = $2 and payload->'holds' ? 'news'`, issue, string(record.OutboxKindAgentMessage))
	if err != nil {
		return false, fmt.Errorf("read which messages with news wait for the agents of %s: %w", issue, err)
	}
	type named struct {
		Role  claim.Role
		Claim claim.Token
	}
	agents, err := pgx.CollectRows(rows, pgx.RowToStructByPos[named])
	if err != nil {
		return false, fmt.Errorf("read which messages with news wait for the agents of %s: %w", issue, err)
	}
	for _, agent := range agents {
		waiting, _, err := claim.ResolveSlot(r.project, issue, agent.Role, agent.Claim)
		if err != nil {
			return false, err
		}
		if waiting == token && !(judgeFault("two-names-are-two-agents") && string(agent.Claim) != "" && agent.Role != claim.RoleArchitect) {
			return true, nil
		}
	}
	return false, nil
}

func startDelivery(row int64, message record.AgentMessage) supervise.Delivery {
	d := supervise.Delivery{ID: fmt.Sprintf("%s%d", outboxDeliveryPrefix, row), Role: message.Role, Task: message.Text}
	holds := message.Holds
	if holds == nil {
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
	d.News, d.NewsOnly, d.RoundNamed, d.PhaseAssignment = holds.News, holds.NewsOnly, holds.RoundNamed, holds.PhaseAssignment
	return d
}
