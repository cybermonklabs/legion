package contracts

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestASessionsOwnSendIsTheEnvelopeThatTheListenerBuilds(t *testing.T) {
	t.Parallel()
	const session, target = "ses_sender", "ses_target"
	names := native.SessionSendNames{ID: "0123456789abcdef0123456789abcdef", At: NowMillis()}
	expires := names.At + 60_000
	sender := native.SessionSender{
		Session: session, Machine: "devbox-1", Cwd: "/work", Title: "Implementer", Roles: []string{"reviewer"},
		Rights: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, OnBehalfOf: "person:alex@example.com", Member: native.TokenMemberFull},
	}
	for name, said := range map[string]native.SessionSendText{
		"one line":      {Text: "hello"},
		"several lines": {Text: "\n  hello\nthere <b>", ExpectsReply: "false"},
		"everything":    {Text: "hello?", InReplyTo: "ev-1", Supersedes: "ev-0", Urgency: "high", ExpectsReply: "required", ExpiresAt: &expires},
	} {
		send, err := native.AgentSend(sender, native.AgentSendTarget{Session: target}, said, names)
		require.NoError(t, err, name)
		stored := MessageEnvelope(Message{
			SourceSession: session, Text: said.Text, InReplyTo: said.InReplyTo, Supersedes: said.Supersedes, Urgency: said.Urgency, ExpiresAt: said.ExpiresAt,
			ExpectsReply: map[string]ExpectsReply{"": ExpectsReplyUnset, "false": ExpectsReplyNone, "required": ExpectsReplyRequired}[said.ExpectsReply],
		}, AgentSubject("INFRA", target), AgentSendDedupeKey(target, names.ID))
		stored.EventID, stored.SourceEventID, stored.TraceID, stored.IssuedAt = names.ID, names.ID, names.ID, names.At
		stored.Sender = &EnvelopeSender{SessionID: session, Machine: sender.Machine, Cwd: sender.Cwd, Title: sender.Title, Roles: sender.Roles}
		want, err := json.Marshal(stored)
		require.NoError(t, err, name)
		require.JSONEq(t, string(want), string(send.Body), name)
	}
}
