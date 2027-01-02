package daemon

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) stepAgent(ctx context.Context, tx pgx.Tx, token claim.Token) workflow.StepAgent {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return workflow.StepAgent{}
	}
	machine, ok := r.supervisor.supervisedMachine(token)
	if !ok {
		return w.storedStepAgent(ctx, tx, r, token)
	}
	view := machine.View()
	session := view.Session
	model := machine.LastAnswer().Model
	if machine.View().Session != session {
		model = ""
	}
	if session != "" && !machine.Admits(session, view.SessionFile) && !w.sessionHeld(ctx, tx, view.Claim) {
		session = ""
	}
	return workflow.StepAgent{Session: w.agentText(token, "session", session), Model: w.agentText(token, "model", model)}
}

func (w *workflowRuntime) storedStepAgent(ctx context.Context, tx pgx.Tx, r *outbox, token claim.Token) workflow.StepAgent {
	if tx == nil || r.supervisor.store == nil {
		return workflow.StepAgent{}
	}
	c, found, err := storedClaimIn(ctx, tx, r.supervisor.store, r.project, token)
	if err != nil {
		w.log.Warn("legion step record names no agent: the read of its claim failed", "claim", string(token), "error", err)
		return workflow.StepAgent{}
	}
	if !found || !supervise.ClaimOver(&c) {
		return workflow.StepAgent{}
	}
	session := c.Session
	if session != "" && !w.sessionHeld(ctx, tx, c) {
		session = ""
	}
	return workflow.StepAgent{Session: w.agentText(token, "session", session), Model: w.agentText(token, "model", c.AnsweredModel)}
}

func storedClaimIn(ctx context.Context, tx pgx.Tx, claims *store.Store, project string, token claim.Token) (supervise.Claim, bool, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return supervise.Claim{}, false, err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	c, found, err := claims.ClaimOfProjectTx(ctx, sp, project, token)
	if err != nil {
		return supervise.Claim{}, false, err
	}
	if err := sp.Commit(ctx); err != nil {
		return supervise.Claim{}, false, err
	}
	return c, found, nil
}

func (w *workflowRuntime) finalWriteCovers(key record.LaunchKey, boundary time.Time) bool {
	r := w.outboxWake.Load()
	return r != nil && r.supervisor != nil && r.supervisor.finals.covers(key, boundary)
}

const noTotalsLine = "workflow: a read of an agent's calls gave no totals"
const skippedReadLine = "workflow: a fact sent no read to a starting agent"

func (w *workflowRuntime) collectFactTotals(issue string, discover workflow.FactAgents) *workflow.FactTotals {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return nil
	}
	ctx := pg.Worker(r.supervisor.ctx, pg.ClassSupervise)
	boundary := time.Now()
	var mu sync.Mutex
	reads := workflow.FactReads{}
	pending := workflow.FactPendingFinals{}
	reading := map[claim.Token]uint64{}
	onRead := map[record.LaunchKey][]func(context.Context, *record.LaunchRead){}
	deferred := map[record.LaunchKey]bool{}
	var finished bool
	observe := func(key record.LaunchKey, read *record.LaunchRead, initial bool) func() {
		mu.Lock()
		if _, skipped := deferred[key]; initial && skipped {
			mu.Unlock()
			return func() {}
		}
		listeners := onRead[key]
		delete(onRead, key)
		if read == nil {
			pending[key] = true
		} else {
			reads[key] = *read
		}
		mu.Unlock()
		return func() {
			for _, notify := range listeners {
				notify(ctx, read)
			}
		}
	}
	observed := factTotalsObserver{issue: issue, boundary: boundary, started: func(key record.LaunchKey) {
		mu.Lock()
		reading[key.Claim] = key.Generation
		mu.Unlock()
	}, observe: func(key record.LaunchKey, read *record.LaunchRead) func() {
		return observe(key, read, false)
	}}
	initial := observed
	initial.observe = func(key record.LaunchKey, read *record.LaunchRead) func() {
		return observe(key, read, true)
	}
	initial.skipBooting = func(key record.LaunchKey) bool {
		mu.Lock()
		defer mu.Unlock()
		if len(onRead[key]) != 0 {
			return false
		}
		deferred[key] = true
		return true
	}
	go func() {
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			finished = true
			for key := range onRead {
				if _, waiting := deferred[key]; !waiting {
					delete(onRead, key)
				}
			}
		}()
		readCtx, cancel := context.WithTimeout(ctx, streamDrainBound)
		agents, err := w.discoverFactAgents(readCtx, issue, discover)
		cancel()
		if err != nil {
			w.log.Warn("workflow: could not find the step agents for a model totals read", "issue", issue, "error", err)
			return
		}
		if len(agents) == 0 {
			return
		}
		w.readTotals(ctx, agents, initial)
	}()
	return &workflow.FactTotals{
		Boundary: boundary,
		Snapshot: func() (workflow.FactReads, workflow.FactPendingFinals) {
			mu.Lock()
			defer mu.Unlock()
			return maps.Clone(reads), maps.Clone(pending)
		},
		ReadingLaunch: func(agent claim.Token) uint64 {
			mu.Lock()
			defer mu.Unlock()
			return reading[agent]
		},
		AfterRead: func(key record.LaunchKey, use func(context.Context, *record.LaunchRead)) {
			mu.Lock()
			read, available := reads[key]
			final := pending[key]
			skipped, waiting := deferred[key]
			need := !available && !final
			if need && (!finished || waiting) {
				onRead[key] = append(onRead[key], use)
			}
			if need && skipped {
				deferred[key] = false
			}
			mu.Unlock()
			if available {
				go use(ctx, &read)
			} else if final {
				go use(ctx, nil)
			} else if skipped {
				go func() {
					targeted := observed
					targeted.only = key
					w.readTotals(ctx, []claim.Token{key.Claim}, targeted)
					mu.Lock()
					delete(deferred, key)
					delete(onRead, key)
					mu.Unlock()
				}()
			}
		},
	}
}

func (w *workflowRuntime) discoverFactAgents(ctx context.Context, issue string, discover workflow.FactAgents) ([]claim.Token, error) {
	for {
		if err := context.Cause(ctx); err != nil {
			return nil, err
		}
		done := make(chan struct{})
		pending, discovering := w.modelTotalsDiscovering.LoadOrStore(issue, done)
		if !discovering {
			agents, err := discover(ctx)
			w.modelTotalsDiscovering.Delete(issue)
			close(done)
			return agents, err
		}
		select {
		case <-pending.(chan struct{}):
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

func (w *workflowRuntime) keepObservedTotals(ctx context.Context, key record.LaunchKey, read record.LaunchRead, project string,
	observed *factTotalsObserver, keepNewest bool,
) {
	ctx, cancel := context.WithTimeout(ctx, keepFinalBound)
	defer cancel()
	var covered, newest error
	if observed != nil {
		covered = store.TransactScoped(ctx, w.pool, "keep a step's covering model read", treelock.ForIssues(observed.issue),
			func(ctx context.Context, tx pgx.Tx) error {
				if err := record.KeepAwaitedStartRead(ctx, tx, project, observed.issue, observed.boundary, key, read); err != nil {
					return err
				}
				return record.KeepAwaitedEndRead(ctx, tx, project, observed.issue, observed.boundary, key, read)
			})
	}
	if keepNewest {
		profile := ""
		if r := w.outboxWake.Load(); r != nil && r.supervisor != nil {
			if machine, ok := r.supervisor.supervisedMachine(key.Claim); ok {
				profile = machine.LaunchProfileAt(key.Generation)
			}
		}
		newest = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.KeepLaunchRead(ctx, tx, key, record.LaunchRead{Totals: read.Totals, At: read.At}, profile)
		})
	}
	if err := errors.Join(covered, newest); err != nil {
		w.log.Warn("workflow: a launch's model totals were not kept", "claim", string(key.Claim), "generation", key.Generation, "error", err)
	}
}

type modelTotalsStream struct {
	claim    claim.Token
	sequence uint64
}

type modelTotalsObservation struct {
	totals runtime.LaunchTotals
	err    error
	at     time.Time
}

type modelTotalsFlight struct {
	done        chan struct{}
	requestedAt time.Time
	canceled    bool
	modelTotalsObservation
}

type factTotalsObserver struct {
	issue       string
	boundary    time.Time
	started     func(record.LaunchKey)
	observe     func(record.LaunchKey, *record.LaunchRead) func()
	skipBooting func(record.LaunchKey) bool
	only        record.LaunchKey
}

var pendingTotalsReads atomic.Int64

var omittedIssueEvents sync.Map

func init() {
	intake.OmitWhileRead = func(fact intake.Fact) bool {
		issue, ok := fact.(intake.DispatchIssue)
		if !ok {
			return false
		}
		if seq, seen := omittedIssueEvents.Load(issue.Key); seen {
			return seq.(int64) == issue.Seq
		}
		if pendingTotalsReads.Load() == 0 {
			return false
		}
		seq, _ := omittedIssueEvents.LoadOrStore(issue.Key, issue.Seq)
		return seq.(int64) == issue.Seq
	}
}

func (w *workflowRuntime) readSharedModelTotals(ctx context.Context, clock supervise.Clock, token claim.Token, conn runtime.Conn, boundary time.Time) (modelTotalsObservation, bool) {
	stream := modelTotalsStream{claim: token, sequence: conn.Sequence()}
	for {
		if err := context.Cause(ctx); err != nil {
			return modelTotalsObservation{err: err, at: clock.Now()}, false
		}
		current, joined := w.modelTotalsStreams.LoadOrStore(stream, &modelTotalsFlight{done: make(chan struct{})})
		flight := current.(*modelTotalsFlight)
		if !joined {
			flight.requestedAt = clock.Now()
			pendingTotalsReads.Add(1)
			totals, err := conn.ModelTotals(ctx)
			pendingTotalsReads.Add(-1)
			flight.modelTotalsObservation = modelTotalsObservation{totals: totals, err: err, at: clock.Now()}
			flight.canceled = err != nil && (errors.Is(err, context.Cause(ctx)) || errors.Is(err, ctx.Err()))
			w.modelTotalsStreams.Delete(stream)
			close(flight.done)
			return flight.modelTotalsObservation, true
		}
		if w.modelTotalsJoined != nil {
			w.modelTotalsJoined(token)
		}
		select {
		case <-flight.done:
			sample := flight.modelTotalsObservation
			if flight.canceled || sample.err == nil && flight.requestedAt.Before(boundary) ||
				!sample.totals.ObservedAt.IsZero() && sample.totals.ObservedAt.Before(boundary) {
				continue
			}
			return sample, false
		case <-ctx.Done():
			return modelTotalsObservation{err: context.Cause(ctx), at: clock.Now()}, false
		}
	}
}

func (w *workflowRuntime) readTotals(ctx context.Context, agents []claim.Token, observed factTotalsObserver) (workflow.FactReads, workflow.FactPendingFinals) {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return nil, nil
	}
	sup := r.supervisor
	clock := w.readClock()
	started := clock.Now()
	type launchRead struct {
		token         claim.Token
		generation    uint64
		conn          runtime.Conn
		authenticated bool
		modelTotalsObservation
	}
	var launches []*launchRead
	var gone []record.LaunchKey
	for _, agent := range agents {
		machine, ok := sup.supervisedMachine(agent)
		if !ok {
			continue
		}
		view := machine.View()
		if view.Locator == nil {
			continue
		}
		key := record.LaunchKey{Claim: agent, Generation: view.Generation}
		if observed.only.Claim != "" && observed.only != key {
			continue
		}
		if observed.skipBooting != nil && supervise.IsBooting(view.State) && observed.skipBooting(key) {
			w.log.Info(skippedReadLine, "claim", string(agent), "generation", view.Generation)
			continue
		}
		conn, ok := sup.deps.Conns.Conn(agent)
		if !ok {
			w.logNoTotals(agent, view.Generation, "no connection", clock.Now().Sub(started))
			gone = append(gone, record.LaunchKey{Claim: agent, Generation: view.Generation})
			continue
		}
		authenticated, hasGeneration := conn.(interface{ Generation() uint64 })
		current, _ := sup.supervisedMachine(agent)
		matching := hasGeneration && current == machine && authenticated.Generation() == view.Generation
		if matching {
			observed.started(record.LaunchKey{Claim: agent, Generation: view.Generation})
		}
		launches = append(launches, &launchRead{token: agent, generation: view.Generation, conn: conn, authenticated: matching})
	}
	under := sup.finals.underWay(agents)
	reads := workflow.FactReads{}
	var pending workflow.FactPendingFinals
	if len(launches) > 0 || len(gone) > 0 || len(under) > 0 {
		bounded, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		bound := clock.AfterFunc(streamDrainBound, func() { cancel(errTotalsBound) })
		defer bound.Stop()
		var read sync.WaitGroup
		for _, launch := range launches {
			read.Go(func() {
				sample, owner := w.readSharedModelTotals(bounded, clock, launch.token, launch.conn, observed.boundary)
				launch.modelTotalsObservation = sample
				key := record.LaunchKey{Claim: launch.token, Generation: launch.totals.Generation}
				switch {
				case launch.err == nil:
					read := record.LaunchRead{Totals: launch.totals.Totals, At: launch.at}
					var notify func()
					var receipt *factTotalsObserver
					if launch.totals.Covers(observed.boundary) {
						if key.Generation == launch.generation {
							read.StableSince = launch.totals.StableSince
							if launch.authenticated {
								receipt = &observed
							}
						}
						notify = observed.observe(key, &read)
					}
					if owner || receipt != nil {
						w.keepObservedTotals(ctx, key, read, sup.dispatchProject, receipt, owner)
					}
					if notify != nil {
						notify()
					}
				case launch.totals.Covers(observed.boundary) && finalsFollow(launch.err):
					observed.observe(key, nil)()
				}
			})
		}
		w.awaitKept(bounded, under, clock, started)
		read.Wait()
		var follow []keptWrite
		pending = workflow.FactPendingFinals{}
		noteFinal := func(key record.LaunchKey) {
			pending[key] = true
			observed.observe(key, nil)()
		}
		for _, write := range under {
			noteFinal(write.key)
		}
		for _, launch := range launches {
			switch {
			case launch.err != nil:
				generation := launch.totals.Generation
				if generation == 0 {
					generation = launch.generation
				}
				reason := totalsFailure(launch.err)
				w.logNoTotals(launch.token, generation, reason, launch.at.Sub(started))
				if launch.authenticated && errors.Is(launch.err, stream.ErrNoModelTotals) {
					key := record.LaunchKey{Claim: launch.token, Generation: launch.generation}
					unavailable := record.LaunchRead{Totals: shimwire.Totals{Unavailable: true}, At: launch.at}
					w.keepObservedTotals(ctx, key, unavailable, sup.dispatchProject, nil, true)
				}
				if finalsFollow(launch.err) {
					key := record.LaunchKey{Claim: launch.token, Generation: generation}
					if !pending[key] {
						follow = append(follow, sup.finals.expect(key))
					}
					pending[key] = true
				} else if reason == "no connection" {
					gone = append(gone, record.LaunchKey{Claim: launch.token, Generation: generation})
				}
			default:
				key := record.LaunchKey{Claim: launch.token, Generation: launch.totals.Generation}
				reads[key] = record.LaunchRead{Totals: launch.totals.Totals, At: launch.at}
			}
		}
		if len(gone) > 0 && sup.streamPassed != nil && sup.pumping.Load() {
			select {
			case <-sup.streamPassed():
			case <-bounded.Done():
			}
			for _, key := range gone {
				if write, known := sup.finals.startedWrite(key); known && !pending[key] {
					follow = append(follow, write)
					noteFinal(key)
				}
			}
		}
		if len(pending) == 0 {
			pending = nil
		}
		w.awaitKept(bounded, follow, clock, started)
	}
	if w.totalsRead != nil {
		w.totalsRead(agents, reads)
	}
	return reads, pending
}

func (w *workflowRuntime) readClock() supervise.Clock {
	if w.totalsClock == nil {
		return supervise.RealClock{}
	}
	return w.totalsClock
}

func finalsFollow(err error) bool {
	var refused *stream.RefusedError
	return errors.As(err, &refused) && refused.Command == shimwire.TypeModelTotals && refused.Reason == shimwire.ModelTotalsExited
}

const finalsWaitLine = "workflow: a fact goes on before a launch's final totals were kept, so a step it ends may not know that launch's calls yet"

func (w *workflowRuntime) awaitKept(ctx context.Context, writes []keptWrite, clock supervise.Clock, started time.Time) {
	if len(writes) == 0 {
		return
	}
	if w.finalsWaitBegan != nil {
		claims := make([]claim.Token, 0, len(writes))
		for _, write := range writes {
			claims = append(claims, write.key.Claim)
		}
		w.finalsWaitBegan(claims)
	}
	for i, write := range writes {
		select {
		case <-write.done:
		case <-ctx.Done():
			for _, left := range writes[i:] {
				select {
				case <-left.done:
				default:
					w.log.Warn(finalsWaitLine, "claim", string(left.key.Claim), "generation", left.key.Generation, "waited", clock.Now().Sub(started))
				}
			}
			return
		}
	}
}

func totalsFailure(err error) string {
	var refused *stream.RefusedError
	switch {
	case errors.Is(err, stream.ErrNoModelTotals):
		return "the shim does not count"
	case errors.As(err, &refused):
		return "refused: " + refused.Reason
	case errors.Is(err, errTotalsBound), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "no answer within the bound"
	case errors.Is(err, stream.ErrClosed):
		return "no connection"
	}
	return "refused: " + err.Error()
}

func (w *workflowRuntime) logNoTotals(agent claim.Token, generation uint64, reason string, waited time.Duration) {
	w.log.Info(noTotalsLine, "claim", string(agent), "generation", generation, "reason", reason, "waited", waited)
}

func (w *workflowRuntime) sessionHeld(ctx context.Context, tx pgx.Tx, c supervise.Claim) bool {
	if tx == nil {
		return false
	}
	held, err := record.SessionHeld(ctx, tx, c.Project, c.Token, c.Session, c.SessionFile)
	if err != nil {
		w.log.Warn("legion step record names no session: the read of whether its claim holds it failed", "claim", string(c.Token), "error", err)
	}
	return held
}

func (w *workflowRuntime) agentText(token claim.Token, field, text string) string {
	if text == "" || steprecord.AgentTextHolds(text) {
		return text
	}
	quoted, _ := redact.Bytes(text, 256)
	w.log.Warn("legion step record leaves out an agent's text outside its form", "claim", string(token), "field", field,
		"bytes", len(text), "text", strconv.Quote(quoted))
	return ""
}
