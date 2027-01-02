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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	workerApprovalPassedOver = "task approval notice passed over a worker"
	workerApprovalReached    = "task approval notice reached a worker"
)

func (r *outbox) deliverWorkerApprovals(ctx context.Context, row record.OutboxRow) error {
	var workers []record.WorkerApproval
	var pairs []record.VersionPair
	var changes map[record.VersionPair]record.DesignChanges
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		workers, pairs = nil, nil
		pause, found, err := store.OpenOrLastPauseTx(ctx, tx, r.dispatchProject)
		if err != nil {
			return err
		}
		facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, row.Issue)
		if err != nil {
			return err
		}
		workers, err = record.OwedWorkerApprovals(ctx, tx, row.Issue, facts)
		if err != nil {
			return err
		}
		if len(workers) != 0 && found && !pause.Ended() {
			return wait.Routine(wait.Errorf("task approval notices for %s wait for project %s to resume", row.Issue, r.dispatchProject))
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
		if err := r.deliverWorkerApproval(ctx, row.Issue, worker, changes, client); err != nil {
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

func (r *outbox) phaseNewsInWorkerApproval(ctx context.Context, tx pgx.Tx, facts record.NewsFacts, worker record.WorkerApproval) (*record.DeliveryNews, error) {
	if worker.PhaseRole == "" {
		return nil, nil
	}
	var sameSession bool
	if err := tx.QueryRow(ctx, `select exists(select from claims where token = $1 and session = $2)`,
		worker.Claim, worker.Session).Scan(&sameSession); err != nil || !sameSession {
		return nil, err
	}
	at := slices.IndexFunc(facts.Members, func(member record.Issue) bool { return member.Key == worker.Issue })
	if at < 0 {
		return nil, nil
	}
	items, openings, err := r.owedToClaim(ctx, tx, facts, facts.Members[at], worker.PhaseRole, worker.Claim)
	if err != nil {
		return nil, err
	}
	bySameHolder := func(issue string, audience record.DesignAudience) bool {
		return issue == worker.Issue && audience == record.AudienceHolder
	}
	var news record.DeliveryNews
	var uncovered bool
	for _, item := range items {
		if !bySameHolder(item.Issue, item.Audience) {
			continue
		}
		if slices.ContainsFunc(worker.Items, func(approval record.NewsItem) bool {
			return item.Step == approval.Step && item.Artifact == approval.ArtifactID && item.To <= approval.To
		}) {
			news.Items = append(news.Items, item)
		} else {
			uncovered = true
		}
	}
	if !uncovered {
		for _, opening := range openings {
			if bySameHolder(opening.Issue, opening.Audience) {
				news.Openings = append(news.Openings, opening)
			}
		}
	}
	if news.Empty() {
		return nil, nil
	}
	return &news, nil
}

func (r *outbox) deliverWorkerApproval(ctx context.Context, tree string, worker record.WorkerApproval,
	changes map[record.VersionPair]record.DesignChanges, client dispatch.TaskLaunchNoticeClient) error {
	offer := worker.Offer
	prepared := prepareWorkerApproval(worker)
	var after, ambiguity string
	if offer != nil && offer.ExpiredMessageID != "" {
		if recovered, err := r.recoverWorkerApprovalPredecessor(ctx, tree, worker, client); recovered || err != nil {
			return err
		}
		after = offer.ExpiredMessageID
		receipt, err := client.ReplayTaskLaunchNotice(ctx, worker.TaskLaunch, worker.Session, worker.TaskLaunchProof, offer.Key, offer.Text)
		if err != nil {
			return fmt.Errorf("read the original design notice %s before catch-up: %w", offer.Key, err)
		}
		if receipt.MessageID != after {
			return fmt.Errorf("Dispatch returned message %s for the expired design notice %s, want %s", receipt.MessageID, offer.Key, after)
		}
		if receipt.DeliveryState == report.TaskNoticeSent || receipt.DeliveryState == report.TaskNoticeQueued {
			return r.settleWorkerApproval(ctx, tree, worker, *offer, true, "", "", false)
		}
		if receipt.DeliveryState != report.TaskNoticeFailed || !receipt.RetryWindowEnded {
			return wait.Errorf("design notice %s waits for the listener's receipt before catch-up", offer.Key)
		}
		if !prepared {
			return r.settleWorkerApproval(ctx, tree, worker, *offer, false, "", "", receipt.PreviousDeliveryUncertain)
		}
		if receipt.PreviousDeliveryUncertain {
			ambiguity = "the listener no longer retains the original receipt"
		}
	}
	if prepared {
		if ambiguity == "" && slices.ContainsFunc(worker.Uncertain, func(earlier record.NewsItem) bool {
			return slices.ContainsFunc(worker.Items, func(item record.NewsItem) bool {
				return item.Step == earlier.Step && item.ArtifactID == earlier.ArtifactID &&
					(item.From == nil || *item.From < earlier.To) && earlier.To <= item.To
			})
		}) {
			ambiguity = "the listener no longer retains the original receipt"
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
		var predecessor *record.WorkerApprovalOffer
		if after != "" {
			predecessor = offer
		}
		warning := ""
		if ambiguity != "" {
			warning = "\n\nThis may repeat an earlier notice of the same version because " + ambiguity + "."
		}
		var saved bool
		if err := store.TransactScoped(ctx, r.pool, "prepare exact task approval notice", treelock.ForIssueIfRecorded(worker.Issue), func(ctx context.Context, tx pgx.Tx) (err error) {
			facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, tree)
			if err != nil {
				return err
			}
			phaseNews, err := r.phaseNewsInWorkerApproval(ctx, tx, facts, worker)
			if err != nil {
				return err
			}
			opening := phaseNews != nil && len(phaseNews.Openings) > 0
			text := workflow.RenderTaskNews(tree, worker.Issue, worker.Task, facts.Steps, facts.Gates, items, opening)
			offer = &record.WorkerApprovalOffer{Key: key, Text: text + warning, Items: worker.Items, PhaseNews: phaseNews,
				Predecessor: predecessor, PreviousDeliveryUncertain: ambiguity != ""}
			saved, err = record.PrepareWorkerApproval(ctx, tx, tree, worker, *offer)
			return err
		}); err != nil || !saved {
			return err
		}
		worker.Offer = offer
		if ambiguity != "" {
			r.log.Warn("task approval catch-up may repeat an earlier notice", "issue", worker.Issue, "task", worker.Task,
				"binding", worker.BindingID, "previous_message", after, "notice", offer.Key, "reason", ambiguity)
		}
	}
	if offer == nil || offer.Failed {
		return nil
	}
	var receipt report.TaskLaunchNoticeReceipt
	var err error
	if !prepared {
		receipt, err = client.ReplayTaskLaunchNotice(ctx, worker.TaskLaunch, worker.Session, worker.TaskLaunchProof, offer.Key, offer.Text)
		if receipt.DeliveryState != report.TaskNoticeSent && receipt.DeliveryState != report.TaskNoticeQueued {
			if recovered, err := r.recoverWorkerApprovalPredecessor(ctx, tree, worker, client); recovered || err != nil {
				return err
			}
		}
	}
	var refusal *dispatch.Error
	missing := errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == "RUN_REPORT_NOT_FOUND"
	if prepared || worker.Open && (missing ||
		err == nil && receipt.DeliveryState == report.TaskNoticeFailed && !receipt.RetryWindowEnded) {
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			pause, found, err := store.OpenOrLastPauseTx(ctx, tx, r.dispatchProject)
			if err != nil {
				return err
			}
			if found && !pause.Ended() {
				return wait.Routine(wait.Errorf("task approval notices for %s wait for project %s to resume", tree, r.dispatchProject))
			}
			return nil
		}); err != nil {
			return err
		}
		receipt, err = client.PostTaskLaunchNotice(ctx, worker.TaskLaunch, worker.Session, worker.TaskLaunchProof, offer.Key, offer.Text)
	}
	if dispatch.NoRouteAtV2(err) || dispatch.NoRoute(err) {
		return wait.Errorf("the design notice for %s's task %s waits for Dispatch's task launch notice route", worker.Issue, worker.Task)
	}
	delivered := false
	var expiredMessageID, passedOver string
	refused := errors.As(err, &refusal)
	switch {
	case refused && (refusal.Status == http.StatusConflict && refusal.Code == "RUN_REPORT_CONFLICT" ||
		refusal.Status == http.StatusNotFound && (refusal.Code == "RUN_REPORT_NOT_FOUND" || refusal.Code == dispatch.IssueNotFound)):
		if recovered, err := r.recoverWorkerApprovalPredecessor(ctx, tree, worker, client); recovered || err != nil {
			return err
		}
		passedOver = refusal.Code
	case refused && refusal.Status == http.StatusConflict && refusal.Code == "TASK_LAUNCH_NOTICE_KEY_CONFLICT":
		return wait.Errorf("design notice %s waits for its exact receipt: %s", offer.Key, refusal.Code)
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
	return r.settleWorkerApproval(ctx, tree, worker, *offer, delivered, expiredMessageID, passedOver, receipt.PreviousDeliveryUncertain)
}

func (r *outbox) recoverWorkerApprovalPredecessor(ctx context.Context, tree string, worker record.WorkerApproval,
	client dispatch.TaskLaunchNoticeClient) (bool, error) {
	for offer := worker.Offer.Predecessor; offer != nil; offer = offer.Predecessor {
		receipt, err := client.ReplayTaskLaunchNotice(ctx, worker.TaskLaunch, worker.Session, worker.TaskLaunchProof, offer.Key, offer.Text)
		if err != nil {
			return false, fmt.Errorf("recheck the predecessor of design notice %s: %w", worker.Offer.Key, err)
		}
		if receipt.MessageID != offer.ExpiredMessageID {
			return false, fmt.Errorf("Dispatch returned a different predecessor for design notice %s", worker.Offer.Key)
		}
		if receipt.DeliveryState == report.TaskNoticeSent || receipt.DeliveryState == report.TaskNoticeQueued {
			return true, r.settleWorkerApproval(ctx, tree, worker, *offer, true, "", "", false)
		}
		if receipt.DeliveryState != report.TaskNoticeFailed || !receipt.RetryWindowEnded {
			return false, wait.Errorf("design notice %s waits for its predecessor's receipt", worker.Offer.Key)
		}
	}
	return false, nil
}

func (r *outbox) settleWorkerApproval(ctx context.Context, tree string, worker record.WorkerApproval, offer record.WorkerApprovalOffer,
	delivered bool, expiredMessageID, passedOver string, uncertain bool) error {
	return store.TransactScoped(ctx, r.pool, "settle exact task approval notice", treelock.ForIssueIfRecorded(worker.Issue), func(ctx context.Context, tx pgx.Tx) error {
		open, continues, err := record.SettleWorkerApproval(ctx, tx, tree, worker, offer, delivered, expiredMessageID, uncertain)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if delivered {
			pg.OnCommit(ctx, func() {
				r.log.Info(workerApprovalReached, "issue", worker.Issue, "task", worker.Task, "binding", worker.BindingID,
					"session", worker.Session, "notice", offer.Key)
			})
		} else if passedOver != "" {
			pg.OnCommit(ctx, func() {
				r.log.Info(workerApprovalPassedOver, "issue", worker.Issue, "task", worker.Task, "binding", worker.BindingID,
					"session", worker.Session, "reason", passedOver)
			})
		}
		uncoveredOpening := !delivered && offer.PhaseNews != nil && len(offer.PhaseNews.Openings) != 0
		if continues || uncoveredOpening || open && (expiredMessageID != "" || workerApprovalSupersedes(worker.Items, offer.Items)) {
			return record.QueueDesignNews(ctx, r.records, tx, tree, r.now().UTC())
		}
		return nil
	})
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
