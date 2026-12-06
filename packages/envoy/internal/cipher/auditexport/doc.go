// Package auditexport provides the broker's audit archive: its storage boundary, its object
// forms and the one content verifier the exporter and the verify command share.
//
// GCS creates bounded objects without overwriting an existing key and opens stored objects as
// streams. It does not list or delete objects. A successful Create confirms the uploaded
// object's size, checksums and metadata. ErrCollision means only that the key already exists,
// not that it holds the expected archive. A failed request may also have created an object
// whose response was lost. In either case the caller must open and verify the actual object
// before advancing archive progress. Metadata alone does not verify archive framing or local
// coverage.
//
// Archive writes and verifies the forms archive.go describes: batch indexes of at most
// MaxIndexRows logical rows and MaxObjectSize bytes, each record an inline redacted projection
// or a reference to a row manifest, and an oversized row's fragments and its bounded manifest. A
// Batch streams each row's projection (audit.Projection) through one reusable MaxObjectSize
// buffer: a row that only exceeds a nonempty batch's remaining space waits for the next batch,
// and a row whose inline record exceeds an empty one is cut into audit.ProjectionFragmentBytes
// fragments of the redacted bytes. Every create is create-only; after a collision or an
// uncertain answer the writer reads the stored object and compares its actual bytes, and reuses
// it only when they are the expected ones. The manifest is written after the row's last byte
// and every fragment are confirmed, and a record refers to it only once the whole row reads
// back verified. A crash before the manifest leaves only uncounted fragments, which a retry
// verifies and reuses.
//
// VerifyIndex reads actual bytes only: the index, then each selected inline row or manifest and
// every fragment in order. It checks framing, counts, the complete cursor range, sizes, the
// whole-row SHA-256, JSON to its end (audit.InspectProjectionJSON, under the recorded projection
// version) and the row's own identity, and reports a Witness only after all of them. Its
// failures are ArchiveErrors whose Kind says incomplete, corrupt or foreign, or nothing decided.
//
// Nothing here opens a database. The exporter closes every source query and transaction before
// it calls into this package, and commits a batch's end cursor only after Publish confirmed the
// index.
package auditexport
