package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	gateIssue        = 1
	gateBranchIssue  = 2
	gateLowerIssue   = 3
	gateOldNameIssue = 4
)

const (
	gateOtherApp     = 1
	gateCIApp        = 2
	gateGap          = 3
	gateNoRow        = 4
	gateBranchGap    = 5
	gateBranchNoRow  = 6
	gateOldName      = 11
	gateLaterAttempt = 12
)

var gateLowerOf = map[int]int{gateGap: 7, gateNoRow: 8, gateBranchGap: 9, gateBranchNoRow: 10}

const runtimeOtherApp = 57789

const (
	gateOldJob = "test / test"
	gateNewJob = "go / unit"
)

const (
	gateVerification = ":::check{#c1 when=\"before_merge\" negative_control=\"A head whose Go checks fail.\" ci_check=\"go-checks\"}\n" +
		"The Go checks pass at the head.\n:::\n"
	gateOldNameVerification = ":::check{#o1 when=\"before_merge\" negative_control=\"A head whose unit tests fail.\" ci_check=\"" + gateOldJob + "\"}\n" +
		"The unit tests pass at the head.\n:::\n"
)

var gateBranchVerification = gateBranchCheck(gateBranchGap) + "\n" + gateBranchCheck(gateBranchNoRow)

func gateBranchCheck(number int) string {
	return fmt.Sprintf(":::check{#b%d when=\"before_merge\" negative_control=\"A head of feature-%d whose Go checks fail.\" ci_check=\"go-checks\" branches=\"feature-%d\"}\n"+
		"The Go checks pass at the head of feature-%d.\n:::\n", number, number, number, number)
}

const runtimeUndecidedLine = "dispatch: merge gate: Dispatch's CI record cannot decide a check"

const runtimeGateReads = 10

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
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(storetest.DatabaseURLEnv + " must be set for the whole-process results proof")
		}
		t.Skip(storetest.DatabaseURLEnv + " must be set for the whole-process results proof")
	}
	passed := func(name string) []runtimeCIRun { return []runtimeCIRun{{Name: name, Conclusion: "success"}} }
	noWorkflowRun := []runtimeCIRun{{Name: "go-checks", Conclusion: "success", NoWorkflowRun: true}}
	scenario := runtimeScenario{Name: "results-gate", Pulls: 12, CreateStaged: true, EventCI: true,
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
	testwait.Until(t, fmt.Sprintf("the window's check row of #%d at its head, or an exit", gateOtherApp), func() (withOutput[string], bool) {
		select {
		case <-h.process.Exited:
			return readWith("Dispatch exited", h.process.Output), true
		case <-h.worker.Exited:
			return readWith("the conflict worker exited", h.process.Output), true
		default:
		}
		var rows int
		err := h.database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_serving_window_checks where repo = $1 and number = $2 and head_sha = $3`,
			runtimeRepo, gateOtherApp, head(gateOtherApp)).Scan(&rows)
		return readWith(fmt.Sprintf("%d rows (%v)", rows, err), h.process.Output), err == nil && rows > 0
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
	output := h.process.Output.String()
	last, found, err := records.LastGroup(t.Context(), runtimeRepo)
	if err != nil || !found {
		t.Fatalf("the bot's last group: %t %v", found, err)
	}
	const notAdmitted = "not in the window's admission list"
	judged := func(number int) string {
		if slices.ContainsFunc(last.Members, func(m mergebot.Member) bool { return m.Number == number }) {
			return "member"
		}
		for _, left := range last.LeftOut {
			if left.Number == number {
				return strings.Join(strings.Fields(fmt.Sprintf("%s %s %s", left.Reason, left.Fact, left.Check)), " ")
			}
		}
		return notAdmitted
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

	var window cievents.WindowChecks
	windowErr := h.database.Pool.QueryRow(t.Context(), `select settlement from pull_request_serving_window_checks where repo = $1 and number = $2 and head_sha = $3`,
		runtimeRepo, gateOtherApp, head(gateOtherApp)).Scan(&window)
	windowPassed := windowErr == nil && window.Source == cievents.WindowSourceLane && window.Passed["go-checks"] == "success" &&
		slices.ContainsFunc(window.AppRuns, func(run cievents.RunRef) bool {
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
	for _, number := range []int{gateGap, gateBranchGap} {
		gap := fmt.Sprintf("the record holds no workflow run of check suite %d, a GitHub Actions suite", suiteOf(number))
		if !slices.ContainsFunc(undecided, func(line map[string]string) bool {
			return line["head"] == head(number) && line["check_run"] == "go-checks" && line["fact"] == "a gap of the record" && strings.Contains(line["detail"], gap)
		}) {
			unlogged[number] = fmt.Sprintf("no line at %s with fact %q and a detail naming %q", head(number), "a gap of the record", gap)
		}
	}
	attemptsLogged := slices.ContainsFunc(undecided, func(line map[string]string) bool {
		return line["head"] == head(gateLaterAttempt) && line["check_run"] == "go-checks" && line["fact"] == "earlier attempts not recorded"
	})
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
	noRowInWindow := map[int]string{}
	noRowResults := map[int]string{}
	noRowRead := true
	type resultCheck struct {
		BlockID string         `json:"block_id"`
		CI      *model.CheckCI `json:"ci"`
	}
	for _, probe := range []struct {
		number, issue int
		check         string
	}{{gateNoRow, gateIssue, "c1"}, {gateBranchNoRow, gateBranchIssue, "b6"}} {
		var cause string
		err := h.database.Pool.QueryRow(t.Context(), `select coalesce(unread_causes ->> ('event-checks@' || head_sha), '')
			from pull_request_window_facts where repo = $1 and number = $2 and head_sha = $3`,
			runtimeRepo, probe.number, head(probe.number)).Scan(&cause)
		judgment := judged(probe.number)
		if err != nil || !strings.Contains(cause, "no CI record of the head") ||
			(judgment != notAdmitted && judgment != string(mergebot.LeftOutNotJudged) && judgment != string(mergebot.LeftOutFactNotRead)+" "+mergebot.LeftOutFactChecks) {
			noRowInWindow[probe.number] = fmt.Sprintf("window: %q (%v); bot: %s", cause, err, judgment)
		}
		report := h.cli("results", "--issue", fmt.Sprintf("ACME-%d", probe.issue), "--at", head(probe.number), "--json")
		noRowResults[probe.number] = report
		var result struct {
			Checks []resultCheck `json:"checks"`
		}
		if err := json.Unmarshal([]byte(report), &result); err != nil {
			t.Fatalf("decode dispatch results for #%d: %v\n%s", probe.number, err, report)
		}
		noRowRead = noRowRead && slices.ContainsFunc(result.Checks, func(check resultCheck) bool {
			return check.BlockID == probe.check && check.CI != nil && check.CI.State == model.CIStateUnread &&
				check.CI.Commit == head(probe.number) && check.CI.Case == model.ReasonReadFailed &&
				strings.Contains(check.CI.Detail, "the record holds no row of the head")
		})
	}
	branchListed := h.listingsAt([]string{head(gateBranchGap), head(gateBranchNoRow)})
	noRowListed := h.listingsAt([]string{head(gateNoRow), head(gateBranchNoRow)})
	var greenAtGitHub []int
	h.mu.Lock()
	for _, number := range []int{gateNoRow, gateBranchNoRow} {
		if slices.ContainsFunc(h.checks, func(run runtimeCheck) bool {
			return run.Head == head(number) && run.Name == "go-checks" && run.App.ID == runtimeActionsApp && run.Conclusion == "success"
		}) {
			greenAtGitHub = append(greenAtGitHub, number)
		}
	}
	h.mu.Unlock()

	t.Logf("%d reads at #%d's head after the first group, the last group %+v", reads, gateGap, judgedOf(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12))
	t.Logf("#%d's window checks %+v (%v); undecided lines %d, unlogged %v, #%d's earlier attempts not recorded logged %t; "+
		"listings of ACME-1's heads %d, of ACME-2's %d; each check at its pull requests in dispatch results %t",
		gateOtherApp, window.AppRuns, windowErr, len(undecided), unlogged, gateLaterAttempt, attemptsLogged, listed, branchListed, applied)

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
		fmt.Sprintf("%d listings of ACME-2's heads through dispatch results", branchListed))
	h.assert("other-app-not-passing", check, []string{"results-any-app", "unnamed-check-nowhere"}, notPassing(gateOtherApp), judgedOf(gateOtherApp))
	h.assert("ci-app-passes", check, nil, free(gateCIApp), judgedOf(gateCIApp))
	h.assert("old-name-passes-through-map", check, []string{"results-no-map"}, free(gateOldName), judgedOf(gateOldName))
	h.assert("lower-conflicting-free", check, []string{"results-gap-read-failed-at-head"}, free(gateLowerOf[gateGap]), judgedOf(gateLowerOf[gateGap]))
	h.assert("gap-not-passing-read", check, nil, notPassing(gateGap), judgedOf(gateGap))
	h.assert("branch-lower-conflicting-free", check, []string{"results-gap-read-failed"},
		free(gateLowerOf[gateBranchGap]), judgedOf(gateLowerOf[gateBranchGap]))
	h.assert("branch-gap-not-passing-read", check, nil, notPassing(gateBranchGap), judgedOf(gateBranchGap))
	h.assert("no-row-not-admitted", check, nil, len(noRowInWindow) == 0, noRowInWindow)
	h.assert("no-row-cli-unread", check, []string{"results-no-row-absent"}, noRowRead, noRowResults)
	h.assert("no-row-cli-no-fallback", check, []string{"results-ordinary-lists-github"},
		slices.Equal(greenAtGitHub, []int{gateNoRow, gateBranchNoRow}) && noRowListed == 0,
		fmt.Sprintf("green GitHub heads %v; check-run listings %d", greenAtGitHub, noRowListed))
	h.assert("earlier-attempts-not-passing", check, nil, notPassing(gateLaterAttempt), judgedOf(gateLaterAttempt))
	h.assert("undecided-logged", check, []string{"results-no-undecided-line"}, len(unlogged) == 0, unlogged)
	h.assert("earlier-attempts-logged", check, []string{"results-no-attempts-line"}, attemptsLogged,
		fmt.Sprintf("no line at %s with fact %q", head(gateLaterAttempt), "earlier attempts not recorded"))
}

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
