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
	// it (readRerun), so that a restart does not ask for every old re-run. A record whose plan is
	// only short suites' attempts that reads have spent asks on the doubling wait for as long
	// (readAsk.next).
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
	// read of each attempt at its due, readGrace after that attempt's run ended, and then on the
	// doubling wait until rerunAskFor after the record's last event (readAsk.next).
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
// readGrace after its attempt completed or, before that, readBackstop after the attempt started. The
// attempt completed where the workflow_run delivery of its completion says so, or else where the
// suite's check_suite completed delivery is of that attempt (suiteCompletion): GitHub sends the two
// apart, and either shows that the attempt's runs ended. The attempt numbers must match, so an
// earlier attempt's completion says nothing of a re-run's checks, and a check run that started
// before its attempt did or after it completed belongs to another attempt and is not covered. The
// plan keeps each due but exact copies: each run end's, since each is news a read must follow, and
// each attempt's backstop, since a read before it does not serve it. Two attempts that started
// together share one backstop. Where any item is not covered the plan is nil: the first ask comes
// at the held line (readHeld).
func readPlan(st State) []readDue {
	var (
		dues   []readDue
		newest map[string]int
		ends   map[suiteAttempt]string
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
		completedAt := attemptCompletion(facts, n)
		if completedAt == "" {
			attempt := suiteAttempt{SuiteID: suiteID, Attempt: n}
			var seen bool
			if completedAt, seen = ends[attempt]; !seen {
				if ends == nil {
					ends = map[suiteAttempt]string{}
				}
				completedAt = suiteCompletion(st, suiteID, n)
				ends[attempt] = completedAt
			}
		}
		due, ok := attemptDue(facts, n, startedAt, completedAt)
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

// orderedPlan sorts dues, earliest first, and at one time a run end before a backstop and either
// before a short suite's, and keeps each due but an exact copy (readPlan). Two dues of one time for
// different rules both stay, as a short suite's and a missing suite's whose runs ended together:
// the asks a read at that time leaves owed differ by rule (readAsk.next), so a read that leaves both
// gaps still owes the missing suite its asks after it. An ask at that time is counted by the rule
// whose asks go on after it (owedAt).
func orderedPlan(dues []readDue) []readDue {
	rank := func(why readReason) int {
		if why == readSuiteShort {
			return -1
		}
		return int(why)
	}
	slices.SortFunc(dues, func(a, b readDue) int {
		return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(rank(b.why), rank(a.why)),
			strings.Compare(a.once.SuiteID, b.once.SuiteID), cmp.Compare(a.once.Attempt, b.once.Attempt))
	})
	return slices.Compact(dues)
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
		facts, n := st.SuiteFacts[gap.suite], newestAttempt(st, gap.suite)
		if due, ok := attemptDue(facts, n, "", attemptCompletion(facts, n)); ok {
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

// attemptDue answers the due of attempt n of a suite whose facts the record holds, completed at
// completedAt ("" where the record knows no end of it), for a check run that started at
// checkStartedAt ("" for a suite's own due): false where the facts hold no start of the attempt, or
// the check run started outside it.
func attemptDue(facts SuiteFacts, n int, checkStartedAt, completedAt string) (readDue, bool) {
	for _, attempt := range facts.Attempts {
		if attempt.Number != n {
			continue
		}
		started, ok := readTime(attempt.StartedAt)
		if !ok {
			return readDue{}, false
		}
		completed, ended := readTime(completedAt)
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

// attemptCompletion answers the completion of attempt n that the workflow_run deliveries wrote in
// facts, "" where they wrote none.
func attemptCompletion(facts SuiteFacts, n int) string {
	for _, attempt := range facts.Attempts {
		if attempt.Number == n {
			return attempt.CompletedAt
		}
	}
	return ""
}

// suiteCompletion answers when suite suiteID completed in attempt n as its check_suite completed
// delivery says (Suite.ObservedAt), "" where the record holds no completion of the suite or holds one
// of another attempt (completionCurrent).
func suiteCompletion(st State, suiteID string, n int) string {
	suite, held := st.Suites[suiteID]
	if !held || suite.Status != "completed" {
		return ""
	}
	var runs []Check
	for run := range st.eachRun() {
		if run.SuiteID == suiteID {
			runs = append(runs, run)
		}
	}
	if !completionCurrent(st, suite, n, runs) {
		return ""
	}
	return suite.ObservedAt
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

// requestRead asks Dispatch to read head, asked at now, and reports whether it wrote the request
// and the asked_at of the request it left in the bucket: now where it wrote one, else the asked_at
// of the request that stands. A request in the bucket asked at or after owed stands for this one:
// Dispatch reads it only after it was written, so its read starts at or after owed. Any other
// request, asked before owed or by an earlier release, is written again: Dispatch may be reading it
// from before owed, and its answer of it (DoneReading, at that request's revision) then leaves this
// one for its next listing to read. owed 0 lets any request in the bucket stand.
func (s *Store) requestRead(ctx context.Context, head contracts.CIHead, owed, now int64) (written bool, askedAt int64, err error) {
	buf, err := json.Marshal(readRequest{Kind: readKeyPrefix, Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA, AskedAt: now})
	if err != nil {
		return false, 0, err
	}
	kv := s.kv()
	key := readKey(head.Owner, head.Repo, head.Number, head.SHA)
	for range readRequestWrites {
		_, err = kvCall(ctx, s.logger, s.nextRewatch(), func() (uint64, error) { return kv.CreateWithin(ctx, key, buf) })
		if !bus.IsCASConflict(err) {
			return writtenAt(now, err)
		}
		entry, err := kvCall(ctx, s.logger, s.nextRewatch(), func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, key) })
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return false, 0, err
		}
		var pending readRequest
		_ = json.Unmarshal(entry.Value(), &pending) // a value that does not decode was asked at no time
		if pending.AskedAt >= owed {
			return false, pending.AskedAt, nil
		}
		_, err = kvCall(ctx, s.logger, s.nextRewatch(), func() (uint64, error) { return kv.UpdateWithin(ctx, key, buf, entry.Revision()) })
		if !bus.IsCASConflict(err) {
			return writtenAt(now, err)
		}
	}
	return false, 0, fmt.Errorf("cistore: the read request %s changed under each of %d writes", key, readRequestWrites)
}

// writtenAt answers requestRead's result after a write of a request asked at now that ended in err.
func writtenAt(now int64, err error) (bool, int64, error) {
	if err != nil {
		return false, 0, err
	}
	return true, now, nil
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
// and, after an ask, again after the doubling wait or at the next due no request served, whichever
// comes first, an ask at such a due starting the doubling over. A snapshot change alone, an event of
// another check, moves none of that, so a head whose other checks keep changing asks no more often.
//
// lastAt is the time of the last ask, which the doubling wait runs from. servedAt is the asked_at of
// the newest request the asks left in the bucket, written or found pending (Store.requestRead): a
// read of that request starts at or after servedAt, so it serves each due at or before servedAt and
// no later one, and a due learned after an ask whose time falls between servedAt and that ask is
// still owed. An ask whose write failed serves nothing and moves neither. spent holds each short
// suite's attempt (readSuiteShort) whose due a request served: no plan asks for that attempt at its
// due again, wherever a later plan puts its due. until is rerunAskFor after the record's last event,
// past which a plan of spent short attempts asks no more (next). A loop that starts again holds none
// of this.
type readAsk struct {
	snapshot [sha256.Size]byte
	dues     []readDue
	asks     int
	lastAt   int64
	servedAt int64
	nextAt   int64
	spent    []suiteAttempt
	until    int64
}

// next answers when a covered record asks after its asks so far. Where every due of its plan is a
// short suite's (readSuiteShort) and none it has not spent comes after the newest request it left
// (servedAt), it asks on the doubling wait until until, rerunAskFor after the record's last event,
// as a short re-run does (readRerun), and then never (readNever): a read can find GitHub listing a
// suite's runs short, as when it lists a job's check run some time after the suite completed, so a
// later read may find the rest, and a job GitHub counts and never lists costs a bounded number of
// reads.
func (a readAsk) next() int64 {
	if a.asks == 0 {
		return a.dues[0].at
	}
	next := a.lastAt + readAskAfter(a.asks).Milliseconds()
	if due, ok := a.dueAfter(a.servedAt); ok {
		return min(next, due.at)
	}
	if next >= a.until && !slices.ContainsFunc(a.dues, func(d readDue) bool { return d.why != readSuiteShort }) {
		return readNever
	}
	return next
}

// asked moves a covered record's asks on by one ask at t: the first ask, or one at a due of its plan
// that no request served (servedAt), starts the doubling over. It serves no due: a request does,
// once it is known in the bucket (served).
func (a *readAsk) asked(t int64) {
	if a.asks == 0 || a.dueBetween(a.servedAt, t) {
		a.asks = 1
	} else {
		a.asks++
	}
	a.lastAt = t
}

// served records a request asked at at in the bucket: a read of it serves each due of the plan at or
// before at, and each short suite's attempt due so is spent.
func (a *readAsk) served(at int64) {
	a.servedAt = max(a.servedAt, at)
	for _, due := range a.dues {
		if due.at <= a.servedAt && due.why == readSuiteShort && !slices.Contains(a.spent, due.once) {
			a.spent = append(slices.Clip(a.spent), due.once)
		}
	}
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

// owedRead is one ask a pass owes Dispatch (askOwedReads): its head, the ask's count, time and
// rule, the due a read must start at or after to serve it (readAsk.owedAt), 0 on today's schedule,
// and the count and time of the asks before it, which a failed write of its request puts back. The
// ask's count and time (asks, lastAt) name it in the loop's asks: askOwedReads changes an ask only
// while it is still the one the pass owed.
type owedRead struct {
	key       string
	head      contracts.CIHead
	asks      int
	lastAt    int64
	why       readReason
	owed      int64
	priorAsks int
	priorAt   int64
}

// oweReadLocked asks a read of a held record where its time has come, and answers when it asks
// next, false where it asks no more (readNever) or asks none. A record that waits on an end
// (cachedRecord.waiting) follows its plan where it has one (readPlan, suiteEndPlan), and today's
// schedule where it has none. A covered record the loop holds no asks of, as after the loop starts
// again, asks at its plan's first due, at once where that has passed: the delete marker Dispatch's
// answer leaves (DoneReading) does not show when the read it answered started, and a request still
// pending stands for the ask only where it was asked at or after the latest due
// (Store.requestRead). A plan that changes keeps the asks so far, and the dues the newest request
// served stay served. A plan whose dues are all short suites' attempts that reads spent asks on the
// doubling wait until rerunAskFor after the record's last event (readAsk.next), and a later event
// moves that end. Until askOwedReads knows what its write left in the bucket, an ask moves the
// next ask on as though a request asked at now were served. A re-run whose only holds are short
// suites (cachedRecord.rerun) asks once the debounce has passed since the record's last event and
// then on the doubling wait, until rerunAskFor after that event. Any other record asks none.
func (z *summarizer) oweReadLocked(key string, r cachedRecord, now int64) (int64, bool) {
	ask, held := z.reads[key]
	why := readHeld
	switch {
	case r.waiting && r.readDues != nil:
		until := r.LastEventAt + rerunAskFor.Milliseconds()
		switch {
		case !held || ask.dues == nil:
			ask = readAsk{dues: r.readDues, nextAt: r.readDues[0].at, until: until}
			if marker, err := z.store.kv().NewestFromLeader(context.Background(), readKey(r.Owner, r.Repo, r.Number, r.SHA)); !held && err == nil && marker.Operation() != nats.KeyValuePut && marker.Created().UnixMilli() >= r.readDues[0].at {
				ask.asked(r.readDues[0].at)
				ask.served(r.readDues[0].at)
				ask.nextAt = ask.next()
			}
		case !slices.Equal(ask.dues, r.readDues):
			ask.dues, ask.until = r.readDues, until
			ask.served(ask.servedAt)
			ask.nextAt = ask.next()
		case ask.until != until:
			ask.until = until
			if ask.nextAt == readNever {
				ask.nextAt = ask.next()
			}
		}
	case r.waiting:
		if !held || ask.dues != nil || ask.snapshot != r.snapshot {
			ask = readAsk{snapshot: r.snapshot, nextAt: now}
		}
	case r.rerun && now < r.LastEventAt+rerunAskFor.Milliseconds():
		why = readRerun
		if !held || ask.dues != nil || ask.snapshot != r.snapshot {
			ask = readAsk{snapshot: r.snapshot, nextAt: r.LastEventAt + z.debounce.Milliseconds()}
		}
	default:
		delete(z.reads, key)
		return 0, false
	}
	if now >= ask.nextAt {
		read := owedRead{key: key, head: r.CIHead, why: why, priorAsks: ask.asks, priorAt: ask.lastAt}
		if ask.dues == nil {
			ask.asks++
			ask.lastAt = now
			ask.nextAt = now + readAskAfter(ask.asks).Milliseconds()
		} else {
			read.why, read.owed = ask.owedAt(now)
			ask.asked(now)
			asIfServed := ask
			asIfServed.served(now)
			ask.nextAt = asIfServed.next()
		}
		read.asks, read.lastAt = ask.asks, ask.lastAt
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
		written, askedAt, err := z.store.requestRead(write, read.head, read.owed, now)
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
			if ask, held := z.reads[read.key]; held && ask.asks == read.asks && ask.lastAt == read.lastAt {
				// No request of this ask is known in the bucket, so it served no due: the ask is
				// undone, and asked again a minute later.
				ask.asks, ask.lastAt = read.priorAsks, read.priorAt
				ask.nextAt = now + readAskRetry.Milliseconds()
				z.reads[read.key] = ask
				z.queue.lower(read.key, ask.nextAt)
			}
			z.mu.Unlock()
			continue
		}
		z.mu.Lock()
		if ask, held := z.reads[read.key]; held && ask.dues != nil && ask.asks == read.asks && ask.lastAt == read.lastAt {
			ask.served(askedAt)
			ask.nextAt = ask.next()
			z.reads[read.key] = ask
			if ask.nextAt != readNever {
				z.queue.lower(read.key, ask.nextAt)
			}
		}
		z.mu.Unlock()
		result := readAskWritten
		if !written {
			result = readAskPending
		}
		z.store.readAsks.Inc(read.why.String(), result)
		logger.Info("checks asked Dispatch to read a held head from GitHub",
			append(fields, slog.Bool("pending", !written), slog.String("next_ask_in", readAskAfter(read.asks).String()))...)
	}
}
