package api

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *server) projectState(w http.ResponseWriter, r *http.Request) (State, bool) {
	reading, cancel := context.WithTimeout(r.Context(), s.stateBound)
	defer cancel()
	var state State
	var claims []supervise.Claim
	read := func(ctx context.Context, tx pgx.Tx) (err error) {
		state, claims, err = s.state.State(ctx, tx)
		return err
	}
	if !s.readSnapshot(w, r, reading, "api: state source failed", s.flowSnapshotVersion(), read) {
		return State{}, false
	}
	if s.consumerLag != nil {
		state.Consumers = ConsumerLagViewsOf(s.consumerLag(reading))
	}
	state.LowestPluginContract = lowestPluginContract(claims)
	return state, true
}

func (s *server) observedState(w http.ResponseWriter, r *http.Request) (State, bool) {
	return s.boundedSnapshot(w, r, "api: observed state source failed", s.flowSnapshotVersion(), s.state.ObservedState)
}

func (s *server) recordState(w http.ResponseWriter, r *http.Request, key string, named claim.Token) (Issue, bool, bool) {
	var issue Issue
	var recorded bool
	_, ok := s.boundedSnapshot(w, r, "api: record source failed", nil, func(ctx context.Context, tx pgx.Tx) (State, error) {
		state, err := s.state.Record(ctx, tx, key)
		if err != nil {
			return State{}, err
		}
		if issue, recorded = state.Issues[key]; recorded && named != "" {
			err = s.describeCompletion(ctx, tx, &issue, key, named)
		}
		return state, err
	})
	return issue, recorded, ok
}

func (s *server) flowSnapshotVersion() func() [2]uint64 {
	if versioned, ok := s.state.(interface{ StateSnapshotVersion() [2]uint64 }); ok {
		return versioned.StateSnapshotVersion
	}
	return nil
}

func (s *server) boundedSnapshot(w http.ResponseWriter, r *http.Request, failed string, version func() [2]uint64, read func(ctx context.Context, tx pgx.Tx) (State, error)) (State, bool) {
	reading, cancel := context.WithTimeout(r.Context(), s.stateBound)
	defer cancel()
	var state State
	if !s.readSnapshot(w, r, reading, failed, version, func(ctx context.Context, tx pgx.Tx) (err error) {
		state, err = read(ctx, tx)
		return err
	}) {
		return State{}, false
	}
	return state, true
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

var plantedStateReads atomic.Uint64

func (s *server) stateRoute(w http.ResponseWriter, r *http.Request) {
	observed, others := stateViewOf(r)
	if !observed && plantedStateReads.Add(1)%2 == 1 {
		s.refuse(w, r, http.StatusServiceUnavailable, "state changed while reading")
		return
	}
	if others != nil {
		if skipped, logged := s.otherViews.admit(s.now()); logged {
			s.log.Warn("api: the request's view is not the one view the state has, so it gets the whole state; a later version may refuse such a request",
				"views", others, "onlyView", observedView, "caller", r.RemoteAddr, "skipped", skipped)
		}
	}
	if observed {
		view, ok := s.observedState(w, r)
		if !ok {
			return
		}
		s.writeAnswer(w, r, AnswerObservedState, http.StatusOK, view)
		return
	}
	state, ok := s.projectState(w, r)
	if !ok {
		return
	}
	s.writeAnswer(w, r, AnswerState, http.StatusOK, state)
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
