package claudebridge

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const (
	heldReportAfter = 10 * time.Second
	heldRetryPause  = 3 * time.Second
	heldReportTries = 5
)

type heldReports struct {
	session  string
	dispatch func() (*dispatch.HTTPClient, error)
	clock    Clock
	log      *log.Logger
	counts   chan int
	last     int
	stop     context.Context
	ending   context.CancelFunc
	done     chan struct{}
}

func startHeldReports(cfg Config, logger *log.Logger) *heldReports {
	var missing []string
	for _, name := range []string{"DISPATCH_URL", "DISPATCH_TOKEN_FILE"} {
		if envValue(cfg.Env, name) == "" {
			missing = append(missing, "no "+name)
		}
	}
	if cfg.Dispatch == nil {
		missing = append(missing, "no Dispatch client")
	}
	if len(missing) > 0 {
		logger.Printf("reporting no held messages: this pane names %s", strings.Join(missing, ", "))
		return nil
	}
	stop, ending := context.WithCancel(context.Background())
	r := &heldReports{
		session: cfg.SessionID, dispatch: cfg.Dispatch, clock: cfg.clock(), log: logger,
		counts: make(chan int, 1), stop: stop, ending: ending, done: make(chan struct{}),
	}
	go r.run()
	return r
}

func (r *heldReports) hold(count int) {
	if r == nil || count == r.last {
		return
	}
	r.last = count
	select {
	case <-r.counts:
	default:
	}
	r.counts <- count
}

func (r *heldReports) end() {
	if r == nil {
		return
	}
	r.ending()
	<-r.done
}

func (r *heldReports) run() {
	defer close(r.done)
	held, has, failures, shown := 0, -1, 0, false
	var wait, pause <-chan time.Time
	for {
		if r.stop.Err() != nil {
			if has != 0 {
				if err := r.report(context.Background(), 0); err != nil && !olderDispatch(err) {
					r.log.Printf("could not clear the messages this session held: %v", err)
				}
			}
			return
		}
		want := 0
		if shown {
			want = held
		}
		if want != has && pause == nil && failures < heldReportTries {
			err := r.report(r.stop, want)
			var refusal *dispatch.Error
			switch {
			case err == nil:
				has, failures = want, 0
			case r.stop.Err() != nil:
				has = -1
			case olderDispatch(err):
				return
			case errors.As(err, &refusal) && refusal.Status == http.StatusForbidden:
				r.log.Printf("reporting no held messages: Dispatch refused this session's report: %v", err)
				return
			default:
				has, failures = -1, failures+1
				r.log.Printf("could not report the %d messages this session holds: %v", want, err)
				if failures == heldReportTries {
					r.log.Printf("reporting the held messages again only once their count changes: %d reports failed", failures)
				}
				pause = r.clock.After(heldRetryPause)
			}
			continue
		}
		select {
		case held = <-r.counts:
			failures = 0
			switch {
			case held == 0:
				shown, wait = false, nil
			case !shown && wait == nil:
				wait = r.clock.After(heldReportAfter)
			}
		case <-wait:
			wait, shown = nil, true
		case <-pause:
			pause = nil
		case <-r.stop.Done():
		}
	}
}

func (r *heldReports) report(ctx context.Context, count int) error {
	client, err := r.dispatch()
	if err != nil {
		return err
	}
	return client.ReportHeldMessages(ctx, r.session, dispatch.HeldMessages{Count: count, Reason: dispatch.HeldTurnRunning})
}

func olderDispatch(err error) bool {
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) {
		return false
	}
	switch refusal.Status {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusGone:
		return true
	case http.StatusBadRequest:
		return refusal.Code == "INVALID_BODY"
	}
	return false
}
