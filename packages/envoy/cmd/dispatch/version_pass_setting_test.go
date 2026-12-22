package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	"DISPATCH_TEST_VERSION_PASS_INTERVAL": func(t *testing.T) {
		const name = "DISPATCH_TEST_VERSION_PASS_INTERVAL"
		production := versionPassWaits{first: 30 * time.Second, busy: 2 * time.Second, idle: 30 * time.Second}
		if waits := versionPassWaitsOf(resolveWith(t, map[string]string{})); waits != production {
			t.Errorf("%s unset: the version pass waits %+v, want %+v", name, waits, production)
		}
		short := versionPassWaits{first: 100 * time.Millisecond, busy: 100 * time.Millisecond, idle: 100 * time.Millisecond}
		if waits := versionPassWaitsOf(resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "100ms"})); waits != short {
			t.Errorf("%s=100ms: the version pass waits %+v, want %+v", name, waits, short)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "100ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
})

// The lines a process of this build logs about its version pass, as an operator reads them in its
// log. They are written out rather than taken from startup_version_pass.go, so the test holds the
// text itself.
const (
	versionPassDeferral = `msg="dispatch: version pass deferred" setting=DISPATCH_VERSION_PASS value=off`
	versionPassCall     = `msg="dispatch: version pass" `
	versionPassWaiting  = `msg="dispatch: version pass waits for every live process to read delta rows"`
)

// versionPassInterval is DISPATCH_TEST_VERSION_PASS_INTERVAL in every case of
// TestTheVersionPassSettingStartsOrDefersTheLoop.
const versionPassInterval = 200 * time.Millisecond

// seedVersionPassDocument writes the project, issue and document key names, with two whole
// versions of different text, as a build that writes no delta row leaves them. The storage rule
// keeps the newest version whole and makes version 1 a delta against it.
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
}

// deltaVersions is the number of every version the database stores as a delta row, in order.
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

// heartbeatEarlierProcess registers a live server process of a build before this one, which has
// no row in server_process_version_forms, and stamps its heartbeat every second until the test
// ends, since a row lapses after processes.LiveWindow. It answers the process's instance id.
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

// DISPATCH_VERSION_PASS decides whether a serving process runs the version pass, and the pass
// writes no delta row while a live process of an earlier build would read it as a file version.
// Each case boots this build's binary on a database of its own, with
// DISPATCH_TEST_VERSION_PASS_INTERVAL at 200 ms:
//   - off: the process logs the deferral once, and for fifteen intervals after it serves writes no
//     delta row of a document whose version 1 the rule makes a delta;
//   - on: the pass makes that version a delta and logs its call;
//   - with a live process of an earlier build in the registry, heartbeating each second: the pass
//     logs that it waits for that process, naming its instance, and for fifteen intervals after
//     that writes no delta row of a document written while it waits.
//
//nolint:paralleltest // two cases hold a quiet window, which the parallel tests' load could stretch past a pass that ran anyway, and so pass with the defect present.
func TestTheVersionPassSettingStartsOrDefersTheLoop(t *testing.T) {
	env := func(pass string) map[string]string {
		return map[string]string{"DISPATCH_VERSION_PASS": pass, "DISPATCH_TEST_VERSION_PASS_INTERVAL": versionPassInterval.String()}
	}
	quiet := 15 * versionPassInterval

	t.Run("off", func(t *testing.T) {
		database := storetest.Open(t)
		seedVersionPassDocument(t, database, "OFF")
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env("off")})
		process.waitHealthy(t)
		awaitRegistryAdmission(t, database, process)
		testwait.Span(t, quiet, "No test state can show that the pass never started: the off path "+
			"writes nothing a later action could read. A pass that started anyway makes its first call "+
			"one interval after the boot, and writes the delta in that call, well inside this span.")
		if deltas := deltaVersions(t, database); len(deltas) != 0 {
			t.Errorf("with the pass off the database holds delta rows of versions %v, want none", deltas)
		}
		if lines := process.logLines(versionPassDeferral); len(lines) != 1 {
			t.Errorf("the process logged the deferral %d times, want once:\n%s", len(lines), process.Output.String())
		}
		if process.logged(versionPassCall) {
			t.Errorf("the process logged a call of the pass with DISPATCH_VERSION_PASS=off:\n%s", process.Output.String())
		}
	})

	t.Run("on", func(t *testing.T) {
		database := storetest.Open(t)
		seedVersionPassDocument(t, database, "ON")
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env("on")})
		process.waitHealthy(t)
		testwait.Until(t, "the version pass to make version 1 a delta row and log its call", func() (fmt.Stringer, bool) {
			return process.Output, slices.Equal(deltaVersions(t, database), []int{1}) && process.logged(versionPassCall, "changed=1")
		})
		if process.logged(versionPassDeferral) {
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
			return process.Output, process.logged(versionPassWaiting, "instance "+earlier)
		})
		testwait.Span(t, quiet, "No test state can show that the pass keeps waiting: a waiting pass "+
			"writes nothing a later action could read. A pass that wrote past the gate makes the delta at "+
			"its next call, one interval later, well inside this span.")
		if deltas := deltaVersions(t, database); len(deltas) != 0 {
			t.Errorf("while a process of an earlier build is live the database holds delta rows of versions %v, want none:\n%s",
				deltas, process.Output.String())
		}
		if lines := process.logLines(versionPassWaiting); len(lines) != 1 || !strings.Contains(lines[0], "commit c0") {
			t.Errorf("the process logged %d lines that it waits, want one naming the earlier build's commit c0:\n%s",
				len(lines), process.Output.String())
		}
	})
}
