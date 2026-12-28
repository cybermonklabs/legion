package policytest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// RemovedRowsAuthor is the person whose confirmed change RemoveEveryPolicyRow commits.
const RemovedRowsAuthor = "ada@example.com"

// RemoveEveryPolicyRow commits a change that removes every row the live revision holds, so the
// revision after it holds none at all. It is the state nothing but the conversion record tells from
// a deployment that never converted: a conversion that moved no GitHub App still leaves rows of its
// own.
//
// It writes the change through the store's ApplyPolicyChange with a recheck that does nothing, so
// none of the policy write service's checks runs: not that the store has converted, not that the
// author administers what the change removes, and not that each owner approved it. It is for a test
// that needs that state, and it shows nothing about who may reach it.
//
// current is a process serving the head, which builds the change's candidate as the write path
// does ((*policy.Current).PolicyChangeCandidate), and source compiles the rows the change leaves,
// which is none. A revision that already holds no row is left as it is.
func RemoveEveryPolicyRow(ctx context.Context, t testing.TB, st *store.Store, current *policy.Current, source policy.PolicySource) {
	t.Helper()
	head, err := st.PolicyHead(ctx)
	if err != nil {
		t.Fatalf("read the policy head: %v", err)
	}
	rows, err := store.ReadPolicyRows(ctx, st.Pool, head.Revision)
	if err != nil {
		t.Fatalf("read the rows of revision %d: %v", head.Revision, err)
	}
	change := policyrev.PolicyChange{Author: RemovedRowsAuthor, Via: "api"}
	for _, row := range rows.Credentials {
		change.Removed = append(change.Removed, policyrev.RowKey{Item: "credential", Key: row.Name})
	}
	for _, row := range rows.Profiles {
		change.Removed = append(change.Removed, policyrev.RowKey{Item: "profile", Key: row.Name})
	}
	for _, row := range rows.Policies {
		change.Removed = append(change.Removed, policyrev.RowKey{Item: "policy", Key: row.ID})
	}
	if len(change.Removed) == 0 {
		return
	}
	id := uuid.New()
	if err := st.CreatePolicyChange(ctx, store.PolicyChangeRecord{ID: id, Change: change, BaseRevision: head.Revision,
		Report: json.RawMessage(`{}`), ReportHash: "report", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("record the removal: %v", err)
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	session := store.BrowserSessionRef{Hash: sha256.Sum256(secret), Login: RemovedRowsAuthor}
	if err := st.CreateBrowserSession(ctx, store.BrowserSignIn{Hash: session.Hash, Login: RemovedRowsAuthor,
		Account: store.IssuerSubject{Issuer: "https://accounts.google.com", Subject: "sub-" + RemovedRowsAuthor},
		Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("open the author's session: %v", err)
	}
	left, err := source.Of(head.Revision+1, policyrev.Rows{})
	if err != nil {
		t.Fatalf("compile the rows the removal leaves: %v", err)
	}
	candidate, err := current.PolicyChangeCandidate(ctx, head, left)
	if err != nil {
		t.Fatalf("build the removal's candidate: %v", err)
	}
	if _, err := st.ApplyPolicyChange(ctx, id, session, candidate, func(pgx.Tx, policyrev.Head) error { return nil }); err != nil {
		t.Fatalf("apply the removal: %v", err)
	}
}
