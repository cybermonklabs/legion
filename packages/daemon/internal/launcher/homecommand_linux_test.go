//go:build linux

package launcher

import (
	"context"
	"crypto/rand"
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
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

const roleShimEnv = "LEGION_LAUNCHER_TEST_ROLE_SHIM"

const (
	restEnv   = "LEGION_LAUNCHER_TEST_REST"
	insideEnv = "LEGION_LAUNCHER_TEST_INSIDE"
	takeEnv   = "LEGION_LAUNCHER_TEST_TAKE"
	groupEnv  = "LEGION_LAUNCHER_TEST_GROUP"
)

func init() {
	mainHelpers[roleShimEnv] = roleShimWithoutMounts
	mainHelpers[restEnv] = endsTheRestBesideTwoDeadChildren
	mainHelpers[insideEnv] = endsTheRestInAnotherUserNamespace
	mainHelpers[takeEnv] = waitsForAParentDuringAKill
	mainHelpers[groupEnv] = endsItsChildrenWhenAsked
}

func endsItsChildrenWhenAsked() {
	child, companion := exec.Command("/bin/sleep", "600"), exec.Command("/bin/sleep", "600")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	parent := exec.Command("/bin/bash", "-c", "set -m; sleep 20 & echo $!; wait")
	said, err := parent.StdoutPipe()
	if err := errors.Join(err, child.Start(), companion.Start(), parent.Start()); err != nil {
		fmt.Println(err)
		return
	}
	var grandchild int
	if _, err := fmt.Fscan(said, &grandchild); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(child.Process.Pid, grandchild)
	_, _ = io.Copy(io.Discard, os.Stdin)
	fmt.Println(killDescendants(os.Getpid()))
}

func endsTheRestBesideTwoDeadChildren() {
	orphan, program, neighbour := exec.Command("/bin/true"), exec.Command("/bin/true"), exec.Command("/bin/sleep", "600")
	neighbour.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	other, err := os.Open(os.DevNull)
	err = errors.Join(err, neighbour.Start())
	orphan.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: neighbour.Process.Pid}
	err = errors.Join(err, orphan.Start(), program.Start())
	for _, dead := range []*exec.Cmd{orphan, program} {
		err = errors.Join(err, unix.Waitid(unix.P_PID, dead.Process.Pid, nil, unix.WEXITED|unix.WNOWAIT, nil))
	}
	err = errors.Join(err, (&homeParent{user: other, line: other}).endRest(program.Process.Pid))
	_, taken := syscall.Wait4(orphan.Process.Pid, nil, syscall.WNOHANG, nil)
	_, kept := syscall.Wait4(program.Process.Pid, nil, syscall.WNOHANG, nil)
	dead, gone := syscall.Wait4(neighbour.Process.Pid, nil, syscall.WNOHANG, nil)
	_ = neighbour.Process.Kill()
	fmt.Printf("%v; the orphan: %v; the program: %v; the neighbour of the orphan runs: %t", err, taken, kept, dead == 0 && gone == nil)
}

func endsTheRestInAnotherUserNamespace() {
	rest, neighbour := exec.Command("/bin/sleep", "600"), exec.Command("/bin/sleep", "5")
	attr, err := roleNamespaceAttr(true)
	rest.SysProcAttr = attr
	err = errors.Join(err, rest.Start())
	neighbour.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: rest.Process.Pid}
	user, opened := holdRoleNamespace(rest.Process.Pid)
	err = errors.Join(err, opened, neighbour.Start())
	err = errors.Join(err, (&homeParent{user: user, line: user}).endRest(neighbour.Process.Pid))
	fmt.Printf("%v; the neighbour of the rest: %v", err, neighbour.Wait())
}

func waitsForAParentDuringAKill() {
	parent, waited := &homeParent{cmd: exec.Command("/bin/true")}, make(chan struct{})
	err := parent.cmd.Start()
	pid := parent.cmd.Process.Pid
	err = errors.Join(err, unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOWAIT, nil))
	taken := errors.New("the kill did not come to the parent")
	_, failed := reapDescendants(os.Getpid(), func(int) {
		go func() {
			_ = parent.wait()
			close(waited)
		}()
		time.Sleep(200 * time.Millisecond)
		taken = unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil)
	})
	<-waited
	fmt.Printf("%v; the look for the dead parent: %v", errors.Join(err, failed), taken)
}

func holdsStarts(rig string) (release func()) {
	var once sync.Once
	held := make(chan struct{})
	go func() {
		for _, err := os.Stat(filepath.Join(rig, "holds-starts")); err != nil; _, err = os.Stat(filepath.Join(rig, "holds-starts")) {
			time.Sleep(10 * time.Millisecond)
		}
		syscall.ForkLock.RLock()
		close(held)
		_ = os.WriteFile(filepath.Join(rig, "held"), []byte("held\n"), 0o600)
		time.Sleep(time.Second)
		once.Do(syscall.ForkLock.RUnlock)
	}()
	return func() {
		select {
		case <-held:
			once.Do(syscall.ForkLock.RUnlock)
			time.Sleep(200 * time.Millisecond)
		default:
		}
	}
}

func roleShimWithoutMounts() {
	var cfg RoleInitConfig
	err := errors.Join(json.Unmarshal([]byte(os.Getenv(roleShimEnv)), &cfg), adoptOrphans())
	if err == nil {
		cfg.Stdout, cfg.Stderr = os.Stdout, os.Stderr
		syscall.CloseOnExec(cfg.StatusFD)
		exits := make(chan os.Signal, 1)
		signal.Notify(exits, syscall.SIGCHLD)
		stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer cancel()
		release := holdsStarts(os.Getenv("RIG"))
		err = runRoleShim(stop, cfg, exits)
		release()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "role-init:", err)
		os.Exit(1)
	}
}

const (
	pidNamespaceForm = "PID namespace"
	microVMForm      = "microVM"
	processesForm    = "processes of a microVM"
)

func inEachForm(t *testing.T, forms []string, test func(t *testing.T, form string)) {
	for _, form := range forms {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			test(t, form)
		})
	}
}

var (
	formsWithAHome = []string{pidNamespaceForm, microVMForm}
	allForms       = []string{pidNamespaceForm, microVMForm, processesForm}
)

const homeTick = `tick() { while :; do echo x >>"$RIG/$1"; sleep 0.05; done; }; export -f tick; `

const homeAgent = `
( setsid bash -c 'tick agent-orphan & exit' "$TAG-agent" & )
while [ ! -e "$RIG/agent-ends" ]; do
	echo x >>"$RIG/agent"
	if [ -e "$RIG/agent-kills" ]; then
		for p in /proc/[0-9]*; do
			if grep -qx "PPid:[[:space:]]*$PPID" $p/status && tr '\0' '\n' <$p/cmdline | grep -qx ` + HomeCommandSubcommand + `; then
				readlink $p/fd/3 >>"$RIG/agent-saw"
				kill -$(cat "$RIG/agent-kills") ${p#/proc/}
			fi
		done 2>/dev/null
		rm "$RIG/agent-kills"
	fi
	sleep 0.05
done`

const roleOfManyProcesses = `
hands() { echo x >>"$RIG/role-hands" || return; hands & }
( hands ) </dev/null >/dev/null 2>&1
setsid bash -c 'tick role-session' "$TAG-agent" &
( setsid bash -c 'trap "" TERM HUP INT QUIT; ( tick role-deaf & ) & exit' "$TAG-agent" & )
while [ ! -e "$RIG/agent-ends" ]; do sleep 0.02; done`

const homeCommandOfManyProcesses = homeTick + `
tick plain &
setsid bash -c 'tick session' "$TAG-command" &
( setsid bash -c 'tick twice & exit' "$TAG-command" & )
( setsid bash -c 'trap "" TERM HUP INT QUIT; ( tick deaf & ) & exit' "$TAG-command" & )
( unshare -U bash -c 'tick nested & exit' "$TAG-nested" 2>/dev/null || touch "$RIG/no-nested" ) &
passes() { echo x >>"$RIG/passes"; sleep 0.01; passes & }
( passes ) </dev/null >/dev/null 2>&1
echo said
while [ ! -e "$RIG/shell-ends" ]; do sleep 0.02; done
exit 7`

const homeCommandWithADeafProcessInItsOwnUserNamespace = homeTick + `
( setsid unshare -U bash -c 'trap "" TERM; tick nested' "$TAG-nested" </dev/null >/dev/null 2>&1 || touch "$RIG/no-nested" ) &
while :; do sleep 0.02; done`

type homeRig struct {
	*testing.T
	m               *manager
	process         *roleProcess
	id              string
	home            string
	inside, outside string
	ended           chan struct{}
}

func newHomeRig(t *testing.T, form, program string) *homeRig {
	t.Helper()
	r := &homeRig{T: t, id: rand.Text(), ended: make(chan struct{})}
	if form == processesForm {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		r.inside = t.TempDir()
		r.outside = r.inside
		r.m = &manager{
			role: "a", namespaced: true, guard: &pidGuard{}, log: &roleLog{stdout: &lockedBuffer{}, stderr: &lockedBuffer{}},
			cfg: Config{MicroVM: true, roleInitLaunch: func(cfg RoleInitConfig) ([]string, []string, error) {
				body, err := json.Marshal(cfg)
				return []string{self}, []string{roleShimEnv + "=" + string(body)}, err
			}},
		}
	} else {
		rig := newRoleCommandRig(t)
		rig.m.cfg.MicroVM = form == microVMForm
		r.m, r.home, r.inside, r.outside = rig.m, rig.cover.Home, rig.stateDir(), rig.roleState("")
	}
	process, err := r.m.command(shimwire.LauncherStart{Generation: 5, Argv: []string{"/bin/bash", "-c", homeTick + program, r.id + "-agent"}}, r.environment(), false)
	if err != nil {
		t.Fatal(err)
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	process.cmd.ExtraFiles = append(process.cmd.ExtraFiles, null)
	if err := errors.Join(process.start(), null.Close()); err != nil {
		t.Fatal(err)
	}
	r.process = process
	r.m.child = &child{
		generation: 5, pid: process.cmd.Process.Pid, process: process.cmd.Process, status: process.status, output: process.output,
		unproven: make(chan struct{}), done: make(chan struct{}),
	}
	go func() {
		_, _ = io.ReadAll(process.status)
		_ = process.cmd.Wait()
		close(r.ended)
	}()
	t.Cleanup(func() {
		r.touch("agent-ends")
		r.untilTheRoleEnded()
		_ = process.status.Close()
		if t.Failed() {
			t.Logf("the launcher's log: %s", r.m.log.stderr.(*lockedBuffer).String())
		}
	})
	return r
}

func (r *homeRig) environment() []string {
	return append(os.Environ(), "RIG="+r.inside, "TAG="+r.id, "ROLE_HOME="+r.home)
}

func (r *homeRig) untilTheRoleEnded() {
	r.Helper()
	select {
	case <-r.ended:
	case <-time.After(waitBound(r.T)):
		_ = r.process.cmd.Process.Kill()
		r.Error("role-init did not end")
	}
}

func (r *homeRig) touch(name string) { r.write(name, "") }

func (r *homeRig) write(name, text string) {
	r.Helper()
	whole := filepath.Join(r.outside, name)
	if err := errors.Join(os.WriteFile(whole+".new", []byte(text), 0o600), os.Rename(whole+".new", whole)); err != nil {
		r.Error(err)
	}
}

func (r *homeRig) has(name string) bool {
	_, err := os.Stat(filepath.Join(r.outside, name))
	return err == nil
}

func (r *homeRig) size(name string) int64 {
	info, err := os.Stat(filepath.Join(r.outside, name))
	if err != nil {
		return 0
	}
	return info.Size()
}

func (r *homeRig) grow(names ...string) {
	r.Helper()
	for _, name := range names {
		before := r.size(name)
		testwait.Eventually(r.T, "the file "+name+" to grow", func() bool { return r.size(name) > before })
	}
}

func (r *homeRig) processesOf(who string) (pids []int) {
	r.Helper()
	all, err := procPIDs("/proc")
	if err != nil {
		r.Fatal(err)
	}
	for _, pid := range all {
		if hasArgument(pid, r.id+"-"+who) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func hasArgument(pid int, argument string) bool {
	line, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	return slices.Contains(strings.Split(string(line), "\x00"), argument)
}

func (r *homeRig) parentOfTheCommand() int {
	r.Helper()
	for _, pid := range r.processesOf("command") {
		if _, parent, _, _, ok, _ := readStat("/proc", pid); ok && hasArgument(parent, HomeCommandSubcommand) {
			return parent
		}
	}
	r.Fatal("no process of the command has the parent that ends it")
	return 0
}

type homeRun struct {
	cancel context.CancelFunc
	heard  *heardOutput
	ended  chan error
}

type slowOutput struct{ heard *heardOutput }

func (o slowOutput) Write(text []byte) (int, error) {
	time.Sleep(50 * time.Millisecond)
	return o.heard.Write(text)
}

func (r *homeRig) runs(line string) *homeRun {
	return r.runsProgram(agentrun.Command{Argv: []string{"/bin/bash", "-c", line, r.id + "-command"}, Environment: r.environment(), Directory: "/"})
}

func (r *homeRig) runsProgram(command agentrun.Command) *homeRun {
	r.Helper()
	ctx, cancel := context.WithTimeout(r.Context(), waitBound(r.T))
	run := &homeRun{cancel: cancel, heard: &heardOutput{}, ended: make(chan error, 1)}
	r.Cleanup(cancel)
	command.Output, command.InHome = slowOutput{run.heard}, true
	host := &agentHost{m: r.m, generation: 5, active: r.m.child}
	go func() { run.ended <- host.Run(ctx, command) }()
	return run
}

func (r *homeRig) runsManyProcesses() *homeRun {
	r.Helper()
	run := r.runs(homeCommandOfManyProcesses)
	r.untilManyRun()
	testwait.Eventually(r.T, "the command to speak", func() bool { return run.heard.String() == "said\n" })
	return run
}

func (r *homeRig) untilManyRun() {
	r.Helper()
	r.grow("plain", "session", "twice", "deaf", "passes", "agent", "agent-orphan")
	testwait.Eventually(r.T, "the process in another user namespace", func() bool { return r.size("nested") > 0 || r.has("no-nested") })
	if r.has("no-nested") {
		r.Log("this kernel gives the command no user namespace, so no process of it is in one")
	}
	if len(r.processesOf("command")) < 5 {
		r.Fatalf("the command has the processes %v, want at least five", r.processesOf("command"))
	}
}

var filesOfManyProcesses = []string{"plain", "session", "twice", "deaf", "passes", "nested"}

func (r *homeRig) nothingLeft(files ...string) {
	r.Helper()
	if slices.Contains(files, "nested") {
		r.nothingLeftOf("nested")
	}
	r.nothingLeftOf("command", files...)
}

func (r *homeRig) nothingLeftOf(who string, files ...string) {
	r.Helper()
	if left := r.processesOf(who); len(left) > 0 {
		r.Errorf("the processes %v of the %s still run", left, who)
	}
	sizes := func() (all []int64) {
		for _, name := range files {
			all = append(all, r.size(name))
		}
		return all
	}
	before := sizes()
	time.Sleep(200 * time.Millisecond)
	if after := sizes(); !slices.Equal(before, after) {
		r.Errorf("the files %v of the %s grew from %v to %v after its end", files, who, before, after)
	}
}

func (r *homeRig) ends(run *homeRun) error {
	r.Helper()
	return testwait.Receive(r.T, "the end of the command", run.ended)
}

func endedWith(err error) string {
	exit := &agentrun.ExitError{}
	switch {
	case err == nil:
		return "exit 0"
	case errors.As(err, &exit):
		return fmt.Sprint("exit ", exit.Code)
	case errors.Is(err, context.Canceled):
		return "closing"
	case errors.Is(err, agentrun.ErrEndUnknown):
		return "unknown"
	}
	return err.Error()
}

func lineOfTheParent(pid int) (string, error) {
	line, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", pid, roleStatusFD))
	if !errors.Is(err, fs.ErrPermission) {
		return line, err
	}
	process, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return "", fmt.Errorf("pidfd_open: %w", err)
	}
	defer func() { _ = unix.Close(process) }()
	held, err := unix.PidfdGetfd(process, roleStatusFD, 0)
	if err != nil {
		return "", fmt.Errorf("pidfd_getfd: %w", err)
	}
	defer func() { _ = unix.Close(held) }()
	return os.Readlink(fmt.Sprintf("/proc/self/fd/%d", held))
}

func TestACommandOfAClientSharesTheHomeOfTheAgent(t *testing.T) {
	t.Parallel()
	inEachForm(t, formsWithAHome, func(t *testing.T, form string) {
		const facts = `facts() {
	id -u; id -g; for n in mnt pid ipc net uts; do readlink /proc/self/ns/$n; done
	local p=$BASHPID; for ((n = 3; n < 40; n++)); do [ ! -e /proc/$p/fd/$n ] || echo "descriptor $n: $(readlink /proc/$p/fd/$n)"; done
}; `
		r := newHomeRig(t, form, facts+`
echo agent >"$ROLE_HOME/from-agent"
( exec >"$RIG/agent-facts"; facts )
until [ -s "$ROLE_HOME/from-command" ]; do sleep 0.02; done
cat "$ROLE_HOME/from-command" >"$RIG/agent-read"
`+homeAgent)
		testwait.Eventually(t, "the agent to look at itself", func() bool { return r.size("agent-facts") > 0 })
		run := r.runs(facts + `
cat "$ROLE_HOME/from-agent"
echo command >"$ROLE_HOME/from-command"
( exec >"$RIG/command-facts"; facts )
if readlink /proc/$PPID/fd/3 >/dev/null; then echo open; else echo hidden; fi
until [ -e "$RIG/looked" ]; do sleep 0.02; done`)
		testwait.Eventually(t, "the agent to read what the command wrote", func() bool { return r.size("agent-read") > 0 })
		testwait.Eventually(t, "the command to look at itself", func() bool { return strings.Count(run.heard.String(), "\n") == 2 })
		parent := r.parentOfTheCommand()
		if line, err := lineOfTheParent(parent); err != nil || !strings.HasPrefix(line, "socket:") {
			t.Errorf("the parent of the command, %d, holds %q (%v), want its line to the launcher", parent, line, err)
		}
		r.touch("looked")
		if got := endedWith(r.ends(run)); got != "exit 0" || run.heard.String() != "agent\nhidden\n" {
			t.Errorf("the command ended with %s and printed %q, want exit 0, what the agent wrote and a hidden line", got, run.heard)
		}
		read := map[string]string{}
		for _, name := range []string{"agent-read", "agent-facts", "command-facts"} {
			body, err := os.ReadFile(filepath.Join(r.outside, name))
			if err != nil {
				t.Fatal(err)
			}
			read[name] = string(body)
		}
		if read["agent-read"] != "command\n" {
			t.Errorf("the agent read %q, want what the command wrote", read["agent-read"])
		}
		if read["agent-facts"] != read["command-facts"] || strings.Count(read["agent-facts"], "\n") != 7 {
			t.Errorf("the agent has\n%s\nand the command\n%s\nwant the same user and namespaces, and no descriptor", read["agent-facts"], read["command-facts"])
		}

		given := []string{"HOME=" + r.home, "KEPT=1", "PATH=/usr/bin:/bin"}
		if err := r.ends(r.runsProgram(agentrun.Command{Argv: []string{"/usr/bin/touch", "made-here"}, Environment: given, Directory: r.inside})); err != nil {
			t.Errorf("a command in %s ended with %v", r.inside, err)
		}
		if _, err := os.Stat(filepath.Join(r.outside, "made-here")); err != nil {
			t.Errorf("the command did not run in its directory: %v", err)
		}
		shows := r.runsProgram(agentrun.Command{Argv: []string{"/usr/bin/env"}, Environment: given, Directory: "/"})
		if err := r.ends(shows); err != nil || shows.heard.String() != strings.Join(given, "\n")+"\n" {
			t.Errorf("the command has the environment %q (%v), want %q", shows.heard, err, given)
		}
	})
}

func TestACommandOfAClientEndsWithAllItsProcesses(t *testing.T) {
	t.Parallel()
	inEachForm(t, allForms, func(t *testing.T, form string) {
		for name, tc := range map[string]struct {
			end  func(r *homeRig, run *homeRun)
			want string
		}{
			"with its own shell":                  {func(r *homeRig, _ *homeRun) { r.touch("shell-ends") }, "exit 7"},
			"with its context":                    {func(_ *homeRig, run *homeRun) { run.cancel() }, "closing"},
			"with the commands of its generation": {func(r *homeRig, _ *homeRun) { r.m.endRoleCommands(5) }, "closing"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newHomeRig(t, form, homeAgent)
				run := r.runsManyProcesses()
				tc.end(r, run)
				if got := endedWith(r.ends(run)); got != tc.want {
					t.Errorf("the command ended with %s, want %s", got, tc.want)
				}
				r.nothingLeft(filesOfManyProcesses...)
				r.grow("agent", "agent-orphan")
			})
		}
	})
}

func TestACommandOfAClientEndsWithItsLauncher(t *testing.T) {
	t.Parallel()
	inEachForm(t, allForms, func(t *testing.T, form string) {
		r := newHomeRig(t, form, homeAgent)
		line, theirs, err := rolePair()
		if err != nil {
			t.Fatal(err)
		}
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = read.Close() }()
		if !roleInitTakes(r.m.child.status, unix.UnixRights(int(theirs.Fd()), int(write.Fd()), int(write.Fd()))) {
			t.Fatal("role-init takes no command")
		}
		_, _ = theirs.Close(), write.Close()
		if err := json.NewEncoder(line).Encode(homeCommand{Argv: []string{"/bin/bash", "-c", homeCommandOfManyProcesses, r.id + "-command"}, Env: r.environment(), Directory: "/"}); err != nil {
			t.Fatal(err)
		}
		r.untilManyRun()
		parent := r.parentOfTheCommand()
		_, _ = line.Close(), r.process.status.Close()
		testwait.Eventually(t, "the parent of the command to end", func() bool {
			_, _, _, _, runs, err := readStat("/proc", parent)
			return err == nil && !runs
		})
		r.nothingLeft(filesOfManyProcesses...)
		r.grow("agent", "agent-orphan")
	})
}

func TestTheRestOfACommandThatLostItsParentEnds(t *testing.T) {
	t.Parallel()
	inEachForm(t, allForms, func(t *testing.T, form string) {
		for name, signal := range map[string]string{"as the agent kills it": "KILL", "as the agent stops it": "STOP"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newHomeRig(t, form, homeAgent)
				run := r.runsManyProcesses()
				r.write("agent-kills", signal)
				if got := endedWith(r.ends(run)); got != "unknown" {
					t.Errorf("the command ended with %s, want unknown", got)
				}
				known := filesOfManyProcesses
				if !namesNamespaceParents(t) {
					known = slices.DeleteFunc(slices.Clone(known), func(file string) bool { return file == "nested" })
				}
				r.nothingLeft(known...)
				if r.size("agent-saw") != 0 {
					t.Error("the agent can read the line of the command to the launcher")
				}
				r.grow("agent", "agent-orphan")
				next := r.runs("echo next")
				if got := endedWith(r.ends(next)); got != "exit 0" || next.heard.String() != "next\n" {
					t.Errorf("the next command ended with %s and printed %q, want exit 0 and next", got, next.heard)
				}
				if err := r.process.cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				r.untilTheRoleEnded()
				r.nothingLeft(filesOfManyProcesses...)
			})
		}
	})
}

func TestACommandWhoseParentIsGoneAtItsLimitHasNoKnownEnd(t *testing.T) {
	t.Parallel()
	inEachForm(t, allForms, func(t *testing.T, form string) {
		r := newHomeRig(t, form, homeAgent)
		run := r.runs(homeTick + "\ntick runs")
		r.grow("runs")
		role := r.process.cmd.Process
		err := role.Signal(syscall.SIGSTOP)
		err = errors.Join(err, syscall.Kill(r.parentOfTheCommand(), syscall.SIGKILL))
		time.Sleep(roleCommandDrain + 500*time.Millisecond)
		select {
		case early := <-run.ended:
			t.Errorf("the command was answered with %v before role-init had ended the rest", early)
			run.ended <- early
		default:
		}
		run.cancel()
		time.Sleep(100 * time.Millisecond)
		if err := errors.Join(err, role.Signal(syscall.SIGCONT)); err != nil {
			t.Fatal(err)
		}
		if got := endedWith(r.ends(run)); got != "unknown" {
			t.Errorf("the command ended with %s, want unknown", got)
		}
		r.nothingLeft("runs")
	})
}

func TestACommandOfAClientIsNotToldAsEndedBeforeThatIsKnown(t *testing.T) {
	t.Parallel()
	inEachForm(t, allForms, func(t *testing.T, form string) {
		for name, tc := range map[string]struct {
			lost bool
			then func(r *homeRig, run *homeRun)
			want string
		}{
			"its parent ends it": {false, func(*homeRig, *homeRun) {}, "closing"},
			"the agent ends":     {true, func(r *homeRig, _ *homeRun) { r.touch("agent-ends") }, "closing"},
			"its context ends":   {true, func(_ *homeRig, run *homeRun) { run.cancel() }, "unknown"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newHomeRig(t, form, "trap '' TERM"+homeAgent)
				line := homeCommandWithADeafProcessInItsOwnUserNamespace
				if tc.lost {
					line = "trap '' TERM; " + line
				}
				run := r.runs(line)
				r.grow("agent")
				testwait.Eventually(t, "the process in another user namespace", func() bool { return r.size("nested") > 0 || r.has("no-nested") })
				parent := r.parentOfTheCommand()
				if err := r.process.cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				if tc.lost {
					testwait.Eventually(t, "role-init to refuse commands", func() bool { return !roleInitTakes(r.m.child.status, nil) })
					if err := syscall.Kill(parent, syscall.SIGKILL); err != nil {
						t.Fatal(err)
					}
				}
				select {
				case early := <-run.ended:
					if left := r.processesOf("nested"); len(left) > 0 && endedWith(early) != "unknown" {
						t.Errorf("the command was told as %s while its processes %v run", endedWith(early), left)
					}
					run.ended <- early
				case <-time.After(time.Second):
				}
				tc.then(r, run)
				if got := endedWith(r.ends(run)); got != tc.want {
					t.Errorf("the command ended with %s, want %s", got, tc.want)
				}
				if !tc.lost {
					r.nothingLeft("nested")
					r.grow("agent")
				}
				r.touch("agent-ends")
				r.untilTheRoleEnded()
				r.nothingLeftOf("nested", "nested")
			})
		}
	})
}

func TestACommandOfAClientIsNotToldAsEndedByTheEndOfRoleInitAlone(t *testing.T) {
	t.Parallel()
	r := newHomeRig(t, processesForm, "\nwhile :; do sleep 0.05; done")
	r.m.mu.Lock()
	space, err := r.m.holdLocked(r.process.cmd.Process.Pid)
	r.m.child.space = space
	r.m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, pid := range slices.Concat(r.processesOf("command"), r.processesOf("agent")) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	run := r.runs(homeTick + "\ntick runs")
	r.grow("runs")
	parent := r.parentOfTheCommand()
	if err := errors.Join(r.process.cmd.Process.Kill(), syscall.Kill(parent, syscall.SIGKILL)); err != nil {
		t.Fatal(err)
	}
	r.untilTheRoleEnded()
	select {
	case early := <-run.ended:
		t.Errorf("the command was told as %s while its processes %v run", endedWith(early), r.processesOf("command"))
		run.ended <- early
	case <-time.After(roleCommandDrain + 500*time.Millisecond):
	}
	r.grow("runs")
	for _, pid := range r.processesOf("command") {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Error(err)
		}
	}
	r.m.mu.Lock()
	r.m.letGoLocked(space)
	r.m.mu.Unlock()
	if got := endedWith(r.ends(run)); got != "closing" {
		t.Errorf("the command ended with %s, want closing", got)
	}
}

func saysTheHelper(t *testing.T, env string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self)
	helper.Env = append(os.Environ(), env+"=1")
	said, err := helper.CombinedOutput()
	if err != nil {
		t.Errorf("the helper ended with %v", err)
	}
	return string(said)
}

func TestALookForTheRestTakesEachDeadChildButTheProgram(t *testing.T) {
	t.Parallel()
	want := "<nil>; the orphan: no child processes; the program: <nil>; the neighbour of the orphan runs: true"
	if said := saysTheHelper(t, restEnv); said != want {
		t.Errorf("the look for the rest said %q, want %q", said, want)
	}
}

func TestALookForTheRestTakesAProcessGroupInOneStep(t *testing.T) {
	t.Parallel()
	want := "<nil>; the neighbour of the rest: signal: killed"
	if said := saysTheHelper(t, insideEnv); said != want {
		t.Errorf("the look for the rest said %q, want %q", said, want)
	}
}

func TestAKillHoldsADeadParentOfACommandUntilItsGroupIsKilled(t *testing.T) {
	t.Parallel()
	want := "<nil>; the look for the dead parent: <nil>"
	if said := saysTheHelper(t, takeEnv); said != want {
		t.Errorf("the kill said %q, want %q", said, want)
	}
}

func TestAKillTakesAProcessGroupInOneStepButNotItsOwnNorThatOfAGrandchild(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self)
	helper.Env = append(os.Environ(), groupEnv+"=1")
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	asks, err := helper.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	said, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	var group, apart int
	if _, err := fmt.Fscan(said, &group, &apart); err != nil {
		t.Fatal(err)
	}
	unlisted, beside := exec.Command("/bin/sleep", "5"), exec.Command("/bin/cat")
	unlisted.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: group}
	beside.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: apart}
	leaves, err := beside.StdinPipe()
	if err := errors.Join(err, unlisted.Start(), beside.Start(), asks.Close()); err != nil {
		t.Fatal(err)
	}
	if err := unlisted.Wait(); err == nil || err.Error() != "signal: killed" {
		t.Errorf("the process of the group that the look did not list ended with %v, want signal: killed", err)
	}
	if rest, err := io.ReadAll(said); err != nil || strings.TrimSpace(string(rest)) != "<nil>" {
		t.Errorf("the look for the children said %q (%v), want <nil>", rest, err)
	}
	if err := helper.Wait(); err != nil {
		t.Error(err)
	}
	if err := errors.Join(leaves.Close(), beside.Wait()); err != nil {
		t.Errorf("a process in the group of a grandchild, which its own parent can take away at any time, ended with %v, want it to run on", err)
	}
}

func TestNothingOfACommandStartsBehindTheEndOfTheRole(t *testing.T) {
	t.Parallel()
	r := newHomeRig(t, processesForm, homeAgent)
	r.grow("agent")
	line, theirs, err := rolePair()
	if err != nil {
		t.Fatal(err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(line).Encode(homeCommand{Argv: []string{"/bin/sleep", "600"}, Env: r.environment(), Directory: "/"}); err != nil {
		t.Fatal(err)
	}
	r.touch("holds-starts")
	testwait.Eventually(t, "role-init to hold its starts", func() bool { return r.size("held") > 0 })
	if !roleInitTakes(r.m.child.status, unix.UnixRights(int(theirs.Fd()), int(write.Fd()), int(write.Fd()))) {
		t.Fatal("role-init refused a command while its program ran")
	}
	r.touch("agent-ends")
	if err := errors.Join(theirs.Close(), write.Close()); err != nil {
		t.Fatal(err)
	}
	r.untilTheRoleEnded()
	if err := read.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("the output of the command is still open after the end of role-init: %v", err)
	}
	if err := errors.Join(line.Close(), read.Close()); err != nil {
		t.Error(err)
	}
}

func namesNamespaceParents(t *testing.T) bool {
	t.Helper()
	own, err := os.Open("/proc/self/ns/user")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = own.Close() }()
	parent, err := namespaceParent(own)
	if parent != nil {
		_ = parent.Close()
	}
	return !errors.Is(err, unix.ENOTTY)
}

func TestACommandOfAClientEndsWithTheAgent(t *testing.T) {
	t.Parallel()
	inEachForm(t, allForms, func(t *testing.T, form string) {
		r := newHomeRig(t, form, homeAgent)
		run := r.runsManyProcesses()
		r.touch("agent-ends")
		if got := endedWith(r.ends(run)); got != "closing" {
			t.Errorf("the command that ran as the agent ended ended with %s, want closing", got)
		}
		r.untilTheRoleEnded()
		r.nothingLeft(filesOfManyProcesses...)
	})
}

func TestARoleOfAMicroVMEndsWithAllItsProcesses(t *testing.T) {
	t.Parallel()
	groupOf := func(pid int) int {
		_, _, group, _, _, _ := readStat("/proc", pid)
		return group
	}
	inEachForm(t, []string{microVMForm, processesForm}, func(t *testing.T, form string) {
		for name, end := range map[string]func(r *homeRig) error{
			"by itself": func(r *homeRig) error {
				r.touch("agent-ends")
				return nil
			},
			"as the launcher stops it": func(r *homeRig) error { return r.process.cmd.Process.Signal(syscall.SIGTERM) },
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newHomeRig(t, form, roleOfManyProcesses)
				files := []string{"role-hands", "role-session", "role-deaf"}
				r.grow(files...)
				own, with, apart := groupOf(r.process.cmd.Process.Pid), 0, 0
				for _, pid := range r.processesOf("agent") {
					switch groupOf(pid) {
					case 0:
					case own:
						with++
					default:
						apart++
					}
				}
				if own == 0 || with == 0 || apart == 0 {
					t.Fatalf("role-init is in the group %d with %d processes of the role, and %d are in others; want some of each", own, with, apart)
				}
				if err := end(r); err != nil {
					t.Fatal(err)
				}
				r.untilTheRoleEnded()
				if state := r.process.cmd.ProcessState; !state.Exited() {
					t.Errorf("role-init ended with %v, want an exit of its own", state)
				}
				r.nothingLeftOf("agent", files...)
			})
		}
	})
}

func TestARoleThatIsStoppedTakesNoCommand(t *testing.T) {
	t.Parallel()
	inEachForm(t, allForms, func(t *testing.T, form string) {
		r := newHomeRig(t, form, "trap '' TERM"+homeAgent)
		r.grow("agent")
		run := r.runs("echo said; while :; do sleep 0.05; done")
		testwait.Eventually(t, "the command to speak", func() bool { return run.heard.String() == "said\n" })
		parent := r.parentOfTheCommand()
		if err := r.process.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the parent of the command to end", func() bool {
			_, _, _, _, runs, err := readStat("/proc", parent)
			return err == nil && !runs
		})
		if got := endedWith(r.ends(r.runs(`echo x >"$RIG/ran-late"`))); got != "closing" || r.size("ran-late") != 0 {
			t.Errorf("a command after the stop ended with %s and wrote %d bytes, want closing and nothing", got, r.size("ran-late"))
		}
		r.grow("agent")
		r.touch("agent-ends")
		if got := endedWith(r.ends(run)); got != "closing" {
			t.Errorf("the command that ran at the stop ended with %s, want closing", got)
		}
	})
}

func TestACommandAtTheEndOfTheAgentHasAKnownEnd(t *testing.T) {
	t.Parallel()
	inEachForm(t, allForms, func(t *testing.T, form string) {
		r := newHomeRig(t, form, homeAgent)
		var asking sync.WaitGroup
		var mu sync.Mutex
		ran := 0
		for range 4 {
			asking.Go(func() {
				for {
					got := endedWith(<-r.runs("true").ended)
					if got == "closing" {
						return
					}
					if got != "exit 0" {
						t.Errorf("a command at the end of the agent ended with %s, want exit 0 or closing", got)
						return
					}
					mu.Lock()
					ran++
					mu.Unlock()
				}
			})
		}
		testwait.Eventually(t, "each asker to have run a command", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return ran >= 8
		})
		r.touch("agent-ends")
		asking.Wait()
		r.untilTheRoleEnded()
	})
}

func TestHowACommandInTheHomeEnds(t *testing.T) {
	t.Parallel()
	inEachForm(t, []string{pidNamespaceForm, processesForm}, func(t *testing.T, form string) {
		r := newHomeRig(t, form, homeAgent)
		for name, tc := range map[string]struct{ line, output, want string }{
			"with a code":             {"echo out; echo err >&2; exit 3", "out\n", "exit 3"},
			"on a signal":             {"echo out; kill -9 $$", "out\n", "exit 137"},
			"with much output":        {`head -c 300000 /dev/zero | tr '\0' a`, strings.Repeat("a", 300_000), "exit 0"},
			"after it ends its group": {`trap "" TERM; kill 0; exit 4`, "", "exit 4"},
		} {
			run := r.runs(tc.line)
			if got := endedWith(r.ends(run)); got != tc.want || run.heard.String() != tc.output {
				t.Errorf("a command that ends %s ended with %s and %d bytes of output, want %s and %d", name, got, len(run.heard.String()), tc.want, len(tc.output))
			}
		}
		lost := r.runsProgram(agentrun.Command{Argv: []string{"/bin/true"}, Directory: "/there/is/no/such/directory"})
		if err := r.ends(lost); endedWith(err) != "unknown" || !strings.Contains(err.Error(), "no such file or directory") {
			t.Errorf("a command in no directory ended with %v, want unknown and the reason", err)
		}
		r.grow("agent", "agent-orphan")
	})
}
