package auditexport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// Window is one logical row's projection stream, read from its first byte: the store's
// AuditProjection, a row of its AuditProjectionRun, or an audit.Projection over a source that
// holds no database handle. Each call is one caller fill of at most len(dst) bytes; done reports
// the row's last byte, in the call that returns it. No source transaction is open while the
// archive writes an object. An AuditProjection opens its cursor, query and transaction inside the
// call and closes them, releasing its connection, before the call returns. A run's transaction
// may stay open after a call that returned its row's last byte, for the run's next row; a call
// that returns before its row's end closes it first, and the exporter closes its run before the
// batch is published.
type Window interface {
	Window(ctx context.Context, dst []byte) (n int, done bool, err error)
}

// Row is one logical source row offered to a batch. Open starts the row's projection from its
// first byte under the recorded version the batch passes; a batch calls it once for each attempt
// to fill the row and keeps no window between attempts. A row the batch keeps staged
// (Batch.Add) is not opened again.
type Row struct {
	Cursor audit.Cursor
	Open   func(version uint32) (Window, error)
}

// Archive writes and verifies the audit archive in one bucket through GCS's create and open,
// and nothing else: it never overwrites, lists or deletes. It is safe for concurrent use and
// writes one oversized row at a time in the process.
type Archive struct {
	gcs       *GCS
	oversized chan struct{}
}

// NewArchive returns the archive in gcs's bucket.
func NewArchive(gcs *GCS) *Archive {
	return &Archive{gcs: gcs, oversized: make(chan struct{}, 1)}
}

// inlineRowBytes is the most bytes a row can have and keep an inline record: the 8-MiB record
// budget, MaxObjectSize, less the record's envelope and newline. It is the stage's length, which
// a row's classification fills.
const inlineRowBytes = MaxObjectSize - inlineOverhead

// FillFragments is the most consecutive audit.ProjectionFragmentBytes fragments one later
// fragment fill of an oversized row stages in its one selection: the stage's capacity is
// FillFragments fragments, 16 MiB, at least inlineRowBytes. It is bounded so that the reader's
// 64-MiB RSS-delta proof holds with them staged.
const FillFragments = 4

// Batch builds one batch index in a reusable MaxObjectSize body, which also reads back a stored
// index after a collision, and fills each row it is offered once into a second reusable buffer,
// its stage, of inlineRowBytes: the row's whole projection when it has an inline record, else the
// prefix an oversized row's first fragments are cut from. The stage's capacity beyond that,
// FillFragments fragments in all, is touched only by an oversized row's later fills. A row whose
// complete record only exceeds the body's remaining space stays staged for the next batch. A
// Batch is not safe for concurrent use.
type Batch struct {
	archive    *Archive
	version    uint32
	start, end audit.Cursor
	body       []byte
	rows       int
	fragmented int
	published  bool
	sum        hash.Hash
	stage      []byte
	// carrying is a row whose complete projection, carriedLen bytes with SHA-256 carriedSum, the
	// stage holds since Add answered false for it: it only exceeded a nonempty batch's space.
	carrying   bool
	carried    audit.Cursor
	carriedLen int
	carriedSum [32]byte
}

// NewBatch returns an empty batch of projection version that starts after start. It refuses a
// version this binary has no codec for.
func (a *Archive) NewBatch(version uint32, start audit.Cursor) (*Batch, error) {
	if version != audit.ProjectionVersion1 {
		return nil, fmt.Errorf("audit archive batch: version %d: %w", version, ErrUnsupportedVersion)
	}
	b := &Batch{archive: a, version: version, body: make([]byte, 0, MaxObjectSize), stage: make([]byte, inlineRowBytes, FillFragments*audit.ProjectionFragmentBytes), sum: sha256.New()}
	if err := b.Reset(start); err != nil {
		return nil, err
	}
	return b, nil
}

// Reset empties the batch, keeping its buffers and a staged row, to start after start: the end
// cursor a compare-and-set committed, or the same start again after a failure.
func (b *Batch) Reset(start audit.Cursor) error {
	if err := start.Validate(); err != nil {
		return fmt.Errorf("audit archive batch: %w", err)
	}
	b.start, b.end = start, start
	b.body = b.body[:0]
	b.rows, b.fragmented = 0, 0
	b.published = false
	return nil
}

// Add appends row, which must follow the batch's last position in the same generation. It fills
// the row's redacted projection into the stage once, as far as inlineRowBytes, and keeps an
// inline record when the complete row fits there and its record fits the body. It reports false,
// leaving the batch as it was, when the batch already holds MaxIndexRows rows or no room for a
// record, and when the complete record only exceeds a nonempty batch's remaining space: then the
// stage keeps the row, and the next Add of the same position, in this batch once Reset, packs it
// without opening it again. A row that does not end within the stage is written as fragments, cut
// from that staged prefix and the fills after it, and a manifest, confirmed, read back and
// verified, beside whatever the batch holds; the batch then holds its manifest record. An error
// leaves the batch as it was; fragments a failed attempt confirmed are reused on retry.
func (b *Batch) Add(ctx context.Context, row Row) (bool, error) {
	if b.published {
		return false, errors.New("audit archive batch: already published; reset it first")
	}
	c := row.Cursor
	if err := c.Validate(); err != nil {
		return false, fmt.Errorf("audit archive row: %w", err)
	}
	if c.Generation != b.start.Generation || c.AuditID <= 0 || c.Compare(b.end) <= 0 {
		return false, fmt.Errorf("audit archive row %s: not after the batch's last position %s", c.Position(), b.end.Position())
	}
	// The body has no room for another record. An inline record's envelope is longer than a whole
	// manifest record, so once this passes an oversized row's manifest record fits.
	if b.rows == MaxIndexRows || len(b.body)+inlineOverhead >= MaxObjectSize {
		return false, nil
	}
	if b.carrying && b.carried == c {
		if !b.fits(b.carriedLen) {
			return false, nil
		}
		b.pack(c, b.stage[:b.carriedLen], &b.carriedSum)
		b.carrying = false
		return true, nil
	}
	// This row's fill takes the stage.
	b.carrying = false
	window, err := row.Open(b.version)
	if err != nil {
		return false, fmt.Errorf("audit archive row %s: %w", c.Position(), err)
	}
	b.sum.Reset()
	n, done := 0, false
	for !done && n < len(b.stage) {
		k, last, err := window.Window(ctx, b.stage[n:])
		if err != nil {
			return false, fmt.Errorf("audit archive row %s: %w", c.Position(), err)
		}
		if !validFill(k, len(b.stage)-n, last) {
			return false, fmt.Errorf("audit archive row %s: projection window made no valid progress", c.Position())
		}
		b.sum.Write(b.stage[n : n+k])
		n += k
		done = last
	}
	if !done {
		if err := b.fragment(ctx, c, window, n); err != nil {
			return false, err
		}
		return true, nil
	}
	root, err := audit.InspectProjectionJSON(b.version, bytes.NewReader(b.stage[:n]))
	if err != nil {
		key, _ := IndexKey(b.start)
		return false, &ArchiveError{Kind: ErrCorrupt, Key: key, Code: "json", Err: err}
	}
	if root.Cursor() != c {
		key, _ := IndexKey(b.start)
		return false, foreign(key, "identity")
	}
	var sum [32]byte
	b.sum.Sum(sum[:0])
	if !b.fits(n) {
		b.carrying, b.carried, b.carriedLen, b.carriedSum = true, c, n, sum
		return false, nil
	}
	b.pack(c, b.stage[:n], &sum)
	return true, nil
}

// fits reports whether the inline record of a row of size bytes fits the body's remaining space.
func (b *Batch) fits(size int) bool { return len(b.body)+inlineOverhead+size <= MaxObjectSize }

// validFill reports whether one projection fill into room bytes, which wrote n and answered last,
// made valid progress: n within the room, and more than zero unless the projection ended.
func validFill(n, room int, last bool) bool { return n >= 0 && n <= room && (n > 0 || last) }

// pack appends row's inline record, its projection row and SHA-256 sum, which fits.
func (b *Batch) pack(c audit.Cursor, row []byte, sum *[32]byte) {
	b.body = appendRecord(b.body, recordInline, c, int64(len(row)), sum)
	b.body = append(b.body, row...)
	b.body = append(b.body, recordInlineEnd...)
	b.rows++
	b.end = c
}

// fragment writes an oversized row whose first n bytes are staged and whose projection continues
// in window: fragments of audit.ProjectionFragmentBytes cut from the stage, then its manifest,
// and appends its manifest record. Each later fill is one Window call into the stage at its full
// capacity, after the part of a fragment the stage holds still, so it stages at most
// FillFragments fragments. Each fill returns before the fragments it completes are uploaded, in
// order; the rest of the stage, less than a fragment, then moves to its front.
func (b *Batch) fragment(ctx context.Context, c audit.Cursor, window Window, n int) error {
	a := b.archive
	select {
	case a.oversized <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-a.oversized }()
	const fragmentBytes = audit.ProjectionFragmentBytes
	buf := b.stage[:FillFragments*fragmentBytes]
	fill := n
	total := int64(fill)
	var part int64
	done := false
	for {
		cut := 0
		for ; fill-cut >= fragmentBytes; cut += fragmentBytes {
			if err := a.createExact(ctx, fragmentKey(c, b.version, part), fragmentContentType, partMetadata(c, b.version, part), buf[cut:cut+fragmentBytes]); err != nil {
				return err
			}
			part++
		}
		if cut > 0 {
			fill = copy(buf, buf[cut:fill])
		}
		if done {
			break
		}
		k, last, err := window.Window(ctx, buf[fill:])
		if err != nil {
			return fmt.Errorf("audit archive row %s: %w", c.Position(), err)
		}
		if !validFill(k, len(buf)-fill, last) {
			return fmt.Errorf("audit archive row %s: projection window made no valid progress", c.Position())
		}
		b.sum.Write(buf[fill : fill+k])
		fill += k
		total += int64(k)
		done = last
	}
	if fill > 0 {
		if err := a.createExact(ctx, fragmentKey(c, b.version, part), fragmentContentType, partMetadata(c, b.version, part), buf[:fill]); err != nil {
			return err
		}
	}
	var sum [32]byte
	b.sum.Sum(sum[:0])
	// Source EOF is reached and every fragment is confirmed: only now the manifest.
	key := manifestKey(c, b.version)
	var manifest [MaxManifestBytes]byte
	_, err := a.gcs.Create(ctx, key, manifestContentType, rowMetadata(c, b.version), appendManifest(manifest[:0], b.version, c, total, &sum))
	// Read the row back as every reader does before a record may refer to it. After a collision
	// or an uncertain answer, this is also the check of the stored manifest's actual bytes.
	record := indexRecord{form: recordManifest, cursor: c, size: total, sum: sum}
	if _, verr := a.verifyFragmented(ctx, b.version, record); verr != nil {
		var missing *ArchiveError
		if err != nil && !errors.Is(err, ErrCollision) && errors.As(verr, &missing) && missing.Kind == ErrIncomplete && missing.Key == key {
			return unknown(key, "create", err)
		}
		return verr
	}
	b.body = appendRecord(b.body, recordManifest, c, total, &sum)
	b.rows++
	b.fragmented++
	b.end = c
	return nil
}

// Publish creates the batch index under its start key. A created index is confirmed by the
// adapter's matching response. After a collision, or an answer that did not say whether the
// object was stored, it reads the stored index and verifies it completely, every referenced
// row included, and returns that index's summary: the winner's end cursor, never this
// candidate's. observe receives each verified row of an adopted index (IndexSummary.Adopted),
// for the caller's local-coverage check, and nothing otherwise; nil skips it. A stored index
// that fails verification, or no stored object after an uncertain answer, returns an error and
// confirms nothing. The batch must be Reset before it is used again.
func (b *Batch) Publish(ctx context.Context, observe func(Witness) error) (IndexSummary, error) {
	if b.published || b.rows == 0 {
		return IndexSummary{}, errors.New("audit archive batch: nothing to publish")
	}
	b.published = true
	key, err := IndexKey(b.start)
	if err != nil {
		return IndexSummary{}, err
	}
	candidate := IndexSummary{
		Key: key, Start: b.start, End: b.end, Rows: b.rows, Fragmented: b.fragmented,
		ProjectionVersion: b.version, Bytes: len(b.body), SHA256: sha256.Sum256(b.body),
	}
	// The writer publishes nothing the verifier's framing would refuse.
	fragmented, err := scanIndex(key, candidate, b.body, nil)
	if err != nil {
		return IndexSummary{}, fmt.Errorf("audit archive batch: candidate framing: %w", err)
	}
	if fragmented != b.fragmented {
		return IndexSummary{}, fmt.Errorf("audit archive batch: candidate framing holds %d manifest records, but the batch wrote %d", fragmented, b.fragmented)
	}
	created, err := b.archive.gcs.Create(ctx, key, indexContentType, indexMetadata(candidate), b.body)
	if err == nil {
		candidate.Generation = created.Generation
		return candidate, nil
	}
	collision := errors.Is(err, ErrCollision)
	stored, rerr := b.archive.readIndex(ctx, key, b.body[:0])
	if rerr != nil {
		if !collision && errors.Is(rerr, ErrIncomplete) {
			return IndexSummary{}, unknown(key, "create", err)
		}
		return IndexSummary{}, rerr
	}
	stored.summary.Adopted = stored.summary.SHA256 != candidate.SHA256
	if !stored.summary.Adopted {
		observe = nil
	}
	if err := b.archive.verifyRows(ctx, stored, AllRows(), observe); err != nil {
		return IndexSummary{}, err
	}
	return stored.summary, nil
}

// createExact creates one positional object, or confirms that the object stored under key holds
// exactly body, with the same content type and metadata, by reading its actual bytes: after a
// collision, and after an answer that did not say whether the create happened. Checksums or
// metadata alone confirm nothing. A different object is never replaced: it fails as corrupt.
func (a *Archive) createExact(ctx context.Context, key, contentType string, metadata map[string]string, body []byte) error {
	_, err := a.gcs.Create(ctx, key, contentType, metadata, body)
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrTooLarge) {
		return err
	}
	collision := errors.Is(err, ErrCollision)
	object, oerr := a.gcs.Open(ctx, key)
	if oerr != nil {
		if !collision && gcsStatus(oerr) == http.StatusNotFound {
			return unknown(key, "create", err)
		}
		return openFailure(key, oerr)
	}
	defer object.Body.Close()
	if object.ContentType != contentType || object.Size != int64(len(body)) || !maps.Equal(object.Metadata, metadata) {
		return corrupt(key, "conflict")
	}
	return sameBytes(key, object.Body, body)
}

// sameBytes streams r against want and requires its end exactly after want.
func sameBytes(key string, r io.Reader, want []byte) error {
	chunk := make([]byte, 32<<10)
	at := 0
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			if n > len(want)-at || !bytes.Equal(chunk[:n], want[at:at+n]) {
				return corrupt(key, "conflict")
			}
			at += n
		}
		switch {
		case err == io.EOF && at == len(want):
			return nil
		case err == io.EOF:
			return unknown(key, "short read", io.ErrUnexpectedEOF)
		case err != nil:
			return unknown(key, "read", err)
		}
	}
}
