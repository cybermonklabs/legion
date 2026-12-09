package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp/syntax"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// shaped is redact_command_test.go's fixture builder for this internal test
// package, which cannot see package audit_test's helper. Each PEM fixture is
// written in pieces so no line holds a whole credential marker for a scanner.
func shaped(parts ...string) string { return strings.Join(parts, "") }

func projectionFixture(detail, facts json.RawMessage) map[ProjectionSegment]json.RawMessage {
	return map[ProjectionSegment]json.RawMessage{
		SegmentXactID: json.RawMessage(`"18446744073709551615"`),
		SegmentKind:   json.RawMessage(`"legacy.kind"`),
		SegmentActor:  json.RawMessage(`"broker:test"`),
		SegmentDetail: detail, SegmentFacts: facts,
	}
}

func fixtureIdentity() ProjectionIdentity {
	return ProjectionIdentity{AuditID: 9007199254740993, At: time.Date(2026, 1, 2, 3, 4, 5, 6000, time.FixedZone("fixture", 3600))}
}

func streamFixture(t *testing.T, source ProjectionSpanSource, window, first int) []byte {
	t.Helper()
	p, err := NewProjection(ProjectionVersion1, fixtureIdentity(), source)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	buf := make([]byte, max(window, first))
	for calls := 0; ; calls++ {
		budget := window
		if calls == 0 && first > 0 {
			budget = first
		}
		n, done, err := p.Window(context.Background(), buf[:budget])
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 && !done {
			t.Fatal("a window made no progress")
		}
		out.Write(buf[:n])
		if done {
			return out.Bytes()
		}
		if calls > 1000000 {
			t.Fatal("projection did not finish")
		}
	}
}

func memoryFixture(t *testing.T, fields map[ProjectionSegment]json.RawMessage, piece, batch int) *memorySpanSource {
	t.Helper()
	s, err := newMemorySpanSource(fields, piece, batch)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func projectedField(t *testing.T, raw []byte, key string) json.RawMessage {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc[key]
}

// canonicalFixture is independent of the production serializer. Only this bounded
// oracle builds a tree; UseNumber keeps the original numeric lexemes.
func canonicalFixture(t *testing.T, raw []byte) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			out.WriteByte('{')
			for i, key := range jsonbKeyOrder(v) {
				if i > 0 {
					out.WriteByte(',')
				}
				b, _ := json.Marshal(key)
				out.Write(b)
				out.WriteByte(':')
				walk(v[key])
			}
			out.WriteByte('}')
		case []any:
			out.WriteByte('[')
			for i, item := range v {
				if i > 0 {
					out.WriteByte(',')
				}
				walk(item)
			}
			out.WriteByte(']')
		default:
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			out.Write(b)
		}
	}
	walk(value)
	return out.Bytes()
}

func TestEveryProjectionScalarFormIsLossless(t *testing.T) {
	deep := strings.Repeat("[", 160) + `{"x":[]}` + strings.Repeat("]", 160)
	detail := json.RawMessage(`{"zz":{},"b":[null,true,false,9007199254740993,-0,1.2300,1e999999,-9E-999999,[],{},"\u0000\b\f\n\r\t\"\\<> &\u2028\u2029雪"],"a":` + deep + `,"é":0,"aa":1}`)
	for _, piece := range []int{1, 2, 3, 7, 256 << 10} {
		for _, batch := range []int{1, 3, 16} {
			s := memoryFixture(t, projectionFixture(detail, nil), piece, batch)
			got := streamFixture(t, s, 7, 0)
			if !bytes.Equal(projectedField(t, got, "detail"), canonicalFixture(t, detail)) {
				t.Fatalf("scalar inventory changed at piece=%d batch=%d", piece, batch)
			}
			if string(projectedField(t, got, "facts")) != "null" {
				t.Fatal("SQL NULL was not projected as JSON null")
			}
			span := make([]ProjectionSpan, 1)
			if n, err := s.ReadSpans(context.Background(), SpanPosition{Segment: SegmentFacts}, span); err != nil || n != 1 || span[0].Kind != SpanAbsent {
				t.Fatalf("absent descriptor: %v %v", n, err)
			}
			jsonNull := memoryFixture(t, projectionFixture(detail, json.RawMessage("null")), piece, batch)
			if n, err := jsonNull.ReadSpans(context.Background(), SpanPosition{Segment: SegmentFacts}, span); err != nil || n != 1 || span[0].Kind != SpanNull {
				t.Fatalf("JSON null lost its distinct descriptor: %v %v", n, err)
			}
		}
	}
	fixed := streamFixture(t, memoryFixture(t, projectionFixture(json.RawMessage(`{"z":-0,"aa":"<&雪"}`), nil), 2, 1), 3, 0)
	const want = `{"source_generation":"00000000-0000-0000-0000-000000000000","audit_id":9007199254740993,"at":"2026-01-02T02:04:05.000006Z","xact_id":"18446744073709551615","kind":"legacy.kind","enrollment_id":null,"request_id":null,"grant_id":null,"actor":"broker:test","detail":{"z":-0,"aa":"\u003c\u0026雪"},"facts":null}`
	if string(fixed) != want {
		t.Fatalf("v1 bytes changed:\n%s\nwant:\n%s", fixed, want)
	}
	if ProjectionFragmentBytes != 4<<20 {
		t.Fatal("v1 fragment recipe changed")
	}
	if _, err := NewProjection(ProjectionVersion1+1, fixtureIdentity(), memoryFixture(t, projectionFixture(detail, nil), 4, 2)); err == nil {
		t.Fatal("unknown recorded version accepted")
	}
}

func TestWindowRedactionMatchesTheExistingContractAtEveryCut(t *testing.T) {
	corpus := []string{
		"", "snow 雪🙂 end", "seven7b/eight8b8/longer-value", "abcdefghijklmn!", "1111111122222222",
		"雪🙂x!🙂🙂!雪🙂",
		"gh" + "p_" + strings.Repeat("A", 36) + "!", "github_" + "pat_" + strings.Repeat("x", 22) + "!",
		"AK" + "IA" + strings.Repeat("Z", 16) + "!", "ya" + "29.token!", "xo" + "xd-cookie%2F=!", "xo" + "xb-a!xoxb-b!",
		shaped("-----BEGIN ", "PRIVATE KEY-----\n", "fixture\n-----END ", "PRIVATE KEY-----tail"),
		shaped("before -----BEGIN ", "RSA PRIVATE KEY-----\n", "fixture with no END"),
		"-----BEGIN " + strings.Repeat("AB ", 30) + "NOT A KEY----- tail",
		"\x00\x01\b\f\n\r\t\"\\<>&\u2028\u2029雪🙂xoxb-token!",
		"ghp_short", "-----BEGIN PRIVATE KEY----", "abcdefghijghp_" + strings.Repeat("x", 36),
	}
	for ci, text := range corpus {
		raw, _ := json.Marshal(text)
		want, _ := json.Marshal(Redactor{}.Text(text).String())
		// Every native and output budget in this range, plus every first
		// output cut through the encoded scalar. No cut is a text EOF.
		for piece := 1; piece <= 5; piece++ {
			for window := 1; window <= 5; window++ {
				s := memoryFixture(t, projectionFixture(raw, nil), piece, 1+(piece+window)%3)
				// The fixed envelope occupies this many bytes before the detail.
				base := streamFixture(t, s, 4096, 0)
				start := bytes.Index(base, []byte(`,"detail":`)) + len(`,"detail":`)
				for cut := range len(want) + 1 {
					got := streamFixture(t, s, window, start+cut)
					if !bytes.Equal(projectedField(t, got, "detail"), want) {
						t.Fatalf("case=%d piece=%d window=%d cut=%d: streamed value differs from Text", ci, piece, window, cut)
					}
				}
			}
		}
		// Each possible first native cut as well, including a split rune.
		for piece := 1; piece <= len(text)+1; piece++ {
			got := streamFixture(t, memoryFixture(t, projectionFixture(raw, nil), piece, 2), 7, 0)
			if !bytes.Equal(projectedField(t, got, "detail"), want) {
				t.Fatalf("case=%d native cut=%d", ci, piece)
			}
		}
	}
	// End-of-text is safe when resuming from the preceding match end;
	// preceding-context assertions are not.
	if knownCredential.MatchString("") {
		t.Fatal("the streaming rule has an empty match")
	}
	re, err := syntax.Parse(knownCredential.String(), syntax.Perl)
	if err != nil {
		t.Fatal(err)
	}
	var check func(*syntax.Regexp)
	check = func(r *syntax.Regexp) {
		switch r.Op {
		case syntax.OpBeginLine, syntax.OpBeginText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
			t.Fatal("rule depends on preceding text")
		}
		for _, sub := range r.Sub {
			check(sub)
		}
	}
	check(re)
}

type corruptSpanSource struct {
	ProjectionSpanSource
	alter func(*ProjectionSpan)
}

func (s corruptSpanSource) ReadSpans(ctx context.Context, at SpanPosition, dst []ProjectionSpan) (int, error) {
	n, err := s.ProjectionSpanSource.ReadSpans(ctx, at, dst)
	for i := range dst[:n] {
		s.alter(&dst[i])
	}
	return n, err
}

func TestProjectionRefusesDiscontinuousSpans(t *testing.T) {
	for _, field := range []string{"segment", "sequence", "piece", "offset", "descriptor", "oversize", "gap", "repeat"} {
		t.Run(field, func(t *testing.T) {
			source := memoryFixture(t, projectionFixture(json.RawMessage(`"abc雪def"`), nil), 2, 2)
			bad := corruptSpanSource{source, func(s *ProjectionSpan) {
				if s.Segment != SegmentDetail {
					return
				}
				if s.Piece == -1 {
					if field == "descriptor" {
						s.Data = []byte("unsafe")
					}
					return
				}
				switch field {
				case "segment":
					s.Segment++
				case "sequence":
					s.Sequence++
				case "piece":
					s.Piece++
				case "offset":
					s.Offset++
				case "oversize":
					s.Data = make([]byte, MaxProjectionPayloadBytes+1)
				case "gap":
					s.Data = s.Data[:1]
				case "repeat":
					s.Piece = 0
					s.Offset = 0
				}
			}}
			p, err := NewProjection(ProjectionVersion1, fixtureIdentity(), bad)
			if err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 4096)
			for {
				n, done, err := p.Window(context.Background(), buf)
				if err != nil {
					if n != 0 || done {
						t.Fatal("failed window was published")
					}
					return
				}
				if done {
					t.Fatal("discontinuous spans accepted")
				}
				if n == 0 {
					t.Fatal("a window made no progress")
				}
			}
		})
	}
}

func TestProjectionUsesTheSharedFieldRules(t *testing.T) {
	token := "xoxb-fixture!"
	for _, kind := range []Kind{KindGrantUsed, KindRequestJudged, KindEnrollmentCreated, "legacy.kind"} {
		detail := json.RawMessage(fmt.Sprintf(`{"reason":%q,"runtime_id":%q,"unknown":{"deep":%q},"calls":[{"key":%q,"reason":%q}],"command":[%q]}`, token, token, token, token, token, token))
		fields := projectionFixture(detail, json.RawMessage(fmt.Sprintf(`{"person":%q,"reason":%q,"detail":%q,"new_field":%q}`, token, token, token, token)))
		fields[SegmentKind], _ = json.Marshal(kind)
		whole, err := ProjectDetail(kind, detail)
		if err != nil {
			t.Fatal(err)
		}
		got := streamFixture(t, memoryFixture(t, fields, 3, 1), 2, 0)
		if !bytes.Equal(projectedField(t, got, "detail"), canonicalFixture(t, whole)) {
			t.Fatalf("shared field rule differs for %s", kind)
		}
		var facts map[string]string
		if err := json.Unmarshal(projectedField(t, got, "facts"), &facts); err != nil {
			t.Fatal(err)
		}
		if facts["person"] != token || facts["reason"] != "[redacted]!" || facts["detail"] != "[redacted]!" || facts["new_field"] != "[redacted]!" {
			t.Fatalf("facts field sources changed: %v", facts)
		}
	}
	// Transport cuts never invoke Command's deliberate write-time suffix rule.
	fields := projectionFixture(json.RawMessage(`{"command":["ghp_short"]}`), nil)
	fields[SegmentKind] = json.RawMessage(`"grant.used"`)
	got := streamFixture(t, memoryFixture(t, fields, 1, 1), 1, 0)
	if !bytes.Contains(projectedField(t, got, "detail"), []byte("ghp_short")) {
		t.Fatal("a transport cut was treated as a clipped command")
	}
}

func TestProjectionV1FieldBytesStayFrozen(t *testing.T) {
	const token = `"xoxb-fixture!"`
	for _, fixture := range []struct {
		kind         Kind
		detail, want string
	}{
		{KindGrantUsed,
			`{"names":[` + token + `],"reason":` + token + `,"command":[` + token + `],"new":` + token + `}`,
			`{"new":"[redacted]!","names":["xoxb-fixture!"],"reason":"[redacted]!","command":["[redacted]!"]}`},
		{KindRequestJudged,
			`{"model":` + token + `,"calls":[{"key":` + token + `,"reason":` + token + `}],"reason":` + token + `,"new":` + token + `}`,
			`{"new":"[redacted]!","calls":[{"key":"xoxb-fixture!","reason":"[redacted]!"}],"model":"xoxb-fixture!","reason":"[redacted]!"}`},
		{KindEnrollmentCreated,
			`{"runtime_id":` + token + `,"note":` + token + `}`,
			`{"note":"[redacted]!","runtime_id":"xoxb-fixture!"}`},
		{KindRequestJudged,
			`{"calls":[{"key":` + token + `},false]}`,
			`{"calls":[{"key":"[redacted]!"},false]}`},
	} {
		fields := projectionFixture(json.RawMessage(fixture.detail), nil)
		fields[SegmentKind], _ = json.Marshal(fixture.kind)
		for window := 1; window <= 19; window++ {
			got := streamFixture(t, memoryFixture(t, fields, 3, 2), window, 0)
			if string(projectedField(t, got, "detail")) != fixture.want {
				t.Fatalf("v1 field bytes changed for %s, window=%d: %s", fixture.kind, window, projectedField(t, got, "detail"))
			}
		}
	}
	// Exercise the number lexical state at every short output budget as well.
	raw := json.RawMessage(`[-0,9007199254740993,1.2300e-99999,true,false,null,"雪🙂"]`)
	for window := 1; window <= 19; window++ {
		got := streamFixture(t, memoryFixture(t, projectionFixture(raw, nil), 1, 1), window, 0)
		if !bytes.Equal(projectedField(t, got, "detail"), raw) {
			t.Fatalf("v1 numeric bytes changed at window=%d", window)
		}
	}
}

// This source invalidates every previously borrowed payload, even on descriptor
// calls. A production native helper is allowed to reuse its receive buffer.
type borrowingSpanSource struct {
	ProjectionSpanSource
	scratch [MaxProjectionPayloadBytes]byte
	used    int
}

func (s *borrowingSpanSource) ReadSpans(ctx context.Context, at SpanPosition, dst []ProjectionSpan) (int, error) {
	clear(s.scratch[:s.used])
	n, err := s.ProjectionSpanSource.ReadSpans(ctx, at, dst[:1])
	if n == 1 {
		s.used = copy(s.scratch[:], dst[0].Data)
		dst[0].Data = s.scratch[:s.used]
	}
	return n, err
}

func TestProjectionCanReplayBorrowedNativeBuffers(t *testing.T) {
	text := strings.Repeat("prefix雪🙂", 1300) + "xoxb-first!" + strings.Repeat("middle", 1700) + "xoxb-second!" + strings.Repeat("tail", 2000)
	raw, _ := json.Marshal(text)
	want, _ := json.Marshal(Redactor{}.Text(text).String())
	for _, window := range []int{1, 7, 4093, 32768} {
		borrowed := &borrowingSpanSource{ProjectionSpanSource: memoryFixture(t, projectionFixture(raw, nil), 4091, 3)}
		got := streamFixture(t, borrowed, window, 0)
		if !bytes.Equal(projectedField(t, got, "detail"), want) {
			t.Fatalf("borrowed source buffer was reused at window=%d", window)
		}
	}
}

func TestProjectionV1CredentialBytesStayFrozen(t *testing.T) {
	fixtures := []struct {
		name, text, want string
	}{
		{"fine-grained GitHub", "github_" + "pat_" + strings.Repeat("x", 22) + "!", "[redacted]!"},
		{"short fine-grained GitHub", "github_" + "pat_" + strings.Repeat("x", 21) + "!", "github_" + "pat_" + strings.Repeat("x", 21) + "!"},
		{"AWS long-term", "AK" + "IA" + strings.Repeat("Z", 16) + "!", "[redacted]!"},
		{"AWS temporary", "AS" + "IA" + strings.Repeat("Z", 16) + "!", "[redacted]!"},
		{"short AWS", "AK" + "IA" + strings.Repeat("Z", 15) + "!", "AK" + "IA" + strings.Repeat("Z", 15) + "!"},
		{"Google OAuth", "ya" + "29.token._-!", "[redacted]!"},
		{"empty Google OAuth", "ya" + "29.", "ya" + "29."},
		{"Slack cookie alphabet", "xo" + "xd-cookie%2F/+=-!", "[redacted]!"},
		{"empty Slack cookie", "xo" + "xd-", "xo" + "xd-"},
		{"PEM through END", shaped("-----BEGIN ", "RSA PRIVATE KEY-----\n", "fixture\n-----END ", "RSA PRIVATE KEY-----tail"), "[redacted]tail"},
		{"PEM through scalar EOF", shaped("-----BEGIN ", "EC PRIVATE KEY-----\n", "fixture with no END"), "[redacted]"},
		{"failed PEM candidate", "-----BEGIN " + strings.Repeat("AB ", 30) + "NOT A KEY-----", "-----BEGIN " + strings.Repeat("AB ", 30) + "NOT A KEY-----"},
		{"adjacent PEM and token", shaped("-----BEGIN ", "PRIVATE KEY-----\n", "fixture\n-----END ", "PRIVATE KEY-----") + "xo" + "xb-next!", "[redacted]!"},
	}
	for _, prefix := range []string{"gh" + "p_", "gh" + "o_", "gh" + "u_", "gh" + "s_", "gh" + "r_"} {
		fixtures = append(fixtures, struct{ name, text, want string }{
			"classic GitHub " + prefix, prefix + strings.Repeat("A", 36) + "!", "[redacted]!",
		}, struct{ name, text, want string }{
			"short classic GitHub " + prefix, prefix + strings.Repeat("A", 35) + "!", prefix + strings.Repeat("A", 35) + "!",
		})
	}
	for _, prefix := range []string{"xo" + "xa-", "xo" + "xb-", "xo" + "xc-", "xo" + "xe-", "xo" + "xp-", "xo" + "xr-", "xo" + "xs-", "xo" + "xz-"} {
		fixtures = append(fixtures, struct{ name, text, want string }{
			"Slack token " + prefix, prefix + "a-Z0-!", "[redacted]!",
		})
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			raw, _ := json.Marshal(fixture.text)
			want, _ := json.Marshal(fixture.want)
			for piece := 1; piece <= 3; piece++ {
				for window := 1; window <= 5; window++ {
					got := streamFixture(t, memoryFixture(t, projectionFixture(raw, nil), piece, 2), window, 0)
					if !bytes.Equal(projectedField(t, got, "detail"), want) {
						t.Fatalf("v1 credential bytes changed at piece=%d window=%d", piece, window)
					}
				}
			}
		})
	}
}

func TestProjectionCommandsMatchProjectDetail(t *testing.T) {
	t.Parallel()
	cut := strings.Repeat("a", 246) + shaped("gh", "p_") + strings.Repeat("A", 6)
	many, first := make([]any, 35), make([]string, record.MaxCommandArguments)
	for i := range many {
		many[i] = fmt.Sprint(i)
		if i < len(first) {
			first[i] = fmt.Sprint(i)
		}
	}
	many[0], first[0] = nil, ""
	lateMixed := append(append([]any(nil), many...), false)
	for _, fixture := range []struct {
		name        string
		input, want any
	}{
		{"recorded-token-cut", []string{cut}, []string{strings.Repeat("a", 246) + "[redacted]"}},
		{"clip-through-token", []string{cut + strings.Repeat("A", 100)}, []string{strings.Repeat("a", 246) + "[redacted]"}},
		{"cut-threshold", []string{strings.Repeat("a", 242) + "AKIAZZZZZZ", strings.Repeat("a", 243) + "AKIAZZZZZZ"}, []string{strings.Repeat("a", 242) + "AKIAZZZZZZ", strings.Repeat("a", 243) + "[redacted]"}},
		{"utf8-clip", []string{strings.Repeat("a", 254) + "雪tail", strings.Repeat("a", 253) + "🙂tail"}, []string{strings.Repeat("a", 254), strings.Repeat("a", 253)}},
		{"expanded-utf8-clip", []string{"xoxb-a " + strings.Repeat("b", 244) + "雪"}, []string{"[redacted] " + strings.Repeat("b", 244)}},
		{"nul", []string{"a\x00b", strings.Repeat("\x00", 100)}, []string{"a\ufffdb", strings.Repeat("\ufffd", 85)}},
		{"escapes", []string{"\"\\\x01\n<&>\u2028\u2029雪🙂ghp_short"}, []string{"\"\\\x01\n<&>\u2028\u2029雪🙂ghp_short"}},
		{"argument-limit", many, first},
		{"empty", []string{}, []string{}},
		{"empty-argument", []string{""}, []string{""}},
		{"null-items", []any{nil, "arg", nil}, []string{"", "arg", ""}},
		{"null-command", nil, nil},
		{"legacy-string", cut + "!", cut + "!"},
		{"legacy-object", map[string]any{"args": []any{nil, cut}, "text": "xoxb-a!"}, map[string]any{"args": []any{nil, cut}, "text": "[redacted]!"}},
		{"legacy-mixed", []any{nil, cut, map[string]any{"key": "xoxb-a!"}, 7, false, []any{"xoxb-b!"}}, []any{nil, cut, map[string]any{"key": "[redacted]!"}, 7, false, []any{"[redacted]!"}}},
		{"legacy-mixed-nul", []any{"a\x00b", false}, []any{"a\x00b", false}},
		// Even an incompatible item beyond the argument limit selects projectLeaves
		// for the entire array: no argument is clipped or dropped and null stays null.
		{"late-mixed", lateMixed, lateMixed},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			command, err := json.Marshal(fixture.input)
			if err != nil {
				t.Fatal(err)
			}
			wantCommand, err := json.Marshal(fixture.want)
			if err != nil {
				t.Fatal(err)
			}
			detail := json.RawMessage(`{"command":` + string(command) + `}`)
			want := canonicalFixture(t, []byte(`{"command":`+string(wantCommand)+`}`))
			whole, err := ProjectDetail(KindGrantUsed, detail)
			if err != nil || !bytes.Equal(canonicalFixture(t, whole), want) {
				t.Fatalf("ProjectDetail differs from the semantic command expectation: %v", err)
			}
			// In particular, encoding/json accepts null elements into []string.
			// Check that boundary against Command instead of guessing span kinds.
			var args []string
			if json.Unmarshal(command, &args) == nil && args != nil {
				recorded, err := json.Marshal(Redactor{}.Command(args).Args())
				if err != nil || !bytes.Equal(recorded, wantCommand) {
					t.Fatalf("Command differs from the semantic expectation: %v", err)
				}
			}
			fields := projectionFixture(detail, json.RawMessage(`{"raw":`+string(detail)+`}`))
			fields[SegmentKind] = json.RawMessage(`"grant.used"`)
			check := func(got []byte) {
				t.Helper()
				if !bytes.Equal(projectedField(t, got, "detail"), want) ||
					!bytes.Equal(projectedField(t, projectedField(t, got, "facts"), "raw"), want) {
					t.Fatal("detail or facts.raw differs from ProjectDetail and the semantic expectation")
				}
			}
			for _, piece := range []int{1, 3, 7} {
				source := &borrowingSpanSource{ProjectionSpanSource: memoryFixture(t, fields, piece, 1)}
				for _, window := range []int{1, 7, 19} {
					check(streamFixture(t, source, window, 0))
				}
			}
			if fixture.name == "recorded-token-cut" || fixture.name == "expanded-utf8-clip" || fixture.name == "escapes" {
				source := &borrowingSpanSource{ProjectionSpanSource: memoryFixture(t, fields, 3, 1)}
				row := streamFixture(t, source, 4096, 0)
				start := bytes.Index(row, []byte(`,"detail":`)) + len(`,"detail":`)
				// Resume at every byte, including inside JSON escapes, runes and
				// the marker, in both detail and facts.raw.
				for cut := start; cut < len(row); cut++ {
					check(streamFixture(t, source, 4096, cut))
				}
			}
		})
	}
}

type commandFailureSource struct {
	ProjectionSpanSource
	segment ProjectionSegment
	ordinal int64
	visit   int
	failAt  int
	failure error
}

func (s *commandFailureSource) ReadSpans(ctx context.Context, at SpanPosition, dst []ProjectionSpan) (int, error) {
	if at.Segment == s.segment && at.Ordinal == s.ordinal {
		s.visit++
		if s.visit == s.failAt {
			return 0, s.failure
		}
	}
	return s.ProjectionSpanSource.ReadSpans(ctx, at, dst)
}

func TestProjectionCommandSourceErrorsFailTheWindow(t *testing.T) {
	t.Parallel()
	arg := strings.Repeat("a", 246) + shaped("gh", "p_") + strings.Repeat("A", 6)
	detail, _ := json.Marshal(map[string]any{"command": []any{arg, nil, "tail"}})
	fields := projectionFixture(detail, json.RawMessage(`{"raw":`+string(detail)+`}`))
	fields[SegmentKind] = json.RawMessage(`"grant.used"`)
	for _, segment := range []ProjectionSegment{SegmentDetail, SegmentFacts} {
		for _, mode := range []string{"prepass", "argument", "replay"} {
			for _, failure := range []error{errors.New("unsafe command source text"), io.EOF} {
				for _, window := range []int{1, 7} {
					memory := memoryFixture(t, fields, 3, 1)
					var ordinal int64
					for _, node := range memory.segments[segment] {
						if mode == "prepass" && node.span.Kind == SpanArrayClose {
							ordinal = node.ordinal
							break
						}
						if mode != "prepass" && node.span.Kind == SpanString && string(node.data) == arg {
							ordinal = node.ordinal + 1
							break
						}
					}
					if ordinal == 0 {
						t.Fatal("fixture has no command fault position")
					}
					failAt := 1
					if mode == "replay" {
						failAt = 2
					}
					source := &commandFailureSource{ProjectionSpanSource: &borrowingSpanSource{ProjectionSpanSource: memory}, segment: segment, ordinal: ordinal, failAt: failAt, failure: failure}
					p, err := NewProjection(ProjectionVersion1, fixtureIdentity(), source)
					if err != nil {
						t.Fatal(err)
					}
					for calls := 0; ; calls++ {
						buf := bytes.Repeat([]byte{0xcc}, window)
						n, done, err := p.Window(t.Context(), buf)
						if p.lookahead != (scalarLookahead{}) || p.matchReader.data != nil || p.matchReader.batch.source != nil || p.outputReader.data != nil || p.structure.source != nil {
							t.Fatal("a command Window retained caller-byte workspace")
						}
						if err != nil {
							var safe *ProjectionError
							if !errors.As(err, &safe) || safe.Code != "source" || n != 0 || done || !bytes.Equal(buf, make([]byte, len(buf))) {
								t.Fatalf("segment=%d mode=%s: failed Window published bytes or changed its error: %v", segment, mode, err)
							}
							n, done, again := p.Window(t.Context(), buf)
							if n != 0 || done || again != err || !bytes.Equal(buf, make([]byte, len(buf))) || source.visit != failAt {
								t.Fatal("a failed command projection resumed or retained tentative output")
							}
							break
						}
						if done || n == 0 || calls > 4096 {
							t.Fatal("a command source error became EOF or made no progress")
						}
					}
					check := streamFixture(t, &borrowingSpanSource{ProjectionSpanSource: memory}, 7, 0)
					whole, err := ProjectDetail(KindGrantUsed, detail)
					if err != nil || !bytes.Equal(projectedField(t, check, "detail"), canonicalFixture(t, whole)) {
						t.Fatal("a fresh projection after a source error changed the command")
					}
				}
			}
		}
	}
}
