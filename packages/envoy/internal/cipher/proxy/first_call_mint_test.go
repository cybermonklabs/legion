// packages/envoy/internal/cipher/proxy/first_call_mint_test.go
//
// A grant of a GitHub profile that names repositories is minted for its first call and not for its
// release, driven through the rig's real proxy over a real requests.Machine and the production
// minter (newProfileRig). GitHub says whether an installation reaches a repository only to a token
// request, so that request is also where a repository out of reach is refused.
package proxy

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// revokesAsked is how many tokens the stand-in the minter reaches was asked to revoke.
func (pr *profileRig) revokesAsked() int {
	revokes := 0
	for _, seen := range pr.minting.Requests() {
		if seen.Method == http.MethodDelete && seen.Path == "/installation/token" {
			revokes++
		}
	}
	return revokes
}

// givesBack has pr's broker give a token it hands to nobody back to the stand-in that minted it, as
// cmd/cipherd wires one.
func (pr *profileRig) givesBack() {
	app := secrets.GitHubApp{Base: pr.minting.URL()}
	pr.grants.machine.Load().GiveBacks = map[string]requests.GiveBack{policy.TypeGitHubApp: app.GiveBack}
}

// TestAReleaseMintsNothingAndTheFirstCallMintsOnce: the release of a profile that names
// repositories asks GitHub for no token, in either value form. The grant's first call asks for one
// token of each installation of the profile, right after the release or more than a minute later,
// the next call asks for none, and nothing is revoked: the token of the first call still reads its
// repository at GitHub.
//
// The negative control: let the release mint for its provider check, and the count at the release
// is not zero.
func TestAReleaseMintsNothingAndTheFirstCallMintsOnce(t *testing.T) {
	bothAccounts := policytest.KindsFileOf(profileKindsJSON, `{"name": "`+profileName+`", "source": "`+profileSource+`", "github": {"accounts": ["acme", "ada"],
		"repositories": ["acme/proofs", "ada/proofs"], "permissions": `+readOnly+`}, "allow": `+scopeAllow+`}`)
	for _, form := range []struct {
		name, file, target, slot string
		// mints is one token request for each installation of the profile, or of its target.
		mints int
	}{
		{"installations", bothAccounts, "", requests.GitHubSlot("ada"), 2},
		{"token", readProfile(githubname.ValueToken, readOnly, scopeAllow), profileTarget, requests.SlotValue, 1},
	} {
		for _, wait := range []time.Duration{0, 2 * time.Minute} {
			t.Run(form.name+", first call after "+wait.String(), func(t *testing.T) {
				fake := clocktest.New(time.Now())
				pr := newProfileRig(t, form.file, readWorld(), Options{Clock: fake})
				pr.givesBack()
				_, released := pr.grant(t, profileName, form.target)
				if minted := pr.mintsAsked(t); len(minted) != 0 {
					t.Fatalf("the release asked GitHub for %d tokens: %+v; want none", len(minted), minted)
				}
				fake.Set(fake.Now().Add(wait))
				if minted := pr.mintsAsked(t); len(minted) != 0 {
					t.Fatalf("GitHub was asked for %d tokens before the first call; want none", len(minted))
				}

				client := pr.client(released.ProxyPassword)
				for _, call := range []string{"first", "second"} {
					answer, body := pr.get(client, "https://"+boundHost+profileRepository, "Authorization", "Bearer "+released.Names[profileName].Slots[form.slot])
					if answer.StatusCode != http.StatusOK {
						t.Fatalf("the %s call = %d %s; want 200", call, answer.StatusCode, body)
					}
					if minted := pr.mintsAsked(t); len(minted) != form.mints {
						t.Fatalf("after the %s call GitHub was asked for %d tokens: %+v; want %d", call, len(minted), minted, form.mints)
					}
				}
				if status := pr.reaches(t, carriedToken(t, pr.upstream(0)[0]), profileRepository); status != http.StatusOK || pr.revokesAsked() != 0 {
					t.Fatalf("the first call's token reads its repository at GitHub with %d after %d revokes; want 200 and none", status, pr.revokesAsked())
				}
			})
		}
	}
}

// TestARepositoryOutOfReachIsRefusedAtTheGrantsCalls: a grant that nobody was asked about, of a
// repository the App's installation does not reach, is released: the session gets its placeholder,
// the release writes its grant.used row, and GitHub is asked for no token. The first call is where
// GitHub refuses the token, so that call is answered 403 PROFILE_MINT_REFUSED naming the
// repository, and reaches no service. The refusal is not kept: the next call asks GitHub again.
func TestARepositoryOutOfReachIsRefusedAtTheGrantsCalls(t *testing.T) {
	const missing = "missing"
	world := readWorld()
	world.github.Answer = proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefusedRepository, Repository: missing}
	pr := newProfileRig(t, readProfile("", readOnly, scopeAllow), world, Options{})
	pr.givesBack()
	grantID, released := pr.grant(t, profileName, "https://github.com/ada/"+missing)
	var uses int
	if err := pr.st.Pool.QueryRow(t.Context(), `select count(*) from audit where kind = 'grant.used' and grant_id = $1`, grantID).Scan(&uses); err != nil {
		t.Fatalf("count the releases of grant %s: %v", grantID, err)
	}
	if minted := pr.mintsAsked(t); len(minted) != 0 || uses != 1 {
		t.Fatalf("the release asked GitHub for %d tokens and wrote %d grant.used rows; want none and one", len(minted), uses)
	}

	placeholder := placeholderOf(t, released, profileName, requests.GitHubSlot("ada"))
	client := pr.client(released.ProxyPassword)
	for asked := 1; asked <= 2; asked++ {
		answer, body := pr.get(client, "https://"+boundHost+"/repos/ada/"+missing, "Authorization", "Bearer "+placeholder)
		if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "("+missing+")") {
			t.Fatalf("call %d = %d %s; want 403 naming the repository %s", asked, answer.StatusCode, body, missing)
		}
		if refusals := pr.logs.refusals(); len(refusals) != asked || refusals[asked-1].fields["code"] != codeProfileMintRefused {
			t.Fatalf("call %d recorded the refusals %+v; want one for each call, coded %s", asked, refusals, codeProfileMintRefused)
		}
		if minted := pr.mintsAsked(t); len(minted) != asked {
			t.Fatalf("after call %d GitHub was asked for %d tokens; want one for each call", asked, len(minted))
		}
	}
	if sent := pr.upstream(0); len(sent) != 0 || pr.revokesAsked() != 0 {
		t.Fatalf("the service was sent %d calls and GitHub %d revokes; want none", len(sent), pr.revokesAsked())
	}
}
