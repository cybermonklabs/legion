package config

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const microVMProjectBlock = "    sandbox:\n      type: microvm\n      microvm: {compute_class: example-microvm}\n"

// A virtual workspace runs only in a microVM: the loader refuses an issue whose pod runs in gVisor
// and a repository on a project whose issue pods run in gVisor. Each control is the same
// virtual block where the issue's pod runs in a microVM, which loads.
func TestVirtualRefusedOutsideMicroVM(t *testing.T) {
	const notInMicroVM = "runtime.kubernetes.sandbox.virtual.issues names LEGSMOKE-9, whose pod runs in gVisor:" +
		" a virtual workspace runs only in a microVM (runtime.kubernetes.sandbox.type microvm, or canary_issues naming the issue on a gVisor project)"
	for _, tc := range []struct {
		name, refused, control, want string
	}{
		{
			name:    "an issue on a gVisor project that no canary moves",
			refused: "    sandbox:\n      canary_issues: [LEGSMOKE-7]\n      microvm: {compute_class: example-microvm}\n      virtual: {issues: [LEGSMOKE-9]}\n",
			control: "    sandbox:\n      canary_issues: [LEGSMOKE-7, LEGSMOKE-9]\n      microvm: {compute_class: example-microvm}\n      virtual: {issues: [LEGSMOKE-9]}\n",
			want:    notInMicroVM,
		},
		{
			name:    "a canary a microVM project moves into gVisor",
			refused: "    sandbox:\n      type: microvm\n      canary_issues: [LEGSMOKE-9]\n      microvm: {compute_class: example-microvm}\n      virtual: {issues: [LEGSMOKE-9]}\n",
			control: microVMProjectBlock + "      virtual: {issues: [LEGSMOKE-9]}\n",
			want:    notInMicroVM,
		},
		{
			name:    "an issue with no microvm block beside it",
			refused: "    sandbox:\n      virtual: {issues: [LEGSMOKE-9]}\n",
			control: microVMProjectBlock + "      virtual: {issues: [LEGSMOKE-9]}\n",
			want:    notInMicroVM,
		},
		{
			name:    "a repository on a gVisor project",
			refused: "    sandbox:\n      canary_issues: [LEGSMOKE-7]\n      microvm: {compute_class: example-microvm}\n      virtual: {repositories: [acme/widgets]}\n",
			control: microVMProjectBlock + "      virtual: {repositories: [acme/widgets]}\n",
			want: "runtime.kubernetes.sandbox.virtual.repositories names a repository while runtime.kubernetes.sandbox.type is gvisor:" +
				" a virtual workspace runs only in a microVM, and every issue of a named repository but a canary runs in gVisor",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.refused), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("LoadForValidation error = %v, want %q", err, tc.want)
			}
			if _, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.control), noEnv); err != nil {
				t.Fatalf("the control, the same virtual block for an issue in a microVM: LoadForValidation = %v, want it loaded", err)
			}
		})
	}
}

// A virtual block is refused beside `microvm.keep_volume: true`, naming why and what lifts it: a
// virtual pod's edits jj has not snapshotted are on vws-disk, which goes with the pod, so a kept
// volume would not keep them. The control is the same project with keep_volume false, which loads.
func TestVirtualRefusedBesideKeptVolumes(t *testing.T) {
	const block = "    sandbox:\n      type: microvm\n      microvm: {compute_class: example-microvm, keep_volume: %s}\n      virtual: {issues: [LEGSMOKE-9]}\n"
	const want = "runtime.kubernetes.sandbox.virtual cannot be set while runtime.kubernetes.sandbox.microvm.keep_volume is true:" +
		" a virtual pod's edits that jj has not snapshotted are on vws-disk, which goes with the pod, so a kept volume would not keep them;" +
		" this lifts once vwsd adopts a workspace's upper layer again on a kept disk and Legion keeps vws-disk with the issue's Sandbox"
	if _, err := LoadForValidation(writeConfigFile(t, kubernetesFile+fmt.Sprintf(block, "true")), noEnv); err == nil || err.Error() != want {
		t.Fatalf("LoadForValidation error = %v, want %q", err, want)
	}
	if _, err := LoadForValidation(writeConfigFile(t, kubernetesFile+fmt.Sprintf(block, "false")), noEnv); err != nil {
		t.Fatalf("the control, the same block with keep_volume false: LoadForValidation = %v, want it loaded", err)
	}
}

// Each shape of `runtime.kubernetes.sandbox.virtual` the loader refuses, named by its key. The
// keys later slices add (source, lattice) are unknown keys until a reader exists. A repository is
// named as written only where a refusal may name it (repositoryNamed).
func TestTheVirtualBlockRefusesEachShapeNamingItsKey(t *testing.T) {
	token := "acme/" + fakeTokens()[0].text
	for _, tc := range []struct {
		name, block, want string
	}{
		{"the block a word", "      virtual: on\n", "runtime.kubernetes.sandbox.virtual must be a mapping"},
		{"warm_pool a word", "      virtual: {repositories: [acme/widgets], warm_pool: two}\n",
			"runtime.kubernetes.sandbox.virtual.warm_pool must be a mapping of owner/name to a count"},
		{"a warm pool of a repository the block does not name", "      virtual: {repositories: [acme/widgets], warm_pool: {acme/gadgets: 2}}\n",
			"runtime.kubernetes.sandbox.virtual.warm_pool names acme/gadgets, which runtime.kubernetes.sandbox.virtual.repositories does not name: a warm pod serves only an issue of a repository whose issues mount a virtual workspace"},
		{"a warm pool of an issue's repository alone", "      virtual: {issues: [LEGSMOKE-9], warm_pool: {acme/widgets: 2}}\n",
			"runtime.kubernetes.sandbox.virtual.warm_pool names acme/widgets, which runtime.kubernetes.sandbox.virtual.repositories does not name: a warm pod serves only an issue of a repository whose issues mount a virtual workspace"},
		{"a warm pool of no pod", "      virtual: {repositories: [acme/widgets], warm_pool: {acme/widgets: 0}}\n",
			"runtime.kubernetes.sandbox.virtual.warm_pool[0] must be a positive integer"},
		{"a warm pool named twice in other cases", "      virtual: {repositories: [acme/widgets], warm_pool: {acme/widgets: 1, Acme/Widgets: 2}}\n",
			"runtime.kubernetes.sandbox.virtual.warm_pool names acme/widgets twice"},
		{"a warm pool that is no owner/name", "      virtual: {repositories: [acme/widgets], warm_pool: {widgets: 1}}\n",
			`runtime.kubernetes.sandbox.virtual.warm_pool[0] must be "owner/name" (got "widgets")`},
		{"source before its reader", "      virtual: {source: lattice}\n", "unknown key runtime.kubernetes.sandbox.virtual.source"},
		{"lattice before its reader", "      virtual: {lattice: {server: https://lattice.example}}\n", "unknown key runtime.kubernetes.sandbox.virtual.lattice"},
		{"an issue entry that is no issue key", "      virtual: {issues: [legsmoke-9]}\n",
			"runtime.kubernetes.sandbox.virtual.issues entry 1 is not an issue key, such as LEGION-208"},
		{"an issue named twice", "      virtual: {issues: [LEGSMOKE-9, LEGSMOKE-9]}\n", "runtime.kubernetes.sandbox.virtual.issues names LEGSMOKE-9 twice"},
		{"a repository that is no owner/name", "      virtual: {repositories: [widgets]}\n",
			`runtime.kubernetes.sandbox.virtual.repositories[0] must be "owner/name" (got "widgets")`},
		{"a repository named twice in other cases", "      virtual: {repositories: [acme/widgets, Acme/Widgets]}\n",
			"runtime.kubernetes.sandbox.virtual.repositories names acme/widgets twice"},
		{"a token written as a repository, named twice", "      virtual: {repositories: [" + token + ", " + token + "]}\n",
			"runtime.kubernetes.sandbox.virtual.repositories[1] names the repository entry [0] names: a repository is named once"},
		{"a disk size of zero", "      virtual: {disk_size: 0}\n",
			"runtime.kubernetes.sandbox.virtual.disk_size must be a positive Kubernetes quantity (e.g. 20Gi or 500m)"},
		{"a listing that is neither word", "      virtual: {listing: eager}\n",
			"runtime.kubernetes.sandbox.virtual.listing must be 'whole' or 'lazy'"},
		{"store, which the git cache replaced", "      virtual: {store: git-cache}\n", "unknown key runtime.kubernetes.sandbox.virtual.store"},
		{"a git cache with user information", "      virtual: {git_cache: 'https://x-access-token:" + fakeTokens()[0].text + "@git-cache.example'}\n",
			"runtime.kubernetes.sandbox.virtual.git_cache must be https:// in lowercase, a host of letters, digits, . and - with an optional :port, and a path of /-separated segments of A-Z a-z 0-9 - . _ ~ alone, with no empty segment or trailing /"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+microVMProjectBlock+tc.block), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("LoadForValidation error = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), fakeTokens()[0].text) {
				t.Errorf("the refusal %q prints the token", err)
			}
		})
	}
}

// gitCacheBases are git_cache bases against the one character rule (GitCacheAddress): the scheme
// https in lowercase, a host of letters, digits, '.' and '-' with an optional :port, and a path of
// '/'-separated segments of unreserved characters alone. ok is whether the rule takes the base.
// workspace-init's table (cmd/legion) holds the same bases with the repository appended, but for
// the trailing '/', which the runtime trims before it appends the repository.
var gitCacheBases = []struct {
	base string
	ok   bool
}{
	{"https://git-cache-serving.git-cache.svc.cluster.local", true},
	{"https://host:8443/mirror", true},
	{"https://GIT-CACHE.example/Mirror_1.2~x", true},
	{"HTTPS://git-cache.example/mirror", false},
	{"HtTpS://git-cache.example/mirror", false},
	{"https://git-cache.example/%23", false},
	{"https://git-cache.example/mirror%23", false},
	{"https://git-cache.example/a%20b", false},
	{"https://git-cache.example/%C3%A9", false},
	{"https://git-cache.example/%6dirror", false},
	{"https://git-cache.example#", false},
	{"https://git-cache.example/mirror#", false},
	{"https://git-cache.example?", false},
	{"https://git-cache.example/mirror?", false},
	{"https://user@git-cache.example/mirror", false},
	{"https://git-cache.example//mirror", false},
	{"https://git-cache.example:/mirror", false},
	{"https://git-cache_example/mirror", false},
	{"http://git-cache.example", false},
	{"https://git-cache.example?x=1", false},
	{"https://git-cache.example/", false},
	{"https://git-cache.example/mirror/", false},
}

// The loader takes each git_cache base the character rule takes, keeping it as written, and
// refuses each other one, naming the rule. The controls are the cluster's own git-cache-serving
// address and a base with a port and a path.
func TestTheLoaderHoldsGitCacheToTheCharacterRule(t *testing.T) {
	const rule = "runtime.kubernetes.sandbox.virtual.git_cache must be https:// in lowercase, a host of letters, digits, . and - with an optional :port, and a path of /-separated segments of A-Z a-z 0-9 - . _ ~ alone, with no empty segment or trailing /"
	for _, tc := range gitCacheBases {
		cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+microVMProjectBlock+"      virtual: {git_cache: '"+tc.base+"'}\n"), noEnv)
		switch {
		case tc.ok && (err != nil || cfg.Runtime.Kubernetes.Sandbox.Virtual == nil || cfg.Runtime.Kubernetes.Sandbox.Virtual.GitCache != tc.base):
			t.Errorf("git_cache %s: LoadForValidation = %v, want it loaded as written", tc.base, err)
		case !tc.ok && (err == nil || err.Error() != rule):
			t.Errorf("git_cache %s: LoadForValidation error = %v, want %q", tc.base, err, rule)
		}
	}
}

// The block settles to its defaults, a 64Gi disk, the whole listing and the cluster's git cache
// (INFRA-4651's git-cache-serving Service), and keeps what the file names. VirtualWorkspace answers
// for a named issue, for every issue of a named repository in any case GitHub accepts, and for
// nothing else: an issue whose pod runs in gVisor, which the loader cannot refuse for a repository's
// canary, is never virtual.
func TestTheVirtualBlockSettlesAndNamesItsIssues(t *testing.T) {
	for _, tc := range []struct {
		name, block string
		want        VirtualConfig
	}{
		{"an empty block", "      virtual: {}\n", VirtualConfig{DiskSize: "64Gi", Listing: VirtualListingWhole, GitCache: "https://git-cache-serving.git-cache.svc.cluster.local"}},
		{"every key", "      virtual: {issues: [LEGSMOKE-9], repositories: [acme/widgets], disk_size: 128Gi, listing: lazy, git_cache: 'https://git-cache.example:8443/mirror', warm_pool: {Acme/Widgets: 3}}\n",
			VirtualConfig{Issues: []string{"LEGSMOKE-9"}, Repositories: []string{"acme/widgets"}, DiskSize: "128Gi", Listing: VirtualListingLazy, GitCache: "https://git-cache.example:8443/mirror",
				WarmPool: map[string]int{"acme/widgets": 3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+microVMProjectBlock+tc.block), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if got := cfg.Runtime.Kubernetes.Sandbox.Virtual; got == nil || !reflect.DeepEqual(*got, tc.want) {
				t.Errorf("runtime.kubernetes.sandbox.virtual = %+v, want %+v", got, tc.want)
			}
		})
	}
	block := "    sandbox:\n      type: microvm\n      canary_issues: [LEGSMOKE-3]\n      microvm: {compute_class: example-microvm}\n" +
		"      virtual: {issues: [LEGSMOKE-9], repositories: [acme/widgets]}\n"
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+block), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	sandbox := cfg.Runtime.Kubernetes.Sandbox
	for _, tc := range []struct {
		issue, repo string
		want        bool
	}{
		{"LEGSMOKE-9", "acme/other", true},
		{"LEGSMOKE-10", "acme/widgets", true},
		{"LEGSMOKE-10", "ACME/Widgets", true},
		{"LEGSMOKE-10", "acme/other", false},
		{"legsmoke-9", "acme/other", false},
		{"LEGSMOKE-3", "acme/widgets", false},
	} {
		if got := sandbox.VirtualWorkspace(tc.issue, tc.repo); got != tc.want {
			t.Errorf("VirtualWorkspace(%s, %s) = %t, want %t", tc.issue, tc.repo, got, tc.want)
		}
	}
	if (SandboxConfig{Type: SandboxMicroVM}).VirtualWorkspace("LEGSMOKE-9", "acme/widgets") {
		t.Error("a sandbox with no virtual block names LEGSMOKE-9 virtual")
	}
}
