package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func storedRelaunch(t *testing.T, st *Store) (supervise.Claim, supervise.RelaunchAttempt) {
	t.Helper()
	ctx := context.Background()
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := st.OpenTreeLifecycle(ctx, c.Project, c.Tree, treelifecycle.AuthorityOperator); err != nil { t.Fatal(err) }
	var err error
	if c, err = st.AdmitClaim(ctx, c); err != nil { t.Fatal(err) }
	c = onlyClaim(t, st)
	plan, err := runtime.NewRelaunchStopPlan(runtime.RelaunchStopPlanData{AttemptID: "attempt-a", Target: *c.Locator, Role: c.Role, Generation: c.Generation, StopGrace: 10*time.Second, TmuxServer: "/state/tmux.sock"})
	if err != nil { t.Fatal(err) }
	a, err := supervise.NewRelaunchAttempt("attempt-a", c, plan, "Envoy cannot reach the session", at(20))
	if err != nil { t.Fatal(err) }
	w, err := st.BeginRelaunchAttempt(ctx, c, a)
	if err != nil || w.Disposition != supervise.AttemptApplied { t.Fatalf("begin = %+v, %v", w, err) }
	return c, w.Attempt
}

func endedRelaunch(t *testing.T, st *Store) (supervise.Claim, supervise.RelaunchAttempt) {
	t.Helper()
	c, a := storedRelaunch(t, st)
	w, err := st.DispatchRelaunchAttempt(context.Background(), c.Token, a.ID, "dispatch-a", a.Plan)
	if err != nil || !w.Confirmed() { t.Fatalf("dispatch = %+v, %v", w, err) }
	a = w.Attempt
	next := c
	next.State, next.Locator, next.ProcessBackend = supervise.StateLaunching, nil, supervise.ProcessBackend{}
	w, err = st.SettleRelaunchAttempt(context.Background(), c.Token, a.ID, supervise.EndedRelaunch{Expected: supervise.RelaunchStandingOf(c), Observation: runtime.Observation{Locator: a.Target, Kind: runtime.Gone}, Next: next, Continue: true, At: at(21)})
	if err != nil || !w.Confirmed() || w.Attempt.Continuation.State != supervise.ContinuationQueued { t.Fatalf("end = %+v, %v", w, err) }
	return *w.Claim, w.Attempt
}

func TestARelaunchAttemptSurvivesAReopenAndAnOrdinaryClaimWrite(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	c, a := storedRelaunch(t, st)
	c.LastStartFailure = "an unrelated observation"
	if err := st.PutClaim(context.Background(), c); err != nil { t.Fatal(err) }
	read := onlyClaim(t, reopened(t, st))
	if read.RelaunchAttempt == nil || read.RelaunchAttempt.ID != a.ID || read.RelaunchAttempt.Phase != supervise.RelaunchPrepared || !read.LastRelaunch.IsZero() { t.Fatalf("restored claim = %+v", read) }
	c.Generation++
	if err := st.PutClaim(context.Background(), c); supervise.SortClaimWriteFailure(err) != supervise.WriteRefused { t.Fatalf("competing launch = %v", err) }
}

func TestALateNoSendProofCannotRefuseANewerDispatch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	c, a := storedRelaunch(t, st)
	first, err := st.DispatchRelaunchAttempt(context.Background(), c.Token, a.ID, "first", a.Plan)
	if err != nil { t.Fatal(err) }
	replayed, err := st.DispatchRelaunchAttempt(context.Background(), c.Token, a.ID, "first", a.Plan)
	if err != nil || replayed.Disposition != supervise.AttemptAlreadyApplied || replayed.Attempt.DispatchSequence != 1 { t.Fatalf("replay = %+v, %v", replayed, err) }
	newer, err := st.DispatchRelaunchAttempt(context.Background(), c.Token, a.ID, "second", first.Attempt.Plan)
	if err != nil || newer.Attempt.DispatchSequence != 2 { t.Fatalf("new dispatch = %+v, %v", newer, err) }
	proof := runtime.FirstDispatchNotSent(first.Attempt.Plan, errors.New("no write began"))
	w, err := st.SettleRelaunchAttempt(context.Background(), c.Token, a.ID, supervise.RefusedRelaunch{Proof: supervise.RelaunchRefusal{NoSend: proof.NoSend, Reason: "no write began"}, At: at(22)})
	if err != nil || w.Disposition != supervise.AttemptSuperseded || w.Attempt.Phase != supervise.RelaunchDispatching { t.Fatalf("late no-send = %+v, %v", w, err) }
}

func TestSettlingARelaunchCommitsItsClaimAndDeliveryOnce(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	c, a := endedRelaunch(t, st)
	before := c.LastRelaunch
	w, err := st.SettleRelaunchAttempt(context.Background(), c.Token, a.ID, supervise.EndedRelaunch{Expected: supervise.RelaunchStandingOf(c), Observation: *a.Evidence, Next: c, Continue: true, At: at(50)})
	if err != nil || w.Disposition != supervise.AttemptAlreadyApplied || !w.Attempt.AppliedAt.Equal(at(21)) { t.Fatalf("repeat end = %+v, %v", w, err) }
	read := onlyClaim(t, reopened(t, st))
	if !read.LastRelaunch.Equal(before) || read.Budgets != c.Budgets { t.Fatalf("repeated settlement changed allowance or budget: %+v", read) }
	pending, err := st.UnresolvedRelaunchAttempts(context.Background(), c.Project)
	if err != nil || len(pending) != 1 || pending[0].Continuation.State != supervise.ContinuationQueued { t.Fatalf("rollback read = %+v, %v", pending, err) }
}

func TestReachContinuationReservationSurvivesLostReplyAndReopen(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	c, a := endedRelaunch(t, st)
	next := c
	next.Generation++
	next.BootTokenHash = supervise.HashBootToken("reserved-try")
	reservation := supervise.ReservedRelaunch{Expected: supervise.RelaunchStandingOf(c), Next: next, Generation: next.Generation, At: at(22)}
	w, err := st.SettleRelaunchAttempt(context.Background(), c.Token, a.ID, reservation)
	if err != nil || !w.Confirmed() { t.Fatalf("reserve = %+v, %v", w, err) }
	st = reopened(t, st)
	w, err = st.SettleRelaunchAttempt(context.Background(), c.Token, a.ID, reservation)
	if err != nil || w.Disposition != supervise.AttemptAlreadyApplied || w.Attempt.Continuation.Generation != next.Generation { t.Fatalf("reservation read-back = %+v, %v", w, err) }
	read := onlyClaim(t, st)
	if read.Generation != next.Generation || string(read.BootTokenHash) != string(next.BootTokenHash) || !read.LastRelaunch.Equal(at(21)) { t.Fatalf("reserved generation not durable: %+v", read) }
	later := read
	later.Generation++
	later.BootTokenHash = supervise.HashBootToken("reserved-later-try")
	w, err = st.SettleRelaunchAttempt(context.Background(), c.Token, a.ID, supervise.ReservedRelaunch{Expected: supervise.RelaunchStandingOf(read), Next: later, Generation: later.Generation, At: at(23)})
	if err != nil || !w.Confirmed() { t.Fatalf("later reservation = %+v, %v", w, err) }
	w, err = st.SettleRelaunchAttempt(context.Background(), c.Token, a.ID, reservation)
	if err != nil || w.Disposition != supervise.AttemptSuperseded || w.Attempt.Continuation.Generation != later.Generation { t.Fatalf("old reservation = %+v, %v", w, err) }
	later.ContinuedFence = &supervise.ContinuedFence{AttemptID: a.ID, ReservationGeneration: later.Generation, SuccessorGeneration: later.Generation, SuccessorIncarnation: "32000:900002"}
	later.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "32000:900002", Tmux: &runtime.TmuxLocator{Window: "@4", Pane: "%42"}}
	if err := st.PutClaim(context.Background(), later); err != nil { t.Fatal(err) }
	later.State, later.Locator = supervise.StateRetired, nil
	if err := st.PutClaim(context.Background(), later); err != nil { t.Fatalf("already applied fence dropped the event's claim: %v", err) }
	read = onlyClaim(t, reopened(t, st))
	if read.State != supervise.StateRetired || read.RelaunchAttempt.Continuation.State != supervise.ContinuationStarted || !read.LastRelaunch.Equal(at(21)) { t.Fatalf("continued receipt = %+v", read) }
}

func TestACanceledContinuationReleasesTheClaim(t *testing.T) {
	t.Parallel()
	for _, state := range supervise.GoneStates() {
		t.Run(string(state), func(t *testing.T) {
			st := migratedStore(t)
			c, _ := endedRelaunch(t, st)
			c.State = state
			if state == supervise.StateSuspended { c.SuspendedBy = supervise.SuspendedByReleased }
			if err := st.PutClaim(context.Background(), c); err != nil { t.Fatal(err) }
			read := onlyClaim(t, reopened(t, st))
			if read.RelaunchAttempt.Continuation.State != supervise.ContinuationCanceled { t.Fatalf("continuation = %+v", read.RelaunchAttempt) }
			pending, err := st.UnresolvedRelaunchAttempts(context.Background(), c.Project)
			if err != nil || len(pending) != 0 { t.Fatalf("post-halt rollback read = %+v, %v", pending, err) }
			read.State, read.SuspendedBy = supervise.StateLaunching, ""
			read.Generation++
			if err := st.PutClaim(context.Background(), read); err != nil { t.Fatalf("ordinary launch after cancellation: %v", err) }
		})
	}
}
