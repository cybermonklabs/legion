package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const lockNotAvailable = pgerrcode.LockNotAvailable

type proofSlots chan struct{}

var proofRuns = make(proofSlots, maxConcurrentProofs)

func (slots proofSlots) acquire(ctx context.Context) error {
	select {
	case slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type releasePolicy int

const (
	releaseAtExit releasePolicy = iota
	releaseAfterAttempt
	releaseAfterWait
)

const (
	holdRead            = "reader"
	holdWrite           = "writer"
	holdAccessExclusive = "access exclusive"
	holdCatalogRow      = "catalog row"
)

const (
	phaseFirstLock      = "first-lock"
	phaseSQL            = "migration-SQL"
	phaseIndexBuild     = "index-build"
	phaseConcurrentDrop = "concurrent-drop"
)

type runOptions struct {
	Kind                  string
	Relation              relationInfo
	Holders               []string
	Probes                bool
	Policy                releasePolicy
	ReleaseAfter          time.Duration
	IndexBuildTimeout     time.Duration
	RetryBudget           time.Duration
	LockingTimeoutForTest time.Duration
	ExpectRetries         bool
	ExpectPhase           string
	ObserveForTest        func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error)
	ControlForTest        func(*pgx.Conn)
	CompletedForTest      func()
	ProbeConnectForTest   func(context.Context, *pgx.Conn) error
	watchCompletion       bool
}

func (o runOptions) budget() time.Duration {
	return cmp.Or(o.RetryBudget, pgmigrate.LockTimeoutRetryBudget)
}

func (o runOptions) keepsHolders() bool { return len(o.Holders) > 0 && o.Policy == releaseAtExit }

func (o runOptions) label() string {
	if o.Relation.Name == "" {
		return o.Kind
	}
	return o.Kind + " " + o.Relation.Name
}

type runResult struct {
	Options      runOptions
	Started      time.Time
	Ended        time.Time
	Database     string
	Children     []childRun
	Polls        int
	Reads        []qualifiedRead
	Obligations  []obligationRecord
	Stages       []string
	Transactions []observedTransaction
	Audit        []auditRow
	Probes       []probeResult
	Notes        []string
	Failures     []string
	Retry        *retryEvidence
	Retried      bool
}

type target struct {
	Migration      pgmigrate.Migration
	Set            string
	Template       string
	Statements     []pgmigrate.StatementLock
	Catalog        catalog
	Dropped        relationInfo
	PreservedBuild *preservedBuild
	VersionModes   map[string]bool
	Prefix         *clusterSnapshot
	Unreadable     error
}

func (t *target) concurrentDrop() pgmigrate.ConcurrentIndexDrop {
	if !t.Migration.NonTransactional || len(t.Statements) != 1 {
		return pgmigrate.ConcurrentIndexDrop{}
	}
	return t.Statements[0].ConcurrentDrop
}

func (t *target) absentDropWithoutEffects() bool {
	if !t.concurrentDrop().Absent {
		return false
	}
	s := t.Statements[0]
	return len(s.Requests) == 0 && len(s.Functions) == 0 && len(s.CreatedRelations) == 0 && len(s.Reasons) == 0
}

type watched struct {
	child           childRun
	reads           []qualifiedRead
	diagnosticReads []qualifiedRead
	contentionReads []qualifiedContention
	probes          []probeResult
	notes           []string
	waitAt          time.Time
	watchdog        bool
	observe         error
	contention      []retryContention
	finalCandidates []finalIdentityCandidate
	obligations     []obligationRecord
}

func (c *checker) watch(ctx context.Context, t *target, database, label string, p *probes, h *holders, o runOptions) (w watched) {
	childCtx, cancel := context.WithCancel(ctx)
	var observer *pgx.Conn
	var ch *child
	var reader *ownershipReader
	var collector *ownershipCollector
	loops := map[applyingTxKey]chan struct{}{}
	endLoops := func() {
		for key, ended := range loops {
			if ended != nil {
				close(ended)
				loops[key] = nil
			}
		}
	}
	defer func() {
		endLoops()
		abort := w.observe != nil || ctx.Err() != nil
		if abort {
			cancel()
		}
		if p != nil {
			w.observe = errors.Join(w.observe, p.finish(abort))
			w.probes = p.qualifiedResults(w.reads)
			censusWait, connectTime := p.timings()
			if !connectTime[0].IsZero() {
				w.notes = append(w.notes,
					fmt.Sprintf("%s: probe's longest census lock wait %s from %s to %s", label,
						censusWait[1].Sub(censusWait[0]), censusWait[0].UTC().Format(runTime), censusWait[1].UTC().Format(runTime)),
					fmt.Sprintf("%s: probe's longest connection %s from %s to %s", label,
						connectTime[1].Sub(connectTime[0]), connectTime[0].UTC().Format(runTime), connectTime[1].UTC().Format(runTime)))
			}
		}
		if ch != nil {
			<-ch.done
			w.child = ch.run
			if ch.run.ObservationError != "" {
				w.observe = errors.Join(w.observe, fmt.Errorf("the apply child's ownership observation failed: %s", ch.run.ObservationError))
			}
			if ch.run.CompletionError != "" {
				w.observe = errors.Join(w.observe, fmt.Errorf("the apply child's completion census failed: %s", ch.run.CompletionError))
			}
			if reader != nil {
				if _, err := reader.boundary(true); err != nil {
					w.observe = errors.Join(w.observe, err)
				}
			}
			if collector != nil {
				w.settleObligations(collector, o.Policy)
				for _, obligation := range collector.unresolvedObligations() {
					w.observe = errors.Join(w.observe, errors.New(obligation))
				}
			}
			if ch.ledger != nil {
				captured := w
				if len(w.diagnosticReads) > 0 {
					captured.reads = append(slices.Clone(w.reads), w.diagnosticReads...)
				}
				path, err := c.captureOwnership(database, ch, captured)
				if err != nil {
					w.observe = errors.Join(w.observe, err)
				} else {
					w.notes = append(w.notes, label+": live ownership evidence "+path)
				}
			}
			if ch.ledger != nil {
				w.observe = errors.Join(w.observe, ch.ledger.Close(), os.Remove(ch.ledgerPath))
			}
			for incarnation := range sampledApplyingBackends(w.reads) {
				if !slices.Contains(w.child.Backends, incarnation.PID) {
					w.child.Backends = append(w.child.Backends, incarnation.PID)
				}
			}
		}
		if observer != nil {
			cleanup, stop := runCleanupContext(ctx)
			w.observe = errors.Join(w.observe, observer.Close(cleanup))
			stop()
		}
		if ch != nil && w.child.Exit == 0 {
			if w.observe == nil && ctx.Err() == nil && w.child.Interrupted == "" && !w.watchdog {
				w.finalCandidates = finalIdentityCandidates(w.reads, w.child.Label, w.child.Application)
			}
			if len(w.child.Backends) == 0 && len(w.finalCandidates) == 0 {
				w.observe = errors.Join(w.observe, fmt.Errorf("missing backend coverage: no independently reconciled census identified an applying backend during %s", ch.run.Elapsed))
			}
		}
		cancel()
	}()
	if _, ok := ctx.Deadline(); !ok {
		w.observe = fmt.Errorf("the watched child has no absolute run deadline")
		return w
	}
	if p != nil {
		if err := p.ensureLifecycle(ctx); err != nil {
			w.observe = err
			return w
		}
		p.connectForTest = o.ProbeConnectForTest
	}
	var err error
	observer, err = c.server.trustedConnect(ctx, database, "application_name="+c.server.prefix+"_observer")
	if err != nil {
		w.observe = err
		return w
	}
	rows, err := observer.Query(ctx, `select a.pid from pg_catalog.pg_stat_activity a
		where a.datid OPERATOR(pg_catalog.=) (select d.oid from pg_catalog.pg_database d where d.datname OPERATOR(pg_catalog.=) pg_catalog.current_database())
			and a.backend_type OPERATOR(pg_catalog.=) 'client backend'::pg_catalog.text`)
	if err != nil {
		w.observe = fmt.Errorf("establish the isolated database's backend census: %w", err)
		return w
	}
	excluded, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		w.observe = fmt.Errorf("read the isolated database's backend census: %w", err)
		return w
	}
	scope := observerScope{Excluded: excluded}
	application := c.server.nextName("a")
	started := time.Now()
	o.watchCompletion = true
	ch, err = c.startChild(childCtx, label, database, application, t.Set, o)
	if err != nil {
		w.observe = err
		return w
	}
	reader = newOwnershipReader(ch.ledger, label, application)
	collector = newOwnershipCollector(reader, label, application)
	patience := holderPatience(t.Statements, c.runnerTimeout, o)
	interval := pollInterval
	if o.ExpectRetries {
		interval = retryPollInterval(t, o)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	queuedFor := map[applyingTxKey]bool{}
	readObservation := observe
	if o.ObserveForTest != nil {
		readObservation = o.ObserveForTest
	}
	probeIdentities := func() []backendIdentity {
		if p == nil {
			return nil
		}
		return p.identities()
	}
	var previousPoll time.Time
	var longestPollGap, longestRead time.Duration
	var longestContentionRead [2]time.Time
	completion := ch.completed
	migrationEnded, acknowledged := false, false
	for exited := false; !exited; {
		select {
		case <-ch.done:
			exited = true
		case err := <-completion:
			completion = nil
			if err != nil {
				_ = ch.acknowledge.Close()
				exitBound := time.NewTimer(10 * time.Second)
				select {
				case <-ch.done:
				case <-ctx.Done():
					cancel()
					<-ch.done
				case <-exitBound.C:
					cancel()
					<-ch.done
				}
				exitBound.Stop()
				w.observe = fmt.Errorf("read the apply child's completion notification: %w; child exited %d: %s", err, ch.run.Exit, ch.run.Error)
				return w
			}
			migrationEnded = true
			if o.CompletedForTest != nil {
				o.CompletedForTest()
			}
			endLoops()
		case <-ticker.C:
		case <-ctx.Done():
			w.observe = ctx.Err()
			return w
		}
		if ctx.Err() != nil {
			w.observe = ctx.Err()
			return w
		}
		qualified, err := collector.read(ctx, observer, scope, probeIdentities(), t.Dropped.OID, readObservation)
		if err != nil {
			if !qualified.raw.Start.IsZero() {
				w.diagnosticReads = append(w.diagnosticReads, qualified)
			}
			w.observe = err
			return w
		}
		samples := []qualifiedRead{qualified}
		if h != nil && o.keepsHolders() {
			contentionStarted := time.Now()
			contention, readErr := collector.contention(ctx, observer, scope, probeIdentities(), h.pids())
			contentionEnded := time.Now()
			if contentionEnded.Sub(contentionStarted) > longestContentionRead[1].Sub(longestContentionRead[0]) {
				longestContentionRead = [2]time.Time{contentionStarted, contentionEnded}
			}
			w.contentionReads = append(w.contentionReads, contention)
			if readErr != nil {
				w.reads = append(w.reads, qualified)
				w.observe = readErr
				return w
			}
			w.contention = append(w.contention, contention.applyingRows()...)
		}
		if unconfirmedDropHold(qualified.raw, t.Dropped.OID) {
			second, readErr := collector.read(ctx, observer, scope, probeIdentities(), t.Dropped.OID, readObservation)
			if readErr != nil {
				w.reads = append(w.reads, qualified)
				if !second.raw.Start.IsZero() {
					w.diagnosticReads = append(w.diagnosticReads, second)
				}
				w.observe = readErr
				return w
			}
			samples = append(samples, second)
		}
		for _, sample := range samples {
			poll := sample.raw
			if !previousPoll.IsZero() {
				longestPollGap = max(longestPollGap, poll.Start.Sub(previousPoll))
			}
			previousPoll = poll.Start
			longestRead = max(longestRead, poll.End.Sub(poll.Start))
			w.reads = append(w.reads, sample)
			for _, identified := range sample.applyingRows() {
				row, key := identified.Row, identified.Key
				if !row.Granted && w.waitAt.IsZero() {
					w.waitAt = time.Now()
				}
				if p == nil || migrationEnded {
					continue
				}
				if !row.Granted {
					if !clearedTransaction(key.transaction) && !queuedFor[key] {
						queuedFor[key] = true
						if err := p.startQueuedFor(key); err != nil {
							w.observe = err
							return w
						}
					}
					continue
				}
				if clearedTransaction(key.transaction) || row.LockType != "relation" || !shareOrStronger(row.Mode) || loops[key] != nil {
					continue
				}
				if owner, ok := t.Catalog.owner(row.Relation); ok && owner.Name == p.relation.Name {
					loops[key] = make(chan struct{})
					if err := p.startLoopsFor(key, loops[key]); err != nil {
						w.observe = err
						return w
					}
				}
			}
			for key, ended := range loops {
				if ended != nil && stateForTransaction(sample, key).state == resolvedAbsent {
					close(ended)
					loops[key] = nil
				}
			}
		}
		if migrationEnded && !exited && !acknowledged {
			if _, err := ch.acknowledge.Write([]byte{1}); err != nil {
				w.observe = fmt.Errorf("acknowledge the apply child's completion census: %w", err)
				return w
			}
			acknowledged = true
		}
		if h != nil && !h.released {
			attemptOver := exited || migrationEnded || o.Policy == releaseAfterAttempt && ch.completedAttempt(t.Migration.Name)
			switch {
			case o.Policy == releaseAfterAttempt && (attemptOver || p != nil && p.queuedRecorded()):
				h.release()
				w.notes = append(w.notes, fmt.Sprintf("%s: holders released %s after the child started: the child or its first failed attempt ended (%t), or the probes queued behind its observed wait were recorded (%t)",
					label, time.Since(started).Round(time.Millisecond), attemptOver, p != nil && p.queuedRecorded()))
			case o.Policy == releaseAfterWait && !w.waitAt.IsZero() && time.Since(w.waitAt) >= o.ReleaseAfter:
				releaseStarted := time.Now()
				h.release()
				w.notes = append(w.notes, fmt.Sprintf("%s: holders released %s after the first observed wait", label, time.Since(w.waitAt).Round(time.Millisecond)))
				w.notes = append(w.notes, fmt.Sprintf("%s: holder release from %s to %s", label, releaseStarted.UTC().Format(runTime), time.Now().UTC().Format(runTime)))
			case o.Policy == releaseAtExit && time.Since(started) > patience:
				h.release()
				w.watchdog = true
				w.notes = append(w.notes, fmt.Sprintf("%s: holder watchdog released holders after %s, longer than the run's retry budget and one more attempt at the largest known bound: a wait with no bound", label, patience))
			}
		}
	}
	if completion != nil {
		w.observe = fmt.Errorf("the apply child exited %d without completing its census handshake: %s", ch.run.Exit, ch.run.Error)
	}
	w.notes = append(w.notes, fmt.Sprintf("%s: observer's longest database sample gap %s, longest database read %s", label, longestPollGap, longestRead))
	if !longestContentionRead[0].IsZero() {
		w.notes = append(w.notes, fmt.Sprintf("%s: observer's longest contention read %s from %s to %s", label,
			longestContentionRead[1].Sub(longestContentionRead[0]), longestContentionRead[0].UTC().Format(runTime), longestContentionRead[1].UTC().Format(runTime)))
	}
	return w
}

func holderPatience(statements []pgmigrate.StatementLock, runner time.Duration, o runOptions) time.Duration {
	bound := max(largestKnownBound(statements, o.Relation.Name, runner), pgmigrate.FirstLockTimeout)
	if o.IndexBuildTimeout != 0 {
		bound = o.IndexBuildTimeout
	}
	return o.budget() + bound + 10*time.Second
}

func runCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(context.WithoutCancel(ctx), deadline)
	}
	cleanup, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cancel()
	return cleanup, cancel
}

func (c *checker) prefixOf(ctx context.Context, t *target) (*clusterSnapshot, error) {
	if t.Prefix != nil {
		return t.Prefix, nil
	}
	return c.server.freeze(ctx)
}

func unstartedRun(o runOptions, err error) runResult {
	now := time.Now()
	return runResult{Options: o, Started: now, Ended: now,
		Failures: []string{fmt.Sprintf("%s: stop the cluster the run starts from: %v", o.label(), err)}}
}

func (c *checker) run(ctx context.Context, t *target, o runOptions) runResult {
	prefix, err := c.prefixOf(ctx, t)
	if err != nil {
		return unstartedRun(o, err)
	}
	return c.runFrom(ctx, t, prefix, o)
}

func (c *checker) runFrom(ctx context.Context, t *target, prefix *clusterSnapshot, o runOptions) (result runResult) {
	result = runResult{Options: o, Started: time.Now()}
	if o.ExpectRetries {
		if err := proofRuns.acquire(ctx); err != nil {
			result.Failures = append(result.Failures, o.label()+": retry proof did not start: "+err.Error())
			result.Ended = time.Now()
			c.say("retry proof ended %s at %s", o.label(), result.Ended.UTC().Format(runTime))
			return result
		}
		defer func() { <-proofRuns }()
		result.Started = time.Now()
	}
	defer func() {
		if len(result.Children) > 0 {
			if err := c.captureRunEvidence(t.Migration.Name, result); err != nil {
				result.Failures = append(result.Failures, err.Error())
			}
		}
		result.Ended = time.Now()
		if len(result.Failures) != 0 {
			result.Retried = false
		}
		if o.ExpectRetries {
			c.say("retry proof ended %s at %s", o.label(), result.Ended.UTC().Format(runTime))
		}
	}()
	label := o.label()
	stageAt := time.Now()
	stage := func(name string) {
		now := time.Now()
		text := fmt.Sprintf("%s from %s to %s (%s)", name, stageAt.UTC().Format(runTime), now.UTC().Format(runTime), now.Sub(stageAt).Round(time.Millisecond))
		result.Stages = append(result.Stages, text)
		c.say("run stages %s: %s", label, text)
		stageAt = now
	}
	fail := func(format string, args ...any) {
		result.Failures = append(result.Failures, label+": "+fmt.Sprintf(format, args...))
	}
	if _, ok := ctx.Deadline(); !ok {
		fail("the run has no absolute deadline")
		return result
	}
	clone, err := c.server.newRun()
	if err != nil {
		fail("%v", err)
		return result
	}
	c = c.on(clone)
	defer func() {
		stage("holder and control cleanup")
		if err := clone.close(); err != nil {
			fail("stop and delete the run's cluster: %v", err)
		}
		stage("cluster stop and delete")
	}()
	result.Notes = append(result.Notes, fmt.Sprintf("%s: ran in the cluster %s (its server log is %s)", label, clone.cluster.name, clone.cluster.log))
	if err := clone.cluster.fill(ctx, prefix); err != nil {
		fail("%v", err)
		return result
	}
	stage("cluster copy")
	if err := clone.begin(ctx); err != nil {
		fail("%v", err)
		return result
	}
	stage("cluster start")
	database := t.Template
	result.Database = database
	control, err := c.server.connect(ctx, database, "application_name="+c.server.prefix+"_control")
	if err != nil {
		fail("%v", err)
		return result
	}
	defer func() {
		cleanup, stop := runCleanupContext(ctx)
		defer stop()
		if err := control.Close(cleanup); err != nil {
			fail("close the run's control connection: %v", err)
		}
	}()
	if o.ControlForTest != nil {
		o.ControlForTest(control)
	}
	drop := t.concurrentDrop()
	build := t.Migration.NonTransactional && drop.Name == ""
	if _, err := control.Exec(ctx, auditSQL(build, t.Dropped.OID)); err != nil {
		fail("install the lock audit (a concurrent build's or drop's audit is an event trigger, which needs a superuser): %v", err)
		return result
	}
	auditOIDs, err := auditObjects(ctx, control)
	if err != nil {
		fail("%v", err)
		return result
	}
	var before string
	if o.keepsHolders() || t.absentDropWithoutEffects() {
		if before, err = schemaFingerprint(ctx, control); err != nil {
			fail("%v", err)
			return result
		}
	}
	var h *holders
	if len(o.Holders) > 0 {
		if h, err = startHolders(ctx, c.server, database, o.Relation, o.Holders); err != nil {
			fail("%v", err)
			return result
		}
		defer func() {
			h.release()
			if err := h.cleanupErr; err != nil {
				fail("release the run's holders: %v", err)
			}
		}()
		held := make([]string, len(h.kinds))
		for i, kind := range h.kinds {
			held[i] = kind + " (as role " + h.roles[i] + ")"
		}
		result.Notes = append(result.Notes, fmt.Sprintf("%s: holders %s on %s in READ COMMITTED, granted before the child started (pids %v)", label, strings.Join(held, " and "), o.Relation.Name, h.pids()))
	}
	stage("audit and holders")
	var p *probes
	if o.Probes {
		p = &probes{ctx: ctx, server: c.server, database: database, relation: o.Relation, run: label,
			reader: readerProbeTimeout(t.Statements, o.Relation.Name, c.runnerTimeout), completion: t.relationCompletion(o.Relation)}
	}
	first := c.watch(ctx, t, database, label, p, h, o)
	stage("child and observation")
	result.Reads = append(result.Reads, first.reads...)
	result.Obligations = append(result.Obligations, first.obligations...)
	result.Children = append(result.Children, first.child)
	result.Probes = append(result.Probes, first.probes...)
	result.Notes = append(result.Notes, first.notes...)
	if first.observe != nil {
		fail("%v", first.observe)
		result.Polls = len(result.Reads)
		if audit, err := readAudit(ctx, control); err != nil {
			fail("retain the failed observation's independent audit: %v", err)
		} else {
			result.Audit = audit
			reduced := reduceTimeline(result.Reads, audit, t.Migration.SQL, result.Obligations...)
			result.Transactions = nameTransactions(label, reduced, t.Catalog, auditOIDs, t.VersionModes, t.Dropped.OID)
			for _, tx := range result.Transactions {
				for _, failure := range tx.ObservationFailures {
					fail("%s", failure)
				}
			}
		}
		return result
	}
	finalCandidates := first.finalCandidates
	retried := false
	if first.child.Application != "" && first.child.Exit == 0 && first.child.Interrupted == "" && !first.watchdog && o.ExpectRetries {
		fail("migration %s: the holders (%s on %s) did not block the migration: the child applied it, but no blocking request on %s was established in this proof, so the required retry proof cannot be made; remedy: if the table is referenced only by a branch that never runs, delete that branch",
			t.Migration.Name, strings.Join(o.Holders, ", "), o.Relation.Name, o.Relation.Name)
	}
	name := t.Migration.Name
	if attempts := slices.DeleteFunc(slices.Clone(first.child.Attempts), func(a childAttempt) bool { return a.Key != "table" }); len(attempts) > 0 {
		fail("the runner's step on its version table %s timed out %d times: the holders blocked the runner's preparation, not the migration", attempts[0].Name, len(attempts))
	}
	switch {
	case first.child.Interrupted != "":
		fail("the child was interrupted, not exhausted: %s", first.child.Interrupted)
	case first.watchdog:
		fail("the holder watchdog ended the holders on %s before the runner exhausted its retry budget", o.Relation.Name)
	case first.child.Exit != 0 && (h == nil || !slices.ContainsFunc(first.child.Attempts, func(a childAttempt) bool {
		return a.Key == "migration" && a.Name == name
	})):
		fail("the migration failed for another reason than a lock wait: %s", first.child.Error)
	case first.child.Exit != 0 && (first.watchdog || h.released || !first.child.exhaustedAttempts(name)):
		fail("the migration failed without a proven terminal retry-budget refusal under the holders: %s", first.child.Error)
	case first.child.Exit != 0:
		retry := readRetry(t, o, first.child)
		retry.attachContention(t, first.contention, h.pids())
		if !retry.boundsKnown() {
			fail("unresolved effective per-attempt lock_timeout: %s", retry.note(label))
		}
		if retry.contendedAttempts() != retry.Attempts {
			fail("missing holder-induced contention: observed %d of %d distinct attempts waiting behind holder pids %v on %s; a runner error and budget refusal alone do not prove a holder blocked the migration",
				retry.contendedAttempts(), retry.Attempts, h.pids(), o.Relation.Name)
		}
		result.Retry = &retry
		if o.ExpectPhase != "" && !slices.Equal(retry.Phases, []string{o.ExpectPhase}) {
			fail("the holders (%s on %s) blocked the migration in its %s phase, not its %s phase", strings.Join(o.Holders, ", "), o.Relation.Name, strings.Join(retry.Phases, " and "), o.ExpectPhase)
		}
		result.Notes = append(result.Notes, retry.note(label))
		finalCandidates, retried = c.restart(ctx, t, &result, control, before, h)
	}
	stage("retry and restart")
	if len(result.Failures) == 0 && result.Children[len(result.Children)-1].Exit == 0 {
		c.checkApplied(ctx, t, &result, control)
		if t.absentDropWithoutEffects() {
			after, err := schemaFingerprint(ctx, control)
			switch {
			case err != nil:
				fail("%v", err)
			case after != before:
				fail("IF EXISTS target %s was read as absent, but the completed child changed the schema", drop.Name)
			default:
				result.Notes = append(result.Notes, fmt.Sprintf("%s: IF EXISTS target %s was absent; the completed child left the schema unchanged", label, drop.Name))
			}
		}
	}
	audit, err := readAudit(ctx, control)
	if err != nil {
		fail("%v", err)
	}
	result.completeCoverage(t.Migration.Version, audit, finalCandidates, retried)
	if result.Retried {
		committed := slices.ContainsFunc(audit, func(a auditRow) bool {
			return a.Version == int64(t.Migration.Version) && a.LockType == "relation"
		})
		buildRequired := build && t.PreservedBuild == nil
		built := buildRequired && slices.ContainsFunc(audit, func(a auditRow) bool { return a.LockType == "index target" })
		if committed && (!buildRequired || built) {
			read := "the commit audit"
			if buildRequired {
				read += " and the index build's event audit"
			} else if t.PreservedBuild != nil {
				read += fmt.Sprintf(" and the preserved index catalog: original oid %d, definition and validity unchanged", t.PreservedBuild.OID)
			} else if drop.Absent {
				read += fmt.Sprintf(" and the catalog: initially absent IF EXISTS target %s is absent after the fresh child; the retry holder blocked the statement's other SQL effects on %s", drop.Name, o.Relation.Name)
			} else if drop.Name != "" {
				read += fmt.Sprintf(" and the catalog: target %s (oid %d) present after the failed child, absent after the fresh child", drop.Name, t.Dropped.OID)
			}
			result.Notes = append(result.Notes, fmt.Sprintf("%s: the fresh child ran the migration's SQL on the same database and committed version %d (read by %s)", label, t.Migration.Version, read))
		} else {
			fail("the fresh child's completion proof is missing: commit audit of version %d=%t, finished build required=%t, finished build=%t", t.Migration.Version, committed, buildRequired, built)
			result.Retried = false
		}
	}
	result.Audit = audit
	result.Polls = len(result.Reads)
	reduced := reduceTimeline(result.Reads, audit, t.Migration.SQL, result.Obligations...)
	result.Transactions = nameTransactions(label, reduced, t.Catalog, auditOIDs, t.VersionModes, t.Dropped.OID)
	for _, tx := range result.Transactions {
		for _, failure := range tx.ObservationFailures {
			fail("%s", failure)
		}
		for _, lock := range tx.Locks {
			if lock.Granted && shareOrStronger(lock.Mode) && lock.Unresolved {
				fail("unresolved hold evidence for child %s pid %d transaction %s on %s: reads %v, observed through %s, no qualifying endpoint",
					tx.Incarnation.Child, tx.PID, tx.Transaction, lock.Relation, tx.UnresolvedReads, clockText(tx.ObservedThrough))
			}
		}
	}
	if !o.ExpectRetries {
		result.retainLongHoldObservations(t.Migration.Name)
	}
	stage("verification and reduction")
	return result
}

func (r *runResult) retainLongHoldObservations(migration string) {
	for _, tx := range r.Transactions {
		var from time.Time
		for _, lock := range tx.Locks {
			if lock.Granted && !lock.Unresolved && shareOrStronger(lock.Mode) && lock.Hold > holdBound &&
				(from.IsZero() || lock.GrantAfter.Before(from)) {
				from = lock.GrantAfter
			}
		}
		if from.IsZero() {
			continue
		}
		grantAfter := from
		if tail := tx.End.Add(-time.Second); from.Before(tail) {
			from = tail
		}
		first := slices.IndexFunc(r.Reads, func(read qualifiedRead) bool { return !read.raw.End.Before(from) })
		if first < 0 {
			continue
		}
		first = max(0, first-1)
		endObserved := tx.EndObserved
		var children []string
		for _, child := range r.Children {
			if child.Application == tx.Incarnation.Child {
				children = append(children, child.Application)
			}
		}
		last := first
		for last < len(r.Reads) && !r.Reads[last].raw.Start.After(tx.End) {
			last++
		}
		if last == first {
			continue
		}
		window := make([]observation, last-first)
		for i := first; i < last; i++ {
			window[i-first] = r.Reads[i].raw
		}
		raw, err := json.Marshal(struct {
			Migration    string              `json:"migration"`
			Database     string              `json:"database"`
			Run          string              `json:"run"`
			Children     []string            `json:"applying_children"`
			Transaction  observedTransaction `json:"transaction"`
			EndObserved  bool                `json:"end_observed"`
			WindowStart  time.Time           `json:"window_start"`
			WindowEnd    time.Time           `json:"window_end"`
			Truncated    bool                `json:"truncated"`
			Observations []observation       `json:"observations"`
		}{
			Migration: migration, Database: r.Database, Run: r.Options.label(), Children: children,
			Transaction: tx, EndObserved: endObserved, WindowStart: window[0].Start,
			WindowEnd: window[len(window)-1].End, Truncated: from.After(grantAfter), Observations: window,
		})
		if err != nil {
			r.Notes = append(r.Notes, fmt.Sprintf("%s: encode hold observations: %v", r.Options.label(), err))
			continue
		}
		r.Notes = append(r.Notes, "raw hold observations: "+string(raw))
	}
}

type retryEvidence struct {
	Migration    string
	Relation     string
	Holders      []string
	Attempts     int
	Exhausted    bool
	Distinct     []childAttempt
	Terminal     childAttempt
	Elapsed      time.Duration
	Phases       []string
	Bounds       []phaseBound
	RunnerLogged []string
	Exit         int
	Contention   []attemptContention
	heldRelation relationInfo
}

type phaseBound struct {
	Attempt int
	Phase   string
	Known   bool
	Bound   time.Duration
	Source  string
}

func (b phaseBound) String() string {
	bound := "unknown"
	if b.Known {
		bound = b.Bound.String()
	}
	return fmt.Sprintf("%s phase under lock_timeout %s (%s)", b.Phase, bound, b.Source)
}

func readRetry(t *target, o runOptions, child childRun) retryEvidence {
	attempts := child.migrationAttempts(t.Migration.Name)
	e := retryEvidence{Migration: t.Migration.Name, Relation: o.Relation.Name, Holders: o.Holders, heldRelation: o.Relation, Attempts: len(attempts), Exhausted: child.exhaustedAttempts(t.Migration.Name), Distinct: attempts, Phases: attemptPhases(attempts), Exit: child.Exit, Elapsed: child.Elapsed}
	if len(child.Attempts) > 0 {
		e.Terminal = child.Attempts[len(child.Attempts)-1]
	}
	for _, a := range attempts {
		e.RunnerLogged = append(e.RunnerLogged, a.LockTimeout)
	}
	for _, attempt := range attempts {
		phase := attempt.Phase
		switch phase {
		case phaseFirstLock, phaseIndexBuild, phaseConcurrentDrop:
			bound, err := time.ParseDuration(attempt.LockTimeout)
			source := "the runner's first lock, as its log names it"
			if phase == phaseIndexBuild {
				source = "this invocation's index build bound, as the runner's log names it"
			} else if phase == phaseConcurrentDrop {
				source = "this invocation's concurrent-drop bound, as the runner's log names it"
			}
			e.Bounds = append(e.Bounds, phaseBound{Attempt: attempt.Attempt, Phase: phase, Known: err == nil, Bound: bound, Source: source})
		case phaseSQL:
			e.Bounds = append(e.Bounds, phaseBound{Attempt: attempt.Attempt, Phase: phase,
				Source: "unresolved request attribution: no independently observed holder-induced contention for this attempt"})
		default:
			e.Bounds = append(e.Bounds, phaseBound{Attempt: attempt.Attempt, Phase: phase,
				Source: fmt.Sprintf("unresolved attempt phase %q", phase)})
		}
	}
	return e
}

func (e *retryEvidence) resolveBounds(t *target) {
	for i := range e.Bounds {
		b := &e.Bounds[i]
		if b.Phase != phaseSQL {
			continue
		}
		b.Known, b.Bound = false, 0
		var candidates []string
		proved := 0
		unexplained := false
		for _, wait := range e.Contention {
			if wait.Attempt != b.Attempt {
				continue
			}
			resolved, explained := e.resolveAttemptBound(t, wait)
			candidates = append(candidates, resolved.Source)
			unexplained = unexplained || !explained
			if resolved.Known {
				proved++
				b.Bound = resolved.Bound
			}
		}
		switch {
		case len(candidates) == 0:
			b.Source = "unresolved request attribution: no independently observed holder-induced contention for this attempt"
		case unexplained || proved != 1:
			b.Source = "unresolved request attribution: observed candidates do not identify exactly one positively bounded request whose 55P03 and 57014 must escape: " + strings.Join(candidates, "; ")
		default:
			b.Known = true
			b.Source = "the unique transparent independently observed request: " + strings.Join(candidates, "; ")
		}
		if !b.Known {
			b.Bound = 0
		}
	}
}

func (e *retryEvidence) resolveAttemptBound(t *target, wait attemptContention) (phaseBound, bool) {
	result := phaseBound{Attempt: wait.Attempt, Phase: phaseSQL}
	relation, ok := t.Catalog.byOID[wait.Relation]
	catalogRow := slices.Equal(e.Holders, []string{holdCatalogRow}) &&
		(wait.LockType == "transactionid" || wait.LockType == "tuple")
	if catalogRow {
		relation, ok = t.Catalog.owner(e.heldRelation.OID)
		catalogRow = ok && e.heldRelation.Kind == "i"
	}
	if !catalogRow && (wait.LockType != "relation" || !ok) {
		result.Source = fmt.Sprintf("observed %s %s on relation oid %d has no typed relation request", wait.LockType, wait.Mode, wait.Relation)
		return result, false
	}
	var candidates []string
	unproved := false
	bounded := true
	for _, statement := range t.Statements {
		if catalogRow && !t.renamesIndex(statement, e.heldRelation.OID) {
			continue
		}
		for _, request := range statement.Requests {
			requested, found := t.Catalog.relation(request.Relation)
			if !found || requested.OID != relation.OID || request.Mode != wait.Mode && !catalogRow || request.Created || request.Inactive {
				continue
			}
			bound := request.Timeout.Duration.String()
			if !request.Timeout.Known {
				bound = "unknown (" + request.Timeout.Reason + ")"
			}
			candidates = append(candidates, fmt.Sprintf("%s on %s under %s (timeout escapes=%t) in %q", modeName(request.Mode), relation.Name, bound, request.TimeoutEscapes, firstLineOf(statement.Text)))
			if !request.TimeoutEscapes {
				unproved = true
			}
			if !request.Timeout.Known || request.Timeout.Duration <= 0 || len(candidates) > 1 && result.Bound != request.Timeout.Duration {
				bounded = false
			}
			result.Bound = request.Timeout.Duration
		}
	}
	if len(candidates) == 0 {
		result.Source = "no typed request explains the observed " + modeName(wait.Mode) + " on " + relation.Name
		return result, false
	}
	result.Known = !unproved && bounded
	result.Source = strings.Join(candidates, "; ")
	return result, bounded
}

func (e retryEvidence) boundsKnown() bool {
	return len(e.Bounds) == e.Attempts && e.Attempts > 0 &&
		!slices.ContainsFunc(e.Bounds, func(bound phaseBound) bool { return !bound.Known || bound.Bound <= 0 })
}

func (e *retryEvidence) attachContention(t *target, waits []retryContention, holders []uint32) {
	e.Contention = contentionAttempts(e.Distinct, waits, holders)
	e.resolveBounds(t)
}

func (e retryEvidence) contendedAttempts() int {
	attempts := map[int]bool{}
	for _, wait := range e.Contention {
		attempts[wait.Attempt] = true
	}
	return len(attempts)
}

func requestConflictsWithHolders(mode string, holders []string) bool {
	if len(holders) == 0 {
		return true
	}
	for _, holder := range holders {
		switch holder {
		case holdRead:
			if mode == "AccessExclusiveLock" {
				return true
			}
		case holdWrite:
			if shareOrStronger(mode) {
				return true
			}
		default:
			return true
		}
	}
	return false
}

func (e retryEvidence) note(label string) string {
	bounds := make([]string, len(e.Bounds))
	for i, b := range e.Bounds {
		bounds[i] = b.String()
	}
	attribution := "not proven blocked by"
	if e.contendedAttempts() == e.Attempts && e.Attempts > 0 {
		attribution = "independently observed blocked by"
	}
	note := fmt.Sprintf("%s: migration %s %s the %s holder on %s: %d attempts, each timed out, in its %s; the runner's log names lock_timeout %s for them (its own setting for the phase, which a migration's SET LOCAL replaces for its SQL); the child exited %d",
		label, e.Migration, attribution, strings.Join(e.Holders, " and "), e.Relation, e.Attempts, strings.Join(slices.Compact(bounds), "; "), strings.Join(slices.Compact(slices.Clone(e.RunnerLogged)), ", "), e.Exit)
	note += fmt.Sprintf("; terminal reason: %s; timed-out attempts, diagnoses and pauses spent %s of %s (remaining %s); elapsed wall time %s",
		e.Terminal.Message, e.Terminal.Spent, e.Terminal.Budget, max(time.Duration(0), e.Terminal.Budget-e.Terminal.Spent), e.Elapsed.Round(time.Millisecond))
	for _, a := range e.Distinct {
		var effective []string
		for _, b := range e.Bounds {
			if b.Attempt == a.Attempt {
				effective = append(effective, b.String())
			}
		}
		note += fmt.Sprintf("; distinct attempt %d in %s: effective bounds %s, runner lock_timeout %s, spent %s, remaining %s of %s",
			a.Attempt, a.Phase, strings.Join(effective, "; "), a.LockTimeout, a.Spent, max(time.Duration(0), a.Budget-a.Spent), a.Budget)
		observed := false
		for _, wait := range e.Contention {
			if wait.Attempt != a.Attempt {
				continue
			}
			observed = true
			note += fmt.Sprintf(", observed %s %s wait by pid %d transaction %s behind holder pid %d on relation oid %d",
				wait.LockType, wait.Mode, wait.PID, wait.Transaction, wait.Holder, wait.Relation)
		}
		if !observed {
			note += ", no independently observed holder-induced contention"
		}
	}
	if slices.Equal(e.Phases, []string{phaseFirstLock}) {
		note += "; the runner's SHARE UPDATE EXCLUSIVE first lock timed out before the runner sent the migration's SQL, which ran in none of these attempts"
	}
	return note
}

func (c *checker) restart(ctx context.Context, t *target, result *runResult, control *pgx.Conn, before string, h *holders) (candidates []finalIdentityCandidate, retried bool) {
	label := result.Options.label()
	failures := len(result.Failures)
	fail := func(format string, args ...any) {
		result.Failures = append(result.Failures, label+": "+fmt.Sprintf(format, args...))
	}
	var rows int
	if err := control.QueryRow(ctx, "select pg_catalog.count(*) from public."+versionTable+" where version operator(pg_catalog.=) $1::pg_catalog.int8", t.Migration.Version).Scan(&rows); err != nil {
		fail("read the version table after the failed child: %v", err)
		return
	}
	if rows != 0 {
		fail("the failed child left %d rows of version %d in %s", rows, t.Migration.Version, versionTable)
	}
	if !t.Migration.NonTransactional {
		after, err := schemaFingerprint(ctx, control)
		if err != nil {
			fail("%v", err)
			return
		}
		if after != before {
			fail("the failed child left a change of the schema behind")
		}
	}
	drop := t.concurrentDrop()
	if drop.Name != "" && !drop.Absent {
		var present bool
		if err := control.QueryRow(ctx, "select exists (select 1 from pg_catalog.pg_index where indexrelid operator(pg_catalog.=) $1::pg_catalog.oid)", t.Dropped.OID).Scan(&present); err != nil {
			fail("read concurrent-drop target %s (oid %d) after the failed child: %v", drop.Name, t.Dropped.OID, err)
			return
		}
		if !present {
			fail("the failed child left no original concurrent-drop target %s (oid %d); a fresh IF EXISTS drop would prove nothing", drop.Name, t.Dropped.OID)
			return
		}
	}
	if t.PreservedBuild != nil {
		if err := t.PreservedBuild.verify(ctx, control); err != nil {
			fail("verify the preserved index before releasing the retry holder: %v", err)
			return
		}
	}
	if len(result.Failures) != failures {
		return
	}
	h.release()
	restarted := c.watch(ctx, t, result.Database, label+" restart", nil, nil, runOptions{})
	result.Reads = append(result.Reads, restarted.reads...)
	result.Obligations = append(result.Obligations, restarted.obligations...)
	result.Notes = append(result.Notes, restarted.notes...)
	result.Children = append(result.Children, restarted.child)
	if restarted.observe != nil {
		fail("%v", restarted.observe)
		return
	}
	if restarted.child.Exit != 0 {
		fail("a fresh child on the same database, once the holders were released, did not complete: %s", restarted.child.Error)
		return
	}
	candidates, retried = restarted.finalCandidates, len(result.Failures) == failures
	left := "no change of the schema"
	if drop.Name != "" && !drop.Absent {
		left = fmt.Sprintf("the original concurrent-drop target %s (oid %d) present, possibly INVALID", drop.Name, t.Dropped.OID)
	} else if t.PreservedBuild != nil {
		left = fmt.Sprintf("the original valid index %s (oid %d), with its definition unchanged", t.PreservedBuild.Name, t.PreservedBuild.OID)
	} else if drop.Absent {
		left = fmt.Sprintf("its called-code state for the fresh child to retry (IF EXISTS target %s was initially absent)", drop.Name)
	} else if t.Migration.NonTransactional {
		left = "its partial concurrent-build state for the fresh child to retry"
	}
	result.Notes = append(result.Notes, fmt.Sprintf("%s: the failed child left no row of version %d and %s; once the holders were released, a fresh child on the same database completed", label, t.Migration.Version, left))
	return candidates, retried
}

func (c *checker) checkApplied(ctx context.Context, t *target, result *runResult, control *pgx.Conn) {
	label := result.Options.label()
	recorded := t.Migration.RecordedIdentity()
	var rows, complete int
	if err := control.QueryRow(ctx, `select pg_catalog.count(*), pg_catalog.count(*) filter (
		where name operator(pg_catalog.=) $2::pg_catalog.text and checksum operator(pg_catalog.=) $3::pg_catalog.text
			and applied_checksum operator(pg_catalog.=) $4::pg_catalog.text and applied_at is not null)
		from public.`+versionTable+` where version operator(pg_catalog.=) $1::pg_catalog.int8`, t.Migration.Version, recorded.Name, recorded.Checksum, t.Migration.Checksum).Scan(&rows, &complete); err != nil {
		result.Failures = append(result.Failures, fmt.Sprintf("%s: read the version table: %v", label, err))
		return
	}
	if rows != 1 || complete != 1 {
		result.Failures = append(result.Failures, fmt.Sprintf("%s: the version table holds %d rows of version %d, %d of them complete (recording %s, applied text sha256:%s); want exactly one complete row",
			label, rows, t.Migration.Version, complete, recorded, t.Migration.Checksum))
	}
	if t.PreservedBuild != nil {
		if err := t.PreservedBuild.verify(ctx, control); err != nil {
			result.Failures = append(result.Failures, fmt.Sprintf("%s: verify the preserved index after the fresh child: %v", label, err))
		}
		var definition string
		if err := control.QueryRow(ctx, "select pg_catalog.pg_get_indexdef($1)", t.PreservedBuild.OID).Scan(&definition); err != nil {
			result.Failures = append(result.Failures, fmt.Sprintf("%s: read the completed preserved index's definition: %v", label, err))
		} else if definition != t.PreservedBuild.Definition {
			result.Failures = append(result.Failures, fmt.Sprintf("%s: the preserved index's definition changed from %q to %q", label, t.PreservedBuild.Definition, definition))
		}
	}
	if !t.Migration.NonTransactional {
		return
	}
	if drop := t.concurrentDrop(); drop.Name != "" {
		var present bool
		if err := control.QueryRow(ctx, `select pg_catalog.to_regclass($1) is not null
			or exists (select 1 from pg_catalog.pg_class where oid operator(pg_catalog.=) $2::pg_catalog.oid)`, drop.Name, t.Dropped.OID).Scan(&present); err != nil {
			result.Failures = append(result.Failures, fmt.Sprintf("%s: read completed concurrent-drop target %s: %v", label, drop.Name, err))
		} else if present {
			result.Failures = append(result.Failures, fmt.Sprintf("%s: the concurrent drop completed but target %s (original oid %d) is still present", label, drop.Name, t.Dropped.OID))
		} else {
			result.Notes = append(result.Notes, fmt.Sprintf("%s: the catalog confirms concurrent-drop target %s (original oid %d) is absent", label, drop.Name, t.Dropped.OID))
		}
		return
	}
	var invalid string
	if err := control.QueryRow(ctx, `select coalesce(pg_catalog.string_agg(i.indexrelid::pg_catalog.regclass::pg_catalog.text, ', '), '')
		from pg_catalog.pg_index i join pg_catalog.pg_class c on c.oid operator(pg_catalog.=) i.indexrelid
		join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) c.relnamespace
		where not i.indisvalid and not (n.nspname operator(pg_catalog.=) any(array['pg_catalog', 'information_schema']::pg_catalog.name[]))
			and n.nspname operator(pg_catalog.!~) '^pg_toast'`).Scan(&invalid); err != nil {
		result.Failures = append(result.Failures, fmt.Sprintf("%s: read the indexes left invalid: %v", label, err))
		return
	}
	if invalid != "" {
		result.Failures = append(result.Failures, fmt.Sprintf("%s: the concurrent build completed but left INVALID: %s", label, invalid))
	}
}

func auditObjects(ctx context.Context, conn *pgx.Conn) (map[uint32]bool, error) {
	rows, err := conn.Query(ctx, `with audit as (select c.oid, c.reltoastrelid from pg_catalog.pg_class c
		where c.oid operator(pg_catalog.=) pg_catalog.to_regclass($1::pg_catalog.text))
		select oid from audit
		union select reltoastrelid from audit where reltoastrelid operator(pg_catalog.<>) 0::pg_catalog.oid
		union select i.indexrelid from pg_catalog.pg_index i join audit
			on i.indrelid operator(pg_catalog.=) audit.oid or i.indrelid operator(pg_catalog.=) audit.reltoastrelid`, "public."+auditTable)
	if err != nil {
		return nil, fmt.Errorf("read the audit's relations: %w", err)
	}
	oids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		return nil, fmt.Errorf("read the audit's relations: %w", err)
	}
	set := map[uint32]bool{}
	for _, oid := range oids {
		set[oid] = true
	}
	return set, nil
}

func schemaFingerprint(ctx context.Context, conn *pgx.Conn) (string, error) {
	var digest string
	err := conn.QueryRow(ctx, `select pg_catalog.md5(coalesce(pg_catalog.string_agg(part, ',' order by part), '')) from (
		select pg_catalog.concat_ws(':', 'c', c.oid::pg_catalog.text, c.relname::pg_catalog.text, c.relkind::pg_catalog.text, c.relnatts::pg_catalog.text) as part
			from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) c.relnamespace
			where not (n.nspname operator(pg_catalog.=) any(array['pg_catalog', 'information_schema']::pg_catalog.name[]))
				and n.nspname operator(pg_catalog.!~) '^pg_toast'
		union all select pg_catalog.concat_ws(':', 'a', a.attrelid::pg_catalog.text, a.attname::pg_catalog.text, a.atttypid::pg_catalog.text, a.attnotnull::pg_catalog.text, a.attisdropped::pg_catalog.text)
			from pg_catalog.pg_attribute a join pg_catalog.pg_class c on c.oid operator(pg_catalog.=) a.attrelid
			join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) c.relnamespace
			where a.attnum operator(pg_catalog.>) 0::pg_catalog.int2
				and not (n.nspname operator(pg_catalog.=) any(array['pg_catalog', 'information_schema']::pg_catalog.name[]))
				and n.nspname operator(pg_catalog.!~) '^pg_toast'
		union all select pg_catalog.concat_ws(':', 't', t.tgrelid::pg_catalog.text, t.tgname::pg_catalog.text, t.tgenabled::pg_catalog.text)
			from pg_catalog.pg_trigger t where not t.tgisinternal
		union all select pg_catalog.concat_ws(':', 'k', k.conrelid::pg_catalog.text, k.conname::pg_catalog.text, k.contype::pg_catalog.text, k.convalidated::pg_catalog.text)
			from pg_catalog.pg_constraint k join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) k.connamespace
			where not (n.nspname operator(pg_catalog.=) any(array['pg_catalog', 'information_schema']::pg_catalog.name[]))
		union all select pg_catalog.concat_ws(':', 'p', p.oid::pg_catalog.text, p.proname::pg_catalog.text, pg_catalog.md5(p.prosrc))
			from pg_catalog.pg_proc p join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) p.pronamespace
			where not (n.nspname operator(pg_catalog.=) any(array['pg_catalog', 'information_schema']::pg_catalog.name[]))
		union all select pg_catalog.concat_ws(':', 'i', i.indexrelid::pg_catalog.text, i.indisvalid::pg_catalog.text, i.indisready::pg_catalog.text)
			from pg_catalog.pg_index i join pg_catalog.pg_class c on c.oid operator(pg_catalog.=) i.indexrelid
			join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) c.relnamespace
			where not (n.nspname operator(pg_catalog.=) any(array['pg_catalog', 'information_schema']::pg_catalog.name[]))
				and n.nspname operator(pg_catalog.!~) '^pg_toast'
	) parts`).Scan(&digest)
	if err != nil {
		return "", fmt.Errorf("digest the schema: %w", err)
	}
	return digest, nil
}
