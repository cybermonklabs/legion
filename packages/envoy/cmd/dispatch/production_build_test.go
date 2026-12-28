package main

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

func runProductionBuild(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	command := releaseCommand(t, env, args...)
	command.Path = cmdtest.Build(t, "envoy-dispatch")
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	var exit *exec.ExitError
	if err := command.Run(); err != nil && !errors.As(err, &exit) {
		t.Fatalf("run the production build with %q: %v", args, err)
	}
	return command.ProcessState.ExitCode(), out.String(), errOut.String()
}

func TestTheProductionServerRefusesToStartWithATestSetting(t *testing.T) {
	t.Parallel()
	for _, name := range dispatchdTestSettingNames {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := name + " is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it"
			if code, out, errOut := runProductionBuild(t, map[string]string{name: "1"}); code != 1 || !strings.Contains(out+errOut, want) {
				t.Errorf("the production server started with %s=1 ended with %d, want 1 and %q:\n%s%s", name, code, want, out, errOut)
			}
		})
	}
}

func TestTheProductionMigrateNamesEveryTestSettingBeforeItOpensTheDatabase(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	env := map[string]string{
		"DATABASE_URL":               "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
		"DISPATCH_TEST_DATABASE_URL": "postgres://test@127.0.0.1:1/never-read", "DISPATCH_TEST_BUILD": "1",
	}
	for _, name := range dispatchdTestSettingNames {
		env[name] = "1"
	}
	code, out, errOut := runProductionBuild(t, env, "migrate")
	if code != 1 || out != "" {
		t.Errorf("migrate with every test setting set ended with %d and printed %q, want 1 and nothing", code, out)
	}
	for _, name := range dispatchdTestSettingNames {
		if !strings.Contains("\n"+errOut, "\n"+name+": refused\n") {
			t.Errorf("migrate did not name %s as refused:\n%s", name, errOut)
		}
	}
	for _, name := range []string{"DISPATCH_TEST_DATABASE_URL", "DISPATCH_TEST_BUILD"} {
		if strings.Contains(errOut, name) {
			t.Errorf("migrate named %s, which is a setting of neither build:\n%s", name, errOut)
		}
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("migrate opened %d connections to the database, want none", got)
	}
}

func TestTheProductionSettingsTableHoldsNoTestSetting(t *testing.T) {
	t.Parallel()
	code, out, errOut := runProductionBuild(t, nil, "settings")
	if code != 0 || !strings.Contains(out, `"DATABASE_URL"`) || strings.Contains(out, "DISPATCH_TEST_") {
		t.Errorf("the production build's settings ended with %d, want 0, DATABASE_URL and no DISPATCH_TEST_ setting:\n%s%s", code, out, errOut)
	}
}
