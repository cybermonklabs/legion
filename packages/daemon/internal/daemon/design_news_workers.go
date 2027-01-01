package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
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

func (r *outbox) queueWorkerNews(ctx context.Context, tx pgx.Tx, owed []record.WorkerNews,
	queued []record.OwedHolder, now time.Time) ([]record.TaskWorker, error) {
	var sent []record.TaskWorker
	for _, news := range owed {
		if news.Untold != "" ||
			slices.ContainsFunc(queued, func(start record.OwedHolder) bool { return start.Token == news.Claim }) ||
			slices.ContainsFunc(sent, func(worker record.TaskWorker) bool { return worker.Claim == news.Claim }) {
			continue
		}
		key, ok := news.Claim.IssueKey()
		if !ok {
			return nil, fmt.Errorf("the claim %s of launch %d of %s names no issue", news.Claim, news.Launch, news.Issue)
		}
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		if issue == nil {
			return nil, fmt.Errorf("the record holds no issue %s of the claim %s", key, news.Claim)
		}
		runs, err := r.records.RoleRuns(ctx, tx, []record.RoleRunKey{record.RunKey(news.Claim, *issue, news.Role)})
		if err != nil {
			return nil, err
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
			return nil, err
		}
		row, err := workflow.StartRow(ctx, tx, r.records, issue.Key, request, now)
		if err != nil {
			return nil, err
		}
		if err := r.records.Enqueue(ctx, tx, row); err != nil {
			return nil, err
		}
		sent = append(sent, news.TaskWorker)
	}
	return sent, nil
}

type workerTelling struct {
	News    record.WorkerNews
	Tree    string
	Message notify.Message
	Settle  newsSettlement
	Steps   []record.DeliveryNewsItem
	Opens   []record.DeliveryOpening
	gates   map[record.DesignStep]record.DesignGate
}

type workerNewsOffer struct {
	first    record.FirstPublish
	tellings []workerTelling
}

func workerNewsStart(row record.OutboxRow, payload record.SuperviseRequest) bool {
	return payload.Op == "start" && payload.News && (payload.Role != claim.RoleArchitect || row.Issue != payload.Tree)
}

func (r *outbox) tellTaskWorker(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (bool, error) {
	if !workerNewsStart(row, payload) {
		return false, nil
	}
	if row.FirstPublish != nil {
		var tellings []workerTelling
		if err := json.Unmarshal([]byte(row.FirstPublish.Payload), &tellings); err != nil {
			return true, fmt.Errorf("decode the worker news retained by row %d: %w", row.ID, err)
		}
		return true, r.sendWorkerTellings(ctx, row, payload, tellings)
	}
	offer, err := r.prepareWorkerNews(ctx, row, payload, nil)
	if err != nil || offer == nil {
		return false, err
	}
	if offer.first.DedupeKey != "" {
		kept, same, err := r.keepFirstPublish(ctx, row, offer.first, offer.tellings, nil)
		if err != nil {
			return true, err
		}
		if !same {
			row.FirstPublish = &kept
			return r.tellTaskWorker(ctx, row, payload)
		}
	}
	return true, r.sendWorkerTellings(ctx, row, payload, offer.tellings)
}

func (r *outbox) prepareWorkerNews(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, expired map[string]string) (*workerNewsOffer, error) {
	token, _, err := claim.ResolveSlot(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return nil, fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
	}
	var tellings []workerTelling
	var asks newsAsks
	var recorded newsRecorded
	held, stepsOwed := false, false
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		tellings, asks, held, stepsOwed = nil, newsAsks{}, false, false
		workers, err := record.ClaimTaskWorkers(ctx, tx, token)
		if err != nil || len(workers) == 0 {
			return err
		}
		held = true
		for _, worker := range workers {
			if expired != nil && expired[worker.BindingID] == "" {
				continue
			}
			telling, owed, err := r.readWorkerTelling(ctx, tx, worker)
			if err != nil {
				return err
			}
			stepsOwed = stepsOwed || len(telling.Steps) > 0 || len(telling.Opens) > 0
			if owed {
				tellings = append(tellings, telling)
				if telling.News.Untold == "" {
					asks.add(telling.Tree, telling.News.Items...)
				}
			}
		}
		recorded, err = readNewsRecorded(ctx, tx, r.records, asks, r.now)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the news owed to the task worker %s: %w", token, err)
	}
	if expired != nil && len(tellings) == 0 {
		return &workerNewsOffer{}, nil
	}
	if !held || len(tellings) == 0 && stepsOwed {
		return nil, nil
	}
	if len(tellings) == 0 {
		r.log.Info("outbox news-only start finds nothing owed; finished without acting", "row", row.ID, "issue", row.Issue,
			"role", payload.Role)
		return &workerNewsOffer{}, nil
	}
	read, readErr := r.readChangeSets(ctx, row, asks.pairs, recorded.changes)
	if len(read) > 0 {
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			for _, change := range read {
				if err := r.records.PutDesignChanges(ctx, tx, change); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("record the task workers' change sets for row %d: %w", row.ID, err)
		}
		for _, change := range read {
			recorded.changes[change.VersionPair] = change
		}
	}
	if readErr != nil {
		return nil, readErr
	}
	var first record.FirstPublish
	for i := range tellings {
		telling := &tellings[i]
		news := telling.News
		if news.Untold != "" {
			continue
		}
		telling.Settle = settlementOf(news.Items, recorded, false)
		changes := make([]workflow.NewsChange, len(news.Items))
		for i, item := range news.Items {
			changes[i], _ = recorded.change(item)
		}
		telling.Message = notify.Message{Target: news.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
			Text:           workflow.RenderTaskNews(telling.Tree, news.Issue, news.Task, telling.gates, changes),
			IdempotencyKey: "design-news:" + news.BindingID + ":" + newsVersions(news.Items), LiveOnly: true}
		if old := expired[news.BindingID]; old != "" {
			telling.Message.IdempotencyKey = "design-news:" + news.BindingID + ":after:" + old + ":" + newsVersions(news.Items)
		}
		if first.DedupeKey == "" {
			first.Message, first.DedupeKey = telling.Message.Text, telling.Message.IdempotencyKey
		}
	}
	return &workerNewsOffer{first: first, tellings: tellings}, nil
}

type expiredWorkerNotice struct {
	messageID string
}

func (e *expiredWorkerNotice) Error() string {
	return fmt.Sprintf("the listener's retry window ended for task launch notice %s", e.messageID)
}

func (r *outbox) sendWorkerTellings(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, tellings []workerTelling) error {
	var expired map[string]string
	for _, telling := range tellings {
		err := r.sendWorkerNews(ctx, row, telling)
		var notice *expiredWorkerNotice
		if errors.As(err, &notice) {
			if expired == nil {
				expired = make(map[string]string)
			}
			expired[telling.News.BindingID] = notice.messageID
			continue
		}
		if err != nil {
			return err
		}
	}
	if len(expired) == 0 {
		return nil
	}
	offer, err := r.prepareWorkerNews(ctx, row, payload, expired)
	if err != nil {
		return err
	}
	if offer.first.DedupeKey == "" {
		return nil
	}
	encoded, err := json.Marshal(offer.tellings)
	if err != nil {
		return fmt.Errorf("encode the catch-up offer for row %d: %w", row.ID, err)
	}
	offer.first.Payload = string(encoded)
	successor, err := record.NewOutboxRow(row.Issue, payload, r.now().UTC())
	if err != nil {
		return err
	}
	successor.FirstPublish = &offer.first
	return &finishedWith{successor: successor}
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
	telling := workerTelling{Tree: issue.Tree, gates: facts.Gates}
	if telling.Steps, telling.Opens, err = r.owedToClaim(ctx, tx, facts, *issue, worker.Role, worker.Claim); err != nil {
		return workerTelling{}, false, err
	}
	for _, owed := range record.OwedNews(facts).Workers {
		if owed.BindingID == worker.BindingID {
			telling.News = owed
			return telling, true, nil
		}
	}
	return telling, false, nil
}

func (r *outbox) sendWorkerNews(ctx context.Context, row record.OutboxRow, telling workerTelling) error {
	news := telling.News
	attrs := append([]any{"row", row.ID, "tree", telling.Tree, "versions", newsVersions(news.Items)}, workerAttrs(news.TaskWorker)...)
	if news.Untold != "" {
		r.log.Info(workerPassedOverLine, append(attrs, "reason", workerUntoldWords(news.Untold))...)
		return nil
	}
	pending, err := store.ReadOnly(ctx, r.pool, "read whether the exact worker binding is still owed this delivery", func(ctx context.Context, tx pgx.Tx) ([]record.NewsItem, error) {
		return pendingWorkerItems(ctx, tx, news)
	})
	if err != nil || len(pending) == 0 {
		return err
	}
	if telling.Settle != settleSend {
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
	if telling.Settle == settleSend {
		client, ok := r.dispatch.(dispatch.TaskLaunchNoticeClient)
		if !ok {
			return errors.New("the daemon has no Dispatch client for task launch notices")
		}
		receipt, err := client.PostTaskLaunchNotice(ctx, news.TaskLaunch, news.Session, news.TaskLaunchProof,
			telling.Message.IdempotencyKey, telling.Message.Text)
		if dispatch.NoRouteAtV2(err) || dispatch.NoRoute(err) {
			return wait.Errorf("the design news of %s's %s waits for Dispatch's task launch notice route", news.Issue, news.Task)
		}
		var refused *dispatch.Error
		if errors.As(err, &refused) &&
			(refused.Status == http.StatusConflict && refused.Code == "RUN_REPORT_CONFLICT" ||
				refused.Status == http.StatusNotFound && (refused.Code == "RUN_REPORT_NOT_FOUND" || refused.Code == dispatch.IssueNotFound)) {
			r.log.Info(workerPassedOverLine, append(attrs, "reason", workerNoLongerHolds)...)
			return nil
		}
		if err != nil {
			return fmt.Errorf("tell %s of the approved design: %w", news.Session, err)
		}
		switch receipt.DeliveryState {
		case report.TaskNoticePending:
			return wait.Errorf("the design news of %s's %s waits for the listener to accept message %s", news.Issue, news.Task, receipt.MessageID)
		case report.TaskNoticeSent, report.TaskNoticeQueued:
		case report.TaskNoticeFailed:
			if receipt.RetryWindowEnded {
				return &expiredWorkerNotice{messageID: receipt.MessageID}
			}
			return fmt.Errorf("listener delivery of task launch notice %s failed: %s", receipt.MessageID, receipt.DeliveryError)
		default:
			return fmt.Errorf("unexpected delivery state %q of task launch notice %s", receipt.DeliveryState, receipt.MessageID)
		}
	}
	return store.TransactScoped(ctx, r.pool, "record accepted task worker news", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var locked bool
		err := tx.QueryRow(ctx, `select true from task_agent_launches
			where binding_id = $1::uuid and ended_at is null and session = $2 for update`, news.BindingID, news.Session).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		pending, err := pendingWorkerItems(ctx, tx, news)
		if err != nil || len(pending) == 0 {
			return err
		}
		at := r.now().UTC()
		if err := record.TellTaskWorker(ctx, tx, news.TaskWorker, pending, at); err != nil {
			return err
		}
		for _, item := range telling.Steps {
			if err := r.records.RaiseTold(ctx, tx, item.Issue, item.Audience, item.Agent, []record.NewsItem{item.NewsItem()}, at); err != nil {
				return err
			}
		}
		for _, opening := range telling.Opens {
			if err := r.records.SettleOpening(ctx, tx, opening.Issue, opening.Audience, opening.Agent, false); err != nil {
				return err
			}
		}
		pg.OnCommit(ctx, func() { r.log.Info(workerToldLine, attrs...) })
		return nil
	})
}

func pendingWorkerItems(ctx context.Context, tx pgx.Tx, news record.WorkerNews) ([]record.NewsItem, error) {
	workers, err := record.ClaimTaskWorkers(ctx, tx, news.Claim)
	if err != nil {
		return nil, err
	}
	var pending []record.NewsItem
	for _, worker := range workers {
		if worker.Versions == nil || !sameWorkerBinding(worker, news.TaskWorker) {
			continue
		}
		for _, item := range news.Items {
			if worker.Versions[item.Step] < item.To {
				pending = append(pending, item)
			}
		}
		break
	}
	return pending, nil
}

func sameWorkerBinding(a, b record.TaskWorker) bool {
	return a.TaskLaunch == b.TaskLaunch && a.TaskLaunchProof == b.TaskLaunchProof && a.Session == b.Session
}

func (r *outbox) finishWorkerNews(ctx context.Context, tx pgx.Tx, row record.OutboxRow, payload record.SuperviseRequest,
	finish func(context.Context, pgx.Tx) error) error {
	var saved *string
	err := tx.QueryRow(ctx, `select first_publish->>'payload' from outbox
		where id = $1 and lease_token = $2 for update`, row.ID, row.LeaseToken).Scan(&saved)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var attempted []workerTelling
	if saved != nil {
		if err := json.Unmarshal([]byte(*saved), &attempted); err != nil {
			return fmt.Errorf("decode the worker news retained by row %d at finish: %w", row.ID, err)
		}
	}
	if err := finish(ctx, tx); err != nil {
		return err
	}
	token, _, err := claim.ResolveSlot(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return err
	}
	workers, err := record.ClaimTaskWorkers(ctx, tx, token)
	if err != nil || len(workers) == 0 {
		return err
	}
	keys := make([]string, 0, len(workers))
	for _, worker := range workers {
		keys = append(keys, worker.Issue)
	}
	issues, err := r.records.IssuesByKey(ctx, tx, keys)
	if err != nil {
		return err
	}
	trees := make([]string, 0, len(issues))
	for _, issue := range issues {
		trees = append(trees, issue.Tree)
	}
	slices.Sort(trees)
	now := r.now().UTC()
	for _, tree := range slices.Compact(trees) {
		facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, tree)
		if err != nil {
			return err
		}
		if workerNewsNeedsReconcile(token, record.OwedNews(facts).Workers, attempted) {
			if err := record.QueueDesignNews(ctx, r.records, tx, tree, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func workerNewsNeedsReconcile(token claim.Token, owed []record.WorkerNews, attempted []workerTelling) bool {
	for _, worker := range owed {
		if worker.Claim != token || worker.Untold != "" {
			continue
		}
		for _, item := range worker.Items {
			if !slices.ContainsFunc(attempted, func(previous workerTelling) bool {
				news := previous.News
				return sameWorkerBinding(news.TaskWorker, worker.TaskWorker) && news.Untold == "" &&
					slices.ContainsFunc(news.Items, func(covered record.NewsItem) bool {
						return covered.Step == item.Step && covered.ArtifactID == item.ArtifactID && covered.To == item.To
					})
			}) {
				return true
			}
		}
	}
	return false
}
