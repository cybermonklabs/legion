package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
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
	st