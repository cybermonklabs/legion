package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/privatebucket"
)

// A send names the project it is a message of (the send route's project). A name that is no
// project key (contracts.ProjectKeyPattern) names no project at all, so the route refuses it
// rather than read it as a public project: otherwise a closing or private project's message sent
// under another spelling of its key ("priv", "Priv", the private form "private.PRIV") is stored
// in the public form and reaches a session that does not see the project.
func TestASendNamingNoProjectKeyIsRefused(t *testing.T) {
	t.Parallel()
	const (
		member   = "send-member@example.com"
		outsider = "send-outsider@example.com"
		sender   = "ses_send_key_sender"
		target   = "ses_send_key_target"
	)
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	revision := rig.putValue(t, privatebucket.NewProject(gatePrivate, nil, []string{member}))
	rig.startView(t)
	rig.awaitApplied(t, revision)
	senderToken := rig.token(sender, member, gatePrivate)
	rig.startSession(t, rig.token(target, outsider, gatePublic), target)
	for _, name := range []string{"priv", "Priv", "private.PRIV"} {
		before := rig.lastSeq(t)
		message := "a send of PRIV's words naming project " + name
		answer := rig.post(t, senderToken, "/v1/messages/send", sendFields(sender, target, message, name))
		if answer.Code/100 == 2 {
			t.Errorf("a send naming project %q, which is no project key, was answered %d (%s), want a refusal",
				name, answer.Code, strings.TrimSpace(answer.Body.String()))
		}
		for _, stored := range rig.storedSince(t, before) {
			if stored.item.Payload == message || stored.item.PayloadSummary == message {
				t.Errorf("a send naming project %q was stored on %s", name, stored.subject)
			}
		}
	}
}
