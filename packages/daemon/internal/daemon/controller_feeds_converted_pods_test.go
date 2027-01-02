package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var _ = convertedStep{
	order:   70,
	name:    "the controller deletes and restarts only the pods of its own project",
	prepare: controlPods,
	run: func(s *convertedFeeds, t *testing.T) {
		own, other := newPodProject(t, s.a), newPodProject(t, s.b)
		theControllerActsOnlyOnThePodsOfItsOwnProject(t, own, other)
	},
}.add()

func TestAPersonsLabelRemovalHoldsTheEndedArchitectThroughTheControllersRetries(t *testing.T) {
	t.Parallel()
	runConvertedSteps(t, []convertedStep{{
		order:   10,
		name:    "a person's label removal stops the issue of an architect that ended while its pod's tries were stopped",
		prepare: controlPods,
		run: func(s *convertedFeeds, t *testing.T) {
			own := newPodProject(t, s.a)
			own.aPersonsStopHoldsTheEndedArchitect(t, "label removal", func(t *testing.T) {
				if labels := own.p.rig.patch(own.key(), asPerson, map[string]any{"labels": []string{}}).Labels; len(labels) != 0 {
					t.Fatalf("Dispatch kept the labels %v on %s after a person removed them", labels, own.key())
				}
			})
		},
	}})
}

func controlPods(o *convertedOptions) {
	o.wrapping(func(project string, inner runtime.Runtime) runtime.Runtime {
		launcher, ok := inner.(taskway.Launcher)
		if !ok {
			panic(fmt.Sprintf("the runtime of %s runs no agent program: %T", project, inner))
		}
		pods := &controlledPods{Runtime: inner, Launcher: launcher, watched: map[string]*controlledPod{}, byIncarnation: map[string]*controlledPod{}}
		controlledPodsOf.Store(project, pods)
		return pods
	})
}

var controlledPodsOf sync.Map

type controlledPods struct {
	runtime.Runtime
	taskway.Launcher

	mu            sync.Mutex
	emit          func(...runtime.Observation)
	built         int
	watched       map[string]*controlledPod
	byIncarnation map[string]*controlledPod
	deletes       []string
}

type controlledPod struct {
	issue, name, uid string
	processes        []runtime.Locator
	ended            string
}

func (p *controlledPods) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := p.Runtime.Spawn(ctx, spec)
	if err == nil {
		p.place(spec.Issue, loc)
	}
	return loc, err
}

func (p *controlledPods) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := p.Runtime.Resume(ctx, prev, spec)
	if err == nil {
		p.place(spec.Issue, loc)
	}
	return loc, err
}

func (p *controlledPods) watch(issue string, running runtime.Locator, emit func(...runtime.Observation)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.emit = emit
	if _, known := p.watched[issue]; !known {
		p.watched[issue] = nil
	}
	p.placeLocked(issue, running)
}

func (p *controlledPods) place(issue string, loc runtime.Locator) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, known := p.watched[issue]; known {
		p.placeLocked(issue, loc)
	}
}

func (p *controlledPods) placeLocked(issue string, loc runtime.Locator) {
	pod := p.watched[issue]
	if pod == nil {
		p.built++
		pod = &controlledPod{issue: issue, name: fmt.Sprintf("%s-pod-%d", strings.ToLower(issue), p.built), uid: fmt.Sprintf("uid-%s-%d", strings.ToLower(issue), p.built)}
		p.watched[issue] = pod
	}
	pod.processes = append(pod.processes, loc)
	p.byIncarnation[loc.Incarnation] = pod
}

func (p *controlledPods) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	seen, err := p.Runtime.Probe(ctx, loc)
	p.mu.Lock()
	defer p.mu.Unlock()
	if pod := p.byIncarnation[loc.Incarnation]; err == nil && pod != nil && pod.ended != "" {
		seen.Kind, seen.Detail = runtime.Gone, pod.ended
	}
	return seen, err
}

func (p *controlledPods) DeleteIssuePod(_ context.Context, issue, end string) (string, error) {
	pod := p.end(issue, end)
	if pod == nil {
		return "", nil
	}
	p.mu.Lock()
	p.deletes = append(p.deletes, pod.name+": "+end)
	p.mu.Unlock()
	return pod.name, nil
}

func (p *controlledPods) end(issue, why string) *controlledPod {
	p.mu.Lock()
	defer p.mu.Unlock()
	pod := p.watched[issue]
	if pod == nil {
		return nil
	}
	pod.ended = why
	p.watched[issue] = nil
	for _, loc := range pod.processes {
		p.emit(runtime.Observation{Locator: loc, Kind: runtime.Gone, Detail: why})
	}
	return pod
}

func (p *controlledPods) live(issue string) (name, uid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pod := p.watched[issue]; pod != nil {
		return pod.name, pod.uid
	}
	return "", ""
}

func (p *controlledPods) deleted() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.deletes)
}

type podProject struct {
	t         *testing.T
	p         *convertedProject
	pods      *controlledPods
	architect claim.Token
	grant     string
}

func newPodProject(t *testing.T, p *convertedProject) *podProject {
	t.Helper()
	held, ok := controlledPodsOf.Load(p.name)
	if !ok {
		t.Fatalf("the daemon of %s runs no controlled pods", p.name)
	}
	own := &podProject{t: t, p: p, pods: held.(*controlledPods), architect: p.rig.architectToken(p.key)}
	running := p.rig.d.claim(own.architect)
	if running.Locator == nil {
		t.Fatalf("the architect of %s of %s runs nowhere: %+v", p.key, p.name, running)
	}
	own.pods.watch(p.key, *running.Locator, p.fake.Emit)
	status, body := p.rig.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{Secret: p.controllerLaunch.BootToken}, false)
	var granted api.GrantResponse
	if status != http.StatusOK || json.Unmarshal(body, &granted) != nil || granted.GrantID == "" {
		t.Fatalf("the grant of the controller of %s = %d; body %s", p.name, status, body)
	}
	own.grant = granted.GrantID
	return own
}

func (p *podProject) name() string { return p.p.name }

func (p *podProject) key() string { return p.p.key }

func (p *podProject) launches() int { return p.p.rig.launches(string(p.architect)) }

func (p *podProject) stopped() bool {
	p.t.Helper()
	stopped, err := store.ReadOnly(p.t.Context(), p.p.rig.pool, "read whether the daemon stopped starting the pod", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return record.PodTriesStopped(ctx, tx, p.key())
	})
	if err != nil {
		p.t.Fatal(err)
	}
	return stopped
}

func (p *podProject) podFailsThreeTimes(end bool) {
	p.t.Helper()
	w := &workflowRuntime{pool: p.p.rig.pool, dispatchProject: p.name(), log: quietLogger(), records: record.NewStore(),
		limits: supervise.Limits{LaunchFailures: 3}, life: p.t.Context()}
	failures := &podFailures{}
	failures.workflow.Store(w)
	at := time.Now().UTC()
	name, uid := p.pods.live(p.key())
	for n := range 3 {
		f := runtime.PodFailure{Issue: p.key(), Claim: p.architect, Pod: name, PodUID: uid, Node: "node-a",
			At: at.Add(time.Duration(n) * time.Millisecond), Created: at.Add(-time.Second), WaitedIn: fmt.Sprintf("start-%d", n),
			Cause: "the agent did not start in the pod"}
		if uid == "" {
			f.Pod, f.PodUID = fmt.Sprintf("%s-failed-%d", strings.ToLower(p.key()), n), fmt.Sprintf("uid-%s-failed-%d", strings.ToLower(p.key()), n)
		}
		if err := failures.failed(p.t.Context(), f); err != nil {
			p.t.Fatal(err)
		}
	}
	testwait.Eventually(p.t, "the daemon of "+p.name()+" to stop starting the pod of "+p.key(), p.stopped)
	if end && uid != "" {
		before := time.Now()
		p.pods.end(p.key(), "the pod stopped answering, so the runtime ended it")
		testwait.Eventually(p.t, "the daemon of "+p.name()+" to see the architect of "+p.key()+" end with its pod", p.endSeenAfter(before))
	}
}

func (p *podProject) endSeenAfter(before time.Time) func() bool {
	return func() bool {
		c := p.p.rig.d.claim(p.architect)
		return c.LastDeathAt != nil && c.LastDeathAt.After(before)
	}
}

func (p *podProject) startsAgainWithin(within time.Duration, launchesBefore int) bool {
	p.t.Helper()
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if p.launches() <= launchesBefore {
			continue
		}
		var spec runtime.SpawnSpec
		seen := 0
		for _, call := range p.p.fake.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == p.architect {
				if seen++; seen > launchesBefore {
					spec = call.Spec
					break
				}
			}
		}
		testwait.Eventually(p.t, "the new architect process of "+p.key()+" to be the daemon's", func() bool {
			return p.p.rig.d.claim(p.architect).Generation == spec.Generation
		})
		session, secret := registerLaunch(p.t, p.p.rig.d, spec)
		p.p.rig.architects[p.key()] = rigArchitect{launch: spec, session: session, secret: secret}
		p.p.rig.ready(p.key())
		return true
	}
	return false
}

type controllerAnswer struct {
	status int
	body   []byte
}

func (a controllerAnswer) code() string {
	var failure api.Failure
	_ = json.Unmarshal(a.body, &failure)
	return failure.Code
}

func (p *podProject) order(path string, body any) controllerAnswer {
	p.t.Helper()
	status, answer := p.p.rig.d.request(http.MethodPost, path, body, false)
	return controllerAnswer{status: status, body: bytes.TrimSpace(answer)}
}

func (p *controlledPods) endOf(name string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pod := range p.byIncarnation {
		if pod.name == name {
			return pod.ended
		}
	}
	return ""
}

func (p *podProject) startsNothingWhileEnded(t *testing.T, endedPod string, endedAfter time.Time, launchesBefore int) {
	t.Helper()
	died := p.p.rig.d.claim(p.architect).LastDeathAt
	if died == nil || !died.After(endedAfter) || p.pods.endOf(endedPod) == "" || p.launches() != launchesBefore {
		t.Fatalf("the daemon of %s shows the last death of the architect of %s at %v, though its pod %s ended %q after %s, and started %d new processes of it; "+
			"want that end shown, its pod ended and no new process before the controller's order",
			p.name(), p.key(), died, endedPod, p.pods.endOf(endedPod), endedAfter, p.launches()-launchesBefore)
	}
}

func (p *podProject) startedOnceAfterItsPodEnded(t *testing.T, endedPod string, endedGeneration uint64, launchesBefore int, after string) {
	t.Helper()
	if testwait.Holds(secondStartShowsWithin, 50*time.Millisecond, func() bool { return p.launches() > launchesBefore+1 }) || p.launches() != launchesBefore+1 {
		t.Errorf("%s the daemon of %s started %d architect processes of %s, want exactly one", after, p.name(), p.launches()-launchesBefore, p.key())
	}
	started := p.p.rig.architects[p.key()].launch.Generation
	runsIn, _ := p.pods.live(p.key())
	if end := p.pods.endOf(endedPod); end == "" || runsIn == "" || runsIn == endedPod || started <= endedGeneration {
		t.Errorf("%s the old architect process of %s, of generation %d, ran in pod %s, which ended %q; the new one is of generation %d and runs in pod %q; "+
			"want the old pod ended, then a later generation in a new pod", after, p.key(), endedGeneration, endedPod, end, started, runsIn)
	}
}

const endedArchitectStartsWithin = 10 * time.Second

const secondStartShowsWithin = time.Second

const stoppedArchitectStaysWithin = 3 * time.Second

func theControllerActsOnlyOnThePodsOfItsOwnProject(t *testing.T, own, other *podProject) {
	t.Helper()
	otherPod, otherUID := other.pods.live(other.key())
	otherLaunches := other.launches()
	other.podFailsThreeTimes(false)
	otherStays := func(t *testing.T, when string) {
		t.Helper()
		name, uid := other.pods.live(other.key())
		if !other.stopped() || name != otherPod || uid != otherUID || len(other.pods.deleted()) != 0 || other.launches() != otherLaunches {
			t.Fatalf("%s: the issue %s of %s is stopped %t, runs in pod %q (UID %q), had pods deleted %q and %d launches of its architect; "+
				"want its stop, its pod %q (UID %q), no delete and %d launches",
				when, other.key(), other.name(), other.stopped(), name, uid, other.pods.deleted(), other.launches(), otherPod, otherUID, otherLaunches)
		}
	}
	own.podFailsThreeTimes(false)

	t.Run("the other project's issue is refused through the own daemon", func(t *testing.T) {
		deleteOther := own.order("/legion/v1/issues/pod-delete", api.PodDeleteRequest{GrantID: own.grant, Issue: other.key(), Reason: "its node is gone"})
		if deleteOther.status != http.StatusNotFound || deleteOther.code() != "NO_POD" || !strings.Contains(string(deleteOther.body), "another project") {
			t.Errorf("the controller of %s deleting the pod of %s of %s through its own daemon = %d %s, want 404 NO_POD for an issue of another project",
				own.name(), other.key(), other.name(), deleteOther.status, deleteOther.body)
		}
		otherStays(t, "after the controller of "+own.name()+" asked its daemon to delete the pod of "+other.key())
		var retried api.IssueRetryResponse
		retryOther := own.order("/legion/v1/issues/retry", api.IssueRetryRequest{GrantID: own.grant, Issue: other.key()})
		if retryOther.status != http.StatusOK || json.Unmarshal(retryOther.body, &retried) != nil || len(retried.Issues) != 0 {
			t.Errorf("the controller of %s restarting the stopped issue %s of %s through its own daemon = %d %s, want 200 naming no issue",
				own.name(), other.key(), other.name(), retryOther.status, retryOther.body)
		}
		otherStays(t, "after the controller of "+own.name()+" asked its daemon to restart the agents of "+other.key())
		agentOther := own.order("/legion/v1/agents/retry", api.ClaimRequest{GrantID: own.grant, Claim: string(other.architect)})
		if agentOther.status != http.StatusNotFound || agentOther.code() != "NO_CLAIM" {
			t.Errorf("the controller of %s restarting the architect %s of %s through its own daemon = %d %s, want 404 NO_CLAIM",
				own.name(), other.architect, other.name(), agentOther.status, agentOther.body)
		}
		otherStays(t, "after the controller of "+own.name()+" asked its daemon to restart the architect of "+other.key())
	})

	t.Run("the own grant is refused at the other project's daemon", func(t *testing.T) {
		for _, order := range []struct {
			path string
			body any
		}{
			{"/legion/v1/issues/pod-delete", api.PodDeleteRequest{GrantID: own.grant, Issue: other.key(), Reason: "its node is gone"}},
			{"/legion/v1/issues/retry", api.IssueRetryRequest{GrantID: own.grant, Issue: other.key()}},
			{"/legion/v1/agents/retry", api.ClaimRequest{GrantID: own.grant, Claim: string(other.architect)}},
		} {
			if answer := other.order(order.path, order.body); answer.status < 400 || answer.status >= 500 {
				t.Errorf("the grant of the controller of %s at the daemon of %s on %s = %d %s, want a refusal", own.name(), other.name(), order.path, answer.status, answer.body)
			}
			otherStays(t, "after the grant of the controller of "+own.name()+" was given at the daemon of "+other.name()+" on "+order.path)
		}
	})

	ownPod, _ := own.pods.live(own.key())
	deletedGeneration := own.p.rig.d.claim(own.architect).Generation
	launchesBeforeDelete := own.launches()
	t.Run("the own pod is deleted and its stop ends", func(t *testing.T) {
		var deleted api.PodDeleteResponse
		deleteOwn := own.order("/legion/v1/issues/pod-delete", api.PodDeleteRequest{GrantID: own.grant, Issue: own.key(), Reason: "its node is gone"})
		if deleteOwn.status != http.StatusOK || json.Unmarshal(deleteOwn.body, &deleted) != nil || deleted.Pod != ownPod || !deleted.TriesGoOn {
			t.Fatalf("the controller of %s deleting the pod of its stopped issue %s = %d %s, want 200 naming pod %s and the tries going on",
				own.name(), own.key(), deleteOwn.status, deleteOwn.body, ownPod)
		}
		if got := own.pods.deleted(); len(got) != 1 || !strings.HasPrefix(got[0], ownPod+": ") || own.stopped() {
			t.Fatalf("the pods of %s that the runtime deleted are %q and the stop of %s stands %t, want %s alone and no stop", own.name(), got, own.key(), own.stopped(), ownPod)
		}
	})

	t.Run("the ended architect starts again after the delete of its pod", func(t *testing.T) {
		if !own.startsAgainWithin(endedArchitectStartsWithin, launchesBeforeDelete) {
			t.Fatalf("the daemon of %s started no new architect process of %s within %s after its controller deleted the stopped pod %s of it",
				own.name(), own.key(), endedArchitectStartsWithin, ownPod)
		}
	})

	t.Run("one new architect process starts after the delete, and only after its old pod ended", func(t *testing.T) {
		own.startedOnceAfterItsPodEnded(t, ownPod, deletedGeneration, launchesBeforeDelete, "after the controller of "+own.name()+" deleted the pod of "+own.key()+",")
	})

	retriedPod, _ := own.pods.live(own.key())
	retriedGeneration := own.p.rig.d.claim(own.architect).Generation
	retriedEndAfter := time.Now()
	own.podFailsThreeTimes(true)
	launchesBeforeRetry := own.launches()
	t.Run("the ended architect starts nothing before the controller's retry of its issue", func(t *testing.T) {
		own.startsNothingWhileEnded(t, retriedPod, retriedEndAfter, launchesBeforeRetry)
	})

	t.Run("the own stopped issue goes on after the controller's retry", func(t *testing.T) {
		var retried api.IssueRetryResponse
		retryOwn := own.order("/legion/v1/issues/retry", api.IssueRetryRequest{GrantID: own.grant, Issue: own.key()})
		if retryOwn.status != http.StatusOK || json.Unmarshal(retryOwn.body, &retried) != nil || !slices.Equal(retried.Issues, []string{own.key()}) || own.stopped() {
			t.Fatalf("the controller of %s restarting its stopped issue %s = %d %s with the stop standing %t, want 200 naming %s and no stop",
				own.name(), own.key(), retryOwn.status, retryOwn.body, own.stopped(), own.key())
		}
	})

	t.Run("the ended architect starts again after the controller's own retry", func(t *testing.T) {
		if !own.startsAgainWithin(endedArchitectStartsWithin, launchesBeforeRetry) {
			t.Fatalf("the daemon of %s started no new architect process of %s within %s after its controller let the stopped issue go on",
				own.name(), own.key(), endedArchitectStartsWithin)
		}
	})

	t.Run("one new architect process starts after the controller's retry of its issue, and only after its old pod ended", func(t *testing.T) {
		own.startedOnceAfterItsPodEnded(t, retriedPod, retriedGeneration, launchesBeforeRetry, "after the controller of "+own.name()+" retried its issue "+own.key()+",")
	})

	agentPod, _ := own.pods.live(own.key())
	agentGeneration := own.p.rig.d.claim(own.architect).Generation
	agentEndAfter := time.Now()
	own.podFailsThreeTimes(true)
	launchesBeforeAgentRetry := own.launches()
	t.Run("the ended architect starts nothing before the controller's retry of it", func(t *testing.T) {
		own.startsNothingWhileEnded(t, agentPod, agentEndAfter, launchesBeforeAgentRetry)
	})

	t.Run("the controller's retry of its ended architect ends the stop", func(t *testing.T) {
		retryAgent := own.order("/legion/v1/agents/retry", api.ClaimRequest{GrantID: own.grant, Claim: string(own.architect)})
		if retryAgent.status < 200 || retryAgent.status >= 300 || own.stopped() {
			t.Fatalf("the controller of %s restarting the ended architect %s of its stopped issue %s = %d %s with the stop standing %t, want 2xx and no stop",
				own.name(), own.architect, own.key(), retryAgent.status, retryAgent.body, own.stopped())
		}
	})

	t.Run("the ended architect starts again after the controller's retry of it", func(t *testing.T) {
		if !own.startsAgainWithin(endedArchitectStartsWithin, launchesBeforeAgentRetry) {
			t.Fatalf("the daemon of %s started no new architect process of %s within %s after its controller retried the ended architect %s",
				own.name(), own.key(), endedArchitectStartsWithin, own.architect)
		}
	})

	t.Run("one new architect process starts after the controller's retry of it, and only after its old pod ended", func(t *testing.T) {
		own.startedOnceAfterItsPodEnded(t, agentPod, agentGeneration, launchesBeforeAgentRetry, "after the controller of "+own.name()+" retried the architect "+string(own.architect)+",")
	})

	t.Run("a retry of each stopped issue names none of the other project", func(t *testing.T) {
		var retried api.IssueRetryResponse
		retryAll := own.order("/legion/v1/issues/retry", api.IssueRetryRequest{GrantID: own.grant, All: true})
		if retryAll.status != http.StatusOK || json.Unmarshal(retryAll.body, &retried) != nil || len(retried.Issues) != 0 {
			t.Errorf("the controller of %s restarting each stopped issue of its project = %d %s, want 200 naming none, since only %s of %s is stopped",
				own.name(), retryAll.status, retryAll.body, other.key(), other.name())
		}
		otherStays(t, "after the retry of each stopped issue of "+own.name())
	})

	t.Run("the other controller's own retry ends its stop", func(t *testing.T) {
		var retried api.IssueRetryResponse
		retryOwnOther := other.order("/legion/v1/issues/retry", api.IssueRetryRequest{GrantID: other.grant, Issue: other.key()})
		if retryOwnOther.status != http.StatusOK || json.Unmarshal(retryOwnOther.body, &retried) != nil || !slices.Equal(retried.Issues, []string{other.key()}) || other.stopped() {
			t.Errorf("the controller of %s restarting its stopped issue %s = %d %s with the stop standing %t, want 200 naming %s and no stop",
				other.name(), other.key(), retryOwnOther.status, retryOwnOther.body, other.stopped(), other.key())
		}
	})

	own.aPersonsStopHoldsTheEndedArchitect(t, "Backlog move", func(*testing.T) { own.p.rig.setStatus(own.key(), "backlog") })
}

func (p *podProject) aPersonsStopHoldsTheEndedArchitect(t *testing.T, stop string, move func(*testing.T)) {
	t.Helper()
	p.podFailsThreeTimes(true)
	launchesBefore := p.launches()
	t.Run("a person's "+stop+" stops the own issue and queues its ended architect", func(t *testing.T) {
		move(t)
		queued := string(api.ClaimWordOf(supervise.StateQueued))
		testwait.Eventually(t, "the daemon of "+p.name()+" to record the person's stop of "+p.key()+" and show its architect "+queued, func() bool {
			return p.p.rig.record(p.key()).StoppedBy == p.key() && p.p.rig.d.claim(p.architect).State == queued
		})
	})

	t.Run("no architect starts after the "+stop+", though the controller retries the issue and the architect", func(t *testing.T) {
		for _, order := range []struct {
			path string
			body any
		}{
			{"/legion/v1/issues/retry", api.IssueRetryRequest{GrantID: p.grant, Issue: p.key()}},
			{"/legion/v1/agents/retry", api.ClaimRequest{GrantID: p.grant, Claim: string(p.architect)}},
		} {
			if answer := p.order(order.path, order.body); answer.status >= 500 {
				t.Errorf("the controller of %s on %s after the person's %s of %s = %d %s, want an answer that is no server failure",
					p.name(), order.path, stop, p.key(), answer.status, answer.body)
			}
		}
		if p.startsAgainWithin(stoppedArchitectStaysWithin, launchesBefore) {
			t.Errorf("the daemon of %s started %d architect processes of %s after a person's %s and its controller's retries, want none within %s",
				p.name(), p.launches()-launchesBefore, p.key(), stop, stoppedArchitectStaysWithin)
		}
	})
}
