package census

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/infra/internal/censusfixturetest"
	"github.com/stretchr/testify/require"
)

func TestCensusMintsForEachReadWithoutChangingApplyIdentity(t *testing.T) {
	for _, operator := range []bool{false, true} {
		t.Run(fmt.Sprint("operator=", operator), func(t *testing.T) {
			w := newStartWorld(t)
			if operator {
				credential, err := OperatorReader(w.fixture.CredentialsFile, w.fixture.ReaderServiceAccount, "operators", "envoy-operator", w.fixture.BrokerAudience)
				require.NoError(t, err)
				w.req.Credential = credential
				w.fixture.SetHoldOperator("operators", "envoy-operator")
			}
			before, err := os.ReadFile(w.fixture.CredentialsFile)
			require.NoError(t, err)
			for _, hold := range []string{"", "own"} {
				w.req.HoldID = hold
				require.NotNil(t, w.run(t).Reading)
			}
			require.Equal(t, 4, w.fixture.Effects().Mints)
			require.Equal(t, 4, w.fixture.Effects().HoldReads)
			requests := w.fixture.TokenRequests()
			if operator {
				require.Len(t, requests, 4)
				for _, request := range requests {
					require.Equal(t, censusfixturetest.TokenRequest{Namespace: "operators", Name: "envoy-operator", Audiences: []string{w.fixture.BrokerAudience}, ExpirationSeconds: 3600}, request)
				}
			} else {
				require.Empty(t, requests)
			}
			after, err := os.ReadFile(w.fixture.CredentialsFile)
			require.NoError(t, err)
			require.Equal(t, before, after)
			w.deps.clock.(advancingClock).fake.Advance(40 * time.Minute)
			require.NotNil(t, w.run(t).Reading, "a census 40 minutes after the first needs a token minted at its own read")
			require.Equal(t, 6, w.fixture.Effects().Mints)
			require.Equal(t, 6, w.fixture.Effects().HoldReads)
		})
	}
	t.Run("operator entry refuses a Google ID token", func(t *testing.T) {
		w := newStartWorld(t)
		w.fixture.SetHoldOperator("operators", "envoy-operator")
		noReading(t, w.run(t), ReasonHoldUnreadable)
		require.Equal(t, 1, w.fixture.Effects().Mints)
		require.Zero(t, w.fixture.Effects().HoldReads)
		require.Empty(t, w.fixture.TokenRequests())
	})
	t.Run("explicit credentials required", func(t *testing.T) {
		w := newStartWorld(t)
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", w.fixture.CredentialsFile)
		w.req.Credential = Credential{}
		noReading(t, w.run(t), ReasonInvalidInput)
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
		noReading(t, w.run(t), ReasonTokenMint)
	})
	t.Run("foreign federation source refused", func(t *testing.T) {
		w := newStartWorld(t)
		raw, err := os.ReadFile(w.fixture.CredentialsFile)
		require.NoError(t, err)
		var source map[string]any
		require.NoError(t, json.Unmarshal(raw, &source))
		path := source["credential_source"].(map[string]any)["file"].(string)
		require.NoError(t, os.WriteFile(path, []byte("foreign-staging-principal"), 0600))
		noReading(t, w.run(t), ReasonTokenMint)
		require.Zero(t, w.fixture.Effects().HoldReads)
	})
	for _, remaining := range []time.Duration{29 * time.Minute, 30 * time.Minute} {
		t.Run("initial token "+remaining.String(), func(t *testing.T) {
			w := newStartWorld(t)
			w.deps.mint = func(ctx context.Context, credential Credential, kubeconfig string, client *http.Client) (mintedToken, error) {
				token, err := mint(ctx, credential, kubeconfig, client)
				token.expires = w.deps.clock.Now().Add(remaining)
				return token, err
			}
			result := w.run(t)
			if remaining < 30*time.Minute {
				noReading(t, result, ReasonTokenExpiry)
				require.NotContains(t, result.NoReading.Message, "eyJ")
			} else {
				require.NotNil(t, result.Reading)
			}
		})
	}
}
func TestCensusCredentialConstructorsRequireExplicitInputs(t *testing.T) {
	for _, row := range []struct{ file, account, audience string }{{"", "reader@example.iam.gserviceaccount.com", "audience"}, {"file", "", "audience"}, {"file", "reader@example.iam.gserviceaccount.com", ""}} {
		_, err := GoogleReader(row.file, row.account, row.audience)
		require.Error(t, err)
	}
	_, err := OperatorReader("file", "operator@example.iam.gserviceaccount.com", "", "envoy-operator", "audience")
	require.Error(t, err)
}
