//go:build unix

package natscallout

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestTheLoginThatMovesTheLogReachesTheMovedStoresAlone(t *testing.T) {
	t.Parallel()
	entry := config.NATSService{Kind: config.NATSLogMove, Account: inCluster(listenerAccount), AllProjects: true}
	inventory := fixtureInventory(t)
	layouts, err := stepLayouts()
	require.NoError(t, err)
	asked := func(layout natslayout.Layout, user string) (may func(subject string) bool, decision Decision, placed bool) {
		decision, placed = serviceDecision(entry, user, serviceGrant(entry), layout)
		grant := issued(inventory, decision)
		return func(subject string) bool { return admits(grant, subject) }, decision, placed
	}
	const read, pull, remove, create, reset = "$JS.API.STREAM.MSG.GET.", "$JS.API.CONSUMER.MSG.NEXT.", "$JS.API.CONSUMER.DELETE.", "$JS.API.CONSUMER.CREATE.", "$JS.API.CONSUMER.RESET."
	stores := natslayout.LogMoveStores()

	may, decision, placed := asked(natslayout.Layout{}, natscred.ServiceUser)
	require.True(t, placed)
	require.Empty(t, decision.Account)
	for _, streams := range stores {
		for _, stream := range streams {
			for _, call := range []string{"$JS.API.STREAM.INFO." + stream, "$JS.API.STREAM.UPDATE." + stream, read + stream, create + stream, pull + stream + ".own", remove + stream + ".own"} {
				require.True(t, may(call), "the login moves no log without %s on the servers that it leaves", call)
			}
			for _, call := range []string{"$JS.API.STREAM.CREATE." + stream, "$JS.API.STREAM.DELETE." + stream, "$JS.API.STREAM.PURGE." + stream, create + stream + ".own", reset + stream + ".own"} {
				require.False(t, may(call), "%s on the servers that the log leaves", call)
			}
		}
	}
	require.False(t, decision.Drawn)
	for _, call := range []string{pull + bus.Stream + "." + bus.DispatchCIDurable, remove + bus.Stream + "." + bus.DispatchCIDurable, "$JS.API.STREAM.UPDATE.KV_envoy_role_leases", "notifications.agent.ses_a", "$JS.API.STREAM.NAMES"} {
		require.False(t, may(call), "%s on the servers that the log leaves", call)
	}
	for _, user := range natslayout.LogMoveUsers()[1:] {
		_, _, placed = asked(natslayout.Layout{}, user)
		require.False(t, placed, "%s on servers with no step", user)
	}

	native := layouts[natslayout.StepNative]
	for account, streams := range stores {
		user := natslayout.OperatorUser(account)
		may, decision, placed = asked(native, user)
		require.True(t, placed, user)
		require.Equal(t, account, decision.Account)
		for _, stream := range streams {
			for _, call := range []string{"$JS.API.STREAM.CREATE." + stream, "$JS.API.STREAM.UPDATE." + stream, "$JS.API.STREAM.DELETE." + stream, "$JS.API.STREAM.PURGE." + stream, read + stream} {
				require.True(t, may(call), "%s moves no store without %s", user, call)
			}
		}
		for other, held := range stores {
			for _, stream := range held {
				if other != account {
					require.False(t, may("$JS.API.STREAM.INFO."+stream), "%s asks for %s, which %s holds", user, stream, other)
				}
			}
		}
		operator, admitted, err := operatorDecision(operatorEntry, user, native, natsgrant.OperatorPhaseReleased)
		require.NoError(t, err)
		require.True(t, admitted)
		for _, stream := range streams {
			require.False(t, admits(operator.Grant, "$JS.API.STREAM.PURGE."+stream), "the operator of %s purges %s", account, stream)
		}
	}
	may, _, _ = asked(native, natslayout.OperatorUser(natslayout.JetStreamAccount))
	for _, durable := range []string{bus.DispatchCIDurable, "legion-go-INFRA-dispatch", bus.ClickHouseDurable} {
		reader := bus.Stream + "." + durable
		require.True(t, may(create+reader) && may(reset+reader) && may(remove+reader), "the login can't bring the reader %s along", durable)
		require.False(t, may(pull+reader), "the login pulls for the reader %s", durable)
	}
	for _, user := range []string{natscred.ServiceUser, natslayout.OperatorUser(natslayout.MailboxesAccount)} {
		_, _, placed = asked(native, user)
		require.False(t, placed, "%s on the new servers", user)
	}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		for _, user := range natslayout.LogMoveUsers() {
			_, _, placed = asked(layouts[step], user)
			require.False(t, placed, "%s at %s", user, step)
		}
	}
}
