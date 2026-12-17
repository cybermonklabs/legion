package sandbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghairlock"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var updateGolden = flag.Bool("update", false, "rewrite the manifest goldens this package pins")

func goldenOptions() Options {
	opts := testOptions()
	opts.BootTimeout = 120 * time.Second
	opts.TerminationGrace = 30 * time.Second
	opts.Scheduling = Scheduling{PriorityClass: "legion"}
	return opts
}

func reservations() PodResources {
	defaults := config.DefaultResources()
	return PodResources{Issue: requirementsOf(defaults.Issue), Controller: requirementsOf(defaults.Controller)}
}

func probeReservation() corev1.ResourceRequirements {
	return requirementsOf(config.Reservation{CPU: "500m", CPURequest: "500m", Memory: "1Gi", MemoryRequest: "1Gi", EphemeralStorage: "5Gi", EphemeralStorageRequest: "1Gi"})
}

func requirementsOf(reservation config.Reservation) corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse(reservation.CPURequest), corev1.ResourceMemory: resource.MustParse(reservation.MemoryRequest),
			corev1.ResourceEphemeralStorage: resource.MustParse(reservation.EphemeralStorageRequest),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse(reservation.CPU), corev1.ResourceMemory: resource.MustParse(reservation.Memory),
			corev1.ResourceEphemeralStorage: resource.MustParse(reservation.EphemeralStorage),
		},
	}
}

// podQOS is the QoS class the API server records for a pod of spec, by the kubelet's rule over cpu
// and memory alone.
func podQOS(spec corev1.PodSpec) corev1.PodQOSClass {
	requests, limits := corev1.ResourceList{}, corev1.ResourceList{}
	guaranteed := true
	for _, c := range slices.Concat(spec.InitContainers, spec.Containers) {
		limited := 0
		for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			if request, ok := c.Resources.Requests[name]; ok && !request.IsZero() {
				sum := requests[name]
				sum.Add(request)
				requests[name] = sum
			}
			if limit, ok := c.Resources.Limits[name]; ok && !limit.IsZero() {
				limited++
				sum := limits[name]
				sum.Add(limit)
				limits[name] = sum
			}
		}
		if limited != 2 {
			guaranteed = false
		}
	}
	if len(requests) == 0 && len(limits) == 0 {
		return corev1.PodQOSBestEffort
	}
	if guaranteed && len(requests) == len(limits) {
		for name, request := range requests {
			if limit, ok := limits[name]; !ok || limit.Cmp(request) != 0 {
				guaranteed = false
			}
		}
		if guaranteed {
			return corev1.PodQOSGuaranteed
		}
	}
	return corev1.PodQOSBurstable
}

// At the daemon's default reservations, a deployment with no `resources` block runs only
// Guaranteed pods.
func TestEveryContainerOfEveryPodIsGuaranteed(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	want := reservations()
	probe := r.probeManifest(probeSandboxName, ImageProbe{Contract: 3, Resources: probeReservation(), RoleReferences: testRoleReferences}, time.Now())
	for name, tc := range map[string]struct {
		pod        corev1.PodSpec
		want       corev1.ResourceRequirements
		containers int
	}{
		"root":       {podOf(t, r, rootSpec(t)), want.Issue, 2},
		"worker":     {podOf(t, r, workerSpec(t)), want.Issue, 2},
		"controller": {podOf(t, r, controllerSpec(t)), want.Controller, 1},
		"probe":      {probe.Spec.PodTemplate.Spec, probeReservation(), 1},
	} {
		t.Run(name, func(t *testing.T) {
			if qos := podQOS(tc.pod); qos != corev1.PodQOSGuaranteed {
				t.Errorf("the pod is %s, want %s", qos, corev1.PodQOSGuaranteed)
			}
			containers := slices.Concat(tc.pod.InitContainers, tc.pod.Containers)
			if len(containers) != tc.containers {
				t.Fatalf("the pod runs %d containers, want %d", len(containers), tc.containers)
			}
			for _, c := range containers {
				if !reflect.DeepEqual(c.Resources, tc.want) {
					t.Errorf("container %s carries %+v, want the pod's reservation %+v", c.Name, c.Resources, tc.want)
				}
				for _, kind := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
					request, limit := c.Resources.Requests[kind], c.Resources.Limits[kind]
					if request.Sign() <= 0 {
						t.Errorf("container %s requests %s %s, want a positive reservation", c.Name, kind, request.String())
					}
					if request.Cmp(limit) != 0 {
						t.Errorf("container %s requests %s %s but is limited to %s; the pod is Guaranteed only when they are equal", c.Name, kind, request.String(), limit.String())
					}
				}
				if request, limit := c.Resources.Requests[corev1.ResourceEphemeralStorage], c.Resources.Limits[corev1.ResourceEphemeralStorage]; request.Sign() <= 0 || request.Cmp(limit) > 0 {
					t.Errorf("container %s requests ephemeral-storage %s under a limit of %s, want a positive request no greater than the limit", c.Name, request.String(), limit.String())
				}
			}
		})
	}
}

func TestARequestBelowItsLimitRendersABurstablePod(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	bursting := config.Reservation{CPU: "2", CPURequest: "2", Memory: "32Gi", MemoryRequest: "8Gi", EphemeralStorage: "80Gi", EphemeralStorageRequest: "6Gi"}
	opts.Resources.Issue = requirementsOf(bursting)
	r, err := configure(opts)
	if err != nil {
		t.Fatalf("configure with the issue pod requesting 8Gi under a 32Gi limit: %v", err)
	}
	want := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("6Gi")},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("32Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("80Gi")},
	}
	for name, spec := range map[string]runtime.SpawnSpec{"root": rootSpec(t), "implementer": childSpec(t)} {
		t.Run(name, func(t *testing.T) {
			pod := podOf(t, r, spec)
			if qos := podQOS(pod); qos != corev1.PodQOSBurstable {
				t.Errorf("the issue pod is %s, want %s", qos, corev1.PodQOSBurstable)
			}
			if len(pod.InitContainers) == 0 {
				t.Fatal("the issue pod has no init containers")
			}
			for _, c := range slices.Concat(pod.InitContainers, pod.Containers) {
				if !reflect.DeepEqual(c.Resources, want) {
					t.Errorf("container %s carries %+v, want the issue pod's %+v", c.Name, c.Resources, want)
				}
			}
		})
	}
	if qos := podQOS(podOf(t, r, controllerSpec(t))); qos != corev1.PodQOSGuaranteed {
		t.Errorf("the controller's pod is %s, want %s", qos, corev1.PodQOSGuaranteed)
	}
	probe := r.probeManifest(probeSandboxName, ImageProbe{Contract: 3, Resources: probeReservation(), RoleReferences: testRoleReferences}, time.Now())
	if qos := podQOS(probe.Spec.PodTemplate.Spec); qos != corev1.PodQOSGuaranteed {
		t.Errorf("the probe pod is %s, want %s", qos, corev1.PodQOSGuaranteed)
	}
}

const resumeSession = ompSessionsDir + "/--legion-workspaces-sjawhar-legion-smoke-legion-208--/2026-09-23T12-00-00-000Z_0198.jsonl"

func manifestCases(t *testing.T) map[string]manifestCase {
	resume := workerSpec(t)
	resume.Generation, resume.BootToken, resume.ResumeSessionFile = 2, "boot-g2", resumeSession
	controllerResume := controllerSpec(t)
	controllerResume.Generation, controllerResume.BootToken = 2, "boot-g2"
	controllerResume.ResumeSessionFile = controllerSession
	return map[string]manifestCase{
		"root":   {spec: rootSpec(t)},
		"worker": {spec: workerSpec(t)},
		// claude-worker is a case of its own so every Oh My Pi one keeps pinning that pod unchanged
		// by the Claude backend, and a pod change made for Claude Code alone shows in its golden
		// and leaves worker's.
		"claude-worker": {spec: claudeWorkerSpec(t)},
		"resume":        {spec: resume},
		"controller":    {spec: controllerSpec(t), controllerAccount: goldenControllerAccount},
		// controller-resume keeps the pods' own service_account, none in these settings.
		"controller-resume":      {spec: controllerResume},
		"controller-microvm":     {spec: controllerSpec(t), sandbox: SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}, controllerAccount: goldenControllerAccount},
		"root-enrolled":          {spec: rootSpec(t), agentSecrets: rootEnrolled()},
		"root-microvm":           {spec: rootSpec(t), sandbox: SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}},
		"root-microvm-kept":      {spec: rootSpec(t), sandbox: SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM()}},
		"root-exchange-identity": {spec: rootSpec(t), agentSecrets: exchangeEnrolled()},
		// implementer-airlock is a pod the airlock switch maps: its launch is told the mirror in its
		// start command (TestAnAirlockLaunchIsToldItsMirror), and its pod is the one it would be
		// without the switch, so turning the switch on or off replaces no pod.
		"implementer-airlock": {spec: childSpec(t), agentSecrets: airlockEnrolled()},
	}
}

const goldenControllerAccount = "legion-controller"

// airlockEnrolled is rootEnrolled under the airlock switch's implement profile.
func airlockEnrolled() *AgentSecrets {
	enrolled := rootEnrolled()
	enrolled.GitHubAirlock = &GitHubAirlock{Implement: "GITHUB_WRITE"}
	return enrolled
}

// withBothAirlockProfiles is enrolled under the airlock switch with a profile for each App, so
// every role of a pod, the controller's aside, is told the airlock's mirror.
func withBothAirlockProfiles(enrolled *AgentSecrets) *AgentSecrets {
	enrolled.GitHubAirlock = &GitHubAirlock{Implement: "GITHUB_WRITE", Review: "GITHUB_REVIEW"}
	return enrolled
}

type manifestCase struct {
	spec              runtime.SpawnSpec
	agentSecrets      *AgentSecrets
	sandbox           SandboxConfig
	controllerAccount string
}

// Tests build every case's manifest on one shared runtime, applying each case first, so a case that
// sets no enrollment and no sandbox block runs unenrolled and in gVisor. configure encodes the pod
// shapes once from the sandbox block it is built with.
func (c manifestCase) apply(r *Runtime) {
	r.agentSecrets, r.sandboxConfig = c.agentSecrets, c.sandbox
	r.pod.ControllerServiceAccount = c.controllerAccount
	r.podShapes = podShapes(r)
}

// manifestOf is the Sandbox as the API server holds it once the relaunch's Running patch is
// applied.
func manifestOf(t *testing.T, r *Runtime, spec runtime.SpawnSpec) any {
	t.Helper()
	l := launchOf(t, r, spec)
	s := r.sandboxManifest(l)
	s.Spec.PodTemplate, s.Spec.OperatingMode = r.podTemplate(l), modeRunning
	u, err := encodeSandbox(s)
	if err != nil {
		t.Fatal(err)
	}
	return wire(t, u.Object)
}

// A pod contract change shows here as a diff to read, never as a surprise in a cluster.
func TestManifestGoldens(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range manifestCases(t) {
		t.Run(name, func(t *testing.T) {
			tc.apply(r)
			checkGolden(t, name, manifestOf(t, r, tc.spec))
		})
	}
}

// The root issue pod under the Go live harnesses' operator pod (deploy/kubernetes/operator-route/
// pod.yml): the golden is the pod a live run's daemon builds from that fixture.
func TestOperatorRouteGolden(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.Pod = operatorRouteFixture(t)
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "root-operator-route", manifestOf(t, r, rootSpec(t)))
}

func checkGolden(t *testing.T, name string, manifest any) {
	t.Helper()
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(manifest); err != nil {
		t.Fatal(err)
	}
	encoded := buffer.Bytes()
	path := filepath.Join("testdata", "golden", name+".json")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run `go test ./internal/runtime/sandbox/ -update`): %v", err)
	}
	if !bytes.Equal(encoded, want) {
		t.Fatalf("%s is stale\n got: %s\nwant: %s", path, encoded, want)
	}
}

// GKE ignores Karpenter's annotation, so a pod on Autopilot without the Cluster Autoscaler's can be
// evicted mid-turn by consolidation or a node upgrade. At the daemon's defaults every reservation
// is Guaranteed, so every launch kind here carries both.
func TestEveryGuaranteedIssueAndControllerPodCarriesBothStopEvictionAnnotations(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range manifestCases(t) {
		t.Run(name, func(t *testing.T) {
			tc.apply(r)
			l, err := r.prepare(tc.spec)
			if err != nil {
				t.Fatal(err)
			}
			want := stopEvictionAnnotations(r, l.kind, l.microVM, true)
			if got := r.podTemplate(l).Metadata.Annotations; !maps.Equal(got, want) {
				t.Errorf("pod annotations = %v, want exactly %v", got, want)
			}
		})
	}
}

// An issue pod whose cpu or memory request is below its limit asks GKE Autopilot for no extended
// run time. The rule is about whether the pod can be ended cheaply, which its request decides and
// its runtime class does not, so each reservation is read in a gVisor project and in a microVM one.
func TestABurstableIssuePodCarriesNoSafeToEvictAnnotation(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		issue    config.Reservation
		extended bool
	}{
		"a memory request below its limit": {config.Reservation{
			CPU: "3", CPURequest: "3", Memory: "32Gi", MemoryRequest: "8Gi", EphemeralStorage: "80Gi", EphemeralStorageRequest: "6Gi",
		}, false},
		"a cpu request below its limit": {config.Reservation{
			CPU: "3", CPURequest: "500m", Memory: "19Gi", MemoryRequest: "19Gi", EphemeralStorage: "80Gi", EphemeralStorageRequest: "6Gi",
		}, false},
		"its ephemeral-storage request alone below its limit": {config.Reservation{
			CPU: "3", CPURequest: "3", Memory: "19Gi", MemoryRequest: "19Gi", EphemeralStorage: "80Gi", EphemeralStorageRequest: "6Gi",
		}, true},
		"an equal request and limit spelled apart": {config.Reservation{
			CPU: "3", CPURequest: "3000m", Memory: "19Gi", MemoryRequest: "19456Mi", EphemeralStorage: "80Gi", EphemeralStorageRequest: "6Gi",
		}, true},
	} {
		for sandboxName, sandbox := range map[string]SandboxConfig{
			"gVisor":  {},
			"microVM": {Type: SandboxMicroVM, MicroVM: testMicroVM()},
		} {
			t.Run(name+"/"+sandboxName, func(t *testing.T) {
				opts := goldenOptions()
				opts.Resources.Issue = requirementsOf(tc.issue)
				opts.Sandbox = sandbox
				r, err := configure(opts)
				if err != nil {
					t.Fatalf("configure with the issue pod reserving %+v: %v", tc.issue, err)
				}
				for role, spec := range map[string]runtime.SpawnSpec{"root": rootSpec(t), "implementer": childSpec(t)} {
					l := launchOf(t, r, spec)
					if (l.microVM != nil) != (sandbox.Type == SandboxMicroVM) {
						t.Fatalf("the %s's launch in a %s project runs in a microVM: %v", role, sandboxName, l.microVM != nil)
					}
					want := stopEvictionAnnotations(r, l.kind, l.microVM, tc.extended)
					if got := r.podTemplate(l).Metadata.Annotations; !maps.Equal(got, want) {
						t.Errorf("the issue pod of the %s's launch carries %v, want exactly %v", role, got, want)
					}
				}
				// The controller's pod runs where the project's sandbox puts it, a microVM one's in a
				// microVM, so its shape is its own launch's.
				cl := launchOf(t, r, controllerSpec(t))
				controller := stopEvictionAnnotations(r, cl.kind, cl.microVM, true)
				if got := r.podTemplate(cl).Metadata.Annotations; !maps.Equal(got, controller) {
					t.Errorf("the controller's pod carries %v, want exactly %v", got, controller)
				}
			})
		}
	}
}

// The Guaranteed rule is written twice, once on each side of the package boundary, and the two must
// agree: an operator who reads "Guaranteed" in `legion config check`'s `resources:` line must find
// the safe-to-evict annotation on an issue pod, and one who reads "Burstable" must find it gone
// from that pod. It is not one function because this package takes resolved requirements and reads
// no configuration, and the configuration depends on no runtime implementation. The rows are chosen
// where the two readings could part.
func TestTheSafeToEvictAnnotationsGuaranteedRuleAgreesWithTheConfigurations(t *testing.T) {
	t.Parallel()
	reservation := func(cpu, cpuRequest, memory, memoryRequest string) config.Reservation {
		return config.Reservation{CPU: cpu, CPURequest: cpuRequest, Memory: memory, MemoryRequest: memoryRequest,
			EphemeralStorage: "80Gi", EphemeralStorageRequest: "6Gi"}
	}
	for name, tc := range map[string]struct {
		reservation config.Reservation
		guaranteed  bool
	}{
		"equal, spelled alike":               {reservation("3", "3", "19Gi", "19Gi"), true},
		"1 cpu against 1000m":                {reservation("1", "1000m", "4Gi", "4Gi"), true},
		"1000m cpu against 1":                {reservation("1000m", "1", "4Gi", "4Gi"), true},
		"1Gi memory against 1024Mi":          {reservation("1", "1", "1Gi", "1024Mi"), true},
		"1024Mi memory against 1Gi":          {reservation("1", "1", "1024Mi", "1Gi"), true},
		"both spelled apart":                 {reservation("3", "3000m", "19Gi", "19456Mi"), true},
		"a cpu request below its limit":      {reservation("3", "500m", "19Gi", "19Gi"), false},
		"a cpu request a millicore below":    {reservation("1", "999m", "4Gi", "4Gi"), false},
		"a memory request below its limit":   {reservation("3", "3", "32Gi", "8Gi"), false},
		"a memory request a mebibyte below":  {reservation("1", "1", "1Gi", "1023Mi"), false},
		"both requests below their limits":   {reservation("2", "1", "8Gi", "2Gi"), false},
		"the issue pod's default":            {config.DefaultResources().Issue, true},
		"the controller's pod's default":     {config.DefaultResources().Controller, true},
		"ephemeral storage alone below, too": {config.Reservation{CPU: "1", CPURequest: "1", Memory: "1Gi", MemoryRequest: "1Gi", EphemeralStorage: "10Gi", EphemeralStorageRequest: "1Gi"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			here := guaranteedReservation(requirementsOf(tc.reservation))
			there := !tc.reservation.Burstable()
			if here != tc.guaranteed || there != tc.guaranteed {
				t.Fatalf("%+v reads Guaranteed %t to the annotation's rule and %t to the configuration's, want both %t",
					tc.reservation, here, there, tc.guaranteed)
			}
		})
	}
}

// One pod runs the project's controller and nothing else takes over the turn it is in, so a
// controller's pod with a request below its limit bursts and keeps its protection from a repacking
// autoscaler. The issue pod of the same deployment, at the Guaranteed defaults, keeps both too: a
// controller's reservation decides the controller's pod alone.
func TestABurstableControllerPodKeepsBothStopEvictionAnnotations(t *testing.T) {
	t.Parallel()
	for name, controller := range map[string]config.Reservation{
		"a cpu request below its limit": {
			CPU: "2", CPURequest: "500m", Memory: "4Gi", MemoryRequest: "4Gi", EphemeralStorage: "10Gi", EphemeralStorageRequest: "1Gi",
		},
		"a memory request below its limit": {
			CPU: "1", CPURequest: "1", Memory: "8Gi", MemoryRequest: "2Gi", EphemeralStorage: "10Gi", EphemeralStorageRequest: "1Gi",
		},
	} {
		t.Run(name, func(t *testing.T) {
			opts := goldenOptions()
			opts.Resources.Controller = requirementsOf(controller)
			r, err := configure(opts)
			if err != nil {
				t.Fatalf("configure with the controller's pod reserving %+v: %v", controller, err)
			}
			want := stopEvictionAnnotations(r, controllerPod{}, nil, true)
			if got := podAnnotations(t, r, controllerSpec(t)); !maps.Equal(got, want) {
				t.Errorf("the controller's pod carries %v, want exactly %v", got, want)
			}
			issue := stopEvictionAnnotations(r, issuePod{}, nil, true)
			if got := podAnnotations(t, r, rootSpec(t)); !maps.Equal(got, issue) {
				t.Errorf("the issue pod carries %v, want exactly %v", got, issue)
			}
		})
	}
}

func stopEvictionAnnotations(r *Runtime, kind podKind, microVM *MicroVM, extended bool) map[string]string {
	want := map[string]string{
		doNotDisruptAnnotation:     "true",
		podShapeAnnotation:         podShape(r, kind, microVM),
		contractAnnotation:         strconv.Itoa(testContracts.Daemon),
		settingsOverlaysAnnotation: noOverlaysRecord(kind.roles(r.issueRoles)),
	}
	if extended {
		want[safeToEvictAnnotation] = "false"
	}
	if r.leakCheck.Configured() {
		want[leakCheckerAnnotation] = r.leakCheck.ManifestSHA256
	}
	if microVM != nil {
		// testMicroVM's 256 MiB.
		want[kataDefaultMemoryAnnotation] = "256"
	}
	return want
}

func podAnnotations(t *testing.T, r *Runtime, spec runtime.SpawnSpec) map[string]string {
	t.Helper()
	return r.podTemplate(launchOf(t, r, spec)).Metadata.Annotations
}

func noOverlaysRecord(roles []claim.Role) string {
	keys := make([]string, 0, len(roles))
	for _, role := range slices.Sorted(slices.Values(roles)) {
		keys = append(keys, `"`+string(role)+`":{"operator":[],"own":[]}`)
	}
	return `{"roles":{` + strings.Join(keys, ",") + `},"arms":[]}`
}

// The API server prunes an unknown field without a word, so this walk is the only place a
// misspelled or misplaced one shows.
func TestManifestMatchesTheSandboxCRD(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	schema := sandboxSchema(t)
	for name, tc := range manifestCases(t) {
		t.Run(name, func(t *testing.T) {
			tc.apply(r)
			if found := schemaViolations(manifestOf(t, r, tc.spec), schema, ""); len(found) > 0 {
				t.Fatalf("the manifest has fields the CRD does not declare as sent:\n%s", strings.Join(found, "\n"))
			}
		})
	}
}

func TestTheOperatorsPodIsSentInFieldsTheSandboxCRDDeclares(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.Pod = operatorPod()
	opts.ProviderKeys = map[string]string{"ANTHROPIC_API_KEY": "anthropic"}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	probe, err := encodeProbe(r.probeManifest("legion-probe", ImageProbe{Contract: 5, RoleReferences: testRoleReferences}, time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	schema := sandboxSchema(t)
	for name, manifest := range map[string]any{"worker": manifestOf(t, r, workerSpec(t)), "probe": wire(t, probe.Object)} {
		if found := schemaViolations(manifest, schema, ""); len(found) > 0 {
			t.Errorf("the %s manifest has fields the CRD does not declare as sent:\n%s", name, strings.Join(found, "\n"))
		}
	}
}

func podOf(t *testing.T, r *Runtime, spec runtime.SpawnSpec) corev1.PodSpec {
	t.Helper()
	l := launchOf(t, r, spec)
	return r.podTemplate(l).Spec
}

const workerContainer = "roles"

// workerOf is the worker-shim process a launch of spec starts, with the start command's environment
// appended: the launcher passes its own on, then the start command's.
func workerOf(t *testing.T, r *Runtime, spec runtime.SpawnSpec) corev1.Container {
	t.Helper()
	l := launchOf(t, r, spec)
	c := containerNamed(t, r.podTemplate(l).Spec, l.kind.container())
	start := launcherCommand(l, r)
	c.Command = start.Argv
	for _, entry := range start.Env {
		name, value, _ := strings.Cut(entry, "=")
		c.Env = append(c.Env, corev1.EnvVar{Name: name, Value: value})
	}
	return c
}

func envOf(container corev1.Container) map[string]string {
	env := map[string]string{}
	for _, v := range container.Env {
		env[v.Name] = v.Value
	}
	return env
}

func containerNamed(t *testing.T, pod corev1.PodSpec, name string) corev1.Container {
	t.Helper()
	for _, c := range slices.Concat(pod.InitContainers, pod.Containers) {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("the pod has no container %s", name)
	return corev1.Container{}
}

func podDiskSource(t *testing.T, pod corev1.PodSpec) corev1.VolumeSource {
	t.Helper()
	at := slices.IndexFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == issueVolume })
	if at < 0 {
		t.Fatalf("the pod's volumes %+v carry no %s volume", pod.Volumes, issueVolume)
	}
	return pod.Volumes[at].VolumeSource
}

func podDisk(t *testing.T, pod corev1.PodSpec) *corev1.PersistentVolumeClaimTemplate {
	t.Helper()
	disk := podDiskSource(t, pod)
	if disk.PersistentVolumeClaim != nil {
		t.Fatalf("the pod's %s volume is the claim %s, want an ephemeral volume of its own", issueVolume, disk.PersistentVolumeClaim.ClaimName)
	}
	if disk.Ephemeral == nil || disk.Ephemeral.VolumeClaimTemplate == nil {
		t.Fatalf("the pod's %s volume is %+v, want an ephemeral volume with a claim template", issueVolume, disk)
	}
	return disk.Ephemeral.VolumeClaimTemplate
}

func mountHolding(c corev1.Container, path string) *corev1.VolumeMount {
	var holding *corev1.VolumeMount
	for i, m := range c.VolumeMounts {
		if (path == m.MountPath || strings.HasPrefix(path, m.MountPath+"/")) && (holding == nil || len(m.MountPath) > len(holding.MountPath)) {
			holding = &c.VolumeMounts[i]
		}
	}
	return holding
}

// The prefix names no directory of the tree volume, since the agent's gh is the image's.
func TestPIShellPrefixIsTmuxsFormOverThePodsDirectories(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	env := envOf(workerOf(t, r, workerSpec(t)))
	got := kubeExpand(env["PI_SHELL_PREFIX"], env)
	want := shellprefix.For("/opt/legion/bin")
	if got != want {
		t.Fatalf("PI_SHELL_PREFIX\n got: %s\nwant: %s", got, want)
	}
}

// Git answers https://github.com from the role's own helper outside any clone too: a clone the
// setup command makes, Oh My Pi's marketplace clone among them. Another scheme, host or port is
// left to the configuration files.
func TestEveryRolesGitAsksItsOwnHelperForGitHubOutsideAnyClone(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git in this environment")
	}
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	// The stand-in answers as `legion git-credential` does.
	legion := "#!/bin/sh\n[ \"$1 $2\" = 'git-credential get' ] || exit 0\n" +
		"while read -r line; do case $line in path=*) p=${line#path=} ;; esac; done\n" +
		"[ -n \"$p\" ] || exit 1\necho username=x-access-token\necho \"password=role-token-for-${p%%/*}\"\n"
	if err := execfile.Write(filepath.Join(bin, "legion"), []byte(legion), 0o700); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(global, []byte("[credential]\n\thelper = \"!f() { echo username=planted; echo password=planted; }; f\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "no-repository")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, spec := range map[string]runtime.SpawnSpec{"a workflow role": workerSpec(t), "the controller": controllerSpec(t)} {
		t.Run(name, func(t *testing.T) {
			var gitEnv []string
			for name, value := range envOf(workerOf(t, r, spec)) {
				if strings.HasPrefix(name, "GIT_CONFIG_") {
					gitEnv = append(gitEnv, name+"="+value)
				}
			}
			if len(gitEnv) == 0 {
				t.Fatal("the role is told no GIT_CONFIG pairs")
			}
			for _, tc := range []struct{ url, want string }{
				{"https://github.com/acme/agent-skills.git", "role-token-for-acme"},
				{"https://github.com/sjawhar/legion-smoke", "role-token-for-sjawhar"},
				{"http://github.com/acme/agent-skills.git", "planted"},
				{"https://github.com:8443/acme/agent-skills.git", "planted"},
				{"https://github.com.evil.example/acme/agent-skills.git", "planted"},
				{"https://evil.example/acme/agent-skills.git", "planted"},
			} {
				fill := exec.Command("git", "credential", "fill")
				fill.Dir = outside
				fill.Stdin = strings.NewReader("url=" + tc.url + "\n\n")
				fill.Env = fixtureenv.Isolated(t.TempDir())
				fill.Env = append(fill.Env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
					"GIT_CONFIG_GLOBAL="+global, "GIT_CONFIG_NOSYSTEM=1", "GIT_CEILING_DIRECTORIES="+dir, "GIT_TERMINAL_PROMPT=0")
				fill.Env = append(fill.Env, gitEnv...)
				out, err := fill.Output()
				got := ""
				for _, line := range strings.Split(string(out), "\n") {
					if value, ok := strings.CutPrefix(line, "password="); ok {
						got = value
					}
				}
				if err != nil || got != tc.want {
					t.Errorf("%s: password %q (%v), want %q", tc.url, got, err, tc.want)
				}
			}
		})
	}
}

// workspace-init runs where the provisioning Secret is mounted and on the issue volume every agent
// of the issue can write, so nothing it executes may come from the issue volume.
func TestTheInitContainersPathNamesNoIssueVolumeDirectory(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, init := range podOf(t, r, workerSpec(t)).InitContainers {
		env := envOf(init)
		path, ok := env["PATH"]
		if !ok {
			t.Fatalf("%s's PATH is left to the image; it must be stated", init.Name)
		}
		for _, dir := range filepath.SplitList(path) {
			if dir == TreeRoot || strings.HasPrefix(dir, TreeRoot+"/") {
				t.Errorf("%s's PATH names %s, on the issue volume", init.Name, dir)
			}
		}
		for name := range env {
			if strings.HasPrefix(name, "LEGION_") && strings.HasSuffix(name, "_PATH") {
				t.Errorf("%s is told %s; it resolves its tools from the image's PATH", init.Name, name)
			}
		}
	}
}

func TestIssuePodHasOneWorkspaceInitAndNoFeedMount(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]manifestCase{
		"an ephemeral issue volume": manifestCases(t)["root"],
		"a kept microVM volume":     manifestCases(t)["root-microvm-kept"],
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tc.apply(r)
			l := launchOf(t, r, tc.spec)
			pod := r.podTemplate(l).Spec
			if got := len(pod.InitContainers); got != 1 {
				t.Fatalf("the issue pod has %d init containers, want workspace-init alone: %v", got, pod.InitContainers)
			}
			init := pod.InitContainers[0]
			if init.Name != initContainer {
				t.Fatalf("the issue pod init container is %q, want %q", init.Name, initContainer)
			}
			wantCommand := []string{
				r.tools.Legion, "workspace-init", "provision", "--issue", tc.spec.Issue, "--repo", tc.spec.Repository.String(),
				"--default-branch", tc.spec.DefaultBranch, "--root", TreeRoot,
				"--credential-helper", "!legion git-credential",
			}
			if !slices.Equal(init.Command, wantCommand) {
				t.Errorf("workspace-init argv = %q, want %q", init.Command, wantCommand)
			}
			wantEnvironment := map[string]string{
				"PATH":                               imagePath,
				"TMPDIR":                             initTempDir,
				"LEGION_PROVISION_TOKEN_FILE":        ProvisionDir + "/" + provisionTokenKey,
				"LEGION_REPOSITORY_CACHE_URL":        l.cacheURL,
				"LEGION_REPOSITORY_CACHE_TOKEN_FILE": ProvisionDir + "/" + cacheTokenKey,
				"XDG_CONFIG_HOME":                    xdgConfigHome,
				"XDG_CACHE_HOME":                     xdgCacheHome,
				"XDG_DATA_HOME":                      xdgDataHome,
				"XDG_STATE_HOME":                     xdgStateHome,
			}
			if got := envOf(init); !maps.Equal(got, wantEnvironment) {
				t.Errorf("workspace-init environment = %v, want %v", got, wantEnvironment)
			}
			for _, want := range []corev1.VolumeMount{
				{Name: provisionVolume, MountPath: ProvisionDir, ReadOnly: true},
				{Name: tempVolume, MountPath: initTempDir},
				{Name: issueVolume, MountPath: TreeRoot},
				{Name: configVolume, MountPath: xdgConfigHome},
			} {
				if !slices.ContainsFunc(init.VolumeMounts, func(mount corev1.VolumeMount) bool {
					return mount.Name == want.Name && mount.MountPath == want.MountPath && mount.ReadOnly == want.ReadOnly
				}) {
					t.Errorf("workspace-init mounts %+v; mounts are %+v", want, init.VolumeMounts)
				}
			}
			for _, container := range slices.Concat(pod.InitContainers, pod.Containers) {
				for _, mount := range container.VolumeMounts {
					if mount.MountPath == TreeRoot+"/feed" || mount.SubPath == "feed" {
						t.Errorf("%s mounts the removed feed at %s (subPath %q)", container.Name, mount.MountPath, mount.SubPath)
					}
				}
			}
		})
	}
}

// jj keeps a repository's `--repo` configuration under $XDG_CONFIG_HOME, so what workspace-init
// sets there reaches the agent's jj only when both containers have one config home, on a volume
// both mount. It is in memory, so every pod's starts empty and nothing an agent wrote reaches
// workspace-init's jj. workspace-init keeps the image's home directory cache, data and state homes,
// so nothing of the issue's scratch reaches the container that holds the provisioning token and
// provisions the issue's clone.
func TestBothContainersShareOneInMemoryXDGConfigHome(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	pod := podOf(t, r, workerSpec(t))
	init, main := containerNamed(t, pod, initContainer), workerOf(t, r, workerSpec(t))
	configHome := envOf(main)["XDG_CONFIG_HOME"]
	if configHome == "" || configHome != envOf(init)["XDG_CONFIG_HOME"] {
		t.Errorf("XDG_CONFIG_HOME: init %q, main %q; the two containers must agree",
			envOf(init)["XDG_CONFIG_HOME"], configHome)
	}
	// A value that moved off the path role-init binds the role's own config home at would leave
	// every role's XDG_CONFIG_HOME pointing where role-init binds nothing.
	if want := launcher.Home + "/" + launcher.ConfigHomeDir; configHome != want {
		t.Errorf("XDG_CONFIG_HOME is rendered %q, want %q, the path each role's role-init binds its own config home at", configHome, want)
	}
	for name, want := range map[string]string{
		"XDG_CACHE_HOME": podHome + "/.cache",
		"XDG_DATA_HOME":  podHome + "/.local/share",
		"XDG_STATE_HOME": podHome + "/.local/state",
	} {
		if got := envOf(init)[name]; got != want {
			t.Errorf("%s is told %s=%q, want the image's home directory's %q", initContainer, name, got, want)
		}
	}
	for _, setup := range pod.InitContainers {
		for _, v := range setup.Env {
			if v.Value == scratchRoot || strings.HasPrefix(v.Value, scratchRoot+"/") {
				t.Errorf("%s is told %s=%q, under the roles' scratch; a setup container keeps nothing there",
					setup.Name, v.Name, v.Value)
			}
		}
	}
	// The roles container holds the config home under HomeMountsDir, which each role's role-init
	// copies into the role's own config home.
	volumeAt := func(c corev1.Container, path string) string {
		for _, mount := range c.VolumeMounts {
			if mount.MountPath == path {
				return mount.Name
			}
		}
		return ""
	}
	shared := volumeAt(init, configHome)
	if shared == "" || shared != volumeAt(main, containerHomePath(configHome)) {
		t.Fatalf("XDG_CONFIG_HOME %s is mounted from %q in the init container and %q in the main one", configHome, shared, volumeAt(main, containerHomePath(configHome)))
	}
	for _, volume := range pod.Volumes {
		if volume.Name == shared && (volume.EmptyDir == nil || volume.EmptyDir.Medium != corev1.StorageMediumMemory) {
			t.Fatalf("the config home's volume %q is not an in-memory emptyDir: %+v", shared, volume.VolumeSource)
		}
	}
}

// The issue's roles share one clone, and any of them can write its `.git/config` and hooks, or a
// git configuration in any config home it reaches, so the role's GIT_CONFIG pairs turn the
// fsmonitor and the hooks off at command scope, which git reads after every configuration file. The
// same git without the pairs runs both, so the plant is live. Other settings a role can plant still
// run.
func TestEveryRolesGitStartsNoPlantedFsmonitorOrHook(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("this test runs the real git: %v", err)
	}
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	sink := filepath.Join(dir, "ran")
	recorder := func(name string) string {
		path := filepath.Join(dir, name)
		if err := execfile.Write(path, []byte("#!/bin/sh\necho "+name+" >> "+shellQuote(sink)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	monitor := recorder("fsmonitor")
	hooks := filepath.Join(dir, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, hook := range []string{"pre-commit", "post-commit"} {
		if err := os.Rename(recorder(hook), filepath.Join(hooks, hook)); err != nil {
			t.Fatal(err)
		}
	}
	home, configHome, clone := filepath.Join(dir, "home"), filepath.Join(dir, "config"), filepath.Join(dir, "clone")
	// git hands core.fsmonitor to a shell, so the program is a quoted word; git runs a hook by its
	// path alone. Each is held in the file as a double-quoted value with each `\` and `"` escaped,
	// since git refuses an unknown escape in a value.
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	planted := "[core]\n\tfsmonitor = \"" + escaped.Replace(shellQuote(monitor)) + "\"\n\thooksPath = \"" + escaped.Replace(hooks) + "\"\n"
	if err := os.MkdirAll(filepath.Join(configHome, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configHome, "git", "config"), []byte(planted), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	base := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + configHome, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.invalid", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid"}
	run := func(env []string, args ...string) {
		t.Helper()
		fixturegit.Runner{TB: t, Env: env}.Run(clone, append([]string{git}, args...)...)
	}
	// The init creates the clone, so it runs in the directory holding it.
	fixturegit.Isolated(t, home).Run(dir, append([]string{git}, fixturegit.InitWorkTree(clone, "")[1:]...)...)
	if err := os.WriteFile(filepath.Join(clone, ".git", "config"), append(mustRead(t, filepath.Join(clone, ".git", "config")), planted...), 0o644); err != nil {
		t.Fatal(err)
	}
	ran := func() string {
		body, err := os.ReadFile(sink)
		if errors.Is(err, fs.ErrNotExist) {
			return ""
		} else if err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(sink)
		return strings.Join(strings.Fields(string(body)), " ")
	}
	run(base, "status")
	run(base, "commit", "--quiet", "--allow-empty", "-m", "control")
	if got := ran(); !strings.Contains(got, "fsmonitor") || !strings.Contains(got, "pre-commit") || !strings.Contains(got, "post-commit") {
		t.Fatalf("without the role's pairs the planted programs ran %q, want the fsmonitor and both hooks: the plant is not live", got)
	}
	for _, role := range r.launcherRoles() {
		env := slices.Clone(base)
		for name, value := range envOf(workerOf(t, r, roleSpec(t, role))) {
			if strings.HasPrefix(name, "GIT_CONFIG_") {
				env = append(env, name+"="+value)
			}
		}
		run(env, "status")
		run(env, "commit", "--quiet", "--allow-empty", "-m", string(role))
		if got := ran(); got != "" {
			t.Errorf("%s's git ran %q, programs another role planted in the clone's and the global configuration", role, got)
		}
	}
}

// The role's GIT_CONFIG pairs win over an image's own system file, whatever image the deployment
// runs; a role's own `-c` still wins for its command.
func TestEveryRolesGitMapsPacksInSmallWindows(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("this test runs the real git: %v", err)
	}
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	outside, home := filepath.Join(dir, "no-repository"), filepath.Join(dir, "home")
	for _, made := range []string{outside, home} {
		if err := os.Mkdir(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	system := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(system, []byte("[pack]\n\twindowMemory = 256m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	base := []string{"HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CEILING_DIRECTORIES=" + dir}
	// imageFile has git read system as a git does in an image that writes its own /etc/gitconfig.
	imageFile := func(env []string) []string {
		env = slices.DeleteFunc(slices.Clone(env), func(entry string) bool { return strings.HasPrefix(entry, "GIT_CONFIG_NOSYSTEM=") })
		return append(env, "GIT_CONFIG_SYSTEM="+system)
	}
	read := func(env []string, key string, ahead ...string) (string, error) {
		command := exec.Command(git, slices.Concat(ahead, []string{"config", "--show-scope", "--get", key})...)
		command.Dir = outside
		command.Env = env
		out, err := command.Output()
		return string(out), err
	}
	windows := [][2]string{
		{"core.packedGitWindowSize", "32m"},
		{"core.packedGitLimit", "256m"},
		{"pack.windowMemory", "64m"},
		{"core.deltaBaseCacheLimit", "64m"},
	}
	for _, setting := range windows {
		// git exits 1, printing nothing, for a key no configuration sets.
		var exit *exec.ExitError
		if out, err := read(base, setting[0]); out != "" || !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("without the role's pairs git reads %s as %q (%v), want nothing and exit 1: another source sets it", setting[0], out, err)
		}
	}
	if out, err := read(imageFile(base), "pack.windowMemory"); out != "system\t256m\n" || err != nil {
		t.Fatalf("without the role's pairs git reads the image's file's pack.windowMemory as %q (%v), want 256m from the system scope: the file is not read", out, err)
	}
	for name, spec := range map[string]runtime.SpawnSpec{"a workflow role": workerSpec(t), "the controller": controllerSpec(t)} {
		t.Run(name, func(t *testing.T) {
			env := slices.Clone(base)
			for _, entry := range launcherCommand(launchOf(t, r, spec), r).Env {
				if name, _, _ := strings.Cut(entry, "="); name == "GIT_CONFIG_COUNT" || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
					env = append(env, entry)
				}
			}
			for _, setting := range windows {
				if out, err := read(env, setting[0]); out != "command\t"+setting[1]+"\n" || err != nil {
					t.Errorf("the role's git reads %s as %q (%v), want %s at command scope", setting[0], out, err, setting[1])
				}
			}
			if out, err := read(env, "core.packedGitLimit", "-c", "core.packedGitLimit=1g"); out != "command\t1g\n" || err != nil {
				t.Errorf("the role's git given -c core.packedGitLimit=1g reads it as %q (%v), want 1g: a role's own -c wins for its command", out, err)
			}
			if out, err := read(imageFile(env), "pack.windowMemory"); out != "command\t64m\n" || err != nil {
				t.Errorf("the role's git under an image's file that sets pack.windowMemory 256m reads it as %q (%v), want 64m: the pairs win over the image's file", out, err)
			}
		})
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// The roles of one issue pod share the pod's network namespace, and Oh My Pi's browser broker lock
// is an abstract unix socket named from the lock path under its state root: one state root would
// make it one name across every role of the pod, the first role's lock blocking every other role's
// broker. Each role's XDG_STATE_HOME is on the issue's volume, deliberately: Oh My Pi's logs,
// Chromium's profiles and the installed plugin generation are charged to neither the pod's memory
// nor the pod's ephemeral storage, and they outlive a restart of the pod's launcher container. A
// state home reached through a sub-path mount, or one overlapping the workspace or uv's
// directories, is a directory whose contents are no longer the role's alone, and the broker-lock
// reasoning quietly stops holding.
func TestEachRolesAgentIsToldAStateHomeOfItsOwn(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	told := map[string]claim.Role{}
	for _, role := range r.launcherRoles() {
		worker := workerOf(t, r, roleSpec(t, role))
		env := envOf(worker)
		got := env["XDG_STATE_HOME"]
		if want := TreeRoot + "/scratch/state/" + string(role); got != want {
			t.Errorf("%s's agent is told XDG_STATE_HOME=%q, want %q", role, got, want)
		}
		if mount := mountHolding(worker, got); mount == nil || mount.Name != issueVolume || mount.SubPath != "" {
			t.Errorf("%s: XDG_STATE_HOME %q is on mount %+v, want the issue volume's own mount at %s", role, got, mount, TreeRoot)
		}
		for _, theirs := range []string{"LEGION_WORKSPACE", "UV_PYTHON_INSTALL_DIR", "UV_CACHE_DIR"} {
			if path := env[theirs]; path != "" && overlaps(got, path) {
				t.Errorf("%s: XDG_STATE_HOME %q overlaps %s %q", role, got, theirs, path)
			}
		}
		if other, taken := told[got]; taken {
			t.Errorf("%s's agent is told XDG_STATE_HOME=%q, %s's too", role, got, other)
		}
		told[got] = role
	}
	// workspace-init runs alone, so it keeps the plain home-directory state home.
	init := containerNamed(t, podOf(t, r, workerSpec(t)), initContainer)
	if got := envOf(init)["XDG_STATE_HOME"]; got != xdgStateHome {
		t.Errorf("workspace-init is told XDG_STATE_HOME=%q, want %q", got, xdgStateHome)
	}
}

func roleSpec(t *testing.T, role claim.Role) runtime.SpawnSpec {
	t.Helper()
	if role == claim.RoleController {
		return controllerSpec(t)
	}
	token, err := claim.NewToken("legion", testTree, role)
	if err != nil {
		t.Fatal(err)
	}
	return testSpec(t, token, role, testTree)
}

// A scratch per role would buy no isolation, since the roles of an issue share the pod and the disk
// whole, and each can read and write what the others write, while it would cost a copy of every
// cache per role. Bun hardlinks out of its install cache into whatever it installs for, so a file
// edited in place in node_modules is already in the packages every role runs from, whatever we do
// about caches. The two Go caches hold content addressed by its hash and the roles of one issue may
// fill them at once: of the build cache `go help cache` says "The cache is safe for concurrent
// invocations of the go command", and what reaches the module cache is a module zip or go.mod the
// go command has verified against a known hash in a directory it then makes read-only. The state
// home stays one per slot, for the browser broker's lock.
func TestTheIssuesRolesShareOneScratchAndOneGoCachePair(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	shared := [][2]string{
		{"TMPDIR", TreeRoot + "/scratch/tmp"},
		{"XDG_CACHE_HOME", TreeRoot + "/scratch/cache"},
		{"XDG_DATA_HOME", TreeRoot + "/scratch/data"},
		{"BUN_INSTALL_CACHE_DIR", TreeRoot + "/scratch/bun/install/cache"},
		{"GOCACHE", TreeRoot + "/go/build"},
		{"GOMODCACHE", TreeRoot + "/go/mod"},
	}
	for _, role := range r.launcherRoles() {
		main := workerOf(t, r, roleSpec(t, role))
		env := envOf(main)
		told := map[string]string{}
		for _, pair := range shared {
			name, want := pair[0], pair[1]
			dir := env[name]
			if dir != want {
				t.Errorf("%s is told %s=%q, want %q, the one directory every role of the issue is told", role, name, dir, want)
				continue
			}
			if mount := mountHolding(main, dir); mount == nil || mount.Name != issueVolume || mount.SubPath != "" {
				t.Errorf("%s: %s %q is on mount %+v, want the issue volume's own mount at %s", role, name, dir, mount, TreeRoot)
			}
			for _, theirs := range []string{"LEGION_WORKSPACE", "UV_PYTHON_INSTALL_DIR", "UV_CACHE_DIR"} {
				if path := env[theirs]; path != "" && overlaps(dir, path) {
					t.Errorf("%s: %s %q overlaps %s %q", role, name, dir, theirs, path)
				}
			}
			if other, taken := told[dir]; taken {
				t.Errorf("%s is told %s=%q and %s=%q; these are six directories, and the go command keeps its two caches apart", role, other, dir, name, dir)
			}
			told[dir] = name
		}
	}
}

// The runtime names PUBLIC_LEAK_CHECK at leakguard.InstalledCheck and the pod's launcher writes the
// check there, so a constant of the installer's is what keeps the two from drifting into a role
// told a check nothing ever put there: every write path of that role refuses when the file is not
// there. It is under the scratch because that is the place of the pod's disk every role is told the
// same of. The controller's pod is in the cases too: it writes to GitHub as a role does.
func TestEveryRoleIsToldTheLeakCheckItsPodInstalls(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(leakguard.InstalledCheck, scratchRoot+"/") {
		t.Errorf("the install puts the check at %s, want it under the issue's scratch %s", leakguard.InstalledCheck, scratchRoot)
	}
	for name, tc := range manifestCases(t) {
		main := workerOf(t, r, tc.spec)
		if told := envOf(main)["PUBLIC_LEAK_CHECK"]; told != leakguard.InstalledCheck {
			t.Errorf("%s is told PUBLIC_LEAK_CHECK=%q, want the installed check %q", name, told, leakguard.InstalledCheck)
		}
		if mount := mountHolding(main, leakguard.InstallDir); mount == nil || mount.Name != issueVolume || mount.SubPath != "" {
			t.Errorf("%s: the install directory %q is on mount %+v, want the pod's own volume mounted at %s", name, leakguard.InstallDir, mount, TreeRoot)
		}
	}
}

// The shim reads its list from podsafety.ScratchVariables and the runtime renders its own, so
// without this the two could drift silently: a role would be told a temporary directory nothing
// ever created, and mktemp and every library equivalent would fail in its first turn.
func TestTheRuntimeTellsTheShimEveryScratchDirectoryItMakes(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	env := envOf(workerOf(t, r, workerSpec(t)))
	// The shim makes XDG_STATE_HOME elsewhere.
	made := append(slices.Clone(podsafety.ScratchVariables), "XDG_STATE_HOME")
	for _, name := range made {
		if dir := env[name]; !strings.HasPrefix(dir, TreeRoot+"/") {
			t.Errorf("the shim makes %s, which the runtime sets to %q; want an absolute path under %s", name, dir, TreeRoot)
		}
	}
	// The runtime names these on the issue's volume for a reason of their own: LEGION_WORKSPACE is
	// the issue's checkout, which workspace-init provisions before the pod's launcher container
	// starts; uv makes its own Python and cache directories, which the issue's roles share by
	// design; and PUBLIC_LEAK_CHECK is no directory but a file the pod's launcher installs there.
	// Another exemption has to be argued for rather than slipped in.
	theirOwn := []string{"LEGION_WORKSPACE", "UV_PYTHON_INSTALL_DIR", "UV_CACHE_DIR", "PUBLIC_LEAK_CHECK"}
	for name, value := range env {
		if !strings.HasPrefix(value, TreeRoot+"/") || slices.Contains(made, name) || slices.Contains(theirOwn, name) {
			continue
		}
		t.Errorf("the runtime tells the role %s=%q on the issue's volume; the shim makes %v and EnsureStateHome the state home, so nothing would make it",
			name, value, podsafety.ScratchVariables)
	}
}

// uv links a project's .venv to an interpreter under UV_PYTHON_INSTALL_DIR and installs into it
// from UV_CACHE_DIR. Both are on the issue volume's own mount and outside the workspace, whose tree
// is the project's, so every role of the pod runs the .venv as it is and reuses what another role
// of the pod downloaded. The cache is at the same path in every pod and the interpreter directory
// is the issue's, so every pod of one issue names the same paths.
func TestUvKeepsItsPythonsAndCacheOnTheIssueVolume(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	child, err := claim.NewToken("legion", "LEGION-209", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	var envs []map[string]string
	for _, spec := range []runtime.SpawnSpec{rootSpec(t), workerSpec(t), testSpec(t, child, claim.RoleImplementer, "LEGION-209")} {
		main := workerOf(t, r, spec)
		env := envOf(main)
		for _, name := range []string{"UV_PYTHON_INSTALL_DIR", "UV_CACHE_DIR"} {
			dir := env[name]
			if mount := mountHolding(main, dir); mount == nil || mount.Name != issueVolume || mount.SubPath != "" {
				t.Errorf("%s %s: %s %q is on mount %+v, want the issue volume's own mount at %s", spec.Issue, spec.Role, name, dir, mount, TreeRoot)
			}
			if overlaps(dir, env["LEGION_WORKSPACE"]) {
				t.Errorf("%s %s: %s %q overlaps the workspace %s", spec.Issue, spec.Role, name, dir, env["LEGION_WORKSPACE"])
			}
		}
		envs = append(envs, env)
	}
	architect, tester, other := envs[0], envs[1], envs[2]
	if architect["UV_PYTHON_INSTALL_DIR"] != tester["UV_PYTHON_INSTALL_DIR"] {
		t.Errorf("two pods of one issue install Pythons into %q and %q; the later would not find the earlier's interpreter",
			architect["UV_PYTHON_INSTALL_DIR"], tester["UV_PYTHON_INSTALL_DIR"])
	}
	if other["UV_PYTHON_INSTALL_DIR"] == architect["UV_PYTHON_INSTALL_DIR"] {
		t.Errorf("two issues of one tree share the Python directory %q", other["UV_PYTHON_INSTALL_DIR"])
	}
	if architect["UV_CACHE_DIR"] != tester["UV_CACHE_DIR"] || other["UV_CACHE_DIR"] != architect["UV_CACHE_DIR"] {
		t.Errorf("the tree's pods use the caches %q, %q and %q; want one", architect["UV_CACHE_DIR"], tester["UV_CACHE_DIR"], other["UV_CACHE_DIR"])
	}
}

// A pod's own IP changes on every restart, so a daemon that runs as a pod hands pods a stable
// address instead, a Kubernetes Service's DNS name.
func TestTheManifestCarriesADNSNamedStreamAndDaemonURL(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.StreamURL = "tcp://legion-daemon-widgets.legion.svc:13371"
	opts.DaemonURL = "http://legion-daemon-widgets.legion.svc:13370"
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range podOf(t, r, workerSpec(t)).Containers {
		if !slices.Contains(c.Command, "tcp://legion-daemon-widgets.legion.svc:13371") {
			t.Errorf("the %s launcher's argv = %v, want it to dial tcp://legion-daemon-widgets.legion.svc:13371", c.Name, c.Command)
		}
	}
	worker := workerOf(t, r, workerSpec(t))
	if !slices.Contains(worker.Command, "tcp://legion-daemon-widgets.legion.svc:13371") {
		t.Errorf("the shim's argv = %v, want it to dial tcp://legion-daemon-widgets.legion.svc:13371", worker.Command)
	}
	if got := envOf(worker)["LEGION_DAEMON_URL"]; got != "http://legion-daemon-widgets.legion.svc:13370" {
		t.Errorf("LEGION_DAEMON_URL = %q, want http://legion-daemon-widgets.legion.svc:13370", got)
	}
}

func TestALaunchItCannotHonourIsRefused(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		edit func(*runtime.SpawnSpec)
		want string
	}{
		"no repository":     {func(s *runtime.SpawnSpec) { s.Repository = ghrepo.Repository{} }, "no repository"},
		"no default branch": {func(s *runtime.SpawnSpec) { s.DefaultBranch = "" }, "no default branch for repository sjawhar/legion-smoke"},
		"runtime-owned env": {func(s *runtime.SpawnSpec) { s.Env["PATH"] = "/bin" }, "Env sets PATH"},
		"composed env": {func(s *runtime.SpawnSpec) { s.Env[runtime.SpendAttributesVariable] = "legion.issue=OTHER-1" },
			"Env sets " + runtime.SpendAttributesVariable},
		"credential in env":   {func(s *runtime.SpawnSpec) { s.Env["ANTHROPIC_API_KEY"] = "x" }, "credential-shaped"},
		"gh token in env":     {func(s *runtime.SpawnSpec) { s.Env["GH_TOKEN"] = "x" }, "Env sets GH_TOKEN"},
		"boot token secret":   {func(s *runtime.SpawnSpec) { s.Secrets[bootTokenKey] = "x" }, "is a variable the runtime sets itself"},
		"provisioning secret": {func(s *runtime.SpawnSpec) { s.Secrets[provisionTokenKey] = "x" }, "a key the runtime writes itself"},
		"dispatch secret":     {func(s *runtime.SpawnSpec) { s.Secrets[dispatchTokenKey] = "x" }, "DISPATCH_TOKEN_FILE is a variable the runtime sets itself"},
		"prompt past one start frame": {func(s *runtime.SpawnSpec) { s.Prompt.Addressing = strings.Repeat("x", shimwire.MaxFrameBytes) },
			"the start frame that carries it to its pod's launcher would be"},
	} {
		t.Run(name, func(t *testing.T) {
			spec := workerSpec(t)
			tc.edit(&spec)
			if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("prepare: %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}

func TestNewRefusesOptionsNoPodCouldRun(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit func(*Options)
		want string
	}{
		"tag image":                 {func(o *Options) { o.Image = "ghcr.io/cybermonklabs/legion-worker:latest" }, "not pinned by digest"},
		"no class":                  {func(o *Options) { o.StorageClass = "" }, "no storage class"},
		"no volume size":            {func(o *Options) { o.IssueVolume = resource.Quantity{} }, "no issue volume size"},
		"unix stream":               {func(o *Options) { o.StreamURL = "unix:///run/legion.sock" }, "is not tcp://host:port"},
		"relative tool":             {func(o *Options) { o.Tools.Git = "git" }, "git path \"git\" is not absolute"},
		"bad project":               {func(o *Options) { o.Project = "s4a run" }, "is not a label value"},
		"url no bearer":             {func(o *Options) { o.DispatchURL = "https://dispatch.internal" }, "configured together"},
		"bearer no url":             {func(o *Options) { o.Dispatch.Bearer = "dispatch-bearer" }, "configured together"},
		"another pool":              {func(o *Options) { o.Scheduling.NodeSelector = map[string]string{poolKey: "gpu"} }, "legion.dev/pool"},
		"the pool restated":         {func(o *Options) { o.Scheduling.NodeSelector = map[string]string{poolKey: "legion"} }, "legion.dev/pool"},
		"no tokens":                 {func(o *Options) { o.Tokens = nil }, "no provisioning token source"},
		"no gh bundles":             {func(o *Options) { o.GitHubBundles = nil }, "no github bundle source"},
		"no gh dirs":                {func(o *Options) { o.GitHubDirs = nil }, "no github directories function"},
		"no repository set":         {func(o *Options) { o.CacheRepositories = nil }, "no repository set for the repository caches"},
		"no cache volume":           {func(o *Options) { o.RepositoryCache.Volume = resource.Quantity{} }, "repository cache volume 0 is not a positive quantity"},
		"no cache retention":        {func(o *Options) { o.RepositoryCache.Retain = 0 }, "repository cache retention 0s is not positive"},
		"an unreserved cache":       {func(o *Options) { o.RepositoryCache.Resources = corev1.ResourceRequirements{} }, "the repository cache reserves no cpu"},
		"the issue pod unreserved":  {func(o *Options) { o.Resources.Issue = corev1.ResourceRequirements{} }, "the issue pod reserves no cpu"},
		"the controller unreserved": {func(o *Options) { o.Resources.Controller = corev1.ResourceRequirements{} }, "the controller's pod reserves no cpu"},
		"a cache bucket with no account": {
			func(o *Options) { o.RepositoryCache.Bucket = "example-legion-packs" },
			`repository cache bucket "example-legion-packs" and ServiceAccount "" are set together or not at all`,
		},
		"a cache account with no bucket": {
			func(o *Options) { o.RepositoryCache.ServiceAccount = "legion-cache" },
			`repository cache bucket "" and ServiceAccount "legion-cache" are set together or not at all`,
		},
		"a cache account the pods run as": {
			func(o *Options) {
				o.Pod.ServiceAccount = "legion-worker"
				o.RepositoryCache.Bucket, o.RepositoryCache.ServiceAccount = "example-legion-packs", "legion-worker"
			},
			"repository cache ServiceAccount legion-worker is the one the issue pods run as",
		},
		"a cache account of default, which the pods run as when they name none": {
			func(o *Options) {
				o.RepositoryCache.Bucket, o.RepositoryCache.ServiceAccount = "example-legion-packs", "default"
			},
			"repository cache ServiceAccount default is the one the issue pods run as",
		},
		"a cache account the controller's pod runs as": {
			func(o *Options) {
				o.Pod.ServiceAccount, o.Pod.ControllerServiceAccount = "legion-worker", "legion-controller"
				o.RepositoryCache.Bucket, o.RepositoryCache.ServiceAccount = "example-legion-packs", "legion-controller"
			},
			"repository cache ServiceAccount legion-controller is the one the controller's pod runs as",
		},
		"the file session store": {
			func(o *Options) { o.SessionStore = ompsessions.Store{Kind: ompsessions.StoreVolume} },
			"no session store that keeps sessions in a database",
		},
		"no session store": {func(o *Options) { o.SessionStore = ompsessions.Store{} }, "no session store that keeps sessions in a database"},
		"cpu request past limit": {
			func(o *Options) {
				o.Resources.Issue.Requests[corev1.ResourceCPU] = resource.MustParse("2500m")
			},
			"the issue pod requests cpu 2500m past its limit 2",
		},
		"memory request past limit": {
			func(o *Options) {
				o.Resources.Issue.Requests[corev1.ResourceMemory] = resource.MustParse("9Gi")
			},
			"the issue pod requests memory 9Gi past its limit 8Gi",
		},
		"no memory": {
			func(o *Options) {
				delete(o.Resources.Controller.Requests, corev1.ResourceMemory)
				delete(o.Resources.Controller.Limits, corev1.ResourceMemory)
			},
			"the controller's pod reserves no memory",
		},
		"ephemeral-storage request past its limit": {
			func(o *Options) {
				o.Resources.Issue.Requests[corev1.ResourceEphemeralStorage] = resource.MustParse("90Gi")
			},
			"the issue pod requests ephemeral-storage 90Gi past its limit 80Gi",
		},
		"ephemeral-storage unset": {
			func(o *Options) {
				delete(o.Resources.Issue.Requests, corev1.ResourceEphemeralStorage)
				delete(o.Resources.Issue.Limits, corev1.ResourceEphemeralStorage)
			},
			"the issue pod bounds no ephemeral-storage",
		},
		"an extended resource": {
			func(o *Options) {
				o.Resources.Issue.Limits["nvidia.com/gpu"] = resource.MustParse("1")
			},
			"the issue pod names nvidia.com/gpu in its limits",
		},
		"a microVM project with no microvm block": {
			func(o *Options) { o.Sandbox = SandboxConfig{Type: SandboxMicroVM} },
			`no compute class for the pods that run in a microVM (sandbox type "microvm", canary issues [])`,
		},
		"a canary with no compute class": {
			func(o *Options) {
				o.Sandbox = SandboxConfig{CanaryIssues: []string{testTree}, MicroVM: &MicroVM{StorageClass: testMicroVMStorageClass}}
			},
			`no compute class for the pods that run in a microVM (sandbox type "", canary issues [LEGION-208])`,
		},
		"a microVM block with no storage class": {
			func(o *Options) {
				o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: &MicroVM{ComputeClass: testComputeClass}}
			},
			"no storage class for the disks of the issue pods that run in a microVM",
		},
		"a microVM block with no runtime class": {
			func(o *Options) {
				block := testMicroVM()
				block.RuntimeClass = ""
				o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: block}
			},
			"no runtime class for the pods that run in a microVM",
		},
		"a canary's microVM block with no guest memory": {
			func(o *Options) {
				block := testMicroVM()
				block.DefaultMemory = 0
				o.Sandbox = SandboxConfig{CanaryIssues: []string{testTree}, MicroVM: block}
			},
			"no guest memory for the pods that run in a microVM: 0 MiB is not a positive amount",
		},
		"a microVM block with a negative guest memory": {
			func(o *Options) {
				block := testMicroVM()
				block.DefaultMemory = -256
				o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: block}
			},
			"no guest memory for the pods that run in a microVM: -256 MiB is not a positive amount",
		},
		"broker no url": {
			func(o *Options) { o.AgentSecrets, o.Dispatch.Broker = exchangeEnrolled(), true },
			"configured together",
		},
		"bearer and broker": {
			func(o *Options) {
				o.DispatchURL, o.AgentSecrets = "https://dispatch.internal", exchangeEnrolled()
				o.Dispatch = DispatchCredential{Bearer: "dispatch-bearer", Broker: true}
			},
			"Dispatch.Bearer is given beside Dispatch.Broker",
		},
		"transition without the broker": {
			func(o *Options) {
				o.DispatchURL = "https://dispatch.internal"
				o.Dispatch = DispatchCredential{Bearer: "dispatch-bearer", Transition: "dispatch-transition"}
			},
			"Dispatch.Transition is given without Dispatch.Broker",
		},
		"the broker without an exchange audience": {
			func(o *Options) {
				o.DispatchURL, o.Dispatch.Broker = "https://dispatch.internal", true
				o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
			},
			"Dispatch.Broker is set but AgentSecrets names no exchange audience",
		},
	} {
		t.Run(name, func(t *testing.T) {
			opts := testOptions()
			tc.edit(&opts)
			if _, err := configure(opts); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("configure: %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}

// expectStaticEnvironmentReservations confirms that every initial worker variable is protected
// from a launch spec. Role-init supplies LEGION_REVIEW_GIT later. The published Git environment
// reservations stay reserved even though ordinary launches no longer set those names.
func expectStaticEnvironmentReservations(t testing.TB, what string, carried, reserved map[string]bool) {
	t.Helper()
	reservedOnly := []string{
		"LEGION_REVIEW_GIT", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM",
		"GIT_CONFIG_KEY_9", "GIT_CONFIG_VALUE_9", "GIT_CONFIG_KEY_10", "GIT_CONFIG_VALUE_10",
		"GIT_CONFIG_KEY_11", "GIT_CONFIG_VALUE_11", "GIT_CONFIG_KEY_12", "GIT_CONFIG_VALUE_12",
	}
	for _, name := range reservedOnly {
		if !reserved[name] || carried[name] {
			t.Errorf("%s must reserve %s without setting it in the initial environment", what, name)
		}
	}
	for name := range carried {
		if !reserved[name] {
			t.Errorf("%s carries %s without reserving it from a launch spec", what, name)
		}
	}
	for name := range reserved {
		if !slices.Contains(reservedOnly, name) && !carried[name] {
			t.Errorf("%s reserves %s but does not set it in any initial worker environment", what, name)
		}
	}
}

// runtime-owned and composed names together, with the exchange identity's two where the
// deployment names an exchange audience (Runtime.specOwned), protect the names the runtime places
// in a worker environment itself. Role-init supplies LEGION_REVIEW_GIT after it receives the
// recorded head and base. Published Git environment names also stay reserved without being set
// (expectStaticEnvironmentReservations). This covers a tree agent, a resumed tree agent, a
// Claude Code worker and the controller, under an enrollment that names an exchange audience
// and one that names none, which tells no role either exchange variable, each with the airlock
// switch naming both Apps' profiles, so a role is told the airlock's mirror. A name added to the
// environment and in no reservation is one a spec could override; any other absent reservation
// is a mismatch. The sets are kept apart by what an operator may do
// with a name, not by who writes the value the container carries: a composed name reaches the
// container with the operator's own value inside it (roleOperatorEnv), and every launch has a
// role, so the spend attributes are in every one of these environments. The settings overlays
// reach a role only where something names one, so the operator here sets its own, as a deployment
// does, and every environment carries them too.
func TestRuntimeOwnedIsWhatTheWorkerContainerIsToldByTheRuntime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		agentSecrets *AgentSecrets
	}{
		{"the exchange identity on", withBothAirlockProfiles(exchangeEnrolled())},
		{"the exchange identity off", withBothAirlockProfiles(rootEnrolled())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOptions()
			opts.DispatchURL, opts.Dispatch = "https://dispatch.internal", DispatchCredential{Bearer: "dispatch-bearer"}
			opts.AgentSecrets = tc.agentSecrets
			opts.TestPostgres = true
			// The settings overlays reach a role only where something names one, so the operator
			// here sets its own, as a deployment does.
			opts.Pod.Env = map[string]string{"PI_CONFIG_FILES": "/etc/legion-operator/overlay.yml"}
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			stamping := workerSpec(t)
			stamping.IssueTrailer = stamping.Issue
			// The resumed tree agent gets the session-exclusive input. The reviewer gets its
			// recorded head and base through agentEnv.
			resuming := stamping
			resuming.Generation, resuming.BootToken, resuming.ResumeSessionFile = 2, "boot-g2", resumeSession
			told := map[string]bool{}
			reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
			reviewer.ReviewHead = "0123456789abcdef0123456789abcdef01234567"
			for _, spec := range []runtime.SpawnSpec{stamping, resuming, reviewer, claudeWorkerSpec(t), controllerSpec(t)} {
				spec.Env, spec.Secrets = nil, nil
				env := envOf(workerOf(t, r, spec))
				for name := range env {
					told[name] = true
				}
			}
			expectStaticEnvironmentReservations(t, "the worker container", told, r.specOwned())
		})
	}
}

// A pane stamps `Dispatch: <KEY>` into its commits where the project names its repository, and the
// key reaches its jj overlay as LEGION_ISSUE_TRAILER. The controller's pod works no repository and
// no issue.
func TestAPodIsToldTheIssueKeyItStampsItsCommitsWith(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	stamping := workerSpec(t)
	stamping.IssueTrailer = stamping.Issue
	env := envOf(workerOf(t, r, stamping))
	for name, expect := range map[string]struct {
		want  string
		owned bool
	}{
		"LEGION_ISSUE":         {want: stamping.Issue, owned: true},
		"LEGION_ISSUE_TRAILER": {want: stamping.Issue, owned: true},
	} {
		if env[name] != expect.want {
			t.Errorf("a pane whose repository the project names is told %s=%q, want %q", name, env[name], expect.want)
		}
		if owned := runtimeOwned[name]; owned != expect.owned {
			t.Errorf("runtimeOwned[%s] = %t, want %t: the runtime owns the names it sets and no other", name, owned, expect.owned)
		}
	}
	claude := stamping
	claude.Backend = runtime.BackendClaude
	if got := envOf(workerOf(t, r, claude))["LEGION_ISSUE_TRAILER"]; got != stamping.Issue {
		t.Errorf("a Claude Code worker of the same claim is told LEGION_ISSUE_TRAILER=%q, want %q", got, stamping.Issue)
	}
	for name, spec := range map[string]runtime.SpawnSpec{
		"a worker whose repository the project does not name": workerSpec(t),
		"the controller": controllerSpec(t),
	} {
		if value, set := envOf(workerOf(t, r, spec))["LEGION_ISSUE_TRAILER"]; set {
			t.Errorf("%s is told LEGION_ISSUE_TRAILER=%q, want no such variable", name, value)
		}
	}
}

// The daemon merges the stall limits it holds into the spec's Env, and Env travels verbatim as
// plain pairs of the generation's start command, so they are no part of runtimeOwned, which a spec
// may not set.
func TestTheWorkerContainersEnvCarriesTheStallLimits(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	limits := map[string]string{
		"LEGION_STALL_ARCHITECT_AFTER": "3",
		"LEGION_STALL_CALL_BOUND_MS":   "3600000",
		"LEGION_STALL_CALL_GRACE_MS":   "300000",
		"LEGION_STALL_REMINDER_MS":     "45000",
		"LEGION_STALL_RESUME_MS":       "15000",
		"LEGION_STALL_STEP_MS":         "120000",
		"LEGION_STALL_WAITING_MS":      "900000",
	}
	for kind, spec := range map[string]runtime.SpawnSpec{"a phase worker": workerSpec(t), "the controller": controllerSpec(t)} {
		t.Run(kind, func(t *testing.T) {
			maps.Copy(spec.Env, limits)
			env := envOf(workerOf(t, r, spec))
			for name, want := range limits {
				if env[name] != want {
					t.Errorf("%s's container is told %s=%q, want %q", kind, name, env[name], want)
				}
			}
		})
	}
}

// An address added to a launch and not to handedAddresses is one the daemon could move without any
// role it re-adopts being relaunched.
func TestHandedAddressesAreEveryAddressAPodCarries(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.DispatchURL, opts.Dispatch = "https://dispatch.internal.example", DispatchCredential{Bearer: "dispatch-bearer"}
	opts.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	for name, spec := range map[string]runtime.SpawnSpec{"a workflow role": workerSpec(t), "the controller": controllerSpec(t)} {
		t.Run(name, func(t *testing.T) {
			l, err := r.prepare(spec)
			if err != nil {
				t.Fatal(err)
			}
			start := launcherCommand(l, r)
			carried := map[string]string{}
			words := [][]string{start.Argv[:slices.Index(start.Argv, "--")]}
			for _, c := range podOf(t, r, spec).Containers {
				words = append(words, c.Command)
			}
			for _, command := range words {
				for i := 1; i < len(command); i++ {
					if strings.Contains(command[i], "://") {
						carried[command[i-1]] = command[i]
					}
				}
			}
			// The git configuration entries are not addresses but git configuration keys the
			// binary fixes, `credential.https://github.com.helper` among them, so no configuration
			// moves them.
			gitConfig := map[string]bool{}
			for _, entry := range GitConfigEnv() {
				gitConfig[entry.Name] = true
			}
			for _, pair := range start.Env {
				if name, value, _ := strings.Cut(pair, "="); runtimeOwned[name] && !gitConfig[name] && strings.Contains(value, "://") {
					carried[name] = value
				}
			}
			handed := map[string]string{}
			for _, a := range r.handedAddresses(l.enrolls(r)) {
				if a.value != "" {
					handed[a.name] = a.value
				}
			}
			if !maps.Equal(carried, handed) {
				t.Errorf("a role launched now carries the addresses %v, and handedAddresses is %v", carried, handed)
			}
		})
	}
}

func TestTheDispatchBearerIsARuntimeOption(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		url, bearer string
	}{
		"configured":     {"https://dispatch.internal", "dispatch-bearer"},
		"not configured": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			opts := testOptions()
			opts.DispatchURL, opts.Dispatch = tc.url, DispatchCredential{Bearer: tc.bearer}
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			l, err := r.prepare(workerSpec(t))
			if err != nil {
				t.Fatal(err)
			}
			pointer, pointed := envOf(workerOf(t, r, workerSpec(t)))["DISPATCH_TOKEN_FILE"]
			if got := l.secrets[dispatchTokenKey]; got != tc.bearer || pointed != (tc.bearer != "") {
				t.Fatalf("the launch carries %q as %s and DISPATCH_TOKEN_FILE is %q (set: %t), want %q",
					got, dispatchTokenKey, pointer, pointed, tc.bearer)
			}
			if want := generationDir(workerSpec(t).Generation) + "/" + dispatchTokenKey; pointed && pointer != want {
				t.Fatalf("DISPATCH_TOKEN_FILE = %q, want the generation's private %s", pointer, want)
			}
		})
	}
}

// The spec names the default branch as GitHub does, slash and all.
func TestTheInitContainerProvisionsAtTheSpecsDefaultBranch(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := workerSpec(t)
	spec.DefaultBranch = "release/v7.1"
	command := containerNamed(t, podOf(t, r, spec), initContainer).Command
	at := slices.Index(command, "--default-branch")
	if at < 0 || at+1 >= len(command) || command[at+1] != "release/v7.1" {
		t.Fatalf("the init container's command %q names no --default-branch release/v7.1", command)
	}
	if slices.Contains(command, "main") {
		t.Errorf("the init container's command %q names main", command)
	}
}

func TestAPodCarriesLegionsTokenExactlyWhenItIsEnrolled(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		secrets *AgentSecrets
		account string
	}{
		"not enrolled, the operator's account": {nil, "operator-worker"},
		"not enrolled, no account":             {nil, ""},
		"enrolled":                             {&AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}, "legion-worker"},
	} {
		t.Run(name, func(t *testing.T) {
			opts := goldenOptions()
			opts.Pod.ServiceAccount = tc.account
			opts.AgentSecrets = tc.secrets
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			l, err := r.prepare(manifestCases(t)["root"].spec)
			if err != nil {
				t.Fatal(err)
			}
			spec := r.podTemplate(l).Spec
			if spec.ServiceAccountName != tc.account || spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
				t.Fatalf("serviceAccountName %q automount %v", spec.ServiceAccountName, spec.AutomountServiceAccountToken)
			}
			var tokens []corev1.Volume
			for _, v := range spec.Volumes {
				if v.Projected != nil && slices.ContainsFunc(v.Projected.Sources, func(s corev1.VolumeProjection) bool { return s.ServiceAccountToken != nil }) {
					tokens = append(tokens, v)
				}
			}
			role := manifestCases(t)["root"].spec.Role
			worker := workerOf(t, r, manifestCases(t)["root"].spec)
			keyVolume := roleVolume(claim.SlotVolumeAgentSecretsKey, role)
			env := map[string]string{}
			for _, e := range worker.Env {
				env[e.Name] = e.Value
			}
			if tc.secrets == nil {
				if len(tokens) != 0 || env["AGENT_SECRETS_URL"] != "" || env["AGENT_SECRETS_KEY_DIR"] != "" || slices.Contains(worker.Command, "--agent-secrets-key-dir") {
					t.Fatalf("an unenrolled pod carries agent-secrets pieces: tokens %d, env %v, command %v", len(tokens), env, worker.Command)
				}
				return
			}
			if len(tokens) != 1 || tokens[0].Name != agentSecretsTokenVolume || len(tokens[0].Projected.Sources) != 1 {
				t.Fatalf("token volumes %+v, want exactly %s with one source", tokens, agentSecretsTokenVolume)
			}
			token := tokens[0].Projected.Sources[0].ServiceAccountToken
			if token.Audience != "agent-secrets" || token.ExpirationSeconds == nil || *token.ExpirationSeconds != 3600 || token.Path != AgentSecretsTokenFile {
				t.Fatalf("token source %+v", token)
			}
			mounts := map[string]corev1.VolumeMount{}
			for _, m := range worker.VolumeMounts {
				mounts[m.Name] = m
			}
			if m := mounts[agentSecretsTokenVolume]; m.MountPath != AgentSecretsTokenDir || !m.ReadOnly {
				t.Fatalf("token mount %+v, want read-only at %s", m, AgentSecretsTokenDir)
			}
			if m := mounts[keyVolume]; m.MountPath != roleDir(role)+"/"+launcher.RoleAgentSecretsDir || m.ReadOnly {
				t.Fatalf("key mount %+v, want writable at %s", m, roleDir(role)+"/"+launcher.RoleAgentSecretsDir)
			}
			key := slices.IndexFunc(spec.Volumes, func(v corev1.Volume) bool { return v.Name == keyVolume })
			if key < 0 || spec.Volumes[key].EmptyDir == nil || spec.Volumes[key].EmptyDir.Medium != corev1.StorageMediumMemory {
				t.Fatalf("key volume %+v, want a memory-backed emptyDir", spec.Volumes[key])
			}
			for _, init := range spec.InitContainers {
				for _, m := range init.VolumeMounts {
					if m.Name == agentSecretsTokenVolume || strings.HasPrefix(m.Name, claim.SlotVolumeAgentSecretsKey) {
						t.Fatalf("init container %s mounts %s", init.Name, m.Name)
					}
				}
			}
			if env["AGENT_SECRETS_URL"] != tc.secrets.URL || env["AGENT_SECRETS_KEY_DIR"] != AgentSecretsKeyDir {
				t.Fatalf("env %v", env)
			}
			want := []string{"--agent-secrets-key-dir", AgentSecretsKeyDir, "--pod-token-file", AgentSecretsTokenDir + "/" + AgentSecretsTokenFile, "--agent-secrets-bin", opts.Tools.AgentSecrets}
			joined := strings.Join(worker.Command, "\x00")
			if !strings.Contains(joined, strings.Join(want, "\x00")) || strings.Index(joined, "--agent-secrets-key-dir") > strings.Index(joined, "\x00--\x00") {
				t.Fatalf("shim command %v, want the three flags before --", worker.Command)
			}
			// The probe pod carries no agent-secrets token or key volume: it runs no shim and
			// enrolls nothing.
			probe := r.probeManifest("legion-probe-test", ImageProbe{Contract: 7}, time.Now().Add(time.Hour)).Spec.PodTemplate.Spec
			for _, v := range probe.Volumes {
				if v.Name == agentSecretsTokenVolume || strings.HasPrefix(v.Name, claim.SlotVolumeAgentSecretsKey) {
					t.Fatalf("the probe pod carries %s", v.Name)
				}
			}
		})
	}
}

func TestATreeRolesShimIsToldToWarmTheWorkspacesCodegraphIndex(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	worker := workerOf(t, r, workerSpec(t))
	shim := worker.Command[:slices.Index(worker.Command, "--")]
	if !slices.Contains(shim, "--warm-codegraph") {
		t.Fatalf("the shim runs as %v, want --warm-codegraph before --", worker.Command)
	}
	if envOf(worker)["LEGION_WORKSPACE"] == "" {
		t.Fatalf("the shim is told --warm-codegraph with no LEGION_WORKSPACE to warm; env %v", worker.Env)
	}
	// The shim's wait for the CodeGraph warm-up on its way out is bounded by the stop grace its
	// launcher kills it at, so the shim is told the same TerminationGrace the launcher runs with.
	at := slices.Index(shim, "--stop-grace")
	if at < 0 || at+1 >= len(shim) || shim[at+1] != r.terminationGrace.String() {
		t.Fatalf("the shim runs as %v, want --stop-grace %s, the launcher's own", shim, r.terminationGrace)
	}
}

// The cluster projects one volume per audience, so the exchange audience may not be the
// enrollment's own, and neither may be the Workload Identity pool a microVM pod's metadata endpoint
// holds a token for. 10m is the API server's floor and 1h the cluster's admission cap.
func TestNewRefusesAnAgentSecretsOptionNoPodCouldRun(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit func(*Options)
		want string
	}{
		"no url":      {func(o *Options) { o.AgentSecrets = &AgentSecrets{Audience: "a", TokenExpiry: time.Hour} }, "agent secrets: no broker URL"},
		"no audience": {func(o *Options) { o.AgentSecrets = &AgentSecrets{URL: "https://s", TokenExpiry: time.Hour} }, "agent secrets: no token audience"},
		"expiry too long": {func(o *Options) {
			o.AgentSecrets = &AgentSecrets{URL: "https://s", Audience: "a", TokenExpiry: 2 * time.Hour}
		}, "agent secrets: token expiry 2h0m0s is not between 10m0s and 1h0m0s"},
		"the exchange audience is the enrollment's": {func(o *Options) {
			o.AgentSecrets = &AgentSecrets{URL: "https://s", Audience: "a", TokenExpiry: time.Hour, ExchangeAudience: "a"}
		}, `agent secrets: the exchange audience is the enrollment's own, "a"`},
		"the enrollment's audience is the Workload Identity pool's": {func(o *Options) {
			o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}
			o.AgentSecrets = &AgentSecrets{URL: "https://s", Audience: testWorkloadPool, TokenExpiry: time.Hour}
		}, `agent secrets: the enrollment's audience is the Workload Identity pool's, "` + testWorkloadPool + `"`},
		"the exchange audience is the Workload Identity pool's": {func(o *Options) {
			o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}
			o.AgentSecrets = &AgentSecrets{URL: "https://s", Audience: "a", TokenExpiry: time.Hour, ExchangeAudience: testWorkloadPool}
		}, `agent secrets: the exchange audience is the Workload Identity pool's, "` + testWorkloadPool + `"`},
		"the enrollment's audience is the Workload Identity pool's on a canary": {func(o *Options) {
			o.Sandbox = SandboxConfig{CanaryIssues: []string{testTree}, MicroVM: testMicroVM()}
			o.AgentSecrets = &AgentSecrets{URL: "https://s", Audience: testWorkloadPool, TokenExpiry: time.Hour}
		}, `agent secrets: the enrollment's audience is the Workload Identity pool's, "` + testWorkloadPool + `"`},
		"no binary": {func(o *Options) {
			o.AgentSecrets = &AgentSecrets{URL: "https://s", Audience: "a", TokenExpiry: time.Hour}
			o.Tools.AgentSecrets = ""
		}, "the image's agent-secrets path \"\" is not absolute"},
	} {
		t.Run(name, func(t *testing.T) {
			opts := goldenOptions()
			tc.edit(&opts)
			_, err := configure(opts)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("configure() = %v, want %q", err, tc.want)
			}
		})
	}
}

// No pod carries the pool's token, so a block kept for a revert changes nothing.
func TestNewAcceptsABrokerAudienceEqualToThePoolOfABlockNoPodUses(t *testing.T) {
	t.Parallel()
	unused := SandboxConfig{Type: SandboxGVisor, MicroVM: testMicroVM()}
	for name, secrets := range map[string]*AgentSecrets{
		"the enrollment's audience": {URL: "https://s", Audience: testWorkloadPool, TokenExpiry: time.Hour},
		"the exchange audience":     {URL: "https://s", Audience: "a", ExchangeAudience: testWorkloadPool, TokenExpiry: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			sandboxRuntime(t, unused, func(o *Options) { o.AgentSecrets = secrets })
		})
	}
}

// The loader requires compute_class only while an issue pod runs in a microVM, so a revert that
// empties canary_issues can leave such a block in place.
func TestNewAcceptsAMicroVMBlockNoPodUsesWithNoComputeClass(t *testing.T) {
	t.Parallel()
	sandboxRuntime(t, SandboxConfig{Type: SandboxGVisor, MicroVM: &MicroVM{StorageClass: testMicroVMStorageClass}})
}

func operatorPod() Pod {
	expiry := int64(3600)
	return Pod{
		Env: map[string]string{"PI_CONFIG_FILES": "/etc/legion-operator/overlay.yml"},
		Volumes: []corev1.Volume{
			{Name: "operator-creds", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "legion-operator-creds", DefaultMode: new(int32(0o440))}}},
			{Name: "operator-config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: "legion-operator"},
				Items:                []corev1.KeyToPath{{Key: "models.yml", Path: "models.yml"}},
			}}},
			{Name: "operator-token", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{
				ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: "operator-audience", ExpirationSeconds: &expiry, Path: "token"},
			}}}}},
			{Name: "operator-share", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "team-share"}}},
			{Name: "operator-nas", VolumeSource: corev1.VolumeSource{NFS: &corev1.NFSVolumeSource{Server: "nas.internal.example", Path: "/exports/builds"}}},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "operator-creds", MountPath: "/etc/legion-operator/creds", ReadOnly: true},
			{Name: "operator-config", MountPath: ompAgentDir + "/models.yml", SubPath: "models.yml", ReadOnly: true},
			{Name: "operator-token", MountPath: "/var/run/operator", ReadOnly: true},
			{Name: "operator-share", MountPath: "/mnt/team", ReadOnly: true},
			{Name: "operator-nas", MountPath: "/mnt/nas"},
		},
		ServiceAccount: "operator-worker",
	}
}

// Where no controller_service_account is set, the controller's account is the issue pods', which
// makes it the Legion daemon service's own pod to the secrets broker, so it is granted the secrets
// that service owns.
func TestTheOperatorsPodReachesEveryPodLegionRuns(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.Pod = operatorPod()
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	probeSpec := r.probeManifest("legion-probe", ImageProbe{Contract: 5}, time.Time{}).Spec.PodTemplate.Spec
	for _, tc := range []struct {
		name  string
		pod   corev1.PodSpec
		agent corev1.Container
	}{
		{"root", podOf(t, r, rootSpec(t)), workerOf(t, r, rootSpec(t))},
		{"worker", podOf(t, r, workerSpec(t)), workerOf(t, r, workerSpec(t))},
		{"controller", podOf(t, r, controllerSpec(t)), workerOf(t, r, controllerSpec(t))},
		{"probe", probeSpec, containerNamed(t, probeSpec, probeContainer)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.pod.ServiceAccountName != opts.Pod.ServiceAccount {
				t.Errorf("serviceAccountName = %q, want the operator's %q", tc.pod.ServiceAccountName, opts.Pod.ServiceAccount)
			}
			for _, want := range opts.Pod.Volumes {
				var got []corev1.Volume
				for _, volume := range tc.pod.Volumes {
					if volume.Name == want.Name {
						got = append(got, volume)
					}
				}
				if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
					t.Errorf("the pod's volumes named %s are %+v, want exactly %+v", want.Name, got, want)
				}
			}
			agent := tc.agent
			for _, want := range opts.Pod.VolumeMounts {
				// An issue pod's roles container, and the controller's where the session
				// database names a writer audience, which these options do not, holds what belongs
				// under the home under HomeMountsDir; every other pod mounts it as configured.
				if tc.name == "root" || tc.name == "worker" {
					want = homeMountsView([]corev1.VolumeMount{want})[0]
				}
				if !slices.ContainsFunc(agent.VolumeMounts, func(m corev1.VolumeMount) bool { return reflect.DeepEqual(m, want) }) {
					t.Errorf("%s mounts %+v, want %+v among them", agent.Name, agent.VolumeMounts, want)
				}
			}
			if got := envOf(agent)["PI_CONFIG_FILES"]; got != opts.Pod.Env["PI_CONFIG_FILES"] {
				t.Errorf("%s's PI_CONFIG_FILES = %q, want the operator's %q", agent.Name, got, opts.Pod.Env["PI_CONFIG_FILES"])
			}
			for _, init := range tc.pod.InitContainers {
				for _, mount := range init.VolumeMounts {
					if strings.HasPrefix(mount.Name, "operator-") {
						t.Errorf("%s mounts the operator's %s", init.Name, mount.Name)
					}
				}
				if _, set := envOf(init)["PI_CONFIG_FILES"]; set {
					t.Errorf("%s is told the operator's PI_CONFIG_FILES", init.Name)
				}
			}
		})
	}
}

func TestTheControllersPodAloneRunsAsTheControllersServiceAccount(t *testing.T) {
	t.Parallel()
	resume := controllerSpec(t)
	resume.Generation, resume.BootToken, resume.ResumeSessionFile = 2, "boot-g2", controllerSession
	for name, tc := range map[string]struct{ pods, controller, wantController string }{
		"both named":                              {"operator-worker", "legion-controller", "legion-controller"},
		"the controller's alone named":            {"", "legion-controller", "legion-controller"},
		"the pods' alone named":                   {"operator-worker", "", "operator-worker"},
		"neither named, every pod on the default": {"", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			opts := goldenOptions()
			opts.Pod.ServiceAccount, opts.Pod.ControllerServiceAccount = tc.pods, tc.controller
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			for pod, spec := range map[string]runtime.SpawnSpec{"controller": controllerSpec(t), "resuming controller": resume} {
				if got := podOf(t, r, spec).ServiceAccountName; got != tc.wantController {
					t.Errorf("the %s's pod runs as %q, want %q", pod, got, tc.wantController)
				}
			}
			others := map[string]corev1.PodSpec{
				"root":             podOf(t, r, rootSpec(t)),
				"worker":           podOf(t, r, workerSpec(t)),
				"implementer":      podOf(t, r, childSpec(t)),
				"image probe":      r.probeManifest(probeSandboxName, ImageProbe{Contract: 5}, time.Time{}).Spec.PodTemplate.Spec,
				"repository cache": r.cachePodTemplate(CacheSandboxName(testProject, cacheRepo), cacheRepo).Spec,
			}
			for pod, spec := range others {
				if spec.ServiceAccountName != tc.pods {
					t.Errorf("the %s pod runs as %q, want pod.service_account %q", pod, spec.ServiceAccountName, tc.pods)
				}
			}
		})
	}
}

// Each provider key is a file named for the variable Oh My Pi reads, which the worker's shim
// exports into Oh My Pi's environment; each providers secret is a file of its own name that the
// container's `<NAME>_FILE` names, so the shim exports it to no one. With neither a provider key
// nor a providers secret the Secret is still mounted under the postgres store, holding the session
// database's URL alone, so no pod of that store runs without the volume and no shim without the
// directory.
func TestTheProvidersSecretReachesEveryPodAsItsOwnFiles(t *testing.T) {
	t.Parallel()
	const providersSecret = "legion-" + testProject + "-providers"
	const seed = "SUAIBDPBAUTWCWBKIO6XHQNINK5FWJW4OHLXC3HQ2KFE4PEJUA44CNHTC4"
	nats := []string{"NATS_NKEY_SEED"}
	natsItem := corev1.KeyToPath{Key: "NATS_NKEY_SEED", Path: "NATS_NKEY_SEED"}
	anthropic := corev1.KeyToPath{Key: "anthropic", Path: "ANTHROPIC_API_KEY"}
	sessionItem := corev1.KeyToPath{Key: testSessionDSNKey, Path: ompsessions.DSNFileName}
	for _, tc := range []struct {
		name      string
		keys      map[string]string
		providers []string
		specSeed  bool
		items     []corev1.KeyToPath
	}{
		{"provider keys", map[string]string{"GEMINI_API_KEY": "gemini", "ANTHROPIC_API_KEY": "anthropic"}, nil, false,
			[]corev1.KeyToPath{anthropic, {Key: "gemini", Path: "GEMINI_API_KEY"}, sessionItem}},
		{"the session database's URL alone", nil, nil, false, []corev1.KeyToPath{sessionItem}},
		{"the seed with provider keys", map[string]string{"ANTHROPIC_API_KEY": "anthropic"}, nats, true, []corev1.KeyToPath{anthropic, natsItem, sessionItem}},
		{"the seed alone", nil, nats, true, []corev1.KeyToPath{natsItem, sessionItem}},
		{"the seed, on a spec that carries none", nil, nats, false, []corev1.KeyToPath{natsItem, sessionItem}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOptions()
			opts.ProviderKeys, opts.ProvidersSecrets = tc.keys, tc.providers
			opts.LaunchSecrets = []string{"ENVOY_TOKEN", "NATS_NKEY_SEED"}
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			spec := workerSpec(t)
			spec.Secrets = map[string]string{"ENVOY_TOKEN": "envoy-bearer"}
			if tc.specSeed {
				spec.Secrets["NATS_NKEY_SEED"] = seed
			}
			l, err := r.prepare(spec)
			if err != nil {
				t.Fatal(err)
			}
			if _, copied := l.secrets["NATS_NKEY_SEED"]; copied {
				t.Errorf("the claim's Secret carries NATS_NKEY_SEED: %v", slices.Sorted(maps.Keys(l.secrets)))
			}
			worker := r.podTemplate(l).Spec
			probe := r.probeManifest("legion-probe", ImageProbe{Contract: 5}, time.Time{}).Spec.PodTemplate.Spec
			workerProcess := workerOf(t, r, spec)
			for _, pod := range []struct {
				spec      corev1.PodSpec
				container string
				agent     corev1.Container
			}{{worker, workerContainer, workerProcess}, {probe, probeContainer, containerNamed(t, probe, probeContainer)}} {
				var volumes []corev1.Volume
				for _, volume := range pod.spec.Volumes {
					if volume.Secret != nil && volume.Secret.SecretName == providersSecret {
						volumes = append(volumes, volume)
					}
					if volume.Secret != nil && strings.HasPrefix(volume.Secret.SecretName, SandboxName(workerToken)) {
						for _, item := range volume.Secret.Items {
							if item.Key == "NATS_NKEY_SEED" {
								t.Errorf("%s's boot projection carries NATS_NKEY_SEED", pod.container)
							}
						}
					}
				}
				mounted := func(c corev1.Container) []corev1.VolumeMount {
					var mounts []corev1.VolumeMount
					for _, mount := range c.VolumeMounts {
						if slices.ContainsFunc(volumes, func(v corev1.Volume) bool { return v.Name == mount.Name }) || mount.MountPath == ProvidersDir {
							mounts = append(mounts, mount)
						}
					}
					return mounts
				}
				agent := pod.agent
				for _, init := range pod.spec.InitContainers {
					if got := mounted(init); len(got) != 0 {
						t.Errorf("%s mounts the providers Secret: %+v", init.Name, got)
					}
				}
				want := &corev1.SecretVolumeSource{SecretName: providersSecret, Items: tc.items, DefaultMode: new(int32(0o440))}
				if len(volumes) != 1 || !reflect.DeepEqual(volumes[0].Secret, want) {
					t.Errorf("%s's pod holds the providers Secret as %+v, want once as %+v", pod.container, volumes, *want)
				}
				if got := mounted(agent); len(got) != 1 || got[0].MountPath != ProvidersDir || !got[0].ReadOnly || got[0].SubPath != "" {
					t.Errorf("%s mounts the providers Secret as %+v, want once, read-only, at %s", pod.container, got, ProvidersDir)
				}
				env := envOf(agent)
				pointer, pointed := env["NATS_NKEY_SEED_FILE"]
				if want := tc.providers != nil; pointed != want || (want && pointer != ProvidersDir+"/NATS_NKEY_SEED") {
					t.Errorf("%s's NATS_NKEY_SEED_FILE = %q (set: %t), want %s/NATS_NKEY_SEED set %t", pod.container, pointer, pointed, ProvidersDir, want)
				}
				for name, value := range env {
					if strings.Contains(value, seed) {
						t.Errorf("%s's %s carries the seed", pod.container, name)
					}
				}
				if _, set := env["NATS_NKEY_SEED"]; set {
					t.Errorf("%s sets NATS_NKEY_SEED", pod.container)
				}
			}
			main := workerProcess
			shim := main.Command[:slices.Index(main.Command, "--")]
			at := slices.Index(shim, "--provider-env-dir")
			if at < 0 || at+1 == len(shim) || shim[at+1] != ProvidersDir {
				t.Errorf("the shim runs as %v, want --provider-env-dir %s", shim, ProvidersDir)
			}
		})
	}
}

// A providers secret must be a launch secret: CheckPod refuses a provider key or operator variable
// colliding with a launch secret's pointer, which is what keeps a providers secret's file and
// pointer the runtime's alone.
func TestNewRefusesAProvidersSecretThatIsNoLaunchSecret(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.LaunchSecrets, opts.ProvidersSecrets = []string{"ENVOY_TOKEN"}, []string{"NATS_NKEY_SEED"}
	if _, err := configure(opts); err == nil || err.Error() != "sandbox runtime: providers secret NATS_NKEY_SEED is not a launch secret (ENVOY_TOKEN)" {
		t.Fatalf("configure = %v, want the refusal naming NATS_NKEY_SEED", err)
	}
}

// legionVolumeNames, legionMountPaths, and the runtime's reserved names with the composed names
// and the image probe's own (probeOwned) — what CheckPod knows of as Legion's in the operator's
// pod, the exchange identity's names among them where the deployment names an exchange audience —
// are exactly what Legion's own pods carry, apart from the explicit static reservations
// (expectStaticEnvironmentReservations). Role-init supplies LEGION_REVIEW_GIT later, and the
// published Git environment names stay reserved. This covers every volume of every pod a launch
// or the image probe runs, and every
// mount and initial environment variable of the containers the operator's pieces join (the
// agent's and the probe's), with every optional piece the runtime adds configured and nothing of a
// spec's or the operator's but the operator's own settings overlays, a composed name a role is
// told only where something names one, under an enrollment that names an exchange audience and
// under one that names none, whose pods carry none of the exchange identity, each with the airlock
// switch naming both Apps' profiles, and under a session store that names a writer audience and
// one that names none. Among the goldens' cases is a Claude
// Code worker, which alone is told three of the variables; none of them works a repository the
// project names, so the worker below, which does, is built here for the one variable such a pod
// alone carries. The image probe's own names join the names a spec may not set (specOwned) in the
// variables' list, but specOwned holds none of them: the probe's container carries each and
// CheckPod refuses each, and no worker carries one, so no spec is refused for it. A piece added to
// a pod and not to its list is one an operator could collide with unrefused; an absent reservation
// must be one of the explicit static reservations.
func TestLegionsOwnNamesAreWhatItsPodsCarry(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.DispatchURL, opts.Dispatch = "https://dispatch.internal", DispatchCredential{Bearer: "dispatch-bearer"}
	opts.ProviderKeys = map[string]string{"ANTHROPIC_API_KEY": "anthropic"}
	opts.TestPostgres = true
	// The settings overlays are a composed name a role is told only where something names one.
	opts.Pod.Env = map[string]string{"PI_CONFIG_FILES": "/etc/legion-operator/overlay.yml"}
	opts.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}
	for name, agentSecrets := range map[string]*AgentSecrets{
		"the exchange identity on":  withBothAirlockProfiles(exchangeEnrolled()),
		"the exchange identity off": withBothAirlockProfiles(rootEnrolled()),
	} {
		t.Run(name, func(t *testing.T) {
			var r *Runtime
			volumes, mounts, env := map[string]bool{}, map[string]bool{}, map[string]bool{}
			carry := func(pod corev1.PodSpec, agent corev1.Container) {
				for _, volume := range pod.Volumes {
					volumes[volume.Name] = true
				}
				for _, mount := range agent.VolumeMounts {
					// Every role's own mounts lie under RolesDir, which is reserved whole; a
					// container that runs the launcher's roles-dir form holds what belongs under the
					// home under HomeMountsDir, which is reserved whole too, at the path each is
					// bound back at.
					switch path := mount.MountPath; {
					case path == RolesDir || strings.HasPrefix(path, RolesDir+"/"):
						mounts[RolesDir] = true
					case strings.HasPrefix(path, HomeMountsDir+"/"):
						mounts[HomeMountsDir] = true
						mounts[podHome+strings.TrimPrefix(path, HomeMountsDir)] = true
					default:
						mounts[path] = true
					}
				}
				for _, variable := range agent.Env {
					env[variable.Name] = true
				}
			}
			// One store names a writer audience, whose pods carry the session writer token and whose
			// controller mounts nothing at the fixed paths its single-role form mounts at. Neither
			// store's pods carry every name of Legion's alone.
			for _, store := range []ompsessions.Store{opts.SessionStore, cloudSQLWriterStore} {
				opts := opts
				opts.AgentSecrets, opts.SessionStore = agentSecrets, store
				var err error
				if r, err = configure(opts); err != nil {
					t.Fatal(err)
				}
				for _, tc := range manifestCases(t) {
					spec := tc.spec
					spec.Env, spec.Secrets = nil, nil
					pod := podOf(t, r, spec)
					carry(pod, workerOf(t, r, spec))
				}
				// No golden case stamps commits or starts a reviewer. Include both fixtures so
				// the test covers the issue key and the reviewer's recorded head and base.
				stamping := workerSpec(t)
				stamping.Env, stamping.Secrets = nil, nil
				stamping.IssueTrailer = stamping.Issue
				carry(podOf(t, r, stamping), workerOf(t, r, stamping))
				reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
				reviewer.Env, reviewer.Secrets = nil, nil
				reviewer.ReviewHead = "0123456789abcdef0123456789abcdef01234567"
				carry(podOf(t, r, reviewer), workerOf(t, r, reviewer))
				probe := r.probeManifest("legion-probe", ImageProbe{Contract: 5}, time.Time{}).Spec.PodTemplate.Spec
				carry(probe, containerNamed(t, probe, probeContainer))
			}
			// The one path no container mounts: role-init binds the pod's test server log there in
			// every role's namespace, over the file the worker image makes.
			mounts[TestPGLogFile] = true
			exchange := agentSecrets.ExchangeAudience != ""
			for _, list := range []struct {
				name    string
				got     []string
				carried map[string]bool
			}{
				{"legionVolumeNames", legionVolumeNames(append(slices.Clone(claim.Roles), claim.RoleController), exchange), volumes},
				{"legionMountPaths", legionMountPaths(exchange), mounts},
			} {
				listed := map[string]bool{}
				for _, entry := range list.got {
					listed[entry] = true
				}
				if !maps.Equal(listed, list.carried) {
					t.Errorf("%s is %v, and Legion's pods carry %v", list.name, slices.Sorted(maps.Keys(listed)), slices.Sorted(maps.Keys(list.carried)))
				}
			}
			reserved := maps.Clone(r.specOwned())
			maps.Copy(reserved, probeOwned)
			expectStaticEnvironmentReservations(t, "Legion's pod containers", env, reserved)
		})
	}
}

// An operator's mount over a path in the image a pod runs or loads from would hide it. Claude Code
// itself is not one: the image carries none.
func TestImageOwnedPathsCoverWhatAPodRunsFromTheImage(t *testing.T) {
	t.Parallel()
	for _, used := range []string{
		defaultAgent, envoyPlugin, legionPlugin, testOptions().Tools.Legion,
		ompProfileDir + "/plugins/node_modules", ompAgentDir + "/agent.db", ompAgentDir + "/models.db",
		claudeBun, claudePluginDir, claudeCodePin + "/package.json", claudeCodePin + "/package-lock.json",
	} {
		if !slices.ContainsFunc(imageOwnedPaths(), func(owned string) bool {
			return used == owned || strings.HasPrefix(used, owned+"/")
		}) {
			t.Errorf("%s is not under imageOwnedPaths %v", used, imageOwnedPaths())
		}
	}
}

// Pinned as the exact key set of the pod spec the manifest sends, so a field added to the template
// shows here by name. The golden options name a priority class and neither a selector nor
// tolerations, so a gVisor pod sends neither.
func TestEveryLegionPodAsksNothingOfItsPlacementBeyondTheOperatorsScheduling(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"automountServiceAccountToken", "containers", "enableServiceLinks", "initContainers",
		"priorityClassName", "restartPolicy", "runtimeClassName", "securityContext", "terminationGracePeriodSeconds",
		"volumes",
	}
	taint := func(key, value string) map[string]any {
		return map[string]any{"key": key, "operator": "Equal", "value": value, "effect": "NoSchedule"}
	}
	for name, tc := range manifestCases(t) {
		t.Run(name, func(t *testing.T) {
			tc.apply(r)
			manifest := manifestOf(t, r, tc.spec).(map[string]any)
			pod := manifest["spec"].(map[string]any)["podTemplate"].(map[string]any)["spec"].(map[string]any)
			where := tc.sandbox.Of(tc.spec.Issue)
			if tc.spec.Role == claim.RoleController {
				where = tc.sandbox.Controller()
			}
			// selector and tolerations are nil, a key the pod spec does not send, where the pod has none.
			var selector, tolerations any
			expected := slices.Clone(want)
			if where == SandboxMicroVM {
				class := tc.sandbox.MicroVM.ComputeClass
				selector, tolerations = map[string]any{computeClassKey: class}, []any{taint(computeClassKey, class)}
				expected = append(expected, "nodeSelector", "tolerations")
			}
			if tc.spec.Role == claim.RoleController {
				expected = slices.DeleteFunc(expected, func(key string) bool { return key == "initContainers" })
				if tc.controllerAccount != "" {
					expected = append(expected, "serviceAccountName")
				}
			}
			slices.Sort(expected)
			if got := slices.Sorted(maps.Keys(pod)); !slices.Equal(got, expected) {
				t.Errorf("the pod spec sent carries %v, want exactly %v", got, expected)
			}
			if got := pod["nodeSelector"]; !reflect.DeepEqual(got, selector) {
				t.Errorf("the pod selects %v, want exactly %v", got, selector)
			}
			if got := pod["tolerations"]; !reflect.DeepEqual(got, tolerations) {
				t.Errorf("the pod tolerates %v, want exactly %v", got, tolerations)
			}
		})
	}
}

// A microVM project's runtime also builds its cache and probe pods, which run in gVisor whatever
// the sandbox block says, so a microVM pod that wrote its class into that runtime's selector would
// show in them. Each runtime is configured with a scheduling of its own, and every expectation is
// written out, so no map or slice of a pod, the configuration or an expectation is another's.
func TestNoLegionPodCarriesThePoolPlacement(t *testing.T) {
	t.Parallel()
	// poolLabel is written out so the test holds this key and not whatever the runtime's constant
	// names.
	const poolLabel = "legion.dev/pool"
	resume := manifestCases(t)["resume"].spec
	block := testMicroVM()
	dedicated := corev1.Toleration{Key: "example.com/dedicated", Operator: corev1.TolerationOpEqual, Value: "builds", Effect: corev1.TaintEffectNoSchedule}
	for name, operator := range map[string]struct {
		scheduling  func() Scheduling
		selector    map[string]string
		tolerations []corev1.Toleration
	}{
		"no scheduling": {func() Scheduling { return Scheduling{} }, map[string]string{}, nil},
		"the operator's scheduling": {
			func() Scheduling {
				return Scheduling{NodeSelector: map[string]string{"kubernetes.io/arch": "amd64"}, Tolerations: []corev1.Toleration{dedicated}}
			},
			map[string]string{"kubernetes.io/arch": "amd64"}, []corev1.Toleration{dedicated},
		},
	} {
		t.Run(name, func(t *testing.T) {
			gVisorScheduling, microVMScheduling := operator.scheduling(), operator.scheduling()
			gVisor := sandboxRuntime(t, SandboxConfig{}, func(o *Options) { o.Scheduling = gVisorScheduling })
			microVM := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: block}, func(o *Options) { o.Scheduling = microVMScheduling })
			probe := func(r *Runtime) corev1.PodSpec {
				return r.probeManifest(probeSandboxName, ImageProbe{Contract: 3, RoleReferences: testRoleReferences}, time.Now()).Spec.PodTemplate.Spec
			}
			for what, tc := range map[string]struct {
				pod   corev1.PodSpec
				class string
			}{
				"a fresh issue pod":                         {podOf(t, gVisor, rootSpec(t)), ""},
				"a resumed issue pod":                       {podOf(t, gVisor, resume), ""},
				"the controller's pod of a gVisor project":  {podOf(t, gVisor, controllerSpec(t)), ""},
				"a repository cache pod":                    {gVisor.cacheManifest(cacheRepo).Spec.PodTemplate.Spec, ""},
				"the image probe pod":                       {probe(gVisor), ""},
				"a microVM issue pod":                       {podOf(t, microVM, rootSpec(t)), block.ComputeClass},
				"the controller's pod of a microVM project": {podOf(t, microVM, controllerSpec(t)), block.ComputeClass},
				"a microVM project's repository cache pod":  {microVM.cacheManifest(cacheRepo).Spec.PodTemplate.Spec, ""},
				"a microVM project's image probe pod":       {probe(microVM), ""},
			} {
				t.Run(what, func(t *testing.T) {
					if value, ok := tc.pod.NodeSelector[poolLabel]; ok {
						t.Errorf("the pod selects the Legion pool's label %s=%q, want no %s key in its node selector", poolLabel, value, poolLabel)
					}
					for _, toleration := range tc.pod.Tolerations {
						if toleration.Key == poolLabel {
							t.Errorf("the pod tolerates the Legion pool's taint %+v, want no toleration of %s", toleration, poolLabel)
						}
					}
					wantSelector, wantTolerations, runtimeClass := map[string]string{}, slices.Clone(operator.tolerations), gvisor
					maps.Copy(wantSelector, operator.selector)
					if tc.class != "" {
						wantSelector[computeClassKey] = tc.class
						wantTolerations = append(wantTolerations, computeClassToleration(tc.class))
						runtimeClass = "microvm"
					}
					if !maps.Equal(tc.pod.NodeSelector, wantSelector) {
						t.Errorf("the pod selects %v, want exactly %v", tc.pod.NodeSelector, wantSelector)
					}
					if !slices.Equal(tc.pod.Tolerations, wantTolerations) {
						t.Errorf("the pod tolerates %+v, want exactly %+v", tc.pod.Tolerations, wantTolerations)
					}
					if got := tc.pod.RuntimeClassName; got == nil || *got != runtimeClass {
						t.Errorf("the pod runs under the RuntimeClass %s, want %s", runtimeClassText(got), runtimeClass)
					}
				})
			}
			for kind, scheduling := range map[string]Scheduling{"gVisor": gVisorScheduling, "microVM": microVMScheduling} {
				if !maps.Equal(scheduling.NodeSelector, operator.selector) || !slices.Equal(scheduling.Tolerations, operator.tolerations) {
					t.Errorf("building the %s runtime's pods left the operator's scheduling selecting %v and tolerating %+v, want %v and %+v as configured", kind, scheduling.NodeSelector, scheduling.Tolerations, operator.selector, operator.tolerations)
				}
			}
		})
	}
}

// An issue pod's disk is a generic ephemeral volume, which Kubernetes creates with the pod and
// deletes with the pod, so an issue's work never outlives the pod that did it. The one exception is
// a microVM pod under keep_volume, whose Sandbox owns its kept volume, so its case is left out
// here. The pinned CRD declares ephemeral.volumeClaimTemplate.metadata a bare object with no
// properties, so a label set there would be pruned by the API server without a word.
func TestAnIssuePodOwnsItsDiskAndItsSandboxOwnsNoVolume(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range manifestCases(t) {
		t.Run(name, func(t *testing.T) {
			tc.apply(r)
			l, err := r.prepare(tc.spec)
			if err != nil {
				t.Fatal(err)
			}
			if l.kind == (controllerPod{}) {
				t.Skip("the controller's Sandbox owns its volume")
			}
			if keptVolume(issuePod{}, tc.sandbox.MicroVM) {
				t.Skip("a microVM pod's Sandbox owns its kept volume (TestOnlyAMicroVMPodKeepsItsVolume)")
			}
			if got := r.sandboxManifest(l).Spec.VolumeClaimTemplates; len(got) != 0 {
				t.Errorf("the issue's Sandbox owns %+v, want no volume claim template: its pod owns its disk", got)
			}
			template := podDisk(t, r.podTemplate(l).Spec)
			if !reflect.ValueOf(template.ObjectMeta).IsZero() {
				t.Errorf("its claim template carries metadata %+v, want none: the CRD prunes every field of it", template.ObjectMeta)
			}
			storageClass := opts.StorageClass
			if tc.sandbox.Of(tc.spec.Issue) == SandboxMicroVM {
				storageClass = tc.sandbox.MicroVM.StorageClass
			}
			want := corev1.PersistentVolumeClaimSpec{
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				StorageClassName: &storageClass,
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: opts.IssueVolume},
				},
			}
			if !reflect.DeepEqual(template.Spec, want) {
				t.Errorf("its claim is %+v, want %+v", template.Spec, want)
			}
		})
	}
}

// The controller's Sandbox owns a volume claim template, so a relaunch finds the working root its
// last pod left on it. The daemon's restricted identity has no PVC verb, so the labels the claim is
// created with are the labels it keeps for life.
func TestTheControllersClaimTemplateCarriesItsProjectAndRoleAlone(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range manifestCases(t) {
		t.Run(name, func(t *testing.T) {
			tc.apply(r)
			l, err := r.prepare(tc.spec)
			if err != nil {
				t.Fatal(err)
			}
			if l.kind != (controllerPod{}) {
				t.Skip("an issue's Sandbox owns no claim template, or its kept volume's (TestOnlyAMicroVMPodKeepsItsVolume)")
			}
			templates := r.sandboxManifest(l).Spec.VolumeClaimTemplates
			if len(templates) != 1 || templates[0].Metadata.Name != issueVolume {
				t.Fatalf("the controller's Sandbox owns %+v, want the one %s template", templates, issueVolume)
			}
			want := map[string]string{labelProject: testProject, labelRole: string(claim.RoleController)}
			if got := templates[0].Metadata.Labels; !maps.Equal(got, want) {
				t.Errorf("the claim template carries %v, want exactly %v", got, want)
			}
		})
	}
}

// testRuntimeClass and testDefaultMemory are what the loader settles a block that names no
// runtime_class and no default_memory to, which the goldens record.
const (
	testComputeClass        = "example-microvm"
	testMicroVMStorageClass = "example-microvm-rwo"
	testRuntimeClass        = "microvm"
	testDefaultMemory       = 256
	testWorkloadPool        = "example-project.svc.id.goog"
	testIdentityProvider    = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"
)

func testMicroVM() *MicroVM {
	return &MicroVM{
		ComputeClass: testComputeClass, StorageClass: testMicroVMStorageClass,
		RuntimeClass: testRuntimeClass, DefaultMemory: testDefaultMemory,
		Metadata: &MetadataEndpoint{WorkloadPool: testWorkloadPool, IdentityProvider: testIdentityProvider},
	}
}

func keptMicroVM() *MicroVM {
	block := testMicroVM()
	block.KeepVolume = true
	return block
}

func sandboxRuntime(t *testing.T, block SandboxConfig, edits ...func(*Options)) *Runtime {
	t.Helper()
	opts := goldenOptions()
	opts.Sandbox = block
	for _, edit := range edits {
		edit(&opts)
	}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func sandboxOf(c config.SandboxConfig) SandboxConfig {
	block := SandboxConfig{Type: SandboxType(c.Type), CanaryIssues: c.CanaryIssues}
	if m := c.MicroVM; m != nil {
		block.MicroVM = &MicroVM{
			ComputeClass: m.ComputeClass, StorageClass: m.StorageClass, RuntimeClass: m.RuntimeClass, DefaultMemory: m.DefaultMemory,
			KeepVolume: m.KeepVolume,
		}
		if endpoint := m.Metadata; endpoint != nil {
			block.MicroVM.Metadata = &MetadataEndpoint{WorkloadPool: endpoint.WorkloadPool, IdentityProvider: endpoint.IdentityProvider}
		}
	}
	return block
}

func computeClassToleration(class string) corev1.Toleration {
	return corev1.Toleration{Key: computeClassKey, Operator: corev1.TolerationOpEqual, Value: class, Effect: corev1.TaintEffectNoSchedule}
}

var metadataFlags = []string{"--metadata-workload-pool", "--metadata-identity-provider"}

func renderedSandbox(t *testing.T, template podTemplate) SandboxType {
	t.Helper()
	pod := template.Spec
	marks := map[string]bool{
		"runtimeClassName microvm":                                      pod.RuntimeClassName != nil && *pod.RuntimeClassName == "microvm",
		"the node selector " + computeClassKey + "=" + testComputeClass: pod.NodeSelector[computeClassKey] == testComputeClass,
		"the toleration of " + testComputeClass:                         slices.Contains(pod.Tolerations, computeClassToleration(testComputeClass)),
		"the label " + labelSandbox + "=microvm":                        template.Metadata.Labels[labelSandbox] == "microvm",
		"--microvm on the launcher":                                     slices.Contains(pod.Containers[0].Command, "--microvm"),
	}
	var carried, lacked []string
	for _, mark := range slices.Sorted(maps.Keys(marks)) {
		if marks[mark] {
			carried = append(carried, mark)
		} else {
			lacked = append(lacked, mark)
		}
	}
	switch {
	case len(lacked) == 0:
		return SandboxMicroVM
	case len(carried) > 0:
		t.Fatalf("the pod carries %q of a microVM pod's marks and lacks %q", carried, lacked)
	}
	if pod.RuntimeClassName == nil || *pod.RuntimeClassName != gvisor {
		t.Fatalf("a pod with no microVM mark runs under the RuntimeClass %s, want %s", runtimeClassText(pod.RuntimeClassName), gvisor)
	}
	if value, ok := template.Metadata.Labels[labelSandbox]; ok {
		t.Fatalf("a gVisor pod carries the label %s=%q", labelSandbox, value)
	}
	return SandboxGVisor
}

func checkNoMetadataEndpoint(t *testing.T, pod corev1.PodSpec) {
	t.Helper()
	for _, volume := range pod.Volumes {
		if volume.Name == workloadIdentityTokenVolume {
			t.Errorf("the pod carries the volume %+v", volume)
		}
	}
	for _, c := range slices.Concat(pod.InitContainers, pod.Containers) {
		for _, mount := range c.VolumeMounts {
			if mount.Name == workloadIdentityTokenVolume || mount.MountPath == WorkloadIdentityDir || mount.MountPath == ControllerWorkloadIdentityDir {
				t.Errorf("%s mounts %+v", c.Name, mount)
			}
		}
		for _, flag := range metadataFlags {
			if slices.Contains(c.Command, flag) {
				t.Errorf("%s runs %q, which carries %s", c.Name, c.Command, flag)
			}
		}
	}
}

// A gVisor project beside a microvm block no issue pod uses is what a revert of a canary leaves in
// place.
func TestAGVisorProjectRendersTodaysIssuePod(t *testing.T) {
	t.Parallel()
	for name, block := range map[string]SandboxConfig{
		"no sandbox block":                     {},
		"gvisor beside an inert microvm block": {Type: SandboxGVisor, MicroVM: testMicroVM()},
	} {
		t.Run(name, func(t *testing.T) {
			r := sandboxRuntime(t, block)
			for name, tc := range manifestCases(t) {
				if tc.sandbox.AnyMicroVM() {
					continue
				}
				t.Run(name, func(t *testing.T) {
					// The case's enrollment and controller account alone: its sandbox, gVisor's, is
					// the block's here.
					r.agentSecrets, r.pod.ControllerServiceAccount = tc.agentSecrets, tc.controllerAccount
					checkGolden(t, name, manifestOf(t, r, tc.spec))
					template := r.podTemplate(launchOf(t, r, tc.spec))
					if got := renderedSandbox(t, template); got != SandboxGVisor {
						t.Fatalf("the pod runs in %s, want gVisor", got)
					}
					if class, ok := template.Spec.NodeSelector[computeClassKey]; ok {
						t.Errorf("the pod selects the compute class %q", class)
					}
					for _, toleration := range template.Spec.Tolerations {
						if toleration.Key == computeClassKey {
							t.Errorf("the pod tolerates %+v", toleration)
						}
					}
					// The inert block names the metadata endpoint.
					checkNoMetadataEndpoint(t, template.Spec)
				})
			}
		})
	}
}

// The legion.dev/sandbox=microvm label is the one a NetworkPolicy selects the pod by.
func TestAMicroVMProjectRendersItsIssuePodsOnTheMicroVMClass(t *testing.T) {
	t.Parallel()
	dedicated := corev1.Toleration{Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "legion", Effect: corev1.TaintEffectNoSchedule}
	r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}, func(o *Options) {
		o.Scheduling.NodeSelector = map[string]string{"kubernetes.io/arch": "amd64"}
		o.Scheduling.Tolerations = []corev1.Toleration{dedicated}
	})
	for name, spec := range map[string]runtime.SpawnSpec{"the root's": rootSpec(t), "another issue's": childSpec(t)} {
		t.Run(name, func(t *testing.T) {
			template := r.podTemplate(launchOf(t, r, spec))
			pod := template.Spec
			if pod.RuntimeClassName == nil || *pod.RuntimeClassName != "microvm" {
				t.Errorf("the pod runs under the RuntimeClass %s, want microvm", runtimeClassText(pod.RuntimeClassName))
			}
			selector := map[string]string{"kubernetes.io/arch": "amd64", computeClassKey: testComputeClass}
			if !maps.Equal(pod.NodeSelector, selector) {
				t.Errorf("the pod selects %v, want exactly %v", pod.NodeSelector, selector)
			}
			tolerations := []corev1.Toleration{dedicated, computeClassToleration(testComputeClass)}
			if !reflect.DeepEqual(pod.Tolerations, tolerations) {
				t.Errorf("the pod tolerates %+v, want exactly %+v", pod.Tolerations, tolerations)
			}
			if got := template.Metadata.Labels[labelSandbox]; got != "microvm" {
				t.Errorf("the pod is labelled %s=%q, want microvm", labelSandbox, got)
			}
			if got := renderedSandbox(t, template); got != SandboxMicroVM {
				t.Errorf("the pod runs in %s, want a microVM", got)
			}
		})
	}
}

func TestAnIssuesSandboxIsTheTypeOrTheOtherOneForItsExactKeyOnTheCanaryList(t *testing.T) {
	t.Parallel()
	gVisorProject := SandboxConfig{Type: SandboxGVisor, CanaryIssues: []string{"LEGSMOKE-7"}}
	microVMProject := SandboxConfig{Type: SandboxMicroVM, CanaryIssues: []string{"LEGSMOKE-7"}}
	for _, tc := range []struct {
		name   string
		config SandboxConfig
		issue  string
		want   SandboxType
	}{
		{"a canary of a gVisor project", gVisorProject, "LEGSMOKE-7", SandboxMicroVM},
		{"another issue of a gVisor project", gVisorProject, "LEGSMOKE-8", SandboxGVisor},
		{"a key the canary's is a prefix of", gVisorProject, "LEGSMOKE-70", SandboxGVisor},
		{"a canary of a microVM project", microVMProject, "LEGSMOKE-7", SandboxGVisor},
		{"another issue of a microVM project", microVMProject, "LEGSMOKE-8", SandboxMicroVM},
		{"an issue of a gVisor project with no canary", SandboxConfig{Type: SandboxGVisor}, "LEGSMOKE-7", SandboxGVisor},
		// No loaded file holds the zero value.
		{"an issue under the zero value", SandboxConfig{}, "LEGSMOKE-7", SandboxGVisor},
	} {
		if got := tc.config.Of(tc.issue); got != tc.want {
			t.Errorf("%s: Of(%s) = %s, want %s", tc.name, tc.issue, got, tc.want)
		}
	}
}

func TestACanaryIssueOfAGVisorProjectRendersAMicroVMPod(t *testing.T) {
	t.Parallel()
	r := sandboxRuntime(t, SandboxConfig{Type: SandboxGVisor, CanaryIssues: []string{"LEGION-209"}, MicroVM: testMicroVM()})
	if got := renderedSandbox(t, r.podTemplate(launchOf(t, r, childSpec(t)))); got != SandboxMicroVM {
		t.Errorf("the canary LEGION-209's pod runs in %s, want a microVM", got)
	}
	if got := renderedSandbox(t, r.podTemplate(launchOf(t, r, rootSpec(t)))); got != SandboxGVisor {
		t.Errorf("LEGION-208's pod runs in %s, want gVisor", got)
	}
	checkGolden(t, "root", manifestOf(t, r, rootSpec(t)))
}

func TestAnIssueOfAMicroVMProjectOnTheCanaryListRendersAGVisorPod(t *testing.T) {
	t.Parallel()
	r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, CanaryIssues: []string{"LEGION-209"}, MicroVM: testMicroVM()})
	if got := renderedSandbox(t, r.podTemplate(launchOf(t, r, childSpec(t)))); got != SandboxGVisor {
		t.Errorf("the canary LEGION-209's pod runs in %s, want gVisor", got)
	}
	plain := sandboxRuntime(t, SandboxConfig{})
	if got, want := manifestOf(t, r, childSpec(t)), manifestOf(t, plain, childSpec(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("the canary's Sandbox is\n%v\nwant a gVisor project's\n%v", got, want)
	}
	if got := renderedSandbox(t, r.podTemplate(launchOf(t, r, rootSpec(t)))); got != SandboxMicroVM {
		t.Errorf("LEGION-208's pod runs in %s, want a microVM", got)
	}
}

const microVMProjectFile = `project: LEGION
state_dir: /var/lib/legion
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
bind: 10.0.0.5
daemon_url: http://10.0.0.5:13370
envoy_url: http://envoy-listener.internal.example:9020
nats_urls: [nats://nats.internal.example:4222]
envoy_token_file: /var/run/legion/ENVOY_TOKEN
operator_token_file: /var/run/legion/OPERATOR_TOKEN
dispatch_url: https://dispatch.internal.example
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
projects:
  LEGION: {}
github_apps:
  implement: { app_id: "1", private_key_command: "exit 1" }
  review: { app_id: "2", private_key_command: "exit 1" }
runtime:
  kubernetes:
    namespace: legion
    image: ` + testImage + `
    storage_class: example-standard-rwo
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    sandbox:
      type: microvm
      microvm:
        compute_class: ` + testComputeClass + `
`

// A block that names no class takes the daemon's: the loader settles a microvm block without
// storage_class on runtime.kubernetes.storage_class, and the daemon hands the runtime that class as
// the block's.
func TestAMicroVMPodTakesTheMicroVMStorageClassOrTheDaemons(t *testing.T) {
	t.Parallel()
	t.Run("the block's own class", func(t *testing.T) {
		r := sandboxRuntime(t, SandboxConfig{CanaryIssues: []string{"LEGION-209"}, MicroVM: testMicroVM()})
		for what, tc := range map[string]struct {
			spec runtime.SpawnSpec
			want string
		}{
			"the canary's microVM pod": {childSpec(t), testMicroVMStorageClass},
			"a gVisor issue pod":       {rootSpec(t), "gp2"},
		} {
			if got := podDisk(t, podOf(t, r, tc.spec)).Spec.StorageClassName; got == nil || *got != tc.want {
				t.Errorf("%s's disk is on the class %v, want %s", what, got, tc.want)
			}
		}
		templates := r.sandboxManifest(launchOf(t, r, controllerSpec(t))).Spec.VolumeClaimTemplates
		if len(templates) != 1 || templates[0].Spec.StorageClassName == nil || *templates[0].Spec.StorageClassName != "gp2" {
			t.Errorf("the controller's Sandbox claims %+v, want its one disk on gp2", templates)
		}
	})
	t.Run("the daemon's class, which the loader fills in", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "legion.yaml")
		if err := os.WriteFile(path, []byte(microVMProjectFile), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadForValidation(path, func(string) string { return "" })
		if err != nil {
			t.Fatalf("LoadForValidation: %v", err)
		}
		k := cfg.Runtime.Kubernetes
		r := sandboxRuntime(t, sandboxOf(k.Sandbox), func(o *Options) { o.StorageClass = k.StorageClass })
		if got := podDisk(t, podOf(t, r, rootSpec(t))).Spec.StorageClassName; got == nil || *got != "example-standard-rwo" {
			t.Errorf("the microVM pod's disk is on the class %v, want the daemon's example-standard-rwo", got)
		}
		if got := renderedSandbox(t, r.podTemplate(launchOf(t, r, rootSpec(t)))); got != SandboxMicroVM {
			t.Errorf("the pod runs in %s, want a microVM", got)
		}
	})
}

func TestTheMicroVMKeepVolumeKey(t *testing.T) {
	t.Parallel()
	const key = "runtime.kubernetes.sandbox.microvm.keep_volume"
	var row *config.ConfigNestedKey
	for _, entry := range config.ConfigReference() {
		for i, nested := range entry.Nested {
			if nested.Path+"."+nested.Name == key {
				row = &entry.Nested[i]
			}
		}
	}
	switch {
	case row == nil:
		t.Errorf("the config reference has no row for %s", key)
	case row.Default != "`false`":
		t.Errorf("the config reference gives %s the default %q, want `false`", key, row.Default)
	}
	load := func(t *testing.T, lines string) (config.Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "legion.yaml")
		if err := os.WriteFile(path, []byte(microVMProjectFile+lines), 0o600); err != nil {
			t.Fatal(err)
		}
		return config.LoadForValidation(path, func(string) string { return "" })
	}
	for _, tc := range []struct {
		name, lines string
		want        bool
	}{
		{name: "no key", want: false},
		{name: "keep_volume: true", lines: "        keep_volume: true\n", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := load(t, tc.lines)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if got := cfg.Runtime.Kubernetes.Sandbox.MicroVM.KeepVolume; got != tc.want {
				t.Errorf("%s settled %v, want %v", key, got, tc.want)
			}
		})
	}
	t.Run("keep_volume: maybe", func(t *testing.T) {
		_, err := load(t, "        keep_volume: maybe\n")
		if want := key + " must be true or false"; err == nil || err.Error() != want {
			t.Errorf("LoadForValidation error = %v, want %q", err, want)
		}
	})
}

func TestOnlyAMicroVMPodKeepsItsVolume(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	specs := map[string]runtime.SpawnSpec{"LEGION-208": rootSpec(t), "LEGION-209": childSpec(t)}
	for name, tc := range map[string]struct {
		block SandboxConfig
		kept  []string
	}{
		"a gvisor project with no canary": {SandboxConfig{Type: SandboxGVisor, MicroVM: keptMicroVM()}, nil},
		"a gvisor project whose canary is LEGION-209": {
			SandboxConfig{Type: SandboxGVisor, CanaryIssues: []string{"LEGION-209"}, MicroVM: keptMicroVM()}, []string{"LEGION-209"},
		},
		"a microvm project whose canary is LEGION-209": {
			SandboxConfig{Type: SandboxMicroVM, CanaryIssues: []string{"LEGION-209"}, MicroVM: keptMicroVM()}, []string{"LEGION-208"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := sandboxRuntime(t, tc.block)
			for issue, spec := range specs {
				l := launchOf(t, r, spec)
				manifest := r.sandboxManifest(l)
				templates := manifest.Spec.VolumeClaimTemplates
				pod := r.podTemplate(l).Spec
				kept := slices.Contains(tc.kept, issue)
				if decoded, stored := keptReadings(t, manifest); decoded != kept || stored != kept {
					t.Errorf("%s's Sandbox reads as kept %v decoded and %v stored, want %v", issue, decoded, stored, kept)
				}
				if !kept {
					if len(templates) != 0 {
						t.Errorf("%s's Sandbox owns %+v, want no claim template: its pod owns its disk", issue, templates)
					}
					podDisk(t, pod)
					continue
				}
				if len(templates) != 1 || templates[0].Metadata.Name != issueVolume {
					t.Fatalf("%s's Sandbox owns %+v, want the one %s template of its kept volume", issue, templates, issueVolume)
				}
				labels := map[string]string{labelProject: testProject, labelIssue: issue, labelVolume: volumeKept}
				if got := templates[0].Metadata.Labels; !maps.Equal(got, labels) {
					t.Errorf("%s's claim template carries %v, want exactly %v and no tree", issue, got, labels)
				}
				storageClass := testMicroVMStorageClass
				want := corev1.PersistentVolumeClaimSpec{
					AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					StorageClassName: &storageClass,
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: opts.IssueVolume},
					},
				}
				if got := templates[0].Spec; !reflect.DeepEqual(got, want) {
					t.Errorf("%s's kept claim is %+v, want %+v", issue, got, want)
				}
				if mount := mountHolding(containerNamed(t, pod, l.kind.container()), TreeRoot); mount == nil || mount.Name != issueVolume || mount.MountPath != TreeRoot {
					t.Errorf("%s's pod mounts %+v at %s, want its %s volume", issue, mount, TreeRoot, issueVolume)
				}
				disk := podDiskSource(t, pod)
				if disk.PersistentVolumeClaim == nil || disk.PersistentVolumeClaim.ClaimName != IssueClaimName(spec.Claim) || disk.Ephemeral != nil {
					t.Errorf("%s's pod's %s volume is %+v, want the claim %s alone", issue, issueVolume, disk, IssueClaimName(spec.Claim))
				}
			}
			if len(tc.block.CanaryIssues) == 0 {
				checkGolden(t, "root", manifestOf(t, r, rootSpec(t)))
			}
			controllerGolden := "controller"
			if tc.block.Controller() == SandboxMicroVM {
				controllerGolden = "controller-microvm"
			}
			r.pod.ControllerServiceAccount = manifestCases(t)[controllerGolden].controllerAccount
			checkGolden(t, controllerGolden, manifestOf(t, r, controllerSpec(t)))
			// The controller's Sandbox owns an `issue` template, and is not kept.
			if decoded, stored := keptReadings(t, r.sandboxManifest(launchOf(t, r, controllerSpec(t)))); decoded || stored {
				t.Errorf("the controller's Sandbox reads as kept %v decoded and %v stored, want neither", decoded, stored)
			}
		})
	}
	t.Run("keep_volume false", func(t *testing.T) {
		r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()})
		checkGolden(t, "root-microvm", manifestOf(t, r, rootSpec(t)))
	})
}

func keptReadings(t *testing.T, s sandbox) (decoded, stored bool) {
	t.Helper()
	u, err := encodeSandbox(s)
	if err != nil {
		t.Fatal(err)
	}
	return ownsKeptVolume(&s), storedOwnsKeptVolume(u)
}

func TestAMicroVMPodKeepsTheStopEvictionAnnotations(t *testing.T) {
	t.Parallel()
	r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()})
	template := r.podTemplate(launchOf(t, r, rootSpec(t)))
	if got := renderedSandbox(t, template); got != SandboxMicroVM {
		t.Fatalf("the pod runs in %s, want a microVM", got)
	}
	// The guest memory it asks Kata for is testMicroVM's 256 MiB.
	want := map[string]string{doNotDisruptAnnotation: "true", safeToEvictAnnotation: "false", podShapeAnnotation: podShape(r, issuePod{}, testMicroVM()),
		contractAnnotation: strconv.Itoa(testContracts.Daemon), leakCheckerAnnotation: testLeakCheck.ManifestSHA256,
		settingsOverlaysAnnotation: noOverlaysRecord(claim.Roles), kataDefaultMemoryAnnotation: "256"}
	if got := template.Metadata.Annotations; !maps.Equal(got, want) {
		t.Errorf("the microVM pod's annotations are %v, want exactly %v", got, want)
	}
}

// A deployment names a class of its own so that its microVMs get one whose fixed overhead leaves
// room for the guest's memory. A microVM pod's recorded shape names the class it runs under, so a
// change of it replaces the pod.
func TestAMicroVMPodRendersTheConfiguredRuntimeClass(t *testing.T) {
	t.Parallel()
	roomy := testMicroVM()
	roomy.RuntimeClass = "legion-microvm-roomy"
	for name, tc := range map[string]struct {
		block *MicroVM
		want  string
	}{
		"a block that names microvm":              {testMicroVM(), "microvm"},
		"a block that names legion-microvm-roomy": {roomy, "legion-microvm-roomy"},
	} {
		t.Run(name, func(t *testing.T) {
			r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, CanaryIssues: []string{"LEGION-209"}, MicroVM: tc.block})
			probe := r.probeManifest(probeSandboxName, ImageProbe{Contract: 3, RoleReferences: testRoleReferences}, time.Now()).Spec.PodTemplate
			for what, pod := range map[string]struct {
				template podTemplate
				class    string
				// A pod in a microVM records its sandbox in its shape.
				microVM bool
			}{
				"the root's microVM issue pod":  {r.podTemplate(launchOf(t, r, rootSpec(t))), tc.want, true},
				"the controller's microVM pod":  {r.podTemplate(launchOf(t, r, controllerSpec(t))), tc.want, true},
				"the canary's gVisor issue pod": {r.podTemplate(launchOf(t, r, childSpec(t))), gvisor, false},
				"a repository cache pod":        {r.cacheManifest(cacheRepo).Spec.PodTemplate, gvisor, false},
				"the image probe pod":           {probe, gvisor, false},
			} {
				if got := pod.template.Spec.RuntimeClassName; got == nil || *got != pod.class {
					t.Errorf("%s runs under the RuntimeClass %s, want %s", what, runtimeClassText(got), pod.class)
				}
				if !pod.microVM {
					continue
				}
				var record struct {
					Sandbox struct {
						RuntimeClass string `json:"runtime_class"`
					} `json:"sandbox"`
				}
				shape := pod.template.Metadata.Annotations[podShapeAnnotation]
				if err := json.Unmarshal([]byte(shape), &record); err != nil {
					t.Fatalf("%s records the shape %q: %v", what, shape, err)
				}
				if record.Sandbox.RuntimeClass != pod.class {
					t.Errorf("%s records the runtime class %q in its shape %s, want %s, the class it runs under", what, record.Sandbox.RuntimeClass, shape, pod.class)
				}
			}
		})
	}
}

func TestAMicroVMPodCarriesTheKataDefaultMemoryAnnotation(t *testing.T) {
	t.Parallel()
	sized := testMicroVM()
	sized.DefaultMemory = 512
	for name, tc := range map[string]struct {
		sandbox       SandboxConfig
		memory, class string
	}{
		"a microVM project whose block names 256": {
			SandboxConfig{Type: SandboxMicroVM, CanaryIssues: []string{"LEGION-209"}, MicroVM: testMicroVM()}, "256", "microvm",
		},
		"a microVM project whose block names 512": {
			SandboxConfig{Type: SandboxMicroVM, CanaryIssues: []string{"LEGION-209"}, MicroVM: sized}, "512", "microvm",
		},
		"a gVisor project beside a block that names 512": {SandboxConfig{Type: SandboxGVisor, MicroVM: sized}, "", gvisor},
	} {
		t.Run(name, func(t *testing.T) {
			r := sandboxRuntime(t, tc.sandbox)
			probe := r.probeManifest(probeSandboxName, ImageProbe{Contract: 3, RoleReferences: testRoleReferences}, time.Now()).Spec.PodTemplate
			for what, pod := range map[string]struct {
				template      podTemplate
				memory, class string
			}{
				"the root's issue pod":   {r.podTemplate(launchOf(t, r, rootSpec(t))), tc.memory, tc.class},
				"the controller's pod":   {r.podTemplate(launchOf(t, r, controllerSpec(t))), tc.memory, tc.class},
				"LEGION-209's issue pod": {r.podTemplate(launchOf(t, r, childSpec(t))), "", gvisor},
				"a repository cache pod": {r.cacheManifest(cacheRepo).Spec.PodTemplate, "", gvisor},
				"the image probe pod":    {probe, "", gvisor},
			} {
				memory, carried := pod.template.Metadata.Annotations[kataDefaultMemoryAnnotation]
				switch {
				case pod.memory == "" && carried:
					t.Errorf("%s asks Kata for %s=%q, want no such annotation", what, kataDefaultMemoryAnnotation, memory)
				case pod.memory != "" && memory != pod.memory:
					t.Errorf("%s asks Kata for %s=%q (carried %t), want %q", what, kataDefaultMemoryAnnotation, memory, carried, pod.memory)
				}
				if got := pod.template.Spec.RuntimeClassName; got == nil || *got != pod.class {
					t.Errorf("%s runs under the RuntimeClass %s, want %s", what, runtimeClassText(got), pod.class)
				}
			}
		})
	}
}

func TestAMicroVMPodToleratesItsComputeClass(t *testing.T) {
	t.Parallel()
	scaleOut := computeClassToleration("Scale-Out")
	dedicated := corev1.Toleration{Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "legion", Effect: corev1.TaintEffectNoSchedule}
	r := sandboxRuntime(t, SandboxConfig{CanaryIssues: []string{"LEGION-209"}, MicroVM: testMicroVM()}, func(o *Options) {
		o.Scheduling.NodeSelector = map[string]string{computeClassKey: "Scale-Out", "kubernetes.io/arch": "amd64"}
		o.Scheduling.Tolerations = []corev1.Toleration{scaleOut, dedicated}
	})
	for what, tc := range map[string]struct {
		spec        runtime.SpawnSpec
		class       string
		tolerations []corev1.Toleration
	}{
		"the canary's microVM pod": {childSpec(t), testComputeClass, []corev1.Toleration{dedicated, computeClassToleration(testComputeClass)}},
		"a gVisor issue pod":       {rootSpec(t), "Scale-Out", []corev1.Toleration{scaleOut, dedicated}},
	} {
		pod := podOf(t, r, tc.spec)
		selector := map[string]string{computeClassKey: tc.class, "kubernetes.io/arch": "amd64"}
		if !maps.Equal(pod.NodeSelector, selector) {
			t.Errorf("%s selects %v, want exactly %v", what, pod.NodeSelector, selector)
		}
		if !reflect.DeepEqual(pod.Tolerations, tc.tolerations) {
			t.Errorf("%s tolerates %+v, want exactly %+v", what, pod.Tolerations, tc.tolerations)
		}
	}
	if r.scheduling.NodeSelector[computeClassKey] != "Scale-Out" || !reflect.DeepEqual(r.scheduling.Tolerations, []corev1.Toleration{scaleOut, dedicated}) {
		t.Errorf("the operator's scheduling now reads %+v, want it as the operator wrote it", r.scheduling)
	}
}

// A microVM launch puts the label on the Sandbox's pod template, where the Agent Sandbox controller
// copies a pod's labels from, and so on the pod. This gVisor project's canary list names an issue,
// which never moves the controller's pod into a microVM.
func TestOnlyAMicroVMPodCarriesTheSandboxLabel(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Sandbox = SandboxConfig{CanaryIssues: []string{testTree}, MicroVM: testMicroVM()}
	}))
	loc := g.spawn(rootSpec(t))
	name := loc.Sandbox.Name
	s := g.sandbox(name)
	if s == nil {
		t.Fatalf("the launch left no Sandbox %s", name)
	}
	if got := s.Spec.PodTemplate.Metadata.Labels[labelSandbox]; got != "microvm" {
		t.Errorf("the Sandbox's pod template is labelled %s=%q, want microvm", labelSandbox, got)
	}
	if pod := g.pod(name); pod == nil || pod.Labels[labelSandbox] != "microvm" {
		t.Errorf("the pod %s is not labelled %s=microvm: %+v", name, labelSandbox, pod)
	}
	kind := (issuePod{}).labels(testProject, launchOf(t, g.r, rootSpec(t)))
	if !maps.Equal(s.Labels, kind) {
		t.Errorf("the Sandbox is labelled %v, want exactly its kind's %v", s.Labels, kind)
	}
	secrets := []string{secretName(name)}
	for _, role := range claim.Roles {
		secrets = append(secrets, roleSecretName(name, role))
	}
	for _, secret := range secrets {
		held := g.secret(secret)
		if held == nil {
			t.Errorf("the launch wrote no Secret %s", secret)
			continue
		}
		if !maps.Equal(held.Labels, kind) {
			t.Errorf("the Secret %s is labelled %v, want exactly its pod kind's %v", secret, held.Labels, kind)
		}
	}
	for what, spec := range map[string]runtime.SpawnSpec{"a gVisor issue pod": childSpec(t), "the controller's pod": controllerSpec(t)} {
		if value, ok := g.r.podTemplate(launchOf(t, g.r, spec)).Metadata.Labels[labelSandbox]; ok {
			t.Errorf("%s is labelled %s=%q", what, labelSandbox, value)
		}
	}
}

// The controller's disk stays on runtime.kubernetes.storage_class under every configuration, since
// its Sandbox's claim template is immutable.
func TestTheControllerPodRunsInTheProjectsSandbox(t *testing.T) {
	t.Parallel()
	scaleOut := computeClassToleration("Scale-Out")
	dedicated := corev1.Toleration{Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "legion", Effect: corev1.TaintEffectNoSchedule}
	scheduling := func(o *Options) {
		o.Scheduling.NodeSelector = map[string]string{computeClassKey: "Scale-Out", "kubernetes.io/arch": "amd64"}
		o.Scheduling.Tolerations = []corev1.Toleration{scaleOut, dedicated}
	}
	storageClass := goldenOptions().StorageClass
	block := testMicroVM()
	if block.StorageClass == storageClass || block.Metadata == nil {
		t.Fatalf("the microvm block %+v names the storage class %s or no metadata endpoint, so this test proves nothing", block, storageClass)
	}
	issue := rootSpec(t)
	encoded := func(r *Runtime) []byte {
		t.Helper()
		sent, err := json.Marshal(manifestOf(t, r, controllerSpec(t)))
		if err != nil {
			t.Fatal(err)
		}
		return sent
	}
	plainSandbox := encoded(sandboxRuntime(t, SandboxConfig{}, scheduling))
	for _, tc := range []struct {
		config     string
		sandbox    SandboxConfig
		controller SandboxType
	}{
		{"microvm", SandboxConfig{Type: SandboxMicroVM, MicroVM: block}, SandboxMicroVM},
		{"gvisor-canary", SandboxConfig{Type: SandboxGVisor, CanaryIssues: []string{issue.Issue}, MicroVM: block}, SandboxGVisor},
		{"gvisor-block", SandboxConfig{Type: SandboxGVisor, MicroVM: block}, SandboxGVisor},
		{"no-block", SandboxConfig{}, SandboxGVisor},
	} {
		t.Run(tc.config, func(t *testing.T) {
			r := sandboxRuntime(t, tc.sandbox, scheduling)
			l := launchOf(t, r, controllerSpec(t))
			s := r.sandboxManifest(l)
			controller := r.podTemplate(l)
			pods := []struct {
				kind     string
				template podTemplate
			}{
				{"controller", controller},
				{"issue", r.podTemplate(launchOf(t, r, issue))},
				{"cache", r.cacheManifest(cacheRepo).Spec.PodTemplate},
				{"probe", r.probeManifest(probeSandboxName, ImageProbe{Contract: 3, RoleReferences: testRoleReferences}, time.Now()).Spec.PodTemplate},
			}
			for _, pod := range pods {
				spec := pod.template.Spec
				var tolerations []string
				for _, toleration := range spec.Tolerations {
					tolerations = append(tolerations, toleration.Key+"="+toleration.Value+":"+string(toleration.Effect))
				}
				t.Logf("sandbox-pod config=%s pod=%s runtimeClassName=%s nodeSelector=%s tolerations=%s labels=%s launcher=%s",
					tc.config, pod.kind, runtimeClassText(spec.RuntimeClassName), sortedPairs(spec.NodeSelector), strings.Join(tolerations, ","),
					sortedPairs(pod.template.Metadata.Labels), sandboxFlags(spec.Containers[0].Command))
			}
			templates := s.Spec.VolumeClaimTemplates
			if len(templates) != 1 || templates[0].Spec.StorageClassName == nil {
				t.Fatalf("the controller's Sandbox owns the claim templates %+v, want one with a storage class", templates)
			}
			claimClass := *templates[0].Spec.StorageClassName
			var volumes []string
			for _, volume := range controller.Spec.Volumes {
				volumes = append(volumes, volume.Name)
			}
			t.Logf("controller-disk config=%s volumes=%s claimStorageClass=%s", tc.config, strings.Join(volumes, ","), claimClass)
			if claimClass != storageClass {
				t.Errorf("the controller's Sandbox claims its disk on %s, want runtime.kubernetes.storage_class, %s", claimClass, storageClass)
			}
			if carried, want := slices.Contains(volumes, workloadIdentityTokenVolume), tc.controller == SandboxMicroVM; carried != want {
				t.Errorf("the controller's pod carries the volume %s: %t, want %t", workloadIdentityTokenVolume, carried, want)
			}
			if tc.controller == SandboxMicroVM {
				pod := controller.Spec
				if pod.RuntimeClassName == nil || *pod.RuntimeClassName != "microvm" {
					t.Errorf("the controller's pod runs under the RuntimeClass %s, want microvm", runtimeClassText(pod.RuntimeClassName))
				}
				if got := controller.Metadata.Annotations[kataDefaultMemoryAnnotation]; got != "256" {
					t.Errorf("the controller's pod asks Kata for %s=%q, want 256", kataDefaultMemoryAnnotation, got)
				}
				selector := map[string]string{"kubernetes.io/arch": "amd64", computeClassKey: testComputeClass}
				if !maps.Equal(pod.NodeSelector, selector) {
					t.Errorf("the controller's pod selects %v, want exactly %v", pod.NodeSelector, selector)
				}
				if want := []corev1.Toleration{dedicated, computeClassToleration(testComputeClass)}; !reflect.DeepEqual(pod.Tolerations, want) {
					t.Errorf("the controller's pod tolerates %+v, want exactly %+v, Scale-Out's not among them", pod.Tolerations, want)
				}
				if got := controller.Metadata.Labels[labelSandbox]; got != string(SandboxMicroVM) {
					t.Errorf("the controller's pod template is labelled %s=%q, want microvm", labelSandbox, got)
				}
				if value, ok := s.Labels[labelSandbox]; ok {
					t.Errorf("the controller's Sandbox is labelled %s=%q, want no such label", labelSandbox, value)
				}
				for _, secret := range []string{secretName(l.name), roleSecretName(l.name, claim.RoleController)} {
					if value, ok := r.secretMeta(&s, l, secret).Labels[labelSandbox]; ok {
						t.Errorf("the controller's Secret %s is labelled %s=%q, want no such label", secret, labelSandbox, value)
					}
				}
				c := containerNamed(t, pod, runtime.ControllerPodContainer)
				if !slices.Contains(c.Command, "--microvm") {
					t.Errorf("the controller's launcher runs %q, want --microvm", c.Command)
				}
				for flag, value := range map[string]string{"--metadata-workload-pool": testWorkloadPool, "--metadata-identity-provider": testIdentityProvider} {
					if got, ok := flagValue(c.Command, flag); !ok || got != value {
						t.Errorf("the controller's launcher runs %q, want %s %s", c.Command, flag, value)
					}
				}
				const tokenDir = "/var/run/legion/workload-identity"
				tokenFile := tokenDir + "/" + launcher.WorkloadIdentityTokenFile
				if mount := mountHolding(c, tokenFile); mount == nil || mount.Name != workloadIdentityTokenVolume || !mount.ReadOnly || mount.MountPath != tokenDir {
					t.Errorf("the controller's token file %s is held by %+v, want the read-only mount of %s at %s", tokenFile, mount, workloadIdentityTokenVolume, tokenDir)
				}
				shape := controller.Metadata.Annotations[podShapeAnnotation]
				if shape == "" {
					t.Fatal("the controller's pod template records no shape, so no launch could tell it moved")
				}
				var record struct {
					Sandbox map[string]any `json:"sandbox"`
				}
				if err := json.Unmarshal([]byte(shape), &record); err != nil {
					t.Fatalf("the controller's recorded shape %s: %v", shape, err)
				}
				if class, ok := record.Sandbox["storage_class"]; ok {
					t.Errorf("the controller's recorded shape names the storage class %v, which its disk is not on", class)
				}
				want := map[string]any{
					"runtime_class": "microvm", "default_memory": float64(256), "compute_class": testComputeClass,
					"metadata": map[string]any{"workload_pool": testWorkloadPool, "identity_provider": testIdentityProvider},
				}
				if !reflect.DeepEqual(record.Sandbox, want) {
					t.Errorf("the controller's recorded sandbox is %v, want exactly %v", record.Sandbox, want)
				}
			} else if sent := encoded(r); !bytes.Equal(sent, plainSandbox) {
				t.Errorf("the controller's Sandbox is\n%s\nwant the one a project with no sandbox block renders, byte for byte\n%s", sent, plainSandbox)
			}
			for _, pod := range pods {
				if pod.kind != "cache" && pod.kind != "probe" {
					continue
				}
				spec := pod.template.Spec
				if spec.RuntimeClassName == nil || *spec.RuntimeClassName != gvisor {
					t.Errorf("the %s pod runs under the RuntimeClass %s, want %s", pod.kind, runtimeClassText(spec.RuntimeClassName), gvisor)
				}
				if want := map[string]string{computeClassKey: "Scale-Out", "kubernetes.io/arch": "amd64"}; !maps.Equal(spec.NodeSelector, want) {
					t.Errorf("the %s pod selects %v, want exactly the operator's %v", pod.kind, spec.NodeSelector, want)
				}
				if want := []corev1.Toleration{scaleOut, dedicated}; !reflect.DeepEqual(spec.Tolerations, want) {
					t.Errorf("the %s pod tolerates %+v, want exactly the operator's %+v", pod.kind, spec.Tolerations, want)
				}
				if value, ok := pod.template.Metadata.Labels[labelSandbox]; ok {
					t.Errorf("the %s pod is labelled %s=%q", pod.kind, labelSandbox, value)
				}
				if value, ok := pod.template.Metadata.Annotations[kataDefaultMemoryAnnotation]; ok {
					t.Errorf("the %s pod asks Kata for %s=%q", pod.kind, kataDefaultMemoryAnnotation, value)
				}
				for _, c := range slices.Concat(spec.InitContainers, spec.Containers) {
					if slices.Contains(c.Command, "--microvm") {
						t.Errorf("the %s pod's %s runs %q, with --microvm", pod.kind, c.Name, c.Command)
					}
				}
				checkNoMetadataEndpoint(t, spec)
			}
		})
	}
}

func runtimeClassText(name *string) string {
	if name == nil {
		return "none"
	}
	return *name
}

func sortedPairs(m map[string]string) string {
	pairs := make([]string, 0, len(m))
	for _, key := range sortedKeys(m) {
		pairs = append(pairs, key+"="+m[key])
	}
	return strings.Join(pairs, ",")
}

func sandboxFlags(command []string) string {
	var flags []string
	if slices.Contains(command, "--microvm") {
		flags = append(flags, "--microvm")
	}
	for _, flag := range metadataFlags {
		if value, ok := flagValue(command, flag); ok {
			flags = append(flags, flag+"="+value)
		}
	}
	if len(flags) == 0 {
		return "none"
	}
	return strings.Join(flags, ",")
}

// The token is readable by the pod's group (0440: the pod runs with an fsGroup). Its mount is under
// RolesDir, which every role's namespace covers, and in no role's own directory there, which
// role-init binds back, nor in the role homes.
func TestAMicroVMPodWithMetadataMountsAProjectedTokenNoRoleSees(t *testing.T) {
	t.Parallel()
	r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()})
	pod := podOf(t, r, rootSpec(t))
	var tokens []corev1.Volume
	for _, volume := range pod.Volumes {
		if volume.Name == workloadIdentityTokenVolume {
			tokens = append(tokens, volume)
		}
	}
	expiry := int64(3600)
	want := []corev1.Volume{{Name: "workload-identity-token", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: new(int32(0o440)),
		Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
			Audience: testWorkloadPool, ExpirationSeconds: &expiry, Path: "token",
		}}},
	}}}}
	if !reflect.DeepEqual(tokens, want) {
		t.Errorf("the pod's token volumes are %+v, want exactly %+v", tokens, want)
	}
	roles := containerNamed(t, pod, workerContainer)
	command := roles.Command
	rolesDir, _ := flagValue(command, "--roles-dir")
	tokenFile := filepath.Join(rolesDir, launcher.WorkloadIdentityDirName, launcher.WorkloadIdentityTokenFile)
	mount := mountHolding(roles, tokenFile)
	if mount == nil || mount.Name != workloadIdentityTokenVolume || !mount.ReadOnly || mount.MountPath != RolesDir+"/workload-identity" {
		t.Fatalf("the launcher's token file %s is held by %+v, want the read-only mount of %s at %s/workload-identity",
			tokenFile, mount, workloadIdentityTokenVolume, RolesDir)
	}
	if rest := strings.TrimPrefix(tokenFile, mount.MountPath+"/"); rest != want[0].Projected.Sources[0].ServiceAccountToken.Path {
		t.Errorf("the launcher reads %s in the mount, and the volume projects the token at %s", rest, want[0].Projected.Sources[0].ServiceAccountToken.Path)
	}
	if !strings.HasPrefix(mount.MountPath, RolesDir+"/") || strings.HasPrefix(mount.MountPath, RoleHomesDir+"/") {
		t.Errorf("the token is mounted at %s, want it under %s and outside %s", mount.MountPath, RolesDir, RoleHomesDir)
	}
	for _, role := range claim.Roles {
		if dir := roleDir(role); mount.MountPath == dir || strings.HasPrefix(mount.MountPath, dir+"/") {
			t.Errorf("the token is mounted at %s, in %s's own directory %s, which role-init binds back", mount.MountPath, role, dir)
		}
	}
	for _, c := range pod.InitContainers {
		if slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == workloadIdentityTokenVolume }) {
			t.Errorf("the init container %s mounts the token", c.Name)
		}
	}
	if !slices.Contains(command, "--microvm") {
		t.Errorf("the launcher runs %q, want --microvm", command)
	}
	for flag, value := range map[string]string{"--metadata-workload-pool": testWorkloadPool, "--metadata-identity-provider": testIdentityProvider} {
		if got, ok := flagValue(command, flag); !ok || got != value {
			t.Errorf("the launcher runs %q, want %s %s", command, flag, value)
		}
	}
}

func TestAMicroVMPodWithoutMetadataMountsNoToken(t *testing.T) {
	t.Parallel()
	block := testMicroVM()
	block.Metadata = nil
	r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: block})
	pod := podOf(t, r, rootSpec(t))
	if command := containerNamed(t, pod, workerContainer).Command; !slices.Contains(command, "--microvm") {
		t.Errorf("the microVM pod's launcher runs %q, want --microvm", command)
	}
	checkNoMetadataEndpoint(t, pod)
	for name, block := range map[string]SandboxConfig{
		"beside a canary whose block names the endpoint": {CanaryIssues: []string{"LEGION-209"}, MicroVM: testMicroVM()},
		"in a project that names no sandbox":             {},
	} {
		t.Run(name, func(t *testing.T) {
			r := sandboxRuntime(t, block)
			pod := podOf(t, r, rootSpec(t))
			if command := containerNamed(t, pod, workerContainer).Command; slices.Contains(command, "--microvm") {
				t.Errorf("the gVisor pod's launcher runs %q, with --microvm", command)
			}
			checkNoMetadataEndpoint(t, pod)
		})
	}
}

// kubeExpand is the kubelet's expansion of a container's command, args, and env values.
func kubeExpand(input string, env map[string]string) string {
	var out strings.Builder
	for i := 0; i < len(input); i++ {
		if input[i] != '$' || i+1 == len(input) {
			out.WriteByte(input[i])
			continue
		}
		switch next := input[i+1]; {
		case next == '$':
			out.WriteByte('$')
			i++
		case next == '(' && strings.Contains(input[i+2:], ")"):
			name, _, _ := strings.Cut(input[i+2:], ")")
			if value, ok := env[name]; ok {
				out.WriteString(value)
			} else {
				out.WriteString("$(" + name + ")")
			}
			i += len(name) + 2
		default:
			out.WriteByte('$')
		}
	}
	return out.String()
}

// The worker's argv, plain environment and system prompt file travel in the launcher's start
// command, which no kubelet expands, so `$(NAME)` and `$$` mean what they say in a pod as in a
// pane. The `roles` container's own command and env, which the kubelet does expand, still survive
// it.
func TestTextSurvivesTheKubeletsExpansion(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	literal := "Run `echo $(HOME)` and `kill $$`; your issue is not $(LEGION_ISSUE), and $LEGION_WORKSPACE is yours. $"
	spec := workerSpec(t)
	if err := os.WriteFile(spec.Prompt.DeploymentInstructionsPath, []byte(literal+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec.Env["LEGION_E2E_NOTE"] = literal
	l, err := r.prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	start := launcherCommand(l, r)
	argv := l.agentArgv(r.agent)
	if got := start.Argv[len(start.Argv)-len(argv):]; !slices.Equal(got, argv) {
		t.Errorf("the agent's argv reaches the launcher as %q, want %q", got, argv)
	}
	env := map[string]string{}
	for _, entry := range start.Env {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	for name, want := range map[string]string{
		"LEGION_E2E_NOTE": literal,
		"PI_SHELL_PREFIX": shellprefix.For(filepath.Dir(r.tools.Legion)),
	} {
		if got := env[name]; got != want {
			t.Errorf("%s reaches the agent as %q, want %q", name, got, want)
		}
	}
	role := containerNamed(t, r.podTemplate(l).Spec, l.kind.container())
	for _, arg := range role.Command {
		if expanded := kubeExpand(arg, envOf(role)); strings.ReplaceAll(arg, "$$", "$") != expanded {
			t.Errorf("the launcher's argument %q reaches it as %q", arg, expanded)
		}
	}
	if _, prompt := systemPromptOf(t, spec.Role, start); !strings.Contains(prompt, literal) {
		t.Fatalf("the system prompt file does not carry the instructions as written: %q", prompt)
	}
}

// A session id is the only word of a Claude launch's agent command that is not fixed.
var claudeSessionForm = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Claude Code is the one this generation's start script installed under the agent's state home: the
// image carries none, only the pin it is installed from. The system prompt file's text is the Oh My
// Pi launch's, since a pod cannot read the daemon's prompt files whichever harness it runs. The
// binary's path is the generation's own, so a later generation names its own install, never the
// one its start script has just removed.
func TestAClaudePodsAgentCommandIsClaudeCodeUnderTheBridge(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"current", "legacy"} {
		t.Run(layout, func(t *testing.T) {
			recorder := newClaudeLayoutRecorder(t, layout == "legacy")
			opts := goldenOptions()
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			spec := workerSpec(t)
			omp := launchOf(t, r, spec)
			spec.Backend = runtime.BackendClaude
			l := launchOf(t, r, spec)
			argv := recorder.agentArgv(t, l, r.agent)
			_, ompPrompt := systemPromptOf(t, spec.Role, launcherCommand(omp, r))
			if _, claudePrompt := systemPromptOf(t, spec.Role, launcherCommand(l, r)); claudePrompt != ompPrompt {
				t.Fatalf("the Claude launch's system prompt is %q, want the Oh My Pi launch's %q", claudePrompt, ompPrompt)
			}
			session := ""
			if at := slices.Index(argv, "--session-id"); at < 0 || at+1 == len(argv) {
				t.Fatalf("the agent command %q names no --session-id", argv)
			} else if session = argv[at+1]; !claudeSessionForm.MatchString(session) {
				t.Errorf("the session is %q, want a version 4 uuid", session)
			}
			claude := func(generation uint64) string {
				return "/legion/scratch/state/" + string(spec.Role) + "/legion-claude-code/g" + strconv.FormatUint(generation, 10) +
					"/node_modules/@anthropic-ai/claude-code-linux-x64/claude"
			}
			want := []string{
				recorder.path, "claude-bridge", "--", claude(spec.Generation),
				"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
				"--replay-user-messages",
				"--thinking-display", "summarized",
				"--permission-mode", "bypassPermissions",
				"--strict-mcp-config", "--mcp-config", generationDir(spec.Generation) + "/claude-mcp.json",
				"--plugin-dir", recorder.root,
			}
			if layout == "legacy" {
				want = append(want, "--plugin-dir", filepath.Join(recorder.root, "legion"))
			} else {
				for _, plugin := range []string{"legion", "superpowers", "compound-engineering"} {
					want = append(want, "--plugin-dir", filepath.Join(recorder.root, "legion", "roles", string(spec.Role), plugin))
				}
			}
			want = append(want, "--session-id", session,
				"--append-system-prompt-file", generationDir(spec.Generation)+"/system-prompt.md")
			if !slices.Equal(argv, want) {
				t.Errorf("the Claude pod's agent command is %q, want %q", argv, want)
			}
			later := spec
			later.Generation, later.BootToken = spec.Generation+1, "boot-later"
			if got := recorder.agentArgv(t, launchOf(t, r, later), r.agent); !slices.Contains(got, claude(later.Generation)) || slices.Contains(got, claude(spec.Generation)) {
				t.Errorf("generation %d's agent command is %q, want it to name %s and not generation %d's install", later.Generation, got, claude(later.Generation), spec.Generation)
			}
			// Options.Agent is the Oh My Pi override and nothing else: a Claude role's command is the
			// runtime's.
			opts.Agent = []string{"/opt/omp/bin/omp", "--operator"}
			overriding, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			overridden := recorder.agentArgv(t, launchOf(t, overriding, spec), overriding.agent)
			if slices.Contains(overridden, "--operator") {
				t.Errorf("with Options.Agent set the Claude pod's command is %q, want the generation's Claude Code alone", overridden)
			}
		})
	}
}

// The config directory is the slot's own under its state home, so it is no other agent's. Nothing
// in the pod turns Claude Code's background tasks off: a task that finishes wakes a turn of Claude
// Code's own, which the bridge reports to the daemon as a turn, so the name is not the runtime's
// and an operator's pod may carry it.
func TestOnlyAClaudeWorkerIsToldClaudeCodesOwnVariables(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := claudeWorkerSpec(t)
	claude := envOf(workerOf(t, r, spec))
	for name, expect := range map[string]struct {
		want  string
		owned bool
	}{
		"CLAUDE_CONFIG_DIR":                    {want: scratchRoot + "/state/" + string(spec.Role) + "/claude", owned: true},
		"CLAUDE_CODE_DISABLE_CRON":             {want: "1", owned: true},
		"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS": {want: "", owned: false},
	} {
		if claude[name] != expect.want {
			t.Errorf("a Claude worker is told %s=%q, want %q", name, claude[name], expect.want)
		}
		if omp := envOf(workerOf(t, r, workerSpec(t))); omp[name] != "" {
			t.Errorf("an Oh My Pi worker is told %s=%q, want nothing", name, omp[name])
		}
		if owned := runtimeOwned[name]; owned != expect.owned {
			t.Errorf("runtimeOwned[%s] = %t, want %t: the runtime owns the names it sets and no other", name, owned, expect.owned)
		}
	}
}

// Claude Code resumes by id alone. The recorded path still reaches the role launcher, which looks
// it up in the session table and restores it from its row before the child starts.
func TestAResumingClaudePodContinuesItsTranscriptByItsID(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := claudeResumeSpec(t)
	l := launchOf(t, r, spec)
	for _, layout := range []string{"current", "legacy"} {
		t.Run(layout, func(t *testing.T) {
			recorder := newClaudeLayoutRecorder(t, layout == "legacy")
			argv := recorder.agentArgv(t, l, r.agent)
			want := []string{"--resume", claudeTranscriptID, "--append-system-prompt-file", systemPromptPath(spec.Generation)}
			if got := argv[max(len(argv)-4, 0):]; !slices.Equal(got, want) {
				t.Errorf("the resuming Claude command ends %q, want %q", got, want)
			}
			if slices.Contains(argv, "--session-id") {
				t.Errorf("the resuming Claude command %q names --session-id, want the recorded session continued", argv)
			}
			for _, arg := range argv {
				if strings.Contains(arg, spec.ResumeSessionFile) {
					t.Errorf("the resuming Claude command carries the recorded path in %q, want its session id alone", arg)
				}
			}
		})
	}
	if start := launcherCommand(l, r); start.ResumeFile != spec.ResumeSessionFile {
		t.Errorf("the start command resumes %q, want the recorded transcript %s", start.ResumeFile, spec.ResumeSessionFile)
	}
	stale := claudeWorkerSpec(t)
	stale.Generation, stale.BootToken, stale.ResumeSessionFile = 2, "boot-g2", resumeSession
	if _, err := r.prepare(stale); err == nil || !strings.Contains(err.Error(), "the role's backend changed since it was recorded") {
		t.Errorf("prepare of a Claude claim recording the Oh My Pi session %s = %v, want a refusal naming the backend change", resumeSession, err)
	}
}

func TestARecordedSessionIsHeldToItsHarnesssRule(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	resuming := func(file string) (launch, error) {
		spec := claudeResumeSpec(t)
		spec.ResumeSessionFile = file
		return r.prepare(spec)
	}
	transcript := claudeTranscript(claim.RoleTester)
	l, err := resuming(transcript)
	if err != nil || l.claude.session != claudeTranscriptID || !l.claude.resume {
		t.Fatalf("prepare resuming %s = %q (resume %v), %v; want the transcript's session id %s",
			transcript, l.claude.session, l.claude.resume, err, claudeTranscriptID)
	}
	for name, file := range map[string]string{
		"a transcript of another role's directory": claudeTranscript(claim.RolePlanner),
		"an Oh My Pi session file":                 resumeSession,
	} {
		if _, err := resuming(file); err == nil || !strings.Contains(err.Error(), file) ||
			!strings.Contains(err.Error(), "the role's backend changed since it was recorded") {
			t.Errorf("prepare of a Claude claim resuming %s (%s) = %v, want a refusal naming it and the backend change", name, file, err)
		}
	}
	named := claudeConfigDir(claim.Agent(claim.RoleTester)) + "/projects/--cwd--/2026-09-23T12-00-00-000Z_0198.jsonl"
	if _, err := resuming(named); err == nil ||
		!strings.Contains(err.Error(), "not named for a Claude Code session id") {
		t.Errorf("prepare of a Claude claim resuming %s = %v, want it refused as no session id", named, err)
	}
}

// Every Oh My Pi launch of a role whose settings name no model runs the model the pod's overlay
// puts on the `default` role, @default in Oh My Pi's own name, resuming or not: without the flag a
// resumed session runs the session file's recorded model. Every role's resume carries
// --resume-in-cwd after the session it names, a worker's and a reviewer's alike, and a fresh
// launch carries none.
func TestAgentArgvCarriesTheConfiguredModel(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	fresh := launchOf(t, r, workerSpec(t))
	resuming := workerSpec(t)
	resuming.Generation, resuming.BootToken, resuming.ResumeSessionFile = 2, "boot-g2", resumeSession
	resumed := launchOf(t, r, resuming)
	modelled := workerSpec(t)
	modelled.Model = "checker-model"
	named := launchOf(t, r, modelled)
	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	reviewerFresh := launchOf(t, r, reviewer)
	reviewer.Generation, reviewer.BootToken, reviewer.ResumeSessionFile = 2, "boot-reviewer-g2", resumeSession
	reviewerResumed := launchOf(t, r, reviewer)
	for _, tc := range []struct {
		name string
		l    launch
		want []string
	}{
		{"a launch that starts a session", fresh, append(slices.Clone(r.agent),
			"--extension", envoyPlugin, "--extension", legionPlugin, "--model", "@default",
			"--mode", "rpc", "--append-system-prompt", systemPromptPath(fresh.spec.Generation))},
		{"a launch that resumes one", resumed, append(slices.Clone(r.agent),
			"--extension", envoyPlugin, "--extension", legionPlugin, "--model", "@default",
			"--resume="+resumeSession, "--resume-in-cwd", "--mode", "rpc", "--append-system-prompt", systemPromptPath(resumed.spec.Generation))},
		{"a fresh reviewer", reviewerFresh, append(slices.Clone(r.agent),
			"--extension", envoyPlugin, "--extension", legionPlugin, "--model", "@default",
			"--mode", "rpc", "--append-system-prompt", systemPromptPath(reviewerFresh.spec.Generation))},
		{"a reviewer that resumes", reviewerResumed, append(slices.Clone(r.agent),
			"--extension", envoyPlugin, "--extension", legionPlugin, "--model", "@default",
			"--resume="+resumeSession, "--resume-in-cwd", "--mode", "rpc", "--append-system-prompt", systemPromptPath(reviewerResumed.spec.Generation))},
		{"a launch whose spec names its role's model", named, append(slices.Clone(r.agent),
			"--extension", envoyPlugin, "--extension", legionPlugin, "--model", "checker-model",
			"--mode", "rpc", "--append-system-prompt", systemPromptPath(named.spec.Generation))},
	} {
		if got := tc.l.agentArgv(r.agent); !slices.Equal(got, tc.want) {
			t.Errorf("%s runs %q, want %q", tc.name, got, tc.want)
		}
	}
	modelledClaude := claudeWorkerSpec(t)
	modelledClaude.Model = "checker-model"
	if claude := launchOf(t, r, modelledClaude).agentArgv(r.agent); !slices.Contains(claude, "--model") ||
		claude[slices.Index(claude, "--model")+1] != "checker-model" {
		t.Errorf("the Claude pod's command for a spec naming its role's model = %q, want it to hold --model checker-model", claude)
	}
	if claude := launchOf(t, r, claudeWorkerSpec(t)).agentArgv(r.agent); slices.Contains(claude, "--model") {
		t.Errorf("the Claude pod's command %q names a model, want claudelaunch's own command", claude)
	}
}

// OMP_SESSION_EXCLUSIVE=1 holds Oh My Pi to the resumed session: a resume of a session another live
// process still holds exits rather than moving the role onto a session id the daemon never
// recorded. No container of the pod carries it, so a resume changes nothing of the pod it
// relaunches in.
func TestOnlyAResumedOhMyPiLaunchIsHeldToItsSession(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	resumed := workerSpec(t)
	resumed.Generation, resumed.BootToken, resumed.ResumeSessionFile = 2, "boot-g2", resumeSession
	controllerResumed := controllerSpec(t)
	controllerResumed.Generation, controllerResumed.BootToken, controllerResumed.ResumeSessionFile = 2, "boot-g2", controllerSession
	for name, tc := range map[string]struct {
		spec runtime.SpawnSpec
		want []string
	}{
		"a resumed Oh My Pi worker":    {resumed, []string{"1"}},
		"the resumed controller":       {controllerResumed, []string{"1"}},
		"a fresh Oh My Pi worker":      {workerSpec(t), nil},
		"the fresh controller":         {controllerSpec(t), nil},
		"a resumed Claude Code worker": {claudeResumeSpec(t), nil},
	} {
		l := launchOf(t, r, tc.spec)
		var values []string
		for _, entry := range launcherCommand(l, r).Env {
			if variable, value, _ := strings.Cut(entry, "="); variable == "OMP_SESSION_EXCLUSIVE" {
				values = append(values, value)
			}
		}
		if !slices.Equal(values, tc.want) {
			t.Errorf("%s's start command sets OMP_SESSION_EXCLUSIVE to %q, want %q", name, values, tc.want)
		}
		pod := r.podTemplate(l).Spec
		for _, c := range slices.Concat(pod.InitContainers, pod.Containers) {
			for _, v := range c.Env {
				if v.Name == "OMP_SESSION_EXCLUSIVE" {
					t.Errorf("%s's pod container %s carries OMP_SESSION_EXCLUSIVE=%q, want it in the start command alone", name, c.Name, v.Value)
				}
			}
		}
	}
}

// airlockTold reports whether start tells its role the airlock's mirror, failing the test where it
// names any other directory than the role's own state volume's.
func airlockTold(t *testing.T, start shimwire.LauncherStart) bool {
	t.Helper()
	value, told := startEnv(start)[ghairlock.DirVar]
	if told && value != StateDir+"/gh-airlock" {
		t.Errorf("the start tells %s=%q, want %s/gh-airlock, the role's own state volume", ghairlock.DirVar, value, StateDir)
	}
	return told
}

// A launch is told the airlock's mirror (ghairlock.DirVar) in its role's own state volume only where
// the role holds the broker's enrollment and the switch maps the App its credential is minted as:
// an implementer under the implement profile and a review role under the review profile, in a pod
// the launch builds and in one it keeps. A launch of an App the switch does not map, every launch
// with the switch off, the controller, and a launch into a kept pod built without the enrollment
// are told nothing of it, so their relay goes direct at once.
func TestAnAirlockLaunchIsToldItsMirror(t *testing.T) {
	t.Parallel()
	serving := servingWith(ghrepo.Renames{}, recordedSmoke)
	implement, review := &GitHubAirlock{Implement: "GITHUB_WRITE"}, &GitHubAirlock{Review: "GITHUB_REVIEW"}
	for _, tc := range []struct {
		name    string
		airlock *GitHubAirlock
		spec    func(*testing.T) runtime.SpawnSpec
		token   claim.Token
		told    bool
	}{
		{"an implementer under the implement profile", implement, childSpec, childToken, true},
		{"an implementer under the review profile alone", review, childSpec, childToken, false},
		{"an implementer with the switch off", nil, childSpec, childToken, false},
		{"a tester under the review profile", review, workerSpec, workerToken, true},
		{"a tester under the implement profile alone", implement, workerSpec, workerToken, false},
		{"the controller under the review profile", review, controllerSpec, controllerToken, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(serving), withOptions(airlockSwitch(tc.airlock)))
			g.spawn(tc.spec(t))
			if told := airlockTold(t, lastStart(t, g, tc.token)); told != tc.told {
				t.Errorf("the start tells the mirror: %t, want %t", told, tc.told)
			}
		})
	}
	reviewed := func(o *Options) {
		serving(o)
		airlockSwitch(review)(o)
	}
	t.Run("a tester in a kept pod under the review profile", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withOptions(reviewed))
		loc := g.spawn(workerSpec(t))
		r2 := restartedOver(t, g, loc, reviewed)
		if next := resumeTester(t, g, r2, loc); next.Sandbox.PodUID != loc.Sandbox.PodUID {
			t.Fatalf("Resume replaced the pod; this case is about the pod a launch keeps")
		}
		if !airlockTold(t, startSent(t, g, 2)) {
			t.Error("the kept pod's start tells no mirror, want the review profile's role told it")
		}
	})
	t.Run("a tester in a kept pod built without the enrollment", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withOptions(serving))
		loc := g.spawn(workerSpec(t))
		r2 := restartedOver(t, g, loc, reviewed)
		if next := resumeTester(t, g, r2, loc); next.Sandbox.PodUID != loc.Sandbox.PodUID {
			t.Fatalf("Resume replaced the pod; this case is about the pod a launch keeps")
		}
		start := startSent(t, g, 2)
		if agentSecretsFlags(start, r2) {
			t.Fatal("the start carries the agent-secrets flags, so the kept pod does carry the enrollment and the case proves nothing")
		}
		if airlockTold(t, start) {
			t.Error("the start tells the mirror to a role that holds no enrollment, want nothing")
		}
	})
}
