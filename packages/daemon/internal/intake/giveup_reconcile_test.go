package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestADispatchGiveUpTellsTheIssueReconcileItsIssueOnceItCommits(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	fails := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errors.New("the handler fails") })
	for _, row := range []struct {
		name     string
		consumer string
		subject  string
		data     []byte
		seq      uint64
		told     []string
	}{
		{name: "a Dispatch event whose handling failed to the bound", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated", data: capturedIssueUpdatedEnvelope(t), seq: 9101, told: []string{"CAPTURE-3"}},
		{name: "a Dispatch message that does not decode", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated", data: []byte(`{`), seq: 9102, told: []string{"CAPTURE-3"}},
		{name: "a Dispatch event whose subject names the issue under its project", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", data: capturedIssueUpdatedEnvelope(t), seq: 9105, told: []string{"CAPTURE-3"}},
		{name: "a GitHub message that does not decode", consumer: githubConsumerName("CAPTURE"),
			subject: "notifications.github.sjawhar.legion.pr.42", data: []byte(`{`), seq: 9103},
	} {
		t.Run(row.name, func(t *testing.T) {
			var mu sync.Mutex
			var told []string
			run := boundRun(t, pool, &lockedBuffer{}, clocktest.New(now))
			run.spec.DispatchGivenUp = func(issue string) {
				mu.Lock()
				defer mu.Unlock()
				told = append(told, issue)
			}
			delivery := newDelivery(t, row.consumer, row.subject, row.data, row.seq, now.Add(-time.Minute))
			consumeDelivery(context.Background(), delivery, run, fails)
			if f, ok := intakeRecordOf(t, pool, row.consumer, row.seq); !ok || !f.GivenUp() {
				t.Fatalf("the record of message %d = %+v (found %t), want it given up", row.seq, f, ok)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(told, row.told) {
				t.Fatalf("the give-up told the issue reconcile %v, want %v", told, row.told)
			}
		})
	}

	t.Run("a give-up whose transaction does not commit", func(t *testing.T) {
		var told atomic.Int64
		refusing := &failingRecordPool{TxPool: testpg.ForProject(pool)}
		refusing.refuseNextCommit.Store(true)
		run := boundRun(t, refusing, &lockedBuffer{}, clocktest.New(now))
		run.spec.DispatchGivenUp = func(string) { told.Add(1) }
		delivery := newDelivery(t, dispatchConsumerName("CAPTURE"), "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t), 9104, now.Add(-time.Minute))
		consumeDelivery(context.Background(), delivery, run, fails)
		if refused := refusing.commitsRefused.Load(); refused != 1 {
			t.Fatalf("%d commits were refused, want the give-up's: the case cannot fail", refused)
		}
		if got := told.Load(); got != 0 {
			t.Fatalf("a give-up that did not commit told the issue reconcile %d times, want none", got)
		}
	})
}

func TestAGivenUpProjectUpdateTellsTheDaemonToReadTheCommittedOrderAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC)
	fails := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errors.New("the handler fails") })
	const subject = "notifications.dispatch.project.CAPTURE.project.updated"
	event := `{"id":206,"project":"CAPTURE","seq":6,"type":"project.updated","payload":{"key":"CAPTURE","changed":["rank_order"],` +
		`"rank_order":{"revision":3,"keys":["CAPTURE-9","CAPTURE-1"]}}}`
	for _, row := range []struct {
		name     string
		consumer string
		subject  string
		data     []byte
		seq      uint64
		told     int64
	}{
		{name: "Dispatch's committed order whose handling failed to the bound", consumer: dispatchConsumerName("CAPTURE"),
			subject: subject, data: envelopeJSON(t, "dispatch-206", "dispatch", event), seq: 9201, told: 1},
		{name: "a project.updated that does not decode", consumer: dispatchConsumerName("CAPTURE"),
			subject: subject, data: []byte(`{`), seq: 9202, told: 1},
		{name: "an issue event, which its own issue's read recovers", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated", data: capturedIssueUpdatedEnvelope(t), seq: 9203},
	} {
		t.Run(row.name, func(t *testing.T) {
			var told atomic.Int64
			run := boundRun(t, pool, &lockedBuffer{}, clocktest.New(now))
			run.spec.ReadDispatchProjectEvent = func(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
				return json.RawMessage(event), project == "CAPTURE" && id == 206, nil
			}
			run.spec.DispatchGivenUp = func(string) {}
			run.spec.DispatchGap = func() { told.Add(1) }
			delivery := newDelivery(t, row.consumer, row.subject, row.data, row.seq, now.Add(-time.Minute))
			consumeDelivery(context.Background(), delivery, run, fails)
			if f, ok := intakeRecordOf(t, pool, row.consumer, row.seq); !ok || !f.GivenUp() {
				t.Fatalf("the record of message %d = %+v (found %t), want it given up", row.seq, f, ok)
			}
			if got := told.Load(); got != row.told {
				t.Fatalf("the give-up told the daemon to read Dispatch's committed order again %d times, want %d: an order whose "+
					"event is given up stays stale until the next order change, boot or gap unless the daemon reads it again from "+
					"current facts (R53)", got, row.told)
			}
		})
	}
}

func TestAProjectUpdateDispatchNoLongerStoresTellsTheDaemonToReadTheCommittedOrderAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC)
	const subject = "notifications.dispatch.project.CAPTURE.project.updated"
	for _, row := range []struct {
		name   string
		id     int64
		seq    uint64
		stored bool
		told   int64
	}{
		{name: "an order event Dispatch no longer stores", id: 207, seq: 9301, told: 1},
		{name: "an order event Dispatch still stores", id: 208, seq: 9302, stored: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			event := fmt.Sprintf(`{"id":%d,"project":"CAPTURE","seq":%d,"type":"project.updated","payload":{"key":"CAPTURE",`+
				`"changed":["rank_order"],"rank_order":{"revision":%d,"keys":["CAPTURE-9","CAPTURE-1"]}}}`, row.id, row.id, row.id)
			var told, handled atomic.Int64
			run := productionRun(t, pool, &lockedBuffer{}, clocktest.New(now))
			run.spec.ReadDispatchProjectEvent = func(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
				return json.RawMessage(event), row.stored && project == "CAPTURE" && id == row.id, nil
			}
			run.spec.DispatchGap = func() { told.Add(1) }
			applies := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
				handled.Add(1)
				return Result{}, nil
			})
			delivery := newDelivery(t, dispatchConsumerName("CAPTURE"), subject,
				envelopeJSON(t, fmt.Sprintf("dispatch-%d", row.id), "dispatch", event), row.seq, now.Add(-time.Minute))
			consumeDelivery(context.Background(), delivery, run, applies)
			if acks, _, _ := delivery.asked(); acks != 1 {
				t.Fatalf("the delivery was acknowledged %d times, want once", acks)
			}
			if got, want := handled.Load(), map[bool]int64{true: 1, false: 0}[row.stored]; got != want {
				t.Fatalf("the order was applied %d times, want %d", got, want)
			}
			if got := told.Load(); got != row.told {
				t.Fatalf("the read-back told the daemon to read Dispatch's committed order again %d times, want %d: an order event "+
					"Dispatch no longer stores is dropped, and the order it carried is lost unless the daemon reads the current one "+
					"(R53: a lost publication does not lose the committed fact)", got, row.told)
			}
		})
	}
}

func TestTheDispatchConsumerCreatedPastAGapTellsTheDaemon(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		consumer string
		stored   time.Duration
		exists   bool
		told     int64
	}{
		{name: "created at the next message, with no stored position", told: 1},
		{name: "created at a stored position older than the stream's first message", consumer: dispatchConsumerName("CAPTURE"), stored: -100 * time.Hour, told: 1},
		{name: "created at a stored position the stream still holds", consumer: dispatchConsumerName("CAPTURE"), stored: time.Minute},
		{name: "found in place", exists: true},
		{name: "the GitHub consumer created at an old position, the Dispatch consumer in place", consumer: githubConsumerName("CAPTURE"), stored: -100 * time.Hour, exists: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			js, stream := testJetStream(t)
			spec := consumerSpec(&lockedBuffer{})
			if row.exists {
				if _, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec); err != nil {
					t.Fatalf("OpenConsumers before the counted open: %v", err)
				}
				if row.consumer != "" {
					if err := stream.DeleteConsumer(context.Background(), row.consumer); err != nil {
						t.Fatalf("delete %s: %v", row.consumer, err)
					}
				}
			}
			publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
			if row.consumer != "" {
				if _, err := pool.Exec(context.Background(), `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, 1, $2)`,
					row.consumer, time.Now().Add(row.stored)); err != nil {
					t.Fatalf("store the position of %s: %v", row.consumer, err)
				}
			}
			var told atomic.Int64
			spec.DispatchGap = func() { told.Add(1) }
			if _, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec); err != nil {
				t.Fatalf("OpenConsumers: %v", err)
			}
			if got := told.Load(); got != row.told {
				t.Fatalf("the open told the daemon of a gap %d times, want %d", got, row.told)
			}
		})
	}
}
