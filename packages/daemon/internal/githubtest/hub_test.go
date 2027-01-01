package githubtest

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
)

const hubTestRepo = "acme/widgets"
const hubTestAPI = "https://api.github.com/repos/" + hubTestRepo
const hubTestRemote = "https://github.com/" + hubTestRepo + ".git"

type recordingHubTB struct {
	testing.TB
	errors int
}

func (t *recordingHubTB) Errorf(string, ...any) { t.errors++ }

func TestHubGuardRefusesGitHubOutsideFixture(t *testing.T) {
	var recorder *recordingHubTB
	t.Run("planted", func(t *testing.T) {
		recorder = &recordingHubTB{TB: t}
		h := NewHub(recorder, HubSpec{})
		proxy, err := url.Parse(h.ProxyURL())
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}
		for _, target := range []string{"https://uploads.github.com/", "https://api.github.com:444/", "http://github.com/", "http://assets.GITHUBusercontent.com./", "https://ghcr.io/"} {
			resp, err := client.Get(target)
			if strings.HasPrefix(target, "https:") {
				if err == nil || !strings.Contains(err.Error(), "Forbidden") {
					t.Fatalf("CONNECT %s = %v, %v, want Forbidden", target, resp, err)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("GET %s = %d", target, resp.StatusCode)
			}
		}
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
		defer upstream.Close()
		resp, err := client.Get(upstream.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := h.RealGitHub(); len(got) != 5 || got[0].Host != "uploads.github.com" || resp.StatusCode != http.StatusNoContent || len(h.Other()) != 1 {
			t.Fatalf("refusals = %#v, other = %#v, forwarded response = %d", got, h.Other(), resp.StatusCode)
		}
		h.RequireNoRealGitHub(recorder)
		if recorder.errors != 1 {
			t.Fatalf("RequireNoRealGitHub emitted %d errors, want 1", recorder.errors)
		}
	})
	if recorder.errors != 2 {
		t.Fatalf("automatic cleanup emitted %d total errors, want 2", recorder.errors)
	}
}

func TestHubTrustsOnlyItsCA(t *testing.T) {
	h := NewHub(t, HubSpec{})
	h.Repository("acme", "widgets", "main")
	foreign := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer foreign.Close()
	env := hubTestEnv(t, h)
	for _, row := range []struct {
		name string
		args []string
		want string
	}{
		{"Go", []string{os.Args[0], "-test.run=^TestTrustClientProcess$"}, "certificate signed by unknown authority"},
		{"git", []string{"git", "ls-remote"}, "certificate"},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := func(target string) (string, error) {
				c := exec.CommandContext(t.Context(), row.args[0], row.args[1:]...)
				c.Env = append(env[:len(env):len(env)], "HUB_TEST_GO_TARGET="+target)
				if row.name == "git" {
					c.Args = append(c.Args, target)
				}
				out, err := c.CombinedOutput()
				return string(out), err
			}
			if out, err := run(hubTestRemote); err != nil {
				t.Fatalf("fixture TLS failed: %v\n%s", err, out)
			}
			if out, err := run(foreign.URL); err == nil || !strings.Contains(strings.ToLower(out), row.want) {
				t.Fatalf("foreign TLS = %v, %s", err, out)
			}
		})
	}
	// The foreign server above has a CA no store trusts, so it shows only that the Hub's CA is
	// trusted. Go reads SSL_CERT_FILE and SSL_CERT_DIR instead of the host's roots, so under the
	// Hub's environment its root pool must be the Hub's CA alone. Without those two settings the
	// pool differs, which shows the comparison can fail.
	pool := func(env []string) (string, error) {
		c := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTrustClientProcess$")
		c.Env = append(env[:len(env):len(env)], "HUB_TEST_GO_POOL="+h.CAFile())
		out, err := c.CombinedOutput()
		return string(out), err
	}
	if out, err := pool(env); err != nil {
		t.Fatalf("Go's root pool under the Hub's environment is not the Hub's CA alone: %v\n%s", err, out)
	}
	host := slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return strings.HasPrefix(kv, "SSL_CERT_FILE=") || strings.HasPrefix(kv, "SSL_CERT_DIR=")
	})
	if out, err := pool(host); err == nil {
		t.Fatalf("the root pool check passed without the Hub's CA settings, so it cannot fail: %s", out)
	}
}

func TestTrustClientProcess(t *testing.T) {
	if target := os.Getenv("HUB_TEST_GO_TARGET"); target != "" {
		res, err := (&http.Client{Timeout: 5 * time.Second}).Get(target)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	if caFile := os.Getenv("HUB_TEST_GO_POOL"); caFile != "" {
		roots, err := x509.SystemCertPool()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(caFile)
		if err != nil {
			t.Fatal(err)
		}
		want := x509.NewCertPool()
		if !want.AppendCertsFromPEM(data) {
			t.Fatalf("%s holds no certificate", caFile)
		}
		if !roots.Equal(want) {
			t.Fatal("Go's root pool holds more or other certificates than the Hub's CA")
		}
	}
}

func TestHubGraphBlockStringToken(t *testing.T) {
	t.Parallel()
	for _, text := range []string{`"""plain"""`, `"""say "@ok" here"""`, `"""two ""quotes"" inside"""`} {
		if got := hubGraphToken.FindString(text); got != text {
			t.Errorf("block string %s tokenized as %s", text, got)
		}
	}
}

func TestHubAnswersCarryRateHeaders(t *testing.T) {
	t.Parallel()
	h := NewHub(t, HubSpec{})
	h.Repository("acme", "widgets", "main")
	client := hubTestClient(t, h)
	send := func(method, target, body string, want int) (http.Header, []byte) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer hub-user")
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s %s: HTTP %d, want %d: %s (%v)", method, target, res.StatusCode, want, out, err)
		}
		return res.Header, out
	}
	now := time.Now()
	// The limits of captured GitHub answers, not the Hub's constants, so the test can fail.
	for i, row := range []struct {
		method, target, body, resource string
		status, used, limit            int
	}{
		{"GET", hubTestAPI + "/actions/workflows?per_page=1", "", "core", 200, 1, 15000},
		{"GET", hubTestAPI + "/not-an-endpoint", "", "core", 404, 2, 15000},
		{"POST", "https://api.github.com/graphql", `{"query":"{viewer{login}}"}`, "graphql", 200, 1, 10000},
	} {
		header, body := send(row.method, row.target, row.body, row.status)
		reset, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64)
		if header.Get("X-RateLimit-Resource") != row.resource || header.Get("X-RateLimit-Used") != strconv.Itoa(row.used) ||
			header.Get("X-RateLimit-Limit") != strconv.Itoa(row.limit) || header.Get("X-RateLimit-Remaining") != strconv.Itoa(row.limit-row.used) ||
			err != nil || reset <= now.Unix() || reset > now.Add(time.Hour).Unix()+1 {
			t.Errorf("answer %d (%s %s) rate headers: %v", i, row.method, row.target, header)
		}
		if i == 0 && !bytes.Contains(body, []byte(`"total_count":1`)) {
			t.Errorf("workflow list: %s", body)
		}
	}
}

func TestHubGitPullGateAndWebhooks(t *testing.T) {
	t.Parallel()
	const secret = "fixture-hook-secret"
	hooks := make(chan string, 30)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, err := io.ReadAll(r.Body)
		signature := r.Header.Get("X-Hub-Signature-256")
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(payload)
		if err != nil || !hmac.Equal([]byte("sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(signature)) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var hook struct{ Action string }
		if err := json.Unmarshal(payload, &hook); err != nil || len(r.Header.Get("X-GitHub-Delivery")) != 36 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		hooks <- r.Header.Get("X-GitHub-Event") + ":" + hook.Action
		w.WriteHeader(http.StatusOK)
	})
	wrong := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(`{"action":"opened"}`))
	request.Header.Set("X-Hub-Signature-256", "sha256="+strings.Repeat("0", 64))
	handler.ServeHTTP(wrong, request)
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("webhook receiver accepted an invalid signature: %d", wrong.Code)
	}
	listener := httptest.NewServer(handler)
	t.Cleanup(listener.Close)
	h := NewHub(t, HubSpec{WebhookURL: listener.URL, WebhookSecret: secret, CI: true})
	repo := h.Repository("acme", "widgets", "main")
	env := hubTestEnv(t, h)
	dir := filepath.Join(t.TempDir(), "clone")
	hubRun(t, env, "", "git", "clone", hubTestRemote, dir)
	git := func(args ...string) string { return hubRun(t, env, dir, "git", args...) }
	git("switch", "-c", "patch")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "Patch")
	git("push", "origin", "patch")
	client := hubTestClient(t, h)
	hubCall(t, client, "POST", hubTestAPI+"/pulls", `{"head":"patch","base":"main","title":"Patch"}`, 201)
	before := strings.TrimSpace(git("rev-parse", "HEAD"))
	if !bytes.Contains(hubCall(t, client, "GET", hubTestAPI+"/commits/"+before+"/check-runs?filter=all", "", 200), []byte(`"conclusion":"success"`)) {
		t.Fatal("gate did not pass the first head")
	}
	large := make([]byte, 128*1024)
	if _, err := rand.Read(large); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".fail-me"), large, 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", ".fail-me")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Plant failing check")
	git("-c", "http.postBuffer=1024", "push", "origin", "patch")
	blocked := strings.TrimSpace(git("rev-parse", "HEAD"))
	merge := func(sha string, status int) []byte {
		return hubCall(t, client, "PUT", hubTestAPI+"/pulls/1/merge", `{"sha":"`+sha+`","merge_method":"merge"}`, status)
	}
	merge(before, 409)
	merge(blocked, 405)
	// sha is optional on GitHub: without it the gate still decides, then the current head merges.
	hubCall(t, client, "PUT", hubTestAPI+"/pulls/1/merge", `{"merge_method":"merge"}`, 405)
	git("rm", ".fail-me")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Remove failing check")
	git("push", "origin", "patch")
	final := strings.TrimSpace(git("rev-parse", "HEAD"))
	hubCall(t, client, "POST", hubTestAPI+"/pulls/1/reviews", `{"event":"APPROVE","body":"Approved"}`, 200)
	mainBefore := repo.Head(t, "main")
	hubCall(t, client, "PUT", hubTestAPI+"/pulls/1/merge", `{"merge_method":"merge"}`, 200)
	git("push", "origin", "--delete", "patch")
	body := hubCall(t, client, "GET", hubTestAPI+"/pulls/1", "", 200)
	if got := repo.Head(t, "main"); got == mainBefore || got == before || got == final || !bytes.Contains(body, []byte(`"merged":true`)) || !bytes.Contains(body, []byte(final)) {
		t.Fatalf("merged pull = %s, main = %s (before the merge %s), final head = %s", body, got, mainBefore, final)
	}
	for _, event := range []string{"pull_request:opened", "check_suite:completed", "check_run:completed", "workflow_run:completed", "pull_request:synchronize", "check_suite:completed", "check_run:completed", "workflow_run:completed", "pull_request:synchronize", "check_suite:completed", "check_run:completed", "workflow_run:completed", "pull_request_review:submitted", "pull_request:closed"} {
		select {
		case got := <-hooks:
			if got != event {
				t.Fatalf("delivery = %q, want %q", got, event)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("missing delivery %q, history: %#v", event, h.Deliveries())
		}
	}
	answer := hubCall(t, client, "POST", "https://api.github.com/graphql", `{"query":"{repository(owner:\"acme\",name:\"widgets\"){name} plantedUnknownField}"}`, 200)
	if !bytes.Contains(answer, []byte(`"message":"fake GitHub does not serve plantedUnknownField"`)) {
		t.Fatalf("unknown GraphQL field did not report an error: %s", answer)
	}
	hubCall(t, client, "GET", hubTestAPI+"/not-an-endpoint", "", 404)
	if got := h.Unserved(); len(got) != 2 || got[0].Path != "/graphql" || !strings.HasSuffix(got[1].Path, "/not-an-endpoint") {
		t.Fatalf("unserved = %#v", got)
	}
}

func TestHubWebhookRedeliveryKeepsOrder(t *testing.T) {
	t.Parallel()
	type attempt struct {
		id, signature, action string
		body                  []byte
		status                int
	}
	received := make(chan attempt, 12)
	var h *Hub
	if !t.Run("sender", func(t *testing.T) {
		var openCount atomic.Int32
		firstAnswer := make(chan struct{})
		release := sync.OnceFunc(func() { close(firstAnswer) })
		defer release()

		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			var event struct{ Action string }
			if err != nil || json.Unmarshal(body, &event) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			status := http.StatusAccepted
			if event.Action == "opened" {
				n := openCount.Add(1)
				if n == 1 {
					<-firstAnswer
				}
				if n <= 2 {
					status = http.StatusServiceUnavailable
				}
			}
			received <- attempt{r.Header.Get("X-GitHub-Delivery"), r.Header.Get("X-Hub-Signature-256"), event.Action, body, status}
			w.WriteHeader(status)
		}))
		t.Cleanup(listener.Close)
		h = NewHub(t, HubSpec{WebhookURL: listener.URL, WebhookSecret: "retry-secret"})
		g := h.Repository("acme", "widgets", "main")
		g.Commit(t, "retry", map[string]string{"file": "content"}, "Retry delivery")
		client := hubTestClient(t, h)
		hubCall(t, client, "POST", hubTestAPI+"/pulls", `{"head":"retry","base":"main","title":"Before retry"}`, 201)
		hubCall(t, client, "PATCH", hubTestAPI+"/pulls/1", `{"title":"Later delivery"}`, 200)
	}) {
		return
	}
	close(received)
	var actual []attempt
	for row := range received {
		actual = append(actual, row)
	}
	want := []int{503, 503, 202, 202}
	log := h.Deliveries()
	if len(actual) != len(want) || len(log) != 2 {
		t.Fatalf("receiver saw %d requests and Hub logged %d deliveries, want %d requests and 2 deliveries", len(actual), len(log), len(want))
	}
	for i, status := range want {
		if actual[i].status != status {
			t.Fatalf("attempt %d: receiver %s %s HTTP %d, want HTTP %d", i+1, actual[i].action, actual[i].id, actual[i].status, status)
		}
	}
	first := actual[0]
	for _, retry := range actual[1:3] {
		if retry.action != "opened" || retry.id != first.id || retry.signature != first.signature || !bytes.Equal(retry.body, first.body) {
			t.Fatalf("the opened event changed across retries: first %s, retry %s %s", first.id, retry.action, retry.id)
		}
	}
	if last := actual[3]; last.action != "edited" || last.id == first.id {
		t.Fatalf("last request was %s with id %s, want a separate edited event", last.action, last.id)
	}
	for i, want := range []struct {
		id       string
		attempts int
	}{{first.id, 3}, {actual[3].id, 1}} {
		delivery := log[i]
		if delivery.ID != want.id || delivery.Attempts != want.attempts || delivery.Status != http.StatusAccepted || delivery.Error != "" {
			t.Fatalf("unexpected final receipt %d: %s after %d attempts, HTTP %d %s", i+1, delivery.ID, delivery.Attempts, delivery.Status, delivery.Error)
		}
	}
}

func TestHubRealGitHubCLI(t *testing.T) {
	t.Parallel()
	gh, err := exec.LookPath("gh")
	if err != nil {
		t.Skip("gh is not on PATH")
	}
	if compiled := lookpath.CompiledOn(os.Getenv("PATH"), "gh"); compiled != "" {
		gh = compiled
	} else if _, compiled, _ := lookpath.Kind("/usr/local/libexec/gh-real"); compiled {
		gh = "/usr/local/libexec/gh-real"
	} else {
		t.Fatalf("gh at %s is a wrapper and its compiled CLI was not found", gh)
	}
	h := NewHub(t, HubSpec{})
	repo := h.Repository("acme", "widgets", "main")
	repo.Commit(t, "cli-patch", map[string]string{"cli.txt": "patch\n"}, "CLI patch")
	env := append(hubTestEnv(t, h), "GH_TOKEN=hub-user", "GH_DEBUG=api", "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "XDG_CACHE_HOME="+t.TempDir())
	dir := filepath.Join(t.TempDir(), "clone")
	hubRun(t, env, "", "git", "clone", hubTestRemote, dir)
	for _, row := range []struct {
		args []string
		want string
	}{
		{[]string{"api", "repos/" + hubTestRepo}, hubTestRepo},
		{[]string{"pr", "create", "--repo", hubTestRepo, "--base", "main", "--head", "cli-patch", "--title", "CLI change", "--body", "Fixture"}, "/pull/1"},
		{[]string{"pr", "view", "1", "--repo", hubTestRepo, "--json", "number,state,headRefOid,mergeStateStatus"}, `"state":"OPEN"`},
		{[]string{"pr", "list", "--repo", hubTestRepo, "--json", "number,title"}, `"title":"CLI change"`},
		{[]string{"pr", "checks", "1", "--repo", hubTestRepo}, "gate"},
		{[]string{"pr", "review", "1", "--repo", hubTestRepo, "--approve", "--body", "Fixture review"}, ""},
		{[]string{"repo", "view", hubTestRepo, "--json", "nameWithOwner"}, `"nameWithOwner":"acme/widgets"`},
		{[]string{"pr", "merge", "1", "--repo", hubTestRepo, "--squash"}, ""},
		{[]string{"pr", "view", "1", "--repo", hubTestRepo, "--json", "state"}, `"state":"MERGED"`},
	} {
		out := hubRun(t, env, dir, gh, row.args...)
		if !strings.Contains(out, row.want) {
			t.Fatalf("gh %v did not show %q:\n%s", row.args, row.want, out)
		}
	}
	if got := h.Unserved(); len(got) != 0 {
		t.Fatalf("unserved gh requests: %#v", got)
	}
}

func hubTestEnv(t *testing.T, h *Hub) []string {
	t.Helper()
	return append(fixtureenv.Isolated(t.TempDir()), append(h.Env(), "GIT_ALLOW_PROTOCOL=file:https", "GIT_TERMINAL_PROMPT=0")...)
}

func hubTestClient(t *testing.T, h *Hub) *http.Client {
	t.Helper()
	proxy, err := url.Parse(h.ProxyURL())
	if err != nil {
		t.Fatal(err)
	}
	pem, err := os.ReadFile(h.CAFile())
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatal("cannot read the Hub CA")
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: roots}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Timeout: 30 * time.Second, Transport: transport}
}

// A client that refuses the Hub's certificate reaches no route, so only the handshake shows it.
func TestHubKeepsARejectedHandshake(t *testing.T) {
	t.Parallel()
	h := NewHub(t, HubSpec{})
	h.Repository("acme", "widgets", "main")
	proxy, err := url.Parse(h.ProxyURL())
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: x509.NewCertPool()}}
	t.Cleanup(transport.CloseIdleConnections)
	if resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: transport}).Get(hubTestAPI); err == nil {
		resp.Body.Close()
		t.Fatal("a client with an empty root pool trusted the Hub's certificate")
	}
	// The server logs the client's alert after the client's call has returned.
	for deadline := time.Now().Add(10 * time.Second); len(h.RejectedHandshakes()) == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if got := h.RejectedHandshakes(); len(got) != 1 || !strings.Contains(got[0].Error, "remote error: tls: bad certificate") {
		t.Fatalf("the Hub kept %+v for one client that refused its certificate", got)
	}
	// The control: a client that trusts the Hub's CA is served and adds no record.
	resp, err := hubTestClient(t, h).Get(hubTestAPI)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the control read of %s answered %d", hubTestAPI, resp.StatusCode)
	}
	if got := h.RejectedHandshakes(); len(got) != 1 {
		t.Fatalf("the Hub kept %d rejected handshakes after the control, want 1: %+v", len(got), got)
	}
}

func hubRun(t *testing.T, env []string, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Env, cmd.Dir = env, dir
	var trace bytes.Buffer
	cmd.Stderr = &trace
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s%s", name, args, err, trace.String(), out)
	}
	if name != "git" {
		t.Logf("%s %v\n%s%s", name, args, trace.String(), out)
	}
	return string(out)
}

func hubCall(t *testing.T, client *http.Client, method, target, body string, want int) []byte {
	t.Helper()
	return hubCallAs(t, client, "hub-user", method, target, body, want)
}

func hubCallAs(t *testing.T, client *http.Client, token, method, target, body string, want int) []byte {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		t.Fatalf("%s %s: HTTP %d, want %d: %s (%v)", method, target, res.StatusCode, want, out, err)
	}
	return out
}
