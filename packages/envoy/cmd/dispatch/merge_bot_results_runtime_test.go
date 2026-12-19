package main

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// runtimeResultsVerification is ACME-1's Verification document in TestMergeBotResultsReadsRuntime:
// two checks CI proves, c1 of the run lint and c2 of the run go-checks, in the spelling Dispatch
// stores, which the CLI refuses any other text for. Neither names ci-ok, whose runs prove no check
// from contracts.CIOKEvidenceEnd on and which a write may not name.
const runtimeResultsVerification = ":::check{#c1 when=\"before_merge\" negative_control=\"A head whose lint fails.\" ci_check=\"lint\"}\n" +
	"The lint passes at the head.\n:::\n\n" +
	":::check{#c2 when=\"before_merge\" negative_control=\"A head whose build fails.\" ci_check=\"go-checks\"}\n" +
	"The Go checks pass at the head.\n:::\n"

// runtimeResultsLine is the line the merge bot writes for each step that read issues' results,
// and runtimeResultsHeads its count of the heads those reads selected for checks CI proves.
const runtimeResultsLine = "dispatch: merge bot: read the issues' results"

var runtimeResultsHeads = regexp.MustCompile(`ci_heads"?[:=]"?(\d+)`)

// TestMergeBotResultsReadsRuntime is the whole process's proof that the merge bot answers its
// issue's checks CI proves from the window's snapshot: a real envoy-dispatch in print mode, with
// real NATS, the real conflict worker and the real CLI, judges twelve open pull requests of
// ACME-1, whose Verification document holds c1 (lint) and c2 (go-checks). Every pull request's
// lint run passed, and every go-checks run passed but #2's, which failed; neither is a required
// check, so the window and
// Ready take #2 as they take the others. From the first pull request published until a minute
// after the first group the bot records, the GitHub stand-in lists no commit's check runs, a group
// leaves #2 out for its issue's results and none leaves out another pull request for them, and the
// bot's log reads a step whose reads selected the twelve heads a listing would have listed.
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
		t.Skip(storetest.DatabaseURLEnv + " must be set for the whole-process results proof")
	}
	const pulls = 12
	extra := map[int]map[string]string{}
	for number := 1; number <= pulls; number++ {
		conclusion := "success"
		if number == 2 {
			conclusion = "failure"
		}
		extra[number] = map[string]string{"go-checks": conclusion, "lint": "success"}
	}
	h := startMergeBotRuntime(t, "print", runtimeScenario{Name: "results-snapshot", Pulls: pulls, OneIssue: true,
		Verification: runtimeResultsVerification, ExtraChecks: extra}, true)
	records := mergebotstore.New(h.database.Pool)
	t.Cleanup(func() { t.Logf("diag server output:\n%s", h.process.Output.String()) })
	testwait.Until(t, "the first group the bot records", func() (withOutput[string], bool) {
		group, found, err := records.LastGroup(t.Context(), runtimeRepo)
		return readWith(fmt.Sprintf("%+v %t %v", group, found, err), h.process.Output), err == nil && found
	})
	// The readings below are what Dispatch and the conflict worker did through the minute, so both
	// must run through all of it: a process that exits early leaves readings that say nothing of
	// the time after.
	select {
	case <-time.After(time.Minute):
	case <-h.process.Exited:
		t.Fatalf("Dispatch exited within a minute of the first group; its output:\n%s", h.process.Output.String())
	case <-h.worker.Exited:
		t.Fatalf("the conflict worker exited within a minute of the first group; its output:\n%s", h.worker.Output.String())
	case <-t.Context().Done():
		t.Fatal("the test ended within a minute of the first group")
	}

	listed := h.listings()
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
	leftOutTwo := slices.ContainsFunc(groups, func(g mergebot.Group) bool {
		return slices.ContainsFunc(g.LeftOut, func(left mergebot.LeftOut) bool {
			return left.Number == 2 && left.Reason == mergebot.LeftOutIssueResultsNotPassed
		})
	})
	var others []mergebot.LeftOut
	for _, g := range groups {
		for _, left := range g.LeftOut {
			if left.Number != 2 && forResults(left) {
				others = append(others, left)
			}
		}
	}
	most, lines := 0, 0
	for line := range strings.Lines(h.process.Output.String()) {
		if !strings.Contains(line, runtimeResultsLine) {
			continue
		}
		lines++
		if match := runtimeResultsHeads.FindStringSubmatch(line); match != nil {
			if heads, err := strconv.Atoi(match[1]); err == nil {
				most = max(most, heads)
			}
		}
	}
	t.Logf("a minute after the first group: %d listings of a commit's check runs; %d groups, #2 left out for its issue's results in one: %t; "+
		"other pull requests left out for theirs: %v; %d lines of the bot's reads, the most heads one step's reads selected: %d",
		listed, len(groups), leftOutTwo, others, lines, most)
	h.assert("no-check-run-listing", "c-results-snapshot", []string{"results-lists-github"}, listed == 0,
		fmt.Sprintf("%d listings of a commit's check runs", listed))
	h.assert("failed-ci-left-out", "c-results-snapshot", []string{"snapshot-failed-is-pass"}, leftOutTwo, groups)
	h.assert("no-other-left-out-for-results", "c-results-snapshot", nil, len(others) == 0, others)
	h.assert("heads-not-listed-logged", "c-results-snapshot", nil, most >= pulls, fmt.Sprintf("the most heads one step's reads selected: %d", most))
}
