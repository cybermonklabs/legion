// Package auditexport provides the broker's audit archive storage boundary.
// GCS creates bounded objects without overwriting an existing key and opens stored
// objects as streams. It does not list or delete objects.
//
// A successful Create confirms the uploaded object's size, checksums and metadata.
// ErrCollision means only that the key already exists, not that it holds the expected
// archive. A failed request may also have created an object whose response was lost.
// In either case, the caller must open and verify the actual object before advancing
// archive progress. Metadata alone does not verify archive framing or local coverage.
package auditexport
