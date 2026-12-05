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

	if _, err := intake.ApplyFact(t.Context(), pool, "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
		Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: report,
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the kill: %v", err)
	}

	want := "The launcher's memory guard stopped one of your processes with SIGKILL because the pod was near its memory limit: " +
		"`python3` (pid 4242) held 812.40 MiB of anonymous memory while the pod's anonymous memory read 3.13 GiB of its 4.00 GiB limit. " +
		"The pod's other processes and your session go on. " +
		"Heavy work — a build, a whole test suite, anything that needs much memory — runs where your deployment's instructions say, not in this pod: " +
		"read skill://legion-worker/references/tools.md before you run it again."
	assertRoleMessages(t, pool, "LEGION-209", []record.RoleMessage{{Role: string(token), Body: want}})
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

	if _, err := intake.ApplyFact(t.Context(), pool, "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
		Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: report,
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the kill: %v", err)
	}

	want := "The pod's kernel stopped one of your processes because the pod ran out of memory: " +
		"``x`y`` (pid 4242) held 812.40 MiB when the pod's memory read 3.26 GiB of its 4.00 GiB limit. " +
		"The pod's other processes and your session go on. " +
		"Heavy work — a build, a whole test suite, anything that needs much memory — runs where your deployment's instructions say, not in this pod: " +
		"read skill://legion-worker/references/tools.md before you run it again."
	assertRoleMessages(t, pool, "LEGION-209", []record.RoleMessage{{Role: string(token), Body: want}})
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

	if _, err := intake.ApplyFact(t.Context(), pool, "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
		Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: report,
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the kill: %v", err)
	}

	want := "The pod's kernel stopped one of your processes because the pod ran out of memory: " +
		"`omp` (pid 4242) held 812.40 MiB when the pod's memory read 3.26 GiB of its 4.00 GiB limit. " +
		"It was one of the processes that run your session, not a command you ran. " +
		"If it was your agent, your turn ended with it, and so did every other process of your role. " +
		"The daemon then starts the same session again and sends again any task that the turn was running. " +
		"It counts each such exit of a role's process as a failed launch, and at the limit of failed launches it fails your claim instead. " +
		"Heavy work — a build, a whole test suite, anything that needs much memory — runs where your deployment's instructions say, not in this pod: " +
		"read skill://legion-worker/references/tools.md before you run it again."
	assertRoleMessages(t, pool, "LEGION-209", []record.RoleMessage{{Role: string(token), Body: want}})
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
	const after = "Your agent had grown by the guard's floor (floor_percent of the limit) or more since the pod's memory first came near the limit, " +
		"and ending your commands would not have freed that memory: they held too little of it, or none of them grew while the memory went on rising. " +
		"Your turn ended with your agent, and so did every other process of your role. " +
		"The daemon then starts the same session again and sends again any task that the turn was running. " +
		"It counts each such exit of a role's process as a failed launch, and at the limit of failed launches it fails your claim instead. " +
		"Heavy work — a build, a whole test suite, anything that needs much memory — runs where your deployment's instructions say, not in this pod: " +
		"read skill://legion-worker/references/tools.md before you run it again."
	var want []record.RoleMessage
	for _, tc := range []struct {
		name   string
		report shimwire.LauncherMemoryKill
		lead   string
	}{
		{"where the commands held less than the floor", agentKill(4, 4243, 5<<29, 25<<28),
			"The launcher's memory guard stopped your agent with SIGKILL because the pod stayed near its memory limit: " +
				"`omp` (pid 4243) held 2.50 GiB of anonymous memory while the pod's anonymous memory read 6.25 GiB of its 8.00 GiB limit. "},
		{"where the wait passed while flat commands held more", agentKill(5, 4250, 7<<29, 13<<29),
			"The launcher's memory guard stopped your agent with SIGKILL because the pod stayed near its memory limit: " +
				"`omp` (pid 4250) held 3.50 GiB of anonymous memory while the pod's anonymous memory read 6.50 GiB of its 8.00 GiB limit. "},
	} {
		id := fmt.Sprintf("memory-guard-kill:%s:%d", tc.report.Guard, tc.report.Sequence)
		for range 2 {
			if _, err := intake.ApplyFact(t.Context(), pool, "launcher", id, intake.MemoryGuardKill{
				Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: tc.report,
			}, engine, admissionStub{}); err != nil {
				t.Fatalf("%s: apply the kill: %v", tc.name, err)
			}
		}
		want = append(want, record.RoleMessage{Role: string(token), Body: tc.lead + after})
		assertRoleMessages(t, pool, "LEGION-209", want)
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

	if _, err := intake.ApplyFact(t.Context(), pool, "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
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

// A kill of a process of no role, which the launcher reports on the connection of one role of the
// pod, was that role's no more than any other's: whatever its cause, it queues nothing for the
// issue, no role message and no notice, and says so in one line naming the issue, the connection
// it came on and the cause.
func TestMemoryGuardAKillOfNoRoleIsToldToNoRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
	token := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester))
	causes := []shimwire.MemoryKillCause{shimwire.MemoryKillCauseGuard, shimwire.MemoryKillCauseKernel, shimwire.MemoryKillCauseKernelProtected}
	for i, cause := range causes {
		report := memoryGuardKillReport()
		report.Sequence, report.Cause, report.NoRole = uint64(i+1), cause, true
		if _, err := intake.ApplyFact(t.Context(), pool, "launcher", fmt.Sprintf("memory-guard-kill:guard-7f3a:%d", i+1), intake.MemoryGuardKill{
			Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: report,
		}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the kill of no role of cause %q: %v", cause, err)
		}
	}

	if rows := outboxRowsOf(t, pool, "LEGION-209"); rows != 0 {
		t.Fatalf("the outbox holds %d rows of LEGION-209 after kills of no role, want none", rows)
	}
	text := logs.String()
	if got := strings.Count(text, "a memory kill of a process of no role is told to no role"); got != len(causes) {
		t.Fatalf("log = %q, want one line for each of the %d kills of no role", text, len(causes))
	}
	if !strings.Contains(text, "issue=LEGION-209") || !strings.Contains(text, "connection="+string(token)) || !strings.Contains(text, "cause=kernel-protected") {
		t.Fatalf("log = %q, want each line to name the issue, the connection the report came on and its cause", text)
	}
}

// A report marked as of no role on the controller's connection, which the daemon never tells the
// controller pod's launcher it knows, is no kill of the controller's program: it queues nothing and
// says so in one line.
func TestMemoryGuardAControllerPodsKillOfNoRoleIsToldToNobody(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
	report := memoryGuardKillReport()
	report.NoRole = true
	applyControllerKill(t, pool, engine, claim.ControllerToken("legion"), report)

	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("the outbox holds %d rows, want none for a controller pod's kill of no role", rows)
	}
	if text := logs.String(); !strings.Contains(text, "a controller pod's memory kill of a process of no role is told to nobody") {
		t.Fatalf("log = %q, want one line saying the kill of no role is told to nobody", text)
	}
}

// applyControllerKill applies one kill of the controller pod's process, credited to token, under
// the id the daemon applies such a report under.
func applyControllerKill(t *testing.T, pool *pgxpool.Pool, engine *Engine, token claim.Token, report shimwire.LauncherMemoryKill) {
	t.Helper()
	id := fmt.Sprintf("memory-guard-kill:%s:%d", report.Guard, report.Sequence)
	if _, err := intake.ApplyFact(t.Context(), pool, "launcher", id, intake.ControllerMemoryGuardKill{
		Token: token, PodUID: "pod-controller", Report: report,
	}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the controller's kill %s: %v", id, err)
	}
}

// A kill of one of the controller's own processes is told to the project's controller as one
// controller notice of kind memory-guard-kill, filed under the project key as a tick is. Its
// reason names the process by its executable alone, with none of its arguments, its pid, its size,
// the pod's reading and its limit, says that the controller's session goes on and that the same
// program is not to be run again unchanged, and points to no skill of the controller's, which has
// no section for this notice (dispatch://INFRA-3368/ask/aa99c6ba-8a58-4830-998c-7f8102f65dd0).
// Nothing else is queued. A second kill is a second notice, though the first is still unsent: each
// is a program the controller lost.
func TestMemoryGuardAControllerKillIsOneControllerNoticeUnderTheProjectKey(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	token := claim.ControllerToken("legion")
	first := memoryGuardKillReport()

	applyControllerKill(t, pool, engine, token, first)

	reason := "The launcher's memory guard stopped one of your processes with SIGKILL because your pod was near its memory limit: " +
		"`python3` (pid 4242) held 812.40 MiB of anonymous memory while the pod's anonymous memory read 3.13 GiB of its 4.00 GiB limit. " +
		"Your session and the pod's other processes go on. " +
		"Do not run the same program again unchanged: bound its output (a page, a limit, a stream), " +
		"or send heavy work where your deployment's instructions say."
	told := record.ControllerNotice{Kind: record.MemoryGuardKillNotice, Role: claim.RoleController, Reason: reason}
	if got := noticeRows(t, pool); !reflect.DeepEqual(got, []record.OutboxPayload{told}) {
		t.Fatalf("notice rows = %+v, want the one controller notice %+v", got, told)
	}
	if rows, all := outboxRowsOf(t, pool, "LEGION"), outboxRows(t, pool); rows != 1 || all != 1 {
		t.Fatalf("the outbox holds %d rows under the project key LEGION and %d in all, want the one notice under it and nothing else", rows, all)
	}

	second := first
	second.Sequence, second.PID, second.Executable = 4, 5151, "node"
	applyControllerKill(t, pool, engine, token, second)
	got := noticeRows(t, pool)
	nextTold := told
	nextTold.Reason = strings.Replace(reason, "`python3` (pid 4242)", "`node` (pid 5151)", 1)
	if !reflect.DeepEqual(got, []record.OutboxPayload{told, nextTold}) {
		t.Fatalf("notice rows after the second kill = %+v, want the first notice and a second one naming `node` (pid 5151): %+v", got, nextTold)
	}
	if rows := outboxRowsOf(t, pool, "LEGION"); rows != 2 {
		t.Fatalf("the outbox holds %d rows under the project key after two kills, want two", rows)
	}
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
	text := logs.String()
	if got := strings.Count(text, "names a token that is not this project's controller"); got != 2 {
		t.Fatalf("log = %q, want one line for each of the two dropped kills", text)
	}
	if !strings.Contains(text, "role=legion-other-controller") || !strings.Contains(text, "role=legion-legion-legion-209-tester") {
		t.Fatalf("log = %q, want each line to name the token the kill was dropped for", text)
	}
}

// A process the controller's microVM pod's own kernel stopped is told to the controller with the
// kernel's note and not the guard's, as a role's is
// (TestAKernelKillTellsItsRoleTheKernelStoppedItsProcess,
// TestAKernelKillOfARolesOwnProcessTellsItsRoleItsSessionWasStopped), each in the controller
// notice a guard's kill is told in. One of a command (cause kernel) names the process, escaped as
// the guard's note names it, its size, the pod's memory counter and its limit, says the
// controller's session goes on and the same program is not to be run again unchanged. One of the
// processes that run the controller's session (cause kernel-protected) says it was no command the
// controller ran, that were it the agent its turn and every command it was running ended with it,
// and that the daemon starts the same session again; it never says the session goes on. No note
// points to the controller's skill, which has no section for this notice. A report of no cause,
// the guard's of a gVisor controller pod, is still told in the guard's words, and the line logged
// for each kill names what stopped the process and its cause.
func TestAKernelKillInTheControllersPodTellsTheControllerTheKernelStoppedIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
	token := claim.ControllerToken("legion")
	const kernelLead = "The pod's kernel stopped one of your processes because the pod ran out of memory: "
	const runAgain = "Do not run the same program again unchanged: bound its output (a page, a limit, a stream), " +
		"or send heavy work where your deployment's instructions say."

	var told []record.OutboxPayload
	for i, tc := range []struct {
		cause      shimwire.MemoryKillCause
		executable string
		reason     string
		logged     string
	}{
		{shimwire.MemoryKillCauseKernel, "x`y", kernelLead +
			"``x`y`` (pid 4242) held 812.40 MiB when the pod's memory read 3.26 GiB of its 4.00 GiB limit. " +
			"Your session and the pod's other processes go on. " + runAgain,
			`msg="workflow: the controller whose program the pod's kernel stopped is told why" role=legion-legion-controller pod=pod-controller guard=guard-7f3a sequence=1 pid=4242 cause=kernel`},
		{shimwire.MemoryKillCauseKernelProtected, "omp", kernelLead +
			"`omp` (pid 4242) held 812.40 MiB when the pod's memory read 3.26 GiB of its 4.00 GiB limit. " +
			"It was one of the processes that run your session, not a command you ran. " +
			"If it was your agent, your turn ended with it, and so did every command it was running. " +
			"The daemon then starts the same session again, as it does after any exit of your session's process. " +
			"Bound the output of what you run (a page, a limit, a stream), and send heavy work where your deployment's instructions say.",
			`msg="workflow: the controller is told why the pod's kernel stopped one of the processes that run its session" role=legion-legion-controller pod=pod-controller guard=guard-7f3a sequence=2 pid=4242 cause=kernel-protected`},
		{shimwire.MemoryKillCauseGuard, "python3",
			"The launcher's memory guard stopped one of your processes with SIGKILL because your pod was near its memory limit: " +
				"`python3` (pid 4242) held 812.40 MiB of anonymous memory while the pod's anonymous memory read 3.13 GiB of its 4.00 GiB limit. " +
				"Your session and the pod's other processes go on. " + runAgain,
			`msg="workflow: the controller whose program the memory guard ended is told why" role=legion-legion-controller pod=pod-controller guard=guard-7f3a sequence=3 pid=4242 cause=""`},
	} {
		report := memoryGuardKillReport()
		report.Sequence, report.Cause, report.Executable = uint64(i+1), tc.cause, tc.executable
		applyControllerKill(t, pool, engine, token, report)

		told = append(told, record.ControllerNotice{Kind: record.MemoryGuardKillNotice, Role: claim.RoleController, Reason: tc.reason})
		if got := noticeRows(t, pool); !reflect.DeepEqual(got, told) {
			t.Fatalf("notice rows after the kill of cause %q = %+v\nwant %+v", tc.cause, got, told)
		}
		if text := logs.String(); !strings.Contains(text, tc.logged) {
			t.Fatalf("log = %q, want a line holding %q", text, tc.logged)
		}
	}
	if rows, all := outboxRowsOf(t, pool, "LEGION"), outboxRows(t, pool); rows != 3 || all != 3 {
		t.Fatalf("the outbox holds %d rows under the project key LEGION and %d in all, want the three notices under it and nothing else", rows, all)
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
