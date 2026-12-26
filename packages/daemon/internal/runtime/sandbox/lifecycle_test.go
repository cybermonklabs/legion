package sandbox

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type roleWriter struct {
	cmd   *exec.Cmd
	file  string
	ended chan struct{}
}

func startRoleWriter(t *testing.T) *roleWriter {
	t.Helper()
	w := &roleWriter{file: filepath.Join(t.TempDir(), "writes"), ended: make(chan struct{})}
	w.cmd = exec.Command("/bin/sh", "-c", `trap '' HUP TERM; while :; do date +%s%N >>"$1"; sleep 0.05; done`, "sh", w.file)
	w.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := w.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = w.cmd.Wait()
		close(w.ended)
	}()
	t.Cleanup(func() {
		_ = w.cmd.Process.Kill()
		<-w.ended
	})
	return w
}

func (w *roleWriter) lines() int {
	raw, _ := os.ReadFile(w.file)
	return bytes.Count(raw, []byte("\n"))
}

func (w *roleWriter) endAtGrace(grace time.Duration) {
	_ = w.cmd.Process.Signal(syscall.SIGTERM)
	time.AfterFunc(grace, func() { _ = w.cmd.Process.Kill() })
}

func TestOnlyAnIssueRolesReleaseEndsItsDetachedWriterWithinTheReleaseGrace(t *testing.T) {
	t.Parallel()
	const releaseGrace = 3 * time.Second
	release := func(g *rig, loc runtime.Locator) error {
		return g.r.Release(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc})
	}
	for _, tc := range []struct {
		name    string
		token   claim.Token
		spec    func(*testing.T) runtime.SpawnSpec
		stop    func(*rig, runtime.Locator) error
		graceMs int
		ends    bool
		keeps   claim.Role
	}{
		{"the tester's release", workerToken, workerSpec, release, 3_000, true, claim.RoleTester},
		{"the tester's suspension", workerToken, workerSpec, func(g *rig, loc runtime.Locator) error { return g.r.Suspend(g.ctx, loc) }, 30_000, false, claim.RoleTester},
		{"the controller's release", controllerToken, controllerSpec, release, 30_000, false, claim.RoleArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			writer := startRoleWriter(t)
			g := newRig(t, nil, func(_ *rig, o *Options) { o.TerminationGrace = 30 * time.Second },
				withLauncherStops(func(token claim.Token, stop shimwire.LauncherStop) {
					if token == tc.token {
						writer.endAtGrace(time.Duration(stop.GraceMs) * time.Millisecond)
					}
				}))
			root := g.spawn(rootSpec(t))
			loc := g.spawn(tc.spec(t))
			g.clearActions()
			testwait.Eventually(t, "the stopped role's detached writer to write", func() bool { return writer.lines() >= 2 })
			began := time.Now()
			if err := tc.stop(g, loc); err != nil {
				t.Fatal(err)
			}
			select {
			case <-writer.ended:
				if !tc.ends {
					t.Fatalf("the writer ended %v after %s began, want it running past the %v release grace",
						time.Since(began).Round(time.Millisecond), tc.name, releaseGrace)
				}
			case <-time.After(releaseGrace + 2*time.Second - time.Since(began)):
				if tc.ends {
					t.Fatalf("the writer was still running %v after %s began, want it ended within the %v release grace",
						time.Since(began).Round(time.Millisecond), tc.name, releaseGrace)
				}
				written := writer.lines()
				testwait.Eventually(t, "the writer to go on writing", func() bool { return writer.lines() > written })
			}
			var stops []shimwire.LauncherStop
			for _, frame := range g.sent(tc.token) {
				if stop, ok := frame.(shimwire.LauncherStop); ok {
					stops = append(stops, stop)
				}
			}
			if len(stops) != 1 || stops[0].Generation != loc.Sandbox.Generation || stops[0].GraceMs != tc.graceMs {
				t.Fatalf("%s sent its launcher %+v, want one stop of the recorded generation %d with %d ms",
					tc.name, stops, loc.Sandbox.Generation, tc.graceMs)
			}
			for _, frame := range g.sent(rootToken) {
				if _, ok := frame.(shimwire.LauncherStop); ok {
					t.Fatalf("the architect's launcher was sent a stop for %s", tc.name)
				}
			}
			issue := SandboxName(rootToken)
			expectSteps(t, steps(t, g.writes(), issue))
			if g.sandbox(issue).mode() != modeRunning || g.secret(roleSecretName(issue, tc.keeps)) == nil {
				t.Fatalf("%s changed the issue pod or removed what a resume needs", tc.name)
			}
			if obs, err := g.r.Probe(g.ctx, root); err != nil || obs.Kind != runtime.Alive {
				t.Fatalf("the architect after %s: %s, %v", tc.name, obs.Kind, err)
			}
		})
	}
}

func TestSuspendWithAStaleLocator(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	stopsOf := func(g *rig) int {
		n := 0
		for _, frame := range g.sent(workerToken) {
			if _, ok := frame.(shimwire.LauncherStop); ok {
				n++
			}
		}
		return n
	}
	t.Run("a newer generation of the role is left alone", func(t *testing.T) {
		g := newRig(t, nil)
		old := g.spawn(workerSpec(t))
		if err := g.r.Suspend(g.ctx, old); err != nil {
			t.Fatal(err)
		}
		spec := workerSpec(t)
		spec.Generation = old.Sandbox.Generation + 1
		newer := g.spawn(spec)
		g.clearActions()
		stops := stopsOf(g)
		if err := g.r.Suspend(g.ctx, old); err != nil {
			t.Fatalf("a stale locator is stopped, not an error: %v", err)
		}
		if writes := g.writes(); len(writes) > 0 || stopsOf(g) != stops {
			t.Fatalf("a stale Suspend wrote %v and sent %d stops", writes, stopsOf(g)-stops)
		}
		if newer.Sandbox.PodUID != old.Sandbox.PodUID {
			t.Fatalf("the newer generation ran in pod %s, want the same issue pod %s", newer.Sandbox.PodUID, old.Sandbox.PodUID)
		}
		if obs, err := g.r.Probe(g.ctx, newer); err != nil || obs.Kind != runtime.Alive {
			t.Fatalf("the newer generation after the stale Suspend: %s, %v", obs.Kind, err)
		}
	})
	t.Run("a pod the controller recreated is not the recorded process", func(t *testing.T) {
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		g.recreatePod(name, loc.Sandbox.PodUID)
		g.clearActions()
		if err := g.r.Suspend(g.ctx, loc); err != nil {
			t.Fatal(err)
		}
		if writes := g.writes(); len(writes) > 0 || stopsOf(g) != 0 {
			t.Fatalf("Suspend of the replaced pod's process wrote %v and sent %d stops", writes, stopsOf(g))
		}
	})
	t.Run("no pod", func(t *testing.T) {
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		g.setHold(true)
		if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
			t.Fatal(err)
		}
		g.eventually("the store to lose the pod", func() bool { return g.r.storedPod(name) == nil })
		g.clearActions()
		if err := g.r.Suspend(g.ctx, loc); err != nil {
			t.Fatal(err)
		}
		if writes := g.writes(); len(writes) > 0 || stopsOf(g) != 0 {
			t.Fatalf("Suspend with no pod wrote %v and sent %d stops", writes, stopsOf(g))
		}
	})
}

func TestReleaseNeverDeletesTheIssueSandbox(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	for label, locate := range map[string]func(runtime.Locator) *runtime.Locator{
		"current": func(loc runtime.Locator) *runtime.Locator { return &loc },
		"stale": func(runtime.Locator) *runtime.Locator {
			stale := sandboxLocator(workerToken, "uid-pod-long-gone")
			return &stale
		},
		"no locator": func(runtime.Locator) *runtime.Locator { return nil },
	} {
		t.Run(label, func(t *testing.T) {
			g := newRig(t, nil)
			g.issueLaunchers(workerToken)
			loc := g.spawn(workerSpec(t))
			if label != "current" {
				if err := g.r.Suspend(g.ctx, loc); err != nil {
					t.Fatal(err)
				}
			}
			g.clearActions()
			if err := g.r.Release(g.ctx, runtime.Known{Claim: workerToken, Locator: locate(loc)}); err != nil {
				t.Fatal(err)
			}
			if g.sandbox(name) == nil || g.pod(name) == nil || g.sandbox(name).mode() != modeRunning {
				t.Fatal("claim release changed the issue pod; only the durable issue-resource cleanup may do that")
			}
			for _, write := range g.writes() {
				if write.resource == "sandboxes" {
					t.Fatalf("claim release wrote the issue Sandbox: %+v", write)
				}
			}
			if err := g.r.Release(g.ctx, runtime.Known{Claim: workerToken}); err != nil {
				t.Fatalf("releasing an already released claim: %v", err)
			}
		})
	}
}

func TestReleaseRefusesALocatorOfAnotherClaim(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.spawn(workerSpec(t))
	other := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	g.clearActions()
	if err := g.r.Release(g.ctx, runtime.Known{Claim: workerToken, Locator: &other}); err == nil || !strings.Contains(err.Error(), string(otherToken)) {
		t.Fatalf("Release = %v, want a refusal naming the locator's claim", err)
	}
	for _, token := range []claim.Token{workerToken, otherToken} {
		for _, frame := range g.sent(token) {
			if _, ok := frame.(shimwire.LauncherStop); ok {
				t.Fatalf("the refused release sent %s's launcher a stop", token)
			}
		}
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Fatalf("the refused release wrote %v", writes)
	}
	if g.sandbox(SandboxName(workerToken)) == nil {
		t.Fatal("a refused release deleted the issue sandbox")
	}
}

func TestTheOrphanSweepKeepsTheSandboxesOfALiveTreeUnknownClaimsLaunched(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	var known []runtime.Known
	g.spawn(workerSpec(t))
	g.setHold(true)
	g.launcher(childToken)
	launching := make(chan error, 1)
	go func() {
		_, err := g.r.Spawn(g.ctx, childSpec(t))
		launching <- err
	}()
	g.eventually("the launching child issue's sandbox in the runtime's store", func() bool {
		_, ok, _ := g.r.sandboxes.GetStore().GetByKey(testNamespace + "/" + SandboxName(childToken))
		return ok
	})
	if err := g.r.ReconcileOrphans(g.ctx, known, 0); err != nil {
		t.Fatal(err)
	}
	if g.sandbox(SandboxName(workerToken)) == nil {
		t.Fatal("a sandbox launched after the claims were read was swept as an orphan")
	}
	if g.sandbox(SandboxName(childToken)) == nil {
		t.Fatal("a sandbox still launching was swept as an orphan")
	}
	g.setHold(false)
	if err := testwait.Receive(t, "the child issue's launch", launching); err != nil {
		t.Fatalf("the child issue's launch: %v", err)
	}
}

func TestALaunchBegunDuringAnOrphansDeleteWaitsForIt(t *testing.T) {
	t.Parallel()
	leftover := SandboxName(workerToken)
	var armed atomic.Bool
	got := make(chan struct{}, 1)
	launching := make(chan error, 1)
	var g *rig
	hooks := &sandboxHooks{
		beforeDelete: func(name string) {
			if name != leftover || !armed.CompareAndSwap(true, false) {
				return
			}
			go func() {
				_, err := g.r.Spawn(g.ctx, workerSpec(t))
				launching <- err
			}()
			select {
			case <-got:
			case <-time.After(time.Second):
			}
		},
		afterGet: func(name string) {
			if name == leftover {
				select {
				case got <- struct{}{}:
				default:
				}
			}
		},
	}
	g = newRig(t, []k8sruntime.Object{
		sandboxObject(t, leftover, "uid-sandbox-leftover", modeSuspended, claimLabels(claim.RoleTester)),
	}, withSandboxHooks(hooks))
	g.launcher(workerToken)
	g.store.close(testTree)
	armed.Store(true)
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if armed.Load() {
		t.Fatal("the sweep never deleted the leftover")
	}
	if err := testwait.Receive(t, "the launch begun during the delete", launching); err != nil {
		t.Fatalf("the launch begun during the leftover's delete: %v", err)
	}
	if s := g.sandbox(leftover); s == nil || s.UID == "uid-sandbox-leftover" {
		t.Fatalf("the claim's sandbox after its launch is %+v, want one of its own", s)
	}
}

func TestTheOrphanSweepDeletesOnlySandboxesOfClosedTreesPastTheGrace(t *testing.T) {
	t.Parallel()
	orphan := claim.Token("legion-legion-legion-9-planner")
	probe := "legion-probe-legion-1d10089a0000"
	unlabelled := "legion-legion-legion-77"
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, SandboxName(orphan), "uid-sandbox-orphan", modeSuspended,
			map[string]string{labelProject: testProject, labelTree: "LEGION-9", labelIssue: "LEGION-9"}),
		sandboxObject(t, SandboxName(rootToken), "uid-sandbox-root", modeSuspended, claimLabels(claim.RoleArchitect)),
		sandboxObject(t, probe, "uid-sandbox-probe", modeRunning, map[string]string{labelProject: testProject, labelProbe: "image"}),
		sandboxObject(t, unlabelled, "uid-sandbox-unlabelled", modeSuspended, map[string]string{labelProject: testProject}),
	})
	g.store.close("LEGION-9")
	deletes := map[string]metav1.DeleteOptions{}
	g.dyn.PrependReactor("delete", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		delete := action.(k8stesting.DeleteAction)
		deletes[delete.GetName()] = delete.GetDeleteOptions()
		return false, nil, nil
	})
	created := g.sandbox(SandboxName(orphan)).CreationTimestamp.Time
	g.now.Store(new(created.Add(time.Minute)))
	if err := g.r.ReconcileOrphans(g.ctx, nil, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	if g.sandbox(SandboxName(orphan)) == nil {
		t.Fatal("an orphan inside the grace was deleted")
	}
	g.now.Store(new(created.Add(3 * time.Minute)))
	if err := g.r.ReconcileOrphans(g.ctx, nil, 2*time.Minute); err == nil || !strings.Contains(err.Error(), unlabelled) {
		t.Fatalf("sweep past the grace = %v, want the unlabelled Sandbox %s reported", err, unlabelled)
	}
	if g.sandbox(SandboxName(orphan)) != nil {
		t.Fatal("an orphan of a closed tree past the grace survived")
	}
	if policy := deletes[SandboxName(orphan)].PropagationPolicy; policy == nil || *policy != metav1.DeletePropagationForeground {
		t.Fatalf("the orphan's delete propagation = %v, want foreground, so its PVC is gone before its Sandbox is", policy)
	}
	if g.sandbox(SandboxName(rootToken)) == nil {
		t.Fatal("the live tree's root Sandbox, and with it the issue's volume, was deleted though no claim of it was known")
	}
	for _, kept := range []string{probe, unlabelled} {
		if g.sandbox(kept) == nil {
			t.Fatalf("Sandbox %s was swept as an orphan", kept)
		}
	}
}

func TestAnIssueSandboxReadmittedSinceItsDeleteWasDecidedStays(t *testing.T) {
	t.Parallel()
	orphan := claim.Token("legion-legion-legion-209-architect")
	name := SandboxName(orphan)
	oldTree := map[string]string{labelProject: testProject, labelTree: labelValue(testTree), labelIssue: labelValue("LEGION-209")}
	spec := testSpec(t, orphan, claim.RoleArchitect, "LEGION-209")
	spec.Tree = "LEGION-209"
	var g *rig
	var loc runtime.Locator
	store := &readmittingStore{fakeStore: newFakeStore(), tree: testTree}
	store.readmit = func() { loc = g.spawn(spec) }
	g = newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-old-tree", modeSuspended, oldTree)},
		withOptions(func(o *Options) { o.Store = store }))
	g.dyn.PrependReactor("delete", "sandboxes", fenceSandboxDeletes(g))
	store.close(testTree)
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if !store.readmitted.Load() {
		t.Fatal("the sweep never read the old tree's lifecycle, so the re-admission never ran between its decision and its delete")
	}
	kept := func(when string) {
		t.Helper()
		s := g.sandbox(name)
		if s == nil || s.UID != "uid-sandbox-old-tree" || s.Labels[labelTree] != labelValue("LEGION-209") || s.mode() != modeRunning {
			t.Fatalf("the re-admitted issue's Sandbox %s = %+v; want the relabelled Sandbox uid-sandbox-old-tree kept Running under tree LEGION-209", when, s)
		}
		if pod := g.pod(name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
			t.Fatalf("the re-admitted issue's pod %s = %+v; want the launch's pod %s still running", when, pod, loc.Sandbox.PodUID)
		}
	}
	kept("after the sweep that decided on the old tree's Sandbox")
	g.eventually("the runtime's store to hold the Sandbox relabelled", func() bool {
		s, _ := g.r.storedSandbox(name)
		return s != nil && s.Labels[labelTree] == labelValue("LEGION-209")
	})
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	kept("after the next sweep")
}

type readmittingStore struct {
	*fakeStore
	tree       string
	once       sync.Once
	readmit    func()
	readmitted atomic.Bool
}

func (s *readmittingStore) TreeLive(ctx context.Context, project, tree string) (bool, error) {
	if tree == s.tree {
		s.once.Do(func() {
			s.readmit()
			s.readmitted.Store(true)
		})
	}
	return s.fakeStore.TreeLive(ctx, project, tree)
}
