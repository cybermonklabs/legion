package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func migratedStore(t *testing.T) *store.Store {
	t.Helper()
	return testpg.CloneStore(t, "legion_sandbox_test")
}

func authorizeClose(st *store.Store, close store.IssueClose) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		return st.IssueSuspension(ctx, testProject, close, record.OutOfWorkflow)
	}
}

func TestIssueSuspensionReadmissionResumesTheRetainedSession(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	g := newRig(t, nil)
	if _, err := st.OpenTreeLifecycle(g.ctx, testProject, testTree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(g.ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, linger_until, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'root', 'done', 1, 'done', 'A', now() + interval '1 hour', 1)`, testTree); err != nil {
		t.Fatal(err)
	}
	g.issueLaunchers(rootToken)
	spec := rootSpec(t)
	old := g.spawn(spec)
	name := SandboxName(rootToken)
	uid := g.sandbox(name).UID
	authorize := authorizeClose(st, store.IssueClose{Issue: testTree, Tree: testTree, IssueGeneration: 1, TreeGeneration: 1, Row: 1})
	stored := supervise.Claim{Token: rootToken, Project: testProject, Tree: testTree, TreeEpoch: 1, Issue: testTree, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateWorking, Locator: &old, Session: "retained-session", SessionFile: resumeSession}
	if _, err := st.PutClaim(g.ctx, stored); err != nil {
		t.Fatal(err)
	}
	if err := g.r.SuspendIssue(g.ctx, testTree, testTree, authorize); !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "stored claim") {
		t.Fatalf("issue suspension with a remaining role process = %v, want the stored claim's wait", err)
	}
	if g.sandbox(name).mode() != modeRunning {
		t.Fatal("suspension stopped a role that still runs")
	}
	if err := g.r.Stop(g.ctx, old); err != nil {
		t.Fatal(err)
	}
	stored.State, stored.Locator = supervise.StateQueued, nil
	if _, err := st.PutClaim(g.ctx, stored); err != nil {
		t.Fatal(err)
	}
	if err := g.r.SuspendIssue(g.ctx, testTree, testTree, authorize); err != nil {
		t.Fatal(err)
	}
	if got := g.sandbox(name); got != nil {
		t.Fatalf("closed issue Sandbox = %+v, want it deleted: a close keeps nothing", got)
	}
	if g.pod(name) != nil {
		t.Fatal("issue suspension returned while its pod remained")
	}
	if _, err := st.Pool().Exec(g.ctx, `update issues set generation = 2, phase = 'admitted', status = 'todo', linger_until = null where key = $1`, testTree); err != nil {
		t.Fatal(err)
	}
	spec.Generation = 2
	spec.ResumeSessionFile = stored.SessionFile
	loc, err := g.r.Resume(g.ctx, &old, spec)
	if err != nil {
		t.Fatal(err)
	}
	if s := g.sandbox(name); loc.Sandbox.PodUID == old.Sandbox.PodUID || s == nil || s.UID == uid || s.mode() != modeRunning {
		t.Fatalf("re-admission did not resume the session in a Sandbox and pod of its own: old=%+v new=%+v sandbox=%+v", old, loc, g.sandbox(name))
	}
	var resumed string
	for _, frame := range g.sent(rootToken) {
		if start, ok := frame.(shimwire.LauncherStart); ok && start.Generation == 2 {
			resumed = start.ResumeFile
		}
	}
	if resumed != stored.SessionFile {
		t.Fatalf("resumed session = %q, want %q", resumed, stored.SessionFile)
	}
	if err := g.r.SuspendIssue(context.Background(), testTree, testTree, authorize); err != nil {
		t.Fatalf("stale close: %v", err)
	}
	if obs, err := g.r.Probe(g.ctx, loc); err != nil || obs.Kind != runtime.Alive {
		t.Fatalf("stale close stopped the re-admitted role: %s, %v", obs.Kind, err)
	}
}

func TestChildIssueSuspensionKeepsItsParentRunning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		session bool
		state   supervise.ClaimState
	}{
		{name: "a parked child, its claim suspended with its session", session: true, state: supervise.StateQueued},
		{name: "a done child, its claim retired", state: supervise.StateQueued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			g := newRig(t, nil)
			deletes := map[string]metav1.DeleteOptions{}
			g.dyn.PrependReactor("delete", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
				delete := action.(k8stesting.DeleteAction)
				deletes[delete.GetName()] = delete.GetDeleteOptions()
				return false, nil, nil
			})
			if _, err := st.OpenTreeLifecycle(g.ctx, testProject, testTree, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(g.ctx, `insert into issues
				(key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
				values ($1, $1, 'LEGION', 'root', 'implementing', 7, 7, 'in_progress', 'A', 1),
					($2, $1, 'LEGION', 'child', 'done', 2, 2, 'done', 'B', 1)`, testTree, childIssue); err != nil {
				t.Fatal(err)
			}
			parent := g.spawn(rootSpec(t))
			g.issueLaunchers(childToken)
			child := g.spawn(childSpec(t))
			if err := g.r.Stop(g.ctx, child); err != nil {
				t.Fatal(err)
			}
			stored := supervise.Claim{Token: childToken, Project: testProject, Tree: testTree, TreeEpoch: 1, Issue: childIssue, Role: claim.RoleImplementer,
				Generation: 1, State: tc.state}
			if tc.session {
				stored.Session, stored.SessionFile = "child-session", resumeSession
			}
			if _, err := st.PutClaim(g.ctx, stored); err != nil {
				t.Fatal(err)
			}
			name := SandboxName(childToken)
			uid := g.sandbox(name).UID
			g.clearActions()
			authorize := authorizeClose(st, store.IssueClose{Issue: childIssue, Tree: testTree, IssueGeneration: 2, TreeGeneration: 7, Row: 1})

			if err := g.r.SuspendIssue(g.ctx, childIssue, testTree, authorize); err != nil {
				t.Fatal(err)
			}

			if obs, err := g.r.Probe(g.ctx, parent); err != nil || obs.Kind != runtime.Alive {
				t.Fatalf("child close affected its parent: %s, %v", obs.Kind, err)
			}
			if got := g.sandbox(SandboxName(rootToken)); got == nil || got.mode() != modeRunning {
				t.Fatalf("parent Sandbox after the child's close = %+v, want Running", got)
			}
			if got := g.sandbox(name); got != nil {
				t.Fatalf("closed child Sandbox = %+v, want it gone", got)
			}
			got, deleted := deletes[name]
			if !deleted || got.PropagationPolicy == nil || *got.PropagationPolicy != metav1.DeletePropagationForeground {
				t.Fatalf("child Sandbox delete options = %+v (deleted %t), want foreground propagation", got, deleted)
			}
			if got.Preconditions == nil || got.Preconditions.UID == nil || *got.Preconditions.UID != uid || got.Preconditions.ResourceVersion == nil {
				t.Fatalf("child Sandbox delete preconditions = %+v, want the Sandbox's uid %s and its resourceVersion", got.Preconditions, uid)
			}
			if _, other := deletes[SandboxName(rootToken)]; other || len(deletes) != 1 {
				t.Fatalf("deletes = %v, want the child's Sandbox alone", deletes)
			}
			for _, a := range g.writes() {
				if a.resource == "persistentvolumeclaims" {
					t.Fatalf("the restricted runtime sent a PVC request: %s", a)
				}
			}
			if err := g.r.SuspendIssue(g.ctx, childIssue, testTree, authorize); err != nil {
				t.Fatalf("retried close = %v, want it finished on the Sandbox already gone", err)
			}
			if len(deletes) != 1 {
				t.Fatalf("the retried close deleted again: %v", deletes)
			}
		})
	}
}
