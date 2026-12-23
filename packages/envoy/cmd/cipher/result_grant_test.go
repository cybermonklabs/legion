// result_grant_test.go drives `agent-secrets result-grant -- COMMAND` as a GitHub job runs it: the
// built binary, a stand-in for the runner's OIDC token endpoint, and a stand-in broker whose token
// endpoint answers the run's trade. The child is `env`, which prints the environment the command
// was given.
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dpopproof/dpopprooftest"
)

// The grant the stand-in broker answers: its placeholder, its id and the one host its entry binds.
const (
	resultPlaceholder = "agent-secrets-placeholder-result-QqRrSsTtUuVvWwXxYyZz0123456789ab"
	resultGrantID     = "result:00000000-0000-4000-8000-000000000001"
	resultHost        = "dispatch.example.test"
)

// runnerRequestToken is the bearer the stand-in runner hands the job in ACTIONS_ID_TOKEN_REQUEST_TOKEN
// and wants back on its token request: a value of this test's own, built rather than written out so
// that no line reads as a credential.
var runnerRequestToken = strings.Repeat("r", 24)

// resultBroker is the stand-in broker: what each trade sent, and the answer it gives.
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

// placeholderGrant is the token endpoint's answer to a result entry's run (C8) with
// resultPlaceholder (placeholderGrantOf), its entry binding hosts, or resultHost alone when none
// is given.
func placeholderGrant(t *testing.T, hosts ...string) map[string]any {
	t.Helper()
	return placeholderGrantOf(t, resultPlaceholder, hosts...)
}

// placeholderGrantOf is the token endpoint's answer to a result entry's run (C8) that hands it
// held, in each member the client holds to it, with an airlock authority whose certificate the
// command's trust bundle can hold, its entry binding hosts, or resultHost alone when none is given.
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

// runnerTokenEndpoint is the stand-in for the runner's OIDC token endpoint, which answers the
// bearer it gave the job with a run token. The scheme is read in any letter case, as HTTP reads
// it: GitHub's own example spells it `bearer`, as the client sends it.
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

// runResultGrant runs the built `agent-secrets result-grant -- env` against broker as a GitHub
// job, with extra on top, and answers its stdout, its stderr and its exit status.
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

// resultGrantEnviron is the environment `agent-secrets result-grant` runs with as a GitHub job
// runs it, at the broker brokerURL names: a machine identity of the job's workflow, whose runner's
// token endpoint is a stand-in of the test's own (runnerTokenEndpoint), and DISPATCH_URL at
// resultHost.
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

// resultGrantJobs runs result-grant in a GitHub job (GITHUB_ACTIONS=true) and outside one.
var resultGrantJobs = []struct {
	name string
	env  []string
}{{"github-job", []string{"GITHUB_ACTIONS=true"}}, {"no-job", nil}}

// childVar is the value the child's environment, as `env` printed it, gives name, and whether
// it gives one.
func childVar(stdout, name string) (string, bool) {
	for _, line := range strings.Split(stdout, "\n") {
		if value, ok := strings.CutPrefix(line, name+"="); ok {
			return value, true
		}
	}
	return "", false
}

// TestResultGrantRunsTheCommandWithThePlaceholderAndTheProxy: the run's token is traded at the
// broker's token endpoint for the proxy placeholder, with a DPoP proof the endpoint takes; the
// command runs with the placeholder in DISPATCH_RESULTS_TOKEN, the proxy in HTTPS_PROXY with the
// placeholder as its password, and the trust bundle, and with no machine identity of its own to
// trade.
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

// capturedResultsHost is the host the results name of result-grant-answer.json binds: the broker
// of cmd/cipherd's results tests binds Dispatch there.
const capturedResultsHost = "dispatch.ci-results.test"

// TestResultGrantGivesGitTheRunsProxy: result-grant's command is a child of an airlock release as
// the exec form's is, so git under it takes the run's proxy for the host the results name binds
// (gitProxyPairs): at index 0 the proxy pair, whose value is the command's HTTPS_PROXY, and at 1
// its auth-method pair, a GIT_CONFIG_COUNT of 2, and no credential pair, since the results name
// binds no GitHub host. The stand-in token endpoint answers what a real broker answered the trade
// (result-grant-answer.json, its placeholder one of the test's own, readCapture), and DISPATCH_URL
// names the host it binds.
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

// TestResultGrantsCommandGetsNoOIDCRequest: result-grant asks GitHub for the run's token with the
// job's OIDC token request (the stand-in runner answers the request bearer alone, and the broker
// got the token it answered), and its command gets neither variable of that request, with which
// it could ask GitHub for the run's token and trade it again.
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

// TestTheExecFormsChildKeepsTheOIDCRequest: only result-grant drops GitHub's OIDC token request.
// The exec form's child, a command of the job's own that may ask GitHub for a token, keeps both
// variables as the job set them.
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

// TestResultGrantRefusesADispatchURLOutsideTheGrant: a DISPATCH_URL whose host the grant does not
// bind, or that is not https on port 443, would send the command's writes around the proxy with the
// placeholder in them (the child's HTTPS_PROXY covers https alone, and the proxy reads a bound host
// on 443 alone), so nothing runs. A host is bound as the proxy binds one: exactly, or one label or
// more under a `*.` entry, so `evilexample.test` is not under `*.example.test`, and
// `dispatch.example.test` is, which runs.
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

// TestResultGrantsUnboundHostRefusalQuotesNoHostOfTheBroker: the refusal of a DISPATCH_URL whose
// host the grant does not bind prints before the mask, on stderr, which the step that runs
// result-grant sends to the job's log, so it names DISPATCH_URL's host and none of the hosts the
// broker's answer binds. Here one of those holds a line break and a workflow command, which would
// write a workflow command of the answer's own into the log, and one holds the placeholder, which
// the log would show unmasked. In a GitHub job and outside one, result-grant exits 1 with nothing
// on stdout, and stderr names DISPATCH_URL's host and holds no line that starts "::", no line of a
// host the broker bound and no placeholder.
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
// TestResultGrantRefusesAPlaceholderOutsideTheBrokersForm: the client refuses a placeholder that
// is not of the form the broker mints a result grant's in (cipherclient.ErrPlaceholderForm, whose
// own test breaks each clause of the form), and result-grant prints that refusal in a GitHub job
// and outside one: it exits 1 with nothing on stdout - no mask, and no environment printed by a
// command it ran - and stderr is exactly the one fixed refusal line, so a refusal that quotes any
// part of the answered placeholder, of any length, fails. R7 is the attack the check stops: a line
// break and a workflow command after a well-formed placeholder, which the mask's line would write
// into the job's log. R8 and R9 are well-formed placeholders of another kind than the result
// grant's. TestResultGrantMasksCredentialsBeforeTheChildRuns is the control: resultPlaceholder is
// of the form, and runs.
func TestResultGrantRefusesAPlaceholderOutsideTheBrokersForm(t *testing.T) {
	t.Parallel()
	refusal := fmt.Sprintf(placeholderFormRefusal, cipherclient.ErrPlaceholderForm)
	tail := resultPlaceholder[len(placeholder.MintedPrefix(oauthwire.AirlockResultsWord)):]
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
				if stderr != refusal {
					t.Errorf("%s, %q: result-grant's stderr = %q; want exactly %q, which quotes no part of the placeholder", c.name, c.held, stderr, refusal)
				}
			})
		}
	}
}

// TestResultGrantNamesABadExpiresInBeforeThePlaceholdersForm: an answer with both a placeholder
// outside the result grant's form and expires_in 0 is refused for its expires_in, not for the
// form: exit 1, nothing on stdout, and stderr exactly the line of expires_in 0 beside a placeholder
// of the form, from another broker whose address alone differs. A client that checks the form
// first prints the form's refusal here.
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

// TestABrokerRefusalRunsNothing: an answer of the broker's that result-grant refuses runs nothing,
// and result-grant exits 1 with nothing on stdout. Its refusal prints on stderr before any mask, so
// it names what it refuses and quotes no text the broker chose: of a refusal's error it prints a
// registered OAuth code alone. Each row's answer holds resultPlaceholder in the member its refusal
// reads: a refusal's error that is no registered code, the error_description beside a registered
// one, which also quotes the run's token as a broker's error may, an issued_token_type, an
// expires_in that is no number, which the decoder's error quotes, and the error of a 503 and of a
// 302. stderr names what the row refuses, and holds neither resultPlaceholder nor the run's token.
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
