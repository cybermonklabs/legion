//go:build leancopy

package leancopy_test

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"os"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leanlink"
)

func requireLean(tb testing.TB) {
	tb.Helper()
	if leanlink.Available {
		return
	}
	if leanlink.Expected() {
		tb.Fatal("no Lean copy is linked, though this run expects one (the tag leancopy or LEGION_LEAN_EXPECTED): build with the tags leancopy and cgo and the entry's archive, as cores.bzl's entry tests do")
	}
	tb.Skip("built without the tags leancopy and cgo: no Lean copy is linked")
}

type stepFunc func(agentsession.State, agentsession.Event) (agentsession.State, []agentsession.Effect)

func firstDifference(t testing.TB, step stepFunc, r run, seen map[string]int) (int, string) {
	t.Helper()
	at := -1
	var want, got []byte
	var err error
	leanlink.Batch("agent-session comparison", func() {
		var h *leanlink.Handle
		h, err = leancopy.AgentSession.Load(agentsession.EncodeState(r.start))
		if err != nil {
			return
		}
		defer h.Close()
		s := r.start
		for i, e := range r.events {
			next, effects := step(s, e)
			got, err = h.Step(leancopy.EncodeEvent(e))
			if err != nil {
				at = i
				return
			}
			if want = leancopy.EncodeStep(next, effects); !bytes.Equal(got, want) {
				at = i
				return
			}
			if seen != nil {
				seen[fmt.Sprintf("%T", e)]++
				if cf, ok := e.(agentsession.CompactFailed); ok {
					if cf.HistoryRefused && len(effects) > 0 {
						seen[stoppedByRefusedRepair]++
					}
					if cf.Interrupted {
						seen[clearedByInterruption]++
					}
				}
				for _, effect := range effects {
					seen[fmt.Sprintf("%T", effect)]++
				}
			}
			s = next
		}
	})
	if at == -1 {
		if err != nil {
			t.Fatalf("the copy does not load the start state %+v: %v", r.start, err)
		}
		return -1, ""
	}
	if err != nil {
		t.Fatalf("events[%d] %s: %v", at, leancopy.FormatEvent(r.events[at]), err)
	}
	return at, fmt.Sprintf("events[%d] %s: %s", at, leancopy.FormatEvent(r.events[at]), differ(t, want, got))
}

func differ(t testing.TB, goBytes, leanBytes []byte) string {
	goState, goEffects, err := leancopy.DecodeStep(goBytes)
	if err != nil {
		t.Fatalf("Go's encoding of its own answer does not decode: %v", err)
	}
	leanState, leanEffects, err := leancopy.DecodeStep(leanBytes)
	if err != nil {
		return "the copy's answer does not decode: " + err.Error()
	}
	if !reflect.DeepEqual(goState, leanState) {
		return fieldDifference("State", reflect.ValueOf(goState), reflect.ValueOf(leanState))
	}
	return fmt.Sprintf("the effects are %s in Go and %s in the copy", effectList(goEffects), effectList(leanEffects))
}

func effectList(effects []agentsession.Effect) string {
	words := make([]string, len(effects))
	for i, e := range effects {
		words[i] = fmt.Sprintf("%T%+v", e, e)
	}
	return "[" + strings.Join(words, " ") + "]"
}

func fieldDifference(path string, g, l reflect.Value) string {
	if g.Kind() == reflect.Struct {
		for i := range g.NumField() {
			if !reflect.DeepEqual(g.Field(i).Interface(), l.Field(i).Interface()) {
				return fieldDifference(path+"."+g.Type().Field(i).Name, g.Field(i), l.Field(i))
			}
		}
	}
	return fmt.Sprintf("%s is %+v in Go and %+v in the copy", path, g.Interface(), l.Interface())
}

func runs() []run {
	out := make([]run, 0, 2*seedCount)
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		pair := runsForSeed(seed)
		out = append(out, pair[:]...)
	}
	return out
}

func runsForSeed(seed uint64) [2]run {
	r := generate(seeded(seed), runLength)
	half := len(r.events) / 2
	s := r.start
	for _, e := range r.events[:half] {
		s, _ = agentsession.Step(s, e)
	}
	return [2]run{r, {start: s, events: r.events[half:]}}
}

var stepTypes = []any{
	agentsession.Opened{}, agentsession.Input{}, agentsession.TurnStarted{}, agentsession.Reply{},
	agentsession.ToolPlanned{}, agentsession.ToolStarted{}, agentsession.ToolResult{}, agentsession.CancelRequested{},
	agentsession.CancelApplied{}, agentsession.TurnEnded{}, agentsession.Checkpoint{},
	agentsession.LeaseLost{}, agentsession.Recovered{}, agentsession.ContextFull{},
	agentsession.CompactFailed{}, agentsession.LimitReached{}, agentsession.StopRequested{},
	agentsession.ChildrenStopping{}, agentsession.ChildStopped{}, agentsession.StopComplete{},
	agentsession.HoldSet{}, agentsession.HoldReleased{}, agentsession.ProcessesEnded{},
	agentsession.ProcessesLost{}, agentsession.CallsFenced{}, agentsession.EvidenceAsked{},
	agentsession.CompleteRefused{}, agentsession.RetryStops{}, agentsession.LaunchReserved{},
	agentsession.StartTurn{}, agentsession.CallModel{}, agentsession.PlanTool{}, agentsession.RunTool{},
	agentsession.KillTool{}, agentsession.ApplyCancel{}, agentsession.MarkMayHaveRun{}, agentsession.Attach{},
	agentsession.CompactSkipped{}, agentsession.EndTurn{}, agentsession.Compact{},
	agentsession.EndProcesses{}, agentsession.CompleteStop{},
}

const stoppedByRefusedRepair = "CompactFailed{HistoryRefused} stopping a turn"

const clearedByInterruption = "CompactFailed{Interrupted} retiring a compaction on takeover"

func TestStepAgreesWithLean(t *testing.T) {
	requireLean(t)
	if os.Getenv("LEANCOPY_SEED") != "" || os.Getenv("LEANCOPY_COUNT") != "" ||
		os.Getenv("LEANCOPY_DURATION") != "" || os.Getenv("LEANCOMPARE_PLANT") == "1" {
		compareSeedRange(t)
		return
	}
	all := runs()
	generated := map[string]int{}
	for i, r := range all {
		if at, diff := firstDifference(t, agentsession.Step, r, generated); at >= 0 {
			t.Fatalf("run %d: the Go step and its Lean copy differ first at %s\n%s", i,
				diff, leancopy.FormatSchedule(r.start, r.events[:at+1]))
		}
	}
	saved := schedules(t)
	pinned := map[string]int{}
	for name, r := range saved {
		if at, diff := firstDifference(t, agentsession.Step, r, pinned); at >= 0 {
			t.Fatalf("schedule %s: the Go step and its Lean copy differ first at %s", name, diff)
		}
	}
	seen := maps.Clone(generated)
	for name, n := range pinned {
		seen[name] += n
	}
	for _, typ := range stepTypes {
		if name := fmt.Sprintf("%T", typ); seen[name] == 0 {
			t.Errorf("no run or schedule reached %s, so the comparison says nothing of it", name)
		}
	}
	for _, outcome := range []string{stoppedByRefusedRepair, clearedByInterruption} {
		if pinned[outcome] == 0 {
			t.Errorf("no saved schedule reached %s, so its comparison rests on random runs", outcome)
		}
	}
	t.Logf("compared %d runs and %d saved schedules; the runs reached %v; the schedules reached %v",
		len(all), len(saved), generated, pinned)
	for _, f := range plantedFaults() {
		t.Run(f.name, func(t *testing.T) {
			r, want := firstChange(t, all, f.step)
			got, diff := firstDifference(t, f.step, r, nil)
			if got != want {
				t.Fatalf("the faulted step first differs from the copy at event %d, want event %d, the first it changes\n%s",
					got, want, diff)
			}
			t.Logf("the comparison failed as planted: %s", diff)
		})
	}
}

func TestStopSchedulesAgreeWithLean(t *testing.T) {
	requireLean(t)
	saved := schedules(t)
	compared := 0
	for _, name := range slices.Sorted(maps.Keys(saved)) {
		if !strings.HasPrefix(name, "stop-") {
			continue
		}
		compared++
		r := saved[name]
		if at, diff := firstDifference(t, agentsession.Step, r, nil); at >= 0 {
			t.Fatalf("schedule %s: Go and Lean differ first at %s", name, diff)
		}
	}
	if compared == 0 {
		t.Fatal("UNKNOWN: no stop schedules were found")
	}
	t.Logf("compared %d stop schedules", compared)
}

func compareSeedRange(t *testing.T) {
	t.Helper()
	base, count := seedBase, seedCount
	if v := os.Getenv("LEANCOPY_SEED"); v != "" {
		var err error
		base, err = strconv.ParseUint(v, 10, 64)
		if err != nil {
			t.Fatalf("LEANCOPY_SEED: %v", err)
		}
	}
	countText := os.Getenv("LEANCOPY_COUNT")
	if countText != "" {
		var err error
		count, err = strconv.Atoi(countText)
		if err != nil || count < 0 {
			t.Fatalf("LEANCOPY_COUNT: %q is not a non-negative seed count", countText)
		}
	}
	var duration time.Duration
	if v := os.Getenv("LEANCOPY_DURATION"); v != "" {
		if countText != "" {
			t.Fatal("set LEANCOPY_COUNT or LEANCOPY_DURATION, not both")
		}
		var err error
		duration, err = time.ParseDuration(v)
		if err != nil || duration <= 0 {
			t.Fatalf("LEANCOPY_DURATION: %q is not a positive duration", v)
		}
	}

	path := os.Getenv("LEANCOPY_FAILURES")
	plant := os.Getenv("LEANCOMPARE_PLANT") == "1"
	began, compared := time.Now(), 0
	for (duration == 0 && compared < count) || (duration > 0 && time.Since(began) < duration) {
		seed := base + uint64(compared)
		if seed < base {
			t.Error("the seed range exceeds uint64")
			break
		}
		step := stepFunc(agentsession.Step)
		if plant && compared == 0 {
			step = stepWithWrongSeq
		}
		for _, r := range runsForSeed(seed) {
			if at, diff := firstDifference(t, step, r, nil); at >= 0 {
				t.Errorf("seed %d: the Go step and its Lean copy differ first at %s\n%s",
					seed, diff, leancopy.FormatSchedule(r.start, r.events[:at+1]))
				if path != "" {
					f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
					if err == nil {
						_, err = fmt.Fprintln(f, seed)
						err = cmp.Or(err, f.Close())
					}
					if err != nil {
						t.Errorf("LEANCOPY_FAILURES: %v", err)
					}
				}
				break
			}
		}
		compared++
	}
	t.Logf("leancopy seeds: first=%d count=%d", base, compared)
}

func stepWithWrongSeq(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	next, effects := agentsession.Step(s, e)
	next.Seq++
	return next, effects
}

func FuzzStepAgreesWithLean(f *testing.F) {
	plant := os.Getenv("LEANCOMPARE_PLANT") == "1"
	f.Fuzz(func(t *testing.T, input []byte) {
		requireLean(t)
		defer func() {
			if t.Failed() {
				t.Logf("leancopy fuzz input: []byte(%q)", input)
			}
		}()
		r := generate(&byteSource{b: input}, 4*runLength)
		step := stepFunc(agentsession.Step)
		if plant {
			step = stepWithWrongSeq
		}
		if at, diff := firstDifference(t, step, r, nil); at >= 0 {
			t.Fatalf("the Go step and its Lean copy differ first at %s\n%s", diff,
				leancopy.FormatSchedule(r.start, r.events[:at+1]))
		}
	})
}

type plantedFault struct {
	name string
	step stepFunc
}

func plantedFaults() []plantedFault {
	return []plantedFault{
		{"RunTool for a started call", func(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
			next, effects := agentsession.Step(s, e)
			out := make([]agentsession.Effect, len(effects))
			for i, effect := range effects {
				if m, ok := effect.(agentsession.MarkMayHaveRun); ok {
					effect = agentsession.RunTool{Call: m.Call}
				}
				out[i] = effect
			}
			if len(out) == 0 {
				out = nil
			}
			return next, out
		}},
		{"a not_started result dropped", stepDropsNotStarted},
	}
}

func firstChange(t *testing.T, all []run, step stepFunc) (run, int) {
	t.Helper()
	for _, r := range all {
		s := r.start
		for i, e := range r.events {
			want, wantEffects := agentsession.Step(s, e)
			got, gotEffects := step(s, e)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotEffects, wantEffects) {
				return r, i
			}
			s = want
		}
	}
	t.Fatal("no fixed run has an event this fault changes")
	return run{}, 0
}

func TestRulesAgreeWithLean(t *testing.T) {
	requireLean(t)
	edges := []int64{-1 << 63, -1, 0, 1, 2, 999, 1000, 1001, 1<<63 - 1}
	var cases []leancopy.AcceptCase
	for _, epoch := range edges[2:5] {
		for _, wepoch := range edges[1:5] {
			for _, expires := range edges {
				for _, now := range edges {
					cases = append(cases, leancopy.AcceptCase{Head: agentsession.Head{Epoch: epoch, ExpiresAt: expires},
						W: agentsession.Write{Epoch: wepoch}, Now: now})
				}
			}
		}
	}
	accept := func(name string, rule func(agentsession.Head, agentsession.Write, int64) bool) error {
		for _, c := range cases {
			var w leancodec.Writer
			leancopy.PutAcceptCase(&w, c)
			got, err := leancopy.AgentSession.RoundTrip(leancopy.KindAccept, w.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			r := leancodec.NewReader(got)
			lean := r.Bool()
			if err := r.Done(); err != nil {
				t.Fatal(err)
			}
			if want := rule(c.Head, c.W, c.Now); lean != want {
				return fmt.Errorf("%s(%+v): the copy answers %v and Go %v", name, c, lean, want)
			}
		}
		return nil
	}
	if err := accept("Accept", agentsession.Accept); err != nil {
		t.Fatal(err)
	}
	for _, e := range []agentsession.Entry{{Seq: 1}, {Seq: 7, Dup: true}, {Seq: -1 << 63}, {Seq: 1<<63 - 1, Dup: true}} {
		var w leancodec.Writer
		leancopy.PutEntry(&w, e)
		got, err := leancopy.AgentSession.RoundTrip(leancopy.KindAdmit, w.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		r := leancodec.NewReader(got)
		if ack := leancopy.GetAck(r); r.Done() != nil || ack != agentsession.Admit(e) {
			t.Fatalf("Admit(%+v): the copy answers %+v (%v) and Go %+v", e, ack, r.Done(), agentsession.Admit(e))
		}
	}
	t.Run("an Accept that ignores expiry", func(t *testing.T) {
		err := accept("the planted Accept", func(h agentsession.Head, w agentsession.Write, _ int64) bool { return w.Epoch == h.Epoch })
		if err == nil {
			t.Fatal("the planted Accept agrees with the copy on every case")
		}
		t.Logf("the comparison failed as planted: %v", err)
	})
}

func TestCodecAgreesWithLean(t *testing.T) {
	requireLean(t)
	var (
		states  []agentsession.State
		calls   []agentsession.Call
		tools   []agentsession.ToolCall
		events  []agentsession.Event
		effects []agentsession.Effect
	)
	for _, r := range runs()[:40] {
		s := r.start
		for _, e := range r.events {
			var out []agentsession.Effect
			s, out = agentsession.Step(s, e)
			states = append(states, s)
			calls = append(calls, s.Calls...)
			events = append(events, e)
			effects = append(effects, out...)
			if reply, ok := e.(agentsession.Reply); ok {
				tools = append(tools, reply.Calls...)
			}
		}
	}
	for _, s := range states {
		var w leancodec.Writer
		leancopy.PutState(&w, s)
		if !bytes.Equal(w.Bytes(), agentsession.EncodeState(s)) {
			t.Fatalf("leancopy and agentsession.EncodeState write %+v differently", s)
		}
	}
	for _, err := range []error{
		leancodec.RoundTrip(leancopy.AgentSession, leancopy.KindState, states, leancopy.PutState, leancopy.GetState, leancopy.MarkState),
		leancodec.RoundTrip(leancopy.AgentSession, leancopy.KindCall, calls, leancopy.PutCall, leancopy.GetCall, leancopy.MarkCall),
		leancodec.RoundTrip(leancopy.AgentSession, leancopy.KindToolCall, tools, leancopy.PutToolCall, leancopy.GetToolCall, leancopy.MarkToolCall),
		leancodec.RoundTrip(leancopy.AgentSession, leancopy.KindEvent, events, leancopy.PutEvent, leancopy.GetEvent, leancopy.MarkEvent),
		leancodec.RoundTrip(leancopy.AgentSession, leancopy.KindEffect, effects, leancopy.PutEffect, leancopy.GetEffect, leancopy.MarkEffect),
	} {
		if err != nil {
			t.Error(err)
		}
	}
}

func TestLeanRefusesInvalidUTF8(t *testing.T) {
	requireLean(t)
	for _, tc := range []struct {
		id   agentsession.CallID
		fail bool
	}{
		{"é", false},
		{"\xc3\x28", true},
	} {
		var w leancodec.Writer
		leancopy.PutToolCall(&w, agentsession.ToolCall{ID: tc.id})
		if _, err := leancopy.AgentSession.RoundTrip(leancopy.KindToolCall, w.Bytes()); (err != nil) != tc.fail {
			t.Errorf("tool call ID %q: round-trip error = %v, want failure = %t", tc.id, err, tc.fail)
		}
	}
}

func residentBytes(t *testing.T) int64 {
	t.Helper()
	debug.FreeOSMemory()
	statm, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		t.Fatalf("reading the resident set: %v", err)
	}
	fields := strings.Fields(string(statm))
	if len(fields) < 2 {
		t.Fatalf("/proc/self/statm holds no resident set: %q", statm)
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || pages <= 0 {
		t.Fatalf("/proc/self/statm's resident set %q is no count of pages: %v", fields[1], err)
	}
	return pages * int64(os.Getpagesize())
}

func TestLeanEncodeFreesStrings(t *testing.T) {
	requireLean(t)
	const size, calls, bound = 16 << 10, 4096, 16 << 20
	var w leancodec.Writer
	leancopy.PutToolCall(&w, agentsession.ToolCall{ID: agentsession.CallID(strings.Repeat("x", size))})
	value := w.Bytes()
	roundTrips := func(n int) {
		for range n {
			if _, err := leancopy.AgentSession.RoundTrip(leancopy.KindToolCall, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	roundTrips(256)
	before := residentBytes(t)
	start := time.Now()
	roundTrips(calls)
	grown := residentBytes(t) - before
	t.Logf("%d round trips of a %d-byte ID in %s: resident bytes went from %d to %d (%+d, %+d per call)",
		calls, size, time.Since(start).Round(time.Millisecond), before, before+grown, grown, grown/calls)
	if grown > bound {
		t.Fatalf("resident bytes grew by %d over %d round trips of a %d-byte ID, above %d: the copy keeps the strings it encodes",
			grown, calls, size, bound)
	}
}

func stepOnce(start agentsession.State, event []byte) (got []byte, err error) {
	leanlink.Batch("agent-session witness", func() {
		var h *leanlink.Handle
		if h, err = leancopy.AgentSession.Load(agentsession.EncodeState(start)); err != nil {
			return
		}
		defer h.Close()
		got, err = h.Step(event)
	})
	return got, err
}

func TestLeanReadsReservationAndInterruption(t *testing.T) {
	requireLean(t)
	incarnation := agentsession.Incarnation{Executor: "executor", ID: "incarnation"}
	compacting := agentsession.State{Seq: 4, Shown: 4, Compacting: true, Method: "shake", CoversTo: 3}
	for _, tc := range []struct {
		name  string
		start agentsession.State
		event agentsession.Event
		holds func(agentsession.State, []agentsession.Effect) bool
	}{
		{"launch reserved", agentsession.State{Seq: 4}, agentsession.LaunchReserved{Seq: 5, Incarnation: incarnation},
			func(s agentsession.State, effects []agentsession.Effect) bool {
				return len(effects) == 0 && len(s.AwaitingEvidence) == 1 && s.AwaitingEvidence[0].LastStarted == 5
			}},
		{"interrupted compaction", compacting, agentsession.CompactFailed{Interrupted: true},
			func(s agentsession.State, effects []agentsession.Effect) bool {
				return len(effects) == 0 && !s.Compacting && s.Method == "" && s.CoversTo == 0 && s.Phase == compacting.Phase
			}},
	} {
		next, effects := agentsession.Step(tc.start, tc.event)
		if !tc.holds(next, effects) {
			t.Fatalf("%s: the Go step does not show the contract: %+v %v", tc.name, next, effects)
		}
		got, err := stepOnce(tc.start, leancopy.EncodeEvent(tc.event))
		if err != nil {
			t.Fatalf("%s: the linked copy refused %s: %v", tc.name, leancopy.FormatEvent(tc.event), err)
		}
		if want := leancopy.EncodeStep(next, effects); !bytes.Equal(got, want) {
			t.Fatalf("%s: the copy answered differently: %s", tc.name, differ(t, want, got))
		}
	}
	current := leancopy.EncodeEvent(agentsession.CompactFailed{HistoryRefused: true, Stopping: true})
	if _, err := stepOnce(compacting, current[:len(current)-1]); err == nil {
		t.Fatal("the copy read a CompactFailed in the two-field layout of the previous codec")
	}
}
