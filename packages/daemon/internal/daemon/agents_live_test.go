//go:build e2e

// The live proof's driver of a role at two steps of an owner's plan: the owner of an issue gives
// the steps `implementer:a reviewer implementer:a`, and a person reads with the real `dispatch`
// CLI that steps 1 and 3 ran in one agent and step 2 in another. scripts/e2e/agents.sh builds this
// driver with `-tags e2e` and owns the nats-server and the PostgreSQL it runs against.
//
// Nothing of the key's path is stood in for. Dispatch is the real server this checkout builds
// (startHandoffDispatch), on a database of its own on LEGION_TEST_PG_DSN's server. The daemon is
// the whole daemon (run) with dispatch_url at that server, so register_plan reads the plan from
// Dispatch with the daemon's own client, and each step record goes through the daemon's outbox to
// the real route. The issue walks as the package's whole-daemon test of a role at two steps walks
// it (walkRoleTwice, agents_test.go), and the reader of the steps is the same CLI as a person of
// the project (stepRecordsLive).
//
// What is stood in for lies outside the key: GitHub's REST API (stepRecordsGitHub), the Apps'
// tokens, Envoy's listener, and the panes, which the package's fake runtime launches and the
// driver plays.
package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestAgentsLive drives the check role-two-times against one booted daemon and one Dispatch, over
// one issue of one project: the issue walks `implementer:a reviewer implementer:a` through a failed
// review, its steps 1 and 3 one agent and step 2 another.
func TestAgentsLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment (fixtureenv.Live, in newOwnerStepsLive).
	l := newOwnerStepsLive(t, "scripts/e2e/agents.sh", 1)
	twice := l.issues[0].key
	l.note("Dispatch %s (database of its own), project %s mapped to %s, issue %s; daemon at dispatch_url %s",
		l.dispatch.base, l.cfg.Project, liveRepo, twice, l.cfg.DispatchURL)
	l.check("role-two-times", func() {
		l.on(twice)
		l.roleTwiceRead()
	})
}

// roleTwiceRead walks the walk's issue through `implementer:a reviewer implementer:a` and a failed
// review (walkRoleTwice), holds its step records to one key's at steps 1 and 3 (roleTwiceHolds),
// and holds that `dispatch steps --issue <KEY>`, run as the person, prints the agent of each step's
// first run as the records name it: one agent for steps 1 and 3, and another for step 2.
func (l *ownerStepsLive) roleTwiceRead() {
	t := l.t
	t.Helper()
	records := l.walkRoleTwice()
	if err := roleTwiceHolds(l.ownerStepsRig, records); err != nil {
		t.Fatal(err)
	}
	for i, run := range roleTwiceRuns {
		l.note("%s: run %d of step %d names %s in %s", l.key, run.attempt, run.step, records[i].Agent, records[i].Session)
	}
	first := map[int]stepRecordRead{}
	for i, run := range roleTwiceRuns {
		if run.attempt == 1 {
			first[run.step] = records[i]
		}
	}
	l.printedFirstRuns([]stepRecordRead{first[1], first[2], first[3]})
}

// printedFirstRuns runs `dispatch steps --issue <KEY>` as the person until it prints an agent for
// the first run of each of steps 1 to 3, holds each to the agent records names for that step, which
// is the record of its first run, notes what the command printed and answers the three agents.
func (l *ownerStepsLive) printedFirstRuns(records []stepRecordRead) [3]string {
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
			err = printedAgents(printed, &agents)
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
			t.Fatalf("`dispatch steps --issue %s` prints step %d's agent %q, want %q, the record's", l.key, place+1, agents[place], record.Agent)
		}
	}
	l.note("`dispatch steps --issue %s` as the person, exit 0:", l.key)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		l.note("  %s", line)
	}
	return agents
}

// printedAgents fills agents with the agent `dispatch steps` prints for steps 1 to 3, each of kind
// step and attempt 1; the error names a step it prints no line of, or no agent for.
func printedAgents(printed stepsPrinted, agents *[3]string) error {
	for place := range agents {
		agents[place] = ""
		for _, line := range printed.lines {
			if line.kind == "step" && line.step == place+1 && line.attempt == 1 {
				agents[place] = line.agent
			}
		}
		if agents[place] == "" || agents[place] == "-" {
			return fmt.Errorf("no line of step %d names an agent", place+1)
		}
	}
	return nil
}
