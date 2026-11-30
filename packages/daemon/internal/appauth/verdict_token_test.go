package appauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// mintedAsAsked answers a token exchange with a token that holds what the request asked for, as
// GitHub mints one, named token.
func mintedAsAsked(t *testing.T, token string) func(int, accessTokensBody) (int, string) {
	expires := time.Date(2026, 11, 29, 13, 0, 0, 0, time.UTC).Format(time.RFC3339)
	return func(_ int, body accessTokensBody) (int, string) {
		held, err := json.Marshal(body.Permissions)
		if err != nil {
			t.Errorf("encode the permissions asked: %v", err)
		}
		return http.StatusCreated, fmt.Sprintf(`{"token":%q,"expires_at":%q,"permissions":%s}`, token, expires, held)
	}
}

// The verdict token is the implement App's installation token on the owner, asked for checks and
// commit statuses at write, merge queues and metadata at read, and nothing else: the writer of
// legion-verdict creates and updates check runs and sets commit statuses with it, which neither of
// the App's role tokens may do both of, and its sweep reads each merge queue's entries with it. It
// is cached under a scope of its own, so the implement App's write token of the same owner never
// stands in for it, nor it for that token. Each permission is cut to what the installation is
// granted, as every mint's is: a permission the account granted the App none of is left out. A
// grant of none of the set asks for nothing, which GitHub would read as every permission the
// installation holds, so the mint is refused instead. An answer wider than the ask is refused too,
// and the refusal carries no token.
func TestTheVerdictTokenIsTheImplementAppsChecksAndStatusesAlone(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	t.Run("the set asked for, cached apart from the write token", func(t *testing.T) {
		github := &keyModeGitHub{owners: []string{"acme"}, slug: "legion-implementer", answer: mintedAsAsked(t, "ghs_minted")}
		tokens := keyModeManager(t, github, &now, &bytes.Buffer{})
		lease, err := tokens.VerdictToken(context.Background(), "acme")
		if err != nil || lease.Token != "ghs_minted" {
			t.Fatalf("VerdictToken = %+v, %v; want the minted token", lease, err)
		}
		want := map[string]string{"checks": "write", "statuses": "write", "merge_queues": "read", "metadata": "read"}
		if asked := github.exchanges(); len(asked) != 1 || !maps.Equal(asked[0].Permissions, want) {
			t.Fatalf("the exchanges asked for %+v, want one asking for %v", asked, want)
		}
		if got := BotUserID(lease.Identity); got != 100000001 {
			t.Errorf("the verdict lease's bot user id = %d, want 100000001, the id GitHub answered for the App's bot", got)
		}
		if _, err := tokens.Token(context.Background(), Implement, "acme"); err != nil {
			t.Fatalf("Token: %v", err)
		}
		if _, err := tokens.VerdictToken(context.Background(), "ACME"); err != nil {
			t.Fatalf("VerdictToken again: %v", err)
		}
		asked := github.exchanges()
		if len(asked) != 2 || !maps.Equal(asked[1].Permissions, writePermissions[Implement]) {
			t.Fatalf("the exchanges asked for %+v, want the write token minted apart and the verdict token served from its cache", asked)
		}
	})

	t.Run("cut to the installation's grant", func(t *testing.T) {
		github := &keyModeGitHub{owners: []string{"acme"}, slug: "legion-implementer", answer: mintedAsAsked(t, "ghs_minted"),
			grants: map[string]string{"checks": "write", "metadata": "read", "contents": "write"}}
		tokens := keyModeManager(t, github, &now, &bytes.Buffer{})
		if _, err := tokens.VerdictToken(context.Background(), "acme"); err != nil {
			t.Fatalf("VerdictToken: %v", err)
		}
		want := map[string]string{"checks": "write", "metadata": "read"}
		if asked := github.exchanges(); len(asked) != 1 || !maps.Equal(asked[0].Permissions, want) {
			t.Fatalf("the exchanges asked for %+v, want one asking for %v, what the installation is granted of the set", asked, want)
		}
	})

	t.Run("a grant of none of the set", func(t *testing.T) {
		github := &keyModeGitHub{owners: []string{"acme"}, slug: "legion-implementer", answer: mintedAsAsked(t, "ghs_minted"),
			grants: map[string]string{"contents": "write"}}
		tokens := keyModeManager(t, github, &now, &bytes.Buffer{})
		if lease, err := tokens.VerdictToken(context.Background(), "acme"); err == nil || lease.Token != "" || !errors.Is(err, errGrantedNone) {
			t.Fatalf("VerdictToken = %+v, %v; want no lease and the refusal of a grant of nothing asked", lease, err)
		}
		if asked := github.exchanges(); len(asked) != 0 {
			t.Fatalf("the exchanges asked for %+v, want none", asked)
		}
	})

	t.Run("an answer wider than the ask", func(t *testing.T) {
		expires := now.Add(time.Hour).Format(time.RFC3339)
		github := &keyModeGitHub{owners: []string{"acme"}, slug: "legion-implementer", answer: func(int, accessTokensBody) (int, string) {
			return http.StatusCreated, `{"token":"ghs_wide","expires_at":"` + expires +
				`","permissions":{"checks":"write","statuses":"write","metadata":"read","contents":"write"}}`
		}}
		tokens := keyModeManager(t, github, &now, &bytes.Buffer{})
		lease, err := tokens.VerdictToken(context.Background(), "acme")
		if err == nil || lease.Token != "" || strings.Contains(err.Error(), "ghs_wide") || !strings.Contains(err.Error(), "contents: write") {
			t.Fatalf("VerdictToken = %+v, %v; want no lease and a refusal naming contents: write and no token", lease, err)
		}
	})
}

// In token mode the daemon holds no key to mint the verdict token with, and its token_command
// releases the role profiles' tokens alone: VerdictToken answers ErrNoVerdictToken and runs no
// command and asks GitHub nothing.
func TestTokenModeMintsNoVerdictToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("token mode asked GitHub %s %s for a verdict token", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}))
	defer server.Close()
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "12345", TokenCommand: "echo ran >&2; exit 3"}},
		Options{BaseURL: server.URL, HTTPClient: server.Client()})
	defer tokens.Close()
	if lease, err := tokens.VerdictToken(context.Background(), "acme"); !errors.Is(err, ErrNoVerdictToken) || lease.Token != "" {
		t.Fatalf("VerdictToken in token mode = %+v, %v; want ErrNoVerdictToken", lease, err)
	}
}

// The bot user's id a lease's identity names (BotUserID) is the id GET /users/<login> answered,
// which botIdentity writes into the identity's noreply email. The writer of legion-verdict tells the
// App bot's commit statuses by it, since a rename of the App changes the bot's login and not its
// id. An identity that names no id, or one that is not a whole positive number, gives 0, which tells
// no status as the bot's.
func TestBotUserIDIsTheIDALeasesIdentityNames(t *testing.T) {
	_, privatePEM := testAppKey(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/legion-renamed[bot]" {
			t.Errorf("unexpected GitHub path %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"id":271566630}`)
	}))
	defer server.Close()
	m := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "12345", PrivateKey: privatePEM}}, Options{BaseURL: server.URL, HTTPClient: server.Client()})
	defer m.Close()
	identity, err := m.botIdentity(context.Background(), "legion-renamed[bot]", "installation-1")
	if err != nil {
		t.Fatalf("read the bot identity: %v", err)
	}
	if got := BotUserID(identity); got != 271566630 {
		t.Fatalf("BotUserID(%+v) = %d, want 271566630, the id GitHub answered", identity, got)
	}
	for _, none := range []GitIdentity{
		{},
		{Name: "legion[bot]", Email: "legion@example.invalid"},
		{Name: "legion[bot]", Email: "x7+legion[bot]@users.noreply.github.com"},
		{Name: "legion[bot]", Email: "+legion[bot]@users.noreply.github.com"},
		{Name: "legion[bot]", Email: "0+legion[bot]@users.noreply.github.com"},
	} {
		if got := BotUserID(none); got != 0 {
			t.Errorf("BotUserID(%+v) = %d, want 0: it names no id", none, got)
		}
	}
}
