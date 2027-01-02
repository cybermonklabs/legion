package daemon

import (
	"bytes"
	"context"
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

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const readbackWriterPeriod = time.Second

const readbackAgentProgram = `#!/bin/sh
prompt=
while [ "$#" -gt 0 ]; do
  case $1 in
    --append-system-prompt) prompt=$2; shift 2 ;;
    *) shift ;;
  esac
done
work=%s
mkdir -p "$work"
cp "$prompt" "$work/prompt.tmp" && mv "$work/prompt.tmp" "$work/prompt"
%s "$work" &
echo "$$" >"$work/agent.pid.tmp" && mv "$work/agent.pid.tmp" "$work/agent.pid"
wait
`

const readbackWriterProgram = `#!/bin/sh
work=$1
%secho "$$" >"$work/writer.pid.tmp" && mv "$work/writer.pid.tmp" "$work/writer.pid"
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

type readbackRig struct {
	*busRig
	key      string
	token    claim.Token
	writing  string
	shim     string
	agent    string
	writer   string
	environ  []string
	opts     tmux.Options
	proxy    *testnats.CutProxy
	launcher *readbackLauncher

	mu      sync.Mutex
	reads   []readbackRead
	gate    chan struct{}
	waiting int
}

type readbackLauncher struct {
	*tmux.Runtime

	mu   sync.Mutex
	ends []claim.Token
}

func (l *readbackLauncher) Release(ctx context.Context, k runtime.Known) error {
	l.note(k.Claim)
	return l.Runtime.Release(ctx, k)
}

func (l *readbackLauncher) Stop(ctx context.Context, loc runtime.Locator) error {
	l.note(loc.Claim)
	return l.Runtime.Stop(ctx, loc)
}

func (l *readbackLauncher) note(token claim.Token) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ends = append(l.ends, token)
}

func (l *readbackLauncher) endsOf(token claim.Token) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, ended := range l.ends {
		if ended == token {
			n++
		}
	}
	return n
}

func newReadbackRig(t *testing.T, lateWrite bool) *readbackRig {
	t.Helper()
	upstream := workflowNATS(t)
	rig := newBusRigOn(newLiveProofOn(t, upstream))
	r := &readbackRig{busRig: rig, key: rig.key(1)}
	at, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("read the broker address %q: %v", upstream, err)
	}
	r.proxy = testnats.NewCutProxy(t, at.Host)
	r.cfg.NatsURLs = []string{"nats://" + r.proxy.Addr}
	r.board.listing()

	dir := t.TempDir()
	r.writing = filepath.Join(dir, "writing")
	if err := os.MkdirAll(r.writing, 0o700); err != nil {
		t.Fatal(err)
	}
	dateTool, sleepTool := readbackTool(t, "date"), readbackTool(t, "sleep")
	keepsWriting := ""
	if lateWrite {
		keepsWriting = "trap '' HUP\n"
	}
	r.shim, r.agent, r.writer = filepath.Join(dir, "legion"), filepath.Join(dir, "omp"), filepath.Join(dir, "writer")
	period := strconv.FormatFloat(readbackWriterPeriod.Seconds(), 'f', -1, 64)
	for path, text := range map[string]string{
		r.shim:   realTaskShim,
		r.agent:  fmt.Sprintf(readbackAgentProgram, r.writing, r.writer),
		r.writer: fmt.Sprintf(readbackWriterProgram, keepsWriting, dateTool, sleepTool, period),
	} {
		if err := execfile.Write(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(r.killWhatIsLeft)

	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	tmuxPath, err := hosttool.Path("tmux")
	if err != nil {
		t.Fatalf("this proof opens panes on a tmux server of its own, and it fails rather than skips without tmux: %v", err)
	}
	tmuxDir := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), "readback-"+r.cfg.Project))
	r.environ = tmuxBootEnviron(r.cfg.StateDir, "HOME="+home, "TMUX_TMPDIR="+tmuxDir, "TERM=xterm-256color",
		"LEGION_OMP_PATH="+r.agent)
	r.opts = tmuxOptions(r.cfg, r.project, map[runtime.Backend]tmux.Launcher{runtime.BackendOmp: tmux.NewOmpLauncher(nil, r.agent)},
		"", "", tmuxReads{environ: r.environ, tmuxPath: tmuxPath}, quietLogger(), r.shim)
	t.Cleanup(func() {
		out, err := exec.Command(tmuxPath, "-L", "legion-"+r.project, "kill-server").CombinedOutput()
		if err != nil && !strings.Contains(string(out), "no server running") {
			t.Logf("the test's tmux server did not end: %v: %s", err, out)
		}
	})
	r.watchBoard()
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

func (r *readbackRig) watchBoard() {
	cutoverBoard(r.busRig, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodGet {
			return false
		}
		answer := &readbackAnswer{}
		r.board.ServeHTTP(answer, req)
		body := answer.body.String()
		stopped := answer.status == http.StatusOK && strings.Contains(body, `"backlog"`) &&
			(strings.Contains(req.URL.Path, r.key) || strings.Contains(body, r.key))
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
		if _, err := w.Write(answer.body.Bytes()); err != nil {
			return true
		}
		return true
	})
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

func (r *readbackRig) readsWaiting() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.waiting > 0
}

func (r *readbackRig) heldReads() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gate != nil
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

func (r *readbackRig) readPathsSince(since time.Time) []string {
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

func (r *readbackRig) eventPageReadsBelow(cursor int64, since time.Time) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var replays []string
	for _, read := range r.reads {
		if read.path != "/api/v2/issues/"+r.key+"/events" || !read.at.After(since) {
			continue
		}
		values, err := url.ParseQuery(read.query)
		if err != nil {
			r.t.Fatalf("read the query %q of the event page of %s: %v", read.query, r.key, err)
		}
		after, err := strconv.ParseInt(values.Get("after"), 10, 64)
		if values.Get("after") == "" || err != nil || after < cursor {
			replays = append(replays, read.path+"?"+read.query)
		}
	}
	return replays
}

func (r *readbackRig) seedOriginalLaunch() claim.Token {
	t := r.t
	t.Helper()
	ctx := context.Background()
	issue := r.rootAt(r.key, phase.Implementing)
	r.seedRoot(issue)
	r.board.sequence(r.key, issue.Rank, issue.LastDispatchSeq)
	r.board.feed(r.key, issue.LastDispatchSeq)
	r.seed("the admission slot of "+r.key, func(ctx context.Context, tx pgx.Tx) error { return r.admit(ctx, tx, r.key) })
	r.seed("the implementer's run entry of "+r.key, func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, r.records, r.key, claim.RoleImplementer,
			record.RunEntry{Entry: 1, Task: "Implement " + r.key + "."}, time.Time{})
		return err
	})
	token := mustProjectClaimToken(t, r.project, r.key, claim.RoleImplementer)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: token, Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("readback-" + randomSuffix(t)),
		ServingGeneration: 1, GivenEntry: 1, ServedEntry: 1,
	}); err != nil {
		t.Fatalf("record the original launch of %s: %v", token, err)
	}
	r.seed("the unfinished launch of "+string(token), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.KeepLaunch(ctx, tx, record.LaunchKey{Claim: token, Generation: 1}, runtime.RebuiltRoleProfile)
	})
	writePrompt(t, r.cfg, token)
	r.token = token
	return token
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
			r.launcher = &readbackLauncher{Runtime: rt}
			return r.launcher, nil
		}
		o.paneLegion = r.shim
		o.environ = r.environ
		o.getenv = func(name string) string {
			value, _ := envValue(r.environ, name)
			return value
		}
	})
}

func (r *readbackRig) pid(name string) int {
	r.t.Helper()
	read, err := os.ReadFile(filepath.Join(r.writing, name+".pid"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(read)))
	if err != nil {
		return 0
	}
	return pid
}

func readbackLive(pid int) bool {
	if pid <= 0 {
		return false
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	return len(fields) > 0 && fields[0] != "Z"
}

func (r *readbackRig) writeStarts() []time.Time {
	r.t.Helper()
	read, err := os.ReadFile(filepath.Join(r.writing, "writes"))
	if err != nil {
		return nil
	}
	var starts []time.Time
	for _, line := range strings.Fields(string(read)) {
		seconds, err := strconv.ParseFloat(line, 64)
		if err != nil {
			r.t.Fatalf("the original writer wrote %q, want the seconds of a write start on the one clock", line)
		}
		starts = append(starts, time.Unix(0, int64(seconds*float64(time.Second))))
	}
	return starts
}

func (r *readbackRig) awaitTheOriginalAtWork(what string) (agent, writer int) {
	t := r.t
	t.Helper()
	before := len(r.writeStarts())
	testwait.Eventually(t, "the original agent and its writer to be at work "+what, func() bool {
		agent, writer = r.pid("agent"), r.pid("writer")
		return readbackLive(agent) && readbackLive(writer) && len(r.writeStarts()) > before+1
	})
	return agent, writer
}

func (r *readbackRig) awaitAFreshWrite() {
	t := r.t
	t.Helper()
	before := len(r.writeStarts())
	for began := time.Now(); time.Since(began) < 3*readbackWriterPeriod; time.Sleep(5 * time.Millisecond) {
		if len(r.writeStarts()) > before {
			return
		}
	}
	t.Fatalf("the original writer started no write within %s, so its next write start could not be placed", 3*readbackWriterPeriod)
}

func (r *readbackRig) awaitTheRecordedProcess(agent int) {
	t := r.t
	t.Helper()
	testwait.Eventually(t, "the daemon to record the original agent as the process of its launch", func() bool {
		held := r.d.claim(r.token)
		return held.Locator != nil && readbackIncarnationPID(held.Locator.Incarnation) == agent
	})
}

func readbackIncarnationPID(incarnation string) int {
	text, _, _ := strings.Cut(incarnation, ":")
	pid, err := strconv.Atoi(text)
	if err != nil {
		return 0
	}
	return pid
}

func (r *readbackRig) commitTheBacklogMove(seq int64) busEvent {
	r.t.Helper()
	moved := r.issueUpdated(r.key, "backlog", seq)
	r.board.show(r.key, "backlog")
	r.board.sequence(r.key, "A1", seq)
	r.board.feed(r.key, seq)
	r.store(moved)
	return moved
}

func (r *readbackRig) awaitTheStop() {
	t := r.t
	t.Helper()
	testwait.Eventually(t, "the daemon to commit one stop of "+r.key, func() bool {
		held := r.recorded(r.key)
		return held.StoppedBy != "" && !record.InWorkflow(held)
	})
}

func (r *readbackRig) awaitTheProcessExits(agent, writer int) {
	t := r.t
	t.Helper()
	testwait.Eventually(t, "the launcher to end the original agent and its writer", func() bool {
		return !readbackLive(agent) && !readbackLive(writer)
	})
}

func (r *readbackRig) requireNoWriteStartAfter(deadline time.Time, what string) {
	t := r.t
	t.Helper()
	time.Sleep(2 * readbackWriterPeriod)
	for _, start := range r.writeStarts() {
		if start.After(deadline) {
			t.Errorf("the original writer started a write at %s, %s after %s; it may start none after that",
				start.Format(time.RFC3339Nano), start.Sub(deadline).Round(time.Millisecond), what)
		}
	}
}

func (r *readbackRig) requireOneStop(agent, writer int) {
	t := r.t
	t.Helper()
	held := r.recorded(r.key)
	if held.StoppedBy != r.key {
		t.Errorf("%s is stopped by %q after its Backlog move, want its own key: the move commits its own stop", r.key, held.StoppedBy)
	}
	if record.InWorkflow(held) {
		t.Errorf("%s stands at %s/%s after its Backlog move, want it out of the workflow", r.key, held.Phase, held.Status)
	}
	if ends := r.launcher.endsOf(r.token); ends != 1 {
		t.Errorf("the launcher ended the process of %s %d times, want once: the move commits one stop", r.token, ends)
	}
	if readbackLive(agent) || readbackLive(writer) {
		t.Errorf("the original agent (pid %d, live %t) and its writer (pid %d, live %t) outlived the stop",
			agent, readbackLive(agent), writer, readbackLive(writer))
	}
}

func (r *readbackRig) killWhatIsLeft() {
	for _, name := range []string{"writer", "agent"} {
		if pid := r.pid(name); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// TestReadbackABacklogNoticeEndsTheOriginalAgentAndItsWriterWithinTheCommitBound runs the daemon on
// JetStream with the production intake, over an original local agent whose job writes once per
// second in a process of its own. A person's Backlog move of the running issue commits in Dispatch
// and its notice is delivered. The daemon must commit one stop, its launcher must end the original
// agent and its writer, and the writer must start no write more than ten seconds after the commit,
// on the clock both the test and the writer read.
func TestReadbackABacklogNoticeEndsTheOriginalAgentAndItsWriterWithinTheCommitBound(t *testing.T) {
	t.Parallel()
	r := newReadbackRig(t, false)
	token := r.seedOriginalLaunch()
	r.boot()
	agent, writer := r.awaitTheOriginalAtWork("before the move")
	r.awaitTheRecordedProcess(agent)
	t.Logf("the original agent of %s runs as pid %d with its writer at pid %d; its launch is %s generation %d",
		r.key, agent, writer, token, r.d.claim(token).Generation)

	moved := r.commitTheBacklogMove(2)
	committed := time.Now()
	r.applied(moved)
	r.awaitTheStop()
	r.awaitTheProcessExits(agent, writer)

	r.requireOneStop(agent, writer)
	r.requireNoWriteStartAfter(committed.Add(stopWriteBound), fmt.Sprintf("the %s bound of the Dispatch commit of the Backlog move", stopWriteBound))
	if !r.processed(moved.ID) {
		t.Errorf("the delivered Backlog notice dispatch-%d left no receipt, want the genuine event's receipt", moved.ID)
	}
	starts := r.writeStarts()
	t.Logf("the writer started %d writes; the last was %s after the Dispatch commit; the launcher ended %s once",
		len(starts), starts[len(starts)-1].Sub(committed).Round(time.Millisecond), token)
}

// TestReadbackAWithheldBacklogMoveRecoversTheCurrentFactsAndEndsTheOriginalAgentAndItsWriter cuts
// the daemon's broker connection across a person's Backlog move, withholds the move's notice and
// lets the connection back. The daemon must recover from the current Dispatch facts: it looks up no
// missing event by its ID, records no receipt for it, commits one stop, and its launcher ends the
// original agent and its writer. The writer is at work before the move and immediately before the
// recovery, and starts no write after the first successful check that shows the stop.
func TestReadbackAWithheldBacklogMoveRecoversTheCurrentFactsAndEndsTheOriginalAgentAndItsWriter(t *testing.T) {
	t.Parallel()
	r := newReadbackRig(t, false)
	token := r.seedOriginalLaunch()
	r.boot()
	agent, writer := r.awaitTheOriginalAtWork("before the move")
	r.awaitTheRecordedProcess(agent)
	t.Logf("the original agent of %s runs as pid %d with its writer at pid %d; its launch is %s generation %d",
		r.key, agent, writer, token, r.d.claim(token).Generation)

	cursor := r.recorded(r.key).LastDispatchSeq
	r.holdReadsThatShowTheStop()
	r.proxy.Cut()
	withheld := r.commitTheBacklogMove(2)
	interrupted := time.Now()
	r.awaitTheOriginalAtWork("immediately before the recovery")
	r.proxy.Restore()

	testwait.Eventually(t, "a Dispatch read of the daemon's to reach the facts that show the stop", func() bool {
		return r.heldReads() && len(r.readsOfTheStop()) == 0 && r.readsWaiting()
	})
	r.awaitAFreshWrite()
	r.letTheStopBeRead()
	r.awaitTheStop()
	r.awaitTheProcessExits(agent, writer)

	shown := r.readsOfTheStop()
	if len(shown) == 0 {
		t.Fatalf("no Dispatch read showed the stop of %s, so the recovery's first successful check is unknown", r.key)
	}
	check := shown[0].at
	r.requireOneStop(agent, writer)
	r.requireNoWriteStartAfter(check, "the first successful check that shows the stop ("+shown[0].path+")")
	if reads := r.board.idReadsOf(withheld.ID); len(reads) != 0 {
		t.Errorf("the recovery looked the withheld event dispatch-%d up by ID %d times, want none", withheld.ID, len(reads))
	}
	if r.processed(withheld.ID) {
		t.Errorf("the recovery recorded a receipt for the withheld event dispatch-%d, want none", withheld.ID)
	}
	for _, read := range r.eventPageReadsBelow(cursor, interrupted) {
		t.Errorf("the recovery read %s, below %s's recorded cursor %d: it replays events the record already took", read, r.key, cursor)
	}
	for _, path := range r.readPathsSince(interrupted) {
		if strings.Contains(path, "blocker") || strings.Contains(path, "blocked") {
			t.Errorf("the recovery read %s, a poll for blockers", path)
		}
	}
	t.Logf("the recovery's first successful check that showed the stop was %s at %s, %s after the move committed; the reads it made were %v",
		shown[0].path, check.Format(time.RFC3339Nano), check.Sub(interrupted).Round(time.Millisecond), r.readPathsSince(interrupted))
}
