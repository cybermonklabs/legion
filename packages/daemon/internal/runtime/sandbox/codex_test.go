package sandbox

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
			recreated := g.recreatePod(loc.Sandbox.Name, oldPod)
			// The recreated pod's launchers bind their role Secrets to it at their hello, as a live
			// pod's launchers do (LauncherResolver's bindAtHello, and
			// TestAPodTheControllerRecreatedIsBoundAtItsLaunchersHello); the rig's recreatePod connects
			// its sessions without a hello, so this says one. One hello binds every role's Secret, and it
			// is said as a role the resume does not start, so the implementer's session stays the one
			// the rig serves.
			if handler, _, reason := g.r.LauncherResolver()(rigLauncherHello(g, loc.Sandbox.Name, recreated, claim.RoleTester)); handler == nil {
				t.Fatalf("the tester launcher of the recreated pod %s was refused: %s", recreated, reason)
			}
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
