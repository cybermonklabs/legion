package auditexport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"math"
	"strconv"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// Selection names the records of an index a verification reads: AllRows or one RowID.
type Selection struct {
	one bool
	id  int64
}

// AllRows selects every record of an index.
func AllRows() Selection { return Selection{} }

// RowID selects the record of one audit id; an index that holds none is incomplete.
func RowID(id int64) Selection { return Selection{one: true, id: id} }

// VerifyIndex is the one read-only content verifier the exporter's reconciliation and the
// archive verify command share. It reads the actual index bytes, checks the key, metadata,
// digest, record framing, row count and complete cursor range, then each selected row's
// complete content: an inline projection, or the manifest and every ordered fragment. Each row's
// bytes must match its recorded length and SHA-256, validate under the recorded projection
// version as JSON to their end, and state the identity the index and manifest claim. observe
// receives a row's Witness only after all of that, the whole index's framing included; its
// error ends the verification. The returned error is observe's own, an ArchiveError, or the error
// of a key that names no batch index.
//
// It holds the index (at most MaxObjectSize) and the scanner's fixed buffers, never a
// fragmented row: fragments stream through the hash and the JSON scanner.
func (a *Archive) VerifyIndex(ctx context.Context, key string, selection Selection, observe func(Witness) error) (IndexSummary, error) {
	stored, err := a.readIndex(ctx, key, nil)
	if err != nil {
		return IndexSummary{}, err
	}
	if err := a.verifyRows(ctx, stored, selection, observe); err != nil {
		return IndexSummary{}, err
	}
	return stored.summary, nil
}

// storedIndex is an index whose metadata, digest and framing are verified, and its body.
type storedIndex struct {
	summary IndexSummary
	body    []byte
}

// readIndex reads and checks one stored index into scratch's capacity, or a new buffer of the
// object's size when that is smaller.
func (a *Archive) readIndex(ctx context.Context, key string, scratch []byte) (*storedIndex, error) {
	start, err := ParseIndexKey(key)
	if err != nil {
		return nil, err
	}
	object, err := a.gcs.Open(ctx, key)
	if err != nil {
		return nil, openFailure(key, err)
	}
	defer object.Body.Close()
	if object.Size <= 0 || object.Size > MaxObjectSize {
		return nil, corrupt(key, "size")
	}
	if object.ContentType != indexContentType {
		return nil, corrupt(key, "content_type")
	}
	summary, err := parseIndexMetadata(key, start, object.Metadata)
	if err != nil {
		return nil, err
	}
	body := scratch[:0]
	if int64(cap(body)) < object.Size {
		body = make([]byte, 0, object.Size)
	}
	body = body[:object.Size]
	if err := readExactly(key, object.Body, body); err != nil {
		return nil, err
	}
	if sha256.Sum256(body) != summary.SHA256 {
		return nil, corrupt(key, "sha256")
	}
	summary.Bytes, summary.Generation = len(body), object.Generation
	if summary.Fragmented, err = scanIndex(key, summary, body, nil); err != nil {
		return nil, err
	}
	return &storedIndex{summary: summary, body: body}, nil
}

// readExactly fills body from r and requires r's end right after it.
func readExactly(key string, r io.Reader, body []byte) error {
	if _, err := io.ReadFull(r, body); err != nil {
		return unknown(key, "read", err)
	}
	return requireEnd(key, "size", r)
}

// requireEnd reads r on to its end and requires nothing more of it: a further byte is corrupt with
// code, and a failed read unknown.
func requireEnd(key, code string, r io.Reader) error {
	var extra [1]byte
	for {
		n, err := r.Read(extra[:])
		if n > 0 {
			return corrupt(key, code)
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return unknown(key, "read", err)
		}
	}
}

func parseIndexMetadata(key string, start audit.Cursor, metadata map[string]string) (IndexSummary, error) {
	summary := IndexSummary{Key: key}
	for _, field := range []string{metaVersion, metaGeneration, metaStart, metaEnd, metaRows, metaSHA} {
		if _, held := metadata[field]; !held {
			return summary, corrupt(key, "metadata")
		}
	}
	if len(metadata) != 6 {
		return summary, corrupt(key, "metadata")
	}
	version, ok := canonicalUint(metadata[metaVersion], 32)
	if !ok {
		return summary, corrupt(key, "metadata")
	}
	if version != uint64(audit.ProjectionVersion1) {
		return summary, &ArchiveError{Key: key, Code: "version", Err: ErrUnsupportedVersion}
	}
	summary.ProjectionVersion = uint32(version)
	generation, err := audit.ParseSourceGeneration(metadata[metaGeneration])
	if err != nil {
		return summary, corrupt(key, "metadata")
	}
	if generation != start.Generation {
		return summary, foreign(key, "generation")
	}
	if summary.Start, err = audit.ParseCursor(generation, metadata[metaStart]); err != nil {
		return summary, corrupt(key, "metadata")
	}
	if summary.Start != start {
		return summary, foreign(key, "start_cursor")
	}
	if summary.End, err = audit.ParseCursor(generation, metadata[metaEnd]); err != nil || summary.End.Compare(start) <= 0 {
		return summary, corrupt(key, "metadata")
	}
	rows, ok := canonicalUint(metadata[metaRows], 16)
	if !ok || rows < 1 || rows > MaxIndexRows {
		return summary, corrupt(key, "metadata")
	}
	summary.Rows = int(rows)
	if !lowerHex(metadata[metaSHA], summary.SHA256[:]) {
		return summary, corrupt(key, "metadata")
	}
	return summary, nil
}

func canonicalUint(text string, bits int) (uint64, bool) {
	value, err := strconv.ParseUint(text, 10, bits)
	return value, err == nil && strconv.FormatUint(value, 10) == text
}

// lowerHex decodes exactly len(dst) bytes of lowercase hex.
func lowerHex(text string, dst []byte) bool {
	if len(text) != 2*len(dst) {
		return false
	}
	for i := range len(text) {
		if c := text[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	_, err := hex.Decode(dst, []byte(text))
	return err == nil
}

// indexRecord is one record's envelope; an inline record's row is body[row:row+size].
type indexRecord struct {
	form   recordForm
	cursor audit.Cursor
	size   int64
	sum    [32]byte
	row    int
}

// scanIndex checks the framing of every record: closed forms, positions strictly after the
// start and each other, the form a row's size requires, the row count and the end cursor. It
// calls visit, when given, with each record in order, and returns the count of manifest
// records.
func scanIndex(key string, summary IndexSummary, body []byte, visit func(indexRecord) error) (int, error) {
	previous := summary.Start
	rows, fragmented := 0, 0
	for at := 0; at < len(body); {
		record, next, ok := parseRecord(body, at, summary.Start.Generation)
		if !ok {
			return 0, corrupt(key, "record")
		}
		if record.cursor.AuditID <= 0 || record.cursor.Compare(previous) <= 0 {
			return 0, corrupt(key, "order")
		}
		if rows == summary.Rows {
			return 0, corrupt(key, "rows")
		}
		if record.form == recordManifest {
			if fitsInline(record.size) {
				return 0, corrupt(key, "form")
			}
			fragmented++
		}
		rows++
		previous = record.cursor
		if visit != nil {
			if err := visit(record); err != nil {
				return 0, err
			}
		}
		at = next
	}
	if rows != summary.Rows {
		return 0, corrupt(key, "rows")
	}
	if previous != summary.End {
		return 0, corrupt(key, "end_cursor")
	}
	return fragmented, nil
}

// parseRecord reads the record at body[at:] and returns where the next one starts.
func parseRecord(body []byte, at int, generation audit.SourceGeneration) (indexRecord, int, bool) {
	var record indexRecord
	switch {
	case hasAt(body, at, recordInlineHead):
		record.form, at = recordInline, at+len(recordInlineHead)
	case hasAt(body, at, recordManifestHead):
		record.form, at = recordManifest, at+len(recordManifestHead)
	default:
		return record, 0, false
	}
	if !hasAt(body, at, recordCursor) || len(body)-at < recordCommon {
		return record, 0, false
	}
	at += len(recordCursor)
	cursor, err := audit.ParseCursor(generation, string(body[at:at+audit.CursorPositionBytes]))
	if err != nil {
		return record, 0, false
	}
	record.cursor = cursor
	at += audit.CursorPositionBytes
	if !hasAt(body, at, recordBytes) {
		return record, 0, false
	}
	at += len(recordBytes)
	var size uint64
	for _, d := range body[at : at+recordSizeDigits] {
		if d < '0' || d > '9' {
			return record, 0, false
		}
		size = size*10 + uint64(d-'0')
	}
	at += recordSizeDigits
	if size == 0 || size > math.MaxInt64 {
		return record, 0, false
	}
	record.size = int64(size)
	if !hasAt(body, at, recordSHA) || !lowerHex(string(body[at+len(recordSHA):at+len(recordSHA)+64]), record.sum[:]) {
		return record, 0, false
	}
	at += len(recordSHA) + 64
	if record.form == recordManifest {
		if !hasAt(body, at, recordManifestEnd) {
			return record, 0, false
		}
		return record, at + len(recordManifestEnd), true
	}
	if !hasAt(body, at, recordRow) {
		return record, 0, false
	}
	at += len(recordRow)
	if record.size > int64(len(body)-at) {
		return record, 0, false
	}
	record.row = at
	at += int(record.size)
	if !hasAt(body, at, recordInlineEnd) {
		return record, 0, false
	}
	return record, at + len(recordInlineEnd), true
}

func hasAt(body []byte, at int, want string) bool {
	return len(body)-at >= len(want) && string(body[at:at+len(want)]) == want
}

// verifyRows verifies the selected rows of a stored index in record order.
func (a *Archive) verifyRows(ctx context.Context, stored *storedIndex, selection Selection, observe func(Witness) error) error {
	summary := stored.summary
	found := false
	_, err := scanIndex(summary.Key, summary, stored.body, func(record indexRecord) error {
		if selection.one && record.cursor.AuditID != selection.id {
			return nil
		}
		found = true
		var witness Witness
		var err error
		if record.form == recordInline {
			witness, err = verifyInline(summary.Key, summary.ProjectionVersion, record, stored.body[record.row:record.row+int(record.size)])
		} else {
			witness, err = a.verifyFragmented(ctx, summary.ProjectionVersion, record)
		}
		if err != nil {
			return err
		}
		if observe != nil {
			return observe(witness)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if selection.one && !found {
		return incomplete(summary.Key, "row", nil)
	}
	return nil
}

func verifyInline(key string, version uint32, record indexRecord, row []byte) (Witness, error) {
	if sha256.Sum256(row) != record.sum {
		return Witness{}, corrupt(key, "row sha256")
	}
	root, err := audit.InspectProjectionJSON(version, bytes.NewReader(row))
	if err != nil {
		return Witness{}, &ArchiveError{Kind: ErrCorrupt, Key: key, Code: "row json", Err: err}
	}
	if root.Cursor() != record.cursor {
		return Witness{}, foreign(key, "row identity")
	}
	return witnessOf(root, version, record.size, record.sum, FormInline), nil
}

// verifyFragmented verifies a manifest record's row: the manifest, then every fragment in order
// streamed through the SHA-256 and the JSON scanner, then the row's own identity.
func (a *Archive) verifyFragmented(ctx context.Context, version uint32, record indexRecord) (Witness, error) {
	key := manifestKey(record.cursor, version)
	if err := a.checkManifest(ctx, key, version, record); err != nil {
		return Witness{}, err
	}
	parts := &partReader{ctx: ctx, archive: a, version: version, cursor: record.cursor, size: record.size, parts: fragmentCount(record.size), sum: sha256.New()}
	defer parts.close()
	root, err := audit.InspectProjectionJSON(version, parts)
	if parts.err != nil {
		return Witness{}, parts.err
	}
	if err != nil {
		return Witness{}, &ArchiveError{Kind: ErrCorrupt, Key: key, Code: "row json", Err: err}
	}
	var sum [32]byte
	parts.sum.Sum(sum[:0])
	if parts.part != parts.parts || parts.read != record.size || sum != record.sum {
		return Witness{}, corrupt(key, "row sha256")
	}
	if root.Cursor() != record.cursor {
		return Witness{}, foreign(key, "row identity")
	}
	return witnessOf(root, version, record.size, record.sum, FormFragmented), nil
}

// checkManifest requires the stored manifest to be exactly the one the record implies.
func (a *Archive) checkManifest(ctx context.Context, key string, version uint32, record indexRecord) error {
	object, err := a.gcs.Open(ctx, key)
	if err != nil {
		return openFailure(key, err)
	}
	defer object.Body.Close()
	if object.Size <= 0 || object.Size > MaxManifestBytes {
		return corrupt(key, "size")
	}
	var stored [MaxManifestBytes]byte
	if err := readExactly(key, object.Body, stored[:object.Size]); err != nil {
		return err
	}
	var want [MaxManifestBytes]byte
	expected := appendManifest(want[:0], version, record.cursor, record.size, &record.sum)
	if !bytes.Equal(stored[:object.Size], expected) {
		return classifyManifest(key, stored[:object.Size], version, record.cursor)
	}
	if err := checkRowMetadata(key, object.Metadata, rowMetadata(record.cursor, version)); err != nil {
		return err
	}
	if object.ContentType != manifestContentType {
		return corrupt(key, "content_type")
	}
	return nil
}

// partReader is one fragmented row's byte stream: its fragments in order, each opened only
// after the previous one ended at exactly its expected length. Its first failure is kept in err
// and every later read returns it, so the JSON scanner's source error keeps its class.
type partReader struct {
	ctx         context.Context
	archive     *Archive
	version     uint32
	cursor      audit.Cursor
	size, parts int64
	part        int64
	key         string
	body        io.ReadCloser
	left        int64
	ended       bool
	read        int64
	sum         hash.Hash
	err         error
}

func (r *partReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	for r.body == nil || r.left == 0 {
		if r.body != nil {
			if r.err = r.finish(); r.err != nil {
				return 0, r.err
			}
			continue
		}
		if r.part == r.parts {
			return 0, io.EOF
		}
		if r.err = r.open(); r.err != nil {
			return 0, r.err
		}
	}
	if int64(len(p)) > r.left {
		p = p[:r.left]
	}
	n, err := r.body.Read(p)
	r.sum.Write(p[:n])
	r.left -= int64(n)
	r.read += int64(n)
	switch {
	case err == nil:
	case err == io.EOF && r.left == 0:
		r.ended = true
	case err == io.EOF:
		r.err = unknown(r.key, "short read", io.ErrUnexpectedEOF)
	default:
		r.err = unknown(r.key, "read", err)
	}
	if r.err != nil {
		return 0, r.err
	}
	return n, nil
}

func (r *partReader) open() error {
	key := fragmentKey(r.cursor, r.version, r.part)
	want := int64(audit.ProjectionFragmentBytes)
	if r.part == r.parts-1 {
		want = r.size - r.part*audit.ProjectionFragmentBytes
	}
	object, err := r.archive.gcs.Open(r.ctx, key)
	if err != nil {
		return openFailure(key, err)
	}
	if err := checkRowMetadata(key, object.Metadata, partMetadata(r.cursor, r.version, r.part)); err != nil {
		_ = object.Body.Close()
		return err
	}
	if object.Size != want || object.ContentType != fragmentContentType {
		_ = object.Body.Close()
		return corrupt(key, "fragment size")
	}
	r.key, r.body, r.left, r.ended = key, object.Body, want, false
	return nil
}

// finish requires the open fragment's body to end after its expected length.
func (r *partReader) finish() error {
	if !r.ended {
		if err := requireEnd(r.key, "fragment size", r.body); err != nil {
			return err
		}
	}
	r.close()
	r.part++
	return nil
}

func (r *partReader) close() {
	if r.body != nil {
		_ = r.body.Close()
		r.body = nil
	}
}
