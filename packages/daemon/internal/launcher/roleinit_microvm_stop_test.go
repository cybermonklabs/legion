//go:build linux

package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

// The stop path of a microVM role, row by row. Each row runs in a stage of its own PID
// namespace with two roles, A, which the row ends, and B, whose shim records every signal it gets
// (TestMicroVMRecorderHelper), and a sentinel, a child of the stage's that records every signal it
// gets, standing for the launcher's own children (the test database, the deleter). Role A's shim
// leaves the same four processes in every row (leaveRoleProcesses): a process in a session of its
// own, which ignores SIGTERM where the row says so, one in a process group of its own, one in a
// user namespace nested under the shim's, and an orphan, whose parent exited. Each records every
// SIGTERM it gets. The stage watches the shim and the four by pidfd before the row's event, and
// every row ends with each of them gone, read by its pidfd, no live process in role A's user
// namespace or one under it, and B's shim and the sentinel still running with no signal.

// microVMRow is one row of the stop path: what role A's shim does once the stage lets it go, and
// the event the stage brings.
type microVMRow struct {
	// Shim is what role A's shim does once the stage lets it go (leaveRoleState): "stop" waits for
	// its SIGTERM, saves for 300 ms and exits 0; "exits" exits 0 at once; "signal:<n>" sends
	// signal n to its own process group, takes it as its stop and exits 0; "orphan" leaves an
	// orphan, reads its parent, and exits 0 once role-init has reaped it; "hang" catches SIGTERM
	// and never exits; "kill-init" sends SIGKILL to role-init and then hangs.
	Shim string
	// IgnoreTerm has the session process role A leaves stay on its SIGTERM.
	IgnoreTerm bool
	// Stop is when the stage sends the launcher's stop, SIGTERM to role A's role-init alone:
	// "running", once it has let A's shim go, or "draining", once role-init's drain has sent the
	// session process its SIGTERM. "" sends none.
	Stop string
	// DrainBound is role-init's drain bound (roleDrainBoundEnv), the product's where zero.
	DrainBound time.Duration
	// Launcher runs both roles through the launcher's own Run with Config.MicroVM set, the stage
	// standing for the daemon, and Grace is the grace the stage's stop of A gives, where the row
	// stops A.
	Launcher bool
	Grace    time.Duration
	// HoldFails, in a launcher row, has the launcher's open of role A's role-init's user namespace
	// fail (failRoleAHold) once role A's shim has left its processes, so the launcher refuses
	// role A's start.
	HoldFails bool
}

// leftoverNames are the four processes role A's shim leaves in every state row
// (leaveRoleProcesses).
var leftoverNames = []string{"setsid", "group", "userns", "orphan"}

// The launcher's stop of a running microVM role reaches every process of the role once: the
// shim and each process it left get one SIGTERM, a session process that ignores it included, the
// shim saves and exits 0, role-init sends no drain after the stop, and it returns only once the
// role has no process: each is gone when role-init's exit is read.
func TestAMicroVMRoleStopSignalsEveryProcessOfTheRoleOnce(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "stop", IgnoreTerm: true, Stop: "running"}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage status", "0", "role-init reports the shim's own exit 0 after its save"},
		{"agent-a sigterms", "1", "the shim got the one SIGTERM role-init forwards"},
		{"stage saved", "present", "the shim saved within the stop"},
	})
	requireTerms(t, report, output, leftoverNames...)
	if ended, _ := roleDrainEnd(output); ended != "" {
		t.Errorf("role-init's drain ended %q, want no drain after the launcher's stop\n%s", ended, output)
	}
}

// A microVM role whose shim exits on its own is drained to empty: role-init reports the shim's
// status, sends every process of the role one SIGTERM, on which each leaves, and logs that the
// role emptied before the drain's bound.
func TestAMicroVMRoleWhoseShimExitsDrainsItsProcessesToEmpty(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "exits"}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{{"stage status", "0", "role-init reports the shim's own exit 0"}})
	requireTerms(t, report, output, leftoverNames...)
	if ended, span := roleDrainEnd(output); ended != roleDrainEmptied || span >= roleNamespaceDrain {
		t.Errorf("role-init's drain ended %q after %s, want %q before its bound of %s\n%s", ended, span, roleDrainEmptied, roleNamespaceDrain, output)
	}
}

// A microVM role whose shim exits on its own and whose session process ignores the drain's
// SIGTERM is drained to the bound and then killed: role-init logs that the role's processes still
// ran at its bound, the session process got the one SIGTERM, and nothing of the role is left.
func TestAMicroVMRoleWhoseShimExitsKillsWhatOutlivesTheDrain(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "exits", IgnoreTerm: true}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{{"stage status", "0", "role-init reports the shim's own exit 0"}})
	requireTerms(t, report, output, "setsid")
	if ended, span := roleDrainEnd(output); ended != roleDrainBounded || span < roleNamespaceDrain {
		t.Errorf("role-init's drain ended %q after %s, want %q at its bound of %s\n%s", ended, span, roleDrainBounded, roleNamespaceDrain, output)
	}
}

// The launcher's stop during a microVM role's drain does not cut it short, as on gVisor
// (runRoleShim): the stop reaches role-init once its drain has sent the session process, which
// ignores it, its SIGTERM, and the drain still runs to its bound before the kill, with no second
// SIGTERM to anything.
func TestAMicroVMStopDuringTheDrainDoesNotCutItShort(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	const bound = 3 * time.Second
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "exits", IgnoreTerm: true, Stop: "draining", DrainBound: bound}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage status", "0", "role-init reports the shim's own exit 0"},
		{"stage stopped", "during the drain", "the stop reached role-init once its drain had begun"},
	})
	requireTerms(t, report, output, "setsid")
	if ended, span := roleDrainEnd(output); ended != roleDrainBounded || span < bound {
		t.Errorf("role-init's drain ended %q after %s, want %q at its bound of %s: the stop cut the drain short\n%s", ended, span, roleDrainBounded, bound, output)
	}
}

// A signal a process of a microVM role sends to its own process group, role-init's, is
// dropped by role-init when the Go runtime would end it on it: role-init survives, reports the
// shim's exit 0 once the shim has taken the signal as its stop, and drains the role to empty, as
// TestARolesGroupSignalEndsTheShimAndRoleInitReportsAndDrains holds for a gVisor role.
func TestAMicroVMRolesGroupSignalIsDroppedAndTheRoleDrains(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGABRT} {
		t.Run(unix.SignalName(sig), func(t *testing.T) {
			report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "signal:" + strconv.Itoa(int(sig))}})
			requireRoleEnded(t, report, output)
			requireReadings(t, report, output, []reading{
				{"stage status", "0", "role-init reports the shim's own exit 0 after it took the signal as its stop"},
				{"agent-a ignored", "no", "role-init caught the signal rather than ignoring it, so the shim did not inherit an ignore"},
				{"agent-a signalled", "yes", "the shim got the signal it sent its group"},
			})
			if got, ok := report["stage role-init"]; ok {
				t.Errorf("role-init ended with %q: the %s its process group got ended it\n%s", got, unix.SignalName(sig), output)
			}
			if ended, _ := roleDrainEnd(output); ended != roleDrainEmptied {
				t.Errorf("role-init's drain ended %q, want %q: role-init did not drain the role after the shim's exit\n%s", ended, roleDrainEmptied, output)
			}
		})
	}
}

// An orphan a microVM role leaves comes to role-init, its child subreaper, which reaps it: the
// orphan's parent, read while it runs, is role-init's pid, and once it has ended it is gone from
// /proc, no zombie. How the memory guard reads such an orphan is not this case's.
func TestAMicroVMRolesOrphanIsReapedByRoleInit(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "orphan"}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage status", "0", "role-init reports the shim's own exit 0"},
		{"agent-a orphan", "reaped", "role-init reaped the orphan once it ended"},
	})
	if parent, init := report["agent-a orphan-parent"], report["agent-a role-init"]; parent == "" || parent != init {
		t.Errorf("the orphan's parent is %q and role-init is %q, want role-init: it is the role's child subreaper\n%s", parent, init, output)
	}
}

// A microVM generation the launcher's stop finds still running at the end of its grace — its
// shim and its session process ignore SIGTERM — is ended by the launcher's sweep of the role's
// user namespace: role-init and every process of the role are killed, the stop returns within the
// grace and roleNamespaceDrain, the exit is reported as role-init's kill, though processes of the
// role held role-init's output, and the role's next start is admitted. The roles run under the
// launcher's own Run, so manager.command, role-init's microVM mode and manager.wait's sweep run
// as in a pod.
func TestAMicroVMGenerationKilledAtTheEndOfTheGraceEndsItsSurvivors(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "hang", IgnoreTerm: true, Launcher: true, Grace: time.Second}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage stop", "ok", "the launcher answered the stop"},
		{"stage exit-signal", "killed", "the generation's exit is role-init's kill, since the shim never ended"},
		{"stage next-start", "admitted", "the role's next generation starts"},
	})
	requireTerms(t, report, output, "setsid")
	took, tookErr := time.ParseDuration(report["stage stop-took"])
	bound, boundErr := time.ParseDuration(report["stage stop-bound"])
	if err := errors.Join(tookErr, boundErr); err != nil || took > bound {
		t.Errorf("the stop took %q, want within %q, the grace and roleNamespaceDrain (%v)\n%s", report["stage stop-took"], report["stage stop-bound"], err, output)
	}
}

// A microVM role-init a process of its own role kills leaves nothing of the role: the
// launcher's wait returns though the role's processes, which outlive role-init, hold its output
// (newRoleProcess's WaitDelay), its sweep ends every one of them, the exit is reported as
// role-init's kill, and the role's next start is admitted.
func TestAMicroVMRoleInitKilledByARoleProcessLeavesNothingOfTheRole(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "kill-init", IgnoreTerm: true, Launcher: true}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage exit-signal", "killed", "the generation's exit is role-init's kill"},
		{"stage next-start", "admitted", "the role's next generation starts"},
	})
}

// A microVM role-init whose user namespace the launcher cannot hold starts no role, since no sweep
// could end the role's processes once role-init is gone: the launcher kills role-init and every
// process role A's shim left by the time of the failed open — one in a session of its own, one in
// a process group of its own, one in a user namespace nested under the shim's, and an orphan —
// reaps role-init, and refuses the start with the open's error. Role B and the stage's sentinel
// are untouched, and the role's next start is admitted.
func TestAMicroVMRoleInitWhoseNamespaceTheLauncherCannotHoldStartsNoRole(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "hang", IgnoreTerm: true, Launcher: true, HoldFails: true}})
	refusal := report["stage start-a"]
	for _, want := range []string{"hold role-init's user namespace", failRoleAHoldError.Error()} {
		if !strings.Contains(refusal, want) {
			t.Errorf("the launcher answered role A's start %q, want a refusal naming %q\n%s", refusal, want, output)
		}
	}
	if strings.Contains(refusal, "end role-init") {
		t.Errorf("the launcher answered role A's start %q: it could not end role-init and the processes it started\n%s", refusal, output)
	}
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage next-start", "admitted", "the role's next generation starts once the refused one left nothing"},
	})
}

// reading is one line a row expects of its stage, with why.
type reading struct{ key, value, why string }

// requireReadings fails t for each reading the report does not hold as it is.
func requireReadings(t *testing.T, report map[string]string, output string, readings []reading) {
	t.Helper()
	for _, want := range readings {
		if got, ok := report[want.key]; !ok || got != want.value {
			t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
		}
	}
}

// requireRoleEnded holds a state row to its ending: every process role A left is gone, read by its
// pidfd, no live process is in role A's user namespace or one nested under it, and role B's shim
// and the stage's sentinel each still run and got no signal.
func requireRoleEnded(t *testing.T, report map[string]string, output string) {
	t.Helper()
	requireReadings(t, report, output, []reading{
		{"stage a-gone", "yes", "every process of role A the stage watched is gone, read by its pidfd"},
		{"stage a-left", "none", "no live process runs in role A's user namespace or one nested under it"},
		{"stage b-alive", "yes", "role B's shim still runs"},
		{"stage b-signals", "none", "role B's shim got no signal"},
		{"stage sentinel-alive", "yes", "the stage's sentinel, standing for the launcher's own children, still runs"},
		{"stage sentinel-signals", "none", "the sentinel got no signal"},
	})
}

// requireTerms holds each named process role A left to the one SIGTERM it recorded.
func requireTerms(t *testing.T, report map[string]string, output string, names ...string) {
	t.Helper()
	for _, name := range names {
		if got := report["stage "+name+"-terms"]; got != "1" {
			t.Errorf("the %s process role A left recorded %q SIGTERMs, want the one role-init sends\n%s", name, got, output)
		}
	}
}

// stagedGeneration is a generation the stage started, with the status its role-init reports, read
// on a goroutine of its own, and ended, closed once that pipe has ended: role-init has reported
// the shim's status and closed it, or is gone. t is the stage's, whose goroutine finish runs on.
type stagedGeneration struct {
	t       *testing.T
	who     string
	process *roleProcess
	raw     []byte
	ended   chan struct{}
}

// running reads process's status pipe from now on, whose stage lines are who.
func running(t *testing.T, who string, process *roleProcess) *stagedGeneration {
	role := &stagedGeneration{t: t, who: who, process: process, ended: make(chan struct{})}
	go func() { role.raw, _ = io.ReadAll(process.status); close(role.ended) }()
	return role
}

// finish waits for role-init's end and prints its status (finishGeneration).
func (r *stagedGeneration) finish() {
	testwait.Receive(r.t, r.who+"'s role-init to report its shim's status", r.ended)
	_ = r.process.status.Close()
	finishGeneration(r.t, r.who, r.process, r.raw)
}

// pidfdWatch is a pidfd on each process a row watches, by its name: the process is gone once its
// pidfd reads ready, which the kernel raises when it exits, whatever its number names by then.
type pidfdWatch map[string]int

// watchProcesses opens a pidfd on each of pids. A process already gone is a failure: the row then
// cannot read that it ended.
func watchProcesses(pids map[string]int) (pidfdWatch, error) {
	watch := pidfdWatch{}
	for name, pid := range pids {
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			watch.close()
			return nil, fmt.Errorf("watch the %s process, pid %d: %w", name, pid, err)
		}
		watch[name] = fd
	}
	return watch, nil
}

// running names each watched process that has not exited, read in one poll of every pidfd.
func (w pidfdWatch) running() []string {
	names := slices.Sorted(maps.Keys(w))
	fds := make([]unix.PollFd, len(names))
	for at, name := range names {
		fds[at] = unix.PollFd{Fd: int32(w[name]), Events: unix.POLLIN}
	}
	for {
		if _, err := unix.Poll(fds, 0); !errors.Is(err, unix.EINTR) {
			break
		}
	}
	var left []string
	for at, name := range names {
		if fds[at].Revents&unix.POLLIN == 0 {
			left = append(left, name)
		}
	}
	return left
}

// gone is `yes` when every watched process has exited, and names those still running otherwise.
func (w pidfdWatch) gone() string {
	if left := w.running(); len(left) > 0 {
		return "no: " + strings.Join(left, ", ") + " still running"
	}
	return "yes"
}

// alive is `yes` while every watched process runs, and names those that have exited otherwise.
func (w pidfdWatch) alive() string {
	left := w.running()
	if len(left) == len(w) {
		return "yes"
	}
	var ended []string
	for _, name := range slices.Sorted(maps.Keys(w)) {
		if !slices.Contains(left, name) {
			ended = append(ended, name)
		}
	}
	return "no: " + strings.Join(ended, ", ") + " ended"
}

func (w pidfdWatch) close() {
	for _, fd := range w {
		_ = unix.Close(fd)
	}
}

// writeReady writes pids, a `<name> <pid>` line each, at path whole (controllerLiveWrite), so a
// reader finds the whole of it or nothing.
func writeReady(path string, pids map[string]int) error {
	var body strings.Builder
	for _, name := range slices.Sorted(maps.Keys(pids)) {
		fmt.Fprintf(&body, "%s %d\n", name, pids[name])
	}
	return controllerLiveWrite(path, body.String())
}

// roleTmp is name in role's own /tmp, as the stage sees it under the role-homes directory.
func (s *microVMStage) roleTmp(role, name string) string {
	return filepath.Join(s.cover.RolesDir, RoleHomesDir, role, "tmp", name)
}

// awaitReady waits for the file role's stand-in writes in its own /tmp once it is ready
// (writeReady), until ended closes, nil for never, or the plan's deadline, and answers its pids.
func (s *microVMStage) awaitReady(role string, ended <-chan struct{}) (map[string]int, error) {
	path := s.roleTmp(role, "ready")
	if !awaitPath(path, ended, s.plan.Deadline) {
		return nil, fmt.Errorf("role %s's stand-in never said it was ready", role)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pids := map[string]int{}
	for line := range strings.Lines(string(body)) {
		name, spelled, _ := strings.Cut(strings.TrimSpace(line), " ")
		pid, err := strconv.Atoi(spelled)
		if err != nil {
			return nil, fmt.Errorf("role %s's stand-in wrote %q, not a pid of %s", role, line, name)
		}
		pids[name] = pid
	}
	return pids, nil
}

// signalsIn is what a recorder wrote at path, one signal a line: `none` for no signal.
func signalsIn(path string) string {
	body, err := os.ReadFile(path)
	switch {
	case err != nil:
		return "unreadable: " + err.Error()
	case len(bytes.TrimSpace(body)) == 0:
		return "none"
	}
	return oneLine(string(body))
}

// termsIn is how many SIGTERMs a process role A left recorded in its own /tmp.
func (s *microVMStage) termsIn(name string) int {
	body, err := os.ReadFile(s.roleTmp("a", name+".terms"))
	if err != nil {
		return 0
	}
	return strings.Count(string(body), "TERM")
}

// leftInUserNamespace names each live process in the user namespace user holds or one nested
// under it, but the stage itself, by its pid and its command line, read through the walk of the
// role namespace cases (processNamespaces.in), which is the tests' own and not the launcher's
// sweep's: `none` where there is none.
func leftInUserNamespace(user *os.File) string {
	hold := roleHold{links: map[string]string{}, user: user}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return "unreadable: " + err.Error()
	}
	self := strconv.Itoa(os.Getpid())
	var left []string
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil || entry.Name() == self {
			continue
		}
		if state, _, err := procStat(entry.Name()); err != nil || state == "Z" || state == "X" {
			continue
		}
		process := processNamespaces{pid: entry.Name(), links: map[string]string{}}
		where, err := process.in(hold)
		if err != nil {
			return "unreadable: " + err.Error()
		}
		if where != "" {
			cmdline, _ := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
			left = append(left, fmt.Sprintf("pid %s (%s)", entry.Name(), strings.TrimSpace(strings.ReplaceAll(string(cmdline), "\x00", " "))))
		}
	}
	if len(left) == 0 {
		return "none"
	}
	return strings.Join(left, "; ")
}

// microVMRecorder is what a recorder writes: every signal it gets at Record, its pid at Ready once
// it records, and whether SIGTERM ends it once recorded, as role B's shim's does, so the stage can
// stop that role at a row's end.
type microVMRecorder struct {
	Record, Ready string
	ExitOnTerm    bool
}

// TestMicroVMRecorderHelper is the recorder: role B's shim and the stage's sentinel. It records
// the name of every signal it gets, one a line, but SIGURG, which the Go runtime sends its own
// threads, and SIGCHLD; SIGKILL, which no process can catch, reads as its end.
//
//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestMicroVMRecorderHelper(t *testing.T) {
	encoded := os.Getenv(microVMRecorderEnv)
	if encoded == "" {
		return
	}
	var plan microVMRecorder
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fmt.Println("recorder error:", err)
		os.Exit(2)
	}
	got := make(chan os.Signal, 64)
	signal.Notify(got)
	record, err := os.OpenFile(plan.Record, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err == nil {
		err = writeReady(plan.Ready, map[string]int{"agent": os.Getpid()})
	}
	if err != nil {
		fmt.Println("recorder error:", err)
		os.Exit(2)
	}
	for sig := range got {
		if sig == syscall.SIGURG || sig == syscall.SIGCHLD {
			continue
		}
		fmt.Fprintln(record, unix.SignalName(sig.(syscall.Signal)))
		if sig == syscall.SIGTERM && plan.ExitOnTerm {
			os.Exit(0)
		}
	}
}

// recorderStart is the argv and the environment that run a recorder writing to record and ready.
func recorderStart(t *testing.T, record, ready string, exitOnTerm bool) (argv, env []string, err error) {
	body, err := json.Marshal(microVMRecorder{Record: record, Ready: ready, ExitOnTerm: exitOnTerm})
	if err != nil {
		return nil, nil, err
	}
	return append([]string{stageSelf}, reentry(t, "TestMicroVMRecorderHelper")...), []string{microVMRecorderEnv + "=" + string(body)}, nil
}

// microVMSentinel is the stage's sentinel: a child of the stage's, outside every role, that
// records every signal it gets, watched by its pidfd.
type microVMSentinel struct {
	cmd    *exec.Cmd
	record string
	watch  pidfdWatch
}

// startSentinel starts the sentinel and answers once it records.
func (s *microVMStage) startSentinel() (*microVMSentinel, error) {
	record, ready := filepath.Join(s.plan.Mount, "sentinel-signals"), filepath.Join(s.plan.Mount, "sentinel-ready")
	argv, env, err := recorderStart(s.t, record, ready, false)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if !awaitPath(ready, nil, s.plan.Deadline) {
		return nil, errors.New("the sentinel never said it records")
	}
	watch, err := watchProcesses(map[string]int{"sentinel": cmd.Process.Pid})
	if err != nil {
		return nil, err
	}
	return &microVMSentinel{cmd: cmd, record: record, watch: watch}, nil
}

// end kills the sentinel and waits for it; a launcher the row ran may have reaped it first, as
// PID 1's reaper reaps every child of the stage's it does not leave to a wait (reapOrphans).
func (sn *microVMSentinel) end() {
	_ = sn.cmd.Process.Kill()
	_ = sn.cmd.Wait()
	sn.watch.close()
}

// reportUntouched prints whether role B's shim, watched by bWatch, and the sentinel still run, and
// what signals each recorded.
func (s *microVMStage) reportUntouched(bWatch pidfdWatch, sentinel *microVMSentinel) {
	fmt.Printf("stage b-alive=%s\n", bWatch.alive())
	fmt.Printf("stage b-signals=%s\n", signalsIn(s.roleTmp("b", "signals")))
	fmt.Printf("stage sentinel-alive=%s\n", sentinel.watch.alive())
	fmt.Printf("stage sentinel-signals=%s\n", signalsIn(sentinel.record))
}

// reportRoleA prints how role A ended: whether each process it watched is gone (watch), whether
// any live process is left in its user namespace (user), the SIGTERMs each process A left
// recorded, and whether its shim saved.
func (s *microVMStage) reportRoleA(watch pidfdWatch, user *os.File) {
	fmt.Printf("stage a-gone=%s\n", watch.gone())
	fmt.Printf("stage a-left=%s\n", leftInUserNamespace(user))
	for _, name := range leftoverNames {
		fmt.Printf("stage %s-terms=%d\n", name, s.termsIn(name))
	}
	fmt.Printf("stage saved=%s\n", presence(s.roleTmp("a", "saved")))
}

// watchRoleA opens role A's user namespace from the pid of its role-init and a pidfd on its shim
// and each process the shim left, as ready names them, and then lets the shim go (leaveRoleState).
func (s *microVMStage) watchRoleA(ready map[string]int, roleInit int) (pidfdWatch, *os.File, error) {
	user, err := os.Open(fmt.Sprintf("/proc/%d/ns/user", roleInit))
	if err != nil {
		return nil, nil, fmt.Errorf("hold role A's user namespace: %w", err)
	}
	watched := map[string]int{"shim": ready["shim"]}
	for _, name := range leftoverNames {
		watched[name] = ready[name]
	}
	watch, err := watchProcesses(watched)
	if err != nil {
		_ = user.Close()
		return nil, nil, err
	}
	if err := os.WriteFile(s.roleTmp("a", "go"), nil, 0o644); err != nil {
		watch.close()
		_ = user.Close()
		return nil, nil, err
	}
	return watch, user, nil
}

// state runs the plan's row (microVMRow). In every row but the launcher's the stage stands for the
// launcher: it starts both roles' role-init in microVM mode itself (newRoleProcess) and sends the
// row's stop. A failure returns at once: the stage is the init of its PID namespace, so its end
// ends every process of the row.
func (s *microVMStage) state() error {
	row := s.plan.Row
	if row.DrainBound > 0 {
		s.launch = roleInitHelperLaunch(s.t, stageSelf, roleDrainBoundEnv+"="+row.DrainBound.String())
	}
	sentinel, err := s.startSentinel()
	if err != nil {
		return err
	}
	defer sentinel.end()
	if row.Launcher {
		return s.launcherState(sentinel)
	}
	argv, env, err := recorderStart(s.t, "/tmp/signals", "/tmp/ready", true)
	if err != nil {
		return err
	}
	bProcess, err := s.startShim("b", 1, argv, env)
	if err != nil {
		return err
	}
	b := running(s.t, "stage-b", bProcess)
	bReady, err := s.awaitReady("b", b.ended)
	if err != nil {
		return err
	}
	bWatch, err := watchProcesses(map[string]int{"b": bReady["agent"]})
	if err != nil {
		return err
	}
	defer bWatch.close()
	aProcess, err := s.start("a", 1, microVMAgentPlan{Case: "state", Label: "agent-a", Sibling: "b", Shim: row.Shim, IgnoreTerm: row.IgnoreTerm})
	if err != nil {
		return err
	}
	a := running(s.t, "stage", aProcess)
	aReady, err := s.awaitReady("a", a.ended)
	if err != nil {
		return err
	}
	watch, user, err := s.watchRoleA(aReady, aProcess.cmd.Process.Pid)
	if err != nil {
		return err
	}
	defer watch.close()
	defer user.Close()
	switch row.Stop {
	case "running":
		if err := aProcess.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return fmt.Errorf("stop role A: %w", err)
		}
	case "draining":
		// The session process records the drain's SIGTERM, which role-init sends once it has
		// left its loop over the shim and reported the shim's status: from then on no stop can
		// reach that loop.
		// The wait is not cut short by a.ended: role-init closes its status pipe once it has
		// reported the shim's status, which is before its drain begins.
		if !awaitPath(s.roleTmp("a", "setsid.terms"), nil, s.plan.Deadline) {
			a.finish()
			return errors.New("role-init never sent the session process its drain's SIGTERM")
		}
		if err := aProcess.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return fmt.Errorf("stop role A: %w", err)
		}
		fmt.Println("stage stopped=during the drain")
	}
	a.finish()
	s.reportRoleA(watch, user)
	s.reportUntouched(bWatch, sentinel)
	if err := bProcess.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop role B: %w", err)
	}
	b.finish()
	return nil
}

// launcherState runs a launcher row: both roles through the launcher's own Run, with
// Config.MicroVM set, the stage standing for the daemon over loopback as newFleetDialedOf has a
// test do, so manager.command starts role-init in microVM mode, its wait sweeps the role, and the
// orphan reaper of the container's PID 1, which the stage is, reaps what the sweep kills. Role A's
// generation ends by the row's event, its exit is read from the role's state, and its next
// generation is started and stopped. A row whose hold fails (HoldFails) starts no generation of
// role A: its start's refusal is read in the exit's place.
func (s *microVMStage) launcherState(sentinel *microVMSentinel) error {
	row := s.plan.Row
	// The launcher is the stage, PID 1 of its PID namespace, so it runs the git lock sweep, which
	// reads its working directory as a workspace until a start names one (serveGitLockSweep): the
	// stage stands on its own memory filesystem, so the sweep can never take this machine's own
	// checkout for the pod's clone.
	if err := os.Chdir(s.plan.Mount); err != nil {
		return err
	}
	var tokens []string
	for _, role := range []string{"a", "b"} {
		token := ownToken("launcher-token-" + role)
		path := filepath.Join(s.cover.RolesDir, role, RoleLauncherDir, LauncherTokenFile)
		if err := os.Remove(path); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(token+"\n"), 0o400); err != nil {
			return err
		}
		tokens = append(tokens, token)
	}
	listener := listenForLauncher(s.t, tokens...)
	// A row whose hold fails replaces the launcher's open before Run starts the managers that call it.
	var held <-chan heldRoleA
	armHold := func() {}
	if row.HoldFails {
		held, armHold = s.failRoleAHold()
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		err := Run(ctx, Config{
			Connect: "tcp://" + listener.Addr().String(), Sandbox: "legion-legion-legion-208", PodUID: "pod-1",
			RolesDir: s.cover.RolesDir, Roles: []string{"a", "b"}, Stdout: os.Stdout, Stderr: os.Stdout,
			StopGrace: 5 * time.Second, MicroVM: true,
			roleHome: s.cover.Home, roleHomeMounts: s.cover.HomeMounts, roleFixedRoot: s.cover.FixedRoot,
			roleInitLaunch: s.launch,
		})
		listener.codeReturned(err)
		result <- err
	}()
	defer func() {
		cancel()
		select {
		case err := <-result:
			fmt.Printf("stage launcher=%v\n", err)
		case <-time.After(time.Until(s.plan.Deadline)):
			fmt.Println("stage launcher=still running at the case's deadline")
		}
	}()
	conns := map[string]*roleConn{}
	for range 2 {
		conn := acceptRole(s.t, listener)
		conns[conn.hello.Role] = conn
	}
	for _, role := range []string{"a", "b"} {
		conns[role].acknowledge()
	}
	argv, env, err := recorderStart(s.t, "/tmp/signals", "/tmp/ready", true)
	if err != nil {
		return err
	}
	if got := conns["b"].start(shimwire.LauncherStart{ID: "start-b-1", Generation: 1, Argv: argv, Env: env}); !got.OK {
		return fmt.Errorf("start role B: %s", got.Error)
	}
	bReady, err := s.awaitReady("b", nil)
	if err != nil {
		return err
	}
	bWatch, err := watchProcesses(map[string]int{"b": bReady["agent"]})
	if err != nil {
		return err
	}
	defer bWatch.close()
	body, err := json.Marshal(microVMAgentPlan{
		Case: "state", Label: "agent-a", Role: "a", Sibling: "b", Cover: s.cover,
		Shim: row.Shim, IgnoreTerm: row.IgnoreTerm, Deadline: s.plan.Deadline,
	})
	if err != nil {
		return err
	}
	startA := shimwire.LauncherStart{
		ID: "start-a-1", Generation: 1, Argv: append([]string{stageSelf}, reentry(s.t, "TestMicroVMRoleAgentHelper")...),
		Env: []string{microVMAgentEnv + "=" + string(body)},
	}
	var watch pidfdWatch
	var user *os.File
	if row.HoldFails {
		armHold()
		if got := conns["a"].start(startA); got.OK {
			fmt.Println("stage start-a=ok")
		} else {
			fmt.Printf("stage start-a=%s\n", oneLine(got.Error))
		}
		var taken heldRoleA
		select {
		case taken = <-held:
		case <-time.After(time.Until(s.plan.Deadline)):
			taken.err = errors.New("the launcher never called the stand-in open for role A")
		}
		if taken.err != nil {
			return taken.err
		}
		watch, user = taken.watch, taken.user
	} else {
		if got := conns["a"].start(startA); !got.OK {
			return fmt.Errorf("start role A: %s", got.Error)
		}
		aReady, err := s.awaitReady("a", nil)
		if err != nil {
			return err
		}
		if watch, user, err = s.watchRoleA(aReady, aReady["role-init"]); err != nil {
			return err
		}
	}
	defer watch.close()
	defer user.Close()
	if row.Grace > 0 {
		began := time.Now()
		answer := conns["a"].answer(shimwire.LauncherStop{ID: "stop-a-1", Generation: 1, GraceMs: int(row.Grace.Milliseconds())})
		took := time.Since(began)
		stopped, ok := answer.(shimwire.LauncherStopResult)
		switch {
		case !ok:
			fmt.Printf("stage stop=answered %#v\n", answer)
		case !stopped.OK:
			fmt.Printf("stage stop=%s\n", stopped.Error)
		default:
			fmt.Println("stage stop=ok")
		}
		fmt.Printf("stage stop-took=%s\n", took)
		fmt.Printf("stage stop-bound=%s\n", row.Grace+roleNamespaceDrain)
	}
	if !row.HoldFails {
		exit := conns["a"].awaitExit(1)
		fmt.Printf("stage exit-code=%d\n", exit.Code)
		fmt.Printf("stage exit-signal=%s\n", exit.Signal)
	}
	s.reportRoleA(watch, user)
	s.reportUntouched(bWatch, sentinel)
	next := conns["a"].start(shimwire.LauncherStart{ID: "start-a-2", Generation: 2, Argv: []string{"/bin/sh", "-c", "exec /bin/sleep 600"}})
	if !next.OK {
		fmt.Printf("stage next-start=%s\n", next.Error)
	} else {
		fmt.Println("stage next-start=admitted")
		conns["a"].stop(2)
	}
	conns["b"].stop(1)
	return nil
}

// heldRoleA is what the stand-in open of a HoldFails row hands the stage: a pidfd on role A's
// role-init, its shim and each process the shim left, and role A's user namespace, each taken
// before the stand-in refused, or the error that kept the stand-in from taking them.
type heldRoleA struct {
	watch pidfdWatch
	user  *os.File
	err   error
}

// failRoleAHoldError is the error the stand-in open of a HoldFails row refuses with.
var failRoleAHoldError = errors.New("the stand-in open refuses role A's user namespace")

// failRoleAHold replaces the launcher's open of a role-init's user namespace (holdRoleNamespace),
// in this stage's process alone, with a stand-in that opens it as the launcher does, but on its
// first call after arm: then it waits for role A's stand-in to be ready, so role A's shim has left
// its four processes, takes a pidfd on role-init, on the shim and on each of the four and opens
// role A's user namespace (watchRoleA), hands them to the stage on the channel it answers, and
// refuses with failRoleAHoldError.
func (s *microVMStage) failRoleAHold() (<-chan heldRoleA, func()) {
	open := holdRoleNamespace
	var armed atomic.Bool
	held := make(chan heldRoleA, 1)
	holdRoleNamespace = func(roleInit int) (*os.File, error) {
		if !armed.CompareAndSwap(true, false) {
			return open(roleInit)
		}
		held <- s.takeRoleA(roleInit)
		return nil, failRoleAHoldError
	}
	return held, func() { armed.Store(true) }
}

// takeRoleA is what the stand-in open takes of role A once its stand-in is ready (heldRoleA).
func (s *microVMStage) takeRoleA(roleInit int) heldRoleA {
	ready, err := s.awaitReady("a", nil)
	if err != nil {
		return heldRoleA{err: err}
	}
	watch, user, err := s.watchRoleA(ready, roleInit)
	if err != nil {
		return heldRoleA{err: err}
	}
	fd, err := unix.PidfdOpen(roleInit, 0)
	if err != nil {
		watch.close()
		_ = user.Close()
		return heldRoleA{err: fmt.Errorf("watch role A's role-init, pid %d: %w", roleInit, err)}
	}
	watch["role-init"] = fd
	return heldRoleA{watch: watch, user: user}
}

// startShim runs one generation of role over the stage's layout through role-init in microVM mode,
// with argv its shim and env added to the stage's own environment.
func (s *microVMStage) startShim(role string, generation uint64, argv, env []string) (*roleProcess, error) {
	return s.startShimInPod(role, generation, argv, env, "")
}

// startShimInPod is startShim in a pod whose vwsd serves its admin socket in adminDir, "" in a
// pod with no vwsd: the stage's cover with that directory (RoleCover.AdminDir).
func (s *microVMStage) startShimInPod(role string, generation uint64, argv, env []string, adminDir string) (*roleProcess, error) {
	cover := s.cover
	cover.AdminDir = adminDir
	process, err := newRoleProcess(RoleInitConfig{RoleCover: cover, Role: role, Generation: generation, MicroVM: true, Argv: argv, launch: s.launch},
		append(os.Environ(), env...), os.Stdout, os.Stderr)
	if err != nil {
		return nil, err
	}
	if err := process.start(); err != nil {
		return nil, err
	}
	return process, nil
}

// leftoverScript is each process role A's shim leaves (leaveRoleProcesses), run as `sh -c
// leftoverScript sh <name> <stays>`: it records every SIGTERM it gets in its own /tmp and leaves
// on it, or stays where stays is yes, says its pid once its trap is set, and waits on a sleep of
// its own, so a trapped signal ends the wait at once. Its loop starts a new sleep whenever its
// sleep ends, so it leaves on the stop only where its own SIGTERM is pending before its sleep's
// can end it, the order role-init's stop sends them in (descendantsIn): sent the sleep first, the
// shell started a sleep the stop never reached, and the drain of a shim that exits on its own ran
// to its bound.
const leftoverScript = `name=$1 stays=$2
trap 'echo TERM >>"/tmp/$name.terms"; [ "$stays" = yes ] || exit 0' TERM
echo $$ >"/tmp/$name.pid.new" && mv "/tmp/$name.pid.new" "/tmp/$name.pid"
while :; do /bin/sleep 600 & wait $!; done`

// leaveRoleProcesses starts the four processes role A leaves in every state row, each holding
// role-init's output as every process of a role does, and answers their pids once each has said it
// is ready: setsid, in a session of its own, which stays on SIGTERM where the plan says so; group,
// in a process group of its own; userns, in a user namespace nested under the shim's; and orphan,
// left by a shell that then exits, so its parent is role-init.
func leaveRoleProcesses(plan microVMAgentPlan) (map[string]int, error) {
	stays := "no"
	if plan.IgnoreTerm {
		stays = "yes"
	}
	for _, left := range []struct {
		name, stays string
		attr        *syscall.SysProcAttr
	}{
		{"setsid", stays, &syscall.SysProcAttr{Setsid: true}},
		{"group", "no", &syscall.SysProcAttr{Setpgid: true}},
		{"userns", "no", &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		}},
	} {
		process := exec.Command("/bin/sh", "-c", leftoverScript, "sh", left.name, left.stays)
		process.Stdout, process.Stderr = os.Stdout, os.Stderr
		process.SysProcAttr = left.attr
		if err := process.Start(); err != nil {
			return nil, fmt.Errorf("leave the %s process: %w", left.name, err)
		}
	}
	orphan := exec.Command("/bin/sh", "-c", `/bin/sh -c "$1" sh orphan no </dev/null &`, "sh", leftoverScript)
	orphan.Stdout, orphan.Stderr = os.Stdout, os.Stderr
	if err := orphan.Run(); err != nil {
		return nil, fmt.Errorf("leave the orphan: %w", err)
	}
	pids := map[string]int{}
	for _, name := range leftoverNames {
		path := "/tmp/" + name + ".pid"
		if !awaitPath(path, nil, plan.Deadline) {
			return nil, fmt.Errorf("the %s process never said it was ready", name)
		}
		spelled, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(spelled)))
		if err != nil {
			return nil, fmt.Errorf("the %s process wrote %q, not its pid", name, spelled)
		}
		pids[name] = pid
	}
	return pids, nil
}

// leaveRoleState is role A's shim of a state row: it leaves its four processes, says their pids,
// its own and role-init's (writeReady), waits for the stage to let it go, and then does what the
// row's shim does (microVMRow.Shim). A shim that catches SIGTERM registers for it first of all, so
// no stop reaches it unhandled.
func leaveRoleState(plan microVMAgentPlan, say func(key, value string)) error {
	terms := make(chan os.Signal, 8)
	if plan.Shim == "stop" || plan.Shim == "hang" || plan.Shim == "kill-init" {
		signal.Notify(terms, syscall.SIGTERM)
	}
	pids, err := leaveRoleProcesses(plan)
	if err != nil {
		return err
	}
	pids["shim"], pids["role-init"] = os.Getpid(), os.Getppid()
	if err := writeReady("/tmp/ready", pids); err != nil {
		return err
	}
	if !awaitPath("/tmp/go", nil, plan.Deadline) {
		return errors.New("the stage never let the shim go")
	}
	switch plan.Shim {
	case "exits":
		return nil
	case "stop":
		select {
		case <-terms:
		case <-time.After(time.Until(plan.Deadline)):
			return errors.New("no SIGTERM came")
		}
		count := 1
		time.Sleep(300 * time.Millisecond)
		if err := os.WriteFile("/tmp/saved", []byte("saved"), 0o600); err != nil {
			return err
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
		say("sigterms", strconv.Itoa(count))
		return nil
	case "orphan":
		orphan, err := leaveOrphan("0.5")
		if err != nil {
			return err
		}
		parent, _, _, err := procGroupStat(orphan)
		if err != nil {
			return fmt.Errorf("read the orphan: %w", err)
		}
		say("orphan-parent", strconv.Itoa(parent))
		say("role-init", strconv.Itoa(os.Getppid()))
		say("orphan", awaitReaped(orphan, plan.Deadline, procGroupStat))
		return nil
	case "hang":
		for range terms {
		}
		return nil
	case "kill-init":
		if err := syscall.Kill(os.Getppid(), syscall.SIGKILL); err != nil {
			return fmt.Errorf("kill role-init: %w", err)
		}
		for range terms {
		}
		return nil
	}
	number, ok := strings.CutPrefix(plan.Shim, "signal:")
	n, err := strconv.Atoi(number)
	if !ok || err != nil {
		return fmt.Errorf("no shim %q", plan.Shim)
	}
	// Whether the shim started with the signal ignored, read before its own Notify installs a
	// handler over an inherited ignore and hides it (groupShimSignal).
	sig := syscall.Signal(n)
	say("ignored", map[bool]string{true: "yes", false: "no"}[signal.Ignored(sig)])
	got := make(chan os.Signal, 1)
	signal.Notify(got, sig)
	if err := syscall.Kill(0, sig); err != nil {
		return fmt.Errorf("signal the shim's group: %w", err)
	}
	select {
	case <-got:
		say("signalled", "yes")
	case <-time.After(time.Until(plan.Deadline)):
		return errors.New("the signal sent to the group never reached the shim")
	}
	return nil
}
