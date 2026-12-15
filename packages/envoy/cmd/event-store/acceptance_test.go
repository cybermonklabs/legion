//go:build eventstorelive

package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// childSeed sets the writer's nkey seed in a child process: testnats unsets NATS_NKEY_SEED in every
// process that imports it, so the parent passes the seed under a name of its own.
func childSeed(t *testing.T) {
	t.Setenv("NATS_NKEY_SEED", os.Getenv("EVENTSTORE_NKEY_SEED"))
}

func TestEventStoreProcess(t *testing.T) {
	if os.Getenv("EVENTSTORE_CHILD") != "writer" {
		return
	}
	childSeed(t)
	if err := run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestEventStoreMutant is a writer that acknowledges a message before it inserts it. Its coverage
// check then finds nothing pending and covers the message, and the process dies in the insert, so
// no later read-back reaches the message.
func TestEventStoreMutant(t *testing.T) {
	if os.Getenv("EVENTSTORE_CHILD") != "mutant" {
		return
	}
	childSeed(t)
	ctx := context.Background()
	c, w, err := newWriter(splitList(os.Getenv("NATS_URLS")), splitList(os.Getenv("CLICKHOUSE_URLS")))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := w.setup(ctx); err != nil {
		t.Fatal(err)
	}
	sub, err := w.js.PullSubscribe("", "", nats.Bind(streamName, natsgrant.EventStoreDurable))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(1, nats.MaxWait(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err = msgs[0].AckSync(); err != nil {
		t.Fatal(err)
	}
	if err = w.checkCoverage(ctx); err != nil {
		t.Fatal(err)
	}
	if err = w.insertAndAck(ctx, msgs); err != nil {
		t.Fatal(err)
	}
}

// liveServices are the compose services of the two replicas, in the order of the writer's
// addresses. Each is also that replica's {replica} macro (first.xml, second.xml).
var liveServices = [2]string{"first", "second"}

// liveTables are the tables of testdata/schema.sql.
var liveTables = []string{"bus", "gaps", "writer_coverage"}

// writerGrants are the plan's events_writer grants: its tables, the SYNC that proves another
// replica's row and that the setup guard sends, and the two system tables the guard reads, which
// the image's configuration refuses (Code 497) to a user without them.
var writerGrants = []string{"SELECT, INSERT ON events.*", "SYSTEM SYNC REPLICA ON events.bus", "SYSTEM SYNC REPLICA ON events.gaps", "SELECT ON system.parts", "SELECT ON system.replication_queue"}

// codeAccessDenied is ACCESS_DENIED (ClickHouse's ErrorCodes.cpp).
const codeAccessDenied = 497

// unreachable is an address nothing answers, which the proxy forwards to for a replica the
// writer must lose.
var unreachable = &url.URL{Scheme: "http", Host: "127.0.0.1:1"}

// liveRig is the stack a live test runs on: the compose project's two replicas, which the writer
// reaches through the fault proxy and the test reaches directly as the server's admin, a NATS
// server whose writer login holds exactly the event-store grant, the writer processes the test
// starts, and one log file per case.
type liveRig struct {
	t        *testing.T
	project  string
	replicas [2]string
	client   *http.Client
	schema   []byte
	server   *testnats.Granted
	seed     string
	nc       *nats.Conn
	js       nats.JetStreamContext
	p        *acceptanceProxy
	fronts   [2]*httptest.Server
	logDir   string
	output   *caseOutput
	cases    int
	children []*exec.Cmd
	// writer is the writer process the coverage cases run.
	writer *exec.Cmd
}

// newLiveRig starts each replica's container, which a case that stops one can leave stopped, and
// reads its port from compose, which a start can move. It creates the tables and the
// writer's user with its grants on both replicas, and starts NATS and the proxy. The test
// administers the stream as the server's admin.
func newLiveRig(t *testing.T) *liveRig {
	t.Helper()
	project := os.Getenv("EVENTSTORE_COMPOSE_PROJECT")
	if project == "" {
		t.Fatal("EVENTSTORE_COMPOSE_PROJECT is required")
	}
	r := &liveRig{t: t, project: project, client: &http.Client{Timeout: 30 * time.Second}, p: &acceptanceProxy{}, output: &caseOutput{}}
	for i := range liveServices {
		r.startService(i)
	}
	schema, err := os.ReadFile("testdata/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	r.schema = schema
	for i := range r.replicas {
		r.must(i, "CREATE DATABASE IF NOT EXISTS events")
		r.createTables(i)
		r.must(i, "CREATE USER IF NOT EXISTS eventstore_writer IDENTIFIED BY 'writer'")
		for _, grant := range writerGrants {
			r.must(i, "GRANT "+grant+" TO eventstore_writer")
		}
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
	if r.js, err = r.nc.JetStream(); err != nil {
		t.Fatal(err)
	}
	for i := range r.replicas {
		r.p.retarget(i, r.target(i))
		r.fronts[i] = httptest.NewServer(r.p.replica(i))
		t.Cleanup(r.fronts[i].Close)
	}
	t.Cleanup(func() { r.p.set("") })
	// Each case keeps one log file in the test's directory of the run's, with the writer processes'
	// output while it runs and its outcome. run-live.sh makes the run's directory; a run without it
	// makes one here, kept after the test ends.
	logDir := os.Getenv("EVENTSTORE_LOG_DIR")
	if logDir == "" {
		if logDir, err = os.MkdirTemp("", "event-store-acceptance-"); err != nil {
			t.Fatal(err)
		}
	}
	r.logDir = filepath.Join(logDir, t.Name())
	if err := os.Mkdir(r.logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Logf("event-store acceptance logs: %s", r.logDir)
	t.Cleanup(r.output.close)
	t.Cleanup(func() {
		for _, cmd := range r.children {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}
	})
	return r
}

func (r *liveRig) target(i int) *url.URL {
	r.t.Helper()
	target, err := url.Parse(r.replicas[i])
	if err != nil {
		r.t.Fatal(err)
	}
	return target
}

func (r *liveRig) query(i int, sql string) (string, error) {
	c := clickhouse{urls: []string{r.replicas[i]}, user: "test", password: "test", client: r.client}
	b, err := c.query(context.Background(), sql)
	return strings.TrimSpace(string(b)), err
}

func (r *liveRig) must(i int, sql string) string {
	r.t.Helper()
	value, err := r.query(i, sql)
	if err != nil {
		r.t.Fatalf("%s on the %s replica: %v", sql, liveServices[i], err)
	}
	return value
}

func (r *liveRig) onBoth(sql string) {
	r.t.Helper()
	for i := range r.replicas {
		r.must(i, sql)
	}
}

func (r *liveRig) createTables(i int) {
	r.t.Helper()
	for _, sql := range strings.Split(string(r.schema), ";") {
		if strings.TrimSpace(sql) != "" {
			r.must(i, sql)
		}
	}
}

func (r *liveRig) compose(args ...string) string {
	r.t.Helper()
	out, err := exec.Command("docker", append([]string{"compose", "-p", r.project, "-f", "testdata/compose.yaml"}, args...)...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("compose %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *liveRig) port(i int) string {
	r.t.Helper()
	return "http://" + r.compose("port", liveServices[i], "8123")
}

// startService starts replica i's container and waits until it answers. A start can move its port,
// so the rig reads it again; the proxy keeps its target until the caller moves it.
func (r *liveRig) startService(i int) {
	r.t.Helper()
	r.compose("start", liveServices[i])
	r.replicas[i] = r.port(i)
	r.waitFor("the restarted "+liveServices[i]+" replica", 90*time.Second, func() bool { _, err := r.query(i, "SELECT 1"); return err == nil })
}

func (r *liveRig) keeper(command string) string {
	r.t.Helper()
	return r.compose("exec", "-T", "keeper", "clickhouse", "keeper-client", "--host", "localhost", "--port", "9181", "-q", command)
}

func (r *liveRig) beginCase(name string) time.Time {
	r.t.Helper()
	r.cases++
	if err := r.output.begin(filepath.Join(r.logDir, fmt.Sprintf("%02d-%s.log", r.cases, name))); err != nil {
		r.t.Fatal(err)
	}
	return time.Now()
}

func (r *liveRig) logf(format string, args ...any) {
	r.t.Helper()
	line := fmt.Sprintf(format, args...)
	r.t.Log(line)
	r.output.note(line)
}

func (r *liveRig) startChild(mode string) *exec.Cmd {
	r.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		r.t.Fatal(err)
	}
	pattern := "^TestEventStoreProcess$"
	if mode == "mutant" {
		pattern = "^TestEventStoreMutant$"
	}
	cmd := exec.Command(exe, "-test.run="+pattern, "-test.v")
	cmd.Env = append(os.Environ(), "EVENTSTORE_CHILD="+mode, "NATS_URLS="+r.server.URL(), "EVENTSTORE_NKEY_SEED="+r.seed,
		"CLICKHOUSE_URLS="+r.fronts[0].URL+","+r.fronts[1].URL, "CLICKHOUSE_USER=eventstore_writer", "CLICKHOUSE_PASSWORD=writer")
	cmd.Stdout, cmd.Stderr = r.output, r.output
	if err := cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	r.children = append(r.children, cmd)
	return cmd
}

func (r *liveRig) kill(cmd *exec.Cmd) {
	r.t.Helper()
	if err := cmd.Process.Kill(); err != nil {
		r.t.Fatal(err)
	}
	_ = cmd.Wait()
}

func (r *liveRig) waitFor(what string, within time.Duration, f func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.t.Fatalf("timed out after %s waiting for %s", within, what)
}

func (r *liveRig) waitSignal(ch <-chan struct{}) {
	r.t.Helper()
	select {
	case <-ch:
	case <-time.After(45 * time.Second):
		r.t.Fatal("writer did not reach the insert boundary")
	}
}

func (r *liveRig) addStream(id string) {
	r.t.Helper()
	if _, err := r.js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: id}}); err != nil {
		r.t.Fatal(err)
	}
}

// publishOn publishes payload on subject and returns its stream sequence.
func (r *liveRig) publishOn(subject, payload string) uint64 {
	r.t.Helper()
	ack, err := r.js.Publish(subject, []byte(payload))
	if err != nil {
		r.t.Fatal(err)
	}
	return ack.Sequence
}

func (r *liveRig) streamInfo() *nats.StreamInfo {
	r.t.Helper()
	info, err := r.js.StreamInfo(streamName)
	if err != nil {
		r.t.Fatal(err)
	}
	return info
}

func (r *liveRig) lastSeq() uint64 {
	r.t.Helper()
	return r.streamInfo().State.LastSeq
}

// streamKey is the coverage key of the stream NATS carries now.
func (r *liveRig) streamKey() string {
	r.t.Helper()
	return checkpointKey(r.streamInfo().Config.Metadata[bus.StreamIDMetadataKey])
}

func (r *liveRig) settledAndPulling() bool {
	v, e := r.js.ConsumerInfo(streamName, natsgrant.EventStoreDurable)
	return e == nil && v.NumPending == 0 && v.NumAckPending == 0 && v.NumWaiting > 0
}

// row reads, on replica on, the coverage row of the stream NATS carries now under key: its
// covered_through and last_seen, and whether there is one. A replica that does not answer holds
// none.
func (r *liveRig) row(on int, key string) (covered, lastSeen uint64, found bool) {
	r.t.Helper()
	value, err := r.query(on, fmt.Sprintf("SELECT covered_through, last_seen FROM events.writer_coverage FINAL WHERE stream = %s AND replica = %s FORMAT TabSeparated", quote(r.streamKey()), quote(key)))
	fields := strings.Split(value, "\t")
	if err != nil || len(fields) != 2 {
		return 0, 0, false
	}
	covered, _ = strconv.ParseUint(fields[0], 10, 64)
	lastSeen, _ = strconv.ParseUint(fields[1], 10, 64)
	return covered, lastSeen, true
}

// own is replica i's own row of the stream NATS carries now: covered_through and last_seen.
func (r *liveRig) own(i int) (covered, lastSeen uint64) {
	r.t.Helper()
	covered, lastSeen, _ = r.row(i, liveServices[i])
	return covered, lastSeen
}

func (r *liveRig) countWhere(i int, where string) string {
	r.t.Helper()
	return r.must(i, "SELECT count() FROM events.bus FINAL WHERE "+where)
}

func (r *liveRig) gapCount(i int, where string) string {
	r.t.Helper()
	return r.must(i, "SELECT count() FROM events.gaps FINAL WHERE "+where)
}

// describe is replica on's coverage rows and gaps of the stream NATS carries now, for a failure.
func (r *liveRig) describe(on int) string {
	r.t.Helper()
	stream := quote(r.streamKey())
	rows, _ := r.query(on, "SELECT replica, covered_through, last_seen, bus_block, gaps_block FROM events.writer_coverage FINAL WHERE stream = "+stream+" ORDER BY replica FORMAT TabSeparated")
	gaps, _ := r.query(on, "SELECT first_seq, last_seq, reason FROM events.gaps FINAL WHERE stream = "+stream+" ORDER BY first_seq FORMAT TabSeparated")
	return fmt.Sprintf("the %s replica's rows (replica, covered, last_seen, bus_block, gaps_block) [%s], gaps [%s]", liveServices[on], strings.ReplaceAll(rows, "\n", "; "), strings.ReplaceAll(gaps, "\n", "; "))
}

// unaccounted lists the payloads, by stream sequence, that replica on holds neither as a row nor
// inside a gap row of the stream NATS carries now.
func (r *liveRig) unaccounted(on int, payloads map[uint64]string) []string {
	r.t.Helper()
	var silent []string
	for _, seq := range slices.Sorted(maps.Keys(payloads)) {
		if r.countWhere(on, "raw = "+quote(payloads[seq])) == "1" {
			continue
		}
		if r.gapCount(on, fmt.Sprintf("stream = %s AND first_seq <= %d AND last_seq >= %d", quote(r.streamKey()), seq, seq)) == "0" {
			silent = append(silent, payloads[seq])
		}
	}
	return silent
}

func TestReplicatedWriterAcceptance(t *testing.T) {
	r := newLiveRig(t)
	start := time.Now()
	r.addStream("original")
	js := r.js
	query, mustQuery, onBoth, countWhere := r.query, r.must, r.onBoth, r.countWhere
	beginCase, caseLogf, startChild, kill := r.beginCase, r.logf, r.startChild, r.kill
	waitFor, waitSignal, publishOn, lastSeq, settledAndPulling := r.waitFor, r.waitSignal, r.publishOn, r.lastSeq, r.settledAndPulling
	subjects := []string{"notifications.legion.test.state", "notifications.legion.test.worker", "notifications.legion.wake", "notifications.dispatch.test", "notifications.github.test"}
	publish := func(from, count int) {
		t.Helper()
		for i := from; i < from+count; i++ {
			payload := []byte(fmt.Sprintf("message-%d", i))
			if i == 4 {
				payload = []byte{0, 0xff, '\n', '"', '\\'}
			}
			if _, err := js.Publish(subjects[i%len(subjects)], payload); err != nil {
				t.Fatal(err)
			}
		}
	}
	ownCovered := func(i int) uint64 { covered, _ := r.own(i); return covered }
	ownSeen := func(i int) uint64 { _, seen := r.own(i); return seen }
	gapCount := func(where string) string {
		t.Helper()
		return r.gapCount(0, where)
	}

	// Each grant the writer holds beyond its tables is one its own statements need: as the writer's
	// user, the statement is refused without the grant and answered with it. Setup fails on each
	// refusal (guard, blocks, fetchQueue); the refused-sync case shows it for the SYNC end to end.
	caseStart := beginCase("grants")
	writerLogin := clickhouse{urls: []string{r.replicas[0]}, user: "eventstore_writer", password: "writer", client: r.client}
	bg := context.Background()
	for _, s := range []struct {
		grant string
		run   func() error
	}{
		{"SYSTEM SYNC REPLICA ON events.bus", func() error { return writerLogin.syncTable(bg, 0, "bus") }},
		{"SYSTEM SYNC REPLICA ON events.gaps", func() error { return writerLogin.syncTable(bg, 0, "gaps") }},
		{"SELECT ON system.parts", func() error { _, _, err := writerLogin.blocks(bg, 0); return err }},
		{"SELECT ON system.replication_queue", func() error { _, err := writerLogin.fetchQueue(bg); return err }},
	} {
		mustQuery(0, "REVOKE "+s.grant+" FROM eventstore_writer")
		refusal := s.run()
		mustQuery(0, "GRANT "+s.grant+" TO eventstore_writer")
		if code := exceptionCode(refusal); code != codeAccessDenied {
			t.Fatalf("without %s the writer's statement answered %v (code %d), want Code %d (ACCESS_DENIED)", s.grant, refusal, code, codeAccessDenied)
		}
		if err := s.run(); err != nil {
			t.Fatalf("with %s the writer's statement failed: %v", s.grant, err)
		}
	}
	caseLogf("grants: each SYNC and system-table statement of the writer refused with Code %d without its grant and answered with it; duration %s", codeAccessDenied, time.Since(caseStart))

	// The acknowledge-before-insert mutant loses the message the kill interrupts.
	caseStart = beginCase("mutant-control")
	r.p.set("")
	child := startChild("writer")
	waitFor("durable consumer", 30*time.Second, func() bool { _, err := js.ConsumerInfo(streamName, natsgrant.EventStoreDurable); return err == nil })
	kill(child)
	boundary := r.p.set("before")
	mutant := startChild("mutant")
	publishOn("notifications.legion.test.state", "mutant-control")
	waitSignal(boundary)
	kill(mutant)
	r.p.set("")
	child = startChild("writer")
	waitFor("restarted writer pulling after the mutant's acknowledgement", 30*time.Second, settledAndPulling)
	if got := countWhere(0, "raw = 'mutant-control'"); got != "0" {
		t.Fatalf("mutant control unexpectedly kept the acknowledged message: %s", got)
	}
	caseLogf("mutant control: one message published, zero stored; duration %s", time.Since(caseStart))
	kill(child)

	// Kill once after a batch is received and before its insert, once after the insert and before
	// the acknowledgement.
	caseStart = beginCase("kills")
	boundary = r.p.set("before")
	child = startChild("writer")
	publish(0, 1)
	waitSignal(boundary)
	kill(child)
	boundary = r.p.set("after")
	child = startChild("writer")
	publish(1, 999)
	waitSignal(boundary)
	if got := mustQuery(0, "SELECT count() FROM events.bus FINAL"); got == "0" {
		t.Fatal("the insert did not reach ClickHouse before the second kill")
	}
	kill(child)
	r.p.set("")
	child = startChild("writer")
	stored := func() string {
		return mustQuery(0, "SELECT count(), uniqExact(message_key), uniqExact(stream_seq), min(stream_seq), max(stream_seq) FROM events.bus FINAL FORMAT TabSeparated")
	}
	waitFor("1000 messages stored once", 90*time.Second, func() bool { return stored() == "1000\t1000\t1000\t2\t1001" })
	caseLogf("after two kills: count, keys, sequences, first, last = %s; rows read without FINAL %s; duration %s", stored(), mustQuery(0, "SELECT count() FROM events.bus"), time.Since(caseStart))
	if got := mustQuery(0, "SELECT countIf(subject='notifications.legion.test.state'),countIf(subject='notifications.legion.test.worker'),countIf(subject='notifications.legion.wake'),countIf(subject='notifications.dispatch.test'),countIf(subject='notifications.github.test') FROM events.bus FINAL FORMAT TabSeparated"); got != "200\t200\t200\t200\t200" {
		t.Fatalf("Legion state, worker and wake, Dispatch and GitHub counts = %q, want 200 each", got)
	}
	lag, err := strconv.ParseInt(mustQuery(0, "SELECT max(dateDiff('millisecond',published_at,written_at)) FROM events.bus FINAL"), 10, 64)
	if err != nil || lag >= 60000 {
		t.Fatalf("maximum capture delay = %d ms (%v), want under 60000 ms", lag, err)
	}
	caseLogf("maximum capture delay: %d ms", lag)
	row := strings.Split(mustQuery(0, "SELECT message_key, subject, toString(toUnixTimestamp64Nano(published_at)), hex(raw) FROM events.bus FINAL WHERE stream_seq=6 FORMAT TabSeparated"), "\t")
	if len(row) != 4 || row[3] != "00FF0A225C" {
		t.Fatalf("binary message row: %q", row)
	}
	streamCopy, err := js.GetMsg(streamName, 6)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := hex.DecodeString(row[3])
	key := contractKey(t, fakeBusRow{Subject: row[1], PublishedAt: streamCopy.Time.UTC().Format(publishedLayout), Raw: string(raw)})
	if published := strconv.FormatInt(streamCopy.Time.UnixNano(), 10); row[2] != published || row[0] != key {
		t.Fatalf("stored published_at %s and message_key %s; the stream holds %s, whose key the contract derives as %s", row[2], row[0], published, key)
	}
	if got := gapCount("1"); got != "0" {
		t.Fatalf("unexpected gap without expiry: %s", got)
	}

	// The Legion hand-off lane is captured; agents' and roles' direct messages are not.
	caseStart = beginCase("capture")
	publishOn("notifications.agent.ses_1", "excluded-agent-message")
	publishOn("notifications.role.architect", "excluded-role-message")
	publishOn("notifications.legion.test.agents.ses_1", "legion-hand-off")
	waitFor("the hand-off stored", 30*time.Second, func() bool { return countWhere(0, "raw = 'legion-hand-off'") == "1" })
	if got := countWhere(0, "raw IN ('excluded-agent-message','excluded-role-message')"); got != "0" {
		t.Fatalf("direct messages were stored: %s", got)
	}
	caseLogf("capture: hand-off stored, agent and role messages not stored; duration %s", time.Since(caseStart))

	// Setup's guard SYNCs the replica it serves as the writer's user: while that grant is gone,
	// setup fails and stores nothing, and once it is back the writer goes on.
	caseStart = beginCase("refused-sync")
	kill(child)
	onBoth("REVOKE SYSTEM SYNC REPLICA ON events.bus FROM eventstore_writer")
	child = startChild("writer")
	publishOn("notifications.legion.test.state", "behind-a-refused-sync")
	waitFor("the writer's setup refused its SYNC", 30*time.Second, func() bool {
		return r.output.contains("necessary to have the grant SYSTEM SYNC REPLICA ON events.bus")
	})
	if got := countWhere(0, "raw = 'behind-a-refused-sync'"); got != "0" {
		t.Fatalf("a message stored while setup's SYNC was refused: %s", got)
	}
	onBoth("GRANT SYSTEM SYNC REPLICA ON events.bus TO eventstore_writer")
	waitFor("the message stored once the grant is back", 30*time.Second, func() bool { return countWhere(0, "raw = 'behind-a-refused-sync'") == "1" })
	caseLogf("refused sync: setup failed with ACCESS_DENIED and stored nothing, and stored the message once the grant was back; duration %s", time.Since(caseStart))

	// A caught-up writer writes no gap when only messages it does not capture expire.
	caseStart = beginCase("uncaptured-expiry")
	for i := range 20 {
		publishOn("notifications.agent.ses_1", fmt.Sprintf("uncaptured-%d", i))
	}
	uncaptured := lastSeq()
	waitFor("coverage through the uncaptured messages", 75*time.Second, func() bool { return ownCovered(0) >= uncaptured })
	info, err := js.StreamInfo(streamName)
	if err != nil {
		t.Fatal(err)
	}
	cfg := info.Config
	originalDuplicates := cfg.Duplicates
	cfg.Duplicates, cfg.MaxAge = 5*time.Second, 5*time.Second
	if _, err = js.UpdateStream(&cfg); err != nil {
		t.Fatal(err)
	}
	waitFor("every message expired", 60*time.Second, func() bool {
		v, e := js.StreamInfo(streamName)
		return e == nil && v.State.Msgs == 0
	})
	cfg.Duplicates, cfg.MaxAge = originalDuplicates, 0
	if _, err = js.UpdateStream(&cfg); err != nil {
		t.Fatal(err)
	}
	publishOn("notifications.legion.test.state", "after-uncaptured-expiry")
	marker := lastSeq()
	waitFor("coverage through the next captured message", 75*time.Second, func() bool { return ownCovered(0) >= marker })
	if got := gapCount("1"); got != "0" {
		t.Fatalf("gaps after only covered and uncaptured messages expired: %s", got)
	}
	caseLogf("uncaptured expiry: 20 uncaptured messages covered through %d and expired, no gap; duration %s", uncaptured, time.Since(caseStart))

	// ClickHouse refuses inserts while 100 messages expire unread. The replicas' own rows last saw a
	// message that expires with them, but each is the last row the running writer process wrote for
	// its replica, so its coverage stands and the gap is exactly the 100 messages. Every stored row
	// stays.
	caseStart = beginCase("expiry")
	storedRows := "SELECT count(), uniqExact(stream_seq), min(stream_seq), max(stream_seq) FROM events.bus FINAL FORMAT TabSeparated"
	storedBefore := mustQuery(0, storedRows)
	onBoth("REVOKE INSERT ON events.* FROM eventstore_writer")
	refused := clickhouse{urls: []string{r.replicas[0]}, user: "eventstore_writer", password: "writer", client: r.client}
	now := time.Now().UTC().Format(millisLayout)
	control := []byte(fmt.Sprintf("{\"stream\":\"control\",\"stream_seq\":1,\"subject\":\"control\",\"published_at\":%q,\"written_at\":%q,\"raw\":\"control\"}\n", now, now))
	if err := refused.insert(context.Background(), "bus", control); err == nil || !strings.Contains(err.Error(), "ACCESS_DENIED") {
		t.Fatalf("ClickHouse insert refusal control: %v", err)
	}
	beforeExpiry := lastSeq()
	cfg.Duplicates, cfg.MaxAge = 30*time.Second, time.Minute
	if _, err = js.UpdateStream(&cfg); err != nil {
		t.Fatal(err)
	}
	publish(1000, 100)
	time.Sleep(2 * time.Minute)
	cfg.Duplicates, cfg.MaxAge = originalDuplicates, 0
	if _, err = js.UpdateStream(&cfg); err != nil {
		t.Fatal(err)
	}
	onBoth("GRANT INSERT ON events.* TO eventstore_writer")
	expiryGap := fmt.Sprintf("first_seq=%d AND last_seq=%d AND reason='%s'", beforeExpiry+1, beforeExpiry+100, reasonExpired)
	waitFor("expiry gap", 90*time.Second, func() bool {
		v, e := query(0, "SELECT count() FROM events.gaps FINAL WHERE "+expiryGap)
		return e == nil && v == "1"
	})
	if got := gapCount("1"); got != "1" {
		t.Fatalf("expected one potential gap, got %s", got)
	}
	if got := mustQuery(0, storedRows); got != storedBefore {
		t.Fatalf("stored rows (count, sequences, first, last) after the outage %q, want %q: a stored row was lost", got, storedBefore)
	}
	waitFor("writer pulling after the outage", 60*time.Second, settledAndPulling)
	caseLogf("expiry: gap %s; stored rows (count, sequences, first, last) %s kept; duration %s", mustQuery(0, "SELECT first_seq, last_seq, reason FROM events.gaps FINAL FORMAT TabSeparated"), storedBefore, time.Since(caseStart))

	// The replica the writer writes to goes down: it fails over to the other and loses nothing.
	caseStart = beginCase("failover")
	down := r.p.lastReplica()
	up := 1 - down
	before, err := strconv.Atoi(mustQuery(up, "SELECT count() FROM events.bus FINAL"))
	if err != nil {
		t.Fatal(err)
	}
	r.compose("stop", liveServices[down])
	publish(1100, 100)
	waitFor("100 rows on the surviving replica", 60*time.Second, func() bool {
		v, e := query(up, "SELECT count() FROM events.bus FINAL")
		return e == nil && v == strconv.Itoa(before+100)
	})
	r.startService(down)
	r.p.retarget(down, r.target(down))
	mustQuery(down, "SYSTEM SYNC REPLICA events.bus")
	want := fmt.Sprintf("%d\t%d", before+100, before+100)
	if got := mustQuery(down, "SELECT count(), uniqExact(message_key) FROM events.bus FINAL FORMAT TabSeparated"); got != want {
		t.Fatalf("restarted replica holds %s, want %s", got, want)
	}
	if got := countWhere(down, "raw IN ("+quotedPayloads(1100, 100)+")"); got != "100" {
		t.Fatalf("new rows on the restarted replica: %s", got)
	}
	caseLogf("failover: the writer's replica %s stopped; the %s replica stored the 100 messages and the restarted one holds %d rows; duration %s", liveServices[down], liveServices[up], before+100, time.Since(caseStart))

	// The durable is deleted under the running writer.
	caseStart = beginCase("deleted-durable")
	if err := js.DeleteConsumer(streamName, natsgrant.EventStoreDurable); err != nil {
		t.Fatal(err)
	}
	publishOn("notifications.legion.test.state", "after-durable-delete")
	waitFor("the message after the durable's delete stored", 30*time.Second, func() bool {
		v, e := query(0, "SELECT count() FROM events.bus FINAL WHERE raw = 'after-durable-delete'")
		return e == nil && v == "1"
	})
	caseLogf("deleted durable: recreated and the next message stored; duration %s", time.Since(caseStart))

	// GitHub's rename publisher copies an event to the former repository's subject with its id.
	caseStart = beginCase("rename-copy")
	for _, repository := range []string{"current", "former"} {
		subject := "notifications.github.org." + repository + ".pr.7"
		publishOn(subject, fmt.Sprintf(`{"event_id":"evt-rename-copy","topic":%q,"payload":{"kind":"pr"}}`, subject))
	}
	waitFor("both copies stored", 30*time.Second, func() bool {
		v, e := query(0, "SELECT count() FROM events.bus FINAL WHERE JSONExtractString(raw, 'event_id') = 'evt-rename-copy'")
		return e == nil && v == "2"
	})
	caseLogf("rename copy: one event id on two subjects stored as two rows; duration %s", time.Since(caseStart))

	// restartCovered starts the writer again once the running one acknowledged every message, so the
	// new one's first coverage check, which the next runs a minute later, finds nothing pending and
	// covers the whole stream.
	restartCovered := func() uint64 {
		t.Helper()
		waitFor("the writer settled before its restart", 30*time.Second, settledAndPulling)
		kill(child)
		child = startChild("writer")
		through := lastSeq()
		waitFor("coverage through the stream", 30*time.Second, func() bool { return ownCovered(0) >= through })
		return through
	}
	// backup and restore follow the night's order for events on the first replica: writer_coverage
	// first, then both SYNCs, then bus and gaps, so no restored row vouches for rows the restored
	// tables lack; the restore takes writer_coverage last.
	backup := func(name string) {
		t.Helper()
		mustQuery(0, "BACKUP TABLE events.writer_coverage TO Disk('backups', '"+name+"-coverage')")
		mustQuery(0, "SYSTEM SYNC REPLICA events.bus LIGHTWEIGHT")
		mustQuery(0, "SYSTEM SYNC REPLICA events.gaps LIGHTWEIGHT")
		mustQuery(0, "BACKUP TABLE events.bus, TABLE events.gaps TO Disk('backups', '"+name+"-tables')")
	}
	restore := func(name string) {
		t.Helper()
		for i := range r.replicas {
			for _, table := range liveTables {
				mustQuery(i, "DROP TABLE IF EXISTS events."+table+" SYNC")
			}
		}
		mustQuery(0, "RESTORE TABLE events.bus, TABLE events.gaps FROM Disk('backups', '"+name+"-tables')")
		mustQuery(0, "RESTORE TABLE events.writer_coverage FROM Disk('backups', '"+name+"-coverage')")
		r.createTables(1)
		for _, table := range liveTables {
			mustQuery(1, "SYSTEM SYNC REPLICA events."+table)
		}
	}

	// ClickHouse is restored from a backup behind the durable's acknowledgement floor.
	caseStart = beginCase("restored-behind-durable")
	restartCovered()
	backup("behind-the-durable")
	covered := ownCovered(0)
	publishOn("notifications.legion.test.state", "lost-a")
	publishOn("notifications.dispatch.test", "lost-b")
	publishOn("notifications.github.test", "kept-c")
	publishOn("notifications.legion.test.worker", "kept-d")
	waitFor("the four messages stored and acknowledged", 30*time.Second, func() bool {
		return countWhere(0, "raw IN ('lost-a','lost-b','kept-c','kept-d')") == "4" && settledAndPulling()
	})
	if err := js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: lastSeq() - 1}); err != nil {
		t.Fatal(err)
	}
	kill(child)
	restore("behind-the-durable")
	if got := countWhere(0, "raw IN ('lost-a','lost-b','kept-c','kept-d')"); got != "0" {
		t.Fatalf("restore control: the restored store holds %s of the four messages", got)
	}
	child = startChild("writer")
	waitFor("the retained messages read back", 60*time.Second, func() bool { return countWhere(0, "raw IN ('kept-c','kept-d')") == "2" })
	if got := countWhere(0, "raw IN ('lost-a','lost-b')"); got != "0" {
		t.Fatalf("purged messages stored: %s", got)
	}
	readBackGap := fmt.Sprintf("first_seq=%d AND last_seq=%d AND reason='%s'", covered+1, covered+2, reasonExpired)
	waitFor("the gap for the purged sequences", 30*time.Second, func() bool {
		v, e := query(0, "SELECT count() FROM events.gaps FINAL WHERE "+readBackGap)
		return e == nil && v == "1"
	})
	if got := gapCount(fmt.Sprintf("last_seq > %d", covered)); got != "1" {
		t.Fatalf("gaps past the backup's coverage: %s, want only the purged sequences", got)
	}
	caseLogf("store restored behind the durable: kept-c and kept-d read back, gap %d..%d for the purged sequences only; duration %s", covered+1, covered+2, time.Since(caseStart))

	// ClickHouse is restored from a backup while the writer keeps running through a quiet stream,
	// so the restore need fail none of its requests.
	caseStart = beginCase("restored-under-writer")
	restartCovered()
	backup("under-the-running-writer")
	covered = ownCovered(0)
	publishOn("notifications.legion.test.state", "late-e")
	publishOn("notifications.dispatch.test", "late-f")
	waitFor("the late messages stored, acknowledged and seen", 30*time.Second, func() bool {
		return countWhere(0, "raw IN ('late-e','late-f')") == "2" && settledAndPulling() && ownSeen(0) >= covered+2
	})
	restore("under-the-running-writer")
	if got := countWhere(0, "raw IN ('late-e','late-f')"); got != "0" {
		t.Fatalf("restore control: the restored store holds %s of the late messages", got)
	}
	publishOn("notifications.github.test", "after-live-restore")
	waitFor("the late messages read back under the running writer", 60*time.Second, func() bool {
		return countWhere(0, "raw IN ('late-e','late-f','after-live-restore')") == "3"
	})
	if got := gapCount(fmt.Sprintf("last_seq > %d", covered)); got != "0" {
		t.Fatalf("gaps past the backup's coverage: %s, want none: the stream holds every message", got)
	}
	caseLogf("store restored under the running writer: late-e and late-f read back, no gap; duration %s", time.Since(caseStart))

	// A batch is inserted and the writer dies before it acknowledges the batch; a mutation then rolls
	// the store back and leaves Keeper's block history. The redelivered batch must be stored again.
	// Coverage reaches the stream first, so the restarted writer reads nothing back and its first bus
	// insert is the held batch.
	caseStart = beginCase("held-batch-rolled-back")
	restartCovered()
	kill(child)
	for _, payload := range []string{"held-1", "held-2", "held-3"} {
		publishOn("notifications.legion.test.state", payload)
	}
	held := "raw IN ('held-1','held-2','held-3')"
	boundary = r.p.set("after")
	child = startChild("writer")
	waitSignal(boundary)
	if got := countWhere(0, held); got != "3" {
		t.Fatalf("held batch: %s rows stored before the rollback, want 3", got)
	}
	kill(child)
	mustQuery(0, "ALTER TABLE events.bus DELETE WHERE "+held+" SETTINGS mutations_sync = 2")
	if got := countWhere(0, held); got != "0" {
		t.Fatalf("rollback control: %s held rows left", got)
	}
	r.p.set("")
	child = startChild("writer")
	waitFor("the redelivered batch stored again", 60*time.Second, func() bool { return countWhere(0, held) == "3" })
	caseLogf("held batch rolled back: the three redelivered messages stored once; duration %s", time.Since(caseStart))

	// The stream is deleted and created again under a new id while a message is seen but unstored.
	caseStart = beginCase("recreation")
	oldKey := checkpointKey("original")
	restartCovered()
	r.p.set("refuse-bus")
	publishOn("notifications.legion.test.state", "unread-before-recreation")
	unread := lastSeq()
	waitFor("the unread message seen", 30*time.Second, func() bool { return ownSeen(0) == unread })
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	r.addStream("replacement")
	r.p.set("")
	publishOn("notifications.legion.test.state", "replacement-1")
	publishOn("notifications.legion.test.state", "replacement-2")
	waitFor("the replacement stream captured", 60*time.Second, func() bool { return countWhere(0, "raw IN ('replacement-1','replacement-2')") == "2" })
	if got := gapCount(fmt.Sprintf("stream='%s' AND first_seq=%d AND last_seq=%d AND reason='%s'", oldKey, unread, unread, reasonRecreated)); got != "1" {
		t.Fatalf("recreation gap count: %s", got)
	}
	caseLogf("recreation: gap %s %d..%d; duration %s", oldKey, unread, unread, time.Since(caseStart))

	// The stream is restored from a snapshot after messages were seen whose insert ClickHouse
	// refused, and new messages pass the old last_seen before the writer starts again.
	caseStart = beginCase("stream-restore")
	newKey := checkpointKey("replacement")
	publishOn("notifications.legion.test.state", "original-3")
	waitFor("original-3 stored", 30*time.Second, func() bool { return countWhere(0, "raw = 'original-3'") == "1" && settledAndPulling() })
	kill(child)
	child = startChild("writer")
	waitFor("coverage through original-3", 30*time.Second, func() bool { return ownCovered(0) >= 3 })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	snapshot, err := testnats.SnapshotStream(ctx, r.nc, streamName)
	if err != nil {
		t.Fatal(err)
	}
	onBoth("REVOKE INSERT ON events.bus FROM eventstore_writer")
	publishOn("notifications.legion.test.state", "unstored-4")
	publishOn("notifications.legion.test.state", "unstored-5")
	waitFor("the unstored messages seen", 30*time.Second, func() bool { return ownSeen(0) == 5 })
	kill(child)
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	if err = testnats.RestoreStream(ctx, r.nc, streamName, snapshot); err != nil {
		t.Fatal(err)
	}
	onBoth("GRANT INSERT ON events.bus TO eventstore_writer")
	for _, payload := range []string{"new-4", "new-5", "new-6"} {
		publishOn("notifications.legion.test.state", payload)
	}
	if restored := lastSeq(); restored != 6 {
		t.Fatalf("the restored stream's last sequence is %d, want 6, past last_seen 5", restored)
	}
	child = startChild("writer")
	waitFor("the new messages stored", 60*time.Second, func() bool { return countWhere(0, "raw IN ('new-4','new-5','new-6')") == "3" })
	if got := mustQuery(0, "SELECT countIf(raw='replacement-1'), countIf(raw='replacement-2'), countIf(raw='original-3'), countIf(raw IN ('unstored-4','unstored-5')) FROM events.bus FINAL FORMAT TabSeparated"); got != "1\t1\t1\t0" {
		t.Fatalf("restored and unstored messages: %q, want 1 1 1 0", got)
	}
	if got := gapCount(fmt.Sprintf("stream='%s' AND first_seq=4 AND last_seq=5 AND reason='%s'", newKey, reasonRestored)); got != "1" {
		t.Fatalf("restore gap count: %s", got)
	}
	caseLogf("stream restore: replayed messages once, new-4..6 stored once, gap %s 4..5 for the unstored messages; duration %s", newKey, time.Since(caseStart))

	// The writer writes the first replica's own row past a message, whose insert there then fails,
	// and fails over to the second, which fetches no coverage row from the first: every row there
	// has a last_seen before that message, as on a replica behind on replication. The stream is
	// recreated while setup cannot read it. The message, seen and never stored, needs a gap row.
	caseStart = beginCase("lagging-failover")
	lagged := 1
	through := restartCovered()
	waitFor("the second replica's own row covering the stream", 30*time.Second, func() bool { return ownCovered(lagged) >= through })
	mustQuery(lagged, "SYSTEM SYNC REPLICA events.writer_coverage")
	t.Cleanup(func() { _, _ = query(lagged, "SYSTEM START FETCHES events.writer_coverage") })
	mustQuery(lagged, "SYSTEM STOP FETCHES events.writer_coverage")
	boundary = r.p.set("before-refuse")
	publishOn("notifications.legion.test.state", "unstored-before-failover")
	unstored := lastSeq()
	waitSignal(boundary)
	waitFor("the unstored message seen on the first replica", 30*time.Second, func() bool { return ownSeen(0) == unstored })
	lagSeen, err := strconv.ParseUint(mustQuery(lagged, "SELECT max(last_seen) FROM events.writer_coverage FINAL WHERE stream = "+quote(newKey)), 10, 64)
	if err != nil || lagSeen >= unstored {
		t.Fatalf("lag control: the second replica's rows have last_seen up to %d (%v), not behind %d", lagSeen, err, unstored)
	}
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	refusedBefore := r.p.refusals()
	r.p.set("")
	waitFor("the held insert refused, which moves the writer to the second replica", 30*time.Second, func() bool { return r.p.refusals() > refusedBefore })
	r.addStream("lagging-replacement")
	publishOn("notifications.legion.test.state", "after-lagging-failover")
	waitFor("the recreated stream captured on the second replica", 60*time.Second, func() bool { return countWhere(lagged, "raw = 'after-lagging-failover'") == "1" })
	mustQuery(lagged, "SYSTEM START FETCHES events.writer_coverage")
	laggedGap := fmt.Sprintf("stream='%s' AND first_seq=%d AND last_seq=%d AND reason='%s'", newKey, unstored, unstored, reasonRecreated)
	waitFor("the unstored message's gap on both replicas", 60*time.Second, func() bool {
		for i := range r.replicas {
			if v, e := query(i, "SELECT count() FROM events.gaps FINAL WHERE "+laggedGap); e != nil || v != "1" {
				return false
			}
		}
		return true
	})
	caseLogf("lagging failover: the writer failed over to a replica whose rows had last_seen up to %d, below %d; gap %s %d..%d; duration %s", lagSeen, unstored, newKey, unstored, unstored, time.Since(caseStart))

	// The second replica stops fetching rows and coverage rows after its own row covers three
	// messages. The stream is then restored, keeping its id, to a snapshot before them, and new
	// messages reuse their sequences. The writer then fails over to the second replica, the first
	// gone for good, or a new writer starts on it with the first answering behind it. That replica's
	// own row names the same stream, and its coverage counts the stream before the restore: the new
	// messages at the reused sequences must be read back into it. In failover-held only three new
	// messages come, so the writer's own coverage equals that replica's and setup keeps it.
	ctx, cancel = context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for _, mode := range []string{"failover", "failover-held", "cold-start"} {
		caseStart = beginCase("lagging-across-restore-" + mode)
		restartCovered()
		snapshot, err := testnats.SnapshotStream(ctx, r.nc, streamName)
		if err != nil {
			t.Fatal(err)
		}
		base := lastSeq()
		for _, payload := range []string{"old-a", "old-b", "old-c"} {
			publishOn("notifications.legion.test.state", mode+"-"+payload)
		}
		through := restartCovered()
		waitFor("the second replica's own row covering the old messages", 30*time.Second, func() bool { return ownCovered(lagged) >= through })
		for _, table := range []string{"bus", "writer_coverage"} {
			mustQuery(lagged, "SYSTEM SYNC REPLICA events."+table)
			mustQuery(lagged, "SYSTEM STOP FETCHES events."+table)
		}
		kill(child)
		if err = js.DeleteStream(streamName); err != nil {
			t.Fatal(err)
		}
		if err = testnats.RestoreStream(ctx, r.nc, streamName, snapshot); err != nil {
			t.Fatal(err)
		}
		reused := "raw IN ('" + mode + "-new-a','" + mode + "-new-b','" + mode + "-new-c')"
		newPayloads := []string{"new-a", "new-b", "new-c", "new-d"}
		if mode == "failover-held" {
			newPayloads = newPayloads[:3]
		}
		for _, payload := range newPayloads {
			publishOn("notifications.legion.test.state", mode+"-"+payload)
		}
		child = startChild("writer")
		waitFor("the restored stream's new messages stored on the first replica", 60*time.Second, func() bool {
			return countWhere(0, reused) == "3" && settledAndPulling()
		})
		restartCovered()
		if covered := ownCovered(lagged); covered != base+3 || countWhere(lagged, reused) != "0" {
			t.Fatalf("lag control: the second replica's own row covers %d and it holds %s of the reused sequences' messages, want %d and 0", covered, countWhere(lagged, reused), base+3)
		}
		first, second := r.p.targetOf(0), r.p.targetOf(1)
		if strings.HasPrefix(mode, "failover") {
			r.p.retarget(0, unreachable)
			publishOn("notifications.legion.test.state", mode+"-after-failover")
		} else {
			kill(child)
			r.p.retarget(0, second)
			r.p.retarget(1, first)
			child = startChild("writer")
		}
		waitFor("the reused sequences' messages read back into the second replica", 60*time.Second, func() bool { return countWhere(lagged, reused) == "3" })
		restoreGap := r.gapCount(lagged, fmt.Sprintf("reason='%s' AND last_seq > %d", reasonRestored, base))
		caseLogf("lagging across a stream restore, %s: the second replica covered %d before the restore; new-a..new-c read back into it, restore gaps past %d: %s; duration %s", mode, base+3, base, restoreGap, time.Since(caseStart))
		kill(child)
		r.p.retarget(0, first)
		r.p.retarget(1, second)
		for _, table := range []string{"bus", "writer_coverage"} {
			mustQuery(lagged, "SYSTEM START FETCHES events."+table)
		}
		child = startChild("writer")
	}

	// Every message every case published once is one row, under one key.
	beginCase("exactly-once")
	if got := mustQuery(0, "SELECT count() = uniqExact(message_key) AND count() = uniqExact(subject, raw) FROM events.bus FINAL"); got != "1" {
		t.Fatalf("a message is stored under two keys: %s", mustQuery(0, "SELECT count(), uniqExact(message_key), uniqExact(subject, raw) FROM events.bus FINAL FORMAT TabSeparated"))
	}
	caseLogf("exactly once: rows, keys, messages = %s", mustQuery(0, "SELECT count(), uniqExact(message_key), uniqExact(subject, raw) FROM events.bus FINAL FORMAT TabSeparated"))

	// The writer deduplicates no insert: each table's key collapses a repeated row. The case writes a
	// coverage row of its own, which the running writer would take for the first replica's, so it
	// stops first.
	caseStart = beginCase("repeats")
	kill(child)
	repeat := writer{stream: checkpointKey("repeat"), clickhouse: clickhouse{urls: []string{r.replicas[0]}, user: "eventstore_writer", password: "writer", client: r.client}}
	if err := repeat.clickhouse.identifyAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	repeated := busRow{seq: 1, subject: "notifications.legion.test.repeat", at: time.Now(), raw: []byte("repeat")}
	for range 2 {
		if err := repeat.insertRows(context.Background(), []busRow{repeated}); err != nil {
			t.Fatal(err)
		}
		if err := repeat.writeGap(context.Background(), repeat.stream, 1, 2, reasonExpired); err != nil {
			t.Fatal(err)
		}
		if err := repeat.storeCoverage(context.Background(), 1, 2, repeated.at); err != nil {
			t.Fatal(err)
		}
	}
	collapsed := "SELECT (SELECT count() FROM events.bus %[1]s WHERE raw = 'repeat'), (SELECT count() FROM events.gaps %[1]s WHERE stream = 'ENVOY_NOTIFICATIONS@repeat'), (SELECT count() FROM events.writer_coverage %[1]s WHERE stream = 'ENVOY_NOTIFICATIONS@repeat') FORMAT TabSeparated"
	if got := mustQuery(0, fmt.Sprintf(collapsed, "FINAL")); got != "1\t1\t1" {
		t.Fatalf("bus, gaps and coverage rows read with FINAL after each was written twice: %q, want one each", got)
	}
	caseLogf("repeats: bus, gaps and coverage each written twice read as one row each; rows read without FINAL, which a merge may already have collapsed, %s; duration %s", mustQuery(0, fmt.Sprintf(collapsed, "")), time.Since(caseStart))

	// Two byte-identical inserts through the writer's own insert both land in a table that collapses
	// nothing, so no insert of the writer is deduplicated. The same two inserts with the server's
	// default settings land once, so the count of two comes from the writer's settings.
	caseStart = beginCase("deduplication-off")
	for _, table := range []string{"dedup_writer", "dedup_default"} {
		mustQuery(0, "CREATE TABLE events."+table+" (k String) ENGINE = ReplicatedMergeTree ORDER BY k")
	}
	for range 2 {
		if err := repeat.clickhouse.insert(context.Background(), "dedup_writer", []byte(`{"k":"identical"}`+"\n")); err != nil {
			t.Fatal(err)
		}
		mustQuery(0, `INSERT INTO events.dedup_default FORMAT JSONEachRow {"k":"identical"}`)
	}
	if got := mustQuery(0, "SELECT (SELECT count() FROM events.dedup_writer), (SELECT count() FROM events.dedup_default) FORMAT TabSeparated"); got != "2\t1" {
		t.Fatalf("rows after two identical inserts, through the writer's insert and with default settings: %q, want 2 and 1", got)
	}
	caseLogf("deduplication off: two identical inserts through the writer's insert stored 2 rows; with default settings 1; duration %s", time.Since(caseStart))
	caseLogf("acceptance duration: %s", time.Since(start))
}

// quotedPayloads lists the payloads publish gives messages from through from+count-1.
func quotedPayloads(from, count int) string {
	quoted := make([]string, count)
	for i := range quoted {
		quoted[i] = fmt.Sprintf("'message-%d'", from+i)
	}
	return strings.Join(quoted, ",")
}

// coverageSubject is the subject the coverage cases publish on.
const coverageSubject = "notifications.legion.test.state"

// run runs f as the subtest name, in a log file of its own, with the rig's helpers failing that
// subtest.
func (r *liveRig) run(name string, f func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t = t
		defer func() { r.t = parent }()
		started := r.beginCase(name)
		defer func() {
			outcome := "passed"
			if t.Failed() {
				outcome = "failed"
			}
			r.logf("%s %s in %s", name, outcome, time.Since(started))
		}()
		f()
	})
}

// fresh starts a coverage case from nothing: both replicas running, with empty tables, the
// writer's first address on the first replica and its second on the second, and a stream of its
// own named id. It then starts the writer, whose first start writes the first replica's own row.
func (r *liveRig) fresh(id string) {
	r.t.Helper()
	if r.writer != nil && r.writer.ProcessState == nil {
		r.kill(r.writer)
	}
	for i := range r.replicas {
		if _, err := r.query(i, "SELECT 1"); err != nil {
			r.startService(i)
		}
		for _, table := range liveTables {
			r.must(i, "DROP TABLE IF EXISTS events."+table+" SYNC")
		}
	}
	for i := range r.replicas {
		r.createTables(i)
		r.p.retarget(i, r.target(i))
	}
	r.p.set("")
	if err := r.js.DeleteStream(streamName); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
		r.t.Fatal(err)
	}
	r.addStream(id)
	r.writer = r.startChild("writer")
	r.waitFor("the writer's first own row", 30*time.Second, func() bool { _, _, found := r.row(0, liveServices[0]); return found })
}

// stopFetches stops replica i fetching tables until the case ends.
func (r *liveRig) stopFetches(i int, tables ...string) {
	r.t.Helper()
	for _, table := range tables {
		r.must(i, "SYSTEM STOP FETCHES events."+table)
		r.t.Cleanup(func() { _, _ = r.query(i, "SYSTEM START FETCHES events."+table) })
	}
}

// publishAll publishes each payload on the coverage subject and returns them by stream sequence.
func (r *liveRig) publishAll(payloads ...string) map[uint64]string {
	r.t.Helper()
	bySeq := map[uint64]string{}
	for _, payload := range payloads {
		bySeq[r.publishOn(coverageSubject, payload)] = payload
	}
	return bySeq
}

// stored waits until replica i holds every payload.
func (r *liveRig) stored(i int, payloads map[uint64]string) {
	r.t.Helper()
	quoted := make([]string, 0, len(payloads))
	for _, payload := range payloads {
		quoted = append(quoted, quote(payload))
	}
	r.waitFor(fmt.Sprintf("%d messages stored on the %s replica", len(payloads), liveServices[i]), 30*time.Second, func() bool {
		return r.countWhere(i, "raw IN ("+strings.Join(quoted, ",")+")") == strconv.Itoa(len(payloads))
	})
}

// cover starts the writer again once it acknowledged every message: the new one's first coverage
// check runs right after its setup and covers the stream on the first replica. peers: the check
// also brings the second replica's own row up, which its SYNCs there allow. Otherwise it waits
// until the check tried and a SYNC there failed, or until the writer wrote that row anyway, which
// the case then judges.
func (r *liveRig) cover(peers bool) uint64 {
	r.t.Helper()
	r.waitFor("the writer settled before its restart", 30*time.Second, r.settledAndPulling)
	mark := r.p.mark()
	r.kill(r.writer)
	r.writer = r.startChild("writer")
	through := r.lastSeq()
	r.waitFor(fmt.Sprintf("the first replica's own row covering %d", through), 30*time.Second, func() bool { covered, _ := r.own(0); return covered >= through })
	if peers {
		r.waitFor(fmt.Sprintf("the second replica's own row covering %d", through), 30*time.Second, func() bool { covered, _ := r.own(1); return covered >= through })
		return through
	}
	r.waitFor("the coverage check's SYNC on the second replica failing", 30*time.Second, func() bool {
		_, wrote := r.p.wroteFor(mark, liveServices[1])
		return wrote || r.p.syncs(mark, 1, "", false) > 0
	})
	return through
}

// move takes the writer from the first replica to the second and publishes marker: "failover"
// makes the first unreachable to the running writer, which moves at the marker's insert;
// "coldstart" starts a new writer whose first address reaches the second replica and whose second
// reaches the first.
func (r *liveRig) move(mode, marker string) {
	r.t.Helper()
	switch mode {
	case "failover":
		r.p.retarget(0, unreachable)
	case "coldstart":
		r.kill(r.writer)
		r.p.retarget(0, r.target(1))
		r.p.retarget(1, r.target(0))
		r.writer = r.startChild("writer")
	default:
		r.t.Fatalf("unknown move %q", mode)
	}
	r.publishOn(coverageSubject, marker)
}

// moved waits until the writer serves the second replica past its setup: marker is stored there,
// and the second's own row covers through, which setup's read-back writes at its end and a setup
// that keeps the row's coverage writes at once.
func (r *liveRig) moved(marker string, through uint64) {
	r.t.Helper()
	r.waitFor(fmt.Sprintf("%s stored on the second replica and its own row covering %d", marker, through), 60*time.Second, func() bool {
		covered, _ := r.own(1)
		return covered >= through && r.countWhere(1, "raw = "+quote(marker)) == "1"
	})
}

// TestReplicaCoverageAcceptance runs the per-replica coverage cases on the live stack, after
// TestReplicatedWriterAcceptance. Each case starts from empty tables and a stream of its own, so
// each runs alone (-run 'TestReplicaCoverageAcceptance/<case>'). The writer serves the first
// replica and then moves to the second, failing over ("failover") or as a new writer whose first
// address reaches the second ("coldstart").
func TestReplicaCoverageAcceptance(t *testing.T) {
	r := newLiveRig(t)
	start := time.Now()
	modes := []string{"failover", "coldstart"}

	// A replica whose bus lags its rows. Both replicas hold a-1, a-2 and their own rows covering 2.
	// The second replica then stops fetching events.bus ("bus"), or every table ("uniform", the
	// control). The first stores b-3..b-5 and covers them; with "bus" the second gets the first's row
	// covering 5 and still holds only a-1 and a-2. After the move the second must hold b-3..b-5 or a
	// gap over them: a row of another replica lends no coverage.
	busLag := func(lag, mode string) {
		t := r.t
		r.fresh("bus-lag-" + lag + "-" + mode)
		r.stored(0, r.publishAll("a-1", "a-2"))
		r.cover(true)
		if got := r.countWhere(1, "raw IN ('a-1','a-2')"); got != "2" {
			t.Fatalf("the second replica holds %s of a-1 and a-2 before it lags, want 2: the case judges nothing", got)
		}
		stopped, want := liveTables, uint64(2)
		if lag == "bus" {
			stopped, want = []string{"bus"}, 5
		}
		r.stopFetches(1, stopped...)
		late := r.publishAll("b-3", "b-4", "b-5")
		r.stored(0, late)
		r.cover(false)
		r.waitFor(fmt.Sprintf("the first replica's row covering %d on the second", want), 30*time.Second, func() bool { covered, _, _ := r.row(1, liveServices[0]); return covered == want })
		if peer, _, _ := r.row(1, liveServices[0]); peer != want || r.countWhere(1, "raw IN ('b-3','b-4','b-5')") != "0" {
			t.Fatalf("before the move the second replica holds the first's row covering %d and %s of b-3..b-5, want %d and 0: the case judges nothing; %s", peer, r.countWhere(1, "raw IN ('b-3','b-4','b-5')"), want, r.describe(1))
		}
		if own, _ := r.own(1); own != 2 {
			t.Fatalf("before the move the second replica's own row covers %d, want 2: the case judges nothing; %s", own, r.describe(1))
		}
		r.move(mode, "after-move")
		r.moved("after-move", 5)
		if silent := r.unaccounted(1, late); len(silent) > 0 {
			t.Fatalf("after the move the second replica holds neither %v nor a gap over them: coverage the first replica's row vouched for; %s", silent, r.describe(1))
		}
	}
	for _, mode := range modes {
		for _, lag := range []string{"bus", "uniform"} {
			r.run("bus-lag-"+lag+"-"+mode, func() { busLag(lag, mode) })
		}
	}

	// The same for events.gaps. Both replicas hold a-1, a-2 and their own rows covering 2. The second
	// stops fetching events.gaps ("gaps"), or every table ("uniform"). With the writer stopped, x-3
	// and x-4 leave the stream unread; the writer starts again, records the gap 3..4 on the first
	// replica and covers 4. After the move the second must hold a gap over 3 and 4 (spec R2).
	gapsLag := func(lag, mode string) {
		t := r.t
		r.fresh("gaps-lag-" + lag + "-" + mode)
		r.stored(0, r.publishAll("a-1", "a-2"))
		r.cover(true)
		stopped, want := liveTables, uint64(2)
		if lag == "gaps" {
			stopped, want = []string{"gaps"}, 4
		}
		r.stopFetches(1, stopped...)
		r.kill(r.writer)
		expired := r.publishAll("x-3", "x-4")
		if err := r.js.PurgeStream(streamName); err != nil {
			t.Fatal(err)
		}
		if first := r.streamInfo().State.FirstSeq; first != 5 {
			t.Fatalf("the purged stream's first sequence is %d, want 5", first)
		}
		mark := r.p.mark()
		r.writer = r.startChild("writer")
		r.waitFor("the gap 3..4 and the first replica's own row covering 4", 30*time.Second, func() bool {
			covered, _ := r.own(0)
			return covered >= 4 && r.gapCount(0, "first_seq = 3 AND last_seq = 4") == "1"
		})
		r.waitFor("the coverage check's SYNC on the second replica failing", 30*time.Second, func() bool {
			_, wrote := r.p.wroteFor(mark, liveServices[1])
			return wrote || r.p.syncs(mark, 1, "", false) > 0
		})
		r.waitFor(fmt.Sprintf("the first replica's row covering %d on the second", want), 30*time.Second, func() bool { covered, _, _ := r.row(1, liveServices[0]); return covered == want })
		if own, _ := r.own(1); own != 2 || r.gapCount(1, "first_seq <= 4 AND last_seq >= 3") != "0" {
			t.Fatalf("before the move the second replica's own row covers %d and it holds %s gaps over 3..4, want 2 and 0: the case judges nothing; %s", own, r.gapCount(1, "first_seq <= 4 AND last_seq >= 3"), r.describe(1))
		}
		r.move(mode, "after-move")
		r.moved("after-move", 4)
		if silent := r.unaccounted(1, expired); len(silent) > 0 {
			t.Fatalf("after the move %v left the stream unread and the second replica holds no gap over them; %s", silent, r.describe(1))
		}
		r.logf("gaps on the second replica after the move: %s", r.describe(1))
	}
	for _, mode := range modes {
		for _, lag := range []string{"gaps", "uniform"} {
			r.run("gaps-lag-"+lag+"-"+mode, func() { gapsLag(lag, mode) })
		}
	}

	// A same-id restore of the stream, with the second replica's own last_seen gone from the stream
	// before the move. The second stops fetching every table with its own row at 5 (old-5). The
	// stream is restored, keeping its id, to a snapshot at 2; new-3..new-6 reuse sequences 3..6 and
	// are covered on the first replica; then a purge moves the stream's first sequence past 6
	// ("purge"), as the 72-hour expiry does on a replica that lags that long. "kept" (the control)
	// purges nothing, so the anchor check reads old-5's sequence. After the move each of new-3..new-6
	// must be stored on the second replica or inside a gap row there.
	leftStream := func(head, mode string) {
		t := r.t
		r.fresh("left-stream-" + head + "-" + mode)
		r.stored(0, r.publishAll("old-1", "old-2"))
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		snapshot, err := testnats.SnapshotStream(ctx, r.nc, streamName)
		if err != nil {
			t.Fatal(err)
		}
		r.stored(0, r.publishAll("old-3", "old-4", "old-5"))
		r.cover(true)
		if got := r.countWhere(1, "raw LIKE 'old-%'"); got != "5" {
			t.Fatalf("the second replica holds %s of old-1..old-5 before it lags, want 5: the case judges nothing", got)
		}
		r.stopFetches(1, liveTables...)
		if err := r.js.DeleteStream(streamName); err != nil {
			t.Fatal(err)
		}
		if err := testnats.RestoreStream(ctx, r.nc, streamName, snapshot); err != nil {
			t.Fatal(err)
		}
		if last := r.lastSeq(); last != 2 {
			t.Fatalf("the restored stream's last sequence is %d, want 2", last)
		}
		reused := r.publishAll("new-3", "new-4", "new-5", "new-6")
		if !maps.Equal(reused, map[uint64]string{3: "new-3", 4: "new-4", 5: "new-5", 6: "new-6"}) {
			t.Fatalf("the new messages took sequences %v, want 3..6", reused)
		}
		r.stored(0, reused)
		r.cover(false)
		if head == "purge" {
			if err := r.js.PurgeStream(streamName); err != nil {
				t.Fatal(err)
			}
			if first := r.streamInfo().State.FirstSeq; first != 7 {
				t.Fatalf("the purged stream's first sequence is %d, want 7", first)
			}
		}
		peer, _, _ := r.row(1, liveServices[0])
		if own, _ := r.own(1); peer != 5 || own != 5 || r.countWhere(1, "raw LIKE 'new-%'") != "0" {
			t.Fatalf("before the move the second replica holds the first's row covering %d, its own covering %d and %s of new-3..new-6, want 5, 5 and 0: the case judges nothing; %s", peer, own, r.countWhere(1, "raw LIKE 'new-%'"), r.describe(1))
		}
		r.move(mode, "after-move")
		r.moved("after-move", 6)
		if silent := r.unaccounted(1, reused); len(silent) > 0 {
			t.Fatalf("after the move the second replica holds neither %v nor a gap over them; %s", silent, r.describe(1))
		}
		r.logf("the second replica after the move: %s", r.describe(1))
	}
	for _, mode := range modes {
		for _, head := range []string{"purge", "kept"} {
			r.run("left-stream-"+head+"-"+mode, func() { leftStream(head, mode) })
		}
	}

	// The second replica's row follows the proof. With its events.bus fetches stopped, its own row
	// does not advance across two coverage checks, whose SYNC of events.bus there fails; after START
	// FETCHES it advances within one.
	r.run("peer-row-follows-the-proof", func() {
		t := r.t
		r.fresh("peer-row")
		r.stored(0, r.publishAll("c-1", "c-2"))
		r.cover(true)
		r.stopFetches(1, "bus")
		r.stored(0, r.publishAll("c-3"))
		for check := 1; check <= 2; check++ {
			mark := r.p.mark()
			r.cover(false)
			if row, wrote := r.p.wroteFor(mark, liveServices[1]); wrote {
				t.Fatalf("coverage check %d wrote the second replica's row %+v while that replica fetched no events.bus part", check, row)
			}
			if failed := r.p.syncs(mark, 1, "bus", false); failed == 0 {
				t.Fatalf("coverage check %d sent no SYNC of events.bus to the second replica that failed: the case judges nothing", check)
			}
			if own, _ := r.own(1); own != 2 {
				t.Fatalf("after coverage check %d the second replica's own row covers %d, want 2: it holds no c-3; %s", check, own, r.describe(1))
			}
		}
		r.must(1, "SYSTEM START FETCHES events.bus")
		mark := r.p.mark()
		r.waitFor("the writer settled before its restart", 30*time.Second, r.settledAndPulling)
		r.kill(r.writer)
		r.writer = r.startChild("writer")
		r.waitFor("the second replica's own row covering 3", 30*time.Second, func() bool { own, _ := r.own(1); return own >= 3 })
		if checks := r.p.syncs(mark, 1, "bus", true) + r.p.syncs(mark, 1, "bus", false); checks != 1 {
			t.Fatalf("the second replica's own row advanced after %d SYNCs of events.bus there, want within one coverage check", checks)
		}
	})

	// A cloned replica. The second replica's own row covers P1 and records its bus block bound.
	// The second stops; the first stores more and merges every part, so no part name the second
	// holds is left on it; Keeper marks the second lost, as the cleanup thread does. The first is
	// stopped before the second starts: the clone then detaches P1's parts and cannot fetch their
	// covering part, a window that on an unhindered stack closes within one fetch. The writer then
	// moves onto the second, which must hold P1 or a gap over it.
	r.run("cloned-replica", func() {
		t := r.t
		r.fresh("cloned-replica")
		var labels []string
		for i := 1; i <= 20; i++ {
			labels = append(labels, fmt.Sprintf("p1-%d", i))
		}
		p1 := r.publishAll(labels...)
		r.stored(0, p1)
		through := r.cover(true)
		r.stored(1, p1)
		busBound, err := strconv.ParseUint(r.must(1, "SELECT bus_block FROM events.writer_coverage FINAL WHERE stream = "+quote(r.streamKey())+" AND replica = 'second'"), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		r.compose("stop", "second")
		r.p.retarget(1, unreachable)
		r.stored(0, r.publishAll("q-1", "q-2", "q-3", "q-4", "q-5"))
		r.waitFor("the writer settled", 30*time.Second, r.settledAndPulling)
		floor := r.lastSeq()
		r.must(0, "OPTIMIZE TABLE events.bus FINAL")
		r.keeper("set '/event-store/events/bus/replicas/second/is_lost' '1'")
		r.compose("stop", "first")
		r.startService(1)
		pending := fmt.Sprintf("SELECT count() FROM system.replication_queue WHERE database = 'events' AND table = 'bus' AND type IN ('GET_PART', 'ATTACH_PART') AND toUInt64(splitByChar('_', new_part_name)[2]) < %d", busBound)
		r.waitFor("the second replica cloned: P1's parts detached and their covering part queued", 60*time.Second, func() bool {
			return r.countWhere(1, "raw LIKE 'p1-%'") == "0" && r.must(1, pending) != "0"
		})
		if own, _ := r.own(1); own != through {
			t.Fatalf("before the move the cloned replica's own row covers %d, want %d (P1): the case judges nothing; %s", own, through, r.describe(1))
		}
		r.p.retarget(1, r.target(1))
		r.publishOn(coverageSubject, "after-move")
		r.moved("after-move", floor)
		if silent := r.unaccounted(1, p1); len(silent) > 0 {
			t.Fatalf("after the move onto the cloned replica it holds neither %v nor a gap over them; %s", silent, r.describe(1))
		}
	})

	// Within one table, a later part reaches the second replica first. Its next replication queue
	// entry fails (replicated_queue_fail_next_entry) and stays failing; the proxy holds P1's bus
	// insert until the second holds every other part, so that entry is P1's fetch. P2 then reaches
	// the second, and the first replica's row covering P2 too. After the move the second must hold
	// P1. The case waits for the running writer's own coverage check, at most a minute after the
	// one cover ran: a restarted writer would read P1 back into the first replica as a new part,
	// which the second would fetch.
	r.run("within-table-order", func() {
		t := r.t
		r.fresh("within-table-order")
		r.stored(0, r.publishAll("o-1", "o-2"))
		r.cover(true)
		for i := range r.replicas {
			for _, table := range liveTables {
				r.must(i, "SYSTEM STOP MERGES events."+table)
			}
		}
		t.Cleanup(func() { _, _ = r.query(1, "SYSTEM DISABLE FAILPOINT replicated_queue_fail_next_entry") })
		boundary := r.p.set("hold")
		p1 := r.publishAll("p1-3")
		r.waitSignal(boundary)
		for _, table := range liveTables {
			r.must(1, "SYSTEM SYNC REPLICA events."+table+" LIGHTWEIGHT")
		}
		r.must(1, "SYSTEM ENABLE FAILPOINT replicated_queue_fail_next_entry")
		r.p.set("")
		r.waitFor("P1 stored on the first replica and its fetch failing on the second", 30*time.Second, func() bool {
			return r.countWhere(0, "raw = 'p1-3'") == "1" && r.must(1, "SELECT count() FROM system.replication_queue WHERE database = 'events' AND table = 'bus' AND type = 'GET_PART' AND num_tries > 0 AND last_exception LIKE '%Injecting fault%'") != "0"
		})
		p2 := r.publishAll("p2-4")
		r.stored(0, p2)
		r.stored(1, p2)
		mark := r.p.mark()
		r.waitFor("the running writer's coverage check covering 4 on the first replica, whose SYNC on the second fails", 75*time.Second, func() bool {
			covered, _ := r.own(0)
			return covered >= 4 && r.p.syncs(mark, 1, "bus", false) > 0
		})
		r.waitFor("the first replica's row covering 4 on the second", 30*time.Second, func() bool { covered, _, _ := r.row(1, liveServices[0]); return covered == 4 })
		if own, _ := r.own(1); own != 2 || r.countWhere(1, "raw = 'p1-3'") != "0" {
			t.Fatalf("before the move the second replica's own row covers %d and it holds %s of P1, want 2 and 0: the case judges nothing; %s", own, r.countWhere(1, "raw = 'p1-3'"), r.describe(1))
		}
		r.move("failover", "after-move")
		r.moved("after-move", 4)
		both := maps.Clone(p1)
		maps.Copy(both, p2)
		if silent := r.unaccounted(1, both); len(silent) > 0 {
			t.Fatalf("after the move the second replica holds neither %v nor a gap over them; %s", silent, r.describe(1))
		}
	})
	r.logf("coverage acceptance duration: %s", time.Since(start))
}
