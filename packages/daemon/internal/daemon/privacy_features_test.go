package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// These are regression rows, not c-daemon-features' separate process proof. The pod rows use
// the placement rig's real Sandbox runtimes and launcher; only tmux records its runtime boundary.
func TestTheDaemonTurnsOffEachFeatureThatCannotRunPrivate(t *testing.T) {
	t.Parallel()
	t.Run("tmux", privacyFeatureTmux)
	t.Run("dispatchTokenTransition", privacyFeatureTransitionToken)
	t.Run("slackChannels", privacyFeatureSlackChannels)
	t.Run("spendRelay", privacyFeatureSpendRelay)
	t.Run("evalsToken", privacyFeatureEvalsToken)
	t.Run("sharedStoreArm", privacyFeatureSharedStoreArm)
}

func privacyFeatureTmux(t *testing.T) {
	cfg, board := newPrivacyDaemonBoard(t, "closing")
	cfg.Runtime = config.Runtime{Name: "tmux"}
	rt := fake.NewRuntime()
	// Workspace provisioning is not this row's boundary. Avoid a host clone when the held
	// launches are released; this fake still has no private-placement implementation.
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	o.privacyClock = clock
	var logs syncBuffer
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))
	var tokens []claim.Token
	for i, state := range []string{"closing", "private"} {
		if state == "private" {
			answer := privacyFixture(t, state)
			board.answer.Store(&answer)
			clock.AwaitArmed(t, "the tmux daemon's next privacy poll", 1)
			before := board.reads.Load()
			clock.Advance(privacy.PollInterval)
			testwait.Eventually(t, "the tmux daemon to read private after closing", func() bool { return board.reads.Load() > before })
		}
		issue := fmt.Sprintf("%s-%d", cfg.Project, 81020+i)
		tokens = append(tokens, d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect,
			Prompt: "tmux-private-feature-prompt", Task: "tmux-private-feature-task"}))
		testwait.Eventually(t, "the tmux launch to reach its privacy hold", func() bool {
			return strings.Count(logs.String(), "supervise: the privacy gate holds this launch") >= i+1
		})
		if starts := privacyStarts(rt); starts != 0 {
			t.Fatalf("%s tmux reached %d runtime starts", state, starts)
		}
		if files, err := filepath.Glob(filepath.Join(cfg.StateDir, "secrets", "*-"+runtime.SystemPromptFile)); err != nil || len(files) != 0 {
			t.Fatalf("%s tmux wrote generation prompts: %v, %v", state, files, err)
		}
		for _, token := range tokens {
			if got := d.claim(token); got.State != "launching" || got.Budgets.LaunchFailures != 0 {
				t.Fatalf("%s held claim = %+v, want launching without a charged failure", state, got)
			}
		}
	}
	board.readPublic()
	clock.AwaitArmed(t, "the public read that releases tmux work", 1)
	clock.Advance(privacy.PollInterval)
	for _, token := range tokens {
		testwait.Eventually(t, "the held tmux claim to start after public", func() bool {
			for _, call := range rt.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
					return true
				}
			}
			return false
		})
		prompt, err := runtime.ComposePrompt(lastLaunch(t, rt, token).Prompt)
		if err != nil || !strings.Contains(prompt, "tmux-private-feature-prompt") {
			t.Fatalf("released tmux prompt = %q, %v", prompt, err)
		}
	}
}

// The shim stand-in records the environment the real launcher gives its child. Pod-only
// properties are checked separately in the API server's rendered pod template.
func privacyFeatureRecorder(t *testing.T, o *sandbox.Options) {
	t.Helper()
	script := "#!/bin/sh\n/usr/bin/env -0 > \"$PLACEMENT_TEST_ENV_FILE\" || exit 1\n" +
		"printf ready > \"$PLACEMENT_TEST_ENV_FILE.ready\"\nexec sleep 600\n"
	if err := execfile.Write(o.Tools.Legion, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(o.Tools.Legion), "feature-role.md"), []byte("Run the feature regression role.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func privacyFeatureRead(r *transitionRig, state dispatch.PrivacyState) {
	r.t.Helper()
	var epoch *time.Time
	if state == dispatch.PrivacyClosing || state == dispatch.PrivacyPublic {
		since := time.Now().UTC()
		epoch = &since
	}
	r.set(state, epoch, true)
}

func privacyFeatureSpec(r *transitionRig, role claim.Role, generation uint64, issue string) runtime.SpawnSpec {
	r.t.Helper()
	if read := r.gate.Refresh(r.ctx); read.Err != nil {
		r.t.Fatal(read.Err)
	}
	spec := r.spec(role, generation)
	spec.Prompt.RolePromptPaths = []string{filepath.Join(filepath.Dir(r.publicOptions.Tools.Legion), "feature-role.md")}
	if role == claim.RoleController {
		spec.DefaultBranch = ""
	} else {
		spec.Issue, spec.Tree = issue, issue
		spec.Claim = mustClaimToken(r.t, issue, role)
	}
	return spec
}

type privacyFeatureEvidence struct {
	template corev1.PodTemplateSpec
	env      map[string]string
	files    map[string]string
	loc      runtime.Locator
}

func privacyFeatureLaunch(r *transitionRig, spec runtime.SpawnSpec) privacyFeatureEvidence {
	r.t.Helper()
	loc, err := r.router.Spawn(r.ctx, spec)
	if err != nil {
		r.t.Fatalf("launch %s: %v\npublic launcher: %s\nprivate launcher: %s", spec.Claim, err, r.publicPods.log(), r.privatePods.log())
	}
	return privacyFeatureLaunched(r, spec, loc)
}

func privacyFeatureLaunched(r *transitionRig, spec runtime.SpawnSpec, loc runtime.Locator) privacyFeatureEvidence {
	r.t.Helper()
	want := transitionPrivateNamespace
	if r.gate.Last().Privacy.State == dispatch.PrivacyPublic {
		want = sandboxNamespace
	}
	if loc.Sandbox == nil || loc.Sandbox.Namespace != want {
		r.t.Fatalf("launch placement = %+v, want %s", loc, want)
	}
	capture := spec.Env["PLACEMENT_TEST_ENV_FILE"]
	testwait.Eventually(r.t, "the launched generation to record its environment", func() bool {
		_, err := os.Stat(capture + ".ready")
		return err == nil
	})
	body, err := os.ReadFile(capture)
	if err != nil {
		r.t.Fatal(err)
	}
	evidence := privacyFeatureEvidence{template: transitionTemplate(r.t, r, loc), env: map[string]string{}, files: map[string]string{}, loc: loc}
	for _, pair := range strings.Split(string(body), "\x00") {
		if name, value, ok := strings.Cut(pair, "="); ok {
			evidence.env[name] = value
		}
	}
	if evidence.env["LEGION_ROLE"] != string(spec.Role) {
		r.t.Fatalf("captured environment is not the %s generation: %+v", spec.Role, evidence.env)
	}
	r.mu.Lock()
	dir := r.dirs[r.key(loc)+"/"+string(spec.Role)]
	r.mu.Unlock()
	dir = filepath.Join(dir, shimwire.GenerationDir(spec.Generation))
	entries, err := os.ReadDir(dir)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		contents, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			r.t.Fatal(err)
		}
		evidence.files[entry.Name()] = string(contents)
	}
	if evidence.files[runtime.SystemPromptFile] == "" {
		r.t.Fatal("the actual launcher wrote no generation prompt")
	}
	if spec.Role == claim.RoleController {
		// Each phase starts a new generation of the same controller claim.
		if err := r.router.Suspend(r.ctx, loc); err != nil {
			r.t.Fatal(err)
		}
	}
	return evidence
}

func (e privacyFeatureEvidence) forbids(t *testing.T, forbidden ...string) {
	t.Helper()
	for carrier, value := range map[string]any{"pod": e.template, "environment": e.env, "generation files and prompt": e.files} {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range forbidden {
			if strings.Contains(string(body), text) {
				t.Errorf("%s contains forbidden %q: %s", carrier, text, body)
			}
		}
	}
}

func privacyFeatureTransitionToken(t *testing.T) {
	const transition = "public-transition-private-feature-sentinel"
	r := newTransitionRig(t, dispatch.PrivacyPublic, nil, true, func(o *sandbox.Options) {
		brokeredPods(transition)(o)
		privacyFeatureRecorder(t, o)
	})
	for i, state := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate, dispatch.PrivacyPublic} {
		privacyFeatureRead(r, state)
		generation := uint64(3*i + 1)
		issue := fmt.Sprintf("LEGION-%d", 81100+i)
		spec := privacyFeatureSpec(r, claim.RoleReviewer, generation, issue)
		fresh := privacyFeatureLaunch(r, spec)
		fresh.forbids(t, transition, "DISPATCH_TOKEN_FILE")
		if fresh.env[shimwire.DispatchTokenBrokerVariable] != "1" {
			t.Fatalf("fresh %s generation did not trade its own identity", state)
		}
		controller := privacyFeatureLaunch(r, privacyFeatureSpec(r, claim.RoleController, generation, ""))
		controller.forbids(t, transition, "DISPATCH_TOKEN_FILE")

		// A fresh brokered pod cannot exercise the transition path. Recreate its API fixture
		// from a pre-exchange template, then launch into that kept pod, as the broker tests do.
		legacyUID := privacyFeatureLegacyPod(r, fresh.loc, issue)
		next := privacyFeatureSpec(r, claim.RoleTester, generation+1, issue)
		loc, err := r.router.Spawn(r.ctx, next)
		if state != dispatch.PrivacyPublic {
			if !errors.Is(err, runtime.ErrAwaitingPodRound) {
				if err == nil {
					privacyFeatureLaunched(r, next, loc).forbids(t, transition)
				}
				t.Fatalf("%s launch into a pod without exchange identity = %v, want its update-round hold", state, err)
			}
			if _, err := os.Stat(next.Env["PLACEMENT_TEST_ENV_FILE"] + ".ready"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s held transition launch ran its child: %v", state, err)
			}
			r.mu.Lock()
			dir := r.dirs[r.key(fresh.loc)+"/tester"]
			r.mu.Unlock()
			if _, err := os.Stat(filepath.Join(dir, shimwire.GenerationDir(next.Generation))); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s held transition launch wrote generation files: %v", state, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		public := privacyFeatureLaunched(r, next, loc)
		if loc.Sandbox.PodUID != legacyUID || public.files["DISPATCH_TOKEN"] != transition || public.env["DISPATCH_TOKEN_FILE"] == "" {
			t.Fatalf("public kept-pod control did not receive its configured transition token: locator %+v, files %+v, env %+v", loc, public.files, public.env)
		}
		if _, broker := public.env[shimwire.DispatchTokenBrokerVariable]; broker {
			t.Fatal("the public legacy-pod control falsely claimed an exchange identity")
		}
	}
}

// Recreate, rather than mutate, the live Pod: a legacy pod's immutable spec has no exchange
// projection. The existing controller/launcher fixtures still own its actual lifecycle.
func privacyFeatureLegacyPod(r *transitionRig, loc runtime.Locator, issue string) string {
	r.t.Helper()
	key := r.key(loc)
	template := transitionTemplate(r.t, r, loc)
	before := len(template.Spec.Volumes)
	template.Spec.Volumes = slices.DeleteFunc(template.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == exchangeVolume })
	if len(template.Spec.Volumes) != before-1 {
		r.t.Fatal("the legacy-pod fixture had no exchange projection to remove")
	}
	for _, containers := range [][]corev1.Container{template.Spec.Containers, template.Spec.InitContainers} {
		for i := range containers {
			containers[i].VolumeMounts = slices.DeleteFunc(containers[i].VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == exchangeVolume })
		}
	}
	body, err := json.Marshal(template)
	if err != nil {
		r.t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		r.t.Fatal(err)
	}
	r.api.onPodGone(key)
	r.api.mu.Lock()
	object := kubeClone(r.api.objects["sandboxes"][key])
	object["spec"].(map[string]any)["podTemplate"] = raw
	r.api.putLocked("sandboxes", key, object)
	r.api.deleteLocked("pods", key)
	r.api.mu.Unlock()
	r.api.reconcile()
	rt := r.public
	if loc.Sandbox.Namespace == transitionPrivateNamespace {
		rt = r.private
	}
	var uid string
	testwait.Eventually(r.t, "the runtime to observe the recreated legacy pod", func() bool {
		uid, _ = rt.IssuePod(issue)
		return uid != "" && uid != loc.Sandbox.PodUID
	})
	return uid
}

func privacyFeatureSlackChannels(t *testing.T) {
	channels := []string{"C_PRIVATE_FEATURE_ONE", "C_PRIVATE_FEATURE_TWO"}
	r := newTransitionRig(t, dispatch.PrivacyPublic, nil, true, func(o *sandbox.Options) {
		o.ControllerSlackChannels = channels
		privacyFeatureRecorder(t, o)
	})
	cfg := r.cfg
	cfg.Projects = map[string]config.Project{cfg.Project: {SlackChannels: channels}}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := &plan{project: "legion", privacy: r.gate, prompts: composer, repositories: newRepositories("LEGION", ghrepo.Renames{})}
	builder := launchSpecs(cfg, p, quietLogger(), false, nil)
	builder.appOwners = noAppOwners
	for i, state := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate, dispatch.PrivacyPublic} {
		privacyFeatureRead(r, state)
		spec := privacyFeatureSpec(r, claim.RoleController, uint64(i+1), "")
		built, err := builder.SpawnSpec(r.ctx, supervise.Claim{Token: spec.Claim, Project: spec.Project, Role: spec.Role})
		if err != nil {
			t.Fatal(err)
		}
		spec.Prompt = built.Prompt
		got := privacyFeatureLaunch(r, spec)
		if state == dispatch.PrivacyPublic {
			if got.env["LEGION_SLACK_CHANNELS"] != strings.Join(channels, ",") || !strings.Contains(got.files[runtime.SystemPromptFile], SlackChannelsFragment(channels)) {
				t.Fatalf("public controller lost its configured Slack environment or prompt: %+v", got)
			}
		} else {
			got.forbids(t, "LEGION_SLACK_CHANNELS", channels[0], channels[1], SlackChannelsFragment(channels))
		}
	}
	// A router read can change placement after the public controller prompt was resolved.
	for i, state := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate} {
		privacyFeatureRead(r, dispatch.PrivacyPublic)
		spec := privacyFeatureSpec(r, claim.RoleController, uint64(20+i), "")
		built, err := builder.SpawnSpec(r.ctx, supervise.Claim{Token: spec.Claim, Project: spec.Project, Role: spec.Role})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(built.Prompt.Addressing, SlackChannelsFragment(channels)) {
			t.Fatal("the public resolution did not contain the configured Slack fragment")
		}
		spec.Prompt = built.Prompt
		privacyFeatureRead(r, state)
		got := privacyFeatureLaunch(r, spec)
		got.forbids(t, "LEGION_SLACK_CHANNELS", channels[0], channels[1], SlackChannelsFragment(channels))
		if !strings.Contains(spec.Prompt.Addressing, SlackChannelsFragment(channels)) {
			t.Fatal("private placement mutated the caller's public prompt")
		}
	}
}

func privacyFeatureSpendRelay(t *testing.T) {
	const endpoint = "https://spend-relay.internal.example/private-feature-sentinel"
	const attributes = "acme.project=legion,acme.credential=private-feature-sentinel"
	r := newTransitionRig(t, dispatch.PrivacyPublic, nil, true, func(o *sandbox.Options) {
		o.Pod.Env = map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": endpoint, runtime.SpendAttributesVariable: attributes}
		privacyFeatureRecorder(t, o)
	})
	for i, state := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate, dispatch.PrivacyPublic} {
		privacyFeatureRead(r, state)
		for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleController} {
			spec := privacyFeatureSpec(r, role, uint64(i+1), fmt.Sprintf("LEGION-%d", 81200+i))
			got := privacyFeatureLaunch(r, spec)
			if state != dispatch.PrivacyPublic {
				got.forbids(t, "OTEL_EXPORTER_OTLP_ENDPOINT", endpoint, runtime.SpendAttributesVariable, attributes)
				continue
			}
			if got.env["OTEL_EXPORTER_OTLP_ENDPOINT"] != endpoint || got.env[runtime.SpendAttributesVariable] != runtime.SpendResourceAttributes(attributes, spec) {
				t.Fatalf("public %s lost its endpoint or composed spend attributes: %+v", role, got.env)
			}
		}
	}
}

func privacyFeatureEvalsToken(t *testing.T) {
	const secret, mount = "evals-write-token", "/etc/legion-private-feature-evals"
	r := newTransitionRig(t, dispatch.PrivacyPublic, nil, true, func(o *sandbox.Options) {
		o.Pod.Volumes = []corev1.Volume{{Name: secret, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secret}}}}
		o.Pod.VolumeMounts = []corev1.VolumeMount{{Name: secret, MountPath: mount, ReadOnly: true}}
		privacyFeatureRecorder(t, o)
	})
	for i, state := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate, dispatch.PrivacyPublic} {
		privacyFeatureRead(r, state)
		for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleController} {
			got := privacyFeatureLaunch(r, privacyFeatureSpec(r, role, uint64(i+1), fmt.Sprintf("LEGION-%d", 81300+i)))
			if state != dispatch.PrivacyPublic {
				got.forbids(t, secret, mount)
				continue
			}
			if !slices.ContainsFunc(got.template.Spec.Volumes, func(v corev1.Volume) bool {
				return v.Name == secret && v.Secret != nil && v.Secret.SecretName == secret
			}) {
				t.Fatalf("public %s mounts no configured evals Secret", role)
			}
			mounted := false
			for _, c := range got.template.Spec.Containers {
				mounted = mounted || slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == secret && m.MountPath == mount && m.ReadOnly })
			}
			if !mounted {
				t.Fatalf("public %s has no read-only evals-token mount", role)
			}
		}
	}
}

func privacyFeatureSharedStoreArm(t *testing.T) {
	cfg, overlayFiles, instructionText := privacyFeatureExperimentConfig(t)
	cfg.InitExperimentPolicy()
	r := newTransitionRig(t, dispatch.PrivacyPublic, nil, true, func(o *sandbox.Options) {
		o.Pod = sandbox.Pod(cfg.Runtime.Kubernetes.Pod)
		o.ExperimentVariants = experiment.DeclaredVariants(cfg.ExperimentsDeclared())
		privacyFeatureRecorder(t, o)
	})
	pool := isolatedOutboxPool(t)
	st, err := store.Open(r.ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	policy := experimentPolicy(cfg, r.gate)
	// Build consumers before the report, just as boot copies Config before its public probe.
	variants := launchVariants(st, cfg.ExperimentsDeclared(), cfg.StateDir, policy)
	records := record.NewStore()
	bucket := uint64(0)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ExperimentPolicy: policy,
		ExperimentSource: func(bound uint64) (uint64, error) {
			if bound != 3 {
				return 0, fmt.Errorf("experiment weight changed to %d, want its three original buckets", bound)
			}
			return bucket, nil
		}}, quietLogger())
	admission := admit.New(records, engine, 32, "LEGION", quietLogger())
	admission.UseExperiments(cfg.ExperimentsDeclared())
	admission.UseExperimentPolicy(policy)
	unknown := cfg.ExperimentsDeclared()
	report := bootprobe.ImageReport{OverlaySharedStore: map[string]bool{}}
	for _, path := range overlayFiles {
		shared, err := config.OverlaySharedStore(path)
		if err != nil {
			t.Fatal(err)
		}
		report.OverlaySharedStore[path] = shared
	}
	if len(report.OverlaySharedStore) != 2 || !report.OverlaySharedStore[overlayFiles[0]] || !report.OverlaySharedStore[overlayFiles[1]] {
		t.Fatalf("the real overlay classifier missed a configured shared store: %+v", report.OverlaySharedStore)
	}
	cfg.RecordOverlaySharedStore(report.OverlaySharedStore)
	declared := cfg.ExperimentsDeclared()
	for _, e := range declared {
		for _, arm := range e.Variants {
			if e.Name == "private-features" {
				want := config.SharedStorePresent
				if arm.Name == "instructions-only" {
					want = config.SharedStoreSafe
				}
				if arm.SharedStore != want {
					t.Fatalf("classified arm %s = %v, want %v", arm.Name, arm.SharedStore, want)
				}
			}
			if arm.InstructionsPath == "" {
				continue
			}
			contents, err := config.ReadVariantInstructions(e.Name, arm.Name, arm.InstructionsPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := config.WriteVariantInstructions(contents, cfg.StateDir, "legion", e.Name, arm); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Missing reports are not safe; classifying later must not rewrite an earlier snapshot.
	for _, e := range config.PrivateExperiments(unknown) {
		for _, arm := range e.Variants {
			if e.Name == "private-features" && arm.Excluded() != (arm.Name != "instructions-only") {
				t.Fatalf("unknown-file arm policy = %+v", arm)
			}
		}
	}
	readAssignments := func(key string) []record.Assignment {
		t.Helper()
		var rows []record.Assignment
		if err := store.Transact(r.ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			rows, err = records.AssignmentsOf(ctx, tx, key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	admitUnit := func(key string, draw uint64, want string) []record.Assignment {
		t.Helper()
		if read := r.gate.Refresh(r.ctx); read.Err != nil {
			t.Fatal(read.Err)
		}
		bucket = draw
		fact := intake.DispatchIssue{Key: key, Type: "issue.updated", Status: "todo", Title: key, Rank: "A", Seq: 1, HandedOver: true, ResolvedRepo: "acme/widgets"}
		if result, err := intake.ApplyFact(r.ctx, pool, "dispatch", key, fact, engine, admission); err != nil || result.Refusal != nil {
			t.Fatalf("admit %s = %+v, %v", key, result.Refusal, err)
		}
		rows := readAssignments(key)
		at := slices.IndexFunc(rows, func(row record.Assignment) bool { return row.Experiment == "private-features" })
		if at < 0 || rows[at].Variant != want || rows[at].Unit != "tree" || rows[at].DrawnAt == nil || rows[at].Plan != "" {
			t.Fatalf("%s assignments = %+v, want tree drawn into %q without a plan", key, rows, want)
		}
		return rows
	}
	arms := []string{"memory-store", "session-store", "instructions-only"}
	var before [3][]record.Assignment
	var oldKeys [3]string
	for i, arm := range arms {
		oldKeys[i] = fmt.Sprintf("LEGION-%d", 81400+i)
		before[i] = admitUnit(oldKeys[i], uint64(i), arm)
	}
	builder := memorySpecs(t, "")
	builder.project, builder.instructions, builder.variants = "legion", "", variants
	// Resolve while public, then change placement before Spawn. The private runtime must
	// recheck launch-local arm metadata without another assignment read.
	for phase, state := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate} {
		privacyFeatureRead(r, dispatch.PrivacyPublic)
		var resolved []runtime.SpawnSpec
		for i, arm := range arms {
			spec := privacyFeatureSpec(r, claim.RoleReviewer, uint64(50+phase*3+i), fmt.Sprintf("LEGION-%d", 81700+phase*10+i))
			spec.Tree = oldKeys[i]
			built, err := builder.SpawnSpec(r.ctx, supervise.Claim{Token: spec.Claim, Project: "legion", Issue: spec.Issue, Tree: spec.Tree, Role: spec.Role})
			if err != nil {
				t.Fatal(err)
			}
			if len(built.Variants) != 2 || built.Variants[0].Name != arm || len(built.Prompt.VariantInstructionsPaths) != 2 {
				t.Fatalf("the public resolution omitted %s before the placement race: %+v", arm, built)
			}
			spec.Variants, spec.VariantPrivacy, spec.Prompt = built.Variants, built.VariantPrivacy, built.Prompt
			if i < 2 && (len(spec.VariantPrivacy) != 1 || spec.VariantPrivacy[0].Safe) {
				t.Fatalf("the public %s resolution lost its shared-store classification: %+v", arm, spec.VariantPrivacy)
			}
			resolved = append(resolved, spec)
		}
		privacyFeatureRead(r, state)
		for i, spec := range resolved {
			got := privacyFeatureLaunch(r, spec)
			got.forbids(t, overlayFiles[0], overlayFiles[1], "feature-overlays", runtime.SpendAttributesVariable)
			if !strings.Contains(got.files[runtime.SystemPromptFile], instructionText[3]) {
				t.Fatalf("%s placement discarded safe instructions beside a public-resolved shared arm", state)
			}
			if i < 2 {
				got.forbids(t, instructionText[i], arms[i])
			} else if !strings.Contains(got.files[runtime.SystemPromptFile], instructionText[i]) {
				t.Fatalf("%s placement discarded the public-resolved instructions-only control", state)
			}
		}
	}
	for phase, state := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate, dispatch.PrivacyPublic} {
		privacyFeatureRead(r, state)
		for i, arm := range arms {
			want := arm
			if state != dispatch.PrivacyPublic && i < 2 {
				want = ""
			}
			admitUnit(fmt.Sprintf("LEGION-%d", 81500+phase*10+i), uint64(i), want)
			// Launch a new issue of each unit drawn before closing. The assignment is read
			// from the real store, while each phase gets a fresh placement-local Sandbox.
			spec := privacyFeatureSpec(r, claim.RoleReviewer, uint64(phase*3+i+1), fmt.Sprintf("LEGION-%d", 81600+phase*10+i))
			spec.Tree = oldKeys[i]
			built, err := builder.SpawnSpec(r.ctx, supervise.Claim{Token: spec.Claim, Project: "legion", Issue: spec.Issue, Tree: spec.Tree, Role: spec.Role})
			if err != nil {
				t.Fatal(err)
			}
			spec.Variants, spec.VariantPrivacy, spec.Prompt = built.Variants, built.VariantPrivacy, built.Prompt
			got := privacyFeatureLaunch(r, spec)
			if !strings.Contains(got.files[runtime.SystemPromptFile], instructionText[3]) {
				t.Fatalf("%s lost the coexisting instructions-only arm", state)
			}
			if want == "" {
				if len(spec.Variants) != 1 || spec.Variants[0].Experiment != "coexisting-instructions" || len(spec.Prompt.VariantInstructionsPaths) != 1 {
					t.Fatalf("%s retained %s arm at launch: %+v", state, arm, spec)
				}
				got.forbids(t, overlayFiles[i], instructionText[i], "private-features:"+arm, arm, "feature-overlays")
			} else {
				if len(spec.Variants) != 2 || spec.Variants[0].Name != arm || !strings.Contains(got.files[runtime.SystemPromptFile], instructionText[i]) {
					t.Fatalf("%s %s lost its allowed arm or instructions: %+v", state, arm, spec)
				}
				if i < 2 && got.env["PI_CONFIG_FILES"] != overlayFiles[i] {
					t.Fatalf("public %s PI_CONFIG_FILES = %q, want %s", arm, got.env["PI_CONFIG_FILES"], overlayFiles[i])
				}
				if state == dispatch.PrivacyPublic && !strings.Contains(got.env[runtime.SpendAttributesVariable], "legion.arms=private-features%3A"+arm) {
					t.Fatalf("public %s has no experiment spend label: %+v", arm, got.env)
				}
				if state != dispatch.PrivacyPublic && i == 2 {
					got.forbids(t, overlayFiles[0], overlayFiles[1], instructionText[0], instructionText[1], "feature-overlays", runtime.SpendAttributesVariable)
				}
			}
			if after := readAssignments(oldKeys[i]); !reflect.DeepEqual(after, before[i]) {
				t.Fatalf("%s rewrote pre-closing assignments: before %+v, after %+v", state, before[i], after)
			}
		}
		// A private probe's empty report cannot erase the public per-file verdicts.
		cfg.RecordOverlaySharedStore(bootprobe.ImageReport{}.OverlaySharedStore)
		if !reflect.DeepEqual(cfg.ExperimentsDeclared(), declared) {
			t.Fatal("an empty report erased the public overlay classifications")
		}
	}
}

func privacyFeatureExperimentConfig(t *testing.T) (config.Config, []string, []string) {
	t.Helper()
	dir := t.TempDir()
	overlays := []string{filepath.Join(dir, "memory.yml"), filepath.Join(dir, "session.yml")}
	bodies := []string{"memory:\n  backend: hindsight\nhindsight:\n  apiUrl: https://memory.internal.example\n", "session:\n  storage: sql\n  sql:\n    dsnFile: /etc/shared-session/dsn\n"}
	instructions := []string{"memory-store-private-feature-instructions", "session-store-private-feature-instructions", "instructions-only-private-feature-control", "coexisting-safe-instructions-private-feature-control"}
	for i, path := range overlays {
		if err := os.WriteFile(path, []byte(bodies[i]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i, text := range instructions {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("arm-%d.md", i)), []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	body := fmt.Sprintf(`project: LEGION
state_dir: %q
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
bind: 10.0.0.5
daemon_url: http://10.0.0.5:13370
envoy_url: http://envoy.internal.example:9020
nats_urls: [nats://nats.internal.example:4222]
envoy_token_file: /var/run/legion/ENVOY_TOKEN
operator_token_file: /var/run/legion/OPERATOR_TOKEN
dispatch_url: https://dispatch.internal.example
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
github_apps:
  implement: {app_id: "1", private_key_command: "exit 1"}
  review: {app_id: "2", private_key_command: "exit 1"}
projects:
  LEGION:
    experiments:
      private-features:
        mode: random
        unit: tree
        variants:
          - {name: memory-store, config_files: [%q], instructions: %q}
          - {name: session-store, config_files: [%q], instructions: %q}
          - {name: instructions-only, instructions: %q}
      coexisting-instructions:
        mode: on
        unit: tree
        on_variant: instructions-only
        variants:
          - {name: instructions-only, instructions: %q}
          - {name: control}
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/example/worker@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    storage_class: standard
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    pod:
      volumes: [{name: feature-overlays, config_map: {name: feature-overlays}}]
      volume_mounts: [{volume: feature-overlays, mount_path: %q}]
`, filepath.Join(dir, "state"), overlays[0], filepath.Join(dir, "arm-0.md"), overlays[1], filepath.Join(dir, "arm-1.md"), filepath.Join(dir, "arm-2.md"), filepath.Join(dir, "arm-3.md"), dir)
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadForValidation(path, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	return cfg, overlays, instructions
}
