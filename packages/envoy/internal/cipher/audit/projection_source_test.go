package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"unicode/utf8"
)

type memoryProjectionNode struct {
	span    ProjectionSpan
	data    []byte
	ordinal int64
}

// memorySpanSource is a bounded-fixture adapter, NOT a production JSON parser.
// It intentionally materializes the supplied test documents. ReadSpans itself
// returns bounded pieces/batches and supports replay exactly like a native source.
type memorySpanSource struct {
	segments              [projectionSegmentCount][]memoryProjectionNode
	pieceBytes, batchSize int
}

// newMemorySpanSource decodes bounded fixtures without a float64 conversion,
// orders keys like JSONB, and distinguishes a missing/nil segment from JSON null.
func newMemorySpanSource(fields map[ProjectionSegment]json.RawMessage, pieceBytes, batchSize int) (*memorySpanSource, error) {
	if pieceBytes < 1 || pieceBytes > MaxProjectionPayloadBytes || batchSize < 1 {
		return nil, errors.New("audit projection: invalid memory source budget")
	}
	s := &memorySpanSource{pieceBytes: pieceBytes, batchSize: batchSize}
	for segment := range projectionSegmentCount {
		var ordinal int64
		add := func(kind SpanKind, data []byte, boolean bool) {
			span := ProjectionSpan{Segment: segment, Sequence: int64(len(s.segments[segment])), Piece: -1, Kind: kind, Boolean: boolean}
			if kind == SpanKey || kind == SpanString || kind == SpanNumber {
				span.Length, span.PieceBytes = int64(len(data)), pieceBytes
			}
			s.segments[segment] = append(s.segments[segment], memoryProjectionNode{span: span, data: data, ordinal: ordinal})
			ordinal += 1 + spanPieceCount(int64(len(data)), pieceBytes)
		}
		var walk func(any)
		walk = func(value any) {
			switch value := value.(type) {
			case map[string]any:
				add(SpanObjectOpen, nil, false)
				for _, key := range jsonbKeyOrder(value) {
					add(SpanKey, []byte(key), false)
					walk(value[key])
				}
				add(SpanObjectClose, nil, false)
			case []any:
				add(SpanArrayOpen, nil, false)
				for _, item := range value {
					walk(item)
				}
				add(SpanArrayClose, nil, false)
			case string:
				add(SpanString, []byte(value), false)
			case json.Number:
				add(SpanNumber, []byte(value.String()), false)
			case bool:
				add(SpanBoolean, nil, value)
			case nil:
				add(SpanNull, nil, false)
			}
		}
		raw := fields[segment]
		if len(raw) == 0 {
			add(SpanAbsent, nil, false)
		} else {
			if !utf8.Valid(raw) {
				return nil, errors.New("audit projection: invalid fixture UTF-8")
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			var value any
			if err := dec.Decode(&value); err != nil {
				return nil, errors.New("audit projection: invalid fixture JSON")
			}
			var extra any
			if err := dec.Decode(&extra); err != io.EOF {
				return nil, errors.New("audit projection: trailing fixture JSON")
			}
			walk(value)
		}
		add(SpanEndSegment, nil, false)
	}
	return s, nil
}

// jsonbKeyOrder is an object's keys in JSONB's order: length, then bytes.
func jsonbKeyOrder(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) < len(keys[j])
		}
		return keys[i] < keys[j]
	})
	return keys
}

func (s *memorySpanSource) ReadSpans(ctx context.Context, at SpanPosition, dst []ProjectionSpan) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if at.Segment >= projectionSegmentCount || at.Ordinal < 0 || len(dst) == 0 {
		return 0, errors.New("audit projection: invalid source position")
	}
	nodes := s.segments[at.Segment]
	index := sort.Search(len(nodes), func(i int) bool { return nodes[i].ordinal > at.Ordinal }) - 1
	if index < 0 {
		return 0, io.EOF
	}
	n := 0
	for n < min(len(dst), s.batchSize) && index < len(nodes) {
		node := &nodes[index]
		delta := at.Ordinal - node.ordinal
		if delta == 0 {
			dst[n] = node.span
		} else {
			piece := delta - 1
			offset := piece * int64(s.pieceBytes)
			if offset >= int64(len(node.data)) {
				return n, io.EOF
			}
			dst[n] = ProjectionSpan{Segment: at.Segment, Sequence: node.span.Sequence, Piece: piece, Offset: offset, Kind: node.span.Kind, Data: node.data[offset:min(offset+int64(s.pieceBytes), int64(len(node.data)))]}
		}
		n++
		at.Ordinal++
		if index+1 < len(nodes) && at.Ordinal == nodes[index+1].ordinal {
			index++
		} else if node.span.Kind == SpanEndSegment {
			break
		}
	}
	return n, nil
}
