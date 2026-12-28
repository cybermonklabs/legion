package policy_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarsource"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const (
	graceOwner = "grace@example.com"
	graceLogin = "GRACE_LOGIN"
)

// redirectRig is a converted deployment of Ada's App (convertedApp), with one live grant that
// releases, and Grace's (secondApp). Grace also keeps a google-login, which no row of the policy store
// holds.
func redirectRig(t *testing.T) (*revisionRig, heldGrant) {
	t.Helper()
	r, g, _ := preConversionGrant(t)
	r.secrets.Put(policytest.TypeSecret(secondApp, graceOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	r.secrets.Put(policytest.TypeSecret(graceLogin, graceOwner, policy.TierHuman, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
	storeBroker(t, r, redirectProfiles(t))
	return r, g
}

func redirectProfiles(t *testing.T) policy.Profiles {
	t.Helper()
	return converting(t, 2, policytest.AppProfile(convertedApp)+", "+policytest.AppProfile(secondApp), convertedApp, secondApp)
}

// alterCredential writes the row of Ada's App as change leaves it, through the store and not through
// the checked write path, which refuses each change these tests make: it is a row that was there
// before that path was.
func alterCredential(t *testing.T, r *revisionRig, change func(*policyrev.CredentialRow)) {
	t.Helper()
	rows := heldRows(t, r)
	rows.Credentials = slices.Clone(rows.Credentials)
	i := slices.IndexFunc(rows.Credentials, func(row policyrev.CredentialRow) bool { return row.Name == convertedApp })
	if i < 0 {
		t.Fatalf("the policy store holds no row of %s", convertedApp)
	}
	row := rows.Credentials[i]
	row.Attributes.Legacy = maps.Clone(row.Attributes.Legacy)
	change(&row)
	rows.Credentials[i] = row
	applyPolicyChange(t, r, policyrev.PolicyChange{Put: policyrev.Rows{Credentials: []policyrev.CredentialRow{row}}}, rows)
}

// requireOwnSource requires that set serves the App name, and signs its App operations, from source.
func requireOwnSource(t *testing.T, set *policy.Set, name, source string) {
	t.Helper()
	if secret, served := set.Secrets[name]; !served || secret.Source != source {
		t.Errorf("%s is served from %q (served: %t); want %q, its own secret", name, secret.Source, served, source)
	}
	if kind, address, signs := set.CredentialSource(name); !signs || policy.TypeSource(kind, address) != source {
		t.Errorf("an App operation as %s signs with %q (signs: %t); want %q, its own secret", name, policy.TypeSource(kind, address), signs, source)
	}
}

// TestARowNeverRedirectsItsCredential: which secret a name of the policy store is served from, and
// what type it is, are what the store's listing says under that name. A row that records Grace's
// address, another type, or both changes nothing: Ada's App is served from her own secret, her grant
// goes on releasing, and a new request is granted. Where the listing does not hold one GitHub App under
// her name, her App is served to nobody with a reason that names it, and nothing is read for a release
// or an App operation: the address in the row is no fallback. A real change of the stored type is
// followed. Grace's App and her login are served from their own secrets throughout.
//
// Its control is the source mutant policy-credential-location-from-row, a load that trusts the row's
// address: it takes that address wherever the row's type is not the listing's.
func TestARowNeverRedirectsItsCredential(t *testing.T) {
	t.Parallel()
	own := func(secretType string) string {
		return policy.TypeSource(secretType, policytest.Source(convertedApp))
	}
	graceAddress := func(row *policyrev.CredentialRow) { row.StoreID = policytest.Source(secondApp) }
	otherType := func(row *policyrev.CredentialRow) { row.Attributes.Legacy[policy.TagType] = policy.TypeGitHubAppKMS }
	both := func(row *policyrev.CredentialRow) { graceAddress(row); otherType(row) }
	const (
		releases = "policy passed"
		paused   = convertedApp + " is no longer an agent secret"
		ended    = convertedApp + " is now served from another source"
	)
	for _, tc := range []struct {
		name  string
		row   func(*policyrev.CredentialRow)
		store func(*revisionRig, *policy.Loader)
		// source is where Ada's App is served from, and "" where it is served to nobody for reason.
		source, reason string
		release        string // what the grant made before the conversion answers
	}{
		{name: "the row as it was converted", source: own(policy.TypeGitHubApp), release: releases},
		{name: "a row with Grace's address", row: graceAddress, source: own(policy.TypeGitHubApp), release: releases},
		{name: "a row with another type", row: otherType, source: own(policy.TypeGitHubApp), release: releases},
		{name: "a row with Grace's address and another type", row: both, source: own(policy.TypeGitHubApp), release: releases},
		{name: "a row with the address and the type of Grace's login", source: own(policy.TypeGitHubApp), release: releases,
			row: func(row *policyrev.CredentialRow) {
				row.StoreID, row.Attributes.Legacy[policy.TagType] = policytest.Source(graceLogin), policy.TypeGoogleLogin
			}},
		{name: "a name two secrets hold", row: both, reason: policy.ReasonNameDuplicated, release: paused,
			store: func(_ *revisionRig, loader *policy.Loader) {
				address := policytest.Source(convertedApp)
				loader.Store = duplicating{Store: loader.Store, id: policytest.ID(convertedApp), sources: []string{address, address + "-second"}}
			}},
		{name: "a name the store does not hold", row: both, reason: policy.ReasonAbsent, release: paused,
			store: func(r *revisionRig, _ *policy.Loader) { r.secrets.Delete(policytest.ID(convertedApp)) }},
		{name: "a stored secret that is no GitHub App", row: both, reason: policy.ReasonCredentialNotGitHubApp, release: paused,
			store: func(r *revisionRig, _ *policy.Loader) { r.retag(convertedApp, policy.TagType, policy.TypeGoogleLogin) }},
		{name: "an App whose key moved to KMS", source: own(policy.TypeGitHubAppKMS), release: ended,
			store: func(r *revisionRig, _ *policy.Loader) {
				r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS)))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, g := redirectRig(t)
			if tc.row != nil {
				alterCredential(t, r, tc.row)
			}
			loader := storeBrokerLoader(t, r, redirectProfiles(t))
			if tc.store != nil {
				tc.store(r, &loader)
			}
			current, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, r.clock)
			if err != nil {
				t.Fatalf("the load over that row: %v", err)
			}
			set, m := current.Get(), r.machineOf(current)

			requireOwnSource(t, set, secondApp, policy.TypeSource(policy.TypeGitHubApp, policytest.Source(secondApp)))
			if login, want := set.Secrets[graceLogin], policy.TypeSource(policy.TypeGoogleLogin, policytest.Source(graceLogin)); login.Source != want {
				t.Errorf("%s is served from %q; want %q: no row of another owner takes it away", graceLogin, login.Source, want)
			}
			if got := releaseOutcome(t, m, g); !strings.Contains(got, tc.release) {
				t.Errorf("the grant made before the conversion answers %q; want %q", got, tc.release)
			}
			if tc.source != "" {
				requireOwnSource(t, set, convertedApp, tc.source)
				if state := askState(t, r, m, "ada@example.com", convertedApp); state != "granted" {
					t.Errorf("a new request of the owner answers %q; want granted", state)
				}
				return
			}
			if secret, served := set.Secrets[convertedApp]; served {
				t.Errorf("%s is served from %q; want it served to nobody", convertedApp, secret.Source)
			}
			if kind, address, signs := set.CredentialSource(convertedApp); signs {
				t.Errorf("an App operation as %s signs with the %s secret at %q; want nothing read", convertedApp, kind, address)
			}
			_, err = set.Evaluate(convertedApp, policy.Requester{Operator: "ada@example.com", Person: true}, policy.Lifetime{})
			if !errors.Is(err, policy.ErrProfileRefused) || !strings.Contains(err.Error(), tc.reason) || !strings.Contains(err.Error(), convertedApp) {
				t.Errorf("a request answers %v; want a refusal that names %s and says %s", err, convertedApp, tc.reason)
			}
		})
	}
}

// TestARedirectedRowFollowsItsOwnNameAcrossAStoreMove: under a second prefix, a row that records
// Grace's address and another type is served from Ada's secret in the new place, as an untouched row is.
func TestARedirectedRowFollowsItsOwnNameAcrossAStoreMove(t *testing.T) {
	t.Parallel()
	const newPrefix = "example/redirect-new/"
	r, _ := redirectRig(t)
	alterCredential(t, r, func(row *policyrev.CredentialRow) {
		row.StoreID, row.Attributes.Legacy[policy.TagType] = policytest.Source(secondApp), policy.TypeGitHubAppKMS
	})
	at := func(name string) string {
		return newPrefix + strings.TrimPrefix(policytest.ID(name), policytest.Prefix)
	}
	moved := memory.New()
	for name, owner := range map[string]string{convertedApp: "ada@example.com", secondApp: graceOwner} {
		stored := policytest.TypeSecret(name, owner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		stored.Name = at(name)
		moved.Put(stored)
	}
	loader := storeBrokerLoader(t, r, generation(t, 3, ""))
	loader.Store, loader.Configuration = moved, policy.Configuration{Prefix: newPrefix}
	source := loader.Policies.(*cedarsource.Source)
	source.Secrets, source.Configuration = moved, loader.Configuration
	current, err := r.raise(loader)
	if err != nil {
		t.Fatalf("the load under %s: %v", newPrefix, err)
	}
	for _, name := range []string{convertedApp, secondApp} {
		requireOwnSource(t, current.Get(), name, policy.TypeSource(policy.TypeGitHubApp, memory.Source(at(name))))
	}
}

// TestARowsNameIsNoOtherSecretsName: a row whose name is no secret's name is matched to none. Written
// with hyphens, the name of Grace's App folds onto the slug her secret is stored under, and a row of
// that name would otherwise sign App operations as her App.
func TestARowsNameIsNoOtherSecretsName(t *testing.T) {
	t.Parallel()
	r, _ := redirectRig(t)
	folded := strings.ReplaceAll(secondApp, "_", "-")
	row := heldRows(t, r).Credentials[0]
	row.Name = folded
	applyPut(t, r, policyrev.Rows{Credentials: []policyrev.CredentialRow{row}})
	set := storeBroker(t, r, redirectProfiles(t)).Get()
	if kind, address, signs := set.CredentialSource(folded); signs {
		t.Errorf("an App operation as %s signs with the %s secret at %q; want nothing read, since no secret has that name", folded, kind, address)
	}
	requireOwnSource(t, set, secondApp, policy.TypeSource(policy.TypeGitHubApp, policytest.Source(secondApp)))
}
