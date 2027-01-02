package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABootCountsALegacyFinalAfterDispatchReceivedTheStepEnd(t *testing.T) {
	t.Parallel()
	proveLegacyFinalAfterDispatchReceivedTheStepEnd(t, false)
}

func TestBootEventsCommitWhileTheLegacyProofWriterWaitsForItsCount(t *testing.T) {
	t.Parallel()
	proveLegacyFinalAfterDispatchReceivedTheStepEnd(t, true)
}

func proveLegacyFinalAfterDispatchReceivedTheStepEnd(t *testing.T, holdCount bool) {
	t.Helper()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	origin, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(origin)
	var holdRead, heldOne, refuseLater atomic.Bool
	var stepPath string
	reading := make(chan context.Context, 1)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if holdRead.Load() && req.Method == http.MethodGet && req.URL.Path == stepPath {
			if heldOne.CompareAndSwap(false, true) {
				reading <- req.Context()
			} else if refuseLater.Load() {
				http.Error(w, "the proxy answers only the step read it held", http.StatusServiceUnavailable)
				return
			}
			select {
			case <-released:
			case <-req.Context().Done():
				return
			}
		}
		forward.ServeHTTP(w, req)
	}))
	defer proxy.Close()
	defer release()
	board.acceptProofsAt(proxy.URL)
	var recoveryRead eventProgressRecoveryRead
	issues := 1
	if holdCount {
		issues = 2
	}
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), board, issues, config.Project{}, func(r *ownerStepsRig) {
		stepPath = "/api/v2/issues/" + r.issues[0].key + "/runs"
		r.cfg.DispatchURL = proxy.URL
		r.tune = func(o *overrides) {
			o.outboxSweep = 20 * time.Millisecond
			if holdCount {
				o.beforeTaskSnapshot = recoveryRead.beforeSnapshot
			}
		}
	})
	ctx, pool := t.Context(), r.st.Pool()
	worker := r.worker(claim.RoleArchitect)
	if got := r.d.claim(worker.token).Generation; got != 2 {
		t.Fatalf("the original worker is generation %d, want generation 2", got)
	}
	const model = "fixture/architect"
	const id = "97d847c9-89ee-55be-8799-b8af898d4e20"
	endedAt := time.Now().UTC().Truncate(time.Microsecond).Add(600 * time.Nanosecond)
	startedAt := endedAt.Add(-time.Minute)
	identity := record.StepRecord{ID: id, Task: "default", Step: 1, Kind: "step", Role: "architect",
		Type: "implementation", Agent: string(worker.token), Generation: 1}
	ended := identity
	ended.StartedAt, ended.EndedAt, ended.Result = &startedAt, &endedAt, new("passed")
	startTotals := shimwire.Totals{Read: 1, SetModel: model, Counts: []shimwire.ModelCount{{Model: model, Calls: 2}}}
	old := record.LateCount{Project: r.cfg.Project, Issue: r.key, StartedAt: startedAt, Record: identity,
		Spans:  []record.CountSpan{{SetModel: model, Start: &startTotals}},
		Awaits: []record.AwaitedEnd{{Span: 0, Generation: 2}}}
	row := mustOutboxRow(t, r.key, ended, endedAt)
	var outboxID int64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.KeepLateCount(ctx, tx, old); err != nil {
			return err
		}
		var err error
		outboxID, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if outboxID == 0 {
		t.Fatal("the original step end was not enqueued")
	}
	readStep := func() stepRecordRead {
		t.Helper()
		read, err := r.readSteps()
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range read.records() {
			if step.ID == id {
				return step
			}
		}
		return stepRecordRead{}
	}
	testwait.Eventually(t, "the old step end to reach Dispatch and leave the outbox", func() bool {
		var sent bool
		if err := pool.QueryRow(ctx, `select not exists (select 1 from outbox where id = $1)`, outboxID).Scan(&sent); err != nil {
			t.Fatal(err)
		}
		return sent && readStep().EndedAt != nil
	})
	if got := readStep(); got.EndedAt == nil || !got.EndedAt.Equal(endedAt) || got.Agent != identity.Agent || got.Answers != nil {
		t.Fatalf("Dispatch before the restart has %+v, want the original ended step and unknown calls", got)
	}
	key := record.LaunchKey{Claim: worker.token, Generation: 2}
	final := record.LaunchRead{At: endedAt, Totals: shimwire.Totals{Read: 2, SetModel: model,
		Counts: []shimwire.ModelCount{{Model: model, Calls: 5}}}}
	r.heldOutbox.hold(r.key, record.OutboxKindStepRecord)
	var missed eventProgressChange
	var readMissed func()
	r.restartWith(func() {
		holdRead.Store(true)
		refuseLater.Store(!holdCount)
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.KeepFinal(ctx, tx, key, final, "")
		}); err != nil {
			t.Fatal(err)
		}
		if holdCount {
			missed = recordEventProgressChange(r, r.key, "Stop missed during the daemon restart", "backlog")
			readMissed = recoveryRead.hold(r.key)
		}
	})
	testwait.Receive(t, "the recovering daemon to request the delivered step from Dispatch", reading)
	if holdCount {
		defer readMissed()
		countLock := holdLock(t, pool.Config(), old.Record.ID,
			`select 1 from step_late_counts where project = $1 and issue = $2 and id = $3 and agent = $4 for update`,
			old.Project, old.Issue, old.Record.ID, old.Record.Agent)
		defer func() { _ = countLock.tx.Rollback(context.Background()) }()
		release()
		waiter := awaitWaiter(t, pool, nil, nil, "the boot writer for the delivered proof",
			"select count, extract(epoch%from step_late_counts%and id = $3 and agent = $4 for update%", countLock)
		t.Logf("the delivered proof writer backend %d is blocked by backend %d on count %s", waiter.pid, countLock.pid, old.Record.ID)
		var beforeStop int64
		if err := pool.QueryRow(ctx, `select last_dispatch_seq from issues where key = $1`, missed.Key).Scan(&beforeStop); err != nil || beforeStop >= missed.LastSeq {
			t.Fatalf("the missed stop committed before the proof blocked: issue %s has revision %d, want below %d, error %v", missed.Key, beforeStop, missed.LastSeq, err)
		}
		readMissed()
		other, committed := eventProgressTitle(r, r.issues[1].key, "Other issue commits during boot proof settlement")
		requireProgressWithBlockedWriter(r, waiter, missed, nil)
		requireProgressWithBlockedWriter(r, waiter, other, committed)
		countLock.commit(t)
	} else {
		event, applied := eventProgressTitle(r, r.key, "Title committed while legacy step read is held")
		what := fmt.Sprintf("%s to apply event %s with title %q while the delivered step read is held", event.Key, event.id, event.title)
		progress := testwait.Until(t, what, func() (heldStepReadProgress, bool) {
			var progress heldStepReadProgress
			select {
			case progress.ApplyError = <-applied:
				progress.Applied = true
			default:
			}
			progress.ReceiptError = pool.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2)`,
				event.source, event.id).Scan(&progress.Receipt)
			return progress, progress.Applied
		})
		if progress.ApplyError != nil || progress.ReceiptError != nil || !progress.Receipt {
			t.Fatalf("the issue event did not apply while the delivered step read was held: %+v", progress)
		}
		release()
	}

	readAmendments := func() []record.StepRecord {
		t.Helper()
		rows, err := pool.Query(ctx, `select payload from outbox where issue = $1 and kind = 'step_record'
			and payload->>'id' = $2`, r.key, id)
		if err != nil {
			t.Fatal(err)
		}
		writes, err := pgx.CollectRows(rows, pgx.RowTo[record.StepRecord])
		if err != nil {
			t.Fatal(err)
		}
		return writes
	}
	testwait.Eventually(t, "the original step's correction to queue", func() bool { return len(readAmendments()) != 0 })
	writes := readAmendments()
	wantAmendment := []record.ModelCalls{{Model: model, Calls: 3}}
	if len(writes) != 1 || writes[0].Answers == nil || !slices.Equal(*writes[0].Answers, wantAmendment) {
		t.Fatalf("recovered step %s queued %+v, want one amendment of %v", id, writes, wantAmendment)
	}
	if refuseLater.Swap(false) {
		t.Log("the step read the proxy held until the issue event applied answered the daemon: the proxy refused every later read")
	}
	requireCountSettled := func() {
		t.Helper()
		var pending bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from step_late_counts where id = $1)`, id).Scan(&pending); err != nil || pending {
			t.Fatalf("step %s still has a pending count = %t, error %v", id, pending, err)
		}
	}
	requireCountSettled()
	r.heldOutbox.release(r.key)
	want := []stepAnswerRead{{Model: model, Calls: 3}}
	testwait.Until(t, fmt.Sprintf("Dispatch step %s to show one correction of %v after boot settled generation 2", id, want), func() (stepRecordRead, bool) {
		got := readStep()
		return got, got.Answers != nil && slices.Equal(*got.Answers, want)
	})
	testwait.Eventually(t, "the correction to leave the outbox", func() bool { return len(readAmendments()) == 0 })
	r.heldOutbox.hold(r.key, record.OutboxKindStepRecord)
	r.restart()
	requireCountSettled()
	if got := readStep(); got.Answers == nil || !slices.Equal(*got.Answers, want) {
		t.Fatalf("after replay, Dispatch step %s has answers %v, want %v", id, got.Answers, want)
	}
	if duplicate := readAmendments(); len(duplicate) != 0 {
		t.Fatalf("replay queued %d more corrections for %s", len(duplicate), id)
	}
}

type heldStepReadProgress struct {
	Applied, Receipt         bool
	ApplyError, ReceiptError error
}
