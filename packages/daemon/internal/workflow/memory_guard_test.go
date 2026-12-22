package workflow

// A process an issue pod's memory guard ended is told to the role whose process it was, on that
// role's own topic, and to nobody else (dispatch://INFRA-3557). One the controller pod's guard
// ended, or its microVM's own kernel stopped, is told to the project's controller alone, in a
// controller notice of its own for each kill (dispatch://INFRA-3531, dispatch://INFRA-4567).

import (
	"bytes"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// memoryGuardKillReport is a kill whose sizes print as 812.40 MiB, 3.13 GiB and 4.00 GiB.
func memoryGuardKillReport() shimwire.LauncherMemoryKill {
	return shimwire.LauncherMemoryKill{Guard: "guard-7f3a", Sequence: 3, PID: 4242, Executable: "python3",
		SizeBytes: 851862979, ReadingBytes: 3360811909, CounterBytes: 3500000000, LimitBytes: 4 << 30,
		At: time.Date(2026, 11, 14, 6, 0, 0, 0, time.UTC)}
}

// outboxRowsOf is how many outbox rows of any kind issue holds.
func outboxRowsOf(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(t.Context(), "select count(*) from outbox where issue = $1", issue).Scan(&rows); err != nil {
		t.Fatalf("count the outbox rows of %s: %v", issue, err)
	}
	return rows
}

func assertMemoryNotice(t *testing.T, pool *pgxpool.Pool, issue string, token claim.Token, details ...string) {
	t.Helper()
	messages := roleMessagesOf(t, pool, issue)
	if len(messages) != 1 {
		t.Fatalf("memory notices = %v, want one", messages)
	}
	role, body := messages[0].Role, messages[0].Body
	if role != string(token) {
		t.Fatalf("memory notice recipient = %q, want %q", role, token)
	}
	for _, detail := range details {
		if !strings.Contains(body, detail) {
			t.Errorf("memory notice %q omits %q", body, detail)
		}
	}
}

// The kill is told to the role whose connection reported it, as one role message addressed to its
// claim token: the note names the process by its executable, its size, the pod's reading and its
// limit, and points to where heavy work runs. Nothing else is queued for the issue: no architect
// notice, no Dispatch message.
func TestMemoryGuardAKillIsToldToTheReportingRoleAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")
	token := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester))
	report := memoryGuardKillReport()

	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
		Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: report,
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the kill: %v", err)
	}

	assertMemoryNotice(t, pool, "LEGION-209", token, "SIGKILL", "`python3`", "4242", "812.40 MiB", "3.13 GiB", "4.00 GiB")
	if rows := outboxRowsOf(t, pool, "LEGION-209"); rows != 1 {
		t.Fatalf("the outbox holds %d rows of LEGION-209, want the one role message", rows)
	}
}

// A process a microVM pod's own kernel stopped is told to the role whose connection reported it
// with the kernel's note, not the guard's: the process named and escaped as the guard's note names
// it, its size, the pod's memory counter (not the guard's anonymous reading) and its limit, in the
// guard's units, and where heavy work runs. The guard's own note, for a report with no cause, is
// TestMemoryGuardAKillIsToldToTheReportingRoleAlone's, pinned whole.
func TestAKernelKillTellsItsRoleTheKernelStoppedItsProcess(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")
	token := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester))
	report := memoryGuardKillReport()
	report.Cause = shimwire.MemoryKillCauseKernel
	report.Executable = "x`y"

	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
		Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: report,
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the kill: %v", err)
	}

	assertMemoryNotice(t, pool, "LEGION-209", token, "kernel", "``x`y``", "4242", "812.40 MiB", "3.26 GiB", "4.00 GiB")
	if rows := outboxRowsOf(t, pool, "LEGION-209"); rows != 1 {
		t.Fatalf("the outbox holds %d rows of LEGION-209, want the one role message", rows)
	}
}

// One of the processes that run a role's session, which the microVM pod's own kernel stopped, is
// told to the role whose connection reported it in words of its own: the process, its size, the
// pod's memory counter and its limit as the kernel's note of a command gives them; that it was no
// command the role ran; that, were it the agent, its turn and every process of the role ended with
// it; and what the daemon does next, the relaunch of the same session and the failed launch it
// counts. It never says the session goes on, and it still says where heavy work runs.
func TestAKernelKillOfARolesOwnProcessTellsItsRoleItsSessionWasStopped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")
	token := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester))
	report := memoryGuardKillReport()
	report.Cause = shimwire.MemoryKillCauseKernelProtected
	report.Executable = "omp"

	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
		Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: report,
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the kill: %v", err)
	}

	assertMemoryNotice(t, pool, "LEGION-209", token, "kernel", "`omp`", "4242", "812.40 MiB", "3.26 GiB", "4.00 GiB", "failed launch")
	if rows := outboxRowsOf(t, pool, "LEGION-209"); rows != 1 {
		t.Fatalf("the outbox holds %d rows of LEGION-209, want the one role message", rows)
	}
}

// A role's agent that the launcher's memory guard stopped (cause guard-agent) is told to the role
// whose connection reported it, in words of its own: that the guard stopped its agent, with the
// agent's executable, its size and the pod's reading against its limit; why, in words true at both
// places the guard does so, where the commands held less than the floor and where the wait after a
// kill passed while flat commands held more; that its turn and every process of the role ended
// with the agent; and what the daemon does next, the same session started again with the task the
// turn was running sent again, as for one of the processes that run the session that a microVM's
// kernel stopped. It never says the session goes on, and it still says where heavy work runs. One
// report is of each place, and each is applied twice under its own id, as a report a launcher sends
// again on its next connection is: the role is told of each once.
func TestAGuardAgentKillTellsItsRoleTheGuardStoppedItsAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")
	token := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester))
	engine := testEngine(config.DesignGateRootIssues, nil)
	agentKill := func(sequence uint64, pid int, size, reading uint64) shimwire.LauncherMemoryKill {
		return shimwire.LauncherMemoryKill{Guard: "guard-9a1b", Sequence: sequence, PID: pid, Executable: "omp",
			SizeBytes: size, ReadingBytes: reading, CounterBytes: 7 << 30, LimitBytes: 8 << 30,
			At: time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC), Cause: shimwire.MemoryKillCauseGuardAgent}
	}
	for _, tc := range []struct {
		name   string
		report shimwire.LauncherMemoryKill
		facts  [3]string
	}{
		{"where the commands held less than the floor", agentKill(4, 4243, 5<<29, 25<<28), [3]string{"4243", "2.50 GiB", "6.25 GiB"}},
		{"where the wait passed while flat commands held more", agentKill(5, 4250, 7<<29, 13<<29), [3]string{"4250", "3.50 GiB", "6.50 GiB"}},
	} {
		id := fmt.Sprintf("memory-guard-kill:%s:%d", tc.report.Guard, tc.report.Sequence)
		for range 2 {
			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "launcher", id, intake.MemoryGuardKill{
				Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: tc.report,
			}, engine, admissionStub{}); err != nil {
				t.Fatalf("%s: apply the kill: %v", tc.name, err)
			}
		}
		messages := roleMessagesOf(t, pool, "LEGION-209")
		if len(messages) == 0 {
			t.Fatalf("%s: no memory notice", tc.name)
		}
		last := messages[len(messages)-1]
		role, body := last.Role, last.Body
		if role != string(token) {
			t.Fatalf("%s: recipient = %q, want %q", tc.name, role, token)
		}
		for _, fact := range tc.facts {
			if !strings.Contains(body, fact) {
				t.Errorf("%s: notice omits %q", tc.name, fact)
			}
		}
		if strings.Contains(body, "your session go on") {
			t.Errorf("%s: notice says the session continued after its agent was stopped", tc.name)
		}
	}
	if rows := outboxRowsOf(t, pool, "LEGION-209"); rows != 2 {
		t.Fatalf("the outbox holds %d rows of LEGION-209, want one role message for each of the two kills", rows)
	}
}

// A kill that names an issue the daemon does not record has no role of the workflow's to tell:
// it queues nothing and says so in one line.
func TestMemoryGuardAKillOfAnIssueTheDaemonDoesNotRecordIsLoggedAndDropped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))

	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
		Issue: "LEGION-404", Token: claim.Token(treeRoleToken(t, "LEGION-404", claim.RoleTester)), PodUID: "pod-404", Report: memoryGuardKillReport(),
	}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the kill: %v", err)
	}

	if rows := outboxRowsOf(t, pool, "LEGION-404"); rows != 0 {
		t.Fatalf("the outbox holds %d rows of an issue the daemon does not record, want none", rows)
	}
	if text := logs.String(); !strings.Contains(text, "names an issue the daemon does not record") || !strings.Contains(text, "issue=LEGION-404") {
		t.Fatalf("log = %q, want one line naming the issue the kill was dropped for", text)
	}
}

// applyControllerKill applies one kill of the controller pod's process, credited to token, under
// the id the daemon applies such a report under.
func applyControllerKill(t *testing.T, pool *pgxpool.Pool, engine *Engine, token claim.Token, report shimwire.LauncherMemoryKill) {
	t.Helper()
	id := fmt.Sprintf("memory-guard-kill:%s:%d", report.Guard, report.Sequence)
	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "launcher", id, intake.ControllerMemoryGuardKill{
		Token: token, PodUID: "pod-controller", Report: report,
	}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the controller's kill %s: %v", id, err)
	}
}

func TestMemoryGuardDistinctControllerKillsAreDistinctProjectFaults(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerReplacementTestController(t, pool, true)
	engine := testEngine(config.DesignGateRootIssues, nil)
	token := claim.ControllerToken("legion")
	first := memoryGuardKillReport()

	applyControllerKill(t, pool, engine, token, first)

	firstEvidence := "The launcher's memory guard stopped `python3` (PID 4242) in controller pod pod-controller. " +
		"The process held 812.40 MiB. Pod memory read 3.13 GiB against a 4.00 GiB limit. The controller session continues. Report guard-7f3a/3."
	if got := controllerMemoryFaultReasons(t, pool, token); !reflect.DeepEqual(got, []string{firstEvidence}) {
		t.Fatalf("controller kill evidence = %q, want %q", got, firstEvidence)
	}

	second := first
	second.Sequence, second.PID, second.Executable = 4, 5151, "node"
	applyControllerKill(t, pool, engine, token, second)
	secondEvidence := "The launcher's memory guard stopped `node` (PID 5151) in controller pod pod-controller. " +
		"The process held 812.40 MiB. Pod memory read 3.13 GiB against a 4.00 GiB limit. The controller session continues. Report guard-7f3a/4."
	if got := controllerMemoryFaultReasons(t, pool, token); !reflect.DeepEqual(got, []string{firstEvidence, secondEvidence}) {
		t.Fatalf("controller kill evidence = %q, want two reports in order", got)
	}
}

func controllerMemoryFaultReasons(t *testing.T, pool *pgxpool.Pool, token claim.Token) []string {
	t.Helper()
	if rows := outboxStrings(t, pool, `select kind from outbox where issue = $1 and kind in ('notice', 'controller_notice', 'dispatch_message')`, "LEGION"); len(rows) != 0 {
		t.Fatalf("project fault also queued messages: %v", rows)
	}
	return outboxStrings(t, pool, `select evidence->>'reason' from operator_faults where issue = 'LEGION' and kind = 'memory-guard-kill'
		and evidence->>'claim' = $1 and evidence->>'role' = 'controller' and notice_row is null order by id`, string(token))
}

// A kill whose token is not this project's controller's is no kill of this controller's program:
// another project's controller token and an issue role's token each queue nothing, and each says
// so in one line.
func TestMemoryGuardAControllerKillOfATokenThatIsNotTheControllersIsLoggedAndDropped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
	report := memoryGuardKillReport()
	for i, token := range []claim.Token{claim.ControllerToken("other"), claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester))} {
		report.Sequence = uint64(i + 1)
		applyControllerKill(t, pool, engine, token, report)
	}

	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("the outbox holds %d rows, want none for a token that is not the controller's", rows)
	}
	if faults := controllerMemoryFaultReasons(t, pool, claim.ControllerToken("legion")); len(faults) != 0 {
		t.Fatalf("invalid token recorded controller faults: %v", faults)
	}
	text := logs.String()
	if got := strings.Count(text, "names a token that is not this project's controller"); got != 2 {
		t.Fatalf("log = %q, want one line for each of the two dropped kills", text)
	}
	if !strings.Contains(text, "role=legion-other-controller") || !strings.Contains(text, "role=legion-legion-legion-209-tester") {
		t.Fatalf("log = %q, want each line to name the token the kill was dropped for", text)
	}
}

func TestAKernelKillInTheControllersPodRecordsItsCause(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerReplacementTestController(t, pool, true)
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
	token := claim.ControllerToken("legion")
	const kernelEnd = "The process held 812.40 MiB. Pod memory read 3.26 GiB against a 4.00 GiB limit. "
	var want []string
	for i, tc := range []struct {
		cause      shimwire.MemoryKillCause
		executable string
		reason     string
		logged     string
	}{
		{shimwire.MemoryKillCauseKernel, "x`y", "The pod kernel stopped ``x`y`` (PID 4242) in controller pod pod-controller. " +
			kernelEnd + "The controller session continues. Report guard-7f3a/1.",
			`msg="workflow: a controller pod memory kill was recorded" role=legion-legion-controller pod=pod-controller guard=guard-7f3a sequence=1 pid=4242 cause=kernel`},
		{shimwire.MemoryKillCauseKernelProtected, "omp", "The pod kernel stopped `omp` (PID 4242) in controller pod pod-controller. " +
			kernelEnd + "If the process was the controller's agent, normal supervision restarts its session. Report guard-7f3a/2.",
			`msg="workflow: a controller pod memory kill was recorded" role=legion-legion-controller pod=pod-controller guard=guard-7f3a sequence=2 pid=4242 cause=kernel-protected`},
		{shimwire.MemoryKillCauseGuard, "python3", "The launcher's memory guard stopped `python3` (PID 4242) in controller pod pod-controller. " +
			"The process held 812.40 MiB. Pod memory read 3.13 GiB against a 4.00 GiB limit. The controller session continues. Report guard-7f3a/3.",
			`msg="workflow: a controller pod memory kill was recorded" role=legion-legion-controller pod=pod-controller guard=guard-7f3a sequence=3 pid=4242 cause=""`},
	} {
		report := memoryGuardKillReport()
		report.Sequence, report.Cause, report.Executable = uint64(i+1), tc.cause, tc.executable
		applyControllerKill(t, pool, engine, token, report)

		want = append(want, tc.reason)
		if got := controllerMemoryFaultReasons(t, pool, token); !reflect.DeepEqual(got, want) {
			t.Fatalf("faults after the kill of cause %q = %q, want %q", tc.cause, got, want)
		}
		if text := logs.String(); !strings.Contains(text, tc.logged) {
			t.Fatalf("log = %q, want a line holding %q", text, tc.logged)
		}
	}
}

// The executable's name sits in a code span that nothing in it can end or spread over lines: a file
// name can hold any character but `/` and NUL, so the fence is longer than any run of backticks the
// name holds, a name that begins or ends with a backtick is padded, and a character that does not
// print is written as its escape.
func TestMemoryGuardTheNoteKeepsTheExecutableInsideItsCodeSpan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, want string }{
		{"python3 grow.py", "`python3 grow.py`"},
		{"sh -c 'echo `id`'", "``sh -c 'echo `id`'``"},
		{"bash -c 'a ``` b'", "````bash -c 'a ``` b'````"},
		{"`id` x", "`` `id` x ``"},
		{"x `id`", "`` x `id` ``"},
		{" padded ", "`  padded  `"},
		{"two\nlines\x1b[31m", "`two\\nlines\\x1b[31m`"},
		{"reorder\u202etext", "`reorder\\u202etext`"},
		{"", "` `"},
	} {
		if got := codeSpan(tc.name); got != tc.want {
			t.Errorf("codeSpan(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Sizes are written in the largest binary unit they reach, with two decimals, and in whole bytes
// below a KiB; a size two decimals would round up to 1024.00 of a unit is the next unit's 1.00.
func TestMemoryGuardTheNoteWritesSizesInBinaryUnits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		bytes uint64
		want  string
	}{
		{0, "0 B"},
		{1023, "1023 B"},
		{1024, "1.00 KiB"},
		{851862979, "812.40 MiB"},
		{3360811909, "3.13 GiB"},
		{4 << 30, "4.00 GiB"},
		{1<<30 - 1, "1.00 GiB"},
		{20401094656, "19.00 GiB"},
	} {
		if got := binarySize(tc.bytes); got != tc.want {
			t.Errorf("binarySize(%d) = %q, want %q", tc.bytes, got, tc.want)
		}
	}
}
