package store_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func claimObservationInstall(t *testing.T, st *store.Store, claim ordinarygrade.InstallClaim) ordinarygrade.InstallAdmission {
	t.Helper()
	admission, err := st.ClaimOrdinaryGradeInstall(t.Context(), claim)
	if err != nil {
		t.Fatal(err)
	}
	return admission
}

func observationScope(admission ordinarygrade.InstallAdmission) ordinarygrade.ForwardScope {
	install := admission.Install
	return ordinarygrade.ForwardScope{
		AdmissionID: admission.AdmissionID, ExperimentID: install.ExperimentID,
		Repository: install.Repository, RepositoryID: install.RepositoryID, Ref: install.Ref,
		WorkflowID: install.WorkflowID, CallerPath: install.CallerPath, CallerBlob: install.CallerBlob,
		ProtectedWorkflow: admission.ProtectedWorkflow, ProtectedWorkflowRef: admission.ProtectedWorkflowRef,
		WorkflowSHA: install.WorkflowSHA, Cutoff: install.Push.At().Add(time.Minute),
		Boundary: ordinarygrade.ForwardPush{
			ID: strconv.FormatInt(install.Push.EventID, 10), Before: install.Push.Before, After: install.Push.After,
			Type: admission.EventType, At: install.Push.At(),
		},
		BoundaryPosition:        1,
		VerifiedCallerRevisions: map[string]string{install.Push.After: install.CallerBlob},
		GradingImages:           []string{install.GradingImage},
	}
}

func makeObservation(t *testing.T, st *store.Store, admission ordinarygrade.InstallAdmission) store.OrdinaryGradeObservation {
	t.Helper()
	scope := observationScope(admission)
	expires := ordinaryBudgetNow(t, st).Add(time.Minute)
	obs, err := st.CreateScheduledOrdinaryGradeObservation(t.Context(), scope, expires, nil)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Scope.ObservationID == "" || !obs.ExpiresAt.Equal(expires) {
		t.Fatalf("created observation has ID %q and expiry %v, want a generated ID and %v", obs.Scope.ObservationID, obs.ExpiresAt, expires)
	}
	scope.ObservationID = obs.Scope.ObservationID
	if !reflect.DeepEqual(scope, obs.Scope) {
		t.Fatalf("created scope = %+v, want %+v", obs.Scope, scope)
	}
	return obs
}

func reserveObservation(t *testing.T, st *store.Store, scope ordinarygrade.ForwardScope) store.OrdinaryGradeObservationReservation {
	t.Helper()
	lease, err := st.ReserveOrdinaryGradeObservation(t.Context(), scope.AdmissionID, scope.ObservationID)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func requireObservationDenied(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ordinarygrade.ErrForwardDenied) {
		t.Fatalf("observation error = %v, want a forward denial", err)
	}
}

func observationSuccessor(t *testing.T, lease store.OrdinaryGradeObservationReservation, target string, answer any) []byte {
	t.Helper()
	f, err := ordinarygrade.NewForward(lease.Scope)
	if err != nil {
		t.Fatal(err)
	}
	permit, err := f.Authorize(lease.Envelope, ordinarygrade.ForwardRequest{
		AdmissionID: lease.Scope.AdmissionID, ObservationID: lease.Scope.ObservationID,
		Method: http.MethodGet, Target: "/repos/" + lease.Scope.Repository + target, StartedAt: lease.Scope.Cutoff,
	})
	if err != nil {
		t.Fatalf("authorize fixture request %q: %v", target, err)
	}
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	next, filtered, err := f.Observe(lease.Envelope, permit, ordinarygrade.ForwardResponse{Status: http.StatusOK, Body: body})
	if err != nil || filtered.Status != http.StatusOK || bytes.Equal(next, lease.Envelope) {
		t.Fatalf("observe fixture request %q: successor bytes %d, status %d, error %v", target, len(next), filtered.Status, err)
	}
	return next
}

func observationActivity(scope ordinarygrade.ForwardScope) (string, []map[string]any) {
	push := scope.Boundary
	return "/activity?ref=" + scope.Ref + "&per_page=100", []map[string]any{{
		"id": push.ID, "ref": scope.Ref, "before": push.Before, "after": push.After,
		"activity_type": push.Type, "timestamp": push.At,
	}}
}

func closeObservationActivity(t *testing.T, st *store.Store, scope ordinarygrade.ForwardScope) []byte {
	t.Helper()
	activityTarget, activity := observationActivity(scope)
	var next []byte
	for _, step := range []struct {
		target string
		answer any
	}{
		{activityTarget, activity},
		{"/git/ref/" + strings.TrimPrefix(scope.Ref, "refs/"), map[string]any{
			"ref": scope.Ref, "object": map[string]any{"type": "commit", "sha": scope.Boundary.After},
		}},
		{activityTarget, activity},
	} {
		lease := reserveObservation(t, st, scope)
		next = observationSuccessor(t, lease, step.target, step.answer)
		if err := st.FinishOrdinaryGradeObservation(t.Context(), lease, next); err != nil {
			t.Fatal(err)
		}
	}
	return next
}

func TestOrdinaryGradeObservationReservesOnceAcrossPools(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := testwait.Context(t)
	peer, err := store.Open(ctx, st.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peer.Close)
	claim := ordinaryInstallClaim()
	claim.InstallationID = ordinaryBudgetInstallation
	admission := claimObservationInstall(t, st, claim)
	first, second := makeObservation(t, st, admission), makeObservation(t, st, admission)
	if first.Scope.ObservationID == second.Scope.ObservationID {
		t.Fatal("two observations share an ID")
	}
	holder, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table ordinary_grade_observations in share mode`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		lease store.OrdinaryGradeObservationReservation
		err   error
	}
	results := make(chan result, 2)
	for _, client := range []*store.Store{st, peer} {
		go func() {
			lease, err := client.ReserveOrdinaryGradeObservation(ctx, admission.AdmissionID, first.Scope.ObservationID)
			results <- result{lease, err}
		}()
	}
	storetest.AwaitLockWaiters(t, peer.Pool, holder, 2)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var winner store.OrdinaryGradeObservationReservation
	var successes int
	for range 2 {
		select {
		case r := <-results:
			if r.err != nil {
				requireObservationDenied(t, r.err)
				continue
			}
			successes++
			winner = r.lease
		case <-ctx.Done():
			t.Fatalf("wait for concurrent reservations: %v", ctx.Err())
		}
	}
	if successes != 1 || !bytes.Equal(winner.Envelope, first.Envelope) || !reflect.DeepEqual(winner.Scope, first.Scope) {
		t.Fatalf("reservations succeeded %d times with observation ID %q, want one winner with its original state", successes, winner.Scope.ObservationID)
	}

	other := reserveObservation(t, peer, second.Scope)
	seedOrdinaryBudget(t, st, ordinaryBudgetReading(t, st, 5001))
	budget := reserveOrdinaryBudget(t, st)
	refuseOrdinaryBudget(t, peer, "reserve_floor")
	finishOrdinaryBudget(t, st, budget, nil)
	if err := peer.AbortOrdinaryGradeObservation(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.ReserveOrdinaryGradeObservation(ctx, admission.AdmissionID, first.Scope.ObservationID); !errors.Is(err, ordinarygrade.ErrForwardDenied) {
		t.Fatalf("unsettled observation reserve = %v, want denial", err)
	}
}

func TestOrdinaryGradeObservationFinishesOnlyHeldRevision(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	admission := claimObservationInstall(t, st, ordinaryInstallClaim())
	obs := makeObservation(t, st, admission)
	other := makeObservation(t, st, admission)
	reserveObservation(t, st, other.Scope)
	old := reserveObservation(t, st, obs.Scope)
	if err := st.AbortOrdinaryGradeObservation(ctx, old); err != nil {
		t.Fatal(err)
	}
	held := reserveObservation(t, st, obs.Scope)
	if !bytes.Equal(held.Envelope, old.Envelope) {
		t.Fatal("aborting without evidence changed the envelope")
	}
	target, answer := observationActivity(held.Scope)
	successor := observationSuccessor(t, held, target, answer)
	requireObservationDenied(t, st.FinishOrdinaryGradeObservation(ctx, old, successor))
	requireObservationDenied(t, st.AbortOrdinaryGradeObservation(ctx, old))
	crossed := held
	crossed.Scope.ObservationID = other.Scope.ObservationID
	requireObservationDenied(t, st.FinishOrdinaryGradeObservation(ctx, crossed, successor))
	crossed = held
	crossed.Envelope = append(bytes.Clone(held.Envelope), ' ')
	requireObservationDenied(t, st.FinishOrdinaryGradeObservation(ctx, crossed, successor))
	if err := st.FinishOrdinaryGradeObservation(ctx, held, successor); err != nil {
		t.Fatal(err)
	}
	requireObservationDenied(t, st.FinishOrdinaryGradeObservation(ctx, held, successor))
	next := reserveObservation(t, st, obs.Scope)
	if !bytes.Equal(next.Envelope, successor) {
		t.Fatal("the next reservation did not receive the exact committed successor")
	}
}

func TestOrdinaryGradeObservationBindsSuccessorToHeldPredecessor(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	admission := claimObservationInstall(t, st, ordinaryInstallClaim())
	obs := makeObservation(t, st, admission)
	other := makeObservation(t, st, admission)
	held := reserveObservation(t, st, obs.Scope)
	foreign := reserveObservation(t, st, other.Scope)
	target, answer := observationActivity(held.Scope)
	requireObservationDenied(t, st.FinishOrdinaryGradeObservation(ctx, held, observationSuccessor(t, foreign, target, answer)))
	requireObservationDenied(t, st.FinishOrdinaryGradeObservation(ctx, held, []byte(`{}`)))
	otherPredecessor := held
	otherPredecessor.Envelope = append(bytes.Clone(held.Envelope), ' ')
	requireObservationDenied(t, st.FinishOrdinaryGradeObservation(ctx, held, observationSuccessor(t, otherPredecessor, target, answer)))

	f, err := ordinarygrade.NewForward(held.Scope)
	if err != nil {
		t.Fatal(err)
	}
	request := ordinarygrade.ForwardRequest{
		AdmissionID: held.Scope.AdmissionID, ObservationID: held.Scope.ObservationID,
		Method: http.MethodGet, Target: "/repos/" + held.Scope.Repository + target, StartedAt: held.Scope.Cutoff,
	}
	permit, err := f.Authorize(held.Envelope, request)
	if err != nil {
		t.Fatal(err)
	}
	unknown, _, err := f.Observe(held.Envelope, permit, ordinarygrade.ForwardResponse{Status: http.StatusBadGateway})
	if len(unknown) == 0 || !errors.Is(err, ordinarygrade.ErrForwardUnknown) {
		t.Fatalf("failed upstream read = %d bytes, %v", len(unknown), err)
	}
	if err := st.FinishOrdinaryGradeObservation(ctx, held, unknown); err != nil {
		t.Fatal(err)
	}
	current := reserveObservation(t, st, obs.Scope)
	if !bytes.Equal(current.Envelope, unknown) {
		t.Fatal("genuine error successor was not persisted")
	}
	_, err = f.Authorize(current.Envelope, request)
	requireObservationDenied(t, err)
}

// A superseded or retired admission authorizes no reservation, settlement, resume or new ticket.
// A newer admission of the same run gets new tickets, and neither reserves nor resumes from the
// older admission's observations.
func TestOrdinaryGradeObservationRequiresCurrentAdmission(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"superseded", "retired"} {
		t.Run(name, func(t *testing.T) {
			st := storetest.Open(t)
			ctx := t.Context()
			claim := ordinaryInstallClaim()
			first := claimObservationInstall(t, st, claim)
			obs := makeObservation(t, st, first)
			queued := makeObservation(t, st, first)
			active := makeObservation(t, st, first)
			closeObservationActivity(t, st, obs.Scope)
			held := reserveObservation(t, st, active.Scope)
			target, answer := observationActivity(held.Scope)
			next := observationSuccessor(t, held, target, answer)
			var second ordinarygrade.InstallAdmission
			if name == "superseded" {
				claim.Install.OperationID = "example-next-operation"
				claim.Install.Push.EventID++
				claim.Install.Push.After = strings.Repeat("9", 40)
				claim.Install.Push.Timestamp = "2025-01-16T03:00:00Z"
				second = claimObservationInstall(t, st, claim)
			} else if err := st.RetireOrdinaryGradeInstall(ctx, first.AdmissionID); err != nil {
				t.Fatal(err)
			}
			_, err := st.ReserveOrdinaryGradeObservation(ctx, first.AdmissionID, queued.Scope.ObservationID)
			requireObservationDenied(t, err)
			requireObservationDenied(t, st.FinishOrdinaryGradeObservation(ctx, held, next))
			requireObservationDenied(t, st.AbortOrdinaryGradeObservation(ctx, held))
			_, err = st.ResumeOrdinaryGradeObservation(ctx, first.AdmissionID, queued.Scope.ObservationID, obs.Scope.ObservationID)
			requireObservationDenied(t, err)
			_, err = st.CreateScheduledOrdinaryGradeObservation(ctx, observationScope(first), ordinaryBudgetNow(t, st).Add(time.Minute), nil)
			requireObservationDenied(t, err)
			if second.AdmissionID == "" {
				return
			}
			_, err = st.ReserveOrdinaryGradeObservation(ctx, second.AdmissionID, queued.Scope.ObservationID)
			requireObservationDenied(t, err)
			fresh := makeObservation(t, st, second)
			_, err = st.ResumeOrdinaryGradeObservation(ctx, second.AdmissionID, fresh.Scope.ObservationID, obs.Scope.ObservationID)
			requireObservationDenied(t, err)
		})
	}
}

func TestOrdinaryGradeObservationExpiryAndClosedEvidence(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	admission := claimObservationInstall(t, st, ordinaryInstallClaim())
	scope := observationScope(admission)
	_, err := st.CreateScheduledOrdinaryGradeObservation(ctx, scope, ordinaryBudgetNow(t, st).Add(-time.Second), nil)
	requireObservationDenied(t, err)
	wrongScope := scope
	wrongScope.WorkflowID++
	_, err = st.CreateScheduledOrdinaryGradeObservation(ctx, wrongScope, ordinaryBudgetNow(t, st).Add(time.Minute), nil)
	requireObservationDenied(t, err)
	crossedImage := scope
	crossedImage.GradingImages = []string{"registry.example/other@sha256:" + strings.Repeat("1", 64)}
	_, err = st.CreateScheduledOrdinaryGradeObservation(ctx, crossedImage, ordinaryBudgetNow(t, st).Add(time.Minute), nil)
	requireObservationDenied(t, err)
	oversized := scope
	oversized.GradingImages = []string{"registry.example/" + strings.Repeat("x", 128<<10) + "@sha256:" + strings.Repeat("1", 64)}
	_, err = st.CreateScheduledOrdinaryGradeObservation(ctx, oversized, ordinaryBudgetNow(t, st).Add(time.Minute), nil)
	requireObservationDenied(t, err)
	before := ordinaryBudgetNow(t, st)
	capped, err := st.CreateScheduledOrdinaryGradeObservation(ctx, scope, before.Add(time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}
	after := ordinaryBudgetNow(t, st)
	if capped.ExpiresAt.Before(before.Add(15*time.Minute)) || capped.ExpiresAt.After(after.Add(15*time.Minute)) {
		t.Fatalf("long ticket expires at %v, want 15 minutes after database creation", capped.ExpiresAt)
	}
	obs := makeObservation(t, st, admission)
	resumed := makeObservation(t, st, admission)
	_, err = st.ResumeOrdinaryGradeObservation(ctx, scope.AdmissionID, resumed.Scope.ObservationID, obs.Scope.ObservationID)
	requireObservationDenied(t, err)
	closed := closeObservationActivity(t, st, obs.Scope)
	closureLease := reserveObservation(t, st, obs.Scope)
	f, err := ordinarygrade.NewForward(closureLease.Scope)
	if err != nil {
		t.Fatal(err)
	}
	later, err := f.RecordMissingRun(closureLease.Envelope, scope.Boundary.ID)
	if err != nil || bytes.Equal(later, closed) {
		t.Fatalf("advance after closure: successor bytes %d, error %v", len(later), err)
	}
	if err := st.FinishOrdinaryGradeObservation(ctx, closureLease, later); err != nil {
		t.Fatal(err)
	}
	other := makeObservation(t, st, admission)
	held := reserveObservation(t, st, other.Scope)
	target, answer := observationActivity(held.Scope)
	next := observationSuccessor(t, held, target, answer)
	tooLarge := append(bytes.Clone(next), bytes.Repeat([]byte{' '}, 4<<20)...)
	requireObservationDenied(t, st.FinishOrdinaryGradeObservation(ctx, held, tooLarge))
	if _, err := st.Pool.Exec(ctx, `update ordinary_grade_observations set expires_at = clock_timestamp() - interval '1 second'
		where observation_id in ($1, $2)`, obs.Scope.ObservationID, other.Scope.ObservationID); err != nil {
		t.Fatal(err)
	}
	_, err = st.ReserveOrdinaryGradeObservation(ctx, scope.AdmissionID, obs.Scope.ObservationID)
	requireObservationDenied(t, err)
	requireObservationDenied(t, st.FinishOrdinaryGradeObservation(ctx, held, next))
	requireObservationDenied(t, st.AbortOrdinaryGradeObservation(ctx, held))
	_, err = st.ResumeOrdinaryGradeObservation(ctx, scope.AdmissionID, resumed.Scope.ObservationID, other.Scope.ObservationID)
	requireObservationDenied(t, err)
	var frozen []byte
	if err := st.Pool.QueryRow(ctx, `select continuation_envelope from ordinary_grade_observations where observation_id = $1`,
		obs.Scope.ObservationID).Scan(&frozen); err != nil || !bytes.Equal(frozen, closed) {
		t.Fatalf("closed evidence after forwarding expiry: bytes %d, error %v; want the first closing successor", len(frozen), err)
	}
	prior, err := st.ResumeOrdinaryGradeObservation(ctx, scope.AdmissionID, resumed.Scope.ObservationID, obs.Scope.ObservationID)
	if err != nil || prior.Push != scope.Boundary || prior.Position != 1 || prior.Tip != scope.Boundary.After {
		t.Fatalf("resume from the closed evidence after forwarding expiry: %+v, %v", prior, err)
	}
}

// The roster orders its tip reads by each admission's newest ticket. One query gives the expiry of
// each listed admission's newest ticket, whatever order the tickets were made in; an admission
// with no ticket and an ID with no admission have no entry.
func TestOrdinaryGradeObservationNewestTicketPerAdmission(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	admit := func(run, ref string, event int64) ordinarygrade.InstallAdmission {
		claim := ordinaryInstallClaim()
		claim.Install.RunUUID, claim.Install.Ref = run, ref
		claim.Install.Push.EventID += event
		return claimObservationInstall(t, st, claim)
	}
	first := admit("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "refs/heads/first", 1)
	second := admit("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "refs/heads/second", 2)
	unticketed := admit("cccccccccccccccccccccccccccccccc", "refs/heads/third", 3)
	now := ordinaryBudgetNow(t, st)
	ticket := func(admission ordinarygrade.InstallAdmission, expires time.Time) time.Time {
		t.Helper()
		obs, err := st.CreateScheduledOrdinaryGradeObservation(ctx, observationScope(admission), expires, nil)
		if err != nil || !obs.ExpiresAt.Equal(expires) {
			t.Fatalf("ticket expiring at %v = %v, %v", expires, obs.ExpiresAt, err)
		}
		return obs.ExpiresAt
	}
	ticket(first, now.Add(time.Minute))
	firstNewest := ticket(first, now.Add(2*time.Minute))
	secondNewest := ticket(second, now.Add(3*time.Minute))
	ticket(second, now.Add(90*time.Second))
	got, err := st.ReadOrdinaryGradeNewestTickets(ctx, []string{first.AdmissionID, second.AdmissionID, unticketed.AdmissionID, "no-such-admission"})
	if err != nil || len(got) != 2 || !got[first.AdmissionID].Equal(firstNewest) || !got[second.AdmissionID].Equal(secondNewest) {
		t.Fatalf("newest tickets = %v, %v; want %s at %v and %s at %v and no other entry",
			got, err, first.AdmissionID, firstNewest, second.AdmissionID, secondNewest)
	}
	if got, err := st.ReadOrdinaryGradeNewestTickets(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("newest tickets of no admission = %v, %v; want an empty map", got, err)
	}
}

// The sweep deletes, oldest first and at most limit at a time, each expired observation that no
// reader can use. A ticket that has not expired stays. A current admission keeps its newest ticket,
// which orders the roster, a closure that no resume from a later closure has superseded, which a
// resume can still name as its previous observation, and an observation with a pending grade whose
// producer has no import receipt and no later ticket, whose import the writer can still
// acknowledge. Every expired observation of a superseded or retired admission goes, its closures,
// pending grades and newest ticket too: such an admission is never current again, and every reader
// asks for a current one. The kept closure and pending grade still serve their resume and import
// after the sweep.
func TestOrdinaryGradeObservationSweepKeepsWhatAReaderCanUse(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	claimOf := func(run, ref string, event int64) ordinarygrade.InstallClaim {
		claim := ordinaryInstallClaim()
		claim.Install.RunUUID, claim.Install.Ref = strings.Repeat(run, 32), ref
		claim.Install.Push.EventID += event
		return claim
	}
	current := claimObservationInstall(t, st, claimOf("a", "refs/heads/current", 1))
	newestOnly := claimObservationInstall(t, st, claimOf("b", "refs/heads/newest", 2))
	supersededClaim := claimOf("c", "refs/heads/superseded", 3)
	superseded := claimObservationInstall(t, st, supersededClaim)
	retired := claimObservationInstall(t, st, claimOf("d", "refs/heads/retired", 4))
	names := map[string]string{}
	ticket := func(name string, admission ordinarygrade.InstallAdmission, pending *ordinarygrade.PendingGrade) ordinarygrade.ForwardScope {
		t.Helper()
		obs, err := st.CreateScheduledOrdinaryGradeObservation(ctx, observationScope(admission), ordinaryBudgetNow(t, st).Add(10*time.Minute), pending)
		if err != nil {
			t.Fatalf("ticket %s: %v", name, err)
		}
		names[obs.Scope.ObservationID] = name
		return obs.Scope
	}
	pendingOf := func(admission ordinarygrade.InstallAdmission) *ordinarygrade.PendingGrade {
		return &ordinarygrade.PendingGrade{RunID: 701, JobID: 702, ProducerAttempt: 1, Push: admission.Install.Push.After,
			CompletedAt: admission.Install.Push.At().Add(30 * time.Second).UTC()}
	}
	closed := func(name string, admission ordinarygrade.InstallAdmission) ordinarygrade.ForwardScope {
		t.Helper()
		scope := ticket(name, admission, nil)
		closeObservationActivity(t, st, scope)
		return scope
	}
	expire := func(scope ordinarygrade.ForwardScope, secondsAgo int) {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, `update ordinary_grade_observations
			set expires_at = clock_timestamp() - $2::int * interval '1 second' where observation_id = $1`,
			scope.ObservationID, secondsAgo); err != nil {
			t.Fatal(err)
		}
	}

	expire(ticket("current: expired, open, older", current, nil), 300)
	resumable := closed("current: expired closure", current)
	expire(resumable, 240)
	acknowledgeable := ticket("current: expired pending grade", current, pendingOf(current))
	expire(acknowledgeable, 180)
	live := ticket("current: live ticket", current, nil)
	expire(ticket("newest only: expired, older", newestOnly, nil), 300)
	expire(ticket("newest only: expired newest", newestOnly, nil), 60)
	expire(closed("superseded: expired closure", superseded), 300)
	expire(ticket("superseded: expired pending grade", superseded, pendingOf(superseded)), 240)
	ticket("superseded: live ticket", superseded, nil)
	expire(closed("retired: expired closure", retired), 300)
	expire(ticket("retired: expired newest", retired, nil), 60)
	supersededClaim.Install.OperationID = "example-next-operation"
	supersededClaim.Install.Push.EventID += 10
	supersededClaim.Install.Push.After = strings.Repeat("9", 40)
	supersededClaim.Install.Push.Timestamp = "2025-01-16T03:00:00Z"
	claimObservationInstall(t, st, supersededClaim)
	if err := st.RetireOrdinaryGradeInstall(ctx, retired.AdmissionID); err != nil {
		t.Fatal(err)
	}

	var batches []int64
	for len(batches) < 5 {
		deleted, err := st.SweepOrdinaryGradeObservations(ctx, 4)
		if err != nil {
			t.Fatal(err)
		}
		batches = append(batches, deleted)
		if deleted == 0 {
			break
		}
	}
	rows, err := st.Pool.Query(ctx, `select observation_id from ordinary_grade_observations`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, id := range ids {
		left = append(left, names[id])
	}
	slices.Sort(left)
	want := []string{"current: expired closure", "current: expired pending grade", "current: live ticket",
		"newest only: expired newest", "superseded: live ticket"}
	if !slices.Equal(left, want) {
		t.Fatalf("observations left after the sweep = %q, want %q", left, want)
	}
	if !slices.Equal(batches, []int64{4, 2, 0}) {
		t.Fatalf("sweeps of at most 4 deleted %v, want [4 2 0]", batches)
	}
	if _, err := st.ResumeOrdinaryGradeObservation(ctx, current.AdmissionID, live.ObservationID, resumable.ObservationID); err != nil {
		t.Fatalf("resume from the kept closure after the sweep: %v", err)
	}
	if err := st.AcknowledgeOrdinaryGradeImport(ctx, current.AdmissionID, acknowledgeable.ObservationID, ordinarygrade.GradeImportReceipt{
		PendingGrade: *pendingOf(current), JournalSequence: 1, JournalGeneration: 1, JournalDigest: strings.Repeat("a", 64)}); err != nil {
		t.Fatalf("acknowledge the kept pending grade after the sweep: %v", err)
	}
}

// The sweep bounds what a current admission keeps. An expired closure goes once an observation of
// the admission resumed from a closure that expires later, since the writer resumes only from its
// journal's newest closure; the newest closure that a resume names stays. An expired pending grade
// goes once its producer has an import receipt, or once a later ticket holds the same producer,
// since the writer acknowledges only through the current roster's ticket; the last ticket of a
// producer with no receipt stays. After the sweep, the kept pending grade is still acknowledged
// and the resume from the kept closure still replays.
func TestOrdinaryGradeObservationSweepDropsSupersededClosuresAndSettledPendingGrades(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	admission := claimObservationInstall(t, st, ordinaryInstallClaim())
	names := map[string]string{}
	ticket := func(name string, pending *ordinarygrade.PendingGrade) ordinarygrade.ForwardScope {
		t.Helper()
		obs, err := st.CreateScheduledOrdinaryGradeObservation(ctx, observationScope(admission), ordinaryBudgetNow(t, st).Add(10*time.Minute), pending)
		if err != nil {
			t.Fatalf("ticket %s: %v", name, err)
		}
		names[obs.Scope.ObservationID] = name
		return obs.Scope
	}
	closed := func(name string) ordinarygrade.ForwardScope {
		t.Helper()
		scope := ticket(name, nil)
		closeObservationActivity(t, st, scope)
		return scope
	}
	expire := func(scope ordinarygrade.ForwardScope, secondsAgo int) {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, `update ordinary_grade_observations
			set expires_at = clock_timestamp() - $2::int * interval '1 second' where observation_id = $1`,
			scope.ObservationID, secondsAgo); err != nil {
			t.Fatal(err)
		}
	}
	acknowledge := func(scope ordinarygrade.ForwardScope, grade ordinarygrade.PendingGrade) error {
		return st.AcknowledgeOrdinaryGradeImport(ctx, admission.AdmissionID, scope.ObservationID, ordinarygrade.GradeImportReceipt{
			PendingGrade: grade, JournalSequence: 1, JournalGeneration: 1, JournalDigest: strings.Repeat("a", 64)})
	}
	p1 := ordinarygrade.PendingGrade{RunID: 801, JobID: 802, ProducerAttempt: 1, Push: strings.Repeat("8", 40),
		CompletedAt: time.Date(2025, 1, 15, 2, 0, 20, 0, time.UTC)}
	p2 := ordinarygrade.PendingGrade{RunID: 901, JobID: 902, ProducerAttempt: 1, Push: strings.Repeat("8", 40),
		CompletedAt: time.Date(2025, 1, 15, 2, 0, 40, 0, time.UTC)}

	c1 := closed("C1")
	c2 := closed("C2")
	r1 := closed("R1")
	if _, err := st.Pool.Exec(ctx, `update ordinary_grade_observations set resumed_from = $2 where observation_id = $1`,
		r1.ObservationID, c2.ObservationID); err != nil {
		t.Fatal(err)
	}
	r2 := ticket("R2", nil)
	if _, err := st.ResumeOrdinaryGradeObservation(ctx, admission.AdmissionID, r2.ObservationID, r1.ObservationID); err != nil {
		t.Fatalf("resume R2 from R1: %v", err)
	}
	acknowledged := ticket("P1 acknowledged", &p1)
	if err := acknowledge(acknowledged, p1); err != nil {
		t.Fatalf("acknowledge P1: %v", err)
	}
	older := ticket("P2 older", &p2)
	newer := ticket("P2 newer", &p2)
	expire(c1, 600)
	expire(c2, 500)
	expire(r1, 400)
	expire(acknowledged, 300)
	expire(older, 250)
	expire(newer, 200)

	deleted, err := st.SweepOrdinaryGradeObservations(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.Pool.Query(ctx, `select observation_id from ordinary_grade_observations`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, id := range ids {
		left = append(left, names[id])
	}
	slices.Sort(left)
	if want := []string{"P2 newer", "R1", "R2"}; !slices.Equal(left, want) {
		t.Fatalf("observations left after the sweep = %q, want %q", left, want)
	}
	if deleted != 4 {
		t.Fatalf("the sweep deleted %d observations, want 4", deleted)
	}
	if err := acknowledge(newer, p2); err != nil {
		t.Fatalf("acknowledge P2 through the kept ticket after the sweep: %v", err)
	}
	if _, err := st.ResumeOrdinaryGradeObservation(ctx, admission.AdmissionID, r2.ObservationID, r1.ObservationID); err != nil {
		t.Fatalf("replay the resume of R2 from the kept closure R1 after the sweep: %v", err)
	}
}
