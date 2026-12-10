package boot_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/textcheck"
	"github.com/sjawhar/envoy/testcheckout"
)

const module = "github.com/sjawhar/envoy"

// registryPackages may import a provider package: the registry of the kinds of a build.
var registryPackages = []string{module + "/internal/cipher/identity/boot"}

// forbiddenToProviders are the broker's consumers of identity, which a provider must never import:
// a provider is a leaf that the consumers reach through the registry, never the other way round.
var forbiddenToProviders = []string{
	module + "/internal/cipher/config",
	module + "/internal/cipher/api",
	module + "/internal/cipher/enroll",
	module + "/internal/cipher/oauth",
	module + "/internal/cipher/oauthstore",
	module + "/internal/cipher/requests",
	module + "/internal/cipher/natscallout",
	module + "/internal/cipher/machine",
	module + "/internal/cipherclient",
}

// TestEachProviderStaysInItsPackage: no code outside a provider's package names its kind (spec
// R6). It lists each non-test package of the module with its direct imports and fails when a
// package other than the provider's own and the registry (identity/boot) imports a provider
// package, another provider package among them, and when a provider package imports a consumer of
// identity. It fails when the module walk finds no package or the registry holds no kind: a check
// that enumerated nothing has not passed.
func TestEachProviderStaysInItsPackage(t *testing.T) {
	kinds := boot.Kinds()
	if len(kinds) == 0 {
		t.Fatal("boot.Kinds() is empty: the registry holds no provider, so this check enumerated nothing")
	}
	providers := map[string]bool{}
	for _, kind := range kinds {
		providers[module+"/internal/cipher/identity/"+string(kind)] = true
	}
	// The module's root in the checkout: under Bazel the runfiles directory holds no module.
	root := testcheckout.In(t, filepath.Join("..", "..", "..", ".."))
	packages, err := textcheck.ModuleImports(root, module)
	if err != nil {
		t.Fatal(err)
	}
	var seenProvider int
	listedPackages := make(map[string]bool, len(packages))
	for _, listed := range packages {
		pkg, imports := listed.ImportPath, listed.Imports
		listedPackages[pkg] = true
		if providers[pkg] {
			seenProvider++
			for _, imported := range imports {
				if slices.Contains(forbiddenToProviders, imported) {
					t.Errorf("the provider package %s imports %s; a provider reaches no consumer of identity", pkg, imported)
				}
			}
		}
		if slices.Contains(registryPackages, pkg) {
			continue
		}
		for _, imported := range imports {
			if providers[imported] {
				t.Errorf("%s imports the provider package %s; only the provider's own package and the registry (identity/boot) name a provider", pkg, imported)
			}
		}
	}
	for _, registry := range registryPackages {
		if !listedPackages[registry] {
			t.Errorf("the module walk omitted the registry %s", registry)
		}
	}
	if seenProvider != len(providers) {
		t.Errorf("the module walk listed %d of the %d provider packages %v", seenProvider, len(providers), kinds)
	}
}
