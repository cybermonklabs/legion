package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func TestAnEdgeSocketClosesOnTheNextCheckAfterItsLastEffectiveProjectIsRemoved(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session, token = "ses_mail_edge_removed", "mail-edge-removed"
	answer := relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject)
	answer.IssuedProjects = []string{relaySocketProject}
	answer.ProjectsCheckedAt = rig.clock.now().UnixMilli()
	rig.broker.Says(token, answer)
	client := rig.openWith(t, session, token)
	before, err := ciphertoken.SessionCaller(answer)
	if err != nil {
		t.Fatal(err)
	}
	answer.Projects = []string{}
	after, err := ciphertoken.SessionCaller(answer)
	if err != nil || before.Principal() != after.Principal() {
		t.Fatalf("removal changed the token's identity: %q to %q, %v", before.Principal(), after.Principal(), err)
	}
	rig.broker.Says(token, answer)
	rig.clock.advance(oauthwire.MaxValidFor + time.Second)
	code, reason := client.closeCode(listenerWaitBound(t))
	if code != relaySocketCloseRefused || reason != relaySocketReasonRefused {
		t.Fatalf("shortened projects closed %d %q; want %d %q", code, reason, relaySocketCloseRefused, relaySocketReasonRefused)
	}
}
