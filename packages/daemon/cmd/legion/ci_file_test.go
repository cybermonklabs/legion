package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestCIFileRepeats(t *testing.T) {
	t.Setenv("LEGION_GH_OWNERS_DIR", "")
	for _, test := range []struct {
		kind             string
		newIDs, requests int
		args             func(string) []string
	}{
		{"artifact-zip", 261, 640, func(id string) []string {
			return []string{"api", "repos/acme/project/actions/artifacts/" + id + "/zip"}
		}},
		{"job-log", 152, 263, func(id string) []string {
			return []string{"api", "--allow-escape-sequences", "repos/acme/project/actions/jobs/" + id + "/logs"}
		}},
	} {
		t.Run(test.kind, func(t *testing.T) {
			dir := t.TempDir()
			idsByEndpoint := make(map[string]string)
			for n := 1; n <= test.newIDs; n++ {
				id := strconv.Itoa(n)
				args := test.args(id)
				idsByEndpoint[args[len(args)-1]] = id
			}
			counts := make(map[string]int)
			fetch := func(_ context.Context, args []string, out, _ io.Writer) ciFileResult {
				endpoint := args[len(args)-1]
				id := idsByEndpoint[endpoint]
				if id == "" || !slices.Equal(args, test.args(id)) {
					t.Fatalf("unexpected download arguments: %q", args)
				}
				counts[endpoint]++
				fmt.Fprintf(out, "\x00\x1b\xfffixture:%s\n", id)
				return ciFileResult{}
			}
			for n := range test.requests {
				id := strconv.Itoa(n%test.newIDs + 1)
				var body, diagnostic bytes.Buffer
				status := readCIFile(t.Context(), dir, []string{test.kind, "acme/project", id}, &body, &diagnostic, fetch)
				if want := "\x00\x1b\xfffixture:" + id + "\n"; status != 0 || body.String() != want || diagnostic.Len() != 0 {
					t.Fatalf("request %d for %s: status %d, body %q, diagnostic %q", n, id, status, body.String(), diagnostic.String())
				}
			}
			if len(counts) != test.newIDs {
				t.Fatalf("downloaded %d distinct resources, want %d", len(counts), test.newIDs)
			}
			for endpoint, count := range counts {
				if count != 1 {
					t.Fatalf("%s downloaded %d times, want 1", endpoint, count)
				}
			}
			t.Logf("%d byte-identical results with %d downloads", test.requests, len(counts))
		})
	}
}

func TestCIFileConcurrentAndFailedRequests(t *testing.T) {
	t.Setenv("LEGION_GH_OWNERS_DIR", "")
	dir := t.TempDir()
	counts := make(map[string]int)
	var mu sync.Mutex
	fetch := func(_ context.Context, args []string, out, stderr io.Writer) ciFileResult {
		endpoint := args[len(args)-1]
		mu.Lock()
		counts[endpoint]++
		mu.Unlock()
		if endpoint == "repos/acme/other/actions/artifacts/7/zip" {
			io.WriteString(out, "partial")
			io.WriteString(stderr, "download failed")
			return ciFileResult{status: 9}
		}
		io.WriteString(out, "complete binary\x00")
		return ciFileResult{}
	}
	var calls sync.WaitGroup
	for range 4 {
		calls.Go(func() {
			var body, diagnostic bytes.Buffer
			if status := readCIFile(t.Context(), dir, []string{"artifact-zip", "acme/project", "7"}, &body, &diagnostic, fetch); status != 0 || body.String() != "complete binary\x00" {
				t.Errorf("successful reader got status %d, body %q, error %q", status, body.String(), diagnostic.String())
			}
		})
	}
	calls.Wait()
	for range 2 {
		var body, diagnostic bytes.Buffer
		if status := readCIFile(t.Context(), dir, []string{"artifact-zip", "acme/other", "7"}, &body, &diagnostic, fetch); status != 9 || body.Len() != 0 || diagnostic.Len() == 0 {
			t.Errorf("failed reader got status %d, body %q, error %q", status, body.String(), diagnostic.String())
		}
	}
	want := map[string]int{"repos/acme/other/actions/artifacts/7/zip": 1, "repos/acme/project/actions/artifacts/7/zip": 1}
	if !maps.Equal(counts, want) {
		t.Errorf("requests %v, want %v", counts, want)
	}
}

func TestCIFileRecordsAbandonedClaimAndReadsLateCopy(t *testing.T) {
	t.Setenv("LEGION_GH_OWNERS_DIR", "")
	root := t.TempDir()
	copyPath := filepath.Join(root, "acme", "widgets", "job-123.log")
	claim := copyPath + ".claim"
	if err := os.MkdirAll(claim, 0o700); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(claim, past, past); err != nil {
		t.Fatal(err)
	}
	fetch := func(context.Context, []string, io.Writer, io.Writer) ciFileResult {
		t.Fatal("a claim that may have sent a request was retried")
		return ciFileResult{status: 1}
	}
	args := []string{"job-log", "acme/widgets", "123"}
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		var body, diagnostic bytes.Buffer
		status := readCIFile(ctx, root, args, &body, &diagnostic, fetch)
		cancel()
		if status != 1 || body.Len() != 0 || !strings.Contains(diagnostic.String(), "timed out waiting for the download") {
			t.Fatalf("abandoned claim: status %d, body %q, diagnostic %q", status, &body, &diagnostic)
		}
		now := time.Now()
		if err := os.Chtimes(claim, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(copyPath, []byte("late download"), 0o600); err != nil {
		t.Fatal(err)
	}
	var body, diagnostic bytes.Buffer
	if status := readCIFile(t.Context(), root, args, &body, &diagnostic, fetch); status != 0 || body.String() != "late download" {
		t.Fatalf("late download: status %d, body %q, diagnostic %q", status, &body, &diagnostic)
	}
}

func TestCIFileRenameRefreshKeepsClaimsSeparateWhileDownloading(t *testing.T) {
	for _, names := range [][2]string{
		{"old_owner/widgets", "example-org/widgets"},
		{"example-org/widgets", "old_owner/widgets"},
	} {
		source, destination := names[0], names[1]
		t.Run(source, func(t *testing.T) {
			root, owners := t.TempDir(), t.TempDir()
			t.Setenv("LEGION_GH_OWNERS_DIR", owners)
			pairs := filepath.Join(owners, "renames.txt")
			if err := os.WriteFile(pairs, []byte("old_owner/widgets example-org/widgets\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			started, finished := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(finished) })
			defer release()
			read := func(ctx context.Context, repo, want string, fetch ciFileFetch) <-chan error {
				out := make(chan error, 1)
				go func() {
					var body, diagnostic bytes.Buffer
					status := readCIFile(ctx, root, []string{"job-log", repo, "123"}, &body, &diagnostic, fetch)
					if status != 0 || body.String() != want || diagnostic.Len() != 0 {
						out <- fmt.Errorf("%s: status %d, stdout %q, stderr %q", repo, status, &body, &diagnostic)
						return
					}
					out <- nil
				}()
				return out
			}
			destinationDir := filepath.Join(root, destination)
			if err := os.MkdirAll(destinationDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(destinationDir, "job-123.log"), []byte("destination's old copy"), 0o600); err != nil {
				t.Fatal(err)
			}
			first := read(ctx, source, "the completed log", func(_ context.Context, _ []string, stdout, _ io.Writer) ciFileResult {
				close(started)
				<-finished
				io.WriteString(stdout, "the completed log")
				return ciFileResult{}
			})
			testwait.Receive(t, "the original caller to start the download", started)
			recorded, err := os.ReadFile(filepath.Join(root, ".ci-file-renames"))
			if err != nil || !slices.Equal(strings.Fields(string(recorded)), []string{"old_owner/widgets", "example-org/widgets"}) {
				t.Errorf("while the first fetch was blocked, recorded rename names %q, error %v", recorded, err)
			}
			if err := os.WriteFile(pairs, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			noFetch := func(_ context.Context, args []string, _, _ io.Writer) ciFileResult {
				t.Errorf("an existing copy or claim sent another request: %q", args)
				return ciFileResult{status: 1}
			}
			second := read(ctx, destination, "destination's old copy", noFetch)
			if err := testwait.Receive(t, "the destination to read its own copy", second); err != nil {
				t.Error(err)
			}
			waiting := make(chan struct{})
			joined := read(&ghLockWaitContext{Context: ctx, waiting: waiting}, source, "the completed log", noFetch)
			select {
			case <-waiting:
			case err := <-joined:
				t.Fatalf("second read of %s returned before its claim completed: %v", source, err)
			case <-ctx.Done():
				t.Fatal("the second caller did not join the claim")
			}
			release()
			if err := testwait.Receive(t, "the original download to complete", first); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the joined caller to read the completed copy", joined); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCIFileJoinedReaderReceivesTheBudgetDeferral(t *testing.T) {
	t.Setenv("LEGION_GH_OWNERS_DIR", "")
	root := t.TempDir()
	ctx := testwait.Context(t)
	args := []string{"job-log", "acme/widgets", "123"}
	started, finish, waiting := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	const reason = "legion ci-file: GitHub budget for routed-owner is held"
	type result struct {
		code   int
		stderr string
	}
	read := func(ctx context.Context, fetch ciFileFetch) <-chan result {
		answer := make(chan result, 1)
		go func() {
			var stderr bytes.Buffer
			code := readCIFile(ctx, root, args, io.Discard, &stderr, fetch)
			answer <- result{code, stderr.String()}
		}()
		return answer
	}
	first := read(ctx, func(_ context.Context, _ []string, _, stderr io.Writer) ciFileResult {
		close(started)
		<-finish
		io.WriteString(stderr, reason+"\n")
		return ciFileResult{status: 1, budgetHold: errors.New(reason)}
	})
	testwait.Receive(t, "the claimant to prepare the download", started)
	joined := read(&ghLockWaitContext{Context: ctx, waiting: waiting}, func(context.Context, []string, io.Writer, io.Writer) ciFileResult {
		t.Error("the joined reader fetched")
		return ciFileResult{status: 2}
	})
	testwait.Receive(t, "the second reader to join the claim", waiting)
	release()
	for _, reader := range []<-chan result{first, joined} {
		got := testwait.Receive(t, "the GitHub budget deferral", reader)
		if got.code != 1 || !strings.Contains(got.stderr, reason) {
			t.Errorf("budget deferral: exit %d, stderr %q", got.code, got.stderr)
		}
	}
	var body bytes.Buffer
	code := readCIFile(ctx, root, args, &body, io.Discard, func(_ context.Context, _ []string, stdout, _ io.Writer) ciFileResult {
		io.WriteString(stdout, "download after the hold")
		return ciFileResult{}
	})
	if code != 0 || body.String() != "download after the hold" {
		t.Fatalf("read after deferral: exit %d, stdout %q", code, &body)
	}
}

func TestCIFileShellReaderThatFindsARedirectedClaimReadsItsDownload(t *testing.T) {
	t.Setenv("LEGION_GH_OWNERS_DIR", "")
	root := t.TempDir()
	const body = "the redirected log\n"
	var stdout, stderr bytes.Buffer
	code := readCIFile(t.Context(), root, []string{"job-log", "acme/widgets", "123"}, &stdout, &stderr,
		func(_ context.Context, _ []string, out, _ io.Writer) ciFileResult {
			io.WriteString(out, body)
			return ciFileResult{repositoryRedirect: true}
		})
	if code != 0 || stdout.String() != body {
		t.Fatalf("redirected download: exit %d, stdout %q, stderr %q", code, &stdout, &stderr)
	}
	copyPath := filepath.Join(root, "acme", "widgets", "job-123.log")
	if _, err := os.Lstat(copyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the redirected download published a copy: %v", err)
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claimFile := regexp.MustCompile("`<copy>(\\.claim/[^`]+)`")
	for _, part := range []string{"pod.md", "common.md"} {
		text, err := os.ReadFile(composer.Part(part))
		if err != nil {
			t.Fatal(err)
		}
		var steps []string
		for line := range strings.Lines(string(text)) {
			if strings.Contains(line, "If the claim already exists,") {
				steps = append(steps, line)
			}
		}
		if len(steps) != 1 {
			t.Fatalf("%s gives %d shell steps for a reader that finds a claim, want 1", part, len(steps))
		}
		var checked []string
		found := false
		for _, match := range claimFile.FindAllStringSubmatch(steps[0], -1) {
			checked = append(checked, match[1])
			if data, err := os.ReadFile(copyPath + match[1]); err == nil && string(data) == body {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: a shell reader that finds the claim checks the copy and %q, and none holds the redirected download", part, checked)
		}
	}
}

func TestCIFileRetainedFailureRedactsSplitAndTruncatedURLs(t *testing.T) {
	const marker = "fake-secret-marker"
	const reason = "gh: download failed (HTTP 404)\n"
	for _, test := range []struct {
		name   string
		chunks []string
	}{
		{"split signed URL", []string{"https://", "signed.example/log?signature=" + marker + "\n"}},
		{"truncated user info", []string{"https://", marker + strings.Repeat("a", ciFileDiagnosticLimit), "@api.github.com/\n"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("LEGION_GH_OWNERS_DIR", "")
			root := t.TempDir()
			args := []string{"job-log", "acme/widgets", "123"}
			code := readCIFile(t.Context(), root, args, io.Discard, io.Discard,
				func(_ context.Context, _ []string, _, stderr io.Writer) ciFileResult {
					io.WriteString(stderr, reason)
					for _, chunk := range test.chunks {
						io.WriteString(stderr, chunk)
					}
					return ciFileResult{status: 1}
				})
			if code != 1 {
				t.Fatalf("failed download exited %d, want 1", code)
			}
			data, err := os.ReadFile(filepath.Join(root, "acme", "widgets", "job-123.log.claim", "error"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(data, []byte(reason)) || len(data) > ciFileDiagnosticLimit+4 {
				t.Errorf("saved failure should retain the HTTP error within its size limit")
			}
			if bytes.Contains(data, []byte(marker)) {
				t.Error("saved failure retained a URL credential")
			}
		})
	}
}
