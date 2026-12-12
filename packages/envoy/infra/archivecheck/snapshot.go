package archivecheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/s2"
	"github.com/nats-io/nats-server/v2/server/archive"
)

type snapshotReader struct {
	archive  *archive.Reader
	label    string
	observed Snapshot
	previous uint64
	current  *archive.Header
	headers  []byte
	// JetStream rejects message headers above MaxUint16 in server/stream.go.
	// Keep that upstream bound rather than allocating from an archive's length.
	headerBuf [math.MaxUint16]byte
}

type snapshotState struct {
	messages  uint64
	firstSeq  uint64
	lastSeq   uint64
	consumers uint64
}

func openSnapshot(compressed io.Reader, label string) (*snapshotReader, error) {
	s := &snapshotReader{archive: archive.NewReader(s2.NewReader(compressed)), label: label}
	header, err := s.archive.Next()
	if err != nil {
		return nil, fmt.Errorf("%s snapshot: read state entry: %w", label, err)
	}
	if header.Name != "state.json" || header.Sequence != 0 || header.HeaderSize != 0 {
		return nil, fmt.Errorf("%s snapshot: expected state.json with sequence zero and no headers", label)
	}
	state, err := readState(s.archive)
	if err != nil {
		return nil, fmt.Errorf("%s snapshot: %w", label, err)
	}
	switch {
	case state.firstSeq == 0:
		if state.lastSeq != 0 || state.messages != 0 {
			return nil, fmt.Errorf("%s snapshot: inconsistent state sequence range", label)
		}
	case state.firstSeq > state.lastSeq:
		if state.firstSeq-1 != state.lastSeq || state.messages != 0 {
			return nil, fmt.Errorf("%s snapshot: inconsistent empty state sequence range", label)
		}
	default:
		if state.messages > state.lastSeq-state.firstSeq+1 {
			return nil, fmt.Errorf("%s snapshot: state message count exceeds sequence range", label)
		}
	}
	s.observed = Snapshot{
		LastSeq:          state.lastSeq,
		DeclaredMessages: state.messages,
		Consumers:        state.consumers,
		ServerTime:       time.Unix(0, header.Timestamp).UTC(),
	}
	for range state.consumers {
		header, err := s.archive.Next()
		if err != nil {
			return nil, fmt.Errorf("%s snapshot: read declared consumer entry: %w", label, err)
		}
		if !strings.HasPrefix(header.Name, "consumers/") || len(header.Name) == len("consumers/") || header.Sequence != 0 || header.HeaderSize != 0 {
			return nil, fmt.Errorf("%s snapshot: expected declared consumer entry", label)
		}
		s.current = header
		if err := s.discardPayload(s.headerBuf[:]); err != nil {
			return nil, err
		}
	}
	return s, nil
}

var invalidState = errors.New("invalid state.json")

// readState retains only the four framing fields. In particular, a large deleted
// sequence list in state.json is consumed token by token, not collected in memory.
func readState(r io.Reader) (snapshotState, error) {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return snapshotState{}, invalidState
	}
	var state snapshotState
	var seen uint8
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return snapshotState{}, invalidState
		}
		key, ok := token.(string)
		if !ok {
			return snapshotState{}, invalidState
		}
		var field *uint64
		var bit uint8
		switch key {
		case "messages":
			field, bit = &state.messages, 1
		case "first_seq":
			field, bit = &state.firstSeq, 2
		case "last_seq":
			field, bit = &state.lastSeq, 4
		case "consumer_count":
			field, bit = &state.consumers, 8
		default:
			if err := skipJSONValue(dec); err != nil {
				return snapshotState{}, invalidState
			}
			continue
		}
		if seen&bit != 0 {
			return snapshotState{}, invalidState
		}
		seen |= bit
		token, err = dec.Token()
		if err != nil {
			return snapshotState{}, invalidState
		}
		number, ok := token.(json.Number)
		if !ok {
			return snapshotState{}, invalidState
		}
		*field, err = strconv.ParseUint(string(number), 10, 64)
		if err != nil {
			return snapshotState{}, invalidState
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') || seen != 15 {
		return snapshotState{}, invalidState
	}
	if _, err := dec.Token(); err != io.EOF {
		return snapshotState{}, invalidState
	}
	return state, nil
}

func skipJSONValue(dec *json.Decoder) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return nil
	}
	for depth := 1; depth > 0; {
		token, err = dec.Token()
		if err != nil {
			return err
		}
		switch token {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
	}
	return nil
}

func (s *snapshotReader) next() (*archive.Header, error) {
	header, err := s.archive.Next()
	if err != nil {
		if err == io.EOF {
			return nil, fmt.Errorf("%s snapshot: missing end sentinel", s.label)
		}
		return nil, fmt.Errorf("%s snapshot: read entry: %w", s.label, err)
	}
	if *header == (archive.Header{}) {
		// archive.Reader accepts EOF at any entry boundary. The snapshot grammar
		// instead requires this sentinel, followed by EOF, including S2 checks.
		if _, err := s.archive.Next(); err != io.EOF {
			if err != nil {
				return nil, fmt.Errorf("%s snapshot: invalid data after end sentinel: %w", s.label, err)
			}
			return nil, fmt.Errorf("%s snapshot: entry after end sentinel", s.label)
		}
		return nil, nil
	}
	if header.Sequence == 0 || header.Sequence <= s.previous {
		return nil, fmt.Errorf("%s snapshot: record sequence %d is zero, duplicate, or out of order", s.label, header.Sequence)
	}
	if header.Sequence > s.observed.LastSeq {
		return nil, fmt.Errorf("%s snapshot: record sequence %d exceeds state last sequence %d", s.label, header.Sequence, s.observed.LastSeq)
	}
	if header.Name == "" {
		return nil, fmt.Errorf("%s snapshot: record sequence %d has no subject", s.label, header.Sequence)
	}
	if header.HeaderSize > int64(len(s.headerBuf)) {
		return nil, fmt.Errorf("%s snapshot: record sequence %d headers exceed JetStream's maximum", s.label, header.Sequence)
	}
	s.previous, s.current = header.Sequence, header
	s.headers = s.headerBuf[:int(header.HeaderSize)]
	if err := s.readFull(s.headers); err != nil {
		return nil, err
	}
	s.observed.Records++
	return header, nil
}

func (s *snapshotReader) readFull(buf []byte) error {
	if _, err := io.ReadFull(s.archive, buf); err != nil {
		return fmt.Errorf("%s snapshot: read record sequence %d bytes: %w", s.label, s.current.Sequence, err)
	}
	return nil
}

func (s *snapshotReader) discardPayload(buf []byte) error {
	for remaining := s.current.PayloadSize; remaining > 0; {
		n := int(min(remaining, int64(len(buf))))
		if err := s.readFull(buf[:n]); err != nil {
			return err
		}
		remaining -= int64(n)
	}
	return nil
}
