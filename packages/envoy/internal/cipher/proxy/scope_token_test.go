package proxy

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/testwait"
)

const scopeAllow = `[{"method": "GET", "pathPrefix": "/repos/"}]`

// airlockReleases is how many grant.used rows the proxy's releases of grantID wrote
// (AirlockValues marks its row airlock=true), one for each read of the grant that ran the release
// checks and handed values to the proxy.
func (pr *profileRig) airlockReleases(t *testing.T, grantID string) int {
	t.Helper()
	var rows int
	if err := pr.st.Pool.QueryRow(t.Context(), `select count(*) from audit where kind = 'grant.used' and grant_id = $1 and detail->>'airlock' = 'true'`, grantID).Scan(&rows); err != nil {
		t.Fatalf("count the proxy's releases of grant %s: %v", grantID, err)
	}
	return rows
}

func carriedToken(t *testing.T, seen seenRequest) string {
	t.Helper()
	token, bearer := strings.CutPrefix(seen.Header.Get("Authorization"), "Bearer ")
	if !bearer || token == "" {
		t.Fatalf("%s %s reached the service with Authorization %q; want a bearer token", seen.Method, seen.Path, seen.Header.Get("Authorization"))
	}
	return token
}

// TestTwoGrantsOfOneScopeShareOneToken: two agent sessions' grants of GITHUB_READ for one
// repository are one scope, so the broker mints one installation token for both: neither session's
// release mints, the first grant's first read at the proxy mints it, and the second grant's is
// served it. Each grant's first read at the proxy is still a release of its own (AirlockValues),
// which writes that grant's grant.used row. Both reads go out under the one token, while the
// conditional cache keeps each grant's entries apart (it is keyed by grant): the second grant's
// first read of the path the first one read sends no validator of the first read's, and GitHub
// answers it 200.
//
// The named revert: mint for every release, as each did before the scope's token was kept, and
// two tokens are minted and the two reads carry two tokens.
// If this test fails because it is brittle, delete it.
func TestTwoGrantsOfOneScopeShareOneToken(t *testing.T) {
	pr := newProfileRig(t, readProfile(githubname.ValueToken, readOnly, scopeAllow), readWorld(), Options{GitHubAPIHost: boundHost})
	otherSession, otherKey := ciphertest.InsertSession(t, pr.st.Pool, profileOperator)
	firstGrant, first := pr.grant(t, profileName, profileTarget)
	secondGrant, second := pr.grantAs(t, otherSession, otherKey, profileName, profileTarget, nil)
	if minted := pr.mintsAsked(t); len(minted) != 0 {
		t.Fatalf("two releases of one scope minted %d tokens: %+v; want none", len(minted), minted)
	}
	commits := "https://" + boundHost + profileRepository + "/commits"
	from := len(pr.requests())

	answer, body := pr.get(pr.client(first.ProxyPassword), commits, "Authorization", "Bearer "+placeholderOf(t, first, profileName, requests.SlotValue))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the first grant's GET %s = %d %s; want 200", commits, answer.StatusCode, body)
	}
	if minted := pr.mintsAsked(t); len(minted) != 1 {
		t.Fatalf("the first grant's first read minted %d tokens: %+v; want one", len(minted), minted)
	}
	etag := answer.Header.Get("ETag")
	pr.logs.callsAtLeast(t, 1)
	answer, body = pr.get(pr.client(second.ProxyPassword), commits, "Authorization", "Bearer "+placeholderOf(t, second, profileName, requests.SlotValue))
	if answer.StatusCode != http.StatusOK || !strings.Contains(body, proxyrulestest.GitHubCommitSHA) {
		t.Fatalf("the second grant's GET %s = %d %s; want 200 and the commits", commits, answer.StatusCode, body)
	}
	lines := pr.logs.callsAtLeast(t, 2)

	if minted := pr.mintsAsked(t); len(minted) != 1 {
		t.Errorf("two releases and two reads of one scope minted %d tokens: %+v; want one", len(minted), minted)
	}
	carried := pr.upstream(from)
	if len(carried) != 2 {
		t.Fatalf("the service was sent %d requests: %+v; want the two reads", len(carried), carried)
	}
	if token := carriedToken(t, carried[0]); carriedToken(t, carried[1]) != token {
		t.Errorf("the two grants' reads carried two tokens; want the scope's one token in both")
	}
	if etag == "" || carried[1].Header.Get("If-None-Match") != "" {
		t.Errorf("the second read sent If-None-Match %q after the first read was given ETag %q; want none, since the first grant's entry is not the second's", carried[1].Header.Get("If-None-Match"), etag)
	}
	var secondLine map[string]any
	for _, line := range lines {
		if line.fields["grant"] == secondGrant {
			secondLine = line.fields
		}
	}
	if secondLine["upstream_status"] != int64(http.StatusOK) || secondLine["cache"] == "revalidated" {
		t.Errorf("the second grant's call line = %v; want upstream_status 200 and no revalidation", secondLine)
	}
	for _, grantID := range []string{firstGrant, secondGrant} {
		if rows := pr.airlockReleases(t, grantID); rows != 1 {
			t.Errorf("grant %s has %d grant.used rows of the proxy's release; want one, its own read's", grantID, rows)
		}
	}
}

// TestALoweredMaxGrantEndsTheLongerGrantOfAScopeAndTheShorterKeepsItsToken: two grants of one
// scope, of 30 minutes and of two hours, read through the proxy under the scope's one token. The
// source's max-grant is then lowered to an hour, which moves the policy version, so the proxy
// reads each grant again, and each read is that grant's own release with every check of it: the
// two-hour grant is refused 407 and ended for good, and the 30-minute grant goes on, served the
// token the scope already holds, with nothing minted.
//
// The named revert: hold a grant's values by the names it releases rather than by the grant, so
// one grant's read serves another of the same names without its release, and the two-hour grant's
// call is carried after the lower max-grant.
func TestALoweredMaxGrantEndsTheLongerGrantOfAScopeAndTheShorterKeepsItsToken(t *testing.T) {
	pr := newProfileRig(t, readProfile(githubname.ValueToken, readOnly, scopeAllow), readWorld(), Options{})
	otherSession, otherKey := ciphertest.InsertSession(t, pr.st.Pool, profileOperator)
	shorterLife, longerLife := 30*60, 2*60*60
	shorterGrant, shorter := pr.grantAs(t, pr.enrollmentID, pr.key, profileName, profileTarget, &shorterLife)
	longerGrant, longer := pr.grantAs(t, otherSession, otherKey, profileName, profileTarget, &longerLife)
	repository := "https://" + boundHost + profileRepository
	read := func(released *requests.AirlockRelease) (*http.Response, string) {
		t.Helper()
		return pr.get(pr.client(released.ProxyPassword), repository, "Authorization", "Bearer "+placeholderOf(t, released, profileName, requests.SlotValue))
	}
	from := len(pr.requests())
	for _, released := range []*requests.AirlockRelease{shorter, longer} {
		if answer, body := read(released); answer.StatusCode != http.StatusOK {
			t.Fatalf("a read before the max-grant was lowered = %d %s; want 200", answer.StatusCode, body)
		}
	}
	carried := pr.upstream(from)
	if len(carried) != 2 || carriedToken(t, carried[0]) != carriedToken(t, carried[1]) {
		t.Fatalf("the two grants' reads reached the service as %+v; want two, under the scope's one token", carried)
	}
	token := carriedToken(t, carried[0])

	source, held := pr.local.Get(policytest.ID(profileSource))
	if !held {
		t.Fatalf("the store holds no %s", profileSource)
	}
	source.Tags[policy.TagMaxGrant] = "1h"
	pr.local.Put(source)
	if err := pr.grants.machine.Load().Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("read the lowered max-grant: %v", err)
	}
	minted, from := len(pr.mintsAsked(t)), len(pr.requests())
	if answer, body := read(shorter); answer.StatusCode != http.StatusOK {
		t.Fatalf("the 30-minute grant's read after the lowered max-grant = %d %s; want 200", answer.StatusCode, body)
	}
	if answer, body := read(longer); answer.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("the two-hour grant's read after the lowered max-grant = %d %s; want 407, the grant ended", answer.StatusCode, body)
	}
	if carried := pr.upstream(from); len(carried) != 1 || carriedToken(t, carried[0]) != token {
		t.Errorf("after the lowered max-grant the service was sent %+v; want the 30-minute grant's read alone, under the scope's token", carried)
	}
	if got := len(pr.mintsAsked(t)) - minted; got != 0 {
		t.Errorf("the reads after the lowered max-grant minted %d tokens; want none", got)
	}
	for _, row := range []struct {
		grantID, described string
		// endedBy is who the grant's revoked_by names, "" for a grant still live.
		endedBy  string
		releases int
	}{
		{shorterGrant, "the 30-minute grant", "", 2},
		{longerGrant, "the two-hour grant", requests.GrantEndedActor, 1},
	} {
		var endedBy string
		if err := pr.st.Pool.QueryRow(t.Context(), `select coalesce(revoked_by, '') from grants where id = $1`, row.grantID).Scan(&endedBy); err != nil {
			t.Fatalf("read %s: %v", row.described, err)
		}
		if endedBy != row.endedBy {
			t.Errorf("%s's revoked_by = %q; want %q", row.described, endedBy, row.endedBy)
		}
		if got := pr.airlockReleases(t, row.grantID); got != row.releases {
			t.Errorf("%s has %d grant.used rows of the proxy's release; want %d, one for each read its release checks passed", row.described, got, row.releases)
		}
	}
}

// TestAGrantCannotRevokeItsScopesTokenThroughTheProxy: a grant of a scope whose token the broker
// serves other grants too sends GitHub's revoke of the token it holds a placeholder for (DELETE
// /installation/token), under a kind and a profile that name no allow, as the deployment's GitHub
// profiles do, of a source the policy therefore does not narrow, so no allow check refuses it:
// plain, with a method-override header, with a _method query word, each of which GitHub revokes
// on, in capitals, which GitHub's authentication matches as the same path, and as a POST. The
// proxy refuses each 403 TOKEN_REVOKE_REFUSED and carries nothing, so the other grant's next call
// still carries the scope's token and GitHub still honours it.
//
// The named reverts: drop the refusal, and the revoke reaches GitHub, which revokes the token the
// other grant's calls carry; match the path through the allow checks' PathUnder, and the override
// header and the _method word carry the revoke; match DELETE alone and the path's exact case, and
// the capitals and the POST are carried.
func TestAGrantCannotRevokeItsScopesTokenThroughTheProxy(t *testing.T) {
	world := readWorld()
	world.stored[0] = policytest.Proxied(policytest.TypeSecret(profileSource, profileOperator, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), profileKind)
	pr := newProfileRig(t, readProfile(githubname.ValueToken, readOnly, "null"), world, Options{})
	otherSession, otherKey := ciphertest.InsertSession(t, pr.st.Pool, profileOperator)
	_, holding := pr.grant(t, profileName, profileTarget)
	_, revoking := pr.grantAs(t, otherSession, otherKey, profileName, profileTarget, nil)
	repository := "https://" + boundHost + profileRepository
	holdingPlaceholder := placeholderOf(t, holding, profileName, requests.SlotValue)
	if answer, body := pr.get(pr.client(holding.ProxyPassword), repository, "Authorization", "Bearer "+holdingPlaceholder); answer.StatusCode != http.StatusOK {
		t.Fatalf("the holding grant's first read = %d %s; want 200", answer.StatusCode, body)
	}
	token := carriedToken(t, pr.upstream(0)[0])

	revoke := "https://" + boundHost + "/installation/token"
	bearer := "Bearer " + placeholderOf(t, revoking, profileName, requests.SlotValue)
	for _, row := range []struct {
		form, method, target string
		headers              []string
	}{
		{"plain", http.MethodDelete, revoke, nil},
		{"with X-HTTP-Method-Override", http.MethodDelete, revoke, []string{"X-HTTP-Method-Override", http.MethodDelete}},
		{"with a _method query word", http.MethodDelete, revoke + "?_method=DELETE", nil},
		{"in capitals", http.MethodDelete, "https://" + boundHost + "/Installation/Token", nil},
		{"as a POST", http.MethodPost, revoke, nil},
	} {
		sent, refusals := len(pr.requests()), len(pr.logs.refusals())
		answer, body := pr.do(pr.client(revoking.ProxyPassword), row.method, row.target, "", append([]string{"Authorization", bearer}, row.headers...)...)
		if answer.StatusCode != http.StatusForbidden {
			t.Fatalf("the other grant's call to /installation/token %s = %d %s; want 403 at the proxy", row.form, answer.StatusCode, body)
		}
		if lines := pr.logs.refusals()[refusals:]; len(lines) != 1 || lines[0].fields["code"] != codeTokenRevokeRefused {
			t.Errorf("the refusal of the revoke %s logged %+v; want one line, %s", row.form, lines, codeTokenRevokeRefused)
		}
		if got := pr.upstream(sent); len(got) != 0 {
			t.Fatalf("the revoke %s reached the service as %+v; want nothing, refused at the proxy", row.form, got)
		}
	}
	from := len(pr.requests())
	if answer, body := pr.get(pr.client(holding.ProxyPassword), repository, "Authorization", "Bearer "+holdingPlaceholder); answer.StatusCode != http.StatusOK {
		t.Fatalf("the holding grant's read after the refused revoke = %d %s; want 200, the scope's token still honoured", answer.StatusCode, body)
	}
	if carried := pr.upstream(from); len(carried) != 1 || carriedToken(t, carried[0]) != token {
		t.Errorf("the holding grant's read after the refused revoke reached the service as %+v; want it under the scope's token", carried)
	}
}

// TestAScopeWhoseAppIsInstalledAgainIsMintedAnewAfterOneConfirm: a grant reads through the proxy
// under its scope's token, and then GitHub ends every token of the installation, as an uninstall
// and install again does. The next read is carried and answered GitHub's 401, after which the
// broker asks GitHub once whether the token still works, drops it on GitHub's 401, and the proxy
// drops the grant's values: the read after that reads the grant again, is served one token minted
// anew, and GitHub answers it.
//
// The named revert: drop nothing on GitHub's 401, and every later read of the scope carries the
// ended token until its refresh.
func TestAScopeWhoseAppIsInstalledAgainIsMintedAnewAfterOneConfirm(t *testing.T) {
	pr := newProfileRig(t, readProfile(githubname.ValueToken, readOnly, scopeAllow), readWorld(), Options{})
	pr.grants.machine.Load().ScopeTokenCheck = secrets.GitHubApp{Base: pr.minting.URL()}.TokenLive
	start := time.Now()
	clock := clocktest.New(start)
	pr.grants.machine.Load().Clock = clock
	_, released := pr.grant(t, profileName, profileTarget)
	repository := "https://" + boundHost + profileRepository
	read := func() (*http.Response, string) {
		t.Helper()
		return pr.get(pr.client(released.ProxyPassword), repository, "Authorization", "Bearer "+placeholderOf(t, released, profileName, requests.SlotValue))
	}
	if answer, body := read(); answer.StatusCode != http.StatusOK {
		t.Fatalf("the read before the reinstall = %d %s; want 200", answer.StatusCode, body)
	}
	ended := carriedToken(t, pr.upstream(0)[0])
	minted := len(pr.mintsAsked(t))

	clock.Set(start.Add(requests.MintedGrace))
	pr.stand.EndTokens()
	if answer, body := read(); answer.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the read after the reinstall = %d %s; want GitHub's 401, carried", answer.StatusCode, body)
	}
	pr.logs.linesAtLeast(t, scopeTokenDroppedMessage, 1)
	confirms := 0
	for _, seen := range pr.minting.Requests() {
		if seen.Method == http.MethodGet && seen.Path == "/installation/repositories" {
			confirms++
		}
	}
	if confirms != 1 {
		t.Errorf("GitHub's 401 made the broker ask GitHub %d times whether the token works; want once", confirms)
	}
	from := len(pr.requests())
	if answer, body := read(); answer.StatusCode != http.StatusOK {
		t.Fatalf("the read after the drop = %d %s; want 200 under a token minted anew", answer.StatusCode, body)
	}
	if got := len(pr.mintsAsked(t)) - minted; got != 1 {
		t.Errorf("the reads after the reinstall minted %d tokens; want one", got)
	}
	if carried := pr.upstream(from); len(carried) != 1 || carriedToken(t, carried[0]) == ended {
		t.Errorf("the read after the drop reached the service as %+v; want it under a new token", carried)
	}
}

type scopeHandoffGrants struct {
	*rolledGrants
	managed  bool
	replaced atomic.Bool
	until    time.Time
	done     chan []string
}

func (g *scopeHandoffGrants) AirlockConnection(ctx context.Context, password string) (requests.AirlockConnection, error) {
	grant, err := g.rolledGrants.AirlockConnection(ctx, password)
	if err != nil {
		return grant, err
	}
	if g.managed {
		if requests.AirlockPodToken(ctx) != fixturePodProof {
			return requests.AirlockConnection{}, podperson.ErrManagedPodProofRequired
		}
		if g.replaced.Load() {
			return requests.AirlockConnection{}, podperson.ErrManagedPodUnverified
		}
		grant.RequirePodProof = true
	}
	grant.LegacyOwnerUntil = g.until
	if !g.until.IsZero() {
		grant.Expires = &g.until
	}
	return grant, nil
}

func (g *scopeHandoffGrants) ScopeTokenRefused(ctx context.Context, token string) []string {
	dropped := g.rolledGrants.ScopeTokenRefused(ctx, token)
	g.done <- dropped
	return dropped
}

func TestScopeTokenConfirmChecksTheRecipientAfterGitHubs401(t *testing.T) {
	for _, row := range []struct {
		name            string
		managed, legacy bool
		wantConfirms    int
	}{
		{"ordinary grant still confirms", false, false, 1},
		{"replaced managed Pod does not confirm", true, false, 0},
		{"expired legacy deadline does not confirm", false, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := time.Now()
			proxyClock, scopeClock := clocktest.New(start), clocktest.New(start)
			grants := &scopeHandoffGrants{managed: row.managed, done: make(chan []string, 1)}
			if row.legacy {
				grants.until = start.Add(time.Second)
			}
			pr := newProfileRigWithGrants(t, readProfile(githubname.ValueToken, readOnly, scopeAllow), readWorld(),
				Options{Clock: proxyClock, GitHubAPIHost: boundHost}, func(source *rolledGrants) GrantSource {
					grants.rolledGrants = source
					return grants
				})
			machine := pr.grants.machine.Load()
			machine.Clock = scopeClock
			machine.ScopeTokenCheck = secrets.GitHubApp{Base: pr.minting.URL()}.TokenLive
			_, grant := pr.grant(t, profileName, profileTarget)
			client := pr.client(grant.ProxyPassword)
			if row.managed {
				client = clientWithProxyProof(t, pr.rig, listenForProxyProof(t, pr.rig), grant.ProxyPassword, fixturePodProof)
			}
			t.Cleanup(client.CloseIdleConnections)
			target := "https://" + boundHost + profileRepository
			auth := "Bearer " + placeholderOf(t, grant, profileName, "value")
			warm, _ := pr.get(client, target, "Authorization", auth)
			if warm.StatusCode != http.StatusOK || len(pr.requests()) != 1 {
				t.Fatalf("the live warm-up answered %d with %d upstream requests, want a forwarded 200", warm.StatusCode, len(pr.requests()))
			}
			original := carriedToken(t, pr.requests()[0])
			before := len(pr.minting.Requests())
			scopeClock.Set(start.Add(requests.MintedGrace))
			pr.stand.EndTokens()
			pr.answerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
				if row.managed {
					grants.replaced.Store(true)
				}
				if row.legacy {
					proxyClock.Set(grants.until)
				}
				return pr.stand.Answer(w, r, seen)
			})
			answer, _ := pr.get(client, target, "Authorization", auth)
			if answer.StatusCode != http.StatusUnauthorized || answer.Header.Get(forwardedHeader) != "true" || len(pr.requests()) != 2 {
				t.Fatalf("the second request answered %d with %d origin requests, want the forwarded GitHub 401", answer.StatusCode, len(pr.requests()))
			}
			dropped := testwait.Receive(t, "the proxy's background 401 handler to finish", grants.done)
			if got := len(pr.logs.refusals()); got != 0 {
				t.Fatalf("the proxy logged %d client refusals after forwarding GitHub's 401, want none", got)
			}
			confirms := 0
			for _, seen := range pr.minting.Requests()[before:] {
				if seen.Method == http.MethodGet && seen.Path == "/installation/repositories" {
					confirms++
					if seen.Header.Get("Authorization") != "Bearer "+original {
						t.Fatal("the ordinary confirm did not use the token GitHub rejected")
					}
				}
			}
			if confirms != row.wantConfirms || (len(dropped) != 0) != (row.wantConfirms != 0) {
				t.Fatalf("recovery made %d upstream confirms and dropped %d names, want %d confirm(s)", confirms, len(dropped), row.wantConfirms)
			}
		})
	}
}

// refusedTokenPanic is a panic value that holds the token the check was asked about, as a value a
// check's code panics with may.
type refusedTokenPanic struct{ token string }

// panickingRefuser is a broker whose check of a scope's token GitHub refused panics with a value
// holding that token.
type panickingRefuser struct{}

func (panickingRefuser) ScopeTokenRefused(_ context.Context, token string) []string {
	panic(refusedTokenPanic{token: token})
}

// TestAPanicInTheBackgroundScopeTokenCheckIsLoggedNotRaised: the check the proxy runs on a
// goroutine of its own after GitHub's 401 panics with a value that holds the token, and the proxy
// logs it at ERROR with its stack, naming the panic by its type alone, rather than letting it end
// the process or writing the token to the log.
//
// The named reverts: drop the recover, and the panic ends the test binary; log the panic value
// itself, and the token is in the line.
// If this test fails because it is brittle, delete it.
func TestAPanicInTheBackgroundScopeTokenCheckIsLoggedNotRaised(t *testing.T) {
	const token = "ghs_0123456789abcdefghijABCDEFGHIJ012345"
	logs := newLogCapture()
	s := New(Options{Grants: newFakeGrants(), Log: slog.New(logs)})
	s.scopeTokenRefused(t.Context(), panickingRefuser{}, token, nil, nil)
	lines := logs.lines(scopeTokenCheckPanickedMessage)
	if len(lines) != 1 || lines[0].fields["error"] != "a panic of type proxy.refusedTokenPanic" || lines[0].fields["stack"] == nil || lines[0].fields["stack"] == "" {
		t.Fatalf("the panicked check logged %+v; want one line naming the panic's type, with its stack", lines)
	}
	for key, value := range lines[0].fields {
		if text, written := value.(string); written && strings.Contains(text, token) {
			t.Errorf("the panicked check's line wrote the token in %s", key)
		}
	}
}
