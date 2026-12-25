package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const lockNotAvailable = "55P03"

// observationWindow is how long a judged run's holders stay where the migration waits for nothing.
const observationWindow = 5 * time.Second

type releasePolicy int

const (
	// releaseAtExit keeps the holders until the runner exits: a retry proof's.
	releaseAtExit releasePolicy = iota
	// releaseAfterAttempt ends the holders once the migration's first wait has ended or the probes
	// queued behind it are recorded: every rule reads one attempt.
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

func attemptPhase(reason string) string {
	switch {
	case strings.Contains(reason, "(the first lock's "):
		return phaseFirstLock
	case strings.Contains(reason, "(the index build's "):
		return phaseIndexBuild
	case strings.Contains(reason, "(the concurrent drop's "):
		return phaseConcurrentDrop
	}
	return phaseSQL
}

type runOptions struct {
	Kind              string
	Relation          relationInfo
	Holders           []string
	Probes            bool
	Policy            releasePolicy
	ReleaseAfter      time.Duration
	IndexBuildTimeout time.Duration
	RetryBudget       time.Duration
	ExpectRetries     bool
	ExpectPhase       string
}

func (o runOptions) budget() time.Duration {
	return cmp.Or(o.RetryBudget, pgmigrate.LockTimeoutRetryBudget)
}

// keepsHolders reports whether the run's holders stay until its runner exits, which no verdict times.
func (o runOptions) keepsHolders() bool { return len(o.Holders) > 0 && o.Policy == releaseAtExit }

func (o runOptions) label() string {
	if o.Relation.Name == "" {
		return o.Kind
	}
	return o.Kind + " " + o.Relation.Name
}

type childAttempt struct {
	Key         string
	Name        string
	Attempt     int
	LockTimeout string
	Reason      string
	Phase       string
	Message     string
	Spent       time.Duration
	Budget      time.Duration
	Pause       time.Duration
	BudgetValid bool
}

type childRun struct {
	Label             string
	Application       string
	IndexBuildTimeout time.Duration
	RetryBudget       time.Duration
	Exit              int
	Elapsed           time.Duration
	Interrupted       string
	Attempts          []childAttempt
	Error             string
	Output            string
}

func (c childRun) budget() time.Duration {
	return cmp.Or(c.RetryBudget, pgmigrate.LockTimeoutRetryBudget)
}

// settings names the runner's own settings in the child: production's, but for a retry proof's.
func (c childRun) settings() string {
	whose := "production's settings"
	if c.IndexBuildTimeout != 0 || c.RetryBudget != 0 {
		whose = "the proof's settings"
	}
	return fmt.Sprintf("%s (lock_timeout %s, concurrent index bound %s, retry budget %s)",
		whose, pgmigrate.LockTimeout, cmp.Or(c.IndexBuildTimeout, pgmigrate.IndexBuildLockTimeout), c.budget())
}

func (c childRun) migrationAttempts(name string) []childAttempt {
	var attempts []childAttempt
	for _, a := range c.Attempts {
		if a.Key == "migration" && a.Name == name && !slices.ContainsFunc(attempts, func(previous childAttempt) bool {
			return previous.Attempt == a.Attempt
		}) {
			attempts = append(attempts, a)
		}
	}
	return attempts
}

const (
	retryPauseMessage     = "pgmigrate: a migration gave up waiting for a lock; after its pause the runner tries it again, unless the pause takes the run's timed-out attempts and pauses past its retry budget"
	retryBudgetMessage    = "pgmigrate: a migration gave up waiting for a lock on its last attempt; the next pause would take the run's timed-out attempts and pauses past its retry budget, so the runner fails"
	retryOvershootMessage = "pgmigrate: a migration gave up waiting for a lock on its last attempt; the pause after it took the run's timed-out attempts and pauses past its retry budget, so the runner fails"
)

func (c childRun) exhaustedAttempts(name string) bool {
	attempts := c.migrationAttempts(name)
	if c.Exit <= 0 || c.Interrupted != "" || len(attempts) < 3 || len(c.Attempts) == 0 {
		return false
	}
	last := c.Attempts[len(c.Attempts)-1]
	if last.Key != "migration" || last.Name != name ||
		!strings.HasSuffix(c.Error, fmt.Sprintf("after %d attempts: %s", last.Attempt, last.Reason)) {
		return false
	}
	pause := pgmigrate.LockTimeoutRetryPause
	var spent time.Duration
	number := 0
	for i, a := range c.Attempts {
		bound, err := time.ParseDuration(a.LockTimeout)
		reason := a.Reason
		if a.Key != "migration" || a.Name != name || !a.BudgetValid ||
			a.Budget != c.budget() || a.Spent < spent ||
			err != nil || bound <= 0 || !strings.Contains(reason, "migration "+name+" gave up waiting for ") {
			return false
		}
		lockFailure := strings.Contains(reason, "SQLSTATE "+lockNotAvailable)
		if !lockFailure {
			lockFailure = strings.Contains(reason, "when the lock watch cancelled the wait, which would have taken the run's timed-out attempts and pauses past its retry budget of "+a.Budget.String()) &&
				strings.Contains(reason, "the run's retry budget is spent") && strings.Contains(reason, "SQLSTATE 57014")
		}
		if !lockFailure {
			return false
		}
		terminal := i == len(c.Attempts)-1
		if a.Attempt == number {
			if !terminal || a.Message != retryOvershootMessage || i == 0 {
				return false
			}
			previous := c.Attempts[i-1]
			if previous.Message != retryPauseMessage || a.Reason != previous.Reason ||
				a.LockTimeout != previous.LockTimeout || a.Spent < a.Budget {
				return false
			}
		} else {
			if a.Attempt != number+1 {
				return false
			}
			number = a.Attempt
			switch a.Message {
			case retryPauseMessage:
				if terminal || a.Pause != pause || a.Spent+pause > a.Budget {
					return false
				}
			case retryBudgetMessage:
				if !terminal || a.Spent+pause < a.Budget {
					return false
				}
			default:
				return false
			}
			pause = min(2*pause, pgmigrate.LockTimeoutRetryPauseMax)
		}
		spent = a.Spent
	}
	return number == len(attempts)
}

func attemptPhases(attempts []childAttempt) []string {
	var phases []string
	for _, a := range attempts {
		if !slices.Contains(phases, a.Phase) {
			phases = append(phases, a.Phase)
		}
	}
	return phases
}

type runResult struct {
	Options      runOptions
	Started      time.Time
	Ended        time.Time
	Database     string
	Children     []childRun
	Polls        int
	Transactions []observedTransaction
	Audit        []auditRow
	Probes       []probeResult
	Notes        []string
	Failures     []string
	Retry        *retryEvidence
	Retried      bool
}

type target struct {
	Migration    pgmigrate.Migration
	Set          string
	Template     string
	Statements   []pgmigrate.StatementLock
	Catalog      catalog
	Dropped      relationInfo
	VersionModes map[string]bool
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

type child struct {
	done chan struct{}
	run  childRun
}

func (c *checker) startChild(ctx context.Context, label, database, application, set string, o runOptions) (*child, error) {
	cmd := exec.CommandContext(ctx, c.applyBinary, "--set", set,
		"--index-build-timeout", o.IndexBuildTimeout.String(), "--retry-budget", o.RetryBudget.String())
	cmd.Env = append(os.Environ(), databaseURLVariable+"="+c.server.databaseURL(database, "application_name="+application))
	output := &bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start the apply child %s: %w", label, err)
	}
	started := time.Now()
	ch := &child{done: make(chan struct{}), run: childRun{Label: label, Application: application, IndexBuildTimeout: o.IndexBuildTimeout, RetryBudget: o.RetryBudget}}
	go func() {
		err := cmd.Wait()
		ch.run.Elapsed = time.Since(started)
		if ctx.Err() != nil {
			ch.run.Interrupted = ctx.Err().Error()
		}
		ch.run.Exit = cmd.ProcessState.ExitCode()
		if err != nil && ch.run.Exit == 0 {
			ch.run.Exit = -1
		}
		ch.run.Output = output.String()
		ch.run.Attempts, ch.run.Error = readChildLog(ch.run.Output)
		if ch.run.Exit != 0 && ch.run.Error == "" {
			ch.run.Error = fmt.Sprintf("the child exited %d (%v) and logged no error", ch.run.Exit, err)
		}
		close(ch.done)
	}()
	return ch, nil
}

func readChildLog(output string) ([]childAttempt, string) {
	var attempts []childAttempt
	var final string
	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		var line struct {
			Message     string          `json:"msg"`
			Error       string          `json:"error"`
			Migration   string          `json:"migration"`
			Table       string          `json:"table"`
			Attempt     int             `json:"attempt"`
			LockTimeout string          `json:"lock_timeout"`
			Reason      string          `json:"reason"`
			Spent       json.RawMessage `json:"spent"`
			Budget      json.RawMessage `json:"budget"`
			Pause       json.RawMessage `json:"pause"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) != nil {
			continue
		}
		if line.Message == applyFailed {
			final = line.Error
			continue
		}
		if line.Attempt <= 0 {
			continue
		}
		a := childAttempt{Attempt: line.Attempt, LockTimeout: line.LockTimeout, Reason: line.Reason,
			Phase: attemptPhase(line.Reason), Message: line.Message}
		if line.Migration != "" {
			a.Key, a.Name = "migration", line.Migration
		} else if line.Table != "" {
			a.Key, a.Name = "table", line.Table
		}
		var spent, budget, pause time.Duration
		if len(line.Spent) > 0 && json.Unmarshal(line.Spent, &spent) == nil &&
			len(line.Budget) > 0 && json.Unmarshal(line.Budget, &budget) == nil {
			a.Spent, a.Budget = spent, budget
			a.BudgetValid = a.Spent > 0 && a.Budget > 0
		}
		if len(line.Pause) > 0 && json.Unmarshal(line.Pause, &pause) == nil {
			a.Pause = pause
		}
		attempts = append(attempts, a)
	}
	if scanner.Err() != nil {
		return attempts, ""
	}
	return attempts, final
}

type holders struct {
	conns    []*pgx.Conn
	kinds    []string
	roles    []string
	released bool
}

func holderStatement(kind string, relation relationInfo) (string, bool) {
	switch kind {
	case holdRead:
		return "select from " + relation.Name + " limit 0", true
	case holdWrite:
		switch relation.Kind {
		case "r", "p", "f", "v":
			return "lock table " + relation.Name + " in row exclusive mode", true
		case "S":
			return fmt.Sprintf("select nextval(%d::oid::regclass)", relation.OID), true
		}
		return "", false
	case holdAccessExclusive:
		switch relation.Kind {
		case "r", "p", "f", "v":
			return "lock table " + relation.Name + " in access exclusive mode", true
		case "m":
			return "refresh materialized view " + relation.Name + " with no data", true
		case "S":
			return "alter sequence " + relation.Name + " owner to " + pgx.Identifier{relation.OwnerRole}.Sanitize(), true
		}
		return "", false
	case holdCatalogRow:
		switch relation.Kind {
		case "i", "I":
			return fmt.Sprintf("select from pg_catalog.pg_class where oid = %d for update", relation.OID), true
		}
		return "", false
	}
	return "", false
}

func startHolders(ctx context.Context, s *server, database string, relation relationInfo, kinds []string) (*holders, error) {
	h := &holders{}
	for _, kind := range kinds {
		statement, ok := holderStatement(kind, relation)
		if !ok {
			continue
		}
		conn, err := s.connect(ctx, database, "application_name="+s.prefix+"_holder")
		if err != nil {
			h.release()
			return nil, err
		}
		h.conns, h.kinds = append(h.conns, conn), append(h.kinds, kind)
		if _, err := conn.Exec(ctx, "begin isolation level read committed"); err != nil {
			h.release()
			return nil, fmt.Errorf("begin the %s holder on %s: %w", kind, relation.Name, err)
		}
		var role string
		if err := conn.QueryRow(ctx, "select current_user::text").Scan(&role); err != nil {
			h.release()
			return nil, fmt.Errorf("read the role of the %s holder on %s: %w", kind, relation.Name, err)
		}
		h.roles = append(h.roles, role)
		if _, err := conn.Exec(ctx, statement); err != nil {
			h.release()
			return nil, fmt.Errorf("the %s holder on %s, as role %s: %s: %w", kind, relation.Name, role, statement, err)
		}
	}
	return h, nil
}

func (h *holders) pids() []uint32 {
	pids := make([]uint32, len(h.conns))
	for i, conn := range h.conns {
		pids[i] = conn.PgConn().PID()
	}
	return pids
}

func (h *holders) release() {
	if h == nil || h.released {
		return
	}
	h.released = true
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, conn := range h.conns {
		_, _ = conn.Exec(ctx, "rollback")
		_ = conn.Close(ctx)
	}
}

type probeRun struct {
	result     probeResult
	pid        int32
	start, end time.Time
	terminal   bool
}

type probes struct {
	ctx            context.Context
	server         *server
	database       string
	relation       relationInfo
	run            string
	reader         time.Duration
	mu             sync.Mutex
	running        map[int32]bool
	runs           []probeRun
	all            sync.WaitGroup
	sent, inFlight int
}

func (p *probes) pids() []int32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	pids := make([]int32, 0, len(p.running))
	for pid := range p.running {
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	return pids
}

func (p *probes) kinds() []string {
	kinds := []string{holdRead}
	if _, ok := holderStatement(holdWrite, p.relation); ok {
		kinds = append(kinds, holdWrite)
	}
	return kinds
}

func (p *probes) startQueued(tx transactionKey) {
	for _, kind := range p.kinds() {
		p.mu.Lock()
		p.sent++
		p.inFlight++
		p.mu.Unlock()
		p.all.Add(1)
		go func() {
			defer p.all.Done()
			defer func() {
				p.mu.Lock()
				p.inFlight--
				p.mu.Unlock()
			}()
			conn, err := p.connect()
			if err != nil {
				p.record(probeRun{result: p.failed(kind, "queued", tx, err)})
				return
			}
			defer func() { _ = conn.Close(context.Background()) }()
			_, _ = p.probe(conn, kind, "queued", tx, false)
		}()
	}
}

func (p *probes) queuedRecorded() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sent > 0 && p.inFlight == 0
}

func (p *probes) startLoops(tx transactionKey, ended <-chan struct{}) {
	for _, kind := range p.kinds() {
		p.all.Add(1)
		go func() {
			defer p.all.Done()
			conn, err := p.connect()
			if err != nil {
				p.record(probeRun{result: p.failed(kind, "granted", tx, err)})
				return
			}
			defer func() { _ = conn.Close(context.Background()) }()
			p.loop(conn, kind, tx, ended)
		}()
	}
}

func (p *probes) loop(conn *pgx.Conn, kind string, tx transactionKey, ended <-chan struct{}) {
	lastTimedOut := false
	for {
		if p.ctx.Err() != nil {
			return
		}
		terminal := false
		select {
		case <-ended:
			if !lastTimedOut {
				return
			}
			terminal = true
		default:
		}
		timedOut, err := p.probe(conn, kind, "granted", tx, terminal)
		if err != nil || terminal {
			return
		}
		lastTimedOut = timedOut
	}
}

func (p *probes) connect() (*pgx.Conn, error) {
	return p.server.connect(p.ctx, p.database, "application_name="+p.server.prefix+"_probe")
}

func (p *probes) timeout(kind string) time.Duration {
	if kind == holdRead {
		return p.reader
	}
	return writeBound
}

func (p *probes) failed(kind, trigger string, tx transactionKey, err error) probeResult {
	return probeResult{Run: p.run, Relation: p.relation.Name, Kind: kind, Trigger: trigger, Transaction: tx.transaction, LockTimeout: p.timeout(kind), Err: err.Error()}
}

func (p *probes) probe(conn *pgx.Conn, kind, trigger string, tx transactionKey, terminal bool) (bool, error) {
	statement, _ := holderStatement(kind, p.relation)
	timeout := p.timeout(kind)
	if _, err := conn.Exec(p.ctx, fmt.Sprintf("begin isolation level read committed; set local lock_timeout = %d", timeout.Milliseconds())); err != nil {
		result := p.failed(kind, trigger, tx, err)
		p.record(probeRun{result: result, terminal: terminal})
		return false, err
	}
	pid := int32(conn.PgConn().PID())
	p.mu.Lock()
	p.running[pid] = true
	p.mu.Unlock()
	start := time.Now()
	_, err := conn.Exec(p.ctx, statement)
	took := time.Since(start)
	p.mu.Lock()
	delete(p.running, pid)
	p.mu.Unlock()
	_, rollbackErr := conn.Exec(context.WithoutCancel(p.ctx), "rollback")
	result := probeResult{Run: p.run, Relation: p.relation.Name, Kind: kind, Trigger: trigger, Transaction: tx.transaction, LockTimeout: timeout, Took: took}
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
	case errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable:
		result.TimedOut = true
	case p.ctx.Err() != nil:
		return result.TimedOut, p.ctx.Err()
	default:
		result.Err = err.Error()
	}
	if rollbackErr != nil {
		err = errors.Join(err, rollbackErr)
		result.Err = err.Error()
	}
	p.record(probeRun{result: result, pid: pid, start: start, end: start.Add(took), terminal: terminal})
	if result.Err != "" {
		return result.TimedOut, err
	}
	return result.TimedOut, nil
}

func (p *probes) record(run probeRun) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runs = append(p.runs, run)
}

func (p *probes) results(polls []observation) []probeResult {
	p.all.Wait()
	results := make([]probeResult, len(p.runs))
	for i, run := range p.runs {
		results[i] = run.result
		if run.pid != 0 {
			for _, o := range polls {
				if !o.Client.Before(run.start) && !o.Client.After(run.end.Add(pollInterval)) && slices.Contains(o.WaitingProbes, run.pid) {
					results[i].ObservedWaiting = true
					break
				}
			}
		}
		if run.terminal && (results[i].ObservedWaiting || results[i].TimedOut || results[i].Err != "") {
			results[i].Transaction = ""
		}
	}
	return results
}

type watched struct {
	child    childRun
	polls    []observation
	probes   []probeResult
	notes    []string
	waitAt   time.Time
	watchdog bool
	observe  error
}

func (c *checker) watch(ctx context.Context, t *target, database, label string, p *probes, h *holders, o runOptions) watched {
	var w watched
	observer, err := c.server.connect(ctx, database, "application_name="+c.server.prefix+"_observer")
	if err != nil {
		w.observe = err
		return w
	}
	defer observer.Close(context.WithoutCancel(ctx))
	application := c.server.nextName("a")
	childCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	started := time.Now()
	ch, err := c.startChild(childCtx, label, database, application, t.Set, o)
	if err != nil {
		w.observe = err
		return w
	}
	patience := holderPatience(t.Statements, c.runnerTimeout, o)
	interval := pollInterval
	if o.ExpectRetries {
		interval = proofPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	queuedFor := map[transactionKey]bool{}
	loops := map[transactionKey]chan struct{}{}
	identities := transactionIdentities{}
	attemptOver := false
	for exited := false; !exited; {
		select {
		case <-ch.done:
			exited = true
		case <-ticker.C:
		case <-ctx.Done():
			cancel()
			<-ch.done
			w.child = ch.run
			w.observe = ctx.Err()
			return w
		}
		var pids []int32
		if p != nil {
			pids = p.pids()
		}
		poll, err := observe(ctx, observer, application, pids, t.Dropped.OID)
		samples := [2]observation{poll}
		count := 1
		if err == nil && unconfirmedDropHold(poll, t.Dropped.OID) {
			samples[1], err = observe(ctx, observer, application, pids, t.Dropped.OID)
			if err != nil {
				w.polls = append(w.polls, poll)
			}
			count++
		}
		if err != nil {
			w.observe = err
			cancel()
			<-ch.done
			break
		}
		for _, sample := range samples[:count] {
			w.polls = append(w.polls, sample)
			waits := slices.ContainsFunc(sample.Locks, func(row lockRow) bool { return !row.Granted })
			if waits && w.waitAt.IsZero() {
				w.waitAt = time.Now()
			}
			attemptOver = !w.waitAt.IsZero() && !waits
			if p == nil {
				continue
			}
			present := map[transactionKey]bool{}
			txIDs := sample.transactionIDs()
			aliases := identities.readResolved(sample, txIDs)
			for i, row := range sample.Locks {
				key := resolvedTransactionKey(row, txIDs[i], aliases, i)
				present[key] = true
				identified := !clearedTransaction(key.transaction)
				if !row.Granted {
					if identified && !queuedFor[key] {
						queuedFor[key] = true
						p.startQueued(key)
					}
					continue
				}
				if !identified || row.LockType != "relation" || !shareOrStronger(row.Mode) || loops[key] != nil {
					continue
				}
				if owner, ok := t.Catalog.owner(row.Relation); ok && owner.Name == p.relation.Name {
					loops[key] = make(chan struct{})
					p.startLoops(key, loops[key])
				}
			}
			for key, ended := range loops {
				if !present[key] && ended != nil {
					close(ended)
					loops[key] = nil
				}
			}
		}
		if h != nil && !h.released {
			switch {
			case o.Policy == releaseAfterAttempt && (attemptOver || p.queuedRecorded() || w.waitAt.IsZero() && time.Since(started) > observationWindow):
				h.release()
				w.notes = append(w.notes, fmt.Sprintf("%s: holders released %s after the child started: the first attempt's wait was over (%t), the probes queued behind it were recorded (%t), or it had waited for nothing for %s",
					label, time.Since(started).Round(time.Millisecond), attemptOver, p.queuedRecorded(), observationWindow))
			case o.Policy == releaseAfterWait && !w.waitAt.IsZero() && time.Since(w.waitAt) >= o.ReleaseAfter:
				h.release()
				w.notes = append(w.notes, fmt.Sprintf("%s: holders released %s after the first observed wait", label, time.Since(w.waitAt).Round(time.Millisecond)))
			case o.Policy == releaseAtExit && time.Since(started) > patience:
				h.release()
				w.watchdog = true
				w.notes = append(w.notes, fmt.Sprintf("%s: holder watchdog released holders after %s, longer than the run's retry budget and one more attempt at the largest known bound: a wait with no bound", label, patience))
			}
		}
	}
	for key, ended := range loops {
		if ended != nil {
			close(ended)
			loops[key] = nil
		}
	}
	w.child = ch.run
	if p != nil {
		w.probes = p.results(w.polls)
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

func (c *checker) run(ctx context.Context, t *target, o runOptions) (result runResult) {
	result = runResult{Options: o, Started: time.Now()}
	defer func() { result.Ended = time.Now() }()
	label := o.label()
	fail := func(format string, args ...any) {
		result.Failures = append(result.Failures, label+": "+fmt.Sprintf(format, args...))
	}
	database := c.server.nextName("c")
	result.Database = database
	if err := c.server.create(ctx, database, t.Template); err != nil {
		fail("%v", err)
		return result
	}
	defer func() {
		if err := c.server.drop(context.WithoutCancel(ctx), database); err != nil {
			result.Notes = append(result.Notes, label+": "+err.Error())
		}
	}()
	control, err := c.server.connect(ctx, database, "application_name="+c.server.prefix+"_control")
	if err != nil {
		fail("%v", err)
		return result
	}
	defer control.Close(context.WithoutCancel(ctx))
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
		defer h.release()
		held := make([]string, len(h.kinds))
		for i, kind := range h.kinds {
			held[i] = kind + " (as role " + h.roles[i] + ")"
		}
		result.Notes = append(result.Notes, fmt.Sprintf("%s: holders %s on %s in READ COMMITTED, granted before the child started (pids %v)", label, strings.Join(held, " and "), o.Relation.Name, h.pids()))
	}
	var p *probes
	if o.Probes {
		p = &probes{ctx: ctx, server: c.server, database: database, relation: o.Relation, run: label,
			reader: readerProbeTimeout(t.Statements, o.Relation.Name, c.runnerTimeout), running: map[int32]bool{}}
	}
	var polls []observation
	first := c.watch(ctx, t, database, label, p, h, o)
	polls = append(polls, first.polls...)
	result.Children = append(result.Children, first.child)
	result.Probes = append(result.Probes, first.probes...)
	result.Notes = append(result.Notes, first.notes...)
	if first.observe != nil {
		fail("%v", first.observe)
		return result
	}
	name := t.Migration.Name
	if attempts := slices.DeleteFunc(slices.Clone(first.child.Attempts), func(a childAttempt) bool { return a.Key != "table" }); len(attempts) > 0 {
		fail("the runner's step on its version table %s timed out %d times: the holders blocked the runner's preparation, not the migration", attempts[0].Name, len(attempts))
	}
	switch {
	case first.child.Interrupted != "":
		fail("the child was interrupted, not exhausted: %s", first.child.Interrupted)
	case first.watchdog && o.ExpectRetries:
		fail("the holder watchdog ended the holders on %s before the runner exhausted its retry budget", o.Relation.Name)
	case first.child.Exit == 0 && o.ExpectRetries:
		fail("the holders (%s on %s) did not block the migration: the child applied it on its first attempts", strings.Join(o.Holders, ", "), o.Relation.Name)
	case first.child.Exit != 0 && (h == nil || !slices.ContainsFunc(first.child.Attempts, func(a childAttempt) bool {
		return a.Key == "migration" && a.Name == name
	})):
		fail("the migration failed for another reason than a lock wait: %s", first.child.Error)
	case first.child.Exit != 0 && (first.watchdog || h.released || !first.child.exhaustedAttempts(name)):
		fail("the migration failed without a proven terminal retry-budget refusal under the holders: %s", first.child.Error)
	case first.child.Exit != 0:
		retry := readRetry(t, o, first.child)
		result.Retry = &retry
		if o.ExpectPhase != "" && !slices.Equal(retry.Phases, []string{o.ExpectPhase}) {
			fail("the holders (%s on %s) blocked the migration in its %s phase, not its %s phase", strings.Join(o.Holders, ", "), o.Relation.Name, strings.Join(retry.Phases, " and "), o.ExpectPhase)
		}
		result.Notes = append(result.Notes, retry.note(label))
		c.restart(ctx, t, &result, control, before, h, &polls)
	}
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
	if len(result.Failures) > 0 {
		result.Retried = false
	}
	audit, err := readAudit(ctx, control)
	if err != nil {
		fail("%v", err)
	}
	if result.Retried {
		committed := slices.ContainsFunc(audit, func(a auditRow) bool {
			return a.Version == int64(t.Migration.Version) && a.LockType == "relation"
		})
		built := build && slices.ContainsFunc(audit, func(a auditRow) bool { return a.LockType == "index target" })
		if committed && (!build || built) {
			read := "the commit audit"
			if build {
				read += " and the index build's event audit"
			} else if drop.Absent {
				read += fmt.Sprintf(" and the catalog: initially absent IF EXISTS target %s is absent after the fresh child; the retry holder blocked the statement's other SQL effects on %s", drop.Name, o.Relation.Name)
			} else if drop.Name != "" {
				read += fmt.Sprintf(" and the catalog: target %s (oid %d) present after the failed child, absent after the fresh child", drop.Name, t.Dropped.OID)
			}
			result.Notes = append(result.Notes, fmt.Sprintf("%s: the fresh child ran the migration's SQL on the same database and committed version %d (read by %s)", label, t.Migration.Version, read))
		} else {
			fail("the fresh child's completion proof is missing: commit audit of version %d=%t, finished build required=%t, finished build=%t", t.Migration.Version, committed, build, built)
			result.Retried = false
		}
	}
	result.Audit = audit
	result.Polls = len(polls)
	result.Transactions = nameTransactions(label, reduceTimeline(polls, audit, t.Migration.SQL), t.Catalog, auditOIDs, t.VersionModes, t.Dropped.OID)
	return result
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
}

type phaseBound struct {
	Phase  string
	Known  bool
	Bound  time.Duration
	Source string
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
	e := retryEvidence{Migration: t.Migration.Name, Relation: o.Relation.Name, Holders: o.Holders, Attempts: len(attempts), Exhausted: child.exhaustedAttempts(t.Migration.Name), Distinct: attempts, Phases: attemptPhases(attempts), Exit: child.Exit, Elapsed: child.Elapsed}
	if len(child.Attempts) > 0 {
		e.Terminal = child.Attempts[len(child.Attempts)-1]
	}
	for _, a := range attempts {
		e.RunnerLogged = append(e.RunnerLogged, a.LockTimeout)
	}
	table := o.Relation.Name
	if o.Relation.Kind != "S" {
		if owner, ok := t.Catalog.owner(o.Relation.OID); ok {
			table = owner.Name
		}
	}
	for _, phase := range e.Phases {
		if phase != phaseSQL {
			logged := attempts[slices.IndexFunc(attempts, func(a childAttempt) bool { return a.Phase == phase })].LockTimeout
			bound, err := time.ParseDuration(logged)
			source := "the runner's first lock, as its log names it"
			if phase == phaseIndexBuild {
				source = "this invocation's index build bound, as the runner's log names it"
			} else if phase == phaseConcurrentDrop {
				source = "this invocation's concurrent-drop bound, as the runner's log names it"
			}
			e.Bounds = append(e.Bounds, phaseBound{Phase: phase, Known: err == nil, Bound: bound, Source: source})
			continue
		}
		found := false
		for _, s := range t.Statements {
			for _, r := range s.Requests {
				if r.Relation != table {
					continue
				}
				b := phaseBound{Phase: phase, Known: r.Timeout.Known, Bound: r.Timeout.Duration,
					Source: fmt.Sprintf("the typed reader's effective bound of %s on %s, statement %q", modeName(r.Mode), table, firstLineOf(s.Text))}
				if !slices.Contains(e.Bounds, b) {
					e.Bounds = append(e.Bounds, b)
				}
				found = true
			}
		}
		if !found {
			e.Bounds = append(e.Bounds, phaseBound{Phase: phase, Source: "no request of the typed reader names " + table})
		}
	}
	return e
}

func (e retryEvidence) note(label string) string {
	bounds := make([]string, len(e.Bounds))
	for i, b := range e.Bounds {
		bounds[i] = b.String()
	}
	note := fmt.Sprintf("%s: migration %s blocked by the %s holder on %s: %d attempts, each timed out, in its %s; the runner's log names lock_timeout %s for them (its own setting for the phase, which a migration's SET LOCAL replaces for its SQL); the child exited %d",
		label, e.Migration, strings.Join(e.Holders, " and "), e.Relation, e.Attempts, strings.Join(bounds, "; "), strings.Join(slices.Compact(slices.Clone(e.RunnerLogged)), ", "), e.Exit)
	note += fmt.Sprintf("; terminal reason: %s; timed-out attempts, diagnoses and pauses spent %s of %s (remaining %s); elapsed wall time %s",
		e.Terminal.Message, e.Terminal.Spent, e.Terminal.Budget, max(time.Duration(0), e.Terminal.Budget-e.Terminal.Spent), e.Elapsed.Round(time.Millisecond))
	for _, a := range e.Distinct {
		var effective []string
		for _, b := range e.Bounds {
			if b.Phase == a.Phase {
				effective = append(effective, b.String())
			}
		}
		note += fmt.Sprintf("; distinct attempt %d in %s: effective bounds %s, runner lock_timeout %s, spent %s, remaining %s of %s",
			a.Attempt, a.Phase, strings.Join(effective, "; "), a.LockTimeout, a.Spent, max(time.Duration(0), a.Budget-a.Spent), a.Budget)
	}
	if slices.Equal(e.Phases, []string{phaseFirstLock}) {
		note += "; the runner's SHARE UPDATE EXCLUSIVE first lock timed out before the runner sent the migration's SQL, which ran in none of these attempts"
	}
	return note
}

func (c *checker) restart(ctx context.Context, t *target, result *runResult, control *pgx.Conn, before string, h *holders, polls *[]observation) {
	label := result.Options.label()
	failures := len(result.Failures)
	fail := func(format string, args ...any) {
		result.Failures = append(result.Failures, label+": "+fmt.Sprintf(format, args...))
	}
	var rows int
	if err := control.QueryRow(ctx, "select count(*) from "+versionTable+" where version = $1", t.Migration.Version).Scan(&rows); err != nil {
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
		if err := control.QueryRow(ctx, "select exists (select 1 from pg_index where indexrelid = $1)", t.Dropped.OID).Scan(&present); err != nil {
			fail("read concurrent-drop target %s (oid %d) after the failed child: %v", drop.Name, t.Dropped.OID, err)
			return
		}
		if !present {
			fail("the failed child left no original concurrent-drop target %s (oid %d); a fresh IF EXISTS drop would prove nothing", drop.Name, t.Dropped.OID)
			return
		}
	}
	if len(result.Failures) != failures {
		return
	}
	h.release()
	restarted := c.watch(ctx, t, result.Database, label+" restart", nil, nil, runOptions{})
	*polls = append(*polls, restarted.polls...)
	result.Children = append(result.Children, restarted.child)
	if restarted.observe != nil {
		fail("%v", restarted.observe)
		return
	}
	if restarted.child.Exit != 0 {
		fail("a fresh child on the same database, once the holders were released, did not complete: %s", restarted.child.Error)
		return
	}
	result.Retried = len(result.Failures) == failures
	left := "no change of the schema"
	if drop.Name != "" && !drop.Absent {
		left = fmt.Sprintf("the original concurrent-drop target %s (oid %d) present, possibly INVALID", drop.Name, t.Dropped.OID)
	} else if drop.Absent {
		left = fmt.Sprintf("its called-code state for the fresh child to retry (IF EXISTS target %s was initially absent)", drop.Name)
	} else if t.Migration.NonTransactional {
		left = "its partial concurrent-build state for the fresh child to retry"
	}
	result.Notes = append(result.Notes, fmt.Sprintf("%s: the failed child left no row of version %d and %s; once the holders were released, a fresh child on the same database completed", label, t.Migration.Version, left))
}

func (c *checker) checkApplied(ctx context.Context, t *target, result *runResult, control *pgx.Conn) {
	label := result.Options.label()
	recorded := t.Migration.RecordedIdentity()
	var rows, complete int
	if err := control.QueryRow(ctx, `select count(*), count(*) filter (where name = $2 and checksum = $3 and applied_checksum = $4 and applied_at is not null)
		from `+versionTable+` where version = $1`, t.Migration.Version, recorded.Name, recorded.Checksum, t.Migration.Checksum).Scan(&rows, &complete); err != nil {
		result.Failures = append(result.Failures, fmt.Sprintf("%s: read the version table: %v", label, err))
		return
	}
	if rows != 1 || complete != 1 {
		result.Failures = append(result.Failures, fmt.Sprintf("%s: the version table holds %d rows of version %d, %d of them complete (recording %s, applied text sha256:%s); want exactly one complete row",
			label, rows, t.Migration.Version, complete, recorded, t.Migration.Checksum))
	}
	if !t.Migration.NonTransactional {
		return
	}
	if drop := t.concurrentDrop(); drop.Name != "" {
		var present bool
		if err := control.QueryRow(ctx, `select to_regclass($1) is not null
			or exists (select 1 from pg_class where oid = $2)`, drop.Name, t.Dropped.OID).Scan(&present); err != nil {
			result.Failures = append(result.Failures, fmt.Sprintf("%s: read completed concurrent-drop target %s: %v", label, drop.Name, err))
		} else if present {
			result.Failures = append(result.Failures, fmt.Sprintf("%s: the concurrent drop completed but target %s (original oid %d) is still present", label, drop.Name, t.Dropped.OID))
		} else {
			result.Notes = append(result.Notes, fmt.Sprintf("%s: the catalog confirms concurrent-drop target %s (original oid %d) is absent", label, drop.Name, t.Dropped.OID))
		}
		return
	}
	var invalid string
	if err := control.QueryRow(ctx, `select coalesce(string_agg(i.indexrelid::regclass::text, ', '), '')
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace
		where not i.indisvalid and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_toast'`).Scan(&invalid); err != nil {
		result.Failures = append(result.Failures, fmt.Sprintf("%s: read the indexes left invalid: %v", label, err))
		return
	}
	if invalid != "" {
		result.Failures = append(result.Failures, fmt.Sprintf("%s: the concurrent build completed but left INVALID: %s", label, invalid))
	}
}

func auditObjects(ctx context.Context, conn *pgx.Conn) (map[uint32]bool, error) {
	rows, err := conn.Query(ctx, `with audit as (select c.oid, c.reltoastrelid from pg_class c where c.oid = to_regclass($1::text))
		select oid from audit
		union select reltoastrelid from audit where reltoastrelid <> 0
		union select i.indexrelid from pg_index i join audit on i.indrelid in (audit.oid, audit.reltoastrelid)`, auditTable)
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
	err := conn.QueryRow(ctx, `select md5(coalesce(string_agg(part, ',' order by part), '')) from (
		select concat_ws(':', 'c', c.oid::text, c.relname::text, c.relkind::text, c.relnatts::text) as part
			from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_toast'
		union all select concat_ws(':', 'a', a.attrelid::text, a.attname::text, a.atttypid::text, a.attnotnull::text, a.attisdropped::text)
			from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
			where a.attnum > 0 and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_toast'
		union all select concat_ws(':', 't', t.tgrelid::text, t.tgname::text, t.tgenabled::text) from pg_trigger t where not t.tgisinternal
		union all select concat_ws(':', 'k', k.conrelid::text, k.conname::text, k.contype::text, k.convalidated::text)
			from pg_constraint k join pg_namespace n on n.oid = k.connamespace where n.nspname not in ('pg_catalog', 'information_schema')
		union all select concat_ws(':', 'p', p.oid::text, p.proname::text, md5(p.prosrc))
			from pg_proc p join pg_namespace n on n.oid = p.pronamespace where n.nspname not in ('pg_catalog', 'information_schema')
		union all select concat_ws(':', 'i', i.indexrelid::text, i.indisvalid::text, i.indisready::text)
			from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace
			where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_toast'
	) parts`).Scan(&digest)
	if err != nil {
		return "", fmt.Errorf("digest the schema: %w", err)
	}
	return digest, nil
}
