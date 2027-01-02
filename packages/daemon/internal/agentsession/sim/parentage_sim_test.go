//go:build linux

package sim

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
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
	// held is each started child's chain read before its tool_started was written, keyed by the
	// row's pid; heldMissed is a child that could not be read then.
	held       map[int]chainSeen
	heldMissed map[int]string
}

func watchParentage(t *testing.T, pids string) *parentageWatch {
	t.Helper()
	w := &parentageWatch{pids: pids, stop: make(chan struct{}), done: make(chan struct{}),
		held: map[int]chainSeen{}, heldMissed: map[int]string{}}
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

// prestart reads the chain of a child whose tool_started is about to be written. The child is held
// until that write commits, so this observation exists for every start, including one cancelled
// or killed before its tool ran a line.
func (w *parentageWatch) prestart(ev event.Event) {
	var b event.ToolStarted
	if err := json.Unmarshal(ev.Body, &b); err != nil {
		w.note(fmt.Sprintf("an unreadable tool_started body: %v", err))
		return
	}
	seen, err := readChain(b.CallID, b.PID)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.heldMissed[b.PID] = fmt.Sprintf("%s (pid %d): %v", b.CallID, b.PID, err)
		return
	}
	w.held[b.PID] = seen
}

// startRow is what one tool_started names.
type startRow struct {
	call string
	gen  string // incarnation/generation
}

// startedBy maps each tool_started's pid, the held child's and so the tool's own, to its row.
func startedBy(evs []event.Event) (map[int]startRow, error) {
	out := map[int]startRow{}
	for _, ev := range evs {
		if ev.Kind != event.KindToolStarted {
			continue
		}
		var b event.ToolStarted
		if err := json.Unmarshal(ev.Body, &b); err != nil {
			return nil, fmt.Errorf("read tool_started at seq %d: %w", ev.Seq, err)
		}
		out[b.PID] = startRow{call: b.CallID, gen: fmt.Sprintf("%s/%d", b.ExecutorIncarnation, b.Generation)}
	}
	return out, nil
}

// resultsOf is each call's tool_result status, the executor's own account of how the call ended.
func resultsOf(evs []event.Event) map[string]string {
	out := map[string]string{}
	for _, ev := range evs {
		if ev.Kind != event.KindToolResult {
			continue
		}
		var b struct {
			CallID string `json:"call_id"`
			Status string `json:"status"`
		}
		if json.Unmarshal(ev.Body, &b) == nil {
			out[b.CallID] = b.Status
		}
	}
	return out
}

// matches says whether a live forker is the process a handoff ticket recorded.
func (c handoffChild) matches(s chainSeen) bool {
	return c.PID == int64(s.forker.PID) && c.StartTicks == int64(s.forker.StartTime) && c.BootID == s.forker.BootID &&
		c.PIDNS == int64(s.forkerPIDNS) && c.CgroupNS == int64(s.forkerCgroupNS)
}

// checkLiveParentage holds every started child to its generation's reaper, twice where it can:
// once held, before its tool_started was written, and once running its tool, if it ever did. The
// held reading must exist for every row - a row without one is UNVERIFIED, never assumed. A row
// whose tool never wrote its pid line is reported with what was observed of it (the held chain and
// the executor's tool_result status), not with a cause the run did not see. It also runs the
// control in the same schedule: a held process the test forks itself, held to the same ticket,
// must fail, or the comparison cannot tell a reaper launch from an executor fork.
func checkLiveParentage(t *testing.T, ctx context.Context, db *database, sid uuid.UUID, w *parentageWatch, evs []event.Event) {
	t.Helper()
	w.halt()
	w.mu.Lock()
	running := map[int]chainSeen{}
	for _, s := range w.seen {
		running[s.tool] = s
	}
	unobserved := append([]string(nil), w.unobserved...)
	held, heldMissed := w.held, w.heldMissed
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
	results := resultsOf(evs)
	heldOK, runOK := 0, 0
	var anyTicket handoffChild
	var notRun []string
	for pid, row := range starts {
		want, ok := tickets[row.gen]
		if !ok {
			t.Errorf("parentage: call %s started in generation %s, which has no reaper handoff tuple", row.call, row.gen)
			continue
		}
		anyTicket = want
		h, ok := held[pid]
		switch {
		case !ok:
			t.Errorf("parentage UNVERIFIED: call %s (pid %d) has no held observation: %s", row.call, pid, heldMissed[pid])
		case !want.matches(h):
			t.Errorf("parentage: call %s's held child %d: helper %d forked by %+v, not generation %s's reaper %v",
				row.call, pid, h.helper.PID, h.forker, row.gen, want)
		default:
			heldOK++
		}
		r, ok := running[pid]
		switch {
		case !ok:
			notRun = append(notRun, fmt.Sprintf("%s (pid %d, tool_result %q)", row.call, pid, results[row.call]))
		case !want.matches(r):
			t.Errorf("parentage: call %s's running tool %d: helper %d forked by %+v, not generation %s's reaper %v",
				row.call, pid, r.helper.PID, r.forker, row.gen, want)
		default:
			runOK++
		}
	}
	for pid, s := range running {
		if _, ok := starts[pid]; !ok {
			t.Errorf("parentage: tool %s is pid %d (parent %d), which no tool_started names", s.token, pid, s.helper.PID)
		}
	}
	slices.Sort(notRun)
	t.Logf("parentage: %d tool_started row(s); held before the row: %d matched their reaper; running the tool: %d matched; "+
		"no running observation (held reading only): %v; watcher read failures: %v",
		len(starts), heldOK, runOK, notRun, unobserved)
	if heldOK > 0 {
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
