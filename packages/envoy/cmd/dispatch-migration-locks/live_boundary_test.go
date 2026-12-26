package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	liveBoundaryTable       = "control_505_live"
	liveBoundaryMode        = "ShareLock"
	liveBoundaryMinimumHold = 505 * time.Millisecond
	liveBoundaryHoldBack    = 400 * time.Millisecond
)

const liveBoundarySQL = set500 + `create table control_505_live_interval (
	pid integer not null,
	backend_start timestamptz not null,
	transaction text not null,
	xact_start timestamptz not null,
	post_acquisition timestamptz not null,
	post_hold timestamptz
);
lock table control_505_live in share mode;
insert into control_505_live_interval (pid, backend_start, transaction, xact_start, post_acquisition)
select a.pid, a.backend_start,
	(select l.virtualxid from pg_catalog.pg_locks l
		where l.pid = pg_catalog.pg_backend_pid() and l.locktype = 'virtualxid' and l.granted),
	a.xact_start, pg_catalog.clock_timestamp()
from pg_catalog.pg_stat_activity a where a.pid = pg_catalog.pg_backend_pid();
select pg_catalog.pg_sleep(0.505);
update control_505_live_interval set post_hold = pg_catalog.clock_timestamp();
`

type liveBoundaryIdentity struct {
	key          transactionKey
	backendStart time.Time
	xactStart    time.Time
}

func (i liveBoundaryIdentity) same(other liveBoundaryIdentity) bool {
	return i.key == other.key && i.backendStart.Equal(other.backendStart) && i.xactStart.Equal(other.xactStart)
}

type liveBoundaryPoll struct {
	Issued        time.Time `json:"client_issued"`
	Receipt       time.Time `json:"client_receipt"`
	Start         time.Time `json:"server_start"`
	End           time.Time `json:"server_end"`
	Backends      string    `json:"raw_backends"`
	Locks         string    `json:"raw_locks"`
	WaitingProbes string    `json:"raw_waiting_probes"`

	sample observation
}

func liveBoundaryHeld(row lockRow, oid uint32) bool {
	return row.LockType == "relation" && row.Relation == oid && row.Mode == liveBoundaryMode && row.Granted
}

func (p liveBoundaryPoll) holds(oid uint32) bool {
	return slices.ContainsFunc(p.sample.Locks, func(row lockRow) bool { return liveBoundaryHeld(row, oid) })
}

func (p liveBoundaryPoll) identity(oid uint32) (liveBoundaryIdentity, error) {
	ids := p.sample.transactionIDs()
	for i, row := range p.sample.Locks {
		if !liveBoundaryHeld(row, oid) {
			continue
		}
		at := slices.IndexFunc(p.sample.Backends, func(a backendState) bool { return a.PID == row.PID })
		if at < 0 || p.sample.Backends[at].BackendStart == nil || p.sample.Backends[at].XactStart == nil || clearedTransaction(ids[i]) {
			return liveBoundaryIdentity{}, fmt.Errorf("the granted sample gives no complete backend and transaction identity: lock %+v, activity %s", row, p.Backends)
		}
		return liveBoundaryIdentity{transactionKey{row.PID, ids[i]}, *p.sample.Backends[at].BackendStart, *p.sample.Backends[at].XactStart}, nil
	}
	return liveBoundaryIdentity{}, fmt.Errorf("the sample holds no granted %s on %s: %s", liveBoundaryMode, liveBoundaryTable, p.Locks)
}

type liveBoundaryInterval struct {
	PID             int32     `json:"pid"`
	BackendStart    time.Time `json:"backend_start"`
	Transaction     string    `json:"transaction"`
	XactStart       time.Time `json:"xact_start"`
	PostAcquisition time.Time `json:"post_acquisition"`
	PostHold        time.Time `json:"post_hold"`
}

type liveBoundaryEvidence struct {
	oid          uint32
	query        string
	private      liveBoundaryPoll
	exposed      liveBoundaryPoll
	consumed     []liveBoundaryPoll
	interval     liveBoundaryInterval
	intervalRead bool
}

func liveHoldBoundaryRow() controlRow {
	evidence := &liveBoundaryEvidence{}
	return controlRow{
		name:     "hold_505_live_delayed",
		file:     "20261207200018_control_hold_505_live_delayed.up.sql",
		pre:      "create table control_505_live (id bigint primary key);\n",
		sql:      liveBoundarySQL,
		kept:     []string{liveBoundaryTable},
		runs:     []controlRun{{kind: "discovery", relation: liveBoundaryTable, observeForTest: evidence.observe}},
		verdicts: "P P P F P",
		fails: map[string][]controlDiagnostic{
			ruleHoldTimer: {{relation: liveBoundaryTable, mode: "SHARE"}},
		},
		check: evidence.check,
	}
}

func liveBoundaryObserverSQL(scope observerScope, probes []int32, droppedOID uint32) (string, error) {
	const projection = "select a.pid, a.xact_start,"
	normal := observerSQL(scope, probes, droppedOID)
	if found := strings.Count(normal, projection); found != 1 {
		return "", fmt.Errorf("the normal observer query holds the activity projection %q %d times, want once", projection, found)
	}
	return strings.Replace(normal, projection, "select a.pid, a.backend_start, a.xact_start,", 1), nil
}

func (e *liveBoundaryEvidence) read(ctx context.Context, conn *pgx.Conn) (liveBoundaryPoll, error) {
	p := liveBoundaryPoll{Issued: time.Now()}
	var backends, locks, waiting []byte
	if err := conn.QueryRow(ctx, e.query, pgx.QueryExecModeSimpleProtocol).Scan(&p.Start, &backends, &locks, &waiting, &p.End); err != nil {
		return p, fmt.Errorf("observe the live boundary's locks: %w", err)
	}
	p.Receipt = time.Now()
	p.Backends, p.Locks, p.WaitingProbes = string(backends), string(locks), string(waiting)
	var err error
	p.sample, err = decodeObservation(p.Start, p.End, backends, locks, waiting)
	p.sample.Client = p.Receipt
	return p, err
}

func (e *liveBoundaryEvidence) observe(ctx context.Context, conn *pgx.Conn, scope observerScope, probes []int32, droppedOID uint32) (observation, error) {
	if e.query == "" {
		if err := conn.QueryRow(ctx, "select 'public.control_505_live'::pg_catalog.regclass::pg_catalog.oid").Scan(&e.oid); err != nil {
			return observation{}, fmt.Errorf("resolve the live boundary relation: %w", err)
		}
		var err error
		if e.query, err = liveBoundaryObserverSQL(scope, probes, droppedOID); err != nil {
			return observation{}, err
		}
	}
	poll, err := e.read(ctx, conn)
	if err != nil {
		return observation{}, err
	}
	if e.exposed.Receipt.IsZero() && poll.holds(e.oid) {
		e.private = poll
		earlier, err := poll.identity(e.oid)
		if err != nil {
			return observation{}, err
		}
		timer := time.NewTimer(time.Until(poll.Receipt.Add(liveBoundaryHoldBack)))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return observation{}, ctx.Err()
		case <-timer.C:
		}
		if poll, err = e.read(ctx, conn); err != nil {
			return observation{}, err
		}
		e.exposed = poll
		later, err := poll.identity(e.oid)
		if err != nil {
			return observation{}, err
		}
		if !later.same(earlier) {
			return observation{}, fmt.Errorf("the fresh delayed sample names another backend incarnation or transaction: earlier %+v, later %+v", earlier, later)
		}
	}
	e.consumed = append(e.consumed, poll)
	if !e.exposed.Receipt.IsZero() && !e.intervalRead && !poll.holds(e.oid) {
		if err := conn.QueryRow(ctx, "select pid, backend_start, transaction, xact_start, post_acquisition, post_hold from public.control_505_live_interval").
			Scan(&e.interval.PID, &e.interval.BackendStart, &e.interval.Transaction, &e.interval.XactStart, &e.interval.PostAcquisition, &e.interval.PostHold); err != nil {
			return observation{}, fmt.Errorf("read the committed fixture's post-acquisition interval: %w", err)
		}
		e.intervalRead = true
	}
	return poll.sample, nil
}

func (e *liveBoundaryEvidence) log(t *testing.T) {
	t.Helper()
	raw, err := json.Marshal(struct {
		Query       string               `json:"test_only_observer_sql"`
		QuerySHA256 string               `json:"test_only_observer_sql_sha256"`
		Private     liveBoundaryPoll     `json:"private_granted"`
		Exposed     liveBoundaryPoll     `json:"first_exposed_granted"`
		Consumed    []liveBoundaryPoll   `json:"consumed_polls"`
		HoldBack    time.Duration        `json:"client_monotonic_hold_back_ns"`
		Interval    liveBoundaryInterval `json:"fixture_interval"`
	}{e.query, fmt.Sprintf("%x", sha256.Sum256([]byte(e.query))), e.private, e.exposed, e.consumed, e.exposed.Issued.Sub(e.private.Receipt), e.interval})
	if err != nil {
		t.Errorf("encode the live boundary evidence: %v", err)
		return
	}
	t.Logf("live delayed-boundary raw evidence (each sample reads pg_stat_activity and pg_locks in one query, not in one atomic snapshot): %s", raw)
}

func (e *liveBoundaryEvidence) bracket(t *testing.T, held liveBoundaryIdentity) (after, end time.Time) {
	t.Helper()
	identities := transactionIdentities{}
	var sent time.Time
	exposed := false
	for _, poll := range e.consumed {
		first := poll.Start.Equal(e.exposed.Start)
		if !exposed && !first && poll.holds(e.oid) {
			t.Error("the reducer consumed a granted sample before the fresh delayed one")
		}
		ids := poll.sample.transactionIDs()
		aliases := identities.readResolved(poll.sample, ids)
		present := false
		for i, row := range poll.sample.Locks {
			present = present || resolvedTransactionKey(row, ids[i], aliases, i) == held.key
		}
		if exposed && !present {
			end = poll.End
			break
		}
		if exposed || !present {
			continue
		}
		for _, b := range poll.sample.Backends {
			if sent.IsZero() && b.PID == held.key.pid && b.XactStart != nil && b.XactStart.Equal(held.xactStart) &&
				b.QueryStart != nil && !b.QueryStart.Before(*b.XactStart) && b.Query != "" && strings.HasPrefix(liveBoundarySQL, b.Query) {
				sent = *b.QueryStart
			}
		}
		if exposed = first; !first {
			after = poll.Start
		}
	}
	if sent.After(after) {
		after = sent
	}
	if after.IsZero() {
		after = held.xactStart
	}
	return after, end
}

func (e *liveBoundaryEvidence) check(t *testing.T, got judged) {
	t.Helper()
	defer e.log(t)
	if len(got.runs) != 1 {
		t.Fatalf("the live boundary has %d runs, want one", len(got.runs))
	}
	run := got.runs[0]
	if run.Options.Kind != "discovery" || len(run.Options.Holders) != 0 || run.Options.Probes || len(run.Probes) != 0 || len(run.Children) != 1 || run.Children[0].Exit != 0 || run.Children[0].Interrupted != "" {
		t.Fatalf("the live boundary did not complete in one ordinary child with no holder and no probe: %+v", got.runs)
	}
	if e.private.Receipt.IsZero() || e.exposed.Receipt.IsZero() || !e.intervalRead {
		t.Fatalf("missing evidence: private granted sample at %s, exposed granted sample at %s, fixture interval read %t", e.private.Receipt, e.exposed.Receipt, e.intervalRead)
	}
	held, err := e.private.identity(e.oid)
	if err != nil {
		t.Fatal(err)
	}
	later, err := e.exposed.identity(e.oid)
	if err != nil {
		t.Fatal(err)
	}
	interval := e.interval
	recorded := liveBoundaryIdentity{transactionKey{interval.PID, interval.Transaction}, interval.BackendStart, interval.XactStart}
	if !later.same(held) || !recorded.same(held) {
		t.Fatalf("the private sample, the exposed sample and the fixture name different backend incarnations or transactions: %+v, %+v, %+v", held, later, recorded)
	}
	delay := e.exposed.Issued.Sub(e.private.Receipt)
	if delay < liveBoundaryHoldBack {
		t.Errorf("the fresh poll was issued %s after the private poll returned; want at least %s on the client's monotonic clock", delay, liveBoundaryHoldBack)
	}
	if !e.exposed.Start.After(e.private.End) {
		t.Errorf("the exposed sample starts %s, not after the private sample's end %s on the server's clock", clockText(e.exposed.Start), clockText(e.private.End))
	}
	for _, poll := range []liveBoundaryPoll{e.private, e.exposed} {
		if poll.End.Before(poll.Start) || poll.Receipt.Before(poll.Issued) || !poll.sample.Client.Equal(poll.Receipt) {
			t.Errorf("the sample did not retain its original server interval and client issue/receipt order: %+v", poll)
		}
	}
	kept := interval.PostHold.Sub(interval.PostAcquisition)
	if kept < liveBoundaryMinimumHold {
		t.Errorf("the fixture kept its lock %s after acquisition, want at least %s", kept, liveBoundaryMinimumHold)
	}
	if interval.PostAcquisition.After(e.exposed.End) || interval.PostHold.Before(e.exposed.Start) {
		t.Errorf("the fresh granted sample [%s, %s] did not overlap the fixture's post-acquisition interval [%s, %s]",
			clockText(e.exposed.Start), clockText(e.exposed.End), clockText(interval.PostAcquisition), clockText(interval.PostHold))
	}
	tx, lock, ok := committedHolding(run, liveBoundaryTable, liveBoundaryMode)
	if !ok || (transactionKey{tx.PID, tx.Transaction}) != held.key {
		t.Fatalf("the reducer read no committed SHARE of the sampled transaction %+v: %+v", held.key, run.Transactions)
	}
	after, end := e.bracket(t, held)
	if !lock.GrantAfter.Equal(after) || !lock.GrantBy.Equal(e.exposed.End) || !tx.End.Equal(end) || lock.Hold != end.Sub(after) {
		t.Errorf("the reducer reports the bracket [%s, %s], end %s and hold %s; the samples give [%s, %s], end %s and hold %s",
			clockText(lock.GrantAfter), clockText(lock.GrantBy), clockText(tx.End), lock.Hold, clockText(after), clockText(e.exposed.End), clockText(end), end.Sub(after))
	}
	if after.After(interval.PostAcquisition) {
		t.Errorf("the bracket starts %s, after the fixture already held its lock at %s", clockText(after), clockText(interval.PostAcquisition))
	}
	upper, fromFirstGranted := end.Sub(after), end.Sub(e.exposed.Start)
	if upper <= holdBound {
		t.Errorf("the upper bound T-A is %s, want past %s", upper, holdBound)
	}
	if fromFirstGranted < 0 || fromFirstGranted > holdBound {
		t.Errorf("timed from the first exposed granted sample's start, T-G is %s; it must stay within %s for this row to tell the two timers apart", fromFirstGranted, holdBound)
	}
	qualifying := 0
	for _, transaction := range run.Transactions {
		for _, l := range transaction.Locks {
			if l.Granted && shareOrStronger(l.Mode) && l.Relation == liveBoundaryTable {
				qualifying++
			}
		}
	}
	if qualifying != 1 {
		t.Errorf("the hold timer judges %d locks on %s, want the sampled one alone: another could fail the verdict under either timer: %+v", qualifying, liveBoundaryTable, run.Transactions)
	}
	if !strings.Contains(got.output, "grant bracket ["+clockText(lock.GrantAfter)+", "+clockText(e.exposed.End)+"], transaction end by "+clockText(tx.End)) {
		t.Error("the summary omitted the live reducer's A/G(End)/T endpoints")
	}
	summaryNames(t, got, liveBoundaryTable)
	t.Logf("live delayed-boundary bounds, not physical grant or commit times: A %s; G start %s, end %s; T %s; T-A %s; T-G %s; post-acquisition interval [%s, %s], %s; monotonic hold-back %s",
		clockText(after), clockText(e.exposed.Start), clockText(e.exposed.End), clockText(end), upper, fromFirstGranted,
		clockText(interval.PostAcquisition), clockText(interval.PostHold), kept, delay)
}
