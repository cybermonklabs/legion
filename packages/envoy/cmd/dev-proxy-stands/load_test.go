// packages/envoy/cmd/dev-proxy-stands/load_test.go
// The load driver takes the proxy URL, with the grant's proxy password in it, and the bearer each
// request carries from files, and refuses both as arguments, which every process of the pod reads
// in /proc/<pid>/cmdline.
package main

import (
	"context"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFile writes text to a file of its own under dir and answers its path.
func writeFile(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The proxy password and the placeholder the tests hand the driver, which no refusal may repeat.
const (
	fixturePassword    = "proxy-password-not-a-secret"
	fixturePlaceholder = "the-placeholder"
)

// fixtureProxy is the proxy URL at addr with the grant's user and fixturePassword in it, as
// airlock-check.sh's proxy_for writes one.
func fixtureProxy(addr string) string {
	return (&url.URL{Scheme: "http", User: url.UserPassword("agent-secrets", fixturePassword), Host: addr}).String()
}

// TestTheLoadDriverRefusesACredentialInItsArguments: --proxy and --header, which took the proxy
// password and the placeholder as arguments, are refused by name in each spelling and point at
// the file flag, without the value in the refusal; a file that holds nothing and a CONNECT mode
// with no proxy are usage errors too.
func TestTheLoadDriverRefusesACredentialInItsArguments(t *testing.T) {
	dir := t.TempDir()
	proxyFile := writeFile(t, dir, "proxy", fixtureProxy("127.0.0.1:1")+"\n")
	empty := writeFile(t, dir, "empty", "\n")
	for name, tc := range map[string]struct {
		args []string
		says string
	}{
		"the proxy as an argument":          {[]string{"load", "gap", "--proxy", fixtureProxy("127.0.0.1:1")}, "--proxy is refused"},
		"the proxy as an argument, with =":  {[]string{"load", "load", "-proxy=" + fixtureProxy("127.0.0.1:1")}, "--proxy-file"},
		"the header as an argument":         {[]string{"load", "upgrade", "--proxy-file", proxyFile, "--header", fixturePlaceholder}, "--header is refused"},
		"the header as an argument, with =": {[]string{"load", "upload", "--proxy-file", proxyFile, "--header=" + fixturePlaceholder}, "--header-file"},
		"a proxy file that holds nothing":   {[]string{"load", "gap", "--proxy-file", empty}, "which holds nothing"},
		"a header file that holds nothing":  {[]string{"load", "gap", "--proxy-file", proxyFile, "--header-file", empty}, "which holds nothing"},
		"a CONNECT mode with no proxy":      {[]string{"load", "gap", "--host", "s.airlock.test"}, "needs the proxy in --proxy-file"},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr strings.Builder
			if code := run(context.Background(), tc.args, io.Discard, &stderr); code != exitUsageError {
				t.Fatalf("dev-airlock-stands %v exited %d; want %d. stderr: %s", tc.args, code, exitUsageError, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.says) {
				t.Errorf("the refusal reads %q; want it to say %q", stderr.String(), tc.says)
			}
			for _, credential := range []string{fixturePassword, fixturePlaceholder} {
				if strings.Contains(stderr.String(), credential) {
					t.Errorf("the refusal repeats the credential %q: %s", credential, stderr.String())
				}
			}
		})
	}
}

// TestTheLoadDriverNamesAnUnreadableProxyURLWithoutItsPassword: a proxy URL the driver cannot parse
// is reported by the flag it came from, never by its text, which holds the grant's proxy password.
func TestTheLoadDriverNamesAnUnreadableProxyURLWithoutItsPassword(t *testing.T) {
	dir := t.TempDir()
	// A host whose bracket is never closed, which url.Parse refuses; the URL holds the password.
	proxyFile := writeFile(t, dir, "proxy", fixtureProxy("[::1")+"\n")
	var stdout, stderr strings.Builder
	if code := run(context.Background(), []string{"load", "gap", "--proxy-file", proxyFile, "--host", "example.com"}, &stdout, &stderr); code != 0 {
		t.Fatalf("dev-airlock-stands load gap exited %d; stderr: %s", code, stderr.String())
	}
	var result struct{ Error string }
	if err := json.Unmarshal([]byte(stdout.String()), &result); err != nil || !strings.Contains(result.Error, "--proxy-file") {
		t.Fatalf("load gap answered %q (%v); want an error naming --proxy-file", stdout.String(), err)
	}
	if strings.Contains(stdout.String()+stderr.String(), fixturePassword) {
		t.Errorf("the error repeats the proxy password: %s%s", stdout.String(), stderr.String())
	}
}
