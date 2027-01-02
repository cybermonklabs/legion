package actors

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// The route serves an operator's request only for a live actor of the daemon's own project: the
// actor its owner record holds, in the project's atespace, and not intended deleted.
func TestTheOperatorRouteFindsOnlyTheDaemonsOwnLiveActors(t *testing.T) {
	t.Parallel()
	g, owner, _ := spawned(t)
	if err := g.r.Owned(g.ctx, owner.Atespace, owner.UID); err != nil {
		t.Fatalf("Owned of the issue's actor = %v, want nil", err)
	}
	for name, ref := range map[string][2]string{
		"an actor of another project's atespace": {"legion-bet", owner.UID},
		"a UID the daemon holds no record of":    {owner.Atespace, "0b1c2d3e-4f50-4a6b-8c7d-9e0f1a2b3c4d"},
	} {
		if err := g.r.Owned(g.ctx, ref[0], ref[1]); !errors.Is(err, actorrequests.ErrNotOwned) {
			t.Errorf("Owned of %s = %v, want ErrNotOwned", name, err)
		}
	}
	if _, err := g.owners.MarkDeleting(g.ctx, owner.UID, owner.Revision, DeleteRescued); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Owned(g.ctx, owner.Atespace, owner.UID); !errors.Is(err, actorrequests.ErrNotOwned) {
		t.Errorf("Owned of an actor intended deleted = %v, want ErrNotOwned", err)
	}
}

// An admitted suspend suspends the actor at Agent Substrate; an admitted resume resumes it and waits
// for its launcher; a move and a return are refused, since a Legion actor holds no session; a
// request with a body is a bad request.
func TestAnAdmittedSuspendAndResumeActOnTheActor(t *testing.T) {
	t.Parallel()
	g, owner, _ := spawned(t)
	got, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, nil)
	if err != nil || got != (Outcome{Actor: owner.Name, UID: owner.UID, State: "SUSPENDED"}) {
		t.Fatalf("Serve(suspend) = %+v, %v, want the actor SUSPENDED", got, err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateSuspended {
		t.Fatalf("Agent Substrate's actor after the suspend = %+v (held %t), want SUSPENDED", actor, held)
	}
	// The fake launcher's link outlives the fake process; a real launcher's ends with its actor.
	if link := g.r.links.Link(owner.UID, owner.UID); link != nil {
		link.Close()
	}
	g.mu.Lock()
	g.launched[owner.UID] = false
	g.mu.Unlock()

	got, err = g.r.Serve(g.ctx, actorrequests.OpResume, owner.Atespace, owner.UID, nil)
	if err != nil || got != (Outcome{Actor: owner.Name, UID: owner.UID, State: "RUNNING"}) {
		t.Fatalf("Serve(resume) = %+v, %v, want the actor RUNNING", got, err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateRunning {
		t.Fatalf("Agent Substrate's actor after the resume = %+v (held %t), want RUNNING", actor, held)
	}
	if link := g.r.links.Link(owner.UID, owner.UID); link == nil || link.Closed() {
		t.Fatal("the resumed actor has no launcher link")
	}

	for _, op := range []actorrequests.Op{actorrequests.OpMove, actorrequests.OpReturn} {
		if _, err := g.r.Serve(g.ctx, op, owner.Atespace, owner.UID, nil); !errors.Is(err, actorrequests.ErrRefused) {
			t.Errorf("Serve(%s) = %v, want ErrRefused", op, err)
		}
	}
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, json.RawMessage(`{"hold":true}`)); !errors.Is(err, actorrequests.ErrBadRequest) {
		t.Errorf("Serve(suspend) with a body = %v, want ErrBadRequest", err)
	}
}

type claimSpy struct {
	mu   sync.Mutex
	asks []actorrequests.ClaimRequest
}

func (c *claimSpy) Issue(_ context.Context, req actorrequests.ClaimRequest) (actorrequests.IssuedClaim, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asks = append(c.asks, req)
	return actorrequests.IssuedClaim{ActorUID: req.ActorUID, ExternalVolumeUID: "5e6f7a8b-9c0d-4e1f-a2b3-c4d5e6f7a8b9", Namespace: actorrequests.RescueNamespace,
		ClaimName: "actor-" + req.ActorUID, ClaimUID: "11111111-2222-4333-8444-555555555555", VolumeName: actorrequests.RescueNamespace + "-" + req.ActorUID, ReadOnly: true}, nil
}

// podSpy is the rescue's pod removal: it answers whether each pod is gone as gone says.
type podSpy struct {
	mu      sync.Mutex
	gone    bool
	removed []string
}

func (p *podSpy) remove(_ context.Context, pod string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.removed = append(p.removed, pod)
	return p.gone, nil
}

// lateAPI is a fake Kubernetes API of the rescue pods whose create the API server's own timeout ends
// (504 Timeout), and which commits the pod after it answered, within that timeout, as an API server
// whose write to its store was already on its way does. It deletes a pod that is there, and
// answers NotFound for one that is not.
type lateAPI struct {
	kube        *fake.Clientset
	commitAfter time.Duration

	mu        sync.Mutex
	present   map[string]bool
	committed map[string]chan struct{}
}

func newLateAPI(commitAfter time.Duration) *lateAPI {
	api := &lateAPI{kube: fake.NewClientset(), commitAfter: commitAfter, present: map[string]bool{}, committed: map[string]chan struct{}{}}
	notFound := func(name string) error { return apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, name) }
	api.kube.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		pod := action.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		api.commitLate(pod.Name)
		return true, nil, apierrors.NewTimeoutError("request did not complete within the allotted timeout", 0)
	})
	api.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		name := action.(k8stesting.GetAction).GetName()
		api.mu.Lock()
		defer api.mu.Unlock()
		if !api.present[name] {
			return true, nil, notFound(name)
		}
		return true, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: actorrequests.RescueNamespace, Name: name}}, nil
	})
	api.kube.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		name := action.(k8stesting.DeleteAction).GetName()
		api.mu.Lock()
		defer api.mu.Unlock()
		if !api.present[name] {
			return true, nil, notFound(name)
		}
		delete(api.present, name)
		return true, nil, nil
	})
	return api
}

// commitLate commits the pod name commitAfter from now, as a create of it that got no answer.
func (a *lateAPI) commitLate(name string) {
	committed := make(chan struct{})
	a.mu.Lock()
	a.committed[name] = committed
	a.mu.Unlock()
	time.AfterFunc(a.commitAfter, func() {
		a.mu.Lock()
		a.present[name] = true
		a.mu.Unlock()
		close(committed)
	})
}

// afterCommit waits until the late create of name has committed, and says whether the pod is still there.
func (a *lateAPI) afterCommit(t *testing.T, name string) bool {
	t.Helper()
	a.mu.Lock()
	committed := a.committed[name]
	a.mu.Unlock()
	if committed == nil {
		t.Fatalf("no create of the rescue pod %s was sent", name)
	}
	select {
	case <-committed:
	case <-time.After(10 * time.Second):
		t.Fatalf("the late create of the rescue pod %s did not commit", name)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.present[name]
}

// The review's round-2 defect 4: a rescue pod's create that got no answer may still commit, so the
// record keeps the rescue until a NotFound read taken once no create can commit confirms the pod
// absent. The fake API ends each create with its own timeout (504) and commits the pod half a
// create timeout later. The rescue's copy fails with actorrequests.ErrRescuePodMayRemain; the rescue
// waits out the create, then deletes the pod that committed and ends the rescue. A daemon that did
// not run the rescue, as after a restart, counts from the time the record took it: its resume
// waits out a create that the daemon before it sent, then deletes that pod and resumes the actor.
// The control ends the rescue on the first NotFound: the rescue and the resume end at once, and the
// late pod, which may mount the work volume, stays.
func TestARescueWhoseCreateGotNoAnswerEndsOnlyOnceNoCreateCanCommit(t *testing.T) {
	t.Parallel()
	const createTimeout = time.Second
	const image = "us-docker.pkg.dev/theorem/copy@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	api := newLateAPI(createTimeout / 2)
	pods := api.kube.CoreV1().Pods(actorrequests.RescueNamespace)
	var copiedBy []string
	g := newRig(t, func(o *Options) {
		o.Rescue = &Rescue{Claims: &claimSpy{}, CreateTimeout: createTimeout,
			Placements: actorrequests.Placements{"local": {NodeSelector: map[string]string{"ate.theorem.dev/worker-class": "local"}}},
			Copy: func(ctx context.Context, claim actorrequests.IssuedClaim, pod string, placement actorrequests.Placement, sendBy time.Time, out io.Writer) error {
				copiedBy = append(copiedBy, pod)
				return actorrequests.CopyClaim(ctx, pods, func(context.Context, string, string, []string, io.Writer) error {
					return errors.New("the copy ran, although the pod's create got no answer")
				}, claim, pod, image, placement, sendBy, out)
			},
			RemovePod: func(ctx context.Context, pod string) (bool, error) { return actorrequests.RemovePod(ctx, pods, pod) },
		}
	})
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, nil); err != nil {
		t.Fatal(err)
	}
	result, err := g.r.Serve(g.ctx, actorrequests.OpRescue, owner.Atespace, owner.UID, nil)
	if err != nil {
		t.Fatal(err)
	}
	stream, ok := result.(actorrequests.StreamResult)
	if !ok {
		t.Fatalf("Serve(rescue) = %T, want a StreamResult", result)
	}
	if err := stream(io.Discard); !errors.Is(err, actorrequests.ErrRescuePodMayRemain) {
		t.Fatalf("a rescue whose pod's create got no answer = %v, want actorrequests.ErrRescuePodMayRemain", err)
	}
	if len(copiedBy) != 1 {
		t.Fatalf("the rescue copied through the pods %q, want one", copiedBy)
	}
	if api.afterCommit(t, copiedBy[0]) {
		t.Errorf("the rescue pod %s, whose create committed after it got no answer, is still there after the rescue ended", copiedBy[0])
	}
	if sleep := g.owners.sleepOf(owner.UID); !sleep.Suspended || sleep.Transition != "" || sleep.Phase != "" {
		t.Fatalf("the record holds %+v after the rescue, want the actor suspended with the rescue ended", sleep)
	}

	// A daemon that did not run the rescue: the record took it now, and its pod's create, which the daemon before
	// the restart sent, commits late.
	const before = "rescue-before-restart"
	g.owners.setSleep(owner.UID, Sleep{Suspended: true, Transition: rescueTransition(before), Phase: SleepRescuing})
	api.commitLate(before)
	if _, err := g.r.Serve(g.ctx, actorrequests.OpResume, owner.Atespace, owner.UID, nil); err != nil {
		t.Fatalf("a resume once the rescue pod's create can no longer commit = %v, want the pod removed and the actor resumed", err)
	}
	if api.afterCommit(t, before) {
		t.Errorf("the rescue pod %s, whose create the daemon before a restart sent and which committed late, is still there after the actor resumed", before)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateRunning {
		t.Fatalf("Agent Substrate's actor after the rescue ended = %+v (held %t), want it RUNNING", actor, held)
	}
}

func (p *podSpy) answer(gone bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gone = gone
}

// An admitted rescue copies a suspended actor's work out through the read-only claim that the
// claim writer issues for the work volume that the actor's record holds from Agent Substrate's last
// lifecycle answer, and holds the actor's key lock during the copy, so no spawn resumes the actor.
// It refuses an actor that runs, and a daemon with no rescue set up. The copy's pod takes the
// placement of the worker class of the worker pool that the record holds from Agent Substrate's
// lifecycle answers, also once the actor is suspended; a record with no pool, or a pool of no class
// with a placement, refuses the rescue before any claim. Until the rescue pod's removal is
// confirmed, the record holds the rescue, and neither a resume nor a spawn resumes the actor.
//
// Controls: a record that holds no volume refuses the rescue although Agent Substrate lists one, so
// the rescue reads the record and not the actor; and once the pod is gone, the resume goes on.
func TestAnAdmittedRescueCopiesASuspendedActorsWorkUnderItsLock(t *testing.T) {
	t.Parallel()
	claims := &claimSpy{}
	pods := &podSpy{}
	var lockHeld bool
	var copiedBy []string
	var placedAt []actorrequests.Placement
	// atefake's one worker, local, is of the pool local.
	local := actorrequests.Placement{NodeSelector: map[string]string{"ate.theorem.dev/worker-class": "local"}}
	mvm8g := actorrequests.Placement{NodeSelector: map[string]string{"ate.theorem.dev/worker-class": "mvm-8g"}}
	var g *rig
	g = newRig(t, func(o *Options) {
		placements := actorrequests.Placements{"local": local, "mvm-8g": mvm8g}
		o.Rescue = &Rescue{Claims: claims, RemovePod: pods.remove, Placements: placements, Copy: func(_ context.Context, claim actorrequests.IssuedClaim, pod string,
			placement actorrequests.Placement, _ time.Time, out io.Writer) error {
			held, _ := g.r.keys.Load(testIssue)
			if mu, ok := held.(*sync.Mutex); ok && !mu.TryLock() {
				lockHeld = true
			} else if ok {
				mu.Unlock()
			}
			copiedBy = append(copiedBy, pod)
			placedAt = append(placedAt, placement)
			_, err := io.WriteString(out, "archive of "+claim.ClaimName)
			return err
		}}
	})
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	rescue := func() (string, error) {
		result, err := g.r.Serve(g.ctx, actorrequests.OpRescue, owner.Atespace, owner.UID, nil)
		if err != nil {
			return "", err
		}
		stream, ok := result.(actorrequests.StreamResult)
		if !ok {
			t.Fatalf("Serve(rescue) = %T, want a StreamResult", result)
		}
		var out bytes.Buffer
		err = stream(&out)
		return out.String(), err
	}
	if _, err := rescue(); !errors.Is(err, actorrequests.ErrRefused) || !strings.Contains(err.Error(), "RUNNING") {
		t.Fatalf("a rescue of an actor that runs = %v, want ErrRefused naming RUNNING", err)
	}
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, nil); err != nil {
		t.Fatal(err)
	}
	actor, _ := g.actorState(owner)
	recorded := g.owner(testIssue)
	if len(recorded.Volumes) != 1 || !slices.Equal(recorded.Volumes, actor.Volumes) {
		t.Fatalf("the record holds the volumes %q, want the one that Agent Substrate answered, %q", recorded.Volumes, actor.Volumes)
	}
	if recorded.WorkerPool != "local" {
		t.Fatalf("the record of the suspended actor holds the worker pool %q, want local, of the worker it ran on", recorded.WorkerPool)
	}

	for pool, want := range map[string]string{"": "holds no worker pool", "default-pool": "of none of the worker classes"} {
		g.owners.setWorkerPool(owner.UID, pool)
		if _, err := rescue(); !errors.Is(err, actorrequests.ErrRefused) || !strings.Contains(err.Error(), want) {
			t.Fatalf("a rescue of an actor whose record holds the worker pool %q = %v, want ErrRefused naming %q", pool, err, want)
		}
	}
	if len(claims.asks) != 0 || len(copiedBy) != 0 {
		t.Fatalf("the refused rescues asked for the claims %+v and copied in %q, want neither", claims.asks, copiedBy)
	}
	g.owners.setWorkerPool(owner.UID, recorded.WorkerPool)

	g.owners.setVolumes(owner.UID, nil)
	if _, err := rescue(); !errors.Is(err, actorrequests.ErrRefused) || !strings.Contains(err.Error(), "holds 0 work volumes") {
		t.Fatalf("control: a rescue of an actor whose record holds no volume = %v, want ErrRefused naming the record's 0 volumes", err)
	}
	g.owners.setVolumes(owner.UID, recorded.Volumes)

	out, err := rescue()
	if err == nil || !strings.Contains(err.Error(), "waits for the removal of the rescue pod") {
		t.Fatalf("a rescue whose pod is not yet removed = %q, %v, want the wait for its removal", out, err)
	}
	if out != "archive of actor-"+owner.UID {
		t.Fatalf("the rescue wrote %q, want the archive of its claim", out)
	}
	if !lockHeld {
		t.Error("the copy ran without the actor's key lock held: a spawn could resume the actor during the rescue")
	}
	want := actorrequests.ClaimRequest{ActorUID: owner.UID, Atespace: owner.Atespace, ActorName: owner.Name, ExternalVolume: recorded.Volumes[0],
		Purpose: actorrequests.ClaimRescue}
	if len(claims.asks) != 1 || claims.asks[0] != want {
		t.Errorf("the claim writer was asked %+v, want once %+v", claims.asks, want)
	}
	if len(copiedBy) != 1 || !slices.Contains(pods.removed, copiedBy[0]) {
		t.Fatalf("the copy ran in the pods %q and the removal asked for %q, want the removal of the copy's pod", copiedBy, pods.removed)
	}
	if len(placedAt) != 1 || !maps.Equal(placedAt[0].NodeSelector, local.NodeSelector) {
		t.Fatalf("the copy's pod was placed at %+v, want once the placement of the worker class local, %+v", placedAt, local)
	}
	if sleep := g.owners.sleepOf(owner.UID); sleep.Phase != SleepRescuing || sleep.Transition != rescueTransition(copiedBy[0]) || !sleep.Suspended {
		t.Fatalf("the record holds %+v after the rescue, want the rescue of the pod %s", sleep, copiedBy[0])
	}

	if _, err := g.r.Serve(g.ctx, actorrequests.OpResume, owner.Atespace, owner.UID, nil); err == nil || !strings.Contains(err.Error(), copiedBy[0]) {
		t.Fatalf("a resume while the rescue pod may remain = %v, want the wait for the pod %s", err, copiedBy[0])
	}
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 2)); err == nil || !strings.Contains(err.Error(), copiedBy[0]) {
		t.Fatalf("a spawn while the rescue pod may remain = %v, want the wait for the pod %s", err, copiedBy[0])
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateSuspended {
		t.Fatalf("Agent Substrate's actor while the rescue pod may remain = %+v (held %t), want it SUSPENDED", actor, held)
	}

	pods.answer(true)
	if _, err := g.r.Serve(g.ctx, actorrequests.OpResume, owner.Atespace, owner.UID, nil); err != nil {
		t.Fatalf("control: a resume once the rescue pod is gone = %v, want the actor resumed", err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateRunning {
		t.Fatalf("Agent Substrate's actor after the rescue ended = %+v (held %t), want it RUNNING", actor, held)
	}

	plain, other, _ := spawned(t)
	if _, err := plain.r.Serve(plain.ctx, actorrequests.OpRescue, other.Atespace, other.UID, nil); !errors.Is(err, actorrequests.ErrRefused) {
		t.Errorf("a rescue by a daemon with no rescue set up = %v, want ErrRefused", err)
	}
}

// An operator's suspend of an issue actor is refused while an agent in it waits for its own job
// (SuspendHold, spec 222 and 236): the actor keeps running, and the record holds no suspend.
// Control: the same suspend with no such wait suspends the actor.
func TestAnOperatorsSuspendIsRefusedWhileAnAgentWaitsForItsOwnJob(t *testing.T) {
	t.Parallel()
	var waiting atomic.Bool
	waiting.Store(true)
	g := newRig(t, func(o *Options) {
		o.OwnJobWaits = func(issue string) bool { return issue == testIssue && waiting.Load() }
	})
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	before := len(g.owners.written())
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, nil); !errors.Is(err, actorrequests.ErrRefused) ||
		!strings.Contains(err.Error(), HoldOwnJob) {
		t.Fatalf("Serve(suspend) while an agent waits for its own job = %v, want ErrRefused naming %q", err, HoldOwnJob)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateRunning {
		t.Fatalf("Agent Substrate's actor after the refused suspend = %+v (held %t), want it RUNNING", actor, held)
	}
	if written := g.owners.written(); len(written) != before {
		t.Fatalf("the refused suspend recorded %+v, want nothing", written[before:])
	}
	waiting.Store(false)
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, nil); err != nil {
		t.Fatalf("control: Serve(suspend) with no wait = %v, want the actor suspended", err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateSuspended {
		t.Fatalf("Agent Substrate's actor after the suspend = %+v (held %t), want it SUSPENDED", actor, held)
	}
}

// A suspend records its phase before SuspendActor and the actor suspended after it; a resume
// records its phase before ResumeActor and the actor running once its launcher serves the link.
// Each lifecycle answer goes into the record: the resume's activation and volumes before the link,
// and the suspend's empty activation. Control: Agent Substrate's own actor, which the test reads,
// holds the activation and volumes that the record holds.
func TestASuspendAndAResumeRecordEachPhaseAndWhatAgentSubstrateAnswered(t *testing.T) {
	t.Parallel()
	g, owner, _ := idle(t)
	actor, _ := g.actorState(owner)
	spawned := g.owner(testIssue)
	if spawned.Activation == "" || spawned.Activation != actor.ActivationUID || len(spawned.Volumes) != 1 || !slices.Equal(spawned.Volumes, actor.Volumes) {
		t.Fatalf("the record after the spawn holds activation %q and volumes %q, want Agent Substrate's %q and %q",
			spawned.Activation, spawned.Volumes, actor.ActivationUID, actor.Volumes)
	}
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, nil); err != nil {
		t.Fatal(err)
	}
	suspended := g.owner(testIssue)
	if suspended.Activation != "" || !slices.Equal(suspended.Volumes, spawned.Volumes) {
		t.Fatalf("the record after the suspend holds activation %q and volumes %q, want none and %q", suspended.Activation, suspended.Volumes, spawned.Volumes)
	}
	if _, err := g.r.Serve(g.ctx, actorrequests.OpResume, owner.Atespace, owner.UID, nil); err != nil {
		t.Fatal(err)
	}
	actor, _ = g.actorState(owner)
	resumed := g.owner(testIssue)
	if resumed.Activation == "" || resumed.Activation == spawned.Activation || resumed.Activation != actor.ActivationUID {
		t.Fatalf("the record after the resume holds activation %q, want Agent Substrate's new one %q (the spawn's was %q)",
			resumed.Activation, actor.ActivationUID, spawned.Activation)
	}
	var phases []string
	for _, sleep := range g.owners.written() {
		phases = append(phases, fmt.Sprintf("%t/%s/%t", sleep.Suspended, sleep.Phase, sleep.Transition != ""))
	}
	// The spawn's resume, then the suspend, then the resume.
	// The resume of the suspended actor keeps the suspend in its record until the resume is confirmed.
	want := []string{"false/resuming/true", "false//false", "true/suspending/true", "true//false", "true/resuming/true", "false//false"}
	if !slices.Equal(phases, want) {
		t.Fatalf("the record took the transitions %q, want %q", phases, want)
	}
}

// An answer that names no volume keeps the volumes that the record holds: Agent Substrate names an
// actor's volumes at its first resume and keeps them until its delete. An answer that names no
// worker keeps the worker pool of the last worker the actor ran on. An answer that names volumes or
// a pool replaces them, and a record that holds what the answer says already is not written.
// Control: the answer with a new volume and a new pool replaces the record's.
func TestAnAnswerThatNamesNoVolumeKeepsTheRecordedVolumes(t *testing.T) {
	t.Parallel()
	g, owner, _ := idle(t)
	owner = g.owner(testIssue)
	before := len(g.owners.recordedAnswers())
	kept, err := g.r.recordAnswer(g.ctx, owner, substrate.Actor{Ref: substrate.Ref{UID: owner.UID}})
	if err != nil || kept.Activation != "" || !slices.Equal(kept.Volumes, owner.Volumes) || len(owner.Volumes) != 1 || kept.WorkerPool != owner.WorkerPool ||
		owner.WorkerPool != "local" {
		t.Fatalf("an answer with no activation, no volume and no worker left activation %q, volumes %q and the pool %q, %v; want none, %q and %q",
			kept.Activation, kept.Volumes, kept.WorkerPool, err, owner.Volumes, owner.WorkerPool)
	}
	same, err := g.r.recordAnswer(g.ctx, kept, substrate.Actor{Ref: substrate.Ref{UID: owner.UID}, Volumes: owner.Volumes})
	if err != nil || same.Revision != kept.Revision || len(g.owners.recordedAnswers()) != before+1 {
		t.Fatalf("an answer that the record holds already wrote revision %d over %d (%d writes), %v; want no write", same.Revision, kept.Revision,
			len(g.owners.recordedAnswers())-before, err)
	}
	replaced, err := g.r.recordAnswer(g.ctx, same, substrate.Actor{Ref: substrate.Ref{UID: owner.UID}, Volumes: []string{"volume-2"}, WorkerPool: "mvm-8g-b"})
	if err != nil || !slices.Equal(replaced.Volumes, []string{"volume-2"}) || replaced.WorkerPool != "mvm-8g-b" {
		t.Fatalf("control: an answer that names volume-2 and the pool mvm-8g-b left the volumes %q and the pool %q, %v; want both", replaced.Volumes, replaced.WorkerPool, err)
	}
}

// An operator's resume reports the actor RUNNING only from a link of the activation its owner record
// holds. The actor's launcher serves a link of act-2 while the record holds act-3, as in the
// registration test whose role hello is refused there: the resume is sent to Agent Substrate, whose
// answer (act-2) the record takes, and the actor runs on the link of that activation. Control: the
// fast path that took any serving link of the actor's UID, which reports RUNNING with no resume
// while the record and the link disagree.
func TestAnOperatorsResumeReportsRunningOnlyFromALinkOfTheRecordedActivation(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.activation = "act-2"
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	g.owners.setActivation(owner.UID, "act-3")
	resumes := g.resumes.Load()
	got, err := g.r.Serve(g.ctx, actorrequests.OpResume, owner.Atespace, owner.UID, nil)
	if err != nil {
		t.Fatalf("an operator's resume of the actor whose link is of act-2 and whose record holds act-3 = %v, want it resumed", err)
	}
	if outcome, ok := got.(Outcome); !ok || outcome.State != substrate.StateRunning.String() {
		t.Fatalf("the operator's resume answered %+v, want the actor RUNNING", got)
	}
	if sent := g.resumes.Load() - resumes; sent != 1 {
		t.Fatalf("Agent Substrate took %d resumes at the operator's resume, want one: a link of act-2 is no proof that the actor runs in act-3, the activation its record holds", sent)
	}
	link, recorded := g.r.links.Link(owner.UID, owner.UID), g.owner(testIssue)
	if link == nil || recorded.Activation != "act-2" || link.ActivationUID != recorded.Activation {
		t.Fatalf("after the resume the record holds activation %q and the link is %+v, want both act-2, the activation Agent Substrate answered", recorded.Activation, link)
	}
}

// A resume records its phase and keeps what the record held of the suspend, the timer deadline among
// it, until the resume is confirmed. A daemon that stops after the resume's record, before Agent
// Substrate answers, so leaves the next daemon what a refusal puts back: the replay sends the resume
// again, Agent Substrate refuses it and no launcher connects, and the record holds the actor
// suspended with the same timer. Control: TestReplayTransitionsFinishesWhatAnEarlierDaemonRecorded,
// whose replayed resume Agent Substrate answers, records the actor running.
func TestARefusedResumeThatTheNextDaemonFinishesKeepsTheSuspendAndItsTimer(t *testing.T) {
	t.Parallel()
	g, owner, _ := idle(t)
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	g.owners.setSleep(owner.UID, Sleep{Suspended: true, Deadline: deadline})

	// The daemon stops after the resume's record: its ResumeActor gets no answer before the daemon ends.
	g.ate.FailNext("ResumeActor", codes.Aborted)
	stopping, stop := context.WithTimeout(g.ctx, 300*time.Millisecond)
	_, err := g.r.ensureRunning(stopping, g.owner(testIssue))
	stop()
	if !errors.Is(err, errNoAnswer) {
		t.Fatalf("a resume whose call got no answer before the daemon stopped = %v, want errNoAnswer", err)
	}
	if sleep := g.owners.sleepOf(owner.UID); sleep.Phase != SleepResuming || !sleep.Suspended || !sleep.Deadline.Equal(deadline) {
		t.Fatalf("the record the stopped daemon left holds %+v, want the resume's phase beside the suspend and its timer %s", sleep, deadline)
	}

	// The next daemon's replay: Agent Substrate refuses the resume, and no launcher connects.
	g.ate.FailNext("ResumeActor", codes.FailedPrecondition)
	if err := g.r.ReplayTransitions(g.ctx, 2*time.Second); !errors.Is(err, actorrequests.ErrRefused) {
		t.Fatalf("the replay of a resume that Agent Substrate refuses = %v, want the refusal", err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateSuspended {
		t.Fatalf("Agent Substrate's actor after the refused resume = %+v (held %t), want it SUSPENDED", actor, held)
	}
	if sleep := g.owners.sleepOf(owner.UID); !sleep.Suspended || sleep.Transition != "" || sleep.Phase != "" || !sleep.Deadline.Equal(deadline) {
		t.Fatalf("the record after the refused resume holds %+v, want the actor suspended with no transition and the timer %s", sleep, deadline)
	}
}

// ReplayTransitions finishes, at the daemon's start, a suspend and a resume that an earlier daemon
// recorded and did not end, and a create that got no response. Control: a record that holds no
// transition is left as it is.
func TestReplayTransitionsFinishesWhatAnEarlierDaemonRecorded(t *testing.T) {
	t.Parallel()
	g, owner, _ := idle(t)
	if err := g.r.ReplayTransitions(g.ctx, time.Minute); err != nil {
		t.Fatal(err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateRunning {
		t.Fatalf("control: Agent Substrate's actor after a replay of no transition = %+v (held %t), want it RUNNING", actor, held)
	}

	g.owners.setSleep(owner.UID, Sleep{Suspended: true, Transition: "suspend/earlier", Phase: SleepSuspending})
	if err := g.r.ReplayTransitions(g.ctx, time.Minute); err != nil {
		t.Fatalf("the replay of a recorded suspend = %v, want it finished", err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateSuspended {
		t.Fatalf("Agent Substrate's actor after the replayed suspend = %+v (held %t), want it SUSPENDED", actor, held)
	}
	if sleep := g.owners.sleepOf(owner.UID); !sleep.Suspended || sleep.Transition != "" {
		t.Fatalf("the record after the replayed suspend holds %+v, want the actor suspended with no transition", sleep)
	}

	g.owners.setSleep(owner.UID, Sleep{Transition: "resume/earlier", Phase: SleepResuming})
	if err := g.r.ReplayTransitions(g.ctx, time.Minute); err != nil {
		t.Fatalf("the replay of a recorded resume = %v, want it finished", err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateRunning {
		t.Fatalf("Agent Substrate's actor after the replayed resume = %+v (held %t), want it RUNNING", actor, held)
	}
	if sleep := g.owners.sleepOf(owner.UID); sleep.Suspended || sleep.Transition != "" {
		t.Fatalf("the record after the replayed resume holds %+v, want the actor running with no transition", sleep)
	}

	reserved, _, err := g.owners.Reserve(g.ctx, Owner{Atespace: owner.Atespace, Name: "legion-209-abcdefgh", RequestID: uuid.NewString(),
		Kind: OwnerIssue, Key: otherIssue, Template: issueTemplate})
	if err != nil {
		t.Fatal(err)
	}
	created, err := g.client.CreateActor(g.ctx, reserved.Atespace, reserved.Name, reserved.Template, reserved.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.ReplayTransitions(g.ctx, time.Minute); err != nil {
		t.Fatalf("the replay of a create that got no response = %v, want it bound", err)
	}
	if bound := g.owner(otherIssue); bound.UID != created.UID {
		t.Fatalf("the record of the replayed create holds uid %q, want the actor its request ID made, %s", bound.UID, created.UID)
	}
}
