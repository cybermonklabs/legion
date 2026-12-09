package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type shortJSONReader struct {
	r    io.Reader
	size int
}

func (r shortJSONReader) Read(p []byte) (int, error) { return r.r.Read(p[:min(len(p), r.size)]) }

func TestTheStreamingVerifierRejectsMalformedOrTruncatedJSON(t *testing.T) {
	valid := []string{
		`{}`, ` {"a":null,"b":[true,false,0,-0,9007199254740993,1e999999,-1.2300E-999999],"c":{}} `,
		`{"":"","esc":"\"\\\/\b\f\n\r\t\u0000\u2028\ud83d\ude42","雪":"🙂"}`,
		strings.Repeat(`{"x":[`, 80) + `{}` + strings.Repeat(`]}`, 80),
	}
	invalid := []string{
		``, `[]`, `null`, `true`, `1`, `"object"`, `{} {}`, `{}x`, `{,}`, `{"x":}`, `{"x" 1}`, `{"x":01}`, `{"x":-}`, `{"x":1.}`, `{"x":1e}`, `{"x":+1}`, `{"x":NaN}`, `{"x":Infinity}`,
		`{"x":[1,]}`, `{"x":true,}`, `{"x":tru}`, `{"x":"\q"}`, `{"x":"\uZZZZ"}`, "{\"x\":\"raw\nnewline\"}", "{\"x\":\"\xff\"}", `{"x":[}}`,
	}
	for _, doc := range append(valid, invalid...) {
		trim := bytes.TrimSpace([]byte(doc))
		want := json.Valid([]byte(doc)) && utf8.ValidString(doc) && len(trim) > 0 && trim[0] == '{'
		for _, size := range []int{1, 2, 3, 7, 4096} {
			err := scanProjectionJSON(shortJSONReader{strings.NewReader(doc), size}, nil, nil)
			if (err == nil) != want {
				t.Fatalf("oracle mismatch for fixture length=%d chunk=%d: %v", len(doc), size, err)
			}
			if err != nil {
				var safe *JSONStreamError
				if !errors.As(err, &safe) || safe.Offset < 0 || safe.Offset > int64(len(doc)) {
					t.Fatalf("unsafe scanner diagnostic: %v", err)
				}
			}
			for _, open := range []bool{true, false} {
				sameScan(t, "the oracle fixture", err, scanWithCapture(shortJSONReader{strings.NewReader(doc), size}, open))
			}
		}
	}
	for _, doc := range valid {
		for cut := range len(doc) {
			prefix := doc[:cut]
			trim := bytes.TrimSpace([]byte(prefix))
			want := json.Valid([]byte(prefix)) && utf8.ValidString(prefix) && len(trim) > 0 && trim[0] == '{'
			err := scanProjectionJSON(shortJSONReader{strings.NewReader(prefix), 1}, nil, nil)
			if (err == nil) != want {
				t.Fatalf("truncation oracle mismatch at %d/%d: %v", cut, len(doc), err)
			}
			sameScan(t, "a cut oracle fixture", err, scanWithCapture(shortJSONReader{strings.NewReader(prefix), 1}, true))
		}
	}
	for _, raw := range []string{`{"x":"\ud800"}`, `{"x":"\udc00"}`} {
		// encoding/json accepts unpaired escaped surrogates; v1 validation does too.
		if err := scanProjectionJSON(strings.NewReader(raw), nil, nil); err != nil {
			t.Fatal(err)
		}
		sameScan(t, "an unpaired surrogate", nil, scanWithCapture(strings.NewReader(raw), true))
	}
	if err := scanProjectionJSON(&failedJSONReader{data: []byte(`{}`)}, nil, nil); err == nil {
		t.Fatal("a read error after a valid object was treated as complete EOF")
	}
	if err := scanWithCapture(&failedJSONReader{data: []byte(`{}`)}, true); err == nil {
		t.Fatal("with the capture on, a read error after a valid object was treated as complete EOF")
	}
}

type failedJSONReader struct{ data []byte }

func (r *failedJSONReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, errors.New("unsafe source text")
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

type failingSpanSource struct {
	ProjectionSpanSource
	cutoff  int64
	failure error
}

func (s failingSpanSource) ReadSpans(ctx context.Context, at SpanPosition, dst []ProjectionSpan) (int, error) {
	n, err := s.ProjectionSpanSource.ReadSpans(ctx, at, dst)
	for i, span := range dst[:n] {
		if span.Segment == SegmentDetail && span.Piece >= 0 && span.Offset >= s.cutoff {
			return i, s.failure
		}
	}
	return n, err
}

func TestASourceErrorIsNotTheEndOfAString(t *testing.T) {
	secret := shaped("-----BEGIN ", "PRIVATE KEY-----\n", "fixture-credential-with-no-END") + strings.Repeat("x", 100)
	raw, _ := json.Marshal(secret)
	for _, failure := range []error{errors.New(secret), io.EOF} {
		for _, window := range []int{1, 7, 4096} {
			source := failingSpanSource{memoryFixture(t, projectionFixture(raw, nil), 3, 2), 33, failure}
			p, err := NewProjection(ProjectionVersion1, fixtureIdentity(), source)
			if err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, window)
			var published bytes.Buffer
			for {
				n, done, err := p.Window(context.Background(), buf)
				if err != nil {
					if n != 0 || done || bytes.Contains(buf, []byte("PRIVATE KEY")) || strings.Contains(err.Error(), "fixture-credential") {
						t.Fatal("a failed search published text or an unsafe error")
					}
					break
				}
				published.Write(buf[:n])
				if done {
					t.Fatal("a source error became the end of a PEM string")
				}
				if n == 0 {
					t.Fatal("a window made no progress")
				}
			}
			if bytes.Contains(published.Bytes(), []byte("PRIVATE KEY")) || bytes.Contains(published.Bytes(), []byte("fixture-credential")) {
				t.Fatal("credential bytes were published before the source failure")
			}
			// What a window published before the failure, then the failure, read as a row with the
			// capture off and on: never a complete row, and the same error.
			_, err = inspectBoth(t, ProjectionVersion1, func() io.Reader {
				if failure == io.EOF {
					return bytes.NewReader(published.Bytes())
				}
				return &failedJSONReader{data: bytes.Clone(published.Bytes())}
			})
			if err == nil || strings.Contains(err.Error(), "fixture-credential") {
				t.Fatalf("a row whose source failed was read whole: %v", err)
			}
		}
	}
}

func TestLargeScalarsDoNotChangeAtWindowBoundaries(t *testing.T) {
	key := strings.Repeat("key雪🙂", (1<<20)/10)
	failedHeader := "-----BEGIN " + strings.Repeat("A ", 12000) + "not a private key"
	text := strings.Repeat("plain雪🙂\x00\n<&", 90000) + failedHeader + "!xoxb-fixture!" + strings.Repeat("tail", 20000)
	raw, _ := json.Marshal(map[string]string{key: text, "small": "kept"})
	whole, err := ProjectDetail("legacy.kind", raw)
	if err != nil {
		t.Fatal(err)
	}
	want := canonicalFixture(t, whole)
	for _, config := range [][3]int{{1 << 10, 1, 4093}, {65521, 3, 65519}, {256 << 10, 16, 4 << 20}} {
		source := memoryFixture(t, projectionFixture(raw, nil), config[0], config[1])
		got := streamFixture(t, source, config[2], 0)
		if !bytes.Equal(projectedField(t, got, "detail"), want) {
			t.Fatalf("large scalar changed: piece=%d batch=%d window=%d", config[0], config[1], config[2])
		}
		if err := scanProjectionJSON(shortJSONReader{bytes.NewReader(got), 31}, nil, nil); err != nil {
			t.Fatal(err)
		}
		sameScan(t, "a large scalar", nil, scanWithCapture(shortJSONReader{bytes.NewReader(got), 31}, true))
		if _, err := inspectBoth(t, ProjectionVersion1, func() io.Reader { return shortJSONReader{bytes.NewReader(got), 31} }); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheStreamingVerifierHasNoInputDepthCap(t *testing.T) {
	const depth = 12000
	deep := `{"x":` + strings.Repeat("[", depth) + `{"snow":"雪🙂"}` + strings.Repeat("]", depth) + `}`
	if err := scanProjectionJSON(shortJSONReader{strings.NewReader(deep), 3}, nil, nil); err != nil {
		t.Fatalf("valid nesting beyond encoding/json's oracle range was refused: %v", err)
	}
	mismatched := `{"x":` + strings.Repeat("[", depth) + `0}` + strings.Repeat("]", depth) + `}`
	if err := scanProjectionJSON(shortJSONReader{strings.NewReader(mismatched), 3}, nil, nil); err == nil {
		t.Fatal("a mismatched closing delimiter at depth 12,000 was accepted")
	}
	for _, open := range []bool{true, false} {
		sameScan(t, "deep nesting", nil, scanWithCapture(shortJSONReader{strings.NewReader(deep), 3}, open))
		sameScan(t, "a mismatched delimiter", scanProjectionJSON(strings.NewReader(mismatched), nil, nil), scanWithCapture(shortJSONReader{strings.NewReader(mismatched), 3}, open))
	}
	judgeDeep := `{"judge_evidence":{"names":` + strings.Repeat("[", depth) + strings.Repeat("]", depth) + `},"x":` + strings.Repeat("[", depth) + strings.Repeat("]", depth) + `}`
	sameScan(t, "deep nesting in a member the capture reads", nil, scanWithCapture(shortJSONReader{strings.NewReader(judgeDeep), 3}, true))
}

// TestTheRootInspectorReadsTheFrozenIdentityOnce inspects the codec's own v1 output, then
// variants that differ only in their root fields. encoding/json accepts several of them; the
// inspector holds v1's exact root and identity forms.
func TestTheRootInspectorReadsTheFrozenIdentityOnce(t *testing.T) {
	deep := strings.Repeat("[", 200) + `{"x":"\u003c"}` + strings.Repeat("]", 200)
	detail := json.RawMessage(`{"z":-0,"aa":"<&雪","deep":` + deep + `}`)
	var row []byte
	for _, xact := range []json.RawMessage{json.RawMessage(`"18446744073709551615"`), nil} {
		fields := projectionFixture(detail, json.RawMessage(`{"session":"kept"}`))
		fields[SegmentXactID] = xact
		got := streamFixture(t, memoryFixture(t, fields, 3, 2), 4096, 0)
		root, err := inspectBoth(t, ProjectionVersion1, func() io.Reader { return shortJSONReader{bytes.NewReader(got), 7} })
		identity := fixtureIdentity()
		want := Cursor{Generation: identity.SourceGeneration, Phase: CursorXact, XactID: 18446744073709551615, AuditID: identity.AuditID}
		if xact == nil {
			want.Phase, want.XactID = CursorLegacy, 0
		}
		if err != nil || root.Cursor() != want || root.Legacy != (xact == nil) || !root.At.Equal(identity.At) || root.At.Location() != time.UTC {
			t.Fatalf("root = %+v, error=%v", root, err)
		}
		for cut := range len(got) {
			if _, err := inspectBoth(t, ProjectionVersion1, func() io.Reader { return bytes.NewReader(got[:cut]) }); err == nil || json.Valid(got[:cut]) {
				t.Fatalf("a %d-byte prefix of a %d-byte row passed", cut, len(got))
			}
		}
		row = got
	}
	if _, err := inspectBoth(t, ProjectionVersion1+1, func() io.Reader { return bytes.NewReader(row) }); err == nil {
		t.Fatal("an unknown version was inspected")
	}
	if _, err := inspectBoth(t, ProjectionVersion1, func() io.Reader { return &failedJSONReader{data: row} }); err == nil {
		t.Fatal("a source error after a complete row was its end")
	}
	legacy := string(row)
	// Each variant again of the same row of an evidence kind, whose capture reads its header and its
	// detail: the capture changes no answer of the inspector.
	for _, kind := range []string{"legacy.kind", string(KindRequestGranted)} {
		text := strings.Replace(legacy, `"kind":"legacy.kind"`, `"kind":"`+kind+`"`, 1)
		const id = `"audit_id":9007199254740993`
		variants := map[string]string{
			"repeated identity field":    strings.Replace(text, id+",", id+","+id+",", 1),
			"identity field after facts": text[:len(text)-1] + "," + id + "}",
			"reordered fields":           strings.Replace(text, `"enrollment_id":null,"request_id":null`, `"request_id":null,"enrollment_id":null`, 1),
			"missing field":              strings.Replace(text, `,"grant_id":null`, "", 1),
			"extra field":                text[:len(text)-1] + `,"extra":1}`,
			"escaped key":                strings.Replace(text, `"audit_id"`, `"audit\u005fid"`, 1),
			"leading whitespace":         " " + text,
			"trailing whitespace":        text + "\n",
			"inner whitespace":           strings.Replace(text, `,"kind"`, `, "kind"`, 1),
			"audit_id out of range":      strings.Replace(text, id, `"audit_id":`+strings.Repeat("1", 40), 1),
			"audit_id beyond the token":  strings.Replace(text, id, `"audit_id":`+strings.Repeat("1", 100), 1),
			"audit_id not canonical":     strings.Replace(text, id, id+".0", 1),
			"audit_id as a string":       strings.Replace(text, id, `"audit_id":"9007199254740993"`, 1),
			"at not in UTC":              strings.Replace(text, `05.000006Z"`, `05.000006+00:00"`, 1),
			"at with a trailing zero":    strings.Replace(text, `05.000006Z"`, `05.0000060Z"`, 1),
			"uppercase generation":       strings.Replace(text, `"00000000-0000-0000-0000-000000000000"`, `"00000000-0000-0000-0000-00000000000A"`, 1),
			"xact_id as a number":        strings.Replace(text, `"xact_id":null`, `"xact_id":7`, 1),
			"xact_id out of range":       strings.Replace(text, `"xact_id":null`, `"xact_id":"18446744073709551616"`, 1),
			"xact_id not canonical":      strings.Replace(text, `"xact_id":null`, `"xact_id":"07"`, 1),
			"kind null":                  strings.Replace(text, `"kind":"`+kind+`"`, `"kind":null`, 1),
			"actor a number":             strings.Replace(text, `"actor":"broker:test"`, `"actor":1`, 1),
		}
		for name, variant := range variants {
			if variant == text {
				t.Fatalf("%s: the variant changed nothing", name)
			}
			_, err := inspectBoth(t, ProjectionVersion1, func() io.Reader { return shortJSONReader{strings.NewReader(variant), 5} })
			var safe *JSONStreamError
			if !errors.As(err, &safe) || safe.Offset < 0 || safe.Offset > int64(len(variant)) {
				t.Fatalf("%s: %v", name, err)
			}
		}
		valid := strings.Replace(text, `"xact_id":null`, `"xact_id":"7"`, 1)
		if root, err := inspectBoth(t, ProjectionVersion1, func() io.Reader { return strings.NewReader(valid) }); err != nil || root.Legacy || root.XactID != 7 {
			t.Fatalf("a canonical xact_id: %+v, %v", root, err)
		}
	}
}
