package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/placeholder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dpopproof/dpopprooftest"
)

const (
	resultPlaceholder = "agent-secrets-placeholder-result-QqRrSsTtUuVvWwXxYyZz0123456789ab"
	resultGrantID     = "result:00000000-0000-4000-8000-000000000001"
	resultHost        = "dispatch.example.test"
)

var runnerRequestToken = strings.Repeat("r", 24)

type resultBroker struct {
	*httptest.Server
	mu     sync.Mutex
	forms  []url.Values
	proofs []string
}

func startResultBroker(t *testing.T, status int, answer map[string]any) *resultBroker {
	t.Helper()
	b := &resultBroker{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/oauth/token" || r.ParseForm() != nil {
			http.Error(w, "the stand-in broker answers its token endpoint alone", http.StatusNotFound)
			return
		}
		if got := r.UserAgent(); got != brokerUserAgent {
			t.Errorf("result-grant exchange User-Agent = %q, want %q", got, brokerUserAgent)
		}
		b.mu.Lock()
		b.forms = append(b.forms, r.PostForm)
		b.proofs = append(b.proofs, r.Header.Get("DPoP"))
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(b.Close)
	return b
}

func placeholderGrant(t *testing.T, hosts ...string) map[string]any {
	t.Helper()
	return placeholderGrantOf(t, resultPlaceholder, hosts...)
}

func placeholderGrantOf(t *testing.T, held string, hosts ...string) map[string]any {
	t.Helper()
	if len(hosts) == 0 {
		hosts = []string{resultHost}
	}
	authority, err := proxyrulestest.NewAuthority("result-grant test")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"access_token": held, "issued_token_type": oauthwire.TokenTypeProxyPlaceholder, "token_type": "N_A", "expires_in": 900,
		oauthwire.ExtraGrantID: resultGrantID,
		oauthwire.ExtraProxy: oauthwire.AirlockRelease{
			ProxyURL: "http://127.0.0.1:13381", CACertificate: string(authority.CertificatePEM()), ProxyPassword: held,
			Names: map[string]oauthwire.AirlockName{oauthwire.AirlockResultsName: {Value: held, Slots: map[string]string{"value": held}, Hosts: hosts}},
		},
	}
}

func placeholderGrantWithProxyPassword(t *testing.T, password string) map[string]any {
	t.Helper()
	answer := placeholderGrant(t)
	release := answer[oauthwire.ExtraProxy].(oauthwire.AirlockRelease)
	release.ProxyPassword = password
	answer[oauthwire.ExtraProxy] = release
	return answer
}

func runnerTokenEndpoint(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token != runnerRequestToken {
			http.Error(w, "no bearer", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"value": "the-runs-oidc-token"})
	}))
	t.Cleanup(server.Close)
	return server
}

func runResultGrant(t *testing.T, broker *resultBroker, extra ...string) (string, string, int) {
	t.Helper()
	command := exec.Command(buildAgentSecrets(t), "result-grant", "--", "env")
	command.Env = append(resultGrantEnviron(t, broker.URL), extra...)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return stdout.String(), stderr.String(), 0
	case errors.As(err, &exit):
		return stdout.String(), stderr.String(), exit.ExitCode()
	default:
		t.Fatalf("run agent-secrets result-grant: %v", err)
		return "", "", 0
	}
}

func resultGrantEnviron(t *testing.T, brokerURL string) []string {
	t.Helper()
	runner := runnerTokenEndpoint(t)
	return []string{
		"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "XDG_RUNTIME_DIR=" + t.TempDir(),
		"AGENT_SECRETS_URL=" + brokerURL, "AGENT_SECRETS_MACHINE_IDENTITY=github-actions",
		"AGENT_SECRETS_MACHINE_AUDIENCE=example-broker", "ACTIONS_ID_TOKEN_REQUEST_URL=" + runner.URL,
		cipherclient.ActionsIDTokenRequestTokenVar + "=" + runnerRequestToken, "DISPATCH_URL=https://" + resultHost,
	}
}

var resultGrantJobs = []struct {
	name string
	env  []string
}{{"github-job", []string{"GITHUB_ACTIONS=true"}}, {"no-job", nil}}

func childVar(stdout, name string) (string, bool) {
	for _, line := range strings.Split(stdout, "\n") {
		if value, ok := strings.CutPrefix(line, name+"="); ok {
			return value, true
		}
	}
	return "", false
}

func TestResultGrantRunsTheCommandWithThePlaceholderAndTheProxy(t *testing.T) {
	t.Parallel()
	broker := startResultBroker(t, http.StatusOK, placeholderGrant(t))
	stdout, stderr, exit := runResultGrant(t, broker)
	if exit != 0 {
		t.Fatalf("result-grant exited %d: %s", exit, stderr)
	}
	broker.mu.Lock()
	forms, proofs := broker.forms, broker.proofs
	broker.mu.Unlock()
	if len(forms) != 1 || forms[0].Get("requested_token_type") != oauthwire.TokenTypeProxyPlaceholder ||
		forms[0].Get("subject_token") != "the-runs-oidc-token" || forms[0].Get("subject_token_type") != oauthwire.SubjectTokenTypeGitHub {
		t.Fatalf("the broker's token endpoint got %v; want one trade of the run's token for the placeholder type", forms)
	}
	if why, _ := dpopprooftest.TradeRefusal(proofs[0], broker.URL+cipherclient.TokenPath); why != "" {
		t.Fatalf("the trade's DPoP proof %q is not one the token endpoint takes: %s", proofs[0], why)
	}
	if got, _ := childVar(stdout, oauthwire.AirlockResultsName); got != resultPlaceholder {
		t.Errorf("the child's %s = %q, want the placeholder", oauthwire.AirlockResultsName, got)
	}
	proxy, _ := childVar(stdout, "HTTPS_PROXY")
	parsed, err := url.Parse(proxy)
	if err != nil || parsed.Host != "127.0.0.1:13381" {
		t.Fatalf("the child's HTTPS_PROXY = %q, want the airlock proxy", proxy)
	}
	if password, _ := parsed.User.Password(); password != resultPlaceholder {
		t.Errorf("the child's HTTPS_PROXY password is not the placeholder")
	}
	if bundle, ok := childVar(stdout, "SSL_CERT_FILE"); !ok || bundle == "" {
		t.Errorf("the child has no trust bundle in SSL_CERT_FILE")
	}
	if _, ok := childVar(stdout, "AGENT_SECRETS_MACHINE_IDENTITY"); ok {
		t.Errorf("the child holds AGENT_SECRETS_MACHINE_IDENTITY, so it could trade the run's identity itself")
	}
}

const capturedResultsHost = "dispatch.ci-results.test"

func TestResultGrantGivesGitTheRunsProxy(t *testing.T) {
	var answer map[string]any
	if err := json.Unmarshal(readCapture(t, "result-grant-answer.json"), &answer); err != nil {
		t.Fatalf("decode result-grant-answer.json: %v", err)
	}
	broker := startResultBroker(t, http.StatusOK, answer)
	stdout, stderr, exit := runResultGrant(t, broker, "DISPATCH_URL=https://"+capturedResultsHost)
	if exit != 0 {
		t.Fatalf("result-grant exited %d: %s", exit, stderr)
	}
	if got, _ := childVar(stdout, oauthwire.AirlockResultsName); got != captureResultPlaceholder {
		t.Fatalf("the child's %s = %q, want the captured answer's placeholder", oauthwire.AirlockResultsName, got)
	}
	proxy, _ := childVar(stdout, "HTTPS_PROXY")
	if proxy == "" {
		t.Fatal("the child has no HTTPS_PROXY")
	}
	requireGitPairs(t, envEntries(stdout), proxyPairs(capturedResultsHost, proxy)...)
}

func TestResultGrantsCommandGetsNoOIDCRequest(t *testing.T) {
	t.Parallel()
	broker := startResultBroker(t, http.StatusOK, placeholderGrant(t))
	stdout, stderr, exit := runResultGrant(t, broker)
	if exit != 0 {
		t.Fatalf("result-grant exited %d: %s", exit, stderr)
	}
	broker.mu.Lock()
	forms := broker.forms
	broker.mu.Unlock()
	if len(forms) != 1 || forms[0].Get("subject_token") != "the-runs-oidc-token" {
		t.Fatalf("the broker's token endpoint got %v; want one trade of the token the runner answered the request bearer with", forms)
	}
	for _, name := range []string{cipherclient.ActionsIDTokenRequestURLVar, cipherclient.ActionsIDTokenRequestTokenVar} {
		if _, ok := childVar(stdout, name); ok {
			t.Errorf("the child holds %s, so it could ask GitHub for the run's token itself", name)
		}
	}
}

func TestTheExecFormsChildKeepsTheOIDCRequest(t *testing.T) {
	t.Parallel()
	request := []string{
		cipherclient.ActionsIDTokenRequestURLVar + "=https://runner.example.test/idtoken?api-version=2.0",
		cipherclient.ActionsIDTokenRequestTokenVar + "=" + runnerRequestToken,
	}
	got, err := buildChildEnv(request, releasedOf(t, request, map[string]string{"GRANT_ME": "released"}, nil), nil, airlockFiles{})
	if err != nil {
		t.Fatalf("buildChildEnv: %v", err)
	}
	for _, want := range request {
		if !slices.Contains(got, want) {
			t.Errorf("the exec form's child environment %q lacks %q", got, want)
		}
	}
}

func TestResultGrantSendsTheRunsTokenToNoPlainHTTPBrokerOffLoopback(t *testing.T) {
	t.Parallel()
	broker := startResultBroker(t, http.StatusOK, placeholderGrant(t))
	for _, c := range []struct {
		address string
		exit    int
	}{{"http://broker.example.test", exitUsageError}, {"http://broker.example.test\n/", exitUsageError}, {broker.URL, 0}, {" " + broker.URL + "\n", 0}} {
		var reached []string
		network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reached = append(reached, r.Method+" "+r.URL.String())
			http.Error(w, "refused", http.StatusBadGateway)
		}))
		var minted atomic.Int64
		runner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			minted.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]string{"value": "the-runs-oidc-token"})
		}))
		stdout, stderr, exit := runResultGrant(t, broker, "AGENT_SECRETS_URL="+c.address, "HTTP_PROXY="+network.URL, "ACTIONS_ID_TOKEN_REQUEST_URL="+runner.URL)
		network.Close()
		runner.Close()
		if (minted.Load() != 0) != (c.exit == 0) {
			t.Errorf("result-grant with AGENT_SECRETS_URL=%q read the run's token %d times, want it read only for a broker it takes", c.address, minted.Load())
		}
		if exit != c.exit || len(reached) != 0 || (exit != 0 && (stdout != "" || !strings.Contains(stderr, "must be https"))) {
			t.Errorf("result-grant with AGENT_SECRETS_URL=%q = exit %d, stdout %q, stderr %q, and the network received %q; want exit %d and nothing received", c.address, exit, stdout, stderr, reached, c.exit)
		}
	}
}

func TestResultGrantRefusesADispatchURLOutsideTheGrant(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, dispatchURL, host string
		bound                   []string
	}{
		{"another host", "https://dispatch.elsewhere.test", "dispatch.elsewhere.test", nil},
		{"a name that ends in a wildcard entry's domain without its dot", "https://evilexample.test", "evilexample.test", []string{"*.example.test"}},
		{"the bound host over plain http", "http://" + resultHost, resultHost, nil},
		{"the bound host over plain http on 443", "http://" + resultHost + ":443", resultHost, nil},
		{"the bound host on another port", "https://" + resultHost + ":8443", resultHost, nil},
	} {
		broker := startResultBroker(t, http.StatusOK, placeholderGrant(t, c.bound...))
		stdout, stderr, exit := runResultGrant(t, broker, "DISPATCH_URL="+c.dispatchURL)
		if exit == 0 || strings.Contains(stdout, resultPlaceholder) || !strings.Contains(stderr, c.host) || !strings.Contains(stderr, "around") {
			t.Errorf("%s: result-grant with DISPATCH_URL=%s = exit %d, stdout %q, stderr %q; want a refusal naming the host, and nothing run", c.name, c.dispatchURL, exit, stdout, stderr)
		}
	}
	broker := startResultBroker(t, http.StatusOK, placeholderGrant(t, "*.example.test"))
	if stdout, stderr, exit := runResultGrant(t, broker, "DISPATCH_URL=https://"+resultHost); exit != 0 || !strings.Contains(stdout, oauthwire.AirlockResultsName+"=") {
		t.Errorf("result-grant with DISPATCH_URL=https://%s under a grant bound to *.example.test = exit %d (%s); want the command run", resultHost, exit, stderr)
	}
}

func TestResultGrantsUnboundHostRefusalQuotesNoHostOfTheBroker(t *testing.T) {
	t.Parallel()
	const unbound = "dispatch.elsewhere.test"
	bound := []string{"evil.example.test\n::warning::planted", resultPlaceholder + ".example.test", resultHost}
	for _, job := range resultGrantJobs {
		t.Run(job.name, func(t *testing.T) {
			broker := startResultBroker(t, http.StatusOK, placeholderGrant(t, bound...))
			stdout, stderr, exit := runResultGrant(t, broker, append([]string{"DISPATCH_URL=https://" + unbound}, job.env...)...)
			if exit != 1 || stdout != "" || !strings.Contains(stderr, unbound) {
				t.Errorf("result-grant with DISPATCH_URL=https://%s = exit %d, stdout %q, stderr %q; want exit 1, nothing on stdout and a refusal naming %s", unbound, exit, stdout, stderr, unbound)
			}
			for _, line := range strings.Split(stderr, "\n") {
				if strings.HasPrefix(line, "::") {
					t.Errorf("result-grant's stderr holds the line %q, which the job's log reads as a workflow command", line)
				}
			}
			for _, host := range bound {
				for _, line := range strings.Split(host, "\n") {
					if strings.Contains(stderr, line) {
						t.Errorf("result-grant's stderr %q holds %q, of a host the broker bound", stderr, line)
					}
				}
			}
			if strings.Contains(stderr, resultPlaceholder) {
				t.Errorf("result-grant's stderr %q holds the placeholder, which no mask covers yet", stderr)
			}
		})
	}
}

func TestResultGrantMasksCredentialsBeforeTheChildRuns(t *testing.T) {
	t.Parallel()
	const password = "airlock-AaBbCcDdEeFfGgHhIiJjKkLl01234567"
	for _, c := range []struct{ name, proxyPassword, masks string }{
		{"legacy", resultPlaceholder, "::add-mask::" + resultPlaceholder + "\n"},
		{"distinct", password, "::add-mask::" + resultPlaceholder + "\n::add-mask::" + password + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			broker := startResultBroker(t, http.StatusOK, placeholderGrantWithProxyPassword(t, c.proxyPassword))
			stdout, stderr, exit := runResultGrant(t, broker, "GITHUB_ACTIONS=true")
			if exit != 0 {
				t.Fatalf("result-grant exited %d: %s", exit, stderr)
			}
			basic := base64.StdEncoding.EncodeToString([]byte("agent-secrets:" + c.proxyPassword))
			childOutput, ok := strings.CutPrefix(stdout, c.masks+"::add-mask::"+basic+"\n")
			if !ok || strings.Contains(childOutput, "::add-mask::") {
				t.Fatal("result-grant did not emit exactly the expected masks before the child output")
			}
			if got, _ := childVar(childOutput, oauthwire.AirlockResultsName); got != resultPlaceholder {
				t.Error("the child's results token is not the application placeholder")
			}
			proxy, _ := childVar(childOutput, "HTTPS_PROXY")
			parsed, err := url.Parse(proxy)
			if err != nil || parsed.Host != "127.0.0.1:13381" {
				t.Fatal("the child did not get the airlock proxy URL")
			}
			if got, _ := parsed.User.Password(); got != c.proxyPassword {
				t.Error("the child's proxy URL did not use the broker's proxy password")
			}
		})
	}
}

func TestResultGrantRejectsWorkflowCommandInProxyPassword(t *testing.T) {
	t.Parallel()
	answer := placeholderGrantWithProxyPassword(t, "airlock-test\n::warning::planted")
	broker := startResultBroker(t, http.StatusOK, answer)
	stdout, stderr, exit := runResultGrant(t, broker, "GITHUB_ACTIONS=true")
	if exit != 1 || stdout != "" {
		t.Fatalf("result-grant with an invalid proxy password = exit %d, stdout %q; want refusal before any mask or child output", exit, stdout)
	}
	if !strings.Contains(stderr, "invalid proxy_password") || strings.Contains(stderr, "airlock-test") || strings.Contains(stderr, "planted") {
		t.Fatal("result-grant did not diagnose the invalid proxy password without printing it")
	}
}

// If this test fails because it is brittle, delete it.
func TestResultGrantRefusesAPlaceholderOutsideTheBrokersForm(t *testing.T) {
	t.Parallel()
	tail := resultPlaceholder[len(placeholder.MintedPrefix(oauthwire.AirlockResultsWord)):]
	numbers := regexp.MustCompile(`[0-9]+`)
	for _, c := range []struct{ row, name, held string }{
		{"R7", "a line break and a workflow command after it", resultPlaceholder + "\n::warning::planted"},
		{"R8", "a secret release's placeholder", placeholder.Prefix + tail},
		{"R9", "the approve kind's placeholder", placeholder.MintedPrefix("approve") + tail},
	} {
		for _, job := range resultGrantJobs {
			t.Run(c.row+"/"+job.name, func(t *testing.T) {
				broker := startResultBroker(t, http.StatusOK, placeholderGrantOf(t, c.held))
				stdout, stderr, exit := runResultGrant(t, broker, job.env...)
				if exit != 1 || stdout != "" {
					t.Errorf("%s, %q: result-grant = exit %d, stdout %q (%q); want exit 1 and nothing on stdout, no mask and nothing run", c.name, c.held, exit, stdout, stderr)
				}
				// The form's facts are written here, not read from the product's message, so a
				// message that names the wrong prefix or length cannot pass by changing both sides.
				if strings.Count(stderr, "agent-secrets-placeholder-result-") != 1 || strings.Count(stderr, "agent-secrets-placeholder-") != 1 {
					t.Errorf("%s, %q: result-grant's stderr = %q; want the form named by the result grant's prefix agent-secrets-placeholder-result-, once, and by no other prefix", c.name, c.held, stderr)
				}
				if got := numbers.FindAllString(stderr, -1); !slices.Equal(got, []string{"32"}) {
					t.Errorf("%s, %q: result-grant's stderr = %q names the numbers %q; want the form's length, 32, and no other number", c.name, c.held, stderr, got)
				}
				if !strings.HasSuffix(stderr, "; nothing was run\n") || strings.Count(stderr, "\n") != 1 {
					t.Errorf("%s, %q: result-grant's stderr = %q; want one line that ends saying nothing was run", c.name, c.held, stderr)
				}
				if strings.Contains(stderr, tail) || strings.Contains(stderr, "::warning::") {
					t.Errorf("%s, %q: result-grant's stderr = %q quotes the placeholder", c.name, c.held, stderr)
				}
			})
		}
	}
}

func TestRunIdentityCutsTheRunsTokenFromWhatTheCommandPrints(t *testing.T) {
	t.Parallel()
	// A GitHub Actions OIDC token is a JWT: three base64url parts joined by dots. It is built
	// here rather than written out, since a written JWT reads as a leaked secret to the push check.
	part := func(text string) string { return base64.RawURLEncoding.EncodeToString([]byte(text)) }
	token := part(`{"alg":"RS256","typ":"JWT"}`) + "." + part(`{"repository":"cybermonklabs/legion","ref":"refs/heads/main"}`) + "." + part("signed by GitHub Actions")
	runner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"value": token})
	}))
	t.Cleanup(runner.Close)
	subject := &runIdentity{Source: &cipherclient.GitHubActionsIdentity{RequestURL: runner.URL, RequestToken: runnerRequestToken, Audience: "example-broker"}}
	got, kind, err := subject.Token(context.Background())
	if err != nil || got != token || kind != oauthwire.SubjectTokenTypeGitHub {
		t.Fatalf("Token() = %q, %q, %v; want the runner's token as a workflow run's", got, kind, err)
	}
	printed := subject.cut("no result entry lists the run of subject token " + token + " (asked as " + token + ")")
	if strings.Contains(printed, token) || strings.Count(printed, "[redacted]") != 2 {
		t.Fatalf("cut() = %q; want each copy of the run's token as [redacted], and never the token", printed)
	}
}

func TestResultGrantNamesABadExpiresInBeforeThePlaceholdersForm(t *testing.T) {
	t.Parallel()
	zero := func(held string) map[string]any {
		answer := placeholderGrantOf(t, held)
		answer["expires_in"] = 0
		return answer
	}
	for _, job := range resultGrantJobs {
		t.Run(job.name, func(t *testing.T) {
			alone := startResultBroker(t, http.StatusOK, zero(resultPlaceholder))
			_, want, _ := runResultGrant(t, alone, job.env...)
			if !strings.Contains(want, "answered no usable expires_in") {
				t.Fatalf("result-grant beside expires_in 0 alone printed %q; want its expires_in refusal", want)
			}
			both := startResultBroker(t, http.StatusOK, zero(resultPlaceholder+"\n::warning::planted"))
			want = strings.ReplaceAll(want, alone.Listener.Addr().String(), both.Listener.Addr().String())
			stdout, stderr, exit := runResultGrant(t, both, job.env...)
			if exit != 1 || stdout != "" || stderr != want {
				t.Errorf("result-grant beside a placeholder outside the form and expires_in 0 = exit %d, stdout %q, stderr %q; want exit 1, nothing on stdout and exactly %q", exit, stdout, stderr, want)
			}
		})
	}
}

func TestABrokerRefusalRunsNothing(t *testing.T) {
	t.Parallel()
	grantWith := func(member string, value any) map[string]any {
		answer := placeholderGrant(t)
		answer[member] = value
		return answer
	}
	for _, c := range []struct {
		name   string
		names  []string
		status int
		answer map[string]any
	}{
		{"error", []string{"HTTP 400"}, http.StatusBadRequest, map[string]any{"error": resultPlaceholder}},
		{"error_description", []string{"HTTP 400 invalid_request", "error_description"}, http.StatusBadRequest,
			map[string]any{"error": "invalid_request", "error_description": "no result entry lists the run of subject token the-runs-oidc-token, " + resultPlaceholder}},
		{"issued_token_type", []string{"issued_token_type"}, http.StatusOK, grantWith("issued_token_type", resultPlaceholder)},
		{"expires_in", []string{"not JSON"}, http.StatusOK, grantWith("expires_in", resultPlaceholder)},
		{"503", []string{"HTTP 503"}, http.StatusServiceUnavailable, map[string]any{"error": resultPlaceholder}},
		{"302", []string{"HTTP 302"}, http.StatusFound, map[string]any{"error": resultPlaceholder}},
	} {
		t.Run(c.name, func(t *testing.T) {
			broker := startResultBroker(t, c.status, c.answer)
			stdout, stderr, exit := runResultGrant(t, broker, "GITHUB_ACTIONS=true")
			if exit != 1 || stdout != "" {
				t.Errorf("result-grant = exit %d, stdout %q, stderr %q; want exit 1 and nothing on stdout", exit, stdout, stderr)
			}
			for _, name := range c.names {
				if !strings.Contains(stderr, name) {
					t.Errorf("result-grant's stderr %q does not name %s", stderr, name)
				}
			}
			if strings.Contains(stderr, resultPlaceholder) || strings.Contains(stderr, "the-runs-oidc-token") {
				t.Errorf("result-grant's stderr %q quotes the broker's answer, which no mask covers yet", stderr)
			}
		})
	}
}
