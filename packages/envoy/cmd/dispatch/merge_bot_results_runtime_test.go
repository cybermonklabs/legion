package main

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The issues of TestMergeBotResultsReadsRuntime, by number, ranked in that order.
const (
	// gateIssue is ACME-1, whose one check CI proves, c1 of the run go-checks, names no branch.
	gateIssue = 1
	// gateBranchIssue is ACME-2, whose checks b5 and b6 of the run go-checks each name the branch
	// of one of its two pull requests, feature-5 and feature-6.
	gateBranchIssue = 2
	// gateLowerIssue is ACME-3, below both, with no Verification document.
	gateLowerIssue = 3
	// gateOldNameIssue is ACME-4, whose check o1 names gateOldJob.
	gateOldNameIssue = 4
)

// The pull requests of TestMergeBotResultsReadsRuntime whose rows read a check CI proves, each of
// whose records holds one go-checks run that passed, unless it says otherwise.
const (
	// gateOtherApp is ACME-1's, whose run is runtimeOtherApp's alone.
	gateOtherApp = 1
	// gateCIApp is ACME-1's, whose run is the CI App's.
	gateCIApp = 2
	// gateGap is ACME-1's, whose run is the CI App's, in a suite whose completion reached Dispatch's
	// CI record and whose workflow_run never did: the record holds a gap of the suite.
	gateGap = 3
	// gateNoRow is ACME-1's, whose run is the CI App's, which GitHub lists and the listener's record
	// holds, while Dispatch's CI record holds no row of its head.
	gateNoRow = 4
	// gateBranchGap is ACME-2's, b5's subject, as gateGap.
	gateBranchGap = 5
	// gateBranchNoRow is ACME-2's, b6's subject, as gateNoRow.
	gateBranchNoRow = 6
	// gateOldName is ACME-4's, whose one run is gateNewJob's, by the CI App.
	gateOldName = 11
	// gateLaterAttempt is ACME-1's, whose record holds two go-checks runs of the CI App in one
	// suite, a failure and, two minutes later, a success, with the suite whole and the one attempt
	// of its workflow run, which started after the failure did: an attempt the record lacks would
	// decide which run stands.
	gateLaterAttempt = 12
)

// gateLowerOf is ACME-3's pull request that edits the file of each pull request whose record
// cannot decide its check, by that pull request: the two conflict, and ACME-3 ranks lower.
var gateLowerOf = map[int]int{gateGap: 7, gateNoRow: 8, gateBranchGap: 9, gateBranchNoRow: 10}

// runtimeOtherApp is a GitHub App that is not the one the CI checks map gives go-checks, GitHub
// Actions.
const runtimeOtherApp = 57789

// gateOldJob is a job CI renamed, and gateNewJob the job the repository's CI checks map gives it in
// its place.
const (
	gateOldJob = "test / test"
	gateNewJob = "go / unit"
)

// The Verification documents of TestMergeBotResultsReadsRuntime's issues, in the spelling Dispatch
// stores, which the CLI refuses any other text for.
const (
	gateVerification = ":::check{#c1 when=\"before_merge\" negative_control=\"A head whose Go checks fail.\" ci_check=\"go-checks\"}\n" +
		"The Go checks pass at the head.\n:::\n"
	gateOldNameVerification = ":::check{#o1 when=\"before_merge\" negative_control=\"A head whose unit tests fail.\" ci_check=\"" + gateOldJob + "\"}\n" +
		"The unit tests pass at the head.\n:::\n"
)

// gateBranchVerification is ACME-2's: b5 and b6, each proved by go-checks at the head of the
// branch it names.
var gateBranchVerification = gateBranchCheck(gateBranchGap) + "\n" + gateBranchCheck(gateBranchNoRow)

func gateBranchCheck(number int) string {
	return fmt.Sprintf(":::check{#b%d when=\"before_merge\" negative_control=\"A head of feature-%d whose Go checks fail.\" ci_check=\"go-checks\" branches=\"feature-%d\"}\n"+
		"The Go checks pass at the head of feature-%d.\n:::\n", number, number, number, number)
}

// runtimeUndecidedLine is the line the server writes for each check a read of the merge bot's gate
// could not decide from Dispatch's CI record of a head, with the fact the record lacks and the
// selection's detail, which names the gap.
const runtimeUndecidedLine = "dispatch: merge gate: Dispatch's CI record cannot decide a check"

// runtimeGateReads is how many of the gate's reads at the head of #3 (gateGap) the test watches
// after the first group the bot records. The bot reads the issues' results at each step, every
// second on its test intervals (mergebot.FastIntervals, mergebot.Bot.Step), and the server writes
// runtimeUndecidedLine naming #3's head at each read of it, since the record there holds a gap: each
// line is a judgement whose gate read could have listed check runs, and the wall-clock minute the
// readings replace held about 60 of them. The planted fault that takes that line away
// (results-no-undecided-line) leaves no read to count: that run waits instead for a group that
// leaves #3 out for its issue's results, which shows the gate read it, and goes on to the assertion
// that names the fault. With unnamed-check-nowhere planted, c1 applies to no pull request, so the
// gate reads no check at #3's head and logs none: that run reads the first group alone.
const runtimeGateReads = 10

// runtimeGateReadsAfterFirstGroup counts the lines of runtimeUndecidedLine that name head in output
// after the bot's first group's record line, none where output holds no group's.
func runtimeGateReadsAfterFirstGroup(output, head string) int {
	_, after, found := strings.Cut(output, "dispatch: merge bot: recorded the group it would build")
	if !found {
		return 0
	}
	reads := 0
	for _, line := range groupCancelLines(after, runtimeUndecidedLine) {
		if line["head"] == head {
			reads++
		}
	}
	return reads
}

// TestMergeBotResultsReadsRuntime is the whole process's proof of c-gate-surface: the merge bot's
// gate reads each check CI proves at a head from Dispatch's CI record of the head by the one
// selection, and lists no check run at GitHub. A real envoy-dispatch in print mode, with real NATS,
// the real conflict worker and the real CLI, judges twelve open pull requests. The test writes each
// head's runs into Dispatch's record through the handlers the CI-lane intake applies
// (cieventstest), and into the listener's record, which the merge window reads; it runs no
// listener, and GitHub's stand-in lists the same runs.
//
// At #1, whose record holds a passing go-checks run of another App alone, the window lists go-checks
// passed and the gate reads c1 not passing, while #2, whose passing run is the CI App's, passes it.
// #11 passes o1, which names a job CI renamed, through the CI checks map's entry for it. #3's record
// holds its run's suite completed and no workflow run of it, a gap of the record, and Dispatch's
// record holds no row of #4's head, whose passing run GitHub lists; on ACME-2, whose checks name
// branches, #5 and #6 are the same. Each reads its check not passing with the gate's read still
// read (record_undecided, not read_failed), so the lower pull request that conflicts with it (#7 to
// #10) is free, and the server logs each such answer with the head, the fact "a gap of the record"
// and a detail that names the gap: the suite with no workflow run, or no row of the head. #12's
// record holds two runs of one suite that did not conclude alike, and no attempt the earlier one is
// in, which would decide between them, so the gate reads c1 ambiguous there, not passing, and the
// server logs the head with the fact "earlier attempts not recorded". The GitHub stand-in lists no
// check run of ACME-1's heads, nor of ACME-2's, which the gate reads by its ordinary read too. All
// of it is read through runtimeGateReads of the gate's reads at #3's head after the first group the
// bot records. Each check applies to the pull requests of the branches it names, and one that names
// none to those whose branch no check of its document names (checkapply): `dispatch results` prints
// c1 at each of ACME-1's pull requests, and b5 and b6 each at the one pull request of its branch.
//
// Each planted fault of runtimeControls whose subtest is "results" fails the assertion that names
// it: a run of any App counts (results-any-app); the map's entries are not read (results-no-map);
// a gap of the record reads read_failed at the ordinary read or at the read at a head, so the lower
// pull request is not judged (results-gap-read-failed, results-gap-read-failed-at-head); each read
// at a head, or the ordinary read, lists the head's check runs at GitHub (results-lists-github,
// results-ordinary-lists-github); the gate logs nothing of a check the record cannot decide
// (results-no-undecided-line); a head with no row reads absent, so the gate logs nothing there
// (results-no-row-absent); the gate logs nothing of the ambiguous answer
// (results-no-attempts-line); a check that names branches applies to every pull request of its
// issue (named-check-everywhere); and one that names none applies to no pull request, so the gate
// leaves no pull request of ACME-1 out for c1 (unnamed-check-nowhere).
func TestMergeBotResultsReadsRuntime(t *testing.T) {
	t.Parallel()
	if control := *mergeBotRuntimeControl; control != "" {
		c, ok := runtimeControls[control]
		if !ok {
			t.Fatalf("unknown control %q", control)
		}
		if c.Subtest != "results" {
			t.Skipf("control %s plants no fault in this test", control)
		}
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" { // CI's target starts the server: a skip there tests nothing
			t.Fatal(storetest.DatabaseURLEnv + " must be set for the whole-process results proof")
		}
		t.Skip(storetest.DatabaseURLEnv + " must be set for the whole-process results proof")
	}
	passed := func(name string) []runtimeCIRun { return []runtimeCIRun{{Name: name, Conclusion: "success"}} }
	noWorkflowRun := []runtimeCIRun{{Name: "go-checks", Conclusion: "success", NoWorkflowRun: true}}
	scenario := runtimeScenario{Name: "results-gate", Pulls: 12, CreateStaged: true,
		Issues: map[int]int{gateOtherApp: gateIssue, gateCIApp: gateIssue, gateGap: gateIssue, gateNoRow: gateIssue, gateLaterAttempt: gateIssue,
			gateBranchGap: gateBranchIssue, gateBranchNoRow: gateBranchIssue, gateOldName: gateOldNameIssue},
		Verifications: map[int]string{gateIssue: gateVerification, gateBranchIssue: gateBranchVerification, gateOldNameIssue: gateOldNameVerification},
		CIRuns: map[int][]runtimeCIRun{
			gateOtherApp: {{Name: "go-checks", Conclusion: "success", App: runtimeOtherApp}},
			gateCIApp:    passed("go-checks"), gateGap: noWorkflowRun, gateNoRow: passed("go-checks"),
			gateBranchGap: noWorkflowRun, gateBranchNoRow: passed("go-checks"), gateOldName: passed(gateNewJob),
			gateLaterAttempt: {{Name: "go-checks", Conclusion: "failure"}, {Name: "go-checks", Conclusion: "success", Rerun: true}},
		},
		NoRecordRow: []int{gateNoRow, gateBranchNoRow},
		SameFile:    map[int]int{},
	}
	for higher, lower := range gateLowerOf {
		scenario.Issues[lower], scenario.SameFile[lower] = gateLowerIssue, higher
	}
	// Before any pull request is published, so before any read of a head: the map in force.
	scenario.BeforePublish = func(h *mergeBotRuntime) {
		storeRuntimeCIChecksMap(h)
	}
	h := startMergeBotRuntime(t, "print", scenario)
	records := mergebotstore.New(h.database.Pool)
	testwait.Until(t, "the first group the bot records", func() (withOutput[string], bool) {
		group, found, err := records.LastGroup(t.Context(), runtimeRepo)
		return readWith(fmt.Sprintf("%+v %t %v", group, found, err), h.process.Output), err == nil && found
	})
	head := func(number int) string { return h.pulls[number-1].Head }
	// The readings below are what Dispatch and the conflict worker did through those reads, so both
	// must run through all of them: a process that exits early leaves readings that say nothing of
	// the reads after.
	testwait.Until(t, fmt.Sprintf("the gate's %d reads at #%d's head after the bot's first group, or an exit", runtimeGateReads, gateGap), func() (withOutput[string], bool) {
		select {
		case <-h.process.Exited:
			return readWith("Dispatch exited", h.process.Output), true
		case <-h.worker.Exited:
			return readWith("the conflict worker exited", h.process.Output), true
		default:
		}
		reads := runtimeGateReadsAfterFirstGroup(h.process.Output.String(), head(gateGap))
		if *mergeBotRuntimeControl == "unnamed-check-nowhere" {
			return readWith("the first group", h.process.Output), true
		}
		if *mergeBotRuntimeControl != "results-no-undecided-line" {
			return readWith(fmt.Sprintf("%d of %d reads", reads, runtimeGateReads), h.process.Output), reads >= runtimeGateReads
		}
		group, found, err := records.LastGroup(t.Context(), runtimeRepo)
		read := err == nil && found && slices.ContainsFunc(group.LeftOut, func(left mergebot.LeftOut) bool {
			return left.Number == gateGap && left.Reason == mergebot.LeftOutIssueResultsNotPassed
		})
		return readWith(fmt.Sprintf("the last group %+v %t %v", group.LeftOut, found, err), h.process.Output), read
	})
	select {
	case <-h.process.Exited:
		t.Fatalf("Dispatch exited within %d reads at #%d's head after the first group; its output:\n%s", runtimeGateReads, gateGap, h.process.Output.String())
	case <-h.worker.Exited:
		t.Fatalf("the conflict worker exited within %d reads at #%d's head after the first group; its output:\n%s", runtimeGateReads, gateGap, h.worker.Output.String())
	default:
	}
	reads := runtimeGateReadsAfterFirstGroup(h.process.Output.String(), head(gateGap))

	listed := h.listingsAt([]string{head(gateOtherApp), head(gateCIApp), head(gateGap), head(gateNoRow), head(gateLaterAttempt)})
	branchListed := h.listingsAt([]string{head(gateBranchGap), head(gateBranchNoRow)})
	output := h.process.Output.String()
	last, found, err := records.LastGroup(t.Context(), runtimeRepo)
	if err != nil || !found {
		t.Fatalf("the bot's last group: %t %v", found, err)
	}
	// judged is how the last group holds pull request number: a member, or the reason it leaves it
	// out, with the fact not read or the check not passed where the reason names one.
	judged := func(number int) string {
		if slices.ContainsFunc(last.Members, func(m mergebot.Member) bool { return m.Number == number }) {
			return "member"
		}
		for _, left := range last.LeftOut {
			if left.Number == number {
				return strings.Join(strings.Fields(fmt.Sprintf("%s %s %s", left.Reason, left.Fact, left.Check)), " ")
			}
		}
		return "not in the window's admission list"
	}
	free := func(number int) bool {
		return judged(number) == "member" || judged(number) == string(mergebot.LeftOutBeyondSize)
	}
	notPassing := func(number int) bool { return judged(number) == string(mergebot.LeftOutIssueResultsNotPassed) }
	judgedOf := func(numbers ...int) map[int]string {
		states := map[int]string{}
		for _, number := range numbers {
			states[number] = judged(number)
		}
		return states
	}

	var window cistore.Summary
	windowErr := h.database.Pool.QueryRow(t.Context(), `select settlement from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3`,
		runtimeRepo, gateOtherApp, head(gateOtherApp)).Scan(&window)
	windowPassed := windowErr == nil && !slices.Contains(window.Failed.Checks, "go-checks") && !slices.Contains(window.Cancelled.Checks, "go-checks") &&
		slices.ContainsFunc(window.CheckRuns, func(run cistore.CheckRunRef) bool {
			return run.Name == "go-checks" && run.Conclusion == "success" && run.AppID == runtimeOtherApp
		})

	suiteOf := func(number int) int64 {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, check := range h.checks {
			if check.Head == head(number) && check.Name == "go-checks" && check.Suite != nil {
				return check.Suite.ID
			}
		}
		return 0
	}
	undecided := groupCancelLines(output, runtimeUndecidedLine)
	unlogged := map[int]string{}
	for _, number := range []int{gateGap, gateNoRow, gateBranchGap, gateBranchNoRow} {
		gap := fmt.Sprintf("the record holds no workflow run of check suite %d, a GitHub Actions suite", suiteOf(number))
		if number == gateNoRow || number == gateBranchNoRow {
			gap = "the record holds no row of the head"
		}
		if !slices.ContainsFunc(undecided, func(line map[string]string) bool {
			return line["head"] == head(number) && line["check_run"] == "go-checks" && line["fact"] == "a gap of the record" && strings.Contains(line["detail"], gap)
		}) {
			unlogged[number] = fmt.Sprintf("no line at %s with fact %q and a detail naming %q", head(number), "a gap of the record", gap)
		}
	}
	attemptsLogged := slices.ContainsFunc(undecided, func(line map[string]string) bool {
		return line["head"] == head(gateLaterAttempt) && line["check_run"] == "go-checks" && line["fact"] == "earlier attempts not recorded"
	})
	// The pull requests each check applies to, as `dispatch results` prints them: c1, which names no
	// branch, at each of ACME-1's, whose branches no check of ACME-1 names, and b5 and b6 each at the
	// pull request of the branch it names alone (checkapply).
	appliesTo := map[string][]int{"c1": {gateOtherApp, gateCIApp, gateGap, gateNoRow, gateLaterAttempt}, "b5": {gateBranchGap}, "b6": {gateBranchNoRow}}
	reports := map[string]string{}
	applied := true
	for issue, ids := range map[int][]string{gateIssue: {"c1"}, gateBranchIssue: {"b5", "b6"}} {
		key := fmt.Sprintf("ACME-%d", issue)
		reports[key] = h.cli("results", "--issue", key)
		subjects, headings := runtimeResultsSubjects(t, reports[key], ids)
		for _, id := range ids {
			applied = applied && headings[id] == 1 && slices.Equal(subjects[id], appliesTo[id])
		}
	}

	t.Logf("%d reads at #%d's head after the first group, the last group %+v", reads, gateGap, judgedOf(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12))
	t.Logf("#%d's window checks %+v (%v); undecided lines %d, unlogged %v, #%d's earlier attempts not recorded logged %t; "+
		"listings of ACME-1's heads %d, of ACME-2's %d; each check at its pull requests in dispatch results %t",
		gateOtherApp, window.CheckRuns, windowErr, len(undecided), unlogged, gateLaterAttempt, attemptsLogged, listed, branchListed, applied)

	assertApplicability := func(name string, controls []string, ok bool, observed any) {
		t.Helper()
		h.assertions = append(h.assertions, runtimeAssertion{name, "c-results-snapshot", controls, ok, fmt.Sprintf("%+v", observed)})
		if !ok {
			t.Errorf("assertion %s (c-results-snapshot): %v", name, observed)
		}
	}
	assertApplicability("results-cli-applies-by-branch", []string{"named-check-everywhere", "unnamed-check-nowhere"}, applied, reports)

	const check = "c-gate-surface"
	h.assert("window-lists-other-app-pass", check, nil, windowPassed, fmt.Sprintf("%+v (%v)", window, windowErr))
	h.assert("no-check-run-listing", check, []string{"results-lists-github"}, listed == 0, fmt.Sprintf("%d listings of ACME-1's heads", listed))
	h.assert("no-ordinary-read-listing", check, []string{"results-ordinary-lists-github"}, branchListed == 0,
		fmt.Sprintf("%d listings of ACME-2's heads, which the gate reads by its ordinary read", branchListed))
	h.assert("other-app-not-passing", check, []string{"results-any-app", "unnamed-check-nowhere"}, notPassing(gateOtherApp), judgedOf(gateOtherApp))
	h.assert("ci-app-passes", check, nil, free(gateCIApp), judgedOf(gateCIApp))
	h.assert("old-name-passes-through-map", check, []string{"results-no-map"}, free(gateOldName), judgedOf(gateOldName))
	h.assert("lower-conflicting-free", check, []string{"results-gap-read-failed-at-head"}, free(gateLowerOf[gateGap]) && free(gateLowerOf[gateNoRow]),
		judgedOf(gateLowerOf[gateGap], gateLowerOf[gateNoRow]))
	h.assert("gap-and-no-row-not-passing-read", check, nil, notPassing(gateGap) && notPassing(gateNoRow), judgedOf(gateGap, gateNoRow))
	h.assert("branch-lower-conflicting-free", check, []string{"results-gap-read-failed"},
		free(gateLowerOf[gateBranchGap]) && free(gateLowerOf[gateBranchNoRow]), judgedOf(gateLowerOf[gateBranchGap], gateLowerOf[gateBranchNoRow]))
	h.assert("branch-gap-and-no-row-not-passing-read", check, nil, notPassing(gateBranchGap) && notPassing(gateBranchNoRow),
		judgedOf(gateBranchGap, gateBranchNoRow))
	h.assert("earlier-attempts-not-passing", check, nil, notPassing(gateLaterAttempt), judgedOf(gateLaterAttempt))
	h.assert("undecided-logged", check, []string{"results-no-undecided-line", "results-no-row-absent"}, len(unlogged) == 0, unlogged)
	h.assert("earlier-attempts-logged", check, []string{"results-no-attempts-line"}, attemptsLogged,
		fmt.Sprintf("no line at %s with fact %q", head(gateLaterAttempt), "earlier attempts not recorded"))
}

// storeRuntimeCIChecksMap stores the version of the repository's .dispatch/ci-checks.yaml that gives
// gateOldJob gateNewJob in its place, as the architecture importer writes a version and its head
// row, so that version is the one in force.
func storeRuntimeCIChecksMap(h *mergeBotRuntime) {
	t := h.t
	if _, err := h.database.Pool.Exec(t.Context(), `
		insert into ci_check_maps (repo, commit_sha, blob_sha, app_id, apps, entries, workflows)
		values ($1, $2, 'runtime-ci-checks', null, '{}', jsonb_build_object($3::text, jsonb_build_array($4::text)), '{}')`,
		runtimeRepo, h.base, gateOldJob, gateNewJob); err != nil {
		t.Fatalf("store the CI checks map of %s: %v", runtimeRepo, err)
	}
	if _, err := h.database.Pool.Exec(t.Context(), `
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
		select repo, id, commit_sha, nextval('ci_check_map_read_seq') from ci_check_maps where repo = $1`, runtimeRepo); err != nil {
		t.Fatalf("point the CI checks map head of %s at its version: %v", runtimeRepo, err)
	}
}

// runtimeResultsSubjects reads report, what `dispatch results` printed of an issue, for the pull
// requests each check of ids applies to: the number of each subject line under the check's
// heading, sorted, by check, and how many headings each check has.
func runtimeResultsSubjects(t *testing.T, report string, ids []string) (subjects map[string][]int, headings map[string]int) {
	t.Helper()
	subjectLine := regexp.MustCompile(`^  - #([0-9]+)\b`)
	subjects, headings = map[string][]int{}, map[string]int{}
	section := ""
	for line := range strings.Lines(report) {
		if strings.HasPrefix(line, "- ") {
			section = ""
			for _, id := range ids {
				if strings.HasPrefix(line, "- "+id+" ") {
					section = id
					headings[id]++
				}
			}
		}
		if match := subjectLine.FindStringSubmatch(line); section != "" && match != nil {
			number, err := strconv.Atoi(match[1])
			if err != nil {
				t.Fatal(err)
			}
			subjects[section] = append(subjects[section], number)
		}
	}
	for _, id := range ids {
		slices.Sort(subjects[id])
	}
	return subjects, headings
}
