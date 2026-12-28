package cistore

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Each read ask is counted on envoy_ci_read_asks_total by the rule that set its time and by what
// the write did: a record with no suite facts by held, a covered record whose attempt sent no end
// by backstop, one whose attempt ended by run_ended, and an ask whose request still waits as
// pending.
func TestEachReadAskIsCountedByItsReasonAndResult(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	met := metrics.New()
	fake := clocktest.New(planStart)
	store := openStore(t, conn, WithClock(fake), WithReadAsks(NewReadAsks(met)))
	logs := &logtest.Buffer{}
	r := &planRig{
		heldRig: &heldRig{t: t, store: store, z: testSummarizer(store, heldDebounce), pub: &recPub{}, logs: logs, logger: logging.NewWithWriter("test", logs)},
		conn:    conn,
		fake:    fake,
	}
	held, backstop, ended := planHead("86"), planHead("87"), planHead("88")
	r.put(actionsCheckRun(held, "ci", 9861, "900", "in_progress", "", planTime(0)))
	r.put(actionsCheckRun(backstop, "ci", 9871, "900", "in_progress", "", planTime(0)))
	r.deliverRun(backstop, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.put(actionsCheckRun(ended, "ci", 9881, "900", "in_progress", "", planTime(0)))
	r.deliverRun(ended, "900", 1, "completed", "success", planTime(-time.Minute), planTime(3*time.Minute))

	r.wantAsk(ended, planAt(5*time.Minute), "2 minutes after the run's end")
	r.put(actionsCheckRun(ended, "ci", 9881, "900", "completed", "success", planTime(4*time.Minute)))
	r.put(suiteObservation(ended, "900", contracts.GithubActionsAppID, "completed", "success", planTime(4*time.Minute)))
	r.pass(planAt(heldAfter))
	r.pass(planAt(30 * time.Minute))
	r.wantAsk(backstop, planAt(119*time.Minute), "2 hours after the attempt started")

	counts := map[string]string{}
	for line := range strings.Lines(string(met.Text(ReadAsksMetric))) {
		if name, value, ok := strings.Cut(strings.TrimSpace(line), " "); ok && strings.HasPrefix(name, ReadAsksMetric+"{") {
			counts[strings.TrimPrefix(name, ReadAsksMetric)] = value
		}
	}
	for series, want := range map[string]string{
		`{reason="held",result="written"}`:      "1",
		`{reason="held",result="pending"}`:      "2",
		`{reason="backstop",result="written"}`:  "1",
		`{reason="run_ended",result="written"}`: "1",
		`{reason="run_ended",result="pending"}`: "0",
		`{reason="held",result="failed"}`:       "0",
	} {
		if counts[series] != want {
			t.Errorf("%s%s = %q, want %s:\n%s", ReadAsksMetric, series, counts[series], want, met.Text(ReadAsksMetric))
		}
	}
	r.wantReasons(held, "held", "held", "held")
}
