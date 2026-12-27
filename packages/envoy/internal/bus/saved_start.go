package bus

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/id"
)

const (
	// SavedStartAge is the least age the repairs bucket may give its records: the notification
	// stream's own, so a saved start outlives every message it stands for.
	SavedStartAge = 72 * time.Hour
	// SavedStartClearAfter is how long a restart that ended well leaves its record standing: over
	// three times the longest registration, so that one under way on another listener, which found
	// no consumer before the restart's create, still reads it.
	SavedStartClearAfter = 30 * time.Second
)

const (
	savedStartAnswerWait = time.Second
	savedStartClearWait  = 5 * time.Second
	savedStartGivesWayAt = 3
	savedStartMarkerLife = time.Minute

	savedStartStream   = "KV_" + ConsumerRepairsBucket
	savedStartSubjects = "$KV." + ConsumerRepairsBucket + ".restart."
)

var errNoStartStore = errors.New("bus: this listener has no store of saved starts")

// ErrStartStoreUnknown is an answer of the store of saved starts that leaves open what it holds:
// none at all, or any error but the two that say this listener has no such store (its stream is
// not found, or the grant refuses the call).
var ErrStartStoreUnknown = errors.New("bus: the store of saved starts gave no usable answer")

type savedStart struct {
	Start    uint64 `json:"start"`
	StreamID string `json:"stream_id"`
	LastSeq  uint64 `json:"last_seq"`
}

type startStore struct {
	client   *Client
	logger   *slog.Logger
	listener string
	life     time.Duration
	consumer func(ctx context.Context, sessionID string) (*jetstream.ConsumerInfo, error)

	ctx   context.Context
	stop  context.CancelFunc
	calls sync.WaitGroup

	mu       sync.Mutex
	create   *bucketCreate
	mayMake  bool
	missing  bool
	judged   bool
	unused   bool
	expires  bool
	saves    uint64
	sessions map[string]*sessionStarts
}

type sessionStarts struct {
	unknown   int
	save      uint64
	stands    bool
	confirmed bool
	doubted   bool
	own       savedStart
	created   time.Time
	revision  uint64
	clear     clock.Timer
}

type bucketCreate struct {
	done chan struct{}
	err  error
}

func newStartStore(s *SessionConsumers) *startStore {
	ctx, stop := context.WithCancel(context.Background())
	return &startStore{
		client: s.client, logger: s.logger, listener: id.New(), life: savedStartMarkerLife, consumer: s.Info,
		ctx: ctx, stop: stop, mayMake: !s.client.startStoreMadeElsewhere, sessions: map[string]*sessionStarts{},
	}
}

func (st *startStore) close() {
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.stop()
	for _, session := range st.sessions {
		session.stopClear()
	}
}

func (st *startStore) awaitEnd() {
	if st != nil {
		st.calls.Wait()
	}
}

func (st *startStore) find(ctx context.Context, save bool) error {
	st.mu.Lock()
	judged, mayMake := st.judged, st.mayMake
	st.mu.Unlock()
	if judged {
		return nil
	}
	looked := make(chan error, 1)
	if !st.call(func() { looked <- st.look() }) {
		return fmt.Errorf("%w: %w", ErrStartStoreUnknown, st.ctx.Err())
	}
	var err error
	select {
	case err = <-looked:
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrStartStoreUnknown, ctx.Err())
	}
	switch {
	case !errors.Is(err, errNoStartStore):
		return err
	case !mayMake:
		st.leaveMissing("this listener may not make its bucket")
		return err
	case !save:
		return err
	}
	return st.awaitBucket(ctx)
}

func (st *startStore) call(ask func()) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.ctx.Err() != nil {
		return false
	}
	st.calls.Go(ask)
	return true
}

func (st *startStore) awaitBucket(ctx context.Context) error {
	st.mu.Lock()
	if st.judged {
		st.mu.Unlock()
		return nil
	}
	create := st.create
	if create == nil && st.ctx.Err() == nil {
		create = &bucketCreate{done: make(chan struct{})}
		st.create = create
		st.calls.Go(func() {
			defer close(create.done)
			create.err = st.makeBucket()
			st.mu.Lock()
			defer st.mu.Unlock()
			st.create = nil
		})
	}
	st.mu.Unlock()
	if create == nil {
		return fmt.Errorf("%w: %w", ErrStartStoreUnknown, st.ctx.Err())
	}
	select {
	case <-create.done:
		return create.err
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrStartStoreUnknown, ctx.Err())
	}
}

func (st *startStore) look() error {
	bucket, err := st.bucketInfo()
	switch {
	case err == nil:
		st.judge(bucket)
	case errors.Is(err, ErrPublishDenied):
		st.leaveUnused(refusedByTheGrant, slog.String("error", err.Error()))
	default:
		return err
	}
	return nil
}

func (st *startStore) makeBucket() error {
	ctx, cancel := st.client.ownClock().WithTimeout(st.ctx, st.client.streamReadWait())
	defer cancel()
	err := st.createBucket(ctx)
	var refused *jetstream.APIError
	switch {
	case err == nil:
		st.found(true)
		return nil
	case errors.As(err, &refused) && refused.ErrorCode == jetstream.JSErrCodeStreamNameInUse:
		return st.look()
	case errors.Is(err, ErrPublishDenied):
		st.mu.Lock()
		st.mayMake = false
		st.mu.Unlock()
		st.leaveMissing("this listener's grant refuses the create of its bucket")
		return fmt.Errorf("%w: %w", errNoStartStore, err)
	case errors.As(err, &refused) && refused.ErrorCode != clusterNotAvailable:
		st.leaveMissing("its bucket could not be made: " + err.Error())
		return fmt.Errorf("%w: its bucket could not be made: %s", errNoStartStore, err.Error())
	default:
		return fmt.Errorf("%w: make its bucket: %w", ErrStartStoreUnknown, err)
	}
}

type startBucketInfo struct {
	Config struct {
		MaxAge            time.Duration `json:"max_age"`
		MaxMsgsPerSubject int64         `json:"max_msgs_per_subject"`
		AllowMsgTTL       bool          `json:"allow_msg_ttl"`
	} `json:"config"`
	Error *jetstream.APIError `json:"error"`
}

func (st *startStore) bucketInfo() (startBucketInfo, error) {
	ctx, cancel := st.client.ownClock().WithTimeout(st.ctx, st.client.streamReadWait())
	defer cancel()
	var info startBucketInfo
	err := st.ask(ctx, jsAPI("STREAM.INFO", savedStartStream), nil, nil, &info)
	if err == nil && info.Error != nil {
		err = info.Error
	}
	return info, startStoreAnswer(err)
}

func (st *startStore) judge(bucket startBucketInfo) {
	if (bucket.Config.MaxAge != 0 && bucket.Config.MaxAge < SavedStartAge) || bucket.Config.MaxMsgsPerSubject != 1 {
		st.leaveUnused("its bucket gives its records another age or keeps another number of values for each key",
			slog.String("max_age", bucket.Config.MaxAge.String()), slog.String("least_max_age", SavedStartAge.String()),
			slog.Int64("values_per_key", bucket.Config.MaxMsgsPerSubject))
		return
	}
	st.found(bucket.Config.AllowMsgTTL)
}

func (st *startStore) found(expires bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.judged, st.missing, st.expires = true, false, expires
}

func (st *startStore) markersExpire() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.expires
}

func (st *startStore) leaveMissing(why string) {
	st.mu.Lock()
	again := st.missing
	st.missing, st.judged = true, st.unused
	st.mu.Unlock()
	if !again {
		st.logger.Warn("the store of saved starts is missing: "+why+"; a relay restart keeps its start in memory alone until it stands",
			slog.String("bucket", ConsumerRepairsBucket))
	}
}

const refusedByTheGrant = "this listener's grant refuses it"

func (st *startStore) leaveUnused(why string, details ...any) {
	st.mu.Lock()
	again := st.unused
	st.judged, st.unused = true, true
	st.mu.Unlock()
	if again {
		return
	}
	st.logger.Warn("the store of saved starts is not used until this listener starts again: "+why+"; a relay restart keeps its start in memory alone",
		append([]any{slog.String("bucket", ConsumerRepairsBucket)}, details...)...)
}

func (st *startStore) createBucket(ctx context.Context) error {
	version, err := ServerVersion(st.client.Connection())
	if err != nil {
		return err
	}
	config, err := bucketStreamConfig(&nats.KeyValueConfig{
		Bucket: ConsumerRepairsBucket, History: 1, TTL: SavedStartAge, Storage: nats.FileStorage, Replicas: st.client.replicas,
	}, version)
	if err != nil {
		return err
	}
	config.AllowMsgTTL = true
	data, err := json.Marshal(config)
	if err != nil {
		return err
	}
	var made startBucketInfo
	if err := st.ask(ctx, jsAPI("STREAM.CREATE", savedStartStream), nil, data, &made); err != nil {
		return err
	}
	if made.Error != nil {
		return made.Error
	}
	return nil
}

func (st *startStore) ask(ctx context.Context, subject string, header nats.Header, data []byte, answer any) error {
	reply, err := st.client.requestConfirmedMsg(ctx, &nats.Msg{Subject: subject, Header: header, Data: data})
	if err != nil {
		return err
	}
	if err := json.Unmarshal(reply.Data, answer); err != nil {
		return fmt.Errorf("read the answer of %s: %w", subject, err)
	}
	return nil
}

func startStoreAnswer(err error) error {
	var refused *jetstream.APIError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrPublishDenied):
		return fmt.Errorf("%w: %w", errNoStartStore, err)
	case !errors.As(err, &refused):
		return fmt.Errorf("%w: %w", ErrStartStoreUnknown, err)
	case refused.ErrorCode == jetstream.JSErrCodeStreamNotFound:
		return fmt.Errorf("%w: %w", errNoStartStore, err)
	default:
		return fmt.Errorf("%w: %s", ErrStartStoreUnknown, err.Error())
	}
}

func savedStartKeys(sessionID string) string {
	return savedStartSubjects + base64.RawURLEncoding.EncodeToString([]byte(sessionID)) + "."
}

func (st *startStore) ownKey(sessionID string) string { return savedStartKeys(sessionID) + st.listener }

func (st *startStore) usable() bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return !st.unused
}

func (st *startStore) sessionLocked(sessionID string) *sessionStarts {
	session := st.sessions[sessionID]
	if session == nil {
		session = &sessionStarts{}
		st.sessions[sessionID] = session
	}
	return session
}

func (st *startStore) dropIdleLocked(sessionID string) {
	if session := st.sessions[sessionID]; session != nil && session.unknown == 0 && !session.stands {
		session.stopClear()
		delete(st.sessions, sessionID)
	}
}

func (session *sessionStarts) stopClear() {
	if session.clear != nil {
		session.clear.Stop()
		session.clear = nil
	}
}

func (st *startStore) countAnswer(ctx context.Context, sessionID string, err error) int {
	if ctx.Err() != nil {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.countAnswerLocked(sessionID, err)
}

func (st *startStore) countAnswerLocked(sessionID string, err error) int {
	session := st.sessionLocked(sessionID)
	if errors.Is(err, ErrStartStoreUnknown) {
		session.unknown++
		return session.unknown
	}
	session.unknown = 0
	st.dropIdleLocked(sessionID)
	return 0
}

func (st *startStore) countUnknown(ctx context.Context, sessionID string) int {
	if st == nil {
		return savedStartGivesWayAt
	}
	return st.countAnswer(ctx, sessionID, ErrStartStoreUnknown)
}

func (st *startStore) save(ctx context.Context, sessionID string, created time.Time, start savedStart) (uint64, uint64, error) {
	if !st.usable() {
		return start.Start, 0, nil
	}
	st.mu.Lock()
	session := st.sessionLocked(sessionID)
	session.stopClear()
	st.saves++
	save := st.saves
	session.save = save
	same := session.stands && session.created.Equal(created) && session.own.StreamID == start.StreamID
	if same {
		start.Start = min(start.Start, session.own.Start)
	}
	stood := same && session.confirmed && session.own.Start <= start.Start
	unknown := session.unknown
	st.mu.Unlock()
	if unknown >= savedStartGivesWayAt-1 {
		st.stored(sessionID, save, created, start, 0, stood)
		st.logger.Warn("a relay restart goes on without waiting for its saved start: the store of saved starts gave no usable answer before",
			slog.String("session_id", sessionID), slog.Uint64("start", start.Start), slog.Int("unknown_answers", unknown))
		st.call(func() { st.saveMeanwhile(sessionID, save, start) })
		return start.Start, save, nil
	}

	revision, err := st.write(ctx, sessionID, save, start)
	if !st.usable() {
		return start.Start, 0, nil
	}
	if err != nil && ctx.Err() != nil {
		st.stored(sessionID, save, created, start, 0, stood)
		return start.Start, save, ctx.Err()
	}
	st.countAnswer(ctx, sessionID, err)
	switch {
	case err == nil:
		st.stored(sessionID, save, created, start, revision, true)
		return start.Start, save, nil
	case errors.Is(err, errNoStartStore):
		return start.Start, 0, nil
	default:
		st.stored(sessionID, save, created, start, 0, stood)
		return start.Start, save, fmt.Errorf("bus: save the restart's start %d of session %q: %w", start.Start, sessionID, err)
	}
}

func (st *startStore) saveMeanwhile(sessionID string, save uint64, start savedStart) {
	revision, err := st.write(st.ctx, sessionID, save, start)
	st.mu.Lock()
	defer st.mu.Unlock()
	session := st.sessions[sessionID]
	if session == nil || session.save != save || st.unused {
		return
	}
	if err == nil {
		session.confirmed, session.revision = true, revision
	}
	st.countAnswerLocked(sessionID, err)
}

func (st *startStore) confirms(sessionID string, save uint64) bool {
	if st == nil || save == 0 {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	session := st.sessions[sessionID]
	return session != nil && session.save == save && session.confirmed
}

func (st *startStore) stored(sessionID string, save uint64, created time.Time, start savedStart, revision uint64, confirmed bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	session := st.sessionLocked(sessionID)
	session.save, session.stands, session.confirmed = save, true, confirmed
	session.own, session.created, session.revision = start, created, revision
}

func (st *startStore) write(ctx context.Context, sessionID string, save uint64, start savedStart) (uint64, error) {
	data, err := json.Marshal(start)
	if err != nil {
		return 0, err
	}
	ctx, cancel := st.client.ownClock().WithTimeout(ctx, savedStartAnswerWait)
	defer cancel()
	if err := st.find(ctx, true); err != nil {
		return 0, err
	}
	if !st.usable() || !st.newest(sessionID, save) {
		return 0, nil
	}
	revision, err := st.put(ctx, st.ownKey(sessionID), nil, data)
	if errors.Is(err, nats.ErrNoResponders) {
		var bucket startBucketInfo
		if asked := st.ask(ctx, jsAPI("STREAM.INFO", savedStartStream), nil, nil, &bucket); asked != nil {
			err = asked
		} else if bucket.Error != nil {
			err = bucket.Error
		}
	}
	return revision, st.answer(err)
}

func (st *startStore) answer(err error) error {
	err = startStoreAnswer(err)
	switch {
	case errors.Is(err, ErrPublishDenied):
		st.leaveUnused(refusedByTheGrant, slog.String("error", err.Error()))
	case errors.Is(err, errNoStartStore):
		st.leaveMissing("its bucket is gone")
	}
	return err
}

func (st *startStore) newest(sessionID string, save uint64) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	session := st.sessions[sessionID]
	return session != nil && session.save == save
}

func (st *startStore) put(ctx context.Context, subject string, header nats.Header, data []byte) (uint64, error) {
	var stored struct {
		Seq   uint64              `json:"seq"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := st.ask(ctx, subject, header, data, &stored); err != nil {
		return 0, err
	}
	if stored.Error != nil {
		return 0, stored.Error
	}
	if stored.Seq == 0 {
		return 0, fmt.Errorf("the write of %s was acknowledged with no sequence", subject)
	}
	return stored.Seq, nil
}

type startMessage struct {
	Seq    uint64 `json:"seq"`
	Header []byte `json:"hdrs"`
	Data   []byte `json:"data"`
}

func (st *startStore) message(ctx context.Context, request any) (*startMessage, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Message *startMessage       `json:"message"`
		Error   *jetstream.APIError `json:"error"`
	}
	err = st.ask(ctx, jsAPI("STREAM.MSG.GET", savedStartStream), nil, data, &answer)
	switch {
	case err != nil:
		return nil, st.answer(err)
	case answer.Error != nil && answer.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
		return nil, nil
	case answer.Error != nil:
		return nil, st.answer(answer.Error)
	case answer.Message == nil:
		return nil, st.answer(errors.New("the answer holds no message"))
	}
	return answer.Message, nil
}

func (m *startMessage) cleared() (bool, error) {
	if len(m.Header) == 0 {
		return false, nil
	}
	header, err := nats.DecodeHeadersMsg(m.Header)
	if err != nil {
		return false, err
	}
	return kvOperation(header) != nats.KeyValuePut, nil
}

func (st *startStore) read(ctx context.Context, sessionID, streamID string, goesOn bool) ([]savedStart, int, error) {
	if !st.usable() {
		return nil, 0, nil
	}
	starts, err := st.walk(ctx, sessionID, streamID, goesOn)
	if !st.usable() {
		return nil, 0, nil
	}
	unknown := st.countAnswer(ctx, sessionID, err)
	if errors.Is(err, errNoStartStore) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, unknown, fmt.Errorf("bus: read the saved starts of session %q: %w", sessionID, err)
	}
	return starts, 0, nil
}

func (st *startStore) walk(ctx context.Context, sessionID, streamID string, goesOn bool) ([]savedStart, error) {
	within := func(ask func(ctx context.Context) error) error {
		if !goesOn {
			return ask(ctx)
		}
		limited, cancel := st.client.ownClock().WithTimeout(ctx, savedStartAnswerWait)
		defer cancel()
		return ask(limited)
	}
	err := within(func(ctx context.Context) error { return st.find(ctx, false) })
	if err != nil || !st.usable() {
		return nil, err
	}
	var starts []savedStart
	next := struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{Seq: 1, NextFor: savedStartKeys(sessionID) + ">"}
	for {
		var message *startMessage
		err := within(func(ctx context.Context) (err error) {
			message, err = st.message(ctx, next)
			return err
		})
		if err != nil || message == nil {
			return starts, err
		}
		next.Seq = message.Seq + 1
		cleared, err := message.cleared()
		if err != nil {
			return nil, startStoreAnswer(err)
		}
		if cleared {
			continue
		}
		var start savedStart
		if err := json.Unmarshal(message.Data, &start); err != nil {
			return nil, startStoreAnswer(err)
		}
		if start.StreamID == streamID {
			starts = append(starts, start)
		}
	}
}

func (st *startStore) doubt(sessionID string) {
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if session := st.sessions[sessionID]; session != nil {
		session.doubted = true
	}
}

func (st *startStore) endedWell(sessionID string, start uint64) {
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	session := st.sessions[sessionID]
	if session == nil || !session.stands {
		return
	}
	session.stopClear()
	if start > session.own.Start {
		return
	}
	st.clearLaterLocked(sessionID, session)
}

func (st *startStore) clearLaterLocked(sessionID string, session *sessionStarts) {
	save := session.save
	session.clear = st.client.ownClock().AfterFunc(SavedStartClearAfter, func() { st.clearSave(sessionID, save) })
}

func (st *startStore) current(sessionID string, save uint64) (sessionStarts, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	session := st.sessions[sessionID]
	if session == nil || session.save != save || !session.stands || st.ctx.Err() != nil {
		return sessionStarts{}, false
	}
	return *session, true
}

func (st *startStore) clearSave(sessionID string, save uint64) {
	session, ok := st.current(sessionID, save)
	if !ok {
		return
	}
	ctx, cancel := st.client.ownClock().WithTimeout(st.ctx, savedStartClearWait)
	defer cancel()
	if session.doubted {
		info, err := st.consumer(ctx, sessionID)
		if err != nil || info.Config.OptStartSeq > session.own.Start {
			return
		}
	}
	st.mu.Lock()
	if clearing := st.sessions[sessionID]; clearing != nil && clearing.save == save {
		clearing.confirmed = false
	}
	st.mu.Unlock()
	err := st.remove(ctx, sessionID, save, session.revision)
	st.mu.Lock()
	defer st.mu.Unlock()
	held := st.sessions[sessionID]
	if held == nil || held.save != save || st.ctx.Err() != nil {
		return
	}
	if errors.Is(err, ErrStartStoreUnknown) {
		st.clearLaterLocked(sessionID, held)
		return
	}
	*held = sessionStarts{unknown: held.unknown}
	st.dropIdleLocked(sessionID)
}

func (st *startStore) remove(ctx context.Context, sessionID string, save, revision uint64) error {
	key := st.ownKey(sessionID)
	for {
		if revision == 0 {
			asked, cancel := st.client.ownClock().WithTimeout(ctx, savedStartAnswerWait)
			message, err := st.message(asked, struct {
				LastFor string `json:"last_by_subj"`
			}{key})
			cancel()
			if err != nil || message == nil {
				return err
			}
			if cleared, err := message.cleared(); err != nil || cleared {
				return startStoreAnswer(err)
			}
			revision = message.Seq
		}
		if _, ok := st.current(sessionID, save); !ok {
			return nil
		}
		header := expectLastSubjectSequence(revision)
		header.Set(kvOperationHeader, kvDeleteMarker)
		if st.markersExpire() {
			header.Set(nats.MsgTTLHdr, st.life.String())
		}
		asked, cancel := st.client.ownClock().WithTimeout(ctx, savedStartAnswerWait)
		_, err := st.put(asked, key, header, nil)
		cancel()
		var refused *jetstream.APIError
		if errors.As(err, &refused) && (refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence ||
			refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
			revision = 0
			continue
		}
		return startStoreAnswer(err)
	}
}
