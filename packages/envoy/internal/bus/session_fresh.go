package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
)

const SessionConsumerNamePrefix = consumernames.SessionPrefix

const SessionIDMetadataKey = consumernames.SessionIDMetadataKey

type freshSessions struct {
	names   *consumernames.Names
	store   *consumernames.KVStore
	observe atomic.Pointer[func(consumernames.Operation, consumernames.Outcome)]
	key     atomic.Pointer[keyRefusal]
}

type keyRefusal struct {
	sessionID string
	err       error
}

type clientRequester struct{ client *Client }

func (r clientRequester) Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	reply, err := r.client.requestConfirmedMsg(ctx, msg)
	if err != nil {
		return nil, err
	}
	if err := r.client.selectionFull(msg, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

func (c *Client) selectionFull(msg, reply *nats.Msg) error {
	if !strings.HasPrefix(msg.Subject, "$KV.") {
		return nil
	}
	var ack struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &ack); err != nil || ack.Error == nil || !storeFullAnswer(ack.Error) {
		return nil
	}
	method := storeWriteUpdate
	if msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader) == "0" {
		method = storeWriteCreate
	}
	return c.bucketFull(consumernames.SessionBucket, method, ack.Error)
}

func (r clientRequester) CreateIfAbsent(ctx context.Context, stream, subject, writer string, write func(ctx context.Context, expected uint64) (uint64, error)) (uint64, error) {
	return createSelection(ctx, r.client.subjectGuard, stream, subject, writer, write)
}

// ConnRequester sends a confirmed request on Conn (RequestConfirmedOnConn): a selection store's
// requests (consumernames.Requester), and the guard's reads of a write that expects its subject
// empty (JetStreamAPI.Requests).
type ConnRequester struct{ Conn *nats.Conn }

func (r ConnRequester) Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return RequestConfirmedMsgOnConn(ctx, r.Conn, msg)
}

func (r ConnRequester) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return RequestConfirmedOnConn(ctx, r.Conn, subject, data)
}

// CreateIfAbsent sends a selection record's first write through the guard (CreateIfAbsent) on
// Conn, counting nothing.
func (r ConnRequester) CreateIfAbsent(ctx context.Context, stream, subject, writer string, write func(ctx context.Context, expected uint64) (uint64, error)) (uint64, error) {
	return createSelection(ctx, JetStreamAPI{Requests: r}, stream, subject, writer, write)
}

func createSelection(ctx context.Context, api JetStreamAPI, stream, subject, writer string, write func(ctx context.Context, expected uint64) (uint64, error)) (uint64, error) {
	revision, err := CreateIfAbsent(ctx, api, stream, subject, writer, write)
	switch {
	case errors.Is(err, ErrSubjectExists):
		return 0, fmt.Errorf("%w: %w", consumernames.ErrConflict, err)
	case errors.Is(err, ErrWriteUnknown):
		return 0, fmt.Errorf("%w: %w", consumernames.ErrWriteUnknown, err)
	}
	return revision, err
}

type sessionNamesServer struct{ s *SessionConsumers }

func (v sessionNamesServer) Info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	info, err := v.s.info(ctx, name)
	if errors.Is(err, ErrSessionConsumerNotFound) {
		return nil, fmt.Errorf("%w: %w", consumernames.ErrNotFound, err)
	}
	return info, err
}

func (v sessionNamesServer) Delete(ctx context.Context, name string) (bool, error) {
	return v.s.delete(ctx, name)
}

func newFreshSessions(s *SessionConsumers) *freshSessions {
	fresh := &freshSessions{store: s.client.SelectionStore()}
	host, _ := os.Hostname()
	naming := consumernames.SessionNaming()
	fresh.names = consumernames.New(consumernames.Config{
		Store:  fresh.store,
		Server: sessionNamesServer{s},
		Prefix: naming.Prefix,
		Fixed:  naming.Fixed,
		Floor:  ackFloor,
		StreamID: func(ctx context.Context) (string, error) {
			state, err := s.streamState(ctx)
			return state.id, err
		},
		RecordFloor: s.recordResumeFloorAt,
		Owner:       fmt.Sprintf("%s/%s/%d", s.client.name, host, os.Getpid()),
		Observe: func(op consumernames.Operation, outcome consumernames.Outcome) {
			if observe := fresh.observe.Load(); observe != nil {
				(*observe)(op, outcome)
			}
		},
		Metadata:    naming.Metadata,
		CheckKey:    naming.CheckKey,
		CreateBound: storedMessageWait,
		Found:       stepFound,
		FoundNone:   func(ctx context.Context) { takeStep(ctx, SessionConsumerStep{Kind: ConsumerMissing}) },
		Adopt: func(ctx context.Context, sessionID string, info *jetstream.ConsumerInfo) error {
			return s.client.ConsumerAdoptable(ctx, info.Name, s.freshConfig(info.Name, sessionID, info.Config.OptStartSeq, nil, s.returnOf(sessionID).Stay))
		},
	})
	return fresh
}

var sessionConsumerMetadata = consumernames.SessionNaming().Metadata

func (c *Client) SelectionStore() *consumernames.KVStore {
	return consumernames.NewKVStore(clientRequester{c})
}

func (c *Client) ConsumerNames() consumernames.Mode {
	if c != nil && c.consumerNames == consumernames.ModeFresh {
		return consumernames.ModeFresh
	}
	return consumernames.ModeFixed
}

func (s *SessionConsumers) ReadMarker(ctx context.Context) error {
	if s.fresh != nil {
		return nil
	}
	return s.client.ReadMarker(ctx)
}

func (s *SessionConsumers) GateOnMarker(converted func(error)) {
	if s.fresh == nil {
		s.client.GateOnMarker(converted)
	}
}

func (s *SessionConsumers) Fresh() bool { return s.fresh != nil }

// MarkerStall reports how long the sessions' connection has owed its read of the cutover marker, and
// the error of the last read that failed. It is zero where GateOnMarker has set no such read.
func (s *SessionConsumers) MarkerStall() (time.Duration, error) {
	if s.client.marker.Load() == nil {
		return 0, nil
	}
	return s.client.HookStall()
}

func (s *SessionConsumers) ObserveNames(observe func(consumernames.Operation, consumernames.Outcome)) {
	if s.fresh != nil {
		s.fresh.observe.Store(&observe)
	}
}

// SetDeleteFinished sets the hook told of each session whose current consumer a call of one of c's
// session consumer handles deleted by finishing a delete an earlier call left open, with the
// messages that consumer still owed (as SessionConsumerDelete.Owed), a delete the server accepted
// (consumernames Selection.Deleted): Ensure, EnsurePlaced, PrepareAt, Info, Position,
// UpdateFilter, RestartAtFloor, RestartAtFloorDroppingRequests, RestartAtFloorDroppingUnfollowed,
// KeepListed and CleanRetired, each once the selection step that finished it has returned, whatever
// the call answers after it, and SessionReadFloor, whose Info is made on a handle of c's own, unless
// ReadSessionConsumersThrough gave c another client's, whose hook it then tells. Delete is not among
// them: its answer carries that delete as its own (SessionConsumerDelete.Deleted). Every handle on c
// tells this one hook, so no handle the client makes for itself finishes a delete that no hook
// decides. finished
// runs on the caller's goroutine, which can hold the caller's locks, so it must return at once. A
// delete finished before the hook is set is told to none, so a caller sets it before its first
// call on c, as it sets ObserveNames. Nothing calls it in the fixed mode, which keeps no record.
func (c *Client) SetDeleteFinished(finished func(sessionID string, owed uint64)) {
	c.deleteFinished.Store(&finished)
}

// SetDeleteFinished sets the hook of s's client (Client.SetDeleteFinished), which every handle on
// that client tells.
func (s *SessionConsumers) SetDeleteFinished(finished func(sessionID string, owed uint64)) {
	s.client.SetDeleteFinished(finished)
}

func (s *SessionConsumers) deleteFinished(sessionID string, deleted *consumernames.Deletion) {
	if deleted == nil {
		return
	}
	if finished := s.client.deleteFinished.Load(); finished != nil {
		(*finished)(sessionID, owedBy(deleted.Info))
	}
}

func (s *SessionConsumers) SelectionHealth(ctx context.Context) error {
	if s.fresh == nil {
		return nil
	}
	if err := s.CheckSelection(ctx); err != nil {
		return err
	}
	if refusal := s.fresh.key.Load(); refusal != nil {
		return refusal.err
	}
	return nil
}

// SelectionState reads the session selection bucket on the sessions' current connection.
func (s *SessionConsumers) SelectionState(ctx context.Context) (consumernames.StoreState, error) {
	return s.client.SelectionStore().State(ctx)
}

func (s *SessionConsumers) CheckSelection(ctx context.Context) error {
	if s.fresh == nil {
		return nil
	}
	state, err := s.SelectionState(ctx)
	if err != nil {
		return err
	}
	return consumernames.Admit(state)
}

func (s *SessionConsumers) freshAnswer(sessionID string, err error) error {
	if err == nil {
		if refusal := s.fresh.key.Load(); refusal != nil && refusal.sessionID == sessionID {
			s.fresh.key.CompareAndSwap(refusal, nil)
		}
		return nil
	}
	if errors.Is(err, consumernames.ErrRecordDeleted) || errors.Is(err, consumernames.ErrMalformedRecord) {
		s.fresh.key.Store(&keyRefusal{sessionID: sessionID, err: err})
	}
	switch {
	case errors.Is(err, consumernames.ErrInvalidKey):
		return fmt.Errorf("%w: %q", ErrNoSessionConsumerName, sessionID)
	case errors.Is(err, consumernames.ErrNotFound) && !errors.Is(err, ErrSessionConsumerNotFound):
		return fmt.Errorf("%w: %w", ErrSessionConsumerNotFound, err)
	case errors.Is(err, ErrPublishDenied) && !errors.Is(err, ErrConsumerNotGranted):
		return fmt.Errorf("%w: %w", ErrConsumerNotGranted, err)
	}
	return err
}

func freshTarget(sessionID string, subjects []string) ([]string, error) {
	if err := consumernames.CheckKey(sessionID); err != nil {
		if errors.Is(err, consumernames.ErrInvalidKey) {
			return nil, fmt.Errorf("%w: %q", ErrNoSessionConsumerName, sessionID)
		}
		return nil, err
	}
	filters := SessionConsumerFilters(SessionOwnSubjects(sessionID), subjects)
	if len(filters) == 0 {
		return nil, fmt.Errorf("bus: no filter subject for the consumer of session %q", sessionID)
	}
	return filters, nil
}

func (s *SessionConsumers) freshCreate(sessionID string, filters []string, stay uint64, result *SessionConsumerStart, lowered *loweredStart, judged *judgedEnd) consumernames.CreateFunc {
	return func(ctx context.Context, name string, start consumernames.Start) (*jetstream.ConsumerInfo, error) {
		startSeq := start.Seq
		var bound sessionStreamState
		clamped := true
		if judged != nil && judged.seq != 0 && judged.seq == startSeq {
			bound = judged.read
		} else {
			state, err := s.streamState(ctx)
			if err != nil {
				return nil, err
			}
			if s.unsettledEnd(sessionID) {
				if _, _, err := s.resumeFloor(ctx, sessionID, state.id); err != nil {
					return nil, err
				}
			}
			if bound, clamped, err = s.pastStreamEnd(ctx, sessionID, state, startSeq); err != nil {
				return nil, err
			}
		}
		if clamped {
			startSeq = bound.firstStart()
		}
		config := s.freshConfig(name, sessionID, startSeq, filters, stay)
		planned := SessionConsumerStart{Created: true, Name: name, StartSeq: startSeq, Gap: startSeq < bound.firstSeq, Clamped: clamped, StreamID: bound.id, AckFloor: startSeq - 1,
			FirstSeq: bound.firstSeq, LastSeq: bound.lastSeq}
		sent := &SentCreate{Plan: planned}
		takeStep(ctx, SessionConsumerStep{Kind: ConsumerCreateSent, Create: sent})
		sent.Sends()
		info, err := s.sendCreate(ctx, name, planned, nil, config)
		sent.Answers(info, err)
		if errors.Is(err, ErrConsumerLimitReached) {
			return nil, fmt.Errorf("%w: %w", consumernames.ErrConsumerLimit, err)
		}
		if err != nil {
			return nil, err
		}
		s.forgetEnd(endOf{sessionID: sessionID})
		if lowered != nil && lowered.lowered && lowered.start == start.Seq {
			s.logger.Info("session consumer created at its resume record's floor, below the start the caller asked",
				slog.String("session_id", sessionID),
				slog.String("consumer", name),
				slog.Uint64("asked_start", lowered.asked),
				slog.Uint64("record_floor", lowered.floor),
				slog.String("stream_id", bound.id))
		}
		if clamped {
			s.logger.Warn("session consumer start past the stream's end, created at the stream's first sequence",
				slog.String("session_id", sessionID),
				slog.String("consumer", name),
				slog.Uint64("asked_start", start.Seq),
				slog.Uint64("stream_last_seq", bound.lastSeq),
				slog.String("stream_id", bound.id),
				slog.Uint64("consumer_start", startSeq))
		}
		planned.CreatedAt = info.Created
		*result = planned
		return info, nil
	}
}

func (s *SessionConsumers) freshConfig(name, sessionID string, startSeq uint64, filters []string, stay uint64) jetstream.ConsumerConfig {
	config := jetstream.ConsumerConfig{
		Durable:       name,
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:   startSeq,
		Metadata:      withStay(sessionConsumerMetadata(sessionID), stay),
	}
	s.applySettings(&config, filters)
	return config
}

type loweredStart struct {
	lowered             bool
	unplaced            bool
	asked, floor, start uint64
}

func (s *SessionConsumers) freshFirst(sessionID string, startSeq uint64, wasStopped bool, unplaced Unplaced, lowered *loweredStart, judged *judgedEnd) func(context.Context) (consumernames.Start, error) {
	return func(ctx context.Context) (consumernames.Start, error) {
		state, err := s.streamState(ctx)
		if err != nil {
			return consumernames.Start{}, err
		}
		record, recorded, err := s.resumeRecordBy(ctx, sessionID, state.id, s.client.LastStoredMessage, s.returnOf(sessionID))
		if err != nil {
			return consumernames.Start{}, err
		}
		first, floor := startSeq, record.Floor
		switch {
		case recorded && record.ofReturn:
			return consumernames.Start{Seq: max(floor+1, state.firstStart())}, nil
		case !recorded && unplaced == NotCreated:
			return consumernames.Start{}, fmt.Errorf("%w: session %q", ErrPlaceUnknown, sessionID)
		case !recorded && unplaced == AtOldestKept:
			lowered.unplaced = true
			return consumernames.Start{Seq: state.firstStart()}, nil
		case startSeq > 0:
			if recorded && floor+1 < startSeq {
				*lowered = loweredStart{lowered: true, asked: startSeq, floor: floor, start: floor + 1}
				return consumernames.Start{Seq: floor + 1}, nil
			}
			if recorded {
				return consumernames.Start{Seq: s.returnOf(sessionID).NotBefore(state.id, startSeq)}, nil
			}
		case recorded:
			return consumernames.Start{Seq: floor + 1}, nil
		case wasStopped:
			return consumernames.Start{Seq: state.firstStart()}, nil
		default:
			if first, err = s.firstOwnMessage(ctx, sessionID, state.lastSeq+1); err != nil {
				return consumernames.Start{}, err
			}
		}
		bound, past, err := s.pastStreamEnd(ctx, sessionID, state, first)
		if err != nil {
			return consumernames.Start{}, err
		}
		if past {
			*judged = judgedEnd{seq: first, read: bound}
			return consumernames.Start{Seq: first}, nil
		}
		first, err = s.startAtOwed(ctx, sessionID, bound, first)
		return consumernames.Start{Seq: first}, err
	}
}

func (s *SessionConsumers) published(ctx context.Context, sel consumernames.Selection, result SessionConsumerStart, filters []string) (SessionConsumerStart, error) {
	if result.Name == sel.Record.Current {
		return result, nil
	}
	start := SessionConsumerStart{Created: true, Adopted: true, Name: sel.Record.Current}
	if sel.Info == nil {
		return start, nil
	}
	start.CreatedAt = sel.Info.Created
	start.StartSeq = sel.Info.Config.OptStartSeq
	start.AckFloor = ackFloor(sel.Info)
	known := s.knownEnd(endOf{sessionID: sel.Logical})
	start.Clamped = s.forgetFormerEnd(sel.Logical, start.CreatedAt) && known.lost && start.StartSeq < known.end.place.Start
	updated, err := s.update(ctx, sel.Logical, sel.Record.Current, sel.Info, filters)
	start.Updated = updated.info != nil
	return start, err
}

func (s *SessionConsumers) freshEnsure(ctx context.Context, sessionID string, subjects []string, startSeq uint64, wasStopped bool, unplaced Unplaced) (SessionConsumerStart, error) {
	filters, err := freshTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	if err := s.beginFreshStay(ctx, sessionID); err != nil {
		return SessionConsumerStart{}, err
	}
	stay := s.returnOf(sessionID).Stay
	var result SessionConsumerStart
	var lowered loweredStart
	var judged judgedEnd
	sel, created, err := s.fresh.names.Ensure(ctx, sessionID, consumernames.CreateRequest{
		Create: s.freshCreate(sessionID, filters, stay, &result, &lowered, &judged),
		First:  s.freshFirst(sessionID, startSeq, wasStopped, unplaced, &lowered, &judged),
		Lower:  startSeq,

		StartDoubted: unplaced != AtOwnStart,
		Placed:       stay != 0,
	})
	s.deleteFinished(sessionID, sel.Deleted)
	if lowered.unplaced {
		s.setUntoldGap(sessionID, err != nil)
	}
	if err := s.freshAnswer(sessionID, err); err != nil {
		return SessionConsumerStart{}, err
	}
	if created {
		start, err := s.published(ctx, sel, result, filters)
		start.Unplaced = lowered.unplaced
		return start, err
	}
	updated, err := s.update(ctx, sessionID, sel.Record.Current, sel.Info, filters)
	return SessionConsumerStart{Name: sel.Record.Current, StartSeq: sel.Info.Config.OptStartSeq, AckFloor: ackFloor(sel.Info), Updated: updated.info != nil, CreatedAt: sel.Info.Created}.withPrior(sel.Info), err
}

func (s *SessionConsumers) freshCurrent(ctx context.Context, sessionID string) (consumernames.Selection, error) {
	return s.freshSelected(ctx, sessionID, s.fresh.names.Select)
}

func (s *SessionConsumers) freshSelected(ctx context.Context, sessionID string, selects func(context.Context, string) (consumernames.Selection, error)) (consumernames.Selection, error) {
	if err := consumernames.CheckKey(sessionID); err != nil {
		return consumernames.Selection{}, s.freshAnswer(sessionID, err)
	}
	sel, err := selects(ctx, sessionID)
	s.deleteFinished(sessionID, sel.Deleted)
	if err := s.freshAnswer(sessionID, err); err != nil {
		return sel, err
	}
	if sel.Record.Current == "" || sel.Missing {
		return sel, fmt.Errorf("%w: session %s", ErrSessionConsumerNotFound, sessionID)
	}
	return sel, nil
}

func (s *SessionConsumers) freshUpdateFilter(ctx context.Context, sessionID string, subjects []string) error {
	filters, err := freshTarget(sessionID, subjects)
	if err != nil {
		return err
	}
	if err := s.beginFreshStay(ctx, sessionID); err != nil {
		return err
	}
	sel, err := s.freshCurrent(ctx, sessionID)
	if err != nil {
		return err
	}
	_, err = s.update(ctx, sessionID, sel.Record.Current, sel.Info, filters)
	return err
}

func (s *SessionConsumers) freshInfo(ctx context.Context, sessionID string) (*jetstream.ConsumerInfo, error) {
	sel, err := s.freshCurrent(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return sel.Info, nil
}

// freshRestartAtFloor is RestartAtFloor in the fresh mode, and for each other value of drops the
// variant of it that gives that value. A current the restart may keep (recreateBeforeKeep and
// keepAtFloor, on the info Names read) is kept as keepAtFloor keeps it; any other is replaced by a
// fresh consumer at the sequence after its floor, which Names saves before anything is deleted, and
// the predecessor is deleted only after the replacement is published, its waiting pull requests with
// it (RestartAtFloorDroppingRequests). A current that is gone at one of keepAtFloor's updates is
// reported missing once the replace sends its create or fails, unless it fails by a conflict: the
// record then changed, as where another process replaced the current. A session whose record selects
// no current, or whose current the server no longer holds, is ErrSessionConsumerNotFound, and the
// restart creates nothing: the session's next registration creates it (freshEnsure), as the fixed
// mode's restart leaves a consumer it finds missing with no pending start. The fresh mode's pending
// start is an open operation in the record, such as a replace whose candidate's create failed or was
// lost, its start saved: Step 0 settles it with this restart's create (consumernames
// Names.SelectExisting), adopting the candidate where the server holds it and else creating a fresh
// one at that start, whether or not the server still holds the current.
//
// A replacement reports the filter patterns it no longer covers once the selection write is
// acknowledged. If the write lands but its reply is lost, the replacement can become current
// without a warning. If a conflict sends the restart around again, only the successful round reports.
//
// Its answer carries what the fixed mode's restart reports. A kept current's is keepAtFloor's. A
// replacement's names the predecessor, as info read it before the replace, as its prior consumer
// (SessionConsumerStart.PriorDelivered), and reports Redeliver where that predecessor had delivered
// messages awaiting an acknowledgement, which the replacement delivers again. A current Step 0
// published for an open operation is the fixed mode's create at the start a failed restart left
// pending: no prior consumer and no Redeliver. A candidate the server already held names no
// stream, and a restart that could not give it its filter is an UnconfirmedCreateError.
func (s *SessionConsumers) freshRestartAtFloor(ctx context.Context, sessionID string, subjects []string, drops restartDrops) (SessionConsumerStart, error) {
	filters, err := freshTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	var result SessionConsumerStart
	var judged judgedEnd
	back := s.beginStay(sessionID)
	create := s.freshCreate(sessionID, filters, back.Stay, &result, nil, &judged)
	for conflicts := 0; ; {
		judged = judgedEnd{}
		stream := s.joinStreamRead()
		sel, err := s.fresh.names.SelectExisting(ctx, sessionID, create)
		s.deleteFinished(sessionID, sel.Deleted)
		if err := s.freshAnswer(sessionID, err); err != nil {
			return SessionConsumerStart{}, err
		}
		if sel.Unsettled {
			return SessionConsumerStart{}, fmt.Errorf("%w: session %s", ErrSessionConsumerUnsettled, sessionID)
		}
		if sel.Record.Current == "" || sel.Missing {
			return SessionConsumerStart{}, fmt.Errorf("%w: session %s", ErrSessionConsumerNotFound, sessionID)
		}
		if sel.Created {
			return s.publishedOver(ctx, sel, result, filters, nil)
		}
		name, info := sel.Record.Current, sel.Info
		if !back.IsOf(ConsumerStay(info)) {
			return SessionConsumerStart{}, notOfThisStay(sessionID)
		}
		s.forgetFormerEnd(sessionID, info.Created)
		startSeq, cause := ackFloor(info)+1, s.recreateBeforeKeep(info, filters, drops)
		if cause == "" {
			start, why, past, err := s.keepAtFloor(ctx, sessionID, name, info, filters, stream)
			if err != nil || why == "" {
				start.Name = name
				return start, err
			}
			if startSeq, cause = start.StartSeq, why; past != nil {
				judged = *past
			}
		}
		s.logRecreate(sessionID, info, startSeq-1, cause)
		begins := sync.OnceFunc(func() { s.stepRecreates(ctx, info, cause) })
		replaced, err := s.fresh.names.Replace(ctx, sel, startSeq, func(ctx context.Context, name string, start consumernames.Start) (*jetstream.ConsumerInfo, error) {
			begins()
			return create(ctx, name, start)
		})
		if errors.Is(err, consumernames.ErrConflict) {
			if conflicts++; conflicts <= consumernames.MaxConflicts {
				continue
			}
		} else if cause == recreateConsumerGone {
			begins()
		}
		if err := s.freshAnswer(sessionID, err); err != nil {
			return SessionConsumerStart{}, err
		}
		s.reportNarrowed(sessionID, s.droppedFilterSubjects(info.Config, filters))
		return s.publishedOver(ctx, replaced, result, filters, info)
	}
}

func (s *SessionConsumers) publishedOver(ctx context.Context, sel consumernames.Selection, result SessionConsumerStart, filters []string, prior *jetstream.ConsumerInfo) (SessionConsumerStart, error) {
	start, err := s.published(ctx, sel, result, filters)
	if err != nil {
		return SessionConsumerStart{}, unconfirmedCreate(start, prior, err)
	}
	return start.replacing(prior), nil
}

func (s *SessionConsumers) freshKeepListed(ctx context.Context, sessionID string, subjects []string, info *jetstream.ConsumerInfo) (SessionConsumerStart, bool, error) {
	filters, err := freshTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	if info == nil || info.NumAckPending != 0 || !s.beginStay(sessionID).IsOf(ConsumerStay(info)) {
		return SessionConsumerStart{}, false, nil
	}
	if _, changed := s.updated(info.Config, filters); changed || s.filterUnanswered(info.Name).filters != nil {
		return SessionConsumerStart{}, false, nil
	}
	sel, err := s.fresh.names.Resolve(ctx, sessionID)
	s.deleteFinished(sessionID, sel.Deleted)
	if err := s.freshAnswer(sessionID, err); err != nil {
		return SessionConsumerStart{}, false, err
	}
	if sel.Record.Current != info.Name {
		return SessionConsumerStart{}, false, nil
	}
	if err := s.freshAnswer(sessionID, s.fresh.names.Owns(sessionID, info)); err != nil {
		return SessionConsumerStart{}, false, err
	}
	state, err := s.streamState(ctx)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	startSeq := ackFloor(info) + 1
	if startSeq > state.lastSeq+1 || s.unsettledEnd(sessionID) {
		return SessionConsumerStart{}, false, nil
	}
	return SessionConsumerStart{Name: info.Name, StartSeq: startSeq, Gap: startSeq < state.firstSeq, StreamID: state.id, AckFloor: startSeq - 1, FirstSeq: state.firstSeq, LastSeq: state.lastSeq, CreatedAt: info.Created}.withPrior(info), true, nil
}

func (s *SessionConsumers) freshDelete(ctx context.Context, sessionID string, listed *jetstream.ConsumerInfo) (SessionConsumerDelete, error) {
	if consumernames.CheckKey(sessionID) != nil {
		return SessionConsumerDelete{}, nil
	}
	deleted, err := s.fresh.names.Delete(ctx, sessionID, listed)
	answer := SessionConsumerDelete{Floor: deleted.Floor, Deleted: deleted.Deleted}
	if deleted.Deleted {
		answer.Owed = owedBy(deleted.Info)
		s.forgetEnd(endOf{sessionID: sessionID})
	}
	if deleted.Info != nil {
		answer.CreatedAt = deleted.Info.Created
	}
	return answer, s.freshAnswer(sessionID, err)
}

func (s *SessionConsumers) RecordLastFloor(ctx context.Context, sessionID, name string, floor uint64, streamID string) error {
	if s.fresh == nil || streamID == "" {
		return nil
	}
	return s.freshAnswer(sessionID, s.fresh.names.RecordLastFloor(ctx, sessionID, name, floor, streamID))
}

func (s *SessionConsumers) CleanRetired(ctx context.Context, sessionID string) (int, error) {
	if s.fresh == nil {
		return 0, nil
	}
	deleted, finished, err := s.fresh.names.Cleanup(ctx, sessionID)
	s.deleteFinished(sessionID, finished)
	return deleted, s.freshAnswer(sessionID, err)
}

func (s *SessionConsumers) EndReplay(ctx context.Context, held func(name string) bool) error {
	if s.fresh == nil {
		return nil
	}
	_, err := s.fresh.store.EndReplay(ctx, held)
	return err
}

// SessionConsumerSets lists the session consumers the stream holds, by session. In the fresh mode
// a session has each consumer its metadata names, current and retired alike, and in the fixed mode
// its one consumer. complete has ListSessionConsumers' meaning: usable entries from an incomplete
// scan cannot prove another consumer absent.
func (s *SessionConsumers) SessionConsumerSets(ctx context.Context) (map[string][]*jetstream.ConsumerInfo, bool, error) {
	if s.fresh == nil {
		listed, complete, err := s.ListSessionConsumers(ctx)
		if err != nil {
			return nil, false, err
		}
		sets := make(map[string][]*jetstream.ConsumerInfo, len(listed))
		for sessionID, info := range listed {
			sets[sessionID] = []*jetstream.ConsumerInfo{info}
		}
		return sets, complete, nil
	}
	sets := map[string][]*jetstream.ConsumerInfo{}
	complete, err := s.eachListedConsumer(ctx, func(info *jetstream.ConsumerInfo) {
		if !strings.HasPrefix(info.Name, SessionConsumerNamePrefix+"~") {
			return
		}
		if sessionID := info.Config.Metadata[SessionIDMetadataKey]; sessionID != "" {
			sets[sessionID] = append(sets[sessionID], info)
		}
	})
	if err != nil {
		return nil, false, err
	}
	return sets, complete, nil
}

func (s *SessionConsumers) freshList(ctx context.Context) (map[string]*jetstream.ConsumerInfo, bool, error) {
	sets, complete, err := s.SessionConsumerSets(ctx)
	if err != nil {
		return nil, false, err
	}
	return NewestOfEach(sets), complete, nil
}

func NewestOfEach(sets map[string][]*jetstream.ConsumerInfo) map[string]*jetstream.ConsumerInfo {
	listed := make(map[string]*jetstream.ConsumerInfo, len(sets))
	for sessionID, set := range sets {
		listed[sessionID] = slices.MaxFunc(set, func(a, b *jetstream.ConsumerInfo) int { return a.Created.Compare(b.Created) })
	}
	return listed
}
