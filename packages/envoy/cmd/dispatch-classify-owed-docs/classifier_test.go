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
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func mustEncodeMarkdownUpdate(t *testing.T, markdown string) []byte {
	t.Helper()
	update, err := docs.EncodeSyntheticMarkdownUpdateForDiag(markdown)
	if err != nil {
		t.Fatalf("encode synthetic markdown: %v", err)
	}
	return update
}

func mustCanonicalMarkdown(t *testing.T, markdown string) string {
	t.Helper()
	rendered, _, err := pmdoc.RenderingOf(markdown)
	if err != nil {
		t.Fatalf("render synthetic markdown: %v", err)
	}
	return rendered
}

func syntheticSecrets() []string {
	return []string{
		strings.Join([]string{"SYNTH", "DOC", "BODY", "ALPHA"}, "_"),
		strings.Join([]string{"SYNTH", "SECRET", "TOKEN", "9999"}, "_"),
		"https://" + strings.Join([]string{"user", "pass"}, ":") + "@private.example/secret",
	}
}

// TestHelperWorkerProcess is invoked only as an isolated subprocess by classifier tests.
// worker runs the real CLI worker; hang spins without checking context; outer-coordinator
// runs the isolated-worker path under the real shell timeout.
func TestHelperWorkerProcess(t *testing.T) {
	mode := os.Getenv("CLASSIFIER_TEST_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "hang":
		// Emit synthetic body/secret noise, then spin without checking context.
		_, _ = fmt.Fprintln(os.Stdout, "unstructured hang leakage: "+syntheticSecrets()[0])
		_, _ = fmt.Fprintln(os.Stderr, "unstructured hang error: "+syntheticSecrets()[1])
		if path := os.Getenv("CLASSIFIER_TEST_PID_FILE"); path != "" {
			if err := os.WriteFile(path, []byte(fmt.Sprint(os.Getpid())), 0600); err != nil {
				os.Exit(3)
			}
		}
		for {
			_ = 1 + 1
		}
	case "outer-coordinator":
		workerCommandFn = func(workerInvocation) (*exec.Cmd, error) {
			self, err := os.Executable()
			if err != nil {
				return nil, err
			}
			cmd := exec.Command(self, "-test.run=^TestHelperWorkerProcess$")
			cmd.Env = append(os.Environ(), "CLASSIFIER_TEST_HELPER=hang")
			return cmd, nil
		}
		runIsolatedWorker(workerInvocation{artifactID: docs.OwedClassifierAllowedIDs[0]}, time.Minute)
		os.Exit(4)
	case "worker":
		var workerArgs []string
		for i, a := range os.Args {
			if a == "--" && i+1 < len(os.Args) {
				workerArgs = os.Args[i+1:]
				break
			}
		}
		os.Exit(run(context.Background(), workerArgs, os.Getenv("DATABASE_URL"), os.Stdout, os.Stderr))
	}
}

func TestOwedClassifierSyntheticCasesAndExportSafety(t *testing.T) {
	ctx := context.Background()
	secrets := syntheticSecrets()
	secretBody := secrets[0] + " " + secrets[1] + " " + secrets[2]

	// Case 1: Same renderer (7), byte equal, artifact_versions.content is NULL yet real CRDT state exists.
	live1 := mustCanonicalMarkdown(t, "Paragraph containing "+secretBody+".")
	upd1 := mustEncodeMarkdownUpdate(t, live1)
	res1 := docs.ClassifyOwedSnapshot(ctx, docs.OwedClassifierAllowedIDs[0], docs.OwedSnapshotInput{
		ArtifactExists:             true,
		ArtifactKindRaw:            "doc",
		HasIssueOwner:              true,
		HasProjectOwner:            true,
		BlockVersionRowExists:      true,
		VersionCount:               1,
		HasLatestMarkdownVersion:   true,
		LatestVersion:              new(1),
		StoredMarkdown:             live1,
		LatestContentIsNull:        new(true),
		LatestRendererVersion:      new(pmdoc.RendererVersion),
		LatestDocUpdateVersion:     new(int64(1)),
		LatestRecordedHeadVersion:  new(int64(1)),
		LatestRecordedDocUpdateRow: new("42"),
		StateStamp:                 docs.DocumentStamp{Version: 1, Row: "42"},
		StateUpdateRowCount:        1,
		StateUpdateTotalBytes:      int64(len(upd1)),
		StateMaxUpdateVersion:      1,
		Updates:                    docs.NewSyntheticUpdatesForDiag(ctx, [][]byte{upd1}),
	})
	if res1.Status != "classified" || !res1.HasState || res1.LatestContentIsNull == nil || !*res1.LatestContentIsNull {
		t.Fatalf("case 1: expected has_state=true even when content is null, got %+v", res1)
	}
	if res1.ByteEqual == nil || !*res1.ByteEqual || res1.OtherRenderer == nil || *res1.OtherRenderer || res1.HoldsRendering == nil || !*res1.HoldsRendering {
		t.Fatalf("case 1: expected byte_equal=true other_renderer=false holds_rendering=true, got %+v", res1)
	}

	// Case 2: Same renderer (7), trailing-LF-only difference -> byte_equal=false, same_rendering_direct=true, holds_rendering=false.
	res2 := docs.ClassifyOwedSnapshot(ctx, docs.OwedClassifierAllowedIDs[1], docs.OwedSnapshotInput{
		ArtifactExists:           true,
		ArtifactKindRaw:          "doc",
		HasLatestMarkdownVersion: true,
		LatestVersion:            new(1),
		StoredMarkdown:           live1 + "\n\n",
		LatestContentIsNull:      new(true),
		LatestRendererVersion:    new(pmdoc.RendererVersion),
		LatestDocUpdateVersion:   new(int64(1)),
		StateStamp:               docs.DocumentStamp{Version: 1, Row: "42"},
		StateUpdateRowCount:      1,
		StateUpdateTotalBytes:    int64(len(upd1)),
		StateMaxUpdateVersion:    1,
		Updates:                  docs.NewSyntheticUpdatesForDiag(ctx, [][]byte{upd1}),
	})
	if res2.ByteEqual == nil || *res2.ByteEqual || res2.SameRenderingDirect == nil || !*res2.SameRenderingDirect || res2.HoldsRendering == nil || *res2.HoldsRendering {
		t.Fatalf("case 2: expected trailing-LF mismatch under same renderer, got %+v", res2)
	}

	// Case 3: Unstamped, non-canonical bullet list -> other_renderer=true, readback matches, holds_rendering=true.
	live3 := "- item " + secrets[0] + "\n- item " + secrets[1]
	stored3 := "* item " + secrets[0] + "\n* item " + secrets[1]
	upd3 := mustEncodeMarkdownUpdate(t, live3)
	res3 := docs.ClassifyOwedSnapshot(ctx, docs.OwedClassifierAllowedIDs[2], docs.OwedSnapshotInput{
		ArtifactExists:           true,
		ArtifactKindRaw:          "doc",
		HasLatestMarkdownVersion: true,
		LatestVersion:            new(2),
		StoredMarkdown:           stored3,
		LatestContentIsNull:      new(true),
		LatestRendererVersion:    nil,
		LatestDocUpdateVersion:   new(int64(2)),
		StateStamp:               docs.DocumentStamp{Version: 2, Row: "99"},
		StateUpdateRowCount:      1,
		StateUpdateTotalBytes:    int64(len(upd3)),
		StateMaxUpdateVersion:    2,
		Updates:                  docs.NewSyntheticUpdatesForDiag(ctx, [][]byte{upd3}),
	})
	if res3.ReadbackParseStatus != "ok" || res3.ReadbackRenderStatus != "ok" || res3.ReadbackSameRendering == nil || !*res3.ReadbackSameRendering || res3.HoldsRendering == nil || !*res3.HoldsRendering {
		t.Fatalf("case 3: expected readback match and holds_rendering=true, got %+v", res3)
	}

	// Case 4: Unstamped, legacy block HTML -> readback_parse_status=err_block_html, holds_rendering=false.
	storedHTML := "<div>" + secretBody + "</div>\n"
	res4 := docs.ClassifyOwedSnapshot(ctx, docs.OwedClassifierAllowedIDs[3], docs.OwedSnapshotInput{
		ArtifactExists:                    true,
		ArtifactKindRaw:                   "doc",
		HasLatestMarkdownVersion:          true,
		LatestVersion:                     new(53),
		StoredMarkdown:                    storedHTML,
		LatestContentIsNull:               new(true),
		LatestRendererVersion:             nil,
		LatestDocUpdateVersion:            new(int64(5)),
		StateStamp:                        docs.DocumentStamp{Version: 7, Row: "100"},
		StateUpdateRowCount:               3,
		StateUpdateTotalBytes:             int64(len(upd1)),
		StateMaxUpdateVersion:             7,
		StateUpdatesAfterDocUpdateVersion: new(2),
		StateContentUpdatesAfterDocUpdate: new(2),
		Updates:                           docs.NewSyntheticUpdatesForDiag(ctx, [][]byte{upd1}),
	})
	if res4.ReadbackParseStatus != "err_block_html" || res4.ReadbackRenderStatus != "not_attempted" || res4.HoldsRendering == nil || *res4.HoldsRendering {
		t.Fatalf("case 4: expected err_block_html and holds_rendering=false, got %+v", res4)
	}

	// Case 5: Cooperative expired context stops before fold/render (no silent `_ = ctx`).
	canceledCtx, cancelNow := context.WithCancel(ctx)
	cancelNow()
	resCanceled := docs.ClassifyOwedSnapshot(canceledCtx, docs.OwedClassifierAllowedIDs[0], docs.OwedSnapshotInput{
		ArtifactExists:           true,
		ArtifactKindRaw:          "doc",
		HasLatestMarkdownVersion: true,
		LatestVersion:            new(1),
		StoredMarkdown:           live1,
		LatestDocUpdateVersion:   new(int64(1)),
		StateStamp:               docs.DocumentStamp{Version: 1, Row: "1"},
		Updates:                  docs.NewSyntheticUpdatesForDiag(canceledCtx, [][]byte{upd1}),
	})
	if resCanceled.Status != "context_canceled" || resCanceled.FoldStatus != "not_attempted" {
		t.Fatalf("case 5: expected context_canceled before fold, got %+v", resCanceled)
	}

	// Case 6: Over-limit state_bytes_over_limit, no_state, unloadable, missing, disallowed UUID.
	resOver := docs.ClassifyOwedSnapshot(ctx, docs.OwedClassifierAllowedIDs[0], docs.OwedSnapshotInput{
		ArtifactExists:     true,
		ArtifactKindRaw:    "doc",
		FoldStatusOverride: "state_bytes_over_limit",
	})
	if resOver.Status != "partial" || resOver.FoldStatus != "state_bytes_over_limit" {
		t.Fatalf("case 6a: expected state_bytes_over_limit, got %+v", resOver)
	}

	resUnloadable := docs.ClassifyOwedSnapshot(ctx, docs.OwedClassifierAllowedIDs[0], docs.OwedSnapshotInput{
		ArtifactExists:           true,
		ArtifactKindRaw:          "doc",
		HasLatestMarkdownVersion: true,
		LatestVersion:            new(1),
		StoredMarkdown:           live1,
		LatestDocUpdateVersion:   new(int64(1)),
		StateStamp:               docs.DocumentStamp{Version: 1, Row: "1"},
		StateUpdateRowCount:      1,
		StateUpdateTotalBytes:    8,
		StateMaxUpdateVersion:    1,
		Updates:                  docs.NewSyntheticUpdatesForDiag(ctx, [][]byte{{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}}),
	})
	if resUnloadable.FoldStatus != "unloadable" || resUnloadable.HasState {
		t.Fatalf("case 6b: expected unloadable, got %+v", resUnloadable)
	}

	// Build a full report and verify strict Go validator + jq allowlist parity + secret withholding.
	pre := docs.OwedClassifierPreflight{
		Status:                   "ok",
		DatabaseState:            "verified_disposable_copy_migrated_to_de491400",
		ReadOnlyVerified:         true,
		DatabaseNameVerified:     true,
		ObservedDatabase:         docs.OwedClassifierDisposableDatabase,
		ObservedMigration:        docs.OwedClassifierExpectedMigration,
		ExpectedMigration:        docs.OwedClassifierExpectedMigration,
		UnappliedMigrationsCount: 0,
		BlockSchemaInstalled:     true,
		StoreBlockSchemaVersion:  1,
	}
	report := docs.NewOwedClassificationReport(pre, 4, docs.OwedClassifierOptions{
		ClassifierPatchSHA256: strings.Repeat("a", 64),
		SeedDumpSHA256:        strings.Repeat("b", 64),
	})
	for _, d := range []docs.OwedDocumentClassification{res1, res2, res3, res4} {
		docs.AppendOwedDocumentClassification(&report, d)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	if err := docs.ValidateOwedClassificationReport(raw); err != nil {
		t.Fatalf("ValidateOwedClassificationReport rejected valid report: %v", err)
	}
	for _, secret := range secrets {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("synthetic secret leaked into exported JSON")
		}
	}

	var tampered map[string]any
	_ = json.Unmarshal(raw, &tampered)
	tampered["unexpected_extra"] = secretBody
	badExtraRaw, _ := json.Marshal(tampered)
	if err := docs.ValidateOwedClassificationReport(badExtraRaw); err == nil {
		t.Fatalf("validator accepted extra key")
	}
	delete(tampered, "unexpected_extra")
	tampered["status"] = "arbitrary error text: " + secrets[1]
	badStatusRaw, _ := json.Marshal(tampered)
	if err := docs.ValidateOwedClassificationReport(badStatusRaw); err == nil {
		t.Fatalf("validator accepted arbitrary status text")
	}

	filterPath := filepath.Join("..", "..", "loadtest", "jobs", "classify-output-allowlist.jq")
	cmd := exec.Command("jq", "-Rc", "-f", filterPath)
	cmd.Stdin = bytes.NewReader([]byte(string(raw) + "\n" + string(badExtraRaw) + "\n" + string(badStatusRaw) + "\n"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("jq filter failed: %v (%s)", err, string(out))
	}
	for _, secret := range secrets {
		if strings.Contains(string(out), secret) {
			t.Fatalf("synthetic secret escaped jq filter")
		}
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 3 {
		t.Fatalf("want 3 lines, got %d", len(lines))
	}
	var l0, l1, l2 map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &l0)
	_ = json.Unmarshal([]byte(lines[1]), &l1)
	_ = json.Unmarshal([]byte(lines[2]), &l2)
	if l0["record_withheld"] != false || l1["record_withheld"] != true || l2["record_withheld"] != true {
		t.Fatalf("unexpected jq withholding: %s | %s | %s", lines[0], lines[1], lines[2])
	}
}

func TestOwedClassifierSyntheticPostgresReadOnlyHangKillAndDBBinding(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("LEGION_TEST_PG_DSN"))
	if baseDSN == "" {
		t.Skip("LEGION_TEST_PG_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	adminConn, err := pgx.Connect(ctx, baseDSN)
	if err != nil {
		t.Fatalf("connect admin testpg: %v", err)
	}
	defer adminConn.Close(context.Background())

	dbName := fmt.Sprintf("classify_synth_%d", time.Now().UnixNano())
	if _, err := adminConn.Exec(ctx, "create database "+dbName); err != nil {
		t.Fatalf("create synthetic db: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		_, _ = adminConn.Exec(cleanCtx, "drop database if exists "+dbName+" with (force)")
	})

	cfg, err := pgx.ParseConfig(baseDSN)
	if err != nil {
		t.Fatalf("parse base DSN: %v", err)
	}
	testDSN := fmt.Sprintf("postgres://%s@%s:%d/%s?sslmode=disable", cfg.User, cfg.Host, cfg.Port, dbName)

	seedConn, err := pgx.Connect(ctx, testDSN)
	if err != nil {
		t.Fatalf("connect synthetic seed db: %v", err)
	}
	defer seedConn.Close(context.Background())

	// Create exact de491400 schema tables queried by classifyOneFromDB and readStoredLog (zero WASM migrate overhead in 8 GiB pod).
	for _, ddl := range []string{
		`create table public.schema_migrations (version bigint primary key)`,
		`insert into public.schema_migrations (version) select g from generate_series(1, 539) g union all select 20261210003352`,
		`create table public.artifacts (id uuid primary key, issue_key text, project_key text, slug text not null, name text not null, kind text not null, created_by jsonb not null)`,
		`create table public.artifact_retirements (artifact_id uuid primary key references public.artifacts(id) on delete cascade)`,
		`create table public.document_block_versions (artifact_id uuid primary key references public.artifacts(id) on delete cascade, version integer, store_version integer, store_owed_at timestamptz)`,
		`create table public.doc_settlements_pending (artifact_id uuid primary key references public.artifacts(id) on delete cascade, marked_at timestamptz not null default now())`,
		`create table public.doc_checkpoints (artifact_id uuid primary key references public.artifacts(id) on delete cascade, ceiling bigint not null, state bytea)`,
		`create table public.artifact_versions (id uuid primary key default gen_random_uuid(), artifact_id uuid not null references public.artifacts(id), number integer not null, markdown text, content bytea, renderer_version integer, doc_update_version bigint not null default 0, head_version bigint, doc_update_row text, created_at timestamptz not null default now(), unique (artifact_id, number))`,
		`create table public.doc_updates (artifact_id uuid not null references public.artifacts(id), version bigint not null, update bytea not null, content_changed boolean not null default true, created_at timestamptz not null default now(), primary key (artifact_id, version))`,
	} {
		if _, err := seedConn.Exec(ctx, ddl); err != nil {
			t.Fatalf("synthetic DDL failed: %v", err)
		}
	}

	secrets := syntheticSecrets()
	secretBody := secrets[0] + " " + secrets[1] + " " + secrets[2]

	type synthDoc struct {
		id              string
		slug            string
		storedMarkdown  string
		liveMarkdown    string
		rendererVersion *int
		docUpdateVer    int64
		stateHeadVer    int64
	}
	cases := []synthDoc{
		{
			id:              docs.OwedClassifierAllowedIDs[0],
			slug:            "doc-0",
			storedMarkdown:  mustCanonicalMarkdown(t, "Exact match "+secretBody),
			liveMarkdown:    mustCanonicalMarkdown(t, "Exact match "+secretBody),
			rendererVersion: new(pmdoc.RendererVersion),
			docUpdateVer:    1,
			stateHeadVer:    1,
		},
		{
			id:              docs.OwedClassifierAllowedIDs[1],
			slug:            "doc-1",
			storedMarkdown:  "* bullet " + secrets[0] + "\n* bullet " + secrets[1],
			liveMarkdown:    "- bullet " + secrets[0] + "\n- bullet " + secrets[1],
			rendererVersion: nil,
			docUpdateVer:    1,
			stateHeadVer:    1,
		},
		{
			id:              docs.OwedClassifierAllowedIDs[2],
			slug:            "doc-2",
			storedMarkdown:  "<div>" + secretBody + "</div>",
			liveMarkdown:    "Clean paragraph " + secrets[0],
			rendererVersion: nil,
			docUpdateVer:    1,
			stateHeadVer:    1,
		},
		{
			id:              docs.OwedClassifierAllowedIDs[3],
			slug:            "doc-3",
			storedMarkdown:  "Old paragraph " + secrets[0],
			liveMarkdown:    "# New heading " + secrets[1],
			rendererVersion: nil,
			docUpdateVer:    1,
			stateHeadVer:    2,
		},
	}
	for _, c := range cases {
		if _, err := seedConn.Exec(ctx, `
			insert into public.artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1::uuid, 'SYNTH-1', 'SYNTH', $2, $2 || '.md', 'doc', '{"kind":"person","id":"tester"}'::jsonb)
		`, c.id, c.slug); err != nil {
			t.Fatalf("insert artifact %s: %v", c.slug, err)
		}
		if _, err := seedConn.Exec(ctx, `insert into public.document_block_versions (artifact_id, version) values ($1::uuid, null)`, c.id); err != nil {
			t.Fatalf("insert block version %s: %v", c.slug, err)
		}
		if _, err := seedConn.Exec(ctx, `
			insert into public.artifact_versions (artifact_id, number, markdown, content, renderer_version, doc_update_version)
			values ($1::uuid, 1, $2, null, $3, $4)
		`, c.id, c.storedMarkdown, c.rendererVersion, c.docUpdateVer); err != nil {
			t.Fatalf("insert artifact_version %s: %v", c.slug, err)
		}
		upd := mustEncodeMarkdownUpdate(t, c.liveMarkdown)
		if _, err := seedConn.Exec(ctx, `
			insert into public.doc_updates (artifact_id, version, update, content_changed)
			values ($1::uuid, $2, $3, true)
		`, c.id, c.stateHeadVer, upd); err != nil {
			t.Fatalf("insert doc_updates %s: %v", c.slug, err)
		}
	}
	_ = seedConn.Close(context.Background())
	// Database-level read-only enforcement (mirroring Stage 6 of classify-owed-docs.sh).
	if _, err := adminConn.Exec(ctx, "alter database "+dbName+" set default_transaction_read_only = on"); err != nil {
		t.Fatalf("set db read-only: %v", err)
	}

	// Prove write is refused with SQLSTATE 25006 even without explicit session param.
	plainConn, err := pgx.Connect(ctx, testDSN)
	if err != nil {
		t.Fatalf("connect db-ro: %v", err)
	}
	_, writeErr := plainConn.Exec(ctx, `update public.document_block_versions set version = 1`)
	_ = plainConn.Close(context.Background())
	var pgErr *pgconn.PgError
	if !errors.As(writeErr, &pgErr) || pgErr.Code != "25006" {
		t.Fatalf("expected SQLSTATE 25006 read-only refusal, got %v", writeErr)
	}

	// Wire isolated subprocess workers through TestHelperWorkerProcess.
	origBuilder := workerCommandFn
	origPerDoc := perDocHardTimeoutOverride
	origTotal := totalHardTimeoutOverride
	t.Cleanup(func() {
		workerCommandFn = origBuilder
		perDocHardTimeoutOverride = origPerDoc
		totalHardTimeoutOverride = origTotal
	})

	// Subtest A: Default --expected-database (dispatch_replay_classify_de491400) refuses mismatched DB name!
	var mismatchOut, mismatchErr bytes.Buffer
	code := run(ctx, []string{
		"--patch-sha256=" + strings.Repeat("c", 64),
		"--seed-sha256=" + strings.Repeat("d", 64),
	}, testDSN, &mismatchOut, &mismatchErr)
	if code == 0 {
		t.Fatalf("expected nonzero exit when current_database() != expected-database")
	}
	var mismatchReport docs.OwedClassificationReport
	if err := json.Unmarshal(bytes.TrimSpace(mismatchOut.Bytes()), &mismatchReport); err != nil {
		t.Fatalf("unmarshal mismatch report: %v (stderr=%q)", err, mismatchErr.String())
	}
	if mismatchReport.Status != "disallowed_database_name" || mismatchReport.DatabaseNameVerified || mismatchReport.DatabaseState != "unverified" || len(mismatchReport.Documents) != 0 {
		t.Fatalf("unexpected mismatch report: %+v", mismatchReport)
	}

	// Subtest B: Matching --expected-database runs real isolated per-doc workers cleanly and passes Go + jq allowlists.
	workerCommandFn = func(inv workerInvocation) (*exec.Cmd, error) {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		cmd := exec.Command(self, "-test.run=^TestHelperWorkerProcess$", "--",
			"--worker-artifact="+inv.artifactID,
			"--expected-database="+inv.expectedDB,
			"--skip-schema-install",
			fmt.Sprintf("--expected-migration=%d", inv.expectedMigration))
		cmd.Env = append(os.Environ(), "CLASSIFIER_TEST_HELPER=worker", "DATABASE_URL="+inv.envDSN)
		return cmd, nil
	}

	var stdout, stderr bytes.Buffer
	code = run(ctx, []string{
		"--expected-database=" + dbName,
		"--skip-schema-install",
		"--patch-sha256=" + strings.Repeat("c", 64),
		"--seed-sha256=" + strings.Repeat("d", 64),
	}, testDSN, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("CLI coordinator failed: code=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if err := docs.ValidateOwedClassificationReport(raw); err != nil {
		t.Fatalf("ValidateOwedClassificationReport failed: %v", err)
	}
	for _, secret := range secrets {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("synthetic secret leaked into coordinator report")
		}
	}
	var report docs.OwedClassificationReport
	_ = json.Unmarshal(raw, &report)
	if report.Status != "ok" || !report.ReadOnlyVerified || !report.DatabaseNameVerified || report.ObservedDatabase != "synthetic_test_database" || report.DocumentsClassified != 4 {
		t.Fatalf("unexpected verified report header: %+v", report)
	}

	// Subtest C: Synthetic CPU-bound hang on document 2 is killed via SIGKILL and reaped (ESRCH),
	// preserving fixed safe failure status while documents 0, 1, 3 still classify cleanly.
	perDocHardTimeoutOverride = 400 * time.Millisecond
	totalHardTimeoutOverride = 30 * time.Second
	lastKilledWorkerPID = 0
	workerCommandFn = func(inv workerInvocation) (*exec.Cmd, error) {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		if inv.artifactID == docs.OwedClassifierAllowedIDs[2] {
			cmd := exec.Command(self, "-test.run=^TestHelperWorkerProcess$")
			cmd.Env = append(os.Environ(), "CLASSIFIER_TEST_HELPER=hang")
			return cmd, nil
		}
		cmd := exec.Command(self, "-test.run=^TestHelperWorkerProcess$", "--",
			"--worker-artifact="+inv.artifactID,
			"--expected-database="+inv.expectedDB,
			"--skip-schema-install",
			fmt.Sprintf("--expected-migration=%d", inv.expectedMigration))
		cmd.Env = append(os.Environ(), "CLASSIFIER_TEST_HELPER=worker", "DATABASE_URL="+inv.envDSN)
		return cmd, nil
	}

	var hangOut, hangErr bytes.Buffer
	code = run(ctx, []string{
		"--expected-database=" + dbName,
		"--skip-schema-install",
		"--patch-sha256=" + strings.Repeat("c", 64),
		"--seed-sha256=" + strings.Repeat("d", 64),
	}, testDSN, &hangOut, &hangErr)
	if code == 0 || hangErr.Len() != 0 {
		t.Fatalf("hang run must exit nonzero with empty stderr, got code=%d stderr=%q", code, hangErr.String())
	}
	if lastKilledWorkerPID <= 0 {
		t.Fatalf("expected killed worker PID to be recorded")
	}
	// Verify owned CPU-bound child process is actually dead and reaped (ESRCH).
	if err := syscall.Kill(lastKilledWorkerPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("hung child PID %d still alive after SIGKILL: %v", lastKilledWorkerPID, err)
	}

	hangRaw := bytes.TrimSpace(hangOut.Bytes())
	if err := docs.ValidateOwedClassificationReport(hangRaw); err != nil {
		t.Fatalf("hang report failed Go validator: %v", err)
	}
	for _, secret := range secrets {
		if strings.Contains(string(hangRaw), secret) {
			t.Fatalf("synthetic secret from hung child leaked into report")
		}
	}
	var hangReport docs.OwedClassificationReport
	_ = json.Unmarshal(hangRaw, &hangReport)
	if hangReport.Status != "partial" || hangReport.DocumentsClassified != 3 || hangReport.DocumentsPartialOrFailed != 1 {
		t.Fatalf("unexpected hang summary: %+v", hangReport)
	}
	if hangReport.Documents[2].Status != "per_document_deadline_exceeded" {
		t.Fatalf("expected per_document_deadline_exceeded on doc 2, got %s", hangReport.Documents[2].Status)
	}

	// Verify jq allowlist accepts the partial hang report cleanly.
	filterPath := filepath.Join("..", "..", "loadtest", "jobs", "classify-output-allowlist.jq")
	jqCmd := exec.Command("jq", "-Rc", "-f", filterPath)
	jqCmd.Stdin = bytes.NewReader(hangOut.Bytes())
	filtered, err := jqCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("jq allowlist failed on hang report: %v (%s)", err, string(filtered))
	}
	var wrapped map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(filtered), &wrapped); err != nil || wrapped["record_withheld"] != false {
		t.Fatalf("jq allowlist withheld valid hang report: %s", string(filtered))
	}
}

func TestClassifierKillsHungCPUWorkerAndReapsProcess(t *testing.T) {
	origBuilder := workerCommandFn
	t.Cleanup(func() { workerCommandFn = origBuilder })
	lastKilledWorkerPID = 0
	workerCommandFn = func(inv workerInvocation) (*exec.Cmd, error) {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		cmd := exec.Command(self, "-test.run=^TestHelperWorkerProcess$")
		cmd.Env = append(os.Environ(), "CLASSIFIER_TEST_HELPER=hang")
		return cmd, nil
	}

	started := time.Now()
	docClass := runIsolatedWorker(workerInvocation{artifactID: docs.OwedClassifierAllowedIDs[2]}, 250*time.Millisecond)
	elapsed := time.Since(started)
	if docClass.Status != "per_document_deadline_exceeded" {
		t.Fatalf("want per_document_deadline_exceeded, got %+v", docClass)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("hung worker took too long to kill: %s", elapsed)
	}
	if lastKilledWorkerPID <= 0 {
		t.Fatalf("expected killed worker PID > 0")
	}
	if err := syscall.Kill(lastKilledWorkerPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("hung worker PID %d still alive after SIGKILL: %v", lastKilledWorkerPID, err)
	}
	raw, err := json.Marshal(docClass)
	if err != nil {
		t.Fatalf("marshal hung doc status: %v", err)
	}
	if err := docs.ValidateOwedDocumentClassification(raw); err != nil {
		t.Fatalf("hung doc status failed validator: %v", err)
	}
	for _, secret := range syntheticSecrets() {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("synthetic secret from hung worker escaped")
		}
	}
}
