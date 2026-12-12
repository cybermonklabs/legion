package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/api/option"
	storage "google.golang.org/api/storage/v1"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// auditExportCommand and auditExportVerifyCommand name the audit archive's read-only witness:
// `envoy-broker audit-export verify --bucket <bucket> --index <batch-index-key> --row-id <audit-id>`,
// or --all-rows in place of --row-id.
const (
	auditExportCommand       = "audit-export"
	auditExportVerifyCommand = "verify"
	auditExportVerifyName    = auditExportCommand + " " + auditExportVerifyCommand
	auditExportVerifyForm    = auditExportVerifyName + " --bucket <bucket> --index <batch-index-key> (--row-id <audit-id> | --all-rows)"
)

// The exits of audit-export verify. An observer reads them, never the text: each says what the
// command decided about the selected rows.
const (
	// exitArchiveVerified: every selected row verified, and standard output ends PASS.
	exitArchiveVerified = 0
	// exitArchiveUnknown: a storage, credential or read failure, or a projection version this
	// binary has no codec for, decided nothing.
	exitArchiveUnknown = 1
	// exitArchiveUsage: the arguments or the stand-in setting are wrong; nothing was read.
	exitArchiveUsage = 2
	// exitArchiveIncomplete: a missing index, fragment or manifest, or a row id the index does not
	// hold.
	exitArchiveIncomplete = 3
	// exitArchiveCorrupt: a digest, length, size-bound, framing or JSON failure.
	exitArchiveCorrupt = 4
	// exitArchiveForeign: a reconstructed identity differs from the index's or manifest's claim.
	exitArchiveForeign = 5
)

// The audit export's series on the broker's registry.
const (
	auditExportEnabledSeries  = "cipher_audit_export_enabled"
	auditExportLagSeries      = "cipher_audit_export_lag_seconds"
	auditExportOverrunsSeries = "cipher_audit_export_source_overruns_total"
)

// auditExportVerify verifies one batch index of the audit archive by its content, with the one
// verifier the exporter's reconciliation uses (auditexport.Archive.VerifyIndex): the index's key,
// metadata, digest and framing, then each selected row's complete reconstructed bytes, inline or
// its manifest and every fragment, against their recorded length and SHA-256, as JSON to their end
// under the recorded projection version, and its own identity against the index's and manifest's
// claims. It reads Cloud Storage with Application Default Credentials and only GET requests, and
// reads no other setting than BROKER_AUDIT_TEST_GCS_URL, which only a development store
// (BROKER_SECRETS_STORE) may set, as a serving broker refuses it: no database, migration,
// listener, model setting or sign-in credential. SIGINT or SIGTERM cancels it.
//
// It writes one JSON line for each verified row (auditexport.Witness), then one last line:
// "PASS: <n> logical rows, <m> fragmented", "FAIL: <reason>" or "UNKNOWN: <reason>", the reason a
// key and a fixed code, never row content, caller text or a credential. A usage error writes
// nothing on standard output and one line on standard error.
func auditExportVerify(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	usage := func(reason string) int {
		fmt.Fprintf(stderr, "broker: usage: broker %s: %s\n", auditExportVerifyForm, oneLine(reason))
		return exitArchiveUsage
	}
	flags := flag.NewFlagSet(auditExportVerifyName, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	bucketFlag := flags.String("bucket", "", "")
	indexFlag := flags.String("index", "", "")
	rowFlag := flags.String("row-id", "", "")
	allRows := flags.Bool("all-rows", false, "")
	if err := flags.Parse(args); err != nil {
		return usage(err.Error())
	}
	if flags.NArg() != 0 {
		return usage("it takes no argument but its flags")
	}
	bucket, err := config.ParseAuditBucket("--bucket", *bucketFlag)
	if err != nil {
		return usage(err.Error())
	}
	if bucket == "" {
		return usage("--bucket is required")
	}
	key := *indexFlag
	if _, err := auditexport.ParseIndexKey(key); err != nil {
		return usage("--index must be a batch index key, audit/v1/<generation>/<phase>-<xid>-<id>.ndjson")
	}
	rowGiven := false
	flags.Visit(func(f *flag.Flag) { rowGiven = rowGiven || f.Name == "row-id" })
	if rowGiven == *allRows {
		return usage("give either --row-id or --all-rows")
	}
	selection := auditexport.AllRows()
	if rowGiven {
		id, err := strconv.ParseInt(*rowFlag, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != *rowFlag {
			return usage("--row-id must be an audit id, a positive decimal integer")
		}
		selection = auditexport.RowID(id)
	}
	opts, err := auditArchiveVerifyOptions(getenv)
	if err != nil {
		return usage(err.Error())
	}
	gcs, err := auditexport.NewGCS(ctx, bucket, opts...)
	if err != nil {
		fmt.Fprintf(stdout, "UNKNOWN: %s\n", oneLine(err.Error()))
		return exitArchiveUnknown
	}
	rows, fragmented := 0, 0
	_, err = auditexport.NewArchive(gcs).VerifyIndex(ctx, key, selection, func(w auditexport.Witness) error {
		line, err := w.MarshalJSON()
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(stdout, "%s\n", line); err != nil {
			return err
		}
		rows++
		if w.Form == auditexport.FormFragmented {
			fragmented++
		}
		return nil
	})
	if err != nil {
		exit, verdict := archiveVerdict(err)
		fmt.Fprintf(stdout, "%s: %s\n", verdict, oneLine(err.Error()))
		return exit
	}
	fmt.Fprintf(stdout, "PASS: %d logical rows, %d fragmented\n", rows, fragmented)
	return exitArchiveVerified
}

// archiveVerdict is the exit and last-line word of a verification that failed with err, chosen by
// its kind (auditexport.ArchiveError), never its text.
func archiveVerdict(err error) (int, string) {
	switch {
	case errors.Is(err, auditexport.ErrIncomplete):
		return exitArchiveIncomplete, "FAIL"
	case errors.Is(err, auditexport.ErrCorrupt):
		return exitArchiveCorrupt, "FAIL"
	case errors.Is(err, auditexport.ErrForeign):
		return exitArchiveForeign, "FAIL"
	}
	return exitArchiveUnknown, "UNKNOWN"
}

// auditArchiveVerifyOptions are the verifier's client options: Application Default Credentials
// with the read-only storage scope, or, with BROKER_AUDIT_TEST_GCS_URL set under a development
// store, that stand-in with no credential. The stand-in under any other store is refused.
func auditArchiveVerifyOptions(getenv func(string) string) ([]option.ClientOption, error) {
	stand, err := config.ParseAuditTestGCSURL(getenv(config.AuditTestGCSURLSetting))
	if err != nil {
		return nil, err
	}
	if stand == "" {
		return []option.ClientOption{option.WithScopes(storage.DevstorageReadOnlyScope)}, nil
	}
	name := strings.TrimSpace(getenv("BROKER_SECRETS_STORE"))
	if name == "" {
		name = secretstore.DefaultName
	}
	backend, err := backends.Lookup(name)
	if err != nil {
		return nil, err
	}
	if !backend.Development() {
		return nil, fmt.Errorf("%s is for the broker's local stack alone, and BROKER_SECRETS_STORE=%s is no development store; take it out", config.AuditTestGCSURLSetting, backend.Name())
	}
	return auditArchiveStandOptions(stand), nil
}

// auditArchiveStandOptions point the storage client at the stand-in at stand, with no credential.
func auditArchiveStandOptions(stand string) []option.ClientOption {
	return []option.ClientOption{option.WithEndpoint(stand + "/storage/v1/"), option.WithoutAuthentication()}
}

// oneLine is text on one line, every run of whitespace a single space.
func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

// startAuditExport registers the audit export's series on registry, the broker's one registry its
// metrics port serves, and with BROKER_AUDIT_EXPORT_BUCKET set starts the exporter on ctx, the
// process's shutdown context, over work, the work pool, never the request pool: it drains once at
// once, then every 60 seconds, and samples its lag every 30 seconds (auditexport.Exporter.Run).
// cipher_audit_export_enabled reads 1 then, and 0 with the bucket unset, when the lag series is
// not registered at all and nothing reaches for Cloud Storage. Each row's versioned projection
// comes from st: a batch's ordinary rows from runs (store.AuditProjectionRun), each a bounded run
// of rows in one source operation, and a row above a run's bound and each recheck of a stored row
// from its own fills (store.AuditProjection); each closes its native resources before anything
// is uploaded. The exporter runs on a context that carries one store.AuditSourceTimer, which
// counts each of its source transactions, fill, run or discovery, that passes 10 seconds from its
// BEGIN in cipher_audit_export_source_overruns_total, registered only with the bucket set.
func startAuditExport(ctx context.Context, cfg config.Config, registry *metrics.Registry, work *pgxpool.Pool, st *store.Store) error {
	enabled := cfg.AuditExportBucket != ""
	registry.NewGaugeFunc(auditExportEnabledSeries, "1 when BROKER_AUDIT_EXPORT_BUCKET is set and the broker exports its audit rows, 0 when it is unset and nothing is exported.", func() int64 {
		if enabled {
			return 1
		}
		return 0
	})
	if !enabled {
		slog.Info("audit export off", "detail", "BROKER_AUDIT_EXPORT_BUCKET is unset: no audit row is archived and no storage request is made")
		return nil
	}
	var opts []option.ClientOption
	if cfg.AuditTestGCSURL != "" {
		opts = auditArchiveStandOptions(cfg.AuditTestGCSURL)
	}
	gcs, err := auditexport.NewGCS(ctx, cfg.AuditExportBucket, opts...)
	if err != nil {
		return err
	}
	rows := func(identity audit.ProjectionIdentity, version uint32) (auditexport.CountedWindow, error) {
		projection, err := store.NewAuditProjection(st, version, identity)
		if err != nil {
			return nil, err
		}
		return projection, nil
	}
	runs := func(identities []audit.ProjectionIdentity, version uint32) (*store.AuditProjectionRun, error) {
		return store.NewAuditProjectionRun(st, version, identities)
	}
	exporter, err := auditexport.NewExporter(auditexport.ExporterConfig{Pool: work, Archive: auditexport.NewArchive(gcs), Rows: rows, Runs: runs, Log: slog.Default()})
	if err != nil {
		return err
	}
	registry.NewOptionalFloatGaugeFunc(auditExportLagSeries, "Seconds by the database clock since the at of the oldest committed audit row not yet exported, rows behind a running transaction included; 0 when every generation's backlog is empty, absent until the first sample.", exporter.Lag)
	overruns := registry.NewCounter(auditExportOverrunsSeries, "Audit exporter source transactions, per-row fills, runs and discoveries, that ran past 10 seconds from their BEGIN to the end of their COMMIT or ROLLBACK, R6's transaction premise; each also logs one \"audit export source transaction overran\" line. No sample until the first.")
	go exporter.Run(store.WithAuditSourceTimer(ctx, store.NewAuditSourceTimer(overruns)))
	slog.Info("audit export on", "bucket", cfg.AuditExportBucket, "stand_in", cfg.AuditTestGCSURL != "")
	return nil
}
