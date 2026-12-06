package auditexport

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// The archive's physical forms. Every object stays within MaxObjectSize.
//
// A batch index, audit/v1/<generation>/<start position>.ndjson, holds at most MaxIndexRows
// logical rows and MaxObjectSize bytes of NDJSON, newlines and record envelopes included. Its
// key names its complete start cursor (audit.Cursor's fixed-width position), so within one
// generation the lexical key order is cursor order. Its custom metadata is exactly
// projection_version, source_generation, start_cursor, end_cursor, rows and sha256 (the SHA-256
// of the body, lowercase hex). Each line is one closed record form, a JSON object with
// fixed-width fields, for one source row strictly after the previous one:
//
//	{"form":"inline","cursor":"<position>","bytes":"<19 digits>","sha256":"<64 hex>","row":<projection>}
//	{"form":"manifest","cursor":"<position>","bytes":"<19 digits>","sha256":"<64 hex>"}
//
// bytes and sha256 are the length and SHA-256 of the row's complete projection. An inline record
// holds exactly those bytes. A row whose inline record would exceed MaxObjectSize, and only such
// a row, has a manifest record instead, which refers to the confirmed manifest
// audit/v1/rows/<generation>/<audit id>/<projection version>/manifest.json. That manifest is
// one bounded JSON object (MaxManifestBytes) with no list:
//
//	{"format":"audit-row-manifest","projection_version":1,"source_generation":"<uuid>","audit_id":<id>,
//	 "cursor":"<position>","prefix":"<row prefix>","fragment_bytes":4194304,"fragments":<n>,"bytes":<n>,"sha256":"<64 hex>"}
//
// written as one line with no whitespace. Fragment i is <row prefix>part-<i>: consecutive
// application/octet-stream bytes of the projection, audit.ProjectionFragmentBytes each but the
// last, cut wherever that falls, inside a UTF-8 sequence or a JSON escape included. The keys and
// the last fragment's length follow from those fields. Fragments and manifests carry custom
// metadata naming their row (source_generation, audit_id, projection_version, and part).
// Neither is a logical row; the one record in the index is.
const (
	// MaxIndexRows is the most logical source rows one batch index holds.
	MaxIndexRows = 10_000
	// MaxManifestBytes bounds a manifest, whatever its row's size or fragment count.
	MaxManifestBytes = 512

	indexContentType    = "application/x-ndjson"
	fragmentContentType = "application/octet-stream"
	manifestContentType = "application/json"
	keyRoot             = "audit/v1/"
)

type recordForm uint8

const (
	recordInline recordForm = iota + 1
	recordManifest
)

const (
	recordInlineHead   = `{"form":"inline",`
	recordManifestHead = `{"form":"manifest",`
	recordCursor       = `"cursor":"`
	recordBytes        = `","bytes":"`
	recordSHA          = `","sha256":"`
	recordRow          = `","row":`
	recordInlineEnd    = "}\n"
	recordManifestEnd  = "\"}\n"
	recordSizeDigits   = 19
	recordCommon       = len(recordCursor) + audit.CursorPositionBytes + len(recordBytes) + recordSizeDigits + len(recordSHA) + 2*32
	// inlineHeadBytes is an inline record's bytes before its row, and inlineOverhead all of its
	// bytes but its row's.
	inlineHeadBytes = len(recordInlineHead) + recordCommon + len(recordRow)
	inlineOverhead  = inlineHeadBytes + len(recordInlineEnd)
)

// fitsInline reports whether a row of size bytes has an inline record within MaxObjectSize.
func fitsInline(size int64) bool { return size <= int64(MaxObjectSize-inlineOverhead) }

// appendRecord appends a record's envelope: an inline record through `"row":`, or a whole
// manifest record.
func appendRecord(dst []byte, form recordForm, cursor audit.Cursor, size int64, sum *[32]byte) []byte {
	if form == recordInline {
		dst = append(dst, recordInlineHead...)
	} else {
		dst = append(dst, recordManifestHead...)
	}
	dst = append(dst, recordCursor...)
	dst = cursor.AppendPosition(dst)
	dst = append(dst, recordBytes...)
	dst = appendZeroPadded(dst, uint64(size), recordSizeDigits)
	dst = append(dst, recordSHA...)
	dst = hex.AppendEncode(dst, sum[:])
	if form == recordInline {
		return append(dst, recordRow...)
	}
	return append(dst, recordManifestEnd...)
}

func appendZeroPadded(dst []byte, value uint64, width int) []byte {
	var digits [20]byte
	for i := width - 1; i >= 0; i-- {
		digits[i] = '0' + byte(value%10)
		value /= 10
	}
	return append(dst, digits[:width]...)
}

// IndexKey is the key of the batch index that starts after start.
func IndexKey(start audit.Cursor) (string, error) {
	if err := start.Validate(); err != nil {
		return "", err
	}
	key := make([]byte, 0, len(keyRoot)+36+1+audit.CursorPositionBytes+len(".ndjson"))
	key = append(key, keyRoot...)
	key = append(key, start.Generation.String()...)
	key = append(key, '/')
	key = start.AppendPosition(key)
	return string(append(key, ".ndjson"...)), nil
}

// ParseIndexKey reads the start cursor a batch index key names, accepting only IndexKey's form.
func ParseIndexKey(key string) (audit.Cursor, error) {
	const size = len(keyRoot) + 36 + 1 + audit.CursorPositionBytes + len(".ndjson")
	if len(key) != size || key[:len(keyRoot)] != keyRoot || key[len(keyRoot)+36] != '/' || key[size-len(".ndjson"):] != ".ndjson" {
		return audit.Cursor{}, errors.New("audit archive: not a batch index key")
	}
	generation, err := audit.ParseSourceGeneration(key[len(keyRoot) : len(keyRoot)+36])
	if err != nil {
		return audit.Cursor{}, fmt.Errorf("audit archive: batch index key: %w", err)
	}
	start, err := audit.ParseCursor(generation, key[len(keyRoot)+37:size-len(".ndjson")])
	if err != nil {
		return audit.Cursor{}, fmt.Errorf("audit archive: batch index key: %w", err)
	}
	return start, nil
}

func appendRowPrefix(dst []byte, row audit.Cursor, version uint32) []byte {
	dst = append(dst, keyRoot...)
	dst = append(dst, "rows/"...)
	dst = append(dst, row.Generation.String()...)
	dst = append(dst, '/')
	dst = strconv.AppendInt(dst, row.AuditID, 10)
	dst = append(dst, '/')
	dst = strconv.AppendUint(dst, uint64(version), 10)
	return append(dst, '/')
}

func fragmentKey(row audit.Cursor, version uint32, part int64) string {
	var key [160]byte
	return string(strconv.AppendInt(append(appendRowPrefix(key[:0], row, version), "part-"...), part, 10))
}

func manifestKey(row audit.Cursor, version uint32) string {
	var key [160]byte
	return string(append(appendRowPrefix(key[:0], row, version), "manifest.json"...))
}

// fragmentCount is how many fragments a row of size bytes has under the v1 recipe.
func fragmentCount(size int64) int64 {
	return (size + audit.ProjectionFragmentBytes - 1) / audit.ProjectionFragmentBytes
}

func appendManifest(dst []byte, version uint32, row audit.Cursor, size int64, sum *[32]byte) []byte {
	dst = append(dst, `{"format":"audit-row-manifest","projection_version":`...)
	dst = strconv.AppendUint(dst, uint64(version), 10)
	dst = append(dst, `,"source_generation":"`...)
	dst = append(dst, row.Generation.String()...)
	dst = append(dst, `","audit_id":`...)
	dst = strconv.AppendInt(dst, row.AuditID, 10)
	dst = append(dst, `,"cursor":"`...)
	dst = row.AppendPosition(dst)
	dst = append(dst, `","prefix":"`...)
	dst = appendRowPrefix(dst, row, version)
	dst = append(dst, `","fragment_bytes":`...)
	dst = strconv.AppendInt(dst, audit.ProjectionFragmentBytes, 10)
	dst = append(dst, `,"fragments":`...)
	dst = strconv.AppendInt(dst, fragmentCount(size), 10)
	dst = append(dst, `,"bytes":`...)
	dst = strconv.AppendInt(dst, size, 10)
	dst = append(dst, `,"sha256":"`...)
	dst = hex.AppendEncode(dst, sum[:])
	return append(dst, `"}`...)
}

// manifestIdentity is the part of a stored manifest that names its row. A verifier decodes it
// only from a bounded manifest that differs from the expected one, to tell a foreign manifest
// from a corrupt one.
type manifestIdentity struct {
	ProjectionVersion uint32 `json:"projection_version"`
	SourceGeneration  string `json:"source_generation"`
	AuditID           int64  `json:"audit_id"`
	Cursor            string `json:"cursor"`
}

func (m manifestIdentity) matches(version uint32, row audit.Cursor) bool {
	return m.ProjectionVersion == version && m.SourceGeneration == row.Generation.String() &&
		m.AuditID == row.AuditID && m.Cursor == row.Position()
}

const (
	metaVersion    = "projection_version"
	metaGeneration = "source_generation"
	metaAuditID    = "audit_id"
	metaPart       = "part"
	metaStart      = "start_cursor"
	metaEnd        = "end_cursor"
	metaRows       = "rows"
	metaSHA        = "sha256"
)

func rowMetadata(row audit.Cursor, version uint32) map[string]string {
	return map[string]string{
		metaVersion:    strconv.FormatUint(uint64(version), 10),
		metaGeneration: row.Generation.String(),
		metaAuditID:    strconv.FormatInt(row.AuditID, 10),
	}
}

func partMetadata(row audit.Cursor, version uint32, part int64) map[string]string {
	metadata := rowMetadata(row, version)
	metadata[metaPart] = strconv.FormatInt(part, 10)
	return metadata
}

// checkRowMetadata compares an object's metadata with the metadata the writer gives it: another
// row's identity is foreign, anything else that differs corrupt (a part at another position
// among them).
func checkRowMetadata(key string, got, want map[string]string) error {
	if maps.Equal(got, want) {
		return nil
	}
	for _, field := range []string{metaVersion, metaGeneration, metaAuditID} {
		if value, held := got[field]; held && value != want[field] {
			return foreign(key, "identity")
		}
	}
	return corrupt(key, "metadata")
}

func indexMetadata(summary IndexSummary) map[string]string {
	return map[string]string{
		metaVersion:    strconv.FormatUint(uint64(summary.ProjectionVersion), 10),
		metaGeneration: summary.Start.Generation.String(),
		metaStart:      summary.Start.Position(),
		metaEnd:        summary.End.Position(),
		metaRows:       strconv.Itoa(summary.Rows),
		metaSHA:        hex.EncodeToString(summary.SHA256[:]),
	}
}

var (
	// ErrIncomplete: a missing index, row id, manifest or fragment.
	ErrIncomplete = errors.New("incomplete")
	// ErrCorrupt: a digest, length, size-bound, framing or JSON failure, or a positional object
	// that holds other content than the one its key must hold.
	ErrCorrupt = errors.New("corrupt")
	// ErrForeign: an identity that differs from the index's or manifest's claim.
	ErrForeign = errors.New("foreign")
	// ErrUnsupportedVersion: a recorded projection version this binary has no codec for. It
	// decides nothing about the content.
	ErrUnsupportedVersion = errors.New("unsupported projection version")
)

// ArchiveError is one failure to verify or confirm archive content. Kind is ErrIncomplete,
// ErrCorrupt or ErrForeign, which errors.Is matches, or nil when nothing was decided: a storage,
// credential or read failure, or an unsupported projection version. Those are the verify
// command's exits 3, 4, 5 and 1, chosen without reading error text. The text holds the object
// key and a fixed code, never object bytes or caller text.
type ArchiveError struct {
	Kind error
	Key  string
	Code string
	Err  error
}

func (e *ArchiveError) Error() string {
	kind := "unknown"
	if e.Kind != nil {
		kind = e.Kind.Error()
	}
	text := fmt.Sprintf("audit archive %s: %s in %q", kind, e.Code, e.Key)
	if e.Err != nil {
		text += ": " + e.Err.Error()
	}
	return text
}

func (e *ArchiveError) Is(target error) bool { return e.Kind != nil && target == e.Kind }
func (e *ArchiveError) Unwrap() error        { return e.Err }

func incomplete(key, code string, err error) error {
	return &ArchiveError{Kind: ErrIncomplete, Key: key, Code: code, Err: err}
}
func corrupt(key, code string) error { return &ArchiveError{Kind: ErrCorrupt, Key: key, Code: code} }
func foreign(key, code string) error { return &ArchiveError{Kind: ErrForeign, Key: key, Code: code} }
func unknown(key, code string, err error) error {
	return &ArchiveError{Key: key, Code: code, Err: err}
}

// openFailure classifies a failed Open: an absent object is incomplete, and any other failure
// (a credential, a network or a server error) decides nothing.
func openFailure(key string, err error) error {
	if gcsStatus(err) == http.StatusNotFound {
		return incomplete(key, "missing", err)
	}
	return unknown(key, "read", err)
}

// Form is how an index holds a verified row.
type Form string

const (
	FormInline     Form = "inline"
	FormFragmented Form = "fragmented"
)

// Witness is one verified row, every field but the version and form read from the row's own
// reconstructed bytes. A verifier makes one only after the row's complete byte stream matched
// its recorded length and SHA-256, validated as JSON to its end, and stated the identity the
// index and manifest claim. It holds no caller text.
type Witness struct {
	SourceGeneration  audit.SourceGeneration
	Legacy            bool
	XactID            uint64
	AuditID           int64
	At                time.Time
	ProjectionVersion uint32
	Bytes             int64
	SHA256            [32]byte
	Form              Form
}

// Cursor is the verified row's full export position.
func (w Witness) Cursor() audit.Cursor {
	return audit.ProjectionRoot{SourceGeneration: w.SourceGeneration, AuditID: w.AuditID, Legacy: w.Legacy, XactID: w.XactID}.Cursor()
}

// MarshalJSON writes the verify command's row line: source_generation, xact_id (a decimal
// string, or null for a legacy row), audit_id, at, projection_version, bytes, sha256 and form,
// in that order.
func (w Witness) MarshalJSON() ([]byte, error) {
	line := make([]byte, 0, 256)
	line = append(line, `{"source_generation":"`...)
	line = append(line, w.SourceGeneration.String()...)
	line = append(line, `","xact_id":`...)
	if w.Legacy {
		line = append(line, "null"...)
	} else {
		line = strconv.AppendQuote(line, strconv.FormatUint(w.XactID, 10))
	}
	line = append(line, `,"audit_id":`...)
	line = strconv.AppendInt(line, w.AuditID, 10)
	line = append(line, `,"at":"`...)
	line = w.At.UTC().AppendFormat(line, time.RFC3339Nano)
	line = append(line, `","projection_version":`...)
	line = strconv.AppendUint(line, uint64(w.ProjectionVersion), 10)
	line = append(line, `,"bytes":`...)
	line = strconv.AppendInt(line, w.Bytes, 10)
	line = append(line, `,"sha256":"`...)
	line = hex.AppendEncode(line, w.SHA256[:])
	line = append(line, `","form":`...)
	line = strconv.AppendQuote(line, string(w.Form))
	return append(line, '}'), nil
}

func witnessOf(root audit.ProjectionRoot, version uint32, size int64, sum [32]byte, form Form) Witness {
	return Witness{
		SourceGeneration: root.SourceGeneration, Legacy: root.Legacy, XactID: root.XactID,
		AuditID: root.AuditID, At: root.At.UTC(), ProjectionVersion: version,
		Bytes: size, SHA256: sum, Form: form,
	}
}

// IndexSummary is one confirmed batch index. End is the cursor a later compare-and-set may
// commit, and only once the index is confirmed: created by this writer, or read back and fully
// verified.
type IndexSummary struct {
	Key string
	// Generation is the stored object's Cloud Storage generation, which the compare-and-set
	// records beside Key.
	Generation        int64
	Start, End        audit.Cursor
	Rows, Fragmented  int
	ProjectionVersion uint32
	Bytes             int
	SHA256            [32]byte
	// Adopted reports a stored index this writer did not create whose content differs from its
	// candidate: another exporter's batch from the same start. The caller checks its rows'
	// local coverage under ProjectionVersion before it commits End.
	Adopted bool
}

// classifyManifest tells a foreign manifest from a corrupt one, given a bounded stored body
// that differs from the expected bytes.
func classifyManifest(key string, stored []byte, version uint32, row audit.Cursor) error {
	var identity manifestIdentity
	if err := json.Unmarshal(stored, &identity); err == nil && !identity.matches(version, row) {
		return foreign(key, "identity")
	}
	return corrupt(key, "manifest")
}
