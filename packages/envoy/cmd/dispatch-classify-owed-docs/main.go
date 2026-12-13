package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

type fixedErrorFrame struct {
	Record       string `json:"record"`
	Status       string `json:"status"`
	StderrDetail string `json:"stderr_detail"`
}

func emitError(w io.Writer, status string) int {
	b, _ := json.Marshal(fixedErrorFrame{
		Record:       "owed-document-classifier-error",
		Status:       status,
		StderrDetail: "withheld-by-policy",
	})
	_, _ = fmt.Fprintf(w, "%s\n", b)
	return 1
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.limit {
		l.over = true
		rem := l.limit - l.buf.Len()
		if rem > 0 {
			_, _ = l.buf.Write(p[:rem])
		}
		return len(p), nil
	}
	return l.buf.Write(p)
}

type workerInvocation struct {
	artifactID        string
	pgFile            string
	envDSN            string
	expectedDB        string
	expectedMigration int
	skipSchemaInstall bool
}

// workerCommandFn builds the isolated per-document OS child command.
// Replaced only inside *_test.go to prove SIGKILL termination of a hung CPU-bound child.
var workerCommandFn = defaultWorkerCommand

func defaultWorkerCommand(inv workerInvocation) (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	args := []string{
		"--worker-artifact=" + inv.artifactID,
		"--expected-database=" + inv.expectedDB,
		fmt.Sprintf("--expected-migration=%d", inv.expectedMigration),
	}
	if inv.pgFile != "" {
		args = append(args, "--pg-file="+inv.pgFile)
	}
	if inv.skipSchemaInstall {
		args = append(args, "--skip-schema-install")
	}
	cmd := exec.Command(self, args...)
	if inv.pgFile == "" && inv.envDSN != "" {
		cmd.Env = append(os.Environ(), "DATABASE_URL="+inv.envDSN)
	}
	return cmd, nil
}

// lastKilledWorkerPID is recorded only for isolated unit-test verification that a timed-out
// child process was actually killed and reaped (ESRCH). Never emitted in any output.
var lastKilledWorkerPID int

// perDocHardTimeoutOverride and totalHardTimeoutOverride are package-private test seams ONLY.
// No CLI flag can alter the production hard bounds (25s per doc, 120s total).
var (
	perDocHardTimeoutOverride time.Duration
	totalHardTimeoutOverride  time.Duration
)

func runIsolatedWorker(inv workerInvocation, budget time.Duration) docs.OwedDocumentClassification {
	if budget <= 0 {
		return docs.EmptyOwedDocumentClassification(inv.artifactID, "per_document_deadline_exceeded")
	}
	cmd, err := workerCommandFn(inv)
	if err != nil {
		return docs.EmptyOwedDocumentClassification(inv.artifactID, "worker_process_failed")
	}
	// Inherit the coordinator's process group so the outer timeout reaches every worker.
	var outBuf, errBuf limitedBuffer
	outBuf.limit = docs.OwedClassifierMaxOutputBytes
	errBuf.limit = 4096
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	if err := cmd.Start(); err != nil {
		return docs.EmptyOwedDocumentClassification(inv.artifactID, "worker_process_failed")
	}
	pid := cmd.Process.Pid

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	timer := time.NewTimer(budget)
	defer timer.Stop()

	select {
	case err := <-done:
		if err != nil || outBuf.over {
			return docs.EmptyOwedDocumentClassification(inv.artifactID, "worker_process_failed")
		}
		raw := bytes.TrimSpace(outBuf.buf.Bytes())
		if err := docs.ValidateOwedDocumentClassification(raw); err != nil {
			return docs.EmptyOwedDocumentClassification(inv.artifactID, "worker_output_withheld")
		}
		var docClass docs.OwedDocumentClassification
		if err := json.Unmarshal(raw, &docClass); err != nil || docClass.ArtifactID != inv.artifactID {
			return docs.EmptyOwedDocumentClassification(inv.artifactID, "worker_output_withheld")
		}
		return docClass
	case <-timer.C:
		// Rendering stays in this worker process; kill and reap it before continuing.
		_ = cmd.Process.Kill()
		<-done
		lastKilledWorkerPID = pid
		return docs.EmptyOwedDocumentClassification(inv.artifactID, "per_document_deadline_exceeded")
	}
}

func connectReadOnly(ctx context.Context, dsn string) (*pgx.Conn, string) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, "invalid_database_url"
	}
	if !isLoopbackHost(cfg.Host) {
		return nil, "disallowed_database_host"
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["default_transaction_read_only"] = "on"
	cfg.RuntimeParams["application_name"] = "dispatch-classify-owed-docs"
	cfg.ConnectTimeout = 10 * time.Second

	connCtx, cancelConn := context.WithTimeout(ctx, 15*time.Second)
	conn, err := pgx.ConnectConfig(connCtx, cfg)
	cancelConn()
	if err != nil {
		return nil, "db_connect_failed"
	}
	return conn, ""
}

func run(ctx context.Context, args []string, envDSN string, stdout, stderr io.Writer) (exitCode int) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	defer func() {
		if recovered := recover(); recovered != nil {
			exitCode = emitError(stderr, "internal_panic_withheld")
		}
	}()

	fs := flag.NewFlagSet("dispatch-classify-owed-docs", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	pgFile := fs.String("pg-file", "", "")
	outPath := fs.String("out", "", "")
	patchSHA := fs.String("patch-sha256", "", "")
	seedSHA := fs.String("seed-sha256", "", "")
	expectedDB := fs.String("expected-database", docs.OwedClassifierDisposableDatabase, "")
	expectedMigration := fs.Int("expected-migration", docs.OwedClassifierExpectedMigration, "")
	skipSchemaInstall := fs.Bool("skip-schema-install", false, "")
	workerArtifact := fs.String("worker-artifact", "", "")

	if err := fs.Parse(args); err != nil {
		return emitError(stderr, "invalid_arguments")
	}
	if fs.NArg() > 0 {
		return emitError(stderr, "unexpected_positional_arguments")
	}
	if strings.TrimSpace(*expectedDB) == "" {
		return emitError(stderr, "disallowed_database_name")
	}

	dsn := strings.TrimSpace(envDSN)
	if *pgFile != "" {
		raw, err := os.ReadFile(*pgFile)
		if err != nil {
			return emitError(stderr, "pg_file_read_failed")
		}
		dsn = strings.TrimSpace(string(raw))
	}
	if dsn == "" {
		return emitError(stderr, "missing_database_url")
	}

	perDocTimeout := docs.OwedClassifierPerDocHardTimeout
	if perDocHardTimeoutOverride > 0 {
		perDocTimeout = perDocHardTimeoutOverride
	}
	totalTimeout := docs.OwedClassifierTotalHardTimeout
	if totalHardTimeoutOverride > 0 {
		totalTimeout = totalHardTimeoutOverride
	}

	opts := docs.OwedClassifierOptions{
		ClassifierPatchSHA256: *patchSHA,
		SeedDumpSHA256:        *seedSHA,
		ExpectedDatabase:      *expectedDB,
		ExpectedMigration:     *expectedMigration,
		PerDocHardTimeout:     perDocTimeout,
		TotalHardTimeout:      totalTimeout,
		SkipSchemaInstall:     *skipSchemaInstall,
	}

	// Single-document workers inherit the coordinator's process group.
	if *workerArtifact != "" {
		if !docs.IsAllowedOwedArtifactID(*workerArtifact) {
			return emitError(stderr, "unexpected_artifact_id_refused")
		}
		workCtx, cancelWork := context.WithTimeout(ctx, perDocTimeout)
		defer cancelWork()
		conn, status := connectReadOnly(workCtx, dsn)
		if status != "" {
			return emitError(stderr, status)
		}
		defer func() { _ = conn.Close(context.Background()) }()

		docClass := docs.ClassifySingleOwedDocument(workCtx, conn, *workerArtifact, opts)
		raw, err := json.Marshal(docClass)
		if err != nil || docs.ValidateOwedDocumentClassification(raw) != nil {
			return emitError(stderr, "report_validation_failed")
		}
		if _, err := stdout.Write(append(raw, '\n')); err != nil {
			return emitError(stderr, "stdout_write_failed")
		}
		return 0
	}

	// Coordinator mode: verifies DB identity once, then classifies each allowed ID in an
	// isolated child process under hard OS-level per-document and total wall-time bounds.
	totalDeadline := time.Now().Add(totalTimeout)
	totalCtx, cancelTotal := context.WithDeadline(ctx, totalDeadline)
	defer cancelTotal()

	conn, status := connectReadOnly(totalCtx, dsn)
	if status != "" {
		return emitError(stderr, status)
	}
	pre := docs.PreflightOwedClassifierDB(totalCtx, conn, opts)
	_ = conn.Close(context.Background())

	report := docs.NewOwedClassificationReport(pre, len(docs.OwedClassifierAllowedIDs), opts)
	if pre.Status == "ok" {
		for _, id := range docs.OwedClassifierAllowedIDs {
			remaining := time.Until(totalDeadline)
			budget := min(perDocTimeout, remaining)
			docClass := runIsolatedWorker(workerInvocation{
				artifactID:        id,
				pgFile:            *pgFile,
				envDSN:            dsn,
				expectedDB:        *expectedDB,
				expectedMigration: *expectedMigration,
				skipSchemaInstall: *skipSchemaInstall,
			}, budget)
			docs.AppendOwedDocumentClassification(&report, docClass)
		}
	}

	raw, err := json.Marshal(report)
	if err != nil {
		return emitError(stderr, "report_marshal_failed")
	}
	if err := docs.ValidateOwedClassificationReport(raw); err != nil {
		return emitError(stderr, "report_validation_failed")
	}
	raw = append(raw, '\n')

	if *outPath != "" {
		if err := os.WriteFile(*outPath, raw, 0o600); err != nil {
			return emitError(stderr, "output_write_failed")
		}
	} else if _, err := stdout.Write(raw); err != nil {
		return emitError(stderr, "stdout_write_failed")
	}
	if report.Status != "ok" {
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Getenv("DATABASE_URL"), os.Stdout, os.Stderr))
}
