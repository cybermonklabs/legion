//go:build linux

package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

const (
	pilotRepo              = "example-org/example-repo"
	pilotPath              = "/repos/" + pilotRepo
	pilotReadProfile       = "PILOT_READ"
	pilotWriteProfile      = "PILOT_WRITE_CONTROL"
	pilotDirectToken       = "ghp_synthetic_writer_test_only"
	pilotSignedHost        = "logs.actions.githubusercontent.com"
	pilotWritePath         = pilotPath + "/statuses/" + proxyrulestest.GitHubCommitSHA
	installationProfile    = "SESSION_APP"
	installationWritePath  = "/repos/second-org/second-repo/statuses/" + proxyrulestest.GitHubCommitSHA
	installationUploadPath = "/repos/second-org/second-repo/releases/7/assets"
	tmuxProfileSource      = "TMUX_APP_SOURCE"
	tmuxFixtureAccount     = "legion@example-project.iam.gserviceaccount.com"
	tmuxFixtureService     = "legion-daemon"
)

func TestGitHubSessionStockCLI(t *testing.T) {
	binaries := filepath.SplitList(os.Getenv("GH_PILOT_TEST_BIN"))
	if len(binaries) == 0 {
		t.Skip("set GH_PILOT_TEST_BIN to the absolute paths of the stock GitHub CLI binaries")
	}
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("the stock CLI proof requires a real PostgreSQL via BROKER_TEST_DATABASE_URL")
	}
	wantVersions := map[string]bool{"2.98.0": true, "2.106.0": true}
	for _, gh := range binaries {
		version, err := exec.CommandContext(t.Context(), gh, "--version").Output()
		if err != nil {
			t.Fatalf("read stock gh version: %v", err)
		}
		fields := strings.Fields(string(version))
		if len(fields) < 3 || fields[0] != "gh" || fields[1] != "version" || !wantVersions[fields[2]] {
			t.Fatalf("unexpected or duplicate stock gh version in %q", version)
		}
		delete(wantVersions, fields[2])
		t.Run(fields[2], func(t *testing.T) {
			testGitHubSessionStockCLI(t, gh)
		})
	}
	if len(wantVersions) != 0 {
		t.Fatalf("stock versions missing from GH_PILOT_TEST_BIN: %v", wantVersions)
	}
}

func testGitHubSessionStockCLI(t *testing.T, gh string) {
	rig, upstream, caFile := githubSessionBroker(t, nil)
	var trapRequests, trapConnects atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trapRequests.Add(1)
		if r.Method == http.MethodConnect && r.Host == "api.github.com:443" {
			trapConnects.Add(1)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer trap.Close()
	set := func(dir, token string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), gh, args...)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "GH_CONFIG_DIR=" + dir, "GH_TOKEN=" + token,
			"GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "HTTPS_PROXY=" + trap.URL, "NO_PROXY="}
		body, err := cmd.CombinedOutput()
		return string(body), err
	}
	writerID, writerKey := rig.NewSession(t, rig.Operator)
	writer := &fileSigner{key: writerKey, enrollmentID: writerID}
	c := newClient(cipheraddr.New(rig.URL))
	writeGrant, err := githubSessionRelease(t.Context(), c, writer, pilotWriteProfile, []string{"https://github.com/" + pilotRepo}, "")
	if err != nil {
		t.Fatalf("get a distinct, valid write grant: %v", err)
	}
	writeTransport := pilotFixtureTransport(t, writeGrant)
	defer writeTransport.CloseIdleConnections()
	directTransport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: upstream.Authority().Pool(), ServerName: "api.github.com"}}
	defer directTransport.CloseIdleConnections()
	for _, row := range []struct {
		name, address, token string
		transport            http.RoundTripper
	}{
		{"explicit token", upstream.URL(), pilotDirectToken, directTransport},
		{"separate Airlock grant", "https://api.github.com", writeGrant.airlock.ProxyPassword, writeTransport},
	} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, row.address+pilotWritePath, strings.NewReader(`{"state":"success","context":"pilot-control"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+row.token)
		answer, err := (&http.Client{Transport: row.transport, Timeout: 5 * time.Second}).Do(request)
		if err != nil {
			t.Fatalf("positive control %s could not write: %v", row.name, err)
		}
		answer.Body.Close()
		if answer.StatusCode != http.StatusCreated {
			t.Fatalf("positive control %s: got %d, want 201", row.name, answer.StatusCode)
		}
	}
	count := len(upstream.Requests())
	missing := githubSessionTestDir(t)
	noResponse := func() {
		t.Helper()
		out, err := set(missing, pilotDirectToken, "api", "--include", strings.TrimPrefix(pilotPath, "/"))
		if err == nil {
			t.Fatal("stock gh succeeded without a relay")
		}
		if resp, err := http.ReadResponse(bufio.NewReader(strings.NewReader(out)), nil); err == nil {
			resp.Body.Close()
			t.Fatalf("no-socket control got an HTTP response: %d", resp.StatusCode)
		}
	}
	noResponse()
	if requests, connects := trapRequests.Load(), trapConnects.Load(); requests != 1 || connects != 1 {
		t.Fatalf("no-override control got %d proxy requests and %d API CONNECTs, want one API CONNECT", requests, connects)
	}
	socket := filepath.Join(missing, githubSessionSocket)
	config := fmt.Sprintf("version: '1'\nhttp_unix_socket: %q\ntelemetry: disabled\n", socket)
	if err := os.WriteFile(filepath.Join(missing, "config.yml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatalf("no-socket control found a socket path: %v", err)
	}
	noResponse()
	if n := trapRequests.Load(); n != 1 {
		t.Fatalf("configured missing socket fell back to the CONNECT trap: %d requests, want the one control request", n)
	}
	if len(upstream.Requests()) != count {
		t.Fatal("no socket control reached the stand")
	}
	t.Log("no socket override reached the non-forwarding CONNECT trap; configuring a missing socket did not")
	id, key := rig.NewSession(t, rig.Operator)
	readGrant, err := githubSessionRelease(t.Context(), c, &fileSigner{key: key, enrollmentID: id}, pilotReadProfile, []string{"https://github.com/" + pilotRepo}, "")
	if err != nil {
		t.Fatal(err)
	}
	readTransport := pilotFixtureTransport(t, readGrant)
	defer readTransport.CloseIdleConnections()
	for _, row := range []struct{ method, path string }{
		{http.MethodPost, pilotWritePath},
		{http.MethodGet, "/repos/example-org/not-the-pilot-repo"},
	} {
		r, err := http.NewRequestWithContext(t.Context(), row.method, "https://api.github.com"+row.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+readGrant.airlock.ProxyPassword)
		answer, err := (&http.Client{Transport: readTransport, Timeout: 5 * time.Second}).Do(r)
		if err != nil {
			t.Fatalf("broker refusal control did not reach the broker: %v", err)
		}
		answer.Body.Close()
		if answer.StatusCode != http.StatusForbidden || len(upstream.Requests()) != count {
			t.Fatalf("independent read-profile control for %s %s: got %d or upstream traffic; want 403 with no stand request", row.method, row.path, answer.StatusCode)
		}
	}
	t.Log("the broker independently refused the same status write and an off-target read")
	dir := githubSessionTestDir(t)
	cmd, ready, stop, diagnostics := startGitHubSession(t, rig.URL, writeKeyDir(t, key, id), dir, pilotReadProfile, "SSL_CERT_FILE="+caFile)
	if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
		_ = cmd.Wait()
		t.Fatalf("not ready: %q, %v: %s", line, err, diagnostics)
	}
	probe := func(token, method, path string) (int, http.Header, error) {
		t.Helper()
		out, runErr := set(dir, token, "api", "--include", "--method", method, strings.TrimPrefix(path, "/"))
		resp, err := http.ReadResponse(bufio.NewReader(strings.NewReader(out)), nil)
		if err != nil {
			t.Fatalf("stock gh sent no HTTP status for %s: %v", method, runErr)
		}
		resp.Body.Close()
		return resp.StatusCode, resp.Header, runErr
	}
	for _, token := range []string{pilotDirectToken, writeGrant.airlock.ProxyPassword} {
		if status, _, err := probe(token, http.MethodGet, pilotPath); status != http.StatusForbidden || err == nil {
			t.Fatalf("wrong-token read: HTTP %d, want 403 and nonzero CLI exit (got %v)", status, err)
		}
	}
	for _, token := range []string{"", pilotDirectToken, writeGrant.airlock.ProxyPassword} {
		status, headers, err := probe(token, http.MethodPost, pilotWritePath)
		if status != http.StatusMethodNotAllowed || headers.Get("Allow") != "GET, HEAD" || err == nil {
			t.Fatalf("pilot write: HTTP %d, want local 405 with Allow: GET, HEAD and nonzero CLI exit (got %v)", status, err)
		}
	}
	if status, _, err := probe("", http.MethodPost, installationWritePath); status != http.StatusMethodNotAllowed || err == nil {
		t.Fatalf("installation write through the scoped pilot got HTTP %d, want local 405 (exit error: %v)", status, err)
	}
	if len(upstream.Requests()) != count {
		t.Fatal("a refused pilot request reached the stand")
	}
	t.Log("controls: both writer identities returned 201 outside the relay; no pilot write, wrong token or missing socket reached the stand")
	for range 2 {
		if result, err := set(dir, "", "api", strings.TrimPrefix(pilotPath, "/")); err != nil || strings.TrimSpace(result) != `{"marker":"pilot read"}` {
			t.Fatalf("observer read: %q, %v", result, err)
		}
	}
	seen := upstream.Requests()[count:]
	if len(seen) != 2 || seen[0].Header.Get("Authorization") == "" || seen[0].Header.Get("Authorization") != seen[1].Header.Get("Authorization") ||
		seen[0].Header.Get("If-None-Match") != "" || seen[1].Header.Get("If-None-Match") != `"pilot-etag"` {
		t.Fatal("stand did not receive two reads under the same credential with a validator on the repeat alone")
	}
	downloadProbe := func(query string) {
		t.Helper()
		client := socketGitHubSessionClient(dir)
		res, err := client.Get("http://" + pilotSignedHost + "/fixture/log?" + query)
		if err != nil {
			t.Fatalf("storage refusal did not reach the socket: %v", err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("storage refusal got %d, want 403", res.StatusCode)
		}
	}
	downloadProbe("signature=fixture")
	t.Log("stand returned 200 and then 304 to the same credential; both CLI reads received the original body")
	if result, err := set(dir, "", "api", strings.TrimPrefix(pilotPath, "/")+"/actions/jobs/1/logs"); err != nil || strings.TrimSpace(result) != "signed log body" {
		t.Fatalf("signed log download: %q, %v", result, err)
	}
	seen = upstream.Requests()[count+2:]
	if len(seen) != 2 || seen[0].Header.Get("Authorization") == "" || seen[1].Host != pilotSignedHost || seen[1].Header.Get("Authorization") != "" {
		t.Fatal("signed log did not reach the storage host without a credential")
	}
	downloadProbe("signature=changed")
	t.Log("no storage request reached the stand before an approved redirect or with a modified signed URL")
	t.Log("signed log download reached the storage host without Authorization")
	if err := stop.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("close supervisor pipe: %v: %s", err, diagnostics)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("after shutdown runtime directory has %d entries: %v", len(files), err)
	}
	if n := len(upstream.Requests()); n != count+4 {
		t.Fatalf("shutdown: %d total upstream requests; want %d", n, count+4)
	}
	if n := trapRequests.Load(); n != 1 {
		t.Fatalf("stock gh made an extra CONNECT trap request with the relay configured: %d", n)
	}
	t.Run("installation-wide", func(t *testing.T) {
		dir := githubSessionTestDir(t)
		id, key := rig.NewSession(t, rig.Operator)
		cmd, ready, stop, diagnostics := startGitHubSessionWithTarget(t, rig.URL, writeKeyDir(t, key, id), dir, installationProfile, "", "SSL_CERT_FILE="+caFile)
		if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
			_ = cmd.Wait()
			t.Fatalf("session without --target was not ready: %q, %v: %s", line, err, diagnostics)
		}
		token, err := set(dir, "", "auth", "token")
		if err != nil || !strings.HasPrefix(token, "github-session-") {
			t.Fatalf("stock gh did not get the local sentinel: %v", err)
		}

		before := len(upstream.Requests())
		const body = "{ \"state\": \"success\", \"context\": \"socket-write\" }\n"
		input := filepath.Join(t.TempDir(), "status.json")
		if err := os.WriteFile(input, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		write := func(token string) (string, error) {
			return set(dir, token, "api", "--include", "--method", "POST", strings.TrimPrefix(installationWritePath, "/")+"?fixture=write",
				"--input", input, "-H", "Content-Type: application/json", "-H", "Idempotency-Key: socket-write", "-H", "Cookie: must-not-forward")
		}
		requireStatus := func(out string, runErr error, want int) http.Header {
			t.Helper()
			response, err := http.ReadResponse(bufio.NewReader(strings.NewReader(out)), nil)
			if err != nil {
				t.Fatalf("stock gh did not return HTTP status: %v", runErr)
			}
			response.Body.Close()
			if response.StatusCode != want || (runErr == nil) != (want < 400) {
				t.Fatalf("stock gh returned HTTP %d, want %d (exit error: %v)", response.StatusCode, want, runErr)
			}
			return response.Header
		}
		out, err := write(pilotDirectToken)
		requireStatus(out, err, http.StatusForbidden)
		if len(upstream.Requests()) != before {
			t.Fatal("a raw-token write reached the upstream stand")
		}
		out, err = write("")
		requireStatus(out, err, http.StatusCreated)
		if _, err := set(dir, "", "api", strings.TrimPrefix(pilotPath, "/")); err != nil {
			t.Fatalf("same session could not read from the other installation: %v", err)
		}
		seen := upstream.Requests()[before:]
		if len(seen) != 3 {
			t.Fatalf("upstream saw %d API requests, want a visibility lookup, one write and one read", len(seen))
		}
		lookup, post, read := seen[0], seen[1], seen[2]
		if lookup.Method != http.MethodGet || lookup.Host != "api.github.com" || lookup.Path != "/repos/second-org/second-repo" ||
			lookup.Header.Get("Authorization") != post.Header.Get("Authorization") ||
			read.Method != http.MethodGet || read.Host != "api.github.com" || read.Path != pilotPath {
			t.Fatal("the visibility lookup or the cross-installation read used the wrong route or grant")
		}
		if post.Host != "api.github.com" || post.Method != "POST" || post.Path != installationWritePath ||
			post.Query != "fixture=write" || post.Body != body || post.Header.Get("Content-Type") != "application/json" ||
			post.Header.Get("Idempotency-Key") != "" || post.Header.Get("Cookie") != "" {
			t.Fatal("the write did not retain its request line, exact body and allowed headers, or carried a cookie")
		}
		writeAuth, readAuth := post.Header.Get("Authorization"), read.Header.Get("Authorization")
		if !strings.HasPrefix(writeAuth, "Bearer ghs_standin_") || !strings.HasPrefix(readAuth, "Bearer ghs_standin_") || writeAuth == readAuth {
			t.Fatal("the two repository owners did not reach the stand under distinct broker installation tokens")
		}

		out, err = set(dir, "", "api", "--include", strings.TrimPrefix(pilotPath, "/")+"/actions/jobs/2/logs")
		if requireStatus(out, err, http.StatusBadGateway).Get("Location") != "" {
			t.Fatal("the arbitrary redirect was exposed to stock gh")
		}
		seen = upstream.Requests()[before+3:]
		if len(seen) != 1 || seen[0].Host != "api.github.com" {
			t.Fatal("the arbitrary redirect left the session or failed to reach the fixture redirect route")
		}
		if result, err := set(dir, "", "api", strings.TrimPrefix(pilotPath, "/")+"/actions/jobs/1/logs"); err != nil || strings.TrimSpace(result) != "signed log body" {
			t.Fatalf("signed storage read: %v", err)
		}
		seen = upstream.Requests()[before+4:]
		if len(seen) != 2 || seen[1].Host != pilotSignedHost || seen[1].Header.Get("Authorization") != "" {
			t.Fatal("the signed download did not reach storage without a GitHub credential")
		}
		beforeUpload := len(upstream.Requests())
		upload, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
			"http://uploads.github.com"+installationUploadPath+"?name=fixture.txt", strings.NewReader("fixture text"))
		if err != nil {
			t.Fatal(err)
		}
		upload.Header.Set("Authorization", "token "+strings.TrimSpace(token))
		upload.Header.Set("Content-Type", "text/plain")
		uploadResult, err := socketGitHubSessionClient(dir).Do(upload)
		if err != nil {
			t.Fatal(err)
		}
		uploadResult.Body.Close()
		seenUploads := upstream.Requests()[beforeUpload:]
		if uploadResult.StatusCode != http.StatusCreated || len(seenUploads) == 0 {
			t.Fatalf("bound upload returned HTTP %d, with %d new upstream calls", uploadResult.StatusCode, len(seenUploads))
		}
		gotUpload := seenUploads[len(seenUploads)-1]
		if gotUpload.Host != "uploads.github.com" || gotUpload.Path != installationUploadPath ||
			gotUpload.Query != "name=fixture.txt" || gotUpload.Body != "fixture text" || gotUpload.Header.Get("Authorization") != writeAuth {
			t.Fatal("the release asset did not use the same owner installation and exact request")
		}
		afterUpload := len(upstream.Requests())
		res, err := socketGitHubSessionClient(dir).Post("http://"+pilotSignedHost+"/fixture/log?signature=fixture", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if got := len(upstream.Requests()); res.StatusCode != http.StatusMethodNotAllowed || got != afterUpload {
			t.Fatalf("write to an approved storage URL got HTTP %d and %d upstream calls; want 405 and %d calls", res.StatusCode, got, afterUpload)
		}

		// Leave the actual gh configuration intact while simulating loss of the relay.
		if err := os.Remove(filepath.Join(dir, githubSessionSocket)); err != nil {
			t.Fatal(err)
		}
		if _, err := write(""); err == nil || len(upstream.Requests()) != afterUpload || trapRequests.Load() != 1 {
			t.Fatal("a stock gh write bypassed the missing socket")
		}
		if err := stop.Close(); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("close supervisor pipe: %v: %s", err, diagnostics)
		}
	})
}

func pilotFixtureTransport(t *testing.T, grant githubSessionGrant) *http.Transport {
	t.Helper()
	address, err := airlockProxyURL(grant.airlock)
	if err != nil {
		t.Fatal(err)
	}
	proxyURL, err := url.Parse(address)
	if err != nil {
		t.Fatal("parse the fixture proxy URL")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(grant.airlock.CACertificate)) {
		t.Fatal("load the fixture grant roots")
	}
	return githubSessionTransport(proxyURL, roots)
}

func githubSessionBroker(t *testing.T, observe func(*http.Request)) (*ciphertest.Rig, *proxyrulestest.Service, string) {
	t.Helper()
	standOptions := proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"example-org": 7, "second-org": 11},
		Repositories:  map[string][]string{"example-org": {"example-repo"}, "second-org": {"second-repo"}},
		Permissions: map[string]map[string]string{
			"example-org": {"actions": "read", "contents": "write", "metadata": "read", "statuses": "write"},
			"second-org":  {"actions": "read", "contents": "write", "metadata": "read", "statuses": "write"},
		},
		DistinctTokens: true,
	}
	stand := proxyrulestest.NewGitHubStand(standOptions)
	mint, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mint.Close)
	mint.AnswerWith(stand.Answer)
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{"api.github.com", "uploads.github.com", pilotSignedHost}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(upstream.Close)
	var firstAuth atomic.Pointer[string]
	upstream.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		auth := seen.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == pilotWritePath:
			if auth == "Bearer "+pilotDirectToken {
				w.WriteHeader(http.StatusCreated)
			} else {
				return stand.Answer(w, r, seen)
			}
		case r.Method == http.MethodPost && r.URL.Path == installationWritePath:
			return stand.Answer(w, r, seen)
		case r.Method == http.MethodPost && r.Host == "uploads.github.com" && r.URL.Path == installationUploadPath && strings.HasPrefix(auth, "Bearer ghs_standin_"):
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodGet && r.URL.Path == pilotPath && strings.HasPrefix(auth, "Bearer ghs_standin_"):
			firstAuth.CompareAndSwap(nil, &auth)
			if auth == *firstAuth.Load() && r.Header.Get("If-None-Match") == `"pilot-etag"` {
				w.WriteHeader(http.StatusNotModified)
				return true
			}
			w.Header().Set("ETag", `"pilot-etag"`)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"marker":"pilot read"}`)
		case r.Method == http.MethodGet && r.URL.Path == pilotPath+"/actions/jobs/1/logs" && strings.HasPrefix(auth, "Bearer ghs_standin_"):
			w.Header().Set("Location", "https://"+pilotSignedHost+"/fixture/log?signature=fixture")
			w.WriteHeader(http.StatusFound)
		case r.Method == http.MethodGet && r.URL.Path == pilotPath+"/actions/jobs/2/logs" && strings.HasPrefix(auth, "Bearer ghs_standin_"):
			w.Header().Set("Location", "https://unapproved.invalid/fixture/log?signature=fixture")
			w.WriteHeader(http.StatusFound)
		case r.Method == http.MethodGet && r.Host == pilotSignedHost && r.URL.RequestURI() == "/fixture/log?signature=fixture" && auth == "":
			io.WriteString(w, "signed log body")
		default:
			http.Error(w, "the stand refused the request", http.StatusForbidden)
		}
		return true
	})
	caFile, _, err := upstream.Authority().WriteFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const source = "PILOT_APP"
	const controlSource = "PILOT_CONTROL_APP"
	const installationSource = "SESSION_APP_SOURCE"
	profiles := policytest.KindsFileOf(`[{"name":"github","hosts":["api.github.com"],"ways":["mint"]},{"name":"githubuploads","hosts":["api.github.com","uploads.github.com"],"ways":["mint"]}]`,
		`{"name":"PILOT_READ","source":"`+source+`","github":{"value":"token","accounts":["example-org"],"repositories":["`+pilotRepo+`"],"permissions":{"actions":"read","metadata":"read"}},"allow":[{"method":"GET","pathPrefix":"`+pilotPath+`"},{"method":"HEAD","pathPrefix":"`+pilotPath+`"}]}`,
		`{"name":"PILOT_WRITE_CONTROL","source":"`+controlSource+`","github":{"value":"token","accounts":["example-org"],"repositories":["`+pilotRepo+`"],"permissions":{"statuses":"write","metadata":"read"}},"allow":[{"method":"POST","pathPrefix":"`+pilotWritePath+`"}]}`,
		`{"name":"`+installationProfile+`","source":"`+installationSource+`","github":{"value":"installations","accounts":["example-org","second-org"],"permissions":{"actions":"read","contents":"write","statuses":"write","metadata":"read"}},"allow":[{"method":"GET","pathPrefix":"/repos/"},{"method":"POST","pathPrefix":"`+installationWritePath+`"},{"method":"POST","pathPrefix":"`+installationUploadPath+`"}]}`,
		`{"name":"TMUX_TESTER_APP","source":"`+tmuxProfileSource+`","sessionPrincipal":{"role":"tester"},"github":{"value":"installations","accounts":["example-org"],"permissions":{"metadata":"read"}},"allow":[{"method":"GET","pathPrefix":"`+pilotPath+`"}]}`)
	var observers []ciphertest.Option
	if observe != nil {
		observers = append(observers, ciphertest.WithObserver(observe))
	}
	rig := ciphertest.NewRig(t, append(observers, ciphertest.WithProfiles(profiles), ciphertest.WithMinters(map[string]requests.Minter{
		policy.TypeGitHubApp: secrets.GitHubApp{Base: mint.URL()}.Mint,
	}), ciphertest.WithAirlock(func(machine *requests.Machine) {
		machineProvider, err := google.New(google.Config{Machines: []google.GoogleEntry{{Account: tmuxFixtureAccount, Service: tmuxFixtureService}}})
		if err != nil {
			t.Fatal(err)
		}
		identities, err := identity.NewRegistry([]identity.Provider{machineProvider}, nil)
		if err != nil {
			t.Fatal(err)
		}
		machine.Subjects, machine.Exchange = identities, identities.Policy()
		authority, err := proxyrulestest.NewAuthority("test broker CA")
		if err != nil {
			t.Fatal(err)
		}
		cert, key, err := authority.WriteFiles(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		ca, err := proxy.NewAuthority(cert, key, proxy.AuthorityOptions{})
		if err != nil {
			t.Fatal(err)
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		machine.AirlockProxyURL, machine.ProxyRoots = "http://"+listener.Addr().String(), ca.ReleaseRoots
		server := proxy.New(proxy.Options{Grants: machine, CA: ca, UpstreamRoots: upstream.Authority().Pool(),
			GitHubWriteCheck: func(_ context.Context, write proxy.GitHubWrite) (bool, error) {
				if write.Host == "uploads.github.com" {
					return write.Method == http.MethodPost && write.Path == installationUploadPath && string(write.Body) == "fixture text", nil
				}
				return write.Host == "api.github.com" && write.Method == http.MethodPost &&
					(write.Path == pilotWritePath && string(write.Body) == `{"state":"success","context":"pilot-control"}` ||
						write.Path == installationWritePath && string(write.Body) == "{ \"state\": \"success\", \"context\": \"socket-write\" }\n"), nil
			},
			Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
				if host != "api.github.com" && host != "uploads.github.com" && host != pilotSignedHost {
					return nil, &net.DNSError{Err: "not in the test stand", Name: host}
				}
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			},
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Addr())
			},
		})
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = server.Shutdown(ctx)
		})
	}))...)
	for _, name := range []string{source, controlSource, installationSource, tmuxProfileSource} {
		owner := rig.Operator
		if name == tmuxProfileSource {
			owner = policy.OwnerShared
		}
		app := policytest.Narrowed(policytest.Proxied(policytest.TypeSecret(name, owner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github"))
		app.Tags[policy.TagGitHubOwners] = "example-org"
		if name == installationSource {
			app.Tags[policy.TagProxy] = "githubuploads"
			app.Tags[policy.TagGitHubOwners] += " second-org"
		}
		rig.Secrets.Put(app)
		if status, body := rig.Reread(t, name); status != http.StatusOK {
			t.Fatalf("read test profile source: %d %s", status, body)
		}
	}
	return rig, upstream, caFile
}

func TestGitHubSessionRenewsOrStopsAtExpiry(t *testing.T) {
	// The parent revokes the grant through the same native session as the relay.
	// Do not inherit the runner's harness identity for this request.
	t.Setenv("OMP_SESSION_ID", githubSessionFixtureSession)
	t.Setenv("CODEX_THREAD_ID", "")
	// relayGrant is the grant the relay released, as the stand shortened it: its ID, the expiry the
	// stand gave it, and whether the broker had given it an expiry of its own.
	type relayGrant struct {
		id      string
		expires time.Time
		finite  bool
	}
	for _, mode := range []string{"renew", "revoke", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			replaced := make(chan string, 4)
			// The stand gives the grant of the relay's own first release six seconds to live
			// before the broker answers that release, so the relay times its renewal from the
			// expiry it is told. A grant the test released and shortened before the relay started
			// would not do: a request reuses a live automatic grant only while more than the
			// release deadline (25 seconds) of it is left (requests' reuseLookupQuery), so the
			// relay would get a fresh grant of the default lifetime, which neither expires within
			// the test nor is revoked with the test's. stand is the rig, for the observer, which
			// the rig's server runs.
			var stand atomic.Pointer[ciphertest.Rig]
			var shortened atomic.Bool
			released := make(chan relayGrant, 1)
			shorten := func(r *http.Request, grantID string) {
				var held *time.Time
				var expires time.Time
				if err := stand.Load().Store.Pool.QueryRow(r.Context(),
					`with held as (select expires_at from grants where id = $1)
					update grants set expires_at = now() + interval '6 seconds' where id = $1
					returning (select expires_at from held), expires_at`, grantID).Scan(&held, &expires); err != nil {
					t.Errorf("shorten the relay's grant: %v", err)
					return
				}
				released <- relayGrant{id: grantID, expires: expires, finite: held != nil}
			}
			rig, upstream, ca := githubSessionBroker(t, func(r *http.Request) {
				if r.Method != http.MethodPost {
					return
				}
				if rest, ok := strings.CutPrefix(r.URL.Path, "/v1/grants/"); ok {
					if grantID, ok := strings.CutSuffix(rest, "/values"); ok && shortened.CompareAndSwap(false, true) {
						shorten(r, grantID)
					}
					return
				}
				if r.URL.Path != "/v1/requests" {
					return
				}
				before, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				r.Body.Close()
				r.Body = io.NopCloser(strings.NewReader(string(before)))
				var body struct {
					Replaces string `json:"replaces"`
				}
				if err := json.Unmarshal(before, &body); err != nil {
					t.Error(err)
				}
				if body.Replaces != "" {
					replaced <- body.Replaces
					if mode == "deadline" {
						<-r.Context().Done()
					}
				}
			})
			stand.Store(rig)
			buildAgentSecrets(t)
			id, key := rig.NewSession(t, rig.Operator)
			keyDir := writeKeyDir(t, key, id)
			signer := &fileSigner{key: key, enrollmentID: id}
			c := newClient(cipheraddr.New(rig.URL))
			dir := githubSessionTestDir(t)
			cmd, ready, stop, diagnostics := startGitHubSession(t, rig.URL, keyDir, dir, pilotReadProfile, "SSL_CERT_FILE="+ca)
			if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
				_ = cmd.Wait()
				t.Fatalf("not ready: %q, %v: %s", line, err, diagnostics)
			}
			// The relay answers ready only after its release, which the stand shortened first.
			var first relayGrant
			select {
			case first = <-released:
			default:
				t.Fatal("the relay signalled readiness with no release the stand shortened")
			}
			if !first.finite {
				t.Fatal("initial finite grant: the broker gave the relay's grant no expiry")
			}
			expires := first.expires
			hosts, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
			if err != nil {
				t.Fatal(err)
			}
			_, sentinel, ok := strings.Cut(string(hosts), "oauth_token: ")
			if !ok {
				t.Fatal("the CLI config has no sentinel")
			}
			client := socketGitHubSessionClient(dir)
			read := func(ctx context.Context) (int, error) {
				r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://api.github.com"+pilotPath, nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Authorization", "token "+strings.TrimSpace(sentinel))
				got, err := client.Do(r)
				if err != nil {
					return 0, err
				}
				_, _ = io.Copy(io.Discard, got.Body)
				got.Body.Close()
				return got.StatusCode, nil
			}
			if status, err := read(t.Context()); status != http.StatusOK || err != nil {
				t.Fatalf("first grant did not carry a read: %d, %v", status, err)
			}
			if mode == "revoke" {
				if err := c.RevokeGrant(t.Context(), signer, first.id); err != nil {
					t.Fatal(err)
				}
				if status, err := read(t.Context()); status != http.StatusBadGateway || err != nil || len(upstream.Requests()) != 1 {
					t.Fatalf("revoked read: status=%d, error=%v, stand requests=%d; want 502 and no added stand request", status, err, len(upstream.Requests()))
				}
			}
			type exitObservation struct {
				at   time.Time
				code int
			}
			var exits <-chan exitObservation
			if mode == "deadline" {
				result := make(chan exitObservation, 1)
				waited := make(chan struct{})
				go func() {
					_ = cmd.Wait()
					result <- exitObservation{time.Now(), cmd.ProcessState.ExitCode()}
					close(waited)
				}()
				t.Cleanup(func() {
					_ = cmd.Process.Kill()
					<-waited
				})
				exits = result
			}
			select {
			case id := <-replaced:
				if id != first.id {
					t.Fatal("the successor did not name the current grant")
				}
			case outcome := <-exits:
				t.Fatalf("unrenewable session exited before its successor request: exit=%d", outcome.code)
			case <-time.After(time.Until(expires) + time.Second):
				t.Fatal("the relay did not request a successor before expiration")
			}
			if mode == "revoke" {
				if err := cmd.Wait(); cmd.ProcessState.ExitCode() != 1 {
					t.Fatalf("revoked session exit=%d, want 1: %v", cmd.ProcessState.ExitCode(), err)
				}
				if !time.Now().Before(expires) {
					t.Fatal("revoked session remained open until its deadline instead of stopping on the refusal")
				}
				return
			}
			if mode == "deadline" {
				live, cancel := context.WithDeadline(t.Context(), expires)
				status, err := read(live)
				cancel()
				seen := upstream.Requests()
				if status != http.StatusOK || err != nil || !time.Now().Before(expires) || len(seen) != 2 ||
					seen[0].Header.Get("Authorization") == "" || seen[0].Header.Get("Authorization") != seen[1].Header.Get("Authorization") {
					t.Fatalf("current grant did not carry a second read before the deadline while the successor was outstanding: status=%d, error=%v, stand requests=%d", status, err, len(seen))
				}
				t.Log("the original grant carried a read while the successor request was outstanding")
				latest := expires.Add(3 * time.Second)
				select {
				case outcome := <-exits:
					if outcome.at.Before(expires) {
						t.Fatalf("unrenewable session exited before the grant deadline: exit=%d, early by %s", outcome.code, expires.Sub(outcome.at))
					}
					if outcome.at.After(latest) {
						t.Fatalf("unrenewable session exited %s after its deadline, outside the shutdown bound", outcome.at.Sub(expires))
					}
					if outcome.code != 1 {
						t.Fatalf("unrenewable session exit=%d, want 1", outcome.code)
					}
					t.Logf("the relay exited with failure %s after its grant deadline", outcome.at.Sub(expires))
				case <-time.After(time.Until(latest)):
					t.Fatal("unrenewable session did not exit within the shutdown bound at the deadline")
				}
				if status, err := read(t.Context()); status != 0 || err == nil {
					t.Fatalf("a stale socket still answered %d, %v", status, err)
				}
				return
			}
			// On successful renewal, exercise the socket past the old grant's deadline.
			if delay := time.Until(expires) + 100*time.Millisecond; delay > 0 {
				<-time.After(delay)
			}
			if status, err := read(t.Context()); status != http.StatusOK || err != nil {
				t.Fatalf("no read after the original grant expired: %d, %v", status, err)
			}
			current, _, err := c.Self(t.Context(), signer)
			if err != nil || len(current.Grants) != 1 || slices.ContainsFunc(current.Grants, func(g Grant) bool { return g.GrantID == first.id }) {
				t.Fatalf("the live grant after renewal is not the successor: count %d, %v", len(current.Grants), err)
			}
			if err := stop.Close(); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("close after renewal: %v, %s", err, diagnostics)
			}
		})
	}
}

func TestGitHubSessionTmuxLaunchSocket(t *testing.T) {
	rig, upstream, _ := githubSessionBroker(t, nil)
	id, key := rig.NewSession(t, rig.Operator)
	// The launcher API test covers who can write these facts and how replacement
	// fences a launch. Here the real client must use these facts to open a socket.
	subject := google.MachineSubject(google.Identity{Account: tmuxFixtureAccount}, "fixture-daemon-key")
	if _, err := rig.Store.Pool.Exec(t.Context(), `update launcher_credentials c set
		operator=null, subject=$2, service=$3 from enrollments e where e.id=$1 and c.id=e.launcher_credential_id`,
		id, subject, tmuxFixtureService); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.Store.Pool.Exec(t.Context(), `update enrollments
		set kind='tmux', operator=null, subject=$2, claim='legion-test-test-1-tester',
			runtime_id='legion-test-test-1-tester', launch_generation=1 where id=$1`, id, subject); err != nil {
		t.Fatal(err)
	}
	keyDir := writeKeyDir(t, key, id)
	noKey := t.TempDir()
	if err := os.WriteFile(filepath.Join(noKey, enrollmentFile), []byte(id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused := func(keys string) {
		t.Helper()
		dir := githubSessionTestDir(t)
		cmd, ready, stop, _ := startGitHubSessionWithTarget(t, rig.URL, keys, dir, githubSessionAlias, "")
		defer stop.Close()
		assertGitHubSessionRefused(t, cmd, ready, 1)
		if _, err := os.Lstat(filepath.Join(dir, githubSessionSocket)); !os.IsNotExist(err) {
			t.Fatalf("refused launch left a GitHub socket: %v", err)
		}
	}
	refused(keyDir) // The daemon has not authorized a step.
	if _, err := rig.Store.Pool.Exec(t.Context(), `insert into github_role_steps (enrollment_id, step, role, active)
		values ($1,'test-delivery','tester',true)`, id); err != nil {
		t.Fatal(err)
	}
	refused(noKey) // Even an active enrollment id alone is not a credential.

	dir := githubSessionTestDir(t)
	cmd, ready, stop, diagnostics := startGitHubSessionWithTarget(t, rig.URL, keyDir, dir, githubSessionAlias, "")
	defer stop.Close()
	if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
		_ = cmd.Wait()
		t.Fatalf("authorized launch did not signal socket readiness: %q %v: %s", line, err, diagnostics)
	}
	client := socketGitHubSessionClient(dir)
	t.Cleanup(client.CloseIdleConnections)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://api.github.com"+pilotPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(hosts), "oauth_token: ")
	if !ok {
		t.Fatal("socket did not publish its local authorization sentinel")
	}
	req.Header.Set("Authorization", "token "+strings.TrimSpace(after))
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || len(upstream.Requests()) != 1 {
		t.Fatalf("proxied read: HTTP %d, %d requests at the stand", res.StatusCode, len(upstream.Requests()))
	}
	if err := stop.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("close launch socket: %v: %s", err, diagnostics)
	}
	if _, err := os.Lstat(filepath.Join(dir, githubSessionSocket)); !os.IsNotExist(err) {
		t.Fatalf("ended launch left a GitHub socket: %v", err)
	}
	if _, err := rig.Store.Pool.Exec(t.Context(), `update github_role_steps set active=false where enrollment_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	refused(keyDir)
}
