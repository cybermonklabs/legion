package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type claimsForReap struct {
	*fakeStore
	claims []supervise.Claim
	err    error
}

func (s *claimsForReap) IssueClaims(_ context.Context, project, issue string) ([]supervise.Claim, error) {
	s.fakeStore.mu.Lock()
	s.fakeStore.read = append(s.fakeStore.read, fmt.Sprintf("IssueClaims(%s, %s)", project, issue))
	s.fakeStore.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	return issueClaimsOf(s.claims, project, issue), nil
}

func (s *claimsForReap) IssuesClaims(_ context.Context, project string, issues []string) ([]supervise.Claim, error) {
	if s.err != nil {
		return nil, s.err
	}
	return issueClaimsOf(s.claims, project, issues...), nil
}

func (s *claimsForReap) ReadClaim(_ context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.fakeStore.mu.Lock()
	s.fakeStore.read = append(s.fakeStore.read, fmt.Sprintf("ReadClaim(%s)", token))
	s.fakeStore.mu.Unlock()
	if s.err != nil {
		return supervise.Claim{}, false, s.err
	}
	c, found := claimOfToken(s.claims, token)
	return c, found, nil
}

func legacySessionTemplate(t *testing.T, g *rig, name string) {
	t.Helper()
	s := g.sandbox(name)
	s.Spec.PodTemplate.Spec.Volumes, s.Spec.PodTemplate.Spec.Containers = nil, nil
	object, err := encodeSandbox(*s)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, object, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.eventually("the legacy pod template to be observed", func() bool {
		current, err := g.r.storedSandbox(name)
		return err == nil && current != nil &&
			sessionStoreInPod(&current.Spec.PodTemplate.Spec) == sessionStoreName(ompsessions.StoreVolume, "", nil)
	})
}

func TestReplacementRefusesToReapAVolumeWithALegacySession(t *testing.T) {
	t.Parallel()
	store := &claimsForReap{
		fakeStore: newFakeStore(),
		claims: []supervise.Claim{{
			Token: rootToken, Project: testProject, Tree: testTree, Issue: testTree,
			Session: "ses_unimported", SessionFile: "/sessions/ses_unimported.jsonl",
		}},
	}
	g := supersededIssue(t, withOptions(func(o *Options) { o.Store = store }))
	g.launcher(workerToken)

	_, err := g.r.Spawn(g.ctx, workerSpec(t))
	if err == nil {
		t.Fatal("replacement succeeded, want it to refuse reaping the legacy session volume")
	}
	for _, want := range []string{string(rootToken), "ses_unimported", IssueClaimName(workerToken),
		"run legion sessions import first", "then run legion claims retry --claim " + string(rootToken) + " --fresh-session"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("replacement refusal %q does not name %q", err, want)
		}
	}
	if s := g.sandbox(SandboxName(workerToken)); s == nil || s.UID != "uid-sandbox-superseded" {
		t.Fatalf("Sandbox after refused replacement = %+v, want the legacy Sandbox kept", s)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the refused replacement asked to evict %v, want nothing: a replacement the volume's guard refuses ends no pod", evicted)
	}
	if pod := g.pod(SandboxName(workerToken)); pod == nil || pod.DeletionTimestamp != nil {
		t.Fatalf("the refused replacement left the pod %+v, want the legacy Sandbox's pod standing", pod)
	}
}

func TestReplacementReapsAfterALegacySessionIsForgotten(t *testing.T) {
	t.Parallel()
	store := &claimsForReap{
		fakeStore: newFakeStore(),
		claims: []supervise.Claim{{
			Token: rootToken, Project: testProject, Tree: testTree, Issue: testTree,
			Session: "ses_imported", SessionFile: "/sessions/ses_imported.jsonl",
		}},
	}
	g := supersededIssue(t, withOptions(func(o *Options) { o.Store = store }))
	g.launcher(workerToken)
	if _, err := g.r.Spawn(g.ctx, workerSpec(t)); err == nil {
		t.Fatal("replacement succeeded before the session was forgotten")
	}

	store.claims[0].Session, store.claims[0].SessionFile = "", ""
	if _, err := g.r.Spawn(g.ctx, workerSpec(t)); err != nil {
		t.Fatalf("replacement after the session was forgotten: %v", err)
	}
	if s := g.sandbox(SandboxName(workerToken)); s == nil || s.UID == "uid-sandbox-superseded" {
		t.Fatalf("Sandbox after the session was forgotten = %+v, want its replacement", s)
	}
}

func TestReplacementReapsOnlyDatabaseBackedOrEmptySessions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		database  func(*sandbox)
		claimsErr error
		claim     supervise.Claim
	}{
		{
			name: "the retiring Sandbox has the PostgreSQL providers projection",
			database: func(s *sandbox) {
				s.Spec.PodTemplate.Spec.Volumes = append(s.Spec.PodTemplate.Spec.Volumes, corev1.Volume{
					Name: providersVolume,
					VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
						Items: []corev1.KeyToPath{{Key: testSessionDSNKey, Path: ompsessions.DSNFileName}},
					}},
				})
			},
			claimsErr: errors.New("claims are unavailable"),
			claim: supervise.Claim{
				Token: rootToken, Project: testProject, Tree: testTree, Issue: testTree,
				Session: "ses_imported", SessionFile: "/sessions/ses_imported.jsonl",
			},
		},
		{
			name: "the retiring Sandbox has Cloud SQL launcher flags",
			database: func(s *sandbox) {
				s.Spec.PodTemplate.Spec.Containers = append(s.Spec.PodTemplate.Spec.Containers, corev1.Container{
					Name: "roles",
					Command: []string{"legion", "launcher",
						"--session-instance", "example:us-central1:legion",
						"--session-database", "legion_sessions",
						"--session-user", "legion@example.iam"},
				})
			},
			claimsErr: errors.New("claims are unavailable"),
			claim: supervise.Claim{
				Token: rootToken, Project: testProject, Tree: testTree, Issue: testTree,
				Session: "ses_imported", SessionFile: "/sessions/ses_imported.jsonl",
			},
		},
		{
			name: "the claim records no session",
			claim: supervise.Claim{
				Token: rootToken, Project: testProject, Tree: testTree, Issue: testTree,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &claimsForReap{fakeStore: newFakeStore(), claims: []supervise.Claim{tc.claim}, err: tc.claimsErr}
			g := supersededIssue(t, withOptions(func(o *Options) { o.Store = store }))
			if tc.database != nil {
				s := g.sandbox(SandboxName(workerToken))
				tc.database(s)
				object, err := encodeSandbox(*s)
				if err != nil {
					t.Fatal(err)
				}
				if err := g.dyn.Tracker().Update(sandboxGVR, object, testNamespace); err != nil {
					t.Fatal(err)
				}
			}

			// The superseded pod was seeded with no launcher of this runtime and no role Secret that
			// binds it, so the round has no role to stop, and no launcher is connected for it.
			if _, err := g.r.ReplaceIssuePod(g.ctx, testTree, string(g.pod(SandboxName(workerToken)).UID), stillDue); err != nil {
				t.Fatalf("the update round over the superseded pod: %v", err)
			}
			g.spawn(workerSpec(t))

			if s := g.sandbox(SandboxName(workerToken)); s == nil || s.UID == "uid-sandbox-superseded" {
				t.Fatalf("Sandbox after replacement = %+v, want a replacement after %s", s, tc.name)
			}
		})
	}
}

func TestTreeCleanupRefusesToReapARetreedLegacySession(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.claims = []supervise.Claim{{
		Token: childToken, Project: testProject, Tree: childIssue, Issue: childIssue,
		Session: "ses_carried", SessionFile: "/sessions/ses_carried.jsonl",
	}}
	name := SandboxName(childToken)
	object := withSupersededDisk(t, sandboxObject(t, name, "uid-sandbox-carried", modeSuspended,
		map[string]string{labelProject: testProject, labelTree: testTree, labelIssue: childIssue}))
	g := newRig(t, []k8sruntime.Object{object}, withoutController(), withOptions(func(o *Options) { o.Store = store }))

	err := g.r.CleanupTree(g.ctx, testTree)

	if err == nil || !strings.Contains(err.Error(), "refuse to reap volume") || !strings.Contains(err.Error(), "ses_carried") {
		t.Fatalf("cleanup = %v, want the carried session-volume refusal", err)
	}
	if s := g.sandbox(name); s == nil || s.UID != "uid-sandbox-carried" {
		t.Fatalf("Sandbox after refused cleanup = %+v, want the carried legacy Sandbox kept", s)
	}
}

func TestSessionVolumeReapGuardCoversEveryDeletionPath(t *testing.T) {
	t.Parallel()
	legacy := func(token claim.Token, tree, issue string) supervise.Claim {
		return supervise.Claim{
			Token: token, Project: testProject, Tree: tree, Issue: issue,
			Session: "ses_unimported", SessionFile: "/sessions/ses_unimported.jsonl",
		}
	}
	refusal := func(t *testing.T, err error, g *rig, name string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "refuse to reap volume") {
			t.Fatalf("reap = %v, want the session-volume refusal", err)
		}
		if s := g.sandbox(name); s == nil {
			t.Fatal("the refusal still deleted the Sandbox")
		}
	}
	legacyIssue := func(t *testing.T, store *fakeStore) (*rig, string) {
		t.Helper()
		name := SandboxName(rootToken)
		object := withSupersededDisk(t, sandboxObject(t, name, "uid-sandbox-superseded", modeSuspended, claimLabels(claim.RoleArchitect)))
		g := newRig(t, []k8sruntime.Object{object}, withoutController(), withOptions(func(o *Options) { o.Store = store }))
		return g, name
	}

	t.Run("tree cleanup", func(t *testing.T) {
		store := newFakeStore()
		store.claims = []supervise.Claim{legacy(rootToken, testTree, testTree)}
		g, name := legacyIssue(t, store)
		refusal(t, g.r.CleanupTree(g.ctx, testTree), g, name)
	})

	t.Run("issue close", func(t *testing.T) {
		store := newFakeStore()
		store.claims = []supervise.Claim{legacy(rootToken, testTree, testTree)}
		g, name := legacyIssue(t, store)
		refusal(t, g.r.SuspendIssue(g.ctx, testTree, testTree, func(context.Context) (bool, error) { return true, nil }), g, name)
	})

	t.Run("issue orphan sweep", func(t *testing.T) {
		store := newFakeStore()
		store.claims = []supervise.Claim{legacy(rootToken, testTree, testTree)}
		store.close(testTree)
		g, name := legacyIssue(t, store)
		refusal(t, g.r.ReconcileOrphans(g.ctx, nil, 0), g, name)
	})

	controllerGuard := func(t *testing.T, reap func(*rig, runtime.Locator) error) {
		t.Helper()
		g := newRig(t, nil)
		loc := g.spawn(controllerSpec(t))
		legacySessionTemplate(t, g, loc.Sandbox.Name)
		g.store.claims = []supervise.Claim{legacy(controllerToken, "", "")}
		refusal(t, reap(g, loc), g, loc.Sandbox.Name)
	}
	t.Run("controller release", func(t *testing.T) {
		controllerGuard(t, func(g *rig, loc runtime.Locator) error {
			return g.r.Release(g.ctx, runtime.Known{Claim: controllerToken, Locator: &loc})
		})
	})
	t.Run("controller orphan sweep", func(t *testing.T) {
		controllerGuard(t, func(g *rig, _ runtime.Locator) error {
			return g.r.ReconcileOrphans(g.ctx, nil, 0)
		})
	})
}

func TestControllerReapRefusalLeavesTheControllerRecoverable(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(controllerSpec(t))
	legacySessionTemplate(t, g, loc.Sandbox.Name)
	g.connectRunning(controllerToken, loc.Sandbox.Generation)
	g.store.claims = []supervise.Claim{{
		Token: controllerToken, Project: testProject, Role: claim.RoleController,
		Session: "ses_controller_file", SessionFile: controllerSession,
	}}

	err := g.r.Release(g.ctx, runtime.Known{Claim: controllerToken, Locator: &loc})

	if err == nil || !strings.Contains(err.Error(), "refuse to reap volume") {
		t.Fatalf("controller release = %v, want the session-volume refusal", err)
	}
	for _, frame := range g.sent(controllerToken) {
		if _, stopped := frame.(shimwire.LauncherStop); stopped {
			t.Fatalf("refused controller release sent stop %T, want its process left running", frame)
		}
	}

	if err := g.r.Stop(g.ctx, loc); err != nil {
		t.Fatalf("suspend the refused controller: %v", err)
	}
	g.store.claims[0].Session, g.store.claims[0].SessionFile = "", ""
	if err := g.r.Release(g.ctx, runtime.Known{Claim: controllerToken}); err != nil {
		t.Fatalf("release the controller after its session was forgotten: %v", err)
	}
	if s := g.sandbox(loc.Sandbox.Name); s != nil {
		t.Fatalf("controller Sandbox after recovery = %+v, want it deleted", s)
	}
}

func TestALaunchTheVolumeGuardRefusesRecordsNothingAndAsksTheDaemonNothing(t *testing.T) {
	t.Parallel()
	var takes tookLaunches
	var mu sync.Mutex
	asks := 0
	store := &claimsForReap{
		fakeStore: newFakeStore(),
		claims: []supervise.Claim{{
			Token: rootToken, Project: testProject, Tree: testTree, Issue: testTree,
			Session: "ses_unimported", SessionFile: "/sessions/ses_unimported.jsonl",
		}},
	}
	g := supersededIssue(t, withWorkspaceRead(oneCommitRead), withOptions(func(o *Options) {
		o.Store = store
		o.LaunchTakes = func(ctx context.Context, taken runtime.TakenPod) error {
			takes.record(ctx, taken)
			return nil
		}
		o.DisplacementHolds = func(context.Context, runtime.Displacement) error {
			mu.Lock()
			defer mu.Unlock()
			asks++
			return nil
		}
	}))
	g.connectRunning(otherToken, 1)
	g.launcher(workerToken)
	_, err := g.r.Spawn(g.ctx, workerSpec(t))
	if err == nil || !strings.Contains(err.Error(), "refuse to reap volume") {
		t.Fatalf("the launch answered %v, want the session-volume guard's refusal", err)
	}
	if taken := takes.all(); len(taken) != 0 {
		t.Fatalf("the launch recorded %+v before the guard refused, want nothing recorded: a refused replacement takes nothing", taken)
	}
	mu.Lock()
	defer mu.Unlock()
	if asks != 0 {
		t.Fatalf("the launch asked the daemon %d times before the guard refused, want no ask: a go holds the pod's other roles, and no refusal may come after it", asks)
	}
}
