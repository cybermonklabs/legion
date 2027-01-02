package api

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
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
	s.includeStandingTaskWaits(r, reading, state.Issues, "")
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
	ctx, cancel := context.WithTimeout(r.Context(), s.stateBound)
	defer cancel()
	r = r.WithContext(ctx)
	var issue Issue
	var recorded bool
	ok := s.readSnapshot(w, r, ctx, "api: record source failed", nil, func(ctx context.Context, tx pgx.Tx) error {
		state, err := s.state.Record(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue, recorded = state.Issues[key]; recorded && named != "" {
			err = s.describeCompletion(ctx, tx, &issue, key, named)
		}
		return err
	})
	if ok && recorded && r.URL.Query().Get("view") == report.RetainedWaitsView {
		s.includeTaskLaunchClaims(r, ctx, &issue)
	} else if ok && recorded {
		issues := map[string]Issue{key: issue}
		if r.URL.Query().Get("view") == goalView {
			if failure := s.readNativeGoalPlans(ctx, r, issues); failure != nil {
				s.logRequestFailure(r, failure.logCause, "api: record task source failed")
				s.refuse(w, r, http.StatusBadGateway, "record task state unavailable")
				return Issue{}, false, false
			}
		} else if named == "" {
			s.includeStandingTaskWaits(r, ctx, issues, key)
		}
		issue = issues[key]
	}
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

func (s *server) stateRoute(w http.ResponseWriter, r *http.Request) {
	if views := r.URL.Query()["view"]; len(views) == 1 && views[0] == goalView {
		s.goalStateRoute(w, r)
		return
	}
	observed, others := stateViewOf(r)
	if others != nil {
		if skipped, logged := s.otherViews.admit(s.now()); logged {
			s.log.Warn("api: the request's state view is unrecognized, so it gets the whole state; a later version may refuse such a request",
				"views", others, "onlyView", observedView, "goalView", goalView, "caller", r.RemoteAddr, "skipped", skipped)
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

func (s *server) goalStateRoute(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.stateBound)
	defer cancel()
	r = r.WithContext(ctx)
	root, _ := claim.Token(r.Header.Get(StateClaimHeader)).Issue()
	state, ok := s.boundedSnapshot(w, r, "api: goal state source failed", s.flowSnapshotVersion(), func(ctx context.Context, tx pgx.Tx) (State, error) {
		state, _, err := s.state.State(ctx, tx)
		return state, err
	})
	if !ok {
		return
	}
	issues := make(map[string]Issue)
	if issue := state.Issues[root]; issue.Goal != nil && claim.IsTreeRoot(root, issue.Tree) {
		for key, member := range state.Issues {
			if member.Tree == root {
				issues[key] = member
			}
		}
	}
	if failure := s.readNativeGoalPlans(ctx, r, issues); failure != nil {
		s.logRequestFailure(r, failure.logCause, "api: goal task source failed")
		s.writeAnswer(w, r, AnswerRefusal, http.StatusBadGateway, GoalTasksRefusal{
			Error: goalTasksUnavailable, Reason: failure.clientReason})
		return
	}
	state.Issues = issues
	s.writeAnswer(w, r, AnswerState, http.StatusOK, state)
}

const goalTasksUnavailable = "goal task state unavailable"

// GoalTasksRefusal is the goal state's 502 where it cannot take the plans and tasks of the root's
// tree from Dispatch. `error` is always goalTasksUnavailable, the one sentence the Oh My Pi goal
// reader matches on (readGoalState in packages/pi-shared/src/goal-context.ts). `reason` is the
// daemon's own sentence for what stands in the way (goalTasksFailure), so the architect's goal
// context can say it. A caller below the plan-moves entry is served the bare refusal (shapeAnswer).
type GoalTasksRefusal struct {
	Error  string `json:"error"`
	Reason string `json:"reason,omitempty"`
}

const observedView = "observed"
const goalView = "goal"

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
