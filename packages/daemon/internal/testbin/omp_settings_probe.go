package testbin

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	operatorMaxRetries = 11
	RoleMaxRetries     = 12
	operatorMaxJobs    = 7
)

// OMPSettingsProbe runs a real worker shim against a test daemon connection.
type OMPSettingsProbe struct {
	Legion, Addr, Script, Operator, Role, Dir string
	env                                       []string
	dirs                                      []string
	listener                                  *net.UnixListener
}

func NewOMPSettingsProbe(t *testing.T, runfileEnv string, scratchVariables ...string) *OMPSettingsProbe {
	t.Helper()
	omp := OMP(t)
	legion := os.Getenv("LEGION_TEST_BUILT_LEGION")
	if legion == "" {
		legion = binary(t, runfileEnv, "compiled Legion")
		if !filepath.IsAbs(legion) {
			legion = filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(legion))
		}
	}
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
	socket := testtmp.Socket(t, "settings")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	p := &OMPSettingsProbe{
		Legion: legion, Addr: "unix://" + socket, Dir: dir, listener: listener,
		Script: filepath.Join(dir, "probe"), Operator: filepath.Join(dir, "operator.yml"), Role: filepath.Join(dir, "role.yml"),
	}
	for file, content := range map[string]string{
		p.Operator: fmt.Sprintf("retry:\n  maxRetries: %d\nasync:\n  maxJobs: %d\ntools:\n  textToolCalls: true\n", operatorMaxRetries, operatorMaxJobs),
		p.Role:     fmt.Sprintf("retry:\n  maxRetries: %d\n", RoleMaxRetries),
	} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(p.Script, []byte(`#!/bin/sh
set -eu
for name in retry.maxRetries async.maxJobs tools.intentTracing tools.textToolCalls task.crossInstance; do
  "$LEGION_PROBE_OMP" config get "$name" --json > "$LEGION_PROBE_OUTPUT/$name"
done
printf '%s' "${PI_CONFIG_FILES-}" >"$LEGION_PROBE_OUTPUT/overlays"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	p.env = append(fixtureenv.Isolated(home), "LEGION_PROBE_OMP="+omp)
	p.dirs = []string{"HOME=" + home}
	for _, name := range append(slices.Clone(scratchVariables), "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME") {
		where := filepath.Join(dir, name)
		if err := os.MkdirAll(where, 0o700); err != nil {
			t.Fatal(err)
		}
		p.dirs = append(p.dirs, name+"="+where)
	}
	return p
}

func (p *OMPSettingsProbe) Check(t *testing.T, argv, env []string, wantRetries int, wantOverlays ...string) {
	t.Helper()
	if overlays := filepath.SplitList(shimwire.EnvValue(env, "PI_CONFIG_FILES")); !slices.Equal(overlays, wantOverlays) {
		t.Errorf("launch overlays = %q, want the daemon's settings and then the configured files: %q", overlays, wantOverlays)
	}
	ctx := testwait.Context(t)
	deadline, _ := ctx.Deadline()
	if err := p.listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	acked := make(chan error, 1)
	go func() {
		acked <- func() error {
			conn, err := p.listener.Accept()
			if err != nil {
				return err
			}
			defer conn.Close()
			if err := conn.SetDeadline(deadline); err != nil {
				return err
			}
			if _, err := shimwire.NewReader(conn).ReadLine(); err != nil {
				return err
			}
			if err := shimwire.NewWriter(conn).WriteFrame(shimwire.HelloAck{}); err != nil {
				return err
			}
			_, err = io.Copy(io.Discard, conn)
			return err
		}()
	}()
	output := t.TempDir()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = p.Dir
	cmd.Env = slices.Concat(p.env, env, p.dirs, []string{"LEGION_PROBE_OUTPUT=" + output})
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("worker shim: %v\n%s", err, log)
	}
	if passed, err := os.ReadFile(filepath.Join(output, "overlays")); err != nil || string(passed) != shimwire.EnvValue(env, "PI_CONFIG_FILES") {
		t.Errorf("the worker shim gave Oh My Pi the overlays %q (%v), want those of the launch: %q", passed, err, shimwire.EnvValue(env, "PI_CONFIG_FILES"))
	}
	if err := testwait.Receive(t, "the worker shim to use the daemon connection", acked); err != nil {
		t.Fatalf("worker shim connection: %v", err)
	}
	for name, want := range map[string]any{
		"retry.maxRetries": float64(wantRetries), "async.maxJobs": float64(operatorMaxJobs),
		"tools.intentTracing": true, "tools.textToolCalls": true, "task.crossInstance": false,
	} {
		raw, err := os.ReadFile(filepath.Join(output, name))
		if err != nil {
			t.Fatal(err)
		}
		var setting struct{ Value any }
		if err := json.Unmarshal(raw, &setting); err != nil || setting.Value != want {
			t.Errorf("wrapped Oh My Pi: %s = %s, want %v (%v)", name, raw, want, err)
		}
	}
}
