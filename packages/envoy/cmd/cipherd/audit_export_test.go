package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const archiveTestBucket = "example-audit-bucket"

// archiveSentinel is caller text every fixture row holds, which no output of the verifier may.
const archiveSentinel = "caller-text-sentinel"

// archiveGeneration is the generation of the rows no database holds, and its canonical text.
var archiveGeneration = audit.SourceGeneration{0x0f, 0x1e, 0x2d, 0x3c, 0x4b, 0x5a, 0x69, 0x78, 0x87, 0x96, 0xa5, 0xb4, 0xc3, 0xd2, 0xe1, 0xf0}

var archiveAt = time.Date(2026, 3, 4, 5, 6, 7, 8000, time.UTC)

// archiveRow is one row of the archive the verifier reads: its position, its at and its
// projection.
type archiveRow struct {
	cursor audit.Cursor
	at     time.Time
	bytes  []byte
}

// projectionRow is the version 1 projection of a row at c, written out from the schema
// (audit.Projection's field order, no whitespace), its detail one reason of pad bytes beside the
// sentinel.
func projectionRow(c audit.Cursor, at time.Time, pad int) archiveRow {
	xact := "null"
	if c.Phase == audit.CursorXact {
		xact = `"` + strconv.FormatUint(c.XactID, 10) + `"`
	}
	row := fmt.Sprintf(`{"source_generation":"%s","audit_id":%d,"at":"%s","xact_id":%s,"kind":"grant.used","enrollment_id":null,"request_id":null,"grant_id":null,"actor":"broker:test","detail":{"reason":"%s%s"},"facts":null}`,
		c.Generation, c.AuditID, at.UTC().Format(time.RFC3339Nano), xact, archiveSentinel, strings.Repeat("a", pad))
	return archiveRow{cursor: c, at: at.UTC(), bytes: []byte(row)}
}

// bytesWindow streams one prepared projection.
type bytesWindow struct {
	rest []byte
}

func (w *bytesWindow) Window(_ context.Context, dst []byte) (int, bool, error) {
	n := copy(dst, w.rest)
	w.rest = w.rest[n:]
	return n, len(w.rest) == 0, nil
}

// archivePosition is c's fixed-width position, written out from the schema.
func archivePosition(c audit.Cursor) string {
	return fmt.Sprintf("%c-%020d-%019d", c.Phase, c.XactID, c.AuditID)
}

func archiveIndexKey(start audit.Cursor) string {
	return "audit/v1/" + start.Generation.String() + "/" + archivePosition(start) + ".ndjson"
}

// writeArchive writes rows as one batch index after start through the archive's own writer, and
// answers the index's key.
func writeArchive(t *testing.T, bucket *gcstest.GCS, start audit.Cursor, rows ...archiveRow) string {
	t.Helper()
	client, err := auditexport.NewGCS(t.Context(), archiveTestBucket, bucket.ClientOptions()...)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := auditexport.NewArchive(client).NewBatch(audit.ProjectionVersion1, start)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		added, err := batch.Add(t.Context(), auditexport.Row{Cursor: row.cursor, Open: func(uint32) (auditexport.Window, error) {
			return &bytesWindow{rest: row.bytes}, nil
		}})
		if err != nil || !added {
			t.Fatalf("archive %s: added=%v, error=%v", archivePosition(row.cursor), added, err)
		}
	}
	summary, err := batch.Publish(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return summary.Key
}

// seedInlineIndex stores, after start, an index of one inline record claiming position claimed
// for row, with every digest the body's own, as another writer could have left it.
func seedInlineIndex(bucket *gcstest.GCS, start, claimed audit.Cursor, row []byte, version string) string {
	body := fmt.Sprintf(`{"form":"inline","cursor":"%s","bytes":"%019d","sha256":"%x","row":%s}`+"\n", archivePosition(claimed), len(row), sha256.Sum256(row), row)
	key := archiveIndexKey(start)
	bucket.SeedObject(key, gcstest.Seed{ContentType: "application/x-ndjson", Body: []byte(body), Metadata: map[string]string{
		"projection_version": version, "source_generation": start.Generation.String(),
		"start_cursor": archivePosition(start), "end_cursor": archivePosition(claimed),
		"rows": "1", "sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(body))),
	}})
	return key
}

// witnessLine is the verifier's line for row, written out from the contract.
func witnessLine(row archiveRow, form string) string {
	xact := "null"
	if row.cursor.Phase == audit.CursorXact {
		xact = `"` + strconv.FormatUint(row.cursor.XactID, 10) + `"`
	}
	return fmt.Sprintf(`{"source_generation":"%s","xact_id":%s,"audit_id":%d,"at":"%s","projection_version":1,"bytes":%d,"sha256":"%x","form":"%s"}`,
		row.cursor.Generation, xact, row.cursor.AuditID, row.at.Format(time.RFC3339Nano), len(row.bytes), sha256.Sum256(row.bytes), form)
}

// verifyRun is one run of the binary's audit-export verify: its exit and what it wrote.
type verifyRun struct {
	exit           int
	stdout, stderr string
}

// lines is the run's standard output, line by line.
func (run verifyRun) lines() []string {
	return strings.Split(strings.TrimSuffix(run.stdout, "\n"), "\n")
}

// last is the run's last line of standard output.
func (run verifyRun) last() string {
	lines := run.lines()
	return lines[len(lines)-1]
}

// standEnv is the environment of a verifier that reads bucket's stand-in, a development store's.
func standEnv(bucket *gcstest.GCS) []string {
	return []string{"BROKER_SECRETS_STORE=memory", "BROKER_AUDIT_TEST_GCS_URL=" + bucket.URL()}
}

// verify runs binary's audit-export verify with args, in env and PATH alone.
func verify(t *testing.T, binary string, env []string, args ...string) verifyRun {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), binary, append([]string{auditExportCommand, auditExportVerifyCommand}, args...)...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	run := verifyRun{exit: exitCodeOf(t, cmd.Run()), stdout: stdout.String(), stderr: stderr.String()}
	t.Logf("audit-export verify %s exited %d; stdout %q; stderr %q", strings.Join(args, " "), run.exit, truncate(run.stdout), truncate(run.stderr))
	if strings.Contains(run.stdout+run.stderr, archiveSentinel) {
		t.Fatalf("audit-export verify %s printed a row's caller text", strings.Join(args, " "))
	}
	return run
}

func truncate(text string) string {
	if len(text) > 2048 {
		return text[:2048] + "…"
	}
	return text
}

// onlyReads fails t unless every request bucket answered was a GET.
func onlyReads(t *testing.T, bucket *gcstest.GCS, before int) {
	t.Helper()
	for _, request := range bucket.Requests()[before:] {
		if !strings.HasPrefix(request, "GET ") {
			t.Fatalf("the verifier sent %q; want GET requests alone", request)
		}
	}
}

// databaseWatch is a loopback socket a verifier is told is its database, which counts every
// connection made to it.
func databaseWatch(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	var dialed atomic.Int64
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			dialed.Add(1)
			conn.Close()
		}
	}()
	return "postgres://broker@" + listener.Addr().String() + "/broker?sslmode=disable", &dialed
}

// TestTheArchiveVerifierReadsContentWithoutOpeningTheDatabase: rows committed to a real database,
// selected by the store's export discovery and archived through the archive's writer, one of them
// fragmented, are verified by the built binary's audit-export verify from the stand-in alone: one
// line per row read from its reconstructed bytes, its identity the database's, then PASS with the
// row and fragment counts, for every row and for one row id. It makes GET requests alone, prints
// no row text, and never dials the database its environment names.
func TestTheArchiveVerifierReadsContentWithoutOpeningTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	binary := buildBroker(t)
	st := storetest.Open(t)
	for _, name := range []string{"one", "two", "three"} {
		tx, err := st.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		event := audit.TokenLogin{Actor: "launcher:" + name, CredentialID: name, Service: "s", Subject: "sub", KeyThumbprint: "tp",
			Expires: time.Now().Add(time.Hour), TokenExpires: time.Now().Add(time.Hour)}
		if err := store.AppendAudit(ctx, tx, nil, event); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	work, err := st.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	generations, err := store.ListAuditExportGenerations(ctx, work)
	if err != nil || len(generations) != 1 {
		t.Fatalf("generations %v, %v; want the initial one", generations, err)
	}
	found := testwait.Until(t, "the three rows below the snapshot's xmin", func() (store.AuditExportDiscovery, bool) {
		found, err := store.DiscoverAuditExport(ctx, work, generations[0], 10, nil)
		return found, err == nil && len(found.Candidates) == 3
	})
	var rows []archiveRow
	for i, candidate := range found.Candidates {
		pad := 100
		if i == 1 {
			pad = 9 << 20
		}
		rows = append(rows, projectionRow(candidate.Cursor, candidate.At, pad))
	}
	bucket := gcstest.ServeGCS(t, archiveTestBucket)
	key := writeArchive(t, bucket, found.Cursor, rows...)
	database, dialed := databaseWatch(t)
	env := append(standEnv(bucket), "BROKER_DATABASE_URL="+database)

	before := len(bucket.Requests())
	run := verify(t, binary, env, "--bucket", archiveTestBucket, "--index", key, "--all-rows")
	want := []string{witnessLine(rows[0], "inline"), witnessLine(rows[1], "fragmented"), witnessLine(rows[2], "inline"), "PASS: 3 logical rows, 1 fragmented"}
	if run.exit != exitArchiveVerified || strings.Join(run.lines(), "\n") != strings.Join(want, "\n") || run.stderr != "" {
		t.Fatalf("verify every row: exit %d, stdout %q, stderr %q; want exit 0 and\n%s", run.exit, truncate(run.stdout), run.stderr, strings.Join(want, "\n"))
	}
	run = verify(t, binary, env, "--bucket", archiveTestBucket, "--index", key, "--row-id", strconv.FormatInt(rows[1].cursor.AuditID, 10))
	if want := witnessLine(rows[1], "fragmented") + "\nPASS: 1 logical rows, 1 fragmented\n"; run.exit != exitArchiveVerified || run.stdout != want {
		t.Fatalf("verify one row: exit %d, stdout %q; want exit 0 and %q", run.exit, run.stdout, want)
	}
	onlyReads(t, bucket, before)
	if n := dialed.Load(); n != 0 {
		t.Fatalf("the verifier dialed its database %d times; want never", n)
	}
}

// TestTheArchiveVerifierRejectsValidHashMalformedJSON: a stored row whose recorded length and
// SHA-256 are its bytes' own but whose bytes are not one JSON object, inline or fragmented, is
// corrupt: exit 4, FAIL naming the index or manifest and the row's JSON, and no row line.
func TestTheArchiveVerifierRejectsValidHashMalformedJSON(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	start := audit.GenerationStart(archiveGeneration)
	c := audit.Cursor{Generation: archiveGeneration, Phase: audit.CursorXact, XactID: 40, AuditID: 7}
	for _, pad := range []int{64, 9 << 20} {
		t.Run(fmt.Sprintf("%d bytes of padding", pad), func(t *testing.T) {
			t.Parallel()
			bucket := gcstest.ServeGCS(t, archiveTestBucket)
			row := projectionRow(c, archiveAt, pad)
			// The detail's closing brace becomes a bracket: well-formed up to it, digests intact.
			at := bytes.LastIndex(row.bytes, []byte(`"},"facts"`)) + 1
			malformed := bytes.Clone(row.bytes)
			malformed[at] = ']'
			var key string
			if pad < 1<<20 {
				key = seedInlineIndex(bucket, start, c, malformed, "1")
			} else {
				// The archive's own writer stores the well-formed row; its fragments and manifest are
				// then replaced by the malformed bytes with their own digest, as another writer's.
				key = writeArchive(t, bucket, start, row)
				prefix := fmt.Sprintf("audit/v1/rows/%s/%d/1/", archiveGeneration, c.AuditID)
				for part := 0; part*(4<<20) < len(malformed); part++ {
					stored, _ := bucket.Inspect(prefix + "part-" + strconv.Itoa(part))
					bucket.SeedObject(prefix+"part-"+strconv.Itoa(part), gcstest.Seed{ContentType: stored.ContentType, Body: malformed[part*(4<<20) : min((part+1)*(4<<20), len(malformed))], Metadata: stored.Metadata})
				}
				// The index records the whole row's SHA-256: rewrite it, and the index's own.
				index, _ := bucket.Inspect(key)
				body := bytes.Replace(index.Body, fmt.Appendf(nil, "%x", sha256.Sum256(row.bytes)), fmt.Appendf(nil, "%x", sha256.Sum256(malformed)), 1)
				index.Metadata["sha256"] = fmt.Sprintf("%x", sha256.Sum256(body))
				bucket.SeedObject(key, gcstest.Seed{ContentType: index.ContentType, Body: body, Metadata: index.Metadata})
				manifest, _ := bucket.Inspect(prefix + "manifest.json")
				bucket.SeedObject(prefix+"manifest.json", gcstest.Seed{ContentType: manifest.ContentType, Metadata: manifest.Metadata,
					Body: bytes.Replace(manifest.Body, fmt.Appendf(nil, "%x", sha256.Sum256(row.bytes)), fmt.Appendf(nil, "%x", sha256.Sum256(malformed)), 1)})
			}
			run := verify(t, binary, standEnv(bucket), "--bucket", archiveTestBucket, "--index", key, "--all-rows")
			if run.exit != exitArchiveCorrupt || len(run.lines()) != 1 || !strings.HasPrefix(run.last(), "FAIL: ") || !strings.Contains(run.last(), "corrupt") || !strings.Contains(run.last(), "row json") {
				t.Fatalf("a malformed row with valid digests: exit %d, stdout %q; want exit 4 and one FAIL line naming the row's JSON", run.exit, run.stdout)
			}
			// Control: the well-formed row under the same key verifies.
			if pad < 1<<20 {
				key = seedInlineIndex(bucket, start, c, row.bytes, "1")
				if run := verify(t, binary, standEnv(bucket), "--bucket", archiveTestBucket, "--index", key, "--all-rows"); run.exit != exitArchiveVerified {
					t.Fatalf("control: the well-formed row: exit %d, stdout %q", run.exit, run.stdout)
				}
			}
		})
	}
}

// TestTheArchiveVerifierExitsNameWhatFailed drives each exit of the built binary's audit-export
// verify against the stand-in, each with its last line: 0 and PASS for verified rows; 3 and FAIL
// for a row id the index does not hold, a missing fragment and a missing index; 4 and FAIL for an
// index whose bytes differ from its recorded digest; 5 and FAIL for a row whose own identity is
// not the one its record claims; 1 and UNKNOWN for a bucket that refuses the read and for a
// projection version this binary has no codec for; and 2, with nothing on standard output, for a
// malformed use and for the stand-in under a production store, which reads nothing. Every run
// makes GET requests alone.
func TestTheArchiveVerifierExitsNameWhatFailed(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	start := audit.GenerationStart(archiveGeneration)
	rows := []archiveRow{
		projectionRow(audit.Cursor{Generation: archiveGeneration, Phase: audit.CursorLegacy, AuditID: 3}, archiveAt, 32),
		projectionRow(audit.Cursor{Generation: archiveGeneration, Phase: audit.CursorXact, XactID: 50, AuditID: 5}, archiveAt, 9<<20),
		projectionRow(audit.Cursor{Generation: archiveGeneration, Phase: audit.CursorXact, XactID: 50, AuditID: 6}, archiveAt, 32),
	}
	bucket := gcstest.ServeGCS(t, archiveTestBucket)
	key := writeArchive(t, bucket, start, rows...)
	env := standEnv(bucket)
	run := func(t *testing.T, bucket *gcstest.GCS, env []string, args ...string) verifyRun {
		t.Helper()
		before := len(bucket.Requests())
		result := verify(t, binary, env, args...)
		onlyReads(t, bucket, before)
		return result
	}
	verdict := func(t *testing.T, got verifyRun, exit int, last string, contains ...string) {
		t.Helper()
		if got.exit != exit || !strings.HasPrefix(got.last(), last) {
			t.Fatalf("exit %d, last line %q; want exit %d and a last line starting %q", got.exit, got.last(), exit, last)
		}
		for _, text := range contains {
			if !strings.Contains(got.last(), text) {
				t.Fatalf("last line %q does not name %q", got.last(), text)
			}
		}
	}

	t.Run("0 every row verified", func(t *testing.T) {
		got := run(t, bucket, env, "--bucket", archiveTestBucket, "--index", key, "--all-rows")
		verdict(t, got, exitArchiveVerified, "PASS: 3 logical rows, 1 fragmented")
		if len(got.lines()) != 4 {
			t.Fatalf("stdout %q; want a line per row and PASS", truncate(got.stdout))
		}
	})
	t.Run("3 a row id the index does not hold", func(t *testing.T) {
		got := run(t, bucket, env, "--bucket", archiveTestBucket, "--index", key, "--row-id", "4")
		verdict(t, got, exitArchiveIncomplete, "FAIL: ", "incomplete", key)
	})
	t.Run("3 a missing fragment", func(t *testing.T) {
		partial := gcstest.ServeGCS(t, archiveTestBucket)
		prefix := fmt.Sprintf("audit/v1/rows/%s/5/1/", archiveGeneration)
		for _, name := range []string{key, prefix + "part-0", prefix + "part-2", prefix + "manifest.json"} {
			stored, _ := bucket.Inspect(name)
			partial.SeedObject(name, gcstest.Seed{ContentType: stored.ContentType, Body: stored.Body, Metadata: stored.Metadata})
		}
		got := run(t, partial, standEnv(partial), "--bucket", archiveTestBucket, "--index", key, "--row-id", "5")
		verdict(t, got, exitArchiveIncomplete, "FAIL: ", "incomplete", prefix+"part-1")
		if len(got.lines()) != 1 {
			t.Fatalf("a manifest without its fragments printed a witness: %q", got.stdout)
		}
	})
	t.Run("3 a missing index", func(t *testing.T) {
		missing := archiveIndexKey(rows[2].cursor)
		got := run(t, bucket, env, "--bucket", archiveTestBucket, "--index", missing, "--all-rows")
		verdict(t, got, exitArchiveIncomplete, "FAIL: ", "incomplete", missing)
	})
	t.Run("4 an index whose bytes differ from its digest", func(t *testing.T) {
		altered := gcstest.ServeGCS(t, archiveTestBucket)
		stored, _ := bucket.Inspect(key)
		body := bytes.Clone(stored.Body)
		body[len(body)-3] ^= 0x01
		altered.SeedObject(key, gcstest.Seed{ContentType: stored.ContentType, Body: body, Metadata: stored.Metadata})
		got := run(t, altered, standEnv(altered), "--bucket", archiveTestBucket, "--index", key, "--all-rows")
		verdict(t, got, exitArchiveCorrupt, "FAIL: ", "corrupt", "sha256")
	})
	t.Run("5 a row whose identity is not its record's", func(t *testing.T) {
		foreign := gcstest.ServeGCS(t, archiveTestBucket)
		claimed := audit.Cursor{Generation: archiveGeneration, Phase: audit.CursorXact, XactID: 50, AuditID: 7}
		other := projectionRow(audit.Cursor{Generation: archiveGeneration, Phase: audit.CursorXact, XactID: 50, AuditID: 8}, archiveAt, 32)
		index := seedInlineIndex(foreign, start, claimed, other.bytes, "1")
		got := run(t, foreign, standEnv(foreign), "--bucket", archiveTestBucket, "--index", index, "--all-rows")
		verdict(t, got, exitArchiveForeign, "FAIL: ", "foreign", "identity")
	})
	t.Run("1 a bucket that refuses the read", func(t *testing.T) {
		refusing := gcstest.ServeGCS(t, archiveTestBucket)
		stored, _ := bucket.Inspect(key)
		refusing.SeedObject(key, gcstest.Seed{ContentType: stored.ContentType, Body: stored.Body, Metadata: stored.Metadata})
		refusing.Grant()
		got := run(t, refusing, standEnv(refusing), "--bucket", archiveTestBucket, "--index", key, "--all-rows")
		verdict(t, got, exitArchiveUnknown, "UNKNOWN: ", "403")
	})
	t.Run("1 an unsupported projection version", func(t *testing.T) {
		later := gcstest.ServeGCS(t, archiveTestBucket)
		index := seedInlineIndex(later, start, rows[0].cursor, rows[0].bytes, "2")
		got := run(t, later, standEnv(later), "--bucket", archiveTestBucket, "--index", index, "--all-rows")
		verdict(t, got, exitArchiveUnknown, "UNKNOWN: ", "version")
	})
	t.Run("2 a malformed use", func(t *testing.T) {
		for _, args := range [][]string{
			{"--index", key, "--all-rows"},
			{"--bucket", archiveTestBucket, "--all-rows"},
			{"--bucket", archiveTestBucket, "--index", key},
			{"--bucket", archiveTestBucket, "--index", key, "--all-rows", "--row-id", "3"},
			{"--bucket", archiveTestBucket, "--index", key, "--row-id", "03"},
			{"--bucket", "gs://" + archiveTestBucket, "--index", key, "--all-rows"},
			{"--bucket", archiveTestBucket, "--index", key, "--all-rows", "extra"},
			{"--bucket", archiveTestBucket, "--index", key, "--all-rows", "--database", "x"},
		} {
			got := run(t, bucket, env, args...)
			if got.exit != exitArchiveUsage || got.stdout != "" || !strings.Contains(got.stderr, "usage: broker "+auditExportVerifyForm) {
				t.Fatalf("%q: exit %d, stdout %q, stderr %q; want exit 2, the usage on standard error alone", args, got.exit, got.stdout, got.stderr)
			}
		}
	})
	t.Run("2 the stand-in under a production store", func(t *testing.T) {
		before := len(bucket.Requests())
		for _, production := range []string{"", "BROKER_SECRETS_STORE=aws-secrets-manager", "BROKER_SECRETS_STORE=gcp-secret-manager"} {
			env := []string{"BROKER_AUDIT_TEST_GCS_URL=" + bucket.URL()}
			if production != "" {
				env = append(env, production)
			}
			got := verify(t, binary, env, "--bucket", archiveTestBucket, "--index", key, "--all-rows")
			if got.exit != exitArchiveUsage || got.stdout != "" || !strings.Contains(got.stderr, "BROKER_AUDIT_TEST_GCS_URL") || !strings.Contains(got.stderr, "is no development store") {
				t.Fatalf("%q: exit %d, stdout %q, stderr %q; want exit 2 naming the stand-in setting and the store", production, got.exit, got.stdout, got.stderr)
			}
		}
		if after := len(bucket.Requests()); after != before {
			t.Fatalf("a refused stand-in received %d requests", after-before)
		}
	})
}
