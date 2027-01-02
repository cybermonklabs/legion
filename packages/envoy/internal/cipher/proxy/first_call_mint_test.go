// packages/envoy/internal/cipher/proxy/first_call_mint_test.go
//
// A grant of a GitHub profile that names repositories is minted for its first call and not for its
// release, driven through the rig's real proxy over a real requests.Machine and the production
// minter (newProfileRig). GitHub says whether an installation reaches a repository only to a token
// request, so that request is also where a repository out of reach is refused.
package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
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

// TestAReleaseMintsNothingAndTheFirstCallMintsOnce: the release of a profile that names
// repositories asks GitHub for no token, in either value form. The grant's first call asks for one
// token of each installation of the profile, right after the release or more than a minute later,
// and the next call asks for none: the token of the first call still reads its repository at GitHub.
// That nothing is revoked, after either wait, is
// TestAGrantOfNamedRepositoriesMintsAtItsFirstCallAndRevokesNothing's (requests), which waits for the
// give-backs a broker has started before it counts them.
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
				registry := metrics.New()
				pr := newProfileRig(t, form.file, readWorld(), Options{Clock: fake, ValueEntries: NewValueEntries(registry)})
				grantID, released := pr.grant(t, profileName, form.target)
				if n := valueEntriesOf(t, registry); n != 0 || heldEntry(pr.proxy, grantID) != nil {
					t.Fatalf("the session's release left a proxy cache entry or a gauge of %d; want no entry and gauge 0", n)
				}
				if minted := pr.mintsAsked(t); len(minted) != 0 {
					t.Fatalf("the release asked GitHub for %d tokens: %+v; want none", len(minted), minted)
				}
				fake.Set(fake.Now().Add(wait))
				if n := valueEntriesOf(t, registry); n != 0 || heldEntry(pr.proxy, grantID) != nil {
					t.Fatalf("waiting %s before the first call left a proxy cache entry or a gauge of %d; want no entry and gauge 0", wait, n)
				}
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
					if n := valueEntriesOf(t, registry); n != 1 || heldEntry(pr.proxy, grantID) == nil {
						t.Fatalf("the %s call left a gauge of %d; want one held proxy cache entry and gauge 1", call, n)
					}
				}
				if status := pr.reaches(t, carriedToken(t, pr.upstream(0)[0]), profileRepository); status != http.StatusOK {
					t.Fatalf("the first call's token reads its repository at GitHub with %d after the second; want 200", status)
				}
			})
		}
	}
}

// TestARepositoryOutOfReachIsRefusedAtTheGrantsCalls: a grant that nobody was asked about, of a
// repository the App's installation does not reach, is released: the session gets its placeholder,
// the release writes its grant.used row, and GitHub is asked for no token. The first call is where
// GitHub refuses the token, so that call is answered 403 PROFILE_MINT_REFUSED naming the
// repository, reaches no service and writes no grant.used row. The refusal is not kept: the next
// call asks GitHub again.
func TestARepositoryOutOfReachIsRefusedAtTheGrantsCalls(t *testing.T) {
	const missing = "missing"
	world := readWorld()
	world.github.Answer = proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefusedRepository, Repository: missing}
	pr := newProfileRig(t, readProfile("", readOnly, scopeAllow), world, Options{})
	grantID, released := pr.grant(t, profileName, "https://github.com/ada/"+missing)
	if minted, uses := pr.mintsAsked(t), grantUsed(t, pr.st, grantID); len(minted) != 0 || uses != 1 {
		t.Fatalf("the release asked GitHub for %d tokens and wrote %d grant.used rows; want none and one", len(minted), uses)
	}

	placeholder := placeholderOf(t, released, profileName, requests.GitHubSlot("ada"))
	client := pr.client(released.ProxyPassword)
	for asked := 1; asked <= 2; asked++ {
		answer, body := pr.get(client, "https://"+boundHost+"/repos/ada/"+missing, "Authorization", "Bearer "+placeholder)
		if code := answer.Header.Get(codeHeader); answer.StatusCode != http.StatusForbidden || code != codeProfileMintRefused || !strings.Contains(body, "("+missing+")") {
			t.Fatalf("call %d = %d %s %s; want 403 %s naming the repository %s", asked, answer.StatusCode, code, body, codeProfileMintRefused, missing)
		}
		if refusals := pr.logs.refusals(); len(refusals) != asked || refusals[asked-1].fields["code"] != codeProfileMintRefused {
			t.Fatalf("call %d recorded the refusals %+v; want one for each call, coded %s", asked, refusals, codeProfileMintRefused)
		}
		if minted := pr.mintsAsked(t); len(minted) != asked {
			t.Fatalf("after call %d GitHub was asked for %d tokens; want one for each call", asked, len(minted))
		}
	}
	if revokes := pr.revokesAsked(); revokes != 0 {
		t.Errorf("GitHub was asked to revoke %d tokens; want none from two refused mints", revokes)
	}
	if sent, uses := pr.upstream(0), grantUsed(t, pr.st, grantID); len(sent) != 0 || uses != 1 {
		t.Fatalf("the service was sent %d calls and the grant has %d grant.used rows; want none and the release's one", len(sent), uses)
	}
}

// TestOneNameOrAccountOutOfReachRefusesTheWholeGrant: a grant is minted for whole, so where GitHub
// refuses the token of one of its accounts or of one of its names, each call of the grant is
// answered that refusal, also a call for the account or the name in reach. Each call mints the
// token in reach again and gives it back, so no token of a refused grant stays live.
func TestOneNameOrAccountOutOfReachRefusesTheWholeGrant(t *testing.T) {
	const missing, second, secondSource = "missing", "GITHUB_SECOND", "SECOND_APP"
	profile := func(name, source, accounts, repositories string) string {
		return `{"name": "` + name + `", "source": "` + source + `", "github": {"accounts": [` + accounts + `], "repositories": [` + repositories + `], "permissions": ` + readOnly + `}, "allow": ` + scopeAllow + `}`
	}
	for _, row := range []struct {
		name            string
		names, profiles []string
	}{
		{"an account of one name", []string{profileName}, []string{profile(profileName, profileSource, `"acme", "ada"`, `"acme/proofs", "ada/`+missing+`"`)}},
		{"one of two names", []string{profileName, second}, []string{
			profile(profileName, profileSource, `"acme"`, `"acme/proofs"`), profile(second, secondSource, `"ada"`, `"ada/`+missing+`"`),
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			world := readWorld()
			world.stored = append(world.stored, profiledSource(secondSource, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
			world.github.Answer = proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefusedRepository, Repository: missing}
			pr := newProfileRig(t, policytest.KindsFileOf(profileKindsJSON, row.profiles...), world, Options{GitHubAPIHost: boundHost})
			_, released := pr.grantNames(t, pr.enrollmentID, pr.key, row.names, "", nil)
			if minted := pr.mintsAsked(t); len(minted) != 0 {
				t.Fatalf("the release asked GitHub for %d tokens; want none", len(minted))
			}
			client, inReach := pr.client(released.ProxyPassword), released.Names[profileName].Slots[requests.GitHubSlot("acme")]
			for call := 1; call <= 2; call++ {
				answer, body := pr.get(client, "https://"+boundHost+"/repos/acme/proofs", "Authorization", "Bearer "+inReach)
				if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != codeProfileMintRefused || !strings.Contains(body, "("+missing+")") {
					t.Fatalf("call %d for what is in reach = %d %s; want 403 %s naming %s", call, answer.StatusCode, body, codeProfileMintRefused, missing)
				}
				if minted := pr.mintsAsked(t); len(minted) != 2*call {
					t.Fatalf("after call %d GitHub was asked for %d tokens: %+v; want two for each call", call, len(minted), minted)
				}
				testwait.Until(t, "each token minted for a refused call to be given back", func() (int, bool) {
					revokes := pr.revokesAsked()
					return revokes, revokes == call
				})
			}
			if sent := pr.upstream(0); len(sent) != 0 {
				t.Errorf("the service was sent %d calls; want none", len(sent))
			}
		})
	}
}

func TestAFirstAcquisitionGivesBackItsMintWhenTheGrantEnds(t *testing.T) {
	registry := metrics.New()
	fake := clocktest.New(time.Now())
	pr := newProfileRig(t, readProfile(githubname.ValueInstallations, readOnly, scopeAllow), readWorld(), Options{
		Clock: fake, ValueEntries: NewValueEntries(registry),
	})
	grantID, released := pr.grant(t, profileName, profileTarget)
	m := pr.grants.machine.Load()
	mintedToken := make(chan string, 1)
	resumeMint := make(chan struct{})
	resume := sync.OnceFunc(func() { close(resumeMint) })
	defer resume()
	minter := m.Minters[policy.TypeGitHubApp]
	mint := minter.Mint
	minter.Mint = func(ctx context.Context, req secrets.MintRequest) (secrets.Minted, error) {
		minted, err := mint(ctx, req)
		if err != nil {
			return minted, err
		}
		var installations secrets.GitHubInstallationsRelease
		if err := json.Unmarshal([]byte(minted.Value), &installations); err != nil {
			return minted, err
		}
		mintedToken <- installations.Installations["ada"].Token
		<-resumeMint
		return minted, nil
	}
	m.Minters[policy.TypeGitHubApp] = minter

	held := placeholderOf(t, released, profileName, requests.GitHubSlot("ada"))
	call := startHeld(pr.rig, pr.client(released.ProxyPassword), profileRepository, "Authorization", "Bearer "+held)
	defer call.cancel()
	token := testwait.Receive(t, "GitHub to mint before the grant ends", mintedToken)
	if status := pr.reaches(t, token, profileRepository); status != http.StatusOK {
		t.Fatalf("the token before the grant ended read its repository with %d; want 200", status)
	}
	if err := m.RevokeGrant(t.Context(), grantID, pr.enrollmentID, nil); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	resume()

	got := testwait.Receive(t, "the first proxy call after the grant ends", call.done)
	if got.err != nil {
		t.Fatalf("the first call failed before reading a refusal: %v", got.err)
	}
	refusedEnded(t, "the first call whose grant ended after minting", got.answer, got.body, "")
	deleteStatus := testwait.Until(t, "GitHub to answer DELETE /installation/token for the abandoned mint", func() (int, bool) {
		for _, call := range pr.stand.Calls() {
			if call.Method == http.MethodDelete && call.Path == "/installation/token" {
				return call.Status, true
			}
		}
		return 0, false
	})
	if deleteStatus != http.StatusNoContent {
		t.Errorf("GitHub answered the give-back with %d; want 204", deleteStatus)
	}
	if mints, revokes := len(pr.mintsAsked(t)), pr.revokesAsked(); mints != 1 || revokes != 1 {
		t.Errorf("the abandoned acquisition sent %d token requests and %d DELETE /installation/token requests; want one each", mints, revokes)
	}
	if status := pr.reaches(t, token, profileRepository); status != http.StatusUnauthorized {
		t.Errorf("the abandoned acquisition's token read its repository with %d after give-back; want 401", status)
	}
	if uses, sent, entries := grantUsed(t, pr.st, grantID), len(pr.upstream(0)), valueEntriesOf(t, registry); uses != 1 || sent != 0 || entries != 0 {
		t.Errorf("the abandoned acquisition left %d grant.used rows, %d upstream calls and %d counted cache entries; want the metadata release's one row and zeros", uses, sent, entries)
	}
	answer, body := connectWith(t, pr.rig, released.ProxyPassword)
	refusedEnded(t, "a CONNECT after the abandoned acquisition", answer, body, "")
}
