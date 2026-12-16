//go:build eventstorelive

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testclickhouse"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	writerUser     = testclickhouse.WriterUser
	writerPassword = "writer"
	schemaPassword = "schema"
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

// writerGrants are events_writer's grants as production's users file gives them, as SHOW GRANTS
// prints them: the events tables, the transcripts it reads beside them, and system.replicas for
// rule 1's replica read, which the image's select_from_system_db_requires_grant refuses without it.
var writerGrants = []string{
	"GRANT SELECT, INSERT ON events.* TO " + writerUser,
	"GRANT SELECT ON transcripts.* TO " + writerUser,
	"GRANT SELECT ON system.replicas TO " + writerUser,
}

// liveAdmin is the replicas' admin, which compose.yaml sets, and liveSchemaLoader the store's
// schema loader.
var (
	liveAdmin        = testclickhouse.Login{User: "test", Password: "test"}
	liveSchemaLoader = testclickhouse.Login{User: testclickhouse.SchemaUser, Password: schemaPassword}
)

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
	t     *testing.T
	stack *testclickhouse.Stack
	admin *http.Client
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
	id string
	// schema is the statements of the store's own schema file.
	schema []string
	// databases counts the events databases the run created, and database is the Keeper path of
	// the running case's.
	databases int
	database  string
	// rate is R as the rates case measured it.
	rate float64
	// skipped is the running case's reason for skipping, "" while it runs on.
	skipped string
}

func newLiveRig(t *testing.T) *liveRig {
	t.Helper()
	project := os.Getenv("EVENTSTORE_COMPOSE_PROJECT")
	if project == "" {
		t.Fatal("EVENTSTORE_COMPOSE_PROJECT is required: run testdata/run-live.sh")
	}
	r := &liveRig{t: t, stack: testclickhouse.Open(project, "testdata/compose.yaml", "third"), admin: &http.Client{Timeout: 3 * time.Minute}}
	var err error
	if r.schema, err = readStatements(fakeSchemaFile); err != nil {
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
// duration in the run's results file, a skipped case with the reason it gave skip.
func (r *liveRig) run(name string, f func()) bool {
	parent, parentDir := r.t, r.caseDir
	return parent.Run(name, func(t *testing.T) {
		r.t, r.skipped = t, ""
		r.caseDir = filepath.Join(r.logDir, strings.ReplaceAll(strings.TrimPrefix(t.Name(), parent.Name()+"/"), "/", "_"))
		if err := os.MkdirAll(r.caseDir, 0o755); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		defer func() {
			outcome := "PASS"
			switch {
			case t.Failed():
				outcome = "FAIL"
			case t.Skipped():
				outcome = "SKIP (" + r.skipped + ")"
			}
			took := time.Since(started).Round(time.Second)
			r.note("%s %s in %s", t.Name(), outcome, took)
			r.appendFile(filepath.Join(r.root, "results.tsv"), fmt.Sprintf("%s\t%s\t%s\t%s\n", time.Now().UTC().Format(time.RFC3339), t.Name(), outcome, took))
			r.t, r.caseDir = parent, parentDir
		}()
		f()
	})
}

// skip ends the running case as skipped, with its reason in the results file.
func (r *liveRig) skip(format string, args ...any) {
	r.t.Helper()
	r.skipped = fmt.Sprintf(format, args...)
	r.t.Skip(r.skipped)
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

// ok fails the case on an error of the stack.
func (r *liveRig) ok(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

// attach reads replica i's address from compose, which a start can move, points its relay there and
// waits until it answers. A replica restarted after a kill reloads its parts and its Keeper state
// first, which on a loaded host took more than two minutes.
func (r *liveRig) attach(i int) {
	r.t.Helper()
	address, err := r.stack.Address(liveServices[i], "8123")
	r.ok(err)
	r.ports[i] = "http://" + address
	r.relays[i].retarget(address)
	r.until("the "+liveServices[i]+" replica to answer", 5*time.Minute, func() (bool, string) {
		_, err := r.sql(i, "SELECT 1")
		return err == nil, fmt.Sprint(err)
	})
}

func (r *liveRig) startReplica(i int) {
	r.t.Helper()
	if i == 2 {
		r.ok(r.stack.Create(liveServices[i]))
	} else {
		r.ok(r.stack.Start(liveServices[i]))
	}
	r.attach(i)
}

// stopReplica stops replica i's server, and killReplica kills it with SIGKILL, as a crashed node.
func (r *liveRig) stopReplica(i int) { r.down(i, r.stack.Stop) }
func (r *liveRig) killReplica(i int) { r.down(i, r.stack.Kill) }

func (r *liveRig) down(i int, how func(service string) error) {
	r.t.Helper()
	r.ok(how(liveServices[i]))
	r.ports[i] = ""
	r.relays[i].retarget("")
}

// keeper runs a keeper-client command. Keeper runs as the run's user, whose HOME in the container
// is /, where keeper-client could not write its history.
func (r *liveRig) keeper(command string) string {
	r.t.Helper()
	out, err := r.stack.Exec("keeper", []string{"HOME=/tmp"}, "clickhouse", "keeper-client", "--host", "localhost", "--port", "9181", "-q", command)
	r.ok(err)
	return out
}

// shell runs script with bash in replica i's container, and returns its output.
func (r *liveRig) shell(i int, script string) string {
	r.t.Helper()
	out, err := r.stack.Exec(liveServices[i], nil, "bash", "-c", script)
	r.ok(err)
	return out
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

// createStore makes replica i's users and its events database as production does, the database a
// replica of the running case's, and drops the profile the view-errors case gives the writer.
func (r *liveRig) createStore(i int) {
	r.t.Helper()
	r.must(i, "DROP SETTINGS PROFILE IF EXISTS event_store_views")
	r.ok(testclickhouse.CreateUsers(r.ports[i], liveAdmin, writerPassword, schemaPassword))
	r.ok(testclickhouse.CreateDatabase(r.ports[i], liveAdmin, r.database))
}

// fresh starts a case from nothing: no writer, first and second running with empty tables, the
// users production's users file declares and the store's schema loaded as production loads it, no
// third replica, no failpoint, and a stream of its own named id.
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
		if r.must(i, "SELECT count() FROM system.tables WHERE database = 'events' AND name = 'bus'") == "1" {
			r.must(i, "SYSTEM START FETCHES events.bus")
		}
		r.must(i, "DROP DATABASE IF EXISTS events SYNC")
	}
	// Each case's database takes a Keeper path of its own, so nothing an earlier case's database
	// left in Keeper reaches it.
	r.databases++
	r.database = fmt.Sprintf("/event-store-databases/%s-%d-%d", id, os.Getpid(), r.databases)
	for i := range 2 {
		r.createStore(i)
	}
	r.ok(testclickhouse.LoadSchema(r.ports[0], liveSchemaLoader, r.schema))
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
	if exists, err := r.stack.Exists(liveServices[2]); err != nil || !exists {
		r.ok(err)
		return
	}
	if r.ports[2] == "" {
		r.startReplica(2)
	}
	r.must(2, "DROP DATABASE IF EXISTS events SYNC")
	r.ok(r.stack.Remove(liveServices[2]))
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
