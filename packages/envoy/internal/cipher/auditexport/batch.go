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

// Window is one logical row's projection stream, read from its first byte: audit.Projection.
// A window fills at most len(dst) bytes; done reports the row's last byte. Its source closes
// every database query and transaction before a window returns, so no source handle is open
// while the archive writes an object.
type Window interface {
	Window(ctx context.Context, dst []byte) (n int, done bool, err error)
}

// Row is one logical source row offered to a batch. Open starts the row's projection from its
// first byte under the recorded version the batch passes; a batch calls it once for each attempt
// to add the row and keeps no window between attempts.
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

// Batch builds one batch index in a reusable MaxObjectSize buffer, which also holds the inline
// part of an oversized row and its 4-MiB fragment, and reads back a stored index after a
// collision. A Batch is not safe for concurrent use.
type Batch struct {
	archive    *Archive
	version    uint32
	start, end audit.Cursor
	body       []byte
	rows       int
	fragmented int
	published  bool
	sum        hash.Hash
}

// NewBatch returns an empty batch of projection version that starts after start. It refuses a
// version this binary has no codec for.
func (a *Archive) NewBatch(version uint32, start audit.Cursor) (*Batch, error) {
	if version != audit.ProjectionVersion1 {
		return nil, fmt.Errorf("audit archive batch: version %d: %w", version, ErrUnsupportedVersion)
	}
	b := &Batch{archive: a, version: version, body: make([]byte, 0, MaxObjectSize), sum: sha256.New()}
	if err := b.Reset(start); err != nil {
		return nil, err
	}
	return b, nil
}

// Reset empties the batch, keeping its buffer, to start after start: the end cursor a
// compare-and-set committed, or the same start again after a failure.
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

// Rows is how many logical rows the batch holds.
func (b *Batch) Rows() int { return b.rows }

// Add appends row, which must follow the batch's last position in the same generation. It
// streams the row's redacted projection into the buffer and keeps an inline record when the
// complete record fits. It reports false, leaving the batch as it was, when the batch already
// holds MaxIndexRows rows or the record exceeds a nonempty batch's remaining space: the caller
// publishes this batch and adds the row to the next one, from a new projection. A row whose
// inline record cannot fit even an empty index is written as fragments and a manifest,
// confirmed, read back and verified, and the batch then holds its manifest record. An error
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
	committed := len(b.body)
	if b.rows == MaxIndexRows || committed+inlineOverhead >= MaxObjectSize {
		return false, nil
	}
	window, err := row.Open(b.version)
	if err != nil {
		return false, fmt.Errorf("audit archive row %s: %w", c.Position(), err)
	}
	head := committed + inlineHeadBytes
	limit := MaxObjectSize - len(recordInlineEnd)
	buf := b.body[:limit]
	b.sum.Reset()
	n := head
	for {
		k, done, err := window.Window(ctx, buf[n:limit])
		if err != nil {
			return false, fmt.Errorf("audit archive row %s: %w", c.Position(), err)
		}
		if k < 0 || k > limit-n || k == 0 && !done {
			return false, fmt.Errorf("audit archive row %s: projection window made no valid progress", c.Position())
		}
		b.sum.Write(buf[n : n+k])
		n += k
		if done {
			break
		}
		if n == limit {
			if b.rows > 0 {
				return false, nil
			}
			if err := b.fragment(ctx, c, window, head, n); err != nil {
				return false, err
			}
			return true, nil
		}
	}
	key, _ := IndexKey(b.start)
	root, err := audit.InspectProjectionJSON(b.version, bytes.NewReader(buf[head:n]))
	if err != nil {
		return false, &ArchiveError{Kind: ErrCorrupt, Key: key, Code: "json", Err: err}
	}
	if root.Cursor() != c {
		return false, foreign(key, "identity")
	}
	var sum [32]byte
	b.sum.Sum(sum[:0])
	if envelope := appendRecord(buf[committed:committed], recordInline, c, int64(n-head), &sum); len(envelope) != inlineHeadBytes {
		return false, errors.New("audit archive batch: inline record envelope has the wrong width")
	}
	b.body = append(buf[:n], recordInlineEnd...)
	b.rows++
	b.end = c
	return true, nil
}

// fragment writes an oversized row whose first n-head bytes are in the buffer after head and
// whose projection continues in window. The batch is empty, so its whole buffer is free.
func (b *Batch) fragment(ctx context.Context, c audit.Cursor, window Window, head, n int) error {
	a := b.archive
	select {
	case a.oversized <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-a.oversized }()
	const fragmentBytes = audit.ProjectionFragmentBytes
	buf := b.body[:cap(b.body)]
	fill := copy(buf, buf[head:n])
	total := int64(fill)
	var part int64
	done := false
	for {
		for fill >= fragmentBytes {
			if err := a.createExact(ctx, fragmentKey(c, b.version, part), fragmentContentType, partMetadata(c, b.version, part), buf[:fragmentBytes]); err != nil {
				return err
			}
			part++
			fill = copy(buf, buf[fragmentBytes:fill])
		}
		if done {
			break
		}
		k, last, err := window.Window(ctx, buf[fill:fragmentBytes])
		if err != nil {
			return fmt.Errorf("audit archive row %s: %w", c.Position(), err)
		}
		if k < 0 || k > fragmentBytes-fill || k == 0 && !last {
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
	_, err := a.gcs.Create(ctx, key, manifestContentType, rowMetadata(c, b.version), appendManifest(buf[:0], b.version, c, total, &sum))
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
	b.body = appendRecord(buf[:0], recordManifest, c, total, &sum)
	b.rows, b.fragmented, b.end = 1, 1, c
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
	if fragmented, err := scanIndex(key, candidate, b.body, nil); err != nil || fragmented != b.fragmented {
		return IndexSummary{}, fmt.Errorf("audit archive batch: candidate framing: %w", err)
	}
	_, err = b.archive.gcs.Create(ctx, key, indexContentType, indexMetadata(candidate), b.body)
	if err == nil {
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
