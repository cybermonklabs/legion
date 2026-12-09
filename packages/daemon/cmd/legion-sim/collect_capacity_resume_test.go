package main

//ci:reads packages/daemon/internal/sim/raw/testdata/raw/r2-complete/raw.json TestLegionSimCollectResumeRefusesCapacityMarkers takes the native collection's window, parts and collector from the complete fixture
//ci:reads packages/daemon/internal/sim/raw/testdata/raw/r2-complete/log.jsonl TestLegionSimCollectResumeRefusesCapacityMarkers gives the real CLI the complete fixture's daemon log

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// A resume of a native collection whose marker names any legacy capacity field — nonempty,
// empty or explicit null — is refused as another window, naming that field, before any request
// or raw-directory change. The marker comes from the built CLI, and an unchanged resume first
// proves that the same arguments pass its marker check. Each refusal then has only one added
// marker member.
func TestLegionSimCollectResumeRefusesCapacityMarkers(t *testing.T) {
	t.Parallel()
	const dispatchToken, githubToken = "dispatch-token-of-the-test", "github-token-of-the-test"
	binary := buildLegionSim(t)
	fixture := filepath.Join("..", "..", "internal", "sim", "raw", "testdata", "raw", "r2-complete")
	manifestBytes, err := os.ReadFile(filepath.Join(fixture, raw.RawManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var manifest raw.RawManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}

	// Include the entry names and directories, not just the preexisting files, so a new file
	// or an empty directory also fails. File contents are compared by SHA-256, never times.
	snapshot := func(t *testing.T, dir string) map[string]string {
		t.Helper()
		entries := map[string]string{}
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			if entry.IsDir() {
				entries[name] = "directory"
				return nil
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			entries[name] = fmt.Sprintf("%x", sha256.Sum256(content))
			return nil
		})
		if err != nil {
			t.Fatalf("snapshot raw directory: %v", err)
		}
		return entries
	}

	for _, row := range []struct {
		field   string
		variant string
		value   any
	}{
		{"censusRepository", "nonempty", "acme/repo-1"},
		{"censusRepository", "empty", ""},
		{"censusRepository", "null", nil},
		{"occupancyRepositories", "nonempty", []string{"acme/repo-2"}},
		{"occupancyRepositories", "empty", []string{}},
		{"occupancyRepositories", "null", nil},
		{"traceManifests", "nonempty", []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
		{"traceManifests", "empty", []string{}},
		{"traceManifests", "null", nil},
	} {
		t.Run(row.field+" "+row.variant, func(t *testing.T) {
			dir := t.TempDir()
			token := filepath.Join(dir, "dispatch-token")
			if err := os.WriteFile(token, []byte(dispatchToken+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			recorder := clitest.NewRecorder(t)
			var githubRequests, dispatchRequests atomic.Int64
			github := githubtest.Server(t, githubtest.Spec{
				Token:  githubToken,
				Record: func(*http.Request) { githubRequests.Add(1) },
				Handle: http.NotFound,
			})
			dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				dispatchRequests.Add(1)
				if r.Header.Get("Authorization") != "Bearer "+dispatchToken {
					t.Error("Dispatch request did not carry the test's token")
				}
				// A terminal refusal stops setup at the first Dispatch read, with no retry wait.
				http.NotFound(w, r)
			}))
			t.Cleanup(dispatch.Close)
			env := []string{
				"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(),
				"HTTP_PROXY=" + recorder.URL(), "HTTPS_PROXY=" + recorder.URL(),
				"LEGION_SIM_TEST_GITHUB_TOKEN=" + githubToken,
			}
			redact := strings.NewReplacer(dispatchToken, "<dispatch-token>", githubToken, "<github-token>")
			run := func(args []string) (string, int) {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), binary, args...)
				cmd.Env = env
				output, err := cmd.CombinedOutput()
				code := 0
				var exit *exec.ExitError
				if errors.As(err, &exit) {
					code = exit.ExitCode()
				} else if err != nil {
					t.Fatalf("run legion-sim collect: %v", err)
				}
				return redact.Replace(string(output)), code
			}

			out := filepath.Join(dir, "raw")
			native := []string{
				"collect", "--project", manifest.Project,
				"--from", manifest.From.Format(time.RFC3339), "--to", manifest.To.Format(time.RFC3339),
				"--before", time.Duration(manifest.Before).String(), "--after", time.Duration(manifest.After).String(),
				"--tick-interval", time.Duration(manifest.TickInterval).String(), "--collector", manifest.Collector,
				"--log", filepath.Join(fixture, raw.RawLogFile),
				"--dispatch-token-file", token, "--github-token-env", "LEGION_SIM_TEST_GITHUB_TOKEN",
				"--dispatch-url", dispatch.URL, "--github-api", github, "--out", out,
			}
			for _, part := range manifest.Parts {
				native = append(native, "--part",
					fmt.Sprintf("%s,%s,%s,%s", part.Start.Format(time.RFC3339Nano), part.Release, part.Commit, part.Rule))
			}
			resume := slices.Concat(native, []string{"--resume"})
			// Both the fresh collection and its unchanged resume must reach the fake's 404,
			// not merely create a marker before failing on an invalid log or another flag.
			for _, setup := range []struct {
				name string
				args []string
			}{
				{"native collection", native},
				{"unchanged resume", resume},
			} {
				before := dispatchRequests.Load()
				output, code := run(setup.args)
				if code == 0 || dispatchRequests.Load() == before {
					t.Fatalf("%s exited %d saying\n%s\nwant a controlled Dispatch read before refusal", setup.name, code, output)
				}
			}

			markerPath := filepath.Join(out, "collect.json")
			marker, err := os.ReadFile(markerPath)
			if err != nil {
				t.Fatal(err)
			}
			var members map[string]json.RawMessage
			if err := json.Unmarshal(marker, &members); err != nil {
				t.Fatal(err)
			}
			if _, exists := members[row.field]; exists {
				t.Fatalf("native setup's marker already names %s; cannot add only that member", row.field)
			}
			value, err := json.Marshal(row.value)
			if err != nil {
				t.Fatal(err)
			}
			// Insert one member without re-encoding any existing member or changing a path.
			// The positive control above used this exact directory and resume argv.
			close := bytes.LastIndexByte(marker, '}')
			insert := len(bytes.TrimRight(marker[:close], " \t\r\n"))
			changed := slices.Concat(marker[:insert], []byte(fmt.Sprintf(",\n  %q: %s", row.field, value)), marker[insert:])
			if err := os.WriteFile(markerPath, changed, 0o644); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, out)
			githubBefore, dispatchBefore := githubRequests.Load(), dispatchRequests.Load()
			proxiedBefore := recorder.Requests()

			output, code := run(resume)
			// Match the named difference, not the field text in the subtest's temporary path.
			detail := strings.ReplaceAll(output, out, "<raw>")
			if code == 0 || !strings.Contains(detail, "another window") || !strings.Contains(detail, row.field+" (") {
				t.Errorf("resume with %s=%s exited %d saying\n%s\nwant refusal naming another window and %s",
					row.field, value, code, output, row.field)
			}
			githubAfter, dispatchAfter, proxiedAfter := githubRequests.Load(), dispatchRequests.Load(), recorder.Requests()
			if githubAfter != githubBefore || dispatchAfter != dispatchBefore || !slices.Equal(proxiedBefore, proxiedAfter) {
				t.Errorf("resume with %s=%s added %d Dispatch requests, %d GitHub requests and %d proxy requests; want none",
					row.field, value, dispatchAfter-dispatchBefore, githubAfter-githubBefore, len(proxiedAfter)-len(proxiedBefore))
			}
			if after := snapshot(t, out); !maps.Equal(before, after) {
				t.Errorf("resume with %s=%s changed raw-directory entries or bytes\nbefore: %v\nafter: %v", row.field, value, before, after)
			}
		})
	}
}
