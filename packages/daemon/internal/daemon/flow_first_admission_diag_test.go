package daemon

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func diagStream(t *testing.T, r *flowLive) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		return "UNKNOWN: read the stream: " + err.Error() + "\n"
	}
	var out strings.Builder
	state := stream.CachedInfo().State
	fmt.Fprintf(&out, "stream: msgs %d, first %d, last %d\n", state.Msgs, state.FirstSeq, state.LastSeq)
	lister := stream.ListConsumers(ctx)
	listed := 0
	for info := range lister.Info() {
		listed++
		fmt.Fprintf(&out, "consumer %s: filter %q %q, policy %v, start seq %d, start time %v, created %s, delivered stream %d consumer %d, ack floor %d, ack pending %d, redelivered %d, pending %d, waiting %d\n",
			info.Name, info.Config.FilterSubject, info.Config.FilterSubjects, info.Config.DeliverPolicy, info.Config.OptStartSeq, info.Config.OptStartTime,
			info.Created.Format(time.RFC3339Nano), info.Delivered.Stream, info.Delivered.Consumer, info.AckFloor.Stream, info.NumAckPending,
			info.NumRedelivered, info.NumPending, info.NumWaiting)
	}
	if err := lister.Err(); err != nil {
		fmt.Fprintf(&out, "UNKNOWN: list the consumers: %v\n", err)
	}
	if listed == 0 {
		out.WriteString("UNKNOWN: the list named no consumer\n")
	}
	return out.String()
}

func diagLastSeq(t *testing.T, r *flowLive) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return stream.CachedInfo().State.LastSeq
}

func TestFlowFirstAdmissionDiag(t *testing.T) {
	key, bound := "FP-1", 90*time.Second
	if os.Getenv("DIAG_CONTROL") != "" {
		key, bound = "FP-2", 5*time.Second
	}
	began := time.Now()
	url := workflowNATS(t)
	r := newFlowLive(t, url, "FP", "", newWaveClock())
	booted := time.Since(began)
	before := diagLastSeq(t, r)
	r.move(1, "todo")
	moved := time.Since(began)
	after := diagLastSeq(t, r)
	deadline := time.Now().Add(bound)
	for !holdsSlot(r.d.state(), key) {
		if time.Now().After(deadline) {
			t.Fatalf("DIAG FAIL: %s held no slot %s after FP-1's move; booted +%s, moved +%s, stream last seq %d before the move and %d after\n%s in the state: %+v\n%s",
				key, bound, booted.Round(time.Millisecond), moved.Round(time.Millisecond), before, after, key, r.d.state().Issues[key], diagStream(t, r))
		}
		time.Sleep(50 * time.Millisecond)
	}
	held := time.Since(began)
	t.Logf("DIAG ok: %s held a slot at +%s, %s after its move at +%s; booted +%s; stream last seq %d before the move and %d after",
		key, held.Round(time.Millisecond), (held - moved).Round(time.Millisecond), moved.Round(time.Millisecond), booted.Round(time.Millisecond), before, after)
	if os.Getenv("DIAG_SHOWLOG") != "" {
		t.Logf("DIAG passing timeline:\n%s\nthe daemon's log:\n%s", diagStream(t, r), r.d.logs.String())
	}
}
