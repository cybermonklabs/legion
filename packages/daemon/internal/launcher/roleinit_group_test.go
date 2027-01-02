//go:build linux

package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

const (
	roleGroupStageEnv   = "LEGION_ROLE_INIT_TEST_GROUP_STAGE"
	roleGroupShimEnv    = "LEGION_ROLE_INIT_TEST_GROUP_SHIM"
	roleGroupControlEnv = "LEGION_ROLE_INIT_TEST_GROUP_CONTROL"
)

func init() {
	helperChildVariables = append(helperChildVariables, roleGroupStageEnv, roleGroupShimEnv)
}

type roleGroupPlan struct {
	Dir      string
	Case     string
	Stop     bool
	Hang     bool
	Deadline time.Time
}

func roleStageAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
}

func stageOwnProc() error {
	if os.Getpid() != 1 {
		return nil
	}
	if err := mountProc("/proc"); err != nil {
		return fmt.Errorf("mount the stage's own /proc: %w", err)
	}
	return nil
}

func TestAStageWhoseHangGuardFiresLeavesNoRoleInitBehind(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	plan := roleGroupPlan{Dir: stageMountPoint(t), Case: "hang", Hang: true, Deadline: time.Now().Add(waitBound(t))}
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
		gone := awaitReaped(roleInit, time.Now().Add(cleanupBound(t)), procGroupStat)
		t.Fatalf("role-init (pid %d) is %q at the case's deadline, %s, after the hang guard killed its stage, want gone with the stage's PID namespace; killed it by that pid: %s",
			roleInit, state, plan.Deadline.UTC().Format(time.RFC3339Nano), gone)
	}
}

func onlyChildOf(parent int) (int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, err
	}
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

func roleGroupReport(t *testing.T, plan roleGroupPlan) (map[string]string, string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	plan.Deadline = time.Now().Add(waitBound(t))
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(self, reentry(t, "TestRoleGroupStageHelper")...)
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

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestRoleGroupStageHelper(t *testing.T) {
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
	const role = "group"
	cfg := RoleInitConfig{
		RolesDir: filepath.Join(plan.Dir, "roles"), Role: role, Generation: 1,
		Home: filepath.Join(plan.Dir, "home"), HomeMounts: filepath.Join(plan.Dir, "home-mounts"),
		FixedRoot: filepath.Join(plan.Dir, "fixed"), TempDir: filepath.Join(plan.Dir, "role-tmp"), HomeLayers: filepath.Join(plan.Dir, "role-homes", "pod"),
		Argv:   append([]string{stageSelf}, reentry(t, "TestRoleGroupShimHelper")...),
		launch: roleInitHelperLaunch(t, stageSelf),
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
	tmp := filepath.Join(cfg.TempDir, role, "tmp")
	process, err := newRoleProcess(cfg, append(os.Environ(), roleGroupShimEnv+"="+plan.Case), os.Stdout, os.Stderr)
	if err != nil {
		return err
	}
	if err := process.start(); err != nil {
		return err
	}
	staged := running(t, role, process)
	if plan.Stop {
		if !awaitPath(filepath.Join(tmp, "ready"), staged.ended, plan.Deadline) {
			return errors.New("the stand-in shim never said it was ready to be stopped")
		}
		if err := process.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return fmt.Errorf("stop role-init: %w", err)
		}
		killed := "no"
		select {
		case <-staged.ended:
		case <-time.After(time.Until(plan.Deadline)):
			killed = "yes"
			_ = process.cmd.Process.Kill()
			<-staged.ended
		}
		fmt.Printf("group killed=%s\n", killed)
	}
	if plan.Hang {
		if !awaitPath(filepath.Join(tmp, "ready"), staged.ended, plan.Deadline) {
			return errors.New("the stand-in shim never said it was ready to hang")
		}
		fmt.Println("group hanging=yes")
	}
	staged.finish()
	fmt.Printf("group saved=%s\n", presence(filepath.Join(tmp, "saved")))
	fmt.Printf("group descendant=%s\n", presence(filepath.Join(tmp, "descendant")))
	return nil
}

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

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestRoleGroupShimHelper(t *testing.T) {
	var code int
	switch mode := os.Getenv(roleGroupShimEnv); mode {
	case "":
		return
	case "orphan":
		code = groupShimOrphan(time.Now().Add(waitBound(t)))
	case "hup":
		code = groupShimHup(time.Now().Add(waitBound(t)))
	case "stop":
		code = groupShimStop(time.Now().Add(waitBound(t)))
	case "hang":
		code = groupShimHang()
	case "session":
		code = groupControlSession()
	case "leader":
		code = groupControlLeader()
	default:
		if number, ok := strings.CutPrefix(mode, "signal:"); ok {
			if sig, err := strconv.Atoi(number); err == nil {
				code = groupShimSignal(syscall.Signal(sig), time.Now().Add(waitBound(t)))
				break
			}
		}
		fmt.Printf("group error=no stand-in mode %q\n", mode)
		code = 2
	}
	os.Exit(code)
}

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

func TestAProcessReapedBetweenTheOpenAndTheReadOfItsStatIsGone(t *testing.T) {
	t.Parallel()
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
			deadline := time.Now().Add(waitBound(t))
			if got := awaitReaped(pid, deadline, read); got != tc.reaped {
				t.Errorf("awaitReaped of a process whose stat read answers %q = %q, want %q", tc.err, got, tc.reaped)
			}
			if got, err := awaitHungUp(pid, deadline, read); got != tc.hungUp || !errors.Is(err, tc.hungUpErr) {
				t.Errorf("awaitHungUp of a process whose stat read answers %q = %q, %v, want %q, %v", tc.err, got, err, tc.hungUp, tc.hungUpErr)
			}
		})
	}
}

type procStatRead func(pid int) (parent, group int, state string, err error)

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

func procGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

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
