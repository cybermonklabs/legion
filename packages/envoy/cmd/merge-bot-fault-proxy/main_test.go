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

	"github.com/sjawhar/envoy/clock"
)

func TestSetMergeableNullChangesOnlyTheTopLevelValue(t *testing.T) {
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
	for _, body := range []string{`[1]`, `"mergeable"`, `{"mergeable":`, ``} {
		if got, _, err := setMergeableNull([]byte(body)); err == nil {
			t.Errorf("setMergeableNull(%q) = %q, want an error", body, got)
		}
	}
}

func TestClassifyReadsOnlyAPullRequestReadAndItsMergeCall(t *testing.T) {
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
	dir := t.TempDir()
	upstream, err := newAuthority([]string{"api.github.com"}, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	made, err := openAuthority(dir, []string{"api.github.com"}, upstream.certPEM, clock.Real())
	if err != nil {
		t.Fatal(err)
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
	again, err := openAuthority(dir, []string{"api.github.com"}, nil, clock.Real())
	if err != nil || !bytes.Equal(again.cert.Raw, made.cert.Raw) {
		t.Fatalf("a second start made another root (%v): a restart must keep the root the worker trusts", err)
	}
	leaf, err := again.leaf("api.github.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{DNSName: "api.github.com", Roots: made.pool()}); err != nil {
		t.Fatalf("a leaf of the kept root does not verify: %v", err)
	}
	other, err := again.leaf("github.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Leaf.Verify(x509.VerifyOptions{DNSName: "github.com", Roots: made.pool()}); err == nil {
		t.Fatal("a leaf for a host the root does not name verifies: the root's name constraints are missing")
	}
	half := t.TempDir()
	if err := os.WriteFile(filepath.Join(half, caCertFile), made.certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openAuthority(half, []string{"api.github.com"}, nil, clock.Real()); err == nil {
		t.Fatal("a CA directory with the certificate alone was read")
	}
}

func TestRunServesTheControlListenerAndRefusesBadFlags(t *testing.T) {
	var stderr bytes.Buffer
	if code := run(t.Context(), []string{"--listen", "127.0.0.1:0"}, io.Discard, &stderr, nil); code != 2 || !strings.Contains(stderr.String(), "--ca-dir is required") {
		t.Fatalf("a run without --ca-dir exited %d and wrote %q", code, stderr.String())
	}
	stderr.Reset()
	if code := run(t.Context(), []string{"--ca-dir", t.TempDir(), "--upstream-proxy", "http://airlock:3128"}, io.Discard, &stderr, nil); code != 2 ||
		!strings.Contains(stderr.String(), "--upstream-proxy needs --upstream-ca") {
		t.Fatalf("a run with an upstream proxy and no CA exited %d and wrote %q", code, stderr.String())
	}
	dir := t.TempDir()
	upstream, err := newAuthority([]string{"api.github.com"}, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	upstreamCA := filepath.Join(t.TempDir(), "broker-ca.pem")
	if err := os.WriteFile(upstreamCA, upstream.certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	addresses := make(chan [2]string, 1)
	exited := make(chan int, 1)
	go func() {
		exited <- run(ctx, []string{"--ca-dir", dir, "--listen", "127.0.0.1:0", "--control", "127.0.0.1:0",
			"--upstream-proxy", "http://airlock.example:3128", "--upstream-ca", upstreamCA}, io.Discard, io.Discard,
			func(proxyAddr, controlAddr string) { addresses <- [2]string{proxyAddr, controlAddr} })
	}()
	var listening [2]string
	select {
	case listening = <-addresses:
	case code := <-exited:
		t.Fatalf("run exited %d before it listened", code)
	}
	resp, err := http.Get("http://" + listening[1] + "/ca.pem")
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
	resp, err = http.Get("http://" + listening[0] + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("a plain request to the proxy answered %d, want 405: the proxy answers CONNECT alone", resp.StatusCode)
	}
	stop()
	if code := <-exited; code != 0 {
		t.Fatalf("run exited %d after its context ended", code)
	}
}
