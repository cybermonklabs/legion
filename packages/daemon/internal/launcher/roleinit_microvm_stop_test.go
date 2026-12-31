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

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

type microVMRow struct {
	Shim       string
	IgnoreTerm bool
	Stop       string
	DrainBound time.Duration
	Launcher   bool
	Grace      time.Duration
	HoldFails  bool
	LookFails  bool
	Unreadable bool
}

var leftoverNames = []string{"setsid", "group", "userns", "orphan"}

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

func TestAMicroVMGenerationKilledAtTheEndOfTheGraceEndsItsSurvivors(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	requireNamespaceParents(t)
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

func TestAMicroVMRoleInitKilledByARoleProcessLeavesNothingOfTheRole(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	requireNamespaceParents(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "kill-init", IgnoreTerm: true, Launcher: true}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage exit-signal", "killed", "the generation's exit is role-init's kill"},
		{"stage next-start", "admitted", "the role's next generation starts"},
	})
}

func TestAMicroVMRoleInitTheLauncherCanNeitherHoldNorLookUnderIsKeptUntilItCan(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	requireNamespaceParents(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "hang", IgnoreTerm: true, Launcher: true, HoldFails: true, LookFails: true, Grace: time.Second}})
	if refusal := report["stage start-a"]; !strings.Contains(refusal, "end role-init and the processes it started") {
		t.Errorf("the launcher answered role A's start %q, want a refusal saying it could not end what role-init started\n%s", refusal, output)
	}
	if gone := report["stage early-gone"]; gone == "yes" || gone == "" {
		t.Errorf("role A's processes are gone: %q, want them still running: the case needs them\n%s", gone, output)
	}
	if answer := report["stage stop"]; !strings.Contains(answer, "cannot yet tell") {
		t.Errorf("the stop was answered %q while role A's processes run, want a refusal\n%s", answer, output)
	}
	if answer := report["stage early-start"]; !strings.Contains(answer, "still running") {
		t.Errorf("role A's next start was answered %q while its earlier processes run, want a refusal\n%s", answer, output)
	}
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{{"stage next-start", "admitted", "the role's next generation starts once a look has worked"}})
}

func TestAMicroVMRoleThatMayStillRunIsNotStoppedAndStartsNoOtherGeneration(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	requireNamespaceParents(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "kill-init", IgnoreTerm: true, Launcher: true, Unreadable: true, Grace: time.Second}})
	if left := report["stage a-left"]; left == "none" || left == "" {
		t.Errorf("role A left %q, want processes that still run: the case needs them\n%s", left, output)
	}
	if answer := report["stage stop"]; !strings.Contains(answer, "cannot yet tell") {
		t.Errorf("the stop was answered %q while role A's processes run, want a refusal\n%s", answer, output)
	}
	if answer := report["stage next-start"]; !strings.Contains(answer, "still running") {
		t.Errorf("role A's next start was answered %q while its earlier processes run, want a refusal\n%s", answer, output)
	}
	requireReadings(t, report, output, []reading{
		{"stage exit-signal", "killed", "the daemon still learns that the generation exited"},
		{"stage exit-told-first", "true", "the daemon learns it before the stop's answer, which its release of the claim reads it after"},
	})
}

func TestAMicroVMRoleThatItsRoleInitEndedIsStoppedWhereTheLauncherCannotLook(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	requireNamespaceParents(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "state", Row: microVMRow{Shim: "stop", Launcher: true, Unreadable: true, Grace: 5 * time.Second}})
	requireRoleEnded(t, report, output)
	requireReadings(t, report, output, []reading{
		{"stage stop", "ok", "role-init found nothing left of the role"},
		{"stage next-start", "admitted", "the role's next generation starts"},
	})
}

func TestAMicroVMRoleInitWhoseNamespaceTheLauncherCannotHoldStartsNoRole(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	requireNamespaceParents(t)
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

type reading struct{ key, value, why string }

func requireReadings(t *testing.T, report map[string]string, output string, readings []reading) {
	t.Helper()
	for _, want := range readings {
		if got, ok := report[want.key]; !ok || got != want.value {
			t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
		}
	}
}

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

func requireTerms(t *testing.T, report map[string]string, output string, names ...string) {
	t.Helper()
	for _, name := range names {
		if got := report["stage "+name+"-terms"]; got != "1" {
			t.Errorf("the %s process role A left recorded %q SIGTERMs, want the one role-init sends\n%s", name, got, output)
		}
	}
}

type stagedGeneration struct {
	t       *testing.T
	who     string
	process *roleProcess
	raw     []byte
	ended   chan struct{}
}

func running(t *testing.T, who string, process *roleProcess) *stagedGeneration {
	role := &stagedGeneration{t: t, who: who, process: process, ended: make(chan struct{})}
	go func() { role.raw, _ = io.ReadAll(process.status); close(role.ended) }()
	return role
}

func (r *stagedGeneration) finish() {
	testwait.Receive(r.t, r.who+"'s role-init to report its shim's status", r.ended)
	_ = r.process.status.Close()
	finishGeneration(r.t, r.who, r.process, r.raw)
}

type pidfdWatch map[string]int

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

func (w pidfdWatch) running() []string {
	names := slices.Sorted(maps.Keys(w))
	var ended unix.FdSet
	for {
		ended.Zero()
		for _, fd := range w {
			ended.Set(fd)
		}
		_, err := unix.Select(unix.FD_SETSIZE, &ended, nil, nil, &unix.Timeval{})
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EINTR) {
			panic(fmt.Sprintf("whether %s still run cannot be read: %v", strings.Join(names, ", "), err))
		}
	}
	var left []string
	for _, name := range names {
		if !ended.IsSet(w[name]) {
			left = append(left, name)
		}
	}
	return left
}

func (w pidfdWatch) gone() string {
	if left := w.running(); len(left) > 0 {
		return "no: " + strings.Join(left, ", ") + " still running"
	}
	return "yes"
}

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

func writeReady(path string, pids map[string]int) error {
	var body strings.Builder
	for _, name := range slices.Sorted(maps.Keys(pids)) {
		fmt.Fprintf(&body, "%s %d\n", name, pids[name])
	}
	return controllerLiveWrite(path, body.String())
}

func (s *microVMStage) roleTmp(role, name string) string {
	return filepath.Join(s.cover.TempDir, role, "tmp", name)
}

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

func (s *microVMStage) termsIn(name string) int {
	body, err := os.ReadFile(s.roleTmp("a", name+".terms"))
	if err != nil {
		return 0
	}
	return strings.Count(string(body), "TERM")
}

func leftInUserNamespace(user *os.File) string {
	hold := roleHold{links: map[string]string{}, user: user}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return "unreadable: " + err.Error()
	}
	entries = slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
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

type microVMRecorder struct {
	Record, Ready string
	ExitOnTerm    bool
}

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

func recorderStart(t *testing.T, record, ready string, exitOnTerm bool) (argv, env []string, err error) {
	body, err := json.Marshal(microVMRecorder{Record: record, Ready: ready, ExitOnTerm: exitOnTerm})
	if err != nil {
		return nil, nil, err
	}
	return append([]string{stageSelf}, reentry(t, "TestMicroVMRecorderHelper")...), []string{microVMRecorderEnv + "=" + string(body)}, nil
}

type microVMSentinel struct {
	cmd    *exec.Cmd
	record string
	watch  pidfdWatch
}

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

func (sn *microVMSentinel) end() {
	_ = sn.cmd.Process.Kill()
	_ = sn.cmd.Wait()
	sn.watch.close()
}

func (s *microVMStage) reportUntouched(bWatch pidfdWatch, sentinel *microVMSentinel) {
	fmt.Printf("stage b-alive=%s\n", bWatch.alive())
	fmt.Printf("stage b-signals=%s\n", signalsIn(s.roleTmp("b", "signals")))
	fmt.Printf("stage sentinel-alive=%s\n", sentinel.watch.alive())
	fmt.Printf("stage sentinel-signals=%s\n", signalsIn(sentinel.record))
}

func (s *microVMStage) reportRoleA(watch pidfdWatch, user *os.File) {
	fmt.Printf("stage a-gone=%s\n", watch.gone())
	fmt.Printf("stage a-left=%s\n", leftInUserNamespace(user))
	for _, name := range leftoverNames {
		fmt.Printf("stage %s-terms=%d\n", name, s.termsIn(name))
	}
	fmt.Printf("stage saved=%s\n", presence(s.roleTmp("a", "saved")))
}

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

func (s *microVMStage) launcherState(sentinel *microVMSentinel) error {
	row := s.plan.Row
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
	var held <-chan heldRoleA
	armHold, lookAgain := func() {}, func() error { return nil }
	if row.HoldFails {
		held, armHold, lookAgain = s.failRoleAHold(row.LookFails)
	}
	if row.Unreadable {
		armHold = breakNextHold()
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		err := Run(ctx, Config{
			Connect: "tcp://" + listener.Addr().String(), Sandbox: "legion-legion-legion-208", PodUID: "pod-1",
			RolesDir: s.cover.RolesDir, Roles: []string{"a", "b"}, Stdout: os.Stdout, Stderr: os.Stdout,
			StopGrace: 5 * time.Second, MicroVM: true,
			roleHome: s.cover.Home, roleHomeMounts: s.cover.HomeMounts, roleFixedRoot: s.cover.FixedRoot, roleTempDir: s.cover.TempDir,
			roleHomeLayers: s.cover.homeLayersRoot(), roleInitLaunch: s.launch,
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
		armHold()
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
			fmt.Printf("stage stop=%s\n", oneLine(stopped.Error))
			last := conns["a"].latest.LastExit
			fmt.Printf("stage exit-told-first=%t\n", last != nil && last.Generation == 1)
		case row.LookFails:
			return errors.New("the launcher answered role A's stop OK while it could not look for role A's processes")
		default:
			fmt.Println("stage stop=ok")
		}
		fmt.Printf("stage stop-took=%s\n", took)
		fmt.Printf("stage stop-bound=%s\n", row.Grace+roleNamespaceDrain)
	}
	if row.LookFails {
		fmt.Printf("stage early-gone=%s\n", watch.gone())
		early := conns["a"].start(shimwire.LauncherStart{ID: "start-a-early", Generation: 2, Argv: []string{"/bin/sh", "-c", "exec /bin/sleep 600"}})
		fmt.Printf("stage early-start=%s\n", early.Error)
		if err := lookAgain(); err != nil {
			return err
		}
	}
	if !row.HoldFails || row.LookFails {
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

type heldRoleA struct {
	watch pidfdWatch
	user  *os.File
	err   error
}

var failRoleAHoldError = errors.New("the stand-in open refuses role A's user namespace")

func (s *microVMStage) failRoleAHold(lookFails bool) (<-chan heldRoleA, func(), func() error) {
	var files syscall.Rlimit
	open := holdRoleNamespace
	var armed atomic.Bool
	held := make(chan heldRoleA, 1)
	holdRoleNamespace = func(roleInit int) (*os.File, error) {
		if !armed.CompareAndSwap(true, false) {
			return open(roleInit)
		}
		taken := s.takeRoleA(roleInit)
		if lookFails && taken.err == nil {
			taken.err = errors.Join(syscall.Getrlimit(syscall.RLIMIT_NOFILE, &files),
				syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: 0, Max: files.Max}))
		}
		held <- taken
		return nil, failRoleAHoldError
	}
	return held, func() { armed.Store(true) }, func() error { return syscall.Setrlimit(syscall.RLIMIT_NOFILE, &files) }
}

func breakNextHold() func() {
	open := holdRoleNamespace
	var armed atomic.Bool
	holdRoleNamespace = func(roleInit int) (*os.File, error) {
		file, err := open(roleInit)
		if err == nil && armed.CompareAndSwap(true, false) {
			_ = file.Close()
		}
		return file, err
	}
	return func() { armed.Store(true) }
}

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

func (s *microVMStage) startShim(role string, generation uint64, argv, env []string) (*roleProcess, error) {
	return s.startShimInPod(role, generation, argv, env, "")
}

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

const leftoverScript = `name=$1 stays=$2
trap 'echo TERM >>"/tmp/$name.terms"; [ "$stays" = yes ] || exit 0' TERM
echo $$ >"/tmp/$name.pid.new" && mv "/tmp/$name.pid.new" "/tmp/$name.pid"
while :; do /bin/sleep 600 & wait $!; done`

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

type leftRole struct {
	manager *manager
	active  *child
	left    pidfdWatch
	user    *os.File
}

func roleThatLeavesAProcess(t *testing.T, roleInit string) *leftRole {
	t.Helper()
	left := exec.Command("/bin/sleep", "600")
	left.SysProcAttr = &syscall.SysProcAttr{}
	enterRoleUserNamespace(os.Getuid())(left.SysProcAttr)
	if err := left.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = left.Process.Kill(); _ = left.Wait() })
	watch, err := watchProcesses(map[string]int{"left": left.Process.Pid})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watch.close)
	user, err := os.Open(fmt.Sprintf("/proc/%d/ns/user", left.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = user.Close() })
	unreadable, err := os.Open("/proc/self/ns/user")
	if err != nil {
		t.Fatal(err)
	}
	_ = unreadable.Close()

	out := &lockedBuffer{}
	m := &manager{role: "tester", namespaced: true, guard: &pidGuard{}, scope: 1, cfg: Config{MicroVM: true},
		log: &roleLog{stdout: out, stderr: out}, requests: map[string]request{}}
	_, m.stderr = m.log.writers("tester")
	ready, started, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ready.Close() })
	cmd := exec.Command("/bin/sh", "-c", roleInit)
	cmd.Stdout = started
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = started.Close()
	if _, err := ready.Read(make([]byte, 1)); err != nil {
		t.Fatalf("read that role-init's stand-in is up: %v", err)
	}
	space := &roleSpace{init: cmd.Process.Pid, user: unreadable}
	m.spaces = map[*roleSpace]bool{space: true}
	active := &child{generation: 1, pid: cmd.Process.Pid, process: cmd.Process, dir: t.TempDir(), space: space,
		unproven: make(chan struct{}), done: make(chan struct{})}
	m.child = active
	go m.wait(cmd, active)
	return &leftRole{manager: m, active: active, left: watch, user: user}
}

func (r *leftRole) stop(grace time.Duration) shimwire.LauncherStopResult {
	return r.manager.stop(shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: int(grace.Milliseconds())})
}

func TestAStopWhoseLookForWhatTheRoleLeftFailsIsNotAnsweredOK(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	requireNamespaceParents(t)
	role := roleThatLeavesAProcess(t, "echo up; exec /bin/sleep 600")
	answer := role.stop(200 * time.Millisecond)
	if alive := role.left.alive(); alive != "yes" {
		t.Fatalf("the process the role left is alive: %s, want yes: the case needs one that still runs", alive)
	}
	if answer.OK {
		t.Fatalf("the stop answered %+v while a process of the role still runs", answer)
	}
	m := role.manager
	m.mu.Lock()
	child, exit := m.child, m.lastExit
	m.mu.Unlock()
	if child != role.active || exit == nil || exit.Generation != 1 {
		t.Fatalf("the launcher reports child %v and exit %+v, want generation 1 as both: it exited, and it may still run", child, exit)
	}

	m.mu.Lock()
	role.active.space.user = role.user
	m.mu.Unlock()
	testwait.Receive(t, "the launcher's next look to find the role ended", role.active.done)
	if gone := role.left.gone(); gone != "yes" {
		t.Fatalf("the process the role left is gone: %s, want yes once the look works", gone)
	}
	m.mu.Lock()
	child = m.child
	m.mu.Unlock()
	if child != nil {
		t.Fatalf("the launcher still reports child %+v after its role ended", child)
	}
	if again := role.stop(200 * time.Millisecond); !again.OK {
		t.Fatalf("the same stop asked again once the role has ended answered %+v, want OK", again)
	}
}

func TestAStopIsAnsweredOKWhereRoleInitEndedItsRoleAndTheLauncherCannotLook(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	role := roleThatLeavesAProcess(t, "trap 'kill $!; exit 0' TERM; /bin/sleep 600 & echo up; wait")
	if answer := role.stop(waitBound(t)); !answer.OK {
		t.Fatalf("the stop answered %+v, want OK: role-init exited 0, which it does only once nothing of its role is left", answer)
	}
}

const (
	unheldHelperEnv   = "LEGION_TEST_UNHELD_ROLE_INIT"
	unheldAgentRunEnv = "LEGION_TEST_UNHELD_AGENT_RUN"
)

func TestARoleInitThatDiesBeforeTheLauncherHoldsItIsNotForgotten(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	requireNamespaceParents(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, reentry(t, "TestUnheldRoleInitHelper")...)
	helper.Env = append(os.Environ(), unheldHelperEnv+"=1")
	if output, err := helper.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestUnheldRoleInitHelper(t *testing.T) {
	if os.Getenv(unheldHelperEnv) == "" {
		return
	}
	// The stand-in inherits this. Role-init catches SIGTERM; a program that does not can die of the one
	// that comes after its SIGSTOP, because the kernel delivers the lower number first.
	signal.Ignore(syscall.SIGTERM)
	started := filepath.Join(t.TempDir(), "started")
	out := &lockedBuffer{}
	m := &manager{role: "tester", namespaced: true, private: t.TempDir(), guard: &pidGuard{}, log: &roleLog{stdout: out, stderr: out}, requests: map[string]request{},
		cfg: Config{RolesDir: t.TempDir(), MicroVM: true, StopGrace: time.Second, roleInitLaunch: func(RoleInitConfig) ([]string, []string, error) {
			return []string{"/bin/sh", "-c", "/bin/sleep 600 >/dev/null 2>&1 3>&- & echo $! > " + started + ".new; mv " + started + ".new " + started + "; wait"}, nil, nil
		}}}
	_, m.stderr = m.log.writers("tester")
	open := holdRoleNamespace
	var refuse atomic.Bool
	refuse.Store(true)
	var watch pidfdWatch
	holdRoleNamespace = func(roleInit int) (*os.File, error) {
		if !refuse.Load() {
			return open(roleInit)
		}
		if watch == nil {
			if !awaitPath(started, nil, time.Now().Add(waitBound(t))) {
				t.Error("role-init's stand-in started no process")
			}
			raw, _ := os.ReadFile(started)
			pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
			watch, _ = watchProcesses(map[string]int{"left": pid})
			_ = syscall.Kill(roleInit, syscall.SIGKILL)
			testwait.Eventually(t, "role-init's stand-in to be dead and not reaped", func() bool {
				state, _, _, _ := statStateParentAndGroup("/proc", roleInit)
				return exitedState(state)
			})
		}
		return nil, syscall.EMFILE
	}
	start := func(generation uint64) shimwire.LauncherStartResult {
		return m.start(context.Background(), shimwire.LauncherStart{ID: fmt.Sprintf("start-%d-%t", generation, refuse.Load()), Generation: generation, Argv: []string{"/bin/true"}}, startMark{received: time.Now()})
	}
	if first := start(1); first.OK {
		t.Fatalf("start 1 = %+v, want it refused: its role-init was never held", first)
	}
	defer watch.close()
	stopped := m.stop(shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 200})
	next := start(2)
	if alive := watch.alive(); alive != "yes" {
		t.Fatalf("what the dead role-init started is alive: %s, want yes: the case needs it", alive)
	}
	if stopped.OK || !strings.Contains(stopped.Error, "cannot yet tell") || next.OK {
		t.Fatalf("with what role-init started still running, stop 1 = %+v and start 2 = %+v, want both refused", stopped, next)
	}
	m.mu.Lock()
	kept := m.child
	m.mu.Unlock()
	refuse.Store(false)
	testwait.Receive(t, "the launcher to end what the dead role-init started", kept.done)
	if gone := watch.gone(); gone != "yes" {
		t.Fatalf("what the dead role-init started is gone: %s, want yes", gone)
	}
	if again := start(2); !again.OK {
		t.Fatalf("start 2 once nothing of generation 1 is left = %+v, want OK", again)
	}
	if stopped := m.stop(shimwire.LauncherStop{ID: "stop-2", Generation: 2, GraceMs: 200}); !stopped.OK {
		t.Fatalf("stop 2 = %+v, want OK", stopped)
	}
	refuse.Store(true)
	if third := start(3); third.OK {
		t.Fatalf("start 3 = %+v, want it refused: its role-init was never held", third)
	}
	m.mu.Lock()
	kept = m.child
	m.mu.Unlock()
	testwait.Eventually(t, "the role-init of a refused start to be stopped, so that it starts no agent", func() bool {
		state, _, _, _ := statStateParentAndGroup("/proc", kept.pid)
		return state == "T"
	})
	refuse.Store(false)
	testwait.Receive(t, "the launcher to end the role-init of the refused start", kept.done)
}

func TestAnAgentRunWhoseNamespaceIsNotHeldEndsWithTheLastSaveOfItsConversation(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	helper := exec.Command(ownExecutable(t), reentry(t, "TestUnheldAgentRunHelper")...)
	helper.Env = append(os.Environ(), unheldAgentRunEnv+"=1")
	if output, err := helper.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestUnheldAgentRunHelper(t *testing.T) {
	if os.Getenv(unheldAgentRunEnv) == "" {
		return
	}
	r := newRunKeeperRig(t)
	transcript, fixed := r.file(claudeSession), t.TempDir()
	m := &manager{role: "tester", namespaced: true, private: t.TempDir(), guard: &pidGuard{},
		log: &roleLog{stdout: r.log, stderr: r.log}, requests: map[string]request{},
		cfg: Config{RolesDir: t.TempDir(), MicroVM: true, StopGrace: time.Minute, roleFixedRoot: fixed,
			roleInitLaunch: func(RoleInitConfig) ([]string, []string, error) {
				return []string{"/bin/sh", "-c", `mkdir -p "$(dirname "$1")" && echo '{"n":1}' > "$1.new" && mv "$1.new" "$1" && exec /bin/sleep 600`,
					"sh", transcript}, nil, nil
			}}}
	_, m.stderr = m.log.writers("tester")
	heldRunner(m, func(ctx context.Context, host agentrun.Host, _ agentrun.Daemon) error {
		_, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/true"}})
		return err
	})
	open, asked := holdRoleNamespace, 0
	holdRoleNamespace = func(roleInit int) (*os.File, error) {
		if asked++; asked > 2 {
			return open(roleInit)
		}
		if !awaitPath(transcript, nil, time.Now().Add(waitBound(t))) {
			t.Error("role-init's stand-in wrote no transcript")
		}
		return nil, syscall.EMFILE
	}
	command := r.order(claudeSession)
	command.Files = map[string]string{"role.md": "the role"}
	command.Agent.RoleTextFile = filepath.Join(generationDir(filepath.Join(fixed, RolePrivateDir), command.Generation), "role.md")
	if result := m.start(context.Background(), command, startMark{received: time.Now()}); result.OK || !strings.Contains(result.Error, "hold role-init's user namespace") {
		t.Fatalf("the start = %+v, want it refused: its role-init was never held", result)
	}
	testwait.Eventually(t, "the generation of the refused start to end", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.lastExit != nil && m.lastExit.Generation == command.Generation
	})
	r.wantRow(transcript, "{\"n\":1}\n", "after the generation of the refused start")
}

const roleEndHelperEnv = "LEGION_TEST_ROLE_END"

func TestRoleInitSaysThatItCannotLookForWhatItsRoleLeft(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, reentry(t, "TestRoleEndHelper")...)
	helper.Env = append(os.Environ(), roleEndHelperEnv+"=1")
	output, err := helper.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "role end: not known") {
		t.Fatalf("role-init's end with no descriptor left to read /proc by: %v\n%s", err, output)
	}
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestRoleEndHelper(t *testing.T) {
	if os.Getenv(roleEndHelperEnv) == "" {
		return
	}
	left := exec.Command("/bin/sleep", "600")
	if err := left.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = left.Process.Kill(); _ = left.Wait() }()
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: 0, Max: 0}); err != nil {
		t.Fatal(err)
	}
	if _, in, err := inUserNamespaces(left.Process.Pid, []unix.Stat_t{{}}); err == nil {
		t.Fatalf("a process whose stat cannot be read is in the role's user namespace: %t with no error, want the error: it may be the role's", in)
	}
	if err := endRoleProcesses(RoleInitConfig{MicroVM: true, Stderr: os.Stderr}, true); errors.Is(err, ErrRoleLeft) {
		fmt.Println("role end: not known")
	} else {
		fmt.Println("role end:", err)
	}
}

const unreadableHelperEnv = "LEGION_TEST_UNREADABLE_PROCESS"

func TestRoleInitDoesNotCountAProcessItCannotReadAsGone(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, reentry(t, "TestUnreadableProcessHelper")...)
	helper.Env = append(os.Environ(), unreadableHelperEnv+"=1")
	helper.SysProcAttr = roleStageAttr()
	helper.SysProcAttr.Cloneflags &^= syscall.CLONE_NEWPID
	if output, err := helper.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

//nolint:paralleltest // a helper child, run in namespaces of its own; here it returns at once.
func TestUnreadableProcessHelper(t *testing.T) {
	if os.Getenv(unreadableHelperEnv) == "" {
		return
	}
	pids := map[string]int{}
	for _, name := range []string{"readable", "unreadable"} {
		process := exec.Command("/bin/sleep", "600")
		if err := process.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = process.Process.Kill() }()
		pids[name] = process.Process.Pid
	}
	watch, err := watchProcesses(pids)
	if err != nil {
		t.Fatal(err)
	}
	defer watch.close()
	makeUnreadable := func(pid int) {
		stat := fmt.Sprintf("/proc/%d/stat", pid)
		if err := unix.Mount("/proc/self/mem", stat, "", unix.MS_BIND, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := os.ReadFile(stat); !errors.Is(err, unix.EIO) {
			t.Fatalf("read %s: %v, want EIO: the case needs a process that cannot be read", stat, err)
		}
	}
	makeUnreadable(pids["unreadable"])
	if err := signalDescendants(os.Getpid(), syscall.SIGTERM); err == nil {
		t.Error("the signal to the role's processes reported no error, though one of them cannot be read")
	}
	testwait.Eventually(t, "the readable process to end by its SIGTERM", func() bool { return slices.Equal(watch.running(), []string{"unreadable"}) })
	if err := endRoleProcesses(RoleInitConfig{MicroVM: true, Stderr: os.Stderr}, true); !errors.Is(err, ErrRoleLeft) {
		t.Errorf("role-init's end while a process it cannot read still runs: %v, want ErrRoleLeft", err)
	}
	if left := watch.running(); !slices.Equal(left, []string{"unreadable"}) {
		t.Errorf("still running: %v, want the process that cannot be read: the case needs it", left)
	}

	unheld := exec.Command("/bin/sh", "-c", "/bin/sleep 600 & /bin/sleep 600 & wait")
	if err := unheld.Start(); err != nil {
		t.Fatal(err)
	}
	started := testwait.Until(t, "the unheld role-init to start two processes", func() ([]descendant, bool) {
		listed, _ := roleDescendants(unheld.Process.Pid)
		return listed, len(listed) == 2
	})
	children, err := watchProcesses(map[string]int{"unreadable": started[0].pid, "readable": started[1].pid})
	if err != nil {
		t.Fatal(err)
	}
	defer children.close()
	defer func() { _ = syscall.Kill(started[0].pid, syscall.SIGKILL) }()
	makeUnreadable(started[0].pid)
	if err := endUnheldRoleInit(unheld.Process.Pid); err == nil {
		t.Error("the end of an unheld role-init reported no error, though one of its processes cannot be read")
	}
	_ = unheld.Wait()
	if left := children.running(); !slices.Equal(left, []string{"unreadable"}) {
		t.Errorf("still running after the end of an unheld role-init: %v, want only the process that cannot be read", left)
	}
}
