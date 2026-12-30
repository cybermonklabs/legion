package requests_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
)

// fixturePrincipal normalizes fixture enrollment data for a direct request-machine call.
func fixturePrincipal(t *testing.T, m *requests.Machine, enrollmentID string) requests.SessionPrincipal {
	t.Helper()
	row, _, err := (&enroll.Service{Store: m.Store}).Lookup(t.Context(), enrollmentID)
	if err != nil {
		t.Fatalf("read the fixture enrollment: %v", err)
	}
	return m.ProvedSession(proof.Subject{EnrollmentID: enrollmentID, Enrollment: row})
}

const (
	// checkAudience is the broker's public URL every request object is signed for.
	checkAudience = "broker"
	// checkOperator is the person whose box the fixture's session runs on, and the owner and
	// approver of every secret below; checkOutsider is a second person, who owns none of them.
	checkOperator = "sami@example.com"
	checkOutsider = "alice@example.com"
)

// The accounts the fixture's App can be installed on. Both are in the github-owners tag every
// policytest type secret carries (policytest.FixtureGitHubOwners), so a profile of either is one
// the policy serves and GitHub alone decides. standInOwner is the account every fixture below
// installs the App on. otherOwner is the second account that tag lists, which each test installs
// or leaves alone as it needs.
const (
	standInOwner      = "ada"
	otherOwner        = "acme"
	standInRepository = "proofs"
)

// gitHubStand is the GitHub the fixture's github-app minter reaches: proxyrulestest's own stand-in
// on a plain service of its own, plus a hook over its token route for the trouble no stand-in
// answer holds — an answer that is no verdict on a profile's scope (a 500, a rate limit) and one
// that comes after the check's own bound. The hook is held under the same lock as the count,
// since the minter calls the route from the goroutine under test while the test installs it.
type gitHubStand struct {
	*proxyrulestest.GitHubStand
	service *proxyrulestest.Service

	mu    sync.Mutex
	asked int
	hook  func(w http.ResponseWriter, nth int) bool
}

// newGitHubStand starts one, answering ordinarily for the installations it is given, and closes
// it when t ends.
func newGitHubStand(t *testing.T, installations map[string]int64) *gitHubStand {
	t.Helper()
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	stand := &gitHubStand{
		GitHubStand: proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: installations}),
		service:     service,
	}
	service.AnswerWith(stand.answer)
	return stand
}

// answer is the stand-in's own answer, with this test's hook given each token request first: a
// hook that answered one is the whole answer, and every other request reaches the stand-in.
func (g *gitHubStand) answer(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
	if isTokenRequest(seen) {
		g.mu.Lock()
		g.asked++
		nth, hook := g.asked, g.hook
		g.mu.Unlock()
		if hook != nil && hook(w, nth) {
			return true
		}
	}
	return g.GitHubStand.Answer(w, r, seen)
}

// answersTokensWith installs that hook: it is given each token request's number, counted from
// one, and reports whether it answered it.
func (g *gitHubStand) answersTokensWith(hook func(w http.ResponseWriter, nth int) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hook = hook
}

// tokenRequests is every token request the stand-in was sent, which is what a check that reached
// GitHub leaves behind and a check that never ran leaves none of.
func (g *gitHubStand) tokenRequests() []proxyrulestest.Request {
	var asked []proxyrulestest.Request
	for _, seen := range g.service.Requests() {
		if isTokenRequest(seen) {
			asked = append(asked, seen)
		}
	}
	return asked
}

// revokedTokens is every credential given back to the stand-in, in order: GitHub's revoke names
// the token itself in its Authorization header and nothing else, so this is exactly what a
// caller minted and did not keep.
func (g *gitHubStand) revokedTokens() []string {
	var given []string
	for _, seen := range g.service.Requests() {
		if seen.Method == http.MethodDelete && seen.Path == "/installation/token" {
			given = append(given, strings.TrimPrefix(seen.Header.Get("Authorization"), "Bearer "))
		}
	}
	return given
}

// isTokenRequest reports whether a recorded request is GitHub's access_tokens route, the one call
// that mints.
func isTokenRequest(seen proxyrulestest.Request) bool {
	return seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens")
}

// profileFixture is a broker with one live box session of checkOperator
// and the stand-in behind a real github-app minter. Its secrets are four github-app secrets of
// one App — APP_KEY and OTHER_APP_KEY, human tier, which the policy sends to their owner and whose
// profiles are therefore checked; AUTO_APP_KEY, agent tier, which the policy grants at once; and
// UNLISTED_APP_KEY, which a requesters tag naming somebody else turns into a denial — beside
// PLAIN_KEY, a stored secret of the same owner and tier, which is the request that names no GitHub
// profile at all. Each App is served through a profile of its own name: the github block a test
// gives it (profileFixtureOptions.github), else policytest.AppProfile's. loader is the policy's
// loader as the fixture built it, before its first load, which onClock loads again on another
// clock.
type profileFixture struct {
	*requests.Machine
	enrollmentID string
	key          *ecdsa.PrivateKey
	stand        *gitHubStand
	loader       policy.Loader
}

// appNames are the github-app secrets of every profileFixture.
var appNames = []string{"APP_KEY", "OTHER_APP_KEY", "AUTO_APP_KEY", "UNLISTED_APP_KEY"}

// newProfileFixture builds one against a stand-in installed on installations, serving each App by
// a profile of its own name whose github block is github's entry for it, or policytest.AppProfile's.
func newProfileFixture(t *testing.T, installations map[string]int64, github map[string]string) *profileFixture {
	t.Helper()
	return newProfileFixtureOn(t, storetest.Open(t), installations, github)
}

func newProfileFixtureOn(t *testing.T, st *store.Store, installations map[string]int64, github map[string]string) *profileFixture {
	t.Helper()
	value := standInAppValue(t)
	unlisted := policytest.TypeSecret("UNLISTED_APP_KEY", checkOperator, policy.TierAgent, policy.TypeGitHubApp, value)
	unlisted.Tags[policy.TagRequesters] = checkOutsider
	local := memory.New(
		policytest.TypeSecret("APP_KEY", checkOperator, policy.TierHuman, policy.TypeGitHubApp, value),
		policytest.TypeSecret("OTHER_APP_KEY", checkOperator, policy.TierHuman, policy.TypeGitHubApp, value),
		policytest.TypeSecret("AUTO_APP_KEY", checkOperator, policy.TierAgent, policy.TypeGitHubApp, value),
		unlisted,
		policytest.Secret("PLAIN_KEY", checkOperator, policy.TierHuman, "plain-v1"),
	)
	profiles := make([]string, len(appNames))
	for i, name := range appNames {
		profiles[i] = policytest.AppProfile(name)
		if block, set := github[name]; set {
			profiles[i] = `{"name": "` + name + `", "github": ` + block + `}`
		}
	}
	enrollmentID, key := newEnrollment(t, st)
	stand := newGitHubStand(t, installations)
	loader := policytest.Loader(local)
	loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(profiles...))
	machine := &requests.Machine{
		Store:      st,
		Policy:     policytest.Bound(t, loader, st, nil),
		Secrets:    local,
		PendingTTL: 12 * time.Hour,
		Audience:   checkAudience,
		Skew:       time.Minute,
		Replay:     replayer(st),
		Minters:    map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: secrets.GitHubApp{Base: stand.service.URL()}.Mint, Metadata: secrets.GitHubApp{Base: stand.service.URL()}.Metadata}},
	}
	machine.Chain = requests.NewChainVerifier(st, checkAudience, time.Minute, machine.Policy)
	return &profileFixture{Machine: machine, enrollmentID: enrollmentID, key: key, stand: stand, loader: loader}
}

// onClock sets clk as f's clock and gives f a policy of its own loader on the same clock, with a
// chain verifier that reads it, as cmd/cipherd gives the machine and its Current one clock: an
// approval's and a release's age bound (requests.PolicyAgeLimit) reads the policy's full
// validation on the clock the row moves. The new policy's first load finds the fixture's revision
// unchanged and only validates it, at clk's time.
func (f *profileFixture) onClock(t *testing.T, clk clock.Clock) {
	t.Helper()
	f.Clock = clk
	f.Policy = policytest.Bound(t, f.loader, f.Store, clk)
	f.Chain = requests.NewChainVerifier(f.Store, checkAudience, time.Minute, f.Policy)
}

// skippedChecks are the NarrowingCheckSkippedMessage records capture holds, in the order the
// check wrote them, each as its attributes with every value as its text.
func skippedChecks(capture *logtest.Recorder) []map[string]string {
	var lines []map[string]string
	for _, r := range capture.Records() {
		if r.Message != requests.NarrowingCheckSkippedMessage {
			continue
		}
		attrs := map[string]string{}
		r.Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.String(); return true })
		lines = append(lines, attrs)
	}
	return lines
}

// standInAppValue is a github-app secret's stored value for the stand-in: the App id it answers
// for, and a key of this test's own, which the minter signs its App JWT with.
func standInAppValue(t *testing.T) string {
	t.Helper()
	_, pemText := githubtest.Key(t)
	value, err := json.Marshal(map[string]string{"app_id": "123456", "private_key": pemText})
	if err != nil {
		t.Fatalf("encode the github-app secret: %v", err)
	}
	return string(value)
}

// newEnrollment inserts one live box session of checkOperator, under a launcher credential of
// their own, and answers its id and the key its request objects are signed with. The rows are
// written directly, as this package's own fixtures write them: enroll.Service is exercised by
// the enrollment routes' tests, and a request needs only a live row to be verified against.
func newEnrollment(t *testing.T, st *store.Store) (string, *ecdsa.PrivateKey) {
	t.Helper()
	ctx := context.Background()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the enrollment key: %v", err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	credentialID := uuid.NewString()
	if _, err := st.Pool.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,'devbox-test',$3,'{}'::jsonb, now() + interval '30 days')`, credentialID, checkOperator, uuid.NewString()); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	id := uuid.NewString()
	if _, err := st.Pool.Exec(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1,'session',$2,$3,$4,$5, now() + interval '1 hour')`, id, "box-"+t.Name(), checkOperator, thumbprint, credentialID); err != nil {
		t.Fatalf("insert enrollments: %v", err)
	}
	return id, key
}

// replayer is the Machine.Replay seam over the proof_jtis table: one request object is spent
// once, as the enrollment service spends it in production.
func replayer(st *store.Store) func(context.Context, string, time.Time) (bool, error) {
	return func(ctx context.Context, jti string, expires time.Time) (bool, error) {
		_, err := st.Pool.Exec(ctx, `insert into proof_jtis (jti, expires_at) values ($1,$2)`, jti, expires)
		if store.IsUniqueViolation(err) {
			return false, nil
		}
		return err == nil, err
	}
}

// create asks for names as a session does: a request object signed with this session's own key,
// naming no lifetime of its own.
func (f *profileFixture) create(t *testing.T, names ...string) (requests.Request, error) {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, name := range names {
		details[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}
	}
	return f.createWith(t, details)
}

// createTargeted is create for the one name, narrowed to the target locations name (C-4's
// https://github.com/<account>[/<repository>] entries).
func (f *profileFixture) createTargeted(t *testing.T, name string, locations ...string) (requests.Request, error) {
	t.Helper()
	return f.createWith(t, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: locations}})
}

func (f *profileFixture) createWith(t *testing.T, details []record.AuthorizationDetail) (requests.Request, error) {
	t.Helper()
	compact, err := record.Sign(f.key, checkAudience, details, "read the App key", "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	return f.Create(t.Context(), fixturePrincipal(t, f.Machine, f.enrollmentID), compact, "")
}

// heldRows counts the request rows, grant rows and credential-request records the broker holds.
// storetest.Open gives each test a database of its own, so these are this session's rows and
// nobody else's.
func heldRows(t *testing.T, machine *requests.Machine) (requestRows, grants, records int) {
	t.Helper()
	if err := machine.Store.Pool.QueryRow(context.Background(), `select (select count(*) from requests),
		(select count(*) from grants), (select count(*) from credential_requests)`).Scan(&requestRows, &grants, &records); err != nil {
		t.Fatalf("count what the broker holds: %v", err)
	}
	return requestRows, grants, records
}

// everyMintGivenBack checks that the stand-in minted at least one token for the check and that
// the check gave back each one it minted, so the stand-in holds no token of the check's live.
func everyMintGivenBack(t *testing.T, stand *gitHubStand) {
	t.Helper()
	minted := 0
	for _, seen := range stand.service.Requests() {
		if isTokenRequest(seen) && !strings.Contains(seen.Body, `"missing"`) {
			minted++
		}
	}
	if revoked := stand.revokedTokens(); minted == 0 || len(revoked) != minted {
		t.Fatalf("the stand-in minted %d tokens for the check and was given back %d; want the check's mint and a revoke of each", minted, len(revoked))
	}
}

// TestAPendingRequestGetsTheCheckMintBeforeAPersonIsAsked: a human-tier profile whose signed
// target names a repository the profile allows and the installation does not reach is refused by
// Create itself — before any request row is written, before any credential-request record opens,
// and so before anybody is asked to decide it — as the scope GitHub refused
// (secrets.ErrMintNarrowingRefused, which the API answers 422 PROFILE_MINT_REFUSED), naming that
// repository. The check mints the profile's token for the scope in effect, the target's
// repositories, and then each repository alone to find which one GitHub refused; each token
// GitHub minted for it is revoked at once. The profile itself names no repository, so every
// repository of its account is one it allows, and a check that minted the profile's own scope
// instead of the target's would be served and send the request to its approver.
// If this test fails because it is brittle, delete it.
func TestAPendingRequestGetsTheCheckMintBeforeAPersonIsAsked(t *testing.T) {
	t.Parallel()
	f := newProfileFixture(t, map[string]int64{standInOwner: 7}, map[string]string{
		"APP_KEY": `{"accounts": ["ada"], "permissions": {"contents": "read", "metadata": "read"}}`,
	})
	f.stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefusedRepository, Repository: "missing"})

	request, err := f.createTargeted(t, "APP_KEY", "https://github.com/ada/lean", "https://github.com/ada/missing")
	if !errors.Is(err, secrets.ErrMintNarrowingRefused) || request.ID != "" || request.RecordID != nil {
		t.Fatalf("Create(APP_KEY) targeting ada/lean and ada/missing = %+v, %v; want ErrMintNarrowingRefused and no request", request, err)
	}
	for _, word := range []string{"APP_KEY", "missing", "does not reach"} {
		if !strings.Contains(err.Error(), word) {
			t.Errorf("the refusal says %q; want it to name %q", err, word)
		}
	}
	if rows, grants, records := heldRows(t, f.Machine); rows != 0 || grants != 0 || records != 0 {
		t.Fatalf("the refused request left %d request rows, %d grants and %d records; want none of any", rows, grants, records)
	}
	asked := f.stand.tokenRequests()
	if len(asked) == 0 || !strings.Contains(asked[0].Body, `"repositories":["lean","missing"]`) {
		t.Fatalf("the check's token requests were %+v; want the first to ask for the target's repositories, lean and missing", asked)
	}
	everyMintGivenBack(t, f.stand)
}

// TestAPendingRequestWithAnAccountTargetIsCheckedToo: the check mint runs for every pending
// request that names a GitHub profile, whether or not its scope names repositories, for the
// account in effect: the profile's single account, or the one account of a multi-account profile
// that the request's target names. An account the App is installed on is minted, revoked at once
// and the request goes on to its approver; an account the App has no installation on is refused
// before anybody is asked (secrets.ErrMintNoInstallation, naming the account). A target naming
// one account of two that are both installed is minted on that account's installation alone.
// If this test fails because it is brittle, delete it.
func TestAPendingRequestWithAnAccountTargetIsCheckedToo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// installations are where the App is installed, accounts the profile's, as the
		// profiles file writes them, and target the request's locations, none for a request that
		// names no target. account is the account in effect.
		installations map[string]int64
		accounts      string
		target        []string
		account       string
		// want is the refusal Create answers, nil where it writes the request pending; held is
		// how many request rows and credential-request records the request leaves behind.
		want error
		held int
	}{
		{name: "an account the App is installed on", installations: map[string]int64{standInOwner: 7}, accounts: `["ada"]`, account: standInOwner, held: 1},
		{name: "an account the App has no installation on", installations: map[string]int64{standInOwner: 7}, accounts: `["acme"]`, account: otherOwner, want: secrets.ErrMintNoInstallation},
		{name: "a target naming one installed account of two", installations: map[string]int64{standInOwner: 7, otherOwner: 8}, accounts: `["acme", "ada"]`, target: []string{"https://github.com/ada"}, account: standInOwner, held: 1},
		{name: "a target naming the account of two the App has no installation on", installations: map[string]int64{standInOwner: 7}, accounts: `["acme", "ada"]`, target: []string{"https://github.com/acme"}, account: otherOwner, want: secrets.ErrMintNoInstallation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProfileFixture(t, tc.installations, map[string]string{
				"APP_KEY": `{"accounts": ` + tc.accounts + `, "permissions": {"contents": "read", "metadata": "read"}}`,
			})
			capture := &logtest.Recorder{}
			f.Log = slog.New(capture)

			request, err := f.createTargeted(t, "APP_KEY", tc.target...)
			switch {
			case tc.want == nil && (err != nil || request.State != "pending" || request.RecordID == nil):
				t.Fatalf("Create(APP_KEY) of %s = %+v, %v; want it pending on its approver", tc.account, request, err)
			case tc.want != nil && (!errors.Is(err, tc.want) || request.ID != "" || !strings.Contains(err.Error(), "has no installation on "+tc.account)):
				t.Fatalf("Create(APP_KEY) of %s = %+v, %v; want %v naming the account, and no request", tc.account, request, err, tc.want)
			}
			if rows, grants, records := heldRows(t, f.Machine); rows != tc.held || grants != 0 || records != tc.held {
				t.Fatalf("the request left %d request rows, %d grants and %d records; want %d, none and %d", rows, grants, records, tc.held, tc.held)
			}
			listed := 0
			for _, seen := range f.stand.service.Requests() {
				if seen.Method == http.MethodGet && seen.Path == "/app/installations" {
					listed++
				}
			}
			if listed != 1 {
				t.Fatalf("the check listed the App's installations %d times; want once: the check ran for a profile naming no repository", listed)
			}
			if tc.want == nil {
				everyMintGivenBack(t, f.stand)
				onAccount := fmt.Sprintf("/app/installations/%d/access_tokens", tc.installations[tc.account])
				for _, asked := range f.stand.tokenRequests() {
					if asked.Path != onAccount {
						t.Fatalf("the check asked for a token at %s; want only %s, the installation on %s, the account in effect", asked.Path, onAccount, tc.account)
					}
				}
			} else if asked := f.stand.tokenRequests(); len(asked) != 0 {
				t.Fatalf("the check asked GitHub for %d tokens for an account with no installation; want none", len(asked))
			}
			if skipped := skippedChecks(capture); len(skipped) != 0 {
				t.Fatalf("the check logged %q %v; want its verdict reached", requests.NarrowingCheckSkippedMessage, skipped)
			}
		})
	}
}

// TestAPendingRequestWithAnEmptyCutIsRefusedBeforeAPersonIsAsked: a profile whose permissions the
// installation holds none of but metadata is refused by Create before anybody is asked to approve
// it (secrets.ErrMintEmptyCut, inside secrets.ErrMintNarrowingRefused), naming the profile and the
// permission it lacks, and GitHub is asked for no token. Every GitHub profile names metadata at
// read, and every installation GitHub lists holds it, so the installation here holds that alone,
// the shape GitHub lists: a cut that kept it would mint a token that does nothing the profile is
// for, and the person asked would approve a grant of no use.
// If this test fails because it is brittle, delete it.
func TestAPendingRequestWithAnEmptyCutIsRefusedBeforeAPersonIsAsked(t *testing.T) {
	t.Parallel()
	f := newProfileFixture(t, map[string]int64{standInOwner: 7}, map[string]string{
		"APP_KEY": `{"accounts": ["ada"], "repositories": ["ada/missing", "ada/proofs"], "permissions": {"contents": "read", "metadata": "read"}}`,
	})
	f.stand.GitHubStand = proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{standInOwner: 7},
		Permissions:   map[string]map[string]string{standInOwner: {"metadata": "read"}},
	})

	request, err := f.create(t, "APP_KEY")
	if !errors.Is(err, secrets.ErrMintEmptyCut) || !errors.Is(err, secrets.ErrMintNarrowingRefused) || request.ID != "" || request.RecordID != nil {
		t.Fatalf("Create(APP_KEY) of a profile the installation holds nothing of but metadata = %+v, %v; want ErrMintEmptyCut and no request", request, err)
	}
	for _, word := range []string{"APP_KEY", "holds none of contents: read"} {
		if !strings.Contains(err.Error(), word) {
			t.Errorf("the refusal says %q; want it to name %q", err, word)
		}
	}
	if strings.Contains(err.Error(), "missing") {
		t.Errorf("the refusal says %q; an empty cut is no repository's fault", err)
	}
	if rows, grants, records := heldRows(t, f.Machine); rows != 0 || grants != 0 || records != 0 {
		t.Fatalf("the refused request left %d request rows, %d grants and %d records; want none of any", rows, grants, records)
	}
	if asked := f.stand.tokenRequests(); len(asked) != 0 {
		t.Fatalf("GitHub was asked for %d tokens for an empty cut; want none", len(asked))
	}
}

// TestAPendingRequestForABareTokenOfAnAccountWithTwoInstallationsIsRefusedBeforeAPersonIsAsked: a
// value-token profile releases one installation's bare token, and the App is installed on Ada and
// on ada, logins GitHub compares as one account. Create refuses it before anybody is asked
// (secrets.ErrMintSeveralInstallations, inside secrets.ErrMintNarrowingRefused), naming the
// installations and no repository, since no repository of the profile is at fault, and GitHub
// is asked for no token.
// If this test fails because it is brittle, delete it.
func TestAPendingRequestForABareTokenOfAnAccountWithTwoInstallationsIsRefusedBeforeAPersonIsAsked(t *testing.T) {
	t.Parallel()
	f := newProfileFixture(t, map[string]int64{standInOwner: 7, "Ada": 8}, map[string]string{
		"APP_KEY": `{"accounts": ["ada"], "repositories": ["ada/lean", "ada/proofs"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}`,
	})

	request, err := f.create(t, "APP_KEY")
	if !errors.Is(err, secrets.ErrMintSeveralInstallations) || !errors.Is(err, secrets.ErrMintNarrowingRefused) || request.ID != "" || request.RecordID != nil {
		t.Fatalf("Create(APP_KEY) of a bare token of an account with two installations = %+v, %v; want ErrMintSeveralInstallations and no request", request, err)
	}
	for _, word := range []string{"APP_KEY", "installation 7", "installation 8"} {
		if !strings.Contains(err.Error(), word) {
			t.Errorf("the refusal says %q; want it to name %q", err, word)
		}
	}
	if strings.Contains(err.Error(), "repository") {
		t.Errorf("the refusal says %q; two installations are no repository's fault", err)
	}
	if rows, grants, records := heldRows(t, f.Machine); rows != 0 || grants != 0 || records != 0 {
		t.Fatalf("the refused request left %d request rows, %d grants and %d records; want none of any", rows, grants, records)
	}
	if asked := f.stand.tokenRequests(); len(asked) != 0 {
		t.Fatalf("GitHub was asked for %d tokens for a bare token of two installations; want none", len(asked))
	}
}

// TestACheckMintGitHubServesLetsTheRequestThrough is the control of the refusals above: a profile
// the stand-in mints writes the pending request and its record exactly as a request naming no
// GitHub profile does, and the check that said so released no token — the one it minted it gave
// straight back, so that string reaches nothing. A request that names no GitHub profile is not
// checked at all.
func TestACheckMintGitHubServesLetsTheRequestThrough(t *testing.T) {
	t.Parallel()
	f := newProfileFixture(t, map[string]int64{standInOwner: 7}, map[string]string{
		"APP_KEY": `{"accounts": ["ada"], "repositories": ["ada/proofs"], "permissions": {"contents": "read", "metadata": "read"}}`,
	})

	request, err := f.create(t, "APP_KEY")
	if err != nil || request.State != "pending" || request.RecordID == nil {
		t.Fatalf("Create(APP_KEY) of a profile GitHub serves = %+v, %v; want it pending on its approver", request, err)
	}
	if rows, grants, records := heldRows(t, f.Machine); rows != 1 || grants != 0 || records != 1 {
		t.Fatalf("the served profile left %d request rows, %d grants and %d records; want the one pending request and its one record", rows, grants, records)
	}
	asked, revoked := f.stand.tokenRequests(), f.stand.revokedTokens()
	if len(asked) != 1 || len(revoked) != 1 {
		t.Fatalf("the check asked GitHub for %d tokens and gave %d back; want the one verdict mint and its revoke", len(asked), len(revoked))
	}
	if status, body := readStandInRepository(t, f.stand, revoked[0], standInOwner, standInRepository); status != http.StatusUnauthorized {
		t.Fatalf("the token the check minted reads %s/%s with HTTP %d (%s); want 401: a check releases no token it minted",
			standInOwner, standInRepository, status, body)
	}

	plain, err := f.create(t, "PLAIN_KEY")
	if err != nil || plain.State != "pending" {
		t.Fatalf("Create(PLAIN_KEY) = %+v, %v; want it pending on its approver", plain, err)
	}
	if again := f.stand.tokenRequests(); len(again) != len(asked) {
		t.Fatalf("a request naming no GitHub profile asked GitHub for %d tokens; want none", len(again)-len(asked))
	}
}

// TestAProfileOfRepositoriesOfTwoAccountsIsCheckedAndReleasedWithNoTarget: a profile naming
// repositories of two accounts, asked for with no target, is minted for each account with that
// account's repositories alone, by name: by the check mint before the approver is asked, and by
// the release after the approval, which holds both accounts' tokens. Neither refuses it for want
// of a target, which only a value-token profile of more than one account needs.
// If this test fails because it is brittle, delete it.
func TestAProfileOfRepositoriesOfTwoAccountsIsCheckedAndReleasedWithNoTarget(t *testing.T) {
	t.Parallel()
	installations := map[string]int64{standInOwner: 7, otherOwner: 8}
	f := newProfileFixture(t, installations, map[string]string{
		"APP_KEY": `{"accounts": ["acme", "ada"], "repositories": ["acme/site", "ada/proofs"], "permissions": {"contents": "read", "metadata": "read"}}`,
	})

	pending, err := f.create(t, "APP_KEY")
	if err != nil || pending.State != "pending" || pending.RecordID == nil {
		t.Fatalf("Create(APP_KEY) of repositories of two accounts = %+v, %v; want it pending on its approver", pending, err)
	}
	decision, err := f.ApplyDecision(t.Context(), *pending.RecordID, true, checkOperator)
	if err != nil || decision.GrantID == "" {
		t.Fatalf("the approver's decision = %+v, %v; want the grant their approval makes", decision, err)
	}
	release, err := f.Values(t.Context(), decision.GrantID, f.enrollmentID, requests.ReleaseCall{})
	if err != nil {
		t.Fatalf("Values of repositories of two accounts: %v", err)
	}
	var held struct {
		Installations map[string]struct {
			Token string `json:"token"`
		} `json:"installations"`
	}
	if err := json.Unmarshal([]byte(release.Values["APP_KEY"]), &held); err != nil || held.Installations[standInOwner].Token == "" || held.Installations[otherOwner].Token == "" || len(held.Installations) != 2 {
		t.Fatalf("the release holds %q (%v); want a token of each account", release.Values["APP_KEY"], err)
	}
	want := map[string]string{
		fmt.Sprintf("/app/installations/%d/access_tokens", installations[standInOwner]): `"repositories":["proofs"]`,
		fmt.Sprintf("/app/installations/%d/access_tokens", installations[otherOwner]):   `"repositories":["site"]`,
	}
	asked := f.stand.tokenRequests()
	if len(asked) != 4 {
		t.Fatalf("GitHub was asked for %d tokens; want one of each account for the check and one of each for the release", len(asked))
	}
	for _, seen := range asked {
		if repositories, ok := want[seen.Path]; !ok || !strings.Contains(seen.Body, repositories) {
			t.Errorf("the token request at %s sent %s; want it to name that account's repositories alone, %s", seen.Path, seen.Body, repositories)
		}
	}
}

// TestTheCheckMintAsksGitHubNothingWhereNobodyIsAsked: the check buys back an approval nobody
// should have spent, so it runs only where the policy would ask a person for one. A request the
// policy grants at once reaches GitHub for nothing; the same request again hands back that live
// grant and reaches it for nothing either; and a request the policy denies is answered with its
// denial, GitHub having been asked nothing about a profile no grant will ever release.
// If this test fails because it is brittle, delete it.
func TestTheCheckMintAsksGitHubNothingWhereNobodyIsAsked(t *testing.T) {
	t.Parallel()
	f := newProfileFixture(t, map[string]int64{standInOwner: 7}, nil)

	granted, err := f.create(t, "AUTO_APP_KEY")
	if err != nil || granted.State != "granted" || granted.GrantID == nil {
		t.Fatalf("Create(AUTO_APP_KEY) = %+v, %v; want the grant the policy makes at once", granted, err)
	}
	again, err := f.create(t, "AUTO_APP_KEY")
	if err != nil || again.GrantID == nil || *again.GrantID != *granted.GrantID {
		t.Fatalf("the same request again = %+v, %v; want the live grant %s handed back", again, err, *granted.GrantID)
	}
	denied, err := f.create(t, "UNLISTED_APP_KEY")
	if err != nil || denied.State != "denied" {
		t.Fatalf("Create(UNLISTED_APP_KEY) = %+v, %v; want it denied, as its requesters tag denies it", denied, err)
	}
	if denied.Detail == nil || !strings.Contains(*denied.Detail, policy.ReasonRequesterNotListed) {
		t.Errorf("the denial says %v; want it to name the requesters rule that made it", denied.Detail)
	}
	if asked := f.stand.tokenRequests(); len(asked) != 0 {
		t.Fatalf("GitHub was asked for %d tokens over requests no person decides; want none", len(asked))
	}
}

// TestTheCheckMintAsksGitHubNothingForTheGrantAPersonApproved: the check runs only once Create has
// found no live grant to hand back (reuseLiveGrant), never before it looks. The policy puts a
// human-tier secret's request to a person every time, so here only the order keeps the check
// away: the first request is checked on its way to its approver, the approver grants it, and the
// same request again, for the same lifetime, gets that grant back with GitHub asked nothing — no
// token, and not even the App's installations.
func TestTheCheckMintAsksGitHubNothingForTheGrantAPersonApproved(t *testing.T) {
	t.Parallel()
	f := newProfileFixture(t, map[string]int64{standInOwner: 7}, nil)

	pending, err := f.create(t, "APP_KEY")
	if err != nil || pending.State != "pending" || pending.RecordID == nil {
		t.Fatalf("Create(APP_KEY) = %+v, %v; want it pending on its approver", pending, err)
	}
	if asked := f.stand.tokenRequests(); len(asked) != 1 {
		t.Fatalf("the first request's check asked GitHub for %d tokens; want the one verdict mint, which shows the check runs for this profile", len(asked))
	}
	decision, err := f.ApplyDecision(t.Context(), *pending.RecordID, true, checkOperator)
	if err != nil || decision.GrantID == "" {
		t.Fatalf("the approver's decision = %+v, %v; want the grant their approval makes", decision, err)
	}

	mark := len(f.stand.service.Requests())
	again, err := f.create(t, "APP_KEY")
	if err != nil || again.ID != pending.ID || again.GrantID == nil || *again.GrantID != decision.GrantID {
		t.Fatalf("the same request again = %+v, %v; want request %s and its approved grant %s handed back", again, err, pending.ID, decision.GrantID)
	}
	if made := f.stand.service.Requests()[mark:]; len(made) != 0 {
		t.Fatalf("handing back the approved grant made %d calls to GitHub; want none: the check runs only after reuseLiveGrant found no live grant", len(made))
	}
}

// readStandInRepository reads owner/repository at the stand-in with credential, as a caller
// spends a released token: the status and what it answered.
func readStandInRepository(t *testing.T, stand *gitHubStand, credential, owner, repository string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, stand.service.URL()+"/repos/"+owner+"/"+repository, nil)
	if err != nil {
		t.Fatalf("build the repository read: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+credential)
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read %s/%s at the stand-in: %v", owner, repository, err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(io.LimitReader(answer.Body, 1<<10))
	if err != nil {
		t.Fatalf("read the stand-in's answer: %v", err)
	}
	return answer.StatusCode, string(body)
}

func TestLegacyPodProofGuardsGitHubProfileCheckMint(t *testing.T) {
	t.Parallel()
	const (
		issuer     = "https://central.issuer.example"
		roster     = "engineering@example.com"
		account    = "system:serviceaccount:engineering:agent-session"
		podName    = "original-legacy-pod"
		podUID     = "original-pod-uid"
		projected  = "original-pod-proof"
		audience   = "legacy-pod-audience"
		reader     = "fixture-worker-reader"
		listPath   = "/app/installations"
		mintPath   = "/app/installations/7/access_tokens"
	)
	for _, tc := range []struct {
		name             string
		proof            string
		replacedAtEntry  bool
		replaceOnConnect bool
		atDeadline       bool
		wantRefused      bool
		wantLists        int
		wantMints        int
	}{
		{name: "current_original", proof: projected, wantLists: 1, wantMints: 1},
		{name: "replaced_original", proof: projected, replacedAtEntry: true, wantRefused: true},
		{name: "replaced_on_token_connection", proof: projected, replaceOnConnect: true, wantRefused: true, wantLists: 1},
		{name: "no_proof_before_deadline", replacedAtEntry: true, wantLists: 1, wantMints: 1},
		{name: "no_proof_at_deadline", replacedAtEntry: true, atDeadline: true, wantRefused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProfileFixture(t, map[string]int64{standInOwner: 7}, map[string]string{
				"APP_KEY": `{"accounts": ["ada"], "repositories": ["ada/proofs"], "permissions": {"contents": "read", "metadata": "read"}}`,
			})
			hardEnd := time.Now().Add(time.Hour)
			cutover := hardEnd.Add(-7 * 24 * time.Hour)
			now := hardEnd.Add(-time.Nanosecond)
			var replaced atomic.Bool
			replaced.Store(tc.replacedAtEntry)
			worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+reader {
					t.Error("worker request did not use the broker reader")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/apis/authentication.k8s.io/v1/tokenreviews":
					var review struct {
						Spec struct {
							Token     string
							Audiences []string
						}
					}
					if err := json.NewDecoder(r.Body).Decode(&review); err != nil || review.Spec.Token != projected || len(review.Spec.Audiences) != 1 || review.Spec.Audiences[0] != audience {
						t.Error("worker received the wrong TokenReview proof or audience")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					_, _ = fmt.Fprintf(w, `{"kind":"TokenReview","status":{"authenticated":true,"audiences":[%q],"user":{"username":%q,"extra":{"authentication.kubernetes.io/pod-name":[%q],"authentication.kubernetes.io/pod-uid":[%q]}}}}`, audience, account, podName, podUID)
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/engineering/pods/"+podName:
					uid := podUID
					if replaced.Load() {
						uid = "replacement-pod-uid"
					}
					_, _ = fmt.Fprintf(w, `{"kind":"Pod","metadata":{"name":%q,"namespace":"engineering","uid":%q},"status":{"phase":"Running"}}`, podName, uid)
				default:
					t.Errorf("unexpected worker request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
				if tc.proof == "" {
					t.Error("a no-proof request performed a worker lookup")
				}
			}))
			t.Cleanup(worker.Close)
			groups := groupstest.New()
			groups.Set(roster, checkOperator)
			f.Issuers = []oidc.NamedIssuer{{Name: "central", URL: issuer}}
			f.Persons = &enroll.Service{
				Store:   f.Store,
				Issuers: f.Issuers,
				Pod: profileCheckPodProof{
					token:  projected,
					claims: identity.PodClaims{Issuer: "central", Subject: account, PodUID: podUID},
				},
				Persons: &podperson.Persons{
					Issuer: "central", Audiences: []string{audience}, Rosters: map[string]string{"engineering": roster},
					Domain: "example.com", Groups: groups, Now: func() time.Time { return now },
					Workers: map[string]podperson.ManagedWorker{"central": {
						Settings: podperson.ManagedSettings{Namespaces: []string{"engineering"}, LegacyOwnerLabelCutover: &cutover},
						Worker:   &podperson.APIServer{URL: worker.URL, HTTP: worker.Client(), Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: reader})},
					}},
				},
			}
			changed, err := f.Store.Pool.Exec(t.Context(), `with launcher as (
				update launcher_credentials set service=$2, host='engineering/agent-session', subject=$3, issuer=$4, pod_uid=$5
				where id=(select launcher_credential_id from enrollments where id=$1) returning id
			)
			update enrollments set kind='pod', runtime_id=$5, subject=$3, issuer=$4, owner=$6, legacy_pod_created_at=$7
			where id=$1 and launcher_credential_id=(select id from launcher)`, f.enrollmentID,
				podperson.LoginService, account, issuer, podUID, exchange.PersonPrincipal(checkOperator), cutover.Add(-time.Hour))
			if err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("seed the legacy Pod enrollment: %v (%s)", err, changed)
			}
			enrollment, live, err := f.Persons.Lookup(t.Context(), f.enrollmentID)
			if err != nil || !live {
				t.Fatalf("legacy enrollment before the hard end: live = %t, error = %v", live, err)
			}
			principal := f.ProvedSession(proof.Subject{EnrollmentID: f.enrollmentID, Enrollment: enrollment})
			if principal.Person != checkOperator {
				t.Fatalf("request principal = %q, want %q", principal.Person, checkOperator)
			}
			if tc.atDeadline {
				now = hardEnd
			}
			if tc.replaceOnConnect {
				dial := (&net.Dialer{}).DialContext
				transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
					conn, err := dial(ctx, network, address)
					if calls := f.stand.Calls(); err == nil && len(calls) == 1 && calls[0].Method == http.MethodGet && calls[0].Path == listPath {
						replaced.Store(true)
					}
					return conn, err
				}}
				t.Cleanup(transport.CloseIdleConnections)
				app := secrets.GitHubApp{Base: f.stand.service.URL(), HTTP: &http.Client{Transport: transport}}
				f.Minters[policy.TypeGitHubApp] = requests.TypeMinter{Mint: app.Mint, Metadata: app.Metadata}
			}
			compact, err := record.Sign(f.key, checkAudience, []record.AuthorizationDetail{
				{Type: record.KindAgentSecret, Identifier: "APP_KEY", Actions: []string{"inject"}},
			}, "read the App key", "", nil, time.Now())
			if err != nil {
				t.Fatalf("sign the request object: %v", err)
			}
			ctx := requests.WithAirlockPodToken(t.Context(), tc.proof)
			request, err := f.Create(ctx, principal, compact, "")
			if tc.replaceOnConnect && !replaced.Load() {
				t.Error("the profile check never opened the token connection after listing installations")
			}
			if asked := f.stand.tokenRequests(); len(asked) != tc.wantMints {
				t.Errorf("GitHub received %d profile-check token POSTs, want %d (Create error: %v)", len(asked), tc.wantMints, err)
			} else if tc.wantMints == 1 && asked[0].Path != mintPath {
				t.Errorf("profile check sent token POST to %s, want %s", asked[0].Path, mintPath)
			}
			lists := 0
			for _, call := range f.stand.Calls() {
				if call.Method == http.MethodGet && call.Path == listPath {
					lists++
				}
			}
			if lists != tc.wantLists {
				t.Errorf("GitHub received %d installation listings, want %d", lists, tc.wantLists)
			}
			rows, grants, records := heldRows(t, f.Machine)
			if tc.wantRefused {
				if !errors.Is(err, requests.ErrGrantNotLive) || request.ID != "" || rows != 0 || grants != 0 || records != 0 {
					t.Errorf("Create returned request %q, error %v, and %d requests, %d grants, %d records, want ErrGrantNotLive and no rows", request.ID, err, rows, grants, records)
				}
				return
			}
			if err != nil || request.State != "pending" || request.RecordID == nil || rows != 1 || grants != 0 || records != 1 {
				t.Errorf("Create returned state %q, error %v, and %d requests, %d grants, %d records, want one pending request with a record", request.State, err, rows, grants, records)
			}
			if revoked := len(f.stand.revokedTokens()); revoked != 1 {
				t.Errorf("the profile check revoked %d tokens, want 1", revoked)
			}
		})
	}
}

type profileCheckPodProof struct {
	token  string
	claims identity.PodClaims
}

func (p profileCheckPodProof) Verify(_ context.Context, token string) (identity.PodClaims, error) {
	if token != p.token {
		return identity.PodClaims{}, errors.New("unexpected projected token")
	}
	return p.claims, nil
}

func (profileCheckPodProof) VerifyAccount(context.Context, string) (identity.AccountClaims, error) {
	return identity.AccountClaims{}, errors.New("account-only proof is outside the profile check fixture")
}
