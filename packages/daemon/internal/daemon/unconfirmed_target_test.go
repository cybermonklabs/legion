package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// firstReadingRefused is the probes' connection (intake.ConsumerSpec.ProbeConn) of a daemon whose
// probes are refused until answering is set, each create at once, as NATS refuses a request no
// server answers; from then on it is the server's. It counts the creates it refused.
type firstReadingRefused struct {
	conn      *nats.Conn
	answering atomic.Bool
	refused   atomic.Int32
}

func (f *firstReadingRefused) NewInbox() string { return f.conn.NewInbox() }

func (f *firstReadingRefused) RequestMsgWithContext(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	if !f.answering.Load() {
		f.refused.Add(1)
		return nil, nats.ErrNoResponders
	}
	return f.conn.RequestMsgWithContext(ctx, msg)
}

// The boot's reconcile probe ("list Dispatch issues for admission") treats a reconcile target the
// intake could not confirm as transient (reconcileTransient): it runs the reconcile again, logging
// the failure's detail, and never stops the boot on it, where main's predicate (Dispatch out of
// reach alone) refused it and stopped the boot.
//
//   - Given an attempt whose error wraps intake.ErrTargetUnconfirmed twice and then passes, the
//     probe passes on the third attempt, each failure logged with its detail. Control: the same
//     attempts judged by dispatch.Unreachable alone stop at the first, refused.
//   - A daemon whose probes are refused for the boot's first reading (firstReadingRefused, through
//     intake.ConsumerSpec.ProbeConn) and answered from the next: the first attempt's target stays
//     unconfirmed to the attempt's end and the attempt is tried again; the second reads the
//     target, the last stored Dispatch event, and the hold it makes on the listing carries it.
//     The hold poller then releases the hold once the Dispatch consumer's ack floor reaches that
//     target, while the consumer is still busy with a later event (not idle).
func TestAnUnconfirmedTargetIsTriedAgainAtTheBoot(t *testing.T) {
	t.Parallel()
	const probe = "list Dispatch issues for admission"
	fast := bootprobe.Retry{Initial: 10 * time.Millisecond, Max: 10 * time.Millisecond}

	t.Run("an attempt whose target is unconfirmed is retried with its detail and never refused", func(t *testing.T) {
		t.Parallel()
		unconfirmed := fmt.Errorf("read notification stream target: %w",
			fmt.Errorf("%w: the probe legion-go-CAPTURE-dispatch-probe of the Dispatch consumer legion-go-CAPTURE-dispatch: %w",
				intake.ErrTargetUnconfirmed, context.DeadlineExceeded))
		for _, row := range []struct {
			name      string
			transient func(error) bool
			refused   bool
		}{
			{name: "reconcileTransient", transient: reconcileTransient},
			{name: "control: dispatch.Unreachable alone, main's predicate", transient: dispatch.Unreachable, refused: true},
		} {
			logs := &syncBuffer{}
			var attempts int
			err := bootprobe.Run(context.Background(), probe, fast, slog.New(slog.NewTextHandler(logs, nil)),
				readinessAttempt(func(context.Context) error {
					if attempts++; attempts <= 2 {
						return unconfirmed
					}
					return nil
				}, bootTimeout, row.transient))
			switch {
			case row.refused && (!errors.Is(err, intake.ErrTargetUnconfirmed) || attempts != 1):
				t.Fatalf("%s: the probe = %v after %d attempts, want it refused at the first, so the control shows the predicate decides", row.name, err, attempts)
			case !row.refused && (err != nil || attempts != 3):
				t.Fatalf("%s: the probe = %v after %d attempts, want it passed at the third", row.name, err, attempts)
			case !row.refused && strings.Count(logs.String(), unconfirmed.Error()) != 2:
				t.Fatalf("%s: the log names the unconfirmed target %d times, want once for each failed attempt:\n%s",
					row.name, strings.Count(logs.String(), unconfirmed.Error()), logs)
			}
		}
	})

	t.Run("a probe refused for the first reading and answered for the next", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		js := workflowJetStream(t, workflowNATS(t))
		logs := &syncBuffer{}
		log := slog.New(slog.NewTextHandler(logs, nil))
		gate := &firstReadingRefused{conn: js.Conn()}
		var events shelvedEvents
		consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
			Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}, AckWait: 10 * time.Second,
			NakDelay: 200 * time.Millisecond, NakDelayCap: 200 * time.Millisecond, GiveUpDeliveries: 100, GiveUpAfter: time.Minute,
			Logger: log, ProbeConn: gate,
			ReadDispatchEvent:        events.Read,
			ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the unconfirmed target's consumers"),
		})
		if err != nil {
			t.Fatalf("OpenConsumers: %v", err)
		}
		repo := "sjawhar/legion"
		person := map[string]string{"kind": "user", "id": "a-person"}
		applied, err := js.Publish(ctx, "notifications.dispatch.issue.CAPTURE.CAPTURE-701.issue.updated",
			events.shelve(t, retainedIssueEnvelope(t, "CAPTURE-701", 701, 2, "todo", person, &repo)))
		if err != nil {
			t.Fatalf("publish the Dispatch event the target is read at: %v", err)
		}

		engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log)
		admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
		w := &workflowRuntime{
			pool: pool, records: record.NewStore(), admission: admission, engine: engine, handlers: []intake.Handler{engine, admission}, repositories: newRepositories("CAPTURE", ghrepo.Renames{}),
			dispatch: &filteringDispatch{summaries: []dispatch.IssueSummary{
				{Key: "CAPTURE-EDGE", ResolvedRepo: "sjawhar/legion", Title: "edge", Status: "backlog", Rank: "A", HandedOver: true, LastSeq: 2},
			}},
			dispatchProject: "CAPTURE", bootID: "test-boot", log: log, consumers: consumers, holdPollInterval: 20 * time.Millisecond,
		}
		// The first attempt needs only enough time to retry a refused probe. Allow
		// later attempts more time to read from the server.
		var attempts int
		if err := bootprobe.Run(ctx, probe, fast, log, func(ctx context.Context) bootprobe.Outcome {
			attempts++
			bound := 5 * time.Second
			if attempts == 1 {
				bound = time.Second
			}
			outcome := readinessAttempt(w.reconcile, bound, reconcileTransient)(ctx)
			gate.answering.Store(true)
			return outcome
		}); err != nil {
			t.Fatalf("the boot's reconcile probe: %v\n%s", err, logs)
		}
		if attempts != 2 || gate.refused.Load() < 2 {
			t.Fatalf("the reconcile passed after %d attempts with %d probe creates refused, want two attempts, the first trying its refused probe again", attempts, gate.refused.Load())
		}
		if !strings.Contains(logs.String(), "boot probe failed transiently") || !strings.Contains(logs.String(), intake.ErrTargetUnconfirmed.Error()) {
			t.Fatalf("the log says nothing of the first attempt's unconfirmed target:\n%s", logs)
		}
		if !admission.Held() || admission.Target() != int64(applied.Sequence) {
			t.Fatalf("after the boot's reconcile, held = %v with target %d, want the listing held at the confirmed target %d", admission.Held(), admission.Target(), applied.Sequence)
		}

		busy, err := js.Publish(ctx, "notifications.dispatch.issue.CAPTURE.CAPTURE-702.issue.updated",
			events.shelve(t, retainedIssueEnvelope(t, "CAPTURE-702", 702, 2, "todo", person, &repo)))
		if err != nil {
			t.Fatalf("publish the Dispatch event the consumer is busy with: %v", err)
		}
		run, cancel := context.WithCancel(ctx)
		consumed := make(chan error, 1)
		go func() {
			consumed <- consumers.Run(run, applyFunc(func(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
				if issue, ok := fact.(intake.DispatchIssue); ok && issue.Key == "CAPTURE-702" {
					// Return an error so the message is nacked and keeps the consumer busy without
					// holding ApplyFact's transaction lock that pollHoldRelease needs.
					return intake.Result{}, errors.New("CAPTURE-702 stays unapplied")
				}
				return intake.Result{}, nil
			}))
		}()
		polled := make(chan struct{})
		go func() { w.pollHoldRelease(run); close(polled) }()
		t.Cleanup(func() {
			cancel()
			<-polled
			if err := <-consumed; err != nil {
				t.Errorf("Run: %v", err)
			}
		})
		testwait.Eventually(t, "the hold released once the Dispatch consumer's ack floor reached the target", func() bool { return !admission.Held() })
		read, cancelRead := context.WithTimeout(ctx, testwait.Bounded(t, time.Minute, time.Second))
		position, err := consumers.DispatchPosition(read)
		cancelRead()
		if err != nil || position.Idle || position.AckFloorStream != int64(applied.Sequence) {
			t.Fatalf("the position after the release = %+v, %v; want not idle (busy with event %d) at ack floor %d, the target", position, err, busy.Sequence, applied.Sequence)
		}
	})
}
