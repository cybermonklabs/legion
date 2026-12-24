package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"
)

// StreamSubjectsAt lists a caller-frozen subject set. Every page must independently
// come from its leader, under identity, at or beyond floor. Expiry or a changed
// inventory rejects the list; the caller must discover the set again.
func (c *Client) StreamSubjectsAt(ctx context.Context, stream, filter, identity string, floor uint64) (map[string]uint64, error) {
	if err := checkName("stream", stream); err != nil {
		return nil, err
	}
	if err := CheckFilterSubject(filter); err != nil {
		return nil, err
	}
	if identity == "" || floor == 0 {
		return nil, errors.New("bus: snapshot listing needs a stream identity and committed floor")
	}
	conn, err := c.liveConnection()
	if err != nil {
		return nil, err
	}
	ctx, cancel := c.requestBound(ctx)
	defer cancel()
	read := func(offset int) (subjectsPage, error) {
		if err := c.connectionReady(ctx, conn); err != nil {
			return subjectsPage{}, err
		}
		page, err := streamStatusPageAt(ctx, conn, stream, filter, offset)
		if err != nil {
			return page, c.readConnectionError(err)
		}
		if page.status().ID != identity || page.State.LastSeq < floor || page.Offset != offset {
			return page, fmt.Errorf("%w: %s page %d has identity %q, last sequence %d and offset %d", ErrKeyListBehind, stream, offset, page.status().ID, page.State.LastSeq, page.Offset)
		}
		return page, nil
	}
	first, err := read(0)
	if err != nil {
		return nil, err
	}
	const pageSize = 100000
	if first.Total < 0 || len(first.State.Subjects) != min(first.Total, pageSize) {
		return nil, ErrIncompleteKeyList
	}
	pages := make([]subjectsPage, (first.Total+pageSize-1)/pageSize)
	if len(pages) == 0 {
		return map[string]uint64{}, nil
	}
	pages[0] = first
	errs := make([]error, len(pages))
	var wg sync.WaitGroup
	for i := 1; i < len(pages); i++ {
		wg.Go(func() {
			pages[i], errs[i] = read(i * pageSize)
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	out := make(map[string]uint64, first.Total)
	last := ""
	for i, page := range pages {
		if page.Total != first.Total || len(page.State.Subjects) != min(pageSize, first.Total-i*pageSize) {
			return nil, ErrIncompleteKeyList
		}
		for _, subject := range slices.Sorted(maps.Keys(page.State.Subjects)) {
			if subject <= last || !SubjectContains(filter, subject) || page.State.Subjects[subject] == 0 {
				return nil, ErrIncompleteKeyList
			}
			last = subject
			out[subject] = page.State.Subjects[subject]
		}
	}
	return out, nil
}

// ErrDirectLoadFailed is a direct multi-last answer that ends with "404 Message Not Found": the
// store that answered resolved a message of the subjects asked and could not load it
// (nats-server v2.15.4 stream.go, getDirectMulti).
var ErrDirectLoadFailed = errors.New("bus: a direct multi-last's store could not load a message it resolved")

// ErrDirectShortAnswer is a direct multi-last answer of a store that holds less than was asked up
// to up_to_seq: one that holds no message of the subjects ends with "404 No Results", and one that
// lacks some of them ends with its end of batch and nothing pending (nats-server v2.15.4
// stream.go, getDirectMulti). Any replica of a stream that allows direct gets answers, one that
// has not yet stored up to up_to_seq among them. An end of batch with messages pending is the
// answer cut at its byte bound, which is not short.
var ErrDirectShortAnswer = errors.New("bus: a direct multi-last's store holds less than was asked up to up_to_seq")

// The descriptions of the statuses nats-server ends a direct multi-last with where a message it
// resolved failed to load, and where it holds no message of the subjects asked.
const (
	directLoadFailed = "Message Not Found"
	directNoResults  = "No Results"
)

// DirectMultiLast reads exact subjects in one isolated multi_last request. It
// returns no partial result: every subject and the successful terminator are
// required. Currency must be proved by an actual witness among these messages.
func (c *Client) DirectMultiLast(ctx context.Context, stream string, subjects []string, through uint64, maxBytes int) (map[string]SubjectMessage, error) {
	if err := checkName("stream", stream); err != nil {
		return nil, err
	}
	if len(subjects) == 0 || len(subjects) > 1024 || maxBytes <= 0 || maxBytes > 64<<20 {
		return nil, errors.New("bus: invalid direct multi-last chunk size")
	}
	asked := make(map[string]bool, len(subjects))
	for _, subject := range subjects {
		if err := checkSubject(subject); err != nil {
			return nil, err
		}
		if asked[subject] {
			return nil, errors.New("bus: duplicate direct multi-last subject")
		}
		asked[subject] = true
	}
	body, err := json.Marshal(struct {
		Subjects []string `json:"multi_last"`
		Through  uint64   `json:"up_to_seq"`
		MaxBytes int      `json:"max_bytes"`
	}{subjects, through, maxBytes})
	if err != nil {
		return nil, err
	}
	if len(body) > 1<<20 {
		return nil, errors.New("bus: direct multi-last request exceeds one MiB")
	}
	conn, err := c.liveConnection()
	if err != nil {
		return nil, err
	}
	ctx, cancel := c.requestBound(ctx)
	defer cancel()
	if err := c.connectionReady(ctx, conn); err != nil {
		return nil, err
	}
	sub, err := conn.SubscribeSync(conn.NewInbox())
	if err != nil {
		return nil, c.readConnectionError(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := sub.SetPendingLimits(len(subjects)+1, 64<<20); err != nil {
		return nil, err
	}
	if err := conn.PublishRequest(jsAPI("DIRECT.GET", stream), sub.Subject, body); err != nil {
		return nil, c.readConnectionError(err)
	}
	out := make(map[string]SubjectMessage, len(subjects))
	bytes := 0
	for {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			return nil, c.readConnectionError(err)
		}
		if status := msg.Header.Get("Status"); status != "" {
			if status != "204" || msg.Header.Get("Nats-Num-Pending") != "0" || len(out) != len(asked) {
				err := fmt.Errorf("bus: incomplete direct multi-last: status %s %q, pending %q, received %d of %d", status, msg.Header.Get("Description"), msg.Header.Get("Nats-Num-Pending"), len(out), len(asked))
				switch description := msg.Header.Get("Description"); {
				case status == "404" && description == directLoadFailed:
					return nil, fmt.Errorf("%w: %w", ErrDirectLoadFailed, err)
				case status == "404" && description == directNoResults, status == "204" && msg.Header.Get("Nats-Num-Pending") == "0":
					return nil, fmt.Errorf("%w: %w", ErrDirectShortAnswer, err)
				}
				return nil, err
			}
			return out, nil
		}
		subject := msg.Header.Get("Nats-Subject")
		seq, seqErr := strconv.ParseUint(msg.Header.Get("Nats-Sequence"), 10, 64)
		at, timeErr := time.Parse(time.RFC3339Nano, msg.Header.Get("Nats-Time-Stamp"))
		if !asked[subject] || out[subject].Sequence != 0 || seqErr != nil || seq == 0 || seq > through || timeErr != nil || msg.Header.Get("Nats-Stream") != stream {
			return nil, errors.New("bus: invalid direct multi-last message")
		}
		headerBytes := len("NATS/1.0\r\n\r\n")
		for key, values := range msg.Header {
			for _, value := range values {
				headerBytes += len(key) + len(value) + 4
			}
		}
		bytes += len(subject) + headerBytes + len(msg.Data)
		if bytes > maxBytes {
			return nil, errors.New("bus: direct multi-last response exceeds its byte bound")
		}
		out[subject] = SubjectMessage{Subject: subject, Header: msg.Header, Data: msg.Data, Sequence: seq, Time: at}
	}
}
