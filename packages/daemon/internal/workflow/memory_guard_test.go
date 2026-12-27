package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func memoryGuardKillReport() shimwire.LauncherMemoryKill {
	return shimwire.LauncherMemoryKill{Guard: "guard-7f3a", Sequence: 3, PID: 4242, Executable: "python3",
		SizeBytes: 851862979, ReadingBytes: 3360811909, CounterBytes: 3500000000, LimitBytes: 4 << 30,
		At: time.Date(2026, 11, 14, 6, 0, 0, 0, time.UTC)}
}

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

func TestMemoryGuardAKillIsToldToTheReportingRoleAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")
	token := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester))
	report := memoryGuardKillReport()

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
		Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: report,
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the kill: %v", err)
	}

	assertMemoryNotice(t, pool, "LEGION-209", token, "SIGKILL", "`python3`", "4242", "812.40 MiB", "3.13 GiB", "4.00 GiB")
	if rows := outboxRowsOf(t, pool, "LEGION-209"); rows != 1 {
		t.Fatalf("the outbox holds %d rows of LEGION-209, want the one role message", rows)
	}
}

func TestAKernelKillTellsItsRoleTheKernelStoppedItsProcess(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")
	token := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester))
	report := memoryGuardKillReport()
	report.Cause = shimwire.MemoryKillCauseKernel
	report.Executable = "x`y"

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
		Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: report,
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the kill: %v", err)
	}

	assertMemoryNotice(t, pool, "LEGION-209", token, "kernel", "``x`y``", "4242", "812.40 MiB", "3.26 GiB", "4.00 GiB")
	if rows := outboxRowsOf(t, pool, "LEGION-209"); rows != 1 {
		t.Fatalf("the outbox holds %d rows of LEGION-209, want the one role message", rows)
	}
}

func TestAKernelKillOfARolesOwnProcessTellsItsRoleItsSessionWasStopped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedTestingIssue(t, pool, "LEGION-209")
	token := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester))
	report := memoryGuardKillReport()
	report.Cause = shimwire.MemoryKillCauseKernelProtected
	report.Executable = "omp"

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
		Issue: "LEGION-209", Token: token, PodUID: "pod-209", Report: report,
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the kill: %v", err)
	}

	assertMemoryNotice(t, pool, "LEGION-209", token, "kernel", "`omp`", "4242", "812.40 MiB", "3.26 GiB", "4.00 GiB", "failed launch")
	if rows := outboxRowsOf(t, pool, "LEGION-209"); rows != 1 {
		t.Fatalf("the outbox holds %d rows of LEGION-209, want the one role message", rows)
	}
}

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
			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "launcher", id, intake.MemoryGuardKill{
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

func TestMemoryGuardAKillOfAnIssueTheDaemonDoesNotRecordIsLoggedAndDropped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "launcher", "memory-guard-kill:guard-7f3a:3", intake.MemoryGuardKill{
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

func applyControllerKill(t *testing.T, pool *pgxpool.Pool, engine *Engine, token claim.Token, report shimwire.LauncherMemoryKill) {
	t.Helper()
	id := fmt.Sprintf("memory-guard-kill:%s:%d", report.Guard, report.Sequence)
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "launcher", id, intake.ControllerMemoryGuardKill{
		Token: token, PodUID: "pod-controller", Report: report,
	}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the controller's kill %s: %v", id, err)
	}
}

func TestMemoryGuardControllerKillsAreLoggedSeparatelyWithoutNotices(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(&logs, nil)))
	token := claim.ControllerToken("legion")
	first := memoryGuardKillReport()
	second := first
	second.Sequence, second.PID, second.Executable = 4, 5151, "node"
	rollback := errors.New("roll back the first report")
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := engine.controllerMemoryGuardKill(ctx, tx, intake.ControllerMemoryGuardKill{
			Token: token, PodUID: "pod-controller", Report: first,
		}); err != nil {
			return err
		}
		if logs.Len() != 0 {
			t.Fatalf("controller kill logged before commit: %s", &logs)
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatalf("roll back kill report: %v, want %v", err, rollback)
	}
	if logs.Len() != 0 {
		t.Fatalf("rolled-back kill was logged: %s", &logs)
	}
	applyControllerKill(t, pool, engine, token, first)
	applyControllerKill(t, pool, engine, token, second)

	want := []controllerKillLog{
		{"ERROR", "legion-legion-controller", "pod-controller", "guard-7f3a", 3, "python3", 4242, 851862979, 4294967296, ""},
		{"ERROR", "legion-legion-controller", "pod-controller", "guard-7f3a", 4, "node", 5151, 851862979, 4294967296, ""},
	}
	if got := controllerKillLogs(t, &logs); !reflect.DeepEqual(got, want) {
		t.Fatalf("controller kill logs = %+v, want %+v", got, want)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("the two controller kills queued %d rows, want none", rows)
	}
}

type controllerKillLog struct {
	Level      string `json:"level"`
	Claim      string `json:"claim"`
	Pod        string `json:"pod"`
	Guard      string `json:"guard"`
	Sequence   uint64 `json:"sequence"`
	Executable string `json:"executable"`
	PID        int    `json:"pid"`
	SizeBytes  uint64 `json:"sizeBytes"`
	LimitBytes uint64 `json:"limitBytes"`
	Cause      string `json:"cause"`
}

func controllerKillLogs(t *testing.T, logs *bytes.Buffer) []controllerKillLog {
	t.Helper()
	var kills []controllerKillLog
	for line := range strings.Lines(logs.String()) {
		var entry struct {
			Message string `json:"msg"`
			controllerKillLog
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Message == "workflow: the memory guard stopped a process in the controller's pod" {
			kills = append(kills, entry.controllerKillLog)
		}
	}
	return kills
}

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

func TestAKernelKillInTheControllersPodIsLoggedWithItsCause(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(&logs, nil)))
	token := claim.ControllerToken("legion")
	for i, tc := range []struct {
		cause      shimwire.MemoryKillCause
		executable string
	}{
		{shimwire.MemoryKillCauseKernel, "x`y"},
		{shimwire.MemoryKillCauseKernelProtected, "omp"},
		{shimwire.MemoryKillCauseGuard, "python3"},
	} {
		report := memoryGuardKillReport()
		report.Sequence, report.Cause, report.Executable = uint64(i+1), tc.cause, tc.executable
		applyControllerKill(t, pool, engine, token, report)
	}
	want := []controllerKillLog{
		{"ERROR", "legion-legion-controller", "pod-controller", "guard-7f3a", 1, "x`y", 4242, 851862979, 4294967296, "kernel"},
		{"ERROR", "legion-legion-controller", "pod-controller", "guard-7f3a", 2, "omp", 4242, 851862979, 4294967296, "kernel-protected"},
		{"ERROR", "legion-legion-controller", "pod-controller", "guard-7f3a", 3, "python3", 4242, 851862979, 4294967296, ""},
	}
	if got := controllerKillLogs(t, &logs); !reflect.DeepEqual(got, want) {
		t.Fatalf("controller kill logs = %+v, want %+v", got, want)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("controller kills queued %d rows, want none", rows)
	}
}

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
