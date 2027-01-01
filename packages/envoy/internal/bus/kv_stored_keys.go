package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
)

var ErrIncompleteKeyList = errors.New("the bucket's key list did not add up to one list")

var ErrKeyListBehind = errors.New("the bucket's key list came from a copy of its stream that is not its leader, or is behind the sequence asked for")

var (
	errStreamWritten   = errors.New("the bucket's stream was written to after the state that the copy reached")
	errStreamMadeAgain = errors.New("the bucket's stream is another one than the one that was listed, or an earlier leader answered for it")
)

type subjectsPage struct {
	Type    string                 `json:"type"`
	Error   *jetstream.APIError    `json:"error,omitempty"`
	Total   int                    `json:"total"`
	State   *jetstream.StreamState `json:"state,omitempty"`
	Config  jetstream.StreamConfig `json:"config"`
	Cluster *jetstream.ClusterInfo `json:"cluster,omitempty"`
	Created time.Time              `json:"created"`
	At      time.Time              `json:"ts"`
}

const (
	heldReadsAtOnce = 16
	heldReadsWait   = 6 * time.Second
	otherCopyTries  = 3
	otherCopyWait   = time.Second
)

// UnreadKeysError names the keys that a listing of a bucket's stream gave and that neither its leader
// nor another copy read. Copy is why the last copy does not count. It is nil where that copy is behind, or
// counts and cannot read the keys either.
type UnreadKeysError struct {
	Bucket string
	Keys   []string
	Copy   error
}

func (e *UnreadKeysError) Error() string {
	said := fmt.Sprintf("KV bucket %s: %v: %s", e.Bucket, ErrUnreadableSubject, strings.Join(e.Keys, ", "))
	if e.Copy != nil {
		said += "; another copy was not read: " + e.Copy.Error()
	}
	return said
}

func (e *UnreadKeysError) Is(target error) bool { return target == ErrUnreadableSubject }

// Held is what a bucket holds: the leader's state that the listing started from, and the live entries in the
// list's order. A deletion that the NATS server wrote deletes nothing, so it is among them, with its operation.
// Deleted is the revision of each listed key whose newest message is any other deletion. FromCopy names the
// keys that the leader lists and did not give, and that another copy of the stream gave. Another copy gives no
// headers, so there each deletion counts.
type Held struct {
	State    StreamState
	Entries  []nats.KeyValueEntry
	Deleted  map[string]uint64
	FromCopy []string

	deletionBlocks map[string][]byte
}

// HeldEntries is HeldEntriesFrom the state that the stream's leader gives now.
func (kv KeyValue) HeldEntries(ctx context.Context, keys string) (Held, error) {
	ctx, cancel := kv.boundedRead(ctx)
	defer cancel()
	state, err := kv.ReadLeadersState(ctx)
	if err != nil {
		return Held{}, err
	}
	return kv.HeldEntriesFrom(ctx, keys, state)
}

// HeldEntriesFrom reads each key that the stream's leader lists under keys. The list has to reach the last
// sequence of state, which the caller has from the leader. It reads each key from the leader. A key that the
// leader lists and does not give is taken from another copy of the stream. A watch delivers in the order of
// the revisions, so a copy that delivers the leader's last sequence holds each write up to it. A copy counts
// only where it did, and where the leader's state after the watch shows that nothing was written meanwhile: a
// write removes the entry that it replaces, and a copy that catches up can lose that entry before the watch
// comes to it. An error after the listing comes with the entries read so far. It is an *UnreadKeysError where
// every other key was read. The caller's state shows that the bucket is there, so no error says that it is
// missing (BucketMissing).
func (kv KeyValue) HeldEntriesFrom(ctx context.Context, keys string, state StreamState) (Held, error) {
	ctx, cancel := kv.boundedRead(ctx)
	defer cancel()
	listed, err := kv.StoredKeys(ctx, keys, state.LastSeq)
	if err != nil {
		return Held{}, afterState(err)
	}
	entries, unread, err := kv.readListed(ctx, listed)
	held := func() Held {
		answer := Held{State: state, Deleted: map[string]uint64{}, deletionBlocks: map[string][]byte{}}
		for _, entry := range entries {
			switch {
			case entry == nil:
			case entry.Operation() == nats.KeyValuePut, isServerWritten(entry):
				answer.Entries = append(answer.Entries, entry)
			default:
				answer.Deleted[entry.Key()] = entry.Revision()
				if block, given := leaderBlock(entry); given {
					answer.deletionBlocks[entry.Key()] = block
				}
			}
		}
		return answer
	}
	if err != nil || len(unread) == 0 {
		return held(), afterState(err)
	}
	var fromCopy []string
	var copyErr error
	before := state
	for try := 0; try < otherCopyTries && len(unread) > 0 && ctx.Err() == nil; try++ {
		var watched map[string]jetstream.KeyValueEntry
		if watched, copyErr = kv.watchedThrough(ctx, before.LastSeq); watched == nil {
			continue
		}
		after, err := kv.ReadLeadersState(ctx)
		if err == nil {
			err = unwritten(before, after)
		}
		if errors.Is(err, errStreamWritten) {
			before = after
		}
		if copyErr = err; err != nil {
			continue
		}
		unread = slices.DeleteFunc(unread, func(i int) bool {
			entry, delivered := watched[listed[i]]
			if delivered {
				entries[i], fromCopy = watchedEntry{entry}, append(fromCopy, listed[i])
			}
			return delivered
		})
	}
	answer := held()
	answer.FromCopy = fromCopy
	if len(unread) == 0 {
		return answer, nil
	}
	left := &UnreadKeysError{Bucket: kv.Bucket(), Copy: copyErr}
	for _, i := range unread {
		left.Keys = append(left.Keys, listed[i])
	}
	if err := ctx.Err(); err != nil {
		return answer, fmt.Errorf("%w: %w", left, err)
	}
	return answer, left
}

func unwritten(before, after StreamState) error {
	switch {
	case !after.Created.Equal(before.Created) || after.LastSeq < before.LastSeq:
		return errStreamMadeAgain
	case !after.Unchanged(before):
		return errStreamWritten
	}
	return nil
}

func afterState(err error) error {
	if BucketMissing(err) {
		return errors.New(err.Error())
	}
	return err
}

func (kv KeyValue) readListed(ctx context.Context, listed []string) (entries []nats.KeyValueEntry, unread []int, err error) {
	ctx, cancel := clock.WithShownTimeout(kv.owner.ownClock(), ShareLeaderAsks(ctx), heldReadsWait)
	defer cancel()
	entries = make([]nats.KeyValueEntry, len(listed))
	missed := make([]bool, len(listed))
	reads, ctx := errgroup.WithContext(ctx)
	reads.SetLimit(heldReadsAtOnce)
	for i, key := range listed {
		reads.Go(func() error {
			entry, err := kv.newestListed(ctx, key)
			switch {
			case err == nil:
				entries[i] = entry
			case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, ErrUnreadableSubject), errors.Is(err, ErrNoLeaderAnswered), notTheLeaders(err):
				missed[i] = true
			default:
				return fmt.Errorf("read %s of KV bucket %s from its stream's leader: %w", key, kv.Bucket(), err)
			}
			return nil
		})
	}
	err = reads.Wait()
	for i, miss := range missed {
		if miss {
			unread = append(unread, i)
		}
	}
	return entries, unread, err
}

type watchedEntry struct {
	jetstream.KeyValueEntry
}

func (e watchedEntry) Operation() nats.KeyValueOp {
	return nats.KeyValueOp(e.KeyValueEntry.Operation())
}

func (kv KeyValue) watchedThrough(ctx context.Context, through uint64) (map[string]jetstream.KeyValueEntry, error) {
	ctx, cancel := clock.WithShownTimeout(kv.owner.ownClock(), ctx, otherCopyWait)
	defer cancel()
	watched, reached := map[string]jetstream.KeyValueEntry{}, false
	_, err := kv.firstDelivery(ctx, ">", func(entry jetstream.KeyValueEntry) {
		watched[entry.Key()] = entry
		if entry.Revision() >= through {
			reached = true
			cancel()
		}
	})
	if err != nil || !reached {
		return nil, err
	}
	return watched, nil
}

// CopyNote says in the log when the listings of a bucket start to need another copy of its stream than
// the leader's, and when they no longer do.
type CopyNote struct{ needed bool }

// Listed notes one listing that read every key.
func (n *CopyNote) Listed(log *slog.Logger, bucket string, held Held) {
	needs := len(held.FromCopy) > 0
	switch {
	case needs && !n.needed:
		log.Warn("the leader of a bucket's stream did not give the entries of keys that it lists; another copy of the stream gave them",
			slog.String("bucket", bucket), slog.Any("keys", slices.Sorted(slices.Values(held.FromCopy))))
	case !needs && n.needed:
		log.Info("the leader of a bucket's stream gives the entry of every key that it lists again", slog.String("bucket", bucket))
	}
	n.needed = needs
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
		return kv.subjectsPageAt(ctx, keys, offset, anyPage)
	})
	if err != nil {
		return nil, fmt.Errorf("list the keys %s of KV bucket %s from its stream: %w", keys, kv.Bucket(), err)
	}
	return listed, nil
}

// AllStoredKeys lists every key of the bucket, as StoredKeys does. It takes no page that counts fewer subjects than the
// stream holds by the same answer (ErrOtherAnswer), and asks once more for such a page.
func (kv KeyValue) AllStoredKeys(ctx context.Context) ([]string, error) {
	ctx, cancel := kv.boundedRead(ctx)
	defer cancel()
	listed, err := storedKeys(subjectsPrefix(kv.Bucket()), 0, func(offset int) (subjectsPage, error) {
		return kv.subjectsPageAt(ctx, ">", offset, func(page subjectsPage) error {
			return RefusePartOf(uint64(page.Total), page.State.NumSubjects)
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list the keys of KV bucket %s from its stream: %w", kv.Bucket(), err)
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

func anyPage(subjectsPage) error { return nil }

func (kv KeyValue) subjectsPageAt(ctx context.Context, keys string, offset int, judge func(subjectsPage) error) (subjectsPage, error) {
	subject, request, err := subjectsRequest(kv.Bucket(), keys, offset)
	if err != nil {
		return subjectsPage{}, err
	}
	return askLeader(ctx, kv.owner, func(page subjectsPage, err error) bool {
		return err == nil && answeredByLeader(page.Cluster, page.Config.Replicas) == nil || err != nil && !notTheLeaders(err)
	}, func(ctx context.Context) (subjectsPage, error) {
		return AskTwice(func() (subjectsPage, error) {
			answer, err := kv.requestStream(ctx, subject, request)
			if err != nil {
				return subjectsPage{}, err
			}
			page, err := decodeSubjectsPage(answer.Data, "KV_"+kv.Bucket())
			eventline.APIError("KeyValue.subjectsPageAt", "STREAM.INFO", err)
			if err != nil || answeredByLeader(page.Cluster, page.Config.Replicas) != nil {
				return page, err
			}
			if err := RefuseCrossed(subjectsPrefix(kv.Bucket())+keys, slices.Collect(maps.Keys(page.State.Subjects))...); err != nil {
				return page, err
			}
			return page, judge(page)
		})
	})
}

func (kv KeyValue) requestStream(ctx context.Context, subject string, request []byte) (*nats.Msg, error) {
	if kv.owner != nil {
		return kv.owner.requestConfirmed(ctx, subject, request)
	}
	return RequestConfirmedOnConn(ctx, kv.streams.Conn(), subject, request)
}

func decodeSubjectsPage(data []byte, stream string) (subjectsPage, error) {
	var page subjectsPage
	if err := json.Unmarshal(data, &page); err != nil {
		return subjectsPage{}, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if page.Type != "io.nats.jetstream.api.v1.stream_info_response" || page.Error == nil && page.Config.Name != stream {
		return subjectsPage{}, fmt.Errorf("%w: the question for stream %s was answered with %q of %q", ErrOtherAnswer, stream, page.Type, page.Config.Name)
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
