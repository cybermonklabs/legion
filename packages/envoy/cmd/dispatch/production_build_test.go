//go:build !testhooks

package main

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The production build, the one with no testhooks tag, refuses to start with any of
// dispatchd-test's settings (dispatchdTestSettingNames), naming it by its name; a setting of no
// build that only looks like one (the tests' DISPATCH_TEST_DATABASE_URL, dispatch-ui's
// DISPATCH_TEST_BUILD) is never read, so it is not refused either.
func TestTheProductionBuildRefusesEachTestSetting(t *testing.T) {
	t.Parallel()
	for _, name := range dispatchdTestSettingNames {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := name + " is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it"
			if _, err := resolveBootConfig(bootEnvironment(map[string]string{name: "1"})); err == nil || err.Error() != want {
				t.Errorf("%s=1: resolveBootConfig answered %v, want the refusal %q", name, err, want)
			}
		})
	}
	for _, name := range []string{"DISPATCH_TEST_DATABASE_URL", "DISPATCH_TEST_BUILD"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			environment := signInEnvironment(map[string]string{name: "postgres://test@127.0.0.1:1/never-read"})
			read := readSettings(func(variable string) (string, bool) {
				if variable == name {
					t.Errorf("the settings read looked %s up: it is no setting of either build", name)
				}
				value, set := environment[variable]
				return value, set
			})
			if _, err := resolveBootConfig(read); err != nil {
				t.Errorf("%s set: resolveBootConfig refused the start: %v", name, err)
			}
		})
	}
}

// migrate goes on past a setting its build does not know, so the production build's migrate must
// know each of dispatchd-test's settings and refuse it before it opens the database.
func TestTheProductionBuildsMigrateRefusesEachTestSetting(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	env := map[string]string{"DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"}
	for _, name := range dispatchdTestSettingNames {
		env[name] = "1"
	}
	migrate := releaseCommand(t, env, "migrate")
	migrate.Path = cmdtest.Build(t, "envoy-dispatch")
	var out, errOut strings.Builder
	migrate.Stdout, migrate.Stderr = &out, &errOut
	if err := migrate.Run(); migrate.ProcessState == nil || migrate.ProcessState.ExitCode() != 1 || out.String() != "" {
		t.Errorf("migrate with every test setting set: %v, stdout %q, want exit 1 and no stdout", err, out.String())
	}
	for _, name := range dispatchdTestSettingNames {
		if !strings.Contains("\n"+errOut.String(), "\n"+name+": refused\n") {
			t.Errorf("migrate did not name %s as refused:\n%s", name, errOut.String())
		}
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("migrate opened %d connections to the database, want none", got)
	}
}

// The production build's binary, on Postgres with NATS off, serves no test hook. Started with
// DISPATCH_TEST_HOOKS=1, which the base took to mount its hooks, it refuses to start, naming the
// setting. Started with no DISPATCH_TEST_* setting at all, it answers each of the 74 hook
// requests (hookRequests) as a path no route serves: 404 NOT_FOUND at /api/v1, 404 NO_ROUTE at
// /api/v2, never a hook's own 404 such as TEST_HOOKS_OFF or PAUSE_NOT_ARMED. Its boot log says the
// agent conversation relay is off and a targeted message to a session no store holds fails: the
// twins of the in-process stream and recorder dispatchd-test serves (testHookAgentStream,
// testHookAgentPublisher) answer nil.
func TestTheProductionBuildServesNoHook(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-dispatch")
	databaseURL := storetest.Open(t).Pool.Config().ConnString()
	given := []string{"DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY", "DISPATCH_TEST_POOL_BUDGET"}

	refused := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: binary, Without: given})
	refused.WaitExit(t, "its start with DISPATCH_TEST_HOOKS=1")
	if code := refused.Cmd.ProcessState.ExitCode(); code == 0 || !strings.Contains(refused.Output.String(), "DISPATCH_TEST_HOOKS is a setting of dispatchd-test") {
		t.Fatalf("started with DISPATCH_TEST_HOOKS=1, the production build exited %d, want a refusal naming the setting:\n%s", code, refused.Output.String())
	}

	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: binary, Without: append(given, "DISPATCH_TEST_HOOKS")})
	for _, variable := range process.Cmd.Env {
		if strings.HasPrefix(variable, "DISPATCH_TEST_") {
			t.Fatalf("the production build was started with %s, want no DISPATCH_TEST_* setting", variable)
		}
	}
	process.waitHealthy(t)
	process.createProject(t, "HOOK", "Hook probe")
	issueKey, artifactID := process.createIssueIn(t, "HOOK", "Hook seed issue", "# Seed\n\nHook probe document.\n")
	placed := strings.NewReplacer("{id}", artifactID, "{key}", issueKey, "{session_id}", "11111111-1111-4111-8111-111111111111", "{point}", "after-commit")
	for _, request := range hookRequests {
		path := placed.Replace(request.path)
		want := "NOT_FOUND"
		if strings.HasPrefix(path, "/api/v2/") {
			want = "NO_ROUTE"
		}
		if answer := process.send(t, request.method, path, request.body, asUser(dispatchTestLogin)); answer.status != http.StatusNotFound || answer.code() != want {
			t.Errorf("%s %s answered %s, want 404 %s, the answer of a path no route serves: the production build serves no test hook", request.method, path, answer, want)
		}
	}
	for _, line := range []string{
		"dispatch: agent conversation relay off: it needs NATS",
		"dispatch: a targeted message to a session no store holds fails: queueing it needs NATS",
	} {
		if !strings.Contains(process.Output.String(), line) {
			t.Errorf("the production build's boot log holds no %q:\n%s", line, process.Output.String())
		}
	}
}

// The production build's settings table holds no DISPATCH_TEST_ row: every such setting is
// dispatchd-test's (testSettingRows, which only the testhooks build declares), and the production
// build only refuses it. A DISPATCH_TEST_ row added to a group every build reads would be taken by
// the production build, and the refusal, which reads testSettingNames, would not name it.
func TestTheProductionTableHoldsNoTestSetting(t *testing.T) {
	t.Parallel()
	for _, row := range settings() {
		if strings.HasPrefix(row.Name, "DISPATCH_TEST_") {
			t.Errorf("the production build's settings table holds %s: a DISPATCH_TEST_ setting belongs in dispatchd-test's rows (testSettingRows)", row.Name)
		}
	}
}

// The production build holds no switch of the safe delete: its boot carries none, so the document
// service main builds reads none, and no request can turn one of the delete's checks off.
func TestTheProductionBuildHoldsNoSafeDeleteSwitches(t *testing.T) {
	t.Parallel()
	boot := resolveWith(t, map[string]string{})
	if boot.SafeDeleteHooks != nil {
		t.Error("the boot holds switches of the safe delete, want production's nil")
	}
	if service := documentDeps(boot, "", docs.Deps{}).SafeDeleteHooks; service != nil {
		t.Errorf("the document service holds switches %p of the safe delete, want none", service)
	}
}
