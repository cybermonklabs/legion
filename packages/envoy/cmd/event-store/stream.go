package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// natsStream reads one captured stream: its info through the JetStream context, and its messages
// with the stored-message get. The writer creates no consumer and acknowledges nothing.
type natsStream struct {
	name string
	js   func() nats.JetStreamContext
	get  func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
}

// streamInfo is one read of the stream's info.
type streamInfo struct {
	// key is the stream key <stream>@<id>, the id being the configuration metadata
	// bus.StreamIDMetadataKey, which restore, reconcile and leader election keep.
	key         string
	created     time.Time
	first, last uint64
	msgs        uint64
	subjects    []string
	// deleted holds the deleted details, read only by infoWithDeleted.
	deleted map[uint64]bool
}

// streamKey is the key of the stream name's history under the persistent id.
func streamKey(name, id string) string {
	return name + "@" + id
}

// keyStream is the stream name of a stream key.
func keyStream(key string) string {
	name, _, _ := strings.Cut(key, "@")
	return name
}

// span is how many sequences the stream's first and last sequence enclose.
func (s streamInfo) span() uint64 {
	if s.last == 0 || s.last < s.first {
		return 0
	}
	return s.last - s.first + 1
}

// floor is the sequence below the stream's first: every sequence at or below it has left the
// stream, or never existed.
func (s streamInfo) floor() uint64 {
	return max(s.first, 1) - 1
}

// info reads the stream's info without its deleted details.
func (s natsStream) info(ctx context.Context) (streamInfo, error) {
	read, _, err := s.readInfo(nats.Context(ctx))
	return read, err
}

// infoWithDeleted reads the stream's info with its deleted details.
func (s natsStream) infoWithDeleted(ctx context.Context) (streamInfo, error) {
	read, info, err := s.readInfo(&nats.StreamInfoRequest{DeletedDetails: true}, nats.Context(ctx))
	if err != nil {
		return streamInfo{}, err
	}
	read.deleted = make(map[uint64]bool, len(info.State.Deleted))
	for _, seq := range info.State.Deleted {
		read.deleted[seq] = true
	}
	return read, nil
}

func (s natsStream) readInfo(opts ...nats.JSOpt) (streamInfo, *nats.StreamInfo, error) {
	info, err := s.js().StreamInfo(s.name, opts...)
	if err != nil {
		return streamInfo{}, nil, fmt.Errorf("read %s's info: %w", s.name, err)
	}
	id := info.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" {
		return streamInfo{}, nil, bus.ErrNoStreamID
	}
	return streamInfo{key: streamKey(s.name, id), created: info.Created.UTC(), first: info.State.FirstSeq, last: info.State.LastSeq, msgs: info.State.Msgs, subjects: info.Config.Subjects}, info, nil
}

// messageAt reads the message the stream holds at exactly seq; found is false when it holds none.
func (s natsStream) messageAt(ctx context.Context, seq uint64) (msg bus.StoredMessage, found bool, err error) {
	if seq == 0 {
		return bus.StoredMessage{}, false, nil
	}
	msg, err = s.get(ctx, ">", seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return bus.StoredMessage{}, false, nil
	}
	if err != nil {
		return bus.StoredMessage{}, false, fmt.Errorf("read %s at %d: %w", s.name, seq, err)
	}
	if msg.Sequence != seq {
		return bus.StoredMessage{}, false, nil
	}
	return msg, true, nil
}

// keyAt is the anchor at seq: the message key of the stream's message there, of any subject, or
// "" when the stream holds none.
func (s natsStream) keyAt(ctx context.Context, seq uint64) (string, error) {
	msg, found, err := s.messageAt(ctx, seq)
	if err != nil || !found {
		return "", err
	}
	return messageKey(msg.Subject, msg.Time, msg.Data), nil
}

// messageKey is events.bus.message_key, computed as the table defines it:
// lower(hex(SHA256(concat(subject, '\n', toString(toUnixTimestamp64Nano(published_at)), '\n', raw)))).
func messageKey(subject string, at time.Time, raw []byte) string {
	h := sha256.New()
	h.Write([]byte(subject))
	h.Write([]byte{'\n'})
	h.Write(strconv.AppendInt(nil, at.UnixNano(), 10))
	h.Write([]byte{'\n'})
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}

// subjectWithin reports whether every subject that subject matches is one filter matches.
func subjectWithin(subject, filter string) bool {
	subjectTokens, filterTokens := strings.Split(subject, "."), strings.Split(filter, ".")
	for i, f := range filterTokens {
		if f == ">" {
			return i < len(subjectTokens)
		}
		if i >= len(subjectTokens) {
			return false
		}
		switch s := subjectTokens[i]; {
		case s == ">":
			return false
		case f == "*":
		case s != f:
			return false
		}
	}
	return len(subjectTokens) == len(filterTokens)
}

// coveredBy reports whether the stream carries no subject outside filters, the condition of a
// gap row that ends "count exact".
func coveredBy(subjects, filters []string) bool {
	if len(subjects) == 0 {
		return false
	}
	for _, subject := range subjects {
		within := false
		for _, filter := range filters {
			within = within || subjectWithin(subject, filter)
		}
		if !within {
			return false
		}
	}
	return true
}

// batch is one merged read of the capture filters (rule 2, step 5).
type batch struct {
	rows []busRow
	// through is b: the last sequence the read vouches for.
	through uint64
	// exhausted: every filter was read past the last sequence or found no message at or below it.
	exhausted bool
	// failed is the error of a get that ended the read, or nil.
	failed error
}

// readBatch reads the capture filters after from, through last, as one merge. It holds each
// filter's next message and always takes the lowest sequence, a message two filters return once.
// The batch ends at fetchBatch messages or maxBatchBytes, at a failed get, or when every filter's
// next message is above last or absent. b is last in that third case, whatever the batch holds,
// the sequence of the last message taken otherwise, and from when a get failed before any was
// taken: every captured message at or below b is then in the batch.
func (w *writer) readBatch(ctx context.Context, loop loopName, rows []busRow, from, last uint64) batch {
	read := batch{rows: rows[:0], through: from}
	if from >= last {
		read.through, read.exhausted = last, true
		return read
	}
	heads := make([]bus.StoredMessage, len(w.filters))
	held := make([]bool, len(w.filters))
	next := func(i int, seq uint64) error {
		w.hooks.onGet(ctx, getPoint{loop: loop, filter: w.filters[i], seq: seq})
		msg, err := w.stream.get(ctx, w.filters[i], seq)
		if errors.Is(err, nats.ErrMsgNotFound) || err == nil && msg.Sequence > last {
			held[i] = false
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s from %d: %w", w.filters[i], seq, err)
		}
		heads[i], held[i] = msg, true
		return nil
	}
	for i := range w.filters {
		if read.failed = next(i, from+1); read.failed != nil {
			return read
		}
	}
	size := 0
	for {
		low := -1
		for i := range heads {
			if held[i] && (low < 0 || heads[i].Sequence < heads[low].Sequence) {
				low = i
			}
		}
		if low < 0 {
			read.through, read.exhausted = last, true
			return read
		}
		msg := heads[low]
		if len(read.rows) > 0 && size+len(msg.Data)+len(msg.Subject) > maxBatchBytes {
			return read
		}
		size += len(msg.Data) + len(msg.Subject)
		read.rows = append(read.rows, busRow{seq: msg.Sequence, subject: msg.Subject, at: msg.Time, raw: msg.Data, key: messageKey(msg.Subject, msg.Time, msg.Data)})
		read.through = msg.Sequence
		if len(read.rows) >= fetchBatch {
			return read
		}
		for i := range heads {
			if held[i] && heads[i].Sequence == msg.Sequence {
				if read.failed = next(i, msg.Sequence+1); read.failed != nil {
					return read
				}
			}
		}
	}
}

// throughKey is the anchor the read holds at b: the key of the message it took there, the key at
// the last sequence read with the info when the read ended there, and fromKey when it took none.
func (b batch) throughKey(from uint64, fromKey string, last uint64, lastKey string) string {
	switch {
	case len(b.rows) > 0 && b.rows[len(b.rows)-1].seq == b.through:
		return b.rows[len(b.rows)-1].key
	case b.through == last:
		return lastKey
	case b.through == from:
		return fromKey
	}
	return ""
}

// holds reports whether the batch took the message at seq.
func (b batch) holds(seq uint64) bool {
	for _, row := range b.rows {
		if row.seq == seq {
			return true
		}
	}
	return false
}
