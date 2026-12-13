package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// failedFrame is the frame the helper writes for a failed Migrate.
func failedFrame(m failureMetadata) migrateFrame {
	return migrateFrame{Record: "disposable-copy-migrated", Status: "migrate_failed", Database: requiredDisposableDBName,
		MigrationBefore: requiredInitialMigration, StderrDetail: "withheld-by-policy", FailureMetadata: &m}
}

// jqVerdicts runs the packet's allowlist over lines and answers each line's record_withheld.
func jqVerdicts(t *testing.T, lines ...string) []bool {
	t.Helper()
	cmd := exec.Command("jq", "-Rc", "-f", filepath.Join("..", "..", "loadtest", "jobs", "classify-output-allowlist.jq"))
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("jq allowlist: %v", err)
	}
	var verdicts []bool
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		var row struct {
			Withheld bool `json:"record_withheld"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("jq output is not JSON")
		}
		verdicts = append(verdicts, row.Withheld)
	}
	if len(verdicts) != len(lines) {
		t.Fatalf("jq answered %d lines for %d", len(verdicts), len(lines))
	}
	return verdicts
}

// exportedFrame marshals m in its frame, checks the frame's bound and allowlist, and checks that
// no forbidden text reached it.
func exportedFrame(t *testing.T, m failureMetadata, forbidden ...string) string {
	t.Helper()
	raw, err := json.Marshal(failedFrame(m))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 4096 {
		t.Fatalf("frame is %d bytes, above the 4096-byte bound", len(raw))
	}
	for _, text := range forbidden {
		if text != "" && bytes.Contains(raw, []byte(text)) {
			t.Fatalf("forbidden error text reached the exported frame")
		}
	}
	if withheld := jqVerdicts(t, string(raw)); withheld[0] {
		t.Fatalf("jq allowlist withheld a conforming frame")
	}
	return string(raw)
}

func ptrInt(v int64) *int64   { return &v }
func ptrStr(v string) *string { return &v }
func ptrBool(v bool) *bool    { return &v }
func intValue(p *int64) int64 {
	if p == nil {
		return -1
	}
	return *p
}
func strValue(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// TestFailureMetadataFromPinnedStoreErrors classifies errors the pinned Store.MigrateSet returns on
// fresh databases of the pod's test server: refusals before apply and failures while applying.
func TestFailureMetadataFromPinnedStoreErrors(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("LEGION_TEST_PG_DSN"))
	if baseDSN == "" {
		t.Skip("LEGION_TEST_PG_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, baseDSN)
	if err != nil {
		t.Fatalf("connect admin testpg: %v", err)
	}
	defer admin.Close(context.Background())
	cfg, err := pgx.ParseConfig(baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	openFresh := func(name string) *store.Store {
		t.Helper()
		_, _ = admin.Exec(ctx, "drop database if exists "+name+" with (force)")
		if _, err := admin.Exec(ctx, "create database "+name); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		t.Cleanup(func() {
			clean, done := context.WithTimeout(context.Background(), 15*time.Second)
			defer done()
			_, _ = admin.Exec(clean, "drop database if exists "+name+" with (force)")
		})
		st, err := store.Open(ctx, fmt.Sprintf("postgres://%s@%s:%d/%s?sslmode=disable", cfg.User, cfg.Host, cfg.Port, name))
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		t.Cleanup(st.Pool.Close)
		return st
	}
	file := func(text string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(text)} }

	t.Run("identity refusal before apply", func(t *testing.T) {
		st := openFresh("infra7301_v5_meta_refusal")
		if err := st.MigrateSet(ctx, fstest.MapFS{"migrations/0001_synth_first.up.sql": file("create table synth_first (id integer)")}); err != nil {
			t.Fatalf("first migration: %v", err)
		}
		secret := "synth_refused_text_secret"
		err := st.MigrateSet(ctx, fstest.MapFS{"migrations/0001_synth_first.up.sql": file("create table " + secret + " (id integer)")})
		if err == nil || !strings.HasPrefix(err.Error(), refusedBeforeApplyPrefix) {
			t.Fatalf("expected a refusal before apply, got %v", err)
		}
		m := classifyMigrateFailure(err, nil, 3*time.Millisecond)
		if m.Phase != "refused_before_apply" || m.MigrationVersion != nil || !m.IdentityRefusalPresent ||
			intValue(m.FirstRefusalRecordedVersion) != 1 || m.PgErrorPresent || m.SQLState != nil || m.ContextState != "active" {
			t.Fatalf("unexpected metadata: %+v", m)
		}
		exportedFrame(t, m, err.Error(), secret, "synth_first", "create table")
	})

	t.Run("load refusal before apply", func(t *testing.T) {
		st := openFresh("infra7301_v5_meta_load")
		secret := "synth_load_name_secret"
		err := st.MigrateSet(ctx, fstest.MapFS{"migrations/" + secret + ".up.sql": file("select 1")})
		if err == nil || !strings.Contains(err.Error(), secret) {
			t.Fatalf("expected a load refusal naming the file, got %v", err)
		}
		m := classifyMigrateFailure(err, nil, time.Millisecond)
		if m.Phase != "refused_before_apply" || m.MigrationVersion != nil || m.IdentityRefusalPresent ||
			m.FirstRefusalRecordedVersion != nil || m.PgErrorPresent || m.LockTimeoutPresent {
			t.Fatalf("unexpected metadata: %+v", m)
		}
		exportedFrame(t, m, err.Error(), secret)
	})

	t.Run("apply failure with allowlisted SQLSTATE", func(t *testing.T) {
		st := openFresh("infra7301_v5_meta_apply")
		secret := "synth_missing_table_secret"
		err := st.MigrateSet(ctx, fstest.MapFS{
			"migrations/0001_synth_ok.up.sql":             file("create table synth_ok (id integer)"),
			"migrations/20261210003399_synth_fail.up.sql": file("select synth_column_secret from " + secret),
		})
		var pgErr *pgconn.PgError
		if err == nil || !errors.As(err, &pgErr) || !strings.Contains(err.Error(), secret) {
			t.Fatalf("expected a Postgres apply failure naming the relation, got %v", err)
		}
		m := classifyMigrateFailure(err, nil, 7*time.Millisecond)
		if m.Phase != "apply" || intValue(m.MigrationVersion) != 20261210003399 || !m.PgErrorPresent ||
			strValue(m.SQLState) != "42P01" || m.IdentityRefusalPresent || m.NumericMetadataWithheld {
			t.Fatalf("unexpected metadata: %+v", m)
		}
		exportedFrame(t, m, err.Error(), pgErr.Message, secret, "synth_column_secret", "select ")
	})

	t.Run("apply failure with message, detail and withheld SQLSTATE", func(t *testing.T) {
		st := openFresh("infra7301_v5_meta_raise")
		message, detail := "SYNTH_MESSAGE_SECRET", "SYNTH_DETAIL_SECRET"
		err := st.MigrateSet(ctx, fstest.MapFS{
			"migrations/0001_synth_raise.up.sql": file("do $$ begin raise exception '" + message + "' using detail = '" + detail + "', errcode = '22012'; end $$"),
		})
		var pgErr *pgconn.PgError
		if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "22012" || pgErr.Detail != detail || !strings.Contains(err.Error(), message) {
			t.Fatalf("expected the raised Postgres error, got %v", err)
		}
		m := classifyMigrateFailure(err, nil, time.Millisecond)
		if m.Phase != "apply" || intValue(m.MigrationVersion) != 1 || !m.PgErrorPresent || strValue(m.SQLState) != otherSQLStateWithheld {
			t.Fatalf("unexpected metadata: %+v", m)
		}
		exportedFrame(t, m, err.Error(), message, detail, "raise exception", "22012")
	})
}

// TestFailureMetadataTypedContextAndBounds covers typed errors, context states and numeric bounds
// with constructed error values, and the allowlist's refusals of nonconforming frames.
func TestFailureMetadataTypedContextAndBounds(t *testing.T) {
	secret := "SYNTH_LOCK_SECRET"
	lock := &pgmigrate.LockTimeoutError{Migration: "20261210003352_" + secret + ".up.sql", RunDeadline: true,
		Err: &pgconn.PgError{Code: "57014", Message: secret}}
	m := classifyMigrateFailure(fmt.Errorf("apply migration 20261210003352: execute migration: %w", lock), context.DeadlineExceeded, 2*time.Second)
	if m.Phase != "apply" || intValue(m.MigrationVersion) != 20261210003352 || !m.LockTimeoutPresent || m.LockRunDeadline == nil ||
		!*m.LockRunDeadline || strValue(m.SQLState) != "57014" || m.ContextState != "deadline_exceeded" || m.MigrationElapsedMS != 2000 {
		t.Fatalf("lock timeout metadata: %+v", m)
	}
	exportedFrame(t, m, secret)

	m = classifyMigrateFailure(fmt.Errorf("migrations refused, none applied: read the table: %w", context.Canceled), context.Canceled, -time.Second)
	if m.Phase != "refused_before_apply" || !m.ChainCanceled || m.ChainDeadlineExceeded || m.ContextState != "canceled" || m.MigrationElapsedMS != 0 {
		t.Fatalf("canceled metadata: %+v", m)
	}
	exportedFrame(t, m)

	m = classifyMigrateFailure(fmt.Errorf("apply migration 7: %w", context.DeadlineExceeded), nil, time.Millisecond)
	if !m.ChainDeadlineExceeded || m.ContextState != "active" || intValue(m.MigrationVersion) != 7 {
		t.Fatalf("chain deadline metadata: %+v", m)
	}

	m = classifyMigrateFailure(errors.New("apply migration 99999999999999999: "+secret), nil, 0)
	if m.Phase != "apply" || m.MigrationVersion != nil || !m.NumericMetadataWithheld {
		t.Fatalf("out-of-range version metadata: %+v", m)
	}
	exportedFrame(t, m, secret)

	for _, text := range []string{"apply migration 0123: x", "apply migration 12x: x", "apply migration : x", "migrate: store pool required", "lock migrations: x"} {
		if m := classifyMigrateFailure(errors.New(text), nil, 0); m.Phase != "other" || m.MigrationVersion != nil {
			t.Fatalf("%q classified as %+v", text, m)
		}
	}

	refused := fmt.Errorf("%s%w", refusedBeforeApplyPrefix, errors.Join(
		&pgmigrate.Refusal{Recorded: pgmigrate.Recorded{Version: 20261210003352}},
		&pgmigrate.Refusal{Recorded: pgmigrate.Recorded{Version: 5}}))
	if m := classifyMigrateFailure(refused, nil, 0); !m.IdentityRefusalPresent || intValue(m.FirstRefusalRecordedVersion) != 20261210003352 {
		t.Fatalf("refusal metadata: %+v", m)
	}

	m = classifyMigrateFailure(&pgconn.PgError{Code: "XX000", Message: secret}, nil, 0)
	if m.Phase != "other" || strValue(m.SQLState) != otherSQLStateWithheld {
		t.Fatalf("unlisted SQLSTATE metadata: %+v", m)
	}
	exportedFrame(t, m, secret, "XX000")

	largest := failureMetadata{Phase: "refused_before_apply", MigrationVersion: ptrInt(maxJSONSafeInteger),
		MigrationElapsedMS: int64(time.Duration(1<<63-1) / time.Millisecond), ContextState: "deadline_exceeded",
		ChainDeadlineExceeded: true, ChainCanceled: true, PgErrorPresent: true, SQLState: ptrStr(otherSQLStateWithheld),
		LockTimeoutPresent: true, LockRunDeadline: ptrBool(true), IdentityRefusalPresent: true,
		FirstRefusalRecordedVersion: ptrInt(maxJSONSafeInteger), NumericMetadataWithheld: true}
	largestRaw, _ := json.Marshal(failedFrame(largest))
	if len(largestRaw) > 4096 {
		t.Fatalf("largest frame is %d bytes", len(largestRaw))
	}

	conforming := exportedFrame(t, classifyMigrateFailure(errors.New("apply migration 9: x"), nil, 0))
	var frame map[string]any
	_ = json.Unmarshal([]byte(conforming), &frame)
	tamper := func(change func(frame, meta map[string]any)) string {
		var copyFrame map[string]any
		_ = json.Unmarshal([]byte(conforming), &copyFrame)
		meta, _ := copyFrame["failure_metadata"].(map[string]any)
		change(copyFrame, meta)
		raw, _ := json.Marshal(copyFrame)
		return string(raw)
	}
	nonconforming := []string{
		tamper(func(_, meta map[string]any) { meta["error_text"] = secret }),
		tamper(func(_, meta map[string]any) { meta["pg_error_present"] = true; meta["sqlstate"] = secret }),
		tamper(func(_, meta map[string]any) { meta["phase"] = "other" }),
		tamper(func(_, meta map[string]any) { meta["phase"] = secret }),
		tamper(func(_, meta map[string]any) { meta["migration_version"] = 1e17 }),
		tamper(func(frame, _ map[string]any) { delete(frame, "failure_metadata") }),
		tamper(func(frame, _ map[string]any) { frame["status"] = "ok" }),
		tamper(func(_, meta map[string]any) {
			meta["phase"] = "refused_before_apply"
			meta["migration_version"] = nil
			meta["context_state"] = strings.Repeat("x", 5000)
		}),
	}
	for i, withheld := range jqVerdicts(t, nonconforming...) {
		if !withheld {
			t.Fatalf("allowlist accepted nonconforming frame %d", i)
		}
	}
	if _, ok := frame["failure_metadata"]; !ok {
		t.Fatalf("migrate_failed frame carries no failure_metadata")
	}
	okRaw, _ := json.Marshal(migrateFrame{Record: "disposable-copy-migrated", Status: "ok", Database: requiredDisposableDBName,
		MigrationBefore: requiredInitialMigration, MigrationAfter: 20261210003352, StderrDetail: "withheld-by-policy"})
	if bytes.Contains(okRaw, []byte("failure_metadata")) || jqVerdicts(t, string(okRaw))[0] {
		t.Fatalf("success frame must omit failure_metadata and conform: %s", okRaw)
	}
}
