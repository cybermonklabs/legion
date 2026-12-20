// packages/envoy/internal/cipher/proxy/profile_test.go
// The proxy in front of the broker's own release of a GitHub profile: a real requests.Machine on
// a database of its own, whose github-app minter mints against proxyrulestest's GitHub stand-in, read
// by the rig's proxy where every other row of this package reads fakeGrants. The stand-in answers
// twice: on a plain service of its own, which the minter reaches, and as the service behind the
// bound host, which the command's calls reach through the proxy. Both are one GitHubStand, so a
// token the minter was answered is a token the repository route knows, with what it reaches: the
// stand-in's 200, its 404 and its 401 are what say which token the proxy swapped in and how far
// that token reaches.
//
// The proxy reads its rules from that broker (requests.Machine.AirlockRules): the profiles file's
// github kind on the rig's bound host, which the profile's source is behind by its proxy tag, and
// the profile's own allow, which narrows it. So what these rows read is the profile a person
// wrote, carried through every layer a release crosses: the policy, the target in the signed
// request, the minter, the split into slots and the swap.
package proxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/githubappjwt"
)

// fixturePrincipal normalizes this fixture's enrollment at a direct machine call's boundary.
func fixturePrincipal(t *testing.T, m *requests.Machine, enrollmentID string) requests.SessionPrincipal {
	t.Helper()
	row, _, err := (&enroll.Service{Store: m.Store}).Lookup(t.Context(), enrollmentID)
	if err != nil {
		t.Fatalf("read the fixture enrollment: %v", err)
	}
	return m.ProvedSession(proof.Subject{EnrollmentID: enrollmentID, Enrollment: row})
}

// The profile every row serves, and what its request names. profileSource is the github-app
// secret it is a profile of, an agent-tier secret of profileOperator, so a request is granted at
// once; its github-owners tag is policytest.FixtureGitHubOwners, acme and ada, and the App is
// installed on both (profileInstallations); its proxy tag names profileKind and it carries
// proxy-narrowed=true, since its one profile has an allow of its own. The target is one
// repository of ada's.
const (
	profileName       = "GITHUB_READ"
	profileSource     = "PROFILE_APP_KEY"
	profileOperator   = "ada@example.com"
	profileAudience   = "broker"
	profileTarget     = "https://github.com/ada/proofs"
	profileRepository = "/repos/ada/proofs"
)

// profileInstallations is the App's installation on each account, by account: what the stand-in's
// token route reads an installation id as.
var profileInstallations = map[string]int64{"acme": 41, "ada": 42}

// profileKind is the kind the profile's source is behind: the github kind as a profiles file
// declares it, on the rig's bound host, with no allow of its own and the default header, so the
// profile's allow alone bounds where the token may go.
const profileKind = "github"

// profileKindsJSON is the kinds part of every profiles file of these rows.
const profileKindsJSON = `[{"name": "` + profileKind + `", "hosts": ["` + boundHost + `"], "ways": ["swap", "mint"]}]`

// readProfile is the profiles file of the one profile under profileKindsJSON: permissions
// (readOnly, contents and metadata read, unless a row edits them) on both accounts, the value form
// value ("" for none, which is installations), and allow, the profile's own allow as JSON.
func readProfile(value, permissions, allow string) string {
	github := `"accounts": ["acme", "ada"], "permissions": ` + permissions
	if value != "" {
		github += `, "value": "` + value + `"`
	}
	return policytest.KindsFileOf(profileKindsJSON, `{"name": "`+profileName+`", "source": "`+profileSource+`", "github": {`+github+`}, "allow": `+allow+`}`)
}

// profiledSource is the github-app secret stored as source holds it: of profileOperator at agent
// tier, holding value, behind profileKind by its proxy tag and narrowed by its one profile.
func profiledSource(source, secretType, value string) memory.Secret {
	return policytest.Narrowed(policytest.Proxied(policytest.TypeSecret(source, profileOperator, policy.TierAgent, secretType, value), profileKind))
}

// readOnly is the permissions every row's profile asks for until a row edits them: contents at
// read, and the metadata at read every GitHub profile names.
const readOnly = `{"contents": "read", "metadata": "read"}`

// rolledGrants is the proxy's GrantSource over the broker it reads now: one requests.Machine, and
// another in its place once a row rolls the profiles file (roll), as the broker a profiles change
// rolls in reads one file and the broker before it another. The proxy behind it keeps what it
// held, so a row asks what that held answer is worth once the profile it was read under is gone.
type rolledGrants struct {
	machine atomic.Pointer[requests.Machine]
}

func (g *rolledGrants) AirlockConnection(ctx context.Context, placeholder string) (requests.AirlockConnection, error) {
	return g.machine.Load().AirlockConnection(ctx, placeholder)
}

func (g *rolledGrants) AirlockValues(ctx context.Context, grantID string) (map[string]requests.AirlockSecret, string, error) {
	return g.machine.Load().AirlockValues(ctx, grantID)
}

func (g *rolledGrants) PolicyVersion() string { return g.machine.Load().PolicyVersion() }

func (g *rolledGrants) AirlockAccessPlaceholder(ctx context.Context, grantID, name, slot string) (string, error) {
	return g.machine.Load().AirlockAccessPlaceholder(ctx, grantID, name, slot)
}

func (g *rolledGrants) ProxyGrantsOfEnrollment(ctx context.Context, enrollmentID, exceptGrantID string, names []string) ([]requests.AirlockConnection, error) {
	return g.machine.Load().ProxyGrantsOfEnrollment(ctx, enrollmentID, exceptGrantID, names)
}

func (g *rolledGrants) ProxyPlaceholderGrant(ctx context.Context, placeholder string) (string, error) {
	return g.machine.Load().ProxyPlaceholderGrant(ctx, placeholder)
}
func (g *rolledGrants) AirlockRules() proxyrules.Rules { return g.machine.Load().AirlockRules() }

func (g *rolledGrants) ScopeTokenRefused(ctx context.Context, token string) []string {
	return g.machine.Load().ScopeTokenRefused(ctx, token)
}

// profileRig is the rig with a broker behind its proxy: the store, the stored App key, the GitHub
// stand-in and the plain service its minter reaches it at, the grant source the proxy reads, and
// one live session of the world's person, which asks for the profile.
type profileRig struct {
	*rig
	st           *store.Store
	local        *memory.Store
	stand        *proxyrulestest.GitHubStand
	minting      *proxyrulestest.Service
	grants       *rolledGrants
	enrollmentID string
	key          *ecdsa.PrivateKey
}

// profileWorld is what a profile rig's broker serves beside its profiles file: the secrets its
// store holds, the person whose one live session asks, the hosts beside boundHost the stand-in
// answers as (newServedRig's also), and what the GitHub stand-in answers with.
type profileWorld struct {
	stored []memory.Secret
	person string
	hosts  []string
	github proxyrulestest.GitHubOptions
}

// readWorld is the world of the rows of the one profile of profileSource: that App, narrowed to
// its profile, profileOperator's session, and the stand-in on the bound host alone, installed on
// profileInstallations.
func readWorld() profileWorld {
	return profileWorld{
		stored: []memory.Secret{profiledSource(profileSource, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))},
		person: profileOperator,
		github: proxyrulestest.GitHubOptions{Installations: profileInstallations, DistinctTokens: true},
	}
}

// profileServices are the services the rig's broker registers: Legion's two, which a requesters
// tag or a profile's requesters may name.
var profileServices = []string{"legion-daemon", "legion-worker"}

// newProfileRig builds one serving file over world, with o as newRig takes it but for its grant
// source, which is the broker that serves file and whose rules the proxy reads.
func newProfileRig(t *testing.T, file string, world profileWorld, o Options) *profileRig {
	t.Helper()
	pr := &profileRig{
		st:     storetest.Open(t),
		local:  memory.New(world.stored...),
		stand:  proxyrulestest.NewGitHubStand(world.github),
		grants: &rolledGrants{},
	}
	minting, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in the minter reaches: %v", err)
	}
	t.Cleanup(minting.Close)
	minting.AnswerWith(pr.stand.Answer)
	pr.minting = minting
	pr.grants.machine.Store(pr.machine(t, file))
	o.Grants = pr.grants
	pr.rig = newServedRig(t, world.hosts, testRules(), o)
	pr.answerWith(pr.stand.Answer)
	pr.enrollmentID, pr.key = ciphertest.InsertSession(t, pr.st.Pool, world.person)
	return pr
}

// machine is a broker serving file over the rig's store and stored App key, as cmd/cipherd wires
// one: the live policy's rules as its airlock's, and a github-app minter and metadata reader, the
// production ones, aimed at the plain stand-in. It has no AirlockPod: a release whose check mints
// gives that token back, and the proxy's first call mints the token the rows read for itself.
func (pr *profileRig) machine(t *testing.T, file string) *requests.Machine {
	t.Helper()
	app := secrets.GitHubApp{Base: pr.minting.URL()}
	m := &requests.Machine{
		Store: pr.st, Policy: policytest.BoundProfiled(t, pr.local, pr.st, file, profileServices...), Secrets: pr.local,
		PendingTTL: 12 * time.Hour, Audience: profileAudience, Skew: time.Minute,
		Replay:  (&enroll.Service{Store: pr.st}).Replay,
		Minters: map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: app.Mint, Metadata: app.Metadata}},
		// Two strings the release carries to the session unread: the session in these rows is
		// the rig's own client, which is pointed at the rig's proxy and trusts its authority.
		AirlockProxyURL: "http://127.0.0.1:13381", ProxyRoots: func() string { return "-----BEGIN CERTIFICATE-----\nprofile-rig\n-----END CERTIFICATE-----\n" },
	}
	m.Chain = requests.NewChainVerifier(pr.st, profileAudience, time.Minute, m.Policy)
	return m
}

// roll has the proxy read a broker serving file in place of the one it reads, as the broker a
// profiles change rolls in does.
func (pr *profileRig) roll(t *testing.T, file string) {
	t.Helper()
	pr.grants.machine.Store(pr.machine(t, policytest.NextGeneration(t, pr.grants.machine.Load().Policy, file)))
}

// grant asks for name, narrowed to target where it names one ("" for none), as `cipher run <name>
// --target <target>` does, and releases the grant it gets at once as the session does: it answers
// the grant's id and what the release names behind the proxy for name.
func (pr *profileRig) grant(t *testing.T, name, target string) (grantID string, released *requests.AirlockRelease) {
	t.Helper()
	return pr.grantAs(t, pr.enrollmentID, pr.key, name, target, nil)
}

// grantAs is grant for the session enrollmentID, which signs with key, asking for a grant of
// lifetime seconds (nil for one that names none).
func (pr *profileRig) grantAs(t *testing.T, enrollmentID string, key *ecdsa.PrivateKey, name, target string, lifetime *int) (grantID string, released *requests.AirlockRelease) {
	t.Helper()
	m := pr.grants.machine.Load()
	var locations []string
	if target != "" {
		locations = []string{target}
	}
	signed, err := record.Sign(key, profileAudience, []record.AuthorizationDetail{{
		Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: locations,
	}}, "call GitHub through the proxy", "", lifetime, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	request, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signed, "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(%s) = %+v, %v; want a grant at once", name, request, err)
	}
	release, err := m.Values(t.Context(), *request.GrantID, enrollmentID, requests.ReleaseCall{})
	if err != nil {
		t.Fatalf("Values(%s): %v", name, err)
	}
	if release.Airlock == nil {
		t.Fatalf("the release names nothing behind the proxy: %+v", release)
	}
	if _, inline := release.Values[name]; inline {
		t.Fatalf("the release hands over %s's value itself; want it behind the proxy alone", name)
	}
	return *request.GrantID, release.Airlock
}

// placeholderOf is the one placeholder the release names for name, failing t unless it names
// exactly one slot, slot.
func placeholderOf(t *testing.T, released *requests.AirlockRelease, name, slot string) string {
	t.Helper()
	slots := released.Names[name].Slots
	if got := slices.Sorted(maps.Keys(slots)); !slices.Equal(got, []string{slot}) {
		t.Fatalf("the release names %s's slots %v; want %s alone, the one account the target names", name, got, slot)
	}
	return slots[slot]
}

// mintAsked is one access_tokens request the minter sent the stand-in: the installation it asked
// of and the body it sent, the fields secrets' githubAccessTokensBody writes.
type mintAsked struct {
	path         string
	Repositories []string          `json:"repositories"`
	Permissions  map[string]string `json:"permissions"`
}

// mintsAsked is every access_tokens request the minter has sent, in order.
func (pr *profileRig) mintsAsked(t *testing.T) []mintAsked {
	t.Helper()
	var asked []mintAsked
	for _, seen := range pr.minting.Requests() {
		if seen.Method != http.MethodPost || !strings.HasSuffix(seen.Path, "/access_tokens") {
			continue
		}
		read := mintAsked{path: seen.Path}
		if err := json.Unmarshal([]byte(seen.Body), &read); err != nil {
			t.Fatalf("the token request's body %q: %v", seen.Body, err)
		}
		asked = append(asked, read)
	}
	return asked
}

// reaches is the status the stand-in answers a direct read of path with token, past the proxy:
// 200 for a token it minted whose scope holds that repository, 404 for one whose scope does not,
// and 401 for a string it never minted.
func (pr *profileRig) reaches(t *testing.T, token, path string) int {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, pr.minting.URL()+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read %s from the stand-in: %v", path, err)
	}
	answer.Body.Close()
	return answer.StatusCode
}

// upstream is every request the service behind the bound host has been sent past the first
// from, as the stand-in recorded them.
func (pr *profileRig) upstream(from int) []seenRequest { return pr.requests()[from:] }

// TestTheProxyMintsTheProfilesScopeForTheTargetSlot: a GitHub profile behind the proxy is minted
// with the profile's permissions and the target's one account and repository, and the release
// names that account's slot alone: for the default value form, the installation's slot, which the
// session's release mints for its provider check (the target names a repository) and gives back,
// since the rig has no AirlockPod, and the proxy's read mints again when it first carries a call
// of the grant; for a value-token profile, the one value slot of the bare token, which the
// session's check mints as its scope's token and the proxy's read is served. The token the proxy
// swaps in reaches the target's repository and no other.
//
// The named revert: mint the source owner-wide in AirlockValues (drop the grant's target before
// its read), and the proxy's mint names no repository and both accounts, so this fails.
func TestTheProxyMintsTheProfilesScopeForTheTargetSlot(t *testing.T) {
	for _, c := range []struct {
		name, value, slot string
		// mints is how many tokens the session's release and the proxy's read mint between them.
		mints int
	}{
		{"installations", "", requests.SlotGitHubPrefix + "ada", 2},
		{"token", githubname.ValueToken, requests.SlotValue, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			pr := newProfileRig(t, readProfile(c.value, readOnly, `[{"method": "GET", "pathPrefix": "/repos/"}]`), readWorld(), Options{})
			before := len(pr.mintsAsked(t))
			_, released := pr.grant(t, profileName, profileTarget)
			placeholder := placeholderOf(t, released, profileName, c.slot)
			client := pr.client(released.ProxyPassword)

			answer, body := pr.get(client, "https://"+boundHost+profileRepository, "Authorization", "Bearer "+placeholder)
			if answer.StatusCode != http.StatusOK {
				t.Fatalf("GET %s through the proxy = %d %s; want 200, the stand-in reading a token it minted for that repository", profileRepository, answer.StatusCode, body)
			}
			minted := pr.mintsAsked(t)[before:]
			if len(minted) != c.mints {
				t.Fatalf("the release and the proxy's read minted %d tokens: %+v; want %d, of the target's account", len(minted), minted, c.mints)
			}
			want := mintAsked{path: "/app/installations/42/access_tokens", Repositories: []string{"proofs"}, Permissions: map[string]string{"contents": "read", "metadata": "read"}}
			for _, got := range minted {
				if got.path != want.path || !slices.Equal(got.Repositories, want.Repositories) || !maps.Equal(got.Permissions, want.Permissions) {
					t.Errorf("a mint asked %+v; want ada's installation, the target's repository and the profile's permissions, %+v", got, want)
				}
			}
			for _, outside := range []string{"/repos/ada/widgets", "/repos/acme/proofs"} {
				if answer, body := pr.get(client, "https://"+boundHost+outside, "Authorization", "Bearer "+placeholder); answer.StatusCode != http.StatusNotFound {
					t.Errorf("GET %s through the proxy = %d %s; want 404, a repository the target's token does not reach", outside, answer.StatusCode, body)
				}
			}
			if again := pr.mintsAsked(t)[before:]; len(again) != c.mints {
				t.Errorf("the release and three calls minted %d tokens; want %d, the proxy holding the one it read", len(again), c.mints)
			}
		})
	}
}

// TestTheProxySwapsAProfileTokenOnlyIntoAllowedRequests: the profile's proxy block is the whole of
// where its token may go. A call the block allows has the placeholder in Authorization swapped
// for the minted token; a call of a method or a path outside the block's allow list is refused at
// the proxy and reaches no service; and a call carrying the placeholder in a header the block does
// not name is refused too, since the placeholder would leave the proxy, so the token is in no
// header but the ones the block names. That refusal's line names the grant, as the broker's own
// read of the placeholder answers it (ProxyPlaceholderGrant).
//
// The named revert: drop the profile's allow on its way into its binding (policy's proxyRules), or
// the decision's read of it (proxyrules.check), and the refused calls are carried with the token,
// so this fails.
func TestTheProxySwapsAProfileTokenOnlyIntoAllowedRequests(t *testing.T) {
	pr := newProfileRig(t, readProfile(githubname.ValueToken, readOnly, `[{"method": "GET", "pathPrefix": "/repos/ada/"}]`), readWorld(), Options{})
	grantID, released := pr.grant(t, profileName, profileTarget)
	placeholder := placeholderOf(t, released, profileName, requests.SlotValue)
	client := pr.client(released.ProxyPassword)

	answer, body := pr.get(client, "https://"+boundHost+profileRepository, "Authorization", "Bearer "+placeholder)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("an allowed GET = %d %s; want 200, the stand-in reading the token the proxy swapped in", answer.StatusCode, body)
	}
	allowed := pr.upstream(0)
	if len(allowed) != 1 {
		t.Fatalf("the service was sent %d requests; want the allowed one", len(allowed))
	}
	token, swapped := strings.CutPrefix(allowed[0].Header.Get("Authorization"), "Bearer ")
	if !swapped || token == "" || token == placeholder || pr.reaches(t, token, profileRepository) != http.StatusOK {
		t.Fatalf("the allowed call reached the service with Authorization %q; want Bearer and a token the stand-in minted for the target", allowed[0].Header.Get("Authorization"))
	}

	for _, refused := range []struct{ name, method, path, reason string }{
		{"a method the profile does not allow", http.MethodPost, profileRepository, "not allowed by the profile's rule"},
		{"a path the profile does not allow", http.MethodGet, "/repos/acme/proofs", "not allowed by the profile's rule"},
		{"a dot segment back out of the allowed prefix", http.MethodGet, "/repos/ada/../acme/proofs", "path has a dot segment"},
	} {
		sent := len(pr.requests())
		refusals := len(pr.logs.refusals())
		answer, body := pr.do(client, refused.method, "https://"+boundHost+refused.path, "", "Authorization", "Bearer "+placeholder)
		if answer.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %s %s = %d %s; want 403 at the proxy", refused.name, refused.method, refused.path, answer.StatusCode, body)
		}
		if got := pr.upstream(sent); len(got) != 0 {
			t.Errorf("%s: the service was sent %+v; want nothing, since the proxy refused the call", refused.name, got)
		}
		lines := pr.logs.refusals()[refusals:]
		if len(lines) != 1 || lines[0].fields["code"] != codeNotAllowed || lines[0].fields["reason"] != refused.reason {
			t.Errorf("%s: the refusal logged %+v; want one line, %s, %q", refused.name, lines, codeNotAllowed, refused.reason)
		}
	}

	// The placeholder in a header the block does not name: refused, nothing reaches the service,
	// and the line names the grant the broker minted the placeholder for.
	sent := len(pr.requests())
	refusals := len(pr.logs.refusals())
	if answer, body := pr.get(client, "https://"+boundHost+profileRepository, "X-Api-Token", placeholder); answer.StatusCode != http.StatusForbidden {
		t.Errorf("a GET carrying the placeholder in X-Api-Token = %d %s; want 403 at the proxy, since no token was swapped in", answer.StatusCode, body)
	}
	if got := pr.upstream(sent); len(got) != 0 {
		t.Fatalf("the service was sent %+v; want nothing: the placeholder would have left the proxy", got)
	}
	if lines := pr.logs.refusals()[refusals:]; len(lines) != 1 || lines[0].fields["code"] != codePlaceholderLeft || lines[0].fields["placeholder_grant"] != grantID {
		t.Errorf("the refusal logged %+v; want one line, %s, naming grant %s", lines, codePlaceholderLeft, grantID)
	}
}

// TestAnEditedProfileEndsTheProxysHeldToken: the proxy holds a grant's token under the policy
// version it was read under, and that version carries the profile's digest. Once the profiles
// file is edited - here the profile asks for one more permission - the proxy reads the grant
// again rather than spend the token it holds, and that read ends the grant, whose profile is no
// longer the one it was decided under: the next call is refused 407 and reaches no service, and
// nothing is minted for it.
//
// The negative control: Options.KeepValues holds the read answer past a moved version, and the
// call is then carried with the old token, so this fails.
func TestAnEditedProfileEndsTheProxysHeldToken(t *testing.T) {
	allow := `[{"method": "GET", "pathPrefix": "/repos/"}]`
	pr := newProfileRig(t, readProfile(githubname.ValueToken, readOnly, allow), readWorld(), Options{})
	grantID, released := pr.grant(t, profileName, profileTarget)
	placeholder := placeholderOf(t, released, profileName, requests.SlotValue)
	client := pr.client(released.ProxyPassword)
	if answer, body := pr.get(client, "https://"+boundHost+profileRepository, "Authorization", "Bearer "+placeholder); answer.StatusCode != http.StatusOK {
		t.Fatalf("the first call = %d %s; want 200", answer.StatusCode, body)
	}

	pr.roll(t, readProfile(githubname.ValueToken, `{"contents": "read", "metadata": "read", "pull_requests": "read"}`, allow))
	sent, minted, refusals := len(pr.requests()), len(pr.mintsAsked(t)), len(pr.logs.refusals())
	answer, body := pr.get(client, "https://"+boundHost+profileRepository, "Authorization", "Bearer "+placeholder)
	if answer.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("a call after the profile's edit = %d %s; want 407, the grant ended", answer.StatusCode, body)
	}
	if lines := pr.logs.refusals()[refusals:]; len(lines) != 1 || lines[0].fields["code"] != codeGrantNotLive {
		t.Errorf("the refusal logged %+v; want one line, %s", lines, codeGrantNotLive)
	}
	if got := pr.upstream(sent); len(got) != 0 {
		t.Errorf("the service was sent %+v after the edit; want nothing, the held token spent on no call", got)
	}
	if got := len(pr.mintsAsked(t)) - minted; got != 0 {
		t.Errorf("the read after the edit minted %d tokens; want none for a grant it ended", got)
	}
	var revokedBy *string
	if err := pr.st.Pool.QueryRow(t.Context(), `select revoked_by from grants where id = $1`, grantID).Scan(&revokedBy); err != nil {
		t.Fatalf("read the grant: %v", err)
	}
	if revokedBy == nil || *revokedBy != requests.GrantEndedActor {
		t.Errorf("the grant's revoked_by = %v; want %s, the release check that ended it", revokedBy, requests.GrantEndedActor)
	}
}

// TestAGitBasicAuthPlaceholderIsSwappedForAProfileToken: git sends a GitHub token as the password
// of a Basic credential whose user is x-access-token, which is how a session's clone runs under a
// value-token profile through the proxy. The proxy swaps the placeholder inside that credential
// (airlock.substitute) and re-encodes it, so the service reads x-access-token and the minted
// token, a token of the target's repository, and no placeholder.
func TestAGitBasicAuthPlaceholderIsSwappedForAProfileToken(t *testing.T) {
	pr := newProfileRig(t, readProfile(githubname.ValueToken, readOnly, `[{"method": "GET", "pathPrefix": "/ada/proofs.git/"}]`), readWorld(), Options{})
	_, released := pr.grant(t, profileName, profileTarget)
	held := placeholderOf(t, released, profileName, requests.SlotValue)
	client := pr.client(released.ProxyPassword)

	credential := gitBasic(held)
	// The stand-in serves no git route, and answers it 404: what this row reads is what the
	// service was sent, which the proxy carried.
	if answer, body := pr.get(client, "https://"+boundHost+"/ada/proofs.git/info/refs?service=git-upload-pack", "Authorization", credential); answer.StatusCode != http.StatusNotFound {
		t.Fatalf("git's GET = %d %s; want the stand-in's 404 for a route it does not serve, carried by the proxy", answer.StatusCode, body)
	}
	sent := pr.upstream(0)
	if len(sent) != 1 {
		t.Fatalf("the service was sent %d requests; want git's one", len(sent))
	}
	scheme, encoded, _ := strings.Cut(sent[0].Header.Get("Authorization"), " ")
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if scheme != "Basic" || err != nil {
		t.Fatalf("the service read Authorization %q; want a Basic credential", sent[0].Header.Get("Authorization"))
	}
	user, token, _ := strings.Cut(string(decoded), ":")
	if user != "x-access-token" || token == "" || token == held {
		t.Fatalf("the service read the credential %q; want x-access-token and the minted token", decoded)
	}
	if got := pr.reaches(t, token, profileRepository); got != http.StatusOK {
		t.Errorf("the swapped token reads %s = %d; want 200, a token the stand-in minted for the target", profileRepository, got)
	}
	if got := pr.reaches(t, token, "/repos/ada/widgets"); got != http.StatusNotFound {
		t.Errorf("the swapped token reads /repos/ada/widgets = %d; want 404, outside the target", got)
	}
	for name, values := range sent[0].Header {
		for _, value := range values {
			if strings.Contains(value, placeholder.Prefix) {
				t.Errorf("the service read a placeholder in %s: %q", name, value)
			}
		}
	}
}

// The person and the host of the /app rows and the role row: alice's session asks, and the github
// kind binds GitHub's API host beside the rig's bound host, which is then a second bound host that
// is no API host.
const (
	appPerson  = "alice@example.com"
	gitHubHost = "api.github.com"
)

// appKindsJSON is the kinds part of the profiles files of the /app rows and the role row: the
// github kind on the bound host and GitHub's API host, with no allow of its own.
const appKindsJSON = `[{"name": "` + profileKind + `", "hosts": ["` + boundHost + `", "` + gitHubHost + `"], "ways": ["swap", "mint"]}]`

// appFile is a profiles file of the /app rows and the role row: the namespace legion, which
// Legion's App is in, appKindsJSON, and profiles.
func appFile(profiles ...string) string {
	return policytest.Declaring(policytest.KindsFileOf(appKindsJSON, profiles...), "legion")
}

// appWorld is the world of the /app rows and the role row: stored, appPerson's session, and the
// stand-in answering as GitHub's API host beside the bound host, installed on
// profileInstallations, verifying the App's JSON Web Token with appKey, and giving acme the
// repositories gadgets and widgets.
func appWorld(t *testing.T, stored ...memory.Secret) profileWorld {
	return profileWorld{stored: stored, person: appPerson, hosts: []string{gitHubHost}, github: proxyrulestest.GitHubOptions{
		Installations: profileInstallations, DistinctTokens: true, AppKey: appKey(t),
		Repositories: map[string][]string{"acme": {"gadgets", "widgets"}},
	}}
}

// appKey is the public half of the App key policytest.TypeValue's github-app value holds, which
// the minter signs the App's JSON Web Token with.
func appKey(t *testing.T) *rsa.PublicKey {
	t.Helper()
	var value struct {
		PrivateKey string `json:"private_key"`
	}
	if err := json.Unmarshal([]byte(policytest.TypeValue(policy.TypeGitHubApp)), &value); err != nil {
		t.Fatalf("read the fixture's github-app value: %v", err)
	}
	key, err := githubappjwt.ParseKey(value.PrivateKey)
	if err != nil {
		t.Fatalf("read the fixture's App key: %v", err)
	}
	return &key.PublicKey
}

// appClaims is the issuer of the App's JSON Web Token that authorization carries as its bearer,
// and how long that token is signed for, its exp less its iat, failing t unless key verifies its
// RS256 signature.
func appClaims(t *testing.T, key *rsa.PublicKey, authorization string) (issuer string, signedFor time.Duration) {
	t.Helper()
	token, _ := strings.CutPrefix(authorization, "Bearer ")
	issuer, signedFor, err := proxyrulestest.AppJWTClaims(key, token)
	if err != nil {
		t.Fatalf("the bearer the service read is no App's JSON Web Token its key verifies: %v", err)
	}
	return issuer, signedFor
}

// TestAWordGetsNoAppToken: a profile whose github.value is app, github.alice.app, has the App's own
// JSON Web Token swapped for its placeholder in a GET or a HEAD under /app on GitHub's API host
// alone: the stand-in answers GET and HEAD /app 200, and GET /app/installations, each reading a
// bearer the App's key verifies, issued by the App and signed for at most ten minutes. Every other
// request carrying that placeholder is refused 403 APP_TOKEN_REFUSED, naming the rule, and reaches
// no service: another method under /app, a path outside /app or one that reads apart from it, a
// method override, and /app on the second bound host, which is no API host. A word of the same App,
// github.alice.push, gets its installation token under /app, as on any other path, which the
// stand-in refuses 401: a word never gets the App's token.
//
// The negative control: drop the /app rule from serveBound, and POST
// /app/installations/1/access_tokens reaches the stand-in with the App's token, so this fails.
func TestAWordGetsNoAppToken(t *testing.T) {
	alice := policytest.Proxied(policytest.TypeSecret("github.alice", appPerson, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), profileKind)
	world := appWorld(t, alice)
	pr := newProfileRig(t, appFile(
		`{"name": "github.alice.app", "source": "github.alice", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}, "value": "app"}}`,
	), world, Options{})
	key := world.github.AppKey
	_, app := pr.grant(t, "github.alice.app", "")
	appHeld := placeholderOf(t, app, "github.alice.app", requests.SlotValue)
	appClient := pr.client(app.ProxyPassword)

	for _, row := range []struct{ method, path string }{
		{http.MethodGet, "/app"},
		{http.MethodHead, "/app"},
		{http.MethodGet, "/app/installations"},
	} {
		sent := len(pr.requests())
		if answer, body := pr.do(appClient, row.method, "https://"+gitHubHost+row.path, "", "Authorization", "Bearer "+appHeld); answer.StatusCode != http.StatusOK {
			t.Errorf("%s %s under github.alice.app = %d %s; want 200, the stand-in reading the App's token", row.method, row.path, answer.StatusCode, body)
		}
		got := pr.upstream(sent)
		if len(got) != 1 || got[0].Method != row.method || got[0].Path != row.path {
			t.Fatalf("%s %s under github.alice.app reached the service as %+v; want that one request", row.method, row.path, got)
		}
		if issuer, signedFor := appClaims(t, key, got[0].Header.Get("Authorization")); issuer != "123456" || signedFor <= 0 || signedFor > 10*time.Minute {
			t.Errorf("%s %s carried an App token issued by %q, signed for %s; want the App 123456, for at most ten minutes", row.method, row.path, issuer, signedFor)
		}
	}

	const reason = "the App's JSON Web Token goes into GET and HEAD under /app on " + gitHubHost + " alone"
	for _, row := range []struct {
		name, method, target string
		headers              []string
	}{
		{"an installation token's request", http.MethodPost, "https://" + gitHubHost + "/app/installations/1/access_tokens", nil},
		{"a webhook redelivery without its selector", http.MethodPost, "https://" + gitHubHost + "/app/hook/deliveries/73/attempts", nil},
		{"a delete of an installation", http.MethodDelete, "https://" + gitHubHost + "/app/installations/1", nil},
		{"a change to the App's hook", http.MethodPatch, "https://" + gitHubHost + "/app/hook/config", nil},
		{"a PUT of /app", http.MethodPut, "https://" + gitHubHost + "/app", nil},
		{"an OPTIONS of /app", http.MethodOptions, "https://" + gitHubHost + "/app", nil},
		{"a PROPFIND of /app", "PROPFIND", "https://" + gitHubHost + "/app", nil},
		{"a path that only starts with /app", http.MethodGet, "https://" + gitHubHost + "/application", nil},
		{"the apps route", http.MethodGet, "https://" + gitHubHost + "/apps/x", nil},
		{"the app manifests route", http.MethodGet, "https://" + gitHubHost + "/app-manifests/x", nil},
		{"an empty segment before /app", http.MethodGet, "https://" + gitHubHost + "//app", nil},
		{"an empty segment under /app", http.MethodGet, "https://" + gitHubHost + "/app//installations", nil},
		{"an encoded slash after /app", http.MethodGet, "https://" + gitHubHost + "/app%2finstallations", nil},
		{"a backslash under /app", http.MethodGet, "https://" + gitHubHost + "/app/x%5c..%5crepos", nil},
		{"a double-encoded slash under /app", http.MethodGet, "https://" + gitHubHost + "/app/x%252frepos", nil},
		{"a dot segment with a parameter under /app", http.MethodGet, "https://" + gitHubHost + "/app/..;x/repos", nil},
		{"a method override header", http.MethodGet, "https://" + gitHubHost + "/app", []string{"X-HTTP-Method-Override", http.MethodPost}},
		{"a _method parameter", http.MethodGet, "https://" + gitHubHost + "/app?_method=POST", nil},
		{"a repository read", http.MethodGet, "https://" + gitHubHost + "/repos/acme/widgets", nil},
		{"/app on a bound host that is no API host", http.MethodGet, "https://" + boundHost + "/app", nil},
	} {
		sent, refusals := len(pr.requests()), len(pr.logs.refusals())
		answer, body := pr.do(appClient, row.method, row.target, "", append([]string{"Authorization", "Bearer " + appHeld}, row.headers...)...)
		if answer.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %s %s under github.alice.app = %d %s; want 403 at the proxy", row.name, row.method, row.target, answer.StatusCode, body)
		}
		if got := pr.upstream(sent); len(got) != 0 {
			t.Errorf("%s: %s %s under github.alice.app reached the service as %+v; want nothing", row.name, row.method, row.target, got)
		}
		if lines := pr.logs.refusals()[refusals:]; len(lines) != 1 || lines[0].fields["code"] != codeAppTokenRefused || lines[0].fields["reason"] != reason {
			t.Errorf("%s: %s %s under github.alice.app logged %+v; want one line, %s, %q", row.name, row.method, row.target, lines, codeAppTokenRefused, reason)
		}
	}

	_, word := pr.grant(t, "github.alice.push", "https://github.com/acme")
	wordHeld := placeholderOf(t, word, "github.alice.push", requests.SlotValue)
	wordClient := pr.client(word.ProxyPassword)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		sent := len(pr.requests())
		if answer, body := pr.do(wordClient, method, "https://"+gitHubHost+"/app", "", "Authorization", "Bearer "+wordHeld); answer.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s /app under github.alice.push = %d %s; want the stand-in's 401 to an installation token", method, answer.StatusCode, body)
		}
		got := pr.upstream(sent)
		if len(got) != 1 {
			t.Fatalf("%s /app under github.alice.push reached the service %d times; want once", method, len(got))
		}
		token, swapped := strings.CutPrefix(got[0].Header.Get("Authorization"), "Bearer ")
		if !swapped || token == wordHeld || pr.reaches(t, token, "/repos/acme/widgets") != http.StatusOK {
			t.Errorf("%s /app under github.alice.push carried Authorization %q; want the word's installation token of acme", method, got[0].Header.Get("Authorization"))
		}
	}
}

// TestARoleGrantReachesOneRepository: a grant of Legion's word github.legion.push that targets one
// repository, acme/widgets, is minted for that repository alone, so GitHub's listing of what the
// token reaches, read through the proxy, names acme/widgets alone, though the App's installation on
// acme reaches gadgets as well. github.legion's requesters name the rig's person beside
// legion-daemon, since the proxy rig's session is a person's.
//
// The negative control: drop the grant's target, and the listing names gadgets too.
func TestARoleGrantReachesOneRepository(t *testing.T) {
	legion := policytest.Proxied(policytest.TypeSecret("github.legion", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), profileKind)
	legion.Tags[policy.TagGitHubOwners] = "acme"
	legion.Tags[policy.TagRequesters] = appPerson + " legion-daemon"
	pr := newProfileRig(t, appFile(), appWorld(t, legion), Options{})
	_, released := pr.grant(t, "github.legion.push", "https://github.com/acme/widgets")
	held := placeholderOf(t, released, "github.legion.push", requests.SlotValue)

	answer, body := pr.get(pr.client(released.ProxyPassword), "https://"+gitHubHost+"/installation/repositories", "Authorization", "Bearer "+held)
	var listed struct {
		TotalCount   int `json:"total_count"`
		Repositories []struct {
			FullName string `json:"full_name"`
		} `json:"repositories"`
	}
	if answer.StatusCode != http.StatusOK || json.Unmarshal([]byte(body), &listed) != nil {
		t.Fatalf("GET /installation/repositories under github.legion.push = %d %s; want 200 and a listing", answer.StatusCode, body)
	}
	var reached []string
	for _, repository := range listed.Repositories {
		reached = append(reached, repository.FullName)
	}
	if listed.TotalCount != 1 || !slices.Equal(reached, []string{"acme/widgets"}) {
		t.Errorf("the token of github.legion.push --target acme/widgets reaches %d repositories, %v; want acme/widgets alone", listed.TotalCount, reached)
	}
}
