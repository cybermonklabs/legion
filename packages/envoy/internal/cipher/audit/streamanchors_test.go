package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// streamingAnchorSource serves one scalar, poisoning every previous borrow on
// every call. Faults and corruptions are applied to real piece reads, not results
// supplied by the matcher. The original reader and optimized search get distinct
// sources, scratch buffers and visitation histories.
type streamingAnchorSource struct {
	data     []byte
	piece    int
	scratch  []byte
	visits   map[int64]int
	fault    func(int64, int) error
	alter    func(*ProjectionSpan)
	delegate ProjectionSpanSource
}

func (s *streamingAnchorSource) ReadSpans(ctx context.Context, at SpanPosition, dst []ProjectionSpan) (int, error) {
	for i := range s.scratch {
		s.scratch[i] = 0xa5
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if at.Segment != SegmentDetail || at.Ordinal == 0 {
		if s.delegate != nil {
			return s.delegate.ReadSpans(ctx, at, dst[:1])
		}
		return 0, errProjectionSpan
	}
	piece := at.Ordinal - 1
	offset := piece * int64(s.piece)
	if offset >= int64(len(s.data)) {
		if s.delegate != nil {
			return s.delegate.ReadSpans(ctx, at, dst[:1])
		}
		return 0, io.EOF
	}
	if s.visits == nil {
		s.visits = map[int64]int{}
	}
	s.visits[piece]++
	if s.fault != nil {
		if err := s.fault(piece, s.visits[piece]); err != nil {
			return 0, err
		}
	}
	if s.scratch == nil {
		s.scratch = make([]byte, s.piece)
	}
	n := copy(s.scratch, s.data[offset:min(offset+int64(s.piece), int64(len(s.data)))])
	dst[0] = ProjectionSpan{Segment: SegmentDetail, Kind: SpanString, Sequence: 0, Piece: piece, Offset: offset, Data: s.scratch[:n]}
	if s.alter != nil {
		s.alter(&dst[0])
	}
	return 1, nil
}

func streamingAnchorProjection(source *streamingAnchorSource, from int64) *Projection {
	p := &Projection{source: projectionSource{ProjectionSpanSource: source}}
	p.state.scalar = projectionScalar{active: true, redact: true,
		descriptor: scalarDescriptor{segment: SegmentDetail, kind: SpanString, length: int64(len(source.data)), pieceBytes: source.piece},
		matches:    scalarMatches{known: matchBounds{from: from}}}
	return p
}

// compareStreamingAnchorSearches deliberately calls the original unanchored
// FindReaderIndex for every next-match search. Neither knownCredentialRuns nor
// the optimized whole-string redactor participates in this oracle.
func compareStreamingAnchorSearches(t *testing.T, data []byte, piece int, from int64, fault func(int64, int) error, alter func(*ProjectionSpan)) {
	t.Helper()
	optimizedSource := &streamingAnchorSource{data: data, piece: piece, fault: fault, alter: alter}
	originalSource := &streamingAnchorSource{data: data, piece: piece, fault: fault, alter: alter}
	p := streamingAnchorProjection(optimizedSource, from)
	original := projectionSource{ProjectionSpanSource: originalSource}
	for searches := 0; ; searches++ {
		var reader scalarReader
		reader.reset(t.Context(), &original, p.state.scalar.descriptor, from, nil)
		var want []int
		if from < int64(len(data)) {
			want = knownCredential.FindReaderIndex(&reader)
		}
		err := p.findKnown(t.Context(), &p.state.scalar)
		if (err != nil) != (reader.firstError != nil) {
			t.Fatalf("piece=%d from=%d: optimized error=%v, original source error=%v", piece, from, err, reader.firstError)
		}
		if err != nil {
			if !errors.Is(p.matchReader.firstError, reader.firstError) {
				t.Fatalf("piece=%d from=%d: source errors differ: %v, %v", piece, from, p.matchReader.firstError, reader.firstError)
			}
			return
		}
		got := p.state.scalar.matches.known
		if want == nil {
			if !got.ready || !got.eof || got.start != int64(len(data)) || got.end != int64(len(data)) {
				t.Fatalf("piece=%d from=%d: got %+v, original has no match", piece, from, got)
			}
		} else if got.eof || !got.ready || got.start != from+int64(want[0]) || got.end != from+int64(want[1]) {
			t.Fatalf("piece=%d from=%d: got %+v, original relative match=%v", piece, from, got, want)
		}
		if from < int64(len(data)) && p.lookahead.end != reader.position {
			t.Fatalf("piece=%d from=%d: optimized consumed through %d, original through %d", piece, from, p.lookahead.end, reader.position)
		}
		if from < int64(len(data)) && (!p.lookahead.active || !p.lookahead.dirty) {
			t.Fatal("a consumed bounded search did not mark its workspace for clearing")
		}
		for offset := p.lookahead.start; offset < p.lookahead.end; offset++ {
			if b, ok := p.lookahead.at(offset); ok && b != data[offset] {
				t.Fatalf("piece=%d from=%d: stale lookahead at %d", piece, from, offset)
			}
		}
		before := p.RedactionState()
		visits := maps.Clone(optimizedSource.visits)
		if err := p.findKnown(t.Context(), &p.state.scalar); err != nil || p.RedactionState() != before || !maps.Equal(visits, optimizedSource.visits) {
			t.Fatal("a ready next-match cache searched or read the candidate again")
		}
		if want == nil {
			return
		}
		from = got.end
		p.state.scalar.matches.known = matchBounds{from: from}
		if searches > len(data) {
			t.Fatal("next-match searches did not advance")
		}
	}
}

func streamingAnchorCorpus() []string {
	pem, end := shaped("-----BEGIN ", "PRIVATE KEY-----"), shaped("-----END ", "PRIVATE KEY-----")
	aws := shaped("AK", "IA") + strings.Repeat("Z", 16)
	corpus := []string{
		"", "ordinary 雪🙂\ufffd text", "------BEGIN x", "gghgithub_pat_short",
		"AKIAASIA", "xoxoxb-a!", "ya29.a!xoxd-b%2F=+!", aws + "!" + aws,
		"prefix雪" + shaped("gh", "p_") + strings.Repeat("a", 36) + "!",
		shaped("github_", "pat_") + strings.Repeat("x", 22) + "!",
		pem + "body" + end + "tail", pem + "unterminated雪",
		"-----BEGIN A " + aws + " B NOT A KEY----- tail",
		"-----BEGIN " + strings.Repeat("AB ", 9) + "x" + aws + "!",
		"\x00\n\\\"<&>\u2028\u2029雪" + aws + "!",
	}
	parts := []string{"q", "雪", "🙂", "\ufffd", "gh", "AKIA", "ASIA", "xox", "ya29.", "A ", "!", aws, pem, end, "-----BEGIN "}
	rng := rand.New(rand.NewPCG(7123, 39))
	for range 32 {
		var b strings.Builder
		for range 1 + rng.IntN(6) {
			b.WriteString(parts[rng.IntN(len(parts))])
		}
		corpus = append(corpus, b.String())
	}
	return corpus
}

func TestStreamingKnownCredentialsMatchOriginalReaderAtEveryNativeCut(t *testing.T) {
	t.Parallel()
	for _, text := range streamingAnchorCorpus() {
		for piece := 1; piece <= len(text)+1; piece++ {
			compareStreamingAnchorSearches(t, []byte(text), piece, 0, nil, nil)
		}
	}
	// Search origins include non-piece-aligned offsets and starts inside runes.
	text := []byte("界prefix!" + shaped("AK", "IA") + strings.Repeat("A", 16) + "!雪xoxb-a!")
	for from := range len(text) + 1 {
		for _, piece := range []int{1, 2, 7, 13, len(text)} {
			compareStreamingAnchorSearches(t, text, piece, int64(from), nil, nil)
		}
	}
}

func TestStreamingKnownCredentialsMatchOriginalReaderAcrossManyMatches(t *testing.T) {
	t.Parallel()
	aws := shaped("AK", "IA") + strings.Repeat("Z", 16)
	run := strings.Repeat(aws+"!", 96)
	for _, piece := range []int{4096, MaxProjectionPayloadBytes} {
		// Many ordinary tokens share a piece before a different anchor kind.
		// Split the next AWS anchor across pieces, then introduce an anchor
		// that was absent from the first piece.
		text := run + "ya29.a!"
		text += strings.Repeat("q", piece-len(text)-2) + aws + "!" + run + "xoxb-a!"
		compareStreamingAnchorSearches(t, []byte(text), piece, 0, nil, nil)
	}
}

func TestStreamingKnownCredentialsKeepLongTrialExtentAndMonotonicLookahead(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(39, 7123))
	var prefix strings.Builder
	for range 12000 {
		prefix.WriteByte(byte('b' + rng.IntN(20)))
		if rng.IntN(13) == 0 {
			prefix.WriteString("雪🙂")
		}
	}
	aws := shaped("AK", "IA") + strings.Repeat("Z", 16)
	texts := []string{
		prefix.String() + aws + "!tail",
		"-----BEGIN " + strings.Repeat("AB ", 4000) + aws + " " + strings.Repeat("CD ", 4000) + "x",
		"-----BEGIN " + aws + " " + strings.Repeat("AB ", 9000) + "x",
		strings.Repeat("gh!", denseAnchorTries+10) + aws + "!",
	}
	for _, text := range texts {
		for _, piece := range []int{1, 3, 31, 4091, 4096, 4097, MaxProjectionPayloadBytes} {
			compareStreamingAnchorSearches(t, []byte(text), piece, 0, nil, nil)
		}
	}
	var b scalarLookahead
	b.reset(3)
	data := []byte(prefix.String())
	b.recordBytes(3, data)
	end := b.end
	b.recordBytes(8, data[5:19])
	b.record(9, data[6])
	if b.end != end || !b.dirty {
		t.Fatal("a rescan regressed the contiguous recording frontier")
	}
	for offset := b.start; offset < b.end; offset++ {
		if value, ok := b.at(offset); ok && value != data[offset-b.start] {
			t.Fatalf("rescan exposed stale head/tail bytes at %d", offset)
		}
	}
	b.recordBytes(end+1, []byte("gap"))
	if _, ok := b.at(end - 1); ok || b.active {
		t.Fatal("a recording gap left the lookahead usable")
	}
}

func TestStreamingKnownCredentialsPreserveUTF8AndSourceFailures(t *testing.T) {
	t.Parallel()
	aws := shaped("AK", "IA") + strings.Repeat("A", 16)
	for _, text := range [][]byte{
		[]byte("valid\ufffd雪" + aws + "!"), []byte("\x80" + aws), []byte("\xc2" + aws),
		[]byte("\xe9\x9b" + aws), []byte("\xf0\x9f\x99" + aws), []byte("\xed\xa0\x80" + aws),
		[]byte("\xf4\x90\x80\x80" + aws), []byte(aws + "!\xc2"), []byte(aws + "!ab\x80"),
		[]byte("-----BEGIN " + strings.Repeat("A ", 20) + "\xe9\x9b"),
	} {
		for piece := 1; piece <= len(text)+1; piece++ {
			compareStreamingAnchorSearches(t, text, piece, 0, nil, nil)
		}
	}
	fault := errors.New("injected anchor source failure")
	for _, text := range []string{"plain雪prefix" + aws + "!tail", "-----BEGIN " + strings.Repeat("A ", 25) + aws + " x", "xoxd-a%2F=!tail", "\xe9!" + aws, "\xf0!!" + aws} {
		for _, piece := range []int{1, 3, 7, 17} {
			for target := int64(0); target < spanPieceCount(int64(len(text)), piece); target++ {
				for _, sourceError := range []error{fault, io.EOF} {
					compareStreamingAnchorSearches(t, []byte(text), piece, 0, func(p int64, _ int) error {
						if p == target {
							return sourceError
						}
						return nil
					}, nil)
				}
			}
		}
	}
	for _, field := range []string{"segment", "sequence", "piece", "offset", "length", "kind", "data"} {
		compareStreamingAnchorSearches(t, []byte("plain!"+aws+"!"), 3, 0, nil, func(span *ProjectionSpan) {
			if span.Piece != 2 {
				return
			}
			switch field {
			case "segment":
				span.Segment++
			case "sequence":
				span.Sequence++
			case "piece":
				span.Piece++
			case "offset":
				span.Offset++
			case "length":
				span.Length++
			case "kind":
				span.Kind = SpanNumber
			case "data":
				span.Data = span.Data[:len(span.Data)-1]
			}
		})
	}
}

// This rendering oracle starts with the original unanchored reader's intervals,
// adds all overlapping exact-value intervals, sorts and unions them, then uses
// encoding/json. It shares neither streaming search nor production union code.
func originalReaderRedaction(text string, values []string) string {
	var intervals [][2]int
	for from := 0; from < len(text); {
		match := knownCredential.FindReaderIndex(strings.NewReader(text[from:]))
		if match == nil {
			break
		}
		intervals = append(intervals, [2]int{from + match[0], from + match[1]})
		from += match[1]
	}
	for _, value := range values {
		if len(value) < minRedactedBytes {
			continue
		}
		for from := 0; from <= len(text)-len(value); {
			found := strings.Index(text[from:], value)
			if found < 0 {
				break
			}
			start := from + found
			intervals = append(intervals, [2]int{start, start + len(value)})
			from = start + 1
		}
	}
	slices.SortFunc(intervals, func(a, b [2]int) int {
		if a[0] != b[0] {
			return a[0] - b[0]
		}
		return a[1] - b[1]
	})
	var out strings.Builder
	at := 0
	for i := 0; i < len(intervals); {
		start, end := intervals[i][0], intervals[i][1]
		i++
		for i < len(intervals) && intervals[i][0] <= end {
			end = max(end, intervals[i][1])
			i++
		}
		out.WriteString(text[at:start])
		out.WriteString(redactedMark)
		at = end
	}
	out.WriteString(text[at:])
	return out.String()
}

func originalReaderProjection(text string, values []string) []byte {
	encoded, _ := json.Marshal(originalReaderRedaction(text, values))
	const prefix = `{"source_generation":"00000000-0000-0000-0000-000000000000","audit_id":9007199254740993,"at":"2026-01-02T02:04:05.000006Z","xact_id":"18446744073709551615","kind":"legacy.kind","enrollment_id":null,"request_id":null,"grant_id":null,"actor":"broker:test","detail":`
	return append(append([]byte(prefix), encoded...), `,"facts":null}`...)
}

func TestStreamingKnownCredentialsRenderOriginalReaderBytesAtEveryCut(t *testing.T) {
	t.Parallel()
	values := []string{"abcdefghij", "efghijklmn", "exact888", "雪🙂x", "ya29.a!exact888"}
	corpus := streamingAnchorCorpus()[:15]
	corpus = append(corpus, "abcdefghijklmn!exact888ya29.a!", "ya29.a!exact888!雪🙂x", "abcdefghijya29.a!efghijklmn")
	redactor := NewRedactor(values)
	source := &borrowingSpanSource{}
	for ci, text := range corpus {
		raw, _ := json.Marshal(text)
		want := originalReaderProjection(text, values)
		encoded, _ := json.Marshal(originalReaderRedaction(text, values))
		start := bytes.Index(want, []byte(`,"detail":`)) + len(`,"detail":`)
		for piece := 1; piece <= len(text)+1; piece++ {
			source.ProjectionSpanSource = memoryFixture(t, projectionFixture(raw, nil), piece, 1)
			for cut := range len(encoded) + 1 {
				got := streamFixture(t, source, redactor, 1+(piece+cut)%7, start+cut)
				if !bytes.Equal(got, want) {
					t.Fatalf("case=%d native=%d output=%d: complete rendered bytes differ from original reader", ci, piece, cut)
				}
			}
		}
	}
}

func TestStreamingKnownCredentialSearchAndTrialObservationsAreCausal(t *testing.T) {
	t.Parallel()
	aws := shaped("AK", "IA") + strings.Repeat("A", 16)
	for _, row := range []struct {
		text   string
		trials int
	}{
		{strings.Repeat("q", 12000), 0},
		{"prefix!" + aws + "!tail", 1},
		{strings.Repeat("gh!", denseAnchorTries+20) + aws + "!", denseAnchorTries + 1},
	} {
		source := &streamingAnchorSource{data: []byte(row.text), piece: MaxProjectionPayloadBytes}
		p := streamingAnchorProjection(source, 0)
		if err := p.findKnown(t.Context(), &p.state.scalar); err != nil {
			t.Fatal(err)
		}
		state := p.RedactionState()
		if state.Lookaheads != 1 || state.LastLookahead != 0 || state.Trials != row.trials {
			t.Fatalf("actual bounded-search/trial counters=%+v, want one search and %d trials", state, row.trials)
		}
	}
	// Trials remain cumulative across successful matches. Dense fallback does
	// not forge another trial or another search origin at zero.
	text := strings.Repeat("ya29.a!", denseAnchorTries+3)
	p := streamingAnchorProjection(&streamingAnchorSource{data: []byte(text), piece: MaxProjectionPayloadBytes}, 0)
	for i := range denseAnchorTries + 3 {
		if err := p.findKnown(t.Context(), &p.state.scalar); err != nil {
			t.Fatal(err)
		}
		state := p.RedactionState()
		from := int64(0)
		if i > 0 {
			from = int64(i*7 - 1)
		}
		if state.Lookaheads != i+1 || state.LastLookahead != from || state.Trials != min(i+1, denseAnchorTries+1) {
			t.Fatalf("search %d lost cumulative trials or its real origin: %+v", i, state)
		}
		bounds := p.state.scalar.matches.known
		if bounds.start != int64(i*7) || bounds.end != int64(i*7+6) {
			t.Fatalf("search %d returned wrong bounds: %+v", i, bounds)
		}
		p.state.scalar.matches.known = matchBounds{from: bounds.end}
	}
}

func TestStreamingAnchorSearchClearsWorkspaceOnEveryWindowReturn(t *testing.T) {
	t.Parallel()
	aws := shaped("AK", "IA") + strings.Repeat("A", 16)
	for _, mode := range []string{"plain", "match", "failed-header", "scan-error", "trial-error", "rescan-error", "invalid-utf8", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			text := strings.Repeat("q界r", 2500) + "!" + aws + "!tail"
			if mode == "plain" || mode == "scan-error" {
				text = strings.Repeat("q界r", 2500)
			}
			if mode == "failed-header" || mode == "trial-error" || mode == "rescan-error" {
				text = "-----BEGIN " + strings.Repeat("AB ", 5000) + aws + " x"
			}
			if mode == "invalid-utf8" {
				text = "prefix\xe9\x9b" + aws
			}
			raw, _ := json.Marshal("placeholder")
			memory := memoryFixture(t, projectionFixture(raw, nil), 257, 1)
			memory.segments[SegmentDetail][0].data = []byte(text)
			memory.segments[SegmentDetail][0].span.Length = int64(len(text))
			memory.segments[SegmentDetail][1].ordinal = 1 + spanPieceCount(int64(len(text)), 257)
			source := &streamingAnchorSource{data: []byte(text), piece: 257, delegate: memory}
			injected := errors.New("injected native read failure")
			fired := false
			source.fault = func(piece int64, visit int) error {
				if mode == "scan-error" && piece == 2 || mode == "trial-error" && piece == 3 || mode == "rescan-error" && piece == 0 && visit == 2 {
					fired = true
					return injected
				}
				return nil
			}
			p, err := NewProjection(ProjectionVersion1, fixtureIdentity(), source, Redactor{})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "cancelled" {
				cancel()
			}
			var out bytes.Buffer
			failed := false
			for calls := 0; ; calls++ {
				buf := bytes.Repeat([]byte{0xcc}, 4093)
				if calls == 0 && mode != "cancelled" {
					buf = buf[:1]
				}
				n, done, err := p.Window(ctx, buf)
				if p.lookahead != (scalarLookahead{}) || p.matchReader.data != nil || p.matchReader.batch.source != nil || p.outputReader.data != nil || p.structure.source != nil {
					t.Fatal("a successful, early or failed Window retained caller-byte workspace")
				}
				if err != nil {
					failed = true
					if n != 0 || done || !bytes.Equal(buf, make([]byte, len(buf))) {
						t.Fatal("failed Window published progress or retained output bytes")
					}
					if fired {
						state := p.RedactionState()
						trials := 1
						if mode == "scan-error" {
							trials = 0
						}
						if state.Lookaheads != 1 || state.LastLookahead != 0 || state.Trials != trials {
							t.Fatalf("the failed native %s read lost its actual search/trial state: %+v", mode, state)
						}
					}
					n, done, again := p.Window(t.Context(), buf)
					if n != 0 || done || again != err || !bytes.Equal(buf, make([]byte, len(buf))) {
						t.Fatal("a permanently failed projection exposed output or changed its error")
					}
					break
				}
				out.Write(buf[:n])
				if done {
					break
				}
				if calls > len(text)+1024 {
					t.Fatal("Window failed to advance")
				}
			}
			wantFailure := strings.HasSuffix(mode, "error") || mode == "invalid-utf8" || mode == "cancelled"
			if failed != wantFailure || strings.HasSuffix(mode, "error") && !fired {
				t.Fatalf("mode=%s failed=%t injected=%t", mode, failed, fired)
			}
			if !failed && !bytes.Equal(out.Bytes(), originalReaderProjection(text, nil)) {
				t.Fatal("successful Window bytes differ from the original reader")
			}
			if fired {
				source.fault = nil
				retry := streamFixture(t, source, Redactor{}, 4093, 0)
				if !bytes.Equal(retry, originalReaderProjection(text, nil)) {
					t.Fatal("a fresh projection after the native error did not reproduce the complete original-reader bytes")
				}
			}
		})
	}
}

func TestScalarReaderSeekPreservesFirstNativeError(t *testing.T) {
	t.Parallel()
	injected := errors.New("first native failure")
	source := &streamingAnchorSource{data: []byte("abcdef"), piece: 2, fault: func(piece int64, _ int) error {
		if piece == 1 {
			return injected
		}
		return nil
	}}
	p := streamingAnchorProjection(source, 0)
	p.matchReader.reset(t.Context(), &p.source, p.state.scalar.descriptor, 0, nil)
	for range 3 {
		_, _ = p.matchReader.readByte()
	}
	p.matchReader.seek(0)
	_, _, _ = p.matchReader.ReadRune()
	if !errors.Is(p.matchReader.firstError, injected) {
		t.Fatalf("seek erased the first underlying error: %v", p.matchReader.firstError)
	}
}
