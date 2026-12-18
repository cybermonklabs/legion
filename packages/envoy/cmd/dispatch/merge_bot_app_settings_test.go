package main

import (
	"crypto/rsa"
	"encoding/base64"
	encodingpem "encoding/pem"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MERGE_BOT_APP_CLIENT_ID": func(t *testing.T) {
		key, pemText := githubapptest.Key(t)
		values := mergeBotAppEnvironment(pemText, map[string]string{"DISPATCH_MERGE_BOT_APP_CLIENT_ID": " Iv1.from-the-table "})
		if issuer, _ := mergeBotAppSigns(t, values, &key.PublicKey); issuer != "Iv1.from-the-table" {
			t.Errorf("the merge bot App's JWT names %q, want Iv1.from-the-table", issuer)
		}
	},
	"DISPATCH_MERGE_BOT_APP_ID": func(t *testing.T) {
		key, pemText := githubapptest.Key(t)
		values := mergeBotAppEnvironment(pemText, map[string]string{"DISPATCH_MERGE_BOT_APP_ID": " 4343 "})
		if _, appID := mergeBotAppSigns(t, values, &key.PublicKey); appID != 4343 {
			t.Errorf("the merge bot App's calls carry App ID %d, want 4343", appID)
		}
	},
	"DISPATCH_MERGE_BOT_APP_PEM_B64": func(t *testing.T) {
		// mergeBotAppSigns checks the JWT's signature against the key, given as its base64 here.
		key, pemText := githubapptest.Key(t)
		values := mergeBotAppEnvironment(base64.StdEncoding.EncodeToString([]byte(pemText)), nil)
		if issuer, _ := mergeBotAppSigns(t, values, &key.PublicKey); issuer != "Iv1.merge-bot" {
			t.Errorf("the merge bot App's JWT names %q, want Iv1.merge-bot", issuer)
		}
	},
})

// mergeBotAppEnvironment is the three DISPATCH_MERGE_BOT_APP_* settings of a merge bot App whose
// key is pem, with overrides applied over them; an override of "" leaves the variable empty.
func mergeBotAppEnvironment(pem string, overrides map[string]string) map[string]string {
	values := map[string]string{
		"DISPATCH_MERGE_BOT_APP_CLIENT_ID": "Iv1.merge-bot",
		"DISPATCH_MERGE_BOT_APP_ID":        "4242",
		"DISPATCH_MERGE_BOT_APP_PEM_B64":   pem,
	}
	maps.Copy(values, overrides)
	return values
}

// mergeBotAppSigns builds the merge bot's writer main builds from the settings values hold,
// against a stand-in for GitHub, and has it mint a check-write token. It answers the issuer of the
// App JWT the stand-in was sent, whose signature it checks against public, and the App ID the
// request observer was handed with that call.
func mergeBotAppSigns(t *testing.T, values map[string]string, public *rsa.PublicKey) (issuer string, appID int64) {
	t.Helper()
	authorizations := make(chan string, 1)
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path != "GET /repos/acme/widgets/installation" {
			githubtest.Unexpected(t, w, r)
			return
		}
		select {
		case authorizations <- r.Header.Get("Authorization"):
		default:
		}
		w.WriteHeader(http.StatusNotFound)
	}})
	values = maps.Clone(values)
	values["DISPATCH_GITHUB_API_BASE"] = base
	boot := resolveWith(t, values)
	writer, err := boot.mergeBotWriter(nil, nil, nil)
	if err != nil || writer == nil {
		t.Fatalf("mergeBotWriter: %v, %v; want the merge bot App's client", writer, err)
	}
	ctx := githubapp.WithRequestObserver(t.Context(), func(answer githubapp.RequestAnswer) { appID = answer.AppID })
	if _, _, err := writer.RepositoryChecksToken(ctx, "acme", "widgets"); !errors.Is(err, githubapp.ErrNoInstallation) {
		t.Fatalf("check-write token: %v, want the stand-in's 404 as ErrNoInstallation", err)
	}
	var authorization string
	select {
	case authorization = <-authorizations:
	default:
		t.Fatal("the stand-in for GitHub was sent no installation lookup")
	}
	issuer, ok := githubapptest.JWTIssuer(strings.TrimPrefix(authorization, "Bearer "), public)
	if !ok {
		t.Fatal("the installation lookup carried no App JWT the merge bot App's key signed")
	}
	return issuer, appID
}

// The merge bot App needs all three of its settings: any one or two of them stop startup naming
// the settings left unset, a blank one counting as unset. A set App's ID must be a positive decimal
// number and its key must parse, read as DISPATCH_APP_PEM_B64's is, and a refusal never quotes the
// key. With none set the bot writes through Dispatch's own App client; with all three, through a
// client of its own App.
func TestMergeBotAppSettingsRefusePartialCredentials(t *testing.T) {
	t.Parallel()
	_, pem := githubapptest.Key(t)
	encoded := base64.StdEncoding.EncodeToString([]byte(pem))
	// PEM armour around bytes that are no key, built here rather than written out, since a PEM
	// header in an added line reads to the push's leak check as a key.
	garbageArmour := string(encodingpem.EncodeToMemory(&encodingpem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("not a key")}))
	primary, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.dispatch", PEM: pem}, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name   string
		values map[string]string
		// refusal names what the error must name, and unnamed what it must not; nil accepts.
		refusal, unnamed []string
	}{
		{name: "without the client ID", values: mergeBotAppEnvironment(pem, map[string]string{"DISPATCH_MERGE_BOT_APP_CLIENT_ID": ""}),
			refusal: []string{"DISPATCH_MERGE_BOT_APP_CLIENT_ID"}, unnamed: []string{"DISPATCH_MERGE_BOT_APP_ID", "DISPATCH_MERGE_BOT_APP_PEM_B64"}},
		{name: "without the ID", values: mergeBotAppEnvironment(pem, map[string]string{"DISPATCH_MERGE_BOT_APP_ID": " "}),
			refusal: []string{"DISPATCH_MERGE_BOT_APP_ID"}, unnamed: []string{"DISPATCH_MERGE_BOT_APP_CLIENT_ID", "DISPATCH_MERGE_BOT_APP_PEM_B64"}},
		{name: "without the key", values: mergeBotAppEnvironment("", nil),
			refusal: []string{"DISPATCH_MERGE_BOT_APP_PEM_B64"}, unnamed: []string{"DISPATCH_MERGE_BOT_APP_CLIENT_ID", "DISPATCH_MERGE_BOT_APP_ID"}},
		{name: "the client ID alone", values: map[string]string{"DISPATCH_MERGE_BOT_APP_CLIENT_ID": "Iv1.merge-bot"},
			refusal: []string{"DISPATCH_MERGE_BOT_APP_ID", "DISPATCH_MERGE_BOT_APP_PEM_B64"}},
		{name: "the key alone", values: map[string]string{"DISPATCH_MERGE_BOT_APP_PEM_B64": pem},
			refusal: []string{"DISPATCH_MERGE_BOT_APP_CLIENT_ID", "DISPATCH_MERGE_BOT_APP_ID"}, unnamed: []string{"PRIVATE KEY"}},
		{name: "an ID that is no number", values: mergeBotAppEnvironment(pem, map[string]string{"DISPATCH_MERGE_BOT_APP_ID": "the-merge-bot"}),
			refusal: []string{"DISPATCH_MERGE_BOT_APP_ID"}},
		{name: "an ID of zero", values: mergeBotAppEnvironment(pem, map[string]string{"DISPATCH_MERGE_BOT_APP_ID": "0"}),
			refusal: []string{"DISPATCH_MERGE_BOT_APP_ID"}},
		{name: "a negative ID", values: mergeBotAppEnvironment(pem, map[string]string{"DISPATCH_MERGE_BOT_APP_ID": "-4242"}),
			refusal: []string{"DISPATCH_MERGE_BOT_APP_ID"}},
		{name: "a key that is not base64", values: mergeBotAppEnvironment("not base64!", nil),
			refusal: []string{"DISPATCH_MERGE_BOT_APP_PEM_B64"}, unnamed: []string{"not base64!"}},
		{name: "base64 of no key", values: mergeBotAppEnvironment(base64.StdEncoding.EncodeToString([]byte("app private key")), nil),
			refusal: []string{"DISPATCH_MERGE_BOT_APP_PEM_B64", "base64 of a PEM"}, unnamed: []string{"app private key"}},
		{name: "PEM armour around garbage", values: mergeBotAppEnvironment(garbageArmour, nil),
			refusal: []string{"DISPATCH_MERGE_BOT_APP_PEM_B64", "plain PEM"}, unnamed: []string{"bm90IGEga2V5"}},
		{name: "no setting at all"},
		{name: "a complete App", values: mergeBotAppEnvironment(pem, nil)},
		{name: "a complete App with a base64 key", values: mergeBotAppEnvironment(encoded, nil)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			boot, err := resolveBootConfig(bootEnvironment(row.values))
			if row.refusal != nil {
				if err == nil {
					t.Fatalf("resolveBootConfig: %t loaded, want a refusal naming %q", boot.MergeBotApp != nil, row.refusal)
				}
				for _, want := range row.refusal {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("err = %v, want it to name %s", err, want)
					}
				}
				for _, text := range append(row.unnamed, pem, encoded) {
					for _, part := range append([]string{text}, strings.Split(text, "\n")...) {
						if len(part) > 8 && strings.Contains(err.Error(), part) {
							t.Errorf("err = %v, which quotes %q", err, part)
						}
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveBootConfig: %v", err)
			}
			writer, err := boot.mergeBotWriter(primary, nil, nil)
			if err != nil {
				t.Fatalf("mergeBotWriter: %v", err)
			}
			if row.values == nil {
				if boot.MergeBotApp != nil || writer != primary {
					t.Fatalf("no setting: MergeBotApp loaded %t, writer is Dispatch's own client %t; want none and Dispatch's own", boot.MergeBotApp != nil, writer == primary)
				}
				return
			}
			if app := boot.MergeBotApp; app == nil || app.ClientID != "Iv1.merge-bot" || app.ID != 4242 || app.PEM != pem {
				t.Fatalf("MergeBotApp loaded %t, want Iv1.merge-bot, 4242 and the key's PEM", app != nil)
			}
			if writer == nil || writer == primary {
				t.Fatalf("a complete App: the writer is Dispatch's own client %t, want the merge bot App's", writer == primary)
			}
		})
	}
}

// The dev sign-in fence holds the merge bot App's key as it holds an environment App key: with the
// flag it may sign calls only to a loopback API, whether or not the primary App has a key. Without
// the flag, or with no merge bot App, the fence asks nothing of it.
func TestMergeBotAppCredentialsRespectDevSignInFence(t *testing.T) {
	t.Parallel()
	_, pem := githubapptest.Key(t)
	with := func(overrides map[string]string) map[string]string {
		merged := mergeBotAppEnvironment(pem, nil)
		maps.Copy(merged, overrides)
		return merged
	}
	// Unset, the merge bot App calls https://api.github.com.
	for base, shown := range map[string]string{
		"":                               "",
		"https://api.github.com":         "https://api.github.com",
		"http://10.0.0.5:9022":           "http://10.0.0.5:9022",
		"https://ghe.example.com/api/v3": "https://ghe.example.com/api/v3",
	} {
		err := devSignInLoadedFence(devSignInBoot(t, with(map[string]string{"DISPATCH_GITHUB_API_BASE": base})), devSignInOrigin, nil, appCredentialSource{})
		if err == nil || !strings.Contains(err.Error(), "DISPATCH_GITHUB_API_BASE="+strconv.Quote(shown)) || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_APP_PEM_B64") {
			t.Errorf("DISPATCH_GITHUB_API_BASE=%q: err = %v, want a refusal naming DISPATCH_GITHUB_API_BASE=%q and DISPATCH_MERGE_BOT_APP_PEM_B64", base, err, shown)
		}
		if err != nil && strings.Contains(err.Error(), strings.Split(pem, "\n")[1]) {
			t.Errorf("the refusal quotes the merge bot App's key: %v", err)
		}
	}
	// A throwaway key against a fake on a loopback host signs, beside a primary App's key or not.
	for _, base := range []string{"http://127.0.0.1:9022", "http://localhost:9022", "http://[::1]:9022"} {
		boot := devSignInBoot(t, with(map[string]string{"DISPATCH_GITHUB_API_BASE": base}))
		for _, app := range []*auth.AppConfig{nil, {ClientID: "Iv1.app", PEM: "app private key"}} {
			if err := devSignInLoadedFence(boot, devSignInOrigin, app, appCredentialSource{}); err != nil {
				t.Errorf("DISPATCH_GITHUB_API_BASE=%s, a primary App %+v: %v, want a loopback host accepted", base, app, err)
			}
		}
	}
	// Without the flag, and with no merge bot App, the fence asks nothing of the key.
	if err := devSignInLoadedFence(devSignInBoot(t, with(map[string]string{"DISPATCH_DEV_SIGNIN": ""})), devSignInOrigin, nil, appCredentialSource{}); err != nil {
		t.Errorf("a merge bot key reaching GitHub without the flag: %v, want accepted", err)
	}
	if err := devSignInLoadedFence(devSignInBoot(t, map[string]string{"DISPATCH_GITHUB_API_BASE": "https://api.github.com"}), devSignInOrigin, nil, appCredentialSource{}); err != nil {
		t.Errorf("no merge bot App with the flag: %v, want accepted", err)
	}
}
