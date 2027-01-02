package stores

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const fanoutStream = "KV_" + native.FanoutBucket

// Standing is what the stores hold of one session and of its slice.
type Standing struct {
	PlaceAt   BucketReading
	Place     native.FanoutPlace
	RowAt     BucketReading
	Row       native.FanoutRow
	CopyAt    Record
	Copy      ListCopy
	RecordAt  Record
	Record    Session
	Mailboxes Identity
	Log       Identity
}

// Part names one of the facts of a Standing.
type Part string

// The parts of a Standing, in the order in which ReadStanding tells that one was not read.
const (
	FanoutPlacePart       Part = "fan-out's place"
	FanoutRowPart         Part = "fan-out's row"
	ListCopyPart          Part = "the copy of the list"
	SessionRecordPart     Part = "the session's record"
	MailboxesIdentityPart Part = "the mailboxes' identity"
	LogIdentityPart       Part = "the log's identity"
)

// Unread is the first part of a Standing that was not read, and why.
type Unread struct {
	Part Part
	Err  error
}

// ReadStanding reads the place of the session's slice before its row, and the copy of its list before its record. Then it
// reads fan-out's loss value for the mailboxes before that for the log: fan-out writes a new one for the log first, so
// whoever sees the new mailboxes sees the new log too. Last comes the state of each store, which begins after the values
// that it proves.
//
// The heartbeats share the loss values and the states, and so do the calls for mail. Each takes the next reading that
// begins after its own values. One begins at once where none has begun within 50 ms, and else after these. A reading
// belongs to none of the calls that wait for it, and one that gets no answer holds up no later one. Each store is read by
// itself, so one that does not answer leaves the others as they are.
func (s *Store) ReadStanding(ctx context.Context, session string) (Standing, *Unread) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	connection := s.connection()
	place, err := s.openPlace(ctx, topology.FanoutSliceOf(session))
	if err != nil {
		return Standing{}, &Unread{FanoutPlacePart, err}
	}
	row, err := s.openRow(ctx, session)
	if err != nil {
		return Standing{}, &Unread{FanoutRowPart, err}
	}
	listCopy, err := s.openKind(ctx, "list", session)
	if err != nil {
		return Standing{}, &Unread{ListCopyPart, err}
	}
	record, err := s.openKind(ctx, "session", session)
	if err != nil {
		return Standing{}, &Unread{SessionRecordPart, err}
	}
	mailDrawn := answered(s.openLoss(ctx, native.MailboxStream))
	logDrawn := answered(s.openLoss(ctx, bus.Stream))
	if ctx.Err() != nil && mailDrawn.err != nil {
		return Standing{}, &Unread{MailboxesIdentityPart, lossUnread(native.MailboxStream, mailDrawn.err)}
	}
	if ctx.Err() != nil && logDrawn.err != nil {
		return Standing{}, &Unread{LogIdentityPart, lossUnread(bus.Stream, logDrawn.err)}
	}

	fanout := later(func() (bus.StreamInfo, error) { return s.standingInfo(ctx, fanoutStream) })
	records := later(func() (bus.StreamInfo, error) { return s.standingInfo(ctx, recordsStream) })
	mailboxes := later(func() (bus.StreamInfo, error) { return s.standingInfo(ctx, native.MailboxStream) })
	log := later(func() (bus.StreamInfo, error) { return s.standingInfo(ctx, bus.Stream) })

	var out Standing
	state := <-fanout
	if out.PlaceAt, out.Place, err = settledFanout(s, place, state, connection, native.DecodeFanoutPlace); err != nil {
		return Standing{}, &Unread{FanoutPlacePart, err}
	}
	if out.RowAt, out.Row, err = settledFanout(s, row, state, connection, native.DecodeFanoutRow); err != nil {
		return Standing{}, &Unread{FanoutRowPart, err}
	}
	held := <-records
	if out.CopyAt, out.Copy, err = settledKind(s, listCopy, held, connection, listCopyOf); err != nil {
		return Standing{}, &Unread{ListCopyPart, err}
	}
	if out.RecordAt, out.Record, err = settledKind(s, record, held, connection, sessionOf); err != nil {
		return Standing{}, &Unread{SessionRecordPart, err}
	}
	if out.Mailboxes, err = s.settledIdentity(native.MailboxStream, mailDrawn, state, mailboxes, connection); err != nil {
		return Standing{}, &Unread{MailboxesIdentityPart, err}
	}
	if out.Log, err = s.settledIdentity(bus.Stream, logDrawn, state, log, connection); err != nil {
		return Standing{}, &Unread{LogIdentityPart, err}
	}
	return out, nil
}

type standingReadings struct {
	infos  readings[bus.StreamInfo]
	losses readings[openedKey]
}

type openedKey struct {
	openedRead[bus.StreamValue]
	key   string
	asked *bus.SubjectIndex
}

type answer[T any] struct {
	got T
	err error
}

func answered[T any](got T, err error) answer[T] { return answer[T]{got, err} }

func later[T any](ask func() (T, error)) <-chan answer[T] {
	answers := make(chan answer[T], 1)
	go func() { answers <- answered(ask()) }()
	return answers
}

func (k Kind) sharesStandings() bool { return k == HeartbeatMail || k == Mail }

func (s *Store) standingInfo(ctx context.Context, stream string) (bus.StreamInfo, error) {
	if !s.kind.sharesStandings() {
		return s.afterInfo(ctx, stream)
	}
	return nextReading(ctx, s, &s.snapshotsOf(stream).standing.infos, readingEvery, lookAt(stream))
}

func (s *Store) openLoss(ctx context.Context, stream string) (openedKey, error) {
	key, err := native.FanoutLossKey(recoveryStore(stream))
	if err != nil {
		return openedKey{}, err
	}
	read := func(ctx context.Context, s *Store) (openedKey, error) { return s.openFanout(ctx, key) }
	if !s.kind.sharesStandings() {
		return read(ctx, s)
	}
	return nextReading(ctx, s, &s.snapshotsOf(stream).standing.losses, readingEvery, read)
}

func (s *Store) openPlace(ctx context.Context, slice int) (openedKey, error) {
	key, err := native.FanoutPlaceKey(slice)
	if err != nil {
		return openedKey{}, err
	}
	return s.openFanout(ctx, key)
}

func (s *Store) openRow(ctx context.Context, session string) (openedKey, error) {
	if !validSession(session) {
		return openedKey{}, errors.New("stores: fanout row needs an admitted session id")
	}
	key, err := native.FanoutRowKey(topology.FanoutSliceOf(session), session)
	if err != nil {
		return openedKey{}, err
	}
	return s.openFanout(ctx, key)
}

func (s *Store) openFanout(ctx context.Context, key string) (openedKey, error) {
	if err := concreteKey(key); err != nil {
		return openedKey{}, err
	}
	value, err := openRead(ctx, s, fanoutStream, newest(ctx, fanoutStream, "$KV."+native.FanoutBucket+"."+key))
	return openedKey{openedRead: value, key: key}, err
}

func (s *Store) openKind(ctx context.Context, kind, session string) (openedKey, error) {
	key, err := recordKey(kind, session)
	if err != nil {
		return openedKey{}, err
	}
	return s.openRecord(ctx, key, false)
}

func settledFanout[T any](s *Store, value openedKey, state answer[bus.StreamInfo], connection reconnects, decode func([]byte) (T, error)) (BucketReading, T, error) {
	var zero T
	if state.err != nil {
		return BucketReading{}, zero, state.err
	}
	if err := value.settledBy(state.got); err != nil {
		return BucketReading{}, zero, err
	}
	if err := s.sameConnection(connection); err != nil {
		return BucketReading{}, zero, err
	}
	reading := BucketReading{Key: value.key, Value: value.got.value, Info: state.got}
	got, err := decoded(reading, decode)
	return reading, got, err
}

func settledKind[T any](s *Store, value openedKey, state answer[bus.StreamInfo], connection reconnects, of func(Record) (T, error)) (Record, T, error) {
	var zero T
	if state.err != nil {
		return Record{}, zero, state.err
	}
	if err := checkRecordsSettings(state.got.Config); err != nil {
		return Record{}, zero, err
	}
	record, err := s.settledRecord(value, state.got, connection)
	if err != nil {
		return Record{}, zero, err
	}
	got, err := of(record)
	return record, got, err
}

func (s *Store) settledIdentity(stream string, drawn answer[openedKey], state answer[bus.StreamInfo], look <-chan answer[bus.StreamInfo], connection reconnects) (Identity, error) {
	err := drawn.err
	var at BucketReading
	var loss native.FanoutLoss
	if err == nil {
		at, loss, err = settledFanout(s, drawn.got, state, connection, native.DecodeFanoutLoss)
	}
	if err != nil {
		return Identity{}, lossUnread(stream, err)
	}
	info := <-look
	if info.err != nil {
		return Identity{}, info.err
	}
	return s.identityOf(info.got, at, loss, connection)
}

func lossUnread(stream string, err error) error {
	return fmt.Errorf("%w for %s: %w", ErrLossUnread, stream, err)
}
