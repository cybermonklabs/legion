//go:build e2e

package main

// The local-stack drives of the production check's negative control: TestCausePathsProductionControls
// starts the real envoy-dispatch as a login that is no superuser, on a database of the test's own,
// holds real transactions open on the paths the check classifies - an edit's version insert (an R1
// path), a title change's write at a moved lock wait's site, a transaction fixture of the test hook
// (a path of neither) - and drives a late and a failed observation through the authenticated test
// hook POST /api/v1/transactions/_test/fixture, and an edit that ends near 5 s, read on time and
// with the observer held across its look before 5 s, then judges each window with the check's own
// programs: `envoy-dispatch serving-processes` over the window's export and rollout events, and the
// judge, `envoy-dispatch cause-paths --local`, which runs the reader. Each case is one subtest,
// which fails unless the judge gives the verdict the check requires.
// scripts/e2e/dispatch-cause-paths-production.sh builds the binary and runs this test;
// scripts/e2e/docs/dispatch-cause-paths-production.md maps each case.

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/causepaths"
	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/dispatch/longtx/longtxtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The variables the driver script hands this test: the envoy-dispatch that serves, enumerates and
// judges (unset builds this checkout's), and the directory its exports and the judge's answers are
// kept in (unset keeps them in the test's own temporary directory).
const (
	cppDispatchBinEnv = "CAUSE_PATHS_E2E_DISPATCH_BIN"
	cppEvidenceEnv    = "CAUSE_PATHS_E2E_EVIDENCE"
)

// The two processes' pods, as their lines carry them in the export and their rollout events name
// them.
const (
	cppSourceA = "dispatch-cause-paths-a"
	cppSourceB = "dispatch-cause-paths-b"
)

// cppHold is how long a held transaction stays open past the moment its wait on the test's table
// lock is seen: past 5 s, and past the reader's first record of it, so its window holds a confirmed
// long transaction.
const cppHold = 7 * time.Second

// cppSettle is how long a case's window runs past its last answer, and how long after that the next
// case starts.
const cppSettle = time.Second

// cppSettleWhy is the reason each wait for a case's settle gives testwait.Span.
const cppSettleWhy = "the observer reads by wall-clock window, and the next case starts only once this case's window has closed, which no state of the run reports"

// The timing of the edits that end near 5 s, from their xact_start: the table each waits on is let
// go at cppStraddleEnd, after the observer's first read (4.5 s), so the transaction ends on the
// server before its look before 5 s (4.95 s), with as much room as that leaves for the edit's own
// statements after the wait, which a loaded runner can hold 400 ms and more; its client reads the
// ReadyForQuery that says so at cppStraddleTold, past 5 s, which the relay holds it back to. For
// the second edit the relay also holds back what the server sends the observer's connection from
// cppObserverHeldFrom, after the first read has answered, until cppObserverHeldUntil, past 5 s, so
// the look before 5 s comes late. Where the edit still ended past 5 s on the server, by its
// backend's state_change (cppHeld.ended), it was not short, and its case takes what a correct
// watch writes of it (cppEndedNear5s).
const (
	cppStraddleEnd       = 4600 * time.Millisecond
	cppStraddleTold      = 6500 * time.Millisecond
	cppObserverHeldFrom  = 4650 * time.Millisecond
	cppObserverHeldUntil = 5400 * time.Millisecond
)

// cppSigningKey is the session cookies' signing key both processes are given.
const cppSigningKey = "cause-paths-production-e2e-key"

// cppProcess is one Dispatch process of the test: its pod, when it started, and when it was killed,
// zero while it runs.
type cppProcess struct {
	*dispatchProcess
	source           string
	started, stopped time.Time
	records          txobsRecords
}

// cppRig is the processes under proof, their database and login, and where the evidence goes.
type cppRig struct {
	bin, evidence, home string
	admin, database     string
	role                string
	db                  *pgx.Conn
	a, b                *cppProcess
	transport           []map[string]any
	readings            int
	// relay is the relay every process reaches PostgreSQL through (cppRelay).
	relay *cppRelay
}

// newCppRig makes a login that is no superuser, an empty database it owns with the extensions the
// migrations take as given, and starts process A on it, as newTxobsRig does. Both processes settle
// a document 10 minutes after its edit, so no settlement runs inside the test.
func newCppRig(t *testing.T) *cppRig {
	t.Helper()
	rig := &cppRig{admin: os.Getenv(storetest.DatabaseURLEnv), bin: os.Getenv(cppDispatchBinEnv), evidence: os.Getenv(cppEvidenceEnv), home: t.TempDir()}
	if rig.admin == "" {
		t.Fatalf("%s names no Postgres server: this proof makes its database and login there", storetest.DatabaseURLEnv)
	}
	if rig.bin == "" {
		rig.bin = cmdtest.Build(t, "envoy-dispatch")
	}
	if rig.evidence == "" {
		rig.evidence = t.TempDir()
	}
	rig.transport = txobsTransport(t)
	owned := e2eOwnedDatabase(t, rig.admin, "cpp_", "dispatch_cpp", "create the processes' login")
	rig.database, rig.role, rig.db = owned.database, owned.role, owned.conn
	rig.relay = startCppRelay(t, owned.url)
	rig.a = rig.start(t, rig.relay.url, cppSourceA)
	return rig
}

// start starts a process on databaseURL, whose lines the export names source, and waits for it to
// be healthy and to write its observer's start.
func (rig *cppRig) start(t *testing.T, databaseURL, source string) *cppProcess {
	t.Helper()
	process := &cppProcess{source: source, started: time.Now()}
	// Both processes sign with one key, as every process of a deployment does: a process with a
	// key of its own refuses to register beside a live one that signs with another.
	process.dispatchProcess = startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: rig.bin, SigningKey: cppSigningKey, SettleDelay: 10 * time.Minute})
	if process.budget != 0 {
		t.Fatalf("the Postgres server gives each Dispatch process a connection budget of %d: this proof runs two processes at production's pool sizes (CI's server, with max_connections=1030)", process.budget)
	}
	process.waitHealthy(t)
	process.WaitForOutput(t, `msg="`+longtx.StartedMessage+`"`)
	return process
}

// lines is every record of process's log so far, read in-process for the test's own waits alone:
// every verdict is the check's own programs'.
func (p *cppProcess) lines(t *testing.T) []longtx.Line {
	t.Helper()
	return p.records.read(t, p.dispatchProcess, p.source)
}

// awaitCovered waits for a covered record of process written after after.
func (p *cppProcess) awaitCovered(t *testing.T, after time.Time) longtx.Line {
	t.Helper()
	return p.records.awaitCovered(t, p.dispatchProcess, p.source, after, 1, p.source+"'s covered record after "+after.Format(time.RFC3339Nano), "none yet")[0]
}

// cppIssue is an issue of the test's project and its spec document.
type cppIssue struct{ key, document string }

// issue creates an issue of the project CPP whose spec is "before".
func (rig *cppRig) issue(t *testing.T, title string) cppIssue {
	t.Helper()
	var created struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	body, err := json.Marshal(map[string]string{"project": "CPP", "title": title, "spec": "before"})
	if err != nil {
		t.Fatal(err)
	}
	answer := rig.a.call(t, http.MethodPost, "/api/v1/issues", string(body), http.StatusCreated)
	if err := json.Unmarshal(answer, &created); err != nil || created.Key == "" || created.PrimaryArtifactID == "" {
		t.Fatalf("create the issue %q: %v: %s", title, err, answer)
	}
	return cppIssue{key: created.Key, document: created.PrimaryArtifactID}
}

// edit sends an edit of issue's spec through process, replacing find with with: its transaction
// writes the document's next version, the version insert's R1 path.
func edit(process *cppProcess, issue cppIssue, find, with string) (httpAnswer, error) {
	body, err := json.Marshal(map[string]any{"ops": []map[string]string{{"op": "replace", "find": find, "with": with}}})
	if err != nil {
		return httpAnswer{}, err
	}
	return process.trySend(http.MethodPost, "/api/v1/artifacts/"+issue.document+"/edits", string(body), asUser(dispatchTestLogin))
}

// retitle sends a title change of issue through process: its transaction opens in writeIssue once
// it holds the issue's owner, a moved lock wait's site.
func retitle(process *cppProcess, issue cppIssue, title string) (httpAnswer, error) {
	body, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return httpAnswer{}, err
	}
	return process.trySend(http.MethodPatch, "/api/v1/issues/"+issue.key, string(body), asUser(dispatchTestLogin))
}

// cppHeld is one request whose transaction the test held open on a table lock.
type cppHeld struct {
	sent, seen, answered time.Time
	// tx is the held transaction's identity as the reader names it (longtx.TxID), read from the
	// database while it waited; xactStart its xact_start, and clientPort the port its connection
	// came from, the relay's side of it. ended is its backend's state_change once its transaction
	// ended on the server, where the case reads it (holdOn's readEnd), on the database's clock.
	tx         string
	xactStart  time.Time
	ended      time.Time
	clientPort int
	answer     httpAnswer
	err        error
}

// heldFor lets a held table go cppHold after its wait was seen.
func heldFor(held cppHeld) time.Time { return held.seen.Add(cppHold) }

// holdOn holds table in share mode in a transaction of the test's own, sends the request send makes,
// waits until exactly one backend of the processes' login waits on that lock inside a transaction,
// reads its identity, calls during, and lets the lock go at the time release names. A write that
// waits there has opened its transaction already: its earlier statements ran, and its holds were
// taken before it began. Where readEnd is set, it then reads when the transaction ended on the
// server, its backend idle while the relay still holds the answer back (cppHeld.ended).
func (rig *cppRig) holdOn(t *testing.T, table string, send func() (httpAnswer, error), during func(held cppHeld), release func(held cppHeld) time.Time, readEnd bool) cppHeld {
	t.Helper()
	ctx := context.Background()
	holder, err := pgx.Connect(ctx, rig.database)
	if err != nil {
		t.Fatalf("connect the lock holder: %v", err)
	}
	defer holder.Close(ctx)
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock holder: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "lock table "+pgx.Identifier{table}.Sanitize()+" in share mode"); err != nil {
		t.Fatalf("lock %s: %v", table, err)
	}
	var held cppHeld
	answered := make(chan struct{})
	var answer httpAnswer
	var sendErr error
	var answeredAt time.Time
	held.sent = time.Now()
	go func() {
		defer close(answered)
		answer, sendErr = send()
		answeredAt = time.Now()
	}()
	type waiter struct {
		pid, port int
		start     int64
		vxid      string
		xactStart time.Time
	}
	var waiters []waiter
	testwait.Until(t, "one backend of "+rig.role+" to wait on "+table+" inside its transaction", func() (string, bool) {
		rows, err := rig.db.Query(ctx, `
			select l.pid, coalesce(a.client_port, 0), (extract(epoch from a.backend_start) * 1000000)::bigint, v.virtualxid, a.xact_start
			from pg_locks l
			join pg_stat_activity a on a.pid = l.pid
			join pg_locks v on v.pid = l.pid and v.locktype = 'virtualxid' and v.mode = 'ExclusiveLock' and v.granted
			where not l.granted and l.locktype = 'relation' and l.relation = $1::regclass and a.usename = $2`, table, rig.role)
		if err != nil {
			t.Fatalf("read the waits on %s: %v", table, err)
		}
		waiters = waiters[:0]
		var w waiter
		if _, err := pgx.ForEachRow(rows, []any{&w.pid, &w.port, &w.start, &w.vxid, &w.xactStart}, func() error { waiters = append(waiters, w); return nil }); err != nil {
			t.Fatalf("read the waits on %s: %v", table, err)
		}
		return fmt.Sprintf("%d waiting: %+v", len(waiters), waiters), len(waiters) > 0
	})
	if len(waiters) != 1 {
		t.Fatalf("%d backends of %s wait on %s, want the held request's alone: %+v", len(waiters), rig.role, table, waiters)
	}
	held.seen = time.Now()
	held.tx = longtx.TxID(waiters[0].pid, time.UnixMicro(waiters[0].start), waiters[0].vxid)
	held.xactStart, held.clientPort = waiters[0].xactStart, waiters[0].port
	if during != nil {
		during(held)
	}
	testwait.Span(t, time.Until(release(held)), "the table is held until the case's release time, the stimulus the observer's window reads; nothing of the server shows the hold has lasted it")
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("let %s go: %v", table, err)
	}
	if readEnd {
		// Inside its transaction the backend reads 'idle in transaction' between statements, so
		// 'idle' is its end. The answer must still be held back: once the client has it, the
		// connection can run more and move state_change.
		held.ended = testwait.Until(t, "the held transaction's end on the server, its answer still held back", func() (time.Time, bool) {
			var state string
			var change *time.Time
			if err := rig.db.QueryRow(ctx, `select coalesce(state, ''), state_change from pg_stat_activity
				where pid = $1 and (extract(epoch from backend_start) * 1000000)::bigint = $2`, waiters[0].pid, waiters[0].start).Scan(&state, &change); err != nil {
				t.Fatalf("read the held backend's state: %v", err)
			}
			if state != "idle" || change == nil {
				return time.Time{}, false
			}
			return *change, true
		})
		select {
		case <-answered:
			t.Fatalf("the held request was answered before its transaction's end on the server was read")
		default:
		}
	}
	<-answered
	held.answer, held.err, held.answered = answer, sendErr, answeredAt
	return held
}

// cppRelay is a TCP relay between the processes and PostgreSQL that can hold back, on one
// connection, the ReadyForQuery that says its transaction ended: the transaction has ended on the
// server, and the process does not know it until the relay lets the message go. It is how an R1
// path's transaction ends unseen by its own client near 5 s while the observer's reads, on their
// own connection, stay on time. It can also hold back everything the server sends one connection
// over a span of time, which makes the observer's reads in that span late. Each connection is
// named by the port it comes to PostgreSQL from, which pg_stat_activity's client_port reads.
type cppRelay struct {
	url   string
	mu    sync.Mutex
	holds map[int]time.Time
	// pauses is, by port, the span in which what the server sends waits for the span's end.
	pauses map[int][2]time.Time
	ports  map[int]bool
	// done closes when the test ends, which ends every hold and pause.
	done <-chan struct{}
}

// startCppRelay listens on a loopback port of its own and relays each connection to databaseURL's
// host, and answers the relay with the URL that reaches it. It closes every connection when the
// test ends.
func startCppRelay(t *testing.T, databaseURL string) *cppRelay {
	t.Helper()
	target, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		t.Fatal("the database URL does not parse")
	}
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal("the database URL does not parse")
	}
	address := net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port)))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	done := make(chan struct{})
	relay := &cppRelay{holds: map[int]time.Time{}, pauses: map[int][2]time.Time{}, ports: map[int]bool{}, done: done}
	through := *target
	through.Host = listener.Addr().String()
	query := through.Query()
	query.Set("sslmode", "disable")
	through.RawQuery = query.Encode()
	relay.url = through.String()
	var conns sync.WaitGroup
	t.Cleanup(func() {
		close(done)
		_ = listener.Close()
		conns.Wait()
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", address)
			if err != nil {
				_ = client.Close()
				continue
			}
			port := server.LocalAddr().(*net.TCPAddr).Port
			relay.mu.Lock()
			relay.ports[port] = true
			relay.mu.Unlock()
			conns.Add(2)
			go func() {
				defer conns.Done()
				_, _ = io.Copy(server, client)
				_ = server.Close()
			}()
			go func() {
				defer conns.Done()
				relay.forward(client, server, port)
				_ = client.Close()
			}()
			go func() {
				<-done
				_ = client.Close()
				_ = server.Close()
			}()
		}
	}()
	return relay
}

// holdEnd holds back the next ReadyForQuery with status I on the connection from port until until.
func (r *cppRelay) holdEnd(t *testing.T, port int, until time.Time) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ports[port] {
		t.Fatalf("no connection of the relay comes from port %d", port)
	}
	r.holds[port] = until
}

// take answers the hold armed on port and disarms it, zero where none is.
func (r *cppRelay) take(port int) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	until := r.holds[port]
	delete(r.holds, port)
	return until
}

// pause holds back what the server sends the connection from port from from until until: what the
// relay reads from it in that span, it writes at the span's end.
func (r *cppRelay) pause(t *testing.T, port int, from, until time.Time) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ports[port] {
		t.Fatalf("no connection of the relay comes from port %d", port)
	}
	r.pauses[port] = [2]time.Time{from, until}
}

// pausedUntil is the end of the pause on port at now, zero where none holds then.
func (r *cppRelay) pausedUntil(port int, now time.Time) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if span, ok := r.pauses[port]; ok && !now.Before(span[0]) && now.Before(span[1]) {
		return span[1]
	}
	return time.Time{}
}

// waitUntil holds the relay's goroutine until until, and answers false where the test ended
// first.
func (r *cppRelay) waitUntil(until time.Time) bool {
	select {
	case <-time.After(time.Until(until)):
		return true
	case <-r.done:
		return false
	}
}

// forward copies the server's messages to the client, reading each message's type and length
// (every message the server sends after a startup without TLS is typed), and at a ReadyForQuery
// with status I that a hold is armed for, writes what came before it and waits for the hold's end
// before writing it. What it reads during a pause waits for the pause's end.
func (r *cppRelay) forward(to, from net.Conn, port int) {
	buffer := make([]byte, 32<<10)
	var header [5]byte
	filled, remaining := 0, 0
	var kind byte
	for {
		n, err := from.Read(buffer)
		if until := r.pausedUntil(port, time.Now()); !until.IsZero() && !r.waitUntil(until) {
			return
		}
		data, written, start := buffer[:n], 0, -1
		for i := 0; i < n; {
			if remaining == 0 {
				if filled == 0 {
					start = i
				}
				take := min(5-filled, n-i)
				copy(header[filled:], data[i:i+take])
				filled += take
				i += take
				if filled == 5 {
					kind, filled = header[0], 0
					remaining = max(int(binary.BigEndian.Uint32(header[1:]))-4, 0)
				}
				continue
			}
			if kind == 'Z' && remaining == 1 && data[i] == 'I' {
				if until := r.take(port); !until.IsZero() {
					hold := i
					if start >= 0 {
						hold = start
					}
					if _, err := to.Write(data[written:hold]); err != nil {
						return
					}
					written = hold
					if !r.waitUntil(until) {
						return
					}
				}
			}
			take := min(remaining, n-i)
			i += take
			remaining -= take
		}
		if written < n {
			if _, err := to.Write(data[written:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// fixture sends run's fixture to process's test hook as the test's person.
func (p *cppProcess) fixture(run txobsRun) txobsRun {
	return txobsSend(p.dispatchProcess, run)
}

// fixtureCase runs run on process A and requires it to have completed its controlled work
// (txobsFixtureFaults), and answers it with its window: from its send to a settle past its answer.
func (rig *cppRig) fixtureCase(t *testing.T, run txobsRun) (txobsRun, time.Time, time.Time) {
	t.Helper()
	run = rig.a.fixture(run)
	if faults := txobsFixtureFaults(run); len(faults) != 0 {
		t.Fatalf("the %s fixture did not complete its controlled work:\n%s", run.way.name, strings.Join(faults, "\n"))
	}
	to := run.answered.Add(cppSettle)
	testwait.Span(t, time.Until(to.Add(cppSettle)), cppSettleWhy)
	return run, run.sent, to
}

// export writes the Cloud Logging export of the processes' lines, each line an entry in the form of
// the captured transport's first, after those entries, its pod the process's; a process of without
// is left out. It answers the file's path.
func (rig *cppRig) export(t *testing.T, label string, without ...*cppProcess) string {
	t.Helper()
	entries := slices.Clone(rig.transport)
	for _, process := range []*cppProcess{rig.a, rig.b} {
		if process == nil || slices.Contains(without, process) {
			continue
		}
		entries = append(entries, txobsEntries(t, rig.transport, process.Output.String(), process.source, "cause-paths-e2e-"+process.source+"-")...)
	}
	return rig.writeJSON(t, "export-"+label+".json", entries)
}

// events writes the rollout evidence of the processes, as GKE writes a pod's Kubernetes events to
// Cloud Logging: each process's Started at its start, and Killing at its kill. A local stack has
// no Kubernetes, so the test writes for each process it starts and kills the events a rollout
// would.
func (rig *cppRig) events(t *testing.T, label string) string {
	t.Helper()
	event := func(pod, reason string, at time.Time) map[string]any {
		return map[string]any{
			"insertId": "cause-paths-e2e-event-" + pod + "-" + reason, "logName": "projects/example-project/logs/events",
			"timestamp": at.UTC().Format(time.RFC3339Nano), "severity": "INFO",
			"resource": map[string]any{"type": "k8s_pod", "labels": map[string]any{"pod_name": pod, "namespace_name": "dispatch", "cluster_name": "example-cluster"}},
			"jsonPayload": map[string]any{
				"apiVersion": "v1", "kind": "Event", "reason": reason, "type": "Normal",
				"message":        reason + " container envoy-dispatch",
				"involvedObject": map[string]any{"kind": "Pod", "name": pod, "namespace": "dispatch"},
				"firstTimestamp": at.UTC().Format(time.RFC3339), "lastTimestamp": at.UTC().Format(time.RFC3339Nano),
			},
		}
	}
	var entries []map[string]any
	for _, process := range []*cppProcess{rig.a, rig.b} {
		if process == nil {
			continue
		}
		entries = append(entries, event(process.source, "Started", process.started))
		if !process.stopped.IsZero() {
			entries = append(entries, event(process.source, "Killing", process.stopped))
		}
	}
	return rig.writeJSON(t, "events-"+label+".json", entries)
}

func (rig *cppRig) writeJSON(t *testing.T, name string, value any) string {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(rig.evidence, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// run runs envoy-dispatch with args, keeps its standard output in the evidence directory as name,
// and answers it with the exit status, which must be one of codes.
func (rig *cppRig) run(t *testing.T, name string, codes []int, args ...string) ([]byte, int) {
	t.Helper()
	out, stderr, code, err := txobsCommand(rig.bin, rig.home, args...)
	if err != nil {
		t.Fatalf("run envoy-dispatch %s: %v", args[0], err)
	}
	if err := os.WriteFile(filepath.Join(rig.evidence, name), out, 0o644); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(codes, code) {
		t.Fatalf("envoy-dispatch %s exited %d, want one of %v: %s", args[0], code, codes, stderr)
	}
	return out, code
}

// judge reads [from, to] with the check's own programs: serving-processes over the window's export
// and the processes' rollout events, then the judge, cause-paths --local, over the export naming
// the processes it listed, in JSON and in text. Its exit status must agree with its verdict.
func (rig *cppRig) judge(t *testing.T, label string, from, to time.Time, without ...*cppProcess) causepaths.Report {
	t.Helper()
	rig.readings++
	name := fmt.Sprintf("%02d-%s", rig.readings, strings.Trim(txobsLabel.ReplaceAllString(strings.ToLower(label), "-"), "-"))
	export, events := rig.export(t, name, without...), rig.events(t, name)
	span := []string{"--from", from.UTC().Format(time.RFC3339Nano), "--to", to.UTC().Format(time.RFC3339Nano)}
	rig.run(t, "processes-"+name+".json", []int{0, 1}, append(append([]string{"serving-processes"}, span...), "--events", events, "--format", "json", export)...)
	processes := filepath.Join(rig.evidence, "processes-"+name+".json")
	judge := append(append([]string{"cause-paths"}, span...), "--local", "--processes", processes)
	out, code := rig.run(t, "report-"+name+".json", []int{0, 1}, append(judge, "--format", "json", "--text", filepath.Join(rig.evidence, "report-"+name+".txt"), export)...)
	var report causepaths.Report
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatalf("%s: the judge's answer is no report: %v", label, err)
	}
	if (code == 0) != (report.Verdict == causepaths.Pass) {
		t.Errorf("%s: the judge exited %d on a verdict of %s", label, code, report.Verdict)
	}
	return report
}

// cppLong is the long transaction of report with identity tx, and the path it is classified by.
func cppLong(report causepaths.Report, tx string) (causepaths.Transaction, bool) {
	for _, path := range report.ByPath {
		for _, transaction := range path.Transactions {
			if transaction.Tx == tx {
				return transaction, true
			}
		}
	}
	return causepaths.Transaction{}, false
}

func cppReasons(report causepaths.Report) string { return strings.Join(report.Reasons, "\n") }

// cppKnownShort holds report, of a window whose one transaction the observer proved short, to a
// pass with no long transaction, no coverage failure and no gap.
func cppKnownShort(report causepaths.Report) []string {
	if report.Verdict != causepaths.Pass || len(report.ByPath) != 0 || len(report.CoverageFailures) != 0 || len(report.Gaps) != 0 {
		return []string{fmt.Sprintf("reads %s, %d long paths, coverage failures %+v, %d gaps: %s",
			report.Verdict, len(report.ByPath), report.CoverageFailures, len(report.Gaps), cppReasons(report))}
	}
	return nil
}

// cppLateLookShort holds report, of a window whose one transaction, tx, ended before 5 s, to
// cppKnownShort, or, where its look before 5 s answered late and left it unresolved, to no long
// transaction and no gap, its coverage failures tx's alone and what a late look leaves of a
// transaction that ended before 5 s (longtxtest.LateLookFaults). A late look that settles it short
// by its backend's state_change leaves a pass.
func cppLateLookShort(report causepaths.Report, tx string) []string {
	if len(report.CoverageFailures) == 0 {
		return cppKnownShort(report)
	}
	var faults []string
	lines := make([]longtx.Line, 0, len(report.CoverageFailures))
	for _, record := range report.CoverageFailures {
		if record.Tx != "" && record.Tx != tx {
			faults = append(faults, fmt.Sprintf("a coverage failure of %s, not of %s: %+v", record.Tx, tx, record.Line))
		}
		lines = append(lines, record.Line)
	}
	faults = append(faults, longtxtest.LateLookFaults(lines)...)
	if len(report.ByPath) != 0 || len(report.Gaps) != 0 {
		faults = append(faults, fmt.Sprintf("%d long paths, %d gaps: %s", len(report.ByPath), len(report.Gaps), cppReasons(report)))
	}
	return faults
}

// cppSettledShort holds report's reading to one short record of tx: the transaction its backend's
// state_change, read idle, bounds within 5 s of its xact_start.
func cppSettledShort(report causepaths.Report, tx string) []string {
	var short []longtx.Line
	for _, line := range report.Reader.Verdict.Records {
		if line.Kind == longtx.ShortLine && line.Tx == tx {
			short = append(short, line)
		}
	}
	if tx == "" || len(short) != 1 || short[0].BoundMs > longtx.After.Milliseconds() || short[0].StateChange == "" {
		return []string{fmt.Sprintf("short records %+v, want one of %q bounded within 5 s by its backend's state_change", short, tx)}
	}
	return nil
}

// cppEndedNear5s holds report, of a window whose one transaction is held's, an edit let end on the
// server near 5 s, to what its end there, its backend's state_change, allows. Within 5 s of its
// xact_start it was short (cppLateLookShort). A loaded runner can hold its last statements past
// 5 s, and then a correct watch logs it as the window's one long transaction, with no gap and no
// coverage failure, or, where its reads proved neither side of 5 s, as a late look leaves it.
func cppEndedNear5s(report causepaths.Report, held cppHeld) []string {
	if held.ended.IsZero() {
		return []string{"the test read no end of the transaction on the server"}
	}
	if held.ended.Sub(held.xactStart) < longtx.After {
		return cppLateLookShort(report, held.tx)
	}
	if _, long := cppLong(report, held.tx); !long {
		return cppLateLookShort(report, held.tx)
	}
	transactions := 0
	for _, path := range report.ByPath {
		transactions += len(path.Transactions)
	}
	if transactions != 1 || len(report.Gaps) != 0 || len(report.CoverageFailures) != 0 {
		return []string{fmt.Sprintf("%d long transactions, %d gaps, coverage failures %+v, want %s alone: %s",
			transactions, len(report.Gaps), report.CoverageFailures, held.tx, cppReasons(report))}
	}
	return nil
}

// observerPort is the port process A's observer connection comes to PostgreSQL from, through
// the relay.
func (rig *cppRig) observerPort(t *testing.T) int {
	t.Helper()
	rows, err := rig.db.Query(context.Background(),
		`select client_port from pg_stat_activity where usename = $1 and application_name = 'dispatch-transaction-observer'`, rig.role)
	if err != nil {
		t.Fatalf("read the observer's connection: %v", err)
	}
	var ports []int
	var port int
	if _, err := pgx.ForEachRow(rows, []any{&port}, func() error { ports = append(ports, port); return nil }); err != nil {
		t.Fatalf("read the observer's connection: %v", err)
	}
	if len(ports) != 1 {
		t.Fatalf("the observer's connections come from ports %v, want one", ports)
	}
	return ports[0]
}

func TestCausePathsProductionControls(t *testing.T) {
	rig := newCppRig(t)
	rig.a.call(t, http.MethodPost, "/api/v1/projects", `{"key":"CPP","name":"Cause paths"}`, http.StatusCreated)
	issues := map[string]cppIssue{}
	for _, name := range []string{"short-edit", "short-retitle", "held-retitle", "held-edit", "straddle-edit", "held-observer-edit", "stopped-edit"} {
		issues[name] = rig.issue(t, "Cause paths "+name)
	}
	rig.a.awaitCovered(t, time.Now())

	// ── The windows, one after another ───────────────────────────────────────────────────────
	// Known short transactions on the paths the check fails on, and a 4.9 s fixture, side by side.
	shortFrom := time.Now()
	var shortEdit, shortRetitle httpAnswer
	var shortEditErr, shortRetitleErr error
	var shortRun txobsRun
	var side sync.WaitGroup
	side.Go(func() { shortEdit, shortEditErr = edit(rig.a, issues["short-edit"], "before", "after") })
	side.Go(func() { shortRetitle, shortRetitleErr = retitle(rig.a, issues["short-retitle"], "Retitled at once") })
	side.Go(func() { shortRun = rig.a.fixture(txobsAsk(txobsWays[0], 4900*time.Millisecond, false, 0)) })
	side.Wait()
	if shortEditErr != nil || shortEdit.status != http.StatusOK || shortRetitleErr != nil || shortRetitle.status != http.StatusOK {
		t.Fatalf("the short edit answered %s (%v) and the short title change %s (%v), want 200 each", shortEdit, shortEditErr, shortRetitle, shortRetitleErr)
	}
	if faults := txobsFixtureFaults(shortRun); len(faults) != 0 {
		t.Fatalf("the 4.9 s fixture did not complete its controlled work:\n%s", strings.Join(faults, "\n"))
	}
	shortTo := shortRun.answered.Add(cppSettle)
	testwait.Span(t, time.Until(shortTo.Add(cppSettle)), cppSettleWhy)

	// A 6 s fixture: a path neither R1 nor a moved wait reaches.
	censusRun, censusFrom, censusTo := rig.fixtureCase(t, txobsAsk(txobsWays[0], 6*time.Second, false, 0))

	// A title change held open: a moved lock wait's site, which R1 does not find.
	moved := rig.holdOn(t, "issues", func() (httpAnswer, error) {
		return retitle(rig.a, issues["held-retitle"], "Retitled behind a held table")
	}, nil, heldFor, false)
	movedTo := moved.answered.Add(cppSettle)
	testwait.Span(t, time.Until(movedTo.Add(cppSettle)), cppSettleWhy)

	// An edit held open: the version insert, an R1 path.
	r1 := rig.holdOn(t, "artifact_versions", func() (httpAnswer, error) { return edit(rig.a, issues["held-edit"], "before", "after") }, nil, heldFor, false)
	testwait.Span(t, time.Until(r1.answered.Add(2*cppSettle)), cppSettleWhy)
	for what, held := range map[string]cppHeld{"title change": moved, "edit": r1} {
		if held.err != nil || held.answer.status != http.StatusOK {
			t.Fatalf("the held %s answered %s (%v), want 200 once the table was let go", what, held.answer, held.err)
		}
	}

	// A late observation, a failed one, and two edits that end near 5 s.
	lateRun, lateFrom, lateTo := rig.fixtureCase(t, txobsAsk(txobsHeldObserver, 5300*time.Millisecond, false, 5800*time.Millisecond))
	failedRun, failedFrom, failedTo := rig.fixtureCase(t, txobsAsk(txobsHeldObserver, 7*time.Second, false, 7500*time.Millisecond))
	// An edit whose transaction ends on the server cppStraddleEnd after it began, its client told
	// only at cppStraddleTold, on an R1 path. The observer's first read, at 4.5 s, finds the
	// transaction open, and its look before 5 s, at 4.95 s, finds it gone, both on time on their
	// own connection: the client's bound then proves it short.
	straddle := rig.holdOn(t, "artifact_versions",
		func() (httpAnswer, error) { return edit(rig.a, issues["straddle-edit"], "before", "after") },
		func(held cppHeld) { rig.relay.holdEnd(t, held.clientPort, held.xactStart.Add(cppStraddleTold)) },
		func(held cppHeld) time.Time { return held.xactStart.Add(cppStraddleEnd) }, true)
	if straddle.err != nil || straddle.answer.status != http.StatusOK {
		t.Fatalf("the edit ending at %s answered %s (%v), want 200", cppStraddleEnd, straddle.answer, straddle.err)
	}
	straddleFrom, straddleTo := straddle.sent, straddle.answered.Add(cppSettle)
	testwait.Span(t, time.Until(straddleTo.Add(cppSettle)), cppSettleWhy)
	// The same edit with what the server sends the observer's connection held back across its look
	// before 5 s: that look answers past 5 s and finds the transaction gone, so by the client's
	// clock its end interval straddles 5 s on an R1 path, and the look finds its backend idle.
	observerPort := rig.observerPort(t)
	heldObserver := rig.holdOn(t, "artifact_versions",
		func() (httpAnswer, error) { return edit(rig.a, issues["held-observer-edit"], "before", "after") },
		func(held cppHeld) {
			rig.relay.holdEnd(t, held.clientPort, held.xactStart.Add(cppStraddleTold))
			rig.relay.pause(t, observerPort, held.xactStart.Add(cppObserverHeldFrom), held.xactStart.Add(cppObserverHeldUntil))
		},
		func(held cppHeld) time.Time { return held.xactStart.Add(cppStraddleEnd) }, true)
	if heldObserver.err != nil || heldObserver.answer.status != http.StatusOK {
		t.Fatalf("the edit ending at %s beside the held observer answered %s (%v), want 200", cppStraddleEnd, heldObserver.answer, heldObserver.err)
	}
	heldFrom, heldTo := heldObserver.sent, heldObserver.answered.Add(cppSettle)
	testwait.Span(t, time.Until(heldTo.Add(cppSettle)), cppSettleWhy)

	// A second process, which served beside A: a window both cover.
	rig.b = rig.start(t, rig.a.databaseURL, cppSourceB)
	bFirst := rig.b.awaitCovered(t, time.Now())
	bSecond := rig.b.awaitCovered(t, bFirst.Time)
	missingFrom, missingTo := bFirst.Time, bSecond.Time
	rig.b.awaitCovered(t, missingTo)
	rig.a.awaitCovered(t, missingTo)

	// An edit held open on B, which is killed after the reader's first record of it and before
	// its next.
	var killed time.Time
	stopped := rig.holdOn(t, "artifact_versions", func() (httpAnswer, error) { return edit(rig.b, issues["stopped-edit"], "before", "after") }, func(held cppHeld) {
		testwait.Until(t, "B's first record of its held edit", func() (string, bool) {
			for _, line := range rig.b.lines(t) {
				if line.Kind == longtx.OpenLine && line.Tx == held.tx {
					return "", true
				}
			}
			return "no open record of " + held.tx, false
		})
		if age := time.Since(held.seen); age > 9*time.Second {
			t.Fatalf("B's first record of its held edit came %s after its wait was seen, too near its next to kill B before it", age)
		}
		if err := rig.b.Cmd.Process.Kill(); err != nil {
			t.Fatalf("kill B: %v", err)
		}
		killed = time.Now()
		rig.b.stopped = killed
		rig.b.WaitExit(t, "SIGKILL")
	}, heldFor, false)
	stoppedFrom, stoppedTo := stopped.sent.Add(-time.Second), killed.Add(time.Second)
	rig.a.awaitCovered(t, stoppedTo)

	// ── What the judge must read of each window ──────────────────────────────────────────────
	// The 4.9 s fixture's own records are held by its check (txobsHeldUnder5s); where it has any,
	// they may leave the window short of a pass, and nothing else may.
	t.Run("positive control: known short transactions with full coverage pass", func(t *testing.T) {
		report := rig.judge(t, "positive control", shortFrom, shortTo)
		fixture := txobsLinesOf(report.Reader.Verdict.Records, shortRun)
		txobsReport(t, txobsHeldUnder5s(shortRun, fixture))
		if len(fixture) == 0 && report.Verdict != causepaths.Pass || len(report.Gaps) != 0 {
			t.Errorf("known short transactions read %s, %d gaps: %s", report.Verdict, len(report.Gaps), cppReasons(report))
		}
		for _, path := range report.ByPath {
			for _, transaction := range path.Transactions {
				if len(fixture) == 0 || transaction.Tx != shortRun.tx(0) {
					t.Errorf("a long transaction %s on %s in a window of known short transactions: %s", transaction.Tx, path.ID, cppReasons(report))
				}
			}
		}
		for _, record := range report.CoverageFailures {
			if len(txobsLinesOf([]longtx.Line{record.Line}, shortRun)) == 0 {
				t.Errorf("short-case coverage noise, reported rather than accepted or thresholded away: %s %s reason=%s tx=%s path=%q", record.Source, record.Time.Format(time.RFC3339Nano), record.Reason, record.Tx, record.Path)
			}
		}
	})

	t.Run("a 6 s hold on a path neither R1 nor a moved wait reaches is in the census and does not fail", func(t *testing.T) {
		report := rig.judge(t, "census hold", censusFrom, censusTo)
		if report.Verdict != causepaths.Pass {
			t.Errorf("a census path's long transaction reads %s, want a pass: %s", report.Verdict, cppReasons(report))
		}
		tx, ok := cppLong(report, censusRun.tx(0))
		if !ok || tx.Class.Role != causepaths.Census {
			t.Errorf("the fixture's transaction %s reads %+v (%t), want a long transaction of the census", censusRun.tx(0), tx.Class, ok)
		}
		found := false
		for _, path := range report.Census.Paths {
			if strings.HasPrefix(path.Path, txobsWays[0].pathPrefix()) && path.Count >= 1 && path.LongestAgeMs >= longtx.After.Milliseconds() {
				found = true
			}
		}
		if !found {
			t.Errorf("the census reads %+v, want the fixture's path with its count and an age past 5 s", report.Census.Paths)
		}
	})

	t.Run("a 6 s hold on a moved lock wait R1 does not find does not pass", func(t *testing.T) {
		report := rig.judge(t, "moved wait hold", moved.sent, movedTo)
		tx, ok := cppLong(report, moved.tx)
		if report.Verdict != causepaths.Fail || !ok || tx.Class.Role != causepaths.MovedWait {
			t.Errorf("the held title change %s reads %s, classified %+v (%t), want a fail on a moved wait: %s", moved.tx, report.Verdict, tx.Class, ok, cppReasons(report))
		}
	})

	t.Run("a 6 s hold on an R1 path past the window's end is a confirmed long transaction", func(t *testing.T) {
		report := rig.judge(t, "R1 past the end", r1.sent.Add(-time.Second), r1.seen.Add(6*time.Second))
		tx, ok := cppLong(report, r1.tx)
		if report.Verdict != causepaths.Fail || !ok || tx.Class.Role != causepaths.R1 || tx.Class.ID != "version-insert" {
			t.Errorf("the held edit %s reads %s, classified %+v (%t), want a fail on the R1 path version-insert: %s", r1.tx, report.Verdict, tx.Class, ok, cppReasons(report))
		}
	})

	t.Run("a 6 s hold on an R1 path from before the window through its end is a confirmed long transaction", func(t *testing.T) {
		report := rig.judge(t, "R1 before through the end", r1.seen.Add(time.Second), r1.seen.Add(6*time.Second))
		tx, ok := cppLong(report, r1.tx)
		if report.Verdict != causepaths.Fail || !ok || tx.Class.Role != causepaths.R1 {
			t.Errorf("the held edit %s reads %s, classified %+v (%t), want a fail on an R1 path: %s", r1.tx, report.Verdict, tx.Class, ok, cppReasons(report))
		}
	})

	t.Run("a late observation is nonpassing", func(t *testing.T) {
		report := rig.judge(t, "late observation", lateFrom, lateTo)
		if report.Verdict == causepaths.Pass || len(report.CoverageFailures) == 0 || report.CoverageFailures[0].Reason != longtx.ReasonUnresolved {
			t.Errorf("the late observation of %s reads %s with coverage failures %+v, want nonpassing with an unresolved record: %s", lateRun.way.name, report.Verdict, report.CoverageFailures, cppReasons(report))
		}
	})

	t.Run("a failed observation is nonpassing", func(t *testing.T) {
		report := rig.judge(t, "failed observation", failedFrom, failedTo)
		reasons := map[string]bool{}
		for _, record := range report.CoverageFailures {
			reasons[record.Reason] = true
		}
		if report.Verdict == causepaths.Pass || !reasons[longtx.ReasonFailed] {
			t.Errorf("the failed observation of %s reads %s with coverage failures %+v, want nonpassing with a failed record: %s", failedRun.way.name, report.Verdict, report.CoverageFailures, cppReasons(report))
		}
	})

	t.Run("an end before the look before 5 s, its answer held back past 5 s, is proven short", func(t *testing.T) {
		report := rig.judge(t, "end before the look before 5 s", straddleFrom, straddleTo)
		t.Logf("the edit %s ended on the server %s after it began", straddle.tx, straddle.ended.Sub(straddle.xactStart))
		for _, fault := range cppEndedNear5s(report, straddle) {
			t.Errorf("the edit %s, which ended on the server %s after it began: %s", straddle.tx, straddle.ended.Sub(straddle.xactStart), fault)
		}
	})

	t.Run("an end interval straddling 5 s, the observer held across its look before 5 s, is settled short by its backend's state_change", func(t *testing.T) {
		report := rig.judge(t, "straddling end", heldFrom, heldTo)
		t.Logf("the edit %s ended on the server %s after it began", heldObserver.tx, heldObserver.ended.Sub(heldObserver.xactStart))
		faults := cppEndedNear5s(report, heldObserver)
		if heldObserver.ended.Sub(heldObserver.xactStart) < longtx.After {
			faults = append(cppKnownShort(report), cppSettledShort(report, heldObserver.tx)...)
		}
		for _, fault := range faults {
			t.Errorf("the edit %s, which ended on the server %s after it began and whose look before 5 s came late: %s", heldObserver.tx, heldObserver.ended.Sub(heldObserver.xactStart), fault)
		}
		// Where the edit read on time had its own look come late, it has the short record that look
		// leaves (cppLateLookShort); the control reads it without that record.
		onTime := rig.judge(t, "end before the look before 5 s, settled check", straddleFrom, straddleTo)
		onTime.Reader.Verdict.Records = slices.DeleteFunc(slices.Clone(onTime.Reader.Verdict.Records), func(line longtx.Line) bool {
			return line.Kind == longtx.ShortLine && line.Tx == straddle.tx
		})
		txobsControl(t, "the settled check of the edit whose look came late, over the edit read on time", cppSettledShort(onTime, straddle.tx))
	})

	t.Run("an export missing one serving process is nonpassing", func(t *testing.T) {
		whole := rig.judge(t, "both processes", missingFrom, missingTo)
		if whole.Verdict != causepaths.Pass || len(whole.Processes) != 2 {
			t.Errorf("the window both processes served reads %s with %d processes, want a pass of both: %s", whole.Verdict, len(whole.Processes), cppReasons(whole))
		}
		missing := rig.judge(t, "export without B", missingFrom, missingTo, rig.b)
		gap := false
		for _, process := range missing.Processes {
			for _, g := range process.Gaps {
				gap = gap || process.Source == cppSourceB && process.Enumerated && g.Reason == longtx.GapMissing
			}
		}
		if missing.Verdict == causepaths.Pass || !gap {
			t.Errorf("the export without B, which its rollout events name, reads %s with processes %+v, want nonpassing with B a missing process: %s", missing.Verdict, missing.Processes, cppReasons(missing))
		}
	})

	t.Run("a 6 s hold on an R1 path in another process that stops before its next record is found and marked incomplete", func(t *testing.T) {
		report := rig.judge(t, "R1 on a stopped process", stoppedFrom, stoppedTo)
		tx, ok := cppLong(report, stopped.tx)
		interrupted := false
		for _, process := range report.Processes {
			for _, g := range process.Gaps {
				interrupted = interrupted || process.Source == cppSourceB && g.Reason == longtx.GapInterrupted
			}
		}
		if report.Verdict == causepaths.Pass || !ok || tx.Class.Role != causepaths.R1 || tx.Ended || !interrupted {
			t.Errorf("B's held edit %s reads %s, classified %+v (%t, ended %t), B interrupted %t; want nonpassing, the R1 transaction with no end record and B's coverage interrupted: %s",
				stopped.tx, report.Verdict, tx.Class, ok, tx.Ended, interrupted, cppReasons(report))
		}
	})

	t.Logf("evidence: %s", rig.evidence)
}

// The relay must dial pgx's effective port when its URL omits one, including PGPORT's default.
func TestCppRelayDialsEffectivePort(t *testing.T) {
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	t.Setenv("PGPORT", strconv.Itoa(upstream.Addr().(*net.TCPAddr).Port))
	relay := startCppRelay(t, "postgres://postgres@127.0.0.1/postgres?sslmode=disable")
	through, err := url.Parse(relay.url)
	if err != nil {
		t.Fatal("the relay URL does not parse")
	}
	client, err := net.Dial("tcp", through.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	_ = upstream.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	server, err := upstream.Accept()
	if err != nil {
		t.Fatalf("the relay did not dial pgx's effective port for a URL with no port: %v", err)
	}
	defer server.Close()
	var got [1]byte
	_ = server.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(server, got[:]); err != nil || got[0] != 'x' {
		t.Fatalf("the relay did not forward the plaintext byte: %q (%v)", got, err)
	}
}

func TestCppRelayDisablesTLS(t *testing.T) {
	relay := startCppRelay(t, "postgres://postgres@127.0.0.1/postgres?sslmode=require")
	config, err := pgx.ParseConfig(relay.url)
	if err != nil {
		t.Fatal("the relay URL does not parse")
	}
	if config.TLSConfig != nil || len(config.Fallbacks) != 0 {
		t.Fatal("the relay URL enables TLS, but forward reads plaintext PostgreSQL frames")
	}
}
