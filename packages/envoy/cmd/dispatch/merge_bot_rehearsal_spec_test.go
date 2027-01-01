//go:build testhooks

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Rehearsals 1a (tree drift), 1b, 1c and 1d of the merge bot's takeover (INFRA-7964) on the runtime
// harness's GitHub stand-in. Each asserts what the spec says the bot does (R5, R6 and "Merging a
// group") and what plan task t-landing-wait says, not what the bot does today. At a head without
// the landing change (t-landing-wait) and SecondRunBuild's second run (t-second-run-build), the
// spec's assertions fail by name, and the assertions that today's code already meets pass. The bot
// tells a member's owner where R8 says: on its linked Dispatch issue, else on its pull request
// (toldOwner). A fault (-rehearsal-spec-fault, rehearsalSpecFaults) makes named
// assertions fail, so each rehearsal is shown able to fail. The faults need no source overlay, so
// they run under Bazel. One source control, specFastControl (-control), plants in the server's
// source; like every runtime control it runs under go test, not Bazel.

var mergeBotRehearsalSpecFault = flag.String("rehearsal-spec-fault", os.Getenv("LEGION_MERGE_BOT_REHEARSAL_SPEC_FAULT"),
	"plant one fault of a merge-bot spec rehearsal (see rehearsalSpecFaults)")

const (
	specTest1b      = "TestMergeBotRehearsal1bPlantedFailureLeavesOthersLand"
	specTest1bFlaky = "TestMergeBotRehearsal1bFlakyStopsNothing"
	specTest1c      = "TestMergeBotRehearsal1cUnknownAndRefusedMerges"
	specTest1d      = "TestMergeBotRehearsal1dSilentMemberWarnsAndPages"
	specTest1aDrift = "TestMergeBotRehearsal1aTreeDriftReported"
	// specTarget is the test target of the build-service reports the rehearsals give.
	specTarget = "//pkg:x_test"
	specPoll   = 500 * time.Millisecond
	// specAlways refuses every merge call of a member.
	specAlways = 1 << 30
	// specMinuteLow is the shortest wait that reads as a one-minute wait. Spec v190 has none after
	// GitHub's UNKNOWN, so a merge call that long after it waited on GitHub's conflict result.
	// specMinuteHigh bounds each look for a merge call.
	specMinuteLow  = 50 * time.Second
	specMinuteHigh = 150 * time.Second
	// specFastSetting has a test process's bot tick each second (mergebot.FastIntervals). The
	// harness sets it on each run; it must not skip the landing's wait for the git worker's answer.
	specFastSetting = "DISPATCH_TEST_MERGE_BOT_FAST"
	// specFastControl is the source control of 1c's fast check (init).
	specFastControl = "rehearsal-1c-fast-merges-without-the-git-answer"
	// specMainRecordSeed is the text of main's failure document as the flaky case seeds it.
	specMainRecordSeed = "Failures on main, seeded by the merge bot's spec rehearsal."
	// specOwner is the only person of a run: the assignee of each issue and the project's default
	// assignee, so the owner of any fix.
	specOwner = "alice"
)

// specTargetPattern matches specTarget in a tell (specMentioning).
var specTargetPattern = regexp.QuoteMeta(specTarget)

// specSubtests names each spec rehearsal as a runtime control names the test it plants in
// (runtimeControl.Subtest, runtimeSelect).
var specSubtests = map[string]string{specTest1b: "rehearsal-1b", specTest1bFlaky: "rehearsal-1b-flaky", specTest1c: "rehearsal-1c",
	specTest1d: "rehearsal-1d", specTest1aDrift: "rehearsal-1a-drift"}

// rehearsalSpecFaults are the faults a spec rehearsal plants, each with its test, its case and the
// assertions that must fail under the fault.
var rehearsalSpecFaults = map[string]struct {
	Test, Case string
	Fails      []string
}{
	// The failing test is not planted: the group passes, and the planted member merges at its head.
	"1b-no-failure": {specTest1b, "", []string{"member-<cause>-leaves-with-its-reason", "old-head-never-merged"}},
	// The planted test fails in the second run too, so it is not flaky and #2 leaves. The assertion
	// is red without SecondRunBuild's second run (t-second-run-build), so the fault proves something
	// only once that change is in.
	"1b-flaky-fails-twice": {specTest1bFlaky, "", []string{"group-lands-whole"}},
	// GitHub's squash of #3 also writes a file that #3's staging commit does not, so the change main
	// gets from #3's merge differs from #3's tested change. The assertion is red without the landing
	// change (t-landing-wait (2)), where #3 does not merge within the rehearsal's bound, so the
	// fault proves something only once that change is in.
	"1c-iii-3-squash-differs": {specTest1c, "iii-unknown-405-twice", []string{"merge-3-holds-its-tested-change"}},
	// Main does not move after #1's merge, so #2 has no git conflict with the current main, and the
	// bot calls the merge of #2.
	"1c-iv-no-conflict": {specTest1c, "iv-git-conflict", []string{"no-merge-call-for-the-conflicting-member", "member-2-leaves-before-any-merge-call"}},
	// Main moves after #1's merge with a commit that conflicts with #2, so the git conflict is real
	// besides GitHub's CONFLICTING, and #2 must leave before the call. The assertions are red
	// without the landing change (t-landing-wait (3)), so the fault proves something only once that
	// change is in.
	"1c-iv-git-conflict-real": {specTest1c, "iv-github-conflicting-git-clean", []string{"merge-call-for-2-despite-githubs-conflicting", "member-2-merges"}},
	// GitHub refuses each merge call of #2, so #2 does not land beside the silent #3.
	"1d-refuse-2": {specTest1d, "", []string{"earlier-members-land-while-3-is-silent"}},
	// GitHub's squashes hold the tested trees, so there is no difference to report. The assertion is
	// red without the landing change (t-landing-wait (5)), so the fault proves something only once
	// that change is in.
	"1a-no-drift": {specTest1aDrift, "", []string{"bot-error-names-2-and-both-trees"}},
	// GitHub refuses each merge call of #3 after the difference, so #3 does not land.
	"1a-refuse-3": {specTest1aDrift, "", []string{"member-3-lands-after-the-difference", "landing-not-failed"}},
}

func init() {
	// Under the fast setting, the window admits a member with no answer of Dispatch's git worker
	// whether its head merges with the current main, as a landing whose wait for that answer the
	// fast setting skipped would, and the landing makes its merge call. 1c's checks of that wait
	// must then fail: the call comes with no clean answer of the git worker for the member's head at
	// the current main before it. With t-readiness-git-worker (#20657) the admission waits for that
	// answer in GitHubAdmission's check of gitCleanAt (github_admission.go), and the window asks the
	// git worker only of a pull request that waits there (baseAsks), so the control skips that check
	// under the fast setting. With #19887's landing, git merges each unit just before its merge call
	// (mergesInGit in landing_trees.go), so the control skips that pre-merge Stage too.
	runtimeControls[specFastControl] = runtimeControl{"rehearsal-1c", "i-unknown", "server", []runtimeMutation{
		{runtimeWindow + "github_admission.go", "\t\"fmt\"\n\t\"slices\"\n", "\t\"fmt\"\n\t\"os\"\n\t\"slices\"\n"},
		{runtimeWindow + "github_admission.go", "\tif !pr.gitCleanAt(base) {", "\tif !pr.gitCleanAt(base) && os.Getenv(\"" + specFastSetting + "\") != \"1\" {"},
		{runtimeBot + "landing_trees.go", "\t\"fmt\"\n", "\t\"fmt\"\n\t\"os\"\n"},
		{runtimeBot + "landing_trees.go", "\tanswer, err := l.gitMerge(ctx, unit, base, workflows)\n", "\tif os.Getenv(\"" + specFastSetting + "\") == \"1\" {\n\t\treturn nil\n\t}\n\tanswer, err := l.gitMerge(ctx, unit, base, workflows)\n"},
	}}
}

// runtimeWindow is the merge window's package, which the server builds.
const runtimeWindow = "packages/envoy/internal/dispatch/mergewindow/"

// specRehearsalStart skips a case that the planted fault or control is not for, and stops a run
// that cannot rehearse: a skip without the database would read as a pass.
func specRehearsalStart(t *testing.T, test, scenario string) string {
	t.Helper()
	fault := *mergeBotRehearsalSpecFault
	if control := *mergeBotRuntimeControl; control != "" {
		if fault != "" {
			t.Fatalf("plant one fault: -control %s and -rehearsal-spec-fault %s are both set", control, fault)
		}
		if !runtimeSelect(t, specSubtests[test], scenario) {
			t.Skipf("control %s plants no fault in %s %s", control, test, scenario)
		}
	}
	if fault != "" {
		planted, ok := rehearsalSpecFaults[fault]
		if !ok {
			t.Fatalf("unknown -rehearsal-spec-fault %q", fault)
		}
		if planted.Test != test || planted.Case != "" && planted.Case != scenario {
			t.Skipf("fault %s is planted in %s %s", fault, planted.Test, planted.Case)
		}
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal(storetest.DatabaseURLEnv + " must be set: a rehearsal runs the whole process, and a skip would read as a pass")
	}
	return fault
}

// spec1bCase is one case of rehearsal 1b: the planted failing test is in cause's change. In the
// stacked case #2 is stacked on #1 (runtimeScenario.Stacked), so a layer stands above the cause,
// and the repository's stack route is proven (StackRoute), so land mode groups the stack.
type spec1bCase struct {
	name    string
	cause   int
	stacked bool
}

// TestMergeBotRehearsal1bPlantedFailureLeavesOthersLand is rehearsal 1b under spec R5: a member
// carries a test that fails. The bot first runs the failed tests once more at the same staging
// commit. The test fails again, so only the member that caused it leaves, with the stack layers
// above it, and its owner is told where R8 says (on its linked issue), naming the test. The others
// are tested again together and land, and the cause's head never merges. The case stack gives the
// cause a real layer: #2 is stacked on #1, the cause.
func TestMergeBotRehearsal1bPlantedFailureLeavesOthersLand(t *testing.T) {
	t.Parallel()
	for _, c := range []spec1bCase{{name: "flat", cause: 2}, {name: "stack", cause: 1, stacked: true}} {
		t.Run(c.name, func(t *testing.T) {
			fault := specRehearsalStart(t, specTest1b, c.name)
			t.Parallel()
			specRehearsal1b(t, fault, c)
		})
	}
}

func specRehearsal1b(t *testing.T, fault string, c spec1bCase) {
	github := newSpecGitHub()
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "rehearsal-1b-" + c.name, BuildService: true, GitHub: github.serve,
		Stacked: c.stacked, StackRoute: c.stacked})
	r := &specRun{h: h, github: github}
	check := "rehearsal-1b-" + c.name
	layers := r.layersAbove(c.cause)
	leaving := append([]int{c.cause}, layers...)
	heads := map[int]string{}
	var others []int
	for n := 1; n <= 3; n++ {
		heads[n] = r.pull(n).Head
		if !slices.Contains(leaving, n) {
			others = append(others, n)
		}
	}
	old := heads[c.cause]
	r.builds = &specBuilds{h: h, cause: c.cause, answered: map[string]bool{}, fails: func(s mergebot.Staging, _ []string) bool {
		return fault != "1b-no-failure" && specHolds(s, c.cause, old)
	}}
	first, found := r.awaitFirstStaging()
	if !found {
		saw := map[string]any{"want": "a build-service staging of #1, #2 and #3 in land mode with its push sent, within 3 minutes", "stagings": specSummary(h.stagings())}
		if c.stacked {
			saw["saw_no_layer"] = fmt.Sprintf("no staging held #%d with the layers %v stacked above it", c.cause, layers)
			h.expect("only-the-cause-and-its-layers-leave", check, nil, false, saw)
		}
		t.Fatalf("the group never staged: %v", saw)
	}
	issue := fmt.Sprintf("ACME-%d", c.cause)
	told := func() []string {
		_, matching := r.toldOwner(c.cause, []string{old}, specTargetPattern)
		return matching
	}
	r.wait(5*time.Minute, func() bool {
		for _, n := range others {
			if !r.pull(n).Merged {
				return false
			}
		}
		return r.pull(c.cause).Merged || len(r.departuresWith(c.cause, old, "")) > 0
	})
	if fault == "" {
		r.wait(30*time.Second, func() bool { return len(told()) > 0 })
	}
	latest := r.latest(first)
	named := specNamed(h, latest)
	var again []string
	pushes := map[int]string{}
	for _, p := range latest.Pushes {
		pushes[p.N] = fmt.Sprintf("%s intended %s named %v", p.Reason, p.IntendedAt.Format(time.RFC3339Nano), named[p.N])
		if slices.Equal(named[p.N], []string{specTarget}) && !p.IntendedAt.IsZero() && (latest.EndedAt.IsZero() || p.IntendedAt.Before(latest.EndedAt)) {
			again = append(again, fmt.Sprintf("push %d", p.N))
		}
	}
	h.expect("failed-tests-run-once-more-at-the-same-commit", check, nil, len(again) > 0,
		map[string]any{"want": fmt.Sprintf("a push of staging %s naming only %s, intended before the staging ended with the departure", latest.ID, specTarget),
			"staging_commit": latest.SHA, "pushes": pushes, "staging_ended_at": latest.EndedAt, "departures_of_the_cause": r.departures(c.cause)})
	var reasoned []mergebot.StagingLeftTold
	for _, left := range r.departuresWith(c.cause, old, mergebot.LeftOwnFailure) {
		if left.Test == specTarget && left.Told {
			reasoned = append(reasoned, left)
		}
	}
	h.expect(fmt.Sprintf("member-%d-leaves-with-its-reason", c.cause), check, []string{"1b-no-failure"}, len(reasoned) > 0,
		map[string]any{"want": fmt.Sprintf("a told departure of #%d at %.8s for %s naming %s", c.cause, old, mergebot.LeftOwnFailure, specTarget),
			"departures": r.departures(c.cause)})
	place, toldOwner := r.toldOwner(c.cause, []string{old}, specTargetPattern)
	h.expect("owner-told-naming-the-test", check, []string{"1b-no-failure"}, len(toldOwner) > 0,
		map[string]any{"told_on": place, "matching": toldOwner, "issue_comments": r.issueComments(issue),
			"pull_request_posts_naming_the_test": r.postedOnPull(c.cause, []string{old}, specTargetPattern), "bot_posts_on_old_head": r.checkRunBodies(old)})
	left := map[int][]string{}
	for n, head := range heads {
		for _, l := range r.departuresWith(n, head, "") {
			left[n] = append(left[n], l.Reason)
		}
	}
	gone, want := slices.Sorted(maps.Keys(left)), slices.Sorted(slices.Values(leaving))
	if c.stacked {
		observed := map[string]any{"departures_at_the_tested_heads": left, "cause": c.cause, "layers_above_it": layers}
		if len(layers) == 0 {
			observed["saw_no_layer"] = fmt.Sprintf("the stand-in stacked no pull request on #%d", c.cause)
		}
		h.expect("only-the-cause-and-its-layers-leave", check, nil, len(layers) > 0 && slices.Equal(gone, want), observed)
	} else {
		h.expect("only-the-cause-leaves", check, []string{"1b-no-failure"}, slices.Equal(gone, want),
			map[string]any{"departures_at_the_tested_heads": left, "cause": c.cause})
	}
	h.expect("others-run-again-together", check, nil, len(r.restaged(first, others...)) > 0,
		map[string]any{"others": others, "stagings": specSummary(h.stagings())})
	landed, allLanded := []runtimePull{}, true
	for _, n := range others {
		p := r.pull(n)
		landed = append(landed, p)
		allLanded = allLanded && p.Merged
	}
	h.expect("others-land", check, nil, allLanded, landed)
	merged := map[int][]runtimeHTTP{}
	for _, n := range leaving {
		if r.mergedAt(n, heads[n]) {
			merged[n] = r.puts(n)
		}
	}
	h.expect("old-head-never-merged", check, []string{"1b-no-failure"}, len(merged) == 0,
		map[string]any{"leaving": leaving, "merged_at_the_tested_head": merged})
}

// TestMergeBotRehearsal1bFlakyStopsNothing is rehearsal 1b's flaky case under spec R5: #2's test
// fails in the group's run and passes when the bot runs the failed tests once more at the same
// staging commit. The test is flaky: it stops nothing, so the whole group lands, and it goes on
// main's record, the document DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT names, with an owner of its
// fix.
func TestMergeBotRehearsal1bFlakyStopsNothing(t *testing.T) {
	t.Parallel()
	fault := specRehearsalStart(t, specTest1bFlaky, "")
	github := newSpecGitHub()
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "rehearsal-1b-flaky", BuildService: true, GitHub: github.serve})
	r := &specRun{h: h, github: github}
	record := r.seedMainRecord()
	old := r.pull(2).Head
	r.builds = &specBuilds{h: h, cause: 2, answered: map[string]bool{}, fails: func(s mergebot.Staging, named []string) bool {
		return specHolds(s, 2, old) && (len(named) == 0 || fault == "1b-flaky-fails-twice")
	}}
	const check = "rehearsal-1b-flaky"
	first := r.firstStaging()
	r.wait(5*time.Minute, func() bool {
		left := false
		for n := 1; n <= 3; n++ {
			left = left || len(r.departures(n)) > 0
		}
		return r.pull(1).Merged && r.pull(3).Merged && (r.pull(2).Merged || left)
	})
	left := map[int][]mergebot.StagingLeftTold{}
	for n := 1; n <= 3; n++ {
		if d := r.departures(n); len(d) > 0 {
			left[n] = d
		}
	}
	p1, p2, p3 := r.pull(1), r.pull(2), r.pull(3)
	h.expect("group-lands-whole", check, []string{"1b-flaky-fails-twice"}, len(left) == 0 && p1.Merged && p2.Merged && p3.Merged && p2.Head == old,
		map[string]any{"departures": left, "pulls": []runtimePull{p1, p2, p3}, "named_runs_of_the_group": specNamed(h, r.latest(first))})
	var text string
	var err error
	var rows []string
	r.wait(time.Minute, func() bool {
		text, err = h.process.tryDocumentText(t.Context(), record)
		rows = specRecordRows(text, specTarget, specOwner)
		return len(rows) > 0
	})
	h.expect("flaky-test-on-mains-record-with-an-owner", check, nil, err == nil && len(rows) > 0,
		map[string]any{"want": fmt.Sprintf("a row of main's record %s naming %s and its fix owner %s", record, specTarget, specOwner),
			"read_error": err, "record": text, "named_runs_of_the_group": specNamed(h, r.latest(first))})
}

// specCase1c is one case of rehearsal 1c: GitHub answers answer for member's mergeable, from the
// first read after #1 merged (afterFirst) or from before the group's build result, and refuses
// member's first refuse merge calls with a 405. With conflict, main moves right after GitHub merged
// #1, by a commit outside the bot that changes member's file another way, so member's tested head
// has a real git conflict with the current main.
type specCase1c struct {
	name       string
	member     int
	answer     string
	afterFirst bool
	refuse     int
	conflict   bool
}

// TestMergeBotRehearsal1cUnknownAndRefusedMerges is rehearsal 1c under spec v190's "Readiness
// facts": Dispatch's git worker decides the conflict with main, and the bot does not use GitHub's
// own conflict result. So for the next unit of a landing, GitHub's UNKNOWN is never clean and never
// a reason to wait: the merge call comes after the git worker answers that the member's head merges
// with the current main without a conflict, with no one-minute wait after the UNKNOWN. A 405 gets one
// more call; a second refusal makes the member leave as not ready, with its reason told to its
// owner (R8) and in the log, while the others merge from the same staging, each with its tested
// change, and nothing is staged again. GitHub's CONFLICTING is no condition: git's own check
// against the current main decides, so CONFLICTING with a clean git result gets the merge call, and
// a real git conflict makes the member leave before any call while the others merge. A later
// member's UNKNOWN holds no earlier unit. The harness's fast setting does not skip the wait for the
// git worker's answer. Times come from the stand-in's record of GitHub calls and the harness's
// record of the git worker's calls.
func TestMergeBotRehearsal1cUnknownAndRefusedMerges(t *testing.T) {
	t.Parallel()
	for _, c := range []specCase1c{
		{name: "i-unknown", member: 2, answer: "UNKNOWN", afterFirst: true},
		{name: "ii-unknown-405-once", member: 2, answer: "UNKNOWN", afterFirst: true, refuse: 1},
		{name: "iii-unknown-405-twice", member: 2, answer: "UNKNOWN", afterFirst: true, refuse: specAlways},
		// GitHub answers CONFLICTING for #2, but #2's tested head merges cleanly onto the current main.
		{name: "iv-github-conflicting-git-clean", member: 2, answer: "CONFLICTING", afterFirst: true},
		// #2's tested head has a real git conflict with the current main. GitHub still answers
		// MERGEABLE, the stand-in's answer, as an answer read before main moved would.
		{name: "iv-git-conflict", member: 2, afterFirst: true, conflict: true},
		{name: "v-later-unknown", member: 3, answer: "UNKNOWN"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fault := specRehearsalStart(t, specTest1c, c.name)
			t.Parallel()
			specRehearsal1c(t, fault, c)
		})
	}
}

func specRehearsal1c(t *testing.T, fault string, c specCase1c) {
	github := newSpecGitHub()
	if c.afterFirst && c.answer != "" {
		github.plant(c.member, c.answer, true)
	}
	if c.refuse > 0 {
		github.refuseMerges(c.member, c.refuse)
	}
	conflict := c.conflict && fault != "1c-iv-no-conflict" || fault == "1c-iv-git-conflict-real"
	if conflict {
		github.conflictAfter(1, c.member)
	}
	scenario := runtimeScenario{Name: "rehearsal-1c-" + c.name, BuildService: true, GitHub: github.serve}
	if fault == "1c-iii-3-squash-differs" {
		scenario.SquashTree = specSquashDiffers
	}
	h := startMergeBotRuntime(t, "land", scenario)
	r := &specRun{h: h, github: github}
	r.builds = &specBuilds{h: h, cause: 2, answered: map[string]bool{}, fails: specNeverFails}
	check := "rehearsal-1c-" + c.name
	first := r.firstStaging()
	if !c.afterFirst {
		r.plantBeforeThePass(c.member, c.answer)
	}
	passAt := time.Now().UTC()
	r.builds.respond()
	if !c.afterFirst {
		put, ok := r.awaitPut(1, 1, passAt, 90*time.Second)
		h.expect("earlier-unit-merges-while-a-later-member-is-unknown", check, nil, ok && put.Status == http.StatusOK && put.At.Sub(passAt) <= specMinuteLow,
			map[string]any{"pass_at": passAt, "merge_call": put, "found": ok, "unknown_served_at": github.servedAt(c.member), "stored_conflict": r.storedConflict(c.member)})
		return
	}
	if !r.wait(3*time.Minute, func() bool { return r.took(1) }) {
		t.Fatalf("#1 did not merge within 3 minutes of the build pass, so the landing never reached #%d: merge calls of #1 %+v", c.member, r.puts(1))
	}
	head := r.pull(c.member).Head
	var planted time.Time
	if c.answer != "" {
		r.wait(time.Minute, func() bool { return !github.servedAt(c.member).IsZero() })
		switch planted = github.servedAt(c.member); {
		case planted.IsZero() && conflict:
			// Main moved to a real git conflict with the member, so the bot need not ask GitHub about
			// it; the case's assertions show what it did instead.
			t.Logf("no GraphQL answer named #%d within a minute after #1 merged and main moved to a conflict with it", c.member)
		case planted.IsZero():
			t.Fatalf("no GraphQL answer named #%d within a minute after #1 merged: the planted %s reached no read", c.member, c.answer)
		default:
			t.Logf("GitHub first answered %s for #%d at %s", c.answer, c.member, planted.Format(time.RFC3339Nano))
		}
	}
	refusal := []string{`not mergeable`, `\b405\b`}
	switch c.name {
	case "i-unknown":
		mainAt := r.mainAfter(1)
		put, ok := r.awaitPut(2, 1, planted, specMinuteHigh)
		h.expect("merge-call-after-the-git-workers-clean-answer", check, []string{specFastControl}, ok && r.gitCleanBefore(head, mainAt, put.At),
			map[string]any{"unknown_served_at": planted, "merge_call": put, "found": ok, "main": mainAt, "git_answers": r.gitAnswers(head, mainAt)})
		h.expect("no-minute-wait-after-githubs-unknown", check, nil, ok && put.At.Sub(planted) < specMinuteLow,
			map[string]any{"unknown_served_at": planted, "merge_call": put, "found": ok, "gap": put.At.Sub(planted).String()})
		r.expectGitWaits(check, head, mainAt, planted, specFound(put, ok))
		r.wait(specThen(ok, 3*time.Minute), func() bool { return r.took(2) && r.took(3) })
		p2, p3 := r.pull(2), r.pull(3)
		h.expect("member-2-then-3-land", check, nil, p2.Merged && p3.Merged && !p3.MergedAt.Before(p2.MergedAt), []runtimePull{p2, p3})
	case "ii-unknown-405-once", "iii-unknown-405-twice":
		mainAt := r.mainAfter(1)
		call1, ok1 := r.awaitPut(2, 1, planted, specMinuteHigh)
		h.expect("first-call-after-the-git-workers-clean-answer", check, nil, ok1 && call1.Status == http.StatusMethodNotAllowed && r.gitCleanBefore(head, mainAt, call1.At),
			map[string]any{"unknown_served_at": planted, "merge_call": call1, "found": ok1, "main": mainAt, "git_answers": r.gitAnswers(head, mainAt)})
		h.expect("no-minute-wait-after-githubs-unknown", check, nil, ok1 && call1.At.Sub(planted) < specMinuteLow,
			map[string]any{"unknown_served_at": planted, "merge_call": call1, "found": ok1, "gap": call1.At.Sub(planted).String()})
		call2, ok2 := r.awaitPut(2, 2, call1.At, specMinuteHigh)
		h.expect("second-call-after-the-405", check, nil, ok1 && ok2 && call2.At.After(call1.At),
			map[string]any{"first_call": call1, "second_call": call2, "found": ok2})
		r.expectGitWaits(check, head, mainAt, planted, append(specFound(call1, ok1), specFound(call2, ok1 && ok2)...))
		if c.name == "ii-unknown-405-once" {
			r.wait(specThen(ok2, 3*time.Minute), func() bool { return r.took(2) && r.took(3) })
			h.expect("member-2-merges-at-the-second-call", check, nil, ok2 && call2.Status == http.StatusOK && r.pull(2).Merged,
				map[string]any{"second_call": call2, "pull": r.pull(2)})
			h.expect("member-3-lands", check, nil, r.pull(3).Merged, r.pull(3))
			return
		}
		r.wait(specThen(ok2, 4*time.Minute), func() bool { return len(r.departuresWith(2, head, mergebot.LeftNotReady)) > 0 && r.took(3) })
		h.expect("exactly-two-merge-calls", check, nil, len(r.puts(2)) == 2, r.puts(2))
		h.expect("member-2-leaves-not-ready", check, nil, len(r.departuresWith(2, head, mergebot.LeftNotReady)) > 0, r.departures(2))
		r.expectReason(check, 2, head, refusal, nil)
		r.expectNotStagedAgain(check, first, nil, 3)
		h.expect("member-3-lands", check, nil, r.pull(3).Merged, r.pull(3))
		r.expectTestedChange(check, first, 3, []string{"1c-iii-3-squash-differs"})
		h.expect("member-2-not-merged", check, nil, !r.pull(2).Merged, r.pull(2))
	case "iv-github-conflicting-git-clean":
		madeReal := []string{"1c-iv-git-conflict-real"}
		r.wait(4*time.Minute, func() bool {
			return r.took(2) && r.took(3) || len(r.departuresWith(2, head, "")) > 0 && r.took(3)
		})
		if conflict {
			r.expectConflictPlanted(check, c.member)
		}
		h.expect("merge-call-for-2-despite-githubs-conflicting", check, madeReal, len(r.puts(2)) > 0,
			map[string]any{"conflicting_served_at": planted, "merge_calls_of_2": r.puts(2), "departures_of_2": r.departures(2)})
		h.expect("member-2-merges", check, madeReal, r.mergedAt(2, head), map[string]any{"pull": r.pull(2), "merge_calls_of_2": r.puts(2)})
		p1, p2, p3 := r.pull(1), r.pull(2), r.pull(3)
		h.expect("all-three-land", check, madeReal, p1.Merged && p2.Merged && p3.Merged, []runtimePull{p1, p2, p3})
		r.expectNotStagedAgain(check, first, madeReal, 2, 3)
	case "iv-git-conflict":
		none := []string{"1c-iv-no-conflict"}
		r.wait(4*time.Minute, func() bool { return r.took(2) || len(r.departuresWith(2, head, "")) > 0 && r.took(3) })
		if conflict {
			r.expectConflictPlanted(check, c.member)
		}
		// #1 merged (above), so the landing reached #2's turn: a call for #2 could have come.
		h.expect("no-merge-call-for-the-conflicting-member", check, none, len(r.puts(2)) == 0,
			map[string]any{"merge_calls_of_2": r.puts(2), "main_moved": github.conflictState(), "pull_1": r.pull(1)})
		h.expect("member-2-leaves-before-any-merge-call", check, none, len(r.departuresWith(2, head, "")) > 0 && len(r.puts(2)) == 0,
			map[string]any{"departures_of_2": r.departures(2), "merge_calls_of_2": r.puts(2)})
		layers := r.layersAbove(2)
		left := map[int][]string{}
		for n := 1; n <= 3; n++ {
			for _, l := range r.departuresWith(n, r.pull(n).Head, "") {
				left[n] = append(left[n], l.Reason)
			}
		}
		gone, want := slices.Sorted(maps.Keys(left)), slices.Sorted(slices.Values(append([]int{2}, layers...)))
		h.expect("only-2-and-its-layers-leave", check, none, slices.Equal(gone, want),
			map[string]any{"departures_at_the_tested_heads": left, "layers_above_2": layers})
		r.expectReason(check, 2, head, specConflictWithMain, none)
		p1, p3 := r.pull(1), r.pull(3)
		h.expect("others-merge", check, nil, p1.Merged && p3.Merged, []runtimePull{p1, p3})
		r.expectNotStagedAgain(check, first, nil, 1, 3)
	default:
		t.Fatalf("no assertions for case %s", c.name)
	}
}

// expectGitWaits checks that the run's Dispatch had the fast setting on, and that each merge call
// of the member came after Dispatch's git worker answered that its head merges with mainAt, the
// current main, without a conflict (spec v190 "Readiness facts"): the setting shortens the bot's
// ticks, not its wait for the git worker's answer. It measures that wait, from GitHub's UNKNOWN at
// unknown to the window's question, and each call's time after it. A run with no merge call fails,
// and says that it saw no call to time.
func (r *specRun) expectGitWaits(check, head, mainAt string, unknown time.Time, calls []runtimeHTTP) {
	fast, set := specEnv(r.h.process, specFastSetting)
	asked, clean := r.gitClean(head, mainAt)
	gaps := map[string]string{}
	var without []string
	for k, call := range calls {
		name := fmt.Sprintf("merge call %d", k+1)
		if !clean || call.At.Before(asked) {
			without = append(without, fmt.Sprintf("%s at %s: no clean answer of the git worker for %s at main %s before it", name, call.At.Format(time.RFC3339Nano), head, mainAt))
			continue
		}
		gaps[name+" after the git worker's clean answer"] = call.At.Sub(asked).String()
	}
	observed := map[string]any{specFastSetting: fast, "set": set, "gaps": gaps, "git_answers": r.gitAnswers(head, mainAt)}
	if clean {
		observed["git_question_after_unknown"] = asked.Sub(unknown).String()
	}
	if len(calls) == 0 {
		observed["gaps"] = fmt.Sprintf("no gap measured: no merge call came within %s after the UNKNOWN answer, so this run saw no call to time", specMinuteHigh)
	}
	if len(without) > 0 {
		observed["without_the_git_answer"] = without
	}
	r.h.expect("fast-setting-waits-for-the-git-workers-answer", check, []string{specFastControl}, set && fast == "1" && len(calls) > 0 && len(without) == 0, observed)
}

// specGitAnswer is one answer of Dispatch's git worker, from the harness's record of its calls. At
// is when Dispatch asked; the record holds a call once its answer came. Via is the worker's route:
// /v1/conflicts, the window's question, or /v1/staging, the landing's own check before a merge.
type specGitAnswer struct {
	At                                         time.Time
	Via, Base, Below, Head, Protected, Verdict string
}

// gitAnswers is each answer of Dispatch's git worker for head at base, in the order Dispatch asked:
// each answer of a /v1/conflicts question of head at base, and each /v1/staging call at base whose
// last member is head, answered with a tree and no conflict, which the landing makes before a merge
// (landing_trees.go): head staged on base merges clean, so it counts as a clean answer with base
// protected.
func (r *specRun) gitAnswers(head, base string) []specGitAnswer {
	var out []specGitAnswer
	for _, call := range r.h.workerRecorder.all() {
		path := strings.SplitN(call.URL, "?", 2)[0]
		if base == "" || call.Method != http.MethodPost || call.Status != http.StatusOK {
			continue
		}
		switch {
		case strings.HasSuffix(path, "/v1/conflicts"):
			var request struct {
				Base string `json:"base"`
			}
			var response struct {
				Answers []struct {
					Question struct{ Below, Head, Protected string } `json:"question"`
					Verdict  string                                  `json:"verdict"`
				} `json:"answers"`
			}
			if json.Unmarshal([]byte(call.Body), &request) != nil || request.Base != base || json.Unmarshal([]byte(call.Answer), &response) != nil {
				continue
			}
			for _, a := range response.Answers {
				if a.Question.Head == head {
					out = append(out, specGitAnswer{At: call.At, Via: "/v1/conflicts", Base: base, Below: a.Question.Below, Head: head, Protected: a.Question.Protected, Verdict: a.Verdict})
				}
			}
		case strings.HasSuffix(path, "/v1/staging"):
			var request struct {
				Base    string `json:"base"`
				Members []struct {
					Head  string `json:"head"`
					Below string `json:"below"`
				} `json:"members"`
			}
			var response struct {
				Tree     string          `json:"tree"`
				Conflict json.RawMessage `json:"conflict"`
			}
			if json.Unmarshal([]byte(call.Body), &request) != nil || request.Base != base || len(request.Members) == 0 || json.Unmarshal([]byte(call.Answer), &response) != nil {
				continue
			}
			last := request.Members[len(request.Members)-1]
			if last.Head != head || response.Tree == "" || len(response.Conflict) > 0 && string(response.Conflict) != "null" {
				continue
			}
			out = append(out, specGitAnswer{At: call.At, Via: "/v1/staging", Base: base, Below: last.Below, Head: head, Protected: base, Verdict: "clean"})
		}
	}
	return out
}

// gitClean is when Dispatch first asked its git worker whether head merges with the head of the
// default branch at base, of a question it answered clean: head landed on base, with base itself
// protected. False where no such answer came.
func (r *specRun) gitClean(head, base string) (time.Time, bool) {
	for _, a := range r.gitAnswers(head, base) {
		if a.Protected == base && a.Verdict == "clean" {
			return a.At, true
		}
	}
	return time.Time{}, false
}

// gitCleanBefore is whether the window asked the git worker of head at base before at, and it
// answered clean (gitClean).
func (r *specRun) gitCleanBefore(head, base string, at time.Time) bool {
	asked, clean := r.gitClean(head, base)
	return clean && !asked.After(at)
}

// mainAfter is the commit that GitHub's merge of number made main, from the answer of its merge
// call that merged; "" before.
func (r *specRun) mainAfter(number int) string {
	for _, call := range r.puts(number) {
		var answer struct {
			Merged bool   `json:"merged"`
			SHA    string `json:"sha"`
		}
		if call.Status == http.StatusOK && json.Unmarshal([]byte(call.Answer), &answer) == nil && answer.Merged {
			return answer.SHA
		}
	}
	return ""
}

// specFound is call alone where it came, else nothing.
func specFound(call runtimeHTTP, came bool) []runtimeHTTP {
	if !came {
		return nil
	}
	return []runtimeHTTP{call}
}

// expectReason checks that number's reason for leaving, a text that one of patterns matches, reaches
// its owner (R8: on its linked Dispatch issue, else on its pull request, toldOwner) and is in the
// merge bot's log on a line naming it. The merge window's check run and log lines are not the bot's
// reason. The bot may tell a moment after the departure, so the reads wait up to 30 seconds.
func (r *specRun) expectReason(check string, number int, head string, patterns, controls []string) {
	h := r.h
	logged := func() (bot, others []string) {
		for _, line := range r.logLines() {
			if !line.names(number) || len(specMentioning([]string{line.Raw}, patterns...)) == 0 {
				continue
			}
			if strings.HasPrefix(line.Message, "dispatch: merge bot") {
				bot = append(bot, line.Raw)
			} else {
				others = append(others, line.Message)
			}
		}
		return bot, others
	}
	r.wait(30*time.Second, func() bool {
		_, told := r.toldOwner(number, []string{head}, patterns...)
		bot, _ := logged()
		return len(told) > 0 && len(bot) > 0
	})
	place, told := r.toldOwner(number, []string{head}, patterns...)
	h.expect("owner-told-the-reason", check, controls, len(told) > 0,
		map[string]any{"patterns": patterns, "told_on": place, "matching": told, "issue_comments": r.issueComments(fmt.Sprintf("ACME-%d", number)),
			"pull_request_posts": r.postedOnPull(number, []string{head}, patterns...), "bot_posts_on_head": r.checkRunBodies(head)})
	bot, others := logged()
	h.expect("reason-in-the-log", check, controls, len(bot) > 0,
		map[string]any{"patterns": patterns, "matching": bot, "matching_lines_of_others_not_counted": others})
}

// toldOwner is where the bot tells number's owner (R8): the comments on its linked Dispatch issue,
// or, for a pull request that links no issue, the bot's posts on the pull request at heads. It
// gives the place and the texts there that one of patterns matches.
func (r *specRun) toldOwner(number int, heads []string, patterns ...string) (string, []string) {
	if issue, linked := strings.CutPrefix(r.h.pullBody(number), "Dispatch: "); linked && issue != "" {
		return "issue " + issue, specMentioning(r.issueComments(issue), patterns...)
	}
	return "pull request", r.postedOnPull(number, heads, patterns...)
}

// specConflictWithMain matches a reason that names a git conflict with main. It does not match the
// merge window's "conflicts with #2", which names a ready pull request of higher rank.
var specConflictWithMain = []string{"conflict\\w*\\s+with\\s+(the\\s+)?(current\\s+)?`?main\\b", `\bmerge conflict\b`}

// specWindowCheck is the merge window's check run, which Dispatch posts beside the merge bot's; its
// title can name a conflict with main that the merge window reads from GitHub.
const specWindowCheck = "merge-window"

// expectNotStagedAgain checks that nothing was staged again after first: no staging started after
// it, and each of numbers merged by a merge call that names first's run (Train-Run), so from
// first. A number with no merge call that GitHub took fails, and says so.
func (r *specRun) expectNotStagedAgain(check string, first mergebot.Staging, controls []string, numbers ...int) {
	h := r.h
	var later []mergebot.Staging
	for _, s := range h.stagings() {
		if s.ID != first.ID && !s.StartedAt.Before(first.StartedAt) {
			later = append(later, s)
		}
	}
	ok, from := len(later) == 0, map[int]string{}
	for _, n := range numbers {
		took := ""
		for _, call := range r.puts(n) {
			if call.Status == http.StatusOK {
				took = call.Body
			}
		}
		switch {
		case took == "":
			from[n], ok = "no merge call that GitHub took", false
		case !strings.Contains(took, first.ID.String()):
			from[n], ok = "a merge call that does not name the first staging: "+took, false
		default:
			from[n] = "the first staging"
		}
	}
	h.expect("others-not-staged-again", check, controls, ok,
		map[string]any{"first_staging": first.ID.String(), "stagings_after_it": specSummary(later), "merged_from": from})
}

// expectTestedChange checks that the change main got from number's merge, its merge commit over
// its parent, is the change that number's staging commit in s made over its parent: the same
// paths, modes and blobs (git diff-tree). A side that cannot be read fails, and says which.
func (r *specRun) expectTestedChange(check string, s mergebot.Staging, number int, controls []string) {
	h := r.h
	s = r.latest(s)
	var merged, tested string
	var unread []string
	if p := r.pull(number); !p.Merged || p.MergeCommit == "" {
		unread = append(unread, fmt.Sprintf("#%d has no merge commit: %+v", number, p))
	} else if diff, err := h.bareGit("diff-tree", "-r", p.MergeCommit+"^", p.MergeCommit); err != nil {
		unread = append(unread, fmt.Sprintf("the change of #%d's merge %s: %v", number, p.MergeCommit, err))
	} else {
		merged = diff
	}
	i := slices.IndexFunc(s.Members, func(m mergebot.Member) bool { return m.Number == number })
	if i < 0 || i >= len(s.Commits) {
		unread = append(unread, fmt.Sprintf("staging %s holds no staging commit of #%d: members %v, commits %v", s.ID, number, specNumbers(s), s.Commits))
	} else if diff, err := h.bareGit("diff-tree", "-r", s.Commits[i]+"^", s.Commits[i]); err != nil {
		unread = append(unread, fmt.Sprintf("the change of #%d's staging commit %s: %v", number, s.Commits[i], err))
	} else {
		tested = diff
	}
	if len(unread) == 0 && merged == "" {
		unread = append(unread, fmt.Sprintf("#%d's merge changes nothing", number))
	}
	h.expect(fmt.Sprintf("merge-%d-holds-its-tested-change", number), check, controls, len(unread) == 0 && merged == tested,
		map[string]any{"merged_change": merged, "tested_change": tested, "unread": unread})
}

// expectConflictPlanted checks the rehearsal's own instrument: main moved after #1's merge by a
// commit that git cannot merge with number's tested head.
func (r *specRun) expectConflictPlanted(check string, number int) {
	state := r.github.conflictState()
	r.h.expect(fmt.Sprintf("instrument-main-moved-to-a-conflict-with-%d", number), check, nil,
		state.Number == number && state.Commit != "" && state.Conflicts && state.Err == "", state)
}

// specSquashDiffers is fault 1c-iii-3-squash-differs: GitHub's squash of #3 also writes a file
// that no staging commit holds.
func specSquashDiffers(h *mergeBotRuntime, p runtimePull, tree string) (string, error) {
	if p.Number != 3 {
		return tree, nil
	}
	listing, err := h.rehearsalGit("", "ls-tree", tree)
	if err != nil {
		return "", err
	}
	blob, err := h.rehearsalGit("GitHub wrote a file that #3's staging commit does not hold.\n", "hash-object", "-w", "--stdin")
	if err != nil {
		return "", err
	}
	var entries []string
	for line := range strings.Lines(listing) {
		if line = strings.TrimSuffix(line, "\n"); line != "" {
			entries = append(entries, line)
		}
	}
	entries = append(entries, "100644 blob "+strings.TrimSpace(blob)+"\tspec-squash-differs.txt")
	differs, err := h.rehearsalGit(strings.Join(entries, "\n")+"\n", "mktree")
	return strings.TrimSpace(differs), err
}

// specMoveMain moves main by a commit outside the bot that writes other text into the file that
// number changes, and publishes GitHub's push event of main. It gives the commit and whether git
// finds a conflict between it and number's tested head.
func specMoveMain(h *mergeBotRuntime, number int) (string, bool, error) {
	h.mu.Lock()
	head := h.pulls[number-1].Head
	h.mu.Unlock()
	file := h.pullFile(number)
	dir, name := path.Split(file)
	dir = strings.TrimSuffix(dir, "/")
	if dir == "" || strings.Contains(dir, "/") {
		return "", false, fmt.Errorf("the conflict writes a file one directory deep, not %s", file)
	}
	main, err := h.bareGit("rev-parse", "refs/heads/main")
	if err != nil {
		return "", false, fmt.Errorf("read main: %w", err)
	}
	blob, err := h.rehearsalGit("changed outside the merge bot\n", "hash-object", "-w", "--stdin")
	if err != nil {
		return "", false, err
	}
	sub, err := specReplaceEntry(h, main+":"+dir, "100644 blob "+strings.TrimSpace(blob)+"\t"+name, name)
	if err != nil {
		return "", false, err
	}
	root, err := specReplaceEntry(h, main, "040000 tree "+sub+"\t"+dir, dir)
	if err != nil {
		return "", false, err
	}
	commit, err := h.bareGit("commit-tree", root, "-p", main, "-m", "Change "+file+" outside the merge bot")
	if err != nil {
		return "", false, fmt.Errorf("write the commit outside the bot: %w", err)
	}
	if _, err := h.bareGit("update-ref", "refs/heads/main", commit, main); err != nil {
		return "", false, fmt.Errorf("move main to %s: %w", commit, err)
	}
	repo := map[string]any{"full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}}
	h.publish("push", map[string]any{"ref": "refs/heads/main", "before": main, "after": commit, "repository": repo})
	_, conflict := h.bareGit("merge-tree", "--write-tree", commit, head)
	return commit, conflict != nil, nil
}

// specReplaceEntry writes the tree that treeish holds, with its entry named name replaced by entry.
func specReplaceEntry(h *mergeBotRuntime, treeish, entry, name string) (string, error) {
	listing, err := h.rehearsalGit("", "ls-tree", treeish)
	if err != nil {
		return "", err
	}
	var entries []string
	found := false
	for line := range strings.Lines(listing) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			continue
		}
		if strings.HasSuffix(line, "\t"+name) {
			line, found = entry, true
		}
		entries = append(entries, line)
	}
	if !found {
		return "", fmt.Errorf("%s holds no entry %s", treeish, name)
	}
	tree, err := h.rehearsalGit(strings.Join(entries, "\n")+"\n", "mktree")
	return strings.TrimSpace(tree), err
}

// TestMergeBotRehearsal1dSilentMemberWarnsAndPages is rehearsal 1d, spec R6 and plan task
// t-landing-wait (6): GitHub answers each REST read of #3 with a 502 from the group's build result
// on. #1 and #2 land all the same. 10 minutes after the first unanswered read the bot logs WARN
// naming #3 and pages for it, and it pages for it no earlier; #3 then leaves, not before the limit.
// A page is a line the pager matches (specPagers): here the WARNING "dispatch: merge bot: landing
// stands still" that names #3.
func TestMergeBotRehearsal1dSilentMemberWarnsAndPages(t *testing.T) {
	t.Parallel()
	fault := specRehearsalStart(t, specTest1d, "")
	github := newSpecGitHub()
	if fault == "1d-refuse-2" {
		github.refuseMerges(2, specAlways)
	}
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "rehearsal-1d", BuildService: true, GitHub: github.serve})
	r := &specRun{h: h, github: github}
	r.builds = &specBuilds{h: h, cause: 2, answered: map[string]bool{}, fails: specNeverFails}
	const check = "rehearsal-1d"
	r.firstStaging()
	head3 := r.pull(3).Head
	// The last poll that saw no departure of #3, and the first that saw one: #3 left between them.
	var leftUnseen, leftSeen time.Time
	r.watch = func() {
		if !leftSeen.IsZero() {
			return
		}
		if now := time.Now().UTC(); len(r.departuresWith(3, head3, "")) > 0 {
			leftSeen = now
		} else {
			leftUnseen = now
		}
	}
	github.silence(3)
	r.builds.respond()
	r.wait(4*time.Minute, func() bool { return r.pull(1).Merged && r.pull(2).Merged })
	p1, p2 := r.pull(1), r.pull(2)
	h.expect("earlier-members-land-while-3-is-silent", check, []string{"1d-refuse-2"}, p1.Merged && p2.Merged,
		map[string]any{"pulls": []runtimePull{p1, p2}, "merge_calls_of_2": r.puts(2)})
	if fault != "" {
		return
	}
	r.wait(time.Minute, func() bool { return !github.silencedAt(3).IsZero() })
	silent := github.silencedAt(3)
	if silent.IsZero() {
		t.Fatalf("no REST read of #3 came within a minute after #1 and #2 landed: the silent fact was never asked, so this run cannot rehearse 1d")
	}
	limit := silent.Add(10 * time.Minute)
	from, to := limit.Add(-30*time.Second), limit.Add(2*time.Minute)
	t.Logf("GitHub first left a read of #3 unanswered at %s; the 10-minute limit passes at %s", silent.Format(time.RFC3339Nano), limit.Format(time.RFC3339Nano))
	r.wait(time.Until(to.Add(30*time.Second)), func() bool { return false })
	before := map[string]bool{}
	var warned, paged, pagedEarly []string
	var fresh []string
	var inWindow []specLogLine
	// The lines naming #3 before the window: no page among them passes only where there are some.
	seenBefore := 0
	for _, line := range r.logLines() {
		if !line.names(3) {
			continue
		}
		switch {
		case line.At.Before(from):
			seenBefore++
			if line.warns() {
				before[line.Message] = true
			}
			if line.pages() {
				pagedEarly = append(pagedEarly, line.Raw)
			}
		case !line.At.After(to):
			inWindow = append(inWindow, line)
		}
	}
	for _, line := range inWindow {
		if line.warns() {
			warned = append(warned, line.Raw)
			if !before[line.Message] {
				fresh = append(fresh, line.Raw)
			}
			if line.pages() {
				paged = append(paged, line.Raw)
			}
		}
	}
	window := map[string]any{"silent_since": silent, "from": from, "to": to}
	h.expect("warn-at-the-10-minute-limit-names-3", check, nil, len(fresh) > 0,
		map[string]any{"window": window, "warn_lines_in_window": warned, "warn_messages_before": slices.Sorted(maps.Keys(before))})
	h.expect("page-at-the-10-minute-limit-names-3", check, nil, len(paged) > 0,
		map[string]any{"window": window, "want": "a WARNING line naming #3 with the message \"dispatch: merge bot: landing stands still\"", "page_lines_in_window": paged, "warn_lines_in_window": len(warned)})
	early := map[string]any{"page_lines_before_the_window": pagedEarly, "lines_naming_3_before_the_window": seenBefore}
	if seenBefore == 0 {
		early["unseen"] = "no log line named #3 before the window, so the log could not show an early page"
	}
	h.expect("no-page-before-the-limit", check, nil, len(pagedEarly) == 0 && seenBefore > 0, early)
	p1, p2 = r.pull(1), r.pull(2)
	h.expect("member-3-leaves-after-the-limit", check, nil, !leftSeen.IsZero() && !leftUnseen.Before(from) && !leftSeen.After(to) && p1.Merged && p2.Merged,
		map[string]any{"window": window, "last_seen_without_a_departure": leftUnseen, "first_seen_with_one": leftSeen,
			"departures_of_3": r.departures(3), "pulls": []runtimePull{p1, p2}})
	h.expect("instrument-member-3-stays-unmerged", check, nil, !r.pull(3).Merged, r.pull(3))
}

// TestMergeBotRehearsal1aTreeDriftReported is rehearsal 1a's tree drift under spec "Merging a
// group": GitHub's squash of #2 holds a file that #2's staging commit does not, and its squash of
// #3 takes the file out again, so main ends at the tested tree (rehearsalTreeDrift). After each
// merge the bot compares main's tree with that member's staging commit. After #2's merge it logs
// ERROR naming #2 and both tree ids, pages, and tells #2's owner where R8 says (on its linked
// issue). The difference stops nothing: #3 lands and the landing does not fail.
func TestMergeBotRehearsal1aTreeDriftReported(t *testing.T) {
	t.Parallel()
	fault := specRehearsalStart(t, specTest1aDrift, "")
	github := newSpecGitHub()
	scenario := runtimeScenario{Name: "rehearsal-1a-drift", BuildService: true, GitHub: github.serve, SquashTree: rehearsalTreeDrift}
	switch fault {
	case "1a-no-drift":
		scenario.SquashTree = nil
	case "1a-refuse-3":
		github.refuseMerges(3, specAlways)
	}
	h := startMergeBotRuntime(t, "land", scenario)
	r := &specRun{h: h, github: github}
	r.builds = &specBuilds{h: h, cause: 2, answered: map[string]bool{}, fails: specNeverFails}
	const check = "rehearsal-1a-drift"
	first := r.firstStaging()
	head2, head3 := r.pull(2).Head, r.pull(3).Head
	r.builds.respond()
	var state rehearsalLanding
	r.wait(3*time.Minute, func() bool {
		_, state = h.rehearsalLanded(first)
		return state.Ended || state.Failure != "" || state.Discarded || state.Error != ""
	})
	staging := r.latest(first)
	merged, tested, unread := r.trees(staging, 2)
	told := []string{`\btrees?\b[^.]*\b(differ|difference|different)\b`, `\b(differ|difference|different)\b[^.]*\btrees?\b`}
	for _, tree := range []string{merged, tested} {
		if tree != "" {
			told = append(told, regexp.QuoteMeta(specShort(tree)))
		}
	}
	reported := func() []specLogLine {
		var lines []specLogLine
		for _, line := range r.logLines() {
			if line.errs() && line.names(2) && merged != "" && tested != "" && merged != tested &&
				strings.Contains(line.Raw, specShort(merged)) && strings.Contains(line.Raw, specShort(tested)) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	// A short look for the bot's report, which may follow the merges.
	r.wait(30*time.Second, func() bool {
		_, toldOwner := r.toldOwner(2, []string{head2}, told...)
		return len(reported()) > 0 && len(toldOwner) > 0
	})
	var errorsOf2, rawReports, pagedReports []string
	for _, line := range r.logLines() {
		if line.errs() && line.names(2) {
			errorsOf2 = append(errorsOf2, line.Raw)
		}
	}
	for _, line := range reported() {
		rawReports = append(rawReports, line.Raw)
		if line.pages() {
			pagedReports = append(pagedReports, line.Raw)
		}
	}
	trees := map[string]any{"main_after_merge_2": merged, "staging_commit_of_2": tested, "unread": unread}
	h.expect("bot-error-names-2-and-both-trees", check, []string{"1a-no-drift"}, len(rawReports) > 0,
		map[string]any{"trees": trees, "want": "an ERROR line naming #2 and both tree ids (or their first 8 characters)", "error_lines_naming_2": errorsOf2})
	h.expect("drift-pages", check, nil, len(pagedReports) > 0, map[string]any{"trees": trees, "want": "the message \"dispatch: merge bot: a merge gave an untested tree\" on that ERROR line", "reports": rawReports})
	place, toldOwner := r.toldOwner(2, []string{head2}, told...)
	h.expect("owner-told", check, nil, len(toldOwner) > 0,
		map[string]any{"trees": trees, "patterns": told, "told_on": place, "matching": toldOwner, "issue_comments": r.issueComments("ACME-2"),
			"pull_request_posts": r.postedOnPull(2, []string{head2}, told...), "bot_posts_on_head": r.checkRunBodies(head2)})
	p2, p3 := r.pull(2), r.pull(3)
	h.expect("member-3-lands-after-the-difference", check, []string{"1a-refuse-3"}, p2.Merged && p3.Merged && p3.Head == head3 && !p3.MergedAt.Before(p2.MergedAt),
		map[string]any{"pulls": []runtimePull{p2, p3}, "merge_calls_of_3": r.puts(3)})
	h.expect("landing-not-failed", check, []string{"1a-refuse-3"}, state.Ended && !state.Discarded && state.Failure == "" && state.Error == "", state)
	// The bot reports no tree difference for #1 or #3, whose merges hold their tested trees: no
	// ERROR line from the group's staging on that names #1 or #3 and a tree. Other ERROR lines that
	// name them, such as the window's readiness sweep at start, are shown and not judged. The check
	// passes only where the log names each of #1 and #3 at all.
	var others, unjudged []string
	seen := map[int]int{}
	tree := regexp.MustCompile(`(?i)\btrees?\b`)
	for _, line := range r.logLines() {
		for _, n := range []int{1, 3} {
			if line.names(n) {
				seen[n]++
			}
		}
		if !line.errs() || !line.names(1) && !line.names(3) {
			continue
		}
		if !line.At.Before(first.StartedAt) && tree.MatchString(line.Raw) {
			others = append(others, line.Raw)
		} else {
			unjudged = append(unjudged, line.Raw)
		}
	}
	quiet := map[string]any{"tree_error_lines": others, "other_error_lines_not_judged": unjudged, "staging_started_at": first.StartedAt,
		"lines_naming_1": seen[1], "lines_naming_3": seen[3]}
	if seen[1] == 0 || seen[3] == 0 {
		quiet["unseen"] = "the log names #1 or #3 on no line, so it could not show an error for them"
	}
	h.expect("no-error-for-1-and-3", check, nil, len(others) == 0 && seen[1] > 0 && seen[3] > 0, quiet)
}

// specGitHub plants the rehearsals' GitHub faults through runtimeScenario.GitHub: a mergeable answer
// of one member in GraphQL (from the first read after #1 merged, or at once), 405s for a member's
// merge calls, a 502 for each REST read of a silent member, a move of main right after one merge
// that gives a member a real git conflict, and the pull request comments that the stand-in does
// not model.
type specGitHub struct {
	mu          sync.Mutex
	plants      map[int]specPlant
	served      map[int]time.Time
	refuse      map[int]int
	refused     map[int]int
	silent      map[int]bool
	silenced    map[int]time.Time
	conflict    *specConflict
	comments    []specComment
	nextComment int64
}

// specConflict is a planned move of main: right after GitHub merged After, a commit outside the bot
// changes Number's file, and git then finds a conflict (Conflicts) between Number's tested head and
// main at Commit.
type specConflict struct {
	After, Number int
	Commit        string
	Conflicts     bool
	At            time.Time
	Err           string
	tried         bool
}

type specPlant struct {
	answer     string
	afterFirst bool
}

type specComment struct {
	ID     int64
	Number int
	Body   string
}

func newSpecGitHub() *specGitHub {
	return &specGitHub{plants: map[int]specPlant{}, served: map[int]time.Time{}, refuse: map[int]int{}, refused: map[int]int{},
		silent: map[int]bool{}, silenced: map[int]time.Time{}}
}

// conflictAfter plans the move of main that gives number a real git conflict right after GitHub
// merged after.
func (g *specGitHub) conflictAfter(after, number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.conflict = &specConflict{After: after, Number: number}
}

// conflictState is the planned move of main as it is now; zero when none is planned.
func (g *specGitHub) conflictState() specConflict {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conflict == nil {
		return specConflict{}
	}
	return *g.conflict
}

// moveMainAfter makes the planned move of main, once, right after GitHub merged merged.
func (g *specGitHub) moveMainAfter(h *mergeBotRuntime, merged int) {
	g.mu.Lock()
	c := g.conflict
	due := c != nil && c.After == merged && !c.tried
	if due {
		c.tried = true
	}
	g.mu.Unlock()
	if !due {
		return
	}
	commit, conflicts, err := specMoveMain(h, c.Number)
	g.mu.Lock()
	defer g.mu.Unlock()
	c.Commit, c.Conflicts, c.At = commit, conflicts, time.Now().UTC()
	if err != nil {
		c.Err = err.Error()
	}
}

func (g *specGitHub) plant(number int, answer string, afterFirst bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.plants[number] = specPlant{answer: answer, afterFirst: afterFirst}
}

func (g *specGitHub) refuseMerges(number, calls int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuse[number] = calls
}

func (g *specGitHub) silence(number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.silent[number] = true
}

// servedAt is when GitHub first answered number's planted mergeable; zero before.
func (g *specGitHub) servedAt(number int) time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.served[number]
}

// silencedAt is when GitHub first left a REST read of number unanswered; zero before.
func (g *specGitHub) silencedAt(number int) time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.silenced[number]
}

func (g *specGitHub) serve(h *mergeBotRuntime, r *http.Request, body []byte, next func() (int, []byte)) (int, []byte) {
	path := r.URL.Path
	if number, sub, ok := specPullPath(path); ok {
		g.mu.Lock()
		silent := g.silent[number] && r.Method == http.MethodGet
		if _, seen := g.silenced[number]; silent && !seen {
			g.silenced[number] = time.Now().UTC()
		}
		refuse := r.Method == http.MethodPut && sub == "merge" && g.refused[number] < g.refuse[number]
		if refuse {
			g.refused[number]++
		}
		g.mu.Unlock()
		switch {
		case silent:
			return githubMessage(http.StatusBadGateway, "Server Error")
		case refuse:
			return githubMessage(http.StatusMethodNotAllowed, "Pull Request is not mergeable")
		}
	}
	status, answer := next()
	if number, sub, ok := specPullPath(path); ok && r.Method == http.MethodPut && sub == "merge" && status == http.StatusOK {
		// Before GitHub's answer reaches the bot, so main has moved when the bot goes on.
		g.moveMainAfter(h, number)
	}
	switch {
	case status == 0 && strings.HasPrefix(path, runtimeRepoPath+"/issues/"):
		return g.issueAnswer(r, body)
	case status == http.StatusOK && path == "/graphql":
		return status, g.rewrite(h, answer)
	}
	return status, answer
}

// specPullPath reads a REST path of one pull request: its number and the segment after it, if any.
func specPullPath(path string) (int, string, bool) {
	rest, ok := strings.CutPrefix(path, runtimeRepoPath+"/pulls/")
	if !ok {
		return 0, "", false
	}
	first, sub, _ := strings.Cut(rest, "/")
	number, err := strconv.Atoi(first)
	if err != nil {
		return 0, "", false
	}
	sub, _, _ = strings.Cut(sub, "/")
	return number, sub, true
}

// rewrite gives each pull request object of a GraphQL answer its planted mergeable, and no
// potential merge commit, as GitHub does while it has no clean answer.
func (g *specGitHub) rewrite(h *mergeBotRuntime, answer []byte) []byte {
	g.mu.Lock()
	plants := maps.Clone(g.plants)
	g.mu.Unlock()
	if len(plants) == 0 {
		return answer
	}
	h.mu.Lock()
	firstMerged := len(h.pulls) > 0 && h.pulls[0].Merged
	h.mu.Unlock()
	active := map[string]string{}
	for number, p := range plants {
		if !p.afterFirst || firstMerged {
			active[strconv.Itoa(number)] = p.answer
		}
	}
	if len(active) == 0 {
		return answer
	}
	decoder := json.NewDecoder(bytes.NewReader(answer))
	decoder.UseNumber()
	var doc any
	if decoder.Decode(&doc) != nil {
		return answer
	}
	served := map[int]bool{}
	specEachObject(doc, func(object map[string]any) {
		number, ok := object["number"].(json.Number)
		if !ok {
			return
		}
		want, planted := active[number.String()]
		if _, asked := object["mergeable"]; !planted || !asked {
			return
		}
		object["mergeable"] = want
		if _, asked := object["potentialMergeCommit"]; asked {
			object["potentialMergeCommit"] = nil
		}
		n, _ := strconv.Atoi(number.String())
		served[n] = true
	})
	if len(served) == 0 {
		return answer
	}
	rewritten, err := json.Marshal(doc)
	if err != nil {
		return answer
	}
	now := time.Now().UTC()
	g.mu.Lock()
	for number := range served {
		if _, seen := g.served[number]; !seen {
			g.served[number] = now
		}
	}
	g.mu.Unlock()
	return rewritten
}

func specEachObject(value any, visit func(map[string]any)) {
	switch v := value.(type) {
	case map[string]any:
		visit(v)
		for _, child := range v {
			specEachObject(child, visit)
		}
	case []any:
		for _, child := range v {
			specEachObject(child, visit)
		}
	}
}

// issueAnswer answers the issue comment calls of a pull request, which the stand-in does not model.
func (g *specGitHub) issueAnswer(r *http.Request, body []byte) (int, []byte) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, runtimeRepoPath+"/issues/"), "/")
	if len(parts) != 2 {
		return 0, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var edit struct {
		Body string `json:"body"`
	}
	if parts[0] == "comments" {
		id, err := strconv.ParseInt(parts[1], 10, 64)
		i := slices.IndexFunc(g.comments, func(c specComment) bool { return c.ID == id })
		if err != nil || i < 0 {
			return githubMessage(http.StatusNotFound, "Not Found")
		}
		switch r.Method {
		case http.MethodGet:
			return http.StatusOK, specCommentJSON(g.comments[i])
		case http.MethodPatch:
			_ = json.Unmarshal(body, &edit)
			g.comments[i].Body = edit.Body
			return http.StatusOK, specCommentJSON(g.comments[i])
		case http.MethodDelete:
			g.comments = slices.Delete(g.comments, i, i+1)
			return http.StatusNoContent, nil
		}
		return 0, nil
	}
	number, err := strconv.Atoi(parts[0])
	if err != nil || parts[1] != "comments" {
		return 0, nil
	}
	switch r.Method {
	case http.MethodPost:
		_ = json.Unmarshal(body, &edit)
		g.nextComment++
		c := specComment{ID: 90000 + g.nextComment, Number: number, Body: edit.Body}
		g.comments = append(g.comments, c)
		return http.StatusCreated, specCommentJSON(c)
	case http.MethodGet:
		list := []json.RawMessage{}
		for _, c := range g.comments {
			if c.Number == number {
				list = append(list, specCommentJSON(c))
			}
		}
		b, _ := json.Marshal(list)
		return http.StatusOK, b
	}
	return 0, nil
}

func specCommentJSON(c specComment) []byte {
	b, _ := json.Marshal(map[string]any{"id": c.ID, "body": c.Body,
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d#issuecomment-%d", runtimeRepo, c.Number, c.ID),
		"user":     map[string]any{"login": "legion-implementer[bot]", "type": "Bot"}})
	return b
}

// specBuilds answers each sent push of a build-service staging as the build service would: a pass
// of specTarget, or its failure with inputs that only cause changes. fails decides each push from
// its staging and the targets the push names (none for a run of the whole list; the failed tests
// for a second run).
type specBuilds struct {
	h        *mergeBotRuntime
	cause    int
	fails    func(s mergebot.Staging, named []string) bool
	answered map[string]bool
}

// specNeverFails is the build service of a rehearsal whose runs all pass.
func specNeverFails(mergebot.Staging, []string) bool { return false }

func (b *specBuilds) respond() {
	for _, s := range b.h.stagings() {
		if s.Tester != mergebot.TesterBuild || s.SHA == "" || !s.EndedAt.IsZero() {
			continue
		}
		for _, push := range s.Pushes {
			key := fmt.Sprintf("%s/%d", s.ID, push.N)
			if push.SentAt.IsZero() || b.answered[key] {
				continue
			}
			b.answered[key] = true
			named := specNamed(b.h, s)[push.N]
			b.answer(s, push.N, named, b.fails(s, named))
		}
	}
}

// answer publishes the run's target reports and records its bound result, as acceptBuildPassForLanding
// does for a pass. A run that names targets (a second run) reports those.
func (b *specBuilds) answer(s mergebot.Staging, push int, named []string, failed bool) {
	h := b.h
	t := h.t
	ctx := t.Context()
	targets := []string{specTarget}
	if len(named) > 0 {
		targets = named
	}
	members := make([]mergebot.BuildReportMember, 0, len(s.Members))
	for _, m := range s.Members {
		members = append(members, mergebot.BuildReportMember{Number: m.Number, Head: m.Head})
	}
	result, status := "passed", "PASSED"
	if failed {
		result, status = "failed", "FAILED"
	}
	reports := make([]mergebot.BuildTargetReport, 0, len(targets))
	for _, target := range targets {
		reports = append(reports, mergebot.BuildTargetReport{Target: target, Result: status, Members: members,
			Cases: []mergebot.BuildTestCase{{Name: "TestLanding", Status: status}}})
	}
	batch := mergebot.BuildTargetReportBatch{
		Run: mergebot.BuildTargetRun(s, push), Commit: s.SHA, Reports: reports,
		Selection: &mergebot.BuildTargetSelection{Commit: s.SHA, Base: s.BaseSHA, Reached: targets, Universe: targets,
			NotSelected: []string{}, Members: members},
	}
	body := runtimeJSON(t, batch)
	publisher := lanerepair.Publisher{Bus: h.publisher}
	if err := publisher.PublishBuildTargetReports(ctx, s.Repo, batch.Run, s.SHA, body); err != nil {
		t.Fatalf("publish build target reports for %s: %v", batch.Run, err)
	}
	event := mergebot.BuildEvent{Repo: s.Repo, Staging: s.ID, Push: push, Kind: mergebot.BuildResult, Result: result, Bound: true,
		TargetReportsDigest: fmt.Sprintf("%x", sha256.Sum256(body)), At: time.Now().UTC()}
	if failed {
		event.FailedParts = []mergebot.BuildFailedPart{{Job: "part-1", File: &mergebot.FailedTargetsFile{
			Version: mergebot.FailedTargetsVersion, Complete: true, GlobalNames: []string{"MODULE.bazel"}, GlobalDirs: []string{}, Packages: []string{"pkg"},
			Targets: []mergebot.FailedTarget{{Label: specTarget, Status: "FAILED", Inputs: []string{"pkg/BUILD.bazel", h.pullFile(b.cause)}, FailedInputKeys: []string{runtimeInputKey}}},
		}}}
		event = specPartsFailed(t, event, targets)
	}
	records := mergebotstore.New(h.database.Pool)
	if err := records.AppendBuildEvent(ctx, event); err != nil {
		t.Fatalf("record the build result %s of %s: %v", result, batch.Run, err)
	}
	if !failed && len(named) == 0 {
		testwait.Eventually(t, "target report intake to prove the accepted build pass of "+batch.Run, func() bool {
			evidence, err := records.GroupTargetReports(ctx, s, push)
			if err != nil {
				t.Fatalf("read target report proof for %s: %v", batch.Run, err)
			}
			return evidence != nil
		})
	}
	t.Logf("answered build run %s of members %v with %s %v", batch.Run, specNumbers(s), result, targets)
}

// specPartsFailed names the failed targets of each failed part in the field "failed", which
// SecondRunBuild's change gives BuildFailedPart. A head without that field drops the key unread.
func specPartsFailed(t *testing.T, event mergebot.BuildEvent, failed []string) mergebot.BuildEvent {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encode build event: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode build event: %v", err)
	}
	if parts, ok := fields["FailedParts"].([]any); ok {
		for _, part := range parts {
			if object, ok := part.(map[string]any); ok {
				object["failed"] = failed
			}
		}
	}
	if raw, err = json.Marshal(fields); err != nil {
		t.Fatalf("encode build event: %v", err)
	}
	var out mergebot.BuildEvent
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode build event: %v", err)
	}
	return out
}

// specNamed is the named targets of each push of a staging, by push: the column named that
// SecondRunBuild's migration 20261231193953_merge_bot_named_runs adds. The query reads it through
// to_jsonb, so it also runs at a head without the column, where no push names targets.
func specNamed(h *mergeBotRuntime, s mergebot.Staging) map[int][]string {
	t := h.t
	rows, err := h.database.Pool.Query(t.Context(), `select p.n, coalesce((to_jsonb(p)->'named')::text, '')
		from merge_bot_staging_pushes p where p.repo=$1 and p.staging=$2 order by p.n`, s.Repo, s.ID)
	if err != nil {
		t.Fatalf("read the named targets of staging %s: %v", s.ID, err)
	}
	defer rows.Close()
	named := map[int][]string{}
	for rows.Next() {
		var n int64
		var raw string
		if err := rows.Scan(&n, &raw); err != nil {
			t.Fatalf("read the named targets of staging %s: %v", s.ID, err)
		}
		var targets []string
		if raw == "" || raw == "null" {
			continue
		}
		if err := json.Unmarshal([]byte(raw), &targets); err != nil {
			t.Fatalf("decode the named targets %s of staging %s push %d: %v", raw, s.ID, n, err)
		}
		named[int(n)] = targets
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the named targets of staging %s: %v", s.ID, err)
	}
	return named
}

// specRun is one rehearsal: the runtime, its GitHub faults and its build-service answers. watch,
// when set, runs at each poll of wait.
type specRun struct {
	h      *mergeBotRuntime
	github *specGitHub
	builds *specBuilds
	watch  func()
}

// wait polls until holds is true or bound passes, and answers each sent build-service push meanwhile.
func (r *specRun) wait(bound time.Duration, holds func() bool) bool {
	return testwait.Holds(bound, specPoll, func() bool {
		r.h.alive()
		r.builds.respond()
		if r.watch != nil {
			r.watch()
		}
		return holds()
	})
}

// firstStaging waits for the first build-service staging of #1, #2 and #3 to send its push. It
// answers nothing, so that a fault can be planted before the group's result.
func (r *specRun) firstStaging() mergebot.Staging {
	first, found := r.awaitFirstStaging()
	if !found {
		r.h.t.Fatalf("want a build-service staging of #1, #2 and #3 in land mode with its push sent, within 3 minutes: %v; stagings %v",
			specSummary([]mergebot.Staging{first}), specSummary(r.h.stagings()))
	}
	return first
}

// awaitFirstStaging is firstStaging, which reports a group that never staged in place of stopping.
// It first lets the staging step that startMergeBotRuntime holds run, once the bot's group holds
// every visible pull request (releaseWholeGroup): without the hold the bot can stage part first.
func (r *specRun) awaitFirstStaging() (mergebot.Staging, bool) {
	h := r.h
	h.releaseWholeGroup()
	var first mergebot.Staging
	found := testwait.Holds(3*time.Minute, specPoll, func() bool {
		h.alive()
		for _, s := range h.stagings() {
			if s.Tester == mergebot.TesterBuild && s.SHA != "" && len(s.Members) == 3 && len(s.Pushes) > 0 && !s.Pushes[0].SentAt.IsZero() {
				first = s
				return true
			}
		}
		return false
	})
	return first, found && first.StartedMode == mergebot.ModeLand && first.EndedAt.IsZero() && slices.Equal(specNumbers(first), []int{1, 2, 3})
}

// latest is the staging's row as it is now.
func (r *specRun) latest(s mergebot.Staging) mergebot.Staging {
	for _, row := range r.h.stagings() {
		if row.ID == s.ID {
			return row
		}
	}
	return s
}

// plantBeforeThePass makes GitHub answer answer for number's mergeable from now on, while the
// group's build runs, and waits for the window to be told so: it asks the window to read the pull
// request again, and waits for an answer GitHub gave with the planted value.
func (r *specRun) plantBeforeThePass(number int, answer string) {
	h := r.h
	r.github.plant(number, answer, false)
	h.publishPullAction(r.pull(number), "edited")
	h.wakeWindow()
	stored := testwait.Holds(time.Minute, specPoll, func() bool {
		h.alive()
		return !r.github.servedAt(number).IsZero() && r.storedConflict(number) != "MERGEABLE"
	})
	if r.github.servedAt(number).IsZero() {
		h.t.Fatalf("no GraphQL answer named #%d within a minute of its edit: the planted %s reached no read", number, answer)
	}
	if !stored {
		h.t.Logf("the window still stores #%d's conflict answer as MERGEABLE a minute after GitHub answered %s", number, answer)
	}
}

// storedConflict is the window's stored conflict answer of number, or the read's error.
func (r *specRun) storedConflict(number int) string {
	var conflict string
	if err := r.h.database.Pool.QueryRow(r.h.t.Context(), `select coalesce(github_readiness->>'conflict', '') from pull_request_window_facts
		where lower(repo)=lower($1) and number=$2`, runtimeRepo, number).Scan(&conflict); err != nil {
		return "error: " + err.Error()
	}
	return conflict
}

func (r *specRun) pull(number int) runtimePull {
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	return r.h.pulls[number-1]
}

// took reports whether number merged and GitHub's record holds the merge call it took. The stand-in
// marks a pull request merged before it records the call, so a wait on Merged alone can end while
// the call is not yet in the record.
func (r *specRun) took(number int) bool {
	return r.pull(number).Merged && slices.ContainsFunc(r.puts(number), func(c runtimeHTTP) bool { return c.Status == http.StatusOK })
}

// puts is GitHub's record of the merge calls of number, in order.
func (r *specRun) puts(number int) []runtimeHTTP {
	want := fmt.Sprintf("%s/pulls/%d/merge", runtimeRepoPath, number)
	var calls []runtimeHTTP
	for _, call := range r.h.recorder.all() {
		if call.Method == http.MethodPut && strings.SplitN(call.URL, "?", 2)[0] == want {
			calls = append(calls, call)
		}
	}
	return calls
}

// mergedAt reports whether GitHub merged number at head on a merge call.
func (r *specRun) mergedAt(number int, head string) bool {
	for _, call := range r.puts(number) {
		var request struct {
			SHA string `json:"sha"`
		}
		if call.Status == http.StatusOK && json.Unmarshal([]byte(call.Body), &request) == nil && request.SHA == head {
			return true
		}
	}
	p := r.pull(number)
	return p.Merged && p.Head == head
}

// awaitPut waits until number's nth merge call, at most bound after from, and gives it.
func (r *specRun) awaitPut(number, nth int, from time.Time, bound time.Duration) (runtimeHTTP, bool) {
	var got runtimeHTTP
	ok := r.wait(time.Until(from.Add(bound)), func() bool {
		calls := r.puts(number)
		if len(calls) >= nth {
			got = calls[nth-1]
			return true
		}
		return false
	})
	return got, ok
}

// specThen is a wait's bound after an awaited call: bound when it came, and a short look otherwise.
func specThen(came bool, bound time.Duration) time.Duration {
	if came {
		return bound
	}
	return 15 * time.Second
}

// departures is each recorded departure of number.
func (r *specRun) departures(number int) []mergebot.StagingLeftTold {
	h := r.h
	days := []time.Time{h.day}
	if today := time.Now().UTC().Truncate(24 * time.Hour); !today.Equal(h.day) {
		days = append(days, today)
	}
	var out []mergebot.StagingLeftTold
	for _, day := range days {
		rows, err := mergebotstore.New(h.database.Pool).DayStagingLeft(h.t.Context(), runtimeRepo, day)
		if err != nil {
			h.t.Fatalf("read the departures of %s: %v", day.Format(time.DateOnly), err)
		}
		for _, row := range rows {
			if row.Number == number {
				out = append(out, row)
			}
		}
	}
	return out
}

// departuresWith is each departure of number at head, for reason, or for any reason when it is "".
func (r *specRun) departuresWith(number int, head, reason string) []mergebot.StagingLeftTold {
	var out []mergebot.StagingLeftTold
	for _, left := range r.departures(number) {
		if left.Head == head && (reason == "" || left.Reason == reason) {
			out = append(out, left)
		}
	}
	return out
}

// restaged is each staging started after the given one that holds exactly numbers.
func (r *specRun) restaged(after mergebot.Staging, numbers ...int) []string {
	var found []string
	for _, s := range r.h.stagings() {
		if s.ID != after.ID && s.StartedAt.After(after.StartedAt) && slices.Equal(specNumbers(s), numbers) {
			found = append(found, s.ID.String())
		}
	}
	return found
}

// issueComments is the merge bot's comments on a Dispatch issue, oldest first.
func (r *specRun) issueComments(key string) []string {
	h := r.h
	rows, err := h.database.Pool.Query(h.t.Context(), `select body from comments where issue_key=$1 and author->>'id'='merge-bot' order by created_at`, key)
	if err != nil {
		h.t.Fatalf("read the merge bot's comments on %s: %v", key, err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		h.t.Fatalf("read the merge bot's comments on %s: %v", key, err)
	}
	return bodies
}

// postedOnPull is each check run Dispatch created or changed on one of heads, and each comment it
// wrote on pull request number, whose text one of patterns matches. The merge window's own check
// run (specWindowCheck) tells nothing for the merge bot and does not count.
func (r *specRun) postedOnPull(number int, heads []string, patterns ...string) []string {
	headOf, nameOf := map[int64]string{}, map[int64]string{}
	var found []string
	comments := fmt.Sprintf("%s/issues/%d/comments", runtimeRepoPath, number)
	for _, call := range r.h.recorder.all() {
		path := strings.SplitN(call.URL, "?", 2)[0]
		switch {
		case call.Method == http.MethodPost && path == runtimeRepoPath+"/check-runs":
			var created, asked runtimeCheck
			askedOK := json.Unmarshal([]byte(call.Body), &asked) == nil
			if json.Unmarshal([]byte(call.Answer), &created) == nil {
				headOf[created.ID], nameOf[created.ID] = created.Head, created.Name
				if created.Name == "" {
					nameOf[created.ID] = asked.Name
				}
			}
			if askedOK && asked.Name != specWindowCheck && slices.Contains(heads, asked.Head) && len(specMentioning([]string{call.Body}, patterns...)) > 0 {
				found = append(found, "check run: "+call.Body)
			}
		case call.Method == http.MethodPatch && strings.HasPrefix(path, runtimeRepoPath+"/check-runs/"):
			id, err := strconv.ParseInt(strings.TrimPrefix(path, runtimeRepoPath+"/check-runs/"), 10, 64)
			if err == nil && nameOf[id] != specWindowCheck && slices.Contains(heads, headOf[id]) && len(specMentioning([]string{call.Body}, patterns...)) > 0 {
				found = append(found, "check run change: "+call.Body)
			}
		case call.Method == http.MethodPost && path == comments:
			if len(specMentioning([]string{call.Body}, patterns...)) > 0 {
				found = append(found, "comment: "+call.Body)
			}
		}
	}
	return found
}

// checkRunBodies is each write of a check run that Dispatch created on head, in order, for an
// assertion's observation: the POST that created the run and each PATCH of it, as "METHOD time body",
// so a result that a later PATCH replaced does not read as the last word.
func (r *specRun) checkRunBodies(head string) []string {
	var bodies []string
	checks := runtimeRepoPath + "/check-runs"
	ids := map[string]bool{}
	for _, call := range r.h.recorder.all() {
		path := strings.SplitN(call.URL, "?", 2)[0]
		var asked, created runtimeCheck
		switch {
		case call.Method == http.MethodPost && path == checks && json.Unmarshal([]byte(call.Body), &asked) == nil && asked.Head == head:
			if json.Unmarshal([]byte(call.Answer), &created) == nil && created.ID != 0 {
				ids[strconv.FormatInt(created.ID, 10)] = true
			}
		case call.Method == http.MethodPatch && ids[strings.TrimPrefix(path, checks+"/")]:
		default:
			continue
		}
		bodies = append(bodies, call.Method+" "+call.At.UTC().Format(time.RFC3339Nano)+" "+call.Body)
	}
	return bodies
}

// specLogLine is one JSON line of Dispatch's log.
type specLogLine struct {
	At                     time.Time
	Severity, Message, Raw string
	Fields                 map[string]any
}

func (r *specRun) logLines() []specLogLine {
	var lines []specLogLine
	for _, p := range r.h.processes {
		for text := range strings.SplitSeq(p.Output.String(), "\n") {
			if line, ok := specParseLogLine(text); ok {
				lines = append(lines, line)
			}
		}
	}
	return lines
}

// specParseLogLine reads one JSON line of Dispatch's log; ok is false for a line that is not JSON.
func specParseLogLine(text string) (specLogLine, bool) {
	var fields map[string]any
	if json.Unmarshal([]byte(text), &fields) != nil {
		return specLogLine{}, false
	}
	line := specLogLine{Raw: text, Fields: fields}
	line.Severity, _ = fields["severity"].(string)
	line.Message, _ = fields["message"].(string)
	if at, ok := fields["time"].(string); ok {
		line.At, _ = time.Parse(time.RFC3339Nano, at)
	}
	return line, true
}

// names reports whether the line names pull request number: a number attribute of a pull request
// key, or "#<number>" in a text attribute.
func (l specLogLine) names(number int) bool {
	tag := fmt.Sprintf("#%d", number)
	for key, value := range l.Fields {
		switch v := value.(type) {
		case float64:
			if v == float64(number) && slices.Contains([]string{"number", "pull_request", "pull", "pr", "member"}, key) {
				return true
			}
		case string:
			if specHasTag(v, tag) {
				return true
			}
		}
	}
	return false
}

func (l specLogLine) warns() bool {
	severity := strings.ToUpper(l.Severity)
	return severity == "WARN" || severity == "WARNING"
}

func (l specLogLine) errs() bool {
	return strings.ToUpper(l.Severity) == "ERROR"
}

// specPagers are the log lines the pager pages on (theorem-labs/agent-infra#27844,
// monitoring/mergebotlanding.go): the JSON severity and the exact message, one policy each.
var specPagers = []struct{ Severity, Message string }{
	{"WARNING", "dispatch: merge bot: landing stands still"},
	{"ERROR", "dispatch: merge bot: a merge gave an untested tree"},
}

// pages reports whether the line is a page: a line the pager matches, by its severity and its exact
// message (specPagers). An attribute page=true pages nothing.
func (l specLogLine) pages() bool {
	for _, p := range specPagers {
		if l.Severity == p.Severity && l.Message == p.Message {
			return true
		}
	}
	return false
}

// TestMergeBotRehearsalSpecPagesMatchThePager checks that the rehearsals count as a page exactly the
// lines the pager matches: each of its two lines pages; page=true alone, the right message at the
// wrong severity, or a longer message does not.
func TestMergeBotRehearsalSpecPagesMatchThePager(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, line string
		pages      bool
	}{
		{"the stand-still WARNING", `{"time":"2027-01-01T02:00:00Z","severity":"WARNING","message":"dispatch: merge bot: landing stands still","repo":"acme/widgets","member":3,"reason":"a fact of #3 cannot be read"}`, true},
		{"the untested-tree ERROR", `{"time":"2027-01-01T02:00:00Z","severity":"ERROR","message":"dispatch: merge bot: a merge gave an untested tree","repo":"acme/widgets","member":2,"commit":"0123abcd"}`, true},
		{"page=true alone", `{"time":"2027-01-01T02:00:00Z","severity":"WARNING","message":"dispatch: merge bot: staging step","member":3,"page":true}`, false},
		{"page=true on an ERROR", `{"time":"2027-01-01T02:00:00Z","severity":"ERROR","message":"dispatch: merge bot: tree differs","member":2,"page":true}`, false},
		{"the stand-still message at INFO", `{"time":"2027-01-01T02:00:00Z","severity":"INFO","message":"dispatch: merge bot: landing stands still","member":3}`, false},
		{"the stand-still message at ERROR", `{"time":"2027-01-01T02:00:00Z","severity":"ERROR","message":"dispatch: merge bot: landing stands still","member":3}`, false},
		{"the untested-tree message at WARNING", `{"time":"2027-01-01T02:00:00Z","severity":"WARNING","message":"dispatch: merge bot: a merge gave an untested tree","member":2}`, false},
		{"a longer message", `{"time":"2027-01-01T02:00:00Z","severity":"WARNING","message":"dispatch: merge bot: landing stands still for #3","member":3}`, false},
	} {
		line, ok := specParseLogLine(tc.line)
		if !ok {
			t.Fatalf("%s: the line is not JSON: %s", tc.name, tc.line)
		}
		if got := line.pages(); got != tc.pages {
			t.Errorf("%s: pages() = %v, want %v: %s", tc.name, got, tc.pages, tc.line)
		}
	}
}

// TestMergeBotRehearsalSpecCheckRunBodiesShowEachPatch checks that the observation of the check runs
// on a head shows each write in order: the POST that created a run and each PATCH of it, so a success
// that a later PATCH replaced cannot read as the last word. A run on another head stays out.
func TestMergeBotRehearsalSpecCheckRunBodiesShowEachPatch(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 1, 20, 45, 22, 0, time.UTC)
	checks := runtimeRepoPath + "/check-runs"
	h := &mergeBotRuntime{}
	for _, call := range []runtimeHTTP{
		{At: at, Method: http.MethodPost, URL: checks, Status: http.StatusCreated,
			Body:   `{"head_sha":"head-2","name":"merge-window","conclusion":"success","output":{"title":"No ready pull request of higher delivery rank conflicts with #2"}}`,
			Answer: `{"id":7,"name":"merge-window","head_sha":"head-2"}`},
		{At: at.Add(time.Second), Method: http.MethodPost, URL: checks, Status: http.StatusCreated,
			Body: `{"head_sha":"head-3","name":"merge-window","conclusion":"success"}`, Answer: `{"id":8,"name":"merge-window","head_sha":"head-3"}`},
		{At: at.Add(7 * time.Second), Method: http.MethodPatch, URL: checks + "/7", Status: http.StatusOK,
			Body: `{"output":{"title":"#2 conflicts with main: GitHub holds it until main is merged in"}}`},
		{At: at.Add(8 * time.Second), Method: http.MethodPatch, URL: checks + "/8", Status: http.StatusOK, Body: `{"conclusion":"failure"}`},
	} {
		h.recorder.add(call)
	}
	got := (&specRun{h: h}).checkRunBodies("head-2")
	if len(got) != 2 || !strings.HasPrefix(got[0], "POST ") || !strings.Contains(got[0], "No ready pull request") ||
		!strings.HasPrefix(got[1], "PATCH ") || !strings.Contains(got[1], "#2 conflicts with main") {
		t.Fatalf("checkRunBodies(head-2) = %q; want the POST that created run 7, then its PATCH, and nothing of head-3's run 8", got)
	}
}

// specHasTag reports whether text holds tag, as "#2", not followed by another digit.
func specHasTag(text, tag string) bool {
	for rest := text; ; {
		i := strings.Index(rest, tag)
		if i < 0 {
			return false
		}
		rest = rest[i+len(tag):]
		if rest == "" || rest[0] < '0' || rest[0] > '9' {
			return true
		}
	}
}

// specMentioning is each text that one of patterns, regular expressions, matches in any case.
func specMentioning(texts []string, patterns ...string) []string {
	compiled := make([]*regexp.Regexp, len(patterns))
	for i, pattern := range patterns {
		compiled[i] = regexp.MustCompile("(?i)" + pattern)
	}
	var found []string
	for _, text := range texts {
		if slices.ContainsFunc(compiled, func(re *regexp.Regexp) bool { return re.MatchString(text) }) {
			found = append(found, text)
		}
	}
	return found
}

func specNumbers(s mergebot.Staging) []int {
	numbers := make([]int, len(s.Members))
	for i, m := range s.Members {
		numbers[i] = m.Number
	}
	slices.Sort(numbers)
	return numbers
}

// specSummary describes stagings for an assertion's observation.
func specSummary(rows []mergebot.Staging) []string {
	out := make([]string, len(rows))
	for i, s := range rows {
		heads := make([]string, len(s.Members))
		for j, m := range s.Members {
			heads[j] = fmt.Sprintf("#%d@%.8s", m.Number, m.Head)
		}
		pushes := make([]string, len(s.Pushes))
		for j, p := range s.Pushes {
			pushes[j] = fmt.Sprintf("%d:%s sent=%t", p.N, p.Reason, !p.SentAt.IsZero())
		}
		out[i] = fmt.Sprintf("%s members=%v base=%.8s started=%s ended=%s verdict=%q pushes=%v", s.ID, heads, s.BaseSHA,
			s.StartedAt.Format(time.RFC3339), s.EndedAt.Format(time.RFC3339), s.Verdict, pushes)
	}
	return out
}

// specHolds reports whether the staging holds number at head.
func specHolds(s mergebot.Staging, number int, head string) bool {
	return slices.ContainsFunc(s.Members, func(m mergebot.Member) bool { return m.Number == number && m.Head == head })
}

// layersAbove is each pull request of the stand-in stacked on number, directly or on a layer above
// it, lowest first.
func (r *specRun) layersAbove(number int) []int {
	h := r.h
	h.mu.Lock()
	pulls := slices.Clone(h.pulls)
	h.mu.Unlock()
	var layers []int
	for below := []int{number}; len(below) > 0; {
		ref := h.headRef(below[0])
		below = below[1:]
		for _, p := range pulls {
			if p.BaseRef == ref && !slices.Contains(layers, p.Number) {
				layers = append(layers, p.Number)
				below = append(below, p.Number)
			}
		}
	}
	return layers
}

// specEnv is the value of the setting name that the Dispatch process was started with.
func specEnv(p *dispatchProcess, name string) (string, bool) {
	for _, entry := range p.Cmd.Env {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value, true
		}
	}
	return "", false
}

// seedMainRecord makes main's failure document, the project document whose id the harness gives
// Dispatch as DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT, and reads it back, so that the bot can write
// main's record and the rehearsal can read it. The rows make the document and its first version;
// its live text, which the text read and the bot's writer use, is the document's update log, which
// the rehearsal appends as compaction_sweep_test does. It gives the id.
func (r *specRun) seedMainRecord() string {
	h := r.h
	t := h.t
	id, set := specEnv(h.process, "DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT")
	if !set || id == "" {
		t.Fatalf("Dispatch was started with no DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT, so the run has no main record to read")
	}
	if _, err := h.database.Pool.Exec(t.Context(), `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'ACME', 'merge-bot-main-failures', 'merge-bot-main-failures.md', 'doc', '{"kind":"user","id":"alice"}')`, id); err != nil {
		t.Fatalf("seed main's failure document %s: %v", id, err)
	}
	if _, err := h.database.Pool.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, $2)`, id, specMainRecordSeed+"\n"); err != nil {
		t.Fatalf("seed main's failure document %s: %v", id, err)
	}
	tree, err := pmdoc.Parse(specMainRecordSeed + "\n")
	if err != nil {
		t.Fatalf("parse the seed of main's failure document: %v", err)
	}
	document := crdt.New()
	fragment := document.GetXmlFragment("prosemirror")
	before := document.StateVector()
	if err := document.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write the seed of main's failure document: %v", err)
	}
	if _, err := docs.NewPgVersioned(h.database).AppendUpdate(t.Context(), id, crdt.EncodeStateAsUpdateV1(document, before)); err != nil {
		t.Fatalf("append the seed text of main's failure document %s: %v", id, err)
	}
	text, err := h.process.tryDocumentText(t.Context(), id)
	if err != nil || !strings.Contains(text, specMainRecordSeed) {
		t.Fatalf("main's failure document %s does not read back as seeded, so the run cannot read main's record: %v %q", id, err, text)
	}
	return id
}

// specRecordRows is each table row of main's record that names target and owner.
func specRecordRows(text, target, owner string) []string {
	var rows []string
	for line := range strings.Lines(text) {
		if strings.HasPrefix(strings.TrimSpace(line), "|") && strings.Contains(line, target) && regexp.MustCompile(`\b`+regexp.QuoteMeta(owner)+`\b`).MatchString(line) {
			rows = append(rows, strings.TrimSpace(line))
		}
	}
	return rows
}

// trees is main's tree after number's merge and the tree of number's staging commit, each empty
// where it cannot be read, with what could not be read.
func (r *specRun) trees(s mergebot.Staging, number int) (merged, tested string, unread []string) {
	h := r.h
	if p := r.pull(number); !p.Merged || p.MergeCommit == "" {
		unread = append(unread, fmt.Sprintf("#%d has no merge commit: %+v", number, p))
	} else if tree, err := h.bareGit("rev-parse", p.MergeCommit+"^{tree}"); err != nil {
		unread = append(unread, fmt.Sprintf("the tree of #%d's merge %s: %v", number, p.MergeCommit, err))
	} else {
		merged = tree
	}
	i := slices.IndexFunc(s.Members, func(m mergebot.Member) bool { return m.Number == number })
	if i < 0 || i >= len(s.Commits) {
		unread = append(unread, fmt.Sprintf("staging %s holds no staging commit of #%d: members %v, commits %v", s.ID, number, specNumbers(s), s.Commits))
	} else if tree, err := h.bareGit("rev-parse", s.Commits[i]+"^{tree}"); err != nil {
		unread = append(unread, fmt.Sprintf("the tree of #%d's staging commit %s: %v", number, s.Commits[i], err))
	} else {
		tested = tree
	}
	return merged, tested, unread
}

// specShort is the first 8 characters of a git id, as a log line or a tell may abbreviate it.
func specShort(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
