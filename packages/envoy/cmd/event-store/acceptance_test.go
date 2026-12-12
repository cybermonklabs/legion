//go:build eventstorelive && unix

package main

import (
	"context"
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
)

func TestEventStoreProcess(t *testing.T) {
	if os.Getenv("EVENTSTORE_CHILD") != "writer" {
		return
	}
	if err := run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestEventStoreMutant(t *testing.T) {
	if os.Getenv("EVENTSTORE_CHILD") != "mutant" {
		return
	}
	c, err := bus.Connect(strings.Split(os.Getenv("NATS_URLS"), ","))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	sub, err := c.JS().PullSubscribe("", "", nats.Bind(streamName, "event-store"))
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
	info, err := c.JS().StreamInfo(streamName)
	if err != nil {
		t.Fatal(err)
	}
	w := writer{js: c.JS(), incarnation: streamIncarnation(info), clickhouse: clickhouse{url: os.Getenv("CLICKHOUSE_URL"), user: "eventstore_writer", password: "writer", client: &http.Client{Timeout: time.Minute}}}
	if err = w.insertAndAck(context.Background(), msgs); err != nil {
		t.Fatal(err)
	}
}

type acceptanceProxy struct {
	target  *url.URL
	mu      sync.Mutex
	mode    string
	reached chan struct{}
	release chan struct{}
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
func (p *acceptanceProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	mode, ch, release := p.mode, p.reached, p.release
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
	endpoint := *p.target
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
	client := &http.Client{Timeout: 30 * time.Second}
	query := func(endpoint, sql string) (string, error) {
		c := clickhouse{url: endpoint, user: "test", password: "test", client: client}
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
	schema, err := os.ReadFile("testdata/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{first, second} {
		mustQuery(endpoint, "CREATE DATABASE IF NOT EXISTS events")
		for _, sql := range strings.Split(string(schema), ";") {
			if strings.TrimSpace(sql) != "" {
				mustQuery(endpoint, sql)
			}
		}
		mustQuery(endpoint, "CREATE USER IF NOT EXISTS eventstore_writer IDENTIFIED BY 'writer'")
		mustQuery(endpoint, "GRANT SELECT, INSERT ON events.* TO eventstore_writer")
	}
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "original"}})
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(first)
	if err != nil {
		t.Fatal(err)
	}
	p := &acceptanceProxy{target: target}
	h := httptest.NewServer(p)
	t.Cleanup(h.Close)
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
		cmd.Env = append(os.Environ(), "EVENTSTORE_CHILD="+mode, "NATS_URLS="+testnats.URL(t), "CLICKHOUSE_URL="+h.URL, "CLICKHOUSE_USER=eventstore_writer", "CLICKHOUSE_PASSWORD=writer")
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
	publish := func(from, count int) {
		t.Helper()
		subjects := []string{"notifications.legion.test.state", "notifications.legion.test.worker", "notifications.legion.wake", "notifications.dispatch.test", "notifications.github.test"}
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
	count := func() string {
		return mustQuery(first, "SELECT count(), uniqExact(stream,stream_seq), min(stream_seq), max(stream_seq) FROM events.bus FINAL FORMAT TabSeparated")
	}
	caseStart := time.Now()
	p.set("")
	child := startChild("writer")
	waitFor("durable consumer", 30*time.Second, func() bool { _, err := js.ConsumerInfo(streamName, "event-store"); return err == nil })
	kill(child)
	boundary := p.set("before")
	mutant := startChild("mutant")
	if _, err = js.Publish("notifications.legion.test.state", []byte("mutant-control")); err != nil {
		t.Fatal(err)
	}
	waitSignal(boundary)
	kill(mutant)
	p.set("")
	child = startChild("writer")
	waitFor("restarted writer pulling after mutant acknowledgement", 30*time.Second, func() bool {
		v, e := js.ConsumerInfo(streamName, "event-store")
		return e == nil && v.NumPending == 0 && v.NumAckPending == 0 && v.NumWaiting > 0
	})
	if got := mustQuery(first, "SELECT count() FROM events.bus FINAL WHERE raw = 'mutant-control'"); got != "0" {
		t.Fatalf("mutant control unexpectedly retained the acknowledged batch: %s", got)
	}
	t.Logf("mutant control: expected one message, got zero; duration %s", time.Since(caseStart))
	kill(child)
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
	if got := mustQuery(first, "SELECT count() FROM events.bus FINAL"); got == "0" {
		t.Fatal("the insert did not reach ClickHouse before the second kill")
	}
	kill(child)
	p.set("")
	child = startChild("writer")
	waitFor("1000 unique rows", 90*time.Second, func() bool { return count() == "1000\t1000\t2\t1001" })
	t.Logf("after two kills: %s; duration %s", count(), time.Since(caseStart))
	subjectCounts := mustQuery(first, "SELECT countIf(subject='notifications.legion.test.state'),countIf(subject='notifications.legion.test.worker'),countIf(subject='notifications.legion.wake'),countIf(subject='notifications.dispatch.test'),countIf(subject='notifications.github.test') FROM events.bus FINAL WHERE stream_seq BETWEEN 2 AND 1001 FORMAT TabSeparated")
	if subjectCounts != "200\t200\t200\t200\t200" {
		t.Fatalf("captured state, worker, wake, Dispatch and GitHub counts = %q, want 200 each", subjectCounts)
	}
	lag, err := strconv.ParseInt(mustQuery(first, "SELECT max(dateDiff('millisecond',published_at,written_at)) FROM events.bus FINAL"), 10, 64)
	if err != nil || lag >= 60000 {
		t.Fatalf("maximum capture delay = %d ms (%v), want under 60000 ms", lag, err)
	}
	t.Logf("maximum capture delay: %d ms", lag)
	if got := mustQuery(first, "SELECT hex(raw) FROM events.bus FINAL WHERE stream_seq=6"); got != "00FF0A225C" {
		t.Fatalf("raw bytes: %s", got)
	}
	if got := mustQuery(first, "SELECT count() FROM events.gaps FINAL"); got != "0" {
		t.Fatalf("unexpected gap without expiry: %s", got)
	}
	waitFor("checkpoint through 1001", 75*time.Second, func() bool {
		v, e := query(first, "SELECT max(covered_through) FROM events.writer_checkpoint FINAL")
		return e == nil && v == "1001"
	})
	caseStart = time.Now()
	mustQuery(first, "REVOKE INSERT ON events.* FROM eventstore_writer")
	refused := clickhouse{url: first, user: "eventstore_writer", password: "writer", client: client}
	now := time.Now().UTC().Format("2006-01-02 15:04:05.000")
	control := []byte(fmt.Sprintf("{\"stream\":\"control\",\"stream_seq\":1,\"subject\":\"control\",\"published_at\":%q,\"written_at\":%q,\"raw\":\"control\"}\n", now, now))
	if err := refused.insert(context.Background(), "bus", "control", control); err == nil || !strings.Contains(err.Error(), "ACCESS_DENIED") {
		t.Fatalf("ClickHouse insert refusal control: %v", err)
	}
	info, err := js.StreamInfo(streamName)
	if err != nil {
		t.Fatal(err)
	}
	cfg := info.Config
	originalDuplicates := cfg.Duplicates
	cfg.Duplicates = 30 * time.Second
	cfg.MaxAge = time.Minute
	if _, err = js.UpdateStream(&cfg); err != nil {
		t.Fatal(err)
	}
	publish(1000, 100)
	time.Sleep(2 * time.Minute)
	cfg.MaxAge = 0
	cfg.Duplicates = originalDuplicates
	if _, err = js.UpdateStream(&cfg); err != nil {
		t.Fatal(err)
	}
	mustQuery(first, "GRANT INSERT ON events.* TO eventstore_writer")
	p.set("")
	waitFor("expiry gap", 90*time.Second, func() bool {
		v, e := query(first, "SELECT count() FROM events.gaps FINAL WHERE first_seq=1002 AND last_seq=1101")
		return e == nil && v == "1"
	})
	t.Logf("gap: %s; duration %s", mustQuery(first, "SELECT first_seq,last_seq,reason FROM events.gaps FINAL FORMAT TabSeparated"), time.Since(caseStart))
	if got := mustQuery(first, "SELECT count() FROM events.gaps FINAL"); got != "1" {
		t.Fatalf("expected one potential gap, got %s", got)
	}
	waitFor("writer resumes pulling after the outage", 60*time.Second, func() bool {
		v, e := js.ConsumerInfo(streamName, "event-store")
		return e == nil && v.NumPending == 0 && v.NumAckPending == 0 && v.NumWaiting > 0
	})
	baseline, err := strconv.Atoi(mustQuery(first, "SELECT count() FROM events.bus FINAL"))
	if err != nil || baseline < 1000 || baseline > 1100 {
		t.Fatalf("rows after expiry: %d (%v)", baseline, err)
	}
	t.Logf("rows retained after outage: %d", baseline)
	compose := func(action string) {
		t.Helper()
		cmd := exec.Command("docker", "compose", "-p", project, "-f", "testdata/compose.yaml", action, "second")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("compose %s: %v: %s", action, err, out)
		}
	}
	caseStart = time.Now()
	compose("stop")
	publish(1100, 100)
	waitFor("100 rows on surviving replica", 60*time.Second, func() bool {
		v, e := query(first, "SELECT count() FROM events.bus FINAL")
		return e == nil && v == strconv.Itoa(baseline+100)
	})
	compose("start")
	portCmd := exec.Command("docker", "compose", "-p", project, "-f", "testdata/compose.yaml", "port", "second", "8123")
	port, err := portCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("read restarted replica port: %v: %s", err, port)
	}
	second = "http://" + strings.TrimSpace(string(port))
	waitFor("restarted replica", 90*time.Second, func() bool { _, e := query(second, "SELECT 1"); return e == nil })
	mustQuery(second, "SYSTEM SYNC REPLICA events.bus")
	wantReplica := fmt.Sprintf("%d\t%d", baseline+100, baseline+100)
	if got := mustQuery(second, "SELECT count(),uniqExact(stream,stream_seq) FROM events.bus FINAL FORMAT TabSeparated"); got != wantReplica {
		t.Fatalf("replica after restart: %s, want %s", got, wantReplica)
	}
	if got := mustQuery(second, "SELECT count() FROM events.bus FINAL WHERE stream_seq BETWEEN 1102 AND 1201"); got != "100" {
		t.Fatalf("new rows on restarted replica: %s", got)
	}
	t.Logf("surviving and restarted replicas: %d unique rows, including 100 new rows; duration %s", baseline+100, time.Since(caseStart))
	waitFor("old incarnation checkpoint", 75*time.Second, func() bool {
		v, e := query(first, "SELECT max(covered_through) FROM events.writer_checkpoint FINAL")
		return e == nil && v == "1201"
	})
	old, err := js.StreamInfo(streamName)
	if err != nil {
		t.Fatal(err)
	}
	oldID := streamIncarnation(old)
	caseStart = time.Now()
	p.set("refuse-bus")
	if _, err = js.Publish("notifications.legion.test.state", []byte("unread-before-recreation")); err != nil {
		t.Fatal(err)
	}
	waitFor("unread sequence observed", 75*time.Second, func() bool {
		v, e := query(first, "SELECT last_seen FROM events.writer_checkpoint FINAL WHERE stream = '"+oldID+"'")
		return e == nil && v == "1202"
	})
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	if _, err = js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "replacement"}}); err != nil {
		t.Fatal(err)
	}
	p.set("")
	for _, payload := range []string{"replacement-1", "replacement-2"} {
		if _, err = js.Publish("notifications.legion.test.state", []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	waitFor("replacement stream captured", 90*time.Second, func() bool {
		v, e := query(first, "SELECT count() FROM events.bus FINAL WHERE raw IN ('replacement-1','replacement-2')")
		return e == nil && v == "2"
	})
	gapSQL := "SELECT count() FROM events.gaps FINAL WHERE stream = '" + oldID + "' AND first_seq=1202 AND last_seq=1202 AND reason='stream recreated; messages after last_seen unknown'"
	if got := mustQuery(first, gapSQL); got != "1" {
		t.Fatalf("recreation gap count: %s", got)
	}
	if got := mustQuery(first, "SELECT count(),uniqExact(stream) FROM events.bus FINAL WHERE stream_seq=2 FORMAT TabSeparated"); got != "2\t2" {
		t.Fatalf("same sequence across incarnations: %s", got)
	}
	t.Logf("recreation: gap %s 1202..1202, sequence 2 retained in both incarnations; duration %s", oldID, time.Since(caseStart))
	caseStart = time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	snapshot, err := testnats.SnapshotStream(ctx, nc, streamName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = js.Publish("notifications.legion.test.state", []byte("original-before-restore")); err != nil {
		t.Fatal(err)
	}
	waitFor("original sequence before restore", 75*time.Second, func() bool {
		v, e := query(first, "SELECT count() FROM events.bus FINAL WHERE stream = 'ENVOY_NOTIFICATIONS@replacement#0' AND stream_seq=3 AND raw='original-before-restore'")
		return e == nil && v == "1"
	})
	kill(child)
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	if err = testnats.RestoreStream(ctx, nc, streamName, snapshot); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{"restored-3", "restored-4"} {
		if _, err = js.Publish("notifications.legion.test.state", []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	restored, err := js.StreamInfo(streamName)
	if err != nil || restored.State.LastSeq != 4 {
		t.Fatalf("restored stream did not outrun last_seen 3: %+v, %v", restored, err)
	}
	child = startChild("writer")
	waitFor("restored messages in new epoch", 90*time.Second, func() bool {
		v, e := query(first, "SELECT count() FROM events.bus FINAL WHERE stream = 'ENVOY_NOTIFICATIONS@replacement#1' AND raw IN ('restored-3','restored-4')")
		return e == nil && v == "2"
	})
	if got := mustQuery(first, "SELECT count() FROM events.bus FINAL WHERE stream = 'ENVOY_NOTIFICATIONS@replacement#0' AND stream_seq=3 AND raw='original-before-restore'"); got != "1" {
		t.Fatalf("original event after restore: %s", got)
	}
	if got := mustQuery(first, "SELECT count() FROM events.gaps FINAL WHERE stream = 'ENVOY_NOTIFICATIONS@replacement#0' AND reason='stream restored; messages after last_seen unknown'"); got != "1" {
		t.Fatalf("restore gap count: %s", got)
	}
	t.Logf("restore after sequences overtook last_seen: original preserved, two new rows in epoch 1; duration %s", time.Since(caseStart))
	if _, err = js.Publish("notifications.legion.test.agents.session", []byte("excluded-agent-message")); err != nil {
		t.Fatal(err)
	}
	if _, err = js.Publish("notifications.legion.test.state", []byte("after-agent-message")); err != nil {
		t.Fatal(err)
	}
	waitFor("event after excluded agent message", 30*time.Second, func() bool {
		v, e := query(first, "SELECT count() FROM events.bus FINAL WHERE raw='after-agent-message'")
		return e == nil && v == "1"
	})
	if got := mustQuery(first, "SELECT count() FROM events.bus FINAL WHERE raw='excluded-agent-message'"); got != "0" {
		t.Fatalf("excluded agent message was stored: %s", got)
	}
	caseStart = time.Now()
	sameBytesSnapshot, err := testnats.SnapshotStream(ctx, nc, streamName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = js.Publish("notifications.legion.test.state", []byte("same-bytes")); err != nil {
		t.Fatal(err)
	}
	waitFor("same-bytes state event", 75*time.Second, func() bool {
		v, e := query(first, "SELECT count() FROM events.bus FINAL WHERE stream = 'ENVOY_NOTIFICATIONS@replacement#1' AND stream_seq=7 AND subject='notifications.legion.test.state' AND raw='same-bytes'")
		return e == nil && v == "1"
	})
	kill(child)
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	if err = testnats.RestoreStream(ctx, nc, streamName, sameBytesSnapshot); err != nil {
		t.Fatal(err)
	}
	if _, err = js.Publish("notifications.legion.test.worker", []byte("same-bytes")); err != nil {
		t.Fatal(err)
	}
	if _, err = js.Publish("notifications.legion.wake", []byte("same-bytes-outrun")); err != nil {
		t.Fatal(err)
	}
	if restored, err = js.StreamInfo(streamName); err != nil || restored.State.LastSeq != 8 {
		t.Fatalf("same-bytes restore did not outrun last_seen 7: %+v, %v", restored, err)
	}
	child = startChild("writer")
	waitFor("same-bytes restore in new epoch", 90*time.Second, func() bool {
		v, e := query(first, "SELECT count() FROM events.bus FINAL WHERE stream = 'ENVOY_NOTIFICATIONS@replacement#2' AND ((stream_seq=7 AND subject='notifications.legion.test.worker' AND raw='same-bytes') OR (stream_seq=8 AND raw='same-bytes-outrun'))")
		return e == nil && v == "2"
	})
	if got := mustQuery(first, "SELECT count() FROM events.bus FINAL WHERE stream = 'ENVOY_NOTIFICATIONS@replacement#1' AND stream_seq=7 AND subject='notifications.legion.test.state' AND raw='same-bytes'"); got != "1" {
		t.Fatalf("original same-bytes event after restore: %s", got)
	}
	if got := mustQuery(first, "SELECT count() FROM events.gaps FINAL WHERE stream = 'ENVOY_NOTIFICATIONS@replacement#1' AND reason='stream restored; messages after last_seen unknown'"); got != "1" {
		t.Fatalf("same-bytes restore gap count: %s", got)
	}
	t.Logf("restore with same bytes on another subject: original preserved, restored event in epoch 2; duration %s", time.Since(caseStart))
	t.Logf("acceptance duration: %s", time.Since(start))
	kill(child)
}
