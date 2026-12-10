package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legiontasks"
)

// cacheReadProbe decorates the real adapter, not a second copy. The one-shot begin hook runs
// while the real setup is live. All ordinary deliveries and completions reach the original adapter.
type cacheReadProbe struct {
	kvwatch.Cache
	watcher   *kvwatch.Watcher
	ready     chan struct{}
	mu        sync.Mutex
	begin     func(kvwatch.Read)
	begun     []kvwatch.Read
	delivered int
	at        time.Time
}

func newCacheReadProbe() *cacheReadProbe {
	return &cacheReadProbe{at: time.Now(), ready: make(chan struct{})}
}

func (p *cacheReadProbe) options(log *slog.Logger) []kvwatch.Option {
	return []kvwatch.Option{
		kvwatch.WithLogger(log),
		kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithNow(func() time.Time {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.at
		}),
		kvwatch.WithCacheWrapper(func(cache kvwatch.Cache) kvwatch.Cache {
			p.Cache = cache
			return p
		}),
		func(w *kvwatch.Watcher) {
			p.watcher = w
			close(p.ready)
		},
	}
}

func (p *cacheReadProbe) BeginRead(read kvwatch.Read) {
	p.Cache.BeginRead(read)
	p.mu.Lock()
	p.begun = append(p.begun, read)
	begin := p.begin
	p.begin = nil
	p.mu.Unlock()
	if begin != nil {
		begin(read)
	}
}

func (p *cacheReadProbe) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	p.Cache.Apply(entry, read)
	p.mu.Lock()
	p.delivered++
	p.mu.Unlock()
}

func (p *cacheReadProbe) last() (kvwatch.Read, int, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var read kvwatch.Read
	if len(p.begun) != 0 {
		read = p.begun[len(p.begun)-1]
	}
	return read, len(p.begun), p.delivered
}

func (p *cacheReadProbe) fences(t *testing.T) int {
	t.Helper()
	count, ok := p.Cache.(interface{ FenceLen() int })
	if !ok {
		t.Fatalf("the real adapter %T exposes no fence count", p.Cache)
	}
	return count.FenceLen()
}

// The source inventories require a row for every real adapter and production constructor.
type cacheResumeRow struct {
	name, adapter, site, bucket string
	age                         time.Duration
	chunked                     bool
}

var cacheResumeRows = []cacheResumeRow{
	{"interest registry", "internal/store.interestCache", "internal/store/kv.go Open", bus.InterestBucket, 100 * time.Second, true},
	{"role claims", "internal/store.roleCache", "internal/store/kv.go Registry.newRoleWatcher", bus.RoleClaimBucket, 100 * time.Second, false},
	{"session registry", "internal/session.sessionCache", "internal/session/registry.go OpenSessionRegistry", bus.SessionBucket, kvwatch.NoMarkerPurge, false},
	{"known session store", "internal/session.knownCache", "internal/session/known.go KnownSessions.startWatch", bus.KnownSessionBucket, kvchunk.MarkerGrace, true},
	{"cistore", "internal/cistore.ciCache", "internal/cistore/cistore.go Open", bus.CIStateBucket, kvwatch.NoMarkerPurge, false},
	{"ci verify requests", "internal/cistore.verifyCache", "internal/cistore/verify_watch.go VerifyWatch.watcherOn", bus.CIStateBucket, kvwatch.NoMarkerPurge, false},
	{taskRelayName, "cmd/listener.taskCache", "cmd/listener/task_relay.go taskRelay.open", legiontasks.Bucket, 0, false},
}

type cacheResumeFixture struct {
	probe   *cacheReadProbe
	raw     bus.KeyValue
	move    func() error
	written map[string]uint64
	// checkJoined observes the store's actual decoded row, not the wrapper's deliveries.
	checkJoined func(string, []string) bool
	key         func(string) string
	value       func(string, []string) any
}

type cacheCISummaryDecision struct {
	key      string
	revision uint64
	reason   string
}

// This observer records decisions of the real summarizer, not a second cache. Each read starts
// and waits for a new loop's completed first pass, then waits for detach before another can start.
type cacheCISummaryProbe struct {
	t         *testing.T
	mu        sync.Mutex
	decisions []cacheCISummaryDecision
	ended     chan struct{}
}

func (p *cacheCISummaryProbe) SummaryScheduled(key string, revision uint64, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.decisions = append(p.decisions, cacheCISummaryDecision{key: key, revision: revision, reason: reason})
}

func (p *cacheCISummaryProbe) SummaryPassEnded() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ended != nil {
		close(p.ended)
		p.ended = nil
	}
}

func (p *cacheCISummaryProbe) Publish(envelope contracts.Envelope) error {
	p.t.Errorf("the already-settled cache fixture unexpectedly published %+v", envelope)
	return fmt.Errorf("the cache fixture is already settled")
}

func (p *cacheCISummaryProbe) read(ci *cistore.Store) []cacheCISummaryDecision {
	p.t.Helper()
	p.mu.Lock()
	p.decisions = nil
	ended := make(chan struct{})
	p.ended = ended
	p.mu.Unlock()
	ctx, cancel := context.WithCancel(p.t.Context())
	done := cistore.StartSummaryLoop(ctx, ci, p, time.Hour, time.Millisecond,
		metrics.New().NewGauge("cache_fixture_held", ""), logging.New("cache-fixture"))
	defer func() {
		cancel()
		testwait.Receive(p.t, "the cached-view summary loop to detach", done)
	}()
	testwait.Receive(p.t, "a new complete cached-view summary pass", ended)
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.decisions)
}

func openCacheResumeFixture(t *testing.T, row cacheResumeRow) *cacheResumeFixture {
	t.Helper()
	conn := kvchunktest.SmallPayloadNATS(t)
	p := newCacheReadProbe()
	logger := logging.New("cache-resume")
	opts := p.options(logger.Slog())
	f := &cacheResumeFixture{
		probe:   p,
		key:     func(label string) string { return "ses_cache_" + label },
		written: make(map[string]uint64),
	}
	switch row.name {
	case "interest registry", "role claims":
		watch := store.WithInterestWatch(opts...)
		if row.name == "role claims" {
			watch = store.WithRoleClaimWatch(opts...)
		}
		reg, err := store.Open(t.Context(), conn, store.WithReplicas(1), watch)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { reg.EndWatch(testwait.Context(t)) })
		f.move = func() error { return reg.Rewatch(t.Context(), conn) }
		if row.name == "interest registry" {
			f.value = func(key string, topics []string) any {
				return store.Interest{SessionID: key, MachineID: "m1", Topics: topics, UpdatedAt: time.Now().UnixMilli()}
			}
			f.checkJoined = func(key string, topics []string) bool {
				got, ok := reg.Cached(key)
				return ok && slices.Equal(got.Topics, topics)
			}
		} else {
			f.value = func(string, []string) any {
				return store.RoleClaim{HolderSessionID: "ses_holder", ClaimedAt: time.Now().UnixMilli()}
			}
			f.checkJoined = func(key string, _ []string) bool {
				got, err := reg.RolesHeldBy("ses_holder")
				return err == nil && slices.Contains(got, key)
			}
		}
	case "session registry":
		reg, err := session.OpenSessionRegistry(t.Context(), conn,
			session.WithSessionReplicas(1), session.WithSessionWatch(opts...))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { reg.EndWatch(testwait.Context(t)) })
		f.move = func() error { return reg.Rewatch(t.Context(), conn) }
		f.value = func(string, []string) any {
			return session.SessionEntry{Port: 1, MachineID: "m1", Title: "kept", UpdatedAt: time.Now().UnixMilli()}
		}
		f.checkJoined = func(key string, _ []string) bool { _, err := reg.Get(key); return err == nil }
	case "known session store":
		known, err := session.OpenKnownSessions(t.Context(), conn,
			session.WithKnownSessionReplicas(1), session.WithKnownSessionWatch(opts...))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { known.EndWatch(testwait.Context(t)) })
		hook := knownSessionMoveHook(known, logger)
		f.move = func() error { return hook(t.Context(), conn) }
		f.value = func(key string, topics []string) any {
			return session.KnownSession{SessionID: key, Title: "kept", Topics: topics, LastSeen: time.Now().UnixMilli()}
		}
		f.checkJoined = func(key string, topics []string) bool {
			got, ok := known.Get(key)
			return ok && slices.Equal(got.Topics, topics)
		}
	case "cistore":
		summary := &cacheCISummaryProbe{t: t}
		ci, err := cistore.Open(t.Context(), conn, logger, cistore.WithReplicas(1),
			cistore.WithWatch(opts...), cistore.WithSummaryObserver(summary))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ci.EndWatch(testwait.Context(t)) })
		f.move = func() error { return ci.Rewatch(t.Context(), conn) }
		f.key = func(label string) string { return cistore.Key("owner", "repo", label, "abcdef") }
		f.value = func(key string, _ []string) any {
			parts := strings.Split(key, ".")
			// The real summarizer must decode SettledEmitted and classify this row as idle.
			return cistore.State{Owner: parts[0], Repo: parts[1], Number: strings.TrimPrefix(parts[2], "pr"),
				SHA: parts[3], LastEventAt: time.Now().UnixMilli(), SettledEmitted: true}
		}
		f.checkJoined = func(key string, _ []string) bool {
			decisions := summary.read(ci)
			found, tail := false, false
			for _, decision := range decisions {
				if expected, written := f.written[decision.key]; !written || decision.revision != expected || decision.reason != "idle" {
					t.Fatalf("decoded cached CI decision = %+v, want a fixture key at its written revision with settled=true (idle)", decision)
				}
				if decision.key == f.key("tail") {
					tail = true
				}
				if decision.key == key {
					found = true
				}
			}
			if !tail {
				t.Fatal("the completed cached-view summary pass did not observe the retained tail row")
			}
			return found
		}
	case "ci verify requests":
		ci, err := cistore.Open(t.Context(), conn, logger, cistore.WithReplicas(1))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ci.EndWatch(testwait.Context(t)) })
		requests := cistore.NewVerifyWatch(logger, opts...)
		t.Cleanup(func() { requests.End(testwait.Context(t)) })
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		writer, err := cistore.OpenWriter(conn, js, logger, requests)
		if err != nil {
			t.Fatal(err)
		}
		f.move = func() error { _, err := writer.VerifyRequests(t.Context()); return err }
		if err := f.move(); err != nil {
			t.Fatal(err)
		}
		f.key = func(label string) string { return "verify." + cistore.Key("owner", "repo", label, "abcdef") }
		f.value = func(key string, _ []string) any {
			parts := strings.Split(key, ".")
			return map[string]any{"kind": "verify", "owner": parts[1], "repo": parts[2], "number": strings.TrimPrefix(parts[3], "pr"), "sha": parts[4], "generation": 1}
		}
		f.checkJoined = func(key string, _ []string) bool {
			listed, err := writer.VerifyRequests(t.Context())
			if err != nil {
				t.Fatalf("list decoded cached verify requests: %v", err)
			}
			parts := strings.Split(strings.TrimPrefix(key, "verify."), ".")
			for _, request := range listed {
				head := request.Head
				if "verify."+cistore.Key(head.Owner, head.Repo, head.Number, head.SHA) != key {
					continue
				}
				if head.Owner != parts[0] || head.Repo != parts[1] ||
					head.Number != strings.TrimPrefix(parts[2], "pr") || head.SHA != parts[3] ||
					request.Revision != f.written[key] || request.Episode != 1 ||
					request.Stream != p.watcher.ReadPoint().Created.UnixNano() {
					t.Fatalf("decoded cached request for %s = %+v, want its original head, revision %d, episode 1 and current stream",
						key, request, f.written[key])
				}
				return true
			}
			return false
		}
	case taskRelayName:
		js, err := jetstream.New(conn, testnats.RequestTimeout(t))
		if err != nil {
			t.Fatal(err)
		}
		createTaskBucketOn(t, js)
		rig := newTaskRigOn(t, conn.ConnectedUrl(), "test-machine", taskRelayReadInterval)
		rig.relays.setOwned(true)
		waitFor(t, "the task relay's watcher to start", func() bool {
			rig.tasks.mu.Lock()
			defer rig.tasks.mu.Unlock()
			return rig.tasks.watcher != nil
		})
		rig.tasks.mu.Lock()
		old := rig.tasks.watcher
		rig.tasks.mu.Unlock()
		old.End(testwait.Context(t))
		// This row tests the real task adapter's Resumed handling, not production policy.
		// Only this cache-only fixture enables resume and wraps the adapter's watcher.
		opts = append(opts, kvwatch.WithResumeAge(kvwatch.NoMarkerPurge))
		w := kvwatch.New(taskRelayName, old.KV(), taskCache{rig.tasks}, opts...)
		rig.tasks.mu.Lock()
		rig.tasks.watcher = w
		rig.tasks.mu.Unlock()
		w.Start()
		f.value = func(string, []string) any { return map[string]uint64{"task": 5} }
		f.checkJoined = func(key string, _ []string) bool {
			rig.tasks.mu.Lock()
			defer rig.tasks.mu.Unlock()
			_, ok := rig.tasks.records[key]
			return ok
		}
	default:
		t.Fatalf("no real adapter fixture for %s", row.name)
	}
	testwait.Receive(t, "the real "+row.name+" watcher to be constructed", p.ready)
	waitFor(t, "the real "+row.name+" cache to follow", p.watcher.Following)
	f.raw = p.watcher.KV()
	return f
}

func (f *cacheResumeFixture) put(t *testing.T, label string, wide bool) (string, []string, []string) {
	t.Helper()
	key := f.key(label)
	topics := []string{"notifications.cache." + label}
	if wide {
		topics = kvchunktest.Topics(label, 300)
	}
	value, err := json.Marshal(f.value(key, topics))
	if err != nil {
		t.Fatal(err)
	}
	written, err := kvchunk.Write(t.Context(), f.raw, key, value, nil, kvchunk.Layout{},
		func(value []byte) (uint64, error) { return f.raw.Put(key, value) },
		time.Now, slog.Default(), "cache regression")
	if err != nil {
		t.Fatal(err)
	}
	f.written[key] = written.Revision
	waitFor(t, "the real cache to apply "+key, func() bool {
		return f.probe.watcher.ReadPoint().Through >= written.Revision
	})
	if wide && len(written.Layout.Keys()) == 0 {
		t.Fatal("the chunked cache row stored no chunks")
	}
	return key, topics, written.Layout.Keys()
}

// No real adapter sweeps on resume. A subject purge silently removes a row and its chunks while
// the copy still holds them. During the next real setup, the adapter receives previously delivered
// markers, one per owned row/chunk copy. Each individual fence is observed before cleanup; setup
// exit removes them without another delivery. A full reread sweeps the unsupported row and chunks.
func TestNoCacheSweepsOnAResumedRead(t *testing.T) {
	t.Parallel()
	requireCacheAdapterInventory(t)
	for _, row := range cacheResumeRows {
		t.Run(row.name, func(t *testing.T) {
			f := openCacheResumeFixture(t, row)
			if f.checkJoined == nil {
				t.Fatalf("%s has no decoded cached-view assertion", row.name)
			}
			ghost, topics, chunks := f.put(t, "ghost", row.chunked)
			dead := f.key("dead")
			if err := f.raw.Delete(dead); err != nil {
				t.Fatal(err)
			}
			js, err := f.raw.Conn().JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			readMarker := func(key string) kvwatch.Entry {
				msg, err := js.GetLastMsg("KV_"+row.bucket, "$KV."+row.bucket+"."+key)
				if err != nil {
					t.Fatal(err)
				}
				return kvwatch.Entry{Key: key, Op: kvwatch.OpDelete, Revision: msg.Sequence, Created: msg.Time}
			}
			markers := []kvwatch.Entry{readMarker(dead)}
			if row.chunked {
				chunk := kvchunk.Prefix + strings.Repeat("A", 26) + ".0"
				if err := f.raw.Delete(chunk); err != nil {
					t.Fatal(err)
				}
				markers = append(markers, readMarker(chunk))
			}
			f.put(t, "tail", false)
			baseline := f.probe.fences(t)
			if row.name != taskRelayName {
				waitFor(t, "the initial deleted-key fences to drain", func() bool {
					return f.probe.fences(t) == len(chunks)+2
				})
				baseline = f.probe.fences(t)
			}
			for _, key := range append([]string{ghost}, chunks...) {
				if err := js.PurgeStream("KV_"+row.bucket, &natsgo.StreamPurgeRequest{Subject: "$KV." + row.bucket + "." + key}); err != nil {
					t.Fatal(err)
				}
			}
			_, before, delivered := f.probe.last()
			injected := make(chan struct{})
			f.probe.mu.Lock()
			f.probe.begin = func(read kvwatch.Read) {
				if !read.Resumed {
					t.Errorf("%s began %+v, want a resumed read", row.name, read)
				}
				if row.name != taskRelayName {
					for index, marker := range markers {
						f.probe.Cache.Apply(marker, read)
						if got := f.probe.fences(t); got != baseline+index+1 {
							t.Errorf("after marker %s the real adapter holds %d fences, want %d: establish this copy's deferred fence", marker.Key, got, baseline+index+1)
						}
					}
				}
				f.probe.Cache.CleanupFences(f.probe.watcher)
				if row.name != taskRelayName && f.probe.fences(t) != baseline+len(markers) {
					t.Error("cleanup removed a fence while its real setup was live")
				}
				close(injected)
			}
			f.probe.mu.Unlock()
			f.probe.watcher.Disconnected()
			// The caller inventory below drives production move paths. Here the task adapter is
			// deliberately tested with Resumed even though its production watcher never resumes.
			if err := f.probe.watcher.Rewatch(t.Context(), f.raw.Conn()); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the resumed BeginRead's deferred fences", injected)
			waitFor(t, "the resumed read and setup-exit cleanup", func() bool {
				_, begun, _ := f.probe.last()
				return begun > before && f.probe.watcher.Following() && f.probe.fences(t) == baseline
			})
			if _, _, after := f.probe.last(); after != delivered {
				t.Fatalf("the resumed setup received %d later records, want none: setup exit must release the fences alone", after-delivered)
			}
			if !f.checkJoined(ghost, topics) {
				t.Fatal("the resumed read lost the actual row or its joined chunks")
			}
			_, resumed, _ := f.probe.last()
			if !f.probe.watcher.ReadAgain(f.probe.watcher.ReadPoint(), "the full-read control") {
				t.Fatal("the full-read control rejected its current point")
			}
			waitFor(t, "the full-read control to sweep the purged row and chunks", func() bool {
				read, begun, _ := f.probe.last()
				return begun > resumed && !read.Resumed && f.probe.watcher.Following() &&
					(row.name == taskRelayName || f.probe.fences(t) == 1)
			})
			if f.checkJoined(ghost, topics) {
				t.Fatal("the full-read control kept the unsupported row")
			}
		})
	}
}

// Every production move/repair route keeps its actual retention option: short outages resume
// known-retention buckets, whereas the task relay reads in full because its external writer purges.
func TestEachWatcherResumesOrReadsInFullAsItsBucketsPurgesAllow(t *testing.T) {
	t.Parallel()
	requireWatcherInventory(t)
	for _, row := range cacheResumeRows {
		t.Run(row.name, func(t *testing.T) {
			if row.name == taskRelayName {
				requireTaskWatcherReadsInFull(t)
				return
			}
			f := openCacheResumeFixture(t, row)
			f.put(t, "kept", false)
			_, before, _ := f.probe.last()
			f.probe.watcher.Disconnected()
			f.probe.mu.Lock()
			f.probe.at = f.probe.at.Add(time.Second)
			f.probe.mu.Unlock()
			if err := f.move(); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the production move's read to finish", func() bool {
				_, begun, _ := f.probe.last()
				return begun > before && f.probe.watcher.Following()
			})
			read, _, _ := f.probe.last()
			if read.Resumed != (row.age > 0) {
				t.Fatalf("%s's move began %+v, want resumed=%v", row.name, read, row.age > 0)
			}
		})
	}
}

// The task policy row uses the watcher taskRelay.open constructed, with its scheduled whole reads
// and no resume option. Its reconnect hook wakes the real repair loop; warm-up lines observe the
// resulting reads without replacing or decorating that watcher.
func requireTaskWatcherReadsInFull(t *testing.T) {
	t.Helper()
	rig := newTaskRig(t)
	_, kv := createTaskBucket(t, rig.url)
	awaitTaskRead(t, rig, 0)
	const claim = "legion-acme-acme-41-1-planner"
	revision := putTask(t, kv, claim, 5)
	rig.tasks.mu.Lock()
	watcher := rig.tasks.watcher
	rig.tasks.mu.Unlock()
	waitFor(t, "the production task watcher to apply the task", func() bool {
		return watcher.Following() && watcher.ReadPoint().Through >= revision
	})
	before := len(rig.harness.logs.String())
	rig.tasks.disconnected()
	if err := rig.tasks.reconnect(t.Context(), rig.harness.client.Connection()); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the production task reconnect to finish a whole read", func() (string, bool) {
		logged := rig.harness.logs.String()[before:]
		completed := logRecords(logged, taskRelayName+" cache warm-up", func(record map[string]any) bool {
			if record["outcome"] != "completed" || record["entries"] != float64(1) || record["from_revision"] != nil {
				t.Errorf("the production task reconnect logged %v, want one whole-read entry with no resume revision", record)
			}
			return true
		})
		return logged, completed > 0 && watcher.Following()
	})
	rig.tasks.mu.Lock()
	record, held := rig.tasks.records[claim]
	rig.tasks.mu.Unlock()
	if !held || record.revision != revision {
		t.Fatalf("after the production task reconnect the cached record is %+v (%v), want revision %d", record, held, revision)
	}
}

func TestEveryMarkerPurgeOfAWatchedBucketWaitsLongerThanItsWatchersResumeAge(t *testing.T) {
	t.Parallel()
	requireMarkerPurgeInventory(t)
}

func cacheProbeLogger() (*slog.Logger, *logtest.Buffer) {
	buffer := &logtest.Buffer{}
	return slog.New(slog.NewJSONHandler(buffer, nil)), buffer
}

// The monitor rebuilds the same real listenerCaches inventory as reconnect and shutdown. A
// disconnect leaves each watcher in NeedsRead; after the monitor's tick, every warm-up is resumed.
func TestTheSelfHealthRebuildResumesEachWatcher(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	log, output := cacheProbeLogger()
	probes := map[string]*cacheReadProbe{}
	options := func(name string) []kvwatch.Option {
		p := newCacheReadProbe()
		probes[name] = p
		return p.options(log)
	}
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1),
		store.WithInterestWatch(options("interest registry")...),
		store.WithRoleClaimWatch(options("role claims")...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { registry.EndWatch(testwait.Context(t)) })
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1),
		session.WithSessionWatch(options("session registry")...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sessions.EndWatch(testwait.Context(t)) })
	ci, err := cistore.Open(t.Context(), client.Conn, logging.New("cache-resume"), cistore.WithReplicas(1),
		cistore.WithWatch(options("cistore")...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ci.EndWatch(testwait.Context(t)) })
	caches := listenerCaches(registry, sessions, ci)
	for name, p := range probes {
		testwait.Receive(t, name+" to be constructed", p.ready)
		waitFor(t, name+" to finish its initial read", p.watcher.Following)
	}
	before := len(output.String())
	for _, cache := range caches {
		cache.cache.Disconnected()
		if !cache.cache.NeedsRead() {
			t.Fatalf("%s has no repair under way, but NeedsRead is false", cache.name)
		}
	}
	probe := func() error { return checkSelfHealth(caches, nil, nil) }
	monitorUntilRecovered(t, "the real listener cache inventory", probe,
		func(err error) bool { return isUnrecoverableSelfHealthFailure(err, client, caches) },
		client.Connected,
		func() error {
			return rebuildListenerDependencies(context.Background(), client, caches, nil, "", nil, nil)
		})
	for name, p := range probes {
		waitFor(t, name+" to finish its rebuilt read", func() bool {
			read, begun, _ := p.last()
			return begun >= 2 && read.Resumed && p.watcher.Following()
		})
		testwait.Until(t, fmt.Sprintf("the rebuilt %s to log its resumed warm-up", name), func() (string, bool) {
			logged := output.String()[before:]
			for line := range strings.SplitSeq(logged, "\n") {
				var record map[string]any
				if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == name+" cache warm-up" && record["outcome"] == "resumed" {
					return logged, true
				}
			}
			return logged, false
		})
	}
}

var _ kvwatch.Cache = (*cacheReadProbe)(nil)
