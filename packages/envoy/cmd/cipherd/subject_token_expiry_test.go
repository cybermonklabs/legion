package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheBinaryTakesOnlyASubjectTokenWhoseExpiryIsATime(t *testing.T) {
	t.Parallel()
	const (
		invalid, unavailable = "invalid_request", "temporarily_unavailable"
		year10000            = 253402300800
		issued               = `select count(*) from oauth_access_tokens`
		liveLogin            = `select count(*) from launcher_credentials where id = $1 and revoked_at is null and expires_at > now()`
		storedLogins         = `select coalesce(md5(string_agg(concat_ws('|', id, expires_at, revoked_at), ',' order by id)), '') from launcher_credentials`
	)
	cluster, google := oidctest.New(t), oidctest.New(t)
	googleKey := google.PublishKey(t, "google-key")
	binary, giveUp := brokerGivingUp(t)
	starts := func(github *oidctest.Issuer) (*liveBroker, *pgx.Conn) {
		databaseURL := storetest.URL(t)
		broker := startBroker(t, brokerOptions{Binary: binary, Env: append(googleExchangeEnv(t, databaseURL, cluster, github, google, longAccessSeconds),
			"BROKER_EXCHANGE_WORKFLOWS="+workflowRepository+"="+workflowPath+"="+workflowRef+"="+project+"="+person, giveUp)})
		broker.AwaitRecord(t, "token exchange", map[string]any{"state": "on", "github": true})
		return newLiveBroker(broker.Addr, proofKey(t)), connectToBroker(t, databaseURL)
	}
	count := func(t *testing.T, conn *pgx.Conn, query string, args ...any) (n int) {
		t.Helper()
		if err := conn.QueryRow(testwait.Context(t), query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	refuses := func(t *testing.T, live *liveBroker, form url.Values, wantStatus int, wantError string) {
		t.Helper()
		status, body := tradesUnlogged(t, live, form)
		token, login := body["access_token"] != nil, body["credential_id"] != nil
		if status != wantStatus || body["error"] != wantError || token || login {
			t.Errorf("the exchange = %d %v, with a token %t and a login %t; want %d %s with neither", status, body["error"], token, login, wantStatus, wantError)
		}
	}
	ahead, passed := time.Now().Add(10*time.Minute).Unix(), time.Now().Add(-10*time.Minute).Unix()
	workflow := func(t *testing.T, github *oidctest.Issuer, key *oidctest.Key, exp any) url.Values {
		t.Helper()
		claims := workflowRunClaims(github, workflowRef)
		claims["iat"], claims["exp"] = time.Now().Add(-20*time.Minute).Unix(), exp
		return workflowForm(github.Mint(t, key, claims))
	}

	unread := oidctest.New(t)
	unreadKey := unread.PublishKey(t, "github-key")
	unread.FailKeys(http.StatusServiceUnavailable)
	live, conn := starts(unread)
	for _, c := range []struct {
		name   string
		exp    any
		status int
		error  string
	}{
		{"null", nil, http.StatusBadRequest, invalid},
		{"0", 0, http.StatusBadRequest, invalid},
		{"half a second", 0.5, http.StatusBadRequest, invalid},
		{"after the year 9999", year10000, http.StatusBadRequest, invalid},
		{"ahead", ahead, http.StatusServiceUnavailable, unavailable},
		{"passed", passed, http.StatusServiceUnavailable, unavailable},
		{"text", "soon", http.StatusServiceUnavailable, unavailable},
	} {
		t.Run("under keys that cannot be read, "+c.name, func(t *testing.T) {
			before := count(t, conn, issued)
			refuses(t, live, workflow(t, unread, unreadKey, c.exp), c.status, c.error)
			if got := count(t, conn, issued) - before; got != 0 {
				t.Errorf("the refused trade stored %d access tokens, want none", got)
			}
		})
	}

	github := oidctest.New(t)
	githubKey := github.PublishKey(t, "github-key")
	live, conn = starts(github)
	for _, c := range []struct {
		name  string
		exp   any
		taken bool
	}{
		{"ahead", ahead, true},
		{"passed", passed, false},
		{"null", nil, false},
		{"0", 0, false},
		{"half a second", 0.5, false},
		{"after the year 9999", year10000, false},
		{"text", "soon", false},
	} {
		t.Run("a workflow's, "+c.name, func(t *testing.T) {
			before, want := count(t, conn, issued), 0
			form := workflow(t, github, githubKey, c.exp)
			if c.taken {
				want = 1
				if status, body := tradesUnlogged(t, live, form); status != http.StatusOK {
					t.Errorf("the exchange = %d %v, want 200", status, body["error"])
				}
			}
			for range 2 {
				refuses(t, live, form, http.StatusBadRequest, invalid)
			}
			if got := count(t, conn, issued) - before; got != want {
				t.Errorf("the token was traded for %d access tokens, want %d", got, want)
			}
		})
	}

	machine := func(t *testing.T, exp any) url.Values {
		t.Helper()
		claims := machineClaims(google, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName)
		claims["iat"], claims["exp"] = time.Now().Add(-20*time.Minute).Unix(), exp
		return machineForm(google.Mint(t, googleKey, claims), "example-machine-1")
	}
	logins := func(t *testing.T) (digest string) {
		t.Helper()
		if err := conn.QueryRow(testwait.Context(t), storedLogins).Scan(&digest); err != nil {
			t.Fatal(err)
		}
		return digest
	}
	refusesMachine := func(state string) {
		for _, c := range []struct {
			name string
			exp  any
		}{{"passed", passed}, {"null", nil}, {"0", 0}} {
			t.Run("a machine's "+state+", "+c.name, func(t *testing.T) {
				tokens, before := count(t, conn, issued), logins(t)
				refuses(t, live, machine(t, c.exp), http.StatusBadRequest, invalid)
				if got := count(t, conn, issued) - tokens; got != 0 {
					t.Errorf("the refused trade stored %d access tokens, want none", got)
				}
				if logins(t) != before {
					t.Error("the refused trade created, renewed or ended a stored login")
				}
			})
		}
	}
	refusesMachine("with no login")
	if !t.Run("a machine's, ahead", func(t *testing.T) {
		status, body := tradesUnlogged(t, live, machine(t, ahead))
		login, _ := body["credential_id"].(string)
		if status != http.StatusOK || body["access_token"] == nil || login == "" {
			t.Fatalf("the machine's trade = %d %v, want 200 with a login and a token", status, body["error"])
		}
		if count(t, conn, liveLogin, login) != 1 {
			t.Fatal("the login that the machine's trade gave is not stored as live")
		}
	}) {
		return
	}
	refusesMachine("with a login")
}

// tradesUnlogged sends a trade as liveBroker.exchange does. That logs each answer, and this does not.
func tradesUnlogged(t *testing.T, live *liveBroker, form url.Values) (int, map[string]any) {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, live.base+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", formContentType)
	response, err := live.dpop.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatalf("read the exchange's answer with status %d: %v", response.StatusCode, err)
	}
	return response.StatusCode, body
}
