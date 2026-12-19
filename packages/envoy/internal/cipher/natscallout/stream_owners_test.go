//go:build unix

package natscallout

import (
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

// streamConfigurations is each publish entry of grant that admits the create, the update or the
// restore of a stream, as natsgrant's test of its own table reads it: an entry that collides
// (nats-server's SubjectsCollide) with one of those calls on any stream, and that no deny entry of
// grant covers whole. Each call carries a configuration of the caller's choosing, and the server
// acts on a republish in it with no client, whatever the caller's publish deny.
func streamConfigurations(grant natsgrant.Permissions) []string {
	var found []string
	for _, entry := range grant.Publish {
		configures := slices.ContainsFunc([]string{"CREATE", "UPDATE", "RESTORE"}, func(call string) bool {
			return natsserver.SubjectsCollide(entry, "$JS.API.STREAM."+call+".*")
		})
		denied := slices.ContainsFunc(grant.PublishDeny, func(deny string) bool { return bus.SubjectContains(deny, entry) })
		if configures && !denied {
			found = append(found, entry)
		}
	}
	return found
}

// subscribesTheCILane reports whether grant admits a subscription to subject, a literal subject of
// the CI lane, as nats-server reads a subscribe allow and deny list: an allow entry (its subject
// before any queue group) that matches it, and no deny entry that matches it.
func subscribesTheCILane(grant natsgrant.Permissions, subject string) bool {
	matches := func(entries []string) bool {
		return slices.ContainsFunc(entries, func(entry string) bool {
			fields := strings.Fields(entry)
			return len(fields) > 0 && bus.SubjectContains(fields[0], subject)
		})
	}
	return matches(grant.Subscribe) && !matches(grant.SubscribeDeny)
}

// The auth service answers a client with a grant that may create, update or restore a stream only
// where the client owns a stream: an entry of kind dispatch, listener or webhook-listener, the
// users of the listeners that own the notification stream and raise the buckets they open, the
// listener beside envoy-dispatch among them; topology, the provisioning Job that makes the stores
// topology declares; and the operator in the held phase alone. Every other kind config declares
// (declaredValues), the operator's other phases, a session's token and ClickHouse's JWT are
// answered with none, so none of those clients can give a stream a republish onto the CI lane. Each
// answer is the service's own: serviceGrant, scopeGrant and guard (admittedServiceGrants), with
// natsgrant.Operator of each phase natsgrant declares, natsgrant.Session and natsgrant.ClickHouse
// (decideSession, decideClickHouse). A kind config gains is walked as soon as it is declared, and
// one the service would refuse fails here, since a walk that read no grant proves nothing.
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
	kinds := declaredValues[config.NATSServiceKind](t, kindConversion)
	phases := declaredValues[natsgrant.OperatorPhase](t, noConversion)
	answers := map[string][]natsgrant.Permissions{}
	for _, kind := range kinds {
		if kind != config.NATSOperator {
			answers[string(kind)] = admittedServiceGrants(kind, nil)
			continue
		}
		for _, phase := range phases {
			answers[string(kind)+"("+string(phase)+")"] = admittedServiceGrants(kind, []natsgrant.OperatorPhase{phase})
		}
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	answers["session"] = []natsgrant.Permissions{session}
	answers["clickhouse"] = []natsgrant.Permissions{natsgrant.ClickHouse()}
	for name := range owners {
		require.Contains(t, answers, name, "the walk reads no answer to %s", name)
	}
	for name, grants := range answers {
		require.Len(t, grants, 1, "the service admits %s with %d grants, want 1", name, len(grants))
		found := streamConfigurations(grants[0])
		if owners[name] {
			require.NotEmpty(t, found, "the service admits %s, a stream's owner, with no create, update or restore of a stream: drop it from the owners", name)
			continue
		}
		require.Empty(t, found, "the service admits %s with a create, update or restore of a stream, so it can give one a republish onto the CI lane", name)
	}
}

// The auth service admits no client with a grant that may subscribe a subject of the CI lane:
// every kind config declares, the operator in each phase, a session's token and ClickHouse's JWT,
// each answered as admittedServiceGrants, decideSession and decideClickHouse answer it. nats-server
// delivers a push consumer's messages only while a client subscribes its deliver subject itself,
// so no client can give a consumer aimed at the lane a subscriber. The control is the reader: a
// grant subscribing notifications.> reads as subscribing the lane, and one beside it that denies
// notifications.ci.> does not.
func TestTheServiceAdmitsNoClientThatMaySubscribeTheCILane(t *testing.T) {
	t.Parallel()
	const lane = "notifications.ci.octo-org.octo-repo.check_run"
	require.True(t, subscribesTheCILane(natsgrant.Permissions{Subscribe: []string{"notifications.> group"}}, lane))
	require.False(t, subscribesTheCILane(natsgrant.Permissions{Subscribe: []string{"notifications.>"}, SubscribeDeny: []string{"notifications.ci.>"}}, lane))
	answers := map[string][]natsgrant.Permissions{}
	for _, kind := range declaredValues[config.NATSServiceKind](t, kindConversion) {
		answers[string(kind)] = admittedServiceGrants(kind, declaredValues[natsgrant.OperatorPhase](t, noConversion))
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	answers["session"] = []natsgrant.Permissions{session}
	answers["clickhouse"] = []natsgrant.Permissions{natsgrant.ClickHouse()}
	for name, grants := range answers {
		require.NotEmpty(t, grants, "the service admits %s with no grant, so the walk reads nothing of it", name)
		for _, grant := range grants {
			require.False(t, subscribesTheCILane(grant, lane), "the service admits %s with a grant that may subscribe %s", name, lane)
		}
	}
}
