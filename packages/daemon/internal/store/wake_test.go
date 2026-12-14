package store

import (
	"context"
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
	for _, source := range []supervise.SuspendSource{supervise.SuspendedByDaemon, supervise.SuspendedByOperator} {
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
