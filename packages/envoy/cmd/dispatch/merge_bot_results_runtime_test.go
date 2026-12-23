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

const runtimeResultsVerification = ":::check{#c1 when=\"before_merge\" negative_control=\"A head whose lint fails.\" ci_check=\"lint\"}\n" +
	"The lint passes at the head.\n:::\n\n" +
	":::check{#c2 when=\"before_merge\" negative_control=\"A head whose build fails.\" ci_check=\"go-checks\" branches=\"feature-2\"}\n" +
	"The Go checks pass at the head.\n:::\n"

const runtimeResultsLine = "dispatch: merge bot: read the issues' results"

var runtimeResultsHeads = regexp.MustCompile(`ci_heads"?[:=]"?(\d+)`)

const runtimeResultsSteps = 10

func runtimeResultsStepsAfterFirstGroup(output string) int {
	_, after, found := strings.Cut(output, "dispatch: merge bot: recorded the group it would build")
	if !found {
		return 0
	}
	return strings.Count(after, runtimeResultsLine)
}

// TestMergeBotResultsReadsRuntime exercises the snapshot and branch applicability through Dispatch.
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
	const pulls = 12
	extra := map[int]map[string]string{}
	for number := 1; number <= pulls; number++ {
		goChecks, lint := "success", "success"
		if number == 2 || number == 5 {
			goChecks = "failure"
		}
		if number == 3 {
			lint = "failure"
		}
		extra[number] = map[string]string{"go-checks": goChecks, "lint": lint}
	}
	h := startMergeBotRuntime(t, "print", runtimeScenario{Name: "results-snapshot", Pulls: pulls, OneIssue: true,
		Verification: runtimeResultsVerification, ExtraChecks: extra})
	records := mergebotstore.New(h.database.Pool)
	testwait.Until(t, "the first group the bot records", func() (withOutput[string], bool) {
		group, found, err := records.LastGroup(t.Context(), runtimeRepo)
		return readWith(fmt.Sprintf("%+v %t %v", group, found, err), h.process.Output), err == nil && found
	})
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
	leftOutThree := false
	var namedElsewhere, others []mergebot.LeftOut
	for _, g := range groups {
		for _, left := range g.LeftOut {
			if left.Number == 3 && left.Reason == mergebot.LeftOutIssueResultsNotPassed {
				leftOutThree = true
			}
			if left.Number == 5 && forResults(left) {
				namedElsewhere = append(namedElsewhere, left)
			}
			if left.Number != 2 && left.Number != 3 && forResults(left) {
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
	assertApplicability := func(name string, controls []string, ok bool, observed any) {
		t.Helper()
		h.assertions = append(h.assertions, runtimeAssertion{name, "c-results-snapshot", controls, ok, fmt.Sprintf("%+v", observed)})
		if !ok {
			t.Errorf("assertion %s (c-results-snapshot): %v", name, observed)
		}
	}
	t.Logf("%d steps after the first group: %d check-run listings; %d groups, #2 left out: %t, #3 left out: %t, others: %v; %d results lines, most heads: %d",
		runtimeResultsSteps, listed, len(groups), leftOutTwo, leftOutThree, others, lines, most)
	h.assert("no-check-run-listing", "c-results-snapshot", []string{"results-lists-github"}, listed == 0,
		fmt.Sprintf("%d listings of a commit's check runs", listed))
	h.assert("failed-ci-left-out", "c-results-snapshot", []string{"snapshot-failed-is-pass"}, leftOutTwo, groups)
	assertApplicability("results-cli-applies-by-branch", []string{"named-check-everywhere"}, cliMatches, report)
	assertApplicability("named-check-gates-its-branch-alone", []string{"named-check-everywhere"}, len(namedElsewhere) == 0, namedElsewhere)
	h.assert("unnamed-check-gates-unnamed-branches", "c-results-snapshot", []string{"unnamed-check-nowhere"}, leftOutThree, groups)
	h.assert("no-other-left-out-for-results", "c-results-snapshot", nil, len(others) == 0, others)
	h.assert("heads-not-listed-logged", "c-results-snapshot", nil, most >= pulls, fmt.Sprintf("the most heads one step's reads selected: %d", most))
}
