//go:build unix

package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

var ghReleaseArchiveRewrite = regexp.MustCompile(`^(/[^/]+/[^/]+/)legacy\.`)

func TestGitHubSessionRelaysOnlyTheArchiveAndAssetRedirectsItRecognizes(t *testing.T) {
	t.Parallel()
	const (
		apiHost      = "api.github.com"
		archiveHost  = "codeload.github.com"
		marker       = "fixture-marker"
		proxyToken   = "fixture-proxy"
		downloadBody = "fixture download bytes"
		tarball      = "/repos/example-org/widgets/tarball/main"
		zipball      = "/repos/example-org/widgets/zipball/main"
		tarPath      = "/example-org/widgets/legacy.tar.gz/refs/heads/main"
		zipPath      = "/example-org/widgets/legacy.zip/refs/heads/main"
		signed       = "?token=fixture-archive-token"
		asset        = "/repos/example-org/widgets/releases/assets/42"
		objectsHost  = "objects.githubusercontent.com"
		assetsHost   = "release-assets.githubusercontent.com"
		objectPath   = "/github-production-release-asset-2e65be/1296269/fixture-asset"
		assetSigned  = "?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=fixture"
	)
	for _, row := range []struct {
		name, method, source, location, host string
		release                              bool
		want                                 string
	}{
		{name: "tarball", source: tarball, location: "https://" + archiveHost + tarPath, want: tarPath},
		{name: "signed tarball", source: tarball, location: "https://" + archiveHost + tarPath + signed, want: tarPath + signed},
		{name: "zipball", source: zipball, location: "https://" + archiveHost + zipPath, want: zipPath},
		{name: "signed zipball", source: zipball, location: "https://" + archiveHost + zipPath + signed, want: zipPath + signed},
		{name: "default branch", source: "/repos/example-org/widgets/tarball", location: "https://" + archiveHost + tarPath + signed, want: tarPath + signed},
		{name: "repository named in another case", source: "/repos/Example-Org/Widgets/tarball/main", location: "https://" + archiveHost + tarPath + signed, want: tarPath + signed},
		{name: "renamed repository by id", source: "/repositories/1296269/tarball/main", location: "https://" + archiveHost + tarPath + signed, want: tarPath + signed},
		{name: "head", method: http.MethodHead, source: tarball, location: "https://" + archiveHost + tarPath + signed, want: tarPath + signed},
		{name: "release tarball", source: "/repos/example-org/widgets/tarball/v1", location: "https://" + archiveHost + "/example-org/widgets/legacy.tar.gz/refs/tags/v1" + signed,
			release: true, want: "/example-org/widgets/tar.gz/refs/tags/v1" + signed},
		{name: "release zipball", source: "/repos/example-org/widgets/zipball/v1", location: "https://" + archiveHost + "/example-org/widgets/legacy.zip/refs/tags/v1",
			release: true, want: "/example-org/widgets/zip/refs/tags/v1"},
		{name: "lookalike parent host", source: tarball, location: "https://codeload.github.com.evil.example" + tarPath + signed},
		{name: "lookalike subdomain", source: tarball, location: "https://mirror.codeload.github.com" + tarPath + signed},
		{name: "unrelated host", source: tarball, location: "https://evil.example" + tarPath + signed},
		{name: "non-archive endpoint", source: "/repos/example-org/widgets/contents/README.md", location: "https://" + archiveHost + tarPath + signed},
		{name: "other repository", source: tarball, location: "https://" + archiveHost + "/example-org/gadgets/legacy.tar.gz/refs/heads/main" + signed},
		{name: "other owner", source: tarball, location: "https://" + archiveHost + "/other-org/widgets/legacy.tar.gz/refs/heads/main" + signed},
		{name: "other archive format", source: tarball, location: "https://" + archiveHost + zipPath + signed},
		{name: "archive without a ref", source: tarball, location: "https://" + archiveHost + "/example-org/widgets/legacy.tar.gz" + signed},
		{name: "repository id that is no number", source: "/repositories/widgets/tarball/main", location: "https://" + archiveHost + tarPath + signed},
		{name: "post", method: http.MethodPost, source: tarball, location: "https://" + archiveHost + tarPath + signed},
		{name: "http", source: tarball, location: "http://" + archiveHost + tarPath + signed},
		{name: "userinfo", source: tarball, location: "https://user:pass@" + archiveHost + tarPath + signed},
		{name: "explicit port", source: tarball, location: "https://" + archiveHost + ":443" + tarPath + signed},
		{name: "fragment", source: tarball, location: "https://" + archiveHost + tarPath + signed + "#fragment"},
		{name: "objects release asset", source: asset, location: "https://" + objectsHost + objectPath + assetSigned, host: objectsHost, want: objectPath + assetSigned},
		{name: "release-assets release asset", source: asset, location: "https://" + assetsHost + objectPath + assetSigned, host: assetsHost, want: objectPath + assetSigned},
		{name: "unsigned release asset", source: asset, location: "https://" + objectsHost + objectPath},
		{name: "release asset lookalike parent host", source: asset, location: "https://objects.githubusercontent.com.evil.example" + objectPath + assetSigned},
		{name: "release asset lookalike subdomain", source: asset, location: "https://mirror.release-assets.githubusercontent.com" + objectPath + assetSigned},
		{name: "other githubusercontent host", source: asset, location: "https://raw.githubusercontent.com" + objectPath + assetSigned},
		{name: "release asset over http", source: asset, location: "http://" + objectsHost + objectPath + assetSigned},
		{name: "release asset with userinfo", source: asset, location: "https://user:pass@" + assetsHost + objectPath + assetSigned},
		{name: "release asset with an explicit port", source: asset, location: "https://" + assetsHost + ":443" + objectPath + assetSigned},
		{name: "release asset with a fragment", source: asset, location: "https://" + objectsHost + objectPath + assetSigned + "#fragment"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			method := row.method
			if method == "" {
				method = http.MethodGet
			}
			download := row.host
			if download == "" {
				download = archiveHost
			}
			upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{apiHost, archiveHost, objectsHost, assetsHost}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(upstream.Close)
			upstream.AnswerWith(func(w http.ResponseWriter, r *http.Request, _ proxyrulestest.Request) bool {
				switch {
				case r.Host == apiHost && r.Method == method && r.URL.Path == row.source:
					w.Header().Set("Location", row.location)
					w.WriteHeader(http.StatusFound)
				case r.Host == download:
					io.WriteString(w, downloadBody)
				default:
					http.NotFound(w, r)
				}
				return true
			})
			upstreamTransport := func(host string) *http.Transport {
				transport := &http.Transport{
					TLSClientConfig: &tls.Config{RootCAs: upstream.Authority().Pool()},
					DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
						if address != host+":443" {
							return nil, fmt.Errorf("unexpected upstream address %q on the transport for %s", address, host)
						}
						return (&net.Dialer{}).DialContext(ctx, network, upstream.Addr())
					},
				}
				t.Cleanup(transport.CloseIdleConnections)
				return transport
			}
			redirects := &githubSessionRedirects{urls: make(map[string]time.Time)}
			relay := httptest.NewServer(newGitHubSessionRelay(marker, proxyToken, false, false,
				upstreamTransport(apiHost), upstreamTransport(download), redirects, io.Discard, func() {}))
			t.Cleanup(relay.Close)
			dialRelay := func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, relay.Listener.Addr().String())
			}
			clientTransport := &http.Transport{DialContext: dialRelay, DialTLSContext: dialRelay}
			t.Cleanup(clientTransport.CloseIdleConnections)
			client := &http.Client{
				Transport: clientTransport,
				Timeout:   5 * time.Second,
				CheckRedirect: func(req *http.Request, via []*http.Request) error {
					if len(via) != 1 {
						return fmt.Errorf("unexpected redirect chain of %d requests", len(via))
					}
					if row.release {
						req.URL.Path = ghReleaseArchiveRewrite.ReplaceAllString(req.URL.Path, "$1")
					}
					return nil
				},
			}
			probe := func(address, authorization string) {
				t.Helper()
				before := len(upstream.Requests())
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
				if err != nil {
					t.Fatal(err)
				}
				if authorization != "" {
					req.Header.Set("Authorization", authorization)
				}
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if after := len(upstream.Requests()); res.StatusCode != http.StatusForbidden || after != before {
					t.Fatalf("GET %s with Authorization %q returned HTTP %d and sent %d upstream requests, want 403 and none", address, authorization, res.StatusCode, after-before)
				}
			}
			if row.want != "" {
				probe("https://"+download+row.want, "")
			}
			request, err := http.NewRequestWithContext(t.Context(), method, "https://"+apiHost+row.source, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+marker)
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			seen := upstream.Requests()
			if len(seen) == 0 {
				t.Fatalf("the API request did not reach upstream (HTTP %d)", response.StatusCode)
			}
			if api := seen[0]; api.Method != method || api.Host != apiHost || api.Path != row.source || api.Header.Get("Authorization") != "Bearer "+proxyToken {
				t.Fatalf("the API origin received %s %s%s, want the authenticated %s %s%s", api.Method, api.Host, api.Path, method, apiHost, row.source)
			}
			if row.want == "" {
				if response.StatusCode != http.StatusBadGateway || len(seen) != 1 {
					t.Fatalf("refused redirect returned HTTP %d with %d upstream requests, want 502 with the API request alone", response.StatusCode, len(seen))
				}
				probe(row.location, "")
				return
			}
			wantBody := downloadBody
			if method == http.MethodHead {
				wantBody = ""
			}
			if response.StatusCode != http.StatusOK || len(seen) != 2 || string(body) != wantBody {
				t.Fatalf("download returned HTTP %d with %d upstream requests and body %q, want 200 with two requests and body %q", response.StatusCode, len(seen), body, wantBody)
			}
			followed := seen[1]
			uri := followed.Path
			if followed.Query != "" {
				uri += "?" + followed.Query
			}
			if followed.Method != method || followed.Host != download || uri != row.want {
				t.Fatalf("download sent %s %s%s, want %s %s%s", followed.Method, followed.Host, uri, method, download, row.want)
			}
			for _, header := range []string{"Authorization", "Proxy-Authorization", "Cookie"} {
				if len(followed.Header.Values(header)) != 0 {
					t.Errorf("the download origin received %s", header)
				}
			}
			recorded := "https://" + download + row.want
			probe(recorded, "Bearer "+marker)
			probe(recorded, "token "+marker)
			probe(recorded, "token unrelated-fixture-credential")
			path, _, _ := strings.Cut(row.want, "?")
			probe("https://"+download+path+"?token=changed", "")
		})
	}
}
