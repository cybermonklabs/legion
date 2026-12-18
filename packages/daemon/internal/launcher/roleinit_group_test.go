//go:build linux

package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

// The two re-entrant helpers of this file: the stage, which builds a role layout in a mount
// namespace of its own and runs one generation over it through role-init, as runRoleDrain does,
// and the stand-in shim that role-init starts, which does what its case names and prints
// `group <key>=<value>` lines. The stand-in's own children (a member that stops itself, the
// session and the group leader of the orphaned-by-exit control) are this binary again, with
// roleGroupShimEnv naming what each one is.
const (
	roleGroupStageEnv = "LEGION_ROLE_INIT_TEST_GROUP_STAGE"
	roleGroupShimEnv  = "LEGION_ROLE_INIT_TEST_GROUP_SHIM"
	// roleGroupControlEnv names the file the orphaned-by-exit control's group leader writes the
	// pid of its stopped member to, in the role's own /tmp.
	roleGroupControlEnv = "LEGION_ROLE_INIT_TEST_GROUP_CONTROL"
)

func init() {
	helperChildVariables = append(helperChildVariables, roleGroupStageEnv, roleGroupShimEnv)
}

// roleGroupPlan is what the stage builds and runs: a role layout under Dir, which it covers with a
// memory filesystem of its own, and one generation whose stand-in shim runs Case. Deadline is when
// a wait of the stage's gives up: the case's beforeDeadline, read once in the case (roleGroupReport
// reads it for the rows it runs), which ends before the stage's own -test.timeout (reentry), so a
// wait spent to it still leaves the stage its time to print what it read. The stand-in shim is
// re-entered under a -test.timeout that ends reentryMargin before the stage's own, and its waits
// give up at its own beforeDeadline, before Deadline, so what a stand-in that gave up says comes
// while the stage still waits for it. Stop says the stage stops the generation as the launcher
// does (signalChild: SIGTERM to role-init alone), once the stand-in says it is ready, and kills
// role-init as endGeneration does at the end of the stop grace only at Deadline: how long the
// grace is is no part of the stop row's claim, which is that role-init ends with no kill at all.
// Hang says the stage prints `group hanging=yes` once the stand-in says it is ready, and then
// waits for role-init, which never ends on its own.
type roleGroupPlan struct {
	Dir      string
	Case     string
	Stop     bool
	Hang     bool
	Deadline time.Time
}

// roleStageAttr is how a test starts a stage that runs role-init, or a probe of a role's
// namespaces: in user, mount and PID namespaces of its own, with uid and gid 0 there mapped to the
// test's own. The stage is the init of its PID namespace, so the stage's end, at its own deadline
// or at a kill, ends role-init and every process the stage started with it, where a stage in the
// test's PID namespace would leave role-init and its role running behind the failed test
// (TestAStageWhoseHangGuardFiresLeavesNoRoleInitBehind).
func roleStageAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
}

// stageOwnProc mounts, in a stage that roleStageAttr started and that has made its mounts private,
// its PID namespace's own /proc: /proc/self, through which the stage starts role-init and role-init
// its shim, names the stage only there. A stage that is not its namespace's init, as one started
// without CLONE_NEWPID is, keeps the /proc it has, which a user namespace could not mount over.
func stageOwnProc() error {
	if os.Getpid() != 1 {
		return nil
	}
	if err := mountProc("/proc"); err != nil {
		return fmt.Errorf("mount the stage's own /proc: %w", err)
	}
	return nil
}

// A stage whose hang guard fires leaves no role-init behind. The stage runs a role whose stand-in
// shim never ends, says so, and the test then kills the stage as a hang guard does (the context of
// exec.CommandContext). Before the kill the test records the stage's one child, role-init, by its
// pid in the test's own PID namespace; after the stage is reaped, that process must be gone, since
// the stage was the init of its PID namespace (roleStageAttr). Started without CLONE_NEWPID, the
// stage dies alone, and role-init and its stand-in shim run on: the plant that drops it from
// roleStageAttr fails here, and the test kills the leftover by that recorded pid.
func TestAStageWhoseHangGuardFiresLeavesNoRoleInitBehind(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	plan := roleGroupPlan{Dir: stageMountPoint(t), Case: "hang", Hang: true, Deadline: time.Now().Add(beforeDeadline(t))}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	ctx, guard := context.WithCancel(context.Background())
	defer guard()
	stage := exec.CommandContext(ctx, self, reentry(t, "TestRoleGroupStageHelper")...)
	stage.WaitDelay = time.Second
	stage.Env = append(os.Environ(), roleGroupStageEnv+"="+string(encoded))
	stage.SysProcAttr = roleStageAttr()
	out, err := stage.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stage.Stderr = stage.Stdout
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		buffer := make([]byte, 0, 4096)
		chunk := make([]byte, 1024)
		for {
			n, err := out.Read(chunk)
			buffer = append(buffer, chunk[:n]...)
			for {
				line, rest, ok := bytes.Cut(buffer, []byte("\n"))
				if !ok {
					break
				}
				lines <- string(line)
				buffer = rest
			}
			if err != nil {
				return
			}
		}
	}()
	var seen []string
	hanging := false
	for deadline := time.After(time.Until(plan.Deadline)); !hanging; {
		select {
		case line, open := <-lines:
			if !open {
				guard()
				_ = stage.Wait()
				t.Fatalf("the stage ended before its role hung\n%s", strings.Join(seen, "\n"))
			}
			seen = append(seen, line)
			hanging = strings.TrimSpace(line) == "group hanging=yes"
		case <-deadline:
			guard()
			_ = stage.Wait()
			t.Fatalf("the stage never said its role hung by the case's deadline, %s\n%s", plan.Deadline.UTC().Format(time.RFC3339Nano), strings.Join(seen, "\n"))
		}
	}
	// The stage's later lines are read and dropped, so the reader never blocks on a full channel.
	go func() {
		for range lines {
		}
	}()
	roleInit, err := onlyChildOf(stage.Process.Pid)
	if err != nil {
		guard()
		_ = stage.Wait()
		t.Fatalf("find the stage's child, role-init: %v", err)
	}
	guard()
	_ = stage.Wait()
	if state := awaitReaped(roleInit, plan.Deadline, procGroupStat); state != "reaped" {
		_ = syscall.Kill(roleInit, syscall.SIGKILL)
		// The row's own wait has given up at the case's beforeDeadline, so this one waits to
		// cleanupBeforeDeadline, 10 s before the binary's deadline, which never fails t as
		// beforeDeadline does past its margin: the row's own line stands.
		gone := awaitReaped(roleInit, time.Now().Add(cleanupBeforeDeadline(t)), procGroupStat)
		t.Fatalf("role-init (pid %d) is %q at the case's deadline, %s, after the hang guard killed its stage, want gone with the stage's PID namespace; killed it by that pid: %s",
			roleInit, state, plan.Deadline.UTC().Format(time.RFC3339Nano), gone)
	}
}

// onlyChildOf is the pid, in the caller's PID namespace, of the one process whose parent is parent.
func onlyChildOf(parent int) (int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, err
	}
	// gVisor's /proc can list a pid twice (google/gvisor#15504); ReadDir sorts, so repeats are adjacent.
	entries = slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
	var children []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if ppid, _, _, err := procGroupStat(pid); err == nil && ppid == parent {
			children = append(children, pid)
		}
	}
	if len(children) != 1 {
		return 0, fmt.Errorf("process %d has children %v, want role-init alone", parent, children)
	}
	return children[0], nil
}

// A role's shim runs in role-init's own process group, so an orphan the role leaves in that group
// (a background sleep whose shell exits) is reparented to role-init and reaped by it inside the
// group: under the cluster's gVisor a member reaped by a parent in another group lowers the count
// that keeps the group from reading as orphaned, and reparenting never raises it again
// (runRoleShim). The stand-in reports, from inside the role's namespaces, its own process group
// and role-init's, and the orphan's parent and group while it still runs, then whether it was
// reaped once it ended (gone from /proc, not a zombie). Before the shim shared role-init's group
// (Setpgid in runRoleShim) the shim led a group of its own, and the orphan, in that group, had
// role-init for its parent from outside it: both comparisons below fail there.
func TestARolesOrphanIsReapedByRoleInitInsideItsOwnProcessGroup(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := roleGroupReport(t, roleGroupPlan{Dir: stageMountPoint(t), Case: "orphan"})
	if report["status"] != "0" {
		t.Fatalf("the role's status = %q, want the stand-in shim's own exit 0\n%s", report["status"], output)
	}
	if report["init-group"] != "1" {
		t.Fatalf("role-init's process group reads %q inside the role, want 1, role-init's own: the stand-in read the wrong process\n%s", report["init-group"], output)
	}
	if report["shim-group"] != report["init-group"] {
		t.Errorf("the shim's process group is %q and role-init's is %q: the shim leads a group of its own, whose orphans role-init reaps from outside it\n%s",
			report["shim-group"], report["init-group"], output)
	}
	if report["orphan-parent"] != "1" {
		t.Errorf("the orphan's parent is %q, want role-init, the init of the role's PID namespace\n%s", report["orphan-parent"], output)
	}
	if report["orphan-group"] != report["init-group"] {
		t.Errorf("the orphan is in process group %q and its parent role-init in %q: role-init reaps it from another group\n%s",
			report["orphan-group"], report["init-group"], output)
	}
	if report["orphan"] != "reaped" {
		t.Errorf("the orphan is %q once it ended, want reaped by role-init\n%s", report["orphan"], output)
	}
}

// The role's process group never reads as orphaned while role-init lives, read through the signal
// the kernel sends a group that becomes orphaned with a stopped member: a member of the shim's
// group stops itself, an orphan of the group is reaped by role-init, and the stopped member must
// still be stopped, with no SIGHUP to it or to the stand-in. With the shim in a group of its own
// (Setpgid in runRoleShim) this row fails on the cluster's gVisor, which is the fault itself: in a
// builds Job on gVisor the member ended by hangup and the stand-in got SIGHUP. On Linux it passes
// either way, since Linux counts the parents the members have now, so there it guards the group's
// state. The positive control in the same role shows the probe sees a hangup where one comes: a
// group whose leader's exit really orphans it with a member stopped (a leader in a session of its
// own, whose member then has role-init, in another session, for its parent), whose member must be
// ended by the kernel's SIGHUP.
func TestARolesProcessGroupIsNotHungUpWhileRoleInitLives(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := roleGroupReport(t, roleGroupPlan{Dir: stageMountPoint(t), Case: "hup"})
	if report["status"] != "0" {
		t.Fatalf("the role's status = %q, want the stand-in shim's own exit 0\n%s", report["status"], output)
	}
	if report["control-hup"] != "yes" {
		t.Fatalf("the orphaned-by-exit control's stopped member was %q, want ended by the kernel's SIGHUP: the probe cannot see a hangup\n%s", report["control-hup"], output)
	}
	if report["orphan"] != "reaped" {
		t.Fatalf("the role group's orphan is %q, want reaped by role-init: the case never reached what it checks\n%s", report["orphan"], output)
	}
	if report["member"] != "stopped" || report["shim-hup"] != "no" {
		t.Errorf("the role group's stopped member is %q and the shim got SIGHUP: %q, want it still stopped and no SIGHUP to the shim\n%s",
			report["member"], report["shim-hup"], output)
	}
}

// A normal stop of a role is what it was with the shim in a group of its own: the launcher sends
// SIGTERM to role-init alone (signalChild), role-init forwards one SIGTERM to every process of the
// role, the shim has the stop grace for its session save and exits with its own status, and the
// git-like descendant it leaves gets its SIGTERM before the namespace's SIGKILL. The stand-in
// counts the SIGTERMs it receives: one, as before, though it now shares role-init's group. It
// saves for 300 ms after the signal, a span of the row's claim, and the stage kills role-init as
// endGeneration does at the end of the stop grace only at the case's deadline (roleGroupPlan), so a
// save that is cut short or a role that needs the kill fails here.
// The drain after a shim that exits on its own is TestARoleWhoseShimExitsSignalsItsNamespaceBeforeItKills's.
func TestARoleStopKeepsItsGraceAndItsSaveWithTheShimInRoleInitsGroup(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := roleGroupReport(t, roleGroupPlan{Dir: stageMountPoint(t), Case: "stop", Stop: true})
	if report["killed"] != "no" {
		t.Fatalf("role-init was killed at the end of the stop grace, the case's deadline, want it gone before\n%s", output)
	}
	if report["status"] != "0" {
		t.Errorf("the role's status = %q, want the stand-in shim's own exit 0 after its save\n%s", report["status"], output)
	}
	if report["sigterms"] != "1" {
		t.Errorf("the stand-in shim received %q SIGTERMs, want the one role-init forwards\n%s", report["sigterms"], output)
	}
	if report["saved"] != "present" {
		t.Errorf("the stand-in shim's session save is %q, want it written inside the stop grace\n%s", report["saved"], output)
	}
	if report["descendant"] != "absent" {
		t.Errorf("the file the role's descendant removes on SIGTERM is %q, want it gone: the descendant was killed with no signal before it\n%s",
			report["descendant"], output)
	}
}

// A signal a process of the role sends to its own process group, which role-init shares with the
// shim (runRoleShim), ends only the processes that take it as theirs when the Go runtime would
// end role-init on it: role-init catches it and drops it (roleInitDropped), and once the stand-in
// shim has taken it as its stop and exited 0, role-init reports that status and drains the role,
// as it does for any shim that exits on its own. A role-init that kept the Go runtime's own
// handler died of the signal at once, as the init of the role's PID namespace, with no report
// and no drain: the role's status then reads `none` and the stage reads role-init's end. SIGHUP
// is the one `legion worker-shim` takes as its stop, SIGQUIT ends a Go program with a dump, and
// SIGABRT stands for the signals of a fault, which a process can send too.
func TestARolesGroupSignalEndsTheShimAndRoleInitReportsAndDrains(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGABRT} {
		t.Run(unix.SignalName(sig), func(t *testing.T) {
			report, output := roleGroupReport(t, roleGroupPlan{Dir: stageMountPoint(t), Case: "signal:" + strconv.Itoa(int(sig))})
			if report["role-init"] != "" {
				t.Errorf("role-init ended with %q: the %s its process group got ended it, with no report of the shim's status and no drain\n%s",
					report["role-init"], unix.SignalName(sig), output)
			}
			if report["ignored"] != "no" {
				t.Errorf("the stand-in shim reads %s as ignored: %q, want %q: role-init ignored it rather than catching it, and the shim inherited the ignore across exec\n%s",
					unix.SignalName(sig), report["ignored"], "no", output)
			}
			if report["signalled"] != "yes" {
				t.Errorf("the stand-in shim never got the %s it sent its group, so the case shows nothing\n%s", unix.SignalName(sig), output)
			}
			if report["status"] != "0" {
				t.Errorf("the role's status = %q, want the stand-in shim's own exit 0 after it took the %s as its stop\n%s", report["status"], unix.SignalName(sig), output)
			}
			if ended, _ := roleDrainEnd(output); ended != roleDrainEmptied {
				t.Errorf("role-init's drain ended with %q, want %q: role-init did not drain the role after the shim's exit\n%s", ended, roleDrainEmptied, output)
			}
		})
	}
}

// roleGroupReport runs the stage of plan in user, mount and PID namespaces of its own
// (roleStageAttr), and answers every `group <key>=<value>` line it and its role printed, with its
// whole output for a failure's message. It waits for the stage to end with no bound of its own
// (reentry): the stage's own -test.timeout ends it, and its role-init's ends role-init before
// that, so a stage or a role-init that never ends fails here with its own alarm and goroutine
// dump. The stage is the init of its PID namespace, so its end ends role-init and every process
// the role started with it: a role that hangs leaves nothing running behind the failed test. It
// reads the case's beforeDeadline once, here on the case's goroutine, and hands it to the stage as
// the plan's Deadline (roleGroupPlan).
func roleGroupReport(t *testing.T, plan roleGroupPlan) (map[string]string, string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	plan.Deadline = time.Now().Add(beforeDeadline(t))
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(self, reentry(t, "TestRoleGroupStageHelper")...)
	// Once the stage has exited, its output is read for a second more at most: a process of the
	// role's that still held the pipe would otherwise hold this wait.
	stage.WaitDelay = time.Second
	stage.Env = append(os.Environ(), roleGroupStageEnv+"="+string(encoded))
	stage.SysProcAttr = roleStageAttr()
	output, err := stage.CombinedOutput()
	if err != nil {
		t.Fatalf("the stage: %v\n%s", err, output)
	}
	report := map[string]string{}
	for line := range strings.Lines(string(output)) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "group ")
		if !ok {
			continue
		}
		if key, value, ok := strings.Cut(rest, "="); ok {
			report[key] = value
		}
	}
	return report, string(output)
}

// TestRoleGroupStageHelper is the stage: it builds a role layout of its own on a memory filesystem
// under the plan's directory, runs one generation over it whose shim is the stand-in, stops it
// where the plan says so, and reports the shim's status and the files the stand-in leaves in the
// role's own /tmp once the role's namespace is gone.
func TestRoleGroupStageHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	encoded := os.Getenv(roleGroupStageEnv)
	if encoded == "" {
		return
	}
	var plan roleGroupPlan
	err := json.Unmarshal([]byte(encoded), &plan)
	if err == nil {
		err = runRoleGroupStage(t, plan)
	}
	if err != nil {
		fmt.Println("stage error:", err)
		os.Exit(1)
	}
	exitHelper(t)
}

func runRoleGroupStage(t *testing.T, plan roleGroupPlan) error {
	if err := privateMounts(); err != nil {
		return err
	}
	if err := stageOwnProc(); err != nil {
		return err
	}
	if err := mountTmpfs(plan.Dir, "size=16m"); err != nil {
		return err
	}
	roleInitLaunch = roleInitHelperLaunch(t, stageSelf)
	const role = "group"
	// The stand-in is re-entered as role-init is (roleInitHelperLaunch), under a -test.timeout that
	// ends reentryMargin before the stage's own (reentry): its waits give up at its own
	// beforeDeadline, before the plan's Deadline, and the hang stand-in, which waits for nothing,
	// ends at that timeout at the latest, after every wait of the case has given up.
	cfg := RoleInitConfig{
		RolesDir: filepath.Join(plan.Dir, "roles"), Role: role, Generation: 1,
		Home: filepath.Join(plan.Dir, "home"), HomeMounts: filepath.Join(plan.Dir, "home-mounts"),
		FixedRoot: filepath.Join(plan.Dir, "fixed"), Argv: append([]string{stageSelf}, reentry(t, "TestRoleGroupShimHelper")...),
	}
	dirs := []string{cfg.Home, cfg.HomeMounts}
	for _, name := range []string{RoleGHDir, RolePrivateDir, RoleStateDir} {
		dirs = append(dirs, filepath.Join(cfg.RolesDir, role, name), filepath.Join(cfg.FixedRoot, name))
	}
	for _, path := range dirs {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
	}
	tmp := filepath.Join(cfg.RolesDir, RoleHomesDir, role, "tmp")
	process, err := newRoleProcess(cfg, append(os.Environ(), roleGroupShimEnv+"="+plan.Case), os.Stdout, os.Stderr)
	if err != nil {
		return err
	}
	if err := process.start(); err != nil {
		return err
	}
	ended := make(chan struct{})
	var raw []byte
	go func() {
		raw, _ = io.ReadAll(process.status)
		close(ended)
	}()
	if plan.Stop {
		if !awaitPath(filepath.Join(tmp, "ready"), ended, plan.Deadline) {
			return errors.New("the stand-in shim never said it was ready to be stopped")
		}
		// The launcher's stop of a generation in an issue pod: SIGTERM to role-init alone, then
		// SIGKILL at the end of the stop grace (endGeneration, signalChild), which is the plan's
		// Deadline here.
		if err := process.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return fmt.Errorf("stop role-init: %w", err)
		}
		killed := "no"
		select {
		case <-ended:
		case <-time.After(time.Until(plan.Deadline)):
			killed = "yes"
			_ = process.cmd.Process.Kill()
			<-ended
		}
		fmt.Printf("group killed=%s\n", killed)
	}
	if plan.Hang {
		if !awaitPath(filepath.Join(tmp, "ready"), ended, plan.Deadline) {
			return errors.New("the stand-in shim never said it was ready to hang")
		}
		fmt.Println("group hanging=yes")
	}
	<-ended
	_ = process.status.Close()
	if err := process.cmd.Wait(); err != nil {
		fmt.Printf("group role-init=%v\n", err)
	}
	if status := parseStatus(raw); status == nil {
		fmt.Println("group status=none")
	} else {
		fmt.Printf("group status=%d\n", status.ExitStatus())
	}
	fmt.Printf("group saved=%s\n", presence(filepath.Join(tmp, "saved")))
	fmt.Printf("group descendant=%s\n", presence(filepath.Join(tmp, "descendant")))
	return nil
}

// awaitPath waits for path to exist, giving up at deadline or once ended is closed.
func awaitPath(path string, ended <-chan struct{}, deadline time.Time) bool {
	exists := false
	testwait.Holds(time.Until(deadline), testwait.Poll, func() bool {
		_, err := os.Stat(path)
		exists = err == nil
		select {
		case <-ended:
			return true
		default:
			return exists
		}
	})
	return exists
}

// TestRoleGroupShimHelper is the stand-in shim role-init starts, and its own children, by
// roleGroupShimEnv. Each stand-in that waits for a fact of the role gives up at its own
// beforeDeadline, read once as it starts, under the -test.timeout the stage gives it
// (runRoleGroupStage).
func TestRoleGroupShimHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	var code int
	switch mode := os.Getenv(roleGroupShimEnv); mode {
	case "":
		return
	case "orphan":
		code = groupShimOrphan(time.Now().Add(beforeDeadline(t)))
	case "hup":
		code = groupShimHup(time.Now().Add(beforeDeadline(t)))
	case "stop":
		code = groupShimStop(time.Now().Add(beforeDeadline(t)))
	case "hang":
		code = groupShimHang()
	case "session":
		code = groupControlSession()
	case "leader":
		code = groupControlLeader()
	default:
		if number, ok := strings.CutPrefix(mode, "signal:"); ok {
			if sig, err := strconv.Atoi(number); err == nil {
				code = groupShimSignal(syscall.Signal(sig), time.Now().Add(beforeDeadline(t)))
				break
			}
		}
		fmt.Printf("group error=no stand-in mode %q\n", mode)
		code = 2
	}
	os.Exit(code)
}

// groupShimSignal is a shim that sends sig to its own process group, which is role-init's
// (kill(0, sig)), and takes it as its stop, as `legion worker-shim` takes SIGHUP: it catches sig,
// says it got it, and exits 0. It first reports whether it started with sig ignored, before its
// own Notify installs a handler over an inherited SIG_IGN and hides it: the Go runtime keeps an
// inherited SIG_IGN for SIGHUP and SIGINT and records it, which signal.Ignored reads, so a
// role-init that ignored SIGHUP rather than catching it shows here. It waits for its signal until
// deadline.
func groupShimSignal(sig syscall.Signal, deadline time.Time) int {
	ignored := "no"
	if signal.Ignored(sig) {
		ignored = "yes"
	}
	fmt.Printf("group ignored=%s\n", ignored)
	got := make(chan os.Signal, 1)
	signal.Notify(got, sig)
	if err := syscall.Kill(0, sig); err != nil {
		fmt.Printf("group error=signal the group: %v\n", err)
		return 1
	}
	select {
	case <-got:
		fmt.Println("group signalled=yes")
	case <-time.After(time.Until(deadline)):
		fmt.Println("group error=the signal sent to the group never reached the stand-in")
		return 1
	}
	return 0
}

// groupShimOrphan reports the stand-in's process group and role-init's, leaves an orphan in its
// group, and reports the orphan's parent and group while it runs and whether role-init reaped it
// by deadline.
func groupShimOrphan(deadline time.Time) int {
	fmt.Printf("group shim-group=%d\n", syscall.Getpgrp())
	initGroup, err := syscall.Getpgid(1)
	if err != nil {
		fmt.Printf("group error=read role-init's group: %v\n", err)
		return 1
	}
	fmt.Printf("group init-group=%d\n", initGroup)
	orphan, err := leaveOrphan("1")
	if err != nil {
		fmt.Printf("group error=%v\n", err)
		return 1
	}
	parent, group, _, err := procGroupStat(orphan)
	if err != nil {
		fmt.Printf("group error=read the orphan: %v\n", err)
		return 1
	}
	fmt.Printf("group orphan-parent=%d\n", parent)
	fmt.Printf("group orphan-group=%d\n", group)
	fmt.Printf("group orphan=%s\n", awaitReaped(orphan, deadline, procGroupStat))
	return 0
}

// groupShimHup runs the orphaned-by-exit control, then stops a member of its own group, leaves an
// orphan in the group for role-init to reap, and reports whether the member is still stopped
// afterwards and whether the stand-in itself received SIGHUP. Its waits for the control's member
// and for the orphan's reap give up at deadline.
func groupShimHup(deadline time.Time) int {
	hups := make(chan os.Signal, 4)
	signal.Notify(hups, syscall.SIGHUP)
	control, err := orphanedByExit(deadline)
	if err != nil {
		fmt.Printf("group error=the control: %v\n", err)
		return 1
	}
	fmt.Printf("group control-hup=%s\n", control)

	member := exec.Command("/bin/sh", "-c", "kill -STOP $$; exec /bin/sleep 600")
	if err := member.Start(); err != nil {
		fmt.Printf("group error=start the member: %v\n", err)
		return 1
	}
	pid := member.Process.Pid
	defer func() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		var status syscall.WaitStatus
		_, _ = syscall.Wait4(pid, &status, 0, nil)
	}()
	var status syscall.WaitStatus
	if got, err := syscall.Wait4(pid, &status, syscall.WUNTRACED, nil); err != nil || got != pid || !status.Stopped() {
		fmt.Printf("group error=the member did not stop: %v %v\n", err, status)
		return 1
	}
	orphan, err := leaveOrphan("0.2")
	if err != nil {
		fmt.Printf("group error=%v\n", err)
		return 1
	}
	fmt.Printf("group orphan=%s\n", awaitReaped(orphan, deadline, procGroupStat))
	// Long enough for a SIGHUP and SIGCONT the reap brought to have arrived.
	time.Sleep(500 * time.Millisecond)
	switch got, err := syscall.Wait4(pid, &status, syscall.WNOHANG|syscall.WUNTRACED|syscall.WCONTINUED, nil); {
	case err != nil:
		fmt.Printf("group member=%v\n", err)
	case got == 0:
		fmt.Println("group member=stopped")
	case status.Signaled():
		fmt.Printf("group member=ended by %v\n", status.Signal())
	case status.Continued():
		fmt.Println("group member=continued")
	default:
		fmt.Printf("group member=%v\n", status)
	}
	select {
	case <-hups:
		fmt.Println("group shim-hup=yes")
	default:
		fmt.Println("group shim-hup=no")
	}
	return 0
}

// groupShimStop is a shim that a stop reaches: it leaves a descendant that removes a file of its
// own when it is signalled, says it is ready once that descendant's trap is in place, and on its
// first SIGTERM saves for 300 ms (writes /tmp/saved), counts every SIGTERM it got by then and a
// little after, and exits 0. Its waits for the descendant's trap and for the SIGTERM give up at
// deadline; the save and the count after it are spans of the stop row's claim.
func groupShimStop(deadline time.Time) int {
	terms := make(chan os.Signal, 8)
	signal.Notify(terms, syscall.SIGTERM)
	descendant := exec.Command("/bin/sh", "-c", `/bin/sleep 600 &
sleeper=$!
trap 'kill $sleeper 2>/dev/null; rm -f /tmp/descendant; exit 0' TERM
printf alive > /tmp/descendant
wait $sleeper`)
	if err := descendant.Start(); err != nil {
		fmt.Printf("group error=start the descendant: %v\n", err)
		return 1
	}
	never := make(chan struct{})
	if !awaitPath("/tmp/descendant", never, deadline) {
		fmt.Println("group error=the descendant never set its trap")
		return 1
	}
	if err := os.WriteFile("/tmp/ready", nil, 0o600); err != nil {
		fmt.Printf("group error=%v\n", err)
		return 1
	}
	select {
	case <-terms:
	case <-time.After(time.Until(deadline)):
		fmt.Println("group error=no SIGTERM came")
		return 1
	}
	count := 1
	time.Sleep(300 * time.Millisecond)
	if err := os.WriteFile("/tmp/saved", []byte("saved"), 0o600); err != nil {
		fmt.Printf("group error=%v\n", err)
		return 1
	}
	for late := time.After(200 * time.Millisecond); ; {
		select {
		case <-terms:
			count++
			continue
		case <-late:
		}
		break
	}
	fmt.Printf("group sigterms=%d\n", count)
	return 0
}

// groupShimHang is a shim that never ends on its own: it says it is ready (writes /tmp/ready) and
// then catches and drops SIGTERM, SIGINT and SIGHUP, so only the end of its PID namespace ends it,
// or, for a stand-in a broken test leaves behind, its own -test.timeout (runRoleGroupStage), which
// ends after every wait of the case has given up. It waits for no fact, so it has no bound of its
// own: one at or before the case's deadline would end role-init, in the plant that drops
// CLONE_NEWPID from roleStageAttr, before TestAStageWhoseHangGuardFiresLeavesNoRoleInitBehind gave
// up on it, and pass that plant. The goroutine signal.Notify starts keeps the Go runtime from
// taking the endless receive for a deadlock under -timeout 0, which a bare select {} would be
// taken for at once.
func groupShimHang() int {
	caught := make(chan os.Signal, 1)
	signal.Notify(caught, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	if err := os.WriteFile("/tmp/ready", nil, 0o600); err != nil {
		fmt.Printf("group error=%v\n", err)
		return 1
	}
	for range caught {
	}
	return 0
}

// orphanedByExit is the positive control: a process in a session of its own starts a group leader,
// whose member stops itself; the leader then exits, so the member's parent becomes role-init, in
// another session, and the leader's exit orphans the group with a stopped member, which every
// kernel answers with SIGHUP and SIGCONT to the group. It answers "yes" when the member then ends
// (its SIGHUP's default action) and "no" when it is still stopped at deadline (awaitHungUp).
func orphanedByExit(deadline time.Time) (string, error) {
	file := "/tmp/control-member"
	session := exec.Command(stageSelf, "-test.run=^TestRoleGroupShimHelper$")
	session.Env = append(os.Environ(), roleGroupShimEnv+"=session", roleGroupControlEnv+"="+file)
	session.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if out, err := session.CombinedOutput(); err != nil {
		return "", fmt.Errorf("the session: %v: %s", err, out)
	}
	spelled, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	member, err := strconv.Atoi(strings.TrimSpace(string(spelled)))
	if err != nil {
		return "", fmt.Errorf("the leader wrote %q, not its member's pid", spelled)
	}
	return awaitHungUp(member, deadline, procGroupStat)
}

// awaitHungUp waits, until deadline, for the control's stopped member to end, reading its stat
// through stat as awaitReaped does: "yes" once it is gone from /proc (procGone) or a zombie, ended
// by its SIGHUP's default action, "no, still <state>" when it is still there at deadline, at which
// it kills the member, and the read's own error when the read fails otherwise.
func awaitHungUp(member int, deadline time.Time, stat procStatRead) (string, error) {
	var state string
	var err error
	testwait.Holds(time.Until(deadline), testwait.Poll, func() bool {
		_, _, state, err = stat(member)
		return err != nil || state == "Z"
	})
	switch {
	case procGone(err) || err == nil && state == "Z":
		return "yes", nil
	case err != nil:
		return "", err
	}
	_ = syscall.Kill(member, syscall.SIGKILL)
	return "no, still " + state, nil
}

// groupControlSession is the control's session process: it starts the group leader and waits
// for it.
func groupControlSession() int {
	leader := exec.Command(stageSelf, "-test.run=^TestRoleGroupShimHelper$")
	leader.Env = append(os.Environ(), roleGroupShimEnv+"=leader")
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	leader.Stdout, leader.Stderr = os.Stdout, os.Stderr
	if err := leader.Run(); err != nil {
		fmt.Println("session:", err)
		return 1
	}
	return 0
}

// groupControlLeader is the control's group leader: it starts a member that stops itself, waits
// until it has, writes its pid to the control's file and exits, which orphans the group.
func groupControlLeader() int {
	member := exec.Command("/bin/sh", "-c", "kill -STOP $$; exec /bin/sleep 600")
	if err := member.Start(); err != nil {
		fmt.Println("leader:", err)
		return 1
	}
	var status syscall.WaitStatus
	if got, err := syscall.Wait4(member.Process.Pid, &status, syscall.WUNTRACED, nil); err != nil || got != member.Process.Pid || !status.Stopped() {
		fmt.Println("leader: the member did not stop:", err, status)
		return 1
	}
	if err := os.WriteFile(os.Getenv(roleGroupControlEnv), []byte(strconv.Itoa(member.Process.Pid)), 0o600); err != nil {
		fmt.Println("leader:", err)
		return 1
	}
	return 0
}

// leaveOrphan starts a shell that starts `sleep <seconds>` in the background and exits, so the
// sleep is orphaned while it runs, and answers the sleep's pid once the shell is gone.
func leaveOrphan(seconds string) (int, error) {
	var out bytes.Buffer
	shell := exec.Command("/bin/sh", "-c", "/bin/sleep "+seconds+" </dev/null >/dev/null 2>&1 & echo $!")
	shell.Stdout = &out
	if err := shell.Run(); err != nil {
		return 0, fmt.Errorf("the shell that leaves the orphan: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil {
		return 0, fmt.Errorf("the shell printed %q, not the orphan's pid", out.String())
	}
	return pid, nil
}

// A process whose stat read answers ESRCH is gone, as one whose /proc entry is not there is: its
// parent reaped it between the open of /proc/<pid>/stat and the read, which the kernel answers
// with ESRCH for a task that has left (proc_single_show). Run 46196800765 read just that for the
// orphan role-init had reaped (`read /proc/21/stat: no such process`), and awaitReaped answered
// the error in place of "reaped". Each wait of this file that judges a process gone reads both as
// gone, awaitReaped as reaped and the orphaned-by-exit control's as hung up, and any other error
// as itself. The reads stand in for os.ReadFile's errors, so no process has to be reaped at that
// moment for the row to see it.
func TestAProcessReapedBetweenTheOpenAndTheReadOfItsStatIsGone(t *testing.T) {
	t.Parallel()
	// Past PID_MAX_LIMIT (1<<22), so no process has it: the reads below never reach /proc, and the
	// kill awaitHungUp sends a member still there at its deadline, which no read here reaches,
	// could reach no process either.
	const pid = 1<<22 + 1
	stat := "/proc/" + strconv.Itoa(pid) + "/stat"
	refused := &fs.PathError{Op: "open", Path: stat, Err: syscall.EACCES}
	for _, tc := range []struct {
		name           string
		err            error
		reaped, hungUp string
		hungUpErr      error
	}{
		{"reaped between the open and the read", &fs.PathError{Op: "read", Path: stat, Err: syscall.ESRCH}, "reaped", "yes", nil},
		{"gone before the open", &fs.PathError{Op: "open", Path: stat, Err: syscall.ENOENT}, "reaped", "yes", nil},
		{"refused", refused, refused.Error(), "", refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(int) (int, int, string, error) { return 0, 0, "", tc.err }
			deadline := time.Now().Add(beforeDeadline(t))
			if got := awaitReaped(pid, deadline, read); got != tc.reaped {
				t.Errorf("awaitReaped of a process whose stat read answers %q = %q, want %q", tc.err, got, tc.reaped)
			}
			if got, err := awaitHungUp(pid, deadline, read); got != tc.hungUp || !errors.Is(err, tc.hungUpErr) {
				t.Errorf("awaitHungUp of a process whose stat read answers %q = %q, %v, want %q, %v", tc.err, got, err, tc.hungUp, tc.hungUpErr)
			}
		})
	}
}

// procStatRead is how a wait of this file reads a process's parent, group and state:
// procGroupStat, but in TestAProcessReapedBetweenTheOpenAndTheReadOfItsStatIsGone, whose reads
// answer what the kernel answers for a process that is gone.
type procStatRead func(pid int) (parent, group int, state string, err error)

// awaitReaped waits, until deadline, for pid to leave /proc, reading its stat through stat:
// "reaped" once it has (procGone), "zombie" when it is still there at deadline, exited and
// unreaped, "running" when it has not ended by then, and the read's own error when the read fails
// otherwise. It polls because nothing tells a process that a parent other than itself reaped
// another process: a pidfd reports the exit, not the reap, so the absence from /proc is read.
func awaitReaped(pid int, deadline time.Time, stat procStatRead) string {
	var state string
	var err error
	testwait.Holds(time.Until(deadline), testwait.Poll, func() bool {
		_, _, state, err = stat(pid)
		return err != nil
	})
	switch {
	case procGone(err):
		return "reaped"
	case err != nil:
		return err.Error()
	case state == "Z":
		return "zombie"
	}
	return "running"
}

// procGone says whether err, from a read of /proc/<pid>/stat, says pid is gone: ENOENT when there
// is no /proc/<pid> to open, and ESRCH when its parent reaped it between the open and the read,
// which the kernel answers for a task that has left (proc_single_show).
func procGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

// procGroupStat reads pid's parent, process group and state from the /proc the caller sees.
func procGroupStat(pid int) (parent, group int, state string, err error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, 0, "", err
	}
	end := bytes.LastIndexByte(stat, ')')
	fields := strings.Fields(string(stat[end+1:]))
	if end < 0 || len(fields) < 3 {
		return 0, 0, "", fmt.Errorf("an unreadable stat for %d: %q", pid, stat)
	}
	parent, _ = strconv.Atoi(fields[1])
	group, _ = strconv.Atoi(fields[2])
	return parent, group, fields[0], nil
}
