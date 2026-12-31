package main

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestAnEdgeSocketClosesOnTheNextCheckAfterItsLastEffectiveProjectIsRemoved(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Now().Truncate(time.Millisecond))
	rig := newRelaySocketRig(t, withCheckEvery(relaySocketCheckDefault))
	cipher := startMailCipher(t, clk.Now)
	verifier := cipher.tokens.verifier.Load()
	rig.sockets.brokers.verifier.Store(verifier)
	rig.sockets.now = clk.Now
	const session = "ses_mail_edge_removed"
	token := cipher.mintFor(t, rig.caller.JKT(), mailPerson, oauthwire.Claims{
		Session: session, Person: mailPerson, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{relaySocketProject},
	})
	signed := rig.caller.Signed(t, http.MethodGet, listenerBrokerOrigin+relaySocketPath(session), token)
	before, _, err := verifier.LiveUntil(t.Context(), signed)
	if err != nil || !slices.Equal(before.Projects, []string{relaySocketProject}) {
		t.Fatalf("the member's initial token = %+v, %v; want PRIV before the removal", before, err)
	}
	client := rig.openWith(t, session, token)
	cipher.removeMember()
	asked := cipher.dispatch.ProjectCalls()
	clk.Advance(time.Minute - relaySocketCheckDefault)
	code, reason := client.closeCode(relaySocketCheckDefault + relaySocketCheckDefault/2)
	if code != relaySocketCloseRefused || reason != relaySocketReasonRefused {
		t.Fatalf("the removed member's socket closed %d %q; want %d %q at its first check", code, reason, relaySocketCloseRefused, relaySocketReasonRefused)
	}
	if cipher.dispatch.ProjectCalls() == asked {
		t.Fatal("the socket closed without asking Dispatch about the member's project")
	}
	after, expires, err := verifier.LiveUntil(t.Context(), signed)
	if err != nil || len(after.Projects) != 0 || before.Principal() != after.Principal() || !expires.After(clk.Now()) {
		t.Fatalf("the removed member's live token = caller %+v until %s, %v; want its original principal, no projects and a later expiry", after, expires, err)
	}
}
