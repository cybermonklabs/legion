package workflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// stallScript is a hand-written run of the stall-notice model: a start and the model's actions
// one after another, each with the picks the simulator would record for it.
type stallScript struct {
	name  string
	start string
	steps []stallScriptStep
}

// stallScriptStep is one action of a hand-written run: the action as a Quint expression, its name
// as the simulator records it (mbt::actionTaken), and its nondeterministic picks as ITF values
// (mbt::nondetPicks).
type stallScriptStep struct {
	call   string
	action string
	picks  map[string]any
}

func scriptStep(call, action string, picks map[string]any) stallScriptStep {
	return stallScriptStep{call: call, action: action, picks: picks}
}

// itfInt is an ITF integer.
func itfInt(n int) map[string]any { return map[string]any{"#bigint": fmt.Sprint(n)} }

// itfRow is an ITF outbox row of issue A.
func itfRow(kind, role string, head int, phase string) map[string]any {
	return map[string]any{"issue": "A", "kind": kind, "role": role, "head": itfInt(head), "phase": phase}
}

// stallConfirm is the steps that confirm a conflict of head 0: its opened event, GitHub's
// computation, a first CONFLICTING read applied, a minute, and the second read applied.
var stallConfirm = []stallScriptStep{
	scriptStep(`applyHeadEvent("A")`, "applyHeadEvent", nil),
	scriptStep(`compute("A")`, "compute", nil),
	scriptStep(`readWith("A", false)`, "read", map[string]any{"ruleFail": false}),
	scriptStep(`applyRead("A", 0)`, "applyAny", map[string]any{"k": itfInt(0)}),
	scriptStep(`tick`, "tick", nil),
	scriptStep(`tick`, "tick", nil),
	scriptStep(`confirmRowWith("A", false, false)`, "confirmRow", map[string]any{"ruleFail": false, "giveUp": false}),
	scriptStep(`applyRead("A", 0)`, "applyAny", map[string]any{"k": itfInt(0)}),
}

// stallScripts guarantee notice replay and reassignment, withdrawal on a mergeable read,
// approval's mergeability evidence, a merge forward replacing a worker's head or landing in merging,
// and the line of a run whose retro runs beside the merge, which no conformance instance walks.
var stallScripts = []stallScript{
	{
		name:  "anImplementerWaitsForItsPullRecord",
		start: `initWith(Map("A" -> "implementing"), Map("A" -> true), { unread: false, strict: false, required: true })`,
		steps: []stallScriptStep{scriptStep(`compute("A")`, "compute", nil)},
	},
	{
		name:  "checksRedTellsNonfinalAcceptanceArchitect",
		start: `initScenario(Map("A" -> ACCEPTING), Map("A" -> true), { unread: false, strict: false, required: true }, freeLimits(3), List(IMPLEMENTING, TESTING, REVIEWING, ACCEPTING, PLANNING, RETRO, MERGING), Map("A" -> false), false, 2, true)`,
		steps: append(append([]stallScriptStep{}, stallConfirm...),
			scriptStep(`deliver({ issue: "A", kind: "merge-conflict-notice", role: "architect", head: 0, phase: "accepting" })`, "deliverFor",
				map[string]any{"m": itfRow("merge-conflict-notice", "architect", 0, "accepting")}),
		),
	},
	{
		// On the line whose retro runs beside the merge (record.RunRetro.RetroBesideMerge) the merge
		// comes next in accepting (classify.MergeComesNext), so a conflict confirmed there tells the
		// architect and asks nobody, and the sign-off moves the issue into merging, whose merger is
		// asked (mergeForwardOnEntry).
		name:  "acceptanceBesideTheRetroMovesIntoMerging",
		start: `initScenario(Map("A" -> ACCEPTING), Map("A" -> true), { unread: false, strict: false, required: true }, freeLimits(3), List(IMPLEMENTING, TESTING, REVIEWING, ACCEPTING, MERGING), Map("A" -> false), false, 2, true)`,
		steps: append(append([]stallScriptStep{}, stallConfirm...),
			scriptStep(`advance("A")`, "advance", nil),
		),
	},
	{
		name:  "mergeForwardReplacesAWorkerHead",
		start: `initWith(Map("A" -> "reviewing"), Map("A" -> true), { unread: false, strict: true, required: true })`,
		steps: append(append([]stallScriptStep{}, stallConfirm...),
			scriptStep(`runCIWith("A", CI_MISSING)`, "runCI", nil),
			scriptStep(`review("A")`, "review", nil),
			scriptStep(`readWith("A", false)`, "read", map[string]any{"ruleFail": false}),
			scriptStep(`applyRead("A", 0)`, "applyAny", map[string]any{"k": itfInt(0)}),
			scriptStep(`pushHeadWith("A", false, false)`, "pushHead", map[string]any{"clash": false, "lose": false}),
			scriptStep(`applyHeadEvent("A")`, "applyHeadEvent", nil),
		),
	},
	{
		name:  "unknownReadWithdrawsMergeableApprovalEvidence",
		start: `initWith(Map("A" -> "reviewing"), Map("A" -> false), { unread: false, strict: false, required: true })`,
		steps: []stallScriptStep{
			scriptStep(`applyHeadEvent("A")`, "applyHeadEvent", nil),
			scriptStep(`compute("A")`, "compute", nil),
			scriptStep(`readWith("A", false)`, "read", map[string]any{"ruleFail": false}),
			scriptStep(`applyRead("A", 0)`, "applyAny", map[string]any{"k": itfInt(0)}),
			scriptStep(`review("A")`, "review", nil),
			scriptStep(`pushBaseWith(Map("A" -> false), false)`, "pushBase", map[string]any{"lose": false}),
			scriptStep(`applyBaseEvent`, "applyBaseEvent", nil),
			scriptStep(`readWith("A", false)`, "read", map[string]any{"ruleFail": false}),
			scriptStep(`applyRead("A", 0)`, "applyAny", map[string]any{"k": itfInt(0)}),
			scriptStep(`all { assert(rec.get("A").mergeableAt != rec.get("A").head), compute("A") }`, "compute", nil),
			scriptStep(`readWith("A", false)`, "read", map[string]any{"ruleFail": false}),
			scriptStep(`applyRead("A", 0)`, "applyAny", map[string]any{"k": itfInt(0)}),
			scriptStep(`advance("A")`, "advance", nil),
		},
	},
	{
		name:  "mergeableApprovalAfterTechnicalCompletion",
		start: `initWith(Map("A" -> "reviewing"), Map("A" -> false), { unread: false, strict: false, required: true })`,
		steps: []stallScriptStep{
			scriptStep(`applyHeadEvent("A")`, "applyHeadEvent", nil),
			scriptStep(`compute("A")`, "compute", nil),
			scriptStep(`readWith("A", false)`, "read", map[string]any{"ruleFail": false}),
			scriptStep(`applyRead("A", 0)`, "applyAny", map[string]any{"k": itfInt(0)}),
			scriptStep(`review("A")`, "review", nil),
			scriptStep(`advance("A")`, "advance", nil),
		},
	},
	{
		name:  "noticeGivenAgainAtALaunch",
		start: `initWith(Map("A" -> "testing"), Map("A" -> true), { unread: false, strict: false, required: true })`,
		steps: append(append([]stallScriptStep{}, stallConfirm...),
			scriptStep(`readyAgain("A", "tester")`, "readyAgain", map[string]any{"r": "tester"}),
			scriptStep(`deliver({ issue: "A", kind: "notice", role: "tester", head: 0, phase: "testing" })`, "deliverFor",
				map[string]any{"m": itfRow("notice", "tester", 0, "testing")}),
			scriptStep(`readyAgain("A", "tester")`, "readyAgain", map[string]any{"r": "tester"}),
			scriptStep(`crashWith("A", "tester")`, "crash", map[string]any{"r": "tester"}),
			scriptStep(`launchWith("A", "tester")`, "launch", map[string]any{"r": "tester"}),
			scriptStep(`readyAgain("A", "tester")`, "readyAgain", map[string]any{"r": "tester"}),
			scriptStep(`deliver({ issue: "A", kind: "notice", role: "tester", head: 0, phase: "testing" })`, "deliverFor",
				map[string]any{"m": itfRow("notice", "tester", 0, "testing")}),
			scriptStep(`readyAgain("A", "tester")`, "readyAgain", map[string]any{"r": "tester"}),
		),
	},
	{
		name:  "mergeForwardLandsInMerging",
		start: `initWith(Map("A" -> "merging"), Map("A" -> true), { unread: false, strict: false, required: true })`,
		steps: append(append([]stallScriptStep{}, stallConfirm...),
			scriptStep(`pushHeadWith("A", false, false)`, "pushHead", map[string]any{"c": false, "lose": false}),
			scriptStep(`applyHeadEvent("A")`, "applyHeadEvent", nil),
			scriptStep(`deliver({ issue: "A", kind: "landed", role: "merger", head: 0, phase: "merging" })`, "deliverFor",
				map[string]any{"m": itfRow("landed", "merger", 0, "merging")}),
		),
	},
	{
		name:  "undeliveredNoticeChangesOwner",
		start: `initWith(Map("A" -> "testing"), Map("A" -> true), { unread: false, strict: false, required: true })`,
		steps: append(append([]stallScriptStep{}, stallConfirm...),
			scriptStep(`advance("A")`, "advance", nil),
			scriptStep(`deliver({ issue: "A", kind: "notice", role: "tester", head: 0, phase: "testing" })`, "deliverFor",
				map[string]any{"m": itfRow("notice", "tester", 0, "testing")}),
			scriptStep(`launchWith("A", "reviewer")`, "launch", map[string]any{"r": "reviewer"}),
			scriptStep(`deliver({ issue: "A", kind: "notice", role: "reviewer", head: 0, phase: "reviewing" })`, "deliverFor",
				map[string]any{"m": itfRow("notice", "reviewer", 0, "reviewing")}),
		),
	},
	{
		name:  "mergeableReadDropsUndeliveredNotice",
		start: `initWith(Map("A" -> "testing"), Map("A" -> true), { unread: false, strict: false, required: true })`,
		steps: append(append([]stallScriptStep{}, stallConfirm...),
			scriptStep(`pushBaseWith(Map("A" -> false), false)`, "pushBase", map[string]any{"lose": false}),
			scriptStep(`applyBaseEvent`, "applyBaseEvent", nil),
			scriptStep(`compute("A")`, "compute", nil),
			scriptStep(`readWith("A", false)`, "read", map[string]any{"ruleFail": false}),
			scriptStep(`applyRead("A", 0)`, "applyAny", map[string]any{"k": map[string]any{"#bigint": "0"}}),
			scriptStep(`deliver({ issue: "A", kind: "notice", role: "tester", head: 0, phase: "testing" })`, "deliverFor",
				map[string]any{"m": itfRow("notice", "tester", 0, "testing")}),
		),
	},
	{
		name:  "decisiveReadFinishesDeferredReviewWithoutAsk",
		start: `initWith(Map("A" -> "reviewing"), Map("A" -> true), { unread: false, strict: false, required: false })`,
		steps: append(append([]stallScriptStep{}, stallConfirm...),
			scriptStep(`review("A")`, "review", nil),
			scriptStep(`runCIWith("A", CI_MISSING)`, "runCI", nil),
			scriptStep(`readWith("A", false)`, "read", map[string]any{"ruleFail": false}),
			scriptStep(`applyRead("A", 0)`, "applyAny", map[string]any{"k": itfInt(0)}),
		),
	},
	{
		name:  "deferredReviewDeadlineSurvivesRestart",
		start: `initWith(Map("A" -> "reviewing"), Map("A" -> true), { unread: false, strict: false, required: false })`,
		steps: append(append([]stallScriptStep{}, stallConfirm...),
			scriptStep(`review("A")`, "review", nil),
			scriptStep(`restart`, "restart", nil),
			scriptStep(`readWith("A", false)`, "read", map[string]any{"ruleFail": false}),
			scriptStep(`applyRead("A", 0)`, "applyAny", map[string]any{"k": itfInt(0)}),
			scriptStep(`expireReviews`, "expireReviews", nil),
		),
	},
}

// stallScriptTraces has Quint test the hand-written runs against the model, writing the trace of
// each, and reads each trace with the actions and picks of its run, which `quint test` does not
// record. The runs import stall_notice under the bounds of stall_notice_conformance_sessions. A
// run the model refuses fails the test, as a missing tool does.
func stallScriptTraces(t *testing.T) []modelreplay.Trace {
	t.Helper()
	// The harness fails the test unless the quint on PATH is the pinned one, with its evaluator.
	modelreplay.Quint(t)
	binary, err := exec.LookPath("quint")
	if err != nil {
		t.Fatalf("model replay unavailable: quint not on PATH: %v", err)
	}
	model, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "tests", "models", "stall-notice", "stall_notice.qnt"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(model); err != nil {
		t.Fatalf("model replay unavailable: %v", err)
	}
	scratch := t.TempDir()
	from, err := filepath.Rel(scratch, strings.TrimSuffix(model, ".qnt"))
	if err != nil {
		t.Fatal(err)
	}
	var module strings.Builder
	fmt.Fprintf(&module, `module stall_notice_runs {
  import stall_notice(
    ISSUES = Set("A"),
    LINE = List("implementing", "testing", "reviewing", "accepting", "retro", "merging"),
    SCENARIOS = Set({ issues: Set("A"), line: List("implementing", "testing", "reviewing", "accepting", "retro", "merging"), held: Set(false), redeliver: false, maxInflight: 2,
      phases: Set("testing"), rules: Set({ unread: false, strict: false, required: true }), conflicts: Set(true),
      limits: { head: 2, base: 1, lost: 0, restarts: 0, ruleFails: 0, holds: 0, back: 1, close: 0, crash: 3, adv: 99 } }),
    MAX_HEAD = 2, MAX_INFLIGHT = 1, MAIN_RULES = false, ALL_ROWS = true,
  ).* from %q
`, from)
	for _, script := range stallScripts {
		fmt.Fprintf(&module, "  run %sTest = %s", script.name, script.start)
		for _, step := range script.steps {
			fmt.Fprintf(&module, "\n    .then(%s)", step.call)
		}
		module.WriteString("\n")
	}
	module.WriteString("}\n")
	file := filepath.Join(scratch, "stall_notice_runs.qnt")
	if err := os.WriteFile(file, []byte(module.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "test", file, "--main=stall_notice_runs", "--match=Test$", "--backend=rust",
		"--out-itf="+filepath.Join(scratch, "out_{test}_{seq}.itf.json"))
	cmd.Dir = scratch
	cmd.Env = append(cmd.Environ(), "NO_COLOR=1", "FORCE_COLOR=0")
	out, err := cmd.CombinedOutput()
	if text := string(out); strings.Contains(text, "Fetching Rust evaluator") || strings.Contains(text, "Downloading Apalache") {
		t.Fatalf("model replay unavailable: Quint tried to download a tool\n%s", out)
	}
	if err != nil {
		t.Fatalf("quint test of the hand-written runs: %v\n%s\n%s", err, out, module.String())
	}
	traces := make([]modelreplay.Trace, 0, len(stallScripts))
	for _, script := range stallScripts {
		files, err := filepath.Glob(filepath.Join(scratch, "out_"+script.name+"Test_*.itf.json"))
		if err != nil || len(files) != 1 {
			t.Fatalf("quint test wrote %v for the run %s (%v), want one trace", files, script.name, err)
		}
		trace, err := scriptTrace(files[0], script)
		if err != nil {
			t.Fatalf("the trace of the run %s: %v", script.name, err)
		}
		trace.Name = script.name
		traces = append(traces, trace)
	}
	return traces
}

// scriptTrace reads the trace of script that `quint test` wrote to path, giving each state the
// action and the picks of the step that reached it.
func scriptTrace(path string, script stallScript) (modelreplay.Trace, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return modelreplay.Trace{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var wire map[string]any
	if err := dec.Decode(&wire); err != nil {
		return modelreplay.Trace{}, err
	}
	states, _ := wire["states"].([]any)
	if len(states) != len(script.steps)+1 {
		return modelreplay.Trace{}, fmt.Errorf("%d states for a start and %d steps", len(states), len(script.steps))
	}
	for i, raw := range states {
		state, ok := raw.(map[string]any)
		if !ok {
			return modelreplay.Trace{}, errors.New("a state is not a record")
		}
		action, picks := "init", map[string]any{}
		if i > 0 {
			step := script.steps[i-1]
			action = step.action
			names := make([]string, 0, len(step.picks))
			for name := range step.picks {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				picks[name] = map[string]any{"tag": "Some", "value": step.picks[name]}
			}
		}
		state["mbt::actionTaken"], state["mbt::nondetPicks"] = action, picks
	}
	patched, err := json.Marshal(wire)
	if err != nil {
		return modelreplay.Trace{}, err
	}
	return modelreplay.ReadITF(bytes.NewReader(patched))
}
