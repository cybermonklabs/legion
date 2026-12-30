package main

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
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
	if got, err := copyFile("acme/widgets"); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("held cached download: %v, %q, %s", err, got, &stderr)
	}
	if calls := counts(); len(calls) != 0 {
		t.Fatalf("a cached download sent requests: %v", calls)
	}
}

func TestCIFileCommandRetainsMissingProgramFailure(t *testing.T) {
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
	if code, body, stderr := legionIn(t, dir, env, "", args...); code != 2 || body != "" || !strings.Contains(stderr, "previous download") {
		t.Fatalf("restored gh: exit %d, stdout %q, stderr %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 0 {
		t.Fatalf("restored gh sent requests despite a retained failure: %v", calls)
	}
}

func TestCIFileCommandReusesOnlyTheRequestedRenameSpelling(t *testing.T) {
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
	if err := os.WriteFile(renames, []byte("broken rename data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body, stderr := legionIn(t, dir, env, "", "ci-file", "artifact-zip", "old_owner/old-widgets", "123"); code != 0 || body != "old copy" {
		t.Errorf("existing copy: exit %d, stdout %q, stderr %q", code, body, stderr)
	}
	if code, body, stderr := legionIn(t, dir, env, "", "ci-file", "job-log", "old_owner/old-widgets", "123"); code != 42 || body != "" {
		t.Errorf("retained claim: exit %d, stdout %q, stderr %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 0 {
		t.Fatalf("existing copy or claim sent requests: %v", calls)
	}
	if err := os.WriteFile(renames, []byte("old_owner/old-widgets acme/widgets\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"acme/widgets", "Old_Owner/Old-Widgets", "old_owner/old-widgets.GIT"} {
		const host = "api.github.com"
		endpoint := "/repos/" + repo + "/actions/artifacts/123/zip"
		ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", Host: host, URI: endpoint})
		proxy.relayReplies(host, "GET", endpoint, ghRelayReply{Body: repo})
		for range 2 {
			if code, body, stderr := legionIn(t, dir, env, "", "ci-file", "artifact-zip", repo, "123"); code != 0 || body != repo {
				t.Fatalf("%s: exit %d, stdout %q, stderr %q", endpoint, code, body, stderr)
			}
		}
		if calls := proxy.relayTake(); len(calls) != 1 || calls[0].method != "GET" || calls[0].uri != endpoint {
			t.Fatalf("%s: requests %v, want one GET", endpoint, calls)
		}
	}
}

func TestCIFileCommandRenamedRepositoryMatchesMainPromptAfterRefresh(t *testing.T) {
	for _, fixture := range []struct{ name, first, after string }{
		{"destination-first", "example-org/widgets", "old_owner/widgets"},
		{"source-first", "old_owner/widgets", "example-org/widgets"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			env, proxy := ciFileRealGhFixture(t)
			dir := t.TempDir()
			shellCache := t.TempDir()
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
					var code int
					var body, stderr string
					if cachedCommand {
						code, body, stderr = legionIn(t, dir, env, "", "ci-file", "job-log", repo, "123")
					} else {
						const shell = `set -eu
copy=$1
if [ ! -f "$copy" ]; then
    directory=${copy%/*}
    mkdir -p "$directory" && mkdir "$copy.claim"
    temporary=$(mktemp "$directory/download.XXXXXX")
    "$2" gh api --allow-escape-sequences "$3" > "$temporary"
    mv "$temporary" "$copy"
fi
cat "$copy"`
						copyPath := filepath.Join(shellCache, repo, "job-123.log")
						cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", "-c", shell, "--", copyPath, legionCopy(t), endpoint(repo)[1:])
						cmd.Dir = dir
						cmd.Env = legionCommand(t, dir, env).Env
						code, body, stderr = runLegionCommand(t, cmd, "")
					}
					if code != 0 || body != wantBody {
						t.Fatalf("%s: exit %d, stdout %q, stderr %q", repo, code, body, stderr)
					}
					for _, request := range proxy.relayTake() {
						requests = append(requests, [3]string{request.method, request.host, request.uri})
					}
				}
				return requests
			}
			want := [][3]string{
				{"GET", host, endpoint(fixture.first)}, {"GET", downloadHost, signed},
				{"GET", host, endpoint(fixture.after)}, {"GET", downloadHost, signed},
			}
			main := run(false)
			t.Logf("main prompt copy workflow requests: %v", main)
			got := run(true)
			t.Logf("ci-file rename read requests: %v", got)
			if !slices.Equal(main, want) {
				t.Fatalf("main prompt workflow sent %v, want %v", main, want)
			}
			if !slices.Equal(got, main) {
				t.Fatalf("ci-file sent %v, main prompt workflow sent %v", got, main)
			}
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
			name := "job-123.log"
			if fixture.kind == "artifact-zip" {
				name = "artifact-123.zip"
			}
			root := filepath.Join(env["TMPDIR"], "gh-"+strconv.Itoa(os.Getuid()))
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

			holdDir := filepath.Join(root, "wait-until.d", "example-org")
			if err := os.MkdirAll(holdDir, 0o700); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			expiry := now.Add(time.Hour).Truncate(time.Second)
			longest := filepath.Join(holdDir, "stamp-b")
			if err := os.WriteFile(longest, []byte(strconv.FormatInt(expiry.Unix(), 10)), 0o600); err != nil {
				t.Fatal(err)
			}
			past := now.Add(-time.Hour)
			if err := os.Chtimes(longest, past, past); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(holdDir, "stamp-a"), []byte(strconv.FormatInt(past.Unix(), 10)), 0o600); err != nil {
				t.Fatal(err)
			}
			for n := range 64 {
				path := filepath.Join(holdDir, fmt.Sprintf("invalid-%02d", n))
				if err := os.WriteFile(path, []byte("invalid"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			reason := "legion ci-file: GitHub budget for example-org is held until " + expiry.UTC().Format(time.RFC3339)
			for _, held := range []string{"old_owner/widgets", repo} {
				code, body, stderr := legionIn(t, dir, env, "", "ci-file", fixture.kind, held, "123")
				if code != 1 || body != "" || !strings.Contains(stderr, reason) {
					t.Fatalf("routed hold for %s: exit %d, body %q, stderr %q", held, code, body, stderr)
				}
				if strings.Index(stderr, reason) < ciFileDiagnosticLimit {
					t.Fatal("invalid-stamp warnings did not fill the diagnostic buffer")
				}
				hold, err := os.ReadFile(filepath.Join(root, held, name+ciFileHoldSuffix))
				if err != nil || string(hold) != reason+"\n" {
					t.Errorf("saved budget deferral lost the routed owner or expiry (read error %v)", err)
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
			copyPath := filepath.Join(root, repo, name)
			if body, err := os.ReadFile(copyPath); err != nil || string(body) != fixture.body {
				t.Fatalf("ordinary signed redirect left copy %q, error %v", body, err)
			}
			if code, body, stderr := legionIn(t, dir, env, "", "ci-file", fixture.kind, repo, "123"); code != 0 || body != fixture.body {
				t.Fatalf("warm read: exit %d, body %q, stderr %q", code, body, stderr)
			}
			assertRequests("warm read")
		})
	}
}

func TestCIFileCommandKeepsRepositoryRedirectOutOfPublishedCopies(t *testing.T) {
	for _, fixture := range []struct{ target, through string }{
		{target: "/repos/example-org/destination/actions/jobs/123/logs"},
		{target: "/repos/example-org/source/actions/jobs/124/logs"},
		{target: "/repositories/700/actions/jobs/123/logs"},
		{target: "/repositories/700/actions/jobs/124/logs", through: "/repositories/700/actions/jobs/123/logs"},
	} {
		t.Run(fixture.target, func(t *testing.T) {
			env, proxy := ciFileRealGhFixture(t)
			dir := t.TempDir()
			const host = "api.github.com"
			const storageHost = "results-receiver.actions.githubusercontent.com"
			const signed = "/fixture/download?signature=example"
			const source = "example-org/source"
			const sourcePath = "/repos/" + source + "/actions/jobs/123/logs"
			const body = "the redirected log\n"
			firstTarget := fixture.target
			firstStatus := http.StatusMovedPermanently
			want := [][2]string{{host, sourcePath}}
			if fixture.through != "" {
				firstTarget, firstStatus = fixture.through, http.StatusFound
				proxy.relayReplies(host, "GET", fixture.through, ghRelayReply{
					Status: http.StatusMovedPermanently, Headers: http.Header{"Location": {"https://" + host + fixture.target}},
				})
				want = append(want, [2]string{host, fixture.through})
			}
			proxy.relayReplies(host, "GET", sourcePath, ghRelayReply{
				Status: firstStatus, Headers: http.Header{"Location": {"https://" + host + firstTarget}},
			})
			proxy.relayReplies(host, "GET", fixture.target, ghRelayReply{
				Status: http.StatusFound, Headers: http.Header{"Location": {"https://" + storageHost + signed}},
			})
			proxy.relayReplies(storageHost, "GET", signed, ghRelayReply{Body: body})
			for range 2 {
				if code, out, stderr := legionIn(t, dir, env, "", "ci-file", "job-log", source, "123"); code != 0 || out != body {
					t.Fatalf("redirected download: exit %d, stdout %q, stderr %q", code, out, stderr)
				}
			}
			want = append(want, [2]string{host, fixture.target}, [2]string{storageHost, signed})
			t.Logf("redirected download requests over two reads: %v", want)
			var got [][2]string
			for _, request := range proxy.relayTake() {
				if request.method != "GET" {
					t.Errorf("unexpected request method %q to %s", request.method, request.uri)
				}
				got = append(got, [2]string{request.host, request.uri})
			}
			if !slices.Equal(got, want) {
				t.Fatalf("redirected reads sent %v, want %v", got, want)
			}
			root := filepath.Join(env["TMPDIR"], "gh-"+strconv.Itoa(os.Getuid()))
			for _, repo := range []string{source, "example-org/destination"} {
				path := filepath.Join(root, repo, "job-123.log")
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Errorf("repository redirect published a copy at %s: %v", repo, err)
				}
			}
			const destination = "example-org/destination"
			const destinationPath = "/repos/" + destination + "/actions/jobs/123/logs"
			proxy.relayReplies(host, "GET", destinationPath, ghRelayReply{Status: http.StatusNotFound, Body: `{"message":"no such job"}`})
			if code, out, stderr := legionIn(t, dir, env, "", "ci-file", "job-log", destination, "123"); code != 1 || out != "" || !strings.Contains(stderr, "HTTP 404") {
				t.Fatalf("destination download: exit %d, stdout %q, stderr %q", code, out, stderr)
			}
			if calls := proxy.relayTake(); len(calls) != 1 || calls[0].host != host || calls[0].uri != destinationPath {
				t.Fatalf("destination read sent %v, want one GET %s", calls, destinationPath)
			}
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
	proxy.relayReplies("api.github.com", "GET", endpoint,
		ghRelayReply{Arrived: arrived, Prefix: "partial log", After: finish, Body: "complete"},
		ghRelayReply{Body: "an incorrect retry would succeed"},
	)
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
			t.Errorf("interrupted claim: exit %d, body %q, stderr %q", code, body, stderr)
		}
	}
	if calls := proxy.relayTake(); len(calls) != 0 {
		t.Fatalf("retry of an interrupted claim sent requests: %v", calls)
	}
}

func TestCIFileCommandStockGhRetainsLocalGuardFailure(t *testing.T) {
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
	if code, body, stderr := legionIn(t, dir, env, "", args...); code != 2 || body != "" || !strings.Contains(stderr, "previous download") || !strings.Contains(stderr, "shared public leak check could not be found") {
		t.Errorf("restored check: exit %d, body %q, diagnostic %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 0 {
		t.Fatalf("restored check sent requests despite a retained failure: %v", calls)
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
	if code, body, stderr := legionIn(t, dir, env, "", args...); code != 1 || body != "" || !strings.Contains(stderr, "previous download") || !strings.Contains(stderr, "HTTP 404") {
		t.Errorf("cached failure: exit %d, body %q, diagnostic %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 0 {
		t.Fatalf("cached failure sent requests: %v", calls)
	}
}
