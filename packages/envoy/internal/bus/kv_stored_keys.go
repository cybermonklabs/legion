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

type subjectsPage struct {
	Error   *jetstream.APIError    `json:"error,omitempty"`
	Total   int                    `json:"total"`
	State   *jetstream.StreamState `json:"state,omitempty"`
	Config  jetstream.StreamConfig `json:"config"`
	Cluster *jetstream.ClusterInfo `json:"cluster,omitempty"`
}

const (
	// heldReadsAtOnce is how many keys a listing asks of the leader at one time.
	heldReadsAtOnce = 16
	// heldReadsWait bounds those reads, so that they leave the watches their time in the 10 seconds
	// that a listener gives a whole listing.
	heldReadsWait = 6 * time.Second
	// otherCopyTries and otherCopyWait bound the watches of a listing. The server picks a copy at random
	// for each, and one may be the leader's own. A watch ends early at a copy that reads the bucket's
	// newest message, and otherwise at its bound.
	otherCopyTries = 3
	otherCopyWait  = time.Second
)

// UnreadKeysError names the keys that a listing of a bucket's stream gave and that neither its leader
// nor another copy read. Copy is why the last copy was not asked to the end, if it was not.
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

// Held is what a bucket holds: the state of its stream as the listing began, and the live entries in the
// list's order. FromCopy is the revision, at another copy, of each key that the leader lists and cannot
// read. Such a key without an entry is deleted.
type Held struct {
	State    StreamState
	Entries  []nats.KeyValueEntry
	FromCopy map[string]uint64
}

// HeldEntries reads each key that the stream's leader lists under keys, and leaves out one whose newest
// message is a deletion. It reads from the leader. A key that the leader lists and cannot read is taken
// from another copy of the stream, if that copy is as new as the list (watchedThrough). An error after
// the listing comes with the entries read so far. It is an *UnreadKeysError where every other key was
// read.
func (kv KeyValue) HeldEntries(ctx context.Context, keys string) (Held, error) {
	ctx, cancel := kv.boundedRead(ctx)
	defer cancel()
	state, err := kv.ReadStreamState(ctx)
	eventline.APIError("KeyValue.HeldEntries", "STREAM.INFO", err)
	if err != nil {
		return Held{}, err
	}
	listed, err := kv.StoredKeys(ctx, keys, state.LastSeq)
	if err != nil {
		return Held{}, err
	}
	entries, unread, err := kv.readListed(ctx, listed)
	held := func() Held {
		return Held{State: state, Entries: slices.DeleteFunc(slices.Clone(entries), func(entry nats.KeyValueEntry) bool { return entry == nil })}
	}
	if err != nil || len(unread) == 0 {
		return held(), err
	}
	var copyErr error
	if !state.FromLeader {
		copyErr = ErrNotFromLeader
	}
	fromCopy := map[string]uint64{}
	for try := 0; try < otherCopyTries && state.FromLeader && len(unread) > 0 && ctx.Err() == nil; try++ {
		var watched map[string]jetstream.KeyValueEntry
		watched, copyErr = kv.watchedThrough(ctx, state.LastSeq)
		unread = slices.DeleteFunc(unread, func(i int) bool {
			entry, delivered := watched[listed[i]]
			if !delivered {
				return false
			}
			fromCopy[entry.Key()] = entry.Revision()
			if entry.Operation() == jetstream.KeyValuePut {
				entries[i] = watchedPut{entry}
			}
			return true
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

// readListed reads each listed key from the leader: the live entry in the key's place, and the places of
// the keys that the leader cannot read. Any other error ends the reads.
func (kv KeyValue) readListed(ctx context.Context, listed []string) (entries []nats.KeyValueEntry, unread []int, err error) {
	ctx, cancel := clock.WithShownTimeout(kv.owner.ownClock(), ctx, heldReadsWait)
	defer cancel()
	entries = make([]nats.KeyValueEntry, len(listed))
	missed := make([]bool, len(listed))
	reads, ctx := errgroup.WithContext(ctx)
	reads.SetLimit(heldReadsAtOnce)
	for i, key := range listed {
		reads.Go(func() error {
			entry, err := kv.GetListedFromLeader(ctx, key)
			switch {
			case err == nil:
				entries[i] = entry
			case errors.Is(err, nats.ErrKeyNotFound):
			case errors.Is(err, ErrUnreadableSubject):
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

type watchedPut struct {
	jetstream.KeyValueEntry
}

func (watchedPut) Operation() nats.KeyValueOp { return nats.KeyValuePut }

// watchedThrough is the newest entry of each key that one watch of the whole bucket delivers, or none
// where the watch delivers no revision at or past through, the leader's last sequence: its copy can be
// behind. A watch delivers in the order of the revisions, so once it delivers one at or past through, its
// copy holds every write up to through, and a key that it did not deliver by then is one that this copy
// cannot read either.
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
		log.Warn("the leader of a bucket's stream cannot read entries that it lists; another copy of the stream answers for them",
			slog.String("bucket", bucket), slog.Any("keys", slices.Sorted(maps.Keys(held.FromCopy))))
	case !needs && n.needed:
		log.Info("the leader of a bucket's stream reads every entry that it lists again", slog.String("bucket", bucket))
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
