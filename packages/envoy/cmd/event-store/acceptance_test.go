//go:build eventstorelive

// The live acceptance of the writer on quorum marks. It runs the writer against a real nats-server,
// whose writer login holds exactly natsgrant.EventStore, and the two-replica ClickHouse of
// testdata/compose.yaml, loaded with the store's own schema (testdata/events_0001_bus.sql) and the
// marks table (testdata/schema.sql), with the writer's ClickHouse user holding exactly its grants.
// testdata/run-live.sh starts the stack and runs these tests. Every case starts from empty tables
// and a stream of its own, so each runs alone under -run; the cases sized from R run after the
// measurement of R, or with R named in EVENTSTORE_RATE_R.

package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	writerUser     = "eventstore_writer"
	writerPassword = "writer"
	// codeAccessDenied is ACCESS_DENIED, and codeUnknownQuorumStatus UNKNOWN_STATUS_OF_INSERT
	// (ClickHouse's ErrorCodes.cpp).
	codeAccessDenied        = 497
	codeUnknownQuorumStatus = 319
	// deliveryBound is R1's bound: every captured message stored within 60 seconds of its publish.
	deliveryBound = 60 * time.Second
	// productionRate is the notification stream's arrival rate once the CI lane is on, which the
	// cases that keep a load running publish at.
	productionRate = 28
	// floorP is the acceptance's floor on P, ten times productionRate.
	floorP = 280
	// burstSeed and burstSize are the R measurement's seed, published with the writer stopped,
	// and its burst.
	burstSeed = 2560
	burstSize = 100000
	// burstPublishFloor is the publish rate the burst must reach for R to count.
	burstPublishFloor = 10000
	// noLossRate is the load k-no-loss's faults are injected under.
	noLossRate = 50
	// sizedRun is how long the cases sized from R publish after their event, and burstRun how long
	// the burst case publishes.
	sizedRun = 3 * time.Minute
	burstRun = 10 * time.Minute
)

// liveServices are the compose services of the replicas, each also its {replica} macro. The writer
// lists first and second; third is the unlisted replica of one case.
var liveServices = [3]string{"first", "second", "third"}

// writerGrants are events_writer's grants as the plan names them, as SHOW GRANTS prints them: the
// events tables, the transcripts it reads beside them, and system.replicas for rule 1's replica
// read, which the image's select_from_system_db_requires_grant refuses without it.
var writerGrants = []string{
	"GRANT SELECT, INSERT ON events.* TO eventstore_writer",
	"GRANT SELECT ON transcripts.* TO eventstore_writer",
	"GRANT SELECT ON system.replicas TO eventstore_writer",
}

// liveTables are the replicated tables rule 1 counts.
var liveTables = []string{"bus", "gaps", "writer_marks", "bus_items"}

// TestEventStoreProcess is the writer process a live case starts: this test binary run again with
// EVENTSTORE_CHILD set, so a case can kill it, freeze it with SIGSTOP, or start it again, as a
// real process. EVENTSTORE_HOLD names an insert to park it at (holdPoint).
func TestEventStoreProcess(t *testing.T) {
	if os.Getenv("EVENTSTORE_CHILD") == "" {
		t.Skip("a live case's writer process, which runs only as one")
	}
	// testnats unsets NATS_NKEY_SEED in every process that imports it, so the case passes the
	// writer's seed under a name of its own.
	t.Setenv("NATS_NKEY_SEED", os.Getenv("EVENTSTORE_NKEY_SEED"))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	spec := os.Getenv("EVENTSTORE_HOLD")
	if spec == "" {
		if err := run(ctx); err != nil {
			t.Fatal(err)
		}
		return
	}
	hold, err := parseHold(spec)
	if err != nil {
		t.Fatal(err)
	}
	client, err := bus.Connect(splitList(os.Getenv("NATS_URLS")), bus.WithName("event-store"), bus.WithInboxPrefix(natsgrant.EventStoreInbox))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	tm := defaultTiming()
	w := newWriter(clientStream(client), captureFilters, newClickhouse(splitList(os.Getenv("CLICKHOUSE_URLS")), os.Getenv("CLICKHOUSE_USER"), os.Getenv("CLICKHOUSE_PASSWORD"), tm), tm)
	w.hooks = hooks{beforeInsert: hold.beforeInsert}
	if err := w.serve(ctx); err != nil {
		t.Fatal(err)
	}
}

// holdMarker is the line a held writer writes once it reaches its hold.
const holdMarker = "EVENTSTORE-HOLD reached"

// holdPoint parks the writer at the first insert that matches it: a loop and a table, and, when
// named, the table of that loop's insert just before it (after=) and the fewest rows (rows>=).
// Reached, it writes holdMarker and waits for a line on stdin, which the case sends to let the
// insert go; a writer the case kills never goes on.
type holdPoint struct {
	loop    loopName
	table   string
	after   string
	minRows int

	mu      sync.Mutex
	last    map[loopName]string
	reached bool
}

func parseHold(spec string) (*holdPoint, error) {
	fields := strings.Split(spec, ":")
	if len(fields) < 2 {
		return nil, fmt.Errorf("hold %q: want <loop>:<table>[:after=<table>][:rows>=<n>]", spec)
	}
	h := &holdPoint{loop: loopName(fields[0]), table: fields[1], last: map[loopName]string{}}
	for _, field := range fields[2:] {
		switch {
		case strings.HasPrefix(field, "after="):
			h.after = strings.TrimPrefix(field, "after=")
		case strings.HasPrefix(field, "rows>="):
			n, err := strconv.Atoi(strings.TrimPrefix(field, "rows>="))
			if err != nil {
				return nil, fmt.Errorf("hold %q: %w", spec, err)
			}
			h.minRows = n
		default:
			return nil, fmt.Errorf("hold %q: unknown field %q", spec, field)
		}
	}
	return h, nil
}

func (h *holdPoint) beforeInsert(ctx context.Context, at insertPoint) {
	h.mu.Lock()
	previous := h.last[at.loop]
	h.last[at.loop] = at.table
	match := !h.reached && at.loop == h.loop && at.table == h.table && (h.after == "" || previous == h.after) && at.rows >= h.minRows
	h.reached = h.reached || match
	h.mu.Unlock()
	if !match {
		return
	}
	fmt.Fprintf(os.Stderr, "%s %s:%s rows=%d quorum=%d\n", holdMarker, at.loop, at.table, at.rows, at.quorum)
	released := make(chan struct{})
	go func() {
		if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err == nil {
			close(released)
		}
	}()
	select {
	case <-released:
	case <-ctx.Done():
	}
}

// liveRig is the stack a live test runs on: the compose project's replicas, which writer processes
// reach through relays that keep one address across restarts and the test reaches directly as the
// server's admin; a NATS server whose writer login holds exactly the event-store grant; the writer
// processes the test starts; and a log directory per case.
type liveRig struct {
	t       *testing.T
	project string
	admin   *http.Client
	// ports is each running replica's own address, "" for one that is not running.
	ports  [3]string
	relays [3]*replicaRelay
	server *testnats.Granted
	seed   string
	nc     *nats.Conn
	js     nats.JetStreamContext
	root   string
	logDir string
	// caseDir is the running case's log directory.
	caseDir string
	writers []*liveWriter
	// id is the running case's stream id.
	id                     string
	storeSchema, ownSchema []string
	// rate is R as the rates case measured it.
	rate float64
}

func newLiveRig(t *testing.T) *liveRig {
	t.Helper()
	project := os.Getenv("EVENTSTORE_COMPOSE_PROJECT")
	if project == "" {
		t.Fatal("EVENTSTORE_COMPOSE_PROJECT is required: run testdata/run-live.sh")
	}
	r := &liveRig{t: t, project: project, admin: &http.Client{Timeout: 3 * time.Minute}}
	var err error
	if r.storeSchema, err = readStatements("testdata/events_0001_bus.sql"); err != nil {
		t.Fatal(err)
	}
	if r.ownSchema, err = readStatements("testdata/schema.sql"); err != nil {
		t.Fatal(err)
	}
	for i := range r.relays {
		if r.relays[i], err = newReplicaRelay(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(r.relays[i].close)
	}
	for i := range 2 {
		r.attach(i)
	}
	seed, public := testnats.User(t)
	grant := natsgrant.EventStore()
	r.seed = seed
	r.server = testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	r.nc = testnats.Connect(t, r.server.AdminURL)
	t.Cleanup(r.nc.Close)
	if r.js, err = r.nc.JetStream(nats.PublishAsyncMaxPending(4096), testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	if r.root = os.Getenv("EVENTSTORE_LOG_DIR"); r.root == "" {
		if r.root, err = os.MkdirTemp("", "event-store-live-"); err != nil {
			t.Fatal(err)
		}
	}
	r.logDir = filepath.Join(r.root, t.Name())
	if err := os.MkdirAll(r.logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.caseDir = r.logDir
	t.Logf("event-store live logs: %s", r.logDir)
	t.Cleanup(r.killWriters)
	return r
}

// run runs f as the subtest name, with a log directory of its own, and records its outcome and
// duration in the run's results file.
func (r *liveRig) run(name string, f func()) bool {
	parent, parentDir := r.t, r.caseDir
	return parent.Run(name, func(t *testing.T) {
		r.t = t
		r.caseDir = filepath.Join(r.logDir, strings.ReplaceAll(strings.TrimPrefix(t.Name(), parent.Name()+"/"), "/", "_"))
		if err := os.MkdirAll(r.caseDir, 0o755); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		defer func() {
			outcome := "PASS"
			if t.Failed() {
				outcome = "FAIL"
			}
			took := time.Since(started).Round(time.Second)
			r.note("%s %s in %s", t.Name(), outcome, took)
			r.appendFile(filepath.Join(r.root, "results.tsv"), fmt.Sprintf("%s\t%s\t%s\t%s\n", time.Now().UTC().Format(time.RFC3339), t.Name(), outcome, took))
			r.t, r.caseDir = parent, parentDir
		}()
		f()
	})
}

// note logs a line of the case's evidence to the test's output and to the case's notes.log.
func (r *liveRig) note(format string, args ...any) {
	r.t.Helper()
	line := fmt.Sprintf(format, args...)
	r.t.Log(line)
	r.appendFile(filepath.Join(r.caseDir, "notes.log"), time.Now().UTC().Format(time.RFC3339)+" "+line+"\n")
}

func (r *liveRig) appendFile(path, text string) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		r.t.Logf("append %s: %v", path, err)
		return
	}
	defer file.Close()
	_, _ = file.WriteString(text)
}

func (r *liveRig) until(what string, within time.Duration, check func() (bool, string)) {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		done, state := check()
		if done {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out after %s waiting for %s; last seen: %s", within, what, state)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (r *liveRig) waitFor(what string, within time.Duration, check func() bool) {
	r.t.Helper()
	r.until(what, within, func() (bool, string) { return check(), "not yet" })
}

// The stack.

func (r *liveRig) compose(args ...string) string {
	r.t.Helper()
	out, err := exec.Command("docker", append([]string{"compose", "-p", r.project, "-f", "testdata/compose.yaml", "--profile", "third"}, args...)...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("docker compose %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// attach reads replica i's address from compose, which a start can move, points its relay there and
// waits until it answers.
func (r *liveRig) attach(i int) {
	r.t.Helper()
	address := r.compose("port", liveServices[i], "8123")
	r.ports[i] = "http://" + address
	r.relays[i].retarget(address)
	r.until("the "+liveServices[i]+" replica to answer", 2*time.Minute, func() (bool, string) {
		_, err := r.sql(i, "SELECT 1")
		return err == nil, fmt.Sprint(err)
	})
}

func (r *liveRig) startReplica(i int) {
	r.t.Helper()
	if i == 2 {
		r.compose("up", "-d", "--no-recreate", liveServices[i])
	} else {
		r.compose("start", liveServices[i])
	}
	r.attach(i)
}

// stopReplica stops replica i's server, and killReplica kills it with SIGKILL, as a crashed node.
func (r *liveRig) stopReplica(i int) { r.down(i, "stop") }
func (r *liveRig) killReplica(i int) { r.down(i, "kill") }

func (r *liveRig) down(i int, how string) {
	r.t.Helper()
	r.compose(how, liveServices[i])
	r.ports[i] = ""
	r.relays[i].retarget("")
}

func (r *liveRig) keeper(command string) string {
	r.t.Helper()
	// Keeper runs as the run's user, whose HOME in the container is /, where keeper-client could
	// not write its history.
	return r.compose("exec", "-T", "-e", "HOME=/tmp", "keeper", "clickhouse", "keeper-client", "--host", "localhost", "--port", "9181", "-q", command)
}

func (r *liveRig) sql(i int, query string) (string, error) { return r.post(i, nil, query) }

// post sends body to replica i as the server's admin, with params in the URL.
func (r *liveRig) post(i int, params url.Values, body string) (string, error) {
	if r.ports[i] == "" {
		return "", fmt.Errorf("the %s replica is not running", liveServices[i])
	}
	endpoint := r.ports[i] + "/"
	if params != nil {
		endpoint += "?" + params.Encode()
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth("test", "test")
	resp, err := r.admin.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		code, _ := strconv.Atoi(resp.Header.Get("X-ClickHouse-Exception-Code"))
		return "", &clickhouseError{status: resp.Status, code: code, detail: strings.TrimSpace(string(answer))}
	}
	return strings.TrimSpace(string(answer)), nil
}

func (r *liveRig) must(i int, query string) string {
	r.t.Helper()
	answer, err := r.sql(i, query)
	if err != nil {
		r.t.Fatalf("%s on the %s replica: %v", strings.Join(strings.Fields(query), " "), liveServices[i], err)
	}
	return answer
}

// onRunning runs query on every running replica.
func (r *liveRig) onRunning(query string) {
	r.t.Helper()
	for i := range liveServices {
		if r.ports[i] != "" {
			r.must(i, query)
		}
	}
}

// insertAdmin inserts body into events.table on replica i as the server's admin, with quorum 2.
func (r *liveRig) insertAdmin(i int, table string, body []byte) {
	r.t.Helper()
	params := url.Values{"query": {"INSERT INTO events." + table + " FORMAT JSONEachRow"}, "insert_quorum": {"2"}, "async_insert": {"0"}, "deduplicate_insert": {"disable"}}
	if _, err := r.post(i, params, string(body)); err != nil {
		r.t.Fatalf("insert into events.%s on the %s replica: %v", table, liveServices[i], err)
	}
}

func exceptionCode(err error) int {
	var refused *clickhouseError
	if errors.As(err, &refused) {
		return refused.code
	}
	return 0
}

// readStatements reads a schema file's statements, its comment lines left out.
func readStatements(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var statements []string
	for chunk := range strings.SplitSeq(string(data), ";") {
		var lines []string
		for line := range strings.SplitSeq(chunk, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "--") {
				lines = append(lines, line)
			}
		}
		if statement := strings.TrimSpace(strings.Join(lines, "\n")); statement != "" {
			statements = append(statements, statement)
		}
	}
	return statements, nil
}

func (r *liveRig) createSchema(i int) {
	r.t.Helper()
	r.must(i, "CREATE DATABASE IF NOT EXISTS events")
	for _, statement := range append(slices.Clone(r.storeSchema), r.ownSchema...) {
		r.must(i, statement)
	}
}

// createWriterUser makes events_writer anew on replica i with exactly its grants.
func (r *liveRig) createWriterUser(i int) {
	r.t.Helper()
	r.must(i, "DROP SETTINGS PROFILE IF EXISTS event_store_views")
	r.must(i, "DROP USER IF EXISTS "+writerUser)
	r.must(i, "CREATE USER "+writerUser+" IDENTIFIED BY '"+writerPassword+"'")
	for _, grant := range writerGrants {
		r.must(i, grant)
	}
}

// fresh starts a case from nothing: no writer, first and second running with empty tables and the
// writer's user as the plan grants it, no third replica, no failpoint, and a stream of its own
// named id.
func (r *liveRig) fresh(id string) {
	r.t.Helper()
	r.killWriters()
	for i := range 2 {
		if r.ports[i] == "" {
			r.startReplica(i)
		}
	}
	r.removeThird()
	for i := range 2 {
		r.must(i, "SYSTEM DISABLE FAILPOINT replicated_queue_fail_next_entry")
		r.must(i, "DROP DATABASE IF EXISTS events SYNC")
	}
	for i := range 2 {
		r.createSchema(i)
		r.createWriterUser(i)
	}
	if err := r.js.DeleteStream(streamName); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
		r.t.Fatal(err)
	}
	if _, err := r.js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: id}}); err != nil {
		r.t.Fatal(err)
	}
	r.id = id
}

// removeThird drops the third replica's tables, so Keeper registers it for none, and removes its
// container.
func (r *liveRig) removeThird() {
	r.t.Helper()
	if r.compose("ps", "-a", "-q", liveServices[2]) == "" {
		return
	}
	if r.ports[2] == "" {
		r.startReplica(2)
	}
	r.must(2, "DROP DATABASE IF EXISTS events SYNC")
	r.compose("rm", "-s", "-f", liveServices[2])
	r.ports[2] = ""
	r.relays[2].retarget("")
}

func (r *liveRig) key() string { return streamKey(streamName, r.id) }

func (r *liveRig) streamInfo() *nats.StreamInfo {
	r.t.Helper()
	info, err := r.js.StreamInfo(streamName)
	if err != nil {
		r.t.Fatal(err)
	}
	return info
}

func (r *liveRig) lastSeq() uint64 { return r.streamInfo().State.LastSeq }

// setMaxAge sets the stream's max age, 0 for none, with a duplicate window it allows.
func (r *liveRig) setMaxAge(age time.Duration) {
	r.t.Helper()
	cfg := r.streamInfo().Config
	cfg.MaxAge, cfg.Duplicates = age, 2*time.Minute
	if age > 0 {
		cfg.Duplicates = min(age, 30*time.Second)
	}
	if _, err := r.js.UpdateStream(&cfg); err != nil {
		r.t.Fatal(err)
	}
}

func (r *liveRig) snapshot() testnats.StreamSnapshot {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	snapshot, err := testnats.SnapshotStream(ctx, r.nc, streamName)
	if err != nil {
		r.t.Fatal(err)
	}
	return snapshot
}

// restore restores the stream under its id from snapshot, as an operator's restore does, and
// checks it came back under the same id with a new created time.
func (r *liveRig) restore(snapshot testnats.StreamSnapshot) {
	r.t.Helper()
	before := r.streamInfo()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := r.js.DeleteStream(streamName); err != nil {
		r.t.Fatal(err)
	}
	if err := testnats.RestoreStream(ctx, r.nc, streamName, snapshot); err != nil {
		r.t.Fatal(err)
	}
	after := r.streamInfo()
	if after.Config.Metadata[bus.StreamIDMetadataKey] != r.id || after.Created.Equal(before.Created) {
		r.t.Fatalf("the restored stream has id %q and created %s, want id %q and a created other than %s", after.Config.Metadata[bus.StreamIDMetadataKey], after.Created, r.id, before.Created)
	}
	r.note("the stream restored under its id: last sequence %d to %d, created %s to %s", before.State.LastSeq, after.State.LastSeq, before.Created.UTC().Format(time.RFC3339Nano), after.Created.UTC().Format(time.RFC3339Nano))
}

// Writer processes.

// liveWriter is one writer process.
type liveWriter struct {
	name  string
	cmd   *exec.Cmd
	stdin io.WriteCloser
	log   *lineLog
	done  chan struct{}
}

type writerOpts struct {
	// hold parks the writer at an insert (holdPoint).
	hold string
	// order is the replicas the writer lists, in CLICKHOUSE_URLS order: first and second when nil.
	order []int
	// binary is a mutant test binary to run in place of this one.
	binary string
}

func (r *liveRig) startWriter(name string, o writerOpts) *liveWriter {
	r.t.Helper()
	exe := o.binary
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			r.t.Fatal(err)
		}
	}
	order := o.order
	if order == nil {
		order = []int{0, 1}
	}
	urls := make([]string, len(order))
	for k, i := range order {
		urls[k] = r.relays[i].url()
	}
	path := filepath.Join(r.caseDir, name+".log")
	for n := 2; ; n++ {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			break
		}
		path = filepath.Join(r.caseDir, fmt.Sprintf("%s-%d.log", name, n))
	}
	log, err := newLineLog(path)
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestEventStoreProcess$", "-test.v")
	cmd.Env = append(os.Environ(), "EVENTSTORE_CHILD=writer", "NATS_URLS="+r.server.URL(), "EVENTSTORE_NKEY_SEED="+r.seed,
		"CLICKHOUSE_URLS="+strings.Join(urls, ","), "CLICKHOUSE_USER="+writerUser, "CLICKHOUSE_PASSWORD="+writerPassword, "EVENTSTORE_HOLD="+o.hold)
	cmd.Stdout, cmd.Stderr = log, log
	stdin, err := cmd.StdinPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	w := &liveWriter{name: name, cmd: cmd, stdin: stdin, log: log, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		_ = log.close()
		close(w.done)
	}()
	r.writers = append(r.writers, w)
	r.note("writer %s started: pid %d, addresses %v (%s), hold %q, log %s", name, cmd.Process.Pid, order, strings.Join(urls, ","), o.hold, path)
	return w
}

func (w *liveWriter) running() bool {
	select {
	case <-w.done:
		return false
	default:
		return true
	}
}

// kill kills the process with SIGKILL, frozen or not, and waits for it.
func (w *liveWriter) kill() {
	if w.running() {
		_ = w.cmd.Process.Kill()
	}
	<-w.done
}

// stop ends the process as its pod's stop does, with SIGTERM.
func (w *liveWriter) stop() {
	if w.running() {
		_ = w.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-w.done:
		case <-time.After(30 * time.Second):
			w.kill()
		}
	}
	<-w.done
}

func (w *liveWriter) freeze() { _ = w.cmd.Process.Signal(syscall.SIGSTOP) }
func (w *liveWriter) thaw()   { _ = w.cmd.Process.Signal(syscall.SIGCONT) }

// release lets a held writer's insert go.
func (w *liveWriter) release() { _, _ = io.WriteString(w.stdin, "go\n") }

func (r *liveRig) killWriters() {
	for _, w := range r.writers {
		w.kill()
	}
	r.writers = nil
}

func (r *liveRig) waitHeld(w *liveWriter) {
	r.t.Helper()
	r.waitFor("writer "+w.name+" to reach its hold", 2*time.Minute, func() bool { return w.log.has(holdMarker) })
}

// inProcessWriter runs the writer in this process, built as run builds it, with h, so a case can
// read what it holds (view). Its stop ends it and waits.
func (r *liveRig) inProcessWriter(h hooks) (*writer, func()) {
	r.t.Helper()
	r.t.Setenv("NATS_NKEY_SEED", r.seed)
	client, err := bus.Connect([]string{r.server.URL()}, bus.WithName("event-store"), bus.WithInboxPrefix(natsgrant.EventStoreInbox))
	if err != nil {
		r.t.Fatal(err)
	}
	tm := defaultTiming()
	w := newWriter(clientStream(client), captureFilters, r.writerClickhouse(0, 1), tm)
	w.hooks = h
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = w.serve(ctx)
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			<-done
			client.Close()
		})
	}
	r.t.Cleanup(stop)
	return w, stop
}

// writerClickhouse is the writer's own ClickHouse client, as its user, over the relays of order.
func (r *liveRig) writerClickhouse(order ...int) *clickhouse {
	urls := make([]string, len(order))
	for k, i := range order {
		urls[k] = r.relays[i].url()
	}
	return newClickhouse(urls, writerUser, writerPassword, defaultTiming())
}

// Messages.

// liveMsg is one published message: its id, which its raw bytes carry first, and where the stream
// put it.
type liveMsg struct {
	tag     string
	id      string
	subject string
	data    []byte
	key     string
	seq     uint64
	sent    time.Time
}

var liveSubjects = [3]string{"notifications.legion.tok.state", "notifications.dispatch.issue.INFRA-1.updated", "notifications.github.org.repo.pr.1"}

// newLiveMsg is message n of tag: a Legion state event, a Dispatch issue event or a GitHub pull
// request event in turn, in the shape the store's views read.
func newLiveMsg(tag string, n int) liveMsg {
	id := fmt.Sprintf("%s-%08d", tag, n)
	subject := liveSubjects[n%len(liveSubjects)]
	var payload string
	switch n % 3 {
	case 0:
		payload = fmt.Sprintf(`{"project":"INFRA","run":"run-%d","at":"2026-12-15T18:00:00Z","events":[{"issue":"INFRA-%d","kind":"prompt","role":"implementer","session":"ses_%d","delivery":"del-%d","send":"send-%d","reason":"implementer start"}]}`, n, n%997, n, n, n)
	case 1:
		payload = fmt.Sprintf(`{"project":"INFRA","issue_key":"INFRA-%d","type":"issue.updated","actor":"legion-implementer","fields":{"status":"in_progress"}}`, n%997)
	default:
		payload = fmt.Sprintf(`{"kind":"pr","repository":"cybermonklabs/legion","number":%d,"head_ref":"legion/INFRA-%d","action":"synchronize","sha":"%040d"}`, n, n%997, n)
	}
	return liveMsg{tag: tag, id: id, subject: subject, data: fmt.Appendf(nil, `{"id":%q,"topic":%q,"payload":%s}`, id, subject, payload)}
}

// publish publishes messages from through to of tag, one at a time.
func (r *liveRig) publish(tag string, from, to int) []liveMsg {
	r.t.Helper()
	msgs := make([]liveMsg, 0, to-from+1)
	for n := from; n <= to; n++ {
		m := newLiveMsg(tag, n)
		m.key, m.sent = r.key(), time.Now()
		ack, err := r.js.Publish(m.subject, m.data)
		if err != nil {
			r.t.Fatalf("publish %s: %v", m.id, err)
		}
		m.seq = ack.Sequence
		msgs = append(msgs, m)
	}
	return msgs
}

// publishFast publishes count messages of tag from n = from as fast as the server takes them, and
// returns them with the rate it reached, counted to the last acknowledgement.
func (r *liveRig) publishFast(tag string, from, count int) ([]liveMsg, float64) {
	r.t.Helper()
	msgs := make([]liveMsg, count)
	futures := make([]nats.PubAckFuture, count)
	started := time.Now()
	for k := range count {
		msgs[k] = newLiveMsg(tag, from+k)
		msgs[k].key, msgs[k].sent = r.key(), time.Now()
		f, err := r.js.PublishAsync(msgs[k].subject, msgs[k].data, nats.StallWait(time.Minute))
		if err != nil {
			r.t.Fatalf("publish %s: %v", msgs[k].id, err)
		}
		futures[k] = f
	}
	select {
	case <-r.js.PublishAsyncComplete():
	case <-time.After(5 * time.Minute):
		r.t.Fatalf("%d publishes of %s unacknowledged after 5 minutes", r.js.PublishAsyncPending(), tag)
	}
	took := time.Since(started)
	for k, f := range futures {
		select {
		case ack := <-f.Ok():
			msgs[k].seq = ack.Sequence
		case err := <-f.Err():
			r.t.Fatalf("publish %s: %v", msgs[k].id, err)
		}
	}
	return msgs, float64(count) / took.Seconds()
}

// publisher publishes tag's messages at rate a second, limit of them or until stopped, each with
// its send time.
type publisher struct {
	r       *liveRig
	tag     string
	rate    float64
	limit   int
	onSend  func(liveMsg)
	mu      sync.Mutex
	msgs    []liveMsg
	futures []nats.PubAckFuture
	failure error
	once    sync.Once
	halted  chan struct{}
	done    chan struct{}
}

func (r *liveRig) startPublishing(tag string, rate float64, limit int, onSend func(liveMsg)) *publisher {
	p := &publisher{r: r, tag: tag, rate: rate, limit: limit, onSend: onSend, halted: make(chan struct{}), done: make(chan struct{})}
	key := r.key()
	go p.loop(key)
	return p
}

func (p *publisher) loop(key string) {
	defer close(p.done)
	started := time.Now()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for n := 0; ; {
		due := int(p.rate * time.Since(started).Seconds())
		if p.limit > 0 {
			due = min(due, p.limit)
		}
		for ; n < due; n++ {
			m := newLiveMsg(p.tag, n)
			m.key, m.sent = key, time.Now()
			f, err := p.r.js.PublishAsync(m.subject, m.data, nats.StallWait(time.Minute))
			p.mu.Lock()
			if err != nil {
				p.failure = fmt.Errorf("publish %s: %w", m.id, err)
				p.mu.Unlock()
				return
			}
			p.msgs, p.futures = append(p.msgs, m), append(p.futures, f)
			p.mu.Unlock()
			if p.onSend != nil {
				p.onSend(m)
			}
		}
		if p.limit > 0 && n >= p.limit {
			return
		}
		select {
		case <-p.halted:
			return
		case <-ticker.C:
		}
	}
}

func (p *publisher) halt() { p.once.Do(func() { close(p.halted) }) }

// stop ends the publishing and returns every message with its sequence; wait returns them once
// the limit is published.
func (p *publisher) stop() []liveMsg { p.halt(); return p.wait() }

func (p *publisher) wait() []liveMsg {
	p.r.t.Helper()
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failure != nil {
		p.r.t.Fatal(p.failure)
	}
	for k, f := range p.futures {
		select {
		case ack := <-f.Ok():
			p.msgs[k].seq = ack.Sequence
		case err := <-f.Err():
			p.r.t.Fatalf("publish %s: %v", p.msgs[k].id, err)
		case <-time.After(2 * time.Minute):
			p.r.t.Fatalf("publish %s unacknowledged after 2 minutes", p.msgs[k].id)
		}
	}
	return slices.Clone(p.msgs)
}

func idsOf(msgs []liveMsg) []string {
	ids := make([]string, len(msgs))
	for k, m := range msgs {
		ids[k] = m.id
	}
	return ids
}

func tagsOf(msgs []liveMsg) []string {
	var tags []string
	for _, m := range msgs {
		if !slices.Contains(tags, m.tag) {
			tags = append(tags, m.tag)
		}
	}
	return tags
}

// sample is at most the first ten of list.
func sample(list []string) string {
	if len(list) <= 10 {
		return strings.Join(list, " ")
	}
	return strings.Join(list[:10], " ") + fmt.Sprintf(" … (%d in all)", len(list))
}

// What the store holds.

// storedIDs counts, by id, the events.bus FINAL rows replica i holds of messages of tags.
func (r *liveRig) storedIDs(i int, tags ...string) map[string]int {
	r.t.Helper()
	ids := map[string]int{}
	if len(tags) == 0 {
		return ids
	}
	conditions := make([]string, len(tags))
	for k, tag := range tags {
		conditions[k] = "startsWith(raw, " + quote(`{"id":"`+tag+"-") + ")"
	}
	answer := r.must(i, fmt.Sprintf("SELECT JSONExtractString(raw, 'id') AS id, count() FROM events.bus FINAL WHERE stream = %s AND (%s) GROUP BY id FORMAT TabSeparated", quote(streamName), strings.Join(conditions, " OR ")))
	for line := range strings.SplitSeq(answer, "\n") {
		if id, count, found := strings.Cut(line, "\t"); found {
			ids[id], _ = strconv.Atoi(count)
		}
	}
	return ids
}

// gapsOf is replica i's events.gaps FINAL rows of key.
func (r *liveRig) gapsOf(i int, key string) []gapRow {
	r.t.Helper()
	answer := r.must(i, fmt.Sprintf("SELECT first_seq, last_seq, reason FROM events.gaps FINAL WHERE stream = %s ORDER BY first_seq, last_seq FORMAT TabSeparated", quote(key)))
	var gaps []gapRow
	for line := range strings.SplitSeq(answer, "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 {
			continue
		}
		first, _ := strconv.ParseUint(fields[0], 10, 64)
		last, _ := strconv.ParseUint(fields[1], 10, 64)
		gaps = append(gaps, gapRow{stream: key, first: first, last: last, reason: fields[2]})
	}
	return gaps
}

func describeGaps(gaps []gapRow) string {
	text := make([]string, len(gaps))
	for k, g := range gaps {
		text[k] = fmt.Sprintf("[%d, %d] %q", g.first, g.last, g.reason)
	}
	return "[" + strings.Join(text, ", ") + "]"
}

// stillInStream reports whether the stream holds m at its sequence now.
func (r *liveRig) stillInStream(m liveMsg) bool {
	if m.key != r.key() {
		return false
	}
	msg, err := r.js.GetMsg(streamName, m.seq)
	return err == nil && string(msg.Data) == string(m.data)
}

// lacking lists, of msgs, each replica i holds neither in events.bus FINAL nor inside a gap row of
// its stream key, and each the stream still holds that replica i does not hold in events.bus: a gap
// is no excuse for a message the stream still holds.
func (r *liveRig) lacking(i int, msgs []liveMsg) []string {
	r.t.Helper()
	stored := r.storedIDs(i, tagsOf(msgs)...)
	gaps := map[string][]gapRow{}
	var missing []string
	for _, m := range msgs {
		if stored[m.id] > 0 {
			continue
		}
		if r.stillInStream(m) {
			missing = append(missing, m.id+" (still in the stream)")
			continue
		}
		if _, read := gaps[m.key]; !read {
			gaps[m.key] = r.gapsOf(i, m.key)
		}
		if !slices.ContainsFunc(gaps[m.key], func(g gapRow) bool { return g.first <= m.seq && m.seq <= g.last }) {
			missing = append(missing, m.id)
		}
	}
	return missing
}

// unheld lists, of msgs, each replica i does not hold in events.bus itself: rule 7's assertion.
func (r *liveRig) unheld(i int, msgs []liveMsg) []string {
	r.t.Helper()
	stored := r.storedIDs(i, tagsOf(msgs)...)
	var missing []string
	for _, m := range msgs {
		if stored[m.id] == 0 {
			missing = append(missing, m.id)
		}
	}
	return missing
}

func (r *liveRig) waitStored(i int, msgs []liveMsg, within time.Duration) {
	r.t.Helper()
	r.until(fmt.Sprintf("%d messages of %v stored on the %s replica", len(msgs), tagsOf(msgs), liveServices[i]), within, func() (bool, string) {
		missing := r.unheld(i, msgs)
		return len(missing) == 0, "missing " + sample(missing)
	})
}

// liveMark is a mark as a case reads it.
type liveMark struct {
	through, seen uint64
	writer        string
	at            time.Time
}

// newestMark is replica i's newest mark of the stream key NATS carries now, by at.
func (r *liveRig) newestMark(i int) (liveMark, bool) {
	answer, err := r.sql(i, fmt.Sprintf("SELECT through, seen, writer, toString(at) FROM events.writer_marks FINAL WHERE stream = %s ORDER BY at DESC LIMIT 1 FORMAT TabSeparated", quote(r.key())))
	fields := strings.Split(answer, "\t")
	if err != nil || len(fields) != 4 {
		return liveMark{}, false
	}
	m := liveMark{writer: fields[2]}
	m.through, _ = strconv.ParseUint(fields[0], 10, 64)
	m.seen, _ = strconv.ParseUint(fields[1], 10, 64)
	m.at, _ = time.ParseInLocation(chTimeLayout, fields[3], time.UTC)
	return m, true
}

// marksAfter counts replica i's marks of the stream key NATS carries now whose at is after after.
func (r *liveRig) marksAfter(i int, after time.Time) int {
	r.t.Helper()
	n, _ := strconv.Atoi(r.must(i, fmt.Sprintf("SELECT count() FROM events.writer_marks FINAL WHERE stream = %s AND at > toDateTime64(%s, 3, 'UTC')", quote(r.key()), quote(after.UTC().Format(millisLayout)))))
	return n
}

func (r *liveRig) waitMarkThrough(i int, seq uint64, within time.Duration) liveMark {
	r.t.Helper()
	var newest liveMark
	r.until(fmt.Sprintf("a mark through %d on the %s replica", seq, liveServices[i]), within, func() (bool, string) {
		m, ok := r.newestMark(i)
		newest = m
		return ok && m.through >= seq, fmt.Sprintf("%+v", m)
	})
	return newest
}

// deliveries watches, on one replica, when each published message of a tag is first stored: it
// reads events.bus every half second for the ids of the rows written since its last read, and holds
// the first time it saw each. A message seen at a read was stored by then, so each delay it reports
// is at most the read's period later than the store's own. It records the first messages to go
// unstored past deliveryBound, which the case's check reports.
type deliveries struct {
	r       *liveRig
	replica int
	prefix  string
	mu      sync.Mutex
	sent    map[string]time.Time
	stored  map[string]time.Time
	since   time.Time
	late    []string
	failure error
	reads   int
	halted  chan struct{}
	done    chan struct{}
}

func (r *liveRig) watchDeliveries(replica int, tag string) *deliveries {
	d := &deliveries{r: r, replica: replica, prefix: `{"id":"` + tag + "-", sent: map[string]time.Time{}, stored: map[string]time.Time{}, since: time.Now(), halted: make(chan struct{}), done: make(chan struct{})}
	go d.loop()
	return d
}

func (d *deliveries) add(m liveMsg) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sent[m.id] = m.sent
}

func (d *deliveries) loop() {
	defer close(d.done)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-d.halted:
			return
		case <-ticker.C:
		}
		d.read()
	}
}

func (d *deliveries) halt() {
	select {
	case <-d.halted:
	default:
		close(d.halted)
	}
	<-d.done
}

// read reads the rows written since the last read, less a margin wider than any insert's wait (a
// quorum's timeout, then rule 7's insert), so a row whose insert returned late is still read.
func (d *deliveries) read() {
	d.mu.Lock()
	cut := d.since.Add(-90 * time.Second)
	d.mu.Unlock()
	began := time.Now()
	answer, err := d.r.sql(d.replica, fmt.Sprintf("SELECT DISTINCT JSONExtractString(raw, 'id') FROM events.bus WHERE stream = %s AND written_at >= toDateTime64(%s, 3, 'UTC') AND startsWith(raw, %s) FORMAT TabSeparated",
		quote(streamName), quote(cut.UTC().Format(millisLayout)), quote(d.prefix)))
	seen := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads++
	if err != nil {
		d.failure = err
		return
	}
	d.failure, d.since = nil, began
	for id := range strings.FieldsSeq(answer) {
		if _, known := d.stored[id]; !known {
			d.stored[id] = seen
		}
	}
	if d.late != nil {
		return
	}
	for id, at := range d.sent {
		if _, ok := d.stored[id]; !ok && seen.Sub(at) > deliveryBound {
			d.late = append(d.late, id)
		}
	}
}

// check fails the case once a message went unstored past deliveryBound.
func (d *deliveries) check() {
	d.r.t.Helper()
	d.mu.Lock()
	late := slices.Sorted(slices.Values(d.late))
	d.mu.Unlock()
	if len(late) > 0 {
		d.r.t.Fatalf("%d messages were not stored within %s of their publish on the %s replica: %s", len(late), deliveryBound, liveServices[d.replica], sample(late))
	}
}

// waitAll waits until every message sent so far is stored, checking the bound throughout.
func (d *deliveries) waitAll(within time.Duration) {
	d.r.t.Helper()
	d.r.until("every published message stored", within, func() (bool, string) {
		d.check()
		d.mu.Lock()
		defer d.mu.Unlock()
		unstored := 0
		for id := range d.sent {
			if _, ok := d.stored[id]; !ok {
				unstored++
			}
		}
		return unstored == 0, fmt.Sprintf("%d of %d unstored after %d reads (last read error: %v)", unstored, len(d.sent), d.reads, d.failure)
	})
}

// slowest is the longest delay from a send to the read that first saw the message, and its id.
func (d *deliveries) slowest() (time.Duration, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var worst time.Duration
	var worstID string
	for id, at := range d.stored {
		if sent, ok := d.sent[id]; ok && at.Sub(sent) > worst {
			worst, worstID = at.Sub(sent), id
		}
	}
	return worst, worstID
}

// timedStep is something a case does at a time into its publishing.
type timedStep struct {
	at time.Duration
	do func()
}

// publishFor publishes tag's messages at rate for d while it watches each stored within
// deliveryBound on replica, failing at the first late one, runs each step at its time, then waits
// until every message is stored.
func (r *liveRig) publishFor(tag string, rate float64, d time.Duration, replica int, steps ...timedStep) []liveMsg {
	r.t.Helper()
	watch := r.watchDeliveries(replica, tag)
	defer watch.halt()
	pub := r.startPublishing(tag, rate, 0, watch.add)
	defer pub.halt()
	started := time.Now()
	for time.Since(started) < d {
		time.Sleep(time.Second)
		watch.check()
		for len(steps) > 0 && time.Since(started) >= steps[0].at {
			steps[0].do()
			steps = steps[1:]
		}
	}
	msgs := pub.stop()
	watch.waitAll(deliveryBound + time.Minute)
	worst, id := watch.slowest()
	r.note("%d messages of %s published at %.0f a second over %s, each stored within %s of its publish on the %s replica: the slowest %s after %s",
		len(msgs), tag, rate, d, deliveryBound, liveServices[replica], id, worst.Round(time.Millisecond))
	return msgs
}

// hostLoad is the host's load averages and CPU count.
func hostLoad() string {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return "UNKNOWN (" + err.Error() + ")"
	}
	return fmt.Sprintf("%s on %d CPUs", strings.Join(strings.Fields(string(data))[:3], " "), runtime.NumCPU())
}

// mutantEdit is one edit of a mutant writer: old, which must occur once in file, becomes new.
type mutantEdit struct{ file, old, new string }

// markBeforeInsert is the k-no-loss control's mutant: the round appends its mark before the
// round's inserts return.
var markBeforeInsert = []mutantEdit{{
	file: "round.go",
	old:  "\t\tvar stored bool\n\t\tlanded, stored = w.insertBatch(ctx, loopRound, read.rows, quorum, &w.roundBody)",
	new: "\t\tif m, err := w.appendMark(ctx, loopRound, mark{stream: key, filters: w.filterList, through: read.through, throughKey: bKey, created: info.created, seen: info.last, seenKey: lastKey, canaries: w.roundCanaries(read.rows), prevCanaries: w.prevCanaries()}, quorum); err == nil {\n" +
		"\t\t\tw.locked(func() { w.newest, w.claimed, w.ownMarkAt, w.p, w.pKey = &m, nil, m.at, read.through, bKey })\n\t\t}\n" +
		"\t\tvar stored bool\n\t\tlanded, stored = w.insertBatch(ctx, loopRound, read.rows, quorum, &w.roundBody)",
}}

// noCanaryCheck is the check of no canary, neither in validity nor in the round's store check.
var noCanaryCheck = []mutantEdit{
	{file: "round.go", old: "\tif w.newest == nil {\n\t\treturn nil\n\t}\n\tpresent, err := w.newCanaryLookups()", new: "\tif true {\n\t\treturn nil\n\t}\n\tpresent, err := w.newCanaryLookups()"},
	{file: "marks.go", old: "valid, err := lookups.all(ctx, m.canaries, m.prevCanaries)", new: "valid, err := true, error(nil)"},
}

// buildMutant builds this test binary with edits applied through -overlay, so a case can run a
// writer process with them; the workspace is never written.
func (r *liveRig) buildMutant(name string, edits []mutantEdit) string {
	r.t.Helper()
	dir := filepath.Join(r.logDir, "mutant-"+name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	contents := map[string]string{}
	for _, e := range edits {
		text, edited := contents[e.file]
		if !edited {
			data, err := os.ReadFile(e.file)
			if err != nil {
				r.t.Fatal(err)
			}
			text = string(data)
		}
		if n := strings.Count(text, e.old); n != 1 {
			r.t.Fatalf("mutant %s: the old text occurs %d times in %s, want once: %q", name, n, e.file, e.old)
		}
		contents[e.file] = strings.Replace(text, e.old, e.new, 1)
	}
	replace := map[string]string{}
	for file, text := range contents {
		abs, err := filepath.Abs(file)
		if err != nil {
			r.t.Fatal(err)
		}
		edited := filepath.Join(dir, file)
		if err := os.WriteFile(edited, []byte(text), 0o644); err != nil {
			r.t.Fatal(err)
		}
		replace[abs] = edited
	}
	overlay, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		r.t.Fatal(err)
	}
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o644); err != nil {
		r.t.Fatal(err)
	}
	binary := filepath.Join(dir, "event-store.test")
	started := time.Now()
	if out, err := exec.Command("go", "test", "-c", "-tags", "eventstorelive", "-overlay", overlayPath, "-o", binary, ".").CombinedOutput(); err != nil {
		r.t.Fatalf("build mutant %s: %v: %s", name, err, out)
	}
	r.note("mutant %s built in %s: %s", name, time.Since(started).Round(time.Second), binary)
	return binary
}

// TestLiveStatements: the schema the stack loads, the writer's grants, and every statement the
// writer sends, each run once as the writer's user against the real store.
func TestLiveStatements(t *testing.T) {
	r := newLiveRig(t)
	r.run("schema", r.schemaCase)
	r.run("grants", r.grantsCase)
	r.run("statements", r.statementsCase)
}

// schemaCase: testdata/schema.sql creates events.bus, events.gaps, events.bus_items and its view as
// the store's file does, so the fakes' schema test reads the store's tables, and the live tables
// are replicated, with the marks table's TTL.
func (r *liveRig) schemaCase() {
	named := func(statements []string) map[string]string {
		byName := map[string]string{}
		for _, statement := range statements {
			normal := strings.Join(strings.Fields(statement), " ")
			for _, prefix := range []string{"CREATE TABLE IF NOT EXISTS ", "CREATE MATERIALIZED VIEW IF NOT EXISTS "} {
				if rest, found := strings.CutPrefix(normal, prefix); found {
					name, _, _ := strings.Cut(rest, " ")
					byName[name] = normal
				}
			}
		}
		return byName
	}
	store, own := named(r.storeSchema), named(r.ownSchema)
	for _, name := range []string{"events.bus", "events.gaps", "events.bus_items", "events.bus_items_mv"} {
		if own[name] == "" || own[name] != store[name] {
			r.t.Fatalf("testdata/schema.sql creates %s as\n%s\nand the store's events_0001_bus.sql as\n%s", name, own[name], store[name])
		}
	}
	if own["events.writer_marks"] == "" {
		r.t.Fatal("testdata/schema.sql creates no events.writer_marks")
	}
	r.fresh("schema")
	for i := range 2 {
		engines := r.must(i, "SELECT name, engine FROM system.tables WHERE database = 'events' AND name IN ('bus', 'gaps', 'writer_marks', 'bus_items', 'bus_items_mv') ORDER BY name FORMAT TabSeparated")
		want := "bus\tReplicatedReplacingMergeTree\nbus_items\tReplicatedReplacingMergeTree\nbus_items_mv\tMaterializedView\ngaps\tReplicatedReplacingMergeTree\nwriter_marks\tReplicatedReplacingMergeTree"
		if engines != want {
			r.t.Fatalf("the %s replica's events tables are\n%s\nwant\n%s", liveServices[i], engines, want)
		}
		if ttl := r.must(i, "SELECT countIf(position(create_table_query, 'TTL toDateTime(at) + toIntervalDay(30)') > 0) FROM system.tables WHERE database = 'events' AND name = 'writer_marks'"); ttl != "1" {
			r.t.Fatalf("the %s replica's events.writer_marks has no 30-day TTL on at: %s", liveServices[i], r.must(i, "SELECT create_table_query FROM system.tables WHERE database = 'events' AND name = 'writer_marks'"))
		}
		active := r.must(i, "SELECT table, replica_is_active['first'], replica_is_active['second'] FROM system.replicas WHERE database = 'events' AND table IN ('bus', 'gaps', 'writer_marks', 'bus_items') ORDER BY table FORMAT TabSeparated")
		if active != "bus\t1\t1\nbus_items\t1\t1\ngaps\t1\t1\nwriter_marks\t1\t1" {
			r.t.Fatalf("Keeper's replicas as the %s replica reads them: %q, want first and second active for each table", liveServices[i], active)
		}
	}
	r.note("testdata/schema.sql's bus, gaps, bus_items and bus_items_mv equal events_0001_bus.sql's; both replicas hold the four tables replicated, first and second active for each, and writer_marks with its 30-day TTL")
}

// grantDiff is how SHOW GRANTS for the writer's user on replica i differs from writerGrants, "" for
// no difference.
func (r *liveRig) grantDiff(i int) string {
	r.t.Helper()
	shown := strings.Split(r.must(i, "SHOW GRANTS FOR "+writerUser+" FORMAT TabSeparated"), "\n")
	var extra, absent []string
	for _, grant := range shown {
		if !slices.Contains(writerGrants, grant) {
			extra = append(extra, grant)
		}
	}
	for _, grant := range writerGrants {
		if !slices.Contains(shown, grant) {
			absent = append(absent, grant)
		}
	}
	if len(extra) == 0 && len(absent) == 0 {
		return ""
	}
	return fmt.Sprintf("granted beyond the plan: %q; the plan's grants absent: %q", extra, absent)
}

// grantsCase: the writer's user holds exactly the plan's grants; each grant a statement of the
// writer needs refuses that statement (Code 497) without it; and the writer itself, without one,
// stores nothing until the grant is back.
func (r *liveRig) grantsCase() {
	r.fresh("grants")
	for i := range 2 {
		if diff := r.grantDiff(i); diff != "" {
			r.t.Fatalf("on the %s replica, %s", liveServices[i], diff)
		}
	}
	r.must(0, "GRANT SELECT ON system.parts TO "+writerUser)
	if r.grantDiff(0) == "" {
		r.t.Fatal("control: a grant beyond the plan's went unseen")
	}
	r.must(0, "REVOKE SELECT ON system.parts FROM "+writerUser)
	r.note("SHOW GRANTS FOR %s on both replicas is exactly %q (control: one grant more is seen)", writerUser, writerGrants)

	ch := r.writerClickhouse(0, 1)
	ctx := context.Background()
	gaps, err := gapsBody([]gapRow{{stream: r.key(), first: 1, last: 1, reason: reasonExpired + endingCountUnknown}})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, need := range []struct {
		grant string
		run   func() error
	}{
		{"INSERT ON events.*", func() error { return ch.insertQuorum(ctx, "gaps", gaps, 2) }},
		{"SELECT ON events.*", func() error {
			_, err := ch.query(ctx, throughsStatement, url.Values{"param_key": {paramText(r.key())}})
			return err
		}},
		{"SELECT ON system.replicas", func() error {
			_, err := ch.query(ctx, replicaReadStatement, nil)
			return err
		}},
	} {
		r.onRunning("REVOKE " + need.grant + " FROM " + writerUser)
		refused := need.run()
		r.onRunning("GRANT " + need.grant + " TO " + writerUser)
		if code := exceptionCode(refused); code != codeAccessDenied {
			r.t.Fatalf("without %s the writer's statement answered %v (Code %d), want Code %d", need.grant, refused, code, codeAccessDenied)
		}
		if err := need.run(); err != nil {
			r.t.Fatalf("with %s the writer's statement failed: %v", need.grant, err)
		}
		r.note("without %s the writer's statement is refused with Code %d; with it, it answers", need.grant, codeAccessDenied)
	}

	r.onRunning("REVOKE SELECT ON events.* FROM " + writerUser)
	w := r.startWriter("writer", writerOpts{})
	msgs := r.publish("grant", 1, 1)
	r.waitFor("the writer's setup refused with Code 497", time.Minute, func() bool { return w.log.has("Code: 497") })
	if stored := r.storedIDs(0, "grant"); len(stored) != 0 {
		r.t.Fatalf("the writer stored %v while its user lacked SELECT on events.*", stored)
	}
	r.onRunning("GRANT SELECT ON events.* TO " + writerUser)
	r.waitStored(0, msgs, time.Minute)
	r.note("without SELECT ON events.* the writer's setup failed with Code %d and stored nothing; with the grant back it stored the message", codeAccessDenied)
}

// statementsCase runs every statement the writer sends once against the real store as the
// writer's user, through the writer's own code, each with an answer to read; then the server's
// query log shows each answered without an exception.
func (r *liveRig) statementsCase() {
	r.fresh("statements")
	began := time.Now().Add(-2 * time.Second)
	ctx := context.Background()
	ch := r.writerClickhouse(0, 1)
	w := newWriter(natsStream{name: streamName}, captureFilters, ch, defaultTiming())
	key, other := r.key(), streamKey(streamName, r.id+"-before")
	at := time.Now().UTC().Truncate(time.Millisecond)
	row := busRow{seq: 1, subject: liveSubjects[0], at: at, raw: []byte(`{"id":"statements-00000001"}`)}
	row.key = messageKey(row.subject, row.at, row.raw)
	gap := gapRow{stream: key, first: 2, last: 3, reason: reasonExpired + endingCountUnknown}
	var marks []mark
	for through := uint64(1); through <= 600; through++ {
		marks = append(marks, mark{stream: key, filters: w.filterList, through: through, created: at, seen: through, canaries: []string{row.key, gapCanary(gap)}, prevCanaries: []string{}, writer: "statements", at: at.Add(time.Duration(through) * time.Millisecond)})
	}
	marks = append(marks, mark{stream: other, filters: w.filterList, through: 7, created: at, seen: 9, canaries: []string{}, prevCanaries: []string{}, writer: "statements", at: at})

	bus := busBody(nil, []busRow{row})
	gaps, err := gapsBody([]gapRow{gap})
	if err != nil {
		r.t.Fatal(err)
	}
	marksText, err := marksBody(marks)
	if err != nil {
		r.t.Fatal(err)
	}
	for table, body := range map[string][]byte{"bus": bus, "gaps": gaps, "writer_marks": marksText} {
		if err := ch.insertQuorum(ctx, table, body, 2); err != nil {
			r.t.Fatalf("the quorum insert into events.%s: %v", table, err)
		}
	}
	for table, body := range map[string][]byte{"bus": bus, "gaps": gaps} {
		if stored, err := ch.insertEach(ctx, table, body); err != nil || stored != 2 {
			r.t.Fatalf("rule 7's insert into events.%s reached %d addresses: %v", table, stored, err)
		}
	}
	for i := range 2 {
		if err := ch.identify(ctx, i); err != nil {
			r.t.Fatalf("identify address %d: %v", i, err)
		}
		if id := ch.identity(i); id.macro != liveServices[i] || id.display == "" {
			r.t.Fatalf("address %d answered macro %q under display name %q, want %q and a name", i, id.macro, id.display, liveServices[i])
		}
	}
	read, err := ch.readReplicas(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, table := range liveTables {
		if !read[table]["first"] || !read[table]["second"] {
			r.t.Fatalf("the replica read shows %v for events.%s, want first and second active", read[table], table)
		}
	}
	if q := ch.quorum(read); q != 2 {
		r.t.Fatalf("insert_quorum from the replica read = %d, want 2", q)
	}
	pages, throughs := 0, 0
	if err := w.walk(ctx, key, func(page []throughMarks) (bool, error) {
		pages++
		for _, at := range page {
			throughs++
			if len(at.marks) != 1 {
				return true, fmt.Errorf("through %d holds %d marks, want 1", at.through, len(at.marks))
			}
		}
		return false, nil
	}); err != nil {
		r.t.Fatal(err)
	}
	if pages != 2 || throughs != 600 {
		r.t.Fatalf("the walk read %d throughs in %d pages, want 600 in 2 (512 and the rest below it)", throughs, pages)
	}
	newest, err := w.newestMark(ctx, key)
	if err != nil || newest == nil || newest.through != 600 {
		r.t.Fatalf("the newest mark is %+v (%v), want through 600", newest, err)
	}
	newer, err := w.highestSeenAfter(ctx, key, marks[0].at)
	if err != nil || newer == nil || newer.seen != 600 {
		r.t.Fatalf("the mark of highest seen newer than the first is %+v (%v), want seen 600", newer, err)
	}
	keys, err := w.readKeys(ctx)
	if err != nil || len(keys) != 2 || keys[0].key != key || keys[0].seen != 600 || keys[1].key != other || keys[1].seen != 9 {
		r.t.Fatalf("the keys of the marks are %+v (%v), want %s seen 600 and %s seen 9", keys, err, key, other)
	}
	present, err := w.newCanaryLookups().all(ctx, []string{row.key, gapCanary(gap)})
	if err != nil || !present {
		r.t.Fatalf("the canary lookups of a stored row and gap answered %t, %v", present, err)
	}
	absent, err := w.newCanaryLookups().all(ctx, []string{strings.Repeat("0", 64), gapCanary(gapRow{stream: key, first: 4, last: 4, reason: gap.reason})})
	if err != nil || absent {
		r.t.Fatalf("control: the canary lookups of a row and a gap no table holds answered %t, %v", absent, err)
	}

	r.onRunning("SYSTEM FLUSH LOGS")
	answered := map[string]int{}
	failed := []string{}
	for i := range 2 {
		answer := r.must(i, fmt.Sprintf("SELECT type, exception_code, query FROM system.query_log WHERE user = %s AND event_time >= toDateTime(%s, 'UTC') AND type != 'QueryStart' FORMAT JSONEachRow", quote(writerUser), quote(began.UTC().Format("2006-01-02 15:04:05"))))
		if err := eachLine([]byte(answer), func(line []byte) error {
			var entry struct {
				Type  string `json:"type"`
				Code  int    `json:"exception_code"`
				Query string `json:"query"`
			}
			if err := json.Unmarshal(line, &entry); err != nil {
				return err
			}
			if entry.Code != 0 || entry.Type != "QueryFinish" {
				failed = append(failed, fmt.Sprintf("%s %d %q", entry.Type, entry.Code, entry.Query))
			}
			answered[strings.TrimSpace(entry.Query)]++
			return nil
		}); err != nil {
			r.t.Fatal(err)
		}
	}
	if len(failed) > 0 {
		r.t.Fatalf("the writer's statements met exceptions in the query log: %v", failed)
	}
	// The query log holds each statement as the server formatted it, its parameters in place, so
	// each is found by what its formatting keeps of it.
	logged := []struct {
		statement string
		marks     []string
		not       string
	}{
		{identifyStatement, []string{"SELECT getMacro('replica')"}, ""},
		{replicaReadStatement, []string{"FROM system.replicas WHERE database = 'events' AND table IN ('bus', 'gaps', 'writer_marks', 'bus_items')"}, ""},
		{throughsStatement, []string{"SELECT DISTINCT through, through_key, created FROM events.writer_marks WHERE stream = '", "ORDER BY through DESC LIMIT 512"}, "through <"},
		{throughsBelowStatement, []string{"SELECT DISTINCT through, through_key, created FROM events.writer_marks WHERE (stream = '", "AND (through < _CAST(", "ORDER BY through DESC LIMIT 512"}, ""},
		{marksAtStatement, []string{"SELECT " + markColumns + " FROM events.writer_marks WHERE (stream = '", "AND (through IN _CAST(", "ORDER BY through DESC, at DESC FORMAT JSONEachRow"}, ""},
		{newestMarkStatement, []string{"SELECT " + markColumns + " FROM events.writer_marks WHERE stream = '", "ORDER BY at DESC LIMIT 1 FORMAT JSONEachRow"}, ""},
		{newerSeenStatement, []string{"SELECT " + markColumns + " FROM events.writer_marks WHERE (stream = '", "AND (at > _CAST(", "ORDER BY seen DESC LIMIT 1 FORMAT JSONEachRow"}, ""},
		{keysStatement, []string{"SELECT m.stream AS stream, max(m.seen) AS seen, argMax(m.seen_key, m.seen) AS seen_key FROM events.writer_marks AS m WHERE startsWith(m.stream, '", "GROUP BY m.stream FORMAT JSONEachRow"}, ""},
		{busLookupStatement, []string{"SELECT message_key FROM events.bus WHERE (stream = '", "AND (message_key IN _CAST(["}, ""},
		{gapLookupStatement, []string{"SELECT stream, first_seq, last_seq, reason FROM events.gaps WHERE (stream, first_seq, last_seq, reason) IN _CAST([("}, ""},
		{"INSERT INTO events.bus FORMAT JSONEachRow", []string{"INSERT INTO events.bus FORMAT JSONEachRow"}, ""},
		{"INSERT INTO events.gaps FORMAT JSONEachRow", []string{"INSERT INTO events.gaps FORMAT JSONEachRow"}, ""},
		{"INSERT INTO events.writer_marks FORMAT JSONEachRow", []string{"INSERT INTO events.writer_marks FORMAT JSONEachRow"}, ""},
	}
	queries := slices.Sorted(maps.Keys(answered))
	var unlogged []string
	for _, want := range logged {
		if !slices.ContainsFunc(queries, func(query string) bool {
			for _, mark := range want.marks {
				if !strings.Contains(query, mark) {
					return false
				}
			}
			return want.not == "" || !strings.Contains(query, want.not)
		}) {
			unlogged = append(unlogged, want.statement)
		}
	}
	if len(unlogged) > 0 {
		r.t.Fatalf("the query log holds no finished run of %q; it holds %q", unlogged, queries)
	}
	r.note("every statement of statements.go (%d: the reads, and the inserts into bus, gaps and writer_marks with quorum and under rule 7) ran as %s and answered; the query log of both replicas holds a finished run of each and %d finished queries of the user, none with an exception", len(logged), writerUser, len(queries))
}

// TestLiveNoLoss is the Verification's k-no-loss on the live stack, each fault injected while the
// writer stores a load of noLossRate messages a second: the control's mutant, the two kills, an
// expiry of captured messages while every replica refuses inserts, an expiry of messages the writer
// does not capture, and a replica stopped.
func TestLiveNoLoss(t *testing.T) {
	r := newLiveRig(t)
	r.run("mark-before-insert-control", r.markBeforeInsertControl)
	var w *liveWriter
	if !r.run("kills", func() { w = r.noLossKills() }) {
		return
	}
	if !r.run("uncaptured-expiry", r.uncapturedExpiry) {
		return
	}
	if !r.run("expiry-while-inserts-refused", r.expiryWhileRefused) {
		return
	}
	r.run("replica-stopped", r.replicaStopped)
	if w != nil {
		w.kill()
	}
}

// markBeforeInsertControl is k-no-loss's control: a writer that appends its mark before its
// inserts return and skips the canary check loses the batch a kill interrupts there, in a round of
// its own position; the early mark alone loses nothing, because the mark's canaries are missing.
func (r *liveRig) markBeforeInsertControl() {
	both := r.buildMutant("mark-before-insert-without-canaries", append(slices.Clone(markBeforeInsert), noCanaryCheck...))
	early := r.buildMutant("mark-before-insert", markBeforeInsert)
	for _, form := range []struct {
		name, binary string
		loses        bool
	}{{"the mark before the insert, with no canary check", both, true}, {"the mark before the insert alone", early, false}} {
		r.fresh("no-loss-control")
		killed := r.startWriter("mutant-killed-after-its-early-mark", writerOpts{binary: form.binary, hold: "round:bus:after=writer_marks"})
		pub := r.startPublishing("kill", noLossRate, 1000, nil)
		r.waitHeld(killed)
		killed.kill()
		r.startWriter("mutant", writerOpts{binary: form.binary})
		msgs := pub.wait()
		r.waitMarkThrough(0, r.lastSeq(), 2*time.Minute)
		// This mutant marks before its insert returns, so its last insert can still be running
		// when its newest mark reaches the stream's last sequence: count once the store holds
		// every message or holds no more than it did three reads before.
		var counts []int
		r.until("the mutant's inserts to settle", 2*time.Minute, func() (bool, string) {
			counts = append(counts, len(r.storedIDs(0, "kill")))
			n := len(counts)
			time.Sleep(2 * time.Second)
			return counts[n-1] == len(msgs) || n >= 4 && counts[n-1] == counts[n-4], fmt.Sprint(counts)
		})
		missing := r.lacking(0, msgs)
		switch {
		case form.loses && len(missing) == 0:
			r.t.Fatalf("%s lost nothing across its kill: the check cannot fail", form.name)
		case !form.loses && len(missing) > 0:
			r.t.Fatalf("%s lost %s: a mark whose rows never arrived has missing canaries, so it should lose nothing", form.name, sample(missing))
		}
		r.note("%s, killed after its early mark and before that round's insert returned: %d of the 1,000 messages neither stored nor in a gap once its inserts settled, at stream sequences %s", form.name, len(missing), lostRanges(msgs, missing))
	}
}

// lostRanges is the stream sequences of the messages of msgs that missing names, as ranges.
func lostRanges(msgs []liveMsg, missing []string) string {
	lost := map[string]bool{}
	for _, id := range missing {
		id, _, _ = strings.Cut(id, " ")
		lost[id] = true
	}
	var ranges []string
	var first, last uint64
	for _, m := range msgs {
		if !lost[m.id] {
			continue
		}
		if first != 0 && m.seq == last+1 {
			last = m.seq
			continue
		}
		if first != 0 {
			ranges = append(ranges, fmt.Sprintf("%d-%d", first, last))
		}
		first, last = m.seq, m.seq
	}
	if first != 0 {
		ranges = append(ranges, fmt.Sprintf("%d-%d", first, last))
	}
	return "[" + strings.Join(ranges, " ") + "]"
}

// noLossKills publishes 1,000 messages at noLossRate a second while the writer runs, kills it once
// after it reads a batch and before it inserts, and once after it inserts and before it appends
// that round's mark, starting it again each time. Every message is then read exactly once, each
// row's message_key is the contract's, and no gap row is written.
func (r *liveRig) noLossKills() *liveWriter {
	r.fresh("no-loss")
	first := r.startWriter("killed-before-its-insert", writerOpts{hold: "round:bus"})
	pub := r.startPublishing("kill", noLossRate, 1000, nil)
	r.waitHeld(first)
	first.kill()
	r.note("killed after reading a batch and before its insert, at stream sequence %d of the 1,000 publishing", r.lastSeq())
	second := r.startWriter("killed-before-its-mark", writerOpts{hold: "round:writer_marks:after=bus"})
	r.waitHeld(second)
	stored := len(r.storedIDs(0, "kill"))
	if stored == 0 {
		r.t.Fatal("the round before the second kill stored nothing: the kill tests nothing")
	}
	second.kill()
	r.note("killed after its round's insert (%d messages stored) and before that round's mark, at stream sequence %d", stored, r.lastSeq())
	w := r.startWriter("writer", writerOpts{})
	msgs := pub.wait()
	binary := liveMsg{tag: "binary", id: "binary", subject: liveSubjects[0], data: []byte{0, 0xff, '\n', '"', '\\'}, key: r.key(), sent: time.Now()}
	ack, err := r.js.Publish(binary.subject, binary.data)
	if err != nil {
		r.t.Fatal(err)
	}
	binary.seq = ack.Sequence
	r.waitStored(0, msgs, 2*time.Minute)
	r.waitMarkThrough(0, binary.seq, time.Minute)
	counts := r.storedIDs(0, "kill")
	for _, m := range msgs {
		if counts[m.id] != 1 {
			r.t.Fatalf("%s is read %d times, want once", m.id, counts[m.id])
		}
	}
	keys := map[string][2]string{}
	answer := r.must(0, fmt.Sprintf("SELECT JSONExtractString(raw, 'id'), message_key, toString(toUnixTimestamp64Nano(published_at)) FROM events.bus FINAL WHERE stream = %s AND startsWith(raw, %s) FORMAT TabSeparated", quote(streamName), quote(`{"id":"kill-`)))
	for line := range strings.SplitSeq(answer, "\n") {
		if fields := strings.Split(line, "\t"); len(fields) == 3 {
			keys[fields[0]] = [2]string{fields[1], fields[2]}
		}
	}
	for _, m := range msgs {
		held, err := r.js.GetMsg(streamName, m.seq)
		if err != nil {
			r.t.Fatal(err)
		}
		want := contractKey(held.Subject, held.Time, string(held.Data))
		if got := keys[m.id]; got[0] != want || got[1] != strconv.FormatInt(held.Time.UnixNano(), 10) {
			r.t.Fatalf("%s is stored with message_key %s and published_at %s; the stream holds it at %d, whose key the contract derives as %s", m.id, got[0], got[1], held.Time.UnixNano(), want)
		}
	}
	row := strings.Split(r.must(0, fmt.Sprintf("SELECT hex(raw), message_key FROM events.bus FINAL WHERE stream = %s AND stream_seq = %d FORMAT TabSeparated", quote(streamName), binary.seq)), "\t")
	held, err := r.js.GetMsg(streamName, binary.seq)
	if err != nil {
		r.t.Fatal(err)
	}
	if len(row) != 2 || row[0] != hex.EncodeToString(binary.data) && row[0] != strings.ToUpper(hex.EncodeToString(binary.data)) || row[1] != contractKey(held.Subject, held.Time, string(held.Data)) {
		r.t.Fatalf("the binary message is stored as %q, want raw %X and the contract's key", row, binary.data)
	}
	if gaps := r.gapsOf(0, r.key()); len(gaps) != 0 {
		r.t.Fatalf("gap rows with no message expired: %s", describeGaps(gaps))
	}
	r.note("after both kills each of the 1,000 messages is read once (events.bus FINAL), with the message_key and published_at the contract derives from the stream's copy, a binary message byte for byte, and no gap row")
	return w
}

// uncapturedExpiry: a caught-up writer writes no gap when only messages it does not capture expire.
func (r *liveRig) uncapturedExpiry() {
	for n := range 20 {
		if _, err := r.js.Publish("notifications.agent.ses_1", fmt.Appendf(nil, "uncaptured-%d", n)); err != nil {
			r.t.Fatal(err)
		}
	}
	through := r.lastSeq()
	r.waitMarkThrough(0, through, time.Minute)
	r.setMaxAge(5 * time.Second)
	r.until("every message expired", time.Minute, func() (bool, string) {
		info := r.streamInfo()
		return info.State.Msgs == 0, fmt.Sprintf("%d messages left", info.State.Msgs)
	})
	r.setMaxAge(0)
	after := r.publish("after-uncaptured", 1, 1)
	r.waitStored(0, after, time.Minute)
	r.waitMarkThrough(0, after[0].seq, time.Minute)
	if gaps := r.gapsOf(0, r.key()); len(gaps) != 0 {
		r.t.Fatalf("gap rows after only messages the writer does not capture expired: %s", describeGaps(gaps))
	}
	r.note("20 uncaptured messages marked through %d and expired with every message before them: no gap row", through)
}

// expiryWhileRefused: with the newest mark at the stream's last sequence, every replica refuses
// the writer's inserts while 100 messages expire under a one-minute max age; once both are back,
// one gap row holds exactly the range between the writer's position and the stream's new first
// sequence, and every stored row stays.
func (r *liveRig) expiryWhileRefused() {
	before := r.lastSeq()
	r.waitMarkThrough(0, before, time.Minute)
	storedRows := fmt.Sprintf("SELECT count(), uniqExact(message_key) FROM events.bus FINAL WHERE stream = %s FORMAT TabSeparated", quote(streamName))
	kept := r.must(0, storedRows)
	r.onRunning("REVOKE INSERT ON events.* FROM " + writerUser)
	gaps, err := gapsBody([]gapRow{{stream: r.key(), first: 1, last: 1, reason: "refusal control"}})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.writerClickhouse(0, 1).insertEach(context.Background(), "gaps", gaps); exceptionCode(err) != codeAccessDenied {
		r.t.Fatalf("control: an insert as the writer's user answered %v, want Code %d", err, codeAccessDenied)
	}
	r.setMaxAge(time.Minute)
	expired := r.publish("expiry", 1, 100)
	time.Sleep(2 * time.Minute)
	r.setMaxAge(0)
	r.onRunning("GRANT INSERT ON events.* TO " + writerUser)
	if info := r.streamInfo(); info.State.FirstSeq != before+101 {
		r.t.Fatalf("the stream's first sequence after the expiry is %d, want %d: the 100 did not all expire", info.State.FirstSeq, before+101)
	}
	want := gapRow{stream: r.key(), first: before + 1, last: before + 100, reason: reasonExpired + endingCountUnknown}
	r.until("the expiry's one gap row", 2*time.Minute, func() (bool, string) {
		gaps := r.gapsOf(0, r.key())
		return len(gaps) == 1 && gaps[0] == want, describeGaps(gaps)
	})
	if got := r.must(0, storedRows); got != kept {
		r.t.Fatalf("stored rows (count, keys) %q after the outage, want %q: a stored row was lost", got, kept)
	}
	if stored := r.storedIDs(0, "expiry"); len(stored) != 0 {
		r.t.Fatalf("messages stored while every insert was refused: %v", stored)
	}
	r.note("100 messages (%d..%d) expired while every replica refused the writer's inserts: one gap row [%d, %d] %q; stored rows %s kept", expired[0].seq, expired[len(expired)-1].seq, want.first, want.last, want.reason, kept)
}

// replicaStopped: with the first replica stopped, 100 messages are stored and read from the second,
// and the first holds them once it is back.
func (r *liveRig) replicaStopped() {
	r.stopReplica(0)
	msgs := r.publish("stopped", 1, 100)
	r.waitStored(1, msgs, time.Minute)
	r.startReplica(0)
	r.waitStored(0, msgs, 2*time.Minute)
	r.note("with the first replica stopped the 100 messages were stored on the second; the first holds them once back")
}

// TestLiveStackCases are the cases that need the real stack: a real kill, a real clone, a real
// fetch failpoint, a real server profile, a real query log, a third replica, real Keeper reads of
// replicas down or refused, and real SIGSTOPs.
func TestLiveStackCases(t *testing.T) {
	r := newLiveRig(t)
	r.run("source-replica-killed", r.sourceReplicaKilled)
	r.run("clone-missing-an-earlier-part", r.cloneMissingAnEarlierPart)
	r.run("within-table-order", r.withinTableOrder)
	r.run("synchronous-inserts", r.synchronousInserts)
	r.run("unlisted-replica-counted", r.unlistedReplicaCounted)
	r.run("view-error-the-profile-ignores", r.viewErrorTheProfileIgnores)
	r.run("mark-without-quorum/one-part-blocked", func() { r.markWithoutQuorum(true) })
	r.run("mark-without-quorum/every-part-fetched", func() { r.markWithoutQuorum(false) })
	r.run("replica-down/both-up", func() { r.replicaDown(false) })
	r.run("replica-down/ten-minutes", func() { r.replicaDown(true) })
	r.run("replica-read-refused/grant-in-place", func() { r.replicaReadRefused(false) })
	r.run("replica-read-refused/five-minutes", func() { r.replicaReadRefused(true) })
	r.run("created-of-an-anchor/running", func() { r.createdOfAnAnchor("running") })
	r.run("created-of-an-anchor/stopped", func() { r.createdOfAnAnchor("stopped") })
	r.run("created-of-an-anchor/delete-without-restore", func() { r.createdOfAnAnchor("control") })
	r.run("two-writers-across-a-stream-restore", r.twoWritersAcrossAStreamRestore)
}

// stopMerges stops merges of every events table on every running replica, so no merge entry of a
// replication queue takes a failpoint meant for a fetch.
func (r *liveRig) stopMerges() {
	for _, table := range liveTables {
		r.onRunning("SYSTEM STOP MERGES events." + table)
	}
}

// waitInjected waits until replica i's replication queue holds an events.bus entry the failpoint
// failed, and returns the part it names.
func (r *liveRig) waitInjected(i int) string {
	r.t.Helper()
	var part string
	r.until("a failed fetch of events.bus on the "+liveServices[i]+" replica", time.Minute, func() (bool, string) {
		part = r.must(i, "SELECT new_part_name FROM system.replication_queue WHERE database = 'events' AND table = 'bus' AND last_exception LIKE '%Injecting fault%' FORMAT TabSeparated")
		return part != "" && !strings.Contains(part, "\n"), part
	})
	return part
}

// sourceReplicaKilled: the survivor's queue holds the newest parts when the source replica is
// killed for real. The survivor stops fetching events.bus before the newest batch, the source is
// killed, the survivor fetches again, the running writer goes on, then a new writer process; the
// survivor holds every row itself.
func (r *liveRig) sourceReplicaKilled() {
	r.fresh("source-killed")
	r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitStored(1, early, time.Minute)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	r.must(1, "SYSTEM STOP FETCHES events.bus")
	r.must(1, "SYSTEM STOP FETCHES events.bus_items")
	newest := r.publish("newest", 1, 3)
	r.waitStored(0, newest, time.Minute)
	r.until("the newest batch held by the survivor or marked", time.Minute, func() (bool, string) {
		m, _ := r.newestMark(0)
		return len(r.unheld(1, newest)) == 0 || m.through >= newest[2].seq, fmt.Sprintf("mark %+v", m)
	})
	queued := r.must(1, "SELECT count() FROM system.replication_queue WHERE database = 'events' AND table = 'bus' AND type = 'GET_PART'")
	if queued == "0" {
		r.t.Fatal("the survivor's queue holds no fetch of events.bus: the case judges nothing")
	}
	r.killReplica(0)
	r.must(1, "SYSTEM START FETCHES events.bus")
	r.must(1, "SYSTEM START FETCHES events.bus_items")
	after := r.publish("after", 1, 3)
	r.waitStored(1, after, 2*time.Minute)
	r.killWriters()
	r.startWriter("cold-start", writerOpts{})
	more := r.publish("more", 1, 3)
	r.waitStored(1, more, 2*time.Minute)
	all := slices.Concat(early, newest, after, more)
	if missing := r.unheld(1, newest); len(missing) > 0 {
		r.t.Errorf("rule 7: the survivor does not hold %s itself", sample(missing))
	}
	if missing := r.lacking(1, all); len(missing) > 0 {
		r.t.Fatalf("the survivor of the killed source lacks %s", sample(missing))
	}
	r.startReplica(0)
	r.note("the source killed with %s fetches of events.bus queued on the survivor: the survivor holds every message itself after the failover and a cold start", queued)
}

// cloneMissingAnEarlierPart: a real clone. The writer lists the second first, so its inserts go
// there; the first's fetch of the earlier batch fails (replicated_queue_fail_next_entry); the newest
// batch replicates; the earlier batch is purged from the stream; the second is marked lost and
// clones the first, detaching the parts the first lacks; the first stops and the writer moves onto
// the clone, which must hold the earlier batch or a gap over it.
func (r *liveRig) cloneMissingAnEarlierPart() {
	r.fresh("clone")
	r.startWriter("writer", writerOpts{order: []int{1, 0}})
	before := r.publish("before", 1, 3)
	r.waitStored(0, before, time.Minute)
	r.waitMarkThrough(1, before[2].seq, time.Minute)
	r.stopMerges()
	r.must(0, "SYSTEM STOP FETCHES events.bus_items")
	r.must(0, "SYSTEM ENABLE FAILPOINT replicated_queue_fail_next_entry")
	earlier := r.publish("earlier", 1, 20)
	part := r.waitInjected(0)
	r.must(0, "SYSTEM DISABLE FAILPOINT replicated_queue_fail_next_entry")
	r.waitStored(1, earlier, time.Minute)
	r.until("the earlier batch held by the first or marked", time.Minute, func() (bool, string) {
		m, _ := r.newestMark(1)
		return len(r.unheld(0, earlier)) == 0 || m.through >= earlier[19].seq, fmt.Sprintf("mark %+v", m)
	})
	r.must(0, "SYSTEM START FETCHES events.bus_items")
	newest := r.publish("newest", 1, 3)
	r.waitStored(0, newest, time.Minute)
	r.waitMarkThrough(1, newest[2].seq, time.Minute)
	if err := r.js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: newest[0].seq}); err != nil {
		r.t.Fatal(err)
	}
	r.stopReplica(1)
	r.keeper("set '/event-store/events/bus/replicas/second/is_lost' '1'")
	r.startReplica(1)
	r.until("the second cloned from the first", 2*time.Minute, func() (bool, string) {
		lost := r.keeper("get '/event-store/events/bus/replicas/second/is_lost'")
		detached := r.must(1, "SELECT count() FROM system.detached_parts WHERE database = 'events' AND table = 'bus' AND reason = 'clone'")
		return lost == "0" && detached != "0" && len(r.unheld(1, newest)) == 0, fmt.Sprintf("is_lost %s, parts detached by the clone %s", lost, detached)
	})
	r.stopReplica(0)
	marker := r.publish("marker", 1, 1)
	r.waitStored(1, marker, 2*time.Minute)
	r.killWriters()
	r.startWriter("cold-start", writerOpts{order: []int{1, 0}})
	more := r.publish("more", 1, 1)
	r.waitStored(1, more, 2*time.Minute)
	if missing := r.lacking(1, slices.Concat(before, earlier, newest, marker, more)); len(missing) > 0 {
		r.t.Fatalf("the clone lacks %s after the move", sample(missing))
	}
	r.startReplica(0)
	r.note("the first's fetch of part %s failed; the second, marked lost, cloned the first and detached the parts it lacked; after the move it holds the earlier batch or a gap over it", part)
}

// withinTableOrder: within events.bus, a later part reaches the second before an earlier one,
// whose fetch the failpoint fails for good; the earlier batch is purged from the stream; the first
// stops and a new writer process starts on the second, which must hold the earlier batch or a gap.
func (r *liveRig) withinTableOrder() {
	r.fresh("within-table-order")
	r.startWriter("writer", writerOpts{})
	before := r.publish("before", 1, 2)
	r.waitStored(1, before, time.Minute)
	r.waitMarkThrough(0, before[1].seq, time.Minute)
	r.stopMerges()
	r.must(1, "SYSTEM STOP FETCHES events.bus_items")
	r.must(1, "SYSTEM ENABLE FAILPOINT replicated_queue_fail_next_entry")
	earlier := r.publish("earlier", 1, 3)
	part := r.waitInjected(1)
	r.must(1, "SYSTEM DISABLE FAILPOINT replicated_queue_fail_next_entry")
	r.waitStored(0, earlier, time.Minute)
	r.until("the earlier batch held by the second or marked", time.Minute, func() (bool, string) {
		m, _ := r.newestMark(0)
		return len(r.unheld(1, earlier)) == 0 || m.through >= earlier[2].seq, fmt.Sprintf("mark %+v", m)
	})
	r.must(1, "SYSTEM START FETCHES events.bus_items")
	later := r.publish("later", 1, 3)
	r.waitStored(1, later, time.Minute)
	r.waitMarkThrough(0, later[2].seq, time.Minute)
	last := r.publish("last", 1, 3)
	r.waitStored(1, last, time.Minute)
	r.waitMarkThrough(0, last[2].seq, time.Minute)
	if err := r.js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: later[0].seq}); err != nil {
		r.t.Fatal(err)
	}
	r.killWriters()
	r.stopReplica(0)
	r.startWriter("cold-start", writerOpts{})
	more := r.publish("more", 1, 1)
	r.waitStored(1, more, 2*time.Minute)
	if missing := r.lacking(1, slices.Concat(before, earlier, later, last, more)); len(missing) > 0 {
		r.t.Fatalf("the second lacks %s after the cold start", sample(missing))
	}
	r.startReplica(0)
	r.note("the second's fetch of part %s failed for good while later parts reached it; after the cold start it holds the earlier batch or a gap over it", part)
}

// synchronousInserts: every insert the writer sends is synchronous in the server's own query log.
func (r *liveRig) synchronousInserts() {
	r.fresh("synchronous-inserts")
	began := time.Now().Add(-2 * time.Second)
	r.startWriter("writer", writerOpts{})
	msgs := r.publish("sync", 1, 300)
	r.waitStored(0, msgs, time.Minute)
	r.waitMarkThrough(0, msgs[299].seq, time.Minute)
	r.onRunning("SYSTEM FLUSH LOGS")
	total, asynchronous := 0, 0
	for i := range 2 {
		answer := r.must(i, fmt.Sprintf("SELECT count(), countIf(Settings['async_insert'] != '0' OR ProfileEvents['AsyncInsertQuery'] > 0) FROM system.query_log WHERE user = %s AND query_kind = 'Insert' AND type = 'QueryFinish' AND event_time >= toDateTime(%s, 'UTC') FORMAT TabSeparated", quote(writerUser), quote(began.UTC().Format("2006-01-02 15:04:05"))))
		fields := strings.Split(answer, "\t")
		n, _ := strconv.Atoi(fields[0])
		a, _ := strconv.Atoi(fields[1])
		total, asynchronous = total+n, asynchronous+a
	}
	if total == 0 {
		r.t.Fatal("the query log holds no insert of the writer: the case judges nothing")
	}
	if asynchronous > 0 {
		r.t.Fatalf("%d of the writer's %d inserts ran without async_insert=0 or as asynchronous inserts", asynchronous, total)
	}
	r.note("the query log of both replicas holds %d finished inserts of the writer, each with async_insert '0' and no asynchronous insert", total)
}

// unlistedReplicaCounted: a third replica, active and fetching but not in CLICKHOUSE_URLS, while
// the second listed replica's events.bus fetches stop. insert_quorum counts it, 3, so no mark is
// appended over rows the second lacks; once the first is lost, the second holds every row a mark
// claims.
func (r *liveRig) unlistedReplicaCounted() {
	r.fresh("unlisted-replica")
	r.startReplica(2)
	r.createSchema(2)
	began := time.Now().Add(-2 * time.Second)
	r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitStored(1, early, time.Minute)
	r.waitStored(2, early, time.Minute)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	r.must(1, "SYSTEM STOP FETCHES events.bus")
	late := r.publish("late", 1, 3)
	r.waitStored(0, late, time.Minute)
	r.waitStored(2, late, time.Minute)
	r.until("the late batch held by the second or marked", time.Minute, func() (bool, string) {
		m, _ := r.newestMark(0)
		return len(r.unheld(1, late)) == 0 || m.through >= late[2].seq, fmt.Sprintf("mark %+v", m)
	})
	r.onRunning("SYSTEM FLUSH LOGS")
	quorums := map[string]bool{}
	for i := range 2 {
		answer := r.must(i, fmt.Sprintf("SELECT DISTINCT Settings['insert_quorum'] FROM system.query_log WHERE user = %s AND query_kind = 'Insert' AND type != 'QueryStart' AND startsWith(query, 'INSERT INTO events.bus ') AND Settings['insert_quorum'] != '' AND event_time >= toDateTime(%s, 'UTC') FORMAT TabSeparated", quote(writerUser), quote(began.UTC().Format("2006-01-02 15:04:05"))))
		for value := range strings.FieldsSeq(answer) {
			quorums[value] = true
		}
	}
	if !quorums["3"] || quorums["2"] {
		r.t.Errorf("the writer's quorum inserts into events.bus carried insert_quorum %v, want 3 alone", slices.Sorted(maps.Keys(quorums)))
	}
	r.stopReplica(0)
	claimed, ok := r.newestMark(1)
	if !ok {
		r.t.Fatal("the second holds no mark")
	}
	var claims []liveMsg
	for _, m := range slices.Concat(early, late) {
		if m.seq <= claimed.through {
			claims = append(claims, m)
		}
	}
	if missing := r.unheld(1, claims); len(missing) > 0 {
		r.t.Errorf("a mark claims through %d, yet the second lacks %s", claimed.through, sample(missing))
	}
	r.must(1, "SYSTEM START FETCHES events.bus")
	r.startReplica(0)
	r.note("with a third replica active outside CLICKHOUSE_URLS the writer's bus inserts carried insert_quorum %v; with the first lost, the second's newest mark claims through %d and the second holds every row it claims", slices.Sorted(maps.Keys(quorums)), claimed.through)
}

// viewErrorTheProfileIgnores: events_writer's profile sets materialized_views_ignore_errors to 1
// and the second's events.bus_items fetches stop. The bus quorum insert still fails, Code 319, rule
// 7 sends the batch to the second, whose view fills its events.bus_items while its fetches stop,
// and events.bus_items is complete on both once they start.
func (r *liveRig) viewErrorTheProfileIgnores() {
	r.fresh("view-errors")
	r.onRunning("CREATE SETTINGS PROFILE event_store_views SETTINGS materialized_views_ignore_errors = 1 TO " + writerUser)
	if got, err := r.writerClickhouse(0).query(context.Background(), "SELECT getSetting('materialized_views_ignore_errors')", nil); err != nil || strings.TrimSpace(string(got)) != "1" {
		r.t.Fatalf("control: the writer's user reads materialized_views_ignore_errors as %q (%v), want 1 from its profile", got, err)
	}
	began := time.Now().Add(-2 * time.Second)
	r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitStored(1, early, time.Minute)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	r.must(1, "SYSTEM STOP FETCHES events.bus_items")
	batch := r.publish("view", 1, 3)
	r.waitStored(0, batch, time.Minute)
	items := func(i int) int {
		n, _ := strconv.Atoi(r.must(i, fmt.Sprintf("SELECT count() FROM events.bus_items FINAL WHERE stream = %s AND message_key IN (SELECT message_key FROM events.bus FINAL WHERE startsWith(raw, %s))", quote(streamName), quote(`{"id":"view-`))))
		return n
	}
	r.until("the batch's items on the second or the batch marked", time.Minute, func() (bool, string) {
		m, _ := r.newestMark(0)
		return items(1) == 3 || m.through >= batch[2].seq, fmt.Sprintf("items on the second %d, mark %+v", items(1), m)
	})
	r.onRunning("SYSTEM FLUSH LOGS")
	codes := map[string]bool{}
	for i := range 2 {
		answer := r.must(i, fmt.Sprintf("SELECT DISTINCT exception_code FROM system.query_log WHERE user = %s AND query_kind = 'Insert' AND type != 'QueryStart' AND startsWith(query, 'INSERT INTO events.bus ') AND Settings['insert_quorum'] != '' AND event_time >= toDateTime(%s, 'UTC') FORMAT TabSeparated", quote(writerUser), quote(began.UTC().Format("2006-01-02 15:04:05"))))
		for code := range strings.FieldsSeq(answer) {
			codes[code] = true
		}
	}
	if !codes[strconv.Itoa(codeUnknownQuorumStatus)] {
		r.t.Errorf("the writer's bus quorum inserts answered codes %v, want Code %d for the batch whose view's quorum the second's stopped fetches held back", slices.Sorted(maps.Keys(codes)), codeUnknownQuorumStatus)
	}
	if n := items(1); n != 3 {
		r.t.Errorf("rule 7: the second's events.bus_items holds %d of the batch's 3 items while its fetches stop", n)
	}
	r.must(1, "SYSTEM START FETCHES events.bus_items")
	r.until("events.bus_items complete on both replicas", time.Minute, func() (bool, string) {
		return items(0) == 3 && items(1) == 3, fmt.Sprintf("first %d, second %d", items(0), items(1))
	})
	r.note("with materialized_views_ignore_errors 1 in the profile, the bus quorum inserts answered codes %v, the second's bus_items held the batch by rule 7 while its fetches stopped, and both hold it after", slices.Sorted(maps.Keys(codes)))
}

// markWithoutQuorum: the second is down, so rule 7 stores five batches on the first alone. The
// writer stops; the first stops sending events.bus parts; the second returns and, with the
// failpoint, its first events.bus fetch, the oldest of those batches, fails for good, while every
// other part reaches it. The first then stops and a writer starts on the second: every message is
// on the second or in a gap there. Control (blocked false): the second fetches every part.
func (r *liveRig) markWithoutQuorum(blocked bool) {
	r.fresh("mark-without-quorum")
	r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitStored(1, early, time.Minute)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	r.stopMerges()
	r.stopReplica(1)
	var batches [][]liveMsg
	for b := range 5 {
		batch := r.publish(fmt.Sprintf("batch%d", b+1), 1, fetchBatch)
		r.waitStored(0, batch, 2*time.Minute)
		batches = append(batches, batch)
	}
	r.killWriters()
	r.must(0, "SYSTEM STOP REPLICATED SENDS events.bus")
	r.startReplica(1)
	r.until("the second's queues of the other tables fetched", 2*time.Minute, func() (bool, string) {
		left := r.must(1, "SELECT count() FROM system.replication_queue WHERE database = 'events' AND table != 'bus'")
		return left == "0", left + " entries left"
	})
	r.must(1, "SYSTEM STOP FETCHES events.bus")
	part := ""
	if blocked {
		r.must(1, "SYSTEM ENABLE FAILPOINT replicated_queue_fail_next_entry")
	}
	r.must(0, "SYSTEM START REPLICATED SENDS events.bus")
	r.must(1, "SYSTEM START FETCHES events.bus")
	if blocked {
		part = r.waitInjected(1)
		r.must(1, "SYSTEM DISABLE FAILPOINT replicated_queue_fail_next_entry")
		rows := r.must(0, fmt.Sprintf("SELECT min(stream_seq), max(stream_seq) FROM events.bus WHERE _part = %s FORMAT TabSeparated", quote(part)))
		if want := fmt.Sprintf("%d\t%d", batches[0][0].seq, batches[0][fetchBatch-1].seq); rows != want {
			r.t.Fatalf("the failed fetch is of part %s, holding sequences %q, want the oldest batch's %q, three batches and more below the newest: the case judges nothing", part, rows, want)
		}
	}
	r.until("the second's other events.bus fetches done", 2*time.Minute, func() (bool, string) {
		left := r.must(1, "SELECT count() FROM system.replication_queue WHERE database = 'events' AND table = 'bus' AND last_exception NOT LIKE '%Injecting fault%'")
		return left == "0" && len(r.unheld(1, batches[4])) == 0, left + " entries left"
	})
	r.stopReplica(0)
	r.startWriter("writer-on-the-second", writerOpts{})
	after := r.publish("after", 1, 3)
	r.waitStored(1, after, 2*time.Minute)
	if missing := r.lacking(1, slices.Concat(early, slices.Concat(batches...), after)); len(missing) > 0 {
		r.t.Fatalf("the second lacks %s", sample(missing))
	}
	r.startReplica(0)
	if blocked {
		r.note("the second's fetch of part %s (the oldest of five batches rule 7 stored on the first alone) failed for good; the writer on the second holds every message", part)
	} else {
		r.note("the second fetched every part of the five batches rule 7 stored on the first alone; the writer on the second holds every message")
	}
}

// replicaDown: one replica down for ten minutes under the production load: no round goes back to
// setup for the replica read, every message is stored within the bound on the first, and no mark
// lands; once it is back, marks resume and it holds every message. Control (down false): both up
// for two minutes, marks landing.
func (r *liveRig) replicaDown(down bool) {
	r.fresh("replica-down")
	w := r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	spell := 2 * time.Minute
	if down {
		spell = 10 * time.Minute
		r.stopReplica(1)
	}
	stopped := time.Now()
	setups := func() int { return w.log.count("back to setup") + w.log.count("event store setup") }
	var steps []timedStep
	for at := 10 * time.Second; at < spell; at += 10 * time.Second {
		steps = append(steps, timedStep{at: at, do: func() {
			if n := setups(); n > 0 {
				r.t.Fatalf("the writer went back to setup %d times with a replica down", n)
			}
		}})
	}
	msgs := r.publishFor("down", productionRate, spell, 0, steps...)
	if n := setups(); n > 0 {
		r.t.Fatalf("the writer went back to setup %d times with a replica down", n)
	}
	marks := r.marksAfter(0, stopped.Add(10*time.Second))
	if down {
		if marks > 0 {
			r.t.Fatalf("%d marks landed while a listed replica was down", marks)
		}
		r.startReplica(1)
		resumed := time.Now()
		r.until("marks to resume", 2*time.Minute, func() (bool, string) { return r.marksAfter(0, resumed) > 0, "no mark yet" })
		r.waitStored(1, msgs, 5*time.Minute)
		r.note("the second down %s: the writer never went back to setup, stored every message on the first within the bound and landed no mark; marks resumed once it was back, and it holds all %d messages", spell, len(msgs))
		return
	}
	if marks == 0 {
		r.t.Fatal("no mark landed with both replicas up: the case judges nothing")
	}
	r.note("both replicas up for %s: no setup, %d marks landed", spell, marks)
}

// replicaReadRefused: SELECT on system.replicas is refused to the writer's user for five minutes
// under the production load: every message is stored, and no mark lands during the refusal; marks
// resume with the grant back. Control (refused false): the grant in place, marks keep landing.
func (r *liveRig) replicaReadRefused(refused bool) {
	r.fresh("replica-read-refused")
	r.startWriter("writer", writerOpts{})
	early := r.publish("early", 1, 3)
	r.waitMarkThrough(0, early[2].seq, time.Minute)
	spell := time.Minute
	if refused {
		spell = 5 * time.Minute
		r.onRunning("REVOKE SELECT ON system.replicas FROM " + writerUser)
	}
	revoked := time.Now()
	// A round whose replica read came just before the revoke can still append its mark.
	grace := revoked.Add(15 * time.Second)
	check := timedStep{at: 20 * time.Second, do: func() {
		if n := r.marksAfter(0, grace); refused && n > 0 {
			r.t.Fatalf("%d marks landed while the replica read was refused", n)
		}
	}}
	var steps []timedStep
	for at := 20 * time.Second; at < spell; at += 10 * time.Second {
		step := check
		step.at = at
		steps = append(steps, step)
	}
	msgs := r.publishFor("refused", productionRate, spell, 0, steps...)
	marks := r.marksAfter(0, grace)
	if !refused {
		if marks == 0 {
			r.t.Fatal("no mark landed with the grant in place: the case judges nothing")
		}
		r.note("the grant in place for %s: %d marks landed", spell, marks)
		return
	}
	if marks > 0 {
		r.t.Fatalf("%d marks landed while the replica read was refused", marks)
	}
	r.onRunning("GRANT SELECT ON system.replicas TO " + writerUser)
	granted := time.Now()
	r.until("marks to resume", 2*time.Minute, func() (bool, string) { return r.marksAfter(0, granted) > 0, "no mark yet" })
	r.waitStored(1, msgs, 2*time.Minute)
	r.note("the replica read refused %s: every one of %d messages stored, no mark landed; marks resumed with the grant", spell, len(msgs))
}

// createdOfAnAnchor: the anchored sequence is p, the newest mark's through, and it ends deleted
// after a same-id restore refilled it. Running: the writer is frozen (SIGSTOP) before the restore
// to 2, new messages fill 3..7 past p = 6, the new message at 6 is deleted, the writer is resumed.
// Stopped: the writer is stopped before the restore and started after the delete. In each the
// writer records the restore and reads the new messages at 3..5. Control: the delete at 6 with no
// restore, where the writer records none and goes on.
func (r *liveRig) createdOfAnAnchor(form string) {
	r.fresh("anchor-created-" + form)
	w := r.startWriter("writer", writerOpts{})
	old := r.publish("old", 1, 2)
	r.waitMarkThrough(0, old[1].seq, time.Minute)
	at2 := r.snapshot()
	old = append(old, r.publish("old", 3, 6)...)
	r.waitStored(0, old, time.Minute)
	if m := r.waitMarkThrough(0, 6, time.Minute); m.through != 6 {
		r.t.Fatalf("the newest mark is through %d, want 6", m.through)
	}
	if form == "control" {
		if err := r.js.DeleteMsg(streamName, 6); err != nil {
			r.t.Fatal(err)
		}
		next := r.publish("next", 7, 7)
		r.waitStored(0, next, time.Minute)
		r.waitMarkThrough(0, next[0].seq, time.Minute)
		for _, g := range r.gapsOf(0, r.key()) {
			if strings.HasPrefix(g.reason, reasonRestored) {
				r.t.Fatalf("a restore recorded with no restore: %s", describeGaps([]gapRow{g}))
			}
		}
		if missing := r.lacking(0, old); len(missing) > 0 {
			r.t.Fatalf("lacks %s", sample(missing))
		}
		r.note("the message at p = 6 deleted with no restore: no restore recorded, the next message stored")
		return
	}
	switch form {
	case "running":
		w.freeze()
	case "stopped":
		w.stop()
	}
	r.restore(at2)
	news := r.publish("new", 3, 7)
	if news[0].seq != 3 || news[4].seq != 7 {
		r.t.Fatalf("the new messages took sequences %d..%d, want 3..7", news[0].seq, news[4].seq)
	}
	if err := r.js.DeleteMsg(streamName, 6); err != nil {
		r.t.Fatal(err)
	}
	switch form {
	case "running":
		w.thaw()
	case "stopped":
		r.startWriter("writer-after-the-delete", writerOpts{})
	}
	kept := append(slices.Clone(news[:3]), news[4])
	r.waitStored(0, kept, time.Minute)
	var restored []gapRow
	for _, g := range r.gapsOf(0, r.key()) {
		if strings.HasPrefix(g.reason, reasonRestored) && g.first <= 3 && g.last >= 6 {
			restored = append(restored, g)
		}
	}
	if len(restored) == 0 {
		r.t.Fatalf("no restore recorded over 3..6: gaps %s", describeGaps(r.gapsOf(0, r.key())))
	}
	if missing := r.lacking(0, slices.Concat(old, news[:3], news[4:])); len(missing) > 0 {
		r.t.Fatalf("lacks %s", sample(missing))
	}
	r.note("%s: the restore recorded as %s, and new-3..5 and new-7 at the reused sequences stored", form, describeGaps(restored))
}

// twoWritersAcrossAStreamRestore: writer B reads old 3..12 and is held before its insert and
// frozen; the stream is restored under its id to 2 with writer A frozen too; new 3..8 follow and A,
// resumed, stores them; B resumes, inserts its read and goes back to setup; new 9..12 follow; both
// stop, and a cold start finds every new message stored and nothing lost.
func (r *liveRig) twoWritersAcrossAStreamRestore() {
	r.fresh("two-writers")
	a := r.startWriter("writer-a", writerOpts{})
	b := r.startWriter("writer-b", writerOpts{hold: "round:bus:rows>=10"})
	first := r.publish("m", 1, 2)
	r.until("both writers marked through 2", time.Minute, func() (bool, string) {
		n := r.must(0, fmt.Sprintf("SELECT uniqExact(writer) FROM events.writer_marks FINAL WHERE stream = %s AND through >= 2", quote(r.key())))
		return n == "2", n + " writers"
	})
	at2 := r.snapshot()
	b.freeze()
	old := r.publish("old", 3, 12)
	b.thaw()
	r.waitHeld(b)
	r.waitMarkThrough(0, old[9].seq, time.Minute)
	b.freeze()
	a.freeze()
	r.restore(at2)
	news := r.publish("new", 3, 8)
	a.thaw()
	r.waitStored(0, news, time.Minute)
	b.release()
	b.thaw()
	r.waitFor("writer B back to setup after its insert", time.Minute, func() bool { return b.log.has("back to setup") })
	news = append(news, r.publish("new", 9, 12)...)
	r.waitStored(0, news, time.Minute)
	r.waitMarkThrough(0, news[len(news)-1].seq, time.Minute)
	a.stop()
	b.stop()
	r.startWriter("cold-start", writerOpts{})
	after := r.publish("after", 13, 13)
	r.waitStored(0, after, time.Minute)
	r.waitMarkThrough(0, after[0].seq, time.Minute)
	for i := range 2 {
		if missing := r.lacking(i, slices.Concat(first, old, news, after)); len(missing) > 0 {
			r.t.Fatalf("the %s replica lacks %s", liveServices[i], sample(missing))
		}
	}
	r.note("writer B held before inserting old 3..12 and frozen across the restore; A stored new 3..8; B inserted and went back to setup; after a cold start new 3..12 are all stored and nothing is lost")
}

// TestLiveRates measures R and P as the plan's burst case states, then runs the cases sized from R:
// the burst, the tail's restart in both forms, a restore during a catch-up, setups during a tail,
// and their controls.
func TestLiveRates(t *testing.T) {
	r := newLiveRig(t)
	if text := os.Getenv("EVENTSTORE_RATE_R"); text != "" {
		rate, err := strconv.ParseFloat(text, 64)
		if err != nil || rate <= 0 {
			t.Fatalf("EVENTSTORE_RATE_R %q is no rate", text)
		}
		r.rate = rate
		t.Logf("R = %.0f a second, as EVENTSTORE_RATE_R names it", rate)
	} else if !r.run("rates", r.measureRates) {
		return
	}
	r.run("burst", func() { r.burst(true) })
	r.run("burst-control", func() { r.burst(false) })
	r.run("catch-up-control", func() { r.catchUp("") })
	r.run("tail-restart-with-quorum", func() { r.catchUp("tail-restart-with-quorum") })
	r.run("tail-restart-without-quorum", func() { r.catchUp("tail-restart-without-quorum") })
	r.run("tail-restart-without-quorum-control", func() { r.catchUp("without-quorum-control") })
	r.run("restore-during-catch-up", func() { r.catchUp("restore-during-catch-up") })
	r.run("setups-during-a-tail", func() { r.catchUp("setups-during-a-tail") })
}

// measureRates measures R, the tail's storing rate, and P, p's catch-up rate: 2,560 messages
// seeded with the writer stopped, so its start leaves p behind and the tail starts at L; 100,000
// published at 10,000 a second or more; R from the first tail round that reads one of them to the
// tail round that brings q to the last, with p's catch-up running throughout; then P, the messages
// p still had to read, over the time until p reaches q. A run where p reaches q first is void and
// runs again. The run fails when P is below the floor.
func (r *liveRig) measureRates() {
	for attempt := 1; attempt <= 3; attempt++ {
		r.fresh(fmt.Sprintf("rates-%d", attempt))
		seed, _ := r.publishFast("seed", 0, burstSeed)
		seedLast := seed[len(seed)-1].seq
		var firstRead atomic.Int64
		w, stop := r.inProcessWriter(hooks{beforeGet: func(_ context.Context, at getPoint) {
			if at.loop == loopTail && at.seq > seedLast {
				firstRead.CompareAndSwap(0, time.Now().UnixNano())
			}
		}})
		// The burst starts the moment setup starts the tail at the seed's last sequence: an idle
		// tail waits up to tailPace between rounds, and p, behind by the seed alone, may reach q
		// first, which voids the run.
		for tailAt := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
			if v := w.view(); v.tail.running && v.tail.q == seedLast {
				break
			}
			if time.Now().After(tailAt) {
				r.t.Fatalf("no tail at the seed's last sequence %d a minute after the start: %+v", seedLast, w.view().tail)
			}
		}
		loadBefore := hostLoad()
		msgs, published := r.publishFast("burst", 0, burstSize)
		if published < burstPublishFloor {
			r.t.Fatalf("the burst published at %.0f a second, below the %d the measurement needs", published, burstPublishFloor)
		}
		last := msgs[len(msgs)-1].seq
		var tailDone time.Time
		var pAt uint64
		void := false
		deadline := time.Now().Add(30 * time.Minute)
		for {
			v := w.view()
			if v.tail.q >= last {
				tailDone, pAt = time.Now(), v.p
				break
			}
			if !v.tail.running || v.p >= v.tail.q {
				void = true
				break
			}
			if time.Now().After(deadline) {
				r.t.Fatalf("the tail did not reach %d in 30 minutes: %+v", last, v.tail)
			}
			time.Sleep(2 * time.Millisecond)
		}
		loadAtR := hostLoad()
		if void {
			stop()
			r.note("attempt %d void: p reached q before the tail read the burst's last message (load %s)", attempt, loadAtR)
			continue
		}
		started := time.Unix(0, firstRead.Load())
		rateR := float64(burstSize) / tailDone.Sub(started).Seconds()
		for w.view().p < last {
			if time.Now().After(deadline) {
				r.t.Fatalf("p did not reach %d in 30 minutes: p %d", last, w.view().p)
			}
			time.Sleep(2 * time.Millisecond)
		}
		pDone := time.Now()
		stop()
		rateP := float64(last-pAt) / pDone.Sub(tailDone).Seconds()
		r.rate = rateR
		r.note("attempt %d: the burst published at %.0f a second; R = %.0f a second (%d messages in %s, from the first tail read of one of them to q at %d); P = %.0f a second (%d messages p still had to read in %s); host load %s before the burst, %s at R's end, %s at P's end",
			attempt, published, rateR, burstSize, tailDone.Sub(started).Round(time.Millisecond), last, rateP, last-pAt, pDone.Sub(tailDone).Round(time.Millisecond), loadBefore, loadAtR, hostLoad())
		if rateP < floorP {
			r.t.Errorf("P = %.0f a second, below the floor of %d", rateP, floorP)
		}
		return
	}
	r.t.Fatal("three attempts in a row were void")
}

// backlogFor is the cases' backlog, 2 × 60 × R.
func backlogFor(rate float64) int { return int(math.Ceil(2 * 60 * rate)) }

// waitWriterOn waits until the writer has run setup: its start mark landed, or, without quorum,
// rule 7 stored a backlog row on replica i.
func (r *liveRig) waitWriterOn(i int, quorum bool, backlog []liveMsg) {
	r.t.Helper()
	r.until("the writer past its setup", 2*time.Minute, func() (bool, string) {
		if quorum {
			_, ok := r.newestMark(i)
			return ok, "no mark yet"
		}
		return len(r.storedIDs(i, backlog[0].tag)) > 0, "no backlog row yet"
	})
}

// burst is the plan's burst case: a backlog of 2 × 60 × R seeded with p behind it, quorum working,
// and publishing at R/2 for ten minutes; each message published during the run is stored within
// 60 s. Control (backlog false): the same publish rate with p already at L.
func (r *liveRig) burst(backlog bool) {
	rate := r.rate
	r.fresh("burst")
	var seeded []liveMsg
	if backlog {
		var published float64
		seeded, published = r.publishFast("old", 0, backlogFor(rate))
		r.note("R = %.0f: %d messages seeded with the writer stopped, at %.0f a second", rate, len(seeded), published)
	}
	r.startWriter("writer", writerOpts{})
	r.waitWriterOn(0, true, seeded)
	r.publishFor("new", rate/2, burstRun, 0)
}

// catchUp runs the cases sized from R with a backlog of 2 × 60 × R seeded with the writer stopped
// and publishing at R/2 once the writer runs:
//   - "" (the control of the next three): no event.
//   - tail-restart-with-quorum: the stream restored under its id below the tail's q, so the tail's
//     anchor changes; the new messages at the reused sequences and after are stored within 60 s.
//   - tail-restart-without-quorum: the same with the second replica down from before the writer
//     starts, so no quorum holds across the change; stored within 60 s on the first.
//   - without-quorum-control: the second down, no restore.
//   - restore-during-catch-up: the restore point within one batch below the old q, with p at
//     least 2 × 60 × R below it.
//   - setups-during-a-tail: two ClickHouse errors send the writer to setup with the stream
//     unchanged (SELECT on events.* revoked for a few seconds, twice).
func (r *liveRig) catchUp(form string) {
	rate := r.rate
	backlog := backlogFor(rate)
	r.fresh("catch-up-" + form)
	quorum := form != "tail-restart-without-quorum" && form != "without-quorum-control"
	var restoreAt int
	switch form {
	case "tail-restart-with-quorum", "tail-restart-without-quorum":
		restoreAt = backlog - 1000
	case "restore-during-catch-up":
		restoreAt = backlog + int(20*rate)
		backlog = restoreAt + 200
	}
	var seeded []liveMsg
	var at testnats.StreamSnapshot
	if restoreAt > 0 {
		below, _ := r.publishFast("old", 0, restoreAt)
		at = r.snapshot()
		above, _ := r.publishFast("old", restoreAt, backlog-restoreAt)
		seeded = append(below, above...)
	} else {
		seeded, _ = r.publishFast("old", 0, backlog)
	}
	r.note("R = %.0f: %d messages seeded with the writer stopped; restore point %d", rate, len(seeded), restoreAt)
	replica := 0
	if !quorum {
		r.stopReplica(1)
	}
	w := r.startWriter("writer", writerOpts{})
	r.waitWriterOn(replica, quorum, seeded)
	var steps []timedStep
	switch form {
	case "tail-restart-with-quorum", "tail-restart-without-quorum", "restore-during-catch-up":
		if form == "restore-during-catch-up" {
			if m, ok := r.newestMark(0); ok && uint64(restoreAt)-min(m.through, uint64(restoreAt)) < uint64(backlogFor(rate)) {
				r.t.Fatalf("p is at %d, less than 2 × 60 × R below the restore point %d: the case judges nothing", m.through, restoreAt)
			}
		}
		r.restore(at)
	case "setups-during-a-tail":
		for _, at := range []time.Duration{30 * time.Second, 90 * time.Second} {
			steps = append(steps, timedStep{at: at, do: func() {
				setups := w.log.count("back to setup")
				r.onRunning("REVOKE SELECT ON events.* FROM " + writerUser)
				r.waitFor("the writer back to setup", time.Minute, func() bool { return w.log.count("back to setup") > setups })
				time.Sleep(3 * time.Second)
				r.onRunning("GRANT SELECT ON events.* TO " + writerUser)
			}})
		}
	}
	r.publishFor("new", rate/2, sizedRun, replica, steps...)
	if form == "setups-during-a-tail" {
		if n := w.log.count("back to setup"); n < 2 {
			r.t.Fatalf("the writer went back to setup %d times, want 2", n)
		}
	}
	if !quorum {
		r.startReplica(1)
	}
}
