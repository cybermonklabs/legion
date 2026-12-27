package sim

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// A schedule's tools are launched by the reaper of their generation: the reaper forks the helper
// (legion-toolwrap), and the helper forks the held child that becomes the tool. The tool_started
// row records that child's pid, the tool's own: the first run with this witness found every tool's
// parent to be a pid lower than the row's, and the row's pid to be the tool. The watcher reads the
// chain from /proc while each tool is still held on its release file - the tool's parent is the
// helper, the helper's parent is whoever forked it - and the check holds the helper's parent to the
// tracked child of the handoff ticket for the generation the tool_started names. The start row only
// says which generation to look up; the comparison is always the kernel's answer against the
// ticket, never the row against itself.

// chainSeen is one tool's process chain, read while the tool was live.
type chainSeen struct {
	token  string
	tool   int
	helper identity
	forker identity
	// forkerNS is the forker's pid and cgroup namespace inodes, which the ticket also records.
	forkerPIDNS, forkerCgroupNS uint64
}

type parentageWatch struct {
	pids string
	stop chan struct{}
	done chan struct{}

	mu         sync.Mutex
	read       int
	seen       []chainSeen
	unobserved []string
}

func watchParentage(t *testing.T, pids string) *parentageWatch {
	t.Helper()
	w := &parentageWatch{pids: pids, stop: make(chan struct{}), done: make(chan struct{})}
	go w.run()
	t.Cleanup(w.halt)
	return w
}

func (w *parentageWatch) halt() {
	select {
	case <-w.stop:
	default:
		close(w.stop)
	}
	<-w.done
}

func (w *parentageWatch) run() {
	defer close(w.done)
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		w.scan()
		select {
		case <-w.stop:
			w.scan()
			return
		case <-tick.C:
		}
	}
}

// scan reads the lines the tools appended since the last scan and reads each new tool's chain at
// once, while it is still blocked on its release file.
func (w *parentageWatch) scan() {
	f, err := os.Open(w.pids)
	if err != nil {
		return
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	w.mu.Lock()
	fresh := lines[min(w.read, len(lines)):]
	w.read = len(lines)
	w.mu.Unlock()
	for _, line := range fresh {
		token, raw, _ := strings.Cut(line, " ")
		pid, err := strconv.Atoi(raw)
		if err != nil {
			w.note(fmt.Sprintf("%s: unreadable pid line %q", token, line))
			continue
		}
		seen, err := readChain(token, pid)
		w.mu.Lock()
		if err != nil {
			w.unobserved = append(w.unobserved, fmt.Sprintf("%s (pid %d): %v", token, pid, err))
		} else {
			w.seen = append(w.seen, seen)
		}
		w.mu.Unlock()
	}
}

func (w *parentageWatch) note(s string) {
	w.mu.Lock()
	w.unobserved = append(w.unobserved, s)
	w.mu.Unlock()
}

// readChain reads tool -> helper -> forker for a live tool. observeParent re-checks each child
// live after reading its parent, so an exited process cannot pass on whoever adopted it.
func readChain(token string, tool int) (chainSeen, error) {
	helper, err := observeParent(tool)
	if err != nil {
		return chainSeen{}, fmt.Errorf("the tool's parent: %w", err)
	}
	forker, err := observeParent(helper.PID)
	if err != nil {
		return chainSeen{}, fmt.Errorf("the helper %d's parent: %w", helper.PID, err)
	}
	pidNS, err := nsInode(forker.PID, "pid")
	if err != nil {
		return chainSeen{}, err
	}
	cgroupNS, err := nsInode(forker.PID, "cgroup")
	if err != nil {
		return chainSeen{}, err
	}
	if !live(tool) {
		return chainSeen{}, fmt.Errorf("%w: the tool %d ended while its chain was read", errNotLive, tool)
	}
	return chainSeen{token: token, tool: tool, helper: helper, forker: forker, forkerPIDNS: pidNS, forkerCgroupNS: cgroupNS}, nil
}

// nsInode is the inode of one of a process's namespaces, from the "kind:[inode]" link.
func nsInode(pid int, kind string) (uint64, error) {
	link, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/%s", pid, kind))
	if err != nil {
		return 0, fmt.Errorf("%w: read the %s namespace of %d: %v", errNotLive, kind, pid, err)
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(link, kind+":["), "]")
	n, err := strconv.ParseUint(inner, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("the %s namespace link %q of %d: %w", kind, link, pid, err)
	}
	return n, nil
}

// handoffChild is the tracked child a reaper ticket's handoff recorded.
type handoffChild struct {
	PID, StartTicks, PIDNS, CgroupNS int64
	BootID                           string
}

func (c handoffChild) String() string {
	return fmt.Sprintf("{pid %d start %d boot %s pidns %d cgroupns %d}", c.PID, c.StartTicks, c.BootID, c.PIDNS, c.CgroupNS)
}

// handoffChildren reads each reaper generation's handoff tuple for a session, keyed by executor
// incarnation and generation. More than one handoff for one generation is a defect of the log,
// not a choice for the check, so it is returned as a failure naming every tuple.
func handoffChildren(ctx context.Context, db *database, sid uuid.UUID) (map[string]handoffChild, []string, error) {
	rows, err := db.pool.Query(ctx, `select incarnation::text, generation, coalesce(child_pid, 0),
			coalesce(child_start_ticks, 0), coalesce(child_boot_id, ''), coalesce(child_pid_ns, 0),
			coalesce(child_cgroup_ns, 0)
		from public.launch_tickets
		where session_id = $1 and launch_kind = 'reaper' and closed_reason = 'handoff'
		order by seq`, sid)
	if err != nil {
		return nil, nil, fmt.Errorf("read the reaper handoffs: %w", err)
	}
	defer rows.Close()
	out := map[string]handoffChild{}
	var defects []string
	for rows.Next() {
		var inc string
		var gen int64
		var c handoffChild
		if err := rows.Scan(&inc, &gen, &c.PID, &c.StartTicks, &c.BootID, &c.PIDNS, &c.CgroupNS); err != nil {
			return nil, nil, err
		}
		key := fmt.Sprintf("%s/%d", inc, gen)
		if prev, ok := out[key]; ok {
			defects = append(defects, fmt.Sprintf("generation %s has two handoff tuples: %v and %v", key, prev, c))
		}
		out[key] = c
	}
	return out, defects, rows.Err()
}

// startedBy maps each tool_started's pid, the tool's own, to the {incarnation/generation} it names.
func startedBy(evs []event.Event) (map[int]string, error) {
	out := map[int]string{}
	for _, ev := range evs {
		if ev.Kind != event.KindToolStarted {
			continue
		}
		var b event.ToolStarted
		if err := json.Unmarshal(ev.Body, &b); err != nil {
			return nil, fmt.Errorf("read tool_started at seq %d: %w", ev.Seq, err)
		}
		out[b.PID] = fmt.Sprintf("%s/%d", b.ExecutorIncarnation, b.Generation)
	}
	return out, nil
}

// matches says whether a live forker is the process a handoff ticket recorded.
func (c handoffChild) matches(s chainSeen) bool {
	return c.PID == int64(s.forker.PID) && c.StartTicks == int64(s.forker.StartTime) && c.BootID == s.forker.BootID &&
		c.PIDNS == int64(s.forkerPIDNS) && c.CgroupNS == int64(s.forkerCgroupNS)
}

// checkLiveParentage holds every tool the watcher saw to its generation's reaper. A schedule that
// started tools and observed none is unverified, not passing. It also runs the control in the same
// schedule: a held process the test forks itself, held to the same ticket, must fail, or the
// comparison cannot tell a reaper launch from an executor fork.
func checkLiveParentage(t *testing.T, ctx context.Context, db *database, sid uuid.UUID, w *parentageWatch, evs []event.Event) {
	t.Helper()
	w.halt()
	w.mu.Lock()
	seen, unobserved := append([]chainSeen(nil), w.seen...), append([]string(nil), w.unobserved...)
	w.mu.Unlock()
	starts, err := startedBy(evs)
	if err != nil {
		t.Fatal(err)
	}
	if len(starts) == 0 {
		t.Logf("parentage: the schedule started no tool, so there is no parent to check")
		return
	}
	tickets, defects, err := handoffChildren(ctx, db, sid)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range defects {
		t.Errorf("parentage: %s", d)
	}
	if len(seen) == 0 {
		t.Errorf("parentage UNVERIFIED: %d tool_started row(s) and no tool observed live (%v)", len(starts), unobserved)
		return
	}
	checked := 0
	var anyTicket handoffChild
	for _, s := range seen {
		gen, ok := starts[s.tool]
		if !ok {
			t.Errorf("parentage: tool %s is pid %d (parent %d), which no tool_started names (rows name %v)",
				s.token, s.tool, s.helper.PID, starts)
			continue
		}
		want, ok := tickets[gen]
		if !ok {
			t.Errorf("parentage: tool %s started in generation %s, which has no reaper handoff tuple", s.token, gen)
			continue
		}
		anyTicket = want
		if !want.matches(s) {
			t.Errorf("parentage: tool %s's helper %d was forked by %+v (pidns %d cgroupns %d), not generation %s's reaper %v",
				s.token, s.helper.PID, s.forker, s.forkerPIDNS, s.forkerCgroupNS, gen, want)
			continue
		}
		checked++
	}
	t.Logf("parentage: %d of %d tool(s) observed live, each helper forked by its generation's reaper; %d not observed: %v",
		checked, len(starts), len(unobserved), unobserved)
	if checked > 0 {
		directForkControl(t, anyTicket)
	}
}

// directForkControl forks a held process from the test - what an executor that forked the helper
// itself would produce - and requires the same comparison to refuse it against a real ticket.
func directForkControl(t *testing.T, ticket handoffChild) {
	t.Helper()
	cmd := exec.Command("sh", "-c", "read _")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()
	forker, err := observeParent(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("parentage control: read the directly forked child's parent: %v", err)
	}
	pidNS, err := nsInode(forker.PID, "pid")
	if err != nil {
		t.Fatal(err)
	}
	cgroupNS, err := nsInode(forker.PID, "cgroup")
	if err != nil {
		t.Fatal(err)
	}
	direct := chainSeen{token: "control", forker: forker, forkerPIDNS: pidNS, forkerCgroupNS: cgroupNS}
	if ticket.matches(direct) {
		t.Errorf("parentage control: a child the test forked itself matches the reaper ticket %v, so the check "+
			"cannot tell a reaper launch from an executor fork", ticket)
		return
	}
	t.Logf("parentage control: a held child the test forked itself (parent %+v) is refused against reaper ticket %v",
		forker, ticket)
}
