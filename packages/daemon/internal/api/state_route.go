package api

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *server) projectState(w http.ResponseWriter, r *http.Request) (State, []supervise.Claim, bool) {
	reading, cancel := context.WithTimeout(r.Context(), s.stateBound)
	defer cancel()
	var state State
	var claims []supervise.Claim
	read := func(ctx context.Context, tx pgx.Tx) (err error) {
		state, claims, err = s.state.State(ctx, tx)
		return err
	}
	if !s.readSnapshot(w, r, reading, "api: state source failed", s.flowSnapshotVersion(), read) {
		return State{}, nil, false
	}
	if s.consumerLag != nil {
		state.Consumers = ConsumerLagViewsOf(s.consumerLag(reading))
	}
	if s.wakeLanes != nil {
		view := WakeLanesViewOf(s.wakeLanes())
		state.WakeLanes = &view
	}
	state.LowestPluginContract = lowestPluginContract(claims)
	return state, claims, true
}

func (s *server) observedState(w http.ResponseWriter, r *http.Request) (State, []supervise.Claim, bool) {
	return s.boundedSnapshot(w, r, "api: observed state source failed", s.flowSnapshotVersion(), func(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error) {
		return s.state.ObservedState(ctx, tx)
	})
}

func (s *server) recordState(w http.ResponseWriter, r *http.Request, key string, caller *runtime.CallerPod, named claim.Token) (Issue, bool, []supervise.Claim, bool) {
	var issue Issue
	var recorded bool
	_, claims, ok := s.boundedSnapshot(w, r, "api: record source failed", nil, func(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error) {
		state, claims, err := s.state.Record(ctx, tx, key, caller)
		if err != nil {
			return State{}, nil, err
		}
		if issue, recorded = state.Issues[key]; recorded && named != "" {
			err = s.describeCompletion(ctx, tx, &issue, key, named)
		}
		return state, claims, err
	})
	return issue, recorded, claims, ok
}

func (s *server) flowSnapshotVersion() func() [2]uint64 {
	if versioned, ok := s.state.(interface{ StateSnapshotVersion() [2]uint64 }); ok {
		return versioned.StateSnapshotVersion
	}
	return nil
}

func (s *server) boundedSnapshot(w http.ResponseWriter, r *http.Request, failed string, version func() [2]uint64, read func(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error)) (State, []supervise.Claim, bool) {
	reading, cancel := context.WithTimeout(r.Context(), s.stateBound)
	defer cancel()
	var state State
	var claims []supervise.Claim
	if !s.readSnapshot(w, r, reading, failed, version, func(ctx context.Context, tx pgx.Tx) (err error) {
		state, claims, err = read(ctx, tx)
		return err
	}) {
		return State{}, nil, false
	}
	return state, claims, true
}

func (s *server) readSnapshot(w http.ResponseWriter, r *http.Request, reading context.Context, failed string, currentVersion func() [2]uint64, read func(ctx context.Context, tx pgx.Tx) error) bool {
	if s.stateTransactions == nil {
		s.log.Error("api: state transaction source is unset")
		s.refuse(w, r, http.StatusInternalServerError, "state unavailable")
		return false
	}
	failure := "api: begin state transaction failed"
	for range 3 {
		var version [2]uint64
		if currentVersion != nil {
			version = currentVersion()
		}
		err := store.TransactWith(reading, s.stateTransactions, pgx.TxOptions{
			IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
		}, func(ctx context.Context, tx pgx.Tx) error {
			failure = "api: commit state transaction failed"
			if _, err := tx.Exec(ctx, "set local statement_timeout = "+strconv.FormatInt(statementBound(s.stateBound), 10)); err != nil {
				failure = "api: bound the state transaction's statements failed"
				return err
			}
			err := read(ctx, tx)
			if err != nil {
				failure = failed
			}
			return err
		})
		if err != nil {
			s.logRequestFailure(r, err, failure)
			s.refuse(w, r, http.StatusInternalServerError, "state unavailable")
			return false
		}
		if currentVersion == nil || version == currentVersion() {
			return true
		}
	}
	s.refuse(w, r, http.StatusServiceUnavailable, "state changed while reading")
	return false
}

func (s *server) stateRoute(w http.ResponseWriter, r *http.Request) {
	observed, others := stateViewOf(r)
	if others != nil {
		if skipped, logged := s.otherViews.admit(s.now()); logged {
			s.log.Warn("api: the request's view is not the one view the state has, so it gets the whole state; a later version may refuse such a request",
				"views", others, "onlyView", observedView, "caller", r.RemoteAddr, "skipped", skipped)
		}
	}
	if observed {
		view, claims, ok := s.observedState(w, r)
		if !ok {
			return
		}
		s.writeAnswerFrom(w, r, AnswerObservedState, http.StatusOK, view, claims)
		return
	}
	state, claims, ok := s.projectState(w, r)
	if !ok {
		return
	}
	s.writeAnswerFrom(w, r, AnswerState, http.StatusOK, state, claims)
}

const observedView = "observed"

func stateViewOf(r *http.Request) (observed bool, others []string) {
	views, asked := r.URL.Query()["view"]
	if !asked {
		return false, nil
	}
	if len(views) == 1 && views[0] == observedView {
		return true, nil
	}
	return false, views
}

const otherViewWarnEvery = time.Minute

type otherViewWarnings struct {
	mu      sync.Mutex
	last    time.Time
	skipped int
}

func (o *otherViewWarnings) admit(now time.Time) (skipped int, logged bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.last.IsZero() && now.Sub(o.last) < otherViewWarnEvery {
		o.skipped++
		return 0, false
	}
	skipped, o.skipped, o.last = o.skipped, 0, now
	return skipped, true
}

func statementBound(bound time.Duration) int64 {
	milliseconds := bound.Milliseconds()
	if milliseconds == 0 && bound != 0 {
		return 1
	}
	return milliseconds
}
