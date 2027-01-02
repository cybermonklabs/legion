//go:build linux

package main

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

const (
	pilotRepo         = "example-org/example-repo"
	pilotPath         = "/repos/" + pilotRepo
	pilotReadProfile  = "PILOT_READ"
	pilotWriteProfile = "PILOT_WRITE_CONTROL"
	pilotDirectToken  = "ghp_synthetic_writer_test_only"
	pilotSignedHost   = "logs.actions.githubusercontent.com"
	pilotWritePath    = pilotPath + "/statuses/" + proxyrulestest.GitHubCommitSHA
)

func TestGitHubSessionStockCLI(t *testing.T) {
	var binaries []string
	if root := os.Getenv("TEST_SRCDIR"); root != "" || githubSessionBazelFixture() {
		paths := filepath.SplitList(os.Getenv("GH_PILOT_TEST_RUNFILES"))
		if root == "" || len(paths) != 2 {
			t.Fatal("Bazel must supply TEST_SRCDIR and both stock gh runfiles in GH_PILOT_TEST_RUNFILES")
		}
		for _, path := range paths {
			if path = filepath.FromSlash(path); !filepath.IsLocal(path) {
				t.Fatalf("stock gh runfile %q is not relative to TEST_SRCDIR", path)
			}
			binaries = append(binaries, filepath.Join(root, path))
		}
	} else {
		binaries = filepath.SplitList(os.Getenv("GH_PILOT_TEST_BIN"))
		if len(binaries) == 0 {
			t.Skip("set GH_PILOT_TEST_BIN to the absolute paths of the stock GitHub CLI binaries")
		}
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
		t.Fatalf("stock gh versions missing: %v", wantVersions)
	}
}

func testGitHubSessionStockCLI(t *testing.T, gh string) {
	stand := newGitHubSessionStand(t, nil)
	rig, upstream, caFile := stand.rig, stand.upstream, stand.ca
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
			"GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_TELEMETRY=false", "HTTPS_PROXY=" + trap.URL, "NO_PROXY="}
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
	writePlaceholder := writeGrant.airlock.Names[pilotWriteProfile].Value
	if writePlaceholder == "" || writePlaceholder == writeGrant.airlock.ProxyPassword {
		t.Fatal("the write grant must supply separate application and proxy credentials")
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
		{"separate Airlock grant", "https://api.github.com", writePlaceholder, writeTransport},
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
	readPlaceholder := readGrant.airlock.Names[pilotReadProfile].Value
	if readPlaceholder == "" || readPlaceholder == readGrant.airlock.ProxyPassword {
		t.Fatal("the read grant must supply separate application and proxy credentials")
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
		r.Header.Set("Authorization", "Bearer "+readPlaceholder)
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
	for _, token := range []string{pilotDirectToken, writePlaceholder} {
		if status, _, err := probe(token, http.MethodGet, pilotPath); status != http.StatusForbidden || err == nil {
			t.Fatalf("wrong-token read: HTTP %d, want 403 and nonzero CLI exit (got %v)", status, err)
		}
	}
	for _, token := range []string{"", pilotDirectToken, writePlaceholder} {
		status, headers, err := probe(token, http.MethodPost, pilotWritePath)
		if status != http.StatusMethodNotAllowed || headers.Get("Allow") != "GET, HEAD" || err == nil {
			t.Fatalf("pilot write: HTTP %d, want local 405 with Allow: GET, HEAD and nonzero CLI exit (got %v)", status, err)
		}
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
