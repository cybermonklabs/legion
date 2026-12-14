package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	versioncensus "github.com/sjawhar/envoy/internal/dispatch/census"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// censusSentinel is in the text of every version and Keep input this file and
// version_census_logs_test.go seed, so a census line or log line that carried document text
// would carry it.
const censusSentinel = "census-sentinel-text"

// censusVersion is one version seedCensusDocument writes: Markdown, or a file version when File
// is set, with the renderer stamp Renderer where it is not 0.
type censusVersion struct {
	Markdown string
	File     bool
	Renderer int
}

// seedCensusProject writes project key and its issue key-1, which seedCensusDocument's documents
// belong to.
func seedCensusProject(t *testing.T, ctx context.Context, db *store.Store, key string) {
	t.Helper()
	execCensusSeed(t, ctx, db, "write the project", `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, key)
	execCensusSeed(t, ctx, db, "write the issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1 || '-1', $1, 1, 'Census', '{"kind":"user","id":"alice"}', 'U')`, key)
}

// seedCensusDocument writes a document of issue project-1 named slug, of kind, with versions
// numbered from 1, and answers its id.
func seedCensusDocument(t *testing.T, ctx context.Context, db *store.Store, project, slug, kind string, versions ...censusVersion) string {
	t.Helper()
	var artifact string
	if err := db.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1 || '-1', $1, $2, $2, $3, '{"kind":"user","id":"alice"}') returning id::text`,
		project, slug, kind).Scan(&artifact); err != nil {
		t.Fatalf("write the document %s: %v", slug, err)
	}
	for i, v := range versions {
		var markdown, renderer any
		var content []byte
		if v.File {
			content = []byte(censusSentinel)
		} else {
			markdown = v.Markdown
		}
		if v.Renderer != 0 {
			renderer = v.Renderer
		}
		execCensusSeed(t, ctx, db, "write a version", `
			insert into artifact_versions (artifact_id, number, markdown, content, renderer_version) values ($1, $2, $3, $4, $5)`,
			artifact, i+1, markdown, content, renderer)
	}
	return artifact
}

// seedCensusSource writes the source of version of artifact with basis, holding what that basis
// requires.
func seedCensusSource(t *testing.T, ctx context.Context, db *store.Store, artifact string, version int, basis store.SourceBasis) {
	t.Helper()
	src := store.VersionSource{
		ArtifactID: artifact, VersionNumber: version, MarkdownSHA256: sha256.Sum256([]byte(censusSentinel)),
		CodecRevision: 1, SourceBytes: []byte("proof-source\x00\x01" + censusSentinel),
		ContentDigest: sha256.Sum256([]byte("content")), ContentRevisionP: 1, ContentRevisionS: 1,
		Basis: basis, RecordingBuild: "census-test",
	}
	if basis != store.SourceWritten {
		src.QualificationEvidence = json.RawMessage(`{"route":"census-test"}`)
	}
	if basis == store.SourceUploadPositiveOrigin {
		src.OriginalUploadBytes = []byte(censusSentinel)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the source's write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	batch := store.NewWriteBatch(ctx)
	store.QueueVersionSource(&batch, src, nil)
	if err := batch.Send(ctx, tx); err != nil {
		t.Fatalf("write the source of version %d of %s: %v", version, artifact, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the source of version %d of %s: %v", version, artifact, err)
	}
}

// seedCensusClassification writes the classification of version of artifact in bucket.
func seedCensusClassification(t *testing.T, ctx context.Context, db *store.Store, artifact string, version int, bucket store.ClassificationBucket) {
	t.Helper()
	execCensusSeed(t, ctx, db, "write a classification", `
		insert into version_source_classifications (artifact_id, version_number, markdown_sha256, bucket, cut_state,
			attempts, display_binding_status, classifying_build, display_mode, observer_context)
		values ($1, $2, sha256($3::bytea), $4, 'no retained cut', '[{"route":"auth_direct_cut","failure":"no retained cut"}]',
			'bound', 'census-test', 'version', '{}')`, artifact, version, []byte(censusSentinel), string(bucket))
}

// seedCensusKeep writes the Keep of block of artifact, which the Keep invalidation triggers owe,
// and, where in is not nil, its input after it, bound to the Keep's row, which settles what they
// owed.
func seedCensusKeep(t *testing.T, ctx context.Context, db *store.Store, artifact, block string, in *store.KeepInput) {
	t.Helper()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the Keep's write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var keptAt time.Time
	if err := tx.QueryRow(ctx, `
		insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
		values ($1, $2, encode(sha256($3::bytea), 'hex'), 1, 'alice') returning kept_at`,
		artifact, block, []byte(censusSentinel)).Scan(&keptAt); err != nil {
		t.Fatalf("write the Keep of %s: %v", block, err)
	}
	if in != nil {
		in.ArtifactID, in.BlockID, in.ChangedVersion, in.KeptBy, in.KeptAt = artifact, block, 1, "alice", keptAt
		in.TextSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(censusSentinel)))
		if err := store.InsertKeepInput(ctx, tx, *in); err != nil {
			t.Fatalf("write the input of the Keep of %s: %v", block, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the Keep of %s: %v", block, err)
	}
}

// censusKeepInput is a Keep input of basis holding what that basis requires, with the
// conversion's original Keep and transfer outcome where transfer is not "".
func censusKeepInput(basis store.KeepInputBasis, transfer store.KeepTransferOutcome) *store.KeepInput {
	in := &store.KeepInput{Basis: basis}
	if basis != store.KeepInputUnconfirmedShownChanged {
		digest := sha256.Sum256([]byte("decision"))
		in.ConsumedBytes = []byte(censusSentinel)
		in.ReaderIdentity, in.RendererIdentity = "decisionread", "pmdoc"
		in.Selector = json.RawMessage(`{"blocks":["decision"]}`)
		in.ContentDigest, in.ContentRevisionP, in.ContentRevisionS = &digest, 1, 1
	}
	if transfer != "" {
		in.TransferOutcome = transfer
		in.Original = &store.KeepOrigin{
			ArtifactID: "00000000-0000-4000-8000-000000000001", BlockID: "original", ChangedVersion: 1, KeptBy: "alice",
			KeptAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), TextSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("original"))),
		}
	}
	return in
}

func execCensusSeed(t *testing.T, ctx context.Context, db *store.Store, what, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// versionCensusLine is one `census: versions` line read as its kind and its key=value fields, a
// quoted value unquoted.
type versionCensusLine struct {
	kind   string
	fields map[string]string
}

// readCensusLines reads every line of out, failing t on a line that is not a `census: versions`
// line of key=value fields.
func readCensusLines(t *testing.T, out string) []versionCensusLine {
	t.Helper()
	var lines []versionCensusLine
	for line := range strings.Lines(out) {
		rest, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "census: versions ")
		if !ok {
			t.Fatalf("census --versions wrote %q, which is no census line", line)
		}
		parsed := versionCensusLine{fields: map[string]string{}}
		for rest != "" {
			equals, space := strings.IndexByte(rest, '='), strings.IndexByte(rest, ' ')
			if equals < 0 || (space >= 0 && space < equals) {
				if parsed.kind != "" || len(parsed.fields) > 0 {
					t.Fatalf("census --versions wrote %q, which holds a word that is no key=value field", line)
				}
				parsed.kind, rest, _ = strings.Cut(rest, " ")
				continue
			}
			key, value := rest[:equals], ""
			rest = rest[equals+1:]
			if strings.HasPrefix(rest, `"`) {
				quoted, err := strconv.QuotedPrefix(rest)
				if err != nil {
					t.Fatalf("census --versions wrote %q, whose field %s is no quoted string: %v", line, key, err)
				}
				value, _ = strconv.Unquote(quoted)
				rest = strings.TrimPrefix(rest[len(quoted):], " ")
			} else {
				value, rest, _ = strings.Cut(rest, " ")
			}
			parsed.fields[key] = value
		}
		lines = append(lines, parsed)
	}
	return lines
}

// slogTextFields reads one line slog's text handler wrote as its key=value fields, in order, a
// quoted value unquoted (the handler quotes, with strconv.Quote, a value holding a space, a quote or
// an `=`). It answers an error naming the first part that is no field.
func slogTextFields(line string) ([][2]string, error) {
	var fields [][2]string
	rest := strings.TrimSuffix(line, "\n")
	for rest != "" {
		key, value, ok := strings.Cut(rest, "=")
		if !ok || key == "" || strings.ContainsAny(key, ` "`) {
			return nil, fmt.Errorf("%q holds %q, which is no key=value field", line, rest)
		}
		var field string
		if strings.HasPrefix(value, `"`) {
			quoted, err := strconv.QuotedPrefix(value)
			if err != nil {
				return nil, fmt.Errorf("%q holds the field %s, whose value is no quoted string: %w", line, key, err)
			}
			field, _ = strconv.Unquote(quoted)
			value = value[len(quoted):]
		} else {
			end := strings.IndexByte(value, ' ')
			if end < 0 {
				end = len(value)
			}
			field, value = value[:end], value[end:]
		}
		if value != "" && value[0] != ' ' {
			return nil, fmt.Errorf("%q holds the field %s, whose value runs on into %q", line, key, value)
		}
		fields = append(fields, [2]string{key, field})
		rest = strings.TrimPrefix(value, " ")
	}
	return fields, nil
}

// censusRead is one document's read as `census --versions` logs it: its read transaction's start,
// and its commit or why the read was cut.
type censusRead struct {
	started, committed time.Time
	unknown            string
}

// censusReadLines reads the read line of each document on stderr, by document, failing t on a
// line that is no such line, on a field beside the line's own, and on a second line for one
// document.
func censusReadLines(t *testing.T, stderr string) map[string]censusRead {
	t.Helper()
	reads := map[string]censusRead{}
	for line := range strings.Lines(stderr) {
		fields, err := slogTextFields(line)
		if err != nil {
			t.Fatalf("census --versions wrote on stderr: %v", err)
		}
		named := map[string]string{}
		for _, field := range fields {
			if _, twice := named[field[0]]; twice {
				t.Fatalf("census --versions wrote %q, which names %s twice", line, field[0])
			}
			named[field[0]] = field[1]
		}
		end := "committed_at"
		if _, cut := named["unknown"]; cut {
			end = "unknown"
		}
		want := []string{"artifact_id", "level", "msg", "started_at", "time", end}
		if got := slices.Sorted(maps.Keys(named)); !slices.Equal(got, slices.Sorted(slices.Values(want))) ||
			named["msg"] != versionCensusReadMessage || named["level"] != "INFO" {
			t.Fatalf("census --versions wrote %q, want an INFO line %q of the fields %v alone", line, versionCensusReadMessage, want)
		}
		read := censusRead{unknown: named["unknown"]}
		if read.started, err = time.Parse(time.RFC3339, named["started_at"]); err != nil {
			t.Fatalf("census --versions wrote %q, whose started_at is no time: %v", line, err)
		}
		if end == "committed_at" {
			if read.committed, err = time.Parse(time.RFC3339, named["committed_at"]); err != nil {
				t.Fatalf("census --versions wrote %q, whose committed_at is no time: %v", line, err)
			}
		}
		artifact := named["artifact_id"]
		if _, twice := reads[artifact]; twice {
			t.Fatalf("census --versions logged a second read of %s: %q", artifact, line)
		}
		reads[artifact] = read
	}
	return reads
}

// A document a page's deadline cut while it was the page's first is logged with the start of its
// read and the reason it was cut, in place of a commit; a document read is logged with both times.
func TestVersionCensusReadLinesNameEachDocument(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 14, 9, 30, 0, 123_000_000, time.UTC)
	page := versioncensus.ReportPage{Observations: []versioncensus.Observation{
		{ArtifactID: "00000000-0000-4000-8000-000000000001", Cut: "1:2:", Started: started, Committed: started.Add(40 * time.Millisecond),
			Units: []versioncensus.Unit{{Group: versioncensus.Unrecorded, Version: 1}}},
		{ArtifactID: "00000000-0000-4000-8000-000000000002", Unknown: versioncensus.ReadCut, Started: started.Add(time.Second)},
	}}
	var stderr bytes.Buffer
	logCensusReads(slog.New(slog.NewTextHandler(&stderr, nil)), page)
	want := map[string]censusRead{
		"00000000-0000-4000-8000-000000000001": {started: started, committed: started.Add(40 * time.Millisecond)},
		"00000000-0000-4000-8000-000000000002": {started: started.Add(time.Second), unknown: string(versioncensus.ReadCut)},
	}
	got := censusReadLines(t, stderr.String())
	if len(got) != len(want) {
		t.Fatalf("the read lines name %v, want %v:\n%s", got, want, stderr.String())
	}
	for artifact, read := range want {
		if line := got[artifact]; !line.started.Equal(read.started) || !line.committed.Equal(read.committed) || line.unknown != read.unknown {
			t.Errorf("the read line of %s reads %+v, want %+v:\n%s", artifact, line, read, stderr.String())
		}
	}
}

// The version census over a database holding one row of each capture class reports each version
// and Keep under its class by its identity, with the counts of each class apart, and no text.
// The seeded document holds a written, an auth_direct_cut and an upload_positive_origin source,
// a pre-migration and a window classification, a version with neither, a stamped and an
// unstamped version that start with U+FEFF, a native Keep, a recorded-text Keep, a terminal
// unconfirmed Keep, a conversion whose transfer is unconfirmed though it captured a native input
// and its digest, an owed Keep and a Keep with no input that nothing owes; a file of the same
// issue holds a file version, which stays out of the Markdown versions, and a deleted document,
// which the census still reads, holds a version with neither record. `census --store` reads the
// database the same before and after, and --versions beside each of the store census's flags is
// refused with no report. On stderr the census logs one line for each document it read, naming
// the document and its read transaction's start and commit times, and nothing else.
//
// Failing controls: classifying a Keep by its basis alone puts the unconfirmed conversion under
// keep_native; counting a file version as a Markdown version raises markdown_versions to 8; a
// document read with no read line, or a read line carrying a field beside its own, fails the lines.
func TestVersionCensusSeparatesCaptureClasses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	seedCensusProject(t, ctx, database, "CNS")
	doc := seedCensusDocument(t, ctx, database, "CNS", "spec", "doc",
		censusVersion{Markdown: "\ufeff# Written " + censusSentinel, Renderer: 9},
		censusVersion{Markdown: "\ufeff# Cut " + censusSentinel},
		censusVersion{Markdown: "# Upload " + censusSentinel},
		censusVersion{Markdown: "# Before " + censusSentinel},
		censusVersion{Markdown: "# Window " + censusSentinel},
		censusVersion{Markdown: "# Owed " + censusSentinel, Renderer: 9},
	)
	file := seedCensusDocument(t, ctx, database, "CNS", "shot", "file", censusVersion{File: true})
	deleted := seedCensusDocument(t, ctx, database, "CNS", "gone", "doc", censusVersion{Markdown: "# Gone " + censusSentinel})
	execCensusSeed(t, ctx, database, "mark the document deleted", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, deleted)

	storeCode, storeBefore := storeCensusOf(t, databaseURL, "before the capture records")

	seedCensusSource(t, ctx, database, doc, 1, store.SourceWritten)
	seedCensusSource(t, ctx, database, doc, 2, store.SourceAuthDirectCut)
	seedCensusSource(t, ctx, database, doc, 3, store.SourceUploadPositiveOrigin)
	seedCensusClassification(t, ctx, database, doc, 4, store.BucketPreMigration)
	seedCensusClassification(t, ctx, database, doc, 5, store.BucketBToBPrimeWindow)
	seedCensusKeep(t, ctx, database, doc, "keep-native", censusKeepInput(store.KeepInputNative, ""))
	seedCensusKeep(t, ctx, database, doc, "keep-recorded", censusKeepInput(store.KeepInputRecordedText, ""))
	seedCensusKeep(t, ctx, database, doc, "keep-unconfirmed", censusKeepInput(store.KeepInputUnconfirmedShownChanged, ""))
	seedCensusKeep(t, ctx, database, doc, "keep-converted", censusKeepInput(store.KeepInputNative, store.KeepTransferUnconfirmed))
	seedCensusKeep(t, ctx, database, doc, "keep-owed", nil)
	seedCensusKeep(t, ctx, database, doc, "keep-none", nil)
	execCensusSeed(t, ctx, database, "settle the Keep nothing owes", `
		delete from decision_keep_owed where artifact_id = $1 and block_id = 'keep-none'`, doc)

	var out, errOut bytes.Buffer
	// slog writes a time to the millisecond, so a read that began in this millisecond reads as it.
	before := time.Now().Truncate(time.Millisecond)
	code := census(ctx, []string{"--versions"}, databaseURL, &out, &errOut)
	after := time.Now()
	t.Logf("census --versions exited %d:\n%s%s", code, out.String(), errOut.String())
	if code != 0 {
		t.Fatalf("census --versions = %d with stderr %q, want 0", code, errOut.String())
	}
	if strings.Contains(out.String()+errOut.String(), censusSentinel) {
		t.Errorf("census --versions printed document text:\n%s%s", out.String(), errOut.String())
	}
	reads := censusReadLines(t, errOut.String())
	if got, want := slices.Sorted(maps.Keys(reads)), slices.Sorted(slices.Values([]string{doc, file, deleted})); !slices.Equal(got, want) {
		t.Errorf("census --versions logged the reads of %v, want one line for each document it read, %v", got, want)
	}
	for artifact, read := range reads {
		if read.unknown != "" || read.started.Before(before) || read.committed.Before(read.started) || read.committed.After(after) {
			t.Errorf("census --versions logged the read of %s as %+v, want a committed read inside the command's run, %s to %s",
				artifact, read, before, after)
		}
	}

	identity := func(group versioncensus.Group, artifact, at string) string {
		return group.String() + " " + artifact + " " + at
	}
	wantUnits := []string{
		identity(versioncensus.SourceWritten, doc, "version=1"),
		identity(versioncensus.SourceAuthDirectCut, doc, "version=2"),
		identity(versioncensus.SourceUploadPositiveOrigin, doc, "version=3"),
		identity(versioncensus.ClassifiedPreMigration, doc, "version=4"),
		identity(versioncensus.ClassifiedWindow, doc, "version=5"),
		identity(versioncensus.Unrecorded, doc, "version=6"),
		identity(versioncensus.LeadingMarkStamped, doc, "version=1 renderer=9"),
		identity(versioncensus.LeadingMarkUnstamped, doc, "version=2"),
		identity(versioncensus.KeepNative, doc, "block=keep-native basis=native transfer=none"),
		identity(versioncensus.KeepRecordedText, doc, "block=keep-recorded basis=recorded_text transfer=none"),
		identity(versioncensus.KeepUnconfirmed, doc, "block=keep-unconfirmed basis=unconfirmed_shown_changed transfer=none"),
		identity(versioncensus.KeepUnconfirmed, doc, "block=keep-converted basis=native transfer=unconfirmed"),
		identity(versioncensus.KeepOwed, doc, "block=keep-owed"),
		identity(versioncensus.KeepNoInput, doc, "block=keep-none"),
		identity(versioncensus.FileVersion, file, "version=1"),
		identity(versioncensus.Unrecorded, deleted, "version=1"),
	}
	var units, documents []string
	totals := map[string]string{}
	var summary map[string]string
	for _, line := range readCensusLines(t, out.String()) {
		f := line.fields
		switch {
		case line.kind == "document":
			if f["cut"] == "" {
				t.Errorf("census --versions named document %s with no cut", f["artifact"])
			}
			documents = append(documents, f["artifact"])
		case line.kind == "total":
			totals[f["group"]] = f["count"]
		case line.kind == "unknown":
			t.Errorf("census --versions could not read document %s (%s)", f["artifact"], f["reason"])
		case f["group"] != "":
			at := "version=" + f["version"]
			switch {
			case f["block"] != "" && f["basis"] != "":
				at = fmt.Sprintf("block=%s basis=%s transfer=%s", f["block"], f["basis"], f["transfer"])
			case f["block"] != "":
				at = "block=" + f["block"]
			case f["renderer"] != "":
				at += " renderer=" + f["renderer"]
			}
			units = append(units, f["group"]+" "+f["artifact"]+" "+at)
		case f["outcome"] != "":
			summary = f
		}
	}
	slices.Sort(units)
	slices.Sort(wantUnits)
	if !slices.Equal(units, wantUnits) {
		t.Errorf("census --versions named the units\n%s\nwant\n%s", strings.Join(units, "\n"), strings.Join(wantUnits, "\n"))
	}
	slices.Sort(documents)
	if want := []string{doc, file, deleted}; !slices.Equal(documents, slices.Sorted(slices.Values(want))) {
		t.Errorf("census --versions read the documents %v, want %v", documents, want)
	}
	wantTotals := map[string]string{}
	for _, group := range versioncensus.Groups() {
		wantTotals[group.String()] = "0"
	}
	for _, unit := range wantUnits {
		group, _, _ := strings.Cut(unit, " ")
		count, _ := strconv.Atoi(wantTotals[group])
		wantTotals[group] = strconv.Itoa(count + 1)
	}
	if fmt.Sprint(totals) != fmt.Sprint(wantTotals) {
		t.Errorf("census --versions counted %v, want %v", totals, wantTotals)
	}
	if want := map[string]string{"markdown_versions": "7", "documents": "3", "unknown": "0", "outcome": "complete"}; fmt.Sprint(summary) != fmt.Sprint(want) {
		t.Errorf("census --versions summed %v, want %v", summary, want)
	}

	storeCodeAfter, storeAfter := storeCensusOf(t, databaseURL, "after the capture records and --versions")
	if storeCodeAfter != storeCode || storeAfter != storeBefore {
		t.Errorf("census --store read %d and\n%s\nafter the capture records and --versions, want %d and\n%s", storeCodeAfter, storeAfter, storeCode, storeBefore)
	}

	for _, args := range [][]string{
		{"--versions", "--store"}, {"--store", "--versions"}, {"--versions", "--sizing"}, {"--versions", "--verbose"},
		{"--versions", "--store", "--sizing", "--verbose"}, {"--versions", "another"},
	} {
		var out, errOut bytes.Buffer
		if code := census(ctx, args, databaseURL, &out, &errOut); code != 2 || out.Len() != 0 || errOut.Len() == 0 {
			t.Errorf("census %v = %d with stdout %q and stderr %q, want 2, no report and the refusal on stderr", args, code, out.String(), errOut.String())
		}
	}
}
