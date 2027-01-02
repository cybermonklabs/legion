package daemon

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *outbox) deliverWorkerApprovals(ctx context.Context, row record.OutboxRow) error {
	var facts record.NewsFacts
	var workers []record.WorkerApproval
	var pairs []record.VersionPair
	var changes map[record.VersionPair]record.DesignChanges
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		workers, pairs = nil, nil
		pause, found, err := store.OpenOrLastPauseTx(ctx, tx, r.dispatchProject)
		if err != nil || found && !pause.Ended() {
			return err
		}
		facts, err = record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, row.Issue)
		if err != nil {
			return err
		}
		workers, err = record.OwedWorkerApprovals(ctx, tx, row.Issue, facts)
		if err != nil {
			return err
		}
		for _, worker := range workers {
			if !prepareWorkerApproval(worker) {
				continue
			}
			for _, item := range worker.Items {
				if pair, ok := item.Pair(); ok && !slices.Contains(pairs, pair) {
					pairs = append(pairs, pair)
				}
			}
		}
		changes, err = r.records.DesignChangesOf(ctx, tx, pairs)
		return err
	}); err != nil {
		return err
	}
	if len(workers) == 0 {
		return nil
	}
	client, ok := r.dispatch.(dispatch.TaskLaunchNoticeClient)
	if !ok {
		return errors.New("the daemon has no Dispatch client for task approval notices")
	}
	read, readErr := r.readChangeSets(ctx, row, pairs, changes)
	if len(read) > 0 {
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			for _, change := range read {
				if err := r.records.PutDesignChanges(ctx, tx, change); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		for _, change := range read {
			changes[change.VersionPair] = change
		}
	}
	var failed error
	for _, worker := range workers {
		if err := r.deliverWorkerApproval(ctx, row.Issue, facts.Gates, worker, changes, client); err != nil {
			failed = errors.Join(failed, err)
		}
	}
	return errors.Join(readErr, failed)
}

func prepareWorkerApproval(worker record.WorkerApproval) bool {
	return worker.Open && len(worker.Items) > 0 && (worker.Offer == nil || worker.Offer.Failed &&
		(worker.Offer.ExpiredMessageID != "" || workerApprovalSupersedes(worker.Items, worker.Offer.Items)))
}

func workerApprovalSupersedes(current, previous []record.NewsItem) bool {
	return slices.ContainsFunc(current, func(item record.NewsItem) bool {
		return !slices.ContainsFunc(previous, func(saved record.NewsItem) bool {
			return item.Step == saved.Step && item.ArtifactID == saved.ArtifactID && item.To <= saved.To
		})
	})
}

func (r *outbox) deliverWorkerApproval(ctx context.Context, tree string, gates map[record.DesignStep]record.DesignGate,
	worker record.WorkerApproval, changes map[record.VersionPair]record.DesignChanges, client dispatch.TaskLaunchNoticeClient) error {
	offer := worker.Offer
	prepared := prepareWorkerApproval(worker)
	if prepared {
		var after string
		if offer != nil {
			after = offer.ExpiredMessageID
		}
		key := workerApprovalKey(worker.BindingID, after, worker.Items)
		items := make([]workflow.NewsChange, 0, len(worker.Items))
		for _, item := range worker.Items {
			pair, known := item.Pair()
			if !known {
				items = append(items, workflow.NewsChange{Step: item.Step, HistoryUnread: &record.DesignHistoryUnread{
					DesignHistoryQuestion: item.Question(), Reason: "no starting version was recorded for this document",
				}})
				continue
			}
			change, ok := changes[pair]
			if !ok {
				return fmt.Errorf("no recorded changes for version %d of %s", item.To, item.ArtifactID)
			}
			items = append(items, workflow.NewsChange{Step: item.Step, Changes: change})
		}
		offer = &record.WorkerApprovalOffer{Key: key, Text: workflow.RenderTaskNews(tree, worker.Issue, worker.Task, gates, items), Items: worker.Items}
		var saved bool
		if err := store.TransactScoped(ctx, r.pool, "prepare exact task approval notice", treelock.ForIssueIfRecorded(worker.Issue), func(ctx context.Context, tx pgx.Tx) (err error) {
			saved, err = record.PrepareWorkerApproval(ctx, tx, tree, worker, *offer)
			return err
		}); err != nil || !saved {
			return err
		}
	}
	if offer == nil || offer.Failed {
		return nil
	}
	var receipt report.TaskLaunchNoticeReceipt
	var err error
	if !prepared {
		receipt, err = client.ReplayTaskLaunchNotice(ctx, worker.TaskLaunch, worker.Session, worker.TaskLaunchProof, offer.Key, offer.Text)
	}
	if prepared || worker.Open && (taskApprovalRefused(err, http.StatusNotFound, "RUN_REPORT_NOT_FOUND") ||
		err == nil && receipt.DeliveryState == report.TaskNoticeFailed && !receipt.RetryWindowEnded) {
		receipt, err = client.PostTaskLaunchNotice(ctx, worker.TaskLaunch, worker.Session, worker.TaskLaunchProof, offer.Key, offer.Text)
	}
	if dispatch.NoRouteAtV2(err) || dispatch.NoRoute(err) {
		return wait.Errorf("the design notice for %s's task %s waits for Dispatch's task launch notice route", worker.Issue, worker.Task)
	}
	delivered := false
	var expiredMessageID string
	switch {
	case taskApprovalRefused(err, http.StatusConflict, "RUN_REPORT_CONFLICT"),
		taskApprovalRefused(err, http.StatusNotFound, "RUN_REPORT_NOT_FOUND"), taskApprovalRefused(err, http.StatusNotFound, dispatch.IssueNotFound):
	case err != nil:
		return fmt.Errorf("send the design notice %s: %w", offer.Key, err)
	case receipt.DeliveryState == report.TaskNoticePending:
		return wait.Errorf("design notice %s waits for the listener's receipt", offer.Key)
	case receipt.DeliveryState == report.TaskNoticeSent || receipt.DeliveryState == report.TaskNoticeQueued:
		delivered = true
	case receipt.DeliveryState == report.TaskNoticeFailed:
		if receipt.RetryWindowEnded {
			expiredMessageID = receipt.MessageID
		} else if worker.Open {
			return fmt.Errorf("listener delivery of task launch notice %s failed: %s", receipt.MessageID, receipt.DeliveryError)
		}
		r.log.Warn("task approval notice was not delivered", "issue", worker.Issue, "task", worker.Task, "binding", worker.BindingID,
			"notice", offer.Key, "cause", receipt.DeliveryError)
	default:
		return fmt.Errorf("design notice %s has unknown delivery state %q", offer.Key, receipt.DeliveryState)
	}
	return store.TransactScoped(ctx, r.pool, "settle exact task approval notice", treelock.ForIssueIfRecorded(worker.Issue), func(ctx context.Context, tx pgx.Tx) error {
		open, continues, err := record.SettleWorkerApproval(ctx, tx, tree, worker, *offer, delivered, expiredMessageID)
		if err != nil {
			return err
		}
		if continues || open && (expiredMessageID != "" || workerApprovalSupersedes(worker.Items, offer.Items)) {
			return record.QueueDesignNews(ctx, r.records, tx, tree, r.now().UTC())
		}
		return nil
	})
}

func taskApprovalRefused(err error, status int, code string) bool {
	var response *dispatch.Error
	return errors.As(err, &response) && response.Status == status && response.Code == code
}

func workerApprovalKey(binding, after string, items []record.NewsItem) string {
	var approvals []byte
	for _, item := range items {
		approvals = fmt.Appendf(approvals, "%q:%q:%d\n", item.Step, item.ArtifactID, item.To)
	}
	if after != "" {
		return fmt.Sprintf("design-news:%s:after:%s:%x", binding, after, sha256.Sum256(approvals))
	}
	return fmt.Sprintf("design-news:%s:%x", binding, sha256.Sum256(approvals))
}
