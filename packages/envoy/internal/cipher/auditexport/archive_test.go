package auditexport_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/testwait"
	"google.golang.org/api/googleapi"
)

// TestEveryArchiveObjectFormIsBoundedAndVerified is the inventory of the archive's physical
// forms: a batch index's inline record and manifest record, a binary fragment and a row
// manifest. The batch writer writes each, the stand holds exactly the schema's bytes within the
// form's bound, and the content verifier reads each back to a witness.
func TestEveryArchiveObjectFormIsBoundedAndVerified(t *testing.T) {
	t.Parallel()
	start := audit.GenerationStart(testGeneration)

	t.Run("inventory", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		large, largeRow := oversized(t, xactRow(41, 9))
		inline := small(xactRow(41, 12))
		inlineRow := inline.projected(t)
		batch := newBatch(t, archive, start)
		mustAdd(t, batch, large, inline)
		summary := mustPublish(t, batch)
		if summary.Adopted || summary.Key != indexKey(start) || summary.Start != start || summary.End != inline.cursor || summary.Rows != 2 || summary.Fragmented != 1 {
			t.Fatalf("summary = %+v", summary)
		}
		indexBody := []byte(manifestRecord(large.cursor, largeRow) + inlineRecord(inline.cursor, inlineRow))
		type form struct {
			name, key, contentType string
			body                   []byte
			metadata               map[string]string
			bound                  int
		}
		inventory := []form{
			{"batch index", indexKey(start), "application/x-ndjson", indexBody, indexMetadata(start, inline.cursor, 2, indexBody), auditexport.MaxObjectSize},
			{"row manifest", manifestKey(large.cursor), "application/json", []byte(manifestBody(large.cursor, largeRow)), rowMetadata(large.cursor), auditexport.MaxManifestBytes},
		}
		parts := (len(largeRow) + fragmentBytes - 1) / fragmentBytes
		for part := range parts {
			inventory = append(inventory, form{fmt.Sprintf("fragment %d", part), partKey(large.cursor, part), "application/octet-stream",
				fragment(largeRow, part), partMetadata(large.cursor, part), fragmentBytes})
		}
		for _, form := range inventory {
			stored, held := bucket.Inspect(form.key)
			if !held || stored.ContentType != form.contentType || !bytes.Equal(stored.Body, form.body) || !maps.Equal(stored.Metadata, form.metadata) {
				t.Fatalf("%s: held=%v, type=%q, %d bytes, metadata=%v; want the schema's %d bytes", form.name, held, stored.ContentType, len(stored.Body), stored.Metadata, len(form.body))
			}
			if len(stored.Body) > form.bound || len(stored.Body) > auditexport.MaxObjectSize {
				t.Fatalf("%s: %d bytes exceed its bound %d", form.name, len(stored.Body), form.bound)
			}
		}
		if parts != 3 {
			t.Fatalf("fixture has %d fragments, want 3", parts)
		}
		// Fragments are cut from the redacted bytes wherever the recipe falls: the first cut
		// inside a JSON escape, the second inside a UTF-8 sequence.
		escape := bytes.LastIndexByte(largeRow[:fragmentBytes], '\\')
		if escape <= fragmentBytes-6 || !bytes.HasPrefix(largeRow[escape:], []byte(`\u003c`)) || utf8.RuneStart(largeRow[2*fragmentBytes]) {
			t.Fatal("the fixture's fragment cuts do not split an escape and a rune")
		}
		if bytes.Contains(largeRow, []byte("NotASecret")) || !bytes.Contains(largeRow[:fragmentBytes], []byte(`"note":"[redacted]"`)) {
			t.Fatal("a fragment holds the unredacted credential shape")
		}
		witnesses, err := verifyAll(t, archive, indexKey(start))
		if err != nil || len(witnesses) != 2 {
			t.Fatalf("verify: %d witnesses, error=%v", len(witnesses), err)
		}
		want := []string{
			fmt.Sprintf(`{"source_generation":"%s","xact_id":"41","audit_id":9,"at":"2026-03-04T05:06:07.000008Z","projection_version":1,"bytes":%d,"sha256":"%x","form":"fragmented"}`, testGenerationText, len(largeRow), sha256.Sum256(largeRow)),
			fmt.Sprintf(`{"source_generation":"%s","xact_id":"41","audit_id":12,"at":"2026-03-04T05:06:07.000008Z","projection_version":1,"bytes":%d,"sha256":"%x","form":"inline"}`, testGenerationText, len(inlineRow), sha256.Sum256(inlineRow)),
		}
		for i, witness := range witnesses {
			if line, err := witness.MarshalJSON(); err != nil || string(line) != want[i] {
				t.Fatalf("witness %d = %s, error=%v\nwant %s", i, line, err, want[i])
			}
		}
		for _, row := range []fixture{large, inline} {
			var selected []auditexport.Witness
			if _, err := archive.VerifyIndex(t.Context(), indexKey(start), auditexport.RowID(row.cursor.AuditID), func(w auditexport.Witness) error {
				selected = append(selected, w)
				return nil
			}); err != nil || len(selected) != 1 || selected[0].Cursor() != row.cursor {
				t.Fatalf("row %d: %d witnesses, error=%v", row.cursor.AuditID, len(selected), err)
			}
		}
		_, err = archive.VerifyIndex(t.Context(), indexKey(start), auditexport.RowID(10), nil)
		requireKind(t, err, auditexport.ErrIncomplete)
	})

	t.Run("command projections", func(t *testing.T) {
		t.Parallel()
		cut := strings.Repeat("a", 246) + strings.Join([]string{"gh", "p_", "AAAAAA"}, "")
		command := array{cut, nil, strings.Repeat("a", 254) + "雪tail", "nul\x00", "xoxb-a " + strings.Repeat("b", 244) + "雪"}
		args := []string{cut, "", strings.Repeat("a", 254) + "雪tail", "nul\x00", "xoxb-a " + strings.Repeat("b", 244) + "雪"}
		for len(command) < 35 {
			command = append(command, "arg")
			args = append(args, "arg")
		}
		// The expected command uses the semantic redactor, never Projection or
		// fixture.projected. Incompatible legacy arrays keep their nulls and length.
		recorded := (audit.Redactor{}).Command(args).Args()
		if len(recorded) != 32 || recorded[0] != strings.Repeat("a", 246)+"[redacted]" || recorded[1] != "" {
			t.Fatal("fixture does not exercise the command cut, null and argument limit")
		}
		for _, test := range []struct {
			name  string
			input any
			want  any
		}{
			{"command", command, recorded},
			{"legacy mixed", array{cut, nil, false, object{{"key", "xoxb-a!"}}}, []any{cut, nil, false, map[string]any{"key": "[redacted]!"}}},
			{"empty command", array{}, []string{}},
			{"null command", nil, nil},
		} {
			t.Run(test.name, func(t *testing.T) {
				archive, bucket := newArchive(t)
				row := small(xactRow(42, 13))
				row.detail = object{{"command", test.input}}
				row.facts = object{{"raw", row.detail}}
				value, err := json.Marshal(test.want)
				if err != nil {
					t.Fatal(err)
				}
				detail := `{"command":` + string(value) + `}`
				want := []byte(fmt.Sprintf(`{"source_generation":"%s","audit_id":13,"at":"2026-03-04T05:06:07.000008Z","xact_id":"42","kind":"grant.used","enrollment_id":null,"request_id":null,"grant_id":null,"actor":"broker:test","detail":%s,"facts":{"raw":%s}}`, testGenerationText, detail, detail))
				batch := newBatch(t, archive, start)
				mustAdd(t, batch, row)
				mustPublish(t, batch)
				stored, held := bucket.Inspect(indexKey(start))
				if !held || !bytes.Equal(stored.Body, []byte(inlineRecord(row.cursor, want))) {
					t.Fatal("archive command bytes differ from the independent semantic reconstruction")
				}
				witnesses, err := verifyAll(t, archive, indexKey(start))
				if err != nil || len(witnesses) != 1 || witnesses[0].Bytes != int64(len(want)) || witnesses[0].SHA256 != sha256.Sum256(want) {
					t.Fatalf("command archive witness differs from the independent reconstruction: %v", err)
				}
			})
		}
	})

	t.Run("inline boundary", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		// An inline record's envelope and newline, which count against the index bound.
		overhead := len(inlineRecord(xactRow(1, 1), nil))
		first := small(xactRow(50, 1))
		exact, exactRow := padded(t, xactRow(50, 2), auditexport.MaxObjectSize-overhead)
		over, overRow := padded(t, xactRow(50, 3), auditexport.MaxObjectSize-overhead+1)

		one := newBatch(t, archive, start)
		mustAdd(t, one, first)
		if added, err := one.Add(t.Context(), exact.row()); err != nil || added {
			t.Fatalf("a row that only exceeds a nonempty batch's space: added=%v, error=%v; want it carried to the next batch", added, err)
		}
		for _, key := range []string{partKey(exact.cursor, 0), manifestKey(exact.cursor)} {
			if _, held := bucket.Inspect(key); held {
				t.Fatalf("a carried ordinary row was fragmented: %s", key)
			}
		}
		mustPublish(t, one)
		two := newBatch(t, archive, first.cursor)
		mustAdd(t, two, exact)
		mustPublish(t, two)
		three := newBatch(t, archive, exact.cursor)
		mustAdd(t, three, over)
		mustPublish(t, three)

		for _, want := range []struct {
			start audit.Cursor
			body  string
			form  auditexport.Form
		}{
			{start, inlineRecord(first.cursor, first.projected(t)), auditexport.FormInline},
			{first.cursor, inlineRecord(exact.cursor, exactRow), auditexport.FormInline},
			{exact.cursor, manifestRecord(over.cursor, overRow), auditexport.FormFragmented},
		} {
			stored, _ := bucket.Inspect(indexKey(want.start))
			if string(stored.Body) != want.body {
				t.Fatalf("index after %s holds %d bytes, want the %d-byte record", position(want.start), len(stored.Body), len(want.body))
			}
			witnesses, err := verifyAll(t, archive, indexKey(want.start))
			if err != nil || len(witnesses) != 1 || witnesses[0].Form != want.form {
				t.Fatalf("index after %s: %v, error=%v", position(want.start), witnesses, err)
			}
		}
		if stored, _ := bucket.Inspect(indexKey(first.cursor)); len(stored.Body) != auditexport.MaxObjectSize {
			t.Fatalf("the exact-fit index is %d bytes, want %d", len(stored.Body), auditexport.MaxObjectSize)
		}
		if last, held := bucket.Inspect(partKey(over.cursor, 1)); !held || len(last.Body) != len(overRow)-fragmentBytes {
			t.Fatal("a row one byte over the bound was not cut into a full and a final fragment")
		}
	})

	t.Run("row-count boundary", func(t *testing.T) {
		t.Parallel()
		archive, _ := newArchive(t)
		rows := make([]fixture, auditexport.MaxIndexRows+1)
		for i := range rows {
			rows[i] = small(xactRow(60, int64(i+1)))
		}
		batch := newBatch(t, archive, start)
		mustAdd(t, batch, rows[:auditexport.MaxIndexRows]...)
		if added, err := batch.Add(t.Context(), rows[auditexport.MaxIndexRows].row()); err != nil || added {
			t.Fatalf("row %d: added=%v, error=%v; want it carried", auditexport.MaxIndexRows+1, added, err)
		}
		summary := mustPublish(t, batch)
		nextRecord := len(inlineRecord(rows[auditexport.MaxIndexRows].cursor, rows[auditexport.MaxIndexRows].projected(t)))
		if summary.Rows != auditexport.MaxIndexRows || summary.End != rows[auditexport.MaxIndexRows-1].cursor || summary.Bytes+nextRecord > auditexport.MaxObjectSize {
			t.Fatalf("summary = %+v; want the row count, not the bytes, to end the batch", summary)
		}
		witnesses, err := verifyAll(t, archive, indexKey(start))
		if err != nil || len(witnesses) != auditexport.MaxIndexRows {
			t.Fatalf("verify: %d witnesses, error=%v", len(witnesses), err)
		}
		for i, witness := range witnesses {
			if witness.Cursor() != rows[i].cursor {
				t.Fatalf("witness %d is row %d", i, witness.AuditID)
			}
		}
		next := newBatch(t, archive, summary.End)
		mustAdd(t, next, rows[auditexport.MaxIndexRows])
		mustPublish(t, next)
	})

	t.Run("cursor phases", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		first := []fixture{small(legacyRow(5)), small(legacyRow(9)), small(xactRow(3, 6)), small(xactRow(7, 1)), small(xactRow(7, 2))}
		second := []fixture{small(xactRow(7, 3)), small(xactRow(8, 1))}
		one := newBatch(t, archive, start)
		mustAdd(t, one, first...)
		end := mustPublish(t, one).End
		// The batch ends inside transaction 7, and the next one starts at that full cursor.
		two := newBatch(t, archive, end)
		mustAdd(t, two, second...)
		mustPublish(t, two)
		for _, key := range []string{
			"audit/v1/" + testGenerationText + "/l-00000000000000000000-0000000000000000000.ndjson",
			"audit/v1/" + testGenerationText + "/x-00000000000000000007-0000000000000000002.ndjson",
		} {
			if _, held := bucket.Inspect(key); !held {
				t.Fatalf("no index %s", key)
			}
		}
		var got []audit.Cursor
		for _, at := range []audit.Cursor{start, end} {
			witnesses, err := verifyAll(t, archive, indexKey(at))
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range witnesses {
				got = append(got, w.Cursor())
			}
		}
		var want []audit.Cursor
		for _, row := range append(first, second...) {
			want = append(want, row.cursor)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("verified cursors = %v, want %v", got, want)
		}
		legacy, err := witnessOf(t, archive, indexKey(start), 5)
		if line, _ := legacy.MarshalJSON(); err != nil || !legacy.Legacy || !bytes.Contains(line, []byte(`"xact_id":null`)) {
			t.Fatalf("legacy witness = %s, error=%v", line, err)
		}
		three := newBatch(t, archive, xactRow(8, 1))
		other := xactRow(9, 1)
		other.Generation[0]++
		for _, refused := range []audit.Cursor{xactRow(8, 1), xactRow(7, 9), legacyRow(10), other, {Generation: testGeneration, Phase: 'y', AuditID: 1}} {
			if added, err := three.Add(t.Context(), small(refused).row()); err == nil || added {
				t.Fatalf("row %+v after (x,8,1): added=%v, error=%v", refused, added, err)
			}
		}
		// A stored index whose records go backward is corrupt.
		backward := inlineRecord(xactRow(7, 2), small(xactRow(7, 2)).projected(t)) + inlineRecord(xactRow(7, 1), small(xactRow(7, 1)).projected(t))
		seedIndex(bucket, xactRow(6, 1), xactRow(7, 1), 2, backward)
		_, err = verifyAll(t, archive, indexKey(xactRow(6, 1)))
		requireKind(t, err, auditexport.ErrCorrupt)
	})

	t.Run("unsupported version", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		if _, err := archive.NewBatch(audit.ProjectionVersion1+1, start); !errors.Is(err, auditexport.ErrUnsupportedVersion) {
			t.Fatalf("a batch of an unknown version: %v", err)
		}
		row := small(xactRow(3, 3))
		body := inlineRecord(row.cursor, row.projected(t))
		metadata := indexMetadata(start, row.cursor, 1, []byte(body))
		metadata["projection_version"] = "2"
		bucket.SeedObject(indexKey(start), gcstest.Seed{ContentType: "application/x-ndjson", Body: []byte(body), Metadata: metadata})
		observed := 0
		_, err := archive.VerifyIndex(t.Context(), indexKey(start), auditexport.AllRows(), func(auditexport.Witness) error { observed++; return nil })
		if !errors.Is(err, auditexport.ErrUnsupportedVersion) || observed != 0 {
			t.Fatalf("an index of an unknown version: %v, %d witnesses", err, observed)
		}
		requireKind(t, err, nil)
	})
}

func witnessOf(t *testing.T, archive *auditexport.Archive, key string, id int64) (auditexport.Witness, error) {
	t.Helper()
	var got auditexport.Witness
	_, err := archive.VerifyIndex(t.Context(), key, auditexport.RowID(id), func(w auditexport.Witness) error {
		got = w
		return nil
	})
	return got, err
}

// TestAManifestCannotConfirmMissingOrReorderedParts reads a fragmented row whose stored
// objects lack, repeat, reorder, corrupt or misname a part, or whose manifest is another row's
// or disagrees with its record. None of them yields a witness, and each fails with its class.
func TestAManifestCannotConfirmMissingOrReorderedParts(t *testing.T) {
	t.Parallel()
	archive, source := newArchive(t)
	start := audit.GenerationStart(testGeneration)
	large, row := oversized(t, xactRow(70, 5))
	c := large.cursor
	batch := newBatch(t, archive, start)
	mustAdd(t, batch, large)
	mustPublish(t, batch)
	index, manifest := indexKey(start), manifestKey(c)
	p := []string{partKey(c, 0), partKey(c, 1), partKey(c, 2)}
	all := append([]string{index, manifest}, p...)
	except := func(skip ...string) []string {
		return slices.DeleteFunc(slices.Clone(all), func(key string) bool { return slices.Contains(skip, key) })
	}
	part := func(i int) gcstest.StoredObject {
		object, _ := source.Inspect(p[i])
		return object
	}
	seedPart := func(to *gcstest.GCS, key string, body []byte, metadata map[string]string) {
		to.SeedObject(key, gcstest.Seed{ContentType: "application/octet-stream", Body: body, Metadata: metadata})
	}
	for _, tc := range []struct {
		name string
		kind error
		keys []string
		seed func(*gcstest.GCS)
	}{
		{"missing middle part", auditexport.ErrIncomplete, except(p[1]), nil},
		{"missing last part", auditexport.ErrIncomplete, except(p[2]), nil},
		{"manifest without parts", auditexport.ErrIncomplete, []string{index, manifest}, nil},
		{"parts without manifest", auditexport.ErrIncomplete, except(manifest), nil},
		{"repeated part", auditexport.ErrCorrupt, except(p[1]), func(to *gcstest.GCS) { seedPart(to, p[1], part(0).Body, part(0).Metadata) }},
		{"repeated bytes under the right label", auditexport.ErrCorrupt, except(p[1]), func(to *gcstest.GCS) { seedPart(to, p[1], part(0).Body, partMetadata(c, 1)) }},
		{"reordered parts", auditexport.ErrCorrupt, except(p[0], p[1]), func(to *gcstest.GCS) {
			seedPart(to, p[0], part(1).Body, part(1).Metadata)
			seedPart(to, p[1], part(0).Body, part(0).Metadata)
		}},
		{"reordered bytes under the right labels", auditexport.ErrCorrupt, except(p[0], p[1]), func(to *gcstest.GCS) {
			seedPart(to, p[0], part(1).Body, partMetadata(c, 0))
			seedPart(to, p[1], part(0).Body, partMetadata(c, 1))
		}},
		{"one corrupt byte", auditexport.ErrCorrupt, except(p[1]), func(to *gcstest.GCS) {
			body := bytes.Clone(part(1).Body)
			body[len(body)/2] ^= 0x01
			seedPart(to, p[1], body, partMetadata(c, 1))
		}},
		{"truncated last part", auditexport.ErrCorrupt, except(p[2]), func(to *gcstest.GCS) {
			body := part(2).Body
			seedPart(to, p[2], body[:len(body)-1], partMetadata(c, 2))
		}},
		{"extended last part", auditexport.ErrCorrupt, except(p[2]), func(to *gcstest.GCS) {
			seedPart(to, p[2], append(bytes.Clone(part(2).Body), ' '), partMetadata(c, 2))
		}},
		{"foreign manifest", auditexport.ErrForeign, except(manifest), func(to *gcstest.GCS) {
			to.SeedObject(manifest, gcstest.Seed{ContentType: "application/json", Body: []byte(manifestBody(xactRow(70, 6), row)), Metadata: rowMetadata(c)})
		}},
		{"foreign part", auditexport.ErrForeign, except(p[1]), func(to *gcstest.GCS) {
			metadata := partMetadata(c, 1)
			metadata["audit_id"] = "6"
			seedPart(to, p[1], part(1).Body, metadata)
		}},
		{"manifest disagreeing with its record", auditexport.ErrCorrupt, except(manifest), func(to *gcstest.GCS) {
			to.SeedObject(manifest, gcstest.Seed{ContentType: "application/json", Body: []byte(manifestBody(c, row[:len(row)-1])), Metadata: rowMetadata(c)})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reader, to := newArchive(t)
			copyObjects(t, source, to, tc.keys...)
			if tc.seed != nil {
				tc.seed(to)
			}
			for _, selection := range []auditexport.Selection{auditexport.AllRows(), auditexport.RowID(c.AuditID)} {
				observed := 0
				_, err := reader.VerifyIndex(t.Context(), index, selection, func(auditexport.Witness) error { observed++; return nil })
				requireKind(t, err, tc.kind)
				if observed != 0 {
					t.Fatal("an invalid fragmented row produced a witness")
				}
			}
		})
	}
	// The unchanged objects verify: each failure above is its mutation's.
	witnesses, err := verifyAll(t, archive, index)
	if err != nil || len(witnesses) != 1 || witnesses[0].SHA256 != sha256.Sum256(row) || witnesses[0].Bytes != int64(len(row)) {
		t.Fatalf("the complete row: %v, error=%v", witnesses, err)
	}
}

// TestAnExistingPositionalPartMustMatchItsContent: a positional object that already exists,
// or whose create had no definite answer, is reused only when its actual bytes are the expected
// ones. A conflicting one fails without a manifest, an index or a change to the stored object,
// and a stored index is adopted only from its own verified content.
func TestAnExistingPositionalPartMustMatchItsContent(t *testing.T) {
	t.Parallel()
	start := audit.GenerationStart(testGeneration)
	large, row := oversized(t, xactRow(80, 3))
	c := large.cursor
	seedPart := func(bucket *gcstest.GCS, part int, body []byte, metadata map[string]string) gcstest.StoredObject {
		bucket.SeedObject(partKey(c, part), gcstest.Seed{ContentType: "application/octet-stream", Body: body, Metadata: metadata})
		object, _ := bucket.Inspect(partKey(c, part))
		return object
	}
	refused := func(t *testing.T, archive *auditexport.Archive, bucket *gcstest.GCS, kind error) {
		t.Helper()
		batch := newBatch(t, archive, start)
		added, err := batch.Add(t.Context(), large.row())
		if added {
			t.Fatal("a conflicting positional object was accepted")
		}
		requireKind(t, err, kind)
		if _, held := bucket.Inspect(indexKey(start)); held {
			t.Fatal("a refused row reached an index")
		}
		// A refused row leaves the batch empty and usable for a later valid row.
		if _, err := batch.Publish(t.Context(), nil); err == nil {
			t.Fatal("publishing the batch after its refused row succeeded")
		}
		mustAdd(t, batch, small(xactRow(81, 1)))
		summary := mustPublish(t, batch)
		if summary.Rows != 1 {
			t.Fatalf("the index after a refused row holds %d rows, want only the later valid row", summary.Rows)
		}
		witnesses, err := verifyAll(t, archive, summary.Key)
		if err != nil {
			t.Fatal(err)
		}
		for _, witness := range witnesses {
			if witness.Cursor() == c {
				t.Fatal("the refused row reached the later valid row's index")
			}
		}
	}

	t.Run("matching part is reused", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		before := seedPart(bucket, 0, fragment(row, 0), partMetadata(c, 0))
		batch := newBatch(t, archive, start)
		mustAdd(t, batch, large)
		mustPublish(t, batch)
		if after, _ := bucket.Inspect(partKey(c, 0)); after.Generation != before.Generation {
			t.Fatal("an existing matching part was written again")
		}
		if witnesses, err := verifyAll(t, archive, indexKey(start)); err != nil || len(witnesses) != 1 {
			t.Fatalf("verify: %v, error=%v", witnesses, err)
		}
	})

	t.Run("conflicting bytes are refused", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		body := bytes.Clone(fragment(row, 1))
		body[100] ^= 0x01
		before := seedPart(bucket, 1, body, partMetadata(c, 1))
		refused(t, archive, bucket, auditexport.ErrCorrupt)
		if after, _ := bucket.Inspect(partKey(c, 1)); after.Generation != before.Generation || !bytes.Equal(after.Body, body) {
			t.Fatal("the conflicting part was replaced")
		}
		if _, held := bucket.Inspect(manifestKey(c)); held {
			t.Fatal("a manifest was written over a conflicting part")
		}
	})

	t.Run("conflicting metadata is refused", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		seedPart(bucket, 0, fragment(row, 0), partMetadata(c, 1))
		refused(t, archive, bucket, auditexport.ErrCorrupt)
	})

	t.Run("uncertain part create is confirmed by its bytes", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		bucket.LoseNextUploadResponse()
		batch := newBatch(t, archive, start)
		mustAdd(t, batch, large)
		mustPublish(t, batch)
		if stored, _ := bucket.Inspect(partKey(c, 0)); !bytes.Equal(stored.Body, fragment(row, 0)) {
			t.Fatal("the part whose answer was lost does not hold its bytes")
		}
	})

	t.Run("failed part create confirms nothing", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		bucket.FailNextUpload()
		batch := newBatch(t, archive, start)
		added, err := batch.Add(t.Context(), large.row())
		var apiErr *googleapi.Error
		if added || !errors.As(err, &apiErr) || apiErr.Code != http.StatusServiceUnavailable {
			t.Fatalf("failed create: added=%v, error=%v", added, err)
		}
		requireKind(t, err, nil)
		if _, held := bucket.Inspect(partKey(c, 0)); held {
			t.Fatal("a failed create stored a part")
		}
		mustAdd(t, batch, large)
		mustPublish(t, batch)
	})

	t.Run("conflicting manifest is refused", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		stale := []byte(manifestBody(c, row[:len(row)-1]))
		bucket.SeedObject(manifestKey(c), gcstest.Seed{ContentType: "application/json", Body: stale, Metadata: rowMetadata(c)})
		refused(t, archive, bucket, auditexport.ErrCorrupt)
		if stored, _ := bucket.Inspect(manifestKey(c)); !bytes.Equal(stored.Body, stale) {
			t.Fatal("the conflicting manifest was replaced")
		}
	})

	t.Run("foreign manifest is refused", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		bucket.SeedObject(manifestKey(c), gcstest.Seed{ContentType: "application/json", Body: []byte(manifestBody(xactRow(80, 4), row)), Metadata: rowMetadata(c)})
		refused(t, archive, bucket, auditexport.ErrForeign)
	})

	rows := []fixture{small(xactRow(90, 1)), small(xactRow(90, 2)), small(xactRow(91, 1))}

	t.Run("uncertain index create is confirmed by its bytes", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		batch := newBatch(t, archive, start)
		mustAdd(t, batch, rows...)
		bucket.LoseNextUploadResponse()
		summary := mustPublish(t, batch)
		if summary.Adopted || summary.End != rows[2].cursor {
			t.Fatalf("summary = %+v", summary)
		}
	})

	t.Run("failed index create confirms nothing", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		batch := newBatch(t, archive, start)
		mustAdd(t, batch, rows...)
		bucket.FailNextUpload()
		_, err := batch.Publish(t.Context(), nil)
		requireKind(t, err, nil)
		if _, held := bucket.Inspect(indexKey(start)); held {
			t.Fatal("a failed create stored an index")
		}
	})

	t.Run("a differently sized winner is adopted from its own content", func(t *testing.T) {
		t.Parallel()
		archive, _ := newArchive(t)
		winner := newBatch(t, archive, start)
		mustAdd(t, winner, rows...)
		won := mustPublish(t, winner)
		loser := newBatch(t, archive, start)
		mustAdd(t, loser, rows[:2]...)
		var observed []audit.Cursor
		summary, err := loser.Publish(t.Context(), func(w auditexport.Witness) error {
			observed = append(observed, w.Cursor())
			return nil
		})
		if err != nil || !summary.Adopted || summary.End != won.End || summary.Rows != 3 || summary.SHA256 != won.SHA256 {
			t.Fatalf("loser summary = %+v, error=%v; want the winner's", summary, err)
		}
		if !slices.Equal(observed, []audit.Cursor{rows[0].cursor, rows[1].cursor, rows[2].cursor}) {
			t.Fatalf("observed %v; want every row of the winner", observed)
		}
	})

	t.Run("a corrupt winner is not adopted", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		seedIndex(bucket, start, rows[0].cursor, 1, inlineRecord(rows[0].cursor, []byte(`{"not":"a projection"}`)))
		loser := newBatch(t, archive, start)
		mustAdd(t, loser, rows[0])
		_, err := loser.Publish(t.Context(), func(auditexport.Witness) error { return errors.New("observed a corrupt winner") })
		requireKind(t, err, auditexport.ErrCorrupt)
	})

	t.Run("a foreign winner is not adopted", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		body := []byte(inlineRecord(rows[1].cursor, rows[1].projected(t)))
		metadata := indexMetadata(rows[0].cursor, rows[1].cursor, 1, body)
		bucket.SeedObject(indexKey(start), gcstest.Seed{ContentType: "application/x-ndjson", Body: body, Metadata: metadata})
		loser := newBatch(t, archive, start)
		mustAdd(t, loser, rows[0])
		_, err := loser.Publish(t.Context(), nil)
		requireKind(t, err, auditexport.ErrForeign)
	})
}

// TestAnArchiveIdentityIsCountedOnceAcrossCrashStages restarts the writer from each state a
// crash can leave, with the progress cursor unchanged, and from the committed cursor after it.
// Each restart reuses the objects already confirmed, never rewrites one, and the identity
// appears in exactly one verified record.
func TestAnArchiveIdentityIsCountedOnceAcrossCrashStages(t *testing.T) {
	t.Parallel()
	start := audit.GenerationStart(testGeneration)
	large, _ := oversized(t, xactRow(50, 100))
	rows := []fixture{large, small(xactRow(50, 101)), small(xactRow(51, 5))}
	next := small(xactRow(51, 6))
	reference, ref := newArchive(t)
	batch := newBatch(t, reference, start)
	mustAdd(t, batch, rows...)
	end := mustPublish(t, batch).End
	parts := []string{partKey(large.cursor, 0), partKey(large.cursor, 1), partKey(large.cursor, 2)}
	objects := append(slices.Clone(parts), manifestKey(large.cursor), indexKey(start))

	// occurrences counts the verified records of each audit id over the indexes after starts.
	occurrences := func(t *testing.T, archive *auditexport.Archive, starts ...audit.Cursor) map[int64]int {
		t.Helper()
		count := map[int64]int{}
		for _, at := range starts {
			witnesses, err := verifyAll(t, archive, indexKey(at))
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range witnesses {
				count[w.AuditID]++
			}
		}
		return count
	}
	restart := func(t *testing.T, archive *auditexport.Archive, bucket *gcstest.GCS, seeded []string) {
		t.Helper()
		before := map[string]int64{}
		for _, key := range seeded {
			object, _ := bucket.Inspect(key)
			before[key] = object.Generation
		}
		if !slices.Contains(seeded, indexKey(start)) {
			_, err := verifyAll(t, archive, indexKey(start))
			requireKind(t, err, auditexport.ErrIncomplete)
		}
		batch := newBatch(t, archive, start)
		mustAdd(t, batch, rows...)
		if summary := mustPublish(t, batch); summary.End != end || summary.Adopted {
			t.Fatalf("restart summary = %+v; want the reference end, confirmed", summary)
		}
		for _, key := range objects {
			want, _ := ref.Inspect(key)
			got, held := bucket.Inspect(key)
			if !held || !bytes.Equal(got.Body, want.Body) || !maps.Equal(got.Metadata, want.Metadata) {
				t.Fatalf("%s differs from the uninterrupted run's", key)
			}
			if generation, ok := before[key]; ok && got.Generation != generation {
				t.Fatalf("%s was written again", key)
			}
		}
		if count := occurrences(t, archive, start); count[100] != 1 || count[101] != 1 || count[5] != 1 || len(count) != 3 {
			t.Fatalf("occurrences = %v", count)
		}
	}

	for _, stage := range []struct {
		name   string
		seeded []string
	}{
		{"start-source", nil},
		{"crash-partial-parts", parts[:1]},
		{"crash-before-manifest", parts},
		{"crash-after-manifest", append(slices.Clone(parts), manifestKey(large.cursor))},
		{"crash-before-cursor", objects},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			archive, bucket := newArchive(t)
			copyObjects(t, ref, bucket, stage.seeded...)
			restart(t, archive, bucket, stage.seeded)
		})
	}

	t.Run("crash-partial-parts after a failed create", func(t *testing.T) {
		t.Parallel()
		_, bucket := newArchive(t)
		// The second upload, part 1, fails after part 0 was confirmed.
		archive := hookedArchive(t, bucket, 2, bucket.FailNextUpload)
		batch := newBatch(t, archive, start)
		if added, err := batch.Add(t.Context(), large.row()); added || err == nil {
			t.Fatalf("add through a failed part: added=%v, error=%v", added, err)
		}
		if _, held := bucket.Inspect(parts[0]); !held {
			t.Fatal("part 0 was not confirmed before the failure")
		}
		for _, key := range []string{parts[1], manifestKey(large.cursor), indexKey(start)} {
			if _, held := bucket.Inspect(key); held {
				t.Fatalf("%s exists after the failure", key)
			}
		}
		restart(t, archive, bucket, parts[:1])
	})

	t.Run("lost manifest answer", func(t *testing.T) {
		t.Parallel()
		_, bucket := newArchive(t)
		copyObjects(t, ref, bucket, parts...)
		// Three part creates collide, then the manifest's answer is lost.
		archive := hookedArchive(t, bucket, 4, bucket.LoseNextUploadResponse)
		restart(t, archive, bucket, parts)
	})

	t.Run("restart-after-cursor", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		copyObjects(t, ref, bucket, objects...)
		after := newBatch(t, archive, end)
		if added, err := after.Add(t.Context(), large.row()); added || err == nil {
			t.Fatal("a committed row was offered again after its cursor")
		}
		mustAdd(t, after, next)
		mustPublish(t, after)
		if count := occurrences(t, archive, start, end); count[100] != 1 || count[6] != 1 || len(count) != 4 {
			t.Fatalf("occurrences over both indexes = %v", count)
		}
	})

	t.Run("concurrent-large-row", func(t *testing.T) {
		t.Parallel()
		_, bucket := newArchive(t)
		first := hookedArchive(t, bucket, 0, nil)
		second := hookedArchive(t, bucket, 0, nil)
		a, b := newBatch(t, first, start), newBatch(t, second, start)
		mustAdd(t, a, large)
		mustAdd(t, b, large)
		mustAdd(t, a, rows[1:]...)
		mustAdd(t, b, rows[1])
		hold := bucket.HoldNextUpload()
		t.Cleanup(hold.Release)
		type result struct {
			summary  auditexport.IndexSummary
			observed []audit.Cursor
			err      error
		}
		done := make(chan result, 1)
		go func() {
			var r result
			r.summary, r.err = a.Publish(t.Context(), func(w auditexport.Witness) error {
				r.observed = append(r.observed, w.Cursor())
				return nil
			})
			done <- r
		}()
		testwait.Receive(t, "the first exporter's index create", hold.Entered())
		won := mustPublish(t, b)
		hold.Release()
		lost := testwait.Receive(t, "the held exporter's publish", done)
		if lost.err != nil || !lost.summary.Adopted || lost.summary.End != won.End || won.End != rows[1].cursor ||
			!slices.Equal(lost.observed, []audit.Cursor{large.cursor, rows[1].cursor}) {
			t.Fatalf("loser = %+v, observed %v, error=%v; want the winner's end %s", lost.summary, lost.observed, lost.err, position(won.End))
		}
		if err := a.Reset(lost.summary.End); err != nil {
			t.Fatal(err)
		}
		mustAdd(t, a, rows[2])
		mustPublish(t, a)
		if count := occurrences(t, first, start, won.End); count[100] != 1 || count[101] != 1 || count[5] != 1 || len(count) != 3 {
			t.Fatalf("occurrences = %v", count)
		}
	})
}

// TestTheArchiveVerifierReadsDeepRowsAndRefusesMalformedOnes verifies complete rows nested
// beyond encoding/json's 10,000 levels, inline and fragmented, by their actual identity,
// digest, length and end, and refuses rows whose recorded digest matches but whose JSON, root
// fields or identity do not.
func TestTheArchiveVerifierReadsDeepRowsAndRefusesMalformedOnes(t *testing.T) {
	t.Parallel()
	const depth = 12_000
	start := audit.GenerationStart(testGeneration)
	header := func(id int64, xact string) string {
		return fmt.Sprintf(`{"source_generation":"%s","audit_id":%d,"at":"2026-03-04T05:06:07.000008Z","xact_id":%s,"kind":"legacy.kind","enrollment_id":null,"request_id":null,"grant_id":null,"actor":"broker:test"`, testGenerationText, id, xact)
	}
	deep := fixture{cursor: xactRow(20, 1), at: testAt, kind: "legacy.kind", detail: object{{"x", nested{depth, object{{"snow", "雪🙂"}}}}}, facts: absent{}}
	deepRow := header(1, `"20"`) + `,"detail":{"x":` + strings.Repeat("[", depth) + `{"snow":"雪🙂"}` + strings.Repeat("]", depth) + `},"facts":null}`
	if got := deep.projected(t); string(got) != deepRow {
		t.Fatal("the deep fixture's projection differs from its written-out bytes")
	}

	t.Run("deep rows verify", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		bigDeep := deep
		bigDeep.cursor = xactRow(20, 2)
		bigDeep.facts = object{{"session", bigText{pattern: "雪", repeat: 3_000_000}}}
		bigRow := bigDeep.projected(t)
		batch := newBatch(t, archive, start)
		if added, err := batch.Add(t.Context(), bigDeep.row()); err != nil || !added {
			t.Fatalf("deep fragmented row: added=%v, error=%v", added, err)
		}
		mustAdd(t, batch, fixture{cursor: xactRow(20, 3), at: deep.at, kind: deep.kind, detail: deep.detail, facts: deep.facts})
		mustPublish(t, batch)
		witnesses, err := verifyAll(t, archive, indexKey(start))
		if err != nil || len(witnesses) != 2 {
			t.Fatalf("verify: %d witnesses, error=%v", len(witnesses), err)
		}
		inlineRow := header(3, `"20"`) + deepRow[len(header(1, `"20"`)):]
		for i, want := range []struct {
			row  []byte
			form auditexport.Form
		}{{bigRow, auditexport.FormFragmented}, {[]byte(inlineRow), auditexport.FormInline}} {
			w := witnesses[i]
			if w.SHA256 != sha256.Sum256(want.row) || w.Bytes != int64(len(want.row)) || w.Form != want.form || w.SourceGeneration != testGeneration || w.XactID != 20 || w.Legacy || !w.At.Equal(testAt) {
				t.Fatalf("witness %d = %+v", i, w)
			}
		}
		if !bytes.Contains(bigRow, []byte(strings.Repeat("[", depth)+`{"snow"`)) || len(bigRow) <= auditexport.MaxObjectSize {
			t.Fatal("the fragmented fixture is not deep and oversized")
		}
		if stored, _ := bucket.Inspect(indexKey(start)); !bytes.HasSuffix(stored.Body, []byte(inlineRecord(xactRow(20, 3), []byte(inlineRow)))) {
			t.Fatal("the deep inline record differs from the schema's bytes")
		}
	})

	// Each variant's record carries the variant's own length and SHA-256: only content checks
	// can refuse it.
	mutations := []struct {
		name string
		kind error
		row  string
	}{
		{"mismatched bracket at depth", auditexport.ErrCorrupt, replaceAt(deepRow, strings.Index(deepRow, "]")+depth/2, "}")},
		{"comma after an open bracket at depth", auditexport.ErrCorrupt, insertAt(deepRow, strings.Index(deepRow, "[")+depth/2, ",")},
		{"trailing comma at depth", auditexport.ErrCorrupt, insertAt(deepRow, strings.Index(deepRow, "]")+depth/2, ",")},
		{"missing close at depth", auditexport.ErrCorrupt, replaceAt(deepRow, strings.Index(deepRow, "]"), "")},
		{"extra close at depth", auditexport.ErrCorrupt, insertAt(deepRow, strings.Index(deepRow, "]"), "]")},
		{"truncated row", auditexport.ErrCorrupt, deepRow[:len(deepRow)-1]},
		{"malformed literal", auditexport.ErrCorrupt, strings.Replace(deepRow, `"facts":null`, `"facts":nul`, 1)},
		{"duplicate identity field", auditexport.ErrCorrupt, strings.Replace(deepRow, `"audit_id":1,`, `"audit_id":1,"audit_id":1,`, 1)},
		{"conflicting identity field", auditexport.ErrCorrupt, strings.Replace(deepRow, `"facts":null}`, `"facts":null,"audit_id":2}`, 1)},
		{"escaped identity key", auditexport.ErrCorrupt, strings.Replace(deepRow, `"audit_id"`, `"audit\u005fid"`, 1)},
		{"insignificant whitespace", auditexport.ErrCorrupt, strings.Replace(deepRow, `,"kind"`, `, "kind"`, 1)},
		{"another row's id", auditexport.ErrForeign, header(2, `"20"`) + deepRow[len(header(1, `"20"`)):]},
		{"another transaction", auditexport.ErrForeign, header(1, `"21"`) + deepRow[len(header(1, `"20"`)):]},
		{"a legacy row", auditexport.ErrForeign, header(1, `null`) + deepRow[len(header(1, `"20"`)):]},
		{"another generation", auditexport.ErrForeign, strings.Replace(deepRow, testGenerationText, "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f1", 1)},
	}
	for _, m := range mutations {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			archive, bucket := newArchive(t)
			seedIndex(bucket, start, deep.cursor, 1, inlineRecord(deep.cursor, []byte(m.row)))
			observed := 0
			_, err := archive.VerifyIndex(t.Context(), indexKey(start), auditexport.AllRows(), func(auditexport.Witness) error { observed++; return nil })
			requireKind(t, err, m.kind)
			var syntax *audit.JSONStreamError
			if observed != 0 || m.kind == auditexport.ErrCorrupt && !errors.As(err, &syntax) {
				t.Fatalf("variant: %d witnesses, error=%v", observed, err)
			}
		})
	}

	t.Run("mismatched bracket in a fragmented deep row", func(t *testing.T) {
		t.Parallel()
		archive, bucket := newArchive(t)
		c := xactRow(20, 1)
		row := deepRow[:len(deepRow)-len(`,"facts":null}`)] + `,"facts":{"session":"` + strings.Repeat("snow", 2_200_000) + `"}}`
		bad := []byte(replaceAt(row, strings.Index(row, "]")+depth/2, "}"))
		seedFragmented(bucket, c, bad)
		seedIndex(bucket, start, c, 1, manifestRecord(c, bad))
		observed := 0
		_, err := archive.VerifyIndex(t.Context(), indexKey(start), auditexport.AllRows(), func(auditexport.Witness) error { observed++; return nil })
		requireKind(t, err, auditexport.ErrCorrupt)
		if observed != 0 {
			t.Fatal("a malformed fragmented row produced a witness")
		}
		// The same bytes with the bracket intact verify: the refusal is the bracket's.
		good := []byte(row)
		seedFragmented(bucket, c, good)
		seedIndex(bucket, start, c, 1, manifestRecord(c, good))
		if witnesses, err := verifyAll(t, archive, indexKey(start)); err != nil || len(witnesses) != 1 || witnesses[0].SHA256 != sha256.Sum256(good) {
			t.Fatalf("the intact fragmented row: %v, error=%v", witnesses, err)
		}
	})
}

// fillCount records the source operations of one row: each Window call and the buffer it was
// given.
type fillCount struct {
	opens int
	fills []int
}

// fillingWindow is one row's projection as the store's source serves it: each call is one source
// operation that fills the caller's buffer until it is full or the row ends.
type fillingWindow struct {
	projection *audit.Projection
	count      *fillCount
}

func (w fillingWindow) Window(ctx context.Context, dst []byte) (int, bool, error) {
	w.count.fills = append(w.count.fills, len(dst))
	return fillFrom(ctx, w.projection, dst)
}

// counted is f's row, whose opens and fills count records.
func counted(f fixture, count *fillCount) auditexport.Row {
	return auditexport.Row{Cursor: f.cursor, Open: func(version uint32) (auditexport.Window, error) {
		count.opens++
		p, err := audit.NewProjection(version, f.identity(), f.source())
		if err != nil {
			return nil, err
		}
		return fillingWindow{projection: p, count: count}, nil
	}}
}

// TestABatchFillsEachRowOnce: a batch opens each row once and fills it once into its stage. An
// ordinary row takes one fill. A row whose complete record only overflows a nonempty batch stays
// staged: once that batch is published and the batch reset to its end, the row is packed without
// being opened again. An oversized row that meets a nonempty batch is classified by one fill of
// the inline record budget and cut from that staged prefix into its fragments beside the rows
// the batch holds, each later fill at most FillFragments fragments; it is opened once.
func TestABatchFillsEachRowOnce(t *testing.T) {
	t.Parallel()
	archive, bucket := newArchive(t)
	start := audit.GenerationStart(testGeneration)
	overhead := len(inlineRecord(xactRow(1, 1), nil))
	budget := auditexport.MaxObjectSize - overhead
	first, mid := small(xactRow(70, 1)), small(xactRow(70, 3))
	exact, exactRow := padded(t, xactRow(70, 2), budget)
	large, largeRow := oversized(t, xactRow(70, 4))
	counts := map[int64]*fillCount{}
	add := func(t *testing.T, batch *auditexport.Batch, f fixture, want bool) {
		t.Helper()
		if counts[f.cursor.AuditID] == nil {
			counts[f.cursor.AuditID] = &fillCount{}
		}
		if added, err := batch.Add(t.Context(), counted(f, counts[f.cursor.AuditID])); err != nil || added != want {
			t.Fatalf("add %s: added=%v, error=%v; want added=%v", position(f.cursor), added, err, want)
		}
	}

	batch := newBatch(t, archive, start)
	add(t, batch, first, true)
	add(t, batch, exact, false)
	if _, held := bucket.Inspect(partKey(exact.cursor, 0)); held {
		t.Fatal("a row that only overflowed a nonempty batch was fragmented")
	}
	one := mustPublish(t, batch)
	if err := batch.Reset(one.End); err != nil {
		t.Fatal(err)
	}
	add(t, batch, exact, true)
	two := mustPublish(t, batch)
	if err := batch.Reset(two.End); err != nil {
		t.Fatal(err)
	}
	add(t, batch, mid, true)
	add(t, batch, large, true)
	three := mustPublish(t, batch)

	for _, want := range []struct {
		start audit.Cursor
		body  string
	}{
		{start, inlineRecord(first.cursor, first.projected(t))},
		{first.cursor, inlineRecord(exact.cursor, exactRow)},
		{exact.cursor, inlineRecord(mid.cursor, mid.projected(t)) + manifestRecord(large.cursor, largeRow)},
	} {
		if stored, _ := bucket.Inspect(indexKey(want.start)); string(stored.Body) != want.body {
			t.Fatalf("index after %s holds %d bytes, want the %d-byte records", position(want.start), len(stored.Body), len(want.body))
		}
	}
	if three.Rows != 2 || three.Fragmented != 1 {
		t.Fatalf("the third index = %+v; want the inline row and the oversized row's manifest record", three)
	}
	for part := 0; part*fragmentBytes < len(largeRow); part++ {
		if stored, _ := bucket.Inspect(partKey(large.cursor, part)); !bytes.Equal(stored.Body, fragment(largeRow, part)) {
			t.Fatalf("fragment %d does not hold its bytes of the row", part)
		}
	}
	if witnesses, err := verifyAll(t, archive, indexKey(exact.cursor)); err != nil || len(witnesses) != 2 || witnesses[1].Form != auditexport.FormFragmented {
		t.Fatalf("verify the third index: %v, error=%v", witnesses, err)
	}
	for _, f := range []fixture{first, exact, mid} {
		if c := counts[f.cursor.AuditID]; c.opens != 1 || len(c.fills) != 1 || c.fills[0] != budget {
			t.Fatalf("row %s: %d opens and fills of %v bytes; want one open and one fill of the %d-byte budget", position(f.cursor), c.opens, c.fills, budget)
		}
	}
	c := counts[large.cursor.AuditID]
	if c.opens != 1 || len(c.fills) < 2 || c.fills[0] != budget {
		t.Fatalf("the oversized row: %d opens and fills of %v bytes; want one open, its first fill the %d-byte budget", c.opens, c.fills, budget)
	}
	for _, size := range c.fills[1:] {
		if size > auditexport.FillFragments*fragmentBytes {
			t.Fatalf("the oversized row's later fills were %v bytes; want each at most %d fragments", c.fills[1:], auditexport.FillFragments)
		}
	}
}

// endingWindow is one row's projection whose fills end where a test says: each call fills dst up
// to the first of ends past the row offset it starts at, the whole room once none is, or the
// row's end. It records each call's starting row offset and room.
type endingWindow struct {
	projection *audit.Projection
	ends       []int
	offset     int
	fills      []endingFill
}

type endingFill struct{ start, room int }

func (w *endingWindow) Window(ctx context.Context, dst []byte) (int, bool, error) {
	w.fills = append(w.fills, endingFill{w.offset, len(dst)})
	for len(w.ends) > 0 && w.ends[0] <= w.offset {
		w.ends = w.ends[1:]
	}
	if len(w.ends) > 0 {
		dst = dst[:min(len(dst), w.ends[0]-w.offset)]
	}
	n, done, err := fillFrom(ctx, w.projection, dst)
	w.offset += n
	return n, done, err
}

// TestAnOversizedRowsFragmentsDoNotDependOnWhereFillsEnd writes one oversized row of six
// fragments twice, each into a bucket of its own: once through a window whose fills end at chosen
// row offsets (one byte in, on a fragment boundary, just past one, on one, one byte past it, and
// inside a fragment two boundaries on), and once through a window that always fills the whole
// room. After the classification fills of the inline record budget, each later fill has the stage
// up to FillFragments fragments from the fragment it starts in: FillFragments fragments of room
// less the part of that fragment already staged. Both buckets hold every fragment, with its
// metadata, and the manifest byte for byte as the recipe cuts the row, nothing past its last
// fragment, and an index whose manifest record verifies.
func TestAnOversizedRowsFragmentsDoNotDependOnWhereFillsEnd(t *testing.T) {
	t.Parallel()
	start := audit.GenerationStart(testGeneration)
	budget := auditexport.MaxObjectSize - len(inlineRecord(xactRow(1, 1), nil))
	large, row := padded(t, xactRow(90, 1), 5*fragmentBytes+fragmentBytes/2+12_345)
	parts := (len(row) + fragmentBytes - 1) / fragmentBytes
	if parts != 6 {
		t.Fatalf("the fixture has %d fragments, want 6", parts)
	}
	for _, test := range []struct {
		name string
		ends []int
	}{
		{"fills that end at chosen offsets", []int{1, fragmentBytes, 2*fragmentBytes + 5, 3 * fragmentBytes, 3*fragmentBytes + 1, 5*fragmentBytes + fragmentBytes/2 - 9}},
		{"fills of the whole room", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			archive, bucket := newArchive(t)
			window := &endingWindow{ends: test.ends}
			open := func(version uint32) (auditexport.Window, error) {
				p, err := audit.NewProjection(version, large.identity(), large.source())
				if err != nil {
					return nil, err
				}
				window.projection = p
				return window, nil
			}
			batch := newBatch(t, archive, start)
			if added, err := batch.Add(t.Context(), auditexport.Row{Cursor: large.cursor, Open: open}); err != nil || !added {
				t.Fatalf("add the oversized row: added=%v, error=%v", added, err)
			}
			if summary := mustPublish(t, batch); summary.Rows != 1 || summary.Fragmented != 1 {
				t.Fatalf("summary = %+v; want the oversized row's manifest record alone", summary)
			}
			later := 0
			for _, fill := range window.fills {
				if fill.start < budget {
					if fill.room != budget-fill.start {
						t.Fatalf("the classification fill at row offset %d had %d bytes of room; want the rest of the %d-byte budget", fill.start, fill.room, budget)
					}
					continue
				}
				later++
				if want := auditexport.FillFragments*fragmentBytes - fill.start%fragmentBytes; fill.room != want {
					t.Fatalf("the later fill at row offset %d had %d bytes of room; want %d, the stage up to %d fragments from the fragment it starts in", fill.start, fill.room, want, auditexport.FillFragments)
				}
			}
			t.Logf("fills (row offset, room): %v", window.fills)
			if later == 0 || window.offset != len(row) {
				t.Fatalf("%d later fills read %d bytes of the %d-byte row", later, window.offset, len(row))
			}
			for part := range parts {
				if stored, held := bucket.Inspect(partKey(large.cursor, part)); !held || !bytes.Equal(stored.Body, fragment(row, part)) || !maps.Equal(stored.Metadata, partMetadata(large.cursor, part)) {
					t.Fatalf("fragment %d: held=%v, %d bytes, metadata %v; want its %d bytes of the row", part, held, len(stored.Body), stored.Metadata, len(fragment(row, part)))
				}
			}
			if _, held := bucket.Inspect(partKey(large.cursor, parts)); held {
				t.Fatal("the bucket holds a fragment past the row's last")
			}
			if stored, held := bucket.Inspect(manifestKey(large.cursor)); !held || string(stored.Body) != manifestBody(large.cursor, row) {
				t.Fatalf("the manifest: held=%v, %s; want %s", held, stored.Body, manifestBody(large.cursor, row))
			}
			if stored, _ := bucket.Inspect(indexKey(start)); string(stored.Body) != manifestRecord(large.cursor, row) {
				t.Fatalf("the index holds %q; want the row's manifest record", stored.Body)
			}
			if witnesses, err := verifyAll(t, archive, indexKey(start)); err != nil || len(witnesses) != 1 || witnesses[0].SHA256 != sha256.Sum256(row) {
				t.Fatalf("verify the index: %v, error=%v", witnesses, err)
			}
		})
	}
}

func replaceAt(s string, at int, with string) string { return s[:at] + with + s[at+1:] }
func insertAt(s string, at int, with string) string  { return s[:at] + with + s[at:] }
