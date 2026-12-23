package cistore

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
)

const recordBudget = 2 * time.Second
const recordBackoffCap = 50 * time.Millisecond

const RecordWait = 2 * recordBudget

type checkRunID uint64

func (id *checkRunID) UnmarshalJSON(raw []byte) error {
	var n uint64
	if err := json.Unmarshal(raw, &n); err == nil && n > 0 {
		*id = checkRunID(n)
		return nil
	}
	var legacy string
	if err := json.Unmarshal(raw, &legacy); err == nil {
		if n, err := strconv.ParseUint(legacy, 10, 64); err == nil && n > 0 {
			*id = checkRunID(n)
			return nil
		}
	}
	return fmt.Errorf("cistore: check run ID %s is not a positive integer", raw)
}

type Check struct {
	Name          string       `json:"name,omitempty"`
	CheckRunID    checkRunID   `json:"check_run_id,omitempty"`
	URL           string       `json:"url"`
	Status        string       `json:"status"`
	Conclusion    string       `json:"conclusion"`
	ObservedAt    string       `json:"observed_at"`
	StartedAt     string       `json:"started_at,omitempty"`
	AppID         string       `json:"app_id,omitempty"`
	MergeWindow   bool         `json:"merge_window,omitempty"`
	MergeBot      bool         `json:"merge_bot,omitempty"`
	Concluded     ConcludedRun `json:"concluded,omitzero"`
	BeforeCIOKEnd CIOKRun      `json:"before_ci_ok_end,omitzero"`
}

type ConcludedRun struct {
	CheckRunID checkRunID `json:"check_run_id"`
	Conclusion string     `json:"conclusion"`
	URL        string     `json:"url"`
	ObservedAt string     `json:"observed_at"`
}

type CIOKRun struct {
	ConcludedRun
	StartedAt string `json:"started_at,omitempty"`
}

type AppRun struct {
	CheckRunID checkRunID `json:"check_run_id"`
	Status     string     `json:"status"`
	Conclusion string     `json:"conclusion"`
	ObservedAt string     `json:"observed_at"`
}

func (c Check) appRun() AppRun {
	return AppRun{CheckRunID: c.CheckRunID, Status: c.Status, Conclusion: c.Conclusion, ObservedAt: c.ObservedAt}
}

func (check *Check) UnmarshalJSON(data []byte) error {
	type checkAlias Check
	*check = Check{}
	wire := struct {
		*checkAlias
		ObservedAt *string `json:"observed_at"`
		UpdatedAt  string  `json:"updated_at"`
	}{checkAlias: (*checkAlias)(check)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.ObservedAt != nil {
		check.ObservedAt = *wire.ObservedAt
		return nil
	}
	check.ObservedAt = wire.UpdatedAt
	return nil
}

type Suite struct {
	ID            string `json:"id"`
	AppID         string `json:"app_id"`
	Status        string `json:"status"`
	Conclusion    string `json:"conclusion"`
	ObservedAt    string `json:"observed_at"`
	NoPullRequest bool   `json:"no_pull_request,omitempty"`
}

type Status struct {
	Context     string `json:"context"`
	State       string `json:"state"`
	CreatedAt   string `json:"created_at"`
	URL         string `json:"url"`
	Description string `json:"description"`
	ObservedAt  int64  `json:"observed_at"`
}

type SettlementClaim struct {
	ID         string `json:"id,omitempty"`
	Hash       string `json:"hash"`
	Generation uint64 `json:"generation"`
	ClaimedAt  int64  `json:"claimed_at"`
	Verify     bool   `json:"verify,omitempty"`
}

func (c *SettlementClaim) sameHolder(claimID string, generation uint64, claimedAt int64) bool {
	return c != nil && c.ID == claimID && c.Generation == generation && c.ClaimedAt == claimedAt
}

type State struct {
	Owner            string                       `json:"owner"`
	Repo             string                       `json:"repo"`
	Number           string                       `json:"number"`
	SHA              string                       `json:"sha"`
	Checks           map[string]Check             `json:"checks"`
	Suites           map[string]Suite             `json:"suites"`
	ChecksByApp      map[string]map[string]AppRun `json:"checks_by_app,omitempty"`
	Statuses         map[string]Status            `json:"statuses,omitempty"`
	LastEventAt      int64                        `json:"last_event_at"`
	Generation       uint64                       `json:"generation"`
	EmittedCount     uint64                       `json:"emitted_count"`
	SettledEmitted   bool                         `json:"settled_emitted"`
	Claim            *SettlementClaim             `json:"claim,omitempty"`
	Overflowed       bool                         `json:"overflowed,omitempty"`
	Webhook          bool                         `json:"webhook,omitempty"`
	WebhookAt        int64                        `json:"webhook_at,omitempty"`
	Schema           int                          `json:"schema,omitempty"`
	VerifiedRev      uint64                       `json:"verified_rev,omitempty"`
	VerifiedStream   int64                        `json:"verified_stream,omitempty"`
	VerifyHeldRev    uint64                       `json:"verify_held_rev,omitempty"`
	VerifyHeldStream int64                        `json:"verify_held_stream,omitempty"`
	VerifyHeldAt     int64                        `json:"verify_held_at,omitempty"`
	VerifyStopped    string                       `json:"verify_stopped,omitempty"`
	VerifyStops      int                          `json:"verify_stops,omitempty"`
	VerifyRetryAt    int64                        `json:"verify_retry_at,omitempty"`
	SettledHash      string                       `json:"settled_hash,omitempty"`
	ExpiresAt        time.Time                    `json:"-"`
	LastExpiresAt    time.Time                    `json:"-"`
	MultiKey         bool                         `json:"-"`
}

const recordSchema = 1

func encodeRecord(st *State) ([]byte, error) {
	st.Schema = recordSchema
	return json.Marshal(st)
}

const handoverGrace = 5 * time.Minute

func legacyBacklog(r cachedRecord, now int64, debounce time.Duration) bool {
	return r.Schema == 0 && now-r.LastEventAt >= (debounce+handoverGrace).Milliseconds()
}

func due(r cachedRecord, now int64, debounce time.Duration) bool {
	return !r.SettledEmitted &&
		!verifyStopped(r, now) &&
		r.ready &&
		now-r.LastEventAt >= debounce.Milliseconds() &&
		!legacyBacklog(r, now, debounce)
}

func (state *State) UnmarshalJSON(data []byte) error {
	_, err := state.decodeJSON(data)
	return err
}

func (state *State) decodeJSON(data []byte) (bool, error) {
	type stateAlias State
	*state = State{}
	wire := struct {
		*stateAlias
		Resettled bool            `json:"resettled"`
		Kind      json.RawMessage `json:"kind"`
	}{stateAlias: (*stateAlias)(state)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return false, err
	}
	if (wire.Resettled || state.SettledEmitted) && state.EmittedCount == 0 {
		state.EmittedCount = 1
	}
	return len(wire.Kind) != 0, nil
}

const retiredHeadKind = "head"

func Key(owner, repo, number, sha string) string {
	return cievidence.Segment(owner) + "." +
		cievidence.Segment(repo) + ".pr" +
		cievidence.Segment(number) + "." +
		cievidence.Segment(sha)
}

func (s State) Hash() string {
	snapshot := s.snapshot()
	return hex.EncodeToString(snapshot[:])
}

func (s State) snapshot() [sha256.Size]byte {
	h := sha256.New()
	checkNames := make([]string, 0, len(s.Checks))
	for name, check := range s.Checks {
		if !check.MergeWindow && !check.MergeBot {
			checkNames = append(checkNames, name)
		}
	}
	sort.Strings(checkNames)
	for _, name := range checkNames {
		check := s.Checks[name]
		h.Write([]byte("check\x00" + name + "\x00" + strconv.FormatUint(uint64(check.CheckRunID), 10) + "\x00" + check.Status + "\x00" + check.Conclusion + "\x01"))
		if check.Concluded != (ConcludedRun{}) {
			h.Write([]byte("concluded\x00" + name + "\x00" + strconv.FormatUint(uint64(check.Concluded.CheckRunID), 10) + "\x00" + check.Concluded.Conclusion + "\x01"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.ChecksByApp)) {
		runs := s.ChecksByApp[name]
		for _, app := range slices.Sorted(maps.Keys(runs)) {
			run := runs[app]
			h.Write([]byte("app run\x00" + name + "\x00" + app + "\x00" + strconv.FormatUint(uint64(run.CheckRunID), 10) + "\x00" + run.Status + "\x00" + run.Conclusion + "\x01"))
		}
	}
	suiteIDs := make([]string, 0, len(s.Suites))
	for id := range s.Suites {
		suiteIDs = append(suiteIDs, id)
	}
	sort.Strings(suiteIDs)
	for _, id := range suiteIDs {
		suite := s.Suites[id]
		h.Write([]byte("suite\x00" + id + "\x00" + suite.AppID + "\x00" + suite.Status + "\x00" + suite.Conclusion + "\x01"))
	}
	for _, name := range statusContexts(s.Statuses) {
		h.Write([]byte("status\x00" + name + "\x00" + s.Statuses[name].State + "\x01"))
	}
	var snapshot [sha256.Size]byte
	h.Sum(snapshot[:0])
	return snapshot
}

func (s State) head() contracts.CIHead {
	return contracts.CIHead{Owner: s.Owner, Repo: s.Repo, Number: s.Number, SHA: s.SHA}
}

func statusContexts(statuses map[string]Status) []string {
	if len(statuses) == 0 {
		return nil
	}
	contexts := make([]string, 0, len(statuses))
	for name := range statuses {
		contexts = append(contexts, name)
	}
	sort.Strings(contexts)
	return contexts
}

type Store struct {
	mu      sync.RWMutex
	cache   kvwatch.Copy[cachedRecord]
	watcher *kvwatch.Watcher
	commits map[string]map[string]struct{}

	kv func() bus.KeyValue

	feedAttached bool
	changed      map[string]struct{}
	cacheReset   bool
	changedWake  chan struct{}

	rewatchMu sync.Mutex
	rewatched chan struct{}

	combineMu sync.Mutex
	combiners map[string]*keyCombiner

	logger *logging.Logger

	clock           clock.Clock
	verify          bool
	mergeWindowApp  string
	mergeBotApp     string
	summaryObserver SummaryObserver
	ttl             time.Duration
	maxAge          atomic.Int64
	casHook         func(key string)
	queueHook       func(key string)
}

type openOpts struct {
	replicas        int
	ttl             time.Duration
	clock           clock.Clock
	verify          bool
	summaryObserver SummaryObserver
	mergeWindowApp  string
	mergeBotApp     string
}

type Option func(*openOpts)

func WithReplicas(n int) Option {
	return func(o *openOpts) {
		if n > 0 {
			o.replicas = n
		}
	}
}

func WithTTL(d time.Duration) Option {
	return func(o *openOpts) {
		if d > 0 {
			o.ttl = d
		}
	}
}

func WithClock(c clock.Clock) Option {
	return func(o *openOpts) {
		if c != nil {
			o.clock = c
		}
	}
}

func WithVerify(on bool) Option {
	return func(o *openOpts) {
		o.verify = on
	}
}

func WithMergeWindowApp(id string) Option {
	return func(o *openOpts) { o.mergeWindowApp = id }
}

func WithMergeBotApp(id string) Option {
	return func(o *openOpts) { o.mergeBotApp = id }
}

func WithSummaryObserver(observer SummaryObserver) Option {
	return func(o *openOpts) { o.summaryObserver = observer }
}

func Open(ctx context.Context, nc *nats.Conn, logger *logging.Logger, opts ...Option) (*Store, error) {
	o := openOpts{replicas: 1, ttl: bus.CIStateBucketMaxAge, clock: clock.Real()}
	for _, f := range opts {
		f(&o)
	}
	js, err := bus.JetStreamOn(nc, nats.MaxWait(10*time.Second))
	if err != nil {
		return nil, err
	}
	kv, err := bus.EnsureKeyValue(ctx, nc, js, &nats.KeyValueConfig{
		Bucket:   bus.CIStateBucket,
		Replicas: o.replicas,
		Storage:  nats.FileStorage,
		TTL:      o.ttl,
	})
	if err != nil {
		return nil, err
	}
	s := &Store{
		combiners:       map[string]*keyCombiner{},
		commits:         map[string]map[string]struct{}{},
		rewatched:       make(chan struct{}),
		changedWake:     make(chan struct{}, 1),
		logger:          logger,
		clock:           o.clock,
		verify:          o.verify,
		summaryObserver: o.summaryObserver,
		ttl:             o.ttl,
		mergeWindowApp:  o.mergeWindowApp,
		mergeBotApp:     o.mergeBotApp,
	}
	s.cache = newCICopy(s)
	s.watcher = kvwatch.New("cistore", kv, ciCache{s}, kvwatch.WithLogger(logger.Slog()))
	s.kv = func() bus.KeyValue { return s.watcher.KV() }
	s.watcher.Start()
	return s, nil
}

type Writer struct {
	store    *Store
	requests *VerifyWatch
}

type writerOpts struct {
	clock clock.Clock
}

type WriterOption func(*writerOpts)

func WithWriterClock(c clock.Clock) WriterOption {
	return func(o *writerOpts) {
		if c != nil {
			o.clock = c
		}
	}
}

func OpenWriter(conn *nats.Conn, js nats.JetStreamContext, logger *logging.Logger, requests *VerifyWatch, opts ...WriterOption) (*Writer, error) {
	o := writerOpts{clock: clock.Real()}
	for _, f := range opts {
		f(&o)
	}
	kv, err := bus.OpenKeyValue(context.Background(), conn, js, bus.CIStateBucket)
	if err != nil {
		return nil, err
	}
	s := &Store{
		combiners: map[string]*keyCombiner{},
		rewatched: make(chan struct{}),
		logger:    logger,
		clock:     o.clock,
	}
	s.kv = func() bus.KeyValue { return kv }
	return &Writer{store: s, requests: requests}, nil
}

func (w *Writer) RecordRuns(ctx context.Context, observations []contracts.CIObservation) (bool, error) {
	return w.store.recordRuns(ctx, observations)
}

func (w *Writer) RecordSuite(ctx context.Context, observation contracts.CIObservation) (bool, error) {
	return w.store.recordSuite(ctx, observation, byRead)
}

func (w *Writer) RecordStatus(ctx context.Context, observation contracts.StatusObservation) (bool, error) {
	return w.store.recordStatus(ctx, observation)
}

type writeSource int

const (
	byRead writeSource = iota
	byWebhook
	byHeld
)

func (s *Store) marked(source writeSource, mutate func(*State) bool) func(*State) bool {
	if source == byRead || source == byHeld {
		return func(st *State) bool {
			last := st.LastEventAt
			if !mutate(st) {
				return false
			}
			if st.Webhook && st.WebhookAt == 0 {
				st.WebhookAt = last
			}
			return true
		}
	}
	return func(st *State) bool {
		set := !st.Webhook
		st.Webhook = true
		if !mutate(st) && !set {
			return false
		}
		st.WebhookAt = s.clock.Now().UnixMilli()
		return true
	}
}

type Carriage struct {
	Carried    bool
	Overflowed bool
	Created    time.Time
	Stopped    bool
	Stop       VerifyStop
	Stream     int64
}

func (w *Writer) CarriesHead(owner, repo, number, sha string) (Carriage, error) {
	ctx, cancel := w.store.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	kv := w.store.kv()
	asked := Key(owner, repo, number, sha)
	scanned, err := headKeys(ctx, w.store.clock, kv, number, sha, asked)
	if err != nil {
		return Carriage{}, err
	}
	var carriage Carriage
	var states []State
	if len(scanned) > 1 {
		states = make([]State, 0, len(scanned))
	}
	listenerReads := false
	now := w.store.clock.Now().UnixMilli()
	for _, found := range scanned {
		var stream int64
		if found.Key() == asked {
			if stream, err = streamIdentity(ctx, kv); err != nil {
				return Carriage{}, err
			}
		}
		st, created, revision, held, err := leaderRecord(ctx, kv, found.Key())
		if err != nil {
			return Carriage{}, err
		}
		stopped := held && stoppedAt(st, now)
		if stopped && found.Key() == asked {
			carriage.Stopped, carriage.Stop, carriage.Stream = true, stopOf(st, revision), stream
			carriage.Overflowed = carriage.Overflowed || st.Overflowed
		}
		if !held {
			continue
		}
		if len(scanned) > 1 {
			states = append(states, st)
		}
		if stopped {
			continue
		}
		carriage.Overflowed = carriage.Overflowed || st.Overflowed
		if carries(st) {
			carriage.Carried = true
			if created.After(carriage.Created) {
				carriage.Created = created
			}
		}
		listenerReads = listenerReads || (waitsOnAnEnd(st) && st.Webhook)
	}
	if !carriage.Carried || carriage.Overflowed || listenerReads {
		return carriage, nil
	}
	if len(states) > 1 && waitsOnAnEnd(MergeStates(states...)) {
		carriage.Carried, carriage.Created = false, time.Time{}
	}
	return carriage, nil
}

func leaderRecord(ctx context.Context, kv bus.KeyValue, key string) (State, time.Time, uint64, bool, error) {
	entry, err := kv.GetFromLeader(ctx, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return State{}, time.Time{}, 0, false, nil
	}
	if err != nil {
		return State{}, time.Time{}, 0, false, err
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		return State{}, time.Time{}, 0, false, fmt.Errorf("cistore: the record of %s does not decode: %w", entry.Key(), err)
	}
	return st, entry.Created(), entry.Revision(), true, nil
}

type HeadRecord struct {
	Carriage
	Found bool
	state State
}

func (r HeadRecord) Snapshot() [sha256.Size]byte {
	return r.state.snapshot()
}

func (r HeadRecord) WaitsOnAnEnd() bool {
	return waitsOnAnEnd(r.state)
}

func (w *Writer) ReadHead(owner, repo, number, sha string) (HeadRecord, error) {
	key := Key(owner, repo, number, sha)
	entry, err := w.store.kv().Get(key)
	return w.readHead(key, entry, err)
}

func (w *Writer) ReadHeadFromLeader(owner, repo, number, sha string) (HeadRecord, error) {
	key := Key(owner, repo, number, sha)
	read, cancel := w.store.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	entry, err := w.store.kv().GetFromLeader(read, key)
	return w.readHead(key, entry, err)
}

func (w *Writer) readHead(key string, entry nats.KeyValueEntry, err error) (HeadRecord, error) {
	kv := w.store.kv()
	if errors.Is(err, nats.ErrKeyNotFound) {
		return HeadRecord{}, nil
	}
	if err != nil {
		return HeadRecord{}, err
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		return HeadRecord{}, fmt.Errorf("cistore: the record of %s does not decode: %w", key, err)
	}
	if !stoppedAt(st, w.store.clock.Now().UnixMilli()) {
		return unstoppedRecord(st, entry.Created()), nil
	}
	read, cancel := w.store.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	stream, err := streamIdentity(read, kv)
	if err != nil {
		return HeadRecord{}, err
	}
	entry, err = kv.GetFromLeader(read, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return HeadRecord{}, nil
	}
	if err != nil {
		return HeadRecord{}, err
	}
	var current State
	if err := json.Unmarshal(entry.Value(), &current); err != nil {
		return HeadRecord{}, fmt.Errorf("cistore: the record of %s does not decode: %w", key, err)
	}
	if !stoppedAt(current, w.store.clock.Now().UnixMilli()) {
		return unstoppedRecord(current, entry.Created()), nil
	}
	return HeadRecord{
		Carriage: Carriage{Overflowed: current.Overflowed, Stopped: true, Stop: stopOf(current, entry.Revision()), Stream: stream},
		Found:    true,
		state:    current,
	}, nil
}

func unstoppedRecord(st State, created time.Time) HeadRecord {
	record := HeadRecord{
		Carriage: Carriage{Carried: carries(st), Overflowed: st.Overflowed},
		Found:    true,
		state:    st,
	}
	if record.Carried {
		record.Created = created
	}
	return record
}

func (w *Writer) HasRecord(ctx context.Context, owner, repo, number, sha string) (exists bool, created time.Time, err error) {
	scanned, err := headKeys(ctx, w.store.clock, w.store.kv(), number, sha, Key(owner, repo, number, sha))
	if err != nil {
		return false, time.Time{}, err
	}
	for _, entry := range scanned {
		if entry.Created().After(created) {
			created = entry.Created()
		}
	}
	return len(scanned) > 0, created, nil
}

func (w *Writer) MaxAge() (time.Duration, error) {
	if err := w.store.learnMaxAge(); err != nil {
		return 0, err
	}
	return max(time.Duration(w.store.maxAge.Load())*time.Millisecond, 0), nil
}

func carries(st State) bool {
	if st.Overflowed {
		return true
	}
	if !st.Webhook {
		return false
	}
	if len(st.Checks) > 0 {
		return true
	}
	for _, suite := range st.Suites {
		if suiteHolds(suite) {
			return true
		}
	}
	return false
}

func (s *Store) Ping() error {
	if err := s.watcher.Check(); err != nil {
		return err
	}
	return s.watcher.Err()
}

func (s *Store) Rewatch(ctx context.Context, conn *nats.Conn) error {
	err := s.watcher.Rewatch(ctx, conn)
	s.rewatchMu.Lock()
	close(s.rewatched)
	s.rewatched = make(chan struct{})
	s.rewatchMu.Unlock()
	return err
}

type ciCache struct{ s *Store }

func (c ciCache) BeginRead(read kvwatch.Read) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache.BeginRead(read)
	if read.Recreated && s.feedAttached {
		s.cacheReset = true
		s.changed = nil
		s.wakeSummary()
	}
}

func (c ciCache) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	if isRequestKey(entry.Key) {
		return
	}
	s := c.s
	s.mu.Lock()
	moved := s.movedLocked(read.Epoch, entry.Key, entry.Revision)
	malformed := s.cache.Delivered(entry)
	s.markStoredLocked(entry.Key, moved)
	s.mu.Unlock()
	if malformed != nil {
		s.logger.Warn("cistore watch evicted malformed value",
			slog.String("key", entry.Key),
			slog.Uint64("revision", entry.Revision),
			slog.String("error", malformed.Error()),
		)
	}
}

func (c ciCache) CompleteRead(kvwatch.Read) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache.CompleteRead()
}

func newCICopy(s *Store) kvwatch.Copy[cachedRecord] {
	return kvwatch.NewCopy(kvwatch.Rows[cachedRecord]{Decode: decodeRecord, Stored: s.storedLocked, Removed: s.removedLocked})
}

func DecodeState(entry kvwatch.Entry) (State, bool, error) {
	var st State
	hasKind, err := st.decodeJSON(entry.Value)
	if hasKind || err != nil {
		var marker struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(entry.Value, &marker) == nil && marker.Kind == retiredHeadKind {
			return State{}, false, nil
		}
	}
	if err != nil {
		return State{}, false, err
	}
	if entry.Key != Key(st.Owner, st.Repo, st.Number, st.SHA) {
		return State{}, false, nil
	}
	return st, true, nil
}

func commitKey(owner, repo, sha string) string {
	return strings.ToLower(owner) + "/" + strings.ToLower(repo) + "@" + sha
}

func (s *Store) storedLocked(key string, row cachedRecord) {
	if row.Number == "" {
		return
	}
	commit := commitKey(row.Owner, row.Repo, row.SHA)
	keys := s.commits[commit]
	if keys == nil {
		keys = map[string]struct{}{}
		s.commits[commit] = keys
	}
	keys[key] = struct{}{}
}

func (s *Store) forgetCommitLocked(key string, row cachedRecord) {
	commit := commitKey(row.Owner, row.Repo, row.SHA)
	keys := s.commits[commit]
	delete(keys, key)
	if len(keys) == 0 {
		delete(s.commits, commit)
	}
}

func (s *Store) removedLocked(key string, row cachedRecord) {
	s.forgetCommitLocked(key, row)
	s.markChangedLocked(key)
}

func (s *Store) movedLocked(epoch uint64, key string, revision uint64) bool {
	if _, cached := s.cache.Get(key); !cached {
		return true
	}
	return revision > s.cache.FenceFor(epoch, key)
}

func (s *Store) markStoredLocked(key string, moved bool) {
	if !moved {
		return
	}
	if _, kept := s.cache.Get(key); kept {
		s.markChangedLocked(key)
	}
}

func (s *Store) markChangedLocked(key string) {
	if !s.feedAttached {
		return
	}
	if s.changed == nil {
		s.changed = map[string]struct{}{}
	}
	s.changed[key] = struct{}{}
	s.wakeSummary()
}

func (s *Store) wakeSummary() {
	select {
	case s.changedWake <- struct{}{}:
	default:
	}
}

func (s *Store) attachSummary() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.feedAttached {
		panic("cistore: a second summary loop attached to one store")
	}
	s.feedAttached = true
	s.changed = make(map[string]struct{}, s.cache.Len())
	for key := range s.cache.All() {
		s.changed[key] = struct{}{}
	}
	s.wakeSummary()
	return s.changedWake
}

func (s *Store) detachSummary() {
	s.mu.Lock()
	s.feedAttached = false
	s.changed = nil
	s.cacheReset = false
	s.mu.Unlock()
}

func (s *Store) takeChanges() (keys map[string]struct{}, reset bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys, s.changed = s.changed, nil
	reset, s.cacheReset = s.cacheReset, false
	return keys, reset
}

const maxAgeNone = -1

func (s *Store) cached(key string) (cachedRecord, bool) {
	s.mu.RLock()
	row, ok := s.cache.Get(key)
	s.mu.RUnlock()
	if !ok || !s.expired(row) {
		return row, ok
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, still := s.cache.Get(key); still && current.Revision == row.Revision {
		s.dropExpiredLocked(key)
	}
	return cachedRecord{}, false
}

func (s *Store) expired(r cachedRecord) bool {
	age := s.maxAge.Load()
	return age > 0 && r.stored != 0 && r.stored <= time.Now().UnixMilli()-age
}

func (s *Store) dropExpiredLocked(key string) {
	if row, held := s.cache.Get(key); held {
		s.forgetCommitLocked(key, row)
	}
	s.cache.Forget(key)
	s.markChangedLocked(key)
}

func (s *Store) learnMaxAge() error {
	status, err := s.kv().Status()
	if err != nil {
		return err
	}
	age := int64(maxAgeNone)
	if ttl := status.TTL(); ttl > 0 {
		age = ttl.Milliseconds()
	}
	s.maxAge.Store(age)
	return nil
}

func (s *Store) sweepExpired() {
	if s.maxAge.Load() <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, row := range s.cache.All() {
		if s.expired(row) {
			s.dropExpiredLocked(key)
		}
	}
}

func (s *Store) storedAt(key string, revision uint64) (State, error) {
	ctx, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	entry, err := s.kv().GetRevisionFromLeader(ctx, key, revision)
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		return State{}, err
	}
	return st, nil
}

func (s *Store) WatchErr() error {
	return s.watcher.Err()
}

func (s *Store) NeedsRead() bool {
	return s.watcher.NeedsRead()
}

func (s *Store) Disconnected() {
	s.watcher.Disconnected()
}

func (s *Store) StopWatch() {
	s.watcher.Stop()
}

func (s *Store) EndWatch(ctx context.Context) {
	s.watcher.End(ctx)
}

func (s *Store) WaitForCacheReady(ctx context.Context) error {
	return s.watcher.WaitReady(ctx)
}

func (s *Store) Record(ctx context.Context, observation contracts.CIObservation) error {
	var markedBot bool
	changed, err := s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, "", s.marked(byWebhook, func(st *State) bool {
		if !s.mergeBotRun(observation) {
			return s.applyCheckRun(st, observation)
		}
		before, held := st.Checks[observation.CheckName]
		applied := s.applyCheckRun(st, observation)
		after := st.Checks[observation.CheckName]
		markedBot = applied && after.MergeBot && !(held && before.CheckRunID == after.CheckRunID)
		return applied
	}))
	if err == nil && changed && markedBot {
		s.logger.Info(mergeBotRunMarked,
			slog.String("owner", observation.Owner),
			slog.String("repo", observation.Repo),
			slog.String("number", observation.Number),
			slog.String("sha", observation.SHA),
			slog.Uint64("check_run_id", observation.CheckRunID))
	}
	return err
}

const mergeBotRunMarked = "merge bot run marked"

func (s *Store) RecordHeld(ctx context.Context, observation contracts.CIObservation) ([]contracts.CIHead, error) {
	wait, cancel := s.clock.WithTimeout(ctx, RecordWait)
	_ = s.watcher.WaitReady(wait)
	cancel()
	if err := s.watcher.Servable(); err != nil {
		return nil, err
	}
	heads := s.heldHeads(observation.Owner, observation.Repo, observation.SHA)
	written := make([]contracts.CIHead, 0, len(heads))
	var refused error
	for _, head := range heads {
		held := observation
		held.Owner, held.Repo, held.Number = head.Owner, head.Repo, head.Number
		mutate := func(st *State) bool { return s.applyCheckRun(st, held) }
		if held.CheckName == "" {
			mutate = func(st *State) bool { return s.applySuite(st, held) }
		}
		changed, err := s.updateHeld(ctx, held.Owner, held.Repo, held.Number, held.SHA, s.marked(byHeld, mutate))
		if errors.Is(err, bus.ErrTooLarge) {
			if refused == nil {
				refused = err
			} else {
				refused = fmt.Errorf("%w; %w", refused, err)
			}
			continue
		}
		if err != nil {
			return written, err
		}
		if changed {
			written = append(written, head)
		}
	}
	return written, refused
}

func (s *Store) heldHeads(owner, repo, sha string) []contracts.CIHead {
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := s.commits[commitKey(owner, repo, sha)]
	heads := make([]contracts.CIHead, 0, len(keys))
	for key := range keys {
		row, held := s.cache.Get(key)
		if !held || s.expired(row) {
			continue
		}
		heads = append(heads, row.CIHead)
	}
	slices.SortFunc(heads, headOrder)
	return heads
}

func headOrder(a, b contracts.CIHead) int {
	return cmp.Or(numberOrder(a.Number, b.Number), strings.Compare(a.Owner, b.Owner), strings.Compare(a.Repo, b.Repo))
}

func numberOrder(a, b string) int {
	an, aErr := strconv.ParseUint(a, 10, 64)
	bn, bErr := strconv.ParseUint(b, 10, 64)
	if aErr == nil && bErr == nil {
		return cmp.Compare(an, bn)
	}
	return strings.Compare(a, b)
}

func (s *Store) recordRuns(ctx context.Context, observations []contracts.CIObservation) (bool, error) {
	if len(observations) == 0 {
		return false, nil
	}
	head := observations[0]
	for _, observation := range observations[1:] {
		if observation.Owner != head.Owner || observation.Repo != head.Repo || observation.Number != head.Number || observation.SHA != head.SHA {
			return false, fmt.Errorf("cistore: check runs of %s/%s#%s@%s and %s/%s#%s@%s in one write; a write carries the runs of one head",
				head.Owner, head.Repo, head.Number, head.SHA, observation.Owner, observation.Repo, observation.Number, observation.SHA)
		}
	}
	return s.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", s.marked(byRead, func(st *State) bool {
		changed := false
		for _, observation := range observations {
			if s.applyCheckRun(st, observation) {
				changed = true
			}
		}
		return changed
	}))
}

func (s *Store) applyCheckRun(st *State, observation contracts.CIObservation) bool {
	name := observation.CheckName
	current := st.Checks[name]
	id := checkRunID(observation.CheckRunID)
	if observation.AppID == "" && id != 0 {
		if current.CheckRunID == id {
			observation.AppID = current.AppID
		} else {
			for app, run := range st.ChecksByApp[name] {
				if run.CheckRunID == id {
					observation.AppID = app
					break
				}
			}
		}
	}
	marked := current.MergeWindow || current.MergeBot
	ownApp := s.ownCheckApp(name)
	if ownApp == "" && marked {
		ownApp = current.AppID
	}
	owned := ownApp != "" && observation.AppID == ownApp ||
		current.CheckRunID == id && marked
	if owned && len(st.ChecksByApp[name]) == 0 &&
		(current.CheckRunID >= id || current.AppID == "" || marked) {
		return s.applyNamedRun(st, observation)
	}
	runs := appRunsOf(st, name, ownApp)
	changed := s.applyNamedRun(st, observation)
	if !owned {
		run := AppRun{CheckRunID: id, Status: observation.Status, Conclusion: observation.Conclusion, ObservedAt: observation.ObservedAt}
		runs = foldAppRun(runs, observation.AppID, run, appRunMayReplace)
	}
	if !keepAppRuns(st, name, runs) {
		return changed
	}
	st.LastEventAt = s.clock.Now().UnixMilli()
	rearm(st)
	st.SettledHash = ""
	return true
}

func (s *Store) ownCheckApp(name string) string {
	switch name {
	case checknames.MergeWindowCheck:
		return s.mergeWindowApp
	case checknames.MergeBotCheck:
		return s.mergeBotApp
	default:
		return ""
	}
}

func (s *Store) applyNamedRun(st *State, observation contracts.CIObservation) bool {
	if st.Checks == nil {
		st.Checks = map[string]Check{}
	}
	key := observation.CheckName
	current, held := st.Checks[key]
	next := Check{
		Name:       observation.CheckName,
		CheckRunID: checkRunID(observation.CheckRunID),
		URL:        observation.URL,
		Status:     observation.Status,
		Conclusion: observation.Conclusion,
		ObservedAt: observation.ObservedAt,
		StartedAt:  observation.StartedAt,
		AppID:      observation.AppID,
	}
	if held && next.CheckRunID == current.CheckRunID {
		next.MergeWindow, next.MergeBot = current.MergeWindow, current.MergeBot
		next.StartedAt = cmp.Or(next.StartedAt, current.StartedAt)
	} else {
		next.MergeWindow, next.MergeBot = s.mergeWindowRun(observation), s.mergeBotRun(observation)
	}
	incoming := next
	if held {
		switch {
		case checkRunIDIsOlder(observation.CheckRunID, uint64(current.CheckRunID)):
			run := next
			if !concludes(run) || concludes(current) || !concludedMayReplace(run, current.Concluded) {
				kept := current
				foldBeforeCIOKEnd(key, &kept, run)
				if kept == current {
					return false
				}
				st.Checks[key] = kept
				st.LastEventAt = s.clock.Now().UnixMilli()
				rearm(st)
				st.SettledHash = ""
				return true
			}
			next = current
			next.Concluded = run.concludedRun()
		case observation.CheckRunID == uint64(current.CheckRunID):
			if !observationMayReplace(observation.ObservedAt, current.ObservedAt, observation.Status, current.Status) {
				return false
			}
			next.Concluded = current.Concluded
		case concludes(current):
			next.Concluded = current.concludedRun()
		default:
			next.Concluded = current.Concluded
		}
		if concludes(next) {
			next.Concluded = ConcludedRun{}
		}
		next.BeforeCIOKEnd = CIOKRun{}
		foldBeforeCIOKEnd(key, &next, current)
		foldBeforeCIOKEnd(key, &next, incoming)
		if current == next {
			return false
		}
		named := current
		named.AppID, named.StartedAt = next.AppID, next.StartedAt
		if named == next {
			st.Checks[key] = next
			return true
		}
	}
	st.Checks[key] = next
	st.LastEventAt = s.clock.Now().UnixMilli()
	if next.MergeBot && (!held || current.MergeBot) {
		return true
	}
	if next.MergeWindow && (!held || current.MergeWindow) {
		if st.SettledEmitted {
			rearm(st)
		}
		return true
	}
	rearm(st)
	st.SettledHash = ""
	return true
}

func appRunsOf(st *State, name, ownApp string) map[string]AppRun {
	runs := maps.Clone(st.ChecksByApp[name])
	if ownApp != "" {
		delete(runs, ownApp)
	}
	if own, held := st.Checks[name]; held && !own.MergeWindow && !own.MergeBot && own.AppID != ownApp {
		runs = foldAppRun(runs, own.AppID, own.appRun(), appRunRanksAbove)
	}
	return runs
}

func foldAppRun(runs map[string]AppRun, app string, run AppRun, replaces func(run, held AppRun) bool) map[string]AppRun {
	if run.CheckRunID == 0 || app == "" {
		return runs
	}
	if held, found := runs[app]; found && (run.CheckRunID < held.CheckRunID || run.CheckRunID == held.CheckRunID && !replaces(run, held)) {
		return runs
	}
	if runs == nil {
		runs = map[string]AppRun{}
	}
	runs[app] = run
	return runs
}

func appRunMayReplace(run, held AppRun) bool {
	return observationMayReplace(run.ObservedAt, held.ObservedAt, run.Status, held.Status)
}

func appRunRanksAbove(run, held AppRun) bool {
	return appRunOrder(run, held) > 0
}

func keepAppRuns(st *State, name string, runs map[string]AppRun) bool {
	own := st.Checks[name]
	delete(runs, own.AppID)
	maps.DeleteFunc(runs, func(_ string, run AppRun) bool { return run.CheckRunID == own.CheckRunID })
	if maps.Equal(runs, st.ChecksByApp[name]) {
		return false
	}
	if len(runs) == 0 {
		delete(st.ChecksByApp, name)
		if len(st.ChecksByApp) == 0 {
			st.ChecksByApp = nil
		}
		return true
	}
	if st.ChecksByApp == nil {
		st.ChecksByApp = map[string]map[string]AppRun{}
	}
	st.ChecksByApp[name] = runs
	return true
}

func concludes(c Check) bool {
	return c.CheckRunID > 0 && c.Status == "completed" && !cievidence.Conclusion(c.Conclusion).RanNothing() && classify(c) != catRunning
}

func (c Check) concludedRun() ConcludedRun {
	return ConcludedRun{CheckRunID: c.CheckRunID, Conclusion: c.Conclusion, URL: c.URL, ObservedAt: c.ObservedAt}
}

func checkStart(c Check) time.Time {
	if started, err := time.Parse(time.RFC3339, c.StartedAt); err == nil {
		return started
	}
	observed, _ := time.Parse(time.RFC3339, c.ObservedAt)
	return observed
}

func provesCIOK(name string, c Check) bool {
	return contracts.NamesCIOK(name) && contracts.CIOKRunProves(checkStart(c))
}

func beforeCIOKEndRun(name string, c Check) CIOKRun {
	if c.CheckRunID == 0 || c.Status != "completed" || !provesCIOK(name, c) {
		return CIOKRun{}
	}
	return CIOKRun{ConcludedRun: c.concludedRun(), StartedAt: c.StartedAt}
}

func foldBeforeCIOKEnd(name string, own *Check, c Check) {
	if !contracts.NamesCIOK(name) || provesCIOK(name, *own) {
		own.BeforeCIOKEnd = CIOKRun{}
		return
	}
	for _, run := range [2]CIOKRun{c.BeforeCIOKEnd, beforeCIOKEndRun(name, c)} {
		if run.CheckRunID > 0 && run.CheckRunID != own.CheckRunID && beforeCIOKEndOrder(run, own.BeforeCIOKEnd) > 0 {
			own.BeforeCIOKEnd = run
		}
	}
}

func beforeCIOKEndOrder(a, b CIOKRun) int {
	return cmp.Or(
		cmp.Compare(a.CheckRunID, b.CheckRunID),
		observedOrder(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.Conclusion, b.Conclusion),
		strings.Compare(a.URL, b.URL),
		strings.Compare(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.StartedAt, b.StartedAt))
}

func concludedMayReplace(run Check, kept ConcludedRun) bool {
	if run.CheckRunID != kept.CheckRunID {
		return run.CheckRunID > kept.CheckRunID
	}
	return observationMayReplace(run.ObservedAt, kept.ObservedAt, run.Status, "completed")
}

func (s *Store) mergeBotRun(observation contracts.CIObservation) bool {
	return s.mergeBotApp != "" && observation.CheckName == checknames.MergeBotCheck && observation.AppID == s.mergeBotApp
}

func (s *Store) mergeWindowRun(observation contracts.CIObservation) bool {
	return s.mergeWindowApp != "" && observation.CheckName == checknames.MergeWindowCheck && observation.AppID == s.mergeWindowApp
}

func (s *Store) RecordSuite(ctx context.Context, observation contracts.CIObservation) error {
	_, err := s.recordSuite(ctx, observation, byWebhook)
	return err
}

func (s *Store) recordSuite(ctx context.Context, observation contracts.CIObservation, source writeSource) (bool, error) {
	return s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, "", s.marked(source, func(st *State) bool {
		return s.applySuite(st, observation)
	}))
}

func (s *Store) applySuite(st *State, observation contracts.CIObservation) bool {
	if st.Suites == nil {
		st.Suites = map[string]Suite{}
	}
	next := Suite{
		ID:            observation.SuiteID,
		AppID:         observation.AppID,
		Status:        observation.Status,
		Conclusion:    observation.Conclusion,
		ObservedAt:    observation.ObservedAt,
		NoPullRequest: observation.SuiteListsNoPullRequest,
	}
	if awaitsApproval(next) {
		next.Status = approvalWaitStatus
	}
	if current, ok := st.Suites[observation.SuiteID]; ok {
		if !observationMayReplace(observation.ObservedAt, current.ObservedAt, observation.Status, reportedStatus(current)) || current == next {
			return false
		}
		relisted := current
		relisted.NoPullRequest = next.NoPullRequest
		if relisted == next {
			st.Suites[observation.SuiteID] = next
			return true
		}
	}
	st.Suites[observation.SuiteID] = next
	rearm(st)
	st.SettledHash = ""
	st.LastEventAt = s.clock.Now().UnixMilli()
	return true
}

func (s *Store) recordStatus(ctx context.Context, observation contracts.StatusObservation) (bool, error) {
	if observation.Context == "" || !contracts.TerminalStatusState(observation.State) {
		return false, fmt.Errorf("cistore: commit status %q in state %q not recorded: the record keeps a status in success, failure or error alone",
			observation.Context, observation.State)
	}
	name := observation.Context
	return s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, name, s.marked(byRead, func(st *State) bool {
		next := Status{
			Context:     name,
			State:       observation.State,
			CreatedAt:   observation.CreatedAt,
			URL:         observation.URL,
			Description: observation.Description,
		}
		current, held := st.Statuses[name]
		if held {
			if !statusMayReplace(observation.CreatedAt, current.CreatedAt) {
				return false
			}
			next.ObservedAt = current.ObservedAt
			if current == next {
				return false
			}
		}
		now := s.clock.Now().UnixMilli()
		next.ObservedAt = now
		if st.Statuses == nil {
			st.Statuses = map[string]Status{}
		}
		st.Statuses[name] = next
		if !held || current.State != next.State {
			rearm(st)
			st.SettledHash = ""
			st.LastEventAt = now
		}
		return true
	}))
}

func statusMayReplace(incomingAt, storedAt string) bool {
	return observationMayReplace(incomingAt, storedAt, "completed", "completed")
}

func rearm(st *State) {
	if !st.SettledEmitted && (st.Claim == nil || st.Claim.Generation != st.Generation) {
		return
	}
	bumpGeneration(st)
	st.SettledEmitted = false
}

func bumpGeneration(st *State) {
	st.Generation++
}

func observationMayReplace(incomingAt, storedAt, incomingStatus, storedStatus string) bool {
	incoming, incomingErr := time.Parse(time.RFC3339, incomingAt)
	stored, storedErr := time.Parse(time.RFC3339, storedAt)
	incomingValid := incomingErr == nil
	storedValid := storedErr == nil
	switch {
	case incomingValid && storedValid:
		if incoming.Before(stored) {
			return false
		}
		if incoming.After(stored) {
			return true
		}
		return statusRank(incomingStatus) >= statusRank(storedStatus)
	case !incomingValid && storedValid:
		return false
	case incomingValid:
		return true
	default:
		return true
	}
}

func statusRank(status string) int {
	if status == "completed" {
		return 1
	}
	return 0
}

func checkRunIDIsOlder(incoming, stored uint64) bool {
	return incoming < stored
}

func MergeStates(states ...State) State {
	if len(states) == 0 {
		return State{}
	}
	first := states[0]
	for _, st := range states[1:] {
		if identityOrder(st, first) < 0 {
			first = st
		}
	}
	merged := State{Owner: first.Owner, Repo: first.Repo, Number: first.Number, SHA: first.SHA,
		Checks: map[string]Check{}, Suites: map[string]Suite{}}
	byApp := map[string]map[string]AppRun{}
	for _, st := range states {
		for name, check := range st.Checks {
			if held, ok := merged.Checks[name]; !ok || checkOrder(check, held) > 0 {
				merged.Checks[name] = check
			}
			if !check.MergeWindow && !check.MergeBot && check.AppID != "" && check.CheckRunID != 0 {
				byApp[name] = foldAppRun(byApp[name], check.AppID, check.appRun(), appRunRanksAbove)
			}
		}
		for name, appRuns := range st.ChecksByApp {
			runs := byApp[name]
			for app, run := range appRuns {
				runs = foldAppRun(runs, app, run, appRunRanksAbove)
			}
			if len(runs) > 0 {
				byApp[name] = runs
			}
		}
		for id, suite := range st.Suites {
			if held, ok := merged.Suites[id]; !ok || suiteOrder(suite, held) > 0 {
				merged.Suites[id] = suite
			}
		}
		for name, status := range st.Statuses {
			if merged.Statuses == nil {
				merged.Statuses = map[string]Status{}
			}
			if held, ok := merged.Statuses[name]; !ok || statusOrder(status, held) > 0 {
				merged.Statuses[name] = status
			}
		}
		merged.Webhook = merged.Webhook || st.Webhook
		merged.Overflowed = merged.Overflowed || st.Overflowed
		merged.WebhookAt = max(merged.WebhookAt, st.WebhookAt)
		merged.LastEventAt = max(merged.LastEventAt, st.LastEventAt)
		merged.Schema = max(merged.Schema, st.Schema)
	}
	for name, check := range merged.Checks {
		if !contracts.NamesCIOK(name) {
			continue
		}
		check.BeforeCIOKEnd = CIOKRun{}
		for _, st := range states {
			if held, ok := st.Checks[name]; ok {
				foldBeforeCIOKEnd(name, &check, held)
			}
		}
		merged.Checks[name] = check
	}
	for name, runs := range byApp {
		keepAppRuns(&merged, name, runs)
	}
	return merged
}

func identityOrder(a, b State) int {
	return cmp.Or(
		strings.Compare(Key(a.Owner, a.Repo, a.Number, a.SHA), Key(b.Owner, b.Repo, b.Number, b.SHA)),
		strings.Compare(a.Owner, b.Owner), strings.Compare(a.Repo, b.Repo),
		strings.Compare(a.Number, b.Number), strings.Compare(a.SHA, b.SHA))
}

func checkOrder(a, b Check) int {
	if order := appRunOrder(a.appRun(), b.appRun()); order != 0 {
		return order
	}
	return cmp.Or(
		strings.Compare(a.URL, b.URL),
		strings.Compare(a.Name, b.Name),
		strings.Compare(a.AppID, b.AppID),
		strings.Compare(a.StartedAt, b.StartedAt))
}

func appRunOrder(a, b AppRun) int {
	return cmp.Or(
		cmp.Compare(a.CheckRunID, b.CheckRunID),
		observedOrder(a.ObservedAt, b.ObservedAt),
		cmp.Compare(progressRank(a.Status), progressRank(b.Status)),
		concludedOrder(a.Conclusion, b.Conclusion),
		strings.Compare(a.Conclusion, b.Conclusion),
		strings.Compare(a.Status, b.Status),
		strings.Compare(a.ObservedAt, b.ObservedAt))
}

func suiteOrder(a, b Suite) int {
	return cmp.Or(
		observedOrder(a.ObservedAt, b.ObservedAt),
		cmp.Compare(progressRank(reportedStatus(a)), progressRank(reportedStatus(b))),
		concludedOrder(a.Conclusion, b.Conclusion),
		strings.Compare(a.Conclusion, b.Conclusion),
		strings.Compare(a.Status, b.Status),
		strings.Compare(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.AppID, b.AppID),
		boolOrder(a.NoPullRequest, b.NoPullRequest))
}

func statusOrder(a, b Status) int {
	return cmp.Or(
		observedOrder(a.CreatedAt, b.CreatedAt),
		strings.Compare(a.State, b.State),
		strings.Compare(a.CreatedAt, b.CreatedAt),
		cmp.Compare(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.URL, b.URL),
		strings.Compare(a.Description, b.Description),
		strings.Compare(a.Context, b.Context))
}

func observedOrder(a, b string) int {
	at, aErr := time.Parse(time.RFC3339, a)
	bt, bErr := time.Parse(time.RFC3339, b)
	switch {
	case aErr == nil && bErr == nil:
		return at.Compare(bt)
	case aErr == nil:
		return 1
	case bErr == nil:
		return -1
	}
	return 0
}

func progressRank(status string) int {
	switch status {
	case "completed":
		return 3
	case "in_progress":
		return 2
	case "queued":
		return 1
	}
	return 0
}

func concludedOrder(a, b string) int {
	return boolOrder(a != "", b != "")
}

func boolOrder(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

var ErrRecordOverflowed = errors.New("cistore: the CI record overflowed")

type OverflowError struct {
	Owner, Repo, Number, SHA string
	ExpiresAt, LastExpiresAt time.Time
	MultiKey                 bool
}

func (e *OverflowError) Error() string {
	return fmt.Sprintf("cistore: a CI record of %s/%s#%s at %s overflowed, so the listener never settles it and no read mends it",
		e.Owner, e.Repo, e.Number, e.SHA)
}

func (e *OverflowError) Unwrap() error {
	return ErrRecordOverflowed
}

func casBackoff(attempt int) time.Duration {
	base := time.Millisecond << attempt
	if base <= 0 || base > recordBackoffCap {
		base = recordBackoffCap
	}
	return time.Duration(rand.Int64N(int64(base) + 1))
}

func (s *Store) casState(key string, apply func(st *State) (ok bool, err error)) (State, bool, error) {
	kv, epoch := s.watcher.Handle()
	state, revision, ok, err := s.casRecord(context.Background(), kv, key, kv.Update, func(st *State) (bool, error) {
		ok, err := apply(st)
		if ok && err == nil {
			st.Schema = recordSchema
		}
		return ok, err
	})
	if err != nil || !ok {
		return state, ok, err
	}
	written := cachedOf(state, revision)
	written.stored = time.Now().UnixMilli()
	s.mu.Lock()
	moved := s.movedLocked(epoch, key, revision)
	s.cache.Put(s.watcher, epoch, key, written, revision)
	if moved {
		s.markChangedLocked(key)
	}
	s.mu.Unlock()
	return state, true, nil
}

func (s *Store) casRecord(ctx context.Context, kv bus.KeyValue, key string, update func(key string, value []byte, last uint64) (uint64, error), apply func(st *State) (ok bool, err error)) (State, uint64, bool, error) {
	deadline := s.clock.Now().Add(recordBudget)
	fromLeader := false
	for attempt := 0; ; attempt++ {
		var entry nats.KeyValueEntry
		var err error
		if fromLeader {
			entry, err = kv.GetFromLeader(ctx, key)
		} else {
			entry, err = kv.Get(key)
		}
		if errors.Is(err, nats.ErrKeyNotFound) && !fromLeader {
			fromLeader = true
			continue
		}
		if err != nil {
			return State{}, 0, false, err
		}
		var state State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			return State{}, 0, false, err
		}
		ok, err := apply(&state)
		if err != nil {
			return State{}, 0, false, err
		}
		if !ok {
			if !fromLeader {
				fromLeader = true
				continue
			}
			return state, 0, false, nil
		}
		buf, err := json.Marshal(&state)
		if err != nil {
			return State{}, 0, false, err
		}
		if s.casHook != nil {
			s.casHook(key)
		}
		revision, err := update(key, buf, entry.Revision())
		if err == nil {
			return state, revision, true, nil
		}
		if !bus.IsCASConflict(err) {
			return State{}, 0, false, err
		}
		if s.clock.Now().After(deadline) {
			return State{}, 0, false, errors.New("cistore: state transition exceeded CAS budget")
		}
		fromLeader = true
		if err := s.clock.Sleep(ctx, casBackoff(attempt)); err != nil {
			return State{}, 0, false, err
		}
	}
}

func (s *Store) ClaimSettlement(key, expectedHash string, expectedGeneration uint64, now int64, debounce time.Duration) (State, bool, error) {
	var claimID string
	state, claimed, err := s.casState(key, func(state *State) (bool, error) {
		if state.Claim != nil || state.Generation != expectedGeneration {
			return false, nil
		}
		current := cachedOf(*state, 0)
		if current.Hash() != expectedHash || !due(current, now, debounce) {
			return false, nil
		}
		verify := s.verify && !resettles(state.SettledHash, expectedHash)
		if verify && claimID == "" {
			claimID = id.New()
		}
		state.Claim = &SettlementClaim{
			Hash:       expectedHash,
			Generation: expectedGeneration,
			ClaimedAt:  s.clock.Now().UnixMilli(),
			Verify:     verify,
		}
		if verify {
			state.Claim.ID = claimID
		}
		return true, nil
	})
	if err != nil || !claimed {
		return State{}, false, err
	}
	return state, true, nil
}

func (s *Store) ClaimStillHeld(key string, generation uint64, hash, claimID string, claimedAt int64, requested uint64, now int64, debounce time.Duration) (State, bool, error) {
	kv := s.kv()
	entry, err := kv.GetFromLeader(context.Background(), key)
	if err != nil {
		return State{}, false, err
	}
	var state State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		return State{}, false, err
	}
	held := !state.SettledEmitted &&
		state.Generation == generation &&
		state.Claim.sameHolder(claimID, generation, claimedAt) &&
		state.Claim.Hash == hash &&
		SettlementReady(state) &&
		state.Hash() == hash
	if requested == 0 || !held {
		return state, held, nil
	}
	if !claimLive(state.Claim, now, debounce) || state.VerifiedRev < requested || state.VerifiedRev >= entry.Revision() {
		return state, false, nil
	}
	read, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	stream, err := streamIdentity(read, kv)
	if err != nil {
		return State{}, false, err
	}
	return state, state.VerifiedStream == stream, nil
}

func (s *Store) TakeOverClaim(key string, generation uint64, hash string, staleBefore, now int64, debounce time.Duration) (State, bool, error) {
	state, taken, err := s.casState(key, func(state *State) (bool, error) {
		claim := state.Claim
		if claim == nil || claim.ID == "" || !claim.Verify || claim.Generation != generation || claim.Hash != hash ||
			state.Generation != generation || claim.ClaimedAt >= staleBefore {
			return false, nil
		}
		current := cachedOf(*state, 0)
		if current.Hash() != hash || !due(current, now, debounce) {
			return false, nil
		}
		claim.ClaimedAt = max(s.clock.Now().UnixMilli(), claim.ClaimedAt+1)
		return true, nil
	})
	if err != nil || !taken {
		return State{}, false, err
	}
	return state, true, nil
}

func (s *Store) ReclaimSettlement(key string, generation uint64, staleBefore int64) (bool, error) {
	_, reclaimed, err := s.casState(key, func(state *State) (bool, error) {
		if state.Claim == nil ||
			state.Claim.Generation != generation ||
			(state.Generation == generation && state.Claim.ClaimedAt >= staleBefore) {
			return false, nil
		}
		state.Claim = nil
		bumpGeneration(state)
		return true, nil
	})
	return reclaimed, err
}

func (s *Store) ReleaseClaim(key string, generation uint64, claimID string, claimedAt int64) (bool, error) {
	_, released, err := s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(claimID, generation, claimedAt) {
			return false, nil
		}
		state.Claim = nil
		bumpGeneration(state)
		return true, nil
	})
	return released, err
}

func (s *Store) MarkSettled(key string, published State) (bool, error) {
	generation := published.Generation
	if published.Claim == nil || published.Claim.Generation != generation {
		return false, nil
	}
	_, marked, err := s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(published.Claim.ID, generation, published.Claim.ClaimedAt) {
			return false, nil
		}
		state.EmittedCount++
		if state.Generation == generation && state.Claim.Hash == state.Hash() {
			state.SettledEmitted = true
			if state.Claim.Verify || resettles(state.SettledHash, state.Claim.Hash) {
				state.SettledHash = state.Claim.Hash
			} else {
				state.SettledHash = ""
			}
			if !sameMergeWindowRuns(*state, published) {
				rearm(state)
			}
		}
		state.Claim = nil
		return true, nil
	})
	return marked, err
}

func sameMergeWindowRuns(a, b State) bool {
	for name, check := range a.Checks {
		if check.MergeWindow && b.Checks[name] != check {
			return false
		}
	}
	for name, check := range b.Checks {
		if check.MergeWindow && a.Checks[name] != check {
			return false
		}
	}
	return true
}

func resettles(settledHash, hash string) bool {
	return settledHash != "" && settledHash == hash
}

func (s *Store) markOverflowed(key string) error {
	_, _, err := s.casState(key, func(state *State) (bool, error) {
		if state.Overflowed {
			return false, nil
		}
		state.Overflowed = true
		return true, nil
	})
	return err
}

const approvalWaitStatus = "waiting"

func awaitsApproval(suite Suite) bool {
	actions := contracts.GithubSuiteCanHold(suite.AppID)
	return actions && suite.Status == "completed" && suite.Conclusion == "action_required" && suite.NoPullRequest
}

func reportedStatus(s Suite) string {
	if s.Status == approvalWaitStatus && s.Conclusion == "action_required" {
		return "completed"
	}
	return s.Status
}

func SettlementReady(st State) bool {
	if st.Overflowed || !terminal(st) {
		return false
	}
	if !hasCheckRunID(st) {
		return false
	}
	for _, suite := range st.Suites {
		if suiteHolds(suite) {
			return false
		}
	}
	return true
}

func suiteHolds(suite Suite) bool {
	if suite.Status == "completed" {
		return awaitsApproval(suite)
	}
	return contracts.GithubSuiteCanHold(suite.AppID)
}

func hasCheckRunID(st State) bool {
	for _, check := range st.Checks {
		if check.CheckRunID > 0 {
			return true
		}
	}
	return false
}

func terminal(st State) bool {
	if len(st.Checks) == 0 {
		return false
	}
	for _, check := range st.Checks {
		switch classify(check) {
		case catRunning, catQueued:
			return false
		}
	}
	return true
}
