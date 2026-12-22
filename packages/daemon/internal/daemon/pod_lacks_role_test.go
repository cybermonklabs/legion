package daemon

// The whole-daemon test of v-pod-lacks-role: one daemon booted through run on the pause rig
// (pause_rig_test.go), whose settings define the role checker (deploymentRoles), over an issue
// whose pod was built before the deployment defined it (lacksRoleRuntime). A start of the checker
// comes into that pod by each path: a start row, an operator's spawn, a resume and a retry, each
// through the daemon's own routes or its outbox; across a pause and its end; after an idle
// release; and into a pod whose workspace holds work that origin does not hold.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// lacksRoleRuntime is the pause rig's runtime with issue pods as the Sandbox runtime keeps them
// for a role the deployment defined after a pod was built: a pod built before the checker
// (buildBeforeChecker) runs every role but the checker, a launch of the checker into it is refused
// with the wait for the pod's update round, naming the pod (runtime.AwaitsPodUpdate, as
// sandbox/relaunch.go's lacksRole branch refuses it), and the pod reads drifted for the checker
// alone (runtime.DriftRoles, as sandbox/drift.go's rolesDrift reads it). A replacement of the pod
// — a round's, by a claim's process or by the issue — and a teardown of the issue's Sandbox, a
// release's or a close's, take the pod; the next launch of the issue builds a new pod, which runs
// every role. Every launch of a claim of such an issue comes up in the issue's pod.
type lacksRoleRuntime struct {
	*pauseRuntime
	mu   sync.Mutex
	pods map[string]*lacksRolePod
	// refused is every launch of the checker refused for its pod, in order.
	refused []lacksRoleRefusal
}

// lacksRolePod is the pod an issue's Sandbox holds: its uid, whether it was built before the
// deployment defined the checker, whether a replacement or a teardown took it, and how many pods
// were built for the issue.
type lacksRolePod struct {
	uid          string
	lacksChecker bool
	gone         bool
	built        int
}

// lacksRoleRefusal is one launch of the checker the runtime refused: the claim and the pod the
// refusal named.
type lacksRoleRefusal struct {
	claim claim.Token
	pod   string
}

// checkerRolesReason is the drift the runtime reads of a pod built before the checker, for the
// checker alone.
func checkerRolesReason(pod string) runtime.DriftReason {
	return runtime.DriftReason{Kind: runtime.DriftRoles, Text: "pod " + pod + " was built without checker"}
}

// buildBeforeChecker has issue's Sandbox hold pod-<issue>, the pod the pause rig's claims record
// (pauseRigPodLocator), built before the deployment defined the checker.
func (r *lacksRoleRuntime) buildBeforeChecker(issue string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	uid := "pod-" + strings.ToLower(issue)
	r.pods[issue] = &lacksRolePod{uid: uid, lacksChecker: true, built: 1}
	return uid
}

// podOf is the pod issue's Sandbox holds now, and whether a replacement or a teardown took it.
func (r *lacksRoleRuntime) podOf(issue string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.pods[issue]
	if p == nil {
		return "", true
	}
	return p.uid, p.gone
}

// refusalsOf is every refused launch of token, each as the pod it named.
func (r *lacksRoleRuntime) refusalsOf(token claim.Token) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var named []string
	for _, refusal := range r.refused {
		if refusal.claim == token {
			named = append(named, refusal.pod)
		}
	}
	return named
}

// take is the pod uid taken by a replacement or a teardown, wherever an issue's Sandbox holds it.
func (r *lacksRoleRuntime) take(uid string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.pods {
		if p.uid == uid {
			p.gone = true
		}
	}
}

// takeIssue is issue's pod taken by a teardown of its Sandbox.
func (r *lacksRoleRuntime) takeIssue(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p := r.pods[issue]; p != nil {
		p.gone = true
	}
}

// PodLacks answers the checker of an issue whose pod was built before it, with that pod: the
// checker is the one name such a pod lacks, as a role of a step or as a claim's slot
// (runtime.PodLacks).
func (r *lacksRoleRuntime) PodLacks(issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.pods[issue]
	if p == nil || p.gone || !p.lacksChecker {
		return "", runtime.PodLack{}
	}
	lack := runtime.PodLacks(func(name claim.Role) bool { return name == checkerRole }, slot, role)
	if !lack.Any() {
		return "", runtime.PodLack{}
	}
	return p.uid, lack
}

// IssuePod answers the pod an issue's Sandbox holds, "" once a replacement or a teardown took it.
func (r *lacksRoleRuntime) IssuePod(issue string) (string, bool) {
	r.mu.Lock()
	p := r.pods[issue]
	r.mu.Unlock()
	if p == nil {
		return r.pauseRuntime.IssuePod(issue)
	}
	uid, gone := r.podOf(issue)
	if gone {
		return "", true
	}
	return uid, true
}

// launchPod is the pod a launch of spec comes up in: the issue's pod, or a new one built with every
// role where a replacement or a teardown took it. A launch of the checker into a pod built before
// it is refused, naming the pod by the claim's locator at the launch's generation.
func (r *lacksRoleRuntime) launchPod(spec runtime.SpawnSpec) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.pods[spec.Issue]
	if p == nil {
		return "", nil
	}
	if p.gone {
		p.built++
		p.uid, p.lacksChecker, p.gone = fmt.Sprintf("pod-%s-%d", strings.ToLower(spec.Issue), p.built), false, false
	}
	if p.lacksChecker && spec.Role == checkerRole {
		r.refused = append(r.refused, lacksRoleRefusal{claim: spec.Claim, pod: p.uid})
		return "", fmt.Errorf("launch %s: %w", spec.Claim,
			runtime.AwaitsPodUpdate(lacksRoleLocator(spec.Claim, spec.Issue, p.uid, spec.Generation), spec.Issue, string(checkerRole)))
	}
	return p.uid, nil
}

// lacksRoleLocator is token's process in pod, issue's pod, at generation, as the Sandbox runtime
// records it.
func lacksRoleLocator(token claim.Token, issue, pod string, generation uint64) runtime.Locator {
	return runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "sandbox-" + strings.ToLower(issue), PodUID: pod,
			Container: runtime.IssuePodContainer, Generation: generation}}
}

func (r *lacksRoleRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	pod, err := r.launchPod(spec)
	if err != nil {
		return runtime.Locator{}, err
	}
	loc, err := r.pauseRuntime.Spawn(ctx, spec)
	if err != nil || pod == "" {
		return loc, err
	}
	return lacksRoleLocator(spec.Claim, spec.Issue, pod, spec.Generation), nil
}

func (r *lacksRoleRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	pod, err := r.launchPod(spec)
	if err != nil {
		return runtime.Locator{}, err
	}
	loc, err := r.pauseRuntime.Resume(ctx, prev, spec)
	if err != nil || pod == "" {
		return loc, err
	}
	return lacksRoleLocator(spec.Claim, spec.Issue, pod, spec.Generation), nil
}

// PodDrift reads a pod built before the checker drifted for the checker alone, as the Sandbox
// runtime reads a pod against the role it is read for; every other read is the fake's.
func (r *lacksRoleRuntime) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	if slot, named := k.Claim.Slot(); named && claim.Role(slot) == checkerRole && k.Locator != nil && k.Locator.Sandbox != nil {
		r.mu.Lock()
		lacking := false
		for _, p := range r.pods {
			lacking = lacking || (p.uid == k.Locator.Sandbox.PodUID && p.lacksChecker && !p.gone)
		}
		r.mu.Unlock()
		if lacking {
			return runtime.DriftReasons{checkerRolesReason(k.Locator.Sandbox.PodUID)}, nil
		}
	}
	return r.pauseRuntime.PodDrift(ctx, k)
}

// ReplacePod is the fake's, and takes the pod once due has let the replacement through.
func (r *lacksRoleRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	replaced := false
	err := r.pauseRuntime.ReplacePod(ctx, k, func(ctx context.Context) error {
		err := due(ctx)
		replaced = err == nil
		return err
	})
	if err == nil && replaced && k.Locator != nil && k.Locator.Sandbox != nil {
		r.take(k.Locator.Sandbox.PodUID)
	}
	return err
}

// ReplaceIssuePod is the fake's, and takes the pod once due has let the replacement through.
func (r *lacksRoleRuntime) ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) error {
	replaced := false
	err := r.pauseRuntime.ReplaceIssuePod(ctx, issue, podUID, func(ctx context.Context) error {
		err := due(ctx)
		replaced = err == nil
		return err
	})
	if err == nil && replaced {
		r.take(podUID)
	}
	return err
}

// ReleaseIssue is the pause rig's teardown, which takes the issue's pod once the store authorized it.
func (r *lacksRoleRuntime) ReleaseIssue(ctx context.Context, issue, sandbox string, authorize func(context.Context) (bool, error),
	writing func(context.Context) error) (bool, error) {
	released, err := r.pauseRuntime.ReleaseIssue(ctx, issue, sandbox, authorize, writing)
	if released {
		r.takeIssue(issue)
	}
	return released, err
}

// SuspendIssue is the pause rig's teardown of a close, which takes the issue's pod once the store
// authorized it.
func (r *lacksRoleRuntime) SuspendIssue(ctx context.Context, issue, sandbox string, authorize func(context.Context) (bool, error)) error {
	authorized := false
	err := r.pauseRuntime.SuspendIssue(ctx, issue, sandbox, func(ctx context.Context) (bool, error) {
		act, err := authorize(ctx)
		authorized = act && err == nil
		return act, err
	})
	if err == nil && authorized {
		r.takeIssue(issue)
	}
	return err
}

// lacksRoleRig is the pause rig over the lacking runtime, with the one issue whose pod was built
// before the checker: its implementer idle in that pod, its process recorded there.
type lacksRoleRig struct {
	*pauseDaemonRig
	pods  *lacksRoleRuntime
	issue string
	pod   string
}

// lacksRoleTask is the task each start of the checker carries.
const lacksRoleTask = "Check the change against its plan and report pass or fail."

// newLacksRoleRig readies the pause rig with the settings defining the checker (deploymentRoles)
// and the update rounds' sweep every 200 ms, seeds the issue at implementing with its implementer
// idle in the issue's pod, built before the checker, and seeds claims beside it. Its idle release
// waits two hours, past anything a case advances the clock by but the idle release's own case
// (idleMinutes), so no release takes the pod a round decides.
func newLacksRoleRig(t *testing.T, idleMinutes int, claims ...func(*lacksRoleRig) supervise.Claim) *lacksRoleRig {
	t.Helper()
	r := &lacksRoleRig{pauseDaemonRig: newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.Roles = deploymentRoles(t)
		cfg.AdmissionCap = 8
		cfg.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{IdleMinutes: idleMinutes, BackstopMinutes: 4 * 60}
	})}
	r.pods = &lacksRoleRuntime{pauseRuntime: r.rt, pods: map[string]*lacksRolePod{}}
	r.o.runtime = fakeRuntime(r.pods, r.built).runtime
	r.o.orphanSweep = 200 * time.Millisecond
	r.waitFor = r.await
	r.issue = r.pauseDaemonRig.issue(1)
	r.pod = r.pods.buildBeforeChecker(r.issue)
	seeded := []supervise.Claim{r.running(r.issue, claim.RoleImplementer, supervise.StateIdle)}
	for _, c := range claims {
		seeded = append(seeded, c(r))
	}
	r.seed(r.root(r.issue, phase.Implementing), seeded...)
	// The implementer's session has reported that it runs no background work, as its plugin
	// reports at each turn's end: a pod whose live role never reported is kept by the idle release
	// (workflow.IdleHoldUnreported).
	if _, err := r.pool.Exec(r.ctx, `update claims set activity_at = $2, activity_background = false where token = $1`,
		string(r.implementer()), r.clock.Now().UTC()); err != nil {
		t.Fatalf("record the implementer's activity report: %v", err)
	}
	// An explicit report goes to the controller only while its registered session holds the role.
	// Keep the pause rig's publisher and its take receipts; supply the missing role lookup.
	listener := newNoticeListener()
	role := r.controller()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/v1/roles/"+string(role) {
			listener.ServeHTTP(w, req)
			return
		}
		r.envoy.serve(w, req)
	}))
	t.Cleanup(server.Close)
	r.cfg.EnvoyURL = server.URL
	r.boot()
	r.controllerUp()
	listener.holds(string(role), r.claim(role).Session)
	r.envoy.hold(role)
	return r
}

// checker is the checker's claim of the rig's issue.
func (r *lacksRoleRig) checker() claim.Token { return r.token(r.issue, checkerRole) }

// implementer is the implementer's claim of the rig's issue.
func (r *lacksRoleRig) implementer() claim.Token { return r.token(r.issue, claim.RoleImplementer) }

// lacksRoleChecker is the checker's claim of the rig's issue in state, with no process and no
// session, suspended or failed by by.
func lacksRoleChecker(state supervise.ClaimState, by supervise.SuspendSource) func(*lacksRoleRig) supervise.Claim {
	return func(r *lacksRoleRig) supervise.Claim {
		return supervise.Claim{Token: r.checker(), Project: r.project, Tree: r.issue, Issue: r.issue, Role: checkerRole, Generation: 1,
			ServingGeneration: 1, State: state, SuspendedBy: by, PluginContract: api.DaemonAPIVersion()}
	}
}

// startChecker queues a start of the checker on the rig's issue with its task, as the workflow
// queues the start of a step, due now.
func (r *lacksRoleRig) startChecker() int64 {
	r.t.Helper()
	return r.enqueue(r.issue, record.SuperviseRequest{Op: "start", Tree: r.issue, Role: checkerRole, Generation: 1, Task: lacksRoleTask})
}

// operatorAnswer is what the daemon answered an operator's request on the checker: its status and
// the claim it answered with, the zero claim for a refusal, whose body the test's log carries.
func (r *lacksRoleRig) operatorAnswer(method, path string, body any) (int, api.OperatorClaim) {
	r.t.Helper()
	status, answered := r.d.request(method, path, body, true)
	var c api.OperatorClaim
	if status >= 300 {
		r.t.Logf("%s %s = %d: %s", method, path, status, answered)
		return status, c
	}
	if err := json.Unmarshal(answered, &c); err != nil {
		r.t.Fatalf("decode the answer to %s %s: %s: %v", method, path, answered, err)
	}
	return status, c
}

// startsTheChecker is the operator's request on the checker's claim, which must be answered as a
// start that waits for its pod, never refused.
func (r *lacksRoleRig) startsTheChecker(method, path string, body any) {
	r.t.Helper()
	if status, _ := r.operatorAnswer(method, path, body); status >= 300 {
		r.t.Fatalf("%s %s = %d, want the start answered as a start that waits for its pod", method, path, status)
	}
}

// lacksRoleBound is how long each wait of this test waits for what it waits for: a minute of the
// rig's sweeps, each 200 ms after the last. The pause rig's waits for the daemon wait under it too
// (pauseDaemonRig.waitFor, through await). The cases run in parallel, so a wait bounded by the
// binary's deadline alone (testwait.Eventually) that never sees its state would fail every case
// beside it at that deadline, not for a reason of its own.
const lacksRoleBound = time.Minute

// await waits for holds at most lacksRoleBound, asking it every 100 ms, and otherwise fails the
// test with what it waited for and where the checker's and the implementer's claims stand
// (standing).
func (r *lacksRoleRig) await(what string, holds func() bool) {
	r.t.Helper()
	if testwait.Holds(lacksRoleBound, 100*time.Millisecond, holds) {
		return
	}
	r.t.Fatalf("%s: not within %s; %s; %s", what, lacksRoleBound, r.standing(r.checker()), r.standing(r.implementer()))
}

// standing is where token's claim stands, for a wait that gave up: its state, its launch
// failures, its process and the pod its launch waits on, and the pods the runtime refused its
// launches for.
func (r *lacksRoleRig) standing(token claim.Token) string {
	r.t.Helper()
	refused := r.pods.refusalsOf(token)
	if sup := r.supervisor(); sup == nil {
		return fmt.Sprintf("%s has no supervisor yet, and the runtime refused its launches naming %v", token, refused)
	} else if _, found := sup.Machine(token); !found {
		return fmt.Sprintf("%s has no claim, and the runtime refused its launches naming %v", token, refused)
	}
	c := r.claim(token)
	return fmt.Sprintf("%s is %s with %d launch failures, process %+v and a wait on %+v, and the runtime refused its launches naming %v",
		token, c.State, c.Budgets.LaunchFailures, c.Locator, c.AwaitsPod, refused)
}

// wantCheckerWaits waits until the checker's claim waits for its pod's round on the rig's pod,
// moving the test clock to the turn the wake pacing gives its launch, and holds it to no charge
// and no process: the claim's wait names the pod.
func (r *lacksRoleRig) wantCheckerWaits(what string) {
	r.t.Helper()
	token := r.checker()
	r.await(what+": the checker's claim to wait on the pod", func() bool {
		if c := r.claim(token); podOf(c.AwaitsPod) == r.pod {
			return true
		}
		for _, wake := range r.state().WakesWaiting {
			if wake.Claim == token {
				r.clock.advanceTo(wake.DueAt)
			}
		}
		return false
	})
	c := r.claim(token)
	if c.Budgets.LaunchFailures != 0 || c.State != supervise.StateLaunching || c.Locator != nil {
		r.t.Fatalf("%s: the checker is %s with %d launch failures and process %+v, want it launching with no failure charged and no process",
			what, c.State, c.Budgets.LaunchFailures, c.Locator)
	}
	if refused := r.pods.refusalsOf(token); len(refused) == 0 || refused[len(refused)-1] != r.pod {
		r.t.Fatalf("%s: the runtime refused the checker's launches naming %v, want the pod %s", what, refused, r.pod)
	}
}

// wantStartWaits waits until the try of row, the checker's start, waits on the rig's pod: the
// row's last error names the pod, and the start makes no claim.
func (r *lacksRoleRig) wantStartWaits(row int64) {
	r.t.Helper()
	var last string
	r.await("the checker's start to wait on the pod", func() bool {
		if err := r.pool.QueryRow(r.ctx, `select coalesce(last_error, '') from outbox where id = $1`, row).Scan(&last); err != nil {
			r.t.Fatalf("read the checker's start: %v", err)
		}
		return strings.HasPrefix(last, pods.StartWaitsForPodPrefix)
	})
	if !strings.Contains(last, r.pod) {
		r.t.Fatalf("the checker's start waits with %q, which names no pod %s", last, r.pod)
	}
	if _, found := r.supervisor().Machine(r.checker()); found {
		r.t.Fatal("the checker's start made a claim while it waits on the pod")
	}
}

// podWaitNotices reads the listener's copy, since a receipt can remove the original outbox row
// before the test observes it.
func (r *lacksRoleRig) podWaitNotices() []pauseEnvoyPublish {
	var notices []pauseEnvoyPublish
	for _, sent := range r.envoy.publishedTo(r.controller()) {
		if sent.message == string(record.PodWaitHeldNotice)+" on "+r.issue {
			notices = append(notices, sent)
		}
	}
	return notices
}

// wantToldOnce holds the controller's notices of the rig's issue to one pod-wait-held notice, of
// the checker, naming the checker, the issue and the pod.
func (r *lacksRoleRig) wantToldOnce(what string) {
	r.t.Helper()
	notices := r.podWaitNotices()
	if len(notices) != 1 {
		r.t.Fatalf("%s: the controller was told %d pod-wait-held notices (%+v), want one", what, len(notices), notices)
	}
	key := notices[0].key
	row, createdAt, ok := record.ParseOutboxKey(key)
	if !ok || createdAt.IsZero() {
		r.t.Fatalf("%s: the controller's notice has no dated outbox key: %q", what, key)
	}
	read, found, err := store.PublishedControllerNotice(r.ctx, r.pool, r.cfg.Project, row, key, r.clock.Now())
	if err != nil || !found || read.Issue != r.issue {
		r.t.Fatalf("%s: read back notice %s of %s: issue %q, found %t, error %v", what, notices[0].key, r.issue, read.Issue, found, err)
	}
	var payload record.ControllerNotice
	if err := json.Unmarshal(read.Payload, &payload); err != nil {
		r.t.Fatalf("%s: decode the controller's notice %s: %v", what, read.Payload, err)
	}
	if payload.Kind != record.PodWaitHeldNotice || payload.Role != checkerRole {
		r.t.Errorf("%s: the notice is %s for %q, want %s for the checker", what, payload.Kind, payload.Role, record.PodWaitHeldNotice)
	}
	for _, named := range []string{string(checkerRole), r.issue, r.pod} {
		if !strings.Contains(payload.Reason, named) {
			r.t.Errorf("%s: the notice %q does not name %s", what, payload.Reason, named)
		}
	}
}

// awaitTold waits, for lacksRoleBound of sweeps, for the controller to be told of the checker's
// wait on the rig's pod, which no round ends while what holds the round back stands, and
// otherwise fails the test with where the checker's and the implementer's claims stand (standing).
func (r *lacksRoleRig) awaitTold(what string) {
	r.t.Helper()
	var sent []pauseEnvoyPublish
	if !testwait.Holds(lacksRoleBound, 100*time.Millisecond, func() bool {
		sent = r.podWaitNotices()
		return len(sent) > 0
	}) {
		_, gone := r.pods.podOf(r.issue)
		r.t.Fatalf("%s: %s of sweeps told the controller nothing of the checker's wait on %s, and the wait did not end (pod taken: %t); %s; %s",
			what, lacksRoleBound, r.pod, gone, r.standing(r.checker()), r.standing(r.implementer()))
	}
	row, ok := record.NoticeRowOfKey(sent[0].key)
	if !ok {
		r.t.Fatalf("%s: the controller's notice has no outbox key: %q", what, sent[0].key)
	}
	r.await(what+": the outbox row to finish after the controller takes its notice", func() bool {
		r.envoy.mu.Lock()
		taken := r.envoy.receipted[sent[0].key]
		r.envoy.mu.Unlock()
		return taken && r.count(`select count(*) from outbox where id = $1`, row) == 0
	})
}

// wantToldNothing holds the controller to no pod-wait-held notice of the rig's issue.
func (r *lacksRoleRig) wantToldNothing(what string) {
	r.t.Helper()
	if queued := r.count(`select count(*) from outbox where kind = $1 and issue = $2 and payload->>'kind' = $3`,
		string(record.OutboxKindControllerNotice), r.issue, string(record.PodWaitHeldNotice)); queued != 0 {
		r.t.Fatalf("%s: the daemon queued %d pod-wait-held notices, want none: a round ends the wait", what, queued)
	}
	if notices := r.podWaitNotices(); len(notices) != 0 {
		r.t.Fatalf("%s: the controller was told %+v, want nothing: a round ends the wait", what, notices)
	}
}

// awaitRound waits for the update round over the rig's pod to open on the implementer's claim,
// and holds its reasons to the checker's wait on the pod.
func (r *lacksRoleRig) awaitRound(why string) {
	r.t.Helper()
	round := supervise.PodRound(r.pod)
	var c supervise.Claim
	r.await(why+": the round over the pod to open", func() bool {
		c = r.claim(r.implementer())
		return c.UpdateRound == round
	})
	if !strings.Contains(c.UpdateReasons, "checker") || !strings.Contains(c.UpdateReasons, r.pod) || runtime.Breaks(c.UpdateReasons) {
		r.t.Fatalf("%s: the round records reasons %q, want the checker's wait on %s and no mark of a drift that breaks", why, c.UpdateReasons, r.pod)
	}
}

// replacedAtTheBound moves the test clock past the round's bound and waits for the round to
// replace the rig's pod, whose uid newLacksRoleRig records before the daemon boots. The mark that
// a replacement took the pod is temporary: the issue's next launch builds a new pod and clears it,
// so a pod of another uid shows the replacement too. An issue whose Sandbox holds no pod shows
// neither.
func (r *lacksRoleRig) replacedAtTheBound(why string) {
	r.t.Helper()
	if r.pod == "" {
		r.t.Fatalf("%s: the rig records no pod for the round to replace", why)
	}
	r.clock.advance(pauseRigPodUpdateGrace + time.Minute)
	r.await(why+": the round to replace the pod at its bound", func() bool {
		uid, gone := r.pods.podOf(r.issue)
		return uid != "" && (gone || uid != r.pod)
	})
}

// wantCheckerStarted waits for the checker's launch in a pod that runs its role and for the
// start's task to reach the claim (RequestSpawn sets Locator before RequestDeliver records
// Pending), and holds it to the pod that replaced the rig's, no launch failure charged and its
// task kept. Once a second while the checker has not launched, it makes the checker's start row
// due, moves the test clock to the turn the wake pacing gives its launch, and moves the clock a
// minute, so a waiting claim's retry runs.
func (r *lacksRoleRig) wantCheckerStarted(why string) supervise.Claim {
	r.t.Helper()
	token := r.checker()
	var c supervise.Claim
	testwait.WithinPolling(r.t, lacksRoleBound, time.Second, why+": the checker to launch in a pod that runs it", func() bool {
		if _, found := r.supervisor().Machine(token); found {
			if c = r.claim(token); c.Locator != nil {
				return c.Pending != nil
			}
		}
		if len(r.startRows(r.issue, checkerRole)) > 0 {
			r.makeDue(record.OutboxKindSupervise, r.issue)
		}
		for _, wake := range r.state().WakesWaiting {
			if wake.Claim == token {
				r.clock.advanceTo(wake.DueAt)
			}
		}
		r.clock.advance(time.Minute)
		return false
	})
	if pod := podOf(c.Locator); pod == r.pod || pod == "" {
		r.t.Fatalf("%s: the checker launched in pod %q, want the pod built in place of %s", why, pod, r.pod)
	}
	if c.Budgets.LaunchFailures != 0 || c.Pending == nil || c.Pending.Task == "" || !strings.Contains(c.Pending.Task, lacksRoleTask) {
		r.t.Fatalf("%s: the checker launched with %d launch failures holding %+v, want no failure charged and its task kept",
			why, c.Budgets.LaunchFailures, c.Pending)
	}
	return c
}

// wantNoChargedLaunch holds the daemon's log to no launch failure of the checker.
func (r *lacksRoleRig) wantNoChargedLaunch() {
	r.t.Helper()
	if failed := r.linesOf("supervise: launch failed", r.checker()); len(failed) != 0 {
		r.t.Fatalf("the checker's launches were charged as failures: %v", failed)
	}
}

// v-pod-lacks-role, whole. The settings define the checker; the issue's pod was built before it,
// with the implementer idle in it. A start of the checker comes into that pod by each path, and
// each waits, charged nothing, its wait naming the pod: the start row at its fence, a claim (an
// operator's spawn, a resume, a retry) on the pod its launch was refused for.
// Each wait is ended by the update round over the pod, which opens at once over the checker's
// wait, replaces the pod at its bound after a clean read, and the checker then starts in the pod
// built in its place, which runs every role, with the task its start carried; nobody is told,
// since the round ends the wait. The operator's spawn is answered 201, not 500, and its task goes
// to the waiting claim, which its agent is sent at its ready.
//
// Across a pause and its end: the pause stops the implementer, which holds a task its agent never
// took, so the pause owes it a launch in the pod, and the checker's start is queued while the
// pause stands. After the resume the hold of the pod stands until the implementer is ready, the
// checker's start waits on the pod, and the controller is told once that the checker waits, naming
// the pod. Once the implementer is ready, the hold ends, the round opens and replaces the pod, and
// the checker starts in a pod that runs it.
//
// After an idle release: the release read the workspace and took the pod, so the checker's start
// launches at once in a new pod, which runs it, and waits for nothing.
//
// A pod whose workspace holds work that origin does not hold: the round's read finds the work, and
// the round keeps the pod; while the decline stands, the round is held back and the controller is
// told once that the checker waits on the pod; the pod is not replaced. Once the implementer has
// pushed and run a turn, the decline ends, the round opens again, its read is clean, and the
// checker starts in a pod that runs it.
//
// The check's two controls: with the wait of a role the pod lacks made a charged launch failure
// again (supervise's launchTries charging runtime.ErrAwaitingPodRound), the case of an operator's
// spawn fails, its task dropped; with the notice of a held wait taken out (tellPauseHeldWait telling
// nothing), the case across a pause fails, since nobody is told and the wait does not end.
func TestAStartOfARoleThePodWasBuiltWithoutWaitsAndIsEndedOrToldOnEveryPath(t *testing.T) {
	t.Parallel()
	t.Run("a start row", func(t *testing.T) {
		t.Parallel()
		r := newLacksRoleRig(t, 2*60)
		row := r.startChecker()
		r.wantStartWaits(row)
		r.awaitRound("the start's wait")
		r.wantToldNothing("the round opened over the start's wait")
		r.replacedAtTheBound("the start's wait")
		r.wantCheckerStarted("the start's wait")
		r.wantNoChargedLaunch()
		if refused := r.pods.refusalsOf(r.checker()); len(refused) != 0 {
			t.Fatalf("the start launched the checker into the pod it lacks: refusals %v", refused)
		}
	})
	t.Run("an operator's spawn", func(t *testing.T) {
		t.Parallel()
		r := newLacksRoleRig(t, 2*60)
		status, answered := r.operatorAnswer(http.MethodPost, "/legion/v1/operator/claims",
			api.SpawnRequest{Tree: r.issue, Issue: r.issue, Role: checkerRole, Task: lacksRoleTask})
		if status != http.StatusCreated || answered.Pending == nil || answered.Pending.Task != lacksRoleTask {
			t.Fatalf("the operator's spawn of the checker = %d holding %+v, want 201 with its task kept: the spawn dropped its task", status, answered.Pending)
		}
		r.wantCheckerWaits("the operator's spawn")
		r.awaitRound("the spawn's wait")
		r.wantToldNothing("the round opened over the spawn's wait")
		r.replacedAtTheBound("the spawn's wait")
		started := r.wantCheckerStarted("the spawn's wait")
		r.wantNoChargedLaunch()

		// The agent of the claim the spawn made is sent the spawn's task at its ready.
		token := r.checker()
		sh := r.dialShim(lastLaunch(t, r.rt.Runtime, token).BootToken)
		r.await("the checker's shim to say hello", func() bool { return r.claim(token).State == supervise.StateShimConnected })
		const session = "ses-checker"
		r.handle(token, supervise.RequestRegister{Claim: token, Generation: started.Generation, Session: session,
			SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
		r.handle(token, supervise.RequestReady{Claim: token, Generation: started.Generation, Session: session})
		r.startTurn(sh, lacksRoleTask)
	})
	t.Run("a resume", func(t *testing.T) {
		t.Parallel()
		r := newLacksRoleRig(t, 2*60, lacksRoleChecker(supervise.StateSuspended, supervise.SuspendedByOperator))
		r.startsTheChecker(http.MethodPost, "/legion/v1/operator/claims/"+string(r.checker())+"/resume", nil)
		r.wantCheckerWaits("the operator's resume")
		r.startsTheChecker(http.MethodPost, "/legion/v1/operator/claims/"+string(r.checker())+"/deliver", api.DeliverRequest{Task: lacksRoleTask})
		r.awaitRound("the resume's wait")
		r.wantToldNothing("the round opened over the resume's wait")
		r.replacedAtTheBound("the resume's wait")
		r.wantCheckerStarted("the resume's wait")
		r.wantNoChargedLaunch()
	})
	t.Run("a retry", func(t *testing.T) {
		t.Parallel()
		r := newLacksRoleRig(t, 2*60, lacksRoleChecker(supervise.StateFailed, ""))
		r.startsTheChecker(http.MethodPost, "/legion/v1/operator/claims/"+string(r.checker())+"/retry", nil)
		r.wantCheckerWaits("the operator's retry")
		r.startsTheChecker(http.MethodPost, "/legion/v1/operator/claims/"+string(r.checker())+"/deliver", api.DeliverRequest{Task: lacksRoleTask})
		r.awaitRound("the retry's wait")
		r.wantToldNothing("the round opened over the retry's wait")
		r.replacedAtTheBound("the retry's wait")
		r.wantCheckerStarted("the retry's wait")
		r.wantNoChargedLaunch()
	})
	t.Run("across a pause and its end", func(t *testing.T) {
		t.Parallel()
		r := newLacksRoleRig(t, 2*60)
		// The implementer holds a task its agent never took, so the pause owes it a launch in the pod.
		r.deliver(r.implementer(), "Push the change.")
		r.pauseProject()
		r.awaitState(r.implementer(), supervise.StateSuspended, "the pause stops the idle implementer")
		if !r.openPodHold(r.issue) {
			t.Fatal("no pause holds the pod once the pause stopped the implementer")
		}
		row := r.startChecker()
		r.resumeProject()
		if !r.openPodHold(r.issue) {
			t.Fatal("the resume ended the pod's hold, want it standing until the implementer is ready: the pause owes it a launch in the pod")
		}
		r.wantStartWaits(row)
		r.awaitTold("the hold of the ended pause keeps the pod")
		r.awaitFullSweep()
		r.wantToldOnce("the hold of the ended pause keeps the pod")
		if _, gone := r.pods.podOf(r.issue); gone {
			t.Fatal("the pod was replaced while the hold of the ended pause stands")
		}

		// The implementer's owed launch comes up in the pod and is ready: the hold ends, and the
		// round over the checker's wait opens and replaces the pod.
		r.awaitLaunch(r.implementer(), 1)
		r.await("the implementer's launch to record its process", func() bool { return r.claim(r.implementer()).Locator != nil })
		r.ready(r.implementer())
		r.await("the hold of the pod to end at the implementer's ready", func() bool { return !r.openPodHold(r.issue) })
		r.awaitRound("the start's wait after the pause")
		r.replacedAtTheBound("the start's wait after the pause")
		r.wantCheckerStarted("the start's wait after the pause")
		r.wantNoChargedLaunch()
		r.wantToldOnce("the round that ended the wait")
	})
	t.Run("an idle release", func(t *testing.T) {
		t.Parallel()
		r := newLacksRoleRig(t, pauseRigIdleMinutes)
		r.advance(pauseRigIdleMinutes*time.Minute + time.Minute)
		if !testwait.Holds(lacksRoleBound, 100*time.Millisecond, func() bool {
			_, gone := r.pods.podOf(r.issue)
			return gone
		}) {
			kept := r.lines("idle release: the pod is kept")
			t.Fatalf("the idle release did not take the pod within %s; its last %d passes kept it: %v; %s; %s", lacksRoleBound,
				min(len(kept), 3), kept[max(0, len(kept)-3):], r.standing(r.checker()), r.standing(r.implementer()))
		}
		r.startChecker()
		r.wantCheckerStarted("the start after the idle release")
		if refused := r.pods.refusalsOf(r.checker()); len(refused) != 0 {
			t.Fatalf("after the idle release the checker's launches were refused naming %v, want none", refused)
		}
		r.wantNoChargedLaunch()
		r.wantToldNothing("after the idle release")
	})
	t.Run("a pod whose workspace holds work origin lacks", func(t *testing.T) {
		t.Parallel()
		r := newLacksRoleRig(t, 2*60)
		r.rt.ScriptWorkspaceWork(r.issue, runtime.WorkspaceWork{Changed: true, Commits: []string{"5e1f0c2a"}, Count: 1})
		row := r.startChecker()
		r.wantStartWaits(row)
		r.awaitRound("the start's wait")
		r.clock.advance(pauseRigPodUpdateGrace + time.Minute)
		r.await("the round to read the work and keep the pod", func() bool {
			return r.count(`select count(*) from idle_release_declines where issue = $1`, r.issue) > 0
		})
		r.awaitTold("the decline holds back the round")
		r.awaitFullSweep()
		r.wantToldOnce("the decline holds back the round")
		if _, gone := r.pods.podOf(r.issue); gone || r.replacedPods(r.issue) != 0 {
			t.Fatal("the pod was replaced while its workspace holds work origin does not hold")
		}

		// The implementer pushes the work in a turn: the decline ends, and the round opens again,
		// reads a clean workspace and replaces the pod.
		r.rt.ScriptWorkspaceWork(r.issue, runtime.WorkspaceWork{})
		r.clock.advance(time.Minute)
		r.handle(r.implementer(), supervise.StreamTurnStart{Claim: r.implementer()})
		r.handle(r.implementer(), supervise.StreamTurnEnd{Claim: r.implementer()})
		r.awaitRound("the start's wait once the work is pushed")
		r.replacedAtTheBound("the start's wait once the work is pushed")
		r.wantCheckerStarted("the start's wait once the work is pushed")
		r.wantNoChargedLaunch()
	})
}
