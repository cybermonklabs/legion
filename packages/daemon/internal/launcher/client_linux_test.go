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
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProbeNamespaceRequiresAChildAndTwoCleanScans(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "ordinary")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := new(pidGuard).endNamespace(file); !errors.Is(err, errRoleMayRun) {
		t.Fatalf("invalid namespace reported clean: %v", err)
	}
	self, err := holdRoleNamespace(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	// Validate the guard directly. Never submit the launcher's own namespace for cleanup.
	if _, err := probeNamespace(self); err == nil {
		t.Fatal("accepted the launcher's own namespace")
	}
	var scans, signals int
	err = endEveryWith(func() ([]descendant, error) {
		scans++
		switch scans {
		case 2:
			return nil, syscall.EIO
		case 4:
			return []descendant{{pid: -1}}, nil
		default:
			return nil, nil
		}
	}, func(p descendant) error {
		if p.pid != -1 {
			t.Fatal("wrong process")
		}
		signals++
		return nil
	})
	if err != nil || scans != 6 || signals != 1 {
		t.Fatal("unconfirmed cleanup", scans, signals, err)
	}
	err = endEveryWith(func() ([]descendant, error) {
		return nil, syscall.EIO
	}, func(descendant) error {
		t.Fatal("signal without a known target")
		return nil
	})
	if !errors.Is(err, errRoleMayRun) || !errors.Is(err, syscall.EIO) {
		t.Fatal("persistent scan failure was lost", err)
	}
}

func TestProbeNamespaceRechecksIdentityBeforeSignal(t *testing.T) {
	self, err := holdRoleNamespace(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	var role unix.Stat_t
	if err := unix.Fstat(int(self.Fd()), &role); err != nil {
		t.Fatal(err)
	}
	p, inside, err := inUserNamespaces(os.Getpid(), []unix.Stat_t{role})
	if err != nil || !inside || !p.live || p.start == 0 {
		t.Fatal("could not identify the control process", err)
	}
	// Exercise the actual post-pidfd predicate without sending any signal.
	if ok, err := sameProbeProcess(p, role); err != nil || !ok {
		t.Fatal("lost the control process", err)
	}
	reused := p
	reused.start++
	if ok, err := sameProbeProcess(reused, role); err != nil || ok {
		t.Fatal("accepted a reused process number", err)
	}
	unknown := p
	unknown.start = 0
	if ok, err := sameProbeProcess(unknown, role); err == nil || ok {
		t.Fatal("unknown start time counted as gone", err)
	}
	other := role
	other.Dev++
	if ok, err := sameProbeProcess(p, other); ok {
		t.Fatal("accepted the same start time outside the held namespace", err)
	}
}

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
				go q.read(shimwire.NewReader(reader), nil, nil)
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
	token := ownToken("controller")
	_, listener, _ := servedManager(t, token, Config{
		Sandbox: "controller", Role: "controller", Token: token, PrivateDir: shortTempDir(t), harnessDefaults: staged,
	})
	g := acceptRole(t, listener)
	if err := g.hello.Validate(); err != nil {
		t.Fatal(err)
	}
	g.acknowledge()
	if h := g.hello.DefaultOMP; h == nil || *h != want {
		t.Fatal("the handshake did not identify the runtime default", h)
	}
	if !g.hello.GitHubFileHandoff || g.hello.GitHubHandoff {
		t.Fatal("the controller must advertise full-file credential verification")
	}
	alias := "/opt/omp/bin/./omp"
	unprepared := shimwire.LauncherStart{ID: "missing", Generation: 1, AgentExecutable: alias, Argv: []string{"/bin/false", "--custom-arg"}}
	if result := g.start(unprepared); result.OK || !strings.Contains(result.Error, "requires a prepared executable") {
		t.Fatalf("launcher accepted an unprepared image default: %+v", result)
	}
	p := preparedHarness{request: shimwire.LauncherPrepareHarness{ID: "default", Generation: 1, Harness: want}}
	cmd := shimwire.LauncherStart{Generation: 1, PreparedHarness: "default", AgentExecutable: alias}
	if err := p.checkStart(cmd, staged); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveAgentExecutable(cmd, nil, staged); err != nil || got != harnessMemfdPrefix+want.SHA256+harnessMemfdSuffix {
		t.Fatalf("session writer did not recognize the sealed image default: %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(staged, "omp"), []byte("18.1.1 "+want.SHA256), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.checkStart(cmd, staged); err == nil {
		t.Fatal("a changed default was accepted")
	}
}

func TestSingleRoleControllerPreparesBothClientsInIsolation(t *testing.T) {
	t.Parallel()
	root := namespaceScratch(t, "")
	fixed := filepath.Join(root, "fixed")
	home := filepath.Join(root, "home")
	roleTemp := filepath.Join(root, "role-tmp")
	layers := filepath.Join(root, "role-homes")
	for _, dir := range []string{home, roleTemp, layers, filepath.Join(fixed, "gh"), filepath.Join(fixed, "private"), filepath.Join(fixed, "state"), filepath.Join(fixed, "launcher")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	put := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	token := ownToken("controller")
	secret := filepath.Join(fixed, "launcher", LauncherTokenFile)
	put(secret, token)
	stage := func(tool, version, report string) shimwire.HarnessIdentity {
		body := fmt.Sprintf(`#!/bin/sh
if [ "$1" = start ]; then echo %s > "$2"; exec /bin/sleep 60; fi
[ "$1" = --version ] && [ "$HOME" = /tmp ] || exit 8
[ ! -r %q ] && [ ! -r %q ] || exit 9
echo %s
`, version, secret, "/proc/1/root"+secret, report)
		h := shimwire.HarnessIdentity{Tool: tool, Version: version, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
		dir := filepath.Join(root, tool, version, h.SHA256)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, tool)
		if err := testexec.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		control := exec.CommandContext(t.Context(), "/bin/sh", path, "--version")
		control.Env = []string{"HOME=/tmp"}
		var exit *exec.ExitError
		if err := control.Run(); !errors.As(err, &exit) || exit.ExitCode() != 9 {
			t.Fatalf("the unisolated client did not see the launcher token: %v", err)
		}
		return h
	}
	defaults := filepath.Join(root, "defaults")
	if err := os.Mkdir(defaults, 0700); err != nil {
		t.Fatal(err)
	}
	omp := stage("omp", "18.1.0", "omp/18.1.0")
	other := stage("omp", "18.2.0", "omp/18.2.0")
	claude := stage("claude", "2.1.311", "2.1.311")
	put(filepath.Join(defaults, "runtime"), "")
	put(filepath.Join(defaults, "omp"), omp.Version+" "+omp.SHA256)
	put(filepath.Join(defaults, "min-omp"), omp.Version)
	put(filepath.Join(defaults, "min-claude"), claude.Version)
	_, listener, log := servedManager(t, token, Config{
		Sandbox: "controller", Role: "controller", Token: token, PrivateDir: filepath.Join(fixed, "private"),
		roleHome: home, roleFixedRoot: fixed, roleTempDir: roleTemp, roleHomeLayers: layers,
		roleInitLaunch: roleInitByTestBinary(t), harnessDefaults: defaults,
	})
	g := acceptRole(t, listener)
	g.acknowledge()
	for _, h := range []shimwire.HarnessIdentity{claude, other, omp} {
		env := []string{"LEGION_HARNESS_CACHE_DIR=" + root}
		if h != omp {
			env = append(env, h.Environment()...)
		}
		request := shimwire.LauncherPrepareHarness{ID: h.Version, Generation: 1, Harness: h, Env: env}
		got := g.answer(request).(shimwire.LauncherPrepareHarnessResult)
		if !got.OK || got.Harness != h || got.ID != request.ID {
			t.Fatalf("prepare %s %s: %+v, launcher log: %s", h.Tool, h.Version, got, log.String())
		}
	}
	started := filepath.Join(root, "started")
	cmd := shimwire.LauncherStart{ID: "start", Generation: 1, PreparedHarness: omp.Version,
		AgentExecutable: shimwire.DefaultOMPExecutable, Argv: []string{"/proc/self/fd/3", "start", started}}
	if result := g.start(cmd); !result.OK {
		t.Fatalf("start with the prepared default: %+v", result)
	}
	testwait.Eventually(t, "the default executable to start", func() bool {
		got, err := os.ReadFile(started)
		return err == nil && string(got) == "18.1.0\n"
	})
	g.stop(1)
}

func TestSingleRoleControllerDoesNotExecuteAnUnisolatedVersionProbe(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	marker := filepath.Join(root, "probe-ran")
	body := fmt.Appendf(nil, "#!/bin/sh\nprintf 'ran' > %q\nprintf '2.1.311\\n%%04100d' 0\n", marker)
	h := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.311", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	dir := filepath.Join(root, h.Tool, h.Version, h.SHA256)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, h.Tool), body, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "min-claude"), []byte(h.Version), 0o600); err != nil {
		t.Fatal(err)
	}
	m := manager{cfg: Config{harnessDefaults: root, roleInitLaunch: roleInitByTestBinary(t), roleFixedRoot: root, roleTempDir: filepath.Join(root, "role-tmp")}, role: "controller", guard: &pidGuard{}}
	request := shimwire.LauncherPrepareHarness{ID: "prepare", Generation: 2, Harness: h,
		Env: append(h.Environment(), "LEGION_HARNESS_CACHE_DIR="+root)}
	p, result := m.prepareHarness(t.Context(), request, nil)
	defer p.close()
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) || result.OK || p != nil || result.Error == "" {
		t.Fatalf("single-role preparation returned %+v with execution marker error %v", result, err)
	}
	g := newSessionRig(t, Config{harnessDefaults: root})
	if g.hello.PreparesHarnesses {
		t.Fatal("the single-role launcher advertised preparation")
	}
	if result := g.start(shimwire.LauncherStart{ID: "ordinary", Generation: 1, Argv: []string{"/bin/sleep", "60"}}); !result.OK {
		t.Fatalf("the single-role launcher refused an ordinary start: %+v", result)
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
	g := newSessionRig(t, Config{harnessDefaults: root, prepareClient: func(ctx context.Context, h shimwire.HarnessIdentity, env []string, stderr io.Writer) (*os.File, os.FileInfo, error) {
		return prepareClient(ctx, h, env, stderr, root, func(context.Context, *os.File, shimwire.HarnessIdentity) error {
			return errors.New("the stalled download must not reach version verification")
		})
	}})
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
	for _, status := range []syscall.WaitStatus{7 << 8, syscall.WaitStatus(unix.SIGKILL)} {
		err := checkProbeStatus("omp", []byte(fmt.Sprint(int(status))))
		var child probeChildExit
		if !errors.As(err, &child) || child.status != status {
			t.Fatalf("want child status %v, got %T %v", status, err, err)
		}
	}
	if err := checkProbeStatus("omp", []byte("unexpected private output")); !errors.Is(err, errProbeInvalidStatus) || strings.Contains(err.Error(), "private") {
		t.Fatalf("want an invalid status refusal without the private output, got %v", err)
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
		name, script string
		childStatus  syscall.WaitStatus
	}{
		{name: "setup", script: "exit 0"},
		{name: "exit", script: "exit 7", childStatus: 7 << 8},
		{name: "signal", script: "kill -KILL $$", childStatus: syscall.WaitStatus(unix.SIGKILL)},
		{name: "overlong", script: "printf '%04100d' 0"},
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
				roleFixedRoot: layout.FixedRoot, roleTempDir: layout.TempDir, roleInitLaunch: roleInitByTestBinary(t),
				roleHomeLayers: layout.homeLayersRoot(), PodUID: filepath.Base(layout.HomeLayers),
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
			switch {
			case tc.name == "setup":
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != RoleInitSetupFailedExit {
					t.Fatalf("expected role-init setup exit %d, got %v; role-init: %s", RoleInitSetupFailedExit, err, log.String())
				}
			case tc.childStatus != 0:
				var child probeChildExit
				if !errors.As(err, &child) || child.status != tc.childStatus {
					t.Fatalf("expected client wait status %v, got %v; role-init: %s", tc.childStatus, err, log.String())
				}
			default:
				if !errors.Is(err, errProbeOutputTooLong) {
					t.Fatalf("expected oversized probe output, got %v; role-init: %s", err, log.String())
				}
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

func init() {
	if len(os.Args) == 2 && os.Args[0] == "/proc/self/fd/3" && os.Args[1] == "--version" {
		var trailer [64]byte
		file := os.NewFile(3, "sealed client")
		if _, err := file.Seek(-64, io.SeekEnd); err != nil {
			os.Exit(40)
		}
		if _, err := io.ReadFull(file, trailer[:]); err != nil {
			os.Exit(40)
		}
		os.Args = append(os.Args, "--test-loopback", strings.TrimSpace(string(trailer[:])))
	}
	if len(os.Args) != 4 || os.Args[1] != "--version" || os.Args[2] != "--test-loopback" {
		return
	}
	host, _, err := net.SplitHostPort(os.Args[3])
	if err != nil || !net.ParseIP(host).IsLoopback() {
		os.Exit(40)
	}
	client := http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + os.Args[3])
	if err != nil {
		os.Exit(41)
	}
	resp.Body.Close()
	os.Exit(43)
}

func TestStandaloneProbeCannotReachPodNetworking(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer endpoint.Close()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	body = fmt.Appendf(body, "%-64s", endpoint.Listener.Addr().String())
	h := shimwire.HarnessIdentity{Tool: "omp", Version: "18.1.0", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	path := filepath.Join(t.TempDir(), "client")
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	client, _, err := sealHarness(path, h.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	control := exec.CommandContext(t.Context(), "/proc/self/fd/3", "--version")
	control.ExtraFiles = []*os.File{client}
	var exit *exec.ExitError
	if err := control.Run(); !errors.As(err, &exit) || exit.ExitCode() != 43 || hits.Load() != 1 {
		t.Fatalf("unisolated control: %v, hits %d", err, hits.Load())
	}
	for _, microVM := range []bool{false, true} {
		t.Run(fmt.Sprintf("microvm=%t", microVM), func(t *testing.T) {
			err := verifyStandaloneClient(t.Context(), client, h, microVM, roleInitHelperLaunch(t, self))
			var child probeChildExit
			if !errors.As(err, &child) || child.ExitCode() != 41 || hits.Load() != 1 {
				t.Fatalf("standalone version probe: %v, hits %d", err, hits.Load())
			}
		})
	}
}

func TestStandaloneProbeChecksTheSealedVersion(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(secret, []byte("hidden"), 0600); err != nil {
		t.Fatal(err)
	}
	body := []byte(fmt.Sprintf("#!/bin/sh\n[ \"$1\" = --version ] && [ ! -e %q ] && [ \"$HOME\" = /tmp ] || exit 9\necho omp/18.1.0\n", secret))
	h := shimwire.HarnessIdentity{Tool: "omp", Version: "18.1.0", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	path := filepath.Join(t.TempDir(), "client")
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	file, _, err := sealHarness(path, h.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	launch := roleInitHelperLaunch(t, self)
	for _, microVM := range []bool{false, true} {
		t.Run(fmt.Sprintf("microvm=%t", microVM), func(t *testing.T) {
			if err := verifyStandaloneClient(t.Context(), file, h, microVM, launch); err != nil {
				t.Fatal(err)
			}
			mismatch := h
			mismatch.Version = "18.2.0"
			if err := verifyStandaloneClient(t.Context(), file, mismatch, microVM, launch); err == nil || !strings.Contains(err.Error(), "does not report omp/18.2.0") {
				t.Fatalf("unexpected standalone mismatch result: %v", err)
			}
		})
	}
}

func TestManagedWrapperCannotPrepareOnItsOwn(t *testing.T) {
	t.Setenv("LEGION_GENERATION", "1")
	t.Setenv("LEGION_ROLE", "tester")
	t.Setenv("LEGION_HARNESS_OMP_VERSION", "18.1.0")
	t.Setenv("LEGION_HARNESS_OMP_SHA256", strings.Repeat("a", 64))
	for _, args := range [][]string{{"omp", "--", "--custom-arg"}, {"--microvm", "omp", "--", "--custom-arg"}} {
		err := RunClient(t.Context(), args, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "requires a prepared executable") {
			t.Fatalf("managed wrapper ran without its descriptor: %v", err)
		}
	}
}

func TestOnlyTheVersionProbeLosesPodNetworking(t *testing.T) {
	t.Parallel()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	client, _, err := sealHarness(path, fmt.Sprintf("%x", sha256.Sum256(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for _, microVM := range []bool{false, true} {
		t.Run(fmt.Sprintf("microvm=%t", microVM), func(t *testing.T) {
			var hits atomic.Int32
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer endpoint.Close()
			layout, err := LayOutRole(namespaceScratch(t, ""), "worker")
			if err != nil {
				t.Fatal(err)
			}
			for _, probe := range []bool{false, true} {
				process, err := newRoleProcess(RoleInitConfig{
					RoleCover: layout, Role: "worker", Generation: 1, HarnessProbe: probe,
					MicroVM: microVM, launch: roleInitByTestBinary(t),
					Argv: []string{"/proc/self/fd/3", "--version", "--test-loopback", endpoint.Listener.Addr().String()},
				}, []string{fmt.Sprintf("%s=%d", shimwire.PreparedHarnessFDVariable, shimwire.RoleInitHarnessFD)}, io.Discard, os.Stderr)
				if err != nil {
					t.Fatal(err)
				}
				process.cmd.ExtraFiles = append(process.cmd.ExtraFiles, client)
				if err := process.start(); err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(process.status)
				process.status.Close()
				wait := process.cmd.Wait()
				want := 43
				if probe {
					want = 41
				}
				exit := -1
				if status := parseStatus(raw); status != nil {
					exit = status.ExitStatus()
				}
				if err != nil || wait != nil || exit != want || hits.Load() != 1 {
					t.Fatalf("probe=%t: exit %d, want %d and one total request, got %d (read %v, wait %v)", probe, exit, want, hits.Load(), err, wait)
				}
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
		filepath.Join(layout.TempDir, "sibling", "tmp", "temporary.probe"),
		filepath.Join(root, "external-mount", "pod.probe"),
		filepath.Join(layout.homeLayersRoot(), "other-pod", "worker", "upper", "home.probe"),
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
	if out, err := exec.CommandContext(t.Context(), "/bin/sh", path, "--version").Output(); err != nil || string(out) != "visible:5\n" {
		t.Fatalf("unisolated control did not see all five probes: %q %v", out, err)
	}
	if microVM {
		viaPeer := fmt.Sprintf("/proc/%d/root%s", peer.Process.Pid, paths[3])
		if data, err := os.ReadFile(viaPeer); err != nil || string(data) != "sentinel\n" {
			t.Fatalf("same-uid probe control: %q %v", data, err)
		}
	}
	m := manager{role: "worker", namespaced: true, guard: &pidGuard{}, stderr: os.Stderr, cfg: Config{
		MicroVM:  microVM,
		RolesDir: layout.RolesDir, roleHome: layout.Home, roleHomeMounts: layout.HomeMounts, roleFixedRoot: layout.FixedRoot, roleTempDir: layout.TempDir,
		roleHomeLayers: layout.homeLayersRoot(), PodUID: filepath.Base(layout.HomeLayers),
		roleInitLaunch: roleInitByTestBinary(t), harnessDefaults: root,
	}}
	if microVM {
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

func TestSelectedClientVersionTokens(t *testing.T) {
	t.Parallel()
	const legacy = "18.18.6-sami.20261226-171551"
	const current = "19.9.0-sami.20270101-113110"
	for _, tc := range []struct {
		name, version, reported string
		ok                      bool
	}{
		{"legacy upstream", legacy, "omp/18.18.6", true},
		{"legacy full tag", legacy, "omp/" + legacy, false},
		{"full release", current, "omp/" + current, true},
		{"missing release stamp", current, "omp/19.9.0", false},
		{"different release stamp", current, "omp/19.9.0" + strings.TrimPrefix(legacy, "18.18.6"), false},
		{"old executable for new selection", current, "omp/18.18.6", false},
		{"new executable for old selection", legacy, "omp/" + current, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := shimwire.HarnessIdentity{Tool: "omp", Version: tc.version, SHA256: strings.Repeat("a", 64)}
			if err := h.Validate(); err != nil {
				t.Fatal(err)
			}
			if err := checkReportedVersion(h, []byte(tc.reported+" build details\n")); (err == nil) != tc.ok {
				t.Fatalf("version check returned %v", err)
			}
		})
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

type clientRoundTrip func(*http.Request) (*http.Response, error)

func (f clientRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientRedirectDropsReferer(t *testing.T) {
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	const source = "https://origin.invalid"
	const intermediate = "https://origin.invalid/intermediate?ticket=synthetic-hop-marker"
	const content = "checked client"
	h := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.311", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(content)))}
	env := []string{"LEGION_HARNESS_CACHE_URL=" + source}
	for _, tc := range []struct{ name, final string }{
		{"cross origin", "https://other.invalid/final"},
		{"same origin", source + "/final"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refs [][]string
			http.DefaultTransport = clientRoundTrip(func(r *http.Request) (*http.Response, error) {
				refs = append(refs, r.Header.Values("Referer"))
				var next string
				switch len(refs) {
				case 1:
					if r.URL.Host != "origin.invalid" || r.URL.RawQuery != "" {
						return nil, errors.New("unexpected initial request")
					}
					next = intermediate
				case 2:
					if r.URL.String() != intermediate {
						return nil, errors.New("missing intermediate request")
					}
					next = tc.final
				case 3:
					if r.URL.String() != tc.final {
						return nil, errors.New("unexpected final request")
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(content))}, nil
				default:
					return nil, errors.New("extra request")
				}
				return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {next}}, Body: http.NoBody}, nil
			})
			// Establish what the standard client forwards before checking our downloader.
			resp, err := http.Get(source)
			if err != nil {
				t.Fatal("control did not follow both redirects")
			}
			resp.Body.Close()
			if len(refs) != 3 || len(refs[2]) != 1 || refs[2][0] != intermediate {
				t.Fatal("control did not forward the intermediate query")
			}
			refs = nil
			var dst bytes.Buffer
			if err := downloadClient(t.Context(), h, env, &dst); err != nil || len(refs) != 3 || dst.String() != content {
				t.Fatal("client did not complete both redirects")
			}
			for i, values := range refs {
				if len(values) != 0 {
					t.Errorf("request %d received a Referer header", i+1)
				}
			}
		})
	}
}

func TestClientDownloadTarIterationFailure(t *testing.T) {
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	// A complete gzip header and an empty deflate block let NewReader succeed.
	// The transport fails on the first tar header, before a member is selected.
	var prefix bytes.Buffer
	zw := gzip.NewWriter(&prefix)
	if err := zw.Flush(); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("https://archive.invalid/entry?ticket=synthetic-tar-marker")
	response := func() io.Reader { return io.MultiReader(bytes.NewReader(prefix.Bytes()), iotest.ErrReader(stop)) }
	gz, err := gzip.NewReader(response())
	if err != nil {
		t.Fatal("gzip control failed before tar iteration")
	}
	_, err = tar.NewReader(gz).Next()
	gz.Close()
	if !errors.Is(err, stop) {
		t.Fatal("tar control missed the transport error")
	}
	http.DefaultTransport = clientRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(response())}, nil
	})
	h := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.311", SHA256: strings.Repeat("a", 64)}
	err = downloadClient(t.Context(), h, []string{"LEGION_HARNESS_CLAUDE_MIRROR=https://archive.invalid"}, io.Discard)
	if err == nil || err.Error() != "client download archive failed" || errors.Unwrap(err) != nil {
		t.Fatal("tar iteration failure did not return a safe archive diagnostic")
	}
}

func TestClientDownloadFailureDiagnostics(t *testing.T) {
	// Keep the real HTTP redirect handler. Only the wire is synthetic.
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	const source = "https://origin.invalid"
	const marker = "synthetic-query-marker"
	const signed = "https://redirect.invalid/opaque-path?ticket=" + marker
	var followed int
	http.DefaultTransport = clientRoundTrip(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "origin.invalid":
			return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {signed}}, Body: http.NoBody}, nil
		case "redirect.invalid":
			if r.URL.String() == signed {
				followed++
			}
		}
		return nil, io.ErrUnexpectedEOF
	})
	if _, err := http.Get(source); err == nil || !strings.Contains(err.Error(), marker) || followed != 1 {
		t.Fatal("HTTP redirect did not expose the synthetic control")
	}
	h := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.311", SHA256: strings.Repeat("a", 64)}
	root := t.TempDir()
	env := append(h.Environment(), "LEGION_HARNESS_CACHE_DIR="+root, "LEGION_HARNESS_CACHE_URL="+source)
	check := func(text string) {
		t.Helper()
		for _, part := range []string{marker, "ticket=", "opaque-path", ".invalid", "https://"} {
			if strings.Contains(text, part) {
				t.Error("download diagnostic retained URL material")
				return
			}
		}
	}
	err := downloadClient(t.Context(), h, env, io.Discard)
	if err == nil || err.Error() != "client download request failed" || errors.Unwrap(err) != nil || followed != 2 {
		t.Error("unsafe or missing download failure")
	}
	check(fmt.Errorf("outer: %w", err).Error())
	if err := os.WriteFile(filepath.Join(root, "min-claude"), []byte(h.Version), 0600); err != nil {
		t.Fatal(err)
	}
	m := &manager{cfg: Config{harnessDefaults: root}, namespaced: true, stderr: io.Discard}
	prepared, reply := m.prepareHarness(t.Context(), shimwire.LauncherPrepareHarness{ID: "download", Generation: 1, Harness: h, Env: env}, nil)
	if prepared != nil || reply.OK || followed != 3 || !strings.Contains(reply.Error, "client download request failed") {
		t.Error("redirect failure did not reach the preparation reply")
	}
	check(reply.Error)
	wire, err := reply.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	check(string(wire))

	badSource := []string{"LEGION_HARNESS_CACHE_URL=" + signed}
	if err := downloadClient(t.Context(), h, badSource, io.Discard); err == nil || !strings.Contains(err.Error(), "client source") {
		t.Fatal("expected invalid source")
	} else {
		check(err.Error())
	}
	http.DefaultTransport = clientRoundTrip(func(*http.Request) (*http.Response, error) { return nil, os.ErrDeadlineExceeded })
	if err := downloadClient(t.Context(), h, env, io.Discard); err == nil || err.Error() != "client download timed out" {
		t.Fatal("missing download timeout")
	}
	for _, tc := range []struct {
		name  string
		cause error
	}{{"canceled", context.Canceled}, {"deadline", context.DeadlineExceeded}} {
		t.Run(tc.name, func(t *testing.T) {
			http.DefaultTransport = clientRoundTrip(func(*http.Request) (*http.Response, error) { return nil, fmt.Errorf("%s: %w", signed, tc.cause) })
			err := downloadClient(t.Context(), h, env, io.Discard)
			if err != tc.cause {
				t.Fatal("download did not preserve a clean context error")
			}
		})
	}
	for _, tc := range []struct {
		name     string
		status   int
		location string
		mirror   bool
		want     string
	}{
		{"status", http.StatusForbidden, "", false, "HTTP 403"},
		{"downgrade", http.StatusFound, "http://redirect.invalid/opaque-path?ticket=" + marker, false, "unsafe client redirect"},
		{"body", http.StatusOK, "", false, "client download body failed"},
		{"archive", http.StatusOK, "", true, "client download gzip failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			http.DefaultTransport = clientRoundTrip(func(r *http.Request) (*http.Response, error) {
				requests++
				if r.URL.Scheme != "https" {
					t.Error("download followed an insecure redirect")
				}
				return &http.Response{
					StatusCode: tc.status, Status: signed,
					Header: http.Header{"Location": {tc.location}},
					Body:   io.NopCloser(iotest.ErrReader(errors.New(signed))),
				}, nil
			})
			config := env
			if tc.mirror {
				config = []string{"LEGION_HARNESS_CLAUDE_MIRROR=" + source}
			}
			err := downloadClient(t.Context(), h, config, io.Discard)
			if tc.location != "" && requests != 1 {
				t.Errorf("downgrade sent %d requests, want one", requests)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.Unwrap(err) != nil {
				t.Fatal("unsafe or indistinguishable download failure")
			}
			check(err.Error())
		})
	}
}

type cacheLockWait struct {
	context.Context
	waiting  chan struct{}
	signaled atomic.Bool
}

func (c *cacheLockWait) Done() <-chan struct{} {
	if c.signaled.CompareAndSwap(false, true) {
		c.waiting <- struct{}{}
	}
	return c.Context.Done()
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
			entered, release := make(chan struct{}), make(chan struct{})
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if seen.Add(1) == 2 {
					close(entered)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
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
			ctx := testwait.Context(t)
			done := make(chan error, 3)
			fetch := func(c context.Context) { _, err := fetchClient(c, build, env, io.Discard); done <- err }
			// The first transfer failed its digest check. Hold the next response until
			// both other callers have missed the cache and blocked on the writer lock.
			func() {
				defer close(release)
				go fetch(ctx)
				testwait.Receive(t, "cold download", entered)
				waiting := make(chan struct{}, 2)
				for range 2 {
					go fetch(&cacheLockWait{Context: ctx, waiting: waiting})
				}
				for range 2 {
					testwait.Receive(t, "contended cache lock", waiting)
				}
				if seen.Load() != 2 {
					t.Fatal("more than one replacement transfer")
				}
			}()
			for range 3 {
				if err := testwait.Receive(t, "verified client", done); err != nil {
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
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyStandaloneClient(t.Context(), file, build, false, roleInitHelperLaunch(t, self)); err == nil {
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
	sealed, _, err := sealHarness(path, build.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer sealed.Close()
	fd, err := unix.FcntlInt(sealed.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		t.Fatal(err)
	}
	build.SHA256 = strings.Repeat("a", 64)
	if file, err := preparedClient(fd, build); err == nil || !strings.Contains(err.Error(), "does not match the selected SHA-256") {
		if file != nil {
			file.Close()
		}
		t.Fatalf("sealed file with the wrong digest returned %v", err)
	}
}

func TestColdAndWarmClientProbesUseTheSelectedExecutable(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"omp", "claude"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			version, output := "2.1.311", "2.1.311"
			if tool == "omp" {
				version, output = "18.1.0", "omp/18.1.0"
			}
			if err := os.WriteFile(filepath.Join(root, "min-"+tool), []byte(version), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, build := range []string{"one", "two"} {
				body := []byte("#!/bin/sh\n[ \"$1\" = --version ] || exit 9\necho " + output + "\n# " + build + "\n")
				want := shimwire.HarnessIdentity{Tool: tool, Version: version, SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
				var requests atomic.Int32
				cache := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if r.URL.Path != "/"+tool+"/"+version+"/"+want.SHA256 || r.Header.Get("Authorization") != "" {
						t.Error("unexpected request for the client")
						http.Error(w, "refused", http.StatusForbidden)
						return
					}
					_, _ = w.Write(body)
				}))
				t.Cleanup(cache.Close)
				env := append(want.Environment(), "LEGION_HARNESS_CACHE_URL="+cache.URL, "LEGION_HARNESS_CACHE_DIR="+root)
				selected, err := selectedHarness(tool, env)
				if err != nil || selected != want {
					t.Fatalf("selected %+v, %v, want %+v", selected, err, want)
				}
				checks := 0
				check := func(ctx context.Context, file *os.File, h shimwire.HarnessIdentity) error {
					checks++
					return verifyStandaloneClient(ctx, file, h, false, roleInitHelperLaunch(t, self))
				}
				for _, state := range []string{"cold", "warm"} {
					file, _, err := prepareClient(t.Context(), selected, env, io.Discard, root, check)
					if err != nil {
						t.Fatalf("%s cache, build %s, %v", state, build, err)
					}
					err = verifyDigest(io.NewSectionReader(file, 0, maxExecutableSize+1), want.SHA256)
					file.Close()
					if err != nil || requests.Load() != 1 {
						t.Fatalf("%s cache, build %s, digest error %v, requests %d", state, build, err, requests.Load())
					}
					cache.Close()
				}
				if checks != 2 {
					t.Fatalf("verified the selected executable %d times, want both preparations", checks)
				}
			}
		})
	}
}

func TestControllerChildKeepsOnlyItsExistingAccessAfterClearingRoleMarkers(t *testing.T) {
	t.Parallel()
	root := namespaceScratch(t, "")
	fixed := filepath.Join(root, "fixed")
	secret := filepath.Join(fixed, RoleLauncherDir, LauncherTokenFile)
	private := filepath.Join(fixed, RolePrivateDir)
	for _, dir := range []string{
		filepath.Dir(secret), private, filepath.Join(root, "home"), filepath.Join(fixed, RoleGHDir),
		filepath.Join(fixed, RoleStateDir), filepath.Join(root, "role-tmp"), filepath.Join(root, "role-homes"),
	} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	token := ownToken("controller")
	if err := os.WriteFile(secret, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	body := []byte(`#!/bin/sh
set -eu
if [ "$1" = --version ]; then
    [ "$HOME" = /tmp ] && [ -z "${LEGION_ROLE:-}" ] && [ -z "${LEGION_GENERATION:-}" ] || exit 14
    echo omp/18.2.0
    exit 0
fi
[ "$LEGION_ROLE" = controller ] && [ "$LEGION_GENERATION" = 1 ] || exit 15
before=$(cat "$2")
[ -n "$before" ] && [ -r "$3" ] || exit 16
unset LEGION_GENERATION LEGION_ROLE
[ "$(cat "$2")" = "$before" ] && [ -r "$3" ] || exit 17
printf 'same access\n' >"$4"
exec /bin/sleep 60
`)
	h := shimwire.HarnessIdentity{Tool: "omp", Version: "18.2.0", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	if err := os.WriteFile(filepath.Join(root, "min-omp"), []byte(h.Version), 0600); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(root, "cache")
	dir := filepath.Join(cache, h.Tool, h.Version, h.SHA256)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, h.Tool)
	if err := testexec.WriteFile(path, body, 0700); err != nil {
		t.Fatal(err)
	}
	m, listener, log := servedManager(t, token, Config{
		Sandbox: "controller", Role: "controller", Token: token, PrivateDir: private,
		roleHome: filepath.Join(root, "home"), roleFixedRoot: fixed, roleTempDir: filepath.Join(root, "role-tmp"),
		roleHomeLayers: filepath.Join(root, "role-homes"), roleInitLaunch: roleInitByTestBinary(t), harnessDefaults: root,
	})
	g := acceptRole(t, listener)
	g.acknowledge()
	if m.namespaced || !g.hello.PreparesHarnesses {
		t.Fatal("expected the single-controller manager with preparation support")
	}
	seen := filepath.Join(root, "seen")
	selection := append(h.Environment(), "LEGION_HARNESS_CACHE_DIR="+cache, "LEGION_HARNESS_CACHE_URL=invalid")
	start := shimwire.LauncherStart{
		ID: "without", Generation: 1, AgentExecutable: shimwire.DefaultOMPExecutable,
		Argv: []string{"/proc/self/fd/3", "start", secret, path, seen},
		Env:  append(selection, "LEGION_ROLE=controller", "LEGION_GENERATION=1"),
	}
	for _, tc := range []struct{ id, preparation, refusal string }{
		{"without", "", "requires preparation before start"},
		{"guessed", "local", "holds no matching harness preparation"},
	} {
		start.ID, start.PreparedHarness = tc.id, tc.preparation
		result := g.start(start)
		if result.OK || result.ID != tc.id || !strings.Contains(result.Error, tc.refusal) {
			t.Fatalf("cached executable authorized an unprepared start or missed the check: %+v", result)
		}
		if _, err := os.Stat(seen); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected controller side effect before preparation: %v", err)
		}
		t.Logf("%s denied: %s", tc.id, result.Error)
	}
	request := shimwire.LauncherPrepareHarness{ID: "local", Generation: 1, Harness: h, Env: selection}
	if result := g.answer(request).(shimwire.LauncherPrepareHarnessResult); !result.OK || result.ID != request.ID || result.Harness != h {
		t.Fatalf("genuine launcher preparation failed: %+v, %s", result, log.String())
	}
	start.ID, start.PreparedHarness = "authorized", request.ID
	if result := g.start(start); !result.OK || result.ID != start.ID {
		t.Fatalf("matching prepared start: %+v", result)
	}
	testwait.Eventually(t, "the controller child to verify its preexisting mount access", func() bool {
		got, err := os.ReadFile(seen)
		return err == nil && string(got) == "same access\n"
	})
	g.stop(1)
	t.Log("authenticated preparation started the same generation and the controller retained its original access")
}

func TestProbeNamespaceLostTasksDoNotProveGroupExit(t *testing.T) {
	root := t.TempDir()
	group := filepath.Join(root, "41")
	stat := func(dir string, pid int, state string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf("%d (probe) %s 1 41 %s77\n", pid, state, strings.Repeat("0 ", 16))
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
	}
	stat(group, 41, "Z")
	for _, tid := range []int{42, 43, 44} {
		stat(filepath.Join(group, "task", fmt.Sprint(tid)), tid, "S")
	}
	last := filepath.Join(group, "task", "44", "ns", "user")
	if err := os.MkdirAll(filepath.Dir(last), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(last, nil, 0600); err != nil {
		t.Fatal(err)
	}
	var role unix.Stat_t
	if err := unix.Stat(last, &role); err != nil {
		t.Fatal(err)
	}
	roles := []unix.Stat_t{role}
	var scans, checked int
	err := endEveryWith(func() ([]descendant, error) {
		scans++
		p, in, err := inUserNamespacesAt(root, 41, roles, func(path string) (*os.File, error) {
			if scans > 2 {
				return os.Open(path)
			}
			task := filepath.Join(group, "task", fmt.Sprint(41+scans))
			if path != filepath.Join(task, "ns", "user") {
				t.Fatalf("unexpected selected task %s", path)
			}
			if err := os.Rename(task, filepath.Join(root, filepath.Base(task))); err != nil {
				t.Fatal(err)
			}
			return nil, &os.PathError{Op: "open", Path: path, Err: []error{syscall.ENOENT, syscall.ESRCH}[scans-1]}
		})
		switch {
		case scans <= 2:
			if err == nil || in || !p.live {
				t.Fatalf("lost thread on scan %d counted as exit: %+v %v %v", scans, p, in, err)
			}
		case scans == 3:
			if err != nil || !in || !p.live || p.start != 77 {
				t.Fatalf("missed surviving thread: %+v %v %v", p, in, err)
			}
			return []descendant{p}, nil
		default:
			if err != nil || in || p.live {
				t.Fatalf("group exit: %+v %v %v", p, in, err)
			}
		}
		return nil, err
	}, func(p descendant) error {
		current, in, err := inUserNamespacesAt(root, p.pid, roles, os.Open)
		if err != nil || !in || !current.live || current.start != p.start {
			t.Fatalf("unconfirmed survivor: %+v %v %v", current, in, err)
		}
		checked++
		return os.Rename(group, filepath.Join(root, "exited"))
	})
	if err != nil || scans != 5 || checked != 1 {
		t.Fatalf("scans=%d checked=%d: %v", scans, checked, err)
	}
}

func TestProbeNamespaceDeniedLookupIsUncertain(t *testing.T) {
	for _, denied := range []error{syscall.EACCES, syscall.EPERM} {
		p, in, err := inUserNamespacesAt("/proc", os.Getpid(), nil, func(path string) (*os.File, error) {
			return nil, &os.PathError{Op: "open", Path: path, Err: denied}
		})
		if !p.live || in || !errors.Is(err, denied) {
			t.Fatalf("permission failure %v: %+v %v %v", denied, p, in, err)
		}
		p.start = 0
		if ok, err := sameProbeProcess(p, unix.Stat_t{}); ok || err == nil {
			t.Fatalf("unknown identity accepted: %v %v", ok, err)
		}
	}
}

func TestWithinScopesDeniedTasksAfterRoleExit(t *testing.T) {
	root := t.TempDir()
	self := os.Getpid()
	pid := self + 100
	if err := os.Mkdir(filepath.Join(root, fmt.Sprint(self)), 0700); err != nil {
		t.Fatal(err)
	}
	group := filepath.Join(root, fmt.Sprint(pid))
	task := filepath.Join(group, "task", fmt.Sprint(pid+1))
	if err := os.MkdirAll(filepath.Join(task, "ns"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	stat := func(id int, state string) string {
		return fmt.Sprintf("%d (worker) %s 1 %d %s77\n", id, state, pid, strings.Repeat("0 ", 16))
	}
	write(filepath.Join(group, "stat"), stat(pid, "Z"))
	write(filepath.Join(task, "stat"), stat(pid+1, "S"))
	link := filepath.Join(task, "ns", "user")
	write(link, "")
	marker := filepath.Join(root, "held")
	write(marker, "")
	held, err := os.Open(marker)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	// Neither an exited init nor the launcher's own PID is a candidate here.
	spaces := []*roleSpace{{init: pid + 2, user: held}}
	g := &pidGuard{namespaceRoot: root}
	inside := fmt.Sprintf("1000 %d 1\n", os.Getuid())
	outside := "0 0 4294967295\n"
	write(filepath.Join(group, "uid_map"), outside)
	for _, denied := range []error{syscall.EACCES, syscall.EPERM} {
		calls := 0
		g.openNamespace = func(path string) (*os.File, error) {
			calls++
			if path != link {
				t.Fatalf("unexpected task link %s", path)
			}
			return nil, &os.PathError{Op: "open", Path: path, Err: denied}
		}
		for _, mapping := range []string{inside, "", "invalid\n", "0 0 0\n", "1 0 4294967295\n", "0 0 2\nbad\n"} {
			write(filepath.Join(task, "uid_map"), mapping)
			left, err := g.within(spaces)
			if len(left) != 0 || !errors.Is(err, denied) {
				t.Fatalf("possible member accepted: %v %v", left, err)
			}
		}
		if denied == syscall.EACCES {
			write(filepath.Join(task, "uid_map"), inside)
			err := endEveryWith(func() ([]descendant, error) { return g.within(spaces) }, func(descendant) error {
				t.Fatal("possible member selected without proof")
				return nil
			})
			if !errors.Is(err, errRoleMayRun) || !errors.Is(err, denied) {
				t.Fatalf("uncertain cleanup: %v", err)
			}
		}
		write(filepath.Join(task, "uid_map"), outside)
		before := calls
		err := endEveryWith(func() ([]descendant, error) { return g.within(spaces) }, func(descendant) error {
			t.Fatal("denied task selected for signaling")
			return nil
		})
		if err != nil || calls-before != 2 {
			t.Fatalf("unrelated task blocked cleanup: %v (%d lookups)", err, calls-before)
		}
	}
	// A stale directory, a changed group start or a lost selected thread
	// cannot use a replacement task's wide map to clear the scan.
	for _, change := range []string{"start", "task", "gone"} {
		write(filepath.Join(group, "stat"), stat(pid, "Z"))
		g.openNamespace = func(path string) (*os.File, error) {
			switch change {
			case "start":
				write(filepath.Join(group, "stat"), strings.Replace(stat(pid, "Z"), "77\n", "78\n", 1))
			case "task":
				if err := os.Rename(task, filepath.Join(root, "old")); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(task, "stat"), stat(pid+1, "S"))
				write(filepath.Join(task, "uid_map"), outside)
			case "gone":
				return nil, syscall.ENOENT
			}
			return nil, syscall.EACCES
		}
		if left, err := g.within(spaces); len(left) != 0 || err == nil {
			t.Fatalf("%s cleared uncertain task: %v %v", change, left, err)
		}
	}
	write(filepath.Join(task, "uid_map"), inside)
	if err := os.Rename(marker, link); err != nil {
		t.Fatal(err)
	}
	g.openNamespace = nil
	left, err := g.within(spaces)
	if err != nil || len(left) != 1 || left[0].pid != pid || !left[0].live || left[0].start != 77 {
		t.Fatalf("missed reparented member: %+v %v", left, err)
	}
}

func TestWithinDeniedAdjacentProcess(t *testing.T) {
	testDeniedNeighbor(t, false)
}

func TestWithinDeniedConcurrentOneID(t *testing.T) {
	testDeniedNeighbor(t, true)
}

func testDeniedNeighbor(t *testing.T, narrow bool) {
	t.Helper()
	pids, err := procPIDs("/proc")
	if err != nil {
		t.Fatal(err)
	}
	self := os.Getpid()
	for _, pid := range pids {
		if pid == self {
			continue
		}
		dir := filepath.Join("/proc", fmt.Sprint(pid))
		file, err := os.Open(filepath.Join(dir, "ns", "user"))
		if err == nil {
			file.Close()
			continue
		}
		if !errors.Is(err, os.ErrPermission) {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, "uid_map"))
		var inside, outside, count uint64
		if err != nil {
			continue
		}
		if _, err := fmt.Sscan(string(body), &inside, &outside, &count); err != nil || count == 0 || (count == 1) != narrow {
			continue
		}
		if narrow {
			own, err := unix.Getsid(0)
			other, peerErr := unix.Getsid(pid)
			if err != nil || peerErr != nil || own <= 0 || own != other {
				continue
			}
		}
		root := t.TempDir()
		if err := os.Symlink("/proc/self", filepath.Join(root, fmt.Sprint(self))); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dir, filepath.Join(root, fmt.Sprint(pid))); err != nil {
			t.Fatal(err)
		}
		held, err := os.CreateTemp(root, "held")
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		spaces := []*roleSpace{{user: held}}
		denials := 0
		g := &pidGuard{namespaceRoot: root, openNamespace: func(path string) (*os.File, error) {
			f, err := os.Open(path)
			if errors.Is(err, os.ErrPermission) {
				denials++
			}
			return f, err
		}}
		err = endEveryWith(func() ([]descendant, error) { return g.within(spaces) }, func(descendant) error {
			t.Fatal("unrelated neighbor selected for signaling")
			return nil
		})
		if err != nil || denials != 2 {
			t.Fatalf("neighbor check: %d denials, %v", denials, err)
		}
		return
	}
	t.Skipf("requires an independently denied neighbor matching narrow=%v", narrow)
}

func TestWithinDeniedSingleIDNeedsIndependentSessionEvidence(t *testing.T) {
	root := t.TempDir()
	self := os.Getpid()
	pid := self + 100
	write := func(id int, file, text string) {
		t.Helper()
		dir := filepath.Join(root, fmt.Sprint(id))
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	stat := func(id, session, start int) string {
		return fmt.Sprintf("%d (worker) S 1 %d %d %s%d\n", id, id, session, strings.Repeat("0 ", 15), start)
	}
	write(self, "stat", stat(self, 7, 10))
	write(pid, "uid_map", fmt.Sprintf("0 %d 1\n", os.Getuid()))
	held, err := os.CreateTemp(root, "held")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	spaces := []*roleSpace{{user: held, init: pid + 1}}
	denials := 0
	g := &pidGuard{namespaceRoot: root, openNamespace: func(string) (*os.File, error) {
		denials++
		return nil, syscall.EACCES
	}}
	// The init has exited. The parent, UID map and start do not distinguish
	// a detached role survivor from an unrelated single-threaded neighbor.
	for _, sid := range []int{0, 9, pid, pid + 1} {
		write(pid, "stat", stat(pid, sid, 77))
		if left, err := g.within(spaces); len(left) != 0 || !errors.Is(err, syscall.EACCES) {
			t.Fatalf("session %d cleared a possible member: %+v %v", sid, left, err)
		}
	}
	write(pid, "stat", stat(pid, 7, 77))
	before := denials
	err = endEveryWith(func() ([]descendant, error) { return g.within(spaces) }, func(descendant) error {
		t.Fatal("denied neighbor selected for signaling")
		return nil
	})
	if err != nil || denials-before != 2 {
		t.Fatalf("same-session neighbor: %v (%d lookups)", err, denials-before)
	}
	write(self, "stat", stat(self, 0, 10))
	if _, err := g.within(spaces); !errors.Is(err, syscall.EACCES) {
		t.Fatalf("missing launcher session: %v", err)
	}
}

func TestMicroVMRoleHasIndependentSession(t *testing.T) {
	for _, microVM := range []bool{false, true} {
		attr, err := roleNamespaceAttr(microVM)
		if err != nil {
			t.Fatal(err)
		}
		if attr.Setsid != microVM || attr.Setpgid == microVM || attr.Pgid != 0 {
			t.Fatalf("microVM=%v setsid=%v setpgid=%v pgid=%d", microVM, attr.Setsid, attr.Setpgid, attr.Pgid)
		}
	}
}
