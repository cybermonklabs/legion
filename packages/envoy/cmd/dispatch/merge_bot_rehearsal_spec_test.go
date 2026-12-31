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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Rehearsals 1b, 1c and 1d of the merge bot's takeover (INFRA-7964) on the runtime harness's GitHub
// stand-in. Each asserts what spec R5 (no eviction) and plan task t-landing-wait say the bot does,
// not what it does today. At a head without the landing change (t-landing-wait) and without
// SecondRunBuild's second run and hold, the spec's assertions fail by name, and the assertions that
// today's code already meets pass. A fault (-rehearsal-spec-fault, rehearsalSpecFaults) makes one
// assertion that passes today fail, so each rehearsal is shown able to fail. The faults need no
// source overlay, so they run under Bazel.

var mergeBotRehearsalSpecFault = flag.String("rehearsal-spec-fault", os.Getenv("LEGION_MERGE_BOT_REHEARSAL_SPEC_FAULT"),
	"plant one fault of a merge-bot spec rehearsal (see rehearsalSpecFaults)")

const (
	specTest1b = "TestMergeBotRehearsal1bHeldToldAndRunAgainAtItsFix"
	specTest1c = "TestMergeBotRehearsal1cUnknownAndRefusedMerges"
	specTest1d = "TestMergeBotRehearsal1dSilentMemberWarnsAndPages"
	// specTarget is the test target of the build-service reports the rehearsals give.
	specTarget = "//pkg:x_test"
	specPoll   = 500 * time.Millisecond
	// specAlways refuses every merge call of a member.
	specAlways = 1 << 30
	// The bounds of "about a minute" between an UNKNOWN answer, or a 405, and the next merge call.
	specMinuteLow  = 50 * time.Second
	specMinuteHigh = 150 * time.Second
)

// specTargetPattern matches specTarget in a tell (specMentioning).
var specTargetPattern = regexp.QuoteMeta(specTarget)

// rehearsalSpecFaults are the faults a spec rehearsal plants, each with its test, its case and the
// assertion that passes today and must fail under the fault.
var rehearsalSpecFaults = map[string]struct{ Test, Case, Fails string }{
	// The failing test is not planted: the group passes, and #2 merges at the head that held it.
	"1b-no-failure": {specTest1b, "", "old-head-never-merged"},
	// GitHub never answers CONFLICTING for #2, so the bot calls the merge of #2.
	"1c-iv-no-conflict": {specTest1c, "iv-conflicting", "no-merge-call-for-the-conflicting-member"},
	// GitHub refuses each merge call of #2, so #2 does not land beside the silent #3.
	"1d-refuse-2": {specTest1d, "", "earlier-members-land-while-3-is-silent"},
}

// specRehearsalStart skips a case that the planted fault is not for, and stops a run that cannot
// rehearse: a skip without the database would read as a pass.
func specRehearsalStart(t *testing.T, test, scenario string) string {
	t.Helper()
	if *mergeBotRuntimeControl != "" {
		t.Skipf("the spec rehearsals plant their faults with -rehearsal-spec-fault, not -control %s", *mergeBotRuntimeControl)
	}
	fault := *mergeBotRehearsalSpecFault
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

// TestMergeBotRehearsal1bHeldToldAndRunAgainAtItsFix is rehearsal 1b under spec R5 (no eviction):
// #2 carries a failing test. Its owner is told on the linked issue and on the pull request, naming
// the test; the failed tests run once more at the same staging commit; #2 is not evicted and the
// group waits, so nothing merges before the fix. The fix push builds the group again on the same
// base with #2's new head, runs the failed tests, and the whole group lands; #2's old head never
// merges.
func TestMergeBotRehearsal1bHeldToldAndRunAgainAtItsFix(t *testing.T) {
	t.Parallel()
	fault := specRehearsalStart(t, specTest1b, "")
	github := newSpecGitHub()
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "rehearsal-1b", BuildService: true, GitHub: github.serve})
	r := &specRun{h: h, github: github}
	old := r.pull(2).Head
	r.builds = &specBuilds{h: h, answered: map[string]bool{}, fails: func(s mergebot.Staging) bool {
		return fault != "1b-no-failure" && slices.ContainsFunc(s.Members, func(m mergebot.Member) bool { return m.Number == 2 && m.Head == old })
	}}
	const check = "rehearsal-1b"
	first := r.firstStaging()
	told := func() []string { return specMentioning(r.issueComments("ACME-2"), specTargetPattern) }
	r.wait(4*time.Minute, func() bool {
		return len(told()) > 0 || len(r.departures(2)) > 0 || !r.latest(first).EndedAt.IsZero()
	})
	if fault == "" {
		// Under R5 the group waits for the fix: a minute shows whether anything of it merges, or a
		// group without #2 starts, before the fix arrives.
		r.wait(time.Minute, func() bool { return false })
	}
	fixAt := time.Now().UTC()
	main, _ := h.bareGit("rev-parse", "refs/heads/main")
	var evicted []mergebot.StagingLeftTold
	for _, left := range r.departures(2) {
		if left.Head == old && slices.Contains([]string{mergebot.LeftOwnFailure, mergebot.LeftFailedAlone, mergebot.LeftUnknown, mergebot.LeftStalled}, left.Reason) {
			evicted = append(evicted, left)
		}
	}
	h.expect("member-2-held-not-evicted", check, nil, len(evicted) == 0, evicted)
	var without []mergebot.Staging
	for _, s := range h.stagings() {
		if s.ID != first.ID && !slices.ContainsFunc(s.Members, func(m mergebot.Member) bool { return m.Number == 2 }) {
			without = append(without, s)
		}
	}
	h.expect("others-wait-for-the-fix", check, nil, len(without) == 0 && main == first.BaseSHA,
		map[string]any{"stagings_without_2": specSummary(without), "main": main, "group_base": first.BaseSHA})
	h.expect("owner-told-on-the-issue-naming-the-test", check, []string{"1b-no-failure"}, len(told()) > 0, r.issueComments("ACME-2"))
	onPull := r.postedOnPull(2, []string{old}, specTargetPattern)
	h.expect("owner-told-on-the-pull-request-naming-the-test", check, []string{"1b-no-failure"}, len(onPull) > 0,
		map[string]any{"matching": onPull, "bot_posts_on_old_head": r.checkRunBodies(old)})
	named := specNamed(h, first)
	var again []int
	for n, targets := range named {
		if n > 1 && slices.Contains(targets, specTarget) {
			again = append(again, n)
		}
	}
	h.expect("failed-tests-run-once-more-at-the-same-commit", check, nil, len(again) > 0,
		map[string]any{"group": specSummary([]mergebot.Staging{r.latest(first)}), "named": named})
	if fault != "" {
		h.expect("old-head-never-merged", check, []string{"1b-no-failure"}, !r.mergedAt(2, old), r.puts(2))
		return
	}
	fix := r.fixPush(2)
	t.Logf("pushed #2's fix %s at %s", fix, fixAt.Format(time.RFC3339))
	r.wait(6*time.Minute, func() bool {
		p2 := r.pull(2)
		return r.pull(1).Merged && p2.Merged && p2.Head == fix && r.pull(3).Merged
	})
	var fixed []mergebot.Staging
	var rerun, sameBase []string
	for _, s := range h.stagings() {
		if !slices.ContainsFunc(s.Members, func(m mergebot.Member) bool { return m.Number == 2 && m.Head == fix }) {
			continue
		}
		fixed = append(fixed, s)
		for n, targets := range specNamed(h, s) {
			if slices.Contains(targets, specTarget) {
				rerun = append(rerun, fmt.Sprintf("%s/%d %v", s.ID, n, targets))
			}
		}
		if s.BaseSHA == first.BaseSHA && slices.Equal(specNumbers(s), []int{1, 2, 3}) {
			sameBase = append(sameBase, s.ID.String())
		}
	}
	h.expect("fix-runs-the-failed-tests", check, nil, len(rerun) > 0, map[string]any{"stagings_with_the_fix": specSummary(fixed), "named_runs": rerun})
	h.expect("fix-staging-holds-the-group-on-the-same-base", check, nil, len(sameBase) > 0,
		map[string]any{"stagings_with_the_fix": specSummary(fixed), "group_base": first.BaseSHA})
	p1, p2, p3 := r.pull(1), r.pull(2), r.pull(3)
	since := fixAt.Truncate(time.Second)
	h.expect("group-lands-with-the-fix", check, nil, p1.Merged && p2.Merged && p3.Merged && p2.Head == fix && !p1.MergedAt.Before(since) && !p3.MergedAt.Before(since),
		map[string]any{"fix_at": fixAt, "pulls": []runtimePull{p1, p2, p3}})
	h.expect("fix-lands", check, nil, p2.Merged && p2.Head == fix, p2)
	h.expect("others-land", check, nil, p1.Merged && p3.Merged, []runtimePull{p1, p3})
	h.expect("old-head-never-merged", check, []string{"1b-no-failure"}, !r.mergedAt(2, old), r.puts(2))
}

// specCase1c is one case of rehearsal 1c: GitHub answers answer for member's mergeable, from the
// first read after #1 merged (afterFirst) or from before the group's build result, and refuses
// member's first refuse merge calls with a 405.
type specCase1c struct {
	name       string
	member     int
	answer     string
	afterFirst bool
	refuse     int
}

// TestMergeBotRehearsal1cUnknownAndRefusedMerges is rehearsal 1c, plan task t-landing-wait (1) to
// (4): for the next unit of a landing, UNKNOWN is a reason to wait a minute and then call the
// merge; a 405 while UNKNOWN gets one more call a minute later; a second refusal makes the member
// leave as not ready, with its reason on the pull request, in the log and on the linked issue, and
// the rest staged again; CONFLICTING makes the member leave before any call; a later member's
// UNKNOWN holds no earlier unit. Times come from the stand-in's record of GitHub calls.
func TestMergeBotRehearsal1cUnknownAndRefusedMerges(t *testing.T) {
	t.Parallel()
	for _, c := range []specCase1c{
		{name: "i-unknown", member: 2, answer: "UNKNOWN", afterFirst: true},
		{name: "ii-unknown-405-once", member: 2, answer: "UNKNOWN", afterFirst: true, refuse: 1},
		{name: "iii-unknown-405-twice", member: 2, answer: "UNKNOWN", afterFirst: true, refuse: specAlways},
		{name: "iv-conflicting", member: 2, answer: "CONFLICTING", afterFirst: true},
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
	if c.afterFirst && fault == "" {
		github.plant(c.member, c.answer, true)
	}
	if c.refuse > 0 {
		github.refuseMerges(c.member, c.refuse)
	}
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "rehearsal-1c-" + c.name, BuildService: true, GitHub: github.serve})
	r := &specRun{h: h, github: github}
	r.builds = &specBuilds{h: h, answered: map[string]bool{}, fails: func(mergebot.Staging) bool { return false }}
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
	if !r.wait(3*time.Minute, func() bool { return r.pull(1).Merged }) {
		t.Fatalf("#1 did not merge within 3 minutes of the build pass, so the landing never reached #%d: merge calls of #1 %+v", c.member, r.puts(1))
	}
	head := r.pull(c.member).Head
	var planted time.Time
	if fault == "" {
		r.wait(time.Minute, func() bool { return !github.servedAt(c.member).IsZero() })
		if planted = github.servedAt(c.member); planted.IsZero() {
			t.Fatalf("no GraphQL answer named #%d within a minute after #1 merged: the planted %s reached no read", c.member, c.answer)
		}
		t.Logf("GitHub first answered %s for #%d at %s", c.answer, c.member, planted.Format(time.RFC3339Nano))
	}
	refusal := []string{`not mergeable`, `\b405\b`}
	switch c.name {
	case "i-unknown":
		put, ok := r.awaitPut(2, 1, planted, specMinuteHigh)
		gap := put.At.Sub(planted)
		h.expect("merge-call-about-a-minute-after-unknown", check, nil, ok && gap >= specMinuteLow && gap <= specMinuteHigh,
			map[string]any{"unknown_served_at": planted, "merge_call": put, "found": ok, "gap": gap.String()})
		r.wait(specThen(ok, 3*time.Minute), func() bool { return r.pull(2).Merged && r.pull(3).Merged })
		p2, p3 := r.pull(2), r.pull(3)
		h.expect("member-2-then-3-land", check, nil, p2.Merged && p3.Merged && !p3.MergedAt.Before(p2.MergedAt), []runtimePull{p2, p3})
	case "ii-unknown-405-once", "iii-unknown-405-twice":
		call1, ok1 := r.awaitPut(2, 1, planted, specMinuteHigh)
		gap1 := call1.At.Sub(planted)
		h.expect("first-call-about-a-minute-after-unknown", check, nil, ok1 && call1.Status == http.StatusMethodNotAllowed && gap1 >= specMinuteLow && gap1 <= specMinuteHigh,
			map[string]any{"unknown_served_at": planted, "merge_call": call1, "found": ok1, "gap": gap1.String()})
		call2, ok2 := r.awaitPut(2, 2, call1.At, specMinuteHigh)
		gap2 := call2.At.Sub(call1.At)
		h.expect("second-call-about-a-minute-after-the-405", check, nil, ok1 && ok2 && gap2 >= specMinuteLow && gap2 <= specMinuteHigh,
			map[string]any{"first_call": call1, "second_call": call2, "found": ok2, "gap": gap2.String()})
		if c.name == "ii-unknown-405-once" {
			r.wait(specThen(ok2, 3*time.Minute), func() bool { return r.pull(2).Merged && r.pull(3).Merged })
			h.expect("member-2-merges-at-the-second-call", check, nil, ok2 && call2.Status == http.StatusOK && r.pull(2).Merged,
				map[string]any{"second_call": call2, "pull": r.pull(2)})
			h.expect("member-3-lands", check, nil, r.pull(3).Merged, r.pull(3))
			return
		}
		r.wait(specThen(ok2, 4*time.Minute), func() bool { return len(r.departuresWith(2, head, mergebot.LeftNotReady)) > 0 && r.pull(3).Merged })
		h.expect("exactly-two-merge-calls", check, nil, len(r.puts(2)) == 2, r.puts(2))
		h.expect("member-2-leaves-not-ready", check, nil, len(r.departuresWith(2, head, mergebot.LeftNotReady)) > 0, r.departures(2))
		r.expectReason(check, 2, head, refusal, nil)
		h.expect("rest-staged-again", check, nil, len(r.restaged(first, 3)) > 0, specSummary(h.stagings()))
		h.expect("member-3-lands", check, nil, r.pull(3).Merged, r.pull(3))
		h.expect("member-2-not-merged", check, nil, !r.pull(2).Merged, r.pull(2))
	case "iv-conflicting":
		r.wait(4*time.Minute, func() bool { return r.pull(2).Merged || len(r.departuresWith(2, head, "")) > 0 && r.pull(3).Merged })
		h.expect("no-merge-call-for-the-conflicting-member", check, []string{"1c-iv-no-conflict"}, len(r.puts(2)) == 0, r.puts(2))
		h.expect("member-2-leaves", check, []string{"1c-iv-no-conflict"}, len(r.departuresWith(2, head, "")) > 0, r.departures(2))
		r.expectReason(check, 2, head, []string{`conflict(s|ing)? with`, `\bconflicting\b`}, []string{"1c-iv-no-conflict"})
		h.expect("rest-staged-again", check, []string{"1c-iv-no-conflict"}, len(r.restaged(first, 3)) > 0, specSummary(h.stagings()))
		h.expect("member-3-lands", check, nil, r.pull(3).Merged, r.pull(3))
	default:
		t.Fatalf("no assertions for case %s", c.name)
	}
}

// expectReason checks that number's reason for leaving, a text that one of patterns matches, is on
// its pull request (a check run on head or a comment), in Dispatch's log on a line naming it, and on
// its linked issue.
func (r *specRun) expectReason(check string, number int, head string, patterns, controls []string) {
	h := r.h
	onPull := r.postedOnPull(number, []string{head}, patterns...)
	h.expect("reason-on-the-pull-request", check, controls, len(onPull) > 0,
		map[string]any{"patterns": patterns, "matching": onPull, "bot_posts_on_head": r.checkRunBodies(head)})
	var logged []string
	for _, line := range r.logLines() {
		if line.names(number) && len(specMentioning([]string{line.Raw}, patterns...)) > 0 {
			logged = append(logged, line.Raw)
		}
	}
	h.expect("reason-in-the-log", check, controls, len(logged) > 0, map[string]any{"patterns": patterns, "matching": logged})
	issue := fmt.Sprintf("ACME-%d", number)
	h.expect("reason-on-the-linked-issue", check, controls, len(specMentioning(r.issueComments(issue), patterns...)) > 0,
		map[string]any{"patterns": patterns, "comments": r.issueComments(issue)})
}

// TestMergeBotRehearsal1dSilentMemberWarnsAndPages is rehearsal 1d, plan task t-landing-wait (6):
// GitHub answers each REST read of #3 with a 502 from the group's build result on. #1 and #2 land
// all the same; 10 minutes after the first unanswered read the bot logs WARN naming #3 and pages
// for it, and it pages for it no earlier. The code base has no pager: a page is a log line naming
// the member with the attribute page=true or the word "page" in its message.
func TestMergeBotRehearsal1dSilentMemberWarnsAndPages(t *testing.T) {
	t.Parallel()
	fault := specRehearsalStart(t, specTest1d, "")
	github := newSpecGitHub()
	if fault == "1d-refuse-2" {
		github.refuseMerges(2, specAlways)
	}
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "rehearsal-1d", BuildService: true, GitHub: github.serve})
	r := &specRun{h: h, github: github}
	r.builds = &specBuilds{h: h, answered: map[string]bool{}, fails: func(mergebot.Staging) bool { return false }}
	const check = "rehearsal-1d"
	r.firstStaging()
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
	for _, line := range r.logLines() {
		if !line.names(3) {
			continue
		}
		switch {
		case line.At.Before(from):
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
		}
		if line.pages() {
			paged = append(paged, line.Raw)
		}
	}
	window := map[string]any{"silent_since": silent, "from": from, "to": to}
	h.expect("warn-at-the-10-minute-limit-names-3", check, nil, len(fresh) > 0,
		map[string]any{"window": window, "warn_lines_in_window": warned, "warn_messages_before": slices.Sorted(maps.Keys(before))})
	h.expect("page-at-the-10-minute-limit-names-3", check, nil, len(paged) > 0, map[string]any{"window": window, "page_lines_in_window": paged})
	h.expect("no-page-before-the-limit", check, nil, len(pagedEarly) == 0, pagedEarly)
	h.expect("instrument-member-3-stays-unmerged", check, nil, !r.pull(3).Merged, r.pull(3))
}

// specGitHub plants the rehearsals' GitHub faults through runtimeScenario.GitHub: a mergeable answer
// of one member in GraphQL (from the first read after #1 merged, or at once), 405s for a member's
// merge calls, a 502 for each REST read of a silent member, and the pull request comments that the
// stand-in does not model.
type specGitHub struct {
	mu          sync.Mutex
	plants      map[int]specPlant
	served      map[int]time.Time
	refuse      map[int]int
	refused     map[int]int
	silent      map[int]bool
	silenced    map[int]time.Time
	comments    []specComment
	nextComment int64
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
// of specTarget, or its failure with inputs that only #2 changes.
type specBuilds struct {
	h        *mergeBotRuntime
	fails    func(mergebot.Staging) bool
	answered map[string]bool
}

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
			b.answer(s, push.N, b.fails(s))
		}
	}
}

// answer publishes the run's target reports and records its bound result, as acceptBuildPassForLanding
// does for a pass. A run that names targets (a second run, or the run at a fix) reports those.
func (b *specBuilds) answer(s mergebot.Staging, push int, failed bool) {
	h := b.h
	t := h.t
	ctx := t.Context()
	targets := []string{specTarget}
	if named := specNamed(h, s)[push]; len(named) > 0 {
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
			Targets: []mergebot.FailedTarget{{Label: specTarget, Status: "FAILED", Inputs: []string{"pkg/BUILD.bazel", h.pullFile(2)}, FailedInputKeys: []string{runtimeInputKey}}},
		}}}
		event = specPartsFailed(t, event, targets)
	}
	records := mergebotstore.New(h.database.Pool)
	if err := records.AppendBuildEvent(ctx, event); err != nil {
		t.Fatalf("record the build result %s of %s: %v", result, batch.Run, err)
	}
	if !failed {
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

// specRun is one rehearsal: the runtime, its GitHub faults and its build-service answers.
type specRun struct {
	h      *mergeBotRuntime
	github *specGitHub
	builds *specBuilds
}

// wait polls until holds is true or bound passes, and answers each sent build-service push meanwhile.
func (r *specRun) wait(bound time.Duration, holds func() bool) bool {
	return testwait.Holds(bound, specPoll, func() bool {
		r.h.alive()
		r.builds.respond()
		return holds()
	})
}

// firstStaging waits for the first build-service staging of #1, #2 and #3 to send its push. It
// answers nothing, so that a fault can be planted before the group's result.
func (r *specRun) firstStaging() mergebot.Staging {
	h := r.h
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
	if !found || first.StartedMode != mergebot.ModeLand || !first.EndedAt.IsZero() || !slices.Equal(specNumbers(first), []int{1, 2, 3}) {
		h.t.Fatalf("want a build-service staging of #1, #2 and #3 in land mode with its push sent, within 3 minutes: %v; stagings %v",
			specSummary([]mergebot.Staging{first}), specSummary(h.stagings()))
	}
	return first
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
// wrote on pull request number, whose text one of patterns matches.
func (r *specRun) postedOnPull(number int, heads []string, patterns ...string) []string {
	headOf := map[int64]string{}
	var found []string
	comments := fmt.Sprintf("%s/issues/%d/comments", runtimeRepoPath, number)
	for _, call := range r.h.recorder.all() {
		path := strings.SplitN(call.URL, "?", 2)[0]
		switch {
		case call.Method == http.MethodPost && path == runtimeRepoPath+"/check-runs":
			var created, asked runtimeCheck
			if json.Unmarshal([]byte(call.Answer), &created) == nil {
				headOf[created.ID] = created.Head
			}
			if json.Unmarshal([]byte(call.Body), &asked) == nil && slices.Contains(heads, asked.Head) && len(specMentioning([]string{call.Body}, patterns...)) > 0 {
				found = append(found, "check run: "+call.Body)
			}
		case call.Method == http.MethodPatch && strings.HasPrefix(path, runtimeRepoPath+"/check-runs/"):
			id, err := strconv.ParseInt(strings.TrimPrefix(path, runtimeRepoPath+"/check-runs/"), 10, 64)
			if err == nil && slices.Contains(heads, headOf[id]) && len(specMentioning([]string{call.Body}, patterns...)) > 0 {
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

// checkRunBodies is each check run Dispatch created on head, for an assertion's observation.
func (r *specRun) checkRunBodies(head string) []string {
	var bodies []string
	for _, call := range r.h.recorder.all() {
		var asked runtimeCheck
		if call.Method == http.MethodPost && strings.SplitN(call.URL, "?", 2)[0] == runtimeRepoPath+"/check-runs" &&
			json.Unmarshal([]byte(call.Body), &asked) == nil && asked.Head == head {
			bodies = append(bodies, call.Body)
		}
	}
	return bodies
}

// fixPush pushes a new head of number that changes its file again, with CI and the owner's
// acceptance at that head, as the owner's fix arrives.
func (r *specRun) fixPush(number int) string {
	h := r.h
	t := h.t
	old := r.pull(number)
	head := h.origin.Commit(t, h.work, old.Head, fmt.Sprintf("member %d fixed", number), map[string]string{h.pullFile(number): fmt.Sprintf("fixed %d\n", number)})
	h.mu.Lock()
	h.pulls[number-1].Head = head
	h.runs[int64(200+number)] = runtimeRun{ID: int64(200 + number), SHA: head, Branch: h.headRef(number), Event: "pull_request", Title: "pull request CI",
		Status: "completed", Conclusion: "success", Attempt: 1, PullNumber: number, BaseRef: old.BaseRef, BaseSHA: old.Head}
	fixed := h.pulls[number-1]
	h.mu.Unlock()
	for i, name := range []string{"ci-ok", "pr-title", "private-names"} {
		observation := contracts.CIObservation{Owner: runtimeOwner, Repo: runtimeName, Number: strconv.Itoa(number), SHA: head, CheckName: name,
			CheckRunID: uint64(200 + number*10 + i), Status: "completed", Conclusion: "success", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		if name != "private-names" {
			observation.AppID = contracts.GithubActionsAppID
		}
		if _, err := h.ci.Record(t.Context(), observation); err != nil {
			t.Fatalf("record %s of #%d at its fix %s: %v", name, number, head, err)
		}
	}
	issue := strings.TrimPrefix(h.pullBody(number), "Dispatch: ")
	id := workflowstore.AcceptanceStepID(issue, runtimeRepo, number, head)
	body := runtimeJSON(t, map[string]any{
		"task": contracts.AssigneeAcceptanceTask, "step": contracts.AssigneeAcceptancePlace,
		"kind": contracts.AssigneeAcceptanceKind, "role": contracts.AssigneeAcceptanceRole,
		"generation": contracts.AssigneeAcceptanceGeneration, "result": "passed", "ended_at": time.Now().UTC(),
		"repo": runtimeRepo, "pull_request": number, "end_commit": head,
	})
	answer := h.process.send(t, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+id, string(body), asUser("alice"))
	if answer.status != http.StatusOK {
		t.Fatalf("record alice's acceptance of #%d at its fix %s: HTTP %d: %s", number, head, answer.status, answer.body)
	}
	h.publishPullAction(fixed, "synchronize")
	h.wakeWindow()
	return head
}

// specLogLine is one JSON line of Dispatch's log.
type specLogLine struct {
	At                     time.Time
	Severity, Message, Raw string
	Fields                 map[string]any
}

var specPageWord = regexp.MustCompile(`(?i)\bpag(e|es|ed|ing)\b`)

func (r *specRun) logLines() []specLogLine {
	var lines []specLogLine
	for _, p := range r.h.processes {
		for text := range strings.SplitSeq(p.Output.String(), "\n") {
			var fields map[string]any
			if json.Unmarshal([]byte(text), &fields) != nil {
				continue
			}
			line := specLogLine{Raw: text, Fields: fields}
			line.Severity, _ = fields["severity"].(string)
			line.Message, _ = fields["message"].(string)
			if at, ok := fields["time"].(string); ok {
				line.At, _ = time.Parse(time.RFC3339Nano, at)
			}
			lines = append(lines, line)
		}
	}
	return lines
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

// pages reports whether the line is a page: the attribute page=true, or the word in its message.
func (l specLogLine) pages() bool {
	if page, ok := l.Fields["page"].(bool); ok && page {
		return true
	}
	return specPageWord.MatchString(l.Message)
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
