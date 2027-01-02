package testbin

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	operatorMaxRetries = 11
	RoleMaxRetries     = 12
	operatorMaxJobs    = 7
)

// OMPSettingsProbe is a program for the place of the agent: it asks a real Oh My Pi which settings it has in the
// environment that the agent gets.
type OMPSettingsProbe struct {
	Script, Operator, Role, Dir string
	output                      string
	env                         []string
}

func NewOMPSettingsProbe(t *testing.T) *OMPSettingsProbe {
	t.Helper()
	omp := OMP(t)
	dir := OMPDir(t)
	home := filepath.Join(dir, "home")
	OMPHome(t, omp, home)
	for _, profile := range []string{"agent", filepath.Join("profiles", "legion", "agent")} {
		agent := filepath.Join(home, ".omp", profile)
		if err := os.MkdirAll(agent, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agent, "config.yml"), []byte("tools:\n  intentTracing: false\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := &OMPSettingsProbe{
		Dir: dir, Script: filepath.Join(dir, "probe"), Operator: filepath.Join(dir, "operator.yml"), Role: filepath.Join(dir, "role.yml"),
		output: filepath.Join(dir, "settings"), env: fixtureenv.Isolated(home),
	}
	if err := os.Mkdir(p.output, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, content := range map[string]string{
		p.Operator: fmt.Sprintf("retry:\n  maxRetries: %d\nasync:\n  maxJobs: %d\ntools:\n  textToolCalls: true\n", operatorMaxRetries, operatorMaxJobs),
		p.Role:     fmt.Sprintf("retry:\n  maxRetries: %d\n", RoleMaxRetries),
	} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	scratch := ""
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "TMPDIR"} {
		where := filepath.Join(dir, name)
		if err := os.MkdirAll(where, 0o700); err != nil {
			t.Fatal(err)
		}
		scratch += "export " + name + "=" + shellprefix.Word(where) + "\n"
	}
	out := shellprefix.Word(p.output)
	if err := os.WriteFile(p.Script, []byte("#!/bin/sh\nset -eu\nexport HOME="+shellprefix.Word(home)+"\n"+scratch+
		"for name in retry.maxRetries async.maxJobs tools.intentTracing tools.textToolCalls task.crossInstance; do\n"+
		"  "+shellprefix.Word(omp)+" config get \"$name\" --json > "+out+"/\"$name\"\ndone\n"+
		"printf '%s' \"${PI_CONFIG_FILES-}\" > "+out+"/overlays.new\nmv "+out+"/overlays.new "+out+"/overlays\n"+
		"[ -n \"${LEGION_PROBE_ENDS-}\" ] || exec sleep 300\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// Run runs the probe with the environment of a start.
func (p *OMPSettingsProbe) Run(t *testing.T, env []string) {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), p.Script)
	cmd.Dir, cmd.Env = p.Dir, slices.Concat(p.env, env, []string{"LEGION_PROBE_ENDS=1"})
	if said, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the probe: %v\n%s", err, said)
	}
}

// Check waits for the settings that the probe read.
func (p *OMPSettingsProbe) Check(t *testing.T, wantRetries int, wantOverlays ...string) {
	t.Helper()
	passed := testwait.Until(t, "the settings of the probe", func() (string, bool) {
		raw, err := os.ReadFile(filepath.Join(p.output, "overlays"))
		return string(raw), err == nil
	})
	if overlays := filepath.SplitList(passed); !slices.Equal(overlays, wantOverlays) {
		t.Errorf("the overlays of Oh My Pi are %q, want the daemon's settings and then the configured files: %q", overlays, wantOverlays)
	}
	for name, want := range map[string]any{
		"retry.maxRetries": float64(wantRetries), "async.maxJobs": float64(operatorMaxJobs),
		"tools.intentTracing": true, "tools.textToolCalls": true, "task.crossInstance": false,
	} {
		raw, err := os.ReadFile(filepath.Join(p.output, name))
		if err != nil {
			t.Fatal(err)
		}
		var setting struct{ Value any }
		if err := json.Unmarshal(raw, &setting); err != nil || setting.Value != want {
			t.Errorf("Oh My Pi has %s = %s, want %v (%v)", name, raw, want, err)
		}
	}
}
