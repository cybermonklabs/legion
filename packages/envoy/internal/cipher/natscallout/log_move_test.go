//go:build unix

package natscallout

import (
	"maps"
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

var loginsOfTheMove = []config.NATSServiceKind{config.NATSLogMove, config.NATSLogStores}

func loginOfTheMove(t *testing.T, kind config.NATSServiceKind, user string, layout natslayout.Layout) (natsgrant.Permissions, Decision, bool) {
	entry := config.NATSService{Kind: kind, Account: inCluster(listenerAccount), AllProjects: true}
	decision, placed := serviceDecision(entry, user, serviceGrant(entry), layout)
	return issued(fixtureInventory(t), decision), decision, placed
}

// The command that moves the log reads the stores and asks for each change. The service changes them and reads no
// message. Each of the two may make the calls named here, for the stores that move, and no others.
func TestEachLoginOfTheLogsMoveMakesItsOwnCallsAlone(t *testing.T) {
	t.Parallel()
	const api, store = "$JS.API.", "<store>"
	readers := []string{"log-stores-compare-1", "log-stores-compare-2", "log-stores-compare-3", bus.DispatchCIDurable, "legion-go-INFRA-dispatch"}
	each := func(call string, names []string) (calls []string) {
		for _, name := range names {
			calls = append(calls, strings.ReplaceAll(call, "<reader>", name))
		}
		return calls
	}
	const (
		next, makes     = api + "CONSUMER.MSG.NEXT.<store>.<reader>", api + "CONSUMER.CREATE.<store>.<reader>"
		filtered, place = api + "CONSUMER.CREATE.<store>.<reader>.notifications.ci", api + "CONSUMER.RESET.<store>.<reader>"
		removes         = api + "CONSUMER.DELETE.<store>.<reader>"
		asks            = "envoy.log_stores.v1.<store>.hold"
	)
	state := []string{api + "STREAM.INFO.<store>", api + "CONSUMER.LIST.<store>"}
	may := map[config.NATSServiceKind]map[natslayout.Step][]string{
		config.NATSLogMove: {
			natslayout.StepNone:   slices.Concat(state, []string{api + "STREAM.MSG.GET.<store>"}, each(next, readers[:1])),
			natslayout.StepNative: slices.Concat(state, []string{api + "STREAM.MSG.GET.<store>", asks}, each(next, readers[:3])),
		},
		config.NATSLogStores: {
			natslayout.StepNone: slices.Concat(state, []string{api + "STREAM.UPDATE.<store>"}, each(makes, readers[:1]), each(removes, readers[:1])),
			natslayout.StepNative: slices.Concat(state, []string{api + "STREAM.CREATE.<store>", api + "STREAM.UPDATE.<store>", api + "STREAM.DELETE.<store>", api + "STREAM.PURGE.<store>"},
				each(makes, readers), each(filtered, readers), each(place, readers), each(removes, readers[:3])),
		},
	}
	calls := []string{asks, "$JS.ACK.<store>.log-stores-compare-1.1.1.1.1.1", api + "DIRECT.GET.<store>", api + "CONSUMER.NAMES.<store>", api + "CONSUMER.CREATE.<store>"}
	for _, call := range []string{"INFO", "CREATE", "UPDATE", "DELETE", "PURGE", "RESTORE", "SNAPSHOT", "MSG.GET", "MSG.DELETE", "LEADER.STEPDOWN", "PEER.REMOVE"} {
		calls = append(calls, api+"STREAM."+call+".<store>")
	}
	calls = append(calls, api+"CONSUMER.LIST.<store>")
	calls = slices.Concat(calls, each(filtered, readers))
	for _, call := range []string{"INFO", "CREATE", "DURABLE.CREATE", "DELETE", "RESET", "PAUSE", "UNPIN", "MSG.NEXT", "LEADER.STEPDOWN"} {
		calls = slices.Concat(calls, each(api+"CONSUMER."+call+".<store>.<reader>", readers))
	}
	for _, steps := range may {
		for _, named := range steps {
			for _, call := range named {
				require.Contains(t, calls, call)
			}
		}
	}

	layouts, err := stepLayouts()
	require.NoError(t, err)
	layouts = maps.Clone(layouts)
	layouts[natslayout.StepNone] = natslayout.Layout{}
	stores := natslayout.LogMoveStores()
	every := slices.Concat(slices.Collect(maps.Values(stores))...)
	require.Len(t, every, 15)
	held := func(step natslayout.Step, user string) (account string, streams []string) {
		if step == natslayout.StepNone && user == natscred.ServiceUser {
			return "", every
		}
		for account, streams := range stores {
			if step == natslayout.StepNative && user == natslayout.OperatorUser(account) {
				return account, streams
			}
		}
		return "", nil
	}
	users := append(natslayout.LogMoveUsers(), natslayout.OperatorUser(natslayout.MailboxesAccount))
	for _, kind := range loginsOfTheMove {
		signedIn := 0
		for step, layout := range layouts {
			for _, user := range users {
				account, own := held(step, user)
				grant, decision, placed := loginOfTheMove(t, kind, user, layout)
				require.Equal(t, len(own) > 0, placed, "%s as %s at %q", kind, user, step)
				if !placed {
					continue
				}
				signedIn++
				require.Equal(t, account, decision.Account)
				require.False(t, decision.Drawn)
				for _, stream := range append(slices.Clone(every), topology.CIEventsStream, "ENVOY_MAILBOXES", "KV_envoy_role_leases") {
					for _, call := range calls {
						want := slices.Contains(own, stream) && slices.Contains(may[kind][step], call)
						subject := strings.ReplaceAll(call, store, stream)
						if kind == config.NATSLogMove && step == natslayout.StepNone {
							want = want || subject == api+"STREAM.INFO.ENVOY_CI_EVENTS" || subject == api+"CONSUMER.INFO.ENVOY_CI_EVENTS."+topology.ClickHouseCIDurable
						}
						require.Equal(t, want, admits(grant, subject), "%s as %s at %q: %s", kind, user, step, subject)
					}
				}
				for _, subject := range []string{api + "INFO", api + "STREAM.NAMES", api + "STREAM.LIST", "notifications.agent.ses_a", "$KV.envoy_role_groups.group.small", "_INBOX.any", "_INBOX_envoy.listener.any", "_INBOX_envoy._log_stores.any", "_INBOX_envoy._role_lease.any", "envoy.log_stores.v1", "envoy.log_stores.v2." + own[0] + ".hold"} {
					require.False(t, admits(grant, subject), "%s as %s at %q: %s", kind, user, step, subject)
				}
				require.Equal(t, kind == config.NATSLogStores && step == natslayout.StepNative, admits(grant, "_INBOX_envoy._log_move.any.1"), "%s as %s at %q answers the command", kind, user, step)
			}
		}
		require.Equal(t, 1+len(stores), signedIn, kind)
	}
	grant, _, _ := loginOfTheMove(t, config.NATSLogMove, natscred.ServiceUser, natslayout.Layout{})
	require.True(t, admits(grant, api+"CONSUMER.INFO.ENVOY_CI_EVENTS."+topology.ClickHouseCIDurable), "the command can't tell whether the events of CI are read")
	for account, streams := range stores {
		operator, admitted, err := operatorDecision(operatorEntry, natslayout.OperatorUser(account), layouts[natslayout.StepNative], natsgrant.OperatorPhaseReleased)
		require.NoError(t, err)
		require.True(t, admitted)
		for _, stream := range streams {
			require.False(t, admits(operator.Grant, api+"STREAM.PURGE."+stream), "the operator of %s purges %s", account, stream)
		}
	}
}

// Each login of an account hears what comes to the addresses that its own grant names. The answers to the command hold
// every message of the log and the names of the private projects, and the service changes the stores for whoever can
// write a request. So one login alone hears each of the three subjects, and one alone writes the requests.
func TestNoOtherLoginHearsTheMoveOfTheLogOrAsksForItsChanges(t *testing.T) {
	t.Parallel()
	const answers, toTheService, requests = "_INBOX_envoy._log_move.>", "_INBOX_envoy._log_stores.>", "envoy.log_stores.v1.>"
	reaches := func(entries []string, subject string) bool {
		return slices.ContainsFunc(entries, func(entry string) bool { return natsgrant.SubjectsOverlap(strings.Fields(entry)[0], subject) })
	}
	touches := func(grant natsgrant.Permissions) (found []string) {
		for _, subject := range []string{answers, toTheService, requests} {
			if len(grant.Subscribe) == 0 || reaches(grant.Subscribe, subject) {
				found = append(found, "hears "+subject)
			}
		}
		if len(grant.Publish) == 0 || reaches(grant.Publish, requests) {
			found = append(found, "writes "+requests)
		}
		return found
	}
	for _, wide := range []string{">", "_INBOX_envoy.>"} {
		require.Contains(t, touches(natsgrant.Permissions{Publish: []string{"a"}, Subscribe: []string{wide}}), "hears "+answers, "the check finds a subscription to %s", wide)
	}
	require.Equal(t, []string{"writes " + requests}, touches(natsgrant.Permissions{Publish: []string{"envoy.*.v1.>"}, Subscribe: []string{"a"}}))
	require.Len(t, touches(natsgrant.Permissions{}), 4, "a login with no list of its own reaches everything")

	layouts, err := stepLayouts()
	require.NoError(t, err)
	native := layouts[natslayout.StepNative]
	own := map[config.NATSServiceKind]map[natslayout.Step][]string{
		config.NATSLogMove:   {natslayout.StepNone: {"hears " + answers}, natslayout.StepNative: {"hears " + answers, "writes " + requests}},
		config.NATSLogStores: {natslayout.StepNone: {"hears " + toTheService}, natslayout.StepNative: {"hears " + toTheService, "hears " + requests}},
	}
	signedIn := 0
	for _, kind := range loginsOfTheMove {
		for _, layout := range []natslayout.Layout{{}, native} {
			for _, user := range natslayout.LogMoveUsers() {
				if grant, _, placed := loginOfTheMove(t, kind, user, layout); placed {
					require.Equal(t, own[kind][layout.Step], touches(grant), "%s as %s at %q", kind, user, layout.Step)
					signedIn++
				}
			}
		}
	}
	require.Equal(t, len(loginsOfTheMove)*len(natslayout.LogMoveUsers()), signedIn)
	for _, stream := range slices.Concat(slices.Collect(maps.Values(natslayout.LogMoveStores()))...) {
		grant, _, _ := loginOfTheMove(t, config.NATSLogStores, natslayout.OperatorUser(natslayout.JetStreamAccount), native)
		if slices.Contains(natslayout.LogMoveStores()[natslayout.JetStreamAccount], stream) {
			require.Contains(t, grant.Subscribe, "envoy.log_stores.v1."+stream+".> log-stores", "two copies of the service take one request")
		}
	}

	for _, admitted := range everyAdmittedGrant(t) {
		if kind, _, _ := strings.Cut(admitted.name, " "); !slices.Contains(loginsOfTheMove, config.NATSServiceKind(kind)) {
			require.Empty(t, touches(admitted.grant), admitted.name)
		}
	}
	grants, err := natsgrant.Grants("ses_a", []string{"example-machine"}, []string{"EXAMPLE"}, natslayout.StoreAccountWords(), natslayout.AccountWord(natslayout.JetStreamAccount), "system:serviceaccount:example:daemon")
	require.NoError(t, err)
	for name, grant := range grants {
		if !strings.HasPrefix(name, "LogMove") && !strings.HasPrefix(name, "LogStores") {
			require.Empty(t, touches(grant), name)
		}
	}
	placed := 0
	for _, kind := range config.NATSServiceKinds() {
		if slices.Contains(loginsOfTheMove, kind) || kind == config.NATSOperator {
			continue
		}
		entry := config.NATSService{Kind: kind, MachineID: "example-machine", AllProjects: true}
		for _, user := range entry.Users() {
			if decision, in := serviceDecision(entry, user, serviceGrant(entry), native); in {
				require.Empty(t, touches(decision.Grant), "%s as %s on the new servers", kind, user)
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
			require.Empty(t, touches(operator.Grant), "the operator %s while the hold is %s", user, phase)
		}
	}
	for _, store := range topology.Declared() {
		require.False(t, reaches(store.Config().Subjects, requests), "%s stores the requests", store.Name())
	}
	require.False(t, reaches(bus.StreamConfig().Subjects, requests), "the log stores the requests")
}
