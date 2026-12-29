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
)

type savedEnd struct {
	token claim.Token
	ended shimwire.LauncherTurnEnded
	at    time.Time
}

type endRecorder struct {
	mu        sync.Mutex
	runs      map[claim.Token]store.TaskwayRun
	saved     []savedEnd
	err       error
	again     bool
	forgot    []forgotConversation
	forgotten chan struct{}
}

func (r *endRecorder) TaskwayRun(_ context.Context, token claim.Token) (store.TaskwayRun, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, found := r.runs[token]
	return run, found, nil
}

func (r *endRecorder) RecordTaskwayRun(context.Context, store.TaskwayRun, time.Time) error {
	return nil
}

func (r *endRecorder) ForgetTaskwayConversation(_ context.Context, token claim.Token, generation uint64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forgot = append(r.forgot, forgotConversation{token, generation})
	if r.forgotten != nil {
		r.forgotten <- struct{}{}
	}
	return r.err
}

type forgotConversation struct {
	token      claim.Token
	generation uint64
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
	recorder := &endRecorder{runs: map[claim.Token]store.TaskwayRun{}}
	runs, token := turnEndRuns(t, recorder, at)
	ended := turnEnd(8, "ses-8", "turn-1", 1)
	if err := runs.TurnEnded(context.Background(), token, ended); err != nil {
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
			recorder := &endRecorder{runs: map[claim.Token]store.TaskwayRun{}, again: true}
			runs, token := turnEndRuns(t, recorder, at)
			if err := runs.TurnEnded(context.Background(), token, tc.ended); err != nil {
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
	recorder := &endRecorder{runs: map[claim.Token]store.TaskwayRun{}, err: unwritten}
	runs, token := turnEndRuns(t, recorder, time.Now())
	if err := runs.TurnEnded(context.Background(), token, turnEnd(8, "ses-8", "turn-2", 2)); !errors.Is(err, unwritten) {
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
	if err := runs.TurnEnded(context.Background(), token, turnEnd(8, "ses-8", "turn-3", 3)); err == nil {
		t.Fatal("the end at a daemon that holds no store = nil, want an error: nothing saved it")
	}
}

func TestAProgramThatDidNotKnowItsConversationDropsItFromTheRecord(t *testing.T) {
	t.Parallel()
	recorder := &endRecorder{runs: map[claim.Token]store.TaskwayRun{}, forgotten: make(chan struct{}, 1)}
	runs, token := turnEndRuns(t, recorder, time.Now())
	runs.AgentConversationUnknown(token, "pod-8", 8)
	select {
	case <-recorder.forgotten:
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon never dropped the conversation of the run")
	}
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if len(recorder.forgot) != 1 || recorder.forgot[0].token != token || recorder.forgot[0].generation != 8 {
		t.Fatalf("the daemon dropped %+v, want the conversation of generation 8 of %s", recorder.forgot, token)
	}
}
