package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// ErrNoGoodValue says that every value which a bucket still has of a key is spoiled, and that a good one
// can have stood there before them.
var ErrNoGoodValue = errors.New("no value that the bucket still has of the key is good")

// LastGood reads the newest good value of key at the leader of its stream. It is for a bucket that keeps
// several values of a key because one can be spoiled: whoever may ask the server something can have the
// answer stored under any key, over the value that stood there. It needs the rights to ask STREAM.INFO and
// STREAM.MSG.GET of the stream, and it writes nothing.
//
// A value is good if good says so, and a delete marker is good. What the server's answer to a direct get
// stored never is, since it can be a copy of a good value or of a marker.
//
// newest is the revision that key has now, 0 for none. If it is not last.Revision, the newest value is
// spoiled, and a caller that may write puts last back with a write that expects newest. last is LeaderAbsent
// if key had no value before the spoiled ones. The error is ErrNoGoodValue if nobody can know that, and
// ErrUnreadableSubject if the leader lists a value that it does not return.
func (kv KeyValue) LastGood(ctx context.Context, key string, good func(value []byte) bool) (last LeaderEntry, newest uint64, err error) {
	isGood := func(e LeaderEntry) bool {
		return !serverWroteHeaders(e.Header) && (e.Kind == LeaderMarker || e.Kind == LeaderPut && good(e.Value))
	}
	for range 2 {
		now, err := kv.ReadFromLeader(ctx, key)
		if err != nil || isGood(now) {
			return now, now.Revision, err
		}
		listed, most, err := kv.valuesListed(ctx, key)
		if err != nil {
			return LeaderEntry{}, 0, err
		}
		last, newest = LeaderEntry{}, 0
		read, dropped := 0, listed >= most
		for ; read < listed; read++ {
			entry, err := kv.nextFromLeader(ctx, key, newest+1)
			if errors.Is(err, nats.ErrMsgNotFound) {
				break
			}
			if err != nil {
				return LeaderEntry{}, 0, err
			}
			newest = entry.Revision
			if isGood(entry) {
				last = entry
			}
			// The server's answer keeps the headers of the message that it copies, so it can roll up.
			dropped = dropped || entry.Header.Get(nats.MsgRollup) != ""
		}
		switch {
		case read < listed:
		case last.Kind == LeaderAbsent && dropped:
			return LeaderEntry{}, 0, fmt.Errorf("key %s of KV bucket %s: %w", key, kv.Bucket(), ErrNoGoodValue)
		default:
			return last, newest, nil
		}
	}
	return LeaderEntry{}, 0, &UnreadableSubjectError{Stream: "KV_" + kv.Bucket(), Subject: subjectsPrefix(kv.Bucket()) + key}
}

func (kv KeyValue) valuesListed(ctx context.Context, key string) (listed, most int, err error) {
	subject, request, err := subjectsRequest(kv.Bucket(), key, 0)
	if err != nil {
		return 0, 0, err
	}
	reply, err := RequestConfirmedOnConn(ctx, kv.streams.Conn(), subject, request)
	if err != nil {
		return 0, 0, err
	}
	page, err := decodeSubjectsPage(reply.Data)
	if err == nil {
		err = answeredByLeader(page.Cluster)
	}
	var stream struct {
		Config jetstream.StreamConfig `json:"config"`
	}
	if err == nil {
		err = json.Unmarshal(reply.Data, &stream)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("list the values of key %s of KV bucket %s: %w", key, kv.Bucket(), err)
	}
	return int(page.State.Subjects[subjectsPrefix(kv.Bucket())+key]), int(stream.Config.MaxMsgsPerSubject), nil
}

func (kv KeyValue) nextFromLeader(ctx context.Context, key string, from uint64) (LeaderEntry, error) {
	request, err := json.Marshal(struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{from, subjectsPrefix(kv.Bucket()) + key})
	if err != nil {
		return LeaderEntry{}, err
	}
	reply, err := RequestConfirmedOnConn(ctx, kv.streams.Conn(), jsAPI("STREAM.MSG.GET", "KV_"+kv.Bucket()), request)
	if err != nil {
		return LeaderEntry{}, err
	}
	var answer struct {
		Error   *nats.APIError `json:"error"`
		Message struct {
			Sequence uint64 `json:"seq"`
			Header   []byte `json:"hdrs"`
			Data     []byte `json:"data"`
		} `json:"message"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return LeaderEntry{}, fmt.Errorf("read a value of key %s of KV bucket %s: %w", key, kv.Bucket(), err)
	}
	if answer.Error != nil {
		return LeaderEntry{}, answer.Error
	}
	entry := LeaderEntry{Kind: LeaderPut, Revision: answer.Message.Sequence, Value: answer.Message.Data}
	if len(answer.Message.Header) > 0 {
		if entry.Header, err = nats.DecodeHeadersMsg(answer.Message.Header); err != nil {
			return LeaderEntry{}, fmt.Errorf("read the headers of key %s of KV bucket %s: %w", key, kv.Bucket(), err)
		}
	}
	if kvOperation(entry.Header) != nats.KeyValuePut {
		entry.Kind, entry.Value = LeaderMarker, nil
	}
	return entry, nil
}

// PurgeWithin deletes key with all its older values, if last is still its newest revision, 0 for a key that
// has none. Its marker goes after life, and no older value comes back then, as one would after a plain
// delete. The stream has to allow roll-ups and message TTLs.
func (kv KeyValue) PurgeWithin(ctx context.Context, key string, last uint64, life time.Duration) error {
	if err := kv.deleteCheck(key); err != nil {
		return err
	}
	if !natsKeyValid(key) {
		return kvAnswer(key, nats.ErrInvalidKey)
	}
	purge := nats.NewMsg(subjectsPrefix(kv.Bucket()) + key)
	purge.Header.Set(kvOperationHeader, kvPurgeMarker)
	purge.Header.Set(nats.MsgRollup, nats.MsgRollupSubject)
	purge.Header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(last, 10))
	purge.Header.Set(nats.MsgTTLHdr, life.String())
	_, err := writtenWithin(kv, ctx, key, func(sends context.Context) (*jetstream.PubAck, error) {
		return watchedOn(sends, kv.owner, kv.Conn(), func() (*jetstream.PubAck, error) { return kv.streams.PublishMsg(sends, purge) })
	})
	return kvAnswer(key, mapKVRevisionMismatch(legacyAnswer(err)))
}
