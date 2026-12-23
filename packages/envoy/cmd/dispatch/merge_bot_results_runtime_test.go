package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The issues of TestMergeBotResultsReadsRuntime, by number, ranked in that order. While no check of
// an issue names branches, the owner's interim keeps no pull request out for some checks with no
// result at a head (mergebot.IssueResults.NoBranchNoResult), so each check whose answer the test
// reads through the bot's judgement of a run that proves nothing names its pull request's branch:
// that judgement then shows the gate's answer, whatever the interim takes.
const (
	// gateIssue is ACME-1, whose one check CI proves, c1 of the run go-checks, names no branch.
	gateIssue = 1
	// gateBranchIssue is ACME-2, whose checks b5 and b6 of the run go-checks each name the branch
	// of one of its two pull requests, feature-5 and feature-6.
	gateBranchIssue = 2
	// gateLowerIssue is ACME-3, below both, with no Verification document.
	gateLowerIssue = 3
	// gateOldNameIssue is ACME-4, whose check o1 names gateOldJob and gateOldName's branch.
	gateOldNameIssue = 4
	// gateOtherAppIssue is ACME-5, whose check b1 of the run go-checks names gateOtherApp's branch.
	gateOtherAppIssue = 5
)

// The pull requests of TestMergeBotResultsReadsRuntime whose rows read a check CI proves, each of
// whose records holds one go-checks run that passed, unless it says otherwise.
const (
	// gateOtherApp is ACME-5's, whose run is runtimeOtherApp's alone.
	gateOtherApp = 1
	// gateCIApp is ACME-1's, whose run is the CI App's.
	gateCIApp = 2
	// gateGap is ACME-1's, whose run is the CI App's, in a suite whose workflow_run never reached
	// the record.
	gateGap = 3
	// gateOverflow is ACME-1's, whose run is the CI App's, and whose head the listener also keyed
	// in a record that overflowed.
	gateOverflow = 4
	// gateBranchGap is ACME-2's, b5's subject, as gateGap.
	gateBranchGap = 5
	// gateBranchOverflow is ACME-2's, b6's subject, as gateOverflow.
	gateBranchOverflow = 6
	// gateOldName is ACME-4's, whose one run is gateNewJob's, by the CI App.
	gateOldName = 11
	// gateLaterAttempt is ACME-1's, whose record holds two go-checks runs of the CI App in one
	// suite, a failure before the suite's attempt 2 started and a success after, and that
	// attempt's workflow_run alone: an earlier attempt would decide which run stands.
	gateLaterAttempt = 12
)

// gateLowerOf is ACME-3's pull request that edits the file of each pull request whose record
// cannot decide its check, by that pull request: the two conflict, and ACME-3 ranks lower.
var gateLowerOf = map[int]int{gateGap: 7, gateOverflow: 8, gateBranchGap: 9, gateBranchOverflow: 10}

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
	gateOldNameVerification = ":::check{#o1 when=\"before_merge\" negative_control=\"A head whose unit tests fail.\" ci_check=\"" + gateOldJob + "\" branches=\"feature-11\"}\n" +
		"The unit tests pass at the head.\n:::\n"
)

// gateBranchVerification is ACME-2's: b5 and b6, each proved by go-checks at the head of the
// branch it names.
var gateBranchVerification = gateBranchCheck(gateBranchGap) + "\n" + gateBranchCheck(gateBranchOverflow)

// The fixture distinguishes the check for feature-2 from the check for unnamed branches.
const runtimeResultsVerification = ":::check{#c1 when=\"before_merge\" negative_control=\"A head whose lint fails.\" ci_check=\"lint\"}\n" +
	"The lint passes at the head.\n:::\n\n" +
	":::check{#c2 when=\"before_merge\" negative_control=\"A head whose build fails.\" ci_check=\"go-checks\" branches=\"feature-2\"}\n" +
	"The Go checks pass at the head.\n:::\n"

func gateBranchCheck(number int) string {
	return fmt.Sprintf(":::check{#b%d when=\"before_merge\" negative_control=\"A head of feature-%d whose Go checks fail.\" ci_check=\"go-checks\" branches=\"feature-%d\"}\n"+
		"The Go checks pass at the head of feature-%d.\n:::\n", number, number, number, number)
}

// The lines the server writes: one for each step that read issues' results, with the heads those
// reads selected for checks CI proves; one for each gate read at a head that selected heads, with
// the reads of the listener's CI record it made; and one for each check run a gate read could not
// decide from the record, with the fact the record lacks.
const (
	runtimeResultsLine   = "dispatch: merge bot: read the issues' results"
	runtimeGateCountLine = "dispatch: merge gate: read the listener's CI record at a head"
	runtimeUndecidedLine = "dispatch: merge gate: the listener's CI record cannot decide a check"
)

// runtimeResultsSteps is how many of the bot's steps that read the issues' results the test watches,
// from the first group the bot records on (a step's results line follows its group record line, so
// the step that records it can be the first counted): each such step is a judgement whose gate read
// could have listed check runs. The bot steps every second on its test intervals, so the readings
// span about as many seconds; the wall-clock minute they replace held about 60 such steps.
const runtimeResultsSteps = 10

// runtimeQuietCounts is how many times, at most, the test counts the bucket's consumers for a count
// that no gate read was in flight across (record-watches-on-nats).
const runtimeQuietCounts = 100

// runtimeResultsStepsAfterFirstGroup counts the lines output holds of the bot's steps that read the
// issues' results (runtimeResultsLine) after its first group's record line, none where it holds no
// group's.
func runtimeResultsStepsAfterFirstGroup(output string) int {
	_, after, found := strings.Cut(output, "dispatch: merge bot: recorded the group it would build")
	if !found {
		return 0
	}
	return strings.Count(after, runtimeResultsLine)
}

// TestMergeBotResultsReadsRuntime is the whole process's proof of c-gate-surface: the merge bot's
// gate reads each check CI proves at a head from the listener's CI record there by the one
// selection, and lists no check run. A real envoy-dispatch in print mode, with real NATS, the real
// conflict worker and the real CLI, judges twelve open pull requests; the test writes their
// records through the listener's store and runs no listener, and GitHub's stand-in lists the same
// runs.
//
// At #1, whose record holds a passing go-checks run of another App alone, the window lists go-checks
// passed and the gate reads b1 not passing, while #2, whose passing run is the CI App's, passes c1.
// #11 passes o1, which names a job CI renamed, through the CI checks map's entry for it. #3's record
// lacks its run's suite's facts and #4's head is also held in an overflowed record; on ACME-2, whose
// checks name branches, #5 and #6 are the same. Each reads its check not passing with the gate's
// read still read, so the lower pull request that conflicts with it (#7 to #10) is free, and the
// server logs each such answer with the head and the fact missing ("suite facts missing", "record
// overflowed"). #12's record holds attempt 2 of a suite and not attempt 1, which would decide
// between its two runs, so the gate reads c1 ambiguous there, not passing, and the server logs the
// head with the fact "earlier attempts not recorded". Every gate line of ACME-1 names the four
// heads its read selected, one watch of the keys of the one pull request at its head and one get
// of each key there; with the two other loops that read a head's record so held off by their
// leases, the consumers the bucket's stream is asked for at each of those heads, which the test
// counts on its own NATS connection, are one for each gate read there and as many as the lines
// name; and the GitHub stand-in lists no check run of ACME-1's heads, nor of the heads of the issues
// whose checks name branches. The bot's step line counts the heads a listing would have listed.
// All of it is read through the bot's runtimeResultsSteps steps of results reads after the first
// group it records.
func TestMergeBotResultsReadsRuntime(t *testing.T) {
	t.Parallel()
	t.Run("records", runtimeResultsReads)
	t.Run("warm-record", runtimeResultsWarmRecord)
}

func runtimeResultsReads(t *testing.T) {
	t.Parallel()
	requireResultsRuntime(t, "results")
	passed := func(name string) []runtimeCIRun { return []runtimeCIRun{{Name: name, Conclusion: "success"}} }
	unfolded := []runtimeCIRun{{Name: "go-checks", Conclusion: "success", Unfolded: true}}
	scenario := runtimeScenario{Name: "results-gate", Pulls: 12, CreateStaged: true,
		Issues: map[int]int{gateOtherApp: gateOtherAppIssue, gateCIApp: gateIssue, gateGap: gateIssue, gateOverflow: gateIssue, gateLaterAttempt: gateIssue,
			gateBranchGap: gateBranchIssue, gateBranchOverflow: gateBranchIssue, gateOldName: gateOldNameIssue},
		Verifications: map[int]string{gateIssue: gateVerification, gateBranchIssue: gateBranchVerification, gateOldNameIssue: gateOldNameVerification,
			gateOtherAppIssue: gateBranchCheck(gateOtherApp)},
		CIRuns: map[int][]runtimeCIRun{
			gateOtherApp: {{Name: "go-checks", Conclusion: "success", App: runtimeOtherApp}},
			gateCIApp:    passed("go-checks"), gateGap: unfolded, gateOverflow: passed("go-checks"),
			gateBranchGap: unfolded, gateBranchOverflow: passed("go-checks"), gateOldName: passed(gateNewJob),
			gateLaterAttempt: {{Name: "go-checks", Conclusion: "failure", Unfolded: true}, {Name: "go-checks", Conclusion: "success", Rerun: true}},
		},
		Overflowed: []int{gateOverflow, gateBranchOverflow},
		SameFile:   map[int]int{},
	}
	for higher, lower := range gateLowerOf {
		scenario.Issues[lower], scenario.SameFile[lower] = gateLowerIssue, higher
	}
	// Before any pull request is published, so before any read of a head: the map in force, the
	// leases of the two loops that read a head's record as the gate does, through the settler's
	// reader, at ACME-1's heads (the check-state settler's of ACME-1 and the CI reconcile's), so
	// each consumer of a head's keys on the bucket is a gate read's, and the test's own count of
	// those consumers.
	var creates *runtimeConsumerCreates
	scenario.BeforePublish = func(h *mergeBotRuntime) {
		storeRuntimeCIChecksMap(h)
		holdRuntimeLease(h, fmt.Sprintf("check-states:ACME-%d", gateIssue))
		holdRuntimeLease(h, cireconcile.Lease)
		creates = watchRuntimeConsumerCreates(h)
	}
	h, records := runResultsRuntime(t, scenario)

	head := func(number int) string { return h.pulls[number-1].Head }
	issueHeads := []string{head(gateCIApp), head(gateGap), head(gateOverflow), head(gateLaterAttempt)}
	branchHeads := []string{head(gateOtherApp), head(gateBranchGap), head(gateBranchOverflow), head(gateOldName)}
	listed, branchListed := h.listingsAt(issueHeads), h.listingsAt(branchHeads)
	// gateLines is ACME-1's gate count lines of log, each with the watches it names.
	gateLines := func(log string) []map[string]string {
		var lines []map[string]string
		for _, line := range groupCancelLines(log, runtimeGateCountLine) {
			if line["issue"] == fmt.Sprintf("ACME-%d", gateIssue) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	// headWatches is what the log says of one of ACME-1's heads, the gate reads at it and the
	// watches their lines name, beside the consumers of its keys the bucket was asked to create.
	type headWatches struct{ Consumers, Reads, Watches int }
	watchesOf := func(log string) map[string]headWatches {
		at := map[string]headWatches{}
		for _, line := range gateLines(log) {
			named, _ := strconv.Atoi(line["watches"])
			w := at[line["head"]]
			w.Reads, w.Watches = w.Reads+1, w.Watches+named
			at[line["head"]] = w
		}
		return at
	}
	// A gate read creates its consumer before it writes its line, so a count of a head's consumers
	// taken between two reads of the log that name the same watches at that head is at least those
	// watches, and exceeds them only while a read of the head is in flight across the count, or where
	// a consumer was made that no line names. The test counts until each of ACME-1's heads has such a
	// count that equals its watches, runtimeQuietCounts times at most; a count below them is a watch
	// no consumer was made for, and ends the counting.
	watches := map[string]headWatches{}
	var crossed, short []string
	for count := 1; len(watches) < len(issueHeads) && len(short) == 0 && count <= runtimeQuietCounts; count++ {
		before := watchesOf(h.process.Output.String())
		created := creates.read(t)
		after := watchesOf(h.process.Output.String())
		for _, issueHead := range issueHeads {
			if _, counted := watches[issueHead]; counted || before[issueHead] != after[issueHead] {
				continue
			}
			number := slices.IndexFunc(h.pulls, func(p runtimePull) bool { return p.Head == issueHead }) + 1
			at := before[issueHead]
			at.Consumers = created[fmt.Sprintf("$KV.%s.*.*.pr%d.%s", bus.CIStateBucket, number, issueHead)]
			switch {
			case at.Consumers == at.Watches:
				watches[issueHead] = at
			case at.Consumers < at.Watches:
				short = append(short, fmt.Sprintf("count %d at %s: %+v", count, issueHead, at))
			default:
				crossed = append(crossed, fmt.Sprintf("count %d at %s: %+v", count, issueHead, at))
			}
		}
	}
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
	for _, number := range []int{gateGap, gateOverflow, gateBranchGap, gateBranchOverflow} {
		fact, missing := "suite facts missing", fmt.Sprintf("[%d]", suiteOf(number))
		if number == gateOverflow || number == gateBranchOverflow {
			fact, missing = "record overflowed", "[]"
		}
		if !slices.ContainsFunc(undecided, func(line map[string]string) bool {
			return line["head"] == head(number) && line["check_run"] == "go-checks" && line["fact"] == fact && line["missing_suites"] == missing
		}) {
			unlogged[number] = fmt.Sprintf("no line at %s with fact %q and missing_suites %s", head(number), fact, missing)
		}
	}
	attemptsLogged := slices.ContainsFunc(undecided, func(line map[string]string) bool {
		return line["head"] == head(gateLaterAttempt) && line["check_run"] == "go-checks" && line["fact"] == "earlier attempts not recorded"
	})

	counts := gateLines(output)
	var miscounted []map[string]string
	for _, line := range counts {
		keys := "1"
		if line["head"] == head(gateOverflow) {
			keys = "2"
		}
		if !slices.Contains(issueHeads, line["head"]) || line["ci_heads"] != strconv.Itoa(len(issueHeads)) || line["watches"] != "1" || line["gets"] != keys {
			miscounted = append(miscounted, line)
		}
	}
	var uncounted []string
	for _, issueHead := range issueHeads {
		if !slices.ContainsFunc(counts, func(line map[string]string) bool { return line["head"] == issueHead }) {
			uncounted = append(uncounted, issueHead)
		}
	}
	watchesHeld := len(watches) == len(issueHeads) && len(short) == 0
	for _, at := range watches {
		watchesHeld = watchesHeld && at.Consumers > 0 && at.Consumers == at.Watches && at.Consumers == at.Reads
	}
	watchesSeen := any(watches)
	if len(watches) < len(issueHeads) || len(short) > 0 {
		watchesSeen = fmt.Sprintf("in %d counts, one equal to the watches came at %d of ACME-1's %d heads (%+v); counts below the watches %q; the last counts above them %q",
			runtimeQuietCounts, len(watches), len(issueHeads), watches, short, crossed[max(len(crossed)-8, 0):])
	}

	most, steps := 0, groupCancelLines(output, runtimeResultsLine)
	for _, line := range steps {
		if heads, err := strconv.Atoi(line["ci_heads"]); err == nil {
			most = max(most, heads)
		}
	}

	t.Logf("%d steps after the first group, the last group %+v", runtimeResultsSteps, judgedOf(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12))
	t.Logf("#%d's window checks %+v (%v); undecided lines %d, unlogged %v, #%d's earlier attempts not recorded logged %t; "+
		"ACME-1's gate count lines %d, miscounted %v, heads with none %v; consumers of ACME-1's heads on the bucket against their reads and watches %+v, "+
		"counts above the watches before one equalled them %d; "+
		"listings of ACME-1's heads %d, of the heads of the issues whose checks name branches %d; %d lines of the bot's reads, the most heads one step's reads selected %d",
		gateOtherApp, window.CheckRuns, windowErr, len(undecided), unlogged, gateLaterAttempt, attemptsLogged,
		len(counts), miscounted, uncounted, watchesSeen, len(crossed), listed, branchListed, len(steps), most)

	const check = "c-gate-surface"
	h.expect("window-lists-other-app-pass", check, nil, windowPassed, fmt.Sprintf("%+v (%v)", window, windowErr))
	h.expect("no-check-run-listing", check, []string{"results-lists-github"}, listed == 0 && branchListed == 0,
		fmt.Sprintf("%d listings of ACME-1's heads, %d of the heads of the issues whose checks name branches", listed, branchListed))
	h.expect("other-app-not-passing", check, []string{"results-any-app"}, notPassing(gateOtherApp), judgedOf(gateOtherApp))
	h.expect("ci-app-passes", check, nil, free(gateCIApp), judgedOf(gateCIApp))
	h.expect("old-name-passes-through-map", check, []string{"results-no-map"}, free(gateOldName), judgedOf(gateOldName))
	h.expect("lower-conflicting-free", check, []string{"results-gap-read-failed-at-head"}, free(gateLowerOf[gateGap]) && free(gateLowerOf[gateOverflow]),
		judgedOf(gateLowerOf[gateGap], gateLowerOf[gateOverflow]))
	h.expect("gap-and-overflow-not-passing-read", check, nil, notPassing(gateGap) && notPassing(gateOverflow), judgedOf(gateGap, gateOverflow))
	h.expect("branch-lower-conflicting-free", check, []string{"results-gap-read-failed-at-head"},
		free(gateLowerOf[gateBranchGap]) && free(gateLowerOf[gateBranchOverflow]), judgedOf(gateLowerOf[gateBranchGap], gateLowerOf[gateBranchOverflow]))
	h.expect("branch-gap-and-overflow-not-passing-read", check, nil, notPassing(gateBranchGap) && notPassing(gateBranchOverflow),
		judgedOf(gateBranchGap, gateBranchOverflow))
	h.expect("earlier-attempts-not-passing", check, nil, notPassing(gateLaterAttempt), judgedOf(gateLaterAttempt))
	h.expect("undecided-logged", check, []string{"results-no-undecided-line"}, len(unlogged) == 0, unlogged)
	h.expect("earlier-attempts-logged", check, []string{"results-no-attempts-line"}, attemptsLogged,
		fmt.Sprintf("no line at %s with fact %q", head(gateLaterAttempt), "earlier attempts not recorded"))
	h.expect("record-reads-counted", check, []string{"results-record-twice"}, len(counts) > 0 && len(miscounted) == 0 && len(uncounted) == 0,
		fmt.Sprintf("miscounted %v; heads with no line %v", miscounted, uncounted))
	h.expect("record-watches-on-nats", check, []string{"results-record-twice", "results-watch-uncounted"}, watchesHeld, watchesSeen)
	h.expect("heads-not-listed-logged", check, nil, most >= len(issueHeads), fmt.Sprintf("the most heads one step's reads selected: %d", most))
}

func runtimeResultsWarmRecord(t *testing.T) {
	t.Parallel()
	requireResultsRuntime(t, "results-warm-record")
	const check = "c-gate-surface"
	var creates *runtimeConsumerCreates
	scenario := runtimeScenario{Name: "results-warm-record", Pulls: 3, CreateStaged: true,
		Issues: map[int]int{1: 1, 2: 2, 3: 1}, SameFile: map[int]int{2: 1}, SharedHead: map[int]int{3: 1},
		Verifications: map[int]string{1: gateVerification},
		CIRuns: map[int][]runtimeCIRun{
			1: {{Name: "go-checks", Conclusion: "success"}},
			3: {{Name: "go-checks", Conclusion: "success"}},
		},
		BeforePublish: func(h *mergeBotRuntime) {
			holdRuntimeLease(h, "check-states:ACME-1")
			holdRuntimeLease(h, cireconcile.Lease)
			creates = watchRuntimeConsumerCreates(h)
		},
	}
	h := startMergeBotRuntime(t, "print", scenario)
	records := mergebotstore.New(h.database.Pool)
	head, lower := h.pulls[0].Head, h.pulls[1].Head
	planAt := func(output, head string) map[string]string {
		var last map[string]string
		for _, line := range groupCancelLines(output, "dispatch: merge window: computed the check-run plan") {
			if line["head"] == head {
				last = line
			}
		}
		return last
	}
	alive := func() {
		t.Helper()
		select {
		case <-h.process.Exited:
			t.Fatalf("Dispatch exited:\n%s", h.process.Output.String())
		case <-h.worker.Exited:
			t.Fatalf("the conflict worker exited:\n%s", h.worker.Output.String())
		default:
		}
	}
	// #1 is a member of the staging seedInactiveIntents starts, so it holds #2 at any rank and the
	// window asks the bot no take of it; #3, at #1's head, holds #2 only while its kept take stands.
	var before int64
	testwait.Until(t, "the running process to warm the passing answer and hold #2 by #1 and #3", func() (withOutput[string], bool) {
		alive()
		var err error
		before, err = records.LatestJudgement(t.Context(), runtimeRepo)
		plan := planAt(h.process.Output.String(), lower)
		var completed bool
		if err == nil {
			err = h.database.Pool.QueryRow(t.Context(), `select completed <> '' from merge_window_passes where repo=$1`, runtimeRepo).Scan(&completed)
		}
		return readWith(fmt.Sprintf("judgement=%d completed=%t plan=%v error=%v", before, completed, plan, err), h.process.Output),
			err == nil && before > 0 && completed && plan["conclusion"] == "failure" && plan["title"] == "Held by #1, #3"
	})
	h.assert("warm-record-starts-held", check, nil, before > 0, fmt.Sprintf("judgement=%d lower=%v", before, planAt(h.process.Output.String(), lower)))

	windowPasses := func() int {
		count := 0
		for _, line := range groupCancelLines(h.process.Output.String(), "dispatch duty: leased pass ran") {
			if line["lease"] == "merge-window" {
				count++
			}
		}
		return count
	}
	wake := func() {
		t.Helper()
		if _, err := h.database.Pool.Exec(t.Context(), `select pg_notify('dispatch_merge_window', '')`); err != nil {
			t.Fatal(err)
		}
	}
	judgingPasses := func() int {
		return len(groupCancelLines(h.process.Output.String(), "dispatch: merge window pass"))
	}
	botRecordsPass := func(what string) {
		t.Helper()
		after := runtimeResultsStepsAfterFirstGroup(h.process.Output.String())
		testwait.Until(t, "the bot to record the judgement of "+what, func() (withOutput[string], bool) {
			alive()
			readSteps := runtimeResultsStepsAfterFirstGroup(h.process.Output.String())
			return readWith(fmt.Sprintf("steps=%d want more than %d", readSteps, after), h.process.Output), readSteps > after
		})
	}
	passes := windowPasses()
	steps := runtimeResultsStepsAfterFirstGroup(h.process.Output.String())
	wake()
	testwait.Until(t, "the learned record dependencies to reach a completed judging pass", func() (withOutput[string], bool) {
		alive()
		count := windowPasses()
		readSteps := runtimeResultsStepsAfterFirstGroup(h.process.Output.String())
		return readWith(fmt.Sprintf("passes=%d steps=%d", count, readSteps), h.process.Output), count > passes && readSteps >= steps+2
	})
	botRecordsPass("the pass that learned the record dependencies")
	var err error
	before, err = records.LatestJudgement(t.Context(), runtimeRepo)
	if err != nil {
		t.Fatal(err)
	}
	passes, judged := windowPasses(), judgingPasses()
	wake()
	testwait.Until(t, "a quiet window pass to reuse the warmed answer", func() (withOutput[string], bool) {
		alive()
		count := windowPasses()
		return readWith(fmt.Sprintf("passes=%d", count), h.process.Output), count > passes
	})
	botRecordsPass("the quiet pass")
	stable, err := records.LatestJudgement(t.Context(), runtimeRepo)
	if err != nil {
		t.Fatal(err)
	}
	quiet := judgingPasses() - judged
	h.assert("warm-record-quiet-answer", check, nil, stable == before && quiet == 0,
		fmt.Sprintf("judgement before=%d after a quiet pass=%d; judging passes during it=%d", before, stable, quiet))

	output := h.process.Output.String()
	readStart := len(output)
	written := h.failRecordedRun(3, "go-checks")
	h.t.Logf("warm-record-write: folded_pr=3 head=%s judgement_before=%d run=%d", head, before, written.CheckRunID)
	wake()
	runtimeWrite(t, h.trace+"/warm-record-write.json", runtimeJSON(t, map[string]any{
		"record": cistore.RevisionKey(runtimeOwner, runtimeName, "3", head), "observation": written, "judgement_before": before,
	}))
	steps = runtimeResultsStepsAfterFirstGroup(output)
	var after int64
	var changed bool
	lastWake := steps
	testwait.Until(t, "a changed window judgement after the folded record write, or ten bot steps", func() (withOutput[string], bool) {
		alive()
		var err error
		after, err = records.LatestJudgement(t.Context(), runtimeRepo)
		output := h.process.Output.String()
		plan := planAt(output[readStart:], lower)
		changed = err == nil && after > before && plan["conclusion"] == "failure" && plan["title"] == "Held by #1"
		if readSteps := runtimeResultsStepsAfterFirstGroup(output); !changed && readSteps > lastWake {
			lastWake = readSteps
			wake()
		}
		return readWith(fmt.Sprintf("judgement=%d want greater than %d lower=%v error=%v", after, before, plan, err), h.process.Output),
			changed || runtimeResultsStepsAfterFirstGroup(output) >= steps+runtimeResultsSteps
	})
	h.expect("warm-record-rejudges-and-releases-rank", check, []string{"results-warm-record-no-digest"}, changed,
		fmt.Sprintf("judgement %d -> %d; lower=%v", before, after, planAt(h.process.Output.String(), lower)))

	heads := map[int]string{1: head, 2: lower, 3: head}
	counted := func(output string) map[string]int {
		at := map[string]int{}
		for _, line := range groupCancelLines(output, runtimeGateCountLine) {
			watches, err := strconv.Atoi(line["watches"])
			if err != nil {
				t.Fatalf("gate watch count: %v", line)
			}
			at[line["head"]] += watches
		}
		return at
	}
	var consumers, logged map[string]int
	var crossed bool
	for range runtimeQuietCounts {
		before := counted(h.process.Output.String())
		created := creates.read(t)
		logged = counted(h.process.Output.String())
		crossed = !maps.Equal(before, logged)
		if crossed {
			continue
		}
		consumers = map[string]int{}
		for number, head := range heads {
			consumers[head] += created[fmt.Sprintf("$KV.%s.*.*.pr%d.%s", bus.CIStateBucket, number, head)]
			if consumers[head] == 0 {
				delete(consumers, head)
			}
		}
		if maps.Equal(consumers, logged) {
			break
		}
	}
	h.expect("warm-record-no-extra-head-watches", check, []string{"results-watch-uncounted"}, !crossed && len(logged) > 0 && maps.Equal(consumers, logged),
		fmt.Sprintf("consumers=%v logged_watches=%v crossed=%t", consumers, logged, crossed))
	runtimeWrite(t, h.trace+"/warm-record-answer.json", runtimeJSON(t, map[string]any{
		"judgement_before": before, "judgement_after": after, "lower_plan": planAt(h.process.Output.String(), lower),
		"consumers": consumers, "logged_watches": logged,
	}))
}

// TestMergeBotResultsApplyEachCheckToItsBranchRuntime is the whole process's proof that the merge
// bot requires at each pull request only the checks that apply to its branch. Twelve open pull
// requests all claim ACME-1, whose Verification document holds c1, of the run lint, which names no
// branch, and c2, of the run go-checks, which names feature-2. Each record holds a lint run and a
// go-checks run of the CI App, each with its suite's facts: #2's and #5's go-checks failed and #3's
// lint failed. The bot leaves #2 out for c2 and #3 out for c1, and no other pull request for its
// results, so #5's failed go-checks gates nothing, and the CLI's results list c1's subjects as every
// pull request but #2 and c2's as #2 alone.
func TestMergeBotResultsApplyEachCheckToItsBranchRuntime(t *testing.T) {
	t.Parallel()
	requireResultsRuntime(t, "results-branches")
	const pulls = 12
	scenario := runtimeScenario{Name: "results-branches", Pulls: pulls, CreateStaged: true, Issues: map[int]int{},
		Verifications: map[int]string{1: runtimeResultsVerification}, CIRuns: map[int][]runtimeCIRun{}}
	for number := 1; number <= pulls; number++ {
		goChecks, lint := "success", "success"
		if number == 2 || number == 5 {
			goChecks = "failure"
		}
		if number == 3 {
			lint = "failure"
		}
		scenario.Issues[number] = 1
		scenario.CIRuns[number] = []runtimeCIRun{{Name: "go-checks", Conclusion: goChecks}, {Name: "lint", Conclusion: lint}}
	}
	h, records := runResultsRuntime(t, scenario)

	var groups []mergebot.Group
	for _, day := range slices.Compact([]time.Time{h.day, time.Now().UTC().Truncate(24 * time.Hour)}) {
		recorded, err := records.DayGroups(t.Context(), runtimeRepo, day)
		if err != nil {
			t.Fatal(err)
		}
		groups = append(groups, recorded...)
	}
	forResults := func(left mergebot.LeftOut) bool {
		return left.Reason == mergebot.LeftOutIssueResultsNotPassed ||
			(left.Reason == mergebot.LeftOutFactNotRead && left.Fact == mergebot.LeftOutFactIssueResults)
	}
	leftOutTwo, leftOutThree := false, false
	var namedElsewhere, others []mergebot.LeftOut
	for _, g := range groups {
		for _, left := range g.LeftOut {
			switch {
			case left.Number == 2 && left.Reason == mergebot.LeftOutIssueResultsNotPassed:
				leftOutTwo = true
			case left.Number == 3 && left.Reason == mergebot.LeftOutIssueResultsNotPassed:
				leftOutThree = true
			case left.Number == 5 && forResults(left):
				namedElsewhere = append(namedElsewhere, left)
			}
			if left.Number != 2 && left.Number != 3 && forResults(left) {
				others = append(others, left)
			}
		}
	}
	report := h.cli("results", "--issue", "ACME-1")
	subjectLine := regexp.MustCompile(`^  - #([0-9]+)\b`)
	subjects := map[string][]int{}
	headings := map[string]int{}
	section := ""
	for line := range strings.Lines(report) {
		if strings.HasPrefix(line, "- ") {
			section = ""
			for _, id := range []string{"c1", "c2"} {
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
	slices.Sort(subjects["c1"])
	slices.Sort(subjects["c2"])
	cliMatches := headings["c1"] == 1 && headings["c2"] == 1 &&
		slices.Equal(subjects["c1"], []int{1, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}) &&
		slices.Equal(subjects["c2"], []int{2}) && !strings.Contains(report, "not yet due")
	t.Logf("%d steps after the first group: %d groups, #2 left out: %t, #3 left out: %t, #5 left out for its results: %v, others: %v",
		runtimeResultsSteps, len(groups), leftOutTwo, leftOutThree, namedElsewhere, others)
	const check = "c-results-snapshot"
	h.expect("failed-ci-left-out", check, nil, leftOutTwo, groups)
	h.expect("results-cli-applies-by-branch", check, []string{"named-check-everywhere"}, cliMatches, report)
	h.expect("named-check-gates-its-branch-alone", check, []string{"named-check-everywhere"}, len(namedElsewhere) == 0, namedElsewhere)
	h.expect("unnamed-check-gates-unnamed-branches", check, []string{"unnamed-check-nowhere"}, leftOutThree, groups)
	h.expect("no-other-left-out-for-results", check, nil, len(others) == 0, others)
}

// requireResultsRuntime skips a whole-process results proof under a control of another subtest than
// sub, and where no database is set outside CI, whose target starts one.
func requireResultsRuntime(t *testing.T, sub string) {
	t.Helper()
	if control := *mergeBotRuntimeControl; control != "" {
		c, ok := runtimeControls[control]
		if !ok {
			t.Fatalf("unknown control %q", control)
		}
		if c.Subtest != sub && (sub != "results-warm-record" || control != "results-watch-uncounted") {
			t.Skipf("control %s plants no fault in this test", control)
		}
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" { // CI's target starts the server: a skip there tests nothing
			t.Fatal(storetest.DatabaseURLEnv + " must be set for the whole-process results proof")
		}
		t.Skip(storetest.DatabaseURLEnv + " must be set for the whole-process results proof")
	}
}

// runResultsRuntime starts scenario in print mode and waits for the bot's first recorded group and
// runtimeResultsSteps steps of results reads after it, failing the test where Dispatch or the conflict
// worker exits first, and answers the runtime and its group records.
func runResultsRuntime(t *testing.T, scenario runtimeScenario) (*mergeBotRuntime, *mergebotstore.Store) {
	t.Helper()
	h := startMergeBotRuntime(t, "print", scenario)
	records := mergebotstore.New(h.database.Pool)
	testwait.Until(t, "the first group the bot records", func() (withOutput[string], bool) {
		group, found, err := records.LastGroup(t.Context(), runtimeRepo)
		return readWith(fmt.Sprintf("%+v %t %v", group, found, err), h.process.Output), err == nil && found
	})
	// The readings below are what Dispatch and the conflict worker did through those steps, so both
	// must run through all of them: a process that exits early leaves readings that say nothing of
	// the steps after.
	testwait.Until(t, fmt.Sprintf("the bot's %d steps of results reads after the first group, or an exit", runtimeResultsSteps), func() (withOutput[string], bool) {
		select {
		case <-h.process.Exited:
			return readWith("Dispatch exited", h.process.Output), true
		case <-h.worker.Exited:
			return readWith("the conflict worker exited", h.process.Output), true
		default:
		}
		steps := runtimeResultsStepsAfterFirstGroup(h.process.Output.String())
		return readWith(fmt.Sprintf("%d of %d steps", steps, runtimeResultsSteps), h.process.Output), steps >= runtimeResultsSteps
	})
	select {
	case <-h.process.Exited:
		t.Fatalf("Dispatch exited within %d steps of the first group; its output:\n%s", runtimeResultsSteps, h.process.Output.String())
	case <-h.worker.Exited:
		t.Fatalf("the conflict worker exited within %d steps of the first group; its output:\n%s", runtimeResultsSteps, h.worker.Output.String())
	default:
	}
	return h, records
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

// holdRuntimeLease takes the loop lease name (duty.Exclusive) on a connection of the test's own
// pool and holds it until the test ends, so the loop that takes it skips each pass meanwhile. A
// pass that holds it now is waited out: pg_try_advisory_lock answers false rather than queueing.
func holdRuntimeLease(h *mergeBotRuntime, name string) {
	t := h.t
	conn, err := h.database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take a connection for the %s lease: %v", name, err)
	}
	testwait.Until(t, "the "+name+" lease", func() (withOutput[bool], bool) {
		var held bool
		if err := conn.QueryRow(t.Context(), `select pg_try_advisory_lock($1, hashtext($2))`, blockIndexLeaseNamespace, name).Scan(&held); err != nil {
			t.Fatalf("take the %s lease: %v", name, err)
		}
		return readWith(held, h.process.Output), held
	})
	t.Cleanup(func() {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock($1, hashtext($2))`, blockIndexLeaseNamespace, name); err != nil {
			t.Errorf("give the %s lease back: %v", name, err)
		}
	})
}

// runtimeConsumerCreates is the test's own count of the consumers the CI bucket's stream is asked
// to create, read on a NATS connection of its own from the requests themselves: each create of a
// consumer is one request to $JS.API.CONSUMER.CREATE.<stream>, with the consumer's name and its one
// filter subject after it where the client names them, and the request carries the filter. A
// consumer-created advisory names no filter, so it cannot say whose head a consumer watches.
type runtimeConsumerCreates struct {
	conn     *natsgo.Conn
	subs     []*natsgo.Subscription
	byFilter map[string]int
}

// watchRuntimeConsumerCreates subscribes to every subject a create of a consumer of the CI bucket's
// stream is asked on, and holds the subscriptions until the test ends.
func watchRuntimeConsumerCreates(h *mergeBotRuntime) *runtimeConsumerCreates {
	t := h.t
	c := &runtimeConsumerCreates{conn: testnats.Connect(t, h.nats), byFilter: map[string]int{}}
	create := "$JS.API.CONSUMER.CREATE.KV_" + bus.CIStateBucket
	for _, subject := range []string{create, create + ".>"} {
		sub, err := c.conn.SubscribeSync(subject)
		if err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
		c.subs = append(c.subs, sub)
	}
	if err := c.conn.Flush(); err != nil {
		t.Fatalf("hold the subscriptions to the bucket's consumer creates: %v", err)
	}
	return c
}

// read answers how many consumers were asked with each filter subject, of every request the
// server routed before a round trip read makes now: the server sends each such request before the
// round trip's answer, so each is queued on its subscription once the answer is in.
func (c *runtimeConsumerCreates) read(t *testing.T) map[string]int {
	t.Helper()
	if err := c.conn.Flush(); err != nil {
		t.Fatalf("a round trip on the connection that counts the bucket's consumers: %v", err)
	}
	for _, sub := range c.subs {
		for {
			queued, _, err := sub.Pending()
			if err != nil {
				t.Fatalf("the consumer creates queued on %s: %v", sub.Subject, err)
			}
			if queued == 0 {
				break
			}
			msg, err := sub.NextMsg(time.Second)
			if err != nil {
				t.Fatalf("a queued consumer create on %s: %v", sub.Subject, err)
			}
			var request struct {
				Config struct {
					FilterSubject  string   `json:"filter_subject"`
					FilterSubjects []string `json:"filter_subjects"`
				} `json:"config"`
			}
			if err := json.Unmarshal(msg.Data, &request); err != nil {
				t.Fatalf("decode the consumer create %s on %s: %v", msg.Data, msg.Subject, err)
			}
			for _, filter := range append(request.Config.FilterSubjects, request.Config.FilterSubject) {
				if filter != "" {
					c.byFilter[filter]++
				}
			}
		}
	}
	return maps.Clone(c.byFilter)
}
