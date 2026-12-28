package policy_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// TestMintsReadsANameAsTheBrokerDoes: a name is a capability's in each spelling the broker takes for the
// same name, and no other name is. The results capability is one whatever the file holds, and any other
// only where the file gives it a dpop block. Of the spellings refused, the capability's own is the one
// that is a name an owner could give a profile, so nobody is refused a name of their own.
//
// Its control is the source mutant policy-capability-exact-name.
func TestMintsReadsANameAsTheBrokerDoes(t *testing.T) {
	t.Parallel()
	const results, deployments = oauthwire.AirlockResultsName, "TEST_MINTED_TOKEN"
	file := policytest.Profiles(t, policytest.KindsFile(`{"name": "`+deployments+`", `+mintedBlock+`}`, readProfile))
	for _, c := range []struct{ name, capability string }{
		{results, results},
		{"dispatch_results_token", results},
		{"Dispatch_Results_Token", results},
		{"DISPATCH-RESULTS-TOKEN", results},
		{results + " ", results},
		{"DISPATCH_RESULTS\u200b_TOKEN", results},
		{deployments, deployments},
		{"test-minted-token", deployments},

		{results + "S", ""},
		{"DISPATCH_RESULTS", ""},
		{"DISPATCH__RESULTS_TOKEN", ""},
		{"dispatch.results.token", ""},
		{"test.minted.token", ""},
		{"GITHUB_READ", ""},
	} {
		if got, want := file.Mints(c.name), c.capability != ""; got != want {
			t.Errorf("under a file that holds %s, Mints(%q) = %t; want %t", deployments, c.name, got, want)
		}
		if got, want := (policy.Profiles{}).Mints(c.name), c.capability == results; got != want {
			t.Errorf("under no file, Mints(%q) = %t; want %t", c.name, got, want)
		}
		if _, err := policy.NameToSlug(c.name); err == nil && c.capability != "" && c.name != c.capability {
			t.Errorf("%q is a name of its own to the secret store, and it is refused as %s", c.name, c.capability)
		}
	}
}

// putProfileLike writes a profile of Ada's App under name, with a copy of each permit her App's own
// profile has. It writes them through the store and not through the checked write path, which refuses a
// capability's name: the row is one that was there before that rule was.
func putProfileLike(t *testing.T, r *revisionRig, name string, ownKind bool) {
	t.Helper()
	rows, put := heldRows(t, r), policyrev.Rows{}
	for _, row := range rows.Profiles {
		if row.Name != convertedApp {
			continue
		}
		row.Name, row.ConvertedDigest, row.ConvertedContent = name, "", ""
		if ownKind {
			kind := proxyrules.Kind{Name: policyrev.PrivateKindName(name), Hosts: []string{"api.github.com"}, Ways: []string{proxyrules.WayMint}}
			private, err := policyrev.EncodePrivateKind(kind)
			if err != nil {
				t.Fatalf("encode the kind of %s: %v", name, err)
			}
			row.ProxyKind, row.PrivateKind = kind.Name, private
		}
		put.Profiles = append(put.Profiles, row)
	}
	from := `Profile::"` + convertedApp + `"`
	for _, row := range rows.Policies {
		if strings.Contains(row.Text, from) {
			row.ID, row.Text = row.ID+"/"+name, strings.ReplaceAll(row.Text, from, `Profile::"`+name+`"`)
			put.Policies = append(put.Policies, row)
		}
	}
	if len(put.Profiles) != 1 || len(put.Policies) == 0 {
		t.Fatalf("the policy store holds %d profiles and %d permits of %s to copy; want one and at least one", len(put.Profiles), len(put.Policies), convertedApp)
	}
	applyPut(t, r, put)
}

// resultsDigest is the entry digest the results grant of this file is made and served under.
var resultsDigest = strings.Repeat("3", 64)

// resultsGrant writes a CI run's grant of the results capability, and answers its placeholder.
func resultsGrant(t *testing.T, r *revisionRig) string {
	t.Helper()
	held, err := placeholder.Mint(placeholder.MintedPrefix(oauthwire.AirlockResultsWord))
	if err != nil {
		t.Fatal(err)
	}
	if err := oauthstore.New(r.st.Pool).CreateResultGrant(t.Context(), oauthstore.MintedGrant{
		ID: uuid.NewString(), PlaceholderSHA256: placeholder.Hash(held),
		Subject: "ci-results@example-org/example-repo", Session: "ci-results:example-org/example-repo/.github/workflows/ci-results.yaml",
		Principal: "ci-results@example-org/example-repo", Scopes: []string{oauthwire.ScopeResults},
		Claims:    oauthwire.Claims{CI: &oauthwire.CIRun{Repository: "example-org/example-repo", CheckRunID: "97"}},
		ExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond), EntryDigest: resultsDigest,
	}); err != nil {
		t.Fatalf("write a grant of the results capability: %v", err)
	}
	return held
}

// TestARowUnderACapabilitysNameServesNobody: a row of the policy store that has a capability's name is
// served to nobody, and the capability keeps its place at the proxy: in the rules of the set and in those
// a broker starts on, its binding is the file's own, and a grant of it from before opens as it did. That
// holds where the file does not name the results capability, where the row spells the name another way,
// and where the row was there and released before the file made its name a capability's.
//
// The row's other side is a profile of the same App under the next name, which is granted from the same
// rows, and one more that the owner writes beside the row, which changes nothing of the capability.
//
// Its controls are the source mutants policy-capability-row-served, policy-capability-binding-dropped and
// policy-capability-exact-name.
func TestARowUnderACapabilitysNameServesNobody(t *testing.T) {
	t.Parallel()
	const (
		ada                        = "ada@example.com"
		results                    = oauthwire.AirlockResultsName
		neighbour, ordinary, later = results + "S", "ORDINARY_TOKEN", "LATER_TOKEN"
	)
	entry := func(name string) string { return `{"name": "` + name + `", ` + mintedBlock + `}` }
	for _, c := range []struct {
		name            string
		row, capability string
		ownKind         bool   // the row is behind a proxy kind of its own
		entry           string // the capability's entry in the file, "" where the file has none
	}{
		{"the results capability's name", results, results, true, entry(results)},
		{"the same name, which the file does not hold", results, results, false, ""},
		{"another spelling of it", "dispatch_results_token", results, true, entry(results)},
		{"a name the file makes a capability's after the row was written", later, later, false, entry(later)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, _ := redirectRig(t)
			putProfileLike(t, r, c.row, c.ownKind)
			putProfileLike(t, r, neighbour, false)
			var before *heldGrant
			if c.row == later {
				m := r.machineOf(storeBroker(t, r, redirectProfiles(t)))
				enrollment, key := ciphertest.InsertSession(t, r.st.Pool, ada)
				request, err := m.Create(t.Context(), ciphertest.Principal(t, m, enrollment), r.signed(m, key, later), "")
				if err != nil || request.GrantID == nil {
					t.Fatalf("Create(%s) before the name was a capability's = %+v, %v; want a grant at once", later, request, err)
				}
				before = &heldGrant{id: *request.GrantID, enrollment: enrollment}
				if got := releaseOutcome(t, m, *before); got != "policy passed" {
					t.Fatalf("the release of %s before the name was a capability's = %q; the test rests on the row serving until then", later, got)
				}
			}
			presented := resultsGrant(t, r)

			file := generation(t, 3, c.entry)
			current := storeBroker(t, r, file)
			m := r.machineOf(current)
			m.Minted = []requests.MintedKind{{Name: results, Word: oauthwire.AirlockResultsWord,
				Grants: oauthstore.New(r.st.Pool).ResultGrants(), Entry: func(*policy.Set) (string, bool) { return resultsDigest, true }}}
			requireCapability := func(when string) {
				t.Helper()
				set := current.Get()
				if secret, served := set.Secrets[c.row]; served {
					t.Errorf("%s, %s is served from %q; want it served to nobody", when, c.row, secret.Source)
				}
				_, err := set.Evaluate(c.row, policy.Requester{Operator: ada, Person: true}, policy.Lifetime{})
				if !errors.Is(err, policy.ErrProfileRefused) || !strings.Contains(err.Error(), policy.ReasonProfileMinted) {
					t.Errorf("%s, a request for %s is answered %v; want a refusal that says %s", when, c.row, err, policy.ReasonProfileMinted)
				}
				if state := askState(t, r, m, ada, c.row); state != "unserved" && !strings.HasPrefix(state, "refused: ") {
					t.Errorf("%s, the App's own owner asks for %s and is answered %q; want no grant", when, c.row, state)
				}
				want := file.FileRules().Lookup(c.capability)
				started, stored := file.RulesWith(heldRows(t, r))
				for where, rules := range map[string]proxyrules.Rules{"the set": set.ProxyRules(), "a start": started} {
					if got := rules.Lookup(c.capability); !reflect.DeepEqual(got, want) {
						t.Errorf("%s, %s binds %s to %+v; want the file's own binding %+v", when, where, c.capability, got, want)
					}
					if kind := rules.Kind(policyrev.PrivateKindName(c.row)); kind != nil {
						t.Errorf("%s, %s holds the row's own kind %+v; want none, since nothing is served behind it", when, where, kind)
					}
				}
				if slices.Contains(stored, c.row) {
					t.Errorf("%s, a start counts %s among the stored profiles it needs a proxy for: %v", when, c.row, stored)
				}
				if conn, err := m.AirlockConnection(t.Context(), presented); err != nil || !conn.Minted || len(conn.Names) != 1 || conn.Names[results].Slots[requests.SlotValue] != presented {
					t.Errorf("%s, the capability's grant from before opens as %+v, %v; want it live, with its own placeholder", when, conn, err)
				}
			}

			requireCapability("at the start")
			if state := askState(t, r, m, ada, neighbour); state != "granted" {
				t.Errorf("%s, a profile of the same App from the same rows, is answered %q; want granted", neighbour, state)
			}
			if before != nil {
				if got := releaseOutcome(t, m, *before); !strings.HasPrefix(got, "ended: ") {
					t.Errorf("the grant of %s from before answers %q; want it to release nothing", later, got)
				}
			}

			putProfileLike(t, r, ordinary, false)
			mustRefresh(t, current)
			if state := askState(t, r, m, ada, ordinary); state != "granted" {
				t.Errorf("%s, which the owner wrote beside the row, is answered %q; want granted", ordinary, state)
			}
			requireCapability("after the owner's change of another profile")
		})
	}
}
