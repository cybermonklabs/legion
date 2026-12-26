package sandbox

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestCodexSandboxRendersPrivateKeptHomeAndNoOhMyPiResume(t *testing.T) {
	opts := testOptions()
	opts.Pod.Env = map[string]string{
		"LEGION_CODEX_BASE_URL": "https://models.example/v1", "LEGION_CODEX_MODEL": "codex-example",
		"CODEX_HOME": "/standalone", "AGENT_SESSION_OMP_ID": "standalone",
	}
	keptVolumes(SandboxMicroVM)(&opts)
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.AgentToken(testProject, testTree, "implementer")
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, token, claim.RoleImplementer, testTree)
	spec.Backend = "codex"
	spec.Model = "openai/gpt-6.2-sol-daybreak:xhigh"
	home := "/legion/scratch/state/implementer/codex/" + string(token) + "/1"
	l := launchOf(t, r, spec)
	start := launcherCommand(l, r)
	if !slices.ContainsFunc(start.Argv, func(arg string) bool {
		return strings.Contains(arg, "model = \"gpt-6.2-sol-daybreak\"\nmodel_reasoning_effort = \"xhigh\"\n")
	}) {
		t.Fatal("Codex did not render the gateway model and native reasoning effort separately")
	}
	invalid := spec
	invalid.Model = "gpt-6.2-sol-daybreak:unknown"
	if _, err := r.prepare(invalid); err == nil || !strings.Contains(err.Error(), "reasoning effort") {
		t.Fatalf("sandbox fell back from an unknown reasoning effort: %v", err)
	}
	if !l.keepsVolume() || !slices.Contains(start.Argv, "/opt/legion/codex/bin/codex") || !slices.Contains(start.Argv, "codex-bridge") {
		t.Fatalf("no native Codex launch on the kept issue volume: %q", start.Argv)
	}
	for _, pair := range []string{
		"CODEX_HOME=" + home,
		"LEGION_CODEX_THREAD_FILE=" + home + "/thread-1.json",
		"LEGION_CODEX_PROMPT_FILE=" + systemPromptPath(spec.Generation),
		"LEGION_CODEX_ROLE_ENTRY=/opt/legion/claude-envoy/legion/codex-role-server.js",
	} {
		if !slices.Contains(start.Env, pair) {
			t.Errorf("Codex start omitted %s", pair)
		}
	}
	if _, ok := start.Files["system-prompt.md"]; !ok {
		t.Fatal("the role prompt is absent from the launch files")
	}
	if start.AgentExecutable != "" || slices.ContainsFunc(start.Env, func(s string) bool {
		return strings.HasPrefix(s, "OMP_SESSION_") || strings.HasPrefix(s, "AGENT_SESSION_OMP_ID=") || s == "CODEX_HOME=/standalone"
	}) {
		t.Fatal("Codex start carries Oh My Pi session writer inputs")
	}
	const roots = `writable_roots = ["/legion/repos/github.com/sjawhar/legion-smoke/.git","/legion/repos/github.com/sjawhar/legion-smoke/.jj","/legion/workspaces/sjawhar/legion-smoke"]`
	if !slices.ContainsFunc(start.Argv, func(arg string) bool { return strings.Contains(arg, roots) }) {
		t.Fatal("native write roots do not cover the issue-local repository metadata and task workspaces")
	}
	if omp := launcherCommand(launchOf(t, r, workerSpec(t)), r); omp.AgentExecutable == "" || slices.Contains(omp.Argv, "codex-bridge") ||
		!slices.Contains(omp.Env, "CODEX_HOME=/standalone") || !slices.Contains(omp.Env, "AGENT_SESSION_OMP_ID=standalone") {
		t.Fatal("the Oh My Pi launch changed in a deployment with Codex configured")
	}

	spec.Generation = 2
	spec.ResumeSessionID = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
	basename := "rollout-2026-01-01T12-00-00-" + spec.ResumeSessionID + ".jsonl"
	spec.ResumeSessionFile = filepath.Join(home, "sessions", "2026", "01", "01", basename)
	resumed := launcherCommand(launchOf(t, r, spec), r)
	if resumed.ResumeFile != "" || resumed.ResumeSession != "" ||
		!slices.Contains(resumed.Env, "CODEX_HOME="+home) ||
		!slices.Contains(resumed.Env, "LEGION_CODEX_THREAD_FILE="+home+"/thread-2.json") ||
		!slices.Contains(resumed.Env, "LEGION_CODEX_RESUME_MARKER="+home+"/thread-1.json") ||
		!slices.Contains(resumed.Env, "LEGION_CODEX_RESUME_THREAD_ID="+spec.ResumeSessionID) ||
		!slices.Contains(resumed.Env, "LEGION_CODEX_RESUME_TRANSCRIPT="+spec.ResumeSessionFile) {
		t.Fatal("Codex resume does not bind the recorded thread and rollout to its original home")
	}
	foreign, err := claim.AgentToken(testProject, testTree, "another-implementer")
	if err != nil {
		t.Fatal(err)
	}
	spec.ResumeSessionFile = strings.Replace(spec.ResumeSessionFile, string(token), string(foreign), 1)
	if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), "outside the claim's Codex home") {
		t.Fatalf("a foreign rollout was not refused at render time: %v", err)
	}
	spec.ResumeSessionFile, spec.ResumeSessionID = "", ""
	spec.Model = ""
	fresh := launcherCommand(launchOf(t, r, spec), r)
	if !slices.Contains(fresh.Env, "CODEX_HOME="+filepath.Join(filepath.Dir(home), "2")) {
		t.Fatal("an explicit fresh session reuses the previous Codex home")
	}
	if !slices.ContainsFunc(fresh.Argv, func(arg string) bool {
		return strings.Contains(arg, "model = \"codex-example\"\nmodel_provider = \"legion\"\n")
	}) {
		t.Fatal("Codex changed the configured bare model or set an unrequested reasoning effort")
	}
}

func TestCodexSandboxRefusesUnavailableLaunchPrerequisites(t *testing.T) {
	for _, kept := range []bool{false, true} {
		opts := testOptions()
		opts.Pod.Env = map[string]string{"LEGION_CODEX_BASE_URL": "https://models.example/v1", "LEGION_CODEX_MODEL": "codex-example"}
		if kept {
			keptVolumes(SandboxMicroVM)(&opts)
			delete(opts.Pod.Env, "LEGION_CODEX_BASE_URL")
		}
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		token, err := claim.AgentToken(testProject, testTree, "implementer")
		if err != nil {
			t.Fatal(err)
		}
		spec := testSpec(t, token, claim.RoleImplementer, testTree)
		spec.Backend = "codex"
		want := "kept issue volume"
		if kept {
			want = "LEGION_CODEX_BASE_URL"
		}
		if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("kept=%t: got %v, want refusal naming %s", kept, err, want)
		}
	}
}

func TestCodexSandboxResumesInPlaceAndAcrossPodRecreationOnItsKeptDisk(t *testing.T) {
	const newIssue = "LEGION-209"
	codexOptions := func(opts *Options) {
		keptVolumes(SandboxMicroVM)(opts)
		opts.Pod.Env = map[string]string{"LEGION_CODEX_BASE_URL": "https://models.example/v1", "LEGION_CODEX_MODEL": "codex-example"}
	}
	g := newRig(t, nil, withOptions(codexOptions))
	token, err := claim.NewToken(testProject, testTree, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, token, claim.RoleImplementer, testTree)
	spec.Backend = runtime.BackendCodex
	loc := g.spawn(spec)
	kept := g.sandbox(loc.Sandbox.Name)
	if kept == nil || !ownsKeptVolume(kept) {
		t.Fatal("the original Codex Sandbox does not own a kept issue volume")
	}
	for _, replaced := range []bool{false, true} {
		oldPod := loc.Sandbox.PodUID
		if err := g.r.Release(g.ctx, runtime.Known{Claim: token, Locator: &loc}); err != nil {
			t.Fatal(err)
		}
		if !replaced {
			secondRuntime(t, g, func(opts *Options) {
				codexOptions(opts)
				opts.Sandbox.Virtual = testVirtual()
				opts.Sandbox.Virtual.Issues = []string{testTree, newIssue}
			})()
			g.launcher(token)
			if !g.r.sandboxConfig.VirtualWorkspace(spec.Issue, spec.Repository.String()) {
				t.Fatal("the new configuration does not select the already launched issue for virtual placement")
			}
		}
		if replaced {
			g.recreatePod(loc.Sandbox.Name, oldPod)
		}
		spec = nextGeneration(spec, spec.Generation+1)
		spec.ResumeSessionID = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
		home := "/legion/scratch/state/implementer/codex/" + string(token) + "/1"
		spec.ResumeSessionFile = home + "/sessions/rollout-2026-01-01T12-00-00-" + spec.ResumeSessionID + ".jsonl"
		resumed, err := g.r.Resume(g.ctx, &loc, spec)
		if err != nil {
			t.Fatal(err)
		}
		if (resumed.Sandbox.PodUID != oldPod) != replaced {
			t.Fatalf("resume on %s after release from %s; pod replaced = %t", resumed.Sandbox.PodUID, oldPod, replaced)
		}
		pod := g.pod(resumed.Sandbox.Name)
		disk := slices.IndexFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == issueVolume })
		if disk < 0 || pod.Spec.Volumes[disk].PersistentVolumeClaim == nil ||
			pod.Spec.Volumes[disk].PersistentVolumeClaim.ClaimName != IssueClaimName(token) {
			t.Fatal("the resume pod does not use the original issue volume")
		}
		if virtual, err := g.r.VirtualWorkspaceOf(resumed); err != nil || virtual {
			t.Fatalf("the resumed issue pod must retain its native working copy: virtual=%t, err=%v", virtual, err)
		}
		if env := startEnv(lastStart(t, g, token)); env["CODEX_HOME"] != home || env["LEGION_CODEX_RESUME_TRANSCRIPT"] != spec.ResumeSessionFile {
			t.Fatal("resume did not name the recorded transcript in its original home")
		}
		if got := g.sandbox(resumed.Sandbox.Name); got == nil || got.UID != kept.UID ||
			!slices.EqualFunc(got.Spec.VolumeClaimTemplates, kept.Spec.VolumeClaimTemplates, sameClaimTemplate) {
			t.Fatal("selecting a virtual workspace changed the Sandbox or its kept claim template")
		}
		loc = resumed
	}
	different, err := claim.NewToken(testProject, newIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	newSpec := testSpec(t, different, claim.RoleImplementer, newIssue)
	newSpec.Backend = runtime.BackendCodex
	if !g.r.sandboxConfig.VirtualWorkspace(newSpec.Issue, newSpec.Repository.String()) {
		t.Fatal("the new issue is not selected for virtual placement")
	}
	if _, err := g.r.Spawn(g.ctx, newSpec); err == nil || !strings.Contains(err.Error(), "kept issue volume") {
		t.Fatalf("Codex launch for a newly selected virtual issue: %v", err)
	}
	if obj, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, SandboxName(different)); !apierrors.IsNotFound(err) {
		t.Fatalf("want no Sandbox for the refused virtual issue, got object=%t and err=%v", obj != nil, err)
	}
}
