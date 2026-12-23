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

// Branch-specific checks bypass NoBranchNoResult, so an undecided record must affect admission.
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
	gateBranchGap      = 5
	gateBranchOverflow = 6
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
	gateOldNameVerification = ":::check{#o1 when=\"before_merge\" negative_control=\"A head whose unit tests fail.\" ci_check=\"" + gateOldJob + "\" branches=\"feature-11\"}\n" +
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
	runtimeResultsLine   = "dispatch: merge bot: read the issues' results"
	runtimeGateCountLine = "dispatch: merge gate: read the listener's CI record at a head"
	runtimeUndecidedLine = "dispatch: merge gate: the listener's CI record cannot decide a check"
)

const runtimeResultsSteps = 10

const runtimeQuietCounts = 100

func runtimeResultsStepsAfterFirstGroup(output string) int {
	_, after, found := strings.Cut(output, "dispatch: merge bot: recorded the group it would build")
	if !found {
		return 0
	}
	return strings.Count(after, runtimeResultsLine)
}

func TestMergeBotResultsReadsRuntime(t *testing.T) {
	t.Parallel()
	t.Run("records", runtimeResultsReads)
	t.Run("warm-record", runtimeResultsWarmRecord)
}

func runtimeResultsReads(t *testing.T) {
	t.Parallel()
	requireResultsRuntime(t, "results", "records")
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
	// With the other record readers leased out, every consumer belongs to a gate read.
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
	gateLines := func(log string) []map[string]string {
		var lines []map[string]string
		for _, line := range groupCancelLines(log, runtimeGateCountLine) {
			if line["issue"] == fmt.Sprintf("ACME-%d", gateIssue) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	watched := map[int]string{}
	for _, issueHead := range issueHeads {
		watched[slices.IndexFunc(h.pulls, func(p runtimePull) bool { return p.Head == issueHead })+1] = issueHead
	}
	// A head's count is kept only where its consumers equal its watches, which excludes an
	// in-flight read whose line has not arrived.
	watches := map[string]runtimeHeadWatches{}
	var crossed, short []string
	for count := 1; len(watches) < len(issueHeads) && len(short) == 0 && count <= runtimeQuietCounts; count++ {
		counted := creates.watches(t, h.process.Output, gateLines, watched)
		for _, issueHead := range issueHeads {
			at := counted[issueHead]
			if _, done := watches[issueHead]; done || at.Crossed {
				continue
			}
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
	requireResultsRuntime(t, "results", "warm-record")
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
	passLines := func() []map[string]string {
		return groupCancelLines(h.process.Output.String(), "dispatch: merge window pass")
	}
	// botRecordsPasses waits until the bot's marker holds the judgement of each of the first lines
	// window passes, and answers the marker. The window draws judgements under its lease, so the
	// greatest of them is the newest pass's.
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
			alive()
			var err error
			marker, err = records.LatestJudgement(t.Context(), runtimeRepo)
			return readWith(fmt.Sprintf("marker=%d want at least %d error=%v", marker, drawn, err), h.process.Output), err == nil && marker >= drawn
		})
		return marker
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
	judged := len(passLines())
	before = botRecordsPasses("the pass that learned the record dependencies", judged)
	passes = windowPasses()
	wake()
	testwait.Until(t, "a quiet window pass to reuse the warmed answer", func() (withOutput[string], bool) {
		alive()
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
	gateCounts := func(output string) []map[string]string { return groupCancelLines(output, runtimeGateCountLine) }
	var consumers, logged map[string]int
	var crossed bool
	for range runtimeQuietCounts {
		consumers, logged, crossed = map[string]int{}, map[string]int{}, false
		for at, watches := range creates.watches(t, h.process.Output, gateCounts, heads) {
			crossed = crossed || watches.Crossed
			if watches.Consumers > 0 {
				consumers[at] = watches.Consumers
			}
			if watches.Reads > 0 {
				logged[at] = watches.Watches
			}
		}
		if !crossed && maps.Equal(consumers, logged) {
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

func runResultsRuntime(t *testing.T, scenario runtimeScenario) (*mergeBotRuntime, *mergebotstore.Store) {
	t.Helper()
	h := startMergeBotRuntime(t, "print", scenario)
	records := mergebotstore.New(h.database.Pool)
	testwait.Until(t, "the first group the bot records", func() (withOutput[string], bool) {
		group, found, err := records.LastGroup(t.Context(), runtimeRepo)
		return readWith(fmt.Sprintf("%+v %t %v", group, found, err), h.process.Output), err == nil && found
	})
	// An early process exit cannot prove that later bot steps made no GitHub reads.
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

// pg_try_advisory_lock does not queue behind an active pass, so counting waits for its lease.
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

// Consumer-created advisories omit filters, so only the create requests identify each watched head.
type runtimeConsumerCreates struct {
	conn     *natsgo.Conn
	subs     []*natsgo.Subscription
	byFilter map[string]int
}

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

// The server queues preceding requests before it answers Flush, bounding this count without a sleep.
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

// runtimeHeadWatches is what the gate's count lines logged at one head, as lines (Reads) and the
// watches they name (Watches), beside the consumers the bucket created with that head's filters.
// Crossed says the lines changed across the read of the creates.
type runtimeHeadWatches struct {
	Consumers, Reads, Watches int
	Crossed                   bool
}

// watches counts, at each head of heads (each pull request's number to its head), the consumers
// created with the filter of each pull request at it, and the count lines picks from output. A
// consumer's creation precedes its gate read's line, so a head whose lines changed across the read
// of the creates had a gate read complete during it, and its count proves nothing.
func (c *runtimeConsumerCreates) watches(t *testing.T, output fmt.Stringer, lines func(string) []map[string]string, heads map[int]string) map[string]runtimeHeadWatches {
	t.Helper()
	logged := func() map[string]runtimeHeadWatches {
		at := map[string]runtimeHeadWatches{}
		for _, line := range lines(output.String()) {
			watches, err := strconv.Atoi(line["watches"])
			if err != nil {
				t.Fatalf("gate watch count: %v", line)
			}
			w := at[line["head"]]
			w.Reads, w.Watches = w.Reads+1, w.Watches+watches
			at[line["head"]] = w
		}
		return at
	}
	before := logged()
	created := c.read(t)
	after := logged()
	counted := map[string]runtimeHeadWatches{}
	for number, head := range heads {
		w := after[head]
		w.Consumers = counted[head].Consumers + created[fmt.Sprintf("$KV.%s.*.*.pr%d.%s", bus.CIStateBucket, number, head)]
		w.Crossed = before[head] != after[head]
		counted[head] = w
	}
	return counted
}
