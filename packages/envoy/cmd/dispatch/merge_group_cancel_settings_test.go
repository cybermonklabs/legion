package main

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	encodingpem "encoding/pem"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func cancelEnvironment(pem string, overrides map[string]string) map[string]string {
	values := map[string]string{
		"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel",
		"DISPATCH_CANCEL_APP_ID":        "4242",
		"DISPATCH_CANCEL_APP_PEM_B64":   pem,
	}
	maps.Copy(values, overrides)
	return values
}

func cancelAppSigns(t *testing.T, values map[string]string, public *rsa.PublicKey) (issuer string, appID int64) {
	t.Helper()
	return cancelBootAppSigns(t, resolveWith(t, values), public)
}

func cancelBootAppSigns(t *testing.T, boot bootConfig, public *rsa.PublicKey) (issuer string, appID int64) {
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
	boot.MergeGroupCancels = []mergecancel.Entry{{Repo: "acme/widgets", Workflow: "ci.yaml"}}
	boot.GitHubAPIBase = base
	client, err := boot.mergeGroupCancelClient(nil, nil)
	if err != nil || client == nil {
		t.Fatalf("mergeGroupCancelClient: %v, %v; want a client", client, err)
	}
	ctx := githubapp.WithRequestObserver(t.Context(), func(answer githubapp.RequestAnswer) { appID = answer.AppID })
	if _, err := client.ReadToken(ctx, "acme", "widgets"); !errors.Is(err, githubapp.ErrNoInstallation) {
		t.Fatalf("read token: %v, want the stand-in's 404 as ErrNoInstallation", err)
	}
	var jwt string
	select {
	case authorization := <-authorizations:
		jwt = strings.TrimPrefix(authorization, "Bearer ")
	default:
		t.Fatal("the stand-in for GitHub was sent no installation lookup")
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("the installation lookup carried no App JWT")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || rsa.VerifyPKCS1v15(public, crypto.SHA256, digest[:], signature) != nil {
		t.Fatalf("the App JWT is not signed by the cancel App's key")
	}
	var claims struct {
		Iss string `json:"iss"`
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err == nil {
		err = json.Unmarshal(decoded, &claims)
	}
	if err != nil {
		t.Fatalf("the App JWT's claims do not decode: %v", err)
	}
	return claims.Iss, appID
}

func TestMergeGroupCancelsSetting(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	for _, row := range []struct {
		name, value string
		overrides   map[string]string
		want        []mergecancel.Entry
		refusal     string
	}{
		{name: "off"},
		{name: "entries", value: " acme/widgets/ci.yaml, Acme/Widgets/ci.yaml ,acme/other/merge-group.yml",
			want: []mergecancel.Entry{{Repo: "acme/widgets", Workflow: "ci.yaml"}, {Repo: "acme/other", Workflow: "merge-group.yml"}}},
		{name: "the workflow is kept as written", value: "acme/widgets/CI.yaml,acme/widgets/ci.yaml",
			want: []mergecancel.Entry{{Repo: "acme/widgets", Workflow: "CI.yaml"}, {Repo: "acme/widgets", Workflow: "ci.yaml"}}},
		{name: "apart from the merge window", value: "acme/widgets/ci.yaml",
			overrides: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "acme/other", "DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780"},
			want:      []mergecancel.Entry{{Repo: "acme/widgets", Workflow: "ci.yaml"}}},
		{name: "no workflow", value: "acme/widgets/ci.yaml,acme/widgets", refusal: `DISPATCH_MERGE_GROUP_CANCELS: entry "acme/widgets"`},
		{name: "an empty entry", value: "acme/widgets/ci.yaml,", refusal: `DISPATCH_MERGE_GROUP_CANCELS: entry ""`},
		{name: "a repository the rule refuses", value: "acme/-widgets/ci.yaml", refusal: `DISPATCH_MERGE_GROUP_CANCELS: repository "acme/-widgets"`},
		{name: "a leading dot", value: "Acme/.github/ci.yaml", refusal: `DISPATCH_MERGE_GROUP_CANCELS: repository "Acme/.github"`},
		{name: "a workflow's path", value: "acme/widgets/.github/workflows/ci.yaml", refusal: `workflow ".github/workflows/ci.yaml"`},
		{name: "no workflow file", value: "acme/widgets/ci.json", refusal: `workflow "ci.json"`},
		{name: "an empty workflow", value: "acme/widgets/", refusal: `workflow ""`},
		{name: "NATS off", value: "acme/widgets/ci.yaml", overrides: map[string]string{"DISPATCH_NATS_DISABLED": "1"},
			refusal: "DISPATCH_MERGE_GROUP_CANCELS requires NATS"},
		{name: "NATS off and the cancel off", overrides: map[string]string{"DISPATCH_NATS_DISABLED": "1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			values := cancelEnvironment(pem, row.overrides)
			values["DISPATCH_MERGE_GROUP_CANCELS"] = row.value
			boot, err := resolveBootConfig(bootEnvironment(values))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("resolveBootConfig(%q) = %v, want a refusal naming %s", row.value, err, row.refusal)
				}
				return
			}
			if err != nil || !slices.Equal(boot.MergeGroupCancels, row.want) {
				t.Fatalf("MergeGroupCancels of %q = %v, %v; want %v", row.value, boot.MergeGroupCancels, err, row.want)
			}
			if _, set := row.overrides["DISPATCH_MERGE_WINDOW_REPOS"]; !set && len(boot.MergeWindowRepos) != 0 {
				t.Fatalf("the cancel list turned the merge window on: %v", boot.MergeWindowRepos)
			}
		})
	}
}

func TestCancelSettingsRefusePartialCredentials(t *testing.T) {
	t.Parallel()
	key, pem := githubtest.Key(t)
	encoded := base64.StdEncoding.EncodeToString([]byte(pem))
	garbageArmour := string(encodingpem.EncodeToMemory(&encodingpem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("not a key")}))
	const list = "acme/widgets/ci.yaml"
	for _, row := range []struct {
		name     string
		values   map[string]string
		problems map[string]string
		unnamed  []string
		client   bool
	}{
		{name: "the list with no App", values: map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": list},
			problems: map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "required", "DISPATCH_CANCEL_APP_ID": "required", "DISPATCH_CANCEL_APP_PEM_B64": "required"}},
		{name: "the list without the client ID", values: cancelEnvironment(pem, map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": list, "DISPATCH_CANCEL_APP_CLIENT_ID": ""}),
			problems: map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "required"}},
		{name: "the list without the ID", values: cancelEnvironment(pem, map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": list, "DISPATCH_CANCEL_APP_ID": " "}),
			problems: map[string]string{"DISPATCH_CANCEL_APP_ID": "required"}},
		{name: "the list without the key", values: cancelEnvironment("", map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": list}),
			problems: map[string]string{"DISPATCH_CANCEL_APP_PEM_B64": "required"}},
		{name: "the client ID alone", values: map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel"},
			problems: map[string]string{"DISPATCH_CANCEL_APP_ID": "required", "DISPATCH_CANCEL_APP_PEM_B64": "required"}},
		{name: "the key alone", values: map[string]string{"DISPATCH_CANCEL_APP_PEM_B64": pem},
			problems: map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "required", "DISPATCH_CANCEL_APP_ID": "required"}, unnamed: []string{"PRIVATE KEY"}},
		{name: "an ID that is no number", values: cancelEnvironment(pem, map[string]string{"DISPATCH_CANCEL_APP_ID": "the-cancel-app"}),
			problems: map[string]string{"DISPATCH_CANCEL_APP_ID": "invalid"}},
		{name: "an ID of zero", values: cancelEnvironment(pem, map[string]string{"DISPATCH_CANCEL_APP_ID": "0"}),
			problems: map[string]string{"DISPATCH_CANCEL_APP_ID": "invalid"}},
		{name: "a negative ID", values: cancelEnvironment(pem, map[string]string{"DISPATCH_CANCEL_APP_ID": "-4242"}),
			problems: map[string]string{"DISPATCH_CANCEL_APP_ID": "invalid"}},
		{name: "a key that is not base64", values: cancelEnvironment("not base64!", nil),
			problems: map[string]string{"DISPATCH_CANCEL_APP_PEM_B64": "invalid"}, unnamed: []string{"not base64!"}},
		{name: "a client ID beside a key that is not base64", values: map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel", "DISPATCH_CANCEL_APP_PEM_B64": "not base64!"},
			problems: map[string]string{"DISPATCH_CANCEL_APP_PEM_B64": "invalid", "DISPATCH_CANCEL_APP_ID": "required"}, unnamed: []string{"not base64!"}},
		{name: "base64 of no key", values: cancelEnvironment(base64.StdEncoding.EncodeToString([]byte("app private key")), nil),
			problems: map[string]string{"DISPATCH_CANCEL_APP_PEM_B64": "invalid"}, unnamed: []string{"app private key"}},
		{name: "PEM armour around garbage", values: cancelEnvironment(garbageArmour, nil),
			problems: map[string]string{"DISPATCH_CANCEL_APP_PEM_B64": "invalid"}, unnamed: []string{"bm90IGEga2V5"}},
		{name: "no setting at all"},
		{name: "a complete App and no list", values: cancelEnvironment(pem, nil)},
		{name: "a complete App and the list", values: cancelEnvironment(pem, map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": list}), client: true},
		{name: "a base64 key and the list", values: cancelEnvironment(encoded, map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": list}), client: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			boot, err := resolveBootConfig(bootEnvironment(row.values))
			_, _, found := collectConfig(bootEnvironment(row.values), nil)
			got := make(map[string]string, len(found))
			for _, problem := range found {
				got[problem.Name] = problem.Class
			}
			if !maps.Equal(got, row.problems) {
				t.Errorf("configuration problems = %v, want %v", got, row.problems)
			}
			if len(row.problems) > 0 {
				if err == nil {
					t.Fatalf("resolveBootConfig: no error, want problems %v", row.problems)
				}
				if len(found) > 0 {
					first := found[0]
					if !strings.Contains(err.Error(), first.Name) ||
						(err.Error() != first.err.Error() && err.Error() != first.Name+": "+first.err.Error()) {
						t.Errorf("boot error = %v, want config check's first problem %s (%s): %v", err, first.Name, first.Class, first.err)
					}
				}
				messages := []string{err.Error()}
				for _, problem := range found {
					messages = append(messages, problem.err.Error())
				}
				for _, text := range append(row.unnamed, pem, encoded) {
					for _, part := range append([]string{text}, strings.Split(text, "\n")...) {
						for _, message := range messages {
							if len(part) > 8 && strings.Contains(message, part) {
								t.Errorf("refusal = %v, which quotes %q", message, part)
							}
						}
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveBootConfig: %v", err)
			}
			if _, set := row.values["DISPATCH_CANCEL_APP_CLIENT_ID"]; set {
				issuer, appID := cancelBootAppSigns(t, boot, &key.PublicKey)
				if issuer != "Iv1.cancel" || appID != 4242 {
					t.Fatalf("the cancel App signs as %q with App ID %d, want Iv1.cancel and 4242", issuer, appID)
				}
			}
			client, err := boot.mergeGroupCancelClient(nil, nil)
			if err != nil || (client != nil) != row.client {
				t.Fatalf("mergeGroupCancelClient: %v, %v; want a client built: %t", client, err, row.client)
			}
		})
	}
}

func TestCancelCredentialsRespectDevSignInFence(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	withKey := cancelEnvironment(pem, map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": "acme/widgets/ci.yaml"})
	keyAlone := cancelEnvironment(pem, nil)
	with := func(values map[string]string, overrides map[string]string) map[string]string {
		merged := maps.Clone(values)
		maps.Copy(merged, overrides)
		return merged
	}
	for base, shown := range map[string]string{
		"":                               "",
		"https://api.github.com":         "https://api.github.com",
		"http://10.0.0.5:9022":           "http://10.0.0.5:9022",
		"https://ghe.example.com/api/v3": "https://ghe.example.com/api/v3",
	} {
		for name, values := range map[string]map[string]string{"with the list": withKey, "with no list": keyAlone} {
			_, err := resolveBootConfig(devSignInEnvironment(with(values, map[string]string{"DISPATCH_GITHUB_API_BASE": base})))
			if err == nil || !strings.Contains(err.Error(), "DISPATCH_GITHUB_API_BASE="+strconv.Quote(shown)) || !strings.Contains(err.Error(), "DISPATCH_CANCEL_APP_PEM_B64") {
				t.Errorf("%s, DISPATCH_GITHUB_API_BASE=%q: err = %v, want a refusal naming DISPATCH_GITHUB_API_BASE=%q and DISPATCH_CANCEL_APP_PEM_B64", name, base, err, shown)
			}
			if err != nil && strings.Contains(err.Error(), strings.Split(pem, "\n")[1]) {
				t.Errorf("the refusal quotes the cancel App's key: %v", err)
			}
		}
	}
	for _, base := range []string{"http://127.0.0.1:9022", "http://localhost:9022", "http://[::1]:9022"} {
		boot := devSignInBoot(t, with(withKey, map[string]string{"DISPATCH_GITHUB_API_BASE": base}))
		for _, app := range []*auth.AppConfig{nil, {ClientID: "Iv1.app", PEM: "app private key"}} {
			if err := devSignInLoadedFence(boot, devSignInOrigin, app, appCredentialSource{}); err != nil {
				t.Errorf("DISPATCH_GITHUB_API_BASE=%s, a primary App %+v: %v, want a loopback host accepted", base, app, err)
			}
		}
	}
	if err := devSignInLoadedFence(devSignInBoot(t, with(withKey, map[string]string{"DISPATCH_DEV_SIGNIN": ""})), devSignInOrigin, nil, appCredentialSource{}); err != nil {
		t.Errorf("a cancel key reaching GitHub without the flag: %v, want accepted", err)
	}
	if err := devSignInLoadedFence(devSignInBoot(t, map[string]string{"DISPATCH_GITHUB_API_BASE": "https://api.github.com"}), devSignInOrigin, nil, appCredentialSource{}); err != nil {
		t.Errorf("no cancel App with the flag: %v, want accepted", err)
	}
}
