package main

import (
	"bytes"
	"context"
	"flag"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// taskGPreset picks what TestTaskGAnUnknownHoldSettingDoesNotStopTheServerStart puts beside the
// sign-in settings (INFRA-9487 Task G, the G1 landing). "unknown", the default, is the two settings
// the landing presets in the production dispatch-worker template before the release that reads
// them: DISPATCH_WORKER_OUTBOX_HOLD=on and DISPATCH_CONTROLLER_DELIVERY_GATE=on. "removed" is the
// control: DISPATCH_ALLOWED_LOGINS=x, a removed setting that the server start refuses, so the
// server-start assertion must fail.
var taskGPreset = flag.String("taskg.preset", "unknown", "INFRA-9487 Task G: unknown (the two held settings) or removed (the control, DISPATCH_ALLOWED_LOGINS=x)")

// The server start (prepareStartup) reads processSettings(), which reads only the names of the
// settings table, and stops only when resolveBootConfig refuses. `envoy-dispatch config check`
// scans every name of the process environment and refuses a DISPATCH_ name the table does not
// declare. The test puts the sign-in settings of signInEnvironment (the helper of bootEnvironment),
// an empty XDG_CONFIG_HOME (as the config check's own tests give it, so it reads no user envoy.json)
// and the preset into the process environment, then asks (1) the server start's own reader and
// (2) the config check, both in this process.
func TestTaskGAnUnknownHoldSettingDoesNotStopTheServerStart(t *testing.T) {
	var preset map[string]string
	switch *taskGPreset {
	case "unknown":
		preset = map[string]string{"DISPATCH_WORKER_OUTBOX_HOLD": "on", "DISPATCH_CONTROLLER_DELIVERY_GATE": "on"}
	case "removed":
		preset = map[string]string{"DISPATCH_ALLOWED_LOGINS": "x"}
	default:
		t.Fatalf("-taskg.preset=%q: want unknown or removed", *taskGPreset)
	}
	t.Logf("TASKG preset=%s: %v", *taskGPreset, preset)
	t.Logf("TASKG cleared from the process environment: %v", clearTaskGEnvironment(t))

	ctx := context.Background()
	base := signInEnvironment(map[string]string{"XDG_CONFIG_HOME": t.TempDir()})
	setTaskGEnvironment(t, base)
	var baseOut, baseErr bytes.Buffer
	baseCode := configCommand(ctx, []string{"check"}, processSettings(), &baseOut, &baseErr)
	t.Logf("TASKG config check without the preset: exit %d, stdout %q, stderr %q", baseCode, baseOut.String(), baseErr.String())

	values := maps.Clone(base)
	maps.Copy(values, preset)
	setTaskGEnvironment(t, values)
	env := processSettings()
	for _, name := range slices.Sorted(maps.Keys(preset)) {
		_, read := env[name]
		t.Logf("TASKG %s in the process environment: %t; among the server start's setting values: %t", name, os.Getenv(name) == preset[name], read)
	}

	if _, err := resolveBootConfig(env); err != nil {
		t.Errorf("TASKG (1) server start: resolveBootConfig(processSettings()) = %v; want no error", err)
	} else {
		t.Logf("TASKG (1) server start: resolveBootConfig(processSettings()) returned no error")
	}
	if _, err := resolveBootConfig(envGetter(values)); err != nil {
		t.Logf("TASKG helper path: resolveBootConfig(envGetter(values)) = %v", err)
	} else {
		t.Logf("TASKG helper path: resolveBootConfig(envGetter(values)) returned no error")
	}

	var stdout, stderr bytes.Buffer
	code := configCommand(ctx, []string{"check"}, env, &stdout, &stderr)
	t.Logf("TASKG (2) config check with the preset: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	const want = "DISPATCH_WORKER_OUTBOX_HOLD: unknown\n"
	if code != 1 || !strings.Contains(stderr.String(), want) {
		t.Errorf("TASKG (2) config check: exit %d, stderr %q; want exit 1 and a stderr holding %q", code, stderr.String(), want)
	}
	if strings.Contains(baseErr.String(), "DISPATCH_WORKER_OUTBOX_HOLD") {
		t.Errorf("TASKG the config check named DISPATCH_WORKER_OUTBOX_HOLD before the preset was set: %q", baseErr.String())
	}
}

// clearTaskGEnvironment unsets, until the test ends, each variable of the process environment that
// is a DISPATCH_ name or a name the server start reads, so the process environment holds the test's
// settings alone. It returns the names it unset.
func clearTaskGEnvironment(t *testing.T) []string {
	t.Helper()
	read := processSettings()
	var cleared []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		_, inTable := read[name]
		if name == "" || !inTable && !strings.HasPrefix(name, "DISPATCH_") {
			continue
		}
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
		cleared = append(cleared, name)
	}
	slices.Sort(cleared)
	return cleared
}

func setTaskGEnvironment(t *testing.T, values map[string]string) {
	t.Helper()
	for name, value := range values {
		t.Setenv(name, value)
	}
}
