package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
)

// ErrNoGoodValue says that every value which a bucket still has of a key is spoiled, and that a good one
// can have stood there before them.
var ErrNoGoodValue = errors.New("no value that the bucket still has of the key is good")

// KeptValue is a value of a key that a bucket still has, and its revision, 0 for none.
type KeptValue struct {
	Value    []byte
	Revision uint64
}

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
// spoiled, and a caller that may write puts last back with a write that expects newest. last is empty, with
// the revision 0, if key had no value before the spoiled ones. The error is ErrNoGoodValue if nobody can know
// that, and ErrUnreadableSubject if the leader lists a value that it does not return.
func (kv KeyValue) LastGood(ctx context.Context, key string, good func(value []byte) bool) (last KeptValue, newest uint64, err error) {
	for range 2 {
		now, replaces, err := kv.valueFromLeader(ctx, key, 0)
		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			return KeptValue{}, 0, err
		}
		if replaces && good(now.Value) {
			return now, now.Revision, nil
		}
		listed, most, err := kv.valuesListed(ctx, key)
		if err != nil {
			return KeptValue{}, 0, err
		}
		last, newest = KeptValue{}, 0
		read := 0
		for ; read < listed; read++ {
			value, replaces, err := kv.valueFromLeader(ctx, key, newest+1)
			if errors.Is(err, nats.ErrMsgNotFound) {
				break
			}
			if err != nil {
				return KeptValue{}, 0, err
			}
			newest = value.Revision
			if replaces && good(value.Value) {
				last = value
			}
		}
		switch {
		case read < listed:
		case last.Revision == 0 && listed >= most:
			return KeptValue{}, 0, fmt.Errorf("key %s of KV bucket %s: %w", key, kv.Bucket(), ErrNoGoodValue)
		default:
			return last, newest, nil
		}
	}
	return KeptValue{}, 0, &UnreadableSubjectError{Stream: "KV_" + kv.Bucket(), Subject: subjectsPrefix(kv.Bucket()) + key}
}

func (kv KeyValue) valuesListed(ctx context.Context, key string) (listed, most int, err error) {
	page, err := kv.subjectsPageAt(ctx, key, 0)
	if err == nil {
		err = answeredByLeader(page.Cluster)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("list the values of key %s of KV bucket %s: %w", key, kv.Bucket(), err)
	}
	return int(page.State.Subjects[subjectsPrefix(kv.Bucket())+key]), int(page.Config.MaxMsgsPerSubject), nil
}

// valueFromLeader reads the first value of key from a revision on, or its newest value for 0. replaces says that
// a client surely wrote it over the revision that it names.
func (kv KeyValue) valueFromLeader(ctx context.Context, key string, from uint64) (value KeptValue, replaces bool, err error) {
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
	for range 2 {
		var stored struct {
			Message struct {
				Subject  string `json:"subject"`
				Sequence uint64 `json:"seq"`
				Header   []byte `json:"hdrs"`
				Data     []byte `json:"data"`
			} `json:"message"`
		}
		if err := kv.askLeader(ctx, "STREAM.MSG.GET", key, ask, &stored); err != nil {
			return KeptValue{}, false, err
		}
		message := stored.Message
		if message.Subject != subject {
			continue
		}
		_, named := ClientHeader(message.Header, nats.ExpectedLastSubjSeqHdr)
		_, marks := ClientHeader(message.Header, kvOperationHeader)
		return KeptValue{message.Data, message.Sequence}, named && !marks, nil
	}
	return KeptValue{}, false, fmt.Errorf("read a value of key %s of KV bucket %s: %w", key, kv.Bucket(), ErrOtherSubject)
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
