package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type savedEnd struct {
	token claim.Token
	ended shimwire.LauncherTurnEnded
	at    time.Time
}

type endRecorder struct {
	mu    sync.Mutex
	saved []savedEnd
	err   error
	again bool
}

func (r *endRecorder) RecordTaskwayRun(context.Context, store.TaskwayRun, time.Time) error {
	return nil
}

func (r *endRecorder) SaveTurnEnd(_ context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, at time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return false, r.err
	}
	r.saved = append(r.saved, savedEnd{token, ended, at})
	return !r.again, nil
}

func (r *endRecorder) ends() []savedEnd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]savedEnd(nil), r.saved...)
}

func turnEndRuns(t *testing.T, recorder taskwayRunRecorder, at time.Time) (*taskwayRuns, claim.Token) {
	t.Helper()
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: 8, PodUID: "pod-8"})
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true },
		recorder, func() time.Time { return at }, quietLogger())
	return runs, token
}

func turnEnd(generation uint64, session, turn string, number int) shimwire.LauncherTurnEnded {
	return shimwire.LauncherTurnEnded{ID: "end-" + turn, Generation: generation, Session: session,
		End: shimwire.LauncherTurnEnd{Turn: turn, Number: uint64(number), Reason: "completed"}}
}

func TestATurnEndedIsSavedAndAnsweredWithoutAnError(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC)
	recorder := &endRecorder{}
	runs, token := turnEndRuns(t, recorder, at)
	ended := turnEnd(8, "ses-8", "turn-1", 1)
	if err := runs.TurnEnded(context.Background(), token, "pod-8", ended, nil); err != nil {
		t.Fatalf("the end of the present run = %v, want it saved and answered", err)
	}
	saved := recorder.ends()
	if len(saved) != 1 || saved[0].token != token || saved[0].ended.End.Turn != "turn-1" || !saved[0].at.Equal(at) {
		t.Fatalf("saved ends = %+v, want the one end of %s at %s", saved, token, at)
	}
}

func TestAnEndOfAnEarlierRunOrOfADroppedConversationIsSavedAndAnswered(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		ended shimwire.LauncherTurnEnded
	}{
		{name: "an end of generation 7 while 8 runs", ended: turnEnd(7, "ses-7", "turn-7", 3)},
		{name: "an end of the conversation that a -4 dropped", ended: turnEnd(8, "ses-dropped", "turn-d", 1)},
		{name: "a repeat of an end the store already holds", ended: turnEnd(8, "ses-8", "turn-1", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorder := &endRecorder{again: true}
			runs, token := turnEndRuns(t, recorder, at)
			if err := runs.TurnEnded(context.Background(), token, "pod-8", tc.ended, nil); err != nil {
				t.Fatalf("%s = %v, want no error: an error makes the launcher send it for ever", tc.name, err)
			}
			if saved := recorder.ends(); len(saved) != 1 {
				t.Fatalf("saved ends = %+v, want the end kept once", saved)
			}
		})
	}
}

func TestAnEndTheStoreDoesNotTakeIsAnsweredWithItsError(t *testing.T) {
	t.Parallel()
	unwritten := errors.New("the store did not take the end")
	recorder := &endRecorder{err: unwritten}
	runs, token := turnEndRuns(t, recorder, time.Now())
	if err := runs.TurnEnded(context.Background(), token, "pod-8", turnEnd(8, "ses-8", "turn-2", 2), nil); !errors.Is(err, unwritten) {
		t.Fatalf("the end the store refused = %v, want %v, so the launcher sends it again", err, unwritten)
	}
}

func TestADaemonThatHoldsNoStoreYetRefusesAnEndSoTheLauncherKeepsIt(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	if err := runs.TurnEnded(context.Background(), token, "pod-8", turnEnd(8, "ses-8", "turn-3", 3), nil); err == nil {
		t.Fatal("the end at a daemon that holds no store = nil, want an error: nothing saved it")
	}
}

func TestATurnEndFromAnEarlierPodIsNotSavedAndCannotResetTheCurrentPodsNotices(t *testing.T) {
	t.Parallel()
	recorder := &endRecorder{}
	runs, token := turnEndRuns(t, recorder, time.Now())
	shortened := 0
	runs.tellAgain(func(claim.Token) { shortened++ })
	ended := turnEnd(7, "ses-7", "replayed-turn", 1)
	if err := runs.TurnEnded(t.Context(), token, "earlier-pod", ended, nil); err == nil {
		t.Error("the earlier pod's turn end was accepted")
	}
	if got := recorder.ends(); len(got) != 0 || shortened != 0 {
		t.Fatalf("the earlier pod saved %+v and shortened %d notices, want neither", got, shortened)
	}
	if err := runs.TurnEnded(t.Context(), token, "pod-8", ended, nil); err != nil {
		t.Fatalf("the current pod could not replay its earlier generation: %v", err)
	}
	if got := recorder.ends(); len(got) != 1 || shortened != 1 {
		t.Fatalf("the current pod saved %+v and shortened %d notices, want one of each", got, shortened)
	}
}

type delayedTurnEndRecorder struct {
	endRecorder
	afterSave func()
}

func (r *delayedTurnEndRecorder) SaveTurnEnd(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, at time.Time) (bool, error) {
	saved, err := r.endRecorder.SaveTurnEnd(ctx, token, ended, at)
	r.afterSave()
	return saved, err
}

func TestAStoredLauncherRefusalKeepsItsReceiptTime(t *testing.T) {
	t.Parallel()
	origin := time.Unix(1000, 0).UTC()
	now := origin
	pacer := wakepace.NewPacer(wakepace.New(8, 1, nil), func() time.Time { return now }, func(time.Time, func()) {})
	pacer.ReportCapacityRefusal("first", 429, origin)
	pacer.ReportCapacityRefusal("second", 529, origin)
	now = origin.Add(59 * time.Second)
	arrival := now
	recorder := &delayedTurnEndRecorder{afterSave: func() { now = now.Add(2 * time.Second) }}
	runs, token := turnEndRuns(t, recorder, arrival)
	runs.reportCapacityRefusals(pacer.ReportReceivedCapacityRefusal)
	end := turnEnd(8, "ses-8", "provider-delayed", 1)
	end.End.Reason, end.End.At = "failed", origin
	end.End.Error = &shimwire.LauncherTurnError{Code: "429", Message: "provider capacity refused", ProviderCode: true}
	if err := runs.TurnEnded(t.Context(), token, "pod-8", end, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	if saved := recorder.ends(); len(saved) != 1 || !saved[0].at.Equal(arrival) || !now.Equal(origin.Add(61*time.Second)) {
		t.Fatalf("the 59-second launcher error did not reach storage before the delay: %+v, at %s", saved, now)
	}
	if hold := pacer.CapacityHold(); hold == nil || !hold.Until.Equal(origin.Add(2*time.Minute)) {
		t.Fatalf("the accepted launcher refusal did not start a hold from the original receipt: %+v", hold)
	}
}
