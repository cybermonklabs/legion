package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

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

// Exercise the shipped command's registration, JSON fields and text report: one row for each
// entering pull request's own verdict, the other verdicts counted by kind, and the bound.
func TestLegionSimRunPrintsRecordedWindowVerdicts(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	window := filepath.Join("..", "..", "internal", "sim", "testdata", "windows", "merge-window.json")
	args := []string{"run", "--window", window, "--merge", "recorded-window", "--seed", "1"}
	var result sim.Result
	out := runLegionSim(t, binary, append(args, "--json")...)
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("legion-sim run --json: %v\n%s", err, out)
	}
	if len(result.EntryVerdicts) == 0 {
		t.Fatalf("JSON has no entryVerdicts:\n%s", out)
	}
	counts := map[string]int{}
	for _, v := range result.EntryVerdicts {
		counts[v.Kind]++
		if v.Kind == "free" || v.Kind == "" {
			t.Fatalf("invented a free or absent verdict: %+v", v)
		}
		if v.PullRequest != v.Entry {
			t.Fatalf("a row holds another pull request's verdict than the entering one: %+v", v)
		}
		if v.Kind == "not-judged" && (len(v.Unread) == 0 || len(v.Missing) == 0) {
			t.Fatalf("Not judged without missing/unread observations: %+v", v)
		}
		if !slices.Contains(v.Missing, "repository_read_times") {
			t.Fatalf("a row does not name the unrecorded read times: %+v", v)
		}
		if v.QueueCap != 0 || v.ApprovalMode != "review" {
			t.Fatalf("unstated evaluator parameters: %+v", v)
		}
	}
	if counts["not-judged"] == 0 || result.OtherVerdictCounts["queued"] == 0 || !reflect.DeepEqual(counts, result.EntryVerdictCounts) {
		t.Fatalf("entryVerdictCounts=%v, recomputed=%v, otherVerdictCounts=%v", result.EntryVerdictCounts, counts, result.OtherVerdictCounts)
	}
	if result.EntryVerdictBound != sim.MaxEntryVerdicts {
		t.Fatalf("entryVerdictBound=%d; want %d", result.EntryVerdictBound, sim.MaxEntryVerdicts)
	}
	text := runLegionSim(t, binary, args...)
	for _, want := range []string{"merge window verdicts (first seed):", "retained row bound 50000", "other rows (not printed):", "queued:", "not-judged:",
		"queue cap 0, review mode", "unread:", "missing:", "draft_head_ref_base_ref_stack_course", "repository_read_times"} {
		if !strings.Contains(text, want) {
			t.Errorf("text report omitted %q:\n%s", want, text)
		}
	}
	refused, code := runLegionSimFailing(t, binary, "run", "--window", window, "--merge", "recorded-window+repos=acme/missing")
	if code != 2 || !strings.Contains(refused, "acme/missing is no repository the window records") {
		t.Fatalf("a repos name the window does not record was not refused: status %d\n%s", code, refused)
	}
}

func TestLegionSimRunTakesCapturedGitClones(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	source := filepath.Join(t.TempDir(), "captured,clone=one")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", source}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "--quiet", "--initial-branch=main")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
		"-c", "commit.gpgsign=false", "commit", "--quiet", "--allow-empty", "-m", "base")
	args := []string{"run", "--window", filepath.Join("..", "..", "internal", "sim", "testdata", "windows", "merge-window.json"),
		"--merge", "recorded-window", "--git", "acme/repo-1=" + source,
		"--git", "other/repo=" + source, "--git", "acme/repo-1=" + source, "--json"}
	var result sim.Result
	out := runLegionSim(t, binary, args...)
	if err := json.Unmarshal([]byte(out), &result); err != nil || len(result.EntryVerdicts) == 0 {
		t.Fatalf("repeatable --git did not produce recorded verdicts: %v\n%s", err, out)
	}
	bad, code := runLegionSimFailing(t, binary, "run", "--window", filepath.Join("testdata", "window.json"),
		"--merge", "recorded-window", "--git", "acme/repo-1="+filepath.Join(source, "missing"))
	if code != 2 || !strings.Contains(bad, "open captured clone of acme/repo-1") {
		t.Fatalf("--git clone was not opened: status %d\n%s", code, bad)
	}
	for _, flags := range [][]string{
		{"--git", "no-assignment"},
		{"--git", "=missing-repository"},
		{"--git", "acme/repo-1="},
		{"--git", "acme/repo-1=one", "--git", "acme/repo-1=two"},
	} {
		args := append([]string{"run", "--window", filepath.Join("testdata", "window.json")}, flags...)
		out, code := runLegionSimFailing(t, binary, args...)
		if code != 2 || !strings.Contains(out, "--git") {
			t.Errorf("invalid --git %v: status %d\n%s", flags, code, out)
		}
	}
	help := runLegionSim(t, binary, "run", "--help")
	if !strings.Contains(help, "--git") || !strings.Contains(help, "<owner>/<repo>=<path>") {
		t.Errorf("run help omitted captured clone format:\n%s", help)
	}
}
