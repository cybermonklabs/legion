package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const sourcesFallbackExitHelper = "CODEGRAPH_BASES_SOURCES_FALLBACK_EXIT_HELPER"

func TestSourcesFallbackExit(t *testing.T) {
	const (
		central = "sources-exit-central"
		west    = "sources-exit-west"
		pair    = "us-central1=" + central + ",us-west1=" + west
		buckets = `{"us-central1":"` + central + `","us-west1":"` + west + `"}`
		engine  = "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
		baked   = `[{"repositoryId":123456789,"repo":"github.com/example/widget","defaultBranch":"trunk"}]`
	)
	const installedFormat = `{
  "store": %s,
  "repositories": [{"repositoryId":123456789,"repo":"github.com/example/widget","defaultBranch":"main"}],
  "listRevision": 1,
  "buckets": ` + buckets + `
}
`
	const refreshedFormat = `{"store":%s,"repositories":` + baked + `,"listRevision":2,"buckets":` + buckets + "}\n"
	const engineCommand = `#!/bin/sh
if [ "$#" -ne 2 ] || [ "$1" != base ] || [ "$2" != engine-id ]; then
    printf 'unexpected codegraph arguments: %s\n' "$*" >&2
    exit 64
fi
printf '%s\n' '{"engine":{},"hash":"` + engine + `"}'
`

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name             string
		bakedRevision    int
		malformedPrimary bool
		wantExit         int
		wantRevision     int
		wantSharedFormat string
		wantStderr       []string
	}{
		{
			name:             "refuses_conflicting_baked_list",
			bakedRevision:    1,
			wantExit:         1,
			wantRevision:     1,
			wantSharedFormat: installedFormat,
			wantStderr:       []string{"conflicting source lists at revision 1"},
		},
		{
			name:             "installs_verified_baked_list",
			bakedRevision:    2,
			wantExit:         0,
			wantRevision:     2,
			wantSharedFormat: refreshedFormat,
			wantStderr: []string{
				"read gs://" + central + "/v1/sources.json",
				"read gs://" + west + "/v1/sources.json",
				"fixture denied source-list read from " + central,
				"fixture denied source-list read from " + west,
			},
		},
		{
			name:             "refuses_malformed_regional_list",
			bakedRevision:    2,
			malformedPrimary: true,
			wantExit:         1,
			wantRevision:     1,
			wantSharedFormat: installedFormat,
			wantStderr:       []string{"read gs://" + west + "/v1/sources.json", "object integrity check failed", "source list requires revision"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			storeJSON, err := json.Marshal(filepath.Join(root, engine))
			if err != nil {
				t.Fatal(err)
			}
			sharedPath := filepath.Join(root, "shared.json")
			bakedPath := filepath.Join(root, "baked-sources.json")
			write := func(path, body string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), mode); err != nil {
					t.Fatal(err)
				}
			}
			write(sharedPath, fmt.Sprintf(installedFormat, storeJSON), 0600)
			write(bakedPath, fmt.Sprintf(`{"revision":%d,"sources":%s,"buckets":%s}`+"\n", tc.bakedRevision, baked, buckets), 0600)
			write(filepath.Join(root, "codegraph"), engineCommand, 0700)

			storagePaths := map[string]string{
				"/storage/v1/b/" + central + "/o/v1/sources.json": central,
				"/storage/v1/b/" + west + "/o/v1/sources.json":    west,
			}
			var mu sync.Mutex
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/computeMetadata/v1/instance/zone" {
					w.Header().Set("Metadata-Flavor", "Google")
					_, _ = io.WriteString(w, "projects/1/zones/us-west1-a")
					return
				}
				bucket := storagePaths[r.URL.Path]
				isSourceGET := bucket != "" && r.Method == http.MethodGet && r.URL.Query().Get("alt") == "media"
				request := bucket
				if !isSourceGET {
					request = r.Method + " " + r.URL.RequestURI()
				}
				mu.Lock()
				requests = append(requests, request)
				mu.Unlock()
				if !isSourceGET {
					http.Error(w, "unexpected fixture request", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.malformedPrimary && bucket == west {
					w.Header().Set("X-Goog-Generation", "7")
					_, _ = io.WriteString(w, `{"sources":[]}`)
					return
				}
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprintf(w, `{"error":{"code":403,"message":"fixture denied source-list read from %s"}}`, bucket)
			}))
			t.Cleanup(server.Close)

			cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestSourcesFallbackExitCLIProcess$")
			cmd.Env = []string{
				sourcesFallbackExitHelper + "=1",
				"PATH=" + root,
				"CODEGRAPH_SHARED_CONFIG=" + sharedPath,
				"CODEGRAPH_BASES_BUCKETS=" + pair,
				"CODEGRAPH_BASES_IMAGE_LIST=" + bakedPath,
				"STORAGE_EMULATOR_HOST=" + server.URL,
				"GCE_METADATA_HOST=" + server.Listener.Addr().String(),
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			exit := 0
			if err := cmd.Run(); err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("run sources subprocess: %v\nstdout: %s\nstderr: %s", err, &stdout, &stderr)
				}
				exit = exitErr.ExitCode()
			}

			mu.Lock()
			gotRequests := slices.Clone(requests)
			mu.Unlock()
			slices.Sort(gotRequests)
			wantRequests := []string{central, west}
			if tc.malformedPrimary {
				wantRequests = []string{west}
			}
			if !slices.Equal(gotRequests, wantRequests) {
				t.Fatalf("fixture received source-list requests %q, want media GETs for %q\nexit: %d\nstdout: %s\nstderr: %s",
					gotRequests, wantRequests, exit, &stdout, &stderr)
			}

			installed, err := os.ReadFile(sharedPath)
			if err != nil {
				t.Fatalf("read installed shared.json: %v", err)
			}
			var config struct {
				Revision int `json:"listRevision"`
			}
			if err := json.Unmarshal(installed, &config); err != nil {
				t.Fatalf("decode installed shared.json %q: %v", installed, err)
			}
			wantShared := fmt.Sprintf(tc.wantSharedFormat, storeJSON)
			if config.Revision != tc.wantRevision || string(installed) != wantShared {
				t.Fatalf("sources exit = %d, shared.json revision = %d, want %d\nbytes: %q\nwant:  %q\nstderr: %s",
					exit, config.Revision, tc.wantRevision, installed, wantShared, &stderr)
			}
			if tc.malformedPrimary {
				t.Logf("sources read one malformed regional list (HTTP 200), exit = %d, verified shared.json bytes at revision %d", exit, config.Revision)
			} else {
				t.Logf("sources read both regional lists (HTTP 403), exit = %d, verified shared.json bytes at revision %d", exit, config.Revision)
			}
			for _, diagnostic := range tc.wantStderr {
				if !strings.Contains(stderr.String(), diagnostic) {
					t.Fatalf("sources stderr missing %q\nstderr: %s", diagnostic, &stderr)
				}
			}
			if exit != tc.wantExit {
				t.Fatalf("sources exit = %d, want %d after shared.json reached revision %d\nstderr: %s",
					exit, tc.wantExit, config.Revision, &stderr)
			}
		})
	}
}

func TestSourcesFallbackExitCLIProcess(t *testing.T) {
	if os.Getenv(sourcesFallbackExitHelper) != "1" {
		return
	}
	os.Args = []string{"codegraph-bases", "sources"}
	main()
	// main exits itself on error. Take the normal success exit before testing reports a result.
	os.Exit(0)
}
