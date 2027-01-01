package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const echoedCredential = "echoed-credential"

func requireRedactedEcho(t *testing.T, err error, echoes int32, credentials ...string) {
	t.Helper()
	if echoes == 0 || err == nil || !strings.Contains(err.Error(), echoedCredential) {
		t.Fatalf("read error = %v after %d echoing answers; want the upstream's text in it", err, echoes)
	}
	for _, credential := range credentials {
		if strings.Contains(err.Error(), credential) {
			t.Errorf("read error carries the credential %q: %v", credential, err)
		}
	}
}

func TestCodegraphAppReadErrorsCarryNoInstallationToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ read, path string }{
		{"repository", "/repos/example/sandbox"},
		{"branch", "/repos/example/sandbox/git/ref/heads/main"},
		{"lag", "/repos/example/sandbox/activity"},
	} {
		t.Run(row.read, func(t *testing.T) {
			t.Parallel()
			rig := newAirlockRig(t)
			tokens := func(context.Context, string, string) (string, int64, time.Time, error) {
				return rig.token, 7, time.Now().Add(time.Hour), nil
			}
			var echoes atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case row.path:
					echoes.Add(1)
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{"message": echoedCredential + " " + r.Header.Get("Authorization")})
				case "/repos/example/sandbox":
					fmt.Fprintf(w, `{"id":%d,"full_name":"example/sandbox","private":true,"default_branch":"main"}`, airlockTestRepoID)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(api.Close)
			backend := rig.appBackend(t, tokens)
			reader, err := githubapp.NewRepositoryReader(api.URL, tokens)
			if err != nil {
				t.Fatal(err)
			}
			backend.github, backend.githubURL = reader, api.URL
			source := airlockSource(airlockTestListed, airlockTestRepoID)
			if row.read == "lag" {
				_, err = backend.readLag(t.Context(), source, rig.parent, airlockLagAt)
			} else {
				_, err = backend.Head(t.Context(), source)
			}
			requireRedactedEcho(t, err, echoes.Load(), rig.token)
		})
	}
}

func TestCodegraphAirlockReadErrorsCarryNoGrantCredential(t *testing.T) {
	t.Parallel()
	for _, read := range []string{"head", "lag", "bundle"} {
		t.Run(read, func(t *testing.T) {
			t.Parallel()
			rig := newAirlockRig(t)
			var refusals atomic.Int32
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				refusals.Add(1)
				w.Header().Set("Cipher-Proxy-Code", echoedCredential+" "+rig.password+" "+rig.placeholder)
				w.WriteHeader(http.StatusProxyAuthRequired)
			}))
			t.Cleanup(proxy.Close)
			settings := rig.settings(t)
			settings["DISPATCH_BROKER_PROXY_URL"] = proxy.URL
			backend := rig.backend(t, settings)
			source := airlockSource(airlockTestListed, airlockTestRepoID)
			var err error
			switch read {
			case "head":
				_, err = backend.Head(t.Context(), source)
			case "lag":
				_, err = backend.readLag(t.Context(), source, rig.parent, airlockLagAt)
			case "bundle":
				request := codegraphsched.JobRequest{
					Kind: codegraphsched.KindFull, Name: "cgb-full-sandbox", RunID: bundleFixtureRun, ChainID: "sandbox-chain", Attempt: 1,
					Source: source, Target: rig.pinned, Engine: codegraphsched.Engine{Hash: strings.Repeat("1", 64)},
				}
				request.Bundle = &codegraphsched.SourceBundle{Bucket: backend.config.sourceBundleBucket, Object: codegraphsched.SourceBundleObjectName(request)}
				_, err = backend.PrepareBundle(t.Context(), request, nil)
			}
			requireRedactedEcho(t, err, refusals.Load(), rig.password, rig.placeholder)
		})
	}
}
