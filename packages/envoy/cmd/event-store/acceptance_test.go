//go:build eventstorelive

// The event store's live acceptance. The store runs as a child process of this test binary
// (TestEventStoreProcess) against a nats-server whose login holds exactly natsgrant.EventStore, and
// the two ClickHouse replicas of testdata/compose.yaml loaded with testdata/schema.sql, its
// ClickHouse login holding exactly its table grants. The store makes its own durable. Every insert
// it sends passes a fault proxy that can hold one insert before ClickHouse sees it or after
// ClickHouse committed it. testdata/run-live.sh starts the stack and runs TestLive. Each case starts
// from an empty events database and a new stream with no consumer, and each case's control shows
// its check can fail.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testclickhouse"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/streamsink"
)

const (
	writerPassword = "event-store-writer"
	schemaPassword = "event-store-schema"
	// liveSubject is a captured subject; uncapturedSubject is one the store reads and does not keep.
	liveSubject       = "notifications.dispatch.issue.ACME-1.updated"
	uncapturedSubject = "notifications.agent.ses_1"
)

var admin = testclickhouse.Login{User: "test", Password: "test"}

// TestEventStoreProcess is the store when TestLive starts this binary as a child with
// EVENTSTORE_CHILD set.
func TestEventStoreProcess(t *testing.T) {
	if os.Getenv("EVENTSTORE_CHILD") == "" {
		t.Skip("TestLive runs this as a child process")
	}
	// testnats unsets NATS_NKEY_SEED in every process that imports it, so TestLive passes the
	// seed under a name of its own.
	t.Setenv(bus.NkeySeedEnvVar, os.Getenv("EVENTSTORE_NKEY_SEED"))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	if err := run(ctx, slog.New(slog.NewJSONHandler(os.Stderr, nil))); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestLive(t *testing.T) {
	r := newRig(t)
	r.run("kills", r.kills)
	r.run("kills-control", r.killsControl)
	r.run("replica-down", r.replicaDown)
	r.run("replica-down-control", r.replicaDownControl)
	r.run("replica-stalls", r.replicaStalls)
	r.run("lagging-replica", r.laggingReplica)
	r.run("sequential-consistency", r.sequentialConsistency)
	r.run("nats-down-at-start", r.natsDownAtStart)
	r.run("history-setting", r.historySetting)
	r.run("purge", r.purge)
	r.run("heal", r.heal)
	r.run("gap-ages", r.gapAges)
	r.run("clickhouse-restore", r.clickhouseRestore)
	r.run("stream-restore", r.streamRestore)
	r.run("coverage-survives-merges", r.coverageSurvivesMerges)
	r.run("capacity", r.capacity)
	r.run("throughput", r.throughput)
}

type rig struct {
	t       *testing.T
	stack   *testclickhouse.Stack
	addrs   [2]string
	proxies [2]*faultProxy
	server  *testnats.Granted
	seeds   map[string]string
	nc      *nats.Conn
	js      jetstream.JetStream
	schema  []string
	root    string
	caseDir string
	procs   []*proc
	cases   int
	// dbPath is the Keeper path of the running case's events database.
	dbPath string
}

var services = [2]string{"first", "second"}

func newRig(t *testing.T) *rig {
	t.Helper()
	project := os.Getenv("EVENTSTORE_COMPOSE_PROJECT")
	if project == "" {
		t.Fatal("EVENTSTORE_COMPOSE_PROJECT is required: run testdata/run-live.sh")
	}
	r := &rig{t: t, stack: testclickhouse.Open(project, "testdata/compose.yaml"), seeds: map[string]string{}}
	raw, err := os.ReadFile("testdata/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	for statement := range strings.SplitSeq(string(raw), ";\n") {
		if strings.Contains(statement, "CREATE") {
			r.schema = append(r.schema, strings.TrimSpace(statement))
		}
	}
	for i := range services {
		r.attach(i)
		r.proxies[i] = newFaultProxy(t, r.addrs[i])
		if err := testclickhouse.CreateUsers(r.addrs[i], admin, writerPassword, schemaPassword); err != nil {
			t.Fatal(err)
		}
	}
	storeSeed, storePublic := testnats.User(t)
	r.seeds["store"] = storeSeed
	r.server = testnats.StartGranted(t, testnats.GrantedUser{Public: storePublic, Grant: grantOf(natsgrant.EventStore())})
	r.nc = testnats.Connect(t, r.server.AdminURL)
	t.Cleanup(r.nc.Close)
	if r.js, err = jetstream.New(r.nc); err != nil {
		t.Fatal(err)
	}
	if r.root = os.Getenv("EVENTSTORE_LOG_DIR"); r.root == "" {
		r.root = t.TempDir()
	}
	t.Cleanup(r.killAll)
	return r
}

func grantOf(p natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: p.Publish, Deny: p.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny},
	}
}

// attach reads the address replica i's HTTP port is published on, which a restart can change, and
// points its proxy there.
func (r *rig) attach(i int) {
	address, err := r.stack.Address(services[i], "8123")
	if err != nil {
		r.t.Fatal(err)
	}
	r.addrs[i] = "http://" + address
	if r.proxies[i] != nil {
		r.proxies[i].setTarget(r.addrs[i])
	}
	r.until(services[i]+" to answer", 2*time.Minute, func() (bool, string) {
		_, err := testclickhouse.Query(r.addrs[i], admin, nil, "SELECT 1")
		return err == nil, fmt.Sprint(err)
	})
}

// run runs f as the subtest name with a log directory of its own.
func (r *rig) run(name string, f func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t = t
		defer func() { r.killAll(); r.t = parent }()
		r.caseDir = filepath.Join(r.root, name)
		if err := os.MkdirAll(r.caseDir, 0o755); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		f()
		r.note("%s took %s", name, time.Since(started).Round(time.Second))
	})
}

func (r *rig) note(format string, args ...any) {
	r.t.Helper()
	line := fmt.Sprintf(format, args...)
	r.t.Log(line)
	f, err := os.OpenFile(filepath.Join(r.root, "notes.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		_, _ = fmt.Fprintf(f, "%s %s: %s\n", time.Now().UTC().Format(time.RFC3339), r.t.Name(), line)
		_ = f.Close()
	}
}

func (r *rig) until(what string, timeout time.Duration, check func() (bool, string)) string {
	r.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		ok, state := check()
		if ok {
			return state
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("waited %s for %s: %s", timeout, what, state)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// fresh makes the case's store and stream anew: an events database on both replicas, under a
// Keeper path of its own, loaded with the schema file twice, and the stream, with no consumer: the
// store makes its durable when it starts.
func (r *rig) fresh() {
	r.t.Helper()
	r.killAll()
	r.cases++
	for i := range services {
		r.must(i, "DROP DATABASE IF EXISTS events SYNC")
	}
	r.dbPath = fmt.Sprintf("/event-store/events-%d-%d", os.Getpid(), r.cases)
	for i := range services {
		if err := testclickhouse.CreateDatabase(r.addrs[i], admin, r.dbPath); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := testclickhouse.LoadSchema(r.addrs[0], testclickhouse.Login{User: testclickhouse.SchemaUser, Password: schemaPassword}, r.schema); err != nil {
		r.t.Fatal(err)
	}
	r.must(1, "SYSTEM SYNC DATABASE REPLICA events")
	ctx := context.Background()
	if err := r.js.DeleteStream(ctx, bus.Stream); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
		r.t.Fatal(err)
	}
	if _, err := r.js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.FileStorage, Duplicates: 2 * time.Minute}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) must(replica int, query string) string {
	r.t.Helper()
	answer, err := testclickhouse.Query(r.addrs[replica], admin, nil, query)
	if err != nil {
		r.t.Fatalf("%s on %s: %v", query, services[replica], err)
	}
	return answer
}

// proc is a child process of this test binary.
type proc struct {
	name    string
	cmd     *exec.Cmd
	logPath string
	done    chan struct{}
	// metrics is the address the store serves its metrics on.
	metrics string
}

// storeEnv is a store's environment: the case's timing, short so a case runs in seconds, no
// history declaration, a 2-second loss window so a recorded absence counts within a reading or
// two, and extra, whose entries replace the defaults of the same name.
func (r *rig) storeEnv(extra ...string) []string {
	return append([]string{
		"CLICKHOUSE_URLS=" + r.proxies[0].url() + "," + r.proxies[1].url(),
		"CLICKHOUSE_USER=" + testclickhouse.WriterUser, "CLICKHOUSE_PASSWORD=" + writerPassword,
		"EVENTSTORE_BATCH_WAIT=200ms", "EVENTSTORE_ACK_WAIT=5s", "EVENTSTORE_RECONCILE_EVERY=2s", "EVENTSTORE_RETRY_WAIT=500ms",
		"EVENTSTORE_HISTORY_BEFORE=", "EVENTSTORE_GAP_WINDOW=2s", "EVENTSTORE_LOSS_READ_TIMEOUT=1m",
	}, extra...)
}

// start starts this test binary, or binary, as the child kind with env.
func (r *rig) start(name, binary, kind string, env ...string) *proc {
	r.t.Helper()
	if binary == "" {
		var err error
		if binary, err = os.Executable(); err != nil {
			r.t.Fatal(err)
		}
	}
	p := &proc{name: name, done: make(chan struct{}), metrics: freeAddress(r.t)}
	p.logPath = filepath.Join(r.caseDir, name+".log")
	for n := 2; ; n++ {
		if _, err := os.Stat(p.logPath); errors.Is(err, os.ErrNotExist) {
			break
		}
		p.logPath = filepath.Join(r.caseDir, fmt.Sprintf("%s-%d.log", name, n))
	}
	log, err := os.Create(p.logPath)
	if err != nil {
		r.t.Fatal(err)
	}
	p.cmd = exec.Command(binary, "-test.run=^TestEventStoreProcess$", "-test.v")
	p.cmd.Env = append(append(os.Environ(), "EVENTSTORE_CHILD="+kind, "NATS_URLS="+r.server.URL(), "EVENTSTORE_NKEY_SEED="+r.seeds[kind], "EVENTSTORE_METRICS_ADDR="+p.metrics), r.storeEnv(env...)...)
	p.cmd.Stdout, p.cmd.Stderr = log, log
	if err := p.cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	go func() {
		_ = p.cmd.Wait()
		_ = log.Close()
		close(p.done)
	}()
	r.procs = append(r.procs, p)
	return p
}

// freeAddress is a loopback address with a port no listener holds now.
func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// metric reads the sample of the series series (a metric's name, with its labels when it has
// any) that p's metrics serve now; false when p serves none, or does not answer.
func (p *proc) metric(series string) (float64, bool) {
	resp, err := http.Get("http://" + p.metrics + "/metrics")
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, false
	}
	for line := range strings.SplitSeq(string(body), "\n") {
		if value, ok := strings.CutPrefix(line, series+" "); ok {
			v, err := strconv.ParseFloat(value, 64)
			return v, err == nil
		}
	}
	return 0, false
}

// serving reports whether p's metrics endpoint answers.
func (p *proc) serving() bool {
	resp, err := http.Get("http://" + p.metrics + "/metrics")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// reconnect opens the rig's admin connection anew, after the NATS server it reached restarted.
func (r *rig) reconnect() {
	r.t.Helper()
	r.nc.Close()
	r.nc = testnats.Connect(r.t, r.server.AdminURL)
	js, err := jetstream.New(r.nc)
	if err != nil {
		r.t.Fatal(err)
	}
	r.js = js
}

func (r *rig) startStore(name string, env ...string) *proc {
	return r.start(name, "", "store", env...)
}

// kill kills p with SIGKILL, as a crash does.
func (p *proc) kill() {
	select {
	case <-p.done:
	default:
		_ = p.cmd.Process.Kill()
	}
	<-p.done
}

func (r *rig) killAll() {
	for _, p := range r.procs {
		p.kill()
	}
	r.procs = nil
	for _, p := range r.proxies {
		if p != nil {
			p.disarm()
		}
	}
}

// sent is a message the case published and the stream sequence the stream stored it at.
type sent struct {
	id  string
	seq uint64
}

// publish publishes n messages tagged tag at rate a second and returns them once all are stored
// in the stream.
func (r *rig) publish(tag string, n int, rate float64) []sent {
	r.t.Helper()
	return r.publishAsync(tag, n, rate, 0)()
}

// publishAsync publishes n captured messages tagged tag at rate a second and, when uncapturedEvery
// is above 0, a message on uncapturedSubject after every uncapturedEvery-th of them, which the
// store reads and does not keep. It returns the captured messages once all are stored in the
// stream.
func (r *rig) publishAsync(tag string, n int, rate float64, uncapturedEvery int) func() []sent {
	done := make(chan []sent, 1)
	errs := make(chan error, 1)
	go func() {
		var out []sent
		tick := time.Duration(float64(time.Second) / rate)
		for i := range n {
			id := fmt.Sprintf("%s-%d", tag, i)
			data := fmt.Appendf(nil, `{"id":%q,"payload":{"project":"ACME","issue_key":"ACME-%d","type":"updated","text":%q}}`, id, i%7, strings.Repeat("x", 200+i%300))
			ack, err := r.publishOne(fmt.Sprintf("notifications.dispatch.issue.ACME-%d.updated", i%7), data, id)
			if err != nil {
				errs <- err
				return
			}
			out = append(out, sent{id: id, seq: ack.Sequence})
			if uncapturedEvery > 0 && i%uncapturedEvery == 0 {
				if _, err := r.publishOne(uncapturedSubject, fmt.Appendf(nil, `{"session":%q}`, id), id+"-uncaptured"); err != nil {
					errs <- err
					return
				}
			}
			time.Sleep(tick)
		}
		done <- out
	}()
	return func() []sent {
		r.t.Helper()
		select {
		case out := <-done:
			return out
		case err := <-errs:
			r.t.Fatalf("publish %s: %v", tag, err)
		case <-time.After(10 * time.Minute):
			r.t.Fatalf("publish %s did not end", tag)
		}
		return nil
	}
}

// publishOne publishes data with the message id id, asking again after an answer that does not
// come: the stream's duplicate window keeps a repeat of one id out.
func (r *rig) publishOne(subject string, data []byte, id string) (*jetstream.PubAck, error) {
	var err error
	for range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		var ack *jetstream.PubAck
		ack, err = r.js.Publish(ctx, subject, data, jetstream.WithMsgID(id))
		cancel()
		if err == nil {
			return ack, nil
		}
	}
	return nil, err
}

// storedIDs counts, on replica, the messages tagged tag that events.bus holds after the readers'
// dedup, by id.
func (r *rig) storedIDs(replica int, tag string) map[string]int {
	r.t.Helper()
	answer := r.must(replica, fmt.Sprintf(`SELECT id, count() FROM (SELECT JSONExtractString(raw, 'id') AS id FROM events.bus WHERE stream = %s LIMIT 1 BY (stream, message_key)) WHERE startsWith(id, %s) GROUP BY id FORMAT TabSeparated`, quote(bus.Stream), quote(tag+"-")))
	counts := map[string]int{}
	for line := range strings.SplitSeq(answer, "\n") {
		if id, n, ok := strings.Cut(line, "\t"); ok {
			counts[id], _ = strconv.Atoi(n)
		}
	}
	return counts
}

// rawRows is the rows events.bus holds for tag on replica before any dedup: above the message
// count when a redelivery stored a batch twice and no merge has collapsed it yet.
func (r *rig) rawRows(replica int, tag string) string {
	return r.must(replica, fmt.Sprintf(`SELECT count() FROM events.bus WHERE stream = %s AND startsWith(JSONExtractString(raw, 'id'), %s)`, quote(bus.Stream), quote(tag+"-")))
}

// missing is the messages of msgs that replica does not hold after dedup, each looked up under its
// own tag.
func (r *rig) missing(replica int, msgs []sent) []sent {
	counts := map[string]map[string]int{}
	var out []sent
	for _, m := range msgs {
		tag := m.id[:strings.LastIndex(m.id, "-")]
		if counts[tag] == nil {
			counts[tag] = r.storedIDs(replica, tag)
		}
		if counts[tag][m.id] == 0 {
			out = append(out, m)
		}
	}
	return out
}

func (r *rig) waitStored(replica int, msgs []sent, timeout time.Duration) {
	r.t.Helper()
	r.until(fmt.Sprintf("%d messages stored on %s", len(msgs), services[replica]), timeout, func() (bool, string) {
		lacking := r.missing(replica, msgs)
		return len(lacking) == 0, fmt.Sprintf("%d missing, first %v", len(lacking), first(lacking))
	})
}

func first(msgs []sent) any {
	if len(msgs) == 0 {
		return nil
	}
	return msgs[0]
}

// gaps is the distinct ranges of events.gaps on replica, one a line: the incarnation's creation
// time in Unix nanoseconds, the stream, the range and the reason. An insert goes to one replica, so
// the reading replica fetches what the other wrote first.
func (r *rig) gaps(replica int) string {
	r.must(replica, "SYSTEM SYNC REPLICA events.gaps LIGHTWEIGHT")
	return r.gapsAsIs(replica)
}

// gapsAsIs reads events.gaps on replica as that replica holds it now, with no sync: for a case
// that stopped a replica's fetches and reads what the lag leaves it.
func (r *rig) gapsAsIs(replica int) string {
	return r.must(replica, `SELECT DISTINCT toUnixTimestamp64Nano(stream_created), stream, first_seq, last_seq, reason
FROM events.gaps ORDER BY 1, 3, 4, 5 FORMAT TabSeparatedRaw`)
}

// lost is the store p's event_store_lost_sequences under reason, once it reports one.
func (r *rig) lost(p *proc, reason streamsink.LostReason) float64 {
	r.t.Helper()
	var n float64
	r.until(fmt.Sprintf("the store to report its loss under %q", reason), time.Minute, func() (bool, string) {
		var ok bool
		n, ok = p.metric(fmt.Sprintf("event_store_lost_sequences{reason=%q}", reason))
		return ok, fmt.Sprintf("%v (%t)", n, ok)
	})
	return n
}

// lostSettles waits until the store p reports want under reason, and answers what it read.
func (r *rig) lostSettles(p *proc, reason streamsink.LostReason, want float64, timeout time.Duration) string {
	r.t.Helper()
	return r.until(fmt.Sprintf("the store to report %v lost under %q", want, reason), timeout, func() (bool, string) {
		n, ok := p.metric(fmt.Sprintf("event_store_lost_sequences{reason=%q}", reason))
		return ok && n == want, fmt.Sprintf("%v (%t)", n, ok)
	})
}

// heal: a range the stream dropped before the store read it is recorded once, as an observation,
// and is no loss until the window has passed. A late write of half of it (as the store's own insert
// landing after its call failed would bring it) leaves the other half, which counts once the
// window has passed; the rest arriving later still takes it out of the count, after it paged.
// Nothing about the loss is written: events.gaps keeps its one row throughout. Controls: a mutant
// that ignores the coverage counts the whole range, and one that ignores the window counts it
// before the window has passed.
func (r *rig) heal() {
	const window = 20 * time.Second
	for _, arm := range []struct {
		name, binary string
	}{
		{"no-coverage", r.mutantBinary("loss-ignores-coverage", lossIgnoresCoverage)},
		{"no-window", r.mutantBinary("loss-ignores-window", lossIgnoresWindow)},
		{"store", ""},
	} {
		r.fresh()
		env := "EVENTSTORE_GAP_WINDOW=" + window.String()
		p := r.start("store-"+arm.name, arm.binary, "store", env)
		stored := r.publish("before-"+arm.name, 20, 100)
		r.waitStored(0, stored, time.Minute)
		r.settled(time.Minute)
		p.kill()
		dropped := r.publish("dropped-"+arm.name, 100, 200)
		stream, err := r.js.Stream(context.Background(), bus.Stream)
		if err != nil {
			r.t.Fatal(err)
		}
		if err := stream.Purge(context.Background(), jetstream.WithPurgeSequence(dropped[len(dropped)-1].seq+1)); err != nil {
			r.t.Fatal(err)
		}
		p = r.start("store-"+arm.name+"-again", arm.binary, "store", env)
		after := r.publish("after-"+arm.name, 5, 100)
		r.waitStored(0, after, time.Minute)
		first, last := dropped[0].seq, dropped[len(dropped)-1].seq
		created := r.streamInfo().Created.UnixNano()
		row := fmt.Sprintf("%d\t%s\t%d\t%d\t%s", created, bus.Stream, first, last, streamsink.LostBelowFirst)
		r.until("the one observation of the dropped range", time.Minute, func() (bool, string) {
			gaps := r.gaps(0)
			return gaps == row, gaps
		})
		found := time.Now()
		late := func(from, to uint64) {
			r.must(0, fmt.Sprintf(`INSERT INTO events.bus (stream, stream_created, stream_seq, subject, published_at, written_at, raw)
SELECT %s, fromUnixTimestamp64Nano(%d, 'UTC'), number, %s, now64(9), now64(3), concat('late ', toString(number))
FROM numbers(%d, %d) SETTINGS async_insert = 0`, quote(bus.Stream), created, quote(liveSubject), from, to-from+1))
		}
		half := first + 49
		late(first, half)
		switch arm.name {
		case "no-window":
			got := r.lostSettles(p, streamsink.LostBelowFirst, float64(last-half), window/2)
			r.note("control: a store that ignores the window counted %s within %s of the observation", got, time.Since(found).Round(time.Second))
			continue
		case "no-coverage":
			got := r.lostSettles(p, streamsink.LostBelowFirst, float64(last-first+1), 2*window)
			r.note("control: a store that ignores the coverage counted %s, though %d of the range are stored", got, half-first+1)
			continue
		}
		// Before the window: nothing, though the observation is there.
		if n := r.lost(p, streamsink.LostBelowFirst); n != 0 && time.Since(found) < window/2 {
			r.t.Fatalf("the store counted %v lost %s after the observation, inside the %s window", n, time.Since(found).Round(time.Second), window)
		}
		got := r.lostSettles(p, streamsink.LostBelowFirst, float64(last-half), 2*window)
		if took := time.Since(found); took < window-2*time.Second {
			r.t.Fatalf("the half still missing counted after %s, inside the %s window", took.Round(time.Second), window)
		}
		late(half+1, last)
		cleared := r.lostSettles(p, streamsink.LostBelowFirst, 0, time.Minute)
		if gaps := r.gaps(0); gaps != row {
			r.t.Fatalf("events.gaps changed to %q, want its one observation %q unchanged", gaps, row)
		}
		r.note("the dropped range %d..%d: one observation; a late write of %d of them, then %s lost once the %s window had passed; the rest arriving later took it to %s; events.gaps kept its one row", first, last, half-first+1, got, window, cleared)
	}
}

// gapRow is one observation of events.gaps the case writes by hand, with its age in hours.
type gapRow struct {
	created     int64
	first, last uint64
	reason      streamsink.LostReason
	hoursAgo    int
}

// gap-ages: the store's own reading, over observations, coverage and waivers it did not write.
// Each observation is an insert of its own, so it sits in a part of its own; merges are stopped,
// then forced, and the count must not move. The fixture is built so each wrong rule gives another
// number: the latest finding of a range used instead of the earliest, the window ignored, the
// waivers ignored, overlapping ranges summed instead of unioned. Each is a mutant control.
func (r *rig) gapAges() {
	const created, other = 1700000000000000000, 1800000000000000000
	del := streamsink.LostDeleted
	rows := []gapRow{
		{created, 1, 10, del, 2}, {created, 1, 10, del, 0}, // found twice: the earliest counts
		{created, 6, 15, del, 0}, // young: only 1-10 of 1-15 counts
		{created, 21, 30, del, 2},
		{created, 41, 50, del, 2}, {created, 45, 55, del, 2}, // overlapping: 41-55 once
		{other, 1, 10, del, 2}, // another incarnation, counted apart
		{created, 201, 203, streamsink.LostBeforeFirstRead, 2},
	}
	// 1-10 (10) + 21-30 less the stored 24-27 and the waived 29-30 (4) + 41-55 (15) + other's 1-10 (10).
	const want = 39
	for _, arm := range []struct {
		name, binary string
		want         float64
	}{
		{"store", "", want},
		{"latest-finding", r.mutantBinary("loss-latest-finding", lossLatestFinding), want - 10},
		{"no-window", r.mutantBinary("loss-ignores-window", lossIgnoresWindow), want + 5},
		{"no-waivers", r.mutantBinary("loss-ignores-waivers", lossIgnoresWaivers), want + 2},
		{"summed", r.mutantBinary("loss-sums-overlaps", lossSumsOverlaps), want + 6},
	} {
		r.fresh()
		for i := range services {
			r.must(i, "SYSTEM STOP MERGES events.gaps")
		}
		for _, row := range rows {
			r.must(1, fmt.Sprintf(`INSERT INTO events.gaps (stream, stream_created, first_seq, last_seq, reason, found_at)
SETTINGS async_insert = 0
VALUES (%s, fromUnixTimestamp64Nano(%d, 'UTC'), %d, %d, %s, now64(3) - toIntervalHour(%d))`, quote(bus.Stream), row.created, row.first, row.last, quote(string(row.reason)), row.hoursAgo))
		}
		r.must(1, fmt.Sprintf(`INSERT INTO events.gaps_accepted (stream, stream_created, first_seq, last_seq, accepted_at, note)
SETTINGS async_insert = 0
VALUES (%s, fromUnixTimestamp64Nano(%d, 'UTC'), 29, 40, now64(3), 'the live acceptance waives 29-40')`, quote(bus.Stream), created))
		r.must(1, fmt.Sprintf(`INSERT INTO events.bus (stream, stream_created, stream_seq, subject, published_at, written_at, raw)
SELECT %s, fromUnixTimestamp64Nano(%d, 'UTC'), number, %s, now64(9), now64(3), toString(number)
FROM numbers(24, 4) SETTINGS async_insert = 0`, quote(bus.Stream), created, quote(liveSubject)))
		p := r.start("store-"+arm.name, arm.binary, "store", "EVENTSTORE_GAP_WINDOW=1h")
		got := r.lostSettles(p, del, arm.want, 2*time.Minute)
		if arm.name != "store" {
			r.note("control %s: %s, where the store reads %d", arm.name, got, want)
			continue
		}
		history := r.lostSettles(p, streamsink.LostBeforeFirstRead, 3, time.Minute)
		parts := r.must(1, "SELECT count() FROM system.parts WHERE database = 'events' AND table = 'gaps' AND active")
		for i := range services {
			r.must(i, "SYSTEM START MERGES events.gaps")
		}
		r.must(1, "OPTIMIZE TABLE events.gaps FINAL")
		r.must(0, "SYSTEM SYNC REPLICA events.gaps")
		merged := r.must(1, "SELECT count() FROM system.parts WHERE database = 'events' AND table = 'gaps' AND active")
		rowsAfter := r.must(1, "SELECT count() FROM events.gaps")
		if strings.TrimSpace(rowsAfter) != strconv.Itoa(len(rows)) {
			r.t.Fatalf("after a forced merge events.gaps holds %s rows, want all %d observations", rowsAfter, len(rows))
		}
		time.Sleep(5 * time.Second)
		again := r.lostSettles(p, del, want, time.Minute)
		r.note("the store counts %s under %q and %s as history, over %s parts of events.gaps; after a forced merge into %s part(s), all %s observations remain and it still counts %s", got, del, history, strings.TrimSpace(parts), strings.TrimSpace(merged), strings.TrimSpace(rowsAfter), again)
	}
}

func (r *rig) streamInfo() *jetstream.StreamInfo {
	r.t.Helper()
	s, err := r.js.Stream(context.Background(), bus.Stream)
	if err != nil {
		r.t.Fatal(err)
	}
	return s.CachedInfo()
}

// ackFloor is the store's durable's acknowledgement floor; 0 before the store has made it.
func (r *rig) ackFloor() uint64 {
	r.t.Helper()
	c, err := r.js.Consumer(context.Background(), bus.Stream, natsgrant.EventStoreDurable)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return 0
	}
	if err != nil {
		r.t.Fatal(err)
	}
	info, err := c.Info(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return info.AckFloor.Stream
}

// uncovered is what the store's own coverage read answers for the stream's sequences up to the
// consumer's acknowledgement floor, read as the test's admin.
func (r *rig) uncovered() []streamsink.Range {
	r.t.Helper()
	info := r.streamInfo()
	floor := r.ackFloor()
	if floor == 0 {
		return nil
	}
	ch := newClickhouse([]string{r.addrs[0]}, admin.User, admin.Password, captured)
	holes, err := ch.Uncovered(context.Background(), streamsink.Stream{Name: bus.Stream, Created: info.Created}, streamsink.Range{First: 1, Last: floor})
	if err != nil {
		r.t.Fatal(err)
	}
	return holes
}

// settled waits until the consumer has acknowledged the stream's last sequence and the store
// accounts for every sequence up to it.
func (r *rig) settled(timeout time.Duration) {
	r.t.Helper()
	r.until("every sequence acknowledged and accounted for", timeout, func() (bool, string) {
		last, floor := r.streamInfo().State.LastSeq, r.ackFloor()
		holes := r.uncovered()
		return floor == last && len(holes) == 0, fmt.Sprintf("last sequence %d, acknowledgement floor %d, uncovered %v", last, floor, holes)
	})
}

func quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// kills is k-no-loss: three rounds of 1,000 captured messages at 100 a second, with an uncaptured
// one after every fourth, each round killing the store four times while it publishes: with an
// events.bus insert held before ClickHouse sees it; held after ClickHouse committed it, before the
// events.bus_accounted insert; with that insert held after ClickHouse committed it, before the
// acknowledgement; and once at a random moment. Every message is then stored exactly once after
// dedup, a binary message byte for byte, no gap row is written, and every sequence is accounted
// for.
func (r *rig) kills() {
	for round := 1; round <= 3; round++ {
		r.fresh()
		tag := fmt.Sprintf("kill%d", round)
		wait := r.publishAsync(tag, 1000, 100, 4)
		for _, point := range []struct{ table, when string }{{"bus", "before"}, {"bus", "after"}, {"bus_accounted", "after"}} {
			r.proxies[0].arm(point.table, point.when)
			p := r.startStore(fmt.Sprintf("killed-%s-%s", point.when, point.table))
			status := r.proxies[0].waitHeld(r.t, time.Minute)
			p.kill()
			r.note("round %d: killed with the %s insert held %s ClickHouse (ClickHouse answered %d), acknowledgement floor %d of stream sequence %d", round, point.table, point.when, status, r.ackFloor(), r.streamInfo().State.LastSeq)
		}
		p := r.startStore("killed-at-random")
		time.Sleep(time.Duration(500+rand.IntN(2500)) * time.Millisecond)
		p.kill()
		r.note("round %d: killed at a random moment, acknowledgement floor %d of stream sequence %d", round, r.ackFloor(), r.streamInfo().State.LastSeq)
		r.startStore("store")
		msgs := wait()
		binaryData := []byte{0, 0xff, '\n', '"', '\\'}
		ack, err := r.publishOne(liveSubject, binaryData, tag+"-binary")
		if err != nil {
			r.t.Fatal(err)
		}
		r.waitStored(0, msgs, 2*time.Minute)
		r.settled(2 * time.Minute)
		counts := r.storedIDs(0, tag)
		for _, m := range msgs {
			if counts[m.id] != 1 {
				r.t.Fatalf("round %d: %s is read %d times after dedup, want once", round, m.id, counts[m.id])
			}
		}
		got := r.must(0, fmt.Sprintf("SELECT hex(raw) FROM events.bus WHERE stream = %s AND stream_seq = %d LIMIT 1 BY (stream, message_key)", quote(bus.Stream), ack.Sequence))
		if !strings.EqualFold(got, hex.EncodeToString(binaryData)) {
			r.t.Fatalf("round %d: the binary message is stored as %q, want %X", round, got, binaryData)
		}
		if gaps := r.gaps(0); gaps != "" {
			r.t.Fatalf("round %d: gap rows with nothing lost: %s", round, gaps)
		}
		r.note("round %d: each of the 1,000 messages stored once after dedup (%s rows before dedup now, %s rows written to events.bus by its inserts, system.part_log), the binary message byte for byte, no gap row, every sequence up to %d accounted for", round, r.rawRows(0, tag), r.rowsWritten(), ack.Sequence)
	}
}

// rowsWritten is the rows the inserts into the case's events.bus wrote on the first replica, as
// system.part_log counts each new part: above the message count when a redelivery stored a batch
// again.
func (r *rig) rowsWritten() string {
	r.must(0, "SYSTEM FLUSH LOGS")
	return r.must(0, "SELECT sum(rows) FROM system.part_log WHERE database = 'events' AND table = 'bus' AND event_type = 'NewPart' AND table_uuid = (SELECT uuid FROM system.tables WHERE database = 'events' AND name = 'bus')")
}

// killsControl: a store mutated to acknowledge each batch before its insert, with no reconciler,
// loses the batch a kill interrupts before its insert. The same mutation with the reconciler loses
// nothing: the reconciler reads the acknowledged, unaccounted sequences again.
func (r *rig) killsControl() {
	blind := r.mutantBinary("ack-first-no-reconciler", ackFirst, noReconciler)
	reconciling := r.mutantBinary("ack-first", ackFirst)
	r.fresh()
	wait := r.publishAsync("control", 1000, 100, 0)
	r.proxies[0].arm("bus", "before")
	p := r.start("mutant-killed-before-its-insert", blind, "store")
	r.proxies[0].waitHeld(r.t, time.Minute)
	p.kill()
	r.start("mutant", blind, "store")
	msgs := wait()
	r.until("the mutant to acknowledge the stream's last sequence", 2*time.Minute, func() (bool, string) {
		last, floor := r.streamInfo().State.LastSeq, r.ackFloor()
		return floor == last, fmt.Sprintf("floor %d of %d", floor, last)
	})
	time.Sleep(3 * time.Second)
	lost := r.missing(0, msgs)
	if len(lost) == 0 {
		r.t.Fatal("the mutant that acknowledges before its insert lost nothing across its kill: the kills case cannot fail")
	}
	r.note("control: a store that acknowledges before its insert, with no reconciler, killed with its insert held: %d of 1,000 messages lost, stream sequences %d..%d among them", len(lost), lost[0].seq, lost[len(lost)-1].seq)
	r.killAll()
	r.start("mutant-reconciling", reconciling, "store")
	r.waitStored(0, msgs, 2*time.Minute)
	r.note("control: the same mutation with the reconciler stored the %d lost messages again from the stream; nothing missing", len(lost))
}

// A mutation replaces the one occurrence of from in file, a path from this package's directory,
// with to.
type mutation struct{ file, from, to string }

const runGo = "../../streamsink/run.go"

var (
	// ackFirst acknowledges each batch before Apply.
	ackFirst = mutation{runGo, "\tif err := r.sink.Apply(ctx, b); err != nil {\n", "\tfor _, m := range got {\n\t\t_ = m.Ack()\n\t}\n\tif err := r.sink.Apply(ctx, b); err != nil {\n"}
	// noReconciler never reconciles.
	noReconciler = mutation{runGo, "\t\t(&reconciler{js: js, c: c, sink: sink, log: log}).loop(ctx)\n", "\t\t<-ctx.Done()\n"}
	// sequentialQuorum inserts with the earlier version's quorum of both replicas.
	sequentialQuorum = mutation{"clickhouse.go", "\t\t\"async_insert\": {\"0\"},\n", "\t\t\"async_insert\": {\"0\"},\n\t\t\"insert_quorum\": {\"2\"}, \"insert_quorum_parallel\": {\"0\"}, \"insert_quorum_timeout\": {\"60000\"},\n"}
	// noSync reads the reconciler's coverage without syncing the replica it reads.
	noSync = mutation{"clickhouse.go", "\t\tif err := c.syncTables(ctx, base, syncedTables...); err != nil {\n", "\t\tif err := error(nil); err != nil {\n"}
	// foregroundConnect waits for NATS when the store starts, as the earlier version did.
	foregroundConnect = mutation{"main.go", ", bus.WithConnectInBackground())\n", ")\n"}
	// keepSequential reads the coverage with select_sequential_consistency, as the earlier version
	// did.
	keepSequential = mutation{"clickhouse.go", "\tparams.Set(\"short_circuit_function_evaluation\", \"force_enable\")\n", "\tparams.Set(\"short_circuit_function_evaluation\", \"force_enable\")\n\tparams.Set(\"select_sequential_consistency\", \"1\")\n"}
	// lossIgnoresCoverage counts every observed range, as if the store held none of it.
	lossIgnoresCoverage = mutation{"lossread.go", "intersectRanges(ranges, holes)", "intersectRanges(ranges, append(holes[:0:0], ranges...))"}
	// lossIgnoresWindow counts a range as soon as it is observed.
	lossIgnoresWindow = mutation{"lossread.go", "\tcutoff := time.Now().Add(-window).UnixMilli()\n", "\tcutoff := time.Now().Add(window).UnixMilli()\n"}
	// lossLatestFinding ages a range from its latest observation instead of its earliest.
	lossLatestFinding = mutation{"lossread.go", "toUnixTimestamp64Milli(min(found_at)) AS found_ms", "toUnixTimestamp64Milli(max(found_at)) AS found_ms"}
	// lossIgnoresWaivers subtracts no waiver.
	lossIgnoresWaivers = mutation{"lossread.go", "\t\twaived := unionRanges(waivers[inc])\n", "\t\twaived := unionRanges(waivers[incarnation{}])\n"}
	// lossSumsOverlaps sorts a reason's ranges without merging them, so an overlap counts twice.
	lossSumsOverlaps = mutation{"lossread.go", "\t\teligible[k] = unionRanges(ranges)\n", "\t\teligible[k] = slices.SortedFunc(slices.Values(ranges), func(a, b streamsink.Range) int { return cmp.Compare(a.First, b.First) })\n"}
)

// mutantBinary builds this test binary with the mutations made, once per name.
func (r *rig) mutantBinary(name string, mutations ...mutation) string {
	r.t.Helper()
	dir := filepath.Join(r.root, "mutant-"+name)
	binary := filepath.Join(dir, "mutant.test")
	if _, err := os.Stat(binary); err == nil {
		return binary
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	mutated := map[string]string{}
	for _, m := range mutations {
		source, err := filepath.Abs(m.file)
		if err != nil {
			r.t.Fatal(err)
		}
		text, ok := mutated[source]
		if !ok {
			raw, err := os.ReadFile(source)
			if err != nil {
				r.t.Fatal(err)
			}
			text = string(raw)
		}
		if n := strings.Count(text, m.from); n != 1 {
			r.t.Fatalf("%s holds %q %d times, want once: the mutant %s cannot be built", m.file, m.from, n, name)
		}
		mutated[source] = strings.Replace(text, m.from, m.to, 1)
	}
	replace := map[string]string{}
	for source, text := range mutated {
		copied := filepath.Join(dir, filepath.Base(source))
		if err := os.WriteFile(copied, []byte(text), 0o644); err != nil {
			r.t.Fatal(err)
		}
		replace[source] = copied
	}
	overlay, _ := json.Marshal(map[string]any{"Replace": replace})
	if err := os.WriteFile(filepath.Join(dir, "overlay.json"), overlay, 0o644); err != nil {
		r.t.Fatal(err)
	}
	out, err := exec.Command("go", "test", "-c", "-tags", "eventstorelive", "-overlay", filepath.Join(dir, "overlay.json"), "-o", binary, ".").CombinedOutput()
	if err != nil {
		r.t.Fatalf("build the mutant %s: %v\n%s", name, err, out)
	}
	return binary
}

// noLoss fails the case when p's loss reading counts any sequence under a paging reason, or a gap
// row exists on replica.
func (r *rig) noLoss(p *proc, replica int, what string) {
	r.t.Helper()
	for _, reason := range []streamsink.LostReason{streamsink.LostBelowFirst, streamsink.LostDeleted} {
		if lost := r.lost(p, reason); lost != 0 {
			r.t.Fatalf("%s: %v sequences counted lost for %q", what, lost, reason)
		}
	}
	if gaps := r.gaps(replica); gaps != "" {
		r.t.Fatalf("%s: gap rows %s", what, gaps)
	}
}

// replicaDown: an insert returns once one replica holds it, so with the second replica stopped
// the store goes on storing. The 100 messages published while it is down are stored on the first
// within a minute and acknowledged, the lag falls to none, and no sequence is counted lost; once
// the second is back it holds all 100, each once after dedup.
func (r *rig) replicaDown() {
	r.fresh()
	p := r.startStore("store")
	warm := r.publish("warm", 10, 50)
	r.waitStored(0, warm, time.Minute)
	r.settled(time.Minute)
	if err := r.stack.Stop("second"); err != nil {
		r.t.Fatal(err)
	}
	stopped := time.Now()
	msgs := r.publish("down", 100, 50)
	r.waitStored(0, msgs, time.Minute)
	r.until("every message acknowledged and the lag at none with the second replica down", time.Minute, func() (bool, string) {
		floor := r.ackFloor()
		lag, ok := p.metric("event_store_lag_messages")
		return floor >= msgs[len(msgs)-1].seq && ok && lag == 0, fmt.Sprintf("floor %d, lag %v (%t)", floor, lag, ok)
	})
	took := time.Since(stopped)
	r.noLoss(p, 0, "with the second replica down")
	if err := r.stack.Start("second"); err != nil {
		r.t.Fatal(err)
	}
	r.attach(1)
	r.waitStored(1, msgs, 3*time.Minute)
	for i := range services {
		for id, n := range r.storedIDs(i, "down") {
			if n != 1 {
				r.t.Fatalf("%s is read %d times after dedup on %s, want once", id, n, services[i])
			}
		}
	}
	r.settled(2 * time.Minute)
	r.noLoss(p, 0, "after the second replica came back")
	r.note("with the second replica stopped, the 100 messages (sequences %d..%d) were stored on the first, acknowledged and the lag at none %s after the stop; no sequence counted lost; once the second was back both held all 100, each once after dedup", msgs[0].seq, msgs[len(msgs)-1].seq, took.Round(time.Second))
}

// replicaStalls: the first replica accepts connections and never answers (its proxy stalls), so
// each insert moves to the second within the insert timeout, and every later request starts there:
// 100 messages are stored on the second within a minute of the stall.
func (r *rig) replicaStalls() {
	r.fresh()
	r.startStore("store")
	warm := r.publish("warm", 10, 50)
	r.waitStored(0, warm, time.Minute)
	r.settled(time.Minute)
	r.proxies[0].stall()
	stalled := time.Now()
	msgs := r.publish("stalled", 100, 50)
	r.waitStored(1, msgs, time.Minute)
	r.until("every message acknowledged with the first replica stalled", time.Minute, func() (bool, string) {
		floor := r.ackFloor()
		return floor >= msgs[len(msgs)-1].seq, fmt.Sprintf("floor %d", floor)
	})
	r.note("with the first replica's proxy stalled, the 100 messages were stored on the second and acknowledged %s after the stall (the insert timeout is %s)", time.Since(stalled).Round(time.Second), insertTimeout)
}

// replicaDownControl: a store mutated to insert with the earlier version's quorum of both
// replicas pauses with the second replica stopped: the acknowledgement floor holds and the lag
// rises to every message published, so replicaDown's check can fail.
func (r *rig) replicaDownControl() {
	mutant := r.mutantBinary("sequential-quorum", sequentialQuorum)
	r.fresh()
	p := r.start("store-sequential-quorum", mutant, "store")
	warm := r.publish("warm", 10, 50)
	r.waitStored(0, warm, time.Minute)
	r.settled(time.Minute)
	if err := r.stack.Stop("second"); err != nil {
		r.t.Fatal(err)
	}
	before := r.ackFloor()
	msgs := r.publish("down", 100, 50)
	r.until("the mutant's lag to count every message published since the stop", 3*time.Minute, func() (bool, string) {
		lag, ok := p.metric("event_store_lag_messages")
		return ok && lag >= float64(len(msgs)), fmt.Sprintf("lag %v (%t)", lag, ok)
	})
	floor := r.ackFloor()
	if err := r.stack.Start("second"); err != nil {
		r.t.Fatal(err)
	}
	r.attach(1)
	if floor >= msgs[0].seq {
		r.t.Fatalf("control: the quorum-2 mutant moved the floor from %d to %d with the second replica down: the case cannot tell the quorums apart", before, floor)
	}
	r.waitStored(1, msgs, 3*time.Minute)
	r.note("control: a store inserting with a quorum of both replicas paused with the second stopped: floor held at %d (the 100 are sequences %d..%d), lag rose to 100", floor, msgs[0].seq, msgs[len(msgs)-1].seq)
}

// laggingReplica: the second replica lags (its fetches stopped), so it lacks 100 messages the
// store wrote to the first, which the stream then drops. A store that reads the second first
// (CLICKHOUSE_URLS in that order) and is mutated to read the coverage without the sync records a
// gap row on it: a false loss, which proves the case can fail. The store with the sync records
// none: its sync on the second does not finish, and it reads the first instead, which holds them.
func (r *rig) laggingReplica() {
	noSyncBinary := r.mutantBinary("no-sync", noSync)
	for _, arm := range []struct {
		name, binary string
		falseLoss    bool
	}{{"no-sync", noSyncBinary, true}, {"store", "", false}} {
		r.fresh()
		writer := r.startStore("writer")
		warm := r.publish("warm-"+arm.name, 10, 50)
		r.waitStored(0, warm, time.Minute)
		r.waitStored(1, warm, time.Minute)
		r.settled(time.Minute)
		for _, table := range syncedTables {
			r.must(1, "SYSTEM STOP FETCHES "+table)
		}
		lagged := r.publish("lagged-"+arm.name, 100, 100)
		r.waitStored(0, lagged, time.Minute)
		r.settled(time.Minute)
		if n := len(r.storedIDs(1, "lagged-"+arm.name)); n != 0 {
			r.t.Fatalf("control: the second replica holds %d of the lagged messages: it does not lag", n)
		}
		writer.kill()
		stream, err := r.js.Stream(context.Background(), bus.Stream)
		if err != nil {
			r.t.Fatal(err)
		}
		if err := stream.Purge(context.Background(), jetstream.WithPurgeSequence(lagged[len(lagged)-1].seq+1)); err != nil {
			r.t.Fatal(err)
		}
		reader := r.start("reader-"+arm.name, arm.binary, "store", "CLICKHOUSE_URLS="+r.proxies[1].url()+","+r.proxies[0].url())
		if arm.falseLoss {
			got := r.until("the no-sync mutant to record a false gap row on the lagging replica", time.Minute, func() (bool, string) {
				gaps := r.gapsAsIs(1)
				return strings.Contains(gaps, string(streamsink.LostBelowFirst)), gaps
			})
			r.note("control: without the sync, the store reading the lagging replica recorded %q, though the first replica holds those messages", got)
			continue
		}
		r.until("a pass of the reader with the sync to end", time.Minute, func() (bool, string) {
			at, ok := reader.metric("event_store_lag_reported_timestamp_seconds")
			return ok && at > 0, fmt.Sprintf("%v (%t)", at, ok)
		})
		time.Sleep(3 * syncTimeout)
		r.noLoss(reader, 0, "the store with the sync, reading the lagging replica first")
		if gaps := r.gapsAsIs(1); gaps != "" {
			r.t.Fatalf("the store with the sync recorded on the lagging replica: %s", gaps)
		}
		for _, table := range syncedTables {
			r.must(1, "SYSTEM START FETCHES "+table)
		}
		r.waitStored(1, lagged, 2*time.Minute)
		r.note("with the sync, the store reading the lagging replica first recorded no loss over %s, and the replica caught up once its fetches started", 3*syncTimeout)
	}
}

// sequentialConsistency: one insert with a quorum of both replicas, then the store's inserts into
// one replica and a merge, leave ClickHouse's last quorum part older than the merged part, so a
// read with select_sequential_consistency sees none of the store's rows (found by Test979). The
// store's coverage read carries no such setting: after its 100 messages are merged and the stream
// drops them, it records no loss. Control: a store mutated to read with the setting records a
// false gap row.
func (r *rig) sequentialConsistency() {
	keep := r.mutantBinary("sequential-consistency", keepSequential)
	for _, arm := range []struct {
		name, binary string
		falseLoss    bool
	}{{"sequential-consistency", keep, true}, {"store", "", false}} {
		r.fresh()
		r.must(0, "INSERT INTO events.bus (stream, stream_created, stream_seq, subject, published_at, written_at, raw) SETTINGS insert_quorum = 2, insert_quorum_parallel = 0, async_insert = 0 VALUES ('OTHER', now64(9), 1, 'notifications.legion.other', now64(9), now64(3), 'one quorum part')")
		writer := r.startStore("writer")
		msgs := r.publish("merged-"+arm.name, 100, 100)
		r.waitStored(0, msgs, time.Minute)
		r.settled(time.Minute)
		writer.kill()
		r.must(0, "OPTIMIZE TABLE events.bus FINAL")
		stream, err := r.js.Stream(context.Background(), bus.Stream)
		if err != nil {
			r.t.Fatal(err)
		}
		if err := stream.Purge(context.Background(), jetstream.WithPurgeSequence(msgs[len(msgs)-1].seq+1)); err != nil {
			r.t.Fatal(err)
		}
		reader := r.start("reader-"+arm.name, arm.binary, "store")
		if arm.falseLoss {
			got := r.until("the mutant reading with sequential consistency to record a false gap row", time.Minute, func() (bool, string) {
				gaps := r.gaps(0)
				return strings.Contains(gaps, string(streamsink.LostBelowFirst)), gaps
			})
			r.note("control: reading the coverage with select_sequential_consistency after a quorum-2 insert, the store's inserts and a merge recorded %q, though the table holds those messages", got)
			continue
		}
		r.until("a pass of the reader to start", time.Minute, func() (bool, string) {
			at, ok := reader.metric("event_store_lag_reported_timestamp_seconds")
			return ok && at > 0, fmt.Sprintf("%v (%t)", at, ok)
		})
		time.Sleep(10 * time.Second)
		r.noLoss(reader, 0, "after a quorum-2 insert, the store's inserts and a merge")
		r.note("after a quorum-2 insert, the store's inserts and a merge, with the stream no longer holding the 100 messages, the store recorded no loss")
	}
}

// natsDownAtStart: the store started while NATS is down keeps running and serves its metrics; once
// NATS is back it makes its durable and stores what is published. Control: a store mutated to wait
// for NATS at its start, as the earlier version did, exits.
func (r *rig) natsDownAtStart() {
	foreground := r.mutantBinary("foreground-connect", foregroundConnect)
	r.fresh()
	r.server.Stop(r.t)
	running := false
	defer func() {
		if !running {
			r.server.Start(r.t)
			r.reconnect()
		}
	}()
	mutant := r.start("store-foreground-connect", foreground, "store")
	select {
	case <-mutant.done:
	case <-time.After(time.Minute):
		r.t.Fatal("control: the store that waits for NATS at its start did not exit within a minute of NATS being down")
	}
	r.note("control: the store that waits for NATS at its start exited (log %s)", mutant.logPath)
	p := r.startStore("store")
	time.Sleep(30 * time.Second)
	select {
	case <-p.done:
		r.t.Fatalf("the store exited while NATS was down; its log is %s", p.logPath)
	default:
	}
	if !p.serving() {
		r.t.Fatal("the store serves no metrics while NATS is down")
	}
	r.server.Start(r.t)
	running = true
	r.reconnect()
	msgs := r.publish("after", 10, 50)
	r.waitStored(0, msgs, 2*time.Minute)
	r.note("the store started with NATS down kept running and serving metrics for 30 s, and stored the messages published once NATS was back")
}

// historySetting: a first deploy over a stream the store has never read, which starts at sequence
// 51. With EVENTSTORE_HISTORY_BEFORE set to the stream's creation time and first sequence, as
// `nats stream info` reads them, the one gap row is 1-50 under the history reason, counted there
// and under no paging reason, and the refusal gauge is 0. With it unset, the row is 1-50 below the
// stream's first sequence, counted under that paging reason. The deployment's alert pages on every
// reason but streamsink.LostBeforeFirstRead.
func (r *rig) historySetting() {
	for _, declared := range []bool{true, false} {
		r.fresh()
		early := r.publish(fmt.Sprintf("early-%t", declared), 100, 200)
		stream, err := r.js.Stream(context.Background(), bus.Stream)
		if err != nil {
			r.t.Fatal(err)
		}
		if err := stream.Purge(context.Background(), jetstream.WithPurgeSequence(early[50].seq)); err != nil {
			r.t.Fatal(err)
		}
		info := r.streamInfo()
		var env []string
		wantReason := streamsink.LostBelowFirst
		if declared {
			env = append(env, fmt.Sprintf("EVENTSTORE_HISTORY_BEFORE=%s/%d", info.Created.UTC().Format(time.RFC3339Nano), info.State.FirstSeq))
			wantReason = streamsink.LostBeforeFirstRead
		}
		p := r.startStore(fmt.Sprintf("store-declared-%t", declared), env...)
		r.waitStored(0, early[50:], time.Minute)
		r.settled(time.Minute)
		want := fmt.Sprintf("%d\t%s\t1\t%d\t%s", info.Created.UnixNano(), bus.Stream, info.State.FirstSeq-1, wantReason)
		r.until("the first deploy's one gap row", time.Minute, func() (bool, string) {
			gaps := r.gaps(0)
			return gaps == want, gaps
		})
		wantPaging, wantHistory := float64(info.State.FirstSeq-1), float64(0)
		if declared {
			wantPaging, wantHistory = 0, float64(info.State.FirstSeq-1)
		}
		var paging, history, refused float64
		r.until("the loss reading of the first deploy", time.Minute, func() (bool, string) {
			paging = 0
			for _, reason := range []streamsink.LostReason{streamsink.LostBelowFirst, streamsink.LostDeleted} {
				n, _ := p.metric(fmt.Sprintf("event_store_lost_sequences{reason=%q}", reason))
				paging += n
			}
			history, _ = p.metric(fmt.Sprintf("event_store_lost_sequences{reason=%q}", streamsink.LostBeforeFirstRead))
			var ok bool
			refused, ok = p.metric("event_store_history_setting_refused")
			return paging == wantPaging && history == wantHistory && ok && refused == 0, fmt.Sprintf("paging %v, history %v, refused %v (%t)", paging, history, refused, ok)
		})
		r.note("declared %t: one gap row %q; %v sequences under paging reasons and %v as history; refusal gauge 0", declared, want, paging, history)
	}
}

// purge: the stream drops 50 messages before the store reads them; the reconciler records exactly
// that range in events.gaps, and every message the stream still held is stored. Control: with the
// reconciler off, the same loss leaves no gap row.
func (r *rig) purge() {
	r.fresh()
	p := r.startStore("store")
	stored := r.publish("before", 100, 100)
	r.waitStored(0, stored, time.Minute)
	r.settled(time.Minute)
	p.kill()
	dropped := r.publish("dropped", 100, 200)
	stream, err := r.js.Stream(context.Background(), bus.Stream)
	if err != nil {
		r.t.Fatal(err)
	}
	keepFrom := dropped[50].seq
	if err := stream.Purge(context.Background(), jetstream.WithPurgeSequence(keepFrom)); err != nil {
		r.t.Fatal(err)
	}
	r.start("store-no-reconciler", r.mutantBinary("no-reconciler", noReconciler), "store")
	after := r.publish("after", 10, 100)
	r.waitStored(0, append(append([]sent{}, dropped[50:]...), after...), time.Minute)
	time.Sleep(5 * time.Second)
	if gaps := r.gaps(0); gaps != "" {
		r.t.Fatalf("control: gap rows with the reconciler off: %s", gaps)
	}
	r.note("control: with no reconciler, sequences %d..%d purged before the store read them, and no gap row after 5 s", dropped[0].seq, keepFrom-1)
	r.killAll()
	p = r.startStore("store")
	want := fmt.Sprintf("%d\t%s\t%d\t%d\t%s", r.streamInfo().Created.UnixNano(), bus.Stream, dropped[0].seq, keepFrom-1, streamsink.LostBelowFirst)
	got := r.until("the purge's one gap row", time.Minute, func() (bool, string) {
		gaps := r.gaps(0)
		return gaps == want, gaps
	})
	r.settled(time.Minute)
	if lacking := r.missing(0, stored); len(lacking) != 0 {
		r.t.Fatalf("stored messages lost: %v", lacking)
	}
	counted := r.lostSettles(p, streamsink.LostBelowFirst, float64(keepFrom-dropped[0].seq), time.Minute)
	r.note("the stream purged sequences %d..%d before the store read them: one gap row %q, counted %s lost once the 2 s window passed; every message the stream still held stored", dropped[0].seq, keepFrom-1, got, counted)
	// A restore that brings back an older events.gaps, here an empty one, brings back the hole: the
	// row is what accounts for the range, so the reconciler records it again, and the loss counts
	// again a window after that.
	truncated := time.Now()
	r.must(0, "TRUNCATE TABLE events.gaps SYNC")
	r.until("the gap row recorded again after events.gaps lost it", time.Minute, func() (bool, string) {
		gaps := r.gaps(0)
		return gaps == want, gaps
	})
	// The count that follows must come from a reading of the new observation, not the old one's:
	// the row was found after the truncate, and the reading completed a window after that.
	foundMs, err := strconv.ParseInt(strings.TrimSpace(r.must(0, "SELECT toUnixTimestamp64Milli(min(found_at)) FROM events.gaps")), 10, 64)
	if err != nil || foundMs < truncated.UnixMilli() {
		r.t.Fatalf("the recorded-again row was found at %d (%v), before the truncate at %d", foundMs, err, truncated.UnixMilli())
	}
	r.until("a reading of the new observation a window after it was found", time.Minute, func() (bool, string) {
		at := r.lostReadingTime(p)
		return at > float64(foundMs+2000), fmt.Sprintf("reading at %v, found at %d", at, foundMs)
	})
	again := r.lostSettles(p, streamsink.LostBelowFirst, float64(keepFrom-dropped[0].seq), time.Minute)
	r.note("events.gaps emptied as an older restore of it would: the reconciler recorded the gap row again %s after the truncate, and a reading a window later counted %s", time.UnixMilli(foundMs).Sub(truncated).Round(time.Millisecond), again)
}

// clickhouseRestore: the events database restored from a backup older than 200 stored messages,
// which the stream still holds; the reconciler stores them again on both replicas. The backup is
// one BACKUP DATABASE, as the deployment's backup takes it. Control: with no reconciler they stay
// missing.
func (r *rig) clickhouseRestore() {
	r.fresh()
	r.startStore("store")
	old := r.publish("old", 200, 200)
	r.waitStored(0, old, time.Minute)
	r.settled(time.Minute)
	backup := fmt.Sprintf("/var/lib/clickhouse/backups/case-%d-%d/", os.Getpid(), r.cases)
	r.must(0, fmt.Sprintf("BACKUP DATABASE events TO File('%s')", backup))
	newer := r.publish("newer", 200, 200)
	r.waitStored(0, newer, time.Minute)
	r.settled(time.Minute)
	r.killAll()
	for i := range services {
		r.must(i, "DROP DATABASE events SYNC")
	}
	r.must(0, fmt.Sprintf("RESTORE DATABASE events FROM File('%s')", backup))
	if err := testclickhouse.CreateDatabase(r.addrs[1], admin, r.dbPath); err != nil {
		r.t.Fatal(err)
	}
	r.until("the second replica to hold the restored rows", 2*time.Minute, func() (bool, string) {
		lacking := r.missing(1, old)
		return len(lacking) == 0, fmt.Sprintf("%d of the old messages missing", len(lacking))
	})
	if lacking := r.missing(0, newer); len(lacking) != len(newer) {
		r.t.Fatalf("the restore kept %d of the 200 messages stored after the backup: it restored nothing older", len(newer)-len(lacking))
	}
	r.start("store-no-reconciler", r.mutantBinary("no-reconciler", noReconciler), "store")
	latest := r.publish("latest", 10, 100)
	r.waitStored(0, latest, time.Minute)
	time.Sleep(5 * time.Second)
	if lacking := r.missing(0, newer); len(lacking) != len(newer) {
		r.t.Fatalf("control: with no reconciler %d of the 200 came back", len(newer)-len(lacking))
	}
	r.note("control: after the restore, with no reconciler, the 200 messages stored after the backup stay missing")
	r.killAll()
	r.startStore("store")
	for i := range services {
		r.waitStored(i, old, 2*time.Minute)
		r.waitStored(i, newer, 2*time.Minute)
		r.waitStored(i, latest, 2*time.Minute)
	}
	r.settled(time.Minute)
	if gaps := r.gaps(0); gaps != "" {
		r.t.Fatalf("gap rows after a restore the stream covers: %s", gaps)
	}
	r.note("after the restore the reconciler stored the 200 newer messages again from the stream; both replicas hold all 410; no gap row")
}

// streamRestore: the stream, trimmed to its later half, is snapshotted, then deleted and restored
// from the snapshot under its own name while the store runs, whose EVENTSTORE_HISTORY_BEFORE
// declares the original incarnation and stays as it was. The restored stream has a new creation
// time, no consumer and sequences that repeat ones the store holds rows for. The store makes its
// durable again itself, every distinct message is stored once after dedup by message_key, the
// declaration is refused on the restored incarnation (event_store_history_setting_refused 1), and
// the one gap row is the restored incarnation's 1-50 as a loss, which pages: the store cannot know
// what that prefix held. The latest computed-boundary version recorded the same row as history
// (run event-store-acceptance-L7iaNV).
func (r *rig) streamRestore() {
	r.fresh()
	original := r.streamInfo().Created
	p := r.startStore("store", "EVENTSTORE_HISTORY_BEFORE="+original.UTC().Format(time.RFC3339Nano)+"/1")
	early := r.publish("early", 100, 200)
	r.waitStored(0, early, time.Minute)
	r.settled(time.Minute)
	if refused, ok := p.metric("event_store_history_setting_refused"); !ok || refused != 0 {
		r.t.Fatalf("control: the declaration of the store's own incarnation is refused (%v, %t)", refused, ok)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	stream, err := r.js.Stream(ctx, bus.Stream)
	if err != nil {
		r.t.Fatal(err)
	}
	keepFrom := early[50].seq
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(keepFrom)); err != nil {
		r.t.Fatal(err)
	}
	snap, err := testnats.SnapshotStream(ctx, r.nc, bus.Stream)
	if err != nil {
		r.t.Fatal(err)
	}
	lateMsgs := r.publish("late", 100, 200)
	r.waitStored(0, lateMsgs, time.Minute)
	r.settled(time.Minute)
	if err := r.js.DeleteStream(ctx, bus.Stream); err != nil {
		r.t.Fatal(err)
	}
	if err := testnats.RestoreStream(ctx, r.nc, bus.Stream, snap); err != nil {
		r.t.Fatal(err)
	}
	info := r.streamInfo()
	if info.Created.Equal(original) {
		r.t.Fatalf("the restored stream kept its creation time %s: the case restores no new incarnation", original.Format(time.RFC3339Nano))
	}
	r.note("the restored stream: created %s (was %s), sequences %d..%d", info.Created.Format(time.RFC3339Nano), original.Format(time.RFC3339Nano), info.State.FirstSeq, info.State.LastSeq)
	fresh := r.publish("restored", 100, 200)
	if fresh[0].seq > lateMsgs[len(lateMsgs)-1].seq {
		r.t.Fatalf("the restored stream stored the new messages at %d.., after every old sequence: the case reuses no sequence", fresh[0].seq)
	}
	r.waitStored(0, fresh, 2*time.Minute)
	r.settled(2 * time.Minute)
	for _, group := range [][]sent{early, lateMsgs, fresh} {
		tag := group[0].id[:strings.LastIndex(group[0].id, "-")]
		counts := r.storedIDs(0, tag)
		for _, m := range group {
			if counts[m.id] != 1 {
				r.t.Fatalf("%s is read %d times after dedup, want once", m.id, counts[m.id])
			}
		}
	}
	want := fmt.Sprintf("%d\t%s\t1\t%d\t%s", info.Created.UnixNano(), bus.Stream, keepFrom-1, streamsink.LostBelowFirst)
	if gaps := r.gaps(0); gaps != want {
		r.t.Fatalf("gap rows %q, want the one row %q", gaps, want)
	}
	var below, history, refused float64
	r.until("the restored stream's prefix counted as lost, not as history", time.Minute, func() (bool, string) {
		below, _ = p.metric(fmt.Sprintf("event_store_lost_sequences{reason=%q}", streamsink.LostBelowFirst))
		history, _ = p.metric(fmt.Sprintf("event_store_lost_sequences{reason=%q}", streamsink.LostBeforeFirstRead))
		refused, _ = p.metric("event_store_history_setting_refused")
		return below == float64(keepFrom-1) && history == 0 && refused == 1, fmt.Sprintf("below %v, history %v, refused %v", below, history, refused)
	})
	r.note("the store, running through the restore, made its durable again itself; the new messages took sequences %d..%d, which the late messages held before; all 300 stored once after dedup (rows before dedup: early %s, late %s, restored %s); one gap row %q, counted as %v lost below the first sequence and 0 as history; the declaration of the original incarnation refused (gauge 1)", fresh[0].seq, fresh[len(fresh)-1].seq, r.rawRows(0, "early"), r.rawRows(0, "late"), r.rawRows(0, "restored"), want, below)
	// The stated limit: an observation of an incarnation the stream no longer is, erased by a
	// restore of events.gaps alone, is not recorded again, because the reconciler walks only the
	// stream's current incarnation. An observation of the original incarnation's 1001-1010, which
	// the store never held, counts while it exists; after the truncate the restored incarnation's
	// prefix is recorded again and counted, and the original's ten are no longer seen.
	r.must(0, fmt.Sprintf(`INSERT INTO events.gaps (stream, stream_created, first_seq, last_seq, reason, found_at)
SETTINGS async_insert = 0
VALUES (%s, fromUnixTimestamp64Nano(%d, 'UTC'), 1001, 1010, %s, now64(3) - toIntervalHour(1))`, quote(bus.Stream), original.UnixNano(), quote(string(streamsink.LostBelowFirst))))
	both := r.lostSettles(p, streamsink.LostBelowFirst, float64(keepFrom-1)+10, time.Minute)
	r.must(0, "TRUNCATE TABLE events.gaps SYNC")
	r.until("the restored incarnation's prefix recorded again", time.Minute, func() (bool, string) {
		gaps := r.gaps(0)
		return gaps == want, gaps
	})
	after := r.lostSettles(p, streamsink.LostBelowFirst, float64(keepFrom-1), time.Minute)
	r.note("the stated limit: with an observation of the original incarnation's 1001-1010 the store counted %s; after events.gaps was emptied it recorded the restored incarnation's prefix again and counted %s, and the original's ten are no longer seen: an erased observation of an incarnation the stream no longer is cannot be recorded again", both, after)
}

// coverageSurvivesMerges: one fact stored at three sequences is three rows until a merge. A plain
// count reads three, the readers' LIMIT 1 BY (stream, message_key) reads one, and a merge keeps
// one row; after it the projection seq_coverage still holds all three sequences, so the store
// accounts for each and the reconciler reads none of them again. Control: the same on a copy of
// events.bus with deduplicate_merge_projection_mode = 'rebuild' keeps one sequence of the three.
func (r *rig) coverageSurvivesMerges() {
	r.fresh()
	created := r.streamInfo().Created
	var busDDL string
	for _, statement := range r.schema {
		if strings.Contains(statement, "CREATE TABLE IF NOT EXISTS events.bus (") {
			for line := range strings.SplitSeq(statement, "\n") {
				if !strings.HasPrefix(strings.TrimSpace(line), "--") {
					busDDL += line + "\n"
				}
			}
		}
	}
	if strings.Count(busDDL, "deduplicate_merge_projection_mode = 'ignore'") != 1 {
		r.t.Fatalf("the schema file's events.bus does not set deduplicate_merge_projection_mode = 'ignore' once: %s", busDDL)
	}
	control := strings.Replace(strings.Replace(busDDL, "events.bus (", "events.bus_rebuild (", 1), "'ignore'", "'rebuild'", 1)
	r.must(0, control)
	r.must(1, "SYSTEM SYNC DATABASE REPLICA events")
	for _, table := range []struct {
		name  string
		keeps bool
	}{{"bus", true}, {"bus_rebuild", false}} {
		for i := range services {
			r.must(i, "SYSTEM STOP MERGES events."+table.name)
		}
		for seq := 1; seq <= 3; seq++ {
			r.must(0, fmt.Sprintf("INSERT INTO events.%s (stream, stream_created, stream_seq, subject, published_at, written_at, raw) VALUES (%s, fromUnixTimestamp64Nano(%d, 'UTC'), %d, %s, '2026-12-16 01:00:00', now64(3), 'one fact')",
				table.name, quote(bus.Stream), created.UnixNano(), seq, quote(liveSubject)))
		}
		plain := r.must(0, "SELECT count() FROM events."+table.name)
		readers := r.must(0, "SELECT count() FROM (SELECT 1 FROM events."+table.name+" LIMIT 1 BY (stream, message_key))")
		for i := range services {
			r.must(i, "SYSTEM START MERGES events."+table.name)
		}
		r.must(0, "OPTIMIZE TABLE events."+table.name+" FINAL SETTINGS alter_sync = 2")
		merged := r.must(0, "SELECT count() FROM events."+table.name)
		covered := r.must(0, fmt.Sprintf(`SELECT arrayStringConcat(bitmapToArray(groupBitmapMergeState(s)), ',') FROM (
			SELECT intDiv(stream_seq, 65536) AS bucket, groupBitmapState(toUInt32(stream_seq %% 65536)) AS s FROM events.%s
			WHERE stream = %s GROUP BY stream, stream_created, bucket SETTINGS force_optimize_projection_name = 'seq_coverage')`, table.name, quote(bus.Stream)))
		if plain != "3" || readers != "1" || merged != "1" {
			r.t.Fatalf("events.%s: a plain count read %s, the readers' dedup %s, and the merge left %s rows; want 3, 1 and 1", table.name, plain, readers, merged)
		}
		switch {
		case table.keeps && covered != "1,2,3":
			r.t.Fatalf("events.%s: after the merge the projection holds sequences %q, want 1,2,3", table.name, covered)
		case !table.keeps && strings.Count(covered, ",") != 0:
			r.t.Fatalf("control: events.%s's projection held sequences %q after the merge: the case cannot tell the modes apart", table.name, covered)
		}
		r.note("events.%s: one fact at sequences 1-3 read as %s rows by a plain count and %s by LIMIT 1 BY (stream, message_key); the merge left %s row, and the projection holds sequences %s", table.name, plain, readers, merged, covered)
	}
	ch := newClickhouse([]string{r.addrs[0]}, admin.User, admin.Password, captured)
	holes, err := ch.Uncovered(context.Background(), streamsink.Stream{Name: bus.Stream, Created: created}, streamsink.Range{First: 1, Last: 3})
	if err != nil || len(holes) != 0 {
		r.t.Fatalf("the store's Uncovered over sequences 1-3 after the merge: %v, %v; want none", holes, err)
	}
}

// countingTransport counts a loss reading's requests and what its coverage reads return: bytes,
// bucket rows, and the hole intervals inside those rows.
type countingTransport struct {
	mu                                  sync.Mutex
	requests, coverage                  int
	coverageBytes, holeRows, holeRanges int
}

func (c *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests++
	if req.URL.Query().Has("param_spec") {
		c.coverage++
		c.coverageBytes += len(body)
		for line := range bytes.SplitSeq(bytes.TrimSpace(body), []byte("\n")) {
			var row struct {
				Starts []uint64 `json:"starts"`
			}
			if len(line) > 0 && json.Unmarshal(line, &row) == nil {
				c.holeRows++
				c.holeRanges += len(row.Starts)
			}
		}
	}
	return resp, nil
}

// capacity: the cost of one complete loss reading over a backlog larger than production's, through
// to its publication, and the consumer's progress while the store reads it. Incarnation A holds
// ten years of sequences at the busiest production hour's 6.7 messages a second (32,243 coverage
// buckets); B and C one year each. In every incarnation, 1 bucket in 100 is fragmented (ten
// one-sequence holes), 9 in 100 hold nothing, and the rest are accounted for in full. Every
// incarnation has one observation over its whole span, as a declared history would be, and A has
// a five-sequence observation in every 32nd bucket. A's waivers: every pair of empty buckets b, b+1
// with b%100 == 1, waived by one row, a duplicate of it and an overlapping row inside it; a covered
// range in every bucket with b%100 == 50, which waives nothing missing; and 131,072 one-sequence
// waivers past A's last bucket, which subtract nothing but are read, merged and walked. B and C
// have none, so a waiver applied across incarnations changes their count. The counts the reading
// must give are computed from that layout, so a reading that skips a bucket, an incarnation or a
// waiver cannot look fast and right. The record: the reading's duration and its duration through
// publication and one scrape, against the 5-minute bound; its requests, coverage reads, bucket
// rows, hole intervals and bytes.
func (r *rig) capacity() {
	r.fresh()
	type layout struct {
		created int64
		buckets uint64
	}
	incs := []layout{{1700000000000000000, 32243}, {1710000000000000000, 3224}, {1720000000000000000, 3224}}
	a := incs[0]
	waivedPair := func(inc layout, b uint64) bool { return inc == a && (b%100 == 1 || b%100 == 2) }
	var history, deleted float64
	for _, inc := range incs {
		r.must(0, fmt.Sprintf(`INSERT INTO events.bus_accounted (stream, created, bucket, seqs, full, at)
SELECT %s, fromUnixTimestamp64Nano(%d, 'UTC'), number, arrayReduce('groupBitmapState', emptyArrayUInt32()), 1, now64(3)
FROM numbers(%d) WHERE number %% 100 >= 10 SETTINGS async_insert = 0`, quote(bus.Stream), inc.created, inc.buckets))
		r.must(0, fmt.Sprintf(`INSERT INTO events.bus_accounted (stream, created, bucket, seqs, full, at)
SELECT %s, fromUnixTimestamp64Nano(%d, 'UTC'), number, arrayReduce('groupBitmapState', arrayFilter(x -> x %% 6000 != 0 OR x = 0, range(toUInt32(65536)))), 0, now64(3)
FROM numbers(%d) WHERE number %% 100 = 0 SETTINGS async_insert = 0`, quote(bus.Stream), inc.created, inc.buckets))
		last := inc.buckets*bucketSize - 1
		r.must(0, fmt.Sprintf(`INSERT INTO events.gaps (stream, stream_created, first_seq, last_seq, reason, found_at)
SETTINGS async_insert = 0
VALUES (%s, fromUnixTimestamp64Nano(%d, 'UTC'), 1, %d, %s, now64(3) - toIntervalHour(2))`, quote(bus.Stream), inc.created, last, quote(string(streamsink.LostBeforeFirstRead))))
		for b := uint64(0); b < inc.buckets; b++ {
			switch {
			case b%100 == 0:
				history += 10
			case b%100 < 10 && !waivedPair(inc, b):
				history += bucketSize
			}
		}
	}
	r.must(0, fmt.Sprintf(`INSERT INTO events.gaps (stream, stream_created, first_seq, last_seq, reason, found_at)
SELECT %s, fromUnixTimestamp64Nano(%d, 'UTC'), number * 32 * 65536 + 500, number * 32 * 65536 + 504, %s, now64(3) - toIntervalHour(2)
FROM numbers(%d) SETTINGS async_insert = 0`, quote(bus.Stream), a.created, quote(string(streamsink.LostDeleted)), (a.buckets+31)/32))
	for b := uint64(0); b < a.buckets; b += 32 {
		if b%100 >= 1 && b%100 < 10 && !waivedPair(a, b) {
			deleted += 5
		}
	}
	waiver := func(selectRanges string) {
		r.must(0, fmt.Sprintf(`INSERT INTO events.gaps_accepted (stream, stream_created, first_seq, last_seq, accepted_at, note)
SELECT %s, fromUnixTimestamp64Nano(%d, 'UTC'), f, l, now64(3), 'capacity' FROM (%s) SETTINGS async_insert = 0`, quote(bus.Stream), a.created, selectRanges))
	}
	pairs := fmt.Sprintf("SELECT number AS b FROM numbers(%d) WHERE number %% 100 = 1 AND number + 1 < %d", a.buckets, a.buckets)
	waiver(fmt.Sprintf("SELECT b * 65536 AS f, (b + 2) * 65536 - 1 AS l FROM (%s)", pairs))
	waiver(fmt.Sprintf("SELECT b * 65536 AS f, (b + 2) * 65536 - 1 AS l FROM (%s)", pairs))
	waiver(fmt.Sprintf("SELECT b * 65536 + 32768 AS f, (b + 1) * 65536 + 32767 AS l FROM (%s)", pairs))
	waiver(fmt.Sprintf("SELECT number * 65536 AS f, number * 65536 + 999 AS l FROM numbers(%d) WHERE number %% 100 = 50", a.buckets))
	waiver(fmt.Sprintf("SELECT %d + 2 * number AS f, %d + 2 * number AS l FROM numbers(131072)", a.buckets*bucketSize+10, a.buckets*bucketSize+10))
	waivers := strings.TrimSpace(r.must(0, "SELECT count() FROM events.gaps_accepted"))
	r.must(1, "SYSTEM SYNC REPLICA events.bus_accounted")
	r.must(1, "SYSTEM SYNC REPLICA events.gaps")
	r.must(1, "SYSTEM SYNC REPLICA events.gaps_accepted")

	// The store reads the same backlog every 2 s while it consumes.
	p := r.startStore("store")
	transport := &countingTransport{}
	ch := newClickhouse([]string{r.addrs[0]}, admin.User, admin.Password, captured)
	ch.client = &http.Client{Transport: transport}
	ctx, cancel := context.WithTimeout(context.Background(), defaultLossReadTimeout)
	defer cancel()
	metrics := newStoreMetrics()
	started := time.Now()
	reading, err := ch.readLoss(ctx, time.Hour)
	readTook := time.Since(started)
	if err != nil {
		r.t.Fatalf("one loss reading over the backlog failed after %s: %v", readTook.Round(time.Millisecond), err)
	}
	metrics.publishLoss(reading)
	server := httptest.NewServer(metrics.handler())
	resp, err := http.Get(server.URL + "/metrics")
	if err != nil {
		r.t.Fatal(err)
	}
	scraped, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	server.Close()
	took := time.Since(started)
	if err != nil {
		r.t.Fatal(err)
	}
	historySeries := fmt.Sprintf("event_store_lost_sequences{reason=%q} %d", streamsink.LostBeforeFirstRead, int64(history))
	deletedSeries := fmt.Sprintf("event_store_lost_sequences{reason=%q} %d", streamsink.LostDeleted, int64(deleted))
	if !strings.Contains(string(scraped), historySeries+"\n") || !strings.Contains(string(scraped), deletedSeries+"\n") {
		r.t.Fatalf("the published reading does not hold %q and %q:\n%s", historySeries, deletedSeries, scraped)
	}
	var total uint64
	for _, inc := range incs {
		total += inc.buckets
	}
	// The consumer goes on while the store's own readings of the same backlog run.
	firstReading := r.lostReadingTime(p)
	msgs := r.publish("capacity", 100, 100)
	published := time.Now()
	r.waitStored(0, msgs, time.Minute)
	storedAfter := time.Since(published)
	r.until("the store's own readings of the backlog completing", 2*time.Minute, func() (bool, string) {
		at := r.lostReadingTime(p)
		return at > firstReading, fmt.Sprintf("reading time %v, first %v", at, firstReading)
	})
	r.lostSettles(p, streamsink.LostDeleted, deleted, time.Minute)
	r.note("capacity: one complete loss reading over %d incarnations, %d coverage buckets (ten years of A at 6.7 messages a second, one year each of B and C; 1%% fragmented, 9%% empty, 90%% full), %d observation rows and %s waiver rows (duplicates, overlaps, covered controls and 131,072 one-sequence waivers past A): the reading %s, through its publication and one scrape %s, of the %s bound (%.1f%%); %d requests, %d coverage reads returning %d bucket rows holding %d hole intervals, %d bytes; counted %v as history and %v as deleted, as the layout gives. While the store's own readings of it ran every 2 s, 100 messages were published, and all were stored %s after the publishing returned.",
		len(incs), total, len(incs)+int((a.buckets+31)/32), waivers, readTook.Round(time.Millisecond), took.Round(time.Millisecond), defaultLossReadTimeout, 100*took.Seconds()/defaultLossReadTimeout.Seconds(),
		transport.requests, transport.coverage, transport.holeRows, transport.holeRanges, transport.coverageBytes, history, deleted, storedAfter.Round(time.Millisecond))
}

// lostReadingTime is the store p's event_store_loss_reading_timestamp_milliseconds, 0 before one.
func (r *rig) lostReadingTime(p *proc) float64 {
	at, _ := p.metric("event_store_loss_reading_timestamp_milliseconds")
	return at
}

// throughput publishes the file EVENTSTORE_THROUGHPUT_FILE names, one JSON object a line with
// subject and raw_b64, with the store stopped, then times the store from its start until it has
// stored and accounted for all of it.
func (r *rig) throughput() {
	path := os.Getenv("EVENTSTORE_THROUGHPUT_FILE")
	if path == "" {
		r.t.Skip("EVENTSTORE_THROUGHPUT_FILE names no file")
	}
	r.fresh()
	f, err := os.Open(path)
	if err != nil {
		r.t.Fatal(err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	n, size, refused := 0, 0, 0
	for scanner.Scan() {
		var line struct {
			Subject string `json:"subject"`
			Raw     string `json:"raw_b64"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			r.t.Fatal(err)
		}
		data, err := base64.StdEncoding.DecodeString(line.Raw)
		if err != nil {
			r.t.Fatal(err)
		}
		// nats-server answers no publish to a subject with an empty token, which a recorded
		// subject can hold (a message the stream never stored); the case counts it and goes on.
		if slices.Contains(strings.Split(line.Subject, "."), "") {
			refused++
			continue
		}
		if _, err := r.publishOne(line.Subject, data, fmt.Sprintf("hour-%d", n)); err != nil {
			r.t.Fatal(err)
		}
		n, size = n+1, size+len(data)
	}
	if err := scanner.Err(); err != nil {
		r.t.Fatal(err)
	}
	started := time.Now()
	r.startStore("store")
	r.settled(30 * time.Minute)
	took := time.Since(started)
	count := r.must(0, fmt.Sprintf("SELECT count() FROM (SELECT 1 FROM events.bus WHERE stream = %s LIMIT 1 BY (stream, message_key))", quote(bus.Stream)))
	if count != strconv.Itoa(n) {
		r.t.Fatalf("stored %s distinct messages of the file's %d", count, n)
	}
	r.note("throughput: %d messages, %.1f MB, stored and accounted for in %s: %.0f messages a second, %.2f MB a second (%d lines of the file have a subject with an empty token, which no stream stores, and were not published)", n, float64(size)/1e6, took.Round(time.Millisecond), float64(n)/took.Seconds(), float64(size)/1e6/took.Seconds(), refused)
}

// faultProxy passes ClickHouse requests to a replica and can hold the next insert into one table:
// before passing it on, or after the replica answered it, so the rows are committed and the store
// never hears so. Stalled, it holds every request without an answer, as a replica that accepts
// connections and never answers does.
type faultProxy struct {
	server  *httptest.Server
	held    chan int
	mu      sync.Mutex
	target  string
	hold    *heldInsert
	stalled bool
}

type heldInsert struct{ table, when string }

func newFaultProxy(t *testing.T, target string) *faultProxy {
	p := &faultProxy{target: target, held: make(chan int, 1)}
	p.server = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.server.Close)
	return p
}

func (p *faultProxy) url() string { return p.server.URL }

func (p *faultProxy) setTarget(target string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.target = target
}

func (p *faultProxy) arm(table, when string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hold = &heldInsert{table: table, when: when}
}

func (p *faultProxy) disarm() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hold = nil
	p.stalled = false
}

// stall makes the proxy hold every request until its client goes away; disarm ends it.
func (p *faultProxy) stall() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stalled = true
}

// waitHeld waits for the armed insert to be held and returns the status the replica answered it
// with, 0 for one held before the replica saw it.
func (p *faultProxy) waitHeld(t *testing.T, timeout time.Duration) int {
	t.Helper()
	select {
	case status := <-p.held:
		return status
	case <-time.After(timeout):
		t.Fatalf("no insert held within %s", timeout)
	}
	return 0
}

func (p *faultProxy) serve(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	query := req.URL.Query().Get("query")
	p.mu.Lock()
	h, target, stalled := p.hold, p.target, p.stalled
	matched := h != nil && strings.HasPrefix(query, "INSERT INTO events."+h.table+" ")
	if matched {
		p.hold = nil
	}
	p.mu.Unlock()
	if stalled {
		<-req.Context().Done()
		return
	}
	if matched && h.when == "before" {
		p.held <- 0
		<-req.Context().Done()
		return
	}
	ctx := req.Context()
	if matched {
		// The held insert completes at the replica whatever the store does meanwhile.
		ctx = context.Background()
	}
	out, err := http.NewRequestWithContext(ctx, http.MethodPost, target+"/?"+req.URL.RawQuery, bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	out.Header = req.Header.Clone()
	// The proxy's own client asks for and decodes a compressed answer; one the store asked for
	// would reach it with no Content-Encoding.
	out.Header.Del("Accept-Encoding")
	resp, err := http.DefaultClient.Do(out)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	answer, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if matched {
		p.held <- resp.StatusCode
		<-req.Context().Done()
		return
	}
	for name, values := range resp.Header {
		if strings.HasPrefix(name, "X-Clickhouse") || name == "Content-Type" {
			w.Header()[name] = values
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(answer)
}
