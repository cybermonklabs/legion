package bus

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// repairStream is the stream of the repair bucket (ConsumerRepairsBucket), and repairSubjectPrefix
// the subject every key of it is written on, before the key.
const (
	repairStream        = "KV_" + ConsumerRepairsBucket
	repairSubjectPrefix = "$KV." + ConsumerRepairsBucket + "."
)

// repairBucketAge is the repair bucket's fixed age, far longer than any claim lives
// (repairTakeover), so no claim that still counts expires; a key expires only once its claim can
// count no more.
const repairBucketAge = time.Hour

// errRepairBucketMissing is a read or listing of the repair bucket that the server answered with
// "stream not found": the one answer that reads as no claims. A read no server answered says
// nothing of the bucket.
var errRepairBucketMissing = errors.New("bus: the repair bucket does not exist")

// errRepairConflict is a write of the repair bucket whose key's last sequence was no longer the
// revision the write expected: another write landed first.
var errRepairConflict = errors.New("bus: the repair claim changed since the revision the write expected")

// errRepairNoMessage is a stream message get that found no message for its request.
var errRepairNoMessage = errors.New("bus: no repair claim message")

// repairKey is the key of the claim under which session sessionID's consumer created at created
// is repaired: the session's id in unpadded base64url, which nats.go's key check admits for any
// session id and which holds no '.', then the creation time in Unix nanoseconds. The creation time
// names one consumer of the session's one fixed name, so a replacement, created later, is no
// claim's.
func repairKey(sessionID string, created time.Time) string {
	return repairSessionToken(sessionID) + "." + strconv.FormatInt(created.UnixNano(), 10)
}

// repairSessionToken is the first token of every claim key of session sessionID (repairKey).
func repairSessionToken(sessionID string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(sessionID))
}

// repairKeyCreated is the consumer creation time, in Unix nanoseconds, that key names
// (repairKey), and false for a key that names none.
func repairKeyCreated(key string) (int64, bool) {
	_, created, found := strings.Cut(key, ".")
	if !found {
		return 0, false
	}
	nanoseconds, err := strconv.ParseInt(created, 10, 64)
	return nanoseconds, err == nil
}

// repairClaim is the value of a claim's key. It holds no time: every wait on a claim is counted
// on the reading process's own clock (repairTakeover).
type repairClaim struct {
	// Holder names the consumerRepairs that wrote the claim, one per SessionConsumers, so a
	// restarted process is another holder.
	Holder string `json:"holder"`
	// Reserved is the name of the consumer whose delete the holder reserved, "" while it holds no
	// reservation.
	Reserved string `json:"reserved,omitempty"`
	// Done is set once the claim's repair has nothing left to do, and makes the claim count as none.
	Done bool `json:"done,omitempty"`
}

// repairEntry is one key of the repair bucket as the stream's leader holds it: its claim and the
// sequence its last message is stored at, the claim's revision. A key never written is no live
// claim at revision 0, and a key whose last message is a delete or purge marker is no live claim
// at that marker's revision.
type repairEntry struct {
	key      string
	revision uint64
	claim    repairClaim
	live     bool
}

// repairStore sends the calls of the repair bucket itself, on the client's confirmed requests, so
// a call the connection's grant refuses answers ErrPublishDenied at once: each read is a stream
// message get, which the stream's leader alone answers, so a member behind the newest writes
// cannot answer a claim as absent or a listing as short; and each write is a publish that expects
// the key's last sequence. nats.go's key-value calls send a direct get or open a consumer on the
// bucket's stream, which the repair bucket's grant holds neither of.
type repairStore struct{ client *Client }

// read reads key's claim from the stream's leader.
func (r repairStore) read(ctx context.Context, key string) (repairEntry, error) {
	message, err := r.message(ctx, struct {
		LastBySubject string `json:"last_by_subj"`
	}{repairSubjectPrefix + key})
	switch {
	case errors.Is(err, errRepairNoMessage):
		return repairEntry{key: key}, nil
	case err != nil:
		return repairEntry{}, fmt.Errorf("bus: read repair claim %s: %w", key, err)
	}
	return entryOfRepair(key, message)
}

// list reads every claim of session sessionID from the stream's leader, sorted by key: it walks
// the session's subjects from the stream's first sequence, one stream message get by next_by_subj
// at a time, each from the sequence after the last it was answered. A key written again during the
// walk is answered at its last revision the walk met.
func (r repairStore) list(ctx context.Context, sessionID string) ([]repairEntry, error) {
	filter := repairSubjectPrefix + repairSessionToken(sessionID) + ".>"
	held := map[string]repairEntry{}
	for seq := uint64(1); ; {
		message, err := r.message(ctx, struct {
			Seq           uint64 `json:"seq"`
			NextBySubject string `json:"next_by_subj"`
		}{seq, filter})
		if errors.Is(err, errRepairNoMessage) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("bus: list the repair claims of session %s: %w", sessionID, err)
		}
		key := strings.TrimPrefix(message.Subject, repairSubjectPrefix)
		entry, err := entryOfRepair(key, message)
		if err != nil {
			return nil, err
		}
		if entry.live {
			held[key] = entry
		} else {
			delete(held, key)
		}
		seq = message.Seq + 1
	}
	return slices.SortedFunc(maps.Values(held), func(a, b repairEntry) int { return cmp.Compare(a.key, b.key) }), nil
}

// write publishes claim on key if the key's last sequence is revision, 0 for a key never written,
// and answers the claim's new revision. A key whose last sequence moved is errRepairConflict.
func (r repairStore) write(ctx context.Context, key string, claim repairClaim, revision uint64) (uint64, error) {
	data, err := json.Marshal(claim)
	if err != nil {
		return 0, err
	}
	msg := &nats.Msg{Subject: repairSubjectPrefix + key, Header: nats.Header{}, Data: data}
	msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(revision, 10))
	reply, err := r.client.requestConfirmedMsg(ctx, msg)
	if err != nil {
		return 0, fmt.Errorf("bus: write repair claim %s: %w", key, err)
	}
	var ack struct {
		Seq   uint64              `json:"seq"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &ack); err != nil {
		return 0, fmt.Errorf("bus: read the acknowledgement of repair claim %s: %w", key, err)
	}
	switch {
	// A replicated stream answers a write that meets another in flight on the same key with
	// 10164, one copy a stale write with 10071: either is the claim changed under the write.
	case ack.Error != nil && (ack.Error.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence ||
		ack.Error.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant):
		return 0, fmt.Errorf("%w: %s is past revision %d (%w)", errRepairConflict, key, revision, ack.Error)
	case ack.Error != nil:
		return 0, fmt.Errorf("bus: write repair claim %s: %w", key, ack.Error)
	case ack.Seq == 0:
		return 0, fmt.Errorf("bus: the write of repair claim %s was acknowledged with no sequence", key)
	}
	return ack.Seq, nil
}

// createBucket makes the repair bucket where the server reports it missing, by a create only,
// never an update: a key-value bucket with an age of repairBucketAge, one value a key and the
// notification stream's copies, as nats.go's CreateKeyValue builds its stream
// (bucketStreamConfig). A bucket the server holds is used as it is, unless its age is shorter
// than repairBucketAge or it keeps more than one value a key, which a claim's takeover and its
// conditioned writes rest on; such a bucket, and a create or read the server refuses, is
// ErrRepairBucketUnwritable. A create that met another's, the name already in use, reads the
// bucket again and judges what it finds.
func (r repairStore) createBucket(ctx context.Context) error {
	held, found, err := r.bucketConfig(ctx)
	if err != nil {
		return err
	}
	if !found {
		err := r.createBucketStream(ctx)
		var refused *jetstream.APIError
		switch {
		case err == nil:
			return nil
		case errors.As(err, &refused) && refused.ErrorCode == jetstream.JSErrCodeStreamNameInUse:
			if held, found, err = r.bucketConfig(ctx); err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("bus: the create of %s answered %q and a second read still found none", repairStream, refused.Error())
			}
		case errors.As(err, &refused):
			return fmt.Errorf("%w: create %s: %w", ErrRepairBucketUnwritable, repairStream, err)
		default:
			return err
		}
	}
	if (held.MaxAge != 0 && held.MaxAge < repairBucketAge) || held.MaxMsgsPerSubject != 1 {
		return fmt.Errorf("%w: %s holds an age of %s and %d values a key, where a repair claim needs no age below %s and one value",
			ErrRepairBucketUnwritable, repairStream, held.MaxAge, held.MaxMsgsPerSubject, repairBucketAge)
	}
	return nil
}

// bucketConfig reads the repair bucket's stream configuration, and false where the server
// answers that the stream is not found.
func (r repairStore) bucketConfig(ctx context.Context) (nats.StreamConfig, bool, error) {
	var info struct {
		Config nats.StreamConfig   `json:"config"`
		Error  *jetstream.APIError `json:"error"`
	}
	if err := r.api(ctx, jsAPI("STREAM.INFO", repairStream), nil, &info); err != nil {
		return nats.StreamConfig{}, false, err
	}
	switch {
	case info.Error != nil && info.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound:
		return nats.StreamConfig{}, false, nil
	case info.Error != nil:
		return nats.StreamConfig{}, false, fmt.Errorf("bus: read %s: %w", repairStream, info.Error)
	}
	return info.Config, true, nil
}

// createBucketStream sends the repair bucket's stream create, at the notification stream's copies
// as its info reads them. The server's refusal is its *jetstream.APIError.
func (r repairStore) createBucketStream(ctx context.Context) error {
	var notifications struct {
		Config struct {
			Replicas int `json:"num_replicas"`
		} `json:"config"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := r.api(ctx, jsAPI("STREAM.INFO", Stream), nil, &notifications); err != nil {
		return err
	}
	if notifications.Error != nil {
		return fmt.Errorf("bus: read the copies of %s: %w", Stream, notifications.Error)
	}
	config, err := bucketStreamConfig(&nats.KeyValueConfig{
		Bucket:      ConsumerRepairsBucket,
		Description: "Envoy's claims on the repair of session consumers past the stream's end",
		History:     1,
		TTL:         repairBucketAge,
		Storage:     nats.FileStorage,
		Replicas:    notifications.Config.Replicas,
	}, r.client.Connection().ConnectedServerVersion())
	if err != nil {
		return err
	}
	var created struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := r.api(ctx, jsAPI("STREAM.CREATE", repairStream), config, &created); err != nil {
		return err
	}
	if created.Error != nil {
		return created.Error
	}
	return nil
}

// api sends request, JSON or nothing when nil, to a JetStream API subject and decodes the answer
// into response. A request the grant refuses is ErrRepairBucketUnwritable beside ErrPublishDenied.
func (r repairStore) api(ctx context.Context, subject string, request, response any) error {
	var data []byte
	if request != nil {
		var err error
		if data, err = json.Marshal(request); err != nil {
			return err
		}
	}
	reply, err := r.client.requestConfirmed(ctx, subject, data)
	if errors.Is(err, ErrPublishDenied) {
		return fmt.Errorf("%w: %w", ErrRepairBucketUnwritable, err)
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(reply.Data, response); err != nil {
		return fmt.Errorf("bus: read the answer of %s: %w", subject, err)
	}
	return nil
}

// repairMessage is the message a stream message get of the repair bucket answers.
type repairMessage struct {
	Subject string `json:"subject"`
	Seq     uint64 `json:"seq"`
	Header  []byte `json:"hdrs"`
	Data    []byte `json:"data"`
}

// message sends one stream message get of the repair bucket's stream, which only its leader
// answers. A request that finds no message is errRepairNoMessage, and the server's answer that the
// stream is not found errRepairBucketMissing.
func (r repairStore) message(ctx context.Context, request any) (repairMessage, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return repairMessage{}, err
	}
	reply, err := r.client.requestConfirmed(ctx, jsAPI("STREAM.MSG.GET", repairStream), data)
	if err != nil {
		return repairMessage{}, err
	}
	var response struct {
		Message *repairMessage      `json:"message"`
		Error   *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return repairMessage{}, fmt.Errorf("bus: read the answer of %s: %w", repairStream, err)
	}
	switch {
	case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
		return repairMessage{}, errRepairNoMessage
	case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound:
		return repairMessage{}, fmt.Errorf("%w (%w)", errRepairBucketMissing, response.Error)
	case response.Error != nil:
		return repairMessage{}, response.Error
	case response.Message == nil:
		return repairMessage{}, fmt.Errorf("bus: the answer of %s holds no message", repairStream)
	}
	return *response.Message, nil
}

// entryOfRepair is message, key's last message, as the entry a read answers.
func entryOfRepair(key string, message repairMessage) (repairEntry, error) {
	if len(message.Header) > 0 {
		header, err := nats.DecodeHeadersMsg(message.Header)
		if err != nil {
			return repairEntry{}, fmt.Errorf("bus: read the header of repair claim %s: %w", key, err)
		}
		if kvOperation(header) != nats.KeyValuePut {
			return repairEntry{key: key, revision: message.Seq}, nil
		}
	}
	var claim repairClaim
	if err := json.Unmarshal(message.Data, &claim); err != nil {
		return repairEntry{}, fmt.Errorf("bus: read repair claim %s at revision %d: %w", key, message.Seq, err)
	}
	return repairEntry{key: key, revision: message.Seq, claim: claim, live: true}, nil
}
