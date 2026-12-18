package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func TestLegionSimDefaultsToSharedRankAndOneCommonCeiling(t *testing.T) {
	t.Parallel()
	w, _, err := window.Read(filepath.Join("testdata", "window.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	w.Caps[0].Cap = 1
	w.Issues["ACME-1"].Priority[0].Priority = "P3"
	w.Issues["ACME-2"].Priority[0].Priority = "P0"
	for _, issue := range w.Issues {
		issue.Timeline.Leaves = []window.Leave{{At: issue.Timeline.Segments[0].End, Status: "done"}}
	}
	path := filepath.Join(t.TempDir(), "shared-rank.json")
	if _, _, err := window.Write(path, w); err != nil {
		t.Fatal(err)
	}
	binary := buildLegionSim(t)
	for _, mode := range []string{"default", "priority-first"} {
		args := []string{"run", "--window", path, "--json"}
		if mode != "default" {
			args = append(args, "--priority", mode)
		}
		var result sim.Report
		if err := json.Unmarshal([]byte(runLegionSim(t, binary, args...)), &result); err != nil {
			t.Fatal(err)
		}
		first, second := "ACME-1", "ACME-2"
		if mode != "default" {
			first, second = second, first
		}
		start := w.Issues[first].Timeline.Segments[0].Start
		if !result.Issues[first].FirstStart.Equal(start) ||
			!result.Issues[second].FirstStart.Equal(start.Add(2*time.Hour)) {
			t.Fatalf("mode %s: starts=%v; want %s then %s, never a numeric capacity bypass", mode, result.Issues, first, second)
		}
	}
}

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

// Exercise the shipped command's JSON rows and counts with enough ordinary capacity
// for overlapping queue entries. Merging work still counts against that capacity.
func TestLegionSimRunPrintsRecordedWindowVerdicts(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	fixture := filepath.Join("..", "..", "internal", "sim", "testdata", "windows", "merge-window.json")
	args := []string{"run", "--window", fixture, "--admission", "main+cap=2", "--merge", "recorded-window", "--seed", "1"}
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
	// #20 enters before its recorded queue head. At #10's entry the overlapping
	// peer therefore stays unread, rather than inventing a known queued verdict.
	if !reflect.DeepEqual(counts, map[string]int{"not-judged": 2}) ||
		!reflect.DeepEqual(result.OtherVerdictCounts, map[string]int{"not-judged": 1}) ||
		!reflect.DeepEqual(counts, result.EntryVerdictCounts) {
		t.Fatalf("entryVerdictCounts=%v, recomputed=%v, otherVerdictCounts=%v", result.EntryVerdictCounts, counts, result.OtherVerdictCounts)
	}
	if result.EntryVerdictBound != sim.MaxEntryVerdicts {
		t.Fatalf("entryVerdictBound=%d; want %d", result.EntryVerdictBound, sim.MaxEntryVerdicts)
	}
	refused, code := runLegionSimFailing(t, binary, "run", "--window", fixture, "--merge", "recorded-window+repos=acme/missing")
	if code != 2 || !strings.Contains(refused, "acme/missing") {
		t.Fatalf("a repos name the window does not record was not refused: status %d\n%s", code, refused)
	}
}

// The shipped command judges recorded facts without retaining a closed rank allowance.
// Missing complete-read clocks keep give-way unjudged; a recorded gap and recovery are checked.
// A configured cap begins its one trim only when the recorded base requires the window check.
func TestLegionSimRunJudgesTheRulesOfARecordedWindow(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	windows := filepath.Join("..", "..", "internal", "sim", "testdata", "windows")
	for _, name := range []string{"rule-judge", "give-way"} {
		args := []string{"run", "--window", filepath.Join(windows, name+".json"), "--merge", "recorded-window", "--seed", "1"}
		var result sim.Result
		out := runLegionSim(t, binary, append(args, "--json")...)
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatalf("legion-sim run --json: %v\n%s", err, out)
		}
		j := result.RuleJudgement
		if j == nil || len(j.Breaks) != 0 || j.Moments == 0 || j.Between == 0 || len(j.Checked) == 0 ||
			!j.OneRank || !j.FullConformance || !j.Base.BlockedBy || len(j.Known) != 0 {
			t.Fatalf("%s: the judgement %+v; want checked moments without breaks or an open rank allowance", name, j)
		}
		giveWay := slices.ContainsFunc(j.Checked, func(c sim.RuleCheck) bool { return c.Rule == "R8" && c.Predicate == "giveWayOnlyPastReadGap" })
		if giveWay != (name == "give-way") {
			t.Errorf("%s: R8's give-way checked %t: %+v", name, giveWay, j.Checked)
		}
	}
	w, _, err := window.Read(filepath.Join(windows, "rule-judge.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	repo := w.Repositories["acme/repo-1"]
	repo.RequiredChecks = []window.RequiredChecksAt{{Branch: "main", From: w.From, Contexts: []string{"merge-window"}, Read: true}}
	repo.RecordedFacts = append(repo.RecordedFacts, window.RecordedFact{Kind: window.FactRequiredChecks, From: w.From, To: w.To})
	path := filepath.Join(t.TempDir(), "required-window.json.gz")
	if _, _, err := window.Write(path, w); err != nil {
		t.Fatal(err)
	}
	var capped sim.Result
	out := runLegionSim(t, binary, "run", "--window", path, "--merge", "recorded-window+caps=acme/repo-1:2", "--json")
	if err := json.Unmarshal([]byte(out), &capped); err != nil {
		t.Fatal(err)
	}
	if capped.RuleJudgement == nil || !slices.Equal(capped.RuleJudgement.Caps, []sim.QueueCapSetting{{Repo: "acme/repo-1", Cap: 2}}) ||
		!slices.ContainsFunc(capped.RuleJudgement.Checked, func(c sim.RuleCheck) bool {
			return c.Rule == "R26" && c.Predicate == "initialTailTrim" && c.Count == 1
		}) {
		t.Fatalf("configured cap with a recorded requirement did not start one trim: %+v", capped.RuleJudgement)
	}
}

// `legion-sim run --merge recorded-window --answers` on rule-judge-rank.json and a committed
// answers file whose listing answers name commits of no question of this window prints the merge
// lister's account of acme/repo-1, in text and in JSON: 30's merge at its entry makes three pairs,
// each unjudged because the record holds no pull request's state at its head, so none qualifies,
// no listing question is asked and none is listed, and the list is not complete. A merge list is
// no rule break: the run exits 0.
func TestLegionSimRunPrintsTheMergeListOfARecordedWindow(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	args := []string{"run", "--window", filepath.Join("..", "..", "internal", "sim", "testdata", "windows", "rule-judge-rank.json"),
		"--merge", "recorded-window", "--seed", "1", "--answers", "acme/repo-1=" + filepath.Join("testdata", "merge-list-answers.json")}
	text := runLegionSimStdout(t, binary, args...)
	for _, want := range []string{
		"listing acme/repo-1: 3 pairs considered, 0 excluded, 0 qualified, 3 unjudged, 0 answered, 0 clean before the merge, 0 listed (bound 10000), complete: no",
		"  listing questions acme/repo-1: 0 listed (0 distinct), 0 of them also entry-base questions",
		"  listing unjudged: 3, a pull request's state at its head is not read",
		"rule breaks: 0, bound 10000",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text report omitted %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "listed merge ") {
		t.Errorf("a recorded window listed a merge:\n%s", text)
	}
	out := runLegionSimStdout(t, binary, append(args, "--json")...)
	var result sim.Result
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("legion-sim run --json: %v\n%s", err, out)
	}
	if len(result.Questions) != 1 {
		t.Fatalf("JSON questions %+v; want acme/repo-1's alone", result.Questions)
	}
	l := result.Questions[0].Listing
	if l.Considered != 3 || l.Excluded != 0 || l.Qualified != 0 || l.Answered != 0 || l.Listed != 0 || l.Complete || len(l.Merges) != 0 ||
		l.Asked != 0 || l.Bound != sim.MaxListedMerges {
		t.Fatalf("JSON listing %+v; want three pairs, none qualified, asked or listed, not complete, bound %d", l, sim.MaxListedMerges)
	}
	if want := []sim.ListingGap{{Reason: "a pull request's state at its head is not read", Count: 3}}; !reflect.DeepEqual(l.Unjudged, want) {
		t.Errorf("JSON listing unjudged %+v; want %+v", l.Unjudged, want)
	}
	if !strings.Contains(out, `"merges": []`) {
		t.Errorf("the JSON names no empty list of listed merges:\n%s", out)
	}
}

// The text report prints a merge list whole: its counts, each exclusion and each unjudged reason
// with its count, and an overlap that a capped distinct count leaves a lower bound says so.
func TestListingLinesPrintTheExclusionsAndALowerBoundOverlap(t *testing.T) {
	t.Parallel()
	text := strings.Join(listingLines(sim.QuestionReport{Repo: "acme/repo-1", Listing: sim.ListingReport{
		Considered: 4, Excluded: 2, ExcludedBy: []sim.ListingGap{{Reason: "the head had merged at or before the merge", Count: 2}},
		Qualified: 2, Unjudged: []sim.ListingGap{{Reason: "no Git answer", Count: 2}},
		Asked: 4, Distinct: 3, Overlap: 1, OverlapCapped: true, Merges: []sim.ListedMerge{}, Bound: sim.MaxListedMerges,
	}}), "\n")
	for _, want := range []string{
		"listing acme/repo-1: 4 pairs considered, 2 excluded, 2 qualified, 2 unjudged, 0 answered, 0 clean before the merge, 0 listed (bound 10000), complete: no",
		"  listing questions acme/repo-1: 4 listed (3 distinct), 1, at least: counting stopped at the bound, of them also entry-base questions",
		"  listing excluded: 2, the head had merged at or before the merge",
		"  listing unjudged: 2, no Git answer",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("listing lines omitted %q:\n%s", want, text)
		}
	}
}

// judgingRule is a merge rule that lets no entry into a queue and reports a judgement that holds
// one rule break, as a rule judge that found one does (sim.RuleJudge).
type judgingRule struct{}

func (judgingRule) Step(sim.Queue, time.Time) sim.MergeStep { return sim.MergeStep{} }

func (judgingRule) RuleJudgement() *sim.RuleJudgement {
	return &sim.RuleJudgement{
		Caps:    []sim.QueueCapSetting{{Repo: "acme/repo-1"}},
		Checked: []sim.RuleCheck{{Rule: "R4", Predicate: "queuedKeepsItsStay", Count: 1}},
		Breaks: []sim.RuleBreak{{
			Rule: "R4", Predicate: "queuedKeepsItsStay", Repo: "acme/repo-1", At: "2001-03-05T11:00:10Z", Head: "h0000010", PullRequest: 10,
			Line: "#10 is in the merge queue at its head h000001, yet its verdict is not-judged, not queued",
		}},
		BreakBound: sim.MaxRuleBreaks,
	}
}

// A run whose merge rule's judge found a rule break prints its whole report, the break in it, and
// then fails with exit status 1 and one line on stderr, as text and as JSON.
func TestLegionSimRunFailsOnceItsReportIsOutWhereTheJudgeFoundARuleBreak(t *testing.T) {
	// Not parallel: GOGC keeps this process's collector at its own pace (collectAtLimit).
	t.Setenv("GOGC", "100")
	registry := sim.NewRegistry()
	for _, err := range []error{
		sim.Register(registry, sim.Admission, sim.Rule[sim.AdmissionRule]{Name: "main", Doc: "the daemon's own rule", New: func(sim.Params) (sim.AdmissionRule, error) {
			return sim.Pick[sim.AdmissionRule](sim.Rules, sim.Admission, "main")
		}}),
		sim.Register(registry, sim.Priority, sim.Rule[sim.PriorityRule]{Name: "shared-rank", Doc: "the daemon's line", New: func(sim.Params) (sim.PriorityRule, error) {
			return sim.Pick[sim.PriorityRule](sim.Rules, sim.Priority, "shared-rank")
		}}),
		sim.Register(registry, sim.Merge, sim.Rule[sim.MergeRule]{Name: "judging-test", Doc: "lets no entry in and reports one rule break", New: func(sim.Params) (sim.MergeRule, error) {
			return judgingRule{}, nil
		}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	words := []string{"run", "--window", filepath.Join("testdata", "window.json"), "--merge", "judging-test"}
	for _, asJSON := range []bool{false, true} {
		var stdout, stderr bytes.Buffer
		args := slices.Clone(words)
		if asJSON {
			args = append(args, "--json")
		}
		if code := run(args, &stdout, &stderr, registry); code != 1 || !strings.Contains(stderr.String(), "the rule judge found 1 rule break") {
			t.Fatalf("json %t: exit status %d, stderr %q; want 1 and the rule break named", asJSON, code, stderr.String())
		}
		out := stdout.String()
		if asJSON {
			var result sim.Result
			if err := json.Unmarshal([]byte(out), &result); err != nil || result.RuleJudgement == nil || len(result.RuleJudgement.Breaks) != 1 {
				t.Fatalf("the JSON report before the failure: %v\n%s", err, out)
			}
			continue
		}
		for _, want := range []string{"rule judge (first seed):",
			"rule break R4 queuedKeepsItsStay: acme/repo-1 at 2001-03-05T11:00:10Z, #10 at h0000010, other pull request none: #10 is in the merge queue",
			"measures:"} {
			if !strings.Contains(out, want) {
				t.Errorf("the text report before the failure omitted %q:\n%s", want, out)
			}
		}
	}
}

// boundRule is a merge rule that lets no entry into a queue and whose observation has failed as a
// rule judge's does past its bound on breaks (sim.EntryObserver).
type boundRule struct{}

func (boundRule) Step(sim.Queue, time.Time) sim.MergeStep { return sim.MergeStep{} }

func (boundRule) EntryVerdicts() []sim.EntryVerdict { return nil }

func (boundRule) OtherVerdictCounts() map[string]int { return nil }

func (boundRule) ObservationErr() error {
	return fmt.Errorf("rule breaks reached their bound of %d at acme/repo-1 2001-03-05T11:00:10Z: the run is refused rather than keep more or drop one", sim.MaxRuleBreaks)
}

// A run whose merge rule's observation fails once the run has begun, at the bound on rule breaks,
// fails with exit status 1 and the refusal, naming the bound, on stderr, with no usage hint, and
// prints no report, as text or as JSON.
func TestLegionSimRunFailsWithoutAReportPastItsBoundOnRuleBreaks(t *testing.T) {
	// Not parallel: GOGC keeps this process's collector at its own pace (collectAtLimit).
	t.Setenv("GOGC", "100")
	registry := sim.NewRegistry()
	for _, err := range []error{
		sim.Register(registry, sim.Admission, sim.Rule[sim.AdmissionRule]{Name: "main", Doc: "the daemon's own rule", New: func(sim.Params) (sim.AdmissionRule, error) {
			return sim.Pick[sim.AdmissionRule](sim.Rules, sim.Admission, "main")
		}}),
		sim.Register(registry, sim.Priority, sim.Rule[sim.PriorityRule]{Name: "shared-rank", Doc: "the daemon's line", New: func(sim.Params) (sim.PriorityRule, error) {
			return sim.Pick[sim.PriorityRule](sim.Rules, sim.Priority, "shared-rank")
		}}),
		sim.Register(registry, sim.Merge, sim.Rule[sim.MergeRule]{Name: "bound-test", Doc: "lets no entry in and fails at the bound on breaks", New: func(sim.Params) (sim.MergeRule, error) {
			return boundRule{}, nil
		}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	words := []string{"run", "--window", filepath.Join("testdata", "window.json"), "--merge", "bound-test"}
	for _, asJSON := range []bool{false, true} {
		var stdout, stderr bytes.Buffer
		args := slices.Clone(words)
		if asJSON {
			args = append(args, "--json")
		}
		code := run(args, &stdout, &stderr, registry)
		bound := fmt.Sprintf("rule breaks reached their bound of %d at acme/repo-1", sim.MaxRuleBreaks)
		if code != 1 || !strings.Contains(stderr.String(), bound) || strings.Contains(stderr.String(), "--help") {
			t.Errorf("json %t: exit status %d, stderr %q; want 1 and the bound named, with no usage hint", asJSON, code, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("json %t: a refused run printed a report:\n%s", asJSON, stdout.String())
		}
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

// gitWindowFile writes the merge-window fixture over a repository of real commits, and answers
// the window file and the repository: #10 stands at protected and #20 at conflicting, which
// changes protected's file, and the other project's #30 at clean, each made on base, the
// default branch's one commit.
func gitWindowFile(t *testing.T) (windowPath, source string) {
	t.Helper()
	source = filepath.Join(t.TempDir(), "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", source}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
			"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(file, content string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(source, file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", file)
		git("-c", "commit.gpgsign=false", "commit", "--quiet", "-m", content)
		return git("rev-parse", "HEAD")
	}
	git("init", "--quiet", "--initial-branch=main")
	base := commit("shared.txt", "base\n")
	protected := commit("shared.txt", "protected\n")
	git("checkout", "--quiet", "--detach", base)
	conflicting := commit("shared.txt", "conflicting\n")
	git("checkout", "--quiet", "--detach", base)
	clean := commit("separate.txt", "clean\n")
	w, _, err := window.Read(filepath.Join("..", "..", "internal", "sim", "testdata", "windows", "merge-window.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	repo := w.Repositories["acme/repo-1"]
	repo.BaseCommits[0].Branch, repo.BaseCommits[0].SHA = "main", base
	for i, sha := range []string{protected, conflicting} {
		p := &repo.PullRequests[i]
		p.Heads = []window.PRHead{{At: p.Created, SHA: sha, Tip: sha, MergeBase: base}}
	}
	peer := repo.PullRequests[0]
	peer.Number, peer.Issue, peer.OtherProject, peer.State = 30, "", true, "open"
	peer.Created, peer.Merged, peer.Closed = w.From, time.Time{}, time.Time{}
	peer.QueueStays, peer.Reviews = nil, nil
	peer.Heads = []window.PRHead{{At: w.From, SHA: clean, Tip: clean, MergeBase: base}}
	repo.PullRequests = append(repo.PullRequests, peer)
	windowPath = filepath.Join(t.TempDir(), "window.json.gz")
	if _, _, err := window.Write(windowPath, w); err != nil {
		t.Fatal(err)
	}
	return windowPath, source
}

// runLegionSimStdout runs the built command with args and answers its stdout, failing t for a
// run that does not exit 0. The canonical Git worker logs to stderr as it answers, so stderr is
// not read.
func runLegionSimStdout(t *testing.T, binary string, args ...string) string {
	t.Helper()
	cmd := exec.Command(binary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("legion-sim %s: %v, stderr %q", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String()
}

// `--questions-out` writes a recorded repository's distinct Git questions to a new file, which
// a path that exists, a path whose directory is missing, a rule that plans none or a repository
// the rule does not observe refuses before the run.
// An answers file the canonical executor made of those questions stands in for the clone
// (`--answers`), and the text output counts the questions.
func TestLegionSimRunWritesQuestionsAndReadsAnswers(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	windowPath, source := gitWindowFile(t)
	dir := t.TempDir()
	questionsPath := filepath.Join(dir, "questions.json.gz")
	run := func(args ...string) sim.Result {
		t.Helper()
		out := runLegionSimStdout(t, binary, append([]string{"run", "--window", windowPath, "--merge", "recorded-window", "--json"}, args...)...)
		var result sim.Result
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatalf("legion-sim run --json: %v\n%s", err, out)
		}
		return result
	}
	cloned := run("--git", "acme/repo-1="+source, "--questions-out", "acme/repo-1="+questionsPath)
	questions, err := bridge.ReadQuestionFile(questionsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cloned.Questions) != 1 || cloned.Questions[0].Distinct == 0 || len(questions.Bases) == 0 {
		t.Fatalf("the clone run planned %+v and wrote %+v", cloned.Questions, questions)
	}
	executor, err := bridge.NewLocalExecutor(t.Context(), source, questions.Repo, t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	answers := bridge.AnswerFile{Repo: questions.Repo, Method: bridge.MethodVersion}
	for _, base := range questions.Bases {
		for batch := range slices.Chunk(base.Questions, bridge.MaxBatchSize) {
			response, err := executor.Conflicts(t.Context(), base.Base, batch)
			if err != nil {
				t.Fatal(err)
			}
			for _, answer := range response.Answers {
				answers.Conflicts = append(answers.Conflicts, bridge.BaseAnswer{Base: base.Base, Answer: answer})
			}
		}
	}
	for _, carry := range questions.Carries {
		response, err := executor.ForwardMerges(t.Context(), carry.Base, []bridge.ForwardMergePair{{From: carry.From, To: carry.To}})
		if err != nil {
			t.Fatal(err)
		}
		for _, answer := range response.Answers {
			answers.Carries = append(answers.Carries, bridge.BaseCarryAnswer{Base: carry.Base, Answer: answer})
		}
	}
	if err := executor.Close(); err != nil {
		t.Fatal(err)
	}
	answersPath := filepath.Join(dir, "answers.json")
	if err := bridge.WriteAnswerFile(answersPath, answers); err != nil {
		t.Fatal(err)
	}
	read := run("--answers", "acme/repo-1="+answersPath)
	if !reflect.DeepEqual(read.EntryVerdicts, cloned.EntryVerdicts) || !reflect.DeepEqual(read.Questions, cloned.Questions) {
		t.Fatalf("--answers did not stand in for --git:\nanswers: %+v\nclone: %+v", read.Questions, cloned.Questions)
	}
	q := read.Questions[0]
	line := fmt.Sprintf("questions acme/repo-1: %d judgements, %d of them at recorded moments between or after the queue's steps, "+
		"%d with no read moment or base, %d listed (%d distinct), %d of them at those moments, "+
		"%d covered by a recorded Git gap, %d unanswered, carry %d listed (%d distinct), most in one judgement %d",
		q.Steps, q.Between, q.Unplanned, q.Asked, q.Distinct, q.BetweenAsked, q.Covered, q.Unanswered, q.CarryAsked, q.CarryDistinct, q.MaxPerStep)
	if text := runLegionSimStdout(t, binary, "run", "--window", windowPath, "--merge", "recorded-window",
		"--answers", "acme/repo-1="+answersPath); !strings.Contains(text, line) {
		t.Errorf("text report omitted %q:\n%s", line, text)
	}
	for _, row := range []struct {
		args []string
		says string
	}{
		{[]string{"--merge", "recorded-window", "--questions-out", "acme/repo-1=" + questionsPath}, "exists already"},
		{[]string{"--merge", "recorded-window", "--questions-out", "acme/repo-1=" + filepath.Join(dir, "missing", "questions.json")},
			"record Git questions: the questions file " + filepath.Join(dir, "missing", "questions.json")},
		{[]string{"--merge", "github-queue", "--questions-out", "acme/repo-1=" + filepath.Join(dir, "github.json")}, "--questions-out"},
		{[]string{"--merge", "recorded-window+repos=acme/repo-1", "--questions-out", "acme/missing=" + filepath.Join(dir, "missing.json")},
			"observes no repository acme/missing"},
		{[]string{"--merge", "recorded-window", "--git", "acme/repo-1=" + source, "--answers", "acme/repo-1=" + answersPath},
			"both a captured clone and an answers file"},
		{[]string{"--merge", "recorded-window", "--answers", "acme/repo-1=one", "--answers", "acme/repo-1=two"}, "names two answers files"},
	} {
		out, code := runLegionSimFailing(t, binary, append([]string{"run", "--window", windowPath}, row.args...)...)
		if code != 2 || !strings.Contains(out, row.says) {
			t.Errorf("legion-sim run %v: status %d\n%s\nwant 2 and a refusal saying %q", row.args, code, out, row.says)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatalf("the refused runs left %d files beside the questions and answers, %v", len(entries)-2, err)
	}
}
