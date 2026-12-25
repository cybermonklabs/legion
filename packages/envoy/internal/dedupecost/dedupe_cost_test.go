package dedupecost

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const profileRate = 4096

func init() { runtime.MemProfileRate = profileRate }

type shape struct {
	name string
	id   func(rng *rand.Rand, k int) string
}

var shapes = []shape{
	{"listener-ci-126B", func(rng *rand.Rand, _ int) string {
		return fmt.Sprintf("ci-webhook.%016x%016x%016x%016x:envoy.ci.copies.acme.widgets.workflow_job.completed",
			rng.Uint64(), rng.Uint64(), rng.Uint64(), rng.Uint64())
	}},
	{"uuid-36B", func(rng *rand.Rand, _ int) string {
		a, b := rng.Uint64(), rng.Uint64()
		return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", a>>32, (a>>16)&0xffff, a&0xffff, b>>48, b&0xffffffffffff)
	}},
}

type reading struct {
	Shape        string           `json:"shape"`
	IDLen        int              `json:"id_len"`
	Messages     int              `json:"messages"`
	WithIDs      bool             `json:"with_ids"`
	HeapDelta    int64            `json:"heap_alloc_delta"`
	StoredMsgs   uint64           `json:"stored_msgs"`
	PublishS     float64          `json:"publish_s"`
	SiteDeltas   map[string]int64 `json:"site_deltas"`
	HeapAllocEnd uint64           `json:"heap_alloc_end"`
}

func liveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func sites() map[string]int64 {
	n, _ := runtime.MemProfile(nil, true)
	recs := make([]runtime.MemProfileRecord, n+64)
	n, _ = runtime.MemProfile(recs, true)
	out := map[string]int64{}
	for _, r := range recs[:n] {
		objs, bytes := r.InUseObjects(), r.InUseBytes()
		if objs <= 0 || bytes <= 0 {
			continue
		}
		scaled := float64(bytes) / (1 - math.Exp(-float64(bytes)/float64(objs)/profileRate))
		site := "(other)"
		frames := runtime.CallersFrames(r.Stack())
		for {
			f, more := frames.Next()
			if rest, ok := strings.CutPrefix(f.Function, "github.com/nats-io/nats-server/v2/server."); ok {
				site = rest
				break
			}
			if !more {
				break
			}
		}
		out[site] += int64(scaled)
	}
	return out
}

func measure(t *testing.T, sh shape, n int, withIDs bool) reading {
	dir := t.TempDir()
	s, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: dir,
		NoLog: true, NoSigs: true, JetStreamMaxStore: 1 << 40, JetStreamMaxMemory: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	s.Start()
	defer s.Shutdown()
	if !s.ReadyForConnections(10 * time.Second) {
		t.Fatal("server not ready")
	}
	nc, err := nats.Connect(s.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc, jetstream.WithPublishAsyncMaxPending(4096))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "DD", Subjects: []string{"dd.>"}, Storage: jetstream.FileStorage,
		Retention: jetstream.LimitsPolicy, MaxAge: 72 * time.Hour, Duplicates: 72 * time.Hour, Discard: jetstream.DiscardNew})
	if err != nil {
		t.Fatal(err)
	}
	header := jetstream.MsgIDHeader
	if !withIDs {
		header = "Hub-Control-Id"
	}
	rng := rand.New(rand.NewPCG(7, uint64(n)))
	payload := []byte("0123456789abcdef")
	time.Sleep(time.Second)
	heap0, sites0 := liveHeap(), sites()
	began := time.Now()
	futures := make([]jetstream.PubAckFuture, 0, 4096)
	idLen := 0
	for k := range n {
		m := nats.NewMsg("dd.x")
		id := sh.id(rng, k)
		idLen = len(id)
		m.Header.Set(header, id)
		m.Data = payload
		f, err := js.PublishMsgAsync(m)
		if err != nil {
			t.Fatal(err)
		}
		futures = append(futures, f)
		if len(futures) == cap(futures) || k == n-1 {
			for _, f := range futures {
				select {
				case <-f.Ok():
				case err := <-f.Err():
					t.Fatalf("publish: %v", err)
				}
			}
			futures = futures[:0]
		}
	}
	publishS := time.Since(began).Seconds()
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != uint64(n) {
		t.Fatalf("stored %d of %d", info.State.Msgs, n)
	}
	futures = nil
	time.Sleep(15 * time.Second)
	heap1, sites1 := liveHeap(), sites()
	deltas := map[string]int64{}
	for k, v := range sites1 {
		if d := v - sites0[k]; d > 1<<20 || d < -(1<<20) {
			deltas[k] = d
		}
	}
	r := reading{Shape: sh.name, IDLen: idLen, Messages: n, WithIDs: withIDs, HeapDelta: int64(heap1) - int64(heap0),
		StoredMsgs: info.State.Msgs, PublishS: publishS, SiteDeltas: deltas, HeapAllocEnd: heap1}
	runtime.KeepAlive(stream)
	return r
}

func TestDuplicateMapHeapPerMessageID(t *testing.T) {
	counts := []int{100_000, 10_000_000}
	if v := os.Getenv("LEGION_DEDUPE_COST_COUNTS"); v != "" {
		counts = nil
		for _, f := range strings.Split(v, ",") {
			n, err := strconv.Atoi(f)
			if err != nil {
				t.Fatal(err)
			}
			counts = append(counts, n)
		}
	}
	var readings []reading
	type summary struct {
		Shape          string             `json:"shape"`
		IDLen          int                `json:"id_len"`
		Messages       int                `json:"messages"`
		BytesPerID     float64            `json:"heap_delta_bytes_per_id"`
		SiteBytesPerID map[string]float64 `json:"site_bytes_per_id"`
	}
	var sums []summary
	for _, n := range counts {
		for _, sh := range shapes {
			ctl := measure(t, sh, n, false)
			ids := measure(t, sh, n, true)
			readings = append(readings, ctl, ids)
			per := map[string]float64{}
			for k := range ids.SiteDeltas {
				per[k] = float64(ids.SiteDeltas[k]-ctl.SiteDeltas[k]) / float64(n)
			}
			s := summary{Shape: sh.name, IDLen: ids.IDLen, Messages: n,
				BytesPerID: float64(ids.HeapDelta-ctl.HeapDelta) / float64(n), SiteBytesPerID: per}
			sums = append(sums, s)
			b, _ := json.Marshal(s)
			t.Logf("RESULT %s", b)
		}
	}
	out := map[string]any{"server_version": server.VERSION, "go_version": runtime.Version(), "profile_rate": profileRate,
		"summaries": sums, "readings": readings}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "dedupe-cost.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%s", b)
}
