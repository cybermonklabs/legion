package secrets_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// leak is a word every refused value below carries where it can, beside the key material: no
// refusal may quote it.
const leak = "s3cr3t"

// refusedValue is one value a type's minter refuses, and what the refusal must say, where its words
// are pinned: the github-app-kms rows pin none, and are held to the refusal's class and to quoting
// no byte of the value.
type refusedValue struct {
	secretType, name, value, says string
}

// refusedValues are, for each type, the values its minter refuses: for github-app a value that is
// not a JSON object, no app_id, an app_id that is not digits, no private_key, a key that does not
// parse and one that cannot sign; for github-app-kms one that is not a JSON object, one holding a
// private key, a field of another name or case, a key twice, no app_id, an app_id that is not
// digits, no kms_key_version and one that is no key version's name.
func refusedValues(t *testing.T) []refusedValue {
	t.Helper()
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	app := func(fields map[string]string) string {
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	return []refusedValue{
		{"github-app", "not a JSON object", leak + " is no JSON", "decode GitHub App secret: not a JSON object of its fields"},
		{"github-app", "no app_id", app(map[string]string{"private_key": pemKey, "note": leak}), "GitHub App secret needs an app_id and private_key"},
		{"github-app", "an app_id that is not digits", app(map[string]string{"app_id": "12" + leak, "private_key": pemKey}), "GitHub App secret needs an app_id and private_key"},
		{"github-app", "no private_key", app(map[string]string{"app_id": "123456", "note": leak}), "GitHub App secret needs an app_id and private_key"},
		{"github-app", "a key that does not parse", app(map[string]string{"app_id": "123456", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("no key")}))}), "parse GitHub App private key: not a PKCS1 or PKCS8 private key"},
		{"github-app", "a key with no PEM block", app(map[string]string{"app_id": "123456", "private_key": leak}), "parse GitHub App private key: no PEM block found"},
		{"github-app", "a key that cannot sign", app(map[string]string{"app_id": "123456", "private_key": policytest.UnsignableAppKey(t)}), "sign GitHub App JWT: "},
		{"github-app-kms", "not a JSON object", leak + " is no JSON", ""},
		{"github-app-kms", "a private key", app(map[string]string{"app_id": "123456", "kms_key_version": kmsVersion(1), "private_key": pemKey}), ""},
		{"github-app-kms", "a private key under a name of another case", app(map[string]string{"app_id": "123456", "kms_key_version": kmsVersion(1), "Private_Key": pemKey}), ""},
		{"github-app-kms", "a field of another name", app(map[string]string{"app_id": "123456", "kms_key_version": kmsVersion(1), "note": leak}), ""},
		{"github-app-kms", "a field of another case", app(map[string]string{"App_ID": "123456", "kms_key_version": kmsVersion(1)}), ""},
		{"github-app-kms", "a key twice", `{"app_id":"123456","kms_key_version":"` + kmsVersion(1) + `","app_id":"654321"}`, ""},
		{"github-app-kms", "no app_id", app(map[string]string{"kms_key_version": kmsVersion(1)}), ""},
		{"github-app-kms", "an app_id that is not digits", app(map[string]string{"app_id": "12" + leak, "kms_key_version": kmsVersion(1)}), ""},
		{"github-app-kms", "no kms_key_version", app(map[string]string{"app_id": "123456"}), ""},
		{"github-app-kms", "a kms_key_version that names a key, not a version", app(map[string]string{"app_id": "123456", "kms_key_version": "projects/acme/locations/us-central1/keyRings/github-apps/cryptoKeys/" + leak}), ""},
		{"google-login", "not a JSON object", leak, "decode Google login secret: not a JSON object of its fields"},
		{"google-login", "not an authorized_user credential", `{"type":"service_account","client_id":"client-id","client_secret":"` + leak + `","refresh_token":"refresh-not-a-secret"}`, "Google login secret must be an authorized_user credential"},
		{"google-login", "no refresh_token", `{"type":"authorized_user","client_id":"client-id","client_secret":"` + leak + `"}`, "Google login secret must be an authorized_user credential"},
		{"google-service-account", "not a JSON object", leak, "decode Google service account secret: not a JSON object of its fields"},
		{"google-service-account", "a person's address", `{"service_account":"` + leak + `@example.com"}`, "Google service account secret must name one <id>@<project>.iam.gserviceaccount.com account in service_account"},
		{"azure-login", "not a JSON object", leak, "Azure login secret must name tenant_id and client_id"},
		{"azure-login", "no client_id", `{"tenant_id":"` + leak + `"}`, "Azure login secret must name tenant_id and client_id"},
		{"azure-login", "a tenant_id of white space", `{"tenant_id":" ","client_id":"` + leak + `"}`, "Azure login secret must name tenant_id and client_id"},
		{"slack-login", "not a JSON object", leak, "decode Slack login secret: not a JSON object of its fields"},
		{"slack-login", "no refresh_token", slackValue(t, map[string]any{"ref" + "resh_token": nil}), "Slack login secret needs a client_id, a token_url and a refresh_token"},
		{"slack-login", "no client_id", slackValue(t, map[string]any{"client_id": "", "note": leak}), "Slack login secret needs a client_id, a token_url and a refresh_token"},
		{"slack-login", "a token_url off Slack", slackValue(t, map[string]any{"token_url": "https://" + leak + ".example/api/oauth.v2.user.access"}), "Slack login secret's token_url must be a method of https://slack.com/api/"},
		{"slack-login", "a plain-HTTP token_url", slackValue(t, map[string]any{"token_url": "http://slack.com/api/oauth.v2.user.access"}), "Slack login secret's token_url must be a method of https://slack.com/api/"},
		{"slack-login", "an access_token with no expiry", slackValue(t, map[string]any{"expires_at": nil}), "Slack login secret names an access_token and its expires_at, an RFC 3339 time, together or not at all"},
		{"slack-login", "an expiry that is no time", slackValue(t, map[string]any{"expires_at": leak}), "Slack login secret names an access_token and its expires_at, an RFC 3339 time, together or not at all"},
		{"slack-login", "an expiry with no access_token", slackValue(t, map[string]any{"acc" + "ess_token": nil}), "Slack login secret names an access_token and its expires_at, an RFC 3339 time, together or not at all"},
		{"slack-login", "a resource that is no https URL", slackValue(t, map[string]any{"resource": leak}), "Slack login secret's resource, when it names one, is an absolute https URL"},
		{"slack-login", "no team_id", slackValue(t, map[string]any{"team_id": nil}), "Slack login secret needs the team_id and user_id of the Slack workspace and user it was made in"},
		{"slack-login", "no user_id", slackValue(t, map[string]any{"user_id": nil}), "Slack login secret needs the team_id and user_id of the Slack workspace and user it was made in"},
		{"slack-login", "a team_id not of Slack's shape", slackValue(t, map[string]any{"team_id": leak}), "Slack login secret needs the team_id and user_id of the Slack workspace and user it was made in"},
	}
}

// mint is one minter's Mint.
type mint func(context.Context, secrets.MintRequest) (secrets.Minted, error)

// minterOf is the minter of type as the broker holds it, set up so that the stored value is the
// first thing it reads: the Azure login minter is configured for the secret the request names, at
// human tier, since that gate comes before the value.
func minterOf(t *testing.T, secretType string) (mint, secrets.MintRequest) {
	t.Helper()
	switch secretType {
	case "github-app":
		return secrets.GitHubApp{}.Mint, secrets.MintRequest{Name: "APP_KEY", GitHub: readScope("acme")}
	case "github-app-kms":
		return secrets.GitHubApp{}.MintKMS, secrets.MintRequest{Name: "APP_KEY", GitHub: readScope("acme")}
	case "google-login":
		return secrets.GoogleLogin{}.Mint, secrets.MintRequest{Name: "LOGIN_KEY"}
	case "google-service-account":
		return (&secrets.GoogleServiceAccount{}).Mint, secrets.MintRequest{Name: "ACCOUNT_KEY", Source: "ACCOUNT_KEY"}
	case "azure-login":
		return secrets.AzureLogin{SecretName: "AZURE_LOGIN"}.Mint, secrets.MintRequest{Name: "AZURE_LOGIN", Source: "AZURE_LOGIN", HumanTier: true}
	case "slack-login":
		return (&secrets.SlackLogin{}).Mint, secrets.MintRequest{Name: "SLACK_LOGIN", Source: "SLACK_LOGIN"}
	}
	t.Fatalf("no minter for type %q", secretType)
	return nil, secrets.MintRequest{}
}

// TestParseValueRefusesWhatEachMinterRefusesInItsWords: ParseValue refuses each value its type's
// minter refuses, wrapping ErrMintStoredValue, naming what is wrong and quoting no byte of the
// value; the minter, driven with the same value, answers the same words, because the decoder is
// the only reader of a stored value.
func TestParseValueRefusesWhatEachMinterRefusesInItsWords(t *testing.T) {
	for _, row := range refusedValues(t) {
		t.Run(row.secretType+"/"+row.name, func(t *testing.T) {
			_, err := secrets.ParseValue(row.secretType, row.value)
			if !errors.Is(err, secrets.ErrMintStoredValue) || !strings.Contains(err.Error(), row.says) {
				t.Fatalf("ParseValue(%s) = %v; want ErrMintStoredValue saying %q", row.secretType, err, row.says)
			}
			if strings.Contains(err.Error(), leak) || strings.Contains(err.Error(), "PRIVATE KEY") || strings.Contains(err.Error(), "AAAA") {
				t.Fatalf("ParseValue(%s) = %q quotes the value", row.secretType, err)
			}
			minter, req := minterOf(t, row.secretType)
			req.Value = row.value
			minted, mintErr := minter(t.Context(), req)
			if mintErr == nil || minted.Value != "" {
				t.Fatalf("%s minter minted %q from a value ParseValue refuses", row.secretType, minted.Value)
			}
			if mintErr.Error() != err.Error() || secrets.MintErrorClass(mintErr) != "stored-value" {
				t.Fatalf("%s minter = %q (class %s); want ParseValue's own %q, class stored-value", row.secretType, mintErr, secrets.MintErrorClass(mintErr), err)
			}
		})
	}
}

// TestParseValueDecodesEachTypesFields: a value each type's minter mints from decodes into that
// type's fields, and only them.
func TestParseValueDecodesEachTypesFields(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		secretType, value string
		want              func(secrets.Value) bool
	}{
		{"github-app", githubAppValue(t, "123456", key), func(v secrets.Value) bool {
			return v.GitHubApp.AppID == "123456" && v.GitHubApp.Key != nil && v.GitHubApp.Key.Equal(key) && v.GoogleLogin == (secrets.GoogleLoginValue{})
		}},
		{"github-app-kms", kmsAppValue(t, "123456", kmsVersion(1)), func(v secrets.Value) bool {
			return v.GitHubAppKMS == secrets.GitHubAppKMSValue{AppID: "123456", KeyVersion: kmsVersion(1)} && v.GitHubApp.Key == nil
		}},
		{"google-login", `{"type":"authorized_user","client_id":"client-id","client_secret":"client-not-a-secret","refresh_token":"refresh-not-a-secret"}`, func(v secrets.Value) bool {
			return v.GoogleLogin == secrets.GoogleLoginValue{ClientID: "client-id", ClientSecret: "client-not-a-secret", RefreshToken: "refresh-not-a-secret"} && v.GitHubApp.Key == nil
		}},
		{"google-service-account", `{"service_account":"robot-1@acme-deployment.iam.gserviceaccount.com"}`, func(v secrets.Value) bool {
			return v.GoogleServiceAccount.ServiceAccount == "robot-1@acme-deployment.iam.gserviceaccount.com" && v.AzureLogin == (secrets.AzureLoginValue{})
		}},
		{"azure-login", azureLoginValue, func(v secrets.Value) bool {
			return v.AzureLogin == secrets.AzureLoginValue{TenantID: "tenant-id", ClientID: "client-id"} && v.GoogleServiceAccount == (secrets.GoogleServiceAccountValue{})
		}},
		{"slack-login", slackValue(t, map[string]any{"cli" + "ent_secret": "client-not-a-secret"}), func(v secrets.Value) bool {
			s := v.SlackLogin
			return s.ClientID == slackClientID && s.ClientSecret == "client-not-a-secret" && s.TokenURL == slackTokenURL && s.Resource == slackResource &&
				s.RefreshToken == slackSeedRefresh && s.AccessToken == slackSeedAccess && s.Expires.Equal(slackSeedExpires) && v.AzureLogin == (secrets.AzureLoginValue{})
		}},
		{"slack-login", slackValue(t, map[string]any{"acc" + "ess_token": nil, "expires_at": nil, "resource": nil}), func(v secrets.Value) bool {
			s := v.SlackLogin
			return s.ClientID == slackClientID && s.RefreshToken == slackSeedRefresh && s.AccessToken == "" && s.Expires.IsZero() && s.Resource == "" && s.ClientSecret == ""
		}},
	} {
		got, err := secrets.ParseValue(row.secretType, row.value)
		if err != nil || !row.want(got) {
			t.Fatalf("ParseValue(%s) = %+v, %v; want that type's fields alone", row.secretType, got, err)
		}
	}
}

// TestParseValueRefusesATypeNoMinterReads: the decoder knows the four types and no other, so a
// type tag naming any other, or none, is refused as a value no minter mints from.
func TestParseValueRefusesATypeNoMinterReads(t *testing.T) {
	for _, secretType := range []string{"", "other", "GitHub-App"} {
		if _, err := secrets.ParseValue(secretType, azureLoginValue); !errors.Is(err, secrets.ErrMintStoredValue) || !strings.Contains(err.Error(), "is no type a minter reads") {
			t.Fatalf("ParseValue(%q) = %v; want a refusal naming no type a minter reads", secretType, err)
		}
	}
}

// TestParseValueLeavesTheOtherChecksInTheirPlace: the decoder is each minter's one reader of the
// value, and no more. The Azure minter's gates come before it: for the configured secret, its
// gate on human tier, and for another secret, its gates on the stored name being a ServiceAccount
// name and on the cluster's issuer being set. So a release such a gate refuses is refused
// whatever the value holds; the GitHub minter's refusal of the profile's scope comes after it, so
// a bad value under a scope it refuses is the stored value's.
func TestParseValueLeavesTheOtherChecksInTheirPlace(t *testing.T) {
	_, err := (secrets.AzureLogin{SecretName: "AZURE_LOGIN"}).Mint(t.Context(), secrets.MintRequest{Name: "OTHER", Source: "OTHER", HumanTier: true, Value: leak})
	if got := secrets.MintErrorClass(err); got != "refused" {
		t.Fatalf("Azure mint of another secret with a bad value = %v (class %s); want refused", err, got)
	}
	// refused names repositories of acme alone while outsider is in effect too, which the GitHub
	// minter refuses before it asks GitHub anything, since outsider's token would name none of
	// them and so reach every repository its installation does.
	refused := readScope("acme", "outsider")
	refused.Repositories = []string{"acme/widgets"}
	scoped := secrets.MintRequest{Value: `{"app_id":"123456"}`, GitHub: refused}
	_, err = (secrets.GitHubApp{}).Mint(t.Context(), scoped)
	if got := secrets.MintErrorClass(err); got != "stored-value" {
		t.Fatalf("GitHub mint of a bad value under a refused scope = %v (class %s); want stored-value", err, got)
	}
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	scoped.Value = githubAppValue(t, "123456", key)
	if _, err := (secrets.GitHubApp{}).Mint(t.Context(), scoped); !errors.Is(err, secrets.ErrMintNarrowingRefused) {
		t.Fatalf("GitHub mint of a good value under a refused scope = %v; want ErrMintNarrowingRefused", err)
	}
}
