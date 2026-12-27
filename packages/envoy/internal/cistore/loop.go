package cistore

import (
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

type Publisher interface {
	Publish(contracts.Envelope) error
}

type SummaryObserver interface {
	SummaryScheduled(key string, revision uint64, reason string)
	SummaryPassEnded()
}

func StartSummaryLoop(ctx context.Context, store *Store, pub Publisher, debounce, tick time.Duration, held *metrics.Gauge, logger *logging.Logger) <-chan struct{} {
	if tick <= 0 {
		panic("cistore: non-positive tick for StartSummaryLoop")
	}
	wake := store.attachSummary()
	go store.keepExpiry(ctx)
	clk := store.clock
	start := clk.Now()
	z := newSummarizer(store, debounce)
	z.observer = store.summaryObserver
	backlog := &backlogHeld{gauge: held}
	done := make(chan struct{})
	go func() {
		defer close(done)
		armed := int64(1)
		timer := clk.NewTimer(tick)
		arm := func(k int64) {
			armed = k
			timer.ResetAt(start.Add(time.Duration(k) * tick))
		}
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				store.detachSummary()
				return
			case <-wake:
				if k := int64(clk.Now().Sub(start)/tick) + 1; armed == 0 || k < armed {
					arm(k)
				}
			case <-timer.C():
				now := clk.Now()
				passed := max(armed, int64(now.Sub(start)/tick))
				armed = 0
				count, next, ok := z.pass(ctx, pub, logger, now.UnixMilli())
				backlog.observe(count, logger)
				if ok {
					arm(max(passed+1, gridIndexAtOrAfter(clk.Now(), start, tick, next)))
				}
				if z.observer != nil {
					z.observer.SummaryPassEnded()
				}
			}
		}
	}()
	return done
}

const (
	expiryRetry = 30 * time.Second
	expirySweep = time.Hour
)

func (s *Store) keepExpiry(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if err := s.learnMaxAge(); err != nil {
			if s.maxAge.Load() == 0 {
				s.logger.Warn("cistore did not read the CI bucket's MaxAge; it drops no expired row until a read answers",
					slog.String("error", err.Error()))
			} else {
				s.logger.Warn("cistore did not read the CI bucket's MaxAge again; it keeps the MaxAge it read before",
					slog.Int64("max_age_ms", s.maxAge.Load()), slog.String("error", err.Error()))
			}
		}
		if s.maxAge.Load() == 0 {
			timer.Reset(expiryRetry)
			continue
		}
		s.sweepExpired()
		timer.Reset(expirySweep)
	}
}

func gridIndexAtOrAfter(now, start time.Time, tick time.Duration, at int64) int64 {
	since := now.Add(time.Duration(at-now.UnixMilli()) * time.Millisecond).Sub(start)
	k := int64(since / tick)
	if time.Duration(k)*tick < since {
		k++
	}
	return k
}

type backlogHeld struct {
	gauge  *metrics.Gauge
	logged bool
}

func (b *backlogHeld) observe(held int, logger *logging.Logger) {
	b.gauge.Set(int64(held))
	if held > 0 && !b.logged {
		b.logged = true
		logger.Info("checks held back a head-gated listener's unsettled records, at least", slog.Int("records", held))
	}
}

func claimFresh(r cachedRecord, now int64, debounce time.Duration) bool {
	return r.Claim != nil &&
		r.Claim.Generation == r.Generation &&
		r.Claim.ClaimedAt >= now-claimWindow(r.Claim, debounce).Milliseconds()
}

const heldAfter = 10 * time.Minute

func heldLineAt(r cachedRecord) int64 {
	return r.LastEventAt + heldAfter.Milliseconds()
}

type verdict int

const (
	verdictIdle verdict = iota
	verdictWait
	verdictHeld
	verdictStuck
	verdictAttempt
)

type scheduleReason uint8

const (
	reasonIdle scheduleReason = iota
	reasonRetry
	reasonNotReady
	reasonDebounce
	reasonHeld
	reasonStuck
	reasonClaim
	reasonVerify
	reasonAttempt
)

func (r scheduleReason) verdict() verdict {
	switch r {
	case reasonIdle:
		return verdictIdle
	case reasonRetry, reasonNotReady, reasonDebounce, reasonClaim, reasonVerify:
		return verdictWait
	case reasonHeld:
		return verdictHeld
	case reasonStuck:
		return verdictStuck
	case reasonAttempt:
		return verdictAttempt
	default:
		panic("cistore: unknown scheduling reason")
	}
}

func (r scheduleReason) String() string {
	switch r {
	case reasonIdle:
		return "idle"
	case reasonRetry:
		return "retry"
	case reasonNotReady:
		return "not-ready"
	case reasonDebounce:
		return "debounce"
	case reasonHeld:
		return "held"
	case reasonStuck:
		return "stuck"
	case reasonClaim:
		return "claim"
	case reasonVerify:
		return "verify"
	case reasonAttempt:
		return "attempt"
	}
	return "unknown"
}

func schedule(st cachedRecord, now int64, debounce time.Duration) (scheduleReason, int64) {
	if st.SettledEmitted && !st.owesCensus {
		return reasonIdle, 0
	}
	if verifyStopped(st, now) {
		if st.VerifyRetryAt == 0 {
			return reasonIdle, 0
		}
		return reasonRetry, st.VerifyRetryAt
	}
	if !st.ready || st.SettledEmitted {
		if at := heldLineAt(st); now < at {
			return reasonNotReady, at
		}
		return reasonStuck, 0
	}
	if d := st.LastEventAt + debounce.Milliseconds(); now < d {
		return reasonDebounce, d
	}
	if legacyBacklog(st, now, debounce) {
		return reasonHeld, 0
	}
	if claimFresh(st, now, debounce) {
		at := st.Claim.ClaimedAt + claimWindow(st.Claim, debounce).Milliseconds() + 1
		if g := st.LastEventAt + (debounce + handoverGrace).Milliseconds(); st.Schema == 0 && g < at {
			at = g
		}
		if st.Claim.Verify {
			return reasonVerify, at
		}
		return reasonClaim, at
	}
	return reasonAttempt, 0
}

type queueEntry struct {
	at  int64
	key string
}

type deadlineQueue struct {
	entries []queueEntry
	index   map[string]int
}

func (q *deadlineQueue) Len() int { return len(q.entries) }

func (q *deadlineQueue) Less(i, j int) bool {
	a, b := q.entries[i], q.entries[j]
	return a.at < b.at || a.at == b.at && a.key < b.key
}

func (q *deadlineQueue) Swap(i, j int) {
	q.entries[i], q.entries[j] = q.entries[j], q.entries[i]
	q.index[q.entries[i].key] = i
	q.index[q.entries[j].key] = j
}

func (q *deadlineQueue) Push(x any) {
	entry := x.(queueEntry)
	q.index[entry.key] = len(q.entries)
	q.entries = append(q.entries, entry)
}

func (q *deadlineQueue) Pop() any {
	last := len(q.entries) - 1
	entry := q.entries[last]
	q.entries[last] = queueEntry{}
	q.entries = q.entries[:last]
	delete(q.index, entry.key)
	return entry
}

func (q *deadlineQueue) set(key string, at int64) {
	if i, ok := q.index[key]; ok {
		q.entries[i].at = at
		heap.Fix(q, i)
		return
	}
	heap.Push(q, queueEntry{at: at, key: key})
}

func (q *deadlineQueue) dueBefore(key string, at int64) bool {
	i, queued := q.index[key]
	return queued && q.entries[i].at < at
}

func (q *deadlineQueue) remove(key string) {
	if i, ok := q.index[key]; ok {
		heap.Remove(q, i)
	}
}

type summarizer struct {
	store    *Store
	debounce time.Duration
	observer SummaryObserver

	mu         sync.Mutex
	queue      deadlineQueue
	held       map[string]struct{}
	heldLogged map[string]heldMark
	owed       []owedLine
	verifying  map[string]verifyWait
	reads      map[string]readAsk
	owedReads  []owedRead
}

type heldMark struct {
	snapshot                    [sha256.Size]byte
	overflowed, legacy, claimed bool
}

type owedLine struct {
	key  string
	row  cachedRecord
	mark heldMark
}

func newSummarizer(store *Store, debounce time.Duration) *summarizer {
	return &summarizer{
		store:      store,
		debounce:   debounce,
		queue:      deadlineQueue{index: map[string]int{}},
		held:       map[string]struct{}{},
		heldLogged: map[string]heldMark{},
		verifying:  map[string]verifyWait{},
		reads:      map[string]readAsk{},
	}
}

func (z *summarizer) pass(ctx context.Context, pub Publisher, logger *logging.Logger, now int64) (held int, next int64, ok bool) {
	z.mu.Lock()
	keys, reset, loaded := z.store.takeChanges()
	if !loaded {
		defer z.mu.Unlock()
		return len(z.held), now, true
	}
	if reset {
		z.queue = deadlineQueue{index: map[string]int{}}
		z.held = map[string]struct{}{}
		z.heldLogged = map[string]heldMark{}
		z.verifying = map[string]verifyWait{}
		z.reads = map[string]readAsk{}
	}
	var waits []string
	for key, wait := range z.verifying {
		if _, changed := keys[key]; changed || wait.due(now) {
			waits = append(waits, key)
		}
	}
	var batch []string
	review := map[string]cachedRecord{}
	reviews := func(key string) {
		if row, cached := z.store.cached(key); cached {
			review[key] = row
		}
	}
	for key := range keys {
		if _, attempt := z.fileLocked(key, now); attempt {
			batch = append(batch, key)
		}
		reviews(key)
	}
	for z.queue.Len() > 0 && z.queue.entries[0].at <= now {
		key := heap.Pop(&z.queue).(queueEntry).key
		batch = append(batch, key)
		reviews(key)
	}
	z.mu.Unlock()

	sort.Strings(waits)
	for _, key := range waits {
		if wait, waiting := z.waitOf(key); waiting {
			z.checkVerify(ctx, pub, logger, key, wait, now)
		}
	}

	var unread []string
	for _, key := range slices.Sorted(maps.Keys(review)) {
		if err := z.store.reviewHead(key, review[key]); err != nil {
			unread = append(unread, key)
			logger.Warn("checks head's other records unread", slog.String("error", err.Error()), slog.String("sha", review[key].SHA))
		}
	}

	sort.Strings(batch)
	for _, key := range batch {
		z.mu.Lock()
		st, attempt := z.fileLocked(key, now)
		z.mu.Unlock()
		if !attempt {
			continue
		}
		waits, owesCount, err := z.store.headWaits(key, st)
		if err != nil {
			logger.Warn("checks head's other records unread", slog.String("error", err.Error()), slog.String("sha", st.SHA))
		} else if !waits {
			z.settle(ctx, pub, logger, key, st, now)
		}
		z.mu.Lock()
		delete(z.held, key)
		switch at := heldLineAt(st); {
		case !waits:
			z.queue.set(key, now)
		case now < at:
			z.queue.set(key, at)
		default:
			z.oweHeldLocked(key, st)
			z.queue.set(key, now+heldAfter.Milliseconds())
			st.owesCount = owesCount && st.webhook
			if st.owesCensus || st.owesCount {
				z.oweReadLocked(key, st, now)
			}
		}
		z.mu.Unlock()
	}
	z.mu.Lock()
	for _, key := range unread {
		if at := now + readAskRetry.Milliseconds(); !z.queue.dueBefore(key, at) {
			z.queue.set(key, at)
		}
	}
	z.mu.Unlock()

	z.logOwed(logger)
	z.askOwedReads(ctx, logger, now)
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.queue.Len() > 0 {
		next, ok = z.queue.entries[0].at, true
	}
	for _, wait := range z.verifying {
		if at := wait.dueAt(); !ok || at < next {
			next, ok = at, true
		}
	}
	return len(z.held), next, ok
}

func (z *summarizer) fileLocked(key string, now int64) (cachedRecord, bool) {
	z.queue.remove(key)
	delete(z.held, key)
	st, cached := z.store.cached(key)
	if !cached {
		delete(z.heldLogged, key)
		delete(z.reads, key)
		return cachedRecord{}, false
	}
	reason, at := schedule(st, now, z.debounce)
	if z.observer != nil {
		z.observer.SummaryScheduled(key, st.Revision, reason.String())
	}
	switch reason.verdict() {
	case verdictIdle:
		delete(z.heldLogged, key)
		delete(z.reads, key)
	case verdictWait:
		z.queue.set(key, at)
	case verdictStuck:
		if !st.SettledEmitted {
			z.oweHeldLocked(key, st)
		}
		z.oweReadLocked(key, st, now)
	case verdictHeld:
		z.held[key] = struct{}{}
		if at := heldLineAt(st); now < at {
			z.queue.set(key, at)
		} else {
			z.oweHeldLocked(key, st)
		}
	case verdictAttempt:
		return st, true
	}
	return cachedRecord{}, false
}

const heldRunningNamed = 20

func (z *summarizer) oweHeldLocked(key string, r cachedRecord) {
	mark := heldMark{snapshot: r.snapshot, overflowed: r.Overflowed, legacy: r.Schema == 0, claimed: r.Claim != nil}
	if z.heldLogged[key] == mark {
		return
	}
	z.heldLogged[key] = mark
	z.owed = append(z.owed, owedLine{key: key, row: r, mark: mark})
}

func (z *summarizer) logOwed(logger *logging.Logger) {
	z.mu.Lock()
	owed := z.owed
	z.owed = nil
	z.mu.Unlock()
	for _, line := range owed {
		st, err := z.store.storedAt(line.key, line.row.Revision)
		if err == nil {
			if report, shared, err := z.store.headReport(line.key, st); err == nil && shared {
				st = report.state
			}
			logHeld(logger, line, st, z.store.verdictApp)
			continue
		}
		if errors.Is(err, nats.ErrKeyNotFound) {
			z.mu.Lock()
			if z.heldLogged[line.key] == line.mark {
				delete(z.heldLogged, line.key)
			}
			z.mu.Unlock()
			continue
		}
		logger.Warn("checks held a head", append(line.headFields(), slog.String("record_unread", err.Error()))...)
	}
}

func (line owedLine) headFields() []slog.Attr {
	return []slog.Attr{
		slog.String("owner", line.row.Owner),
		slog.String("repo", line.row.Repo),
		slog.String("number", line.row.Number),
		slog.String("sha", line.row.SHA),
		slog.Uint64("generation", line.row.Generation),
		slog.Bool("overflowed", line.row.Overflowed),
		slog.Bool("legacy", line.mark.legacy),
		slog.Bool("claimed", line.mark.claimed),
	}
}

func logHeld(logger *logging.Logger, line owedLine, st State, verdictApp string) {
	running := make([]string, 0)
	runs := observedRuns(st, currentRuns(st))
	for _, check := range runs {
		switch classify(check.Check) {
		case catRunning, catQueued:
			running = append(running, check.Name+":"+check.Status)
		}
	}
	sort.Strings(running)
	runningCount := len(running)
	if runningCount > heldRunningNamed {
		running = running[:heldRunningNamed]
	}
	suiteIDs := make([]string, 0, len(st.Suites))
	for id, suite := range st.Suites {
		if suiteHolds(suite) {
			suiteIDs = append(suiteIDs, id)
		}
	}
	sort.Strings(suiteIDs)
	suites := make([]string, len(suiteIDs))
	for i, id := range suiteIDs {
		suite := st.Suites[id]
		suites[i] = fmt.Sprintf("%s app=%s status=%s", id, suite.AppID, suite.Status)
		if suite.Conclusion != "" {
			suites[i] += " conclusion=" + suite.Conclusion
		}
	}
	everyCheckFinished := len(st.Checks) > 0 && runningCount == 0
	level := slog.LevelInfo
	if everyCheckFinished {
		level = slog.LevelWarn
	}
	gaps := membershipGaps(st, verdictApp)
	held := make([]string, len(gaps))
	for i, gap := range gaps {
		held[i] = gap.suite + " " + string(gap.reason)
	}
	logger.LogEvent(level, "checks held a head", append(line.headFields(),
		slog.Int("checks", len(st.Checks)),
		slog.Bool("every_check_finished", everyCheckFinished),
		slog.Any("running", running),
		slog.Int("running_count", runningCount),
		slog.Any("suites", suites),
		slog.Any("held", held),
		slog.Bool("no_run_id", !hasCheckRunID(runs)),
	)...)
}

func (z *summarizer) settle(ctx context.Context, pub Publisher, logger *logging.Logger, key string, cached cachedRecord, now int64) {
	store, debounce := z.store, z.debounce
	hash := cached.Hash()
	if cached.Claim != nil {
		staleBefore := now - claimWindow(cached.Claim, debounce).Milliseconds()
		if store.verify && cached.Claim.Verify && cached.Claim.ID != "" && cached.Claim.Generation == cached.Generation && cached.Claim.Hash == hash {
			state, taken, err := store.TakeOverClaim(key, cached.Generation, hash, staleBefore, now, debounce)
			if err != nil {
				logger.Warn("checks claim takeover failed", slog.String("error", err.Error()), slog.String("sha", cached.SHA))
				return
			}
			if taken {
				z.ask(ctx, logger, key, state.head(), now, waitFor(state, now))
			}
			return
		}
		claimGeneration := cached.Claim.Generation
		reclaimed, err := store.ReclaimSettlement(key, claimGeneration, staleBefore)
		if err != nil {
			logger.Warn("checks reclaim failed", slog.String("error", err.Error()), slog.String("sha", cached.SHA))
			return
		}
		if !reclaimed {
			return
		}
	}

	state, claimed, err := store.ClaimSettlement(key, hash, cached.Generation, now, debounce)
	if err != nil {
		logger.Warn("checks claim failed", slog.String("error", err.Error()), slog.String("sha", cached.SHA))
		return
	}
	if !claimed {
		return
	}
	if state.Claim.Verify {
		z.ask(ctx, logger, key, state.head(), now, waitFor(state, now))
		return
	}
	z.publish(pub, logger, key, state.SHA, state.Generation, state.Hash(), state.Claim.ClaimedAt, 0, now)
}

type publishOutcome int

const (
	publishEnded publishOutcome = iota
	publishUnread
	publishRefused
)

func (z *summarizer) publish(pub Publisher, logger *logging.Logger, key, sha string, generation uint64, snapshot string, claimedAt int64, requested uint64, now int64) publishOutcome {
	store := z.store
	var claimID string
	if requested != 0 {
		wait, waiting := z.waitOf(key)
		if !waiting || wait.requested != requested || wait.generation != generation || wait.hash != snapshot || wait.claimID == "" {
			return publishRefused
		}
		claimID = wait.claimID
	}
	state, held, err := store.ClaimStillHeld(key, generation, snapshot, claimID, claimedAt, requested, now, z.debounce)
	if err != nil {
		logger.Warn("checks claim verification failed", slog.String("error", err.Error()), slog.String("sha", sha))
		return publishUnread
	}
	if !held {
		return publishRefused
	}
	report, shared, err := store.headReport(key, state)
	if err != nil {
		logger.Warn("checks head's other records unread", slog.String("error", err.Error()), slog.String("sha", sha))
		return publishUnread
	}
	sum := SummaryOf(state)
	state.Others, state.SettledDigest, state.SettledUnheld = report.others, "", report.unheld
	if shared {
		if report.waits {
			return publishUnread
		}
		sum.reportRuns(report.state, report.view)
		state.RunsWhole = report.runsWhole
		if report.digest != reportAlone(state).digest {
			state.SettledDigest = report.digest
		}
	}
	env, err := envelopeOf(state, sum, contracts.NowMillis())
	if err != nil {
		logger.Error("checks payload failed", slog.String("error", err.Error()))
		return publishEnded
	}
	if err := env.Validate(); err != nil {
		logger.Error("checks invalid envelope", slog.String("error", err.Error()))
		if _, releaseErr := store.ReleaseClaim(key, state.Generation, claimID, claimedAt); releaseErr != nil {
			logger.Warn("checks release failed", slog.String("error", releaseErr.Error()), slog.String("sha", state.SHA))
		}
		return publishEnded
	}
	err = publicationBound(key, env, state)
	if err == nil {
		err = pub.Publish(env)
	}
	if err != nil {
		if errors.Is(err, bus.ErrRefused) {
			logger.Error("checks settlement refused",
				slog.String("error", err.Error()),
				slog.String("topic", env.Topic),
				slog.String("sha", state.SHA),
			)
			if err := store.markOverflowed(key, state.Generation); err != nil {
				logger.Warn("checks overflow not recorded", slog.String("error", err.Error()), slog.String("sha", state.SHA))
			}
			return publishEnded
		}
		logger.Warn("checks publish failed",
			slog.String("error", err.Error()),
			slog.String("topic", env.Topic),
			slog.String("sha", state.SHA),
		)
		if _, releaseErr := store.ReleaseClaim(key, state.Generation, claimID, claimedAt); releaseErr != nil {
			logger.Warn("checks release failed", slog.String("error", releaseErr.Error()), slog.String("sha", state.SHA))
		}
		return publishEnded
	}
	logger.Info("checks settlement published",
		slog.String("owner", state.Owner),
		slog.String("repo", state.Repo),
		slog.String("number", state.Number),
		slog.String("sha", state.SHA),
		slog.Uint64("generation", state.Generation),
		slog.String("snapshot", snapshot),
		slog.Bool("superseded", state.EmittedCount > 0),
		slog.Uint64("verify_request", requested),
	)
	marked, err := store.MarkSettled(key, state)
	if errors.Is(err, bus.ErrTooLarge) {
		logger.Error("checks head stopped: its record has no room for its settlement", slog.String("sha", state.SHA), slog.String("error", err.Error()))
		return publishEnded
	}
	if err != nil {
		logger.Warn("checks mark-settled failed", slog.String("error", err.Error()), slog.String("sha", state.SHA))
		return publishEnded
	}
	if !marked {
		logger.Warn("checks settlement not marked",
			slog.String("owner", state.Owner),
			slog.String("repo", state.Repo),
			slog.String("number", state.Number),
			slog.String("sha", state.SHA),
			slog.Uint64("generation", state.Generation),
		)
	}
	return publishEnded
}

func settlementEnvelope(state State, issuedAt int64) (contracts.Envelope, error) {
	return envelopeOf(state, SummaryOf(state), issuedAt)
}

func envelopeOf(state State, sum Summary, issuedAt int64) (contracts.Envelope, error) {
	payload, err := json.Marshal(sum)
	if err != nil {
		return contracts.Envelope{}, err
	}
	return contracts.Envelope{
		EventID:       id.New(),
		Source:        "github",
		SourceEventID: id.New(),
		Topic:         contracts.GithubSubject(state.Owner, state.Repo, "pr."+state.Number+".checks"),
		DedupeKey: fmt.Sprintf(
			"github.checks.%s/%s.pr.%s.%s.g%d",
			state.Owner,
			state.Repo,
			state.Number,
			state.SHA,
			state.Generation,
		),
		IssuedAt:       issuedAt,
		PayloadSummary: settledPayloadSummary(sum),
		Payload:        string(payload),
		TraceID:        id.New(),
	}, nil
}

func settledPayloadSummary(sum Summary) string {
	summary := fmt.Sprintf("checks settled on %s#%s @ %s: ", sum.Repo, sum.Number, sha7(sum.SHA))
	counts := countsOf(sum.CheckRunDetails)
	if counts == nil {
		summary += "check-run result unknown"
	} else {
		failing := map[string][]string{}
		for _, detail := range sum.CheckRunDetails {
			if detail.Group == catFailed.name() {
				failing[detail.Disposition] = append(failing[detail.Disposition], detail.Name)
			}
		}
		if counts.Unresolved > 0 {
			summary += fmt.Sprintf("incomplete, %d unresolved", counts.Unresolved)
			if names := failing[dispositionUnresolved]; len(names) > 0 {
				summary += " (observed failing: " + strings.Join(names, ", ") + ")"
			}
			summary += "; "
		}
		summary += fmt.Sprintf("%d passed, %d failed, %d cancelled, %d skipped", counts.Passed, counts.Failed, counts.Cancelled, counts.Skipped)
		if names := failing[dispositionCurrent]; len(names) > 0 {
			summary += "; failing: " + strings.Join(names, ", ")
		}
	}
	if len(sum.Statuses) > 0 {
		var failing []string
		for _, status := range sum.Statuses {
			if statusFailed(status.State) {
				failing = append(failing, status.Context)
			}
		}
		summary += fmt.Sprintf("; statuses: %d passed, %d failed", len(sum.Statuses)-len(failing), len(failing))
		if len(failing) > 0 {
			summary += "; failing statuses: " + strings.Join(failing, ", ")
		}
	}
	if sum.SupersededSettlement == "true" {
		summary += " (re-settled)"
	}
	return contracts.OneLineSummary(summary)
}

func sha7(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
