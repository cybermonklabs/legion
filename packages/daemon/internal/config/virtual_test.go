package config

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const microVMProjectBlock = "    sandbox:\n      type: microvm\n      microvm: {compute_class: example-microvm}\n"

func TestTheLoaderRefusesAnInvalidLatticeSelection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, lattice, virtual, key, why string
	}{
		{"repository without server", "{repositories: [acme/widgets]}", "", "server", "required"},
		{"repository with empty server", "{server: '', repositories: [acme/widgets]}", "", "server", "required"},
		{"server with a path", "{server: 'https://lattice.example/mirror', repositories: [acme/widgets]}", "", "server", "https://"},
		{"server with an invalid port", "{server: 'https://lattice.example:65536'}", "", "server", "https://"},
		{"server with a query", "{server: 'https://lattice.example?x=1'}", "", "server", "https://"},
		{"server over HTTP", "{server: 'http://lattice.example'}", "", "server", "https://"},
		{"unknown CA source", "{ca: custom}", "", "ca", ""},
		{"empty CA source", "{ca: ''}", "", "ca", ""},
		{"boolean CA source", "{ca: false}", "", "ca", ""},
		{"duplicate repository", "{server: 'https://lattice.example', repositories: [acme/widgets, Acme/Widgets]}", "", "repositories", "once"},
		{"invalid repository", "{server: 'https://lattice.example', repositories: [acme/widgets/extra]}", "", "repositories", `"owner/name"`},
		{"empty issues", "{server: 'https://lattice.example', repositories: [acme/widgets], issues: []}", "", "issues", ""},
		{"null issues", "{server: 'https://lattice.example', repositories: [acme/widgets], issues: null}", "", "issues", ""},
		{"scalar issues", "{server: 'https://lattice.example', repositories: [acme/widgets], issues: LEGSMOKE-7}", "", "issues", ""},
		{"numeric issue", "{server: 'https://lattice.example', repositories: [acme/widgets], issues: [7]}", "", "issues", ""},
		{"invalid issue", "{server: 'https://lattice.example', repositories: [acme/widgets], issues: [widgets]}", "", "issues", ""},
		{"duplicate issue", "{server: 'https://lattice.example', repositories: [acme/widgets], issues: [LEGSMOKE-7, LEGSMOKE-7]}", "", "issues", ""},
		{"issues without repositories", "{server: 'https://lattice.example', issues: [LEGSMOKE-7]}", "", "issues", "repositories"},
		{"issues with empty repositories", "{server: 'https://lattice.example', repositories: [], issues: [LEGSMOKE-7]}", "", "issues", "repositories"},
		{"selected virtual issue", "{server: 'https://lattice.example', repositories: [acme/widgets]}",
			"{issues: [LEGSMOKE-9], git_cache: 'https://git-cache.example'}", "repositories", "runtime.kubernetes.sandbox.virtual"},
		{"selected virtual repository", "{server: 'https://lattice.example', repositories: [acme/widgets]}",
			"{repositories: [acme/gadgets], git_cache: 'https://git-cache.example'}", "repositories", "runtime.kubernetes.sandbox.virtual"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := microVMProjectBlock + "      lattice: " + tc.lattice + "\n"
			if tc.virtual != "" {
				block += "      virtual: " + tc.virtual + "\n"
			}
			_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+block), noEnv)
			key := "runtime.kubernetes.sandbox.lattice." + tc.key
			if err == nil || !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("LoadForValidation = %v, want a refusal naming %s and saying %q", err, key, tc.why)
			}
		})
	}
}

func TestTheLoaderAcceptsLatticeWhenVirtualSelectsNothing(t *testing.T) {
	t.Parallel()
	const settings = "      lattice: {server: 'https://lattice.example:8443', repositories: [Acme/Widgets]}\n      virtual: {}\n"
	if _, err := LoadForValidation(writeConfigFile(t, kubernetesFile+microVMProjectBlock+settings), noEnv); err != nil {
		t.Fatal(err)
	}
}

func TestTheLoaderReadsTheLatticeCASource(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, ca string
		system   bool
		refused  bool
	}{
		{name: "system trust", ca: ", ca: system", system: true},
		{name: "a null source, as absent", ca: ", ca: null"},
		{name: "an empty source, refused", ca: ", ca: ''", refused: true},
		{name: "no source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			settings := "      lattice: {server: 'https://lattice.example:8443', repositories: [Acme/Widgets]" + tc.ca + "}\n"
			cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+microVMProjectBlock+settings), noEnv)
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "runtime.kubernetes.sandbox.lattice.ca must be system") {
					t.Fatalf("LoadForValidation = %v, want the empty CA source refused", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Runtime.Kubernetes.Sandbox.Lattice; got == nil || got.UseSystemCA != tc.system {
				t.Fatalf("LoadForValidation read the Lattice block as %+v, want system trust %t", got, tc.system)
			}
		})
	}
}

func TestTheLoaderAcceptsLatticeIssueSelection(t *testing.T) {
	t.Parallel()
	const settings = "    sandbox:\n      lattice: {server: 'https://lattice.example:8443', repositories: [Acme/Widgets], issues: [LEGSMOKE-7, LEGSMOKE-9]}\n"
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+settings), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Runtime.Kubernetes.Sandbox.Lattice; got == nil || !reflect.DeepEqual(got.Issues, []string{"LEGSMOKE-7", "LEGSMOKE-9"}) {
		t.Fatalf("LoadForValidation did not keep the issue selection: %+v", got)
	}
}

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
			if _, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.control), noEnv); err != nil {
				t.Fatalf("the control, the same virtual block for an issue in a microVM: LoadForValidation = %v, want it loaded", err)
			}
		})
	}
}

func TestVirtualSelectionAlongsideKeptVolumes(t *testing.T) {
	const block = "    sandbox:\n      type: microvm\n      microvm: {compute_class: example-microvm, keep_volume: %t}\n      virtual: {issues: [LEGSMOKE-9], git_cache: 'https://git-cache.example.test'}\n"
	for _, keep := range []bool{false, true} {
		cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+fmt.Sprintf(block, keep)), noEnv)
		if err != nil {
			t.Fatalf("LoadForValidation with keep_volume %t: %v", keep, err)
		}
		sandbox := cfg.Runtime.Kubernetes.Sandbox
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
		cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+microVMProjectBlock+"      virtual: {issues: [EXAMPLE-9], git_cache: '"+tc.base+"'}\n"), noEnv)
		switch {
		case tc.ok && (err != nil || cfg.Runtime.Kubernetes.Sandbox.Virtual == nil || cfg.Runtime.Kubernetes.Sandbox.Virtual.GitCache != tc.base):
			t.Errorf("git_cache %s: LoadForValidation = %v, want it loaded as written", tc.base, err)
		case !tc.ok && (err == nil || !strings.Contains(err.Error(), key)):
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
		want        VirtualConfig
	}{
		{"an empty block", "      virtual: {}\n", VirtualConfig{DiskSize: "64Gi", Listing: VirtualListingWhole}},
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
		"      virtual: {issues: [LEGSMOKE-9], repositories: [acme/widgets], git_cache: 'https://git-cache.example.test'}\n"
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
