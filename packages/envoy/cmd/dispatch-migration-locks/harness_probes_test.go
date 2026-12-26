package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/pgdsn"
)

type holders struct {
	ctx        context.Context
	conns      []*pgx.Conn
	kinds      []string
	roles      []string
	released   bool
	cleanupErr error
}

func holderStatement(kind string, relation relationInfo) (string, bool) {
	name := relation.sqlName()
	switch kind {
	case holdRead:
		return "select from " + name + " limit 0", true
	case holdWrite:
		switch relation.Kind {
		case "r", "p", "f", "v":
			return "lock table " + name + " in row exclusive mode", true
		case "S":
			return fmt.Sprintf("select pg_catalog.pg_sequence_last_value(%d::pg_catalog.oid)", relation.OID), true
		}
		return "", false
	case holdAccessExclusive:
		switch relation.Kind {
		case "r", "p", "f", "v":
			return "lock table " + name + " in access exclusive mode", true
		case "m":
			return "refresh materialized view " + name + " with no data", true
		case "S":
			return "alter sequence " + name + " owner to " + pgx.Identifier{relation.OwnerRole}.Sanitize(), true
		}
		return "", false
	case holdCatalogRow:
		switch relation.Kind {
		case "i", "I":
			return fmt.Sprintf("select from pg_catalog.pg_class where oid operator(pg_catalog.=) %d::pg_catalog.oid for update", relation.OID), true
		}
		return "", false
	}
	return "", false
}

func startHolders(ctx context.Context, s *server, database string, relation relationInfo, kinds []string) (*holders, error) {
	h := &holders{ctx: ctx}
	for _, kind := range kinds {
		statement, ok := holderStatement(kind, relation)
		if !ok {
			continue
		}
		conn, err := s.connect(ctx, database, "application_name="+s.prefix+"_holder")
		if err != nil {
			h.release()
			return nil, errors.Join(err, h.cleanupErr)
		}
		h.conns, h.kinds = append(h.conns, conn), append(h.kinds, kind)
		if _, err := conn.Exec(ctx, "begin isolation level read committed"); err != nil {
			h.release()
			return nil, errors.Join(fmt.Errorf("begin the %s holder on %s: %w", kind, relation.Name, err), h.cleanupErr)
		}
		var role string
		if err := conn.QueryRow(ctx, "select current_user::text").Scan(&role); err != nil {
			h.release()
			return nil, errors.Join(fmt.Errorf("read the role of the %s holder on %s: %w", kind, relation.Name, err), h.cleanupErr)
		}
		h.roles = append(h.roles, role)
		if _, err := conn.Exec(ctx, statement); err != nil {
			h.release()
			return nil, errors.Join(fmt.Errorf("the %s holder on %s, as role %s: %s: %w", kind, relation.Name, role, statement, err), h.cleanupErr)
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
	ctx, stop := context.WithTimeout(context.WithoutCancel(h.ctx), 10*time.Second)
	defer stop()
	if deadline, ok := h.ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	for _, conn := range h.conns {
		_, rollbackErr := conn.Exec(ctx, "rollback")
		closeErr := conn.Close(ctx)
		h.cleanupErr = errors.Join(h.cleanupErr, rollbackErr, closeErr)
	}
}

type probeRun struct {
	result     probeResult
	pid        int32
	identity   backendIdentity
	start, end time.Time
	terminal   bool
}

type probeConnection struct {
	*pgx.Conn
	identity backendIdentity
	owner    *probeTransportOwner
}

type probeCloseError struct{ error }

func (e *probeCloseError) Unwrap() error { return e.error }

type probes struct {
	ctx            context.Context
	server         *server
	database       string
	relation       relationInfo
	run            string
	completion     relationCompletion
	reader         time.Duration
	mu             sync.Mutex
	runs           []probeRun
	all            sync.WaitGroup
	relationEnded  bool
	sent, inFlight int
	sealed         bool
	frozen         bool
	cancel         context.CancelFunc
	finishOnce     sync.Once
	finishErr      error
	cleanupErrors  []error
	transports     *probeTransports
	census         sync.Mutex
	connected      []backendIdentity
	censusWait     [2]time.Time
	connectTime    [2]time.Time
	connectForTest func(context.Context, *pgx.Conn) error
	configForTest  func(*pgx.ConnConfig)
}

func (p *probes) ensureLifecycle(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sealed {
		return errors.New("the probe lifecycle is already finalized")
	}
	if p.transports != nil {
		return nil
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return errors.New("the probe lifecycle needs the run's existing absolute deadline")
	}
	p.ctx, p.cancel = context.WithCancel(ctx)
	p.transports = newProbeTransports(deadline)
	return nil
}

func (p *probes) cleanupContext() (context.Context, context.CancelFunc) {
	if deadline, ok := p.ctx.Deadline(); ok {
		return context.WithDeadline(context.WithoutCancel(p.ctx), deadline)
	}
	return context.WithCancel(context.WithoutCancel(p.ctx))
}

func (p *probes) finish(abort bool) error {
	p.mu.Lock()
	p.sealed = true
	if abort && p.cancel != nil {
		p.cancel()
	}
	p.mu.Unlock()
	p.finishOnce.Do(func() {
		p.all.Wait()
		var transportErr error
		if p.transports != nil {
			transportErr = p.transports.finish()
		}
		p.mu.Lock()
		p.finishErr = errors.Join(append(p.cleanupErrors, transportErr)...)
		p.frozen = true
		p.mu.Unlock()
		if p.cancel != nil {
			p.cancel()
		}
	})
	return p.finishErr
}

func (p *probes) retainCleanup(err error) {
	if err == nil {
		return
	}
	p.mu.Lock()
	p.cleanupErrors = append(p.cleanupErrors, err)
	p.mu.Unlock()
}

func (p *probes) identities() []backendIdentity {
	p.census.Lock()
	defer p.census.Unlock()
	return slices.Clone(p.connected)
}

func (p *probes) timings() (censusWait, connectTime [2]time.Time) {
	p.census.Lock()
	defer p.census.Unlock()
	return p.censusWait, p.connectTime
}

func (p *probes) kinds() []string {
	kinds := []string{holdRead}
	if _, ok := holderStatement(holdWrite, p.relation); ok {
		kinds = append(kinds, holdWrite)
	}
	return kinds
}

func (p *probes) startQueuedFor(key applyingTxKey) error {
	return p.startOwners(key, "queued", nil)
}

func (p *probes) startLoopsFor(key applyingTxKey, ended <-chan struct{}) error {
	return p.startOwners(key, "granted", ended)
}

func (p *probes) startOwners(key applyingTxKey, trigger string, ended <-chan struct{}) error {
	kinds := p.kinds()
	p.mu.Lock()
	if p.sealed {
		err := fmt.Errorf("activate %s probes for %s after stream admission was sealed", trigger, key.transaction)
		if !p.frozen {
			p.cleanupErrors = append(p.cleanupErrors, err)
		}
		p.mu.Unlock()
		return err
	}
	p.all.Add(len(kinds))
	if trigger == "queued" {
		p.sent += len(kinds)
		p.inFlight += len(kinds)
	}
	p.mu.Unlock()
	for _, kind := range kinds {
		go func() {
			defer p.all.Done()
			if trigger == "queued" {
				defer func() {
					p.mu.Lock()
					p.inFlight--
					p.mu.Unlock()
				}()
			}
			tx := transactionKey{pid: key.incarnation.PID, transaction: key.transaction}
			conn, err := p.connect()
			if err != nil {
				result := p.failed(kind, trigger, tx, err)
				result.Incarnation = key.incarnation
				p.record(probeRun{result: result})
				if p.ctx.Err() != nil {
					p.retainCleanup(errors.Join(err, p.ctx.Err()))
				}
				return
			}
			defer func() {
				if err := p.closeConnection(conn); err != nil {
					p.mu.Lock()
					for i := len(p.runs) - 1; i >= 0; i-- {
						if p.runs[i].identity == conn.identity {
							p.runs[i].result.CloseError = err.Error()
							if p.runs[i].result.Err == "" {
								p.runs[i].result.Err = err.Error()
							} else {
								p.runs[i].result.Err += "\n" + err.Error()
							}
							break
						}
					}
					p.mu.Unlock()
				}
			}()
			command := p.command(conn.Conn, kind)
			command.identity, command.origin = conn.identity, key.incarnation
			if trigger == "queued" {
				_, _ = p.probe(conn.Conn, command, trigger, tx, false)
				return
			}
			p.stream(conn.Conn, command, tx, ended)
		}()
	}
	return nil
}

func (p *probes) queuedRecorded() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sent > 0 && p.inFlight == 0
}

func (p *probes) loop(conn *pgx.Conn, kind string, tx transactionKey, ended <-chan struct{}) {
	p.stream(conn, p.command(conn, kind), tx, ended)
}

func (p *probes) stream(conn *pgx.Conn, command probeCommand, tx transactionKey, ended <-chan struct{}) {
	lastTimedOut := false
	for {
		if p.ctx.Err() != nil {
			if lastTimedOut {
				p.retainCleanup(fmt.Errorf("the required terminal %s probe for %s was not completed: %w", command.kind, tx.transaction, p.ctx.Err()))
			}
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
		timedOut, err := p.probe(conn, command, "granted", tx, terminal)
		if err != nil || terminal || p.completed() {
			return
		}
		lastTimedOut = timedOut
	}
}

func (p *probes) connect() (*probeConnection, error) {
	connectStarted := time.Now()
	defer func() {
		ended := time.Now()
		p.census.Lock()
		if ended.Sub(connectStarted) > p.connectTime[1].Sub(p.connectTime[0]) {
			p.connectTime = [2]time.Time{connectStarted, ended}
		}
		p.census.Unlock()
	}()
	rawURL := p.server.databaseURL(p.database, "application_name="+p.server.prefix+"_probe")
	config, err := pgx.ParseConfig(rawURL)
	if err != nil {
		return nil, pgdsn.ConnectError("DISPATCH_TEST_DATABASE_URL", rawURL, err)
	}
	if p.configForTest != nil {
		p.configForTest(config)
	}
	owner := p.transports.owner()
	config.DialFunc = owner.dial(config.DialFunc)
	conn, err := pgx.ConnectConfig(p.ctx, config)
	if err != nil {
		cleanupErr := owner.finish()
		p.retainCleanup(cleanupErr)
		return nil, errors.Join(pgdsn.ConnectError("DISPATCH_TEST_DATABASE_URL", rawURL, err), cleanupErr)
	}
	established := &probeConnection{Conn: conn, owner: owner}
	owner.established()
	if p.connectForTest != nil {
		if err := p.connectForTest(p.ctx, conn); err != nil {
			return nil, errors.Join(err, p.closeConnection(established))
		}
	}
	identity, started, ended, err := readBackendIdentity(p.ctx, conn)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("read the probe connection's own incarnation: %w", err), p.closeConnection(established))
	}
	established.identity = identity
	if identity.ServerStartMicros <= 0 || identity.DatabaseOID == 0 || identity.PID <= 0 || identity.BackendStartMicros <= 0 || identity.PID != int32(conn.PgConn().PID()) || started.IsZero() || ended.Before(started) {
		return nil, errors.Join(errors.New("the probe identity query returned an incomplete or inconsistent incarnation"), p.closeConnection(established))
	}
	if err := p.ctx.Err(); err != nil {
		return nil, errors.Join(err, p.closeConnection(established))
	}
	waitStarted := time.Now()
	p.census.Lock()
	registered := time.Now()
	if registered.Sub(waitStarted) > p.censusWait[1].Sub(p.censusWait[0]) {
		p.censusWait = [2]time.Time{waitStarted, registered}
	}
	p.connected = append(p.connected, identity)
	p.census.Unlock()
	return established, nil
}

func (p *probes) closeConnection(conn *probeConnection) error {
	ctx, cancel := p.cleanupContext()
	closeErr := conn.Close(ctx)
	cancel()
	<-conn.PgConn().CleanupDone()
	err := errors.Join(closeErr, conn.owner.finish())
	p.census.Lock()
	p.connected = slices.DeleteFunc(p.connected, func(identity backendIdentity) bool { return identity == conn.identity })
	p.census.Unlock()
	if err != nil {
		err = &probeCloseError{err}
		p.retainCleanup(err)
	}
	return err
}

func (p *probes) timeout(kind string) time.Duration {
	if kind == holdRead {
		return p.reader
	}
	return writeBound
}

func (p *probes) failed(kind, trigger string, tx transactionKey, err error) probeResult {
	result := probeResult{Run: p.run, Relation: p.relation.Name, Kind: kind, Trigger: trigger, Transaction: tx.transaction, LockTimeout: p.timeout(kind), Err: err.Error()}
	var closeErr *probeCloseError
	if errors.As(err, &closeErr) {
		result.CloseError = closeErr.Error()
	}
	return result
}

type probeCommand struct {
	kind, begin, statement string
	timeout                time.Duration
	pid                    int32
	identity               backendIdentity
	origin                 incarnationKey
}

func (p *probes) command(conn *pgx.Conn, kind string) probeCommand {
	statement, _ := holderStatement(kind, p.relation)
	timeout := p.timeout(kind)
	return probeCommand{
		kind: kind, statement: statement, timeout: timeout, pid: int32(conn.PgConn().PID()),
		begin: fmt.Sprintf("begin isolation level read committed; set local lock_timeout = %d", timeout.Milliseconds()),
	}
}

func (p *probes) probe(conn *pgx.Conn, command probeCommand, trigger string, tx transactionKey, terminal bool) (bool, error) {
	if _, err := conn.Exec(p.ctx, command.begin); err != nil {
		result := p.failed(command.kind, trigger, tx, err)
		result.Incarnation, result.ProbeIdentity = command.origin, command.identity
		p.record(probeRun{result: result, identity: command.identity, terminal: terminal})
		if p.ctx.Err() != nil {
			p.retainCleanup(errors.Join(err, p.ctx.Err()))
		}
		return false, err
	}
	start := time.Now()
	_, statementErr := conn.Exec(p.ctx, command.statement)
	end := time.Now()
	result := probeResult{Run: p.run, Relation: p.relation.Name, Kind: command.kind, Trigger: trigger, Transaction: tx.transaction,
		LockTimeout: command.timeout, Took: end.Sub(start), Started: start, Ended: end,
		Incarnation: command.origin, ProbeIdentity: command.identity}
	var pgErr *pgconn.PgError
	if statementErr != nil {
		result.StatementError = statementErr.Error()
		result.Err = result.StatementError
		if errors.As(statementErr, &pgErr) {
			result.SQLState = pgErr.Code
			result.TimedOut = pgErr.Code == pgerrcode.LockNotAvailable
		}
		if result.TimedOut {
			result.Err = ""
		}
	}
	index := p.record(probeRun{result: result, pid: command.pid, identity: command.identity, start: start, end: end, terminal: terminal})
	cleanup, cancel := p.cleanupContext()
	_, rollbackErr := conn.Exec(cleanup, "rollback")
	cancel()
	err := statementErr
	if statementErr != nil && !result.TimedOut && result.SQLState == pgerrcode.UndefinedTable && rollbackErr == nil {
		completion, checkErr := p.completedRelation(conn, command)
		if checkErr != nil {
			err = errors.Join(err, checkErr)
		} else if completion != "" {
			result.Completion = completion
			err = nil
		}
	}
	if rollbackErr != nil {
		result.RollbackError = rollbackErr.Error()
		err = errors.Join(err, rollbackErr)
		p.retainCleanup(rollbackErr)
	}
	if result.TimedOut && rollbackErr == nil {
		err = nil
	}
	result.Err = ""
	if err != nil {
		result.Err = err.Error()
	}
	p.mu.Lock()
	p.runs[index].result = result
	p.relationEnded = p.relationEnded || result.Completion != ""
	p.mu.Unlock()
	if p.ctx.Err() != nil && statementErr != nil && !result.TimedOut {
		p.retainCleanup(errors.Join(statementErr, p.ctx.Err()))
	}
	return result.TimedOut, err
}

func (p *probes) completedRelation(conn *pgx.Conn, command probeCommand) (string, error) {
	statement, _ := holderStatement(command.kind, p.relation)
	if p.relation.OID == 0 || p.relation.Schema == "" || command.statement != statement || !p.completion.planned {
		return "", nil
	}
	var exists, atDestination, oldNameExists bool
	err := conn.QueryRow(p.ctx, `select
		exists(select from pg_catalog.pg_class where oid operator(pg_catalog.=) $1::pg_catalog.oid),
		exists(select from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) c.relnamespace
			where c.oid operator(pg_catalog.=) $1::pg_catalog.oid and n.nspname operator(pg_catalog.=) $2::pg_catalog.name
				and c.relname operator(pg_catalog.=) $3::pg_catalog.name),
		exists(select from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) c.relnamespace
			where n.nspname operator(pg_catalog.=) $4::pg_catalog.name and c.relname operator(pg_catalog.=) $5::pg_catalog.name)`,
		p.relation.OID, p.completion.schema, p.completion.name, p.relation.Schema, p.relation.Relname).Scan(&exists, &atDestination, &oldNameExists)
	if err != nil {
		return "", fmt.Errorf("confirm the missing probe relation's catalog identity: %w", err)
	}
	if oldNameExists {
		return "", nil
	}
	if !p.completion.drop && exists && atDestination {
		return fmt.Sprintf("the catalog confirms original relation oid %d was renamed from %s to %s", p.relation.OID, p.relation.sqlName(), pgx.Identifier{p.completion.schema, p.completion.name}.Sanitize()), nil
	}
	if p.completion.drop && !exists {
		return fmt.Sprintf("the catalog confirms original relation oid %d was dropped from %s", p.relation.OID, p.relation.sqlName()), nil
	}
	return "", nil
}

func (p *probes) record(run probeRun) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runs = append(p.runs, run)
	p.relationEnded = p.relationEnded || run.result.Completion != ""
	return len(p.runs) - 1
}

func (p *probes) completed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.relationEnded
}

func (p *probes) results(polls []observation) []probeResult {
	p.all.Wait()
	waiting := map[backendIdentity][]time.Time{}
	for _, poll := range polls {
		for _, pid := range poll.WaitingProbes {
			identity := backendIdentity{PID: pid}
			waiting[identity] = append(waiting[identity], poll.Client)
		}
	}
	return p.waitingResults(waiting, true)
}

func (p *probes) qualifiedResults(reads []qualifiedRead) []probeResult {
	p.all.Wait()
	waiting := map[backendIdentity][]time.Time{}
	for _, read := range reads {
		if read.fixture {
			continue
		}
		for key, evidence := range read.incarnation {
			if evidence.state == resolvedPresent && read.purpose[key] == purposeProbe && slices.Contains(read.raw.WaitingProbes, key.PID) {
				waiting[key.backendIdentity] = append(waiting[key.backendIdentity], read.raw.Client)
			}
		}
	}
	return p.waitingResults(waiting, false)
}

func (p *probes) waitingResults(waiting map[backendIdentity][]time.Time, fixture bool) []probeResult {
	for _, stamps := range waiting {
		slices.SortFunc(stamps, time.Time.Compare)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	results := make([]probeResult, len(p.runs))
	for i, run := range p.runs {
		results[i] = run.result
		identity := run.identity
		if fixture {
			identity = backendIdentity{PID: run.pid}
		}
		if identity.PID != 0 {
			stamps := waiting[identity]
			at, _ := slices.BinarySearchFunc(stamps, run.start, time.Time.Compare)
			results[i].ObservedWaiting = at < len(stamps) && !stamps[at].After(run.end)
		}
		if run.terminal && (results[i].ObservedWaiting || results[i].TimedOut || results[i].Err != "") {
			results[i].Transaction = ""
		}
	}
	return results
}
