//go:build linux

package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// heldConsume is what a no-start schedule observed while it held a call's consume: the reaper
// live and matching its handoff ticket, and which processes, if any, had the reaper as parent.
// nth is which call consume to hold (1 for the first), and stop the fire name of the stop it
// requests ("stop" for a schedule's first stop, "stop2" for a resumed session's second).
type heldConsume struct {
	nth  int
	stop string

	mu       sync.Mutex
	seen     int
	done     bool
	reaper   handoffChild
	live     identity
	children []int
	err      error
}

// hold runs inside each call's ConsumeLaunchTicket, before it reaches the log, and acts on the
// nth only. It reads the live identity of the reaper of the newest generation against its handoff
// tuple, and the reaper's children, then requests the stop and waits until the log holds as many
// stop requests as this stop's ordinal, so the consume that follows is refused before any clone.
// The reaper's own answer about forks is never consulted.
func (h *heldConsume) hold(ctx context.Context, w *simWorld, sid uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen++
	if h.done || h.seen != h.nth {
		return
	}
	h.done = true
	h.err = func() error {
		tickets, defects, err := handoffChildren(ctx, w.db, sid)
		if err != nil {
			return err
		}
		if len(defects) > 0 || len(tickets) == 0 {
			return fmt.Errorf("want handed-off reapers, got %v (defects %v)", tickets, defects)
		}
		newest := int64(-1)
		for key, c := range tickets {
			var gen int64
			if _, err := fmt.Sscanf(key[strings.LastIndex(key, "/")+1:], "%d", &gen); err != nil {
				return fmt.Errorf("read the generation of handoff %q: %w", key, err)
			}
			if gen > newest {
				newest, h.reaper = gen, c
			}
		}
		if h.live, err = identify(int(h.reaper.PID)); err != nil {
			return fmt.Errorf("the handed-off reaper %v of generation %d is not live: %w", h.reaper, newest, err)
		}
		if int64(h.live.StartTime) != h.reaper.StartTicks || h.live.BootID != h.reaper.BootID {
			return fmt.Errorf("pid %d is %+v, not the handed-off reaper %v", h.reaper.PID, h.live, h.reaper)
		}
		if h.children, err = childrenOf(int(h.reaper.PID)); err != nil {
			return err
		}
		evs, err := w.db.events(ctx, sid)
		if err != nil {
			return err
		}
		want := countKind(evs, event.KindStopRequested) + 1
		w.fire(h.stop)
		if _, err := w.front.stop(sid, "stop-"+w.plan.name+"-"+h.stop); err != nil {
			return fmt.Errorf("request the stop: %w", err)
		}
		return within(ctx, "the stop request to commit before the held consume goes on", func() bool {
			evs, err := w.db.events(ctx, sid)
			return err == nil && countKind(evs, event.KindStopRequested) >= want
		})
	}()
}

// countKind is how many rows of one kind a log holds.
func countKind(evs []event.Event, kind event.Kind) int {
	n := 0
	for _, ev := range evs {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}

// childrenOf is every live process whose parent is pid, read from /proc.
func childrenOf(pid int) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var out []int
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		fields, err := procStat(n)
		if err != nil || len(fields) < 2 {
			continue
		}
		if ppid, err := strconv.Atoi(fields[1]); err == nil && ppid == pid {
			out = append(out, n)
		}
	}
	return out, nil
}

// spawnedProc is a process a spawn tool left behind, as observed live before the stop: the held
// child in the tool's own tree, or the escaped descendant, double-forked into a session of its own
// so it left the tool's tree but not the call's cgroup leaf. A stop must end both.
type spawnedProc struct {
	role   string // held or escaped
	id     identity
	ppid   int
	sid    int
	cgroup string
}

// observeSpawned reads, before the stop, the held child and the escaped descendant the spawn tool
// recorded. It fails unless both are running (not zombies) and the escaped one really left the
// tool's session.
func observeSpawned(t *testing.T, ctx context.Context, tl *tools) []spawnedProc {
	t.Helper()
	var lines []string
	if err := within(ctx, "the spawn tool's held child and escaped descendant to record themselves", func() bool {
		raw, err := os.ReadFile(tl.descendants)
		lines = strings.Fields(strings.ReplaceAll(string(raw), "\n", " "))
		return err == nil && len(lines) >= 4
	}); err != nil {
		t.Fatal(err)
	}
	var out []spawnedProc
	for i := 0; i+1 < len(lines); i += 2 {
		pid, err := strconv.Atoi(lines[i+1])
		if err != nil {
			t.Fatalf("unreadable descendant line %q %q", lines[i], lines[i+1])
		}
		r, err := observeRunning(pid)
		if err != nil {
			t.Fatalf("the %s descendant before the stop: %v", lines[i], err)
		}
		p := spawnedProc{role: lines[i], id: r.id, ppid: r.ppid, sid: r.sid, cgroup: r.cgroup}
		if p.role == "escaped" && p.sid != pid {
			t.Fatalf("the escaped descendant %d is in session %d, not one of its own, so it did not leave the tool's session", pid, p.sid)
		}
		out = append(out, p)
	}
	t.Logf("before the stop: %+v", out)
	return out
}

// running is a process observed live and not a zombie.
type running struct {
	id     identity
	state  string
	ppid   int
	sid    int
	cgroup string
}

// observeRunning reads a process that is live and not a zombie: a zombie has ended, whoever has
// yet to reap it.
func observeRunning(pid int) (running, error) {
	id, err := identify(pid)
	if err != nil {
		return running{}, err
	}
	fields, err := procStat(pid)
	if err != nil || len(fields) < 4 {
		return running{}, fmt.Errorf("%w: the stat of %d: %v", errNotLive, pid, err)
	}
	if fields[0] == "Z" {
		return running{}, fmt.Errorf("%w: %d is a zombie", errNotLive, pid)
	}
	ppid, _ := strconv.Atoi(fields[1])
	sid, _ := strconv.Atoi(fields[3])
	cg, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return running{}, fmt.Errorf("%w: the cgroup of %d: %v", errNotLive, pid, err)
	}
	return running{id: id, state: fields[0], ppid: ppid, sid: sid, cgroup: strings.TrimSpace(string(cg))}, nil
}

// outsideProc is a process unrelated to the session: the test forks it itself, into a session of
// its own, before the session exists, so it is in no tree and no cgroup the executor made. A stop
// must leave it running.
type outsideProc struct {
	cmd    *exec.Cmd
	before running
}

func startOutside(t *testing.T) *outsideProc {
	t.Helper()
	cmd := exec.Command("sleep", "600")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	r, err := observeRunning(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("the outside process at start: %v", err)
	}
	if r.ppid != os.Getpid() || r.sid != cmd.Process.Pid {
		t.Fatalf("the outside process %+v is not this test's child in a session of its own", r)
	}
	return &outsideProc{cmd: cmd, before: r}
}

// check says why the outside process is not as it was, or nil: the same process, still this
// test's child, running, in the cgroup it started in.
func (o *outsideProc) check() error {
	now, err := observeRunning(o.before.id.PID)
	switch {
	case err != nil:
		return fmt.Errorf("the outside process %+v: %w", o.before.id, err)
	case now.id.StartTime != o.before.id.StartTime || now.id.BootID != o.before.id.BootID:
		return fmt.Errorf("pid %d is now %+v, not the outside process %+v", o.before.id.PID, now.id, o.before.id)
	case now.ppid != os.Getpid() || now.cgroup != o.before.cgroup:
		return fmt.Errorf("the outside process moved: parent %d cgroup %q, was parent %d cgroup %q",
			now.ppid, now.cgroup, o.before.ppid, o.before.cgroup)
	}
	return nil
}

// callLeafPopulated names the session's call leaf if it exists and holds a process, or "" when
// it was never created or is empty. The leaf is <CgroupRoot>/.../call-<attempt> (ImplA4,
// 0b54dbebc2f9), and the call's attempt id is read from its launch ticket.
func callLeafPopulated(ctx context.Context, db *database, sid uuid.UUID) (string, error) {
	rows, err := db.pool.Query(ctx, `select attempt_id::text from public.launch_tickets
		where session_id = $1 and launch_kind = 'call'`, sid)
	if err != nil {
		return "", fmt.Errorf("read the call's launch tickets: %w", err)
	}
	var attempts []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			rows.Close()
			return "", err
		}
		attempts = append(attempts, a)
	}
	rows.Close()
	if len(attempts) == 0 {
		return "", errors.New("UNVERIFIED: the session holds no call launch ticket, so there is no call leaf to look for")
	}
	found := ""
	err = filepath.WalkDir(os.Getenv("LEGION_TEST_CGROUP_ROOT"), func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() || found != "" {
			return nil
		}
		for _, a := range attempts {
			if d.Name() != "call-"+a {
				continue
			}
			events, err := os.ReadFile(filepath.Join(path, "cgroup.events"))
			if err != nil {
				return fmt.Errorf("read %s: %w", path, err)
			}
			if strings.Contains(string(events), "populated 1") {
				found = path
			}
		}
		return nil
	})
	return found, err
}

// stopped says whether the session has completed at least n stops and no driver holds its lease.
func (w *simWorld) stopped(n int) bool {
	evs, err := w.db.events(w.ctx, w.sid)
	if err != nil || countKind(evs, event.KindStopComplete) < n {
		return false
	}
	_, live, err := w.db.lease(w.ctx, w.sid)
	return err == nil && !live
}

// replayedReport sends the first drained processes_ended again under its own challenge, as an
// executor whose acknowledgement was lost would: once unchanged and once with another cutoff.
type replayedReport struct {
	mu        sync.Mutex
	done      bool
	original  int64 // the accepted row's seq
	drainID   uuid.UUID
	sameSeq   int64
	sameErr   error
	changeErr error
}

// resend acts on the first drained report only, and says whether it did.
func (r *replayedReport) resend(ctx context.Context, log *sessionlog.PG, sid uuid.UUID, reporter sessionlog.ExecutorCredential, ev event.Event, seq int64) bool {
	if ev.Kind != event.KindProcessesEnded {
		return false
	}
	body, err := event.Decode[event.ProcessesEnded](ev.Body)
	if err != nil || body.DrainID == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done {
		return false
	}
	r.done, r.original, r.drainID = true, seq, *body.DrainID
	r.sameSeq, r.sameErr = log.AppendEvidence(ctx, sid, reporter, ev)
	changed := body
	changed.Cutoff++
	again, err := event.New(event.KindProcessesEnded, ev.Author, changed)
	if err != nil {
		r.changeErr = err
		return true
	}
	_, r.changeErr = log.AppendEvidence(ctx, sid, reporter, again)
	return true
}

// checkStop holds a Stop schedule's log to what its plan asked: the stop completed, every
// aggregate is the executor's, the exact number of aggregates, and for a replay, what the log
// answered to each repeat.
func checkStop(t *testing.T, ctx context.Context, db *database, sid uuid.UUID, p plan, evs []event.Event,
	replay *replayedReport, noStart *heldConsume, spawned []spawnedProc, outside *outsideProc) {
	t.Helper()
	settled, completes := 0, 0
	for _, ev := range evs {
		switch ev.Kind {
		case event.KindEvidenceSettled:
			settled++
			if ev.Author != event.AuthorExecutor {
				t.Errorf("evidence_settled at seq %d is authored %s, want executor", ev.Seq, ev.Author)
			}
		case event.KindStopComplete:
			completes++
		}
	}
	wantStops := 1
	if len(p.resumeInputs) > 0 {
		wantStops = 2
	}
	if completes != wantStops {
		t.Errorf("the log holds %d stop_complete rows, want %d", completes, wantStops)
	}
	if p.settlements > 0 && settled != p.settlements {
		t.Errorf("the log holds %d evidence_settled rows, want %d", settled, p.settlements)
	}
	// Main's v120 rule: a reaper's cutoff is the log sequence of its generation's last committed
	// tool_started, 0 if none. The two schedules whose reaper reports must exist require one.
	reaperReports, bad := reaperCutoffs(evs)
	for _, b := range bad {
		t.Error(b)
	}
	if (p.holdConsume || p.replayReport) && reaperReports == 0 {
		t.Error("UNVERIFIED: no reaper processes_ended in the log, so the cutoff rule was never checked")
	}
	if p.holdConsume {
		// There is no tool to check parentage on, so an empty parentage pass would be green for
		// nothing. The case stands only on what was observed of the reaper itself.
		noStart.mu.Lock()
		switch {
		case !noStart.done:
			t.Error("UNVERIFIED: the call's consume was never reached, so nothing about the reaper was observed")
		case noStart.err != nil:
			t.Errorf("while holding the call's consume: %v", noStart.err)
		case len(noStart.children) != 0:
			t.Errorf("the reaper %v had children %v before the call's consume, so something was cloned", noStart.reaper, noStart.children)
		default:
			t.Logf("held consume: reaper %v live as %+v with no children", noStart.reaper, noStart.live)
		}
		noStart.mu.Unlock()
		if len(p.resumeInputs) > 0 {
			checkSecondGeneration(t, evs)
		} else {
			for _, ev := range evs {
				if ev.Kind == event.KindToolStarted {
					t.Errorf("a tool_started at seq %d, though the call's consume was refused", ev.Seq)
				}
			}
			if cut, ok := drainedCutoff(evs); !ok || cut != 0 {
				t.Errorf("the drained processes_ended has cutoff %d (found %v), want 0: the reaper forked nothing", cut, ok)
			}
		}
		if leaf, err := callLeafPopulated(ctx, db, sid); err != nil {
			t.Error(err)
		} else if leaf != "" {
			t.Errorf("the call's cgroup leaf %s is populated, though nothing of the call was cloned", leaf)
		}
	}
	if p.spawn {
		roles := map[string]spawnedProc{}
		for _, s := range spawned {
			roles[s.role] = s
		}
		held, okHeld := roles["held"]
		escaped, okEscaped := roles["escaped"]
		if !okHeld || !okEscaped || len(spawned) != 2 {
			t.Errorf("UNVERIFIED: observed %+v before the stop, want exactly one held child and one escaped descendant", spawned)
		}
		// The escaped descendant left the tool's tree, not the call's group: that is what makes
		// it the case a kill of the tool's process tree alone would miss.
		if okEscaped && !strings.Contains(escaped.cgroup, "/call-") {
			t.Errorf("the escaped descendant %+v is in cgroup %q, not in a call leaf, so it does not test the group kill",
				escaped.id, escaped.cgroup)
		}
		for _, s := range []spawnedProc{held, escaped} {
			if s.id.PID == 0 {
				continue
			}
			if now, err := observeRunning(s.id.PID); err == nil && now.id.StartTime == s.id.StartTime && now.id.BootID == s.id.BootID {
				t.Errorf("the %s descendant %+v (cgroup %s) is still running after the stop completed", s.role, s.id, s.cgroup)
			}
		}
		switch {
		case outside == nil:
			t.Error("UNVERIFIED: no outside process was started, so nothing shows the stop left unrelated work alone")
		case strings.Contains(outside.before.cgroup, "/call-") || (okEscaped && outside.before.cgroup == escaped.cgroup):
			t.Errorf("the outside process is in cgroup %q, inside the session's call group, so it is not outside",
				outside.before.cgroup)
		default:
			if err := outside.check(); err != nil {
				t.Errorf("the stop touched a process outside the session: %v", err)
			} else {
				t.Logf("after the stop: held and escaped descendants gone; the outside process %+v (cgroup %q) still running",
					outside.before.id, outside.before.cgroup)
			}
		}
	}
	if !p.replayReport {
		return
	}
	replay.mu.Lock()
	defer replay.mu.Unlock()
	if !replay.done {
		t.Error("no drained processes_ended was accepted, so the report could not be replayed")
		return
	}
	reports := 0
	for _, ev := range evs {
		if body, err := event.Decode[event.ProcessesEnded](ev.Body); err == nil && ev.Kind == event.KindProcessesEnded &&
			body.DrainID != nil && *body.DrainID == replay.drainID {
			reports++
		}
	}
	if replay.sameErr != nil || reports != 1 {
		t.Errorf("the unchanged report sent again answered (%d, %v) and the log holds %d reports for drain %s; "+
			"want no error and exactly one report", replay.sameSeq, replay.sameErr, reports, replay.drainID)
	}
	if !errors.Is(replay.changeErr, sessionlog.ErrStaleReport) {
		t.Errorf("a changed report under drain %s answered %v, want ErrStaleReport", replay.drainID, replay.changeErr)
	}
}

// checkSecondGeneration reads stop-second-generation-no-start's log by number: one executor
// incarnation; generation 1's call started at a real sequence after the turn's own rows, and its
// reaper report carries that sequence; generation 2 reserved its reaper after the first stop
// completed, started nothing, and its reaper report carries 0, not generation 1's sequence and not
// a count; and the aggregate settled after generation 2's report reaches past every reservation of
// the incarnation, generation 2's included.
func checkSecondGeneration(t *testing.T, evs []event.Event) {
	t.Helper()
	type report struct{ seq, cutoff int64 }
	incarnations := map[string]bool{}
	var starts []event.Event
	reaperReserved := map[int64]int64{} // generation -> seq of its reaper launch_reserved
	reports := map[int64]report{}       // generation -> its reaper report
	var lastReserved, firstComplete int64
	var settlements []event.EvidenceSettled
	var settledAt []int64
	for _, ev := range evs {
		switch ev.Kind {
		case event.KindToolStarted:
			var b event.ToolStarted
			if json.Unmarshal(ev.Body, &b) == nil {
				starts = append(starts, ev)
				incarnations[b.ExecutorIncarnation] = true
			}
		case event.KindLaunchReserved:
			var b event.LaunchReserved
			if json.Unmarshal(ev.Body, &b) == nil {
				incarnations[b.Incarnation.Incarnation.String()] = true
				lastReserved = ev.Seq
				if b.LaunchKind == "reaper" {
					reaperReserved[b.Generation] = ev.Seq
				}
			}
		case event.KindProcessesEnded:
			var b event.ProcessesEnded
			if json.Unmarshal(ev.Body, &b) == nil && b.Scope != "session_cgroup" {
				incarnations[b.Incarnation.Incarnation.String()] = true
				reports[b.Generation] = report{seq: ev.Seq, cutoff: b.Cutoff}
			}
		case event.KindEvidenceSettled:
			var b event.EvidenceSettled
			if json.Unmarshal(ev.Body, &b) == nil {
				settlements = append(settlements, b)
				settledAt = append(settledAt, ev.Seq)
			}
		case event.KindStopComplete:
			if firstComplete == 0 {
				firstComplete = ev.Seq
			}
		}
	}
	if len(incarnations) != 1 {
		t.Errorf("the run used executor incarnations %v, want exactly one", incarnations)
	}
	if len(starts) != 1 {
		t.Fatalf("the log holds %d tool_started rows, want exactly generation 1's", len(starts))
	}
	var first event.ToolStarted
	if err := json.Unmarshal(starts[0].Body, &first); err != nil {
		t.Fatal(err)
	}
	startSeq := starts[0].Seq
	if first.Generation != 1 || startSeq <= 1 {
		t.Errorf("the one tool_started is generation %d at seq %d; want generation 1 after the turn's own rows", first.Generation, startSeq)
	}
	r1, ok1 := reports[1]
	r2, ok2 := reports[2]
	switch {
	case !ok1 || !ok2:
		t.Fatalf("reaper reports by generation %v; want one for generation 1 and one for generation 2", reports)
	case r1.cutoff != startSeq:
		t.Errorf("generation 1's reaper report has cutoff %d; its tool_started committed at seq %d", r1.cutoff, startSeq)
	case r2.cutoff != 0:
		t.Errorf("generation 2's reaper report has cutoff %d, want 0: it started nothing (generation 1 started at %d, one start in all)",
			r2.cutoff, startSeq)
	}
	g2, ok := reaperReserved[2]
	if !ok || g2 <= firstComplete {
		t.Errorf("generation 2's reaper was reserved at seq %d (found %v), want after the first stop_complete at %d", g2, ok, firstComplete)
	}
	// The aggregate written after generation 2's report.
	covered := int64(-1)
	for i, s := range settlements {
		if settledAt[i] > r2.seq {
			covered = s.CoveredThrough
		}
	}
	if covered < lastReserved {
		t.Errorf("the aggregate after generation 2's report covers through %d (-1: none), not past the latest reservation at seq %d",
			covered, lastReserved)
	}
	t.Logf("generation 1 started at seq %d and reported cutoff %d; generation 2 reserved at %d and reported cutoff %d; "+
		"aggregate through %d covers the latest reservation at %d", startSeq, r1.cutoff, g2, r2.cutoff, covered, lastReserved)
}

// drainedCutoff is the cutoff of the first processes_ended that answers a drain challenge.
func drainedCutoff(evs []event.Event) (int64, bool) {
	for _, ev := range evs {
		if ev.Kind != event.KindProcessesEnded {
			continue
		}
		var b event.ProcessesEnded
		if json.Unmarshal(ev.Body, &b) == nil && b.DrainID != nil {
			return b.Cutoff, true
		}
	}
	return 0, false
}

// reaperCutoffs checks Main's v120 rule on a run's real log: a reaper's processes_ended (any scope
// but session_cgroup) carries as its cutoff the log sequence of the last committed tool_started of
// that exact generation - executor incarnation and generation, as the start row recorded them when
// it committed - or 0 when the generation started nothing. The history is built in log order from
// each start's own row, so a later retry of a call in another generation adds an entry and never
// rewrites an earlier one, and nothing is taken from where a call last ran or from an
// incarnation-wide watermark: a generation that starts nothing reports 0 even after an earlier
// generation of the same incarnation started at a high sequence. Main's companion rule is checked
// in the same pass: a call whose tool_started committed never commits a second one. Main's D32
// rule for the other scope is checked too: a session_cgroup report echoes exactly the head H its
// cgroup_retired row persisted, which is earlier than that row and no earlier than any start of
// the incarnation. It returns the number of reaper reports read and every violation.
func reaperCutoffs(evs []event.Event) (int, []string) {
	lastStart := map[string]int64{}   // incarnation/generation -> seq of its last committed tool_started
	startedAt := map[string]int64{}   // call id -> seq of its committed tool_started
	retiredHead := map[string]int64{} // incarnation/cgroup/request -> head its retirement persisted
	reports := 0
	var bad []string
	for _, ev := range evs {
		switch ev.Kind {
		case event.KindToolStarted:
			var b event.ToolStarted
			if json.Unmarshal(ev.Body, &b) != nil {
				continue
			}
			if first, ok := startedAt[b.CallID]; ok {
				bad = append(bad, fmt.Sprintf("call %s committed a second tool_started at seq %d after its first at seq %d",
					b.CallID, ev.Seq, first))
			} else {
				startedAt[b.CallID] = ev.Seq
			}
			lastStart[fmt.Sprintf("%s/%d", b.ExecutorIncarnation, b.Generation)] = ev.Seq
		case event.KindCgroupRetired:
			var b event.CgroupRetired
			if json.Unmarshal(ev.Body, &b) != nil {
				continue
			}
			// D32: the retirement persists H, the log head captured under its lock. H is earlier
			// than the retirement row itself and no earlier than any start of the incarnation.
			key := fmt.Sprintf("%s/%d/%d", b.Incarnation.Incarnation, b.CgroupID, b.RequestSeq)
			retiredHead[key] = b.Cutoff
			if b.Cutoff >= ev.Seq {
				bad = append(bad, fmt.Sprintf("the retirement at seq %d records head %d, not a head captured before it", ev.Seq, b.Cutoff))
			}
			for k, s := range lastStart {
				if strings.HasPrefix(k, b.Incarnation.Incarnation.String()+"/") && s > b.Cutoff {
					bad = append(bad, fmt.Sprintf("the retirement at seq %d records head %d, below generation %s's start at seq %d",
						ev.Seq, b.Cutoff, k, s))
				}
			}
		case event.KindProcessesEnded:
			var b event.ProcessesEnded
			if json.Unmarshal(ev.Body, &b) != nil {
				continue
			}
			if b.Scope == "session_cgroup" {
				// D32: a group report echoes exactly the head its retirement persisted - not a
				// generation's start, not a head read later at the challenge.
				key := fmt.Sprintf("%s/%d/%d", b.Incarnation.Incarnation, b.CgroupID, b.RequestSeq)
				h, ok := retiredHead[key]
				switch {
				case !ok:
					bad = append(bad, fmt.Sprintf("the group report at seq %d answers no retirement of instance %s", ev.Seq, key))
				case b.Cutoff != h:
					bad = append(bad, fmt.Sprintf("the group report at seq %d for instance %s has cutoff %d; its retirement recorded head %d",
						ev.Seq, key, b.Cutoff, h))
				}
				continue
			}
			reports++
			key := fmt.Sprintf("%s/%d", b.Incarnation.Incarnation, b.Generation)
			if want := lastStart[key]; b.Cutoff != want {
				bad = append(bad, fmt.Sprintf("the reaper report at seq %d for generation %s has cutoff %d; the last tool_started "+
					"of that generation committed at seq %d (0 means none)", ev.Seq, key, b.Cutoff, want))
			}
		}
	}
	return reports, bad
}

// killReapers SIGKILLs every reaper the session's tickets recorded as handed off, as a machine
// loss would. The pid comes from the log's handoff tuple, never from ps, and the live process's
// start ticks and boot id must match it before the signal, so a recycled pid is never killed.
func killReapers(ctx context.Context, db *database, sid uuid.UUID) error {
	tickets, defects, err := handoffChildren(ctx, db, sid)
	if err != nil {
		return err
	}
	if len(defects) > 0 {
		return errors.New(strings.Join(defects, "; "))
	}
	killed := 0
	for gen, c := range tickets {
		live, err := identify(int(c.PID))
		if err != nil {
			return fmt.Errorf("the reaper of generation %s (%v) is not live to kill: %w", gen, c, err)
		}
		if int64(live.StartTime) != c.StartTicks || live.BootID != c.BootID {
			return fmt.Errorf("pid %d is %+v, not generation %s's reaper %v; refusing to signal it", c.PID, live, gen, c)
		}
		if err := syscall.Kill(int(c.PID), syscall.SIGKILL); err != nil {
			return fmt.Errorf("kill the reaper of generation %s: %w", gen, err)
		}
		killed++
	}
	if killed == 0 {
		return errors.New("the session's tickets record no handed-off reaper, so the loss would leave a live reaper to adopt")
	}
	return nil
}
