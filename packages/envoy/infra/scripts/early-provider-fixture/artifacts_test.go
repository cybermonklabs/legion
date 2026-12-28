package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseFetchDistinguishesPendingFromFailure(t *testing.T) {
	fetches := map[string]func(context.Context, *http.Client, string, string, int64) error{"download": download, "attestations": attestations}
	for _, row := range []struct {
		name    string
		status  int
		header  map[string]string
		pending map[string]string
	}{
		{"nothing at the address", http.StatusNotFound, nil, map[string]string{"download": "is not published yet"}},
		{"plain refusal", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "59"}, nil},
		{"used-up rate limit", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1767225600"},
			map[string]string{"download": "rate limit, which ends at 2026-01-01T00:00:00Z", "attestations": "rate limit, which ends at 2026-01-01T00:00:00Z"}},
		{"asked to wait", http.StatusTooManyRequests, map[string]string{"Date": "Thu, 01 Jan 2026 00:00:00 GMT", "Retry-After": "60"},
			map[string]string{"download": "rate limit, which ends at 2026-01-01T00:01:00Z", "attestations": "rate limit, which ends at 2026-01-01T00:01:00Z"}},
		{"server failure on the last call", http.StatusInternalServerError, map[string]string{"X-RateLimit-Remaining": "0"}, nil},
	} {
		for name, fetch := range fetches {
			t.Run(row.name+" "+name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					for key, value := range row.header {
						w.Header().Set(key, value)
					}
					w.WriteHeader(row.status)
				}))
				defer server.Close()
				err := fetch(t.Context(), server.Client(), server.URL, filepath.Join(t.TempDir(), "asset"), 1024)
				if err == nil {
					t.Fatal("missing or refused release evidence accepted")
				}
				var pending *pendingError
				want := row.pending[name]
				if errors.As(err, &pending) != (want != "") || !strings.Contains(err.Error(), want) {
					t.Fatalf("error %v: pending %t, want pending %t naming %q", err, pending != nil, want != "", want)
				}
			})
		}
	}
}

func TestReleaseDownloadBoundsUntrustedArtifactSize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("larger than bound"))
	}))
	defer server.Close()
	if err := download(context.Background(), server.Client(), server.URL, filepath.Join(t.TempDir(), "asset"), 4); err == nil {
		t.Fatal("oversized artifact accepted")
	}
}
