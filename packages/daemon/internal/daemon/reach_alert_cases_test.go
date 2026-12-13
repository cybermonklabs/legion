package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEachReachAlertCaseHasItsRequiredBoundary(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name string
		controller bool
		err error
		background bool
		bound time.Duration
		word string
	}{
		{"worker-not-back", false, nil, false, 20*time.Minute, fleetalert.ClaimUnreachable.Word},
		{"worker-guard", false, nil, true, time.Hour, fleetalert.ClaimRelaunchRefused.Word},
		{"worker-launcher", false, runtime.ErrLauncherNotConnected, false, 0, fleetalert.ClaimRelaunchRefused.Word},
		{"worker-siblings", false, runtime.ErrRelaunchReplacesPod, false, 0, fleetalert.ClaimRelaunchRefused.Word},
		{"worker-outlived", false, runtime.ErrProcessOutlivedStop, false, 0, fleetalert.ClaimRelaunchRefused.Word},
		{"worker-tree", false, supervise.ErrTreeRefusesLaunch, false, time.Hour, fleetalert.ClaimRelaunchRefused.Word},
		{"worker-queued-wake", false, errors.New("a wake waits its turn"), false, time.Hour, fleetalert.ClaimRelaunchRefused.Word},
		{"worker-compaction", false, errors.New("compaction in flight"), false, time.Hour, fleetalert.ClaimRelaunchRefused.Word},
		{"worker-store-read", false, errors.New("claim read failed"), false, time.Hour, fleetalert.ClaimRelaunchRefused.Word},
		{"controller-not-back", true, nil, false, 20*time.Minute, fleetalert.ControllerUnreachable.Word},
		{"controller-guard", true, nil, true, 0, fleetalert.ControllerRelaunchRefused.Word},
		{"controller-outlived", true, runtime.ErrProcessOutlivedStop, false, 0, fleetalert.ControllerRelaunchRefused.Word},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			r := newReachRig(t, true); c := settledWorker(t); if scenario.controller { c = reachController(t) }
			c.ActivityBackground, r.relaunch = scenario.background, scenario.err
			r.sweepAt(21*time.Minute, c)
			if scenario.bound == 0 { if r.lines(scenario.word) != 1 { t.Fatalf("no immediate alert: %s", r.logged.String()) }; return }
			for _, offset := range []time.Duration{-time.Second, 0, time.Second} {
				r.sweepAt(21*time.Minute+scenario.bound+offset, r.with(c))
				want := 1; if offset < 0 { want = 0 }
				if n := r.lines(scenario.word); n != want { t.Fatalf("at bound %+s: %d lines, want %d: %s", offset, n, want, r.logged.String()) }
			}
		})
	}
	for _, failed := range []bool{false, true} {
		t.Run("list-failed-"+map[bool]string{false:"no",true:"yes"}[failed], func(t *testing.T) {
			r := newReachRig(t, false); c := settledWorker(t)
			word := fleetalert.NoLiveSession.Word; if failed { word = fleetalert.SessionListUnreadable.Word; r.listErr = errors.New("503 refilling") }
			r.at(time.Minute); r.sweep(c)
			for _, offset := range []time.Duration{-time.Second, 0, time.Second} {
				r.at(21*time.Minute+offset); r.sweep(r.with(c)); want := 1; if offset < 0 { want = 0 }
				if r.lines(word) != want || r.reach(c.Token).Unreachable() || len(r.relaunched) != 0 { t.Fatalf("list at %+s: %s", offset, r.logged.String()) }
			}
		})
	}
}

func TestEachClaimAlertCarriesItsOwnClaim(t *testing.T) {
	t.Parallel()
	for _, controller := range []bool{false, true} {
		for _, refused := range []bool{false, true} {
			t.Run(map[bool]string{false:"worker",true:"controller"}[controller]+map[bool]string{false:"-not-back",true:"-refused"}[refused], func(t *testing.T) {
				r := newReachRig(t, true); c := settledWorker(t); if controller { c = reachController(t) }; if refused { r.relaunch = runtime.ErrLauncherNotConnected }
				r.sweepAt(21*time.Minute, c); r.sweepAt(41*time.Minute, r.with(c))
				count := 0
				for _, line := range strings.Split(r.logged.String(), "\n") {
					var entry map[string]any; if json.Unmarshal([]byte(line), &entry) != nil || !strings.HasPrefix(fmtMessage(entry), fleetalert.Prefix) { continue }
					count++; if entry["claim"] != string(c.Token) || entry["claim"] == "" { t.Fatalf("producer emitted %s for claim %s", line, c.Token) }
				}
				if count != 1 { t.Fatalf("fleet lines %d: %s", count, r.logged.String()) }
			})
		}
	}
	for _, failed := range []bool{false, true} {
		r := newReachRig(t, false); if failed { r.listErr = errors.New("503") }; r.at(time.Minute); r.sweep(); r.at(21*time.Minute); r.sweep()
		for _, line := range strings.Split(r.logged.String(), "\n") { var entry map[string]any; if json.Unmarshal([]byte(line), &entry) == nil && strings.HasPrefix(fmtMessage(entry), fleetalert.Prefix) { if value, ok := entry["claim"]; ok && value != "" { t.Fatalf("fleet case fabricated claim: %s", line) } } }
	}
}
func fmtMessage(entry map[string]any) string { value, _ := entry["msg"].(string); return value }

type reachLines struct {
	mu sync.Mutex
	open map[fleetalert.Line]bool
	refuse bool
	puts int
}
func (s *reachLines) OpenLines(context.Context) ([]fleetalert.Line, error) { s.mu.Lock(); defer s.mu.Unlock(); var lines []fleetalert.Line; for l := range s.open { lines = append(lines, l) }; return lines, nil }
func (s *reachLines) PutLine(_ context.Context, l fleetalert.Line) error { s.mu.Lock(); defer s.mu.Unlock(); s.puts++; if s.refuse { return errors.New("store refused PutLine") }; if s.open == nil { s.open = map[fleetalert.Line]bool{} }; s.open[l] = true; return nil }
func (s *reachLines) DeleteLine(_ context.Context, l fleetalert.Line) error { s.mu.Lock(); defer s.mu.Unlock(); delete(s.open, l); return nil }

func TestARefusedFleetLineRecordIsRetriedWithoutAnotherLogLine(t *testing.T) {
	t.Parallel()
	r := newReachRig(t, false); lines := &reachLines{refuse: true}; if err := r.k.alerts.Load(context.Background(), lines); err != nil { t.Fatal(err) }
	r.relaunch = runtime.ErrLauncherNotConnected; c := settledWorker(t); r.sweepAt(21*time.Minute, c)
	lines.mu.Lock(); lines.refuse = false; lines.mu.Unlock()
	r.sweepAt(22*time.Minute, r.with(c))
	lines.mu.Lock(); defer lines.mu.Unlock()
	if lines.puts != 2 || !lines.open[fleetalert.Line{Word: fleetalert.ClaimRelaunchRefused.Word, Claim: string(c.Token)}] || r.lines(fleetalert.ClaimRelaunchRefused.Word) != 1 { t.Fatalf("puts %d, lines %+v, log %s", lines.puts, lines.open, r.logged.String()) }
}

func TestAStoredLineWhoseCaseNoLongerHoldsIsClosedByTheFirstSweep(t *testing.T) {
	t.Parallel()
	r := newReachRig(t, false); c := settledWorker(t)
	lines := &reachLines{open: map[fleetalert.Line]bool{}}
	for _, kind := range []fleetalert.Case{fleetalert.ClaimUnreachable, fleetalert.ClaimRelaunchRefused, fleetalert.ControllerUnreachable, fleetalert.ControllerRelaunchRefused, fleetalert.NoLiveSession, fleetalert.SessionListUnreadable, fleetalert.NewerProcessRefused} {
		token := string(c.Token); if kind == fleetalert.NoLiveSession || kind == fleetalert.SessionListUnreadable { token = "" }; lines.open[fleetalert.Line{Word:kind.Word, Claim:token}] = true
	}
	if err := r.k.alerts.Load(context.Background(), lines); err != nil { t.Fatal(err) }
	r.sweepAt(time.Minute, c)
	lines.mu.Lock(); defer lines.mu.Unlock()
	if len(lines.open) != 1 || !lines.open[fleetalert.Line{Word:fleetalert.NewerProcessRefused.Word, Claim:string(c.Token)}] { t.Fatalf("first sweep left %+v", lines.open) }
}
