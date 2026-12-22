package oauthstore_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// TestARegistrationKeepsTheEvidenceItsTokenProved: an applied registration keeps its pod token's
// account and issuer URL with the session name's permanent binding, which the delegation's read
// and its lock answer alike. A write of a lower generation keeps what the binding held. An applied
// write whose issuer the broker could not name clears both columns, so no earlier pod's
// provenance stays beside the new pod. A binding with an account and no issuer, as an earlier
// build could leave one, holds no evidence: an unknown issuer is never read as the first or the
// unnamed one.
func TestARegistrationKeepsTheEvidenceItsTokenProved(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const pod, session = "pod-uid-issue", "implementer-g1"
	read := func(t *testing.T) (*oauthstore.PodEvidence, bool) {
		t.Helper()
		evidence, found, err := s.ReadDelegationRegistration(ctx, session, registrarA)
		if err != nil {
			t.Fatalf("ReadDelegationRegistration: %v", err)
		}
		txCtx, err := s.BeginTX(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Rollback(txCtx) }()
		locked, lockedFound, err := s.LockDelegationRegistration(txCtx, session, registrarA)
		if err != nil {
			t.Fatalf("LockDelegationRegistration: %v", err)
		}
		if lockedFound != found || !reflect.DeepEqual(locked, evidence) {
			t.Fatalf("the lock answered %+v, %t where the read answered %+v, %t", locked, lockedFound, evidence, found)
		}
		return evidence, found
	}
	columns := func(t *testing.T) (account, issuer *string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select verified_account, verified_issuer from pod_session_registrars where session_name = $1`, session).Scan(&account, &issuer); err != nil {
			t.Fatalf("read the binding's evidence: %v", err)
		}
		return account, issuer
	}

	if evidence, found := read(t); found || evidence != nil {
		t.Fatalf("an unregistered name's evidence = %+v, %t; want none, and no binding", evidence, found)
	}
	if stored, err := s.RegisterPodSession(ctx, registrarA, registeredAccount, pod, session, "", 2); err != nil || !stored.Applied {
		t.Fatalf("the first write = %+v, %v; want it applied", stored, err)
	}
	if evidence, found := read(t); !found || evidence == nil || *evidence != registeredAccount {
		t.Fatalf("the evidence of an applied write = %+v, %t; want %+v", evidence, found, registeredAccount)
	}

	other := oauthstore.PodEvidence{Account: "system:serviceaccount:example:other", Issuer: "https://other-issuer.example"}
	if stored, err := s.RegisterPodSession(ctx, registrarA, other, pod, session, "", 1); err != nil || stored.Applied {
		t.Fatalf("a write of a lower generation = %+v, %v; want it not applied", stored, err)
	}
	if evidence, _ := read(t); evidence == nil || *evidence != registeredAccount {
		t.Fatalf("the evidence after a write of a lower generation = %+v; want %+v kept", evidence, registeredAccount)
	}

	if stored, err := s.RegisterPodSession(ctx, registrarA, oauthstore.PodEvidence{Account: other.Account}, pod, session, "", 3); err != nil || !stored.Applied {
		t.Fatalf("a write whose issuer the broker could not name = %+v, %v; want it applied", stored, err)
	}
	if account, issuer := columns(t); account != nil || issuer != nil {
		t.Fatalf("a write whose issuer the broker could not name left the account %v and the issuer %v; want both cleared", deref(account), deref(issuer))
	}
	if evidence, found := read(t); !found || evidence != nil {
		t.Fatalf("the evidence of a binding with neither column = %+v, %t; want the binding with no evidence", evidence, found)
	}

	if _, err := pool.Exec(ctx, `update pod_session_registrars set verified_account = $2 where session_name = $1`, session, registeredAccount.Account); err != nil {
		t.Fatal(err)
	}
	if evidence, found := read(t); !found || evidence != nil {
		t.Fatalf("the evidence of a binding with an account and no issuer = %+v, %t; want the binding with no evidence", evidence, found)
	}
}

// deref is the text a nullable column holds, NULL for none.
func deref(text *string) string {
	if text == nil {
		return "NULL"
	}
	return *text
}
