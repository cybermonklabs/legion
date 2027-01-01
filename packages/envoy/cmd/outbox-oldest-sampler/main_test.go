package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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

func TestSamplerProvesTheCapturedProductSettings(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("a", 40)
	for _, row := range []struct {
		name, environment string
		live, horizon     int64
		roleDelivery      string
	}{
		{"unset", `{"ENVOY_SESSION_LIVE_WINDOW":null,"ENVOY_SESSION_GONE_HORIZON":null,"DISPATCH_ROLE_DELIVERY":null}`, int64(5 * time.Minute), int64(time.Hour), "listener"},
		{"overrides", `{"ENVOY_SESSION_LIVE_WINDOW":"30m","ENVOY_SESSION_GONE_HORIZON":"3h","DISPATCH_ROLE_DELIVERY":"service"}`, int64(30 * time.Minute), int64(3 * time.Hour), "service"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "outbox-sampler.json")
			if err := os.WriteFile(path, []byte(`{"product_commit":"`+commit+`","product_environment":`+row.environment+`}`), 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), []string{"-check-config", "-expect-commit", commit, "-product-config", path}, commit, &stdout, &stderr); code != 0 {
				t.Fatalf("configuration check returned %d: %s", code, stderr.String())
			}
			var proof struct {
				Schema             int                `json:"schema"`
				API                string             `json:"api"`
				Commit             string             `json:"commit"`
				ProductCommit      string             `json:"product_commit"`
				ProductEnvironment map[string]*string `json:"product_environment"`
				EffectiveWindows   struct {
					Live    int64 `json:"live_ns"`
					Horizon int64 `json:"horizon_ns"`
				} `json:"effective_windows"`
				EffectiveRoleDelivery string `json:"effective_role_delivery"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &proof); err != nil {
				t.Fatal(err)
			}
			if proof.Schema != 1 || proof.API != "outbox.OldestOwed" || proof.Commit != commit || proof.ProductCommit != commit ||
				proof.EffectiveWindows.Live != row.live || proof.EffectiveWindows.Horizon != row.horizon || proof.EffectiveRoleDelivery != row.roleDelivery {
				t.Fatalf("configuration proof = %s", stdout.Bytes())
			}
			raw, err := json.Marshal(proof.ProductEnvironment)
			if err != nil {
				t.Fatal(err)
			}
			var want map[string]*string
			if err := json.Unmarshal([]byte(row.environment), &want); err != nil {
				t.Fatal(err)
			}
			expected, _ := json.Marshal(want)
			if !bytes.Equal(raw, expected) {
				t.Fatalf("configuration proof changed captured environment: %s, want %s", raw, expected)
			}
		})
	}
}

func TestSamplerRefusesUnprovedOrInvalidProductSettingsBeforeCredentials(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("a", 40)
	captured := func(environment string) string {
		return `{"product_commit":"` + commit + `","product_environment":` + environment + `}`
	}
	for _, row := range []struct{ body, refusal string }{
		{`{}`, "product commit"},
		{`{"product_commit":"` + strings.Repeat("b", 40) + `","product_environment":{"ENVOY_SESSION_LIVE_WINDOW":null,"ENVOY_SESSION_GONE_HORIZON":null,"DISPATCH_ROLE_DELIVERY":null}}`, "product commit"},
		{captured(`{"ENVOY_SESSION_LIVE_WINDOW":null,"DISPATCH_ROLE_DELIVERY":null}`), "no captured value for ENVOY_SESSION_GONE_HORIZON"},
		{captured(`{"ENVOY_SESSION_LIVE_WINDOW":"","ENVOY_SESSION_GONE_HORIZON":null,"DISPATCH_ROLE_DELIVERY":null}`), "duration for ENVOY_SESSION_LIVE_WINDOW"},
		{captured(`{"ENVOY_SESSION_LIVE_WINDOW":"bad","ENVOY_SESSION_GONE_HORIZON":null,"DISPATCH_ROLE_DELIVERY":null}`), "duration for ENVOY_SESSION_LIVE_WINDOW"},
		{captured(`{"ENVOY_SESSION_LIVE_WINDOW":null,"ENVOY_SESSION_GONE_HORIZON":"0s","DISPATCH_ROLE_DELIVERY":null}`), "duration for ENVOY_SESSION_GONE_HORIZON"},
		{captured(`{"ENVOY_SESSION_LIVE_WINDOW":null,"ENVOY_SESSION_GONE_HORIZON":null}`), "no captured value for DISPATCH_ROLE_DELIVERY"},
		{captured(`{"ENVOY_SESSION_LIVE_WINDOW":null,"ENVOY_SESSION_GONE_HORIZON":null,"DISPATCH_ROLE_DELIVERY":"Service"}`), `DISPATCH_ROLE_DELIVERY="Service" (expected listener, service or unset)`},
	} {
		path := filepath.Join(t.TempDir(), "outbox-sampler.json")
		if err := os.WriteFile(path, []byte(row.body), 0o600); err != nil {
			t.Fatal(err)
		}
		output := filepath.Join(t.TempDir(), "private.jsonl")
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"-expect-commit", commit, "-product-config", path, "-pg-file", "/missing",
			"-nats", "nats://127.0.0.1:1", "-out", output}, commit, &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), row.refusal) || strings.Contains(stderr.String(), "credential") || stdout.Len() != 0 {
			t.Fatalf("invalid product configuration returned %d, stdout %s, stderr %s, want a refusal that says %q", code, stdout.String(), stderr.String(), row.refusal)
		}
		if _, err := os.Stat(output); !os.IsNotExist(err) {
			t.Fatalf("invalid product configuration opened output: %v", err)
		}
	}
}
