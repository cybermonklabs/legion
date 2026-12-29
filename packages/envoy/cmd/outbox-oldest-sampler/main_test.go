package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

func TestSamplerRejectsMissingOrMismatchedProvenanceBeforeReadingCredentials(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"-pg-file", "/missing", "-nats", "nats://127.0.0.1:4222", "-out", "/unused"},
		{"-expect-commit", strings.Repeat("b", 40), "-pg-file", "/missing", "-nats", "nats://127.0.0.1:4222", "-out", "/unused"},
		{"-expect-commit", strings.Repeat("a", 40), "-interval", "1ms", "-pg-file", "/missing", "-nats", "nats://127.0.0.1:4222", "-out", "/unused"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), args, strings.Repeat("a", 40), &stdout, &stderr); code != 2 || strings.Contains(stderr.String(), "credential file") {
			t.Errorf("invalid provenance/cadence = code %d, stderr %s", code, stderr.String())
		}
	}
}

func TestSamplerVersionReportsTheEmbeddedCommit(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"-version"}, strings.Repeat("a", 40), &stdout, &stderr); code != 0 {
		t.Fatalf("version code %d: %s", code, stderr.String())
	}
	var got provenance
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || got.Commit != strings.Repeat("a", 40) || got.API != "outbox.OldestOwed" || got.Schema != 1 {
		t.Fatalf("version = %s, %v", stdout.Bytes(), err)
	}
}

func TestSamplerCanceledAuthoritativeReadHasNoPartialOwner(t *testing.T) {
	t.Parallel()
	raw, err := pgxpool.New(context.Background(), "postgres://fixture@127.0.0.1:1/fixture?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	database := &store.Store{Pool: store.NewPool(raw)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := readOldest(ctx, outbox.Deps{Store: database, UnsentReads: database.Pool})
	if r.State != "unavailable" || r.Error == nil || r.Owner != nil || r.EventID != nil || r.Since != nil || r.Destinations != nil {
		t.Fatalf("failed authoritative read = %+v", r)
	}
}

func TestSamplerEmptyDatabaseWritesMeasuredNoneAndPrivateOutput(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	r := readOldest(t.Context(), outbox.Deps{Store: database, UnsentReads: database.Pool})
	if r.State != "none" || r.Error != nil || r.Owner != nil || r.EventID != nil || r.Since != nil || r.Destinations != nil || r.ObservedAt.IsZero() {
		t.Fatalf("empty authoritative snapshot = %+v", r)
	}
	path := filepath.Join(t.TempDir(), "private.jsonl")
	file, err := privateOutput(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if err := json.NewEncoder(file).Encode(r); err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private output mode = %v, %v", info, err)
	}
}

func TestSamplerInstallsTheSameExecutableIntoTheRunnerVolume(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "outbox-oldest-sampler")
	var stdout, stderr bytes.Buffer
	commit := strings.Repeat("a", 40)
	if code := run(context.Background(), []string{"-expect-commit", commit, "-install", path}, commit, &stdout, &stderr); code != 0 {
		t.Fatalf("install code %d: %s", code, stderr.String())
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(source, installed) {
		t.Fatalf("installed binary differs from pinned image executable: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("installed mode = %v, %v", info, err)
	}
}
