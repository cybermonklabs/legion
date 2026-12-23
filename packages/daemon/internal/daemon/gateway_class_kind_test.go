package daemon

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// The gateway-class mark's live proof (scripts/e2e/gateway-class-kind.sh, whose driver is
// gateway_class_live_test.go, built with -tags e2e) writes its legion.yaml, edits its Sandbox
// runtime's options and stands in for its image probe with what is here. They are untagged so `go
// test` holds them to the loader's and the boot's current contracts on every run: a change that
// refuses the proof's file, that stops the boot honouring the proof's edit of the runtime's
// options (overrides.editSandboxOptions), or that changes the type of its probe (overrides.probe),
// fails this package's tests, not the live proof the next time a kind cluster runs it.

// gatewayClassKindRepository is the repository every issue of the proof is on: public, so the
// pods' workspace-init and the repository cache clone it without GitHub asking for the
// placeholder provisioning token, and small. Its default branch is gatewayClassKindDefaultBranch.
var gatewayClassKindRepository = ghrepo.MustParse("octocat/Hello-World")

const gatewayClassKindDefaultBranch = "master"

// gatewayClassKindStub is the agent every role of every pod the proof's daemon launches runs: it
// sleeps, so each pod stays up and nothing dials a model, Dispatch or NATS. Its agent never
// registers, so the file's registration deadline (worker_boot_timeout_seconds times
// worker_boot_registration_deadline_intervals, an hour) is longer than the proof's run.
var gatewayClassKindStub = []string{"/bin/sh", "-c", "exec sleep infinity", "gateway-class-stub"}

// The daemon's API port and worker stream port in the driver's container, which has a network
// namespace of its own, so nothing else holds them; the restart of case 7 binds them again.
const (
	gatewayClassKindPort       = 18070
	gatewayClassKindStreamPort = 18071
)

// markUnneededPrefix is the start of the line a write of the mark ends with where the template
// already carries what its target wants (internal/runtime/sandbox's markUnneededLine, whose
// counter follows it). The daemon package's mark tests hold the other lines (markWrittenLog,
// markRefusedLog, markGoneLog in gateway_class_row_test.go).
const markUnneededPrefix = "sandbox runtime: the template already carries the mark the record needs (counter "

// gatewayClassKindFile is what the proof's legion.yaml names: the project and the namespace of
// its pods, the store, the driver container's own address on the kind network (host), which every
// pod dials the worker stream and the stand-ins at, the worker image, the cluster as kubeconfig's
// kubeContext, the NATS, Dispatch and Envoy listener the daemon is pointed at, and the run's kind
// broker (lib/kind-broker.sh), which is its runtime.kubernetes.agent_secrets.
type gatewayClassKindFile struct {
	project, namespace, dsn, host, image, kubeconfig, kubeContext, natsURL, dispatchURL, envoyURL string
	broker                                                                                        kindBroker
}

// writeGatewayClassKindConfig writes the proof's legion.yaml, and the token files it names, under
// dir, and answers its path: `controller: daemon` on runtime.kubernetes with the pods' small
// reservations, the API and the worker stream bound on every interface of the driver's container
// and advertised at its address (advertise_host), wake pacing off, so the proof's launches start
// as they are asked, room in the cap for every issue of the run and a P0 bound of 1, which case 2
// holds a P0 root at, no design gate, so handed-over roots start without a person's approval, no idle
// release, since no stub ever takes a turn and a release would delete the pods the proof reads, the
// stand-in shared leak check (liveLeakCheckSetting), and two GitHub Apps whose key command prints a
// placeholder, which the boot never uses: the driver hands the daemon placeholder App tokens
// (overrides.workflowTokens). The operator token is the package's own (testOperatorToken), which
// the harness's requests carry.
func writeGatewayClassKindConfig(t *testing.T, dir string, f gatewayClassKindFile) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{
		"envoy-token": "placeholder-envoy-token", "operator-token": testOperatorToken,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	leakCheck, err := liveLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	reservation := map[string]any{
		"cpu": "1", "cpu_request": "100m", "memory": "1Gi", "memory_request": "256Mi",
		"ephemeral_storage": "4Gi", "ephemeral_storage_request": "256Mi",
	}
	file := map[string]any{
		"project": f.project, "controller": string(config.ControllerLaunchDaemon), "postgres_dsn": f.dsn,
		"state_dir": filepath.Join(dir, "state"), "bind": "0.0.0.0", "advertise_host": f.host,
		"port": gatewayClassKindPort, "worker_stream_port": gatewayClassKindStreamPort,
		"daemon_url": fmt.Sprintf("http://%s:%d", f.host, gatewayClassKindPort),
		"envoy_url":  f.envoyURL, "envoy_token_file": "./envoy-token", "operator_token_file": "./operator-token",
		// The daemon is on dispatch_token_broker, as every daemon that writes Dispatch is: it
		// trades its own Dispatch token at the package's scratch broker (bootEnviron), and its
		// runtime.kubernetes.agent_secrets is the run's kind broker (lib/kind-broker.sh).
		"dispatch_url": f.dispatchURL, "dispatch_token_broker": true,
		"nats_urls": []string{f.natsURL}, "admission_cap": 12, "admission_p0_bound": 1,
		"worker_wakes_per_minute": 0, "worker_boot_timeout_seconds": 900, "worker_boot_registration_deadline_intervals": 4,
		"gates":      map[string]any{"design": []string{}},
		"leak_check": map[string]any{"repository": leakCheck.Repository.String(), "manifest_sha256": leakCheck.ManifestSHA256},
		"projects":   map[string]any{f.project: map[string]any{}},
		"github_apps": map[string]any{
			"implement": map[string]string{"app_id": "1", "private_key_command": "echo placeholder-private-key"},
			"review":    map[string]string{"app_id": "2", "private_key_command": "echo placeholder-private-key"},
		},
		"runtime": map[string]any{"kubernetes": map[string]any{
			"namespace": f.namespace, "image": f.image, "storage_class": "standard", "issue_volume": "1Gi",
			"kubeconfig": f.kubeconfig, "context": f.kubeContext, "session_store": "postgres", "session_dsn_secret": "SESSION_DSN",
			"idle_release": map[string]int{"idle_minutes": 0},
			"resources": map[string]any{
				"issue": reservation, "controller": reservation,
			},
			"repository_cache": map[string]any{"volume": "1Gi", "resources": reservation},
			// The pods run as the broker's worker account and trust the run's CA (kindBroker); the
			// controller's pod, which names no account of its own, runs as that account too.
			"pod":           f.broker.trustedBy(map[string]any{"env": map[string]string{}}),
			"agent_secrets": f.broker.agentSecrets(),
		}},
	}
	var body bytes.Buffer
	encoder := yaml.NewEncoder(&body)
	encoder.SetIndent(2)
	if err := encoder.Encode(file); err != nil {
		t.Fatalf("encode the proof's legion.yaml: %v", err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatalf("close the proof's legion.yaml encoder: %v", err)
	}
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// gatewayClassKindEdit is the proof's edit of its daemon's Sandbox runtime options
// (overrides.editSandboxOptions): every role runs the sleep stub, and the launch calls the
// proof's two holds (sandbox.Options.LaunchAfterTemplate and LaunchBeforeRunning).
func gatewayClassKindEdit(afterTemplate, beforeRunning func(context.Context, runtime.GatewayClassTarget)) func(*sandbox.Options) {
	return func(opts *sandbox.Options) {
		opts.Agent = gatewayClassKindStub
		opts.LaunchAfterTemplate, opts.LaunchBeforeRunning = afterTemplate, beforeRunning
	}
}

// gatewayClassKindProbe stands in for the image probe of the proof's daemon (overrides.probe): the
// real probe resolves the model of every agent the role prompts name, the kind cluster has no route
// for one, and so it would refuse every boot for a reason outside the mark, as share-volumes-kind.sh
// reads `legion probe-boot` refuse. It probes nothing and answers an empty report, whose capability
// gaps the boot logs and refuses none of.
func gatewayClassKindProbe(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
	return bootprobe.ImageReport{}, nil
}
