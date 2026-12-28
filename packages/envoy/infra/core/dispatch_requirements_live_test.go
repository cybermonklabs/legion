//go:build natslive

package core_test

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchneeds"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestDispatchRequirementsOnRealServers(t *testing.T) {
	t.Parallel()
	document, err := dispatchneeds.Of(strings.Repeat("0123456789", 4))
	require.NoError(t, err)
	needs, unset := map[string][]dispatchneeds.Need{}, map[string][]string{}
	for _, program := range document.Programs {
		needs[program.Program], unset[program.Program] = program.Needs, program.Unset
	}

	t.Run("envoy-dispatch performs its needs and is refused nothing", func(t *testing.T) {
		t.Parallel()
		binary := buildEnvoyCommand(t, "dispatch")
		live := startRequirementsServer(t, needs[dispatchneeds.Dispatch])
		process, port, github := startDispatchOn(t, binary, live)
		requireHealthy(t, process, port, dispatchHealthy)

		for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable} {
			requireConsumerPushBound(t, live.js, durable)
		}
		requireDurablesAcknowledge(t, live.js)
		requireIssueEventPublished(t, process, live.operator, port)
		requireAgentStreamRelayed(t, live.operator, port)
		process.WaitForOutput(t, "dispatch: redelivering the GitHub App webhook's failed deliveries")
		github.requireCalled(t, "GET /app/hook/deliveries")

		requireNeedsPerformed(t, live.server, process, needs[dispatchneeds.Dispatch], dispatchNotPerformed, nil)
	})
	t.Run("the listener beside Dispatch performs its needs and is refused only what Dispatch's user lacks", func(t *testing.T) {
		t.Parallel()
		binary := buildEnvoyCommand(t, "listener")
		live := startRequirementsServer(t, needs[dispatchneeds.Listener])
		projects, err := live.js.KeyValue(bus.PrivateProjectsBucket)
		require.NoError(t, err)
		_, err = projects.Put(bus.PrivateProjectsSyncedKey, []byte("2026-12-21T00:00:00Z"))
		require.NoError(t, err, "finish the list of private projects, as Dispatch does")
		held := cmdtest.HoldPort(t)
		process := startListenerConfig(t, binary, live.uri, "", held, core.ListenerConfig{MachineID: dispatchMachineID})
		requireHealthy(t, process, held.Port, listenerHealthy)

		adhoc, err := live.operator.SubscribeSync("notifications.team.>")
		require.NoError(t, err)
		require.NoError(t, live.operator.FlushWithContext(testnats.Context(t)))
		postListener(t, process, held.Port, "/v1/messages/publish", `{"topic":"notifications.team.deploy-squad","message":"example ad-hoc message"}`)
		team, _ := nextEnvelope(t, process, adhoc)
		require.Equal(t, "notifications.team.deploy-squad", team.Topic)
		status, answer := postListenerHost(t, held.Port, "/v1/messages/publish",
			`{"topic":"`+contracts.RoleTopicPrefix+liveRole+`","message":"example role message","keep":true}`,
			"127.0.0.1:"+strconv.Itoa(held.Port))
		require.Equal(t, http.StatusNotFound, status, "the role publish's answer: %s", answer)
		require.Contains(t, answer, `"reason":"unclaimed"`, "the listener read the role's claim from the leader and found none")

		requireNeedsPerformed(t, live.server, process, needs[dispatchneeds.Listener], listenerNotPerformed, []operation{
			{act: dispatchneeds.Publish, subject: "$JS.API.CONSUMER.LIST." + bus.Stream},
			{act: dispatchneeds.Publish, subject: "$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers"},
		})
	})
	t.Run("a listener with GitHub's webhook route is refused an operation that the list leaves to a setting", func(t *testing.T) {
		t.Parallel()
		const setting = "ENVOY_WEBHOOKS"
		require.Contains(t, unset[dispatchneeds.Listener], setting)
		binary := buildEnvoyCommand(t, "listener")
		live := startRequirementsServer(t, needs[dispatchneeds.Listener])
		held := cmdtest.HoldPort(t)
		env, err := core.ListenerConfig{MachineID: dispatchMachineID, Port: held.Port}.Env([]string{live.uri})
		require.NoError(t, err)
		cmd := exec.Command(binary)
		cmd.Env = append(env, setting+"=github", "ENVOY_GITHUB_WEBHOOK_SECRET=example", "ENVOY_VERDICT_APP_ID=1")
		held.Pass(cmd, "ENVOY_LISTEN_FD")
		cmdtest.Start(t, "the listener", cmd)
		// The listener watches this bucket only for the route. Its keeper asks for the bucket's stream without it,
		// so that call is a need. Without the refusal, neither the setting nor this file's reading of a refusal
		// means anything.
		refusal := regexp.MustCompile(tracedClient + `Publish Violation - Subject "\$JS\.API\.CONSUMER\.CREATE\.KV_` + bus.CIStateBucket + `\.`)
		testwait.Until(t, "the server to refuse the route's bucket", func() (string, bool) {
			log := live.server.Output.String()
			return log, refusal.MatchString(log)
		})
	})
	// The control for the denies, with a lane from each place that adds one: natsgrant.Dispatch denies the first
	// itself, and natsgrant.FamilyDeny adds the second. The need notifications.> covers both, so the needs alone
	// show nothing.
	t.Run("a publish on a lane that Dispatch's user is denied is found", func(t *testing.T) {
		t.Parallel()
		live := startRequirementsServer(t, needs[dispatchneeds.Listener])
		published := []operation{
			{act: dispatchneeds.Publish, subject: bus.SessionResumeSubject("ses_example")},
			{act: dispatchneeds.Publish, subject: bus.KeptSessionPrefix + "ses_example"},
		}
		asProgram, _ := connect(t, live.uri, "")
		require.NoError(t, asProgram.Publish("notifications.team.deploy-squad", nil))
		for _, made := range published {
			require.True(t, slices.ContainsFunc(needs[dispatchneeds.Listener], func(need dispatchneeds.Need) bool { return meets(made, need) }))
			require.NoError(t, asProgram.Publish(made.subject, nil))
		}
		require.NoError(t, asProgram.FlushWithContext(testnats.Context(t)))
		testwait.Until(t, "the server to refuse each denied publish", func() (string, bool) {
			log := live.server.Output.String()
			return log, len(tracedRefusal.FindAllString(log, -1)) == len(published)
		})
		seen := tracedOperations(t, live.server.Output.String())
		require.Equal(t, published, unmet(seen, needs[dispatchneeds.Listener], nil))
	})
	// Each program runs here with the other's needs as its whole grant, so this fails if one list would serve both.
	t.Run("each program is refused an operation of its own list under the other's", func(t *testing.T) {
		t.Parallel()
		// The operator is the only other user of these servers and may do everything, so each refusal is the program's.
		requireOwnNeedRefused := func(t *testing.T, live requirementsServer, process *cmdtest.Process, own []dispatchneeds.Need) {
			t.Helper()
			testwait.Until(t, "the server to refuse an operation of the program's own list", func() (string, bool) {
				log := live.server.Output.String()
				refused := slices.ContainsFunc(tracedRefusal.FindAllStringSubmatch(log, -1), func(match []string) bool {
					return slices.ContainsFunc(own, func(need dispatchneeds.Need) bool { return meets(refusedOperation(match), need) })
				})
				return "the program's output:\n" + process.Output.String() + "\nthe server's log:\n" + log, refused
			})
		}
		t.Run(dispatchneeds.Dispatch, func(t *testing.T) {
			t.Parallel()
			binary := buildEnvoyCommand(t, "dispatch")
			live := startRequirementsServer(t, needs[dispatchneeds.Listener])
			process, _, _ := startDispatchOn(t, binary, live)
			requireOwnNeedRefused(t, live, process, needs[dispatchneeds.Dispatch])
		})
		t.Run(dispatchneeds.Listener, func(t *testing.T) {
			t.Parallel()
			binary := buildEnvoyCommand(t, "listener")
			live := startRequirementsServer(t, needs[dispatchneeds.Dispatch])
			process := startListenerConfig(t, binary, live.uri, "", cmdtest.HoldPort(t), core.ListenerConfig{MachineID: dispatchMachineID})
			requireOwnNeedRefused(t, live, process, needs[dispatchneeds.Listener])
		})
	})
}

// issuedToDispatch is Dispatch's grant with the denies that the auth service adds when it issues the user. Some
// take a lane out of notifications.>, which the listener declares whole because a caller of its publish route
// names the topic. TestDispatchsIssuedUserMayPerformWhatItsBuildDeclares holds the service to these denies.
func issuedToDispatch(t *testing.T) natsgrant.Permissions {
	t.Helper()
	protected, err := natsgrant.NewProtectedConsumers([]string{"EXAMPLE"}, []string{dispatchMachineID})
	require.NoError(t, err)
	owned := protected.Deny(natsgrant.Dispatch(dispatchMachineID), natsgrant.DispatchOwner(dispatchMachineID))
	return natsgrant.FamilyDeny(owned, natsgrant.FamilyGrantListener)
}

type requirementsServer struct {
	server       *releaseServer
	uri          string
	operator     *natsgo.Conn
	operatorSeed string
	js           natsgo.JetStreamContext
}

func startRequirementsServer(t *testing.T, needs []dispatchneeds.Need) requirementsServer {
	t.Helper()
	grant, issued := grantOf(needs, dispatchMachineID), issuedToDispatch(t)
	grant.Publish.Deny, grant.Subscribe.Deny = issued.PublishDeny, issued.SubscribeDeny
	_, program := testnats.User(t)
	operatorSeed, operator := liveOperator(t)
	config, err := core.Authorization{
		Users: []core.User{
			{Name: dispatchMachineID, NKey: program, Publish: &grant.Publish, Subscribe: &grant.Subscribe},
			operator,
		},
		NoAuthUser: dispatchMachineID,
	}.Render(nil)
	require.NoError(t, err)
	started, uri := startReleaseConfig(t, config+"trace: true\nmax_traced_msg_len: 1\n", true)
	provisionAsOperator(t, uri, operatorSeed)
	conn, _ := connect(t, uri, operatorSeed)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	require.NoError(t, bustest.ProvisionPrivateProjects(js, 1))
	require.NoError(t, bustest.ProvisionCIEvidence(js, 1))
	return requirementsServer{server: started, uri: uri, operator: conn, operatorSeed: operatorSeed, js: js}
}

func startDispatchOn(t *testing.T, binary string, live requirementsServer) (*cmdtest.Process, int, *dispatchGitHub) {
	t.Helper()
	bustest.ProvisionStream(t, []string{live.uri}, testnatsstream.Settings{Environment: testnats.SeedOnly(live.operatorSeed)})
	_, err := live.js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.MergeStateBucket})
	require.NoError(t, err, "create the bucket that only a listener with the GitHub webhook route creates")
	github := newDispatchGitHub(t)
	process, port := startDispatch(t, binary, dispatchDatabase(t), live.uri, "", github.server.URL)
	return process, port, github
}

func meets(made operation, need dispatchneeds.Need) bool {
	on := onMachine(need, dispatchMachineID)
	return made.act == on.Act && made.queue == on.Queue && server.SubjectMatchesFilter(made.subject, on.Subject)
}

// unmet is each operation of seen that the server refused or that is no need, apart from those of refused. The
// second part reads no refusal, so it still holds if the server words one in a way that tracedRefusal misses.
func unmet(seen observed, needs []dispatchneeds.Need, refused []operation) []operation {
	found := slices.Clone(seen.refused)
	for _, made := range seen.allowed {
		if !slices.ContainsFunc(needs, func(need dispatchneeds.Need) bool { return meets(made, need) }) {
			found = append(found, made)
		}
	}
	return slices.DeleteFunc(found, func(made operation) bool { return slices.Contains(refused, made) })
}

func requireNeedsPerformed(t *testing.T, started *releaseServer, process *cmdtest.Process, needs []dispatchneeds.Need, notPerformed map[string][]string, refused []operation) {
	t.Helper()
	require.NotEmpty(t, needs)
	for _, made := range refused {
		require.False(t, slices.ContainsFunc(natsgrant.Dispatch(dispatchMachineID).Publish, func(entry string) bool {
			return server.SubjectMatchesFilter(made.subject, entry)
		}), "Dispatch's user may now perform %+v, so the program's use of it is a need", made)
	}
	excused := map[string]bool{}
	for _, subjects := range notPerformed {
		for _, subject := range subjects {
			excused[subject] = true
			require.True(t, slices.ContainsFunc(needs, func(need dispatchneeds.Need) bool {
				return strings.TrimSpace(need.Subject+" "+need.Queue) == subject
			}), "%s is no need, so nothing excuses it", subject)
		}
	}
	read := func() needsSeen {
		seen := tracedOperations(t, started.Output.String())
		require.Empty(t, unmet(seen, needs, refused), "the program performs operations that are no need of its build, or that Dispatch's user is denied")
		for _, made := range seen.allowed {
			tokens := strings.Split(made.subject, ".")
			if len(tokens) < 6 || !strings.HasPrefix(made.subject, "$JS.API.CONSUMER.CREATE.KV_") {
				continue
			}
			// The form of a server whose js_ack_fc_v2 flag is off, as it is by default in 2.15.4.
			reply := "$JS.FC." + tokens[4] + "." + tokens[5] + ".1"
			require.True(t, slices.ContainsFunc(needs, func(need dispatchneeds.Need) bool {
				return need.Act == dispatchneeds.Publish && server.SubjectMatchesFilter(reply, need.Subject)
			}), "the program watches with %s, and no need lets it answer flow control on %s", made.subject, reply)
		}
		var found needsSeen
		for _, need := range needs {
			name := strings.TrimSpace(need.Subject + " " + need.Queue)
			performed := slices.ContainsFunc(seen.allowed, func(made operation) bool { return meets(made, need) })
			switch {
			case performed && excused[name]:
				found.ExcusedButPerformed = append(found.ExcusedButPerformed, need.Act+" "+name)
			case performed:
				found.Performed = append(found.Performed, need.Act+" "+name)
			case excused[name]:
				found.NotReached = append(found.NotReached, need.Act+" "+name)
			default:
				found.NeverPerformed = append(found.NeverPerformed, need.Act+" "+name)
			}
		}
		return found
	}
	testwait.Until(t, "the server to see every need performed", func() (needsSeen, bool) {
		seen := read()
		return seen, len(seen.NeverPerformed) == 0
	})
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	last := testwait.Until(t, "the server to see each watch end that a clean stop ends", func() (needsSeen, bool) {
		seen := read()
		return seen, !slices.ContainsFunc(notPerformed[atStop], func(subject string) bool {
			return !slices.Contains(seen.ExcusedButPerformed, dispatchneeds.Publish+" "+subject)
		})
	})
	if len(refused) > 0 {
		require.Contains(t, tracedOperations(t, started.Output.String()).refused, refused[0],
			"the program asks for this at every start, so a log without the refusal is a log that this test cannot read")
	}
	// CI keeps a passing test's attributes and drops its log.
	t.Attr("legion.needs.performed", strings.Join(last.Performed, "; "))
	t.Attr("legion.needs.excused_but_performed", strings.Join(last.ExcusedButPerformed, "; "))
	t.Attr("legion.needs.not_shown", strings.Join(last.NotReached, "; "))
}

type needsSeen struct{ NeverPerformed, NotReached, Performed, ExcusedButPerformed []string }

type operation struct{ act, subject, queue string }

type observed struct{ allowed, refused []operation }

const tracedClient = `(?m)^\[\d+\] \S+ \S+ \[(?:TRC|ERR)\] \S+ - cid:(\d+)(?: - "(?:[^"\\]|\\.)*")* - `

var (
	tracedSignIn    = regexp.MustCompile(tracedClient + `<<- \[CONNECT (\{.*\})\]$`)
	tracedOperation = regexp.MustCompile(tracedClient + `<<- \[(PUB|HPUB|SUB) (.*)\]$`)
	tracedRefusal   = regexp.MustCompile(tracedClient + `(Publish|Subscription) Violation - Subject "([^"]*)"(?:, Queue: "([^"]*)")?`)
)

// refusedOperation is the operation in a match of tracedRefusal.
func refusedOperation(match []string) operation {
	act := map[string]string{"Publish": dispatchneeds.Publish, "Subscription": dispatchneeds.Subscribe}[match[2]]
	return operation{act: act, subject: match[3], queue: match[4]}
}

func tracedOperations(t *testing.T, log string) observed {
	t.Helper()
	program := map[string]bool{}
	for _, match := range tracedSignIn.FindAllStringSubmatch(log, -1) {
		var signIn map[string]any
		require.NoError(t, json.Unmarshal([]byte(match[2]), &signIn), "the server traced a sign-in this test cannot read: %s", match[2])
		if _, keyed := signIn["nkey"]; !keyed {
			program[match[1]] = true
		}
	}
	require.NotEmpty(t, program, "the server traced no sign-in without a key, so its log says nothing of the program")

	var seen observed
	for _, match := range tracedRefusal.FindAllStringSubmatch(log, -1) {
		if program[match[1]] {
			seen.refused = append(seen.refused, refusedOperation(match))
		}
	}
	for _, match := range tracedOperation.FindAllStringSubmatch(log, -1) {
		if !program[match[1]] {
			continue
		}
		fields := strings.Fields(match[3])
		require.NotEmpty(t, fields, "the server traced an operation without a subject: %s", match[0])
		made := operation{act: dispatchneeds.Publish, subject: fields[0]}
		if match[2] == "SUB" {
			made.act = dispatchneeds.Subscribe
			if len(fields) == 3 {
				made.queue = fields[1]
			}
		}
		if !slices.Contains(seen.refused, made) {
			seen.allowed = append(seen.allowed, made)
		}
	}
	require.NotEmpty(t, seen.allowed, "the server traced no allowed operation of the program's %d connections", len(program))
	return seen
}

// atStop excuses an operation until the program stops, and then requires it. A program that stops cleanly
// waits for the answer to each such delete before it drains its connection (kvwatch.Watcher.End).
const atStop = "only when its watch ends, as at a clean stop"

var dispatchNotPerformed = map[string][]string{
	"only after a write or a stored publication that no stream answers": {"$JS.API.STREAM.NAMES"},
	"only after the server refuses the first form (internal/dispatch/delivery's takeover_fallback_test.go)": {
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events.notifications.github.>",
	},
	"only when it cannot keep the durable that it finds": {
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.delivery-events",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.delivery-jobs",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-state-events",
	},
	"only when an event is routed to a session or a role": {
		"notifications.agent.*",
		"notifications.envoy.kept.role.*",
	},
	"only once a minute, and the publication only when ClickHouse's durable reads the lane": {
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications",
		"notifications.envoy.github_rate.*.*",
	},
	"only while the repair of a lost CI event waits for the lane that an older release read": {
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.dispatch-ci",
	},
	"only for a CI event, or a repair of a lost one": {
		"notifications.github.*.*.ci.repair",
		"$JS.ACK.ENVOY_CI_COPIES.dispatch-ci.>",
		"$JS.ACK.ENVOY_CI_RECEIPTS.dispatch-ci-receipts.>",
		"$JS.ACK.ENVOY_NOTIFICATIONS.dispatch-ci-notifications.>",
	},
	"only when a CI record or a pull request's merge state is read or written": {
		"$JS.API.DIRECT.GET.KV_envoy_ci_state.$KV.envoy_ci_state.>",
		"$JS.API.STREAM.MSG.GET.KV_envoy_ci_state",
		"$KV.envoy_ci_state.>",
		"$JS.API.DIRECT.GET.KV_envoy_merge_state.$KV.envoy_merge_state.>",
		"$JS.API.STREAM.MSG.GET.KV_envoy_merge_state",
		"$KV.envoy_merge_state.>",
	},
	"only for a message routed to a role": {"$JS.API.DIRECT.GET.KV_envoy_roles.$KV.envoy_roles.>"},
	"only for a role that a session holds": {
		"$JS.API.STREAM.INFO.KV_envoy_sessions",
		"$JS.API.DIRECT.GET.KV_envoy_sessions.$KV.envoy_sessions.>",
	},
	"only when its watch ends, which a stop can cut short": {"$JS.API.CONSUMER.DELETE.KV_envoy_roles.*"},
	"only for a listed key that the scan did not deliver": {
		"$JS.API.STREAM.MSG.GET.KV_envoy_webhook_redelivery",
		"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
	},
	"only when it raises the bucket's copies, or loses a race to create it": {"$JS.API.STREAM.UPDATE.KV_envoy_webhook_redelivery"},
	"only when the server asks a watch for flow control": {
		"$JS.FC.KV_envoy_roles.>",
		"$JS.FC.KV_envoy_ci_state.>",
		"$JS.FC.KV_envoy_merge_state.>",
		"$JS.FC.KV_envoy_webhook_redelivery.>",
		"$JS.FC.KV_envoy_private_projects.>",
	},
}

var listenerNotPerformed = map[string][]string{
	"only after a write or a stored publication that no stream answers": {"$JS.API.STREAM.NAMES"},
	"only on a stream whose settings differ from this build's":          {"$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS"},
	"only on a stream that still captures the role lanes, where the start then fails, since Dispatch's user may not purge them": {
		"$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS",
	},
	"only after the server refuses the shared queue": {"notifications.role.> envoy-listener-{machine}"},
	"only for a send that Dispatch signs":            {"envoy.private.direct_send.origin.*.*.*"},
	"only when it raises a bucket's copies, changes the sessions' age, or loses a race to create one of the last two": {
		"$JS.API.STREAM.UPDATE.KV_envoy_interests",
		"$JS.API.STREAM.UPDATE.KV_envoy_known_sessions",
		"$JS.API.STREAM.UPDATE.KV_envoy_roles",
		"$JS.API.STREAM.UPDATE.KV_envoy_sessions",
		"$JS.API.STREAM.UPDATE.KV_legion_agents",
		"$JS.API.STREAM.UPDATE.KV_envoy_dpop_proofs",
	},
	"only where the deployment keeps more than one copy of each bucket": {
		"$JS.API.STREAM.INFO.KV_envoy_ci_state",
		"$JS.API.STREAM.UPDATE.KV_envoy_ci_state",
		"$JS.API.STREAM.INFO.KV_envoy_merge_state",
		"$JS.API.STREAM.UPDATE.KV_envoy_merge_state",
	},
	"only for markers old enough to purge": {
		"$JS.API.STREAM.PURGE.KV_envoy_interests",
		"$JS.API.STREAM.PURGE.KV_envoy_known_sessions",
	},
	"only for a chunk of a known session written over a deleted one": {
		"$JS.API.DIRECT.GET.KV_envoy_known_sessions.$KV.envoy_known_sessions.>",
	},
	"only for a request about Legion's agents, whether or not it finds one": {
		"$JS.API.DIRECT.GET.KV_legion_agents.$KV.legion_agents.>",
		"$KV.legion_agents.>",
		"$JS.API.CONSUMER.CREATE.KV_legion_agents.*.$KV.legion_agents.>",
		"$JS.API.CONSUMER.DELETE.KV_legion_agents.*",
	},
	"only for a listed key that the scan did not deliver": {
		"$JS.API.STREAM.MSG.GET.KV_legion_agents",
		"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
	},
	"only to read a stored message back: for a repeated send, a kept copy, or a sweep every five minutes": {
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
	},
	"only for a session that a request or a role names, or when a watch is behind its bucket": {
		"$JS.API.STREAM.MSG.GET.KV_envoy_interests",
		"$JS.API.STREAM.MSG.GET.KV_envoy_known_sessions",
		"$JS.API.STREAM.MSG.GET.KV_envoy_sessions",
	},
	atStop: {
		"$JS.API.CONSUMER.DELETE.KV_envoy_known_sessions.*",
		"$JS.API.CONSUMER.DELETE.KV_envoy_sessions.*",
	},
	"only for a session's registration or topics, or a role's claim": {
		"$JS.API.DIRECT.GET.KV_envoy_interests.$KV.envoy_interests.>",
		"$KV.envoy_interests.>",
		"$KV.envoy_known_sessions.>",
		"$JS.API.DIRECT.GET.KV_envoy_roles.$KV.envoy_roles.>",
		"$KV.envoy_roles.>",
		"$JS.API.DIRECT.GET.KV_envoy_sessions.$KV.envoy_sessions.>",
		"$KV.envoy_sessions.>",
	},
	"only when the server asks a watch for flow control": {
		"$JS.FC.KV_envoy_interests.>",
		"$JS.FC.KV_envoy_known_sessions.>",
		"$JS.FC.KV_envoy_roles.>",
		"$JS.FC.KV_envoy_sessions.>",
		"$JS.FC.KV_legion_agents.>",
		"$JS.FC.KV_envoy_private_projects.>",
	},
}
