package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// The gateway-class mark's live proof (scripts/e2e/gateway-class-kind.sh, whose driver is
// gateway_class_live_test.go, built with -tags e2e) writes its legion.yaml, edits its Sandbox
// runtime's options and stands in for its image probe with what is here. They are untagged so `go
// test` holds them to the loader's and the boot's current contracts on every run: a change that
// refuses the proof's file, or that stops the boot honouring the proof's edit of the runtime's
// options (overrides.editSandboxOptions) or its probe (overrides.probe), fails this package's
// tests, not the live proof the next time a kind cluster runs it.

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

// gatewayClassKindResources is the proof's runtime.kubernetes reservations: a tenth of a CPU and a
// quarter of a GiB requested by each issue pod, the controller's pod and the repository cache, so
// the dozen issue pods of the proof's run fit on the one node of a kind cluster on a GitHub-hosted
// runner (4 CPUs, 16 GiB) beside the control plane, Agent Sandbox's controller and the image
// probe's pod, whose reservation is the daemon's own. The agent is a sleep stub, so the pods need
// little but the launcher and the provision's git and jj.
const gatewayClassKindResources = `    resources:
      issue: {cpu: 1, cpu_request: 100m, memory: 1Gi, memory_request: 256Mi, ephemeral_storage: 4Gi, ephemeral_storage_request: 256Mi}
      controller: {cpu: 1, cpu_request: 100m, memory: 1Gi, memory_request: 256Mi, ephemeral_storage: 4Gi, ephemeral_storage_request: 256Mi}
    repository_cache:
      volume: 1Gi
      resources: {cpu: 1, cpu_request: 100m, memory: 1Gi, memory_request: 256Mi, ephemeral_storage: 4Gi, ephemeral_storage_request: 256Mi}
`

// gatewayClassKindFile is what the proof's legion.yaml names: the project and the namespace of
// its pods, the store, the driver container's own address on the kind network (host), which every
// pod dials the worker stream and the stand-ins at, the worker image, the cluster as kubeconfig's
// kubeContext, and the NATS, Dispatch and Envoy listener the daemon is pointed at.
type gatewayClassKindFile struct {
	project, namespace, dsn, host, image, kubeconfig, kubeContext, natsURL, dispatchURL, envoyURL string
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
		"envoy-token": "placeholder-envoy-token", "operator-token": testOperatorToken, "dispatch-token": workflowDispatchToken,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	leakCheck, err := liveLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`project: %[1]s
controller: daemon
postgres_dsn: %[2]s
state_dir: %[3]s
bind: 0.0.0.0
advertise_host: %[4]s
port: %[5]d
worker_stream_port: %[6]d
daemon_url: http://%[4]s:%[5]d
envoy_url: %[7]s
envoy_token_file: ./envoy-token
operator_token_file: ./operator-token
dispatch_url: %[8]s
dispatch_token_file: ./dispatch-token
nats_urls: [%[9]s]
admission_cap: 12
admission_p0_bound: 1
worker_wakes_per_minute: 0
worker_boot_timeout_seconds: 900
worker_boot_registration_deadline_intervals: 4
gates:
  design: []
leak_check:
  repository: %[10]s
  manifest_sha256: %[11]s
projects:
  %[1]s: {}
github_apps:
  implement: { app_id: "1", private_key_command: "echo placeholder-private-key" }
  review: { app_id: "2", private_key_command: "echo placeholder-private-key" }
runtime:
  kubernetes:
    namespace: %[12]s
    image: %[13]s
    storage_class: standard
    issue_volume: 1Gi
    kubeconfig: %[14]s
    context: %[15]s
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    idle_release: {idle_minutes: 0}
%[16]s`, f.project, f.dsn, filepath.Join(dir, "state"), f.host, gatewayClassKindPort, gatewayClassKindStreamPort, f.envoyURL,
		f.dispatchURL, f.natsURL, leakCheck.Repository.String(), leakCheck.ManifestSHA256, f.namespace, f.image, f.kubeconfig, f.kubeContext,
		gatewayClassKindResources)
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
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

// The live proof's legion.yaml passes the loader `legion start` reads it with (config.Load, which
// runs the Apps' key commands) as a `controller: daemon` deployment on runtime.kubernetes with the
// settings the proof's cases rest on, the providers Secret the driver creates holds the key the
// file names, and the boot builds the Sandbox runtime's options from it with the proof's edit
// applied after its own wiring (prepareSandbox): the stub agent and both holds, beside the
// callback of a refused mark the boot gives every launch; and the boot's image probe is the
// proof's stand-in.
func TestGatewayClassKindProofsLegionYAMLLoadsAsADaemonLaunchedControllerOnKubernetes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	image := "ghcr.io/cybermonklabs/legion-worker@sha256:" + strings.Repeat("a", 64)
	path := writeGatewayClassKindConfig(t, dir, gatewayClassKindFile{
		project: "GWMARK", namespace: "legion", dsn: "postgres://postgres:p@legion-gateway-class-pg:5432/gw_head?sslmode=disable",
		host: "192.0.2.10", image: image, kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", ""), kubeContext: "test",
		natsURL: "nats://legion-gateway-class-nats-head:4222", dispatchURL: "http://192.0.2.10:18080", envoyURL: "http://192.0.2.10:18090",
	})
	cfg, err := config.Load(path, nil)
	if err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
	k := cfg.Runtime.Kubernetes
	if cfg.ControllerLaunch != config.ControllerLaunchDaemon || cfg.Runtime.Name != "kubernetes" || k == nil {
		t.Fatalf("the proof's file loads as controller %q on runtime %q, want daemon on kubernetes", cfg.ControllerLaunch, cfg.Runtime.Name)
	}
	if k.Namespace != "legion" || k.Image != image || k.Context != "test" || k.StorageClass != "standard" {
		t.Errorf("runtime.kubernetes is namespace %q image %q context %q storage class %q", k.Namespace, k.Image, k.Context, k.StorageClass)
	}
	if cfg.Bind != "0.0.0.0" || cfg.AdvertiseHost != "192.0.2.10" || cfg.Port != gatewayClassKindPort || cfg.WorkerStreamPort != gatewayClassKindStreamPort {
		t.Errorf("the daemon binds %s:%d (worker stream %d) advertised at %s", cfg.Bind, cfg.Port, cfg.WorkerStreamPort, cfg.AdvertiseHost)
	}
	if cfg.WorkerWakesPerMinute != 0 || cfg.AdmissionCap != 12 || cfg.AdmissionP0Bound == nil || *cfg.AdmissionP0Bound != 1 || len(cfg.Gates.Design) != 0 {
		t.Errorf("wake pacing %d a minute, admission cap %d, P0 bound %v, design gate %v; want 0, 12, 1 and none",
			cfg.WorkerWakesPerMinute, cfg.AdmissionCap, cfg.AdmissionP0Bound, cfg.Gates.Design)
	}
	if deadline := cfg.WorkerBootTimeout * time.Duration(cfg.WorkerBootRegistrationDeadlineIntervals); deadline < time.Hour {
		t.Errorf("the registration deadline is %s, want at least an hour: no stub agent registers, and a deadline inside the run fails its launches", deadline)
	}
	if k.IdleRelease.Releases() {
		t.Errorf("runtime.kubernetes.idle_release releases a pod idle %s: no stub takes a turn, so every pod of the proof would be released", k.IdleRelease.Idle())
	}
	leakCheck, err := liveLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LeakCheck != leakCheck {
		t.Errorf("leak_check loads as %+v, want the stand-in setting %+v", cfg.LeakCheck, leakCheck)
	}
	if !slices.Equal(cfg.NatsURLs, []string{"nats://legion-gateway-class-nats-head:4222"}) || cfg.DispatchURL != "http://192.0.2.10:18080" {
		t.Errorf("nats_urls %v, dispatch_url %s", cfg.NatsURLs, cfg.DispatchURL)
	}
	if token, err := os.ReadFile(cfg.OperatorTokenFile); err != nil || strings.TrimSpace(string(token)) != testOperatorToken {
		t.Errorf("the operator token file holds %q (%v), want the harness's own", token, err)
	}
	for kind, reservation := range map[string]config.Reservation{"issue": k.Resources.Issue, "controller": k.Resources.Controller, "repository cache": k.RepositoryCache.Resources} {
		for _, request := range []struct {
			name      corev1.ResourceName
			got, want string
		}{
			{corev1.ResourceCPU, reservation.CPURequest, "100m"},
			{corev1.ResourceMemory, reservation.MemoryRequest, "256Mi"},
			{corev1.ResourceEphemeralStorage, reservation.EphemeralStorageRequest, "256Mi"},
		} {
			if got, want := resource.MustParse(request.got), resource.MustParse(request.want); got.Cmp(want) != 0 {
				t.Errorf("the %s reservation requests %s %s, want %s", kind, request.name, request.got, request.want)
			}
		}
	}
	requireLiveProvidersSecret(t, cfg)

	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	reads, err := readSandbox(cfg, project, sandbox.DispatchCredential{Bearer: workflowDispatchToken}, "", lookup(nil), quietLogger())
	if err != nil {
		t.Fatalf("the boot's read of the runtime's options: %v", err)
	}
	var held []string
	hold := func(point string) func(context.Context, runtime.GatewayClassTarget) {
		return func(_ context.Context, target runtime.GatewayClassTarget) {
			held = append(held, point+" "+target.Issue)
		}
	}
	var seen *sandbox.Options
	probed := false
	o := overrides{editSandboxOptions: func(opts *sandbox.Options) {
		gatewayClassKindEdit(hold("after-template"), hold("before-running"))(opts)
		copied := *opts
		seen = &copied
	}, probe: func(ctx context.Context, rt runtime.Runtime) (bootprobe.ImageReport, error) {
		probed = true
		return gatewayClassKindProbe(ctx, rt)
	}}
	p := &plan{project: project}
	if err := prepareSandbox(cfg, o, reads, p); err != nil {
		t.Fatalf("prepareSandbox: %v", err)
	}
	switch {
	case seen == nil:
		t.Fatal("prepareSandbox never called the proof's edit of the runtime's options")
	case p.newRuntime == nil:
		t.Fatal("prepareSandbox built no runtime factory")
	case seen.LaunchMarkRefused == nil:
		t.Fatal("the proof's edit ran before the boot gave the launches the callback of a refused mark: the edit must come after the boot's own wiring")
	case !slices.Equal(seen.Agent, gatewayClassKindStub):
		t.Fatalf("the runtime's agent is %q, want the stub %q", seen.Agent, gatewayClassKindStub)
	case seen.LaunchAfterTemplate == nil || seen.LaunchBeforeRunning == nil:
		t.Fatal("the proof's edit left a hold of the launch unset")
	}
	seen.LaunchAfterTemplate(context.Background(), runtime.GatewayClassTarget{Issue: "GWMARK-1"})
	seen.LaunchBeforeRunning(context.Background(), runtime.GatewayClassTarget{Issue: "GWMARK-2"})
	if want := []string{"after-template GWMARK-1", "before-running GWMARK-2"}; !slices.Equal(held, want) {
		t.Fatalf("the runtime's holds reached %v, want %v", held, want)
	}
	if _, err := p.probe(context.Background(), nil); err != nil || !probed {
		t.Fatalf("the boot's image probe answered %v and ran the proof's stand-in %t, want the stand-in's empty report", err, probed)
	}
}
