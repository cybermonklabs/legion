//go:build eventstorelive

package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// acceptanceProxy stands in front of both replicas with one fault mode: it refuses bus inserts,
// holds one before forwarding it, or holds the answer of one ClickHouse took.
type acceptanceProxy struct {
	mu      sync.Mutex
	targets [2]*url.URL
	mode    string
	reached chan struct{}
	release chan struct{}
	last    int
	served  [2]int
}

func (p *acceptanceProxy) set(mode string) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.release != nil {
		close(p.release)
	}
	p.mode = mode
	p.reached = make(chan struct{}, 1)
	p.release = make(chan struct{})
	return p.reached
}

func (p *acceptanceProxy) retarget(replica int, target *url.URL) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.targets[replica] = target
}

func (p *acceptanceProxy) targetOf(replica int) *url.URL {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.targets[replica]
}

// lastReplica is the replica the writer sent its latest insert to: the one it writes. Setup also
// reads the other replica's checkpoint.
func (p *acceptanceProxy) lastReplica() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last
}

// servedBy is how many requests the writer has sent to replica.
func (p *acceptanceProxy) servedBy(replica int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.served[replica]
}

func (p *acceptanceProxy) replica(index int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.serve(index, w, r) })
}

// caseOutput copies the writer processes' output to the test's own and to the file of the case
// that runs, so a process that outlives its case logs into the next one. Write never fails, so no
// process blocks on a full pipe.
type caseOutput struct {
	mu   sync.Mutex
	file *os.File
}

func (o *caseOutput) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, _ = os.Stdout.Write(data)
	if o.file != nil {
		_, _ = o.file.Write(data)
	}
	return len(data), nil
}

// begin makes path the current case's file. The file must not exist: no run writes over a log.
func (o *caseOutput) begin(path string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.file != nil {
		_ = o.file.Close()
	}
	o.file = file
	return nil
}

// note writes line to the current case's file alone.
func (o *caseOutput) note(line string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.file != nil {
		_, _ = fmt.Fprintln(o.file, line)
	}
}

func (o *caseOutput) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.file != nil {
		_ = o.file.Close()
		o.file = nil
	}
}

func (p *acceptanceProxy) serve(index int, w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("query")
	isBus := strings.HasPrefix(query, "INSERT INTO events.bus ")
	p.mu.Lock()
	mode, ch, release, endpoint := p.mode, p.reached, p.release, *p.targets[index]
	if strings.HasPrefix(query, "INSERT ") {
		p.last = index
	}
	p.served[index]++
	p.mu.Unlock()
	if mode == "refuse-bus" && isBus {
		http.Error(w, "insert refused", http.StatusServiceUnavailable)
		return
	}
	if (mode == "before" || mode == "before-refuse") && isBus {
		select {
		case ch <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
		if mode == "before-refuse" {
			http.Error(w, "held insert refused", http.StatusServiceUnavailable)
		}
		return
	}
	endpoint.RawQuery = r.URL.RawQuery
	req, err := http.NewRequestWithContext(r.Context(), r.Method, endpoint.String(), r.Body)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	req.Header = r.Header.Clone()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	if mode == "after" && isBus && resp.StatusCode == http.StatusOK {
		select {
		case ch <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
		return
	}
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func TestReplicatedWriterAcceptance(t *testing.T) {
	first, second := os.Getenv("EVENTSTORE_FIRST_URL"), os.Getenv("EVENTSTORE_SECOND_URL")
	project := os.Getenv("EVENTSTORE_COMPOSE_PROJECT")
	if first == "" || second == "" || project == "" {
		t.Fatal("EVENTSTORE_FIRST_URL, EVENTSTORE_SECOND_URL and EVENTSTORE_COMPOSE_PROJECT are required")
	}
	start := time.Now()
	replicas := [2]string{first, second}
	services := [2]string{"first", "second"}
	client := &http.Client{Timeout: 30 * time.Second}
	query := func(endpoint, sql string) (string, error) {
		c := clickhouse{urls: []string{endpoint}, user: "test", password: "test", client: client}
		b, err := c.query(context.Background(), sql)
		return strings.TrimSpace(string(b)), err
	}
	mustQuery := func(endpoint, sql string) string {
		t.Helper()
		value, err := query(endpoint, sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return value
	}
	onBoth := func(sql string) {
		t.Helper()
		for _, endpoint := range replicas {
			mustQuery(endpoint, sql)
		}
	}
	schema, err := os.ReadFile("testdata/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	createTables := func(endpoint string) {
		t.Helper()
		for _, sql := range strings.Split(string(schema), ";") {
			if strings.TrimSpace(sql) != "" {
				mustQuery(endpoint, sql)
			}
		}
	}
	for _, endpoint := range replicas {
		mustQuery(endpoint, "CREATE DATABASE IF NOT EXISTS events")
		createTables(endpoint)
		mustQuery(endpoint, "CREATE USER IF NOT EXISTS eventstore_writer IDENTIFIED BY 'writer'")
		mustQuery(endpoint, "GRANT SELECT, INSERT ON events.* TO eventstore_writer")
	}

	// The writer connects as a user holding exactly the event-store grant; the test administers
	// the stream as the server's admin.
	seed, public := testnats.User(t)
	grant := natsgrant.EventStore()
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	nc := testnats.Connect(t, server.AdminURL)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "original"}}); err != nil {
		t.Fatal(err)
	}

	p := &acceptanceProxy{}
	var fronts [2]*httptest.Server
	for i, endpoint := range replicas {
		target, err := url.Parse(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		p.retarget(i, target)
		fronts[i] = httptest.NewServer(p.replica(i))
		t.Cleanup(fronts[i].Close)
	}
	t.Cleanup(func() { p.set("") })
	// Each case keeps one log file in the run's directory, with the writer processes' output while it
	// runs and its outcome. run-live.sh makes the directory; a run without it makes one here, kept
	// after the test ends.
	logDir := os.Getenv("EVENTSTORE_LOG_DIR")
	if logDir == "" {
		made, err := os.MkdirTemp("", "event-store-acceptance-")
		if err != nil {
			t.Fatal(err)
		}
		logDir = made
	}
	t.Logf("event-store acceptance logs: %s", logDir)
	output := &caseOutput{}
	t.Cleanup(output.close)
	cases := 0
	beginCase := func(name string) time.Time {
		t.Helper()
		cases++
		if err := output.begin(filepath.Join(logDir, fmt.Sprintf("%02d-%s.log", cases, name))); err != nil {
			t.Fatal(err)
		}
		return time.Now()
	}
	caseLogf := func(format string, args ...any) {
		t.Helper()
		line := fmt.Sprintf(format, args...)
		t.Log(line)
		output.note(line)
	}
	var children []*exec.Cmd
	startChild := func(mode string) *exec.Cmd {
		t.Helper()
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		pattern := "^TestEventStoreProcess$"
		if mode == "mutant" {
			pattern = "^TestEventStoreMutant$"
		}
		cmd := exec.Command(exe, "-test.run="+pattern, "-test.v")
		cmd.Env = append(os.Environ(), "EVENTSTORE_CHILD="+mode, "NATS_URLS="+server.URL(), "EVENTSTORE_NKEY_SEED="+seed,
			"CLICKHOUSE_URLS="+fronts[0].URL+","+fronts[1].URL, "CLICKHOUSE_USER=eventstore_writer", "CLICKHOUSE_PASSWORD=writer")
		cmd.Stdout, cmd.Stderr = output, output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		children = append(children, cmd)
		return cmd
	}
	kill := func(cmd *exec.Cmd) {
		t.Helper()
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
	}
	t.Cleanup(func() {
		for _, cmd := range children {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}
	})
	waitFor := func(what string, within time.Duration, f func() bool) {
		t.Helper()
		deadline := time.Now().Add(within)
		for time.Now().Before(deadline) {
			if f() {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", what)
	}
	waitSignal := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(45 * time.Second):
			t.Fatal("writer did not reach the insert boundary")
		}
	}
	publishOn := func(subject, payload string) {
		t.Helper()
		if _, err := js.Publish(subject, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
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
	lastSeq := func() uint64 {
		t.Helper()
		info, err := js.StreamInfo(streamName)
		if err != nil {
			t.Fatal(err)
		}
		return info.State.LastSeq
	}
	settledAndPulling := func() bool {
		v, e := js.ConsumerInfo(streamName, natsgrant.EventStoreDurable)
		return e == nil && v.NumPending == 0 && v.NumAckPending == 0 && v.NumWaiting > 0
	}
	checkpoint := func(endpoint, column string) uint64 {
		value, err := query(endpoint, "SELECT "+column+" FROM events.writer_checkpoint FINAL ORDER BY at DESC LIMIT 1")
		if err != nil || value == "" {
			return 0
		}
		n, _ := strconv.ParseUint(value, 10, 64)
		return n
	}
	countWhere := func(endpoint, where string) string {
		t.Helper()
		return mustQuery(endpoint, "SELECT count() FROM events.bus FINAL WHERE "+where)
	}
	gapCountOn := func(endpoint, where string) string {
		t.Helper()
		return mustQuery(endpoint, "SELECT count() FROM events.gaps FINAL WHERE "+where)
	}
	gapCount := func(where string) string {
		t.Helper()
		return gapCountOn(replicas[0], where)
	}

	// The acknowledge-before-insert mutant loses the message the kill interrupts.
	caseStart := beginCase("mutant-control")
	p.set("")
	child := startChild("writer")
	waitFor("durable consumer", 30*time.Second, func() bool { _, err := js.ConsumerInfo(streamName, natsgrant.EventStoreDurable); return err == nil })
	kill(child)
	boundary := p.set("before")
	mutant := startChild("mutant")
	publishOn("notifications.legion.test.state", "mutant-control")
	waitSignal(boundary)
	kill(mutant)
	p.set("")
	child = startChild("writer")
	waitFor("restarted writer pulling after the mutant's acknowledgement", 30*time.Second, settledAndPulling)
	if got := countWhere(replicas[0], "raw = 'mutant-control'"); got != "0" {
		t.Fatalf("mutant control unexpectedly kept the acknowledged message: %s", got)
	}
	caseLogf("mutant control: one message published, zero stored; duration %s", time.Since(caseStart))
	kill(child)

	// Kill once after a batch is received and before its insert, once after the insert and before
	// the acknowledgement.
	caseStart = beginCase("kills")
	boundary = p.set("before")
	child = startChild("writer")
	publish(0, 1)
	waitSignal(boundary)
	kill(child)
	boundary = p.set("after")
	child = startChild("writer")
	publish(1, 999)
	waitSignal(boundary)
	if got := mustQuery(replicas[0], "SELECT count() FROM events.bus FINAL"); got == "0" {
		t.Fatal("the insert did not reach ClickHouse before the second kill")
	}
	kill(child)
	p.set("")
	child = startChild("writer")
	stored := func() string {
		return mustQuery(replicas[0], "SELECT count(), uniqExact(message_key), uniqExact(stream_seq), min(stream_seq), max(stream_seq) FROM events.bus FINAL FORMAT TabSeparated")
	}
	waitFor("1000 messages stored once", 90*time.Second, func() bool { return stored() == "1000\t1000\t1000\t2\t1001" })
	caseLogf("after two kills: count, keys, sequences, first, last = %s; rows read without FINAL %s; duration %s", stored(), mustQuery(replicas[0], "SELECT count() FROM events.bus"), time.Since(caseStart))
	if got := mustQuery(replicas[0], "SELECT countIf(subject='notifications.legion.test.state'),countIf(subject='notifications.legion.test.worker'),countIf(subject='notifications.legion.wake'),countIf(subject='notifications.dispatch.test'),countIf(subject='notifications.github.test') FROM events.bus FINAL FORMAT TabSeparated"); got != "200\t200\t200\t200\t200" {
		t.Fatalf("Legion state, worker and wake, Dispatch and GitHub counts = %q, want 200 each", got)
	}
	lag, err := strconv.ParseInt(mustQuery(replicas[0], "SELECT max(dateDiff('millisecond',published_at,written_at)) FROM events.bus FINAL"), 10, 64)
	if err != nil || lag >= 60000 {
		t.Fatalf("maximum capture delay = %d ms (%v), want under 60000 ms", lag, err)
	}
	caseLogf("maximum capture delay: %d ms", lag)
	row := strings.Split(mustQuery(replicas[0], "SELECT message_key, subject, toString(toUnixTimestamp64Nano(published_at)), hex(raw) FROM events.bus FINAL WHERE stream_seq=6 FORMAT TabSeparated"), "\t")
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
	waitFor("the hand-off stored", 30*time.Second, func() bool { return countWhere(replicas[0], "raw = 'legion-hand-off'") == "1" })
	if got := countWhere(replicas[0], "raw IN ('excluded-agent-message','excluded-role-message')"); got != "0" {
		t.Fatalf("direct messages were stored: %s", got)
	}
	caseLogf("capture: hand-off stored, agent and role messages not stored; duration %s", time.Since(caseStart))

	// A caught-up writer writes no gap when only messages it does not capture expire.
	caseStart = beginCase("uncaptured-expiry")
	for i := range 20 {
		publishOn("notifications.agent.ses_1", fmt.Sprintf("uncaptured-%d", i))
	}
	uncaptured := lastSeq()
	waitFor("coverage through the uncaptured messages", 75*time.Second, func() bool { return checkpoint(replicas[0], "covered_through") >= uncaptured })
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
	waitFor("coverage through the next captured message", 75*time.Second, func() bool { return checkpoint(replicas[0], "covered_through") >= marker })
	if got := gapCount("1"); got != "0" {
		t.Fatalf("gaps after only covered and uncaptured messages expired: %s", got)
	}
	caseLogf("uncaptured expiry: 20 uncaptured messages covered through %d and expired, no gap; duration %s", uncaptured, time.Since(caseStart))

	// ClickHouse refuses inserts while 100 messages expire unread.
	caseStart = beginCase("expiry")
	onBoth("REVOKE INSERT ON events.* FROM eventstore_writer")
	refused := clickhouse{urls: []string{replicas[0]}, user: "eventstore_writer", password: "writer", client: client}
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
		v, e := query(replicas[0], "SELECT count() FROM events.gaps FINAL WHERE "+expiryGap)
		return e == nil && v == "1"
	})
	if got := gapCount("1"); got != "1" {
		t.Fatalf("expected one potential gap, got %s", got)
	}
	waitFor("writer pulling after the outage", 60*time.Second, settledAndPulling)
	caseLogf("expiry: gap %s; duration %s", mustQuery(replicas[0], "SELECT first_seq, last_seq, reason FROM events.gaps FINAL FORMAT TabSeparated"), time.Since(caseStart))

	// The replica the writer writes to goes down: it fails over to the other and loses nothing.
	compose := func(action, service string) {
		t.Helper()
		out, err := exec.Command("docker", "compose", "-p", project, "-f", "testdata/compose.yaml", action, service).CombinedOutput()
		if err != nil {
			t.Fatalf("compose %s %s: %v: %s", action, service, err, out)
		}
	}
	caseStart = beginCase("failover")
	down := p.lastReplica()
	up := 1 - down
	before, err := strconv.Atoi(mustQuery(replicas[up], "SELECT count() FROM events.bus FINAL"))
	if err != nil {
		t.Fatal(err)
	}
	compose("stop", services[down])
	publish(1100, 100)
	waitFor("100 rows on the surviving replica", 60*time.Second, func() bool {
		v, e := query(replicas[up], "SELECT count() FROM events.bus FINAL")
		return e == nil && v == strconv.Itoa(before+100)
	})
	compose("start", services[down])
	port, err := exec.Command("docker", "compose", "-p", project, "-f", "testdata/compose.yaml", "port", services[down], "8123").CombinedOutput()
	if err != nil {
		t.Fatalf("read restarted replica port: %v: %s", err, port)
	}
	replicas[down] = "http://" + strings.TrimSpace(string(port))
	restarted, err := url.Parse(replicas[down])
	if err != nil {
		t.Fatal(err)
	}
	p.retarget(down, restarted)
	waitFor("restarted replica", 90*time.Second, func() bool { _, e := query(replicas[down], "SELECT 1"); return e == nil })
	mustQuery(replicas[down], "SYSTEM SYNC REPLICA events.bus")
	want := fmt.Sprintf("%d\t%d", before+100, before+100)
	if got := mustQuery(replicas[down], "SELECT count(), uniqExact(message_key) FROM events.bus FINAL FORMAT TabSeparated"); got != want {
		t.Fatalf("restarted replica holds %s, want %s", got, want)
	}
	if got := countWhere(replicas[down], "raw IN ("+quotedPayloads(1100, 100)+")"); got != "100" {
		t.Fatalf("new rows on the restarted replica: %s", got)
	}
	caseLogf("failover: the writer's replica %s stopped; the %s replica stored the 100 messages and the restarted one holds %d rows; duration %s", services[down], services[up], before+100, time.Since(caseStart))

	// The durable is deleted under the running writer.
	caseStart = beginCase("deleted-durable")
	if err := js.DeleteConsumer(streamName, natsgrant.EventStoreDurable); err != nil {
		t.Fatal(err)
	}
	publishOn("notifications.legion.test.state", "after-durable-delete")
	waitFor("the message after the durable's delete stored", 30*time.Second, func() bool {
		v, e := query(replicas[0], "SELECT count() FROM events.bus FINAL WHERE raw = 'after-durable-delete'")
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
		v, e := query(replicas[0], "SELECT count() FROM events.bus FINAL WHERE JSONExtractString(raw, 'event_id') = 'evt-rename-copy'")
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
		waitFor("coverage through the stream", 30*time.Second, func() bool { return checkpoint(replicas[0], "covered_through") >= through })
		return through
	}

	// ClickHouse is restored from a backup behind the durable's acknowledgement floor.
	caseStart = beginCase("restored-behind-durable")
	restartCovered()
	tables := []string{"bus", "gaps", "writer_checkpoint"}
	for _, table := range tables {
		mustQuery(replicas[0], "SYSTEM SYNC REPLICA events."+table)
	}
	mustQuery(replicas[0], "BACKUP TABLE events.bus, TABLE events.gaps, TABLE events.writer_checkpoint TO Disk('backups', 'behind-the-durable')")
	covered := checkpoint(replicas[0], "covered_through")
	publishOn("notifications.legion.test.state", "lost-a")
	publishOn("notifications.dispatch.test", "lost-b")
	publishOn("notifications.github.test", "kept-c")
	publishOn("notifications.legion.test.worker", "kept-d")
	waitFor("the four messages stored and acknowledged", 30*time.Second, func() bool {
		return countWhere(replicas[0], "raw IN ('lost-a','lost-b','kept-c','kept-d')") == "4" && settledAndPulling()
	})
	if err := js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: lastSeq() - 1}); err != nil {
		t.Fatal(err)
	}
	kill(child)
	for _, endpoint := range replicas {
		for _, table := range tables {
			mustQuery(endpoint, "DROP TABLE IF EXISTS events."+table+" SYNC")
		}
	}
	mustQuery(replicas[0], "RESTORE TABLE events.bus, TABLE events.gaps, TABLE events.writer_checkpoint FROM Disk('backups', 'behind-the-durable')")
	createTables(replicas[1])
	for _, table := range tables {
		mustQuery(replicas[1], "SYSTEM SYNC REPLICA events."+table)
	}
	if got := countWhere(replicas[0], "raw IN ('lost-a','lost-b','kept-c','kept-d')"); got != "0" {
		t.Fatalf("restore control: the restored store holds %s of the four messages", got)
	}
	child = startChild("writer")
	waitFor("the retained messages read back", 60*time.Second, func() bool { return countWhere(replicas[0], "raw IN ('kept-c','kept-d')") == "2" })
	if got := countWhere(replicas[0], "raw IN ('lost-a','lost-b')"); got != "0" {
		t.Fatalf("purged messages stored: %s", got)
	}
	readBackGap := fmt.Sprintf("first_seq=%d AND last_seq=%d AND reason='%s'", covered+1, covered+2, reasonExpired)
	waitFor("the gap for the purged sequences", 30*time.Second, func() bool {
		v, e := query(replicas[0], "SELECT count() FROM events.gaps FINAL WHERE "+readBackGap)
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
	for _, table := range tables {
		mustQuery(replicas[0], "SYSTEM SYNC REPLICA events."+table)
	}
	mustQuery(replicas[0], "BACKUP TABLE events.bus, TABLE events.gaps, TABLE events.writer_checkpoint TO Disk('backups', 'under-the-running-writer')")
	covered = checkpoint(replicas[0], "covered_through")
	publishOn("notifications.legion.test.state", "late-e")
	publishOn("notifications.dispatch.test", "late-f")
	waitFor("the late messages stored, acknowledged and seen", 30*time.Second, func() bool {
		return countWhere(replicas[0], "raw IN ('late-e','late-f')") == "2" && settledAndPulling() && checkpoint(replicas[0], "last_seen") >= covered+2
	})
	for _, endpoint := range replicas {
		for _, table := range tables {
			mustQuery(endpoint, "DROP TABLE IF EXISTS events."+table+" SYNC")
		}
	}
	mustQuery(replicas[0], "RESTORE TABLE events.bus, TABLE events.gaps, TABLE events.writer_checkpoint FROM Disk('backups', 'under-the-running-writer')")
	createTables(replicas[1])
	for _, table := range tables {
		mustQuery(replicas[1], "SYSTEM SYNC REPLICA events."+table)
	}
	if got := countWhere(replicas[0], "raw IN ('late-e','late-f')"); got != "0" {
		t.Fatalf("restore control: the restored store holds %s of the late messages", got)
	}
	publishOn("notifications.github.test", "after-live-restore")
	waitFor("the late messages read back under the running writer", 60*time.Second, func() bool {
		return countWhere(replicas[0], "raw IN ('late-e','late-f','after-live-restore')") == "3"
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
	boundary = p.set("after")
	child = startChild("writer")
	waitSignal(boundary)
	if got := countWhere(replicas[0], held); got != "3" {
		t.Fatalf("held batch: %s rows stored before the rollback, want 3", got)
	}
	kill(child)
	mustQuery(replicas[0], "ALTER TABLE events.bus DELETE WHERE "+held+" SETTINGS mutations_sync = 2")
	if got := countWhere(replicas[0], held); got != "0" {
		t.Fatalf("rollback control: %s held rows left", got)
	}
	p.set("")
	child = startChild("writer")
	waitFor("the redelivered batch stored again", 60*time.Second, func() bool { return countWhere(replicas[0], held) == "3" })
	caseLogf("held batch rolled back: the three redelivered messages stored once; duration %s", time.Since(caseStart))

	// The stream is deleted and created again under a new id while a message is seen but unstored.
	caseStart = beginCase("recreation")
	oldKey := checkpointKey("original")
	covered = restartCovered()
	p.set("refuse-bus")
	publishOn("notifications.legion.test.state", "unread-before-recreation")
	unread := lastSeq()
	waitFor("the unread message seen", 30*time.Second, func() bool { return checkpoint(replicas[0], "last_seen") == unread })
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	if _, err = js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "replacement"}}); err != nil {
		t.Fatal(err)
	}
	p.set("")
	publishOn("notifications.legion.test.state", "replacement-1")
	publishOn("notifications.legion.test.state", "replacement-2")
	waitFor("the replacement stream captured", 60*time.Second, func() bool { return countWhere(replicas[0], "raw IN ('replacement-1','replacement-2')") == "2" })
	if got := gapCount(fmt.Sprintf("stream='%s' AND first_seq=%d AND last_seq=%d AND reason='%s'", oldKey, unread, unread, reasonRecreated)); got != "1" {
		t.Fatalf("recreation gap count: %s", got)
	}
	caseLogf("recreation: gap %s %d..%d; duration %s", oldKey, unread, unread, time.Since(caseStart))

	// The stream is restored from a snapshot after messages were seen whose insert ClickHouse
	// refused, and new messages pass the old last_seen before the writer starts again.
	caseStart = beginCase("stream-restore")
	newKey := checkpointKey("replacement")
	publishOn("notifications.legion.test.state", "original-3")
	waitFor("original-3 stored", 30*time.Second, func() bool { return countWhere(replicas[0], "raw = 'original-3'") == "1" && settledAndPulling() })
	kill(child)
	child = startChild("writer")
	waitFor("coverage through original-3", 30*time.Second, func() bool { return checkpoint(replicas[0], "covered_through") >= 3 })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	snapshot, err := testnats.SnapshotStream(ctx, nc, streamName)
	if err != nil {
		t.Fatal(err)
	}
	onBoth("REVOKE INSERT ON events.bus FROM eventstore_writer")
	publishOn("notifications.legion.test.state", "unstored-4")
	publishOn("notifications.legion.test.state", "unstored-5")
	waitFor("the unstored messages seen", 30*time.Second, func() bool { return checkpoint(replicas[0], "last_seen") == 5 })
	kill(child)
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	if err = testnats.RestoreStream(ctx, nc, streamName, snapshot); err != nil {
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
	waitFor("the new messages stored", 60*time.Second, func() bool { return countWhere(replicas[0], "raw IN ('new-4','new-5','new-6')") == "3" })
	if got := mustQuery(replicas[0], "SELECT countIf(raw='replacement-1'), countIf(raw='replacement-2'), countIf(raw='original-3'), countIf(raw IN ('unstored-4','unstored-5')) FROM events.bus FINAL FORMAT TabSeparated"); got != "1\t1\t1\t0" {
		t.Fatalf("restored and unstored messages: %q, want 1 1 1 0", got)
	}
	if got := gapCount(fmt.Sprintf("stream='%s' AND first_seq=4 AND last_seq=5 AND reason='%s'", newKey, reasonRestored)); got != "1" {
		t.Fatalf("restore gap count: %s", got)
	}
	caseLogf("stream restore: replayed messages once, new-4..6 stored once, gap %s 4..5 for the unstored messages; duration %s", newKey, time.Since(caseStart))

	// The writer writes its checkpoint past a message to the first replica, whose insert of it then
	// fails, and fails over to the second, which fetches no checkpoint from the first: it lags at the
	// checkpoint before that message, as a replica behind on replication does. The stream is
	// recreated while setup cannot read it. The message, seen and never stored, needs a gap row.
	caseStart = beginCase("lagging-failover")
	restartCovered()
	lagged := replicas[1]
	mustQuery(lagged, "SYSTEM SYNC REPLICA events.writer_checkpoint")
	t.Cleanup(func() { _, _ = query(lagged, "SYSTEM START FETCHES events.writer_checkpoint") })
	mustQuery(lagged, "SYSTEM STOP FETCHES events.writer_checkpoint")
	boundary = p.set("before-refuse")
	publishOn("notifications.legion.test.state", "unstored-before-failover")
	unstored := lastSeq()
	waitSignal(boundary)
	waitFor("the unstored message seen on the first replica", 30*time.Second, func() bool { return checkpoint(replicas[0], "last_seen") == unstored })
	lagSeen := checkpoint(lagged, "last_seen")
	if lagSeen >= unstored {
		t.Fatalf("lag control: the second replica's checkpoint has last_seen %d, not behind %d", lagSeen, unstored)
	}
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	servedBefore := p.servedBy(1)
	p.set("")
	waitFor("the writer's failover to the second replica", 30*time.Second, func() bool { return p.servedBy(1) > servedBefore })
	if _, err = js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "lagging-replacement"}}); err != nil {
		t.Fatal(err)
	}
	publishOn("notifications.legion.test.state", "after-lagging-failover")
	waitFor("the recreated stream captured on the second replica", 60*time.Second, func() bool { return countWhere(lagged, "raw = 'after-lagging-failover'") == "1" })
	mustQuery(lagged, "SYSTEM START FETCHES events.writer_checkpoint")
	laggedGap := fmt.Sprintf("stream='%s' AND first_seq=%d AND last_seq=%d AND reason='%s'", newKey, unstored, unstored, reasonRecreated)
	waitFor("the unstored message's gap on both replicas", 60*time.Second, func() bool {
		for _, endpoint := range replicas {
			if v, e := query(endpoint, "SELECT count() FROM events.gaps FINAL WHERE "+laggedGap); e != nil || v != "1" {
				return false
			}
		}
		return true
	})
	caseLogf("lagging failover: the writer failed over to a replica whose checkpoint had last_seen %d, below %d; gap %s %d..%d; duration %s", lagSeen, unstored, newKey, unstored, unstored, time.Since(caseStart))

	// The second replica stops fetching rows and checkpoints after covering three messages. The
	// stream is then restored, keeping its id, to a snapshot before them, and four new messages
	// reuse their sequences. The writer then fails over to the second replica, the first gone for
	// good, or a new writer starts on it with the first answering behind it. That replica's
	// checkpoint names the same stream, and its coverage counts the stream before the restore: the
	// new messages at the reused sequences must be read back into it.
	unreachable, err := url.Parse("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for _, mode := range []string{"failover", "cold-start"} {
		caseStart = beginCase("lagging-across-restore-" + mode)
		restartCovered()
		snapshot, err := testnats.SnapshotStream(ctx, nc, streamName)
		if err != nil {
			t.Fatal(err)
		}
		base := lastSeq()
		for _, payload := range []string{"old-a", "old-b", "old-c"} {
			publishOn("notifications.legion.test.state", mode+"-"+payload)
		}
		restartCovered()
		for _, table := range []string{"bus", "writer_checkpoint"} {
			mustQuery(lagged, "SYSTEM SYNC REPLICA events."+table)
			mustQuery(lagged, "SYSTEM STOP FETCHES events."+table)
		}
		kill(child)
		if err = js.DeleteStream(streamName); err != nil {
			t.Fatal(err)
		}
		if err = testnats.RestoreStream(ctx, nc, streamName, snapshot); err != nil {
			t.Fatal(err)
		}
		reused := "raw IN ('" + mode + "-new-a','" + mode + "-new-b','" + mode + "-new-c')"
		for _, payload := range []string{"new-a", "new-b", "new-c", "new-d"} {
			publishOn("notifications.legion.test.state", mode+"-"+payload)
		}
		child = startChild("writer")
		waitFor("the restored stream's new messages stored on the first replica", 60*time.Second, func() bool {
			return countWhere(replicas[0], reused) == "3" && settledAndPulling()
		})
		restartCovered()
		if covered := checkpoint(lagged, "covered_through"); covered != base+3 || countWhere(lagged, reused) != "0" {
			t.Fatalf("lag control: the second replica covers %d and holds %s of the reused sequences' messages, want %d and 0", covered, countWhere(lagged, reused), base+3)
		}
		first, second := p.targetOf(0), p.targetOf(1)
		if mode == "failover" {
			p.retarget(0, unreachable)
			publishOn("notifications.legion.test.state", mode+"-after-failover")
		} else {
			kill(child)
			p.retarget(0, second)
			p.retarget(1, first)
			child = startChild("writer")
		}
		waitFor("the reused sequences' messages read back into the second replica", 60*time.Second, func() bool { return countWhere(lagged, reused) == "3" })
		restoreGap := gapCountOn(lagged, fmt.Sprintf("reason='%s' AND last_seq > %d", reasonRestored, base))
		caseLogf("lagging across a stream restore, %s: the second replica covered %d before the restore; new-a..new-c read back into it, restore gaps past %d: %s; duration %s", mode, base+3, base, restoreGap, time.Since(caseStart))
		kill(child)
		p.retarget(0, first)
		p.retarget(1, second)
		for _, table := range []string{"bus", "writer_checkpoint"} {
			mustQuery(lagged, "SYSTEM START FETCHES events."+table)
		}
		child = startChild("writer")
	}

	// Every message every case published once is one row, under one key.
	beginCase("exactly-once")
	if got := mustQuery(replicas[0], "SELECT count() = uniqExact(message_key) AND count() = uniqExact(subject, raw) FROM events.bus FINAL"); got != "1" {
		t.Fatalf("a message is stored under two keys: %s", mustQuery(replicas[0], "SELECT count(), uniqExact(message_key), uniqExact(subject, raw) FROM events.bus FINAL FORMAT TabSeparated"))
	}
	caseLogf("exactly once: rows, keys, messages = %s", mustQuery(replicas[0], "SELECT count(), uniqExact(message_key), uniqExact(subject, raw) FROM events.bus FINAL FORMAT TabSeparated"))

	// The writer deduplicates no insert: each table's key collapses a repeated row. The case writes a
	// checkpoint of its own, which the running writer would take for its own, so it stops first.
	caseStart = beginCase("repeats")
	kill(child)
	repeat := writer{stream: checkpointKey("repeat"), clickhouse: clickhouse{urls: []string{replicas[0]}, user: "eventstore_writer", password: "writer", client: client}}
	repeated := busRow{seq: 1, subject: "notifications.legion.test.repeat", at: time.Now(), raw: []byte("repeat")}
	for range 2 {
		if err := repeat.insertRows(context.Background(), []busRow{repeated}); err != nil {
			t.Fatal(err)
		}
		if err := repeat.writeGap(context.Background(), 1, 2, reasonExpired); err != nil {
			t.Fatal(err)
		}
		if err := repeat.storeCheckpoint(context.Background(), 1, 2, repeated.at); err != nil {
			t.Fatal(err)
		}
	}
	collapsed := "SELECT (SELECT count() FROM events.bus %[1]s WHERE raw = 'repeat'), (SELECT count() FROM events.gaps %[1]s WHERE stream = 'ENVOY_NOTIFICATIONS@repeat'), (SELECT count() FROM events.writer_checkpoint %[1]s WHERE stream = 'ENVOY_NOTIFICATIONS@repeat') FORMAT TabSeparated"
	if got := mustQuery(replicas[0], fmt.Sprintf(collapsed, "FINAL")); got != "1\t1\t1" {
		t.Fatalf("bus, gaps and checkpoint rows read with FINAL after each was written twice: %q, want one each", got)
	}
	caseLogf("repeats: bus, gaps and checkpoint each written twice read as one row each; rows read without FINAL, which a merge may already have collapsed, %s; duration %s", mustQuery(replicas[0], fmt.Sprintf(collapsed, "")), time.Since(caseStart))

	// Two byte-identical inserts through the writer's own insert both land in a table that collapses
	// nothing, so no insert of the writer is deduplicated. The same two inserts with the server's
	// default settings land once, so the count of two comes from the writer's settings.
	caseStart = beginCase("deduplication-off")
	for _, table := range []string{"dedup_writer", "dedup_default"} {
		mustQuery(replicas[0], "CREATE TABLE events."+table+" (k String) ENGINE = ReplicatedMergeTree ORDER BY k")
	}
	for range 2 {
		if err := repeat.clickhouse.insert(context.Background(), "dedup_writer", []byte(`{"k":"identical"}`+"\n")); err != nil {
			t.Fatal(err)
		}
		mustQuery(replicas[0], `INSERT INTO events.dedup_default FORMAT JSONEachRow {"k":"identical"}`)
	}
	if got := mustQuery(replicas[0], "SELECT (SELECT count() FROM events.dedup_writer), (SELECT count() FROM events.dedup_default) FORMAT TabSeparated"); got != "2\t1" {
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
