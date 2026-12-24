package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"ENVOY_URL": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.EnvoyURL != "http://127.0.0.1:9020" {
			t.Errorf("unset: EnvoyURL = %q", boot.EnvoyURL)
		}
		if boot := resolveWith(t, map[string]string{"ENVOY_URL": "http://listener.example:9020/"}); boot.EnvoyURL != "http://listener.example:9020" {
			t.Errorf("EnvoyURL = %q", boot.EnvoyURL)
		}
		refusedWith(t, map[string]string{"ENVOY_URL": "listener.example:9020"}, "ENVOY_URL")
	},
	"ENVOY_SUSPENDED_ROSTER": func(t *testing.T) {
		readsOneOrUnset(t, "ENVOY_SUSPENDED_ROSTER", func(boot bootConfig) bool { return boot.SuspendedRoster })
	},
	"ENVOY_MARK_LEADER_READ": func(t *testing.T) {
		readsOneOrUnset(t, "ENVOY_MARK_LEADER_READ", func(boot bootConfig) bool { return boot.MarkLeaderRead })
	},
	"ENVOY_SESSION_LIVE_WINDOW": func(t *testing.T) {
		holder := session.SessionEntry{UpdatedAt: time.Now().Add(-10 * time.Minute).UnixMilli()}
		if state := resolveWith(t, map[string]string{"ENVOY_SESSION_LIVE_WINDOW": "30m"}).RoleHolderWindows.EntryState(holder); state != session.Live {
			t.Errorf("ENVOY_SESSION_LIVE_WINDOW=30m: a holder that registered 10m ago reads %s, want live", state)
		}
		if state := resolveWith(t, nil).RoleHolderWindows.EntryState(holder); state != session.Unresponsive {
			t.Errorf("unset: a holder that registered 10m ago reads %s, want unresponsive on the compiled 5m window", state)
		}
		refusedWith(t, map[string]string{"ENVOY_SESSION_LIVE_WINDOW": "0s"}, "ENVOY_SESSION_LIVE_WINDOW")
	},
	"ENVOY_SESSION_GONE_HORIZON": func(t *testing.T) {
		holder := session.SessionEntry{UpdatedAt: time.Now().Add(-90 * time.Minute).UnixMilli()}
		if state := resolveWith(t, map[string]string{"ENVOY_SESSION_GONE_HORIZON": "3h"}).RoleHolderWindows.EntryState(holder); state != session.Unresponsive {
			t.Errorf("ENVOY_SESSION_GONE_HORIZON=3h: a holder that registered 90m ago reads %s, want unresponsive", state)
		}
		if state := resolveWith(t, nil).RoleHolderWindows.EntryState(holder); state != session.Gone {
			t.Errorf("unset: a holder that registered 90m ago reads %s, want gone on the compiled 1h horizon", state)
		}
		refusedWith(t, map[string]string{"ENVOY_SESSION_GONE_HORIZON": "-1m"}, "ENVOY_SESSION_GONE_HORIZON")
	},
	"ENVOY_TOKEN": func(t *testing.T) {
		sent := func(overrides map[string]string) string {
			t.Helper()
			authorization := make(chan string, 1)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authorization <- r.Header.Get("Authorization")
				_, _ = w.Write([]byte("[]"))
			}))
			defer listener.Close()
			overrides["ENVOY_URL"] = listener.URL
			request := signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil), "alice")
			response := httptest.NewRecorder()
			routerFor(t, resolveWith(t, overrides), routes.AppContextOptions{Store: storetest.Open(t)}).ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/agents: %d %s", response.Code, response.Body.String())
			}
			select {
			case got := <-authorization:
				return got
			default:
				t.Fatal("GET /api/v1/agents answered without calling the listener")
				return ""
			}
		}
		if got := sent(map[string]string{"ENVOY_TOKEN": "listener-token"}); got != "Bearer listener-token" {
			t.Errorf("ENVOY_TOKEN"+"=listener-token: the listener received Authorization %q", got)
		}
		if got := sent(map[string]string{}); got != "" {
			t.Errorf("unset: the listener received Authorization %q, want none", got)
		}
	},
	"ENVOY_ACCOUNT_TOKEN_FILE": func(t *testing.T) {
		tokenFile := writeFile(t, "listener-account-token", "account-token\n")
		if got := listenerBearers(t, map[string]string{"ENVOY_ACCOUNT_TOKEN_FILE": " " + tokenFile + " "}, "Bearer account-token"); strings.Join(got, ",") != "Bearer account-token" {
			t.Errorf("ENVOY_ACCOUNT_TOKEN_FILE: the listener received Authorization %q, want the file's token alone", got)
		}
		if got := listenerBearers(t, map[string]string{"ENVOY_ACCOUNT_TOKEN_FILE": tokenFile, "ENVOY_TOKEN": "listener-token"}, "Bearer listener-token"); strings.Join(got, ",") != "Bearer account-token,Bearer account-token,Bearer listener-token" {
			t.Errorf("both set: the listener received Authorization %q, want the file's token twice, then on its second 401 the shared token", got)
		}
	},
	"ENVOY_ACCOUNT_GOOGLE_AUDIENCE": func(t *testing.T) {
		const minted = "eyJhbGciOiJub25lIn0.eyJleHAiOjQxMDI0NDQ4MDB9.c2ln"
		audiences := make(chan string, 1)
		metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Metadata-Flavor", "Google")
			if r.URL.Path == "/computeMetadata/v1/instance/service-accounts/default/identity" {
				select {
				case audiences <- r.URL.Query().Get("audience"):
				default:
				}
				_, _ = w.Write([]byte(minted))
				return
			}
			http.NotFound(w, r)
		}))
		defer metadata.Close()
		t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(metadata.URL, "http://"))
		if got := listenerBearers(t, map[string]string{"ENVOY_ACCOUNT_GOOGLE_AUDIENCE": " envoy-listener "}, "Bearer "+minted); strings.Join(got, ",") != "Bearer "+minted {
			t.Errorf("ENVOY_ACCOUNT_GOOGLE_AUDIENCE: the listener received Authorization %q, want the minted token alone", got)
		}
		if got := <-audiences; got != "envoy-listener" {
			t.Errorf("the metadata server was asked for audience %q, want envoy-listener", got)
		}
		refusedWith(t, map[string]string{"ENVOY_ACCOUNT_GOOGLE_AUDIENCE": "envoy-listener", "ENVOY_ACCOUNT_TOKEN_FILE": "/run/token"}, "ENVOY_ACCOUNT_GOOGLE_AUDIENCE")
	},
})

func readsOneOrUnset(t *testing.T, name string, on func(bootConfig) bool) {
	t.Helper()
	if on(resolveWith(t, nil)) || on(resolveWith(t, map[string]string{name: ""})) {
		t.Errorf("%s unset or empty: on, want off", name)
	}
	if !on(resolveWith(t, map[string]string{name: "1"})) {
		t.Errorf("%s=1: off, want on", name)
	}
	for _, value := range []string{"true", "on", "yes", "0", "off", " 1", "1 ", "2"} {
		refusedWith(t, map[string]string{name: value}, fmt.Sprintf("%s=%q (expected 1 or unset)", name, value))
	}
}

// Each mark setting wires its own reader into the API: ENVOY_MARK_LEADER_READ alone gives claim
// writes the leader's mark read, which keeps a suspended holder's claim, whatever
// ENVOY_SUSPENDED_ROSTER says, and ENVOY_SUSPENDED_ROSTER alone gives only the display its read.
func TestEachMarkSettingWiresItsOwnReader(t *testing.T) {
	t.Parallel()
	_, natsURL := testnats.Start(t)
	client := connectDispatchPublisher(t, natsURL, natsURL)
	for _, row := range []struct {
		name                        string
		leaderRead, suspendedRoster bool
	}{
		{"neither", false, false},
		{"ENVOY_MARK_LEADER_READ alone", true, false},
		{"ENVOY_SUSPENDED_ROSTER alone", false, true},
		{"both", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			boot := bootConfig{IdentityHeader: "X-Test-Identity", MarkLeaderRead: row.leaderRead, SuspendedRoster: row.suspendedRoster}
			deps := builtStartup(t, boot, client).appCtx.APIDeps()
			if wired := deps.LeaderSuspension != nil; wired != row.leaderRead {
				t.Errorf("claim writes' leader mark read wired = %t, want %t", wired, row.leaderRead)
			}
			if wired := deps.SessionSuspension != nil; wired != row.suspendedRoster {
				t.Errorf("display's mark read wired = %t, want %t", wired, row.suspendedRoster)
			}
		})
	}
}
