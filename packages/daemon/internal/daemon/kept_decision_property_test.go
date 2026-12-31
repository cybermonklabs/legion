package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"regexp"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	keptPropertyRuns     = 30
	keptPropertySteps    = 100
	keptPropertyTest     = "TestKeptDecisionsReachTheCurrentArchitectOnce"
	keptQuiesceBound     = 400
	keptRoot             = "LEGION-1"
	keptChild            = "LEGION-2"
	keptChildPullRequest = 42
	keptGrandchild       = "LEGION-3"
	keptQueued           = "LEGION-4"
	keptBlocker          = "LEGION-9"
	keptTogether         = 3
	keptCrashLapseSteps  = 3
)

type keptTelling struct {
	ref              string
	prompt           bool
	hears            bool
	retold           bool
	afterFailedWrite bool
	named            uint64
	root             uint64
	row              int64
	tree             string
	issueTree        string
	how              string
	step             int
}

type keptRef struct {
	ref   string
	issue string
}

type keptPublishMode int

const (
	keptDelivers keptPublishMode = iota
	keptNoHolder
	keptRefuses
	keptReceiptTimeout
	keptDenied
	keptDeliveryFailed
	keptStores
	keptEnds
	keptLosesAnswer
	keptModes

	keptListenerModes = keptStores
)

func (m keptPublishMode) String() string {
	switch m {
	case keptNoHolder:
		return "no-holder"
	case keptRefuses:
		return "refused"
	case keptReceiptTimeout:
		return "receipt-timeout"
	case keptDenied:
		return "denied"
	case keptDeliveryFailed:
		return "delivery-failed"
	case keptStores:
		return "stored"
	case keptEnds:
		return "ended"
	case keptLosesAnswer:
		return "answer-lost"
	default:
		return "delivers"
	}
}

type keptRace struct {
	what    string
	mode    keptPublishMode
	run     func() error
	ran     bool
	err     error
	outcome string
	unrun   func() error
}

type keptPublisher struct {
	fakeRoleListener
	t         *testing.T
	mu        sync.Mutex
	mode      keptPublishMode
	delivered []outboxPublish
	answered  [keptModes]int
	fates     map[int64]*keptFate
	restarts  int
	pastEnd   []string

	raceMu sync.Mutex
	race   *keptRace

	atPublish func(topic string) (uint64, bool, error)
	genMu     sync.Mutex
	genAt     map[string]uint64
	genErr    error
}

func (p *keptPublisher) Publish(_ context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return p.publish(topic, message, unmarked(payload), key, false)
}

func (p *keptPublisher) PublishKept(_ context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return p.publish(topic, message, unmarked(payload), key, true)
}

func (p *keptPublisher) publish(topic, message string, payload any, key string, keep bool) (notify.Published, error) {
	notice, isNotice := payload.(record.Notice)
	catchUp := isNotice && notice.CatchUp != nil
	var raced *keptRace
	if catchUp {
		p.noteGeneration(topic, key)
		p.noteSendAfterAnEnd(key)
		raced = p.disarm()
	}
	if raced != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			raced.err = raced.run()
		}()
		testwait.Receive(p.t, "the operation raced with the publish ("+raced.what+") to end", done)
		raced.ran = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	sent := outboxPublish{topic: topic, message: message, key: key, payload: payload, keep: keep}
	mode, err := p.answer(topic, payload, key, raced)
	if catchUp {
		if settled, known := p.settled(sent, mode); known {
			mode, err = settled, nil
		}
		p.answered[mode]++
	}
	if err != nil {
		if catchUp && mode == keptReceiptTimeout {
			p.timesOut(sent)
		}
		return notify.Published{}, err
	}
	var taken notify.Published
	if catchUp {
		taken, err = p.take(sent, mode)
	}
	if err == nil && !taken.Kept {
		p.delivered = append(p.delivered, sent)
	}
	return taken, err
}

func (p *keptPublisher) noteGeneration(topic, key string) {
	if p.atPublish == nil {
		return
	}
	generation, known, err := p.atPublish(topic)
	p.genMu.Lock()
	defer p.genMu.Unlock()
	if err != nil {
		p.genErr = errors.Join(p.genErr, err)
		return
	}
	if _, seen := p.genAt[key]; known && !seen {
		p.genAt[key] = generation
	}
}

func (p *keptPublisher) generationAtPublish(key string) (uint64, bool, error) {
	p.genMu.Lock()
	defer p.genMu.Unlock()
	generation, known := p.genAt[key]
	return generation, known, p.genErr
}

func (p *keptPublisher) answer(topic string, payload any, key string, raced *keptRace) (keptPublishMode, error) {
	mode := p.mode
	if raced != nil {
		mode = raced.mode
	}
	switch mode {
	case keptNoHolder:
		return mode, fmt.Errorf("publish notice to %s: listener returned 404 Not Found: %w", topic, notify.ErrNoHolder)
	case keptRefuses:
		return mode, fmt.Errorf("publish notice to %s: listener returned 403 Forbidden: %w", topic,
			notify.ErrRefusedByHolder{Holder: "ses-other"})
	case keptDenied:
		return mode, fmt.Errorf("publish notice to %s: listener returned 403 Forbidden: %w", topic,
			notify.ErrPublishDenied{Message: fmt.Sprintf(
				"envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to %q", topic)})
	case keptDeliveryFailed:
		return mode, fmt.Errorf("publish notice to %s: listener returned 504 Gateway Timeout: %w", topic,
			notify.ErrNotDelivered{Reason: notify.ReasonDeliveryFailed, EventID: key})
	case keptStores, keptEnds, keptLosesAnswer:
		return mode, nil
	case keptReceiptTimeout:
		if notice, ok := payload.(record.Notice); ok && (raced != nil || notice.Resends == 0) {
			return mode, fmt.Errorf("publish notice to %s: listener returned 504 Gateway Timeout: %w", topic,
				notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses-other"})
		}
	}
	return keptDelivers, nil
}

func (p *keptPublisher) setMode(mode keptPublishMode) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mode = mode
}

func (p *keptPublisher) arm(race *keptRace) {
	p.raceMu.Lock()
	defer p.raceMu.Unlock()
	p.race = race
}

func (p *keptPublisher) disarm() *keptRace {
	p.raceMu.Lock()
	defer p.raceMu.Unlock()
	race := p.race
	p.race = nil
	return race
}

func (p *keptPublisher) answers() [keptModes]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.answered
}

func (p *keptPublisher) published() []outboxPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]outboxPublish(nil), p.delivered...)
}

type keptForgetStore struct {
	record.Store
	fails          atomic.Bool
	run            *keptRun
	failedTellings sync.Map
	failsToldMark  atomic.Bool
}

func (s *keptForgetStore) ForgetKeptDecisions(ctx context.Context, tx pgx.Tx, root string, kept record.KeptDecisions, row int64) (record.KeptDecisions, error) {
	if s.fails.Load() {
		return record.KeptDecisions{}, errors.New("tester: the forget's transaction did not commit")
	}
	return s.Store.ForgetKeptDecisions(ctx, tx, root, kept, row)
}

func (s *keptForgetStore) tellingFailed(row int64) bool {
	_, failed := s.failedTellings.Load(row)
	return failed
}

type keptClaimStore struct{ *store.Store }

func (s keptClaimStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	over, err := s.PutClaim(ctx, c)
	c.Over = over
	return c, err
}

func (keptClaimStore) CheckLaunch(context.Context, supervise.Claim) error { return nil }

type keptRuntime struct {
	*fake.Runtime
	mu       sync.Mutex
	refuses  bool
	refusals int
}

var _ runtime.Runtime = (*keptRuntime)(nil)

func (r *keptRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := r.refusal(); err != nil {
		return runtime.Locator{}, err
	}
	return r.Runtime.Spawn(ctx, spec)
}

func (r *keptRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := r.refusal(); err != nil {
		return runtime.Locator{}, err
	}
	return r.Runtime.Resume(ctx, prev, spec)
}

func (r *keptRuntime) refusal() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.refuses {
		return nil
	}
	r.refusals++
	return errors.New("tester: no process could be opened for the claim")
}

func (r *keptRuntime) setRefuses(refuses bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refuses = refuses
}

func (r *keptRuntime) refusing() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refuses
}

func (r *keptRuntime) refused() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refusals
}

type keptConn struct {
	*fake.Conn
	mu   sync.Mutex
	gate *keptGate
}

var _ runtime.Conn = (*keptConn)(nil)

type keptGate struct {
	arrived chan struct{}
	release chan struct{}
	refusal *keptRefusal
}

const keptBusyRefusal = "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."

var keptBusy = &keptRefusal{reason: keptBusyRefusal, code: shimwire.CodeSessionBusy}

func busyAnswer(prompt shimwire.Prompt) shimwire.Response {
	return shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: false, Error: keptBusyRefusal, Code: shimwire.CodeSessionBusy}
}

const keptSendBound = 5 * time.Second

func newKeptConn() *keptConn { return &keptConn{Conn: fake.NewConn()} }

func (c *keptConn) hold(refusal *keptRefusal) *keptGate {
	gate := &keptGate{arrived: make(chan struct{}), release: make(chan struct{}), refusal: refusal}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gate = gate
	return gate
}

func (c *keptConn) standDown(gate *keptGate) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gate != gate {
		return false
	}
	c.gate = nil
	return true
}

func (c *keptConn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	c.mu.Lock()
	gate := c.gate
	c.gate = nil
	c.mu.Unlock()
	if gate == nil {
		return c.Conn.Prompt(ctx, send, message)
	}
	close(gate.arrived)
	select {
	case <-gate.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	if gate.refusal != nil {
		return *gate.refusal
	}
	return c.Conn.Prompt(ctx, send, message)
}

type keptRefusal struct{ reason, code string }

func (r keptRefusal) Error() string         { return r.reason + ": " + runtime.ErrPromptRefused.Error() }
func (r keptRefusal) Is(target error) bool  { return target == runtime.ErrPromptRefused }
func (r keptRefusal) RefusalReason() string { return r.reason }
func (r keptRefusal) RefusalOutcome() runtime.Outcome {
	return stream.PromptRefusalOutcome(r.code)
}

type keptCounts struct {
	refusedLaunches      int
	failedClaim          int
	retriedFailed        int
	endedCatchUps        int
	endedByFailure       int
	raced                int
	together             int
	handovers            int
	handoversWithoutRun  int
	orphans              int
	adoptions            int
	closes               int
	streamed             int
	foreign              int
	mergeReadyParks      int
	mergeReadyHandOvers  int
	handedInPublish      int
	handedBeforeConfirm  int
	supersededTimeouts   int
	refusedConfirmations int
	lateRefusals         int
	interruptedTasks     int
	unread               keptTally
	reads                keptTally
	publishes            [keptModes]int
}

func (c *keptCounts) add(other keptCounts) {
	c.refusedLaunches += other.refusedLaunches
	c.failedClaim += other.failedClaim
	c.retriedFailed += other.retriedFailed
	c.endedCatchUps += other.endedCatchUps
	c.endedByFailure += other.endedByFailure
	c.raced += other.raced
	c.together += other.together
	c.handovers += other.handovers
	c.handoversWithoutRun += other.handoversWithoutRun
	c.orphans += other.orphans
	c.adoptions += other.adoptions
	c.closes += other.closes
	c.streamed += other.streamed
	c.foreign += other.foreign
	c.mergeReadyParks += other.mergeReadyParks
	c.mergeReadyHandOvers += other.mergeReadyHandOvers
	c.handedInPublish += other.handedInPublish
	c.handedBeforeConfirm += other.handedBeforeConfirm
	c.supersededTimeouts += other.supersededTimeouts
	c.refusedConfirmations += other.refusedConfirmations
	c.lateRefusals += other.lateRefusals
	c.interruptedTasks += other.interruptedTasks
	c.unread.add(other.unread)
	c.reads.add(other.reads)
	for mode := range c.publishes {
		c.publishes[mode] += other.publishes[mode]
	}
}

func (c keptCounts) String() string {
	return fmt.Sprintf("%d launches refused, %d claim failures, %d starts relaunched a failed claim, "+
		"%d catch-ups finished for an architect that will not hold its role again (%d of them a failed claim); "+
		"%d publishes held open for an interleaving, %d steps ran rows at once, %d members handed over (%d without their run), "+
		"%d children orphaned by a person's todo, %d queued roots adopted, %d trees closed, "+
		"%d parks left a merge-ready child behind a lingering root that is not done, of which %d members such a close handed over, "+
		"%d restarts met a streaming agent, %d foreign turns, %d receipt timeouts the re-hold queued no copy for, "+
		"%d hand-overs inside a catch-up's publish, %d hand-overs between a held task and its confirmation; "+
		"%d sends refused busy after a turn of the agent's own confirmed them, %d replayed refusals took a confirmation back, "+
		"%d processes died in a task's turn; of the catch-ups that ended unread: %s; further reads of a decision: %s; "+
		"catch-up publishes answered: %d delivered, %d no-holder, %d refused, %d receipt-timeout, %d denied, %d delivery-failed, "+
		"%d stored, %d ended, %d answers lost",
		c.refusedLaunches, c.failedClaim, c.retriedFailed, c.endedCatchUps, c.endedByFailure,
		c.raced, c.together, c.handovers, c.handoversWithoutRun, c.orphans, c.adoptions, c.closes,
		c.mergeReadyParks, c.mergeReadyHandOvers,
		c.streamed, c.foreign, c.supersededTimeouts, c.handedInPublish, c.handedBeforeConfirm,
		c.refusedConfirmations, c.lateRefusals, c.interruptedTasks, c.unread, c.reads,
		c.publishes[keptDelivers], c.publishes[keptNoHolder], c.publishes[keptRefuses],
		c.publishes[keptReceiptTimeout], c.publishes[keptDenied], c.publishes[keptDeliveryFailed],
		c.publishes[keptStores], c.publishes[keptEnds], c.publishes[keptLosesAnswer])
}

type keptTree struct {
	key     string
	issue   record.Issue
	token   claim.Token
	conn    *keptConn
	topic   string
	prompts int
	handed  bool
}

type keptDeparture struct {
	from string
	rows int64
}

type keptRun struct {
	t     *testing.T
	ctx   context.Context
	seed  int64
	rng   *rand.Rand
	steps int
	step  int
	trace []string

	pool      *store.Pool
	records   *keptForgetStore
	engine    *workflow.Engine
	admission *admit.Admission
	trees     *store.Store
	claims    keptClaimStore
	rt        *keptRuntime
	publisher *keptPublisher
	sup       *supervisor
	runner    *outbox
	stateDir  string
	observer  *keptObserverMeasurements

	root       *keptTree
	child      *keptTree
	grandchild *keptTree
	queued     *keptTree
	roots      []*keptTree

	decided                          int
	at                               time.Time
	tracked                          []keptRef
	told                             map[string][]keptTelling
	rowGen                           map[int64]uint64
	refIssue                         map[string]string
	decoded                          map[int64]record.OutboxPayload
	sent                             map[string]bool
	keys                             map[string]bool
	applied                          map[string]bool
	resent                           map[string]int64
	refused                          map[string]bool
	owedTree                         map[string]string
	departed                         map[string][]keptDeparture
	treeBefore                       map[string]string
	owedBefore                       map[string]bool
	nobodyRead                       map[string]bool
	untold                           map[string][]keptUntoldRead
	takenBack                        map[string][]int
	unreadEnds                       bool
	rowsBefore                       int64
	closeLog                         *keptLog
	closed                           map[uint64]bool
	publishd                         int
	counts                           keptCounts
	seekHeldHandOver                 bool
	crashed                          map[int64]keptCrashLease
	audit                            *keptLaneAudit
	faults                           keptFaultMarkers
	delivering                       atomic.Int64
	seekToldAgainAfterAFailedWrite   bool
	seekDropBesideADeliveringTelling bool
	seekSpentRehold                  bool
	spentHold                        *keptTree
	seekPlan                         keptSeekPlan
	spentLines                       keptSpentLines
}

func TestKeptDecisionsReachTheCurrentArchitectOnce(t *testing.T) {
	t.Parallel()
	steps := keptPropertyEnv(t, "LEGION_KEPT_PROPERTY_STEPS", keptPropertySteps)
	var mu sync.Mutex
	var all, handedOver, readAgain, reached keptCounts
	var seeds, failedSeeds int
	var modeSeeds [keptModes]int
	t.Run("seeds", func(t *testing.T) {
		for _, seed := range keptPropertySeeds(t) {
			t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
				t.Parallel()
				run := newKeptRun(t, seed, steps)
				run.unreadEnds = true
				run.drive()
				run.quiesce()
				run.held()
				run.report()
				mu.Lock()
				defer mu.Unlock()
				all.add(run.counts)
				seeds++
				if run.counts.failedClaim > 0 {
					failedSeeds++
				}
				for mode, count := range run.counts.publishes {
					if count > 0 {
						modeSeeds[mode]++
					}
				}
			})
		}
	})
	t.Run("hand-overs", func(t *testing.T) {
		driveKeptUnreadHandOvers(t, func(counts keptCounts) {
			mu.Lock()
			defer mu.Unlock()
			handedOver.add(counts)
		})
	})
	t.Run("further reads", func(t *testing.T) {
		driveKeptFurtherReads(t, func(counts keptCounts) {
			mu.Lock()
			defer mu.Unlock()
			readAgain.add(counts)
		})
	})
	t.Logf("%d seeds of %d steps: %s", seeds, steps, all)
	t.Logf("the hand-overs before an unread end: %s; further reads of a decision: %s", handedOver.unread, handedOver.reads)
	t.Logf("the runs that lead to a further read: %s; further reads of a decision: %s", readAgain.unread, readAgain.reads)
	reached.add(all)
	reached.add(handedOver)
	reached.add(readAgain)
	if none := append(reached.unreached(), all.movesNotMade()...); len(none) > 0 && seeds == keptPropertyRuns && steps == keptPropertySteps && !t.Failed() {
		t.Errorf("the %d seeds and the directed runs reached none of %q, so they say nothing about it", seeds, none)
	}
	t.Logf("%d of %d seeds reached a failed architect claim; seeds whose catch-ups met each listener mode: "+
		"%d delivered, %d no-holder, %d refused, %d receipt-timeout, %d denied, %d delivery-failed",
		failedSeeds, seeds, modeSeeds[keptDelivers], modeSeeds[keptNoHolder], modeSeeds[keptRefuses],
		modeSeeds[keptReceiptTimeout], modeSeeds[keptDenied], modeSeeds[keptDeliveryFailed])
}

func keptPropertySeeds(t *testing.T) []int64 {
	t.Helper()
	if named := os.Getenv("LEGION_KEPT_PROPERTY_SEED"); named != "" {
		seed, err := strconv.ParseInt(named, 10, 64)
		if err != nil {
			t.Fatalf("LEGION_KEPT_PROPERTY_SEED=%q is no seed: %v", named, err)
		}
		return []int64{seed}
	}
	runs := keptPropertyEnv(t, "LEGION_KEPT_PROPERTY_RUNS", keptPropertyRuns)
	seeds := make([]int64, 0, runs)
	for seed := 1; seed <= runs; seed++ {
		seeds = append(seeds, int64(seed))
	}
	return seeds
}

func keptPropertyEnv(t *testing.T, name string, fallback int) int {
	t.Helper()
	set := os.Getenv(name)
	if set == "" {
		return fallback
	}
	value, err := strconv.Atoi(set)
	if err != nil || value <= 0 {
		t.Fatalf("%s=%q is no count: %v", name, set, err)
	}
	return value
}

type keptObservation struct {
	calls, acquires, begins, statements, commits int
	total, acquire, begin, statement, commit     time.Duration
	acquiring                                    bool
	acquireStart, queryStart                     time.Time
	query                                        string
}

type keptObservationKey struct{}

type keptObservationTracer struct{}

func (keptObservationTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if sample, _ := ctx.Value(keptObservationKey{}).(*keptObservation); sample != nil {
		sample.acquireStart, sample.acquiring = time.Now(), true
	}
	return ctx
}

func (keptObservationTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if sample, _ := ctx.Value(keptObservationKey{}).(*keptObservation); sample != nil {
		sample.acquires++
		sample.acquire += time.Since(sample.acquireStart)
		sample.acquiring = false
	}
}

func (keptObservationTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if sample, _ := ctx.Value(keptObservationKey{}).(*keptObservation); sample != nil && !sample.acquiring {
		sample.queryStart, sample.query = time.Now(), data.SQL
	}
	return ctx
}

func (keptObservationTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	sample, _ := ctx.Value(keptObservationKey{}).(*keptObservation)
	if sample == nil || sample.acquiring {
		return
	}
	elapsed := time.Since(sample.queryStart)
	switch {
	case strings.HasPrefix(sample.query, "begin"):
		sample.begins++
		sample.begin += elapsed
	case sample.query == "commit":
		sample.commits++
		sample.commit += elapsed
	default:
		sample.statements++
		sample.statement += elapsed
	}
}

type keptSQLTiming struct {
	sql   string
	start time.Time
}

type keptSQLTimingKey struct{}

type keptSQLTracer struct{ observer *keptObserverMeasurements }

func (k keptSQLTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.TrimSpace(data.SQL)
	verb := sql
	if space := strings.IndexAny(sql, " \t\r\n"); space >= 0 {
		verb = sql[:space]
	}
	switch strings.ToLower(verb) {
	case "insert", "update", "delete", "with", "merge":
		return context.WithValue(ctx, keptSQLTimingKey{}, keptSQLTiming{sql: sql, start: time.Now()})
	}
	if strings.HasPrefix(sql, "select key, tree, project, title, parent, phase,") {
		return context.WithValue(ctx, keptSQLTimingKey{}, keptSQLTiming{sql: sql, start: time.Now()})
	}
	return ctx
}

func (k keptSQLTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	query, ok := ctx.Value(keptSQLTimingKey{}).(keptSQLTiming)
	if !ok {
		return
	}
	end := time.Now()
	tag := data.CommandTag
	write := tag.Insert() || tag.Update() || tag.Delete() || strings.HasPrefix(tag.String(), "MERGE ")
	if !write && !strings.HasPrefix(query.sql, "select key, tree, project, title, parent, phase,") {
		return
	}
	var pcs [48]uintptr
	stack := goruntime.CallersFrames(pcs[:goruntime.Callers(2, pcs[:])])
	var site, caller string
	admission := false
	for {
		f, more := stack.Next()
		path := f.Function
		if at := strings.Index(path, "/daemon/internal/"); at >= 0 {
			name := path[at+len("/daemon/internal/"):]
			if strings.HasPrefix(name, "admit.") {
				admission = true
			}
			if site == "" && (strings.HasPrefix(name, "record.") || strings.HasPrefix(name, "daemon.")) {
				site = name
			}
			if caller == "" && site != "" && !strings.HasPrefix(name, "record.") {
				caller = name
			}
		}
		if !more {
			break
		}
	}
	if site == "" {
		site = "unattributed"
	}
	switch {
	case write && admission:
		k.observer.addDetail("admission-write/"+site, query.start, end, tag.RowsAffected())
	case !write:
		k.observer.addDetail("issue-read/"+caller+"/"+site, query.start, end, tag.RowsAffected())
	}
}

type keptAdmissionLogger struct {
	slog.Handler
	observer *keptObserverMeasurements
}

func (k keptAdmissionLogger) Enabled(_ context.Context, level slog.Level) bool {
	return level == slog.LevelInfo
}

func (k keptAdmissionLogger) Handle(_ context.Context, entry slog.Record) error {
	if entry.Message != "admission: pass" {
		return nil
	}
	var fact string
	var start time.Time
	var elapsed time.Duration
	var reads int64
	entry.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "fact":
			fact = a.Value.String()
		case "began":
			start = a.Value.Time()
		case "duration":
			elapsed = a.Value.Duration()
		case "reads":
			reads = a.Value.Int64()
		}
		return true
	})
	k.observer.addDetail("admission-pass/"+fact, start, start.Add(elapsed), reads)
	return nil
}

func keptActionName(action func()) string {
	call := goruntime.FuncForPC(reflect.ValueOf(action).Pointer())
	if call == nil {
		return "unknown"
	}
	_, name, found := strings.Cut(call.Name(), "/daemon/internal/daemon.")
	if found {
		return name
	}
	return call.Name()
}

func (m *keptObserverMeasurements) addDetail(name string, start, end time.Time, rows int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.phases[name] = append(m.phases[name], keptActionSpan{start, end})
	m.detailRows[name] += rows
}

func (m *keptObserverMeasurements) timeDetail(name string) func() {
	start := time.Now()
	return func() { m.addDetail(name, start, time.Now(), 0) }
}

type keptObserverMeasurements struct {
	mu                         sync.Mutex
	reads                      map[string]keptObservation
	phases                     map[string][]keptActionSpan
	detailRows                 map[string]int64
	start, cloned, seedStarted time.Time
	seeded, started            time.Time
	action                     time.Duration
}

func (m *keptObserverMeasurements) report(t *testing.T) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t.Logf("kept fixture spans: scenario=%q started=%d cloned=%d seed-start=%d seeded=%d ready=%d finished=%d actions=%s",
		t.Name(), m.start.UnixNano(), m.cloned.UnixNano(), m.seedStarted.UnixNano(), m.seeded.UnixNano(),
		m.started.UnixNano(), time.Now().UnixNano(), m.action)
	for _, key := range []string{"claimable", "issue", "tree"} {
		s := m.reads[key]
		t.Logf("kept read spans: scenario=%q site=%s calls=%d acquires=%d begins=%d statements=%d commits=%d total=%s acquire=%s begin=%s query-and-decode=%s commit=%s",
			t.Name(), key, s.calls, s.acquires, s.begins, s.statements, s.commits, s.total, s.acquire, s.begin, s.statement, s.commit)
	}
	var rounds strings.Builder
	for _, phase := range []string{"before", "callback", "after"} {
		if rounds.Len() > 0 {
			rounds.WriteByte('/')
		}
		for i, span := range m.phases[phase] {
			if i > 0 {
				rounds.WriteByte(',')
			}
			fmt.Fprint(&rounds, span.end.Sub(span.start).Nanoseconds())
		}
	}
	t.Logf("kept round clocks: scenario=%q round-ns=%s", t.Name(), rounds.String())
	for _, key := range slices.Sorted(maps.Keys(m.detailRows)) {
		var elapsed time.Duration
		for _, span := range m.phases[key] {
			elapsed += span.end.Sub(span.start)
		}
		t.Logf("kept detail clocks: scenario=%q site=%q calls=%d total=%s rows=%d", t.Name(), key, len(m.phases[key]), elapsed, m.detailRows[key])
	}
	for _, phase := range []string{"before", "selection", "callback", "after", "quiesce", "fact", "rank", "execute", "lease-claim", "lease-finish", "lease-retry", "expedite", "machine-join", "outbox-join"} {
		reportKeptActionSpans(t, phase, m.phases[phase])
	}
	product := slices.Concat(m.phases["fact"], m.phases["rank"], m.phases["execute"])
	reportKeptActionSpans(t, "product", product)
}

type keptActionSpan struct {
	start, end time.Time
}

func (m *keptObserverMeasurements) timeAction(phase string) func() {
	start := time.Now()
	return func() {
		end := time.Now()
		m.mu.Lock()
		m.phases[phase] = append(m.phases[phase], keptActionSpan{start, end})
		m.mu.Unlock()
	}
}

func reportKeptActionSpans(t *testing.T, phase string, spans []keptActionSpan) {
	slices.SortFunc(spans, func(a, b keptActionSpan) int { return a.start.Compare(b.start) })
	var total, covered time.Duration
	var end time.Time
	for _, span := range spans {
		total += span.end.Sub(span.start)
		if span.end.After(end) {
			start := span.start
			if end.After(start) {
				start = end
			}
			covered += span.end.Sub(start)
			end = span.end
		}
	}
	t.Logf("kept action spans: scenario=%q phase=%s calls=%d total=%s covered=%s", t.Name(), phase, len(spans), total, covered)
}

func readKeptObserved[T any](r *keptRun, site, what string, read func(context.Context, pgx.Tx) (T, error)) (T, error) {
	var sample keptObservation
	ctx := context.WithValue(r.ctx, keptObservationKey{}, &sample)
	began := time.Now()
	value, err := store.ReadOnly(ctx, r.pool, what, func(_ context.Context, tx pgx.Tx) (T, error) {
		return read(ctx, tx)
	})
	sample.total = time.Since(began)
	m := r.observer
	m.mu.Lock()
	prior := m.reads[site]
	prior.calls++
	prior.acquires += sample.acquires
	prior.begins += sample.begins
	prior.statements += sample.statements
	prior.commits += sample.commits
	prior.total += sample.total
	prior.acquire += sample.acquire
	prior.begin += sample.begin
	prior.statement += sample.statement
	prior.commit += sample.commit
	m.reads[site] = prior
	m.mu.Unlock()
	return value, err
}

func observedKeptPool(t *testing.T, observer *keptObserverMeasurements) *store.Pool {
	t.Helper()
	testdb.RequireUnderBazel(t)
	config, err := pg.PoolConfig(testpg.Clone(t, "legion_outbox_test"))
	if err != nil {
		t.Fatalf("configure a pool on the cloned database: %v", err)
	}
	config.ConnConfig.Tracer = multitracer.New(sqlcheck.Process, keptObservationTracer{}, keptSQLTracer{observer})
	inner, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool on the cloned database: %v", err)
	}
	t.Cleanup(inner.Close)
	pool := store.NewPool(inner)
	pool.UseProject(testpg.Project)
	return pool
}

func newKeptRun(t *testing.T, seed int64, steps int) *keptRun {
	t.Helper()
	ctx := context.Background()
	observer := &keptObserverMeasurements{
		start: time.Now(), reads: make(map[string]keptObservation), phases: make(map[string][]keptActionSpan),
		detailRows: make(map[string]int64),
	}
	t.Cleanup(func() { observer.report(t) })
	pool := observedKeptPool(t, observer)
	observer.cloned = time.Now()
	base := record.NewStore()
	records := &keptForgetStore{Store: base}
	closeLog := &keptLog{}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		slog.New(slog.NewJSONHandler(closeLog, nil)), workflowtest.Core)
	trees := outboxTreeStore(t, pool, keptRoot)
	run := &keptRun{
		t: t, ctx: pg.Worker(ctx, pg.ClassSupervise), seed: seed, rng: rand.New(rand.NewPCG(uint64(seed), uint64(seed))), steps: steps,
		pool: pool, records: records,
		observer: observer,
		engine:   engine,
		admission: admit.New(records, engine, 5, "LEGION", slog.New(keptAdmissionLogger{
			Handler: quietLogger().Handler(), observer: observer,
		})),
		trees:      trees,
		claims:     keptClaimStore{Store: trees},
		rt:         &keptRuntime{Runtime: fake.NewRuntime()},
		publisher:  &keptPublisher{t: t, genAt: map[string]uint64{}, fates: map[int64]*keptFate{}},
		stateDir:   t.TempDir(),
		at:         time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC),
		told:       map[string][]keptTelling{},
		owedTree:   map[string]string{},
		departed:   map[string][]keptDeparture{},
		treeBefore: map[string]string{},
		owedBefore: map[string]bool{},
		nobodyRead: map[string]bool{},
		untold:     map[string][]keptUntoldRead{},
		takenBack:  map[string][]int{},
		closeLog:   closeLog,
		closed:     map[uint64]bool{},
		rowGen:     map[int64]uint64{},
		decoded:    map[int64]record.OutboxPayload{},
		refIssue:   map[string]string{},
		sent:       map[string]bool{},
		keys:       map[string]bool{},
		applied:    map[string]bool{},
		resent:     map[string]int64{},
	}
	records.run = run
	run.publisher.atPublish = run.rootGeneration
	parent, childKey := keptRoot, keptChild
	run.root = &keptTree{key: keptRoot, token: mustClaimToken(t, keptRoot, claim.RoleArchitect), conn: newKeptConn(),
		topic: architectTopic(t, keptRoot),
		issue: record.Issue{Key: keptRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: keptRoot, Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress",
			Rank: "A", LastDispatchSeq: 1},
	}
	run.child = &keptTree{key: keptChild, token: mustClaimToken(t, keptChild, claim.RoleArchitect), conn: newKeptConn(),
		topic: architectTopic(t, keptChild),
		issue: record.Issue{Key: keptChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: keptRoot, Parent: &parent, Title: "Child", Phase: phase.Planning, Generation: 1,
			Status: "in_progress", Rank: "B", LastDispatchSeq: 1},
	}
	run.grandchild = &keptTree{key: keptGrandchild, token: mustClaimToken(t, keptGrandchild, claim.RoleArchitect), conn: newKeptConn(),
		topic: architectTopic(t, keptGrandchild),
		issue: record.Issue{Key: keptGrandchild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: keptRoot, Parent: &childKey, Title: "Grandchild", Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", Rank: "C", LastDispatchSeq: 1},
	}
	run.queued = &keptTree{key: keptQueued, token: mustClaimToken(t, keptQueued, claim.RoleArchitect), conn: newKeptConn(),
		topic: architectTopic(t, keptQueued),
		issue: record.Issue{Key: keptQueued, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: keptQueued, Title: "Queued", Phase: phase.Admitted, Generation: 1,
			Status: "todo", DispatchStatus: "todo", Rank: "D", HandedOver: true, LastDispatchSeq: 1},
	}
	run.roots = []*keptTree{run.root, run.queued}
	observer.seedStarted = time.Now()
	run.putIssue(run.root.issue)
	run.putIssue(run.child.issue)
	run.putIssue(run.grandchild.issue)
	run.putIssue(run.queued.issue)
	if err := run.takeSlot(keptRoot); err != nil {
		run.fatalf("give %s the slot its run holds: %v", keptRoot, err)
	}
	run.mirror(keptBlocker, "in_progress", 1)
	run.mirror(keptQueued, "todo", 1, keptBlocker)
	observer.seeded = time.Now()
	run.restart()
	run.enqueueStart()
	observer.started = time.Now()
	return run
}

type keptLog struct {
	testlog.Buffer
}

func (l *keptLog) since(mark int) string {
	return l.String()[mark:]
}

func (l *keptLog) mark() int {
	return l.Len()
}

func (r *keptRun) mirror(key, status string, seq int64, waits ...string) {
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutDispatchIssue(r.ctx, tx, record.DispatchReading{Key: key, Project: "LEGION", Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(""), Blockers: record.Carry(waits)})
	}); err != nil {
		r.fatalf("mirror what Dispatch says of %s: %v", key, err)
	}
}

func (r *keptRun) restart() {
	r.t.Helper()
	first := r.sup == nil
	if !first {
		r.sup.stop()
		r.publisher.restarts++
	}
	answers := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine}
	sup := newSupervisor(r.ctx, r.claims.Store, "legion", "LEGION", r.stateDir, quietLogger())
	sup.deps = supervise.Deps{
		Runtime: r.rt, Conns: fake.NewConns(), Store: r.claims, Specs: outboxSpecs{}, Clock: &hourClock{}, Log: quietLogger(),
		RootHears:      answers.rootHears,
		RootTask:       answers.rootTask,
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24,
		RefreshGate:    supervise.NewRefreshGate(0),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	r.t.Cleanup(sup.stop)
	var unfinished []claim.Token
	if !first {
		var err error
		if unfinished, err = sup.restore(r.ctx, r.storedClaims()); err != nil {
			r.fatalf("restore the stored claims: %v", err)
		}
	}
	r.sup = sup
	r.runner = &outbox{
		log: r.outboxLog(), pool: r.pool, dispatchProject: "LEGION", records: r.records, notices: r.publisher,
		supervisor: sup, trees: r.trees, tokens: outboxTokens{}, handlers: []intake.Handler{r.engine}, engine: r.engine,
		project: "legion", stateDir: r.stateDir, now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: r.t.TempDir(), Bookmark: "legion/" + keptRoot}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	if len(unfinished) > 0 {
		boot := &supervision{log: quietLogger(), supervisor: sup, refreshGate: supervise.NewRefreshGate(0)}
		refused := boot.launchUnfinished(r.ctx, waitingLaunches(unfinished))
		r.waitMachines()
		r.tracef("restart relaunched the unfinished launches %v, the store refusing the release of %d", unfinished, len(refused))
	}
}

func (r *keptRun) storedClaims() []supervise.Claim {
	stored, err := snapshotClaims(r.ctx, r.claims.Store, "legion")
	if err != nil {
		r.fatalf("read the stored claims: %v", err)
	}
	return stored
}

func (r *keptRun) drive() {
	for r.step++; r.step <= r.steps; r.step++ {
		r.takeStep(func() {
			selected := r.observer.timeAction("selection")
			r.seekPlan = r.faultSeekPlan()
			enabled := r.enabled()
			action := enabled[r.rng.IntN(len(enabled))]
			selected()
			acted := r.observer.timeDetail("selected/" + keptActionName(action))
			action()
			acted()
			r.seekPlan = keptSeekPlan{}
		})
	}
}

func (r *keptRun) takeStep(op func()) {
	prepared := r.observer.timeAction("before")
	r.lapseCrashes(false)
	r.snapshotRows()
	r.noteBefore()
	prepared()
	called := r.observer.timeAction("callback")
	began := time.Now()
	acted := r.observer.timeDetail("round/" + keptActionName(op))
	op()
	acted()
	r.observer.action += time.Since(began)
	called()
	defer r.observer.timeAction("after")()
	r.noteMoves()
	r.observe()
	r.deliverRowsTheRunDoesNotDrive()
	r.heldNoStaleLease()
}

func (r *keptRun) enabled() []func() {
	if sought := r.faultSeekSteps(); sought != nil {
		return sought
	}
	ops := []func(){r.toggleForget}
	if !r.spentHolding() {
		ops = append(ops, r.togglePublisher)
	}
	ops = append(ops, r.toggleLaunch, r.restartDaemon)
	ops = append(ops, r.unreadSteps()...)
	if !r.architectHears(r.root) {
		ops = append(ops, r.decide)
	}
	if !r.child.handed && r.root.issue.Lingers() {
		ops = append(ops, r.decideChild)
	}
	if !r.grandchild.handed && r.root.issue.Lingers() {
		ops = append(ops, r.decideGrandchild)
	}
	if !r.queued.handed && r.waitsForItsSlot(r.queued) {
		ops = append(ops, r.decideQueued)
	}
	if r.root.issue.Status == "in_progress" && !r.root.issue.Lingers() && !r.spentHoldOn(r.root) {
		ops = append(ops, r.park)
	}
	if record.OutOfWorkflow(r.root.issue.Status) && !r.root.issue.Lingers() {
		ops = append(ops, r.todoWait)
	}
	if r.parkedOrWaiting() {
		ops = append(ops, r.readmit)
	}
	reserved := r.reservesMembers()
	if !reserved && r.handOverEnabled(r.child) {
		ops = append(ops, r.handOverChild)
		if r.handsOverEveryMember() {
			ops = append(ops, r.handOverChildWithoutItsRun)
		}
	}
	if !reserved && r.handOverEnabled(r.grandchild) {
		ops = append(ops, r.handOverGrandchild)
	}
	if !reserved && r.orphanEnabled() {
		ops = append(ops, r.orphanChild)
	}
	if !r.queued.handed {
		if target := r.adoptionTarget(); target != nil && !r.spentHoldOn(target) {
			ops = append(ops, r.adoptQueued)
		}
	}
	if !reserved && r.closeEnabled() {
		ops = append(ops, r.closeTree)
	}
	due := r.claimable()
	if len(due) > 0 {
		ops = append(ops, r.runRow)
	}
	if len(due) > 1 {
		ops = append(ops, r.runTogether)
	}
	if len(r.keptCatchUps(due)) > 0 && len(r.raceOps(0, due)) > 0 {
		ops = append(ops, r.raceRow)
	}
	overs := r.handOvers()
	for _, tree := range r.roots {
		if r.readyEnabled(tree) {
			ops = append(ops, func() { r.ready(tree) })
		}
		if _, _, told := r.readyFactEnabled(tree); told {
			ops = append(ops, func() { r.readyFact(tree) })
		}
		if r.holdsTheWindowOpen(tree) {
			continue
		}
		if r.turnEnabled(tree) {
			ops = append(ops, func() { r.turn(tree) })
		}
		if r.heldTask(tree) {
			ops = append(ops, func() { r.foreignTurn(tree) }, func() { r.restartStreaming(tree) })
		}
		if r.busyRefusalEnabled(tree) {
			ops = append(ops, func() { r.busyRefusalAfterAConfirmation(tree) })
		}
		if r.lateRefusalEnabled(tree) {
			ops = append(ops, func() { r.lateRefusalAfterAConfirmation(tree) })
		}
		if r.deathEnabled(tree) && !r.spentHoldOn(tree) {
			ops = append(ops, func() { r.deathInTheTasksTurn(tree) })
		}
	}
	if len(overs) > 0 && r.awaitingConfirmation(r.root) {
		handOver := func() { r.handOverInsideAHeldTask(overs[r.rng.IntN(len(overs))]) }
		if r.reservesMembers() && r.namesKeptDecisions(r.root) {
			return []func(){handOver}
		}
		ops = append(ops, handOver)
	}
	return ops
}

func (r *keptRun) reservesMembers() bool {
	return r.seekHeldHandOver && r.counts.handedBeforeConfirm == 0
}

func (r *keptRun) holdsTheWindowOpen(tree *keptTree) bool {
	return tree == r.root && r.reservesMembers() && r.awaitingConfirmation(tree) && r.namesKeptDecisions(tree)
}

func (r *keptRun) soughtStart(rows []record.OutboxRow) int {
	if !r.reservesMembers() {
		return -1
	}
	return slices.IndexFunc(rows, func(row record.OutboxRow) bool {
		if row.Issue != keptRoot || row.Kind != record.OutboxKindSupervise {
			return false
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return false
		}
		request, ok := payload.(record.SuperviseRequest)
		return ok && request.Op == "start" && keptCount(request.Kept) > 0
	})
}

func (r *keptRun) trackedIssues() []string {
	return []string{keptRoot, keptChild, keptGrandchild, keptQueued}
}

func (r *keptRun) noteBefore() {
	const before = `select
		(select coalesce(jsonb_object_agg(key, tree), '{}') from issues where key = any($1)),
		array(` + keptOwedRefsSQL + `),
		coalesce(pg_sequence_last_value('outbox_id_seq'), 0)`
	var trees map[string]string
	var refs []string
	if err := r.pool.QueryRow(r.ctx, before, r.trackedIssues()).Scan(&trees, &refs, &r.rowsBefore); err != nil {
		r.fatalf("read the trees, owed decisions and issued rows before the step: %v", err)
	}
	r.treeBefore = trees
	r.owedBefore = make(map[string]bool, len(refs))
	for _, ref := range refs {
		r.owedBefore[ref] = true
	}
}

func (r *keptRun) noteMoves() {
	after := r.treesOfTrackedIssues()
	for _, issue := range r.trackedIssues() {
		was, now := r.treeBefore[issue], after[issue]
		if was == "" || now == "" || was == now {
			continue
		}
		r.departed[issue] = append(r.departed[issue], keptDeparture{from: was, rows: r.rowsBefore})
		var moved []string
		for _, tracked := range r.tracked {
			if tracked.issue == issue && (r.owedBefore[tracked.ref] || r.nobodyRead[tracked.ref]) {
				r.owedTree[tracked.ref] = now
				moved = append(moved, tracked.ref)
			}
		}
		r.tracef("move issue=%s from=%s to=%s rows-issued-before=%d owes-its-new-tree=%s", issue, was, now,
			r.rowsBefore, keptElsewhere(moved))
	}
}

func (r *keptRun) treesOfTrackedIssues() map[string]string {
	rows, err := r.pool.Query(r.ctx, "select key, tree from issues where key = any($1)", r.trackedIssues())
	if err != nil {
		r.fatalf("read the trees the issues stand in: %v", err)
	}
	defer rows.Close()
	trees := map[string]string{}
	for rows.Next() {
		var key, tree string
		if err := rows.Scan(&key, &tree); err != nil {
			r.fatalf("scan the tree an issue stands in: %v", err)
		}
		trees[key] = tree
	}
	if err := rows.Err(); err != nil {
		r.fatalf("read the trees the issues stand in: %v", err)
	}
	return trees
}

const keptOwedRefsSQL = `select ref from parked_decisions
	union
	select named.ref from pending_task_deliveries pending,
		lateral jsonb_to_recordset(coalesce(pending.kept_decisions->'decisions', '[]'::jsonb)) as named(ref text)
	where pending.confirmed_at is null`

func (r *keptRun) owedRefs() map[string]bool {
	rows, err := r.pool.Query(r.ctx, keptOwedRefsSQL)
	if err != nil {
		r.fatalf("read the decisions still owed: %v", err)
	}
	defer rows.Close()
	owed := map[string]bool{}
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			r.fatalf("scan a decision still owed: %v", err)
		}
		owed[ref] = true
	}
	if err := rows.Err(); err != nil {
		r.fatalf("read the decisions still owed: %v", err)
	}
	return owed
}

func (r *keptRun) architectHears(tree *keptTree) bool {
	machine, found := r.sup.Machine(tree.token)
	return found && supervise.SaidReady(machine.Claim().State)
}

func (r *keptRun) parkedOrWaiting() bool {
	return r.root.issue.Status != "in_progress" || r.root.issue.Lingers()
}

func (r *keptRun) rootKeys() []string {
	keys := make([]string, 0, len(r.roots))
	for _, tree := range r.roots {
		keys = append(keys, tree.key)
	}
	return keys
}

func (r *keptRun) decide() { r.decideOn(keptRoot) }

func (r *keptRun) decideChild() { r.decideOn(keptChild) }

func (r *keptRun) decideGrandchild() { r.decideOn(keptGrandchild) }

func (r *keptRun) decideQueued() { r.decideOn(keptQueued) }

func (r *keptRun) decideOn(issue string) {
	r.decided++
	ref := fmt.Sprintf("dispatch://%s/ask/ask-%04d", issue, r.decided)
	actor := []string{"user:alice", "user:bob"}[r.rng.IntN(2)]
	kind := []record.DecisionKind{record.DecisionAskAnswered, record.DecisionAskResolved}[r.rng.IntN(2)]
	r.at = r.at.Add(time.Minute)
	outcome, tree := record.RelayNone, ""
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Issue(r.ctx, tx, issue)
		if err != nil || stored == nil {
			return err
		}
		root := stored
		if stored.Tree != issue {
			if root, err = r.records.Issue(r.ctx, tx, stored.Tree); err != nil || root == nil {
				return err
			}
		}
		tree = root.Key
		outcome, err = record.RelayParkedDecision(r.ctx, tx, r.records, issue, *root, true,
			record.ParkedDecision{Ref: ref, Decision: kind, Actor: actor, At: r.at},
			record.Notice{}, nil)
		return err
	}); err != nil {
		r.fatalf("keep the decision %s: %v", ref, err)
	}
	if outcome == record.RelayKept || outcome == record.RelaySent {
		r.tracked = append(r.tracked, keptRef{ref: ref, issue: issue})
		r.refIssue[ref] = issue
		r.owedTree[ref] = tree
	}
	r.tracef("decide ref=%s issue=%s tree=%s by=%s kind=%s outcome=%s kept=%t", ref, issue, tree, actor, kind,
		keptOutcome(outcome), outcome == record.RelayKept || outcome == record.RelaySent)
}

func keptOutcome(outcome record.RelayOutcome) string {
	switch outcome {
	case record.RelayKept:
		return "kept"
	case record.RelaySent:
		return "sent"
	case record.RelayNoPerson:
		return "no-person"
	case record.RelayNoPersonWaiting:
		return "no-person-waiting"
	case record.RelayNotParked:
		return "not-parked"
	default:
		return "none"
	}
}

const (
	keptParkClosed = iota
	keptParkOutright
	keptParkOverAMergeReadyChild
	keptParkModes
)

func (r *keptRun) park() { r.parkAs(r.rng.IntN(keptParkModes)) }

func (r *keptRun) parkAs(mode int) {
	if mode == keptParkOverAMergeReadyChild && r.child.handed {
		mode = keptParkOutright
	}
	lingers := mode != keptParkOutright
	status := "backlog"
	if mode == keptParkClosed {
		status = "done"
	}
	if mode == keptParkOverAMergeReadyChild {
		r.awaitTheChildsMerge()
	}
	r.root.issue.Phase, r.root.issue.Status, r.root.issue.LingerUntil = phase.Done, status, nil
	if lingers {
		until := time.Now()
		r.root.issue.LingerUntil = &until
	}
	r.putRoot()
	r.releaseSlot(keptRoot)
	if !lingers {
		r.closeTreeLifecycle(keptRoot)
	}
	r.enqueue(keptRoot, record.SuperviseRequest{Op: "end_session", Tree: r.root.issue.Tree, Role: claim.RoleArchitect,
		Generation: r.root.issue.Generation, Reason: "the tree left the workflow"})
	r.tracef("park status=%s lingers=%t merge-ready-child=%t generation=%d suspend-row=%d", r.root.issue.Status, lingers,
		mode == keptParkOverAMergeReadyChild, r.root.issue.Generation, r.lastRow())
}

func (r *keptRun) awaitTheChildsMerge() {
	r.child.issue.Phase = phase.Merging
	r.putIssue(r.child.issue)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(r.ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: keptChild,
			Repo: "acme/widgets", Number: keptChildPullRequest, Branch: "legion/" + keptChild, HeadSHA: "head", Failing: []string{}})
	}); err != nil {
		r.fatalf("record the open pull request %s awaits the merge of: %v", keptChild, err)
	}
	r.counts.mergeReadyParks++
}

func (r *keptRun) todoWait() {
	r.root.issue.Status, r.root.issue.HandedOver, r.root.issue.LingerUntil = "todo", true, nil
	r.putRoot()
	r.tracef("todo-wait generation=%d waits=%t", r.root.issue.Generation, r.waitsForSlot())
}

func (r *keptRun) readmit() {
	if err := r.readmitRoot(); err != nil {
		r.fatalf("re-admit the root: %v", err)
	}
}

func (r *keptRun) readmitRoot() error {
	r.root.issue.Generation++
	r.root.issue.TreeGeneration = r.root.issue.Generation
	r.root.issue.Status, r.root.issue.Phase, r.root.issue.LingerUntil = "in_progress", phase.Admitted, nil
	if err := putReadmittedRoot(r.ctx, r.pool, r.records, r.root.issue); err != nil {
		return err
	}
	if err := r.takeSlot(keptRoot); err != nil {
		return err
	}
	return r.enqueueStartRow()
}

func (r *keptRun) takeSlot(key string) error {
	return store.Transact(pg.InClass(r.ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		slots, err := r.records.Slots(r.ctx, tx)
		if err != nil {
			return err
		}
		held := make(map[int]bool, len(slots))
		for _, slot := range slots {
			held[slot.Index] = true
		}
		index := 0
		for held[index] {
			index++
		}
		if err := r.records.PutSlot(r.ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "LEGION", key)
	})
}

func (r *keptRun) closeTreeLifecycle(key string) {
	if err := store.TransactScoped(r.ctx, r.pool, "close a tree", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		lifecycle, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", key, treelifecycle.AuthorityWorkflow)
		if err != nil {
			return err
		}
		return treelifecycle.ConfirmCleanup(ctx, tx, "legion", key, lifecycle.Epoch)
	}); err != nil {
		r.fatalf("close the tree lifecycle of %s: %v", key, err)
	}
}

func (r *keptRun) releaseSlot(key string) {
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.ReleaseSlot(r.ctx, tx, key)
	}); err != nil {
		r.fatalf("release the slot of %s: %v", key, err)
	}
}

func (r *keptRun) enqueueStart() {
	r.t.Helper()
	if err := r.enqueueStartRow(); err != nil {
		r.fatalf("enqueue the architect start of generation %d: %v", r.root.issue.Generation, err)
	}
}

func (r *keptRun) enqueueStartRow() error {
	var kept *record.KeptDecisions
	now := time.Now()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		task, named, err := r.engine.ParkedDecisionTask(r.ctx, tx, r.root.issue)
		if err != nil {
			return err
		}
		kept = named
		return r.engine.EnqueueNaming(r.ctx, tx, r.root.issue.Key, r.root.issue.Key, record.SuperviseRequest{Op: "start",
			Tree: r.root.issue.Tree, Role: claim.RoleArchitect, Generation: r.root.issue.Generation, Task: task, Kept: named}, named, now)
	}); err != nil {
		return err
	}
	r.tracef("re-admit generation=%d start-row=%d names=%d", r.root.issue.Generation, r.lastRow(), keptCount(kept))
	return nil
}

func keptCount(kept *record.KeptDecisions) int {
	if kept == nil {
		return 0
	}
	return len(kept.Decisions)
}

func (r *keptRun) handOverEnabled(member *keptTree) bool {
	if member.handed || !r.root.issue.Lingers() || r.closed[r.root.issue.Generation] || record.OutOfWorkflow(member.issue.Status) {
		return false
	}
	return r.handsOverEveryMember() || (member.issue.Phase == phase.Merging && r.pullRequestOpen(member.key))
}

func (r *keptRun) handsOverEveryMember() bool {
	return r.root.issue.Lingers() && r.root.issue.Status == "done"
}

func (r *keptRun) pullRequestOpen(key string) bool {
	pr, err := store.ReadOnly(r.ctx, r.pool, "read the issue's pull request", func(ctx context.Context, tx pgx.Tx) (*record.PullRequest, error) {
		return r.records.PullRequestOnBranch(r.ctx, tx, key, claim.IssueBranch(key))
	})
	if err != nil {
		r.fatalf("read the pull request of %s: %v", key, err)
	}
	return pr != nil && pr.State == record.PullRequestOpen
}

func (r *keptRun) handOverChild() { r.handOverMember(r.child, keptRoot, true) }

func (r *keptRun) handOverChildWithoutItsRun() {
	r.blockTheChildsRun()
	r.handOverMember(r.child, keptRoot, false)
}

func (r *keptRun) blockTheChildsRun() {
	r.child.issue.Phase = phase.Admitted
	r.putIssue(r.child.issue)
	r.mirror(keptChild, "in_progress", r.child.issue.LastDispatchSeq, keptBlocker)
}

func (r *keptRun) handOverGrandchild() { r.handOverMember(r.grandchild, keptChild, true) }

func (r *keptRun) handOverMember(member *keptTree, parent string, withRun bool) {
	if err := r.handOverMemberErr(member, parent, withRun); err != nil {
		r.fatalf("hand %s over: %v", member.key, err)
	}
}

func (r *keptRun) handOverMemberErr(member *keptTree, parent string, withRun bool) error {
	if err := r.closeTheTree(member); err != nil {
		return err
	}
	if !withRun {
		r.counts.handoversWithoutRun++
	}
	r.tracef("hand-over member=%s parent=%s with-run=%t tree=%s generation=%d status=%s phase=%s last-row=%d", member.key, parent,
		withRun, member.issue.Tree, member.issue.Generation, member.issue.Status, member.issue.Phase, r.lastRow())
	return nil
}

func (r *keptRun) applyHandOverEvent(member *keptTree, parent string) {
	if err := r.applyHandOverEventErr(member, parent); err != nil {
		r.fatalf("%v", err)
	}
}

func (r *keptRun) applyHandOverEventErr(member *keptTree, parent string) error {
	seq := member.issue.LastDispatchSeq + 1
	blocked := r.mirroredBlockers(member.key)
	if _, err := r.applyFact("dispatch", fmt.Sprintf("hand-over:%s:%d", member.key, seq),
		intake.DispatchIssue{Key: member.key, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: "todo", StatusChanged: true,
			Title: member.issue.Title, Parent: parent, Rank: member.issue.Rank, Blockers: blocked, HandedOver: true,
			DaemonActor: true},
		r.engine, r.admission); err != nil {
		return fmt.Errorf("apply the hand-over of %s: %w", member.key, err)
	}
	if err := r.readRank(); err != nil {
		return err
	}
	carried := r.issueRecord(member.key)
	if carried == nil || carried.Tree != member.key {
		return fmt.Errorf("the handed-over member %s = %+v, want a tree of its own", member.key, carried)
	}
	member.issue, member.handed = *carried, true
	r.roots = append(r.roots, member)
	return nil
}

type keptHandOver struct {
	what string
	run  func() error
}

func (r *keptRun) handOvers() []keptHandOver {
	var ops []keptHandOver
	if r.handOverEnabled(r.child) {
		ops = append(ops, keptHandOver{what: fmt.Sprintf("the hand-over of %s with its run", keptChild),
			run: func() error { return r.handOverMemberErr(r.child, keptRoot, true) }})
	}
	if r.handOverEnabled(r.grandchild) {
		ops = append(ops, keptHandOver{what: fmt.Sprintf("the hand-over of %s beside its parent", keptGrandchild),
			run: func() error { return r.handOverMemberErr(r.grandchild, keptChild, true) }})
	}
	if r.orphanEnabled() {
		ops = append(ops, keptHandOver{what: fmt.Sprintf("the person's todo that orphans %s", keptChild),
			run: r.orphanChildErr})
	}
	return ops
}

func (r *keptRun) orphanEnabled() bool {
	return !r.child.handed && (r.root.issue.Lingers() || record.OutOfWorkflow(r.root.issue.Status))
}

func (r *keptRun) orphanChild() {
	if err := r.orphanChildErr(); err != nil {
		r.fatalf("%v", err)
	}
}

func (r *keptRun) orphanChildErr() error {
	r.child.issue.Phase, r.child.issue.Status = phase.Done, "backlog"
	if err := r.putIssueErr(r.child.issue); err != nil {
		return fmt.Errorf("record the parked child %s: %w", keptChild, err)
	}
	seq := r.child.issue.LastDispatchSeq + 1
	if _, err := r.applyFact("dispatch", fmt.Sprintf("orphan:%s:%d", keptChild, seq),
		intake.DispatchIssue{Key: keptChild, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: "todo", StatusChanged: true,
			Title: r.child.issue.Title, Parent: keptRoot, Rank: r.child.issue.Rank, HandedOver: true},
		r.engine, r.admission); err != nil {
		return fmt.Errorf("apply the person's todo that orphans %s: %w", keptChild, err)
	}
	if err := r.readRank(); err != nil {
		return err
	}
	orphan := r.issueRecord(keptChild)
	if orphan == nil || orphan.Tree != keptChild {
		return fmt.Errorf("the orphaned child = %+v, want a tree of its own", orphan)
	}
	r.child.issue, r.child.handed = *orphan, true
	r.roots = append(r.roots, r.child)
	r.counts.orphans++
	r.tracef("orphan child=%s tree=%s generation=%d phase=%s last-row=%d", keptChild, orphan.Tree, orphan.Generation,
		orphan.Phase, r.lastRow())
	return nil
}

func (r *keptRun) adoptionTarget() *keptTree {
	for _, tree := range r.roots {
		if tree.key == keptQueued {
			continue
		}
		live, err := store.ReadOnly(r.ctx, r.pool, "read whether the tree is live", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			stored, err := r.records.Issue(r.ctx, tx, tree.key)
			if err != nil || stored == nil {
				return false, err
			}
			return record.TreeLive(r.ctx, r.records, tx, *stored, nil)
		})
		if err != nil {
			r.fatalf("read whether the tree of %s is live: %v", tree.key, err)
		}
		if live {
			return tree
		}
	}
	return nil
}

func (r *keptRun) adoptQueued() {
	target := r.adoptionTarget()
	if target == nil {
		r.fatalf("no live tree for %s to join", keptQueued)
	}
	seq := r.queued.issue.LastDispatchSeq + 1
	if _, err := r.applyFact("dispatch", fmt.Sprintf("adopt:%s:%d", keptQueued, seq),
		intake.DispatchIssue{Key: keptQueued, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: "todo",
			Title: r.queued.issue.Title, Parent: target.key, Rank: r.queued.issue.Rank, Blockers: []string{keptBlocker},
			HandedOver: true},
		r.engine, r.admission); err != nil {
		r.fatalf("apply the person's re-parenting of %s under %s: %v", keptQueued, target.key, err)
	}
	if err := r.readRank(); err != nil {
		r.fatalf("rank the re-parented line: %v", err)
	}
	joined := r.issueRecord(keptQueued)
	if joined == nil {
		r.fatalf("%s has no record after its re-parenting", keptQueued)
	}
	r.queued.issue = *joined
	if joined.Tree != keptQueued {
		r.queued.handed = true
		r.counts.adoptions++
	}
	r.tracef("adopt queued=%s under=%s tree=%s generation=%d phase=%s last-row=%d", keptQueued, target.key,
		joined.Tree, joined.Generation, joined.Phase, r.lastRow())
}

func (r *keptRun) closeEnabled() bool {
	return r.root.issue.Lingers() && !r.closed[r.root.issue.Generation]
}

func (r *keptRun) closeTree() {
	if err := r.closeTheTree(nil); err != nil {
		r.fatalf("%v", err)
	}
}

func (r *keptRun) closeTheTree(first *keptTree) error {
	generation := r.root.issue.Generation
	narrow := !r.handsOverEveryMember()
	var mustHandOver []*keptTree
	for _, member := range []*keptTree{r.child, r.grandchild} {
		if r.handOverEnabled(member) {
			mustHandOver = append(mustHandOver, member)
		}
	}
	if first != nil && !slices.Contains(mustHandOver, first) {
		return fmt.Errorf("the hand-over of %s at generation %d is none the close of %s would make", first.key, generation, keptRoot)
	}
	r.closed[generation] = true
	owed := r.owedOfTheClosingTree()
	mark := r.closeLog.mark()
	if _, err := r.applyFact("linger", fmt.Sprintf("linger-close:%s:%d", keptRoot, generation),
		intake.LingerExpired{Issue: keptRoot, Generation: generation}, r.engine, r.admission); err != nil {
		return fmt.Errorf("expire the linger of %s at generation %d: %w", keptRoot, generation, err)
	}
	if err := r.readRank(); err != nil {
		return fmt.Errorf("rank the line after the linger ended: %w", err)
	}
	logged := r.closeLog.since(mark)
	r.counts.closes++
	r.tracef("close tree=%s generation=%d owed=%s", keptRoot, generation, keptElsewhere(owed))
	for _, ref := range owed {
		if !strings.Contains(logged, ref) {
			return fmt.Errorf("the close of %s said nothing of %s, which a person decided on an issue of that tree and nobody "+
				"in it has been told: a tree closes for good, so its close names every decision it still owes, as the one it "+
				"hands to a child's own tree or as one it leaves standing\n\nthe close logged:\n%s",
				keptRoot, ref, logged)
		}
	}
	order := []*keptTree{r.child, r.grandchild, r.queued}
	if first != nil {
		order = append([]*keptTree{first}, slices.DeleteFunc(order, func(member *keptTree) bool { return member == first })...)
	}
	for _, member := range order {
		if member.handed || !r.handedOverByTheClose(member.key) {
			continue
		}
		parent := keptRoot
		if member.key == keptGrandchild {
			parent = keptChild
		}
		if err := r.applyHandOverEventErr(member, parent); err != nil {
			return err
		}
		r.counts.handovers++
		r.tracef("the close handed %s to Legion: tree=%s generation=%d phase=%s", member.key, member.issue.Tree,
			member.issue.Generation, member.issue.Phase)
	}
	for _, member := range mustHandOver {
		if r.handedOverByTheClose(member.key) {
			continue
		}
		return fmt.Errorf("the close of %s at generation %d handed %s to nobody, though it stands at %s in status %s in the "+
			"closing tree: this close took its claims and its workspace, and a root parked at %s arms no merge again, "+
			"so a member the rule names is left with nothing that would ever run it and the decisions kept on it with it",
			keptRoot, generation, member.key, member.issue.Phase, member.issue.Status, r.root.issue.Status)
	}
	if narrow && len(mustHandOver) > 0 {
		r.counts.mergeReadyHandOvers += len(mustHandOver)
	}
	return nil
}

func (r *keptRun) owedOfTheClosingTree() []string {
	owed := r.owedRefs()
	trees := r.treesOfTrackedIssues()
	var refs []string
	for _, tracked := range r.tracked {
		if owed[tracked.ref] && trees[tracked.issue] == keptRoot {
			refs = append(refs, tracked.ref)
		}
	}
	return refs
}

func (r *keptRun) handedOverByTheClose(key string) bool {
	var queued bool
	if err := r.pool.QueryRow(r.ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2
		and payload->>'kind' = $3)`, key, string(record.OutboxKindDispatchStatus), string(record.HandOverStatusRow)).Scan(&queued); err != nil {
		r.fatalf("read whether the close handed %s to Legion: %v", key, err)
	}
	return queued
}

func (r *keptRun) mirroredBlockers(key string) []string {
	var blocked []string
	if err := r.pool.QueryRow(r.ctx, "select blockers from dispatch_issues where key = $1", key).Scan(&blocked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		r.fatalf("read what the mirror says %s waits on: %v", key, err)
	}
	return blocked
}

func (r *keptRun) runRow() {
	due := r.claimable()
	pick := r.soughtStart(due)
	if pick < 0 {
		pick = r.soughtRow(due)
	}
	if pick < 0 {
		pick = r.rng.IntN(len(due))
	}
	row := due[pick]
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		r.fatalf("decode outbox row %d: %v", row.ID, err)
	}
	claimed, runErr := r.runOne(keptSiteRunRow, &row, payload)
	crashed := claimed && runErr == nil && (r.rng.IntN(6) == 0 || r.crashesForTheDrop(row))
	if claimed && runErr == nil && !crashed {
		if err := r.finishRow(row); err != nil {
			r.fatalf("finish outbox row %d: %v", row.ID, err)
		}
	}
	r.tracef("run-row id=%d issue=%s kind=%s what=%s outcome=%s", row.ID, row.Issue, row.Kind, keptRowWhat(payload),
		keptRunOutcome(claimed, runErr, crashed))
	if crashed {
		r.noteCrash(row)
	}
}

func (r *keptRun) runTogether() {
	due := r.claimable()
	r.rng.Shuffle(len(due), func(i, j int) { due[i], due[j] = due[j], due[i] })
	count := 2
	if most := min(len(due), keptTogether); most > 2 {
		count = 2 + r.rng.IntN(most-1)
	}
	if sought := r.soughtStart(due); sought > 0 {
		due[0], due[sought] = due[sought], due[0]
	}
	before := r.claimStates()
	answered := r.publisher.answers()
	var rows, refused []record.OutboxRow
	for _, row := range due {
		if len(rows) == count {
			break
		}
		if r.claimRow(keptSiteTogether, &row) {
			rows = append(rows, row)
		} else {
			refused = append(refused, row)
		}
	}
	errs := make([]error, len(rows))
	var wg sync.WaitGroup
	for i := range rows {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = r.executeRow(r.worker(), rows[i])
		}(i)
	}
	joined := r.observer.timeAction("outbox-join")
	testwait.Returns(r.t, fmt.Sprintf("the %d rows run together to end, at seed %d, step %d", len(rows), r.seed, r.step), wg.Wait)
	joined()
	r.waitMachines()
	what := make([]string, 0, len(rows)+len(refused))
	note := func(row record.OutboxRow, outcome string) {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			r.fatalf("decode outbox row %d: %v", row.ID, err)
		}
		what = append(what, fmt.Sprintf("id=%d issue=%s what=%s outcome=%s", row.ID, row.Issue, keptRowWhat(payload), outcome))
	}
	for i, row := range rows {
		if errs[i] == nil {
			if err := r.finishRow(row); err != nil {
				r.fatalf("finish outbox row %d: %v", row.ID, err)
			}
		} else if err := r.retryRow(row, errs[i]); err != nil {
			r.fatalf("retry outbox row %d: %v", row.ID, err)
		}
		note(row, keptRunOutcome(true, errs[i], false))
	}
	for _, row := range refused {
		note(row, keptRunOutcome(false, nil, false))
	}
	r.noteTogether(before, answered)
	r.counts.together++
	r.tracef("run-together rows=%d [%s]", len(rows), strings.Join(what, " | "))
}

func (r *keptRun) raceRow() {
	due := r.claimable()
	catchUps := r.keptCatchUps(due)
	pick := r.soughtRace(catchUps)
	if pick < 0 {
		pick = r.rng.IntN(len(catchUps))
	}
	row := catchUps[pick]
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		r.fatalf("decode outbox row %d: %v", row.ID, err)
	}
	ops := r.raceOps(row.ID, due)
	if len(ops) == 0 {
		r.fatalf("no operation to interleave with the publish of outbox row %d", row.ID)
	}
	op := r.soughtRaceOp(row, ops)
	if op < 0 {
		op = r.rng.IntN(len(ops))
	}
	race := r.prepareRace(ops[op])
	mode, sought := r.soughtRaceMode(row)
	if !sought {
		mode = []keptPublishMode{keptDelivers, keptReceiptTimeout}[r.rng.IntN(2)]
	}
	race.mode = mode
	r.markDelivering(race, row.ID)
	answered := r.publisher.answers()
	spent := r.spentLines.mark()
	r.publisher.arm(race)
	claimed, runErr := r.runOne(keptSiteRaceCatchUp, &row, payload)
	r.publisher.disarm()
	if claimed && runErr == nil {
		if err := r.finishRow(row); err != nil {
			r.fatalf("finish outbox row %d: %v", row.ID, err)
		}
	}
	if race.ran {
		r.counts.raced++
	} else if race.unrun != nil {
		if err := race.unrun(); err != nil {
			r.fatalf("release what the race on the publish of outbox row %d took and never ran: %v", row.ID, err)
		}
	}
	if race.err != nil {
		r.fatalf("the operation interleaved with the publish of outbox row %d (%s) failed: %v", row.ID, race.what, race.err)
	}
	r.tracef("race-row id=%d what=%s answer=%s during=%s ran=%t [%s] outcome=%s", row.ID, keptRowWhat(payload),
		race.mode, race.what, race.ran, race.outcome, keptRunOutcome(claimed, runErr, false))
	if r.publisher.answers()[keptReceiptTimeout] > answered[keptReceiptTimeout] {
		if r.copiesOf(row.ID) == 0 {
			r.counts.supersededTimeouts++
			r.tracef("the re-hold of row %d queued no copy: the publish was superseded while it ran or its re-holds are spent, so what it claimed is handed over", row.ID)
		}
		if runErr == nil {
			r.markSpentRehold(row, payload, spent)
		}
	}
}

func (r *keptRun) copiesOf(row int64) int {
	var copies int
	if err := r.pool.QueryRow(r.ctx, "select count(*) from outbox where (payload->>'resend_of')::bigint = $1", row).Scan(&copies); err != nil {
		r.fatalf("count the copies of outbox row %d: %v", row, err)
	}
	return copies
}

type keptRaceOp struct {
	what   string
	kind   string
	tree   *keptTree
	row    record.OutboxRow
	key    string
	launch uint64
	over   keptHandOver
	fate   *keptFate
}

func (r *keptRun) raceOps(publishing int64, due []record.OutboxRow) []keptRaceOp {
	var ops []keptRaceOp
	for _, tree := range r.roots {
		key, launch, told := r.readyFactEnabled(tree)
		if !told {
			continue
		}
		ops = append(ops, keptRaceOp{kind: "ready", tree: tree, key: key, launch: launch,
			what: fmt.Sprintf("the ready fact of %s's architect at launch %d", tree.key, launch)})
	}
	for _, row := range due {
		if row.ID == publishing || row.Kind != record.OutboxKindSupervise {
			continue
		}
		payload, err := r.snapshotPayload(row)
		if err != nil {
			continue
		}
		if request, ok := payload.(record.SuperviseRequest); !ok || request.Op != "start" {
			continue
		}
		ops = append(ops, keptRaceOp{kind: "row", row: row,
			what: fmt.Sprintf("the run of row %d of %s (%s)", row.ID, row.Issue, keptRowWhat(payload))})
	}
	if r.parkedOrWaiting() {
		ops = append(ops, keptRaceOp{kind: "readmit", what: fmt.Sprintf("the re-admission of %s", keptRoot)})
	}
	if r.unreadEnds {
		for _, fate := range r.unheardEnds() {
			ops = append(ops, keptRaceOp{kind: "end", fate: fate, what: fmt.Sprintf("the stored notice that ended the catch-up of row %d", fate.row)})
		}
	}
	if !r.reservesMembers() {
		for _, over := range r.handOvers() {
			ops = append(ops, keptRaceOp{kind: "handover", over: over, what: over.what})
		}
	}
	return ops
}

func (r *keptRun) prepareRace(op keptRaceOp) *keptRace {
	race := &keptRace{what: op.what}
	switch op.kind {
	case "ready":
		race.run = func() error {
			if err := r.applyReadyFact(op.tree, op.key, op.launch); err != nil {
				return err
			}
			race.outcome = "the ready fact was applied"
			return nil
		}
	case "end":
		race.run = func() error {
			race.outcome = "the daemon heard the end"
			return r.hearEndErr(op.fate)
		}
	case "handover":
		over := op.over
		race.run = func() error {
			if err := over.run(); err != nil {
				return err
			}
			r.counts.handedInPublish++
			race.outcome = "the issue left the tree the publishing catch-up was composed for"
			return nil
		}
	case "row":
		row := op.row
		if !r.claimRow(keptSiteRaceOpRow, &row) {
			race.run = func() error {
				race.outcome = keptRunOutcome(false, nil, false)
				return nil
			}
			break
		}
		race.run = func() error {
			runErr := r.executeRow(r.ctx, row)
			if runErr == nil {
				if err := r.finishRow(row); err != nil {
					return err
				}
			} else if err := r.retryRow(row, runErr); err != nil {
				return err
			}
			race.outcome = keptRunOutcome(true, runErr, false)
			return nil
		}
		race.unrun = func() error {
			_, err := r.pool.Exec(r.ctx, "update outbox set lease_token = '', lease_until = null where id = $1 and lease_token = $2",
				row.ID, row.LeaseToken)
			return err
		}
	default:
		race.run = func() error {
			if err := r.readmitRoot(); err != nil {
				return err
			}
			race.outcome = fmt.Sprintf("the root stands at generation %d", r.root.issue.Generation)
			return nil
		}
	}
	return race
}

func (r *keptRun) runOne(site string, row *record.OutboxRow, payload record.OutboxPayload) (bool, error) {
	tree := r.treeRow(row.Issue)
	state, answered := r.claimState(tree), r.publisher.answers()
	if !r.claimRow(site, row) {
		return false, nil
	}
	runErr := r.executeRow(r.ctx, *row)
	r.waitMachines()
	if runErr != nil {
		if err := r.retryRow(*row, runErr); err != nil {
			r.fatalf("retry outbox row %d: %v", row.ID, err)
		}
	}
	r.noteRun(tree, state, answered, payload, runErr)
	return true, runErr
}

func (r *keptRun) executeRow(ctx context.Context, row record.OutboxRow) error {
	defer r.observer.timeAction("execute")()
	return r.runner.execute(ctx, row)
}

func (r *keptRun) applyFact(source, id string, fact intake.Fact, handlers ...intake.Handler) (intake.Result, error) {
	defer r.observer.timeAction("fact")()
	return intake.ApplyFact(r.ctx, r.pool, source, id, fact, handlers...)
}

func (r *keptRun) claimRow(site string, row *record.OutboxRow) bool {
	defer r.observer.timeAction("lease-claim")()
	r.audit.before(site, *row)
	var leased record.OutboxRow
	var claimed bool
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		leased, claimed, err = r.records.ClaimRow(r.ctx, tx, row.ID, time.Now().UTC(), time.Minute)
		return err
	}); err != nil {
		r.fatalf("claim outbox row %d: %v", row.ID, err)
	}
	if !claimed {
		return false
	}
	*row = leased
	r.audit.ran(site, *row)
	return true
}

func (r *keptRun) finishRow(row record.OutboxRow) error {
	defer r.observer.timeAction("lease-finish")()
	return store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishOutbox(r.ctx, tx, row.ID, row.LeaseToken)
	})
}

func (r *keptRun) retryRow(row record.OutboxRow, runErr error) error {
	defer r.observer.timeAction("lease-retry")()
	return store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.RetryOutbox(r.ctx, tx, row.ID, row.LeaseToken, time.Now().UTC(), runErr.Error(), nil)
	})
}

type keptCrashLease struct {
	token string
	until time.Time
	step  int
}

func (r *keptRun) noteCrash(row record.OutboxRow) {
	var until time.Time
	if err := r.pool.QueryRow(r.ctx, "select lease_until from outbox where id = $1 and lease_token = $2",
		row.ID, row.LeaseToken).Scan(&until); err != nil {
		r.fatalf("read the lease the crash left on outbox row %d: %v", row.ID, err)
	}
	if r.crashed == nil {
		r.crashed = map[int64]keptCrashLease{}
	}
	r.crashed[row.ID] = keptCrashLease{token: row.LeaseToken, until: until, step: r.step}
}

func (r *keptRun) lapseCrashes(all bool) {
	now := time.Now().UTC()
	for _, id := range slices.Sorted(maps.Keys(r.crashed)) {
		crash := r.crashed[id]
		if !crash.until.After(now) || (!all && r.step-crash.step < keptCrashLapseSteps) {
			continue
		}
		err := r.pool.QueryRow(r.ctx, "update outbox set lease_until = $3 where id = $1 and lease_token = $2 returning lease_until",
			id, crash.token, now.Add(-time.Hour)).Scan(&crash.until)
		if errors.Is(err, pgx.ErrNoRows) {
			delete(r.crashed, id)
			r.tracef("crash-lapse id=%d: the row the crash at step %d left leased is gone", id, crash.step)
			continue
		}
		if err != nil {
			r.fatalf("lapse the lease the crash at step %d left on outbox row %d: %v", crash.step, id, err)
		}
		r.crashed[id] = crash
		r.tracef("crash-lapse id=%d: the lease the crash at step %d left has lapsed", id, crash.step)
	}
}

func (r *keptRun) heldNoStaleLease() {
	type leased struct {
		id          int64
		what, token string
		until       *time.Time
	}
	rows, err := r.pool.Query(r.ctx, `select id, kind || ' ' || coalesce(payload->>'op', payload->>'kind', ''), lease_token, lease_until
		from outbox where issue = any($1) and lease_token <> '' order by id`, r.rootKeys())
	if err != nil {
		r.fatalf("read the leased rows of %s: %v", strings.Join(r.rootKeys(), ", "), err)
	}
	var found []leased
	for rows.Next() {
		var row leased
		if err := rows.Scan(&row.id, &row.what, &row.token, &row.until); err != nil {
			rows.Close()
			r.fatalf("scan a leased row: %v", err)
		}
		found = append(found, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		r.fatalf("read the leased rows of %s: %v", strings.Join(r.rootKeys(), ", "), err)
	}
	for _, row := range found {
		if crash, ok := r.crashed[row.id]; ok && crash.token == row.token && row.until != nil && crash.until.Equal(*row.until) {
			continue
		}
		r.fatalf("outbox row %d (%s) still holds lease %s when step %d has ended and no run holds it: a lane's "+
			"settle clears the lease of every row it ran, and only a crash leaves one standing; %s",
			row.id, row.what, row.token, r.step, r.stepNames(row.id))
	}
}

func (r *keptRun) stepNames(id int64) string {
	prefix := fmt.Sprintf("%3d ", r.step)
	var named []string
	for i := len(r.trace) - 1; i >= 0 && strings.HasPrefix(r.trace[i], prefix); i-- {
		if line := r.trace[i]; strings.Contains(line, fmt.Sprintf("id=%d ", id)) || strings.Contains(line, fmt.Sprintf("row %d ", id)) {
			named = append([]string{strings.TrimPrefix(line, prefix)}, named...)
		}
	}
	if len(named) == 0 {
		return "the step's trace names it nowhere"
	}
	return "the step's trace says: " + strings.Join(named, " / ")
}

func (r *keptRun) noteRun(tree *keptTree, before supervise.ClaimState, answered [keptModes]int, payload record.OutboxPayload, runErr error) {
	switch value := payload.(type) {
	case record.SuperviseRequest:
		if value.Op == "start" && before == supervise.StateFailed {
			r.counts.retriedFailed++
		}
	case record.Notice:
		if value.CatchUp == nil {
			break
		}
		if runErr == nil && r.publisher.answers()[keptNoHolder] > answered[keptNoHolder] {
			r.counts.endedCatchUps++
			if record.ClaimEnded(before) {
				r.counts.endedByFailure++
			}
			r.tracef("catch-up finished undelivered: nobody will hold the architect's role again (claim=%s)", keptClaimState(before))
		}
		if tree != nil && refusedOrDenied(r.publisher.answers(), answered) {
			r.noteRefusal(tree)
		}
	}
	if tree == nil {
		return
	}
	if after := r.claimState(tree); before != supervise.StateFailed && after == supervise.StateFailed {
		r.counts.failedClaim++
		r.claimFailed(tree)
	}
}

func (r *keptRun) noteTogether(before map[string]supervise.ClaimState, answered [keptModes]int) {
	if ended := r.publisher.answers()[keptNoHolder] - answered[keptNoHolder]; ended > 0 {
		r.counts.endedCatchUps += ended
	}
	refused := refusedOrDenied(r.publisher.answers(), answered)
	for _, tree := range r.roots {
		if refused {
			r.noteRefusal(tree)
		}
		if after := r.claimState(tree); before[tree.key] != supervise.StateFailed && after == supervise.StateFailed {
			r.counts.failedClaim++
			r.claimFailed(tree)
		}
	}
}

func refusedOrDenied(after, before [keptModes]int) bool {
	return after[keptRefuses] > before[keptRefuses] || after[keptDenied] > before[keptDenied]
}

func (r *keptRun) noteRefusal(tree *keptTree) {
	if !r.architectToHear(tree.key) {
		return
	}
	if r.refused == nil {
		r.refused = map[string]bool{}
	}
	r.refused[tree.key] = true
}

func (r *keptRun) claimStates() map[string]supervise.ClaimState {
	states := make(map[string]supervise.ClaimState, len(r.roots))
	for _, tree := range r.roots {
		states[tree.key] = r.claimState(tree)
	}
	return states
}

func (r *keptRun) claimState(tree *keptTree) supervise.ClaimState {
	if tree == nil {
		return ""
	}
	machine, found := r.sup.Machine(tree.token)
	if !found {
		return ""
	}
	return machine.Claim().State
}

func keptClaimState(state supervise.ClaimState) supervise.ClaimState {
	if state == "" {
		return "none"
	}
	return state
}

func (r *keptRun) claimFailed(tree *keptTree) {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		r.fatalf("the architect claim of %s is gone", tree.key)
	}
	held := machine.Claim()
	if _, err := r.applyFact(terminalSource, terminalEventID(held, supervise.StateFailed),
		intake.ClaimFailed{Issue: tree.key, Role: claim.RoleArchitect, Reason: held.Failure,
			Cause: held.FailureCause, Budgets: held.Budgets, Limits: r.sup.deps.Limits}, r.engine); err != nil {
		r.fatalf("apply the failure of %s's architect at launch %d: %v", tree.key, held.Generation, err)
	}
	r.tracef("claim-failed tree=%s launch=%d refusals=%d notice-row=%d", tree.key, held.Generation, r.rt.refused(), r.lastRow())
}

func keptRunOutcome(claimed bool, err error, crashed bool) string {
	switch {
	case !claimed:
		return "not claimed"
	case err != nil:
		return "error: " + err.Error()
	case crashed:
		return "ran, finish lost to a crash"
	default:
		return "ran and finished"
	}
}

func keptRowWhat(payload record.OutboxPayload) string {
	switch value := payload.(type) {
	case record.SuperviseRequest:
		return fmt.Sprintf("%s %s generation=%d names=%d", value.Op, value.Role, value.Generation, keptCount(value.Kept))
	case record.Notice:
		if value.CatchUp != nil {
			return fmt.Sprintf("catch-up generation=%d launch=%d names=%d resends=%d",
				value.CatchUp.Generation, value.CatchUp.Launch, keptCount(value.CatchUp.Kept), value.Resends)
		}
		return string(value.Kind)
	default:
		return fmt.Sprintf("%T", payload)
	}
}

func (r *keptRun) readyEnabled(tree *keptTree) bool {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		return false
	}
	switch state := machine.Claim().State; state {
	case supervise.StateLaunching, supervise.StateShimConnected, supervise.StateRegistered:
		return true
	case supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
		_, connected := r.sup.deps.Conns.Conn(tree.token)
		return !connected
	default:
		return false
	}
}

func (r *keptRun) ready(tree *keptTree) {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		r.fatalf("the architect claim of %s is gone", tree.key)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(tree.token, tree.conn)
	launch := machine.Claim().Generation
	r.handle(machine, supervise.StreamHello{Claim: tree.token, Generation: launch})
	session := "ses-architect-" + tree.key
	if state := machine.Claim().State; state == supervise.StateShimConnected || state == supervise.StateRegistered || supervise.SaidReady(state) {
		r.handle(machine, supervise.RequestRegister{Claim: tree.token, Generation: launch, Session: session, SessionFile: "/tmp/" + session + ".jsonl"})
	}
	if state := machine.Claim().State; state == supervise.StateRegistered || supervise.SaidReady(state) {
		r.handle(machine, supervise.RequestReady{Claim: tree.token, Generation: launch, Session: session})
	}
	r.waitMachines()
	r.tracef("ready tree=%s launch=%d state=%s", tree.key, launch, machine.Claim().State)
}

func (r *keptRun) readyFactEnabled(tree *keptTree) (string, uint64, bool) {
	machine, found := r.sup.Machine(tree.token)
	if !found || !supervise.SaidReady(machine.Claim().State) {
		return "", 0, false
	}
	launch := machine.Claim().Generation
	key := terminalEventID(supervise.Claim{Token: tree.token, Generation: launch}, supervise.StateReady)
	return key, launch, !r.applied[key]
}

func (r *keptRun) readyFact(tree *keptTree) {
	key, launch, enabled := r.readyFactEnabled(tree)
	if !enabled {
		r.fatalf("the architect of %s has no ready to tell the workflow", tree.key)
	}
	if err := r.applyReadyFact(tree, key, launch); err != nil {
		r.fatalf("apply the ready of %s's architect for launch %d: %v", tree.key, launch, err)
	}
	r.waitMachines()
	r.tracef("ready-fact tree=%s launch=%d catch-up-row=%d", tree.key, launch, r.lastRow())
}

func (r *keptRun) applyReadyFact(tree *keptTree, key string, launch uint64) error {
	if _, err := r.applyFact(terminalSource, key,
		intake.ClaimReady{Issue: tree.key, Role: claim.RoleArchitect, Launch: launch}, r.engine); err != nil {
		return err
	}
	r.applied[key] = true
	return nil
}

func (r *keptRun) turnEnabled(tree *keptTree) bool {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		return false
	}
	held := machine.Claim()
	pending := held.Pending
	if pending == nil {
		return false
	}
	if !pending.DeliveredAt.IsZero() && pending.ConfirmedAt.IsZero() {
		return true
	}
	return held.State == supervise.StateWorking && !pending.ConfirmedAt.IsZero()
}

func (r *keptRun) turn(tree *keptTree) {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		r.fatalf("the architect claim of %s is gone", tree.key)
	}
	if machine.Claim().State != supervise.StateWorking {
		if !r.turnEvent(tree, machine, supervise.StreamTurnStart{Claim: tree.token}) {
			return
		}
		r.waitMachines()
	}
	tree.conn.SetStreaming(false)
	if !r.endTurn(tree, machine) {
		return
	}
	r.waitMachines()
	r.tracef("turn tree=%s state=%s pending=%t", tree.key, machine.Claim().State, machine.Claim().Pending != nil)
}

func (r *keptRun) endTurn(tree *keptTree, machine *supervise.Machine) bool {
	pending := machine.Claim().Pending
	if !r.turnEvent(tree, machine, supervise.StreamTurnEnd{Claim: tree.token}) {
		return false
	}
	if pending != nil && !pending.ConfirmedAt.IsZero() {
		return r.turnEvent(tree, machine, supervise.StreamPromptResult{Claim: tree.token, DeliveryID: pending.ID, AgentInvoked: true})
	}
	return true
}

func (r *keptRun) turnEvent(tree *keptTree, machine *supervise.Machine, ev supervise.Event) bool {
	r.t.Helper()
	err := machine.Handle(r.ctx, ev)
	if !errors.Is(err, supervise.ErrEvicted) {
		if err != nil {
			r.fatalf("handle %T: %v", ev, err)
		}
		return true
	}
	if held := machine.Published(); !supervise.ClaimOver(&held) {
		r.fatalf("handle %T: %v, and the claim %s is not over (state %s)", ev, err, tree.token, held.State)
	}
	r.tracef("turn tree=%s: the claim is over, and its machine left the supervisor; the %T reached nothing", tree.key, ev)
	return false
}

func (r *keptRun) awaitingConfirmation(tree *keptTree) bool {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		return false
	}
	pending := machine.Claim().Pending
	return pending != nil && pending.Generation != 0 && pending.ConfirmedAt.IsZero()
}

func (r *keptRun) namesKeptDecisions(tree *keptTree) bool {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		return false
	}
	pending := machine.Claim().Pending
	return pending != nil && len(pending.Kept) > 0
}

func (r *keptRun) handOverInsideAHeldTask(over keptHandOver) {
	if err := over.run(); err != nil {
		r.fatalf("%s, inside the window between the root's held task and its confirmation: %v", over.what, err)
	}
	if r.namesKeptDecisions(r.root) {
		r.counts.handedBeforeConfirm++
	}
	r.tracef("hand-over inside a held task: %s; the root runs again and confirms its task now", over.what)
	if r.parkedOrWaiting() {
		r.readmit()
	}
	for _, row := range r.claimable() {
		if row.Issue != keptRoot || row.Kind != record.OutboxKindSupervise {
			continue
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			continue
		}
		if request, ok := payload.(record.SuperviseRequest); !ok || request.Op != "start" {
			continue
		}
		claimed, runErr := r.runOne(keptSiteHandOverStarts, &row, payload)
		if !claimed {
			r.tracef("hand-over start-row id=%d what=%s outcome=%s", row.ID, keptRowWhat(payload), keptRunOutcome(false, nil, false))
			continue
		}
		if runErr == nil {
			if err := r.finishRow(row); err != nil {
				r.fatalf("finish the start row %d that sends the held task: %v", row.ID, err)
			}
		}
	}
	if r.turnEnabled(r.root) {
		r.turn(r.root)
	}
}

func (r *keptRun) heldTask(tree *keptTree) bool {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		return false
	}
	held := machine.Claim()
	pending := held.Pending
	return pending != nil && pending.ConfirmedAt.IsZero() && pending.DeliveredAt.IsZero() && pending.Generation != 0 &&
		(held.State == supervise.StateReady || held.State == supervise.StateIdle)
}

func (r *keptRun) foreignTurn(tree *keptTree) {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		r.fatalf("the architect claim of %s is gone", tree.key)
	}
	before := machine.Claim().Pending.ID
	r.handle(machine, supervise.StreamTurnStart{Claim: tree.token})
	r.waitMachines()
	r.handle(machine, supervise.StreamTurnEnd{Claim: tree.token})
	r.waitMachines()
	r.counts.foreign++
	r.tracef("foreign-turn tree=%s delivery=%s state=%s pending=%t", tree.key, before, machine.Claim().State,
		machine.Claim().Pending != nil)
}

func (r *keptRun) restartStreaming(tree *keptTree) {
	r.restart()
	tree.conn.SetStreaming(true)
	r.counts.streamed++
	r.tracef("restart-streaming tree=%s claims=%d architect=%s: its agent answers get_state in a turn",
		tree.key, r.sup.count(), keptClaimState(r.claimState(tree)))
}

func (r *keptRun) busyRefusalEnabled(tree *keptTree) bool {
	if !r.heldTask(tree) || !r.connected(tree) {
		return false
	}
	if !r.architectToHear(tree.key) && !(tree.key == keptRoot && r.parkedOrWaiting()) {
		return false
	}
	return r.heldForItsTree(tree) > 0
}

func (r *keptRun) busyRefusalAfterAConfirmation(tree *keptTree) {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		r.fatalf("the architect claim of %s is gone", tree.key)
	}
	if !r.architectToHear(tree.key) {
		r.readmit()
	}
	gate := tree.conn.hold(keptBusy)
	r.handle(machine, supervise.StreamTurnStart{Claim: tree.token})
	r.handle(machine, supervise.StreamTurnEnd{Claim: tree.token})
	if !keptArrived(gate) {
		if tree.conn.standDown(gate) {
			r.waitMachines()
			r.tracef("busy-refusal tree=%s: nothing was sent, so no prompt met the gate; pending=%s state=%s",
				tree.key, keptPendingID(machine.Claim()), machine.Claim().State)
			return
		}
		<-gate.arrived
	}
	sent := keptPendingID(machine.Claim())
	r.handle(machine, supervise.StreamTurnStart{Claim: tree.token})
	confirmed := machine.Claim().Pending != nil && !machine.Claim().Pending.ConfirmedAt.IsZero()
	close(gate.release)
	r.waitMachines()
	r.handle(machine, supervise.StreamTurnEnd{Claim: tree.token})
	r.waitMachines()
	if confirmed {
		r.counts.refusedConfirmations++
	}
	r.tracef("busy-refusal tree=%s delivery=%s confirmed-in-flight=%t pending=%s state=%s", tree.key, sent,
		confirmed, keptPendingID(machine.Claim()), machine.Claim().State)
}

func (r *keptRun) awaitingItsTurn(tree *keptTree) bool {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		return false
	}
	held := machine.Claim()
	if held.State != supervise.StateReady && held.State != supervise.StateIdle {
		return false
	}
	pending := held.Pending
	return pending != nil && !pending.DeliveredAt.IsZero() && pending.ConfirmedAt.IsZero()
}

func (r *keptRun) takenBackOnce(tree *keptTree) bool {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		return false
	}
	pending := machine.Claim().Pending
	if pending == nil {
		return false
	}
	_, minted := r.resent[pending.ID]
	return minted
}

func (r *keptRun) lateRefusalEnabled(tree *keptTree) bool {
	return r.awaitingItsTurn(tree) && r.connected(tree) && !r.takenBackOnce(tree)
}

func (r *keptRun) lateRefusalAfterAConfirmation(tree *keptTree) {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		r.fatalf("the architect claim of %s is gone", tree.key)
	}
	sent := keptPendingID(machine.Claim())
	r.handle(machine, supervise.StreamTurnStart{Claim: tree.token})
	r.waitMachines()
	if !r.confirmedPending(tree) {
		r.endTurnUnconfirmed(tree, machine, "late-refusal", sent)
		return
	}
	r.sup.deps.Conns.(*fake.Conns).Register(tree.token, tree.conn)
	r.handle(machine, supervise.StreamLateRefusal{Claim: tree.token, DeliveryID: sent, Error: keptBusy.reason,
		Outcome: keptBusy.RefusalOutcome(), Replayed: true, ConnSequence: tree.conn.Sequence()})
	r.waitMachines()
	r.noteTakeBack(tree, sent)
	r.handle(machine, supervise.StreamTurnEnd{Claim: tree.token})
	r.waitMachines()
	r.counts.lateRefusals++
	r.tracef("late-refusal tree=%s delivery=%s pending=%s state=%s", tree.key, sent,
		keptPendingID(machine.Claim()), machine.Claim().State)
}

func (r *keptRun) deathEnabled(tree *keptTree) bool {
	machine, found := r.sup.Machine(tree.token)
	if !found || r.rt.refusing() || !r.awaitingItsTurn(tree) || r.takenBackOnce(tree) {
		return false
	}
	held := machine.Claim()
	return held.Locator != nil && held.Budgets.Deaths+1 < r.sup.deps.Limits.LaunchFailures
}

func (r *keptRun) deathInTheTasksTurn(tree *keptTree) {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		r.fatalf("the architect claim of %s is gone", tree.key)
	}
	sent := keptPendingID(machine.Claim())
	r.handle(machine, supervise.StreamTurnStart{Claim: tree.token})
	r.waitMachines()
	if !r.confirmedPending(tree) {
		r.endTurnUnconfirmed(tree, machine, "death", sent)
		return
	}
	held := machine.Claim()
	if held.Locator == nil {
		r.fatalf("the architect of %s records no process to die in the turn on its task", tree.key)
	}
	if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *held.Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		r.fatalf("end the process of %s's architect in the turn on its task: %v", tree.key, err)
	}
	r.waitMachines()
	r.noteTakeBack(tree, sent)
	r.counts.interruptedTasks++
	r.tracef("death tree=%s delivery=%s pending=%s architect=%s: the process died in the task's turn", tree.key,
		sent, keptPendingID(machine.Claim()), keptClaimState(r.claimState(tree)))
	if r.readyEnabled(tree) {
		r.ready(tree)
	}
}

func (r *keptRun) confirmedPending(tree *keptTree) bool {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		return false
	}
	pending := machine.Claim().Pending
	return pending != nil && !pending.ConfirmedAt.IsZero()
}

func (r *keptRun) endTurnUnconfirmed(tree *keptTree, machine *supervise.Machine, what, sent string) {
	r.handle(machine, supervise.StreamTurnEnd{Claim: tree.token})
	r.waitMachines()
	r.tracef("%s tree=%s delivery=%s: the turn confirmed no task, so nothing was taken back; pending=%s state=%s",
		what, tree.key, sent, keptPendingID(machine.Claim()), machine.Claim().State)
}

func (r *keptRun) noteTakeBack(tree *keptTree, before string) {
	machine, found := r.sup.Machine(tree.token)
	if !found {
		return
	}
	pending := machine.Claim().Pending
	if pending == nil || pending.ID != before || !pending.ConfirmedAt.IsZero() {
		return
	}
	row := keptRowOfDelivery(before)
	if origin, minted := r.resent[before]; minted {
		row = origin
	}
	r.resent[before] = row
	r.takenBack[before] = append(r.takenBack[before], tree.prompts)
	delete(r.sent, before)
	r.tracef("take-back tree=%s delivery=%s: the task of row %d, to be sent again", tree.key, before, row)
}

func keptArrived(gate *keptGate) bool {
	select {
	case <-gate.arrived:
		return true
	case <-time.After(keptSendBound):
		return false
	}
}

func (r *keptRun) connected(tree *keptTree) bool {
	_, registered := r.sup.deps.Conns.Conn(tree.token)
	return registered
}

func (r *keptRun) heldForItsTree(tree *keptTree) int {
	machine, found := r.sup.Machine(tree.token)
	if !found || machine.Claim().Pending == nil {
		return 0
	}
	var held int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from parked_decisions kept
		join issues owner on owner.key = kept.issue
		join claims holder on holder.token = kept.held_by_claim and holder.tree = owner.tree
		where kept.held_by_claim = $1 and kept.held_by_delivery = $2`,
		string(tree.token), machine.Claim().Pending.ID).Scan(&held); err != nil {
		r.fatalf("count what the task held on %s still names of its own tree: %v", tree.key, err)
	}
	return held
}

func keptPendingID(held supervise.Claim) string {
	if held.Pending == nil {
		return "none"
	}
	return held.Pending.ID
}

func (r *keptRun) toggleForget() {
	r.records.fails.Store(!r.records.fails.Load())
	r.tracef("forget-failure=%t", r.records.fails.Load())
}

func (r *keptRun) togglePublisher() {
	modes := keptListenerModes
	if r.unreadEnds {
		modes = keptModes
	}
	mode := keptPublishMode(r.rng.IntN(int(modes)))
	r.publisher.setMode(mode)
	r.tracef("publisher=%s", mode)
}

func (r *keptRun) toggleLaunch() {
	r.rt.setRefuses(!r.rt.refusing())
	r.tracef("launch-refusal=%t architect=%s", r.rt.refusing(), keptClaimState(r.claimState(r.root)))
}

func (r *keptRun) restartDaemon() {
	r.restart()
	r.tracef("restart claims=%d architect=%s", r.sup.count(), keptClaimState(r.claimState(r.root)))
}

func (r *keptRun) quiesce() {
	defer r.observer.timeAction("quiesce")()
	promoted := r.observer.timeDetail("quiesce/initial-promotion")
	r.records.fails.Store(false)
	r.rt.setRefuses(false)
	r.publisher.setMode(keptDelivers)
	r.tracef("quiesce: every failure off, launches open, publisher delivers")
	r.lapseCrashes(true)
	r.noteBefore()
	if r.parkedOrWaiting() {
		r.readmit()
	}
	r.unblockAndPromote()
	r.noteMoves()
	promoted()
	for range keptQuiesceBound {
		r.step++
		woke := r.observer.timeDetail("quiesce/held-clock-and-join")
		r.passHeldHours()
		woke()
		inspected := r.observer.timeDetail("quiesce/inspect-and-select")
		r.deliverRowsTheRunDoesNotDrive()
		r.snapshotRows()
		r.noteBefore()
		actions := r.drainingSteps(0)
		inspected()
		if len(actions) == 0 {
			settled := r.observer.timeDetail("quiesce/fallback")
			if r.settleWhatIsLeft() || r.relaunchAfterRefusal() {
				settled()
				continue
			}
			settled()
			r.tracef("quiesced")
			return
		}
		action := actions[r.rng.IntN(len(actions))]
		acted := r.observer.timeDetail("quiesce/action/" + keptActionName(action))
		action()
		acted()
		observed := r.observer.timeDetail("quiesce/observe")
		r.noteMoves()
		r.observe()
		observed()
	}
	r.fatalf("the rows and deliveries of %s did not drain in %d quiescence steps", strings.Join(r.rootKeys(), ", "), keptQuiesceBound)
}

func (r *keptRun) passHeldHours() bool {
	clock := r.sup.deps.Clock.(*hourClock)
	passed := false
	for _, tree := range r.roots {
		machine, found := r.sup.Machine(tree.token)
		if !found {
			continue
		}
		held := machine.View().WakeWaiting
		if held == nil || held.Kind != supervise.WakeLaunchHeld {
			continue
		}
		r.tracef("the hour of %s's failed launches passes: its held launch is raised at %s", tree.key, held.At.Format(time.RFC3339Nano))
		clock.passTheHold(held.At)
		testwait.Returns(r.t, fmt.Sprintf("%s's architect's machine's decisions in flight to end, at seed %d, step %d", tree.key, r.seed, r.step), machine.Wait)
		passed = true
	}
	return passed
}

func (r *keptRun) unblockAndPromote() {
	r.mirror(keptBlocker, "done", 2)
	if _, err := r.applyFact("dispatch", fmt.Sprintf("quiesce-tick:%s", keptRoot),
		intake.ControllerTick{}, r.engine, r.admission); err != nil {
		r.fatalf("promote the roots the line held out: %v", err)
	}
	if err := r.readRank(); err != nil {
		r.fatalf("rank the line after the blocker closed: %v", err)
	}
	for _, tree := range r.roots {
		if stored := r.issueRecord(tree.key); stored != nil {
			tree.issue = *stored
		}
	}
	r.tracef("quiesce: %s is finished and the line promoted; last-row=%d", keptBlocker, r.lastRow())
}

func (r *keptRun) readRank() error {
	defer r.observer.timeAction("rank")()
	owed := r.observer.timeDetail("rank/pay-owed-passes")
	if err := payOwedPasses(r.ctx, r.pool, r.engine, r.admission); err != nil {
		owed()
		return err
	}
	owed()
	defer r.observer.timeDetail("rank/answer")()
	return testrank.DrainAdmission(r.ctx, r.pool, r.admission, r.engine, r.admission)
}

func (r *keptRun) relaunchAfterRefusal() bool {
	for _, tree := range r.roots {
		if !r.refused[tree.key] {
			continue
		}
		delete(r.refused, tree.key)
		machine, found := r.sup.Machine(tree.token)
		if !found || machine.Claim().Locator == nil {
			r.tracef("the refusal of %s's catch-up ends with no relaunch: its architect has no process", tree.key)
			continue
		}
		r.step++
		if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
			Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
			r.fatalf("end the process of %s's architect after its catch-up was refused: %v", tree.key, err)
		}
		r.waitMachines()
		r.tracef("relaunch tree=%s architect=%s: the session that refused its catch-up is gone", tree.key,
			keptClaimState(r.claimState(tree)))
		if r.readyEnabled(tree) {
			r.ready(tree)
		}
		if _, _, told := r.readyFactEnabled(tree); told {
			r.readyFact(tree)
		}
		r.observe()
		r.deliverRowsTheRunDoesNotDrive()
		return true
	}
	return false
}

func (r *keptRun) drainingSteps(waits int64) []func() {
	var actions []func()
	left := slices.DeleteFunc(r.rows(false), func(row record.OutboxRow) bool { return row.ID == waits })
	if len(left) > 0 {
		actions = append(actions, func() { r.runLeftoverRow(left) })
	}
	for _, tree := range r.roots {
		if r.readyEnabled(tree) {
			actions = append(actions, func() { r.ready(tree) })
		}
		if _, _, told := r.readyFactEnabled(tree); told {
			actions = append(actions, func() { r.readyFact(tree) })
		}
		if r.turnEnabled(tree) {
			actions = append(actions, func() { r.turn(tree) })
		}
	}
	return actions
}

func (r *keptRun) runLeftoverRow(left []record.OutboxRow) {
	row := left[r.rng.IntN(len(left))]
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		r.fatalf("decode outbox row %d: %v", row.ID, err)
	}
	r.expedite(row.ID)
	claimed, runErr := r.runOne(keptSiteLeftovers, &row, payload)
	if claimed && runErr == nil {
		if err := r.finishRow(row); err != nil {
			r.fatalf("finish outbox row %d: %v", row.ID, err)
		}
	}
	r.tracef("run-row id=%d issue=%s kind=%s what=%s outcome=%s", row.ID, row.Issue, row.Kind, keptRowWhat(payload),
		keptRunOutcome(claimed, runErr, false))
}

func (r *keptRun) expedite(id int64) {
	defer r.observer.timeAction("expedite")()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.ExpediteOutbox(r.ctx, tx, record.OutboxRow{ID: id}, time.Now().UTC())
		return err
	}); err != nil {
		r.fatalf("bring outbox row %d due: %v", id, err)
	}
}

func (r *keptRun) report() {
	r.counts.refusedLaunches = r.rt.refused()
	r.counts.publishes = r.publisher.answers()
	r.t.Logf("seed %d: %s", r.seed, r.counts)
}

func (r *keptRun) held() {
	defer r.observer.timeDetail("final-oracle")()
	for _, tracked := range r.tracked {
		owedTo, stands := r.owedTree[tracked.ref], r.treeOf(tracked.issue)
		var owed int
		var elsewhere, overheard, further, formerly []string
		read := func(tree string, row int64, cause, line string) {
			switch {
			case tree != owedTo && !r.leftBefore(tracked.issue, tree, row):
				elsewhere = append(elsewhere, line)
			case tree != owedTo && cause == "":
				overheard = append(overheard, line)
			case tree != owedTo:
				formerly = append(formerly, cause)
			case cause == "":
				owed++
			default:
				further = append(further, cause)
			}
		}
		told := map[string]bool{}
		for _, telling := range r.told[tracked.ref] {
			cause := ""
			switch {
			case told[telling.tree] && telling.retold:
				cause = keptReadTakenBack
			case told[telling.tree] && telling.afterFailedWrite:
				cause = keptReadAfterFailure
			}
			told[telling.tree] = true
			read(telling.tree, telling.row, cause, fmt.Sprintf("at step %d by %s, the architect of %s, while %s stood in the tree of %s",
				telling.step, telling.how, telling.tree, tracked.issue, telling.issueTree))
		}
		for _, untold := range r.untold[tracked.ref] {
			read(untold.tree, untold.row, keptUntoldReads[untold.was],
				fmt.Sprintf("at step %d by the catch-up of row %d, %s, the architect of %s", untold.step, untold.row, untold.was, untold.tree))
		}
		if owed == 1 && len(elsewhere) == 0 && len(overheard) <= 1 {
			r.heldReads(tracked.ref, owedTo, further, append(overheard, formerly...))
			continue
		}
		r.fatalf("%s, an ask of %s, which stands in the tree of %s and owes its answer to the architect of %s, was told %d times to that "+
			"architect, %d times to another tree's architect (%s) and %d times to the architect of a tree it left by a row composed before it "+
			"left (%s), want once, never, and at most once (that architect read it %d times more: %s): a person's "+
			"decision kept while nobody in its tree could hear it must reach the architect of the tree its own issue stood in when it was "+
			"told, and the architect of the tree it moved into when the move found it still kept or still held",
			tracked.ref, tracked.issue, stands, owedTo, owed, len(elsewhere), keptElsewhere(elsewhere),
			len(overheard), keptElsewhere(overheard), len(further), keptElsewhere(further))
	}
	if left := r.keptAnywhere(); len(left) != 0 {
		r.fatalf("%d decisions are still kept after the run quiesced (%s), want none: each was named by a start or catch-up that never "+
			"reached an architect, or stands under a root nothing starts again, and nothing names them again", len(left), strings.Join(left, ", "))
	}
}

func (r *keptRun) keptAnywhere() []string {
	rows, err := r.pool.Query(r.ctx, `select kept.ref, coalesce(owner.tree, ''), kept.issue, coalesce(kept.claimed_by, 0)
		from parked_decisions kept left join issues owner on owner.key = kept.issue order by kept.ref`)
	if err != nil {
		r.fatalf("read the decisions still kept: %v", err)
	}
	defer rows.Close()
	var left []string
	for rows.Next() {
		var ref, tree, issue string
		var claimed int64
		if err := rows.Scan(&ref, &tree, &issue, &claimed); err != nil {
			r.fatalf("scan a decision still kept: %v", err)
		}
		left = append(left, fmt.Sprintf("%s owed-to=%s issue=%s claimed-by=%d", ref, tree, issue, claimed))
	}
	if err := rows.Err(); err != nil {
		r.fatalf("read the decisions still kept: %v", err)
	}
	return left
}

func (r *keptRun) leftBefore(issue, tree string, row int64) bool {
	if row == 0 {
		return false
	}
	for _, departure := range r.departed[issue] {
		if departure.from == tree && row <= departure.rows {
			return true
		}
	}
	return false
}

func keptElsewhere(elsewhere []string) string {
	if len(elsewhere) == 0 {
		return "none"
	}
	return strings.Join(elsewhere, "; ")
}

func keptRefs(decisions []record.ParkedDecision) string {
	refs := make([]string, 0, len(decisions))
	for _, decision := range decisions {
		refs = append(refs, fmt.Sprintf("%s claimed-by=%d", decision.Ref, decision.ClaimedBy))
	}
	return strings.Join(refs, ", ")
}

func (r *keptRun) observe() {
	for _, tree := range r.roots {
		prompts := tree.conn.Prompts()
		if tree.prompts == len(prompts) {
			continue
		}
		generation := r.storedGeneration(tree.key)
		for ; tree.prompts < len(prompts); tree.prompts++ {
			prompt := prompts[tree.prompts]
			if r.sent[prompt.DeliveryID] {
				continue
			}
			r.sent[prompt.DeliveryID] = true
			if strings.HasPrefix(prompt.DeliveryID, relaunchDeliveryPrefix) {
				if refs := r.refsIn(prompt.Message); len(refs) != 0 {
					r.fatalf("the architect of %s was told %v by the daemon's own delivery %q of a relaunch's sentence, which names no decision",
						tree.key, refs, prompt.DeliveryID)
				}
				continue
			}
			row, retold := keptRowOfDelivery(prompt.DeliveryID), false
			if origin, minted := r.resent[prompt.DeliveryID]; minted {
				row, retold = origin, true
			}
			named, known := r.rowGen[row]
			if !known {
				r.fatalf("the architect of %s was prompted by delivery %q, whose outbox row %d the run never saw", tree.key, prompt.DeliveryID, row)
			}
			how := fmt.Sprintf("the start task of row %d, prompt %s", row, prompt.DeliveryID)
			if retold {
				how = fmt.Sprintf("the start task of row %d sent again after the machine took it back, prompt %s", row, prompt.DeliveryID)
			}
			for _, ref := range r.refsIn(prompt.Message) {
				r.tell(keptTelling{ref: ref, prompt: true, retold: retold, hears: r.architectToHear(tree.key), named: named,
					root: generation, row: row, tree: tree.key, issueTree: r.treeOf(r.refIssue[ref]), step: r.step, how: how})
			}
		}
	}
	published := r.publisher.published()
	for ; r.publishd < len(published); r.publishd++ {
		delivered := published[r.publishd]
		tree := r.treeTopic(delivered.topic)
		if tree == nil || r.keys[delivered.key] {
			continue
		}
		notice, ok := delivered.payload.(record.Notice)
		if !ok || notice.CatchUp == nil {
			continue
		}
		r.keys[delivered.key] = true
		generation, known, err := r.publisher.generationAtPublish(delivered.key)
		if err != nil {
			r.fatalf("the generation a catch-up published at could not be read: %v", err)
		}
		if !known {
			r.fatalf("the catch-up published under %s to the architect of %s was taken by the listener without its root's generation read",
				delivered.key, tree.key)
		}
		for _, ref := range r.refsIn(notice.CatchUp.Decided) {
			r.tell(keptTelling{ref: ref, named: notice.CatchUp.Generation, root: generation, row: keptRowOfKey(delivered.key), tree: tree.key,
				issueTree: r.treeOf(r.refIssue[ref]), step: r.step,
				how: fmt.Sprintf("the catch-up published under %s", delivered.key)})
		}
	}
	r.heldAtEachTake()
	r.heldAfterEachEnd()
}

func (r *keptRun) architectToHear(key string) bool {
	hears, err := store.ReadOnly(r.ctx, r.pool, "read whether the architect hears", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		root, err := r.records.Issue(r.ctx, tx, key)
		if err != nil || root == nil {
			return false, err
		}
		return workflow.ArchitectHears(r.ctx, tx, r.records, *root, nil)
	})
	if err != nil {
		r.fatalf("read whether %s has an architect to hear a decision: %v", key, err)
	}
	return hears
}

func (r *keptRun) tell(telling keptTelling) {
	var earlier, excused int
	var first keptTelling
	for _, before := range r.told[telling.ref] {
		if before.tree != telling.tree {
			continue
		}
		if earlier == 0 {
			first = before
		}
		earlier++
		if !before.prompt && r.records.tellingFailed(before.row) {
			excused++
		}
	}
	if earlier > 0 && excused > 0 {
		r.markToldAgainAfterAFailedWrite(telling.ref, telling.tree)
	}
	switch {
	case earlier == 0:
	case earlier-excused == 0 && excused <= 1 && !telling.retold:
		telling.afterFailedWrite = true
	case earlier-excused == 1 && excused == 0 && telling.retold:
	default:
		r.fatalf("%s was told %d times to the architect of %s: first at step %d by %s, now by %s; a person's decision reaches its "+
			"architect once, and a second time only as a task the machine took back and sent again, or after a catch-up whose own "+
			"telling write failed",
			telling.ref, earlier+1, telling.tree, first.step, first.how, telling.how)
	}
	switch {
	case telling.prompt && !telling.hears:
		r.fatalf("%s was told by %s while %s has no architect to hear it (parked, lingering, or waiting for its slot): a start task reaches an architect of the root's current run",
			telling.ref, telling.how, telling.tree)
	case !telling.prompt && telling.named != telling.root:
		r.fatalf("%s was told by %s, which names generation %d, while %s stood at generation %d when the daemon decided to send it: "+
			"every catch-up names the generation of its own issue when it is sent",
			telling.ref, telling.how, telling.named, telling.tree, telling.root)
	}
	r.told[telling.ref] = append(r.told[telling.ref], telling)
	if telling.tree == r.owedTree[telling.ref] {
		delete(r.nobodyRead, telling.ref)
	}
	r.tracef("told ref=%s generation=%d tree=%s issue-tree=%s by=%s", telling.ref, telling.named, telling.tree,
		telling.issueTree, telling.how)
}

func (r *keptRun) refsIn(text string) []string {
	var named []string
	for _, tracked := range r.tracked {
		if strings.Contains(text, tracked.ref) {
			named = append(named, tracked.ref)
		}
	}
	return named
}

func keptRowOfDelivery(id string) int64 {
	rest, found := strings.CutPrefix(id, outboxDeliveryPrefix)
	if !found {
		return 0
	}
	row, err := strconv.ParseInt(rest, 10, 64)
	if err != nil {
		return 0
	}
	return row
}

func keptRowOfKey(key string) int64 {
	row, _, _, ok := record.ParseOutboxKey(key)
	if !ok {
		return 0
	}
	return row
}

func (r *keptRun) rows(dueOnly bool) []record.OutboxRow {
	r.t.Helper()
	query := keptDrivenRows
	args := []any{r.rootKeys(), keptDrivenKinds}
	if dueOnly {
		query += " and next_at <= $3"
		args = append(args, time.Now())
	}
	return r.listRows(query+" order by id", args...)
}

const keptDrivenRows = `select id, kind, issue, payload from outbox where issue = any($1) and kind = any($2)`

var keptDrivenKinds = []string{string(record.OutboxKindSupervise), string(record.OutboxKindNotice)}

func (r *keptRun) listRows(query string, args ...any) []record.OutboxRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, query, args...)
	if err != nil {
		r.fatalf("list the outbox rows: %v", err)
	}
	defer rows.Close()
	var listed []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		var kind string
		if err := rows.Scan(&row.ID, &kind, &row.Issue, (*[]byte)(&row.Payload)); err != nil {
			r.fatalf("scan an outbox row: %v", err)
		}
		row.Kind = record.OutboxKind(kind)
		listed = append(listed, row)
	}
	if err := rows.Err(); err != nil {
		r.fatalf("list the outbox rows: %v", err)
	}
	return listed
}

func (r *keptRun) claimable() []record.OutboxRow {
	r.t.Helper()
	due, err := readKeptObserved(r, "claimable", "list the rows a lane could claim", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
		return r.records.DueRows(ctx, tx, "LEGION", "", []record.OutboxKind{record.OutboxKindSupervise, record.OutboxKindNotice},
			time.Now().UTC())
	})
	if err != nil {
		r.fatalf("list the rows a lane could claim: %v", err)
	}
	roots := r.rootKeys()
	due = slices.DeleteFunc(due, func(row record.OutboxRow) bool { return !slices.Contains(roots, row.Issue) })
	slices.SortFunc(due, func(a, b record.OutboxRow) int { return cmp.Compare(a.ID, b.ID) })
	return due
}

func (r *keptRun) keptCatchUps(rows []record.OutboxRow) []record.OutboxRow {
	var found []record.OutboxRow
	for _, row := range rows {
		if row.Kind != record.OutboxKindNotice {
			continue
		}
		payload, err := r.snapshotPayload(row)
		if err != nil {
			continue
		}
		if notice, ok := payload.(record.Notice); ok && notice.CatchUp != nil && keptCount(notice.CatchUp.Kept) > 0 {
			found = append(found, row)
		}
	}
	return found
}

func (r *keptRun) snapshotRows() {
	known := make([]int64, 0, len(r.decoded))
	for id := range r.decoded {
		known = append(known, id)
	}
	for _, row := range r.listRows(keptDrivenRows+" and id <> all($3) order by id", r.rootKeys(), keptDrivenKinds, known) {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			continue
		}
		r.decoded[row.ID] = payload
		switch value := payload.(type) {
		case record.SuperviseRequest:
			r.rowGen[row.ID] = value.Generation
		case record.Notice:
			if value.CatchUp != nil {
				r.rowGen[row.ID] = value.CatchUp.Generation
			}
		}
	}
}

func (r *keptRun) snapshotPayload(row record.OutboxRow) (record.OutboxPayload, error) {
	if payload, ok := r.decoded[row.ID]; ok {
		return payload, nil
	}
	return record.DecodeOutboxPayload(row)
}

func (r *keptRun) deliverRowsTheRunDoesNotDrive() {
	if _, err := r.pool.Exec(r.ctx, `delete from outbox where (kind <> $1 and kind <> $2)
		or (kind = $1 and payload->>'op' = 'tree_close')`,
		string(record.OutboxKindSupervise), string(record.OutboxKindNotice)); err != nil {
		r.fatalf("deliver the rows this run does not drive: %v", err)
	}
}

func (r *keptRun) putRoot() {
	r.t.Helper()
	r.putIssue(r.root.issue)
}

func (r *keptRun) putIssue(issue record.Issue) {
	r.t.Helper()
	if err := r.putIssueErr(issue); err != nil {
		r.fatalf("record %s: %v", issue.Key, err)
	}
}

func (r *keptRun) putIssueErr(issue record.Issue) error {
	return store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(r.ctx, tx, r.records, issue, issue.Phase)
		return err
	})
}

func (r *keptRun) issueRecord(key string) *record.Issue {
	return r.readIssueFor("issue", key)
}

func (r *keptRun) readIssueFor(site, key string) *record.Issue {
	stored, err := readKeptObserved(r, site, "read the issue record", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return r.records.Issue(ctx, tx, key)
	})
	if err != nil {
		r.fatalf("read the record of %s: %v", key, err)
	}
	return stored
}

func (r *keptRun) treeOf(key string) string {
	stored := r.readIssueFor("tree", key)
	if stored == nil {
		r.fatalf("%s has no record", key)
	}
	return stored.Tree
}

func (r *keptRun) treeRow(issue string) *keptTree {
	for _, tree := range r.roots {
		if tree.key == issue {
			return tree
		}
	}
	return nil
}

func (r *keptRun) treeTopic(topic string) *keptTree {
	for _, tree := range r.roots {
		if tree.topic == topic {
			return tree
		}
	}
	return nil
}

func (r *keptRun) enqueue(issue string, payload record.OutboxPayload) {
	r.t.Helper()
	row, err := record.NewOutboxRow(issue, payload, time.Now())
	if err != nil {
		r.fatalf("build an outbox row: %v", err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.Enqueue(r.ctx, tx, row)
	}); err != nil {
		r.fatalf("enqueue an outbox row: %v", err)
	}
}

func (r *keptRun) lastRow() int64 {
	var id int64
	if err := r.pool.QueryRow(r.ctx, "select coalesce(max(id), 0) from outbox where "+notStateRows).Scan(&id); err != nil {
		r.fatalf("read the newest outbox row: %v", err)
	}
	return id
}

func (r *keptRun) storedGeneration(key string) uint64 {
	var generation uint64
	if err := r.pool.QueryRow(r.ctx, "select generation from issues where key = $1", key).Scan(&generation); err != nil {
		r.fatalf("read the generation of %s: %v", key, err)
	}
	return generation
}

func (r *keptRun) rootGeneration(topic string) (uint64, bool, error) {
	tree := r.treeTopic(topic)
	if tree == nil {
		return 0, false, nil
	}
	var generation uint64
	if err := r.pool.QueryRow(r.ctx, "select generation from issues where key = $1", tree.key).Scan(&generation); err != nil {
		return 0, false, fmt.Errorf("read the generation of %s while its catch-up published: %w", tree.key, err)
	}
	return generation, true, nil
}

func (r *keptRun) waitsForSlot() bool { return r.waitsForItsSlot(r.root) }

func (r *keptRun) waitsForItsSlot(tree *keptTree) bool {
	waits, err := store.ReadOnly(r.ctx, r.pool, "read whether the tree waits for its slot", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		stored, err := r.records.Issue(r.ctx, tx, tree.key)
		if err != nil || stored == nil {
			return false, err
		}
		return record.WaitsForSlot(r.ctx, tx, r.records, *stored, nil)
	})
	if err != nil {
		r.fatalf("read whether %s waits for its slot: %v", tree.key, err)
	}
	return waits
}

func (r *keptRun) waitMachines() {
	defer r.observer.timeAction("machine-join")()
	for _, tree := range r.roots {
		if machine, found := r.sup.Machine(tree.token); found {
			testwait.Returns(r.t, fmt.Sprintf("%s's architect's machine's decisions in flight to end, at seed %d, step %d", tree.key, r.seed, r.step), machine.Wait)
		}
	}
}

func (r *keptRun) handle(machine *supervise.Machine, ev supervise.Event) {
	r.t.Helper()
	if err := machine.Handle(r.ctx, ev); err != nil {
		r.fatalf("handle %T: %v", ev, err)
	}
}

func (r *keptRun) tracef(format string, args ...any) {
	r.trace = append(r.trace, fmt.Sprintf("%3d %s", r.step, fmt.Sprintf(format, args...)))
}

func (r *keptRun) worker() context.Context {
	return pg.Worker(r.ctx, pg.ClassSupervise)
}

func (r *keptRun) fatalf(format string, args ...any) {
	r.t.Helper()
	r.t.Fatalf("%s\n\nseed %d, step %d (replay with %s; a replay can take more than one run, since the two steps that "+
		"run rows beside each other are ordered by PostgreSQL and the Go scheduler as well as by the seed)\ntrace:\n%s",
		fmt.Sprintf(format, args...), r.seed, r.step, r.replay(), strings.Join(r.trace, "\n"))
}

func (r *keptRun) replay() string {
	command := fmt.Sprintf("CGO_ENABLED=1 go test -count=1 -race -run '%s' ./internal/daemon/", keptRunPattern(r.t.Name()))
	if !strings.HasPrefix(r.t.Name(), keptPropertyTest+"/") {
		return command
	}
	command = fmt.Sprintf("LEGION_KEPT_PROPERTY_SEED=%d %s", r.seed, command)
	if r.steps != keptPropertySteps {
		command = fmt.Sprintf("LEGION_KEPT_PROPERTY_STEPS=%d %s", r.steps, command)
	}
	return command
}

func keptRunPattern(name string) string {
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	return strings.Join(parts, "/")
}
