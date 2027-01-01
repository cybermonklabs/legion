package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

// ErrNoGoodValue says that every value which a bucket still has of a key is spoiled, and that a good one
// can have stood there before them.
var ErrNoGoodValue = errors.New("no value that the bucket still has of the key is good")

// ErrStreamAnswered is wrapped by an error of LastGood that came after the stream had answered its first question.
// The error keeps its own cause and text.
var ErrStreamAnswered = errors.New("the stream has answered")

type afterFirstAnswer struct{ error }

func (e afterFirstAnswer) Unwrap() error { return e.error }

func (e afterFirstAnswer) Is(target error) bool { return target == ErrStreamAnswered }

// LastGood reads the newest good value of key at the leader of its stream. It is for a bucket that keeps
// several values of a key because one can be spoiled: whoever may ask the server something can have the
// answer stored under any key, over the value that stood there. It needs the rights to ask STREAM.INFO and
// STREAM.MSG.GET of the stream, and it writes nothing.
//
// A value is good if good says so, and if a client surely wrote it (WrittenByClient) and named the revision
// that it replaces, as a create and an update do. So a plain put is never good, and neither is a delete
// marker: a key of such a bucket is deleted with DeleteThrough. The bucket must allow no roll-up, since one
// that the server stores drops good values unseen.
//
// newest is the revision that key has now, 0 for none. If it is not last.Revision, the newest value is
// spoiled, and a caller that may write puts last back with a write that expects newest. last is LeaderAbsent
// if key had no value before the spoiled ones. The error is ErrNoGoodValue if nobody can know that, and newest
// is given with it, for a caller that has the record from elsewhere. It is ErrUnreadableSubject if the leader
// lists a value that it does not return.
func (kv KeyValue) LastGood(ctx context.Context, key string, good func(LeaderEntry) bool) (last LeaderEntry, newest uint64, err error) {
	answered := false
	defer func() {
		if err != nil && answered {
			err = afterFirstAnswer{err}
		}
	}()
	isGood := func(e LeaderEntry) bool {
		answered = true
		return e.Kind == LeaderPut && good(e)
	}
	for range 2 {
		now, err := kv.valueFromLeader(ctx, key, 0)
		if err != nil && !LeaderReturnedNoMessage(err) || isGood(now) {
			return now, now.Revision, err
		}
		failed := LeaderFailedToRead(err)
		listed, most, err := kv.valuesListed(ctx, key)
		if err == nil && listed == 0 && failed {
			listed, most, err = kv.valuesListed(ctx, key)
		}
		if err != nil {
			return LeaderEntry{}, 0, err
		}
		last, newest = LeaderEntry{}, 0
		read := 0
		for ; read < listed; read++ {
			entry, err := kv.valueFromLeader(ctx, key, newest+1)
			if LeaderReturnedNoMessage(err) {
				break
			}
			if err != nil {
				return LeaderEntry{}, 0, err
			}
			newest = entry.Revision
			if isGood(entry) {
				last = entry
			}
		}
		switch {
		case read < listed:
		case last.Kind == LeaderAbsent && listed >= most:
			return LeaderEntry{}, newest, fmt.Errorf("key %s of KV bucket %s: %w", key, kv.Bucket(), ErrNoGoodValue)
		default:
			return last, newest, nil
		}
	}
	return LeaderEntry{}, 0, &UnreadableSubjectError{Stream: "KV_" + kv.Bucket(), Subject: subjectsPrefix(kv.Bucket()) + key}
}

func (kv KeyValue) valuesListed(ctx context.Context, key string) (listed, most int, err error) {
	ctx, cancel := kv.boundedRead(ctx)
	defer cancel()
	page, err := kv.subjectsPageAt(ctx, key, 0, anyPage)
	if err == nil {
		err = answeredByLeader(page.Cluster, page.Config.Replicas)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("list the values of key %s of KV bucket %s: %w", key, kv.Bucket(), err)
	}
	return int(page.State.Subjects[subjectsPrefix(kv.Bucket())+key]), int(page.Config.MaxMsgsPerSubject), nil
}

// valueFromLeader reads the first value of key from a revision on, or its newest value for 0.
func (kv KeyValue) valueFromLeader(ctx context.Context, key string, from uint64) (LeaderEntry, error) {
	subject := subjectsPrefix(kv.Bucket()) + key
	var ask any = struct {
		LastFor string `json:"last_by_subj"`
	}{subject}
	if from > 0 {
		ask = struct {
			Seq     uint64 `json:"seq"`
			NextFor string `json:"next_by_subj"`
		}{from, subject}
	}
	type stored struct {
		Subject  string `json:"subject"`
		Sequence uint64 `json:"seq"`
		Header   []byte `json:"hdrs"`
		Data     []byte `json:"data"`
	}
	ctx, cancel := kv.boundedRead(ctx)
	defer cancel()
	message, err := AskTwice(func() (stored, error) {
		var answer struct {
			Message stored `json:"message"`
		}
		if err := kv.askLeader(ctx, "STREAM.MSG.GET", key, ask, &answer); err != nil {
			return stored{}, err
		}
		if err := cmp.Or(RefuseOutside(subject, answer.Message.Subject), refuseBefore(from, answer.Message.Sequence)); err != nil {
			return stored{}, kv.leaderReadError(key, 0, err)
		}
		return answer.Message, nil
	})
	if err != nil {
		return LeaderEntry{}, err
	}
	_, replaces := ClientHeader(message.Header, nats.ExpectedLastSubjSeqHdr)
	if _, marks := ClientHeader(message.Header, kvOperationHeader); !replaces || marks {
		return LeaderEntry{Kind: LeaderServerWritten, Revision: message.Sequence}, nil
	}
	return LeaderEntry{Kind: LeaderPut, Revision: message.Sequence, Value: message.Data}, nil
}

func (kv KeyValue) askLeader(ctx context.Context, call, key string, ask, answer any) error {
	named := func(err error) error {
		return fmt.Errorf("%s for key %s of KV bucket %s: %w", call, key, kv.Bucket(), err)
	}
	request, err := json.Marshal(ask)
	if err != nil {
		return named(err)
	}
	reply, err := RequestConfirmedOnConn(ctx, kv.streams.Conn(), jsAPI(call, "KV_"+kv.Bucket()), request)
	if err != nil {
		return err
	}
	var refused struct {
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &refused); err != nil {
		return named(err)
	}
	if refused.Error != nil {
		eventline.APIErrorCode("KeyValue.askLeader", call, int(refused.Error.ErrorCode))
		return refused.Error
	}
	if err := json.Unmarshal(reply.Data, answer); err != nil {
		return named(err)
	}
	return nil
}

// DeleteThrough deletes the values of key up to a revision, in one step at the leader and without a marker.
// It says whether this call deleted the last one: a newer value stays, and somebody else can have been faster. It
// needs the right to ask STREAM.PURGE of the stream, beside those of LastGood.
func (kv KeyValue) DeleteThrough(ctx context.Context, key string, revision uint64) (bool, error) {
	if err := kv.deleteCheck(key); err != nil {
		return false, err
	}
	if !natsKeyValid(key) {
		return false, kvAnswer(key, nats.ErrInvalidKey)
	}
	purge := struct {
		Subject string `json:"filter"`
		Below   uint64 `json:"seq"`
	}{subjectsPrefix(kv.Bucket()) + key, revision + 1}
	var answer struct {
		Purged uint64 `json:"purged"`
	}
	if err := kv.askLeader(ctx, "STREAM.PURGE", key, purge, &answer); err != nil || answer.Purged == 0 {
		return false, err
	}
	left, _, err := kv.valuesListed(ctx, key)
	return err == nil && left == 0, err
}
