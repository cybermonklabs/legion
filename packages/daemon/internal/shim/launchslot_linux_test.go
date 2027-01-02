//go:build linux

package shim_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/launchreport"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

const (
	slotTargetWord  = "launch-slot-test-target"
	slotProbeWord   = "launch-slot-test-probe"
	slotViaVariable = "LAUNCH_SLOT_TEST_VIA"
	slotCanary      = "LAUNCH_SLOT_TEST_CANARY"
	slotGeneration  = "7"
	slotShutWindow  = 1500 * time.Millisecond
	slotWait        = 30 * time.Second
)

// runLaunchSlotProcess runs this test binary as the Legion CLI's hidden worker-shim launch
// subcommands, and as the stand-in target and probes of a slot.
func runLaunchSlotProcess(args []string) (int, bool) {
	switch {
	case len(args) > 2 && args[1] == "worker-shim" && args[2] == shimwire.LaunchSlotSubcommand:
		return shim.RunLaunchSlot(args[3:], os.Stderr), true
	case len(args) > 2 && args[1] == "worker-shim" && args[2] == shimwire.LaunchHelperSubcommand:
		return shim.RunLaunchHelper(args[3:], os.Stderr), true
	case len(args) >= 4 && args[1] == slotTargetWord:
		return slotTarget(args[2], args[3]), true
	case len(args) == 3 && args[1] == slotProbeWord:
		if err := recordSlotProcess(args[2]); err != nil {
			fmt.Fprintln(os.Stderr, "launch slot probe:", err)
			return 3, true
		}
		return 0, true
	}
	return 0, false
}

// slotTarget records what it holds, then holds its entry gate until the test closes it.
func slotTarget(record, gate string) int {
	if err := recordSlotProcess(record); err != nil {
		fmt.Fprintln(os.Stderr, "launch slot target:", err)
		return 3
	}
	conn, err := net.Dial("unix", gate)
	if err != nil {
		fmt.Fprintln(os.Stderr, "launch slot target: dial the entry gate:", err)
		return 3
	}
	_, _ = io.Copy(io.Discard, conn)
	_ = conn.Close()
	return 0
}

type slotSocket struct {
	FD   int
	Ino  uint64
	Type int
}

type slotRecord struct {
	PID, PPID    int
	Args, Env    []string
	Sockets      []slotSocket
	Data         []string
	DataErr      string
	DataReadOnly bool
	UserNS       string
}

// recordSlotProcess writes this process's identity, every socket descriptor it holds by inode and
// type, its environment, the launch data its environment names, and its user namespace.
func recordSlotProcess(path string) error {
	r := slotRecord{PID: os.Getpid(), PPID: os.Getppid(), Args: os.Args, Env: os.Environ()}
	r.Sockets = socketsHeld()
	if text := os.Getenv(shimwire.LaunchDataVariable); text != "" {
		fd, err := strconv.Atoi(text)
		if err != nil {
			r.DataErr = err.Error()
		} else {
			flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
			r.DataReadOnly = err == nil && flags&unix.O_ACCMODE == unix.O_RDONLY
			r.Data, err = shimwire.DecodeLaunchData(io.NewSectionReader(os.NewFile(uintptr(fd), "launch-data"), 0, shimwire.MaxLaunchData+8))
			if err != nil {
				r.DataErr = err.Error()
			}
		}
	}
	r.UserNS, _ = os.Readlink("/proc/self/ns/user")
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".part", body, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".part", path)
}

// socketsHeld lists this process's socket descriptors by inode and socket type.
func socketsHeld() []slotSocket {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return nil
	}
	var held []slotSocket
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		var st unix.Stat_t
		if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFSOCK {
			continue
		}
		kind, _ := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
		held = append(held, slotSocket{FD: fd, Ino: st.Ino, Type: kind})
	}
	return held
}

func (r slotRecord) holding(ino uint64) []slotSocket {
	return slices.DeleteFunc(slices.Clone(r.Sockets), func(s slotSocket) bool { return s.Ino != ino })
}

func (r slotRecord) env(name string) (string, bool) { return envLookup(r.Env, name) }

func envLookup(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value, true
		}
	}
	return "", false
}

func reservedHeld(env []string) []string {
	var held []string
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); slices.Contains(shimwire.ReservedLaunchNames, name) {
			held = append(held, entry)
		}
	}
	return held
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// slotRig is one reporting generation as the launcher would hand it to the worker shim: a launch
// report socket pair whose sender the actual worker-shim parser binds from its descriptor number.
type slotRig struct {
	cli, entry, wrapper string
	dir, record, gate   string
	path, token         string
	daemon              *stub
	receiver            *os.File
	senderFD            int
	senderIno           uint64
	bound               bool
	entered             chan net.Conn
	filled              int
}

func newSlotRig(t *testing.T, wrapperBody string, fill bool) *slotRig {
	t.Helper()
	cli, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := &slotRig{cli: cli, entry: cli, dir: t.TempDir(), entered: make(chan net.Conn, 4)}
	r.record = filepath.Join(r.dir, "target.json")
	r.wrapper = filepath.Join(r.dir, "outer-wrapper")
	if wrapperBody == "" {
		wrapperBody = slotViaVariable + "=wrapper exec " + shellQuote(cli) + ` "$@"` + "\n"
	}
	if err := testexec.WriteFile(r.wrapper, []byte("#!/bin/sh\n"+wrapperBody), 0o755); err != nil {
		t.Fatal(err)
	}
	r.token = filepath.Join(r.dir, "boot-token")
	if err := os.WriteFile(r.token, []byte(bootToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	receiver, sender, err := launchreport.Socketpair()
	if err != nil {
		t.Fatal(err)
	}
	r.receiver = receiver
	t.Cleanup(func() { _ = receiver.Close() })
	for fill {
		err := launchreport.Send(sender, launchreport.Commit, 0, nil)
		if errors.Is(err, unix.EAGAIN) {
			break
		}
		if err != nil || r.filled > 1<<20 {
			t.Fatalf("fill the report queue after %d packets: %v", r.filled, err)
		}
		r.filled++
	}
	// The parser takes ownership of a descriptor number that no *os.File of this test holds, as the
	// worker shim owns the one it inherits.
	raw, err := sender.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var dupErr error
	if err := raw.Control(func(fd uintptr) { r.senderFD, dupErr = unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 3) }); err != nil || dupErr != nil {
		t.Fatalf("duplicate the sender: %v %v", err, dupErr)
	}
	_ = sender.Close()
	var st unix.Stat_t
	if err := unix.Fstat(r.senderFD, &st); err != nil {
		t.Fatal(err)
	}
	r.senderIno = st.Ino
	t.Cleanup(func() {
		if !r.bound {
			_ = unix.Close(r.senderFD)
		}
	})

	r.gate = testtmp.Socket(t, "g")
	gate, err := net.Listen("unix", r.gate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Close() })
	go func() {
		for {
			conn, err := gate.Accept()
			if err != nil {
				return
			}
			r.entered <- conn
		}
	}()
	r.path = socketPath(t)
	r.daemon = listen(t, r.path)
	return r
}

// parse runs the actual worker-shim parser on a launcher's command line for argv.
func (r *slotRig) parse(t *testing.T, report bool, argv []string, extra ...string) shim.Config {
	t.Helper()
	flags := pflag.NewFlagSet("worker-shim", pflag.ContinueOnError)
	given := shim.RegisterFlags(flags)
	args := []string{"--connect", "unix://" + r.path, "--boot-token-file", r.token}
	if report {
		args = append(args,
			"--"+shimwire.LaunchReportFlag, strconv.Itoa(r.senderFD),
			"--"+shimwire.LaunchEntryFlag, r.entry,
			"--"+shimwire.LaunchExecFlag, r.wrapper,
			"--"+shimwire.LaunchGenerationFlag+"="+slotGeneration)
	}
	args = append(append(append(args, extra...), "--"), argv...)
	if err := flags.Parse(args); err != nil {
		t.Fatalf("parse %q: %v", args, err)
	}
	set := shim.Visited(flags)
	launch, err := given.BindLaunch(set)
	if report {
		r.bound = true
	}
	if err != nil {
		t.Fatalf("bind the launch slot: %v", err)
	}
	if (launch != nil) != report {
		t.Fatalf("the parser bound the launch %v, want a launch %t", launch, report)
	}
	if flags.ArgsLenAtDash() != 0 {
		t.Fatalf("the wrapped command did not follow --: %q", flags.Args())
	}
	cfg, err := given.Config(set, flags.Args(), launch)
	if err != nil {
		t.Fatalf("worker-shim config: %v", err)
	}
	cfg.Grace = grace
	return cfg
}

func (r *slotRig) direct() []string { return []string{r.entry, slotTargetWord, r.record, r.gate} }

func (r *slotRig) start(t *testing.T, cfg shim.Config) *running {
	t.Helper()
	sh := run(t, cfg, newClock())
	p := r.daemon.accept(t)
	p.expectHello(t)
	p.send(t, shimwire.HelloAck{})
	return sh
}

// awaitEntry waits for the target at its entry gate and reads its record. Closing the returned
// connection lets the target exit.
func (r *slotRig) awaitEntry(t *testing.T, sh *running) (net.Conn, slotRecord) {
	t.Helper()
	var conn net.Conn
	select {
	case conn = <-r.entered:
	case <-time.After(slotWait):
		t.Fatalf("the target never reached its entry gate; log:\n%s", sh.log)
	}
	t.Cleanup(func() { _ = conn.Close() })
	body, err := os.ReadFile(r.record)
	if err != nil {
		t.Fatal(err)
	}
	var rec slotRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatal(err)
	}
	return conn, rec
}

// shimHolds reports the descriptors of this process, the in-process worker shim, on the sender.
func (r *slotRig) shimHolds() []slotSocket {
	return slotRecord{Sockets: socketsHeld()}.holding(r.senderIno)
}

func (r *slotRig) receive(t *testing.T) (launchreport.Message, error) {
	t.Helper()
	msg, err := launchreport.Receive(r.receiver, time.Now().Add(10*time.Second))
	if msg.Process != nil {
		t.Cleanup(func() { _ = msg.Process.Close() })
	}
	return msg, err
}

func (r *slotRig) expectEOF(t *testing.T, what string) {
	t.Helper()
	if msg, err := r.receive(t); !errors.Is(err, io.EOF) {
		t.Fatalf("%s: the receiver read kind %d (%v), want EOF: a copy of the endpoint survives", what, msg.Kind, err)
	}
}

type slotSend struct {
	pid int
	err error
}

// hookSends records each completed slot send. A non-nil gate holds the shim after the send and
// before its release until the gate closes; release is the hook's answer.
func hookSends(t *testing.T, gate <-chan struct{}, release bool) <-chan slotSend {
	t.Helper()
	sent := make(chan slotSend, 4)
	restore := shim.SetSlotSent(func(pid int, err error) bool {
		sent <- slotSend{pid, err}
		if gate != nil {
			<-gate
		}
		return release
	})
	t.Cleanup(restore)
	return sent
}

func awaitSend(t *testing.T, sh *running, sent <-chan slotSend) slotSend {
	t.Helper()
	select {
	case s := <-sent:
		return s
	case <-time.After(slotWait):
		t.Fatalf("the shim never completed a slot send; log:\n%s", sh.log)
	}
	return slotSend{}
}

func (r *slotRig) expectTrusted(t *testing.T, rec slotRecord, pid int) {
	t.Helper()
	if rec.PID != pid {
		t.Fatalf("the target runs as pid %d, want the slot's pid %d", rec.PID, pid)
	}
	if via, _ := rec.env(slotViaVariable); via != "wrapper" {
		t.Fatalf("the target was not entered through the verified wrapper; env %q", rec.Env)
	}
	if want := r.direct(); !slices.Equal(rec.Args[1:], want[1:]) {
		t.Fatalf("the target's arguments are %q, want %q", rec.Args, want)
	}
	held := rec.holding(r.senderIno)
	named, _ := rec.env(shimwire.LaunchReportVariable)
	if len(held) != 1 || held[0].Type != unix.SOCK_SEQPACKET || strconv.Itoa(held[0].FD) != named {
		t.Fatalf("the target holds %+v of the report socket (inode %d), and %s=%q; want exactly the seqpacket endpoint it names", held, r.senderIno, shimwire.LaunchReportVariable, named)
	}
	want := map[string]string{
		"PATH":                            shimwire.LaunchStartupPath,
		shimwire.LaunchDataVariable:       strconv.Itoa(shimwire.LaunchDataFD),
		shimwire.LaunchHelperVariable:     r.cli,
		shimwire.LaunchGenerationVariable: slotGeneration,
	}
	for name, value := range want {
		if got, _ := rec.env(name); got != value {
			t.Fatalf("the target's startup environment has %s=%q, want %q; env %q", name, got, value, rec.Env)
		}
	}
	for _, name := range shimwire.LaunchWrapperNames {
		if got, ok := rec.env(name); !ok || got != wrapperInput(name) {
			t.Fatalf("the outer wrapper's startup environment has %s=%q (%t), want the caller's %q; env %q", name, got, ok, wrapperInput(name), rec.Env)
		}
	}
	allowed := slices.Concat(shimwire.LaunchStartupNames, shimwire.LaunchWrapperNames, []string{"PATH", slotViaVariable,
		shimwire.LaunchReportVariable, shimwire.LaunchDataVariable, shimwire.LaunchHelperVariable, shimwire.LaunchGenerationVariable,
		"PWD", "SHLVL", "_", "OLDPWD"})
	for _, entry := range rec.Env {
		if name, _, _ := strings.Cut(entry, "="); !slices.Contains(allowed, name) {
			t.Fatalf("the startup environment of a holder of the report endpoint carries %q", entry)
		}
	}
	if !rec.DataReadOnly || rec.DataErr != "" {
		t.Fatalf("the launch data descriptor is read-only %t (%s)", rec.DataReadOnly, rec.DataErr)
	}
	if canary, _ := envLookup(rec.Data, slotCanary); canary != "ordinary" {
		t.Fatalf("the launch data lost the ordinary environment: %q", rec.Data)
	}
	if held := reservedHeld(rec.Data); len(held) != 0 {
		t.Fatalf("the launch data carries the reserved %q", held)
	}
}

func (r *slotRig) expectOrdinary(t *testing.T, rec slotRecord) {
	t.Helper()
	if via, ok := rec.env(slotViaVariable); ok {
		t.Fatalf("the target was entered through the verified wrapper (%s=%s) with no released slot", slotViaVariable, via)
	}
	if held := rec.holding(r.senderIno); len(held) != 0 {
		t.Fatalf("the ordinary target holds the report socket (inode %d) as %+v", r.senderIno, held)
	}
	for _, entry := range rec.Env {
		if strings.HasPrefix(entry, "LEGION_LAUNCH") {
			t.Fatalf("the ordinary target's environment carries %q", entry)
		}
	}
	if canary, _ := rec.env(slotCanary); canary != "ordinary" {
		t.Fatalf("the ordinary target lost the ordinary environment: %q", rec.Env)
	}
	if path, _ := rec.env("PATH"); path != os.Getenv("PATH") {
		t.Fatalf("the ordinary target's PATH is %q, want the caller's %q", path, os.Getenv("PATH"))
	}
	if want := r.direct(); !slices.Equal(rec.Args, want) {
		t.Fatalf("the ordinary target's arguments are %q, want %q", rec.Args, want)
	}
}

func cmdline(pid int) string {
	body, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	return strings.ReplaceAll(string(body), "\x00", " ")
}

// wrapperInput is the caller's value of one of the names that the installed outer wrapper reads.
func wrapperInput(name string) string { return "caller-" + strings.ToLower(name) }

// callerEnvironment puts reserved names, loader hooks, an ordinary canary and the names the outer
// wrapper reads into the caller environment that the parser reads. The test is not parallel, so
// nothing else runs meanwhile.
func callerEnvironment(t *testing.T) {
	t.Setenv(shimwire.LaunchReportVariable, "3")
	t.Setenv(shimwire.LaunchHelperVariable, "/caller/helper")
	t.Setenv(shimwire.LaunchSessionVariable, "caller-session")
	t.Setenv(shimwire.LaunchedAgentVariable, "1:1")
	t.Setenv("BASH_ENV", "/caller/hook.sh")
	t.Setenv("NODE_OPTIONS", "--require=/caller/hook.js")
	t.Setenv(slotCanary, "ordinary")
	for _, name := range shimwire.LaunchWrapperNames {
		t.Setenv(name, wrapperInput(name))
	}
}

func TestShimWiresTheSlotAndNamesIt(t *testing.T) {
	callerEnvironment(t)

	t.Run("sent-before-start", func(t *testing.T) {
		r := newSlotRig(t, "", false)
		shut := make(chan struct{})
		sent := hookSends(t, shut, true)
		sh := r.start(t, r.parse(t, true, r.direct()))
		opened := false
		open := func() {
			if !opened {
				opened = true
				close(shut)
			}
		}
		t.Cleanup(open)

		send := awaitSend(t, sh, sent)
		if send.err != nil {
			t.Fatalf("the slot send failed: %v; log:\n%s", send.err, sh.log)
		}
		select {
		case <-r.entered:
			t.Fatalf("the target started while the send gate was still shut; log:\n%s", sh.log)
		case <-time.After(slotShutWindow):
		}
		if line := cmdline(send.pid); !strings.Contains(line, "worker-shim "+shimwire.LaunchSlotSubcommand) {
			t.Fatalf("pid %d left the trampoline while the send gate was still shut: %q", send.pid, line)
		}
		var ready []unix.PollFd
		if raw, err := r.receiver.SyscallConn(); err != nil {
			t.Fatal(err)
		} else if err := raw.Control(func(fd uintptr) {
			ready = []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
			_, _ = unix.Poll(ready, 0)
		}); err != nil {
			t.Fatal(err)
		}
		if ready[0].Revents&unix.POLLIN == 0 {
			t.Fatal("the completed slot send left no packet queued for the receiver")
		}

		open()
		gate, rec := r.awaitEntry(t, sh)
		r.expectTrusted(t, rec, send.pid)
		if held := r.shimHolds(); len(held) != 0 {
			t.Fatalf("the shim still holds the report socket as %+v after the release", held)
		}

		msg, err := r.receive(t)
		if err != nil || msg.Kind != launchreport.Slot || msg.Value != int64(send.pid) || msg.Sender.PID != os.Getpid() {
			t.Fatalf("the receiver read %+v (%v), want slot for pid %d from the shim %d", msg, err, send.pid, os.Getpid())
		}
		identity, err := launchreport.IdentifyProcess(msg.Process)
		if err != nil || identity.PID != send.pid {
			t.Fatalf("the slot's process descriptor names %+v (%v), want pid %d", identity, err, send.pid)
		}
		_ = gate.Close()
		if code := sh.wait(t); code != 0 {
			t.Fatalf("the shim exited %d; log:\n%s", code, sh.log)
		}
		r.expectEOF(t, "after the target exited")
	})

	t.Run("send-failure", func(t *testing.T) {
		r := newSlotRig(t, "", true)
		sent := hookSends(t, nil, true)
		sh := r.start(t, r.parse(t, true, r.direct()))
		send := awaitSend(t, sh, sent)
		if !errors.Is(send.err, unix.EAGAIN) {
			t.Fatalf("the slot send into a full queue returned %v, want EAGAIN", send.err)
		}
		gate, rec := r.awaitEntry(t, sh)
		if rec.PID != send.pid {
			t.Fatalf("the target runs as pid %d, want the slot's pid %d", rec.PID, send.pid)
		}
		r.expectOrdinary(t, rec)
		if held := reservedHeld(rec.Env); len(held) != 0 {
			t.Fatalf("the ordinary target of a reporting start carries the reserved %q", held)
		}
		if held := r.shimHolds(); len(held) != 0 {
			t.Fatalf("the shim still holds the report socket as %+v after a failed send", held)
		}
		sh.log.await(t, "was not sent, so it starts with no launch report", 1)
		for range r.filled {
			if msg, err := r.receive(t); err != nil || msg.Kind != launchreport.Commit {
				t.Fatalf("the receiver read %+v (%v) among the packets that filled its queue", msg, err)
			}
		}
		r.expectEOF(t, "after a failed send")
		_ = gate.Close()
		if code := sh.wait(t); code != 0 {
			t.Fatalf("the shim exited %d; log:\n%s", code, sh.log)
		}
	})

	t.Run("release-eof", func(t *testing.T) {
		r := newSlotRig(t, "", false)
		sent := hookSends(t, nil, false)
		sh := r.start(t, r.parse(t, true, r.direct()))
		send := awaitSend(t, sh, sent)
		if send.err != nil {
			t.Fatalf("the slot send failed: %v", send.err)
		}
		gate, rec := r.awaitEntry(t, sh)
		if rec.PID != send.pid {
			t.Fatalf("the target runs as pid %d, want the slot's pid %d", rec.PID, send.pid)
		}
		r.expectOrdinary(t, rec)
		if held := r.shimHolds(); len(held) != 0 {
			t.Fatalf("the shim still holds the report socket as %+v after closing the release unwritten", held)
		}
		if msg, err := r.receive(t); err != nil || msg.Kind != launchreport.Slot || msg.Value != int64(send.pid) {
			t.Fatalf("the receiver read %+v (%v), want the queued slot for pid %d", msg, err, send.pid)
		}
		r.expectEOF(t, "while the ordinary target runs")
		_ = gate.Close()
		if code := sh.wait(t); code != 0 {
			t.Fatalf("the shim exited %d; log:\n%s", code, sh.log)
		}
	})

	t.Run("respawn", func(t *testing.T) {
		r := newSlotRig(t, "", false)
		sent := hookSends(t, nil, true)
		cfg := r.parse(t, true, r.direct())
		first := r.start(t, cfg)
		send := awaitSend(t, first, sent)
		gate, rec := r.awaitEntry(t, first)
		r.expectTrusted(t, rec, send.pid)
		_ = gate.Close()
		if code := first.wait(t); code != 0 {
			t.Fatalf("the first shim exited %d; log:\n%s", code, first.log)
		}
		if held := r.shimHolds(); len(held) != 0 {
			t.Fatalf("the shim still holds the report socket as %+v after its slot's target exited", held)
		}
		if msg, err := r.receive(t); err != nil || msg.Kind != launchreport.Slot {
			t.Fatalf("the receiver read %+v (%v), want the first slot", msg, err)
		}
		r.expectEOF(t, "after the first slot")

		for _, respawn := range []struct {
			name string
			cfg  shim.Config
		}{
			{"the same bound launch", cfg},
			{"a start with no report flag", r.parse(t, false, r.direct())},
		} {
			if err := os.Remove(r.record); err != nil {
				t.Fatal(err)
			}
			sh := r.start(t, respawn.cfg)
			gate, rec := r.awaitEntry(t, sh)
			r.expectOrdinary(t, rec)
			if rec.PPID != os.Getpid() {
				t.Fatalf("%s: the respawned target's parent is %d, want the shim %d", respawn.name, rec.PPID, os.Getpid())
			}
			select {
			case s := <-sent:
				t.Fatalf("%s: the respawn sent another slot %+v", respawn.name, s)
			default:
			}
			_ = gate.Close()
			if code := sh.wait(t); code != 0 {
				t.Fatalf("%s: the shim exited %d; log:\n%s", respawn.name, code, sh.log)
			}
			if sh.log.count("sent the launch slot") != 0 {
				t.Fatalf("%s: the respawn started a slot; log:\n%s", respawn.name, sh.log)
			}
		}
		r.expectEOF(t, "after both respawns")
	})
}

// TestLaunchSlotConfinesPreparationAndHelpers runs the start script shape: its preparation, its
// background and substituted commands, and the wrapper's foreground and background helpers hold no
// report endpoint or launch variable and run in a child user namespace, while the wrapper holds the
// endpoint in the parent's.
func TestLaunchSlotConfinesPreparationAndHelpers(t *testing.T) {
	callerEnvironment(t)
	parentNS, err := os.Readlink("/proc/self/ns/user")
	if err != nil {
		t.Fatal(err)
	}
	cli, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	probe := func(dir, name string) string {
		return shellQuote(cli) + " " + slotProbeWord + " " + shellQuote(filepath.Join(dir, name+".json"))
	}
	shellStart := func(r *slotRig, setup string) []string {
		return append([]string{"/bin/sh", "-c", shimwire.AgentStartScript("set -eu\n"), shimwire.AgentStartName, "3", "/bin/sh", "-c", setup}, r.direct()...)
	}

	t.Run("probes", func(t *testing.T) {
		dir := t.TempDir()
		wrapper := `"$` + shimwire.LaunchHelperVariable + `" worker-shim ` + shimwire.LaunchHelperSubcommand + " -- " + probe(dir, "helper") + "\n" +
			`"$` + shimwire.LaunchHelperVariable + `" worker-shim ` + shimwire.LaunchHelperSubcommand + " -- " + probe(dir, "helper-background") + " &\nwait\n" +
			`helped=$("$` + shimwire.LaunchHelperVariable + `" worker-shim ` + shimwire.LaunchHelperSubcommand + " -- " + probe(dir, "helper-substituted") + ")\n" +
			slotViaVariable + "=wrapper exec " + shellQuote(cli) + ` "$@"` + "\n"
		r := newSlotRig(t, wrapper, false)
		setup := probe(dir, "setup") + "\n" + probe(dir, "setup-background") + " &\nwait\nsubstituted=$(" + probe(dir, "setup-substituted") + ")\n"
		sent := hookSends(t, nil, true)
		sh := r.start(t, r.parse(t, true, shellStart(r, setup)))
		send := awaitSend(t, sh, sent)
		gate, rec := r.awaitEntry(t, sh)
		r.expectTrusted(t, rec, send.pid)
		if rec.UserNS != parentNS {
			t.Fatalf("the wrapper's target runs in user namespace %s, want the parent's %s", rec.UserNS, parentNS)
		}
		for _, name := range []string{"setup", "setup-background", "setup-substituted", "helper", "helper-background", "helper-substituted"} {
			body, err := os.ReadFile(filepath.Join(dir, name+".json"))
			if err != nil {
				t.Fatalf("the %s probe left no record: %v; log:\n%s", name, err, sh.log)
			}
			var got slotRecord
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if held := got.holding(r.senderIno); len(held) != 0 {
				t.Fatalf("the %s probe holds the report socket (inode %d) as %+v", name, r.senderIno, held)
			}
			if held := reservedHeld(got.Env); len(held) != 0 {
				t.Fatalf("the %s probe's environment carries the reserved %q", name, held)
			}
			if canary, _ := got.env(slotCanary); canary != "ordinary" {
				t.Fatalf("the %s probe runs without the ordinary environment: %q", name, got.Env)
			}
			if got.UserNS == parentNS || got.UserNS == "" {
				t.Fatalf("the %s probe runs in user namespace %q, want a child of %s", name, got.UserNS, parentNS)
			}
		}
		_ = gate.Close()
		if code := sh.wait(t); code != 0 {
			t.Fatalf("the shim exited %d; log:\n%s", code, sh.log)
		}
	})

	t.Run("setup-failure", func(t *testing.T) {
		r := newSlotRig(t, "", false)
		sent := hookSends(t, nil, true)
		sh := r.start(t, r.parse(t, true, shellStart(r, "exit 7\n")))
		if send := awaitSend(t, sh, sent); send.err != nil {
			t.Fatalf("the slot send failed: %v", send.err)
		}
		if code := sh.wait(t); code != 7 {
			t.Fatalf("the shim exited %d after its setup exited 7; log:\n%s", code, sh.log)
		}
		select {
		case <-r.entered:
			t.Fatal("the target started after its setup failed")
		default:
		}
	})

	t.Run("refused-shape", func(t *testing.T) {
		r := newSlotRig(t, "", false)
		sent := hookSends(t, nil, true)
		other := append([]string{"/bin/sh", "-c", `exec "$@"`, "other"}, r.direct()...)
		sh := r.start(t, r.parse(t, true, other))
		gate, rec := r.awaitEntry(t, sh)
		if via, ok := rec.env(slotViaVariable); ok || len(rec.holding(r.senderIno)) != 0 {
			t.Fatalf("a command outside the start shapes got the report capability (%s=%s, %+v)", slotViaVariable, via, rec.holding(r.senderIno))
		}
		select {
		case s := <-sent:
			t.Fatalf("a command outside the start shapes sent slot %+v", s)
		default:
		}
		r.expectEOF(t, "for a command outside the start shapes")
		_ = gate.Close()
		_ = sh.wait(t)
	})
}

// TestTheRecordedVerdictGovernsTheSession checks the launcher's verdict on a recorded session before
// the virtual-workspace branch can choose one.
func TestTheRecordedVerdictGovernsTheSession(t *testing.T) {
	callerEnvironment(t)
	for _, tc := range []struct {
		name     string
		flags    []string
		words    []string
		refusal  string
		selector string
	}{
		{name: "inserted", flags: []string{"--launch-selector", "--resume", "--launch-session-id", "s-1"}, selector: "--resume"},
		{name: "explicit-match", flags: []string{"--launch-session-id", "s-1"}, words: []string{"--session-id=s-1"}},
		{name: "explicit-mismatch", flags: []string{"--launch-session-id", "s-1"}, words: []string{"--session-id", "s-2"}, refusal: "names \"s-2\""},
		{name: "explicit-and-inserted", flags: []string{"--launch-selector", "--session-id", "--launch-session-id", "s-1"}, words: []string{"--resume", "s-1"}, refusal: "names --resume itself"},
		{name: "none-for-explicit", flags: []string{"--launch-session-id", "s-1"}, words: []string{"--", "--session-id", "s-1"}, refusal: "names no selector"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSlotRig(t, "", false)
			sent := hookSends(t, nil, true)
			argv := append(r.direct(), tc.words...)
			sh := run(t, r.parse(t, true, argv, tc.flags...), newClock())
			p := r.daemon.accept(t)
			p.expectHello(t)
			p.send(t, shimwire.HelloAck{})
			if tc.refusal != "" {
				sh.awaitExit(t)
				if !strings.Contains(sh.err(), tc.refusal) || len(sent) != 0 {
					t.Fatalf("the shim returned %q with %d sends, want a refusal naming %q; log:\n%s", sh.err(), len(sent), tc.refusal, sh.log)
				}
				r.expectEOF(t, "after the refusal")
				return
			}
			awaitSend(t, sh, sent)
			gate, rec := r.awaitEntry(t, sh)
			if got, _ := rec.env(shimwire.LaunchSessionVariable); got != "s-1" {
				t.Fatalf("the wrapper got %s=%q, want s-1", shimwire.LaunchSessionVariable, got)
			}
			if got, ok := rec.env(shimwire.LaunchSelectorVariable); got != tc.selector || ok != (tc.selector != "") {
				t.Fatalf("the wrapper got %s=%q, want %q", shimwire.LaunchSelectorVariable, got, tc.selector)
			}
			for _, want := range []string{"LEGION_SESSION_ID=s-1", shimwire.RecordedIDVariable + "=s-1"} {
				if !slices.Contains(rec.Data, want) {
					t.Fatalf("the launch data lacks %s: %q", want, rec.Data)
				}
			}
			_ = gate.Close()
			_ = sh.wait(t)
		})
	}
}
