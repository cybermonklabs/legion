package requests

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requestTypeSecret is a type secret of the fixture's operator holding a value its type's decoder
// reads (policytest.TypeValue), which the policy serves.
func requestTypeSecret(name, secretType, tier, maxGrant string) memory.Secret {
	secret := policytest.TypeSecret(name, fixtureOperator, tier, secretType, policytest.TypeValue(secretType))
	if maxGrant != "" {
		secret.Tags[policy.TagMaxGrant] = maxGrant
	}
	return secret
}

// TestAMalformedMintedSourceIsNamedAndReleasesNothing: a frozen source that opens with mint: but
// names no type or no store source, which no policy built, is refused as malformed rather than as a
// type the broker has no minter for, and releases nothing.
func TestAMalformedMintedSourceIsNamedAndReleasesNothing(t *testing.T) {
	t.Parallel()
	machine, _, _, _ := newFixture(t)
	for _, source := range []string{"mint:github-app", "mint::" + policytest.ID("X")} {
		value, _, err := machine.release(t.Context(), requestedSecret{name: "X", source: source}, policy.Secret{})
		if !errors.Is(err, policy.ErrTypeSourceMalformed) || value.Value != "" {
			t.Fatalf("release(%q) = %q, %v; want ErrTypeSourceMalformed and no value", source, value.Value, err)
		}
	}
}

func TestAgentTypeSecretIsGrantedAtOnceAndMintsForEachRelease(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newAppFixture(t, "GITHUB_APP_KEY")
	retag(t, machine, requestTypeSecret("GITHUB_APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	calls := 0
	machine.Minters = map[string]Minter{
		policy.TypeGitHubApp: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			calls++
			return secrets.Minted{Value: "minted-token-" + string(rune('0'+calls))}, nil
		},
	}

	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read App key", "GITHUB_APP_KEY"), "")
	if err != nil || request.State != "granted" || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want automatic grant", request, err)
	}
	for want := 1; want <= 2; want++ {
		release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
		if err != nil || release.Values["GITHUB_APP_KEY"] != "minted-token-"+string(rune('0'+want)) {
			t.Fatalf("Values call %d = %v, %v; want a fresh minted token", want, release.Values, err)
		}
	}
	if calls != 2 {
		t.Fatalf("minter calls = %d, want 2", calls)
	}
}

// TestAGitHubAppReleaseMintsForTheOwnersThePolicyServesNow: the minter gets the scope the current
// policy serves for the name, its profile's accounts, not a list the request was decided under,
// so a github-owners tag narrowed after a grant past the profile's accounts holds at the grant's
// next release: the profile no longer fits its source, and the grant mints nothing.
func TestAGitHubAppReleaseMintsForTheOwnersThePolicyServesNow(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newAppFixture(t, "APP_KEY")
	secret := requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierAgent, "")
	retag(t, machine, secret)
	var got []string
	calls := 0
	machine.Minters = map[string]Minter{
		policy.TypeGitHubApp: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			calls++
			if req.GitHub != nil {
				got = req.GitHub.Accounts
			}
			return secrets.Minted{Value: "minted"}, nil
		},
	}
	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read App key", "APP_KEY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v", request, err)
	}
	if _, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); err != nil {
		t.Fatalf("Values: %v", err)
	}
	if want := strings.Fields(policytest.FixtureGitHubOwners); !slices.Equal(got, want) {
		t.Fatalf("the minter's scope accounts = %v, want the profile's, %v", got, want)
	}
	narrowed := secret
	narrowed.Tags = maps.Clone(secret.Tags)
	narrowed.Tags[policy.TagGitHubOwners] = "ada"
	retag(t, machine, narrowed)
	if release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil || calls != 1 {
		t.Fatalf("Values after narrowing github-owners past the profile's accounts = %v, %v after %d mints; want ErrGrantNotLive and no second mint", release.Values, err, calls)
	}
}

func TestHumanTypeSecretWaitsForApprovalThenMints(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, approver := newFixture(t)
	retag(t, machine, requestTypeSecret("GOOGLE_LOGIN_KEY", policy.TypeGoogleLogin, policy.TierHuman, ""))
	machine.Minters = map[string]Minter{
		policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			return secrets.Minted{Value: "access-token"}, nil
		},
	}

	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read login", "GOOGLE_LOGIN_KEY"), "")
	if err != nil || request.State != "pending" || request.RecordID == nil {
		t.Fatalf("Create = %+v, %v; want pending request", request, err)
	}
	decision, err := machine.ApplyDecision(t.Context(), *request.RecordID, true, approver)
	if err != nil || decision.GrantID == "" {
		t.Fatalf("ApplyDecision = %+v, %v; want grant", decision, err)
	}
	release, err := machine.Values(t.Context(), decision.GrantID, enrollmentID, ReleaseCall{})
	if err != nil || release.Values["GOOGLE_LOGIN_KEY"] != "access-token" {
		t.Fatalf("Values = %v, %v; want minted token", release.Values, err)
	}
}

func TestMaxGrantRequiresATTLNoLongerThanTheTag(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newFixture(t)
	retag(t, machine, requestTypeSecret("LIMITED_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, "1h"))

	for name, compact := range map[string]string{
		"no TTL":    signRequest(t, machine, key, "read limited login", "LIMITED_LOGIN"),
		"two hours": signRequestFor(t, machine, key, 2*60*60, "LIMITED_LOGIN"),
	} {
		request, err := machine.Create(t.Context(), enrollmentID, compact, "")
		if !errors.Is(err, ErrGrantRequiresLifetime) || !strings.Contains(err.Error(), "LIMITED_LOGIN") || !strings.Contains(err.Error(), "1h") {
			t.Fatalf("Create(%s) = %+v, %v; want ErrGrantRequiresLifetime naming the secret and cap", name, request, err)
		}
	}
	var requests int
	if err := machine.Store.Pool.QueryRow(t.Context(), `select count(*) from requests`).Scan(&requests); err != nil {
		t.Fatal(err)
	}
	if requests != 0 {
		t.Fatalf("invalid max-grant requests wrote %d rows, want 0", requests)
	}
}

func TestMaxGrantAcceptsALifetimeAtTheTag(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newFixture(t)
	retag(t, machine, requestTypeSecret("LIMITED_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, "1h"))
	request, err := machine.Create(t.Context(), enrollmentID, signRequestFor(t, machine, key, 60*60, "LIMITED_LOGIN"), "")
	if err != nil || request.State != "granted" || request.GrantID == nil {
		t.Fatalf("Create(1h) = %+v, %v; want a grant", request, err)
	}
}

// TestPlainToTypeRetagEndsTheGrant: a stored value retagged to a type is served from another
// source, which ends a grant of it at its next release, and the session asks again. The type is a
// google-login one, which the policy serves by its own name with no profile, so the retag alone
// moves the name.
func TestPlainToTypeRetagEndsTheGrant(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newFixture(t)
	// A stored value the google-login decoder reads, so the retag below is served as that type and
	// moves the grant's source, rather than refused for its value (policy.ReasonValueMalformed).
	plain := policytest.Secret("PLAIN_TO_TYPE", fixtureOperator, policy.TierAgent, policytest.TypeValue(policy.TypeGoogleLogin))
	retag(t, machine, plain)
	calls := 0
	machine.Minters = map[string]Minter{
		policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			calls++
			return secrets.Minted{Value: "minted"}, nil
		},
	}
	first, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read", "PLAIN_TO_TYPE"), "")
	if err != nil || first.GrantID == nil {
		t.Fatalf("Create = %+v, %v", first, err)
	}
	typed := plain
	typed.Tags = maps.Clone(plain.Tags)
	typed.Tags[policy.TagType] = policy.TypeGoogleLogin
	retag(t, machine, typed)
	if release, err := machine.Values(t.Context(), *first.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil || calls != 0 {
		t.Fatalf("Values after plain-to-type retag = %v, %v after %d mints; want ErrGrantNotLive", release.Values, err, calls)
	}
	next, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read again", "PLAIN_TO_TYPE"), "")
	if err != nil || next.ID == first.ID {
		t.Fatalf("second Create = %+v, %v; want a new request", next, err)
	}
}

func TestDeletedTypeSecretStopsReleasing(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newFixture(t)
	retag(t, machine, requestTypeSecret("DELETE_TYPE_KEY", policy.TypeGoogleLogin, policy.TierAgent, ""))
	calls := 0
	machine.Minters = map[string]Minter{
		policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			calls++
			return secrets.Minted{Value: "access-token"}, nil
		},
	}
	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read login", "DELETE_TYPE_KEY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v", request, err)
	}
	fixtureStore(machine).Delete(policytest.ID("DELETE_TYPE_KEY"))
	if release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrSecretNotInStore) || release.Values != nil || calls != 0 {
		t.Fatalf("Values after delete = %v, %v after %d minter calls; want ErrSecretNotInStore and no release", release.Values, err, calls)
	}
}

// TestTypeRetagEndsTheGrantAndPreventsReuse: a type secret whose type is cleared or changed is
// served from another source, so a grant of it ends at its next release and a new request is not
// answered by that grant. The secret is a google-login one, served by its own name with no profile,
// so the retag alone moves it.
func TestTypeRetagEndsTheGrantAndPreventsReuse(t *testing.T) {
	t.Parallel()
	for name, replacement := range map[string]func(memory.Secret) memory.Secret{
		"cleared": func(secret memory.Secret) memory.Secret {
			secret.Tags = maps.Clone(secret.Tags)
			delete(secret.Tags, policy.TagType)
			return secret
		},
		"changed": func(secret memory.Secret) memory.Secret {
			secret.Tags = maps.Clone(secret.Tags)
			secret.Tags[policy.TagType] = policy.TypeAzureLogin
			// The value the new type's decoder reads, so the policy serves the secret as that
			// type rather than refusing it for its value (policy.ReasonValueMalformed).
			secret.Value = policytest.TypeValue(policy.TypeAzureLogin)
			return secret
		},
	} {
		t.Run(name, func(t *testing.T) {
			machine, enrollmentID, key, _ := newFixture(t)
			secret := requestTypeSecret("RETAG_TYPE_KEY", policy.TypeGoogleLogin, policy.TierAgent, "")
			retag(t, machine, secret)
			calls := 0
			machine.Minters = map[string]Minter{
				policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
					calls++
					return secrets.Minted{Value: "access-token"}, nil
				},
				policy.TypeAzureLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
					calls++
					return secrets.Minted{Value: "federated-token"}, nil
				},
			}
			first, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read App key", "RETAG_TYPE_KEY"), "")
			if err != nil || first.GrantID == nil {
				t.Fatalf("first Create = %+v, %v", first, err)
			}
			retag(t, machine, replacement(secret))
			if release, err := machine.Values(t.Context(), *first.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil || calls != 0 {
				t.Fatalf("old Values = %v, %v after %d minter calls; want ErrGrantNotLive and no stored value", release.Values, err, calls)
			}
			next, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read again", "RETAG_TYPE_KEY"), "")
			if err != nil || next.ID == first.ID {
				t.Fatalf("second Create = %+v, %v; want a new request", next, err)
			}
		})
	}
}

func TestTypeSecretWithoutAMinterDoesNotReleaseItsStoredValue(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newAppFixture(t, "NO_MINTER_KEY")
	retag(t, machine, requestTypeSecret("NO_MINTER_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read App key", "NO_MINTER_KEY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v", request, err)
	}
	if release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); release.Values != nil || err == nil || !strings.Contains(err.Error(), "no token minter") {
		t.Fatalf("Values = %v, %v; want no-minter error and no stored value", release.Values, err)
	}
}

// TestEveryTypeSecretReleasesItsMintedValueAndNeverItsStoredOne: for each type the policy serves
// (policy.Types), an approved grant of a secret of that type releases what the type's minter
// mints, and the value the store holds appears nowhere in the release; with no minter for the
// type, it releases nothing at all. A type secret is served as its type and never as the stored
// secret it also is. Each is human-tier and asked for an hour, the grant every type allows: an
// Azure login is released only on a person's approval, and a Google service account's grant is
// an hour at most.
func TestEveryTypeSecretReleasesItsMintedValueAndNeverItsStoredOne(t *testing.T) {
	t.Parallel()
	for _, secretType := range policy.Types {
		t.Run(secretType, func(t *testing.T) {
			const name = "TYPED_KEY"
			var apps []string
			if policy.ServesGitHubTokens(secretType) {
				apps = []string{name}
			}
			machine, enrollmentID, key, approver := newAppFixture(t, apps...)
			retag(t, machine, requestTypeSecret(name, secretType, policy.TierHuman, ""))
			stored := policytest.TypeValue(secretType)
			minted := "minted-" + secretType + "-token"
			request, err := machine.Create(t.Context(), enrollmentID, signRequestFor(t, machine, key, 60*60, name), "")
			if err != nil || request.RecordID == nil {
				t.Fatalf("Create(%s) = %+v, %v; want a request waiting on its person", secretType, request, err)
			}
			decision, err := machine.ApplyDecision(t.Context(), *request.RecordID, true, approver)
			if err != nil || decision.GrantID == "" {
				t.Fatalf("ApplyDecision(%s) = %+v, %v; want a grant", secretType, decision, err)
			}
			if release, err := machine.Values(t.Context(), decision.GrantID, enrollmentID, ReleaseCall{}); err == nil || release.Values != nil {
				t.Fatalf("Values with no %s minter = %v, %v; want an error and nothing released", secretType, release.Values, err)
			}
			machine.Minters = map[string]Minter{secretType: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
				return secrets.Minted{Value: minted}, nil
			}}
			release, err := machine.Values(t.Context(), decision.GrantID, enrollmentID, ReleaseCall{})
			if err != nil || release.Values[name] != minted {
				t.Fatalf("Values of a %s secret = %v, %v; want the minted %q", secretType, release.Values, err, minted)
			}
			for got, value := range release.Values {
				if strings.Contains(value, stored) {
					t.Fatalf("the release of a %s secret carries its stored value under %s", secretType, got)
				}
			}
		})
	}
}

// TestAMaxGrantAddedLaterBoundsLiveGrantsAndPendingApprovals: a max-grant tag set after a grant
// was made, or after a request started waiting, holds them to it as Create holds a new request:
// the grant that lasts until its session ends releases nothing more, and the waiting request is
// no one's to approve, so neither outlives the bound the owner has just set.
func TestAMaxGrantAddedLaterBoundsLiveGrantsAndPendingApprovals(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, approver := newFixture(t)
	machine.Minters = map[string]Minter{
		policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			return secrets.Minted{Value: "access-token"}, nil
		},
	}
	retag(t, machine,
		requestTypeSecret("AGENT_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, ""),
		requestTypeSecret("HUMAN_LOGIN", policy.TypeGoogleLogin, policy.TierHuman, ""),
	)
	granted, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read login", "AGENT_LOGIN"), "")
	if err != nil || granted.GrantID == nil {
		t.Fatalf("Create(AGENT_LOGIN) = %+v, %v; want an automatic grant", granted, err)
	}
	pending, err := machine.Create(t.Context(), enrollmentID, signRequestFor(t, machine, key, 2*60*60, "HUMAN_LOGIN"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create(HUMAN_LOGIN, 2h) = %+v, %v; want pending", pending, err)
	}

	retag(t, machine,
		requestTypeSecret("AGENT_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, "1h"),
		requestTypeSecret("HUMAN_LOGIN", policy.TypeGoogleLogin, policy.TierHuman, "1h"),
	)
	if release, err := machine.Values(t.Context(), *granted.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || !errors.Is(err, ErrGrantRequiresLifetime) || release.Values != nil {
		t.Fatalf("Values after max-grant 1h = %v, %v; want ErrGrantNotLive naming the max grant", release.Values, err)
	}
	if decision, err := machine.ApplyDecision(t.Context(), *pending.RecordID, true, approver); !errors.Is(err, record.ErrNotApprover) || !errors.Is(err, ErrGrantRequiresLifetime) {
		t.Fatalf("ApplyDecision(2h) after max-grant 1h = %+v, %v; want ErrNotApprover naming the max grant", decision, err)
	}
	if again, err := machine.Get(t.Context(), pending.ID); err != nil || again.State != "pending" {
		t.Fatalf("Get(pending) = %+v, %v; want still pending", again, err)
	}
}

// endedForGood reads grantID's revocation and its grant.revoked audit rows naming GrantEndedActor.
func endedForGood(t *testing.T, machine *Machine, grantID string) (revokedBy string, audits int) {
	t.Helper()
	var by *string
	if err := machine.Store.Pool.QueryRow(t.Context(), `select revoked_by from grants where id=$1`, grantID).Scan(&by); err != nil {
		t.Fatal(err)
	}
	if err := machine.Store.Pool.QueryRow(t.Context(), `select count(*) from audit where kind='grant.revoked' and grant_id=$1 and actor=$2`, grantID, GrantEndedActor).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if by != nil {
		revokedBy = *by
	}
	return revokedBy, audits
}

// TestATypeChangedAwayAndBackLeavesTheGrantEnded: a type retag after a grant ends that grant in
// the store at its next release, so setting the type back, which serves the same source the grant
// froze, does not bring it back; the session asks again, and a new request makes a new grant. The
// secret is a google-login one, served by its own name with no profile, so the type it moves to
// is served in its place.
func TestATypeChangedAwayAndBackLeavesTheGrantEnded(t *testing.T) {
	t.Parallel()
	for name, away := range map[string]string{"removed": "", "changed": policy.TypeAzureLogin} {
		t.Run(name, func(t *testing.T) {
			machine, enrollmentID, key, _ := newFixture(t)
			secret := requestTypeSecret("BACK_TYPE_KEY", policy.TypeGoogleLogin, policy.TierAgent, "")
			retag(t, machine, secret)
			machine.Minters = map[string]Minter{
				policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
					return secrets.Minted{Value: "minted-token"}, nil
				},
				policy.TypeAzureLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
					return secrets.Minted{Value: "federated-token"}, nil
				},
			}
			first, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read App key", "BACK_TYPE_KEY"), "")
			if err != nil || first.GrantID == nil {
				t.Fatalf("Create = %+v, %v", first, err)
			}
			moved := secret
			moved.Tags = maps.Clone(secret.Tags)
			if away == "" {
				delete(moved.Tags, policy.TagType)
			} else {
				moved.Tags[policy.TagType] = away
				moved.Value = policytest.TypeValue(away)
			}
			retag(t, machine, moved)
			if _, err := machine.Values(t.Context(), *first.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
				t.Fatalf("Values after the type moved = %v; want ErrGrantNotLive", err)
			}
			retag(t, machine, secret)
			if release, err := machine.Values(t.Context(), *first.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
				t.Fatalf("Values once the type is back = %v, %v; want ErrGrantNotLive: the grant stays ended", release.Values, err)
			}
			if by, audits := endedForGood(t, machine, *first.GrantID); by != GrantEndedActor || audits != 1 {
				t.Fatalf("grant revoked_by = %q with %d grant.revoked rows by it; want %s and 1", by, audits, GrantEndedActor)
			}
			next, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read again", "BACK_TYPE_KEY"), "")
			if err != nil || next.ID == first.ID || next.GrantID == nil || *next.GrantID == *first.GrantID {
				t.Fatalf("Create after the type is back = %+v, %v; want a new request and grant", next, err)
			}
			if release, err := machine.Values(t.Context(), *next.GrantID, enrollmentID, ReleaseCall{}); err != nil || release.Values["BACK_TYPE_KEY"] != "minted-token" {
				t.Fatalf("Values of the new grant = %v, %v; want the minted token", release.Values, err)
			}
		})
	}
}

// TestAMaxGrantLoweredBelowAGrantAndRaisedBackLeavesItEnded: a max-grant lowered below a live
// grant's lifetime ends that grant in the store at its next release, so raising it back does not
// bring the grant back, while a grant within the lowered bound keeps releasing.
func TestAMaxGrantLoweredBelowAGrantAndRaisedBackLeavesItEnded(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newFixture(t)
	machine.Minters = map[string]Minter{
		policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			return secrets.Minted{Value: "access-token"}, nil
		},
	}
	retag(t, machine, requestTypeSecret("BOUNDED_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, "1h"))
	long, err := machine.Create(t.Context(), enrollmentID, signRequestFor(t, machine, key, 60*60, "BOUNDED_LOGIN"), "")
	if err != nil || long.GrantID == nil {
		t.Fatalf("Create(1h) = %+v, %v", long, err)
	}
	short, err := machine.Create(t.Context(), enrollmentID, signRequestFor(t, machine, key, 20*60, "BOUNDED_LOGIN"), "")
	if err != nil || short.GrantID == nil {
		t.Fatalf("Create(20m) = %+v, %v", short, err)
	}
	retag(t, machine, requestTypeSecret("BOUNDED_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, "30m"))
	if _, err := machine.Values(t.Context(), *long.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || !errors.Is(err, ErrGrantRequiresLifetime) {
		t.Fatalf("Values(1h) under max-grant 30m = %v; want ErrGrantNotLive naming the max grant", err)
	}
	if release, err := machine.Values(t.Context(), *short.GrantID, enrollmentID, ReleaseCall{}); err != nil || release.Values["BOUNDED_LOGIN"] != "access-token" {
		t.Fatalf("Values(20m) under max-grant 30m = %v, %v; want the token", release.Values, err)
	}
	retag(t, machine, requestTypeSecret("BOUNDED_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, "1h"))
	if release, err := machine.Values(t.Context(), *long.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
		t.Fatalf("Values(1h) once max-grant is 1h again = %v, %v; want ErrGrantNotLive: the grant stays ended", release.Values, err)
	}
	if by, audits := endedForGood(t, machine, *long.GrantID); by != GrantEndedActor || audits != 1 {
		t.Fatalf("grant revoked_by = %q with %d grant.revoked rows by it; want %s and 1", by, audits, GrantEndedActor)
	}
	if by, _ := endedForGood(t, machine, *short.GrantID); by != "" {
		t.Fatalf("the 20m grant was revoked by %q; want it live", by)
	}
}

// TestAFailedMintIsNamedAndReleasesNothing: a minter's refusal, such as a Google login that needs
// a new sign-in, reaches the session as ErrMintFailed with the minter's own words, never as the
// stored value: the refresh token it holds, a canary no quoting changes, is not in the error.
func TestAFailedMintIsNamedAndReleasesNothing(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newFixture(t)
	const canary = "refresh-not-a-secret-canary-91b3"
	lapsed := requestTypeSecret("LAPSED_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, "")
	lapsed.Value = `{"type":"authorized_user","client_id":"client","client_secret":"secret","refresh_token":"` + canary + `"}`
	retag(t, machine, lapsed)
	machine.Minters = map[string]Minter{
		policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			return secrets.Minted{}, errors.New("Google login needs a new sign-in: invalid_grant (invalid_rapt)")
		},
	}
	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read login", "LAPSED_LOGIN"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v", request, err)
	}
	release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
	if !errors.Is(err, ErrMintFailed) || !strings.Contains(err.Error(), "invalid_rapt") || release.Values != nil {
		t.Fatalf("Values = %v, %v; want ErrMintFailed naming invalid_rapt", release.Values, err)
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatal("Values error leaked the stored refresh token")
	}
}

// TestAFailedMintsLineNamesItsAttempts: release hands the minter the secret's type, which the
// minter counts its attempts under, and the mint failure line names the attempts the failed call
// made. A google-login release whose refresh Google answers 503 every time fails after the three
// attempts the real minter's Retry makes, its line says attempts=3, and the counter holds the
// third attempt under type google-login.
func TestAFailedMintsLineNamesItsAttempts(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newFixture(t)
	retag(t, machine, requestTypeSecret("FLAKY_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, ""))
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer google.Close()
	registry := metrics.New()
	retry := secrets.NewRetry(registry)
	retry.Sleep = func(context.Context, time.Duration) error { return nil }
	machine.Minters = map[string]Minter{
		policy.TypeGoogleLogin: secrets.GoogleLogin{TokenURL: google.URL, HTTP: google.Client(), Retry: retry}.Mint,
	}
	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read login", "FLAKY_LOGIN"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want an automatic grant", request, err)
	}
	capture := captureRecords(machine)
	release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
	if !errors.Is(err, ErrMintFailed) || secrets.MintAttempts(err) != 3 || release.Values != nil {
		t.Fatalf("Values = %v, %v (%d attempts); want ErrMintFailed after 3 attempts", release.Values, err, secrets.MintAttempts(err))
	}
	// The MintFailedMessage line with its attributes in the order it was written with, which is
	// the order the operator's guide gives the line's fields in.
	if want := MintFailedMessage + " name=FLAKY_LOGIN type=google-login class=upstream attempts=3 error="; !strings.Contains(loggedText(capture), want) {
		t.Fatalf("the log holds\n%s\nwant a line that opens %q", loggedText(capture), want)
	}
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `broker_mint_attempts_total{type="google-login",outcome="upstream",attempt="3"} 1` + "\n"; !strings.Contains(recorder.Body.String(), want) {
		t.Fatalf("the registry serves\n%s\nwant %s", recorder.Body.String(), want)
	}
}

// TestAMintWhoseReleaseEndedWritesNoFailureLine: a release whose caller goes away while its
// minter waits on Google (context.Canceled) is the caller's leaving, not a mint failure: Values
// answers ErrMintFailed, the attempt is counted cancelled, and no MintFailedMessage line is
// written, where TestAFailedMintsLineNamesItsAttempts holds that a mint Google fails while the
// release lives still writes it, and TestAMintThatPassesItsReleasesBoundIsAnUpstreamFailure that
// one past the release's bound does.
//
// The named revert: log the mint failure whatever the release's context, and this release writes
// "broker: mint failed ... class=upstream".
func TestAMintWhoseReleaseEndedWritesNoFailureLine(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newFixture(t)
	retag(t, machine, requestTypeSecret("ENDED_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, ""))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// bound is the test's own context, which ends a handler whose client never hangs up.
	bound := testwait.Context(t)
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server notices the client hang up only once it has read the body whole.
		_, _ = io.Copy(io.Discard, r.Body)
		cancel()
		select {
		case <-r.Context().Done():
		case <-bound.Done():
		}
	}))
	defer google.Close()
	registry := metrics.New()
	retry := secrets.NewRetry(registry)
	retry.Sleep = func(context.Context, time.Duration) error { return nil }
	machine.Minters = map[string]Minter{
		policy.TypeGoogleLogin: secrets.GoogleLogin{TokenURL: google.URL, HTTP: google.Client(), Retry: retry}.Mint,
	}
	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read login", "ENDED_LOGIN"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want an automatic grant", request, err)
	}
	capture := captureRecords(machine)
	release, err := machine.Values(ctx, *request.GrantID, enrollmentID, ReleaseCall{})
	if !errors.Is(err, ErrMintFailed) || release.Values != nil {
		t.Fatalf("Values whose context ended during the mint = %v, %v; want ErrMintFailed", release.Values, err)
	}
	if lines := loggedLines(t, capture, MintFailedMessage); len(lines) != 0 {
		t.Fatalf("a release whose context ended logged a mint failure:\n%s", loggedText(capture))
	}
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `broker_mint_attempts_total{type="google-login",outcome="cancelled",attempt="1"} 1` + "\n"; !strings.Contains(recorder.Body.String(), want) {
		t.Fatalf("the registry serves\n%s\nwant %s", recorder.Body.String(), want)
	}
}

// TestAMintThatPassesItsReleasesBoundIsAnUpstreamFailure: a release whose deadline passes while
// its minter waits on Google (context.DeadlineExceeded, as the broker's request bound ends it)
// waited on an upstream that did not answer in time: Values answers ErrMintFailed, the
// MintFailedMessage line is written at ERROR with class=upstream and attempts=1, and the attempt
// is counted upstream, never cancelled. The bound is a deadline on a fake clock, which the test
// passes only once the mint's call has reached Google, so it ends the release while the minter
// waits there however slow the machine, and it ends it with context.DeadlineExceeded.
//
// The named revert: treat every ended release as one whose caller went away, and this release
// writes no line.
func TestAMintThatPassesItsReleasesBoundIsAnUpstreamFailure(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newFixture(t)
	retag(t, machine, requestTypeSecret("SLOW_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, ""))
	// bound is the test's own context, which ends a handler whose client never hangs up.
	bound := testwait.Context(t)
	// arrived signals that the mint's call has reached Google. A second call, which only a retry
	// would make, finds it already signalled and neither blocks nor panics.
	arrived := make(chan struct{}, 1)
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case arrived <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-bound.Done():
		}
	}))
	defer google.Close()
	registry := metrics.New()
	retry := secrets.NewRetry(registry)
	retry.Sleep = func(context.Context, time.Duration) error { return nil }
	machine.Minters = map[string]Minter{
		policy.TypeGoogleLogin: secrets.GoogleLogin{TokenURL: google.URL, HTTP: google.Client(), Retry: retry}.Mint,
	}
	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read login", "SLOW_LOGIN"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want an automatic grant", request, err)
	}
	capture := captureRecords(machine)
	fake := clocktest.New(time.Now())
	at := fake.Now().Add(500 * time.Millisecond)
	// cancel is deferred after google.Close, so on an early failure it ends the mint's call, which
	// the fake bound would never end, before the server's close waits for that call's handler.
	ctx, cancel := fake.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	answered := onItsOwn(func() (Release, error) {
		return machine.Values(ctx, *request.GrantID, enrollmentID, ReleaseCall{})
	})
	early := testwait.Until(t, "the release's mint to reach Google, or the release's answer", func() (*callAnswer[Release], bool) {
		select {
		case <-arrived:
			return nil, true
		case got := <-answered:
			return &got, true
		default:
			return nil, false
		}
	})
	if early != nil {
		t.Fatalf("Values answered %v, %v before its mint reached Google; want it to wait on Google until the release's bound passes", early.value.Values, early.err)
	}
	passed := passBound(t, fake, "the release's bound", at, answered)
	release, err := passed.value, passed.err
	if !errors.Is(err, ErrMintFailed) || secrets.MintErrorClass(err) != "upstream" || release.Values != nil {
		t.Fatalf("Values whose bound passed during the mint = %v, %v (class %q); want ErrMintFailed of class upstream", release.Values, err, secrets.MintErrorClass(err))
	}
	if lines := loggedLines(t, capture, MintFailedMessage); len(lines) != 1 || lines[0].level != slog.LevelError {
		t.Fatalf("the log holds\n%s\nwant one %q line at ERROR", loggedText(capture), MintFailedMessage)
	}
	if want := MintFailedMessage + " name=SLOW_LOGIN type=google-login class=upstream attempts=1 error="; !strings.Contains(loggedText(capture), want) {
		t.Fatalf("the log holds\n%s\nwant a line that opens %q", loggedText(capture), want)
	}
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `broker_mint_attempts_total{type="google-login",outcome="upstream",attempt="1"} 1` + "\n"; !strings.Contains(recorder.Body.String(), want) || strings.Contains(recorder.Body.String(), `outcome="cancelled"`) {
		t.Fatalf("the registry serves\n%s\nwant %s and nothing cancelled", recorder.Body.String(), want)
	}
}

// TestAMintThatRefusesTheStoredValueRefusesTheSecret: a minter that refuses the stored value itself
// (secrets.ErrMintStoredValue, which its decoder answers) fails that release as every mint failure
// does, ErrMintFailed, and has the policy refuse the secret as value-malformed at the version it
// lists, with one RefusedMessage line, so the grant's next release answers ErrGrantNotLive and runs
// no minter, as every unservable secret's does. A new value stored and decoded serves it again,
// and the same grant mints, since a value's version moves no policy Version.
func TestAMintThatRefusesTheStoredValueRefusesTheSecret(t *testing.T) {
	// Not parallel: it reads policy.RefusedMessage, a line the policy package writes to the process's default logger (policy.Current's publish), through policytest.CaptureLog's log.SetOutput and log.SetFlags.
	machine, enrollmentID, key, _ := newAppFixture(t, "REFUSED_APP_KEY")
	secret := requestTypeSecret("REFUSED_APP_KEY", policy.TypeGitHubApp, policy.TierAgent, "")
	retag(t, machine, secret)
	calls, refuse := 0, true
	machine.Minters = map[string]Minter{policy.TypeGitHubApp: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
		calls++
		if refuse {
			return secrets.Minted{}, fmt.Errorf("%w: GitHub App secret needs an app_id and private_key", secrets.ErrMintStoredValue)
		}
		return secrets.Minted{Value: "minted"}, nil
	}}
	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read App key", "REFUSED_APP_KEY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want an automatic grant", request, err)
	}
	logged := policytest.CaptureLog(t)
	if release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrMintFailed) || !errors.Is(err, secrets.ErrMintStoredValue) || release.Values != nil {
		t.Fatalf("Values = %v, %v; want ErrMintFailed for the stored value", release.Values, err)
	}
	id := policytest.ID("REFUSED_APP_KEY")
	if refusal := machine.Policy.Get().Refused[id]; refusal.Reason != policy.ReasonValueMalformed || refusal.Owner != fixtureOperator {
		t.Fatalf("after the mint's refusal the policy refuses %s as %+v; want %s", id, refusal, policy.ReasonValueMalformed)
	}
	if n := strings.Count(logged.String(), policy.RefusedMessage+" name="+id+" reason="+policy.ReasonValueMalformed); n != 1 {
		t.Fatalf("the mint's refusal logged %d %q lines for %s; want 1:\n%s", n, policy.RefusedMessage, id, logged)
	}
	if release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil || calls != 1 {
		t.Fatalf("the next Values = %v, %v after %d mints; want ErrGrantNotLive and no second mint", release.Values, err, calls)
	}

	refuse = false
	stored := secret
	stored.Value += "\n"
	retag(t, machine, stored)
	if release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); err != nil || release.Values["REFUSED_APP_KEY"] != "minted" {
		t.Fatalf("Values once a new value is stored = %v, %v; want the grant to mint again", release.Values, err)
	}
}

// TestAStoredValueRefusedAsItsCallerLeavesStillRefusesTheSecret: a release whose caller goes away
// while its minter refuses the stored value (secrets.ErrMintStoredValue) fails on the value and
// not on the caller's leaving, since the minter refuses it before any call and it is as bad
// whoever waits. It writes its MintFailedMessage line, of class stored-value, and has the policy
// refuse the secret as value-malformed with one RefusedMessage line, as a release whose caller
// waits does (TestAMintThatRefusesTheStoredValueRefusesTheSecret), so the grant's next release
// answers ErrGrantNotLive and runs no minter.
//
// The named revert: write no line and refuse nothing for every mint failure of a release whose
// caller went away, and this release leaves the secret served.
func TestAStoredValueRefusedAsItsCallerLeavesStillRefusesTheSecret(t *testing.T) {
	// Not parallel: it reads policy.RefusedMessage, a line the policy package writes to the process's default logger (policy.Current's publish), through policytest.CaptureLog's log.SetOutput and log.SetFlags.
	machine, enrollmentID, key, _ := newAppFixture(t, "LEFT_APP_KEY")
	retag(t, machine, requestTypeSecret("LEFT_APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	machine.Minters = map[string]Minter{policy.TypeGitHubApp: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
		calls++
		// The caller goes away while the minter decodes the value it was handed.
		cancel()
		return secrets.Minted{}, fmt.Errorf("%w: GitHub App secret needs an app_id and private_key", secrets.ErrMintStoredValue)
	}}
	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read App key", "LEFT_APP_KEY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want an automatic grant", request, err)
	}
	capture := captureRecords(machine)
	logged := policytest.CaptureLog(t)
	if release, err := machine.Values(ctx, *request.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrMintFailed) || !errors.Is(err, secrets.ErrMintStoredValue) || release.Values != nil {
		t.Fatalf("Values whose caller went away = %v, %v; want ErrMintFailed for the stored value", release.Values, err)
	}
	if lines := loggedLines(t, capture, MintFailedMessage); len(lines) != 1 || lines[0].level != slog.LevelError {
		t.Fatalf("the log holds\n%s\nwant one %q line at ERROR", loggedText(capture), MintFailedMessage)
	}
	if want := MintFailedMessage + " name=LEFT_APP_KEY type=github-app class=stored-value attempts=0 error="; !strings.Contains(loggedText(capture), want) {
		t.Fatalf("the log holds\n%s\nwant a line that opens %q", loggedText(capture), want)
	}
	id := policytest.ID("LEFT_APP_KEY")
	if refusal := machine.Policy.Get().Refused[id]; refusal.Reason != policy.ReasonValueMalformed || refusal.Owner != fixtureOperator {
		t.Fatalf("after the mint's refusal the policy refuses %s as %+v; want %s", id, refusal, policy.ReasonValueMalformed)
	}
	if n := strings.Count(logged.String(), policy.RefusedMessage+" name="+id+" reason="+policy.ReasonValueMalformed); n != 1 {
		t.Fatalf("the mint's refusal logged %d %q lines for %s; want 1:\n%s", n, policy.RefusedMessage, id, logged)
	}
	if release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil || calls != 1 {
		t.Fatalf("the next Values = %v, %v after %d mints; want ErrGrantNotLive and no second mint", release.Values, err, calls)
	}
}
