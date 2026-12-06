package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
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
			err := ValidateProjectionJSON(shortJSONReader{strings.NewReader(doc), size})
			if (err == nil) != want {
				t.Fatalf("oracle mismatch for fixture length=%d chunk=%d: %v", len(doc), size, err)
			}
			if err != nil {
				var safe *JSONStreamError
				if !errors.As(err, &safe) || safe.Offset < 0 || safe.Offset > int64(len(doc)) {
					t.Fatalf("unsafe scanner diagnostic: %v", err)
				}
			}
		}
	}
	for _, doc := range valid {
		for cut := range len(doc) {
			prefix := doc[:cut]
			trim := bytes.TrimSpace([]byte(prefix))
			want := json.Valid([]byte(prefix)) && utf8.ValidString(prefix) && len(trim) > 0 && trim[0] == '{'
			if err := ValidateProjectionJSON(shortJSONReader{strings.NewReader(prefix), 1}); (err == nil) != want {
				t.Fatalf("truncation oracle mismatch at %d/%d: %v", cut, len(doc), err)
			}
		}
	}
	for _, raw := range []string{`{"x":"\ud800"}`, `{"x":"\udc00"}`} {
		// encoding/json accepts unpaired escaped surrogates; v1 validation does too.
		if err := ValidateProjectionJSON(strings.NewReader(raw)); err != nil {
			t.Fatal(err)
		}
	}
	if err := ValidateProjectionJSON(&failedJSONReader{data: []byte(`{}`)}); err == nil {
		t.Fatal("a read error after a valid object was treated as complete EOF")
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
			p, err := NewProjection(ProjectionVersion1, fixtureIdentity(), source, Redactor{})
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
			}
			if bytes.Contains(published.Bytes(), []byte("PRIVATE KEY")) || bytes.Contains(published.Bytes(), []byte("fixture-credential")) {
				t.Fatal("credential bytes were published before the source failure")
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
		got := streamFixture(t, source, Redactor{}, config[2], 0)
		if !bytes.Equal(projectedField(t, got, "detail"), want) {
			t.Fatalf("large scalar changed: piece=%d batch=%d window=%d", config[0], config[1], config[2])
		}
		if err := ValidateProjectionJSON(shortJSONReader{bytes.NewReader(got), 31}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheStreamingVerifierHasNoInputDepthCap(t *testing.T) {
	const depth = 12000
	deep := `{"x":` + strings.Repeat("[", depth) + `{"snow":"雪🙂"}` + strings.Repeat("]", depth) + `}`
	if err := ValidateProjectionJSON(shortJSONReader{strings.NewReader(deep), 3}); err != nil {
		t.Fatalf("valid nesting beyond encoding/json's oracle range was refused: %v", err)
	}
	mismatched := `{"x":` + strings.Repeat("[", depth) + `0}` + strings.Repeat("]", depth) + `}`
	if err := ValidateProjectionJSON(shortJSONReader{strings.NewReader(mismatched), 3}); err == nil {
		t.Fatal("a mismatched closing delimiter at depth 12,000 was accepted")
	}
}
