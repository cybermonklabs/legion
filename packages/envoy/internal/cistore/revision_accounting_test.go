package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// hourFields are the fields of the hourly line D11 names, "ci revisions hour", and expiryFields
// those of the expiry line, "ci revision expired": every one, and no other, beside loggerFields, which
// every line of the store's logger carries.
var (
	hourFields = []string{"repo", "process", "setting", "epoch", "from", "to", "from_seq", "to_seq", "baseline_seq", "checkpoint", "complete", "incomplete",
		"changes", "joined", "published", "failed", "expired", "slots_full", "owed_start", "owed_end", "oldest_owed_seconds", "oldest_eligible_seconds",
		"eligible_from", "most_owed_joining", "most_owed_sending"}
	expiryFields     = []string{"repo", "sha", "series", "expiry_transition", "source_seq", "revisions", "count", "last_change_at", "expired_at", "recorded_at"}
	publishedFields  = []string{"settled_complete", "settled", "complete", "neither"}
	failedFields     = []string{"no_stream", "no_grant", "full_stream", "timeout", "error"}
	loggerFields     = []string{"time", "level", "msg", "machine_id"}
	expiryLineFields = append(slices.Clone(loggerFields), expiryFields...)
)

// assertFields fails unless line holds exactly fields beside loggerFields, and, for an hourly line,
// its published and failed groups exactly their flags and reasons.
func assertFields(t *testing.T, what string, line map[string]any, fields []string) {
	t.Helper()
	keys := func(m map[string]any) []string {
		var names []string
		for name := range m {
			names = append(names, name)
		}
		sort.Strings(names)
		return names
	}
	want := append(slices.Clone(loggerFields), fields...)
	sort.Strings(want)
	if got := keys(line); !slices.Equal(got, want) {
		t.Fatalf("%s holds the fields %v, want exactly %v: %v", what, got, want, line)
	}
	for group, names := range map[string][]string{"published": publishedFields, "failed": failedFields} {
		if _, ok := line[group]; !ok {
			continue
		}
		inner, ok := line[group].(map[string]any)
		want := slices.Sorted(slices.Values(names))
		if !ok || !slices.Equal(keys(inner), want) {
			t.Fatalf("%s's %s is %v, want exactly %v", what, group, line[group], want)
		}
	}
}

// num is line's field as a whole number, and of a group where group names one.
func num(line map[string]any, field string, group ...string) int64 {
	m := line
	for _, name := range group {
		m, _ = m[name].(map[string]any)
	}
	value, _ := m[field].(float64)
	return int64(value)
}

// published is the first acknowledged publications line counts, whatever their flags.
func published(line map[string]any) int64 {
	var total int64
	for _, flag := range publishedFields {
		total += num(line, flag, "published")
	}
	return total
}

// balanced reports whether line's counts balance: owed_start + changes - joined - expired =
// published + owed_end.
func balanced(line map[string]any) bool {
	return num(line, "owed_start")+num(line, "changes")-num(line, "joined")-num(line, "expired") == published(line)+num(line, "owed_end")
}

// otherRepo is runOn's run n on sha in a second repository.
func otherRepo(t *testing.T, sha string, n int) contracts.CIObservation {
	t.Helper()
	o := runOn(t, sha, n)
	o.Owner, o.Repo = "example-org", "example-repo"
	return o
}

// repoOf is the repository a line names for o's head.
func repoOf(o contracts.CIObservation) string { return o.Owner + "/" + o.Repo }

// accounted is a revision loop whose accounting a row reads: the loop, the fake clock its hours,
// sweeps and sends run on, standing at the wall clock's time when it started, the logs it writes, and
// the func that stops it.
type accounted struct {
	loop *RevisionLoop
	fake *clocktest.Fake
	logs *logtest.Buffer
	stop func()
}

// startAccounted starts a revision loop of store as config says, writing to the rig's logs
// (startAccountedTo).
func (r *revisionRig) startAccounted(t *testing.T, store *Store, config RevisionLoopConfig) *accounted {
	t.Helper()
	return r.startAccountedTo(t, store, config, r.logs)
}

// startAccountedTo starts a revision loop of store as config says, its store writing to logs, and
// waits until its accounting counts from its own checkpoint (writeCut), or from its baseline where its
// store writes none (Store.cutHook). Its fake clock stands at the wall clock's time, or a minute into
// the next hour where that is less than fifteen minutes away, so a row's moves of the clock end no
// hour before the row ends it (endHour). The loop's timed sweeps are skipped, each row sweeping
// itself (sweep), unless the row set the store's sweepHook.
func (r *revisionRig) startAccountedTo(t *testing.T, store *Store, config RevisionLoopConfig, logs *logtest.Buffer) *accounted {
	t.Helper()
	start := time.Now()
	if next := start.Truncate(time.Hour).Add(time.Hour); next.Sub(start) < 15*time.Minute {
		start = next.Add(time.Minute)
	}
	a := &accounted{fake: clocktest.New(start), logs: logs}
	store.logger = logging.NewWithWriter("test", logs)
	if store.sweepHook == nil {
		store.sweepHook = func() bool { return false }
	}
	config.Clock = a.fake
	a.loop, a.stop = r.startLoop(t, store, config)
	cut := store.cutHook == nil
	testwait.Until(t, "the loop's accounting to count", func() (bool, bool) {
		a.loop.mu.Lock()
		defer a.loop.mu.Unlock()
		return true, a.loop.acct.counting && (!cut || a.loop.acct.startCut != 0)
	})
	return a
}

// lines is each hourly line of the loop's process.
func (a *accounted) lines() []map[string]any {
	var mine []map[string]any
	for _, line := range loggedLines(a.logs, "ci revisions hour") {
		if line["process"] == a.loop.holder {
			mine = append(mine, line)
		}
	}
	return mine
}

// endHour moves the loop's clock to its next hour, waits until the loop ended its segment there,
// and answers the lines of that segment, by repository: none for a loop whose accounting holds no
// repository.
func (a *accounted) endHour(t *testing.T) map[string]map[string]any {
	t.Helper()
	boundary := a.fake.Now().Truncate(time.Hour).Add(time.Hour)
	a.fake.AwaitArmedAt(t, "the loop's hour", boundary)
	a.fake.Advance(boundary.Sub(a.fake.Now()))
	// The loop logs every line of a segment under its lock, before it starts the next at the hour.
	testwait.Until(t, "the hour's segment to end", func() (bool, bool) {
		a.loop.mu.Lock()
		defer a.loop.mu.Unlock()
		return true, !a.loop.acct.from.Before(boundary)
	})
	to := boundary.UTC().Format(time.RFC3339Nano)
	lines := map[string]map[string]any{}
	for _, line := range a.lines() {
		if line["to"] == to {
			lines[fmt.Sprint(line["repo"])] = line
		}
	}
	for repo, line := range lines {
		assertFields(t, "the hourly line of "+repo, line, hourFields)
	}
	return lines
}

// sweep runs the loop's sweep at the wall clock's time (sweepDue), so each series due by then is
// expired, or let go where the bucket's MaxAge removed it.
func (a *accounted) sweep(t *testing.T) {
	t.Helper()
	a.loop.sweepDue(testwait.Context(t), time.Now())
}

// expiryLines is each expiry line logs holds of head.
func expiryLines(logs *logtest.Buffer, head cievidence.Head) []map[string]any {
	var lines []map[string]any
	for _, line := range loggedLines(logs, "ci revision expired") {
		if line["sha"] == head.SHA && line["repo"] == head.Owner+"/"+head.Repo {
			lines = append(lines, line)
		}
	}
	return lines
}

// living sets the lifetime of the rig's store and its writer's, the distance of each series'
// deadline from its last change, before either writes.
func (r *revisionRig) living(lifetime time.Duration) {
	r.store.lifetime, r.writer.store.lifetime = lifetime, lifetime
}

// awaitPast waits until the wall clock is past the deadline of head's series as store reads it, and
// answers the snapshot that named it.
func (r *revisionRig) awaitPast(t *testing.T, store *Store, head cievidence.Head) headSnapshot {
	t.Helper()
	snap, err := store.readHead(testwait.Context(t), head)
	if err != nil {
		t.Fatal(err)
	}
	if snap.due.IsZero() {
		t.Fatalf("%s holds no series with a deadline", head)
	}
	testwait.Until(t, "the series' deadline to pass", func() (bool, bool) { return true, time.Now().After(snap.due.Add(50 * time.Millisecond)) })
	return snap
}

// skewed is a store of the rig's buckets, with the rig's store's lifetime, whose clock reads the wall
// clock moved by by: ahead where by is positive, a process that judges a series due sooner; behind
// where it is negative, a writer whose check before its write passes, while the leader stores the
// write at or after the deadline it continues.
func (r *revisionRig) skewed(t *testing.T, by time.Duration) *Store {
	t.Helper()
	store := r.reopen(t)
	store.lifetime = r.store.lifetime
	store.clock = clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(by) })
	return store
}

// lateWriters are the writers a row gives a late input through, each with a clock two seconds behind
// the wall clock (skewed): the listener's fold and Dispatch's writer.
var lateWriters = []struct {
	name  string
	write func(t *testing.T, r *revisionRig, o contracts.CIObservation) error
}{
	{"the listener fold", func(t *testing.T, r *revisionRig, o contracts.CIObservation) error {
		return r.skewed(t, -2*time.Second).Record(t.Context(), o)
	}},
	{"cistore.Writer", func(t *testing.T, r *revisionRig, o contracts.CIObservation) error {
		w := dispatchWriter(t, r.conn, WithWriterEvidenceBucket(r.handle),
			WithWriterClock(clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(-2 * time.Second) })))
		w.store.lifetime, w.store.logger = r.store.lifetime, logging.NewWithWriter("writer", r.logs)
		_, err := w.RecordRuns(t.Context(), []contracts.CIObservation{o})
		return err
	}},
}

// fence wraps store's evidence handle in a fencedStreams, by which a row runs its hand before or
// after one publish of the store, and answers it.
func (r *revisionRig) fence(store *Store) *fencedStreams {
	streams := &fencedStreams{JetStream: r.handle.Streams()}
	store.evidence = bus.NewKeyValue(r.handle.Legacy(), r.handle.WatchHandle(), streams)
	return streams
}

// beforeNext runs before ahead of streams' next publish, once.
func (f *fencedStreams) beforeNext(before func() error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.before = before
}

// afterNext answers streams' next publish, once it is acknowledged, with after's error.
func (f *fencedStreams) afterNext(after func() error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.after = after
}

// receiptOf is the receipt of head's series as the stream's leader holds it, failing t where it holds
// none.
func (r *revisionRig) receiptOf(t *testing.T, head cievidence.Head, series string) *expiredReceipt {
	t.Helper()
	receipt, err := r.store.readReceipt(testwait.Context(t), head, series)
	if err != nil || receipt == nil {
		t.Fatalf("read the receipt of %s series %s: %v (%v)", head, series, receipt, err)
	}
	return receipt
}

// holdHeadSends holds store's sends of each of heads before each reads its head to commit its first
// send (Store.sendHook), each until its own release. It sets the store's hook, so it runs before the
// store's revision loop starts.
func holdHeadSends(store *Store, heads ...cievidence.Head) map[cievidence.Head]*sendHold {
	holds := map[cievidence.Head]*sendHold{}
	releases := map[cievidence.Head]chan struct{}{}
	for _, head := range heads {
		released := make(chan struct{})
		var once sync.Once
		holds[head] = &sendHold{entered: make(chan struct{}, 1), release: func() { once.Do(func() { close(released) }) }}
		releases[head] = released
	}
	store.sendHook = func(ctx context.Context, head cievidence.Head) {
		hold, ok := holds[head]
		if !ok {
			return
		}
		select {
		case hold.entered <- struct{}{}:
		default:
		}
		select {
		case <-releases[head]:
		case <-ctx.Done():
		}
	}
	return holds
}

// windowComplete reports whether lines, the hourly lines of one repository from any processes,
// prove the window of stream sequences from..to complete, as D15's check concatenates them: a chain
// of complete lines whose counts balance, each starting at the stream sequence the one before ended
// at, with the owed revisions it ended with, from from to to, with no hole and no overlap. It answers
// the chain it found.
func windowComplete(lines []map[string]any, from, to int64) ([]map[string]any, bool) {
	var walk func(at int64, owed int64, first bool, chain []map[string]any) ([]map[string]any, bool)
	walk = func(at, owed int64, first bool, chain []map[string]any) ([]map[string]any, bool) {
		if at == to && !first {
			return chain, true
		}
		for _, line := range lines {
			if line["complete"] != true || !balanced(line) || num(line, "from_seq") != at || num(line, "to_seq") <= at || num(line, "to_seq") > to {
				continue
			}
			if !first && num(line, "owed_start") != owed {
				continue
			}
			if found, ok := walk(num(line, "to_seq"), num(line, "owed_end"), false, append(slices.Clone(chain), line)); ok {
				return found, true
			}
		}
		return nil, false
	}
	return walk(from, 0, true, nil)
}

// totalOf sums field over chain.
func totalOf(chain []map[string]any, field string) int64 {
	var total int64
	for _, line := range chain {
		if field == "published" {
			total += published(line)
		} else {
			total += num(line, field)
		}
	}
	return total
}

// assertNoMostOwedAboveTwo fails for any hourly line of logs that names a most-owed figure above two.
func assertNoMostOwedAboveTwo(t *testing.T, logs *logtest.Buffer) {
	t.Helper()
	for _, line := range loggedLines(logs, "ci revisions hour") {
		if num(line, "most_owed_joining") > 2 || num(line, "most_owed_sending") > 2 {
			t.Fatalf("an hourly line names a head owing more than two: %v", line)
		}
	}
}

// Each process counts each repository's committed effects from the ledgers its watch delivers and
// logs one line for each repository each hour, with D11's fields and no other (R4, D11): the
// changes, the joined changes, the first acknowledged publications by their flags, the failed sends
// by reason, the revisions expired while owed and the refusals of a full slot, the revisions owed at
// both ends, whether the hour is complete and each reason it is not, the setting, the epoch and the
// eligibility boundary. One repository's heads publish each change, one revision for each, and a
// fresh head's three changes join one revision, two joins counted; a second repository's head
// carries a read answer as its first change and a joined observation after it, and another of its
// heads expires with its revision owed, its write after the deadline starting the next series. Each
// hour balances, joined changes and the expiry included (owed_start + changes - joined - expired =
// published + owed_end), each acknowledged revision has its line, the expiry its line, and the read
// answer is matched to the revision whose inclusive range covers its record sequence, which is not
// that revision's sequence.
func TestTheRevisionsAreCountedAndLoggedEachHour(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	// Dispatch's writer judges each series' deadline three seconds after its last change: its write of
	// head C after that expires C's series first.
	r.writer.store.lifetime = 3 * time.Second
	a1, a2 := runOn(t, shaA, 0), runOn(t, shaB, 0)
	b, c := otherRepo(t, shaA, 0), otherRepo(t, shaC, 0)
	holds := holdHeadSends(r.store, evidenceHead(a2), evidenceHead(b), evidenceHead(c))
	a := r.startAccounted(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})

	var received []receivedRevision
	for _, status := range []string{"queued", "in_progress", "completed"} {
		run := a1
		run.Status, run.Conclusion, run.CompletedAt = status, "", ""
		if status == "completed" {
			run = capturedRunAt(t, "completed")
			run.SHA = shaA
		}
		observeEvidence(t, r.store, run)
		received = append(received, r.receive(t, durable, 1)...)
	}
	for n := range 3 {
		observeEvidence(t, r.store, runOn(t, shaB, n))
	}
	testwait.Receive(t, "A2's held send", holds[evidenceHead(a2)].entered)
	holds[evidenceHead(a2)].release()
	received = append(received, r.receive(t, durable, 1)...)

	completed := capturedRunAt(t, "completed")
	completed.Owner, completed.Repo, completed.SHA = b.Owner, b.Repo, b.SHA
	answerSeq, complete, err := r.writer.RecordAnswer(t.Context(), ReadAnswerOf(evidenceHead(b), cievidence.ReadPoint{ReadAt: time.Now()},
		[]contracts.CIObservation{completed}, nil))
	if err != nil || !complete {
		t.Fatalf("the read answer of B: %v (complete %t)", err, complete)
	}
	observeEvidence(t, r.store, otherRepo(t, shaA, 1))
	testwait.Receive(t, "B's held send", holds[evidenceHead(b)].entered)
	holds[evidenceHead(b)].release()
	received = append(received, r.receive(t, durable, 1)...)

	if _, err := r.writer.RecordRuns(t.Context(), []contracts.CIObservation{c}); err != nil {
		t.Fatal(err)
	}
	old := r.awaitPast(t, r.writer.store, evidenceHead(c))
	if _, err := r.writer.RecordRuns(t.Context(), []contracts.CIObservation{otherRepo(t, shaC, 1)}); err != nil {
		t.Fatal(err)
	}
	for _, o := range []contracts.CIObservation{a1, a2, b} {
		r.awaitSnapshot(t, evidenceHead(o), "the head's revisions marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
	}
	expired := testwait.Until(t, "C's expiry line", func() ([]map[string]any, bool) {
		lines := expiryLines(r.logs, evidenceHead(c))
		return lines, len(lines) > 0
	})
	lines := a.endHour(t)

	acked := testwait.Until(t, "all acknowledged revisions to be logged", func() ([]map[string]any, bool) {
		lines := loggedLines(r.logs, "ci revision acknowledged")
		return lines, len(lines) >= len(received)
	})
	for _, got := range received {
		found := false
		for _, line := range acked {
			found = found || line["sha"] == got.revision.Head().SHA && line["repo"] == got.revision.Head().Owner+"/"+got.revision.Head().Repo &&
				num(line, "seq") == int64(got.revision.Seq) && num(line, "lowest_seq") == int64(got.revision.LowestSeq) &&
				num(line, "stream_seq") == int64(got.Stream) && line["at"] != "" && line["answers_read"] == got.revision.AnswersRead
		}
		if !found {
			t.Fatalf("the revision %s %d..%d the stream acknowledged at %d has no line of its own: %v", got.revision.Head(), got.revision.LowestSeq, got.revision.Seq, got.Stream, acked)
		}
	}
	// The read answer's record sequence is the first change its revision carries: the inclusive range
	// covers it, and an equality with the revision's sequence would not.
	covering := 0
	for _, line := range acked {
		if line["sha"] == b.SHA && line["repo"] == repoOf(b) && num(line, "lowest_seq") <= int64(answerSeq) && int64(answerSeq) <= num(line, "seq") {
			covering++
			if num(line, "seq") == int64(answerSeq) || line["answers_read"] != true {
				t.Fatalf("the revision covering the answer at %d is %v, want one whose sequence is a later joined change and that answers the read", answerSeq, line)
			}
		}
	}
	if covering != 1 {
		t.Fatalf("%d acknowledged revisions cover the read answer at %d, want one", covering, answerSeq)
	}

	if len(expired) != 1 {
		t.Fatalf("C's expiry was logged %d times, want once: %v", len(expired), expired)
	}
	line := expired[0]
	assertFields(t, "C's expiry line", line, expiryFields)
	revisions, _ := line["revisions"].([]any)
	if line["series"] != old.source.Series || num(line, "count") != 1 || num(line, "source_seq") != int64(old.source.Seq) || len(revisions) != 1 ||
		num(revisions[0].(map[string]any), "lowest_seq") != int64(old.source.Seq) || num(revisions[0].(map[string]any), "seq") != int64(old.source.Seq) ||
		line["expired_at"] != old.due.UTC().Format(time.RFC3339Nano) || line["last_change_at"] != old.sourceTime.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("C's expiry line is %v, want series %s, its one owed revision %d, last changed %s and expired at %s", line, old.source.Series, old.source.Seq, old.sourceTime, old.due)
	}

	want := map[string]struct {
		changes, joined, expired, published, owedEnd int64
		flags                                        map[string]int64
	}{
		repoOf(a1): {changes: 6, joined: 2, published: 4, flags: map[string]int64{"neither": 3, "settled": 1}},
		repoOf(b):  {changes: 4, joined: 1, expired: 1, published: 1, owedEnd: 1, flags: map[string]int64{"complete": 1}},
	}
	if len(lines) != len(want) {
		t.Fatalf("the hour has lines for %d repositories, want %d: %v", len(lines), len(want), lines)
	}
	for repo, w := range want {
		line, ok := lines[repo]
		if !ok {
			t.Fatalf("the hour has no line for %s: %v", repo, lines)
		}
		if line["setting"] != settingOn || line["complete"] != true || len(line["incomplete"].([]any)) != 0 || !balanced(line) ||
			num(line, "changes") != w.changes || num(line, "joined") != w.joined || num(line, "expired") != w.expired || published(line) != w.published ||
			num(line, "owed_start") != 0 || num(line, "owed_end") != w.owedEnd || line["eligible_from"] == "" || num(line, "epoch") == 0 ||
			num(line, "baseline_seq") == 0 || num(line, "to_seq") <= num(line, "from_seq") {
			t.Fatalf("the hour's line for %s is %v, want complete and balanced, %d changes, %d joined, %d expired, %d published and %d owed at its end",
				repo, line, w.changes, w.joined, w.expired, w.published, w.owedEnd)
		}
		for flag, count := range w.flags {
			if num(line, flag, "published") != count {
				t.Fatalf("the hour's line for %s counts %d published %s, want %d: %v", repo, num(line, flag, "published"), flag, count, line)
			}
		}
	}
	if line := lines[repoOf(b)]; num(line, "oldest_owed_seconds") < 0 || num(line, "oldest_eligible_seconds") > num(line, "oldest_owed_seconds") {
		t.Fatalf("the ages of the line for %s are owed %d s and eligible %d s, want the eligible age within the owed age", repoOf(b), num(line, "oldest_owed_seconds"), num(line, "oldest_eligible_seconds"))
	}
	holds[evidenceHead(c)].release()
}

// The hourly line names the most revisions one head owed in the hour, while joining and while sending,
// each apart (D12, R4): after a failed send most_owed_joining names two; while the setting is off,
// and for a fresh head before its own first frozen send, four changes name one; a burst while sending
// names two in most_owed_sending, and its third change waits for a slot before it commits. Neither
// figure names fewer than a head owed, and neither is ever above two.
func TestTheHourlyLineNamesTheMostRevisionsOneHeadOwes(t *testing.T) {
	o := capturedRunAt(t, "queued")
	repo, head := repoOf(o), evidenceHead(o)
	t.Run("after a failed send", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.fillStream(t)
		a := r.startAccounted(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
		observeEvidence(t, r.store, o)
		assertOwedAfterAFailure(t, r, head, failFullStream)
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		if snap := r.snapshot(t, head); len(snap.owed()) != 2 || snap.source.Ledger.Mode != modeJoining {
			t.Fatalf("the head owes %+v in mode %s, want two while joining after its failed send", snap.owed(), snap.source.Ledger.Mode)
		}
		line := a.endHour(t)[repo]
		if num(line, "most_owed_joining") != 2 || num(line, "most_owed_sending") != 1 {
			t.Fatalf("the hour names %d most owed joining and %d sending, want 2 joining after the failed send and 1 sending at its first send: %v",
				num(line, "most_owed_joining"), num(line, "most_owed_sending"), line)
		}
		assertNoMostOwedAboveTwo(t, r.logs)
	})
	fourChanges := func(t *testing.T, r *revisionRig, a *accounted) {
		t.Helper()
		for n := range 4 {
			observeEvidence(t, r.store, runOn(t, shaA, n))
		}
		if snap := r.snapshot(t, evidenceHead(runOn(t, shaA, 0))); len(snap.owed()) != 1 || snap.source.Ledger.Joined != 3 {
			t.Fatalf("four changes owe %+v with ledger %+v, want one revision and three joins", snap.owed(), snap.source.Ledger)
		}
		line := a.endHour(t)[repo]
		if num(line, "most_owed_joining") != 1 || num(line, "most_owed_sending") != 0 || num(line, "joined") != 3 {
			t.Fatalf("the hour names %d most owed joining and %d sending with %d joined, want 1, 0 and 3: %v",
				num(line, "most_owed_joining"), num(line, "most_owed_sending"), num(line, "joined"), line)
		}
		assertNoMostOwedAboveTwo(t, r.logs)
	}
	t.Run("while the setting is off", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		a := r.startAccounted(t, r.store, RevisionLoopConfig{})
		fourChanges(t, r, a)
	})
	t.Run("a fresh head before its own first frozen send", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.makeStream(t, nil)
		holdHeadSends(r.store, evidenceHead(runOn(t, shaA, 0)))
		a := r.startAccounted(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
		fourChanges(t, r, a)
	})
	t.Run("a burst while sending", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.makeStream(t, nil)
		durable := r.durable(t)
		handle := &revisionsHandle{JetStream: r.js}
		a := r.startAccounted(t, r.store, RevisionLoopConfig{Revisions: handle, Send: true})
		observeEvidence(t, r.store, runOn(t, shaA, 0))
		r.receive(t, durable, 1)
		burst := evidenceHead(runOn(t, shaA, 0))
		r.awaitSnapshot(t, burst, "the head activated", func(snap headSnapshot) bool { return snap.activated() && len(snap.owed()) == 0 })
		entered := make(chan int, 64)
		release := handle.holdPublishes(entered)
		defer release()
		observeEvidence(t, r.store, runOn(t, shaA, 1))
		testwait.Receive(t, "the held publish of the first change", entered)
		observeEvidence(t, r.store, runOn(t, shaA, 2))
		if snap := r.snapshot(t, burst); len(snap.owed()) != 2 || snap.source.Ledger.Mode != modeSending {
			t.Fatalf("two healthy changes owe %+v in mode %s, want two while sending", snap.owed(), snap.source.Ledger.Mode)
		}
		var waited atomic.Bool
		r.store.slotHook = func(cievidence.Head) { waited.Store(true) }
		third := make(chan error, 1)
		go func() { third <- r.store.Record(context.Background(), runOn(t, shaA, 3)) }()
		testwait.Eventually(t, "the third change to wait for a slot", waited.Load)
		if snap := r.snapshot(t, burst); len(snap.owed()) != 2 {
			t.Fatalf("the third change committed while two slots were owed: %+v", snap.owed())
		}
		// The stream's acknowledgement frees a slot, and the third change commits; a change whose
		// wait ran out first stays pending with its caller, which gives it again.
		release()
		handle.set(nil, nil)
		if err := testwait.Receive(t, "the third change once a slot freed", third); errors.Is(err, ErrRevisionSlotsFull) {
			observeEvidence(t, r.store, runOn(t, shaA, 3))
		} else if err != nil {
			t.Fatalf("the third change: %v", err)
		}
		r.receive(t, durable, 3)
		r.awaitSnapshot(t, burst, "the burst's revisions marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
		line := a.endHour(t)[repo]
		if num(line, "most_owed_sending") != 2 || num(line, "most_owed_joining") != 1 {
			t.Fatalf("the hour names %d most owed sending and %d joining, want 2 sending in the burst and 1 joining before the head's activation: %v",
				num(line, "most_owed_sending"), num(line, "most_owed_joining"), line)
		}
		assertNoMostOwedAboveTwo(t, r.logs)
	})
}

// endsAfterSleep is a clock whose Sleep ends a change's context as its pause returns: the
// change's deadline then passes after its slot wait's pause and before it reads the head again.
type endsAfterSleep struct {
	clock.Clock
	end context.CancelFunc
}

func (c endsAfterSleep) Sleep(ctx context.Context, d time.Duration) error {
	if err := c.Clock.Sleep(ctx, d); err != nil {
		return err
	}
	c.end()
	return nil
}

// A change that waited for a revision slot is refused for full slots whenever its deadline ends the
// wait: between two polls as well as during one. The webhook then answers its delivery failed, and
// the refusal is counted and logged, as the hourly line's slots_full reads it.
func TestAChangeWhoseDeadlineEndsItsSlotWaitBetweenPollsIsRefusedForFullSlots(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	handle := &revisionsHandle{JetStream: r.js}
	r.startLoop(t, r.store, RevisionLoopConfig{Revisions: handle, Send: true})
	observeEvidence(t, r.store, runOn(t, shaA, 0))
	r.receive(t, durable, 1)
	head := evidenceHead(runOn(t, shaA, 0))
	r.awaitSnapshot(t, head, "the head activated", func(snap headSnapshot) bool { return snap.activated() && len(snap.owed()) == 0 })
	entered := make(chan int, 64)
	release := handle.holdPublishes(entered)
	defer release()
	observeEvidence(t, r.store, runOn(t, shaA, 1))
	testwait.Receive(t, "the held publish of the first change", entered)
	observeEvidence(t, r.store, runOn(t, shaA, 2))
	if snap := r.snapshot(t, head); len(snap.owed()) != 2 {
		t.Fatalf("two changes owe %+v, want both slots taken", snap.owed())
	}
	ctx, end := context.WithCancel(t.Context())
	defer end()
	waiting := r.reopen(t, WithClock(endsAfterSleep{Clock: clock.Real(), end: end}))
	repo := head.Owner + "/" + head.Repo
	err := waiting.Record(ctx, runOn(t, shaA, 3))
	if !errors.Is(err, ErrRevisionSlotsFull) || waiting.refusals.count(repo, refusedSlotsFull) != 1 {
		t.Fatalf("the change whose deadline passed between two slot polls answered %v with %d slot refusals counted, want ErrRevisionSlotsFull and one",
			err, waiting.refusals.count(repo, refusedSlotsFull))
	}
	if snap := r.snapshot(t, head); len(snap.owed()) != 2 {
		t.Fatalf("the refused change committed: %+v", snap.owed())
	}
}

// Owed revisions expire with their evidence record (R4, R8, D15), on an injected lifetime of a few
// seconds, as a source series does seven days after its last change. With publishing on, a head
// whose first send failed and whose next change took the second slot owes two: the failed send's
// retries write its sending state and move no deadline, and at the deadline the sweep writes the
// series' receipt, which counts both revisions once, logs the head, the series and both ranges, and
// leaves nothing to send: once the stream takes revisions, nothing of the head is published. With
// publishing off the joined revision expires the same, and a loop started with the setting on after
// it publishes nothing of it and counts nothing again. A record a read answer made, as a backfill
// read makes one, expires as an ordinary one. A revision the stream stored whose acknowledgement was
// lost is counted expired while owed with no field that says the stream never took it. A sweep again
// after the receipt changes nothing.
func TestOwedRevisionsExpireWithTheirEvidenceRecord(t *testing.T) {
	o := capturedRunAt(t, "queued")
	repo, head := repoOf(o), evidenceHead(o)
	t.Run("publishing on, both slots owed", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.living(3 * time.Second)
		_, free := r.fillStream(t)
		a := r.startAccounted(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
		observeEvidence(t, r.store, o)
		failed := assertOwedAfterAFailure(t, r, head, failFullStream)
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		before := r.snapshot(t, head)
		if len(before.owed()) != 2 {
			t.Fatalf("the head owes %+v, want both slots", before.owed())
		}
		a.fake.AwaitArmedAt(t, "the failed send's wait", a.fake.Now().Add(revisionRetry.Wait(0)))
		a.fake.Advance(revisionRetry.Wait(0))
		retried := r.awaitSnapshot(t, head, "the send again failed", func(snap headSnapshot) bool { return snap.sent.Failures >= 2 })
		if !retried.due.Equal(before.due) {
			t.Fatalf("the failed send again moved the series' deadline from %s to %s", before.due, retried.due)
		}
		r.awaitPast(t, r.store, head)
		a.sweep(t)
		expired := r.awaitSnapshot(t, head, "the series' receipt", func(snap headSnapshot) bool { return snap.receipt != nil })
		receipt := expired.receipt
		if receipt.Count != 2 || len(receipt.Revisions) != 2 || receipt.Revisions[0] != (owedRange{failed.seq, failed.seq}) ||
			receipt.Revisions[1] != before.owed()[1].owedRange || receipt.Ledger.Expired != 2 || receipt.Excluded != nil {
			t.Fatalf("the receipt is %+v, want both owed revisions counted once", receipt)
		}
		lines := testwait.Until(t, "the expiry line", func() ([]map[string]any, bool) {
			lines := expiryLines(r.logs, head)
			return lines, len(lines) > 0
		})
		a.sweep(t)
		if again := r.snapshot(t, head); again.frontier != expired.frontier {
			t.Fatalf("a sweep again wrote the head (frontier %d, was %d)", again.frontier, expired.frontier)
		}
		line := lines[0]
		assertFields(t, "the expiry line", line, expiryFields)
		if revisions, _ := line["revisions"].([]any); len(lines) != 1 || num(line, "count") != 2 || len(revisions) != 2 || line["series"] != before.source.Series {
			t.Fatalf("the expiry lines are %v, want one naming the series %s and both revisions", lines, before.source.Series)
		}

		free()
		stream, err := r.js.Stream(t.Context(), cievidence.RevisionsStream)
		if err != nil {
			t.Fatal(err)
		}
		config := stream.CachedInfo().Config
		config.MaxMsgs = -1
		if _, err := r.js.UpdateStream(t.Context(), config); err != nil {
			t.Fatal(err)
		}
		a.fake.Advance(revisionRetry.Max)
		key := indexKey(head)
		testwait.Until(t, "the loop to finish with the head", func() (bool, bool) {
			a.loop.mu.Lock()
			defer a.loop.mu.Unlock()
			return true, a.loop.retries[key] == nil && !a.loop.sending[key] && !a.loop.queued[key]
		})
		info, err := stream.Info(t.Context(), jetstream.WithSubjectFilter(cievidence.HeadSubject(head)))
		if err != nil {
			t.Fatal(err)
		}
		if len(info.State.Subjects) != 0 {
			t.Fatalf("the stream holds %v on the expired head's subject, want nothing sent of expired debt", info.State.Subjects)
		}
		hour := a.endHour(t)[repo]
		if num(hour, "expired") != 2 || published(hour) != 0 || num(hour, "changes") != 2 || num(hour, "owed_end") != 0 || !balanced(hour) {
			t.Fatalf("the hour's line is %v, want two changes, two expired once, nothing published and nothing owed at its end", hour)
		}
	})

	t.Run("publishing off, then on", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.living(3 * time.Second)
		r.makeStream(t, nil)
		// This loop sweeps on its own clock, as a listener does every expirySweepEvery.
		r.store.sweepHook = func() bool { return true }
		off := r.startAccounted(t, r.store, RevisionLoopConfig{})
		observeEvidence(t, r.store, o)
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		before := r.snapshot(t, head)
		r.awaitPast(t, r.store, head)
		off.fake.AwaitArmedAt(t, "the loop's sweep", off.fake.Now().Add(expirySweepEvery))
		off.fake.Advance(expirySweepEvery)
		expired := r.awaitSnapshot(t, head, "the series' receipt", func(snap headSnapshot) bool { return snap.receipt != nil })
		if receipt := expired.receipt; receipt.Count != 1 || receipt.Revisions[0] != before.owed()[0].owedRange || receipt.Ledger.Joined != 1 {
			t.Fatalf("the receipt while off is %+v, want the one joined revision", receipt)
		}
		testwait.Until(t, "the expiry line", func() (bool, bool) { return true, len(expiryLines(r.logs, head)) == 1 })
		if hour := off.endHour(t)[repo]; num(hour, "expired") != 1 || num(hour, "changes") != 2 || num(hour, "joined") != 1 || hour["complete"] != true || !balanced(hour) {
			t.Fatalf("the hour while off is %v, want two changes, one joined, one expired, complete", hour)
		}
		off.stop()

		logs := &logtest.Buffer{}
		on := r.startAccountedTo(t, r.reopen(t), RevisionLoopConfig{Revisions: r.js, Send: true}, logs)
		if last := r.streamLastSeq(t); last != 0 {
			t.Fatalf("the stream holds %d revisions after the setting turned on, want none of the expired debt", last)
		}
		if hour := on.endHour(t)[repo]; hour != nil && (num(hour, "expired") != 0 || num(hour, "owed_start") != 0) {
			t.Fatalf("the loop started after the expiry counted it again: %v", hour)
		}
		if lines := expiryLines(logs, head); len(lines) != 0 {
			t.Fatalf("the loop started after the expiry logged it again: %v", lines)
		}
	})

	t.Run("a record a read answer made", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.living(3 * time.Second)
		a := r.startAccounted(t, r.store, RevisionLoopConfig{})
		seq, _, err := r.writer.RecordAnswer(t.Context(), ReadAnswerOf(head, cievidence.ReadPoint{ReadAt: time.Now()}, []contracts.CIObservation{capturedRunAt(t, "completed")}, nil))
		if err != nil {
			t.Fatal(err)
		}
		r.awaitPast(t, r.store, head)
		a.sweep(t)
		expired := r.awaitSnapshot(t, head, "the series' receipt", func(snap headSnapshot) bool { return snap.receipt != nil })
		if receipt := expired.receipt; receipt.Count != 1 || receipt.Revisions[0] != (owedRange{seq, seq}) {
			t.Fatalf("the receipt of the answered head is %+v, want its revision %d expired as any other", receipt, seq)
		}
	})

	t.Run("a revision whose acknowledgement was lost", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.living(3 * time.Second)
		r.makeStream(t, nil)
		durable := r.durable(t)
		handle := &revisionsHandle{JetStream: r.js}
		handle.set(nil, func(context.Context, int) error { return context.DeadlineExceeded })
		a := r.startAccounted(t, r.store, RevisionLoopConfig{Revisions: handle, Send: true})
		observeEvidence(t, r.store, o)
		stored := r.receive(t, durable, 1)[0]
		lost := r.awaitSnapshot(t, head, "the lost acknowledgement recorded", func(snap headSnapshot) bool { return snap.sent.Failures >= 1 })
		if len(lost.owed()) != 1 || lost.owed()[0].Seq != stored.revision.Seq {
			t.Fatalf("the head owes %+v after its lost acknowledgement, want the stored revision %d", lost.owed(), stored.revision.Seq)
		}
		r.awaitPast(t, r.store, head)
		a.sweep(t)
		expired := r.awaitSnapshot(t, head, "the series' receipt", func(snap headSnapshot) bool { return snap.receipt != nil })
		if receipt := expired.receipt; receipt.Count != 1 || receipt.Revisions[0].Seq != stored.revision.Seq || receipt.Ledger.Published.total() != 0 {
			t.Fatalf("the receipt is %+v, want the stored revision counted expired while owed and nothing published", receipt)
		}
		lines := testwait.Until(t, "the expiry line", func() ([]map[string]any, bool) {
			lines := expiryLines(r.logs, head)
			return lines, len(lines) > 0
		})
		assertFields(t, "the expiry line of a revision the stream stored", lines[0], expiryFields)
		if r.streamLastSeq(t) < 1 {
			t.Fatal("the stream no longer holds the revision whose acknowledgement was lost")
		}
	})
}

// linesBefore is each line of logs whose message is msg among the first n bytes logs held: the lines
// a process that crashed there wrote, which reach the logs read.
func linesBefore(logs *logtest.Buffer, n int, msg string) []map[string]any {
	written := &logtest.Buffer{}
	_, _ = written.Write([]byte(logs.String()[:n]))
	return loggedLines(written, msg)
}

// expiryIdentity is an expiry line's identity, which a check deduplicates by: its repository, head,
// series and expiry transition.
func expiryIdentity(line map[string]any) string {
	return fmt.Sprint(line["repo"], " ", line["sha"], " ", line["series"], " ", line["expiry_transition"])
}

// Expiry accounting survives a crash across expiry, or stays incomplete (R4, D15). Two processes
// account while a head's series expires; the first crashes before the expiry, and no line it writes
// after that reaches the logs. The other's sweep writes the receipt, and its watch counts and logs it
// once: the receipt the bucket keeps names the same series, transition, count and range, so the
// outcome reconciles once, and the first process's lines up to its crash with the other's make a
// complete window across the crash, while the first process's lines with those of its own restart
// leave a hole, which no line of the restart fills: its baseline holds the receipt, counted by no line
// of its own. With the receipt gone too, removed by the bucket's MaxAge before any process's watch
// read it, a restarted process invents no expiry, logs none, and a read of the head now makes a new
// series of one change, which follows no receipt and claims none of the history lost: the window
// across the crash stays incomplete, whatever the restart's own line balances to.
func TestExpiryAccountingSurvivesACrashOrStaysIncomplete(t *testing.T) {
	o := capturedRunAt(t, "queued")
	head, repo := evidenceHead(o), repoOf(o)
	process := func(t *testing.T, r *revisionRig, logs *logtest.Buffer) *accounted {
		t.Helper()
		store := r.reopen(t)
		store.lifetime = r.store.lifetime
		return r.startAccountedTo(t, store, RevisionLoopConfig{}, logs)
	}
	t.Run("a receipt kept reconciles the outcome once", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.living(2 * time.Second)
		crashingLogs, survivingLogs, restartedLogs := &logtest.Buffer{}, &logtest.Buffer{}, &logtest.Buffer{}
		crashing := process(t, r, crashingLogs)
		surviving := process(t, r, survivingLogs)
		surviving.loop.mu.Lock()
		cut := surviving.loop.acct.startCut
		surviving.loop.mu.Unlock()
		testwait.Until(t, "the crashing process to split at the surviving one's checkpoint", func() (bool, bool) {
			crashing.loop.mu.Lock()
			defer crashing.loop.mu.Unlock()
			return true, crashing.loop.acct.fromSeq == cut
		})
		// Both processes' segments start at the surviving one's checkpoint, the window's start.
		start := int64(cut)
		observeEvidence(t, r.store, o)
		if line := crashing.endHour(t)[repo]; num(line, "owed_end") != 1 {
			t.Fatalf("the crashing process's hour before its crash is %v, want the head's revision owed at its end", line)
		}
		old := r.awaitPast(t, r.store, head)
		crashedAt := crashingLogs.Len()

		surviving.sweep(t)
		r.awaitSnapshot(t, head, "the series' receipt", func(snap headSnapshot) bool { return snap.receipt != nil })
		lines := testwait.Until(t, "the surviving process's expiry line", func() ([]map[string]any, bool) {
			lines := expiryLines(survivingLogs, head)
			return lines, len(lines) > 0
		})
		hour := surviving.endHour(t)[repo]
		crashing.stop()
		restarted := process(t, r, restartedLogs)
		restartedHour := restarted.endHour(t)[repo]

		kept := r.receiptOf(t, head, old.source.Series)
		line := lines[0]
		if len(lines) != 1 || line["series"] != kept.Series || num(line, "expiry_transition") != int64(kept.Ledger.Transition) || num(line, "count") != int64(kept.Count) ||
			num(line, "source_seq") != int64(kept.Seq) {
			t.Fatalf("the expiry lines %v do not name the receipt the bucket keeps, %+v", lines, kept)
		}
		identities := map[string]bool{}
		for _, line := range append(linesBefore(crashingLogs, crashedAt, "ci revision expired"), expiryLines(survivingLogs, head)...) {
			identities[expiryIdentity(line)] = true
		}
		if len(identities) != 1 || num(hour, "expired") != 1 {
			t.Fatalf("the logs name the expiries %v and the surviving hour counts %d, want the one outcome once", identities, num(hour, "expired"))
		}
		if len(expiryLines(restartedLogs, head)) != 0 || restartedHour != nil && (num(restartedHour, "expired") != 0 || num(restartedHour, "owed_start") != 0) {
			t.Fatalf("the restarted process counted the expiry its baseline holds: %v, %v", restartedHour, expiryLines(restartedLogs, head))
		}

		var crashed, survived, restartedLines []map[string]any
		for _, line := range linesBefore(crashingLogs, crashedAt, "ci revisions hour") {
			if line["repo"] == repo {
				crashed = append(crashed, line)
			}
		}
		for _, line := range surviving.lines() {
			if line["repo"] == repo {
				survived = append(survived, line)
			}
		}
		for _, line := range restarted.lines() {
			if line["repo"] == repo {
				restartedLines = append(restartedLines, line)
			}
		}
		chain, ok := windowComplete(append(slices.Clone(crashed), survived...), start, num(hour, "to_seq"))
		if !ok || totalOf(chain, "expired") != 1 || totalOf(chain, "changes") != 1 {
			t.Fatalf("the crashed process's lines and the surviving one's make no complete window counting the change and the expiry once: %v", append(crashed, survived...))
		}
		var end int64
		for _, line := range restartedLines {
			end = max(end, num(line, "to_seq"))
		}
		if end == 0 {
			end = num(hour, "to_seq")
		}
		if _, ok := windowComplete(append(slices.Clone(crashed), restartedLines...), start, end); ok {
			t.Fatalf("the crashed process's lines and its restart's make a complete window across the crash: %v", append(crashed, restartedLines...))
		}
	})

	t.Run("the receipt gone too, the interval stays incomplete", func(t *testing.T) {
		bucket := evidenceBucketConfig()
		bucket.TTL = 5 * time.Second
		r := newRevisionRig(t, bucket)
		r.living(time.Second)
		crashingLogs, restartedLogs := &logtest.Buffer{}, &logtest.Buffer{}
		crashing := process(t, r, crashingLogs)
		crashing.loop.mu.Lock()
		start := int64(crashing.loop.acct.fromSeq)
		crashing.loop.mu.Unlock()
		observeEvidence(t, r.store, o)
		before := crashing.endHour(t)[repo]
		if num(before, "owed_end") != 1 {
			t.Fatalf("the crashing process's last hour is %v, want the head's revision owed at its end", before)
		}
		crashedAt := crashingLogs.Len()
		crashing.stop()
		r.awaitPast(t, r.store, head)
		if outcome, err := r.skewed(t, 0).expireHead(testwait.Context(t), head); err != nil || outcome != expiryWritten {
			t.Fatalf("the sweep answered %v, %v", outcome, err)
		}
		r.awaitSnapshot(t, head, "the bucket's MaxAge to remove the receipt", func(snap headSnapshot) bool { return snap.frontier == 0 })

		restartedStore := r.reopen(t)
		restarted := r.startAccountedTo(t, restartedStore, RevisionLoopConfig{}, restartedLogs)
		seq, _, err := r.writer.RecordAnswer(t.Context(), ReadAnswerOf(head, cievidence.ReadPoint{ReadAt: time.Now()}, []contracts.CIObservation{capturedRunAt(t, "completed")}, nil))
		if err != nil {
			t.Fatal(err)
		}
		snap := r.snapshot(t, head)
		if snap.source.Seq != seq || snap.source.Ledger.Changes != 1 || snap.source.Ledger.Expired != 0 || snap.source.Ledger.After != "" {
			t.Fatalf("the read of the head now made %+v, want a new series of its one change that follows no receipt and claims no expiry", snap.source.Ledger)
		}
		after := restarted.endHour(t)[repo]
		if num(after, "expired") != 0 || num(after, "changes") != 1 || num(after, "owed_start") != 0 || !balanced(after) {
			t.Fatalf("the restarted process's hour is %v, want the one change and no expiry invented", after)
		}
		if lines := append(linesBefore(crashingLogs, crashedAt, "ci revision expired"), loggedLines(restartedLogs, "ci revision expired")...); len(lines) != 0 {
			t.Fatalf("an expiry no process's watch read was logged: %v", lines)
		}
		var lines []map[string]any
		for _, line := range append(linesBefore(crashingLogs, crashedAt, "ci revisions hour"), restarted.lines()...) {
			if line["repo"] == repo {
				lines = append(lines, line)
			}
		}
		if _, ok := windowComplete(lines, start, num(after, "to_seq")); ok {
			t.Fatalf("the lines across the crash make a complete window, though the expiry's evidence is gone: %v", lines)
		}
	})
}

// newStateRig is a rig for a row of TestTheAccountingStateTable: a store and a writer of a short
// lifetime, and a loop whose setting is off, accounting.
func newStateRig(t *testing.T, bucket jetstream.KeyValueConfig, lifetime time.Duration) (*revisionRig, *accounted) {
	t.Helper()
	r := newRevisionRig(t, bucket)
	r.living(lifetime)
	return r, r.startAccounted(t, r.store, RevisionLoopConfig{})
}

// endedTimeouts is a clock whose every timeout has already ended, so each call bounded by one
// fails as a call no answer reaches.
type endedTimeouts struct{ clock.Clock }

func (endedTimeouts) WithTimeout(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	return context.WithDeadline(ctx, time.Unix(0, 0))
}

// entryOf is the newest message of subject in the evidence bucket's stream as the loop's watch
// would deliver it.
func (r *revisionRig) entryOf(t *testing.T, subject string) kvwatch.Entry {
	t.Helper()
	stream, err := r.js.Stream(t.Context(), evidenceStream)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := stream.GetLastMsgForSubject(t.Context(), subject)
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	return kvwatch.Entry{Key: strings.TrimPrefix(msg.Subject, "$KV."+cievidence.EvidenceBucketName+"."), Value: msg.Data, Revision: msg.Sequence, Created: msg.Time}
}

// sentEntry is a sending state of the head of key whose ledger is ledger, at revision, as the watch
// delivers it.
func sentEntry(t *testing.T, key string, revision uint64, ledger headLedger) kvwatch.Entry {
	t.Helper()
	data, err := json.Marshal(sentValue{Kind: sentKind, Series: ledger.Series, Ledger: ledger})
	if err != nil {
		t.Fatal(err)
	}
	return kvwatch.Entry{Key: "head." + key + "." + sentKey, Value: data, Revision: revision, Created: time.Now()}
}

// The accounting and expiry of one head (Lists named before code, "State tables"), on a real NATS
// server, with lifetimes of seconds since each stored time is the server's: each row's transitions
// commit through the head fence, and the loop's accounting counts only what its watch delivers.
// Only a winning transition counts, each owed revision of an expired series counts once, no line
// balances negative and no interval is falsely complete.
func TestTheAccountingStateTable(t *testing.T) {
	o := capturedRunAt(t, "queued")
	head, repo := evidenceHead(o), repoOf(o)

	t.Run("two sweeps, one effect", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
		observeEvidence(t, r.store, o)
		r.awaitPast(t, r.store, head)
		sweepers := []*Store{r.skewed(t, 0), r.skewed(t, 0)}
		outcomes := make(chan expiryOutcome, len(sweepers))
		for _, sweeper := range sweepers {
			go func() {
				outcome, err := sweeper.expireHead(context.Background(), head)
				if err != nil {
					t.Error(err)
				}
				outcomes <- outcome
			}()
		}
		written := 0
		for range sweepers {
			if testwait.Receive(t, "a sweep's outcome", outcomes) == expiryWritten {
				written++
			}
		}
		if written != 1 {
			t.Fatalf("%d sweeps wrote the receipt, want one", written)
		}
		testwait.Until(t, "the expiry line", func() (bool, bool) { return true, len(expiryLines(r.logs, head)) == 1 })
		if line := a.endHour(t)[repo]; num(line, "expired") != 1 || line["complete"] != true || !balanced(line) || len(expiryLines(r.logs, head)) != 1 {
			t.Fatalf("two sweeps left the hour %v and %d expiry lines, want one expiry counted once", line, len(expiryLines(r.logs, head)))
		}
	})

	t.Run("a sweep then a change: the receipt wins", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
		observeEvidence(t, r.store, o)
		old := r.awaitPast(t, r.store, head)
		if outcome, err := r.store.expireHead(testwait.Context(t), head); err != nil || outcome != expiryWritten {
			t.Fatalf("the sweep answered %v, %v", outcome, err)
		}
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		snap := r.snapshot(t, head)
		if snap.source.Series == old.source.Series || snap.source.Ledger.After != old.source.Series || snap.source.Ledger.Changes != 1 ||
			snap.source.AskReason == "" || snap.source.Complete {
			t.Fatalf("the change after the receipt left %+v asking %q, want a new incomplete series after %s that asks a read", snap.source.Ledger, snap.source.AskReason, old.source.Series)
		}
		if receipt := r.receiptOf(t, head, old.source.Series); receipt.Count != 1 {
			t.Fatalf("the old series' receipt is %+v, want its one revision", receipt)
		}
		if line := a.endHour(t)[repo]; num(line, "changes") != 2 || num(line, "expired") != 1 || num(line, "owed_end") != 1 || line["complete"] != true || !balanced(line) {
			t.Fatalf("the hour is %v, want two changes, one expired and one owed", line)
		}
	})

	t.Run("a change then a sweep: the newer pre-deadline change wins", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), 4*time.Second)
		observeEvidence(t, r.store, o)
		first := r.snapshot(t, head)
		testwait.Until(t, "a second past the change", func() (bool, bool) { return true, time.Since(first.sourceTime) > 1200*time.Millisecond })
		// The sweeper's clock reads three seconds ahead, so it judges the series due; a change commits
		// between its read and its write, before the deadline.
		sweeper := r.skewed(t, 3*time.Second)
		streams := r.fence(sweeper)
		streams.beforeNext(func() error { return r.store.Record(context.Background(), capturedRunAt(t, "in_progress")) })
		outcome, err := sweeper.expireHead(testwait.Context(t), head)
		snap := r.snapshot(t, head)
		if err != nil || outcome != expiryNone || snap.receipt != nil || snap.source.Series != first.source.Series || !snap.due.After(first.due) {
			t.Fatalf("the sweep answered %v, %v and left %+v, want the series living past its new deadline", outcome, err, snap.source.Ledger)
		}
		if line := a.endHour(t)[repo]; num(line, "expired") != 0 || num(line, "changes") != 2 || line["complete"] != true {
			t.Fatalf("the hour is %v, want two changes and no expiry", line)
		}
	})

	t.Run("a source proposal stamped before the deadline and held past it", func(t *testing.T) {
		cluster := testnats.StartCluster(t, 3)
		conn := bustest.Connect(t, cluster.Servers[0].URL())
		t.Cleanup(conn.Close)
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: cievidence.EvidenceBucketName, History: 1, Storage: jetstream.FileStorage, Replicas: 3}); err != nil {
			t.Fatal(err)
		}
		cluster.MoveStreamLeader(t, evidenceStream, 0)
		legacy, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		handle, err := bus.OpenKeyValue(t.Context(), conn, legacy, cievidence.EvidenceBucketName)
		if err != nil {
			t.Fatal(err)
		}
		store := openStore(t, conn, WithEvidenceBucket(handle))
		store.lifetime = 4 * time.Second
		if _, _, err := store.changeEvidence(testwait.Context(t), head, foldRuns([]contracts.CIObservation{o})); err != nil {
			t.Fatal(err)
		}
		first, err := store.readHead(testwait.Context(t), head)
		if err != nil {
			t.Fatal(err)
		}
		// The sweep judges at the old deadline, while its waits still use the real clock.
		// Keep the hold short: a freeze past a Raft election timeout can elect a new stream or
		// metadata leader, dropping the held write or leaving a read unanswered.
		sweeper := openStore(t, conn, WithEvidenceBucket(handle),
			WithClock(clocktest.WithNow(clock.Real(), func() time.Time { return first.due })))
		sweeper.lifetime = store.lifetime
		conflicts := make(chan error)
		continueSweep := make(chan struct{})
		resumeSweep := sync.OnceFunc(func() { close(continueSweep) })
		defer resumeSweep()
		var firstConflict sync.Once
		sweeper.fenceHook = func(_ cievidence.Head, err error) {
			firstConflict.Do(func() {
				conflicts <- err
				<-continueSweep
			})
		}
		// The leader stamps the proposal after this call starts, so this is a strict lower bound.
		proposing := time.Now()
		if !proposing.After(first.sourceTime) {
			t.Fatalf("the proposal's earliest stamp %s is not after the source's stamp %s", proposing, first.sourceTime)
		}
		release := cluster.HoldReplicatingFilteredWrite(t, evidenceStream, evidenceSubject(head, sourceKeyPrefix+first.source.Series), evidenceFilter(head))
		defer release()
		held := time.Now()
		if !held.Before(first.due) {
			t.Fatalf("the hold began at %s, at or after the deadline %s: the row needs a proposal stamped before it", held, first.due)
		}
		done := make(chan expiryOutcome, 1)
		go func() {
			outcome, err := sweeper.expireHead(context.Background(), head)
			if err != nil {
				t.Error(err)
			}
			done <- outcome
		}()
		if code := apiErrorCode(testwait.Receive(t, "the sweep's refusal while the proposal is held", conflicts)); code != jetstream.JSErrCodeStreamWrongLastSequenceConstant {
			t.Fatalf("the sweep's receipt was refused with code %d, want 10164", code)
		}
		release()
		// The hold freezes metadata traffic too. Let replication and any election finish before
		// the sweep reads again: this row tests the proposal's stored time, not a cluster outage.
		cluster.AwaitReady(t)
		resumeSweep()
		if outcome := testwait.Receive(t, "the sweep once the proposal landed", done); outcome != expiryNone {
			t.Fatalf("the sweep answered %v, want nothing written: the held proposal carried the series past the deadline", outcome)
		}
		snap, err := store.readHead(testwait.Context(t), head)
		if err != nil {
			t.Fatal(err)
		}
		if snap.receipt != nil || snap.source.Series != first.source.Series || !snap.sourceTime.Before(first.due) || !snap.due.After(first.due) {
			t.Fatalf("the series is %+v stored at %s with deadline %s, want it living on the proposal stamped before %s", snap.source.Ledger, snap.sourceTime, snap.due, first.due)
		}
	})

	for _, w := range lateWriters {
		t.Run("a write the leader stamps after the deadline it continues, through "+w.name, func(t *testing.T) {
			r, a := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
			observeEvidence(t, r.store, o)
			old := r.awaitPast(t, r.store, head)
			if err := w.write(t, r, capturedRunAt(t, "in_progress")); err != nil {
				t.Fatal(err)
			}
			snap := r.snapshot(t, head)
			receipt := r.receiptOf(t, head, old.source.Series)
			if receipt.Excluded == nil || receipt.Count != 1 || receipt.Revisions[0] != (owedRange{old.source.Seq, old.source.Seq}) || receipt.Seq != old.source.Seq ||
				receipt.Ledger.Changes != 1 || receipt.Ledger.Expired != 1 || !receipt.ExpiredAt.Equal(old.due) {
				t.Fatalf("the receipt is %+v, want the post-deadline write left out and the old series' one revision counted once", receipt)
			}
			runs := snap.source.Record.CheckRuns
			if snap.source.Series == old.source.Series || snap.source.Ledger.After != old.source.Series || snap.source.Ledger.Changes != 1 ||
				len(runs) != 1 || runs[0].Status != cievidence.RunInProgress || snap.source.AskReason == "" || snap.source.Seq <= receipt.Excluded.Seq {
				t.Fatalf("the late input left %+v with %d runs, want it the first change of a new series that asks a read", snap.source.Ledger, len(runs))
			}
			if line := a.endHour(t)[repo]; num(line, "changes") != 2 || num(line, "expired") != 1 || num(line, "owed_end") != 1 || line["complete"] != true || !balanced(line) {
				t.Fatalf("the hour is %v, want the late input counted once, as the new series' change, and the old revision expired once", line)
			}
		})
	}

	t.Run("a first send the leader stamps after the deadline it continues", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
		observeEvidence(t, r.store, o)
		old := r.awaitPast(t, r.store, head)
		rev, ok, err := r.skewed(t, -2*time.Second).startSend(testwait.Context(t), head)
		if err != nil || ok {
			t.Fatalf("the send whose first-send write landed after the deadline answered %+v, %t, %v; want nothing to publish", rev.owedRange, ok, err)
		}
		receipt := r.receiptOf(t, head, old.source.Series)
		if receipt.Excluded == nil || receipt.Count != 1 || receipt.Ledger.Expired != 1 || receipt.Ledger.Published.total() != 0 {
			t.Fatalf("the receipt is %+v, want the post-deadline first send left out and its revision counted expired once", receipt)
		}
		if line := a.endHour(t)[repo]; num(line, "expired") != 1 || published(line) != 0 || line["complete"] != true || !balanced(line) {
			t.Fatalf("the hour is %v, want one expired and nothing published", line)
		}
	})

	t.Run("a late writer before the sweep", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
		observeEvidence(t, r.store, o)
		old := r.awaitPast(t, r.store, head)
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		snap := r.snapshot(t, head)
		receipt := r.receiptOf(t, head, old.source.Series)
		if receipt.Excluded != nil || receipt.Count != 1 || snap.source.Ledger.After != old.source.Series || snap.source.Complete || snap.source.AskReason == "" {
			t.Fatalf("the late writer left the receipt %+v and %+v, want the old series expired, then a new incomplete series that asks a read", receipt, snap.source.Ledger)
		}
		if line := a.endHour(t)[repo]; num(line, "changes") != 2 || num(line, "expired") != 1 || line["complete"] != true || !balanced(line) {
			t.Fatalf("the hour is %v, want two changes and one expiry", line)
		}
	})

	completed := capturedRunAt(t, "completed")
	for _, input := range []struct {
		name     string
		give     func(t *testing.T, r *revisionRig) error
		complete bool
		asks     bool
		cause    string
		follow   func(t *testing.T, r *revisionRig, listed uint64)
	}{
		{"an observation through the listener fold", func(t *testing.T, r *revisionRig) error { return r.store.Record(t.Context(), completed) }, false, true, "", nil},
		{"an observation through cistore.Writer", func(t *testing.T, r *revisionRig) error {
			_, err := r.writer.RecordRuns(t.Context(), []contracts.CIObservation{completed})
			return err
		}, false, true, "", nil},
		{"a readable read answer through the listener's store", func(t *testing.T, r *revisionRig) error {
			_, _, err := r.store.RecordAnswer(t.Context(), ReadAnswerOf(head, cievidence.ReadPoint{ReadAt: time.Now()}, []contracts.CIObservation{completed}, nil))
			return err
		}, true, false, "", nil},
		{"a readable read answer through cistore.Writer", func(t *testing.T, r *revisionRig) error {
			_, _, err := r.writer.RecordAnswer(t.Context(), ReadAnswerOf(head, cievidence.ReadPoint{ReadAt: time.Now()}, []contracts.CIObservation{completed}, nil))
			return err
		}, true, false, "", nil},
		{"an unreadable read answer through cistore.Writer", func(t *testing.T, r *revisionRig) error {
			// Dispatch reads the boundary before it reads GitHub (EvidenceSeq): the due series'
			// sequence, which the receipt the answer writes over that series does not pass.
			boundary, err := r.writer.EvidenceSeq(t.Context(), head)
			if err != nil {
				return err
			}
			_, err = r.writer.RecordUnreadable(t.Context(), head, boundary, "GitHub answered 404 Not Found")
			return err
		}, false, true, "GitHub answered 404 Not Found", func(t *testing.T, r *revisionRig, listed uint64) {
			// The committing bridge recovered the old pull record's queued run after expiry.
			// That new hold needs one more read; a covered unreadable answer then discharges it.
			asks, err := r.writer.Asks(t.Context())
			if err != nil || len(asks) != 1 || asks[0].Head != head || asks[0].Revision <= listed {
				t.Fatalf("the late unreadable answer left the read requests %+v (%v), want its request renewed past %d", asks, err, listed)
			}
			boundary, err := r.writer.EvidenceSeq(t.Context(), head)
			if err != nil {
				t.Fatal(err)
			}
			series := r.snapshot(t, head).source.Series
			if _, err := r.writer.RecordUnreadable(t.Context(), head, boundary, "GitHub answered 404 Not Found"); err != nil {
				t.Fatal(err)
			}
			if err := r.writer.DoneAsking(t.Context(), head, asks[0].Revision); err != nil {
				t.Fatal(err)
			}
			snap := r.snapshot(t, head)
			if snap.source.Series != series || snap.source.AskReason != "" || snap.source.Complete || snap.source.Unreadable != "GitHub answered 404 Not Found" {
				t.Fatalf("the covered unreadable follow-up left series %s asking %q, complete %t, unreadable %q; want the same series %s discharged with its cause",
					snap.source.Series, snap.source.AskReason, snap.source.Complete, snap.source.Unreadable, series)
			}
			if _, err := r.store.kv().GetFromLeader(t.Context(), cievidence.AskKey(head)); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("the covered unreadable follow-up left a request at AskKey: %v", err)
			}
			if asks, err := r.writer.Asks(t.Context()); err != nil || len(asks) != 0 {
				t.Fatalf("the listing after the unreadable follow-up is %+v (%v), want no request", asks, err)
			}
		}},
	} {
		t.Run("a late input: "+input.name, func(t *testing.T) {
			r, _ := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
			observeEvidence(t, r.store, o)
			// The head's first observation made its first series, which asked a read. That request
			// is deleted at the revision the writer lists it at, as its answer deletes it, so a
			// request the bucket holds after the late input is the late input's own.
			asks, err := r.writer.Asks(t.Context())
			if err != nil || len(asks) != 1 || asks[0].Head != head {
				t.Fatalf("the head's first observation left the read requests %+v (%v), want its one", asks, err)
			}
			if err := r.writer.DoneAsking(t.Context(), head, asks[0].Revision); err != nil {
				t.Fatal(err)
			}
			old := r.awaitPast(t, r.store, head)
			if err := input.give(t, r); err != nil {
				t.Fatal(err)
			}
			snap := r.snapshot(t, head)
			if receipt := r.receiptOf(t, head, old.source.Series); receipt.Count != 1 {
				t.Fatalf("the old series' receipt is %+v, want its one revision", receipt)
			}
			if snap.source.Series == old.source.Series || snap.source.Ledger.Changes != 1 || snap.source.Complete != input.complete ||
				(snap.source.AskReason != "") != input.asks || snap.source.Unreadable != input.cause {
				t.Fatalf("the late input made %+v (complete %t, asking %q, unreadable %q), want a new series complete %t, asking %t, with cause %q",
					snap.source.Ledger, snap.source.Complete, snap.source.AskReason, snap.source.Unreadable, input.complete, input.asks, input.cause)
			}
			_, err = r.store.kv().Legacy().Get(cievidence.AskKey(head))
			if asked := err == nil; asked != input.asks {
				t.Fatalf("the late input asked a read: %t (%v), want %t", asked, err, input.asks)
			}
			if input.follow != nil {
				input.follow(t, r, asks[0].Revision)
			}
		})
	}

	t.Run("an acknowledgement and an expiry in both orders", func(t *testing.T) {
		for _, ackFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("acknowledgement first %t", ackFirst), func(t *testing.T) {
				r, a := newStateRig(t, evidenceBucketConfig(), 4*time.Second)
				observeEvidence(t, r.store, o)
				rev, ok, err := r.store.startSend(testwait.Context(t), head)
				if err != nil || !ok {
					t.Fatalf("start the send: %t %v", ok, err)
				}
				first := r.snapshot(t, head)
				testwait.Until(t, "a second past the change", func() (bool, bool) { return true, time.Since(first.sourceTime) > 1200*time.Millisecond })
				sweeper := r.skewed(t, 3*time.Second)
				if ackFirst {
					r.fence(sweeper).beforeNext(func() error {
						_, err := r.store.ackSend(context.Background(), head, rev, false, false)
						return err
					})
					if outcome, err := sweeper.expireHead(testwait.Context(t), head); err != nil || outcome != expiryWritten {
						t.Fatalf("the sweep after the acknowledgement answered %v, %v", outcome, err)
					}
				} else {
					r.fence(r.store).beforeNext(func() error {
						_, err := sweeper.expireHead(context.Background(), head)
						return err
					})
					if committed, err := r.store.ackSend(testwait.Context(t), head, rev, false, false); err != nil || committed {
						t.Fatalf("the acknowledgement after the expiry answered %t, %v; want nothing committed", committed, err)
					}
					if line := r.logs.Lines("ci revision acknowledged after its expiry"); !strings.Contains(line, head.SHA) {
						t.Fatalf("the late acknowledgement was not logged late:\n%s", r.logs.String())
					}
				}
				receipt := r.receiptOf(t, head, first.source.Series)
				if receipt.Ledger.Published.total()+receipt.Ledger.Expired != 1 || (receipt.Ledger.Published.total() == 1) != ackFirst {
					t.Fatalf("the receipt's ledger counts %d published and %d expired, want the one revision once, %s", receipt.Ledger.Published.total(), receipt.Ledger.Expired,
						map[bool]string{true: "published", false: "expired"}[ackFirst])
				}
				if line := a.endHour(t)[repo]; published(line)+num(line, "expired") != 1 || line["complete"] != true || !balanced(line) {
					t.Fatalf("the hour is %v, want the revision counted once", line)
				}
			})
		}
	})

	t.Run("a crash before the receipt, after it, and between a publish and its mark", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
		r.makeStream(t, nil)
		observeEvidence(t, r.store, o)
		rev, _, err := r.store.startSend(testwait.Context(t), head)
		if err != nil {
			t.Fatal(err)
		}
		// The stream stored the revision; the process crashed before it marked it.
		if _, err := r.js.PublishMsg(t.Context(), &natsgo.Msg{Subject: cievidence.HeadSubject(head), Data: rev.text}, jetstream.WithMsgID(revisionMsgID(head, rev.Seq))); err != nil {
			t.Fatal(err)
		}
		old := r.awaitPast(t, r.store, head)
		crashed := r.skewed(t, 0)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		r.fence(crashed).beforeNext(func() error {
			cancel()
			return context.Canceled
		})
		if _, err := crashed.expireHead(ctx, head); err == nil {
			t.Fatal("the sweep that crashed before its receipt answered no error")
		}
		if pending := r.snapshot(t, head); pending.receipt != nil || len(pending.owed()) != 1 {
			t.Fatalf("a crash before the receipt left %+v, want the revision still owed", pending.owed())
		}
		lost := r.skewed(t, 0)
		r.fence(lost).afterNext(func() error { return context.DeadlineExceeded })
		if outcome, err := lost.expireHead(testwait.Context(t), head); err != nil || outcome != expiryNone {
			t.Fatalf("the sweep whose receipt's acknowledgement was lost answered %v, %v; want it to find its own receipt", outcome, err)
		}
		receipt := r.receiptOf(t, head, old.source.Series)
		if receipt.Count != 1 || receipt.Revisions[0] != rev.owedRange || receipt.Ledger.Published.total() != 0 {
			t.Fatalf("the receipt is %+v, want the published but unmarked revision counted expired while owed", receipt)
		}
		if again, err := r.skewed(t, 0).expireHead(testwait.Context(t), head); err != nil || again != expiryNone {
			t.Fatalf("a sweep again answered %v, %v", again, err)
		}
		testwait.Until(t, "the expiry line", func() (bool, bool) { return true, len(expiryLines(r.logs, head)) == 1 })
		if line := a.endHour(t)[repo]; num(line, "expired") != 1 || line["complete"] != true || !balanced(line) || len(expiryLines(r.logs, head)) != 1 {
			t.Fatalf("the hour is %v, want the receipt counted once", line)
		}
	})

	t.Run("a receipt write that loses its compare-and-swap", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
		observeEvidence(t, r.store, o)
		r.awaitPast(t, r.store, head)
		loser, winner := r.skewed(t, 0), r.skewed(t, 0)
		conflicts := 0
		loser.fenceHook = func(cievidence.Head, error) { conflicts++ }
		r.fence(loser).beforeNext(func() error {
			_, err := winner.expireHead(context.Background(), head)
			return err
		})
		if outcome, err := loser.expireHead(testwait.Context(t), head); err != nil || outcome != expiryNone || conflicts != 1 {
			t.Fatalf("the sweep that lost its compare-and-swap answered %v, %v after %d conflicts, want nothing written after one", outcome, err, conflicts)
		}
		testwait.Until(t, "the expiry line", func() (bool, bool) { return true, len(expiryLines(r.logs, head)) == 1 })
		if line := a.endHour(t)[repo]; num(line, "expired") != 1 || len(expiryLines(r.logs, head)) != 1 {
			t.Fatalf("the hour is %v, want one expiry", line)
		}
	})

	t.Run("a full bucket", func(t *testing.T) {
		bucket := evidenceBucketConfig()
		bucket.MaxBytes = 64 << 10
		r, a := newStateRig(t, bucket, 2*time.Second)
		observeEvidence(t, r.store, o)
		rev, _, err := r.store.startSend(testwait.Context(t), head)
		if err != nil {
			t.Fatal(err)
		}
		for n := 0; ; n++ {
			if _, err := r.evidence.Put(t.Context(), fmt.Sprintf("filler.%d", n), make([]byte, 1<<10)); err != nil {
				break
			}
		}
		if committed, err := r.store.ackSend(testwait.Context(t), head, rev, false, false); err == nil || committed {
			t.Fatalf("the acknowledgement in a full bucket answered %t, %v; want it refused", committed, err)
		}
		if snap := r.snapshot(t, head); len(snap.owed()) != 1 || snap.ledger().Published.total() != 0 {
			t.Fatalf("the refused acknowledgement left %+v owing %+v, want nothing counted and the revision owed", snap.ledger(), snap.owed())
		}
		r.awaitPast(t, r.store, head)
		// The receipt takes the place of the source series' message it replaces, which is larger, so
		// the bucket at its byte limit takes it.
		if outcome, err := r.store.expireHead(testwait.Context(t), head); err != nil || outcome != expiryWritten {
			t.Fatalf("the sweep in the full bucket answered %v, %v", outcome, err)
		}
		if receipt := r.receiptOf(t, head, rev.series); receipt.Count != 1 || receipt.Ledger.Published.total() != 0 {
			t.Fatalf("the receipt is %+v, want the unacknowledged revision counted expired once", receipt)
		}
		if line := a.endHour(t)[repo]; num(line, "expired") != 1 || published(line) != 0 || !balanced(line) {
			t.Fatalf("the hour is %v, want the refused acknowledgement counted nowhere and the expiry once", line)
		}
	})

	t.Run("a source the bucket's MaxAge removed unswept", func(t *testing.T) {
		bucket := evidenceBucketConfig()
		bucket.TTL = 2 * time.Second
		r, a := newStateRig(t, bucket, time.Hour)
		observeEvidence(t, r.store, o)
		r.awaitSnapshot(t, head, "the bucket's MaxAge to remove the head's state", func(snap headSnapshot) bool { return snap.frontier == 0 })
		a.sweep(t)
		testwait.Until(t, "the ghost let go", func() (bool, bool) {
			a.loop.mu.Lock()
			defer a.loop.mu.Unlock()
			return true, a.loop.rows[indexKey(head)] == nil
		})
		line := a.endHour(t)[repo]
		reasons, _ := line["incomplete"].([]any)
		if line["complete"] != false || !slices.Contains(reasons, any("expiry outcome missing")) || num(line, "expired") != 0 || num(line, "owed_end") != 0 ||
			len(expiryLines(r.logs, head)) != 0 {
			t.Fatalf("the hour is %v, want it incomplete for the missing expiry outcome, with no expiry counted or logged", line)
		}
	})

	t.Run("a receipt kept through the series made again", func(t *testing.T) {
		r, _ := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
		observeEvidence(t, r.store, o)
		first := r.awaitPast(t, r.store, head)
		if _, err := r.store.expireHead(testwait.Context(t), head); err != nil {
			t.Fatal(err)
		}
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		second := r.awaitPast(t, r.store, head)
		if _, err := r.store.expireHead(testwait.Context(t), head); err != nil {
			t.Fatal(err)
		}
		if a, b := r.receiptOf(t, head, first.source.Series), r.receiptOf(t, head, second.source.Series); a.Count != 1 || b.Count != 1 || b.Seq <= a.Seq {
			t.Fatalf("the receipts are %+v and %+v, want both kept, each with its series' revision", a, b)
		}
	})

	t.Run("two next series made at once", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
		observeEvidence(t, r.store, o)
		old := r.awaitPast(t, r.store, head)
		if _, err := r.store.expireHead(testwait.Context(t), head); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		errs := make(chan error, 2)
		for _, w := range headWriters {
			go func() {
				<-start
				run := o
				run.CheckRunID += uint64(len(w.name)) * 100
				errs <- w.write(context.Background(), r, run)
			}()
		}
		close(start)
		for range headWriters {
			if err := testwait.Receive(t, "a writer of the next series", errs); err != nil {
				t.Fatal(err)
			}
		}
		snap := r.snapshot(t, head)
		ids := map[int64]bool{}
		for _, run := range snap.source.Record.CheckRuns {
			ids[run.ID] = true
		}
		if snap.source.Ledger.After != old.source.Series || snap.source.Ledger.Changes != 2 ||
			!ids[int64(o.CheckRunID)+int64(len(headWriters[0].name))*100] || !ids[int64(o.CheckRunID)+int64(len(headWriters[1].name))*100] {
			t.Fatalf("two writers after the receipt made %+v with the runs %v, want one series of both changes", snap.source.Ledger, ids)
		}
		if line := a.endHour(t)[repo]; num(line, "changes") != 3 || num(line, "expired") != 1 || line["complete"] != true || !balanced(line) {
			t.Fatalf("the hour is %v, want three changes and one expiry", line)
		}
	})

	t.Run("a receipt delivered twice", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
		observeEvidence(t, r.store, o)
		old := r.awaitPast(t, r.store, head)
		if _, err := r.store.expireHead(testwait.Context(t), head); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the expiry line", func() (bool, bool) { return true, len(expiryLines(r.logs, head)) == 1 })
		entry := r.entryOf(t, evidenceSubject(head, sourceKeyPrefix+old.source.Series))
		for range 2 {
			revisionIndex{a.loop}.Apply(entry, kvwatch.Read{})
		}
		if line := a.endHour(t)[repo]; num(line, "expired") != 1 || len(expiryLines(r.logs, head)) != 1 || line["complete"] != true {
			t.Fatalf("the receipt delivered again left the hour %v and %d expiry lines, want one expiry", line, len(expiryLines(r.logs, head)))
		}
	})

	t.Run("a transition skipped across an hour and within one", func(t *testing.T) {
		_, a := newStateRig(t, evidenceBucketConfig(), time.Hour)
		const key = "skip-org.skip-repo.0123456789abcdef0123456789abcdef01234567"
		const skipRepo = "skip-org/skip-repo"
		index := revisionIndex{a.loop}
		next := func() uint64 {
			a.loop.mu.Lock()
			defer a.loop.mu.Unlock()
			return a.loop.acct.applied + 1
		}
		ledger := func(transition uint64, changes, joined uint64, peak uint8) headLedger {
			return headLedger{Series: "skipped", Transition: transition, Predecessor: transition - 1, Changes: changes, Joined: joined, Mode: modeJoining,
				Owed: []owedRange{{1, 1}}, Peak: peakOwed{Joining: peak}, Delta: ledgerDelta{Kind: transitionJoin, Op: fmt.Sprint(transition)}}
		}
		// Within one segment: the transition after the one applied is missed, and the next shows it.
		index.Apply(sentEntry(t, key, next(), ledger(1, 1, 0, 1)), kvwatch.Read{})
		index.Apply(sentEntry(t, key, next(), ledger(3, 3, 2, 2)), kvwatch.Read{})
		line := a.endHour(t)[skipRepo]
		if line["complete"] != true || num(line, "changes") != 3 || num(line, "joined") != 2 || num(line, "most_owed_joining") != 2 {
			t.Fatalf("a transition missed within the hour left %v, want it placed: complete, its counts recovered and the series' peak named", line)
		}
		// Across an hour: the last transition applied was in the hour before.
		index.Apply(sentEntry(t, key, next(), ledger(5, 5, 4, 2)), kvwatch.Read{})
		line = a.endHour(t)[skipRepo]
		reasons, _ := line["incomplete"].([]any)
		if line["complete"] != false || !slices.Contains(reasons, any("skipped transition")) {
			t.Fatalf("a transition missed across the hour left %v, want the hour incomplete", line)
		}
	})

	t.Run("a complete startup scan during lease renewals", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.makeStream(t, nil)
		durable := r.durable(t)
		holder := r.startAccountedTo(t, r.reopen(t), RevisionLoopConfig{Revisions: r.js, Send: true}, &logtest.Buffer{})
		observeEvidence(t, r.store, runOn(t, shaA, 0))
		r.receive(t, durable, 1)
		r.awaitSnapshot(t, evidenceHead(runOn(t, shaA, 0)), "the first revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
		renew := func() {
			holder.fake.AwaitArmedAt(t, "the lease's renewal", holder.fake.Now().Add(revisionLeaseRenew))
			holder.fake.Advance(revisionLeaseRenew)
		}
		renew()
		joiner := r.startAccountedTo(t, r.reopen(t), RevisionLoopConfig{}, &logtest.Buffer{})
		renew()
		observeEvidence(t, r.store, runOn(t, shaA, 1))
		r.receive(t, durable, 1)
		r.awaitSnapshot(t, evidenceHead(runOn(t, shaA, 0)), "the second revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
		renew()
		line := joiner.endHour(t)[repo]
		if line["complete"] != true || !balanced(line) || num(line, "changes") != 1 || published(line) != 1 || num(line, "from_seq") < num(line, "baseline_seq") {
			t.Fatalf("the joiner's hour is %v, want complete from its baseline, counting the one change and publication after it", line)
		}
	})

	t.Run("a read again and the bucket made again", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), time.Hour)
		observeEvidence(t, r.store, o)
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		snap := r.snapshot(t, head)
		index := revisionIndex{a.loop}
		source := r.entryOf(t, evidenceSubject(head, sourceKeyPrefix+snap.source.Series))
		a.loop.mu.Lock()
		read := kvwatch.Read{Epoch: 1, LastSeq: a.loop.acct.applied}
		a.loop.mu.Unlock()
		index.BeginRead(read)
		index.Apply(source, read)
		index.CompleteRead(read)
		line := a.endHour(t)[repo]
		if line["complete"] != true || num(line, "changes") != 2 || num(line, "joined") != 1 || num(line, "owed_end") != 1 {
			t.Fatalf("the read again left the hour %v, want its two changes counted once", line)
		}
		recreated := kvwatch.Read{Epoch: 2, Recreated: true}
		index.BeginRead(recreated)
		reset := testwait.Until(t, "the reset's line", func() (map[string]any, bool) {
			for _, line := range a.lines() {
				if reasons, _ := line["incomplete"].([]any); slices.Contains(reasons, any("bucket reset")) {
					return line, true
				}
			}
			return nil, false
		})
		if reset["complete"] != false {
			t.Fatalf("the segment the bucket's recreation ended is %v, want it incomplete", reset)
		}
		index.Apply(source, recreated)
		index.CompleteRead(recreated)
		if line := a.endHour(t)[repo]; line["complete"] != true || num(line, "changes") != 0 || num(line, "owed_start") != 1 || num(line, "owed_end") != 1 {
			t.Fatalf("the hour after the new baseline is %v, want complete from it, counting nothing again", line)
		}
	})

	t.Run("a read a write overtook, and a head the stream no longer holds", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), time.Hour)
		observeEvidence(t, r.store, o)
		key := indexKey(head)
		testwait.Until(t, "the head's row", func() (bool, bool) {
			a.loop.mu.Lock()
			defer a.loop.mu.Unlock()
			row := a.loop.rows[key]
			return true, row != nil && row.count == 1
		})
		const ghostKey = "ghost-org.ghost-repo.0123456789abcdef0123456789abcdef01234567"
		const ghostRepo = "ghost-org/ghost-repo"
		a.loop.mu.Lock()
		ghost := sentEntry(t, ghostKey, a.loop.acct.applied+1, headLedger{Series: "ghost", Transition: 1, Changes: 1, Mode: modeJoining,
			Owed: []owedRange{{1, 1}}, Peak: peakOwed{Joining: 1}, Delta: ledgerDelta{Kind: transitionChange, Op: "ghost"}})
		a.loop.mu.Unlock()
		revisionIndex{a.loop}.Apply(ghost, kvwatch.Read{})

		// The read reaches the head's one message only after a change replaced it, and the watch
		// delivers the change after the read: the index's lock holds that delivery back. The ghost's
		// row names a head the stream holds nothing of.
		a.loop.mu.Lock()
		read := kvwatch.Read{Epoch: 1, LastSeq: a.loop.acct.applied}
		a.loop.read++
		a.loop.beginReadLocked(read)
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		a.loop.completeReadLocked(read)
		kept, ghostLost := a.loop.rows[key] != nil, a.loop.rows[ghostKey] == nil
		a.loop.mu.Unlock()
		missing := func(sha string) int {
			n := 0
			for _, line := range loggedLines(r.logs, "ci revision expiry outcome missing") {
				if line["sha"] == sha {
					n++
				}
			}
			return n
		}
		if !kept || missing(head.SHA) != 0 {
			t.Errorf("the read let the head's row go (kept %t) with %d missing-outcome lines, though the stream holds its change past the read", kept, missing(head.SHA))
		}
		if !ghostLost || missing("0123456789abcdef0123456789abcdef01234567") != 1 {
			t.Errorf("the read kept the ghost's row (lost %t) with %d missing-outcome lines, though the stream holds nothing of it", ghostLost, missing("0123456789abcdef0123456789abcdef01234567"))
		}
		testwait.Until(t, "the change delivered after the read", func() (bool, bool) {
			a.loop.mu.Lock()
			defer a.loop.mu.Unlock()
			row := a.loop.rows[key]
			return true, row != nil && row.counts.changes == 2
		})
		lines := a.endHour(t)
		if line := lines[repo]; line["complete"] != true || !balanced(line) || num(line, "changes") != 2 || num(line, "joined") != 1 || num(line, "owed_end") != 1 {
			t.Errorf("the head's hour is %v, want complete, counting each of its two changes once", line)
		}
		reasons, _ := lines[ghostRepo]["incomplete"].([]any)
		if lines[ghostRepo]["complete"] != false || !slices.Contains(reasons, any("expiry outcome missing")) || num(lines[ghostRepo], "owed_end") != 0 {
			t.Errorf("the ghost's hour is %v, want it incomplete for the missing expiry outcome", lines[ghostRepo])
		}
	})

	t.Run("a read that finds only another series' receipt", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
		observeEvidence(t, r.store, o)
		r.awaitPast(t, r.store, head)
		if outcome, err := r.store.expireHead(testwait.Context(t), head); err != nil || outcome != expiryWritten {
			t.Fatalf("the sweep of the due series answered %v, %v", outcome, err)
		}
		key := indexKey(head)
		testwait.Until(t, "the receipt applied", func() (bool, bool) {
			a.loop.mu.Lock()
			defer a.loop.mu.Unlock()
			row := a.loop.rows[key]
			return true, row != nil && row.expired
		})
		// The row names an earlier series of the head that owes a revision, which the stream holds
		// nothing of: the receipt the stream holds is of the series the head had since.
		a.loop.mu.Lock()
		const gone = "a series the stream no longer holds"
		a.loop.rows[key] = &revisionRow{head: head, series: gone, count: 1, owed: [2]owedRange{{1, 1}}, segment: a.loop.acct.segment}
		a.loop.repoLocked(repo).owed++
		read := kvwatch.Read{Epoch: 1, LastSeq: a.loop.acct.applied}
		a.loop.read++
		a.loop.beginReadLocked(read)
		a.loop.completeReadLocked(read)
		lost := a.loop.rows[key] == nil
		a.loop.mu.Unlock()
		missing := 0
		for _, line := range loggedLines(r.logs, "ci revision expiry outcome missing") {
			if line["sha"] == head.SHA && line["series"] == gone {
				missing++
			}
		}
		if !lost || missing != 1 {
			t.Fatalf("the read kept the row of a series the stream holds nothing of (lost %t, %d missing-outcome lines), on another series' receipt", lost, missing)
		}
	})

	t.Run("a read whose leader check fails", func(t *testing.T) {
		r, a := newStateRig(t, evidenceBucketConfig(), time.Hour)
		const ghostKey = "ghost-org.ghost-repo.0123456789abcdef0123456789abcdef01234567"
		const ghostRepo = "ghost-org/ghost-repo"
		a.loop.mu.Lock()
		ghost := sentEntry(t, ghostKey, a.loop.acct.applied+1, headLedger{Series: "ghost", Transition: 1, Changes: 1, Mode: modeJoining,
			Owed: []owedRange{{1, 1}}, Peak: peakOwed{Joining: 1}, Delta: ledgerDelta{Kind: transitionChange, Op: "ghost"}})
		a.loop.mu.Unlock()
		revisionIndex{a.loop}.Apply(ghost, kvwatch.Read{})
		// Every leader read the completed read makes ends at once, as a read that no answer reaches.
		a.loop.mu.Lock()
		answering := r.store.clock
		r.store.clock = endedTimeouts{answering}
		read := kvwatch.Read{Epoch: 1, LastSeq: a.loop.acct.applied}
		a.loop.read++
		a.loop.beginReadLocked(read)
		a.loop.completeReadLocked(read)
		kept := a.loop.rows[ghostKey] != nil
		r.store.clock = answering
		a.loop.mu.Unlock()
		if !kept {
			t.Fatal("the read let the row go though its leader check never answered")
		}
		line := a.endHour(t)[ghostRepo]
		reasons, _ := line["incomplete"].([]any)
		if line["complete"] != false || !slices.Contains(reasons, any("series unconfirmed")) {
			t.Fatalf("the hour of a row whose series no leader read confirmed is %v, want it incomplete for the unconfirmed series", line)
		}
		// With no read since, the row is as unproven in the next hour.
		line = a.endHour(t)[ghostRepo]
		reasons, _ = line["incomplete"].([]any)
		if line["complete"] != false || !slices.Contains(reasons, any("series unconfirmed")) {
			t.Fatalf("the next hour of the row no read has confirmed since is %v, want it incomplete for the unconfirmed series", line)
		}
		// A read whose leader answers finds nothing of the series and lets the row go; the hour it
		// falls in still spans the time the row stood unproven.
		a.loop.mu.Lock()
		read = kvwatch.Read{Epoch: 1, LastSeq: a.loop.acct.applied}
		a.loop.read++
		a.loop.beginReadLocked(read)
		a.loop.completeReadLocked(read)
		_, unproven := a.loop.acct.unconfirmed[ghostKey]
		lost := a.loop.rows[ghostKey] == nil
		a.loop.mu.Unlock()
		line = a.endHour(t)[ghostRepo]
		reasons, _ = line["incomplete"].([]any)
		if !lost || unproven || !slices.Contains(reasons, any("expiry outcome missing")) {
			t.Fatalf("the read whose leader answered left the row (lost %t, still unconfirmed %t) and the hour %v, want the row lost for its missing outcome", lost, unproven, line)
		}
	})

	t.Run("a rolling overlap", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.makeStream(t, nil)
		durable := r.durable(t)
		logs1, logs2, logs3, logs4 := &logtest.Buffer{}, &logtest.Buffer{}, &logtest.Buffer{}, &logtest.Buffer{}
		old := r.startAccountedTo(t, r.reopen(t), RevisionLoopConfig{Revisions: r.js, Send: true}, logs1)
		old.loop.mu.Lock()
		start := int64(old.loop.acct.fromSeq)
		old.loop.mu.Unlock()
		observeEvidence(t, r.store, runOn(t, shaA, 0))
		r.receive(t, durable, 1)
		// The first acknowledgement sets the eligibility boundary; the old process's lines name it
		// once its watch applied it.
		r.awaitSnapshot(t, evidenceHead(runOn(t, shaA, 0)), "the first revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
		testwait.Until(t, "the old process's view of the eligibility boundary", func() (bool, bool) {
			old.loop.mu.Lock()
			defer old.loop.mu.Unlock()
			return true, !old.loop.acct.publishing.EligibleFrom.IsZero()
		})
		joining := r.startAccountedTo(t, r.reopen(t), RevisionLoopConfig{}, logs2)
		joining.loop.mu.Lock()
		cut := joining.loop.acct.startCut
		joining.loop.mu.Unlock()
		testwait.Until(t, "the old process to split at the joining one's checkpoint", func() (bool, bool) {
			old.loop.mu.Lock()
			defer old.loop.mu.Unlock()
			return true, old.loop.acct.fromSeq == cut
		})
		// A change and its acknowledgement while both run.
		observeEvidence(t, r.store, runOn(t, shaA, 1))
		r.receive(t, durable, 1)
		r.awaitSnapshot(t, evidenceHead(runOn(t, shaA, 0)), "both revisions marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
		old.stop()
		// A third process joins with its checkpoint; a fourth writes none.
		third := r.startAccountedTo(t, r.reopen(t), RevisionLoopConfig{}, logs3)
		third.loop.mu.Lock()
		cut3 := third.loop.acct.startCut
		third.loop.mu.Unlock()
		testwait.Until(t, "the joining process to split at the third's checkpoint", func() (bool, bool) {
			joining.loop.mu.Lock()
			defer joining.loop.mu.Unlock()
			return true, joining.loop.acct.fromSeq == cut3
		})
		quiet := r.reopen(t)
		quiet.cutHook = func() bool { return false }
		missing := r.startAccountedTo(t, quiet, RevisionLoopConfig{}, logs4)
		joining.endHour(t)
		missing.endHour(t)
		third.endHour(t)

		var all []map[string]any
		for _, a := range []*accounted{old, joining, third, missing} {
			for _, line := range a.lines() {
				if line["repo"] == repo {
					all = append(all, line)
				}
			}
		}
		var end int64
		for _, line := range joining.lines() {
			end = max(end, num(line, "to_seq"))
		}
		chain, ok := windowComplete(all, start, end)
		if !ok || totalOf(chain, "changes") != 2 || totalOf(chain, "published") != 2 {
			t.Fatalf("the segments of the overlap do not concatenate into a complete window from %d to %d counting both changes and publications once: %v\n%v", start, end, chain, all)
		}
		if chain[0]["process"] != old.loop.holder || num(chain[0], "to_seq") != int64(cut) || num(chain[0], "checkpoint") != int64(cut) {
			t.Fatalf("the window starts with %v, want the old process's line ending at the checkpoint %d", chain[0], cut)
		}
		// The process whose checkpoint is missing shares no boundary with the others: no window runs
		// from the old process's start through its lines alone.
		missing.loop.mu.Lock()
		baseline := int64(missing.loop.acct.baseline)
		missing.loop.mu.Unlock()
		var withoutJoiner []map[string]any
		for _, line := range all {
			if line["process"] == old.loop.holder || line["process"] == missing.loop.holder {
				withoutJoiner = append(withoutJoiner, line)
			}
		}
		var missingEnd int64
		for _, line := range missing.lines() {
			missingEnd = max(missingEnd, num(line, "to_seq"))
		}
		if _, ok := windowComplete(withoutJoiner, start, missingEnd); ok {
			t.Fatalf("the old process's lines and those of a process with no checkpoint (baseline %d) make a complete window: %v", baseline, withoutJoiner)
		}
	})
}

// A read confirms a row only by a value of the row's own series. The row's series has left the
// stream with no receipt, and a read whose leader check failed kept the row unconfirmed. The head's
// next series then lives and expires where the watch sees none of it, so the next read delivers that
// series' receipt alone: it must leave the row unread, for the leader check that finds its series
// gone.
func TestAReceiptOfAnotherSeriesConfirmsNoRow(t *testing.T) {
	bucket := evidenceBucketConfig()
	bucket.TTL = 4 * time.Second
	r := newRevisionRig(t, bucket)
	r.living(time.Second)
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	key := indexKey(head)
	observeEvidence(t, r.store, o)
	first := r.snapshot(t, head)
	firstEntry := r.entryOf(t, evidenceSubject(head, sourceKeyPrefix+first.source.Series))
	loop := &RevisionLoop{store: r.store, clock: r.store.clock, log: r.store.logger.Slog(), rows: map[string]*revisionRow{},
		acct: accounts{counting: true, repos: map[string]*repoAccount{}}}
	loop.read++
	loop.applyHeadLocked(firstEntry, key, true, head)
	loop.startSegmentLocked(time.Now(), firstEntry.Revision, 0)
	r.awaitSnapshot(t, head, "the first series to leave the stream", func(s headSnapshot) bool { return s.sourceAt == 0 })

	answering := r.store.clock
	r.store.clock = endedTimeouts{answering}
	loop.read++
	loop.completeReadLocked(kvwatch.Read{})
	r.store.clock = answering
	if _, ok := loop.acct.unconfirmed[key]; !ok || loop.rows[key] == nil {
		t.Fatalf("the read whose leader check failed left the row %+v, want it kept unconfirmed", loop.rows[key])
	}

	observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
	later := r.awaitPast(t, r.store, head)
	if later.source.Series == first.source.Series {
		t.Fatalf("the second change continued the first series %s, want a new one", first.source.Series)
	}
	if outcome, err := r.store.expireHead(t.Context(), head); err != nil || outcome != expiryWritten {
		t.Fatalf("the sweep of the second series answered %v, %v", outcome, err)
	}
	receipt := r.entryOf(t, evidenceSubject(head, sourceKeyPrefix+later.source.Series))
	loop.read++
	loop.applyHeadLocked(receipt, key, true, head)
	loop.completeReadLocked(kvwatch.Read{})
	_, unproven := loop.acct.unconfirmed[key]
	if row := loop.rows[key]; row != nil || unproven {
		t.Fatalf("the read that found only the second series' receipt kept the first series' row %+v (unconfirmed %t), want it lost", row, unproven)
	}
	loop.endSegmentLocked(time.Now(), receipt.Revision, 0, 0)
	var line map[string]any
	for _, l := range loggedLines(r.logs, "ci revisions hour") {
		if l["repo"] == repoOf(o) {
			line = l
		}
	}
	reasons, _ := line["incomplete"].([]any)
	if line["complete"] != false || !slices.Contains(reasons, any("expiry outcome missing")) || num(line, "owed_end") != 0 {
		t.Fatalf("the hour the first series was lost in is %v, want it incomplete for the missing expiry outcome, owing nothing", line)
	}
}

// An expiry whose read of the evidence stream's leader draws no answer, as a read sent across a
// leader election does, sends that read again and writes the due series' receipt within its
// RecordWait: the lost read costs one read limit (bus.ReadAgain), not the whole wait. The sweep's
// store reaches the server through a relay that drops its first STREAM.MSG.GET of the evidence
// stream once the series is due. The rig's store and its loop keep a direct connection, so the
// loop's watch counts the receipt as it counts any other, and no read of theirs is the one dropped.
func TestAnExpiryWhoseEvidenceReadIsLostStillWritesItsReceipt(t *testing.T) {
	o := capturedRunAt(t, "queued")
	head, repo := evidenceHead(o), repoOf(o)
	r, a := newStateRig(t, evidenceBucketConfig(), 2*time.Second)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET."+evidenceStream)
	relayed := testnats.Connect(t, relay.URL())
	t.Cleanup(relayed.Close)
	legacy, err := relayed.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	handle, err := bus.OpenKeyValue(t.Context(), relayed, legacy, cievidence.EvidenceBucketName)
	if err != nil {
		t.Fatalf("open the evidence bucket through the relay: %v", err)
	}
	sweeper := openStore(t, relayed, WithEvidenceBucket(handle))
	sweeper.logger = logging.NewWithWriter("test", r.logs)
	sweeper.lifetime = r.store.lifetime
	observeEvidence(t, r.store, o)
	old := r.awaitPast(t, r.store, head)

	relay.Arm(1)
	start := time.Now()
	outcome, err := sweeper.expireHead(testwait.Context(t), head)
	took := time.Since(start)
	if err != nil || outcome != expiryWritten {
		t.Fatalf("the sweep whose first read of the evidence stream was lost answered %v, %v after %s; want its receipt written", outcome, err, took)
	}
	if took >= RecordWait {
		t.Fatalf("the sweep took %s, want it within its RecordWait of %s", took, RecordWait)
	}
	resent := loggedLines(r.logs, "envoy nats stream request unanswered; sending it again")
	if sends := relay.Sent(); sends < 2 || len(resent) != 1 || num(resent[0], "sent") != 1 {
		t.Fatalf("the relay saw %d reads of the evidence stream and the sweep logged %v; want the dropped read sent again once", sends, resent)
	}
	receipt := r.receiptOf(t, head, old.source.Series)
	if receipt.Series != old.source.Series || receipt.Excluded != nil || receipt.Count != 1 || len(receipt.Revisions) != 1 ||
		receipt.Revisions[0] != (owedRange{old.source.Seq, old.source.Seq}) || receipt.Seq != old.source.Seq ||
		receipt.Ledger.Changes != 1 || receipt.Ledger.Expired != 1 || !receipt.ExpiredAt.Equal(old.due) {
		t.Fatalf("the receipt is %+v, want the series' one revision counted expired once at its deadline %s", receipt, old.due)
	}
	testwait.Until(t, "the expiry line", func() (bool, bool) { return true, len(expiryLines(r.logs, head)) == 1 })
	if line := a.endHour(t)[repo]; num(line, "changes") != 1 || num(line, "expired") != 1 || num(line, "owed_end") != 0 || line["complete"] != true ||
		!balanced(line) || len(expiryLines(r.logs, head)) != 1 {
		t.Fatalf("the hour is %v with %d expiry lines, want the one change expired once", line, len(expiryLines(r.logs, head)))
	}
}
