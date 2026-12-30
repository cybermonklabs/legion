package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"sync"
	"testing"
)

func TestCIFileRepeats(t *testing.T) {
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
			fetch := func(_ context.Context, args []string, out, _ io.Writer) int {
				endpoint := args[len(args)-1]
				id := idsByEndpoint[endpoint]
				if id == "" || !slices.Equal(args, test.args(id)) {
					t.Fatalf("unexpected download arguments: %q", args)
				}
				counts[endpoint]++
				fmt.Fprintf(out, "\x00\x1b\xfffixture:%s\n", id)
				return 0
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
	dir := t.TempDir()
	counts := make(map[string]int)
	var mu sync.Mutex
	fetch := func(_ context.Context, args []string, out, stderr io.Writer) int {
		endpoint := args[len(args)-1]
		mu.Lock()
		counts[endpoint]++
		mu.Unlock()
		if endpoint == "repos/acme/other/actions/artifacts/7/zip" {
			io.WriteString(out, "partial")
			io.WriteString(stderr, "download failed")
			return 9
		}
		io.WriteString(out, "complete binary\x00")
		return 0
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
