package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// podToken is the implementer claim of the issue pod these tests read.
const podToken = claim.Token("legion-legion-legion-208-implementer")

// rootToken is the claim token a role of rootIssue's pod holds: `legion-<project>-<issue,
// lowercased>-<role>`, as claim.NewToken builds it.
func rootToken(role claim.Role) claim.Token {
	return claim.Token("legion-legion-legion-208-" + string(role))
}

// inTx runs read in a transaction of the store's pool, as a fact's handler does.
func inTx(t *testing.T, store *Store, read func(pgx.Tx) error) {
	t.Helper()
	if err := Transact(context.Background(), store.pool, func(ctx context.Context, tx pgx.Tx) error {
		return read(tx)
	}); err != nil {
		t.Fatalf("transaction: %v", err)
	}
}

// WokenClaim answers whether a wake brought a claim back: a resume of the claim that a first turn
// stamped stands, one with no first turn yet stands, and one a close ended does not, nor does a
// resume of another claim of the issue.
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

// WokenClaim reads by its index: among a project's many resumes, most of them stamped by a first
// turn, PostgreSQL reads the claim's own through pod_resumes_woken_claim, not the project's.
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

// podRecords is project legion's pod tables as a caller outside the store reads and writes them.
func podRecords(t *testing.T, store *Store) *PodRecords {
	t.Helper()
	records, err := store.PodRecordsOf("legion")
	if err != nil {
		t.Fatalf("read the pod records: %v", err)
	}
	return records
}

// reopenStore is a daemon restart: a fresh pool and a fresh store over the same database, with
// nothing of the first one carried in memory. Only what was written survives it.
func reopenStore(t *testing.T, store *Store) *Store {
	t.Helper()
	reopened, err := Open(context.Background(), store.Pool().Config().ConnString())
	if err != nil {
		t.Fatalf("reopen the store: %v", err)
	}
	t.Cleanup(reopened.Close)
	return reopened
}

// A listener's report reads the claim it names by its role token and by the session it kept,
// whatever the claim's state and whoever suspended it, since the report marks it in any of them.
func TestAListenersReportReadsItsClaimByTokenAndBySessionInAnyState(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, store)
	if err := store.PutClaim(ctx, supervise.Claim{Token: podToken, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, Session: "session-1",
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon, PluginContract: 47}); err != nil {
		t.Fatalf("seed the suspended claim: %v", err)
	}

	records := podRecords(t, store)
	for _, source := range []supervise.SuspendSource{supervise.SuspendedByDaemon, supervise.SuspendedByExit} {
		if _, err := store.Pool().Exec(ctx, `update claims set suspended_by = $2 where token = $1`,
			string(podToken), string(source)); err != nil {
			t.Fatalf("suspend the claim by %s: %v", source, err)
		}
		inTx(t, store, func(tx pgx.Tx) error {
			byToken, found, err := records.ClaimByToken(ctx, tx, string(podToken))
			if err != nil || !found || byToken.SuspendedBy != source {
				t.Fatalf("ClaimByToken = %+v, %t, %v; want the claim suspended by %s", byToken, found, err, source)
			}
			if byToken.Issue != rootIssue || byToken.Role != claim.RoleImplementer || byToken.ServingGeneration != 1 {
				t.Fatalf("the claim read by token = %+v, want the implementer of %s at generation 1", byToken, rootIssue)
			}
			bySession, found, err := records.ClaimBySession(ctx, tx, "session-1")
			if err != nil || !found || bySession.Token != podToken || bySession.SuspendedBy != source {
				t.Fatalf("ClaimBySession = %+v, %t, %v; want the same claim", bySession, found, err)
			}
			if _, found, err := records.ClaimBySession(ctx, tx, "another-daemons-session"); err != nil || found {
				t.Fatalf("a session of no claim of this project = %t, %v; want not found", found, err)
			}
			return nil
		})
	}
}

// A marked start that names no claim belongs only to its own role's claim, not to a
// numbered claim of that role or to another role's claim.
func TestAMarkedStartWithoutAClaimNamesOnlyTheRolesOwnClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, '{"op":"start","tree":"LEGION-208","role":"merger","generation":1,"afterSignOff":true}', 0, now(), '')`, rootIssue); err != nil {
		t.Fatalf("queue the marked start: %v", err)
	}
	own := rootToken(claim.RoleMerger)
	numbered := secondAgentClaimToken(t, claim.RoleMerger)
	inTx(t, st, func(tx pgx.Tx) error {
		for _, tc := range []struct {
			token claim.Token
			want  bool
		}{{own, true}, {numbered, false}, {rootToken(claim.RoleArchitect), false}} {
			got, err := SignOffStartQueued(ctx, tx, rootIssue, tc.token, 1)
			if err != nil || got != tc.want {
				t.Errorf("marked start for %s = %t, %v; want %t", tc.token, got, err, tc.want)
			}
		}
		return nil
	})
}
