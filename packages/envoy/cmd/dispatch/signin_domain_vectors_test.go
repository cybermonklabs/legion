package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/oidc"
)

// signInDomainVectors are testdata/signin-domain-vectors.json: the domains Dispatch's boot takes
// and refuses as DISPATCH_SIGNIN_DOMAIN (SignInDomain) and as one entry of
// DISPATCH_SIGNIN_WORKSPACE_DOMAINS (WorkspaceDomains). envoy-infra's gcp:Dispatch holds its
// signInDomain input and each signInWorkspaceDomains entry to copies of those rules, the trim
// included, and reads the same file (packages/envoy/infra/gcp/dispatch_signin_domain_vectors_test.go),
// so neither copy of a rule changes without a test failing.
type signInDomainVectors struct {
	SignInDomain     signInDomainVectorSet `json:"signInDomain"`
	WorkspaceDomains signInDomainVectorSet `json:"workspaceDomains"`
}

type signInDomainVectorSet struct {
	Accepted []string `json:"accepted"`
	Refused  []string `json:"refused"`
}

// readSignInDomainVectors reads the shared vectors, refusing a set with nothing in it, which would
// otherwise pass every test that reads it.
func readSignInDomainVectors(t *testing.T) signInDomainVectors {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "signin-domain-vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vectors signInDomainVectors
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string]signInDomainVectorSet{"signInDomain": vectors.SignInDomain, "workspaceDomains": vectors.WorkspaceDomains} {
		if len(set.Accepted) == 0 || len(set.Refused) == 0 {
			t.Fatalf("the vectors hold %d %s values Dispatch takes and %d it refuses; a set with none passes nothing", len(set.Accepted), name, len(set.Refused))
		}
	}
	return vectors
}

// Dispatch's boot takes exactly the signInDomain values of testdata/signin-domain-vectors.json as
// DISPATCH_SIGNIN_DOMAIN under Google sign-in, through resolveBootConfig, which trims the setting
// and then holds it to checkDomainShape.
func TestCheckDomainShapeTakesTheSharedSignInDomainVectors(t *testing.T) {
	t.Parallel()
	vectors := readSignInDomainVectors(t)
	boot := func(domain string) error {
		_, err := resolveBootConfig(envGetter(googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": domain})))
		return err
	}
	for _, domain := range vectors.SignInDomain.Accepted {
		if err := boot(domain); err != nil {
			t.Errorf("DISPATCH_SIGNIN_DOMAIN=%q: %v, want it taken", domain, err)
		}
	}
	for _, domain := range vectors.SignInDomain.Refused {
		if boot(domain) == nil {
			t.Errorf("DISPATCH_SIGNIN_DOMAIN=%q was taken, want it refused", domain)
		}
	}
}

// Dispatch's boot takes exactly the workspaceDomains entries of testdata/signin-domain-vectors.json
// in DISPATCH_SIGNIN_WORKSPACE_DOMAINS under Google sign-in with a domain, through
// resolveBootConfig, which trims each entry and holds it to oidc.WorkspaceDomainALabel
// (oidc.ParseWorkspaceDomains). Each vector is the list's second entry, after one the boot takes:
// an entry taken is held as its A-labels, the form the sign-in rule compares an address's domain
// in; an entry refused refuses the boot naming "entry 2 of 2", and never the entry. A vector
// holding a comma, which the component's rule refuses, is no single entry of a list the boot splits
// at each comma: the boot takes its pieces as entries of their own.
func TestTheWorkspaceDomainsTakeTheSharedVectors(t *testing.T) {
	t.Parallel()
	vectors := readSignInDomainVectors(t)
	const first = "example.org"
	boot := func(entry string) (bootConfig, error) {
		return resolveBootConfig(envGetter(googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_WORKSPACE_DOMAINS": first + "," + entry})))
	}
	for _, entry := range vectors.WorkspaceDomains.Accepted {
		resolved, err := boot(entry)
		if err != nil {
			t.Errorf("DISPATCH_SIGNIN_WORKSPACE_DOMAINS entry %q: %v, want it taken", entry, err)
			continue
		}
		alabels, _ := oidc.WorkspaceDomainALabel(strings.TrimSpace(entry))
		if want := []string{first, alabels}; !slices.Equal(resolved.SignInWorkspaceDomains, want) {
			t.Errorf("DISPATCH_SIGNIN_WORKSPACE_DOMAINS entry %q: SignInWorkspaceDomains = %q, want %q", entry, resolved.SignInWorkspaceDomains, want)
		}
	}
	const position = "DISPATCH_SIGNIN_WORKSPACE_DOMAINS entry 2 of 2"
	for _, entry := range vectors.WorkspaceDomains.Refused {
		resolved, err := boot(entry)
		if strings.Contains(entry, ",") {
			// Its pieces lengthen the list, and the boot takes each as an entry of its own.
			if want := []string{first, "example.net", "example.org"}; err != nil || !slices.Equal(resolved.SignInWorkspaceDomains, want) {
				t.Errorf("DISPATCH_SIGNIN_WORKSPACE_DOMAINS entry %q: SignInWorkspaceDomains = %q, err = %v, want %q, its pieces read as entries of their own", entry, resolved.SignInWorkspaceDomains, err, want)
			}
			continue
		}
		want := oidc.DomainNameRefusal(position, strings.TrimSpace(entry)).Error()
		if strings.TrimSpace(entry) == "" {
			want = position + " is empty"
		}
		if err == nil || err.Error() != want {
			t.Errorf("DISPATCH_SIGNIN_WORKSPACE_DOMAINS entry %q: err = %v, want %q", entry, err, want)
		}
	}
}
