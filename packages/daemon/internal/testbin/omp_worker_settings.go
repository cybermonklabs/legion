package testbin

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const probeMaxJobs = 7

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
	background := "eval:\n  autoBackground:\n    enabled: false\n"
	operator := background + "async:\n  maxJobs: " + strconv.Itoa(probeMaxJobs) + "\n"
	for file, content := range map[string]string{p.Operator: operator, p.Role: background} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(p.Script, []byte(`#!/bin/sh
set -u
for name in async.maxJobs async.enabled bash.autoBackground.enabled eval.autoBackground.enabled; do
  "$LEGION_PROBE_OMP" config get "$name" --json >"$LEGION_PROBE_OUTPUT/$name" 2>"$LEGION_PROBE_OUTPUT/$name.stderr" ||
    echo "$?" >"$LEGION_PROBE_OUTPUT/$name.exit"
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

func (p *OMPSettingsProbe) WithoutRuntimeOverlay(env []string, configured ...string) []string {
	const variable = "PI_CONFIG_FILES"
	files := filepath.SplitList(shimwire.EnvValue(env, variable))
	files = slices.DeleteFunc(files, func(file string) bool { return !slices.Contains(configured, file) })
	return append(shimwire.WithoutEnv(env, variable), variable+"="+strings.Join(files, string(filepath.ListSeparator)))
}

// Check runs argv, the worker shim, against the probe's daemon connection and reads back, through the
// Oh My Pi it wraps, the operator overlay's async.maxJobs and the background settings. An Oh My Pi that
// registers none of async.enabled, bash.autoBackground.enabled and eval.autoBackground.enabled (19 and
// later) backgrounds bash and eval with no setting, so wantPython and wantBash bind only an Oh My Pi
// that registers them.
func (p *OMPSettingsProbe) Check(t *testing.T, argv, env []string, wantPython, wantBash bool, wantOverlays ...string) {
	t.Helper()
	overlays := filepath.SplitList(shimwire.EnvValue(env, "PI_CONFIG_FILES"))
	if len(overlays) < len(wantOverlays) || !slices.Equal(overlays[:len(wantOverlays)], wantOverlays) {
		t.Errorf("launch overlays = %q, want the configured files first: %q", overlays, wantOverlays)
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
	if raw, registered := probedSetting(t, output, "async.maxJobs"); !registered {
		t.Errorf("wrapped Oh My Pi refuses async.maxJobs as unknown, which Oh My Pi 18 and 19 both register")
	} else {
		var setting struct{ Value *float64 }
		if err := json.Unmarshal(raw, &setting); err != nil || setting.Value == nil || *setting.Value != probeMaxJobs {
			t.Errorf("wrapped Oh My Pi: async.maxJobs = %s, want %d from the operator overlay (%v)", raw, probeMaxJobs, err)
		} else {
			t.Logf("wrapped Oh My Pi: async.maxJobs = %d, from the operator overlay", probeMaxJobs)
		}
	}
	want := map[string]bool{"async.enabled": true, "bash.autoBackground.enabled": wantBash, "eval.autoBackground.enabled": wantPython}
	names := slices.Sorted(maps.Keys(want))
	var unknown []string
	for _, name := range names {
		raw, registered := probedSetting(t, output, name)
		if !registered {
			unknown = append(unknown, name)
			continue
		}
		var setting struct{ Value *bool }
		if err := json.Unmarshal(raw, &setting); err != nil || setting.Value == nil || *setting.Value != want[name] {
			t.Errorf("wrapped Oh My Pi: %s = %s, want %t (%v)", name, raw, want[name], err)
			continue
		}
		t.Logf("wrapped Oh My Pi: %s = %t", name, *setting.Value)
	}
	switch len(unknown) {
	case 0:
	case len(names):
		t.Logf("wrapped Oh My Pi registers none of %q: it backgrounds slow bash commands and eval cells, and keeps background jobs, with no setting, so bash %t and Python %t bind only an Oh My Pi that registers them",
			names, wantBash, wantPython)
	default:
		t.Errorf("wrapped Oh My Pi refuses %q as unknown settings but registers the rest of %q", unknown, names)
	}
}

func probedSetting(t *testing.T, output, name string) (raw []byte, registered bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(output, name))
	if err != nil {
		t.Fatal(err)
	}
	code, err := os.ReadFile(filepath.Join(output, name+".exit"))
	if errors.Is(err, fs.ErrNotExist) {
		return raw, true
	}
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := os.ReadFile(filepath.Join(output, name+".stderr"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stderr), "Unknown setting: "+name) {
		t.Fatalf("wrapped Oh My Pi: config get %s exited %s:\n%s", name, strings.TrimSpace(string(code)), stderr)
	}
	return nil, false
}
