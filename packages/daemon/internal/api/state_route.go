package api

// This file holds the handler of `GET /legion/v1/state` (stateRoute), the reads of the state that
// it and the record route make (stateReads), and the one read and encoding of the observed view,
// which the route writes and the daemon's snapshot answer publishes (ObservedReader).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// stateReads is how the routes that answer from the project's state read it: source is the state
// source (Options.State), transactions opens its snapshots (Options.StateTransactions), and bound
// is the read's bound (Options.StateReadBound, stateReadBound where it names none). NewServer and
// ObservedReader both build it with stateReadsOf, so the state route and the daemon's snapshot
// answer read the observed view one way.
type stateReads struct {
	source       StateSource
	transactions store.TxPool
	bound        time.Duration
}

func stateReadsOf(opts Options) stateReads {
	return stateReads{source: opts.State, transactions: opts.StateTransactions, bound: cmp.Or(opts.StateReadBound, stateReadBound)}
}

// stateReadFailure is a read of the state that failed (stateReads): step is the line a route logs
// it under, which names the step that failed, and err is why.
type stateReadFailure struct {
	step string
	err  error
}

func (f *stateReadFailure) Error() string {
	return strings.TrimPrefix(f.step, "api: ") + ": " + f.err.Error()
}

func (f *stateReadFailure) Unwrap() error { return f.err }

// refuseStateRead logs err, a read of the state that failed, under the line of the step that
// failed (stateReadFailure), and answers the route's refusal of it, 500 `state unavailable`.
func (s *server) refuseStateRead(w http.ResponseWriter, r *http.Request, err error) {
	step := "api: state read failed"
	var failure *stateReadFailure
	if errors.As(err, &failure) {
		step, err = failure.step, failure.err
	}
	s.logRequestFailure(r, err, step)
	s.refuse(w, r, http.StatusInternalServerError, "state unavailable")
}

// projectState is the project's own value, as every route that reads it reads it: one
// repeatable-read read-only snapshot (stateReads.snapshot), one read of the source, and the
// consumers' lag read after that snapshot commits. It writes its own refusal and answers false
// where it wrote one, so the two reading routes share the transaction, the read and the refusals
// and differ only in what each answers from the value.
//
// The claims are the snapshot's own, which is what a caller's contract is read from
// (writeAnswerFrom): a claim and the state it was projected into cannot come from two moments.
func (s *server) projectState(w http.ResponseWriter, r *http.Request) (State, []supervise.Claim, bool) {
	reading, cancel := context.WithTimeout(r.Context(), s.reads.bound)
	defer cancel()
	var state State
	var claims []supervise.Claim
	read := func(ctx context.Context, tx pgx.Tx) (err error) {
		state, claims, err = s.reads.source.State(ctx, tx)
		return err
	}
	if err := s.reads.snapshot(reading, "api: state source failed", read); err != nil {
		s.refuseStateRead(w, r, err)
		return State{}, nil, false
	}
	// The consumers' lag is read from NATS after the commit, so a slow or silent NATS server holds
	// no snapshot open; what it does not answer is each consumer's `unavailable`, never a refusal.
	if s.consumerLag != nil {
		state.Consumers = ConsumerLagViewsOf(s.consumerLag(reading))
	}
	// The fleet's lowest plugin contract is read from the claims of the very snapshot the state
	// was projected from, so the number the body reports and the shapes the body was served at
	// are read from one moment (State.LowestPluginContract).
	state.LowestPluginContract = lowestPluginContract(claims)
	return state, claims, true
}

// ObservedBody is the observed view as the state route writes it (stateRoute): Body is the bytes
// of the answer, and StateSeq and StateID are the state sequence and the store id the read took
// (DaemonInfo.StateSeq, 0 where the source set none, and DaemonInfo.StateID), which the body
// carries as `daemon.stateSeq` and `daemon.stateId` at this daemon's own contract.
type ObservedBody struct {
	Body     []byte
	StateSeq int64
	StateID  string
}

// observed is the observed view (StateSource.ObservedState), read as projectState reads the whole
// state: in one snapshot of its own (bounded), under the same bound, statement timeout and
// rollback, with no consumers' lag, which is no part of what Dispatch observes. It is shaped for
// the placement place answers for the snapshot's own claims, which a caller's contract is read
// from, as for the whole state, and encoded as every body is (encodeAnswer): the one read and
// encoding of the observed body, which the state route writes and the daemon's snapshot answer
// publishes (ObservedReader). A read or an encoding that fails is a *stateReadFailure.
func (rs stateReads) observed(ctx context.Context, place func(claims []supervise.Claim) placement) (ObservedBody, error) {
	state, claims, err := rs.bounded(ctx, "api: observed state source failed", func(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error) {
		return rs.source.ObservedState(ctx, tx)
	})
	if err != nil {
		return ObservedBody{}, err
	}
	encoded, _, err := encodeAnswer(AnswerObservedState, state, place(claims))
	if err != nil {
		return ObservedBody{}, &stateReadFailure{step: "api: encode response", err: err}
	}
	observed := ObservedBody{Body: encoded, StateID: state.Daemon.StateID}
	if state.Daemon.StateSeq != nil {
		observed.StateSeq = *state.Daemon.StateSeq
	}
	return observed, nil
}

// ObservedReader is the read of the observed view by a caller this daemon serves its own body
// (ownBody): one that states no contract and is in no pod of the project, as Dispatch's address
// read is. It reads opts' State through opts' StateTransactions under opts' StateReadBound, as the
// state route of NewServer(opts) reads them (stateReadsOf), and encodes the body as the route does
// (stateReads.observed), so the daemon's snapshot answer publishes the bytes an HTTP read of the
// same state reads, with no request, route or middleware between. It waits for no state lane: its
// caller waits for the lane on the sequence the read answers. A read that fails is an error that
// names the step that failed.
func ObservedReader(opts Options) func(ctx context.Context) (ObservedBody, error) {
	reads := stateReadsOf(opts)
	return func(ctx context.Context) (ObservedBody, error) {
		return reads.observed(ctx, func([]supervise.Claim) placement { return ownBody() })
	}
}

// recordState is key's record, and whether the state records key, out of the state one issue's
// record is read from (StateSource.Record), read as projectState reads the whole state: in one
// snapshot of its own (stateReads.bounded), under the same bound, statement timeout and rollback.
// The claims are the ones that place caller, read in that snapshot. Where named is not empty and
// key is recorded, that snapshot also reads the completion metadata of the claim named
// (describeCompletion) into the record answered, a copy, so the source's state carries none. It
// writes its own refusal and answers false where it wrote one.
func (s *server) recordState(w http.ResponseWriter, r *http.Request, key string, caller *runtime.CallerPod, named claim.Token) (Issue, bool, []supervise.Claim, bool) {
	var issue Issue
	var recorded bool
	_, claims, err := s.reads.bounded(r.Context(), "api: record source failed", func(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error) {
		state, claims, err := s.reads.source.Record(ctx, tx, key, caller)
		if err != nil {
			return State{}, nil, err
		}
		if issue, recorded = state.Issues[key]; recorded && named != "" {
			err = s.describeCompletion(ctx, tx, &issue, key, named)
		}
		return state, claims, err
	})
	if err != nil {
		s.refuseStateRead(w, r, err)
		return Issue{}, false, nil, false
	}
	return issue, recorded, claims, true
}

// bounded is what read answers in one snapshot of its own (snapshot), under the state bound, or
// the snapshot's failure; failed is the line a route logs when read fails. The observed view and
// the record read through it; projectState reads the consumers' lag after its snapshot, under the
// same bound, so it holds the bound itself.
func (rs stateReads) bounded(ctx context.Context, failed string, read func(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error)) (State, []supervise.Claim, error) {
	reading, cancel := context.WithTimeout(ctx, rs.bound)
	defer cancel()
	var state State
	var claims []supervise.Claim
	if err := rs.snapshot(reading, failed, func(ctx context.Context, tx pgx.Tx) (err error) {
		state, claims, err = read(ctx, tx)
		return err
	}); err != nil {
		return State{}, nil, err
	}
	return state, claims, nil
}

// snapshot runs read in one repeatable-read read-only transaction (store.TransactWith) and commits
// it, which is how both views of the state and one issue's record read the source (projectState,
// observed, recordState). It answers a *stateReadFailure where the read failed, which names the
// step that failed, and writes nothing: a route refuses it (refuseStateRead), and the daemon's
// snapshot answer names it in its error. failed is the step's line when read fails. reading is the
// caller's context, under the read's bound; read runs on the transaction's own context.
//
// The read runs under a bound of the daemon's own (stateReadBound, Options.StateReadBound).
// Without it the only thing that ended this read was the client giving up, so a read that never
// finished held its connection as long as the client held its socket, and 32 of those are the
// whole pool.
//
// The bound is laid twice over the same work, because the two ends it has to catch are different
// ones. The context deadline ends the handler's own waiting — on the Go work between statements
// and on anything that is not a statement — and statement_timeout ends a statement that runs
// long inside the transaction, a lock wait included, which no context deadline reaches until the
// driver's cancel lands. It is `set local`, so it holds for this transaction alone and never for
// the pool: a migration legitimately runs long DDL in one statement (internal/store's apply),
// and a statement bound on the pool would cut it. The pool carries the idle bound instead, which
// is the one that is true of every transaction (internal/store's idleBound).
//
// http.TimeoutHandler is not the way to do this and must not be added: it buffers the whole
// response into a buffer of its own before writing it, and the state's body is buffered once
// already — encodeAnswer hands the body to json.Marshal, which materialises all of it before a
// byte is written — so the handler would hold a second full copy of a body that measured
// 4,055,424 bytes on the production deployment on 2026-11-12. One such copy per concurrent read
// is a second resource failure inside the first one this bounds.
func (rs stateReads) snapshot(reading context.Context, failed string, read func(ctx context.Context, tx pgx.Tx) error) error {
	if rs.transactions == nil {
		return &stateReadFailure{step: "api: state transaction source is unset", err: errors.New("the daemon gave the API no state transactions")}
	}
	// The step that failed names the line, as each did before the read ran through
	// store.TransactWith: the begin, until the body runs; the statement bound; the read, which
	// failed names; and the commit, for a failure after a body that succeeded.
	failure := "api: begin state transaction failed"
	err := store.TransactWith(reading, rs.transactions, pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
	}, func(ctx context.Context, tx pgx.Tx) error {
		failure = "api: commit state transaction failed"
		if _, err := tx.Exec(ctx, "set local statement_timeout = "+strconv.FormatInt(statementBound(rs.bound), 10)); err != nil {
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
		return &stateReadFailure{step: failure, err: err}
	}
	return nil
}

// observedLaneBound is how long the observed view waits for the daemon's state lane, from the
// request's arrival (observedLaneSettled): half the window in which Dispatch's address read waits
// for its answer, its RequestTimeout of 60 s (packages/envoy/internal/dispatch/legion/client.go),
// which Dispatch holds equal to the snapshot request's age less its accept bound, the two bounds
// subjectforms re-exports. So the refusal reaches Dispatch while its read still waits, wherever
// the body's own read took less than the other half.
const observedLaneBound = (subjectforms.LegionStateRequestMaxAge - subjectforms.LegionStateSnapshotAccept) / 2

// laneReadFloor is the least time the observed view gives its wait for the state lane, so a body
// whose own read outlasted observedLaneBound is still served where the lane settles within it, and
// refused within it where the lane does not.
const laneReadFloor = time.Second

// observedLaneSettled waits, where the daemon has a state lane (Options.StateLane), until the lane
// has published, or dropped as refused, every state row at or below seq, the observed body's
// `daemon.stateSeq`, and answers true once it has. Dispatch records a body at its sequence, and a
// move the lane published after the body would come at or below that sequence and carry no
// change, so no body goes out ahead of a move it covers, as the snapshot answer's body waits
// (packages/daemon/internal/daemon/state_snapshot.go). It waits until observedLaneBound
// (Options.ObservedLaneBound) after arrived, the request's arrival, or for laneReadFloor where the
// body's read left less: past that it refuses the request with 503, a Retry-After of the bound in
// whole seconds and a sentence naming the row the lane still holds, so Dispatch fails the read and
// owes it again. A read of the lane that fails is the route's 500. It logs at info where it has to
// wait at all, and at warn where it refuses.
func (s *server) observedLaneSettled(w http.ResponseWriter, r *http.Request, arrived time.Time, seq int64) bool {
	if s.stateLane == nil || seq <= 0 {
		return true
	}
	until := arrived.Add(s.laneBound)
	if floor := time.Now().Add(laneReadFloor); until.Before(floor) {
		until = floor
	}
	settling, cancel := context.WithDeadline(r.Context(), until)
	defer cancel()
	var lowest int64
	err := s.stateLane(settling, seq, func(unpublished int64) {
		if lowest == 0 {
			s.log.Info("api: the observed view waits for the state lane to publish its rows through the body's sequence",
				"seq", seq, "unpublished", unpublished, "bound", s.laneBound.String(), "caller", r.RemoteAddr)
		}
		lowest = unpublished
	})
	if err == nil {
		return true
	}
	if r.Context().Err() != nil || !errors.Is(settling.Err(), context.DeadlineExceeded) {
		s.refuseStateRead(w, r, &stateReadFailure{step: "api: read the state lane failed", err: err})
		return false
	}
	s.log.Warn("api: the observed view is refused: the state lane has not settled the rows at or below the body's sequence within the bound",
		"seq", seq, "unpublished", lowest, "bound", s.laneBound.String(), "caller", r.RemoteAddr, "error", err)
	held := "the rows at or below it"
	if lowest > 0 {
		held = "state row " + strconv.FormatInt(lowest, 10)
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(s.laneBound.Seconds()))))
	s.refuse(w, r, http.StatusServiceUnavailable, fmt.Sprintf(
		"the observed state is at sequence %d, and within %s the daemon's state lane has not published, or dropped as refused, %s; ask again later",
		seq, s.laneBound, held))
	return false
}

// stateRoute answers the whole state, or with `?view=observed` the observed view, which is what
// Dispatch reads (ObservedState). Each is read in its own snapshot (projectState,
// stateReads.observed) and served at the caller's contract (shaping.go's observedFor shapes the
// observed view to it): the whole state through the one writer, and the observed view as the bytes
// its read encoded, once the state lane has settled every row the body covers
// (observedLaneSettled).
//
// A request whose `view` is other than exactly one observedView (stateViewOf says which) gets the
// whole state, as a daemon without the view serves it. The route warns of such requests, because a
// later version may refuse them, but the route authenticates nobody and the values are the
// caller's, so it logs at most one warning in otherViewWarnEvery in all (otherViewWarnings.admit):
// the warning names the values of the request it is logged for, the one view the route serves,
// and how many such requests since the last warning were not logged.
func (s *server) stateRoute(w http.ResponseWriter, r *http.Request) {
	observed, others := stateViewOf(r)
	if others != nil {
		if skipped, logged := s.otherViews.admit(s.now()); logged {
			s.log.Warn("api: the request's view is not the one view the state has, so it gets the whole state; a later version may refuse such a request",
				"views", others, "onlyView", observedView, "caller", r.RemoteAddr, "skipped", skipped)
		}
	}
	if observed {
		arrived := time.Now()
		view, err := s.reads.observed(r.Context(), func(claims []supervise.Claim) placement { return s.contractsFor(r, claims) })
		if err != nil {
			s.refuseStateRead(w, r, err)
			return
		}
		if !s.observedLaneSettled(w, r, arrived, view.StateSeq) {
			return
		}
		noteWritten(r, AnswerObservedState)
		writeEncoded(w, http.StatusOK, view.Body)
		return
	}
	state, claims, ok := s.projectState(w, r)
	if !ok {
		return
	}
	s.writeAnswerFrom(w, r, AnswerState, http.StatusOK, state, claims)
}

// observedView is the one value of the state route's `view` parameter: the observed view
// (ObservedState).
const observedView = "observed"

// stateViewOf answers which view of the state r asks the state route for. It reads r alone and
// logs nothing. A request with the one `view` value observedView asks for the observed view:
// observed is true and others is nil. A request with no `view` parameter asks for the whole state:
// observed is false and others is nil. A request with any other `view` (another value, an empty
// value, or two values) gets the whole state too: observed is false and others is every `view`
// value of the request, in its order, which the route names in its warning (stateRoute).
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

// otherViewWarnEvery is the least time between two warnings for requests to the state route whose
// `view` is other than exactly one observedView (stateViewOf).
const otherViewWarnEvery = time.Minute

// otherViewWarnings spaces the warnings otherViewWarnEvery is for (stateRoute): at most one line in
// each otherViewWarnEvery, whoever asks. The zero value is ready for use.
type otherViewWarnings struct {
	mu sync.Mutex
	// last is when the latest warning was logged, and the zero time before the first.
	last time.Time
	// skipped counts the requests since that warning whose own warning was not logged.
	skipped int
}

// admit is called for each such request at now. It reports whether the request's warning is logged,
// and then how many requests since the last warning were not logged, which the line names. A
// request that is not logged is counted for the next line.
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

// statementBound is bound as PostgreSQL's statement_timeout takes it: whole milliseconds, and
// never the 0 a bound under a millisecond truncates to. In PostgreSQL 0 is no statement timeout
// at all, which is the opposite of what a caller that set a bound asked for, so a non-zero bound
// renders as the one millisecond that is still a bound. No caller sets a sub-millisecond bound
// today (stateReadBound is 60 s); this is what keeps one that did from switching the bound off.
func statementBound(bound time.Duration) int64 {
	milliseconds := bound.Milliseconds()
	if milliseconds == 0 && bound != 0 {
		return 1
	}
	return milliseconds
}
