// The marked write path of a KeyValue: a handle marked with a writer (MarkedBy) sends each write
// it makes as a JetStream publish of its own that carries the writer's mark, so a reader of the
// bucket's stream tells that writer's changes from every other writer's.

package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
)

// WriterHeader is the header each write of a marked handle carries, naming its writer
// (WriterMark). No nats.go write sends it, and nats-server stores it with the message as it stores
// every header a publish sends, so a read of the bucket's stream reads it back from each message
// the writer stored: a put, a delete marker or a purge marker.
const WriterHeader = "Envoy-Writer"

// WriterMark is the writer a marked handle names in WriterHeader on each write it makes
// (MarkedBy). The zero WriterMark marks nothing: MarkedBy with it is the handle unmarked. The two
// marks this module writes are IntakeProcessorMark and DispatchFallbackMark.
type WriterMark struct{ writer string }

// IntakeProcessorMark is the intake processor's mark, `Envoy-Writer: intake-processor`: the
// hand-over's reader counts each change of envoy_ci_state and envoy_webhook_redelivery whose
// message carries neither this mark nor DispatchFallbackMark as a change of a writer that runs a
// CI loop it should not.
var IntakeProcessorMark = WriterMark{writer: "intake-processor"}

// DispatchFallbackMark is the mark of a Dispatch replica under DISPATCH_CI_LOOPS=intake,
// `Envoy-Writer: dispatch-fallback`, on each write and delete of envoy_ci_state it makes for a
// repository the processor does not cover: the hand-over's reader counts no change that carries
// it, a fallback write delayed past the moment coverage began among them.
var DispatchFallbackMark = WriterMark{writer: "dispatch-fallback"}

// String is the mark as WriterHeader carries it, and "" for the zero WriterMark.
func (m WriterMark) String() string { return m.writer }

// ErrUnmarkable is the ErrRefused of a write a marked handle cannot send with its mark: a Delete
// or a Purge given a nats.DeleteOpt, or a DeleteWithin given a jetstream.KVDeleteOpt. Each option's
// one method is unexported, so this package cannot read the revision it names, and a write sent
// without it would be another write than the one its caller asked for; a write sent through
// nats.go's own Delete would carry no mark. So it is refused before anything is sent, and a delete
// at a revision is DeleteExact, DeleteExactWithin or DeleteAt.
var ErrUnmarkable error = refusal("not a write a marked handle can mark")

// ErrNoRevision is the ErrRefused of a DeleteExact at revision 0, which names no message to
// delete: nats.go reads a delete at revision 0 as one with no fence at all (nats.LastRevision sets
// no expected sequence for it), a delete of whatever the key holds.
var ErrNoRevision error = refusal("no revision to delete at")

// MarkedBy is kv with each write it makes marked by mark: each write and delete that Put,
// PutString, Create, Update, Delete, DeleteExact, DeleteAt, DeleteAtRead, Purge and the calls
// under a context, CreateWithin, UpdateWithin, PutWithin, DeleteWithin and DeleteExactWithin,
// send is one publish to `$KV.<bucket>.<key>` (keySubjects) through the handle's jetstream context
// (streams) with the header WriterHeader set to mark, KV-Operation DEL or PURGE for a delete or a
// purge marker (and Nats-Rollup sub for a purge, as nats.go's Purge sends it), and
// Nats-Expected-Last-Subject-Sequence wherever the call names a revision: Create's 0 and the
// marker's revision after it, Update's last, DeleteExact's revision, and DeleteAt's, its
// recovery's stored sequence included (fence). Every read is the handle's own, unchanged. A Delete
// or Purge given a nats.DeleteOpt, and a DeleteWithin given a jetstream.KVDeleteOpt, is refused
// (ErrUnmarkable), since its revision cannot be read, so no write leaves a marked handle unmarked;
// and the handle offers no PurgeDeletes, nor any other call that removes a message and stores none
// in its place. Legacy, WatchHandle and Streams answer nil on a marked handle, so no caller reaches
// an unmarked write through one; a test that plants a fault in a marked handle builds the handle
// from an unmarked one's parts (NewKeyValue) and marks that.
//
// A marked write keeps what the same write answers unmarked: the key and size refusals made before
// anything is sent (check, write, tooLarge), the server's refusal of the publish named once it is
// left unanswered (refusedAfterOn), a send while nats.go reconnects named ErrReconnecting
// (kvAnswer), and nats.go's own errors (legacyPublishAnswer), a conflict among them: a write at a
// revision that is no longer the key's newest is refused and returned to its caller unchanged,
// with no read and no second write of its own (IsCASConflict). The two reads after a conflict are
// the ones the unmarked handle makes too: Create's read of a marker, which is nats.go's own, and
// DeleteAt's leader read of a message the server wrote, which is its recovery. The publish waits
// the request wait of the client that owns the handle's connection (WithRequestWait,
// RequestTimeout by default) on that client's clock, where the unmarked write waits the JetStream
// MaxWait of the legacy handle, which its opener chose: cistore's Open and kvwatch's Rewatch open
// theirs at 10 s, RequestTimeout. A call under a context sends each publish under that context too,
// and so within its caller's bound as the unmarked call's sends are (writtenWithin), a publish that
// context ended answering that end. Its headers take about 30 bytes of the server's max payload
// beside the value.
func (kv KeyValue) MarkedBy(mark WriterMark) KeyValue {
	kv.mark = mark
	return kv
}

// Mark is the writer kv's writes name (MarkedBy), and the zero WriterMark for a handle that marks
// none. A store that opens its bucket again on a new connection marks the new handle with it, so
// its writes stay marked across every reopen (cistore's Store).
func (kv KeyValue) Mark() WriterMark {
	return kv.mark
}

// marked reports whether kv's writes carry a mark.
func (kv KeyValue) marked() bool {
	return kv.mark.writer != ""
}

// fence is the revision a marked write names in Nats-Expected-Last-Subject-Sequence, which the
// stream refuses the write unless key's newest message is at (0: unless key holds no message at
// all), and unfenced names none.
type fence struct {
	named    bool
	revision uint64
}

var unfenced = fence{}

// at is the fence of a write that names revision, 0 included.
func at(revision uint64) fence {
	return fence{named: true, revision: revision}
}

// lastRevision is the fence nats.LastRevision(revision) gives an unmarked delete: revision, and
// none at all for 0 (nats.go@v1.55.0 kv.go:849-851), so a marked delete at a revision is fenced as
// the unmarked one is.
func lastRevision(revision uint64) fence {
	if revision == 0 {
		return unfenced
	}
	return at(revision)
}

// publishMarked sends one marked write of value under key (MarkedBy): a put, or the delete or
// purge marker op names, fenced on what fence names, through the handle's jetstream context, under
// ctx and the owning client's request wait, and answers the stream sequence it was stored at. A key
// outside nats.go's key alphabet is refused as nats.go refuses it, nats.ErrInvalidKey before
// anything is sent, which kvAnswer names. A publish ctx ended answers ctx's error, as a send of the
// jetstream handle under a context that ended does; any other error is nats.go's legacy publish's
// (legacyPublishAnswer). A conflict is left for each write to name as nats.go names its own.
func (kv KeyValue) publishMarked(ctx context.Context, key string, value []byte, op nats.KeyValueOp, fence fence) (uint64, error) {
	if !natsKeyValid(key) {
		return 0, nats.ErrInvalidKey
	}
	msg := nats.NewMsg("$KV." + kv.Bucket() + "." + key)
	msg.Data = value
	msg.Header.Set(WriterHeader, kv.mark.writer)
	switch op {
	case nats.KeyValueDelete:
		msg.Header.Set(kvOperationHeader, kvDeleteMarker)
	case nats.KeyValuePurge:
		msg.Header.Set(kvOperationHeader, kvPurgeMarker)
		msg.Header.Set(nats.MsgRollup, nats.MsgRollupSubject)
	}
	if fence.named {
		msg.Header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(fence.revision, 10))
	}
	sends, cancel := clock.WithShownTimeout(kv.owner.ownClock(), ctx, kv.owner.jetStreamWait())
	defer cancel()
	ack, err := kv.streams.PublishMsg(sends, msg)
	if err != nil {
		if ended := ctx.Err(); ended != nil {
			return 0, ended
		}
		return 0, legacyPublishAnswer(err)
	}
	return ack.Sequence, nil
}

// legacyPublishAnswer is err, the jetstream package's answer to a marked write's publish, in the
// words nats.go's legacy publish answers the same write with, the publish each unmarked write is
// sent through (nats.go@v1.55.0 js.go:546-638): the stream's refusal as the *nats.APIError it
// sent, no responders as nats.ErrNoStreamResponse, a malformed acknowledgement as
// nats.ErrInvalidJSAck, and the publish's own bound as nats.ErrTimeout. So every reader of a
// write's answer reads a marked write's as it reads an unmarked one's: IsCASConflict, tooLarge,
// the unanswered write refusedAfter names, and cistore's reading of which errors last. Every
// other error is nats.go's connection's own, the same on both paths.
func legacyPublishAnswer(err error) error {
	var apiErr *jetstream.APIError
	switch {
	case errors.As(err, &apiErr):
		return &nats.APIError{Code: apiErr.Code, ErrorCode: nats.ErrorCode(apiErr.ErrorCode), Description: apiErr.Description}
	case errors.Is(err, jetstream.ErrNoStreamResponse):
		return nats.ErrNoStreamResponse
	case errors.Is(err, jetstream.ErrInvalidJSAck):
		return nats.ErrInvalidJSAck
	case errors.Is(err, context.DeadlineExceeded):
		return nats.ErrTimeout
	}
	return err
}

// wrongLastSequence reports whether err is the stream's refusal of a write whose expected last
// sequence for its subject did not match: 10071, or 10164 from the leader of a replicated stream
// (IsCASConflict).
func wrongLastSequence(err error) bool {
	var apiErr *nats.APIError
	return errors.As(err, &apiErr) &&
		(apiErr.ErrorCode == nats.JSErrCodeStreamWrongLastSequence || apiErr.ErrorCode == nats.JSErrCodeStreamWrongLastSequenceConstant)
}

// revisionMismatch names a marked write's conflict as nats.go's Update, Delete and Purge name
// theirs, the stream's refusal wrapped in nats.ErrKeyRevisionMismatch (nats.go@v1.55.0
// kv.go:766-773), and returns any other error as it is.
func revisionMismatch(err error) error {
	if wrongLastSequence(err) {
		return fmt.Errorf("%w: %w", err, nats.ErrKeyRevisionMismatch)
	}
	return err
}

// markedCreate is Create on a marked handle under ctx, with nats.go's semantics (nats.go@v1.55.0
// kv.go:729-753): a marked write at revision 0, and where the stream refuses it as a conflict, one
// read of the key's newest message and, over a delete or purge marker, a marked write at the
// marker's revision. The read is a stream message get from the stream's leader
// (NewestFromLeader), as streamMessageReads' Create reads, never the direct get nats.go's Create
// sends, so a grant that holds no direct get creates over a marker too, and the marker's revision
// is the sequence the leader stores it at. A live value, or no message at all by the time of the
// read, is refused as the conflict it is, wrapped in nats.ErrKeyExists, and so is a conflict of the
// write over the marker. A first write refused for any other reason is that error, with no read;
// and a read that fails is named as the read's failure, not as a value the key holds, so a caller
// never takes a create that a transport or a grant stopped for a key another write holds.
func (kv KeyValue) markedCreate(ctx context.Context, key string, value []byte) (uint64, error) {
	revision, err := kv.publishMarked(ctx, key, value, nats.KeyValuePut, at(0))
	if !wrongLastSequence(err) {
		return revision, err
	}
	newest, readErr := kv.NewestFromLeader(ctx, key)
	switch {
	case errors.Is(readErr, nats.ErrKeyNotFound), readErr == nil && newest.Operation() == nats.KeyValuePut:
		return 0, fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	case readErr != nil:
		return 0, fmt.Errorf("create key %s of KV bucket %s: the write at revision 0 met a message of the key (%v), and the read of that message failed: %w",
			key, kv.Bucket(), err, readErr)
	}
	revision, err = kv.publishMarked(ctx, key, value, nats.KeyValuePut, at(newest.Revision()))
	if wrongLastSequence(err) {
		return 0, fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	}
	return revision, err
}

// unmarkable refuses a delete or a purge (named by what) of key on a marked handle that was given
// an option, a nats.DeleteOpt or DeleteWithin's jetstream.KVDeleteOpt (ErrUnmarkable). A nil
// option names nothing, and nats.go's deletes pass over one, so it is passed over here too.
func unmarkable[Opt any](what, key string, opts []Opt) error {
	for _, opt := range opts {
		if any(opt) != nil {
			return fmt.Errorf("%w: a %s of key %q given a delete option, whose revision a marked handle cannot read; a delete at a revision is DeleteExact, DeleteExactWithin or DeleteAt",
				ErrUnmarkable, what, key)
		}
	}
	return nil
}
