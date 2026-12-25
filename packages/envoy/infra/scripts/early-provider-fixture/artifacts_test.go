package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestReleaseDownloadDistinguishesPendingFromFailure(t *testing.T) {
	for _, row := range []struct {
		name    string
		status  int
		body    string
		pending bool
	}{
		{"unpublished asset", http.StatusNotFound, `{"message":"Not Found"}`, true},
		{"refused read", http.StatusForbidden, `{"message":"rate limit exceeded"}`, false},
		{"server failure", http.StatusInternalServerError, `{"message":"unavailable"}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(row.status)
				_, _ = w.Write([]byte(row.body))
			}))
			defer server.Close()
			err := download(context.Background(), server.Client(), server.URL, filepath.Join(t.TempDir(), "asset"), 1024)
			if err == nil {
				t.Fatal("missing or refused release artifact accepted")
			}
			var pending *pendingArtifact
			if errors.As(err, &pending) != row.pending {
				t.Fatalf("error %v: pending %t, want %t", err, pending != nil, row.pending)
			}
		})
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
