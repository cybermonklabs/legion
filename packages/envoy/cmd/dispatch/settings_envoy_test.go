package main

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	envoyconfig "github.com/sjawhar/envoy/internal/config"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/roleresolution"
)

const (
	mintedListenerAccount  = "dispatch-cipher@example-project.iam.gserviceaccount.com"
	mintedListenerAudience = "https://dispatch-listener.example"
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
	"ENVOY_SESSION_LIVE_WINDOW": func(t *testing.T) {
		holder := roleresolution.SessionEntry{UpdatedAt: time.Now().Add(-10 * time.Minute).UnixMilli()}
		if state := resolveWith(t, map[string]string{"ENVOY_SESSION_LIVE_WINDOW": "30m"}).RoleHolderWindows.EntryState(holder); state != roleresolution.SessionLive {
			t.Errorf("ENVOY_SESSION_LIVE_WINDOW=30m: a holder that registered 10m ago reads %s, want live", state)
		}
		if state := resolveWith(t, nil).RoleHolderWindows.EntryState(holder); state != roleresolution.SessionUnresponsive {
			t.Errorf("unset: a holder that registered 10m ago reads %s, want unresponsive on the compiled 5m window", state)
		}
		refusedWith(t, map[string]string{"ENVOY_SESSION_LIVE_WINDOW": "0s"}, "ENVOY_SESSION_LIVE_WINDOW")
	},
	"ENVOY_SESSION_GONE_HORIZON": func(t *testing.T) {
		holder := roleresolution.SessionEntry{UpdatedAt: time.Now().Add(-90 * time.Minute).UnixMilli()}
		if state := resolveWith(t, map[string]string{"ENVOY_SESSION_GONE_HORIZON": "3h"}).RoleHolderWindows.EntryState(holder); state != roleresolution.SessionUnresponsive {
			t.Errorf("ENVOY_SESSION_GONE_HORIZON=3h: a holder that registered 90m ago reads %s, want unresponsive", state)
		}
		if state := resolveWith(t, nil).RoleHolderWindows.EntryState(holder); state != roleresolution.SessionGone {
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
		t.Parallel()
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
	envoyconfig.DispatchIDTokenAccountEnvVar: func(t *testing.T) {
		const minted = "eyJhbGciOiJub25lIn0.eyJleHAiOjQxMDI0NDQ4MDB9.c2ln"
		ciphertokentest.NewMetadataStand(t)
		iam := ciphertokentest.NewIAMStand(t)
		iam.AnswersToken(minted)
		given := map[string]string{envoyconfig.DispatchIDTokenAccountEnvVar: " " + mintedListenerAccount + " ", envoyconfig.DispatchIDTokenAudienceEnvVar: mintedListenerAudience}
		atStand := func(boot *bootConfig) { boot.EnvoyMintedIdentity.IAMCredentialsURL = iam.Server.URL }
		if got := listenerBearersOf(t, given, "Bearer "+minted, atStand); strings.Join(got, ",") != "Bearer "+minted {
			t.Errorf("%s: the listener received Authorization %q, want the minted token alone", envoyconfig.DispatchIDTokenAccountEnvVar, got)
		}
		requests := iam.Requests()
		if len(requests) != 1 || requests[0].Path != "/v1/projects/-/serviceAccounts/"+mintedListenerAccount+":generateIdToken" || requests[0].Body["audience"] != mintedListenerAudience {
			t.Errorf("IAM Credentials was asked %+v, want one generateIdToken of %s for %s", requests, mintedListenerAccount, mintedListenerAudience)
		}
	},
	envoyconfig.DispatchIDTokenAudienceEnvVar: func(t *testing.T) {
		boot := resolveWith(t, map[string]string{envoyconfig.DispatchIDTokenAccountEnvVar: mintedListenerAccount, envoyconfig.DispatchIDTokenAudienceEnvVar: " " + mintedListenerAudience + " "})
		if want := (dispatchenvoy.MintedIdentity{Account: mintedListenerAccount, Audience: mintedListenerAudience}); boot.EnvoyMintedIdentity != want {
			t.Errorf("EnvoyMintedIdentity = %+v, want %+v", boot.EnvoyMintedIdentity, want)
		}
		if boot := resolveWith(t, nil); boot.EnvoyMintedIdentity.Named() {
			t.Errorf("unset: EnvoyMintedIdentity = %+v, want none", boot.EnvoyMintedIdentity)
		}
	},
})

func TestDispatchsListenerIdentityIsOneSourceAtBoot(t *testing.T) {
	t.Parallel()
	file, google := envoyconfig.DispatchAccountTokenFileEnvVar, envoyconfig.DispatchGoogleAudienceEnvVar
	account, audience := envoyconfig.DispatchIDTokenAccountEnvVar, envoyconfig.DispatchIDTokenAudienceEnvVar
	minted := func(extra map[string]string) map[string]string {
		env := map[string]string{account: mintedListenerAccount, audience: mintedListenerAudience}
		maps.Copy(env, extra)
		return env
	}
	for _, row := range []struct {
		name, naming string
		env          map[string]string
	}{
		{"a token file and a Google audience", file + " and " + google + " each name", map[string]string{file: "/run/token", google: "envoy-listener"}},
		{"a token file and a minted account", file + " and " + account + " each name", minted(map[string]string{file: "/run/token"})},
		{"a Google audience and a minted account", google + " and " + account + " each name", minted(map[string]string{google: "envoy-listener"})},
		{"all three", file + ", " + google + " and " + account + " each name", minted(map[string]string{file: "/run/token", google: "envoy-listener"})},
		{"an account without an audience", audience + " is unset", map[string]string{account: mintedListenerAccount}},
		{"an audience without an account", account + " is unset", map[string]string{audience: mintedListenerAudience}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			refusedWith(t, row.env, row.naming)
		})
	}
	t.Run("control: the minted pair alone", func(t *testing.T) {
		t.Parallel()
		if boot := resolveWith(t, minted(nil)); boot.EnvoyMintedIdentity.Account != mintedListenerAccount {
			t.Errorf("the minted pair alone resolves to %+v", boot.EnvoyMintedIdentity)
		}
	})
}
