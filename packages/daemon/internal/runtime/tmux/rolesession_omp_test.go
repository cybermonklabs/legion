package tmux

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

//nolint:paralleltest // testbin.OMPDir points the process's TMPDIR at its directory (t.Setenv).
func TestEveryRolesOhMyPiHasAsyncAndAutoBackgroundOnInAPodAndInAPane(t *testing.T) {
	omp := testbin.OMP(t)
	dir := testbin.OMPDir(t)
	home := filepath.Join(dir, "home")
	testbin.OMPHome(t, omp, home)
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	operator, roleOverlay := filepath.Join(dir, "operator.yml"), filepath.Join(dir, "role.yml")
	for file, body := range map[string]string{
		operator: "compaction:\n  remoteEndpoint: https://operator.example/compact\n" +
			"eval:\n  autoBackground:\n    enabled: false\n",
		roleOverlay: "retry:\n  modelFallback: true\n",
	} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bare := []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	keys := []string{"async.enabled", "bash.autoBackground.enabled"}
	read := func(t *testing.T, key string, env []string) bool {
		t.Helper()
		cmd := exec.Command(omp, "config", "get", key, "--json")
		cmd.Dir, cmd.Env = work, env
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("omp config get %s: %v", key, err)
		}
		var setting struct{ Value any }
		if err := json.Unmarshal(out, &setting); err != nil {
			t.Fatalf("omp config get %s printed %q: %v", key, out, err)
		}
		on, ok := setting.Value.(bool)
		if !ok {
			t.Fatalf("omp config get %s read %#v, want a boolean", key, setting.Value)
		}
		return on
	}
	noOverlay := map[string]bool{}
	for _, key := range keys {
		noOverlay[key] = read(t, key, bare)
	}
	named := func(env []string, name string) string {
		value := ""
		for _, pair := range env {
			if after, found := strings.CutPrefix(pair, name+"="); found {
				value = after
			}
		}
		return value
	}
	wantOverlays := operator + ":" + roleOverlay
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleArchitect, claim.RoleController} {
		spec := testSpec()
		if role == claim.RoleController {
			spec = controllerSpec(t, "omp")
		} else {
			spec.Role = role
		}
		for layout, environment := range map[string]func(*testing.T) []string{
			"a pod": func(t *testing.T) []string {
				t.Helper()
				return append(podsafety.Apply(append(append([]string{}, bare...), "PI_CONFIG_FILES="+wantOverlays)), "TMPDIR="+dir)
			},
			"a pane": func(t *testing.T) []string {
				t.Helper()
				in := PaneInputs{StateDir: t.TempDir(), PiConfigFiles: []string{operator}, RoleConfigFiles: []string{roleOverlay}}
				variables, err := PaneVariables(spec, in, nil)
				if err != nil {
					t.Fatal(err)
				}
				return append(variables, bare...)
			},
		} {
			t.Run(string(role)+" in "+layout, func(t *testing.T) {
				env := environment(t)
				if got := named(env, "PI_CONFIG_FILES"); got != wantOverlays {
					t.Errorf("the %s's PI_CONFIG_FILES in %s = %q, want %q: Legion names no settings overlay of its own", role, layout, got, wantOverlays)
				}
				if layout == "a pane" {
					got := named(env, "LEGION_OMP_WORKER_SETTINGS") == "1"
					if want := role != claim.RoleController; got != want {
						t.Errorf("the %s pane told the shim to add worker settings = %t, want %t", role, got, want)
					}
				}
				if spec.UsesOMPWorkerSettings() {
					var cleanup func()
					var err error
					env, cleanup, err = runtime.OMPWorkerSettings(env)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(cleanup)
					if got := named(env, "PI_CONFIG_FILES"); !strings.HasPrefix(got, wantOverlays+":") {
						t.Fatalf("the worker overlay displaced the operator's or role's overlays: %q", got)
					}
				}
				for _, key := range keys {
					got := read(t, key, env)
					if !got || got != noOverlay[key] {
						t.Errorf("the %s's Oh My Pi in %s reads %s %v, and the same binary under HOME and PATH alone reads it %v: want the pinned default",
							role, layout, key, got, noOverlay[key])
					}
				}
				python := read(t, "eval.autoBackground.enabled", env)
				if want := role != claim.RoleController; python != want {
					t.Errorf("the %s's Oh My Pi in %s reads eval.autoBackground.enabled = %t, want %t", role, layout, python, want)
				}
				t.Logf("Oh My Pi reads eval.autoBackground.enabled = %t", python)
			})
		}
	}
}
