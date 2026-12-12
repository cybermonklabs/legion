package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func retentionRepairCases(t *testing.T) {
	t.Helper()
	t.Run("aa-idle-gap-fence", func(t *testing.T) {
		t.Parallel()
		testGapBlocksIdleFence(t)
	})
	for _, name := range []string{
		"b-foreign-dedupe", "c-issue-preparation", "d-log-retries", "g-repair-give-up",
		"h-invalid-foreign", "i-lost-filters", "j-origin-failure-cleanup",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runRetentionCase(t, name)
		})
	}
	t.Run("e-github-max-age", func(t *testing.T) {
		t.Parallel()
		testGitHubRetentionExpiry(t)
	})
	t.Run("f-wake-gap", func(t *testing.T) {
		t.Parallel()
		testWakeRetentionGap(t)
	})
}

type retentionMessage struct {
	subject  string
	raw      json.RawMessage
	envelope []byte
}

func runRetentionCase(t *testing.T, name string) {
	t.Helper()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	feed := capturedFeed(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.ReadDispatchEvent = feed.read
	spec.CheckpointEvery, spec.NakDelay, spec.NakDelayCap = 100*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond
	spec.AckWait = testwait.Remaining(t)
	spec.RankWatch = func(string, []string) bool { return true }
	if name == "g-repair-give-up" {
		spec.GiveUpDeliveries, spec.GiveUpAfter = 2, time.Second
	}
	var preparations, attempts atomic.Int32
	var unprepared atomic.Bool
	if name == "c-issue-preparation" {
		spec.PrepareRepository = func(_ context.Context, issue DispatchIssue) (DispatchIssue, error) {
			if issue.Seq == 6 {
				preparations.Add(1)
			}
			return issue, nil
		}
	}
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		var label string
		switch f := fact.(type) {
		case DispatchIssue:
			if name == "c-issue-preparation" && f.Seq == 6 && preparations.Load() != 1 {
				unprepared.Store(true)
				return Result{}, errors.New("event 6 was applied before preparation")
			}
			if name == "g-repair-give-up" && f.Seq == 7 {
				return Result{}, errors.New("event 7 always fails")
			}
			if name == "j-origin-failure-cleanup" && f.Seq == 4 && attempts.Add(1) == 1 {
				return Result{}, errors.New("event 4 fails once")
			}
			label = fmt.Sprint(f.Seq)
		case ForeignIssue:
			label = fmt.Sprintf("foreign-%d", f.Seq)
		case ProjectUpdated:
			label = fmt.Sprintf("project-%d", f.Seq)
		default:
			return Result{}, fmt.Errorf("unexpected fact %T", fact)
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, label)
		return Result{}, err
	})
	initial, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	stop := runConsumers(t, initial, handler)
	var messages []retentionMessage
	for n := 1; n <= 9; n++ {
		feed.renumbered(t, capturedIssueUpdatedEnvelope(t), int64(n))
		raw, found, err := feed.read(ctx, "CAPTURE-3", int64(n))
		if err != nil || !found {
			t.Fatalf("read event %d: found=%t err=%v", n, found, err)
		}
		raw = editedJSON(t, raw, func(fields map[string]any) {
			fields["seq"], fields["created_at"] = n, nowStamp()
			if name == "c-issue-preparation" && n == 6 {
				payload := fields["payload"].(map[string]any)
				payload["status"], payload["labels"], payload["parent"] = "triage", []string{"legion"}, nil
			}
		})
		subject, key := "notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE-3"
		if name == "b-foreign-dedupe" && n == 5 {
			key = "OTHER-7"
			subject = "notifications.dispatch.issue.OTHER.OTHER-7.issue.updated"
			raw = json.RawMessage(`{"id":5,"issue_key":"OTHER-7","project":"OTHER","seq":5,"type":"issue.updated","created_at":"` + nowStamp() + `","payload":{"key":"OTHER-7","status":"todo","blocked_by":["CAPTURE-3"]}}`)
		}
		if name == "h-invalid-foreign" && n == 8 {
			key = "OTHER-8"
			subject = "notifications.dispatch.issue.OTHER.OTHER-8.issue.updated"
			raw = json.RawMessage(`{"id":8,"issue_key":"OTHER-8","project":"OTHER","seq":8,"type":"issue.updated","created_at":"` + nowStamp() + `","payload":"not an object"}`)
		}
		if name == "i-lost-filters" && n == 5 {
			subject = projectUpdatedSubject("OTH")
			raw = json.RawMessage(`{"id":5,"project":"OTH","seq":5,"type":"project.updated","created_at":"` + nowStamp() + `","payload":{}}`)
		} else {
			feed.store(key, int64(n), raw)
		}
		messages = append(messages, retentionMessage{subject: subject, raw: raw, envelope: envelopeJSON(t, fmt.Sprintf("dispatch-%d", n), "dispatch", string(raw))})
	}
	consumer := dispatchConsumerName(spec.Project)
	for _, message := range messages[:3] {
		publish(t, js, message.subject, message.envelope)
	}
	waitDelivered(t, stream, consumer)
	testwait.Eventually(t, "the first three events were checkpointed", func() bool { return storedStreamSeq(t, pool, consumer) == 3 })
	if name == "i-lost-filters" {
		if err := initial.SetRankProjects(ctx, []string{"OTH"}); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	if err := stream.DeleteConsumer(ctx, consumer); err != nil {
		t.Fatal(err)
	}
	for _, message := range messages[3:] {
		publish(t, js, message.subject, message.envelope)
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(9)); err != nil {
		t.Fatal(err)
	}
	if name == "j-origin-failure-cleanup" {
		var event repairEvent
		if err := json.Unmarshal(messages[3].raw, &event); err != nil {
			t.Fatal(err)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		message := record.IntakeMessage{Project: spec.Project, Consumer: consumer, Origin: record.IntakeOriginStream,
			Subject: messages[3].subject, StreamSeq: 4, StoredAt: event.CreatedAt, Payload: messages[3].raw}
		if _, err := record.NewStore().NoteFailure(ctx, tx, message, 1, "unrelated stream failure", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var logReads atomic.Int32
	third, release := make(chan struct{}), make(chan struct{})
	var entered, released sync.Once
	spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
		read := logReads.Add(1)
		if name == "d-log-retries" && read <= 2 {
			return nil, errors.New("Dispatch log is temporarily unavailable")
		}
		if name == "d-log-retries" {
			entered.Do(func() { close(third) })
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
			}
		}
		page := []json.RawMessage{}
		for i, message := range messages {
			if int64(i+1) > after && len(page) < limit {
				page = append(page, message.raw)
			}
		}
		return page, nil
	}
	reopened, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, reopened, handler)()
	defer released.Do(func() { close(release) })
	if name == "d-log-retries" {
		select {
		case <-third:
		case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
			t.Fatal("the log read did not reach its third attempt")
		}
		position, err := reopened.DispatchPosition(ctx)
		if err != nil || !position.Gap || position.Reached(9) {
			t.Fatalf("after two failed reads position=%+v err=%v, want unresolved gap", position, err)
		}
		released.Do(func() { close(release) })
	}
	want := []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}
	if name == "b-foreign-dedupe" {
		want[4] = "foreign-5"
	}
	if name == "i-lost-filters" {
		want[4] = "project-5"
	}
	if name == "g-repair-give-up" {
		want = slices.Delete(want, 6, 7)
	}
	if name == "h-invalid-foreign" {
		want = slices.Delete(want, 7, 8)
	}
	giveUpDeadline := time.Now().Add(15 * time.Second)
	testwait.Eventually(t, "the gap resolved and its events were applied in order", func() bool {
		if unprepared.Load() {
			t.Fatal("event 6 was applied before preparation")
		}
		if name == "g-repair-give-up" && time.Now().After(giveUpDeadline) {
			t.Fatal("event 7 did not reach its give-up bound and the gap did not resolve")
		}
		if name == "h-invalid-foreign" {
			var count int
			if err := pool.QueryRow(ctx, `select count(*) from intake_failures where consumer = $1 and origin = 'repair' and stream_seq = 8`, consumer).Scan(&count); err != nil {
				t.Fatalf("read invalid foreign event failures: %v", err)
			}
			if count != 0 {
				t.Fatalf("invalid foreign event recorded %d repair failures, want none", count)
			}
		}
		position, err := reopened.DispatchPosition(ctx)
		return err == nil && !position.Gap && position.Reached(9)
	})
	waitDelivered(t, stream, consumer)
	if got := writeHandlers(t, pool); !slices.Equal(got, want) {
		t.Fatalf("applied %v, want %v", got, want)
	}
	if name == "b-foreign-dedupe" {
		var marked bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
			rankEventID(spec.Project, "dispatch-5")).Scan(&marked); err != nil || !marked {
			t.Fatalf("the repaired foreign event's mark %s exists = %t, err=%v; want the rank mark the live path writes",
				rankEventID(spec.Project, "dispatch-5"), marked, err)
		}
	}
	if name == "b-foreign-dedupe" {
		seq := publish(t, js, messages[4].subject, messages[4].envelope).Sequence
		waitDelivered(t, stream, consumer)
		info, err := stream.Consumer(ctx, consumer)
		if err != nil || info.CachedInfo().AckFloor.Stream < seq {
			t.Fatalf("foreign redelivery was not acknowledged: %v", err)
		}
		if got := writeHandlers(t, pool); !slices.Equal(got, want) {
			t.Fatalf("foreign event applied twice: %v", got)
		}
	}
	if name == "c-issue-preparation" && preparations.Load() != 1 {
		t.Fatalf("event 6 preparations = %d, want one", preparations.Load())
	}
	if name == "d-log-retries" && logReads.Load() != 3 {
		t.Fatalf("log reads = %d, want three", logReads.Load())
	}
	if name == "g-repair-give-up" {
		var reason string
		if err := pool.QueryRow(ctx, `select give_up_reason from intake_failures where consumer = $1 and origin = 'repair' and stream_seq = 7`, consumer).Scan(&reason); err != nil || reason != "bound" {
			t.Fatalf("event 7 give-up reason = %q, %v; want bound", reason, err)
		}
	}
	if name == "h-invalid-foreign" {
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from intake_failures where consumer = $1 and origin = 'repair' and stream_seq = 8`, consumer).Scan(&count); err != nil || count != 0 {
			t.Fatalf("invalid foreign event failures = %d, %v; want zero", count, err)
		}
	}
	if name == "i-lost-filters" {
		var exists bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from processed_events where source = 'dispatch' and event_id = $1)`, rankEventID(spec.Project, "dispatch-5")).Scan(&exists); err != nil || !exists {
			t.Fatalf("old-filter project mark exists=%t, err=%v", exists, err)
		}
	}
	if name == "j-origin-failure-cleanup" {
		var repair, stream int
		if err := pool.QueryRow(ctx, `select count(*) filter (where origin = 'repair'), count(*) filter (where origin = 'stream') from intake_failures where consumer = $1 and stream_seq = 4`, consumer).Scan(&repair, &stream); err != nil || repair != 0 || stream != 1 {
			t.Fatalf("event 4 failures: repair=%d stream=%d err=%v, want 0 and 1", repair, stream, err)
		}
	}
	if !strings.Contains(logs.String(), "consumer lost a stream range") {
		t.Fatalf("no coverage-loss warning: %s", logs.String())
	}
}
