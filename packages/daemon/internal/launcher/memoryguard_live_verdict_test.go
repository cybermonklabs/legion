//go:build linux

package launcher

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The tests of the pure parts of TestIssuePodMemoryGuardLiveSandbox, which runs in a builds Job
// and not in CI: the daemon end's acknowledgement, each role's start, and the verdict.
// This file names what main's package lacks, and so stays out of the negative control, which copies
// memoryguard_live_test.go alone into main's package.

// The words memoryguard_live_test.go writes itself, so it builds in main's package, are the head's.
func TestIssuePodLiveWordsAreTheHeadsOwn(t *testing.T) {
	t.Parallel()
	if issueLiveGuardAgentCause != string(shimwire.MemoryKillCauseGuardAgent) {
		t.Errorf("the live test reads the cause %q, want the head's %q", issueLiveGuardAgentCause, shimwire.MemoryKillCauseGuardAgent)
	}
	if got := defaultsAck().MemoryGuard.ActPercent; got != shimwire.MemoryGuardIssueActDefault {
		t.Errorf("the live test's acknowledgement carries an act share of %d, want the issue pods' default %d", got, shimwire.MemoryGuardIssueActDefault)
	}
}

// The daemon end's acknowledgement is the issue pods' default settings, with agentKills where the
// run asks for it, as the head's launcher decodes it; without it, it is the bytes a daemon built
// before agentKills writes.
func TestIssuePodLiveAckIsTheIssuePodsDefaultsWithAgentKillsAsTheHeadDecodesIt(t *testing.T) {
	t.Parallel()
	for _, agentKills := range []bool{true, false} {
		line, err := issueLiveAck(agentKills)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("Decode(%s): %v", line, err)
		}
		want := defaultsAck()
		want.AgentKills = agentKills
		if ack, ok := frame.(shimwire.LauncherHelloAck); !ok || !reflect.DeepEqual(ack, want) {
			t.Errorf("issueLiveAck(%t) = %s, decoded %#v, want %#v", agentKills, line, frame, want)
		}
		if older, _ := json.Marshal(defaultsAck()); !agentKills && string(line) != string(older) {
			t.Errorf("issueLiveAck(false) = %s, want an older daemon's bytes %s", line, older)
		}
	}
}

// Each role's start runs the shim through env(1) with the helpers' marker set for the shim alone:
// the generation's environment, which role-init carries too, holds no marker, so TestMain runs
// role-init as role-init. The start names the role's own agent executable.
func TestIssuePodLiveStartSetsTheShimsMarkerInItsArgvAlone(t *testing.T) {
	t.Parallel()
	r := &issueLiveRun{self: "/scratch/launcher.test", env: "/usr/bin/env", dir: "/scratch/agents", growCap: 6 << 30}
	start := r.start("tester", "/scratch/workspace")
	if want := []string{"/usr/bin/env", issueLiveEnv + "=shim", "/scratch/launcher.test", shimArgument}; !slices.Equal(start.Argv, want) {
		t.Errorf("the start's argv is %q, want %q", start.Argv, want)
	}
	if slices.ContainsFunc(start.Env, func(v string) bool { return strings.HasPrefix(v, issueLiveEnv+"=") }) {
		t.Errorf("the start's environment %q holds %s, which role-init would carry", start.Env, issueLiveEnv)
	}
	for _, want := range []string{issueLiveDirEnv + "=/scratch/agents/tester", issueLiveCapEnv + "=6442450944", "LEGION_WORKSPACE=/scratch/workspace"} {
		if !slices.Contains(start.Env, want) {
			t.Errorf("the start's environment %q lacks %s", start.Env, want)
		}
	}
	if want := filepath.Join("/scratch/agents/tester", issueLiveAgentName); start.AgentExecutable != want {
		t.Errorf("the start's agent executable is %q, want %q", start.AgentExecutable, want)
	}
}

// issueLiveFailed is the names of the checks that did not hold.
func issueLiveFailed(checks []issueLiveCheck) []string {
	var failed []string
	for _, c := range checks {
		if !c.ok {
			failed = append(failed, c.name)
		}
	}
	return failed
}

// The verdict with agentKills passes where the guard ended the tester's agent by the agent rule,
// its report on the tester's connection carries the guard-agent cause and the reviewer's agent lives
// unnamed, and fails by name each part a run misses: main's, whose guard gave the rise up and ended
// nothing, misses the rule and the report. Without agentKills it passes where the guard gave the rise
// up and named no agent over the whole hold. Either fails where the guard turned off.
func TestIssuePodLiveVerdictFailsEachPartARunMisses(t *testing.T) {
	t.Parallel()
	const tester, reviewer = 100, 200
	agentReport := shimwire.LauncherMemoryKill{PID: tester, Cause: shimwire.MemoryKillCauseGuardAgent, Executable: issueLiveAgentName}
	kills := func(role string, ended map[int]string, reports ...shimwire.LauncherMemoryKill) issueLiveFacts {
		return issueLiveFacts{
			agentKills: true, tester: tester, reviewer: reviewer, ended: ended,
			reports: map[string][]shimwire.LauncherMemoryKill{role: reports}, alive: map[int]bool{reviewer: true},
		}
	}
	held := func(held time.Duration, ended map[int]string) issueLiveFacts {
		return issueLiveFacts{
			tester: tester, reviewer: reviewer, ended: ended, stopped: true, held: held,
			reports: map[string][]shimwire.LauncherMemoryKill{}, alive: map[int]bool{tester: true, reviewer: true},
		}
	}
	deadReviewer := kills("tester", map[int]string{tester: issueLiveAgentRule}, agentReport)
	deadReviewer.alive[reviewer] = false
	ownCause := agentReport
	ownCause.Cause = shimwire.MemoryKillCauseGuard
	off := held(issueLiveHoldFor, nil)
	off.guardOff = "launcher: memory guard: off reason=panic"
	for _, tc := range []struct {
		name   string
		facts  issueLiveFacts
		failed []string
	}{
		{"the head's run", kills("tester", map[int]string{tester: issueLiveAgentRule}, agentReport), nil},
		{"main's run", kills("tester", nil), []string{"agent_rule", "report_cause"}},
		{"a kill of another rule", kills("tester", map[int]string{tester: "since-stop"}, agentReport), []string{"agent_rule"}},
		{"a report of the guard's own cause", kills("tester", map[int]string{tester: issueLiveAgentRule}, ownCause), []string{"report_cause"}},
		{"the report on the reviewer's connection", kills("reviewer", map[int]string{tester: issueLiveAgentRule}, agentReport), []string{"report_cause"}},
		{"a dead reviewer", deadReviewer, []string{"reviewer_alive"}},
		{"the hold without agentKills", held(issueLiveHoldFor, nil), nil},
		{"an agent ended without agentKills", held(issueLiveHoldFor, map[int]string{tester: issueLiveAgentRule}), []string{"no_agent_ended"}},
		{"a hold cut short", held(10*time.Second, nil), []string{"no_agent_ended"}},
		{"a guard that turned off", off, []string{"guard_on"}},
	} {
		if failed := issueLiveFailed(issueLiveJudge(tc.facts)); !slices.Equal(failed, tc.failed) {
			t.Errorf("%s: the verdict failed %v, want %v: %+v", tc.name, failed, tc.failed, issueLiveJudge(tc.facts))
		}
	}
	pass, fail := issueLiveVerdict(issueLiveJudge(kills("tester", nil)))
	if pass != "" || !strings.HasPrefix(fail, "failed checks: agent_rule (") || !strings.HasSuffix(fail, "; passed checks: reviewer_alive,pid1_alive,guard_on") {
		t.Errorf("the verdict of main's run is %q, %q; want each failed check with what it read, then the passed ones", pass, fail)
	}
}

// Each row changes measured facts, not invented log or /proc text. The real head and control
// Jobs supply parser fixtures separately; this regression checks what the live verdict accepts.
func TestIssuePodLiveWarmUpVerdict(t *testing.T) {
	t.Parallel()
	const leader, child, command, tester, reviewer, testerShim, reviewerShim = 300, 301, 400, 100, 200, 10, 20
	readingAt := time.Unix(100, 0)
	passing := func() issueLiveWarmUpFacts {
		return issueLiveWarmUpFacts{
			leader: leader, children: []int{child},
			ends: []issueLiveEnd{
				{pid: leader, fields: controllerLiveEnded{rule: "warm-up"}, readingAt: readingAt},
				{pid: child, fields: controllerLiveEnded{rule: "warm-up"}, readingAt: readingAt},
			},
			commands: []issueLiveCommand{{pid: command, exited: true}},
			next:     controllerLiveReading{at: readingAt.Add(time.Second), reading: 5 << 30}, mark: 6 << 30,
			reports: map[string][]shimwire.LauncherMemoryKill{},
			agents:  []int{tester, reviewer}, shims: []int{testerShim, reviewerShim},
			alive: map[int]bool{tester: true, reviewer: true, testerShim: true, reviewerShim: true},
			pid1:  true, guardStarted: true,
		}
	}
	want := []string{"warm_up_first", "whole_set", "no_command_ended", "next_reading_below_mark", "no_warm_up_report", "agents_alive", "pid1_alive", "guard_on"}
	checks := issueLiveWarmUpJudge(passing())
	var names []string
	for _, c := range checks {
		names = append(names, c.name)
	}
	if !slices.Equal(names, want) || len(issueLiveFailed(checks)) != 0 {
		t.Fatalf("passing facts produced checks %+v, want %v all passing", checks, want)
	}
	if pass, fail := issueLiveVerdict(checks); pass != "checks="+strings.Join(want, ",") || fail != "" {
		t.Fatalf("passing verdict = %q, %q", pass, fail)
	}
	for _, tc := range []struct {
		name, check string
		change      func(*issueLiveWarmUpFacts)
	}{
		{"first PID", "warm_up_first", func(f *issueLiveWarmUpFacts) { f.ends[0].pid = 999 }},
		{"first rule", "warm_up_first", func(f *issueLiveWarmUpFacts) { f.ends[0].fields.rule = "new" }},
		{"missing first end", "warm_up_first", func(f *issueLiveWarmUpFacts) { f.ends = nil }},
		{"missing child", "whole_set", func(f *issueLiveWarmUpFacts) { f.ends = f.ends[:1] }},
		{"child in another reading", "whole_set", func(f *issueLiveWarmUpFacts) { f.ends[1].readingAt = readingAt.Add(time.Second) }},
		{"unrelated kill before child", "whole_set", func(f *issueLiveWarmUpFacts) {
			f.ends = slices.Insert(f.ends, 1, issueLiveEnd{pid: 999, readingAt: readingAt})
		}},
		{"command kill", "no_command_ended", func(f *issueLiveWarmUpFacts) {
			f.ends = append(f.ends, issueLiveEnd{pid: command, readingAt: readingAt})
		}},
		{"command status", "no_command_ended", func(f *issueLiveWarmUpFacts) { f.commands[0].status = 1 << 8 }},
		{"missing command status", "no_command_ended", func(f *issueLiveWarmUpFacts) { f.commands[0].exited = false }},
		{"no commands", "no_command_ended", func(f *issueLiveWarmUpFacts) { f.commands = nil }},
		{"next reading at mark", "next_reading_below_mark", func(f *issueLiveWarmUpFacts) { f.next.reading = f.mark }},
		{"missing next reading", "next_reading_below_mark", func(f *issueLiveWarmUpFacts) { f.next = controllerLiveReading{} }},
		{"leader report", "no_warm_up_report", func(f *issueLiveWarmUpFacts) {
			f.reports["reviewer"] = []shimwire.LauncherMemoryKill{{PID: leader}}
		}},
		{"child report", "no_warm_up_report", func(f *issueLiveWarmUpFacts) {
			f.reports["tester"] = []shimwire.LauncherMemoryKill{{PID: child}}
		}},
		{"dead tester", "agents_alive", func(f *issueLiveWarmUpFacts) { f.alive[tester] = false }},
		{"dead reviewer", "agents_alive", func(f *issueLiveWarmUpFacts) { f.alive[reviewer] = false }},
		{"dead tester shim", "agents_alive", func(f *issueLiveWarmUpFacts) { f.alive[testerShim] = false }},
		{"dead reviewer shim", "agents_alive", func(f *issueLiveWarmUpFacts) { f.alive[reviewerShim] = false }},
		{"dead PID 1", "pid1_alive", func(f *issueLiveWarmUpFacts) { f.pid1 = false }},
		{"guard off", "guard_on", func(f *issueLiveWarmUpFacts) { f.guardOff = "disabled" }},
		{"guard never started", "guard_on", func(f *issueLiveWarmUpFacts) { f.guardStarted = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := passing()
			tc.change(&f)
			checks := issueLiveWarmUpJudge(f)
			if failed := issueLiveFailed(checks); !slices.Contains(failed, tc.check) {
				t.Fatalf("failed checks %v omit %s: %+v", failed, tc.check, checks)
			}
			if pass, fail := issueLiveVerdict(checks); pass != "" || fail == "" {
				t.Fatalf("broken facts produced verdict %q, %q", pass, fail)
			}
		})
	}
}
