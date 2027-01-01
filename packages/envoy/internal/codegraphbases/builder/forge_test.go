package builder

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	forgeFixtureID          = int64(1800000202)
	forgeFixtureCommit      = "0123456789abcdef0123456789abcdef01234567"
	forgeFixtureName        = "github.com/Example/New-Name"
	forgeFixturePlaceholder = "agent-secrets-placeholder-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	forgeFixtureJSON        = `{"id":1800000202,"full_name":"Example/New-Name","private":true,"clone_url":"https://other.invalid/unused"}`
)

type forgeTestTransport func(*http.Request) (*http.Response, error)

func (f forgeTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestLookupSourceRecordsOnlyTheSealedIDAndResolvedBinding(t *testing.T) {
	t.Parallel()
	calls := 0
	transport := forgeTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodGet || req.URL.String() != "https://api.github.com/repositories/1800000202" {
			t.Fatalf("source lookup requested %s %s", req.Method, req.URL)
		}
		if req.Header.Get("Accept") != "application/vnd.github+json" || req.Header.Get("Authorization") != "" {
			t.Fatal("public source lookup sent the wrong headers")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(forgeFixtureJSON))}, nil
	})
	resolution, err := lookupSource(t.Context(), transport, "", forgeFixtureID, forgeFixtureCommit)
	if err != nil || calls != 1 {
		t.Fatalf("source lookup returned %v with %d requests", err, calls)
	}
	assertForgeBinding(t, resolution)
}

func TestLookupSourceRejectsInvalidForgeAnswers(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"redirect", http.StatusMovedPermanently, forgeFixturePlaceholder, "redirect (HTTP 301)"},
		{"forbidden", http.StatusForbidden, forgeFixturePlaceholder, "HTTP 403"},
		{"wrong ID", http.StatusOK, `{"id":1800000203,"full_name":"Example/New-Name"}`, "different repository ID"},
		{"missing ID", http.StatusOK, `{"full_name":"Example/New-Name"}`, "different repository ID"},
		{"bad name", http.StatusOK, `{"id":1800000202,"full_name":"Example/../source"}`, "invalid full_name"},
		{"malformed", http.StatusOK, `{"id":"` + forgeFixturePlaceholder + `"}`, "malformed JSON"},
		{"trailing JSON", http.StatusOK, forgeFixtureJSON + `{}`, "malformed JSON"},
		{"oversize", http.StatusOK, forgeFixtureJSON + strings.Repeat(" ", 256<<10), "exceeds 262144 bytes"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			transport := forgeTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.Path != "/repositories/1800000202" || calls != 1 {
					t.Fatalf("unexpected source lookup request: %s %s", req.Method, req.URL)
				}
				return &http.Response{
					StatusCode: test.status,
					Header:     http.Header{"Location": {"https://api.github.com/repos/other/repo"}},
					Body:       io.NopCloser(strings.NewReader(test.body)),
				}, nil
			})
			resolution, err := lookupSource(t.Context(), transport, forgeFixturePlaceholder, forgeFixtureID, forgeFixtureCommit)
			if calls != 1 || resolution != (SourceResolution{}) || err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), forgeFixturePlaceholder) {
				t.Fatalf("source lookup returned %+v, %v with %d requests, want safe error containing %q", resolution, err, calls, test.want)
			}
		})
	}
}

func TestResolveSourceUsesScopedBrokerChildAndAirlock(t *testing.T) {
	for _, test := range []struct {
		name        string
		status      int
		body        string
		wantFailure string
	}{
		{"renamed", http.StatusOK, forgeFixtureJSON, ""},
		{"forbidden", http.StatusForbidden, forgeFixturePlaceholder, "HTTP 403"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			origin, proxyURL, ca := forgeTestAirlock(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				if req.TLS == nil || req.TLS.ServerName != "api.github.com" || req.Host != "api.github.com" || req.Method != http.MethodGet || req.RequestURI != "/repositories/1800000202" {
					t.Error("the broker child did not send the exact GitHub repository lookup")
				}
				if req.Header.Get("Authorization") != "Bearer "+forgeFixturePlaceholder {
					t.Error("the broker child did not authorize with the released placeholder")
				}
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer origin.CloseClientConnections()
			bin := t.TempDir()
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf(`#!/bin/sh
set -eu
[ "$AGENT_SECRETS_URL" = 'https://broker.invalid' ]
[ "${GITHUB_CODEGRAPH_BASES_READ+x}${GH_TOKEN+x}${HTTPS_PROXY+x}" = '' ]
[ "$#" -eq 13 ]
[ "$1 $2 $3 $4" = 'GITHUB_CODEGRAPH_BASES_READ --target example/old-name --reason' ]
[ -n "$5" ]
[ "$6 $7 $8" = '--wait 0s --' ]
shift 8
[ "$1" = %q ]
[ "$2 $3 $4 $5" = 'build resolve-source 1800000202 0123456789abcdef0123456789abcdef01234567' ]
FORGE_TEST_CHILD=1 GITHUB_CODEGRAPH_BASES_READ=%q HTTPS_PROXY=%q SSL_CERT_FILE=%q exec "$1" -test.run='^TestForgeBrokerLookupChild$' -- "$4" "$5"
`, self, forgeFixturePlaceholder, proxyURL, ca)
			if err := os.WriteFile(filepath.Join(bin, "agent-secrets"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("GITHUB_CODEGRAPH_BASES_READ", "synthetic-ambient-token")
			t.Setenv("GH_TOKEN", "synthetic-ambient-token")
			t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
			t.Setenv("NO_PROXY", "")
			resolution, err := ResolveSource(t.Context(), SourceInputs{
				Repo: "github.com/example/old-name", RepositoryID: forgeFixtureID, Commit: forgeFixtureCommit,
				BrokerURL: "https://broker.invalid",
			})
			if n := calls.Load(); n != 1 {
				t.Fatalf("the broker child sent %d lookups, want one (resolve returned %v)", n, err)
			}
			if test.wantFailure != "" {
				if resolution != (SourceResolution{}) || err == nil || !strings.Contains(err.Error(), test.wantFailure) || strings.Contains(err.Error(), forgeFixturePlaceholder) {
					t.Fatalf("broker lookup returned %+v, %v, want safe error containing %q", resolution, err, test.wantFailure)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertForgeBinding(t, resolution)
		})
	}
}

// Ruling 213 item 6: on the direct route the Job resolves the repository ID before it fetches
// the default branch, when no commit is known yet. ResolveSource then binds the sealed ID to its
// current name with no commit, through the public lookup and through the scoped broker child,
// whose command line carries no commit. A lookup that answers another repository ID still fails.
//
// Not parallel: the test replaces http.DefaultTransport and sets PATH and broker variables in the
// process environment.
func TestResolveSourceWithoutACommitKeepsTheRepositoryIDBinding(t *testing.T) {
	want := SourceResolution{RepositoryID: forgeFixtureID, ResolvedName: forgeFixtureName, ResolvedRepositoryID: forgeFixtureID}
	for _, test := range []struct {
		name, body, wantFailure string
	}{
		{name: "renamed", body: forgeFixtureJSON},
		{name: "wrong ID", body: `{"id":1800000203,"full_name":"Example/New-Name"}`, wantFailure: "different repository ID"},
	} {
		t.Run("public "+test.name, func(t *testing.T) {
			base := http.DefaultTransport
			var calls atomic.Int32
			http.DefaultTransport = forgeTestTransport(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				if req.URL.String() != "https://api.github.com/repositories/"+strconv.FormatInt(forgeFixtureID, 10) {
					return nil, fmt.Errorf("unexpected source lookup %s", req.URL)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(test.body))}, nil
			})
			t.Cleanup(func() { http.DefaultTransport = base })
			resolution, err := ResolveSource(t.Context(), SourceInputs{Repo: "github.com/example/old-name", RepositoryID: forgeFixtureID})
			if calls.Load() != 1 {
				t.Fatalf("ResolveSource sent %d lookups, want one (returned %+v, %v)", calls.Load(), resolution, err)
			}
			if test.wantFailure != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantFailure) || resolution != (SourceResolution{}) {
					t.Fatalf("ResolveSource = %+v, %v; want an error containing %q", resolution, err, test.wantFailure)
				}
				return
			}
			if err != nil || resolution != want {
				t.Fatalf("ResolveSource = %+v, %v; want %+v", resolution, err, want)
			}
		})
	}
	t.Run("broker", func(t *testing.T) {
		var calls atomic.Int32
		origin, proxyURL, ca := forgeTestAirlock(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			calls.Add(1)
			if req.RequestURI != "/repositories/"+strconv.FormatInt(forgeFixtureID, 10) {
				t.Error("the broker child did not send the exact GitHub repository lookup")
			}
			_, _ = io.WriteString(w, forgeFixtureJSON)
		}))
		defer origin.CloseClientConnections()
		bin := t.TempDir()
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf(`#!/bin/sh
set -eu
[ "$#" -eq 12 ]
[ "$1 $2 $3 $4" = 'GITHUB_CODEGRAPH_BASES_READ --target example/old-name --reason' ]
shift 8
[ "$1" = %q ]
[ "$2 $3 $4" = 'build resolve-source %d' ]
FORGE_TEST_CHILD=1 GITHUB_CODEGRAPH_BASES_READ=%q HTTPS_PROXY=%q SSL_CERT_FILE=%q exec "$1" -test.run='^TestForgeBrokerLookupChild$' -- "$4" ''
`, self, forgeFixtureID, forgeFixturePlaceholder, proxyURL, ca)
		if err := os.WriteFile(filepath.Join(bin, "agent-secrets"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("GITHUB_CODEGRAPH_BASES_READ", "")
		t.Setenv("HTTPS_PROXY", "")
		t.Setenv("NO_PROXY", "")
		resolution, err := ResolveSource(t.Context(), SourceInputs{
			Repo: "github.com/example/old-name", RepositoryID: forgeFixtureID, BrokerURL: "https://broker.invalid",
		})
		if err != nil || calls.Load() != 1 || resolution != want {
			t.Fatalf("broker ResolveSource = %+v, %v with %d lookups; want %+v from one lookup", resolution, err, calls.Load(), want)
		}
	})
}

func TestForgeBrokerLookupChild(t *testing.T) {
	if os.Getenv("FORGE_TEST_CHILD") != "1" {
		return
	}
	id, err := strconv.ParseInt(os.Args[len(os.Args)-2], 10, 64)
	if err != nil {
		os.Exit(2)
	}
	if err := ResolveSourceInBroker(context.Background(), id, os.Args[len(os.Args)-1], os.Stdout); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func assertForgeBinding(t *testing.T, resolution SourceResolution) {
	t.Helper()
	if want := (SourceResolution{RepositoryID: forgeFixtureID, ResolvedName: forgeFixtureName, ResolvedRepositoryID: forgeFixtureID, Commit: forgeFixtureCommit}); resolution != want {
		t.Fatalf("source resolution = %+v, want %+v", resolution, want)
	}
	data, err := json.Marshal(resolution)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"repositoryId": "1800000202", "resolvedName": `"github.com/Example/New-Name"`,
		"resolvedRepositoryId": "1800000202", "commit": `"0123456789abcdef0123456789abcdef01234567"`,
	}
	if !maps.EqualFunc(fields, want, func(field json.RawMessage, expected string) bool { return string(field) == expected }) {
		t.Fatalf("source resolution JSON = %s, want exactly %v", data, want)
	}
}

func forgeTestAirlock(t *testing.T, serve http.Handler) (origin *httptest.Server, proxyURL, ca string) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		DNSNames: []string{"api.github.com"}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	ca = filepath.Join(t.TempDir(), "airlock.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	origin = httptest.NewUnstartedServer(serve)
	origin.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	origin.StartTLS()
	t.Cleanup(origin.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodConnect || req.Host != "api.github.com:443" {
			t.Error("the broker child did not CONNECT to api.github.com:443")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		remote, err := net.DialTimeout("tcp", origin.Listener.Addr().String(), time.Second)
		if err != nil {
			t.Errorf("dial loopback forge: %v", err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer remote.Close()
		client, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack loopback proxy: %v", err)
			return
		}
		defer client.Close()
		if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			t.Errorf("write CONNECT response: %v", err)
			return
		}
		go func() {
			_, _ = io.Copy(remote, buffered)
			_ = remote.Close()
		}()
		_, _ = io.Copy(client, remote)
	}))
	t.Cleanup(proxy.Close)
	return origin, proxy.URL, ca
}
