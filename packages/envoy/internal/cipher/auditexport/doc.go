// Package auditexport provides the broker's audit archive: its storage boundary, its object
// forms, the one content verifier the exporter and the verify command share, and the reader of a
// copy of the archive that the evidence projector reads.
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
// Batch fills each row's projection (a Window: a row of the store's AuditProjectionRun, the
// store's AuditProjection, one source operation per call, or an audit.Projection over a source
// that holds no database handle) once into one reusable stage of the inline record budget, then
// packs it into its reusable MaxObjectSize index: a row that only exceeds a nonempty batch's
// remaining space stays staged for the next batch, and a row whose inline record exceeds the
// budget is cut into audit.ProjectionFragmentBytes fragments of the redacted bytes, its staged
// prefix first, never filled again to classify it. Every create is create-only; after a
// collision or an uncertain answer the writer reads the stored object and compares its actual
// bytes, and reuses it only when they are the expected ones. The manifest is written after the
// row's last byte and every fragment are confirmed, and a record refers to it only once the whole
// row reads back verified. A crash before the manifest leaves only uncounted fragments, which a
// retry verifies and reuses.
//
// VerifyIndex reads actual bytes only: the index, then each selected inline row or manifest and
// every fragment in order. It checks framing, counts, the complete cursor range, sizes, the
// whole-row SHA-256, JSON to its end (audit.InspectProjectionJSON, under the recorded projection
// version) and the row's own identity, and reports a Witness only after all of them. Its
// failures are ArchiveErrors whose Kind says incomplete, corrupt or foreign, or nothing decided.
//
// A Copy is a copy of the archive's objects, each object's bytes alone at its key under one
// directory, beside listing.txt, the flat listing of the bucket's audit/v1/ objects taken with it
// (ParseListing). Its ReadIndex runs the same verifier with bodyOnly set: it skips exactly the
// checks of the stored metadata and content types a copy does not hold, so a change of those alone
// is one it cannot see, and makes every check of the bytes. It opens only keys listing.txt names,
// at the keys it makes itself, runs each row's one JSON scan with the evidence capture on
// (audit.InspectProjectionEvidence), and returns an index's evidence only once the whole index
// verified.
//
// Neither Archive nor Batch opens a database. The Exporter reads and advances export progress
// through the store on the work pool, each discovery, range read, compare-and-set and lag sample a
// short transaction of its own that ends before any storage call. With a RunSource, a batch's
// rows come from runs, each one source operation for a bounded run of its candidates, ended at a
// row boundary, its connection released, before the batch is published and before a fill returns
// short of its row's end. A row above a run's bound, each recheck of a stored row, and without a
// RunSource every row, comes from its RowSource: one source operation for each Window call,
// ended before the call returns. It commits a batch's end cursor only after Publish confirmed the
// index and, for another writer's index, the local rows of its range.
package auditexport
