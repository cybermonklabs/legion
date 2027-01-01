package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

func mintedGrant(scope string, expires time.Time) oauthstore.MintedGrant {
	return oauthstore.MintedGrant{
		ID: uuid.NewString(), Subject: person, Session: "ses_minted_test", Principal: person, Scopes: []string{scope},
		Claims: oauthwire.Claims{
			Session: "ses_minted_test", Person: person, ProjectScope: oauthwire.ProjectScopePerson,
		},
		ExpiresAt: expires.UTC().Truncate(time.Second),
	}
}

// If this test fails because it is brittle, delete it.
func TestAMintedGrantsTokenIsBoundToThePodAndEndsWithItsGrant(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(c *oauth.Config) { c.AccessLifetime = time.Hour })
	grant := storetest.Grant(t, f.store, mintedGrant("test-scope", time.Now().Add(15*time.Minute)))
	pod := newKey(t)
	minted, err := f.provider.MintGrantToken(context.Background(), grant, thumbprint(t, pod))
	if err != nil {
		t.Fatalf("MintGrantToken: %v", err)
	}
	answer := f.introspected(t, minted)
	if !answer.Active || answer.Session != grant.Session || answer.Person != person || answer.ProjectScope != oauthwire.ProjectScopePerson ||
		answer.Scope != "test-scope" || answer.Thumbprint != thumbprint(t, pod) || answer.ExpiresAt != grant.ExpiresAt.Unix() {
		t.Fatalf("the minted token introspects as %+v; want it live, session %s, person %s, project scope person, scope test-scope, bound to the pod's key, ending at %v",
			answer, grant.Session, person, grant.ExpiresAt)
	}
	before := f.count(t, "oauth_access_tokens")
	status, body := f.exchange(t, exchangeForm(minted, oauthwire.SubjectTokenTypeAccessToken, "a-session-of-its-own"), pod)
	if status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("an exchange of a minted token = %d %v, want 400 and no access token", status, body)
	}
	const ownToken = "Clients are not allowed to perform a token exchange on their own tokens."
	if hint, _ := body["error_description"].(string); body["error"] != "invalid_grant" || !strings.Contains(hint, ownToken) {
		t.Errorf("the refusal reads %v %q, which is not the library's refusal of a client's own token %q", body["error"], hint, ownToken)
	}
	if _, err := f.provider.MintGrantToken(context.Background(), grant, ""); err == nil {
		t.Fatal("MintGrantToken with no pod key minted a token; want a refusal")
	}
	if after := f.count(t, "oauth_access_tokens"); after != before {
		t.Fatalf("access tokens after the refused exchange and the keyless mint = %d, want the %d there were", after, before)
	}
}

func TestAMintHoldsTheGrantItReads(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	f := newExchangeFixture(t, func(*oauth.Config) {})
	stored := storetest.Grant(t, f.store, mintedGrant("test-scope", time.Now().Add(15*time.Minute)))
	grant, err := f.store.ResultGrants().MintedByID(ctx, stored.ID)
	if err != nil {
		t.Fatal(err)
	}
	loss, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = loss.Rollback(context.WithoutCancel(ctx)) }()
	if err := accesscount.Raise(ctx, loss, []accesscount.Name{accesscount.Person(person)}); err != nil {
		t.Fatal(err)
	}
	if _, err := loss.Exec(ctx, `delete from result_grants where id = $1`, grant.ID); err != nil {
		t.Fatal(err)
	}
	minted := make(chan error, 1)
	go func() {
		_, err := f.provider.MintGrantToken(ctx, grant, "example-key")
		minted <- err
	}()
	testwait.UntilBeforeAnswer(t, "the mint to wait for the loss", "the mint", minted, func() (int, bool) {
		var waiting int
		if err := f.pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	if err := loss.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the mint's answer", minted); !errors.Is(err, oauthstore.ErrMintedGrantNotLive) {
		t.Errorf("the mint of a grant that a loss deleted after the mint had read it = %v, want ErrMintedGrantNotLive", err)
	}
	if tokens := f.count(t, "oauth_access_tokens"); tokens != 0 {
		t.Errorf("%d tokens are stored, want none", tokens)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // logtest.SetDefault
func TestEachMintedTokensHashAndBindingAreLoggedAndNeverTheToken(t *testing.T) {
	f := newExchangeFixture(t, func(c *oauth.Config) { c.AccessLifetime = time.Hour })
	logged := capturedLog(t)
	grant := storetest.Grant(t, f.store, mintedGrant(oauthwire.ScopeApprove, time.Now().Add(15*time.Minute)))
	pod := newKey(t)
	for i := range 2 {
		minted, err := f.provider.MintGrantToken(context.Background(), grant, thumbprint(t, pod))
		if err != nil {
			t.Fatalf("MintGrantToken: %v", err)
		}
		sum := sha256.Sum256([]byte(minted))
		lines := logged.lines(`"msg":"broker: minted a grant's token"`, `"token_sha256":"`+hex.EncodeToString(sum[:])+`"`,
			`"jkt":"`+thumbprint(t, pod)+`"`, `"grant":"`+grant.ID+`"`, `"session":"`+grant.Session+`"`)
		if len(lines) != 1 {
			t.Fatalf("mint %d: %d lines name the grant, its session, the token's SHA-256 and the pod key's thumbprint; want 1", i+1, len(lines))
		}
		if leaked := logged.lines(minted); len(leaked) != 0 {
			t.Fatalf("mint %d: %d logged lines hold the minted token itself; want none", i+1, len(leaked))
		}
	}
}
