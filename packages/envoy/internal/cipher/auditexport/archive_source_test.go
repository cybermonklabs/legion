package auditexport_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/gcstest"
	"google.golang.org/api/option"
)

// The generation every fixture row belongs to, and its canonical text, written out here rather
// than taken from the code under test.
var testGeneration = audit.SourceGeneration{0x0f, 0x1e, 0x2d, 0x3c, 0x4b, 0x5a, 0x69, 0x78, 0x87, 0x96, 0xa5, 0xb4, 0xc3, 0xd2, 0xe1, 0xf0}

const (
	testGenerationText = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	fragmentBytes      = 4 << 20
)

var testAt = time.Date(2026, 3, 4, 5, 6, 7, 8000, time.UTC)

func xactRow(xid uint64, id int64) audit.Cursor {
	return audit.Cursor{Generation: testGeneration, Phase: audit.CursorXact, XactID: xid, AuditID: id}
}

func legacyRow(id int64) audit.Cursor {
	return audit.Cursor{Generation: testGeneration, Phase: audit.CursorLegacy, AuditID: id}
}

// The column values of a fixture row. A Go string is a JSON string, nil JSON null and a bool a
// JSON boolean.
type (
	object []member
	member struct {
		key   string
		value any
	}
	array  []any
	number string
	// absent is SQL NULL.
	absent struct{}
	// bigText is pattern repeated, generated piece by piece rather than held.
	bigText struct {
		pattern string
		repeat  int64
	}
	// nested is depth arrays around inner.
	nested struct {
		depth int
		inner any
	}
)

// fixture is one immutable audit row the source serves as bounded structural spans, the way
// the store's native helper does: descriptors, then payload pieces of at most piece bytes.
type fixture struct {
	cursor        audit.Cursor
	at            time.Time
	kind          string
	detail, facts any
	// request and grant are the row's request_id and grant_id, SQL NULL when "".
	request, grant string
}

func small(c audit.Cursor) fixture {
	return fixture{cursor: c, at: testAt, kind: "grant.used", detail: object{{"names", array{"alpha", "beta"}}, {"reason", "routine release"}}, facts: absent{}}
}

func (f fixture) identity() audit.ProjectionIdentity {
	return audit.ProjectionIdentity{SourceGeneration: f.cursor.Generation, AuditID: f.cursor.AuditID, At: f.at}
}

func (f fixture) row() auditexport.Row {
	return auditexport.Row{Cursor: f.cursor, Open: func(version uint32) (auditexport.Window, error) {
		p, err := audit.NewProjection(version, f.identity(), f.source(), audit.Redactor{})
		if err != nil {
			return nil, err
		}
		return p, nil
	}}
}

// projected is the row's projection as the codec streams it on its own: the bytes the archive
// must hold, byte for byte.
func (f fixture) projected(t *testing.T) []byte {
	t.Helper()
	p, err := audit.NewProjection(audit.ProjectionVersion1, f.identity(), f.source(), audit.Redactor{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	buf := make([]byte, 1<<20)
	for {
		n, done, err := p.Window(context.Background(), buf)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(buf[:n])
		if done {
			return out.Bytes()
		}
	}
}

const spanBatch = 8

type spanNode struct {
	span    audit.ProjectionSpan
	data    []byte
	big     *bigText
	ordinal int64
}

type spanSource struct {
	segments [audit.SegmentFacts + 1][]spanNode
	piece    int
	scratch  []byte
}

func (f fixture) source() *spanSource {
	s := &spanSource{piece: audit.MaxProjectionPayloadBytes}
	var xact, request, grant any = absent{}, absent{}, absent{}
	if f.cursor.Phase == audit.CursorXact {
		xact = fmt.Sprint(f.cursor.XactID)
	}
	if f.request != "" {
		request = f.request
	}
	if f.grant != "" {
		grant = f.grant
	}
	for segment, value := range []any{xact, f.kind, absent{}, request, grant, "broker:test", f.detail, f.facts} {
		b := spanBuilder{source: s, segment: audit.ProjectionSegment(segment)}
		b.walk(value)
		b.add(audit.SpanEndSegment, nil, nil, false)
	}
	return s
}

type spanBuilder struct {
	source  *spanSource
	segment audit.ProjectionSegment
	ordinal int64
}

func (b *spanBuilder) add(kind audit.SpanKind, data []byte, big *bigText, boolean bool) {
	nodes := &b.source.segments[b.segment]
	span := audit.ProjectionSpan{Segment: b.segment, Sequence: int64(len(*nodes)), Piece: -1, Kind: kind, Boolean: boolean}
	if kind == audit.SpanKey || kind == audit.SpanString || kind == audit.SpanNumber {
		span.Length, span.PieceBytes = int64(len(data)), b.source.piece
		if big != nil {
			span.Length = int64(len(big.pattern)) * big.repeat
		}
	}
	*nodes = append(*nodes, spanNode{span: span, data: data, big: big, ordinal: b.ordinal})
	pieces := int64(0)
	if span.PieceBytes > 0 {
		pieces = (span.Length + int64(span.PieceBytes) - 1) / int64(span.PieceBytes)
	}
	b.ordinal += 1 + pieces
}

func (b *spanBuilder) walk(value any) {
	switch v := value.(type) {
	case absent:
		b.add(audit.SpanAbsent, nil, nil, false)
	case nil:
		b.add(audit.SpanNull, nil, nil, false)
	case bool:
		b.add(audit.SpanBoolean, nil, nil, v)
	case string:
		b.add(audit.SpanString, []byte(v), nil, false)
	case number:
		b.add(audit.SpanNumber, []byte(v), nil, false)
	case bigText:
		b.add(audit.SpanString, nil, &v, false)
	case object:
		members := append(object(nil), v...)
		// PostgreSQL JSONB's key order: length, then bytes.
		sort.Slice(members, func(i, j int) bool {
			if len(members[i].key) != len(members[j].key) {
				return len(members[i].key) < len(members[j].key)
			}
			return members[i].key < members[j].key
		})
		b.add(audit.SpanObjectOpen, nil, nil, false)
		for _, m := range members {
			b.add(audit.SpanKey, []byte(m.key), nil, false)
			b.walk(m.value)
		}
		b.add(audit.SpanObjectClose, nil, nil, false)
	case array:
		b.add(audit.SpanArrayOpen, nil, nil, false)
		for _, item := range v {
			b.walk(item)
		}
		b.add(audit.SpanArrayClose, nil, nil, false)
	case nested:
		for range v.depth {
			b.add(audit.SpanArrayOpen, nil, nil, false)
		}
		b.walk(v.inner)
		for range v.depth {
			b.add(audit.SpanArrayClose, nil, nil, false)
		}
	default:
		panic(fmt.Sprintf("fixture value %T", value))
	}
}

// ReadSpans returns bounded descriptors and pieces from at; pieces stay valid until the next
// call, as the store's reused receive buffer does.
func (s *spanSource) ReadSpans(ctx context.Context, at audit.SpanPosition, dst []audit.ProjectionSpan) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if int(at.Segment) >= len(s.segments) || at.Ordinal < 0 || len(dst) == 0 {
		return 0, errors.New("fixture source: invalid position")
	}
	nodes := s.segments[at.Segment]
	index := sort.Search(len(nodes), func(i int) bool { return nodes[i].ordinal > at.Ordinal }) - 1
	if index < 0 {
		return 0, io.EOF
	}
	s.scratch = s.scratch[:0]
	n := 0
	for n < min(len(dst), spanBatch) && index < len(nodes) {
		node := &nodes[index]
		delta := at.Ordinal - node.ordinal
		if delta == 0 {
			dst[n] = node.span
		} else {
			piece := delta - 1
			offset := piece * int64(s.piece)
			if offset >= node.span.Length {
				return n, io.EOF
			}
			end := min(offset+int64(s.piece), node.span.Length)
			start := len(s.scratch)
			if node.big != nil {
				for i := offset; i < end; i++ {
					s.scratch = append(s.scratch, node.big.pattern[i%int64(len(node.big.pattern))])
				}
			} else {
				s.scratch = append(s.scratch, node.data[offset:end]...)
			}
			dst[n] = audit.ProjectionSpan{Segment: at.Segment, Sequence: node.span.Sequence, Piece: piece, Offset: offset, Kind: node.span.Kind, Data: s.scratch[start:len(s.scratch):len(s.scratch)]}
		}
		n++
		at.Ordinal++
		if index+1 < len(nodes) && at.Ordinal == nodes[index+1].ordinal {
			index++
		} else if node.span.Kind == audit.SpanEndSegment {
			break
		}
	}
	return n, nil
}

// The archive's forms, written out from the schema rather than taken from the code under test.

func position(c audit.Cursor) string {
	return fmt.Sprintf("%c-%020d-%019d", c.Phase, c.XactID, c.AuditID)
}

func indexKey(start audit.Cursor) string {
	return "audit/v1/" + testGenerationText + "/" + position(start) + ".ndjson"
}

func rowPrefix(c audit.Cursor) string {
	return fmt.Sprintf("audit/v1/rows/%s/%d/1/", testGenerationText, c.AuditID)
}

func partKey(c audit.Cursor, part int) string { return fmt.Sprintf("%spart-%d", rowPrefix(c), part) }
func manifestKey(c audit.Cursor) string       { return rowPrefix(c) + "manifest.json" }

func inlineRecord(c audit.Cursor, row []byte) string {
	return fmt.Sprintf(`{"form":"inline","cursor":"%s","bytes":"%019d","sha256":"%x","row":%s}`+"\n", position(c), len(row), sha256.Sum256(row), row)
}

func manifestRecord(c audit.Cursor, row []byte) string {
	return fmt.Sprintf(`{"form":"manifest","cursor":"%s","bytes":"%019d","sha256":"%x"}`+"\n", position(c), len(row), sha256.Sum256(row))
}

func manifestBody(c audit.Cursor, row []byte) string {
	return fmt.Sprintf(`{"format":"audit-row-manifest","projection_version":1,"source_generation":"%s","audit_id":%d,"cursor":"%s","prefix":"%s","fragment_bytes":4194304,"fragments":%d,"bytes":%d,"sha256":"%x"}`,
		testGenerationText, c.AuditID, position(c), rowPrefix(c), (len(row)+fragmentBytes-1)/fragmentBytes, len(row), sha256.Sum256(row))
}

func indexMetadata(start, end audit.Cursor, rows int, body []byte) map[string]string {
	return map[string]string{
		"projection_version": "1", "source_generation": testGenerationText,
		"start_cursor": position(start), "end_cursor": position(end),
		"rows": fmt.Sprint(rows), "sha256": fmt.Sprintf("%x", sha256.Sum256(body)),
	}
}

func rowMetadata(c audit.Cursor) map[string]string {
	return map[string]string{"projection_version": "1", "source_generation": testGenerationText, "audit_id": fmt.Sprint(c.AuditID)}
}

func partMetadata(c audit.Cursor, part int) map[string]string {
	metadata := rowMetadata(c)
	metadata["part"] = fmt.Sprint(part)
	return metadata
}

// seedIndex stores body as another writer's index from start to end.
func seedIndex(bucket *gcstest.GCS, start, end audit.Cursor, rows int, body string) {
	bucket.SeedObject(indexKey(start), gcstest.Seed{ContentType: "application/x-ndjson", Body: []byte(body), Metadata: indexMetadata(start, end, rows, []byte(body))})
}

// fragment is fragment part of row: its fragmentBytes bytes from part*fragmentBytes, or what is
// left of row there.
func fragment(row []byte, part int) []byte {
	return row[part*fragmentBytes : min((part+1)*fragmentBytes, len(row))]
}

// fillFrom is one fill of dst from p as the store's source serves it: Window calls until dst is
// full or the row ends, stopped early by a call that writes nothing.
func fillFrom(ctx context.Context, p *audit.Projection, dst []byte) (int, bool, error) {
	n := 0
	for n < len(dst) {
		k, done, err := p.Window(ctx, dst[n:])
		if err != nil {
			return 0, false, err
		}
		n += k
		if done {
			return n, true, nil
		}
		if k == 0 {
			break
		}
	}
	return n, false, nil
}

// seedFragmented stores row as another writer's fragments and manifest for c.
func seedFragmented(bucket *gcstest.GCS, c audit.Cursor, row []byte) {
	for part := 0; part*fragmentBytes < len(row); part++ {
		bucket.SeedObject(partKey(c, part), gcstest.Seed{ContentType: "application/octet-stream", Body: fragment(row, part), Metadata: partMetadata(c, part)})
	}
	bucket.SeedObject(manifestKey(c), gcstest.Seed{ContentType: "application/json", Body: []byte(manifestBody(c, row)), Metadata: rowMetadata(c)})
}

func copyObjects(t *testing.T, from, to *gcstest.GCS, keys ...string) {
	t.Helper()
	for _, key := range keys {
		object, held := from.Inspect(key)
		if !held {
			t.Fatalf("no object %s to copy", key)
		}
		to.SeedObject(key, gcstest.Seed{ContentType: object.ContentType, Body: object.Body, Metadata: object.Metadata})
	}
}

func newArchive(t *testing.T) (*auditexport.Archive, *gcstest.GCS) {
	t.Helper()
	client, bucket := archiveBucket(t)
	return auditexport.NewArchive(client), bucket
}

// uploadHook arms one of the stand's one-shot controls on the at-th upload request, so a test
// can lose or fail a chosen create of a sequence. It changes no request or response.
type uploadHook struct {
	base  http.RoundTripper
	mu    sync.Mutex
	count int
	at    int
	arm   func()
}

func (h *uploadHook) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodPost && strings.HasPrefix(request.URL.Path, "/upload/") {
		h.mu.Lock()
		h.count++
		fire := h.count == h.at
		h.mu.Unlock()
		if fire {
			h.arm()
		}
	}
	return h.base.RoundTrip(request)
}

func hookedArchive(t *testing.T, bucket *gcstest.GCS, at int, arm func()) *auditexport.Archive {
	t.Helper()
	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)
	opts := append(bucket.ClientOptions(), option.WithHTTPClient(&http.Client{Transport: &uploadHook{base: base, at: at, arm: arm}}))
	client, err := auditexport.NewGCS(t.Context(), testBucket, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return auditexport.NewArchive(client)
}

func newBatch(t *testing.T, archive *auditexport.Archive, start audit.Cursor) *auditexport.Batch {
	t.Helper()
	batch, err := archive.NewBatch(audit.ProjectionVersion1, start)
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func mustAdd(t *testing.T, batch *auditexport.Batch, rows ...fixture) {
	t.Helper()
	for _, row := range rows {
		added, err := batch.Add(t.Context(), row.row())
		if err != nil || !added {
			t.Fatalf("add %s: added=%v, error=%v", position(row.cursor), added, err)
		}
	}
}

func mustPublish(t *testing.T, batch *auditexport.Batch) auditexport.IndexSummary {
	t.Helper()
	summary, err := batch.Publish(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return summary
}

// verifyAll verifies every row of the index at key and returns the witnesses it observed.
func verifyAll(t *testing.T, archive *auditexport.Archive, key string) ([]auditexport.Witness, error) {
	t.Helper()
	var witnesses []auditexport.Witness
	_, err := archive.VerifyIndex(t.Context(), key, auditexport.AllRows(), func(w auditexport.Witness) error {
		witnesses = append(witnesses, w)
		return nil
	})
	return witnesses, err
}

// requireKind requires err to be an ArchiveError of kind, nil meaning undecided.
func requireKind(t *testing.T, err error, kind error) {
	t.Helper()
	var archiveErr *auditexport.ArchiveError
	if !errors.As(err, &archiveErr) {
		t.Fatalf("error = %v; want an ArchiveError", err)
	}
	for _, other := range []error{auditexport.ErrIncomplete, auditexport.ErrCorrupt, auditexport.ErrForeign} {
		if errors.Is(err, other) != (other == kind) {
			t.Fatalf("error = %v; want kind %v", err, kind)
		}
	}
}

// oversized is a row whose inline record exceeds an empty index: its facts hold a kept string
// of escaped and multi-byte text, and its detail a credential shape the projection redacts. pad
// moves the string so the fragment cuts fall inside a JSON escape and inside a UTF-8 sequence:
// each 10-byte unit of output is a 6-byte escape and a 4-byte rune, and the cuts are 4 MiB apart.
func oversized(t *testing.T, c audit.Cursor) (fixture, []byte) {
	t.Helper()
	credential := strings.Join([]string{"xo", "xb-", "0000-NotASecret"}, "")
	for pad := range 10 {
		f := fixture{cursor: c, at: testAt, kind: "legacy.kind",
			detail: object{{"note", credential}, {"pad", strings.Repeat("p", pad)}},
			facts:  object{{"session", bigText{pattern: "<🙂", repeat: 1}}},
		}
		start := bytes.Index(f.projected(t), []byte(`\u003c`))
		escapeCut, runeCut := (fragmentBytes-start)%10, (2*fragmentBytes-start)%10
		if escapeCut >= 1 && escapeCut <= 5 && runeCut >= 7 {
			f.facts = object{{"session", bigText{pattern: "<🙂", repeat: 870_000}}}
			return f, f.projected(t)
		}
	}
	t.Fatal("no pad puts the fragment cuts inside an escape and a rune")
	return fixture{}, nil
}

// padded is a row of exactly size projected bytes, its facts an ASCII string.
func padded(t *testing.T, c audit.Cursor, size int) (fixture, []byte) {
	t.Helper()
	f := fixture{cursor: c, at: testAt, kind: "grant.used", detail: object{{"reason", "padded"}}, facts: object{{"session", bigText{pattern: "a", repeat: 0}}}}
	base := len(f.projected(t))
	f.facts = object{{"session", bigText{pattern: "a", repeat: int64(size - base)}}}
	row := f.projected(t)
	if len(row) != size {
		t.Fatalf("padded row is %d bytes, want %d", len(row), size)
	}
	return f, row
}
