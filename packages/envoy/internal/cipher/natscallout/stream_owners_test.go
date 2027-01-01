//go:build unix

package natscallout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func serviceAnswers(t *testing.T) map[string]natsgrant.Permissions {
	t.Helper()
	answers := map[string][]natsgrant.Permissions{}
	for _, kind := range config.NATSServiceKinds() {
		if kind != config.NATSOperator {
			answers[string(kind)] = admittedServiceGrants(t, kind, nil)
			continue
		}
		for _, phase := range operatorPhases {
			answers[string(kind)+"("+string(phase)+")"] = admittedServiceGrants(t, kind, []natsgrant.OperatorPhase{phase})
		}
	}
	answers["session"] = []natsgrant.Permissions{sessionAnswer(t, newSession(t, "ses_a", time.Hour))}
	answers["clickhouse"] = []natsgrant.Permissions{natsgrant.ClickHouse()}
	grants := map[string]natsgrant.Permissions{}
	for name, answer := range answers {
		require.Len(t, answer, 1, "the service admits %s with %d grants, want 1", name, len(answer))
		grants[name] = answer[0]
	}
	return grants
}

func TestOnlyTheStreamOwnersTheServiceAdmitsMayCreateUpdateOrRestoreAStream(t *testing.T) {
	t.Parallel()
	held := string(config.NATSOperator) + "(" + string(natsgrant.OperatorPhaseHeld) + ")"
	owners := map[string]bool{
		string(config.NATSDispatch):         true,
		string(config.NATSDispatchListener): true,
		string(config.NATSListener):         true,
		string(config.NATSWebhookListener):  true,
		string(config.NATSTopology):         true,
		held:                                true,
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

func TestTheServiceAdmitsNoClientThatMaySubscribeTheCILane(t *testing.T) {
	t.Parallel()
	const lane = "notifications.ci.>"
	for name, grant := range serviceAnswers(t) {
		require.Empty(t, testnats.LaneSubscriptions(grant.Subscribe, grant.SubscribeDeny, lane), "the service admits %s with a grant that may subscribe a subject of %s", name, lane)
	}
}
