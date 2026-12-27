package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	lockNotAvailable = "55P03"
	deadlockDetected = "40P01"
	undefinedTable   = "42P01"
)

const readerSpare = 1500 * time.Millisecond

func (r relationIdentity) sqlName() string { return pgx.Identifier{r.Schema, r.Name}.Sanitize() }

func sessionTarget(r savedRelation) relationIdentity {
	if r.isIndex() {
		return r.Table
	}
	return r.relationIdentity
}

func readerStatement(r savedRelation) string {
	target := sessionTarget(r)
	if r.isIndex() || r.Kind == "m" {
		return "select from " + target.sqlName() + " limit 0"
	}
	return "lock table " + target.sqlName() + " in access share mode"
}

func writerStatement(r savedRelation) string {
	target := sessionTarget(r)
	if target.Kind == "m" {
		return ""
	}
	return "lock table " + target.sqlName() + " in row exclusive mode"
}

func holdStatements(r savedRelation) []string {
	statements := []string{readerStatement(r)}
	if !r.isIndex() {
		if writer := writerStatement(r); writer != "" {
			statements = append(statements, writer)
		}
	}
	return statements
}

func sqlState(err error) string {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return refused.Code
	}
	return ""
}

func openSession(ctx context.Context, c *cluster) (*pgx.Conn, error) {
	conn, err := c.connect(ctx, applyingRole, applicationDatabase)
	if err != nil {
		return nil, err
	}
	const begin = `set statement_timeout = 0; set transaction_timeout = 0; set idle_in_transaction_session_timeout = 0;
		begin isolation level read committed`
	if _, err := conn.Exec(ctx, begin); err != nil {
		return nil, errors.Join(err, conn.Close(ctx))
	}
	return conn, nil
}

type holders struct {
	conns []*pgx.Conn
}

func holdTable(ctx context.Context, c *cluster, table savedRelation, statements []string) (*holders, error) {
	h := &holders{}
	for _, statement := range statements {
		conn, err := openSession(ctx, c)
		if err != nil {
			return nil, errors.Join(err, h.close())
		}
		h.conns = append(h.conns, conn)
		if _, err := conn.Exec(ctx, statement); err != nil {
			return nil, errors.Join(fmt.Errorf("hold %s with %q: %w", table.name(), statement, err), h.close())
		}
	}
	return h, nil
}

func (h *holders) pids() []int32 {
	pids := make([]int32, len(h.conns))
	for i, conn := range h.conns {
		pids[i] = int32(conn.PgConn().PID())
	}
	return pids
}

func (h *holders) release(ctx context.Context) (time.Time, error) {
	began := time.Now()
	ended := make(chan error, len(h.conns))
	for _, conn := range h.conns {
		go func() {
			_, err := conn.Exec(ctx, "rollback")
			ended <- err
		}()
	}
	var errs []error
	for range h.conns {
		errs = append(errs, <-ended)
	}
	return began, errors.Join(errs...)
}

func (h *holders) close() error {
	return closeAll(h.conns)
}

func closeAll(conns []*pgx.Conn) error {
	ctx, cancel := context.WithTimeout(context.Background(), stopBound)
	defer cancel()
	var errs []error
	for _, conn := range conns {
		errs = append(errs, conn.Close(ctx))
	}
	return errors.Join(errs...)
}

type probe struct {
	conn      *pgx.Conn
	statement string
	done      chan struct{}
	started   time.Time
	ended     time.Time
	err       error
	blocked   bool
	unblocked bool
	request   lockRequest
	cycle     *cycleFact
}

func newProbe(ctx context.Context, c *cluster, statement string, bound time.Duration) (*probe, error) {
	conn, err := openSession(ctx, c)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf("set local lock_timeout = '%dms'", bound.Milliseconds())); err != nil {
		return nil, errors.Join(err, closeAll([]*pgx.Conn{conn}))
	}
	return &probe{conn: conn, statement: statement, done: make(chan struct{})}, nil
}

func (p *probe) send(ctx context.Context) {
	p.started = time.Now()
	go func() {
		defer close(p.done)
		_, p.err = p.conn.Exec(ctx, p.statement)
		p.ended = time.Now()
		_, _ = p.conn.Exec(ctx, "rollback")
	}()
}

func (p *probe) meet(ctx context.Context, q pgmigrate.Querier, applying uint32) error {
	for {
		select {
		case <-p.done:
			p.unblocked = p.err == nil
			return nil
		default:
		}
		request, waiting, err := waitingBehind(ctx, q, p.conn.PgConn().PID(), []int32{int32(applying)})
		if err != nil || waiting {
			p.blocked, p.request = waiting, request
			return err
		}
		time.Sleep(pollInterval)
	}
}

func (p *probe) fact(phase string) (probeFact, error) {
	<-p.done
	fact := probeFact{Phase: phase, Blocked: p.blocked, Unblocked: p.unblocked, Waited: p.ended.Sub(p.started), Request: p.request, Cycle: p.cycle}
	switch {
	case p.err == nil, sqlState(p.err) == undefinedTable:
	case sqlState(p.err) == lockNotAvailable:
		fact.TimedOut = true
	case sqlState(p.err) == deadlockDetected:
		var cycle cycleFact
		if p.cycle != nil {
			cycle = *p.cycle
		}
		cycle.Killed = killedSession
		fact.Cycle = &cycle
	default:
		return fact, fmt.Errorf("a new session's %q: %w", p.statement, p.err)
	}
	return fact, nil
}

type span struct {
	from, to time.Time
}

type passer struct {
	conn      *pgx.Conn
	statement string
	stop      func()
	done      chan struct{}
	passages  []span
	err       error
}

func startPasser(ctx context.Context, c *cluster, statement string) (*passer, error) {
	conn, err := openSession(ctx, c)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf("commit; set lock_timeout = '%dms'", blockingBound.Milliseconds())); err != nil {
		return nil, errors.Join(err, closeAll([]*pgx.Conn{conn}))
	}
	stopped := make(chan struct{})
	p := &passer{conn: conn, statement: statement, stop: sync.OnceFunc(func() { close(stopped) }), done: make(chan struct{})}
	go func() {
		defer close(p.done)
		for p.err == nil {
			select {
			case <-stopped:
				return
			default:
			}
			from := time.Now()
			_, p.err = conn.Exec(ctx, "begin isolation level read committed; "+statement+"; rollback")
			p.passages = append(p.passages, span{from, time.Now()})
		}
	}()
	return p, nil
}

type armedProbe struct {
	conn      *pgx.Conn
	statement string
	trigger   chan struct{}
	stop      func()
	done      chan struct{}
	passages  []span
	err       error
}

func startArmedProbe(ctx context.Context, c *cluster, statement string) (*armedProbe, error) {
	conn, err := openSession(ctx, c)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf("set local lock_timeout = '%dms'", blockingBound.Milliseconds())); err != nil {
		return nil, errors.Join(err, closeAll([]*pgx.Conn{conn}))
	}
	stopped := make(chan struct{})
	p := &armedProbe{
		conn:      conn,
		statement: statement,
		trigger:   make(chan struct{}, 2),
		stop:      sync.OnceFunc(func() { close(stopped) }),
		done:      make(chan struct{}),
	}
	go func() {
		defer close(p.done)
		select {
		case <-p.trigger:
		case <-stopped:
			return
		}
		from := time.Now()
		_, p.err = conn.Exec(ctx, statement)
		if p.err == nil {
			p.passages = append(p.passages, span{from, time.Now()})
		}
		_, _ = conn.Exec(ctx, "rollback")
	}()
	return p, nil
}

func (p *armedProbe) fire() {
	select {
	case p.trigger <- struct{}{}:
	default:
	}
}

func (p *armedProbe) finish() ([]span, error) {
	p.stop()
	<-p.done
	return p.passages, p.err
}

func (p *armedProbe) close() error {
	p.stop()
	<-p.done
	return closeAll([]*pgx.Conn{p.conn})
}

func (p *passer) beside(refused *lockRefusal) (probeFact, error) {
	p.stop()
	<-p.done
	if p.err != nil {
		return probeFact{}, fmt.Errorf("a new session's %q did not get through during the refused attempt: %w", p.statement, p.err)
	}
	fact := probeFact{Phase: phaseRefused}
	for _, passage := range p.passages {
		if passage.from.Before(refused.sent) || passage.from.After(refused.answered) {
			continue
		}
		fact.Beside, fact.Waited = true, max(fact.Waited, passage.to.Sub(passage.from))
	}
	if !fact.Beside {
		return fact, fmt.Errorf("none of a new session's %d requests %q was issued during the refused attempt, sent %s and answered %s",
			len(p.passages), p.statement, refused.sent.UTC().Format(time.RFC3339Nano), refused.answered.UTC().Format(time.RFC3339Nano))
	}
	return fact, nil
}

func (p *passer) close() error {
	p.stop()
	<-p.done
	return closeAll([]*pgx.Conn{p.conn})
}

type lockRequest struct {
	Kind string
	OID  uint32
	Mode string
}

func waitingBehind(ctx context.Context, q pgmigrate.Querier, pid uint32, holders []int32) (request lockRequest, waiting bool, err error) {
	err = q.QueryRow(ctx, `select locktype, coalesce(relation, 0), mode from pg_locks
		where pid = $1 and not granted and pg_blocking_pids($1) && $2::int[] limit 1`, int32(pid), holders).
		Scan(&request.Kind, &request.OID, &request.Mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return lockRequest{}, false, nil
	}
	if err != nil {
		return lockRequest{}, false, fmt.Errorf("read what backend %d waits for: %w", pid, err)
	}
	return request, true, nil
}

func cycleBetween(ctx context.Context, q pgmigrate.Querier, applying, session uint32) (*cycleFact, error) {
	var cycle cycleFact
	err := q.QueryRow(ctx, `with waits as (
			select l.pid, coalesce(l.relation, 0) as oid, coalesce(c.relkind::text, '') as kind,
				coalesce(n.nspname || '.' || c.relname, l.locktype) as name
			from pg_locks l
			left join pg_class c on c.oid = l.relation
			left join pg_namespace n on n.oid = c.relnamespace
			where not l.granted
		)
		select m.oid, m.kind, m.name, s.oid, s.kind, s.name from waits m, waits s
		where m.pid = $1::int and s.pid = $2::int
			and $2::int = any(pg_blocking_pids($1::int)) and $1::int = any(pg_blocking_pids($2::int))
		limit 1`, int32(applying), int32(session)).
		Scan(&cycle.Migration.OID, &cycle.Migration.Kind, &cycle.Migration.Name, &cycle.Session.OID, &cycle.Session.Kind, &cycle.Session.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read whether backends %d and %d wait for each other: %w", applying, session, err)
	}
	return &cycle, nil
}

type heldRun struct {
	cluster     *cluster
	target      target
	table       savedRelation
	holders     *holders
	reader      *probe
	writer      *probe
	application *application

	completed bool
	refused   bool
	request   lockRequest
	waitSeen  time.Time
	granted   []relationLock
}

func (r *heldRun) openProbes(ctx context.Context, readerBound time.Duration) (err error) {
	if r.reader, err = newProbe(ctx, r.cluster, readerStatement(r.table), readerBound); err != nil {
		return err
	}
	if statement := writerStatement(r.table); statement != "" {
		r.writer, err = newProbe(ctx, r.cluster, statement, blockingBound)
	}
	return err
}

func (r *heldRun) probes() []*probe {
	var opened []*probe
	for _, p := range []*probe{r.reader, r.writer} {
		if p != nil {
			opened = append(opened, p)
		}
	}
	return opened
}

func startHeld(ctx context.Context, c *cluster, t target, table savedRelation, readerBound time.Duration, statements []string) (run *heldRun, err error) {
	run = &heldRun{cluster: c, target: t, table: table}
	defer func() {
		if err != nil {
			err = errors.Join(err, run.close())
			run = nil
		}
	}()
	if run.holders, err = holdTable(ctx, c, table, statements); err != nil {
		return run, err
	}
	if err := run.openProbes(ctx, readerBound); err != nil {
		return run, err
	}
	if run.application, err = apply(ctx, c, t, inspection{}); err != nil {
		return run, err
	}
	if err := run.awaitWait(ctx); err != nil || run.completed || run.refused {
		return run, err
	}
	if run.granted, err = grantedRelationLocks(ctx, c.admin, run.application.attempt.pid); err != nil {
		return run, err
	}
	for _, p := range run.probes() {
		p.send(ctx)
		if err := run.witness(ctx, p); err != nil {
			return run, err
		}
	}
	return run, nil
}

func (r *heldRun) awaitWait(ctx context.Context) error {
	a := r.application
	select {
	case <-a.attempt.sent:
	case <-a.attempt.refused:
		r.refused = true
		return nil
	case <-a.done:
		return fmt.Errorf("the runner ended before it sent the migration's SQL: %w", errors.Join(a.err, ctx.Err()))
	}
	for {
		request, waiting, err := waitingBehind(ctx, r.cluster.admin, a.attempt.pid, r.holders.pids())
		if err != nil {
			return err
		}
		if waiting {
			r.request, r.waitSeen = request, time.Now()
			return nil
		}
		select {
		case <-a.attempt.refused:
			r.refused = true
			return nil
		case <-a.done:
			if a.err != nil {
				return fmt.Errorf("the migration failed under a release's sessions, and was not seen to wait for them: %w", a.err)
			}
			r.completed = true
			return a.complete(r.target)
		case <-time.After(pollInterval):
		}
	}
}

func (r *heldRun) witness(ctx context.Context, p *probe) error {
	applying := r.application.attempt
	for {
		select {
		case <-p.done:
			_, waiting, err := waitingBehind(ctx, r.cluster.admin, applying.pid, r.holders.pids())
			p.unblocked = waiting
			return err
		case <-applying.replied:
			return nil
		default:
		}
		request, waiting, err := waitingBehind(ctx, r.cluster.admin, p.conn.PgConn().PID(), []int32{int32(applying.pid)})
		if err != nil {
			return err
		}
		if waiting {
			p.blocked, p.request = true, request
			return nil
		}
		time.Sleep(pollInterval)
	}
}

func (r *heldRun) awaitEnd(ctx context.Context) error {
	applying := r.application.attempt
	for {
		for _, p := range r.probes() {
			if p.cycle != nil {
				continue
			}
			cycle, err := cycleBetween(ctx, r.cluster.admin, applying.pid, p.conn.PgConn().PID())
			if err != nil {
				return err
			}
			p.cycle = cycle
		}
		select {
		case <-applying.over:
			return nil
		case <-r.application.done:
			return nil
		case <-time.After(pollInterval):
		}
	}
}

func (r *heldRun) brokenCycle() bool {
	code := sqlState(r.application.attempt.err)
	broken := false
	for _, p := range r.probes() {
		if p.cycle == nil {
			continue
		}
		<-p.done
		switch {
		case code == lockNotAvailable:
			broken = true
		case code == deadlockDetected && p.err == nil:
			p.cycle.Killed = killedMigration
			broken = true
		}
	}
	return broken
}

func (r *heldRun) close() error {
	if r.application != nil {
		r.application.abandon()
	}
	var errs []error
	if r.holders != nil {
		errs = append(errs, r.holders.close())
	}
	for _, p := range r.probes() {
		if !p.started.IsZero() {
			<-p.done
		}
		errs = append(errs, closeAll([]*pgx.Conn{p.conn}))
	}
	return errors.Join(errs...)
}

func (r *heldRun) facts(phase string) (readers, writers []probeFact, err error) {
	reader, readerErr := r.reader.fact(phase)
	readers = []probeFact{reader}
	var writerErr error
	if r.writer != nil {
		var writer probeFact
		writer, writerErr = r.writer.fact(phase)
		writers = []probeFact{writer}
	}
	return readers, writers, errors.Join(readerErr, writerErr)
}

func boundedWait(bound time.Duration) bool { return bound > 0 && bound <= pgmigrate.LockTimeout }

func readerLimit(bound time.Duration) time.Duration {
	if !boundedWait(bound) {
		return pgmigrate.LockTimeout + readerSpare
	}
	return bound + readerSpare
}

type priorHold struct {
	lock     relationLock
	hold     holdFact
	complete bool
}

func priorHolds(granted []relationLock, tableOID uint32, began, ended time.Time) []priorHold {
	var holds []priorHold
	for _, lock := range granted {
		if lock.OID == tableOID {
			continue
		}
		prior := priorHold{lock: lock}
		if !began.IsZero() && !ended.IsZero() && !ended.Before(began) {
			prior.hold = holdFact{Upper: ended.Sub(began)}
			prior.complete = true
		}
		holds = append(holds, prior)
	}
	return holds
}

func queuedRun(ctx context.Context, c *cluster, t target, table savedRelation, bound time.Duration, statements []string) (fact tableFact, prior []priorHold, err error) {
	fact.Relation = table
	fact.WriterNotApplicable = sessionTarget(table).Kind == "m"
	run, err := startHeld(ctx, c, t, table, readerLimit(bound), statements)
	if err != nil {
		return fact, nil, err
	}
	defer func() { err = errors.Join(err, run.close()) }()
	if run.completed {
		fact.Completed = true
		return fact, nil, nil
	}
	attempt := run.application.attempt
	if run.refused {
		fact.Refusal = &refusalFact{PID: attempt.refusal.pid, Took: attempt.refusal.answered.Sub(attempt.refusal.began)}
		return fact, nil, nil
	}
	if !boundedWait(bound) {
		if run.writer != nil {
			writer, writerErr := run.writer.fact(phaseQueued)
			fact.Writers, err = []probeFact{writer}, writerErr
		}
		select {
		case <-attempt.over:
			prior = priorHolds(run.granted, table.OID, attempt.began, attempt.ended)
		default:
			prior = priorHolds(run.granted, table.OID, attempt.began, time.Time{})
		}
		return fact, prior, err
	}
	select {
	case <-attempt.over:
	case <-run.application.done:
		return fact, nil, fmt.Errorf("the runner ended before its first attempt did: %w", run.application.err)
	}
	prior = priorHolds(run.granted, table.OID, attempt.began, attempt.ended)
	fact.Readers, fact.Writers, err = run.facts(phaseQueued)
	if sqlState(attempt.err) != lockNotAvailable {
		err = errors.Join(fmt.Errorf("the first attempt ended for another reason than its wait for %s: %w", table.name(), attempt.err), err)
	}
	return fact, prior, err
}

func atOnce(refused *lockRefusal, readings []span, bound time.Duration) (*refusalFact, error) {
	fact := &refusalFact{PID: refused.pid, Took: refused.answered.Sub(refused.began), ShortestBound: pgmigrate.FirstLockTimeout}
	if bound > 0 {
		fact.ShortestBound = min(fact.ShortestBound, bound)
	}
	for _, reading := range readings {
		if !reading.from.Before(refused.began) && !reading.to.After(refused.answered) {
			fact.Readings++
		}
	}
	switch {
	case refused.began.IsZero():
		return fact, fmt.Errorf("the refused statement ran in no transaction that was seen to begin: %w", refused.err)
	case fact.Took >= fact.ShortestBound:
		return fact, fmt.Errorf("the refused attempt took %s, and a wait may end after %s, so it was not refused at once: %w", fact.Took, fact.ShortestBound, refused.err)
	case fact.Readings == 0:
		return fact, fmt.Errorf("no reading of pg_locks fell within the refused attempt of %s: %w", fact.Took, refused.err)
	}
	return fact, nil
}

func readUntilRefused(ctx context.Context, q pgmigrate.Querier, a *application, own []int32) (readings []span, err error) {
	for {
		select {
		case <-a.attempt.refused:
			return readings, nil
		case <-a.done:
			return readings, fmt.Errorf("the first attempt was refused a lock in one run and not in the next, which ended with: %v", a.err)
		default:
		}
		from := time.Now()
		var waiting bool
		if err := q.QueryRow(ctx, "select exists (select from pg_locks where not granted and pid <> all($1::int[]))", own).Scan(&waiting); err != nil {
			return readings, fmt.Errorf("read whether the runner waits: %w", err)
		}
		if waiting {
			return readings, errors.New("the runner was refused a lock without being seen to wait in one run, and waits in the next")
		}
		readings = append(readings, span{from, time.Now()})
	}
}

func refusedRun(ctx context.Context, c *cluster, t target, table savedRelation, bound time.Duration, statements []string) (fact tableFact, err error) {
	fact.Relation = table
	fact.WriterNotApplicable = sessionTarget(table).Kind == "m"
	held, err := holdTable(ctx, c, table, statements)
	if err != nil {
		return fact, err
	}
	defer func() { err = errors.Join(err, held.close()) }()
	reader, err := startPasser(ctx, c, readerStatement(table))
	if err != nil {
		return fact, err
	}
	defer func() { err = errors.Join(err, reader.close()) }()
	armedReader, err := startArmedProbe(ctx, c, readerStatement(table))
	if err != nil {
		return fact, err
	}
	defer func() { err = errors.Join(err, armedReader.close()) }()
	own := append(held.pids(), int32(reader.conn.PgConn().PID()), int32(armedReader.conn.PgConn().PID()))
	var writer *passer
	var armedWriter *armedProbe
	if statement := writerStatement(table); statement != "" {
		if writer, err = startPasser(ctx, c, statement); err != nil {
			return fact, err
		}
		defer func() { err = errors.Join(err, writer.close()) }()
		if armedWriter, err = startArmedProbe(ctx, c, statement); err != nil {
			return fact, err
		}
		defer func() { err = errors.Join(err, armedWriter.close()) }()
		own = append(own, int32(writer.conn.PgConn().PID()), int32(armedWriter.conn.PgConn().PID()))
	}
	application, err := apply(ctx, c, t, inspection{onSend: func() {
		armedReader.fire()
		if armedWriter != nil {
			armedWriter.fire()
		}
	}})
	if err != nil {
		return fact, err
	}
	defer application.abandon()
	readings, err := readUntilRefused(ctx, c.admin, application, own)
	if err != nil {
		return fact, err
	}
	refused := application.attempt.refusal
	if fact.Refusal, err = atOnce(refused, readings, bound); err != nil {
		return fact, err
	}
	armedPassages, armedErr := armedReader.finish()
	reader.stop()
	<-reader.done
	reader.err = errors.Join(reader.err, armedErr)
	reader.passages = append(reader.passages, armedPassages...)
	passed, err := reader.beside(refused)
	if err != nil {
		return fact, err
	}
	fact.Readers = []probeFact{passed}
	if writer == nil {
		return fact, nil
	}
	armedWriterPassages, armedWriterErr := armedWriter.finish()
	writer.stop()
	<-writer.done
	writer.err = errors.Join(writer.err, armedWriterErr)
	writer.passages = append(writer.passages, armedWriterPassages...)
	if passed, err = writer.beside(refused); err != nil {
		return fact, err
	}
	fact.Writers = []probeFact{passed}
	return fact, nil
}

type releasedFacts struct {
	readers, writers []probeFact
	hold             *holdFact
	prior            []priorHold
	locks            []relationLock
	statementTimeout *time.Duration
	foreignKeys      map[uint32]foreignKey
}

func (a *application) completeUnder(t target, bound time.Duration) error {
	if err := a.complete(t); err != nil {
		return err
	}
	if seen := a.observation.Timeout.LockTimeout; seen != bound {
		return fmt.Errorf("the migration's requests ran under a lock_timeout of %s in one run and %s in another", bound, seen)
	}
	return nil
}

func releasedRun(ctx context.Context, c *cluster, t target, table savedRelation, bound, after time.Duration, statements []string) (facts releasedFacts, err error) {
	run, err := startHeld(ctx, c, t, table, readerLimit(bound), statements)
	if err != nil {
		return facts, err
	}
	defer func() { err = errors.Join(err, run.close()) }()
	if run.completed || run.refused {
		return facts, fmt.Errorf("the migration waited for %s's sessions in one run and not in the next", table.name())
	}
	select {
	case <-time.After(time.Until(run.waitSeen.Add(after))):
	case <-ctx.Done():
		return facts, ctx.Err()
	}
	released, err := run.holders.release(ctx)
	if err != nil {
		return facts, fmt.Errorf("release %s: %w", table.name(), err)
	}
	if err := run.awaitEnd(ctx); err != nil {
		return facts, err
	}
	application, attempt := run.application, run.application.attempt
	var incomplete error
	if attempt.committed {
		incomplete = cmp.Or(application.finish(), application.completeUnder(t, bound))
	} else {
		application.abandon()
		if !run.brokenCycle() {
			incomplete = fmt.Errorf("the migration failed after %s's sessions let it through: %w",
				table.name(), cmp.Or(attempt.err, application.err, errors.New("its transaction did not commit")))
		}
	}
	facts.readers, facts.writers, err = run.facts(phaseGranted)
	if observed := application.observation.Timeout; observed != nil {
		st := observed.StatementTimeout
		facts.statementTimeout = &st
	}
	if recorded := application.observation.Transaction; recorded != nil {
		facts.locks = recorded.Locks
		facts.foreignKeys = recorded.ForeignKeys
	}
	heldBefore := slices.ContainsFunc(run.granted, func(held relationLock) bool {
		return held.OID == table.OID && (existingLock{Relation: table, Mode: held.Mode}).strong()
	})
	if incomplete == nil {
		if !heldBefore {
			facts.hold = &holdFact{Upper: attempt.ended.Sub(released)}
		}
		facts.prior = priorHolds(run.granted, table.OID, attempt.began, attempt.ended)
	}
	return facts, errors.Join(incomplete, err)
}

func grantedRun(ctx context.Context, c *cluster, t target, table savedRelation, bound time.Duration) (facts releasedFacts, err error) {
	run := &heldRun{cluster: c, target: t, table: table}
	defer func() { err = errors.Join(err, run.close()) }()
	if err := run.openProbes(ctx, readerLimit(bound)); err != nil {
		return facts, err
	}
	run.application, err = apply(ctx, c, t, inspection{transaction: func(_ context.Context, tx pgx.Tx) error {
		for _, p := range run.probes() {
			p.send(ctx)
			if err := p.meet(ctx, c.admin, tx.Conn().PgConn().PID()); err != nil {
				return err
			}
		}
		return nil
	}})
	if err != nil {
		return facts, err
	}
	if err := run.application.finish(); err != nil {
		return facts, fmt.Errorf("the migration failed with no session on %s: %w", table.name(), err)
	}
	if err := run.application.completeUnder(t, bound); err != nil {
		return facts, err
	}
	if observed := run.application.observation.Timeout; observed != nil {
		st := observed.StatementTimeout
		facts.statementTimeout = &st
	}
	facts.locks = run.application.observation.Transaction.Locks
	facts.foreignKeys = run.application.observation.Transaction.ForeignKeys
	attempt := run.application.attempt
	hold := holdFact{Upper: attempt.ended.Sub(attempt.began)}
	if hold.Upper > blockingBound {
		return facts, fmt.Errorf("the migration's whole transaction lasted %s with no session in its way, and nothing shows when its lock on %s was granted", hold.Upper, table.name())
	}
	facts.hold = &hold
	facts.readers, facts.writers, err = run.facts(phaseGranted)
	return facts, err
}

func concurrentRun(ctx context.Context, c *cluster, t target, table savedRelation, statements []string) (fact tableFact, waiting []relationLock, err error) {
	fact.Relation = table
	fact.WriterNotApplicable = sessionTarget(table).Kind == "m"
	run, err := startHeld(ctx, c, t, table, pgmigrate.LockTimeout+readerSpare, statements)
	if err != nil {
		return fact, nil, err
	}
	defer func() { err = errors.Join(err, run.close()) }()
	if run.completed {
		fact.Completed = true
		return fact, nil, nil
	}
	if run.refused {
		return fact, nil, fmt.Errorf("the concurrent operation was refused a lock, and was not seen to wait for %s's sessions: %w", table.name(), run.application.attempt.refusal.err)
	}
	if run.request.Kind != "virtualxid" {
		return fact, nil, fmt.Errorf("the concurrent operation waits for %s on %s %d, not for the transactions of %s's sessions", run.request.Mode, run.request.Kind, run.request.OID, table.name())
	}
	fact.Readers, fact.Writers, err = run.facts(phaseQueued)
	if err != nil {
		return fact, nil, err
	}
	readers, writers := fact.Readers, fact.Writers
	if !readers[0].Unblocked || (len(writers) > 0 && !writers[0].Unblocked) {
		return fact, run.granted, fmt.Errorf("a new session of %s did not pass the concurrent operation: readers %+v, writers %+v", table.name(), readers, writers)
	}
	if _, err := run.holders.release(ctx); err != nil {
		return fact, run.granted, fmt.Errorf("release %s: %w", table.name(), err)
	}
	if err := run.application.finish(); err != nil {
		return fact, run.granted, fmt.Errorf("the concurrent operation failed after %s's sessions ended: %w", table.name(), err)
	}
	return fact, run.granted, run.application.complete(t)
}
