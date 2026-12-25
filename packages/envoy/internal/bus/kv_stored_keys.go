package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
)

var ErrIncompleteKeyList = errors.New("the bucket's key list did not add up to one list")

var ErrKeyListBehind = errors.New("the bucket's key list came from a copy of its stream that is not its leader, or is behind the sequence asked for")

type subjectsPage struct {
	Error     *jetstream.APIError    `json:"error,omitempty"`
	Total     int                    `json:"total"`
	Offset    int                    `json:"offset"`
	Created   time.Time              `json:"created"`
	Config    *streamPageConfig      `json:"config,omitempty"`
	State     *jetstream.StreamState `json:"state,omitempty"`
	Cluster   *jetstream.ClusterInfo `json:"cluster,omitempty"`
	Sources   []streamPageSource     `json:"sources,omitempty"`
	TimeStamp time.Time              `json:"ts"`
}

type streamPageSource struct {
	Name string `json:"name"`
	Seq  uint64 `json:"seq"`
}

func (page *subjectsPage) id() string {
	if page.Config == nil {
		return ""
	}
	return page.Config.Metadata[StreamIDMetadataKey]
}

// HeldEntries reads live values in stored-key order. It reads a key from the
// stream leader if the watch missed it or saw its deletion after the listing.
func (kv KeyValue) HeldEntries(ctx context.Context, keys string) (StreamState, []nats.KeyValueEntry, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = clock.WithShownTimeout(kv.owner.ownClock(), ctx, kv.owner.ownBucketReadTimeout())
		defer cancel()
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return StreamState{}, nil, err
	}
	listed, err := kv.StoredKeys(ctx, keys, state.LastSeq)
	if err != nil {
		return StreamState{}, nil, err
	}
	if len(listed) == 0 {
		return state, nil, nil
	}
	watched, err := kv.newestWatched(ctx, keys)
	if err != nil {
		return StreamState{}, nil, err
	}
	entries, err := heldInListOrder(listed, state.LastSeq, watched, func(key string) (nats.KeyValueEntry, error) {
		return kv.GetFromLeader(ctx, key)
	})
	if err != nil {
		return StreamState{}, nil, err
	}
	return state, entries, nil
}

func (kv KeyValue) newestWatched(ctx context.Context, keys string) (map[string]jetstream.KeyValueEntry, error) {
	watched := make(map[string]jetstream.KeyValueEntry)
	complete, err := kv.firstDelivery(ctx, keys, func(entry jetstream.KeyValueEntry) {
		watched[entry.Key()] = entry
	})
	if err != nil {
		return nil, err
	}
	if !complete {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("watch the keys %s of KV bucket %s: %w", keys, kv.Bucket(), err)
		}
		return nil, fmt.Errorf("watch the keys %s of KV bucket %s: the watch ended after %d keys, before it had delivered them all", keys, kv.Bucket(), len(watched))
	}
	return watched, nil
}

type watchedPut struct {
	jetstream.KeyValueEntry
}

func (e watchedPut) Operation() nats.KeyValueOp { return nats.KeyValuePut }

func heldInListOrder(listed []string, through uint64, watched map[string]jetstream.KeyValueEntry, read func(key string) (nats.KeyValueEntry, error)) ([]nats.KeyValueEntry, error) {
	var entries []nats.KeyValueEntry
	for _, key := range listed {
		if entry, ok := watched[key]; ok {
			if entry.Operation() == jetstream.KeyValuePut {
				entries = append(entries, watchedPut{entry})
				continue
			}
			if entry.Revision() <= through {
				continue
			}
		}
		entry, err := read(key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (kv KeyValue) StoredKeys(ctx context.Context, keys string, through uint64) ([]string, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = clock.WithShownTimeout(kv.owner.ownClock(), ctx, kv.owner.ownBucketReadTimeout())
		defer cancel()
	}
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
	var answer *nats.Msg
	if kv.owner != nil {
		answer, err = kv.owner.requestConfirmed(ctx, subject, request)
	} else {
		answer, err = RequestConfirmedOnConn(ctx, kv.streams.Conn(), subject, request)
	}
	if err != nil {
		return subjectsPage{}, err
	}
	return decodeSubjectsPage(answer.Data)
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
	checked := func(offset int) (subjectsPage, error) {
		page, err := read(offset)
		if err != nil {
			return subjectsPage{}, err
		}
		return page, current(page, through)
	}
	err := everySubject(checked, ErrIncompleteKeyList, func(subject string, _ uint64) error {
		key, ok := strings.CutPrefix(subject, prefix)
		if !ok {
			return fmt.Errorf("the stream listed subject %s, outside %s>", subject, prefix)
		}
		keys = append(keys, key)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

// A restore can preserve Created, and a later leader election can change it. Check both Created
// and the stream identity so pages from different stores cannot establish one key list.
func everySubject(read func(offset int) (subjectsPage, error), incomplete error, take func(subject string, count uint64) error) error {
	listed := map[string]struct{}{}
	var last string
	var created time.Time
	var id string
	for offset, back, asked := 0, 1, 0; ; asked++ {
		page, err := read(offset)
		if err != nil {
			return err
		}
		if asked == 0 {
			created, id = page.Created, page.id()
		} else if !page.Created.Equal(created) || page.id() != id {
			return fmt.Errorf("%w: the page at %d is of a stream created at %s with the identity %q, the first page of one created at %s with the identity %q",
				incomplete, offset, page.Created.Format(time.RFC3339Nano), page.id(), created.Format(time.RFC3339Nano), id)
		}
		subjects := slices.Sorted(maps.Keys(page.State.Subjects))
		if offset > 0 && (len(subjects) == 0 || subjects[0] > last) {
			offset = max(0, offset-back)
			back *= 2
			continue
		}
		for _, subject := range subjects {
			if _, again := listed[subject]; again {
				continue
			}
			listed[subject] = struct{}{}
			if err := take(subject, page.State.Subjects[subject]); err != nil {
				return err
			}
		}
		if offset+len(subjects) >= page.Total {
			return nil
		}
		if len(subjects) < 2 {
			return fmt.Errorf("%w: a page at %d of %d subjects listed %d", incomplete, offset, page.Total, len(subjects))
		}
		last = max(last, subjects[len(subjects)-1])
		offset, back = offset+len(subjects)-1, 1
	}
}

func current(page subjectsPage, through uint64) error {
	if err := answeredByLeader(page.Cluster); err != nil {
		return fmt.Errorf("%w: %w", ErrKeyListBehind, err)
	}
	if page.State.LastSeq < through {
		return fmt.Errorf("%w: the copy that answered has stored through sequence %d, the list was asked through %d",
			ErrKeyListBehind, page.State.LastSeq, through)
	}
	return nil
}
