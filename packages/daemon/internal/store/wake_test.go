package store

import (
	"context"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const podToken = claim.Token("legion-legion-legion-208-implementer")

func rootToken(role claim.Role) claim.Token {
	return claim.Token("legion-legion-legion-208-" + string(role))
}

func inTx(t *testing.T, store *Store, read func(pgx.Tx) error) {
	t.Helper()
	if err := Transact(context.Background(), store.pool, func(ctx context.Context, tx pgx.Tx) error {
		return read(tx)
	}); err != nil {
		t.Fatalf("transaction: %v", err)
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
	openRunningTree(t, store)
	if _, err := store.PutClaim(ctx, supervise.Claim{Token: podToken, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, Session: "session-1",
		State: supervise.StateQueued, PluginContract: 47}); err != nil {
		t.Fatalf("seed the queued claim: %v", err)
	}

	records := podRecords(t, store)
	for _, state := range []supervise.ClaimState{supervise.StateQueued, supervise.StateFailed, supervise.StateIdle} {
		if _, err := store.Pool().Exec(ctx, `update claims set state = $2 where token = $1`,
			string(podToken), string(state)); err != nil {
			t.Fatalf("set the claim %s: %v", state, err)
		}
		inTx(t, store, func(tx pgx.Tx) error {
			byToken, found, err := records.ClaimByToken(ctx, tx, string(podToken))
			if err != nil || !found || byToken.State != state {
				t.Fatalf("ClaimByToken = %+v, %t, %v; want the claim %s", byToken, found, err, state)
			}
			if byToken.Issue != rootIssue || byToken.Role != claim.RoleImplementer || byToken.ServingGeneration != 1 {
				t.Fatalf("the claim read by token = %+v, want the implementer of %s at generation 1", byToken, rootIssue)
			}
			bySession, found, err := records.ClaimBySession(ctx, tx, "session-1")
			if err != nil || !found || bySession.Token != podToken || bySession.State != state {
				t.Fatalf("ClaimBySession = %+v, %t, %v; want the same claim", bySession, found, err)
			}
			if _, found, err := records.ClaimBySession(ctx, tx, "another-daemons-session"); err != nil || found {
				t.Fatalf("a session of no claim of this project = %t, %v; want not found", found, err)
			}
			return nil
		})
	}
}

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
