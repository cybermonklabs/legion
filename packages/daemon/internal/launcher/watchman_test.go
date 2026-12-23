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
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// watchmanHelperEnv carries TestWatchmanHelper's plan, and marks the helper child TestMain runs with
// no guard of its own (helperChildVariables, main_test.go).
const watchmanHelperEnv = "LEGION_LAUNCHER_WATCHMAN"

func init() {
	helperChildVariables = append(helperChildVariables, watchmanHelperEnv)
}

// watchmanHelperPlan is what the init of a case's watchman is given on the command line in a pod
// (WatchmanConfig), and the root the image's own paths are taken from, which the child must be told
// since it is a process of its own.
type watchmanHelperPlan struct {
	Config     WatchmanConfig `json:"config"`
	SystemRoot string         `json:"systemRoot"`
}

// useWatchmanHelper has every watchman the launcher serves in a case start its init as the pod
// starts it, in namespaces of its own, with the test binary re-entered as TestWatchmanHelper since a
// test binary is not `legion`, until the case's end. It answers the TMPDIR each init is given, a
// scratch directory outside /tmp that the init's namespace leaves as it is, so a case can see what
// an init leaves there.
func useWatchmanHelper(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmp := namespaceScratch(t, "")
	root := roleSystemRoot
	previous := watchmanLaunch
	watchmanLaunch = func(cfg WatchmanConfig) ([]string, []string, error) {
		body, err := json.Marshal(watchmanHelperPlan{Config: cfg, SystemRoot: root})
		if err != nil {
			return nil, nil, err
		}
		return append([]string{self}, reentry(t, "TestWatchmanHelper")...), []string{watchmanHelperEnv + "=" + string(body), "TMPDIR=" + tmp}, nil
	}
	t.Cleanup(func() { watchmanLaunch = previous })
	return tmp
}

// watchmanDefaultStateRoot is the directory under which watchman makes its state directory when it
// is told no statefile: the release's build names /usr/local/var/run/watchman.
const watchmanDefaultStateRoot = "/usr/local/var/run"

// TestWatchmanHelper is the init of the pod's watchman, as `legion launcher watchman` runs it: the
// launcher clones it into namespaces of its own, and it reads what it would have been given on the
// command line from its environment. It exits rather than returning, so nothing of the test
// framework is written on the output the launcher copies into its log.
//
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
	roleSystemRoot = plan.SystemRoot
	// The image's runtime user cannot write watchman's default state directory, which a machine
	// whose directory anyone can write would hide from the case: here it is a read-only filesystem,
	// in this init's own mount namespace. A machine without the directory cannot make it either.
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

// requireWatchman answers the watchman a case starts, the one on PATH, as the pod's launcher finds
// it; a machine without one skips the case, and CI, whose test target is given the pinned watchman
// (the `watchman` tool of bazel/tools), fails it.
func requireWatchman(t *testing.T) string {
	t.Helper()
	program, err := exec.LookPath("watchman")
	if err != nil {
		skipOutsideCI(t, "no watchman on PATH: %v", err)
	}
	return program
}

// watchmanClock is the watchman clock the working copy's tree state holds, "" for none: jj keeps the
// clock of the watchman query its last snapshot made there, and a snapshot made without watchman
// keeps none.
func watchmanClock(t *testing.T, ws string) string {
	t.Helper()
	state, err := os.ReadFile(filepath.Join(ws, ".jj", "working_copy", "tree_state"))
	if err != nil {
		t.Fatal(err)
	}
	return watchmanClockForm.FindString(string(state))
}

// The pod's watchman, which the launcher serves for the pod's life: it watches the issue's
// workspace, waits for its crawl and makes the first snapshot through it, so the workspace's tree
// state holds watchman's clock before any role's first jj command; a role's jj told its socket then
// reads an edit through it, and one told a socket nothing serves reads the same edit by walking the
// tree, as it does with no watchman. watchman runs where every directory a role's namespace covers
// is empty, so a trigger any client of the socket registers, which watchman runs as itself, reads
// no role's files. A watchman that ends is started again, and the launcher's end ends it.
//
//nolint:paralleltest // it writes the package variables watchmanLaunch, containerInit, the role layout and watchmanRestartDelay.
func TestThePodsWatchmanPrimesTheWorkspaceAndRunsWhereNoRolesFilesAre(t *testing.T) {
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
	// Under the fixed root, as WatchmanDir is in a pod, beside the directories a role's namespace
	// covers there: a cover over the whole fixed root would leave watchman's socket on an empty
	// filesystem no role reaches.
	stateDir := filepath.Join(fixed, "watchman")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	useRoleLayout(t, home, homeMounts, fixed)
	f := newReadFixture(t, root, gitHome)
	if clock := watchmanClock(t, f.ws); clock != "" {
		t.Fatalf("control: the fixture's tree state holds the watchman clock %s before any watchman ran", clock)
	}
	if entries, err := os.ReadDir(rolesDir); err != nil || len(entries) == 0 {
		t.Fatalf("control: the roles directory reads %v (%v) from the test, want the implementer's directory", entries, err)
	}
	previousDelay := watchmanRestartDelay
	// Long enough that the test reads the pod between a watchman's end and the next one's start.
	watchmanRestartDelay = 3 * time.Second
	t.Cleanup(func() { watchmanRestartDelay = previousDelay })
	useContainerInit(t, true)

	actorCtx, stopActor := context.WithCancel(context.Background())
	defer stopActor()
	actorLog := &lockedBuffer{}
	actorSocket, actorDone := serveWatchman(actorCtx,
		Config{Actor: true, RolesDir: rolesDir, Workspace: f.ws, WatchmanDir: stateDir},
		&roleLog{stdout: actorLog, stderr: actorLog}, &pidGuard{})
	if actorSocket != "" || !strings.Contains(actorLog.String(), "watchman not yet available in actor mode") {
		t.Fatalf("actor watchman served a socket or omitted its refusal: socket=%q log=%q", actorSocket, actorLog.String())
	}
	awaitClosed(t, actorDone, "actor watchman not to start")

	log := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	sock, done := serveWatchman(ctx, Config{RolesDir: rolesDir, Workspace: f.ws, WatchmanDir: stateDir}, &roleLog{stdout: log, stderr: log}, &pidGuard{})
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
	// primed waits for the times-th watchman to serve and to have made its first snapshot, with the
	// line that says jj kept this watchman's clock.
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
	// The socket is made once the crawl has ended and before the first snapshot, so a role's jj that
	// comes during the snapshot waits on its lock and reads its clock rather than walking the tree.
	lines := log.String()
	crawled, serving, snapshot := strings.Index(lines, "launcher: watchman: the crawl of "+f.ws+" has ended"), strings.Index(lines, "launcher: watchman: serving at "+sock), strings.Index(lines, snapshotKept)
	if crawled < 0 || !(crawled < serving && serving < snapshot) || !strings.Contains(lines, "launcher: watchman: watching "+f.ws+"; watch-project") {
		t.Errorf("the log does not watch, end the crawl, serve and then make the first snapshot, in that order:\n%s", lines)
	}
	if clock := watchmanClock(t, f.ws); clock == "" {
		t.Fatalf("the first snapshot left no watchman clock in the workspace's tree state; the log:\n%s", log.String())
	}

	// watchman puts the cookie files of its syncs in the workspace's .jj, which jj never snapshots,
	// and not at the workspace's root, where a jj that walks the tree while a sync runs would take
	// one for a new file.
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

	// A role's jj: told the socket, it reads a planted edit through watchman, whose clock it keeps.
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
	// The fallback: a socket nothing serves, as a pod whose watchman is down or missing has. jj reads
	// the edit by walking the tree, exits 0 and keeps no clock; the next jj told the live socket keeps
	// one again.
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

	// A trigger a client registers runs as watchman runs: where the roles directory, with every
	// role's launcher token, is an empty filesystem. The trigger lists it and, as the control, the
	// workspace, which watchman reaches, each with ls's exit, so a listing that failed reads apart
	// from an empty one.
	saw := filepath.Join(f.ws, ".jj", "trigger-saw")
	probe := `r=$(ls -A "$1" 2>&1); re=$?; w=$(ls -A "$2" 2>&1); we=$?; ` +
		`printf 'roles=%s exit=%s\nworkspace=%s exit=%s\n' "$(printf %s "$r" | tr '\n' ,)" "$re" "$(printf %s "$w" | tr '\n' ,)" "$we" >"$3.part" && mv "$3.part" "$3"`
	trigger, err := json.Marshal([]any{"trigger", f.ws, map[string]any{
		"name": "probe", "expression": []any{"name", "probe-me"}, "append_files": false,
		"command": []string{"/bin/sh", "-c", probe, "sh", rolesDir, f.ws, saw},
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
	roles, workspaceListing, _ := strings.Cut(strings.TrimSpace(string(listed)), "\n")
	if !strings.HasPrefix(workspaceListing, "workspace=") || !strings.Contains(workspaceListing, "base.txt") || !strings.HasSuffix(workspaceListing, " exit=0") {
		t.Fatalf("control: the trigger's listing of the workspace reads %q, want base.txt and exit 0", workspaceListing)
	}
	if roles != "roles= exit=0" {
		t.Errorf("a trigger watchman ran listed the roles directory as %q, want it listed empty: a client of the socket reaches every role's files", roles)
	}

	// A watchman that ends is started again: the launcher logs its end and the new one primes the
	// workspace once more. Any client of the socket can end it, a role among them. Until the next
	// one serves there is no socket, and an edit planted meanwhile is read by a role's jj walking the
	// tree, then by the next watchman's jj.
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
	// Each of the two inits made a home of its own under its TMPDIR, and removed it as it ended.
	if left, err := filepath.Glob(filepath.Join(tmp, "legion-workspace-read-*")); err != nil || len(left) != 0 {
		t.Errorf("the pod's watchman's inits left their homes %v (%v) in their TMPDIR", left, err)
	}
}

// A launcher that is not its container's first process, or whose working directory is no issue
// workspace, serves no watchman: it says why in one line and tells its generations no socket.
//
//nolint:paralleltest // it writes the package variable containerInit.
func TestALauncherServesNoWatchmanWhereThePodHasNoIssueWorkspace(t *testing.T) {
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
			sock, done := serveWatchman(context.Background(), Config{RolesDir: t.TempDir(), Workspace: tc.workspace, WatchmanDir: t.TempDir()}, &roleLog{stdout: log, stderr: log}, &pidGuard{})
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

// A virtual-mode pod's launcher serves no watchman: its workspace is under the virtual root, and a
// virtual workspace's working copy runs no file monitor. The workspace here is a real checkout of
// the layout that sits under the test's virtual root, so a launcher with no such check reads it as
// an issue workspace and goes on to watchman: only the check gives the virtual reason.
func TestALauncherServesNoWatchmanForAVirtualWorkspace(t *testing.T) {
	// Not parallel: it writes the package variables containerInit, virtualRoot and virtualStateDir.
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
	// With no watchman on PATH, a launcher with no virtual check stops at "the image has no
	// watchman" rather than starting one, so the test still fails there and starts nothing.
	t.Setenv("PATH", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	log := &lockedBuffer{}
	sock, done := serveWatchman(ctx, Config{RolesDir: t.TempDir(), Workspace: f.ws, WatchmanDir: t.TempDir()}, &roleLog{stdout: log, stderr: log}, &pidGuard{})
	select {
	case <-done:
	default:
		t.Fatalf("a launcher that serves no watchman left its loop running")
	}
	if want := "launcher: watchman: off reason=the workspace " + strconv.Quote(f.ws) + " is a virtual workspace"; sock != "" || !strings.Contains(log.String(), want) {
		t.Errorf("serveWatchman = %q, log %q; want no socket and a line holding %q", sock, log.String(), want)
	}
}

// A launcher's generation is told about the pod's watchman by the launcher alone: one that serves
// none (here, a single-role launcher, the form that never serves one) takes out the WATCHMAN_SOCK
// its start command carried, so no role's jj is pointed at a watchman nothing in its pod runs.
func TestAGenerationOfALauncherServingNoWatchmanIsToldNoSocket(t *testing.T) {
	t.Parallel()
	g := newSessionRig(t, Config{})
	carried := []string{WatchmanSockVariable + "=/var/run/legion/watchman/sock"}
	if got := g.told(1, "${"+WatchmanSockVariable+"-unset}", carried, ""); got != "unset" {
		t.Errorf("a generation of a launcher serving no watchman ran with %s=%q, want no such variable", WatchmanSockVariable, got)
	}
}
