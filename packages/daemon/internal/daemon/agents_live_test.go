//go:build e2e

// scripts/e2e/agents.sh drives the real daemon and Dispatch with four owner plans.
// GitHub and runtime are the driver's fakes; this proves no real pod or model conversation.
package daemon

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAgentsLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, in newOwnerStepsLive).
	// The checks in the order a run runs them. The rig makes one issue for each, and check i walks
	// issue i whichever checks AGENTS_CHECKS selects.
	checks := []struct {
		name string
		read func(*ownerStepsLive)
	}{
		{"role-two-times", (*ownerStepsLive).roleTwiceRead},
		{"second-agent", (*ownerStepsLive).secondAgentRead},
		{"one-key-two-roles", func(l *ownerStepsLive) { l.oneKeyRead(oneKeyPlan, true) }},
		{"control-no-key-on-step-2", func(l *ownerStepsLive) { l.oneKeyRead(oneKeyControlPlan, false) }},
	}
	names := make([]string, len(checks))
	for i, c := range checks {
		names[i] = c.name
	}
	selected := agentsChecksSelected(t, names)
	l := newOwnerStepsLive(t, "scripts/e2e/agents.sh", len(checks))
	keys := make([]string, len(checks))
	for i := range checks {
		keys[i] = l.issues[i].key
	}
	l.note("Dispatch %s (database of its own), project %s mapped to %s, issues %s; daemon at dispatch_url %s",
		l.dispatch.base, l.cfg.Project, liveRepo, strings.Join(keys, ", "), l.cfg.DispatchURL)
	if len(selected) < len(checks) {
		l.note("AGENTS_CHECKS=%q runs %s alone; this run proves no other check", os.Getenv("AGENTS_CHECKS"), strings.Join(selected, ", "))
	}
	for i, c := range checks {
		if slices.Contains(selected, c.name) {
			l.check(c.name, func() { l.on(keys[i]); c.read(l) })
		}
	}
}

// agentsChecksSelected is the names, TestAgentsLive's checks in the order a run runs them, that
// AGENTS_CHECKS selects: all of them where it is unset or empty, else each one a pick of its
// comma-separated list, trimmed, names exactly, in names' order whatever the list's. A pick that
// names no check fails the test before the rig starts, on a line `FAIL check selection: ...` that
// names the pick and every check, printed as check prints its FAIL lines. The package's TestMain
// guard (fixtureenv.Guard) takes out only LEGION_*, GIT_*, JJ_*, GH_*, GITHUB_*, SSH and
// session-store names, so the process holds the operator's value here, before fixtureenv.Live, as
// it does after.
func agentsChecksSelected(t *testing.T, names []string) []string {
	t.Helper()
	filter := os.Getenv("AGENTS_CHECKS")
	if filter == "" {
		return names
	}
	picks := strings.Split(filter, ",")
	for i, pick := range picks {
		picks[i] = strings.TrimSpace(pick)
		if !slices.Contains(names, picks[i]) {
			fmt.Printf("FAIL check selection: AGENTS_CHECKS picks %q, which names no check; the checks are %s\n", picks[i], strings.Join(names, ", "))
			t.FailNow()
		}
	}
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !slices.Contains(picks, name) })
}

func (l *ownerStepsLive) oneKeyRead(steps []string, keyed bool) {
	l.t.Helper()
	records := l.walkOneKey(steps, keyed)
	if err := oneKeyHolds(l.ownerStepsRig, records, keyed); err != nil {
		l.t.Fatal(err)
	}
	for place, record := range records {
		l.note("%s: step %d names %s in %s", l.key, place+1, record.Agent, record.Session)
	}
	l.printedFirstRuns(records)
}

func (l *ownerStepsLive) roleTwiceRead() {
	l.t.Helper()
	records := l.walkRoleTwice()
	if err := roleTwiceHolds(l.ownerStepsRig, records); err != nil {
		l.t.Fatal(err)
	}
	first := map[int]stepRecordRead{}
	for i, run := range roleTwiceRuns {
		l.note("%s: run %d of step %d names %s in %s", l.key, run.attempt, run.step, records[i].Agent, records[i].Session)
		if run.attempt == 1 {
			first[run.step] = records[i]
		}
	}
	l.printedFirstRuns([]stepRecordRead{first[1], first[2], first[3]})
}

func (l *ownerStepsLive) secondAgentRead() {
	l.t.Helper()
	records := l.walkSecondAgent(secondAgentPlan)
	if err := secondAgentHolds(l.ownerStepsRig, records); err != nil {
		l.t.Fatal(err)
	}
	for place, record := range records {
		l.note("%s: step %d names %s in %s", l.key, place+1, record.Agent, record.Session)
	}
	l.printedFirstRuns(records)
}

func (l *ownerStepsLive) printedFirstRuns(records []stepRecordRead) {
	t := l.t
	t.Helper()
	var out string
	var agents [3]string
	for deadline := time.Now().Add(stepRecordsWait); ; time.Sleep(time.Second) {
		var code int
		out, code = l.reads.steps()
		if code != 0 {
			t.Fatalf("`dispatch steps --issue %s` exited %d: %s", l.key, code, out)
		}
		printed, err := parseSteps(l.key, out)
		if err == nil {
			agents, err = printedAgents(printed)
		}
		if err == nil || time.Now().After(deadline) {
			if err != nil {
				t.Fatalf("`dispatch steps --issue %s` printed\n%s\nand %v", l.key, out, err)
			}
			break
		}
	}
	for place, record := range records {
		if agents[place] != record.Agent {
			t.Fatalf("step %d's printed agent %q, want record's %q", place+1, agents[place], record.Agent)
		}
	}
	l.note("`dispatch steps --issue %s` as the person, exit 0:", l.key)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		l.note("  %s", line)
	}
}

// printedAgents is the agent printed on the first run of each of the three steps (findLine): one
// line each on this plan of one task.
func printedAgents(printed stepsPrinted) ([3]string, error) {
	var agents [3]string
	for place := range agents {
		agents[place] = findLine(printed.lines, stepWant{kind: "step", step: place + 1, attempt: 1}).agent
		if agents[place] == "" || agents[place] == "-" {
			return [3]string{}, fmt.Errorf("no line of step %d names an agent", place+1)
		}
	}
	return agents, nil
}
