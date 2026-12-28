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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func writerJS(t *testing.T, conn *natsgo.Conn) natsgo.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return js
}

func TestAWriterRecordSettlesThroughTheListenersSummaryLoop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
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
	if _, err := writer.RecordHeadRuns(ctx, contracts.CIHead{Owner: owner, Repo: repo, Number: number, SHA: sha}, cistore.HeadListing{Suites: []contracts.CIObservation{{
		Owner:      owner,
		Repo:       repo,
		Number:     number,
		SHA:        sha,
		SuiteID:    "9001",
		AppID:      "15368",
		Status:     "completed",
		Conclusion: "success",
		ObservedAt: "2026-09-07T03:01:05Z",

		SuiteNoRuns: true,
	}}}); err != nil {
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

func TestOpenWriterFailsAndCreatesNothingWithoutTheBucket(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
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

// If this test fails because it is brittle, delete it.
func TestCarriesHeadReadsWhetherTheBucketsRecordCarriesTheHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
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

// A head that a marked record of a finished run carries under one spelling of its repository's
// name is answered carried with AskedWaits where the record under the asked spelling holds an older
// run of the check still running and no webhook marked it, as a read written under that spelling
// leaves it: only the other spelling's record carries the head, and the listener asks no read of
// this one. Where a webhook marked the asked record, which then carries the head itself, or the
// bucket holds no record under the asked spelling, it is answered carried without AskedWaits. Each
// answer is the same where the scan of the head's keys left the asked record out, as a scan does
// whose watch delivers a rewrite of that key after its first nil (bus.KeyValue.WatchKeys). The
// controls are a CarriesHead that never sets AskedWaits, and one that reads no asked record its
// scan left out.
func TestCarriesHeadSaysWhetherTheAskedRecordWaitsOnARunItDoesNotCarry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	store := openListener(t, client.Conn)
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")), cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}
	omitting, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")), cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the writer whose scans leave the asked record out: %v", err)
	}
	omitting.LeaveAskedKeyOutOfCarriesHeadScans()
	const owner, repo = "example-org", "example-repo"
	build := func(owner, repo, number string, id uint64, status, conclusion string) contracts.CIObservation {
		return contracts.CIObservation{Owner: owner, Repo: repo, Number: number, SHA: fmt.Sprintf("%040s", number), CheckName: "build",
			CheckRunID: id, Status: status, Conclusion: conclusion, ObservedAt: "2026-12-01T09:00:00Z"}
	}
	for _, c := range []struct {
		name   string
		number string
		write  func(running contracts.CIObservation) error
		want   bool
	}{
		{"an asked record no webhook marked", "60", func(running contracts.CIObservation) error {
			_, err := writer.RecordHeadRuns(ctx, contracts.CIHead{Owner: running.Owner, Repo: running.Repo, Number: running.Number, SHA: running.SHA},
				cistore.HeadListing{Runs: []contracts.CIObservation{running}})
			return err
		}, true},
		{"an asked record a webhook marked", "61", func(running contracts.CIObservation) error {
			return store.Record(ctx, running)
		}, false},
		{"no asked record", "62", func(contracts.CIObservation) error { return nil }, false},
	} {
		if err := store.Record(ctx, build("Example-Org", "Example-Repo", c.number, 8, "completed", "success")); err != nil {
			t.Fatalf("%s: record the other spelling's finished run as a webhook: %v", c.name, err)
		}
		running := build(owner, repo, c.number, 7, "in_progress", "")
		if err := c.write(running); err != nil {
			t.Fatalf("%s: record the asked spelling's running run: %v", c.name, err)
		}
		for _, w := range []struct {
			scan   string
			writer *cistore.Writer
		}{{"its whole scan", writer}, {"a scan that left the asked record out", omitting}} {
			carriage, err := w.writer.CarriesHead(owner, repo, c.number, running.SHA)
			if err != nil || !carriage.Carried || carriage.AskedWaits != c.want {
				t.Fatalf("%s, from %s: CarriesHead = %+v (%v), want carried, AskedWaits %t", c.name, w.scan, carriage, err, c.want)
			}
		}
	}
}

func TestCarriesHeadEndsItsReadsWithinOneRecordWait(t *testing.T) {
	t.Parallel()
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
	fake := clocktest.New(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	writer, err := cistore.OpenWriter(conn, writerJS(t, conn), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")), cistore.WithWriterClock(fake))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}
	leader.Arm(1 << 30)
	direct.Arm(1 << 30)

	type answer struct {
		carriage cistore.Carriage
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		carriage, err := writer.CarriesHead(owner, repo, number, sha)
		answered <- answer{carriage, err}
	}()
	testwait.Until(t, "a read of the record to reach an unanswered relay", func() (int, bool) {
		sent := leader.Sent() + direct.Sent()
		return sent, sent > 0
	})
	end := fake.Now().Add(cistore.RecordWait)
	fake.Set(end.Add(-time.Nanosecond))
	if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(end) {
		t.Fatalf("CarriesHead's deadline just before RecordWait = %v, want only %s", armed, end)
	}
	select {
	case got := <-answered:
		t.Fatalf("CarriesHead answered %+v before RecordWait", got)
	default:
	}
	fake.Set(end)
	got := testwait.Receive(t, "CarriesHead to end its unanswered read of the record", answered)
	if !errors.Is(got.err, context.DeadlineExceeded) || got.carriage != (cistore.Carriage{}) {
		t.Fatalf("CarriesHead over a read the bucket never answers = %+v (%v), want nothing carried and RecordWait's context.DeadlineExceeded", got.carriage, got.err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the writer before counting reads: %v", err)
	}
	if sent := leader.Sent(); sent != 1 {
		t.Fatalf("the record was read %d times from the stream's leader, want once", sent)
	}
	if sent := direct.Sent(); sent != 0 {
		t.Fatalf("the record was read %d times from any copy, want no direct reads", sent)
	}
}

func TestAWriterReportsWhetherTheObservationChangedTheRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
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

// If this test fails because it is brittle, delete it.
func TestConcurrentCallersOfOneHeadEachReportTheirOwnChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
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

	recordSuite := func() (bool, error) {
		return writer.RecordHeadRuns(ctx, contracts.CIHead{Owner: owner, Repo: repo, Number: number, SHA: sha}, cistore.HeadListing{Suites: []contracts.CIObservation{newSuite}})
	}
	callers := []func() (bool, error){
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{newRun}) },
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{newRun}) },
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{held}) },
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{held}) },
		recordSuite,
		recordSuite,
	}
	const wantChanged = 2

	answers := make([]bool, len(callers))
	failures := make([]error, len(callers))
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
