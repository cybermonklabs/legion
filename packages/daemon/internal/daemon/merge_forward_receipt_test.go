package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// takeWokenAsk checks and takes the one retained ask for the woken launch.
func takeWokenAsk(t *testing.T, runner *outbox, publisher *holderPublisher, ask record.MergeForwardMessage, held supervise.Claim, id int64) outboxPublish {
	t.Helper()
	topic := notify.RoleTopicPrefix + string(held.Token)
	wantKey := rowKey(t, runner.pool, id)
	var kept []outboxPublish
	for _, p := range publisher.keptCopies() {
		if p.topic == topic {
			kept = append(kept, p)
		}
	}
	if len(kept) != 1 || kept[0].key != wantKey ||
		kept[0].message != ask.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false) {
		t.Fatalf("Envoy kept %+v for %s, want the original ask under row %d's key", kept, held.Token, id)
	}
	_, sent := publisher.snapshot()
	for _, p := range sent {
		if p.topic == topic {
			t.Fatalf("before the receipt: stored %+v, want no second publish to %s", p, held.Token)
		}
	}
	if before := recordedSentLaunch(t, runner.pool); before != 0 {
		t.Fatalf("the 202 already credited launch %d; want no credit without a take", before)
	}
	reportNoticeTakenBy(t, runner, kept[0], held, runner.now())
	runNoticeRuntime(t, runner)
	if launch := recordedSentLaunch(t, runner.pool); launch != held.Generation {
		t.Fatalf("the receipt credited launch %d, want woken launch %d", launch, held.Generation)
	}
	return kept[0]
}

func reportNoticeTakenBy(t *testing.T, runner *outbox, published outboxPublish, held supervise.Claim, at time.Time) {
	t.Helper()
	if held.Session == "" || published.topic != notify.RoleTopicPrefix+string(held.Token) ||
		(published.holder != "" && published.holder != held.Session) {
		t.Fatalf("launch %d of %s (%q) cannot take %+v", held.Generation, held.Token, held.Session, published)
	}
	fact := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: string(held.Token), Session: held.Session, Key: published.key, At: at}
	if _, err := intake.ApplyFact(t.Context(), runner.pool, "envoy", "take/"+published.key, fact, noticeReports{r: runner}); err != nil {
		t.Fatalf("apply launch %d's take of %s: %v", held.Generation, published.key, err)
	}
}

// mergeForwardRowID reads the only queued merge-forward row, even when other lanes have work.
func mergeForwardRowID(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `select id from outbox where issue = 'LEGION-208' and kind = $1`,
		string(record.OutboxKindMergeForward)).Scan(&id); err != nil {
		t.Fatalf("read the queued merge-forward row: %v", err)
	}
	if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward); rows != 1 {
		t.Fatalf("the outbox holds %d merge-forward rows, want row %d alone", rows, id)
	}
	return id
}

// A registered launch can take a copy stored for its session before it comes ready.
// The take credits that launch, so its ready sends nothing more.
func TestTheReadyOfTheLaunchAnAskWasDeliveredToSendsNothing(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	id := mergeForwardRowID(t, pool)
	wantKey := rowKey(t, pool, id)
	failed := machine.Claim()
	if err := machine.Handle(t.Context(), supervise.RequestAskedRetry{Claim: failed.Token, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatal(err)
	}
	machine.Wait()
	comesUp(t, machine, false)
	live := machine.Claim()
	if live.State != supervise.StateRegistered || live.Generation != 2 || live.Session == "" {
		t.Fatalf("the implementer is %s at launch %d/%q, want registered launch 2 before ready", live.State, live.Generation, live.Session)
	}
	drainAt(t, runner, 0, "store the ask for the registered launch before ready")
	attempts, sent := publisher.snapshot()
	if attempts != 1 || len(sent) != 1 || sent[0].topic != notify.RoleTopicPrefix+string(live.Token) ||
		sent[0].key != wantKey || sent[0].holder != live.Session || !sent[0].keep {
		t.Fatalf("stored %+v, want one copy for %q under row %d's key", sent, live.Session, id)
	}
	if credit := recordedSentLaunch(t, pool); credit != 0 || mergeForwardRowID(t, pool) != id {
		t.Fatalf("storage credited launch %d or replaced row %d before the take", credit, id)
	}
	reportNoticeTakenBy(t, runner, sent[0], live, runner.now())
	runNoticeRuntime(t, runner)
	askToldOnce(t, pool, publisher, owedAsk, live.Generation)
	if err := machine.Handle(t.Context(), supervise.RequestReady{Claim: live.Token, Generation: live.Generation, Session: live.Session}); err != nil {
		t.Fatalf("the implementer's ready: %v", err)
	}
	machine.Wait()
	drainAt(t, runner, 20*time.Minute, "a later attempt")
	askToldOnce(t, pool, publisher, owedAsk, live.Generation)
	if attempts, _ := publisher.snapshot(); attempts != 1 {
		t.Fatalf("ready and take produced %d publish attempts, want one", attempts)
	}
}

// When a listener acknowledges storage without naming the holder, the ask still waits for
// its receipt. The daemon credits the registered launch it read at publish, so that launch's
// ready does not send a second ask, whether it came before or after the receipt.
func TestAnAskDeliveredWhileTheListenerNamesNoHolderIsToldItsLaunchOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		readyFirst bool
	}{
		{"the launch is ready before the delivery", true},
		{"the launch comes ready after the delivery", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
			failed := machine.Claim()
			if err := machine.Handle(t.Context(), supervise.RequestAskedRetry{Claim: failed.Token, By: supervise.SuspendedByOperator}); err != nil {
				t.Fatal(err)
			}
			machine.Wait()
			comesUp(t, machine, tc.readyFirst)
			live := machine.Claim()
			if live.Generation != 2 || live.Session == "" {
				t.Fatalf("the implementer is at launch %d with session %q, want launch 2 with a registered session", live.Generation, live.Session)
			}
			id := mergeForwardRowID(t, pool)
			wantKey := rowKey(t, pool, id)
			publisher.holdBy(func() string { return "" })
			drainAt(t, runner, 0, "the listener stores the ask without naming its holder")
			_, delivered := publisher.snapshot()
			if len(delivered) != 1 || delivered[0].key != wantKey || delivered[0].holder != "" ||
				delivered[0].topic != notify.RoleTopicPrefix+string(live.Token) || !delivered[0].keep {
				t.Fatalf("stored %+v, want the one ask under row %d's key with no holder named", delivered, id)
			}
			if before := recordedSentLaunch(t, pool); before != 0 || mergeForwardRowID(t, pool) != id {
				t.Fatalf("storage credited launch %d or replaced row %d before its take", before, id)
			}
			// This older report names the role and publish key, but not the taking session.
			sessionsTakeDelivered(t, runner, delivered, runner.now())
			if sent := recordedSentLaunch(t, pool); sent != live.Generation {
				t.Fatalf("the take of the unnamed publish credited launch %d, want %d", sent, live.Generation)
			}
			if !tc.readyFirst {
				if err := machine.Handle(t.Context(), supervise.RequestReady{Claim: live.Token, Generation: live.Generation, Session: live.Session}); err != nil {
					t.Fatalf("the implementer's ready: %v", err)
				}
				machine.Wait()
			}
			drainAt(t, runner, 20*time.Minute, "a later attempt")
			drainAt(t, runner, 30*time.Minute, "the attempt after it")
			askToldOnce(t, pool, publisher, owedAsk, live.Generation)
			if attempts, _ := publisher.snapshot(); attempts != 1 {
				t.Fatalf("ready and take produced %d attempts, want one", attempts)
			}
		})
	}
}
