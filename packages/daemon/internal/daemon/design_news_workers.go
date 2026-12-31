package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"

	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
)

const (
	workerPassedOverLine = "outbox news of the approved design passes over a task worker"
	workerToldLine       = "outbox news of the approved design reached a task worker"
	workerNoLongerHolds  = "Dispatch says that its launch does not hold the task now"
)

func workerUntoldWords(reason record.UntoldReason) string {
	switch reason {
	case record.UntoldMerged:
		return "the pull request of its issue is merged"
	case record.UntoldDone:
		return "its issue is done"
	case record.UntoldOutOfWorkflow:
		return "its issue is out of the workflow"
	case record.UntoldUnrecorded:
		return "the record names no version that its session started from"
	}
	return "the design gate of its tree is closed; it is told when the gate opens"
}

func workerAttrs(worker record.TaskWorker) []any {
	return []any{"issue", worker.Issue, "task", worker.Task, "attempt", worker.Attempt, "launch", worker.Launch, "role", worker.Role,
		"claim", worker.Claim, "session", worker.Session}
}

func newsVersions(items []record.NewsItem) string {
	versions := make([]string, len(items))
	for i, item := range items {
		versions[i] = fmt.Sprintf("%s@%d", item.Step, item.To)
	}
	return strings.Join(versions, ",")
}

func (r *outbox) queueWorkerNews(ctx context.Context, tx pgx.Tx, owed []record.WorkerNews, recorded newsRecorded,
	queued []record.OwedHolder, now time.Time) (sent []record.TaskWorker, raised int, err error) {
	for _, news := range owed {
		if news.Untold != "" {
			continue
		}
		switch settlementOf(news.Items, recorded, false) {
		case settleLater:
			continue
		case settleRaise:
			if err := record.TellTaskWorker(ctx, tx, news.TaskWorker, news.Items, now); err != nil {
				return nil, 0, err
			}
			raised++
			continue
		}
		if slices.ContainsFunc(queued, func(start record.OwedHolder) bool { return start.Token == news.Claim }) ||
			slices.ContainsFunc(sent, func(worker record.TaskWorker) bool { return worker.Claim == news.Claim }) {
			continue
		}
		key, ok := news.Claim.IssueKey()
		if !ok {
			return nil, 0, fmt.Errorf("the claim %s of launch %d of %s names no issue", news.Claim, news.Launch, news.Issue)
		}
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return nil, 0, err
		}
		if issue == nil {
			return nil, 0, fmt.Errorf("the record holds no issue %s of the claim %s", key, news.Claim)
		}
		runs, err := r.records.RoleRuns(ctx, tx, []record.RoleRunKey{record.RunKey(news.Claim, *issue, news.Role)})
		if err != nil {
			return nil, 0, err
		}
		if record.NewsStartQueued(runs[news.Claim]) {
			continue
		}
		request := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: news.Role,
			Generation: issue.GenerationOf("start", news.Role), News: true}
		if news.Role != claim.RoleArchitect {
			request.Phase = stepplan.RunsAs(string(news.Role))
		}
		if request.Claim, err = record.SuperviseClaimNamed(r.project, issue.Key, news.Role, news.Claim); err != nil {
			return nil, 0, err
		}
		row, err := workflow.StartRow(ctx, tx, r.records, issue.Key, request, now)
		if err != nil {
			return nil, 0, err
		}
		if err := r.records.Enqueue(ctx, tx, row); err != nil {
			return nil, 0, err
		}
		sent = append(sent, news.TaskWorker)
	}
	return sent, raised, nil
}

type workerTelling struct {
	news   record.WorkerNews
	tree   string
	text   string
	settle newsSettlement
	steps  []record.DeliveryNewsItem
	opens  []record.DeliveryOpening
}

func (r *outbox) tellTaskWorker(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (bool, error) {
	if payload.Role == claim.RoleArchitect && row.Issue == payload.Tree {
		return false, nil
	}
	token, _, err := claim.ResolveSlot(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return false, fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
	}
	var tellings []workerTelling
	held, stepsOwed := false, false
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		tellings, held, stepsOwed = nil, false, false
		workers, err := record.ClaimTaskWorkers(ctx, tx, token)
		if err != nil || len(workers) == 0 {
			return err
		}
		held = true
		for _, worker := range workers {
			telling, owed, err := r.readWorkerTelling(ctx, tx, worker)
			if err != nil {
				return err
			}
			stepsOwed = stepsOwed || len(telling.steps) > 0 || len(telling.opens) > 0
			if owed {
				tellings = append(tellings, telling)
			}
		}
		return nil
	}); err != nil {
		return false, fmt.Errorf("read the news owed to the task worker %s: %w", token, err)
	}
	if !held || len(tellings) == 0 && stepsOwed {
		return false, nil
	}
	if len(tellings) == 0 {
		r.log.Info("outbox news-only start finds nothing owed; finished without acting", "row", row.ID, "issue", row.Issue,
			"role", payload.Role)
		return true, nil
	}
	for _, telling := range tellings {
		if err := r.sendWorkerNews(ctx, row, telling); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (r *outbox) readWorkerTelling(ctx context.Context, tx pgx.Tx, worker record.TaskWorker) (workerTelling, bool, error) {
	issue, err := r.records.Issue(ctx, tx, worker.Issue)
	if err != nil || issue == nil {
		return workerTelling{}, false, err
	}
	facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, issue.Tree)
	if err != nil {
		return workerTelling{}, false, err
	}
	telling := workerTelling{tree: issue.Tree}
	if telling.steps, telling.opens, err = r.owedToClaim(ctx, tx, facts, *issue, worker.Role, worker.Claim); err != nil {
		return workerTelling{}, false, err
	}
	owed := record.OwedNews(facts).Workers
	at := slices.IndexFunc(owed, func(news record.WorkerNews) bool { return news.BindingID == worker.BindingID })
	if at < 0 {
		return telling, false, nil
	}
	telling.news = owed[at]
	var asks newsAsks
	asks.add(issue.Tree, telling.news.Items...)
	recorded, err := readNewsRecorded(ctx, tx, r.records, asks, r.now)
	if err != nil {
		return workerTelling{}, false, err
	}
	telling.settle = settlementOf(telling.news.Items, recorded, false)
	if telling.settle == settleLater {
		return telling, true, nil
	}
	changes := make([]workflow.NewsChange, len(telling.news.Items))
	for i, item := range telling.news.Items {
		changes[i], _ = recorded.change(item)
	}
	telling.text = workflow.RenderTaskNews(issue.Tree, issue.Key, worker.Task, facts.Gates, changes)
	return telling, true, nil
}

func (r *outbox) sendWorkerNews(ctx context.Context, row record.OutboxRow, telling workerTelling) error {
	news := telling.news
	attrs := append([]any{"row", row.ID, "tree", telling.tree, "versions", newsVersions(news.Items)}, workerAttrs(news.TaskWorker)...)
	if news.Untold != "" {
		r.log.Info(workerPassedOverLine, append(attrs, "reason", workerUntoldWords(news.Untold))...)
		return nil
	}
	if telling.settle == settleLater {
		return store.TransactScoped(ctx, r.pool, "queue design news", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			return record.QueueDesignNews(ctx, r.records, tx, telling.tree, r.now().UTC())
		})
	}
	work, ok := r.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return fmt.Errorf("cannot read whether launch %d of %s's %s holds its task", news.Launch, news.Issue, news.Task)
	}
	eligible, err := work.TaskLaunchEligible(ctx, news.TaskLaunch, news.Session, news.TaskLaunchProof)
	if err != nil && !taskCustodyRefusal(err) {
		return err
	}
	if err != nil || !eligible {
		r.log.Info(workerPassedOverLine, append(attrs, "reason", workerNoLongerHolds)...)
		return nil
	}
	paused, err := store.ReadOnly(ctx, r.pool, "read the project pause for the design news", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		pause, found, err := store.OpenOrLastPauseTx(ctx, tx, r.dispatchProject)
		return found && !pause.Ended(), err
	})
	if err != nil {
		return err
	}
	if paused {
		return wait.Errorf("the design news of %s's %s waits for project %s to resume", news.Issue, news.Task, r.dispatchProject)
	}
	if telling.settle == settleSend {
		if r.reportSender == nil {
			return errors.New("the daemon has no session sender for the design news")
		}
		if err := r.reportSender(ctx, notify.Message{Target: news.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
			Text: telling.text, IdempotencyKey: "design-news:" + news.BindingID + ":" + newsVersions(news.Items), LiveOnly: true}); err != nil {
			return fmt.Errorf("tell %s of the approved design: %w", news.Session, err)
		}
	}
	return r.settleUnderFacts(ctx, func(ctx context.Context, tx pgx.Tx) error {
		at := r.now().UTC()
		if err := record.TellTaskWorker(ctx, tx, news.TaskWorker, news.Items, at); err != nil {
			return err
		}
		for _, item := range telling.steps {
			if err := r.records.RaiseTold(ctx, tx, item.Issue, item.Audience, item.Agent, []record.NewsItem{item.NewsItem()}, at); err != nil {
				return err
			}
		}
		for _, opening := range telling.opens {
			if err := r.records.SettleOpening(ctx, tx, opening.Issue, opening.Audience, opening.Agent, false); err != nil {
				return err
			}
		}
		pg.OnCommit(ctx, func() { r.log.Info(workerToldLine, attrs...) })
		return nil
	})
}
