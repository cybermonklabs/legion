package main

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/webhook"
)

// redeliverySettleQueue bounds the accepted deliveries waiting for the settler: about a minute of
// GitHub's webhook at its busiest, 4,500 deliveries a minute. A delivery that finds the queue full
// is left to the sweep's read of GitHub's OK attempts.
const redeliverySettleQueue = 4096

// redeliverySettleWarnEvery is how often the settler logs the deliveries it dropped or could not
// settle: once at the first, then at most once a minute with the count since the last line.
const redeliverySettleWarnEvery = time.Minute

// redeliverySettler closes the sweep's record of each webhook delivery the listener's GitHub route
// answered 2xx (redeliver.Settle), so that a redelivery the sweep asked for is settled by its event
// rather than by reading GitHub's OK attempts back. The route hands it the delivery's GUID and goes
// on (accepted); one goroutine writes the bucket (run), so a slow or refused write neither delays nor
// fails a delivery's answer. What it drops or cannot write, the sweep reads back
// (redeliver.Sweeper.EventWait).
type redeliverySettler struct {
	hook    string
	logger  *slog.Logger
	now     func() time.Time
	queue   chan string
	dropped settleWarning
	failed  settleWarning
}

func newRedeliverySettler(hook string, logger *slog.Logger) *redeliverySettler {
	return &redeliverySettler{hook: hook, logger: logger, now: time.Now, queue: make(chan string, redeliverySettleQueue)}
}

// accepted queues the delivery guid, which the GitHub route answered 2xx, for run. It never
// blocks: a full queue drops the GUID, with a WARN line at most once a minute.
func (s *redeliverySettler) accepted(guid string) {
	if guid == "" {
		return
	}
	select {
	case s.queue <- guid:
	default:
		if dropped, say := s.dropped.note(s.now()); say {
			s.logger.Warn("webhook redelivery settle queue full: these deliveries are left to the sweep's read of GitHub's OK attempts",
				slog.Int("dropped", dropped), slog.Int("queue", cap(s.queue)), slog.String("guid", githubapp.ShownBody(guid)))
		}
	}
}

// run settles each queued delivery until ctx ends, opening the sweep's bucket through open at the
// first, and again after a write the bucket refused.
func (s *redeliverySettler) run(ctx context.Context, open func(context.Context) (bus.KeyValue, error)) {
	var state bus.KeyValue
	opened := false
	for {
		var guid string
		select {
		case <-ctx.Done():
			return
		case guid = <-s.queue:
		}
		var err error
		if !opened {
			if state, err = open(ctx); err == nil {
				opened = true
			}
		}
		if err == nil {
			if _, err = redeliver.Settle(state, s.hook, guid, s.now(), s.logger); err != nil {
				opened = false
			}
		}
		if err == nil || ctx.Err() != nil {
			continue
		}
		if failed, say := s.failed.note(s.now()); say {
			s.logger.Warn("webhook redelivery not settled from its event: the sweep reads GitHub's OK attempts for it instead",
				slog.Int("failed", failed), slog.String("guid", githubapp.ShownBody(guid)), slog.String("error", err.Error()))
		}
	}
}

// settleWarning counts what a settler line reports, and says when the next line is due: at the
// first, and then at most once every redeliverySettleWarnEvery, with the count since the last.
type settleWarning struct {
	mu    sync.Mutex
	said  time.Time
	count int
}

func (w *settleWarning) note(now time.Time) (int, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.count++
	if !w.said.IsZero() && now.Sub(w.said) < redeliverySettleWarnEvery {
		return 0, false
	}
	count := w.count
	w.said, w.count = now, 0
	return count, true
}

// settleAccepted wraps GitHub's webhook route in hooks so that each POST it answers 2xx hands the
// delivery's X-GitHub-Delivery to settle once the route has answered. The route's own handling and
// answer are unchanged.
func settleAccepted(hooks []webhookRoute, settle func(guid string)) []webhookRoute {
	for i, hook := range hooks {
		if hook.path != githubWebhookPath {
			continue
		}
		build := hook.handler
		hooks[i].handler = func(publisher webhook.Publisher, lane webhook.CILane, ciStore *cistore.Store, mergeState webhook.MergeStateObserver, followers func(context.Context, string) (bool, error), copyOpts ...webhook.GitHubOption) http.Handler {
			route := build(publisher, lane, ciStore, mergeState, followers, copyOpts...)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answered := &answeredStatus{ResponseWriter: w}
				route.ServeHTTP(answered, r)
				if r.Method == http.MethodPost && answered.status >= 200 && answered.status < 300 {
					settle(r.Header.Get("X-GitHub-Delivery"))
				}
			})
		}
	}
	return hooks
}

// answeredStatus records the final status a handler answered: the first status of 200 or more it
// wrote, or 200 for a body written with no status. It unwraps, so the handler's
// http.ResponseController calls reach the server's writer.
type answeredStatus struct {
	http.ResponseWriter
	status int
}

func (w *answeredStatus) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *answeredStatus) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(body)
}

func (w *answeredStatus) Unwrap() http.ResponseWriter { return w.ResponseWriter }
