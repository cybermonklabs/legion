package proxy

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"
)

// TestAHandoffWaitsAfterTheDialForARevokeOfItsGrant: a managed Pod's call while RevokeGrant
// revokes the grant the call is handled for, or the grant whose password opened the connection
// while the call is handled for another grant of the session. On a cold connection the revoke
// takes the grant's row while the proxy dials the origin; on a warm one, before the call. Either
// way it is held inside its transaction, and the call must wait behind it once the transport holds
// the connection to the origin. A revoke that commits sends nothing to the origin and answers 407
// GRANT_NOT_LIVE; one that rolls back lets the call reach the origin with the granted value. Each
// runs against an origin that speaks HTTP/1.1 and one that speaks HTTP/2.
func TestAHandoffWaitsAfterTheDialForARevokeOfItsGrant(t *testing.T) {
	type revokeRow struct {
		handled, warm, commit bool
	}
	var rows []revokeRow
	for _, handled := range []bool{false, true} {
		for _, commit := range []bool{true, false} {
			rows = append(rows, revokeRow{handled: handled, commit: commit})
		}
	}
	rows = append(rows, revokeRow{warm: true, commit: true}, revokeRow{warm: true})
	for _, protocol := range []string{"http/1.1", "h2"} {
		for _, row := range rows {
			t.Run(fmt.Sprintf("%s origin, handled by another grant %t, warm %t, revoke commits %t", protocol, row.handled, row.warm, row.commit), func(t *testing.T) {
				b := newHandoffBroker(t, &handoffGrants{managed: true}, protocol)
				presented, password, held := b.grantOf(t, heldName)
				value := heldRealValue
				if row.handled {
					_, _, held = b.grantOf(t, fencedOtherName)
					value = fencedOtherValue
				}
				client := clientWithProxyProof(t, b.rig, listenForProxyProof(t, b.rig), password, fixturePodProof)
				sentBefore := 0
				if row.warm {
					warm, _ := b.get(client, handoffTarget, "Authorization", "Bearer "+held)
					if calls, _ := b.sent(value); warm.StatusCode != http.StatusOK || len(calls) != 1 || !calls[0].carried {
						t.Fatalf("the warm-up answered %d and reached the origin with %+v; want it carried once with the granted value", warm.StatusCode, calls)
					}
					sentBefore = 1
				}
				outcome := b.pastAWriter(t, client, held, row.warm, func() (uint32, func()) { return b.revokeInside(t, presented, row.commit) })
				status, code := http.StatusOK, ""
				if row.commit {
					status, code = http.StatusProxyAuthRequired, codeGrantNotLive
				}
				b.requireHandoff(t, outcome, sentBefore, protocol, value, status, code)
			})
		}
	}
}

// TestAHandoffChecksAgainAfterItWaitsForABenignWriter: a call handled for one grant of the
// session on a connection another grant opened, whose handoff waits after the dial behind a writer
// that took the row of the grant that sorts second and changes nothing, while the call's authority
// ends elsewhere: RevokeGrant revokes the grant that sorts first, which the wait checked before it
// reached the writer's, and commits; the managed Pod is replaced; or the legacy owner's hard end
// passes. Once the writer rolls back, the call must send nothing to the origin.
func TestAHandoffChecksAgainAfterItWaitsForABenignWriter(t *testing.T) {
	for _, row := range []struct {
		name   string
		legacy bool
		status int
		code   string
	}{
		{"a revoke of the grant checked before the wait", false, http.StatusProxyAuthRequired, codeGrantNotLive},
		{"the managed Pod replaced during the wait", false, http.StatusForbidden, "MANAGED_POD_UNVERIFIED"},
		{"the legacy owner's hard end during the wait", true, http.StatusProxyAuthRequired, codeGrantNotLive},
	} {
		t.Run(row.name, func(t *testing.T) {
			grants := &handoffGrants{managed: !row.legacy}
			b := newHandoffBroker(t, grants, "h2")
			if row.legacy {
				grants.until = b.clock.Now().Add(time.Second)
			}
			presented, password, _ := b.grantOf(t, heldName)
			handled, _, held := b.grantOf(t, fencedOtherName)
			ids := []string{presented, handled}
			slices.Sort(ids)
			client := clientWithProxyProof(t, b.rig, listenForProxyProof(t, b.rig), password, fixturePodProof)
			end := func() {
				switch {
				case row.legacy:
					b.clock.Advance(time.Second)
				case row.status == http.StatusForbidden:
					grants.replaced.Store(true)
				default:
					if err := b.grants.RevokeGrant(t.Context(), ids[0], b.enrollmentID, nil); err != nil {
						t.Fatalf("revoke the grant that sorts first: %v", err)
					}
				}
			}
			outcome := b.pastAWriter(t, client, held, false, func() (uint32, func()) { return b.benignWriter(t, ids[1], end) })
			b.requireHandoff(t, outcome, 0, "h2", fencedOtherValue, row.status, row.code)
			again := <-b.callInBackground(client, http.MethodGet, handoffTarget, "", "Authorization", "Bearer "+held)
			if calls, _ := b.sent(fencedOtherValue); again.err != nil || again.answer.StatusCode == http.StatusOK || len(calls) != 0 {
				t.Fatalf("a second call after the call's authority ended answered %s and the origin was sent %d request(s); want it refused with nothing sent", outcomeOf(again), len(calls))
			}
		})
	}
}
