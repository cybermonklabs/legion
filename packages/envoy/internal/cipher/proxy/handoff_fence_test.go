package proxy

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	fencedOtherName  = "HELD_OTHER_TOKEN"
	fencedOtherValue = "the-real-other-held-token"
)

// managedGrants is a broker's request machine as the grant source of a managed Pod: every
// connection it answers requires the Pod's proof, so each request runs the handoff check
// against the machine's own reads.
type managedGrants struct {
	*countedGrants
}

func (g managedGrants) AirlockConnection(ctx context.Context, presented string) (requests.AirlockConnection, error) {
	conn, err := g.countedGrants.AirlockConnection(ctx, presented)
	conn.RequirePodProof = err == nil
	return conn, err
}

// newManagedHeldBroker is newHeldBroker with a second shared secret, HELD_OTHER_TOKEN, behind the
// same kind, and the machine behind the proxy as managedGrants.
func newManagedHeldBroker(t *testing.T) *heldBroker {
	t.Helper()
	st := storetest.Open(t)
	local := memory.New(
		policytest.Proxied(policytest.Secret(heldName, policy.OwnerShared, policy.TierAgent, heldRealValue), heldKind),
		policytest.Proxied(policytest.Secret(fencedOtherName, policy.OwnerShared, policy.TierAgent, fencedOtherValue), heldKind),
	)
	b := &heldBroker{st: st, local: local}
	b.grants = &countedGrants{Machine: b.machine(t, policytest.BoundProfiled(t, local, st, heldFile))}
	b.rig = newRig(t, Options{Grants: managedGrants{b.grants}})
	b.enrollmentID, b.key = ciphertest.InsertSession(t, st.Pool, heldSession)
	return b
}

// grantOf is a grant of name to the session, held behind the proxy by its own release: its id,
// its proxy password and name's placeholder.
func (b *heldBroker) grantOf(t *testing.T, name string) (grantID, password, held string) {
	t.Helper()
	signed, err := record.Sign(b.key, heldAudience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}},
		"call the service through the proxy", "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	request, err := b.grants.Create(t.Context(), fixturePrincipal(t, b.grants.Machine, b.enrollmentID), signed, "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(%s) = %+v, %v; want a grant at once", name, request, err)
	}
	release, err := b.grants.Values(t.Context(), *request.GrantID, b.enrollmentID, requests.ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values(%s) = %+v, %v; want it held behind the proxy", name, release, err)
	}
	return *request.GrantID, release.Airlock.ProxyPassword, placeholderOf(t, release.Airlock, name, requests.SlotValue)
}

// holdRevoke begins a revoke of grantID as RevokeGrant makes one: it holds the grant's row for
// update and marks it revoked, and commits only when the row calls commit. It answers the backend
// process of the revoke's transaction.
func (b *heldBroker) holdRevoke(t *testing.T, grantID string) (pid int32, commit func()) {
	t.Helper()
	tx, err := b.st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the revoke: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := tx.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the revoke's backend: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `select 1 from grants g where g.id=$1 for update of g`, grantID); err != nil {
		t.Fatalf("hold grant %s for update: %v", grantID, err)
	}
	if _, err := tx.Exec(t.Context(), `update grants set revoked_at=now(), revoked_by='handoff-fence-test' where id=$1 and revoked_at is null`, grantID); err != nil {
		t.Fatalf("revoke grant %s: %v", grantID, err)
	}
	return pid, func() {
		t.Helper()
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatalf("commit the revoke of %s: %v", grantID, err)
		}
	}
}

// TestAHandoffWaitsForARevokeThatHoldsTheGrantRow warms a managed Pod's grant on the proxy, begins
// a revoke that holds the grant's row for update and has not committed, sends the next request,
// and commits the revoke once the request has ended or waits on that row: the service receives
// no request, and the command gets 407 GRANT_NOT_LIVE. The revoked grant is the one the request is
// handled for, or the grant whose password opened the connection while the request is handled for
// another grant of the session.
func TestAHandoffWaitsForARevokeThatHoldsTheGrantRow(t *testing.T) {
	for _, row := range []struct {
		name    string
		handled bool
	}{
		{"a revoke of the grant the request is handled for", false},
		{"a revoke of the presented grant beside another handled grant", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := newManagedHeldBroker(t)
			presented, password, held := b.grantOf(t, heldName)
			value := heldRealValue
			if row.handled {
				_, _, held = b.grantOf(t, fencedOtherName)
				value = fencedOtherValue
			}
			client := clientWithProxyProof(t, b.rig, listenForProxyProof(t, b.rig), password, fixturePodProof)
			target := "https://" + boundHost + "/v1/things"
			warm, _ := b.get(client, target, "Authorization", "Bearer "+held)
			seen := b.requests()
			if warm.StatusCode != http.StatusOK || len(seen) != 1 || seen[0].Header.Get("Authorization") != "Bearer "+value {
				t.Fatalf("the warm-up answered %d and reached the service %d times; want it carried once with the granted value", warm.StatusCode, len(seen))
			}

			revoker, commit := b.holdRevoke(t, presented)
			done := b.callInBackground(client, http.MethodGet, target, "", "Authorization", "Bearer "+held)
			var outcome called
			ended := false
			testwait.Until(t, "the call to end or to wait on the revoke's hold of the grant's row", func() (string, bool) {
				select {
				case outcome = <-done:
					ended = true
					return "the call ended", true
				default:
				}
				var waiting int
				if err := b.st.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, revoker).Scan(&waiting); err != nil {
					return err.Error(), false
				}
				return fmt.Sprintf("%d backends wait on the revoke", waiting), waiting > 0
			})
			commit()
			if !ended {
				outcome = testwait.Receive(t, "the call that waited on the revoke", done)
			}
			if outcome.err != nil {
				t.Fatal(outcome.err)
			}
			if calls := b.requests()[len(seen):]; len(calls) != 0 {
				t.Fatalf("the service received %d request(s), the first with the granted value: %t; want none once the revoke that held the grant's row committed",
					len(calls), calls[0].Header.Get("Authorization") == "Bearer "+value)
			}
			if outcome.answer.StatusCode != http.StatusProxyAuthRequired || outcome.answer.Header.Get(codeHeader) != codeGrantNotLive || outcome.answer.Header.Get(forwardedHeader) != "false" {
				t.Fatalf("the call answered %d %q with %s %q; want 407 %s with %s false",
					outcome.answer.StatusCode, outcome.answer.Header.Get(codeHeader), forwardedHeader, outcome.answer.Header.Get(forwardedHeader), codeGrantNotLive, forwardedHeader)
			}
		})
	}
}
