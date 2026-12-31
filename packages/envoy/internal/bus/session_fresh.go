package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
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
	return r.client.requestConfirmedMsg(ctx, msg)
}

type ConnRequester struct{ Conn *nats.Conn }

func (r ConnRequester) Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return RequestConfirmedMsgOnConn(ctx, r.Conn, msg)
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
		Adopt: func(ctx context.Context, sessionID string, info *jetstream.ConsumerInfo) error {
			return s.client.ConsumerAdoptable(ctx, info.Name, s.freshConfig(info.Name, sessionID, info.Config.OptStartSeq, nil))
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
// session consumer handles deleted by finishing a delete an earlier call left open, a delete the
// server accepted (consumernames Selection.Deleted): Ensure, EnsureAfterStop, Prepare, Info,
// UpdateFilter, RestartAtFloor, RestartAtFloorDroppingRequests, KeepListed and CleanRetired, each
// once the selection step that finished it has returned, whatever the call answers after it, and
// SessionReadFloor, whose Info is made on a handle of c's own, unless ReadSessionConsumersThrough
// gave c another client's, whose hook it then tells. Delete is not among them: its answer
// carries that delete as its own (SessionConsumerDelete.Deleted). Every handle on c tells this one
// hook, so no handle the client makes for itself finishes a delete that no hook decides. finished
// runs on the caller's goroutine, which can hold the caller's locks, so it must return at once. A
// delete finished before the hook is set is told to none, so a caller sets it before its first
// call on c, as it sets ObserveNames. Nothing calls it in the fixed mode, which keeps no record.
func (c *Client) SetDeleteFinished(finished func(sessionID string)) {
	c.deleteFinished.Store(&finished)
}

// SetDeleteFinished sets the hook of s's client (Client.SetDeleteFinished), which every handle on
// that client tells.
func (s *SessionConsumers) SetDeleteFinished(finished func(sessionID string)) {
	s.client.SetDeleteFinished(finished)
}

func (s *SessionConsumers) deleteFinished(sessionID string, deleted *consumernames.Deletion) {
	if deleted == nil {
		return
	}
	if finished := s.client.deleteFinished.Load(); finished != nil {
		(*finished)(sessionID)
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

func (s *SessionConsumers) freshCreate(sessionID string, filters []string, result *SessionConsumerStart, lowered *loweredStart, judged *judgedEnd) consumernames.CreateFunc {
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
			if bound, clamped, err = s.pastStreamEnd(ctx, sessionID, state, startSeq); err != nil {
				return nil, err
			}
		}
		if clamped {
			startSeq = bound.firstStart()
		}
		config := s.freshConfig(name, sessionID, startSeq, filters)
		info, err := s.createUnlessFaulted(ctx, name, config)
		if errors.Is(err, ErrConsumerLimitReached) {
			return nil, fmt.Errorf("%w: %w", consumernames.ErrConsumerLimit, err)
		}
		if err != nil {
			return nil, err
		}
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
		*result = SessionConsumerStart{Created: true, Name: name, StartSeq: startSeq, Gap: startSeq < bound.firstSeq, Clamped: clamped, StreamID: bound.id, AckFloor: startSeq - 1,
			FirstSeq: bound.firstSeq, LastSeq: bound.lastSeq, CreatedAt: info.Created}
		return info, nil
	}
}

func (s *SessionConsumers) freshConfig(name, sessionID string, startSeq uint64, filters []string) jetstream.ConsumerConfig {
	config := jetstream.ConsumerConfig{
		Durable:       name,
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:   startSeq,
		Metadata:      sessionConsumerMetadata(sessionID),
	}
	s.applySettings(&config, filters)
	return config
}

type loweredStart struct {
	lowered             bool
	asked, floor, start uint64
}

func (s *SessionConsumers) freshFirst(sessionID string, startSeq uint64, wasStopped bool, lowered *loweredStart, judged *judgedEnd) func(context.Context) (consumernames.Start, error) {
	if selectedControl == "fresh-names-ignore-owed" {
		return s.freshFirstControlFreshNamesIgnoreOwed(sessionID, startSeq, wasStopped, lowered, judged)
	}
	if selectedControl == "past-the-end-is-lowered" {
		return s.freshFirstControlPastTheEndIsLowered(sessionID, startSeq, wasStopped, lowered, judged)
	}
	if selectedControl == "resume-record-is-lowered" {
		return s.freshFirstControlResumeRecordIsLowered(sessionID, startSeq, wasStopped, lowered, judged)
	}
	return func(ctx context.Context) (consumernames.Start, error) {
		state, err := s.streamState(ctx)
		if err != nil {
			return consumernames.Start{}, err
		}
		floor, recorded, err := s.resumeFloor(ctx, sessionID, state.id)
		if err != nil {
			return consumernames.Start{}, err
		}
		first := startSeq
		switch {
		case startSeq > 0:
			if recorded && floor+1 < startSeq {
				*lowered = loweredStart{lowered: true, asked: startSeq, floor: floor, start: floor + 1}
				return consumernames.Start{Seq: floor + 1}, nil
			}
			if recorded {
				return consumernames.Start{Seq: startSeq}, nil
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
	changed, err := s.update(ctx, sel.Logical, sel.Record.Current, sel.Info, filters)
	start.Updated = changed
	return start, err
}

func (s *SessionConsumers) freshEnsure(ctx context.Context, sessionID string, subjects []string, startSeq uint64, wasStopped bool) (SessionConsumerStart, error) {
	filters, err := freshTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	var result SessionConsumerStart
	var lowered loweredStart
	var judged judgedEnd
	sel, created, err := s.fresh.names.Ensure(ctx, sessionID, consumernames.CreateRequest{
		Create: s.freshCreate(sessionID, filters, &result, &lowered, &judged),
		First:  s.freshFirst(sessionID, startSeq, wasStopped, &lowered, &judged),
		Lower:  startSeq,
	})
	s.deleteFinished(sessionID, sel.Deleted)
	if err := s.freshAnswer(sessionID, err); err != nil {
		return SessionConsumerStart{}, err
	}
	if created {
		return s.published(ctx, sel, result, filters)
	}
	changed, err := s.update(ctx, sessionID, sel.Record.Current, sel.Info, filters)
	return SessionConsumerStart{Name: sel.Record.Current, StartSeq: sel.Info.Config.OptStartSeq, AckFloor: ackFloor(sel.Info), Updated: changed, CreatedAt: sel.Info.Created}.withPrior(sel.Info), err
}

func (s *SessionConsumers) freshCurrent(ctx context.Context, sessionID string) (consumernames.Selection, error) {
	if err := consumernames.CheckKey(sessionID); err != nil {
		return consumernames.Selection{}, s.freshAnswer(sessionID, err)
	}
	sel, err := s.fresh.names.Select(ctx, sessionID)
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
// variant of it that gives that value. A current the restart may keep (recreateBeforeKeep and keepAtFloor, on the info
// Names read) is kept as keepAtFloor keeps it; any other is replaced by a fresh consumer at the
// sequence after its floor, which Names saves before anything is deleted, and the predecessor is
// deleted only after the replacement is published, its waiting pull requests with it
// (RestartAtFloorDroppingRequests). A session whose record selects no current, or whose current
// the server no longer holds, is ErrSessionConsumerNotFound, and the restart creates nothing: the
// session's next registration creates it (freshEnsure), as the fixed mode's restart leaves a
// consumer it finds missing with no pending start. The fresh mode's pending start is an open
// operation in the record, such as a replace whose candidate's create failed or was lost, its
// start saved: Step 0 settles it with this restart's create (consumernames Names.SelectExisting),
// adopting the candidate where the server holds it and else creating a fresh one at that start,
// whether or not the server still holds the current.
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
// pending: no prior consumer and no Redeliver.
func (s *SessionConsumers) freshRestartAtFloor(ctx context.Context, sessionID string, subjects []string, drops restartDrops) (SessionConsumerStart, error) {
	filters, err := freshTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, err
	}
	var result SessionConsumerStart
	var judged judgedEnd
	create := s.freshCreate(sessionID, filters, &result, nil, &judged)
	for conflicts := 0; ; {
		judged = judgedEnd{}
		stream := s.joinStreamRead()
		sel, err := s.fresh.names.SelectExisting(ctx, sessionID, create)
		s.deleteFinished(sessionID, sel.Deleted)
		if err := s.freshAnswer(sessionID, err); err != nil {
			return SessionConsumerStart{}, err
		}
		if sel.Record.Current == "" || sel.Missing {
			return SessionConsumerStart{}, fmt.Errorf("%w: session %s", ErrSessionConsumerNotFound, sessionID)
		}
		if sel.Created {
			return s.published(ctx, sel, result, filters)
		}
		name, info := sel.Record.Current, sel.Info
		cause := s.recreateBeforeKeep(info, filters, drops)
		if cause == "" {
			start, why, past, err := s.keepAtFloor(ctx, sessionID, name, info, filters, stream)
			if err != nil || why == "" {
				start.Name = name
				return start, err
			}
			if cause = why; past != nil {
				judged = *past
			}
		}
		s.logRecreate(sessionID, info, cause)
		startSeq := ackFloor(info) + 1
		replaced, err := s.fresh.names.Replace(ctx, sel, startSeq, create)
		if errors.Is(err, consumernames.ErrConflict) {
			if conflicts++; conflicts <= consumernames.MaxConflicts {
				continue
			}
		}
		if err := s.freshAnswer(sessionID, err); err != nil {
			return SessionConsumerStart{}, err
		}
		s.reportNarrowed(sessionID, s.droppedFilterSubjects(info.Config, filters))
		start, err := s.published(ctx, replaced, result, filters)
		if err != nil {
			return start, err
		}
		start.Redeliver = info.NumAckPending > 0
		return start.withPrior(info), nil
	}
}

func (s *SessionConsumers) freshKeepListed(ctx context.Context, sessionID string, subjects []string, info *jetstream.ConsumerInfo) (SessionConsumerStart, bool, error) {
	filters, err := freshTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	if info == nil || info.NumAckPending != 0 {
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
	if startSeq > state.lastSeq+1 {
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
	if deleted.Deleted && deleted.Info != nil {
		answer.Owed = deleted.Info.NumPending + uint64(deleted.Info.NumAckPending)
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

func (s *SessionConsumers) freshFirstControlFreshNamesIgnoreOwed(sessionID string, startSeq uint64, wasStopped bool, lowered *loweredStart, judged *judgedEnd) func(context.Context) (consumernames.Start, error) {
	return func(ctx context.Context) (consumernames.Start, error) {
		state, err := s.streamState(ctx)
		if err != nil {
			return consumernames.Start{}, err
		}
		floor, recorded, err := s.resumeFloor(ctx, sessionID, state.id)
		if err != nil {
			return consumernames.Start{}, err
		}
		first := startSeq
		switch {
		case startSeq > 0:
			if recorded && floor+1 < startSeq {
				*lowered = loweredStart{lowered: true, asked: startSeq, floor: floor, start: floor + 1}
				return consumernames.Start{Seq: floor + 1}, nil
			}
			if recorded {
				return consumernames.Start{Seq: startSeq}, nil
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
		return consumernames.Start{Seq: first}, err
	}
}

func (s *SessionConsumers) freshFirstControlPastTheEndIsLowered(sessionID string, startSeq uint64, wasStopped bool, lowered *loweredStart, judged *judgedEnd) func(context.Context) (consumernames.Start, error) {
	return func(ctx context.Context) (consumernames.Start, error) {
		state, err := s.streamState(ctx)
		if err != nil {
			return consumernames.Start{}, err
		}
		floor, recorded, err := s.resumeFloor(ctx, sessionID, state.id)
		if err != nil {
			return consumernames.Start{}, err
		}
		first := startSeq
		switch {
		case startSeq > 0:
			if recorded && floor+1 < startSeq {
				*lowered = loweredStart{lowered: true, asked: startSeq, floor: floor, start: floor + 1}
				return consumernames.Start{Seq: floor + 1}, nil
			}
			if recorded {
				return consumernames.Start{Seq: startSeq}, nil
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
		if past && first == 0 {
			*judged = judgedEnd{seq: first, read: bound}
			return consumernames.Start{Seq: first}, nil
		}
		first, err = s.startAtOwed(ctx, sessionID, bound, first)
		return consumernames.Start{Seq: first}, err
	}
}

func (s *SessionConsumers) freshFirstControlResumeRecordIsLowered(sessionID string, startSeq uint64, wasStopped bool, lowered *loweredStart, judged *judgedEnd) func(context.Context) (consumernames.Start, error) {
	return func(ctx context.Context) (consumernames.Start, error) {
		state, err := s.streamState(ctx)
		if err != nil {
			return consumernames.Start{}, err
		}
		floor, recorded, err := s.resumeFloor(ctx, sessionID, state.id)
		if err != nil {
			return consumernames.Start{}, err
		}
		first := startSeq
		switch {
		case startSeq > 0:
			if recorded && floor+1 < startSeq {
				*lowered = loweredStart{lowered: true, asked: startSeq, floor: floor, start: floor + 1}
				return consumernames.Start{Seq: floor + 1}, nil
			}
		case recorded:
			first = floor + 1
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
