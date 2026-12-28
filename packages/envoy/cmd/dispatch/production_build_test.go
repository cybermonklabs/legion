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
