//go:build linux

package launcher

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/launchreport"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

// wiringRig is a direct controller launcher whose generations start a probe as their worker shim. A
// capable rig reports; each generation's receiver waits at its gate until the case opens it.
type wiringRig struct {
	t            *testing.T
	m            *manager
	probes       string
	entry, outer string

	mu    sync.Mutex
	gates map[uint64]chan struct{}
	made  map[uint64][2]uint64
}

func newWiringRig(t *testing.T, capable bool) *wiringRig {
	t.Helper()
	r := &wiringRig{t: t, probes: t.TempDir(), gates: map[uint64]chan struct{}{}, made: map[uint64][2]uint64{}}
	r.entry, r.outer = probeEntry(t)
	cfg := Config{
		StopGrace:     2 * time.Second,
		containerInit: func() bool { return true },
		reporter: func(entry string) (string, bool, error) {
			if entry != r.entry {
				return "", false, fmt.Errorf("the case's reporter was asked about %s", entry)
			}
			return r.outer, capable, nil
		},
		launchReceiveGate: func(generation uint64) { <-r.gate(generation) },
	}
	r.m = &manager{cfg: cfg, role: "controller", private: t.TempDir(), requests: map[string]request{}}
	r.m.reportSocketMade = func(generation uint64, receiver, sender *os.File) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.made[generation] = [2]uint64{socketInode(t, receiver), socketInode(t, sender)}
	}
	t.Cleanup(r.m.stopActive)
	t.Cleanup(r.openAll)
	return r
}

func (r *wiringRig) gate(generation uint64) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	gate, ok := r.gates[generation]
	if !ok {
		gate = make(chan struct{})
		r.gates[generation] = gate
	}
	return gate
}

func (r *wiringRig) open(generation uint64) {
	gate := r.gate(generation)
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-gate:
	default:
		close(gate)
	}
}

func (r *wiringRig) openAll() {
	r.mu.Lock()
	var generations []uint64
	for generation := range r.gates {
		generations = append(generations, generation)
	}
	r.mu.Unlock()
	for _, generation := range generations {
		r.open(generation)
	}
}

func (r *wiringRig) inodes(generation uint64) (receiver, sender uint64, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	made, ok := r.made[generation]
	return made[0], made[1], ok
}

func (r *wiringRig) command(generation uint64, vector []string, env ...string) shimwire.LauncherStart {
	r.t.Helper()
	self, err := os.Executable()
	if err != nil {
		r.t.Fatal(err)
	}
	return shimwire.LauncherStart{
		ID: fmt.Sprintf("start-%d", generation), Generation: generation, AgentExecutable: r.entry,
		Argv: slices.Concat([]string{self, shimArgument, "--"}, vector),
		Env:  append([]string{reportProbeEnv + "=" + r.probes, probeSentinelEnv + "=caller"}, env...),
	}
}

func (r *wiringRig) start(command shimwire.LauncherStart) shimwire.LauncherStartResult {
	r.t.Helper()
	return r.m.start(context.Background(), command, startMark{received: time.Now(), stopped: make(chan struct{}), connectionEnded: make(chan struct{})})
}

// stop ends the running generation and waits until it is gone.
func (r *wiringRig) stop() {
	r.t.Helper()
	r.m.mu.Lock()
	active := r.m.child
	r.m.mu.Unlock()
	if active == nil {
		return
	}
	r.openAll()
	r.m.stopActive()
	testwait.Receive(r.t, "the end of the generation", active.done)
}

// requireSlot opens the receiver's gate once the probe's slot is sent and the slot runs its target,
// then requires the launcher to take that slot from the shim.
func (r *wiringRig) requireSlot(generation uint64, probe reportProbe) {
	r.t.Helper()
	if probe.SendErr != "" || probe.Slot == 0 {
		r.t.Fatalf("the probe shim did not send its slot: pid %d, %s", probe.Slot, probe.SendErr)
	}
	if !testwait.Holds(waitBound(r.t), testwait.Poll, func() bool {
		comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", probe.Slot))
		return err == nil && strings.TrimSpace(string(comm)) == "sleep"
	}) {
		r.t.Fatalf("the slot %d never ran its target", probe.Slot)
	}
	r.m.mu.Lock()
	active := r.m.child
	r.m.mu.Unlock()
	if active == nil || active.report == nil {
		r.t.Fatal("the reporting generation has no receiver")
	}
	if slot, _, _ := active.report.reported(); slot != nil {
		r.t.Fatal("the receiver read the slot before its gate opened")
	}
	r.open(generation)
	var slot *launchreport.Message
	var refused []string
	if !testwait.Holds(waitBound(r.t), testwait.Poll, func() bool {
		slot, _, refused = active.report.reported()
		return slot != nil || len(refused) > 0
	}) || slot == nil {
		r.t.Fatalf("the launcher took no slot; refused %q", refused)
	}
	if slot.Sender.PID != probe.PID || slot.Value != int64(probe.Slot) {
		r.t.Fatalf("the slot came from pid %d naming %d, want the shim %d naming %d", slot.Sender.PID, slot.Value, probe.PID, probe.Slot)
	}
}

// requireReporting checks a reporting shim's command line and endpoint: the launch flags, the
// unchanged wrapped vector, and one descriptor that is the generation's packet socket by inode.
func (r *wiringRig) requireReporting(generation uint64, probe reportProbe, vector []string) {
	r.t.Helper()
	want := map[string]string{
		shimwire.LaunchReportFlag: "3", shimwire.LaunchEntryFlag: r.entry, shimwire.LaunchExecFlag: r.outer,
		shimwire.LaunchGenerationFlag: fmt.Sprint(generation),
	}
	for name, value := range want {
		if got, ok := probe.flag(name); !ok || got != value {
			r.t.Errorf("the shim's --%s = %q (%t), want %q", name, got, ok, value)
		}
	}
	for _, name := range []string{shimwire.LaunchSelectorFlag, shimwire.LaunchSessionFlag} {
		if got, ok := probe.flag(name); ok {
			r.t.Errorf("an unrecorded start handed the shim --%s=%s", name, got)
		}
	}
	if got := probe.vector(); !slices.Equal(got, vector) {
		r.t.Errorf("the shim's wrapped command = %q, want %q", got, vector)
	}
	r.requireBound(generation, probe, vector)
	_, sender, ok := r.inodes(generation)
	if !ok {
		r.t.Fatal("the launcher made no report socket for the generation")
	}
	var found []probeFD
	for _, fd := range probe.sockets() {
		if fd.Inode == sender {
			found = append(found, fd)
		}
	}
	if len(found) != 1 || found[0].Type != unix.SOCK_SEQPACKET || len(probe.sockets()) != 1 {
		r.t.Fatalf("the shim holds the sockets %+v, want the generation's packet socket %d alone", probe.sockets(), sender)
	}
	if len(probe.Reserved) != 0 {
		r.t.Errorf("the shim's environment holds the reserved names %q", probe.Reserved)
	}
}

// requireBound checks what the worker shim's own flags and launch binding made of the reporting
// shim's command line: the launcher's flags parse, bind one endpoint, name the verified entry, wrapper
// and generation, carry no recorded verdict, and leave the wrapped command whole.
func (r *wiringRig) requireBound(generation uint64, probe reportProbe, vector []string) {
	r.t.Helper()
	bound := probe.Bound
	want := probeBound{Parsed: true, Reporting: true, Entry: r.entry, Exec: r.outer, Generation: generation, Vector: vector}
	if probe.ShimErr != "" || bound.Parsed != want.Parsed || bound.Reporting != want.Reporting || bound.Entry != want.Entry ||
		bound.Exec != want.Exec || bound.Selector != "" || bound.Session != "" || bound.Generation != want.Generation ||
		!slices.Equal(bound.Vector, want.Vector) {
		r.t.Errorf("the worker shim's own parser bound %+v (%q) from %q, want %+v", bound, probe.ShimErr, probe.Args, want)
	}
}

func TestLaunchReportWiring(t *testing.T) {
	t.Parallel()
	agent := func(r *wiringRig) []string { return []string{r.entry, "--print", "hi"} }
	shaped := func(name string, vector func(r *wiringRig) []string) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWiringRig(t, true)
			want := vector(r)
			if got := r.start(r.command(1, want)); !got.OK {
				t.Fatalf("the start = %+v", got)
			}
			probe := readProbes(t, r.probes, 1)[0]
			r.requireReporting(1, probe, want)
			r.requireSlot(1, probe)
		})
	}
	shaped("direct", agent)
	shaped("setup", func(r *wiringRig) []string { return shellStart(false, []string{"/bin/true", "setup"}, agent(r)) })
	shaped("plugins", func(r *wiringRig) []string { return shellStart(true, nil, agent(r)) })
	shaped("setup-and-plugins", func(r *wiringRig) []string {
		return shellStart(true, []string{"/bin/true", "setup"}, agent(r))
	})
	t.Run("provider-hook", func(t *testing.T) {
		t.Parallel()
		r := newWiringRig(t, true)
		forged := []string{
			shimwire.LaunchReportVariable + "=9", shimwire.LaunchSelectorVariable + "=" + shimwire.SelectorResume,
			shimwire.LaunchSessionVariable + "=forged", shimwire.RecordedIDVariable + "=forged",
			shimwire.RecordedStartVariable + "=" + shimwire.SelectorResume, "AGENT_SESSION_POD_UID=forged",
		}
		if got := r.start(r.command(1, agent(r), forged...)); !got.OK {
			t.Fatalf("the start = %+v", got)
		}
		probe := readProbes(t, r.probes, 1)[0]
		r.requireReporting(1, probe, agent(r))
		if probe.Sentinel != "caller" {
			t.Fatalf("the shim lost the caller's ordinary input: %q", probe.Sentinel)
		}
		r.requireSlot(1, probe)
		r.stop()
		named := r.command(2, agent(r))
		named.Argv = slices.Insert(named.Argv, 2, launchReportFlag(7))
		got := r.start(named)
		if got.OK || !strings.Contains(got.Error, "only the launcher sets") {
			t.Fatalf("a start naming the report flag = %+v, want it refused", got)
		}
		if _, _, made := r.inodes(2); made || len(readProbes(t, r.probes, 1)) != 1 {
			t.Fatal("the refused start made a report socket or started a shim")
		}
	})
	t.Run("helper-closure", func(t *testing.T) {
		t.Parallel()
		r := newWiringRig(t, true)
		if got := r.start(r.command(1, agent(r))); !got.OK {
			t.Fatalf("the start = %+v", got)
		}
		probe := readProbes(t, r.probes, 1)[0]
		receiver, sender, _ := r.inodes(1)
		var held []probeFD
		for _, fd := range describeFDs() {
			if fd.Inode == receiver || fd.Inode == sender {
				held = append(held, fd)
			}
		}
		if len(held) != 1 || held[0].Inode != receiver || !held[0].CloseOn {
			t.Fatalf("the launcher holds %+v of the report socket, want its receive end alone and close-on-exec", held)
		}
		helper := exec.Command("/bin/sh", "-c", "ls -l /proc/$$/fd")
		listed, err := helper.Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, inode := range []uint64{receiver, sender} {
			if strings.Contains(string(listed), fmt.Sprintf("socket:[%d]", inode)) {
				t.Fatalf("a helper the launcher started beside the generation holds its report socket:\n%s", listed)
			}
		}
		r.requireSlot(1, probe)
	})
	t.Run("old", func(t *testing.T) {
		t.Parallel()
		r := newWiringRig(t, false)
		forged := []string{shimwire.LaunchReportVariable + "=3", shimwire.LaunchedAgentVariable + "=1:2"}
		if got := r.start(r.command(1, agent(r), forged...)); !got.OK {
			t.Fatalf("the start = %+v", got)
		}
		probe := readProbes(t, r.probes, 1)[0]
		for _, name := range launchShimFlags {
			if value, ok := probe.flag(name); ok {
				t.Errorf("an old start handed the shim --%s=%s", name, value)
			}
		}
		if bound := probe.Bound; probe.ShimErr != "" || !bound.Parsed || bound.Reporting || !slices.Equal(bound.Vector, agent(r)) {
			t.Errorf("the worker shim's own parser bound %+v (%q) from an old start's %q, want no endpoint and the whole command", bound, probe.ShimErr, probe.Args)
		}
		envelope := slices.DeleteFunc(slices.Clone(probe.Reserved), func(name string) bool { return !strings.HasPrefix(name, "LEGION_LAUNCH") })
		if len(probe.sockets()) != 0 || len(envelope) != 0 || probe.Slot != 0 {
			t.Fatalf("an old start's shim holds sockets %+v, launch names %q and slot %d", probe.sockets(), envelope, probe.Slot)
		}
		if _, _, made := r.inodes(1); made {
			t.Fatal("an old start made a report socket")
		}
		r.m.mu.Lock()
		active := r.m.child
		r.m.mu.Unlock()
		if active == nil || active.report != nil || active.isolated {
			t.Fatalf("an old generation = %+v, want one with no receiver or isolation", active)
		}
	})
	t.Run("respawn", func(t *testing.T) {
		t.Parallel()
		r := newWiringRig(t, true)
		if got := r.start(r.command(1, agent(r))); !got.OK {
			t.Fatalf("the first start = %+v", got)
		}
		first := readProbes(t, r.probes, 1)[0]
		r.requireSlot(1, first)
		r.stop()
		firstReceiver, firstSender, _ := r.inodes(1)
		if held := heldInodes(); slices.Contains(held, firstReceiver) || slices.Contains(held, firstSender) {
			t.Fatal("the launcher still holds the ended generation's report socket")
		}
		if got := r.start(r.command(2, agent(r))); !got.OK {
			t.Fatalf("the second start = %+v", got)
		}
		var second reportProbe
		for _, probe := range readProbes(t, r.probes, 2) {
			if probe.PID != first.PID {
				second = probe
			}
		}
		r.requireReporting(2, second, agent(r))
		for _, fd := range second.sockets() {
			if fd.Inode == firstReceiver || fd.Inode == firstSender {
				t.Fatal("the next generation's shim holds the ended generation's report socket")
			}
		}
		r.requireSlot(2, second)
	})
}
