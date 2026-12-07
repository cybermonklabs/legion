// packages/envoy/internal/cipher/requests/target_test.go
// A request's target: the GitHub account, or repositories of one account, that its signed
// locations narrow its one GitHub profile to (record.AuthorizationDetail.Target). The record a
// person approves holds it, request_secrets records it, a live grant or a pending request is used
// again only for the same profile and the same target, and a release mints the target's scope.
package requests

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
)

// TestATargetNeverWidensAWord: a dotted App's access word carries the App's github-owners accounts
// and the word's permissions. A target outside those accounts is refused ErrTargetRefused and
// sends no token request to GitHub; a target inside them narrows the token request to that
// account or repository alone, with the word's permissions cut to what the installation holds.
func TestATargetNeverWidensAWord(t *testing.T) {
	t.Parallel()
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)

	heldPerms := map[string]string{
		"actions":       "write",
		"checks":        "read",
		"contents":      "write",
		"issues":        "read",
		"metadata":      "read",
		"pull_requests": "write",
		"statuses":      "read",
	}
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"acme": 1001, "other-org": 1002},
		Permissions:   map[string]map[string]string{"acme": heldPerms, "other-org": heldPerms},
	})
	service.AnswerWith(stand.Answer)

	_, pemText := githubapptest.Key(t)
	appValue, err := json.Marshal(map[string]string{"app_id": "123456", "private_key": pemText})
	if err != nil {
		t.Fatalf("encode the github-app secret: %v", err)
	}
	app := policytest.TypeSecret("github.alice", otherPerson, policy.TierAgent, policy.TypeGitHubApp, string(appValue))
	app.Tags[policy.TagGitHubOwners] = "acme"
	local := memory.New(app)

	st := storetest.Open(t)
	enrollmentID, key := newEnrollment(t, st, "session", "box-a-"+t.Name(), new(otherPerson), nil)
	m := &Machine{
		Store:      st,
		Policy:     policytest.BoundCurrent(t, local, st),
		Secrets:    local,
		PendingTTL: 12 * time.Hour,
		Audience:   testAudience,
		Skew:       time.Minute,
		Replay:     replayer(st),
		Minters:    map[string]Minter{policy.TypeGitHubApp: secrets.GitHubApp{Base: service.URL()}.Mint},
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, m.Policy)

	tokenRequests := func() []proxyrulestest.Request {
		var asked []proxyrulestest.Request
		for _, seen := range service.Requests() {
			if seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens") {
				asked = append(asked, seen)
			}
		}
		return asked
	}

	if _, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "github.alice.push", "https://github.com/other-org"), ""); !errors.Is(err, ErrTargetRefused) {
		t.Fatalf("Create(github.alice.push, other-org) = %v; want ErrTargetRefused", err)
	}
	if asked := tokenRequests(); len(asked) != 0 {
		t.Fatalf("outside target sent %d token requests; want none", len(asked))
	}

	for _, row := range []struct {
		name      string
		location  string
		wantRepos []string
	}{
		{"repository target", "https://github.com/acme/widgets", []string{"widgets"}},
		{"account target", "https://github.com/acme", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(tokenRequests())
			req, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "github.alice.push", row.location), "")
			if err != nil || req.GrantID == nil {
				t.Fatalf("Create(github.alice.push, %s) = %+v, %v; want an automatic grant", row.location, req, err)
			}
			if _, err := m.Values(t.Context(), *req.GrantID, enrollmentID, ReleaseCall{}); err != nil {
				t.Fatalf("Values(github.alice.push, %s): %v", row.location, err)
			}
			asked := tokenRequests()[before:]
			if len(asked) != 1 || asked[0].Path != "/app/installations/1001/access_tokens" {
				t.Fatalf("token requests = %+v; want one request to installation 1001", asked)
			}
			var body struct {
				Repositories []string          `json:"repositories"`
				Permissions  map[string]string `json:"permissions"`
			}
			if err := json.Unmarshal([]byte(asked[0].Body), &body); err != nil {
				t.Fatalf("decode token request body %q: %v", asked[0].Body, err)
			}
			if !slices.Equal(body.Repositories, row.wantRepos) {
				t.Errorf("token request repositories = %v; want %v", body.Repositories, row.wantRepos)
			}
			if !maps.Equal(body.Permissions, heldPerms) {
				t.Errorf("token request permissions = %v; want %v (push cut to installation, leaving attestations out)", body.Permissions, heldPerms)
			}
		})
	}
}

// TestATargetOfAnAppProfileIsRefused: an app profile's release is the App's own JSON Web Token,
// which is the whole App's, so no target narrows it: a request naming an account or a repository
// is refused ErrTargetRefused at Create, saying so, and the minter is never asked. The control:
// the same profile with no target is granted.
func TestATargetOfAnAppProfileIsRefused(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := targetFixture(t, policy.TierAgent, policytest.KindsFile(
		`{"name": "APP_JWT", "source": "APP_KEY", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}, "value": "app"}, "proxy": "github"}`,
	))
	asked := 0
	m.Minters = map[string]Minter{
		policy.TypeGitHubApp: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			asked++
			return secrets.Minted{Value: "not-a-secret"}, nil
		},
	}
	for _, location := range []string{"https://github.com/acme", "https://github.com/acme/widgets"} {
		if _, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_JWT", location), ""); !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "no target narrows it") {
			t.Errorf("Create(APP_JWT --target %s) = %v; want ErrTargetRefused saying no target narrows the App's JSON Web Token", location, err)
		}
	}
	if asked != 0 {
		t.Fatalf("the minter was asked %d times for an app profile with a target; want never", asked)
	}
	if request, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_JWT"), ""); err != nil || request.GrantID == nil {
		t.Fatalf("Create(APP_JWT) with no target = %+v, %v; want a grant at once", request, err)
	}
}

// signTargetRequest signs a request object for the one name, whose locations are locations (none
// for a request that names no target), ready for Machine.Create.
func signTargetRequest(t *testing.T, m *Machine, key *ecdsa.PrivateKey, name string, locations ...string) string {
	t.Helper()
	compact, err := record.Sign(key, m.Audience, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: locations},
	}, "read the repository", "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

// targetFixture is newAppFixture serving APP_KEY, a github-app secret of tier, through the
// profiles of file, or, for "", through policytest.AppProfile's profile of its own name.
func targetFixture(t *testing.T, tier, file string) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	m, enrollmentID, key, _ := newAppFixture(t, "APP_KEY")
	fixtureStore(m).Put(requestTypeSecret("APP_KEY", policy.TypeGitHubApp, tier, ""))
	if file == "" {
		file = policytest.ProfilesFile(policytest.AppProfile("APP_KEY"))
	}
	m.Policy = policytest.Roll(t, m.Policy, fixtureStore(m), m.Store, file, fixtureService)
	return m, enrollmentID, key
}

// recordedTarget is the target request_secrets holds for the name of requestID.
func recordedTarget(t *testing.T, m *Machine, requestID, name string) (*string, []string) {
	t.Helper()
	var account *string
	var repositories []string
	if err := m.Store.Pool.QueryRow(t.Context(), `select target_account, target_repositories from request_secrets where request_id=$1 and name=$2`, requestID, name).Scan(&account, &repositories); err != nil {
		t.Fatalf("read the recorded target: %v", err)
	}
	return account, repositories
}

// TestTargetIsALocationOfTheSignedRequest: the target travels as the locations of the signed
// request's one authorization detail, so the record a person approves holds it: the body Create
// stores embeds the request object, and that object, verified again, names the same locations.
// request_secrets records the target the record holds, the account and the repositories' names,
// which the release and the reuse of a grant read; a request with no target records none.
func TestTargetIsALocationOfTheSignedRequest(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := targetFixture(t, policy.TierHuman, "")
	locations := []string{"https://github.com/ada/proofs", "https://github.com/ada/lean"}
	request, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_KEY", locations...), "")
	if err != nil || request.State != "pending" || request.RecordID == nil {
		t.Fatalf("Create(APP_KEY --target ada/proofs --target ada/lean) = %+v, %v; want it pending with a record", request, err)
	}
	var canonical string
	var createdAt time.Time
	if err := m.Store.Pool.QueryRow(t.Context(), `select body, created_at from credential_requests where id=$1`, *request.RecordID).Scan(&canonical, &createdAt); err != nil {
		t.Fatalf("read the record: %v", err)
	}
	body, err := record.ParseBody(canonical)
	if err != nil {
		t.Fatalf("ParseBody: %v", err)
	}
	obj, err := record.VerifyRequestObject(body.Request, m.Audience, m.Skew, createdAt)
	if err != nil {
		t.Fatalf("the record's request object does not verify: %v", err)
	}
	if len(obj.Details) != 1 || !slices.Equal(obj.Details[0].Locations, locations) {
		t.Fatalf("the record's authorization details = %+v, want one naming the locations %q", obj.Details, locations)
	}
	account, repositories := recordedTarget(t, m, request.ID, "APP_KEY")
	if account == nil || *account != "ada" || !slices.Equal(repositories, []string{"lean", "proofs"}) {
		t.Fatalf("request_secrets records the target %v %q, want ada and [lean proofs]", account, repositories)
	}

	plain, err := m.Create(t.Context(), enrollmentID, signRequest(t, m, key, "read", "DEEL_API_KEY"), "")
	if err != nil {
		t.Fatalf("Create(DEEL_API_KEY): %v", err)
	}
	if account, repositories := recordedTarget(t, m, plain.ID, "DEEL_API_KEY"); account != nil || repositories != nil {
		t.Fatalf("a request with no target records %v %q, want none", account, repositories)
	}
}

// TestALiveGrantIsReusedOnlyForTheSameProfileAndTarget: a session that asks again for the
// profile it holds a live grant of gets that grant back only when its new request names the same
// target: the same account, the same repositories, or no target as before. Another target of the
// same profile, and the same target of another profile of the same source, are new requests with
// grants of their own, since each grant releases its own scope. So is the same target of the same
// profile once its entry is edited: the live grant was decided under the old entry, which its
// release would end (checkRelease), so the reuse ends it instead of handing it back, and the
// grants of an entry the edit left as it was are reused across it.
func TestALiveGrantIsReusedOnlyForTheSameProfileAndTarget(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := targetFixture(t, policy.TierAgent, policytest.ProfilesFile(
		policytest.AppProfile("APP_KEY"),
		`{"name": "APP_KEY_ADA", "source": "APP_KEY", "github": {"accounts": ["ada"], "permissions": {"metadata": "read"}}}`,
	))
	asks := []struct {
		name      string
		profile   string
		locations []string
	}{
		{"an account", "APP_KEY", []string{"https://github.com/ada"}},
		{"another account", "APP_KEY", []string{"https://github.com/acme"}},
		{"a repository of the account", "APP_KEY", []string{"https://github.com/ada/proofs"}},
		{"two repositories of the account", "APP_KEY", []string{"https://github.com/ada/proofs", "https://github.com/ada/lean"}},
		{"no target", "APP_KEY", nil},
		{"the same account through another profile", "APP_KEY_ADA", []string{"https://github.com/ada"}},
	}
	grants := map[string]string{}
	for _, ask := range asks {
		request, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, ask.profile, ask.locations...), "")
		if err != nil || request.GrantID == nil {
			t.Fatalf("Create(%s, %s) = %+v, %v; want a grant", ask.profile, ask.name, request, err)
		}
		for other, grant := range grants {
			if grant == *request.GrantID {
				t.Fatalf("Create(%s, %s) got the grant of %s back; want a grant of its own", ask.profile, ask.name, other)
			}
		}
		grants[ask.name] = *request.GrantID
	}
	for _, ask := range asks {
		// The same repositories in another order are the same target.
		locations := slices.Clone(ask.locations)
		slices.Reverse(locations)
		again, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, ask.profile, locations...), "")
		if err != nil || again.GrantID == nil || *again.GrantID != grants[ask.name] {
			t.Fatalf("Create(%s, %s) again = %+v, %v; want its live grant %s back", ask.profile, ask.name, again, err, grants[ask.name])
		}
	}

	const edited = "the same account through another profile"
	rollProfiles(t, m, policytest.ProfilesFile(
		policytest.AppProfile("APP_KEY"),
		`{"name": "APP_KEY_ADA", "source": "APP_KEY", "github": {"accounts": ["ada"], "permissions": {"contents": "read", "metadata": "read"}}}`,
	))
	fresh, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_KEY_ADA", "https://github.com/ada"), "")
	if err != nil || fresh.GrantID == nil || *fresh.GrantID == grants[edited] {
		t.Fatalf("Create(APP_KEY_ADA, %s) once its entry is edited = %+v, %v; want a grant of its own, not %s", edited, fresh, err, grants[edited])
	}
	var revokedBy *string
	if err := m.Store.Pool.QueryRow(t.Context(), `select revoked_by from grants where id=$1`, grants[edited]).Scan(&revokedBy); err != nil || revokedBy == nil || *revokedBy != GrantEndedActor {
		t.Fatalf("the grant of the edited entry is revoked by %v, %v; want it ended by %s", revokedBy, err, GrantEndedActor)
	}
	kept, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_KEY", "https://github.com/ada"), "")
	if err != nil || kept.GrantID == nil || *kept.GrantID != grants["an account"] {
		t.Fatalf("Create(APP_KEY, an account) across another entry's edit = %+v, %v; want its live grant %s back", kept, err, grants["an account"])
	}

	var requests int
	if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from requests`).Scan(&requests); err != nil || requests != len(asks)+1 {
		t.Fatalf("the broker holds %d request rows, %v; want %d, one for each target and one for the edited entry", requests, err, len(asks)+1)
	}
}

// TestAPendingRequestIsJoinedOnlyForTheSameTarget: a second ask for a profile while the first
// waits for its approver joins that request only when it names the same target, since the grant
// the approval makes releases the first request's target. One of another target is refused as a
// second pending request for the same name (ErrRequestPending), as any other overlap is.
func TestAPendingRequestIsJoinedOnlyForTheSameTarget(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := targetFixture(t, policy.TierHuman, "")
	first, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_KEY", "https://github.com/ada"), "")
	if err != nil || first.State != "pending" {
		t.Fatalf("Create(APP_KEY --target ada) = %+v, %v; want it pending", first, err)
	}
	joined, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_KEY", "https://github.com/ada"), "")
	if err != nil || joined.ID != first.ID || !joined.Coalesced {
		t.Fatalf("Create(APP_KEY --target ada) again = %+v, %v; want it joined to %s", joined, err, first.ID)
	}
	for name, locations := range map[string][]string{
		"another account": {"https://github.com/acme"},
		"a repository":    {"https://github.com/ada/proofs"},
		"no target":       nil,
	} {
		other, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_KEY", locations...), "")
		if !errors.Is(err, ErrRequestPending) || other.ID != "" {
			t.Fatalf("Create(APP_KEY, %s) = %+v, %v; want ErrRequestPending, not the request of another target", name, other, err)
		}
	}
}

// TestAnApprovalHoldsTheTargetToTheProfileItIsGivenUnder: Create holds a request's target to the
// profile the request is made under, and an approval holds it again to the profile the approval
// is given under (checkTarget), since a request waits for its approver up to PendingTTL and a
// profiles roll can take the target out of its profile meanwhile. Such an approval is refused
// with ErrTargetRefused, naming the profile, and writes nothing: no event, no grant, and the
// request still pending with the fingerprint it was made under, so no grant is bound to an entry
// whose every release would refuse its target. A target the rolled profile still holds is
// approved across the same roll as before.
func TestAnApprovalHoldsTheTargetToTheProfileItIsGivenUnder(t *testing.T) {
	t.Parallel()
	const block = `"permissions": {"contents": "read", "metadata": "read"}`
	before := policytest.ProfilesFile(`{"name": "APP_KEY", "github": {"accounts": ["ada"], "repositories": ["ada/lean", "ada/proofs"], ` + block + `}}`)
	after := policytest.ProfilesFile(`{"name": "APP_KEY", "github": {"accounts": ["ada"], "repositories": ["ada/lean"], ` + block + `}}`)
	m, enrollmentID, key := targetFixture(t, policy.TierHuman, before)
	dropped, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_KEY", "https://github.com/ada/proofs"), "")
	if err != nil || dropped.State != "pending" || dropped.RecordID == nil {
		t.Fatalf("Create(APP_KEY --target ada/proofs) = %+v, %v; want it pending", dropped, err)
	}
	otherID, otherKey := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)
	kept, err := m.Create(t.Context(), otherID, signTargetRequest(t, m, otherKey, "APP_KEY", "https://github.com/ada/lean"), "")
	if err != nil || kept.State != "pending" || kept.RecordID == nil {
		t.Fatalf("Create(APP_KEY --target ada/lean) = %+v, %v; want it pending", kept, err)
	}

	rollProfiles(t, m, after)
	dec, err := m.ApplyDecision(t.Context(), *dropped.RecordID, true, fixtureOperator)
	if !errors.Is(err, ErrTargetRefused) || dec.GrantID != "" {
		t.Fatalf("ApplyDecision of the ada/proofs request once the profile dropped ada/proofs = %+v, %v; want ErrTargetRefused and no grant", dec, err)
	}
	for _, word := range []string{"APP_KEY", "ada/proofs", "ada/lean"} {
		if !strings.Contains(err.Error(), word) {
			t.Errorf("the refusal says %q; want it to name %q", err, word)
		}
	}
	if got := readDecided(t, m, *dropped.RecordID); got.events != 0 || got.state != "pending" || len(got.approvers) != 0 {
		t.Fatalf("after the refused approval = %+v; want the request untouched and pending, with no grant", got)
	}
	if got, want := recordedDigests(t, m, dropped.ID)["APP_KEY"], profileDigest(t, before, "APP_KEY"); got != want {
		t.Fatalf("the refused request records the fingerprint %q; want %q, the entry it was made under", got, want)
	}

	if dec, err := m.ApplyDecision(t.Context(), *kept.RecordID, true, fixtureOperator); err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision of the ada/lean request across the roll = %+v, %v; want a grant", dec, err)
	}
}

// TestATargetRefusalIsOneOfThisPackagesRefusals: ErrTargetRefused is a sentinel of this package,
// which every reader of IsRefusal must read as the broker's answer about a request or a grant
// rather than as a read that did not happen, wrapped as gitHubScope and checkTarget wrap it.
func TestATargetRefusalIsOneOfThisPackagesRefusals(t *testing.T) {
	t.Parallel()
	if err := fmt.Errorf("%w: APP_KEY: the target ada/site is outside the profile", ErrTargetRefused); !IsRefusal(err) {
		t.Fatalf("IsRefusal(%v) = false; want true", err)
	}
}

// TestARequesterTheProfileDoesNotListIsDeniedWhateverItsTarget: Create holds a target to the
// profile only for a name the policy does not deny, so a requester the profile does not list is
// denied by the requesters rule whatever target it names, outside the profile included, and is
// never answered a target refusal, which names the profile's accounts and repositories to a
// requester the profile is not for.
func TestARequesterTheProfileDoesNotListIsDeniedWhateverItsTarget(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := targetFixture(t, policy.TierAgent, policytest.ProfilesFile(
		`{"name": "APP_KEY", "requesters": ["ada@example.com"], "github": {"accounts": ["ada"], "repositories": ["ada/proofs"], "permissions": {"contents": "read", "metadata": "read"}}}`,
	))
	const want = "APP_KEY: " + policy.ReasonRequesterNotListed
	for name, locations := range map[string][]string{
		"no target":                   nil,
		"a target inside the profile": {"https://github.com/ada/proofs"},
		"an account outside it":       {"https://github.com/acme"},
		"a repository outside it":     {"https://github.com/ada/lean"},
	} {
		denied, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_KEY", locations...), "")
		if err != nil || denied.State != "denied" || denied.GrantID != nil || denied.Detail == nil || *denied.Detail != want {
			t.Fatalf("Create(APP_KEY, %s) by a requester the profile does not list = %+v, %v; want it denied with the detail %q", name, denied, err, want)
		}
	}
}

// TestAReleaseOfABareTokenOfSeveralAccountsWithNoTargetIsRefused: a value-token profile releases
// one account's bare token, so a scope of several accounts with no target is refused by the one
// rule the release and Create share (gitHubScope), as ErrTargetRefused, and the minter is never
// asked. The grant here names a target at Create, which records it, and loses it in the database
// afterwards, the one way a grant of such a scope with no target can reach a release.
func TestAReleaseOfABareTokenOfSeveralAccountsWithNoTargetIsRefused(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := targetFixture(t, policy.TierAgent, policytest.ProfilesFile(
		`{"name": "APP_KEY", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`,
	))
	asked := 0
	m.Minters = map[string]Minter{
		policy.TypeGitHubApp: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			asked++
			return secrets.Minted{Value: "not-a-secret"}, nil
		},
	}
	request, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_KEY", "https://github.com/ada"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(APP_KEY --target ada) = %+v, %v; want a grant", request, err)
	}
	if _, err := m.Store.Pool.Exec(t.Context(), `update request_secrets set target_account = null where request_id = $1`, request.ID); err != nil {
		t.Fatalf("drop the recorded target: %v", err)
	}
	if _, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "--target") {
		t.Fatalf("Values of a bare token of acme and ada with no target = %v; want ErrTargetRefused telling the caller to name one with --target", err)
	}
	if asked != 0 {
		t.Fatalf("the minter was asked %d times for a bare token of two accounts; want never", asked)
	}
}

// TestAReleaseMintsTheTargetsScope: a release of a grant whose request names a target asks the
// minter for the target's account alone, with the target's repositories, or, for an account
// target, the profile's repositories of that account: a target narrows the profile and never
// widens it. A request with no target asks for the profile's own scope, its repositories of
// both accounts among them, each as account/name, so the minter can send each account its own.
// A target's repository matches the profile's without regard to case, as GitHub matches it
// (secrets' heldBy), and the minter is asked for the profile's own spelling of it.
func TestAReleaseMintsTheTargetsScope(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := targetFixture(t, policy.TierAgent, policytest.ProfilesFile(
		`{"name": "APP_KEY", "github": {"accounts": ["acme", "ada"], "repositories": ["ada/lean", "ada/proofs", "acme/site"], "permissions": {"contents": "read", "metadata": "read"}}}`,
	))
	var asked []secrets.GitHubScope
	m.Minters = map[string]Minter{
		policy.TypeGitHubApp: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			asked = append(asked, *req.GitHub)
			return secrets.Minted{Value: "token"}, nil
		},
	}
	for _, row := range []struct {
		name      string
		locations []string
		want      secrets.GitHubScope
	}{
		{"no target", nil, secrets.GitHubScope{Accounts: []string{"acme", "ada"}, Repositories: []string{"acme/site", "ada/lean", "ada/proofs"}}},
		{"an account", []string{"https://github.com/ada"}, secrets.GitHubScope{Accounts: []string{"ada"}, Repositories: []string{"ada/lean", "ada/proofs"}}},
		{"the other account", []string{"https://github.com/acme"}, secrets.GitHubScope{Accounts: []string{"acme"}, Repositories: []string{"acme/site"}}},
		{"a repository", []string{"https://github.com/ada/proofs"}, secrets.GitHubScope{Accounts: []string{"ada"}, Repositories: []string{"ada/proofs"}}},
		{"a repository in another case", []string{"https://github.com/ada/Proofs"}, secrets.GitHubScope{Accounts: []string{"ada"}, Repositories: []string{"ada/proofs"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			asked = nil
			request, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_KEY", row.locations...), "")
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create = %+v, %v; want a grant", request, err)
			}
			if _, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); err != nil {
				t.Fatalf("Values: %v", err)
			}
			row.want.Permissions = map[string]string{"contents": "read", "metadata": "read"}
			row.want.Value = githubname.ValueInstallations
			if want := []secrets.GitHubScope{row.want}; !reflect.DeepEqual(asked, want) {
				t.Fatalf("the minter was asked for %+v, want the target's scope %+v", asked, want)
			}
		})
	}
}

// The locations of R12's kinds beyond GitHub's that these tests sign: two resources of each kind.
const (
	azureRGA     = "https://management.azure.com/subscriptions/00000000-0000-4000-8000-000000000001/resourceGroups/rg-a"
	azureRGB     = "https://management.azure.com/subscriptions/00000000-0000-4000-8000-000000000001/resourceGroups/rg-b"
	googlePA     = "https://cloudresourcemanager.googleapis.com/projects/p-a"
	googlePB     = "https://cloudresourcemanager.googleapis.com/projects/p-b"
	tailscaleDA  = "https://api.tailscale.com/api/v2/device/1001"
	tailscaleDB  = "https://api.tailscale.com/api/v2/device/1002"
	gitHubTarget = "https://github.com/acme/widgets"
)

// kindedSecret is a plain secret of the fixture's operator that declares the target kind kind
// (policy.TagTarget), none for "".
func kindedSecret(name, tier, kind string) memory.Secret {
	s := policytest.Secret(name, fixtureOperator, tier, strings.ToLower(name)+"-v1")
	if kind != "" {
		s.Tags[policy.TagTarget] = kind
	}
	return s
}

// TestATargetOfEachKindIsTakenOnlyByItsDeclaredKind: checkTarget takes a target of the kind a
// name declares (policy.TagTarget), for each of R12's four kinds, and records it: a GitHub one in
// target_account and target_repositories, any other in target_locations. A target of another kind
// than the one a name declares, and a target of a kind beyond GitHub's for a name that declares
// none, are refused ErrTargetRefused before anything is written, naming the kind. A request with
// no target is refused nowhere at Create: the judge hands one for a judged name to its person.
func TestATargetOfEachKindIsTakenOnlyByItsDeclaredKind(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key, _ := newFixture(t)
	retag(t, m,
		kindedSecret("GITHUB_KINDED", policy.TierAgent, record.TargetGitHubRepository),
		kindedSecret("AZURE_KINDED", policy.TierAgent, record.TargetAzureResourceGroup),
		kindedSecret("GOOGLE_KINDED", policy.TierAgent, record.TargetGoogleProject),
		kindedSecret("TAILSCALE_KINDED", policy.TierAgent, record.TargetTailscaleDevice),
	)
	rows := []struct {
		name, location string
	}{
		{"GITHUB_KINDED", gitHubTarget},
		{"AZURE_KINDED", azureRGA},
		{"GOOGLE_KINDED", googlePA},
		{"TAILSCALE_KINDED", tailscaleDA},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			granted, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, row.name, row.location), "")
			if err != nil || granted.GrantID == nil {
				t.Fatalf("Create(%s --target %s) = %+v, %v; want a grant", row.name, row.location, granted, err)
			}
			var account *string
			var repositories, locations []string
			if err := m.Store.Pool.QueryRow(t.Context(), `select target_account, target_repositories, target_locations from request_secrets where request_id=$1`, granted.ID).Scan(&account, &repositories, &locations); err != nil {
				t.Fatalf("read the recorded target: %v", err)
			}
			if row.name == "GITHUB_KINDED" {
				if account == nil || *account != "acme" || !slices.Equal(repositories, []string{"widgets"}) || locations != nil {
					t.Fatalf("request_secrets records %v %q %q; want acme, [widgets] and no target_locations", account, repositories, locations)
				}
			} else if account != nil || repositories != nil || !slices.Equal(locations, []string{row.location}) {
				t.Fatalf("request_secrets records %v %q %q; want no GitHub columns and target_locations [%s]", account, repositories, locations, row.location)
			}
			for _, other := range rows {
				if other.name == row.name {
					continue
				}
				refused, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, row.name, other.location), "")
				if !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "takes a target of kind") || refused.ID != "" {
					t.Errorf("Create(%s --target %s) = %+v, %v; want ErrTargetRefused naming the kind it takes", row.name, other.location, refused, err)
				}
			}
			if plain, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, row.name), ""); err != nil || plain.GrantID == nil {
				t.Errorf("Create(%s) with no target = %+v, %v; want a grant", row.name, plain, err)
			}
		})
	}
	for _, location := range []string{azureRGA, googlePA, tailscaleDA} {
		refused, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "AUTO_TOKEN", location), "")
		if !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "declares no target kind") || refused.ID != "" {
			t.Errorf("Create(AUTO_TOKEN --target %s) = %+v, %v; want ErrTargetRefused saying AUTO_TOKEN declares no target kind", location, refused, err)
		}
	}
	if refused, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "AUTO_TOKEN", gitHubTarget), ""); !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "no github block") || refused.ID != "" {
		t.Errorf("Create(AUTO_TOKEN --target acme/widgets) = %+v, %v; want ErrTargetRefused, as before, for a name with no github block and no kind", refused, err)
	}
}

// TestAGrantIsReusedOnlyForTheSameTargetLocations: a session that asks again for a name it holds a
// live grant of, for each of R12's kinds beyond GitHub's, gets that grant back only for the same
// location (request_secrets.target_locations, sameTarget): another resource of the kind, and no
// target, are new requests with grants of their own. A second ask of a human-tier name while the
// first waits joins it only for the same location; another is refused ErrRequestPending.
func TestAGrantIsReusedOnlyForTheSameTargetLocations(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key, _ := newFixture(t)
	retag(t, m,
		kindedSecret("AZURE_KINDED", policy.TierAgent, record.TargetAzureResourceGroup),
		kindedSecret("GOOGLE_KINDED", policy.TierAgent, record.TargetGoogleProject),
		kindedSecret("TAILSCALE_KINDED", policy.TierAgent, record.TargetTailscaleDevice),
		kindedSecret("PENDING_KINDED", policy.TierHuman, record.TargetGoogleProject),
	)
	for _, row := range []struct{ name, a, b string }{
		{"AZURE_KINDED", azureRGA, azureRGB},
		{"GOOGLE_KINDED", googlePA, googlePB},
		{"TAILSCALE_KINDED", tailscaleDA, tailscaleDB},
	} {
		t.Run(row.name, func(t *testing.T) {
			grants := map[string]string{}
			for _, ask := range []struct {
				label     string
				locations []string
			}{{"a", []string{row.a}}, {"b", []string{row.b}}, {"none", nil}} {
				request, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, row.name, ask.locations...), "")
				if err != nil || request.GrantID == nil {
					t.Fatalf("Create(%s, %s) = %+v, %v; want a grant", row.name, ask.label, request, err)
				}
				for other, grant := range grants {
					if grant == *request.GrantID {
						t.Fatalf("Create(%s, %s) got the grant of %s back; want a grant of its own", row.name, ask.label, other)
					}
				}
				grants[ask.label] = *request.GrantID
				again, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, row.name, ask.locations...), "")
				if err != nil || again.GrantID == nil || *again.GrantID != grants[ask.label] {
					t.Fatalf("Create(%s, %s) again = %+v, %v; want its live grant %s back", row.name, ask.label, again, err, grants[ask.label])
				}
			}
		})
	}

	first, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "PENDING_KINDED", googlePA), "")
	if err != nil || first.State != "pending" {
		t.Fatalf("Create(PENDING_KINDED --target p-a) = %+v, %v; want it pending", first, err)
	}
	if joined, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "PENDING_KINDED", googlePA), ""); err != nil || joined.ID != first.ID || !joined.Coalesced {
		t.Fatalf("Create(PENDING_KINDED --target p-a) again = %+v, %v; want it joined to %s", joined, err, first.ID)
	}
	if other, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "PENDING_KINDED", googlePB), ""); !errors.Is(err, ErrRequestPending) || other.ID != "" {
		t.Fatalf("Create(PENDING_KINDED --target p-b) = %+v, %v; want ErrRequestPending, not the request of another target", other, err)
	}
}

// TestAReleaseCarriesItsTargetLocations: a release of a grant whose request names a target of a
// kind beyond GitHub's answers that location as its locations, read back from
// request_secrets.target_locations, which Create wrote, as a GitHub target's are read back from
// its account and repositories; a grant of no target answers none. A location the store holds that
// no request could sign is refused rather than released.
func TestAReleaseCarriesItsTargetLocations(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key, _ := newFixture(t)
	retag(t, m,
		kindedSecret("AZURE_KINDED", policy.TierAgent, record.TargetAzureResourceGroup),
		kindedSecret("GOOGLE_KINDED", policy.TierAgent, record.TargetGoogleProject),
		kindedSecret("TAILSCALE_KINDED", policy.TierAgent, record.TargetTailscaleDevice),
		kindedSecret("GITHUB_KINDED", policy.TierAgent, record.TargetGitHubRepository),
	)
	for _, row := range []struct {
		name      string
		locations []string
	}{
		{"AZURE_KINDED", []string{azureRGA}},
		{"GOOGLE_KINDED", []string{googlePB}},
		{"TAILSCALE_KINDED", []string{tailscaleDA}},
		{"GITHUB_KINDED", []string{gitHubTarget}},
		{"TAILSCALE_KINDED", nil},
	} {
		request, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, row.name, row.locations...), "")
		if err != nil || request.GrantID == nil {
			t.Fatalf("Create(%s %q) = %+v, %v; want a grant", row.name, row.locations, request, err)
		}
		release, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
		if err != nil || !slices.Equal(release.Locations, row.locations) {
			t.Fatalf("Values of %s %q = %+v, %v; want the release to answer the locations %q", row.name, row.locations, release, err, row.locations)
		}
		if row.locations == nil {
			continue
		}
		var created map[string]any
		if err := m.Store.Pool.QueryRow(t.Context(), `select detail from audit where request_id=$1 and kind='request.created'`, request.ID).Scan(&created); err != nil {
			t.Fatalf("read the request.created row: %v", err)
		}
		if frozen, _ := created["target_locations"].([]any); len(frozen) != 1 || frozen[0] != row.locations[0] {
			t.Fatalf("request.created froze target_locations %v; want %q", created["target_locations"], row.locations)
		}
	}

	request, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "AZURE_KINDED", azureRGB), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(AZURE_KINDED --target rg-b) = %+v, %v; want a grant", request, err)
	}
	if _, err := m.Store.Pool.Exec(t.Context(), `update request_secrets set target_locations = $2 where request_id = $1`, request.ID, []string{strings.ToUpper(azureRGB)}); err != nil {
		t.Fatalf("break the recorded location: %v", err)
	}
	if release, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); err == nil || len(release.Values) != 0 {
		t.Fatalf("Values of a grant whose stored location no request could sign = %+v, %v; want a refusal and no value", release, err)
	}
}
