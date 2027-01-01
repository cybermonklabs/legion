//go:build natslive

package calls

//ci:reads tests/models/way-a/way_a.qnt wayATraces passes its importer to Quint to generate ITF traces, and TestEachActionOfTheWayAModelHasOneCarrier reads its steps
//ci:reads tests/models/way-a/way_a_fault.qnt wayATraces passes its importer to Quint to generate ITF traces

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/modelreplay"
	"github.com/cybermonklabs/legion/packages/envoy/modelreplay/waya"
)

func wayATraces(t *testing.T, module string, traces, steps int) []waya.Trace {
	t.Helper()
	raw := modelreplay.Quint(t).Run(t, modelreplay.RunOptions{
		Main:   "packages/envoy/internal/catchup/calls/testdata/way_a_list_replay.qnt",
		Module: module, Seed: "0x6c15", Traces: traces, Samples: traces, Steps: steps,
	})
	require.Len(t, raw, traces)
	read := make([]waya.Trace, traces)
	for i := range raw {
		var err error
		read[i], err = waya.Decode(raw[i])
		require.NoError(t, err, raw[i].Name)
	}
	return read
}

// TestTheRealListKeepsTheWayAModel carries random histories of the model out through two replicas of the service, which
// take turns. After each step the log, the copy, the session's record and the answer of the other replica must hold what
// the model holds.
func TestTheRealListKeepsTheWayAModel(t *testing.T) {
	t.Parallel()
	traces, taken := wayATraces(t, "wayAListReplay", 4, 18), map[string]bool{}
	for _, trace := range traces {
		for _, step := range trace.Steps {
			taken[step.Action] = true
		}
	}
	for _, arm := range new(wayAWorld).arms() {
		for _, action := range arm.Actions() {
			require.True(t, taken[action], "no history takes the step %s of %s", action, arm.Name())
		}
	}
	for _, trace := range traces {
		t.Run(trace.Name, func(t *testing.T) {
			w := wayAWorldAt(startRig(t), trace.Start)
			require.NoError(t, waya.Replay(t.Context(), trace, w.arms()...))
		})
	}
}

// TestAWayAChangeStandsOnceInEachOrder carries one fixed history out twice. In the first run a third replica has read the
// list before each change and writes its own change after it. In the second the log stores each change and its answer is
// lost, and the program sends the same change again through another replica.
func TestAWayAChangeStandsOnceInEachOrder(t *testing.T) {
	t.Parallel()
	trace := wayATraces(t, "wayAListOrder", 1, 5)[0]
	require.Len(t, trace.Steps, 5)
	for _, order := range []struct {
		name string
		set  func(*wayAWorld)
	}{
		{"another replica holds an older copy", (*wayAWorld).racesAnOlderCopy},
		{"the answer of the log is lost", (*wayAWorld).losesTheLogsAnswer},
	} {
		t.Run(order.name, func(t *testing.T) {
			w := wayAWorldAt(startRig(t), trace.Start)
			order.set(w)
			require.NoError(t, waya.Replay(t.Context(), trace, w.arms()...))
		})
	}
}

// wayASteps names the model's actions that only choose among others. Each other action needs a carrier.
var wayASteps = []string{"systemStep", "envStep", "replicaStep", "storeStep", "readerStep", "serviceStep"}

// wayAStepBodies gives the body of each of wayASteps, and fails on one that is not written as the others are.
func wayAStepBodies(t *testing.T, code string) []string {
	t.Helper()
	head := regexp.MustCompile(`^action \w+: bool = (?:nondet \w+ = \w+\.oneOf\(\) )*(?:any|all) \{`)
	next := regexp.MustCompile(`^\s*\n\s*(?:\}|(?:action|assume|const|def|export|import|pure|run|temporal|type|val|var)\b)`)
	var bodies []string
	for _, name := range wayASteps {
		at := regexp.MustCompile(`\baction ` + name + `\b`).FindStringIndex(code)
		require.NotNil(t, at, "the model has no action %s", name)
		rest := code[at[0]:]
		begin := len(head.FindString(rest))
		require.NotZero(t, begin, "%s begins in a form that this test does not read", name)
		end := begin
		for open := 1; open != 0; end++ {
			require.Less(t, end, len(rest), "a brace of %s is never closed", name)
			switch rest[end] {
			case '{':
				open++
			case '}':
				open--
			}
		}
		require.True(t, next.MatchString(rest[end:]), "%s goes on after its closing brace", name)
		require.NotContains(t, rest[begin:end], "'", "%s changes a variable itself", name)
		bodies = append(bodies, rest[begin:end])
	}
	return bodies
}

// TestEachActionOfTheWayAModelHasOneCarrier reads the actions that the model's steps take, so that a new one cannot be
// left without a carrier.
func TestEachActionOfTheWayAModelHasOneCarrier(t *testing.T) {
	t.Parallel()
	root, err := modelreplay.RepoRoot()
	require.NoError(t, err)
	model, err := os.ReadFile(filepath.Join(root, "tests/models/way-a/way_a.qnt"))
	require.NoError(t, err)
	code := regexp.MustCompile(`//[^\n]*|"[^"\n]*"`).ReplaceAllString(string(model), "")
	declared := map[string]bool{}
	for _, found := range regexp.MustCompile(`\baction\s+(\w+)`).FindAllStringSubmatch(code, -1) {
		declared[found[1]] = !slices.Contains(wayASteps, found[1])
	}
	var taken, carried []string
	for _, step := range wayAStepBodies(t, code) {
		for _, word := range regexp.MustCompile(`\w+`).FindAllString(step, -1) {
			if declared[word] {
				taken = append(taken, word)
			}
		}
	}
	for _, actions := range wayACarriers {
		carried = append(carried, actions...)
	}
	slices.Sort(taken)
	slices.Sort(carried)
	require.Equal(t, slices.Compact(taken), carried)
	for _, arm := range new(wayAWorld).arms() {
		for _, action := range arm.Actions() {
			if action != "allow" {
				require.Contains(t, wayACarriers[arm.Name()], action)
			}
		}
	}
}
