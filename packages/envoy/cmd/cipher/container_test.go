package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// containerBroker is a stand-in broker for `container set`: its settings declare two kinds for
// the people of example.com, githubtoken, a stored value at agent or human tier, and github, a
// github-app at agent tier, and its container route answers created and served with the tier the
// body named. It keeps each call it was sent, with its body.
type containerBroker struct {
	*httptest.Server
	mu    sync.Mutex
	calls []string
	body  map[string]string
}

func newContainerBroker(t *testing.T) *containerBroker {
	t.Helper()
	b := &containerBroker{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/settings", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"store":"memory","secrets_prefix":"example/agent-secrets/","secret_type_tag":true,"kinds":[],`+
			`"person_domain":"example.com","person_containers":[{"kind":"githubtoken","type":"","tiers":["agent","human"],"scopes":"","github_owners":""},`+
			`{"kind":"github","type":"github-app","tiers":["agent"],"scopes":"","github_owners":"acme"}]}`)
	})
	mux.HandleFunc("PUT /v1/operator/containers/{name}", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.mu.Lock()
		b.calls = append(b.calls, r.Method+" "+r.URL.RequestURI()+" proof="+r.Header.Get("Proof"))
		b.body = body
		b.mu.Unlock()
		tier := body["tier"]
		if tier == "" {
			tier = "agent"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"name": r.PathValue("name"), "created": true, "tier": tier, "served": true})
	})
	b.Server = httptest.NewServer(mux)
	t.Cleanup(b.Close)
	return b
}

func (b *containerBroker) seen() ([]string, map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.calls...), b.body
}

// TestContainerSetStoresTheValueInTheBodyOfACallTheHelperSigns: the form reads the value from
// standard input and sends it in the body of the container route, under the launcher proof the
// helper signed, never in the URL or the output; a kind the broker does not declare and a tier the
// kind does not offer are refused before any value is read or any container call is sent.
func TestContainerSetStoresTheValueInTheBodyOfACallTheHelperSigns(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	broker := newContainerBroker(t)
	r := newChainRig(t, binary, nil)
	r.env["AGENT_SECRETS_URL"] = broker.URL
	sock, _ := launcherProofHelper(t, helper.Response{Code: helper.CodeNotASession, Error: "not inside a registered session"})
	r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
	const value = "ghp_example-token-not-printed"

	cmd := r.command("container", "set", "githubtoken.ada", "--tier", "human")
	cmd.Stdin = strings.NewReader(value + "\n")
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("container set: %v; stdout %q, stderr %q", err, out.String(), errOut.String())
	}
	calls, body := broker.seen()
	if len(calls) != 1 || calls[0] != "PUT /v1/operator/containers/githubtoken.ada proof=eyJ.launcher.proof" {
		t.Fatalf("the broker saw %v; want one PUT of githubtoken.ada under the helper's launcher proof", calls)
	}
	if body["value"] != value || body["tier"] != "human" {
		t.Fatalf("the body was %v; want the value from standard input and tier human", body)
	}
	if strings.Contains(out.String()+errOut.String(), value) {
		t.Fatalf("the form printed the value: stdout %q, stderr %q", out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "made githubtoken.ada, at human tier") {
		t.Fatalf("stdout %q; want it to say the container was made at human tier", out.String())
	}

	for _, args := range [][]string{
		{"container", "set", "slack.ada"},
		{"container", "set", "githubtoken.ada", "--tier", "robot"},
	} {
		code, stdout, stderr := r.run(args...)
		if code != exitUsageError || stdout != "" {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want a usage error", args, code, stdout, stderr)
		}
	}
	if calls, _ := broker.seen(); len(calls) != 1 {
		t.Fatalf("the broker saw %v after the refusals; want no container call beyond the first", calls)
	}
}

// TestContainerSetStoresAGitHubApp: a person's App key, read from standard input, passes the
// form's own github-app check and is sent as the body of the container call, and the broker's
// answer that it serves github.ada, which it does through the App's access words, ends the form
// with exit 0.
func TestContainerSetStoresAGitHubApp(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	broker := newContainerBroker(t)
	r := newChainRig(t, binary, nil)
	r.env["AGENT_SECRETS_URL"] = broker.URL
	sock, _ := launcherProofHelper(t, helper.Response{Code: helper.CodeNotASession, Error: "not inside a registered session"})
	r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
	app := policytest.TypeValue(policy.TypeGitHubApp)

	cmd := r.command("container", "set", "github.ada")
	cmd.Stdin = strings.NewReader(app)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("container set github.ada: %v; stdout %q, stderr %q", err, out.String(), errOut.String())
	}
	calls, body := broker.seen()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "PUT /v1/operator/containers/github.ada ") || body["value"] != app {
		t.Fatalf("the broker saw %v with the body's value matching %t; want one PUT of github.ada carrying the App key", calls, body["value"] == app)
	}
	if !strings.Contains(out.String(), "the broker serves github.ada now") {
		t.Fatalf("stdout %q; want it to say the broker serves github.ada", out.String())
	}
}
