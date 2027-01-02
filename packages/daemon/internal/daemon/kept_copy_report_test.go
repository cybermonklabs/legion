package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

const keptCopyNoHolderCause = "Envoy found no live session that holds the role after its hour ended"

func keepingPublisher(t *testing.T) *holderPublisher {
	t.Helper()
	publisher := &holderPublisher{keeps: true}
	publisher.setAbsent(notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer)))
	return publisher
}

func keptHookRunner(t *testing.T, records record.Store, publisher notify.Roles) (*outbox, *store.Pool, string) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	runner, _ := runnerOn(t, pool, records, phase.Implementing, "in_progress", publisher, quietLogger())
	runner.queueWorkerEvent = func(context.Context, pgx.Tx, workerevent.Event) error { return nil }
	holdSlot(t, pool, "LEGION-208")
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now().Add(-time.Minute)))
	return runner, pool, rowKey(t, pool, noticeRowID(t, pool))
}

func ignoreWake(string, record.OutboxKind) {}

type answeredPublisher struct {
	*holderPublisher
	answered func(key string)
}

func (p *answeredPublisher) PublishKept(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	published, err := p.holderPublisher.PublishKept(ctx, topic, message, payload, key)
	if err == nil && published.Kept && p.answered != nil {
		p.answered(key)
	}
	return published, err
}

func runOutbox(t *testing.T, runner *outbox, what string) {
	t.Helper()
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func settleReport(t *testing.T, runner *outbox, report intake.KeptCopyEnded) {
	t.Helper()
	if err := runner.settleKeptCopy(t.Context(), report, ignoreWake); err != nil {
		t.Fatalf("settle the listener's report %+v: %v", report, err)
	}
}

func TestAKeptHookPromptWhoseRunStopsAfterTheListenersAnswerEndsOnTheReportAfterARestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answers bool
	}{
		{name: "the run stops once the listener's answer is recorded"},
		{name: "the run stops as the listener answers", answers: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			keeper := keepingPublisher(t)
			publisher := &answeredPublisher{holderPublisher: keeper}
			if tc.answers {
				publisher.answered = func(string) { stop() }
			}
			runner, pool, key := keptHookRunner(t, record.NewStore(), publisher)
			runner.queueWorkerEvent = func(ctx context.Context, _ pgx.Tx, _ workerevent.Event) error {
				if !tc.answers {
					pg.OnCommit(ctx, stop)
				}
				return nil
			}

			if err := runner.RunOnce(ctx); err != nil {
				t.Logf("the stopped run: %v", err)
			}
			if ctx.Err() == nil || len(keeper.keptCopies()) != 1 {
				t.Fatalf("UNKNOWN: the run was stopped: %t, and the listener kept %d copies; want it stopped after the one kept copy", ctx.Err() != nil, len(keeper.keptCopies()))
			}
			restart := restarted(runner)
			at := time.Now().Add(2 * time.Minute)
			restart.now = func() time.Time { return at }
			runOutbox(t, restart, "run the prompt after the restart")
			if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
				t.Fatalf("after the restart the store holds %d hook prompt rows, want the prompt held for the listener's report of the copy it kept", left)
			}
			settleReport(t, restart, intake.KeptCopyEnded{Key: key, Dropped: keptCopyNoHolderCause})
			runOutbox(t, restart, "run the prompt after the listener's report")

			if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
				t.Fatalf("hook prompt rows left = %d after the listener's dead letter, want none", left)
			}
			comments := issueMessages(t, pool)
			if len(comments) != 1 {
				t.Fatalf("comments on the issue = %q, want the one that names the prompt Envoy dropped", comments)
			}
			requireSays(t, comments[0], "dropped it: "+keptCopyNoHolderCause, firedHook.Prompt)
		})
	}
}

func TestAReportThatComesBeforeTheKeptHookPromptsHoldEndsItsRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, dropped string
		comments      int
	}{
		{name: "a take receipt"},
		{name: "a dead letter", dropped: keptCopyNoHolderCause, comments: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			keeper := keepingPublisher(t)
			publisher := &answeredPublisher{holderPublisher: keeper}
			runner, pool, _ := keptHookRunner(t, record.NewStore(), publisher)
			publisher.answered = func(key string) {
				report := intake.KeptCopyEnded{Key: key, Dropped: tc.dropped, Taken: tc.dropped == ""}
				if err := runner.settleKeptCopy(context.Background(), report, ignoreWake); err != nil {
					t.Errorf("settle the listener's report before the row's hold: %v", err)
				}
			}

			for range 2 {
				runOutbox(t, runner, "run the prompt")
			}

			if kept := keeper.keptCopies(); len(kept) != 1 {
				t.Fatalf("kept copies of the prompt = %d, want the one the listener kept", len(kept))
			}
			if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
				t.Fatalf("hook prompt rows left = %d, want the report that came before the row's hold to end the row", left)
			}
			if comments := issueMessages(t, pool); len(comments) != tc.comments {
				t.Fatalf("comments on the issue = %q, want %d", comments, tc.comments)
			}
		})
	}
}

type reportAtRetry struct {
	record.Store
	mu     sync.Mutex
	report func(ctx context.Context, tx pgx.Tx, id int64) error
}

func (s *reportAtRetry) take(lastErr string) func(ctx context.Context, tx pgx.Tx, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	report := s.report
	if report == nil || !strings.Contains(lastErr, "waits for the listener's report") {
		return nil
	}
	s.report = nil
	return report
}

func (s *reportAtRetry) RetryLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string, awaitsPodAt *time.Time) (bool, error) {
	if report := s.take(lastErr); report != nil {
		if err := report(ctx, tx, id); err != nil {
			return false, err
		}
	}
	return s.Store.RetryLeasedOutbox(ctx, tx, id, leaseToken, nextAt, lastErr, awaitsPodAt)
}

func TestAReportBetweenTheSendersWaitAndItsRetryWriteKeepsTheRowDue(t *testing.T) {
	t.Parallel()
	var applied atomic.Bool
	records := &reportAtRetry{Store: record.NewStore()}
	records.report = func(ctx context.Context, tx pgx.Tx, id int64) error {
		issue, _, err := record.EndKeptCopy(ctx, tx, id, rowKey(t, tx, id), keptCopyNoHolderCause, time.Now().UTC())
		applied.Store(issue != "")
		return err
	}
	runner, pool, _ := keptHookRunner(t, records, keepingPublisher(t))

	runOutbox(t, runner, "run the prompt")
	if !applied.Load() {
		t.Fatal("UNKNOWN: the dead letter was not recorded before the sender's retry write, so this run shows nothing of that write")
	}
	runOutbox(t, runner, "run the prompt after the listener's report")

	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("hook prompt rows left = %d, want the dead letter recorded before the sender's retry write to end the row on the next run", left)
	}
	if comments := issueMessages(t, pool); len(comments) != 1 {
		t.Fatalf("comments on the issue = %q, want the one that names the prompt Envoy dropped", comments)
	}
}

type failingUndecidedRead struct {
	*reportAtRetry
	failing atomic.Bool
	reads   atomic.Int32
}

func (s *failingUndecidedRead) UndecidedBefore(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	if !s.failing.Load() {
		return s.reportAtRetry.UndecidedBefore(ctx, tx, id)
	}
	s.reads.Add(1)
	return false, errors.New("the store did not answer the read")
}

func TestAReportedRowWhoseEndFailsBacksOffLikeAnyFailedRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		atRetry bool
	}{
		{name: "a report recorded between runs"},
		{name: "a report recorded as the sender retries", atRetry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			records := &failingUndecidedRead{reportAtRetry: &reportAtRetry{Store: record.NewStore()}}
			if tc.atRetry {
				records.report = func(ctx context.Context, tx pgx.Tx, id int64) error {
					_, _, err := record.EndKeptCopy(ctx, tx, id, rowKey(t, tx, id), keptCopyNoHolderCause, time.Now().UTC())
					return err
				}
			}
			runner, pool, key := keptHookRunner(t, records, keepingPublisher(t))
			runOutbox(t, runner, "run the prompt")
			if !tc.atRetry {
				settleReport(t, runner, intake.KeptCopyEnded{Key: key, Dropped: keptCopyNoHolderCause})
			}
			id, _, _, _ := record.ParseOutboxKey(key)
			kept, err := store.ReadOnly(t.Context(), pool, "read the row's report", func(ctx context.Context, tx pgx.Tx) (record.KeptCopy, error) {
				return record.KeptCopyOf(ctx, tx, id)
			})
			if err != nil || kept.Dropped != keptCopyNoHolderCause {
				t.Fatalf("UNKNOWN: the row's report is %+v (%v), want the dead letter recorded before the runs under test", kept, err)
			}

			at := time.Now().Add(time.Minute)
			runner.now = func() time.Time { return at }
			records.failing.Store(true)
			for range 2 {
				runOutbox(t, runner, "run the prompt while the store fails a read of its end")
			}
			if reads := records.reads.Load(); reads != 1 {
				t.Fatalf("two runs at one time tried to end the reported row %d times, want 1: a failed run of a row with a report backs off like any failed run", reads)
			}

			records.failing.Store(false)
			later := at.Add(time.Minute)
			runner.now = func() time.Time { return later }
			runOutbox(t, runner, "run the prompt once the store answers")
			if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
				t.Fatalf("hook prompt rows left = %d once the store answers, want the reported row ended", left)
			}
			comments := issueMessages(t, pool)
			if len(comments) != 1 {
				t.Fatalf("comments on the issue = %q, want the one that names the prompt Envoy dropped", comments)
			}
			requireSays(t, comments[0], "dropped it: "+keptCopyNoHolderCause, firedHook.Prompt)
		})
	}
}

func TestAKeptHookPromptWithNoReportByItsBoundEndsWithNoWordOfItsDelivery(t *testing.T) {
	t.Parallel()
	runner, pool, key := keptHookRunner(t, record.NewStore(), keepingPublisher(t))
	runOutbox(t, runner, "run the prompt")
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
		t.Fatalf("UNKNOWN: hook prompt rows = %d after the listener kept the prompt, want the row held for its report", left)
	}

	after := time.Now().Add(keptCopyReportBound + time.Minute)
	runner.now = func() time.Time { return after }
	runOutbox(t, runner, "run the prompt past its bound")
	settleReport(t, runner, intake.KeptCopyEnded{Key: key, Dropped: keptCopyNoHolderCause})
	runOutbox(t, runner, "run the outbox after the late dead letter")

	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("hook prompt rows left = %d, want the row ended at its bound", left)
	}
	comments := issueMessages(t, pool)
	if len(comments) != 1 {
		t.Fatalf("comments on the issue = %q, want one that says the daemon does not know whether the prompt was delivered", comments)
	}
	requireSays(t, comments[0], "does not know whether its words reached a session of the implementer", firedHook.Prompt)
	if strings.Count(comments[0], firedHook.Prompt) != 1 || strings.Contains(comments[0], "got no decision") || strings.Contains(comments[0], keptCopyNoHolderCause) {
		t.Fatalf("the comment on the issue is\n\t%s\nwant the prompt named once, for the report that did not come by the bound, not for the late dead letter or an attempt with no decision", comments[0])
	}
}

func TestAKeptHookPromptsTimelyReceiptWinsIfItCommitsBeforeTheTimeoutFinishes(t *testing.T) {
	t.Parallel()
	runner, pool, key := keptHookRunner(t, record.NewStore(), keepingPublisher(t))
	began := runner.now()
	runner.now = func() time.Time { return began }
	runOutbox(t, runner, "run the prompt")

	until := began.Add(keptCopyReportBound)
	runner.now = func() time.Time { return until.Add(time.Minute) }
	row := claimedRow(t, runner, noticeRowID(t, pool))
	result := runner.execute(t.Context(), row)
	if !errors.Is(result, errKeptRoleMessageUnreported) {
		t.Fatalf("UNKNOWN: the overdue row returned %v before the receipt committed, want the timeout path", result)
	}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, _, err := record.EndKeptCopy(ctx, tx, row.ID, key, "", until.Add(-time.Minute))
		if err == nil && issue == "" {
			return errors.New("the timely receipt did not match the leased row")
		}
		return err
	}); err != nil {
		t.Fatalf("UNKNOWN: record the timely receipt between the timeout read and settlement: %v", err)
	}
	runner.settle(t.Context(), row, result)

	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("hook prompt rows left = %d, want the timely receipt to end the row", left)
	}
	if comments := issueMessages(t, pool); len(comments) != 0 {
		t.Fatalf("comments on the issue = %q, want none because the timely receipt committed before settlement", comments)
	}
}

func TestAKeptHookPromptIgnoresAReceiptThatArrivesAfterItsDeadline(t *testing.T) {
	t.Parallel()
	runner, pool, key := keptHookRunner(t, record.NewStore(), keepingPublisher(t))
	began := runner.now()
	runner.now = func() time.Time { return began }
	runOutbox(t, runner, "run the prompt")
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
		t.Fatalf("UNKNOWN: hook prompt rows = %d after the listener kept the prompt, want one waiting for a report", left)
	}

	after := began.Add(keptCopyReportBound + time.Minute)
	runner.now = func() time.Time { return after }
	settleReport(t, runner, intake.KeptCopyEnded{Key: key, Taken: true})
	runOutbox(t, runner, "run the overdue prompt after the late receipt")

	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("hook prompt rows left = %d, want the row ended at its deadline", left)
	}
	comments := issueMessages(t, pool)
	if len(comments) != 1 {
		t.Fatalf("comments on the issue = %q, want one because the receipt arrived after the deadline", comments)
	}
	requireSays(t, comments[0], "does not know whether its words reached a session of the implementer", firedHook.Prompt)
}

func TestADeadLetterWithAnotherCauseSaysWhyTheDaemonDoesNotKnowOfTheDelivery(t *testing.T) {
	t.Parallel()
	const cause = "the session that held the role does not take its delivery mode"
	runner, pool, key := keptHookRunner(t, record.NewStore(), keepingPublisher(t))
	runOutbox(t, runner, "run the prompt")
	settleReport(t, runner, intake.KeptCopyEnded{Key: key, Dropped: cause})
	runOutbox(t, runner, "run the prompt after the listener's report")

	comments := issueMessages(t, pool)
	if len(comments) != 1 {
		t.Fatalf("comments on the issue = %q, want the one that names the prompt Envoy dropped", comments)
	}
	requireSays(t, comments[0], "dropped it: "+cause, "does not know whether its words reached a session of the implementer")
	if strings.Contains(comments[0], "got no decision") {
		t.Fatalf("the comment on the issue is\n\t%s\nwant no word of an attempt that got no decision: the listener answered the prompt's one attempt", comments[0])
	}
}
