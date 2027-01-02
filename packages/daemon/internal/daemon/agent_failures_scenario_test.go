package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type backoffClock struct {
	*heldClock
	mu    sync.Mutex
	slept []time.Duration
}

func (c *backoffClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.slept = append(c.slept, d)
	c.mu.Unlock()
	return ctx.Err()
}

func (c *backoffClock) waits() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.slept)
}

func (c *backoffClock) waitsSince(n int) []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.slept[n:])
}

type agentFailuresRig struct {
	top       *testing.T
	t         *testing.T
	ctx       context.Context
	board     *scratchDispatch
	client    *dispatch.HTTPClient
	pool      *store.Pool
	st        *store.Store
	w         *workflowRuntime
	sup       *supervisor
	rt        *fake.Runtime
	clock     *backoffClock
	publisher *everyTopicPublisher
	topic     *pubsubStandin
	logged    *bytes.Buffer
	fleet     *fleetalert.Writer
	outboxAt  time.Time
	root      string
	child     string
}

const agentFailuresBackoff = time.Second

func newAgentFailuresRig(t *testing.T) *agentFailuresRig {
	t.Helper()
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": "LEGION", "name": "Agent failures"}, nil, asPerson)
	var root, child scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "LEGION", "title": "Root", "labels": []string{"legion"}}, &root, asPerson)
	dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+root.Key, map[string]string{"status": "in_progress"}, nil, asPerson)
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "LEGION", "title": "Child", "parent": root.Key}, &child, asPerson)
	dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{"status": "in_progress"}, nil, asPerson)

	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	rootKey := root.Key
	putOutboxIssue(t, pool, records, record.Issue{Key: root.Key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root.Key, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	putOutboxIssue(t, pool, records, record.Issue{Key: child.Key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root.Key, Parent: &rootKey, Title: "Child", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	st := outboxTreeStore(t, pool, root.Key)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(ctx, project, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability: %v", err)
	}
	if ok, err := st.RegisterController(ctx, project, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller = %t, %v", ok, err)
	}
	logged := &bytes.Buffer{}
	topic := &pubsubStandin{}
	route := alertRouteTo(t, logged, topic)
	w := &workflowRuntime{log: quietLogger(), pool: pool, records: records, dispatchProject: "LEGION",
		limits: supervise.Limits{LaunchFailures: 3}, alerts: route}
	st.PublishArchitectFailures(w.limits.LaunchFailures, w.queueArchitectFailure)
	publisher := &everyTopicPublisher{holderPublisher: &holderPublisher{}}
	publisher.holds(legionController, "ses-controller")
	publisher.setAbsent(architectTopic(t, root.Key), architectTopic(t, child.Key))
	r := &agentFailuresRig{top: t, t: t, ctx: ctx, board: board, pool: pool, st: st, w: w, rt: fake.NewRuntime(),
		client:    dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil)),
		clock:     &backoffClock{heldClock: &heldClock{at: time.Now().UTC().Truncate(time.Microsecond)}},
		publisher: publisher, topic: topic, logged: logged,
		fleet:    fleetalert.New(slog.New(slog.NewJSONHandler(logged, nil)), "LEGION"),
		outboxAt: time.Now(), root: root.Key, child: child.Key}
	r.rt.Now = r.clock.Now
	r.boot()
	return r
}

func (r *agentFailuresRig) boot() {
	sup, _ := newOutboxSupervisor(r.top, "legion", r.top.TempDir())
	sup.deps.Runtime, sup.deps.Clock = r.rt, r.clock
	sup.deps.Limits.LaunchFailures = r.w.limits.LaunchFailures
	sup.deps.Timeouts.LaunchBackoff = agentFailuresBackoff
	sup.deps.RoleFailed = r.w.roleFailed
	sup.deps.ProviderErrorRunReached = r.w.providerErrorRunReached
	onTheClaimsStore(sup, r.st, false)
	r.sup = sup
}

func (r *agentFailuresRig) restart(tokens ...claim.Token) {
	r.t.Helper()
	r.sup.stop()
	if !r.board.stop() {
		r.t.Fatal("Dispatch did not stop cleanly before its restart")
	}
	r.board.start()
	r.boot()
	var claims []supervise.Claim
	for _, token := range tokens {
		c, found, err := r.st.ReadClaim(r.ctx, token)
		if err != nil || !found {
			r.t.Fatalf("read %s for the restarted daemon: found %t, err %v", token, found, err)
		}
		claims = append(claims, c)
	}
	if _, err := r.sup.restore(r.ctx, claims); err != nil {
		r.t.Fatalf("restore the claims after the restart: %v", err)
	}
}

func (r *agentFailuresRig) machine(token claim.Token) *supervise.Machine {
	r.t.Helper()
	m, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("the daemon has no machine for %s", token)
	}
	return m
}

func (r *agentFailuresRig) create(issue string, role claim.Role) *supervise.Machine {
	r.t.Helper()
	m, unpin, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: mustClaimToken(r.t, issue, role), Project: "legion", Tree: r.root,
		Issue: issue, Role: role, State: supervise.StateQueued})
	if err != nil {
		r.t.Fatalf("create the %s of %s: %v", role, issue, err)
	}
	r.top.Cleanup(unpin)
	return m
}

func (r *agentFailuresRig) handle(m *supervise.Machine, ev supervise.Event) {
	r.t.Helper()
	if err := m.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("apply %T to %s: %v", ev, m.Claim().Token, err)
	}
}

func (r *agentFailuresRig) ready(m *supervise.Machine, session string) {
	r.t.Helper()
	c := m.Claim()
	r.sup.deps.Conns.(*fake.Conns).Register(c.Token, fake.NewConn())
	r.handle(m, supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: r.sup.deps.PluginContract})
	r.handle(m, supervise.RequestReady{Claim: c.Token, Generation: c.Generation, Session: session})
	m.Wait()
}

func (r *agentFailuresRig) lose(m *supervise.Machine) {
	r.t.Helper()
	c := m.Claim()
	if c.Locator == nil {
		r.t.Fatalf("%s has no process to lose", c.Token)
	}
	r.rt.ScriptProbeOf(c.Token, fake.ProbeResult{Kind: runtime.Gone})
	_ = m.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone,
		At: r.clock.Now(), Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit}}})
	m.Wait()
}

func (r *agentFailuresRig) starts(token claim.Token) []fake.Call {
	var starts []fake.Call
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			starts = append(starts, call)
		}
	}
	return starts
}

func (r *agentFailuresRig) refuseSpawns(n int) {
	for range n {
		r.rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("the pod refused the launch")})
	}
}

func (r *agentFailuresRig) passTheHold(m *supervise.Machine) {
	r.t.Helper()
	r.clock.advance(time.Hour + time.Second)
	if fired := r.clock.fireKind(supervise.TimerRelaunch); fired != 1 {
		r.t.Fatalf("%d relaunch timers fired after the hour, want the one of %s", fired, m.Claim().Token)
	}
	m.Wait()
}

func (r *agentFailuresRig) noticeRows(issue string) int {
	r.t.Helper()
	return outboxRowsOfKind(r.t, r.pool, issue, record.OutboxKindNotice)
}

func (r *agentFailuresRig) drain() {
	r.t.Helper()
	runner := &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: r.w.records, dispatch: r.client,
		notices: r.publisher, supervisor: r.sup, project: "legion", now: func() time.Time { return r.outboxAt },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return r.outboxAt },
		alerts: r.w.alerts, sendAlerts: r.fleet}
	for tick := range 4 {
		if err := runner.RunOnce(runCtx(r.t)); err != nil {
			r.t.Fatalf("outbox tick %d: %v", tick, err)
		}
		r.outboxAt = r.outboxAt.Add(2 * time.Minute)
	}
}

func (r *agentFailuresRig) waitForRoleFailureRows(want map[string]int) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the role failure rows %v to be queued", want), func() bool {
		for issue, n := range want {
			if outboxRowsOfKind(r.t, r.pool, issue, record.OutboxKindRoleFailure) != n {
				return false
			}
		}
		return true
	})
}

type dispatchRoleFailure struct {
	Kind   string
	Role   string
	Cause  string
	Launch uint64
}

func (f dispatchRoleFailure) String() string {
	return fmt.Sprintf("%s %s %s at launch %d", f.Role, f.Kind, f.Cause, f.Launch)
}

func (r *agentFailuresRig) dispatchFailures(issue string) []dispatchRoleFailure {
	r.t.Helper()
	events, err := r.client.EventsAfter(r.ctx, issue, 0)
	if err != nil {
		r.t.Fatalf("read the events of %s: %v", issue, err)
	}
	var got []dispatchRoleFailure
	for _, raw := range events {
		var event struct {
			Type    string `json:"type"`
			Payload struct {
				Kind   string `json:"kind"`
				Role   string `json:"role"`
				Cause  string `json:"cause"`
				Launch uint64 `json:"launch"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			r.t.Fatalf("decode an event of %s: %v", issue, err)
		}
		if event.Type == "issue.role_failed" {
			got = append(got, dispatchRoleFailure{Kind: event.Payload.Kind, Role: event.Payload.Role, Cause: event.Payload.Cause, Launch: event.Payload.Launch})
		}
	}
	slices.SortFunc(got, func(a, b dispatchRoleFailure) int { return strings.Compare(a.String(), b.String()) })
	return got
}

func sortedFailures(list []dispatchRoleFailure) []dispatchRoleFailure {
	list = slices.Clone(list)
	slices.SortFunc(list, func(a, b dispatchRoleFailure) int { return strings.Compare(a.String(), b.String()) })
	return list
}

// A worker's failed start and its lost process, the failed starts of a root and a child architect past the
// old limit of three, and a provider outage across several sessions all reach real Dispatch and the
// owners of each issue. Dispatch keeps a failed start apart from a lost process and keeps every record
// across a restart of itself and of the daemon. Each architect goes on starting at a capped backoff and is
// never exhausted. Only the child architect's repeated failures open a remedy, and that remedy reaches the
// current root architect alone after the restart. The root architect that cannot start tells the
// controller once. The outage sends each owner the notice of its own session alone, and no notice, alert
// or fleet alert line sums it.
func TestAnIssuesAgentFailuresReachDispatchAndTheirOwnersAloneAcrossRestarts(t *testing.T) {
	t.Parallel()
	r := newAgentFailuresRig(t)
	step := func(name string, run func(t *testing.T)) {
		if !t.Run(name, func(t *testing.T) {
			r.t = t
			defer func() { r.t = r.top }()
			run(t)
		}) {
			t.FailNow()
		}
	}
	var worker, rootArchitect, childArchitect, tester *supervise.Machine
	want := map[string][]dispatchRoleFailure{}

	step("a worker's failed start and lost process", func(t *testing.T) {
		worker = r.create(r.root, claim.RoleImplementer)
		token := worker.Claim().Token
		r.refuseSpawns(1)
		_ = worker.Handle(r.ctx, supervise.RequestSpawn{Claim: token})
		worker.Wait()
		if starts, c := r.starts(token), worker.Claim(); len(starts) != 2 || c.Locator == nil || c.Budgets.LaunchFailures != 1 {
			t.Fatalf("the worker made %d starts with process %v and %d failed launches, want its refused start retried once",
				len(starts), c.Locator, c.Budgets.LaunchFailures)
		}
		r.ready(worker, "ses-worker")
		r.lose(worker)
		starts := r.starts(token)
		if c := worker.Claim(); len(starts) != 3 || supervise.IsGone(c.State) || c.State == supervise.StateExhausted {
			t.Fatalf("after its lost process the worker made %d starts in state %s, want a third start", len(starts), c.State)
		}
		r.ready(worker, "ses-worker")
		want[r.root] = append(want[r.root],
			dispatchRoleFailure{Kind: "start_failed", Role: "implementer", Cause: "launch_refused", Launch: starts[0].Spec.Generation},
			dispatchRoleFailure{Kind: "process_lost", Role: "implementer", Cause: "died", Launch: starts[1].Spec.Generation})
	})

	step("the root architect starts past the old limit at a capped backoff", func(t *testing.T) {
		rootArchitect = r.create(r.root, claim.RoleArchitect)
		token := rootArchitect.Claim().Token
		waited := r.clock.waits()
		r.refuseSpawns(9)
		_ = rootArchitect.Handle(r.ctx, supervise.RequestSpawn{Claim: token})
		rootArchitect.Wait()
		for range 3 {
			c := rootArchitect.Claim()
			if supervise.IsGone(c.State) || c.State == supervise.StateExhausted {
				t.Fatalf("the root architect stopped in state %s after %d starts and %d failed launches, want it to go on past the old limit of 3",
					c.State, len(r.starts(token)), c.Budgets.LaunchFailures)
			}
			r.passTheHold(rootArchitect)
		}
		starts := r.starts(token)
		c := rootArchitect.Claim()
		if len(starts) != 10 || c.Locator == nil || c.Budgets.LaunchFailures != 9 || c.State == supervise.StateExhausted {
			t.Fatalf("the root architect made %d starts in state %s with %d failed launches, want its tenth start after nine failures",
				len(starts), c.State, c.Budgets.LaunchFailures)
		}
		waits := r.clock.waitsSince(waited)
		if len(waits) != 9 {
			t.Fatalf("the root architect waited %v before its starts, want one wait before each of its nine later starts", waits)
		}
		for i, wait := range waits {
			step := agentFailuresBackoff << min(i, 5)
			if wait < step/2 || wait > step {
				t.Errorf("the wait before start %d of the root architect was %s, want between %s and %s: the backoff doubles and stops at %s",
					i+2, wait, step/2, step, 32*agentFailuresBackoff)
			}
		}
		if rows := r.noticeRows(r.root); rows != 3 {
			t.Errorf("the root architect's three crossings of the limit queued %d issue notices, want one for each", rows)
		}
		if told := controllerNoticesOf(t, r.pool, r.root); told != 1 {
			t.Errorf("the root architect that cannot start queued %d controller notices, want one", told)
		}
		r.ready(rootArchitect, "ses-root")
		for _, call := range starts[:9] {
			want[r.root] = append(want[r.root], dispatchRoleFailure{Kind: "start_failed", Role: "architect", Cause: "launch_refused", Launch: call.Spec.Generation})
		}
	})

	step("the child architect opens a remedy only at the limit", func(t *testing.T) {
		childArchitect = r.create(r.child, claim.RoleArchitect)
		token := childArchitect.Claim().Token
		r.refuseSpawns(2)
		_ = childArchitect.Handle(r.ctx, supervise.RequestSpawn{Claim: token})
		childArchitect.Wait()
		if c := childArchitect.Claim(); c.Locator == nil || c.Budgets.LaunchFailures != 2 {
			t.Fatalf("the child architect holds process %v with %d failed launches, want its third start after two failures", c.Locator, c.Budgets.LaunchFailures)
		}
		if rows, told := r.noticeRows(r.child), controllerNoticesOf(t, r.pool, r.child); rows != 0 || told != 0 {
			t.Fatalf("two failed starts of the child architect queued %d remedies and %d controller notices, want none below the limit", rows, told)
		}
		r.lose(childArchitect)
		if c := childArchitect.Claim(); c.Locator != nil || c.Budgets.LaunchFailures != 3 || c.State == supervise.StateExhausted {
			t.Fatalf("the child architect whose process ended before it was ready is %s with process %v and %d failed launches, want it waiting out the hour after three",
				c.State, c.Locator, c.Budgets.LaunchFailures)
		}
		if rows := r.noticeRows(r.child); rows != 1 {
			t.Fatalf("the child architect's third failure queued %d remedies for its parent, want one", rows)
		}
		if told := controllerNoticesOf(t, r.pool, r.child); told != 0 {
			t.Fatalf("the child architect's repeated failure queued %d controller notices, want none: its remedy is its parent's", told)
		}
		r.refuseSpawns(3)
		r.passTheHold(childArchitect)
		starts := r.starts(token)
		if c := childArchitect.Claim(); len(starts) != 6 || c.Budgets.LaunchFailures != 6 || c.State == supervise.StateExhausted || supervise.IsGone(c.State) {
			t.Fatalf("the child architect made %d starts in state %s with %d failed launches, want six failures and no end", len(starts), c.State, c.Budgets.LaunchFailures)
		}
		if rows, told := r.noticeRows(r.child), controllerNoticesOf(t, r.pool, r.child); rows != 2 || told != 0 {
			t.Fatalf("six failed starts of the child architect queued %d remedies and %d controller notices, want two remedies and no controller notice", rows, told)
		}
		for i, call := range starts {
			cause := "launch_refused"
			if i == 2 {
				cause = "died"
			}
			want[r.child] = append(want[r.child], dispatchRoleFailure{Kind: "start_failed", Role: "architect", Cause: cause, Launch: call.Spec.Generation})
		}
	})

	step("a provider outage tells each owner of its own session alone", func(t *testing.T) {
		tester = r.create(r.child, claim.RoleTester)
		r.handle(tester, supervise.RequestSpawn{Claim: tester.Claim().Token})
		r.ready(tester, "ses-tester")
		before := len(r.rt.Calls())
		for _, m := range []*supervise.Machine{worker, tester, rootArchitect} {
			c := m.Claim()
			for turn := range 6 {
				r.handle(m, supervise.RequestTurnOutcome{Claim: c.Token, Generation: c.Generation, Sequence: uint64(turn + 1),
					Refused: true, HTTPStatus: 529, Unprompted: true, Message: "529 overloaded"})
			}
			m.Wait()
		}
		testwait.Eventually(t, "the owners' provider-error notices to commit", func() bool {
			return len(providerErrorsRows(t, r.pool, "")) >= 2
		})
		if calls := r.rt.Calls()[before:]; len(calls) != 0 {
			t.Errorf("the outage made the runtime calls %+v, want none: nothing is stopped or started for it", calls)
		}
		var got []string
		for _, n := range providerErrorsRows(t, r.pool, "") {
			notice, _ := n.(record.Notice)
			got = append(got, string(notice.Role))
		}
		slices.Sort(got)
		if !slices.Equal(got, []string{"implementer", "tester"}) {
			t.Errorf("the outage queued provider-error notices for %v, want one for the worker and one for the tester", got)
		}
		if told := controllerNoticesOf(t, r.pool, r.child); told != 0 {
			t.Errorf("the outage queued %d controller notices for %s, want none: no notice sums an outage", told, r.child)
		}
		if told := controllerNoticesOf(t, r.pool, r.root); told != 1 {
			t.Errorf("%s holds %d controller notices after the outage, want only the one of its architect that could not start", r.root, told)
		}
	})

	step("the current root architect alone receives the child's remedy after the restart", func(t *testing.T) {
		r.waitForRoleFailureRows(map[string]int{r.root: len(want[r.root]), r.child: len(want[r.child])})
		r.drain()
		if left := outboxRowsOfKind(t, r.pool, r.root, record.OutboxKindRoleFailure) + outboxRowsOfKind(t, r.pool, r.child, record.OutboxKindRoleFailure); left != 0 {
			t.Fatalf("%d role failure records are still queued after the outbox ran, want each taken by Dispatch", left)
		}
		if _, delivered := r.publisher.snapshot(); slices.ContainsFunc(delivered, func(p outboxPublish) bool { return p.topic != controllerRoleTopic }) {
			t.Fatalf("before the restart the outbox delivered %v, want nothing to either architect while neither holds its role", deliveredKinds(t, delivered))
		}
		tokens := []claim.Token{worker.Claim().Token, tester.Claim().Token, rootArchitect.Claim().Token, childArchitect.Claim().Token}
		r.restart(tokens...)
		rootArchitect, childArchitect = r.machine(tokens[2]), r.machine(tokens[3])
		r.lose(rootArchitect)
		starts := r.starts(tokens[2])
		if len(starts) != 11 {
			t.Fatalf("the root architect made %d starts after its process was lost across the restart, want an eleventh", len(starts))
		}
		r.ready(rootArchitect, "ses-root")
		want[r.root] = append(want[r.root], dispatchRoleFailure{Kind: "process_lost", Role: "architect", Cause: "died", Launch: starts[9].Spec.Generation})
		attempts, _ := r.publisher.snapshot()
		r.publisher.holdBy(func() string { return "ses-root" })
		r.publisher.setAbsent(architectTopic(t, r.child))
		r.drain()
		_, delivered := r.publisher.snapshot()
		var remedies []int
		for _, p := range delivered {
			notice, ok := p.payload.(record.Notice)
			if !ok || notice.Failure == nil || !strings.Contains(notice.Reason, "architect of "+r.child+" failed") {
				continue
			}
			if p.topic != architectTopic(t, r.root) || p.holder != "ses-root" {
				t.Errorf("the child's remedy went to %s held by %q, want the root architect's current session alone", p.topic, p.holder)
			}
			remedies = append(remedies, notice.Failure.LaunchFailures.Count)
		}
		slices.Sort(remedies)
		if !slices.Equal(remedies, []int{3, 6}) {
			t.Errorf("the root architect received the child's remedies for %v failed starts, want one at 3 and one at 6", remedies)
		}
		if rows := r.noticeRows(r.child); rows != 1 {
			t.Errorf("%d notices of %s are left, want the tester's outage notice alone, waiting for the child architect", rows, r.child)
		}
		for _, topic := range r.publisher.triedOutside(t, r.root, r.child) {
			if topic != controllerRoleTopic {
				t.Errorf("the outbox tried the topic %s, want only the two architects and the controller", topic)
			}
		}
		if attempts == 0 {
			t.Error("the outbox tried no publish before the restart, so the kept remedies prove nothing")
		}
		if _, alerts := r.topic.state(); len(alerts) != 0 {
			t.Errorf("the alert route took %v, want no alert of these failures or of the outage", alerts)
		}
		if lines := alertLines(t, r.logged); len(lines) != 0 || strings.Contains(r.logged.String(), fleetalert.Prefix) {
			t.Errorf("the alert and fleet alert logs hold %v:\n%s\nwant no alert line and no fleet alert line", lines, r.logged.String())
		}
	})

	step("Dispatch keeps each issue's failures apart across restarts", func(t *testing.T) {
		testwait.Eventually(t, "Dispatch to take the root architect's process lost after the restart", func() bool {
			r.drain()
			return len(r.dispatchFailures(r.root)) >= len(want[r.root])
		})
		if left := outboxRowsOfKind(t, r.pool, r.root, record.OutboxKindRoleFailure) + outboxRowsOfKind(t, r.pool, r.child, record.OutboxKindRoleFailure); left != 0 {
			t.Errorf("%d role failure records are still queued after Dispatch took the last, want none", left)
		}
		for _, issue := range []string{r.root, r.child} {
			if got, want := r.dispatchFailures(issue), sortedFailures(want[issue]); !slices.Equal(got, want) {
				t.Errorf("Dispatch holds the failures %v of %s, want %v", got, issue, want)
			}
		}
	})
}
