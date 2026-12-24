package cistore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// openListener provisions the server conn reaches unless a provisioning ran there already
// (bustest.Fixture), so the store's open finds the CI bucket.
// It opens the listener's store with its own options (one copy, an hour's TTL, the test's IO
// timeout clock) and then the caller's, so an explicit WithClock replaces the default for tests
// that move time, and waits for its cache watcher, which a writer does not have.
func openListener(t *testing.T, conn *natsgo.Conn, options ...cistore.Option) *cistore.Store {
	t.Helper()
	defaults := []cistore.Option{cistore.WithTTL(time.Hour), cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))}
	store, err := cistore.Open(t.Context(), bustest.Fixture(conn), logging.New("listener"), append(defaults, options...)...)
	if err != nil {
		t.Fatalf("open the listener's cistore: %v", err)
	}
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the listener's cache is not ready: %v", err)
	}
	return store
}

// writerJS is the legacy JetStream context a row hands a writer it opens on conn
// (cistore.OpenWriter): its requests wait as long as testnats.MaxWait says, where a bus client's
// own context (bus.Client.JS) waits the product's ten seconds, so a KV call of the writer's that
// takes no context is answered late on a loaded machine rather than failed.
func writerJS(t *testing.T, conn *natsgo.Conn) natsgo.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return js
}

// A writer's record reaches a settlement, not only a key: it writes a check run and a check suite
// of one head into the bucket with no watcher of its own, and the listener's store sees them
// through its cache watcher and its real summary loop publishes the head's settlement. The record
// lands under cistore.Key, the key the listener's own store writes, so the two processes share one
// record per head rather than each keeping its own. The writer, the listener's store and its loop
// run at cmd/listener's debounce and tick on one fake clock the test moves (loopClock).
func TestAWriterRecordSettlesThroughTheListenersSummaryLoop(t *testing.T) {
	ctx := context.Background()
	_, uri := testnats.Start(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	c := newLoopClock()
	store := openListener(t, client.Conn, c.options()...)
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")), cistore.WithWriterClock(c.fake))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}

	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	sub, err := client.Conn.SubscribeSync("notifications.github." + owner + "." + repo + ".pr." + number + ".checks")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Unsubscribe()
	loopCtx, loopCancel := context.WithCancel(ctx)
	defer loopCancel()
	cistore.StartSummaryLoop(loopCtx, store, client, loopDebounce, loopTick,
		metrics.New().NewGauge("held", ""), logging.New("loop"))

	if _, err := writer.RecordRuns(ctx, []contracts.CIObservation{{
		Owner:      owner,
		Repo:       repo,
		Number:     number,
		SHA:        sha,
		CheckName:  "build",
		CheckRunID: 7,
		URL:        "https://github.com/example-org/example-repo/runs/7",
		Status:     "completed",
		Conclusion: "success",
		ObservedAt: "2026-09-07T03:01:00Z",
	}}); err != nil {
		t.Fatalf("the writer's check run: %v", err)
	}
	if _, err := writer.RecordSuite(ctx, contracts.CIObservation{
		Owner:      owner,
		Repo:       repo,
		Number:     number,
		SHA:        sha,
		SuiteID:    "9001",
		AppID:      "15368",
		Status:     "completed",
		Conclusion: "success",
		ObservedAt: "2026-09-07T03:01:05Z",
	}); err != nil {
		t.Fatalf("the writer's check suite: %v", err)
	}

	c.settle(t, store, client.Conn, cistore.Key(owner, repo, number, sha))
	msg := nextMsg(t, sub, "the settlement of the writer's head")
	var env contracts.Envelope
	if err := json.Unmarshal(msg.Data, &env); err != nil {
		t.Fatalf("the settlement is not JSON: %v", err)
	}
	var sum cistore.Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		t.Fatalf("the settlement's payload is not JSON: %v\n%s", err, env.Payload)
	}
	if sum.Kind != "checks" || sum.SHA != sha || sum.Passed.Count != 1 || sum.Failed.Count != 0 {
		t.Fatalf("settlement = %+v, want one passing check of %s", sum, sha)
	}

	// Read straight from the bucket, which is where the listener's store writes the head's record
	// too: one key per head, whichever process wrote it.
	raw, err := ciBucket(t, client.Conn).Get(testnats.Context(t), cistore.Key(owner, repo, number, sha))
	if err != nil {
		t.Fatalf("get the head's record under cistore.Key: %v", err)
	}
	var state cistore.State
	if err := json.Unmarshal(raw.Value(), &state); err != nil {
		t.Fatalf("the record is not JSON: %v", err)
	}
	if _, ok := state.Checks["build"]; !ok {
		t.Fatalf("the record holds no build check: %+v", state)
	}
	if _, ok := state.Suites["9001"]; !ok {
		t.Fatalf("the record holds no check suite: %+v", state)
	}
}

// A writer binds an existing bucket and creates none: on a server that holds no CI bucket,
// OpenWriter fails with what bus.OpenKeyValue gives and leaves the bucket unmade, so the
// provisioning step stays the one maker of the bucket, its age and its copies. The server is
// provisioned by no one, and the client connects to it as it stands.
func TestOpenWriterFailsAndCreatesNothingWithoutTheBucket(t *testing.T) {
	_, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()

	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")))
	if !errors.Is(err, natsgo.ErrBucketNotFound) {
		t.Fatalf("OpenWriter without the bucket = %v, want %v", err, natsgo.ErrBucketNotFound)
	}
	if writer != nil {
		t.Fatalf("OpenWriter returned a writer for a bucket that is not there: %+v", writer)
	}
	streams, err := jetstream.New(client.Conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := streams.KeyValue(testnats.Context(t), bus.CIStateBucket); !errors.Is(err, jetstream.ErrBucketNotFound) {
		t.Fatalf("the CI bucket after the refused OpenWriter: %v, want %v", err, jetstream.ErrBucketNotFound)
	}
}

// CarriesHead answers from the bucket, for a record another store wrote, which this writer's own
// process never wrote and no cache of its own could answer for: false for a head no record is held
// of, for a record that carries nothing on by itself -- commit statuses alone, or a completed suite
// that holds nothing -- and for a record no webhook marked: one Dispatch's read made, and one
// written without the mark, as every record written before it is. It is true for a record a
// webhook wrote that holds a check run, kept by a read of the head written into it, for one whose
// only entry is GitHub Actions' suite waiting for approval with no pull request listed (completed,
// action_required, a fork's, written waiting), which holds the head (suiteHolds) so the listener
// asks reads of it, and for one that overflowed, which no read mends. The same suite listing its
// pull request, and another App's action_required suite, hold nothing. A read of the bucket's
// marks past the revision before each write (ReadMarks) finds the webhook mark, no earlier than
// the write, on every record the listener's webhook route wrote (Store.Record, Store.RecordSuite),
// whether or not it carries its head, and none on a record only the writer's own writes made, the
// overflowed one among them, nor on one written without the mark; CarriesHead says the record
// overflowed for the overflowed record alone. The control for the record written without the mark
// is the rule that a record carries its head unless a read made it, under which that record
// carries its head; the control for the marks is a read that takes every record's last event for
// a mark, marked or not, under which the record of a commit status alone reads marked.
func TestCarriesHeadReadsWhetherTheBucketsRecordCarriesTheHead(t *testing.T) {
	ctx := context.Background()
	_, uri := testnats.Start(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	store := openListener(t, client.Conn)
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")), cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}
	const owner, repo = "example-org", "example-repo"
	suite := func(number, sha, app, conclusion string, listsNoPullRequest bool) contracts.CIObservation {
		return contracts.CIObservation{Owner: owner, Repo: repo, Number: number, SHA: sha, AppID: app, SuiteID: "9" + number,
			Status: "completed", Conclusion: conclusion, ObservedAt: "2026-11-30T05:32:00Z", SuiteListsNoPullRequest: listsNoPullRequest}
	}
	for _, c := range []struct {
		name   string
		number string
		write  func(sha string) error
		want   bool
		marked bool
	}{
		{"no record", "40", func(string) error { return nil }, false, false},
		{"a check run", "41", func(sha string) error {
			return store.Record(ctx, contracts.CIObservation{Owner: owner, Repo: repo, Number: "41", SHA: sha, CheckName: "build",
				CheckRunID: 7, Status: "completed", Conclusion: "success", ObservedAt: "2026-09-07T03:01:00Z"})
		}, true, true},
		{"a commit status alone", "42", func(sha string) error {
			_, err := writer.RecordStatus(ctx, contracts.StatusObservation{Owner: owner, Repo: repo, Number: "42", SHA: sha,
				Context: "ci", State: "success", CreatedAt: "2026-11-30T05:32:00Z"})
			return err
		}, false, false},
		{"a completed suite that holds nothing", "43", func(sha string) error {
			return store.RecordSuite(ctx, suite("43", sha, "15368", "success", true))
		}, false, true},
		{"GitHub Actions' suite of a fork waiting for approval", "44", func(sha string) error {
			return store.RecordSuite(ctx, suite("44", sha, "15368", "action_required", true))
		}, true, true},
		{"another App's action_required suite", "45", func(sha string) error {
			return store.RecordSuite(ctx, suite("45", sha, "777", "action_required", true))
		}, false, true},
		{"GitHub Actions' action_required suite that lists its pull request", "46", func(sha string) error {
			return store.RecordSuite(ctx, suite("46", sha, "15368", "action_required", false))
		}, false, true},
		{"a record that overflowed", "47", func(sha string) error {
			// Job names at the envelope text cap, in a character that costs six bytes in the record:
			// 200 of them pass the record's bound, and the record is written empty, marked overflowed.
			runs := make([]contracts.CIObservation, 0, 200)
			for i := range 200 {
				runs = append(runs, contracts.CIObservation{Owner: owner, Repo: repo, Number: "47", SHA: sha,
					CheckName: fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i), CheckRunID: uint64(1000 + i),
					Status: "completed", Conclusion: "success", ObservedAt: "2026-11-30T05:32:00Z"})
			}
			if _, err := writer.RecordRuns(ctx, runs); !errors.Is(err, bus.ErrTooLarge) {
				return fmt.Errorf("runs past the bound answered %v, want bus.ErrTooLarge", err)
			}
			return nil
		}, true, false},
		{"a check run Dispatch's read wrote", "48", func(sha string) error {
			_, err := writer.RecordRuns(ctx, []contracts.CIObservation{{Owner: owner, Repo: repo, Number: "48", SHA: sha, CheckName: "build",
				CheckRunID: 8, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-30T05:32:00Z"}})
			return err
		}, false, false},
		{"a read of a head written into a record a webhook wrote", "49", func(sha string) error {
			if err := store.Record(ctx, contracts.CIObservation{Owner: owner, Repo: repo, Number: "49", SHA: sha, CheckName: "build",
				CheckRunID: 9, Status: "in_progress", ObservedAt: "2026-11-30T05:32:00Z"}); err != nil {
				return err
			}
			_, err := writer.RecordRuns(ctx, []contracts.CIObservation{{Owner: owner, Repo: repo, Number: "49", SHA: sha, CheckName: "build",
				CheckRunID: 9, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-30T05:40:00Z"}})
			return err
		}, true, true},
		{"a check run in a record written without the webhook mark", "50", func(sha string) error {
			_, err := ciBucket(t, client.Conn).Put(testnats.Context(t), cistore.Key(owner, repo, "50", sha), []byte(`{"owner":"`+owner+`","repo":"`+repo+`","number":"50","sha":"`+sha+`",`+
				`"checks":{"build":{"name":"build","check_run_id":10,"url":"","status":"completed","conclusion":"success","observed_at":"2026-11-29T05:32:00Z"}},`+
				`"suites":{},"last_event_at":1764394320000,"generation":1,"emitted_count":1,"settled_emitted":true,"schema":1}`))
			return err
		}, false, false},
	} {
		sha := fmt.Sprintf("%040s", c.number)
		before, err := writer.ReadMarks(ctx, time.Now(), time.Time{}, cistore.MarksCursor{})
		if err != nil {
			t.Fatalf("%s: read the marks before the write: %v", c.name, err)
		}
		written := time.Now().Truncate(time.Millisecond)
		if err := c.write(sha); err != nil {
			t.Fatalf("%s: write the record: %v", c.name, err)
		}
		carriage, err := writer.CarriesHead(owner, repo, c.number, sha)
		if err != nil || carriage.Carried != c.want || carriage.Overflowed != (c.number == "47") {
			t.Fatalf("%s: CarriesHead = %+v (%v), want carried %t, overflowed %t", c.name, carriage, err, c.want, c.number == "47")
		}
		marks, err := writer.ReadMarks(ctx, time.Now(), time.Time{}, before.Cursor)
		if marked := !marks.Newest.IsZero(); err != nil || marked != c.marked {
			t.Fatalf("%s: the marks past revision %d are %+v (%v), want marked %t", c.name, before.Cursor.Revision, marks, err, c.marked)
		}
		if c.marked && marks.Newest.Before(written) {
			t.Fatalf("%s: the record's mark is at %s, before the write at %s", c.name, marks.Newest, written)
		}
	}
}

// CarriesHead's scan of a head's keys and its reads of their records end together within one
// RecordWait, as its doc says: a read of a record that the bucket never answers is cut where that
// wait ends, with its deadline's error, rather than holding the CI reconcile's pass for a whole
// RequestTimeout on each key. Two relays leave both reads of the head's record unanswered, the read
// from the stream's leader (the stream message get that GetFromLeader sends) and the read from any
// copy (the direct get that Get sends), so the row holds the bound whichever read the writer makes.
// The writer's JetStream context waits the product's RequestTimeout, as the listener's and
// Dispatch's do. The row runs on the real clock and keeps its wall-clock bound, RequestTimeout,
// 6 s past RecordWait, so it stays serial. It fails where CarriesHead reads each key with Get, as it
// does at main and at e9c274cd: Get waits that whole RequestTimeout and then answers its timeout.
func TestCarriesHeadEndsItsReadsWithinOneRecordWait(t *testing.T) {
	_, uri := testnats.Start(t)
	listener := testnats.Connect(t, uri)
	store := openListener(t, listener)
	t.Cleanup(store.StopWatch)
	const owner, repo, number = "example-org", "example-repo", "51"
	sha := fmt.Sprintf("%040s", number)
	if err := store.Record(testnats.Context(t), contracts.CIObservation{Owner: owner, Repo: repo, Number: number, SHA: sha, CheckName: "build",
		CheckRunID: 11, Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z"}); err != nil {
		t.Fatalf("record the head's check run as a webhook: %v", err)
	}
	leader := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.MSG.GET.KV_"+bus.CIStateBucket)
	direct := testnats.StartUnansweredRelayOn(t, leader.URL(),
		"$JS.API.DIRECT.GET.KV_"+bus.CIStateBucket+".$KV."+bus.CIStateBucket+"."+cistore.Key(owner, repo, number, sha))
	conn := testnats.Connect(t, direct.URL())
	js, err := conn.JetStream(natsgo.MaxWait(bus.RequestTimeout))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	writer, err := cistore.OpenWriter(conn, js, logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}
	leader.Arm(1 << 30)
	direct.Arm(1 << 30)

	type answer struct {
		carriage cistore.Carriage
		err      error
		took     time.Duration
	}
	answered := make(chan answer, 1)
	go func() {
		began := time.Now()
		carriage, err := writer.CarriesHead(owner, repo, number, sha)
		answered <- answer{carriage, err, time.Since(began)}
	}()
	got := testwait.Receive(t, "CarriesHead to end its unanswered read of the record", answered)
	if got.took >= bus.RequestTimeout {
		t.Fatalf("CarriesHead took %s over a read the bucket never answers (%v), want it ended within RecordWait, %s, not a read's RequestTimeout, %s",
			got.took, got.err, cistore.RecordWait, bus.RequestTimeout)
	}
	if !errors.Is(got.err, context.DeadlineExceeded) || got.carriage != (cistore.Carriage{}) {
		t.Fatalf("CarriesHead over a read the bucket never answers = %+v (%v), want nothing carried and RecordWait's context.DeadlineExceeded", got.carriage, got.err)
	}
	if sent := leader.Sent(); sent != 1 {
		t.Fatalf("the record was read %d times from the stream's leader, want once", sent)
	}
}

// A writer's RecordRuns says whether the runs changed the head's record, which is what a caller
// counting what its pass mended reports: the first observation of a head with no record changes
// it, the same observation again changes nothing, and an older observation of the same check is
// refused by the record's own rules and changes nothing either.
func TestAWriterReportsWhetherTheObservationChangedTheRecord(t *testing.T) {
	ctx := context.Background()
	_, uri := testnats.Start(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	// The provisioning made the bucket a writer only binds; no cache of this test's own is read,
	// since the writer answers from what it wrote.
	openListener(t, client.Conn)
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")), cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}

	observation := contracts.CIObservation{
		Owner:      "example-org",
		Repo:       "example-repo",
		Number:     "42",
		SHA:        "cccccccccccccccccccccccccccccccccccccccc",
		CheckName:  "build",
		CheckRunID: 7,
		URL:        "https://github.com/example-org/example-repo/runs/7",
		Status:     "completed",
		Conclusion: "success",
		ObservedAt: "2026-09-07T03:01:00Z",
	}
	changed, err := writer.RecordRuns(ctx, []contracts.CIObservation{observation})
	if err != nil {
		t.Fatalf("the first record: %v", err)
	}
	if !changed {
		t.Fatal("the first observation of a head with no record is reported as no change")
	}

	changed, err = writer.RecordRuns(ctx, []contracts.CIObservation{observation})
	if err != nil {
		t.Fatalf("the same record again: %v", err)
	}
	if changed {
		t.Fatal("an observation the record already holds is reported as a change")
	}

	older := observation
	older.ObservedAt = "2026-09-07T02:59:00Z"
	older.Status = "in_progress"
	older.Conclusion = ""
	changed, err = writer.RecordRuns(ctx, []contracts.CIObservation{older})
	if err != nil {
		t.Fatalf("the older record: %v", err)
	}
	if changed {
		t.Fatal("an older observation of the same check is reported as a change")
	}
}

// Concurrent callers of one head are each told what their own observation did, not what the write
// that carried it did. The combiner folds every mutation queued while one caller writes into that
// one compare-and-swap, so a batch carries several callers at once, and one answer for the whole
// batch would tell a caller whose observation the record already held that it mended something --
// which is what the pass counting the records it changed would then count.
//
// Six callers write one head at the same time: two pairs each sending one observation the record
// lacks, and two sending the check run it already holds. Within a pair, whichever of the two the
// combiner applies first changes the record and the other finds its own observation already
// there, so however the six fall into batches and whichever of them writes, exactly the two
// observations new to the record change it and exactly two callers report a change.
func TestConcurrentCallersOfOneHeadEachReportTheirOwnChange(t *testing.T) {
	ctx := context.Background()
	_, uri := testnats.Start(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	// The provisioning made the bucket a writer only binds; the record itself is read out of that
	// bucket below, since a writer keeps no cache to read it from.
	openListener(t, client.Conn)
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")), cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}

	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "dddddddddddddddddddddddddddddddddddddddd"
	)
	held := contracts.CIObservation{
		Owner:      owner,
		Repo:       repo,
		Number:     number,
		SHA:        sha,
		CheckName:  "build",
		CheckRunID: 7,
		Status:     "completed",
		Conclusion: "success",
		ObservedAt: "2026-09-07T03:01:00Z",
	}
	if changed, err := writer.RecordRuns(ctx, []contracts.CIObservation{held}); err != nil || !changed {
		t.Fatalf("seed the record with the check the burst finds it already holding: changed = %v, %v", changed, err)
	}
	newRun := held
	newRun.CheckName = "ci-ok"
	newRun.CheckRunID = 8
	newRun.ObservedAt = "2026-09-07T03:02:00Z"
	newSuite := contracts.CIObservation{
		Owner:      owner,
		Repo:       repo,
		Number:     number,
		SHA:        sha,
		SuiteID:    "9001",
		AppID:      "15368",
		Status:     "completed",
		Conclusion: "success",
		ObservedAt: "2026-09-07T03:02:05Z",
	}

	callers := []func() (bool, error){
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{newRun}) },
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{newRun}) },
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{held}) },
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{held}) },
		func() (bool, error) { return writer.RecordSuite(ctx, newSuite) },
		func() (bool, error) { return writer.RecordSuite(ctx, newSuite) },
	}
	// The two observations the seeded record lacks, which is how many of the six callers can
	// have changed it.
	const wantChanged = 2

	answers := make([]bool, len(callers))
	failures := make([]error, len(callers))
	// Every caller waits on one channel rather than on a sleep, so they reach the record
	// together whatever the machine is doing, and the test waits for all six rather than for a
	// moment by the clock, through the shared wait (testwait.Returns), which names the callers if
	// one never returns.
	start := make(chan struct{})
	var running sync.WaitGroup
	running.Add(len(callers))
	for i, call := range callers {
		go func() {
			defer running.Done()
			<-start
			answers[i], failures[i] = call()
		}()
	}
	close(start)
	testwait.Returns(t, "the six concurrent callers of one head to return", running.Wait)

	changed := 0
	for i, answer := range answers {
		if failures[i] != nil {
			t.Fatalf("caller %d of the burst: %v", i, failures[i])
		}
		if answer {
			changed++
		}
	}
	if changed != wantChanged {
		t.Fatalf("%d of the %d concurrent callers report a change, want %d: only the new run and the new suite were not in the record (%v)",
			changed, len(callers), wantChanged, answers)
	}
	// Both assertions hold whatever order the callers arrive in: the two calls of a pair carry
	// identical observations, so whichever applies first changes the record and the other finds
	// its own observation already there.
	if answers[2] || answers[3] {
		t.Fatalf("a caller whose run the record already held reports a change: %v", answers)
	}
	if answers[0] == answers[1] || answers[4] == answers[5] {
		t.Fatalf("each pair sending one new observation must hold exactly one change: %v", answers)
	}

	raw, err := ciBucket(t, client.Conn).Get(testnats.Context(t), cistore.Key(owner, repo, number, sha))
	if err != nil {
		t.Fatalf("get the head's record: %v", err)
	}
	var state cistore.State
	if err := json.Unmarshal(raw.Value(), &state); err != nil {
		t.Fatalf("the record is not JSON: %v", err)
	}
	if len(state.Checks) != 2 || len(state.Suites) != 1 {
		t.Fatalf("the record holds %+v, want the two checks and the one suite the burst wrote", state)
	}
	for _, name := range []string{held.CheckName, newRun.CheckName} {
		if _, ok := state.Checks[name]; !ok {
			t.Fatalf("the record holds no %s check: %+v", name, state.Checks)
		}
	}
	if _, ok := state.Suites[newSuite.SuiteID]; !ok {
		t.Fatalf("the record holds no %s suite: %+v", newSuite.SuiteID, state.Suites)
	}
}
