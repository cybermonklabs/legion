package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The daemon's start order for a role of an issue pod: the runtime renders the pod, whose roles
// container environment carries runtime.kubernetes.pod.env, and sends each role start, whose values
// carry that environment too; the launcher reads the workspace on disk once (launcher.LatticeMode)
// and begins every role start from the container's environment with the start's values over it
// (launcher.RoleStartEnvironment). An operator's LEGION_LATTICE_SERVER then reaches a role of a Git
// pod as before Lattice, on a new pod and on a kept Git pod's next role start after its issue joins
// the Lattice selection, and no LEGION_LATTICE_WORKSPACE does, not even the operator's own, so no
// Lattice behavior starts (the save receipts of Oh My Pi and Claude Code, the jj wrapper's Lattice
// path, the lock sweep, Watchman's watch mode and Lattice maintenance all follow that variable).
// A role of a Lattice pod gets the launcher's LEGION_LATTICE_WORKSPACE.
func TestAnOperatorLatticeServerStartsNoLatticeInAGitRole(t *testing.T) {
	t.Parallel()
	const operator = "https://lattice.operator.example"
	const spoofed = "/legion/workspaces/spoofed"
	spec := workerSpec(t)
	overlay := func(lattice bool) func(*Options) {
		return func(opts *Options) {
			opts.Pod.Env = map[string]string{workspace.LatticeServerEnv: operator, workspace.LatticeWorkspaceEnv: spoofed}
			opts.Sandbox.Lattice = nil
			if lattice {
				opts.Sandbox.Lattice = latticeFor(spec.Repository)
			}
		}
	}
	gitWorkspace, latticeWorkspace := t.TempDir(), latticeIssueWorkspace(t)
	roleStart := func(t *testing.T, g *rig, pod string, start shimwire.LauncherStart, dir string) map[string]string {
		t.Helper()
		rendered := g.pod(pod)
		if rendered == nil {
			t.Fatalf("the runtime rendered no pod %s", pod)
		}
		var container []string
		for name, value := range envOf(rendered.Spec.Containers[0]) {
			container = append(container, name+"="+value)
		}
		_, issueWorkspace, _ := launcher.LatticeMode(container, dir)
		env, err := launcher.RoleStartEnvironment(container, start.Env, issueWorkspace)
		if err != nil {
			t.Fatalf("the role start's environment: %v", err)
		}
		role := map[string]string{}
		for _, pair := range env {
			name, value, _ := strings.Cut(pair, "=")
			role[name] = value
		}
		return role
	}
	gitRole := func(t *testing.T, role map[string]string, start shimwire.LauncherStart) {
		t.Helper()
		if got := shimwire.EnvValue(start.Env, workspace.LatticeServerEnv); got != operator {
			t.Fatalf("the role start carries %s=%q, want the operator's %q, so this case proves nothing", workspace.LatticeServerEnv, got, operator)
		}
		if got := role[workspace.LatticeServerEnv]; got != operator {
			t.Errorf("the role of a Git pod gets %s=%q, want the operator's %q, as before Lattice", workspace.LatticeServerEnv, got, operator)
		}
		if got, ok := role[workspace.LatticeWorkspaceEnv]; ok {
			t.Errorf("the role of a Git pod gets %s=%q, want it unset, so that no Lattice behavior starts", workspace.LatticeWorkspaceEnv, got)
		}
	}

	t.Run("a new Git pod", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withOptions(overlay(false)))
		loc := g.spawn(spec)
		if pod := g.pod(loc.Sandbox.Name); pod == nil || pod.Labels[labelWorkspace] == workspaceLattice {
			t.Fatal("the fixture did not start a Git pod")
		}
		start := lastStart(t, g, spec.Claim)
		gitRole(t, roleStart(t, g, loc.Sandbox.Name, start, gitWorkspace), start)
	})

	t.Run("a kept Git pod's next role start after its issue joins Lattice", func(t *testing.T) {
		t.Parallel()
		spec := spec
		g := newRig(t, []k8sruntime.Object{latticeClient(newCertificate(t, true))}, withOptions(overlay(false)))
		loc := g.spawn(spec)
		secondRuntime(t, g, overlay(true))()
		spec = nextGeneration(spec, spec.Generation+1)
		next := g.spawn(spec)
		if next.Sandbox.PodUID != loc.Sandbox.PodUID {
			t.Fatalf("the launch replaced pod %s with %s, so this case proves nothing", loc.Sandbox.PodUID, next.Sandbox.PodUID)
		}
		if pod := g.pod(next.Sandbox.Name); pod == nil || pod.Labels[labelWorkspace] == workspaceLattice {
			t.Fatal("the kept pod is not the Git pod")
		}
		start := lastStart(t, g, spec.Claim)
		if start.Generation != spec.Generation {
			t.Fatalf("the last start is of generation %d, want %d", start.Generation, spec.Generation)
		}
		gitRole(t, roleStart(t, g, next.Sandbox.Name, start, gitWorkspace), start)
	})

	t.Run("a Lattice pod", func(t *testing.T) {
		t.Parallel()
		lattice := latticeFor(spec.Repository)
		g := newRig(t, []k8sruntime.Object{latticeClient(newCertificate(t, true))},
			withOptions(func(opts *Options) { opts.Sandbox.Lattice = lattice }))
		loc := g.spawn(spec)
		if pod := g.pod(loc.Sandbox.Name); pod == nil || pod.Labels[labelWorkspace] != workspaceLattice {
			t.Fatal("the fixture did not start a Lattice pod")
		}
		role := roleStart(t, g, loc.Sandbox.Name, lastStart(t, g, spec.Claim), latticeWorkspace)
		if got := role[workspace.LatticeServerEnv]; got != lattice.Server {
			t.Errorf("the role of a Lattice pod gets %s=%q, want %q", workspace.LatticeServerEnv, got, lattice.Server)
		}
		if got := role[workspace.LatticeWorkspaceEnv]; got != latticeWorkspace {
			t.Errorf("the role of a Lattice pod gets %s=%q, want the issue workspace %q", workspace.LatticeWorkspaceEnv, got, latticeWorkspace)
		}
	})
}

// latticeIssueWorkspace is an issue workspace whose Jujutsu store is Lattice's, as
// workspace.WorkspaceOf reads one.
func latticeIssueWorkspace(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "workspaces/acme/widgets/demo-1")
	store := filepath.Join(dir, ".jj/repo/store")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "lattice.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
