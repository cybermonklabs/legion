package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func commitBase(t *testing.T, st *store.Store) policyrev.Head {
	t.Helper()
	candidate := candidateAfter(t, policyrev.Head{}, "base")
	candidate.ProfileGeneration = 1
	candidate.Full = true
	head, err := st.CommitPolicyRevision(t.Context(), candidate)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

func candidateAfter(t *testing.T, base policyrev.Head, digest string) policyrev.Candidate {
	t.Helper()
	candidate := revisionCandidate(t, base.Revision, digest, false, time.Now(), nil)
	candidate.ProfileGeneration, candidate.ProfileFileDigest = base.ProfileGeneration, base.ProfileFileDigest
	return candidate
}

func proposeRows(t *testing.T, st *store.Store, base policyrev.Head, puts policyrev.Rows, removed []policyrev.RowKey) store.PolicyChangeRecord {
	t.Helper()
	var now time.Time
	if err := st.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	change := store.PolicyChangeRecord{
		ID: uuid.New(), Change: policyrev.PolicyChange{Author: "ada@example.com", Via: "file", Put: puts, Removed: removed},
		BaseRevision: base.Revision, Report: json.RawMessage(`{"changed": 0}`), ReportHash: "report", ExpiresAt: now.Add(time.Hour),
	}
	if err := st.CreatePolicyChange(t.Context(), change); err != nil {
		t.Fatal(err)
	}
	return change
}

func policyBrowserSession(t *testing.T, st *store.Store, login string) store.BrowserSessionRef {
	t.Helper()
	ref := store.BrowserSessionRef{Hash: sha256.Sum256([]byte(uuid.NewString())), Login: login}
	signIn(t, st, ref.Hash, ref.Login, time.Now().Add(time.Hour))
	return ref
}

func applyChange(t *testing.T, st *store.Store, base policyrev.Head, puts policyrev.Rows, removed []policyrev.RowKey, digest string) policyrev.Head {
	t.Helper()
	change := proposeRows(t, st, base, puts, removed)
	session := policyBrowserSession(t, st, change.Change.Author)
	head, err := st.ApplyPolicyChange(t.Context(), change.ID, session, candidateAfter(t, base, digest), acceptChange)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

func acceptChange(pgx.Tx, policyrev.Head) error { return nil }

func assertChangeCounts(t *testing.T, st *store.Store, wantRevisions, wantChanges, wantAudits int) {
	t.Helper()
	var revisions, changes, audits int
	if err := st.Pool.QueryRow(t.Context(), `select (select count(*) from policy_revisions), (select count(*) from policy_changes), (select count(*) from audit where kind='policy.item.changed')`).Scan(&revisions, &changes, &audits); err != nil {
		t.Fatal(err)
	}
	if revisions != wantRevisions || changes != wantChanges || audits != wantAudits {
		t.Fatalf("revisions/changes/audits = %d/%d/%d, want %d/%d/%d", revisions, changes, audits, wantRevisions, wantChanges, wantAudits)
	}
}

func TestApplyWritesOneRevisionAndOneAuditRowPerItem(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	items := policyrev.Rows{
		Credentials: []policyrev.CredentialRow{{Name: "APP", StoreID: "apps/one"}},
		Policies:    []policyrev.PolicyRow{{ID: "read", Effect: "permit", Credentials: []string{"APP"}, Text: "permit(principal, action, resource);"}},
	}
	change := proposeRows(t, st, base, items, nil)
	assertChangeCounts(t, st, 1, 1, 0)
	session := policyBrowserSession(t, st, change.Change.Author)
	head, err := st.ApplyPolicyChange(t.Context(), change.ID, session, candidateAfter(t, base, "applied"), func(tx pgx.Tx, locked policyrev.Head) error {
		if locked.Revision != base.Revision || len(locked.Snapshot) == 0 {
			return errors.New("apply check did not get its base snapshot")
		}
		var state string
		if err := tx.QueryRow(t.Context(), `select state from policy_changes where id=$1`, change.ID).Scan(&state); err != nil {
			return err
		}
		if state != "pending" {
			return errors.New("apply check did not see pending state")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertChangeCounts(t, st, 2, 1, 2)
	persisted, err := st.PolicyChange(t.Context(), change.ID)
	if err != nil || persisted.State != "applied" || persisted.AppliedRevision != head.Revision || persisted.DecidedAt.IsZero() || !reflect.DeepEqual(persisted.Change.Put, items) {
		t.Fatalf("applied change = %+v, %v", persisted, err)
	}
	rows, err := st.Pool.Query(t.Context(), `select actor, detail from audit where kind='policy.item.changed'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var actor string
		var detail map[string]string
		if err := rows.Scan(&actor, &detail); err != nil {
			t.Fatal(err)
		}
		expected := map[string]string{"policy_revision": head.RevisionString(), "change_id": change.ID.String(), "item": detail["item"], "key": detail["key"], "op": "put", "via": "file"}
		if actor != "ada@example.com" || !maps.Equal(detail, expected) {
			t.Fatalf("audit actor/detail = %q/%v", actor, detail)
		}
		got[detail["item"]] = detail["key"]
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, map[string]string{"credential": "APP", "policy": "read"}) {
		t.Fatalf("audit items = %v", got)
	}
}

func TestApplyFaultAfterRevisionWritesNothing(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	before, err := st.PolicyHead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	change := proposeRows(t, st, base, policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "APP"}}}, nil)
	fault := errors.New("fault after revision insert")
	st.PolicyChangeFault = func(stage string) error {
		if stage == "after-revision" {
			return fault
		}
		return nil
	}
	session := policyBrowserSession(t, st, change.Change.Author)
	if _, err := st.ApplyPolicyChange(t.Context(), change.ID, session, candidateAfter(t, base, "fault"), acceptChange); !errors.Is(err, fault) {
		t.Fatalf("apply error = %v, want injected fault", err)
	}
	assertChangeCounts(t, st, 1, 1, 0)
	actual, err := st.PolicyHead(t.Context())
	if err != nil || !reflect.DeepEqual(actual, before) {
		t.Fatalf("head after rollback = %+v, %v; want %+v", actual, err, before)
	}
	persisted, err := st.PolicyChange(t.Context(), change.ID)
	if err != nil || persisted.State != "pending" || persisted.AppliedRevision != 0 {
		t.Fatalf("change after rollback = %+v, %v", persisted, err)
	}
	var count int
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from cedar_credentials`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rows after rollback = %d, %v", count, err)
	}
}

func TestApplyRefusesMovedHead(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	change := proposeRows(t, st, base, policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "APP"}}}, nil)
	next, err := st.CommitPolicyRevision(t.Context(), candidateAfter(t, base, "next"))
	if err != nil {
		t.Fatal(err)
	}
	session := policyBrowserSession(t, st, change.Change.Author)
	if _, err := st.ApplyPolicyChange(t.Context(), change.ID, session, candidateAfter(t, next, "stale"), func(pgx.Tx, policyrev.Head) error {
		t.Error("apply checked a proposal from an earlier head")
		return nil
	}); !errors.Is(err, policyrev.ErrHeadMoved) {
		t.Fatalf("stale apply = %v", err)
	}
	assertChangeCounts(t, st, 2, 1, 0)
}

func TestValidationCarriesForward(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	if base.ValidatedRevision != base.Revision || base.ValidatedAt.IsZero() {
		t.Fatalf("base was not validated: %+v", base)
	}
	applied := applyChange(t, st, base, policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "APP"}}}, nil, "applied")
	if applied.ValidatedRevision != applied.Revision || !applied.ValidatedAt.Equal(base.ValidatedAt) {
		t.Fatalf("applied validation = %+v; want revision %d, timestamp %s", applied, applied.Revision, base.ValidatedAt)
	}
	unvalidated, err := st.CommitPolicyRevision(t.Context(), candidateAfter(t, applied, "unvalidated"))
	if err != nil {
		t.Fatal(err)
	}
	last := applyChange(t, st, unvalidated, policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "SECOND"}}}, nil, "last")
	head, err := st.PolicyHead(t.Context())
	if err != nil || head.Revision != last.Revision || head.ValidatedRevision != applied.Revision || !head.ValidatedAt.Equal(base.ValidatedAt) {
		t.Fatalf("head after applying on unvalidated base = %+v, %v", head, err)
	}
}

func TestApplyApprovalAndWithdrawal(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	change := proposeRows(t, st, base, policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "APP"}}}, nil)
	owner, approver := "group:owners@example.com", "bob@example.com"
	session := policyBrowserSession(t, st, approver)
	if err := st.ApprovePolicyChange(t.Context(), change.ID, session, owner, "wrong"); !errors.Is(err, store.ErrPolicyReportMismatch) {
		t.Fatal("approval accepted a different report")
	}
	if err := st.ApprovePolicyChange(t.Context(), change.ID, session, owner, change.ReportHash); err != nil {
		t.Fatal(err)
	}
	persisted, err := st.PolicyChange(t.Context(), change.ID)
	if err != nil || persisted.State != "pending" || len(persisted.Approvals) != 1 || persisted.Approvals[0].Owner != owner || persisted.Approvals[0].Approver != approver || persisted.Approvals[0].ReportHash != change.ReportHash {
		t.Fatalf("approved change = %+v, %v", persisted, err)
	}
	if err := st.WithdrawPolicyChange(t.Context(), change.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ApprovePolicyChange(t.Context(), change.ID, session, owner, change.ReportHash); !errors.Is(err, store.ErrPolicyChangeNotPending) {
		t.Fatal("approved a withdrawn change")
	}
	author := policyBrowserSession(t, st, change.Change.Author)
	if _, err := st.ApplyPolicyChange(t.Context(), change.ID, author, candidateAfter(t, base, "withdrawn"), acceptChange); !errors.Is(err, store.ErrPolicyChangeNotPending) {
		t.Fatal("applied a withdrawn change")
	}
	persisted, err = st.PolicyChange(t.Context(), change.ID)
	if err != nil || persisted.State != "withdrawn" || persisted.DecidedAt.IsZero() {
		t.Fatalf("withdrawn change = %+v, %v", persisted, err)
	}
	assertChangeCounts(t, st, 1, 1, 0)
}

func TestApplyRefusesExpired(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	change := proposeRows(t, st, base, policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "APP"}}}, nil)
	if _, err := st.Pool.Exec(t.Context(), `update policy_changes set expires_at=clock_timestamp() where id=$1`, change.ID); err != nil {
		t.Fatal(err)
	}
	persisted, err := st.PolicyChange(t.Context(), change.ID)
	if err != nil || persisted.State != "expired" {
		t.Fatalf("expired change = %+v, %v", persisted, err)
	}
	session := policyBrowserSession(t, st, change.Change.Author)
	if err := st.ApprovePolicyChange(t.Context(), change.ID, session, session.Login, change.ReportHash); !errors.Is(err, store.ErrPolicyChangeNotPending) {
		t.Fatalf("approve after expiry = %v", err)
	}
	if err := st.WithdrawPolicyChange(t.Context(), change.ID); !errors.Is(err, store.ErrPolicyChangeNotPending) {
		t.Fatalf("withdraw after expiry = %v", err)
	}
	if _, err := st.ApplyPolicyChange(t.Context(), change.ID, session, candidateAfter(t, base, "expired"), acceptChange); !errors.Is(err, store.ErrPolicyChangeNotPending) {
		t.Fatalf("apply after expiry = %v", err)
	}
	assertChangeCounts(t, st, 1, 1, 0)
}

func TestApplyAndApproveRefuseBrowserSignOut(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	change := proposeRows(t, st, base, policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "APP"}}}, nil)
	ctx := t.Context()
	session := policyBrowserSession(t, st, change.Change.Author)
	if login, err := st.BrowserSession(ctx, session.Hash, time.Now()); err != nil || login != session.Login {
		t.Fatalf("authenticate browser = %q, %v", login, err)
	}
	if err := st.DeleteBrowserSession(ctx, session.Hash); err != nil {
		t.Fatal(err)
	}
	candidate := candidateAfter(t, base, "signed-out")
	for _, ref := range []store.BrowserSessionRef{session, {}} {
		if err := st.ApprovePolicyChange(ctx, change.ID, ref, "group:owners@example.com", change.ReportHash); !errors.Is(err, store.ErrBrowserSessionEnded) {
			t.Errorf("approve without a live browser session = %v", err)
		}
		if _, err := st.ApplyPolicyChange(ctx, change.ID, ref, candidate, acceptChange); !errors.Is(err, store.ErrBrowserSessionEnded) {
			t.Errorf("apply without a live browser session = %v", err)
		}
	}
	otherPerson := policyBrowserSession(t, st, "bob@example.com")
	if _, err := st.ApplyPolicyChange(ctx, change.ID, otherPerson, candidate, acceptChange); !errors.Is(err, store.ErrPolicyChangeNotAuthor) {
		t.Errorf("apply as another person = %v", err)
	}
	assertChangeCounts(t, st, 1, 1, 0)
	persisted, err := st.PolicyChange(ctx, change.ID)
	if err != nil || persisted.State != "pending" || len(persisted.Approvals) != 0 {
		t.Fatalf("change after refusals = %+v, %v", persisted, err)
	}
}

func TestApplySharesBrowserLockOrderWithPageDecision(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	change := proposeRows(t, st, base, policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "APP"}}}, nil)
	session := policyBrowserSession(t, st, change.Change.Author)
	ctx := testwait.Context(t)
	cfg := st.Pool.Config()
	cfg.MaxConns = 1
	writerPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writerPool.Close)
	writer := &store.Store{Pool: writerPool}
	var writerPID int32
	if err := writerPool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	page, err := st.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer page.Rollback(context.Background())
	if err := store.HoldBrowserSessionTx(ctx, page, session, time.Now()); err != nil {
		t.Fatal(err)
	}
	candidate := candidateAfter(t, base, "confirmed")
	applied := make(chan error, 1)
	go func() {
		_, err := writer.ApplyPolicyChange(ctx, change.ID, session, candidate, acceptChange)
		applied <- err
	}()
	pagePID := int32(page.Conn().PgConn().PID())
	queued := testwait.Until(t, "the policy apply waiting for the page decision's person lock", func() (bool, bool) {
		select {
		case err := <-applied:
			t.Errorf("apply returned before waiting for the person lock: %v", err)
			return false, true
		default:
		}
		var blocked bool
		if err := st.Pool.QueryRow(ctx, `select $1=any(pg_blocking_pids($2))`, pagePID, writerPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	if !queued {
		t.FailNow()
	}
	if head, err := store.SharePolicyHead(ctx, page); err != nil || head.Revision != base.Revision {
		t.Fatalf("page decision's head share lock = %+v, %v", head, err)
	}
	if err := page.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "apply after the page decision releases its locks", applied); err != nil {
		t.Fatalf("apply after the page decision: %v", err)
	}
	assertChangeCounts(t, st, 2, 1, 1)
}
