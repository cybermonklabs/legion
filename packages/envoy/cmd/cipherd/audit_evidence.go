package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
)

// auditEvidenceCommand and auditEvidenceProjectCommand name the offline check of the judged
// grants' evidence (R13): `envoy-broker audit-evidence project --archive <dir> --calls <file>
// --classes <file> --from <time> --to <time> [--lookback <duration>] [--padding <duration>]`.
const (
	auditEvidenceCommand        = "audit-evidence"
	auditEvidenceProjectCommand = "project"
	auditEvidenceProjectName    = auditEvidenceCommand + " " + auditEvidenceProjectCommand
	auditEvidenceProjectForm    = auditEvidenceProjectName + " --archive <dir> --calls <file> --classes <file> --from <time> --to <time> [--lookback <duration>] [--padding <duration>]"
)

// exitEvidenceUsage is audit-evidence project's exit for a usage error, the projector's own
// (audit.EvidenceUsage): nothing was read.
const exitEvidenceUsage = audit.EvidenceUsage

// evidenceListingFile is the archive copy's listing.txt, at the top of the --archive directory.
const evidenceListingFile = "listing.txt"

// auditEvidenceProject checks the evidence of the judged grants of a window offline with the
// projector, audit.ProjectEvidence, and adds no rule of its own. It reads the archive copy in
// --archive, each object's bytes at its key beside listing.txt, with the archive's copy reader
// (auditexport.ParseListing, auditexport.OpenCopy) and hands the projector each listed batch index
// as the reader answered it; it hands it the --calls file, the broker's log entries as
// `gcloud logging read --format=json` writes them, and the --classes file's bytes. It opens no
// network connection and no database, and reads no setting.
//
// Its exit is the report's (audit.EvidenceComplete, EvidenceFindings, EvidenceMissing or
// EvidenceForm), and it writes the report, of schema judge-evidence/1, as one JSON line on
// standard output; for exit 3 it also writes one line on standard error naming the input outside
// its form. A report whose write to standard output fails is named on one line on standard error,
// and of exit EvidenceComplete exits EvidenceMissing, since no complete evidence reached its
// reader; a report of another exit keeps it. A copied object that is missing, cannot be read or
// fails a check is the report's missing evidence, which names its key and kind. An input file that
// is missing or cannot be read, of which no report can be made, exits audit.EvidenceMissing too,
// with one line on standard error and nothing on standard output. A usage error
// (exitEvidenceUsage), a --from or --to of the zero time among them, writes one line on standard
// error and nothing on standard output; each the flags show is found before anything is read.
func auditEvidenceProject(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	usage := func(reason string) int {
		fmt.Fprintf(stderr, "broker: usage: broker %s: %s\n", auditEvidenceProjectForm, oneLine(reason))
		return exitEvidenceUsage
	}
	flags := flag.NewFlagSet(auditEvidenceProjectName, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	archiveFlag := flags.String("archive", "", "")
	callsFlag := flags.String("calls", "", "")
	classesFlag := flags.String("classes", "", "")
	fromFlag := flags.String("from", "", "")
	toFlag := flags.String("to", "", "")
	lookback := flags.Duration("lookback", audit.DefaultEvidenceLookback, "")
	padding := flags.Duration("padding", audit.DefaultEvidencePadding, "")
	if err := flags.Parse(args); err != nil {
		return usage(err.Error())
	}
	if flags.NArg() != 0 {
		return usage("it takes no argument but its flags")
	}
	for _, required := range []struct{ name, value string }{
		{"archive", *archiveFlag}, {"calls", *callsFlag}, {"classes", *classesFlag}, {"from", *fromFlag}, {"to", *toFlag},
	} {
		if required.value == "" {
			return usage("--" + required.name + " is required")
		}
	}
	from, err := time.Parse(time.RFC3339, *fromFlag)
	if err != nil {
		return usage("--from must be an RFC 3339 time, as 2026-12-07T10:00:00Z")
	}
	to, err := time.Parse(time.RFC3339, *toFlag)
	if err != nil {
		return usage("--to must be an RFC 3339 time, as 2026-12-07T11:00:00Z")
	}
	switch {
	case from.IsZero():
		return usage("--from is the zero time")
	case to.IsZero():
		return usage("--to is the zero time")
	case to.Before(from):
		return usage("--to is before --from")
	case *lookback < 0:
		return usage("--lookback is negative")
	case *padding < 0:
		return usage("--padding is negative")
	}

	missing := func(what string, err error) int {
		fmt.Fprintf(stderr, "broker: %s: %s cannot be read, so the evidence is not complete: %s\n", auditEvidenceProjectName, what, oneLine(err.Error()))
		return audit.EvidenceMissing
	}
	classes, err := os.ReadFile(*classesFlag)
	if err != nil {
		return missing("the --classes file", err)
	}
	calls, err := os.Open(*callsFlag)
	if err != nil {
		return missing("the --calls file", err)
	}
	defer calls.Close()
	archive, err := readEvidenceArchive(ctx, *archiveFlag)
	if err != nil {
		return missing("the --archive copy", err)
	}
	report, err := audit.ProjectEvidence(audit.EvidenceInput{Archive: archive, Calls: calls, Classes: classes,
		From: from, To: to, Lookback: *lookback, Padding: *padding})
	if err != nil {
		return missing("the --calls file", err)
	}
	if report.Exit == exitEvidenceUsage {
		return usage(report.Usage)
	}
	exit := report.Exit
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintf(stderr, "broker: %s: the report cannot be written to standard output: %s\n", auditEvidenceProjectName, oneLine(err.Error()))
		if exit == audit.EvidenceComplete {
			exit = audit.EvidenceMissing
		}
	}
	if report.Refusal != nil {
		refusal := audit.EvidenceFormError{Record: report.Refusal.Record, Path: report.Refusal.Path, Code: report.Refusal.Code}
		fmt.Fprintf(stderr, "broker: %s: an input outside its form: %s\n", auditEvidenceProjectName, oneLine(refusal.Error()))
	}
	return exit
}

// readEvidenceArchive reads the archive copy in dir as the projector takes it: listing.txt
// (auditexport.ParseListing), and each batch index it names as the copy's reader
// (auditexport.Copy.ReadIndex) answered it. A listing.txt line outside its form is the archive's
// Listing, which the projector refuses; listing.txt missing or unreadable is the error.
func readEvidenceArchive(ctx context.Context, dir string) (audit.EvidenceArchive, error) {
	files := os.DirFS(dir)
	file, err := files.Open(evidenceListingFile)
	if err != nil {
		return audit.EvidenceArchive{}, err
	}
	defer file.Close()
	listing, err := auditexport.ParseListing(file)
	var form *audit.EvidenceFormError
	switch {
	case errors.As(err, &form):
		return audit.EvidenceArchive{Listing: form}, nil
	case err != nil:
		return audit.EvidenceArchive{}, err
	}
	copied := auditexport.OpenCopy(files, listing)
	archive := audit.EvidenceArchive{Indexes: make([]audit.ArchiveIndex, 0, len(listing.Indexes))}
	for _, start := range listing.Indexes {
		index, err := readEvidenceIndex(ctx, copied, start)
		if err != nil {
			return audit.EvidenceArchive{}, err
		}
		archive.Indexes = append(archive.Indexes, index)
	}
	return archive, nil
}

// readEvidenceIndex is the copy's batch index that starts after start as the projector takes it
// (audit.ArchiveIndex): read whole, with its end and each of its rows of an evidence kind; or the
// object of it that failed, its key and the kind of its *auditexport.ArchiveError, which wins over
// a row outside its form as ReadIndex answers it; or its first row outside its form, the
// *audit.EvidenceFormError, which the projector refuses. Any other error is the error.
func readEvidenceIndex(ctx context.Context, copied *auditexport.Copy, start audit.Cursor) (audit.ArchiveIndex, error) {
	read, err := copied.ReadIndex(ctx, start)
	index := audit.ArchiveIndex{Start: start}
	var failed *auditexport.ArchiveError
	var form *audit.EvidenceFormError
	switch {
	case errors.As(err, &failed):
		index.Failed = &audit.ArchiveFailure{Key: failed.Key, Kind: archiveFailureKind(failed)}
		return index, nil
	case errors.As(err, &form):
		index.Refused = form
		return index, nil
	case err != nil:
		return audit.ArchiveIndex{}, err
	}
	index.End = read.Summary.End
	index.Rows = make([]audit.ArchiveRow, 0, len(read.Rows))
	for _, row := range read.Rows {
		index.Rows = append(index.Rows, audit.ArchiveRow{Cursor: row.Witness.Cursor(), At: row.Witness.At, Evidence: row.Evidence})
	}
	return index, nil
}

// archiveFailureKind is why a copied object failed, by its error's kind, never its text: missing
// or not listed, its bytes or its identity failing a check, or, with no kind, an object that
// could not be read.
func archiveFailureKind(err *auditexport.ArchiveError) audit.ArchiveFailureKind {
	switch err.Kind {
	case auditexport.ErrIncomplete:
		return audit.ArchiveIncomplete
	case auditexport.ErrCorrupt:
		return audit.ArchiveCorrupt
	case auditexport.ErrForeign:
		return audit.ArchiveForeign
	}
	return audit.ArchiveUnreadable
}
