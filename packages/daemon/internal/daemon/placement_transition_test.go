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
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func transitionTemplate(t *testing.T, r *transitionRig, loc runtime.Locator) corev1.PodTemplateSpec {
	t.Helper()
	object := r.api.sandbox(r.key(loc))
	if object == nil {
		t.Fatal("the launch made no Sandbox")
	}
	body, err := json.Marshal(object["spec"].(map[string]any)["podTemplate"])
	if err != nil {
		t.Fatal(err)
	}
	var template corev1.PodTemplateSpec
	if err := json.Unmarshal(body, &template); err != nil {
		t.Fatal(err)
	}
	return template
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
			want, account, controllerAccount := "legion", "public-worker", "public-controller"
			if state != dispatch.PrivacyPublic {
				want, account, controllerAccount = transitionPrivateNamespace, "private-worker", "private-controller"
			}
			if loc.Sandbox.Namespace != want || controller.Sandbox.Namespace != want {
				t.Fatalf("placements = %s/%s, want %s", loc.Sandbox.Namespace, controller.Sandbox.Namespace, want)
			}
			if got := transitionTemplate(t, r, loc).Spec.ServiceAccountName; got != account {
				t.Fatalf("issue account = %s, want %s", got, account)
			}
			if got := transitionTemplate(t, r, controller).Spec.ServiceAccountName; got != controllerAccount {
				t.Fatalf("controller account = %s, want %s", got, controllerAccount)
			}
			caches := r.router.RepositoryCaches()
			if len(caches) != 1 {
				t.Fatalf("cache count = %d, want the issue's namespace-local cache", len(caches))
			}
			if r.api.sandbox(kubeObjectKey(want, caches[0].Sandbox)) == nil {
				t.Fatal("the repository cache was made in the other placement")
			}
			completeTransitionProbes(r)
			probe, err := imageProbe(r.cfg, prompts.RoleReferences())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.router.ProbeImage(r.ctx, probe); err != nil {
				t.Fatalf("the actual namespace-routed probe refused: %v", err)
			}
			if !probeWasCreated(r, want) {
				t.Fatal("the boot image probe was made in the other placement")
			}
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
		if r.api.sandbox(loc.Sandbox.Name) != nil {
			t.Fatal("a private brief created a public Sandbox")
		}
	})
	t.Run("noPrivatePlacement", func(t *testing.T) {
		since := time.Now().UTC()
		r := newTransitionRig(t, dispatch.PrivacyClosing, &since, true)
		r.gate.SetPrivatePlacement(false)
		for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleController} {
			if _, err := r.public.Spawn(r.ctx, r.spec(role, 1)); err == nil {
				t.Fatalf("%s started with no private placement", role)
			}
		}
		if err := r.private.EnsureRepositoryCache(r.ctx, r.spec(claim.RoleReviewer, 1).Repository); err == nil {
			t.Fatal("a private cache started with no private placement")
		}
		r.api.mu.Lock()
		defer r.api.mu.Unlock()
		if len(r.api.created) != 0 {
			t.Fatalf("created Sandboxes with no placement: %v", r.api.created)
		}
	})
	t.Run("noSharedBearer", func(t *testing.T) {
		r := newTransitionRig(t, dispatch.PrivacyPrivate, nil, true)
		loc := r.launch(claim.RoleReviewer, 1)
		r.mu.Lock()
		dir := r.dirs[r.key(loc)+"/reviewer"]
		r.mu.Unlock()
		for _, name := range []string{"ENVOY_TOKEN", "NATS_NKEY_SEED"} {
			if _, err := os.Stat(filepath.Join(dir, shimwire.GenerationDir(1), name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("private generation carries shared %s: %v", name, err)
			}
		}
	})
}

func runPlacementDrain(t *testing.T, private, keep, writer bool) {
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
		if !r.readWork().HoldsWork() {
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
		round.clockAt(podUpdateStart.Add(2 * podUpdateGrace))
		round.tick()
		round.awaitClaim(claim.RoleReviewer, "a kept placement round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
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
		if _, err := r.router.Spawn(r.ctx, r.spec(claim.RoleTester, 2)); err == nil {
			t.Fatal("a new role started in a retained wrong-placement pod")
		}
		if held := privacyTaskHold(r.gate, r.cfg)(r.ctx, round.claimOf(claim.RoleReviewer)); held == "" {
			t.Fatal("new tasks are not held after the keep ended its round")
		}
		if transcript != nil {
			transcript.stillWriting(private)
		}
		r.push(run, private)
		if r.readWork().HoldsWork() {
			t.Fatal("the real workspace read did not recognize the pushed work")
		}
		r.askAndEnd(round, loc)
	} else {
		round.clockAt(podUpdateStart.Add(2 * podUpdateGrace))
		round.tick()
		round.awaitClaim(claim.RoleReviewer, "a clean placement round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	testwait.Eventually(t, "the old issue Sandbox to be deleted", func() bool { return r.api.sandbox(r.key(loc)) == nil })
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
	if _, err := r.router.Spawn(r.ctx, r.spec(claim.RoleController, 2)); err == nil {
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
	want := transitionPrivateNamespace
	if private {
		want = sandboxNamespace
	}
	if next.Sandbox.Namespace != want {
		t.Fatalf("next work is in %s, want %s", next.Sandbox.Namespace, want)
	}
	nextController := r.launch(claim.RoleController, 2)
	if nextController.Sandbox.Namespace != want {
		t.Fatal("the next controller stayed in the old placement")
	}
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
}

func testSuspendedPlacementDrain(t *testing.T) {
	r := newTransitionRig(t, dispatch.PrivacyPublic, nil, true)
	object := issueSandbox("legion-legion-legion-485", "suspended-old", "LEGION-485", "LEGION-485")
	object["spec"].(map[string]any)["operatingMode"] = "Suspended"
	r.api.mu.Lock()
	r.api.putLocked("sandboxes", "legion-legion-legion-485", object)
	r.api.mu.Unlock()
	stamp := time.Now().UTC()
	r.set(dispatch.PrivacyClosing, &stamp, false)
	if err := r.router.DrainPlacement(r.ctx); err != nil {
		t.Fatal(err)
	}
	if r.api.sandbox("legion-legion-legion-485") != nil {
		t.Fatal("the suspended clean Sandbox remained in the public placement")
	}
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
	go func() { _, err := r.router.Spawn(r.ctx, r.spec(claim.RoleReviewer, 1)); started <- err }()
	r.awaitSpawnStep("an actual public Sandbox create inside the placement lock", entered, started)
	if r.publicOptions.PlacementLock.TryLock() {
		r.publicOptions.PlacementLock.Unlock()
		t.Fatal("the public create held no shared placement lock")
	}
	stamp := time.Now().UTC()
	r.set(dispatch.PrivacyClosing, &stamp, false)
	confirmed := make(chan bool, 1)
	go func() {
		empty, _ := r.router.PlacementEmpty(r.ctx, false, func(context.Context) error { return nil })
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
	round.s.runtime = r.router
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
