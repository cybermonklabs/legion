package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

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
			return fmt.Sprintf("select pg_catalog.pg_sequence_last_value(%d::oid)", relation.OID), true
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
	runs           []probeRun
	all            sync.WaitGroup
	sent, inFlight int
	census         sync.Mutex
	connected      []int32
	censusWait     [2]time.Time
	connectTime    [2]time.Time
}

func (p *probes) pidsLocked() []int32 {
	return slices.Clone(p.connected)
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
			_, _ = p.probe(conn, p.command(conn, kind), "queued", tx, false)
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
	command := p.command(conn, kind)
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
		timedOut, err := p.probe(conn, command, "granted", tx, terminal)
		if err != nil || terminal {
			return
		}
		lastTimedOut = timedOut
	}
}

func (p *probes) connect() (*pgx.Conn, error) {
	waitStarted := time.Now()
	p.census.Lock()
	defer p.census.Unlock()
	connectStarted := time.Now()
	if connectStarted.Sub(waitStarted) > p.censusWait[1].Sub(p.censusWait[0]) {
		p.censusWait = [2]time.Time{waitStarted, connectStarted}
	}
	conn, err := p.server.connect(p.ctx, p.database, "application_name="+p.server.prefix+"_probe")
	connectEnded := time.Now()
	if connectEnded.Sub(connectStarted) > p.connectTime[1].Sub(p.connectTime[0]) {
		p.connectTime = [2]time.Time{connectStarted, connectEnded}
	}
	if err != nil {
		return nil, err
	}
	p.connected = append(p.connected, int32(conn.PgConn().PID()))
	return conn, nil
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

type probeCommand struct {
	kind, begin, statement string
	timeout                time.Duration
	pid                    int32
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
	kind, timeout, pid := command.kind, command.timeout, command.pid
	if _, err := conn.Exec(p.ctx, command.begin); err != nil {
		result := p.failed(kind, trigger, tx, err)
		p.record(probeRun{result: result, terminal: terminal})
		return false, err
	}
	start := time.Now()
	_, err := conn.Exec(p.ctx, command.statement)
	took := time.Since(start)
	_, rollbackErr := conn.Exec(context.WithoutCancel(p.ctx), "rollback")
	result := probeResult{Run: p.run, Relation: p.relation.Name, Kind: kind, Trigger: trigger, Transaction: tx.transaction, LockTimeout: timeout, Took: took, Started: start, Ended: start.Add(took)}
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
				if !o.Client.Before(run.start) && !o.Client.After(run.end) && slices.Contains(o.WaitingProbes, run.pid) {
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
