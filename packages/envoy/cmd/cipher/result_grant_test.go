// result_grant_test.go drives `agent-secrets result-grant -- COMMAND` as a GitHub job runs it: the
// built binary, a stand-in for the runner's OIDC token endpoint, and a stand-in broker whose token
// endpoint answers the run's trade. The child is `env`, which prints the environment the command
// was given.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dpopproof/dpopprooftest"
	"github.com/sjawhar/envoy/testexec"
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
	return runResultGrantCommand(t, broker, []string{"env"}, extra...)
}

// runResultGrantCommand runs the built `agent-secrets result-grant -- COMMAND` as runResultGrant
// does, with argv as COMMAND.
func runResultGrantCommand(t *testing.T, broker *resultBroker, argv []string, extra ...string) (string, string, int) {
	t.Helper()
	command := exec.Command(buildAgentSecrets(t), append([]string{"result-grant", "--"}, argv...)...)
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
	// The key is made in the command's memory and never leaves it, so the test cannot name it.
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
// (gitProxyPairs): one pair at index 0, whose value is the command's HTTPS_PROXY, a
// GIT_CONFIG_COUNT of 1, and no credential pair, since the results name binds no GitHub host. The
// stand-in token endpoint answers what a real broker answered the trade (result-grant-answer.json,
// its placeholder one of the test's own, readCapture), and DISPATCH_URL names the host it binds.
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
	requireGitPairs(t, envEntries(stdout), proxyPair(capturedResultsHost, proxy))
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

// TestAGitTheCommandRunsGetsNoOIDCRequest: the command's own children inherit the environment
// result-grant gave it. ci-report, the action's command, runs `git` from the job's PATH with its
// own environment, so a git it runs gets no OIDC token request either. The command here is a shell
// that runs `git`, and the git first on PATH prints its environment.
func TestAGitTheCommandRunsGetsNoOIDCRequest(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexec env\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skipf("no /bin/sh: %v", err)
	}
	broker := startResultBroker(t, http.StatusOK, placeholderGrant(t))
	stdout, stderr, exit := runResultGrantCommand(t, broker, []string{"sh", "-c", "git rev-parse HEAD"}, "PATH="+bin+":/usr/bin:/bin")
	if exit != 0 {
		t.Fatalf("result-grant exited %d: %s", exit, stderr)
	}
	if got, _ := childVar(stdout, oauthwire.AirlockResultsName); got != resultPlaceholder {
		t.Fatalf("the git's %s = %q, want the placeholder, so the output is not the git's environment", oauthwire.AirlockResultsName, got)
	}
	for _, name := range []string{cipherclient.ActionsIDTokenRequestURLVar, cipherclient.ActionsIDTokenRequestTokenVar} {
		if _, ok := childVar(stdout, name); ok {
			t.Errorf("the git the command ran holds %s, so it could ask GitHub for the run's token", name)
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

func TestResultGrantMasksThePlaceholderInAGitHubJob(t *testing.T) {
	t.Parallel()
	for _, tokenSetting := range [][]string{nil, {"CI_LOG_STEP_TOKEN_FILE="}} {
		for _, githubActions := range []string{"true", "false"} {
			broker := startResultBroker(t, http.StatusOK, placeholderGrant(t))
			extra := append(slices.Clone(tokenSetting), "GITHUB_ACTIONS="+githubActions,
				"CI_LOG_STEP_WRITER=/missing/ci-log-command", "CI_LOG_STEP_SINK=/missing/sink")
			stdout, stderr, exit := runResultGrantCommand(t, broker, []string{"sh", "-c", "printf 'command ran\\n'"}, extra...)
			want := "command ran\n"
			if githubActions == "true" {
				want = "::add-mask::" + resultPlaceholder + "\n" + want
			}
			if exit != 0 || stdout != want || stderr != "" {
				t.Fatalf("unguarded result-grant with GITHUB_ACTIONS=%s and %v = exit %d, stdout %q, stderr %q; want stdout %q",
					githubActions, tokenSetting, exit, stdout, stderr, want)
			}
		}
	}
}

func resultMaskGuard(t *testing.T) (tokenFile, sink, writer string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "mask writer")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenFile, sink, writer = filepath.Join(dir, "token"), filepath.Join(dir, "sink"), filepath.Join(dir, "ci-log-command")
	for path, content := range map[string]string{
		tokenFile: "0123456789abcdef0123456789abcdef",
		sink:      "",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".github", "scripts", "ci-log-command"))
	if err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(writer, source, 0o700); err != nil {
		t.Fatal(err)
	}
	return tokenFile, sink, writer
}

func TestResultGrantMasksThePlaceholderThroughTheGuardedSink(t *testing.T) {
	t.Parallel()
	for _, githubActions := range []string{"true", "false"} {
		t.Run(githubActions, func(t *testing.T) {
			tokenFile, sink, writer := resultMaskGuard(t)
			pathDir := t.TempDir()
			if err := testexec.WriteFile(filepath.Join(pathDir, "ci-log-command"), []byte("#!/bin/sh\nexit 97\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			want := "\n::0123456789abcdef0123456789abcdef::\n::add-mask::" + resultPlaceholder +
				"\n::stop-commands::0123456789abcdef0123456789abcdef\n"
			broker := startResultBroker(t, http.StatusOK, placeholderGrant(t))
			stdout, stderr, exit := runResultGrantCommand(t, broker,
				[]string{"sh", "-c", "printf '%s' \"$MASK_EXPECTED\" | cmp -s - \"$CI_LOG_STEP_SINK\" && printf 'command ran\\n'"},
				"GITHUB_ACTIONS="+githubActions, "CI_LOG_STEP_TOKEN_FILE="+tokenFile,
				"CI_LOG_STEP_SINK="+sink, "CI_LOG_STEP_WRITER="+writer, "MASK_EXPECTED="+want,
				"PATH="+pathDir+":/usr/bin:/bin")
			if exit != 0 || stdout != "command ran\n" || stderr != "" {
				t.Fatalf("guarded result-grant = exit %d, stdout %q, stderr %q; want only the protected command's output after its mask", exit, stdout, stderr)
			}
			mask, err := os.ReadFile(sink)
			if err != nil {
				t.Fatal(err)
			}
			if string(mask) != want {
				t.Fatalf("the guarded sink holds %q; want the complete mask frame %q", mask, want)
			}
		})
	}
}

func TestResultGrantRefusesAnUnavailableMaskWriter(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"unset", "relative", "missing", "not executable", "directory", "cannot start", "nonzero", "bad token", "bad sink"} {
		t.Run(name, func(t *testing.T) {
			tokenFile, sink, writer := resultMaskGuard(t)
			dir := filepath.Dir(writer)
			switch name {
			case "unset":
				writer = ""
			case "relative":
				cwd, err := os.Getwd()
				if err != nil {
					t.Fatal(err)
				}
				writer, err = filepath.Rel(cwd, writer)
				if err != nil {
					t.Fatal(err)
				}
			case "missing":
				writer = filepath.Join(dir, resultPlaceholder)
			case "not executable":
				if err := os.Chmod(writer, 0o600); err != nil {
					t.Fatal(err)
				}
			case "directory":
				writer = dir
			case "cannot start":
				if err := testexec.WriteFile(writer, []byte("#!/missing/interpreter\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			case "nonzero":
				if err := testexec.WriteFile(writer, []byte("#!/bin/sh\nprintf '%s\\0' \"$@\" > \"$MASK_WRITER_ARGS\"\ntee /dev/stderr\nexit 23\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			case "bad token":
				if err := os.WriteFile(tokenFile, []byte("not a step token"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "bad sink":
				sink = dir
			}
			marker := filepath.Join(dir, "protected-command-started")
			argsFile := filepath.Join(dir, "writer-arguments")
			runtimeDir := t.TempDir()
			broker := startResultBroker(t, http.StatusOK, placeholderGrant(t))
			stdout, stderr, exit := runResultGrantCommand(t, broker,
				[]string{"sh", "-c", "printf started > \"$PROTECTED_COMMAND_MARKER\""},
				"GITHUB_ACTIONS=true", "CI_LOG_STEP_TOKEN_FILE="+tokenFile,
				"CI_LOG_STEP_SINK="+sink, "CI_LOG_STEP_WRITER="+writer,
				"PROTECTED_COMMAND_MARKER="+marker, "MASK_WRITER_ARGS="+argsFile,
				"XDG_RUNTIME_DIR="+runtimeDir)
			if exit != 1 || stdout != "" || !strings.Contains(stderr, "CI_LOG_STEP_WRITER") || strings.Contains(stderr, resultPlaceholder) {
				t.Errorf("result-grant with %s writer = exit %d, stdout %q, stderr %q; want exit 1 without the placeholder", name, exit, stdout, stderr)
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the protected command started, or its marker could not be checked: %v", err)
			}
			if entries, err := os.ReadDir(runtimeDir); err != nil || len(entries) != 0 {
				t.Errorf("the airlock was prepared before the mask succeeded: entries %v, error %v", entries, err)
			}
			if name == "nonzero" {
				args, err := os.ReadFile(argsFile)
				if err != nil {
					t.Fatal(err)
				}
				if string(args) != "add-mask\x00" {
					t.Errorf("the writer's arguments = %q; want only add-mask, with the placeholder on stdin", args)
				}
			}
		})
	}
}

// TestResultGrantRefusesAPlaceholderOutsideTheBrokersForm: the placeholder goes on stdout in the
// mask's workflow command, so one that holds a line break would let the broker's answer write
// workflow commands of its own into the job's log. A placeholder that is not the result grant's
// prefix and exactly placeholder.Length characters of placeholder.Alphabet, as the broker mints
// one, is refused in a GitHub job and outside one: result-grant exits 1 with nothing on stdout -
// no mask, and no environment printed by a command it ran - and stderr is exactly the one fixed
// refusal line, which names the form by its public prefix and placeholder.Length, so a refusal
// that quotes any part of the answered placeholder, of any length, fails. Each row but R7 breaks
// one clause of the form and keeps the others: R1 to R3 the prefix, R4 and R5 the length, R6 the
// alphabet, and R8 and R9 the result grant's kind, with a well-formed placeholder of another
// kind. R7 is the attack the check stops, and breaks the length and the alphabet at once.
// TestResultGrantMasksThePlaceholderInAGitHubJob is the control: resultPlaceholder is of the
// form, and runs.
func TestResultGrantRefusesAPlaceholderOutsideTheBrokersForm(t *testing.T) {
	t.Parallel()
	results := placeholder.MintedPrefix(oauthwire.AirlockResultsWord)
	refusal := fmt.Sprintf("agent-secrets result-grant: the broker answered a placeholder that is not of the form it mints a result grant's in (%s and %d letters and digits); nothing was run\n",
		results, placeholder.Length)
	tail := resultPlaceholder[len(results):]
	changed := []byte(resultPlaceholder)
	changed[len(results)/2]++
	for _, c := range []struct{ row, name, held string }{
		{"R1", "the tail alone", tail},
		{"R2", "a middle byte of the prefix changed", string(changed)},
		{"R3", "a space before", " " + resultPlaceholder},
		{"R4", "one character too few", resultPlaceholder[:len(resultPlaceholder)-1]},
		{"R5", "one character too many", resultPlaceholder + "c"},
		{"R6", "a line break in place of the last character", resultPlaceholder[:len(resultPlaceholder)-1] + "\n"},
		{"R7", "a line break and a workflow command after it", resultPlaceholder + "\n::warning::planted"},
		{"R8", "a secret release's placeholder", placeholder.Prefix + tail},
		// cmd/cipher does not import internal/cipher/oauth, which names the approve kind's word.
		{"R9", "the approve kind's placeholder", placeholder.MintedPrefix("approve") + tail},
	} {
		for _, job := range []struct {
			name string
			env  []string
		}{{"github-job", []string{"GITHUB_ACTIONS=true"}}, {"no-job", nil}} {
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

// TestABrokerRefusalRunsNothing: the broker's refusal of the trade is printed, the command never
// runs, and result-grant exits 1. The refusal quotes the run's token it was sent, as a broker's
// error may, and the line printed holds [redacted] in its place and never the token.
func TestABrokerRefusalRunsNothing(t *testing.T) {
	t.Parallel()
	broker := startResultBroker(t, http.StatusBadRequest, map[string]any{"error": "invalid_request", "error_description": "no result entry lists the run of subject token the-runs-oidc-token"})
	stdout, stderr, exit := runResultGrant(t, broker)
	if exit != 1 || strings.Contains(stdout, "PATH=") || !strings.Contains(stderr, "invalid_request") {
		t.Fatalf("result-grant refused by the broker = exit %d, stdout %q, stderr %q; want exit 1, nothing run and the refusal printed", exit, stdout, stderr)
	}
	if strings.Contains(stderr, "the-runs-oidc-token") || !strings.Contains(stderr, "subject token [redacted]") {
		t.Fatalf("the refusal printed = %q; want the run's token as [redacted], and never the token", stderr)
	}
}
