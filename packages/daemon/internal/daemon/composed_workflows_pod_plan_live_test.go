//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// slotPods runs the fixture's workers in one pod per issue and keeps the launcher-slot rules of
// the sandbox runtime: a pod gets the slots of its issue's roles, of its plan's agents and of its
// live claims when it is built; a launch whose slot the pod lacks waits for the pod's update round;
// a replacement ends every process in the pod; and a claim whose slot has no launcher in the pod
// has no process the launcher has reported.
type slotPods struct {
	*composedWorkerRuntime
	t       *testing.T
	store   *store.Store
	project string

	turn sync.Mutex
	mu   sync.Mutex
	pods map[string]*slotPod
	// live holds each claim's running process, to find a second start while the first runs.
	live     map[claim.Token]runtime.Locator
	built    []slotBuild
	refused  []slotRefusal
	started  []slotRefusal
	replaced []string
	twice    []string
}

type slotPod struct {
	uid   string
	slots []claim.Role
	gone  bool
	procs []runtime.Locator
}

type slotBuild struct {
	issue, uid, by string
	slots          []claim.Role
}

// slotRefusal records a launch the pod refused, or with no lacks one it started.
type slotRefusal struct {
	claim claim.Token
	pod   string
	lacks string
	at    time.Time
}

func newSlotPods(t *testing.T, workers *composedWorkerRuntime, st *store.Store, project string) *slotPods {
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	return &slotPods{composedWorkerRuntime: workers, t: t, store: st, project: token,
		pods: map[string]*slotPod{}, live: map[claim.Token]runtime.Locator{}}
}

func slotLocator(token claim.Token, issue, pod string, generation uint64) runtime.Locator {
	return runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "sandbox-" + strings.ToLower(issue), PodUID: pod,
			Container: runtime.IssuePodContainer, Generation: generation}}
}

func (p *slotPods) livePod(issue string) *slotPod {
	if pod := p.pods[issue]; pod != nil && !pod.gone {
		return pod
	}
	return nil
}

func (pod *slotPod) lacks(name claim.Role) bool { return !slices.Contains(pod.slots, name) }

// build makes the issue's next pod the way the sandbox runtime's issueSlots does: the issue roles,
// the plan's agents and the slots of the issue's claims that are not over, then the launch's own.
func (p *slotPods) build(ctx context.Context, spec runtime.SpawnSpec) (*slotPod, error) {
	agents, err := p.store.PlanAgents(ctx, p.project, spec.Issue)
	if err != nil {
		return nil, err
	}
	claims, err := p.store.IssueClaims(ctx, p.project, spec.Issue)
	if err != nil {
		return nil, err
	}
	slots := slices.Clone(claim.Roles)
	add := func(name claim.Role) {
		if !slices.Contains(slots, name) {
			slots = append(slots, name)
		}
	}
	for _, agent := range slices.Sorted(maps.Keys(agents)) {
		add(claim.Role(agent))
	}
	for i := range claims {
		if slot, ok := claims[i].Token.Slot(); ok && claims[i].Role != "" && !supervise.ClaimOver(&claims[i]) {
			add(claim.Role(slot))
		}
	}
	if own, ok := spec.Claim.Slot(); ok {
		add(claim.Role(own))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pod := &slotPod{uid: fmt.Sprintf("pod-%s-%d", strings.ToLower(spec.Issue), len(p.built)+1), slots: slots}
	p.pods[spec.Issue] = pod
	p.built = append(p.built, slotBuild{issue: spec.Issue, uid: pod.uid, by: string(spec.Claim), slots: slices.Clone(slots)})
	p.t.Logf("slot pods: built %s for %s with slots %s", pod.uid, spec.Claim, runtime.JoinRoles(slots))
	return pod, nil
}

func (p *slotPods) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return p.launch(ctx, spec, func(loc runtime.Locator) (runtime.Locator, error) {
		p.ScriptSpawn(fake.SpawnResult{Locator: loc})
		return p.composedWorkerRuntime.Spawn(ctx, spec)
	})
}

func (p *slotPods) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return p.launch(ctx, spec, func(loc runtime.Locator) (runtime.Locator, error) {
		p.ScriptResume(fake.SpawnResult{Locator: loc})
		return p.composedWorkerRuntime.Resume(ctx, previous, spec)
	})
}

func (p *slotPods) launch(ctx context.Context, spec runtime.SpawnSpec, start func(runtime.Locator) (runtime.Locator, error)) (runtime.Locator, error) {
	p.turn.Lock()
	defer p.turn.Unlock()
	p.mu.Lock()
	pod := p.livePod(spec.Issue)
	p.mu.Unlock()
	if pod == nil {
		var err error
		if pod, err = p.build(ctx, spec); err != nil {
			return runtime.Locator{}, fmt.Errorf("launch %s: build its pod: %w", spec.Claim, err)
		}
	}
	slot, _ := spec.Claim.Slot()
	judged := runtime.JudgedRole(spec.PlanRole, slot, spec.Role)
	lack := runtime.JudgedLack(runtime.PodLacks(pod.lacks, slot, judged), judged, spec.Role)
	loc := slotLocator(spec.Claim, spec.Issue, pod.uid, spec.Generation)
	if lack.Any() {
		names := lack.Names(slot, spec.Role)
		p.mu.Lock()
		p.refused = append(p.refused, slotRefusal{claim: spec.Claim, pod: pod.uid, lacks: names, at: time.Now()})
		p.mu.Unlock()
		p.t.Logf("slot pods: refused %s generation %d: pod %s lacks %s", spec.Claim, spec.Generation, pod.uid, names)
		failed := fmt.Errorf("launch %s: %w", spec.Claim, runtime.AwaitsPodUpdate(loc, spec.Issue, names))
		// The sandbox runtime's conversion of a refused task launch (relaunch.go, the deferred block).
		switch {
		case spec.TaskPodUID != "":
			failed = fmt.Errorf("%w: %v", runtime.ErrTaskPodHeld, failed)
		case spec.WaitForPodRound:
			failed = errors.Join(runtime.ErrTaskPodHeld, failed)
		}
		return runtime.Locator{}, failed
	}
	if spec.PrepareTaskPodStart != nil {
		if err := spec.PrepareTaskPodStart(ctx, loc); err != nil {
			return runtime.Locator{}, errors.Join(runtime.ErrTaskPreparation, err)
		}
	}
	started, err := start(loc)
	if err != nil {
		return started, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if prior, running := p.live[spec.Claim]; running {
		p.twice = append(p.twice, fmt.Sprintf("%s generation %d started in %s while generation %d ran in %s",
			spec.Claim, spec.Generation, pod.uid, prior.Sandbox.Generation, prior.Sandbox.PodUID))
	}
	p.live[spec.Claim] = started
	pod.procs = append(pod.procs, started)
	p.started = append(p.started, slotRefusal{claim: spec.Claim, pod: pod.uid, at: time.Now()})
	p.t.Logf("slot pods: started %s generation %d in %s", spec.Claim, spec.Generation, pod.uid)
	return started, nil
}

func (p *slotPods) ended(loc runtime.Locator) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if running, ok := p.live[loc.Claim]; ok && running.Incarnation == loc.Incarnation {
		delete(p.live, loc.Claim)
	}
}

func (p *slotPods) Stop(ctx context.Context, loc runtime.Locator) error {
	err := p.composedWorkerRuntime.Stop(ctx, loc)
	if err == nil {
		p.ended(loc)
	}
	return err
}

func (p *slotPods) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	err := p.composedWorkerRuntime.StopTaskScope(ctx, loc, generation)
	if err == nil {
		p.ended(loc)
	}
	return err
}

func (p *slotPods) TaskPodPlacement(_ context.Context, issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pod := p.livePod(issue)
	if pod == nil {
		return "", runtime.PodLack{}, nil
	}
	return pod.uid, runtime.PodLacks(pod.lacks, slot, role), nil
}

func (p *slotPods) PodLacks(issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pod := p.livePod(issue)
	if pod == nil {
		return "", runtime.PodLack{}
	}
	lack := runtime.PodLacks(pod.lacks, slot, role)
	if !lack.Any() {
		return "", lack
	}
	return pod.uid, lack
}

func (p *slotPods) PodSlotsDrift(ctx context.Context, issue, podUID string) (runtime.DriftReasons, error) {
	p.mu.Lock()
	pod := p.livePod(issue)
	p.mu.Unlock()
	if pod == nil || pod.uid != podUID {
		return nil, nil
	}
	agents, err := p.store.PlanAgents(ctx, p.project, issue)
	if err != nil {
		return nil, err
	}
	now := slices.Clone(claim.Roles)
	lacking := false
	for _, agent := range slices.Sorted(maps.Keys(agents)) {
		if !slices.Contains(now, claim.Role(agent)) {
			now = append(now, claim.Role(agent))
		}
		lacking = lacking || pod.lacks(claim.Role(agent))
	}
	if !lacking {
		return nil, nil
	}
	return runtime.DriftReasons{{Kind: runtime.DriftRoles, Text: "slots " + runtime.JoinRoles(pod.slots) + ", now " + runtime.JoinRoles(now)}}, nil
}

func (p *slotPods) IssuePod(issue string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pod := p.livePod(issue); pod != nil {
		return pod.uid, true
	}
	return "", true
}

func (p *slotPods) podOf(uid string) (string, *slotPod) {
	for issue, pod := range p.pods {
		if pod.uid == uid {
			return issue, pod
		}
	}
	return "", nil
}

func (p *slotPods) IssuePodDrift(_ context.Context, issue, podUID string, _ []claim.Role) (runtime.DriftReasons, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pod := p.livePod(issue); pod == nil || pod.uid != podUID {
		return nil, runtime.ErrPodGone
	}
	return nil, nil
}

func (p *slotPods) PodDrift(_ context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	if k.Locator == nil || k.Locator.Sandbox == nil {
		return nil, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, pod := p.podOf(k.Locator.Sandbox.PodUID); pod == nil || pod.gone {
		return nil, runtime.ErrPodGone
	}
	return nil, nil
}

// FindTaskProcess answers as the sandbox runtime does: no process once the pod is gone, an error
// while the claim's slot has no launcher in the live pod, and otherwise the launcher's process.
func (p *slotPods) FindTaskProcess(ctx context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	issue, _ := token.Issue()
	slot, _ := token.Slot()
	p.mu.Lock()
	pod := p.livePod(issue)
	p.mu.Unlock()
	if pod == nil {
		return runtime.Locator{}, false, nil
	}
	if pod.lacks(claim.Role(slot)) {
		return runtime.Locator{}, false, fmt.Errorf("the launcher of %s has not reported its process in pod %s", token, pod.uid)
	}
	loc, found, err := p.composedWorkerRuntime.FindTaskProcess(ctx, token, generation)
	if err != nil || !found || loc.Sandbox == nil || loc.Sandbox.PodUID != pod.uid {
		return runtime.Locator{}, false, err
	}
	return loc, true, nil
}

func (p *slotPods) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if k.Locator == nil || k.Locator.Sandbox == nil {
		return nil
	}
	return p.take(ctx, k.Locator.Sandbox.PodUID, due)
}

func (p *slotPods) ReplaceIssuePod(ctx context.Context, _, podUID string, due func(context.Context) error) error {
	return p.take(ctx, podUID, due)
}

func (p *slotPods) EndIssuePod(ctx context.Context, issue string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	if act, err := authorize(ctx); err != nil || !act {
		return err
	}
	read := func(_ context.Context, act runtime.RecordedAct) (runtime.ActState, error) {
		return p.actState(issue, act), nil
	}
	for _, s := range settle {
		if err := s(ctx, read); err != nil {
			return err
		}
	}
	p.mu.Lock()
	pod := p.livePod(issue)
	p.mu.Unlock()
	if pod == nil {
		return nil
	}
	return p.take(ctx, pod.uid, func(context.Context) error { return nil })
}

// take ends the pod and every process in it, as the sandbox runtime's replaceRoundPod does.
func (p *slotPods) take(ctx context.Context, uid string, due func(context.Context) error) error {
	p.mu.Lock()
	_, pod := p.podOf(uid)
	p.mu.Unlock()
	if pod == nil || pod.gone {
		return nil
	}
	if err := due(ctx); err != nil {
		return err
	}
	p.mu.Lock()
	pod.gone = true
	procs := slices.Clone(pod.procs)
	p.replaced = append(p.replaced, uid)
	p.mu.Unlock()
	p.t.Logf("slot pods: replaced %s, ending %d processes", uid, len(procs))
	for _, loc := range procs {
		_ = p.composedWorkerRuntime.Stop(ctx, loc)
		p.ended(loc)
		p.Emit(runtime.Observation{Locator: loc, Kind: runtime.Gone, At: time.Now(), Displaced: true,
			Detail: "the daemon replaced pod " + uid + " to launch another role there"})
	}
	return nil
}

func (p *slotPods) actState(issue string, act runtime.RecordedAct) runtime.ActState {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch act.Takes {
	case runtime.TakesPod:
		if _, pod := p.podOf(act.Target); pod == nil || pod.gone {
			return runtime.ActMade
		}
		return runtime.ActNotMade
	case runtime.TakesVolume:
		if p.livePod(issue) != nil {
			return runtime.ActNotMade
		}
	}
	return runtime.ActUncertain
}

func (p *slotPods) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if !p.turn.TryLock() {
		return runtime.ErrTurnBusy
	}
	defer p.turn.Unlock()
	return decide(ctx, p.actState(issue, act))
}

func (p *slotPods) report() (built []slotBuild, refused, started []slotRefusal, replaced, twice []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.built), slices.Clone(p.refused), slices.Clone(p.started), slices.Clone(p.replaced), slices.Clone(p.twice)
}

// refusedStartsWaitedOnce says what is wrong with the refused launches: a pod refused a claim's launch
// more than once, as a start retried before the pod's update round replaced the pod does, or a refused
// claim did not start in a later pod within the bound.
func refusedStartsWaitedOnce(refused, started []slotRefusal, bound time.Duration) (faults []string, longest time.Duration) {
	type wait struct {
		claim claim.Token
		pod   string
	}
	first := map[wait]time.Time{}
	tries := map[wait]int{}
	for _, r := range refused {
		w := wait{r.claim, r.pod}
		if tries[w]++; tries[w] == 1 {
			first[w] = r.at
		}
	}
	for w, n := range tries {
		if n > 1 {
			faults = append(faults, fmt.Sprintf("pod %s refused %s %d times", w.pod, w.claim, n))
		}
		i := slices.IndexFunc(started, func(s slotRefusal) bool { return s.claim == w.claim && s.pod != w.pod && s.at.After(first[w]) })
		if i < 0 {
			faults = append(faults, fmt.Sprintf("%s refused by pod %s never started in a later pod", w.claim, w.pod))
			continue
		}
		took := started[i].at.Sub(first[w])
		longest = max(longest, took)
		if took > bound {
			faults = append(faults, fmt.Sprintf("%s started in pod %s %s after pod %s refused it, want within %s",
				w.claim, started[i].pod, took.Round(time.Millisecond), w.pod, bound))
		}
	}
	slices.Sort(faults)
	return faults, longest
}

// podPlanArchitect stands in for the issue's architect: it registers each launch the daemon makes
// of it, and answers each pod update round that asks its live session, as the agent's plugin does.
type podPlanArchitect struct {
	t        *testing.T
	r        *personHandoverRig
	token    claim.Token
	session  string
	secret   string
	launches map[string]bool
	answered map[string]bool
}

func keepPodPlanArchitect(t *testing.T, r *personHandoverRig, issue string) {
	first := r.architects[issue]
	k := &podPlanArchitect{t: t, r: r, token: first.launch.Claim, session: first.session, secret: first.secret,
		launches: map[string]bool{first.launch.BootToken: true}, answered: map[string]bool{}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				k.pass()
			}
		}
	}()
}

func (k *podPlanArchitect) pass() {
	for _, call := range k.r.rt.Calls() {
		if call.Method != "Spawn" && call.Method != "Resume" || call.Spec.Claim != k.token {
			continue
		}
		if k.launches[call.Spec.BootToken] {
			continue
		}
		// A respawn resumes the agent's session, so the plugin registers the same session again.
		status, body := k.r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
			BootToken: call.Spec.BootToken, SessionID: k.session, OmpSessionFile: "/sessions/" + k.session + ".jsonl",
			AgentID: "agent", PluginContract: api.DaemonAPIVersion(),
		}, false)
		var registered claim.RegisterResponse
		if status != http.StatusOK || json.Unmarshal(body, &registered) != nil {
			k.t.Logf("architect stand-in: register generation %d = %d %s", call.Spec.Generation, status, body)
			continue
		}
		k.launches[call.Spec.BootToken], k.secret = true, registered.Secret
		k.t.Logf("architect stand-in: registered generation %d", call.Spec.Generation)
	}
	status, body := k.r.d.request(http.MethodGet, "/legion/v1/operator/claims", nil, true)
	var claims api.OperatorClaims
	if status != http.StatusOK || json.Unmarshal(body, &claims) != nil {
		return
	}
	for _, c := range claims.Claims {
		if c.Token != k.token || c.UpdateRound == "" || c.Session != k.session || k.answered[c.UpdateRound] {
			continue
		}
		status, body := k.r.d.request(http.MethodPost, "/legion/v1/claims/ready-for-update", claim.ReadyForUpdateRequest{
			ClaimToken: c.Token, SessionID: k.session, Secret: k.secret, Generation: c.Generation, Round: c.UpdateRound,
		}, false)
		k.t.Logf("architect stand-in: answered round %s at generation %d = %d %s", c.UpdateRound, c.Generation, status, body)
		if status < 300 {
			k.answered[c.UpdateRound] = true
		}
	}
}

func composedPodPlanToClose(t *testing.T) {
	f := newComposedOutside(t, "pod-plan-to-close")
	var pods *slotPods
	f.homePods = func(workers *composedWorkerRuntime, st *store.Store) runtime.Runtime {
		pods = newSlotPods(t, workers, st, f.home.cfg.Project)
		return pods
	}
	issue := f.issue(f.home, "Plan, build, review, merge and check one change", "backlog", "")
	listener := f.deliveryListener()
	pull := f.openDeliveryPull(listener, issue.Key, claim.IssueBranch(issue.Key), "main")
	planner := composedTaskAs("plan", "planner")
	work := composedOutsideTask("work", "plan")
	work["repository"], work["pull_request"], work["merges"] = composedSourceRepo, pull.number, true
	review := composedTaskAs("review", "reviewer", "work")
	review["attests"] = []string{"work"}
	doc := f.document(issue.Key, "plan", "work", "review")
	f.selectPlan("pod-plan", issue.Key, uuid.NewString(), map[string]any{"source": "owner", "generation": 1, "artifact_id": doc,
		"version": 1, "production_check_role": "tester", "tasks": []map[string]any{planner, work, review}})
	f.home.boot()
	began := time.Now()
	f.admitWithApprovedSpec(f.home, issue)
	keepPodPlanArchitect(t, f.home, issue.Key)

	var starts []composedWorkerStart
	var receipts []report.Receipt
	step := func(role claim.Role, facts func() report.Facts) {
		t.Helper()
		w := f.worker(f.home, issue.Key, role)
		starts = append(starts, w.start)
		receipts = append(receipts, f.report(w, facts()))
		t.Logf("pod plan: %s reported at %s", role, time.Since(began).Round(time.Millisecond))
	}
	step(claim.RolePlanner, func() report.Facts { return report.Facts{Summary: "The plan stands", Body: `{}`} })
	step(claim.RoleImplementer, func() report.Facts {
		return report.Facts{Summary: "The change is ready for review", Commit: pull.head, Body: `{}`, PullRequest: pull.result()}
	})
	step(claim.RoleReviewer, func() report.Facts {
		return report.Facts{Summary: "The change does what the plan says", Verdict: "pass", Commit: pull.head, Body: `{}`}
	})
	var merge string
	step(claim.RoleMerger, func() report.Facts {
		merge = f.landDeliveryPull(listener, "pod-plan-merge", pull, true).Merge
		return report.Facts{Summary: "The change is merged", Commit: pull.head, PullRequest: &report.ResultPullRequest{
			Repository: composedSourceRepo, Number: pull.number, MergeCommit: merge}}
	})
	step(claim.RoleTester, func() report.Facts {
		return report.Facts{Summary: "The merged change works in production", Verdict: "pass", Commit: merge, Body: `{}`}
	})
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon to close "+issue.Key+" after its production check", func() bool {
		return f.readClose("pod-plan-closed", issue.Key).State == "closed"
	})
	built, refused, started, replaced, twice := pods.report()
	t.Logf("pod plan: closed at %s after %d pods, %d replacements and %d refused launches", time.Since(began).Round(time.Millisecond),
		len(built), len(replaced), len(refused))
	// The orphan sweep walks the pod update rounds once a minute, as in production; a refused start asks
	// for its pod's round at once, and the round's end starts it, so it waits seconds, not sweeps.
	waits, longest := refusedStartsWaitedOnce(refused, started, 10*time.Second)
	t.Logf("pod plan: the longest wait from a refused start to its start in the next pod took %s", longest.Round(time.Millisecond))
	if len(waits) > 0 {
		t.Errorf("refused starts did not wait once for their pod's round: %q", waits)
	}
	for _, b := range built {
		t.Logf("pod plan: pod %s built for %s with %s", b.uid, b.by, runtime.JoinRoles(b.slots))
	}
	if len(twice) > 0 {
		t.Fatalf("a claim started while its earlier process still ran: %q", twice)
	}
	composedCapture(t, f.name+"-pods.json", map[string]any{"pods": len(built), "replacements": replaced, "refused": len(refused),
		"longest_refused_wait": longest.String()})
	f.finish(starts, receipts)
}
