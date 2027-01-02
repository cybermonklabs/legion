package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/fixtureenv"
	"github.com/sjawhar/envoy/programfile"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/control"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/statelock"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legiond_cmd_test", func() int { return testwait.Run(m) }))
}

func legionState(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", home)
	return registry.Path(nil, home)
}

func claim(t *testing.T, path string, e registry.Entry) {
	t.Helper()
	held, ok, err := registry.Claim(path, e)
	if err != nil || !ok {
		t.Fatalf("claim %s: held=%+v, ok=%v, err=%v", e.Team, held, ok, err)
	}
}

func bazelFixture(t *testing.T, root, variable string) string {
	t.Helper()
	relative := os.Getenv(variable)
	if relative == "" {
		t.Fatalf("%s is unset for the Bazel test", variable)
	}
	path, err := testbuild.Runfile(root, relative)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func buildLegion(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		for _, fixture := range [][2]string{{"legion", "LEGIOND_TEST_CLI"}, {"legiond", "LEGIOND_TEST_DAEMON"}} {
			src, err := os.Open(bazelFixture(t, root, fixture[1]))
			if err != nil {
				t.Fatal(err)
			}
			err = programfile.Write(filepath.Join(dir, fixture[0]), os.O_EXCL, 0700, src)
			closeErr := src.Close()
			if err := errors.Join(err, closeErr); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(dir, "legion")
	}
	for _, name := range []string{"legion", "legiond"} {
		build := exec.Command("go", "build", "-o", filepath.Join(dir, name), "../"+name)
		build.Dir = testcheckout.Dir(t)
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	}
	return filepath.Join(dir, "legion")
}

func TestASecondDaemonOnOneStateDirectoryIsRefused(t *testing.T) {
	daemonLifecycle(t, true)
}

func TestLegionStopStopsLegiond(t *testing.T) {
	daemonLifecycle(t, false)
}

func daemonLifecycle(t *testing.T, checkSecond bool) {
	t.Helper()
	// Not parallel: the registry home is process-wide.
	fixtureenv.Unset(t, "OMP_CONFIG_ROOT", "PI_CONFIG_DIR", "PI_CODING_AGENT_DIR", "XDG_DATA_HOME", "PI_PROFILE")
	t.Setenv("OMP_PROFILE", "legion")
	legions := legionState(t)
	dsn := testpg.Clone(t, "state_lock")
	plantBrokenSidecars(t, legions)
	_, natsURL := testnats.StartInProcess(t)
	dir := testtmp.Dir(t, control.SocketName)
	t.Setenv("PATH", workerbin.LauncherDir(dir)+string(filepath.ListSeparator)+os.Getenv("PATH"))
	home := t.TempDir()
	profile := filepath.Dir(testbin.WriteOMPProfile(t, home, "", ""))
	plugins := filepath.Join(profile, "plugins", "node_modules", "@sjawhar")
	pluginRel, err := filepath.Rel(home, plugins)
	if err != nil {
		t.Fatal(err)
	}
	for _, plugin := range []string{"pi-legion", "pi-envoy", "pi-dispatch"} {
		p := filepath.Join(plugins, plugin)
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"name":"@sjawhar/%s","version":"1.0.0","legion":{"daemonApiVersion":%d}}`, plugin, api.DaemonAPIVersion())
		if err := os.WriteFile(filepath.Join(p, "package.json"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
	}
	envoyBin := filepath.Join(plugins, "pi-envoy", "bin")
	if err := os.MkdirAll(envoyBin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(envoyBin, "dispatch"), []byte("#!/bin/sh\nexec \"${0%/pi-envoy/bin/dispatch}/pi-dispatch/bin/dispatch\" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	dispatch := filepath.Join(plugins, "pi-dispatch")
	for _, subdir := range []string{"bin", "dist"} {
		if err := os.MkdirAll(filepath.Join(dispatch, subdir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := execfile.Write(filepath.Join(dispatch, "bin", "dispatch"), []byte("#!/bin/sh\n[ \"$#\" = 1 ] && [ \"$1\" = --help ] && [ -f \"${0%/bin/dispatch}/dist/dispatch.js\" ]\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dispatch, "dist", "dispatch.js"), []byte(`throw new Error("the boot fixture runs no Dispatch command")`), 0600); err != nil {
		t.Fatal(err)
	}
	omp := filepath.Join(home, "omp")
	script := "#!/bin/sh\nif [ \"$1\" = --help ]; then\n" +
		"echo '      --resume-in-cwd                   Keep the launch directory with a named --resume or --restore without moving the session file'\n" +
		"echo '      --session-id=<value>              Resume the session with this id (a lowercase UUID), or start a new session under it'\n" +
		"exit 0\nfi\nif [ \"$1\" = models ]; then\n" +
		"echo LEGION_PLUGIN_LOADED=yes >&2\n" +
		fmt.Sprintf("echo \"LEGION_PLUGIN_LOADED_FROM=file://$HOME/%s/pi-legion/dist/legion.js\" >&2\n", pluginRel) +
		"echo LEGION_PLUGIN_ENVOY_INTERFACE=1 >&2\n" +
		"echo LEGION_ENVOY_INTERFACE=1 >&2\n" +
		fmt.Sprintf("echo \"LEGION_ENVOY_LOADED_FROM=file://$HOME/%s/pi-envoy/dist/envoy.js\" >&2\n", pluginRel) +
		"[ -z \"$LEGION_PROMPT_AGENTS\" ] || echo LEGION_PROMPT_AGENTS=resolved >&2\n" +
		"[ -z \"$LEGION_PROMPT_AGENTS\" ] || echo LEGION_AGENT_MODELS=resolved >&2\n" +
		"[ -z \"$LEGION_PROMPT_SKILLS\" ] || echo LEGION_PROMPT_SKILLS=resolved >&2\nexit 0\nfi\nexit 1\n"
	if err := execfile.Write(omp, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(home, "operator-token")
	if err := os.WriteFile(token, []byte("operator-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	fd, err := listener.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fd.Close() }()
	defer func() { _ = listener.Close() }()
	config := filepath.Join(home, "first.yaml")
	body := fmt.Sprintf("project: FIRST\nport: %d\npostgres_dsn: %s\nstate_dir: %s\noperator_token_file: %s\nnats_urls: [%s]\n", port, dsn, dir, token, natsURL)
	if err := os.WriteFile(config, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(home, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	binary := buildLegion(t)
	cmd := exec.Command(binary, "start", "--config", config)
	cmd.Env = append(os.Environ(), "HOME="+home, "LEGION_OMP_PATH="+omp, "LEGION_LISTEN_FD=3")
	cmd.ExtraFiles = []*os.File{fd}
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	health := fmt.Sprintf("http://127.0.0.1:%d/healthz", port)
	probe := &http.Client{Timeout: time.Second}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, health, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := probe.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case err := <-done:
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("first daemon exited before health: %v\n%s", err, data)
		case <-ctx.Done():
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("first daemon did not become healthy: %v\n%s", ctx.Err(), data)
		case <-time.After(50 * time.Millisecond):
		}
	}
	for _, args := range [][]string{{"status", "FIRST"}, {"legions", "--json"}} {
		read := exec.CommandContext(ctx, binary, args...)
		read.Env = append(os.Environ(), "HOME="+home)
		output, err := read.CombinedOutput()
		if err != nil || !strings.Contains(string(output), "FIRST") {
			t.Fatalf("legion %v = %v, %s", args, err, output)
		}
		if args[0] == "status" && !strings.Contains(string(output), "healthy") {
			t.Fatalf("status did not report a healthy daemon: %s", output)
		}
		if args[0] == "legions" {
			var entries []map[string]any
			if err := json.Unmarshal(output, &entries); err != nil || len(entries) != 4 {
				t.Fatalf("legions did not enumerate the three broken entries and FIRST: %v, %s", err, output)
			}
		}
	}
	second := filepath.Join(home, "second.yaml")
	if err := os.WriteFile(second, []byte(strings.Replace(body, "project: FIRST", "project: SECOND", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if checkSecond {
		otherState := t.TempDir()
		other := exec.CommandContext(ctx, binary, "start", "--config", second)
		other.Env = append(os.Environ(), "HOME="+home, "LEGION_OMP_PATH="+omp, "XDG_STATE_HOME="+otherState)
		output, err := other.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), fmt.Sprintf("pid %d", cmd.Process.Pid)) || strings.Contains(string(output), "took its project's hold") {
			t.Fatalf("second daemon = %v, %s", err, output)
		}
		return
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("crashed daemon exited successfully")
		}
	case <-ctx.Done():
		t.Fatalf("crashed daemon did not exit: %v", ctx.Err())
	}
	for _, name := range []string{statelock.FileName, control.SocketName} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("crash left no %s: %v", name, err)
		}
	}
	replacement := exec.Command(binary, "start", "--config", second)
	replacement.Env = append(os.Environ(), "HOME="+home, "LEGION_OMP_PATH="+omp, "LEGION_LISTEN_FD=3")
	replacement.ExtraFiles = []*os.File{fd}
	replacement.Stderr = log
	if err := replacement.Start(); err != nil {
		t.Fatal(err)
	}
	replacementDone := make(chan error, 1)
	go func() { replacementDone <- replacement.Wait() }()
	t.Cleanup(func() { _ = replacement.Process.Kill() })
	for {
		id, err := control.Ask(ctx, filepath.Join(dir, control.SocketName))
		if err == nil && id.Project == "SECOND" && id.PID == replacement.Process.Pid {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, health, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := probe.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					break
				}
			}
		}
		select {
		case err := <-replacementDone:
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("replacement exited before health: %v\n%s", err, data)
		case <-ctx.Done():
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("replacement did not become healthy: %v\n%s", ctx.Err(), data)
		case <-time.After(50 * time.Millisecond):
		}
	}
	restart := exec.Command(binary, "restart", "SECOND")
	restart.Env = append(os.Environ(), "HOME="+home, "LEGION_OMP_PATH="+omp, "LEGION_LISTEN_FD=3")
	restart.ExtraFiles = []*os.File{fd}
	restart.Stderr = log
	if err := restart.Start(); err != nil {
		t.Fatal(err)
	}
	restartedDone := make(chan error, 1)
	go func() { restartedDone <- restart.Wait() }()
	t.Cleanup(func() { _ = restart.Process.Kill() })
	select {
	case err := <-replacementDone:
		if err != nil {
			t.Fatalf("daemon stopped by restart: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("restart did not stop the daemon: %v", ctx.Err())
	}
	for {
		id, err := control.Ask(ctx, filepath.Join(dir, control.SocketName))
		if err == nil && id.PID == restart.Process.Pid {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, health, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := probe.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					break
				}
			}
		}
		select {
		case err := <-restartedDone:
			t.Fatalf("restart exited before health: %v", err)
		case <-ctx.Done():
			t.Fatalf("restarted daemon did not become healthy: %v", ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
	const stopTimeout = 30 * time.Second
	stopCtx, stopCancel := context.WithTimeout(ctx, stopTimeout)
	defer stopCancel()
	stop := exec.CommandContext(stopCtx, binary, "stop", "--config", second)
	stop.Env = append(os.Environ(), "HOME="+home)
	if output, err := stop.CombinedOutput(); err != nil || !strings.Contains(string(output), "stopped") {
		t.Fatalf("legion stop = %v, %s", err, output)
	}
	select {
	case err := <-restartedDone:
		if err != nil {
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("replacement stopped: %v\n%s", err, data)
		}
	case <-stopCtx.Done():
		t.Fatalf("replacement did not exit within %s: %v", stopTimeout, stopCtx.Err())
	}
	if _, found, err := registry.Find(legions, "SECOND"); err != nil || found {
		t.Fatalf("stopped daemon remains registered: found=%v, err=%v", found, err)
	}
	logged, err := os.ReadFile(log.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logged), "\"binary\":\"legiond\"") || !strings.Contains(string(logged), "control stop requested") || strings.Contains(string(logged), "terminated signal received") {
		t.Fatalf("daemon log does not show control-only stop by legiond: %s", logged)
	}
	third := exec.Command(binary, "start", "--config", second)
	third.Env = append(os.Environ(), "HOME="+home, "LEGION_OMP_PATH="+omp, "LEGION_LISTEN_FD=3")
	third.ExtraFiles = []*os.File{fd}
	third.Stderr = log
	if err := third.Start(); err != nil {
		t.Fatal(err)
	}
	thirdDone := make(chan error, 1)
	go func() { thirdDone <- third.Wait() }()
	t.Cleanup(func() { _ = third.Process.Kill() })
	for {
		id, err := control.Ask(ctx, filepath.Join(dir, control.SocketName))
		if err == nil && id.PID == third.Process.Pid {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, health, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := probe.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					break
				}
			}
		}
		select {
		case err := <-thirdDone:
			t.Fatalf("new legiond exited before health: %v", err)
		case <-ctx.Done():
			t.Fatal("new legiond did not become healthy after taking the state lock")
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err := third.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-thirdDone:
		if err != nil {
			t.Fatalf("signal stop: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("signalled daemon did not exit: %v", ctx.Err())
	}
	logged, err = os.ReadFile(log.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logged), "terminated signal received") {
		t.Fatalf("SIGTERM was not recorded in the daemon log: %s", logged)
	}
}

func plantBrokenSidecars(t *testing.T, registryPath string) {
	t.Helper()
	dirs := []string{t.TempDir(), t.TempDir(), t.TempDir()}
	for i, dir := range dirs {
		e := registry.Entry{Team: fmt.Sprintf("BROKEN%d", i), PID: -10 - i, StateDir: dir,
			StartedAt: time.Now().UTC(), ProcessStart: "unrelated", Control: filepath.Join(dir, "legiond.sock")}
		claim(t, registryPath, e)
	}
	paths := make([]string, len(dirs))
	for i, dir := range dirs {
		matches, err := filepath.Glob(filepath.Join(dir, ".legion-identity-*.json"))
		if err != nil || len(matches) != 1 {
			t.Fatalf("sidecars in %s = %v, %v", dir, matches, err)
		}
		paths[i] = matches[0]
	}
	if err := os.WriteFile(paths[0], nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dirs[1], dirs[1]+"-old"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dirs[1] + "-old") })
	if err := os.WriteFile(dirs[1], []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Log("root can read a mode-000 directory; the other sidecar cases still run")
		return
	}
	if err := os.Chmod(dirs[2], 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dirs[2], 0700) })
	if _, err := os.ReadFile(paths[2]); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("unreadable sidecar control: %v", err)
	}
}
