package supervise

//ci:reads packages/daemon/internal/supervise/claimmodel/** TestClaimModelAgreesWithTheCode generates ITF traces from these model modules

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// This draft is evidence at 5dd96109, not a test of agreement at the model PR's head.
// The rig owns all actual state. The adapter supplies boundary inputs and reads real claims,
// runtime calls and prompts; it has no charging, project-run or session-recovery counters.
// Each trace is the model's own events (claimmodel/replay.qnt); the adapter replays them
// through the real supervise harness and compares after each one.
func TestClaimModelAgreesWithTheCode(t *testing.T) {
	q := modelreplay.Quint(t)
	cases := []string{"reopen", "infra", "permanent", "like_exits", "agent_charge", "memory_load", "oom_note",
		"connected_deadline", "unconnected_deadline", "oom_intermediate",
		"refresh_exit", "refresh_4xx", "refresh_displacement", "refresh_deadline"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			opts := modelreplay.RunOptions{Main: "packages/daemon/internal/supervise/claimmodel/replay.qnt",
				Module: "claim_replay_" + name, Seed: "0x626601", Traces: 1, Samples: 1, Steps: 18}
			t.Logf("model=%s seed=%s traces=%d samples=%d steps=%d", opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
			traces := q.Run(t, opts)
			if len(traces) != 1 {
				t.Fatalf("generated %d traces, want one", len(traces))
			}
			for _, trace := range traces {
				events, err := claimReplayEvents(trace)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("events %s", strings.Join(events, ", "))
				paced := strings.HasPrefix(name, "refresh_")
				var h *harness
				if paced {
					h = pacedHarness(t, wakeRate)
				} else {
					h = newHarness(t)
				}
				r := &claimReplay{h: h, events: events, paced: paced, replacement: name == "refresh_displacement"}
				modelreplay.Replay(t, trace, r.step)
			}
		})
	}
	t.Log("Interface gaps (not replayed, not passes): Observation has no typed exit code/signal or kubelet finished time; Claim/Deps/Store has no project infrastructure-failure-run API or failure boundary/class/code; registration HTTP transport retry is bootLegionClaim in TypeScript; the fresh-session HTTP answer and recheck live in api.server.freshSession, not supervise.Handle; capacity hold/disruption Permit are future APIs. These remain full-model properties and require their owning part's first red tests.")
}

// claimReplay is one trace's replay. The model takes a start and the runtime's answer to it as two
// events (a start, then infra-launch or permanent-start); the code makes them one decision, so a
// spawn whose answer is the next event is run at that answer (deferred). Original cases use the
// unpaced harness: state/generation compare at the model's next start, budgets/session throughout.
// Refresh cases use the existing pacedHarness/queueAhead fixture and drive its real wake timer,
// comparing every lifecycle state and generation without that timing projection.
type claimReplay struct {
	h          *harness
	events     []string
	deferred   bool
	generation int
	paced       bool
	replacement bool
	observation *runtime.Observation
}

func claimReplayEvents(trace modelreplay.Trace) ([]string, error) {
	events := make([]string, len(trace.States))
	for i, state := range trace.States {
		if state.Index == 0 {
			events[i] = "init"
			continue
		}
		value, err := claimReplayValue(state.NondetPicks, "e")
		if err != nil {
			return nil, err
		}
		pick, ok := value.(modelreplay.Variant)
		event, text := pick.Value.(string)
		if !ok || pick.Tag != "Some" || !text {
			return nil, fmt.Errorf("state %d: expected event pick e, got %v", state.Index, state.NondetPicks)
		}
		events[i] = event
	}
	return events, nil
}

// scriptStart scripts the runtime's answer to the code's next start: a process in pod-1 at the
// next generation, from Spawn where the claim records no session and Resume where it does, the
// choice the code makes itself at 5dd96109.
func (r *claimReplay) scriptStart() {
	h := r.h
	g := h.claim().Generation + 1
	pod := "pod-1"
	if r.replacement && g > 1 {
		pod = "pod-2"
	}
	loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token,
		Incarnation: runtime.SandboxIncarnation(pod, g),
		Sandbox: &runtime.SandboxLocator{Namespace: "models", Name: "issue", PodUID: pod, Container: runtime.IssuePodContainer, Generation: g}}
	if h.claim().Session == "" {
		h.rt.ScriptSpawn(fake.SpawnResult{Locator: loc})
	} else {
		h.rt.ScriptResume(fake.SpawnResult{Locator: loc})
	}
}

func (r *claimReplay) step(state modelreplay.State) error {
	h := r.h
	value, err := claimReplayValue(state.Vars, "s")
	if err != nil {
		return err
	}
	want, ok := value.(modelreplay.Record)
	if !ok {
		return fmt.Errorf("expected model claim record, got %T", value)
	}
	event := r.events[state.Index]
	next := ""
	if state.Index+1 < len(r.events) {
		next = r.events[state.Index+1]
	}
	modelBefore := r.generation
	r.generation = claimReplayNumber(want, "generation")
	session := func() string {
		n := claimReplayNumber(want, "session")
		if n == 0 {
			return ""
		}
		return fmt.Sprintf("model-session-%d", n)
	}
	err = nil
	switch event {
	case "init":
	case "spawn":
		if next == "infra-launch" || next == "permanent-start" {
			r.deferred = true
			return nil
		}
		r.scriptStart()
		err = h.handle(RequestSpawn{Claim: h.token})
	case "infra-launch", "permanent-start":
		if !r.deferred {
			return fmt.Errorf("input %s: only a spawn's start answer is replayed; this answer follows a relaunch", event)
		}
		r.deferred = false
		if event == "infra-launch" {
			h.rt.ScriptSpawn(fake.SpawnResult{Err: apierrors.NewServiceUnavailable("the cluster could not place the pod")})
		} else {
			refused := apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "issue", errors.New("denied"))
			h.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})
		}
		err = h.handle(RequestSpawn{Claim: h.token})
	case "hello":
		h.connect()
	case "register":
		err = h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session(),
			SessionFile: "/state/sessions/" + session() + ".jsonl", CapabilityHash: []byte("capability"), PluginContract: h.m.deps.PluginContract})
	case "ready":
		err = h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: h.claim().Session})
	case "close":
		err = h.handle(RequestIssueClose{Claim: h.token})
	case "reopen":
		r.scriptStart()
		err = h.handle(RequestRetry{Claim: h.token})
	case "upgrade":
		h.m.deps.PluginContract++
		h.m.deps.PluginRelaunchable = true
	case "stale-plugin":
		// Script the next actual start once. Cancellation changes why it starts, not that
		// boundary answer. All paced cases replace at most this one process.
		queueAhead(h, 1)
		r.scriptStart()
		err = h.handle(StalePlugin{Claim: h.token, Trigger: "model"})
	case "agent-exit", "memory-load", "register-4xx", "pod-replaced":
		if !r.paced {
			r.scriptStart()
		}
		detail := "generation exited (code 1, signal )"
		if event == "register-4xx" {
			detail = "generation exited (code 2, signal )"
		}
		observation := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone,
			At: h.clock.Now(), Detail: detail, OutOfMemory: event == "memory-load", Displaced: event == "pod-replaced"}
		r.observation = &observation
		err = h.handle(RuntimeObservation{Observation: observation})
	case "sweep":
		if r.observation == nil {
			return fmt.Errorf("sweep has no preceding physical observation")
		}
		// The runtime reports the same physical end through the same production judgement.
		err = h.handle(RuntimeObservation{Observation: *r.observation})
	case "owe":
		err = h.handle(RequestDeliver{Claim: h.token, Task: "model task", Generation: 1})
	case "turn":
		err = h.handle(StreamTurnStart{Claim: h.token})
	case "deadline", "stop-refused", "permanent-stop":
		if r.paced {
			// The timer is a valid Machine.Handle input, not a call around its fence.
			// probe must ask nothing of the process while its refresh owns the wake.
			h.m.arm(TimerRegistration, 0, "")
			h.advance(0)
		} else {
			r.scriptStart()
			h.advance(deadline)
		}
	case "pulse":
		if r.paced && (want["wake"] == false || r.generation > modelBefore) {
			if waiting := h.m.View().WakeWaiting; waiting != nil {
				h.advance(waiting.At.Sub(h.clock.Now()))
			}
		}
	default:
		return fmt.Errorf("unimplemented replay input %q", event)
	}
	got := h.claim()
	if err != nil && got.State != StateFailed {
		return fmt.Errorf("input %s: Go returned %v with claim state %s", event, err, got.State)
	}
	live, _ := want["live"].(modelreplay.Set)
	waits := !r.paced && want["wake"] == true && len(live) == 0
	var differences []string
	if r.paced {
		waiting := h.m.View().WakeWaiting
		if (waiting != nil) != (want["wake"] == true) {
			differences = append(differences, fmt.Sprintf("waiting wake Go=%v model=%v", waiting, want["wake"]))
		}
		if waiting != nil {
			expectedKind := WakeLaunch
			if want["wakeKind"] == "refresh" {
				expectedKind = WakePluginRefresh
			}
			if waiting.Kind != expectedKind {
				differences = append(differences, fmt.Sprintf("wake kind Go=%s model=%s", waiting.Kind, expectedKind))
			}
		}
	}
	if !waits && got.State != ClaimState(want["state"].(string)) {
		differences = append(differences, fmt.Sprintf("state Go=%s model=%s", got.State, want["state"]))
	}
	if !waits && got.Generation != uint64(r.generation) {
		differences = append(differences, fmt.Sprintf("generation Go=%d model=%d", got.Generation, r.generation))
	}
	if got.Session != session() {
		differences = append(differences, fmt.Sprintf("recorded session Go=%q model=%q", got.Session, session()))
	}
	if got.Budgets.LaunchFailures != claimReplayNumber(want, "failures") {
		differences = append(differences, fmt.Sprintf("launch failures Go=%d model=%d", got.Budgets.LaunchFailures, claimReplayNumber(want, "failures")))
	}
	if got.Budgets.Deaths != claimReplayNumber(want, "deaths") {
		differences = append(differences, fmt.Sprintf("deaths Go=%d model=%d", got.Budgets.Deaths, claimReplayNumber(want, "deaths")))
	}
	if r.generation > modelBefore && len(live) > 0 {
		calls := h.rt.Calls()
		for i := len(calls) - 1; i >= 0; i-- {
			if calls[i].Method != "Spawn" && calls[i].Method != "Resume" {
				continue
			}
			expected := "Resume"
			if claimReplayNumber(want, "launchSession") == 0 {
				expected = "Spawn"
			}
			if calls[i].Method != expected {
				differences = append(differences, fmt.Sprintf("runtime start Go=%s model=%s", calls[i].Method, expected))
			}
			break
		}
	}
	if note, _ := want["sentNote"].(modelreplay.Record); event == "turn" && note != nil && claimReplayNumber(note, "generation") != 0 {
		prompts := h.prompts()
		if len(prompts) == 0 || !strings.Contains(prompts[len(prompts)-1].Message, "pod-1") {
			differences = append(differences, fmt.Sprintf("OOM note Go lacks the death's pod uid pod-1; the model's note names pod %d, generation %d",
				claimReplayNumber(note, "pod"), claimReplayNumber(note, "generation")))
		}
	}
	if len(differences) > 0 {
		return fmt.Errorf("input %s: %s", event, strings.Join(differences, "; "))
	}
	return nil
}

func claimReplayNumber(record modelreplay.Record, name string) int {
	return int(record[name].(*big.Int).Int64())
}

// Quint qualifies variables imported through model instances. Resolve the unique declared
// variable, rejecting ambiguous imports rather than assuming one flattened namespace spelling.
func claimReplayValue(record modelreplay.Record, name string) (modelreplay.Value, error) {
	var found modelreplay.Value
	count := 0
	for key, value := range record {
		if key == name || strings.HasSuffix(key, "::"+name) {
			found = value
			count++
		}
	}
	if count != 1 {
		return nil, fmt.Errorf("expected one qualified %s variable, found %d in %v", name, count, record)
	}
	return found, nil
}
