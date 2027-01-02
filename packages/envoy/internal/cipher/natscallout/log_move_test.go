//go:build unix

package natscallout

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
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
	const events = topology.CIEventsStream
	eventsState := []string{"$JS.API.STREAM.INFO." + events, "$JS.API.CONSUMER.INFO." + events + "." + topology.ClickHouseCIDurable}
	for _, call := range eventsState {
		require.True(t, may(call), "the login can't tell without %s whether the events of CI are read", call)
	}
	for _, call := range []string{read + events, "$JS.API.STREAM.UPDATE." + events, create + events, pull + events + ".own", "$JS.API.CONSUMER.LIST." + events} {
		require.False(t, may(call), "%s on the servers that the log leaves", call)
	}
	for _, call := range []string{pull + bus.Stream + "." + bus.DispatchCIDurable, remove + bus.Stream + "." + bus.DispatchCIDurable, "$JS.API.STREAM.UPDATE.KV_envoy_role_leases", "notifications.agent.ses_a", "$JS.API.STREAM.NAMES"} {
		require.False(t, may(call), "%s on the servers that the log leaves", call)
	}
	for _, user := range natslayout.LogMoveUsers()[1:] {
		_, _, placed = asked(natslayout.Layout{}, user)
		require.False(t, placed, "%s on servers with no step", user)
	}

	const list = "$JS.API.CONSUMER.LIST."
	require.True(t, may(list+bus.Stream), "the login moves no log without the readers of the servers that it leaves")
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
			require.True(t, may(create+stream) && may(pull+stream+".own") && may(remove+stream+".own"), "%s compares no message of %s", user, stream)
			require.False(t, may(list+stream), "%s lists the readers of %s", user, stream)
		}
		for _, call := range eventsState {
			require.False(t, may(call), "%s asks for the events of CI, which don't move: %s", user, call)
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
		require.True(t, may(create+reader) && may(reset+reader), "the login can't bring the reader %s along", durable)
		require.False(t, may(pull+reader) || may(remove+reader), "the login pulls for the reader %s, or deletes it", durable)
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

// Each login of an account hears what comes to the addresses that its own grant names. The answers to the move hold
// every message of the log and the names of the private projects, so they come to an address that no other grant names.
func TestNoOtherLoginHearsTheAnswersOfTheLoginThatMovesTheLog(t *testing.T) {
	t.Parallel()
	const answers = natsgrant.LogMoveInbox + ".>"
	hears := func(grant natsgrant.Permissions) bool {
		return len(grant.Subscribe) == 0 || slices.ContainsFunc(grant.Subscribe, func(entry string) bool { return natsgrant.SubjectsOverlap(strings.Fields(entry)[0], answers) })
	}
	layouts, err := stepLayouts()
	require.NoError(t, err)
	native := layouts[natslayout.StepNative]
	movers := 0
	for _, layout := range []natslayout.Layout{{}, native} {
		for _, user := range natslayout.LogMoveUsers() {
			if grant, placed := layout.LogMove(user); placed {
				require.Equal(t, []string{answers}, grant.Subscribe, "%s at %q", user, layout.Step)
				movers++
			}
		}
	}
	require.Equal(t, len(natslayout.LogMoveUsers()), movers)
	for _, admitted := range everyAdmittedGrant(t) {
		if !strings.HasPrefix(admitted.name, string(config.NATSLogMove)+" ") {
			require.False(t, hears(admitted.grant), "%s hears the answers to the move", admitted.name)
		}
	}
	grants, err := natsgrant.Grants("ses_a", []string{"example-machine"}, []string{"EXAMPLE"}, natslayout.StoreAccountWords(), natslayout.AccountWord(natslayout.JetStreamAccount), "system:serviceaccount:example:daemon")
	require.NoError(t, err)
	for name, grant := range grants {
		require.Equal(t, strings.HasPrefix(name, "LogMove"), hears(grant), name)
	}
	placed := 0
	for _, kind := range config.NATSServiceKinds() {
		if kind == config.NATSLogMove || kind == config.NATSOperator {
			continue
		}
		entry := config.NATSService{Kind: kind, MachineID: "example-machine", AllProjects: true}
		for _, user := range entry.Users() {
			if decision, in := serviceDecision(entry, user, serviceGrant(entry), native); in {
				require.False(t, hears(decision.Grant), "%s hears the answers to the move as %s on the new servers", kind, user)
				placed++
			}
		}
	}
	require.Positive(t, placed)
	for _, phase := range operatorPhases {
		operators := []string{natscred.ServiceUser}
		for _, store := range native.StoreAccounts() {
			operators = append(operators, natslayout.OperatorUser(store.Name))
		}
		for _, user := range operators {
			operator, admitted, err := operatorDecision(operatorEntry, user, native, phase)
			require.NoError(t, err)
			require.True(t, admitted, "%s while the hold is %s", user, phase)
			require.False(t, hears(operator.Grant), "the operator %s hears the answers to the move while the hold is %s", user, phase)
		}
	}
}
