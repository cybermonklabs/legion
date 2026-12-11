package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

func TestShimReconnectIsCountedAfterConnectionCloses(t *testing.T) {
	r := claimMetrics(t)
	h := newBareHarness(t)
	h.ctx = metrics.With(h.ctx, r)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil { t.Fatal(err) }
	h.start(c)
	h.reach(StateReady)
	if body := scrapeClaims(r); !strings.Contains(body, `legion_worker_stream_reconnects_total{kind="shim",project="TEST"} 0`) {
		t.Fatal("the first hello was counted as a reconnect")
	}
	h.conns.Remove(h.token)
	h.must(StreamClosed{Claim: h.token})
	h.connect()
	if body := scrapeClaims(r); !strings.Contains(body, `legion_worker_stream_reconnects_total{kind="shim",project="TEST"} 1`) {
		t.Fatal("the accepted reconnect was not counted")
	}
}

func TestIgnoredHelloStillCountsLaterReconnectOfItsGeneration(t *testing.T) {
	r := claimMetrics(t)
	h := newBareHarness(t)
	h.ctx = metrics.With(h.ctx, r)
	c := fixture(StateLaunchUncertain)
	if err := h.store.PutClaim(h.ctx, c); err != nil { t.Fatal(err) }
	h.start(c)
	hello := StreamHello{Claim: h.token, Generation: c.Generation}
	h.must(hello)
	h.must(hello)
	if body := scrapeClaims(r); !strings.Contains(body, `legion_worker_stream_reconnects_total{kind="shim",project="TEST"} 1`) {
		t.Fatal("the second accepted hello of an uncertain launch was not counted")
	}
	h.m.mu.Lock()
	h.m.claim.Generation++
	h.m.unlock()
	hello.Generation++
	h.must(hello)
	if body := scrapeClaims(r); !strings.Contains(body, `legion_worker_stream_reconnects_total{kind="shim",project="TEST"} 1`) {
		t.Fatal("the first hello of a new generation was counted as a reconnect")
	}
}
