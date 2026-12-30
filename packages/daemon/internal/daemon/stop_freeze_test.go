package daemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAStopFreezesTheTeamItReachesBeforeItsTransactionAndThawsItWhereTheStopDoesNotApply runs
// gcStopped's local stop through the issue worker, in either order, with a runtime that records
// each freeze and thaw of a claim's session. The grandchild's working session is frozen before
// the stop's transaction marks it, and stays frozen once the stop ends it. After its own resume
// starts a successor session, a new notice of the same stop freezes the successor before its
// transaction, applies nothing, and thaws it. No bystander is ever frozen.
func TestAStopFreezesTheTeamItReachesBeforeItsTransactionAndThawsItWhereTheStopDoesNotApply(t *testing.T) {
	t.Parallel()
	shape := gcShapes[slices.IndexFunc(gcShapes, func(s gcShape) bool { return s.name == "backlog intermediate" })]
	for _, noticesFirst := range []bool{false, true} {
		t.Run(gcOrder(noticesFirst), func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, shape, gcStopped, "")
			f := r.freezeWith()
			move, notices := r.localStop(gcLocalBacklog)
			all := slices.Concat([]intake.IssueHint{move}, notices)
			if noticesFirst {
				all = slices.Concat(notices, []intake.IssueHint{move})
			}
			r.readAll(all)
			r.requireGrandchildStopped("after the stop")
			working := freezePlace{token: mustClaimToken(t, gcGrandchild, claim.RoleImplementer), session: "ses-" + gcGrandchild}
			got := f.of(working)
			if got.freezes == 0 || !got.frozen || got.markAtFirstFreeze != "" {
				t.Fatalf("after the stop: the grandchild's working session %+v, want it frozen before the stop's transaction marked "+
					"the grandchild (mark %q at its first freeze), and still frozen once the stop ends it", got, got.markAtFirstFreeze)
			}
			f.requireNeverFrozen(t, "after the stop", gcParent, gcSibling, gcUnrelated)

			successor, before := r.resumeOnItsOwnTodo()
			again := r.notices(gcLocalBacklog.actor, "backlog", move.Revision, r.openBelow()...)
			r.readAll(again)
			const stage = "after a new notice of the stop, delivered after the grandchild's own resume"
			r.requireResumedUntouched(stage, successor, before)
			resumed := freezePlace{token: working.token, session: "ses-" + gcGrandchild + "-successor"}
			if got := f.of(resumed); got.freezes == 0 || got.frozen {
				t.Fatalf("%s: the grandchild's successor session %+v, want it frozen before the notice's transaction and thawed "+
					"after it, since the stop does not apply to it", stage, got)
			}
			t.Logf("%s: the longest freeze of the grandchild's successor session, frozen and thawed with no stop applied, held it %s",
				stage, f.of(resumed).longest)
			if longest := f.of(resumed).longest; longest > unappliedFreezeHold {
				t.Errorf("%s: a freeze held the grandchild's successor session %s, though the stop did not apply to it; want at most %s",
					stage, longest, unappliedFreezeHold)
			}
			f.requireNeverFrozen(t, stage, gcParent, gcSibling, gcUnrelated)
			place, longest := f.longestHold(working)
			t.Logf("%s: the longest freeze of any session the stop does not end held session %s of %s for %s", stage, place.session,
				place.token, longest)
			if longest > awaitedMoveHold {
				t.Errorf("%s: a freeze held session %s of %s for %s, which the stop does not end; want at most %s", stage, place.session,
					place.token, longest, awaitedMoveHold)
			}
		})
	}
}

// TestAFreezeHeldForAStoppedIssuesOwnMoveEndsWhenThatMoveDoesNotCome delivers the grandchild's
// own notice of gcStopped's stop and never gcStopped's own move. The notice holds frozen what the
// record holds beneath gcStopped, gcHeld included, for gcStopped's own move, which the record has
// not taken yet; the stop does not end gcHeld, which an earlier stop holds, so with no move its
// freeze ends within a few seconds. The grandchild, which the notice stops, stays frozen.
func TestAFreezeHeldForAStoppedIssuesOwnMoveEndsWhenThatMoveDoesNotCome(t *testing.T) {
	t.Parallel()
	shape := gcShapes[slices.IndexFunc(gcShapes, func(s gcShape) bool { return s.name == "backlog intermediate" })]
	r := newGCRig(t, gcLocal, shape, gcStopped, "")
	f := r.freezeWith()
	_, notices := r.localStop(gcLocalBacklog)
	r.read(notices[slices.IndexFunc(notices, func(hint intake.IssueHint) bool { return hint.Issue == gcGrandchild })])
	held := freezePlace{token: mustClaimToken(t, gcHeld, claim.RoleImplementer), session: "ses-" + gcHeld}
	working := freezePlace{token: mustClaimToken(t, gcGrandchild, claim.RoleImplementer), session: "ses-" + gcGrandchild}
	const read = "after the grandchild's notice, with gcStopped's own move not read"
	if got := f.of(held); !got.frozen {
		t.Fatalf("%s: %s's working session %+v, want it held frozen for gcStopped's own move", read, gcHeld, got)
	}
	testwait.WithinPolling(t, time.Minute, testwait.Poll, gcHeld+"'s freeze to end with no move of gcStopped", func() bool {
		return !f.of(held).frozen
	})
	longest := f.of(held).longest
	t.Logf("%s: the freeze held %s's working session %s with no move of gcStopped", read, gcHeld, longest)
	if longest > awaitedMoveHold {
		t.Errorf("%s: a freeze held %s's working session %s with no move of gcStopped; want at most %s", read, gcHeld, longest, awaitedMoveHold)
	}
	if got := f.of(working); !got.frozen {
		t.Errorf("%s: the grandchild's working session %+v, want it frozen, since the notice stops it", read, got)
	}
	f.requireNeverFrozen(t, read, gcParent, gcSibling, gcUnrelated)
}

// TestAStopWhoseTransactionFailsThawsWhatItFroze fails the transaction of the grandchild's own
// notice of gcStopped's stop: the freeze taken before it is thawed and the grandchild runs on
// unmarked. The same notice read again with no fault stops the grandchild and leaves it frozen,
// so the thaw comes from the failed transaction, not from the notice.
func TestAStopWhoseTransactionFailsThawsWhatItFroze(t *testing.T) {
	t.Parallel()
	shape := gcShapes[slices.IndexFunc(gcShapes, func(s gcShape) bool { return s.name == "backlog intermediate" })]
	r := newGCRig(t, gcLocal, shape, gcStopped, "")
	f := r.freezeWith()
	_, notices := r.localStop(gcLocalBacklog)
	own := notices[slices.IndexFunc(notices, func(hint intake.IssueHint) bool { return hint.Issue == gcGrandchild })]
	working := freezePlace{token: mustClaimToken(t, gcGrandchild, claim.RoleImplementer), session: "ses-" + gcGrandchild}

	handlers := r.queue.lifecycleHandlers
	r.queue.lifecycleHandlers = append(slices.Clone(handlers), failingStopOf(gcGrandchild))
	err := r.readExpectingError(own)
	r.queue.lifecycleHandlers = handlers
	if !errors.Is(err, errFailedStopTransaction) {
		t.Fatalf("premise: the read of the grandchild's notice with the faulted transaction answered %v, want %v", err, errFailedStopTransaction)
	}
	const failed = "after the stop's transaction failed"
	if got := readIssue(t, r.pool, gcGrandchild); got == nil || got.StoppedBy != "" {
		t.Fatalf("premise: %s, %s stands as %+v, want it unmarked", failed, gcGrandchild, got)
	}
	if got := f.of(working); got.freezes == 0 || got.frozen {
		t.Fatalf("%s: the grandchild's working session %+v, want it frozen before the transaction and thawed after it failed", failed, got)
	}
	t.Logf("%s: the freeze held the grandchild's working session %s", failed, f.of(working).longest)
	if longest := f.of(working).longest; longest > unappliedFreezeHold {
		t.Errorf("%s: a freeze held the grandchild's working session %s; want at most %s", failed, longest, unappliedFreezeHold)
	}

	r.read(own)
	const applied = "after the same notice read again with no fault"
	if got := readIssue(t, r.pool, gcGrandchild); got == nil || got.StoppedBy != gcStopped {
		t.Fatalf("%s: %s stands as %+v, want it stopped by %s", applied, gcGrandchild, got, gcStopped)
	}
	if got := f.of(working); !got.frozen {
		t.Fatalf("%s: the grandchild's working session %+v, want it frozen, since the stop ends it", applied, got)
	}
	f.requireNeverFrozen(t, applied, gcParent, gcSibling, gcUnrelated)
}

var errFailedStopTransaction = errors.New("the case fails the stop's transaction")

type failingStopOf string

func (f failingStopOf) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if stop, ok := fact.(intake.StopReached); ok && stop.Issue == string(f) {
		return intake.Result{}, errFailedStopTransaction
	}
	return intake.Result{}, nil
}

func (r *gcRig) readExpectingError(hint intake.IssueHint) error {
	r.t.Helper()
	done := make(chan error, 1)
	if !r.queue.offer(r.t.Context(), hint, func(err error) { done <- err }) {
		r.t.Fatalf("the issue worker refused the read of %s", hint.Issue)
	}
	select {
	case err := <-done:
		r.settle()
		return err
	case <-time.After(time.Minute):
		r.t.Fatalf("the issue worker did not finish its read of %s within a minute", hint.Issue)
		return nil
	}
}

type freezePlace struct {
	token   claim.Token
	session string
}

const (
	unappliedFreezeHold = 3 * time.Second
	awaitedMoveHold     = 7 * time.Second
)

type placeFreezes struct {
	freezes, thaws    int
	frozen            bool
	markAtFirstFreeze string
	frozenAt          time.Time
	longest           time.Duration
}

type recordingFreezer struct {
	pool   *store.Pool
	mu     sync.Mutex
	places map[freezePlace]*placeFreezes
}

func (r *gcRig) freezeWith() *recordingFreezer {
	f := &recordingFreezer{pool: r.pool, places: map[freezePlace]*placeFreezes{}}
	r.queue.work.freezer, r.queue.work.freezeClaims = f, f.claims
	return f
}

func (f *recordingFreezer) claims(ctx context.Context, issues []string) ([]supervise.Claim, error) {
	rows, err := f.pool.Query(ctx, `select token, issue, role, generation, session from claims
		where project = 'legion' and issue = any($1) order by token`, issues)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claims []supervise.Claim
	for rows.Next() {
		var token, issue, role, session string
		var generation int64
		if err := rows.Scan(&token, &issue, &role, &generation, &session); err != nil {
			return nil, err
		}
		claims = append(claims, supervise.Claim{Token: claim.Token(token), Project: "legion", Issue: issue, Role: claim.Role(role),
			Generation: uint64(generation), Session: session, Locator: &runtime.Locator{Runtime: runtime.RuntimeSandbox,
				Claim: claim.Token(token), Incarnation: session, Sandbox: &runtime.SandboxLocator{Namespace: "legion",
					Name: "pod-" + issue, PodUID: "uid-" + issue, Container: runtime.IssuePodContainer, Generation: uint64(generation)}}})
	}
	return claims, rows.Err()
}

func (f *recordingFreezer) Freeze(ctx context.Context, loc runtime.Locator) error {
	issue, _, _ := loc.Claim.Cut()
	var mark string
	if err := f.pool.QueryRow(ctx, `select coalesce(stopped_by, '') from issues where key = $1`, issue).Scan(&mark); err != nil &&
		!errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	place := f.place(loc)
	if place.freezes == 0 {
		place.markAtFirstFreeze = mark
	}
	place.freezes++
	if !place.frozen {
		place.frozen, place.frozenAt = true, time.Now()
	}
	return nil
}

func (f *recordingFreezer) Thaw(_ context.Context, loc runtime.Locator) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	place := f.place(loc)
	place.thaws++
	if place.frozen {
		place.longest = max(place.longest, time.Since(place.frozenAt))
	}
	place.frozen = false
	return nil
}

func (f *recordingFreezer) place(loc runtime.Locator) *placeFreezes {
	key := freezePlace{token: loc.Claim, session: loc.Incarnation}
	if f.places[key] == nil {
		f.places[key] = &placeFreezes{}
	}
	return f.places[key]
}

func (f *recordingFreezer) of(place freezePlace) placeFreezes {
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := f.places[place]; got != nil {
		return *got
	}
	return placeFreezes{}
}

func (f *recordingFreezer) longestHold(except ...freezePlace) (freezePlace, time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var place freezePlace
	var longest time.Duration
	for key, got := range f.places {
		if !slices.Contains(except, key) && got.longest > longest {
			place, longest = key, got.longest
		}
	}
	return place, longest
}

func (f *recordingFreezer) requireNeverFrozen(t *testing.T, stage string, issues ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for place, got := range f.places {
		issue, _, _ := place.token.Cut()
		if slices.Contains(issues, issue) && got.freezes > 0 {
			t.Errorf("%s: %s, which the stop does not reach, was frozen: session %s %+v", stage, issue, place.session, *got)
		}
	}
}
