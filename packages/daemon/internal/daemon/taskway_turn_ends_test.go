package daemon

import (
	"context"
	"errors"
	"slices"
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
	mu     sync.Mutex
	saved  []savedEnd
	asked  map[string]string
	asking func()
	taking func()
	unkept error
	taken  map[string]bool
	rests  []restingClaim
	err    error
	again  bool
}

type restingClaim struct {
	generation uint64
	activity   claim.SessionActivity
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

func (r *endRecorder) TurnEndOf(_ context.Context, session, turn string) (shimwire.LauncherTurnEnd, bool, error) {
	for _, saved := range slices.Backward(r.ends()) {
		if saved.ended.Session == session && (turn == "" && !saved.ended.End.Compaction || saved.ended.End.Turn == turn) {
			return saved.ended.End, true, nil
		}
	}
	return shimwire.LauncherTurnEnd{}, false, nil
}

func (r *endRecorder) AskedForReport(_ context.Context, launch claim.TaskLaunch, turn string, still func() error) (bool, error) {
	if r.asking != nil {
		r.asking()
	}
	if err := errors.Join(still(), r.unkept); err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.asked == nil {
		r.asked = map[string]string{}
	}
	if _, asked := r.asked[launch.Attempt]; !asked {
		r.asked[launch.Attempt] = turn
	}
	return r.asked[launch.Attempt] == turn, nil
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
	if err := runs.TurnEnded(context.Background(), token, "pod-8", ended); err != nil {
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
			if err := runs.TurnEnded(context.Background(), token, "pod-8", tc.ended); err != nil {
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
	if err := runs.TurnEnded(context.Background(), token, "pod-8", turnEnd(8, "ses-8", "turn-2", 2)); !errors.Is(err, unwritten) {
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
	if err := runs.TurnEnded(context.Background(), token, "pod-8", turnEnd(8, "ses-8", "turn-3", 3)); err == nil {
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
	if err := runs.TurnEnded(t.Context(), token, "earlier-pod", ended); err == nil {
		t.Error("the earlier pod's turn end was accepted")
	}
	if got := recorder.ends(); len(got) != 0 || shortened != 0 {
		t.Fatalf("the earlier pod saved %+v and shortened %d notices, want neither", got, shortened)
	}
	if err := runs.TurnEnded(t.Context(), token, "pod-8", ended); err != nil {
		t.Fatalf("the current pod could not replay its earlier generation: %v", err)
	}
	if got := recorder.ends(); len(got) != 1 || shortened != 1 {
		t.Fatalf("the current pod saved %+v and shortened %d notices, want one of each", got, shortened)
	}
}

func TestATurnEndOfAnAgentThatIsGoneIsSaved(t *testing.T) {
	t.Parallel()
	recorder := &endRecorder{}
	runs, token := turnEndRuns(t, recorder, time.Now())
	runs.Forgot(token)
	if err := runs.TurnEnded(t.Context(), token, "pod-8", turnEnd(8, "ses-8", "last-turn", 1)); err != nil {
		t.Fatalf("the agent died before its launcher could tell the end of its turn, and no run of it comes any more: %v", err)
	}
	if got := recorder.ends(); len(got) != 1 {
		t.Fatalf("the daemon saved the ends %+v, want the one of the dead agent", got)
	}
}

func (r *endRecorder) TakenWaits(_ context.Context, session string) (map[string]store.TakenWait, error) {
	if r.taking != nil {
		r.taking()
	}
	waits := map[string]store.TakenWait{}
	for _, saved := range r.ends() {
		for _, key := range saved.ended.End.Saved {
			if ownJob, taken := r.taken[key]; taken && saved.ended.Session == session {
				waits[key] = store.TakenWait{Turn: saved.ended.End.Turn, Generation: saved.ended.Generation, OwnJob: ownJob}
			}
		}
	}
	return waits, nil
}

func (r *endRecorder) PutClaimActivity(_ context.Context, _ claim.Token, generation uint64, activity claim.SessionActivity) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rests = append(r.rests, restingClaim{generation, activity})
	return true, nil
}
