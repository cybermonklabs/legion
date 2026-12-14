package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func transitionTemplate(t *testing.T, r *transitionRig, loc runtime.Locator) corev1.PodTemplateSpec {
	t.Helper()
	return transitionObjectTemplate(t, r.api.sandbox(r.key(loc)))
}

func TestTheDaemonPlacesNewWorkByItsProjectsState(t *testing.T) {
	t.Parallel()
	for _, state := range []dispatch.PrivacyState{dispatch.PrivacyPublic, dispatch.PrivacyClosing, dispatch.PrivacyPrivate} {
		t.Run(string(state), func(t *testing.T) {
			since := time.Now().UTC()
			var epoch *time.Time
			if state == dispatch.PrivacyClosing {
				epoch = &since
			}
			r := newTransitionRig(t, state, epoch, true)
			loc := r.launch(claim.RoleReviewer, 1)
			controller := r.launch(claim.RoleController, 1)
			want := privacy.LoginPublic
			if state != dispatch.PrivacyPublic {
				want = privacy.LoginPrivate
			}
			r.requireLogin(loc, want)
			r.requireLogin(controller, want)
			if got := transitionTemplate(t, r, loc).Spec.ServiceAccountName; got != r.options.Pod.ServiceAccount {
				t.Fatalf("issue account = %s, want configured %s", got, r.options.Pod.ServiceAccount)
			}
			if got := transitionTemplate(t, r, controller).Spec.ServiceAccountName; got != r.options.Pod.ControllerServiceAccount {
				t.Fatalf("controller account = %s, want configured %s", got, r.options.Pod.ControllerServiceAccount)
			}
			caches := r.runtime.RepositoryCaches()
			if len(caches) != 1 {
				t.Fatalf("cache count = %d, want the issue's namespace-local cache", len(caches))
			}
			if object := r.api.sandbox(kubeObjectKey(sandboxNamespace, caches[0].Sandbox)); object == nil || transitionObjectLogin(t, object) != privacy.LoginNone {
				t.Fatal("the repository cache did not stay login-free in the configured namespace")
			}
			completeTransitionProbes(r)
			probe, err := imageProbe(r.cfg, prompts.RoleReferences())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.runtime.ProbeImage(r.ctx, probe); err != nil {
				t.Fatalf("the actual gated probe refused: %v", err)
			}
			if !probeWasCreated(r, sandboxNamespace) {
				t.Fatal("the boot image probe left the configured namespace")
			}
			r.requireProbeLogin(want)
		})
	}
	t.Run("briefGoesPrivate", func(t *testing.T) {
		r := newTransitionRig(t, dispatch.PrivacyPrivate, nil, true)
		loc := r.launch(claim.RoleReviewer, 1)
		r.mu.Lock()
		dir := r.dirs[r.key(loc)+"/reviewer"]
		r.mu.Unlock()
		body, err := os.ReadFile(filepath.Join(dir, shimwire.GenerationDir(1), runtime.SystemPromptFile))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), "placement sentinel brief") {
			t.Fatal("the real private launcher received no brief")
		}
		r.requireLogin(loc, privacy.LoginPrivate)
	})
	t.Run("noSharedBearer", func(t *testing.T) {
		r := newTransitionRig(t, dispatch.PrivacyPrivate, nil, true)
		spec := r.spec(claim.RoleReviewer, 1)
		spec.Env["ENVOY_TOKEN_FILE"] = "/shared/envoy-token"
		loc, err := r.runtime.Spawn(r.ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		dir := r.dirs[r.key(loc)+"/reviewer"]
		r.mu.Unlock()
		for _, name := range []string{"ENVOY_TOKEN", "ENVOY_TOKEN_FILE"} {
			if _, err := os.Stat(filepath.Join(dir, shimwire.GenerationDir(1), name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("private generation carries shared %s: %v", name, err)
			}
		}
		body, err := os.ReadFile(filepath.Join(dir, shimwire.GenerationDir(1), "NATS_NKEY_SEED"))
		if err != nil || string(body) != "shared-seed-sentinel" {
			t.Fatalf("private generation lost its supported NATS credential: %q, %v", body, err)
		}
		testwait.Eventually(t, "the private child to report its bearer environment", func() bool {
			body, err = os.ReadFile(r.spec(claim.RoleReviewer, 1).Env["PLACEMENT_TEST_ENV_FILE"] + ".bearer")
			return err == nil
		})
		if strings.TrimSpace(string(body)) != "" {
			t.Fatal("the private child received a shared bearer or its file pointer")
		}
	})
}

func runPlacementDrain(t *testing.T, private, keep, writer bool) *transitionRig {
	t.Helper()
	state := dispatch.PrivacyPublic
	if private {
		state = dispatch.PrivacyPrivate
	}
	r := newTransitionRig(t, state, nil, true)
	var loc runtime.Locator
	var transcript *placementTranscript
	if writer {
		transcript = newPlacementTranscript(t, r)
		loc = transcript.launch(private, 1)
	} else {
		loc = r.launch(claim.RoleReviewer, 1)
	}
	controller := r.launch(claim.RoleController, 1)
	credentials := map[string]string{}
	r.api.mu.Lock()
	for name, secret := range r.api.objects["secrets"] {
		if ownedBySandboxNamed(secret, r.key(loc)) {
			body, _ := json.Marshal(secret["data"])
			credentials[name] = string(body)
		}
	}
	r.api.mu.Unlock()
	if len(credentials) == 0 {
		t.Fatal("the real issue pod has no role credentials to preserve")
	}
	round := r.round(loc)
	var run fixturegit.Runner
	if keep {
		run = r.dirty(private)
		work := r.readWork()
		round.workers[claim.RoleReviewer].SetWorkspaceWork(work)
		if !work.HoldsWork() {
			t.Fatal("the real workspace read missed unpublished work")
		}
	}
	stamp := time.Now().UTC()
	to := dispatch.PrivacyClosing
	if private {
		to = dispatch.PrivacyPublic
	}
	r.set(to, &stamp, false)
	go round.s.privacyReads(r.ctx, r.gate, r.client)
	id := supervise.PodRound(loc.Sandbox.PodUID)
	round.tick()
	round.awaitRound(claim.RoleReviewer, id)
	round.awaitAsked(claim.RoleReviewer, id)
	if len(round.asks()) == 0 {
		t.Fatal("the placement round sent its role no request to push")
	}
	if keep {
		r.endRound(round, "a kept placement round to end")
		if r.api.mode(r.key(loc)) != "Running" || !r.api.pod(r.key(loc)) {
			t.Fatal("the round's time bound stopped an unpublished workspace")
		}
		r.api.mu.Lock()
		for name, before := range credentials {
			secret := r.api.objects["secrets"][name]
			if secret == nil {
				t.Errorf("a kept pod lost Secret %s", name)
				continue
			}
			body, _ := json.Marshal(secret["data"])
			if string(body) != before {
				t.Errorf("a kept pod's credentials changed in %s", name)
			}
		}
		r.api.mu.Unlock()
		if len(r.board.confirmations()) != 0 {
			t.Fatal("the daemon confirmed while an old writer was kept")
		}
		if _, err := r.runtime.Spawn(r.ctx, r.spec(claim.RoleTester, 2)); err == nil {
			t.Fatal("a new role started in a retained wrong-placement pod")
		}
		if held := privacyTaskHold(r.gate, r.runtime)(r.ctx, round.claimOf(claim.RoleReviewer)); held == "" {
			t.Fatal("new tasks are not held after the keep ended its round")
		}
		if transcript != nil {
			transcript.stillWriting(private)
		}
		r.push(run, private)
		work := r.readWork()
		round.workers[claim.RoleReviewer].SetWorkspaceWork(work)
		if work.HoldsWork() {
			t.Fatal("the real workspace read did not recognize the pushed work")
		}
		r.askAndEnd(round, loc)
	} else {
		r.endRound(round, "a clean placement round to end")
	}
	testwait.Until(t, "the old issue Sandbox to be deleted", func() (string, bool) {
		mode := r.api.mode(r.key(loc))
		return mode, mode == "deleted"
	})
	testwait.Eventually(t, "the old controller Sandbox to be deleted", func() bool { return r.api.sandbox(r.key(controller)) == nil })
	if transcript != nil {
		transcript.closedBeforeConfirmation(private)
	}
	r.gate.Refresh(r.ctx)
	testwait.Eventually(t, "the daemon's exact transition confirmation", func() bool { return len(r.board.confirmations()) == 1 })
	got := r.board.confirmations()[0]
	if got.returning != private || !got.since.Equal(stamp) {
		t.Fatalf("daemon confirmation = %+v, want return=%t at %s", got, private, stamp)
	}
	if _, err := r.runtime.Spawn(r.ctx, r.spec(claim.RoleController, 2)); err == nil {
		t.Fatal("the next controller started before the current store fence")
	}
	r.set(to, &stamp, true)
	var next runtime.Locator
	if transcript != nil {
		next = transcript.launch(!private, 2)
		transcript.firstWriteUses(!private)
	} else {
		next = r.launch(claim.RoleReviewer, 2)
	}
	want := privacy.LoginPrivate
	if private {
		want = privacy.LoginPublic
	}
	r.requireLogin(next, want)
	nextController := r.launch(claim.RoleController, 2)
	r.requireLogin(nextController, want)
	return r
}

func TestTheDaemonStopsItsPublicPodsAndConfirms(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		keep, writer bool
	}{
		{"clean", false, false}, {"unpushedWork", true, false}, {"controller", false, false}, {"cachePod", false, false},
		{"ownPublicConnectionsClosedBeforeItConfirms", false, true}, {"keptPublicPodWritesAndPushesPastTheBound", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) { runPlacementDrain(t, false, tc.keep, tc.writer) })
	}
	t.Run("suspendedSandbox", testSuspendedPlacementDrain)
	t.Run("createInFlight", testPlacementCreateInFlight)
	t.Run("newClosingState", testNewClosingEpoch)
}
func TestTheDaemonStopsPrivatePodsWhenItsProjectReadsPublic(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		keep, writer bool
	}{
		{"cleanPrivatePodStopped", false, false}, {"privatePodWithUnpushedWorkKeptPastTheFenceBound", true, true},
		{"noNewWorkInAPrivatePod", true, false}, {"publicWorkHeldUntilTheFenceConfirms", false, false},
		{"nextWorkRunsPublicAfterTheDrain", false, false}, {"publicTranscriptWriteAfterTheDrain", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) { runPlacementDrain(t, true, tc.keep, tc.writer) })
	}
	t.Run("suspendedSandbox", func(t *testing.T) { testSuspendedLoginDrain(t, true) })
	t.Run("publicWorkWaitsForBothReturnConfirmations", testPublicWorkWaitsForBothReturnConfirmations)
}

func testSuspendedPlacementDrain(t *testing.T) {
	testSuspendedLoginDrain(t, false)
}

func testSuspendedLoginDrain(t *testing.T, private bool) {
	state, target := dispatch.PrivacyPublic, dispatch.PrivacyClosing
	if private {
		state, target = dispatch.PrivacyPrivate, dispatch.PrivacyPublic
	}
	r := newTransitionRig(t, state, nil, true)
	loc := r.launch(claim.RoleReviewer, 1)
	object := kubeClone(r.api.sandbox(r.key(loc)))
	object["spec"].(map[string]any)["operatingMode"] = "Suspended"
	r.api.mu.Lock()
	r.api.putLocked("sandboxes", r.key(loc), object)
	r.api.mu.Unlock()
	testwait.Eventually(t, "the suspended Sandbox's actual pod to stop", func() bool { return !r.api.pod(r.key(loc)) })
	stamp := time.Now().UTC()
	r.set(target, &stamp, false)
	testwait.Eventually(t, "the suspended clean Sandbox to release its retired login", func() bool {
		return r.runtime.DrainPlacement(r.ctx) == nil && r.api.sandbox(r.key(loc)) == nil
	})
}

// An issue role's start waits on the kept private pod's round whatever the confirmations say.
// The controller has no pod in these rigs, so only the return hold can refuse its start.
func requireReturnHeld(t *testing.T, r *transitionRig, what string) {
	t.Helper()
	r.pollPrivacy()
	r.api.mu.Lock()
	made := len(r.api.created)
	r.api.mu.Unlock()
	if _, err := r.runtime.Spawn(r.ctx, r.spec(claim.RoleController, 1)); err == nil || !strings.Contains(err.Error(), string(privacy.ReturnPending)) {
		t.Fatalf("%s: public start = %v, want the %s hold", what, err, privacy.ReturnPending)
	}
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	if extra := r.api.created[made:]; len(extra) != 0 {
		t.Fatalf("%s: a held start created Sandbox %v", what, extra)
	}
}

func testPublicWorkWaitsForBothReturnConfirmations(t *testing.T) {
	r := newTransitionRig(t, dispatch.PrivacyPrivate, nil, true)
	loc := r.launch(claim.RoleReviewer, 1)
	r.requireLogin(loc, privacy.LoginPrivate)
	round := r.round(loc)
	stamp := time.Now().UTC()
	r.set(dispatch.PrivacyPublic, &stamp, true)
	if !r.api.pod(r.key(loc)) {
		t.Fatal("the private pod stopped before the store fence's return confirmation was read")
	}
	requireReturnHeld(t, r, "the store fence's confirmation beside a running private pod")
	r.askAndEnd(round, loc)
	// The daemon's loop confirms as soon as its census is empty. Draining without it leaves a read
	// in which the store fence alone has confirmed and no private writer remains.
	testwait.Eventually(t, "the ended private Sandbox to drain", func() bool {
		r.pollPrivacy()
		return r.runtime.DrainPlacement(r.ctx) == nil && r.api.sandbox(r.key(loc)) == nil
	})
	testwait.Eventually(t, "the daemon's census to find no private writer", func() bool {
		r.pollPrivacy()
		empty, err := r.runtime.PlacementEmpty(r.ctx, true, func(context.Context) error { return nil })
		return err == nil && empty
	})
	r.pollPrivacy()
	if got := r.board.confirmations(); len(got) != 0 {
		t.Fatalf("the daemon confirmed the return before its loop ran: %+v", got)
	}
	requireReturnHeld(t, r, "the store fence's confirmation over a drained placement")
	go round.s.privacyReads(r.ctx, r.gate, r.client)
	testwait.Eventually(t, "the daemon's own return confirmation", func() bool { return len(r.board.confirmations()) == 1 })
	if got := r.board.confirmations()[0]; !got.returning || !got.since.Equal(stamp) {
		t.Fatalf("daemon confirmation = %+v, want the return at %s", got, stamp)
	}
	r.pollPrivacy()
	r.requireLogin(r.launch(claim.RoleController, 1), privacy.LoginPublic)

	daemonFirst := newTransitionRig(t, dispatch.PrivacyPrivate, nil, true)
	loop := newPodUpdateRig(t)
	loop.s.runtime = daemonFirst.runtime
	loop.s.cfg.Runtime, loop.s.cfg.DispatchTokenBroker = daemonFirst.cfg.Runtime, true
	go loop.s.privacyReads(daemonFirst.ctx, daemonFirst.gate, daemonFirst.client)
	returned := time.Now().UTC()
	daemonFirst.set(dispatch.PrivacyPublic, &returned, false)
	testwait.Eventually(t, "the daemon's confirmation of a return with no private pod", func() bool { return len(daemonFirst.board.confirmations()) == 1 })
	if got := daemonFirst.board.confirmations()[0]; !got.returning || !got.since.Equal(returned) {
		t.Fatalf("daemon confirmation = %+v, want the return at %s", got, returned)
	}
	daemonFirst.pollPrivacy()
	requireReturnHeld(t, daemonFirst, "the daemon's confirmation before the store fence's")
	daemonFirst.set(dispatch.PrivacyPublic, &returned, true)
	daemonFirst.requireLogin(daemonFirst.launch(claim.RoleController, 1), privacy.LoginPublic)
}

func testPlacementCreateInFlight(t *testing.T) {
	r := newTransitionRig(t, dispatch.PrivacyPublic, nil, true)
	entered, release := make(chan struct{}), make(chan struct{})
	releaseCreate := sync.OnceFunc(func() { close(release) })
	defer releaseCreate()
	r.api.mu.Lock()
	r.api.beforeWrite = func(method, namespace, resource, name string) {
		if method == "POST" && namespace == sandboxNamespace && resource == "sandboxes" && name == "legion-legion-legion-484" {
			close(entered)
			<-release
		}
	}
	r.api.mu.Unlock()
	started := make(chan error, 1)
	go func() { _, err := r.runtime.Spawn(r.ctx, r.spec(claim.RoleReviewer, 1)); started <- err }()
	r.awaitSpawnStep("an actual public Sandbox create inside the placement lock", entered, started)
	if r.options.PlacementLock.TryLock() {
		r.options.PlacementLock.Unlock()
		t.Fatal("the public create held no shared placement lock")
	}
	stamp := time.Now().UTC()
	r.set(dispatch.PrivacyClosing, &stamp, false)
	confirmed := make(chan bool, 1)
	go func() {
		empty, _ := r.runtime.PlacementEmpty(r.ctx, false, func(context.Context) error { return nil })
		confirmed <- empty
	}()
	releaseCreate()
	if err := testwait.Receive(t, "the in-flight public create to stop at its fresh Running gate", started); err == nil {
		t.Fatal("a stale public start survived closing")
	}
	if testwait.Receive(t, "the authoritative census after the in-flight create", confirmed) {
		t.Fatal("the census omitted the public create it waited for")
	}
}
func testNewClosingEpoch(t *testing.T) {
	stamp := time.Now().UTC()
	r := newTransitionRig(t, dispatch.PrivacyClosing, &stamp, false)
	round := newPodUpdateRig(t)
	round.s.runtime = r.runtime
	round.s.cfg.Runtime, round.s.cfg.DispatchTokenBroker = r.cfg.Runtime, true
	go round.s.privacyReads(r.ctx, r.gate, r.client)
	testwait.Eventually(t, "the first empty closing confirmation", func() bool { return len(r.board.confirmations()) == 1 })
	next := stamp.Add(time.Second)
	r.set(dispatch.PrivacyClosing, &next, false)
	testwait.Eventually(t, "the next closing epoch to be confirmed independently", func() bool { return len(r.board.confirmations()) == 2 })
	got := r.board.confirmations()
	if !got[0].since.Equal(stamp) || !got[1].since.Equal(next) {
		t.Fatalf("confirmed epochs = %+v", got)
	}
}
