package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const releasedToken = claim.Token("legion-legion-legion-208-implementer")

func rootToken(role claim.Role) claim.Token {
	return claim.Token("legion-legion-legion-208-" + string(role))
}

func seedReleasedPod(t *testing.T, store *Store, session string) {
	t.Helper()
	openRunningTree(t, store)
	c := supervise.Claim{Token: releasedToken, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, Session: session,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased, PluginContract: 47}
	if err := store.PutClaim(context.Background(), c); err != nil {
		t.Fatalf("seed the released claim: %v", err)
	}
}

func inTx(t *testing.T, store *Store, read func(pgx.Tx) error) {
	t.Helper()
	if err := Transact(context.Background(), store.pool, func(ctx context.Context, tx pgx.Tx) error {
		return read(tx)
	}); err != nil {
		t.Fatalf("transaction: %v", err)
	}
}

func TestWokenClaimIsAResumeNoCloseEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	resume := func(claim claim.Token, firstTurn, closed *time.Time) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, first_turn_at, closed_at)
			values (0, 'legion', 'LEGION-208', 'implementer', $1, 'checks', $2, $3, $4)`, string(claim), at, firstTurn, closed); err != nil {
			t.Fatalf("record a resume of %s: %v", claim, err)
		}
	}
	turned, ended := at.Add(time.Minute), at.Add(2*time.Minute)
	resume("legion-legion-legion-208-implementer", &turned, nil)
	resume("legion-legion-legion-208-tester", nil, nil)
	resume("legion-legion-legion-208-reviewer", nil, &ended)
	for token, want := range map[claim.Token]bool{
		"legion-legion-legion-208-implementer": true,
		"legion-legion-legion-208-tester":      true,
		"legion-legion-legion-208-reviewer":    false,
		"legion-legion-legion-208-architect":   false,
	} {
		if got, err := store.WokenClaim(ctx, "legion", "LEGION-208", token); err != nil || got != want {
			t.Errorf("WokenClaim(%s) = %t, %v; want %t", token, got, err, want)
		}
	}
}

func TestWokenClaimReadsTheClaimsResumesByItsIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	if _, err := store.Pool().Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, first_turn_at)
		select 0, 'legion', 'LEGION-' || (n % 400), 'implementer', 'legion-legion-legion-' || (n % 400) || '-implementer', 'checks',
			timestamptz '2026-12-01' + n * interval '1 minute', timestamptz '2026-12-01' + n * interval '1 minute' + interval '30 seconds'
		from generate_series(1, 20000) n`); err != nil {
		t.Fatalf("record the project's resumes: %v", err)
	}
	if _, err := store.Pool().Exec(ctx, `analyze pod_resumes`); err != nil {
		t.Fatal(err)
	}
	plan := explainPlan(t, store, wokenClaimQuery, "legion", "LEGION-7", "legion-legion-legion-7-implementer")
	if !strings.Contains(plan, "pod_resumes_woken_claim") {
		t.Fatalf("WokenClaim's plan reads no pod_resumes_woken_claim:\n%s", plan)
	}
}

func podRecords(t *testing.T, store *Store) *PodRecords {
	t.Helper()
	records, err := store.PodRecordsOf("legion")
	if err != nil {
		t.Fatalf("read the pod records: %v", err)
	}
	return records
}

func reopenStore(t *testing.T, store *Store) *Store {
	t.Helper()
	reopened, err := Open(context.Background(), store.Pool().Config().ConnString())
	if err != nil {
		t.Fatalf("reopen the store: %v", err)
	}
	t.Cleanup(reopened.Close)
	return reopened
}

func TestAListenersReportReadsItsClaimByTokenAndBySessionInAnyState(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	seedReleasedPod(t, store, "session-1")

	records := podRecords(t, store)
	inTx(t, store, func(tx pgx.Tx) error {
		byToken, found, err := records.ClaimByToken(ctx, tx, string(releasedToken))
		if err != nil || !found || !byToken.Released() {
			t.Fatalf("ClaimByToken = %+v, %t, %v; want the released claim", byToken, found, err)
		}
		if byToken.Issue != rootIssue || byToken.Role != claim.RoleImplementer || byToken.ServingGeneration != 1 {
			t.Fatalf("the claim read by token = %+v, want the implementer of %s at generation 1", byToken, rootIssue)
		}
		bySession, found, err := records.ClaimBySession(ctx, tx, "session-1")
		if err != nil || !found || bySession.Token != releasedToken || !bySession.Released() {
			t.Fatalf("ClaimBySession = %+v, %t, %v; want the same claim", bySession, found, err)
		}
		if _, found, err := records.ClaimBySession(ctx, tx, "another-daemons-session"); err != nil || found {
			t.Fatalf("a session of no claim of this project = %t, %v; want not found", found, err)
		}
		return nil
	})

	for _, source := range []supervise.SuspendSource{supervise.SuspendedByOperator, supervise.SuspendedByDaemon} {
		if _, err := store.Pool().Exec(ctx, `update claims set suspended_by = $2 where token = $1`,
			string(releasedToken), string(source)); err != nil {
			t.Fatalf("take the claim over: %v", err)
		}
		inTx(t, store, func(tx pgx.Tx) error {
			byToken, found, err := records.ClaimByToken(ctx, tx, string(releasedToken))
			if err != nil || !found || byToken.Released() || byToken.SuspendedBy != source {
				t.Fatalf("a claim suspended by %s reads %+v, %t, %v; want it found and not released", source, byToken, found, err)
			}
			bySession, found, err := records.ClaimBySession(ctx, tx, "session-1")
			if err != nil || !found || bySession.Released() {
				t.Fatalf("a claim suspended by %s reads by session %+v, %t, %v; want it found and not released", source, bySession, found, err)
			}
			return nil
		})
	}
}

func TestARoleTakesOneWakeWhileItsPodIsComingBack(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	records := podRecords(t, store)
	at := time.Now().UTC().Truncate(time.Millisecond)
	inTx(t, store, func(tx pgx.Tx) error {
		first, err := records.TakePodWake(ctx, tx, rootIssue, releasedToken, claim.RoleImplementer, pods.WakeChecks, at, 0)
		if err != nil || !first {
			t.Fatalf("the implementer's first wake = %t, %v; want it taken", first, err)
		}
		again, err := records.TakePodWake(ctx, tx, rootIssue, releasedToken, claim.RoleImplementer, pods.WakeRoleMessage, at, 0)
		if err != nil || again {
			t.Fatalf("a second wake of the implementer = %t, %v; want it refused: its pod is coming back", again, err)
		}
		other, err := records.TakePodWake(ctx, tx, rootIssue, "legion-legion-legion-208-architect", claim.RoleArchitect, pods.WakeRoleMessage, at, 0)
		if err != nil || !other {
			t.Fatalf("the architect's wake = %t, %v; want it taken: a wake resumes one claim", other, err)
		}
		return nil
	})
	if _, err := store.Pool().Exec(ctx, `update pod_resumes set first_turn_at = $1 where issue = $2 and role = 'implementer'`,
		at, rootIssue); err != nil {
		t.Fatalf("stamp the implementer's first turn: %v", err)
	}
	inTx(t, store, func(tx pgx.Tx) error {
		next, err := records.TakePodWake(ctx, tx, rootIssue, releasedToken, claim.RoleImplementer, pods.WakeChecks, at, 0)
		if err != nil || !next {
			t.Fatalf("a wake after the first turn = %t, %v; want it taken: that resume is closed", next, err)
		}
		return nil
	})
}

func TestTwoWakesOfOneRoleInSeparateTransactionsTakeOnce(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Millisecond)
	taken := 0
	for _, kind := range []string{pods.WakeChecks, pods.WakeDelivery} {
		got, err := store.TakePodWake(ctx, "legion", rootIssue, releasedToken, claim.RoleImplementer, kind, at, 0)
		if err != nil {
			t.Fatalf("take the %s wake: %v", kind, err)
		}
		if got {
			taken++
		}
	}
	if taken != 1 {
		t.Fatalf("wakes taken = %d, want 1: one open resume per role", taken)
	}
	var resumes int
	if err := store.Pool().QueryRow(ctx, `select count(*) from pod_resumes where issue = $1 and role = 'implementer'`,
		rootIssue).Scan(&resumes); err != nil {
		t.Fatalf("count the resumes: %v", err)
	}
	if resumes != 1 {
		t.Fatalf("resumes recorded = %d, want 1", resumes)
	}
}

func TestABackstopSurvivesTheDaemonAndFiresOnce(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	armed := time.Now().UTC().Truncate(time.Millisecond)
	due := armed.Add(time.Hour)
	if err := store.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue,
		Claim: releasedToken,
		Role:  claim.RoleImplementer, ArmedAt: armed, DueAt: due}); err != nil {
		t.Fatalf("arm the backstop: %v", err)
	}
	if err := store.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue,
		Claim: releasedToken,
		Role:  claim.RoleImplementer, ArmedAt: armed.Add(time.Minute), DueAt: due.Add(time.Minute)}); err != nil {
		t.Fatalf("arm the backstop again: %v", err)
	}
	if open, err := store.DuePodBackstops(ctx, "legion", due.Add(-time.Minute)); err != nil || len(open) != 0 {
		t.Fatalf("backstops due before their time = %+v, %v; want none", open, err)
	}

	restarted := reopenStore(t, store)
	due2, err := restarted.DuePodBackstops(ctx, "legion", due.Add(time.Minute))
	if err != nil {
		t.Fatalf("read the due backstops after the restart: %v", err)
	}
	if len(due2) != 1 || due2[0].Issue != rootIssue || due2[0].Role != claim.RoleImplementer {
		t.Fatalf("due backstops after the restart = %+v, want the one armed before it", due2)
	}
	if !due2[0].DueAt.UTC().Equal(due) {
		t.Fatalf("the backstop is due at %s, want the time the first arming set, %s", due2[0].DueAt.UTC(), due)
	}
	if !due2[0].ArmedAt.UTC().Equal(armed) {
		t.Fatalf("the backstop was armed at %s, want the moment the first arming wrote, %s", due2[0].ArmedAt.UTC(), armed)
	}

	records := podRecords(t, restarted)
	inTx(t, restarted, func(tx pgx.Tx) error {
		fired, err := records.FirePodBackstop(ctx, tx, due2[0].ID)
		if err != nil || !fired {
			t.Fatalf("the first fire = %t, %v; want it fired", fired, err)
		}
		again, err := records.FirePodBackstop(ctx, tx, due2[0].ID)
		if err != nil || again {
			t.Fatalf("the second fire = %t, %v; want it already fired", again, err)
		}
		return nil
	})
	if open, err := restarted.DuePodBackstops(ctx, "legion", due.Add(time.Hour)); err != nil || len(open) != 0 {
		t.Fatalf("backstops due after the fire = %+v, %v; want none", open, err)
	}
}

func TestAnArmedBackstopWithNoArmTimeIsRefused(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	due := time.Now().UTC().Add(-time.Minute)
	if err := store.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue,
		Claim: releasedToken,
		Role:  claim.RoleImplementer, DueAt: due}); err == nil {
		t.Fatalf("arming a backstop with no arm time answered no error, want it refused")
	}
	if open, err := store.DuePodBackstops(ctx, "legion", due.Add(time.Hour)); err != nil || len(open) != 0 {
		t.Fatalf("backstops after the refused arming = %+v, %v; want none", open, err)
	}
}

func TestTakingAReleasedPodOverCancelsItsBackstops(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	at := time.Now().UTC()
	if err := store.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue,
		Claim: releasedToken,
		Role:  claim.RoleImplementer, ArmedAt: at, DueAt: at}); err != nil {
		t.Fatalf("arm the backstop: %v", err)
	}
	if err := store.CancelPodBackstopsOf(ctx, "legion", rootIssue, ""); err != nil {
		t.Fatalf("cancel the pod's backstops: %v", err)
	}
	if open, err := store.DuePodBackstops(ctx, "legion", at.Add(time.Hour)); err != nil || len(open) != 0 {
		t.Fatalf("backstops after the take-over = %+v, %v; want none", open, err)
	}
}

func TestTheListenerIsLiveOnlyWithAReportInsideTheWindow(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	const window = 15 * time.Minute
	records := podRecords(t, store)

	live, _, found, err := store.ListenerLive(ctx, "legion", now, window)
	if err != nil || live || found {
		t.Fatalf("with no report at all: live = %t, found = %t, %v; want neither", live, found, err)
	}
	inTx(t, store, func(tx pgx.Tx) error {
		return records.RecordListenerReady(ctx, tx, now.Add(-16*time.Minute))
	})
	live, at, found, err := store.ListenerLive(ctx, "legion", now, window)
	if err != nil || live || !found {
		t.Fatalf("with a sixteen-minute-old report: live = %t, found = %t, %v; want found but not live", live, found, err)
	}
	if !at.Equal(now.Add(-16 * time.Minute)) {
		t.Fatalf("the report is stamped %s, want %s", at, now.Add(-16*time.Minute))
	}
	inTx(t, store, func(tx pgx.Tx) error {
		return records.RecordListenerReady(ctx, tx, now.Add(-5*time.Minute))
	})
	live, _, _, err = store.ListenerLive(ctx, "legion", now, window)
	if err != nil || !live {
		t.Fatalf("with a five-minute-old report: live = %t, %v; want live", live, err)
	}
	inTx(t, store, func(tx pgx.Tx) error {
		return records.RecordListenerReady(ctx, tx, now.Add(-20*time.Minute))
	})
	live, _, _, err = store.ListenerLive(ctx, "legion", now, window)
	if err != nil || !live {
		t.Fatalf("after an out-of-order older report: live = %t, %v; want it still live", live, err)
	}
}

func TestTakingAWakeRecordsItAgainstTheNewestReleaseOnce(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Millisecond)
	release, _, err := store.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue,
		Generation: 1, Roles: []string{"implementer"}, At: at.Add(-time.Hour)})
	if err != nil {
		t.Fatalf("record the release: %v", err)
	}
	if err := store.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue,
		Claim: releasedToken,
		Role:  claim.RoleImplementer, ArmedAt: at.Add(-time.Hour), DueAt: at}); err != nil {
		t.Fatalf("arm the backstop: %v", err)
	}
	taken, err := store.TakePodWake(ctx, "legion", rootIssue, releasedToken, claim.RoleImplementer, pods.WakeDelivery, at, 0)
	if err != nil || !taken {
		t.Fatalf("TakePodWake = %t, %v; want the wake taken", taken, err)
	}
	again, err := store.TakePodWake(ctx, "legion", rootIssue, releasedToken, claim.RoleImplementer, pods.WakeDelivery, at, 0)
	if err != nil || again {
		t.Fatalf("a second delivery wake = %t, %v; want it refused: the role's resume is still open", again, err)
	}
	records, err := store.PodReleaseRecords(ctx, "legion", at.Add(-2*time.Hour))
	if err != nil {
		t.Fatalf("read the release records: %v", err)
	}
	if len(records.Resumes) != 1 || records.Resumes[0].Release != release || records.Resumes[0].Kind != pods.WakeDelivery {
		t.Fatalf("resumes = %+v, want the one delivery wake of release %d", records.Resumes, release)
	}
	if open, err := store.DuePodBackstops(ctx, "legion", at.Add(time.Hour)); err != nil || len(open) != 0 {
		t.Fatalf("backstops after the wake = %+v, %v; want none: the pod is coming back", open, err)
	}
	id, pause, found, err := store.OpenPodResume(ctx, "legion", rootIssue, releasedToken)
	if err != nil || !found || id != records.Resumes[0].ID || pause != 0 {
		t.Fatalf("OpenPodResume = %d, pause %d, %t, %v; want the resume the wake recorded, %d, which no pause held",
			id, pause, found, err, records.Resumes[0].ID)
	}
	if err := store.MarkPodResumeFirstTurn(ctx, id, at.Add(time.Minute)); err != nil {
		t.Fatalf("stamp the first turn: %v", err)
	}
	if _, _, found, err := store.OpenPodResume(ctx, "legion", rootIssue, releasedToken); err != nil || found {
		t.Fatalf("OpenPodResume after the first turn = %t, %v; want none", found, err)
	}
}

func TestARecordedReleasePointsTheWakeTakenUnderItsMarkAtItself(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, store)
	at := time.Now().UTC().Truncate(time.Millisecond)
	earlier, _, err := store.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue,
		Generation: 1, Roles: []string{"implementer"}, At: at.Add(-2 * time.Hour)})
	if err != nil {
		t.Fatalf("record the earlier release: %v", err)
	}
	take := func(role claim.Role, when time.Time) int64 {
		t.Helper()
		token, err := claim.NewToken("legion", rootIssue, role)
		if err != nil {
			t.Fatal(err)
		}
		if taken, err := store.TakePodWake(ctx, "legion", rootIssue, token, role, pods.WakeAgentMessage, when, 0); err != nil || !taken {
			t.Fatalf("take the %s's wake = %t, %v; want it taken", role, taken, err)
		}
		id, _, found, err := store.OpenPodResume(ctx, "legion", rootIssue, token)
		if err != nil || !found {
			t.Fatalf("the %s's open resume = %t, %v; want the one its wake recorded", role, found, err)
		}
		return id
	}
	before := take(claim.RoleReviewer, at.Add(-time.Hour))
	markRelease(t, store, 1, 1, 1, 0, claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester)
	if _, err := store.Pool().Exec(ctx, `update issue_releases set wake_row = $2 where project = 'legion' and issue = $1`,
		rootIssue, before); err != nil {
		t.Fatalf("set the mark's newest wake: %v", err)
	}
	taken := at.Add(-10 * time.Minute)
	woken := take(claim.RoleImplementer, taken)
	outside := take(claim.RoleArchitect, taken)
	turned := take(claim.RoleTester, taken)
	if err := store.MarkPodResumeFirstTurn(ctx, turned, taken.Add(time.Minute)); err != nil {
		t.Fatalf("stamp the tester's first turn: %v", err)
	}

	release, _, err := store.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue, Generation: 1,
		Roles: []string{"implementer", "reviewer", "tester"}, At: at})
	if err != nil {
		t.Fatalf("record the release: %v", err)
	}

	for _, want := range []struct {
		what          string
		id            int64
		release, seen int64
		at            time.Time
	}{
		{what: "the wake taken under the mark", id: woken, release: release, seen: release, at: at},
		{what: "the wake of a role the release never recorded", id: outside, release: earlier, seen: earlier, at: taken},
		{what: "the wake whose role took its first turn", id: turned, release: earlier, seen: earlier, at: taken},
		{what: "the wake taken before the mark", id: before, release: earlier, seen: earlier, at: at.Add(-time.Hour)},
	} {
		var release, seen int64
		var resumed, clock time.Time
		if err := store.Pool().QueryRow(ctx, `select release_id, seen_release, at, clock_at from pod_resumes where id = $1`,
			want.id).Scan(&release, &seen, &resumed, &clock); err != nil {
			t.Fatalf("read %s: %v", want.what, err)
		}
		if release != want.release || seen != want.seen || !resumed.Equal(want.at) || !clock.Equal(want.at) {
			t.Errorf("%s has release %d, seen release %d, time %s and stuck clock %s; want %d, %d, and %s for both",
				want.what, release, seen, resumed.UTC().Format(time.RFC3339Nano), clock.UTC().Format(time.RFC3339Nano),
				want.release, want.seen, want.at.Format(time.RFC3339Nano))
		}
	}
}

func TestClosingAResumeWritesNoFirstTurnAndFreesTheRole(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Millisecond)
	if _, _, err := store.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue,
		Generation: 1, Roles: []string{"implementer"}, At: at.Add(-time.Hour)}); err != nil {
		t.Fatalf("record the release: %v", err)
	}
	if taken, err := store.TakePodWake(ctx, "legion", rootIssue, releasedToken, claim.RoleImplementer, pods.WakeDelivery, at, 0); err != nil || !taken {
		t.Fatalf("TakePodWake = %t, %v; want the wake taken", taken, err)
	}

	inTx(t, store, func(tx pgx.Tx) error {
		return CloseOpenResumes(ctx, tx, "legion", rootIssue)
	})

	if _, _, found, err := store.OpenPodResume(ctx, "legion", rootIssue, releasedToken); err != nil || found {
		t.Fatalf("OpenPodResume after the close = %t, %v; want none", found, err)
	}
	if taken, err := store.TakePodWake(ctx, "legion", rootIssue, releasedToken, claim.RoleImplementer, pods.WakeBackstop, at.Add(time.Hour), 0); err != nil || !taken {
		t.Fatalf("the wake after the close = %t, %v; want it taken: the closed resume holds nothing back", taken, err)
	}
	records, err := store.PodReleaseRecords(ctx, "legion", at.Add(-2*time.Hour))
	if err != nil {
		t.Fatalf("read the release records: %v", err)
	}
	if len(records.Resumes) != 2 || !records.Resumes[0].FirstTurnAt.IsZero() {
		t.Fatalf("resumes = %+v, want the closed one reported with no first turn", records.Resumes)
	}
	stuck, err := store.StuckPodResumes(ctx, "legion", at.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("read the stuck resumes: %v", err)
	}
	stranded, err := unfinishedResumes(ctx, store, "legion", at.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("read the unfinished resumes: %v", err)
	}
	for _, read := range []struct {
		what    string
		resumes []PodResume
	}{{"stuck", stuck}, {"stranded", stranded}} {
		for _, r := range read.resumes {
			if r.ID == records.Resumes[0].ID {
				t.Errorf("the %s report lists the closed resume %d, want it passed over", read.what, r.ID)
			}
		}
	}
}

func TestAWakeCancelsTheWokenRolesBackstopAlone(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Millisecond)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if err := store.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue,
			Claim: claim.Token("legion-legion-legion-208-" + string(role)),
			Role:  role, ArmedAt: at, DueAt: at.Add(time.Hour)}); err != nil {
			t.Fatalf("arm the %s backstop: %v", role, err)
		}
	}
	if taken, err := store.TakePodWake(ctx, "legion", rootIssue, releasedToken, claim.RoleImplementer, pods.WakeRoleMessage, at, 0); err != nil || !taken {
		t.Fatalf("TakePodWake = %t, %v; want the implementer's wake taken", taken, err)
	}

	open, err := store.DuePodBackstops(ctx, "legion", at.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("read the open backstops: %v", err)
	}
	if len(open) != 1 || open[0].Role != claim.RoleTester {
		t.Fatalf("open backstops after the implementer's wake = %+v, want the tester's alone", open)
	}

	if err := store.CancelPodBackstopsOf(ctx, "legion", rootIssue, ""); err != nil {
		t.Fatalf("cancel the pod's backstops: %v", err)
	}
	if open, err := store.DuePodBackstops(ctx, "legion", at.Add(2*time.Hour)); err != nil || len(open) != 0 {
		t.Fatalf("open backstops after the take-over = %+v, %v; want none", open, err)
	}
}

func TestBackstopReadersReachOldFormRowsByTheirFullTokens(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	const keyed = claim.Token("legion-legion-legion-208-implementer-2")
	const reviewer = claim.Token("legion-legion-legion-208-reviewer")
	tester, err := claim.NewToken("legion", rootIssue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	arm := func(t *testing.T, st *Store, token claim.Token, beside claim.Role) {
		t.Helper()
		now := time.Now().UTC()
		if err := st.ArmPodBackstop(t.Context(), PodWakeBackstop{Project: "legion", Issue: rootIssue, Claim: token,
			Role: beside, ArmedAt: now, DueAt: now}); err != nil {
			t.Fatalf("arm the backstop of %s beside %s: %v", token, beside, err)
		}
	}
	type opened struct {
		token claim.Token
		open  bool
	}
	wantOpen := func(t *testing.T, st *Store, want ...opened) {
		t.Helper()
		records := podRecords(t, st)
		inTx(t, st, func(tx pgx.Tx) error {
			for _, w := range want {
				if open, err := records.OpenPodBackstop(t.Context(), tx, rootIssue, w.token); err != nil || open != w.open {
					t.Fatalf("open backstop of %s = %t, %v; want %t", w.token, open, err, w.open)
				}
			}
			return nil
		})
	}
	wantRows := func(t *testing.T, st *Store, after string, want ...string) {
		t.Helper()
		const open = `select role || ':' || claim from pod_wake_backstops where not fired order by role, claim`
		if got := rowsAsText(t, st, open); !slices.Equal(got, want) {
			t.Fatalf("open backstops after %s = %q, want %q", after, got, want)
		}
	}

	t.Run("an old writer's rows beside a keyed claim of the role", func(t *testing.T) {
		ctx := t.Context()
		st := migratedStore(t)
		seedReleasedPod(t, st, "session-1")
		legacyArm(t, st, role)
		legacyArm(t, st, claim.RoleTester)
		now := time.Now().UTC()
		arm(t, st, keyed, role)
		wantOpen(t, st, opened{releasedToken, true}, opened{tester, true}, opened{keyed, true}, opened{reviewer, false})
		wantDue := func(want ...claim.Token) {
			t.Helper()
			rows, err := st.DuePodBackstops(ctx, "legion", now.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			var got []claim.Token
			for _, row := range rows {
				got = append(got, row.Claim)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("due backstop tokens = %q, want %q", got, want)
			}
		}
		wantDue(releasedToken, tester, keyed)
		if taken, err := st.TakePodWake(ctx, "legion", rootIssue, releasedToken, role, pods.WakeRoleMessage, now, 0); err != nil || !taken {
			t.Fatalf("take the old writer's implementer wake = %t, %v; want taken", taken, err)
		}
		wantDue(tester, keyed)
	})

	t.Run("a claim armed beside a role that is not its slot", func(t *testing.T) {
		ctx := t.Context()
		st := migratedStore(t)
		arm(t, st, releasedToken, role)
		arm(t, st, tester, role)
		wantRows(t, st, "the arming", "implementer:", "implementer:"+string(tester))
		wantOpen(t, st, opened{releasedToken, true}, opened{tester, true})
		if taken, err := st.TakePodWake(ctx, "legion", rootIssue, tester, claim.RoleTester, pods.WakeAgentMessage, time.Now(), 0); err != nil || !taken {
			t.Fatalf("take the tester's wake = %t, %v; want taken", taken, err)
		}
		wantRows(t, st, "the tester's wake", "implementer:")
		wantOpen(t, st, opened{releasedToken, true}, opened{tester, false})
	})

	t.Run("a keyed claim beside its role's own", func(t *testing.T) {
		const keyedTester = claim.Token("legion-legion-legion-208-tester-2")
		ctx := t.Context()
		st := migratedStore(t)
		arm(t, st, tester, claim.RoleTester)
		arm(t, st, keyedTester, claim.RoleTester)
		wantRows(t, st, "the arming", "tester:", "tester:"+string(keyedTester))
		if err := st.CancelPodBackstopsOf(ctx, "legion", rootIssue, keyedTester); err != nil {
			t.Fatal(err)
		}
		wantRows(t, st, "the keyed claim's cancel", "tester:")
		wantOpen(t, st, opened{tester, true}, opened{keyedTester, false})
		arm(t, st, keyedTester, claim.RoleTester)
		if err := st.CancelPodBackstopsOf(ctx, "legion", rootIssue, tester); err != nil {
			t.Fatal(err)
		}
		wantRows(t, st, "the tester's cancel", "tester:"+string(keyedTester))
		wantOpen(t, st, opened{tester, false}, opened{keyedTester, true})
	})
}

func TestADueBackstopWhoseTokenCannotBeBuiltHoldsBackNoOther(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	log := captureLog(t, st.pool)
	legacyArm(t, st, claim.RoleImplementer)
	var refused int64
	if err := st.Pool().QueryRow(ctx, `insert into pod_wake_backstops (project, issue, claim, role, armed_at, due_at)
		values ('legion', $1, '', $2, now(), now()) returning id`, rootIssue, string(claim.RoleController)).Scan(&refused); err != nil {
		t.Fatal(err)
	}
	due, err := st.DuePodBackstops(ctx, "legion", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("read the due backstops: %v", err)
	}
	if len(due) != 1 || due[0].Claim != releasedToken {
		t.Fatalf("due backstops = %+v, want the implementer's alone", due)
	}
	if n := logged(log, "is not fired", "level=WARN", fmt.Sprintf("backstop=%d ", refused), "issue="+rootIssue, "role=controller", "error="); n != 1 {
		t.Fatalf("the due read logged %d warnings of the controller's backstop %d, want one", n, refused)
	}
}

func TestIssuesThatWaitNameAnIssueReleasedForAWaitAndASlotHolderMarkedWaiting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	at := time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)
	const released, marked, holding, idle = "LEGION-301", "LEGION-302", "LEGION-303", "LEGION-304"
	for _, key := range []string{released, marked, holding, idle} {
		putRunIssue(t, st, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1})
	}
	if _, err := st.Pool().Exec(ctx, `update issues set released_for_wait_at = $2 where key = $1`, released, at); err != nil {
		t.Fatalf("mark %s released for a wait: %v", released, err)
	}
	markWait := func(waits bool) {
		t.Helper()
		if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().MarkSlotWait(ctx, tx, marked, waits, at)
		}); err != nil {
			t.Fatalf("mark the wait of %s's slot %t: %v", marked, waits, err)
		}
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for index, key := range []string{marked, holding} {
			if err := record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: at}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seat %s and %s in slots: %v", marked, holding, err)
	}
	markWait(true)
	keys := []string{released, marked, holding, idle, "LEGION-999"}
	got, err := st.IssuesThatWait(ctx, keys)
	if want := map[string]bool{released: true, marked: true}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("IssuesThatWait(%v) = %v, %v; want %v: the issue released for a wait and the slot holder marked waiting, "+
			"and neither the holder with no mark nor the issue with neither", keys, got, err, want)
	}

	markWait(false)
	got, err = st.IssuesThatWait(ctx, keys)
	if want := map[string]bool{released: true}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("IssuesThatWait(%v) once %s's wait ended = %v, %v; want %v: a holder whose slot mark is gone waits on nothing",
			keys, marked, got, err, want)
	}
}
