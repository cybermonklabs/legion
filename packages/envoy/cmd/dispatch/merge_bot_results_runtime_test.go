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
	for _, line := range groupCancelLines(after, runtimeGateCountLine) {
		if line["head"] == head {
			reads++
		}
	}
	return reads
}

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
		reader, err := cirecord.OpenReader(conn, js)
		if err != nil {
			t.Fatal(err)
		}
		for _, number := range []int{gateGap, gateBranchGap} {
			state, held, err := reader.Head(t.Context(), runtimeOwner, runtimeName, strconv.Itoa(number), h.pulls[number-1].Head)
			if err != nil || !held || !state.RunsWhole || len(state.SuiteFacts) != 0 ||
				state.SettledHash != "" && state.SettledHash == state.Hash() {
				t.Fatalf("#%d's fixture is not a whole, unsettled record with no suite facts: held=%t state=%+v err=%v", number, held, state, err)
			}
		}
		listings = followRuntimeHeadListings(h)
	}
	h := startMergeBotRuntime(t, "print", scenario)
	last := waitForRuntimeResultsGroup(h)

	head := func(number int) string { return h.pulls[number-1].Head }
	issueHeads := []string{head(gateCIApp), head(gateGap), head(gateOverflow), head(gateLaterAttempt)}
	branchHeads := []string{head(gateOtherApp), head(gateBranchGap), head(gateBranchOverflow), head(gateOldName)}
	listed, branchListed := h.listingsAt(issueHeads), h.listingsAt(branchHeads)
	gateLines := func(log string) []map[string]string {
		var lines []map[string]string
		for _, line := range groupCancelLines(log, runtimeGateCountLine) {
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
	undecided := groupCancelLines(output, runtimeListenerUndecidedLine)
	unlogged := map[int]string{}
	for _, number := range []int{gateGap, gateOverflow, gateBranchGap, gateBranchOverflow} {
		fact, missing := "settlement not verified", fmt.Sprintf("[%d]", suiteOf(number))
		if number == gateOverflow || number == gateBranchOverflow {
			fact, missing = "record overflowed", "[]"
		}
		if !slices.ContainsFunc(undecided, func(line map[string]string) bool {
			return line["level"] == "INFO" && line["head"] == head(number) && line["check_run"] == "go-checks" && line["fact"] == fact && line["missing_suites"] == missing
		}) {
			unlogged[number] = fmt.Sprintf("no INFO line at %s with fact %q and missing_suites %s", head(number), fact, missing)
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

	t.Logf("the last group %+v", judgedOf(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12))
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
	h.expect("other-app-not-passing", check, []string{"results-any-app"}, notPassing(gateOtherApp), judgedOf(gateOtherApp))
	h.expect("ci-app-passes", check, []string{"later-group-results-failing"}, free(gateCIApp), judgedOf(gateCIApp))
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
	planAt := func(output, head string) map[string]string {
		var last map[string]string
		for _, line := range groupCancelLines(output, "dispatch: merge window: computed the check-run plan") {
			if line["head"] == head {
				last = line
			}
		}
		return last
	}
	var before int64
	testwait.Until(t, "the running process to warm the passing answer and hold #2 by #1 and #3", func() (withOutput[string], bool) {
		h.alive()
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
	passLines := func() []map[string]string {
		return groupCancelLines(h.process.Output.String(), "dispatch: merge window pass")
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
	passes := windowPasses()
	h.wakeWindow()
	testwait.Until(t, "a quiet window pass to reuse the warmed answer", func() (withOutput[string], bool) {
		h.alive()
		count := windowPasses()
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
	gateCounts := func(output string) []map[string]string { return groupCancelLines(output, runtimeGateCountLine) }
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
	last := waitForRuntimeResultsGroup(h)
	head := func(number int) string { return h.pulls[number-1].Head }

	var gateHeads []string
	for _, number := range slices.Sorted(maps.Keys(scenario.Issues)) {
		if _, proved := scenario.Verifications[scenario.Issues[number]]; proved {
			gateHeads = append(gateHeads, head(number))
		}
	}
	listed := h.listingsAt(gateHeads)
	output := h.process.Output.String()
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

	t.Logf("the last group %+v", judgedOf(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12))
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
	h.assert("other-app-not-passing", check, []string{"results-any-app-event", "unnamed-check-nowhere"}, notPassing(gateOtherApp), judgedOf(gateOtherApp))
	h.assert("ci-app-passes", check, []string{"later-group-results-failing-event"}, free(gateCIApp), judgedOf(gateCIApp))
	h.assert("old-name-passes-through-map", check, []string{"results-no-map-event"}, free(gateOldName), judgedOf(gateOldName))
	h.assert("lower-conflicting-free", check, []string{"results-gap-read-failed-at-head-event"}, free(gateLowerOf[gateGap]), judgedOf(gateLowerOf[gateGap]))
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
	last := waitForRuntimeResultsGroup(h)
	records := mergebotstore.New(h.database.Pool)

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
	leftOutTwo := slices.ContainsFunc(last.LeftOut, func(left mergebot.LeftOut) bool {
		return left.Number == 2 && left.Reason == mergebot.LeftOutIssueResultsNotPassed
	})
	leftOutThree := slices.ContainsFunc(last.LeftOut, func(left mergebot.LeftOut) bool {
		return left.Number == 3 && left.Reason == mergebot.LeftOutIssueResultsNotPassed
	})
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
	notFree := map[int]string{}
	for _, number := range []int{1, 4, 5, 6, 7, 8, 9, 10, 11, 12} {
		if slices.ContainsFunc(last.Members, func(m mergebot.Member) bool { return m.Number == number }) {
			continue
		}
		notFree[number] = "not in the group"
		for _, left := range last.LeftOut {
			if left.Number == number {
				notFree[number] = strings.Join(strings.Fields(fmt.Sprintf("%s %s %s", left.Reason, left.Fact, left.Check)), " ")
			}
		}
		if notFree[number] == string(mergebot.LeftOutBeyondSize) {
			delete(notFree, number)
		}
	}
	t.Logf("%d groups, #5 left out for its results: %v, others: %v; in the last group, #2 left out for its results: %t, #3: %t, #1 and #4 to #12 neither members nor left out for its size: %v",
		len(groups), namedElsewhere, others, leftOutTwo, leftOutThree, notFree)
	const check = "c-results-snapshot"
	h.expect("failed-ci-left-out", check, nil, leftOutTwo, last)
	h.expect("results-cli-applies-by-branch", check, []string{"named-check-everywhere"}, cliMatches, report)
	h.expect("named-check-gates-its-branch-alone", check, []string{"named-check-everywhere"}, len(namedElsewhere) == 0, namedElsewhere)
	h.expect("unnamed-check-gates-unnamed-branches", check, []string{"unnamed-check-nowhere"}, leftOutThree, last)
	h.expect("no-other-left-out-for-results", check, []string{"later-group-results-failing-branches"}, len(others) == 0, others)
	h.expect("passing-pulls-free", check, []string{"named-check-everywhere", "passing-pull-left-out", "later-group-results-failing-branches"},
		len(notFree) == 0, notFree)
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

// waitForRuntimeResultsGroup waits for a recorded group of the bot that decides the head of each
// pull request, then returns the group the bot holds after its next record (nextRecord), so a
// decision that changes after the first complete group is the one the caller checks. A pull
// request the scenario gives no CI record row (NoRecordRow), and the lower one that changes its
// files (SameFile), have no decision to wait for: the window judges neither.
func waitForRuntimeResultsGroup(h *mergeBotRuntime) mergebot.Group {
	t := h.t
	t.Helper()
	records, reading := mergebotstore.New(h.database.Pool), testwait.ReadingContext(t)
	want := map[int]string{}
	for _, pull := range h.pulls {
		if !slices.Contains(h.scenario.NoRecordRow, pull.Number) && !slices.Contains(h.scenario.NoRecordRow, h.scenario.SameFile[pull.Number]) {
			want[pull.Number] = pull.Head
		}
	}
	var group mergebot.Group
	testwait.Until(t, "the bot to record a decision for each expected head", func() (withOutput[string], bool) {
		h.alive()
		var found bool
		var err error
		group, found, err = records.LastGroup(reading, runtimeRepo)
		decided, unread := map[int]string{}, map[int]bool{}
		for _, member := range group.Members {
			decided[member.Number] = member.Head
		}
		for _, left := range group.LeftOut {
			if runtimeDecided(left) {
				decided[left.Number] = left.Head
			}
			unread[left.Number] = runtimeUnreadOnPurpose(left)
		}
		complete := err == nil && found && group.BaseSHA == h.base
		for number, head := range want {
			complete = complete && (decided[number] == head || unread[h.scenario.SameFile[number]])
		}
		complete = complete && h.process.loggedLine(logLine("dispatch: merge bot: recorded the group it would build", "group", group.ID.String()))
		return readWith(fmt.Sprintf("group %+v, found %t, error %v, expected heads %v", group, found, err, want), h.process.Output), complete
	})
	h.nextRecord()
	newest, found, err := records.LastGroup(testwait.Context(t), runtimeRepo)
	if err != nil || !found {
		t.Fatalf("the bot's last group after its next record: %t %v", found, err)
	}
	if newest.ID != group.ID {
		t.Logf("the bot's next record after the group %s that decided each head stored the group %+v", group.ID, newest)
	}
	return newest
}

// runtimeDecided is whether a left-out row decides its head. A head the window did not judge, or
// one the bot did not read a fact of, is undecided, but for the issue results that the planted
// control leaves unread on purpose (runtimeUnreadOnPurpose): that row is what its assertions read.
func runtimeDecided(left mergebot.LeftOut) bool {
	switch left.Reason {
	case mergebot.LeftOutNotJudged:
		return false
	case mergebot.LeftOutFactNotRead:
		return runtimeUnreadOnPurpose(left)
	}
	return true
}

// runtimeUnreadOnPurpose is whether left is a pull request whose issue results the planted control
// leaves unread, since it reads a gap of the CI record as a failed read. The window then judges no
// lower pull request that changes the same files, so none of those is waited for either.
func runtimeUnreadOnPurpose(left mergebot.LeftOut) bool {
	switch *mergeBotRuntimeControl {
	case "results-gap-read-failed-at-head", "results-gap-read-failed-at-head-event", "results-gap-read-failed":
		return left.Reason == mergebot.LeftOutFactNotRead && left.Fact == mergebot.LeftOutFactIssueResults
	}
	return false
}

// alive fails the test where Dispatch or the conflict worker has exited.
func (h *mergeBotRuntime) alive() {
	h.t.Helper()
	select {
	case <-h.process.Exited:
		h.t.Fatalf("Dispatch exited:\n%s", h.process.Output.String())
	case <-h.worker.Exited:
		h.t.Fatalf("the conflict worker exited:\n%s", h.worker.Output.String())
	default:
	}
}

// wakeWindow asks the merge window for a pass, as a write of its inputs does.
func (h *mergeBotRuntime) wakeWindow() {
	h.t.Helper()
	if _, err := h.database.Pool.Exec(testwait.Context(h.t), `select pg_notify('dispatch_merge_window', '')`); err != nil {
		h.t.Fatal(err)
	}
}

// nextRecord returns once the bot's next record of a group has committed, and fails the test where
// that record does not. The bot reads each issue's results again for it, but stores no group equal
// to its last, so the test cannot wait for a new group. mergebotstore.RecordGroup locks the bot's
// judgement row and then reads the last group to compare. The test holds that row and wakes the
// window, whose pass has the bot record again. Once the record waits on the row, the test holds the
// table of groups and lets the row go, so the record waits again on the table, with the transaction
// id it took for the row. The test lets the table go and reads how that transaction ended.
func (h *mergeBotRuntime) nextRecord() {
	t := h.t
	t.Helper()
	ctx, reading, pool := testwait.Context(t), testwait.ReadingContext(t), h.database.Pool
	recordFailed := logLine("dispatch: merge bot: record the group")
	row, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of the bot's judgement row: %v", err)
	}
	defer func() { _ = row.Rollback(ctx) }()
	var rowHolder int32
	if err := row.QueryRow(ctx, `select pg_backend_pid() from merge_bot_judgements where repo = $1 for update`, runtimeRepo).Scan(&rowHolder); err != nil {
		t.Fatalf("hold the bot's judgement row: %v", err)
	}
	h.wakeWindow()
	var record int32
	testwait.Until(t, "the bot's next record to wait on its judgement row", func() (withOutput[string], bool) {
		h.alive()
		err := pool.QueryRow(reading, `select coalesce(min(pid), 0) from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid)) and query like '%merge_bot_judgements%for update%'`, rowHolder).Scan(&record)
		return readWith(fmt.Sprintf("record waiting on %d: %d, error %v", rowHolder, record, err), h.process.Output), err == nil && record != 0
	})
	groups, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of the table of groups: %v", err)
	}
	defer func() { _ = groups.Rollback(ctx) }()
	var groupsHolder int32
	if err := groups.QueryRow(ctx, `select pg_backend_pid()`).Scan(&groupsHolder); err != nil {
		t.Fatalf("read the hold of the table of groups: %v", err)
	}
	if _, err := groups.Exec(ctx, `lock table merge_bot_groups in access exclusive mode`); err != nil {
		t.Fatalf("hold the table of groups: %v", err)
	}
	if err := row.Commit(ctx); err != nil {
		t.Fatalf("let the bot's next record take its judgement row: %v", err)
	}
	var xid string
	var waiting, open bool
	testwait.Until(t, "the bot's next record to wait on the table of groups", func() (withOutput[string], bool) {
		h.alive()
		err := pool.QueryRow(reading, `select coalesce(backend_xid::text, ''), $2 = any(pg_blocking_pids(pid)),
				exists (select from pg_locks l where l.pid = a.pid and l.relation = to_regclass('merge_bot_judgements'))
			from pg_stat_activity a where pid = $1`, record, groupsHolder).Scan(&xid, &waiting, &open)
		return readWith(fmt.Sprintf("record %d: transaction %q, waiting on %d: %t, in its transaction: %t, error %v", record, xid, groupsHolder, waiting, open, err), h.process.Output),
			err == nil && (waiting && xid != "" || !open)
	})
	if !waiting {
		t.Fatalf("the bot's next record ended before it read the last group:\n%s", rawLines(h.process.linesMatching(recordFailed)))
	}
	var later string
	if err := pool.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&later); err != nil {
		t.Fatalf("take a transaction id after the bot's next record took its own: %v", err)
	}
	transaction := runtimeTransaction(t, xid, later)
	if err := groups.Commit(ctx); err != nil {
		t.Fatalf("let the bot's next record read the table of groups: %v", err)
	}
	var status string
	testwait.Until(t, "the bot's next record to end", func() (withOutput[string], bool) {
		h.alive()
		err := pool.QueryRow(reading, `select coalesce(pg_xact_status($1::text::xid8), '')`, transaction).Scan(&status)
		return readWith(fmt.Sprintf("transaction %s: %q, error %v", transaction, status, err), h.process.Output), err == nil && status != "in progress"
	})
	if status != "committed" {
		t.Fatalf("the bot's next record ended %q:\n%s", status, rawLines(h.process.linesMatching(recordFailed)))
	}
}

// runtimeTransaction is the full id of a transaction whose 32-bit id is xid, from later, the full id
// of a transaction that took its id after it. The two are less than 2^32 apart, so xid is in the
// epoch of later, or in the one before where its 32 bits exceed those of later.
func runtimeTransaction(t *testing.T, xid, later string) string {
	t.Helper()
	low, err := strconv.ParseUint(xid, 10, 32)
	if err != nil {
		t.Fatalf("the 32-bit id of the bot's next record, %q: %v", xid, err)
	}
	high, err := strconv.ParseUint(later, 10, 64)
	if err != nil {
		t.Fatalf("the later full transaction id, %q: %v", later, err)
	}
	full := high&^0xffffffff | low
	if low > high&0xffffffff {
		full -= 1 << 32
	}
	return strconv.FormatUint(full, 10)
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
		if err := conn.QueryRow(t.Context(), `select pg_try_advisory_lock($1, hashtext($2))`, duty.LeaseNamespace, name).Scan(&held); err != nil {
			t.Fatalf("take the %s lease: %v", name, err)
		}
		return readWith(held, h.process.Output), held
	})
	t.Cleanup(func() {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock($1, hashtext($2))`, duty.LeaseNamespace, name); err != nil {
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
