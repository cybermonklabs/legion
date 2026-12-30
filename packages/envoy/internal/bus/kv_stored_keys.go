package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
)

var ErrIncompleteKeyList = errors.New("the bucket's key list did not add up to one list")

var ErrKeyListBehind = errors.New("the bucket's key list came from a copy of its stream that is not its leader, or is behind the sequence asked for")

type subjectsPage struct {
	Error   *jetstream.APIError    `json:"error,omitempty"`
	Total   int                    `json:"total"`
	State   *jetstream.StreamState `json:"state,omitempty"`
	Config  jetstream.StreamConfig `json:"config"`
	Cluster *jetstream.ClusterInfo `json:"cluster,omitempty"`
}

// UnreadKeysError names the keys that a listing of a bucket's stream gave and its leader did not read.
type UnreadKeysError struct {
	Bucket string
	Keys   []string
}

func (e *UnreadKeysError) Error() string {
	return fmt.Sprintf("KV bucket %s: %v: %s", e.Bucket, ErrUnreadableSubject, strings.Join(e.Keys, ", "))
}

func (e *UnreadKeysError) Is(target error) bool { return target == ErrUnreadableSubject }

// HeldEntries reads the value of each key that the stream's leader lists under keys, from the leader
// and in the list's order. It leaves out a key whose newest message is a deletion. An error after the
// listing comes with the entries read so far. It is an *UnreadKeysError where the leader read every
// other key.
func (kv KeyValue) HeldEntries(ctx context.Context, keys string) (StreamState, []nats.KeyValueEntry, error) {
	ctx, cancel := kv.boundedRead(ctx)
	defer cancel()
	state, err := kv.ReadStreamState(ctx)
	eventline.APIError("KeyValue.HeldEntries", "STREAM.INFO", err)
	if err != nil {
		return StreamState{}, nil, err
	}
	listed, err := kv.StoredKeys(ctx, keys, state.LastSeq)
	if err != nil {
		return StreamState{}, nil, err
	}
	var entries []nats.KeyValueEntry
	var unread []string
	for _, key := range listed {
		entry, err := kv.GetListedFromLeader(ctx, key)
		switch {
		case err == nil:
			entries = append(entries, entry)
		case errors.Is(err, nats.ErrKeyNotFound):
		case errors.Is(err, ErrUnreadableSubject):
			unread = append(unread, key)
		default:
			return state, entries, fmt.Errorf("read %s of KV bucket %s from its stream's leader: %w", key, kv.Bucket(), err)
		}
	}
	if len(unread) > 0 {
		return state, entries, &UnreadKeysError{Bucket: kv.Bucket(), Keys: unread}
	}
	return state, entries, nil
}

type StoredKeyReads interface {
	StoredKeys(ctx context.Context, keys string, through uint64) ([]string, error)
}

func (kv KeyValue) StoredKeys(ctx context.Context, keys string, through uint64) ([]string, error) {
	if reads, ok := kv.legacy.(StoredKeyReads); ok {
		return reads.StoredKeys(ctx, keys, through)
	}
	ctx, cancel := kv.boundedRead(ctx)
	defer cancel()
	listed, err := storedKeys(subjectsPrefix(kv.Bucket()), through, func(offset int) (subjectsPage, error) {
		return kv.subjectsPageAt(ctx, keys, offset)
	})
	if err != nil {
		return nil, fmt.Errorf("list the keys %s of KV bucket %s from its stream: %w", keys, kv.Bucket(), err)
	}
	return listed, nil
}

func subjectsPrefix(bucket string) string {
	return "$KV." + bucket + "."
}

func subjectsRequest(bucket, keys string, offset int) (string, []byte, error) {
	body, err := json.Marshal(struct {
		SubjectsFilter string `json:"subjects_filter"`
		Offset         int    `json:"offset,omitempty"`
	}{subjectsPrefix(bucket) + keys, offset})
	if err != nil {
		return "", nil, err
	}
	return jsAPI("STREAM.INFO", "KV_"+bucket), body, nil
}

func (kv KeyValue) subjectsPageAt(ctx context.Context, keys string, offset int) (subjectsPage, error) {
	subject, request, err := subjectsRequest(kv.Bucket(), keys, offset)
	if err != nil {
		return subjectsPage{}, err
	}
	answer, err := kv.requestStream(ctx, subject, request)
	if err != nil {
		return subjectsPage{}, err
	}
	page, err := decodeSubjectsPage(answer.Data)
	eventline.APIError("KeyValue.subjectsPageAt", "STREAM.INFO", err)
	return page, err
}

func (kv KeyValue) requestStream(ctx context.Context, subject string, request []byte) (*nats.Msg, error) {
	if kv.owner != nil {
		return kv.owner.requestConfirmed(ctx, subject, request)
	}
	return RequestConfirmedOnConn(ctx, kv.streams.Conn(), subject, request)
}

func decodeSubjectsPage(data []byte) (subjectsPage, error) {
	var page subjectsPage
	if err := json.Unmarshal(data, &page); err != nil {
		return subjectsPage{}, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if page.Error != nil {
		if page.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound {
			return subjectsPage{}, fmt.Errorf("%w: %w", nats.ErrStreamNotFound, page.Error)
		}
		return subjectsPage{}, page.Error
	}
	if page.State == nil {
		return subjectsPage{}, errors.New("the stream's answer holds no state")
	}
	return page, nil
}

func storedKeys(prefix string, through uint64, read func(offset int) (subjectsPage, error)) ([]string, error) {
	var keys []string
	listed := map[string]struct{}{}
	var last string
	for offset, back := 0, 1; ; {
		page, err := read(offset)
		if err != nil {
			return nil, err
		}
		if err := current(page, through); err != nil {
			return nil, err
		}
		subjects := slices.Sorted(maps.Keys(page.State.Subjects))
		if offset > 0 && (len(subjects) == 0 || subjects[0] > last) {
			offset = max(0, offset-back)
			back *= 2
			continue
		}
		for _, subject := range subjects {
			key, ok := strings.CutPrefix(subject, prefix)
			if !ok {
				return nil, fmt.Errorf("the stream listed subject %s, outside %s>", subject, prefix)
			}
			if _, again := listed[key]; again {
				continue
			}
			listed[key] = struct{}{}
			keys = append(keys, key)
		}
		if offset+len(subjects) >= page.Total {
			return keys, nil
		}
		if len(subjects) < 2 {
			return nil, fmt.Errorf("%w: a page at %d of %d subjects listed %d", ErrIncompleteKeyList, offset, page.Total, len(subjects))
		}
		last = max(last, subjects[len(subjects)-1])
		offset, back = offset+len(subjects)-1, 1
	}
}

func current(page subjectsPage, through uint64) error {
	if err := answeredByLeader(page.Cluster, page.Config.Replicas); err != nil {
		return fmt.Errorf("%w: %w", ErrKeyListBehind, err)
	}
	if page.State.LastSeq < through {
		return fmt.Errorf("%w: the copy that answered has stored through sequence %d, the list was asked through %d",
			ErrKeyListBehind, page.State.LastSeq, through)
	}
	return nil
}
