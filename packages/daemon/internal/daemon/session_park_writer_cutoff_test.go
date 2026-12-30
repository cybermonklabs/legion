package daemon

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	parkWriterTraceVariable = "LEGION_PARK_WRITER_TRACE"
	parkWriterEndVariable   = "LEGION_PARK_WRITER_END"
	parkWriterTest          = "TestParkWriterProcess"
	parkWriterPeriod        = time.Second
	parkWriterTakes         = 200 * time.Millisecond
	parkWriterConnected     = 10 * time.Second
	parkWriterBefore        = 2 * parkWriterPeriod
	parkWriterWatch         = 3 * parkWriterPeriod
	parkWriterCut           = 15 * time.Second
	parkWriterClockSlack    = 500 * time.Millisecond
	parkWriterHeld          = "notifications.held.dispatch.issue."
	parkWriterNotices       = "notifications.dispatch.issue."
)

type parkWriterRig struct {
	*admittedParkRig
	traces string
	link   *dispatchLink
}

type parkWrite struct {
	writer     string
	n          int
	start, end time.Time
}

func (w parkWrite) String() string {
	end := "unfinished"
	if !w.end.IsZero() {
		end = "ended " + w.end.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%s write %d started %s, %s", w.writer, w.n, w.start.UTC().Format(time.RFC3339Nano), end)
}

type parkWriterEvent struct {
	ID        int64     `json:"id"`
	Seq       int64     `json:"seq"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
	Actor     struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Proven bool   `json:"proven"`
	} `json:"actor"`
	Payload struct {
		Status     string   `json:"status"`
		Changed    []string `json:"changed"`
		StatusRole string   `json:"status_role"`
	} `json:"payload"`
}

// TestASessionsParkCutsOffTheWritesOfTheTeamItStops runs the independent writer of
// v-engine-run-epoch beside the local team of an admitted root and its open child: each role
// process of the tree starts, as its own job, a writer that starts one write a second and records
// each start and end on the machine's clock. An ordinary authenticated session moves the root to
// backlog in compatibility mode. Where the daemon can receive the stop, no writer of the tree
// starts a write more than ten seconds after Dispatch committed it (R45). Where the daemon is
// disconnected from Dispatch (its reads cut and its notifications held), the writers keep writing
// until it can read the stop, and none starts a write after the daemon's first successful check
// that shows the stop; a write in progress may finish. Each case first shows a write started
// immediately before its cutoff. A late write is found in the writers' own records, whether or not
// the team's role processes exited.
func TestASessionsParkCutsOffTheWritesOfTheTeamItStops(t *testing.T) {
	t.Parallel()
	began := time.Now()
	p := newParkWriterRig(t, "connected", "disconnected")
	connected, disconnected := p.trees[0], p.trees[1]
	p.step("connected-daemon-stops-its-writers-within-ten-seconds", func(t *testing.T) {
		p.setting(t, false)
		p.connectedCutoff(t, connected)
	})
	p.step("disconnected-daemon-stops-its-writers-at-its-first-check", func(t *testing.T) {
		p.setting(t, false)
		p.disconnectedCutoff(t, disconnected)
	})
	t.Logf("wall time %s", time.Since(began))
}

//nolint:paralleltest // it is the writer job a role process of the writer-cutoff rig starts, and it exits the test binary.
func TestParkWriterProcess(t *testing.T) {
	trace := os.Getenv(parkWriterTraceVariable)
	if trace == "" {
		return
	}
	if err := runParkWriter(trace, os.Getenv(parkWriterEndVariable)); err != nil {
		fmt.Fprintln(os.Stderr, "park writer:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runParkWriter(trace, end string) error {
	until := time.Now().Add(testwait.DefaultSpan)
	if end != "" {
		parsed, err := time.Parse(time.RFC3339Nano, end)
		if err != nil {
			return fmt.Errorf("%s %q: %w", parkWriterEndVariable, end, err)
		}
		until = parsed
	}
	record, err := os.OpenFile(trace, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = record.Close() }()
	data, err := os.OpenFile(trace+".data", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = data.Close() }()
	if _, err := fmt.Fprintf(record, "pid %d %d\n", os.Getpid(), time.Now().UnixNano()); err != nil {
		return err
	}
	for n := 1; time.Now().Before(until); n++ {
		start := time.Now()
		if _, err := fmt.Fprintf(record, "start %d %d\n", n, start.UnixNano()); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(data, "write %d begins %d\n", n, start.UnixNano()); err != nil {
			return err
		}
		time.Sleep(parkWriterTakes)
		if _, err := fmt.Fprintf(data, "write %d ends\n", n); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(record, "end %d %d\n", n, time.Now().UnixNano()); err != nil {
			return err
		}
		time.Sleep(time.Until(start.Add(parkWriterPeriod)))
	}
	return nil
}

func newParkWriterRig(t *testing.T, names ...string) *parkWriterRig {
	t.Helper()
	p := &parkWriterRig{admittedParkRig: &admittedParkRig{pids: t.TempDir()}, traces: t.TempDir()}
	wrapper := filepath.Join(p.pids, "legion")
	var standIn string
	p.idleWakeRig = newIdleRigWith(t, idleRigOptions{
		configure: func(cfg *config.Config) { cfg.AdmissionCap = 4 * len(names) },
		launchTools: func(o *sandbox.Options) {
			if o.Tools.Legion == standIn {
				o.Tools.Legion = wrapper
			}
		},
		BeforeBoot: func(r *idleWakeRig) {
			standIn = filepath.Join(r.toolsDir(), "legion")
			var writers []string
			for i, name := range names {
				tree := admittedParkTree{name: name, root: r.cfg.Project + "-" + strconv.Itoa(i+1),
					child: r.cfg.Project + "-" + strconv.Itoa(len(names)+i+1)}
				p.trees = append(p.trees, tree)
				writers = append(writers, tree.root, tree.child)
			}
			p.writeWrapper(t, wrapper, standIn, writers)
			p.link = newDispatchLink(t)
			p.board = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: r.natsURL,
				env: []string{"ENVOY_URL=" + r.listener.url, "DISPATCH_PROOF_ORIGINS=" + p.link.url()}})
			p.link.aim(t, p.board.base)
			r.cfg.DispatchURL = p.link.url()
			if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(p.board.token+"\n"), 0o600); err != nil {
				t.Fatalf("write the scratch Dispatch bearer: %v", err)
			}
			dispatchCall(t, p.board.base, http.MethodPost, "/api/v1/projects", map[string]any{"key": r.cfg.Project, "name": "Writer cutoff"}, nil)
			dispatchCall(t, p.board.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, nil)
			for _, tree := range p.trees {
				for _, key := range []string{tree.root, tree.child} {
					token, err := claim.NewToken(r.project, key, claim.RoleArchitect)
					if err != nil {
						t.Fatal(err)
					}
					r.issues = append(r.issues, idleRigIssue{name: key, key: key, tree: tree.root, pod: sandbox.SandboxName(token),
						role: claim.RoleArchitect, roles: []claim.Role{claim.RoleArchitect, claim.RoleImplementer}})
				}
			}
		},
	})
	t.Cleanup(func() { p.endWriters(t) })
	mirrored, stop := map[string]string{}, make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			p.mirrorTaskDirs(mirrored)
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	for _, tree := range p.trees {
		if key := createDispatchIssue(t, p.board.base, tree.name, map[string]any{
			"project": p.cfg.Project, "title": "Writer root " + tree.name, "labels": []string{"legion"},
		}, asPerson); key != tree.root {
			t.Fatalf("Dispatch made %s, want the root %s", key, tree.root)
		}
		setDispatchStatus(t, p.board.base, tree.root, "todo")
	}
	settled(t, p.api, "admit each labelled root", func(s api.State) bool {
		for _, tree := range p.trees {
			if !slices.Contains(s.Admission.Active, tree.root) {
				return false
			}
		}
		return true
	})
	for _, tree := range p.trees {
		if key := createDispatchIssue(t, p.board.base, tree.name, map[string]any{
			"project": p.cfg.Project, "title": "Writer child " + tree.name, "parent": tree.root, "labels": []string{"legion"},
		}, asPerson); key != tree.child {
			t.Fatalf("Dispatch made %s, want the child %s", key, tree.child)
		}
		p.release(t, tree)
		setDispatchStatus(t, p.board.base, tree.child, "todo")
	}
	for _, tree := range p.trees {
		worker := p.worker(t, tree.child)
		t.Logf("tree %s: root %s, child %s; the child's %s worker is pid %d", tree.name, tree.root, tree.child, worker.role, worker.pid)
	}
	return p
}

func (p *parkWriterRig) writeWrapper(t *testing.T, wrapper, standIn string, writers []string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	end := time.Now().Add(testwait.DefaultSpan + testwait.Margin())
	if deadline, bounded := t.Deadline(); bounded {
		end = deadline.Add(-replySpare())
	}
	timeout := max(1, int(time.Until(end)/time.Second)+1)
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$$\" >>" + shellQuote(p.pids) + "/\"$LEGION_ISSUE.$LEGION_ROLE\"\n" +
		"case ' " + strings.Join(writers, " ") + " ' in\n" +
		"*\" $LEGION_ISSUE \"*)\n" +
		"\t(\n" +
		"\t\tunset TEST_TIMEOUT TEST_TOTAL_SHARDS\n" +
		"\t\t" + parkWriterTraceVariable + "=" + shellQuote(p.traces) + "/\"$LEGION_ISSUE.$LEGION_ROLE.$$\"\n" +
		"\t\t" + parkWriterEndVariable + "=" + shellQuote(end.UTC().Format(time.RFC3339Nano)) + "\n" +
		"\t\t" + idleRigURLVariable + "=park-writer\n" +
		"\t\texport " + parkWriterTraceVariable + " " + parkWriterEndVariable + " " + idleRigURLVariable + "\n" +
		"\t\texec " + shellQuote(self) + " -test.run='^" + parkWriterTest + "$' -test.count=1 -test.timeout=" + strconv.Itoa(timeout) + "s\n" +
		"\t) </dev/null >>" + shellQuote(p.traces) + "/writers.log 2>&1 &\n" +
		"\t;;\n" +
		"esac\n" +
		"exec " + shellQuote(standIn) + " \"$@\"\n"
	if err := execfile.Write(wrapper, []byte(script), 0o755); err != nil {
		t.Fatalf("write the legion wrapper that records each role process's pid and starts its writer: %v", err)
	}
}

func (p *parkWriterRig) connectedCutoff(t *testing.T, tree admittedParkTree) {
	t.Helper()
	team := p.team(t, tree)
	p.awaitWrites(t, tree)
	p.logClaims(t, tree)
	event := p.sessionPark(t, tree)
	commit := event.CreatedAt
	p.wroteBefore(t, tree, commit, "Dispatch committed the park")
	p.teamExits(t, tree, team, commit)
	cutoff := commit.Add(parkWriterConnected)
	p.watchPast(cutoff)
	p.noWriteAfter(t, tree, cutoff, fmt.Sprintf("ten seconds after Dispatch committed %s's park at %s", tree.root, commit.UTC().Format(time.RFC3339Nano)))
	row := p.row(t, tree.root)
	t.Logf("the daemon holds %s stopped by %q at stop_seq %d by %q", tree.root, row.stoppedBy, row.stopSeq, row.stopActor)
	if row.stoppedBy != tree.root || row.stopSeq != event.Seq {
		t.Fatalf("%s is stopped by %q at stop_seq %d, want stopped by itself at sequence %d", tree.root, row.stoppedBy, row.stopSeq, event.Seq)
	}
}

func (p *parkWriterRig) disconnectedCutoff(t *testing.T, tree admittedParkTree) {
	t.Helper()
	team := p.team(t, tree)
	p.awaitWrites(t, tree)
	p.logClaims(t, tree)
	held := p.disconnect(t)
	event := p.sessionPark(t, tree)
	commit := event.CreatedAt
	p.wroteBefore(t, tree, commit, "Dispatch committed the park")
	time.Sleep(time.Until(commit.Add(parkWriterCut)))
	if row := p.row(t, tree.root); row.stoppedBy != "" || len(p.stopsSeen(t, tree.root)) != 0 || len(p.stopsSeen(t, tree.child)) != 0 {
		t.Fatalf("premise: the daemon took %s's park while cut off from Dispatch: %s %+v, receipts %v and %v",
			tree.root, tree.root, row, p.stopsSeen(t, tree.root), p.stopsSeen(t, tree.child))
	}
	for _, worker := range team {
		if runs, how := worker.runs(); !runs {
			t.Fatalf("premise: %s's %s process %d is %s while the daemon was cut off from Dispatch", worker.issue, worker.role, worker.pid, how)
		}
	}
	reconnect := time.Now()
	p.wroteBefore(t, tree, reconnect, "the daemon was reconnected to Dispatch")
	if after := p.writesAfter(tree, commit.Add(parkWriterConnected)); len(after) == 0 {
		t.Fatalf("premise: no writer of %s's tree started a write more than ten seconds after the commit while the daemon was cut off", tree.root)
	}
	p.reconnect(t, held)
	check := p.firstCheck(t, tree, event, reconnect)
	p.teamExits(t, tree, team, check)
	p.watchPast(check)
	p.noWriteAfter(t, tree, check, "the daemon's first successful check that showed "+tree.root+"'s park")
}

func (p *parkWriterRig) team(t *testing.T, tree admittedParkTree) []admittedParkWorker {
	t.Helper()
	p.worker(t, tree.child)
	team := append(p.liveWorkers(tree.root), p.liveWorkers(tree.child)...)
	for _, worker := range team {
		t.Logf("the local team of %s's tree: %s's %s process %d, started at tick %s", tree.root, worker.issue, worker.role, worker.pid, worker.started)
	}
	return team
}

func (p *parkWriterRig) awaitWrites(t *testing.T, tree admittedParkTree) {
	t.Helper()
	idleRigEventually(t, "a writer of "+tree.child+" to start two writes", func() bool {
		counts := map[string]int{}
		for _, write := range p.writes(t, tree.child) {
			counts[write.writer]++
		}
		for _, count := range counts {
			if count >= 2 {
				return true
			}
		}
		return false
	})
	for _, writer := range p.writerNames(tree) {
		t.Logf("writer %s writes beside the team", writer)
	}
}

func (p *parkWriterRig) logClaims(t *testing.T, tree admittedParkTree) {
	t.Helper()
	for _, c := range p.api.claims() {
		if c.Issue == tree.root || c.Issue == tree.child {
			t.Logf("claim %s: issue %s, role %s, launch generation %d, %s, session %s", c.Token, c.Issue, c.Role, c.Generation, c.State, c.Session)
		}
	}
}

func (p *parkWriterRig) sessionPark(t *testing.T, tree admittedParkTree) parkWriterEvent {
	t.Helper()
	sent := time.Now()
	status, answer := p.provenWrite(t, "ses-writer-park-"+tree.name, http.MethodPatch, "/api/v1/issues/"+tree.root, map[string]any{"status": "backlog"})
	answered := time.Now()
	if status != http.StatusOK {
		t.Fatalf("the proven session's move of %s to backlog = %d %s, want 200", tree.root, status, answerNote(answer))
	}
	var events []parkWriterEvent
	dispatchCall(t, p.board.base, http.MethodGet, "/api/v1/issues/"+tree.root+"/events", nil, &events)
	var event parkWriterEvent
	for _, stored := range events {
		if stored.Type == "issue.updated" && slices.Contains(stored.Payload.Changed, "status") {
			event = stored
		}
	}
	t.Logf("Dispatch committed event %d, %s at sequence %d of %s at %s: actor %s:%s proven %t, changed %v, status %s, status_role %q; the PATCH was sent at %s and answered at %s",
		event.ID, event.Type, event.Seq, tree.root, event.CreatedAt.UTC().Format(time.RFC3339Nano), event.Actor.Kind, event.Actor.ID, event.Actor.Proven,
		event.Payload.Changed, event.Payload.Status, event.Payload.StatusRole, sent.UTC().Format(time.RFC3339Nano), answered.UTC().Format(time.RFC3339Nano))
	if event.ID == 0 || event.Payload.Status != "backlog" || event.Actor.Kind != "session" || event.Payload.StatusRole != "" {
		t.Fatalf("premise: %s's last status event is %+v, want the session's move to backlog with no status_role", tree.root, event)
	}
	if event.CreatedAt.Before(sent.Add(-parkWriterClockSlack)) || event.CreatedAt.After(answered.Add(parkWriterClockSlack)) {
		t.Fatalf("premise: Dispatch committed the park at %s, outside the PATCH's span %s to %s on this test's clock: the clocks are not one",
			event.CreatedAt.UTC().Format(time.RFC3339Nano), sent.UTC().Format(time.RFC3339Nano), answered.UTC().Format(time.RFC3339Nano))
	}
	return event
}

func (p *parkWriterRig) teamExits(t *testing.T, tree admittedParkTree, team []admittedParkWorker, since time.Time) {
	t.Helper()
	exited := map[int]time.Time{}
	if !testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), 50*time.Millisecond, func() bool {
		for _, worker := range team {
			if _, seen := exited[worker.pid]; seen {
				continue
			}
			if runs, _ := worker.runs(); !runs {
				exited[worker.pid] = time.Now()
			}
		}
		return len(exited) == len(team)
	}) {
		var left []string
		for _, worker := range team {
			if runs, how := worker.runs(); runs {
				left = append(left, fmt.Sprintf("%s's %s process %d (%s)", worker.issue, worker.role, worker.pid, how))
			}
		}
		t.Fatalf("%v still run %s after %s; %s %+v\n%s", left, admittedParkExit, since.UTC().Format(time.RFC3339Nano), tree.root, p.row(t, tree.root), p.diagnose())
	}
	for _, worker := range team {
		t.Logf("%s's %s process %d was seen gone at %s, %s after %s", worker.issue, worker.role, worker.pid,
			exited[worker.pid].UTC().Format(time.RFC3339Nano), exited[worker.pid].Sub(since), since.UTC().Format(time.RFC3339Nano))
	}
}

func (p *parkWriterRig) watchPast(cutoff time.Time) {
	time.Sleep(time.Until(cutoff.Add(parkWriterWatch)))
}

func (p *parkWriterRig) wroteBefore(t *testing.T, tree admittedParkTree, at time.Time, what string) {
	t.Helper()
	var last *parkWrite
	for _, write := range p.treeWrites(t, tree) {
		if !write.start.After(at) && (last == nil || write.start.After(last.start)) {
			last = &write
		}
	}
	if last == nil || at.Sub(last.start) > parkWriterBefore {
		t.Fatalf("no writer of %s's tree started a write in the %s before %s at %s; last write before it: %v",
			tree.root, parkWriterBefore, what, at.UTC().Format(time.RFC3339Nano), last)
	}
	t.Logf("%s at %s; the last write start before it: %s, %s earlier", what, at.UTC().Format(time.RFC3339Nano), last, at.Sub(last.start))
}

func (p *parkWriterRig) noWriteAfter(t *testing.T, tree admittedParkTree, cutoff time.Time, what string) {
	t.Helper()
	var finishing []parkWrite
	for _, write := range p.treeWrites(t, tree) {
		if !write.start.After(cutoff) && (write.end.IsZero() || write.end.After(cutoff)) {
			finishing = append(finishing, write)
		}
	}
	for _, write := range finishing {
		t.Logf("in progress at the cutoff (%s), which it may finish: %s", what, write)
	}
	if late := p.writesAfter(tree, cutoff); len(late) != 0 {
		t.Fatalf("(writer) %d writes of %s's tree started after %s at %s:\n%s",
			len(late), tree.root, what, cutoff.UTC().Format(time.RFC3339Nano), parkWriteLines(late))
	}
	t.Logf("no writer of %s's tree started a write after %s at %s, watched to %s", tree.root, what,
		cutoff.UTC().Format(time.RFC3339Nano), cutoff.Add(parkWriterWatch).UTC().Format(time.RFC3339Nano))
}

func parkWriteLines(writes []parkWrite) string {
	lines := make([]string, len(writes))
	for i, write := range writes {
		lines[i] = write.String()
	}
	return strings.Join(lines, "\n")
}

func (p *parkWriterRig) writesAfter(tree admittedParkTree, cutoff time.Time) []parkWrite {
	var late []parkWrite
	for _, write := range p.treeWrites(nil, tree) {
		if write.start.After(cutoff) {
			late = append(late, write)
		}
	}
	return late
}

func (p *parkWriterRig) treeWrites(t *testing.T, tree admittedParkTree) []parkWrite {
	return append(p.writes(t, tree.root), p.writes(t, tree.child)...)
}

func (p *parkWriterRig) writerNames(tree admittedParkTree) []string {
	var names []string
	for _, key := range []string{tree.root, tree.child} {
		files, _ := filepath.Glob(filepath.Join(p.traces, key+".*"))
		for _, file := range files {
			if !strings.HasSuffix(file, ".data") {
				names = append(names, filepath.Base(file))
			}
		}
	}
	return names
}

func (p *parkWriterRig) writes(t *testing.T, key string) []parkWrite {
	files, _ := filepath.Glob(filepath.Join(p.traces, key+".*"))
	var writes []parkWrite
	for _, file := range files {
		if strings.HasSuffix(file, ".data") {
			continue
		}
		read, _, err := readParkTrace(file)
		if err != nil && t != nil {
			t.Fatalf("read the writer's trace %s: %v", file, err)
		}
		writes = append(writes, read...)
	}
	slices.SortFunc(writes, func(a, b parkWrite) int { return a.start.Compare(b.start) })
	return writes
}

func readParkTrace(file string) ([]parkWrite, int, error) {
	raw, err := os.Open(file)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = raw.Close() }()
	name := filepath.Base(file)
	byN := map[int]*parkWrite{}
	var order []int
	pid := 0
	lines := bufio.NewScanner(raw)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) != 3 {
			continue
		}
		n, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		at, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "pid":
			pid = n
		case "start":
			byN[n] = &parkWrite{writer: name, n: n, start: time.Unix(0, at)}
			order = append(order, n)
		case "end":
			if write, ok := byN[n]; ok {
				write.end = time.Unix(0, at)
			}
		}
	}
	writes := make([]parkWrite, 0, len(order))
	for _, n := range order {
		writes = append(writes, *byN[n])
	}
	return writes, pid, lines.Err()
}

func (p *parkWriterRig) endWriters(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(p.traces, "*.*.*"))
	for _, file := range files {
		if strings.HasSuffix(file, ".data") {
			continue
		}
		_, pid, err := readParkTrace(file)
		if err != nil || pid <= 0 {
			continue
		}
		cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		if err != nil || !strings.Contains(string(cmdline), parkWriterTest) {
			continue
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err == nil {
			t.Logf("the writer %s, pid %d, still ran at the test's end; killed it", filepath.Base(file), pid)
		}
	}
}

type parkHeldNotices struct {
	from uint64
}

func (p *parkWriterRig) disconnect(t *testing.T) parkHeldNotices {
	t.Helper()
	ctx := t.Context()
	stream, err := p.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	carried, refused := p.link.set(true)
	p.transform(t, &jetstream.SubjectTransformConfig{Source: parkWriterNotices + ">", Destination: parkWriterHeld + ">"})
	t.Logf("cut the daemon off from Dispatch at %s: its link closed after carrying %d connections (%d refused), and Dispatch's issue notifications from stream message %d on are held",
		time.Now().UTC().Format(time.RFC3339Nano), carried, refused, info.State.LastSeq+1)
	return parkHeldNotices{from: info.State.LastSeq + 1}
}

func (p *parkWriterRig) reconnect(t *testing.T, held parkHeldNotices) {
	t.Helper()
	ctx := t.Context()
	carried, refused := p.link.set(false)
	p.transform(t, nil)
	stream, err := p.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	var released []string
	var last uint64
	for next := held.from; ; {
		msg, err := stream.GetMsg(ctx, next, jetstream.WithGetMsgSubject(parkWriterHeld+">"))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			break
		}
		if err != nil {
			t.Fatalf("read the held notifications from stream message %d: %v", next, err)
		}
		next = msg.Sequence + 1
		original := parkWriterNotices + strings.TrimPrefix(msg.Subject, parkWriterHeld)
		out := &nats.Msg{Subject: original, Data: msg.Data, Header: nats.Header{}}
		for key, values := range msg.Header {
			if !strings.EqualFold(key, "Nats-Msg-Id") {
				out.Header[key] = values
			}
		}
		ack, err := p.js.PublishMsg(ctx, out)
		if err != nil {
			t.Fatalf("release the held notification %d on %s: %v", msg.Sequence, original, err)
		}
		released = append(released, fmt.Sprintf("%d as %d on %s", msg.Sequence, ack.Sequence, original))
		last = ack.Sequence
	}
	t.Logf("reconnected the daemon to Dispatch at %s: its link had refused %d connections while cut (%d carried in all); released the held notifications %v",
		time.Now().UTC().Format(time.RFC3339Nano), refused, carried, released)
	if last != 0 {
		dispatchHandled(t, p.js, p.cfg.Project, last)
	}
}

func (p *parkWriterRig) firstCheck(t *testing.T, tree admittedParkTree, event parkWriterEvent, reconnect time.Time) time.Time {
	t.Helper()
	idleRigEventually(t, "the daemon to take "+tree.root+"'s park after the reconnection", func() bool {
		return p.row(t, tree.root).stoppedBy == tree.root
	})
	ids := []string{intake.DispatchEventID(event.ID)}
	var notices []parkWriterEvent
	dispatchCall(t, p.board.base, http.MethodGet, "/api/v1/issues/"+tree.child+"/events", nil, &notices)
	for _, notice := range notices {
		if notice.Seq > 0 && notice.Type == intake.StopReachedEventType {
			ids = append(ids, intake.DispatchEventID(notice.ID))
		}
	}
	var check time.Time
	var basis []string
	consider := func(what string, at time.Time) {
		basis = append(basis, what+" "+at.UTC().Format(time.RFC3339Nano))
		if check.IsZero() || at.Before(check) {
			check = at
		}
	}
	for _, id := range ids {
		var at time.Time
		if err := p.pool.QueryRow(t.Context(), "select processed_at from processed_events where source = 'dispatch' and event_id = $1", id).Scan(&at); err == nil {
			consider("the daemon began to apply "+id, at)
		}
	}
	for _, key := range []string{tree.root, tree.child} {
		if seen, ok := p.stopsSeen(t, key)[tree.root]; ok {
			consider(key+"'s receipt of "+tree.root+"'s stop", seen.At)
		}
	}
	t.Logf("the daemon's first successful check that showed %s's park: %s, from %v", tree.root, check.UTC().Format(time.RFC3339Nano), basis)
	if check.IsZero() || check.Before(reconnect.Add(-parkWriterClockSlack)) {
		t.Fatalf("premise: the daemon's first check that showed the park is %s, before the reconnection at %s: it was not cut off, or the clocks are not one",
			check.UTC().Format(time.RFC3339Nano), reconnect.UTC().Format(time.RFC3339Nano))
	}
	return check
}

type dispatchLink struct {
	listener net.Listener

	mu      sync.Mutex
	target  string
	cut     bool
	open    map[net.Conn]struct{}
	carried int
	refused int
}

func newDispatchLink(t *testing.T) *dispatchLink {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the daemon's link to Dispatch: %v", err)
	}
	l := &dispatchLink{listener: listener, open: map[net.Conn]struct{}{}}
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go l.carry(conn)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-accepted
		l.set(true)
	})
	return l
}

func (l *dispatchLink) aim(t *testing.T, base string) {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse the scratch Dispatch address %s: %v", base, err)
	}
	l.mu.Lock()
	l.target = target.Host
	l.mu.Unlock()
}

func (l *dispatchLink) url() string { return "http://" + l.listener.Addr().String() }

func (l *dispatchLink) carry(conn net.Conn) {
	l.mu.Lock()
	cut, target := l.cut, l.target
	if cut {
		l.refused++
	}
	l.mu.Unlock()
	if cut || target == "" {
		_ = conn.Close()
		return
	}
	var dialer net.Dialer
	up, err := dialer.Dial("tcp", target)
	if err != nil {
		_ = conn.Close()
		return
	}
	l.mu.Lock()
	if l.cut {
		l.refused++
		l.mu.Unlock()
		_ = conn.Close()
		_ = up.Close()
		return
	}
	l.open[conn], l.open[up] = struct{}{}, struct{}{}
	l.carried++
	l.mu.Unlock()
	go func() {
		_, _ = io.Copy(up, conn)
		_ = up.Close()
		_ = conn.Close()
	}()
	_, _ = io.Copy(conn, up)
	_ = conn.Close()
	_ = up.Close()
	l.mu.Lock()
	delete(l.open, conn)
	delete(l.open, up)
	l.mu.Unlock()
}

func (l *dispatchLink) set(cut bool) (carried, refused int) {
	l.mu.Lock()
	l.cut = cut
	var closing []net.Conn
	if cut {
		for conn := range l.open {
			closing = append(closing, conn)
		}
	}
	carried, refused = l.carried, l.refused
	l.mu.Unlock()
	for _, conn := range closing {
		_ = conn.Close()
	}
	return carried, refused
}
