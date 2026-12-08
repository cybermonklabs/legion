package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
)

// `legion-sim run --models <fit>` takes every length and every outcome of the work from models
// fitted on other windows, as a forecast's own run does, in place of the window's own record:
// the output names each distribution it drew from, and a run with no models names none.
func TestLegionSimRunTakesItsLengthsFromTheModels(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	models := filepath.Join(t.TempDir(), "models.json")
	runLegionSim(t, binary, "fit", "--window", windowOne, "--window", windowTwo,
		"--out", models, "--commit", "abc1234")

	drawn := runLegionSim(t, binary, "run", "--window", windowThree, "--models", models, "--seeds", "1-3")
	own := runLegionSim(t, binary, "run", "--window", windowThree, "--seeds", "1-3")
	if !strings.Contains(drawn, "drawn from:") {
		t.Errorf("`legion-sim run --models` names no distribution it drew a length from:\n%s", drawn)
	}
	if strings.Contains(own, "drawn from:") {
		t.Errorf("`legion-sim run` with no models drew a length from a model:\n%s", own)
	}
	if drawn == own {
		t.Error("`legion-sim run --models` gave what the window's own lengths give, so the models moved nothing")
	}
}

// `--seeds` names the seeds a run makes: a range that ends at the largest whole number ends,
// a range of more seeds than one run makes is refused by the bound its help names, and a seed
// named twice is refused, since a run of one seed twice weighs it twice in every mean.
func TestLegionSimRunRefusesSeedsItCannotRun(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	for _, row := range []struct {
		name  string
		seeds string
		says  string
	}{
		{
			name:  "a range of more seeds than one run makes",
			seeds: "1-18446744073709551615",
			says:  "10000",
		},
		{
			name:  "a seed named twice",
			seeds: "1,1",
			says:  "twice",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out, code := runLegionSimFailing(t, binary, "run",
				"--window", filepath.Join("testdata", "window.json"), "--seeds", row.seeds)
			if code != 2 || !strings.Contains(out, row.says) {
				t.Errorf("`legion-sim run --seeds %s` exited %d saying\n%s\nwant 2 and a refusal naming %q",
					row.seeds, code, out, row.says)
			}
		})
	}
	help := runLegionSim(t, binary, "run", "--help")
	if !strings.Contains(help, "10000") {
		t.Errorf("`legion-sim run --help` names no bound on --seeds:\n%s", help)
	}
}

// The largest seed a range may end at runs, and the run ends: the counter of the range does not
// go round.
func TestLegionSimRunsTheLargestSeed(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	out := runLegionSim(t, binary, "run", "--window", filepath.Join("testdata", "window.json"),
		"--seeds", "18446744073709551614-18446744073709551615")
	if !strings.Contains(out, "seeds: 18446744073709551614-18446744073709551615") {
		t.Errorf("`legion-sim run` over the two largest seeds printed\n%s\nwant both named", out)
	}
}

// The production command, not just a direct Run, prints the observer's verdicts and counts.
// Review evidence remains unread and the entry already in the queue stays Queued.
func TestLegionSimRunPrintsRecordedWindowVerdicts(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	args := []string{"run", "--window", filepath.Join("..", "..", "internal", "sim", "testdata", "windows", "merge-window.json"),
		"--merge", "recorded-window", "--seed", "1"}
	var result sim.Result
	out := runLegionSim(t, binary, append(args, "--json")...)
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("legion-sim run --json: %v\n%s", err, out)
	}
	if len(result.EntryVerdicts) == 0 {
		t.Fatalf("legion-sim run --json printed no entryVerdicts:\n%s", out)
	}
	counts := map[string]int{}
	for _, v := range result.EntryVerdicts {
		counts[v.Kind]++
		if v.Kind == bridge.Name(bridge.Free) || v.Kind == "" {
			t.Fatalf("unexpected verdict: %+v", v)
		}
		if v.Kind == bridge.Name(bridge.NotJudged) && (len(v.Unread) == 0 || len(v.Missing) == 0) {
			t.Fatalf("Not judged without its unread facts and missing fields: %+v", v)
		}
		if v.QueueCap != 0 || v.ApprovalMode != "review" {
			t.Fatalf("unstated evaluator parameters: %+v", v)
		}
	}
	if counts[bridge.Name(bridge.Queued)] == 0 || counts[bridge.Name(bridge.NotJudged)] == 0 {
		t.Fatalf("verdicts omit queued or waiting work: %v", counts)
	}
	for kind, count := range counts {
		if result.EntryVerdictCounts[kind] != count {
			t.Errorf("JSON summary %s=%d; want %d", kind, result.EntryVerdictCounts[kind], count)
		}
	}
	text := runLegionSim(t, binary, args...)
	for _, want := range []string{"merge window verdicts (first seed):", bridge.Name(bridge.Queued) + ":",
		bridge.Name(bridge.NotJudged) + ":", "queue cap 0, review mode", "unread:", "missing:", "draft_head_ref_base_ref_stack_course"} {
		if !strings.Contains(text, want) {
			t.Errorf("legion-sim run printed no %q:\n%s", want, text)
		}
	}
}
