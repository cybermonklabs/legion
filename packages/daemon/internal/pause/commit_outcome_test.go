package pause

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type faultedRig struct {
	*rig
	direct *store.Store
	fault  *testdb.CommitFault
}

func newFaultedRig(t *testing.T) *faultedRig {
	t.Helper()
	direct := testpg.CloneStore(t, "legion_pause")
	proxied, fault := testdb.CommitFaults(t, direct.Pool().Config().ConnString())
	faulted, err := testpg.OpenStore(context.Background(), proxied)
	if err != nil {
		t.Fatalf("open the store through the fault proxy: %v", err)
	}
	t.Cleanup(faulted.Close)
	seedClaims(t, direct)
	return &faultedRig{rig: rigOn(t, faulted, &testClock{at: pausedAt}), direct: direct, fault: fault}
}

func (r *faultedRig) openPause(t *testing.T) int64 {
	t.Helper()
	open, found, err := r.direct.OpenPause(context.Background(), "LEGION")
	if err != nil {
		t.Fatalf("read the open pause: %v", err)
	}
	if !found {
		return 0
	}
	return open.ID
}

func wantCounts(t *testing.T, got, want map[string]int, when string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got[name] != want[name] {
			t.Errorf("%s %s = %d, want %d", when, name, got[name], want[name])
		}
	}
}

func oneIf(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (r *faultedRig) pauseWork(t *testing.T) map[string]int {
	t.Helper()
	open := r.openPause(t)
	flag, _ := r.svc.Paused()
	return map[string]int{
		"pause lines":             len(lines(t, r.log, "pause: the project is paused")),
		"Effects.Paused calls":    len(r.effects.pausedCalls()),
		"flags holding the pause": oneIf(open != 0 && flag == open),
	}
}

func each(n int) map[string]int {
	return map[string]int{"pause lines": n, "Effects.Paused calls": n, "flags holding the pause": n}
}

const pauseMatch = "insert into project_pauses"

func TestAPauseWhoseCommitReplyIsLostKeepsItsSuccessWork(t *testing.T) {
	ctx := context.Background()
	replyLost := func(t *testing.T, r *faultedRig) store.Pause {
		t.Helper()
		fired := r.fault.Cut(pauseMatch, testdb.CutAfterCommit)
		pause, err := r.svc.Pause(ctx, operator, "the model provider is down")
		testdb.Met(t, fired)
		if err != nil {
			t.Errorf("the pause whose commit landed and whose reply was lost = %v, want nil", err)
		}
		if r.openPause(t) == 0 {
			t.Fatal("the pause whose reply was lost made no pause: the cut came before the commit")
		}
		wantCounts(t, r.pauseWork(t), each(1), "committed with its reply lost, but")
		return pause
	}
	t.Run("reply_lost", func(t *testing.T) {
		replyLost(t, newFaultedRig(t))
	})
	t.Run("rollback", func(t *testing.T) {
		r := newFaultedRig(t)
		fired := r.fault.Cut(pauseMatch, testdb.CutBeforeCommit)
		_, err := r.svc.Pause(ctx, operator, "the model provider is down")
		testdb.Met(t, fired)
		if err == nil {
			t.Error("the pause whose commit never landed = nil, want its failure")
		}
		if r.openPause(t) != 0 {
			t.Fatal("the pause of a commit that never landed is there")
		}
		wantCounts(t, r.pauseWork(t), each(0), "after a commit that never landed")
		if _, err := r.svc.Pause(ctx, operator, "the model provider is down"); err != nil {
			t.Fatalf("the retry with no fault = %v, want nil", err)
		}
		wantCounts(t, r.pauseWork(t), each(1), "after the retry that made the pause")
	})
	t.Run("duplicate_retry", func(t *testing.T) {
		r := newFaultedRig(t)
		first := replyLost(t, r)
		var standing *store.AlreadyPausedError
		if _, err := r.svc.Pause(ctx, operator, "again"); !errors.As(err, &standing) || standing.Standing.ID != first.ID {
			t.Fatalf("the retry after a committed pause = %v, want an AlreadyPausedError naming pause %d", err, first.ID)
		}
		wantCounts(t, r.pauseWork(t), each(1), "committed and its retry refused, but")
	})
	t.Run("unknown", func(t *testing.T) {
		r := newFaultedRig(t)
		fired := r.fault.Cut(pauseMatch, testdb.CutAfterCommitRefusing)
		_, err := r.svc.Pause(ctx, operator, "the model provider is down")
		testdb.Met(t, fired)
		if !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
			t.Fatalf("the pause whose outcome the store cannot say = %v, want ErrCommitOutcomeUnknown", err)
		}
		if r.openPause(t) == 0 {
			t.Fatal("the direct store holds no open pause: the cut came before the commit")
		}
		wantCounts(t, r.pauseWork(t), each(0), "before the store answers")
		r.fault.Refuse(false)
		testwait.WithinPolling(t, testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll,
			"the pause's line once the store says it committed", func() bool {
				return len(lines(t, r.log, "pause: the project is paused")) == 1
			})
		wantCounts(t, r.pauseWork(t), map[string]int{"Effects.Paused calls": 0, "flags holding the pause": 0},
			"once the store answered and before a Refresh, the flag is the Refresh's to set:")
		for range 2 {
			if err := r.svc.Refresh(ctx); err != nil {
				t.Fatalf("Refresh: %v", err)
			}
		}
		wantCounts(t, r.pauseWork(t), each(1), "after two Refreshes")
		if calls := r.effects.pausedCalls(); len(calls) == 1 &&
			(!slices.Equal(tokens(calls[0].asked), []claim.Token{claim.ControllerToken("legion"), implementer, tester}) || calls[0].flag != r.openPause(t)) {
			t.Errorf("the Refresh's Effects.Paused asked %v with the flag at %d, want the claims the pause's transaction asked and the flag set",
				tokens(calls[0].asked), calls[0].flag)
		}
		var standing *store.AlreadyPausedError
		if _, err := r.svc.Pause(ctx, operator, "again"); !errors.As(err, &standing) {
			t.Fatalf("the retry after the pause the store answered = %v, want an AlreadyPausedError", err)
		}
		wantCounts(t, r.pauseWork(t), each(1), "after the retry the store refused")
	})
}

const refreshReadHold = 3 * time.Second

func TestAPauseHookThatLandsInsideARefreshKeepsThePausesEffectsOwed(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		inside bool
	}{{"control_hook_before_the_refresh", false}, {"hook_between_the_refresh_read_and_its_act", true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFaultedRig(t)
			commit := func() (store.Pause, []store.PauseStopClaim) {
				t.Helper()
				pause, asked, err := r.direct.Pause(ctx, store.PauseRequest{Project: "LEGION", By: operator,
					Reason: "the model provider is down", At: pausedAt, StopRow: StopRow})
				if err != nil {
					t.Fatalf("commit the pause on the direct store: %v", err)
				}
				return pause, asked
			}
			if tc.inside {
				fired := r.fault.HoldReply("ended_at is null", refreshReadHold)
				refreshed := make(chan error, 1)
				go func() { refreshed <- r.svc.Refresh(ctx) }()
				testdb.Met(t, fired)
				pause, asked := commit()
				select {
				case err := <-refreshed:
					t.Fatalf("the Refresh returned (%v) before the pause committed: nothing landed between its read and its act", err)
				default:
				}
				recorded := make(chan struct{})
				go func() {
					defer close(recorded)
					r.svc.owed.pauseCommitted(pause, asked)
				}()
				if err := testwait.Receive(t, "the held Refresh to return", refreshed); err != nil {
					t.Fatalf("the held Refresh: %v", err)
				}
				testwait.Receive(t, "the pause's commit hook record to end", recorded)
			} else {
				pause, asked := commit()
				r.svc.owed.pauseCommitted(pause, asked)
			}
			for range 2 {
				if err := r.svc.Refresh(ctx); err != nil {
					t.Fatalf("Refresh: %v", err)
				}
			}
			flag, _ := r.svc.Paused()
			if open := r.openPause(t); open == 0 || flag != open {
				t.Fatalf("the flag after two Refreshes = %d, want the open pause %d", flag, open)
			}
			if got := len(r.effects.pausedCalls()); got != 1 {
				t.Errorf("Effects.Paused calls after two Refreshes = %d, want 1: the committed pause's owed catch-up never runs", got)
			}
		})
	}
}

func (r *faultedRig) resumeWork(t *testing.T) map[string]int {
	t.Helper()
	_, flagged := r.svc.Paused()
	return map[string]int{
		"resume lines":          len(lines(t, r.log, "pause: the project is resumed")),
		"held-row line sets":    len(lines(t, r.log, HeldRowReleasedMessage)) / 2,
		"Effects.Resumed calls": len(r.effects.resumedCalls()),
		"flags cleared":         oneIf(!flagged),
	}
}

func eachResume(n int) map[string]int {
	return map[string]int{"resume lines": n, "held-row line sets": n, "Effects.Resumed calls": n, "flags cleared": n}
}

const resumeMatch = "update project_pauses"

func pausedFaultedRig(t *testing.T) (*faultedRig, store.Pause) {
	t.Helper()
	r := newFaultedRig(t)
	pause, err := r.svc.Pause(context.Background(), operator, "the model provider is down")
	if err != nil {
		t.Fatalf("pause: %v", err)
	}
	seedHeld(t, r.direct)
	r.clock.Advance(30 * time.Minute)
	return r, pause
}

func TestAResumeWhoseCommitReplyIsLostKeepsItsSuccessWork(t *testing.T) {
	ctx := context.Background()
	replyLost := func(t *testing.T, r *faultedRig) {
		t.Helper()
		fired := r.fault.Cut(resumeMatch, testdb.CutAfterCommit)
		_, _, err := r.svc.Resume(ctx, controller)
		testdb.Met(t, fired)
		if err != nil {
			t.Errorf("the resume whose commit landed and whose reply was lost = %v, want nil", err)
		}
		if r.openPause(t) != 0 {
			t.Fatal("the resume whose reply was lost ended no pause: the cut came before the commit")
		}
		wantCounts(t, r.resumeWork(t), eachResume(1), "committed with its reply lost, but")
	}
	t.Run("reply_lost", func(t *testing.T) {
		r, _ := pausedFaultedRig(t)
		replyLost(t, r)
	})
	t.Run("rollback", func(t *testing.T) {
		r, pause := pausedFaultedRig(t)
		fired := r.fault.Cut(resumeMatch, testdb.CutBeforeCommit)
		_, _, err := r.svc.Resume(ctx, controller)
		testdb.Met(t, fired)
		if err == nil {
			t.Error("the resume whose commit never landed = nil, want its failure")
		}
		if r.openPause(t) != pause.ID {
			t.Fatalf("the open pause after a resume that never landed = %d, want pause %d still", r.openPause(t), pause.ID)
		}
		wantCounts(t, r.resumeWork(t), eachResume(0), "after a commit that never landed")
		if _, _, err := r.svc.Resume(ctx, controller); err != nil {
			t.Fatalf("the retry with no fault = %v, want nil", err)
		}
		wantCounts(t, r.resumeWork(t), eachResume(1), "after the retry that ended the pause")
	})
	t.Run("duplicate_retry", func(t *testing.T) {
		r, _ := pausedFaultedRig(t)
		replyLost(t, r)
		var notPaused *store.NotPausedError
		if _, _, err := r.svc.Resume(ctx, controller); !errors.As(err, &notPaused) {
			t.Fatalf("the retry after a committed resume = %v, want a NotPausedError", err)
		}
		wantCounts(t, r.resumeWork(t), eachResume(1), "committed and its retry refused, but")
	})
	t.Run("unknown", func(t *testing.T) {
		r, pause := pausedFaultedRig(t)
		owed := store.PauseStopClaim{Claim: implementer, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer, Generation: 1}
		if err := store.Transact(ctx, r.direct.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := store.OwePauseLaunchTx(ctx, tx, pause, owed, pausedAt.Add(time.Minute)); err != nil {
				return err
			}
			_, err := r.direct.PutClaim(ctx, supervise.Claim{Token: owed.Claim, Project: "legion",
				Tree: owed.Tree, Issue: owed.Issue, Role: owed.Role, Generation: owed.Generation, State: supervise.StateQueued})
			return err
		}); err != nil {
			t.Fatalf("record the completed pause stop and its queued claim: %v", err)
		}
		fired := r.fault.Cut(resumeMatch, testdb.CutAfterCommitRefusing)
		_, _, err := r.svc.Resume(ctx, controller)
		testdb.Met(t, fired)
		if !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
			t.Fatalf("the resume whose outcome the store cannot say = %v, want ErrCommitOutcomeUnknown", err)
		}
		if r.openPause(t) != 0 {
			t.Fatal("the direct store still holds the pause open: the cut came before the commit")
		}
		stored, found, err := r.direct.ReadClaim(ctx, implementer)
		if err != nil || !found || stored.State != supervise.StateQueued || stored.Generation != 1 ||
			stored.Locator != nil || !stored.BootRelaunchOwed {
			t.Fatalf("the committed resume left state %s, generation %d, locator %+v, wake owed %t (found %t, err %v), want a queued wake at generation 1 with no process",
				stored.State, stored.Generation, stored.Locator, stored.BootRelaunchOwed, found, err)
		}
		wantCounts(t, r.resumeWork(t), eachResume(0), "before the store answers")
		r.fault.Refuse(false)
		testwait.WithinPolling(t, testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll,
			"the resume effect registered by the commit hook", func() bool {
				r.svc.owed.mu.Lock()
				defer r.svc.owed.mu.Unlock()
				return slices.ContainsFunc(r.svc.owed.resumes, func(r owedResume) bool { return r.ended.ID == pause.ID })
			})
		wantCounts(t, r.resumeWork(t), map[string]int{"Effects.Resumed calls": 0, "flags cleared": 0},
			"once the store answered and before a Refresh, the flag is the Refresh's to clear:")
		for range 2 {
			if err := r.svc.Refresh(ctx); err != nil {
				t.Fatalf("Refresh: %v", err)
			}
		}
		wantCounts(t, r.resumeWork(t), eachResume(1), "after two Refreshes")
		calls := r.effects.resumedCalls()
		if len(calls) != 1 || calls[0].ended.ID != pause.ID || !calls[0].ended.Ended() || calls[0].flagged {
			t.Fatalf("the Refresh's Effects.Resumed got %+v, want one call with pause %d as it ended, with the flag cleared", calls, pause.ID)
		}
		var launches []claim.Token
		for _, l := range calls[0].owed {
			launches = append(launches, l.Claim)
		}
		if !slices.Equal(launches, []claim.Token{implementer}) {
			t.Errorf("the Refresh's Effects.Resumed got owed launches %v, want the one the pause owes, %s", launches, implementer)
		}
		var notPaused *store.NotPausedError
		if _, _, err := r.svc.Resume(ctx, controller); !errors.As(err, &notPaused) {
			t.Fatalf("the retry after the resume the store answered = %v, want a NotPausedError", err)
		}
		wantCounts(t, r.resumeWork(t), eachResume(1), "after the retry the store refused")
	})
}
