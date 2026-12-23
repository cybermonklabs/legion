package census

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/infra/internal/censusfixture"
	"github.com/stretchr/testify/require"
	authenticationv1 "k8s.io/api/authentication/v1"
)

func TestCensusMintsForEachReadWithoutChangingApplyIdentity(t *testing.T) {
	for _, operator := range []bool{false, true} {
		t.Run(fmt.Sprint("operator=", operator), func(t *testing.T) {
			w := newStartWorld(t)
			if operator {
				credential, err := OperatorReader(w.fixture.CredentialsFile, w.fixture.ReaderServiceAccount, "operators", "envoy-operator", w.fixture.BrokerAudience)
				require.NoError(t, err)
				w.req.Credential = credential
			}
			requests := 0
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/api/v1/namespaces/operators/serviceaccounts/envoy-operator/token" {
					require.Equal(t, "POST", r.Method)
					require.Equal(t, "Bearer not-a-secret-operator", r.Header.Get("Authorization"))
					var body authenticationv1.TokenRequest
					require.NoError(t, censusfixture.DecodeObject(r, &body))
					require.Equal(t, []string{w.fixture.BrokerAudience}, body.Spec.Audiences)
					require.EqualValues(t, 3600, *body.Spec.ExpirationSeconds)
					requests++
					expiration := time.Now().Add(time.Hour)
					response(out, 201, map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenRequest", "status": map[string]any{"token": testToken(expiration), "expirationTimestamp": expiration.UTC().Format(time.RFC3339Nano)}})
					return true
				}
				return false
			}
			before, err := os.ReadFile(w.fixture.CredentialsFile)
			require.NoError(t, err)
			for _, hold := range []string{"", "own"} {
				w.req.HoldID = hold
				require.NotNil(t, w.run(t).Reading)
			}
			require.Equal(t, 4, w.fixture.Effects().Mints)
			require.Equal(t, 4, w.fixture.Effects().HoldReads)
			if operator {
				require.Equal(t, 4, requests)
			} else {
				require.Zero(t, requests)
			}
			after, err := os.ReadFile(w.fixture.CredentialsFile)
			require.NoError(t, err)
			require.Equal(t, before, after)
			w.deps.clock.(advancingClock).fake.Advance(40 * time.Minute)
			require.NotNil(t, w.run(t).Reading)
			require.Equal(t, 6, w.fixture.Effects().Mints)
		})
	}
	t.Run("explicit credentials required", func(t *testing.T) {
		w := newStartWorld(t)
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", w.fixture.CredentialsFile)
		w.req.Credential = Credential{}
		noReading(t, w.run(t), "invalid_input")
		require.Zero(t, w.fixture.Effects().Mints)
	})
	t.Run("impersonating source rejected", func(t *testing.T) {
		w := newStartWorld(t)
		raw, err := os.ReadFile(w.fixture.CredentialsFile)
		require.NoError(t, err)
		var source map[string]any
		require.NoError(t, json.Unmarshal(raw, &source))
		source["service_account_impersonation_url"] = "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/foreign@example.iam.gserviceaccount.com:generateAccessToken"
		raw, err = json.Marshal(source)
		require.NoError(t, err)
		path := filepath.Join(t.TempDir(), "credentials.json")
		require.NoError(t, os.WriteFile(path, raw, 0600))
		credential, err := GoogleReader(path, w.fixture.ReaderServiceAccount, w.fixture.BrokerAudience)
		require.NoError(t, err)
		w.req.Credential = credential
		noReading(t, w.run(t), "token_mint")
	})
	t.Run("foreign federation source refused", func(t *testing.T) {
		w := newStartWorld(t)
		raw, err := os.ReadFile(w.fixture.CredentialsFile)
		require.NoError(t, err)
		var source map[string]any
		require.NoError(t, json.Unmarshal(raw, &source))
		path := source["credential_source"].(map[string]any)["file"].(string)
		require.NoError(t, os.WriteFile(path, []byte("foreign-staging-principal"), 0600))
		noReading(t, w.run(t), "token_mint")
		require.Zero(t, w.fixture.Effects().HoldReads)
	})
	for _, remaining := range []time.Duration{29 * time.Minute, 30 * time.Minute} {
		t.Run("initial token "+remaining.String(), func(t *testing.T) {
			w := newStartWorld(t)
			w.deps.mint = func(_ context.Context, _ Credential, _ string, _ *http.Client) (mintedToken, error) {
				return mintedToken{value: testToken(w.deps.clock.Now().Add(remaining)), expires: w.deps.clock.Now().Add(remaining)}, nil
			}
			result := w.run(t)
			if remaining < 30*time.Minute {
				noReading(t, result, "token_expiry")
				require.NotContains(t, result.NoReading.Message, "eyJ")
			} else {
				require.NotNil(t, result.Reading)
			}
		})
	}
}
func testToken(expires time.Time) string {
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"aud":["fixture"],"exp":%d}`, expires.Unix()))) + ".fixture"
}
func TestCensusCredentialConstructorsRequireExplicitInputs(t *testing.T) {
	for _, row := range []struct{ file, account, audience string }{{"", "reader@example.iam.gserviceaccount.com", "audience"}, {"file", "", "audience"}, {"file", "reader@example.iam.gserviceaccount.com", ""}} {
		_, err := GoogleReader(row.file, row.account, row.audience)
		require.Error(t, err)
	}
	_, err := OperatorReader("file", "operator@example.iam.gserviceaccount.com", "", "envoy-operator", "audience")
	require.Error(t, err)
}
