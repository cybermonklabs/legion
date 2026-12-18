//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

type backendSample struct {
	At time.Time
	// Probe is the Seq of the probe that read it (backendProbe).
	Probe                   int
	PID                     uint32
	State                   string
	XactStart               *time.Time
	BackendXID, BackendXmin *string
	Query                   string
	// WaitEventType and WaitEvent are what the backend waited on as the probe read it, "" when it
	// waited on nothing.
	WaitEventType, WaitEvent string
}
type premiseViolation struct {
	Kind         string
	Conn         int
	PID          uint32
	Begin        time.Time
	Rule, Detail string
	// Witness is how unconfirmedEndRule judged a transaction whose ending ReadyForQuery the
	// relay never saw; zero for every other violation.
	Witness endWitness `json:",omitzero"`
}

// backendProbe is one answered pg_stat_activity read. Sent is taken before the read lists the
// backends to ask for, and the read asks for every backend a relay connection has named by then,
// so a probe sent after a connection named its backend asks for it, and that backend absent from
// the probe's samples was gone by Done, when the answer was read whole. Seq numbers the monitor's
// reads from 1 in the order it sent them, and each sample the read took has Seq as its Probe and
// Sent as its At: two probes sent within the same tenth of a second share no Seq.
type backendProbe struct {
	Seq        int
	Sent, Done time.Time
}
type backendMonitor struct {
	mu      sync.Mutex
	relays  []*pgrelay.Relay
	samples []backendSample
	// probes is every answered read, in the order the monitor sent them.
	probes []backendProbe
	err    error
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

func startBackendMonitor(t *testing.T, ctx context.Context, adminDSN string, relays ...*pgrelay.Relay) *backendMonitor {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	m := &backendMonitor{cancel: cancel, done: make(chan struct{}), relays: append([]*pgrelay.Relay(nil), relays...)}
	conn, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	go func() {
		defer close(m.done)
		defer conn.Close(context.Background())
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		seq := 0
		for {
			sent := time.Now()
			m.mu.Lock()
			active := append([]*pgrelay.Relay(nil), m.relays...)
			m.mu.Unlock()
			var pids []int32
			seen := map[uint32]bool{}
			for _, r := range active {
				for _, c := range r.Connections() {
					if c.PID != 0 && !c.Cancel && !seen[c.PID] {
						pids = append(pids, int32(c.PID))
						seen[c.PID] = true
					}
				}
			}
			if len(pids) > 0 {
				seq++
				rows, e := conn.Query(ctx, `select pid,state,xact_start,backend_xid::text,backend_xmin::text,left(query,64),coalesce(wait_event_type,''),coalesce(wait_event,'') from pg_stat_activity where pid=any($1)`, pids)
				if e == nil {
					var batch []backendSample
					for rows.Next() {
						s := backendSample{At: sent, Probe: seq}
						var pid int32
						e = rows.Scan(&pid, &s.State, &s.XactStart, &s.BackendXID, &s.BackendXmin, &s.Query, &s.WaitEventType, &s.WaitEvent)
						if e != nil {
							break
						}
						s.PID = uint32(pid)
						batch = append(batch, s)
					}
					rows.Close()
					if e == nil {
						e = rows.Err()
					}
					done := time.Now()
					m.mu.Lock()
					m.samples = append(m.samples, batch...)
					if e == nil {
						m.probes = append(m.probes, backendProbe{Seq: seq, Sent: sent, Done: done})
					}
					m.mu.Unlock()
				}
				if e != nil && ctx.Err() == nil {
					m.mu.Lock()
					m.err = e
					m.mu.Unlock()
					return
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return m
}
func (m *backendMonitor) AddRelay(r *pgrelay.Relay) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.relays = append(m.relays, r)
}
func (m *backendMonitor) Stop() { m.once.Do(func() { m.cancel(); <-m.done }) }
func (m *backendMonitor) Samples() []backendSample {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]backendSample(nil), m.samples...)
}
func (m *backendMonitor) Probes() []backendProbe {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]backendProbe(nil), m.probes...)
}

// Since copies the probes and samples sent at or after t under one lock. Both histories are
// appended in send order, and each sample's At is its probe's Sent.
func (m *backendMonitor) Since(t time.Time) ([]backendProbe, []backendSample) {
	m.mu.Lock()
	defer m.mu.Unlock()
	probe := sort.Search(len(m.probes), func(i int) bool { return !m.probes[i].Sent.Before(t) })
	sample := sort.Search(len(m.samples), func(i int) bool { return !m.samples[i].At.Before(t) })
	return append([]backendProbe(nil), m.probes[probe:]...), append([]backendSample(nil), m.samples[sample:]...)
}

func (m *backendMonitor) Err() error { m.mu.Lock(); defer m.mu.Unlock(); return m.err }
func sourceSQL(sql string) string    { return strings.ToLower(strings.Join(strings.Fields(sql), " ")) }

// The two portals export projection work declares: a per-row fill's (the store's
// auditProjectionCursor) and a run's (auditProjectionRunCursor). Neither name contains the other.
const (
	auditFillCursor = "audit_projection_v1"
	auditRunCursor  = "audit_projection_run_v1"
)

// auditProjectionSQL reports whether a statement is export projection work, a per-row fill's or
// a run's: it names one of their two portals.
func auditProjectionSQL(sql string) bool {
	q := sourceSQL(sql)
	return strings.Contains(q, auditFillCursor) || strings.Contains(q, auditRunCursor)
}

// sourceKindOf names the export source transaction tx is, from its statements: a per-row fill
// ("fill") or a run ("run") by the portal it declares first, else an export discovery or the lag
// sampler by its reads; "" for none of the four.
func sourceKindOf(tx pgrelay.Transaction) string {
	kind := ""
	for _, s := range tx.Statements {
		q := sourceSQL(s.SQL)
		if strings.HasPrefix(q, "declare "+auditFillCursor+" ") {
			return "fill"
		}
		if strings.HasPrefix(q, "declare "+auditRunCursor+" ") {
			return "run"
		}
		if strings.Contains(q, "from audit_generations g join audit_export_cursor") {
			kind = "discovery"
		}
		if strings.Contains(q, "select source_generation, phase, xact_id::text, last_id from audit_export_cursor") || strings.HasPrefix(q, "select min(at) from (select at from audit") || strings.HasPrefix(q, "select least( (select min(at) from (select at from audit") {
			kind = "sampler"
		}
	}
	return kind
}

// resourceIsSource names an export source transaction: a per-row fill, a run or a discovery.
func resourceIsSource(tx pgrelay.Transaction) bool {
	kind := sourceKindOf(tx)
	return kind == "fill" || kind == "run" || kind == "discovery"
}

// checkSourcePremise holds every export source transaction of txs that excluded does not leave
// out to the one live-client premise, whatever its kind: it is READ ONLY, its statements are its
// kind's closed list with one transaction-local idle bound, no statement or 100-ms backend_xid
// sample shows a transaction ID, and it ends within ten seconds of its BEGIN. A per-row fill and
// a run are READ COMMITTED, a discovery and the sampler REPEATABLE READ. A fill declares its
// SCROLL portal once and reads it with MOVE and FETCH; a run declares its NO SCROLL portal once
// and reads it with FETCH FORWARD alone, with no MOVE. It answers how many of each kind it
// checked and every violation.
func checkSourcePremise(txs []pgrelay.Transaction, samples []backendSample, excluded func(pgrelay.Transaction) bool) (map[string]int, []premiseViolation) {
	checked := map[string]int{}
	var violations []premiseViolation
	for _, tx := range txs {
		kind := sourceKindOf(tx)
		if kind == "" || excluded != nil && excluded(tx) {
			continue
		}
		checked[kind]++
		bad := func(rule, detail string) {
			violations = append(violations, premiseViolation{Kind: kind, Conn: tx.Conn, PID: tx.PID, Begin: tx.Begin, Rule: rule, Detail: detail})
		}
		if tx.End.IsZero() {
			bad("open", "source transaction did not confirm its end")
		} else if d := tx.End.Sub(tx.Begin); d > 10*time.Second {
			bad("duration", fmt.Sprintf("%.6f seconds", d.Seconds()))
		}
		if len(tx.Statements) == 0 {
			bad("read-only", "no BEGIN")
			continue
		}
		begin := sourceSQL(tx.Statements[0].SQL)
		if !strings.HasPrefix(begin, "begin ") || !strings.HasSuffix(begin, " read only") {
			bad("read-only", "BEGIN lacks READ ONLY")
		}
		projection := kind == "fill" || kind == "run"
		if projection && !strings.Contains(begin, "read committed") {
			bad("read-only", kind+" is not READ COMMITTED")
		}
		if !projection && !strings.Contains(begin, "repeatable read") {
			bad("read-only", "discovery/sampler is not REPEATABLE READ")
		}
		bounds, declares := 0, 0
		for _, s := range tx.Statements {
			q := sourceSQL(s.SQL)
			allowed := false
			switch {
			case strings.HasPrefix(q, "begin "):
				allowed = true
			case q == "commit" || q == "rollback":
				allowed = true
			case strings.HasPrefix(q, "select set_config("):
				idle := strings.Contains(q, "set_config('idle_in_transaction_session_timeout', '30s', true)")
				stmt := strings.Contains(q, "set_config('statement_timeout', $1, true)")
				if idle {
					bounds++
				}
				allowed = idle && (kind == "sampler" || !strings.Contains(q, "statement_timeout")) || kind == "sampler" && stmt
			case kind == "fill":
				allowed = strings.HasPrefix(q, "declare "+auditFillCursor+" scroll cursor without hold for with selected as materialized (") || strings.HasPrefix(q, "move absolute ") && strings.HasSuffix(q, " in "+auditFillCursor) || strings.HasPrefix(q, "fetch ") && strings.HasSuffix(q, " from "+auditFillCursor) || q == "close "+auditFillCursor
				if strings.HasPrefix(q, "declare ") {
					declares++
				}
			case kind == "run":
				_, forward := exportAbsolute(q, "fetch forward ", " from "+auditRunCursor)
				allowed = strings.HasPrefix(q, "declare "+auditRunCursor+" no scroll cursor without hold for with selected as materialized (") || forward || q == "close "+auditRunCursor
				if strings.HasPrefix(q, "declare ") {
					declares++
				}
			case kind == "discovery":
				allowed = strings.HasPrefix(q, "select g.state, c.phase,") && strings.Contains(q, "from audit_generations g join audit_export_cursor") || strings.HasPrefix(q, "select id, at from audit where source_generation = $1 and xact_id is null") || strings.HasPrefix(q, "select xact_id::text, id, at from audit where source_generation = $1 and xact_id is not null")
			case kind == "sampler":
				allowed = q == "select source_generation, phase, xact_id::text, last_id from audit_export_cursor" || strings.HasPrefix(q, "select min(at) from (select at from audit where source_generation = $1") || strings.HasPrefix(q, "select least( (select min(at) from (select at from audit where source_generation = $1") || q == "select clock_timestamp()"
			}
			if !allowed {
				bad("statement-list", "statement outside the closed "+kind+" list")
			}
			if strings.Contains(q, "pg_current_xact_id(") || strings.Contains(q, "txid_current(") {
				bad("xid", "statement assigns a transaction ID")
			}
		}
		if bounds != 1 {
			bad("statement-list", fmt.Sprintf("%d transaction-local idle-bound statements, want 1", bounds))
		}
		if kind == "fill" && declares != 1 {
			bad("statement-list", fmt.Sprintf("%d row selections per fill", declares))
		}
		if kind == "run" && declares != 1 {
			bad("statement-list", fmt.Sprintf("%d DECLAREs in a run, want its one NO SCROLL portal", declares))
		}
		for _, s := range samples {
			if sampleInTransaction(s, tx) && s.BackendXID != nil {
				bad("xid", "100-millisecond sample has backend_xid")
				break
			}
		}
	}
	return checked, violations
}

// sampleInTransaction reports whether s sampled tx's backend from its Begin to its End, if any.
func sampleInTransaction(s backendSample, tx pgrelay.Transaction) bool {
	return s.PID == tx.PID && !s.At.Before(tx.Begin) && (tx.End.IsZero() || !s.At.After(tx.End))
}

// safeRelayCapture preserves SQL identities, never parameter or row values. SQL text remains in
// memory for the closed statement-list assertion; a persisted statement carries only its first
// SQL word as its class.
func safeRelayCapture(t *testing.T, r *pgrelay.Relay) {
	t.Helper()
	type safe struct {
		Conn              int
		PID               uint32
		Ordinal           int
		Class             string
		Start, End, Ready time.Time
		Tag, Code         string
		Rows              int
		MaxRow            int64
		Formats           []int16
		Status            byte
		Action            pgrelay.Action
	}
	var out []safe
	for _, s := range r.Statements() {
		class := strings.Fields(s.SQL)
		q := ""
		if len(class) > 0 {
			q = class[0]
		}
		out = append(out, safe{s.Conn, s.PID, s.Ordinal, q, s.Start, s.End, s.Ready, s.Tag, s.Code, s.Rows, s.MaxRow, s.Formats, s.Status, s.Steered})
	}
	raw, _ := json.Marshal(out)
	auditFixtureCapture(t, "relay-transactions.json", []string{"pgrelay.Statements", "PostgreSQL", "real-protocol"}, string(raw), 0)
	raw, _ = json.Marshal(r.DataRows())
	auditFixtureCapture(t, "datarow-sizes.json", []string{"pgrelay.DataRows", "complete-wire-lengths"}, string(raw), 0)
}
