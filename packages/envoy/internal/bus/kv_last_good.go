package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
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
// marker: a key of such a bucket is deleted with DeleteThrough or DeleteEach. The bucket must allow no roll-up, since one
// that the server stores drops good values unseen.
//
// newest is the revision that key has now, 0 for none. If it is not last.Revision, the newest value is
// spoiled, and a caller that may write puts last back with a write that expects newest. last is empty, with
// the revision 0, if key had no value before the spoiled ones. The error is ErrNoGoodValue if nobody can know
// that, with newest beside it, and ErrUnreadableSubject if the leader lists a value that it does not return.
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
			return KeptValue{}, newest, fmt.Errorf("key %s of KV bucket %s: %w", key, kv.Bucket(), ErrNoGoodValue)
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
		message, err := kv.messageFromLeader(ctx, key, ask)
		if err != nil {
			return KeptValue{}, false, err
		}
		if message.Subject != subject {
			continue
		}
		_, named := ClientHeader(message.Header, nats.ExpectedLastSubjSeqHdr)
		_, marks := ClientHeader(message.Header, kvOperationHeader)
		return KeptValue{message.Data, message.Sequence}, named && !marks, nil
	}
	return KeptValue{}, false, fmt.Errorf("read a value of key %s of KV bucket %s: %w", key, kv.Bucket(), ErrOtherSubject)
}

type storedMessage struct {
	Subject  string `json:"subject"`
	Sequence uint64 `json:"seq"`
	Header   []byte `json:"hdrs"`
	Data     []byte `json:"data"`
}

func (kv KeyValue) messageFromLeader(ctx context.Context, key string, ask any) (storedMessage, error) {
	var stored struct {
		Message storedMessage `json:"message"`
	}
	err := kv.askLeader(ctx, "STREAM.MSG.GET", key, ask, &stored)
	return stored.Message, err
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

// DeleteEach does what DeleteThrough does, and deletes each value by its number, the oldest first. For a purge of
// one key the server can have to read the whole stream, and it answers nothing else meanwhile. It finds a number at
// once, and each value names the one that it replaced. The value at revision goes last, and only if the leader
// counts no other: a value below it would stand again. If there is another one, which no value names or that is
// newer, DeleteThrough does the rest.
//
// It needs the right to ask STREAM.MSG.DELETE of the stream, beside those of DeleteThrough.
func (kv KeyValue) DeleteEach(ctx context.Context, key string, revision uint64) (bool, error) {
	if err := kv.deleteCheck(key); err != nil {
		return false, err
	}
	if !natsKeyValid(key) {
		return false, kvAnswer(key, nats.ErrInvalidKey)
	}
	values, err := kv.valuesDownFrom(ctx, key, revision)
	if err != nil || len(values) == 0 {
		return false, err
	}
	for _, older := range slices.Backward(values[1:]) {
		if _, err := kv.deleteValue(ctx, key, older); err != nil {
			return false, err
		}
	}
	left, _, err := kv.valuesListed(ctx, key)
	if err != nil {
		return false, err
	}
	if left != 1 {
		return kv.DeleteThrough(ctx, key, revision)
	}
	if deleted, err := kv.deleteValue(ctx, key, revision); err != nil || !deleted {
		return false, err
	}
	left, _, err = kv.valuesListed(ctx, key)
	return err == nil && left == 0, err
}

// MakeRoom deletes the oldest value of key if the bucket has as many as it keeps, so that the server has not to
// look for it when the next one is written. newest is the revision that this write will name. It has to be a good
// value: under a spoiled one the oldest can be the only good one. If a value names none that it replaced, nothing is
// deleted. It needs the right to ask STREAM.MSG.DELETE of the stream.
func (kv KeyValue) MakeRoom(ctx context.Context, key string, newest uint64, keeps int) error {
	values, err := kv.valuesDownFrom(ctx, key, newest)
	if err != nil || len(values) < keeps {
		return err
	}
	_, err = kv.deleteValue(ctx, key, values[len(values)-1])
	return err
}

// valuesDownFrom gives the revisions of the values from revision to the oldest that is reached by the revision that
// each one names. A number under which another key's value stands, as in a stream that was copied, ends it.
func (kv KeyValue) valuesDownFrom(ctx context.Context, key string, revision uint64) ([]uint64, error) {
	var values []uint64
	for revision > 0 {
		replaced, found, err := kv.valueAt(ctx, key, revision)
		if err != nil {
			return nil, err
		}
		if !found {
			break
		}
		values = append(values, revision)
		if replaced >= revision {
			break
		}
		revision = replaced
	}
	return values, nil
}

func (kv KeyValue) valueAt(ctx context.Context, key string, revision uint64) (replaced uint64, found bool, err error) {
	message, err := kv.messageFromLeader(ctx, key, struct {
		Seq uint64 `json:"seq"`
	}{revision})
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, false, nil
	}
	if err != nil || message.Subject != subjectsPrefix(kv.Bucket())+key || message.Sequence != revision {
		return 0, false, err
	}
	if named, ok := ClientHeader(message.Header, nats.ExpectedLastSubjSeqHdr); ok {
		replaced, _ = strconv.ParseUint(named, 10, 64)
	}
	return replaced, true, nil
}

func (kv KeyValue) deleteValue(ctx context.Context, key string, revision uint64) (bool, error) {
	var answer struct {
		Success bool `json:"success"`
	}
	err := kv.askLeader(ctx, "STREAM.MSG.DELETE", key, struct {
		Seq     uint64 `json:"seq"`
		NoErase bool   `json:"no_erase"`
	}{revision, true}, &answer)
	if refused := (*nats.APIError)(nil); err == nil && answer.Success || err != nil && !errors.As(err, &refused) {
		return answer.Success, err
	}
	_, stands, readErr := kv.valueAt(ctx, key, revision)
	switch {
	case readErr != nil:
		return false, readErr
	case !stands:
		return false, nil
	case err == nil:
		err = fmt.Errorf("STREAM.MSG.DELETE for key %s of KV bucket %s: the value at %d still stands", key, kv.Bucket(), revision)
	}
	return false, err
}
