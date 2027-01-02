package daemon

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	dispatchOwedSource    = "dispatch-owed"
	owedNoticeFirstRetry  = time.Second
	owedNoticeRetryCap    = 30 * time.Second
	owedNoticeGiveUpAfter = time.Hour
)

const (
	owedNoticeTakenLine   = "issue worker: a notice kept for a read-back took effect once its issue's workflow reached the notice's revision"
	owedNoticeGivenUpLine = "issue worker: a notice kept for a read-back was given up; its issue's workflow did not reach the notice's revision"
)

type owedNotice struct {
	hint    intake.IssueHint
	subject string
	expired bool
}

func owedNoticeKey(hint intake.IssueHint, subject string) string {
	return fmt.Sprintf("%s|%d|%d|%s", hint.Issue, hint.Event, hint.Revision, subject)
}

func parseOwedNotice(key string) (owedNotice, bool) {
	parts := strings.SplitN(key, "|", 4)
	if len(parts) != 4 {
		return owedNotice{}, false
	}
	event, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || event <= 0 {
		return owedNotice{}, false
	}
	revision, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || revision <= 0 {
		return owedNotice{}, false
	}
	return owedNotice{hint: intake.IssueHint{Issue: parts[0], Event: event, Revision: revision}, subject: parts[3]}, true
}

func (q *taskIssueQueue) oweNotice(ctx context.Context, hint intake.IssueHint, subject string) error {
	if q.work.pool == nil {
		return errors.New("the issue worker has no store to keep a notice in")
	}
	if err := store.Transact(pg.ForConcurrentWorker(ctx), q.work.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2) on conflict do nothing`,
			dispatchOwedSource, owedNoticeKey(hint, subject))
		return err
	}); err != nil {
		return fmt.Errorf("keep the notice of event %d of %s for a read-back: %w", hint.Event, hint.Issue, err)
	}
	q.owedIssues.Store(hint.Issue, true)
	wake(q.owedWake)
	return nil
}

func (q *taskIssueQueue) owedNotices(ctx context.Context) ([]owedNotice, []string, error) {
	type row struct {
		key     string
		expired bool
	}
	rows, err := store.ReadOnly(ctx, q.work.pool, "read the notices kept for a read-back", func(ctx context.Context, tx pgx.Tx) ([]row, error) {
		found, err := tx.Query(ctx, `select event_id, processed_at < now() - make_interval(secs => $2) from processed_events where source = $1 order by processed_at`,
			dispatchOwedSource, owedNoticeGiveUpAfter.Seconds())
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(found, func(r pgx.CollectableRow) (row, error) {
			var kept row
			err := r.Scan(&kept.key, &kept.expired)
			return kept, err
		})
	})
	if err != nil {
		return nil, nil, err
	}
	var owed []owedNotice
	var malformed []string
	for _, kept := range rows {
		notice, ok := parseOwedNotice(kept.key)
		if !ok {
			malformed = append(malformed, kept.key)
			continue
		}
		notice.expired = kept.expired
		owed = append(owed, notice)
	}
	return owed, malformed, nil
}

func (q *taskIssueQueue) forgetOwedNotice(ctx context.Context, key string) error {
	return store.Transact(ctx, q.work.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from processed_events where source = $1 and event_id = $2`, dispatchOwedSource, key)
		return err
	})
}

func (q *taskIssueQueue) runOwedNotices(ctx context.Context) {
	if q.work.pool == nil {
		return
	}
	delay := owedNoticeFirstRetry
	for {
		owed, err := q.retryOwedNotices(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			q.work.log.Warn("could not read the notices kept for a read-back", "project", q.work.dispatchProject, "error", err)
		}
		var timer <-chan time.Time
		if owed || err != nil {
			timer = time.After(delay)
		}
		select {
		case <-ctx.Done():
			return
		case <-q.owedWake:
			delay = owedNoticeFirstRetry
		case <-timer:
			delay = min(2*delay, owedNoticeRetryCap)
		}
	}
}

func (q *taskIssueQueue) retryOwedNotices(ctx context.Context) (bool, error) {
	owed, malformed, err := q.owedNotices(ctx)
	if err != nil {
		return false, err
	}
	issues := make(map[string]bool, len(owed))
	for _, notice := range owed {
		issues[notice.hint.Issue] = true
		q.owedIssues.Store(notice.hint.Issue, true)
	}
	q.owedIssues.Range(func(issue, _ any) bool {
		if !issues[issue.(string)] {
			q.owedIssues.Delete(issue)
		}
		return true
	})
	for _, key := range malformed {
		if err := q.forgetOwedNotice(ctx, key); err != nil {
			return true, err
		}
	}
	for _, notice := range owed {
		key := owedNoticeKey(notice.hint, notice.subject)
		if notice.expired {
			q.work.log.Warn(owedNoticeGivenUpLine, "subject", notice.subject, "event_id", intake.DispatchEventID(notice.hint.Event),
				"issue", notice.hint.Issue, "project", "", "seq", notice.hint.Revision, "after", owedNoticeGiveUpAfter)
			if err := q.forgetOwedNotice(ctx, key); err != nil {
				return true, err
			}
			continue
		}
		if _, offered := q.owedOffered.LoadOrStore(key, true); offered {
			continue
		}
		if !q.offer(ctx, notice.hint, func(err error) {
			q.settleOwedNotice(ctx, notice, key, err)
			q.owedOffered.Delete(key)
		}) {
			q.owedOffered.Delete(key)
		}
	}
	return len(owed) != 0, nil
}

func (q *taskIssueQueue) settleOwedNotice(ctx context.Context, notice owedNotice, key string, err error) {
	if ctx.Err() != nil {
		return
	}
	absent, _ := intake.SoleIssueNotificationError(err).(*intake.DispatchEventNotStoredError)
	missing := absent != nil && absent.Issue == notice.hint.Issue && absent.Event == notice.hint.Event && absent.Revision == notice.hint.Revision
	if err != nil && !missing {
		return
	}
	if err := q.forgetOwedNotice(pg.ForConcurrentWorker(ctx), key); err != nil {
		if ctx.Err() == nil {
			q.work.log.Warn("could not forget a notice kept for a read-back", "issue", notice.hint.Issue,
				"event_id", intake.DispatchEventID(notice.hint.Event), "error", err)
		}
		return
	}
	if missing {
		q.work.log.Warn(intake.DispatchEventNotStoredLine, "subject", notice.subject, "event_id", intake.DispatchEventID(notice.hint.Event),
			"issue", notice.hint.Issue, "project", "", "seq", notice.hint.Revision, "dispatch_answer", "[]")
		return
	}
	q.work.log.Info(owedNoticeTakenLine, "subject", notice.subject, "event_id", intake.DispatchEventID(notice.hint.Event),
		"issue", notice.hint.Issue, "seq", notice.hint.Revision)
}
