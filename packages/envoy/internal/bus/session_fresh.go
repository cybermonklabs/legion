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

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
)

const SessionConsumerNamePrefix = consumernames.SessionPrefix

const SessionIDMetadataKey = consumernames.SessionIDMetadataKey

type freshSessions struct {
	names        *consumernames.Names
	store        *consumernames.KVStore
	observe      atomic.Pointer[func(consumernames.Operation, consumernames.Outcome)]
	storeRefusal atomic.Pointer[error]
	key          atomic.Pointer[keyRefusal]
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
		Metadata:       naming.Metadata,
		CheckKey:       naming.CheckKey,
		CreateBound:    storedMessageWait,
		KeepUnreported: true,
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

func (s *SessionConsumers) ObserveNames(observe func(consumernames.Operation, consumernames.Outcome)) {
	if s.fresh != nil {
		s.fresh.observe.Store(&observe)
	}
}

func (s *SessionConsumers) SelectionHealth(ctx context.Context) error {
	if s.fresh == nil {
		return nil
	}
	if s.fresh.storeRefusal.Load() != nil {
		if err := s.CheckSelection(ctx); err != nil {
			return err
		}
	}
	if refusal := s.fresh.key.Load(); refusal != nil {
		return refusal.err
	}
	return nil
}

func (s *SessionConsumers) CheckSelection(ctx context.Context) error {
	if s.fresh == nil {
		return nil
	}
	state, err := s.fresh.store.State(ctx)
	if err == nil {
		err = consumernames.Admit(state)
	}
	switch {
	case err == nil:
		s.fresh.storeRefusal.Store(nil)
	case errors.Is(err, consumernames.ErrCutoverNotRun), consumernames.IsSelectionStateLost(err):
		s.fresh.storeRefusal.Store(&err)
	}
	return err
}

func (s *SessionConsumers) freshAnswer(sessionID string, err error) error {
	switch {
	case err == nil:
		s.fresh.storeRefusal.Store(nil)
		if refusal := s.fresh.key.Load(); refusal != nil && refusal.sessionID == sessionID {
			s.fresh.key.CompareAndSwap(refusal, nil)
		}
		return nil
	case errors.Is(err, consumernames.ErrRecordDeleted), errors.Is(err, consumernames.ErrMalformedRecord):
		s.fresh.storeRefusal.Store(nil)
		s.fresh.key.Store(&keyRefusal{sessionID: sessionID, err: err})
	case errors.Is(err, consumernames.ErrCutoverNotRun), consumernames.IsSelectionStateLost(err):
		s.fresh.storeRefusal.Store(&err)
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
	filters := SessionConsumerFilters(subjects)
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
		s.pendingMu.Lock()
		fault := s.createFault
		s.pendingMu.Unlock()
		if fault != nil {
			if err := fault(name); err != nil {
				return nil, err
			}
		}
		info, err := s.upsert(ctx, name, config, "create")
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
			LastSeq: bound.lastSeq, CreatedAt: info.Created}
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

func (s *SessionConsumers) freshFirst(sessionID string, startSeq uint64, wasStopped bool, lowered *loweredStart) func(context.Context) (consumernames.Start, error) {
	return func(ctx context.Context) (consumernames.Start, error) {
		state, err := s.streamState(ctx)
		if err != nil {
			return consumernames.Start{}, err
		}
		floor, recorded, err := s.resumeFloor(ctx, sessionID, state.id)
		if err != nil {
			return consumernames.Start{}, err
		}
		switch {
		case startSeq > 0:
			if recorded && floor+1 < startSeq {
				*lowered = loweredStart{lowered: true, asked: startSeq, floor: floor, start: floor + 1}
				return consumernames.Start{Seq: floor + 1}, nil
			}
			return consumernames.Start{Seq: startSeq}, nil
		case recorded:
			return consumernames.Start{Seq: floor + 1}, nil
		case wasStopped:
			return consumernames.Start{Seq: state.firstStart()}, nil
		}
		first, err := s.firstOwnMessage(ctx, sessionID, state.lastSeq+1)
		return consumernames.Start{Seq: first}, err
	}
}

func (s *SessionConsumers) published(ctx context.Context, sel consumernames.Selection, result SessionConsumerStart, filters []string) (SessionConsumerStart, error) {
	if result.Name == sel.Record.Current {
		return result, nil
	}
	if sel.Info == nil {
		return SessionConsumerStart{Created: true, Name: sel.Record.Current}, nil
	}
	start := foundCreated(sel.Info)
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
	sel, _, err := s.fresh.names.Ensure(ctx, sessionID, consumernames.CreateRequest{
		Create: s.freshCreate(sessionID, filters, &result, &lowered, nil),
		First:  s.freshFirst(sessionID, startSeq, wasStopped, &lowered),
		Lower:  startSeq,
	})
	if err := s.freshAnswer(sessionID, err); err != nil {
		if op := sel.Record.Op; op != nil && op.Kind == consumernames.OpCreate {
			s.closeUnanswered(sessionID, op)
		}
		return SessionConsumerStart{}, err
	}
	sel = s.closedUnanswered(sessionID, sel, consumernames.OpCreate)
	if sel.Created {
		start, err := s.published(ctx, sel, result, filters)
		if op := sel.Completed; op != nil && op.Kind == consumernames.OpReplace {
			start.Origin = CreatedByOpenRestart
		}
		if op := sel.Vanished; op != nil && op.Kind == consumernames.OpReplace {
			start.Vanished = s.vanished(sessionID, op)
		}
		return start, err
	}
	changed, err := s.update(ctx, sessionID, sel.Record.Current, sel.Info, filters)
	return SessionConsumerStart{Name: sel.Record.Current, StartSeq: sel.Info.Config.OptStartSeq, AckFloor: ackFloor(sel.Info), Updated: changed, CreatedAt: sel.Info.Created}.withPrior(sel.Info), err
}

func (s *SessionConsumers) freshCurrent(ctx context.Context, sessionID string) (consumernames.Selection, error) {
	if err := consumernames.CheckKey(sessionID); err != nil {
		return consumernames.Selection{}, s.freshAnswer(sessionID, err)
	}
	sel, err := s.fresh.names.Select(ctx, sessionID, nil)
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

// freshRestartAtFloor is RestartAtFloor in the fresh mode, and with dropRequests
// RestartAtFloorDroppingRequests. A current the restart may keep (mayKeepAtFloor: nothing awaits
// an ack and, with dropRequests, the server reports no waiting pull request for it in the info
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
// A replacement whose filter drops a subject with messages waiting on it from the sequence after
// the predecessor's floor passes them over, as the fixed mode's restart does: they are counted from
// the predecessor's info before the replace (passedOverBy), and reported to the narrowed hook once
// the replacement is published, its record's current then filtering without them, whatever the
// predecessor's delete did after. A replace that failed before its publish reports nothing, since
// the predecessor is still the current, and a round the record's conflict sends back counts again
// from the info that round reads, so one restart reports once.
//
// Its answer carries what the fixed mode's restart reports. A kept current's is keepAtFloor's. A
// replacement's names the predecessor, as info read it before the replace, as its prior consumer
// (SessionConsumerStart.PriorDelivered), and reports Redeliver where that predecessor had delivered
// messages awaiting an acknowledgement, which the replacement delivers again. So does a current
// Step 0 published or closed for a replacement that an earlier restart of this process began; one
// that another process began names no prior consumer and no Redeliver, and one that a registration
// began is CreatedByRegistration. Each is answered only once the stream is read as the one its
// start names, and is an UnconfirmedCreateError otherwise. A candidate the server already held
// names no stream, so the restart that adopts it is always one, whether or not it could give the
// consumer its filter, and the next restart keeps the consumer. So is a replacement whose consumer
// the server no longer holds, with ErrSessionConsumerNotFound as its cause.
func (s *SessionConsumers) freshRestartAtFloor(ctx context.Context, sessionID string, subjects []string, dropRequests bool) (SessionConsumerStart, error) {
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
		if err := s.freshAnswer(sessionID, err); err != nil {
			s.closeUnanswered(sessionID, sel.Record.Op)
			return SessionConsumerStart{}, err
		}
		if sel.Record.Current == "" || sel.Missing {
			missing := fmt.Errorf("%w: session %s", ErrSessionConsumerNotFound, sessionID)
			if op := sel.Vanished; op != nil && op.Kind == consumernames.OpReplace {
				return SessionConsumerStart{}, &UnconfirmedCreateError{Start: *s.vanished(sessionID, op), cause: missing}
			}
			s.forgetReplace(sessionID)
			return SessionConsumerStart{}, missing
		}
		sel = s.closedUnanswered(sessionID, sel, consumernames.OpReplace)
		sel = s.closedUnanswered(sessionID, sel, consumernames.OpCreate)
		if sel.Created {
			return s.publishedOnItsStream(ctx, sel, result, filters)
		}
		name, info := sel.Record.Current, sel.Info
		if mayKeepAtFloor(info, dropRequests) {
			start, kept, past, err := s.keepAtFloor(ctx, sessionID, name, info, filters, stream)
			if err != nil || kept {
				if kept {
					s.forgetReplace(sessionID)
				}
				start.Name = name
				return start, err
			}
			if past != nil {
				judged = *past
			}
		}
		startSeq := ackFloor(info) + 1
		passedOver, err := s.passedOverBy(ctx, name, info, filters, startSeq)
		if err != nil {
			return SessionConsumerStart{}, err
		}
		s.beganReplace(ctx, sessionID, info)
		replaced, err := s.fresh.names.Replace(ctx, sel, startSeq, create)
		if errors.Is(err, consumernames.ErrConflict) {
			if conflicts++; conflicts <= consumernames.MaxConflicts {
				continue
			}
		}
		if err := s.freshAnswer(sessionID, err); err != nil {
			s.closeUnanswered(sessionID, replaced.Record.Op)
			return SessionConsumerStart{}, err
		}
		s.reportNarrowed(sessionID, passedOver)
		return s.publishedOnItsStream(ctx, replaced, result, filters)
	}
}

func (s *SessionConsumers) publishedOnItsStream(ctx context.Context, sel consumernames.Selection, result SessionConsumerStart, filters []string) (SessionConsumerStart, error) {
	start, err := s.published(ctx, sel, result, filters)
	if op := sel.Completed; op.Kind == consumernames.OpCreate {
		start.Origin = CreatedByRegistration
	} else {
		start = s.completed(sel.Logical, op, start)
	}
	if err != nil {
		return SessionConsumerStart{}, &UnconfirmedCreateError{Start: start, cause: err}
	}
	return s.confirmCreated(ctx, start)
}

func (s *SessionConsumers) completed(sessionID string, op *consumernames.Op, start SessionConsumerStart) SessionConsumerStart {
	if began := s.takeReplace(sessionID).began; began.Name != "" && began.Name == op.Old {
		return start.replacing(began)
	}
	return start
}

func (s *SessionConsumers) vanished(sessionID string, op *consumernames.Op) *SessionConsumerStart {
	start := s.completed(sessionID, op, SessionConsumerStart{Created: true, Name: op.Candidate})
	return &start
}

func (s *SessionConsumers) freshKeepListed(ctx context.Context, sessionID string, subjects []string, info *jetstream.ConsumerInfo) (SessionConsumerStart, bool, error) {
	filters, err := freshTarget(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	if info == nil || info.NumAckPending != 0 {
		return SessionConsumerStart{}, false, nil
	}
	if _, changed := s.updated(info.Config, filters); changed {
		return SessionConsumerStart{}, false, nil
	}
	sel, err := s.fresh.names.Resolve(ctx, sessionID)
	if err := s.freshAnswer(sessionID, err); err != nil {
		return SessionConsumerStart{}, false, err
	}
	if sel.Record.Op != nil || sel.Record.Current != info.Name || s.replaceUnreported(sessionID) {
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
	return SessionConsumerStart{Name: info.Name, StartSeq: startSeq, Gap: startSeq < state.firstSeq, StreamID: state.id, AckFloor: startSeq - 1, LastSeq: state.lastSeq, CreatedAt: info.Created}.withPrior(info), true, nil
}

func (s *SessionConsumers) freshDelete(ctx context.Context, sessionID string, listed *jetstream.ConsumerInfo) (SessionConsumerDelete, error) {
	if consumernames.CheckKey(sessionID) != nil {
		return SessionConsumerDelete{}, nil
	}
	deleted, err := s.fresh.names.Delete(ctx, sessionID, listed)
	answer := SessionConsumerDelete{Floor: deleted.Floor, Deleted: deleted.Deleted}
	op := deleted.Completed
	if op == nil {
		found := s.closedUnanswered(sessionID, consumernames.Selection{Info: deleted.Info}, consumernames.OpReplace)
		op = found.Completed
	}
	switch {
	case op != nil:
		recreated := SessionConsumerStart{Created: true, Name: op.Candidate}
		if info := deleted.Info; info != nil && info.Name == op.Candidate {
			recreated = foundCreated(info)
		}
		recreated = s.completed(sessionID, op, recreated)
		recreated.Origin = CreatedByRestart
		answer.Recreated = &recreated
	case err != nil && deleted.Open != nil && deleted.Open.Kind == consumernames.OpReplace:
		s.closeUnanswered(sessionID, deleted.Open)
	case err == nil:
		s.forgetReplace(sessionID)
	}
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
	deleted, err := s.fresh.names.Cleanup(ctx, sessionID)
	return deleted, s.freshAnswer(sessionID, err)
}

func (s *SessionConsumers) EndReplay(ctx context.Context, held func(name string) bool) error {
	if s.fresh == nil {
		return nil
	}
	_, err := s.fresh.store.EndReplay(ctx, held)
	return err
}

func (s *SessionConsumers) SessionConsumerSets(ctx context.Context) (map[string][]*jetstream.ConsumerInfo, error) {
	if s.fresh == nil {
		listed, err := s.ListSessionConsumers(ctx)
		if err != nil {
			return nil, err
		}
		sets := make(map[string][]*jetstream.ConsumerInfo, len(listed))
		for sessionID, info := range listed {
			sets[sessionID] = []*jetstream.ConsumerInfo{info}
		}
		return sets, nil
	}
	sets := map[string][]*jetstream.ConsumerInfo{}
	err := s.eachListedConsumer(ctx, func(info *jetstream.ConsumerInfo) {
		if !strings.HasPrefix(info.Name, SessionConsumerNamePrefix+"~") {
			return
		}
		if sessionID := info.Config.Metadata[SessionIDMetadataKey]; sessionID != "" {
			sets[sessionID] = append(sets[sessionID], info)
		}
	})
	if err != nil {
		return nil, err
	}
	return sets, nil
}

func (s *SessionConsumers) freshList(ctx context.Context) (map[string]*jetstream.ConsumerInfo, error) {
	sets, err := s.SessionConsumerSets(ctx)
	if err != nil {
		return nil, err
	}
	return NewestOfEach(sets), nil
}

func NewestOfEach(sets map[string][]*jetstream.ConsumerInfo) map[string]*jetstream.ConsumerInfo {
	listed := make(map[string]*jetstream.ConsumerInfo, len(sets))
	for sessionID, set := range sets {
		listed[sessionID] = slices.MaxFunc(set, func(a, b *jetstream.ConsumerInfo) int { return a.Created.Compare(b.Created) })
	}
	return listed
}
