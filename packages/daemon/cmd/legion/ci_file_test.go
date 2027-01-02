package main

import (
	"bytes"
	"context"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCIFileConcurrentAndFailedRequests(t *testing.T) {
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
