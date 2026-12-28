package cistore_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	rewrittenReaders = 8
	rewrittenReads   = 50
	rewritesInFlight = 1024
)

// TestARecordRewrittenWithoutPauseIsNeverReadAsMissing: the settler's readers read one record while
// a writer writes it again without pause, with the value it holds. Every read finds it, and none
// fails. The control is the same readers over a watch's first delivery: the server counts a
// consumer's pending messages down as it removes the message a write replaces and up again as it
// signals the new one, so a watch made between the two reads no message pending and delivers its
// end marker before the key.
//
//nolint:paralleltest // rewriteWithoutPause fills a CPU until the last read, beside every test it would run with
func TestARecordRewrittenWithoutPauseIsNeverReadAsMissing(t *testing.T) {
	r := newReaderRig(t)
	h := readerHead{"acme", "widgets", "70"}
	r.webhook(h.run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	ctx := testnats.Context(t)
	end := r.rewriteWithoutPause(h.key())
	var missing, failed atomic.Int64
	var readers sync.WaitGroup
	began := time.Now()
	for range rewrittenReaders {
		reader := r.reader(cistore.WithSettlerLookup())
		readers.Go(func() {
			for range rewrittenReads {
				_, held, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha())
				switch {
				case err != nil:
					failed.Add(1)
					t.Logf("a read of the rewritten record: %v", err)
				case !held:
					missing.Add(1)
				}
			}
		})
	}
	readers.Wait()
	took := time.Since(began)
	writes := end()
	const reads = rewrittenReaders * rewrittenReads
	t.Logf("%d reads of the record beside %d writes of it in %s: %d missing, %d failed", reads, writes, took, missing.Load(), failed.Load())
	if missing.Load() != 0 || failed.Load() != 0 {
		t.Fatalf("%d of %d reads beside %d writes of the record answered that it is missing, and %d failed; want none", missing.Load(), reads, writes, failed.Load())
	}
}

func (r *readerRig) rewriteWithoutPause(key string) (end func() (writes int64)) {
	r.t.Helper()
	stored, err := ciBucket(r.t, r.conn).Get(testnats.Context(r.t), key)
	if err != nil {
		r.t.Fatalf("read %s: %v", key, err)
	}
	var refused atomic.Int64
	conn := testnats.Connect(r.t, r.conn.ConnectedUrl())
	r.t.Cleanup(conn.Close)
	js, err := conn.JetStream(natsgo.PublishAsyncMaxPending(rewritesInFlight),
		natsgo.PublishAsyncErrHandler(func(_ natsgo.JetStream, _ *natsgo.Msg, err error) {
			if refused.Add(1) == 1 {
				r.t.Errorf("the stream refused a write of %s: %v", key, err)
			}
		}))
	if err != nil {
		r.t.Fatalf("open the rewriter's JetStream: %v", err)
	}
	var ended atomic.Bool
	started, written := make(chan struct{}), make(chan int64, 1)
	go func() {
		start := sync.OnceFunc(func() { close(started) })
		var writes int64
		for ; !ended.Load(); writes++ {
			if writes == rewritesInFlight {
				start()
			}
			if _, err := js.PublishAsync("$KV."+bus.CIStateBucket+"."+key, stored.Value(), natsgo.StallWait(time.Minute)); err != nil {
				r.t.Errorf("write %s again: %v", key, err)
				break
			}
		}
		start()
		written <- writes
	}()
	testwait.Receive(r.t, "the rewriter to fill its writes in flight", started)
	stop := func() int64 {
		ended.Store(true)
		return testwait.Receive(r.t, "the rewriter to end", written)
	}
	if r.t.Failed() {
		stop()
		r.t.FailNow()
	}
	return func() int64 {
		writes := stop()
		testwait.Receive(r.t, "the stream to answer the rewriter's writes", js.PublishAsyncComplete())
		return writes - refused.Load()
	}
}
