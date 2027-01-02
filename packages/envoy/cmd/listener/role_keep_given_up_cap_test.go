package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// TestAListenerServesItsGivenUpRefusalsAtZeroFromItsStart starts a listener process and reads its
// /metrics once it is ready, before any drain has given a stretch up. The series of the give-ups it
// refused past its hourly cap and of those the missing kept-notices stream refused must each be
// served at 0, so the first refusal of either is an increase. A listener that declared neither
// serves no such sample, which reads as -1 here and fails.
func TestAListenerServesItsGivenUpRefusalsAtZeroFromItsStart(t *testing.T) {
	t.Parallel()
	started := listenertest.Start(t, listenertest.Options{NATSURL: testnats.URL(t), MachineID: "given-up-refusals-at-zero", Token: listenerTestToken})
	started.WaitForOutput(t, readyLine)
	status, body := callListener(t, started.Port, http.MethodGet, "/metrics", "")
	if status != http.StatusOK {
		t.Fatalf("/metrics answered %d: %s", status, body)
	}
	for _, series := range []string{roleKeptGivenUpCappedMetric, roleKeptNoticesUnavailableMetric} {
		if got := counterValue(t, body, series); got != 0 {
			t.Fatalf("a listener just started serves %s at %d, want the series at 0 (-1 is no sample at all)", series, got)
		}
	}
}

// TestNoListenerStoresMoreGivenUpNoticesThanItsHourlyCap spends a listener's given-up budget
// greedily, every minute, for 72 hours from its start. It must refuse everything at the start, give
// exactly 2,000 after an hour, hold no more than 2,000 after a long idle stretch, and give between
// 142,000 and 146,000 in the 72 hours (at most 73 hours' worth, the bound ENVOY_KEPT_NOTICES is
// sized from). A budget made again at a restart must start empty. The control is the count itself:
// a budget that refused everything would give none, and a cap other than 2,000 an hour gives
// another count, each failing the hour's exact count.
func TestNoListenerStoresMoreGivenUpNoticesThanItsHourlyCap(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)
	spend := func(b *keptGivenUpBudget, at time.Time) int {
		taken := 0
		for {
			ok, _ := b.take(at)
			if !ok {
				return taken
			}
			taken++
			if taken > 20_000 {
				t.Fatalf("the budget gave more than 20,000 notices at %s", at)
			}
		}
	}
	budget := newKeptGivenUpBudget(start)
	if ok, first := budget.take(start); ok || !first {
		t.Fatalf("a budget at its start answered taken %v, first refusal %v; want refused, the first refusal", ok, first)
	}
	if ok, first := budget.take(start); ok || first {
		t.Fatalf("a second refusal answered taken %v, first refusal %v; want refused, not the first", ok, first)
	}
	if got := spend(budget, start.Add(time.Hour)); got != 2_000 {
		t.Fatalf("an hour after its start the budget gave %d notices, want 2,000", got)
	}
	if got := spend(budget, start.Add(11*time.Hour)); got != 2_000 {
		t.Fatalf("after ten idle hours the budget gave %d notices, want at most an hour's, 2,000", got)
	}

	greedy := newKeptGivenUpBudget(start)
	total := 0
	for at := start; at.Before(start.Add(72 * time.Hour)); at = at.Add(time.Minute) {
		total += spend(greedy, at)
	}
	if total > 146_000 || total < 142_000 {
		t.Fatalf("spent every minute for 72 hours, the budget gave %d notices, want between 142,000 and 146,000", total)
	}
	if got := spend(newKeptGivenUpBudget(start.Add(72*time.Hour)), start.Add(72*time.Hour)); got != 0 {
		t.Fatalf("a budget made again at a restart gave %d notices at once, want none", got)
	}
}

// TestAGiveUpPastTheCapLeavesTheStretchUnreadAndCountsIt keeps one copy no drain ended on each of
// two lanes, then a filler and an ended copy of another role past them, and runs a pass, which names
// both copies and leaves them waiting for a holder. The stream then removes every message below the
// filler, as age removes them, so a drain of either lane reads from its cursor below the stream's
// first sequence and gives the stretch that held its copy up (below_base). Two passes then run with
// one token in the listener's given-up budget. Before the first walk the refusal series must already
// be exported at 0, as the listener declares it at its start (a series whose first sample is its
// first refusal is dropped by Managed Prometheus). One lane must get its notice; the other must get
// none, keep its cursor before its copy, and the refusal must be counted. Once the budget holds a
// token again, a pass must give the second lane up. The control row has no budget: both lanes get
// their notices in the two passes after the removal and nothing is counted.
func TestAGiveUpPastTheCapLeavesTheStretchUnreadAndCountsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		capped bool
	}{
		{name: "control: no budget"},
		{name: "one token", capped: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			cfg, client, ctx := harness.config, harness.client, testwait.Context(t)
			roles := []string{"given-up-cap-first", "given-up-cap-second"}
			stuck := make(map[string]uint64, len(roles))
			for _, role := range roles {
				stuck[role] = keepUnended(t, client, role)
			}
			filler, err := client.JS().Publish(sweepBlockFiller, []byte("{}"), natsgo.Context(ctx))
			if err != nil {
				t.Fatalf("store a message past the copies: %v", err)
			}
			// A kept message past the filler, which the first pass reads through: the passes after the
			// removal go on from that pass's state, which names both copies, rather than walk every
			// kept copy again.
			keepEnded(t, client, "given-up-cap-other", 0)
			var budget *keptGivenUpBudget
			if row.capped {
				budget = &keptGivenUpBudget{tokens: 1, at: time.Now().Add(time.Hour)}
				cfg.keptGivenUp = budget
			}
			cfg.roleKeptGivenUpCapped = newRoleKeptGivenUpCapped(harness.metrics)
			noticed := func() int {
				t.Helper()
				lanes := 0
				for _, role := range roles {
					notices := givenUpNoticesOf(t, harness.client, role)
					if len(notices) > 1 {
						t.Fatalf("role %s holds %d given-up notices, want at most one", role, len(notices))
					}
					lanes += len(notices)
				}
				return lanes
			}
			countedCapped := func() int64 {
				t.Helper()
				return counterValue(t, metricsBody(t, harness), roleKeptGivenUpCappedMetric)
			}
			if before := countedCapped(); before != 0 {
				t.Fatalf("before the first walk %s reads %d, want the series exported at 0", roleKeptGivenUpCappedMetric, before)
			}
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			for _, role := range roles {
				if !slices.ContainsFunc(sweep.held.lanes[role][0], func(c keptIndexCopy) bool { return c.seq == stuck[role] }) {
					t.Fatalf("UNKNOWN: after the first pass the sweep does not name role %s's copy at %d, so no drain need read the lane once the copy leaves the stream", role, stuck[role])
				}
			}
			if got, counted := noticed(), countedCapped(); got != 0 || counted != 0 {
				t.Fatalf("UNKNOWN: the first pass, with both copies still in the stream, gave up %d lanes and counted %d refusals, want none", got, counted)
			}
			if err := client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: filler.Sequence}, natsgo.Context(ctx)); err != nil {
				t.Fatalf("remove the messages below %d from the stream, as age removes them: %v", filler.Sequence, err)
			}
			if _, first, _, err := client.StreamPosition(ctx); err != nil || first != filler.Sequence {
				t.Fatalf("UNKNOWN: the stream's first sequence is %d (%v), want %d, past both copies %v", first, err, filler.Sequence, stuck)
			}
			sweepAgain(t, cfg, sweep)
			sweepAgain(t, cfg, sweep)
			if !row.capped {
				if got, counted := noticed(), countedCapped(); got != len(roles) || counted != 0 {
					t.Fatalf("with no budget the passes gave up %d lanes and counted %d refusals, want %d and none", got, counted, len(roles))
				}
				return
			}
			if got, counted := noticed(), countedCapped(); got != 1 || counted < 1 {
				t.Fatalf("with one token the passes gave up %d lanes and counted %d refusals, want one lane and at least one refusal", got, counted)
			}
			for _, role := range roles {
				if len(givenUpNoticesOf(t, client, role)) != 0 {
					continue
				}
				cursor, err := client.ReadKeptRoleCursor(ctx, role)
				if err != nil {
					t.Fatalf("read role %s's cursor: %v", role, err)
				}
				if cursor.Cursor.Kept >= stuck[role] || cursor.Cursor.GivenUp != "" {
					t.Fatalf("past the cap role %s's cursor is %+v, want it left before its copy at %d, which no notice holds", role, cursor.Cursor, stuck[role])
				}
			}
			budget.mu.Lock()
			budget.tokens = 1
			budget.mu.Unlock()
			sweepAgain(t, cfg, sweep)
			sweepAgain(t, cfg, sweep)
			if got := noticed(); got != len(roles) {
				t.Fatalf("once the budget held a token again the passes gave up %d lanes, want %d", got, len(roles))
			}
		})
	}
}

func givenUpNoticesOf(t *testing.T, client *bus.Client, role string) []bus.KeptLaneGivenUp {
	t.Helper()
	stored := keptNoticesOn(t, client, bus.KeptNoticeGivenUpSubject(role))
	notices := make([]bus.KeptLaneGivenUp, 0, len(stored))
	for _, msg := range stored {
		var notice bus.KeptLaneGivenUp
		if err := json.Unmarshal(msg.Data, &notice); err != nil {
			t.Fatalf("decode the given-up notice at %d: %v", msg.Sequence, err)
		}
		notices = append(notices, notice)
	}
	return notices
}

func keptNoticesOn(t *testing.T, client *bus.Client, subject string) []*natsgo.RawStreamMsg {
	t.Helper()
	info, err := client.JS().StreamInfo(topology.KeptNoticesStream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the kept-notices stream: %v", err)
	}
	var found []*natsgo.RawStreamMsg
	for seq := info.State.FirstSeq; seq != 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := client.JS().GetMsg(topology.KeptNoticesStream, seq, natsgo.Context(testwait.Context(t)))
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read the kept-notices stream at %d: %v", seq, err)
		}
		if msg.Subject == subject {
			found = append(found, msg)
		}
	}
	return found
}
