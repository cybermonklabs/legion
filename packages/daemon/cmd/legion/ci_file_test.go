package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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
			return ciFileResult{status: 9, mayHaveSent: true}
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

func TestCIFileRenameRefreshKeepsBothNamesUncachedDuringDownload(t *testing.T) {
	for _, after := range []string{"old_owner/widgets", "example-org/widgets"} {
		t.Run(after, func(t *testing.T) {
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
			read := func(ctx context.Context, repo string, fetch ciFileFetch) <-chan error {
				out := make(chan error, 1)
				go func() {
					var body, diagnostic bytes.Buffer
					status := readCIFile(ctx, root, []string{"job-log", repo, "123"}, &body, &diagnostic, fetch)
					if status != 0 || body.String() != "the completed log" || diagnostic.Len() != 0 {
						out <- fmt.Errorf("%s: status %d, stdout %q, stderr %q", repo, status, &body, &diagnostic)
						return
					}
					out <- nil
				}()
				return out
			}
			first := read(ctx, "old_owner/widgets", func(_ context.Context, _ []string, stdout, _ io.Writer) ciFileResult {
				close(started)
				<-finished
				io.WriteString(stdout, "the completed log")
				return ciFileResult{mayHaveSent: true}
			})
			testwait.Receive(t, "the original caller to start the download", started)
			if err := os.WriteFile(pairs, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			waiting := make(chan struct{})
			second := read(&ghLockWaitContext{Context: ctx, waiting: waiting}, after, func(_ context.Context, args []string, stdout, _ io.Writer) ciFileResult {
				if !slices.Equal(args, []string{"api", "--allow-escape-sequences", "repos/" + after + "/actions/jobs/123/logs"}) {
					t.Errorf("download args %q", args)
				}
				io.WriteString(stdout, "the completed log")
				return ciFileResult{mayHaveSent: true}
			})
			select {
			case <-waiting:
				t.Fatal("the second caller waited for a cache claim")
			case err := <-second:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("the second caller did not complete its direct download")
			}
			release()
			if err := testwait.Receive(t, "the original download to complete", first); err != nil {
				t.Fatal(err)
			}
		})
	}
}
