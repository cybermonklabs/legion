package sandbox

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func codexSandboxOptions(opts *Options) {
	keptVolumes(SandboxMicroVM)(opts)
	dispatchBroker(testTransitionToken)(opts)
	opts.Pod.Env = map[string]string{"LEGION_CODEX_BASE_URL": "https://models.example/v1", "LEGION_CODEX_MODEL": "codex-example"}
	opts.Pod.ServiceAccount = "example-worker"
	opts.Pod.Volumes = append(opts.Pod.Volumes, corev1.Volume{Name: "model-gateway", VolumeSource: corev1.VolumeSource{
		Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{
			ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: "models.example", Path: "token"},
		}}},
	}})
	opts.Pod.VolumeMounts = append(opts.Pod.VolumeMounts, corev1.VolumeMount{
		Name: "model-gateway", MountPath: "/var/run/operator", ReadOnly: true,
	})
}

func TestCodexSandboxRendersPrivateKeptHomeAndNoOhMyPiResume(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	codexSandboxOptions(&opts)
	opts.ListenerBroker = true
	opts.Pod.Env["CODEX_HOME"] = "/standalone"
	opts.Pod.Env["AGENT_SESSION_OMP_ID"] = "standalone"
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.AgentToken(testProject, testTree, "implementer")
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, token, claim.RoleImplementer, testTree)
	delete(spec.Secrets, "ENVOY_TOKEN")
	spec.Backend = "codex"
	spec.Model = "openai/gpt-6.2-sol-daybreak:xhigh"
	home := "/legion/scratch/state/implementer/codex/" + string(token) + "/1"
	l := launchOf(t, r, spec)
	start := launcherCommand(l, r)
	wantNoDispatchToken(t, "a Codex launch", start)
	work := filepath.Join(filepath.Dir(home), "work")
	if got := startEnv(start)[runtime.CodexWorkDirectoryVariable]; got != work {
		t.Fatalf("retained Codex working directory = %q, want %q", got, work)
	}
	if env := startEnv(start); env["AGENT_SECRETS_URL"] != keptBrokerURL || env["AGENT_SECRETS_KEY_DIR"] != "/var/run/legion/agent-secrets" ||
		env["AGENT_SECRETS_MACHINE_IDENTITY"] != "kubernetes" || env["AGENT_SECRETS_MACHINE_TOKEN_FILE"] != "/var/run/legion/agent-secrets-exchange/token" {
		t.Fatal("Codex launch omitted the role pod's broker enrollment or projected exchange token")
	}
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
	const roots = `[permissions.legion_worker.workspace_roots]
"/legion/repos/github.com/sjawhar/legion-smoke/.git" = true
"/legion/repos/github.com/sjawhar/legion-smoke/.jj" = true
"/legion/workspaces/sjawhar/legion-smoke" = true`
	if !slices.ContainsFunc(start.Argv, func(arg string) bool { return strings.Contains(arg, roots) }) {
		t.Fatal("native write roots do not cover the issue-local repository metadata and task workspaces")
	}
	if want := `"` + work + `" = true`; !slices.ContainsFunc(start.Argv, func(arg string) bool { return strings.Contains(arg, want) }) {
		t.Fatalf("the worker shell cannot write its exact retained working directory %s", work)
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
	t.Parallel()
	for _, kept := range []bool{false, true} {
		opts := testOptions()
		codexSandboxOptions(&opts)
		if !kept {
			opts.Sandbox = SandboxConfig{}
		} else {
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

func TestALatticeIssueRefusesABackendWithNoSaveHook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		sandbox func(*Lattice) SandboxConfig
	}{
		{"on gVisor", func(lattice *Lattice) SandboxConfig { return SandboxConfig{Lattice: lattice} }},
		{"on a microVM that keeps no volume", func(lattice *Lattice) SandboxConfig {
			return SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM(), Lattice: lattice}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			token, err := claim.AgentToken(testProject, testTree, "implementer")
			if err != nil {
				t.Fatal(err)
			}
			codex := testSpec(t, token, claim.RoleImplementer, testTree)
			codex.Backend = runtime.BackendCodex
			lattice := latticeFor(codex.Repository)
			lattice.Issues = []string{codex.Issue}
			opts := testOptions()
			codexSandboxOptions(&opts)
			opts.Sandbox = tc.sandbox(lattice)
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			if r.sandboxConfig.latticeWorkspace(codex.Issue, codex.Repository.String(), codex.KeepIssueVolume) == nil {
				t.Fatal("the Lattice block does not select the Codex launch's issue")
			}
			if _, err := r.prepare(codex); err == nil || !strings.Contains(err.Error(), "Lattice") || !strings.Contains(err.Error(), "save") {
				t.Errorf("the Codex launch on a Lattice issue = %v, want a refusal that names Lattice and its save request", err)
			}
			for _, spec := range []runtime.SpawnSpec{workerSpec(t), claudeWorkerSpec(t)} {
				if spec.Issue != codex.Issue {
					t.Fatalf("the %s launch is for issue %s, want the Codex launch's issue %s", runtime.Of(spec.Backend), spec.Issue, codex.Issue)
				}
				l, err := r.prepare(spec)
				if err != nil {
					t.Errorf("the %s launch on the same Lattice issue = %v, want it accepted", runtime.Of(spec.Backend), err)
				} else if l.lattice == nil {
					t.Errorf("the %s launch on the same issue has no Lattice workspace", runtime.Of(spec.Backend))
				}
			}
		})
	}
}

func TestCodexSandboxRefusesANewLaunchWithoutTheBroker(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(opts *Options) {
		codexSandboxOptions(opts)
		opts.DispatchURL, opts.Dispatch = "", DispatchCredential{}
	}))
	token, err := claim.NewToken(testProject, testTree, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, token, claim.RoleImplementer, testTree)
	spec.Backend = runtime.BackendCodex
	g.launcher(token)
	g.clearActions()
	if _, err := g.r.Spawn(g.ctx, spec); err == nil || !strings.Contains(err.Error(), "Codex requires a brokered Dispatch credential backed by its role pod's projected exchange identity") {
		t.Fatalf("Spawn = %v, want a broker identity refusal", err)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("a launch without the broker wrote %+v", writes)
	}
}

func TestCodexPhaseGrantWaitsForAKeptPodWithTheConfiguredIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		old        func(*Options)
	}{
		{"old enrollment without the exchange", "lacks the configured projected Codex broker identity", builtBeforeTheBroker},
		{"different exchange audience", "lacks the configured projected Codex broker identity", func(o *Options) {
			o.AgentSecrets.ExchangeAudience = "old-exchange-audience"
		}},
		{"different enrollment audience", "lacks the configured projected Codex broker identity", func(o *Options) {
			o.AgentSecrets.Audience = "old-enrollment-audience"
		}},
		{"exchange volume exists but the live container does not mount it", "lacks the configured projected Codex broker identity", nil},
		{"different ServiceAccount", "uses a different ServiceAccount for the Codex role's projected identity", func(o *Options) {
			o.Pod.ServiceAccount = "old-worker"
		}},
		{"different model audience", "lacks the configured projected Codex model gateway token", func(o *Options) {
			o.Pod.Volumes[0].Projected.Sources[0].ServiceAccountToken.Audience = "old-model-audience"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(func(o *Options) {
				codexSandboxOptions(o)
				if tc.old != nil {
					tc.old(o)
				}
			}))
			loc := g.spawn(rootSpec(t))
			if tc.old == nil {
				g.update(g.pod(loc.Sandbox.Name), func(pod *corev1.Pod) {
					for i := range pod.Spec.Containers {
						container := &pod.Spec.Containers[i]
						if container.Name == workerContainer {
							container.VolumeMounts = slices.DeleteFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool {
								return m.Name == agentSecretsExchangeVolume
							})
						}
					}
				})
			}
			r := secondRuntime(t, g, codexSandboxOptions)()
			token, err := claim.NewToken(testProject, testTree, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			spec := testSpec(t, token, claim.RoleImplementer, testTree)
			spec.Backend = runtime.BackendCodex
			g.launcher(token)
			g.clearActions()

			_, err = r.Spawn(g.ctx, spec)
			var waiting *runtime.AwaitingPodRound
			if !errors.As(err, &waiting) || waiting.Pod.Sandbox == nil || waiting.Pod.Sandbox.PodUID != loc.Sandbox.PodUID ||
				waiting.Reason != "pod "+loc.Sandbox.Name+" "+tc.want+"; replace the pod before starting Codex" {
				t.Fatalf("Spawn = %v, want a PodRound refusal for %s naming %q", err, loc.Sandbox.PodUID, tc.want)
			}
			if writes := g.writes(); len(writes) != 0 {
				t.Fatalf("Codex's refused phase grant wrote %+v", writes)
			}
			if sent := g.sent(token); len(sent) != 0 {
				t.Fatalf("Codex's refused phase grant sent frames to its launcher: %+v", sent)
			}

			if tc.name == "old enrollment without the exchange" {
				if next := g.spawn(claudeWorkerSpec(t)); next.Sandbox.PodUID != loc.Sandbox.PodUID {
					t.Fatal("the Claude role lost access to the kept pod")
				}
				if start := lastStart(t, g, workerToken); start.Files[dispatchTokenKey] != testTransitionToken {
					t.Fatal("the Claude role lost access to its Dispatch transition credential")
				}
			}
		})
	}
}

func TestCodexSandboxResumesInPlaceAndAcrossPodRecreationOnItsKeptDisk(t *testing.T) {
	t.Parallel()
	const newIssue = "LEGION-209"
	g := newRig(t, nil, withOptions(codexSandboxOptions))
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
				codexSandboxOptions(opts)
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

func scopedCodexOptions(opts *Options) {
	codexSandboxOptions(opts)
	opts.Sandbox.MicroVM.KeepVolume = false
}

func TestScopedCodexIssueKeepsItsDiskFromArchitectThroughPodReplacement(t *testing.T) {
	g := newRig(t, nil, withOptions(scopedCodexOptions))
	sibling := scopedIssueSpec(t, "LEGION-209", claim.RoleArchitect)
	siblingLoc := g.spawn(sibling)

	architect := rootSpec(t)
	architect.KeepIssueVolume = true
	architectLoc := g.spawn(architect)
	name := architectLoc.Sandbox.Name
	original := g.sandbox(name)
	if original == nil || !ownsKeptVolume(original) {
		t.Fatal("the selected issue's first architect did not launch with a kept issue volume")
	}
	assertDisk := func(loc runtime.Locator, kept bool) {
		t.Helper()
		s := g.sandbox(loc.Sandbox.Name)
		if s == nil || ownsKeptVolume(s) != kept {
			t.Fatalf("Sandbox of %s: want kept volume ownership %t", loc.Claim, kept)
		}
		disk := scopedIssueDisk(t, g.pod(s.Name))
		if kept {
			if disk.PersistentVolumeClaim == nil || disk.PersistentVolumeClaim.ClaimName != "issue-"+name ||
				s.UID != original.UID || !slices.EqualFunc(s.Spec.VolumeClaimTemplates, original.Spec.VolumeClaimTemplates, sameClaimTemplate) {
				t.Fatalf("Sandbox %s no longer owns and mounts the first architect's disk", s.Name)
			}
		} else if disk.Ephemeral == nil || len(s.Spec.VolumeClaimTemplates) != 0 {
			t.Fatalf("the unselected issue in %s no longer uses a pod-owned ephemeral volume", s.Name)
		}
		if actual := g.r.IssueKeepsVolume(launcherIssue(loc.Claim), s.CreationTimestamp.AddDate(0, 0, 1)); actual != kept {
			t.Fatalf("issue volume reader for %s reports kept=%t, want %t", loc.Claim, actual, kept)
		}
		object, err := encodeSandbox(*s)
		if err != nil {
			t.Fatal(err)
		}
		if refused, replacement := treeVolumeLayout(*object, issuePod{}, testProject, g.opts.IssueDisks()); refused != "" || replacement != "" {
			t.Fatalf("startup disk census for %s: refusal %q, replacement %q", loc.Claim, refused, replacement)
		}
		known := runtime.Known{Claim: loc.Claim, Locator: &loc}
		if drift, err := g.r.PodDrift(g.ctx, known); err != nil || len(drift) != 0 {
			t.Fatalf("PodDrift for %s's kept=%t disk: %v, err=%v", loc.Claim, kept, drift, err)
		}
	}
	assertDisk(architectLoc, true)
	if start := lastStart(t, g, architect.Claim); start.AgentExecutable == "" || slices.Contains(start.Argv, "codex-bridge") {
		t.Fatal("the selected issue's architect did not start with Oh My Pi")
	}

	implementer := scopedIssueSpec(t, testTree, claim.RoleImplementer)
	implementer.Backend = runtime.BackendCodex
	implementer.KeepIssueVolume = true
	loc := g.spawn(implementer)
	if loc.Sandbox.PodUID != architectLoc.Sandbox.PodUID || !slices.Contains(lastStart(t, g, implementer.Claim).Argv, "codex-bridge") {
		t.Fatal("the Codex implementer did not start in the architect's pod")
	}
	assertDisk(loc, true)
	if err := g.r.Release(g.ctx, runtime.Known{Claim: implementer.Claim, Locator: &loc}); err != nil {
		t.Fatal(err)
	}
	implementer = nextGeneration(implementer, 2)
	implementer.ResumeSessionID = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
	home := "/legion/scratch/state/implementer/codex/" + string(implementer.Claim) + "/1"
	implementer.ResumeSessionFile = home + "/sessions/rollout-2026-01-01T12-00-00-" + implementer.ResumeSessionID + ".jsonl"
	resumed, err := g.r.Resume(g.ctx, &loc, implementer)
	if err != nil || resumed.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("in-place Codex resume: %+v, err=%v", resumed, err)
	}
	assertDisk(resumed, true)

	if err := g.r.ReplaceIssuePod(g.ctx, testTree, resumed.Sandbox.PodUID, stillDue); err != nil {
		t.Fatal(err)
	}
	secondRuntime(t, g, scopedCodexOptions)()
	architect = nextGeneration(architect, 2)
	architect.KeepIssueVolume = false
	replacement := g.spawn(architect)
	if replacement.Sandbox.PodUID == architectLoc.Sandbox.PodUID {
		t.Fatal("the architect did not start in a replacement pod")
	}
	assertDisk(replacement, true)
	g.launcher(implementer.Claim)
	resumedAgain, err := g.r.Resume(g.ctx, &resumed, nextGeneration(implementer, 3))
	if err != nil || resumedAgain.Sandbox.PodUID != replacement.Sandbox.PodUID {
		t.Fatalf("Codex resume in the replacement pod: %+v, err=%v", resumedAgain, err)
	}
	if env := startEnv(lastStart(t, g, implementer.Claim)); env["CODEX_HOME"] != home || env["LEGION_CODEX_RESUME_TRANSCRIPT"] != implementer.ResumeSessionFile {
		t.Fatal("the replacement pod's Codex launcher lost the first transcript's location")
	}
	assertDisk(resumedAgain, true)

	assertDisk(siblingLoc, false)
	if pod := g.pod(siblingLoc.Sandbox.Name); string(pod.UID) != siblingLoc.Sandbox.PodUID {
		t.Fatal("the sibling's existing pod was replaced")
	}
	later := scopedIssueSpec(t, "LEGION-210", claim.RoleImplementer)
	assertDisk(g.spawn(later), false)
	for _, spec := range []runtime.SpawnSpec{sibling, later} {
		if start := lastStart(t, g, spec.Claim); start.AgentExecutable == "" || slices.Contains(start.Argv, "codex-bridge") {
			t.Fatalf("unselected issue %s did not start with Oh My Pi", spec.Issue)
		}
	}
	if g.r.sandboxConfig.MicroVM.KeepVolume {
		t.Fatal("selected launches changed the runtime's global keep_volume")
	}
}

func TestScopedCodexKeepsFilesystemWhenBlockWorkSelectsEveryIssue(t *testing.T) {
	g := newRig(t, nil, withOptions(func(opts *Options) {
		scopedCodexOptions(opts)
		opts.Sandbox.MicroVM.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: testWorkDiskWorkerImage}
	}))
	architect := rootSpec(t)
	architect.KeepIssueVolume = true
	keptBound := g.r.launchBound + max(0, g.r.keptVolumeBound-g.r.bootTimeout)
	if got := g.r.tryBound(launchOf(t, g.r, architect)); got != keptBound {
		t.Errorf("new retained filesystem launch bound = %s, want %s", got, keptBound)
	}
	loc := g.spawn(architect)
	s := g.sandbox(loc.Sandbox.Name)
	if s == nil || !ownsScopedVolume(s) || len(s.Spec.VolumeClaimTemplates) != 1 {
		t.Fatal("the selected issue lost its kept volume under global block_work")
	}
	if mode := s.Spec.VolumeClaimTemplates[0].Spec.VolumeMode; mode != nil && *mode != corev1.PersistentVolumeFilesystem {
		t.Fatalf("the selected issue's volume mode is %s, want Filesystem", *mode)
	}
	pod := g.pod(s.Name)
	disk := scopedIssueDisk(t, pod)
	if disk.PersistentVolumeClaim == nil || disk.PersistentVolumeClaim.ClaimName != IssueClaimName(architect.Claim) {
		t.Fatal("the pod does not mount the selected issue's kept claim")
	}
	for _, c := range slices.Concat(pod.Spec.InitContainers, pod.Spec.Containers) {
		if c.Name == "workdisk" || c.Name == "workdisk-seed" {
			t.Fatalf("the selected issue runs the block disk helper %s", c.Name)
		}
	}
	for _, name := range []string{initContainer, (issuePod{}).container()} {
		c := containerNamed(t, pod.Spec, name)
		if !slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool {
			return m.Name == issueVolume && m.MountPath == TreeRoot
		}) {
			t.Fatalf("%s does not use the retained volume at %s", c.Name, TreeRoot)
		}
	}
	architect.KeepIssueVolume = false
	if got := g.r.tryBound(launchOf(t, g.r, architect)); got != keptBound {
		t.Errorf("stored retained filesystem launch bound = %s, want %s", got, keptBound)
	}
	siblingSpec := scopedIssueSpec(t, "LEGION-209", claim.RoleArchitect)
	sibling := g.spawn(siblingSpec)
	other := g.sandbox(sibling.Sandbox.Name)
	if other == nil || !hasIssueBlockWork(&other.Spec.PodTemplate.Spec) || other.Spec.PodTemplate.Metadata.Annotations["legion.dev/workdisk-format"] == "" {
		t.Fatal("the unlisted issue's Sandbox template lacks a block disk or format authorization")
	}
	if p := g.pod(other.Name); p == nil || !hasIssueBlockWork(&p.Spec) {
		t.Fatal("the unlisted issue's pod did not receive the block disk")
	}
	selection := scopedIssueSpec(t, siblingSpec.Issue, claim.RoleImplementer)
	selection.KeepIssueVolume = true
	g.clearActions()
	if _, err := g.r.Spawn(g.ctx, selection); err == nil || !strings.Contains(err.Error(), "existing") || !strings.Contains(err.Error(), "volume") {
		t.Fatalf("launch over an existing block disk: %v", err)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("refused conversion wrote Kubernetes resources: %v", writes)
	}
	if kept := g.sandbox(other.Name); kept == nil || kept.UID != other.UID {
		t.Fatal("the unlisted issue lost its original Sandbox")
	}
	if kept := g.pod(other.Name); kept == nil || string(kept.UID) != sibling.Sandbox.PodUID {
		t.Fatal("the unlisted issue lost its original pod")
	}
	restarted := secondRuntime(t, g, scopedCodexOptions)()
	if got, want := restarted.tryBound(launchOf(t, restarted, siblingSpec)), restarted.launchBound+2*workDiskSeedDeadline; got != want {
		t.Errorf("stored block disk launch bound with the selection off = %s, want %s", got, want)
	}
}

func TestScopedCodexIssueUsesARetainedDiskWhenItsRepositoryDefaultsToVirtual(t *testing.T) {
	architect := rootSpec(t)
	ca := gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})
	g := newRig(t, []k8sruntime.Object{ca}, withOptions(func(opts *Options) {
		scopedCodexOptions(opts)
		opts.Sandbox.Virtual = testVirtual()
		opts.Sandbox.Virtual.Issues = nil
		opts.Sandbox.Virtual.Repositories = []string{architect.Repository.String()}
	}))
	sibling := scopedIssueSpec(t, "LEGION-209", claim.RoleArchitect)
	virtualLoc := g.spawn(sibling)
	if virtual, err := g.r.VirtualWorkspaceOf(virtualLoc); err != nil || !virtual {
		t.Fatalf("the unlisted sibling should use its repository's virtual workspace, virtual=%t err=%v", virtual, err)
	}
	sibling = nextGeneration(sibling, 2)
	sibling.KeepIssueVolume = true
	g.clearActions()
	if _, err := g.r.Spawn(g.ctx, sibling); err == nil || !strings.Contains(err.Error(), "existing Sandbox") {
		t.Fatalf("scoped launch over an existing virtual Sandbox: %v", err)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("the refused launch wrote Kubernetes resources: %v", writes)
	}

	architect.KeepIssueVolume = true
	loc := g.spawn(architect)
	if virtual, err := g.r.VirtualWorkspaceOf(loc); err != nil || virtual {
		t.Fatalf("the selected architect should use a native workspace, virtual=%t err=%v", virtual, err)
	}
	disk := scopedIssueDisk(t, g.pod(loc.Sandbox.Name))
	if s := g.sandbox(loc.Sandbox.Name); s == nil || !ownsScopedVolume(s) ||
		disk.PersistentVolumeClaim == nil || disk.PersistentVolumeClaim.ClaimName != IssueClaimName(architect.Claim) {
		t.Fatal("the selected architect must mount its issue's kept claim")
	}
	if pod := g.pod(virtualLoc.Sandbox.Name); pod == nil || string(pod.UID) != virtualLoc.Sandbox.PodUID {
		t.Fatal("the unselected sibling lost its existing virtual pod")
	}
}

func TestScopedCodexIssueLeavesOhMyPiOverlaysWithOhMyPiRoles(t *testing.T) {
	const architectOverlay = "/etc/legion-operator/architect.yml"
	g := newRig(t, nil, withOptions(func(opts *Options) {
		scopedCodexOptions(opts)
		operatorTells(opts, sharedOverlay)
		mountOverlay(opts, "operator-overlay", sharedOverlay, "operator.yml")
		mountOverlay(opts, "architect-overlay", architectOverlay, "architect.yml")
		mountOverlay(opts, "implementer-overlay", implementerOverlay, "implementer.yml")
		opts.RoleConfigFiles = map[claim.Role][]string{
			claim.RoleArchitect:   {architectOverlay},
			claim.RoleImplementer: {implementerOverlay},
		}
	}))
	architect := rootSpec(t)
	architect.KeepIssueVolume = true
	architectLoc := g.spawn(architect)
	if got, want := configuredWorkerOverlays(t, startEnv(lastStart(t, g, architect.Claim))["PI_CONFIG_FILES"], 1), sharedOverlay+":"+architectOverlay; got != want {
		t.Fatalf("the selected architect's PI_CONFIG_FILES = %q, want %q", got, want)
	}
	sibling := scopedIssueSpec(t, "LEGION-209", claim.RoleImplementer)
	g.spawn(sibling)
	if got, want := configuredWorkerOverlays(t, startEnv(lastStart(t, g, sibling.Claim))["PI_CONFIG_FILES"], 1), sharedOverlay+":"+implementerOverlay; got != want {
		t.Fatalf("the unselected implementer's PI_CONFIG_FILES = %q, want %q", got, want)
	}

	implementer := scopedIssueSpec(t, testTree, claim.RoleImplementer)
	implementer.Backend = runtime.BackendCodex
	implementer.KeepIssueVolume = true
	if files, present := startEnv(launcherCommand(launchOf(t, g.r, implementer), g.r))["PI_CONFIG_FILES"]; present {
		t.Errorf("a fresh Codex launcher names Oh My Pi overlays %q", files)
	}
	loc := g.spawn(implementer)
	if loc.Sandbox.PodUID != architectLoc.Sandbox.PodUID {
		t.Fatal("the Codex implementer did not use the existing architect pod")
	}
	if files, present := startEnv(lastStart(t, g, implementer.Claim))["PI_CONFIG_FILES"]; present {
		t.Errorf("the Codex implementer's launcher inherited PI_CONFIG_FILES=%q from the kept pod", files)
	}
}

func TestScopedCodexIssueAttributesOnlyCarriedExperimentArms(t *testing.T) {
	const instructions = "Include the observed result in your handoff."
	instructionPath := filepath.Join(t.TempDir(), "guidance.md")
	writeFile(t, instructionPath, instructions+"\n")
	variants := []runtime.Variant{alphaArms()[0], {Experiment: "guidance", Name: "on"}}
	cfg := config.Config{
		WorkerBackends: map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendOmp},
		CodexIssues:    []string{testTree},
	}
	logs := &lockedLog{}
	g := newRig(t, nil, withOptions(func(opts *Options) {
		scopedCodexOptions(opts)
		operatorTells(opts, sharedOverlay)
		mountOverlay(opts, "operator-overlay", sharedOverlay, "overlay.yml")
		mountOverlay(opts, "experiment-overlay", armOverlay, "alpha.yml")
		opts.ExperimentVariants = variants
		opts.Log = slogTo(logs)
	}))
	specFor := func(role claim.Role) runtime.SpawnSpec {
		spec := scopedIssueSpec(t, testTree, role)
		spec.Backend = cfg.BackendForIssue(spec.Issue, role)
		spec.KeepIssueVolume = cfg.CodexIssue(spec.Issue)
		spec.Variants = variants
		spec.Prompt.VariantInstructions = []runtime.VariantInstruction{
			{Experiment: "guidance", Arm: "on", Path: instructionPath},
		}
		return spec
	}
	implementer, architect := specFor(claim.RoleImplementer), specFor(claim.RoleArchitect)
	checkCodex := func(t *testing.T, loc runtime.Locator) {
		t.Helper()
		start := lastStart(t, g, loc.Claim)
		if start.Generation != loc.Sandbox.Generation || !slices.Contains(start.Argv, "codex-bridge") {
			t.Fatalf("missing native Codex start for generation %d", loc.Sandbox.Generation)
		}
		env := startEnv(start)
		attrs := env[runtime.SpendAttributesVariable]
		t.Run("instruction-only", func(t *testing.T) {
			_, arms, _ := strings.Cut(attrs, ",legion.arms=")
			if !slices.Contains(strings.Split(arms, "%2C"), "guidance%3Aon") {
				t.Errorf("Codex spend attributes = %q, want guidance:on", attrs)
			}
			if prompt := start.Files[runtime.SystemPromptFile]; !strings.HasSuffix(prompt, "\n\n"+instructions) {
				t.Errorf("Codex prompt = %q, want the instruction-only arm's text at the end", prompt)
			}
		})
		t.Run("overlay-arm", func(t *testing.T) {
			if files, present := env["PI_CONFIG_FILES"]; present {
				t.Errorf("Codex start has PI_CONFIG_FILES=%q, want it absent", files)
			}
			const want = "legion.issue=" + testTree + ",legion.role=implementer" + smokeRepositoryPair + ",legion.arms=guidance%3Aon"
			if attrs != want {
				t.Errorf("Codex spend attributes = %q, want %q without the alpha overlay arm", attrs, want)
			}
			generation := fmt.Sprintf("generation=%d ", start.Generation)
			exclusions := slices.DeleteFunc(linesHolding(logs.String(), "notCarried="), func(line string) bool {
				return !strings.Contains(line, "role=implementer ") || !strings.Contains(line, generation)
			})
			if len(exclusions) != 1 || !strings.Contains(exclusions[0], "notCarried=[alpha/on]") ||
				!strings.Contains(exclusions[0], "pod="+loc.Sandbox.PodUID) || !strings.Contains(exclusions[0], armOverlay) {
				t.Errorf("Codex generation %d exclusions = %q, want one record for pod %s naming notCarried=[alpha/on] and %s",
					start.Generation, exclusions, loc.Sandbox.PodUID, armOverlay)
			}
		})
	}
	checkArchitect := func(t *testing.T, loc, codex runtime.Locator) {
		t.Helper()
		start := lastStart(t, g, loc.Claim)
		if loc.Sandbox.PodUID != codex.Sandbox.PodUID || start.Generation != loc.Sandbox.Generation || start.AgentExecutable == "" {
			t.Fatal("the Oh My Pi architect did not start in the selected issue's pod")
		}
		env := startEnv(start)
		if got, want := configuredWorkerOverlays(t, env["PI_CONFIG_FILES"], start.Generation), sharedOverlay+":"+armOverlay; got != want {
			t.Errorf("Oh My Pi PI_CONFIG_FILES = %q, want %q", got, want)
		}
		const want = "legion.issue=" + testTree + ",legion.role=architect" + smokeRepositoryPair + ",legion.arms=alpha%3Aon%2Cguidance%3Aon"
		if got := env[runtime.SpendAttributesVariable]; got != want {
			t.Errorf("Oh My Pi spend attributes = %q, want %q", got, want)
		}
	}

	first := g.spawn(implementer)
	t.Run("first-pod", func(t *testing.T) { checkCodex(t, first) })
	owner := g.spawn(architect)
	t.Run("oh-my-pi", func(t *testing.T) { checkArchitect(t, owner, first) })

	implementer = nextGeneration(implementer, 2)
	implementer.ResumeSessionID = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
	implementer.ResumeSessionFile = "/legion/scratch/state/implementer/codex/" + string(implementer.Claim) +
		"/1/sessions/rollout-2026-01-01T12-00-00-" + implementer.ResumeSessionID + ".jsonl"
	kept, err := g.r.Resume(g.ctx, &first, implementer)
	if err != nil || kept.Sandbox.PodUID != first.Sandbox.PodUID {
		t.Fatalf("resume in the kept pod: %+v, err=%v", kept, err)
	}
	t.Run("kept-pod", func(t *testing.T) { checkCodex(t, kept) })

	if err := g.r.ReplaceIssuePod(g.ctx, testTree, kept.Sandbox.PodUID, stillDue); err != nil {
		t.Fatal(err)
	}
	replacement, err := g.r.Resume(g.ctx, &kept, nextGeneration(implementer, 3))
	if err != nil || replacement.Sandbox.PodUID == kept.Sandbox.PodUID {
		t.Fatalf("resume in the replacement pod: %+v, err=%v", replacement, err)
	}
	t.Run("replacement-pod", func(t *testing.T) { checkCodex(t, replacement) })
	owner = g.spawn(nextGeneration(architect, 2))
	t.Run("oh-my-pi-on-replacement", func(t *testing.T) { checkArchitect(t, owner, replacement) })
}

func TestScopedCodexIssueRefusesAnExistingEphemeralSandboxBeforeWriting(t *testing.T) {
	g := newRig(t, nil, withOptions(scopedCodexOptions))
	g.spawn(rootSpec(t))
	spec := scopedIssueSpec(t, testTree, claim.RoleImplementer)
	spec.Tree = "LEGION-210"
	spec.KeepIssueVolume = true
	g.clearActions()

	if _, err := g.r.Spawn(g.ctx, spec); err == nil || !strings.Contains(err.Error(), "existing") || !strings.Contains(err.Error(), "volume") {
		t.Fatalf("launch over an existing ephemeral workspace: %v", err)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("refused launch wrote Kubernetes resources: %v", writes)
	}
}

func TestScopedCodexIssueRefusesADiskChangeThatWouldDeleteItsVolume(t *testing.T) {
	g := newRig(t, nil, withOptions(scopedCodexOptions))
	spec := rootSpec(t)
	spec.KeepIssueVolume = true
	old := g.spawn(spec)
	before := g.sandbox(old.Sandbox.Name)
	compatibleDue := false
	if err := g.r.ReplaceIssuePod(g.ctx, testTree, old.Sandbox.PodUID, func(context.Context) error {
		compatibleDue = true
		return nil
	}); err != nil || !compatibleDue {
		t.Fatalf("replacement with the original disk was refused before authorization: due=%t, err=%v", compatibleDue, err)
	}
	spec = nextGeneration(spec, 2)
	current := g.spawn(spec)
	if current.Sandbox.PodUID == old.Sandbox.PodUID || g.sandbox(current.Sandbox.Name).UID != before.UID {
		t.Fatal("compatible replacement must take only the pod")
	}

	secondRuntime(t, g, func(opts *Options) {
		scopedCodexOptions(opts)
		opts.Sandbox.MicroVM.StorageClass = "different-disk-class"
	})()
	g.clearActions()
	if _, err := g.r.Spawn(g.ctx, nextGeneration(spec, 3)); err == nil || !strings.Contains(err.Error(), "preserve the issue's kept volume") {
		t.Fatalf("launch with an incompatible disk class: %v", err)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("refused launch wrote Kubernetes resources: %v", writes)
	}

	incompatibleDue := false
	if err := g.r.ReplaceIssuePod(g.ctx, testTree, current.Sandbox.PodUID, func(context.Context) error {
		incompatibleDue = true
		return nil
	}); err == nil || !strings.Contains(err.Error(), "preserve the issue's kept volume") || incompatibleDue {
		t.Fatalf("replacement with an incompatible disk: due=%t, err=%v", incompatibleDue, err)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("refused replacement wrote Kubernetes resources: %v", writes)
	}
	if pod := g.pod(current.Sandbox.Name); pod == nil || string(pod.UID) != current.Sandbox.PodUID {
		t.Fatal("the refused replacement took the live pod")
	}
}

func TestScopedCodexIssueRefusesStorageThatCannotBeKept(t *testing.T) {
	for name, options := range map[string]func(*Options){
		"gvisor": func(opts *Options) {
			scopedCodexOptions(opts)
			opts.Sandbox.Type = SandboxGVisor
		},
		"virtual": func(opts *Options) {
			scopedCodexOptions(opts)
			opts.Sandbox.Virtual = testVirtual()
			opts.Sandbox.Virtual.Issues = []string{testTree}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(options))
			architect := rootSpec(t)
			architect.KeepIssueVolume = true
			g.clearActions()
			if _, err := g.r.Spawn(g.ctx, architect); err == nil || !strings.Contains(err.Error(), "kept issue volume") {
				t.Fatalf("launch with %s placement: %v", name, err)
			}
			if writes := g.writes(); len(writes) != 0 {
				t.Fatalf("refused launch wrote Kubernetes resources: %v", writes)
			}
		})
	}
}

func scopedIssueSpec(t *testing.T, issue string, role claim.Role) runtime.SpawnSpec {
	t.Helper()
	token, err := claim.NewToken(testProject, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return testSpec(t, token, role, issue)
}

func scopedIssueDisk(t *testing.T, pod *corev1.Pod) corev1.VolumeSource {
	t.Helper()
	if pod != nil {
		for _, disk := range pod.Spec.Volumes {
			if disk.Name == issueVolume {
				return disk.VolumeSource
			}
		}
	}
	t.Fatal("pod does not mount an issue volume")
	return corev1.VolumeSource{}
}
