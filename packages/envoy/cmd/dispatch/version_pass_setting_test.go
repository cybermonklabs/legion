package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_VERSION_PASS": func(t *testing.T) {
		for value, off := range map[string]bool{"": false, "on": false, "off": true} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_VERSION_PASS": value}); boot.VersionPassOff != off {
				t.Errorf("DISPATCH_VERSION_PASS=%q: VersionPassOff = %v, want %v", value, boot.VersionPassOff, off)
			}
		}
		for _, value := range []string{"OFF", "Off", " off", "0", "false", "no", "yes", "1"} {
			refusedWith(t, map[string]string{"DISPATCH_VERSION_PASS": value}, `DISPATCH_VERSION_PASS="`+value+`" (expected on or off)`)
		}
	},
})

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_VERSION_FOLD": func(t *testing.T) {
		for value, on := range map[string]bool{"": false, "on": true, "off": false} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_VERSION_FOLD": value}); boot.VersionFold != on {
				t.Errorf("DISPATCH_VERSION_FOLD=%q: VersionFold = %v, want %v", value, boot.VersionFold, on)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_VERSION_FOLD": "OFF"}, `DISPATCH_VERSION_FOLD="OFF" (expected on or off)`)
	},
})

var (
	versionPassDeferral = logLine(versionPassDeferredLine, "setting", "DISPATCH_VERSION_PASS", "value", "off")
	versionPassCall     = logLine("dispatch: version pass")
	versionPassWaiting  = logLine("dispatch: version pass waits for every live process to read delta rows")
)

const versionPassInterval = 200 * time.Millisecond

func seedVersionPassDocument(t *testing.T, database *store.Store, key string) {
	t.Helper()
	ctx := context.Background()
	var artifactID string
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('` + key + `', '` + key + `', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('` + key + `-1', '` + key + `', 1, 'Versions', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %s's document: %v", key, err)
		}
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1 || '-1', $1, 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`, key).Scan(&artifactID); err != nil {
		t.Fatalf("seed %s's document: %v", key, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1, 1, 'The first version of the notes.
'), ($1, 2, 'The second version of the notes, which says more.
')`, artifactID); err != nil {
		t.Fatalf("seed %s's versions: %v", key, err)
	}
	storetest.MakeVersionWords(t, database)
}

func deltaVersions(t *testing.T, database *store.Store) []int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select v.number from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		 where f.text_form = 2 order by v.number`)
	if err != nil {
		t.Fatalf("read the delta rows: %v", err)
	}
	defer rows.Close()
	var numbers []int
	for rows.Next() {
		var number int
		if err := rows.Scan(&number); err != nil {
			t.Fatalf("read the delta rows: %v", err)
		}
		numbers = append(numbers, number)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the delta rows: %v", err)
	}
	return numbers
}

func awaitAWholeVersionPass(t *testing.T, database *store.Store, process *dispatchProcess) {
	t.Helper()
	reading := func() []string {
		return process.goroutinesIn(t, functionName(runVersionPass), functionName(processes.LackingVersionForms))
	}
	for _, call := range []string{"a call of the version pass", "the call after it"} {
		gate := coverageHold(t, database, "server_process_version_forms")
		testwait.Until(t, call+" to wait at its read of the live processes", func() (fmt.Stringer, bool) {
			return process.Output, len(reading()) != 0
		})
		endHold(t, gate)
		testwait.Until(t, call+" to end its read of the live processes", func() (string, bool) {
			held := reading()
			return strings.Join(held, "\n\n"), len(held) == 0
		})
	}
}

func heartbeatEarlierProcess(t *testing.T, database *store.Store) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), 'c0', 'build-c0', '{K0}', $1, $2)
		returning instance::text`, store.OwnerLockProtocol, processes.LegionStateIntake).Scan(&id); err != nil {
		cancel()
		t.Fatalf("register a process of an earlier build: %v", err)
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := database.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() where instance = $1`, id); err != nil && ctx.Err() == nil {
					t.Errorf("stamp the heartbeat of the process of an earlier build: %v", err)
				}
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-stopped })
	return id
}

// DISPATCH_VERSION_PASS decides whether a serving process runs the version pass, and a call of
// the pass that starts while a live process of an earlier build serves, a build that would read a
// delta row as a file version, writes nothing.
// Each case boots this build's binary on a database of its own, with
// DISPATCH_TEST_VERSION_PASS_INTERVAL at 200 ms:
//   - off: the process logs the deferral once, runs no goroutine of the pass, and by its exit has
//     written no delta row of a document whose version 1 the rule makes a delta;
//   - on: the pass makes that version a delta and logs its call;
//   - with a live process of an earlier build in the registry, heartbeating each second: the pass
//     logs that it waits for that process, naming its instance, and its next call writes no delta
//     row of a document written while it waits.
func TestTheVersionPassSettingStartsOrDefersTheLoop(t *testing.T) {
	t.Parallel()
	env := func(pass string) map[string]string {
		return map[string]string{
			"DISPATCH_VERSION_PASS": pass, "DISPATCH_TEST_VERSION_PASS_INTERVAL": versionPassInterval.String(), "DISPATCH_PPROF_PORT": "0",
		}
	}

	t.Run("off", func(t *testing.T) {
		database := storetest.Open(t)
		seedVersionPassDocument(t, database, "OFF")
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env("off")})
		process.waitHealthy(t)
		awaitRegistryAdmission(t, database, process)
		if started := process.startedJobs(t); slices.Contains(started, jobs[jobVersionPass].name) {
			t.Errorf("with DISPATCH_VERSION_PASS=off the process started the pass: %q", started)
		}
		if passing := process.goroutinesIn(t, functionName(runVersionPass)); len(passing) != 0 {
			t.Errorf("with DISPATCH_VERSION_PASS=off the process runs the pass:\n%s", strings.Join(passing, "\n\n"))
		}
		process.Terminate(t)
		process.WaitExit(t, "SIGTERM")
		if deltas := deltaVersions(t, database); len(deltas) != 0 {
			t.Errorf("with the pass off the database holds delta rows of versions %v, want none", deltas)
		}
		if lines := process.linesMatching(versionPassDeferral); len(lines) != 1 {
			t.Errorf("the process logged the deferral %d times, want once:\n%s", len(lines), process.Output.String())
		}
		if process.loggedLine(versionPassCall) {
			t.Errorf("the process logged a call of the pass with DISPATCH_VERSION_PASS=off:\n%s", process.Output.String())
		}
	})

	t.Run("on", func(t *testing.T) {
		database := storetest.Open(t)
		seedVersionPassDocument(t, database, "ON")
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env("on")})
		process.waitHealthy(t)
		testwait.Until(t, "the version pass to make version 1 a delta row and log its call", func() (fmt.Stringer, bool) {
			return process.Output, slices.Equal(deltaVersions(t, database), []int{1}) && process.loggedLine(versionPassCall.with("changed", "1"))
		})
		if passing := process.goroutinesIn(t, functionName(runVersionPass)); len(passing) == 0 {
			t.Error("the goroutines of a process that runs the pass name no pass, so the read of the process with the pass off shows nothing")
		}
		if started := process.startedJobs(t); !slices.Contains(started, jobs[jobVersionPass].name) {
			t.Errorf("the jobs of a process that runs the pass name no pass, so the list of the process with the pass off shows nothing: %q", started)
		}
		if process.loggedLine(versionPassDeferral) {
			t.Errorf("the process logged the deferral with DISPATCH_VERSION_PASS=on:\n%s", process.Output.String())
		}
	})

	t.Run("an earlier build is live", func(t *testing.T) {
		database := storetest.Open(t)
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env("on")})
		process.waitHealthy(t)
		awaitRegistryAdmission(t, database, process)
		earlier := heartbeatEarlierProcess(t, database)
		seedVersionPassDocument(t, database, "WAIT")
		testwait.Until(t, "the version pass to log that it waits for the process of the earlier build", func() (fmt.Stringer, bool) {
			return process.Output, process.loggedLine(versionPassWaiting.holding("waiting", "instance "+earlier))
		})
		awaitAWholeVersionPass(t, database, process)
		if deltas := deltaVersions(t, database); len(deltas) != 0 {
			t.Errorf("while a process of an earlier build is live the database holds delta rows of versions %v, want none:\n%s",
				deltas, process.Output.String())
		}
		process.awaitLinesQueuedSoFar(t)
		if lines := process.linesMatching(versionPassWaiting); len(lines) != 1 || !versionPassWaiting.holding("waiting", "commit c0 instance "+earlier).holds(lines[0]) {
			t.Errorf("the process logged %d lines that it waits, want one naming the earlier build's commit c0:\n%s",
				len(lines), process.Output.String())
		}
	})
}

func foldedVersions(t *testing.T, database *store.Store) int {
	t.Helper()
	var folded int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions v where `+dispatchversions.IsFolded("v")).Scan(&folded); err != nil {
		t.Fatalf("count the folded versions: %v", err)
	}
	return folded
}

func TestTheVersionFoldRunsOnlyWhereItsSettingIsOn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedVersionPassDocument(t, database, "FOLD")
	if _, err := database.Pool.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown)
		select a.id, turn, 'Turn ' || turn || ' of the notes.' from artifacts a cross join generate_series(3, 101) turn where a.slug = 'notes'`); err != nil {
		t.Fatalf("seed the old versions: %v", err)
	}
	storetest.MakeVersionWords(t, database)
	words := func() (read string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select string_agg(v.number || ' ' || (`+dispatchversions.SearchOf("v")+`)::text, e'\n' order by v.number)
			from artifact_versions v`).Scan(&read); err != nil {
			t.Fatalf("read the words of each version: %v", err)
		}
		return read
	}
	serve := func(fold string, folded int) {
		t.Helper()
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{
			"DISPATCH_VERSION_FOLD": fold, "DISPATCH_TEST_VERSION_PASS_INTERVAL": versionPassInterval.String(), "DISPATCH_PPROF_PORT": "0",
		}})
		process.waitHealthy(t)
		awaitRegistryAdmission(t, database, process)
		if fold == "on" {
			testwait.Until(t, "the version fold to fold the old versions", func() (fmt.Stringer, bool) {
				return process.Output, foldedVersions(t, database) == folded
			})
		}
		runs := len(process.goroutinesIn(t, functionName(runVersionFold))) != 0
		if started := slices.Contains(process.startedJobs(t), jobs[jobVersionFold].name); started != (fold == "on") || runs != started {
			t.Errorf("with DISPATCH_VERSION_FOLD=%q the process names the fold among its jobs: %t, and runs it: %t", fold, started, runs)
		}
		process.Terminate(t)
		process.WaitExit(t, "SIGTERM")
		if count := foldedVersions(t, database); count != folded {
			t.Errorf("with DISPATCH_VERSION_FOLD=%q %d versions are folded, want %d", fold, count, folded)
		}
	}
	before := words()
	serve("", 0)
	serve("on", 100)
	serve("off", 100)
	if after := words(); after != before {
		t.Errorf("the folded versions read the words %.300q, want %.300q", after, before)
	}
	var unfolded int
	if err := database.Pool.QueryRow(t.Context(), `select artifact_version_unfold(id, 21) from artifacts where slug = 'notes'`).Scan(&unfolded); err != nil || unfolded != 20 {
		t.Errorf("artifact_version_unfold gives %d versions their words back, %v; want 20", unfolded, err)
	}
	if after := words(); after != before {
		t.Errorf("after the unfolding the versions read the words %.300q, want %.300q", after, before)
	}
}

// The version pass that a server runs waits for the search upkeep slot of a document's issue past
// the role's default statement_timeout. It runs on one connection, opened after the role's default
// became storetest.LockWaitRoleDefault. Its first call sends each statement once with no slot held
// and no bound, so none is prepared under that default behind the slot.
//
// Control: runVersionPass with a plain tx.Exec in place of store.ExecLockWait logs failed=1.
//
//nolint:paralleltest // it runs the pass under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push a statement past.
func TestAServersVersionPassWaitsForASlotPastTheRolesDefault(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	one := storetest.SingleConnection(t, database)
	runPass := func(during func(ended <-chan struct{})) {
		t.Helper()
		var logged logtest.Buffer
		passing, stop := context.WithCancel(ctx)
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			runVersionPass(passing, one.Pool, versionPassWaits{first: time.Millisecond, busy: time.Hour, idle: time.Hour}, slog.New(logging.NewCloudHandler(&logged)))
		}()
		defer func() { stop(); <-ended }()
		during(ended)
		testwait.Until(t, "the version pass to log its call", func() (string, bool) {
			return logged.String(), versionPassCall.in(logged.String())
		})
		if line := logged.String(); !versionPassCall.with("changed", "1", "failed", "0").in(line) {
			t.Fatalf("the version pass logged %s, want one version changed and no document failed", line)
		}
	}
	setBound := func(statement string) uint32 {
		t.Helper()
		conn, err := one.Pool.AcquireJudged(ctx)
		if err != nil {
			t.Fatalf("take the pass's connection: %v", err)
		}
		defer conn.Release()
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		var pid uint32
		if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatalf("read the backend of the pass's connection: %v", err)
		}
		return pid
	}

	seedVersionPassDocument(t, database, "FREE")
	warmed := setBound(`set statement_timeout = 0`)
	runPass(func(<-chan struct{}) {})
	pid := setBound(`reset statement_timeout`)
	if pid != warmed {
		t.Fatalf("the pass's connection is backend %d, want %d, which has sent each statement once", pid, warmed)
	}
	if bound := storetest.StatementTimeoutIn(t, one.Pool, "on the pass's connection before the held slot"); bound != storetest.LockWaitRoleDefault {
		t.Fatalf("the pass's connection has statement_timeout %s, want the role's default %s, or this test reads nothing", bound, storetest.LockWaitRoleDefault)
	}

	seedVersionPassDocument(t, database, "HELD")
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write that holds the slot: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	storetest.HoldUpkeepSlot(t, holder, "issue", "HELD-1")
	runPass(func(ended <-chan struct{}) {
		if _, early := storetest.WaitForQueuedBehind(t, holder, pid, ended); early {
			t.Fatal("the version pass ended before it queued behind the held slot")
		}
		storetest.HoldPastTheDefault(t)
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("let the slot go: %v", err)
		}
	})
}
