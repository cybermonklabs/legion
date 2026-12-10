//go:build e2e

// scripts/e2e/agents.sh drives the real daemon and Dispatch with four owner plans.
// GitHub and runtime are the driver's fakes; this proves no real pod or model conversation.
package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAgentsLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, in newOwnerStepsLive).
	l := newOwnerStepsLive(t, "scripts/e2e/agents.sh", 4)
	twice, second, keyed, control := l.issues[0].key, l.issues[1].key, l.issues[2].key, l.issues[3].key
	l.note("Dispatch %s (database of its own), project %s mapped to %s, issues %s and %s; daemon at dispatch_url %s",
		l.dispatch.base, l.cfg.Project, liveRepo, twice, second, l.cfg.DispatchURL)
	l.check("role-two-times", func() { l.on(twice); l.roleTwiceRead() })
	l.check("second-agent", func() { l.on(second); l.secondAgentRead() })
	l.check("one-key-two-roles", func() { l.on(keyed); l.oneKeyRead(oneKeyPlan, true) })
	l.check("control-no-key-on-step-2", func() { l.on(control); l.oneKeyRead(oneKeyControlPlan, false) })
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
