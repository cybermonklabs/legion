package bus

import (
	"testing"

	"github.com/nats-io/nats.go"
)

func TestFirstSubject(t *testing.T) {
	t.Parallel()
	const (
		agent     = "notifications.agent.ses_c"
		event     = "notifications.dispatch.issue.PRIV.PRIV-1.updated"
		handedOn  = agent + ":handover:evt-1"
		ownFormer = "notifications.agent.ses_a"
	)
	for _, row := range []struct {
		name, subject string
		header        nats.Header
		first         string
		known         bool
	}{
		{"ordinary mail", agent, nil, agent, true},
		{"ordinary mail with an id", agent, nats.Header{"Nats-Msg-Id": {"evt-1"}}, agent, true},
		{"ordinary mail whose sender's own key holds the mark", agent, nats.Header{"Nats-Msg-Id": {"envoy.caller.agent.ses_c.job:handover:42:" + agent}}, agent, true},
		{"a forward that names its first name", agent, nats.Header{"Envoy-Origin-Subject": {event}}, event, true},
		{"handed over with its first name", agent, nats.Header{"Nats-Msg-Id": {handedOn}, "Envoy-Origin-Subject": {event}}, event, true},
		{"handed over with the name of the agent before", agent, nats.Header{"Nats-Msg-Id": {handedOn}, "Envoy-Origin-Subject": {ownFormer}}, ownFormer, true},
		{"handed over with its present name", agent, nats.Header{"Nats-Msg-Id": {handedOn}, "Envoy-Origin-Subject": {agent}}, agent, true},
		{"handed over without a first name", agent, nats.Header{"Nats-Msg-Id": {handedOn}}, "", false},
		{"handed over with a wildcard for a first name", agent, nats.Header{"Nats-Msg-Id": {handedOn}, "Envoy-Origin-Subject": {"notifications.>"}}, "", false},
		{"not handed over, with a wildcard for a first name", agent, nats.Header{"Envoy-Origin-Subject": {"notifications.>"}}, agent, true},
		{"a sender's mark on a subject of its own", "notifications.team.alpha", nats.Header{"Nats-Msg-Id": {handedOn}}, "notifications.team.alpha", true},
		{"a sender's header on a subject of its own", "notifications.team.alpha", nats.Header{"Envoy-Origin-Subject": {event}}, "notifications.team.alpha", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if first, known := FirstSubject(row.subject, row.header); first != row.first || known != row.known {
				t.Errorf("FirstSubject(%s, %v) = %q, %v; want %q, %v", row.subject, row.header, first, known, row.first, row.known)
			}
		})
	}
}
