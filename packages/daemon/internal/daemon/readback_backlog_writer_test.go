package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const readbackWriterPeriod = time.Second

const readbackExitBound = 20 * time.Second

const readbackStopCommittedLine = "workflow: issue left the workflow"

const readbackTask = "Implement the change the issue asks for."

const readbackAgentProgram = `#!/bin/sh
work=%s
prompt=
while [ "$#" -gt 0 ]; do
  case $1 in
    --append-system-prompt) prompt=$2; shift 2 ;;
    *) shift ;;
  esac
done
mkdir -p "$work"
cp "$prompt" "$work/prompt.tmp" && mv "$work/prompt.tmp" "$work/prompt"
%s "$work" &
echo "$$" >"$work/agent.pid.tmp" && mv "$work/agent.pid.tmp" "$work/agent.pid"
wait
`

const readbackWriterProgram = `#!/bin/sh
work=$1
%s
echo "$$" >"$work/writer.pid.tmp" && mv "$work/writer.pid.tmp" "$work/writer.pid"
while :; do
  %s +%%s.%%N >>"$work/writes"
  %s %s
done
`

type readbackRead struct {
	path    string
	query   string
	at      time.Time
	stopped bool
}

type readbackAnswer struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (a *readbackAnswer) Header() http.Header {
	if a.header == nil {
		a.header = http.Header{}
	}
	return a.header
}

func (a *readbackAnswer) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	return a.body.Write(p)
}

func (a *readbackAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

type readbackLauncher struct {
	*tmux.Runtime
	live func() bool

	mu    sync.Mutex
	calls []readbackLaunchCall
}

type readbackLaunchCall struct {
	kind  string
	token claim.Token
	loc   *runtime.Locator
	at    time.Time
	alive bool
	err   error
}

func (c readbackLaunchCall) String() string {
	named := "no locator"
	if c.loc != nil {
		named = c.loc.Label() + " incarnation " + c.loc.Incarnation
	}
	return fmt.Sprintf("%s(%s, %s) at %s with the original agent alive %t, error %v",
		c.kind, c.token, named, c.at.Format(time.RFC3339Nano), c.alive, c.err)
}

func (l *readbackLauncher) Release(ctx context.Context, k runtime.Known) error {
	call := l.begin("Release", k.Claim, k.Locator)
	err := l.Runtime.Release(ctx, k)
	l.end(call, err)
	return err
}

func (l *readbackLauncher) Stop(ctx context.Context, loc runtime.Locator) error {
	call := l.begin("Stop", loc.Claim, &loc)
	err := l.Runtime.Stop(ctx, loc)
	l.end(call, err)
	return err
}

func (l *readbackLauncher) begin(kind string, token claim.Token, loc *runtime.Locator) readbackLaunchCall {
	call := readbackLaunchCall{kind: kind, token: token, at: time.Now(), alive: l.live()}
	if loc != nil {
		named := *loc
		call.loc = &named
	}
	return call
}

func (l *readbackLauncher) end(call readbackLaunchCall, err error) {
	call.err = err
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, call)
}

func (l *readbackLauncher) callsOf(token claim.Token) []readbackLaunchCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	var of []readbackLaunchCall
	for _, call := range l.calls {
		if call.token == token {
			of = append(of, call)
		}
	}
	return of
}

type readbackRig struct {
	*busRig
	key        string
	token      claim.Token
	bootToken  string
	writing    string
	rolePrompt string
	environ    []string
	tmuxPath   string
	socket     string
	opts       tmux.Options
	proxy      *testnats.CutProxy
	launcher   *readbackLauncher
	original   runtime.Locator

	mu      sync.Mutex
	park    *report.TaskLifecycleEvent
	reads   []readbackRead
	gate    chan struct{}
	waiting int
}

type readbackFault struct {
	lateWrite time.Duration
}

func newReadbackRig(t *testing.T, fault readbackFault) *readbackRig {
	t.Helper()
	upstream := workflowNATS(t)
	rig := newBusRigOn(newLiveProofOn(t, upstream))
	r := &readbackRig{busRig: rig, key: rig.key(1), bootToken: "readback-" + randomSuffix(t)}
	at, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("read the broker address %q: %v", upstream, err)
	}
	r.proxy = testnats.NewCutProxy(t, at.Host)
	r.cfg.NatsURLs = []string{"nats://" + r.proxy.Addr}
	r.board.listing()
	r.watchBoard()

	if r.tmuxPath, err = hosttool.Path("tmux"); err != nil {
		t.Fatalf("this proof opens the original agent's pane on a tmux server of its own, and it fails rather than skips without tmux: %v", err)
	}
	dateTool, sleepTool := readbackTool(t, "date"), readbackTool(t, "sleep")
	dir := t.TempDir()
	r.writing, r.rolePrompt = filepath.Join(dir, "writing"), filepath.Join(dir, "implementer.md")
	home, standIns := filepath.Join(dir, "home"), filepath.Join(dir, "stand-ins")
	for _, made := range []string{r.writing, home, standIns} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(r.rolePrompt, []byte(readbackTask+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keepsWriting := ""
	if fault.lateWrite > 0 {
		keepsWriting = fmt.Sprintf(`trap '%s %s; %s +%%s.%%N >>"$work/writes"; exit 0' HUP`,
			sleepTool, strconv.FormatFloat(fault.lateWrite.Seconds(), 'f', -1, 64), dateTool)
	}
	shim, agent, writer := filepath.Join(standIns, "legion"), filepath.Join(standIns, "omp"), filepath.Join(standIns, "writer")
	period := strconv.FormatFloat(readbackWriterPeriod.Seconds(), 'f', -1, 64)
	for path, text := range map[string]string{
		shim:   realTaskShim,
		agent:  fmt.Sprintf(readbackAgentProgram, r.writing, writer),
		writer: fmt.Sprintf(readbackWriterProgram, keepsWriting, dateTool, sleepTool, period),
	} {
		if err := execfile.Write(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(r.killWhatIsLeft)

	r.socket = "legion-" + r.project
	tmuxDir := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), r.socket))
	r.environ = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMUX_TMPDIR=" + tmuxDir, "TERM=xterm-256color"}
	t.Cleanup(func() {
		if out, err := r.tmux("kill-server"); err != nil && !strings.Contains(out, "no server running") {
			t.Logf("the test's tmux server did not end: %v: %s", err, out)
		}
	})
	r.opts = tmuxOptions(r.cfg, r.project, map[runtime.Backend]tmux.Launcher{runtime.BackendOmp: tmux.NewOmpLauncher(nil, agent)},
		"", "", tmuxReads{environ: r.environ, tmuxPath: r.tmuxPath}, quietLogger(), shim)
	r.opts.DispatchURL, r.opts.DispatchTokenFile, r.opts.DispatchTokenBroker = "", "", false
	r.token = mustProjectClaimToken(t, r.project, r.key, claim.RoleImplementer)
	return r
}

func readbackTool(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("the original agent's writer runs %s once per second, and this proof fails rather than skips without it: %v", name, err)
	}
	return path
}

func (r *readbackRig) tmux(args ...string) (string, error) {
	cmd := exec.Command(r.tmuxPath, append([]string{"-L", r.socket}, args...)...)
	cmd.Env = r.environ
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *readbackRig) watchBoard() {
	cutoverBoard(r.busRig, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodGet {
			return false
		}
		answer := &readbackAnswer{}
		r.board.ServeHTTP(answer, req)
		if answer.status == http.StatusOK && req.URL.Path == "/api/v2/issues/"+r.key+"/workflow" {
			shown := r.withLifecycle(answer.body.Bytes())
			answer.body.Reset()
			answer.body.Write(shown)
		}
		body := answer.body.String()
		stopped := answer.status == http.StatusOK && strings.Contains(body, `"backlog"`) &&
			(strings.Contains(req.URL.Path, "/"+r.key+"/") || strings.HasSuffix(req.URL.Path, "/"+r.key) || strings.Contains(body, `"`+r.key+`"`))
		if stopped {
			r.awaitGate()
		}
		r.mu.Lock()
		r.reads = append(r.reads, readbackRead{path: req.URL.Path, query: req.URL.RawQuery, at: time.Now(), stopped: stopped})
		r.mu.Unlock()
		for name, values := range answer.header {
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		if answer.status != 0 {
			w.WriteHeader(answer.status)
		}
		_, _ = w.Write(answer.body.Bytes())
		return true
	})
}

func (r *readbackRig) withLifecycle(raw []byte) []byte {
	var shown map[string]any
	if err := json.Unmarshal(raw, &shown); err != nil {
		r.t.Errorf("read the workflow of %s the stand-in answered: %v", r.key, err)
		return raw
	}
	lifecycle := report.TaskLifecycle{Readmission: &report.TaskReadmission{}}
	r.mu.Lock()
	park := r.park
	r.mu.Unlock()
	if revision, _ := shown["revision"].(float64); park != nil && int64(revision) >= park.Seq {
		lifecycle.Last, lifecycle.Holding, lifecycle.HoldSeq = park, park, park.Seq
	}
	shown["lifecycle"] = lifecycle
	out, err := json.Marshal(shown)
	if err != nil {
		r.t.Errorf("write the workflow of %s with its lifecycle: %v", r.key, err)
		return raw
	}
	return out
}

func (r *readbackRig) holdReadsThatShowTheStop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gate = make(chan struct{})
}

func (r *readbackRig) awaitGate() {
	r.mu.Lock()
	gate := r.gate
	if gate != nil {
		r.waiting++
	}
	r.mu.Unlock()
	if gate == nil {
		return
	}
	<-gate
	r.mu.Lock()
	r.waiting--
	r.mu.Unlock()
}

func (r *readbackRig) readsWaiting() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.waiting
}

func (r *readbackRig) letTheStopBeRead() {
	r.mu.Lock()
	gate := r.gate
	r.gate = nil
	r.mu.Unlock()
	if gate != nil {
		close(gate)
	}
}

func (r *readbackRig) readsOfTheStop() []readbackRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	var shown []readbackRead
	for _, read := range r.reads {
		if read.stopped {
			shown = append(shown, read)
		}
	}
	return shown
}

func (r *readbackRig) readsSince(since time.Time) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var paths []string
	for _, read := range r.reads {
		if read.at.After(since) {
			paths = append(paths, read.path+"?"+read.query)
		}
	}
	return paths
}

func (r *readbackRig) eventPagesBelow(cursor int64, since time.Time) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var replays []string
	for _, read := range r.reads {
		if read.path != "/api/v2/issues/"+r.key+"/events" || !read.at.After(since) {
			continue
		}
		values, err := url.ParseQuery(read.query)
		if err != nil || !values.Has("after") {
			continue
		}
		if after, err := strconv.ParseInt(values.Get("after"), 10, 64); err != nil || after < cursor {
			replays = append(replays, read.path+"?"+read.query)
		}
	}
	return replays
}

func (r *readbackRig) startTheOriginal(recorded int64) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	issue := r.rootAt(r.key, phase.Implementing)
	issue.LastDispatchSeq = recorded
	r.seedRoot(issue)
	r.board.sequence(r.key, issue.Rank, issue.LastDispatchSeq)
	r.board.feed(r.key, issue.LastDispatchSeq)
	r.seed("the admission slot of "+r.key, func(ctx context.Context, tx pgx.Tx) error { return r.admit(ctx, tx, r.key) })
	r.seed("the implementer's task of "+r.key, func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, r.records, r.key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: readbackTask}, time.Time{})
		return err
	})

	before := r.opts
	before.StreamAddress, before.Conns = "unix://"+filepath.Join(r.t.TempDir(), "no-stream.sock"), fake.NewConns()
	previous, err := tmux.New(before)
	if err != nil {
		t.Fatalf("build the tmux runtime of the daemon that started the original agent: %v", err)
	}
	r.original, err = previous.Spawn(ctx, runtime.SpawnSpec{Claim: r.token, Project: r.project, Tree: r.key, Issue: r.key,
		Role: claim.RoleImplementer, Generation: 1, BootToken: r.bootToken,
		Prompt: runtime.PromptParts{RolePromptPaths: []string{r.rolePrompt}}})
	if err != nil {
		t.Fatalf("start the original agent of %s: %v", r.key, err)
	}
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: r.token, Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateWorking, Session: "ses_" + string(r.token), SessionFile: "/sessions/" + string(r.token) + ".jsonl",
		PluginContract: api.DaemonAPIVersion(), BootTokenHash: supervise.HashBootToken(r.bootToken),
		ServingGeneration: 1, GivenEntry: 1, ServedEntry: 1, Locator: &r.original,
	}); err != nil {
		t.Fatalf("record the original launch of %s: %v", r.token, err)
	}
}

func (r *readbackRig) boot() {
	r.t.Helper()
	r.busRig.boot(func(o *overrides) {
		o.runtime = func(_ context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
			_ func(context.Context, string) (ghrepo.Repository, string, error), _ *store.Store, _ func() []ghrepo.Repository,
			_ func() bool) (runtime.Runtime, error) {
			opts := r.opts
			opts.StreamAddress, opts.Conns = address, listener
			rt, err := tmux.New(opts)
			if err != nil {
				return nil, err
			}
			r.launcher = &readbackLauncher{Runtime: rt, live: func() bool { return r.process("agent").live() }}
			return r.launcher, nil
		}
	})
	testwait.Eventually(r.t, "the daemon's first task roster pass to end", func() bool {
		return len(r.lines(bootPassLine, nil)) > 0
	})
}

type readbackProcess struct {
	pid   int
	ticks string
}

func (p readbackProcess) String() string { return strconv.Itoa(p.pid) + ":" + p.ticks }

func (r *readbackRig) process(name string) readbackProcess {
	read, err := os.ReadFile(filepath.Join(r.writing, name+".pid"))
	if err != nil {
		return readbackProcess{}
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(read)))
	if err != nil {
		return readbackProcess{}
	}
	return readbackProcess{pid: pid, ticks: readbackTicks(pid)}
}

func readbackTicks(pid int) string {
	if pid <= 0 {
		return ""
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" {
		return ""
	}
	return fields[19]
}

func (p readbackProcess) live() bool {
	return p.pid > 0 && p.ticks != "" && readbackTicks(p.pid) == p.ticks
}

func (r *readbackRig) writeStarts() []time.Time {
	r.t.Helper()
	read, err := os.ReadFile(filepath.Join(r.writing, "writes"))
	if err != nil {
		return nil
	}
	var starts []time.Time
	for _, line := range strings.Fields(string(read)) {
		seconds, nanos, found := strings.Cut(line, ".")
		s, err := strconv.ParseInt(seconds, 10, 64)
		n, nerr := strconv.ParseInt(nanos, 10, 64)
		if !found || err != nil || nerr != nil || len(nanos) != 9 {
			r.t.Fatalf("the original writer wrote %q, want the seconds and nanoseconds of a write start", line)
		}
		starts = append(starts, time.Unix(s, n))
	}
	return starts
}

func (r *readbackRig) awaitTheOriginalAtWork(when string) (agent, writer readbackProcess) {
	t := r.t
	t.Helper()
	before := len(r.writeStarts())
	testwait.Eventually(t, "the original agent and its writer to be at work "+when, func() bool {
		agent, writer = r.process("agent"), r.process("writer")
		return agent.live() && writer.live() && len(r.writeStarts()) >= before+2
	})
	return agent, writer
}

func (r *readbackRig) awaitAFreshWrite() time.Time {
	t := r.t
	t.Helper()
	before := len(r.writeStarts())
	for began := time.Now(); time.Since(began) < 3*readbackWriterPeriod; time.Sleep(2 * time.Millisecond) {
		if starts := r.writeStarts(); len(starts) > before {
			return starts[len(starts)-1]
		}
	}
	t.Fatalf("the original writer started no write within %s of recovery, so it was not at work immediately before recovery", 3*readbackWriterPeriod)
	return time.Time{}
}

func (r *readbackRig) recordIdentities(agent, writer readbackProcess) {
	r.t.Helper()
	held, found, err := r.st.ReadClaim(context.Background(), r.token)
	if err != nil || !found || held.Locator == nil {
		r.t.Fatalf("read the original launch %s: found %t, %v", r.token, found, err)
	}
	if got := strings.Split(held.Locator.Incarnation, ":"); len(got) != 2 || got[0] != strconv.Itoa(agent.pid) || got[1] != agent.ticks {
		r.t.Fatalf("the daemon records the process of %s as %s, want the original agent %s", r.token, held.Locator.Incarnation, agent)
	}
	r.t.Logf("original agent %s and writer %s; task %q (run entry %d); launch %s generation %d in pane %s; attempt: boot token hash of %s",
		agent, writer, readbackTask, held.ServedEntry, r.token, held.Generation, held.Locator.Label(), r.bootToken)
}

func (r *readbackRig) commitTheBacklogMove(seq int64) busEvent {
	r.t.Helper()
	moved := r.issueUpdated(r.key, "backlog", seq)
	kind, _ := moved.Actor["kind"].(string)
	id, _ := moved.Actor["id"].(string)
	r.mu.Lock()
	r.park = &report.TaskLifecycleEvent{ID: moved.ID, Seq: seq, Cause: "backlog", By: r.key, BySeq: seq,
		Actor: report.TaskLifecycleActor{Kind: kind, ID: id}, Status: "backlog", Labeled: true}
	r.mu.Unlock()
	r.board.show(r.key, "backlog")
	r.board.sequence(r.key, "A1", seq)
	r.board.feed(r.key, seq)
	r.store(moved)
	return moved
}

func (r *readbackRig) commitAnEditTheRecordMisses(seq int64) busEvent {
	r.t.Helper()
	edited := r.issueUpdated(r.key, "in_progress", seq).with(map[string]any{"changed": []string{"title"}})
	r.board.sequence(r.key, "A1", seq)
	r.board.feed(r.key, seq)
	r.store(edited)
	return edited
}

func (r *readbackRig) awaitTheStop() {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon to commit the stop of "+r.key, func() bool {
		return !record.InWorkflow(r.recorded(r.key))
	})
}

func (r *readbackRig) awaitTheOriginalEnds(agent, writer readbackProcess) {
	r.t.Helper()
	testwait.WithinPolling(r.t, readbackExitBound, 10*time.Millisecond,
		fmt.Sprintf("the launcher to end the original agent %s and its writer %s", agent, writer),
		func() bool { return !agent.live() && !writer.live() })
}

func (r *readbackRig) requireOneStop(seq int64) {
	t := r.t
	t.Helper()
	time.Sleep(2 * readbackWriterPeriod)
	held := r.recorded(r.key)
	if record.InWorkflow(held) || held.StoppedBy != r.key || held.StopSeq != seq {
		t.Errorf("%s stands at %s/%s stopped by %q at sequence %d after its Backlog move, want it out of the workflow, stopped by itself at %d",
			r.key, held.Phase, held.Status, held.StoppedBy, held.StopSeq, seq)
	}
	committed := r.lines(readbackStopCommittedLine, map[string]any{"issue": r.key, "status": "backlog"})
	if len(committed) != 1 {
		t.Errorf("the daemon committed %d stops of %s, want one: %v", len(committed), r.key, committed)
	}
	c, found, err := r.st.ReadClaim(context.Background(), r.token)
	if err != nil || !found {
		t.Fatalf("read the original launch %s: found %t, %v", r.token, found, err)
	}
	if c.Locator != nil {
		t.Errorf("the original launch %s still records the process %s after the stop, want none", r.token, c.Locator.Label())
	}
	calls := r.launcher.callsOf(r.token)
	var ended []readbackLaunchCall
	for _, call := range calls {
		switch {
		case call.loc != nil && call.loc.Incarnation == r.original.Incarnation:
			ended = append(ended, call)
		case call.alive:
			t.Errorf("the launcher action %s reached the live original agent without naming the original launch", call)
		}
	}
	if len(ended) != 1 || ended[0].err != nil {
		t.Errorf("the launcher ended the original launch %s %d times, want once without error: %v", r.token, len(ended), ended)
	}
	t.Logf("committed stop: %s stands at %s/%s stopped by %q at sequence %d in %d committed stop(s); claim %s is %s with no process; launcher actions %v",
		r.key, held.Phase, held.Status, held.StoppedBy, held.StopSeq, len(committed), r.token, c.State, calls)
}

func (r *readbackRig) writesAfter(deadline time.Time) []time.Time {
	var late []time.Time
	for _, start := range r.writeStarts() {
		if start.After(deadline) {
			late = append(late, start)
		}
	}
	return late
}

func (r *readbackRig) killWhatIsLeft() {
	for _, name := range []string{"writer", "agent"} {
		if p := r.process(name); p.live() {
			_ = syscall.Kill(p.pid, syscall.SIGKILL)
		}
	}
}

// TestReadbackABacklogNoticeEndsTheOriginalAgentAndItsWriterWithinTheCommitBound runs the daemon on
// JetStream with the production intake over an original local agent that a daemon before it started
// in a tmux pane, whose job writes once per second in a process of its own. A person's Backlog move
// of the issue commits in Dispatch and its notice is delivered. The daemon commits one stop, its
// launcher ends the original agent and its writer, and the writer starts no write more than ten
// seconds after the commit, on the clock the test and the writer both read.
func TestReadbackABacklogNoticeEndsTheOriginalAgentAndItsWriterWithinTheCommitBound(t *testing.T) {
	t.Parallel()
	testReadbackBacklogNotice(t, readbackFault{lateWrite: stopWriteBound + time.Second})
}

func testReadbackBacklogNotice(t *testing.T, fault readbackFault) {
	r := newReadbackRig(t, fault)
	r.startTheOriginal(1)
	r.awaitTheOriginalAtWork("before the daemon starts")
	r.boot()
	agent, writer := r.awaitTheOriginalAtWork("before the move")
	r.recordIdentities(agent, writer)

	moved := r.commitTheBacklogMove(2)
	committed := moved.At
	r.applied(moved)
	t.Logf("recovery trigger: the Backlog notice dispatch-%d, delivered and applied %s after the Dispatch commit",
		moved.ID, time.Since(committed).Round(time.Millisecond))
	r.awaitTheStop()
	r.awaitTheOriginalEnds(agent, writer)
	ended := time.Now()

	r.requireOneStop(moved.Seq)
	deadline := committed.Add(stopWriteBound)
	for _, late := range r.writesAfter(deadline) {
		t.Errorf("the original writer started a write at %s, %s after the Dispatch commit of the Backlog move, past its %s bound",
			late.Format(time.RFC3339Nano), late.Sub(committed).Round(time.Millisecond), stopWriteBound)
	}
	if !r.processed(moved.ID) {
		t.Errorf("the delivered Backlog notice dispatch-%d left no receipt, want the receipt of the event it applied", moved.ID)
	}
	starts := r.writeStarts()
	t.Logf("Dispatch committed the move at %s; the original processes were gone by %s; the last of %d write starts was at %s (%s after the commit); receipt dispatch-%d recorded %t; reads %v",
		committed.Format(time.RFC3339Nano), ended.Format(time.RFC3339Nano), len(starts), starts[len(starts)-1].Format(time.RFC3339Nano),
		starts[len(starts)-1].Sub(committed).Round(time.Millisecond), moved.ID, r.processed(moved.ID), r.readsSince(committed))
}

// TestReadbackAWithheldBacklogMoveRecoversTheCurrentFactsAndEndsTheOriginalAgentAndItsWriter cuts the
// daemon's broker connection across a person's Backlog move, withholds the move's notice and lets
// the connection back. The daemon recovers from the current Dispatch facts: it reads no event below
// the issue's recorded cursor and polls for no blocker, looks up no missing event by its ID and
// records no receipt for it, commits one stop, and its launcher ends the original agent and its
// writer. The writer is at work before the move and immediately before recovery, and starts no
// write after the first successful check that shows the stop.
func TestReadbackAWithheldBacklogMoveRecoversTheCurrentFactsAndEndsTheOriginalAgentAndItsWriter(t *testing.T) {
	t.Parallel()
	testReadbackWithheldBacklog(t, readbackFault{})
}

func testReadbackWithheldBacklog(t *testing.T, fault readbackFault) {
	r := newReadbackRig(t, fault)
	r.startTheOriginal(1)
	r.awaitTheOriginalAtWork("before the daemon starts")
	r.boot()
	agent, writer := r.awaitTheOriginalAtWork("before the move")
	r.recordIdentities(agent, writer)

	cursor := r.recorded(r.key).LastDispatchSeq
	r.holdReadsThatShowTheStop()
	r.proxy.Cut()
	withheld := r.commitTheBacklogMove(2)
	committed := withheld.At
	r.awaitTheOriginalAtWork("while the connection is down")
	r.proxy.Restore()
	restored := time.Now()
	testwait.Eventually(t, "a Dispatch read of the daemon's to reach the current facts that show the stop", func() bool {
		return r.readsWaiting() > 0
	})
	fresh := r.awaitAFreshWrite()
	r.letTheStopBeRead()
	r.awaitTheStop()
	r.awaitTheOriginalEnds(agent, writer)
	ended := time.Now()

	shown := r.readsOfTheStop()
	if len(shown) == 0 {
		t.Fatalf("no Dispatch read showed the stop of %s, so no check revealed it", r.key)
	}
	check := shown[0].at
	r.requireOneStop(withheld.Seq)
	for _, late := range r.writesAfter(check) {
		t.Errorf("the original writer started a write at %s, %s after the first successful check that showed the stop (%s?%s)",
			late.Format(time.RFC3339Nano), late.Sub(check).Round(time.Millisecond), shown[0].path, shown[0].query)
	}
	if reads := r.board.idReadsOf(withheld.ID); len(reads) != 0 {
		t.Errorf("the recovery looked the missing event dispatch-%d up by its ID %d times, want none", withheld.ID, len(reads))
	}
	if r.processed(withheld.ID) {
		t.Errorf("the recovery recorded a receipt of the missing event dispatch-%d, want none", withheld.ID)
	}
	for _, replay := range r.eventPagesBelow(cursor, restored) {
		t.Errorf("the recovery read %s, below %s's recorded cursor %d: it replays events the record already took", replay, r.key, cursor)
	}
	for _, path := range r.readsSince(restored) {
		if strings.Contains(path, "/"+r.key+"/events?") {
			t.Errorf("the recovery read %s, the event log of %s: it replays events instead of reading the current facts", path, r.key)
		}
		if strings.Contains(path, "blocker") || strings.Contains(path, "blocked") {
			t.Errorf("the recovery read %s, a poll for blockers", path)
		}
	}
	t.Logf("recovery trigger: the reconnect at %s, %s after the withheld move committed at %s; the writer's last write start before the check was at %s; first successful check that showed the stop: %s?%s at %s; the original processes were gone by %s; receipt of dispatch-%d recorded %t; ID reads of it %d; reads after the reconnect %v",
		restored.Format(time.RFC3339Nano), restored.Sub(committed).Round(time.Millisecond), committed.Format(time.RFC3339Nano),
		fresh.Format(time.RFC3339Nano), shown[0].path, shown[0].query, check.Format(time.RFC3339Nano), ended.Format(time.RFC3339Nano),
		withheld.ID, r.processed(withheld.ID), len(r.board.idReadsOf(withheld.ID)), r.readsSince(restored))
}

// TestReadbackAWithheldBacklogMoveSeveralRevisionsPastTheRecordRecoversTheCurrentFacts holds the
// daemon's record of the issue at revision 2, cuts its broker connection, commits two edits and then
// a person's Backlog move at revision 5, withholds every notice of them and lets the connection
// back. The daemon recovers from the current Dispatch facts: it reads no event log, looks up no
// missed event by its ID and records no receipt keyed by the withheld move, commits one stop, and its
// launcher ends the original agent and its writer; the writer starts no write after the first
// successful check that shows the stop. A later delivery of the withheld notice stops nothing again.
func TestReadbackAWithheldBacklogMoveSeveralRevisionsPastTheRecordRecoversTheCurrentFacts(t *testing.T) {
	t.Parallel()
	r := newReadbackRig(t, readbackFault{})
	r.startTheOriginal(2)
	r.awaitTheOriginalAtWork("before the daemon starts")
	r.boot()
	agent, writer := r.awaitTheOriginalAtWork("before the move")
	r.recordIdentities(agent, writer)

	cursor := r.recorded(r.key).LastDispatchSeq
	if cursor != 2 {
		t.Fatalf("the daemon records %s at revision %d before the move, want 2", r.key, cursor)
	}
	r.holdReadsThatShowTheStop()
	r.proxy.Cut()
	missed := []busEvent{r.commitAnEditTheRecordMisses(3), r.commitAnEditTheRecordMisses(4)}
	withheld := r.commitTheBacklogMove(5)
	missed = append(missed, withheld)
	committed := withheld.At
	r.awaitTheOriginalAtWork("while the connection is down")
	r.proxy.Restore()
	restored := time.Now()
	testwait.Eventually(t, "a Dispatch read of the daemon's to reach the current facts that show the stop", func() bool {
		return r.readsWaiting() > 0
	})
	fresh := r.awaitAFreshWrite()
	r.letTheStopBeRead()
	r.awaitTheStop()
	r.awaitTheOriginalEnds(agent, writer)
	ended := time.Now()

	shown := r.readsOfTheStop()
	if len(shown) == 0 {
		t.Fatalf("no Dispatch read showed the stop of %s, so no check revealed it", r.key)
	}
	check := shown[0].at
	r.requireOneStop(withheld.Seq)
	for _, late := range r.writesAfter(check) {
		t.Errorf("the original writer started a write at %s, %s after the first successful check that showed the stop (%s?%s)",
			late.Format(time.RFC3339Nano), late.Sub(check).Round(time.Millisecond), shown[0].path, shown[0].query)
	}
	for _, event := range missed {
		if reads := r.board.idReadsOf(event.ID); len(reads) != 0 {
			t.Errorf("the recovery looked the missed event dispatch-%d at revision %d up by its ID %d times, want none", event.ID, event.Seq, len(reads))
		}
	}
	if r.processed(withheld.ID) {
		t.Errorf("the recovery recorded a receipt keyed by the withheld event dispatch-%d, want none", withheld.ID)
	}
	for _, path := range r.readsSince(restored) {
		if strings.Contains(path, "/"+r.key+"/events?") {
			t.Errorf("the recovery read %s, the event log of %s: it replays events instead of reading the current facts", path, r.key)
		}
		if strings.Contains(path, "blocker") || strings.Contains(path, "blocked") {
			t.Errorf("the recovery read %s, a poll for blockers", path)
		}
	}
	t.Logf("recovery trigger: the reconnect at %s, %s after the withheld move at revision %d committed at %s, with the record at revision %d; the writer's last write start before the check was at %s; first successful check that showed the stop: %s?%s at %s; the original processes were gone by %s; receipt keyed by dispatch-%d recorded %t; ID reads of it %d; reads after the reconnect %v",
		restored.Format(time.RFC3339Nano), restored.Sub(committed).Round(time.Millisecond), withheld.Seq, committed.Format(time.RFC3339Nano), cursor,
		fresh.Format(time.RFC3339Nano), shown[0].path, shown[0].query, check.Format(time.RFC3339Nano), ended.Format(time.RFC3339Nano),
		withheld.ID, r.processed(withheld.ID), len(r.board.idReadsOf(withheld.ID)), r.readsSince(restored))

	r.handled(r.publish(withheld))
	r.requireOneStop(withheld.Seq)
	t.Logf("the withheld notice dispatch-%d, delivered after the recovery, was acknowledged and stopped nothing again", withheld.ID)
}
