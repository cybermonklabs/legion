package sim

import (
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// Rules this file checks over a whole sample of the model's runs, not over one witness.
//
// Main, 2026-12-27: a physical kill never writes a log settlement. cgroupKill, exKill,
// toolwrapGateClosed and toolwrapDie are the OS acting, not authenticated evidence; a settlement
// needs an independent later durable positive observation, or a valid fence. The atomic boundary
// is the final durable discharge, never the OS action. And a covered process that is still live
// means either an earlier proof was invalid, or it launched after that proof and needs a new
// watermark - the check says which, because the two have different fixes.
//
// The traces come from a directory of ITF files named by LEGION_TEST_MODEL_TRACES, beside a
// pin.txt naming the model commit they were sampled from, so a result can be attributed to a pin.
// Generate one with:
//
//	tests/models/agentsession$ quint run agentsession.qnt --main=agentsession --mbt \
//	  --n-traces=200 --max-samples=200 --max-steps=60 --seed=0x1234 --out-itf='<dir>/s_{seq}.itf.json'
//	git rev-parse HEAD > <dir>/pin.txt
var osActions = []string{"cgroupKill", "exKill", "toolwrapGateClosed", "toolwrapDie"}

// modelSample is the sampled runs and the pin they came from.
type modelSample struct {
	pin    string
	traces map[string]modelreplay.Trace
}

func readModelSample(t *testing.T) modelSample {
	t.Helper()
	dir := os.Getenv("LEGION_TEST_MODEL_TRACES")
	if dir == "" {
		t.Skip("set LEGION_TEST_MODEL_TRACES to a directory of sampled ITF traces with a pin.txt")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "pin.txt"))
	if err != nil {
		t.Fatalf("the sample has no pin.txt naming the model commit: %v", err)
	}
	names, err := filepath.Glob(filepath.Join(dir, "*.itf.json"))
	if err != nil {
		t.Fatal(err)
	}
	// An empty sample is not a pass. Every check below answers "no violation" for free over no
	// runs at all, so the sample has to say how much it enumerated.
	if len(names) == 0 {
		t.Fatalf("%s holds no ITF traces: this run enumerated nothing and cannot report a clean result", dir)
	}
	out := modelSample{pin: strings.TrimSpace(string(raw)), traces: make(map[string]modelreplay.Trace, len(names))}
	for _, name := range names {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		trace, err := modelreplay.ReadITF(f)
		f.Close()
		if err != nil {
			t.Fatalf("read %s: %v", filepath.Base(name), err)
		}
		out.traces[filepath.Base(name)] = trace
	}
	return out
}

// settledMap is the generation each incarnation's wait is cleared through.
func settledMap(t *testing.T, st modelreplay.State) map[int64]int64 {
	t.Helper()
	m, ok := st.Vars[protocolVar+"settledThrough"].(modelreplay.Map)
	if !ok {
		t.Fatal("the model state has no settledThrough map")
	}
	out := make(map[int64]int64, len(m))
	for _, e := range m {
		k, ok := e.Key.(*big.Int)
		if !ok {
			t.Fatalf("settledThrough has a non-numeric key %v", e.Key)
		}
		out[k.Int64()] = num(e.Value)
	}
	return out
}

// A kill is the OS acting. It can end a process, but it authenticates nothing, so it must never
// move the settlement the log records.
func TestAKillNeverWritesASettlement(t *testing.T) {
	sample := readModelSample(t)
	kills, violations := 0, []string(nil)
	for name, trace := range sample.traces {
		for i := 1; i < len(trace.States); i++ {
			if !slices.Contains(osActions, trace.States[i].Action) {
				continue
			}
			kills++
			before, now := settledMap(t, trace.States[i-1]), settledMap(t, trace.States[i])
			for inc, got := range now {
				if was := before[inc]; was != got {
					violations = append(violations, fmt.Sprintf("%s step %d: %s moved incarnation %d's settlement from %d to %d",
						name, i, trace.States[i].Action, inc, was, got))
				}
			}
		}
	}
	// A sample with no kill in it cannot catch a kill that settles.
	if kills == 0 {
		t.Fatalf("pin %s: the sample has no %v step, so this check enumerated nothing", sample.pin, osActions)
	}
	slices.Sort(violations)
	if len(violations) != 0 {
		t.Fatalf("pin %s: a kill wrote a settlement in %d place(s):\n%s",
			sample.pin, len(violations), strings.Join(violations, "\n"))
	}
	t.Logf("pin %s: %d kill steps over %d runs, none settled", sample.pin, kills, len(sample.traces))
}

// A settlement says the covered processes are gone. One still live means the settlement was
// premature, and Main's two causes need different fixes, so this reports each case once and says
// which: a process already live when the settlement was written means that proof was invalid; a
// process that goes live afterwards under a covered generation means the watermark is stale and
// the launch needed a new one.
func TestNothingSettlesWhileACoveredProcessIsLive(t *testing.T) {
	sample := readModelSample(t)
	settlements, stale, invalid := 0, []string(nil), []string(nil)
	for name, trace := range sample.traces {
		born, settledAt := map[string]int{}, map[string]int{}
		seen := map[string]bool{}
		for i, st := range trace.States {
			settled := settledMap(t, st)
			if i > 0 {
				was := settledMap(t, trace.States[i-1])
				for inc, through := range settled {
					if through != was[inc] {
						settlements++
						settledAt[fmt.Sprintf("%d/%d", inc, through)] = i
					}
				}
			}
			s, err := readModel(st.Vars)
			if err != nil {
				t.Fatalf("%s state %d: %v", name, i, err)
			}
			for _, p := range s.PhysicalLive {
				key := fmt.Sprint(p)
				if _, ok := born[key]; !ok {
					born[key] = i
				}
				through, ok := settled[p.Inc]
				if !ok || through == 0 || p.Generation > through || seen[key] {
					continue
				}
				seen[key] = true
				wrote := settledAt[fmt.Sprintf("%d/%d", p.Inc, through)]
				where := fmt.Sprintf("%s: %v is live at state %d; incarnation %d was settled through generation %d at state %d, and this process was first live at state %d",
					name, p, i, p.Inc, through, wrote, born[key])
				if born[key] > wrote {
					stale = append(stale, where)
				} else {
					invalid = append(invalid, where)
				}
			}
		}
	}
	if settlements == 0 {
		t.Fatalf("pin %s: no run in the sample ever settles, so this check enumerated nothing", sample.pin)
	}
	slices.Sort(stale)
	slices.Sort(invalid)
	if len(stale)+len(invalid) != 0 {
		t.Fatalf("pin %s: %d settlement(s) cover a live process.\n"+
			"%d launched after the proof and need a new watermark:\n%s\n"+
			"%d were live before the settling step, so that proof was invalid:\n%s",
			sample.pin, len(stale)+len(invalid),
			len(stale), strings.Join(stale[:min(len(stale), 5)], "\n"),
			len(invalid), strings.Join(invalid[:min(len(invalid), 5)], "\n"))
	}
	t.Logf("pin %s: %d settlements over %d runs, none covering a live process", sample.pin, settlements, len(sample.traces))
}

// A kill ends a process; it does not prove the process is gone to anyone reading the log later.
// So a discharge that covers a kill must rest on a durable positive observation accepted after
// that kill, never on the kill itself.
//
// The set to watch is the kill receipts, not the processes that left physicalLive at a kill step:
// ImplA1, 2026-12-27, says exKill removes a process only where the record is running or starting,
// and toolwrapGateClosed and toolwrapDie remove a process that never really ran, so a sample can
// hold many discharges and no such step at all. cgroupKilled holds a receipt for each group this
// incarnation killed, and cgroupAccepted holds the group reports accepted for it.
//
// This is the check that distinguishes the two faults Main named. A settlement with no post-kill
// evidence is this test. A settlement whose evidence is there but lands in a later transaction
// than the discharge is TestAggregateSettlesInTheDischargingTransaction, in aggregate_check_test.go.
func TestNoDischargeRestsOnAKillAlone(t *testing.T) {
	sample := readModelSample(t)
	kills, violations := 0, []string(nil)
	for name, trace := range sample.traces {
		killedAt, acceptedAt := map[string]int{}, map[string]int{}
		for i, st := range trace.States {
			for r := range receipts(t, st, "cgroupKilled") {
				if _, seen := killedAt[r]; !seen {
					killedAt[r] = i
					kills++
				}
			}
			for r := range receipts(t, st, "cgroupAccepted") {
				if _, seen := acceptedAt[r]; !seen {
					acceptedAt[r] = i
				}
			}
			if i == 0 {
				continue
			}
			settled, was := settledMap(t, st), settledMap(t, trace.States[i-1])
			for inc, through := range settled {
				if through == was[inc] || through == 0 {
					continue
				}
				for r, killStep := range killedAt {
					if incOf(t, r) != inc {
						continue
					}
					accepted, ok := acceptedAt[r]
					switch {
					case !ok:
						violations = append(violations, fmt.Sprintf(
							"%s: %s was killed at step %d and incarnation %d settled through generation %d at step %d (%s) "+
								"with no group report accepted for it",
							name, r, killStep, inc, through, i, trace.States[i].Action))
					case accepted <= killStep:
						violations = append(violations, fmt.Sprintf(
							"%s: %s was killed at step %d and the report covering it was accepted at step %d, not after the kill",
							name, r, killStep, accepted))
					}
				}
			}
		}
	}
	if kills == 0 {
		t.Fatalf("pin %s: no run in the sample kills a group, so this check enumerated nothing", sample.pin)
	}
	slices.Sort(violations)
	if len(violations) != 0 {
		t.Fatalf("pin %s: %d discharge(s) rest on a kill alone:\n%s", sample.pin, len(violations),
			strings.Join(violations[:min(len(violations), 10)], "\n"))
	}
	t.Logf("pin %s: %d kill receipts over %d runs, every covering discharge had a group report accepted after its kill",
		sample.pin, kills, len(sample.traces))
}

// receipts is a state's set of cgroup receipts, keyed by their fields so two states can be
// compared and a receipt's first appearance dated.
func receipts(t *testing.T, st modelreplay.State, name string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, v := range set(need(st.Vars, protocolVar+name)) {
		r := record(v)
		out[fmt.Sprintf("inc=%d instance=%d request=%d cutoff=%d",
			num(r["inc"]), num(r["instance"]), num(r["request"]), num(r["cutoff"]))] = true
	}
	return out
}

// incOf is the incarnation a receipt key names.
func incOf(t *testing.T, key string) int64 {
	t.Helper()
	var inc, instance, request, cutoff int64
	if _, err := fmt.Sscanf(key, "inc=%d instance=%d request=%d cutoff=%d", &inc, &instance, &request, &cutoff); err != nil {
		t.Fatalf("read the incarnation of receipt %q: %v", key, err)
	}
	return inc
}

// A report covers the generation it names and no other. Main, 2026-12-27: a second generation's
// report must not clear the first. The observable consequence is the stop: where a session
// completes its stop, every generation of the incarnation that forked has evidence of its own - a
// reaper report naming that generation, a group report naming the instance it ran in, or an
// authenticated fence over the incarnation. A partial aggregate standing in for the rest is the
// fault this catches (the model's own replacement-reaper-counts).
//
// Two scopes matter, and the first two versions of this check got them wrong, reporting 310 and
// then 5 cases at e938245f7286 that the model did not contain:
//   - A generation that never forked owes nothing. A consumed right is not a fork: abortLaunch
//     closes a consumed right with proof that no fork followed (s0x1234_198 claims at step 2 and
//     aborts at step 3). So a fork is a process the model put in physicalLive, at any state of the
//     run, including one that has since exited normally.
//   - A group report names an instance and no generation (ImplA1, 2026-12-27), so it covers the
//     generations that ran in that instance, not every generation of the incarnation.
func TestAReportClearsOnlyTheGenerationItNames(t *testing.T) {
	sample := readModelSample(t)
	completions, violations := 0, []string(nil)
	for name, trace := range sample.traces {
		n, v := uncoveredAtCompletion(t, name, trace)
		completions += n
		violations = append(violations, v...)
	}
	if completions == 0 {
		t.Fatalf("pin %s: no run in the sample completes a stop, so this check enumerated nothing", sample.pin)
	}
	slices.Sort(violations)
	if len(violations) != 0 {
		t.Fatalf("pin %s: %d completion(s) with a forked generation cleared by another's evidence:\n%s", sample.pin,
			len(violations), strings.Join(violations[:min(len(violations), 10)], "\n"))
	}
	t.Logf("pin %s: %d completed stops over %d runs, every forked generation covered by its own evidence",
		sample.pin, completions, len(sample.traces))
}

// The known true cases: the model's scripted runs that complete a stop must pass the same check,
// or the check is wrong about the model rather than the model wrong about the rule.
func TestTheScriptedRunsCoverEveryForkedGeneration(t *testing.T) {
	completions := 0
	for _, run := range []string{"olderLossThenGroupEvidenceTest", "revokedBesideGroupCoveredLossTest",
		"reaperLossThenFenceClosesCallTest", "abortedRightOpensDrainTest", "olderLossDischargesLastTest"} {
		n, violations := uncoveredAtCompletion(t, run, scriptedTrace(t, run))
		completions += n
		if len(violations) != 0 {
			t.Errorf("%s:\n%s", run, strings.Join(violations, "\n"))
		}
	}
	if completions == 0 {
		t.Fatal("no scripted run completes a stop, so the known true cases exercised nothing")
	}
}

// uncoveredAtCompletion reads one run and checks every stop it completes, not only the first: a
// second cycle's completion is where a partial aggregate stands in for a later generation. For each
// process the model put live it notes how long the log was then, and at each completion it needs a
// row at or after that point - a reaper report for its generation, a group report for its instance,
// or a fence over its incarnation. A row written before the process lived is an earlier
// observation and proves nothing about it.
func uncoveredAtCompletion(t *testing.T, name string, trace modelreplay.Trace) (int, []string) {
	t.Helper()
	type proc struct {
		call                      string
		inc, generation, instance int64
	}
	forkedAt := map[proc]int{} // the log's length when the process was first live
	completions, seenComplete := 0, 0
	var out []string
	for i, st := range trace.States {
		s, err := readModel(st.Vars)
		if err != nil {
			t.Fatalf("%s state %d: %v", name, i, err)
		}
		for _, p := range s.PhysicalLive {
			k := proc{p.Call, p.Inc, p.Generation, p.Instance}
			if _, ok := forkedAt[k]; !ok {
				forkedAt[k] = len(s.Log)
			}
		}
		complete := 0
		for _, e := range s.Log {
			if e.Kind == "stop_complete" {
				complete++
			}
		}
		if complete <= seenComplete {
			continue
		}
		seenComplete = complete
		completions++
		for k, at := range forkedAt {
			covered := false
			for _, e := range s.Log[min(at, len(s.Log)):] {
				if e.Inc != k.inc {
					continue
				}
				switch {
				case e.Kind == "calls_fenced",
					e.Kind == "processes_ended" && e.Generation == k.generation,
					e.Kind == "processes_ended" && e.Generation == 0 && e.Instance == k.instance:
					covered = true
				}
			}
			if !covered {
				out = append(out, fmt.Sprintf(
					"%s state %d: stop %d completed while incarnation %d's generation %d (call %q), live in instance %d "+
						"from log row %d, has no reaper report, group report or fence at or after that row",
					name, i, complete, k.inc, k.generation, k.call, k.instance, at+1))
			}
		}
	}
	slices.Sort(out)
	return completions, out
}
