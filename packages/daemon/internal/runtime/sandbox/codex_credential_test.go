package sandbox

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const codexTestCommand = `mint-gateway-key --account="$GATEWAY_ACCOUNT"`

func codexSignedInBy(command string, projected bool) func(*Options) {
	return func(opts *Options) {
		codexSandboxOptions(opts)
		opts.ModelKeyCommand = command
		if !projected {
			opts.Pod.Volumes = slices.DeleteFunc(opts.Pod.Volumes, func(v corev1.Volume) bool { return v.Name == "model-gateway" })
			opts.Pod.VolumeMounts = slices.DeleteFunc(opts.Pod.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == "model-gateway" })
		}
	}
}

func codexImplementerSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	token, err := claim.NewToken(testProject, testTree, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, token, claim.RoleImplementer, testTree)
	spec.Backend = runtime.BackendCodex
	return spec
}

func TestACodexPodNeedsTheKeyCommandOrAProjectedToken(t *testing.T) {
	t.Parallel()
	const projection = "/var/run/operator/token"
	for _, tc := range []struct {
		name, command string
		projected     bool
		wantTokenFile string
		refusals      []string
	}{
		{name: "the key command alone", command: codexTestCommand},
		{name: "the projected token alone", projected: true, wantTokenFile: projection},
		{name: "both", command: codexTestCommand, projected: true, wantTokenFile: projection},
		{name: "neither", refusals: []string{"model_key_command", projection}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := testOptions()
			codexSignedInBy(tc.command, tc.projected)(&opts)
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			spec := codexImplementerSpec(t)
			if len(tc.refusals) > 0 {
				_, err := r.prepare(spec)
				for _, want := range tc.refusals {
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("prepare = %v, want a refusal naming %s", err, want)
					}
				}
				return
			}
			argv := launcherCommand(launchOf(t, r, spec), r).Argv
			script := slices.Index(argv, "legion-codex")
			if script < 0 || len(argv) < script+4 {
				t.Fatalf("the pod runs no Codex start script: %q", argv)
			}
			config, tokenFile := argv[script+1], argv[script+3]
			if tokenFile != tc.wantTokenFile {
				t.Errorf("the start script checks and hides the token file %q, want %q", tokenFile, tc.wantTokenFile)
			}
			quoted, err := json.Marshal(codexTestCommand)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(config, string(quoted)); got != (tc.command != "") {
				t.Errorf("config.toml runs the deployment's command: %t, want %t:\n%s", got, tc.command != "", config)
			}
			if got := strings.Contains(config, projection); got != (tc.command == "") {
				t.Errorf("config.toml reads the projected token: %t, want %t:\n%s", got, tc.command == "", config)
			}
		})
	}
}

func TestARunningPodWithNoProjectedTokenTakesACodexRoleTheKeyCommandSignsIn(t *testing.T) {
	g := newRig(t, nil, withOptions(codexSignedInBy(codexTestCommand, false)))
	pod := g.spawn(rootSpec(t))
	if codex := g.spawn(codexImplementerSpec(t)); codex.Sandbox.PodUID != pod.Sandbox.PodUID {
		t.Fatalf("the Codex role started in pod %s, want the issue's running pod %s", codex.Sandbox.PodUID, pod.Sandbox.PodUID)
	}
}

func TestARunningPodWhoseProjectedTokenIsNotItsDeploymentsWaitsForItsRoundBesideAKeyCommand(t *testing.T) {
	for _, tc := range []struct {
		name            string
		built, deployed bool
		want            string
	}{
		{"a pod without the token", false, true, "lacks the configured projected Codex model gateway token"},
		{"a pod with a token no longer configured", true, false, "carries a projected Codex model gateway token its deployment no longer configures"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(codexSignedInBy(codexTestCommand, tc.built)))
			pod := g.spawn(rootSpec(t))
			r := secondRuntime(t, g, codexSignedInBy(codexTestCommand, tc.deployed))()
			spec := codexImplementerSpec(t)
			g.launcher(spec.Claim)
			_, err := r.Spawn(g.ctx, spec)
			var waiting *runtime.AwaitingPodRound
			if !errors.As(err, &waiting) || waiting.Pod.Sandbox == nil || waiting.Pod.Sandbox.PodUID != pod.Sandbox.PodUID ||
				!strings.Contains(waiting.Reason, tc.want) {
				t.Fatalf("Spawn = %v, want the launch to wait for the pod's replacement because it %s", err, tc.want)
			}
		})
	}
}
