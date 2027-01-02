//go:build linux

package launcher

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/launchreport"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The launch identity cases run a reporting controller generation whose worker shim, slot and
// reported child are stand-ins from this binary, wired to the launcher's real report socket, its
// receiver, the generation's decision, the session proxy and its admission. The stand-ins act only
// when the case opens a gate, and say what they did in records the case reads.
const (
	// identityPlanEnv carries the case's plan to the shim stand-in, and through it to every stand-in.
	identityPlanEnv = "LEGION_LAUNCHER_TEST_IDENTITY_PLAN"
	// identityRoleEnv names the stand-in a process of this binary runs below the shim.
	identityRoleEnv = "LEGION_LAUNCHER_TEST_IDENTITY_ROLE"
)

func init() {
	mainHelpers[identityRoleEnv] = identityHelperMain
	shimStandIns[identityPlanEnv] = identityShimMain
}

// identityPlan is what the stand-ins of one generation do. The slot arms at Clock, the value of the
// case's decision clock when the generation started.
type identityPlan struct {
	Dir   string
	End   time.Time
	Agent string // the agent's executable, which the reported child runs
	Other string // another executable file of the same image: the slot runs it, and the exec case moves to it
	// Gated steps wait until the case opens them: "arm", "prepare", "commit".
	Gated []string
	// Shim faults: "non-shim-slot", "grandchild-slot", "wrong-slot-descriptor", "second-direct-slot",
	// "legacy-decoy", "secrets-helper".
	Shim []string
	// Slot faults: "malformed", "wrong-child-descriptor", "sibling", "twin", "extra".
	Slot []string
	// Child faults: "invalid-commit", "kernel-credential".
	Child []string
	// Late makes the reported child connect only after it committed, and ConnectGate only once the
	// case then opens its connect gate.
	Late, ConnectGate bool
	// NestedPID starts the slot in a user and PID namespace of its own below the shim's.
	NestedPID bool
	// Secrets is the secrets helper the shim starts under "secrets-helper".
	Secrets string
	Clock   int64
}

func loadIdentityPlan() identityPlan {
	var plan identityPlan
	if err := json.Unmarshal([]byte(os.Getenv(identityPlanEnv)), &plan); err != nil {
		fmt.Fprintln(os.Stderr, "identity stand-in:", err)
		os.Exit(2)
	}
	return plan
}

func (p identityPlan) has(list []string, name string) bool { return slices.Contains(list, name) }

// await waits until the case opens the gate named, and is false once the plan's end passed.
func (p identityPlan) await(name string) bool {
	for time.Now().Before(p.End) {
		if _, err := os.Stat(filepath.Join(p.Dir, "go-"+name)); err == nil {
			return true
		}
		time.Sleep(2 * time.Millisecond)
	}
	return false
}

// step waits for the gate of a gated step, and passes at once for one the plan does not gate.
func (p identityPlan) step(name string) bool {
	if !p.has(p.Gated, name) {
		return true
	}
	return p.await(name)
}

func (p identityPlan) say(name string, record any) {
	raw, err := json.Marshal(record)
	if err != nil {
		raw = []byte(strconv.Quote(err.Error()))
	}
	path := filepath.Join(p.Dir, name+".json")
	if os.WriteFile(path+".tmp", raw, 0o600) == nil {
		_ = os.Rename(path+".tmp", path)
	}
}

// read reads a value the case wrote for the stand-ins, waiting until it is there.
func (p identityPlan) read(name string) string {
	for time.Now().Before(p.End) {
		if body, err := os.ReadFile(filepath.Join(p.Dir, name)); err == nil {
			return strings.TrimSpace(string(body))
		}
		time.Sleep(2 * time.Millisecond)
	}
	return ""
}

func (p identityPlan) hold() {
	time.Sleep(time.Until(p.End))
	os.Exit(0)
}

// spawn starts executable as the stand-in role, with files from descriptor 3 on.
func (p identityPlan) spawn(executable, role string, files []*os.File, attr *syscall.SysProcAttr, args ...string) (*exec.Cmd, error) {
	cmd := exec.Command(executable, args...)
	if len(args) > 0 {
		cmd.Args = append([]string{executable}, args...)
	}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, identityRoleEnv+"=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, identityRoleEnv+"="+role)
	cmd.ExtraFiles = files
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.SysProcAttr = attr
	return cmd, cmd.Start()
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// identityShimRecord is what the shim stand-in sent.
type identityShimRecord struct {
	PID, Slot, Extra, Second, Decoy, Secrets int
	WrongErr, SlotErr, SecondErr             string
}

// identityShimMain stands in for a reporting worker shim: it takes the launcher's endpoint from its
// flag, reaps orphans, starts the slot and names it, then releases the slot.
func identityShimMain() int {
	takeDefaultTerm()
	plan := loadIdentityPlan()
	fdText, _ := (reportProbe{Args: os.Args[1:]}).flag(shimwire.LaunchReportFlag)
	fd, err := strconv.Atoi(fdText)
	if err != nil {
		fmt.Fprintln(os.Stderr, "identity shim: no report descriptor:", fdText)
		return 2
	}
	endpoint, err := launchreport.WireSlot(fd)
	if err != nil {
		fmt.Fprintln(os.Stderr, "identity shim:", err)
		return 2
	}
	_ = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
	record := identityShimRecord{PID: os.Getpid()}
	self, _ := os.Executable()
	if plan.has(plan.Shim, "non-shim-slot") {
		if _, err := plan.spawn(self, "impostor", []*os.File{endpoint}, nil); err == nil {
			plan.read("impostor-sent.json")
		}
	}
	if plan.has(plan.Shim, "grandchild-slot") {
		if _, err := plan.spawn(self, "middle", []*os.File{endpoint}, nil); err == nil {
			plan.read("impostor-sent.json")
		}
	}
	if plan.has(plan.Shim, "legacy-decoy") {
		if decoy, err := plan.spawn(plan.Agent, "decoy", nil, nil); err == nil {
			record.Decoy = decoy.Process.Pid
		}
	}
	if plan.has(plan.Shim, "secrets-helper") {
		helper := exec.Command(plan.Secrets, shimwire.AgentSecretsRenew)
		helper.Args = []string{plan.Secrets, shimwire.AgentSecretsRenew}
		helper.Env = append(os.Environ(), identityRoleEnv+"=secrets")
		if helper.Start() == nil {
			record.Secrets = helper.Process.Pid
		}
	}
	release, released, err := os.Pipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, "identity shim:", err)
		return 2
	}
	attr := &syscall.SysProcAttr{}
	if plan.NestedPID {
		attr.Cloneflags = syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}}
		attr.GidMappingsEnableSetgroups = false
	}
	slot, err := plan.spawn(plan.Other, "slot", []*os.File{endpoint, release}, attr)
	if err != nil {
		record.SlotErr = err.Error()
		plan.say("shim", record)
		plan.hold()
	}
	record.Slot = slot.Process.Pid
	if plan.has(plan.Shim, "wrong-slot-descriptor") {
		extra := exec.Command("/bin/sleep", "600")
		if extra.Start() == nil {
			record.Extra = extra.Process.Pid
			record.WrongErr = errText(sendProcess(endpoint, launchreport.Slot, record.Slot, record.Extra))
		}
		plan.say("shim-wrong", record)
		plan.await("shim-correct")
	}
	record.SlotErr = errText(launchreport.SendSlot(endpoint, record.Slot))
	if plan.has(plan.Shim, "second-direct-slot") {
		if second, err := plan.spawn(plan.Other, "second-slot", []*os.File{endpoint}, nil); err == nil {
			record.Second = second.Process.Pid
			record.SecondErr = errText(launchreport.SendSlot(endpoint, record.Second))
		}
	}
	_, _ = released.Write([]byte{1})
	_ = released.Close()
	_ = release.Close()
	_ = endpoint.Close()
	plan.say("shim", record)
	for time.Now().Before(plan.End) {
		var status unix.WaitStatus
		if _, err := unix.Wait4(-1, &status, 0, nil); errors.Is(err, unix.ECHILD) {
			time.Sleep(20 * time.Millisecond)
		}
	}
	return 0
}

// sendProcess sends kind naming value with a descriptor of pid.
func sendProcess(endpoint *os.File, kind launchreport.Kind, value, pid int) error {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return err
	}
	process := os.NewFile(uintptr(fd), "process")
	defer process.Close()
	return launchreport.Send(endpoint, kind, int64(value), process)
}

// identityPacket is one report packet with the given protocol bytes.
func identityPacket(protocol string, kind launchreport.Kind, value int64) []byte {
	packet := make([]byte, 16)
	copy(packet[:4], protocol)
	packet[4] = byte(kind)
	binary.LittleEndian.PutUint64(packet[8:], uint64(value))
	return packet
}

const identityProtocol = "LGR\x01"

func sendRaw(endpoint *os.File, packet, control []byte) error {
	raw, err := endpoint.SyscallConn()
	if err != nil {
		return err
	}
	var sendErr error
	if err := raw.Write(func(fd uintptr) bool {
		sendErr = unix.Sendmsg(int(fd), packet, control, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
		return true
	}); err != nil {
		return err
	}
	return sendErr
}

func credentials(pid int) []byte {
	return unix.UnixCredentials(&unix.Ucred{Pid: int32(pid), Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())})
}

// identitySlotRecord is what the slot stand-in sent.
type identitySlotRecord struct {
	PID, Child, Extra, Twin, Tries int
	Arm                            int64
	ChildTick, TwinTick            uint64
	MalformedErr, ArmErr           string
	WrongErr, PrepareErr           string
}

func identityHelperMain() {
	takeDefaultTerm()
	plan := loadIdentityPlan()
	switch role := os.Getenv(identityRoleEnv); role {
	case "slot", "second-slot":
		identitySlot(plan, role)
	case "agent", "decoy", "survivor", "reexec", "second-agent", "extra", "twin":
		identityAgent(plan, role)
	case "impostor":
		endpoint := os.NewFile(3, "report")
		child := exec.Command("/bin/sleep", "600")
		sent := ""
		if err := child.Start(); err != nil {
			sent = err.Error()
		} else {
			sent = errText(launchreport.SendSlot(endpoint, child.Process.Pid))
		}
		_ = endpoint.Close()
		plan.say("impostor-sent", map[string]any{"PID": os.Getpid(), "Named": child.Process.Pid, "Err": sent})
		plan.hold()
	case "middle":
		self, _ := os.Executable()
		endpoint := os.NewFile(3, "report")
		_, _ = plan.spawn(self, "impostor", []*os.File{endpoint}, nil)
		_ = endpoint.Close()
		plan.say("middle", map[string]any{"PID": os.Getpid()})
		plan.hold()
	default:
		plan.hold()
	}
}

// identitySlot stands in for the protected reaper as the slot: it arms at the plan's value of the
// case's decision clock, starts the agent and prepares it with that child's process descriptor.
func identitySlot(plan identityPlan, role string) {
	endpoint := os.NewFile(3, "report")
	record := identitySlotRecord{PID: os.Getpid()}
	if role == "slot" {
		release := os.NewFile(4, "release")
		_, _ = release.Read(make([]byte, 1))
		_ = release.Close()
	}
	child := "agent"
	if role == "second-slot" {
		child = "second-agent"
	}
	if plan.has(plan.Slot, "malformed") && role == "slot" {
		record.MalformedErr = errText(sendRaw(endpoint, identityPacket("BAD\x01", launchreport.Prepare, 1), nil))
	}
	if plan.has(plan.Slot, "close") && role == "slot" {
		_ = endpoint.Close()
		plan.say("slot-closed", record)
		plan.hold()
	}
	if role == "slot" && !plan.step("arm") {
		plan.hold()
	}
	record.Arm = plan.Clock
	record.ArmErr = errText(launchreport.Send(endpoint, launchreport.Arm, plan.Clock, nil))
	var agent, twin *exec.Cmd
	for record.Tries = 1; ; record.Tries++ {
		if plan.has(plan.Slot, "twin") && role == "slot" {
			twin, _ = plan.spawn(plan.Agent, "twin", nil, nil)
		}
		var err error
		agent, err = plan.spawn(plan.Agent, child, []*os.File{endpoint}, nil)
		if err != nil {
			record.PrepareErr = err.Error()
			plan.say("slot", record)
			plan.hold()
		}
		if twin == nil {
			break
		}
		record.ChildTick, _ = startTick(agent.Process.Pid)
		record.TwinTick, _ = startTick(twin.Process.Pid)
		if record.ChildTick == record.TwinTick || record.Tries >= 100 {
			record.Twin = twin.Process.Pid
			break
		}
		_ = agent.Process.Kill()
		_ = twin.Process.Kill()
		_ = agent.Wait()
		_ = twin.Wait()
	}
	record.Child = agent.Process.Pid
	if plan.has(plan.Slot, "extra") && role == "slot" {
		if extra, err := plan.spawn(plan.Agent, "extra", nil, nil); err == nil {
			record.Extra = extra.Process.Pid
		}
	}
	plan.say(role+"-armed", record)
	if role == "slot" && !plan.step("prepare") {
		plan.hold()
	}
	if role == "slot" && plan.has(plan.Slot, "wrong-child-descriptor") {
		extra := exec.Command("/bin/sleep", "600")
		if extra.Start() == nil {
			record.Extra = extra.Process.Pid
			record.WrongErr = errText(sendProcess(endpoint, launchreport.Prepare, record.Child, record.Extra))
		}
		plan.say("slot-wrong", record)
		plan.await("slot-correct")
	}
	if role == "slot" && plan.has(plan.Slot, "sibling") {
		sibling, err := strconv.Atoi(plan.read("sibling"))
		if err == nil {
			record.WrongErr = errText(sendProcess(endpoint, launchreport.Prepare, sibling, sibling))
		} else {
			record.WrongErr = err.Error()
		}
		plan.say("slot-wrong", record)
		plan.await("slot-correct")
	}
	record.PrepareErr = errText(sendProcess(endpoint, launchreport.Prepare, record.Child, record.Child))
	plan.say(role, record)
	go func() { _ = agent.Wait() }()
	if twin != nil {
		go func() { _ = twin.Wait() }()
	}
	if role == "slot" && plan.await("slot-exit") {
		os.Exit(0)
	}
	plan.hold()
}

// identityAgentRecord is what a stand-in agent saw.
type identityAgentRecord struct {
	PID, Parent       int
	Tick              uint64
	Exe               string
	Marker            string
	Dumpable          int
	Inode             uint64
	ConnectErr        string
	ForgedErr         string
	CommitErr         string
	Result            string
	Survivor          int
	SurvivorTick      uint64
	Waited, Responded time.Time
}

// identityAgent stands in for the reported agent and for the other processes that try the
// generation's session socket: it connects, commits where its plan says, and reports what the
// proxy answered. The agent then serves the case's later asks on gates.
func identityAgent(plan identityPlan, role string) {
	record := identityAgentRecord{PID: os.Getpid(), Parent: os.Getppid(), Marker: os.Getenv(shimwire.NotDumpableParentVariable)}
	record.Tick, _ = startTick(record.PID)
	record.Exe, _ = os.Readlink("/proc/self/exe")
	dumpable, _ := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
	record.Dumpable = dumpable
	plan.say(role+"-start", record)
	switch role {
	case "extra":
		plan.hold()
	case "twin":
		plan.await("twin-connect")
		record.Result = identityPing(plan, plan.read("socket"))
		plan.say("twin-result", record)
		plan.hold()
	case "survivor":
		plan.await("survivor-connect")
		record.Result = identityPing(plan, plan.read("socket"))
		plan.say("survivor-result", record)
		plan.hold()
	case "reexec":
		record.Result = identityPing(plan, plan.read("socket"))
		plan.say("reexec-result", record)
		plan.hold()
	case "decoy":
		plan.await("decoy-connect")
		record.Result = identityPing(plan, plan.read("socket"))
		plan.say("decoy-result", record)
		plan.hold()
	}
	endpoint := os.NewFile(3, "report")
	if role == "agent" {
		helper := exec.Command(plan.Agent, ompHelperPrefix+"broker")
		helper.Args = []string{plan.Agent, ompHelperPrefix + "broker"}
		helper.Env = append(slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, identityRoleEnv+"=") }),
			identityRoleEnv+"=helper")
		if plan.has(plan.Slot, "extra") && helper.Start() == nil {
			plan.say("helper", map[string]int{"PID": helper.Process.Pid})
		}
	}
	socket := plan.read("socket")
	var conn net.Conn
	connect := func() {
		var err error
		conn, err = net.DialTimeout("unix", socket, 10*time.Second)
		if err != nil {
			record.ConnectErr = err.Error()
			return
		}
		record.Inode = connInode(conn)
		_, err = conn.Write([]byte("ping"))
		record.ConnectErr = errText(err)
	}
	answered := make(chan struct{})
	answer := func(record identityAgentRecord) {
		defer close(answered)
		record.Waited = time.Now()
		record.Result = identityAnswer(conn, plan)
		record.Responded = time.Now()
		plan.say(role+"-result", record)
	}
	if !plan.Late {
		connect()
		plan.say(role+"-connected", record)
		go answer(record)
	}
	if role == "second-agent" || plan.step("commit") {
		switch {
		case role == "agent" && plan.has(plan.Child, "invalid-commit"):
			record.CommitErr = errText(sendRaw(endpoint, identityPacket(identityProtocol, launchreport.Commit, 7), nil))
		case role == "agent" && plan.has(plan.Child, "kernel-credential"):
			packet := identityPacket(identityProtocol, launchreport.Commit, 0)
			record.ForgedErr = errText(sendRaw(endpoint, packet, credentials(os.Getppid())))
			record.CommitErr = errText(sendRaw(endpoint, packet, credentials(os.Getpid())))
		default:
			record.CommitErr = errText(launchreport.Send(endpoint, launchreport.Commit, 0, nil))
		}
	}
	plan.say(role+"-committed", record)
	if plan.Late {
		if plan.ConnectGate && !plan.await("agent-connect") {
			plan.hold()
		}
		connect()
		plan.say(role+"-connected", record)
		go answer(record)
	}
	<-answered
	if role != "agent" {
		plan.hold()
	}
	identityAgentAsks(plan, record, conn)
}

// identityAgentAsks serves the case's later asks of the reported agent, each once.
func identityAgentAsks(plan identityPlan, record identityAgentRecord, conn net.Conn) {
	done := map[string]bool{}
	take := func(name string) bool {
		if done[name] {
			return false
		}
		_, err := os.Stat(filepath.Join(plan.Dir, "go-"+name))
		done[name] = err == nil
		return done[name]
	}
	for time.Now().Before(plan.End) {
		switch {
		case take("agent-again"):
			record.Result = identityPing(plan, plan.read("socket"))
			plan.say("agent-again", record)
		case take("agent-ping2"):
			result := "no connection"
			if conn != nil {
				_, err := conn.Write([]byte("ping"))
				result = errText(err)
				if err == nil {
					result = identityAnswer(conn, plan)
				}
			}
			record.Result = result
			plan.say("agent-ping2", record)
		case take("agent-foreign"):
			record.Result = identityPing(plan, plan.read("foreign"))
			plan.say("agent-foreign", record)
		case take("agent-survivor"):
			if survivor, err := plan.spawn(plan.Agent, "survivor", nil, nil); err == nil {
				record.Survivor = survivor.Process.Pid
				record.SurvivorTick, _ = startTick(record.Survivor)
			}
			plan.say("agent-survivor", record)
		case take("agent-exec"):
			env := append(slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, identityRoleEnv+"=") }),
				identityRoleEnv+"=reexec")
			err := syscall.Exec(plan.Other, []string{plan.Other}, env)
			record.Result = "exec: " + errText(err)
			plan.say("agent-exec", record)
		case take("agent-exit"):
			os.Exit(0)
		default:
			time.Sleep(2 * time.Millisecond)
		}
	}
	os.Exit(0)
}

// identityPing connects to socket, sends one request and reports the proxy's answer.
func identityPing(plan identityPlan, socket string) string {
	conn, err := net.DialTimeout("unix", socket, 10*time.Second)
	if err != nil {
		return "unreachable: " + err.Error()
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("ping")); err != nil {
		return "refused: " + err.Error()
	}
	return identityAnswer(conn, plan)
}

// identityAnswer reads the echo of one request: "admitted", or why there is none.
func identityAnswer(conn net.Conn, plan identityPlan) string {
	if conn == nil {
		return "no connection"
	}
	_ = conn.SetReadDeadline(time.Now().Add(min(time.Until(plan.End), 20*time.Second)))
	echoed := make([]byte, 4)
	if _, err := io.ReadFull(conn, echoed); err != nil {
		// A proxy that refuses closes the connection; a read that times out saw no answer at all.
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return "no answer: " + err.Error()
		}
		return "refused: " + err.Error()
	}
	if string(echoed) != "ping" {
		return "refused: answered " + strconv.Quote(string(echoed))
	}
	return "admitted"
}

func connInode(conn net.Conn) uint64 {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return 0
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return 0
	}
	var inode uint64
	_ = raw.Control(func(fd uintptr) {
		var stat unix.Stat_t
		if unix.Fstat(int(fd), &stat) == nil {
			inode = stat.Ino
		}
	})
	return inode
}

// startTick is a process's start time in clock ticks from /proc.
func startTick(pid int) (uint64, error) {
	fields, err := statFields(pid)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(fields[19], 10, 64)
}

// parentOf is a process's parent from /proc.
func parentOf(pid int) int {
	fields, err := statFields(pid)
	if err != nil {
		return 0
	}
	parent, _ := strconv.Atoi(fields[1])
	return parent
}

func statFields(pid int) ([]string, error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, err
	}
	at := strings.LastIndexByte(string(stat), ')')
	fields := strings.Fields(string(stat[at+1:]))
	if len(fields) < 20 {
		return nil, fmt.Errorf("short stat of pid %d", pid)
	}
	return fields, nil
}

// nsPIDs is a process's NSpid line, read from this process's PID namespace through a PID
// descriptor's fdinfo: gVisor's /proc/<pid>/status has no NSpid field.
func nsPIDs(pid int) string {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return ""
	}
	defer unix.Close(fd)
	file, err := os.Open(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		return ""
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if value, ok := strings.CutPrefix(scanner.Text(), "NSpid:"); ok {
			return strings.Join(strings.Fields(value), " ")
		}
	}
	return ""
}

// identityUpstream is the session database's stand-in: it echoes each connection and counts what
// each connection sent and whether it closed.
type identityUpstream struct {
	addr string

	mu    sync.Mutex
	conns []*upstreamConn
}

type upstreamConn struct {
	bytes  atomic.Int64
	closed atomic.Bool
}

func newIdentityUpstream(t *testing.T) *identityUpstream {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u := &identityUpstream{addr: listener.Addr().String()}
	var held []net.Conn
	var heldMu sync.Mutex
	t.Cleanup(func() {
		_ = listener.Close()
		heldMu.Lock()
		defer heldMu.Unlock()
		for _, conn := range held {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			heldMu.Lock()
			held = append(held, conn)
			heldMu.Unlock()
			seen := &upstreamConn{}
			u.mu.Lock()
			u.conns = append(u.conns, seen)
			u.mu.Unlock()
			go func() {
				defer seen.closed.Store(true)
				buffer := make([]byte, 512)
				for {
					n, err := conn.Read(buffer)
					if n > 0 {
						seen.bytes.Add(int64(n))
						if _, werr := conn.Write(buffer[:n]); werr != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return u
}

func (u *identityUpstream) connections() []*upstreamConn {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.conns)
}

// identityDialer dials the upstream for the proxy and counts its dials. A dial the case holds waits
// until its context ends, then answers as the case set.
type identityDialer struct {
	upstream *identityUpstream

	mu        sync.Mutex
	dials     int
	holdAt    int
	held      chan struct{}
	cancelled bool
	returned  bool
}

func (d *identityDialer) build(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) {
	return d, nil
}

func (d *identityDialer) Dial(ctx context.Context, _ string) (net.Conn, error) {
	d.mu.Lock()
	index := d.dials
	d.dials++
	hold, held := d.holdAt > 0 && index == d.holdAt, d.held
	d.mu.Unlock()
	var dialer net.Dialer
	if hold {
		close(held)
		<-ctx.Done()
		conn, err := dialer.DialContext(context.Background(), "tcp", d.upstream.addr)
		d.mu.Lock()
		d.cancelled, d.returned = true, err == nil
		d.mu.Unlock()
		return conn, err
	}
	return dialer.DialContext(ctx, "tcp", d.upstream.addr)
}

func (d *identityDialer) Close() error { return nil }

func (d *identityDialer) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dials
}

// identityRig is a reporting controller launcher, built as the launcher builds a role's manager,
// whose generations run the identity stand-ins. With a writer it serves each generation's session
// proxy with the launcher's admission, as a roles-directory pod does, beside the controller's
// isolated shim: this pod cannot mount a role's own /proc, which role-init needs. The decision clock
// is the case's own: it reads the monotonic clock of the rig's start until a case moves it forward,
// and each slot arms at its value. So a report's window and a client's wait end only when a case
// moves the clock past them, however long the stand-ins take to start and to commit.
type identityRig struct {
	t            *testing.T
	m            *manager
	root         string
	entry, other string
	agent        string
	secrets      string
	log          *lockedBuffer
	upstream     *identityUpstream
	dialer       *identityDialer
	clockStart   int64
	offset       atomic.Int64

	mu       sync.Mutex
	gates    map[uint64]chan struct{}
	waits    []identityWait
	steps    []identityStep
	stepHold map[sessionproxy.Step]chan struct{}
	stepAt   map[sessionproxy.Step]chan struct{}
	takeHold map[launchreport.Kind]chan struct{}
	takeAt   map[launchreport.Kind]chan struct{}
}

type identityWait struct {
	generation uint64
	pid        int
	at         time.Time
}

type identityStep struct {
	generation uint64
	step       sessionproxy.Step
	pid        int
}

func newIdentityRig(t *testing.T, writer bool) *identityRig {
	t.Helper()
	start, clockErr := launchreport.MonotonicNow()
	if clockErr != nil {
		t.Fatal(clockErr)
	}
	r := &identityRig{t: t, root: shortTempDir(t), log: &lockedBuffer{}, gates: map[uint64]chan struct{}{}, clockStart: start,
		stepHold: map[sessionproxy.Step]chan struct{}{}, stepAt: map[sessionproxy.Step]chan struct{}{},
		takeHold: map[launchreport.Kind]chan struct{}{}, takeAt: map[launchreport.Kind]chan struct{}{}}
	r.agent = testExecutable(t)
	r.entry = filepath.Join(r.root, "omp")
	if err := os.Symlink(r.agent, r.entry); err != nil {
		t.Fatal(err)
	}
	r.other = sameImage(t, r.agent, filepath.Join(r.root, "omp-reaper"))
	r.secrets = sameImage(t, r.agent, filepath.Join(r.root, "agent-secrets"))
	outer := filepath.Join(r.root, "omp-outer")
	if err := os.WriteFile(outer, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		StopGrace:     2 * time.Second,
		containerInit: func() bool { return true },
		reporter: func(entry string) (string, bool, error) {
			if entry != r.entry {
				return "", false, fmt.Errorf("the case's reporter was asked about %s", entry)
			}
			return outer, true, nil
		},
		launchReceiveGate: func(generation uint64) { <-r.gate(generation) },
		launchClock:       func() (int64, error) { return r.now(), nil },
		launchTaken:       r.taken,
		launchAdmitWait: func(generation uint64, pid int) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.waits = append(r.waits, identityWait{generation: generation, pid: pid, at: time.Now()})
		},
		sessionStep: r.step,
		Stdout:      r.log, Stderr: r.log,
	}
	if writer {
		roles := filepath.Join(r.root, "roles")
		if err := os.MkdirAll(filepath.Join(roles, SessionWriterDirName), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(roles, SessionWriterDirName, SessionWriterTokenFile), []byte(testWriterToken), 0o400); err != nil {
			t.Fatal(err)
		}
		scope := filepath.Join(r.root, "ptrace_scope")
		if err := os.WriteFile(scope, []byte("1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r.upstream = newIdentityUpstream(t)
		r.dialer = &identityDialer{upstream: r.upstream}
		cfg.SessionDatabase, cfg.SessionDialer, cfg.RolesDir, cfg.ptraceScopeFile = writerDatabase, r.dialer.build, roles, scope
	}
	r.m = &manager{cfg: cfg, role: "controller", private: filepath.Join(r.root, "p"), requests: map[string]request{}, stderr: r.log}
	if err := os.MkdirAll(r.m.private, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.releaseAll()
		r.m.stopActive()
		if t.Failed() {
			t.Logf("the launcher's log:\n%s", r.log.String())
		}
	})
	return r
}

// now is the decision clock: the rig's start, moved forward only by advancePast.
func (r *identityRig) now() int64 { return r.clockStart + r.offset.Load() }

// sameImage gives another path to the same executable file: a hard link, or a copy where the
// directory is on another file system.
func sameImage(t *testing.T, file, name string) string {
	t.Helper()
	if err := os.Link(file, name); err == nil {
		return name
	}
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(name, body, 0o755); err != nil {
		t.Fatal(err)
	}
	return name
}

func (r *identityRig) gate(generation uint64) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	gate, ok := r.gates[generation]
	if !ok {
		gate = make(chan struct{})
		close(gate)
		r.gates[generation] = gate
	}
	return gate
}

// holdReceiver keeps generation's receiver from its first read until openReceiver.
func (r *identityRig) holdReceiver(generation uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gates[generation] = make(chan struct{})
}

func (r *identityRig) openReceiver(generation uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if gate, ok := r.gates[generation]; ok {
		select {
		case <-gate:
		default:
			close(gate)
		}
	}
}

func (r *identityRig) taken(_ uint64, kind launchreport.Kind) {
	r.mu.Lock()
	hold, at := r.takeHold[kind], r.takeAt[kind]
	delete(r.takeHold, kind)
	r.mu.Unlock()
	if hold == nil {
		return
	}
	close(at)
	<-hold
}

// holdTake keeps the receiver, once it read a packet of kind, from taking it until the returned
// release; reached closes when the receiver holds.
func (r *identityRig) holdTake(kind launchreport.Kind) (reached <-chan struct{}, release func()) {
	hold, at := make(chan struct{}), make(chan struct{})
	r.mu.Lock()
	r.takeHold[kind], r.takeAt[kind] = hold, at
	r.mu.Unlock()
	var once sync.Once
	return at, func() { once.Do(func() { close(hold) }) }
}

func (r *identityRig) step(generation uint64, step sessionproxy.Step, peer sessionproxy.Peer) {
	r.mu.Lock()
	r.steps = append(r.steps, identityStep{generation: generation, step: step, pid: peer.PID})
	var hold, at chan struct{}
	if peer.PID != os.Getpid() {
		hold, at = r.stepHold[step], r.stepAt[step]
		delete(r.stepHold, step)
	}
	r.mu.Unlock()
	if hold != nil {
		close(at)
		<-hold
	}
}

// holdStep holds the first connection of a process other than the launcher at step.
func (r *identityRig) holdStep(step sessionproxy.Step) (reached <-chan struct{}, release func()) {
	hold, at := make(chan struct{}), make(chan struct{})
	r.mu.Lock()
	r.stepHold[step], r.stepAt[step] = hold, at
	r.mu.Unlock()
	var once sync.Once
	return at, func() { once.Do(func() { close(hold) }) }
}

func (r *identityRig) stepsOf(pid int) []sessionproxy.Step {
	r.mu.Lock()
	defer r.mu.Unlock()
	var steps []sessionproxy.Step
	for _, step := range r.steps {
		if step.pid == pid {
			steps = append(steps, step.step)
		}
	}
	return steps
}

func (r *identityRig) waitsOf(pid int) []identityWait {
	r.mu.Lock()
	defer r.mu.Unlock()
	var waits []identityWait
	for _, wait := range r.waits {
		if wait.pid == pid {
			waits = append(waits, wait)
		}
	}
	return waits
}

func (r *identityRig) releaseAll() {
	r.mu.Lock()
	for generation, gate := range r.gates {
		select {
		case <-gate:
		default:
			close(gate)
		}
		r.gates[generation] = gate
	}
	for step, hold := range r.stepHold {
		close(hold)
		delete(r.stepHold, step)
	}
	for kind, hold := range r.takeHold {
		close(hold)
		delete(r.takeHold, kind)
	}
	r.mu.Unlock()
}

// identityGeneration is one started generation of the rig.
type identityGeneration struct {
	r          *identityRig
	generation uint64
	plan       identityPlan
}

// start starts generation with plan, and gives the stand-ins the generation's session socket.
func (r *identityRig) start(generation uint64, plan identityPlan, shimFlags ...string) *identityGeneration {
	r.t.Helper()
	plan.Dir = filepath.Join(r.root, fmt.Sprintf("g%d", generation))
	if err := os.MkdirAll(plan.Dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	plan.End = time.Now().Add(min(waitBound(r.t), 2*time.Minute))
	plan.Agent, plan.Other, plan.Secrets, plan.Clock = r.agent, r.other, r.secrets, r.now()
	raw, err := json.Marshal(plan)
	if err != nil {
		r.t.Fatal(err)
	}
	self := testExecutable(r.t)
	argv := slices.Concat([]string{self, shimArgument}, shimFlags, []string{"--", r.entry, "--mode", "rpc"})
	command := shimwire.LauncherStart{ID: fmt.Sprintf("start-%d", generation), Generation: generation, AgentExecutable: r.entry,
		Argv: argv, Env: []string{identityPlanEnv + "=" + string(raw)}}
	got := r.m.start(context.Background(), command, startMark{received: time.Now(), stopped: make(chan struct{}), connectionEnded: make(chan struct{})})
	if !got.OK {
		r.t.Fatalf("the start of generation %d = %+v", generation, got)
	}
	g := &identityGeneration{r: r, generation: generation, plan: plan}
	active := g.active()
	if active.report == nil {
		r.t.Fatalf("generation %d is not a reporting one", generation)
	}
	socket := filepath.Join(plan.Dir, "unused")
	if active.dir != "" && r.dialer != nil {
		socket = ompsessions.Endpoint{SocketDir: active.dir, Database: writerDatabase.Name, User: writerDatabase.User}.Socket()
	}
	g.write("socket", socket)
	return g
}

func (g *identityGeneration) active() *child {
	g.r.m.mu.Lock()
	defer g.r.m.mu.Unlock()
	if g.r.m.child == nil || g.r.m.child.generation != g.generation {
		g.r.t.Fatalf("generation %d does not run", g.generation)
	}
	return g.r.m.child
}

func (g *identityGeneration) state() *launchState { return g.active().report.state }

func (g *identityGeneration) socket() string {
	body, err := os.ReadFile(filepath.Join(g.plan.Dir, "socket"))
	if err != nil {
		g.r.t.Fatal(err)
	}
	return string(body)
}

func (g *identityGeneration) write(name, value string) {
	g.r.t.Helper()
	path := filepath.Join(g.plan.Dir, name)
	if err := os.WriteFile(path+".tmp", []byte(value), 0o600); err != nil {
		g.r.t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		g.r.t.Fatal(err)
	}
}

// open opens a stand-in's gate.
func (g *identityGeneration) open(name string) { g.write("go-"+name, "") }

// record waits for a stand-in's record and decodes it into into.
func (g *identityGeneration) record(name string, into any) {
	g.r.t.Helper()
	path := filepath.Join(g.plan.Dir, name+".json")
	var raw []byte
	if !testwait.Holds(min(waitBound(g.r.t), 60*time.Second), testwait.Poll, func() bool {
		var err error
		raw, err = os.ReadFile(path)
		return err == nil
	}) {
		g.r.t.Fatalf("generation %d's stand-ins wrote no %s; the launcher's log:\n%s", g.generation, name, g.r.log.String())
	}
	if err := json.Unmarshal(raw, into); err != nil {
		g.r.t.Fatalf("%s: %v", name, err)
	}
}

func (g *identityGeneration) has(name string) bool {
	_, err := os.Stat(filepath.Join(g.plan.Dir, name+".json"))
	return err == nil
}

func (g *identityGeneration) agent() identityAgentRecord {
	var record identityAgentRecord
	g.record("agent-start", &record)
	return record
}

func (g *identityGeneration) result(name string) identityAgentRecord {
	var record identityAgentRecord
	g.record(name, &record)
	return record
}

func (g *identityGeneration) slot() identitySlotRecord {
	var record identitySlotRecord
	g.record("slot-armed", &record)
	return record
}

// snapshotUntil waits until the generation's decision holds.
func (g *identityGeneration) snapshotUntil(what string, holds func(launchSnapshot) bool) launchSnapshot {
	g.r.t.Helper()
	state := g.state()
	var snap launchSnapshot
	if !testwait.Holds(min(waitBound(g.r.t), 30*time.Second), testwait.Poll, func() bool {
		snap = state.Snapshot()
		return holds(snap)
	}) {
		g.r.t.Fatalf("generation %d's decision never %s: %s %q; disposals %q", g.generation, what, snap.decision, snap.reason, snap.disposals)
	}
	return snap
}

func (g *identityGeneration) prepared() int {
	state := g.state()
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.childPID
}

// waiting waits until an admission of pid waits for the generation's report.
func (g *identityGeneration) waiting(pid int) identityWait {
	g.r.t.Helper()
	var waits []identityWait
	if !testwait.Holds(min(waitBound(g.r.t), 30*time.Second), testwait.Poll, func() bool {
		waits = g.r.waitsOf(pid)
		return len(waits) > 0
	}) {
		g.r.t.Fatalf("no admission of pid %d waited for generation %d's report; the launcher's log:\n%s", pid, g.generation, g.r.log.String())
	}
	return waits[0]
}

// advancePast moves the decision's clock past at and wakes the generation's waiters.
func (g *identityGeneration) advancePast(at int64) {
	if past := at + int64(time.Millisecond) - g.r.clockStart; past > g.r.offset.Load() {
		g.r.offset.Store(past)
	}
	g.state().tick()
}

// refusedLine waits for the proxy's refusal of pid and returns its line.
func (r *identityRig) refusedLine(pid int) string {
	r.t.Helper()
	prefix := fmt.Sprintf("from pid %d ", pid)
	var line string
	if !testwait.Holds(min(waitBound(r.t), 30*time.Second), testwait.Poll, func() bool {
		for _, l := range strings.Split(r.log.String(), "\n") {
			if strings.Contains(l, "sessionproxy: refused a connection") && strings.Contains(l, prefix) {
				line = l
				return true
			}
		}
		return false
	}) {
		r.t.Fatalf("the proxy logged no refusal of pid %d:\n%s", pid, r.log.String())
	}
	return line
}

// reportedNow is the identity the guards read for the generation from a fresh scan.
func (g *identityGeneration) reportedNow() (agent, slot int, decided bool) {
	g.r.t.Helper()
	table, err := memoryguard.Scan("/proc")
	if err != nil {
		g.r.t.Fatal(err)
	}
	active := g.active()
	shim, ok := table.Get(active.pid)
	if !ok {
		g.r.t.Fatalf("the shim %d is not in the process table", active.pid)
	}
	a, s, decided := reportedIdentity(table, shim, active.reportState(), "/proc", active.agent)
	if a != nil {
		agent, slot = a.PID, s.PID
	}
	return agent, slot, decided
}

func (g *identityGeneration) requireAdmitted(name string) identityAgentRecord {
	g.r.t.Helper()
	record := g.result(name)
	if record.Result != "admitted" {
		g.r.t.Fatalf("%s of generation %d: %q, want admitted; the launcher's log:\n%s", name, g.generation, record.Result, g.r.log.String())
	}
	return record
}

func (g *identityGeneration) requireRefused(name string) identityAgentRecord {
	g.r.t.Helper()
	record := g.result(name)
	if !strings.HasPrefix(record.Result, "refused") {
		g.r.t.Fatalf("%s of generation %d: %q, want refused; the launcher's log:\n%s", name, g.generation, record.Result, g.r.log.String())
	}
	return record
}

// requireOneAgentConnection checks that the agent's one connection was forwarded and answered once.
func (r *identityRig) requireOneAgentConnection(pid int) {
	r.t.Helper()
	if steps := r.stepsOf(pid); !slices.Equal(steps, []sessionproxy.Step{sessionproxy.StepAdmitted, sessionproxy.StepDialed, sessionproxy.StepForwarding}) {
		r.t.Errorf("pid %d's connections reached %q, want one admitted, dialed and forwarding", pid, steps)
	}
	if dials := r.dialer.count(); dials != 2 {
		r.t.Errorf("the proxy dialed %d times, want the proof dial and the agent's", dials)
	}
	conns := r.upstream.connections()
	if len(conns) != 2 || conns[1].bytes.Load() != 4 {
		r.t.Errorf("the upstream saw %d connections, want the proof's and one agent connection with its one request", len(conns))
	}
}
