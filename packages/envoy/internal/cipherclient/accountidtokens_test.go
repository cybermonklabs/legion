package cipherclient

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipherfake/accountsession"
)

const (
	idTokenAccount  = "reader-at-iap@example-project.iam.gserviceaccount.com"
	idTokenAudience = "000000000000-example.apps.googleusercontent.com"
)

//nolint:paralleltest // t.Setenv of GCE_METADATA_HOST through accountsession.NewRig
func TestAnAccountIDTokenIsMintedForItsAccountAndAudienceWithThisMachinesAccessToken(t *testing.T) {
	rig := accountsession.NewRig(t, sessionAccount)
	tokens, err := NewAccountIDTokens(AccountIDTokensConfig{Account: idTokenAccount, Audience: idTokenAudience, IAMCredentialsURL: rig.IAMURL})
	require.NoError(t, err)
	token, err := tokens.Token(t.Context())
	require.NoError(t, err)
	require.Equal(t, "google-id."+idTokenAccount+"."+idTokenAudience, token, "the rig's IAM mints only with the metadata server's access token")
}

func TestAnAccountIDTokenSourceNamesItsAccountAndAudience(t *testing.T) {
	t.Parallel()
	for _, cfg := range []AccountIDTokensConfig{{Audience: idTokenAudience}, {Account: idTokenAccount, Audience: " "}} {
		_, err := NewAccountIDTokens(cfg)
		require.Error(t, err, "%+v", cfg)
	}
}

type mintingIAM struct {
	mu        sync.Mutex
	mints     int
	audiences []string
	exp       time.Time
	opaque    bool
}

func (m *mintingIAM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Audience string `json:"audience"`
	}
	if !strings.HasSuffix(r.URL.Path, "/serviceAccounts/"+idTokenAccount+":generateIdToken") || r.Header.Get("Authorization") == "" ||
		json.NewDecoder(r.Body).Decode(&body) != nil {
		http.Error(w, `{"error":{"message":"refused"}}`, http.StatusForbidden)
		return
	}
	m.mu.Lock()
	m.mints++
	m.audiences = append(m.audiences, body.Audience)
	claims, _ := json.Marshal(map[string]any{"exp": m.exp.Unix(), "mint": m.mints})
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if m.opaque {
		_, _ = fmt.Fprintf(w, `{"token":"opaque-%d"}`, m.mints)
		return
	}
	_, _ = fmt.Fprintf(w, `{"token":"e30.%s.sig"}`, base64.RawURLEncoding.EncodeToString(claims))
}

//nolint:paralleltest // t.Setenv of GCE_METADATA_HOST through accountsession.NewRig
func TestAnAccountIDTokenIsKeptUntilFiveMinutesBeforeItsEnd(t *testing.T) {
	accountsession.NewRig(t, sessionAccount)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	iam := &mintingIAM{exp: now.Add(time.Hour)}
	server := httptest.NewServer(iam)
	t.Cleanup(server.Close)
	tokens, err := NewAccountIDTokens(AccountIDTokensConfig{Account: idTokenAccount, Audience: idTokenAudience, IAMCredentialsURL: server.URL})
	require.NoError(t, err)
	tokens.now = func() time.Time { return now }

	first, err := tokens.Token(t.Context())
	require.NoError(t, err)
	now = now.Add(54 * time.Minute)
	kept, err := tokens.Token(t.Context())
	require.NoError(t, err)
	require.Equal(t, first, kept, "a token that ends in six minutes is kept")
	require.Equal(t, 1, iam.mints)

	now = now.Add(time.Minute)
	iam.exp = now.Add(time.Hour)
	fresh, err := tokens.Token(t.Context())
	require.NoError(t, err)
	require.NotEqual(t, first, fresh, "a token that ends in five minutes is minted again")
	require.Equal(t, 2, iam.mints)
	require.Equal(t, []string{idTokenAudience, idTokenAudience}, iam.audiences)
}

//nolint:paralleltest // t.Setenv of GCE_METADATA_HOST through accountsession.NewRig
func TestAnAccountIDTokenWithNoEndItCanReadIsNotKept(t *testing.T) {
	accountsession.NewRig(t, sessionAccount)
	iam := &mintingIAM{opaque: true}
	server := httptest.NewServer(iam)
	t.Cleanup(server.Close)
	tokens, err := NewAccountIDTokens(AccountIDTokensConfig{Account: idTokenAccount, Audience: idTokenAudience, IAMCredentialsURL: server.URL})
	require.NoError(t, err)
	first, err := tokens.Token(t.Context())
	require.NoError(t, err)
	second, err := tokens.Token(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"opaque-1", "opaque-2"}, []string{first, second})
}
