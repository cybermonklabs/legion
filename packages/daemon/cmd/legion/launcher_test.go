package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type syncBuffer = testlog.Buffer

func TestTheLauncherCommandServesEveryRoleOfARolesDirectory(t *testing.T) {
	rolesDir := t.TempDir()
	for _, role := range []string{"tester", "reviewer"} {
		for _, name := range []string{"launcher", "private"} {
			if err := os.MkdirAll(filepath.Join(rolesDir, role, name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(rolesDir, role, "launcher", "LAUNCHER_TOKEN"), []byte("token-"+role+"\n"), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POD_UID", "pod-7")
	ctx, cancel := context.WithCancel(context.Background())
	var stdout, stderr syncBuffer
	exited, ended := make(chan int, 1), make(chan struct{})
	go func() {
		defer close(ended)
		exited <- run(ctx, []string{
			"legion", "launcher", "--connect", "tcp://" + listener.Addr().String(), "--sandbox", "legion-acme-1",
			"--roles-dir", rolesDir, "--role", "tester", "--role", "reviewer", "--stop-grace", "2s",
		}, &stdout, &stderr)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-ended:
		case <-time.After(testwait.Bounded(t, testwait.DefaultSpan, 10*time.Second)):
			t.Errorf("the launcher had not exited after the test stopped it; stderr: %s", stderr.String())
		}
	})

	hellos := map[string]shimwire.LauncherHello{}
	for range 2 {
		conn, err := listener.Accept()
		if err != nil {
			t.Fatalf("accept: %v; the launcher's log: %s", err, stderr.String())
		}
		t.Cleanup(func() { _ = conn.Close() })
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		hello, ok := frame.(shimwire.LauncherHello)
		if !ok {
			t.Fatalf("first frame = %#v, want a launcher hello", frame)
		}
		hellos[hello.Role] = hello
		if err := shimwire.NewWriter(conn).WriteFrame(shimwire.LauncherHelloAck{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, role := range []string{"tester", "reviewer"} {
		hello := hellos[role]
		if hello.Token != "token-"+role || hello.Sandbox != "legion-acme-1" || hello.PodUID != "pod-7" {
			t.Fatalf("role %s hello = %#v, want its own token, the sandbox and POD_UID's pod", role, hello)
		}
	}
	if !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool {
		return strings.Contains(stderr.String(), "tester: launcher: connected") && strings.Contains(stderr.String(), "reviewer: launcher: connected")
	}) {
		t.Fatalf("the launcher logged %q, want each role's acknowledged hello behind its role's name", stderr.String())
	}
	cancel()
	if code := testwait.Receive(t, "the launcher's exit at the container's stop", exited); code != 0 {
		t.Fatalf("exit %d at the container's stop; stderr: %s", code, stderr.String())
	}
}

//nolint:paralleltest // it runs `legion launcher` in this process, which points the process's standard logger at the test's own stderr (podLogs).
func TestTheLauncherCommandRefusesAMixOfItsTwoForms(t *testing.T) {
	token := filepath.Join(t.TempDir(), "LAUNCHER_TOKEN")
	if err := os.WriteFile(token, []byte("token"), 0o400); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"a roles directory and a token file", []string{"--roles-dir", t.TempDir(), "--role", "tester", "--token-file", token}, "no --token-file or --private-dir"},
		{"a roles directory and a private directory", []string{"--roles-dir", t.TempDir(), "--role", "tester", "--private-dir", t.TempDir()}, "no --token-file or --private-dir"},
		{"two roles without a roles directory", []string{"--token-file", token, "--role", "tester", "--role", "reviewer", "--private-dir", t.TempDir()}, "several roles need --roles-dir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			args := append([]string{"legion", "launcher", "--connect", "tcp://127.0.0.1:1", "--sandbox", "s", "--pod-uid", "p"}, tc.args...)
			if code := run(ctx, args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit %d, stderr %q; want 2 naming %q", code, stderr.String(), tc.want)
			}
		})
	}
}

func TestTheLauncherCommandRefusesAWordItDoesNotKnowByTheWord(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"role-inix"},
		{"role-inix", "--generation", "1"},
		{"--connect", "tcp://127.0.0.1:1", "role-inix", "--status-fd", "3"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var stdout, stderr bytes.Buffer
		code := run(ctx, append([]string{"legion", "launcher"}, args...), &stdout, &stderr)
		cancel()
		if want := `legion launcher: unknown command "role-inix" for "legion launcher"`; code != 2 || !strings.Contains(stderr.String(), want) || strings.Contains(stderr.String(), "unknown flag") {
			t.Errorf("legion launcher %q = %d, stderr %q; want 2 naming the word: %q", args, code, stderr.String(), want)
		}
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it runs `legion launcher` in this process, which points the process's standard logger at the test's own stderr (podLogs).
func TestTheLauncherCommandRefusesAFlagWithoutTheOneItNeeds(t *testing.T) {
	token := filepath.Join(t.TempDir(), "LAUNCHER_TOKEN")
	if err := os.WriteFile(token, []byte("token"), 0o400); err != nil {
		t.Fatal(err)
	}
	const (
		pool     = "example-project.svc.id.goog"
		provider = "https://container.googleapis.com/v1/projects/example-project/locations/example-location/clusters/example-cluster"
		disk     = "launcher: --test-postgres-disk says the test database's directory is a disk of its own: it needs --test-postgres"
	)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"the pool alone", []string{"--roles-dir", t.TempDir(), "--role", "tester", "--microvm", "--metadata-workload-pool", pool},
			"the metadata endpoint is named in part: no --metadata-identity-provider"},
		{"the identity provider alone", []string{"--roles-dir", t.TempDir(), "--role", "tester", "--microvm", "--metadata-identity-provider", provider},
			"the metadata endpoint is named in part: no --metadata-workload-pool"},
		{"a gVisor pod", []string{"--roles-dir", t.TempDir(), "--role", "tester", "--metadata-workload-pool", pool, "--metadata-identity-provider", provider},
			"the metadata endpoint serves a microVM's pod: it needs --microvm"},
		{"the controller's form in a gVisor pod", []string{"--token-file", token, "--role", "controller", "--private-dir", t.TempDir(), "--metadata-workload-pool", pool, "--metadata-identity-provider", provider},
			"the metadata endpoint serves a microVM's pod: it needs --microvm"},
		{"the disk in an issue pod's form", []string{"--roles-dir", t.TempDir(), "--role", "tester", "--test-postgres-disk"}, disk},
		{"the disk in the controller's form", []string{"--token-file", token, "--role", "tester", "--private-dir", t.TempDir(), "--test-postgres-disk"}, disk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := refusalContext(t)
			defer cancel()
			var stdout, stderr bytes.Buffer
			args := append([]string{"legion", "launcher", "--connect", "tcp://127.0.0.1:1", "--sandbox", "s", "--pod-uid", "p"}, tc.args...)
			if code := run(ctx, args, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit %d, stderr %q; want 1 naming %q", code, stderr.String(), tc.want)
			}
		})
	}
}

func TestRoleInitIsHiddenAndRefusesToRunOutsideARolesNamespaces(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"legion", "launcher", "--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "Usage:") || strings.Contains(stdout.String()+stderr.String(), "role-init") {
		t.Fatalf("launcher --help: exit %d, stdout %q, stderr %q; want its usage on stdout without the hidden role-init", code, stdout.String(), stderr.String())
	}
	stderr.Reset()
	if code := run(context.Background(), []string{"legion", "launcher", "role-init", "--roles-dir", "/r", "--role", "a", "--status-fd", "3"}, &stdout, &stderr); code != launcher.RoleInitSetupFailedExit {
		t.Fatalf("role-init with no shim argv: exit %d, %q; want its usage and exit %d", code, stderr.String(), launcher.RoleInitSetupFailedExit)
	}
	stderr.Reset()
	if code := run(context.Background(), []string{"legion", "launcher", "role-init", "--no-such-flag"}, &stdout, &stderr); code != launcher.RoleInitSetupFailedExit {
		t.Fatalf("role-init with a flag it does not know: exit %d, %q; want %d", code, stderr.String(), launcher.RoleInitSetupFailedExit)
	}
	stderr.Reset()
	code := run(context.Background(), []string{"legion", "launcher", "role-init", "--roles-dir", t.TempDir(), "--home-layers", "/legion/.role-homes/pod-1", "--role", "a", "--generation", "1", "--status-fd", "3", "--", "/bin/true"}, &stdout, &stderr)
	if code != launcher.RoleInitSetupFailedExit || !strings.Contains(stderr.String(), "role-init: not the init of a PID namespace of its own") {
		t.Fatalf("role-init outside a role's namespaces: exit %d, %q; want a refusal with exit %d", code, stderr.String(), launcher.RoleInitSetupFailedExit)
	}
	stderr.Reset()
	code = run(context.Background(), []string{"legion", "launcher", "role-init", "--roles-dir", t.TempDir(), "--home-layers", "/legion/.role-homes/pod-1", "--role", "a", "--generation", "1", "--microvm", "--status-fd", "3", "--", "/bin/true"}, &stdout, &stderr)
	if code != launcher.RoleInitSetupFailedExit || !strings.Contains(stderr.String(), "role-init: runs only under the launcher") {
		t.Fatalf("role-init --microvm outside a role's namespaces: exit %d, %q; want a refusal naming the launcher with exit %d", code, stderr.String(), launcher.RoleInitSetupFailedExit)
	}
}

func TestRoleInitExitsZeroOnlyWhenItHasSeenItsRoleEnd(t *testing.T) {
	t.Parallel()
	for want, ended := range map[int]error{
		0:                                nil,
		launcher.RoleLeftExit:            fmt.Errorf("%w: a look failed", launcher.ErrRoleLeft),
		launcher.RoleInitSetupFailedExit: errors.New("its setup failed"),
	} {
		var stdout, stderr bytes.Buffer
		cmd := newRoleInitCommandRunning(&stdout, &stderr, func(context.Context, launcher.RoleInitConfig) error { return ended })
		if code := clicmd.Execute(context.Background(), cmd, []string{"--roles-dir", "/r", "--role", "a", "--generation", "1", "--status-fd", "3", "--", "/bin/true"}); code != want {
			t.Errorf("role-init that ended with %v: exit %d, %q; want %d", ended, code, stderr.String(), want)
		}
	}
}

func TestRoleInitsOwnLinesPrintNoCredentialAURLCarries(t *testing.T) {
	t.Parallel()
	const token = "FAKEtok3nZQ9x"
	for _, value := range []string{
		"https://legion-reader:" + token + "@d.example/status",
		"https://d.example/status?token=" + token,
	} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"legion", "launcher", "role-init", "--status-fd", value}, &stdout, &stderr)
		printed := stdout.String() + stderr.String()
		shown := strings.ReplaceAll(printed, token, "<the token>")
		if code != launcher.RoleInitSetupFailedExit {
			t.Errorf("role-init --status-fd <a URL> = exit %d, %q; want %d", code, shown, launcher.RoleInitSetupFailedExit)
		}
		if strings.Contains(printed, token) {
			t.Errorf("role-init printed the token its flag's value carries: %s", shown)
		}
		if strings.Contains(printed, "legion-reader") {
			t.Errorf("role-init printed the user name its flag's value carries: %s", shown)
		}
		if want := redact.URLCredentials(`"` + value + `"`); !strings.Contains(stderr.String(), want) {
			t.Errorf("role-init printed %q, want it to quote the value as %s", shown, want)
		}
	}
}

func TestTheLaunchersCommandLineForItsDeleterIsOneVolumeTrimDeleteReads(t *testing.T) {
	t.Parallel()
	cover := launcher.RoleCover{
		RolesDir: "/var/run/legion/roles", Home: "/home/legion",
		HomeMounts: "/var/run/legion/home", FixedRoot: "/var/run/legion", TempDir: "/legion/.role-tmp", HomeLayers: "/legion/.role-homes/pod-1",
	}
	for _, tc := range []struct {
		name    string
		microVM bool
		refusal string
	}{
		{"a gVisor pod", false, "volume-trim-delete: not the init of a PID namespace of its own"},
		{"a microVM pod", true, "volume-trim-delete: runs only under the launcher"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv, err := launcher.VolumeTrimDeleteArgv(cover, tc.microVM)
			if err != nil {
				t.Fatal(err)
			}
			if len(argv) < 3 || argv[1] != "launcher" || argv[2] != launcher.VolumeTrimDeleteSubcommand {
				t.Fatalf("the launcher runs its deleter as %q, want this binary's launcher %s", argv, launcher.VolumeTrimDeleteSubcommand)
			}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), append([]string{"legion", "launcher", launcher.VolumeTrimDeleteSubcommand}, argv[3:]...), &stdout, &stderr)
			if code != 1 || !strings.Contains(stderr.String(), tc.refusal) {
				t.Fatalf("legion launcher volume-trim-delete %q, the launcher's own command line: exit %d, %q; want exit 1 and the refusal %q, every flag read", argv[3:], code, stderr.String(), tc.refusal)
			}
		})
	}
}

func TestTheLaunchersCommandLineForRoleInitIsOneRoleInitReads(t *testing.T) {
	t.Parallel()
	for _, microVM := range []bool{false, true} {
		t.Run(map[bool]string{false: "a gVisor pod", true: "a microVM pod"}[microVM], func(t *testing.T) {
			written := launcher.RoleInitConfig{
				RoleCover: launcher.RoleCover{
					RolesDir: "/var/run/legion/roles", Home: "/home/legion",
					HomeMounts: "/var/run/legion/home", FixedRoot: "/var/run/legion", TempDir: "/legion/.role-tmp", HomeLayers: "/legion/.role-homes/pod-1",
				},
				Role: "tester", Generation: 7, StatusFD: 3, MicroVM: microVM, Preloads: microVM,
				Argv: []string{"legion", "worker-shim", "--connect", "tcp://127.0.0.1:1", "--", "omp"},
			}
			if microVM {
				written.RoleCover.AdminDir = "/vws/run/admin"
				written.DSNFile, written.DSNFD = "/var/run/legion/session-store/dsn", 4
			}
			argv, err := launcher.RoleInitArgv(written)
			if err != nil {
				t.Fatal(err)
			}
			if len(argv) < 3 || argv[1] != "launcher" || argv[2] != launcher.RoleInitSubcommand {
				t.Fatalf("the launcher runs role-init as %q, want this binary's launcher %s", argv, launcher.RoleInitSubcommand)
			}
			var read *launcher.RoleInitConfig
			var stdout, stderr bytes.Buffer
			cmd := newRoleInitCommandRunning(&stdout, &stderr, func(_ context.Context, cfg launcher.RoleInitConfig) error {
				read = &cfg
				return nil
			})
			cmd.SetArgs(argv[3:])
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			if err := cmd.ExecuteContext(context.Background()); err != nil || read == nil {
				t.Fatalf("legion launcher role-init %q, the launcher's own command line: %v, %q; want it read whole and handed on", argv[3:], err, stderr.String())
			}
			got := *read
			got.Stdout, got.Stderr = nil, nil
			if !reflect.DeepEqual(got, written) {
				t.Errorf("legion launcher role-init %q read back as %+v, want the configuration it was written from, %+v", argv[3:], got, written)
			}
		})
	}
}

func TestTheLaunchersWorkspaceFlagNamesTheWorkspaceItReads(t *testing.T) {
	t.Parallel()
	const workspace = "/vws/workspaces/acme/widgets/legion-208"
	base := []string{"--connect", "tcp://127.0.0.1:1", "--sandbox", "legion-legion-legion-208", "--roles-dir", "/var/run/legion/roles", "--role", "tester"}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"told the workspace": {append(slices.Clone(base), "--workspace", workspace), workspace},
		"told none":          {base, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var read *launcher.Config
			var stdout, stderr bytes.Buffer
			cmd := newLauncherCommandRunning(&stdout, &stderr, nil, func(_ context.Context, cfg launcher.Config) error {
				read = &cfg
				return nil
			})
			cmd.SetArgs(tc.args)
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			if err := cmd.ExecuteContext(context.Background()); err != nil || read == nil {
				t.Fatalf("legion launcher %q: %v, %q; want it read and handed on", tc.args, err, stderr.String())
			}
			if read.Workspace != tc.want {
				t.Errorf("legion launcher %q hands the launcher the workspace %q, want %q", tc.args, read.Workspace, tc.want)
			}
		})
	}
}

// --docker reaches the launcher only on an actor's command line, and a pod's command line that names
// it is refused: only an issue actor runs the worker image's rootless dockerd. The control is the
// same actor command line without --docker, which hands on no Docker.
func TestTheLaunchersDockerFlagIsAnActorsAlone(t *testing.T) {
	t.Parallel()
	actor := []string{"--connect", "wss://stream.legion.example:443/stream", "--actor", "--actor-token-url", "https://launcher-token.legion.example", "--roles-dir", "/var/run/legion/roles"}
	pod := []string{"--connect", "tcp://127.0.0.1:1", "--sandbox", "legion-legion-legion-208", "--roles-dir", "/var/run/legion/roles", "--role", "tester"}
	for _, tc := range []struct {
		name   string
		args   []string
		code   int
		docker bool
	}{
		{"an actor told --docker", append(slices.Clone(actor), "--docker"), 0, true},
		{"an actor not told --docker", actor, 0, false},
		{"a pod told --docker", append(slices.Clone(pod), "--docker"), 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var read *launcher.Config
			var stdout, stderr bytes.Buffer
			cmd := newLauncherCommandRunning(&stdout, &stderr, nil, func(_ context.Context, cfg launcher.Config) error {
				read = &cfg
				return nil
			})
			if code := clicmd.Execute(context.Background(), cmd, tc.args); code != tc.code {
				t.Fatalf("legion launcher %q: exit %d, %q; want exit %d", tc.args, code, stderr.String(), tc.code)
			}
			if tc.code != 0 {
				if read != nil || !strings.Contains(stderr.String(), "launcher: --docker is an actor's: it needs --actor") {
					t.Errorf("legion launcher %q ran (%t) and said %q, want the refusal naming --docker and no run", tc.args, read != nil, stderr.String())
				}
				return
			}
			if read == nil || read.Docker != tc.docker {
				t.Errorf("legion launcher %q hands the launcher %+v, want Docker %t", tc.args, read, tc.docker)
			}
		})
	}
}

// The launcher's command line for dockerd-rootless.sh, which rootlesskit's child hands on to this
// binary, is one that legion launcher dockerd reads: every flag of the cover and dockerd's own
// arguments after --. Read by hand, it is refused, since it runs only in rootlesskit's child; a
// cover or reviews directory with a relative path is refused first.
func TestTheLaunchersCommandLineForItsDockerdIsOneDockerdReads(t *testing.T) {
	t.Parallel()
	cover := launcher.RoleCover{
		RolesDir: "/var/run/legion/roles", Home: "/home/legion", HomeMounts: "/var/run/legion/home",
		FixedRoot: "/var/run/legion", TempDir: "/legion/.role-tmp", HomeLayers: "/legion/.role-homes/actor-1",
	}
	relative := cover
	relative.RolesDir = "roles"
	for _, tc := range []struct {
		name, reviews, says string
		cover               launcher.RoleCover
	}{
		{"the launcher's own command line", "/legion/reviews", "dockerd: runs only in rootlesskit's child", cover},
		{"no reviews directory", "", "dockerd: runs only in rootlesskit's child", cover},
		{"a relative roles directory", "/legion/reviews", `dockerd: roles directory "roles" is not absolute`, relative},
		{"a relative reviews directory", "reviews", `dockerd: the reviews directory "reviews" is no absolute path`, cover},
	} {
		argv := launcher.DockerdArgv(tc.cover, tc.reviews)
		dockerd := []string{"--", "--config-file", launcher.DockerConfigFile, "--data-root", launcher.DockerDataRoot, "--host", "fd://"}
		if len(argv) < 2+len(dockerd) || argv[0] != "launcher" || argv[1] != launcher.DockerdSubcommand || !slices.Equal(argv[len(argv)-len(dockerd):], dockerd) {
			t.Fatalf("the launcher runs dockerd-rootless.sh with %q, want this binary's launcher %s, the cover and then %q", argv, launcher.DockerdSubcommand, dockerd)
		}
		if named := slices.Contains(argv, "--"+launcher.DockerdReviewsFlag); named != (tc.reviews != "") {
			t.Errorf("%s: the command line %q names --%s %t, want %t", tc.name, argv, launcher.DockerdReviewsFlag, named, tc.reviews != "")
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), append([]string{"legion"}, argv...), &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), tc.says) || stdout.Len() != 0 {
			t.Errorf("%s (%q): exit %d, stdout %q, stderr %q; want exit 1, %q and nothing on stdout", tc.name, argv, code, stdout.String(), stderr.String(), tc.says)
		}
	}
}

func TestTheLauncherAdoptsOrphansOnlyWhenItsCommandLineSaysSo(t *testing.T) {
	t.Parallel()
	token := filepath.Join(t.TempDir(), "LAUNCHER_TOKEN")
	if err := os.WriteFile(token, []byte("token"), 0o400); err != nil {
		t.Fatal(err)
	}
	base := []string{"--connect", "tcp://127.0.0.1:1", "--sandbox", "pane", "--token-file", token, "--role", "implementer", "--private-dir", "/private"}
	for _, adopts := range []bool{false, true} {
		args := slices.Clone(base)
		if adopts {
			args = append(args, "--reap-orphans")
		}
		var read *launcher.Config
		var stdout, stderr bytes.Buffer
		cmd := newLauncherCommandRunning(&stdout, &stderr, nil, func(_ context.Context, cfg launcher.Config) error {
			read = &cfg
			return nil
		})
		if code := clicmd.Execute(context.Background(), cmd, args); code != 0 || read == nil {
			t.Fatalf("legion launcher %q: exit %d, %q; want it read and handed on", args, code, stderr.String())
		}
		if login := read.PaneDispatch != nil; login != adopts {
			t.Errorf("legion launcher %q sends reports with the login of its pane: %t, want %t", args, login, adopts)
		}
		if read.ReapOrphans != adopts {
			t.Errorf("legion launcher %q tells the launcher to adopt orphans: %t, want %t", args, read.ReapOrphans, adopts)
		}
	}
}

func TestTheLauncherOfAPaneSendsAReportWithTheTokenFileOfItsPane(t *testing.T) {
	var login string
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusConflict)
	}))
	t.Cleanup(board.Close)
	file := filepath.Join(t.TempDir(), "dispatch-token")
	t.Setenv("DISPATCH_URL", board.URL)
	t.Setenv("DISPATCH_TOKEN_FILE", file)
	if _, err := paneDispatch(); err == nil {
		t.Error("a pane whose token file is not there has a login")
	}
	if err := os.WriteFile(file, []byte("synthetic-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	to, err := paneDispatch()
	if err != nil {
		t.Fatal(err)
	}
	if answer, err := to.SubmitRunReportBody(t.Context(), "LEG-7", "a1", "r1", []byte("{}")); err != nil || answer.Status != http.StatusConflict {
		t.Fatalf("Dispatch answered %+v (%v)", answer, err)
	}
	if login != "Bearer synthetic-token" {
		t.Errorf("the report came with the login %q, want the token of the pane's file", login)
	}
}

func TestTheLaunchersCommandLineForItsWorkspaceReadIsOneWorkspaceReadReads(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"legion", "launcher", "--help"}, &stdout, &stderr); code != 0 || strings.Contains(stdout.String()+stderr.String(), launcher.WorkspaceReadSubcommand) {
		t.Fatalf("launcher --help: exit %d, stdout %q, stderr %q; want its usage without the hidden %s", code, stdout.String(), stderr.String(), launcher.WorkspaceReadSubcommand)
	}
	cover := launcher.RoleCover{
		RolesDir: "/var/run/legion/roles", Home: "/home/legion",
		HomeMounts: "/var/run/legion/home", FixedRoot: "/var/run/legion", TempDir: "/legion/.role-tmp", HomeLayers: "/legion/.role-homes/pod-1",
	}
	mergedHeads := []string{strings.Repeat("a", 40), strings.Repeat("b", 40)}
	for _, mode := range []struct {
		name    string
		microVM bool
		refusal string
	}{
		{"a gVisor pod", false, "workspace-read: not the init of a PID namespace of its own"},
		{"a microVM pod", true, "workspace-read: runs only under the launcher"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			argv, err := launcher.WorkspaceReadArgv(cover, mode.microVM, "/legion/workspaces/acme/widgets/acme-4", "ACME-4", 2*time.Minute, mergedHeads)
			if err != nil {
				t.Fatal(err)
			}
			if len(argv) < 3 || argv[1] != "launcher" || argv[2] != launcher.WorkspaceReadSubcommand {
				t.Fatalf("the launcher runs its workspace read as %q, want this binary's launcher %s", argv, launcher.WorkspaceReadSubcommand)
			}
			for _, head := range mergedHeads {
				if !slices.Contains(argv, head) {
					t.Fatalf("the launcher runs its workspace read as %q, which names no merged head %s", argv, head)
				}
			}
			for _, tc := range []struct {
				name, says string
				args       []string
			}{
				{"the launcher's own command line", mode.refusal, argv[3:]},
				{"a relative workspace", `workspace-read: the workspace "acme-4" is no absolute path`,
					append(slices.Clone(argv[3:len(argv)-4]), "--workspace", "acme-4", "--budget-ms", "1000")},
				{"no budget", "workspace-read: the budget 0s is no budget",
					append(slices.Clone(argv[3:len(argv)-4]), "--workspace", "/legion/workspaces/acme/widgets/acme-4")},
				{"a merged head that is no commit id", `workspace-read: the merged head "main" is not a commit id`,
					append(slices.Clone(argv[3:]), "--"+launcher.MergedHeadFlag, "main")},
			} {
				var stdout, stderr bytes.Buffer
				code := run(context.Background(), append([]string{"legion", "launcher", launcher.WorkspaceReadSubcommand}, tc.args...), &stdout, &stderr)
				if code != 1 || !strings.Contains(stderr.String(), tc.says) || stdout.Len() != 0 {
					t.Errorf("%s (%q): exit %d, stdout %q, stderr %q; want exit 1, %q and no answer", tc.name, tc.args, code, stdout.String(), stderr.String(), tc.says)
				}
			}
		})
	}
}

func TestTheLaunchersCommandLineForItsPackIsOnePackRefsReads(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"legion", "launcher", "--help"}, &stdout, &stderr); code != 0 || strings.Contains(stdout.String()+stderr.String(), launcher.PackRefsSubcommand) {
		t.Fatalf("launcher --help: exit %d, stdout %q, stderr %q; want its usage without the hidden %s", code, stdout.String(), stderr.String(), launcher.PackRefsSubcommand)
	}
	pack := launcher.PackRefsConfig{
		RoleCover: launcher.RoleCover{
			RolesDir: "/var/run/legion/roles", Home: "/home/legion",
			HomeMounts: "/var/run/legion/home", FixedRoot: "/var/run/legion", TempDir: "/legion/.role-tmp", HomeLayers: "/legion/.role-homes/pod-1",
		},
		ReviewsDir: "/legion/reviews",
		Clone:      "/legion/repos/github.com/acme/widgets", StatusFD: 3,
		Argv: []string{"git", "--git-dir=/legion/repos/github.com/acme/widgets/.git", "--no-pager", "pack-refs", "--include", "refs/jj/*"},
	}
	relativeReviews, relativeClone, noStatus, noGit, microVM := pack, pack, pack, pack, pack
	relativeReviews.ReviewsDir, relativeClone.Clone, noStatus.StatusFD, noGit.Argv, microVM.MicroVM = "reviews", "widgets", 0, nil, true
	for _, tc := range []struct {
		name, says string
		cfg        launcher.PackRefsConfig
	}{
		{"the launcher's own command line", "pack-refs: not the init of a PID namespace of its own", pack},
		{"a microVM pod's command line", "pack-refs: runs only under the launcher", microVM},
		{"a relative reviews directory", `pack-refs: the reviews directory "reviews" is no absolute path`, relativeReviews},
		{"a relative clone", `pack-refs: the clone "widgets" is no absolute path`, relativeClone},
		{"no status descriptor", "pack-refs: status descriptor 0 is not one the launcher passes", noStatus},
		{"no git argv", "usage: legion launcher pack-refs", noGit},
	} {
		argv, err := launcher.PackRefsArgv(tc.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(argv) < 3 || argv[1] != "launcher" || argv[2] != launcher.PackRefsSubcommand {
			t.Fatalf("the launcher runs its pack's init as %q, want this binary's launcher %s", argv, launcher.PackRefsSubcommand)
		}
		stdout.Reset()
		stderr.Reset()
		code := run(context.Background(), append([]string{"legion", "launcher", launcher.PackRefsSubcommand}, argv[3:]...), &stdout, &stderr)
		if code != launcher.PackRefsSetupFailedExit || !strings.Contains(stderr.String(), tc.says) || stdout.Len() != 0 {
			t.Errorf("%s (%q): exit %d, stdout %q, stderr %q; want exit %d, %q and nothing on stdout", tc.name, argv[3:], code, stdout.String(), stderr.String(), launcher.PackRefsSetupFailedExit, tc.says)
		}
	}
}

func TestTheLaunchersCommandLineForItsWatchmanIsOneWatchmanReads(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"legion", "launcher", "--help"}, &stdout, &stderr); code != 0 || strings.Contains(stdout.String()+stderr.String(), " "+launcher.WatchmanSubcommand+" ") {
		t.Fatalf("launcher --help: exit %d, stdout %q, stderr %q; want its usage without the hidden %s", code, stdout.String(), stderr.String(), launcher.WatchmanSubcommand)
	}
	watchman := launcher.WatchmanConfig{
		RoleCover: launcher.RoleCover{
			RolesDir: "/var/run/legion/roles", Home: "/home/legion",
			HomeMounts: "/var/run/legion/home", FixedRoot: "/var/run/legion", TempDir: "/legion/.role-tmp", HomeLayers: "/legion/.role-homes/pod-1",
		},
		Workspace: "/legion/workspaces/acme/widgets/legion-208", StateDir: launcher.WatchmanDir,
	}
	relativeWorkspace, relativeState, microVM := watchman, watchman, watchman
	relativeWorkspace.Workspace, relativeState.StateDir, microVM.MicroVM = "legion-208", "watchman", true
	for _, tc := range []struct {
		name, says string
		cfg        launcher.WatchmanConfig
	}{
		{"the launcher's own command line", "watchman: not the init of a PID namespace of its own", watchman},
		{"a microVM pod's command line", "watchman: runs only under the launcher", microVM},
		{"a relative workspace", `watchman: the workspace "legion-208" is no absolute path`, relativeWorkspace},
		{"a relative state directory", `watchman: the state directory "watchman" is no absolute path`, relativeState},
	} {
		argv, err := launcher.WatchmanArgv(tc.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(argv) < 3 || argv[1] != "launcher" || argv[2] != launcher.WatchmanSubcommand {
			t.Fatalf("the launcher runs its watchman's init as %q, want this binary's launcher %s", argv, launcher.WatchmanSubcommand)
		}
		stdout.Reset()
		stderr.Reset()
		code := run(context.Background(), append([]string{"legion", "launcher", launcher.WatchmanSubcommand}, argv[3:]...), &stdout, &stderr)
		if code != launcher.WatchmanSetupFailedExit || !strings.Contains(stderr.String(), tc.says) || stdout.Len() != 0 {
			t.Errorf("%s (%q): exit %d, stdout %q, stderr %q; want exit %d, %q and nothing on stdout", tc.name, argv[3:], code, stdout.String(), stderr.String(), launcher.WatchmanSetupFailedExit, tc.says)
		}
	}
	argv, err := launcher.WatchmanArgv(watchman)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, says string
		args       []string
	}{
		{"a word after the flags", `legion launcher watchman: unexpected argument "stray"`, append(slices.Clone(argv[3:]), "stray")},
		{"no state directory", `watchman: the state directory "" is no absolute path`, slices.DeleteFunc(slices.Clone(argv[3:]), func(arg string) bool { return arg == "--state-dir" || arg == launcher.WatchmanDir })},
	} {
		stdout.Reset()
		stderr.Reset()
		code := run(context.Background(), append([]string{"legion", "launcher", launcher.WatchmanSubcommand}, tc.args...), &stdout, &stderr)
		if code != launcher.WatchmanSetupFailedExit || !strings.Contains(stderr.String(), tc.says) || stdout.Len() != 0 {
			t.Errorf("%s (%q): exit %d, stdout %q, stderr %q; want exit %d, %q and nothing on stdout", tc.name, tc.args, code, stdout.String(), stderr.String(), launcher.WatchmanSetupFailedExit, tc.says)
		}
	}
}

func TestTheLauncherCommandWritesNoURLCredentials(t *testing.T) {
	const farSide = "moved to https://legion-reader@d.example/launch?token=planted-query-token-4"
	connect := notADaemon(t, farSide)
	token := filepath.Join(t.TempDir(), "LAUNCHER_TOKEN")
	if err := os.WriteFile(token, []byte("token"), 0o400); err != nil {
		t.Fatal(err)
	}
	rolesDir := t.TempDir()
	for _, name := range []string{"launcher", "private"} {
		if err := os.MkdirAll(filepath.Join(rolesDir, "tester", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(rolesDir, "tester", "launcher", "LAUNCHER_TOKEN"), []byte("token-tester\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	const dsnLine = "the test database at postgresql://legion-reader@127.0.0.1:5433/legion_test?token=planted-query-token-5 does not answer"
	bin := t.TempDir()
	script := "#!/bin/sh\necho '" + dsnLine + "'\nexit 1\n"
	if err := execfile.Write(filepath.Join(bin, "legion-testpg"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	const notAFrame = `hello acknowledgement: shimwire: line is not a JSON object: "` + farSide + `"`
	const tokenFile = "https://legion-reader@d.example/token?token=planted-query-token-6"
	for _, tc := range []struct {
		name           string
		args           []string
		until          string
		code           int
		shown, planted []string
	}{
		{
			name:    "the controller pod's container",
			args:    []string{"--connect", connect, "--token-file", token, "--role", "controller", "--private-dir", t.TempDir()},
			until:   "launcher: daemon connection:",
			shown:   []string{redact.URLCredentials("launcher: daemon connection: " + notAFrame)},
			planted: []string{"planted-query-token-4"},
		},
		{
			name:  "an issue pod's container",
			args:  []string{"--connect", connect, "--roles-dir", rolesDir, "--role", "tester", "--test-postgres"},
			until: "tester: launcher: daemon connection:",
			shown: []string{
				redact.URLCredentials("tester: launcher: daemon connection: " + notAFrame),
				redact.URLCredentials("legion-testpg: " + dsnLine),
			},
			planted: []string{"planted-query-token-4", "planted-query-token-5"},
		},
		{
			name:    "a token file it cannot read",
			args:    []string{"--connect", connect, "--token-file", tokenFile, "--role", "controller", "--private-dir", t.TempDir()},
			code:    1,
			shown:   []string{redact.URLCredentials("launcher: token file " + tokenFile + ": open " + tokenFile + ": no such file")},
			planted: []string{"planted-query-token-6"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var stdout, stderr syncBuffer
			exited := make(chan int, 1)
			go func() {
				exited <- run(ctx, append([]string{"legion", "launcher", "--sandbox", "s", "--pod-uid", "p", "--stop-grace", "2s"}, tc.args...), &stdout, &stderr)
			}()
			if tc.until != "" {
				if !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool { return strings.Contains(stderr.String(), tc.until) }) {
					t.Fatalf("the launcher logged %q, want %q", stderr.String(), tc.until)
				}
				cancel()
			}
			code := testwait.Receive(t, "the launcher's exit", exited)
			logged := stdout.String() + stderr.String()
			if code != tc.code {
				t.Fatalf("exit %d, want %d; the launcher wrote %q", code, tc.code, logged)
			}
			for _, want := range tc.shown {
				if !strings.Contains(logged, want) {
					t.Errorf("the launcher wrote %q, want %q", logged, want)
				}
			}
			for _, credential := range append([]string{"legion-reader"}, tc.planted...) {
				if strings.Contains(logged, credential) {
					t.Errorf("the launcher wrote %q, which holds %q", logged, credential)
				}
			}
		})
	}
}

//nolint:paralleltest // it runs `legion launcher` in this process, which points the process's standard logger at the test's own stderr (podLogs).
func TestTheLauncherCommandWritesNoPartOfAUserinfoCutBeforeItsAt(t *testing.T) {
	const user, pass = "legion-reader", "demopass-not-a-secret-48c1-48c1-48c1-48c1-48c1-48c1"
	connect := notADaemon(t, strings.Replace("moved to https://d.example/launch", "://", "://"+user+":"+pass+"@", 1))
	token := filepath.Join(t.TempDir(), "LAUNCHER_TOKEN")
	if err := os.WriteFile(token, []byte("token"), 0o400); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr syncBuffer
	exited := make(chan int, 1)
	go func() {
		exited <- run(ctx, []string{"legion", "launcher", "--sandbox", "s", "--pod-uid", "p", "--stop-grace", "2s",
			"--connect", connect, "--token-file", token, "--role", "controller", "--private-dir", t.TempDir()}, &stdout, &stderr)
	}()
	if !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool {
		return strings.Contains(stderr.String(), "launcher: daemon connection:")
	}) {
		t.Fatalf("the launcher logged %q, want its failed daemon connection", stderr.String())
	}
	cancel()
	testwait.Receive(t, "the launcher's exit", exited)
	logged := stdout.String() + stderr.String()
	for _, credential := range []string{user, pass[:12]} {
		if strings.Contains(logged, credential) {
			t.Errorf("the launcher wrote %q, which holds %q", logged, credential)
		}
	}
}

func refusalContext(t *testing.T) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), testwait.Remaining(t))
}

func notADaemon(t *testing.T, answer string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if _, err := bufio.NewReader(conn).ReadBytes('\n'); err == nil {
					_, _ = conn.Write([]byte(answer + "\n"))
				}
			}()
		}
	}()
	return "tcp://" + listener.Addr().String()
}
