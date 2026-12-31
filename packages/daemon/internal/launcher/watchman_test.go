//go:build linux

package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const watchmanHelperEnv = "LEGION_LAUNCHER_WATCHMAN"

func init() {
	helperChildVariables = append(helperChildVariables, watchmanHelperEnv)
}

type readFixture struct {
	root, clone, ws string
	run             fixturegit.Runner
}

func newReadFixture(t *testing.T, root, home string) readFixture {
	t.Helper()
	run := fixturegit.Isolated(t, home)
	clone, ws := layIssueDisk(t, run, root)
	return readFixture{root: root, clone: clone, ws: ws, run: run}
}

type watchmanHelperPlan struct {
	Config     WatchmanConfig `json:"config"`
	SystemRoot string         `json:"systemRoot"`
}

func useWatchmanHelper(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmp := namespaceScratch(t, "")
	launch := func(cfg WatchmanConfig) ([]string, []string, error) {
		body, err := json.Marshal(watchmanHelperPlan{Config: cfg, SystemRoot: cfg.systemRoot})
		if err != nil {
			return nil, nil, err
		}
		return append([]string{self}, reentry(t, "TestWatchmanHelper")...), []string{watchmanHelperEnv + "=" + string(body), "TMPDIR=" + tmp}, nil
	}
	withLauncher(t, func(cfg *Config) { cfg.watchmanLaunch = launch })
	return tmp
}

const watchmanDefaultStateRoot = "/usr/local/var/run"
const watchmanFixtureGateway = "/var/run/operator/token"

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestWatchmanHelper(t *testing.T) {
	body := os.Getenv(watchmanHelperEnv)
	if body == "" {
		return
	}
	var plan watchmanHelperPlan
	if err := json.Unmarshal([]byte(body), &plan); err != nil {
		fmt.Fprintln(os.Stderr, "watchman: what this init was given:", err)
		os.Exit(WatchmanSetupFailedExit)
	}
	plan.Config.systemRoot = plan.SystemRoot
	if err := requireLaunched("watchman fixture", plan.Config.MicroVM); err != nil {
		t.Fatal("the synthetic projection requires the real launcher child")
	}
	if err := requireLauncherNamespace("watchman fixture"); err != nil {
		t.Fatal("the synthetic projection requires the launcher's user namespace")
	}
	prepareWatchmanFixtureGateway(t)
	if _, err := os.Stat(watchmanDefaultStateRoot); err == nil {
		if err := syscall.Mount("tmpfs", watchmanDefaultStateRoot, "tmpfs", syscall.MS_RDONLY|syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "size=4k"); err != nil {
			fmt.Fprintln(os.Stderr, "watchman: cover watchman's default state directory:", err)
			os.Exit(WatchmanSetupFailedExit)
		}
	}
	plan.Config.Stdout, plan.Config.Stderr = os.Stdout, os.Stderr
	if err := Watchman(plan.Config); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(WatchmanSetupFailedExit)
	}
	exitHelper(t)
}

func prepareWatchmanFixtureGateway(t *testing.T) {
	t.Helper()
	if err := privateMounts(); err != nil {
		t.Fatal("could not isolate the Watchman fixture's mounts")
	}
	if run, err := filepath.EvalSymlinks("/var/run"); err != nil || run != "/run" {
		t.Fatal("the fixture expects /var/run to resolve to /run")
	}
	if err := mountTmpfs("/run", "size=4m,mode=0755"); err != nil {
		t.Fatal("could not mount the Watchman fixture's own /run")
	}
	dir := filepath.Dir(watchmanFixtureGateway)
	version := filepath.Join(dir, "..fixture")
	if err := os.MkdirAll(version, 0o755); err != nil {
		t.Fatal("could not create the synthetic projection")
	}
	if err := os.WriteFile(filepath.Join(version, "token"), nil, 0o444); err != nil {
		t.Fatal("could not create the synthetic file")
	}
	if err := os.Symlink("..fixture", filepath.Join(dir, "..data")); err != nil {
		t.Fatal("could not link the synthetic projection directory")
	}
	if err := os.Symlink("..data/token", watchmanFixtureGateway); err != nil {
		t.Fatal("could not link the synthetic file")
	}
	if err := bindReadOnly(dir, dir); err != nil {
		t.Fatal("could not make the synthetic projection read-only")
	}
	file, err := os.Open(watchmanFixtureGateway)
	if err != nil {
		t.Fatal("control: Watchman fixture cannot open the synthetic file before the cover")
	}
	_ = file.Close()
	fmt.Println("watchman: fixture projection open before cover=yes")
}

func requireWatchman(t *testing.T) string {
	t.Helper()
	program, err := exec.LookPath("watchman")
	if err != nil {
		skipOutsideCI(t, "no watchman on PATH: %v", err)
	}
	return program
}

func watchmanClock(t *testing.T, ws string) string {
	t.Helper()
	state, err := os.ReadFile(filepath.Join(ws, ".jj", "working_copy", "tree_state"))
	if err != nil {
		t.Fatal(err)
	}
	return watchmanClockForm.FindString(string(state))
}

func TestThePodsWatchmanPrimesTheWorkspaceAndRunsWhereNoRolesFilesAre(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	program := requireWatchman(t)
	tmp := useWatchmanHelper(t)
	root := namespaceScratch(t, "fixed/watchman/listener")
	rolesDir, home, homeMounts, fixed := filepath.Join(root, "roles"), filepath.Join(root, "home"), filepath.Join(root, "home-mounts"), filepath.Join(root, "fixed")
	gitHome := filepath.Join(root, "git-home")
	for _, dir := range []string{home, homeMounts, gitHome} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := layOutRoles(rolesDir, fixed, map[string]string{"implementer": ownToken("launcher-token-implementer") + "\n"}); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(fixed, "watchman")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	useRoleLayout(t, home, homeMounts, fixed, filepath.Join(root, "role-tmp"))
	f := newReadFixture(t, root, gitHome)
	if clock := watchmanClock(t, f.ws); clock != "" {
		t.Fatalf("control: the fixture's tree state holds the watchman clock %s before any watchman ran", clock)
	}
	if entries, err := os.ReadDir(rolesDir); err != nil || len(entries) == 0 {
		t.Fatalf("control: the roles directory reads %v (%v) from the test, want the implementer's directory", entries, err)
	}
	withLauncher(t, func(cfg *Config) { cfg.watchmanRestartDelay = 3 * time.Second })
	useContainerInit(t, true)

	log := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	sock, done := serveWatchman(ctx, launcherFor(t, Config{RolesDir: rolesDir, Workspace: f.ws, WatchmanDir: stateDir}), &roleLog{stdout: log, stderr: log}, &pidGuard{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(cleanupBound(t)):
			t.Errorf("the pod's watchman did not end with the launcher's context; the log:\n%s", log.String())
		}
	})
	if want := filepath.Join(stateDir, "sock"); sock != want {
		t.Fatalf("the launcher serves watchman at %q, want %q; the log:\n%s", sock, want, log.String())
	}
	const snapshotKept = "; jj in the workspace now reads only what watchman says changed"
	primed := func(times int) {
		t.Helper()
		if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
			lines := log.String()
			return strings.Count(lines, "launcher: watchman: serving at "+sock) >= times && strings.Count(lines, snapshotKept) >= times
		}) {
			t.Fatalf("the pod's watchman never served the workspace with its first snapshot made (%d); the log:\n%s", times, log.String())
		}
	}
	primed(1)
	if target, err := os.Readlink(sock); err != nil || target != "listener" {
		t.Errorf("the socket every role is told leads to %q (%v), want watchman's listener", target, err)
	}
	lines := log.String()
	if !strings.Contains(lines, "launcher: watchman: fixture projection open before cover=yes") {
		t.Fatal("control: the Watchman helper did not open the synthetic file before the cover")
	}
	crawled, serving, snapshot := strings.Index(lines, "launcher: watchman: the crawl of "+f.ws+" has ended"), strings.Index(lines, "launcher: watchman: serving at "+sock), strings.Index(lines, snapshotKept)
	if crawled < 0 || !(crawled < serving && serving < snapshot) || !strings.Contains(lines, "launcher: watchman: watching "+f.ws+"; watch-project") {
		t.Errorf("the log does not watch, end the crawl, serve and then make the first snapshot, in that order:\n%s", lines)
	}
	if clock := watchmanClock(t, f.ws); clock == "" {
		t.Fatalf("the first snapshot left no watchman clock in the workspace's tree state; the log:\n%s", log.String())
	}

	client := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), program, append(append([]string{"--no-spawn", "--no-pretty"}, watchmanPaths(root, root, sock)...), args...)...)
		cmd.Env, cmd.Dir, cmd.Stdin = fixtureenv.Isolated(gitHome), root, strings.NewReader(stdin)
		output, err := cmd.Output()
		if err != nil {
			t.Fatalf("watchman %q: %v: %s", args, err, output)
		}
		return string(output)
	}
	if status := client("", "debug-root-status", f.ws); !strings.Contains(status, filepath.Join(f.ws, ".jj", ".watchman-cookie-")) {
		t.Errorf("watchman keeps its cookies elsewhere than the workspace's .jj: %s", status)
	}

	jj := func(sockAt string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), "jj", append([]string{`--config=fsmonitor.backend="watchman"`, "--config=git.abandon-unreachable-commits=false"}, args...)...)
		cmd.Env, cmd.Dir = append(f.run.Env, WatchmanSockVariable+"="+sockAt), f.ws
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("jj %q told the socket %s: %v: %s", args, sockAt, err, output)
		}
		return string(output)
	}
	if err := os.WriteFile(filepath.Join(f.ws, "base.txt"), []byte("base\nedited through watchman\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := watchmanClock(t, f.ws)
	if got := jj(sock, "diff", "--summary"); !strings.Contains(got, "M base.txt") {
		t.Errorf("a role's jj told the socket reads %q, want the edit of base.txt", got)
	}
	if after := watchmanClock(t, f.ws); after == "" || after == before {
		t.Errorf("a role's jj told the socket left the clock %q (before %q): it walked the tree rather than asking watchman", after, before)
	}
	if err := os.WriteFile(filepath.Join(f.ws, "second.txt"), []byte("planted while no watchman answers\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := jj(filepath.Join(root, "no-such-sock"), "diff", "--summary"); !strings.Contains(got, "A second.txt") || !strings.Contains(got, "M base.txt") {
		t.Errorf("a role's jj told a socket nothing serves reads %q, want the edit of base.txt and the new second.txt", got)
	}
	if clock := watchmanClock(t, f.ws); clock != "" {
		t.Errorf("a role's jj told a socket nothing serves kept the clock %s: it did not walk the tree", clock)
	}
	jj(sock, "status")
	if clock := watchmanClock(t, f.ws); clock == "" {
		t.Errorf("a role's jj told the live socket again kept no clock")
	}

	saw := filepath.Join(f.ws, ".jj", "trigger-saw")
	probe := `r=$(ls -A "$1" 2>&1); re=$?; w=$(ls -A "$2" 2>&1); we=$?; ` +
		`gateway=no; if (: <"$4") 2>/dev/null; then gateway=yes; fi; ` +
		`printf 'roles=%s exit=%s\nworkspace=%s exit=%s\ngateway=%s\n' "$(printf %s "$r" | tr '\n' ,)" "$re" "$(printf %s "$w" | tr '\n' ,)" "$we" "$gateway" >"$3.part" && mv "$3.part" "$3"`
	trigger, err := json.Marshal([]any{"trigger", f.ws, map[string]any{
		"name": "probe", "expression": []any{"name", "probe-me"}, "append_files": false,
		"command": []string{"/bin/sh", "-c", probe, "sh", rolesDir, f.ws, saw, watchmanFixtureGateway},
	}})
	if err != nil {
		t.Fatal(err)
	}
	client(string(trigger), "-j")
	if err := os.WriteFile(filepath.Join(f.ws, "probe-me"), []byte("fires the trigger\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var listed []byte
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		listed, err = os.ReadFile(saw)
		return err == nil
	}) {
		t.Fatalf("the trigger never ran; the log:\n%s", log.String())
	}
	roles, remaining, _ := strings.Cut(strings.TrimSpace(string(listed)), "\n")
	workspaceListing, gateway, _ := strings.Cut(remaining, "\n")
	if !strings.HasPrefix(workspaceListing, "workspace=") || !strings.Contains(workspaceListing, "base.txt") || !strings.HasSuffix(workspaceListing, " exit=0") {
		t.Fatalf("control: the trigger's listing of the workspace reads %q, want base.txt and exit 0", workspaceListing)
	}
	if roles != "roles= exit=0" {
		t.Errorf("a trigger watchman ran listed the roles directory as %q, want it listed empty: a client of the socket reaches every role's files", roles)
	}

	if gateway != "gateway=no" {
		if gateway == "gateway=yes" {
			t.Error("the trusted Watchman trigger opened the synthetic gateway projection")
		} else {
			t.Error("the trusted Watchman trigger did not report a synthetic gateway open result")
		}
	}

	client("", "shutdown-server")
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		lines := log.String()
		return strings.Contains(lines, "launcher: watchman: watchman ended (exit status 0)") && strings.Contains(lines, "launcher: watchman: its init ended")
	}) {
		t.Fatalf("the log does not say how watchman ended and then that its init did:\n%s", log.String())
	}
	if _, err := os.Stat(filepath.Join(stateDir, "pid")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("watchman's pidfile, which names a pid of the init's own PID namespace, is in the directory every role reads (%v)", err)
	}
	if _, err := os.Lstat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket every role is told outlived its watchman (%v)", err)
	}
	if err := os.WriteFile(filepath.Join(f.ws, "stopped.txt"), []byte("planted while watchman is stopped\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := jj(sock, "diff", "--summary"); !strings.Contains(got, "A stopped.txt") {
		t.Errorf("a role's jj while watchman is stopped reads %q, want the new stopped.txt", got)
	}
	if err := os.WriteFile(filepath.Join(f.ws, "stopped.txt"), []byte("planted while watchman is stopped\nand edited again\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	primed(2)
	before = watchmanClock(t, f.ws)
	if err := os.WriteFile(filepath.Join(f.ws, "restarted.txt"), []byte("planted once the next watchman serves\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := jj(sock, "diff", "--summary"); !strings.Contains(got, "A stopped.txt") || !strings.Contains(got, "A restarted.txt") {
		t.Errorf("a role's jj once the next watchman serves reads %q, want stopped.txt and restarted.txt", got)
	}
	if after := watchmanClock(t, f.ws); after == "" || after == before {
		t.Errorf("a role's jj once the next watchman serves left the clock %q (before %q): it walked the tree rather than asking watchman", after, before)
	}
	if got := jj(sock, "file", "show", "stopped.txt"); !strings.Contains(got, "and edited again") {
		t.Errorf("the edit planted while watchman was stopped is not in the working copy: stopped.txt reads %q", got)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(waitBound(t)):
		t.Fatalf("the pod's watchman did not end with the launcher's context; the log:\n%s", log.String())
	}
	if left, err := filepath.Glob(filepath.Join(tmp, "legion-watchman-home-*")); err != nil || len(left) != 0 {
		t.Errorf("the pod's watchman's inits left their homes %v (%v) in their TMPDIR", left, err)
	}
}

func TestALauncherServesNoWatchmanWhereThePodHasNoIssueWorkspace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, says string
		first      bool
		workspace  string
	}{
		{"not the container's first process", "launcher: watchman: off reason=the launcher is pid", false, ""},
		{"no issue workspace", "launcher: watchman: off reason=the working directory", true, t.TempDir()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useContainerInit(t, tc.first)
			log := &lockedBuffer{}
			sock, done := serveWatchman(context.Background(), launcherFor(t, Config{RolesDir: t.TempDir(), Workspace: tc.workspace, WatchmanDir: t.TempDir()}), &roleLog{stdout: log, stderr: log}, &pidGuard{})
			select {
			case <-done:
			default:
				t.Fatalf("a launcher that serves no watchman left its loop running")
			}
			if sock != "" || !strings.Contains(log.String(), tc.says) {
				t.Errorf("serveWatchman = %q, log %q; want no socket and a line holding %q", sock, log.String(), tc.says)
			}
		})
	}
}

func TestALauncherServesNoWatchmanForAVirtualWorkspace(t *testing.T) {
	// Not parallel: it writes virtualRoot and virtualStateDir and sets PATH for the process.
	useContainerInit(t, true)
	root := namespaceScratch(t, "")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	f := newReadFixture(t, root, home)
	if _, err := workspace.WorkspaceOf(f.ws); err != nil {
		t.Fatalf("control: the fixture's checkout %s is no issue workspace (%v), so a launcher would stop before watchman without the virtual check", f.ws, err)
	}
	useVirtualPaths(t, filepath.Dir(filepath.Dir(filepath.Dir(f.ws))), filepath.Join(root, "state"))
	t.Setenv("PATH", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	log := &lockedBuffer{}
	sock, done := serveWatchman(ctx, launcherFor(t, Config{RolesDir: t.TempDir(), Workspace: f.ws, WatchmanDir: t.TempDir()}), &roleLog{stdout: log, stderr: log}, &pidGuard{})
	select {
	case <-done:
	default:
		t.Fatalf("a launcher that serves no watchman left its loop running")
	}
	if want := "launcher: watchman: off reason=the workspace " + strconv.Quote(f.ws) + " is a virtual workspace"; sock != "" || !strings.Contains(log.String(), want) {
		t.Errorf("serveWatchman = %q, log %q; want no socket and a line holding %q", sock, log.String(), want)
	}
}

func TestAGenerationOfALauncherServingNoWatchmanIsToldNoSocket(t *testing.T) {
	t.Parallel()
	g := newSessionRig(t, Config{})
	carried := []string{WatchmanSockVariable + "=/var/run/legion/watchman/sock"}
	if got := g.told(1, "${"+WatchmanSockVariable+"-unset}", carried, ""); got != "unset" {
		t.Errorf("a generation of a launcher serving no watchman ran with %s=%q, want no such variable", WatchmanSockVariable, got)
	}
}
