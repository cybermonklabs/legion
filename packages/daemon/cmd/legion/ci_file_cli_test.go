package main

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestCIFileCommandReusesCompleteDownload(t *testing.T) {
	env, proxy := ghRelayRig(t)
	dir := t.TempDir()
	env["TMPDIR"] = t.TempDir()
	env["LEGION_ISSUE"], env["POD_UID"] = "EXAMPLE-1", "fixture-pod"
	const host = "api.github.com"
	const endpoint = "/repos/acme/widgets/actions/artifacts/123/zip"
	const binaryBody = "PK\x03\x04\x00\xffartifact data\x00"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", Host: host, URI: endpoint})
	proxy.relayReplies(host, "GET", endpoint, ghRelayReply{Headers: http.Header{"Content-Type": {"application/zip"}}, Body: binaryBody})
	baseline := legionCommand(t, dir, env, "gh", "api", endpoint[1:])
	var stderr bytes.Buffer
	baseline.Stderr = &stderr
	body, err := baseline.Output()
	if err != nil || string(body) != binaryBody {
		t.Fatalf("direct download: %v, %q, %s", err, body, &stderr)
	}
	counts := func() map[[3]string]int {
		totals := make(map[[3]string]int)
		for _, request := range proxy.relayTake() {
			totals[[3]string{request.method, request.host, request.uri}]++
		}
		return totals
	}
	main := counts()
	if main[[3]string{"GET", host, endpoint}] != 1 {
		t.Fatalf("control observed %v, want a ZIP download", main)
	}
	copyFile := func(repo string) ([]byte, error) {
		stderr.Reset()
		cmd := legionCommand(t, dir, env, "ci-file", "artifact-zip", repo, "123")
		cmd.Stderr = &stderr
		return cmd.Output()
	}
	holdPath := filepath.Join(env["TMPDIR"], "gh-"+strconv.Itoa(os.Getuid()), "wait-until.d", "acme", "fixture")
	holdBudget := func() {
		if err := os.MkdirAll(filepath.Dir(holdPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(holdPath, []byte(fmt.Sprint(time.Now().Add(time.Hour).Unix())), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	holdBudget()
	if got, err := copyFile("acme/widgets"); err == nil || len(got) != 0 || !strings.Contains(stderr.String(), "budget for acme is held") {
		t.Fatalf("held cold download: %v, %q, %s", err, got, &stderr)
	}
	if calls := counts(); len(calls) != 0 {
		t.Fatalf("a held cold download sent requests: %v", calls)
	}
	if err := os.Remove(holdPath); err != nil {
		t.Fatal(err)
	}
	if got, err := copyFile("acme/widgets"); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("ci-file download: %v, %q, %s", err, got, &stderr)
	}
	if calls := counts(); !maps.Equal(calls, main) {
		t.Fatalf("first ci-file download sent %v, direct download sent %v", calls, main)
	}
	holdBudget()
	if got, err := copyFile("Acme/Widgets"); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("held cached download: %v, %q, %s", err, got, &stderr)
	}
	if calls := counts(); len(calls) != 0 {
		t.Fatalf("a cached download sent requests: %v", calls)
	}
}

func TestCIFileCommandRetriesAfterMissingProgram(t *testing.T) {
	env, proxy := ghRelayRig(t)
	env["TMPDIR"] = t.TempDir()
	env["POD_UID"] = "fixture-pod"
	const endpoint = "/repos/acme/widgets/actions/jobs/321/logs"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", Host: "api.github.com", URI: endpoint})
	proxy.relayReplies("api.github.com", "GET", endpoint, ghRelayReply{Body: "the job log"})
	args := []string{"ci-file", "job-log", "acme/widgets", "321"}
	dir := t.TempDir()
	program := env["LEGION_GH_PATH"]
	env["LEGION_GH_PATH"] = filepath.Join(dir, "unavailable")
	if code, body, stderr := legionIn(t, dir, env, "", args...); code == 0 || body != "" || stderr == "" {
		t.Fatalf("missing gh: exit %d, stdout %q, stderr %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 0 {
		t.Fatalf("missing gh sent requests: %v", calls)
	}
	env["LEGION_GH_PATH"] = program
	if code, body, stderr := legionIn(t, dir, env, "", args...); code != 0 || body != "the job log" {
		t.Fatalf("restored gh: exit %d, stdout %q, stderr %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 1 || calls[0].uri != endpoint {
		t.Fatalf("restored gh sent %v, want one GET %s", calls, endpoint)
	}
}

func TestCIFileCommandIgnoresCopiesAndClaimsForRenamedRepositories(t *testing.T) {
	env, proxy := ghRelayRig(t)
	env["TMPDIR"] = t.TempDir()
	env["POD_UID"] = "fixture-pod"
	dir := t.TempDir()
	renames := filepath.Join(env["LEGION_GH_OWNERS_DIR"], "renames.txt")
	if err := os.WriteFile(renames, []byte("old_owner/old-widgets acme/widgets\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(env["TMPDIR"], "gh-"+strconv.Itoa(os.Getuid()), "old_owner", "old-widgets")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "artifact-123.zip"), []byte("old copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	claim := filepath.Join(legacy, "job-123.log.claim")
	if err := os.Mkdir(claim, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claim, "error"), []byte("42\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"Acme/Widgets", "Old_Owner/Old-Widgets", "Acme/Widgets.GIT", "Old_Owner/Old-Widgets.GIT"} {
		for _, fixture := range []struct{ kind, tail string }{
			{"artifact-zip", "artifacts/123/zip"},
			{"job-log", "jobs/123/logs"},
		} {
			endpoint := "/repos/" + repo + "/actions/" + fixture.tail
			ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", Host: "api.github.com", URI: endpoint})
			proxy.relayReplies("api.github.com", "GET", endpoint, ghRelayReply{Body: "original bytes"})
			for range 2 {
				if code, body, stderr := legionIn(t, dir, env, "", "ci-file", fixture.kind, repo, "123"); code != 0 || body != "original bytes" {
					t.Fatalf("%s: exit %d, stdout %q, stderr %q", endpoint, code, body, stderr)
				}
				if calls := proxy.relayTake(); len(calls) != 1 || calls[0].method != "GET" || calls[0].uri != endpoint {
					t.Fatalf("%s: requests %v, want one direct GET", endpoint, calls)
				}
			}
		}
	}
}

func TestCIFileCommandRenamedRepositoryMatchesDirectDownloadsAfterRefresh(t *testing.T) {
	for _, fixture := range []struct{ name, first, after string }{
		{"old-name", "example-org/widgets", "old_owner/widgets"},
		{"destination-name", "old_owner/widgets", "example-org/widgets"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			env, proxy := ciFileRealGhFixture(t)
			dir := t.TempDir()
			renames := filepath.Join(env["LEGION_GH_OWNERS_DIR"], "renames.txt")
			const host = "api.github.com"
			const downloadHost = "results-receiver.actions.githubusercontent.com"
			const signed = "/fixture/download?signature=example&file=123"
			const wantBody = "build \x1b[32mpassed\x1b[0m\n"
			endpoint := func(repo string) string { return "/repos/" + repo + "/actions/jobs/123/logs" }
			for _, repo := range []string{fixture.first, fixture.after} {
				proxy.relayReplies(host, "GET", endpoint(repo), ghRelayReply{Status: http.StatusFound, Headers: http.Header{"Location": {"https://" + downloadHost + signed}}})
			}
			proxy.relayReplies(downloadHost, "GET", signed, ghRelayReply{Body: wantBody})

			run := func(cachedCommand bool) [][3]string {
				t.Helper()
				if err := os.WriteFile(renames, []byte("old_owner/widgets example-org/widgets\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				var requests [][3]string
				for i, repo := range []string{fixture.first, fixture.first, fixture.after, fixture.after} {
					if i == 2 {
						if err := os.WriteFile(renames, nil, 0o600); err != nil {
							t.Fatal(err)
						}
					}
					args := []string{"gh", "api", "--allow-escape-sequences", endpoint(repo)[1:]}
					if cachedCommand {
						args = []string{"ci-file", "job-log", repo, "123"}
					}
					if code, body, stderr := legionIn(t, dir, env, "", args...); code != 0 || body != wantBody {
						t.Fatalf("%q: exit %d, stdout %q, stderr %q", args, code, body, stderr)
					}
					for _, request := range proxy.relayTake() {
						requests = append(requests, [3]string{request.method, request.host, request.uri})
					}
				}
				return requests
			}
			want := [][3]string{
				{"GET", host, endpoint(fixture.first)}, {"GET", downloadHost, signed},
				{"GET", host, endpoint(fixture.first)}, {"GET", downloadHost, signed},
				{"GET", host, endpoint(fixture.after)}, {"GET", downloadHost, signed},
				{"GET", host, endpoint(fixture.after)}, {"GET", downloadHost, signed},
			}
			main := run(false)
			if !slices.Equal(main, want) {
				t.Fatalf("direct download control sent %v, want %v", main, want)
			}
			got := run(true)
			if !slices.Equal(got, want) {
				t.Fatalf("renamed repository sent %v, direct downloads sent %v", got, want)
			}
			for _, repo := range []string{fixture.first, fixture.after} {
				path := filepath.Join(env["TMPDIR"], "gh-"+strconv.Itoa(os.Getuid()), repo, "job-123.log")
				for _, name := range []string{path, path + ".claim"} {
					if _, err := os.Lstat(name); !os.IsNotExist(err) {
						t.Fatalf("uncached download left %s: %v", name, err)
					}
				}
			}
			t.Logf("direct rename read requests: %v", main)
			t.Logf("ci-file rename read requests: %v", got)
		})
	}
}

func ciFileRealGhFixture(t *testing.T) (map[string]string, *captureProxy) {
	t.Helper()
	candidates, _ := realGHCandidates()
	if len(candidates) == 0 {
		t.Skip("set LEGION_GH_PATH to stock gh to exercise the installed command's redirects")
	}
	env, proxy := ghRelayRig(t)
	env["LEGION_GH_PATH"] = candidates[0]
	env["TMPDIR"], env["POD_UID"] = t.TempDir(), "fixture-pod"
	if err := os.WriteFile(filepath.Join(env["LEGION_GH_OWNERS_DIR"], "renames.txt"), []byte("old_owner/widgets example-org/widgets\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("stock gh: %s", candidates[0])
	return env, proxy
}

func TestCIFileCommandStockGhFollowsRedirectsAndRoutedHolds(t *testing.T) {
	for _, fixture := range []struct {
		kind, tail, body, contentType string
		flags                         []string
	}{
		{"artifact-zip", "/artifacts/123/zip", "PK\x03\x04\x00\xffartifact data\x00", "application/zip", nil},
		{"job-log", "/jobs/123/logs", "build \x1b[32mpassed\x1b[0m\n", "text/plain", []string{"--allow-escape-sequences"}},
	} {
		t.Run(fixture.kind, func(t *testing.T) {
			env, proxy := ciFileRealGhFixture(t)
			dir := t.TempDir()
			const host = "api.github.com"
			const downloadHost = "results-receiver.actions.githubusercontent.com"
			const signed = "/fixture/download?signature=example&file=123"
			const repo = "example-org/downloads"
			endpoint := "/repos/" + repo + "/actions" + fixture.tail
			proxy.relayReplies(host, "GET", endpoint, ghRelayReply{Status: http.StatusFound, Headers: http.Header{"Location": {"https://" + downloadHost + signed}}})
			proxy.relayReplies(downloadHost, "GET", signed, ghRelayReply{Headers: http.Header{"Content-Type": {fixture.contentType}}, Body: fixture.body})

			assertRequests := func(stage string, want ...[3]string) {
				t.Helper()
				var got [][3]string
				for _, request := range proxy.relayTake() {
					got = append(got, [3]string{request.method, request.host, request.uri})
					if request.host == host && request.uri == endpoint && request.auth != "token ghs_example_org_write" {
						t.Errorf("%s: API call did not use the routed owner's fixture credential", stage)
					}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("%s requests %v, want %v", stage, got, want)
				}
				t.Logf("%s requests: %v", stage, got)
			}
			path := [][3]string{{"GET", host, endpoint}, {"GET", downloadHost, signed}}
			direct := slices.Concat([]string{"gh", "api"}, fixture.flags, []string{endpoint[1:]})
			for range 2 {
				if code, body, stderr := legionIn(t, dir, env, "", direct...); code != 0 || body != fixture.body {
					t.Fatalf("direct download: exit %d, body %q, stderr %q", code, body, stderr)
				}
				assertRequests("direct download", path...)
			}

			holdDir := filepath.Join(env["TMPDIR"], "gh-"+strconv.Itoa(os.Getuid()), "wait-until.d", "example-org")
			if err := os.MkdirAll(holdDir, 0o700); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			longest := filepath.Join(holdDir, "stamp-b")
			if err := os.WriteFile(longest, []byte(strconv.FormatInt(now.Add(time.Hour).Unix(), 10)), 0o600); err != nil {
				t.Fatal(err)
			}
			past := now.Add(-time.Hour)
			if err := os.Chtimes(longest, past, past); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(holdDir, "stamp-a"), []byte(strconv.FormatInt(past.Unix(), 10)), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, held := range []string{"old_owner/widgets", repo} {
				if code, body, stderr := legionIn(t, dir, env, "", "ci-file", fixture.kind, held, "123"); code != 1 || body != "" || !strings.Contains(stderr, "budget for example-org is held") {
					t.Fatalf("routed hold for %s: exit %d, body %q, stderr %q", held, code, body, stderr)
				}
			}
			assertRequests("held cold read")
			if err := os.Remove(longest); err != nil {
				t.Fatal(err)
			}
			if code, body, stderr := legionIn(t, dir, env, "", "ci-file", fixture.kind, repo, "123"); code != 0 || body != fixture.body {
				t.Fatalf("cold read: exit %d, body %q, stderr %q", code, body, stderr)
			}
			assertRequests("cold read", path...)
			if code, body, stderr := legionIn(t, dir, env, "", "ci-file", fixture.kind, repo, "123"); code != 0 || body != fixture.body {
				t.Fatalf("warm read: exit %d, body %q, stderr %q", code, body, stderr)
			}
			assertRequests("warm read")
		})
	}
}

func TestCIFileCommandStockGhInterruptedClaim(t *testing.T) {
	env, proxy := ciFileRealGhFixture(t)
	dir := t.TempDir()
	const endpoint = "/repos/example-org/downloads/actions/jobs/321/logs"
	arrived := make(chan struct{}, 1)
	finish := make(chan struct{})
	defer close(finish)
	proxy.relayReplies("api.github.com", "GET", endpoint, ghRelayReply{
		Arrived: arrived, Prefix: "partial log", After: finish, Body: "complete",
	})
	args := []string{"ci-file", "job-log", "example-org/downloads", "321"}
	cmd := legionCommand(t, dir, env, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	testwait.ReceiveWithin(t, 15*time.Second, "stock gh's request at the upstream fixture", "the command only probes help and a local TLS server", arrived)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("the killed command exited successfully")
	}
	if calls := proxy.relayTake(); len(calls) != 1 || calls[0].uri != endpoint {
		t.Fatalf("interrupted process sent %v, want one GET %s", calls, endpoint)
	}

	claim := filepath.Join(env["TMPDIR"], "gh-"+strconv.Itoa(os.Getuid()), "example-org", "downloads", "job-321.log.claim")
	past := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(claim, past, past); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if code, body, stderr := legionIn(t, dir, env, "", args...); code != 1 || body != "" || !strings.Contains(stderr, "timed out waiting for the download") {
			t.Fatalf("interrupted claim: exit %d, body %q, stderr %q", code, body, stderr)
		}
	}
	if calls := proxy.relayTake(); len(calls) != 0 {
		t.Fatalf("retry of an interrupted claim sent requests: %v", calls)
	}
}

func TestCIFileCommandStockGhRetriesAfterLocalGuardFailure(t *testing.T) {
	env, proxy := ciFileRealGhFixture(t)
	dir := t.TempDir()
	const endpoint = "/repos/example-org/downloads/actions/jobs/322/logs"
	proxy.relayReplies("api.github.com", "GET", endpoint, ghRelayReply{Body: "the completed log\n"})
	args := []string{"ci-file", "job-log", "example-org/downloads", "322"}

	check := env["PUBLIC_LEAK_CHECK"]
	env["PUBLIC_LEAK_CHECK"] = filepath.Join(dir, "missing-check")
	if code, body, stderr := legionIn(t, dir, env, "", args...); code != 2 || body != "" || !strings.Contains(stderr, "shared public leak check could not be found") {
		t.Fatalf("missing check: exit %d, body %q, diagnostic %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 0 {
		t.Fatalf("missing check sent requests: %v", calls)
	}

	env["PUBLIC_LEAK_CHECK"] = check
	if code, body, stderr := legionIn(t, dir, env, "", args...); code != 0 || body != "the completed log\n" {
		t.Fatalf("restored check: exit %d, body %q, diagnostic %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 1 || calls[0].uri != endpoint {
		t.Fatalf("restored check sent %v, want one GET %s", calls, endpoint)
	}
}

func TestCIFileCommandStockGhRetainsAGitHubFailure(t *testing.T) {
	env, proxy := ciFileRealGhFixture(t)
	dir := t.TempDir()
	const endpoint = "/repos/example-org/downloads/actions/jobs/323/logs"
	proxy.relayReplies("api.github.com", "GET", endpoint,
		ghRelayReply{Status: http.StatusNotFound, Body: `{"message":"missing job log"}`},
		ghRelayReply{Body: "a second download would succeed"},
	)
	args := []string{"ci-file", "job-log", "example-org/downloads", "323"}
	if code, body, stderr := legionIn(t, dir, env, "", args...); code != 1 || body != "" || !strings.Contains(stderr, "HTTP 404") {
		t.Fatalf("GitHub failure: exit %d, body %q, diagnostic %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 1 || calls[0].uri != endpoint {
		t.Fatalf("failed download sent %v, want one GET %s", calls, endpoint)
	}
	if code, body, stderr := legionIn(t, dir, env, "", args...); code != 1 || body != "" || !strings.Contains(stderr, "previous download") {
		t.Fatalf("cached failure: exit %d, body %q, diagnostic %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 0 {
		t.Fatalf("cached failure sent requests: %v", calls)
	}
}
