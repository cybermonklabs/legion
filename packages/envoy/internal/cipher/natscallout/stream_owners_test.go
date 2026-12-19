//go:build unix

package natscallout

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// serviceAnswers are the grants the auth service answers each client it admits with, by client:
// each kind config declares (declaredValues) through serviceGrant, scopeGrant and guard
// (admittedServiceGrants), the operator once for each phase natsgrant declares, under
// "operator(<phase>)", a session's token (decideSession answers with natsgrant.Session) and
// ClickHouse's JWT (decideClickHouse answers with natsgrant.ClickHouse). A kind config gains is
// walked as soon as it is declared, and each client is answered with exactly one grant, or the
// walk fails, since a walk that read no grant proves nothing.
func serviceAnswers(t *testing.T) map[string]natsgrant.Permissions {
	t.Helper()
	answers := map[string][]natsgrant.Permissions{}
	for _, kind := range declaredValues[config.NATSServiceKind](t, kindConversion) {
		if kind != config.NATSOperator {
			answers[string(kind)] = admittedServiceGrants(kind, nil)
			continue
		}
		for _, phase := range declaredValues[natsgrant.OperatorPhase](t, noConversion) {
			answers[string(kind)+"("+string(phase)+")"] = admittedServiceGrants(kind, []natsgrant.OperatorPhase{phase})
		}
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	answers["session"] = []natsgrant.Permissions{session}
	answers["clickhouse"] = []natsgrant.Permissions{natsgrant.ClickHouse()}
	grants := map[string]natsgrant.Permissions{}
	for name, answer := range answers {
		require.Len(t, answer, 1, "the service admits %s with %d grants, want 1", name, len(answer))
		grants[name] = answer[0]
	}
	return grants
}

// The auth service answers a client with a grant that may create, update or restore a stream
// (testnats.StreamConfigurations) only where the client owns a stream: an entry of kind dispatch,
// listener or webhook-listener, the users of the listeners that own the notification stream and
// raise the buckets they open, the listener beside envoy-dispatch among them; topology, the
// provisioning Job that makes the stores topology declares; and the operator in the held phase
// alone. Every other client the service admits (serviceAnswers) is answered with none, so none of
// those clients can give a stream a republish onto the CI lane.
func TestOnlyTheStreamOwnersTheServiceAdmitsMayCreateUpdateOrRestoreAStream(t *testing.T) {
	t.Parallel()
	held := string(config.NATSOperator) + "(" + string(natsgrant.OperatorPhaseHeld) + ")"
	owners := map[string]bool{
		string(config.NATSDispatch):        true,
		string(config.NATSListener):        true,
		string(config.NATSWebhookListener): true,
		string(config.NATSTopology):        true,
		held:                               true,
	}
	answers := serviceAnswers(t)
	for name := range owners {
		require.Contains(t, answers, name, "the walk reads no answer to %s", name)
	}
	for name, grant := range answers {
		found := testnats.StreamConfigurations(grant.Publish, grant.PublishDeny)
		if owners[name] {
			require.NotEmpty(t, found, "the service admits %s, a stream's owner, with no create, update or restore of a stream: drop it from the owners", name)
			continue
		}
		require.Empty(t, found, "the service admits %s with a create, update or restore of a stream, so it can give one a republish onto the CI lane", name)
	}
}

// The auth service admits no client (serviceAnswers) with a grant that may subscribe any subject
// of the CI lane (testnats.LaneSubscriptions over notifications.ci.>, less the grant's subscribe
// deny). nats-server delivers a push consumer's messages only while a client subscribes its deliver
// subject itself, so no client can give a consumer aimed at the lane a subscriber. The control is
// the reader: notifications.> in a queue group counts, and so does it beside a deny of one
// repository's lane subjects alone; beside a deny of notifications.ci.> it does not.
func TestTheServiceAdmitsNoClientThatMaySubscribeTheCILane(t *testing.T) {
	t.Parallel()
	const lane = "notifications.ci.>"
	require.Equal(t, []string{"notifications.> group"}, testnats.LaneSubscriptions([]string{"notifications.> group", "_INBOX.>"}, nil, lane))
	require.Equal(t, []string{"notifications.>"}, testnats.LaneSubscriptions([]string{"notifications.>"}, []string{"notifications.ci.octo-org.>"}, lane))
	require.Empty(t, testnats.LaneSubscriptions([]string{"notifications.>"}, []string{"notifications.ci.>"}, lane))
	for name, grant := range serviceAnswers(t) {
		require.Empty(t, testnats.LaneSubscriptions(grant.Subscribe, grant.SubscribeDeny, lane), "the service admits %s with a grant that may subscribe a subject of %s", name, lane)
	}
}
