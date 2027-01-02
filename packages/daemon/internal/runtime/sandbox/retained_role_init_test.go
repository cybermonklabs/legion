//go:build sandbox_retained_role_init

package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestScopedCodexRoleInitEntersAnExistingNativeCheckout(t *testing.T) {
	t.Parallel()
	probe := newKeptRoleInitProbe(t)
	const native = "/legion/workspaces/acme/widgets/legion-208"
	probe.checkout(native)
	if output, status, err := probe.run(1, native); err != nil || status != "0" || !strings.Contains(output, probe.wantOutput(native)) {
		t.Fatalf("the existing checkout did not run its shim in the role namespace: status %q, %v\n%s", status, err, output)
	}
}

func TestScopedCodexResumeEntersTheRetainedCheckoutWhileTheDestinationCacheIsCold(t *testing.T) {
	t.Parallel()
	probe := newKeptRoleInitProbe(t)
	spec := scopedIssueSpec(t, testTree, claim.RoleImplementer)
	spec.Backend, spec.AgentProgram, spec.KeepIssueVolume = runtime.BackendCodex, shimwire.AgentProgramCodex, true
	from, to := spec.Repository, ghrepo.MustParse("sjawhar/other-repo")
	g := newRig(t, nil, withOptions(func(o *Options) {
		scopedCodexOptions(o)
		o.Sandbox.Virtual = testVirtual()
		o.Sandbox.Virtual.Issues = nil
		o.Sandbox.Virtual.Repositories = []string{from.String(), to.String()}
	}))
	old := g.spawn(spec)
	oldName := old.Sandbox.Name
	original := g.pod(oldName)
	if original == nil {
		t.Fatal("the first Codex launch has no pod")
	}
	disk := scopedIssueDisk(t, original)
	if disk.PersistentVolumeClaim == nil || disk.PersistentVolumeClaim.ClaimName != IssueClaimName(spec.Claim) {
		t.Fatalf("the first Codex launch did not mount its retained volume: %+v", disk)
	}
	first := lastStart(t, g, spec.Claim)

	a, err := rolestart.WorkspaceDir(from, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}
	b, err := rolestart.WorkspaceDir(to, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}
	probe.checkout(a)
	if _, err := os.Stat(probe.workspaceOnVolume(b)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the destination checkout exists or could not be checked: %v", err)
	}
	wantOutput := probe.wantOutput(a)
	if output, status, err := probe.run(first.Generation, startEnv(first)["LEGION_WORKSPACE"]); err != nil || status != "0" || !strings.Contains(output, wantOutput) {
		t.Fatalf("the original launch did not enter repository %s in its role namespace: status %q, %v\n%s", from, status, err, output)
	}
	output, status, err := probe.run(first.Generation, b)
	var initFailure *exec.ExitError
	missing := probe.workspaceOnVolume(b)
	wantMissing := "role-init: start the role in " + missing + ": chdir " + missing + ": no such file or directory"
	if !errors.As(err, &initFailure) || initFailure.ExitCode() != launcher.RoleInitSetupFailedExit ||
		status != "" || !strings.Contains(output, wantMissing) {
		t.Fatalf("the missing-checkout control did not fail at role-init's directory change: status %q, %v\n%s", status, err, output)
	}

	if err := g.r.Release(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &old}); err != nil {
		t.Fatalf("stop the original role before resuming it: %v", err)
	}
	var checked ghrepo.Repository
	var wait error
	g.r.roundPodEnds = func(ctx context.Context, _ claim.Token, _ string, repo ghrepo.Repository) (bool, error) {
		checked = repo
		wait = g.r.CheckIssueRepositoryCache(ctx, spec.Issue, repo)
		return wait == nil, nil
	}
	spec = nextGeneration(spec, 2)
	spec.Repository = to
	spec.ResumeSessionID = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
	spec.ResumeSessionFile = filepath.Join("/legion/scratch/state/implementer/codex", string(spec.Claim), "1/sessions/rollout-2026-01-01T12-00-00-"+spec.ResumeSessionID+".jsonl")
	g.clearActions()
	resumed, err := g.r.Resume(g.ctx, &old, spec)
	if checked != to || wait == nil || !strings.Contains(wait.Error(), to.String()) {
		t.Fatalf("the update preflight checked %s and returned %v, want it to wait for the cold cache of %s", checked, wait, to)
	}
	if changes := steps(t, g.writes(), oldName); slices.Contains(changes, "suspend") {
		t.Fatalf("resume suspended the original pod before %s was ready: %v", to, changes)
	}
	if pod := g.pod(oldName); pod == nil || string(pod.UID) != old.Sandbox.PodUID || pod.DeletionTimestamp != nil {
		t.Fatalf("resume removed or displaced the pod of %s before %s was ready", from, to)
	}
	start := lastStart(t, g, spec.Claim)
	var awaiting *runtime.AwaitingPodRound
	if errors.As(err, &awaiting) {
		if awaiting.Pod.Sandbox == nil || awaiting.Pod.Sandbox.PodUID != old.Sandbox.PodUID || start.Generation != first.Generation {
			t.Fatalf("the resume reported a wait %+v, but sent generation %d or named another pod", awaiting, start.Generation)
		}
		return
	}
	if err != nil || resumed.Sandbox == nil || resumed.Sandbox.PodUID != old.Sandbox.PodUID || start.Generation != spec.Generation {
		t.Fatalf("resume = %+v, %v, launcher generation %d, want generation %d in the retained pod", resumed, err, start.Generation, spec.Generation)
	}
	if repo, err := g.r.PodRepository(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &resumed}); err != nil || repo != from.String() {
		t.Fatalf("the resumed process's retained pod records repository %q, %v, want %s", repo, err, from)
	}
	if output, status, err := probe.run(start.Generation, startEnv(start)["LEGION_WORKSPACE"]); err != nil || status != "0" || !strings.Contains(output, wantOutput) {
		t.Fatalf("the resumed Codex role could not enter retained repository %s while %s waits for its cache: status %q, %v\n%s", from, to, status, err, output)
	}
	if got, want := codexWritableRoots(t, start.Argv), codexWritableRoots(t, first.Argv); got != want {
		t.Fatalf("the resumed role's Codex writable roots = %q, want the original checkout's roots %q", got, want)
	}
}

const retainedRoleWork = "the work retained in the first checkout"

type keptRoleInitProbe struct {
	t                        *testing.T
	scratch, unshare, legion string
	cover                    launcher.RoleCover
}

func newKeptRoleInitProbe(t *testing.T) *keptRoleInitProbe {
	t.Helper()
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Fatalf("the role-init test requires util-linux unshare: %v", err)
	}
	scratch := keptRoleInitScratch(t)
	cover, err := launcher.LayOutRole(filepath.Join(scratch, "launcher"), string(claim.RoleImplementer))
	if err != nil {
		t.Fatal(err)
	}
	return &keptRoleInitProbe{t: t, scratch: scratch, unshare: unshare, legion: buildLegion(t), cover: cover}
}

func (p *keptRoleInitProbe) workspaceOnVolume(podPath string) string {
	p.t.Helper()
	relative, ok := strings.CutPrefix(podPath, TreeRoot+"/")
	if !ok {
		p.t.Fatalf("native workspace %q is outside the issue volume mounted at %s", podPath, TreeRoot)
	}
	return filepath.Join(p.scratch, "issue-volume", relative)
}

func (p *keptRoleInitProbe) checkout(workspace string) {
	p.t.Helper()
	dir := p.workspaceOnVolume(workspace)
	writeFile(p.t, filepath.Join(dir, "retained-work"), retainedRoleWork+"\n")
	fixturegit.Isolated(p.t, filepath.Join(p.scratch, "git-home")).Run(dir, "git", "init", "--quiet")
}

func (p *keptRoleInitProbe) wantOutput(workspace string) string {
	p.t.Helper()
	return "workspace=" + p.workspaceOnVolume(workspace) + "\nrole-uid=1000\n" + retainedRoleWork + "\n"
}

func (p *keptRoleInitProbe) run(generation uint64, workspace string) (string, string, error) {
	p.t.Helper()
	const inspect = `printf 'workspace=%s\n' "$(pwd -P)"
read -r uid _ </proc/self/uid_map
printf 'role-uid=%s\n' "$uid"
cat retained-work`
	ctx, cancel := context.WithTimeout(p.t.Context(), 15*time.Second)
	defer cancel()
	status, err := os.CreateTemp(p.scratch, "role-status-")
	if err != nil {
		p.t.Fatal(err)
	}
	defer status.Close()
	argv, err := launcher.RoleInitArgv(launcher.RoleInitConfig{
		RoleCover: p.cover, Role: string(claim.RoleImplementer), Generation: generation, StatusFD: 3, MicroVM: true,
		Argv: []string{"/bin/sh", "-ec", inspect},
	})
	if err != nil {
		p.t.Fatal(err)
	}
	argv[0] = p.legion
	args := append([]string{"--user", "--map-root-user", "--mount", "--ipc", "--"}, argv...)
	cmd := exec.CommandContext(ctx, p.unshare, args...)
	cmd.ExtraFiles = []*os.File{status}
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + p.cover.Home, "LEGION_WORKSPACE=" + p.workspaceOnVolume(workspace)}
	output, runErr := cmd.CombinedOutput()
	word, err := os.ReadFile(status.Name())
	if err != nil {
		p.t.Fatal(err)
	}
	return string(output), strings.TrimSpace(string(word)), runErr
}

func keptRoleInitScratch(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if !strings.HasPrefix(dir, "/tmp/") && !strings.HasPrefix(dir, "/var/tmp/") {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err = os.MkdirTemp(home, "legion-kept-role-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
