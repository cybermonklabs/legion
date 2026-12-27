//go:build linux

package launcher

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOnlyRelevantStopsCancelAPreparation(t *testing.T) {
	t.Parallel()
	for _, queued := range []bool{true, false} {
		for _, tc := range []struct {
			name           string
			current, stop  uint64
			replay, cancel bool
		}{
			{"stale", 2, 1, false, false},
			{"no incumbent", 0, 2, false, false},
			{"answered", 0, 2, true, false},
			{"reused id", 2, 2, true, false},
			{"serving", 2, 2, false, true},
			{"candidate", 2, 3, false, true},
			{"unrelated future", 2, 4, false, false},
			{"abandoned", 0, 3, false, true},
			{"later", 0, 4, false, true},
			{"disconnect", 2, 0, false, true},
		} {
			t.Run(fmt.Sprintf("queued=%t/%s", queued, tc.name), func(t *testing.T) {
				t.Parallel()
				m := &manager{requests: make(map[string]request), stderr: io.Discard}
				stop := shimwire.LauncherStop{ID: "stop", Generation: tc.stop, GraceMs: 1000}
				if tc.replay {
					if res := m.stop(stop); !res.OK {
						t.Fatal(res)
					}
					if tc.current != 0 {
						stop.GraceMs++
					}
				}
				if tc.current != 0 {
					m.child = &child{generation: tc.current}
				}
				q := newCommandQueue()
				reader, peer := net.Pipe()
				defer peer.Close()
				defer reader.Close()
				go q.read(shimwire.NewReader(reader), nil)
				interrupt := func() {
					if tc.stop == 0 {
						peer.Close()
					} else if err := shimwire.NewWriter(peer).WriteFrame(stop); err != nil {
						t.Fatal(err)
					}
					testwait.Receive(t, "the stop or disconnect to enter the command queue", q.ready)
				}
				if queued {
					interrupt()
				}
				ctx, cancel := q.beginPreparation(t.Context(), m, 3)
				defer cancel()
				var entered bool
				m.cfg.prepareClient = func(ctx context.Context, h shimwire.HarnessIdentity, env []string, stderr io.Writer) (*os.File, os.FileInfo, error) {
					entered = true
					if !queued {
						interrupt()
					}
					if err := ctx.Err(); err != nil {
						return nil, nil, err
					}
					f, err := os.Open("/bin/true")
					if err != nil {
						return nil, nil, err
					}
					info, err := f.Stat()
					return f, info, err
				}
				h := shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("b", 64)}
				p, result := m.prepareHarness(ctx, shimwire.LauncherPrepareHarness{ID: "new", Generation: 3, Harness: h, Env: h.Environment()}, nil)
				defer p.close()
				if !entered || tc.cancel == result.OK || errors.Is(ctx.Err(), context.Canceled) != tc.cancel {
					t.Fatalf("stop=%d serving=%d prepared=%v canceled=%v err=%s", tc.stop, tc.current, result.OK, ctx.Err(), result.Error)
				}
			})
		}
	}
}

func TestRuntimeOnlyAdvertisesAndChecksItsOwnDefault(t *testing.T) {
	t.Parallel()
	staged := t.TempDir()
	want := shimwire.HarnessIdentity{Tool: "omp", Version: "18.1.0", SHA256: strings.Repeat("c", 64)}
	if err := os.WriteFile(filepath.Join(staged, "omp"), []byte(want.Version+" "+want.SHA256), 0600); err != nil {
		t.Fatal(err)
	}
	if h, err := runtimeOMP(staged); err != nil || h != nil {
		t.Fatal("an installed worker advertised a download", h, err)
	}
	if err := os.WriteFile(filepath.Join(staged, "runtime"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	g := newSessionRig(t, Config{harnessDefaults: staged})
	if h := g.hello.DefaultOMP; h == nil || *h != want {
		t.Fatal("the handshake did not identify the runtime default", h)
	}
	p := preparedHarness{request: shimwire.LauncherPrepareHarness{ID: "default", Generation: 1, Harness: want}}
	cmd := shimwire.LauncherStart{Generation: 1, PreparedHarness: "default", AgentExecutable: shimwire.DefaultOMPExecutable}
	if err := p.checkStart(cmd, staged); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, "omp"), []byte("18.1.1 "+want.SHA256), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.checkStart(cmd, staged); err == nil {
		t.Fatal("a changed default was accepted")
	}
}

func TestAbsentAgentRefusesBeforeStarting(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	cmd := shimwire.LauncherStart{ID: "absent", Generation: 1, Argv: []string{"/bin/true"}, AgentExecutable: filepath.Join(t.TempDir(), "not-installed")}
	if result := g.start(cmd); result.OK || !strings.Contains(result.Error, "resolve the agent") {
		t.Fatalf("unresolvable agent: %+v", result)
	}
}

func TestRunningRoleStopCancelsStalledPreparation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "min-omp"), []byte("1.0.0"), 0600); err != nil {
		t.Fatal(err)
	}
	entered, cancelled := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(cancelled)
	}))
	defer server.Close()
	defer server.CloseClientConnections()
	g := newSessionRig(t, Config{harnessDefaults: root})
	if result := g.start(shimwire.LauncherStart{ID: "old", Generation: 1, Argv: []string{"/bin/sleep", "60"}, Files: map[string]string{"boot": "current"}}); !result.OK {
		t.Fatal(result)
	}
	h := shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}
	g.send(shimwire.LauncherPrepareHarness{ID: "download", Generation: 2, Harness: h, Env: append(h.Environment(), "LEGION_HARNESS_CACHE_DIR="+root, "LEGION_HARNESS_CACHE_URL="+server.URL)})
	testwait.Receive(t, "publisher request", entered)
	if got, err := os.ReadFile(filepath.Join(g.generationDir(1), "boot")); err != nil || string(got) != "current" {
		t.Fatal("preparation discarded the incumbent's credentials")
	}
	g.send(shimwire.LauncherStop{ID: "stop", Generation: 1, GraceMs: 1000})
	testwait.Receive(t, "stopping a running role to cancel the pending download", cancelled)
	if reply := g.reply().(shimwire.LauncherPrepareHarnessResult); reply.OK || reply.ID != "download" {
		t.Fatal(reply)
	}
	if reply := g.reply().(shimwire.LauncherStopResult); !reply.OK || reply.ID != "stop" {
		t.Fatal(reply)
	}
	if _, err := os.Lstat(g.generationDir(1)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired credentials left behind: %v", err)
	}
}

func TestCancelledClientFetchDoesNotWaitForAnotherPublisher(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	h := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.311", SHA256: strings.Repeat("a", 64)}
	dir := filepath.Join(root, h.Tool, h.Version, h.SHA256)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.Create(filepath.Join(dir, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := fetchClient(ctx, h, []string{"LEGION_HARNESS_CACHE_DIR=" + root, "LEGION_HARNESS_CACHE_URL=http://127.0.0.1:1"}, io.Discard)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cache lock kept the launcher blocked after its deadline")
	}
}

func TestProbeFailureReportsTheChildStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ raw, want string }{
		{fmt.Sprint(7 << 8), "exit status 7"},
		{fmt.Sprint(int(unix.SIGKILL)), "signal: killed"},
		{"unexpected private output", "no valid exit status"},
	} {
		err := checkProbeStatus("omp", []byte(tc.raw))
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") {
			t.Fatalf("want only the child outcome %q, got %v", tc.want, err)
		}
	}
	if err := checkProbeStatus("omp", []byte("0\n")); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateCleanupReportsOnlyTheFailedGeneration(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	boot := filepath.Join(root, "boot")
	if err := os.WriteFile(boot, []byte("serving"), 0600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	m := manager{stderr: &log}
	// A regular file cannot be the parent of a disposable staging directory.
	m.clearGenerationFiles(2, filepath.Join(boot, ".g-failed"))
	if !strings.Contains(log.String(), "generation 2") || strings.Contains(log.String(), "serving") {
		t.Fatalf("missing cleanup failure or leaked a credential: %s", log.String())
	}
	if data, err := os.ReadFile(boot); err != nil || string(data) != "serving" {
		t.Fatalf("serving credential changed: %v", err)
	}
}

func TestIsolatedVersionCheckKeepsOnlyRoleInitDiagnostics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, script, want string
	}{
		{"setup", "exit 0", fmt.Sprintf("exit status %d", RoleInitSetupFailedExit)},
		{"exit", "exit 7", "exit status 7"},
		{"signal", "kill -KILL $$", "signal: killed"},
		{"overlong", "printf '%04100d' 0", "exceeds 4096 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := namespaceScratch(t, "")
			layout, err := LayOutRole(root, "worker")
			if err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			m := manager{role: "worker", namespaced: true, guard: &pidGuard{}, stderr: &log, cfg: Config{
				RolesDir: layout.RolesDir, roleHome: layout.Home, roleHomeMounts: layout.HomeMounts,
				roleFixedRoot: layout.FixedRoot, roleInitLaunch: roleInitByTestBinary(t),
			}}
			if tc.name == "setup" {
				m.role = ""
			}
			const sentinel = "private-client-stderr"
			body := []byte("#!/bin/sh\necho " + sentinel + " >&2\n" + tc.script + "\n")
			h := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.311", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
			path := filepath.Join(root, "client")
			if err := os.WriteFile(path, body, 0700); err != nil {
				t.Fatal(err)
			}
			client, _, err := sealHarness(path, h.SHA256)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			err = m.verifyIsolatedClient(t.Context(), client, h)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v; role-init: %s", tc.want, err, log.String())
			}
			if strings.Contains(log.String(), sentinel) || strings.Contains(err.Error(), sentinel) {
				t.Fatal("the probe forwarded private client output")
			}
			if tc.name == "setup" && !strings.Contains(log.String(), "role-init: no role") {
				t.Fatalf("missing role-init setup failure: %s", log.String())
			}
		})
	}
}

func TestPreparedVersionRunsWithoutSiblingCredentials(t *testing.T) {
	t.Parallel()
	for _, microVM := range []bool{false, true} {
		t.Run(fmt.Sprintf("microvm=%t", microVM), func(t *testing.T) {
			t.Parallel()
			checkVersionIsolation(t, microVM)
		})
	}
}

func checkVersionIsolation(t *testing.T, microVM bool) {
	t.Helper()
	peer := exec.CommandContext(t.Context(), "/bin/sleep", "60")
	peer.Env = []string{"PROBE=sentinel"}
	if err := peer.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Process.Kill(); _ = peer.Wait() }()
	root := namespaceScratch(t, "")
	layout, err := LayOutRole(root, "worker")
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{
		filepath.Join(layout.RolesDir, "sibling.probe"),
		filepath.Join(layout.FixedRoot, "providers", "provider.probe"),
		filepath.Join(root, "external-mount", "pod.probe"),
	}
	body := []byte("#!/bin/sh\n[ \"$1\" = --version ] || exit 2\nseen=0\n")
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("sentinel\n"), 0600); err != nil {
			t.Fatal(err)
		}
		body = fmt.Appendf(body, "for f in %q %q %q; do if IFS= read -r value <\"$f\" && [ \"$value\" = sentinel ]; then seen=$((seen+1)); break;fi;done\n", path, "/proc/1/root"+path, fmt.Sprintf("/proc/%d/root%s", peer.Process.Pid, path))
	}
	body = append(body, "if [ \"$seen\" = 0 ]; then echo 2.1.311; else echo visible:$seen; fi\n"...)
	h := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.311", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	dir := filepath.Join(root, h.Tool, h.Version, h.SHA256)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, h.Tool)
	if err := os.WriteFile(path, body, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "min-claude"), []byte(h.Version), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "/bin/sh", path, "--version").Output(); err != nil || string(out) != "visible:3\n" {
		t.Fatalf("unisolated control did not see all three probes: %q %v", out, err)
	}
	if microVM {
		// The unisolated reader must be able to follow this same-uid
		// process's root. A hidden /proc on the test host proves nothing.
		viaPeer := fmt.Sprintf("/proc/%d/root%s", peer.Process.Pid, paths[2])
		if data, err := os.ReadFile(viaPeer); err != nil || string(data) != "sentinel\n" {
			t.Fatalf("same-uid probe control: %q %v", data, err)
		}
	}
	m := manager{role: "worker", namespaced: true, guard: &pidGuard{}, stderr: os.Stderr, cfg: Config{
		MicroVM:  microVM,
		RolesDir: layout.RolesDir, roleHome: layout.Home, roleHomeMounts: layout.HomeMounts, roleFixedRoot: layout.FixedRoot,
		roleInitLaunch: roleInitByTestBinary(t), harnessDefaults: root,
	}}
	if microVM {
		// The guest's NS_GET_PARENT sweep is unavailable on a gVisor test
		// host. Check the child's actual filesystem view in role-init itself.
		var output bytes.Buffer
		probe, err := newRoleProcess(RoleInitConfig{
			RoleCover: layout, Role: "worker", Generation: 1, HarnessProbe: true,
			MicroVM: true, launch: m.cfg.roleInitLaunch, Argv: []string{"/proc/self/fd/3", "--version"},
		}, []string{fmt.Sprintf("%s=%d", shimwire.PreparedHarnessFDVariable, shimwire.RoleInitHarnessFD)}, &output, os.Stderr)
		if err != nil {
			t.Fatal(err)
		}
		defer probe.status.Close()
		binary, _, err := sealHarness(path, h.SHA256)
		if err != nil {
			t.Fatal(err)
		}
		defer binary.Close()
		probe.cmd.ExtraFiles = append(probe.cmd.ExtraFiles, binary)
		if err := probe.start(); err != nil {
			t.Fatal(err)
		}
		if err := probe.cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(probe.status)
		if status := parseStatus(raw); err != nil || status == nil || status.ExitStatus() != 0 || output.String() != h.Version+"\n" {
			t.Fatalf("microVM version probe saw %q, status %v (%v)", output.String(), status, err)
		}
		return
	}
	env := append(h.Environment(), "LEGION_HARNESS_CACHE_DIR="+root)
	p, result := m.prepareHarness(t.Context(), shimwire.LauncherPrepareHarness{ID: "isolation", Generation: 2, Harness: h, Env: env}, nil)
	defer p.close()
	if !result.OK || result.Harness != h || p == nil {
		t.Fatalf("the prepared client must report its version with sibling credentials hidden: %s", result.Error)
	}
}

func TestNativeHarnessMinimum(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		release, floor string
		ok             bool
	}{
		{"1.10.0", "1.9.1", true}, {"1.9.1", "1.10.0", false}, {"1.10.0", "1.10.0", true},
		{"1.9.1-sami.20250102-000000", "1.9.1-sami.20250102-000001", false},
		{"1.9.1", "1.9.1-sami.20250101-000001", false}, {"1.9.1-sami.20250101-000001", "1.9.1", true},
		{"1.9.1", "garbage", false}, {"1.9.1", "", false},
	} {
		build := shimwire.HarnessIdentity{Tool: "omp", Version: tt.release, SHA256: strings.Repeat("a", 64)}
		if err := checkMinimum(build, tt.floor); (err == nil) != tt.ok {
			t.Errorf("%s vs %s: %v", tt.release, tt.floor, err)
		}
	}
}

func TestNativeHarnessIntegrityAndReuse(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"omp", "claude"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			body := []byte("not an executable")
			build := shimwire.HarnessIdentity{Tool: tool, Version: "1.2.3", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
			var seen atomic.Int32
			var corrupt atomic.Bool
			corrupt.Store(true)
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen.Add(1)
				content := body
				if corrupt.Load() {
					content = []byte("corrupt")
				}
				name, path := "omp-v1.2.3-linux-x64/bin/omp", "/v1.2.3/omp-v1.2.3-linux-x64.tar.gz"
				if tool == "claude" {
					name, path = "package/claude", "/@anthropic-ai/claude-code-linux-x64/-/claude-code-linux-x64-1.2.3.tgz"
				}
				if r.URL.Path != path {
					t.Errorf("request for %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				gz := gzip.NewWriter(w)
				tarw := tar.NewWriter(gz)
				err := tarw.WriteHeader(&tar.Header{Name: name, Size: int64(len(content)), Mode: 0o555})
				if err == nil {
					_, err = tarw.Write(content)
				}
				if err != nil || tarw.Close() != nil || gz.Close() != nil {
					t.Error("write release archive")
				}
			}))
			t.Cleanup(origin.Close)
			env := []string{"LEGION_HARNESS_CACHE_DIR=" + root, "LEGION_HARNESS_" + strings.ToUpper(tool) + "_MIRROR=" + origin.URL}
			if _, err := fetchClient(t.Context(), build, env, io.Discard); err == nil || !strings.Contains(err.Error(), "SHA-256") {
				t.Fatalf("corruption accepted or missed: %v", err)
			}
			corrupt.Store(false)
			done := make(chan error, 3)
			for range 3 {
				go func() { _, err := fetchClient(t.Context(), build, env, io.Discard); done <- err }()
			}
			for range 3 {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			origin.Close()
			got, err := fetchClient(t.Context(), build, env, io.Discard)
			if err != nil || seen.Load() != 2 {
				t.Fatalf("wanted one corrupt and one complete transfer: %v, count=%d", err, seen.Load())
			}
			if got != filepath.Join(root, tool, build.Version, build.SHA256, tool) {
				t.Fatal(got)
			}
			file, _, err := sealHarness(got, build.SHA256)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if err := verifyClient(t.Context(), file, build); err == nil {
				t.Fatal("checksum alone was accepted as executable compatibility")
			}
			if _, err := file.Write(body); err == nil {
				t.Fatal("sealed descriptor remained writable")
			}
		})
	}
}

func TestNativeHarnessUsesExplicitMirrorAndRejectsUntrustedPreparedFile(t *testing.T) {
	t.Parallel()
	binary := []byte("verified-mirror-content")
	build := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.311", SHA256: fmt.Sprintf("%x", sha256.Sum256(binary))}
	cache := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/claude/2.1.311/"+build.SHA256 {
			t.Errorf("wrong cache key %q", r.URL.Path)
		}
		_, _ = w.Write(binary)
	}))
	defer cache.Close()
	path, err := fetchClient(t.Context(), build, []string{"LEGION_HARNESS_CACHE_DIR=" + t.TempDir(), "LEGION_HARNESS_CACHE_URL=" + cache.URL}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, binary) {
		t.Fatal("wrong downloaded bytes")
	}
	opened, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if _, err := preparedClient(int(opened.Fd()), build); err == nil {
		t.Fatal("a mutable descriptor could replace the prepared client")
	}
}
