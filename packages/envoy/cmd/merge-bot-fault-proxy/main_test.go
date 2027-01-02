package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestSetMergeableNullChangesOnlyTheTopLevelValue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		body, want, was string
	}{
		{`{"a":1, "mergeable" : true ,"b":{"mergeable":false}}`, `{"a":1, "mergeable" : null ,"b":{"mergeable":false}}`, "true"},
		{`{"mergeable":false}`, `{"mergeable":null}`, "false"},
		{"{\n  \"a\": [1, {\"mergeable\": true}],\n  \"mergeable\":\t\"x\"\n}", "{\n  \"a\": [1, {\"mergeable\": true}],\n  \"mergeable\":\tnull\n}", `"x"`},
		{`{"mergeable":null,"state":"open"}`, `{"mergeable":null,"state":"open"}`, "null"},
		{`{"a":1}`, `{"mergeable":null,"a":1}`, ""},
		{`{ }`, `{"mergeable":null }`, ""},
	} {
		got, was, err := setMergeableNull([]byte(c.body))
		if err != nil || string(got) != c.want || was != c.was {
			t.Errorf("setMergeableNull(%q) = %q, %q, %v; want %q, %q", c.body, got, was, err, c.want, c.was)
		}
	}
	for _, body := range []string{`[1]`, `"mergeable"`, `{"mergeable":`, ``, `{"mergeable":true`, `{"a":1,"mergeable":true} trailing`, `{"a":1}{"mergeable":true}`,
		`{"mergeable":true,"mergeable":false}`, `{"mergeable":true,"b":{},"mergeable":true}`} {
		if got, _, err := setMergeableNull([]byte(body)); err == nil {
			t.Errorf("setMergeableNull(%q) = %q, want an error", body, got)
		}
	}
}

func TestClassifyReadsOnlyAPullRequestReadAndItsMergeCall(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		method, path string
		want         call
	}{
		{http.MethodGet, "/repos/o/r/pulls/7", call{kind: callPullRead, repo: "o/r", number: 7}},
		{http.MethodPut, "/repos/o/r/pulls/7/merge", call{kind: callMerge, repo: "o/r", number: 7}},
		{http.MethodGet, "/repos/o/r/pulls/7/merge", call{}},
		{http.MethodPut, "/repos/o/r/pulls/7/merge-async", call{}},
		{http.MethodPatch, "/repos/o/r/pulls/7", call{}},
		{http.MethodGet, "/repos/o/r/pulls/07", call{}},
		{http.MethodGet, "/repos/o/r/pulls/%37", call{}},
		{http.MethodGet, "/repos/o/r%2Fx/pulls/7", call{}},
		{http.MethodGet, "/repos/%6F/r/pulls/7", call{}},
		{http.MethodGet, "/repos/o/r/pulls/7/", call{}},
		{http.MethodGet, "/repos/o/r/issues/7", call{}},
		{http.MethodGet, "/repos//r/pulls/7", call{}},
		{http.MethodPost, "/graphql", call{}},
	} {
		if got := classify(c.method, c.path); got != c.want {
			t.Errorf("classify(%s %s) = %+v, want %+v", c.method, c.path, got, c.want)
		}
	}
}

func TestACADirectoryKeepsItsRootAndWritesTheBrokerBundle(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "not", "made", "yet")
	upstream := mustAuthority(t)
	made, err := openAuthority(dir, []string{apiHost}, upstream.certPEM, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("the CA directory that did not exist is %v, %v; want a directory of mode 0700", info, err)
	}
	if info, err := os.Stat(filepath.Join(dir, caKeyFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the CA key file is %v, %v; want mode 0600", info, err)
	}
	bundle, err := os.ReadFile(filepath.Join(dir, caBundleFile))
	if err != nil {
		t.Fatal(err)
	}
	if want := append(append([]byte{}, made.certPEM...), upstream.certPEM...); !bytes.Equal(bundle, want) {
		t.Fatalf("the broker bundle is\n%s\nwant the proxy's CA and then the upstream proxy's", bundle)
	}
	again, err := openAuthority(dir, []string{apiHost}, nil, clock.Real())
	if err != nil || !bytes.Equal(again.cert.Raw, made.cert.Raw) {
		t.Fatalf("a second start made another root (%v): a restart must keep the root the worker trusts", err)
	}
	leaf, err := again.leaf(apiHost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{DNSName: apiHost, Roots: made.pool()}); err != nil {
		t.Fatalf("a leaf of the kept root does not verify: %v", err)
	}
	for _, host := range []string{"github.com", "uploads." + apiHost} {
		other, err := again.leaf(host)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := other.Leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: made.pool()}); err == nil {
			t.Fatalf("a leaf for %s verifies: the root's name constraints must permit %s alone", host, apiHost)
		}
	}
	half := t.TempDir()
	if err := os.WriteFile(filepath.Join(half, caCertFile), made.certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openAuthority(half, []string{apiHost}, nil, clock.Real()); err == nil {
		t.Fatal("a CA directory with the certificate alone was read")
	}
	late := clocktest.New(time.Now().Add(rootLifetime - leafLifetime + time.Minute))
	if _, err := openAuthority(dir, []string{apiHost}, nil, late); err == nil || !strings.Contains(err.Error(), "remove "+filepath.Join(dir, caCertFile)) {
		t.Fatalf("a kept root that ends within a leaf's life opened with %v; want an error that says which files to remove", err)
	}
	if _, err := openAuthority(dir, []string{apiHost, "uploads.github.com"}, nil, clock.Real()); err == nil || !strings.Contains(err.Error(), "remove") {
		t.Fatalf("a kept root for other hosts opened with %v; want an error that says which files to remove", err)
	}
}

func TestRunRefusesBadFlags(t *testing.T) {
	t.Parallel()
	upstreamCA := filepath.Join(t.TempDir(), "broker-ca.pem")
	if err := os.WriteFile(upstreamCA, mustAuthority(t).certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"--listen", "127.0.0.1:0", "--repos", scratchRepo}, "--ca-dir is required"},
		{[]string{"--ca-dir", t.TempDir()}, "--repos is required"},
		{[]string{"--ca-dir", t.TempDir(), "--repos", "merge-queue-spike"}, `"merge-queue-spike" is not owner/name`},
		{[]string{"--ca-dir", t.TempDir(), "--repos", scratchRepo, "--upstream-proxy", "http://airlock:3128"}, "--upstream-proxy needs --upstream-ca"},
		{[]string{"--ca-dir", t.TempDir(), "--repos", scratchRepo, "--upstream-proxy", "http://grant:s3cret-password@airlock:3128", "--upstream-ca", upstreamCA}, "no user"},
		{[]string{"--ca-dir", t.TempDir(), "--repos", scratchRepo, "--upstream-proxy", "http://airlock:3128/?token=s3cret-password", "--upstream-ca", upstreamCA}, "query"},
		{[]string{"--ca-dir", t.TempDir(), "--repos", scratchRepo, "--intercept-host", "example.com"}, "flag provided but not defined"},
	} {
		var stderr bytes.Buffer
		code := run(t.Context(), c.args, io.Discard, &stderr, nil)
		if code != 2 || !strings.Contains(stderr.String(), c.says) {
			t.Errorf("run %q exited %d and wrote %q; want 2 and %q", c.args, code, stderr.String(), c.says)
		}
		if strings.Contains(stderr.String(), "s3cret-password") {
			t.Errorf("run %q wrote the upstream proxy's secret to standard error: %q", c.args, stderr.String())
		}
	}
}

func TestRunServesTheControlListenerForItsRepositoriesAlone(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "ca")
	upstreamCA := filepath.Join(t.TempDir(), "broker-ca.pem")
	if err := os.WriteFile(upstreamCA, mustAuthority(t).certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	addresses := make(chan [2]string, 1)
	exited := make(chan int, 1)
	stdout := &lockedBuffer{}
	go func() {
		exited <- run(ctx, []string{"--ca-dir", dir, "--repos", scratchRepo, "--listen", "127.0.0.1:0", "--control", "127.0.0.1:0",
			"--upstream-proxy", "http://airlock.example:3128", "--upstream-ca", upstreamCA}, stdout, io.Discard,
			func(proxyAddr, controlAddr string) { addresses <- [2]string{proxyAddr, controlAddr} })
	}()
	var listening [2]string
	select {
	case listening = <-addresses:
	case code := <-exited:
		t.Fatalf("run exited %d before it listened", code)
	case <-time.After(time.Minute):
		t.Fatal("run did not listen within a minute")
	}
	control := "http://" + listening[1]
	resp, err := http.Get(control + "/ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	served, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	written, err := os.ReadFile(filepath.Join(dir, caCertFile))
	if err != nil || !bytes.Equal(served, written) {
		t.Fatalf("GET /ca.pem answered a certificate other than %s (%v)", filepath.Join(dir, caCertFile), err)
	}
	if block, _ := pem.Decode(served); block == nil || block.Type != "CERTIFICATE" {
		t.Fatalf("GET /ca.pem answered %q", served)
	}
	if _, err := os.Stat(filepath.Join(dir, caBundleFile)); err != nil {
		t.Fatalf("the run wrote no broker bundle: %v", err)
	}
	for _, c := range []struct {
		body   string
		status int
	}{
		{`{"kind":"unknown","repo":"cybermonklabs/legion","number":7}`, http.StatusForbidden},
		{`{"kind":"withhold","repo":"theorem-labs/agent-infra","number":7}`, http.StatusForbidden},
		{`{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":7}`, http.StatusCreated},
	} {
		resp, err := http.Post(control+"/switches", "application/json", strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		read, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.status {
			t.Fatalf("arming %s answered %d %s, want %d", c.body, resp.StatusCode, read, c.status)
		}
	}
	resp, err = http.Get(control + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz answered %v, %v", resp, err)
	}
	resp.Body.Close()
	resp, err = http.Get(control + "/log")
	if err != nil {
		t.Fatal(err)
	}
	logged, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp, err = http.Get("http://" + listening[0] + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("a plain request to the proxy answered %d, want 405: the proxy answers CONNECT alone", resp.StatusCode)
	}
	stop()
	if code := receive(t, "the run's exit", exited); code != 0 {
		t.Fatalf("run exited %d after its context ended", code)
	}
	if lines := linesOf(string(logged)); len(lines) != 1 || !strings.Contains(lines[0], `"event":"switch-armed"`) || !strings.Contains(lines[0], `"repo":"`+scratchRepo+`"`) {
		t.Fatalf("GET /log answered %q, want the one switch-armed line of %s", logged, scratchRepo)
	}
	if stdout.String() != string(logged) {
		t.Fatalf("standard output holds %q, and GET /log answered %q", stdout.String(), logged)
	}
}
