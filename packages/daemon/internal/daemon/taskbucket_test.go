package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	bucketCheck  = 100 * time.Millisecond
	bucketSettle = 10 * bucketCheck
)

// bucketRig boots the whole daemon on a real JetStream server. Its separate JetStream client
// reads the delivered copy and can change it as another writer of the shared NATS user could.
type bucketRig struct {
	t       *testing.T
	ctx     context.Context
	cfg     config.Config
	project string
	rt      *fake.Runtime
	built   *built
	o       overrides
	js      jetstream.JetStream
	logs    *syncBuffer
	d       *daemon
}

func newBucketRig(t *testing.T) *bucketRig {
	t.Helper()
	url := workflowNATS(t)
	cfg := testConfig(t)
	cfg.NatsURLs = []string{url}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	r := &bucketRig{t: t, ctx: testwait.Context(t), cfg: cfg, project: project, rt: fake.NewRuntime(), built: &built{}, js: workflowJetStream(t, url)}
	r.o = fakeRuntime(r.rt, r.built)
	r.o.taskTakeContract = api.DaemonAPIVersion()
	r.o.taskBucketCheck = bucketCheck
	return r
}

func (r *bucketRig) boot() {
	r.t.Helper()
	r.logs = &syncBuffer{}
	r.d = startDaemonLogging(r.t, r.cfg, r.o, slog.New(slog.NewJSONHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

func (r *bucketRig) restart() {
	r.t.Helper()
	r.d.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
}

func (r *bucketRig) bucket() jetstream.KeyValue {
	r.t.Helper()
	kv, err := r.js.KeyValue(r.ctx, legiontasks.Bucket)
	if err != nil {
		r.t.Fatal(err)
	}
	return kv
}

func (r *bucketRig) entry(key string) jetstream.KeyValueEntry {
	r.t.Helper()
	kv, err := r.js.KeyValue(r.ctx, legiontasks.Bucket)
	if errors.Is(err, jetstream.ErrBucketNotFound) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	e, err := kv.Get(r.ctx, key)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		r.t.Fatalf("read %s: %v", key, err)
	}
	return e
}

func (r *bucketRig) awaitEntry(what, key string, want func(jetstream.KeyValueEntry) bool) jetstream.KeyValueEntry {
	r.t.Helper()
	return testwait.Until(r.t, what, func() (jetstream.KeyValueEntry, bool) {
		e := r.entry(key)
		return e, want(e)
	})
}

func (r *bucketRig) put(key string, number uint64) uint64 {
	r.t.Helper()
	data, err := (legiontasks.Value{Task: number}).Encode()
	if err != nil {
		r.t.Fatal(err)
	}
	revision, err := r.bucket().Put(r.ctx, key, data)
	if err != nil {
		r.t.Fatal(err)
	}
	return revision
}

func (r *bucketRig) remove(key string) {
	r.t.Helper()
	if err := r.bucket().Delete(r.ctx, key); err != nil {
		r.t.Fatal(err)
	}
}

func (r *bucketRig) epoch() string {
	r.t.Helper()
	stream, err := r.js.Stream(r.ctx, legiontasks.Stream)
	if err != nil {
		r.t.Fatal(err)
	}
	return legiontasks.Epoch(stream.CachedInfo().Created)
}

func (r *bucketRig) marked(key string) bool {
	r.t.Helper()
	stream, err := r.js.Stream(r.ctx, legiontasks.Stream)
	if err != nil {
		r.t.Fatal(err)
	}
	info, err := stream.Info(r.ctx, jetstream.WithSubjectFilter(keySubject(claim.Token(key))))
	if err != nil {
		r.t.Fatal(err)
	}
	return info.State.Subjects[keySubject(claim.Token(key))] != 0
}

func (r *bucketRig) lines(msg string, token claim.Token) []map[string]any {
	r.t.Helper()
	var own []map[string]any
	for _, line := range loggedLines(r.t, r.logs.String(), msg) {
		if line["msg"] == msg && line["claim"] == string(token) {
			own = append(own, line)
		}
	}
	return own
}

func (r *bucketRig) writes(token claim.Token) []string {
	r.t.Helper()
	var causes []string
	for _, line := range r.lines("supervise: a task value was written", token) {
		causes = append(causes, line["cause"].(string))
	}
	return causes
}

func (r *bucketRig) accepted(token claim.Token) int {
	r.t.Helper()
	n := 0
	for _, line := range r.lines("supervise: a take was answered", token) {
		if line["outcome"] == string(supervise.TakeOutcomeAccepted) && line["repeat"] != true {
			n++
		}
	}
	return n
}

func (r *bucketRig) awaitStood(token claim.Token) {
	r.t.Helper()
	testwait.Eventually(r.t, "the boot read of the standing task value", func() bool {
		for _, line := range r.lines("supervise: the task bucket holds the value the record wrote", token) {
			if line["cause"] == supervise.TaskValueBoot {
				return true
			}
		}
		return false
	})
}

func (r *bucketRig) deliver(token claim.Token, text string) {
	r.t.Helper()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: text}, true); status != http.StatusOK {
		r.t.Fatalf("deliver to %s = %d: %s", token, status, body)
	}
}

func bucketTask(t *testing.T, entry jetstream.KeyValueEntry) uint64 {
	t.Helper()
	v, err := legiontasks.Decode(entry.Value())
	if err != nil {
		t.Fatal(err)
	}
	return v.Task
}

// A worker keeps the same plugin and Oh My Pi peer across a daemon restart.
type bucketWorker struct {
	r          *bucketRig
	token      claim.Token
	session    string
	bootToken  string
	generation uint64
	secret     string
	sh         *shim
	peer       bucketOmpPeer

	mu                          sync.Mutex
	streaming                   bool
	seen, asked                 claim.TaskValue
	accepted, running, sequence uint64
}

func (r *bucketRig) spawn(task string) *bucketWorker {
	r.t.Helper()
	token := r.d.spawn(api.SpawnRequest{Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect, Prompt: "Reply ready and wait.", Task: task})
	launch := lastLaunch(r.t, r.rt, token)
	w := &bucketWorker{r: r, token: token, session: "ses_" + string(token), bootToken: launch.BootToken, generation: launch.Generation}
	w.connect()
	testwait.Eventually(r.t, "the claim's hello", func() bool { return r.d.claim(token).State == string(supervise.StateShimConnected) })
	var registered claim.RegisterResponse
	bucketPost(r.t, r.d, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: w.bootToken, SessionID: w.session, OmpSessionFile: "/sessions/" + w.session + ".jsonl",
		AgentID: "agent", PluginContract: api.DaemonAPIVersion(),
	}, &registered)
	w.secret = registered.Secret
	return w
}

func (w *bucketWorker) connect() {
	w.r.t.Helper()
	w.r.built.mu.Lock()
	address := w.r.built.address
	w.r.built.mu.Unlock()
	w.sh = dialShimUntilAcked(w.r.t, address, w.bootToken)
	sh := w.sh
	sh.serve(func() { w.peer.serve(w, sh) })
}

func (w *bucketWorker) ready() {
	w.r.t.Helper()
	bucketPost(w.r.t, w.r.d, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: w.token, SessionID: w.session, Secret: w.secret, Generation: w.generation,
	}, nil)
}

func (w *bucketWorker) caller() claim.AgentCaller {
	return claim.AgentCaller{ClaimToken: w.token, SessionID: w.session, Secret: w.secret}
}

func bucketPost(t *testing.T, d *daemon, path string, request, answer any) {
	t.Helper()
	status, body := d.request(http.MethodPost, path, request, false)
	if status < 200 || status >= 300 {
		t.Fatalf("POST %s = %d: %s", path, status, body)
	}
	if answer != nil {
		if err := json.Unmarshal(body, answer); err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
	}
}

func (w *bucketWorker) task() claim.TaskResponse {
	w.r.t.Helper()
	var response claim.TaskResponse
	bucketPost(w.r.t, w.r.d, "/legion/v1/claims/task", claim.TaskRequest{AgentCaller: w.caller(), Generation: w.generation}, &response)
	return response
}

func (w *bucketWorker) reportSeen(value claim.TaskValue) {
	w.r.t.Helper()
	bucketPost(w.r.t, w.r.d, "/legion/v1/claims/task-seen", claim.TaskSeenRequest{AgentCaller: w.caller(), Generation: w.generation,
		Number: value.Number, Epoch: value.Epoch, Revision: value.Revision}, nil)
}

func (w *bucketWorker) ask(value claim.TaskValue) claim.TakeResponse {
	w.r.t.Helper()
	var response claim.TakeResponse
	bucketPost(w.r.t, w.r.d, "/legion/v1/claims/take", claim.TakeRequest{AgentCaller: w.caller(), Generation: w.generation,
		Number: value.Number, Epoch: value.Epoch, Revision: value.Revision}, &response)
	return response
}

func (w *bucketWorker) poll(value *claim.TaskValue) (claim.TakeResponse, bool) {
	w.r.t.Helper()
	if value == nil {
		return claim.TakeResponse{}, false
	}
	if *value != w.seen {
		w.reportSeen(*value)
		w.seen = *value
	}
	if w.asked == *value || w.accepted != 0 || w.running != 0 {
		return claim.TakeResponse{}, false
	}
	w.asked = *value
	answer := w.ask(*value)
	if answer.Outcome == string(supervise.TakeOutcomeAccepted) {
		w.accepted = value.Number
	}
	return answer, true
}

func (w *bucketWorker) take() (claim.TaskValue, string) {
	w.r.t.Helper()
	var value claim.TaskValue
	answer := testwait.Until(w.r.t, "the worker's task taken", func() (claim.TakeResponse, bool) {
		current := w.task().Task
		answer, asked := w.poll(current)
		if asked {
			value = *current
		}
		return answer, asked && answer.Outcome == string(supervise.TakeOutcomeAccepted)
	})
	return value, answer.Text
}

func (w *bucketWorker) frame(frame shimwire.Frame) {
	w.r.t.Helper()
	if err := w.sh.writer.WriteFrame(frame); err != nil {
		w.r.t.Fatal(err)
	}
}

func (w *bucketWorker) setStreaming(streaming bool) {
	w.mu.Lock()
	w.streaming = streaming
	w.mu.Unlock()
}

func (w *bucketWorker) startTurn() {
	w.r.t.Helper()
	w.running, w.accepted = w.accepted, 0
	w.setStreaming(true)
	w.frame(shimwire.AgentStart{})
	testwait.Eventually(w.r.t, "the take's turn start recorded", func() bool {
		p := storedClaim(w.r.t, w.r.cfg, w.token).Pending
		return p != nil && p.TurnStarted
	})
}

func (w *bucketWorker) endTurn(report claim.TurnOutcomeRequest) {
	w.r.t.Helper()
	w.setStreaming(false)
	w.frame(shimwire.AgentEnd{})
	w.sequence++
	report.AgentCaller, report.Generation, report.Sequence, report.Task = w.caller(), w.generation, w.sequence, w.running
	w.running = 0
	bucketPost(w.r.t, w.r.d, "/legion/v1/claims/turn-outcome", report, nil)
}

func (w *bucketWorker) finish() {
	w.r.t.Helper()
	w.startTurn()
	w.endTurn(claim.TurnOutcomeRequest{Outcome: claim.TurnClean})
}

var providerOverloaded = claim.TurnOutcomeRequest{Outcome: claim.TurnRefused, Message: "overloaded", ProviderError: &claim.ProviderError{
	Status: http.StatusServiceUnavailable, Provider: "anthropic", Model: "claude-opus", Message: "overloaded", Retryable: true,
}}

func (w *bucketWorker) written() jetstream.KeyValueEntry {
	w.r.t.Helper()
	return w.r.awaitEntry("the claim's task value written", string(w.token), func(e jetstream.KeyValueEntry) bool { return e != nil })
}

func (w *bucketWorker) deleted() {
	w.r.t.Helper()
	w.r.awaitEntry("the claim's task value deleted", string(w.token), func(e jetstream.KeyValueEntry) bool { return e == nil })
}

func (w *bucketWorker) wantFinished(number uint64) {
	w.r.t.Helper()
	w.deleted()
	testwait.Eventually(w.r.t, "the turn's report to finish the task and leave the claim idle", func() bool {
		c := storedClaim(w.r.t, w.r.cfg, w.token)
		return c.State == supervise.StateIdle && c.Pending == nil && c.TaskFinished == number
	})
}

func TestTaskBucketRepairsOnlyItsOwnProjectsKeys(t *testing.T) {
	t.Parallel()
	r := newBucketRig(t)
	r.boot()
	w := r.spawn("Say hello.")
	w.ready()
	key := string(w.token)
	number := bucketTask(t, w.written())
	other := "legion-" + r.project + "x-legion-1-architect"
	gone := "legion-elsewhere-legion-1-architect"
	otherRevision := r.put(other, 7)
	r.put(gone, 8)
	r.remove(gone)
	tampered := r.put(key, number+40)
	repaired := r.awaitEntry("the claim repaired", key, func(e jetstream.KeyValueEntry) bool { return e != nil && e.Revision() > tampered })
	if bucketTask(t, repaired) != number {
		t.Fatalf("the repair did not restore task %d", number)
	}
	testwait.Eventually(t, "the record holding the repair", func() bool { return storedClaim(t, r.cfg, w.token).TaskWrittenRevision.Revision == repaired.Revision() })
	if e := r.entry(other); e == nil || e.Revision() != otherRevision || bucketTask(t, e) != 7 {
		t.Fatalf("the repair changed another project's value: %v", e)
	}
	if e := r.entry(gone); e != nil {
		t.Fatalf("the repair restored another project's delete: %v", e)
	}
	if causes := r.writes(w.token); !slices.Equal(causes, []string{"queued", "repair"}) {
		t.Fatalf("writes = %v, want queued and repair", causes)
	}
	if c := storedClaim(t, r.cfg, w.token); c.TaskWritten != number {
		t.Fatalf("the record wrote task %d, want %d", c.TaskWritten, number)
	}
	if taken, _ := w.take(); taken.Number != number {
		t.Fatalf("took %+v, want task %d", taken, number)
	}
	w.finish()
	w.wantFinished(number)
	otherRevision = r.put(other, 9)
	r.put(key, number)
	w.deleted()
	if e := r.entry(other); e == nil || e.Revision() != otherRevision || bucketTask(t, e) != 9 {
		t.Fatalf("deleting a stray value changed another project's value: %v", e)
	}
}

func TestTaskBucketPurgesItsOwnProjectsOldDeleteMarkersAlone(t *testing.T) {
	t.Parallel()
	r := newBucketRig(t)
	r.o.taskBucketMarkerLife = 2 * time.Second
	r.boot()
	w := r.spawn("Say hello.")
	w.ready()
	w.written()
	other := "legion-" + r.project + "x-legion-1-architect"
	r.put(other, 7)
	r.remove(other)
	w.take()
	w.finish()
	w.deleted()
	if !r.marked(string(w.token)) {
		t.Fatal("the delete left no marker to purge")
	}
	testwait.Eventually(t, "the claim's old delete marker purged", func() bool { return !r.marked(string(w.token)) })
	if !r.marked(other) {
		t.Fatal("the daemon purged another project's delete marker")
	}
}

func TestTaskBucketLeavesADeleteMarkerYoungerThanTheBound(t *testing.T) {
	t.Parallel()
	r := newBucketRig(t)
	r.o.taskBucketMarkerLife = time.Hour
	r.boot()
	w := r.spawn("Say hello.")
	w.ready()
	w.written()
	w.take()
	w.finish()
	w.deleted()
	time.Sleep(bucketSettle)
	if !r.marked(string(w.token)) {
		t.Fatal("the daemon purged a marker younger than one hour")
	}
}

func TestTaskBucketValueLostToARelayIsReadFromClaimsTaskAtItsLatestRevision(t *testing.T) {
	t.Parallel()
	r := newBucketRig(t)
	r.boot()
	w := r.spawn("")
	w.ready()
	if got := w.task(); got.Task != nil {
		t.Fatalf("before any task: %+v", got)
	}
	r.deliver(w.token, "Say hello.")
	first := w.written()
	r.remove(string(w.token))
	latest := r.awaitEntry("the task written again", string(w.token), func(e jetstream.KeyValueEntry) bool { return e != nil && e.Revision() > first.Revision() })
	want := claim.TaskValue{Number: bucketTask(t, latest), Epoch: r.epoch(), Revision: latest.Revision()}
	if got := w.task(); got.Task == nil || *got.Task != want {
		t.Fatalf("claims/task = %+v, want %+v", got.Task, want)
	}
	if got, text := w.take(); got != want || text != "Say hello." {
		t.Fatalf("took %+v %q, want %+v and its text", got, text, want)
	}
}

func valueRepairedOnce(t *testing.T, change func(*bucketRig, string, uint64)) {
	t.Helper()
	r := newBucketRig(t)
	r.boot()
	w := r.spawn("Say hello.")
	w.ready()
	key := string(w.token)
	first := w.written()
	number := bucketTask(t, first)
	change(r, key, number)
	repaired := r.awaitEntry("the task value repaired", key, func(e jetstream.KeyValueEntry) bool { return e != nil && e.Revision() > first.Revision()+1 })
	time.Sleep(bucketSettle)
	if e := r.entry(key); e == nil || e.Revision() != repaired.Revision() || bucketTask(t, e) != number {
		t.Fatalf("latest entry = %v, want one repair of task %d", e, number)
	}
	if causes := r.writes(w.token); !slices.Equal(causes, []string{"queued", "repair"}) {
		t.Fatalf("writes = %v, want queued and repair", causes)
	}
	c := storedClaim(t, r.cfg, w.token)
	if c.TaskWritten != number || c.Pending == nil || c.Pending.Number != number || c.TaskWrittenRevision.Revision != repaired.Revision() {
		t.Fatalf("record holds written %d, pending %+v, revision %+v; want task %d at revision %d", c.TaskWritten, c.Pending, c.TaskWrittenRevision, number, repaired.Revision())
	}
	if taken, _ := w.take(); taken.Number != number {
		t.Fatalf("took %+v, want task %d", taken, number)
	}
}

func TestTaskValueWrittenAgainOnceWhenItDiffersFromTheRecord(t *testing.T) {
	t.Parallel()
	valueRepairedOnce(t, func(r *bucketRig, key string, n uint64) { r.put(key, n+1) })
}

func TestTaskValueWrittenAgainOnceWhenDeleted(t *testing.T) {
	t.Parallel()
	valueRepairedOnce(t, func(r *bucketRig, key string, _ uint64) { r.remove(key) })
}

func TestTaskValueWrittenFromTheRecordWhenTheBucketIsCreatedAgain(t *testing.T) {
	t.Parallel()
	r := newBucketRig(t)
	r.boot()
	w := r.spawn("Say hello.")
	w.ready()
	number, before := bucketTask(t, w.written()), r.epoch()
	if err := r.js.DeleteKeyValue(t.Context(), legiontasks.Bucket); err != nil {
		t.Fatal(err)
	}
	w.written()
	time.Sleep(bucketSettle)
	epoch := r.epoch()
	if epoch == before {
		t.Fatalf("new bucket kept epoch %s", before)
	}
	if e := r.entry(string(w.token)); e == nil || e.Revision() != 1 || bucketTask(t, e) != number {
		t.Fatalf("new bucket holds %v, want task %d written once", e, number)
	}
	if causes := r.writes(w.token); !slices.Equal(causes, []string{"queued", "repair"}) {
		t.Fatalf("writes = %v, want queued and repair", causes)
	}
	if c := storedClaim(t, r.cfg, w.token); c.TaskWrittenRevision.Epoch != epoch || c.TaskWritten != number {
		t.Fatalf("record holds %d at %+v; want %d in epoch %s", c.TaskWritten, c.TaskWrittenRevision, number, epoch)
	}
	if taken, _ := w.take(); taken.Number != number || taken.Epoch != epoch {
		t.Fatalf("took %+v, want task %d in %s", taken, number, epoch)
	}
}

func TestTaskValueRestartWithTheValueStandingWritesNothing(t *testing.T) {
	t.Parallel()
	r := newBucketRig(t)
	r.boot()
	w := r.spawn("Say hello.")
	w.ready()
	first := w.written()
	w.reportSeen(claim.TaskValue{Number: bucketTask(t, first), Epoch: r.epoch(), Revision: first.Revision()})
	r.restart()
	r.awaitStood(w.token)
	w.connect()
	time.Sleep(bucketSettle)
	if causes := r.writes(w.token); len(causes) != 0 {
		t.Fatalf("restart wrote the standing task: %v", causes)
	}
	if e := r.entry(string(w.token)); e == nil || e.Revision() != first.Revision() {
		t.Fatalf("restart replaced revision %d: %v", first.Revision(), e)
	}
	if taken, _ := w.take(); taken.Number != bucketTask(t, first) || taken.Revision != first.Revision() {
		t.Fatalf("did not take the standing value: %+v", taken)
	}
}

func TestTaskValueAHoldThatRefusedBeforeARestartIsWrittenOnceAfter(t *testing.T) {
	t.Parallel()
	r := newBucketRig(t)
	r.boot()
	// Learn the plugin's contract at register, then queue the task before ready. A launch
	// has no plugin contract yet, so a task supplied to spawn is still a push row then.
	w := r.spawn("")
	r.deliver(w.token, "Say hello.")
	first := w.written()
	if answer, asked := w.poll(w.task().Task); !asked || answer != (claim.TakeResponse{Outcome: string(supervise.TakeOutcomeRefused), Hold: supervise.HoldNotReady}) {
		t.Fatalf("take before ready = %+v (asked %t), want not-ready refusal", answer, asked)
	}
	r.restart()
	r.awaitStood(w.token)
	w.connect()
	time.Sleep(bucketSettle)
	if causes := r.writes(w.token); len(causes) != 0 {
		t.Fatalf("restart wrote before hold ended: %v", causes)
	}
	w.ready()
	r.awaitEntry("the hold's end rewrote the task", string(w.token), func(e jetstream.KeyValueEntry) bool { return e != nil && e.Revision() > first.Revision() })
	time.Sleep(bucketSettle)
	if causes := r.writes(w.token); !slices.Equal(causes, []string{"hold-ended"}) {
		t.Fatalf("writes = %v, want one at hold's end", causes)
	}
	if taken, _ := w.take(); taken.Number != bucketTask(t, first) {
		t.Fatalf("took %+v, want the original task", taken)
	}
}

func TestTaskValueARestartDuringAProviderErrorsWaitWritesOnceAndIsTakenOnce(t *testing.T) {
	t.Parallel()
	r := newBucketRig(t)
	r.boot()
	w := r.spawn("Say hello.")
	w.ready()
	first, _ := w.take()
	w.startTurn()
	w.endTurn(providerOverloaded)
	testwait.Eventually(t, "the provider error to return the task to its first wait", func() bool {
		p := storedClaim(t, r.cfg, w.token).Pending
		return p != nil && p.Number == first.Number && p.ConfirmedAt.IsZero() && p.ProviderErrorRetries == 1
	})
	before := w.written()
	r.restart()
	w.connect()
	r.awaitEntry("the task offered again after restart", string(w.token), func(e jetstream.KeyValueEntry) bool { return e != nil && e.Revision() > before.Revision() })
	if taken, text := w.take(); taken.Number != first.Number || !strings.Contains(text, "provider error") {
		t.Fatalf("took %+v %q, want task %d with its provider error note", taken, text, first.Number)
	}
	time.Sleep(bucketSettle)
	if causes, accepted := r.writes(w.token), r.accepted(w.token); len(causes) != 1 || accepted != 1 {
		t.Fatalf("restart wrote for %v and accepted %d takes, want one of each", causes, accepted)
	}
}

func TestTaskBucketRefusedRefusesBoot(t *testing.T) {
	t.Parallel()
	const missing = "$JS.API.STREAM.CREATE." + legiontasks.Stream
	grant := natsgrant.Daemon()
	if !slices.Contains(grant.Publish, missing) {
		t.Fatalf("the daemon grant does not contain %s: %v", missing, grant.Publish)
	}
	grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool { return subject == missing })
	uri, daemonSeed, paneSeed, _ := taskBucketPermissionServer(t, grant)
	for _, tc := range []struct {
		name, seed string
		pane       bool
		want       []string
	}{
		{"daemon user lacks create", daemonSeed, false, []string{legiontasks.Bucket, missing}},
		{"pane user lacks the bucket grant", paneSeed, true, []string{legiontasks.Bucket, "$JS.API.STREAM.INFO." + legiontasks.Stream, natsauth.SeedFileVariable, natsauth.DaemonSeedFileKey}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.NatsURLs = []string{uri}
			file := testnkeys.SeedFile(t, tc.seed+"\n")
			if tc.pane {
				cfg.NatsNkeySeedFile = file
			} else {
				cfg.NatsDaemonNkeySeedFile = file
			}
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.taskTakeContract = api.DaemonAPIVersion()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			err := run(ctx, cfg, quietLogger(), o)
			for _, want := range tc.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("run = %v, want a refusal naming %s", err, want)
				}
			}
			if natsauth.Unreachable(err) {
				t.Errorf("the refused permission was treated as an unreachable server: %v", err)
			}
			if count, _ := boots(t, cfg); count != 0 {
				t.Errorf("refused boot recorded %d starts, want none", count)
			}
		})
	}
}
