package main

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// judgeSettings is a made-up Azure chat deployment and keyless sign-in, the judge's in either form
// and the servers' in the Azure form.
var judgeSettings = map[string]string{
	"DISPATCH_AZURE_CHAT_ENDPOINT":        "https://judge.example/openai/v1",
	"DISPATCH_AZURE_CHAT_DEPLOYMENT":      "judge-deployment",
	"DISPATCH_AZURE_CHAT_API_VERSION":     "2025-01-01-preview",
	"DISPATCH_AZURE_CHAT_SCOPE":           "https://judge.example/.default",
	"DISPATCH_AZURE_TENANT_ID":            "made-up-tenant",
	"DISPATCH_AZURE_CLIENT_ID":            "made-up-client",
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "/run/azure-token",
}

// judgeChat is judgeSettings as the eval reads them.
var judgeChat = chatSettings{
	Endpoint: "https://judge.example/openai/v1", Deployment: "judge-deployment", APIVersion: "2025-01-01-preview",
	Scope: "https://judge.example/.default", TenantID: "made-up-tenant", ClientID: "made-up-client", TokenFile: "/run/azure-token",
}

// endpointFormSettings is a made-up endpoint form, on a model gateway's Service in the cluster.
var endpointFormSettings = map[string]string{
	"DISPATCH_ANSWERER":        "endpoint",
	"DISPATCH_CHAT_ENDPOINT":   "http://chat.models.svc.cluster.local/v1",
	"DISPATCH_CHAT_MODEL":      "claude-opus-5-5",
	"DISPATCH_CHAT_TOKEN_FILE": "/run/chat-token",
}

// settingsOf is the settings of each of parts, a later part's value of a name in place of an
// earlier one's; "" stands for a setting that is unset.
func settingsOf(parts ...map[string]string) map[string]string {
	settings := map[string]string{}
	for _, part := range parts {
		maps.Copy(settings, part)
	}
	return settings
}

// setDispatchEnvironment leaves the test's environment with no DISPATCH_ setting but those of
// settings. It sets the environment, so a test that calls it does not run in parallel.
func setDispatchEnvironment(t *testing.T, settings map[string]string) {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "DISPATCH_") {
			t.Setenv(name, "")
		}
	}
	for name, value := range settings {
		t.Setenv(name, value)
	}
}

// TestRunReadsTheChatModelInEitherForm: with DISPATCH_ANSWERER=endpoint run reads the endpoint
// form whole, an http endpoint on a cluster-local host or an https one on any host, as the servers'
// chat model and the proxy's upstream, beside the judge's Azure deployment and sign-in, whose
// deployment --judge-deployment may name in place of DISPATCH_AZURE_CHAT_DEPLOYMENT. With
// DISPATCH_ANSWERER unset or azure it reads the Azure deployment alone, the servers' and the
// judge's, whose endpoint is the proxy's upstream.
func TestRunReadsTheChatModelInEitherForm(t *testing.T) {
	endpoint := &endpointSettings{URL: "http://chat.models.svc.cluster.local/v1", Model: "claude-opus-5-5", TokenFile: "/run/chat-token"}
	judgeWithoutDeployment := judgeChat
	judgeWithoutDeployment.Deployment = ""
	for _, row := range []struct {
		name            string
		settings        map[string]string
		judgeDeployment string
		want            runChat
		upstream        string
	}{
		{"the endpoint form on a cluster-local http endpoint", settingsOf(judgeSettings, endpointFormSettings), "",
			runChat{Azure: judgeChat, Endpoint: endpoint}, "http://chat.models.svc.cluster.local/v1"},
		{"the endpoint form on an https endpoint", settingsOf(judgeSettings, endpointFormSettings, map[string]string{"DISPATCH_CHAT_ENDPOINT": "https://gateway.example/v1"}), "",
			runChat{Azure: judgeChat, Endpoint: &endpointSettings{URL: "https://gateway.example/v1", Model: "claude-opus-5-5", TokenFile: "/run/chat-token"}}, "https://gateway.example/v1"},
		{"the endpoint form with --judge-deployment and no DISPATCH_AZURE_CHAT_DEPLOYMENT", settingsOf(judgeSettings, endpointFormSettings, map[string]string{"DISPATCH_AZURE_CHAT_DEPLOYMENT": ""}), "flag-judge",
			runChat{Azure: judgeWithoutDeployment, Endpoint: endpoint}, "http://chat.models.svc.cluster.local/v1"},
		{"the Azure form with DISPATCH_ANSWERER unset", judgeSettings, "",
			runChat{Azure: judgeChat}, "https://judge.example/openai/v1"},
		{"the Azure form with DISPATCH_ANSWERER=azure", settingsOf(judgeSettings, map[string]string{"DISPATCH_ANSWERER": "azure"}), "",
			runChat{Azure: judgeChat}, "https://judge.example/openai/v1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			setDispatchEnvironment(t, row.settings)
			chat, upstream, err := runChatFromEnvironment(row.judgeDeployment)
			if err != nil {
				t.Fatalf("run refused the settings: %v", err)
			}
			if !reflect.DeepEqual(chat, row.want) {
				t.Errorf("run read %+v (endpoint form %+v), want %+v (endpoint form %+v)", chat, chat.Endpoint, row.want, row.want.Endpoint)
			}
			if upstream.String() != row.upstream {
				t.Errorf("the proxy's upstream is %s, want %s", upstream, row.upstream)
			}
		})
	}
}

// TestRunRefusesAChatModelItCannotRunOn: run refuses, naming the settings, each endpoint form
// setting that is missing, the judge's Azure settings missing beside the endpoint form, an http
// endpoint on a host that is not cluster-local, a DISPATCH_CHAT_* setting beside the Azure form,
// and a DISPATCH_ANSWERER that names neither form.
func TestRunRefusesAChatModelItCannotRunOn(t *testing.T) {
	endpointForm := settingsOf(judgeSettings, endpointFormSettings)
	without := func(name string) map[string]string {
		return settingsOf(endpointForm, map[string]string{name: ""})
	}
	type refusal struct {
		name            string
		settings        map[string]string
		judgeDeployment string
		want            string
	}
	rows := []refusal{
		{"the endpoint form and both forms' settings missing", map[string]string{"DISPATCH_ANSWERER": "endpoint"}, "",
			"the chat model's settings are missing: DISPATCH_AZURE_CHAT_DEPLOYMENT, DISPATCH_AZURE_CHAT_ENDPOINT, DISPATCH_AZURE_CLIENT_ID, DISPATCH_AZURE_FEDERATED_TOKEN_FILE, DISPATCH_AZURE_TENANT_ID, DISPATCH_CHAT_ENDPOINT, DISPATCH_CHAT_MODEL, DISPATCH_CHAT_TOKEN_FILE ("},
		{"the endpoint form with an http endpoint on another host", settingsOf(endpointForm, map[string]string{"DISPATCH_CHAT_ENDPOINT": "http://gateway.example/v1"}), "",
			`DISPATCH_CHAT_ENDPOINT="http://gateway.example/v1" is neither an https URL nor an http URL on a cluster-local host`},
		{"the endpoint form with the judge's endpoint on http", settingsOf(endpointForm, map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": "http://judge.example/openai/v1"}), "",
			`DISPATCH_AZURE_CHAT_ENDPOINT="http://judge.example/openai/v1" is no https URL`},
		{"the endpoint form's settings beside DISPATCH_ANSWERER unset", settingsOf(judgeSettings, endpointFormSettings, map[string]string{"DISPATCH_ANSWERER": ""}), "",
			"DISPATCH_CHAT_ENDPOINT, DISPATCH_CHAT_MODEL, DISPATCH_CHAT_TOKEN_FILE set, but DISPATCH_ANSWERER is unset: the servers run on the endpoint form, DISPATCH_CHAT_*, only with DISPATCH_ANSWERER=endpoint"},
		{"an endpoint form setting beside DISPATCH_ANSWERER=azure", settingsOf(judgeSettings, map[string]string{"DISPATCH_ANSWERER": "azure", "DISPATCH_CHAT_TOKENS_PER_MINUTE": "100000"}), "",
			"DISPATCH_CHAT_TOKENS_PER_MINUTE set, but DISPATCH_ANSWERER is azure"},
		{"a DISPATCH_ANSWERER of neither form", settingsOf(endpointForm, map[string]string{"DISPATCH_ANSWERER": "bedrock"}), "",
			`DISPATCH_ANSWERER="bedrock" (expected azure or endpoint)`},
	}
	for _, name := range []string{"DISPATCH_CHAT_ENDPOINT", "DISPATCH_CHAT_MODEL", "DISPATCH_CHAT_TOKEN_FILE"} {
		rows = append(rows, refusal{"the endpoint form without " + name, without(name), "", "the chat model's settings are missing: " + name + " ("})
	}
	for _, name := range []string{"DISPATCH_AZURE_CHAT_ENDPOINT", "DISPATCH_AZURE_TENANT_ID", "DISPATCH_AZURE_CLIENT_ID", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE"} {
		rows = append(rows, refusal{"the endpoint form without the judge's " + name, without(name), "flag-judge", "the chat model's settings are missing: " + name + " ("})
	}
	rows = append(rows, refusal{"the endpoint form with no judge's deployment", without("DISPATCH_AZURE_CHAT_DEPLOYMENT"), "",
		"the chat model's settings are missing: DISPATCH_AZURE_CHAT_DEPLOYMENT ("})
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			setDispatchEnvironment(t, row.settings)
			chat, upstream, err := runChatFromEnvironment(row.judgeDeployment)
			if err == nil {
				t.Fatalf("run took the settings as %+v, upstream %v; want it refused with %q", chat, upstream, row.want)
			}
			if !strings.Contains(err.Error(), row.want) {
				t.Errorf("run refused with %q, want %q", err, row.want)
			}
		})
	}
}

// TestTheEndpointFormsServerCallsTheProxyWithItsOwnBearer: a server of the endpoint form is given
// DISPATCH_ANSWERER=endpoint, the proxy's https endpoint as DISPATCH_CHAT_ENDPOINT, the chat
// model, its token file and its share of the token limit, and no DISPATCH_AZURE_ setting, which
// the server refuses beside the endpoint form; and the proxy sends the server's call on to the
// endpoint form's http endpoint under the upstream's path, its bearer header as it came. A server
// of the Azure form is given the Azure settings and no DISPATCH_CHAT_ one. The test sets
// SSL_CERT_FILE, so it does not run in parallel.
func TestTheEndpointFormsServerCallsTheProxyWithItsOwnBearer(t *testing.T) {
	type call struct{ path, authorization string }
	calls := make(chan call, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- call{r.URL.Path, r.Header.Get("Authorization")}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop","index":0}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
	}))
	t.Cleanup(upstream.Close)
	authorities := filepath.Join(t.TempDir(), "system.pem")
	if err := os.WriteFile(authorities, []byte("# no system authority is needed: the upstream is plain http\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", authorities)
	target, err := url.Parse(upstream.URL + "/v1")
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := startChatProxy(target, newLimiter(1<<30), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proxy.close)

	chat := runChat{Azure: judgeChat, Endpoint: &endpointSettings{URL: target.String(), Model: "claude-opus-5-5", TokenFile: "/run/chat-token"}}
	env := chat.serverEnvironment(proxy.endpoint(), 125000)
	want := []string{
		"DISPATCH_ANSWERER=endpoint",
		"DISPATCH_CHAT_ENDPOINT=" + proxy.endpoint(),
		"DISPATCH_CHAT_MODEL=claude-opus-5-5",
		"DISPATCH_CHAT_TOKEN_FILE=/run/chat-token",
		"DISPATCH_CHAT_TOKENS_PER_MINUTE=125000",
	}
	if !slices.Equal(env, want) {
		t.Errorf("the endpoint form's server is given %v, want %v", env, want)
	}
	if !strings.HasPrefix(proxy.endpoint(), "https://127.0.0.1:") || !strings.HasSuffix(proxy.endpoint(), "/v1") {
		t.Errorf("the proxy's endpoint is %s, want https on loopback with the upstream's path /v1", proxy.endpoint())
	}
	for _, setting := range env {
		if strings.HasPrefix(setting, "DISPATCH_AZURE_") {
			t.Errorf("the endpoint form's server is given %s, a setting of the Azure form", setting)
		}
	}
	azureEnv := runChat{Azure: judgeChat}.serverEnvironment(proxy.endpoint(), 125000)
	for _, setting := range []string{"DISPATCH_ANSWERER=azure", "DISPATCH_AZURE_CHAT_ENDPOINT=" + proxy.endpoint(), "DISPATCH_AZURE_CHAT_DEPLOYMENT=judge-deployment", "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE=125000"} {
		if !slices.Contains(azureEnv, setting) {
			t.Errorf("the Azure form's server is given %v, want %s among them", azureEnv, setting)
		}
	}
	for _, setting := range azureEnv {
		if strings.HasPrefix(setting, "DISPATCH_CHAT_") {
			t.Errorf("the Azure form's server is given %s, a setting of the endpoint form", setting)
		}
	}

	bundle, err := os.ReadFile(proxy.bundle)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(bundle)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	request, err := http.NewRequest(http.MethodPost, proxy.endpoint()+"/chat/completions", strings.NewReader(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"answer me"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	bearer := "Bearer " + strings.Repeat("b", 16)
	request.Header.Set("Authorization", bearer)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the proxy answered %d, want the upstream's 200", response.StatusCode)
	}
	got := <-calls
	if got.path != "/v1/chat/completions" || got.authorization != bearer {
		t.Errorf("the upstream was called at %s with Authorization %q, want /v1/chat/completions with the server's own bearer", got.path, got.authorization)
	}
}

// TestTheReportNamesTheServersChatModelAndTheJudgeApart: the report's header names the chat model
// the servers ran on, the endpoint form's model or the Azure deployment, and apart from it the
// judge's deployment, on the Azure sign-in.
func TestTheReportNamesTheServersChatModelAndTheJudgeApart(t *testing.T) {
	for _, row := range []struct {
		name string
		chat runChat
		want string
	}{
		{"the endpoint form", runChat{Azure: chatSettings{Deployment: "chat-deployment"}, Endpoint: &endpointSettings{Model: "claude-opus-5-5"}},
			"Chat model: the model claude-opus-5-5 of the endpoint form (DISPATCH_ANSWERER=endpoint), through a limiter of 500000 tokens a minute; each of the 1 servers that run at once paces its own calls to 500000 of them. Judge: the deployment judge-deployment, on the Azure sign-in.\n"},
		{"the Azure form", runChat{Azure: chatSettings{Deployment: "chat-deployment"}},
			"Chat model: the deployment chat-deployment, through a limiter of 500000 tokens a minute; each of the 1 servers that run at once paces its own calls to 500000 of them. Judge: the deployment judge-deployment, on the same Azure sign-in.\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var report strings.Builder
			writeReport(&report, reportInput{options: runOptions{tries: 1, parallel: 1, judgeDeployment: "judge-deployment"}, chat: row.chat})
			if !strings.Contains(report.String(), row.want) {
				t.Errorf("the report's header holds no %q:\n%s", row.want, report.String())
			}
		})
	}
}
