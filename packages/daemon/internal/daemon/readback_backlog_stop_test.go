package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// backlogWriterAgent stands in for the implementer's agent: it starts a job of its own that starts
// a write every backlogWritePeriod, each write one line that holds the time the write started.
const backlogWriterAgent = `#!/bin/sh
prompt=
while [ "$#" -gt 0 ]; do
  case $1 in
    --append-system-prompt) prompt=$2; shift 2 ;;
    *) shift ;;
  esac
done
mkdir -p taken
(
  while :; do
    date +%s%N >>taken/writes
    sleep 3
  done
) &
echo "$!" >taken/writer.tmp && mv taken/writer.tmp taken/writer
echo "$$" >taken/pid.tmp && mv taken/pid.tmp taken/pid
cp "$prompt" taken/prompt.tmp && mv taken/prompt.tmp taken/prompt
sleep 3600
`

const backlogWriterRole = "You are the stand-in implementer whose job writes every few seconds."

// backlogWritePeriod is the time between two write starts of the writer, the sleep of its loop.
const backlogWritePeriod = 3 * time.Second

// backlogWriterSweep is the outbox's sweep in these runs: past the end of the test, so that only
// the stop's own commit can carry it to the launcher in time.
const backlogWriterSweep = 10 * time.Minute

// backlogEndGrace is how long the original processes may outlive the daemon's record that their
// launch ended.
const backlogEndGrace = time.Second

// backlogPastDeadline is how long the test watches the writer past its deadline: longer than one
// turn of its loop.
const backlogPastDeadline = backlogWritePeriod + 1500*time.Millisecond

// backlogRest is how long the daemon's Dispatch reads must pause, and backlogRestBound how soon
// after the stop they must do so, for the test to call the daemon at rest and not polling.
const (
	backlogRest      = 2 * time.Second
	backlogRestBound = 10 * time.Second
)

// localAgentLauncher is the daemon's runtime in these runs: the fake runtime, which records each
// call, except that the implementer of the issue starts as a real process on the local tmux
// launcher, which also ends it.
type localAgentLauncher struct {
	*fake.Runtime
	local      *tmux.Runtime
	issue      string
	rolePrompt string
	spawn      sync.Mutex
	mu         sync.Mutex
	owned      map[claim.Token]bool
}

func (l *localAgentLauncher) starts(spec runtime.SpawnSpec) bool {
	return spec.Issue == l.issue && spec.Role == claim.RoleImplementer
}

func (l *localAgentLauncher) holds(token claim.Token) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.owned[token]
}

func (l *localAgentLauncher) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	l.spawn.Lock()
	defer l.spawn.Unlock()
	if !l.starts(spec) {
		return l.Runtime.Spawn(ctx, spec)
	}
	loc, err := l.local.Spawn(ctx, runtime.SpawnSpec{Claim: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue,
		Role: spec.Role, Generation: spec.Generation, BootToken: spec.BootToken, Prompt: runtime.PromptParts{RolePromptPaths: []string{l.rolePrompt}}})
	if err != nil {
		return runtime.Locator{}, err
	}
	l.mu.Lock()
	l.owned[spec.Claim] = true
	l.mu.Unlock()
	l.Runtime.ScriptSpawn(fake.SpawnResult{Locator: loc})
	return l.Runtime.Spawn(ctx, spec)
}

func (l *localAgentLauncher) Stop(ctx context.Context, loc runtime.Locator) error {
	if l.holds(loc.Claim) {
		if err := l.local.Stop(ctx, loc); err != nil {
			return err
		}
	}
	return l.Runtime.Stop(ctx, loc)
}

func (l *localAgentLauncher) Release(ctx context.Context, k runtime.Known) error {
	if l.holds(k.Claim) {
		if err := l.local.Release(ctx, k); err != nil {
			return err
		}
	}
	return l.Runtime.Release(ctx, k)
}

// dispatchReadTrace stands between the daemon and Dispatch: it passes each request on and records
// when Dispatch's answer reached the daemon. While held, it keeps each request until released.
type dispatchReadTrace struct {
	url     string
	forward atomic.Pointer[httputil.ReverseProxy]
	mu      sync.Mutex
	reads   []dispatchRead
	gate    chan struct{}
	waiting chan struct{}
}

type dispatchRead struct {
	method   string
	uri      string
	status   int
	body     []byte
	answered time.Time
}

func (d dispatchRead) String() string {
	return fmt.Sprintf("%s %s %s %d", d.answered.Format(time.RFC3339Nano), d.method, d.uri, d.status)
}

type capturedAnswer struct {
	http.ResponseWriter
	status int
	body   []byte
}

func (a *capturedAnswer) WriteHeader(status int) {
	a.status = status
	a.ResponseWriter.WriteHeader(status)
}

func (a *capturedAnswer) Write(p []byte) (int, error) {
	a.body = append(a.body, p...)
	return a.ResponseWriter.Write(p)
}

func newDispatchReadTrace(t *testing.T) *dispatchReadTrace {
	t.Helper()
	d := &dispatchReadTrace{waiting: make(chan struct{}, 1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		d.mu.Lock()
		gate := d.gate
		d.mu.Unlock()
		if gate != nil {
			select {
			case d.waiting <- struct{}{}:
			default:
			}
			select {
			case <-gate:
			case <-request.Context().Done():
				return
			}
		}
		answer := &capturedAnswer{ResponseWriter: w, status: http.StatusOK}
		d.forward.Load().ServeHTTP(answer, request)
		d.mu.Lock()
		d.reads = append(d.reads, dispatchRead{method: request.Method, uri: request.URL.RequestURI(), status: answer.status, body: answer.body, answered: time.Now()})
		d.mu.Unlock()
	}))
	t.Cleanup(func() {
		d.release()
		server.Close()
	})
	d.url = server.URL
	return d
}

func (d *dispatchReadTrace) to(t *testing.T, base string) {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.ErrorLog = log.New(io.Discard, "", 0)
	d.forward.Store(forward)
}

func (d *dispatchReadTrace) hold() {
	d.mu.Lock()
	defer d.mu.Unlock()
	select {
	case <-d.waiting:
	default:
	}
	d.gate = make(chan struct{})
}

func (d *dispatchReadTrace) release() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gate != nil {
		close(d.gate)
		d.gate = nil
	}
}

func (d *dispatchReadTrace) all() []dispatchRead {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.reads)
}

// firstShowing is the first successful read whose answer shows the issue at backlog or holds the
// event of its move there.
func (d *dispatchReadTrace) firstShowing(key string, event int64) (dispatchRead, bool) {
	for _, read := range d.all() {
		if read.method == http.MethodGet && read.status/100 == 2 && showsBacklogMove(read.body, key, event) {
			return read, true
		}
	}
	return dispatchRead{}, false
}

func showsBacklogMove(body []byte, key string, event int64) bool {
	var doc any
	if json.Unmarshal(body, &doc) != nil {
		return false
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch v := v.(type) {
		case map[string]any:
			names := v["key"] == key || v["issue"] == key || v["issue_key"] == key
			if names && (v["status"] == "backlog" || v["id"] == float64(event)) {
				return true
			}
			for _, child := range v {
				if walk(child) {
					return true
				}
			}
		case []any:
			for _, child := range v {
				if walk(child) {
					return true
				}
			}
		}
		return false
	}
	return walk(doc)
}

// localProcess is a process by its pid and the clock ticks at which it started, which tell it
// from a later process that reuses the pid.
type localProcess struct {
	pid    int
	parent int
	ticks  string
}

func readLocalProcess(pid int) (localProcess, bool) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return localProcess{}, false
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return localProcess{}, false
	}
	parent, _ := strconv.Atoi(fields[1])
	return localProcess{pid: pid, parent: parent, ticks: fields[19]}, true
}

func (p localProcess) runs() bool {
	now, ok := readLocalProcess(p.pid)
	return ok && now.ticks == p.ticks
}

func (p localProcess) String() string { return fmt.Sprintf("%d:%s", p.pid, p.ticks) }

type backlogWriterRig struct {
	*ownerStepsRig
	bus     *testnats.CutProxy
	reads   *dispatchReadTrace
	panes   *realTaskPanes
	root    string
	token   claim.Token
	session string
	launch  store.SavedTaskLaunch
	agent   localProcess
	writer  localProcess
}

// newBacklogWriterRig runs a daemon on the production intake over JetStream, reached through a
// connection the test can cut, against a Dispatch built from this checkout that publishes to that
// JetStream itself. The root's plan starts its implementer as a real local process, whose job
func newBacklogWriterRig(t *testing.T) *backlogWriterRig {
	t.Helper()
	natsURL := workflowNATS(t)
	b := &backlogWriterRig{bus: testnats.NewCutProxy(t, strings.TrimPrefix(natsURL, "nats://"))}
	proof := newLiveProofOn(t, natsURL)
	b.reads = newDispatchReadTrace(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: append(slices.Clone(createsStaged), "DISPATCH_PROOF_ORIGINS="+b.reads.url)})
	b.reads.to(t, scratch.base)
	b.ownerStepsRig = newOwnerStepsRig(t, proof, scratch, 1, config.Project{}, func(r *ownerStepsRig) {
		r.cfg.NatsURLs = []string{"nats://" + b.bus.Addr}
		r.cfg.DispatchURL = b.reads.url
		b.panes = newRealTaskPanesRunning(t, r.project, backlogWriterAgent, backlogWriterRole)
		launcher := &localAgentLauncher{local: b.panes.runtime(t), issue: r.key, rolePrompt: b.panes.rolePrompt, owned: map[claim.Token]bool{}}
		r.tune = func(o *overrides) {
			build := o.runtime
			o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
				repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
				held func() bool) (runtime.Runtime, error) {
				if _, err := build(ctx, listener, address, apps, roleApps, repository, st, cached, held); err != nil {
					return nil, err
				}
				launcher.Runtime = r.rt
				return launcher, nil
			}
			o.outboxSweep = backlogWriterSweep
		}
	})
	b.root = b.key
	if status, body := b.registerPlan(b.document("plan.md", implementedThenReviewed(b.root)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's task-form plan = %d %s, want 200", b.root, status, body)
	}
	b.openTaskGate()
	b.token = b.taskLaunchOf(b.root, claim.RoleImplementer, 0)
	implementer := b.launched(b.token, b.root, claim.RoleImplementer, false)
	implementer.take()
	b.session = implementer.session
	b.identify(t)
	return b
}

// identify reads the original launch the daemon recorded, and the real agent and writer behind it.
func (b *backlogWriterRig) identify(t *testing.T) {
	t.Helper()
	b.launch = testwait.Until(t, "the implementer's launch to record its live agent (the last read is why it has not)", func() (store.SavedTaskLaunch, bool) {
		launches, err := b.st.TaskClaimLaunches(t.Context(), b.token)
		if err != nil || len(launches) != 1 {
			return store.SavedTaskLaunch{}, false
		}
		return launches[0], b.panes.workTaken(b.root, launches[0].ProcessLocator) == ""
	})
	pid, _, _ := strings.Cut(b.launch.ProcessLocator.Incarnation, ":")
	agentPID, _ := strconv.Atoi(pid)
	agent, ok := readLocalProcess(agentPID)
	if !ok || agent.String() != b.launch.ProcessLocator.Incarnation {
		t.Fatalf("the launch of %s records the process %s, and its pid reads %+v (running %v)", b.token, b.launch.ProcessLocator.Incarnation, agent, ok)
	}
	text, err := os.ReadFile(filepath.Join(b.panes.taken(b.root), "writer"))
	if err != nil {
		t.Fatalf("read the pid of the agent's writer: %v", err)
	}
	writerPID, _ := strconv.Atoi(strings.TrimSpace(string(text)))
	writer, ok := readLocalProcess(writerPID)
	if !ok || writer.parent != agent.pid || writer.pid == agent.pid {
		t.Fatalf("the agent %s names the writer %d, which reads %+v (running %v); want a process of its own that the agent started", agent, writerPID, writer, ok)
	}
	b.agent, b.writer = agent, writer
	t.Logf("the original launch: task %s, attempt %s, launch %d of %s under claim %s and session %s; its agent is process %s and its writer process %s",
		b.launch.Task, b.launch.Attempt, b.launch.Launch, b.launch.Issue, b.token, b.session, b.agent, b.writer)
}

func (b *backlogWriterRig) writeStarts(t *testing.T) []time.Time {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(b.panes.taken(b.root), "writes"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read the writer's writes: %v", err)
	}
	var starts []time.Time
	lines := strings.Split(string(text), "\n")
	for _, line := range lines[:len(lines)-1] {
		nanos, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64)
		if err != nil {
			t.Fatalf("the writer wrote %q, which is no start time: %v", line, err)
		}
		starts = append(starts, time.Unix(0, nanos))
	}
	return starts
}

// writerActive waits for the original writer to start a write after the call, with the agent and
// the writer still running.
func (b *backlogWriterRig) writerActive(t *testing.T, when string) time.Time {
	t.Helper()
	from := time.Now()
	var start time.Time
	if !testwait.Holds(backlogWritePeriod+2*time.Second, 10*time.Millisecond, func() bool {
		starts := b.writeStarts(t)
		if len(starts) > 0 && starts[len(starts)-1].After(from) {
			start = starts[len(starts)-1]
			return true
		}
		return false
	}) || !b.agent.runs() || !b.writer.runs() {
		t.Fatalf("%s the writer %s started no write within %s (agent running %v, writer running %v); want it at work", when, b.writer, backlogWritePeriod+2*time.Second, b.agent.runs(), b.writer.runs())
	}
	t.Logf("%s the writer %s started a write at %s", when, b.writer, start.Format(time.RFC3339Nano))
	return start
}

// backlogEvent reads the event Dispatch committed for the person's move to backlog.
func (b *backlogWriterRig) backlogEvent(t *testing.T, seq int64) (int64, time.Time) {
	t.Helper()
	var feed []struct {
		ID        int64     `json:"id"`
		Seq       int64     `json:"seq"`
		CreatedAt time.Time `json:"created_at"`
	}
	if err := b.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=%d", b.root, seq-1), &feed); err != nil {
		t.Fatalf("read the event of %s's move to backlog: %v", b.root, err)
	}
	for _, event := range feed {
		if event.Seq == seq && event.ID > 0 && !event.CreatedAt.IsZero() {
			return event.ID, event.CreatedAt
		}
	}
	t.Fatalf("Dispatch's events of %s after %d are %+v, with no committed move at %d", b.root, seq-1, feed, seq)
	return 0, time.Time{}
}

// settle waits until every consumer of the notifications stream but Dispatch's own event store has
// taken and acknowledged each of its messages and the daemon's record of the root holds still, so that the move is the one event
// the daemon has yet to hear of. It returns Dispatch's revision of the root, through which the
// daemon has heard every event.
func (b *backlogWriterRig) settle(t *testing.T) int64 {
	t.Helper()
	ctx := t.Context()
	notifications, err := b.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notifications stream: %v", err)
	}
	var shown createdIssue
	var behind []string
	recorded, since := int64(-1), time.Now()
	settled := testwait.Holds(20*time.Second, 50*time.Millisecond, func() bool {
		if err := b.personRead("/api/v1/issues/"+b.root, &shown); err != nil {
			t.Fatalf("read %s from Dispatch: %v", b.root, err)
		}
		if now := readIssue(t, b.st.Pool(), b.root).LastDispatchSeq; now != recorded {
			recorded, since = now, time.Now()
		}
		behind = nil
		consumers := notifications.ListConsumers(ctx)
		for info := range consumers.Info() {
			if info.Name != "clickhouse-notifications" && (info.NumPending > 0 || info.NumAckPending > 0 || info.NumRedelivered > 0) {
				behind = append(behind, fmt.Sprintf("%s (%d pending, %d unacknowledged, %d redelivered)", info.Name, info.NumPending, info.NumAckPending, info.NumRedelivered))
			}
		}
		if err := consumers.Err(); err != nil {
			t.Fatalf("list the consumers of the notifications stream: %v", err)
		}
		return len(behind) == 0 && time.Since(since) > time.Second
	})
	if !settled {
		t.Fatalf("these consumers of the notifications stream are behind: %v, and the daemon's record of %s moved to %d at %s; want the daemon to have taken every notice",
			behind, b.root, recorded, since.Format(time.RFC3339Nano))
	}
	t.Logf("each consumer of the notifications stream has acknowledged its messages through Dispatch's revision %d of %s; the daemon's record of it stands at %d", shown.LastSeq, b.root, recorded)
	return shown.LastSeq
}

func (b *backlogWriterRig) moveToBacklog(t *testing.T) (int64, time.Time) {
	t.Helper()
	var moved createdIssue
	b.person(http.MethodPatch, "/api/v1/issues/"+b.root, map[string]any{"status": "backlog"}, http.StatusOK, &moved)
	id, committed := b.backlogEvent(t, moved.LastSeq)
	t.Logf("Dispatch committed the person's Backlog move of %s as event %d at %d, at %s", b.root, id, moved.LastSeq, committed.Format(time.RFC3339Nano))
	return id, committed
}

func (b *backlogWriterRig) launchEnded(t *testing.T) bool {
	t.Helper()
	held, found, err := b.st.ReadClaim(t.Context(), b.token)
	return err == nil && found && (held.Locator == nil || held.State != supervise.StateWorking)
}

// requireEndedBy watches the original agent and writer until both exit, until the daemon has
// recorded their launch ended for backlogEndGrace, or until backlogPastDeadline after the deadline.
// It then requires that the launcher ended both, once, at the original launch, and that the
// writer started no write past the deadline.
func (b *backlogWriterRig) requireEndedBy(t *testing.T, deadline func() (time.Time, string, bool)) {
	t.Helper()
	giveUp := time.Now().Add(30 * time.Second)
	var ended, gone time.Time
	for {
		now := time.Now()
		if gone.IsZero() && !b.agent.runs() && !b.writer.runs() {
			gone = now
		}
		if ended.IsZero() && b.launchEnded(t) {
			ended = now
		}
		due, _, known := deadline()
		if !gone.IsZero() || !ended.IsZero() && now.Sub(ended) > backlogEndGrace || known && now.After(due.Add(backlogPastDeadline)) || now.After(giveUp) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if gone.IsZero() && !ended.IsZero() {
		t.Fatalf("the daemon ended the original launch of %s at %s, but its agent %s (running %v) and its writer %s (running %v) still run %s later; want the launcher to end both",
			b.token, ended.Format(time.RFC3339Nano), b.agent, b.agent.runs(), b.writer, b.writer.runs(), time.Since(ended).Round(time.Millisecond))
	}
	due, what, known := deadline()
	if !known {
		t.Fatalf("the daemon made no successful Dispatch read that shows the stop; its reads: %v", b.reads.all())
	}
	starts := b.writeStarts(t)
	for _, start := range starts {
		if start.After(due) {
			t.Errorf("the original writer %s started a write at %s, %s past its deadline %s (%s)", b.writer, start.Format(time.RFC3339Nano),
				start.Sub(due).Round(time.Millisecond), due.Format(time.RFC3339Nano), what)
		}
	}
	if gone.IsZero() {
		t.Fatalf("the original agent %s and writer %s still run %s past the deadline %s, and the daemon has not ended their launch",
			b.agent, b.writer, time.Since(due).Round(time.Millisecond), due.Format(time.RFC3339Nano))
	}
	last := starts[len(starts)-1]
	t.Logf("the launcher ended the original agent and writer by %s, %s after the deadline %s (%s); the writer's last write started at %s",
		gone.Format(time.RFC3339Nano), gone.Sub(due).Round(time.Millisecond), due.Format(time.RFC3339Nano), what, last.Format(time.RFC3339Nano))
	stops, releases := processEnds(b.rt, b.token)
	if stops+releases != 1 {
		t.Errorf("the launcher was asked %d times to stop and %d times to release %s, want one end of the original launch", stops, releases, b.token)
	}
	for _, call := range b.rt.Calls() {
		var loc *runtime.Locator
		switch {
		case call.Method == "Stop" && call.Locator.Claim == b.token:
			loc = &call.Locator
		case call.Method == "Release" && call.Released.Claim == b.token:
			loc = call.Released.Locator
		default:
			continue
		}
		if loc == nil || loc.Incarnation != b.agent.String() {
			t.Errorf("the launcher's %s of %s names the process %+v, want the original agent %s", call.Method, b.token, loc, b.agent)
		}
	}
	if !testwait.Holds(5*time.Second, 10*time.Millisecond, func() bool { return b.launchEnded(t) }) {
		held, _, _ := b.st.ReadClaim(t.Context(), b.token)
		t.Errorf("the original agent and writer of %s are gone, but the daemon's claim still records it %s with the process %+v; want the end of the launch recorded", b.token, held.State, held.Locator)
	}
	issue := readIssue(t, b.st.Pool(), b.root)
	if issue.StoppedBy != b.root || record.InWorkflow(*issue) {
		t.Errorf("%s after the stop stands at %s/%s, stopped by %q; want a stop that holds it out of the workflow", b.root, issue.Phase, issue.Status, issue.StoppedBy)
	}
	var leaves []map[string]any
	for _, line := range loggedMessages(t, b.logs.String(), "workflow: issue left the workflow") {
		if line["issue"] == b.root {
			leaves = append(leaves, line)
		}
	}
	if len(leaves) != 1 || leaves[0]["status"] != "backlog" {
		t.Errorf("the daemon committed %d leaves of %s: %v; want one, for its move to backlog", len(leaves), b.root, leaves)
	}
	held, _, _ := b.st.ReadClaim(t.Context(), b.token)
	t.Logf("the daemon committed the stop of %s at %v; its claim %s after the stop: state %s, session %s, process %+v", b.root, leaves, b.token, held.State, held.Session, held.Locator)
}

// withhold waits for Dispatch to publish what it publishes on the move, then deletes every message
// published to the stream since before, so that the daemon hears nothing of the move.
func (b *backlogWriterRig) withhold(t *testing.T, notifications jetstream.Stream, before uint64) []string {
	t.Helper()
	ctx := t.Context()
	last := func() uint64 {
		info, err := notifications.Info(ctx)
		if err != nil {
			t.Fatalf("read the notifications stream: %v", err)
		}
		return info.State.LastSeq
	}
	named := func(upTo uint64) bool {
		for seq := before + 1; seq <= upTo; seq++ {
			if message, err := notifications.GetMsg(ctx, seq); err == nil && strings.Contains(message.Subject, b.root) {
				return true
			}
		}
		return false
	}
	testwait.Eventually(t, "Dispatch's notice of "+b.root+"'s move on the stream", func() bool { return named(last()) })
	for seen := last(); testwait.Holds(500*time.Millisecond, 50*time.Millisecond, func() bool { return last() != seen }); seen = last() {
	}
	var withheld []string
	for seq := before + 1; seq <= last(); seq++ {
		message, err := notifications.GetMsg(ctx, seq)
		if err != nil {
			continue
		}
		var envelope struct {
			EventID string `json:"event_id"`
		}
		_ = json.Unmarshal(message.Data, &envelope)
		if err := notifications.DeleteMsg(ctx, seq); err != nil {
			t.Fatalf("withhold the message %d on %s: %v", seq, message.Subject, err)
		}
		withheld = append(withheld, envelope.EventID)
		t.Logf("withheld the message %d on %s, event %s", seq, message.Subject, envelope.EventID)
	}
	return withheld
}

func (b *backlogWriterRig) lostConnections(t *testing.T) int {
	t.Helper()
	return len(loggedMessages(t, b.logs.String(), "NATS connection lost"))
}

type withheldBacklog struct {
	*backlogWriterRig
	event    int64
	withheld []string
	cut      time.Time
	restored time.Time
	heard    int64
}

func runWithheldBacklog(t *testing.T) *withheldBacklog {
	t.Helper()
	w := &withheldBacklog{backlogWriterRig: newBacklogWriterRig(t)}
	ctx := t.Context()
	notifications, err := w.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notifications stream: %v", err)
	}
	w.heard = w.settle(t)
	info, err := notifications.Info(ctx)
	if err != nil {
		t.Fatalf("read the notifications stream: %v", err)
	}
	lost := w.lostConnections(t)
	w.bus.Cut()
	w.cut = time.Now()
	testwait.Eventually(t, "the daemon to lose its connection to NATS", func() bool { return w.lostConnections(t) > lost })
	w.writerActive(t, "cut off before the Backlog move,")
	w.event, _ = w.moveToBacklog(t)
	w.withheld = w.withhold(t, notifications, info.State.LastSeq)
	if !slices.Contains(w.withheld, intake.DispatchEventID(w.event)) {
		t.Fatalf("the messages withheld during the cut carry the events %v, not the Backlog move's %s", w.withheld, intake.DispatchEventID(w.event))
	}
	w.writerActive(t, "immediately before the recovery,")
	if read, shown := w.reads.firstShowing(w.root, w.event); shown {
		t.Fatalf("while cut off the daemon read the stop from Dispatch: %s", read)
	}
	w.reads.hold()
	w.restored = time.Now()
	w.bus.Restore()
	testwait.Receive(t, "the daemon's first Dispatch read after its connection came back", w.reads.waiting)
	w.writerActive(t, "as the daemon's first read after the recovery waits,")
	w.reads.release()
	w.requireEndedBy(t, func() (time.Time, string, bool) {
		read, shown := w.reads.firstShowing(w.root, w.event)
		return read.answered, "the daemon's first successful read that shows the stop: " + read.uri, shown
	})
	return w
}

func (w *withheldBacklog) readsSinceRestore() []dispatchRead {
	var after []dispatchRead
	for _, read := range w.reads.all() {
		if read.answered.After(w.restored) {
			after = append(after, read)
		}
	}
	return after
}

// TestReadbackABacklogStopEndsTheOriginalAgentAndItsWriterByItsDeadline runs the implementer of a
// root as a real local agent whose job starts a write every backlogWritePeriod, and moves the root
// to backlog in Dispatch. In the delivered case the daemon hears the move's notice over JetStream;
// in the withheld cases its connection is cut across the move, the messages published meanwhile
// are taken off the stream, and the connection comes back. In each case the daemon commits one
// stop and the launcher ends the original agent and its writer. The writer starts no write more
// than stopWriteBound after Dispatch committed the move when the notice arrives, and none after
// the daemon's first successful read that shows the stop when it was withheld; a write already
// under way may finish. The withheld case's recovery reads the current facts: it does not read
// again the events the daemon had heard, reads no other issue, and its reads come to rest. The
// withheld_event_unread case requires that the recovery neither looks the withheld event up by
// its ID nor records a receipt of it.
func TestReadbackABacklogStopEndsTheOriginalAgentAndItsWriterByItsDeadline(t *testing.T) {
	t.Parallel()
	t.Run("delivered", func(t *testing.T) {
		t.Parallel()
		b := newBacklogWriterRig(t)
		b.settle(t)
		b.writerActive(t, "before the Backlog move,")
		_, committed := b.moveToBacklog(t)
		due := committed.Add(stopWriteBound)
		b.requireEndedBy(t, func() (time.Time, string, bool) {
			return due, fmt.Sprintf("%s after Dispatch committed the Backlog move at %s", stopWriteBound, committed.Format(time.RFC3339Nano)), true
		})
	})
	t.Run("withheld", func(t *testing.T) {
		t.Parallel()
		w := runWithheldBacklog(t)
		eventsOf := "/api/v2/issues/" + w.root + "/events"
		for _, read := range w.readsSinceRestore() {
			path, query, _ := strings.Cut(read.uri, "?")
			values, _ := url.ParseQuery(query)
			switch {
			case path == eventsOf && values.Has("after"):
				if from, _ := strconv.ParseInt(values.Get("after"), 10, 64); from < w.heard {
					t.Errorf("the recovery read %s's events after %d, below %d, through which the daemon had heard every event: it read old events again: %s", w.root, from, w.heard, read)
				}
			case strings.Contains(path, "block"),
				strings.HasPrefix(path, "/api/v2/issues/") && strings.Split(strings.TrimPrefix(path, "/api/v2/issues/"), "/")[0] != w.root:
				t.Errorf("the recovery read %s, which is no fact of %s: a poll of another issue", read, w.root)
			}
		}
		quiet := time.Now()
		rests := testwait.Holds(backlogRestBound, 50*time.Millisecond, func() bool {
			since := quiet
			if reads := w.reads.all(); reads[len(reads)-1].answered.After(since) {
				since = reads[len(reads)-1].answered
			}
			return time.Since(since) > backlogRest
		})
		var later []dispatchRead
		for _, read := range w.reads.all() {
			if read.answered.After(quiet) {
				later = append(later, read)
			}
		}
		if !rests {
			t.Errorf("the daemon's Dispatch reads did not rest for %s within %s after the stop: it polls. Its reads since: %v", backlogRest, backlogRestBound, later)
		}
		t.Logf("cut at %s, restored at %s; the daemon's Dispatch reads after the connection came back: %v; after the checks, until they rested: %v",
			w.cut.Format(time.RFC3339Nano), w.restored.Format(time.RFC3339Nano), w.readsSinceRestore(), later)
	})
	t.Run("withheld_event_unread", func(t *testing.T) {
		t.Parallel()
		w := runWithheldBacklog(t)
		id := strconv.FormatInt(w.event, 10)
		for _, read := range w.reads.all() {
			path, query, _ := strings.Cut(read.uri, "?")
			values, _ := url.ParseQuery(query)
			if path == "/api/v2/issues/"+w.root+"/events" && slices.Contains(strings.Split(values.Get("ids"), ","), id) ||
				path == "/api/v2/events" && values.Get("after") == strconv.FormatInt(w.event-1, 10) && values.Get("limit") == "1" {
				t.Errorf("the daemon looked up the withheld event %d by its ID: %s", w.event, read)
			}
		}
		rows, err := w.st.Pool().Query(t.Context(), "select source, event_id from processed_events where strpos(event_id, $1) > 0 order by 1, 2", id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var source, receipt string
			if err := rows.Scan(&source, &receipt); err != nil {
				t.Fatal(err)
			}
			t.Errorf("the daemon recorded the receipt %s from %s, keyed by the withheld event %d of %s's Backlog move", receipt, source, w.event, w.root)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		t.Logf("the withheld events %v; the daemon's Dispatch reads after the connection came back: %v", w.withheld, w.readsSinceRestore())
	})
}
