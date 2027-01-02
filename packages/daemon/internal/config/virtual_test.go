package config

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// virtualSelected is the last refusal of a file that selects a virtual workspace: its virtual block is well formed.
const virtualSelected = virtualKey + " selects issues or repositories, and the launcher runs no agent program in a virtual workspace so far: empty the selection"

// selectedVirtual settles the sandbox block of a file whose only fault is that it selects a virtual workspace.
func selectedVirtual(t *testing.T, body string) SandboxConfig {
	t.Helper()
	if _, err := LoadForValidation(writeConfigFile(t, body), noEnv); err == nil || err.Error() != virtualSelected {
		t.Fatalf("LoadForValidation = %v, want %q alone", err, virtualSelected)
	}
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(body), &document); err != nil {
		t.Fatal(err)
	}
	root, err := rootMapping(&document)
	if err != nil {
		t.Fatal(err)
	}
	file, err := readKeys(root)
	if err != nil {
		t.Fatal(err)
	}
	return file.Kubernetes.Sandbox
}

const microVMProjectBlock = "    sandbox:\n      type: microvm\n      microvm: {compute_class: example-microvm}\n"

func TestVirtualRefusedOutsideMicroVM(t *testing.T) {
	const notInMicroVM = "runtime.kubernetes.sandbox.virtual.issues names LEGSMOKE-9, whose pod runs in gVisor:" +
		" a virtual workspace runs only in a microVM (runtime.kubernetes.sandbox.type microvm, or canary_issues naming the issue on a gVisor project)"
	for _, tc := range []struct {
		name, refused, control, want string
	}{
		{
			name:    "an issue on a gVisor project that no canary moves",
			refused: "    sandbox:\n      canary_issues: [LEGSMOKE-7]\n      microvm: {compute_class: example-microvm}\n      virtual: {issues: [LEGSMOKE-9], git_cache: 'https://git-cache.example.test'}\n",
			control: "    sandbox:\n      canary_issues: [LEGSMOKE-7, LEGSMOKE-9]\n      microvm: {compute_class: example-microvm}\n      virtual: {issues: [LEGSMOKE-9], git_cache: 'https://git-cache.example.test'}\n",
			want:    notInMicroVM,
		},
		{
			name:    "a canary a microVM project moves into gVisor",
			refused: "    sandbox:\n      type: microvm\n      canary_issues: [LEGSMOKE-9]\n      microvm: {compute_class: example-microvm}\n      virtual: {issues: [LEGSMOKE-9], git_cache: 'https://git-cache.example.test'}\n",
			control: microVMProjectBlock + "      virtual: {issues: [LEGSMOKE-9], git_cache: 'https://git-cache.example.test'}\n",
			want:    notInMicroVM,
		},
		{
			name:    "an issue with no microvm block beside it",
			refused: "    sandbox:\n      virtual: {issues: [LEGSMOKE-9], git_cache: 'https://git-cache.example.test'}\n",
			control: microVMProjectBlock + "      virtual: {issues: [LEGSMOKE-9], git_cache: 'https://git-cache.example.test'}\n",
			want:    notInMicroVM,
		},
		{
			name:    "a repository on a gVisor project",
			refused: "    sandbox:\n      canary_issues: [LEGSMOKE-7]\n      microvm: {compute_class: example-microvm}\n      virtual: {repositories: [acme/widgets], git_cache: 'https://git-cache.example.test'}\n",
			control: microVMProjectBlock + "      virtual: {repositories: [acme/widgets], git_cache: 'https://git-cache.example.test'}\n",
			want: "runtime.kubernetes.sandbox.virtual.repositories names a repository while runtime.kubernetes.sandbox.type is gvisor:" +
				" a virtual workspace runs only in a microVM, and every issue of a named repository but a canary runs in gVisor",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.refused), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("LoadForValidation error = %v, want %q", err, tc.want)
			}
			if selectedVirtual(t, kubernetesFile+tc.control).Virtual == nil {
				t.Fatal("the control, the same virtual block for an issue in a microVM, settles no virtual block")
			}
		})
	}
}

func TestVirtualSelectionAlongsideKeptVolumes(t *testing.T) {
	const block = "    sandbox:\n      type: microvm\n      microvm: {compute_class: example-microvm, keep_volume: %t}\n      virtual: {issues: [LEGSMOKE-9], git_cache: 'https://git-cache.example.test'}\n"
	for _, keep := range []bool{false, true} {
		sandbox := selectedVirtual(t, kubernetesFile+fmt.Sprintf(block, keep))
		if sandbox.MicroVM.KeepVolume != keep {
			t.Errorf("KeepVolume = %t, want %t", sandbox.MicroVM.KeepVolume, keep)
		}
		if !sandbox.VirtualWorkspace("LEGSMOKE-9", "acme/widgets") || sandbox.VirtualWorkspace("LEGSMOKE-8", "acme/widgets") {
			t.Errorf("virtual selector should match only LEGSMOKE-9 with keep_volume %t", keep)
		}
	}
}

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

var gitCacheBases = []struct {
	base string
	ok   bool
}{
	{"https://git-cache.example.test", true},
	{"https://host:8443/mirror", true},
	{"https://git-cache.example:65535", true},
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
	{"https://git-cache.example:0/mirror", false},
	{"https://git-cache.example:65536/mirror", false},
	{"https://git-cache_example/mirror", false},
	{"http://git-cache.example", false},
	{"https://git-cache.example?x=1", false},
	{"https://git-cache.example/", false},
	{"https://git-cache.example/mirror/", false},
}

func TestTheLoaderHoldsGitCacheToTheCharacterRule(t *testing.T) {
	const key = "runtime.kubernetes.sandbox.virtual.git_cache"
	for _, tc := range gitCacheBases {
		body := kubernetesFile + microVMProjectBlock + "      virtual: {issues: [EXAMPLE-9], git_cache: '" + tc.base + "'}\n"
		if tc.ok {
			if got := selectedVirtual(t, body).Virtual; got == nil || got.GitCache != tc.base {
				t.Errorf("git_cache %s settled as %+v, want it as written", tc.base, got)
			}
			continue
		}
		if _, err := LoadForValidation(writeConfigFile(t, body), noEnv); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("git_cache %s: LoadForValidation error = %v, want a malformed address refusal naming %s", tc.base, err, key)
		}
	}
}

func TestVirtualGitCacheRefusalDoesNotEchoCredentials(t *testing.T) {
	token := fakeTokens()[0].text
	body := kubernetesFile + microVMProjectBlock +
		"      virtual: {issues: [EXAMPLE-9], git_cache: 'https://x-access-token:" + token + "@git-cache.example.test'}\n"
	_, err := LoadForValidation(writeConfigFile(t, body), noEnv)
	if err == nil || !strings.Contains(err.Error(), "runtime.kubernetes.sandbox.virtual.git_cache") {
		t.Fatal("the loader did not refuse an address with credentials")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatal("the refusal printed the credential")
	}
}

func TestVirtualGitCacheRequiredOnlyWhenSelected(t *testing.T) {
	for _, tc := range []struct {
		name, virtual string
		selected      bool
	}{
		{"empty block", "{}", false},
		{"empty selectors", "{issues: [], repositories: [], warm_pool: {}}", false},
		{"issue without address", "{issues: [EXAMPLE-9]}", true},
		{"repository without address", "{repositories: [acme/widgets]}", true},
		{"warm pool without address", "{repositories: [acme/widgets], warm_pool: {acme/widgets: 1}}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, kubernetesFile+microVMProjectBlock+"      virtual: "+tc.virtual+"\n")
			cfg, err := LoadForValidation(path, noEnv)
			if tc.selected {
				if err == nil || !strings.Contains(err.Error(), virtualKey+".git_cache") {
					t.Fatalf("LoadForValidation error = %v, want missing git_cache refusal", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if sandbox := cfg.Runtime.Kubernetes.Sandbox; sandbox.Virtual.GitCache != "" || sandbox.VirtualWorkspace("EXAMPLE-9", "acme/widgets") {
				t.Fatalf("virtual workspace has no selector or cache address, got %+v", sandbox.Virtual)
			}
		})
	}
}

func TestTheVirtualBlockSettlesAndNamesItsIssues(t *testing.T) {
	for _, tc := range []struct {
		name, block string
		selects     bool
		want        VirtualConfig
	}{
		{"an empty block", "      virtual: {}\n", false, VirtualConfig{DiskSize: "64Gi", Listing: VirtualListingWhole}},
		{"every key", "      virtual: {issues: [LEGSMOKE-9], repositories: [acme/widgets], disk_size: 128Gi, listing: lazy, git_cache: 'https://git-cache.example:8443/mirror', warm_pool: {Acme/Widgets: 3}}\n", true,
			VirtualConfig{Issues: []string{"LEGSMOKE-9"}, Repositories: []string{"acme/widgets"}, DiskSize: "128Gi", Listing: VirtualListingLazy, GitCache: "https://git-cache.example:8443/mirror",
				WarmPool: map[string]int{"acme/widgets": 3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sandbox SandboxConfig
			if body := kubernetesFile + microVMProjectBlock + tc.block; tc.selects {
				sandbox = selectedVirtual(t, body)
			} else {
				cfg, err := LoadForValidation(writeConfigFile(t, body), noEnv)
				if err != nil {
					t.Fatalf("LoadForValidation: %v", err)
				}
				sandbox = cfg.Runtime.Kubernetes.Sandbox
			}
			if got := sandbox.Virtual; got == nil || !reflect.DeepEqual(*got, tc.want) {
				t.Errorf("runtime.kubernetes.sandbox.virtual = %+v, want %+v", got, tc.want)
			}
		})
	}
	block := "    sandbox:\n      type: microvm\n      canary_issues: [LEGSMOKE-3]\n      microvm: {compute_class: example-microvm}\n" +
		"      virtual: {issues: [LEGSMOKE-9], repositories: [acme/widgets], git_cache: 'https://git-cache.example.test'}\n"
	sandbox := selectedVirtual(t, kubernetesFile+block)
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
