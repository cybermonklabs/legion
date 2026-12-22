package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
)

// Under runtime tmux, `legion config check` refuses, with exit 1 and no Config OK, a file
// role_config_files names that a pane of the role could not read, naming the role and the file, as
// boot does before any pane starts; a file that is there passes.
//
//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckRefusesARoleOverlayThePaneCannotRead(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (legiontest.LegionState).
	legiontest.LegionState(t)
	dir := t.TempDir()
	present, missing := filepath.Join(dir, "fallback.yml"), filepath.Join(dir, "missing.yml")
	if err := os.WriteFile(present, []byte("retry:\n  modelFallback: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Each path is a YAML double-quoted string: a plain scalar ends or turns into a flow indicator at
	// a '?', ',' or ']' the test's temporary directory may hold.
	config, _ := workflowConfig(t, 13370, "role_config_files: {implementer: ["+strconv.Quote(present)+"]}\n")
	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	if want := demoCheckConfigOK + tmuxCapabilityGaps + tmuxPauseUnavailable; code != 0 || out.String() != want || errb.Len() != 0 {
		t.Fatalf("a present overlay: exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}

	config, _ = workflowConfig(t, 13370, "role_config_files: {implementer: ["+strconv.Quote(present)+", "+strconv.Quote(missing)+"]}\n")
	out.Reset()
	errb.Reset()
	code = runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	want := "legion config check: role_config_files.implementer names " + missing + ", which the implementer's Oh My Pi could not read: stat " + missing + ": no such file or directory\n"
	if code != 1 || out.Len() != 0 || errb.String() != want {
		t.Fatalf("a missing overlay: exit code = %d, stdout %q, stderr %q; want 1, nothing, and %q", code, out.String(), errb.String(), want)
	}
}

// Under runtime kubernetes, `legion config check` refuses a role's overlay no mount of the
// operator's pod block holds, since no pod could read it, and passes one a mount holds; whether the
// ConfigMap holds the key is the image probe's to read.
//
//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckRefusesARoleOverlayNoPodMountHolds(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (legiontest.LegionState).
	legiontest.LegionState(t)
	const pod = "    pod:\n" +
		"      volumes:\n" +
		"        - {name: operator-route, config_map: {name: legion-operator-route}}\n" +
		"      volume_mounts:\n" +
		"        - {volume: operator-route, mount_path: /etc/legion-operator}\n"
	const secretsGap = "" // the fixture's broker, which dispatch_url needs, closes the secrets row
	const pluginsGap = "plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none relaunches no process on another plugin contract\n"

	config := legiontest.KubernetesCheckConfig(t, pod+"role_config_files: {implementer: [/etc/legion-operator/fallback.yml], merger: [/etc/legion-operator/fallback.yml]}\n")
	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	if want := demoCheckConfigOK + secretsGap + defaultCacheLine + pluginsGap; code != 0 || out.String() != want || errb.Len() != 0 {
		t.Fatalf("a mounted overlay: exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}

	config = legiontest.KubernetesCheckConfig(t, pod+"role_config_files: {tester: [/etc/legion-fallback/fallback.yml]}\n")
	out.Reset()
	errb.Reset()
	code = runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	want := "legion config check: role_config_files.tester entry /etc/legion-fallback/fallback.yml is under no runtime.kubernetes.pod.volume_mounts mount_path: a role's pod and the image probe's see only the image and the operator's mounts, so mount the ConfigMap that holds it there\n"
	if code != 1 || out.Len() != 0 || errb.String() != want {
		t.Fatalf("an unmounted overlay: exit code = %d, stdout %q, stderr %q; want 1, nothing, and %q", code, out.String(), errb.String(), want)
	}
}

// A role whose check timed out on one run and refused on a later one is refused: the timeout is
// printed, then the refusal line the daemon reads, and the exit is 1; a role that only timed out
// passes with the timeout printed.
func TestProbeImageRefusesARoleOverlayAfterATimeout(t *testing.T) {
	t.Parallel()
	timedOut := errors.New("omp config get retry.modelFallback --json under PI_CONFIG_FILES /a.yml: timed out after 1m0s")
	for _, tc := range []struct {
		name, why string
		code      int
	}{
		{"a refusal after the timeout", "Oh My Pi refuses /b.yml: error: Failed to parse config overlay /b.yml", 1},
		{"the timeout alone", "", 0},
	} {
		var stderr bytes.Buffer
		code, noVerdict := checkRoleOverlays(context.Background(), []roleOverlays{{role: "merger", files: []string{"/a.yml", "/b.yml"}}}, func([]string, []string) (string, error) { return tc.why, timedOut }, &stderr)
		if code != tc.code || !strings.Contains(stderr.String(), "timed out after 1m0s") {
			t.Errorf("%s: exit %d, stderr %q; want %d and the timeout", tc.name, code, stderr.String(), tc.code)
		}
		if len(noVerdict) != 0 {
			t.Errorf("%s: steps with no verdict %q under a live context, want none", tc.name, noVerdict)
		}
		if refused := strings.Contains(stderr.String(), bootprobe.RoleOverlaysRefusedLine("merger", tc.why)); refused != (tc.why != "") {
			t.Errorf("%s: stderr %q, refusal line printed %t", tc.name, stderr.String(), refused)
		}
	}
}

// The probe Sandbox passes a role one --role-config-files value per arm of each declared
// experiment that names overlays (runtime/sandbox's probeManifest), so the flag takes a role more
// than once rather than refusing the second occurrence, and every occurrence is read on its own:
// the union of two arms is a configuration no launch produces, and Oh My Pi may take each arm and
// refuse the pair. A value two roles share is still read once, and so is each overlay that is
// read on its own: the role's own file stands in both arms' values and Oh My Pi answers for it
// once.
func TestTheRoleConfigFilesFlagTakesARoleOncePerArmAndReadsEach(t *testing.T) {
	t.Parallel()
	own := []string{"/etc/legion-operator/tester.yml"}
	alpha, beta := append(slices.Clone(own), "/etc/legion-alpha/alpha.yml"), append(slices.Clone(own), "/etc/legion-beta/beta.yml")
	var flag roleConfigFilesFlag
	for _, value := range []string{
		bootprobe.RoleConfigFilesValue("tester", alpha),
		bootprobe.RoleConfigFilesValue("tester", beta),
		bootprobe.RoleConfigFilesValue("merger", alpha),
	} {
		if err := flag.Set(value); err != nil {
			t.Fatalf("the flag refused %q: %v; a role is named once per arm", value, err)
		}
	}
	if len(flag) != 3 {
		t.Fatalf("the flag holds %d entries, want one per occurrence: %v", len(flag), flag)
	}

	var read, alone [][]string
	var stderr bytes.Buffer
	code, noVerdict := checkRoleOverlays(context.Background(), flag, func(value, own []string) (string, error) {
		read = append(read, value)
		alone = append(alone, own)
		return "", nil
	}, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("checkRoleOverlays = %d, stderr %q; want 0 and nothing", code, stderr.String())
	}
	if len(noVerdict) != 0 {
		t.Errorf("checkRoleOverlays steps with no verdict = %q under a live context, want none", noVerdict)
	}
	if want := [][]string{alpha, beta}; !reflect.DeepEqual(read, want) {
		t.Errorf("the probe read %q, want each arm on its own and the merger's repeat of the first read once: %q", read, want)
	}
	want := [][]string{alpha, {"/etc/legion-beta/beta.yml"}}
	if !reflect.DeepEqual(alone, want) {
		t.Errorf("the probe read %q on their own, want %q: the role's own file is read alone once, not once per arm", alone, want)
	}
}
