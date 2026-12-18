package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A role's open resume is the resume of the claim its wake brought back (pod_resumes.claim), so
// a read of the resume for another claim of the same role finds none, and a close for that other
// claim leaves it open. Two claims can hold one role: the agent of key a, `…-implementer`, works
// the tester's step, beside the tester's own claim of an earlier version of the plan. A paused
// cancel of a release reads each released claim's resume (stopReleasedForPause), and a read by
// role alone would mark the tester's own claim owed the launch the wake took for key a's agent.
func TestAnOpenResumeIsTheClaimItsWakeBroughtBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	keyed, err := claim.NewToken("legion", rootIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	own, err := claim.NewToken("legion", rootIssue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	if taken, err := st.TakePodWake(ctx, "legion", rootIssue, keyed, claim.RoleTester, pods.WakeDelivery, at, 0); err != nil || !taken {
		t.Fatalf("take key a's wake on the tester's step = %t, %v; want it taken", taken, err)
	}
	if _, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, keyed); err != nil || !found {
		t.Fatalf("key a's open resume = %t, %v; want the one its wake took", found, err)
	}
	if _, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, own); err != nil || found {
		t.Fatalf("the tester's own claim's open resume = %t, %v; want none: the wake brought key a's agent back", found, err)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		closed, err := CloseRoleOpenResumeTx(ctx, tx, "legion", rootIssue, own, at)
		if err == nil && closed {
			t.Errorf("a close for the tester's own claim closed key a's resume")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, keyed); err != nil || !found {
		t.Fatalf("key a's open resume after the other claim's close = %t, %v; want it still open", found, err)
	}
}

// The wake pacing's let-out of a launch moves the stuck clock of that claim's own resume and of no
// other claim's, so another claim of the same role is not hidden from the stuck rule by a launch
// that is not its own. The agent of key a, `…-implementer`, works the tester's step beside the
// tester's own claim; key a's wake took the tester's open resume. A let-out of the tester's own
// claim finds no resume of its own and moves nothing; key a's let-out moves its clock.
func TestALetOutMovesTheStuckClockOfItsOwnClaimsResumeAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	keyed, err := claim.NewToken("legion", rootIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	own, err := claim.NewToken("legion", rootIssue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	if taken, err := st.TakePodWake(ctx, "legion", rootIssue, keyed, claim.RoleTester, pods.WakeDelivery, at, 0); err != nil || !taken {
		t.Fatalf("take key a's wake on the tester's step = %t, %v; want it taken", taken, err)
	}
	clock := func() time.Time {
		t.Helper()
		var clockAt time.Time
		if err := st.Pool().QueryRow(ctx, `select clock_at from pod_resumes where issue = $1 and role = 'tester'
			and first_turn_at is null and closed_at is null`, rootIssue).Scan(&clockAt); err != nil {
			t.Fatalf("read the tester's open resume: %v", err)
		}
		return clockAt.UTC()
	}

	if set, err := st.SetResumeClock(ctx, "legion", rootIssue, own, at.Add(5*time.Minute)); err != nil || set {
		t.Errorf("the tester's own claim's let-out = %t, %v; want no resume of its own found", set, err)
	}
	if got := clock(); !got.Equal(at) {
		t.Errorf("key a's clock after the tester's own claim's let-out = %s, want %s: that launch is not key a's", got, at)
	}
	if set, err := st.SetResumeClock(ctx, "legion", rootIssue, keyed, at.Add(5*time.Minute)); err != nil || !set {
		t.Errorf("key a's let-out = %t, %v; want its resume found", set, err)
	}
	if got := clock(); !got.Equal(at.Add(5 * time.Minute)) {
		t.Errorf("key a's clock after its own let-out = %s, want %s", got, at.Add(5*time.Minute))
	}
}

// A claim has one open resume, its own, so two claims of one role each take a wake: the agent of
// key a, `…-implementer`, on the tester's step, and the tester's own claim of an earlier version
// of the plan, both released. While key a's resume is open, a wake of the tester's own claim — a
// message to its session, a pause's owed launch of it — still takes a resume of its own; a second
// wake of key a's agent takes none.
func TestTwoClaimsOfOneRoleEachTakeAWakeOfTheirOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	keyed, err := claim.NewToken("legion", rootIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	own, err := claim.NewToken("legion", rootIssue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	take := func(token claim.Token) bool {
		t.Helper()
		taken, err := st.TakePodWake(ctx, "legion", rootIssue, token, claim.RoleTester, pods.WakeAgentMessage, at, 0)
		if err != nil {
			t.Fatalf("take the wake of %s: %v", token, err)
		}
		return taken
	}
	if !take(keyed) {
		t.Fatalf("the wake of key a's agent on the tester's step was refused, want it taken")
	}
	if !take(own) {
		t.Fatalf("the wake of the tester's own claim was refused while key a's resume is open, want a resume of its own")
	}
	if take(keyed) {
		t.Fatalf("a second wake of key a's agent was taken, want it refused: its own resume is open")
	}
	if _, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, own); err != nil || !found {
		t.Fatalf("the tester's own claim's open resume = %t, %v; want the one its wake took", found, err)
	}
}

// A stored claim can change role without changing its token. A wake taken while the claim is the
// implementer still belongs to that claim after PutClaim re-roles it to tester: the resume keeps
// the role recorded at its wake, and token-based reads, clock updates and close find that same
// resume. This exercises a stored role transition, not a plan with a forbidden cross-role key.
func TestAReRoledClaimStillReachesTheResumeItsWakeTook(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedReleasedPod(t, st, "session-reroled")
	keyed := releasedToken
	held, found, err := st.ReadClaim(ctx, keyed)
	if err != nil || !found || held.Token != keyed || held.Role != claim.RoleImplementer {
		t.Fatalf("the seeded claim = %+v, found %t, %v; want the released implementer %s", held, found, err, keyed)
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	if taken, err := st.TakePodWake(ctx, "legion", rootIssue, keyed, claim.RoleImplementer, pods.WakeAgentMessage, at, 0); err != nil || !taken {
		t.Fatalf("take the implementer's wake = %t, %v; want it taken", taken, err)
	}
	id, pause, found, err := st.OpenPodResume(ctx, "legion", rootIssue, keyed)
	if err != nil || !found || id == 0 || pause != 0 {
		t.Fatalf("the implementer's open resume = %d, pause %d, %t, %v; want its wake's resume with no pause", id, pause, found, err)
	}
	held.Role = claim.RoleTester
	if err := st.PutClaim(ctx, held); err != nil {
		t.Fatalf("re-role the stored claim as tester: %v", err)
	}
	if got, err := st.ClaimRole(ctx, keyed); err != nil || got != claim.RoleTester {
		t.Fatalf("the stored role of %s = %q, %v; want tester", keyed, got, err)
	}
	if got, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, keyed); err != nil || !found || got != id {
		t.Fatalf("the re-roled claim's open resume = %d, %t, %v; want the same resume %d", got, found, err, id)
	}
	if set, err := st.SetResumeClock(ctx, "legion", rootIssue, keyed, at.Add(time.Minute)); err != nil || !set {
		t.Fatalf("the re-roled claim's let-out = %t, %v; want its resume found", set, err)
	}
	var role string
	var token claim.Token
	var clock time.Time
	if err := st.Pool().QueryRow(ctx, `select role, claim, clock_at from pod_resumes where id = $1`, id).Scan(&role, &token, &clock); err != nil {
		t.Fatalf("read resume %d after the re-role and let-out: %v", id, err)
	}
	if role != string(claim.RoleImplementer) || token != keyed || !clock.Equal(at.Add(time.Minute)) {
		t.Fatalf("resume %d = role %s, claim %s, clock %s; want implementer, %s, %s", id, role, token, clock, keyed, at.Add(time.Minute))
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		closed, err := CloseRoleOpenResumeTx(ctx, tx, "legion", rootIssue, keyed, at.Add(2*time.Minute))
		if err == nil && !closed {
			t.Errorf("the re-roled claim's close closed nothing, want resume %d", id)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, keyed); err != nil || found {
		t.Fatalf("the re-roled claim's open resume after close = %t, %v; want none", found, err)
	}
}

// A rejected checker wake leaves each newer start's own resume open: an explicitly named wake
// of a re-roled claim, and a cancelled-release resume with no wake kind or named claim. Once the
// named wake finishes, rejecting the older row closes only its claim's resume, not the own
// claim's; the remaining no-claim release resume belongs to that own claim alone.
func TestARejectedWakeKeepsTheResumeOfANewerWakeOrReleaseResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	keyed, own := rootToken(claim.RoleImplementer), rootToken(claim.RoleTester)
	at := time.Now().UTC().Truncate(time.Millisecond)
	take := func(token claim.Token) int64 {
		t.Helper()
		if taken, err := st.TakePodWake(ctx, "legion", rootIssue, token, claim.RoleTester, pods.WakeAgentMessage, at, 0); err != nil || !taken {
			t.Fatalf("take the wake of %s on the tester's step = %t, %v; want it taken", token, taken, err)
		}
		id, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, token)
		if err != nil || !found {
			t.Fatalf("the wake of %s left resume %d, open=%t, %v; want its own open resume", token, id, found, err)
		}
		return id
	}
	keyedResume, ownResume := take(keyed), take(own)
	obsolete := record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: claim.RoleTester, Claim: keyed,
		Generation: 1, CheckOpenedAt: at, WakeKind: pods.WakeAgentMessage}
	rejected := queueSupervise(t, st, obsolete)
	newer := obsolete
	newer.Generation = 2
	newerWake := queueSupervise(t, st, newer)
	newer.Claim, newer.WakeKind, newer.ReleaseResume = "", "", true
	releaseResume := queueSupervise(t, st, newer)

	finish := func(token claim.Token, wantKept bool) {
		t.Helper()
		kept, err := FinishRejectedWakeResume(ctx, st.Pool(), "legion", rootIssue, token, rejected, at.Add(time.Minute))
		if err != nil || kept != wantKept {
			t.Fatalf("finish the rejected wake of %s: kept=%t, %v; want kept=%t", token, kept, err, wantKept)
		}
	}
	requireResume := func(token claim.Token, id int64, wantOpen bool) {
		t.Helper()
		var stored claim.Token
		var open, turned bool
		if err := st.Pool().QueryRow(ctx, `select claim, closed_at is null, first_turn_at is not null
			from pod_resumes where id = $1`, id).Scan(&stored, &open, &turned); err != nil {
			t.Fatalf("read resume %d of %s: %v", id, token, err)
		}
		if stored != token || open != wantOpen || turned {
			t.Fatalf("resume %d: claim=%s, open=%t, first turn=%t; want claim=%s, open=%t without a first turn",
				id, stored, open, turned, token, wantOpen)
		}
	}

	finish(keyed, true)
	finish(own, true)
	requireResume(keyed, keyedResume, true)
	requireResume(own, ownResume, true)

	if _, err := st.Pool().Exec(ctx, `delete from outbox where id = $1`, newerWake); err != nil {
		t.Fatalf("finish the newer named wake: %v", err)
	}
	finish(keyed, false)
	requireResume(keyed, keyedResume, false)
	requireResume(own, ownResume, true)

	if _, err := st.Pool().Exec(ctx, `delete from outbox where id = $1`, releaseResume); err != nil {
		t.Fatalf("finish the cancelled release's resume: %v", err)
	}
	finish(own, false)
	requireResume(keyed, keyedResume, false)
	requireResume(own, ownResume, false)
}
