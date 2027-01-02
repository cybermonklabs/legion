package cistore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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
	"github.com/sjawhar/envoy/internal/testnats"
)

func writerJS(t *testing.T, conn *natsgo.Conn) natsgo.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return js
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
func TestReadHeadReadsWhetherTheBucketsRecordCarriesTheHead(t *testing.T) {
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
			_, err := store.Record(ctx, contracts.CIObservation{Owner: owner, Repo: repo, Number: "41", SHA: sha, CheckName: "build",
				CheckRunID: 7, Status: "completed", Conclusion: "success", ObservedAt: "2026-09-07T03:01:00Z"})
			return err
		}, true, true},
		{"a commit status alone", "42", func(sha string) error {
			head := contracts.CIHead{Owner: owner, Repo: repo, Number: "42", SHA: sha}
			_, err := writer.RecordHeadEvidence(ctx, head, nil, []contracts.StatusObservation{{
				Owner: owner, Repo: repo, Number: "42", SHA: sha, Context: "ci",
				State: "success", CreatedAt: "2026-11-30T05:32:00Z",
			}})
			return err
		}, false, false},
		{"a completed suite that holds nothing", "43", func(sha string) error {
			_, err := store.RecordSuite(ctx, suite("43", sha, "15368", "success", true))
			return err
		}, false, true},
		{"GitHub Actions' suite of a fork waiting for approval", "44", func(sha string) error {
			_, err := store.RecordSuite(ctx, suite("44", sha, "15368", "action_required", true))
			return err
		}, true, true},
		{"another App's action_required suite", "45", func(sha string) error {
			_, err := store.RecordSuite(ctx, suite("45", sha, "777", "action_required", true))
			return err
		}, false, true},
		{"GitHub Actions' action_required suite that lists its pull request", "46", func(sha string) error {
			_, err := store.RecordSuite(ctx, suite("46", sha, "15368", "action_required", false))
			return err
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
			if _, err := store.Record(ctx, contracts.CIObservation{Owner: owner, Repo: repo, Number: "49", SHA: sha, CheckName: "build",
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
		written := time.Now().Truncate(time.Millisecond)
		if err := c.write(sha); err != nil {
			t.Fatalf("%s: write the record: %v", c.name, err)
		}
		record, err := writer.ReadHead(owner, repo, c.number, sha)
		if err != nil || record.Carried != c.want || record.Overflowed != (c.number == "47") {
			t.Fatalf("%s: ReadHead = %+v (%v), want carried %t, overflowed %t", c.name, record.Carriage, err, c.want, c.number == "47")
		}
		var stored cistore.State
		if record.Found {
			entry, err := ciBucket(t, client.Conn).Get(testnats.Context(t), cistore.Key(owner, repo, c.number, sha))
			if err != nil {
				t.Fatalf("%s: read the stored record: %v", c.name, err)
			}
			if err := json.Unmarshal(entry.Value(), &stored); err != nil {
				t.Fatalf("%s: decode the stored record: %v", c.name, err)
			}
		}
		if stored.Webhook != c.marked {
			t.Fatalf("%s: the record has the webhook mark: %t, want %t", c.name, stored.Webhook, c.marked)
		}
		if c.marked && stored.WebhookAt < written.UnixMilli() {
			t.Fatalf("%s: the record's mark is at %s, before the write at %s", c.name, time.UnixMilli(stored.WebhookAt), written)
		}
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
