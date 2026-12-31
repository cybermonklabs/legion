package requests

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// mintLines are the attributes of each MintMessage line capture holds, each checked to be at INFO.
func mintLines(t *testing.T, capture *logtest.Recorder) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range loggedLines(t, capture, MintMessage) {
		if line.level != slog.LevelInfo {
			t.Errorf("%q was logged at %s, want INFO", MintMessage, line.level)
		}
		lines = append(lines, line.attrs)
	}
	return lines
}

// sha256Hex is the hex SHA-256 of token, as a MintMessage line's sha256 field writes it.
func sha256Hex(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// TestEachMintedTokenWritesOneMintLineWithItsHashAndNeverTheToken: a release writes one
// MintMessage line for each token a minter made for it, at INFO, so a scan that finds a token on a
// pod can tell, by its hash, which grant it was minted for. The proxy's read of a github-app name
// behind the proxy (AirlockValues) writes one line for each installation's token, naming its slot
// and account and the App it was minted as; a github-app profile of one account that releases a
// bare token to the session writes one line of the value slot, naming that account and the
// repositories of it the mint asked for; the proxy's read of a github-app profile of value app
// writes one line of the value slot naming the App alone, since the App's JSON Web Token has no
// account, repository or permission, whatever the profile names; its read of an
// anthropic-federation name writes one line naming the service account it was minted as; and a
// release of a tailscale-federation name to the session writes one line naming the client id. Each
// line names the enrollment, the grant, the secret, the way, its reason (each of these releases
// minted its own token: release-minted) and the type, and its sha256 is the
// hex SHA-256 of the token. A session's release of a name behind the proxy mints nothing, so it
// writes no line of that name. No line holds a token: the whole captured log is searched for each,
// and the same search finds one logged on purpose, so it can see a token where one is. A release
// of stored values alone writes no such line.
func TestEachMintedTokenWritesOneMintLineWithItsHashAndNeverTheToken(t *testing.T) {
	t.Parallel()
	const (
		acmeToken      = "ghs_" + "AcmeInstallationTokenMinted0001"
		adaToken       = "ghs_" + "AdaInstallationTokenMinted00002"
		bareToken      = "ghs_" + "AdaBareTokenOfOneRepository0003"
		anthropicToken = "sk-ant-oat01-" + "FederationTokenMinted000004"
		appJWT         = "eyJ" + "AppJSONWebTokenMinted0000000005"
		tailnetToken   = "tskey-api-" + "FederatedTokenMinted00006"
		tailnetClient  = "exampleCNTRL-exampleCNTRL"                       // policytest.TypeValue's tailscale-federation value
		appID          = "123456"                                          // policytest.TypeValue's github-app value
		serviceAccount = "robot-1@acme-deployment.iam.gserviceaccount.com" // policytest.TypeValue's anthropic-federation value
	)
	github := `"github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}`
	file := policytest.KindsFile(
		`{"name": "APP_KEY", "proxy": "example", `+github+`}`,
		`{"name": "APP_ADA_TOKEN", "source": "APP_KEY", "github": {"accounts": ["ada"], "repositories": ["ada/widgets"], "permissions": {"metadata": "read"}, "value": "token"}}`,
		`{"name": "APP_JWT", "source": "APP_KEY", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}, "value": "app"}, "proxy": "github"}`,
		`{"name": "FEDERATION_KEY", "proxy": "anthropic"}`,
	)
	m, enr, key := newAirlockFixture(t, file)
	capture := captureRecords(m)
	m.AirlockProxyURL, m.ProxyRoots = testProxyURL, func() string { return testCACertificate }
	retag(t, m,
		policytest.TypeSecret("APP_KEY", fixtureOperator, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
		policytest.TypeSecret("FEDERATION_KEY", fixtureOperator, policy.TierHuman, policy.TypeAnthropicFederation, policytest.TypeValue(policy.TypeAnthropicFederation)),
		policytest.TypeSecret("TAILNET_READ", fixtureOperator, policy.TierAgent, policy.TypeTailscaleFederation, policytest.TypeValue(policy.TypeTailscaleFederation)),
		policytest.Secret("SECOND_TOKEN", fixtureOperator, policy.TierAgent, "second-v1"),
	)
	fixture := m.Minters
	m.Minters = map[string]TypeMinter{
		policy.TypeGitHubApp: {Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			if req.GitHub != nil && req.GitHub.Value == githubname.ValueToken {
				return secrets.Minted{Value: bareToken}, nil
			}
			if req.GitHub != nil && req.GitHub.Value == githubname.ValueApp {
				return secrets.Minted{Value: appJWT}, nil
			}
			return secrets.Minted{Value: `{"installations":{` +
				`"Acme":{"installation_id":41,"token":"` + acmeToken + `","expires_at":"2100-01-01T00:00:00Z"},` +
				`"Ada":{"installation_id":42,"token":"` + adaToken + `","expires_at":"2100-01-01T00:00:00Z"}}}`}, nil
		}, Metadata: installationsMetadata(secrets.Installation{Account: "Acme", ID: 41}, secrets.Installation{Account: "Ada", ID: 42})},
		policy.TypeAnthropicFederation: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			return secrets.Minted{Value: anthropicToken}, nil
		}, Metadata: fixture[policy.TypeAnthropicFederation].Metadata},
		policy.TypeTailscaleFederation: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			return secrets.Minted{Value: tailnetToken}, nil
		}},
	}

	_, stored := grantOf(t, m, enr, key, "read the stored token", "SECOND_TOKEN")
	if _, err := m.Values(t.Context(), stored, enr, ReleaseCall{}); err != nil {
		t.Fatalf("Values(SECOND_TOKEN): %v", err)
	}
	if lines := mintLines(t, capture); len(lines) != 0 {
		t.Fatalf("a release of a stored value wrote %d mint lines %v; want none", len(lines), lines)
	}

	_, apps := grantOf(t, m, enr, key, "read the App's installations", "APP_KEY", "APP_ADA_TOKEN", "SECOND_TOKEN")
	if release, err := m.Values(t.Context(), apps, enr, ReleaseCall{}); err != nil || release.Airlock == nil || release.Values["APP_ADA_TOKEN"] != bareToken {
		t.Fatalf("Values(APP_KEY, APP_ADA_TOKEN, SECOND_TOKEN) = %+v, %v; want APP_KEY behind the proxy and APP_ADA_TOKEN's bare token handed over", release, err)
	}
	_, tailnet := grantOf(t, m, enr, key, "read the tailnet", "TAILNET_READ")
	if release, err := m.Values(t.Context(), tailnet, enr, ReleaseCall{}); err != nil || release.Airlock != nil || release.Values["TAILNET_READ"] != tailnetToken {
		t.Fatalf("Values(TAILNET_READ) = %+v, %v; want the access token handed over", release, err)
	}
	_, jwt := grantOf(t, m, enr, key, "read the App", "APP_JWT")
	if release, err := m.Values(t.Context(), jwt, enr, ReleaseCall{}); err != nil || release.Airlock == nil {
		t.Fatalf("Values(APP_JWT) = %+v, %v; want it released behind the github kind", release, err)
	}
	pending, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read the organization's keys", "FEDERATION_KEY"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create(FEDERATION_KEY) = %+v, %v; want a pending request", pending, err)
	}
	decided, err := m.ApplyDecision(t.Context(), *pending.RecordID, true, fixtureOperator)
	if err != nil || decided.GrantID == "" {
		t.Fatalf("ApplyDecision(FEDERATION_KEY) = %+v, %v; want a grant", decided, err)
	}
	if release, err := m.Values(t.Context(), decided.GrantID, enr, ReleaseCall{}); err != nil || release.Airlock == nil {
		t.Fatalf("Values(FEDERATION_KEY) = %+v, %v; want it released behind the anthropic kind", release, err)
	}
	if lines := mintLines(t, capture); len(lines) != 2 || lines[0]["sha256"] != sha256Hex(bareToken) || lines[1]["sha256"] != sha256Hex(tailnetToken) {
		t.Fatalf("the sessions' releases wrote the mint lines %v; want those of the two tokens they were handed: a name behind the proxy is minted by the proxy", lines)
	}
	for _, grantID := range []string{apps, jwt, decided.GrantID} {
		if _, _, err := m.AirlockValues(t.Context(), grantID); err != nil {
			t.Fatalf("AirlockValues(%s): %v", grantID, err)
		}
	}

	want := map[string]map[string]any{
		acmeToken: {"enrollment": enr, "grant": apps, "secret": "APP_KEY", "way": "mint", "reason": "release-minted", "type": policy.TypeGitHubApp,
			"slot": SlotGitHubPrefix + "acme", "app": appID, "account": "acme", "permissions": "metadata:read", "sha256": sha256Hex(acmeToken)},
		adaToken: {"enrollment": enr, "grant": apps, "secret": "APP_KEY", "way": "mint", "reason": "release-minted", "type": policy.TypeGitHubApp,
			"slot": SlotGitHubPrefix + "ada", "app": appID, "account": "ada", "permissions": "metadata:read", "sha256": sha256Hex(adaToken)},
		bareToken: {"enrollment": enr, "grant": apps, "secret": "APP_ADA_TOKEN", "way": "mint", "reason": "release-minted", "type": policy.TypeGitHubApp,
			"slot": SlotValue, "app": appID, "account": "ada", "repositories": "ada/widgets", "permissions": "metadata:read", "sha256": sha256Hex(bareToken)},
		appJWT: {"enrollment": enr, "grant": jwt, "secret": "APP_JWT", "way": "mint", "reason": "release-minted", "type": policy.TypeGitHubApp,
			"slot": SlotValue, "app": appID, "sha256": sha256Hex(appJWT)},
		anthropicToken: {"enrollment": enr, "grant": decided.GrantID, "secret": "FEDERATION_KEY", "way": "mint", "reason": "release-minted", "type": policy.TypeAnthropicFederation,
			"slot": SlotValue, "account": serviceAccount, "sha256": sha256Hex(anthropicToken)},
		tailnetToken: {"enrollment": enr, "grant": tailnet, "secret": "TAILNET_READ", "way": "mint", "reason": "release-minted", "type": policy.TypeTailscaleFederation,
			"slot": SlotValue, "client_id": tailnetClient, "sha256": sha256Hex(tailnetToken)},
	}
	lines := mintLines(t, capture)
	if len(lines) != len(want) {
		t.Fatalf("the releases wrote %d mint lines %v; want %d, one for each token minted", len(lines), lines, len(want))
	}
	for _, fields := range want {
		matched := 0
		for _, line := range lines {
			if line["sha256"] == fields["sha256"] {
				matched++
				if !equalFields(line, fields) {
					t.Errorf("the mint line of %s's %s = %v; want %v", fields["secret"], fields["slot"], line, fields)
				}
			}
		}
		if matched != 1 {
			t.Errorf("%d mint lines hold the hash of %s's %s token; want one", matched, fields["secret"], fields["slot"])
		}
	}

	text := loggedText(capture)
	for token := range want {
		if strings.Contains(text, token) {
			t.Errorf("the log holds a minted token whole: %q", token)
		}
	}
	m.Log.Info("a line that holds a token, written on purpose", "token", acmeToken)
	if !strings.Contains(loggedText(capture), acmeToken) {
		t.Fatal("the search finds no token in a log that holds one, so its finding none above says nothing")
	}
}

// equalFields reports whether a logged line's attributes are fields exactly, each value as the
// line holds it in text.
func equalFields(line, fields map[string]any) bool {
	if len(line) != len(fields) {
		return false
	}
	for key, value := range fields {
		if got, held := line[key]; !held || got != value {
			return false
		}
	}
	return true
}
