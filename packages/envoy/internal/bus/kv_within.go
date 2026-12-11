package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// GetWithin is Get under ctx: the same read of key's latest value, made through the bucket's
// jetstream handle, whose calls take a context, where Get's goes through the legacy handle, whose
// calls take none and wait out its JetStream MaxWait on the wall clock. So the read ends with ctx,
// and a caller that bounds each of its calls on a clock of its own hands that bound in
// (legionagents.Store, each call under its ReadTimeout on the store's clock), shown to nats.go as
// a deadline it can read (clock.WithShownTimeout): the jetstream package bounds a call whose
// context reports none by a wait of its own, on the wall clock. A ctx that has ended sends
// nothing, and one that ends first is the read's error, context.DeadlineExceeded or
// context.Canceled, which a refusal the server reported for the read replaces (refusedAfterOn).
//
// The jetstream call is waited for within ctx (Bounded), and an answer ready when ctx ends wins.
// A context alone does not end it: nats.go takes its connection lock to send the request and
// again to forget its reply once ctx ends, and a reconnect's handshake holds that lock, so the
// call itself can outlive ctx. The caller answers at ctx's end, and the abandoned call runs on to
// its own end and changes nothing. The same holds for every call a caller bounds by its context
// (CreateWithin, UpdateWithin, PutWithin), whose abandoned write may still land.
//
// Everything else is Get's: the key's check before anything is sent, and the answer in Get's
// vocabulary (legacyAnswer), a key the bucket does not hold, or whose newest entry is a delete or
// purge marker, being nats.ErrKeyNotFound. A handle that reads every key from the stream's leader
// (readsFromLeader, an edge listener's) reads it so here too, under ctx (GetFromLeader, which waits
// for its request within ctx already): the jetstream handle, built from the stream's AllowDirect,
// would send a direct get, which that listener's grant does not hold.
func (kv KeyValue) GetWithin(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if kv.readsFromLeader() {
		return kv.GetFromLeader(ctx, key)
	}
	if err := kv.check(key, getOverhead(kv.Bucket())); err != nil {
		return nil, err
	}
	entry, err := boundedOn(ctx, kv, kv.getSubjects(key), func(ctx context.Context) (jetstream.KeyValueEntry, error) {
		return kv.watch.Get(ctx, key)
	})
	if err != nil {
		return nil, kvAnswer(key, legacyAnswer(err))
	}
	return jetstreamEntry{entry}, nil
}

// CreateWithin is Create under ctx: a write of value under key when the bucket holds no live value
// for it. It is made in three stages, each under ctx, so that what each stage answers stays its
// own:
//   - the write at revision 0 (UpdateWithin), which lands when the key has no entry at all. Any
//     answer other than the stream's wrong-last-sequence refusal (IsCASConflict) is the create's,
//     a context's end or a lost connection among them: such a write may have landed, so nothing
//     is read or written after it;
//   - the probe of the key's newest message, which tells a live value from a delete or purge
//     marker. An ordinary handle reads it with a direct get of the key's subject (newestMessage),
//     as the jetstream package's Create does; a handle that reads every key from the stream's
//     leader (readsFromLeader) reads it with the leader's stream message get (NewestFromLeader),
//     which its grant holds where it holds no direct get. A probe that fails, that ctx ends or
//     that the grant refuses is the create's error: the jetstream package's Create answers that
//     case with the write's refusal, so a caller retrying on conflict (legionagents' claim) would
//     read an outage as another writer's claim;
//   - over a marker, the write at the marker's revision (UpdateWithin), whose own refusal, another
//     write landed between, is a conflict like any other.
//
// A key whose newest message is a live value, or that the probe finds no message for, is refused
// with the write's refusal beside nats.ErrKeyExists and jetstream.ErrKeyExists, whichever
// wrong-last-sequence code, 10071 or 10164, the stream sent (legacyAnswer, existsOnMismatch), which
// IsCASConflict reads. Its checks are Create's: the write bound on key, and a value the bus refuses
// for its size named ErrTooLarge (tooLargeWithin).
func (kv KeyValue) CreateWithin(ctx context.Context, key string, value []byte) (uint64, error) {
	revision, err := kv.UpdateWithin(ctx, key, value, 0)
	if err == nil || !IsCASConflict(err) {
		return revision, err
	}
	newest, probeErr := kv.newestWithin(ctx, key)
	switch {
	case errors.Is(probeErr, nats.ErrKeyNotFound), probeErr == nil && newest.Operation() == nats.KeyValuePut:
		return 0, fmt.Errorf("%w: %w", err, jetstream.ErrKeyExists)
	case probeErr != nil:
		return 0, probeErr
	}
	return kv.UpdateWithin(ctx, key, value, newest.Revision())
}

// newestWithin is key's newest message, a value or a delete or purge marker, read under ctx for
// CreateWithin's probe: from the stream's leader on a handle that reads every key there
// (NewestFromLeader), and otherwise with the direct get of the key's subject (newestMessage), read
// for the server's refusal of that get when it draws no answer (refusedAfterOn). A key the stream
// holds no message for is nats.ErrKeyNotFound. The request is waited for within ctx either way
// (namedRead, leaderMessage).
func (kv KeyValue) newestWithin(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if kv.readsFromLeader() {
		return kv.NewestFromLeader(ctx, key)
	}
	entry, err := refusedAfterOn(kv, kv.getSubjects(key), func() (nats.KeyValueEntry, error) {
		message, _, err := kv.newestMessage(key, nats.Context(ctx), nats.DirectGet())
		if err != nil {
			return nil, err
		}
		return kv.entryOf(key, message), nil
	})
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil, nats.ErrKeyNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest entry of key %s of KV bucket %s: %w", key, kv.Bucket(), err)
	}
	return entry, nil
}

// UpdateWithin is Update under ctx, made through the bucket's jetstream handle as GetWithin is
// Get's, and waited for within ctx as GetWithin's is: a write of value under key only while the
// key's newest entry is the one at revision last, and at last 0 only while the key has no entry at
// all (the jetstream package's Update sends Nats-Expected-Last-Subject-Sequence for every revision,
// 0 included, as the legacy one does). Its checks and answers are Update's: the write bound on
// key, a value the bus refuses for its size named ErrTooLarge (tooLargeWithin, within what is left
// of ctx), and a refusal matching nats.ErrKeyExists and nats.ErrKeyRevisionMismatch whichever
// wrong-last-sequence code the stream sent.
func (kv KeyValue) UpdateWithin(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if err := kv.write(key); err != nil {
		return 0, err
	}
	revision, err := boundedOn(ctx, kv, kv.keySubjects(key), func(ctx context.Context) (uint64, error) {
		return kv.watch.Update(ctx, key, value, last)
	})
	return revision, kv.tooLargeWithin(ctx, key, len(value), kvAnswer(key, existsOnMismatch(legacyAnswer(err))))
}

// PutWithin is Put under ctx, made through the bucket's jetstream handle as GetWithin is Get's,
// and waited for within ctx as GetWithin's is: a write of value under key whatever the key holds,
// held to the write bound, and a value the bus refuses for its size named ErrTooLarge
// (tooLargeWithin, within what is left of ctx).
func (kv KeyValue) PutWithin(ctx context.Context, key string, value []byte) (uint64, error) {
	if err := kv.write(key); err != nil {
		return 0, err
	}
	revision, err := boundedOn(ctx, kv, kv.keySubjects(key), func(ctx context.Context) (uint64, error) {
		return kv.watch.Put(ctx, key, value)
	})
	return revision, kv.tooLargeWithin(ctx, key, len(value), kvAnswer(key, legacyAnswer(err)))
}

// boundedOn is call, a call of kv's jetstream handle under ctx, sent as refusedAfterOn sends a
// request on subjects and waited for within ctx (Bounded): the wait GetWithin, UpdateWithin and
// PutWithin make, which a reconnect's handshake holding nats.go's connection lock cannot outlast.
func boundedOn[T any](ctx context.Context, kv KeyValue, subjects func() []string, call func(context.Context) (T, error)) (T, error) {
	return refusedAfterOn(kv, subjects, func() (T, error) {
		value, _, err := Bounded(ctx, nil, func() (T, error) { return call(ctx) })
		return value, err
	})
}

// readsFromLeader reports whether kv's legacy handle states that it reads every key from the
// stream's leader (statedReads): an edge listener's (streamMessageReads, WithStreamMessageReads),
// whose grant holds no direct get. The jetstream handle sends each read of a key of an AllowDirect
// bucket as a direct get, so a call through it that reads a key (GetWithin, CreateWithin) reads
// from the leader on such a handle. It is a type assertion, so a read pays nothing for it.
func (kv KeyValue) readsFromLeader() bool {
	stated, ok := kv.legacy.(statedReads)
	return ok && !stated.readsDirectly()
}

// jetstreamEntry is an entry the bucket's jetstream handle read, as the nats.KeyValueEntry the
// legacy handle's Get answers: the same bucket, key, value, revision, time and delta, and its
// operation in the legacy package's type, whose values are the jetstream package's
// (nats.go@v1.55.0 kv.go:309-315, jetstream/kv.go:455-470).
type jetstreamEntry struct{ jetstream.KeyValueEntry }

var _ nats.KeyValueEntry = jetstreamEntry{}

func (e jetstreamEntry) Operation() nats.KeyValueOp {
	return nats.KeyValueOp(e.KeyValueEntry.Operation())
}

// legacyAnswers are the jetstream package's errors for a call on a key that a caller of the legacy
// handle matches under the legacy package's names, each beside that name.
var legacyAnswers = [...]struct{ jetstream, legacy error }{
	{jetstream.ErrKeyNotFound, nats.ErrKeyNotFound},
	{jetstream.ErrKeyExists, nats.ErrKeyExists},
	{jetstream.ErrKeyRevisionMismatch, nats.ErrKeyRevisionMismatch},
}

// legacyAnswer is err, the answer of a call through the bucket's jetstream handle, as it matches
// the errors a caller of the legacy handle's calls matches: nats.ErrKeyNotFound for a key the
// bucket does not hold, nats.ErrKeyExists for a create over a live value, which the jetstream
// package names under either wrong-last-sequence code, nats.ErrKeyRevisionMismatch for an update
// at another revision, and, for an answer the server sent (a *jetstream.APIError), a *nats.APIError
// with the same status, code and description, so errors.As reads it and nats.ErrKeyExists (10071),
// IsCASConflict (10071 and 10164) and tooLarge (10054) match it by its code. Its text is err's own,
// which spells each of them as the legacy handle's answer does, and err stays in the chain, so a
// caller that reads the jetstream package's error still finds it. Any other err - nil, a context's
// end, a send the connection refused (Reconnecting), a key outside nats.go's alphabet
// (invalidKey), a value past the server's max payload (nats.ErrMaxPayload, which the connection
// answers on either handle) - is returned as it is.
func legacyAnswer(err error) error {
	if err == nil {
		return nil
	}
	errs := []error{err}
	// Place the server's API error before any sentinel: nats.ErrKeyExists unwraps to a bare
	// 10071 *nats.APIError with no description, so putting it first would hide the server's
	// code (such as 10164) and description from errors.As.
	if apiErr, ok := errors.AsType[*jetstream.APIError](err); ok {
		errs = append(errs, &nats.APIError{Code: apiErr.Code, ErrorCode: nats.ErrorCode(apiErr.ErrorCode), Description: apiErr.Description})
	}
	for _, known := range legacyAnswers {
		if errors.Is(err, known.jetstream) {
			errs = append(errs, known.legacy)
		}
	}
	if len(errs) == 1 {
		return err
	}
	return legacyNamed{errs: errs}
}

// legacyNamed is an answer of the jetstream handle, errs[0], beside the legacy errors it is
// (legacyAnswer): its text is the answer's own, and it unwraps to every one of them.
type legacyNamed struct{ errs []error }

func (e legacyNamed) Error() string   { return e.errs[0].Error() }
func (e legacyNamed) Unwrap() []error { return e.errs }
