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
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const leakCheckPin = "leak-check-v15"

func pinLeakCheck(t *testing.T, tag string) {
	t.Helper()
	t.Setenv(leakguard.TagVariable, tag)
	for _, name := range []string{"LEGION_GH_OWNERS_DIR", "GH_CONFIG_DIR", "GH_TOKEN", "GITHUB_TOKEN"} {
		if value, ok := os.LookupEnv(name); ok {
			t.Fatalf("the test process carries %s=%q, through which an install could read GitHub", name, value)
		}
	}
}

func packedLeakCheck(t *testing.T, launcher string) []byte {
	t.Helper()
	fixture := make([]byte, shimwire.LauncherSlicePayloadBytes+4096)
	_, _ = rand.NewChaCha8([32]byte{}).Read(fixture)
	raw := leakguardtest.GitHubTarball(t, map[string]leakguardtest.Member{
		leakguardtest.CheckName:    {Body: "#!/bin/sh\n" + launcher, Mode: 0o755},
		leakguardtest.ProgramName:  {Body: leakguardtest.Program, Mode: 0o644},
		leakguardtest.ReadmeName:   {Body: leakguardtest.Readme, Mode: 0o644},
		leakguardtest.MustPassName: {Body: leakguardtest.MustPass, Mode: 0o644},
		"fixtures/must-pass.bin":   {Body: string(fixture), Mode: 0o644},
	})
	body, _, err := leakguard.PackTarballManifest(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("pack the test's tarball: %v", err)
	}
	if files := packedFiles(t, body); files != 5 {
		t.Fatalf("the pack holds %d files, want the check's 5", files)
	}
	return body
}

func packedFiles(t *testing.T, body []byte) int {
	t.Helper()
	zipped, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("the packed body is no gzip stream: %v", err)
	}
	archive := tar.NewReader(zipped)
	files := 0
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatalf("read the packed body: %v", err)
		}
		if header.Typeflag == tar.TypeReg {
			files++
		}
	}
}

func slicedLeakCheck(t *testing.T, tag string, body []byte) []shimwire.LauncherLeakCheck {
	t.Helper()
	frames, err := shimwire.SplitLeakCheck(tag, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) < 2 {
		t.Fatalf("the check sliced into %d frames; the test needs several", len(frames))
	}
	return frames
}

func servedLeakCheck(t *testing.T, tag, runs string) []shimwire.LauncherLeakCheck {
	t.Helper()
	return slicedLeakCheck(t, tag, packedLeakCheck(t, leakguardtest.AnswersHelp(runs)))
}

func pushLeakCheck(t *testing.T, conn *roleConn, frames []shimwire.LauncherLeakCheck) []shimwire.LauncherLeakCheckResult {
	t.Helper()
	results := make([]shimwire.LauncherLeakCheckResult, 0, len(frames))
	for _, frame := range frames {
		got, ok := conn.answer(frame).(shimwire.LauncherLeakCheckResult)
		if !ok {
			t.Fatalf("slice %d was answered %#v, want a launcher_leak_check_result", frame.Index, got)
		}
		if got.ID != frame.ID || got.Index != frame.Index {
			t.Fatalf("slice %d of %s was answered for slice %d of %s", frame.Index, frame.ID, got.Index, got.ID)
		}
		if err := got.Validate(); err != nil {
			t.Fatalf("slice %d was answered %#v, which the daemon refuses: %v", frame.Index, got, err)
		}
		results = append(results, got)
	}
	return results
}

func requireInstalled(t *testing.T, results []shimwire.LauncherLeakCheckResult, log string) {
	t.Helper()
	for index, got := range results {
		if want := index == len(results)-1; !got.OK || got.Installed != want || got.Error != "" {
			t.Fatalf("slice %d of %d was answered %#v, want OK and installed=%v; the launcher's log:\n%s",
				index, len(results), got, want, log)
		}
	}
}

func requireRefused(t *testing.T, got shimwire.LauncherLeakCheckResult) string {
	t.Helper()
	if got.OK || got.Installed || !strings.HasPrefix(got.Error, leakguard.RefusalPrefix) || strings.Contains(got.Error, "\n") {
		t.Fatalf("the launcher answered %#v, want a refusal whose cause is one line beginning %q", got, leakguard.RefusalPrefix)
	}
	return got.Error
}

func helpRuns(t *testing.T, runs string) int {
	t.Helper()
	body, err := os.ReadFile(runs)
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(body), "\n")
}

func installedLine(dir string, frames []shimwire.LauncherLeakCheck) string {
	return fmt.Sprintf("launcher: installed the shared public leak check %s at %s, served by the daemon (sha256 %s)",
		frames[0].Tag, dir, frames[0].SHA256[:12])
}

func installLines(log string) []string {
	var lines []string
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "launcher: installed the shared public leak check") {
			lines = append(lines, line)
		}
	}
	return lines
}

func requireInstalledAt(t *testing.T, dir, pin string) {
	t.Helper()
	recorded, err := os.ReadFile(filepath.Join(dir, ".installed-tag"))
	if err != nil || string(recorded) != pin+"\n" {
		t.Fatalf("the install's .installed-tag holds %q (%v), want %q", recorded, err, pin+"\n")
	}
	digest, err := leakguard.Manifest(func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) })
	if err != nil {
		t.Fatalf("the install at %s holds no whole manifest: %v", dir, err)
	}
	check, err := leakguard.Installed([]string{leakguard.TagVariable + "=" + pin, leakguard.CheckerVar + "=" + digest}, dir)
	if err != nil || check != filepath.Join(dir, leakguardtest.CheckName) {
		t.Fatalf("a role's shim reads the install as %q, %v; want the check at %s", check, err, dir)
	}
}

func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	entries := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		value := info.Mode().String()
		if info.Mode().IsRegular() {
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			value += " " + string(body)
		}
		entries[rel] = value
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return entries
}

// A role's guard under the deployment's digest runs its private copy of the shared check under
// leakguard.PrivateCopyBase, which that package spells itself, since this one imports it: the
// role's own private directory as role-init binds it back inside the role's namespaces alone, and
// as the controller's pod mounts its one role's. A layout that moved the directory would leave the
// guard copying under a root-owned mount point no role can write, or into /tmp.
func TestTheGuardsPrivateCopyIsMadeInTheRolesOwnPrivateDirectory(t *testing.T) {
	t.Parallel()
	if want := FixedRoot + "/" + RolePrivateDir; leakguard.PrivateCopyBase != want {
		t.Fatalf("leakguard.PrivateCopyBase = %s, want the private directory role-init binds for the role alone, %s", leakguard.PrivateCopyBase, want)
	}
}

// A role's guard keeps private and internal repository visibility answers under
// leakguard.RoleStateBase, which that package spells itself, since this one imports it: the
// role's own state directory as role-init binds it back inside the role's namespaces alone, and
// as the controller's pod mounts its one role's. A layout that moved the directory would leave
// the guard keeping nothing, or reading a root-owned mount point no role can write. `legion gh`
// keeps its copies of gh's help there too, under cmd/legion's ghRoleStateBase, which is set from
// this constant; this package cannot import cmd/legion, a main package, so it holds the constant.
// There no other role of the pod can write a copy that changes what this role's wrapper parses,
// and a layout that moved the directory would send the help keep back to $XDG_STATE_HOME, which
// every role of the pod can write, since all run as one user.
func TestTheGuardsVisibilityKeepIsInTheRolesOwnStateDirectory(t *testing.T) {
	t.Parallel()
	if want := FixedRoot + "/" + RoleStateDir; leakguard.RoleStateBase != want {
		t.Fatalf("leakguard.RoleStateBase = %s, want the state directory role-init binds for the role alone, %s", leakguard.RoleStateBase, want)
	}
}

// The launcher names its own pin in every hello, so the daemon knows to push it the check; a
// launcher whose environment names no pin says nothing of a check at all, and refuses a check
// pushed to it anyway, writing nothing.
//
//nolint:paralleltest // it sets environment variables of the whole process (pinLeakCheck).
func TestTheHelloNamesTheLaunchersLeakCheckPin(t *testing.T) {
	t.Run("a pin", func(t *testing.T) {
		pinLeakCheck(t, leakCheckPin)
		g := newSessionRig(t, Config{LeakCheckDir: filepath.Join(t.TempDir(), "leak-check")})
		if g.hello.LeakCheckTag != leakCheckPin || g.hello.LeakCheckInstalled {
			t.Fatalf("the hello names leakCheckTag %q installed=%v, want the pin %s not yet installed",
				g.hello.LeakCheckTag, g.hello.LeakCheckInstalled, leakCheckPin)
		}
	})
	t.Run("no pin", func(t *testing.T) {
		pinLeakCheck(t, "")
		parent := t.TempDir()
		g := newSessionRig(t, Config{LeakCheckDir: filepath.Join(parent, "leak-check")})
		if g.hello.LeakCheckTag != "" || g.hello.LeakCheckInstalled {
			t.Fatalf("the hello names leakCheckTag %q installed=%v, want neither", g.hello.LeakCheckTag, g.hello.LeakCheckInstalled)
		}
		frames := servedLeakCheck(t, leakCheckPin, filepath.Join(t.TempDir(), "help-runs"))
		got := pushLeakCheck(t, g.roleConn, frames[:1])[0]
		want := leakguard.Cause("the pod's launcher was served "+leakCheckPin+", and its environment names no pin ("+leakguard.TagVariable+")", nil)
		if requireRefused(t, got) != want {
			t.Fatalf("the refusal is %q, want %q", got.Error, want)
		}
		if entries := tree(t, parent); len(entries) != 1 {
			t.Fatalf("a launcher with no pin wrote %v", slices.Sorted(maps.Keys(entries)))
		}
	})
}

// The controller's pod is the single-role form: its one launcher takes the pushed check, installs
// it where every role's shim reads it, logs the one line a pod's production check reads, and
// answers Installed at the last slice; the connection goes on serving starts. A reconnection of
// the same process says it is installed, and a sequence pushed again on it is answered Installed
// at once with no second install.
//
//nolint:paralleltest // it sets environment variables of the whole process (pinLeakCheck).
func TestTheSingleRoleLauncherInstallsThePushedCheckOnce(t *testing.T) {
	pinLeakCheck(t, leakCheckPin)
	dir := filepath.Join(t.TempDir(), "leak-check")
	runs := filepath.Join(t.TempDir(), "help-runs")
	g := newSessionRig(t, Config{LeakCheckDir: dir})
	frames := servedLeakCheck(t, leakCheckPin, runs)

	requireInstalled(t, pushLeakCheck(t, g.roleConn, frames), g.stderr.String())
	requireInstalledAt(t, dir, leakCheckPin)
	if got := helpRuns(t, runs); got != 1 {
		t.Fatalf("the check's --help ran %d times, want the install's one verification", got)
	}
	if lines, want := installLines(g.stderr.String()), installedLine(dir, frames); len(lines) != 1 || lines[0] != want {
		t.Fatalf("the launcher logged %q, want exactly %q", lines, want)
	}
	marker := filepath.Join(t.TempDir(), "marker")
	if result := g.start(g.childStart(1, marker, nil)); !result.OK {
		t.Fatalf("after the install the start answered %#v", result)
	}
	g.stop(1)

	_ = g.conn.Close()
	g.accept()
	if g.hello.LeakCheckTag != leakCheckPin || !g.hello.LeakCheckInstalled {
		t.Fatalf("the reconnect hello names leakCheckTag %q installed=%v, want %s installed",
			g.hello.LeakCheckTag, g.hello.LeakCheckInstalled, leakCheckPin)
	}
	if got := pushLeakCheck(t, g.roleConn, frames[:1])[0]; !got.OK || !got.Installed {
		t.Fatalf("the first slice of the installed check pushed again answered %#v, want Installed at once", got)
	}
	if got := helpRuns(t, runs); got != 1 {
		t.Fatalf("the check's --help ran %d times, want the one install's alone", got)
	}
}

// What a launcher process installed is its own: a new Run over a directory an earlier one
// installed into says it has installed nothing, and installs over that install when pushed.
//
//nolint:paralleltest // it sets environment variables of the whole process (pinLeakCheck).
func TestANewLauncherProcessInstallsOverTheInstallItFinds(t *testing.T) {
	pinLeakCheck(t, leakCheckPin)
	dir := filepath.Join(t.TempDir(), "leak-check")
	runs := filepath.Join(t.TempDir(), "help-runs")
	frames := servedLeakCheck(t, leakCheckPin, runs)
	first := newSessionRig(t, Config{LeakCheckDir: dir})
	requireInstalled(t, pushLeakCheck(t, first.roleConn, frames), first.stderr.String())
	first.cancel()

	again := newSessionRig(t, Config{LeakCheckDir: dir})
	if again.hello.LeakCheckTag != leakCheckPin || again.hello.LeakCheckInstalled {
		t.Fatalf("the new launcher's hello names leakCheckTag %q installed=%v, want %s not installed by it",
			again.hello.LeakCheckTag, again.hello.LeakCheckInstalled, leakCheckPin)
	}
	requireInstalled(t, pushLeakCheck(t, again.roleConn, frames), again.stderr.String())
	requireInstalledAt(t, dir, leakCheckPin)
	if got := helpRuns(t, runs); got != 2 {
		t.Fatalf("the check's --help ran %d times, want one for each launcher process's install", got)
	}
	log := again.stderr.String()
	if lines, want := installLines(log), installedLine(dir, frames); len(lines) != 1 || lines[0] != want {
		t.Fatalf("the new launcher logged %q, want exactly %q", lines, want)
	}
	if replaced := "launcher: the install of " + leakCheckPin + " replaced the install of " + leakCheckPin + " at " + dir; !strings.Contains(log, replaced+"\n") {
		t.Fatalf("the new launcher's log does not say %q:\n%s", replaced, log)
	}
}

// An issue pod's one container installs the check once for all its roles: the daemon pushes it
// on the first role's connection, the second role's first slice is answered Installed, the check
// is verified once, and a role that reconnects says it is installed. Nothing of a role's
// namespaces is needed, since no generation starts.
//
//nolint:paralleltest // it sets environment variables of the whole process (pinLeakCheck).
func TestTheRolesOfOneContainerInstallTheCheckOnce(t *testing.T) {
	pinLeakCheck(t, leakCheckPin)
	dir := filepath.Join(t.TempDir(), "leak-check")
	runs := filepath.Join(t.TempDir(), "help-runs")
	f := newFleetOf(t, Config{StopGrace: 2 * time.Second, LeakCheckDir: dir}, "tester", "reviewer")
	for _, role := range []string{"tester", "reviewer"} {
		if hello := f.role(role).hello; hello.LeakCheckTag != leakCheckPin || hello.LeakCheckInstalled {
			t.Fatalf("role %s's hello names leakCheckTag %q installed=%v, want %s not yet installed",
				role, hello.LeakCheckTag, hello.LeakCheckInstalled, leakCheckPin)
		}
	}
	frames := servedLeakCheck(t, leakCheckPin, runs)
	requireInstalled(t, pushLeakCheck(t, f.role("tester"), frames), f.stderr.String())
	if got := pushLeakCheck(t, f.role("reviewer"), frames[:1])[0]; !got.OK || !got.Installed {
		t.Fatalf("the reviewer's first slice answered %#v, want Installed: the tester's connection installed it", got)
	}
	requireInstalledAt(t, dir, leakCheckPin)
	if got := helpRuns(t, runs); got != 1 {
		t.Fatalf("the check's --help ran %d times for two roles, want once for the container", got)
	}
	if lines, want := installLines(f.stderr.String()), "tester: "+installedLine(dir, frames); len(lines) != 1 || lines[0] != want {
		t.Fatalf("the container logged %q, want exactly %q", lines, want)
	}

	_ = f.role("reviewer").conn.Close()
	again := acceptRole(t, f.listener)
	if again.hello.Role != "reviewer" || again.hello.LeakCheckTag != leakCheckPin || !again.hello.LeakCheckInstalled {
		t.Fatalf("the reconnect hello is %#v, want the reviewer saying %s is installed", again.hello, leakCheckPin)
	}
	again.acknowledge()
	f.conns["reviewer"] = again
}

// Two roles' connections may carry the same sequence at once. The install runs under one lock:
// whichever slice makes the body whole installs it, every other slice of either caller finds it
// installed, both sequences end Installed, and the check is verified once.
func TestTwoCallersOfOneCheckInstallInstallItOnce(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "leak-check")
	runs := filepath.Join(t.TempDir(), "help-runs")
	frames := servedLeakCheck(t, leakCheckPin, runs)
	c := newCheckInstall(leakCheckPin, dir, t.TempDir(), procgroup.NoReaper)
	var mu sync.Mutex
	var logged []string
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logged = append(logged, fmt.Sprintf(format, args...))
	}
	begin := make(chan struct{})
	last := make([]shimwire.LauncherLeakCheckResult, 2)
	var callers sync.WaitGroup
	for caller := range last {
		callers.Go(func() {
			<-begin
			for _, frame := range frames {
				got := c.receive(context.Background(), frame, logf)
				if !got.OK {
					t.Errorf("caller %d's slice %d answered %#v", caller, frame.Index, got)
				}
				last[caller] = got
			}
		})
	}
	close(begin)
	testwait.Returns(t, "both callers' install sequences to end", callers.Wait)
	for caller, got := range last {
		if !got.Installed {
			t.Errorf("caller %d's last slice answered %#v, want Installed", caller, got)
		}
	}
	if got := helpRuns(t, runs); got != 1 {
		t.Fatalf("the check's --help ran %d times for two callers, want once", got)
	}
	if want := installedLine(dir, frames); len(logged) != 1 || logged[0] != want {
		t.Fatalf("the install logged %q, want exactly %q", logged, want)
	}
	requireInstalledAt(t, dir, leakCheckPin)
	if tag, installed := c.hello(); tag != leakCheckPin || !installed {
		t.Fatalf("after the install a hello says %q installed=%v, want %s installed", tag, installed, leakCheckPin)
	}
}

const buildsBytecode = `here=$(dirname "$0")
if [ "$1" = --build-bytecode ]; then
  mkdir "$here/__pycache__" &&
    printf 'the stand-in bytecode\n' >"$here/__pycache__/public_leak_check.standin-1.pyc" &&
    (cd "$here" && sha256sum public_leak_check.py __pycache__/public_leak_check.standin-1.pyc) >"$here/__pycache__/public_leak_check.standin-1.sha256"
  exit
fi
echo '# Usage: check-public-text FILE..., gh-guard ARGS, or REMOTE URL. --build-bytecode builds the bytecode.'
exit 1
`

// The pod's launcher records the bytecode pair its install built (leakguard.InstallServed's
// answer: the cache tag and what sha256sum prints of the pair's two sha256sum lines), and a role's
// shim told it finds the install holds it (leakguard.Installed). Every role the launcher starts is
// told that pair under leakguard.BytecodeCheckerVar where it is told the deployment's checker
// (leakguard.CheckerVar), over whatever value the start or the container carried, and is told none
// where it is told no checker or the install built none; a launcher with no install tells none.
func TestTheLeakCheckInstallRecordsItsBytecodePairForTheRolesItStarts(t *testing.T) {
	t.Parallel()
	dir, build := filepath.Join(t.TempDir(), "leak-check"), t.TempDir()
	c := newCheckInstall(leakCheckPin, dir, build, procgroup.NoReaper)
	if got := c.bytecodeChecker(); got != "" {
		t.Fatalf("before any install the launcher names the pair %q, want none", got)
	}
	var last shimwire.LauncherLeakCheckResult
	for _, frame := range slicedLeakCheck(t, leakCheckPin, packedLeakCheck(t, buildsBytecode)) {
		last = c.receive(context.Background(), frame, func(string, ...any) {})
	}
	if !last.OK || !last.Installed {
		t.Fatalf("the install answered %#v, want Installed", last)
	}
	var lines strings.Builder
	for _, name := range []string{"__pycache__/public_leak_check.standin-1.pyc", "__pycache__/public_leak_check.standin-1.sha256"} {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("the install holds no %s: %v", name, err)
		}
		fmt.Fprintf(&lines, "%x  %s\n", sha256.Sum256(body), name)
	}
	want := fmt.Sprintf("standin-1:%x", sha256.Sum256([]byte(lines.String())))
	if got := c.bytecodeChecker(); got != want {
		t.Fatalf("the launcher recorded the pair %q, want %q", got, want)
	}
	digest, err := leakguard.Manifest(func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) })
	if err != nil {
		t.Fatal(err)
	}
	if check, err := leakguard.Installed([]string{leakguard.TagVariable + "=" + leakCheckPin, leakguard.CheckerVar + "=" + digest, leakguard.BytecodeCheckerVar + "=" + want}, dir); err != nil || check != filepath.Join(dir, leakguardtest.CheckName) {
		t.Fatalf("a role's shim told the pair reads the install as %q, %v; want the check at %s", check, err, dir)
	}

	const spoofed = leakguard.BytecodeCheckerVar + "=standin-1:" + "6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f"
	checker := leakguard.CheckerVar + "=" + digest
	for _, tc := range []struct {
		name     string
		env      []string
		bytecode string
		want     []string
	}{
		{name: "told the checker", env: []string{"PATH=/bin", checker}, bytecode: want, want: []string{want}},
		{name: "told the checker and a pair of another's", env: []string{"PATH=/bin", spoofed, checker}, bytecode: want, want: []string{want}},
		{name: "told no checker", env: []string{"PATH=/bin", spoofed}, bytecode: want},
		{name: "an install that built none", env: []string{"PATH=/bin", checker, spoofed}, bytecode: ""},
		{name: "a launcher with no install", env: []string{"PATH=/bin", checker, spoofed}, bytecode: (*checkInstall)(nil).bytecodeChecker()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := bytecodeCheckerEnv(slices.Clone(tc.env), tc.bytecode)
			var told []string
			for _, entry := range got {
				if value, ok := strings.CutPrefix(entry, leakguard.BytecodeCheckerVar+"="); ok {
					told = append(told, value)
				}
			}
			if !slices.Equal(told, tc.want) {
				t.Fatalf("the role is told %s %q, want %q", leakguard.BytecodeCheckerVar, told, tc.want)
			}
			if shimwire.EnvValue(got, "PATH") != "/bin" || shimwire.EnvValue(got, leakguard.CheckerVar) != shimwire.EnvValue(tc.env, leakguard.CheckerVar) {
				t.Fatalf("the role's environment lost what else it carried: %q", got)
			}
		})
	}
}

// The pod's launcher runs the check from its own copy under its build directory
// (leakguard.ServedInstall.BuildDir), never beside the install, under the scratch every role
// writes. An issue pod's container passes the role homes volume (RoleHomesDir), which role-init
// covers with the rest of the roles directory in every role's namespace, binding back each role's
// own directories alone; the controller's single-role container passes its own private directory,
// which no other role exists to write. An install through the roles-dir form's managers builds its
// pair there and leaves nothing behind.
//
//nolint:paralleltest // it sets environment variables of the whole process (pinLeakCheck).
func TestTheLeakCheckInstallRunsTheCheckWhereNoOtherRoleReaches(t *testing.T) {
	pinLeakCheck(t, leakCheckPin)
	private := t.TempDir()
	single, err := newManagers(Config{Token: "launcher-token", Role: "tester", PrivateDir: private, Stdout: io.Discard, Stderr: io.Discard}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	if got := single[0].check.buildDir; got != private {
		t.Fatalf("the single-role form builds the bytecode in %q, want its private directory %s", got, private)
	}
	rolesDir := testerRolesDir(t)
	homes := filepath.Join(rolesDir, RoleHomesDir)
	managers, err := newManagers(Config{RolesDir: rolesDir, Roles: []string{"tester"}, Stdout: io.Discard, Stderr: io.Discard,
		LeakCheckDir: filepath.Join(t.TempDir(), "leak-check")}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	if got := managers[0].check.buildDir; got != homes {
		t.Fatalf("the roles-dir form builds the bytecode in %q, want the role homes volume %s", got, homes)
	}
	var last shimwire.LauncherLeakCheckResult
	for _, frame := range slicedLeakCheck(t, leakCheckPin, packedLeakCheck(t, buildsBytecode)) {
		last = managers[0].check.receive(context.Background(), frame, func(string, ...any) {})
	}
	if !last.OK || !last.Installed || !strings.HasPrefix(managers[0].check.bytecodeChecker(), "standin-1:") {
		t.Fatalf("the install answered %#v and recorded the pair %q, want Installed with a standin-1 pair", last, managers[0].check.bytecodeChecker())
	}
	if entries, err := os.ReadDir(homes); err != nil || len(entries) != 0 {
		t.Fatalf("the install left %v (%v) in the role homes volume, want nothing", entries, err)
	}
}

// A check that cannot be installed is refused with the pod's own cause sentence, and the
// directory, which holds an earlier install, is left as it was with nothing beside it: a body
// that did not arrive as it was sent (and a retry of the true one then installs, since the
// refused slices were dropped), a tag that is not the launcher's pin, and a check whose --help
// does not answer.
//
//nolint:paralleltest // it sets environment variables of the whole process (pinLeakCheck).
func TestARefusedLeakCheckLeavesTheDirectoryAsItWas(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frames func(t *testing.T, runs string) []shimwire.LauncherLeakCheck
		want   func(frames []shimwire.LauncherLeakCheck) string
		retry  bool
	}{
		{
			name: "a body whose digest does not match",
			frames: func(t *testing.T, runs string) []shimwire.LauncherLeakCheck {
				frames := slices.Clone(servedLeakCheck(t, leakCheckPin, runs))
				payload := slices.Clone(frames[1].Payload)
				payload[0] ^= 0xff
				frames[1].Payload = payload
				return frames
			},
			want: func(frames []shimwire.LauncherLeakCheck) string {
				return "not the " + frames[0].SHA256 + " its slices declared"
			},
			retry: true,
		},
		{
			name: "a tag that is not the pin",
			frames: func(t *testing.T, runs string) []shimwire.LauncherLeakCheck {
				return servedLeakCheck(t, "leak-check-v16", runs)
			},
			want: func([]shimwire.LauncherLeakCheck) string {
				return leakguard.Cause("the pod's launcher was served leak-check-v16, not its own pin "+leakCheckPin, nil)
			},
		},
		{
			name: "a check whose --help does not answer",
			frames: func(t *testing.T, runs string) []shimwire.LauncherLeakCheck {
				return slicedLeakCheck(t, leakCheckPin, packedLeakCheck(t, leakguardtest.CannotFinish))
			},
			want: func([]shimwire.LauncherLeakCheck) string {
				return "the served check did not answer: its --help names no check-public-text shape: LEAK CHECK SETUP ERROR: python3 did not start"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinLeakCheck(t, leakCheckPin)
			parent := t.TempDir()
			dir := filepath.Join(parent, "leak-check")
			earlier := packedLeakCheck(t, leakguardtest.AnswersHelp(filepath.Join(t.TempDir(), "earlier-runs")))
			if _, err := leakguard.InstallServed(context.Background(), leakguard.ServedInstall{Dir: dir, BuildDir: t.TempDir(), Tag: leakCheckPin, Body: earlier, Start: procgroup.NoReaper}); err != nil {
				t.Fatal(err)
			}
			before := tree(t, parent)
			runs := filepath.Join(t.TempDir(), "help-runs")
			frames := tc.frames(t, runs)
			g := newSessionRig(t, Config{LeakCheckDir: dir})
			results := pushLeakCheck(t, g.roleConn, frames)
			cause := requireRefused(t, results[len(results)-1])
			if want := tc.want(frames); !strings.Contains(cause, want) {
				t.Fatalf("the refusal is %q, want it to say %q", cause, want)
			}
			if after := tree(t, parent); !maps.Equal(after, before) {
				t.Fatalf("the refused install left %v where %v was", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
			}
			if lines := installLines(g.stderr.String()); len(lines) != 0 {
				t.Fatalf("the launcher logged %q of an install it refused", lines)
			}
			if !tc.retry {
				return
			}
			requireInstalled(t, pushLeakCheck(t, g.roleConn, servedLeakCheck(t, leakCheckPin, runs)), g.stderr.String())
			requireInstalledAt(t, dir, leakCheckPin)
		})
	}
}

func testerRolesDir(t *testing.T) string {
	t.Helper()
	rolesDir := shortTempDir(t)
	tokenDir := filepath.Join(rolesDir, "tester", RoleLauncherDir)
	for _, dir := range []string{tokenDir, filepath.Join(rolesDir, RoleHomesDir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tokenDir, LauncherTokenFile), []byte("launcher-token\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	return rolesDir
}

func relentlessReaper(t *testing.T, managers []*manager, guard *pidGuard) (stop func(), passed func() bool) {
	t.Helper()
	orphan := exec.Command("/bin/sh", "-c", "exit 0")
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	signals := make(chan os.Signal, 1)
	var sent atomic.Uint64
	var reaping sync.WaitGroup
	reaping.Go(func() { reapOrphans(ctx, signals, managers, guard) })
	reaping.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case signals <- syscall.SIGCHLD:
				sent.Add(1)
			}
		}
	})
	stop = func() {
		t.Helper()
		cancel()
		ended := make(chan struct{})
		go func() { reaping.Wait(); close(ended) }()
		began := time.Now()
		select {
		case <-ended:
		case <-time.After(reaperBound(t)):
			t.Errorf("the reaper's goroutines had not ended %s after its stop, at the end of reaperBound: a pass of it never ended", time.Since(began).Round(time.Millisecond))
			return
		}
		if err := orphan.Wait(); !reapedByAnother(err) {
			t.Errorf("the orphan %d's own wait answered %v, want ECHILD or ESRCH: the reaper left it unreaped, so it never ran while the test's commands did", orphan.Process.Pid, err)
		}
	}
	passed = func() bool {
		from := sent.Load()
		return testwait.Holds(reaperBound(t), time.Millisecond, func() bool { return sent.Load() >= from+4 })
	}
	return stop, passed
}

func reaperBound(t *testing.T) time.Duration {
	return testwait.Bounded(t, testwait.DefaultSpan, 30*time.Second)
}

func metTheReaper(t *testing.T, start procgroup.Starter, passed func() bool) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		done, err := start(cmd)
		if err != nil {
			return done, err
		}
		pid := cmd.Process.Pid
		if reaperBound(t) <= 0 {
			if _, said := deadlinePassed.LoadOrStore(t, true); !said {
				t.Errorf("the test binary's deadline less 30 s had passed before the command %d (%s) started, so it and every later command met the reaper unwaited", pid, strings.Join(cmd.Args, " "))
			}
			return done, nil
		}
		ended := func() bool {
			_, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pid)))
			return errors.Is(err, os.ErrNotExist) || zombie(pid)
		}
		began := time.Now()
		if !testwait.Holds(reaperBound(t), time.Millisecond, ended) {
			t.Errorf("the command %d (%s) had not exited %s after it started, at the end of reaperBound", pid, strings.Join(cmd.Args, " "), time.Since(began).Round(time.Millisecond))
			return done, nil
		}
		exited := time.Now()
		if !passed() {
			t.Errorf("the reaper finished no pass in the %s after the command %d exited, at the end of reaperBound", time.Since(exited).Round(time.Millisecond), pid)
		}
		return done, nil
	}
}

var deadlinePassed sync.Map

// While the install's verification runs — the served check's `--help`, a child of the launcher,
// which is its pod's PID 1 — the guard holds its pid, so no pass of the pod's reaper can take its
// exit before the install's own wait reads it (TestTheLeakCheckInstallSurvivesPID1sReaper is that
// race). The check served here writes its own pid and waits, while it runs, until the test has
// read the guard, so the answer does not depend on how fast a reaper's pass is on this machine.
//
//nolint:paralleltest // it sets environment variables of the whole process (pinLeakCheck).
func TestTheLeakCheckInstallsVerificationIsHeldFromThePodsReaperWhileItRuns(t *testing.T) {
	pinLeakCheck(t, leakCheckPin)
	marks := t.TempDir()
	pidFile, release := filepath.Join(marks, "pid"), filepath.Join(marks, "release")
	check := "echo $$ >" + shellprefix.Literal(pidFile) + "\nwhile [ ! -e " + shellprefix.Literal(release) + " ]; do sleep 0.01; done\n" + leakguardtest.AnswersHelp(os.DevNull)
	frames := slicedLeakCheck(t, leakCheckPin, packedLeakCheck(t, check))
	guard := &pidGuard{}
	managers, err := newManagers(Config{RolesDir: testerRolesDir(t), Roles: []string{"tester"}, Stdout: io.Discard, Stderr: io.Discard,
		LeakCheckDir: filepath.Join(t.TempDir(), "leak-check")}, guard)
	if err != nil {
		t.Fatal(err)
	}
	type reading struct {
		pid  int
		held bool
		err  error
	}
	read := make(chan reading, 1)
	bound := waitBound(t)
	go func() {
		defer func() { _ = os.WriteFile(release, nil, 0o600) }()
		var pid int
		if !testwait.Holds(bound, 10*time.Millisecond, func() bool {
			body, err := os.ReadFile(pidFile)
			n, convErr := strconv.Atoi(strings.TrimSpace(string(body)))
			pid = n
			return err == nil && convErr == nil && pid > 0
		}) {
			read <- reading{err: fmt.Errorf("the served check wrote no pid to %s under the test's hang guard", pidFile)}
			return
		}
		guard.mu.Lock()
		held := guard.pids[pid]
		guard.mu.Unlock()
		read <- reading{pid: pid, held: held}
	}()
	var last shimwire.LauncherLeakCheckResult
	for _, frame := range frames {
		last = managers[0].check.receive(context.Background(), frame, func(string, ...any) {})
	}
	got := <-read
	switch {
	case got.err != nil:
		t.Fatal(got.err)
	case !got.held:
		t.Fatalf("the install's --help run, pid %d, was not held from the reaper while it ran (held: %v), so a reaper's pass could take its exit", got.pid, guard.held())
	case !last.OK || !last.Installed:
		t.Fatalf("the install answered %#v, want Installed", last)
	}
	if held := guard.held(); len(held) != 0 {
		t.Fatalf("the guard still holds %v once the install's wait has read the run's exit", held)
	}
}

const (
	installsUnderReaper = 5
	controlInstalls     = 5
)

// The launcher is its pod's PID 1, whose reaper reaps every exited child the launcher does not
// hold (reapOrphans), and the install's one run of the served check (`--help`, leakguard's
// verifyServed) is the launcher's own child. It starts through the guard the reaper skips
// (pidGuard.starter, which newManagers gives the pod's install): a run whose exit the reaper took
// first fails its own wait with `waitid: no child processes`, or under gVisor at times `wait: no
// child processes` or `waitid: no such process`, and the role's launch is refused with it.
// The row runs in the pod's shape, the test binary as PID 1 of a PID namespace of its own
// (TestLeakCheckInstallPIDOneHelper), so the reaper's passes read that namespace's /proc, a handful
// of processes, and reap only the helper's own children. Each run of the check meets a pass because
// metTheReaper waits for one, not because passes are short.
func TestTheLeakCheckInstallSurvivesPID1sReaper(t *testing.T) {
	t.Parallel()
	t.Logf("%s", runAsPIDOne(t, "TestLeakCheckInstallPIDOneHelper"))
}

// TestLeakCheckInstallPIDOneHelper is TestTheLeakCheckInstallSurvivesPID1sReaper's body, run as
// PID 1 under relentlessReaper. The check is installed installsUnderReaper times, each by a
// container's managers as newManagers wires them, and every install must succeed. The control
// comes after them, with the reaper still running: the same check installed controlInstalls times
// with procgroup.NoReaper, as an install outside a launcher runs it, and every one must be
// refused, its run reaped by the reaper (reapedByAnother). Every run of the check, both ways, meets
// the reaper before its own wait reads its exit (metTheReaper, through the start newManagers gave
// the install): the row once left that race to the machine, its control trying up to 200 installs
// for one a pass happened to land on.
//
//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestLeakCheckInstallPIDOneHelper(t *testing.T) {
	if os.Getenv(pidOneHelperEnv) != "1" {
		return
	}
	if os.Getpid() != 1 {
		t.Fatal("the reaped-install helper is not PID 1")
	}
	pinLeakCheck(t, leakCheckPin)
	body := packedLeakCheck(t, leakguardtest.AnswersHelp(os.DevNull))
	frames := slicedLeakCheck(t, leakCheckPin, body)
	installs, build := t.TempDir(), t.TempDir()
	rolesDir := testerRolesDir(t)
	reaperLog := &lockedBuffer{}
	guard := &pidGuard{}
	managers, err := newManagers(Config{RolesDir: rolesDir, Roles: []string{"tester"}, Stdout: reaperLog, Stderr: reaperLog}, guard)
	if err != nil {
		t.Fatal(err)
	}
	stop, passed := relentlessReaper(t, managers, guard)
	install := func(what string, run func() error) error {
		got := make(chan error, 1)
		go func() { got <- run() }()
		began := time.Now()
		select {
		case err := <-got:
			return err
		case <-time.After(testwait.Bounded(t, testwait.DefaultSpan+15*time.Second, 15*time.Second)):
			t.Fatalf("%s had not returned %s after it began, 15 s after reaperBound's end: its start waits on the guard's lock, which a reaper pass that never ends holds, or the install is slow", what, time.Since(began).Round(time.Millisecond))
			return nil
		}
	}

	var refused []string
	for index := range installsUnderReaper {
		dir := filepath.Join(installs, fmt.Sprintf("install-%d", index))
		installers, err := newManagers(Config{RolesDir: rolesDir, Roles: []string{"tester"}, LeakCheckDir: dir}, guard)
		if err != nil {
			stop()
			t.Fatal(err)
		}
		installers[0].check.start = metTheReaper(t, installers[0].check.start, passed)
		var last shimwire.LauncherLeakCheckResult
		_ = install(fmt.Sprintf("install %d", index), func() error {
			for _, frame := range frames {
				last = installers[0].check.receive(context.Background(), frame, func(string, ...any) {})
			}
			return nil
		})
		if !last.OK || !last.Installed {
			refused = append(refused, fmt.Sprintf("install %d: %s", index, last.Error))
		}
		_ = os.RemoveAll(dir)
	}

	var kept []string
	for index := range controlInstalls {
		dir := filepath.Join(installs, fmt.Sprintf("control-%d", index))
		err := install(fmt.Sprintf("the control's install %d", index), func() error {
			_, err := leakguard.InstallServed(context.Background(), leakguard.ServedInstall{Dir: dir, BuildDir: build, Tag: leakCheckPin, Body: body, Start: metTheReaper(t, procgroup.NoReaper, passed)})
			return err
		})
		if !reapedByAnother(err) {
			kept = append(kept, fmt.Sprintf("install %d: %v", index, err))
		}
		_ = os.RemoveAll(dir)
	}
	stop()

	if len(kept) != 0 {
		t.Errorf("%d of %d installs with no guard kept their run's exit, want each reaped by the reaper, which met it:\n%s", len(kept), controlInstalls, strings.Join(kept, "\n"))
	} else {
		t.Logf("control: %d of %d installs with no guard were refused, their run reaped by the reaper", controlInstalls, controlInstalls)
	}
	if len(refused) != 0 {
		t.Errorf("%d of %d installs under the reaper were refused, want none:\n%s", len(refused), installsUnderReaper, strings.Join(refused, "\n"))
	} else {
		t.Logf("%d of %d installs under the reaper succeeded", installsUnderReaper, installsUnderReaper)
	}
	if failed := reaperLog.String(); failed != "" {
		t.Errorf("the reaper's passes failed, so they raced nothing:\n%s", failed)
	}
}
