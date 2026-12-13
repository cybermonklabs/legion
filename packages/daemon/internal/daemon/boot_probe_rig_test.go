package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// Waiting beyond the restart bound makes a consumers-after-verdict build acknowledge the wake late.
const imageProbeHold = 610 * time.Second

const imageProbeRegistration = 3 * 40 * time.Second

// imageProbeEffectWait bounds the wait for an acknowledged event's effect once a boot serves, so a
// build that lost the effect fails on its diagnostic rather than on the binary's deadline.
const imageProbeEffectWait = 2 * time.Minute

const imageProbePoll = 250 * time.Millisecond

var imageProbeRefusal = errors.New("the test worker image refused its probe")

func probeTime(t time.Time) string {
	if t.IsZero() {
		return "pending"
	}
	return t.Format(time.RFC3339Nano)
}

// Agent Sandbox's ReconcileOrphans ends in sweepCaches, so its cache set makes this a cache-pod
// request observation without replacing the runtime with a second fake.
type imageProbeCall struct {
	method string
	token  claim.Token
	at     time.Time
	cached []ghrepo.Repository
}

type imageProbeRuntime struct {
	*fake.Runtime
	built    *built
	ctx      context.Context
	mu       sync.Mutex
	calls    []imageProbeCall
	admitted map[claim.Token]int
}

func (r *imageProbeRuntime) note(method string, token claim.Token) {
	r.built.mu.Lock()
	cached := r.built.cached
	r.built.mu.Unlock()
	call := imageProbeCall{method: method, token: token, at: time.Now()}
	if cached != nil {
		call.cached = cached()
	}
	r.mu.Lock()
	r.calls = append(r.calls, call)
	r.mu.Unlock()
}

func (r *imageProbeRuntime) recordedCalls() []imageProbeCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *imageProbeRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.note("Spawn", spec.Claim)
	loc, err := r.Runtime.Spawn(ctx, spec)
	if err == nil {
		go r.helloOf(spec)
	}
	return loc, err
}

func (r *imageProbeRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.note("Resume", spec.Claim)
	loc, err := r.Runtime.Resume(ctx, previous, spec)
	if err == nil {
		go r.helloOf(spec)
	}
	return loc, err
}

func (r *imageProbeRuntime) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	r.note("ReconcileOrphans", "")
	return r.Runtime.ReconcileOrphans(ctx, known, grace)
}

func (r *imageProbeRuntime) helloOf(spec runtime.SpawnSpec) {
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	standInHeldHello(r.ctx, address, spec.BootToken, 1, func(answer imageProbeHello) {
		if !answer.admitted {
			return
		}
		r.mu.Lock()
		r.admitted[spec.Claim]++
		r.mu.Unlock()
	})
}

func (r *imageProbeRuntime) admittedHellos(token claim.Token) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.admitted[token]
}

type imageProbeGate struct {
	entered chan struct{}
	release chan struct{}
	joined  chan struct{}
	once    sync.Once
	mu      sync.Mutex
	verdict time.Time
	refuse  bool
}

func newImageProbeGate(t *testing.T, refuse bool) *imageProbeGate {
	t.Helper()
	g := &imageProbeGate{entered: make(chan struct{}), release: make(chan struct{}), joined: make(chan struct{}), refuse: refuse}
	t.Cleanup(func() {
		g.once.Do(func() { close(g.release) })
	})
	return g
}

func (g *imageProbeGate) probe(ctx context.Context, _ runtime.Runtime) (bootprobe.ImageReport, error) {
	close(g.entered)
	defer close(g.joined)
	select {
	case <-ctx.Done():
		return bootprobe.ImageReport{}, ctx.Err()
	case <-g.release:
		if g.refuse {
			return bootprobe.ImageReport{}, imageProbeRefusal
		}
		return bootprobe.ImageReport{}, nil
	}
}

func (g *imageProbeGate) letGo() {
	g.once.Do(func() {
		g.mu.Lock()
		g.verdict = time.Now()
		g.mu.Unlock()
		close(g.release)
	})
}

func (g *imageProbeGate) verdictAt() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.verdict
}

type imageProbeBoot struct {
	d       *daemon
	serving <-chan struct{}
	gate    *imageProbeGate
	rt      *imageProbeRuntime
	sup     atomic.Pointer[supervisor]
	opened  atomic.Pointer[time.Time]
}

type imageProbeEvent struct {
	consumer, id, effect string
	seq                  uint64
	ack                  time.Time
}

type imageProbeRig struct {
	*bootIntakeRig
	stopped                                                time.Time
	heldClaim, released, unfinished, implementer, reviewer supervise.Claim
	bootToken                                              string
	dispatch                                               busEvent
	events                                                 []imageProbeEvent
	applies                                                atomic.Int64
	ticks                                                  chan time.Time
}

func newImageProbeRig(t *testing.T) *imageProbeRig {
	t.Helper()
	r := &imageProbeRig{bootIntakeRig: newBootIntakeRig(t), ticks: make(chan time.Time, 1)}
	r.cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	r.cfg.WorkerBootTimeout = 40 * time.Second
	r.boot(func(o *overrides) {
		o.probe = func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
			return bootprobe.ImageReport{}, nil
		}
		o.controllerTicks = r.ticks
	})
	return r
}

func (r *imageProbeRig) stopFirstBoot() {
	r.t.Helper()
	r.stopForRestart()
	r.stopped = time.Now()
}

func (r *imageProbeRig) seedProbeClaims() {
	r.t.Helper()
	heldKey, releasedKey, reviewKey, changedKey := r.key(1), r.key(2), r.key(4), r.key(5)
	for _, key := range []string{heldKey, releasedKey, changedKey} {
		r.seedRoot(r.rootAt(key, phase.Implementing))
	}
	r.heldClaim, r.bootToken = r.seedLiveClaim(heldKey, claim.RoleImplementer, 3)
	r.execSQL(`update claims set state = 'registered' where token = $1`, string(r.heldClaim.Token))
	r.heldClaim.State = supervise.StateRegistered
	r.released, _ = r.seedLiveClaim(releasedKey, claim.RoleImplementer, 3)
	r.markRelease(r.released)
	r.finishRelease(r.released)
	r.released.State, r.released.SuspendedBy, r.released.Locator = supervise.StateSuspended, supervise.SuspendedByReleased, nil

	r.seedRoot(r.rootAt(reviewKey, phase.Reviewing))
	r.implementer, _ = r.seedLiveClaim(reviewKey, claim.RoleImplementer, 3)
	r.seedOpenImplementerRun(r.implementer)
	r.reviewer, _ = r.seedLiveClaim(reviewKey, claim.RoleReviewer, 3)
	for _, c := range []*supervise.Claim{&r.implementer, &r.reviewer} {
		r.execSQL(`update claims set state = 'suspended', suspended_by = 'released', locator = null where token = $1`, string(c.Token))
		c.State, c.SuspendedBy, c.Locator = supervise.StateSuspended, supervise.SuspendedByReleased, nil
	}
	r.seed("the current pull request and reviewer's entry", func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: reviewKey, Repo: liveRepo, Number: 42,
			Branch: claim.IssueBranch(reviewKey), Base: "main", HeadSHA: repositoriesGitHubHead, State: record.PullRequestOpen}); err != nil {
			return err
		}
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: reviewKey, Role: claim.RoleReviewer, Claim: r.reviewer.Token, Entry: 1})
	})

	// The relaunch reads an unrecorded issue's repository from Dispatch (unrecordedRepository); an
	// issue with no legion label stays out of the boot's listing, so no record adopts it.
	key := r.key(3)
	r.board.place(key, "in_progress", "", false)
	token, err := claim.NewToken(r.project, key, claim.RolePlanner)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.OpenTreeLifecycle(r.t.Context(), r.project, key, treelifecycle.AuthorityOperator); err != nil {
		r.t.Fatal(err)
	}
	r.unfinished = supervise.Claim{Token: token, Project: r.project, Tree: key, Issue: key, Role: claim.RolePlanner,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(r.t))}
	if _, err := r.st.AdmitClaim(r.t.Context(), r.unfinished); err != nil {
		r.t.Fatal(err)
	}
	writePrompt(r.t, r.cfg, token)

	if err := r.st.PutClaim(r.t.Context(), supervise.Claim{Token: claim.ControllerToken(r.project), Project: r.project,
		Role: claim.RoleController, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator,
		Session: "ses_controller"}); err != nil {
		r.t.Fatal(err)
	}
	r.execSQL(`insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at)
		values ($1, $2, 1, 'ses_controller', $3, now()) on conflict (project) do update set session = excluded.session`,
		r.project, []byte("capability"), []byte("secret"))
	r.execSQL(`delete from outbox where kind = 'controller_notice' and payload->>'kind' = 'tick'`)
}

func (r *imageProbeRig) publishProbeEvents() {
	r.t.Helper()
	r.dispatch = r.issueUpdated(r.key(5), "in_progress", 2).with(map[string]any{"title": "the title changed while stopped", "changed": []string{"title"}})
	r.store(r.dispatch)
	r.events = append(r.events, imageProbeEvent{consumer: "dispatch", id: intake.DispatchEventID(r.dispatch.ID),
		seq: r.publish(r.dispatch), effect: "the issue's changed title, applied once"})
	id := r.cfg.Project + "-probe-review"
	payload, err := json.Marshal(map[string]string{"kind": "review", "repo": liveRepo, "number": "42", "action": "submitted",
		"state": "changes_requested", "commit_id": repositoriesGitHubHead, "head_sha": repositoriesGitHubHead,
		"author": reviewAppLogin, "body": "Please fix the implementation." + legionEntryFooter(r.reviewer.Session, repositoriesGitHubHead, 1),
		"body_truncated": "false", "review_id": "1001", "submitted_at": time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := r.githubSubjectPrefix() + ".pr.42.review"
	seq := r.publishEnvelope(subject, map[string]any{"event_id": id, "source": "github", "source_event_id": id, "topic": subject,
		"dedupe_key": id, "issued_at": time.Now().UnixMilli(), "payload_summary": id, "payload": string(payload), "trace_id": id})
	r.events = append(r.events, imageProbeEvent{consumer: "github", id: id, seq: seq, effect: "one new open implementer run and one start of its claim"})
	id = r.cfg.Project + "-probe-wake"
	r.events = append(r.events, imageProbeEvent{consumer: "wake", id: id,
		seq: r.publishRoleWake(r.released, id, time.Now().UTC()), effect: "one resume of the released claim"})
}

func (r *imageProbeRig) probeOverrides(b *imageProbeBoot) overrides {
	r.t.Helper()
	r.built = &built{}
	r.rt = fake.NewRuntime()
	r.rt.InPod = true
	b.rt = &imageProbeRuntime{Runtime: r.rt, built: r.built, ctx: r.t.Context(), admitted: map[claim.Token]int{}}
	o := fakeRuntime(b.rt, r.built)
	o.clock = nil
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(r.t)
	o.controllerTicks = r.ticks
	o.orphanSweep = time.Hour
	o.supervising = func(sup *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		b.sup.Store(sup)
	}
	// Record the last settle step before close(restored): a goroutine woken by the close can run
	// after RestoreReleased or the admitted hello has already armed RegistrationDue.
	o.beforeSettleStep = func(_ context.Context, step settleStep) {
		if step == settleTerminal {
			opened := time.Now()
			b.opened.Store(&opened)
		}
	}
	o.dropConsumedEvent = func(fact intake.Fact) bool {
		if issue, ok := fact.(intake.DispatchIssue); ok && issue.Key == r.dispatch.Key && issue.Seq == r.dispatch.Seq {
			r.applies.Add(1)
		}
		return false
	}
	o.probe = func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
		return bootprobe.ImageReport{}, nil
	}
	if b.gate != nil {
		o.probe = b.gate.probe
	}
	return o
}

func (r *imageProbeRig) launchProbeBoot(refuse bool, tune ...func(*overrides)) *imageProbeBoot {
	r.t.Helper()
	b := &imageProbeBoot{gate: newImageProbeGate(r.t, refuse)}
	o := r.probeOverrides(b)
	for _, change := range tune {
		change(&o)
	}
	b.d, b.serving, _, _ = launchDaemonFor(r.t, r.cfg, o, slog.New(slog.NewJSONHandler(r.logs, nil)))
	r.d = b.d
	select {
	case <-b.gate.entered:
	case err := <-b.d.done:
		b.d.stopped.Store(true)
		r.t.Fatalf("the boot exited before its image probe began: %v", err)
	case <-testwait.Context(r.t).Done():
		r.t.Fatal("the boot never began its image probe")
	}
	return b
}

func (r *imageProbeRig) bootPassing(tune ...func(*overrides)) *imageProbeBoot {
	r.t.Helper()
	rebindHeldPorts(r.t, &r.cfg)
	b := &imageProbeBoot{}
	o := r.probeOverrides(b)
	for _, change := range tune {
		change(&o)
	}
	b.d, b.serving, _, _ = launchDaemonFor(r.t, r.cfg, o, slog.New(slog.NewJSONHandler(r.logs, nil)))
	r.d = b.d
	r.awaitServing(b)
	return b
}

func (r *imageProbeRig) awaitServing(b *imageProbeBoot) {
	r.t.Helper()
	select {
	case <-b.serving:
	case err := <-b.d.done:
		b.d.stopped.Store(true)
		r.t.Fatalf("the boot exited before it served: %v", err)
	case <-testwait.Context(r.t).Done():
		r.t.Fatal("the boot did not serve once its image probe passed")
	}
}

func (r *imageProbeRig) readAcknowledgements() bool {
	r.t.Helper()
	stream, err := r.js.Stream(r.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatal(err)
	}
	all := true
	for i := range r.events {
		e := &r.events[i]
		if e.ack.IsZero() {
			durable, err := stream.Consumer(r.t.Context(), "legion-go-"+r.cfg.Project+"-"+e.consumer)
			if err == nil && durable.CachedInfo().AckFloor.Stream >= e.seq {
				e.ack = time.Now()
			}
		}
		all = all && !e.ack.IsZero()
	}
	return all
}

type imageProbeHello struct {
	at       time.Time
	err      error
	attempt  int
	admitted bool
}

func answerAsAShim(reader *bufio.Reader, writer *shimwire.Writer) {
	idle := false
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			_ = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &idle})
			_ = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Prompt:
			_ = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
		}
	}
}

// The real shim retries refusals with 200 ms exponential backoff capped at 5 s, and redials an
// admitted connection immediately after it closes.
type imageProbeShim struct {
	mu      sync.Mutex
	answers []imageProbeHello
	cancel  context.CancelFunc
	done    chan struct{}
}

func (r *imageProbeRig) startProbeShim(bootToken string) *imageProbeShim {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	s := &imageProbeShim{cancel: cancel, done: make(chan struct{})}
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	go func() {
		defer close(s.done)
		failures := 0
		for attempt := 1; ctx.Err() == nil; attempt++ {
			answer := standInHeldHello(ctx, address, bootToken, attempt, s.record)
			if answer.admitted {
				failures = 0
				continue
			}
			delay := min(200*time.Millisecond<<min(failures, 5), 5*time.Second)
			failures++
			select {
			case <-ctx.Done():
			case <-time.After(delay):
			}
		}
	}()
	r.t.Cleanup(s.stop)
	return s
}

func standInHeldHello(ctx context.Context, address, bootToken string, attempt int, record func(imageProbeHello)) imageProbeHello {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(address, "tcp://"))
	if err != nil {
		answer := imageProbeHello{at: time.Now(), err: err, attempt: attempt}
		record(answer)
		return answer
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	defer conn.Close()
	reader := bufio.NewReader(conn)
	writer := shimwire.NewWriter(conn)
	answer := imageProbeHello{attempt: attempt}
	if answer.err = writer.WriteFrame(shimwire.Hello2{BootToken: bootToken}); answer.err == nil {
		var line []byte
		if line, answer.err = reader.ReadBytes('\n'); answer.err == nil {
			var frame shimwire.Frame
			if frame, answer.err = shimwire.Decode(line); answer.err == nil {
				answer.admitted = frame.FrameType() == shimwire.TypeHelloAck
				if !answer.admitted {
					answer.err = fmt.Errorf("hello answered with %T", frame)
				}
			}
		}
	}
	answer.at = time.Now()
	record(answer)
	if answer.admitted {
		answerAsAShim(reader, writer)
	}
	return answer
}

func (s *imageProbeShim) record(answer imageProbeHello) {
	s.mu.Lock()
	s.answers = append(s.answers, answer)
	s.mu.Unlock()
}

func (s *imageProbeShim) stop() {
	s.cancel()
	<-s.done
}

func (s *imageProbeShim) readings() []imageProbeHello {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.answers)
}

func (r *imageProbeRig) claimsUnderProbe() []supervise.Claim {
	return []supervise.Claim{r.heldClaim, r.released, r.unfinished, r.implementer, r.reviewer}
}

func (r *imageProbeRig) readStoredClaim(token claim.Token) supervise.Claim {
	r.t.Helper()
	c, found, err := r.st.ReadClaim(r.t.Context(), token)
	if err != nil || !found {
		r.t.Fatalf("read the claim %s: found %t, %v", token, found, err)
	}
	return c
}

func (r *imageProbeRig) imageProbeAcknowledged(consumer string, seq uint64, what string) {
	r.t.Helper()
	stream, err := r.js.Stream(r.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatal(err)
	}
	if !testwait.Holds(min(imageProbeHold, testwait.Remaining(r.t)), imageProbePoll, func() bool {
		durable, err := stream.Consumer(r.t.Context(), "legion-go-"+r.cfg.Project+"-"+consumer)
		return err == nil && durable.CachedInfo().AckFloor.Stream >= seq
	}) {
		r.t.Fatalf("%s: consumer %s left stream message %d unacknowledged while the image probe was pending", what, consumer, seq)
	}
}
