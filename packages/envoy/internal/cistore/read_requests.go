package cistore

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	readKeyPrefix   = "read"
	readRequestKeys = readKeyPrefix + ".*.*.*.*"

	readAskMax   = 6 * time.Hour
	readAskRetry = time.Minute

	// readGrace is how long a check run may stay open after GitHub completed the workflow run
	// attempt it belongs to before the listener asks a read: GitHub sends each job's end apart from
	// the run's, and in a week of 99,504 completed attempts the newest job end came more than 2
	// minutes after the run's end in 34.
	readGrace = 2 * time.Minute
	// readBackstop is how long after an attempt started the listener first asks a read of a
	// record whose every open item belongs to an attempt GitHub has not completed: GitHub then
	// sent no end of the attempt at all, or the attempt still runs. 3.65% of a week's attempts of
	// legion's CI ran longer.
	readBackstop = 2 * time.Hour
	// rerunAskFor is how long after a short re-run's last event the listener still asks a read of
	// it (readRerun), so that a restart does not ask for every old re-run.
	rerunAskFor = 6 * time.Hour
)

// readReason is the rule that set when the listener first asks a read of a held record
// (readPlan).
type readReason uint8

const (
	// readHeld: some item the record waits on is not covered, so the first ask comes at the held
	// line, 10 minutes after the record's last event.
	readHeld readReason = iota
	// readBackstop: every item is covered and no attempt of theirs completed.
	readBackstopped
	// readRunEnded: an attempt of a covered item completed while the item is still open.
	readRunEnded
	// readSuiteShort: a completed GitHub Actions suite counts more check runs than the record holds
	// (heldSuiteShort), as when GitHub never sent a job's check_run deliveries. Its plan asks one
	// read of each attempt, readGrace after that attempt's run ended (readAsk.next).
	readSuiteShort
	// readRerun: a re-run whose only holds are short suites, as one that keeps jobs of the attempt
	// before (cachedRecord.rerun), asks once the debounce has passed since its last event and then
	// on the doubling wait, until rerunAskFor after that event.
	readRerun
)

var readReasons = [...]string{readHeld: "held", readBackstopped: "backstop", readRunEnded: "run_ended", readSuiteShort: "suite_short", readRerun: "rerun"}

// readNever is the time of the next ask of a plan that asks no more (readAsk.next).
const readNever = math.MaxInt64

func (r readReason) String() string { return readReasons[r] }

// The results NewReadAsks counts a read ask by: the request written, a request already pending,
// or the write failed (it is tried again a minute later).
const (
	readAskWritten = "written"
	readAskPending = "pending"
	readAskFailed  = "failed"
)

// ReadAsksMetric names the counter NewReadAsks registers.
const ReadAsksMetric = "envoy_ci_read_asks_total"

// NewReadAsks registers on met the counter WithReadAsks takes.
func NewReadAsks(met *metrics.Registry) *metrics.FixedCounter {
	return met.NewFixedCounter(ReadAsksMetric,
		"Read requests the CI summary loop asked Dispatch for, by the rule that set the ask's time (held: 10 minutes after the record's last event; backstop: 2 hours after the start of the attempt of each open check; run_ended: 2 minutes after GitHub completed an attempt whose check is still open; suite_short: one read of the newest attempt of a completed Actions suite that counts more check runs than the record holds, 2 minutes after that attempt's run ended; rerun: a re-run whose only holds are short suites, at once and then on the doubling wait for 6 hours after its last event) and by result: written, pending (a request asked at or after the plan's latest due already waits) or failed",
		metrics.Label{Name: "reason", Values: readReasons[:]},
		metrics.Label{Name: "result", Values: []string{readAskWritten, readAskPending, readAskFailed}})
}

// readDue is one time from which the read plan of a held record asks Dispatch for a read, with
// the rule that set it, and for a short suite's due (readSuiteShort) the suite's attempt that it
// reads once (readAsk.spent).
type readDue struct {
	at   int64
	why  readReason
	once suiteAttempt
}

// readPlan answers the times from which the listener asks Dispatch to read a record that waits on
// an end, earliest first, each with the rule that set it. An item the record waits on, a queued or
// running check run or a suite that holds it, is covered where it is GitHub Actions', the record
// holds its suite's facts, and its attempt is one of them with a start: the attempt the record
// placed it in (placedAttempt), else its suite's newest (newestAttempt). A covered item is due
// readGrace after its attempt completed or, before that, readBackstop after the attempt started.
// The attempt numbers must match, so an earlier attempt's completion says nothing of a re-run's
// checks, and a check run that started before its attempt did or after it completed belongs to
// another attempt and is not covered. The plan keeps each run end's due, since each is news a read
// must follow, and the earliest backstop alone: the asks after it double anyway, and two attempts
// that started minutes apart would ask twice minutes apart. Where any item is not covered the plan
// is nil: the first ask comes at the held line (readHeld).
func readPlan(st State) []readDue {
	var (
		dues   []readDue
		newest map[string]int
	)
	cover := func(appID, suiteID string, placed int, startedAt string) bool {
		facts := st.SuiteFacts[suiteID]
		if appID != contracts.GithubActionsAppID || !facts.Known() {
			return false
		}
		n := placed
		if n == 0 {
			var seen bool
			if n, seen = newest[suiteID]; !seen {
				if newest == nil {
					newest = map[string]int{}
				}
				n = newestAttempt(st, suiteID)
				newest[suiteID] = n
			}
		}
		due, ok := attemptDue(facts, n, startedAt)
		if ok {
			dues = append(dues, due)
		}
		return ok
	}
	for _, check := range st.Checks {
		switch classify(check) {
		case catRunning, catQueued:
			if !cover(check.AppID, check.SuiteID, placedAttempt(st, check), check.StartedAt) {
				return nil
			}
		}
	}
	for id, suite := range st.Suites {
		if suiteHolds(suite) && !cover(suite.AppID, id, 0, "") {
			return nil
		}
	}
	return orderedPlan(dues)
}

// orderedPlan sorts dues, earliest first and a run end before a backstop at one time, and keeps
// each due but an exact copy and the earliest backstop alone (readPlan). Two dues of one time for
// different rules both stay, as a short suite's and a missing suite's whose runs ended together:
// the asks a read at that time leaves owed differ by rule (readAsk.next), so a read that leaves
// both gaps still owes the missing suite its asks after it.
func orderedPlan(dues []readDue) []readDue {
	slices.SortFunc(dues, func(a, b readDue) int {
		return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(b.why, a.why),
			strings.Compare(a.once.SuiteID, b.once.SuiteID), cmp.Compare(a.once.Attempt, b.once.Attempt))
	})
	dues = slices.Compact(dues)
	backstops := 0
	return slices.DeleteFunc(dues, func(due readDue) bool {
		if due.why != readBackstopped {
			return false
		}
		backstops++
		return backstops > 1
	})
}

// suiteEndPlan answers the read plan of a record whose check runs all finished but that a suite
// holds back for its completion: a GitHub Actions suite of its runs the record holds no completion
// of (heldSuiteMissing), or one whose completion is of an earlier attempt (heldSuiteRunning), as
// when GitHub never sent the check_suite completed delivery. A read of the head writes the suite
// GitHub holds. Such a suite is due readGrace after its newest attempt completed where the record
// knows that end; else readBackstop after that attempt started, or, where the record knows no start
// of it, after the earliest start of the suite's check runs, or after the record's last event. A
// completed suite that counts more check runs than the record holds of it (heldSuiteShort), as when
// GitHub never sent a job's check_run deliveries, is due once for its newest attempt
// (readSuiteShort), readGrace after its run ended: its attempt's completion where the record knows
// it, else the suite's own completion. A read of the head writes the runs GitHub lists, so the
// record holds the missing job and can settle and ask Dispatch to verify the settlement. nil where
// no suite is due so.
func suiteEndPlan(st State, verdictApp string) []readDue {
	var dues []readDue
	for _, gap := range suiteGaps(st, verdictApp) {
		switch gap.reason {
		case heldSuiteMissing, heldSuiteRunning:
		case heldSuiteShort:
			if st.Suites[gap.suite].AppID == contracts.GithubActionsAppID {
				dues = append(dues, readDue{
					at:   suiteEnded(st, gap.suite).Add(readGrace).UnixMilli(),
					why:  readSuiteShort,
					once: suiteAttempt{SuiteID: gap.suite, Attempt: newestAttempt(st, gap.suite)},
				})
			}
			continue
		default:
			continue
		}
		if due, ok := attemptDue(st.SuiteFacts[gap.suite], newestAttempt(st, gap.suite), ""); ok {
			dues = append(dues, due)
			continue
		}
		started := time.UnixMilli(st.LastEventAt)
		for run := range st.eachRun() {
			if at, ok := readTime(run.StartedAt); ok && run.SuiteID == gap.suite && at.Before(started) {
				started = at
			}
		}
		dues = append(dues, readDue{at: started.Add(readBackstop).UnixMilli(), why: readBackstopped})
	}
	if len(dues) == 0 {
		return nil
	}
	return orderedPlan(dues)
}

// suiteEnded answers when the run of a completed suite ended: its newest attempt's completion where
// the record knows it, else the suite's completion as the record holds it, else the record's last
// event.
func suiteEnded(st State, suiteID string) time.Time {
	n := newestAttempt(st, suiteID)
	for _, attempt := range st.SuiteFacts[suiteID].Attempts {
		if completed, ok := readTime(attempt.CompletedAt); ok && attempt.Number == n {
			return completed
		}
	}
	if at, ok := readTime(st.Suites[suiteID].ObservedAt); ok {
		return at
	}
	return time.UnixMilli(st.LastEventAt)
}

func attemptDue(facts SuiteFacts, n int, checkStartedAt string) (readDue, bool) {
	for _, attempt := range facts.Attempts {
		if attempt.Number != n {
			continue
		}
		started, ok := readTime(attempt.StartedAt)
		if !ok {
			return readDue{}, false
		}
		completed, ended := readTime(attempt.CompletedAt)
		if checkAt, known := readTime(checkStartedAt); known && (checkAt.Before(started) || ended && checkAt.After(completed)) {
			return readDue{}, false
		}
		if ended {
			return readDue{at: completed.Add(readGrace).UnixMilli(), why: readRunEnded}, true
		}
		return readDue{at: started.Add(readBackstop).UnixMilli(), why: readBackstopped}, true
	}
	return readDue{}, false
}

// owedAt answers the rule of the plan's ask at t, that of the first due of the latest time of its
// dues at or before t, and the time of the latest due at or before t that the asks have not spent:
// the due a read must start at or after to serve (Store.requestRead), 0 where none is.
func (a readAsk) owedAt(t int64) (readReason, int64) {
	why, latest, owed := a.dues[0].why, a.dues[0].at, int64(0)
	for _, due := range a.dues {
		if due.at > t {
			break
		}
		if due.at != latest {
			why, latest = due.why, due.at
		}
		if !a.spentDue(due) {
			owed = due.at
		}
	}
	return why, owed
}

// suiteAttempt names one attempt of a GitHub Actions suite's workflow run.
type suiteAttempt struct {
	SuiteID string
	Attempt int
}

func readKey(owner, repo, number, sha string) string {
	return readKeyPrefix + "." + Key(owner, repo, number, sha)
}

func isRequestKey(key string) bool {
	if strings.Count(key, ".") != 4 {
		return false
	}
	return strings.HasPrefix(key, verifyKeyPrefix+".") || strings.HasPrefix(key, readKeyPrefix+".")
}

func readAskAfter(asks int) time.Duration {
	wait := heldAfter
	for i := 0; i < asks && wait < readAskMax; i++ {
		wait *= 2
	}
	return min(wait, readAskMax)
}

// readRequest is a read request in the bucket. AskedAt is the listener's time in milliseconds of the
// pass that asked it (askOwedReads), which tells what due a read of it serves (Store.requestRead); a
// request an earlier release wrote carries none.
type readRequest struct {
	Kind    string `json:"kind"`
	Owner   string `json:"owner"`
	Repo    string `json:"repo"`
	Number  string `json:"number"`
	SHA     string `json:"sha"`
	AskedAt int64  `json:"asked_at,omitempty"`
}

// readRequestWrites bounds the writes requestRead tries where another write of the key lands
// between its look at the key and its own write.
const readRequestWrites = 3

// requestRead asks Dispatch to read head, asked at now, and reports whether it wrote the request.
// A request in the bucket asked at or after owed stands for this one: Dispatch reads it only after
// it was written, so its read starts at or after owed. Any other request, asked before owed or by
// an earlier release, is written again: Dispatch may be reading it from before owed, and its answer
// of it (DoneReading, at that request's revision) then leaves this one for its next listing to read.
// owed 0 lets any request in the bucket stand.
func (s *Store) requestRead(ctx context.Context, head contracts.CIHead, owed, now int64) (bool, error) {
	buf, err := json.Marshal(readRequest{Kind: readKeyPrefix, Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA, AskedAt: now})
	if err != nil {
		return false, err
	}
	kv := s.kv()
	key := readKey(head.Owner, head.Repo, head.Number, head.SHA)
	for range readRequestWrites {
		_, err = kvCall(ctx, s.logger, s.nextRewatch(), func() (uint64, error) { return kv.CreateWithin(ctx, key, buf) })
		if !bus.IsCASConflict(err) {
			return err == nil, err
		}
		entry, err := kvCall(ctx, s.logger, s.nextRewatch(), func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, key) })
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		var pending readRequest
		_ = json.Unmarshal(entry.Value(), &pending) // a value that does not decode was asked at no time
		if pending.AskedAt >= owed {
			return false, nil
		}
		_, err = kvCall(ctx, s.logger, s.nextRewatch(), func() (uint64, error) { return kv.UpdateWithin(ctx, key, buf, entry.Revision()) })
		if !bus.IsCASConflict(err) {
			return err == nil, err
		}
	}
	return false, fmt.Errorf("cistore: the read request %s changed under each of %d writes", key, readRequestWrites)
}

func (w *Writer) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	ctx, cancel := clock.WithShownTimeout(w.store.clock, ctx, RecordWait)
	defer cancel()
	_, entries, err := w.store.kv().HeldEntries(ctx, readRequestKeys)
	if err != nil {
		return nil, fmt.Errorf("cistore: list the read requests: %w", err)
	}
	slices.SortFunc(entries, func(a, b nats.KeyValueEntry) int { return cmp.Compare(a.Revision(), b.Revision()) })
	var requests []contracts.CIReadRequest
	for _, entry := range entries {
		var request readRequest
		if err := json.Unmarshal(entry.Value(), &request); err != nil ||
			entry.Key() != readKey(request.Owner, request.Repo, request.Number, request.SHA) {
			continue
		}
		requests = append(requests, contracts.CIReadRequest{
			Head:     contracts.CIHead{Owner: request.Owner, Repo: request.Repo, Number: request.Number, SHA: request.SHA},
			Revision: entry.Revision(),
			Created:  entry.Created(),
		})
	}
	return requests, nil
}

func (w *Writer) DoneReading(ctx context.Context, head contracts.CIHead, revision uint64) error {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := w.store.kv()
	key := readKey(head.Owner, head.Repo, head.Number, head.SHA)
	_, err := kvCall(ctx, w.store.logger, w.store.nextRewatch(), func() (struct{}, error) {
		return struct{}{}, kv.DeleteWithin(ctx, key, jetstream.LastRevision(revision))
	})
	if err == nil || bus.IsCASConflict(err) || errors.Is(err, nats.ErrKeyNotFound) {
		return nil
	}
	return err
}

// readAsk is where the asks of one held record stand. On today's schedule (dues nil) the record
// asks at once and then after a wait that doubles at each ask, and the count starts again when its
// snapshot changes. A covered record follows its plan (readPlan): it asks at each due of the plan
// and, after an ask, again after the doubling wait or at the next due, whichever comes first, an
// ask at a due starting the doubling over. A snapshot change alone, an event of another check,
// moves none of that, so a head whose other checks keep changing asks no more often. spent holds
// each short suite's attempt (readSuiteShort) the record asked at or after the due of: no plan asks
// for that attempt again, wherever a later plan puts its due. A loop that starts again holds none.
type readAsk struct {
	snapshot [sha256.Size]byte
	dues     []readDue
	asks     int
	lastAt   int64
	nextAt   int64
	spent    []suiteAttempt
}

// next answers when a covered record asks after its asks so far: readNever where every due of its
// plan is a short suite's (readSuiteShort) and none it has not spent comes after its last ask, so a
// suite that a read leaves short, as a job GitHub counts and lists no run of would, costs one read of
// each attempt.
func (a readAsk) next() int64 {
	if a.asks == 0 {
		return a.dues[0].at
	}
	due, ok := a.dueAfter(a.lastAt)
	if !ok && !slices.ContainsFunc(a.dues, func(d readDue) bool { return d.why != readSuiteShort }) {
		return readNever
	}
	next := a.lastAt + readAskAfter(a.asks).Milliseconds()
	if ok {
		next = min(next, due.at)
	}
	return next
}

// asked moves a covered record's asks on by one ask at t: the first ask, or one at a due of its plan
// that came after the ask before, starts the doubling over. Each short suite's attempt due at or
// before t is spent.
func (a *readAsk) asked(t int64) {
	if a.asks == 0 || a.dueBetween(a.lastAt, t) {
		a.asks = 1
	} else {
		a.asks++
	}
	for _, due := range a.dues {
		if due.at <= t && due.why == readSuiteShort && !slices.Contains(a.spent, due.once) {
			a.spent = append(slices.Clip(a.spent), due.once)
		}
	}
	a.lastAt = t
	a.nextAt = a.next()
}

// spentDue reports whether due is a short suite's whose attempt the asks have spent.
func (a readAsk) spentDue(due readDue) bool {
	return due.why == readSuiteShort && slices.Contains(a.spent, due.once)
}

// dueAfter answers the first due of the plan after t that the asks have not spent.
func (a readAsk) dueAfter(t int64) (readDue, bool) {
	for _, due := range a.dues {
		if due.at > t && !a.spentDue(due) {
			return due, true
		}
	}
	return readDue{}, false
}

// dueBetween reports whether a due the asks have not spent falls after from and at or before to.
func (a readAsk) dueBetween(from, to int64) bool {
	due, ok := a.dueAfter(from)
	return ok && due.at <= to
}

// owedRead is one ask a pass owes Dispatch (askOwedReads): its head, the ask's count and rule, and
// the due a read must start at or after to serve it (readAsk.owedAt), 0 on today's schedule.
type owedRead struct {
	key  string
	head contracts.CIHead
	asks int
	why  readReason
	owed int64
}

// oweReadLocked asks a read of a held record where its time has come, and answers when it asks
// next, false where it asks no more (readNever) or asks none. A record that waits on an end
// (cachedRecord.waiting) follows its plan where it has one (readPlan, suiteEndPlan), and today's
// schedule where it has none. A covered record the loop holds no asks of, as after the loop starts
// again, asks at its plan's first due, at once where that has passed: the delete marker Dispatch's
// answer leaves (DoneReading) does not show when the read it answered started, and a request still
// pending stands for the ask only where it was asked at or after the latest due
// (Store.requestRead). A re-run whose only holds are short suites (cachedRecord.rerun) asks once
// the debounce has passed since the record's last event and then on the doubling wait, until
// rerunAskFor after that event. Any other record asks none.
func (z *summarizer) oweReadLocked(key string, r cachedRecord, now int64) (int64, bool) {
	ask, held := z.reads[key]
	why := readHeld
	switch {
	case r.waiting && r.readDues != nil:
		switch {
		case !held || ask.dues == nil:
			ask = readAsk{dues: r.readDues, nextAt: r.readDues[0].at}
		case !slices.Equal(ask.dues, r.readDues):
			ask.dues = r.readDues
			ask.nextAt = ask.next()
		}
	case r.waiting:
		if !held || ask.dues != nil || ask.snapshot != r.snapshot {
			ask = readAsk{snapshot: r.snapshot, nextAt: now}
		}
	case false && r.rerun && now < r.LastEventAt+rerunAskFor.Milliseconds():
		why = readRerun
		if !held || ask.dues != nil || ask.snapshot != r.snapshot {
			ask = readAsk{snapshot: r.snapshot, nextAt: r.LastEventAt + z.debounce.Milliseconds()}
		}
	default:
		delete(z.reads, key)
		return 0, false
	}
	if now >= ask.nextAt {
		read := owedRead{key: key, head: r.CIHead, why: why}
		if ask.dues == nil {
			ask.asks++
			ask.nextAt = now + readAskAfter(ask.asks).Milliseconds()
		} else {
			read.why, read.owed = ask.owedAt(now)
			ask.asked(now)
		}
		read.asks = ask.asks
		z.owedReads = append(z.owedReads, read)
	}
	z.reads[key] = ask
	return ask.nextAt, ask.nextAt != readNever
}

func (z *summarizer) askOwedReads(ctx context.Context, logger *logging.Logger, now int64) {
	z.mu.Lock()
	owed := z.owedReads
	z.owedReads = nil
	z.mu.Unlock()
	for _, read := range owed {
		write, cancel := z.store.clock.WithTimeout(ctx, RecordWait)
		written, err := z.store.requestRead(write, read.head, read.owed, now)
		cancel()
		fields := []slog.Attr{
			slog.String("owner", read.head.Owner),
			slog.String("repo", read.head.Repo),
			slog.String("number", read.head.Number),
			slog.String("sha", read.head.SHA),
			slog.Int("asks", read.asks),
			slog.String("reason", read.why.String()),
		}
		if err != nil {
			z.store.readAsks.Inc(read.why.String(), readAskFailed)
			logger.Warn("checks read request not written", append(fields, slog.String("error", err.Error()))...)
			z.mu.Lock()
			if ask, held := z.reads[read.key]; held && ask.asks == read.asks {
				ask.asks--
				ask.nextAt = now + readAskRetry.Milliseconds()
				z.reads[read.key] = ask
				z.queue.set(read.key, ask.nextAt)
			}
			z.mu.Unlock()
			continue
		}
		result := readAskWritten
		if !written {
			result = readAskPending
		}
		z.store.readAsks.Inc(read.why.String(), result)
		logger.Info("checks asked Dispatch to read a held head from GitHub",
			append(fields, slog.Bool("pending", !written), slog.String("next_ask_in", readAskAfter(read.asks).String()))...)
	}
}
