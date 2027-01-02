//go:build testhooks

package main

import (
	"context"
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

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	gateIssue         = 1
	gateBranchIssue   = 2
	gateLowerIssue    = 3
	gateOldNameIssue  = 4
	gateOtherAppIssue = 5
)

const (
	gateOtherApp       = 1
	gateCIApp          = 2
	gateGap            = 3
	gateOverflow       = 4
	gateNoRow          = 4
	gateBranchGap      = 5
	gateBranchOverflow = 6
	gateBranchNoRow    = 6
	gateOldName        = 11
	gateLaterAttempt   = 12
)

var gateLowerOf = map[int]int{gateGap: 7, gateOverflow: 8, gateBranchGap: 9, gateBranchOverflow: 10}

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
	gateOldNameBranchVerification = ":::check{#o1 when=\"before_merge\" negative_control=\"A head whose unit tests fail.\" ci_check=\"" + gateOldJob + "\" branches=\"feature-11\"}\n" +
		"The unit tests pass at the head.\n:::\n"
)

var gateBranchVerification = gateBranchCheck(gateBranchGap) + "\n" + gateBranchCheck(gateBranchOverflow)

const runtimeResultsVerification = ":::check{#c1 when=\"before_merge\" negative_control=\"A head whose lint fails.\" ci_check=\"lint\"}\n" +
	"The lint passes at the head.\n:::\n\n" +
	":::check{#c2 when=\"before_merge\" negative_control=\"A head whose build fails.\" ci_check=\"go-checks\" branches=\"feature-2\"}\n" +
	"The Go checks pass at the head.\n:::\n"

func gateBranchCheck(number int) string {
	return fmt.Sprintf(":::check{#b%d when=\"before_merge\" negative_control=\"A head of feature-%d whose Go checks fail.\" ci_check=\"go-checks\" branches=\"feature-%d\"}\n"+
		"The Go checks pass at the head of feature-%d.\n:::\n", number, number, number, number)
}

const (
	runtimeGateCountLine         = "dispatch: merge gate: read the listener's CI record at a head"
	runtimeListenerUndecidedLine = "dispatch: merge gate: the listener's CI record cannot decide a check"
)

const runtimeUndecidedLine = "dispatch: merge gate: Dispatch's CI record cannot decide a check"

const runtimeResultsSteps = 10

const runtimeQuietCounts = 100

func runtimeResultsStepsAfterFirstGroup(output, head string) int {
	_, after, found := strings.Cut(output, "dispatch: merge bot: recorded the group it would build")
	if !found {
		return 0
	}
	reads := 0
	for _, line := range linesSaying(after, runtimeGateCountLine) {
		if line["head"] == head {
			reads++
		}
	}
	return reads
}

// TestMergeBotResultsReadsRuntime runs Dispatch whole against a GitHub stand-in and reads the merge
// bot's last group and the merge gate's reads of Dispatch's CI record, from the listener's record
// (records) and from the CI event store (event), and checks that a warmed passing answer is judged
// again when its learned record changes (warm-record). A head whose before_merge check the CI record
// cannot decide (a gap, an overflowed record) is left out with its checks not read
// (mergebot.LeftOutFactNotRead, mergebot.LeftOutFactChecks) and holds no lower pull request it
// conflicts with; a run of another App and a failed earlier attempt leave their heads out as not
// passed. It fails where the gate passes another App's run or an earlier attempt, a gap holds lower
// work, Dispatch lists check runs at GitHub or reads the record more often than counted, or a
// changed record leaves the warmed answer unjudged.
func TestMergeBotResultsReadsRuntime(t *testing.T) {
	t.Parallel()
	t.Run("records", runtimeResultsReads)
	t.Run("warm-record", runtimeResultsWarmRecord)
	t.Run("event", runtimeResultsEventReads)
}

func runtimeResultsReads(t *testing.T) {
	t.Parallel()
	requireResultsRuntime(t, "results", "records")
	passed := func(name string) []runtimeCIRun { return []runtimeCIRun{{Name: name, Conclusion: "success"}} }
	noWorkflowRun := []runtimeCIRun{{Name: "go-checks", Conclusion: "success", NoWorkflowRun: true}}
	scenario := runtimeScenario{Name: "results-gate", Pulls: 12, CreateStaged: true,
		Issues: map[int]int{gateOtherApp: gateOtherAppIssue, gateCIApp: gateIssue, gateGap: gateIssue, gateOverflow: gateIssue, gateLaterAttempt: gateIssue,
			gateBranchGap: gateBranchIssue, gateBranchOverflow: gateBranchIssue, gateOldName: gateOldNameIssue},
		Verifications: map[int]string{gateIssue: gateVerification, gateBranchIssue: gateBranchVerification, gateOldNameIssue: gateOldNameBranchVerification,
			gateOtherAppIssue: gateBranchCheck(gateOtherApp)},
		CIRuns: map[int][]runtimeCIRun{
			gateOtherApp: {{Name: "go-checks", Conclusion: "success", App: runtimeOtherApp}},
			gateCIApp:    passed("go-checks"), gateGap: noWorkflowRun, gateOverflow: passed("go-checks"),
			gateBranchGap: noWorkflowRun, gateBranchOverflow: passed("go-checks"), gateOldName: passed(gateNewJob),
			gateLaterAttempt: {{Name: "go-checks", Conclusion: "failure", NoWorkflowRun: true}, {Name: "go-checks", Conclusion: "success", Rerun: true}},
		},
		Overflowed: []int{gateOverflow, gateBranchOverflow},
		SameFile:   map[int]int{},
	}
	for higher, lower := range gateLowerOf {
		scenario.Issues[lower], scenario.SameFile[lower] = gateLowerIssue, higher
	}
	var listings *runtimeHeadListings
	scenario.BeforePublish = func(h *mergeBotRuntime) {
		storeRuntimeCIChecksMap(h)
		runtimeSeedResultsFallbacks(h, gateGap, gateOverflow, gateBranchGap, gateBranchOverflow)
		holdRuntimeLease(h, fmt.Sprintf("check-states:ACME-%d", gateIssue))
		holdRuntimeLease(h, cireconcile.Lease)
		conn := testnats.Connect(t, h.nats)
		defer conn.Close()
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		reader, err := cirecord.OpenReader(t.Context(), conn, js)
		if err != nil {
			t.Fatal(err)
		}
		for _, number := range []int{gateGap, gateBranchGap} {
			state, held, err := reader.Head(t.Context(), runtimeOwner, runtimeName, strconv.Itoa(number), h.pulls[number-1].Head)
			if err != nil || !held || !state.RunsWhole || len(state.SuiteFacts) != 0 || state.VerifiedSettlementStands() {
				t.Fatalf("#%d's fixture is not a whole, unsettled record with no suite facts: held=%t state=%+v err=%v", number, held, state, err)
			}
		}
		listings = followRuntimeHeadListings(h)
	}
	h := startMergeBotRuntime(t, "print", scenario)
	decided := waitForRuntimeResultsGroups(h, gateGap, gateOverflow, gateBranchGap, gateBranchOverflow)

	head := func(number int) string { return h.pulls[number-1].Head }
	issueHeads := []string{head(gateCIApp), head(gateGap), head(gateOverflow), head(gateLaterAttempt)}
	branchHeads := []string{head(gateOtherApp), head(gateBranchGap), head(gateBranchOverflow), head(gateOldName)}
	listed, branchListed := h.listingsAt(issueHeads), h.listingsAt(branchHeads)
	gateLines := func(log string) []map[string]string {
		var lines []map[string]string
		for _, line := range linesSaying(log, runtimeGateCountLine) {
			if line["issue"] == fmt.Sprintf("ACME-%d", gateIssue) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	followed := map[int]string{}
	for _, issueHead := range issueHeads {
		followed[slices.IndexFunc(h.pulls, func(p runtimePull) bool { return p.Head == issueHead })+1] = issueHead
	}
	counted := map[string]runtimeHeadReads{}
	var crossed, short []string
	for count := 1; len(counted) < len(issueHeads) && len(short) == 0 && count <= runtimeQuietCounts; count++ {
		reads := listings.count(t, h.process.Output, gateLines, followed)
		for _, issueHead := range issueHeads {
			at := reads[issueHead]
			if _, done := counted[issueHead]; done || at.Crossed {
				continue
			}
			switch {
			case at.Requests == at.Listings:
				counted[issueHead] = at
			case at.Requests < at.Listings:
				short = append(short, fmt.Sprintf("count %d at %s: %+v", count, issueHead, at))
			default:
				crossed = append(crossed, fmt.Sprintf("count %d at %s: %+v", count, issueHead, at))
			}
		}
	}
	output := h.process.Output.String()

	var window cirecord.Summary
	windowErr := h.database.Pool.QueryRow(t.Context(), `select settlement from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3`,
		runtimeRepo, gateOtherApp, head(gateOtherApp)).Scan(&window)
	windowPassed := windowErr == nil && !slices.Contains(window.Failed.Checks, "go-checks") && !slices.Contains(window.Cancelled.Checks, "go-checks") &&
		slices.ContainsFunc(window.CheckRuns, func(run cirecord.CheckRunRef) bool {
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
	undecided := linesSaying(output, runtimeListenerUndecidedLine)
	unlogged := map[int]string{}
	for _, number := range []int{gateGap, gateOverflow, gateBranchGap, gateBranchOverflow} {
		fact, missing := "settlement not verified", []string{fmt.Sprintf("[%d]", suiteOf(number))}
		if number == gateOverflow || number == gateBranchOverflow {
			// The server's slice is nil here: slog's text writes it as [], and JSON as null.
			fact, missing = "record overflowed", []string{"[]", "null"}
		}
		if !slices.ContainsFunc(undecided, func(line map[string]string) bool {
			return line["level"] == "INFO" && line["head"] == head(number) && line["check_run"] == "go-checks" && line["fact"] == fact && slices.Contains(missing, line["missing_suites"])
		}) {
			unlogged[number] = fmt.Sprintf("no INFO line at %s with fact %q and missing_suites %s", head(number), fact, strings.Join(missing, " or "))
		}
	}
	attemptsLogged := slices.ContainsFunc(undecided, func(line map[string]string) bool {
		return line["level"] == "INFO" && line["head"] == head(gateLaterAttempt) && line["check_run"] == "go-checks" && line["fact"] == "earlier attempts not recorded"
	})

	counts := gateLines(output)
	var miscounted []map[string]string
	for _, line := range counts {
		keys := "1"
		if line["head"] == head(gateOverflow) {
			keys = "2"
		}
		if !slices.Contains(issueHeads, line["head"]) || line["ci_heads"] != strconv.Itoa(len(issueHeads)) || line["listings"] != "1" || line["gets"] != keys {
			miscounted = append(miscounted, line)
		}
	}
	var uncounted []string
	for _, issueHead := range issueHeads {
		if !slices.ContainsFunc(counts, func(line map[string]string) bool { return line["head"] == issueHead }) {
			uncounted = append(uncounted, issueHead)
		}
	}
	listingsHeld := len(counted) == len(issueHeads) && len(short) == 0
	for _, at := range counted {
		listingsHeld = listingsHeld && at.Requests > 0 && at.Requests == at.Listings && at.Requests == at.Reads
	}
	listingsSeen := any(counted)
	if len(counted) < len(issueHeads) || len(short) > 0 {
		listingsSeen = fmt.Sprintf("in %d counts, one equal to the listings came at %d of ACME-1's %d heads (%+v); counts below the listings %q; the last counts above them %q",
			runtimeQuietCounts, len(counted), len(issueHeads), counted, short, crossed[max(len(crossed)-8, 0):])
	}

	most := 0
	for _, line := range counts {
		if heads, err := strconv.Atoi(line["ci_heads"]); err == nil {
			most = max(most, heads)
		}
	}

	for _, g := range decided {
		t.Logf("the %s %+v", g.name, g.each(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12))
	}
	t.Logf("#%d's window checks %+v (%v); undecided lines %d, unlogged %v, #%d's earlier attempts not recorded logged %t; "+
		"ACME-1's gate count lines %d, miscounted %v, heads with none %v; key listings of ACME-1's heads on the bucket against their reads and logged listings %+v, "+
		"counts above the logged listings before one equalled them %d; "+
		"listings of ACME-1's heads %d, of the heads of the issues whose checks name branches %d; the most heads one gate read selected %d",
		gateOtherApp, window.CheckRuns, windowErr, len(undecided), unlogged, gateLaterAttempt, attemptsLogged,
		len(counts), miscounted, uncounted, listingsSeen, len(crossed), listed, branchListed, most)

	const check = "c-gate-surface"
	h.expect("window-lists-other-app-pass", check, nil, windowPassed, fmt.Sprintf("%+v (%v)", window, windowErr))
	h.expect("no-check-run-listing", check, []string{"results-lists-github"}, listed == 0 && branchListed == 0,
		fmt.Sprintf("%d listings of ACME-1's heads, %d of the heads of the issues whose checks name branches", listed, branchListed))
	for _, g := range decided {
		h.expect(g.assertion("other-app-not-passing"), check, []string{"results-any-app"}, g.notPassing(gateOtherApp), g.each(gateOtherApp))
		h.expect(g.assertion("ci-app-passes"), check, []string{g.fault("")}, g.free(gateCIApp), g.each(gateCIApp))
		h.expect(g.assertion("old-name-passes-through-map"), check, []string{"results-no-map"}, g.free(gateOldName), g.each(gateOldName))
		h.expect(g.assertion("lower-conflicting-free"), check, []string{"results-gap-read-failed-at-head"},
			g.free(gateLowerOf[gateGap]) && g.free(gateLowerOf[gateOverflow]), g.each(gateLowerOf[gateGap], gateLowerOf[gateOverflow]))
		h.expect(g.assertion("gap-and-overflow-checks-not-read"), check, nil, g.checksNotRead(gateGap) && g.checksNotRead(gateOverflow), g.each(gateGap, gateOverflow))
		h.expect(g.assertion("branch-lower-conflicting-free"), check, []string{"results-gap-read-failed-at-head"},
			g.free(gateLowerOf[gateBranchGap]) && g.free(gateLowerOf[gateBranchOverflow]), g.each(gateLowerOf[gateBranchGap], gateLowerOf[gateBranchOverflow]))
		h.expect(g.assertion("branch-gap-and-overflow-checks-not-read"), check, nil, g.checksNotRead(gateBranchGap) && g.checksNotRead(gateBranchOverflow),
			g.each(gateBranchGap, gateBranchOverflow))
		h.expect(g.assertion("earlier-attempts-not-passing"), check, nil, g.notPassing(gateLaterAttempt), g.each(gateLaterAttempt))
	}
	h.expect("undecided-logged", check, []string{"results-no-undecided-line"}, len(unlogged) == 0, unlogged)
	h.expect("earlier-attempts-logged", check, []string{"results-no-attempts-line"}, attemptsLogged,
		fmt.Sprintf("no INFO line at %s with fact %q", head(gateLaterAttempt), "earlier attempts not recorded"))
	h.expect("record-reads-counted", check, []string{"results-record-twice"}, len(counts) > 0 && len(miscounted) == 0 && len(uncounted) == 0,
		fmt.Sprintf("miscounted %v; heads with no line %v", miscounted, uncounted))
	h.expect("record-listings-on-nats", check, []string{"results-record-twice", "results-listing-uncounted"}, listingsHeld, listingsSeen)
	h.expect("heads-not-listed-logged", check, nil, most >= len(issueHeads), fmt.Sprintf("the most heads one gate read selected: %d", most))
	runtimeCheckResultsFallbacks(h, gateGap, gateOverflow, gateBranchGap, gateBranchOverflow)
}

func runtimeResultsWarmRecord(t *testing.T) {
	t.Parallel()
	requireResultsRuntime(t, "results", "warm-record")
	const check = "c-gate-surface"
	var listings *runtimeHeadListings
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
			listings = followRuntimeHeadListings(h)
		},
	}
	h := startMergeBotRuntime(t, "print", scenario)
	records := mergebotstore.New(h.database.Pool)
	head, lower := h.pulls[0].Head, h.pulls[1].Head
	const planMessage = "dispatch: merge window: computed the check-run plan"
	const passMessage = "dispatch: merge window pass"
	lowerPlan := logLine(planMessage, "head", lower)
	windowLeaseFinished := logLine("dispatch duty: leased pass ran", "lease", "merge-window")
	planAt := func(output, head string) map[string]string {
		var last map[string]string
		for _, line := range linesSaying(output, planMessage) {
			if line["head"] == head {
				last = line
			}
		}
		return last
	}
	var before int64
	var warmedOutput string
	testwait.Until(t, "the window pass that holds #2 by #1 and #3 to finish and its judgement to be recorded", func() (withOutput[string], bool) {
		h.alive()
		warmedOutput = h.process.Output.String()
		plan := planAt(warmedOutput, lower)
		planLine, passLine, leaseLine := -1, -1, -1
		var drawn int64
		for i, line := range h.process.linesOf(warmedOutput) {
			switch {
			case lowerPlan.holds(line):
				planLine = i
			case line.Message == passMessage:
				passLine = i
				value, _ := line.Field("judgement")
				judgement, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					t.Fatalf("a window pass line names no judgement: %s", line.Raw)
				}
				drawn = max(drawn, judgement)
			case windowLeaseFinished.holds(line):
				leaseLine = i
			}
		}
		finished := planLine >= 0 && planLine < passLine && passLine < leaseLine
		var err error
		before, err = records.LatestJudgement(t.Context(), runtimeRepo)
		var completed bool
		if err == nil {
			err = h.database.Pool.QueryRow(t.Context(), `select completed <> '' from merge_window_passes where repo=$1`, runtimeRepo).Scan(&completed)
		}
		return readWith(fmt.Sprintf("judgement=%d want at least %d completed=%t lease finished=%t plan=%v error=%v", before, drawn, completed, finished, plan, err), h.process.Output),
			err == nil && completed && finished && drawn > 0 && before >= drawn && plan["conclusion"] == "failure" && plan["title"] == "Held by #1, #3"
	})
	h.assert("warm-record-starts-held", check, nil, before > 0, fmt.Sprintf("judgement=%d lower=%v", before, planAt(warmedOutput, lower)))

	windowPasses := func(output string) int {
		count := 0
		for _, line := range h.process.linesOf(output) {
			if windowLeaseFinished.holds(line) {
				count++
			}
		}
		return count
	}
	passLines := func() []map[string]string {
		return linesSaying(h.process.Output.String(), passMessage)
	}
	botRecordsPasses := func(what string, lines int) int64 {
		t.Helper()
		var drawn int64
		for _, line := range passLines()[:lines] {
			judgement, err := strconv.ParseInt(line["judgement"], 10, 64)
			if err != nil {
				t.Fatalf("a window pass line names no judgement: %v", line)
			}
			drawn = max(drawn, judgement)
		}
		var marker int64
		testwait.Until(t, "the bot to record the judgement of "+what, func() (withOutput[string], bool) {
			h.alive()
			var err error
			marker, err = records.LatestJudgement(t.Context(), runtimeRepo)
			return readWith(fmt.Sprintf("marker=%d want at least %d error=%v", marker, drawn, err), h.process.Output), err == nil && marker >= drawn
		})
		return marker
	}
	endedSinceHeld := func(output string) (ended int, open bool) {
		held := false
		for _, line := range dispatchlog.ServerLines(output) {
			field := func(name string) string {
				value, _ := line.Field(name)
				return value
			}
			switch line.Message {
			case "dispatch: merge window: computed the check-run plan":
				held = held || field("head") == lower && field("title") == "Held by #1, #3"
			case "dispatch: merge window pass":
				open = true
			case "dispatch duty: leased pass ran":
				if field("lease") == "merge-window" {
					open = false
					if held {
						ended++
					}
				}
			}
		}
		return ended, open
	}
	h.wakeWindow()
	testwait.Until(t, "the first whole window pass after the one that learned the records", func() (withOutput[string], bool) {
		h.alive()
		ended, open := endedSinceHeld(h.process.Output.String())
		var completed bool
		err := h.database.Pool.QueryRow(t.Context(), `select completed <> '' from merge_window_passes where repo=$1`, runtimeRepo).Scan(&completed)
		return readWith(fmt.Sprintf("passes ended=%d judging pass open=%t completed=%t error=%v", ended, open, completed, err), h.process.Output),
			err == nil && ended >= 2 && !open && completed
	})
	judged := len(passLines())
	before = botRecordsPasses("the pass that read the learned records", judged)
	passes := windowPasses(h.process.Output.String())
	h.wakeWindow()
	testwait.Until(t, "a quiet window pass to reuse the warmed answer", func() (withOutput[string], bool) {
		h.alive()
		count := windowPasses(h.process.Output.String())
		return readWith(fmt.Sprintf("passes=%d", count), h.process.Output), count > passes
	})
	quietLines := len(passLines())
	stable := botRecordsPasses("the quiet pass", quietLines)
	quiet := quietLines - judged
	h.assert("warm-record-quiet-answer", check, nil, stable == before && quiet == 0,
		fmt.Sprintf("judgement before=%d after a quiet pass=%d; judging passes during it=%d", before, stable, quiet))

	output := h.process.Output.String()
	readStart := len(output)
	written := h.failRecordedRun(3, "go-checks")
	h.t.Logf("warm-record-write: folded_pr=3 head=%s judgement_before=%d run=%d", head, before, written.CheckRunID)
	h.wakeWindow()
	runtimeWrite(t, h.trace+"/warm-record-write.json", runtimeJSON(t, map[string]any{
		"record": cirecord.RevisionKey(runtimeOwner, runtimeName, "3", head), "observation": written, "judgement_before": before,
	}))
	steps := runtimeResultsStepsAfterFirstGroup(output, head)
	var after int64
	var changed bool
	lastWake := steps
	testwait.Until(t, "a changed window judgement after the folded record write, or ten gate reads at #1's head", func() (withOutput[string], bool) {
		h.alive()
		var err error
		after, err = records.LatestJudgement(t.Context(), runtimeRepo)
		output := h.process.Output.String()
		plan := planAt(output[readStart:], lower)
		changed = err == nil && after > before && plan["conclusion"] == "failure" && plan["title"] == "Held by #1"
		if readSteps := runtimeResultsStepsAfterFirstGroup(output, head); !changed && readSteps > lastWake {
			lastWake = readSteps
			h.wakeWindow()
		}
		return readWith(fmt.Sprintf("judgement=%d want greater than %d lower=%v error=%v", after, before, plan, err), h.process.Output),
			changed || runtimeResultsStepsAfterFirstGroup(output, head) >= steps+runtimeResultsSteps
	})
	h.expect("warm-record-rejudges-and-releases-rank", check, []string{"results-warm-record-no-digest"}, changed,
		fmt.Sprintf("judgement %d -> %d; lower=%v", before, after, planAt(h.process.Output.String(), lower)))

	heads := map[int]string{1: head, 2: lower, 3: head}
	gateCounts := func(output string) []map[string]string { return linesSaying(output, runtimeGateCountLine) }
	var requests, logged map[string]int
	var crossed bool
	for range runtimeQuietCounts {
		requests, logged, crossed = map[string]int{}, map[string]int{}, false
		for at, reads := range listings.count(t, h.process.Output, gateCounts, heads) {
			crossed = crossed || reads.Crossed
			if reads.Requests > 0 {
				requests[at] = reads.Requests
			}
			if reads.Reads > 0 {
				logged[at] = reads.Listings
			}
		}
		if !crossed && maps.Equal(requests, logged) {
			break
		}
	}
	h.expect("warm-record-no-extra-head-listings", check, []string{"results-listing-uncounted"}, !crossed && len(logged) > 0 && maps.Equal(requests, logged),
		fmt.Sprintf("requests=%v logged_listings=%v crossed=%t", requests, logged, crossed))
	runtimeWrite(t, h.trace+"/warm-record-answer.json", runtimeJSON(t, map[string]any{
		"judgement_before": before, "judgement_after": after, "lower_plan": planAt(h.process.Output.String(), lower),
		"requests": requests, "logged_listings": logged,
	}))
}

func runtimeResultsEventReads(t *testing.T) {
	t.Parallel()
	requireResultsRuntime(t, "results", "event")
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
		runtimeSeedResultsFallbacks(h, gateGap, gateBranchGap)
	}
	h := startMergeBotRuntime(t, "print", scenario)
	decided := waitForRuntimeResultsGroups(h, gateGap, gateBranchGap)
	head := func(number int) string { return h.pulls[number-1].Head }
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

	var gateHeads []string
	for _, number := range slices.Sorted(maps.Keys(scenario.Issues)) {
		if _, proved := scenario.Verifications[scenario.Issues[number]]; proved {
			gateHeads = append(gateHeads, head(number))
		}
	}
	listed := h.listingsAt(gateHeads)
	output := h.process.Output.String()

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
	undecided := linesSaying(output, runtimeUndecidedLine)
	unlogged := map[int]string{}
	for _, number := range []int{gateGap, gateBranchGap} {
		gap := fmt.Sprintf("the record holds no workflow run of check suite %d, a GitHub Actions suite", suiteOf(number))
		if !slices.ContainsFunc(undecided, func(line map[string]string) bool {
			return line["level"] == "INFO" && line["head"] == head(number) && line["check_run"] == "go-checks" && line["fact"] == "a gap of the record" && strings.Contains(line["detail"], gap)
		}) {
			unlogged[number] = fmt.Sprintf("no INFO line at %s with fact %q and a detail naming %q", head(number), "a gap of the record", gap)
		}
	}
	attemptsLogged := slices.ContainsFunc(undecided, func(line map[string]string) bool {
		return line["level"] == "INFO" && line["head"] == head(gateLaterAttempt) && line["check_run"] == "go-checks" && line["fact"] == "earlier attempts not recorded"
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
	type noRowWindow struct {
		cause string
		err   error
	}
	noRowWindows := map[int]noRowWindow{}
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
		noRowWindows[probe.number] = noRowWindow{cause, err}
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
	noRowInWindow := func(g runtimeJudged) map[int]string {
		unadmitted := map[int]string{}
		for number, facts := range noRowWindows {
			judgment := g.of(number)
			if facts.err != nil || !strings.Contains(facts.cause, "no CI record of the head") ||
				(judgment != runtimeNotAdmitted && judgment != string(mergebot.LeftOutNotJudged) && judgment != string(mergebot.LeftOutFactNotRead)+" "+mergebot.LeftOutFactChecks) {
				unadmitted[number] = fmt.Sprintf("window: %q (%v); bot: %s", facts.cause, facts.err, judgment)
			}
		}
		return unadmitted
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

	for _, g := range decided {
		t.Logf("the %s %+v", g.name, g.each(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12))
	}
	t.Logf("#%d's window checks %+v (%v); undecided lines %d, unlogged %v, #%d's earlier attempts not recorded logged %t; "+
		"listings of the gate's %d heads before dispatch results ran %d, of ACME-2's heads after it %d; each check at its pull requests in dispatch results %t",
		gateOtherApp, window.AppRuns, windowErr, len(undecided), unlogged, gateLaterAttempt, attemptsLogged, len(gateHeads), listed, branchListed, applied)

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
	h.assert("no-check-run-listing", check, []string{"results-lists-github-event"}, listed == 0,
		fmt.Sprintf("%d listings of the %d heads whose issues hold checks CI proves, before dispatch results ran", listed, len(gateHeads)))
	h.assert("no-ordinary-read-listing", check, []string{"results-ordinary-lists-github"}, branchListed == 0,
		fmt.Sprintf("%d listings of ACME-2's heads through dispatch results", branchListed))
	for _, g := range decided {
		h.assert(g.assertion("other-app-not-passing"), check, []string{"results-any-app-event", "unnamed-check-nowhere"}, g.notPassing(gateOtherApp), g.each(gateOtherApp))
		h.assert(g.assertion("ci-app-passes"), check, []string{g.fault("-event")}, g.free(gateCIApp), g.each(gateCIApp))
		h.assert(g.assertion("old-name-passes-through-map"), check, []string{"results-no-map-event"}, g.free(gateOldName), g.each(gateOldName))
		h.assert(g.assertion("lower-conflicting-free"), check, []string{"results-gap-read-failed-at-head-event"}, g.free(gateLowerOf[gateGap]), g.each(gateLowerOf[gateGap]))
		h.assert(g.assertion("gap-checks-not-read"), check, nil, g.checksNotRead(gateGap), g.each(gateGap))
		h.assert(g.assertion("branch-lower-conflicting-free"), check, []string{"results-gap-read-failed"},
			g.free(gateLowerOf[gateBranchGap]), g.each(gateLowerOf[gateBranchGap]))
		h.assert(g.assertion("branch-gap-checks-not-read"), check, nil, g.checksNotRead(gateBranchGap), g.each(gateBranchGap))
		unadmitted := noRowInWindow(g)
		h.assert(g.assertion("no-row-not-admitted"), check, nil, len(unadmitted) == 0, unadmitted)
		h.assert(g.assertion("earlier-attempts-not-passing"), check, nil, g.notPassing(gateLaterAttempt), g.each(gateLaterAttempt))
	}
	h.assert("no-row-cli-unread", check, []string{"results-no-row-absent"}, noRowRead, noRowResults)
	h.assert("no-row-cli-no-fallback", check, []string{"results-ordinary-lists-github"},
		slices.Equal(greenAtGitHub, []int{gateNoRow, gateBranchNoRow}) && noRowListed == 0,
		fmt.Sprintf("green GitHub heads %v; check-run listings %d", greenAtGitHub, noRowListed))
	h.assert("undecided-logged", check, []string{"results-no-undecided-line-event"}, len(unlogged) == 0, unlogged)
	h.assert("earlier-attempts-logged", check, []string{"results-no-attempts-line-event"}, attemptsLogged,
		fmt.Sprintf("no INFO line at %s with fact %q", head(gateLaterAttempt), "earlier attempts not recorded"))
	runtimeCheckResultsFallbacks(h, gateGap, gateBranchGap)
}

func runtimeSeedResultsFallbacks(h *mergeBotRuntime, numbers ...int) {
	t := h.t
	t.Helper()
	for _, number := range numbers {
		issue, _ := h.issueOf(number)
		key := fmt.Sprintf("ACME-%d", issue)
		var documents []struct{ ID, Name string }
		body := h.process.call(t, "GET", "/api/v1/issues/"+key+"/artifacts", "", 200)
		if err := json.Unmarshal(body, &documents); err != nil {
			t.Fatalf("read %s's uploaded verification document: %v", key, err)
		}
		var artifact string
		for _, document := range documents {
			if document.Name == "verification.md" {
				if artifact != "" {
					t.Fatalf("%s has more than one verification.md", key)
				}
				artifact = document.ID
			}
		}
		blocks := []string{"c1"}
		if issue == gateBranchIssue {
			blocks = []string{fmt.Sprintf("b%d", gateBranchGap), fmt.Sprintf("b%d", gateBranchOverflow)}
		}
		for _, block := range blocks {
			negativeControl := "A head whose Go checks fail."
			if issue == gateBranchIssue {
				negativeControl = fmt.Sprintf("A head of feature-%s whose Go checks fail.", strings.TrimPrefix(block, "b"))
			}
			if tag, err := h.database.Pool.Exec(t.Context(), `
				insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
					check_sha256, role, commit_sha, commit_repo, verdict, failed, actor, ci_absent, run, observed, negative_control)
				select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, $3, 'pass', 0,
					'{"kind":"user","id":"alice"}'::jsonb, true, 'fixture absent-job test',
					'The fixture pass precedes the missing listener facts.', $6
				from document_blocks where artifact_id = $4::uuid and block_id = $5`,
				key, h.pulls[number-1].Head, runtimeRepo, artifact, block, negativeControl); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("seed %s/%s's fallback at #%d: %d rows, %v", key, block, number, tag.RowsAffected(), err)
			}
		}
	}
}

func runtimeCheckResultsFallbacks(h *mergeBotRuntime, numbers ...int) {
	t := h.t
	t.Helper()
	for _, number := range numbers {
		issue, _ := h.issueOf(number)
		negativeControl := "A head whose Go checks fail."
		block := "c1"
		if issue == gateBranchIssue {
			block = fmt.Sprintf("b%d", number)
			negativeControl = fmt.Sprintf("A head of feature-%d whose Go checks fail.", number)
		}
		head := h.pulls[number-1].Head
		report := h.cli("results", "--issue", fmt.Sprintf("ACME-%d", issue), "--at", head, "--json")
		var result struct {
			Checks []displaymodel.CheckBlock `json:"checks"`
		}
		if err := json.Unmarshal([]byte(report), &result); err != nil {
			t.Fatalf("decode #%d's fallback: %v\n%s", number, err, report)
		}
		held := false
		for _, check := range result.Checks {
			if check.BlockID != block || check.CI == nil || check.CI.State != model.CIStateUnread {
				continue
			}
			held = slices.ContainsFunc(check.Results, func(row displaymodel.CheckResult) bool {
				return row.CommitSHA == head && row.CheckVersion == check.Version && row.CheckSHA256 == check.SHA256 &&
					row.Role == "tester" && row.NotCounted == check.CI.Detail && row.Run == "fixture absent-job test" &&
					row.Observed == "The fixture pass precedes the missing listener facts." &&
					row.NegativeControl == negativeControl
			})
		}
		h.expect(fmt.Sprintf("matching-fallback-held-%d", number), "c-gate-surface", nil, held, report)
	}
}

func TestMergeBotResultsApplyEachCheckToItsBranchRuntime(t *testing.T) {
	t.Parallel()
	requireResultsRuntime(t, "results-branches", "")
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
	h := startMergeBotRuntime(t, "print", scenario)
	decided := waitForRuntimeResultsGroups(h)
	groups, err := runtimeGroups(testwait.Context(t), h)
	if err != nil {
		t.Fatal(err)
	}
	forResults := func(left mergebot.LeftOut) bool {
		return left.Reason == mergebot.LeftOutIssueResultsNotPassed ||
			(left.Reason == mergebot.LeftOutFactNotRead && left.Fact == mergebot.LeftOutFactIssueResults)
	}
	var namedElsewhere, others []mergebot.LeftOut
	for _, g := range groups {
		for _, left := range g.LeftOut {
			if left.Number == 5 && forResults(left) {
				namedElsewhere = append(namedElsewhere, left)
			}
			if left.Number != 2 && left.Number != 3 && forResults(left) {
				others = append(others, left)
			}
		}
	}
	report := h.cli("results", "--issue", "ACME-1")
	subjects, headings := runtimeResultsSubjects(t, report, []string{"c1", "c2"})
	cliMatches := headings["c1"] == 1 && headings["c2"] == 1 &&
		slices.Equal(subjects["c1"], []int{1, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}) &&
		slices.Equal(subjects["c2"], []int{2}) && !strings.Contains(report, "not yet due")
	notFree := func(g runtimeJudged) map[int]string {
		held := map[int]string{}
		for _, number := range []int{1, 4, 5, 6, 7, 8, 9, 10, 11, 12} {
			if !g.free(number) {
				held[number] = g.of(number)
			}
		}
		return held
	}
	t.Logf("%d groups, #5 left out for its results: %v, others: %v", len(groups), namedElsewhere, others)
	const check = "c-results-snapshot"
	h.expect("results-cli-applies-by-branch", check, []string{"named-check-everywhere"}, cliMatches, report)
	h.expect("named-check-gates-its-branch-alone", check, []string{"named-check-everywhere"}, len(namedElsewhere) == 0, namedElsewhere)
	h.expect("no-other-left-out-for-results", check, []string{"first-group-results-failing-branches", "later-group-results-failing-branches"}, len(others) == 0, others)
	for _, g := range decided {
		held := notFree(g)
		t.Logf("in the %s, #2 left out for its results: %t, #3: %t, #1 and #4 to #12 neither members nor left out for its size: %v",
			g.name, g.notPassing(2), g.notPassing(3), held)
		h.expect(g.assertion("failed-ci-left-out"), check, nil, g.notPassing(2), g.group)
		h.expect(g.assertion("unnamed-check-gates-unnamed-branches"), check, []string{"unnamed-check-nowhere"}, g.notPassing(3), g.group)
		h.expect(g.assertion("passing-pulls-free"), check, []string{"named-check-everywhere", "passing-pull-left-out", g.fault("-branches")}, len(held) == 0, held)
	}
}

func requireResultsRuntime(t *testing.T, subtest, scenario string) {
	t.Helper()
	if !runtimeSelect(t, subtest, scenario) {
		t.Skipf("control %s plants no fault in this test", *mergeBotRuntimeControl)
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(storetest.DatabaseURLEnv + " must be set for the whole-process results proof")
		}
		t.Skip(storetest.DatabaseURLEnv + " must be set for the whole-process results proof")
	}
}

const runtimeNotAdmitted = "not in the window's admission list"

type runtimeJudged struct {
	name  string
	group mergebot.Group
}

func (g runtimeJudged) assertion(name string) string { return g.name + "-" + name }

func (g runtimeJudged) fault(suffix string) string { return g.name + "-results-failing" + suffix }

func (g runtimeJudged) of(number int) string {
	if slices.ContainsFunc(g.group.Members, func(m mergebot.Member) bool { return m.Number == number }) {
		return "member"
	}
	for _, left := range g.group.LeftOut {
		if left.Number == number {
			return strings.Join(strings.Fields(fmt.Sprintf("%s %s %s", left.Reason, left.Fact, left.Check)), " ")
		}
	}
	return runtimeNotAdmitted
}

func (g runtimeJudged) free(number int) bool {
	judged := g.of(number)
	return judged == "member" || judged == string(mergebot.LeftOutBeyondSize)
}

func (g runtimeJudged) notPassing(number int) bool {
	return g.of(number) == string(mergebot.LeftOutIssueResultsNotPassed)
}

func (g runtimeJudged) checksNotRead(number int) bool {
	return g.of(number) == string(mergebot.LeftOutFactNotRead)+" "+mergebot.LeftOutFactChecks
}

func (g runtimeJudged) each(numbers ...int) map[int]string {
	judged := map[int]string{}
	for _, number := range numbers {
		judged[number] = g.of(number)
	}
	return judged
}

func runtimeGroups(ctx context.Context, h *mergeBotRuntime) ([]mergebot.Group, error) {
	records := mergebotstore.New(h.database.Pool)
	var groups []mergebot.Group
	for _, day := range slices.Compact([]time.Time{h.day, time.Now().UTC().Truncate(24 * time.Hour)}) {
		recorded, err := records.DayGroups(ctx, runtimeRepo, day)
		if err != nil {
			return nil, err
		}
		groups = append(groups, recorded...)
	}
	return groups, nil
}

func waitForRuntimeResultsGroups(h *mergeBotRuntime, undecided ...int) []runtimeJudged {
	t := h.t
	t.Helper()
	records, reading := mergebotstore.New(h.database.Pool), testwait.ReadingContext(t)
	want := map[int]string{}
	for _, pull := range h.pulls {
		if !slices.Contains(h.scenario.NoRecordRow, pull.Number) && !slices.Contains(h.scenario.NoRecordRow, h.scenario.SameFile[pull.Number]) {
			want[pull.Number] = pull.Head
		}
	}
	var first mergebot.Group
	testwait.Until(t, "the bot to record a group that decides each expected head", func() (withOutput[string], bool) {
		h.alive()
		groups, err := runtimeGroups(reading, h)
		at := slices.IndexFunc(groups, func(g mergebot.Group) bool { return runtimeGroupDecides(h, g, want, undecided) })
		var last mergebot.Group
		if len(groups) > 0 {
			last = groups[len(groups)-1]
		}
		if at >= 0 {
			first = groups[at]
		}
		complete := err == nil && at >= 0 &&
			h.process.loggedLine(logLine("dispatch: merge bot: recorded the group it would build", "group", first.ID.String()))
		return readWith(fmt.Sprintf("%d groups, the first that decides each expected head at %d, the last %+v, error %v, expected heads %v", len(groups), at, last, err, want), h.process.Output), complete
	})
	h.nextRecord()
	later, found, err := records.LastGroup(testwait.Context(t), runtimeRepo)
	if err != nil || !found || !runtimeGroupDecides(h, later, want, undecided) {
		t.Fatalf("the bot's last group after its next record does not decide each expected head %v on base %s: group %+v, found %t, error %v", want, h.base, later, found, err)
	}
	return []runtimeJudged{{"first-group", first}, {"later-group", later}}
}

func runtimeGroupDecides(h *mergeBotRuntime, group mergebot.Group, want map[int]string, undecided []int) bool {
	decided, unread := map[int]string{}, map[int]bool{}
	for _, member := range group.Members {
		decided[member.Number] = member.Head
	}
	for _, left := range group.LeftOut {
		if runtimeDecided(left) || left.Reason == mergebot.LeftOutFactNotRead && left.Fact == mergebot.LeftOutFactChecks && slices.Contains(undecided, left.Number) {
			decided[left.Number] = left.Head
		}
		unread[left.Number] = runtimeUnreadOnPurpose(left)
	}
	complete := group.BaseSHA == h.base
	for number, head := range want {
		complete = complete && (decided[number] == head || unread[h.scenario.SameFile[number]])
	}
	return complete
}

func runtimeDecided(left mergebot.LeftOut) bool {
	switch left.Reason {
	case mergebot.LeftOutNotJudged:
		return false
	case mergebot.LeftOutFactNotRead:
		return runtimeUnreadOnPurpose(left)
	}
	return true
}

func runtimeUnreadOnPurpose(left mergebot.LeftOut) bool {
	switch *mergeBotRuntimeControl {
	case "results-gap-read-failed-at-head", "results-gap-read-failed-at-head-event", "results-gap-read-failed":
		return left.Reason == mergebot.LeftOutFactNotRead && left.Fact == mergebot.LeftOutFactIssueResults
	}
	return false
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

func holdRuntimeLease(h *mergeBotRuntime, name string) {
	t := h.t
	conn, err := h.database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take a connection for the %s lease: %v", name, err)
	}
	testwait.Until(t, "the "+name+" lease", func() (withOutput[bool], bool) {
		var held bool
		if err := conn.QueryRow(t.Context(), `select pg_try_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, name).Scan(&held); err != nil {
			t.Fatalf("take the %s lease: %v", name, err)
		}
		return readWith(held, h.process.Output), held
	})
	t.Cleanup(func() {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock($1, hashtext($2))`, advisorystore.LeaseNamespace, name); err != nil {
			t.Errorf("give the %s lease back: %v", name, err)
		}
	})
}

type runtimeHeadListings struct {
	conn     *natsgo.Conn
	sub      *natsgo.Subscription
	byFilter map[string]int
}

func followRuntimeHeadListings(h *mergeBotRuntime) *runtimeHeadListings {
	t := h.t
	l := &runtimeHeadListings{conn: testnats.Connect(t, h.nats), byFilter: map[string]int{}}
	subject := "$JS.API.STREAM.INFO.KV_" + cievidence.BucketName
	var err error
	if l.sub, err = l.conn.SubscribeSync(subject); err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	if err := l.conn.Flush(); err != nil {
		t.Fatalf("hold the subscription to the bucket's key listings: %v", err)
	}
	return l
}

func (l *runtimeHeadListings) read(t *testing.T) map[string]int {
	t.Helper()
	if err := l.conn.Flush(); err != nil {
		t.Fatalf("a round trip on the connection that counts the bucket's key listings: %v", err)
	}
	for {
		queued, _, err := l.sub.Pending()
		if err != nil {
			t.Fatalf("the requests queued on %s: %v", l.sub.Subject, err)
		}
		if queued == 0 {
			break
		}
		msg, err := l.sub.NextMsg(time.Second)
		if err != nil {
			t.Fatalf("a queued request on %s: %v", l.sub.Subject, err)
		}
		if len(msg.Data) == 0 {
			continue
		}
		var request struct {
			SubjectsFilter string `json:"subjects_filter"`
		}
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			t.Fatalf("decode the request %s on %s: %v", msg.Data, msg.Subject, err)
		}
		if request.SubjectsFilter != "" {
			l.byFilter[request.SubjectsFilter]++
		}
	}
	return maps.Clone(l.byFilter)
}

type runtimeHeadReads struct {
	Requests, Reads, Listings int
	Crossed                   bool
}

func (l *runtimeHeadListings) count(t *testing.T, output fmt.Stringer, lines func(string) []map[string]string, heads map[int]string) map[string]runtimeHeadReads {
	t.Helper()
	logged := func() map[string]runtimeHeadReads {
		at := map[string]runtimeHeadReads{}
		for _, line := range lines(output.String()) {
			listings, err := strconv.Atoi(line["listings"])
			if err != nil {
				t.Fatalf("gate listing count: %v", line)
			}
			r := at[line["head"]]
			r.Reads, r.Listings = r.Reads+1, r.Listings+listings
			at[line["head"]] = r
		}
		return at
	}
	before := logged()
	requested := l.read(t)
	after := logged()
	counted := map[string]runtimeHeadReads{}
	for number, head := range heads {
		r := after[head]
		r.Requests = counted[head].Requests + requested[fmt.Sprintf("$KV.%s.*.*.pr%d.%s", cievidence.BucketName, number, head)]
		r.Crossed = before[head] != after[head]
		counted[head] = r
	}
	return counted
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

func linesSaying(output, msg string) []map[string]string {
	var lines []map[string]string
	for _, line := range dispatchlog.ServerLines(output) {
		if line.Message != msg {
			continue
		}
		fields := map[string]string{"level": line.Level}
		for name, value := range line.Attrs {
			switch value := value.(type) {
			case map[string]any:
				for key := range value {
					fields[name+"."+key], _ = dispatchlog.Line{Attrs: value}.Field(key)
				}
			case []any:
				items := make([]string, len(value))
				for i, item := range value {
					items[i], _ = dispatchlog.Line{Attrs: map[string]any{"item": item}}.Field("item")
				}
				fields[name] = "[" + strings.Join(items, " ") + "]"
			default:
				fields[name], _ = line.Field(name)
			}
		}
		lines = append(lines, fields)
	}
	return lines
}
