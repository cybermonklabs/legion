//go:build eventstorelive && unix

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

// lastReplica is the replica the writer sent its latest request to.
func (p *acceptanceProxy) lastReplica() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last
}

func (p *acceptanceProxy) replica(index int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.serve(index, w, r) })
}

func (p *acceptanceProxy) serve(index int, w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	mode, ch, release, endpoint := p.mode, p.reached, p.release, *p.targets[index]
	p.last = index
	p.mu.Unlock()
	query := r.URL.Query().Get("query")
	isBus := strings.HasPrefix(query, "INSERT INTO events.bus ")
	if mode == "refuse-bus" && isBus {
		http.Error(w, "insert refused", http.StatusServiceUnavailable)
		return
	}
	if mode == "before" && isBus {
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
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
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
	gapCount := func(where string) string {
		t.Helper()
		return mustQuery(replicas[0], "SELECT count() FROM events.gaps FINAL WHERE "+where)
	}

	// The acknowledge-before-insert mutant loses the message the kill interrupts.
	caseStart := time.Now()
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
	t.Logf("mutant control: one message published, zero stored; duration %s", time.Since(caseStart))
	kill(child)

	// Kill once after a batch is received and before its insert, once after the insert and before
	// the acknowledgement.
	caseStart = time.Now()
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
	t.Logf("after two kills: count, keys, sequences, first, last = %s; rows inserted before merges %s; duration %s", stored(), mustQuery(replicas[0], "SELECT count() FROM events.bus"), time.Since(caseStart))
	if got := mustQuery(replicas[0], "SELECT countIf(subject='notifications.legion.test.state'),countIf(subject='notifications.legion.test.worker'),countIf(subject='notifications.legion.wake'),countIf(subject='notifications.dispatch.test'),countIf(subject='notifications.github.test') FROM events.bus FINAL FORMAT TabSeparated"); got != "200\t200\t200\t200\t200" {
		t.Fatalf("Legion state, worker and wake, Dispatch and GitHub counts = %q, want 200 each", got)
	}
	lag, err := strconv.ParseInt(mustQuery(replicas[0], "SELECT max(dateDiff('millisecond',published_at,written_at)) FROM events.bus FINAL"), 10, 64)
	if err != nil || lag >= 60000 {
		t.Fatalf("maximum capture delay = %d ms (%v), want under 60000 ms", lag, err)
	}
	t.Logf("maximum capture delay: %d ms", lag)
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
	caseStart = time.Now()
	publishOn("notifications.agent.ses_1", "excluded-agent-message")
	publishOn("notifications.role.architect", "excluded-role-message")
	publishOn("notifications.legion.test.agents.ses_1", "legion-hand-off")
	waitFor("the hand-off stored", 30*time.Second, func() bool { return countWhere(replicas[0], "raw = 'legion-hand-off'") == "1" })
	if got := countWhere(replicas[0], "raw IN ('excluded-agent-message','excluded-role-message')"); got != "0" {
		t.Fatalf("direct messages were stored: %s", got)
	}
	t.Logf("capture: hand-off stored, agent and role messages not stored; duration %s", time.Since(caseStart))

	// A caught-up writer writes no gap when only messages it does not capture expire.
	caseStart = time.Now()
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
	t.Logf("uncaptured expiry: 20 uncaptured messages covered through %d and expired, no gap; duration %s", uncaptured, time.Since(caseStart))

	// ClickHouse refuses inserts while 100 messages expire unread.
	caseStart = time.Now()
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
	t.Logf("expiry: gap %s; duration %s", mustQuery(replicas[0], "SELECT first_seq, last_seq, reason FROM events.gaps FINAL FORMAT TabSeparated"), time.Since(caseStart))

	// The replica the writer writes to goes down: it fails over to the other and loses nothing.
	compose := func(action, service string) {
		t.Helper()
		out, err := exec.Command("docker", "compose", "-p", project, "-f", "testdata/compose.yaml", action, service).CombinedOutput()
		if err != nil {
			t.Fatalf("compose %s %s: %v: %s", action, service, err, out)
		}
	}
	caseStart = time.Now()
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
	t.Logf("failover: the writer's replica %s stopped; the %s replica stored the 100 messages and the restarted one holds %d rows; duration %s", services[down], services[up], before+100, time.Since(caseStart))

	// The durable is deleted under the running writer.
	caseStart = time.Now()
	if err := js.DeleteConsumer(streamName, natsgrant.EventStoreDurable); err != nil {
		t.Fatal(err)
	}
	publishOn("notifications.legion.test.state", "after-durable-delete")
	waitFor("the message after the durable's delete stored", 30*time.Second, func() bool {
		v, e := query(replicas[0], "SELECT count() FROM events.bus FINAL WHERE raw = 'after-durable-delete'")
		return e == nil && v == "1"
	})
	t.Logf("deleted durable: recreated and the next message stored; duration %s", time.Since(caseStart))

	// GitHub's rename publisher copies an event to the former repository's subject with its id.
	caseStart = time.Now()
	for _, repository := range []string{"current", "former"} {
		subject := "notifications.github.org." + repository + ".pr.7"
		publishOn(subject, fmt.Sprintf(`{"event_id":"evt-rename-copy","topic":%q,"payload":{"kind":"pr"}}`, subject))
	}
	waitFor("both copies stored", 30*time.Second, func() bool {
		v, e := query(replicas[0], "SELECT count() FROM events.bus FINAL WHERE JSONExtractString(raw, 'event_id') = 'evt-rename-copy'")
		return e == nil && v == "2"
	})
	t.Logf("rename copy: one event id on two subjects stored as two rows; duration %s", time.Since(caseStart))

	// ClickHouse is restored from a backup behind the durable's acknowledgement floor.
	caseStart = time.Now()
	kill(child)
	child = startChild("writer")
	covered := lastSeq()
	waitFor("coverage before the backup", 30*time.Second, func() bool { return checkpoint(replicas[0], "covered_through") >= covered })
	tables := []string{"bus", "gaps", "writer_checkpoint"}
	for _, table := range tables {
		mustQuery(replicas[0], "SYSTEM SYNC REPLICA events."+table)
	}
	mustQuery(replicas[0], "BACKUP TABLE events.bus, TABLE events.gaps, TABLE events.writer_checkpoint TO Disk('backups', 'behind-the-durable')")
	covered = checkpoint(replicas[0], "covered_through")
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
	t.Logf("store restored behind the durable: kept-c and kept-d read back, gap %d..%d for the purged sequences only; duration %s", covered+1, covered+2, time.Since(caseStart))

	// ClickHouse is restored from a backup while the writer keeps running through a quiet stream,
	// so the restore need fail none of its requests.
	caseStart = time.Now()
	kill(child)
	child = startChild("writer")
	covered = lastSeq()
	waitFor("coverage before the second backup", 30*time.Second, func() bool { return checkpoint(replicas[0], "covered_through") >= covered })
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
	t.Logf("store restored under the running writer: late-e and late-f read back, no gap; duration %s", time.Since(caseStart))

	// The stream is deleted and created again under a new id while a message is seen but unstored.
	caseStart = time.Now()
	oldKey := checkpointKey("original")
	kill(child)
	child = startChild("writer")
	covered = lastSeq()
	waitFor("coverage before the recreation", 30*time.Second, func() bool { return checkpoint(replicas[0], "covered_through") >= covered })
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
	t.Logf("recreation: gap %s %d..%d; duration %s", oldKey, unread, unread, time.Since(caseStart))

	// The stream is restored from a snapshot after messages were seen whose insert ClickHouse
	// refused, and new messages pass the old last_seen before the writer starts again.
	caseStart = time.Now()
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
	t.Logf("stream restore: replayed messages once, new-4..6 stored once, gap %s 4..5 for the unstored messages; duration %s", newKey, time.Since(caseStart))

	// Every message every case published once is one row, under one key.
	if got := mustQuery(replicas[0], "SELECT count() = uniqExact(message_key) AND count() = uniqExact(subject, raw) FROM events.bus FINAL"); got != "1" {
		t.Fatalf("a message is stored under two keys: %s", mustQuery(replicas[0], "SELECT count(), uniqExact(message_key), uniqExact(subject, raw) FROM events.bus FINAL FORMAT TabSeparated"))
	}
	t.Logf("exactly once: rows, keys, messages = %s", mustQuery(replicas[0], "SELECT count(), uniqExact(message_key), uniqExact(subject, raw) FROM events.bus FINAL FORMAT TabSeparated"))

	// The writer deduplicates no insert: each table's key collapses a repeated row. The case writes a
	// checkpoint of its own, which the running writer would take for its own, so it stops first.
	caseStart = time.Now()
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
	t.Logf("repeats: bus, gaps and checkpoint each written twice read as one row each; rows read without FINAL, which a merge may already have collapsed, %s; duration %s", mustQuery(replicas[0], fmt.Sprintf(collapsed, "")), time.Since(caseStart))
	t.Logf("acceptance duration: %s", time.Since(start))
}

// quotedPayloads lists the payloads publish gives messages from through from+count-1.
func quotedPayloads(from, count int) string {
	quoted := make([]string, count)
	for i := range quoted {
		quoted[i] = fmt.Sprintf("'message-%d'", from+i)
	}
	return strings.Join(quoted, ",")
}
