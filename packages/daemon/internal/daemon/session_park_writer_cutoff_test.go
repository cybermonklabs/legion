package daemon

import (
	"bufio"
	"context"
	"encoding/json"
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

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	parkWriterCut           = 3 * parkWriterPeriod
	parkWriterSettle        = 10 * time.Second
	parkWriterClockSlack    = 500 * time.Millisecond
	parkWriterHeld          = "notifications.held.dispatch.issue."
	parkWriterNotices       = "notifications.dispatch.issue."
	parkHeldQuiet           = 5 * time.Second
	parkPremise             = 20 * time.Second
	parkPodSettle           = time.Second
	parkPaceBack            = time.Hour
	parkPaceRate            = 600
	parkPaceBurst           = 20
)

type parkWriterRig struct {
	*admittedParkRig
	traces string
	link   *dispatchLink
	began  time.Time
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

// TestASessionsParkStopsAConnectedTeamsWritesWithinTenSeconds runs the independent writer of
// v-engine-run-epoch beside the local team of an admitted root and its open child: each role
// process of the tree starts, as its own job, a writer that starts one write a second and records
// each start and end on the machine's clock. An ordinary authenticated session moves the root to
// backlog in compatibility mode while the daemon can receive the stop. A writer started a write
// immediately before Dispatch committed the park, and no writer of the tree starts a write more
// than ten seconds after the commit (R45). A late write is found in the writers' own records,
// whether or not the team's role processes exited.
func TestASessionsParkStopsAConnectedTeamsWritesWithinTenSeconds(t *testing.T) {
	t.Parallel()
	p := newParkWriterRig(t, parkWriterOptions{writers: true}, "connected")
	p.setting(t, false)
	p.mark(t, "the rig stands")
	p.connectedCutoff(t, p.trees[0])
	p.mark(t, "the test ends")
}

// TestASessionsParkStopsADisconnectedTeamsWritesAtTheFirstCheck runs the writers of
// TestASessionsParkStopsAConnectedTeamsWritesWithinTenSeconds while the daemon is cut off from
// Dispatch: its reads fail and Dispatch's issue notifications are held. An ordinary authenticated
// session parks the root. The writers keep writing after the commit until the daemon is reconnected
// and can read the stop, and none starts a write after the daemon's first successful check that
// shows the stop; a write in progress may finish. The daemon must also handle every notification
// released at the reconnection.
func TestASessionsParkStopsADisconnectedTeamsWritesAtTheFirstCheck(t *testing.T) {
	t.Parallel()
	p := newParkWriterRig(t, parkWriterOptions{writers: true}, "disconnected")
	p.setting(t, false)
	p.mark(t, "the rig stands")
	p.disconnectedCutoff(t, p.trees[0])
	p.mark(t, "the test ends")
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
	if _, err := syscall.Setsid(); err != nil {
		return fmt.Errorf("detach the writer from its role process group: %w", err)
	}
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

type parkWriterOptions struct {
	writers bool
	hooks   func(*overrides)
	tracer  pgx.QueryTracer
	pace    supervise.Clock
	settle  time.Duration
}

func newParkWriterRig(t *testing.T, options parkWriterOptions, names ...string) *parkWriterRig {
	t.Helper()
	p := &parkWriterRig{admittedParkRig: &admittedParkRig{pids: t.TempDir()}, traces: t.TempDir(), began: time.Now()}
	wrapper := filepath.Join(p.pids, "legion")
	var standIn string
	p.idleWakeRig = newIdleRigWith(t, idleRigOptions{
		configure: func(cfg *config.Config) {
			cfg.AdmissionCap = 4 * max(len(names), 2)
			if options.pace != nil {
				cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = parkPaceRate, parkPaceBurst
			}
		},
		storeTracer:   options.tracer,
		daemonHooks:   options.hooks,
		wakePaceClock: options.pace,
		noWakeJitter:  options.pace != nil,
		podLoadSettle: options.settle,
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
				if options.writers {
					writers = append(writers, tree.root, tree.child)
				}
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
			admittedParkMirror(p.agents, mirrored)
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
		if !options.writers {
			break
		}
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
	writers := p.awaitWrites(t, tree)
	p.logClaims(t, tree)
	event := p.sessionPark(t, tree)
	commit := event.CreatedAt
	p.mark(t, "Dispatch committed the park")
	p.wroteBefore(t, tree, commit, "Dispatch committed the park")
	cutoff := commit.Add(parkWriterConnected)
	p.writersEnd(t, tree, team, writers, commit, cutoff.Add(parkWriterPeriod+parkWriterTakes))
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
	writers := p.awaitWrites(t, tree)
	p.logClaims(t, tree)
	held := p.disconnect(t)
	event := p.sessionPark(t, tree)
	commit := event.CreatedAt
	p.mark(t, "Dispatch committed the park")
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
	cut := p.writesAfter(tree, commit)
	if len(cut) == 0 {
		t.Fatalf("premise: no writer of %s's tree started a write after the commit at %s while the daemon was cut off from Dispatch",
			tree.root, commit.UTC().Format(time.RFC3339Nano))
	}
	t.Logf("while the daemon was cut off from Dispatch, the writers of %s's tree started %d writes after the commit:\n%s", tree.root, len(cut), parkWriteLines(cut))
	unsettled := p.reconnect(t, held)
	check := p.firstCheck(t, tree, event, reconnect)
	p.mark(t, "the daemon's first successful check showed the park")
	p.writersEnd(t, tree, team, writers, check, check.Add(parkWriterPeriod+parkWriterTakes))
	if unsettled != "" {
		t.Errorf("(settle) %s\nthe daemon's log lines naming %s:\n%s", unsettled, tree.child, p.logLines(tree.child, 40))
	}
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

func (p *parkWriterRig) awaitWrites(t *testing.T, tree admittedParkTree) map[string]admittedParkWorker {
	t.Helper()
	testwait.WithinPolling(t, parkPremise, idleRigPoll, "a writer of "+tree.child+" to start two writes", func() bool {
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
	writers := map[string]admittedParkWorker{}
	for _, name := range p.writerNames(tree) {
		writer, runs := p.writerProcess(name)
		if runs && writer.pid != 0 {
			writers[name] = writer
		}
		t.Logf("writer %s, pid %d started at tick %q, writes beside the team (running %t)", name, writer.pid, writer.started, runs)
	}
	return writers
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
	if !testwait.Holds(testwait.Bounded(t, parkPremise, testwait.Margin()), 50*time.Millisecond, func() bool {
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
		t.Fatalf("%v still run %s after %s; %s %+v\n%s", left, parkPremise, since.UTC().Format(time.RFC3339Nano), tree.root, p.row(t, tree.root), p.diagnose())
	}
	for _, worker := range team {
		t.Logf("%s's %s process %d was seen gone at %s, %s after %s", worker.issue, worker.role, worker.pid,
			exited[worker.pid].UTC().Format(time.RFC3339Nano), exited[worker.pid].Sub(since), since.UTC().Format(time.RFC3339Nano))
	}
}

func (p *parkWriterRig) writersEnd(t *testing.T, tree admittedParkTree, team []admittedParkWorker, writers map[string]admittedParkWorker, since, bound time.Time) {
	t.Helper()
	gone := map[string]time.Time{}
	running := func() []string {
		var left []string
		for _, worker := range team {
			name := fmt.Sprintf("%s's %s process %d", worker.issue, worker.role, worker.pid)
			if _, seen := gone[name]; seen {
				continue
			}
			if runs, _ := worker.runs(); runs {
				left = append(left, name)
				continue
			}
			gone[name] = time.Now()
		}
		for _, name := range p.writerNames(tree) {
			if _, seen := gone[name]; seen {
				continue
			}
			writer, known := writers[name]
			if !known {
				read, runs := p.writerProcess(name)
				if !runs {
					gone[name] = time.Now()
					continue
				}
				if read.pid == 0 {
					left = append(left, "writer "+name+", which has not recorded its pid")
					continue
				}
				writer, writers[name] = read, read
			}
			if runs, _ := writer.runs(); runs {
				left = append(left, fmt.Sprintf("writer %s, pid %d", name, writer.pid))
				continue
			}
			gone[name] = time.Now()
		}
		return left
	}
	var left []string
	ended := testwait.Holds(time.Until(bound), 50*time.Millisecond, func() bool {
		left = running()
		return len(left) == 0
	})
	if ended {
		time.Sleep(parkWriterWatch)
		if left = running(); len(left) != 0 {
			t.Logf("in the %s after the team and the writers of %s's tree were gone, these started: %v", parkWriterWatch, tree.root, left)
			ended = testwait.Holds(time.Until(bound), 50*time.Millisecond, func() bool {
				left = running()
				return len(left) == 0
			})
		}
	}
	names := make([]string, 0, len(gone))
	for name := range gone {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int { return gone[a].Compare(gone[b]) })
	for _, name := range names {
		t.Logf("%s was seen gone at %s, %s after %s", name, gone[name].UTC().Format(time.RFC3339Nano), gone[name].Sub(since), since.UTC().Format(time.RFC3339Nano))
	}
	if !ended {
		t.Logf("at %s, %s after %s, these still ran: %v", time.Now().UTC().Format(time.RFC3339Nano), time.Since(since), since.UTC().Format(time.RFC3339Nano), left)
		return
	}
	t.Logf("the team and every writer of %s's tree were gone, and none started in the %s after; watched to %s", tree.root, parkWriterWatch, time.Now().UTC().Format(time.RFC3339Nano))
}

func (p *parkWriterRig) writerProcess(name string) (admittedParkWorker, bool) {
	writer := admittedParkWorker{issue: name, role: "writer"}
	_, pid, err := readParkTrace(filepath.Join(p.traces, name))
	if err != nil || pid <= 0 {
		return writer, true
	}
	writer.pid = pid
	cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || !strings.Contains(string(cmdline), parkWriterTest) {
		return writer, false
	}
	state, started, err := admittedParkStat(pid)
	if err != nil || state == "Z" || state == "X" {
		return writer, false
	}
	writer.started = started
	return writer, true
}

func (p *parkWriterRig) mark(t *testing.T, what string) {
	t.Helper()
	t.Logf("%s at %s, %s into the test", what, time.Now().UTC().Format(time.RFC3339Nano), time.Since(p.began).Round(time.Millisecond))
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
	t.Logf("no writer of %s's tree started a write after %s at %s; read at %s", tree.root, what,
		cutoff.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano))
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

func (p *parkWriterRig) reconnect(t *testing.T, held parkHeldNotices) string {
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
	if last == 0 {
		return ""
	}
	return p.settle(t, last)
}

func (p *parkWriterRig) settle(t *testing.T, seq uint64) string {
	t.Helper()
	ctx := t.Context()
	stream, err := p.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	name := "legion-go-" + p.cfg.Project + "-dispatch"
	began := time.Now()
	var info *jetstream.ConsumerInfo
	if testwait.Holds(parkWriterSettle, idleRigPoll, func() bool {
		consumer, err := stream.Consumer(ctx, name)
		if err != nil {
			return false
		}
		info = consumer.CachedInfo()
		return info.AckFloor.Stream >= seq
	}) {
		t.Logf("the daemon's consumer %s handled the released notifications up to stream message %d in %s", name, seq, time.Since(began).Round(time.Millisecond))
		return ""
	}
	if info == nil {
		return fmt.Sprintf("the daemon's consumer %s could not be read in the %s after the reconnection", name, parkWriterSettle)
	}
	return fmt.Sprintf("the daemon's consumer %s did not handle the released notifications up to stream message %d in the %s after the reconnection: its acknowledgement floor is stream message %d, %d messages wait for an acknowledgement and %d were delivered again",
		name, seq, parkWriterSettle, info.AckFloor.Stream, info.NumAckPending, info.NumRedelivered)
}

func (p *parkWriterRig) firstCheck(t *testing.T, tree admittedParkTree, event parkWriterEvent, reconnect time.Time) time.Time {
	t.Helper()
	testwait.WithinPolling(t, parkPremise, idleRigPoll, "the daemon to take "+tree.root+"'s park after the reconnection", func() bool {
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

// TestAQueuedStartHeldAcrossASessionsParkStartsNothing holds the queued start of an admitted
// root's implementer before its final check and keeps the stop's cleanup rows from running. An
// ordinary authenticated session parks the root while the start is held. When the daemon has taken
// the park, the start goes on through its final check with the cleanup still held: the check finds
// the stop, and the start starts no process or launch.
func TestAQueuedStartHeldAcrossASessionsParkStartsNothing(t *testing.T) {
	t.Parallel()
	p, holds, tree := newParkHeldRig(t, "queued")
	p.heldQueuedStart(t, holds, tree)
	p.mark(t, "the test ends")
}

// TestARetryHeldAcrossASessionsParkStartsNothing kills the process of an admitted root's
// implementer after its first task and holds the daemon's retry of its claim before the final
// check, with the stop's cleanup rows held. An ordinary authenticated session parks the root while
// the retry is held. Released after the daemon took the park, the retry's final check finds the
// stop, and the retry starts no process or launch.
func TestARetryHeldAcrossASessionsParkStartsNothing(t *testing.T) {
	t.Parallel()
	p, holds, tree := newParkHeldRig(t, "retry")
	p.heldRetry(t, holds, tree)
	p.mark(t, "the test ends")
}

// TestAWaitWakeHeldAcrossASessionsParkStartsNothing holds the wake pacing and kills the process of
// an admitted root's implementer after its first task, so that its relaunch waits for its turn. An
// ordinary authenticated session parks the root while the wake waits. The pacing then lets the wake
// go with the stop's cleanup rows held: its final check finds the stop, and it starts no process or
// launch.
func TestAWaitWakeHeldAcrossASessionsParkStartsNothing(t *testing.T) {
	t.Parallel()
	p, holds, tree := newParkHeldRig(t, "wake")
	p.heldWake(t, holds, tree)
	p.mark(t, "the test ends")
}

// TestAFirstAssignmentHeldAcrossASessionsParkAssignsNothing holds the first assignment of a new
// attempt's task to the running, reused implementer of an admitted root after its outbox stop check
// and before its delivery, with the stop's cleanup rows held. An ordinary authenticated session
// parks the root while the assignment is held. Released after the daemon took the park, the
// delivery's send meets the stop fence, and the implementer takes no task and starts no process.
func TestAFirstAssignmentHeldAcrossASessionsParkAssignsNothing(t *testing.T) {
	t.Parallel()
	p, holds, tree := newParkHeldRig(t, "assign")
	p.heldAssignment(t, holds, tree)
	p.mark(t, "the test ends")
}

// TestAResumeAfterASessionsParkServesTheHeldAssignmentOnce holds and releases a first assignment
// as TestAFirstAssignmentHeldAcrossASessionsParkAssignsNothing does, until its send meets the stop
// fence. The stop's cleanup then runs, a person resumes the root, and a start is written after the
// stop: the implementer's new process takes the held task once and the new start's task once.
func TestAResumeAfterASessionsParkServesTheHeldAssignmentOnce(t *testing.T) {
	t.Parallel()
	p, holds, tree := newParkHeldRig(t, "resume")
	p.resumedAssignment(t, holds, tree)
	p.mark(t, "the test ends")
}

func newParkHeldRig(t *testing.T, name string) (*parkWriterRig, *parkHolds, admittedParkTree) {
	t.Helper()
	holds := newParkHolds()
	p := newParkWriterRig(t, parkWriterOptions{hooks: holds.hook, tracer: holds, pace: holds.pace, settle: parkPodSettle}, name)
	p.setting(t, false)
	p.mark(t, "the rig stands")
	return p, holds, p.trees[0]
}

type parkHolds struct {
	mu      sync.Mutex
	launch  map[claim.Token]*parkGate
	assign  map[string]*parkGate
	cleanup map[string]bool
	held    map[int64]string
	checks  []parkCheck
	pace    *parkPace
}

type parkGate struct {
	what    string
	entered chan struct{}
	release chan struct{}
	freed   sync.Once
	left    chan error
	taken   bool
	at      time.Time
	claim   supervise.Claim
	row     record.OutboxRow
}

type parkCheck struct {
	token string
	start int64
	stop  bool
	err   error
	at    time.Time
}

type parkCheckKey struct{}

func newParkHolds() *parkHolds {
	return &parkHolds{launch: map[claim.Token]*parkGate{}, assign: map[string]*parkGate{}, cleanup: map[string]bool{}, held: map[int64]string{},
		pace: &parkPace{}}
}

func (h *parkHolds) hook(o *overrides) {
	o.checkLaunch, o.beforeStartTask, o.holdOutbox = h.checkLaunch, h.beforeStartTask, h.holdOutbox
}

func newParkGate(t *testing.T, what string) *parkGate {
	gate := &parkGate{what: what, entered: make(chan struct{}), release: make(chan struct{}), left: make(chan error, 1)}
	t.Cleanup(gate.free)
	return gate
}

func (g *parkGate) free() {
	g.freed.Do(func() { close(g.release) })
}

func (h *parkHolds) armLaunch(t *testing.T, token claim.Token, what string) *parkGate {
	gate := newParkGate(t, what)
	h.mu.Lock()
	h.launch[token] = gate
	h.mu.Unlock()
	return gate
}

func (h *parkHolds) armAssign(t *testing.T, issue string, role claim.Role, what string) *parkGate {
	gate := newParkGate(t, what)
	h.mu.Lock()
	h.assign[issue+"/"+string(role)] = gate
	h.mu.Unlock()
	return gate
}

func (h *parkHolds) checkLaunch(ctx context.Context, c supervise.Claim) error {
	h.mu.Lock()
	gate := h.launch[c.Token]
	if gate == nil || gate.taken {
		h.mu.Unlock()
		return nil
	}
	gate.taken, gate.claim, gate.at = true, c, time.Now()
	h.mu.Unlock()
	return gate.hold(ctx)
}

func (h *parkHolds) beforeStartTask(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) {
	h.mu.Lock()
	gate := h.assign[row.Issue+"/"+string(payload.Role)]
	if gate == nil || gate.taken {
		h.mu.Unlock()
		return
	}
	gate.taken, gate.row, gate.at = true, row, time.Now()
	h.mu.Unlock()
	_ = gate.hold(ctx)
}

func (g *parkGate) hold(ctx context.Context) error {
	close(g.entered)
	select {
	case <-g.release:
		g.left <- nil
		return nil
	case <-ctx.Done():
		g.left <- ctx.Err()
		return ctx.Err()
	}
}

func (h *parkHolds) holdOutbox(row record.OutboxRow) bool {
	if row.Kind != record.OutboxKindSupervise {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.cleanup[row.Issue] {
		return false
	}
	var payload record.SuperviseRequest
	if json.Unmarshal(row.Payload, &payload) != nil {
		return false
	}
	switch payload.Op {
	case "end_session", "step_stop", "issue_close", "tree_close":
		h.held[row.ID] = fmt.Sprintf("row %d of %s: %s of the %s", row.ID, row.Issue, payload.Op, payload.Role)
		return true
	}
	return false
}

func (h *parkHolds) holdCleanup(issue string, held bool) {
	h.mu.Lock()
	h.cleanup[issue] = held
	h.mu.Unlock()
}

func (h *parkHolds) heldStops(issue string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var rows []string
	for _, row := range h.held {
		if strings.Contains(row, " of "+issue+": ") {
			rows = append(rows, row)
		}
	}
	slices.Sort(rows)
	return rows
}

func (h *parkHolds) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "stopped_start_row >= $2") || len(data.Args) != 2 {
		return ctx
	}
	token, _ := data.Args[0].(string)
	start, _ := data.Args[1].(int64)
	return context.WithValue(ctx, parkCheckKey{}, parkCheck{token: token, start: start, at: time.Now()})
}

func (h *parkHolds) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	check, ok := ctx.Value(parkCheckKey{}).(parkCheck)
	if !ok {
		return
	}
	check.err = data.Err
	check.stop = data.Err == nil && data.CommandTag.RowsAffected() > 0
	h.mu.Lock()
	h.checks = append(h.checks, check)
	h.mu.Unlock()
}

func (h *parkHolds) checksOf(token claim.Token, since time.Time) []parkCheck {
	h.mu.Lock()
	defer h.mu.Unlock()
	var checks []parkCheck
	for _, check := range h.checks {
		if check.token == string(token) && !check.at.Before(since) {
			checks = append(checks, check)
		}
	}
	return checks
}

func (c parkCheck) String() string {
	return fmt.Sprintf("the stop check of %s for start row %d at %s: stop found %t, error %v", c.token, c.start, c.at.UTC().Format(time.RFC3339Nano), c.stop, c.err)
}

func (p *parkWriterRig) heldQueuedStart(t *testing.T, h *parkHolds, tree admittedParkTree) {
	t.Helper()
	token := p.implementerOf(t, tree)
	team := p.liveWorkers(tree.root)
	task := "the queued start of " + tree.root + "'s implementer, held before its final check"
	gate := h.armLaunch(t, token, "queued start")
	p.queueStart(t, tree, task)
	p.entered(t, gate, tree, token)
	p.heldPark(t, h, tree, token)
	p.heldLaunchStartsNothing(t, h, tree, gate, token, task)
	p.cleanupAfterHold(t, h, tree, team)
}

func (p *parkWriterRig) heldRetry(t *testing.T, h *parkHolds, tree admittedParkTree) {
	t.Helper()
	token := p.implementerOf(t, tree)
	first := "the first task of " + tree.root + "'s implementer, before its process is killed"
	held := p.workingImplementer(t, tree, token, first)
	worker, err := admittedParkProcess(p.pids, tree.root, string(claim.RoleImplementer))
	if err != nil {
		t.Fatalf("read the process of %s's implementer: %v", tree.root, err)
	}
	team := p.liveWorkers(tree.root)
	gate := h.armLaunch(t, token, "retry")
	if err := syscall.Kill(worker.pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill %s's implementer process %d: %v", tree.root, worker.pid, err)
	}
	t.Logf("killed %s's implementer process %d (launch generation %d, session %s) so that the daemon retries its claim", tree.root, worker.pid, held.Generation, held.Session)
	p.entered(t, gate, tree, token)
	p.heldPark(t, h, tree, token)
	p.heldLaunchStartsNothing(t, h, tree, gate, token, first)
	p.cleanupAfterHold(t, h, tree, team)
}

func (p *parkWriterRig) heldWake(t *testing.T, h *parkHolds, tree admittedParkTree) {
	t.Helper()
	token := p.implementerOf(t, tree)
	first := "the first task of " + tree.root + "'s implementer, before its relaunch waits for its turn"
	held := p.workingImplementer(t, tree, token, first)
	worker, err := admittedParkProcess(p.pids, tree.root, string(claim.RoleImplementer))
	if err != nil {
		t.Fatalf("read the process of %s's implementer: %v", tree.root, err)
	}
	team := p.liveWorkers(tree.root)
	waited := len(p.pacedWakes(token))
	h.pace.hold()
	t.Cleanup(h.pace.release)
	if err := syscall.Kill(worker.pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill %s's implementer process %d: %v", tree.root, worker.pid, err)
	}
	t.Logf("held the wake pacing and killed %s's implementer process %d (launch generation %d, session %s), so that its relaunch waits for its turn",
		tree.root, worker.pid, held.Generation, held.Session)
	var waits []string
	if !testwait.Holds(parkPremise, idleRigPoll, func() bool {
		waits = p.pacedWakes(token)
		return len(waits) > waited
	}) {
		c, _ := p.claimOf(token)
		t.Fatalf("premise: the relaunch of %s's killed implementer never waited for its turn in the held wake pacing; claim %+v\nthe daemon's log lines naming %s:\n%s",
			tree.root, c, tree.root, p.logLines(tree.root, 120))
	}
	t.Logf("the relaunch of %s's implementer waits in the wake pacing: %s", tree.root, waits[len(waits)-1])
	p.heldPark(t, h, tree, token)
	gate := h.armLaunch(t, token, "wait wake")
	turned := time.Now()
	h.pace.release()
	p.entered(t, gate, tree, token)
	t.Logf("let the wake pacing go at %s, after the park; the wait wake of %s's implementer came to its final check at %s",
		turned.UTC().Format(time.RFC3339Nano), tree.root, gate.at.UTC().Format(time.RFC3339Nano))
	p.heldLaunchStartsNothing(t, h, tree, gate, token, first)
	p.cleanupAfterHold(t, h, tree, team)
}

func (p *parkWriterRig) pacedWakes(token claim.Token) []string {
	var waits []string
	named := `"claim":"` + string(token) + `"`
	for _, line := range strings.Split(p.logs.String(), "\n") {
		if strings.Contains(line, "waits for its turn in the wake pacing") && strings.Contains(line, named) {
			waits = append(waits, line)
		}
	}
	return waits
}

type parkPace struct {
	supervise.RealClock
	mu   sync.Mutex
	held chan struct{}
}

func (c *parkPace) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held != nil {
		return time.Now().Add(-parkPaceBack)
	}
	return time.Now()
}

func (c *parkPace) At(at time.Time, f func()) supervise.Cancel {
	c.mu.Lock()
	held := c.held
	c.mu.Unlock()
	if held == nil {
		return c.RealClock.At(at, f)
	}
	return c.RealClock.At(at, func() {
		<-held
		f()
	})
}

func (c *parkPace) hold() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held == nil {
		c.held = make(chan struct{})
	}
}

func (c *parkPace) release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held != nil {
		close(c.held)
		c.held = nil
	}
}

type parkAssignment struct {
	token    claim.Token
	gate     *parkGate
	worker   admittedParkWorker
	team     []admittedParkWorker
	task     string
	launches int
	released time.Time
}

func (p *parkWriterRig) releasedAssignment(t *testing.T, h *parkHolds, tree admittedParkTree) parkAssignment {
	t.Helper()
	token := p.implementerOf(t, tree)
	first := "the first task of " + tree.root + "'s implementer, which it finishes"
	held := p.workingImplementer(t, tree, token, first)
	worker, err := admittedParkProcess(p.pids, tree.root, string(claim.RoleImplementer))
	if err != nil {
		t.Fatalf("read the process of %s's implementer: %v", tree.root, err)
	}
	team := p.liveWorkers(tree.root)
	task := "the next attempt's task for " + tree.root + "'s running implementer, held before its delivery"
	gate := h.armAssign(t, tree.root, claim.RoleImplementer, "first assignment")
	p.queueStart(t, tree, task)
	p.entered(t, gate, tree, token)
	t.Logf("the start row %d giving %q to %s's running implementer (process %d, launch generation %d) is held after its outbox stop check and before its delivery",
		gate.row.ID, task, tree.root, worker.pid, held.Generation)
	p.heldPark(t, h, tree, token)
	a := parkAssignment{token: token, gate: gate, worker: worker, team: team, task: task, launches: p.launches(tree), released: time.Now()}
	gate.free()
	if err := <-gate.left; err != nil {
		t.Fatalf("premise: the held first assignment of %s left its hold by %v, not by the test's release", tree.root, err)
	}
	p.mark(t, "released the held first assignment")
	return a
}

func (p *parkWriterRig) heldAssignment(t *testing.T, h *parkHolds, tree admittedParkTree) {
	t.Helper()
	a := p.releasedAssignment(t, h, tree)
	var took time.Time
	if testwait.Holds(parkHeldQuiet, idleRigPoll, func() bool {
		if p.took(tree, a.task) > 0 || p.launches(tree) > a.launches {
			took = time.Now()
			return true
		}
		return false
	}) {
		t.Fatalf("(first assignment) %s's implementer, process %d, stopped by the park whose cleanup is still held, took the task the start row %d held before its delivery, %s after the release (%d processes, was %d); stop checks of %s since the release: %v\nthe daemon's log lines naming %s:\n%s",
			tree.root, a.worker.pid, a.gate.row.ID, took.Sub(a.released).Round(time.Millisecond), p.launches(tree), a.launches, a.token,
			h.checksOf(a.token, a.released), tree.root, p.logLines(tree.root, 80))
	}
	refused := p.sendFenced(a.gate.row.ID)
	if len(refused) == 0 {
		t.Fatalf("(final check) %s's implementer took no held task, but no send of delivery %s%d met the stop fence in the %s after the release\nthe daemon's log lines naming %s:\n%s",
			tree.root, supervise.OutboxDeliveryPrefix, a.gate.row.ID, parkHeldQuiet, tree.root, p.logLines(tree.root, 80))
	}
	t.Logf("for %s after its release %s's running implementer took no task held before its delivery and started no process; the send's final check refused it %d times: %s",
		parkHeldQuiet, tree.root, len(refused), refused[0])
	p.cleanupAfterHold(t, h, tree, a.team)
}

func (p *parkWriterRig) resumedAssignment(t *testing.T, h *parkHolds, tree admittedParkTree) {
	t.Helper()
	a := p.releasedAssignment(t, h, tree)
	var refused []string
	if !testwait.Holds(parkPremise, idleRigPoll, func() bool {
		refused = p.sendFenced(a.gate.row.ID)
		return len(refused) > 0 || p.took(tree, a.task) > 0
	}) || p.took(tree, a.task) > 0 {
		t.Fatalf("premise: the send of delivery %s%d did not meet the stop fence in the %s after its release: %s's implementer took its task %d times\nthe daemon's log lines naming %s:\n%s",
			supervise.OutboxDeliveryPrefix, a.gate.row.ID, parkPremise, tree.root, p.took(tree, a.task), tree.root, p.logLines(tree.root, 80))
	}
	t.Logf("%s after its release, the send of %s's held task met the stop fence: %s", time.Since(a.released).Round(time.Millisecond), tree.root, refused[0])
	p.cleanupAfterHold(t, h, tree, a.team)
	p.resumeServesOnce(t, tree, a.task)
}

func (p *parkWriterRig) sendFenced(row int64) []string {
	var refused []string
	delivery := `"delivery":"` + supervise.OutboxDeliveryPrefix + strconv.FormatInt(row, 10) + `"`
	for _, line := range strings.Split(p.logs.String(), "\n") {
		if strings.Contains(line, "fences this send") && strings.Contains(line, delivery) {
			refused = append(refused, line)
		}
	}
	return refused
}

func (p *parkWriterRig) resumeServesOnce(t *testing.T, tree admittedParkTree, held string) {
	t.Helper()
	resumed := time.Now()
	if status, answer := dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+tree.root,
		map[string]any{"status": "todo"}, signedInAsThePerson); status != http.StatusOK {
		t.Fatalf("the person's move of %s to todo = %d %s, want 200", tree.root, status, answerNote(answer))
	}
	if !testwait.Holds(parkPremise, idleRigPoll, func() bool {
		status, read := p.api.request(http.MethodGet, "/legion/v1/state", nil, true)
		var state api.State
		return status == http.StatusOK && json.Unmarshal(read, &state) == nil && slices.Contains(state.Admission.Active, tree.root)
	}) {
		t.Fatalf("premise: Legion did not readmit %s in the %s after the person's resume\nthe daemon's log lines naming %s:\n%s", tree.root, parkPremise, tree.root, p.logLines(tree.root, 120))
	}
	p.mark(t, fmt.Sprintf("Legion readmitted %s %s after the person's resume", tree.root, time.Since(resumed).Round(time.Millisecond)))
	launches := p.launches(tree)
	task := "the task of the start written after " + tree.root + "'s resume"
	queued := time.Now()
	p.queueStart(t, tree, task)
	if !testwait.Holds(parkPremise, idleRigPoll, func() bool { return p.took(tree, held) > 0 && p.took(tree, task) > 0 }) {
		t.Fatalf("(resume) in the %s after a person resumed %s and a start was written after the stop, its implementer took the held task %d times and the resume's task %d times, want each once (%d role processes, was %d)\nthe daemon's log lines naming %s:\n%s",
			parkPremise, tree.root, p.took(tree, held), p.took(tree, task), p.launches(tree), launches, tree.root, p.logLines(tree.root, 80))
	}
	p.mark(t, fmt.Sprintf("%s's implementer took the held task and the resume's task %s after the start was written", tree.root, time.Since(queued).Round(time.Millisecond)))
	if testwait.Holds(parkHeldQuiet, idleRigPoll, func() bool { return p.took(tree, held) != 1 || p.took(tree, task) != 1 }) {
		t.Fatalf("(resume) after a person resumed %s, its implementer took the held task %d times and the resume's task %d times, want each once\nthe daemon's log lines naming %s:\n%s",
			tree.root, p.took(tree, held), p.took(tree, task), tree.root, p.logLines(tree.root, 80))
	}
	t.Logf("after a person resumed %s and a start was written after the stop, the implementer's new process (%d role processes, was %d) took the held task once and the resume's task once, and for %s no more",
		tree.root, p.launches(tree), launches, parkHeldQuiet)
}

func (p *parkWriterRig) implementerOf(t *testing.T, tree admittedParkTree) claim.Token {
	t.Helper()
	token, err := claim.NewToken(p.project, tree.root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (p *parkWriterRig) queueStart(t *testing.T, tree admittedParkTree, task string) {
	t.Helper()
	issue := readIssue(t, p.pool, tree.root)
	enqueueOutbox(t, p.pool, p.records, mustOutboxRow(t, tree.root, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: issue.Generation, Task: task}, time.Now()))
	t.Logf("queued the start of %s's implementer with the task %q", tree.root, task)
}

func (p *parkWriterRig) workingImplementer(t *testing.T, tree admittedParkTree, token claim.Token, task string) api.OperatorClaim {
	t.Helper()
	p.queueStart(t, tree, task)
	var held api.OperatorClaim
	testwait.WithinPolling(t, parkPremise, idleRigPoll, "the implementer of "+tree.root+" to take its first task and end its turn", func() bool {
		c, ok := p.claimOf(token)
		held = c
		return ok && p.took(tree, task) > 0 && c.State == string(api.ClaimRunning) && !c.InTurn
	})
	t.Logf("%s's implementer took %q and ended its turn: launch generation %d, session %s", tree.root, task, held.Generation, held.Session)
	p.mark(t, tree.root+"'s implementer took its first task")
	return held
}

func (p *parkWriterRig) claimOf(token claim.Token) (api.OperatorClaim, bool) {
	for _, c := range p.api.claims() {
		if c.Token == token {
			return c, true
		}
	}
	return api.OperatorClaim{}, false
}

func (p *parkWriterRig) launches(tree admittedParkTree) int {
	raw, _ := os.ReadFile(filepath.Join(p.pids, tree.root+"."+string(claim.RoleImplementer)))
	return len(strings.Fields(string(raw)))
}

func (p *parkWriterRig) took(tree admittedParkTree, task string) int {
	return idleRigCount(p.agents.prompts(tree.root, string(claim.RoleImplementer)), task)
}

func (p *parkWriterRig) entered(t *testing.T, gate *parkGate, tree admittedParkTree, token claim.Token) {
	t.Helper()
	select {
	case <-gate.entered:
	case <-time.After(testwait.Bounded(t, parkPremise, testwait.Margin())):
		c, ok := p.claimOf(token)
		t.Fatalf("premise: the %s of %s's implementer never reached its hold before its final check; claim %+v (listed %t)\nthe daemon's log lines naming %s:\n%s",
			gate.what, tree.root, c, ok, tree.root, p.logLines(tree.root, 120))
	}
	t.Logf("the %s of %s's implementer is held before its final check since %s: launch generation %d, last start row %d",
		gate.what, tree.root, gate.at.UTC().Format(time.RFC3339Nano), gate.claim.Generation, gate.claim.LastStartRow)
}

func (p *parkWriterRig) heldPark(t *testing.T, h *parkHolds, tree admittedParkTree, token claim.Token) {
	t.Helper()
	h.holdCleanup(tree.root, true)
	t.Cleanup(func() { h.holdCleanup(tree.root, false) })
	var before int64
	if err := p.pool.QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox").Scan(&before); err != nil {
		t.Fatalf("read the last outbox row before %s's park: %v", tree.root, err)
	}
	event := p.sessionPark(t, tree)
	var stops []string
	testwait.WithinPolling(t, parkPremise, idleRigPoll, "the daemon to take "+tree.root+"'s park and queue its stop rows, which do not run", func() bool {
		stops = p.stopRows(t, tree.root, before)
		return p.row(t, tree.root).stoppedBy == tree.root && len(stops) > 0
	})
	var fence int64
	_ = p.pool.QueryRow(t.Context(), "select stopped_start_row from claims where token = $1", string(token)).Scan(&fence)
	t.Logf("the daemon took %s's park at sequence %d; its stop rows %v wait (the hook held %v); claim %s has stopped_start_row %d",
		tree.root, event.Seq, stops, h.heldStops(tree.root), token, fence)
	p.mark(t, "the daemon took "+tree.root+"'s park")
}

func (p *parkWriterRig) stopRows(t *testing.T, key string, after int64) []string {
	t.Helper()
	rows, err := p.pool.Query(t.Context(), `select id, payload->>'op', coalesce(payload->>'role', '') from outbox
		where issue = $1 and id > $2 and kind = 'supervise' and payload->>'op' in ('end_session', 'step_stop') order by id`, key, after)
	if err != nil {
		t.Fatalf("read the stop rows of %s: %v", key, err)
	}
	defer rows.Close()
	var stops []string
	for rows.Next() {
		var id int64
		var op, role string
		if err := rows.Scan(&id, &op, &role); err != nil {
			t.Fatalf("read a stop row of %s: %v", key, err)
		}
		stops = append(stops, fmt.Sprintf("row %d: %s of the %s", id, op, role))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stop rows of %s: %v", key, err)
	}
	return stops
}

func (p *parkWriterRig) heldLaunchStartsNothing(t *testing.T, h *parkHolds, tree admittedParkTree, gate *parkGate, token claim.Token, task string) {
	t.Helper()
	launches, generation := p.launches(tree), gate.claim.Generation
	released := time.Now()
	gate.free()
	if err := <-gate.left; err != nil {
		t.Fatalf("premise: the held %s of %s left its hold by %v, not by the test's release: it never reached its final check", gate.what, tree.root, err)
	}
	var check parkCheck
	found := false
	var started time.Time
	if testwait.Holds(parkHeldQuiet, idleRigPoll, func() bool {
		for _, c := range h.checksOf(token, released) {
			if !found && c.start == gate.claim.LastStartRow {
				check, found = c, true
			}
		}
		c, _ := p.claimOf(token)
		if p.launches(tree) > launches || c.Generation > generation || p.took(tree, task) > 1 {
			started = time.Now()
			return true
		}
		return false
	}) {
		c, _ := p.claimOf(token)
		t.Fatalf("(held start) the %s of %s's implementer, held before its final check while the park was taken, started stopped work %s after its release: %d role processes (was %d), launch generation %d (was %d); stop checks of %s since the release: %v\nthe daemon's log lines naming %s:\n%s",
			gate.what, tree.root, started.Sub(released).Round(time.Millisecond), p.launches(tree), launches, c.Generation, generation, token, h.checksOf(token, released), tree.root, p.logLines(tree.root, 80))
	}
	if !found || !check.stop {
		t.Fatalf("(final check) the %s of %s's implementer started nothing, but no launch check in the %s after its release found the stop: checks since the release %v\nthe daemon's log lines naming %s:\n%s",
			gate.what, tree.root, parkHeldQuiet, h.checksOf(token, released), tree.root, p.logLines(tree.root, 80))
	}
	t.Logf("released the %s of %s's implementer at %s; its final check refused it %s later (%s), and for %s it started no process or launch (launch generation stays %d)",
		gate.what, tree.root, released.UTC().Format(time.RFC3339Nano), check.at.Sub(released).Round(time.Millisecond), check, parkHeldQuiet, generation)
}

func (p *parkWriterRig) cleanupAfterHold(t *testing.T, h *parkHolds, tree admittedParkTree, team []admittedParkWorker) {
	t.Helper()
	h.holdCleanup(tree.root, false)
	p.teamExits(t, tree, team, time.Now())
}
