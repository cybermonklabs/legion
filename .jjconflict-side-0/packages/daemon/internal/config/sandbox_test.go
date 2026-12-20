package config

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// The cluster's names as the sandbox tests write them, each a placeholder.
const (
	testWorkloadPool     = "example-project.svc.id.goog"
	testIdentityProvider = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"
)

// metadataLines is a `metadata` block under `runtime.kubernetes.sandbox.microvm`, at that block's
// indent, with the two members given; an empty one is left out.
func metadataLines(pool, provider string) string {
	lines := "        metadata:\n"
	if pool != "" {
		lines += "          workload_pool: " + pool + "\n"
	}
	if provider != "" {
		lines += "          identity_provider: " + provider + "\n"
	}
	return lines
}

// poolAudienceLines is a `runtime.kubernetes.agent_secrets` block whose member (audience or
// exchange_audience) is the Workload Identity pool the metadata tests name.
func poolAudienceLines(member string) string {
	return "    agent_secrets:\n      url: https://secrets.internal.example\n" + agentSecretsTokenFile + "      " + member + ": " + testWorkloadPool + "\n"
}

// computeClassRequired is the refusal of a sandbox that runs an issue pod in a microVM and names no
// ComputeClass for it.
const computeClassRequired = "runtime.kubernetes.sandbox.microvm.compute_class is required while runtime.kubernetes.sandbox.type is microvm" +
	" or runtime.kubernetes.sandbox.canary_issues names an issue: the ComputeClass whose nodes run the microVM pods"

// runtimeClassNameRefusal is the refusal of a microvm block whose runtime_class is no RuntimeClass's
// name, named by its key alone, since neither value the rows give has a key's shape (keyShape).
const runtimeClassNameRefusal = "runtime.kubernetes.sandbox.microvm.runtime_class is no RuntimeClass's name: a RuntimeClass is named with lowercase letters," +
	" digits, '-' and '.', starting and ending with a letter or digit, in at most 253 characters"

// Each shape of `runtime.kubernetes.sandbox` the loader refuses, read the way
// `legion config check` reads a whole file (LoadForValidation, cmd/legion's checkConfig), so each
// refusal is what the operator reads there. Every message names the whole dotted key at fault, and
// a value it refuses only where the value has a key's shape, which no canary entry and no metadata
// member here has: a canary entry is named by its number, a metadata member by its key. The
// Workload Identity pool a broker audience repeats is named only where it has an audience's shape
// (audienceShape), as testWorkloadPool has.
// The rules that read scheduling, pod and the broker's block too fire only while an issue pod runs
// in a microVM.
func TestTheSandboxBlockRefusesEachShapeNamingItsKey(t *testing.T) {
	const microVM = "    sandbox:\n      type: microvm\n      microvm:\n        compute_class: example-microvm\n"
	const canary = "    sandbox:\n      canary_issues: [LEGSMOKE-7]\n      microvm:\n        compute_class: example-microvm\n"
	inert := func(pool, provider string) string {
		return "    sandbox:\n      microvm:\n" + metadataLines(pool, provider)
	}
	const poolRefusal = "runtime.kubernetes.sandbox.microvm.metadata.workload_pool must be the cluster's Workload Identity pool, <PROJECT_ID>.svc.id.goog"
	const providerRefusal = "runtime.kubernetes.sandbox.microvm.metadata.identity_provider must be the cluster's identity provider," +
		" https://container.googleapis.com/v1/projects/<PROJECT_ID>/locations/<LOCATION>/clusters/<CLUSTER>"
	// audienceRefusal is the refusal of a broker audience that is the Workload Identity pool,
	// testWorkloadPool, which it names as written since the pool has an audience's shape
	// (audienceShape); TestATokenWhereAWordANameOrAPathGoesIsNeverPrinted tries a pool that has
	// none, whose refusal says "(the two are one value)" in place of the pool.
	audienceRefusal := func(member string) string {
		return "runtime.kubernetes.agent_secrets." + member + " must differ from runtime.kubernetes.sandbox.microvm.metadata.workload_pool (both " + testWorkloadPool + ")" +
			" while an issue pod runs in a microVM: the cluster projects one volume per audience, so the two tokens would be one"
	}
	for _, tc := range []struct {
		name, block, key, want string
	}{
		{
			name: "a type that is neither word", block: "    sandbox: {type: firecracker}\n",
			key: "runtime.kubernetes.sandbox.type", want: "runtime.kubernetes.sandbox.type must be 'gvisor' or 'microvm'",
		},
		{
			name: "an empty type", block: "    sandbox: {type: \"\"}\n",
			key: "runtime.kubernetes.sandbox.type", want: "runtime.kubernetes.sandbox.type must be 'gvisor' or 'microvm'",
		},
		{
			name: "the block a word", block: "    sandbox: microvm\n",
			key: "runtime.kubernetes.sandbox", want: "runtime.kubernetes.sandbox must be a mapping",
		},
		{
			name: "an unknown key in the block", block: "    sandbox: {runtime_class: microvm}\n",
			key: "runtime.kubernetes.sandbox.runtime_class", want: "unknown key runtime.kubernetes.sandbox.runtime_class",
		},
		{
			name: "an unknown key in microvm", block: "    sandbox: {microvm: {node_pool: example-pool}}\n",
			key: "runtime.kubernetes.sandbox.microvm.node_pool", want: "unknown key runtime.kubernetes.sandbox.microvm.node_pool",
		},
		{
			name: "an unknown key in metadata", block: inert(testWorkloadPool, testIdentityProvider) + "          audience: example-audience\n",
			key: "runtime.kubernetes.sandbox.microvm.metadata.audience", want: "unknown key runtime.kubernetes.sandbox.microvm.metadata.audience",
		},
		{
			name: "a canary entry that is no issue key", block: "    sandbox: {canary_issues: [legsmoke-7], microvm: {compute_class: example-microvm}}\n",
			key: "runtime.kubernetes.sandbox.canary_issues", want: `runtime.kubernetes.sandbox.canary_issues entry 1 is not an issue key, such as LEGION-208`,
		},
		{
			name: "a canary entry that is a project", block: "    sandbox: {canary_issues: [LEGSMOKE-7, LEGSMOKE], microvm: {compute_class: example-microvm}}\n",
			key: "runtime.kubernetes.sandbox.canary_issues", want: `runtime.kubernetes.sandbox.canary_issues entry 2 is not an issue key, such as LEGION-208`,
		},
		{
			name: "a canary entry named twice", block: "    sandbox: {canary_issues: [LEGSMOKE-7, LEGSMOKE-8, LEGSMOKE-7], microvm: {compute_class: example-microvm}}\n",
			key: "runtime.kubernetes.sandbox.canary_issues", want: "runtime.kubernetes.sandbox.canary_issues names LEGSMOKE-7 twice",
		},
		{
			name: "canary_issues a word", block: "    sandbox: {canary_issues: LEGSMOKE-7}\n",
			key: "runtime.kubernetes.sandbox.canary_issues", want: "runtime.kubernetes.sandbox.canary_issues must be an array of non-empty strings",
		},
		{
			name: "a microVM project with no microvm block", block: "    sandbox: {type: microvm}\n",
			key: "runtime.kubernetes.sandbox.microvm.compute_class", want: computeClassRequired,
		},
		{
			name: "a microVM project whose block names no compute class", block: "    sandbox: {type: microvm, microvm: {storage_class: example-microvm-disk}}\n",
			key: "runtime.kubernetes.sandbox.microvm.compute_class", want: computeClassRequired,
		},
		{
			name: "a canary list with no compute class", block: "    sandbox: {canary_issues: [LEGSMOKE-7]}\n",
			key: "runtime.kubernetes.sandbox.microvm.compute_class", want: computeClassRequired,
		},
		{
			name: "a blank compute class", block: "    sandbox: {type: microvm, microvm: {compute_class: \" \"}}\n",
			key: "runtime.kubernetes.sandbox.microvm.compute_class", want: "runtime.kubernetes.sandbox.microvm.compute_class must not be empty",
		},
		{
			name: "an empty metadata block", block: "    sandbox:\n      microvm:\n        metadata: {}\n",
			key:  "runtime.kubernetes.sandbox.microvm.metadata.workload_pool",
			want: "runtime.kubernetes.sandbox.microvm.metadata.workload_pool is required: the cluster's Workload Identity pool, <PROJECT_ID>.svc.id.goog",
		},
		{
			name: "a blank runtime class", block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, runtime_class: \" \"}}\n",
			key: "runtime.kubernetes.sandbox.microvm.runtime_class", want: "runtime.kubernetes.sandbox.microvm.runtime_class must not be empty",
		},
		{
			name: "an empty runtime class", block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, runtime_class: \"\"}}\n",
			key: "runtime.kubernetes.sandbox.microvm.runtime_class", want: "runtime.kubernetes.sandbox.microvm.runtime_class must not be empty",
		},
		{
			name: "a runtime class that is no string", block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, runtime_class: [legion-microvm-roomy]}}\n",
			key: "runtime.kubernetes.sandbox.microvm.runtime_class", want: "runtime.kubernetes.sandbox.microvm.runtime_class must be a string",
		},
		// The API server names a RuntimeClass by a DNS-1123 subdomain and refuses a pod whose
		// runtimeClassName is any other, so such a value would show only when the first microVM
		// pod was refused, far from the key that wrote it, as serviceAccountName says of a
		// ServiceAccount's name.
		{
			name: "a runtime class that is no RuntimeClass's name", block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, runtime_class: Legion_MicroVM}}\n",
			key: "runtime.kubernetes.sandbox.microvm.runtime_class", want: runtimeClassNameRefusal,
		},
		{
			name: "a runtime class written with spaces around it", block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, runtime_class: \" microvm \"}}\n",
			key: "runtime.kubernetes.sandbox.microvm.runtime_class", want: runtimeClassNameRefusal,
		},
		{
			name: "a default memory of zero", block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, default_memory: 0}}\n",
			key: "runtime.kubernetes.sandbox.microvm.default_memory", want: "runtime.kubernetes.sandbox.microvm.default_memory must be a positive integer",
		},
		{
			name: "a negative default memory", block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, default_memory: -1}}\n",
			key: "runtime.kubernetes.sandbox.microvm.default_memory", want: "runtime.kubernetes.sandbox.microvm.default_memory must be a positive integer",
		},
		{
			name: "a default memory written as a quantity", block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, default_memory: 256Mi}}\n",
			key: "runtime.kubernetes.sandbox.microvm.default_memory", want: "runtime.kubernetes.sandbox.microvm.default_memory must be an integer",
		},
		{
			name: "a default memory that is no whole number", block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, default_memory: 256.5}}\n",
			key: "runtime.kubernetes.sandbox.microvm.default_memory", want: "runtime.kubernetes.sandbox.microvm.default_memory must be an integer",
		},
		{
			name: "a default memory quoted", block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, default_memory: \"256\"}}\n",
			key: "runtime.kubernetes.sandbox.microvm.default_memory", want: "runtime.kubernetes.sandbox.microvm.default_memory must be an integer",
		},
		{
			name: "metadata with no workload pool", block: inert("", testIdentityProvider),
			key:  "runtime.kubernetes.sandbox.microvm.metadata.workload_pool",
			want: "runtime.kubernetes.sandbox.microvm.metadata.workload_pool is required: the cluster's Workload Identity pool, <PROJECT_ID>.svc.id.goog",
		},
		{
			name: "metadata with no identity provider", block: inert(testWorkloadPool, ""),
			key: "runtime.kubernetes.sandbox.microvm.metadata.identity_provider",
			want: "runtime.kubernetes.sandbox.microvm.metadata.identity_provider is required: the cluster's identity provider," +
				" https://container.googleapis.com/v1/projects/<PROJECT_ID>/locations/<LOCATION>/clusters/<CLUSTER>",
		},
		{
			name: "a workload pool that is a service account", block: inert("legion@example-project.iam.gserviceaccount.com", testIdentityProvider),
			key: "runtime.kubernetes.sandbox.microvm.metadata.workload_pool", want: poolRefusal,
		},
		{
			name: "a workload pool with no project", block: inert(".svc.id.goog", testIdentityProvider),
			key: "runtime.kubernetes.sandbox.microvm.metadata.workload_pool", want: poolRefusal,
		},
		{
			name: "a workload pool that is a project alone", block: inert("example-project", testIdentityProvider),
			key: "runtime.kubernetes.sandbox.microvm.metadata.workload_pool", want: poolRefusal,
		},
		{
			name: "an identity provider on another host", block: inert(testWorkloadPool, "https://iam.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"),
			key:  "runtime.kubernetes.sandbox.microvm.metadata.identity_provider",
			want: providerRefusal,
		},
		{
			name: "an identity provider over http", block: inert(testWorkloadPool, "http://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"),
			key:  "runtime.kubernetes.sandbox.microvm.metadata.identity_provider",
			want: providerRefusal,
		},
		{
			name: "an identity provider with an empty location", block: inert(testWorkloadPool, "https://container.googleapis.com/v1/projects/example-project/locations//clusters/example-cluster"),
			key:  "runtime.kubernetes.sandbox.microvm.metadata.identity_provider",
			want: providerRefusal,
		},
		{
			name: "an identity provider with a segment past the cluster", block: inert(testWorkloadPool, testIdentityProvider+"/nodePools/default"),
			key: "runtime.kubernetes.sandbox.microvm.metadata.identity_provider", want: providerRefusal,
		},
		{
			name: "an identity provider with no cluster", block: inert(testWorkloadPool, "https://container.googleapis.com/v1/projects/example-project/locations/us-central1"),
			key:  "runtime.kubernetes.sandbox.microvm.metadata.identity_provider",
			want: providerRefusal,
		},
		{
			name:  "the operator's node selector on sandbox.gke.io/runtime with a microVM project",
			block: "    scheduling: {node_selector: {sandbox.gke.io/runtime: gvisor}}\n" + microVM,
			key:   "runtime.kubernetes.scheduling.node_selector",
			want:  "runtime.kubernetes.scheduling.node_selector must not set sandbox.gke.io/runtime while an issue pod runs in a microVM (runtime.kubernetes.sandbox): the RuntimeClass places the pod",
		},
		{
			name: "the operator's toleration of sandbox.gke.io/runtime with a canary list",
			block: "    scheduling:\n      tolerations:\n        - {key: dedicated, operator: Equal, value: legion, effect: NoSchedule}\n" +
				"        - {key: sandbox.gke.io/runtime, operator: Exists, effect: NoSchedule}\n" + canary,
			key:  "runtime.kubernetes.scheduling.tolerations[1].key",
			want: "runtime.kubernetes.scheduling.tolerations[1].key must not be sandbox.gke.io/runtime while an issue pod runs in a microVM (runtime.kubernetes.sandbox): the RuntimeClass places the pod",
		},
		{
			name:  "GCE_METADATA_HOST in pod.env with the endpoint on a microVM project",
			block: "    pod: {env: {GCE_METADATA_HOST: metadata.internal.example}}\n" + microVM + metadataLines(testWorkloadPool, testIdentityProvider),
			key:   "runtime.kubernetes.pod.env",
			want: "runtime.kubernetes.pod.env must not set GCE_METADATA_HOST while runtime.kubernetes.sandbox.microvm.metadata is set and an issue pod runs in a microVM:" +
				" that pod's launcher sets it to the metadata endpoint it serves",
		},
		{
			name:  "GCE_METADATA_IP in pod.env with the endpoint on for a canary",
			block: "    pod: {env: {GCE_METADATA_IP: 192.0.2.10}}\n" + canary + metadataLines(testWorkloadPool, testIdentityProvider),
			key:   "runtime.kubernetes.pod.env",
			want: "runtime.kubernetes.pod.env must not set GCE_METADATA_IP while runtime.kubernetes.sandbox.microvm.metadata is set and an issue pod runs in a microVM:" +
				" that pod's launcher sets it to the metadata endpoint it serves",
		},
		{
			name:  "the broker's audience the Workload Identity pool with the endpoint on a microVM project",
			block: poolAudienceLines("audience") + microVM + metadataLines(testWorkloadPool, testIdentityProvider),
			key:   "runtime.kubernetes.agent_secrets.audience", want: audienceRefusal("audience"),
		},
		{
			name:  "the broker's exchange audience the Workload Identity pool with the endpoint on for a canary",
			block: poolAudienceLines("exchange_audience") + canary + metadataLines(testWorkloadPool, testIdentityProvider),
			key:   "runtime.kubernetes.agent_secrets.exchange_audience", want: audienceRefusal("exchange_audience"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.block), noEnv)
			if err == nil {
				t.Fatalf("LoadForValidation succeeded, want %q", tc.want)
			}
			if err.Error() != tc.want {
				t.Errorf("LoadForValidation error =\n%q\nwant\n%q", err.Error(), tc.want)
			}
			if !strings.Contains(err.Error(), tc.key) {
				t.Errorf("LoadForValidation error %q names no %s", err.Error(), tc.key)
			}
		})
	}
}

// Each shape of `runtime.kubernetes.sandbox` the loader accepts, and what it settles to. A file
// that names no block runs every issue pod in gVisor. A microvm block's storage class is
// runtime.kubernetes.storage_class (gp2 here) when the block names none, its runtime class GKE
// Sandbox's own, microvm, and its default memory 256 MiB. A microvm block while no
// issue pod runs in a microVM is accepted and does nothing: the operator's own sandbox.gke.io/runtime
// selector and GCE_METADATA_HOST variable stand beside it, as a revert of a canary leaves them, and
// so does a broker audience that is the block's Workload Identity pool.
func TestTheSandboxBlockSettlesEachAcceptedShape(t *testing.T) {
	metadata := &MetadataConfig{WorkloadPool: testWorkloadPool, IdentityProvider: testIdentityProvider}
	for _, tc := range []struct {
		name, block string
		want        SandboxConfig
	}{
		{name: "no block", want: SandboxConfig{Type: SandboxGVisor}},
		{name: "an empty block", block: "    sandbox: {}\n", want: SandboxConfig{Type: SandboxGVisor}},
		{
			name: "gvisor written out with an empty canary list", block: "    sandbox: {type: gvisor, canary_issues: []}\n",
			want: SandboxConfig{Type: SandboxGVisor},
		},
		{
			name: "a microVM project with its compute class", block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm}}\n",
			want: SandboxConfig{Type: SandboxMicroVM, MicroVM: &MicroVMConfig{
				ComputeClass: "example-microvm", RuntimeClass: "microvm", DefaultMemory: 256, StorageClass: "gp2",
			}},
		},
		{
			name:  "a microVM project with a runtime class of its own",
			block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, runtime_class: legion-microvm-roomy}}\n",
			want: SandboxConfig{Type: SandboxMicroVM, MicroVM: &MicroVMConfig{
				ComputeClass: "example-microvm", RuntimeClass: "legion-microvm-roomy", DefaultMemory: 256, StorageClass: "gp2",
			}},
		},
		{
			name:  "a microVM project with a default memory of its own",
			block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, default_memory: 512}}\n",
			want: SandboxConfig{Type: SandboxMicroVM, MicroVM: &MicroVMConfig{
				ComputeClass: "example-microvm", RuntimeClass: "microvm", DefaultMemory: 512, StorageClass: "gp2",
			}},
		},
		{
			name:  "a microVM project with a storage class of its own",
			block: "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, storage_class: example-microvm-disk}}\n",
			want: SandboxConfig{Type: SandboxMicroVM, MicroVM: &MicroVMConfig{
				ComputeClass: "example-microvm", RuntimeClass: "microvm", DefaultMemory: 256, StorageClass: "example-microvm-disk",
			}},
		},
		{
			name:  "a canary list on a gVisor project",
			block: "    sandbox: {canary_issues: [LEGSMOKE-7, LEGSMOKE-12], microvm: {compute_class: example-microvm}}\n",
			want: SandboxConfig{Type: SandboxGVisor, CanaryIssues: []string{"LEGSMOKE-7", "LEGSMOKE-12"},
				MicroVM: &MicroVMConfig{ComputeClass: "example-microvm", RuntimeClass: "microvm", DefaultMemory: 256, StorageClass: "gp2"}},
		},
		{
			name:  "a canary list on a microVM project",
			block: "    sandbox: {type: microvm, canary_issues: [LEGSMOKE-7], microvm: {compute_class: example-microvm}}\n",
			want: SandboxConfig{Type: SandboxMicroVM, CanaryIssues: []string{"LEGSMOKE-7"},
				MicroVM: &MicroVMConfig{ComputeClass: "example-microvm", RuntimeClass: "microvm", DefaultMemory: 256, StorageClass: "gp2"}},
		},
		{
			name:  "a microVM project with the metadata endpoint",
			block: "    sandbox:\n      type: microvm\n      microvm:\n        compute_class: example-microvm\n" + metadataLines(testWorkloadPool, testIdentityProvider),
			want: SandboxConfig{Type: SandboxMicroVM, MicroVM: &MicroVMConfig{
				ComputeClass: "example-microvm", RuntimeClass: "microvm", DefaultMemory: 256, StorageClass: "gp2", Metadata: metadata,
			}},
		},
		{
			name:  "an inert microvm block with metadata and no microVM issue",
			block: "    sandbox:\n      canary_issues: []\n      microvm:\n        compute_class: example-microvm\n" + metadataLines(testWorkloadPool, testIdentityProvider),
			want: SandboxConfig{Type: SandboxGVisor, MicroVM: &MicroVMConfig{
				ComputeClass: "example-microvm", RuntimeClass: "microvm", DefaultMemory: 256, StorageClass: "gp2", Metadata: metadata,
			}},
		},
		{
			name: "an inert microvm block with no compute class beside the operator's own selector and variable",
			block: "    scheduling: {node_selector: {sandbox.gke.io/runtime: gvisor}}\n    pod: {env: {GCE_METADATA_HOST: metadata.internal.example}}\n" +
				"    sandbox:\n      microvm:\n" + metadataLines(testWorkloadPool, testIdentityProvider),
			want: SandboxConfig{Type: SandboxGVisor, MicroVM: &MicroVMConfig{RuntimeClass: "microvm", DefaultMemory: 256, StorageClass: "gp2", Metadata: metadata}},
		},
		{
			name:  "an inert microvm block with metadata beside a broker audience that is its pool",
			block: poolAudienceLines("audience") + "    sandbox:\n      microvm:\n" + metadataLines(testWorkloadPool, testIdentityProvider),
			want:  SandboxConfig{Type: SandboxGVisor, MicroVM: &MicroVMConfig{RuntimeClass: "microvm", DefaultMemory: 256, StorageClass: "gp2", Metadata: metadata}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.block), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if got := cfg.Runtime.Kubernetes.Sandbox; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("runtime.kubernetes.sandbox = %s, want %s", sandboxString(got), sandboxString(tc.want))
			}
		})
	}
}

// sandboxString is c with its pointers followed, for a failure message.
func sandboxString(c SandboxConfig) string {
	text := string(c.Type) + " canary=" + strings.Join(c.CanaryIssues, ",")
	if c.MicroVM != nil {
		text += " microvm={compute_class=" + c.MicroVM.ComputeClass + " runtime_class=" + c.MicroVM.RuntimeClass +
			" default_memory=" + strconv.Itoa(c.MicroVM.DefaultMemory) + " storage_class=" + c.MicroVM.StorageClass
		if c.MicroVM.Metadata != nil {
			text += " metadata={" + c.MicroVM.Metadata.WorkloadPool + " " + c.MicroVM.Metadata.IdentityProvider + "}"
		}
		text += "}"
	}
	return text
}

// AnyMicroVM is true while any issue pod runs in a microVM: the project's type is microvm, or the
// canary list names an issue. Which issue's pod runs where is the runtime's rule
// (internal/runtime/sandbox's SandboxConfig.Of), tested there.
func TestSandboxAnyMicroVMWhileAnIssuePodRunsInAMicroVM(t *testing.T) {
	gVisorProject := SandboxConfig{Type: SandboxGVisor, CanaryIssues: []string{"LEGSMOKE-7"}}
	microVMProject := SandboxConfig{Type: SandboxMicroVM, CanaryIssues: []string{"LEGSMOKE-7"}}
	for _, tc := range []struct {
		name   string
		config SandboxConfig
		want   bool
	}{
		{"a gVisor project with no canary", SandboxConfig{Type: SandboxGVisor}, false},
		{"the zero value", SandboxConfig{}, false},
		{"a gVisor project with a canary", gVisorProject, true},
		{"a microVM project", SandboxConfig{Type: SandboxMicroVM}, true},
		{"a microVM project with a canary", microVMProject, true},
	} {
		if got := tc.config.AnyMicroVM(); got != tc.want {
			t.Errorf("%s: AnyMicroVM() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
