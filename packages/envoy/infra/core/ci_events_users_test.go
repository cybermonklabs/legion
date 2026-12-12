package core_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const ciSubjects = topology.CIEventsSubjectPrefix + ">"

// withoutCIPublishDeny copies deny without the CI events subjects, leaving the original list intact.
func withoutCIPublishDeny(deny []string) []string {
	return slices.DeleteFunc(slices.Clone(deny), func(entry string) bool { return entry == ciSubjects })
}

// ciEventsCall is one call a client can send on the CI events stream (topology.CIEventsStream):
// its name, and each subject nats-server sees for it, with a concrete token where the call names a
// consumer, a chunk or a stored subject. They are the calls of natsgrant's
// TestNoGrantButTopologyJSReadAndBackupReachesTheCIEventsStream, whose test file this module
// cannot import.
type ciEventsCall struct {
	name     string
	subjects []string
}

// ciEventsCalls are every call on the CI events stream: the stream and consumer lists, which reach
// every stream; the stream's info, stored-message get, direct get by sequence and by a stored
// subject under topology.CIEventsSubjectPrefix, message delete, snapshot and a chunk's
// acknowledgement, restore and a restore's chunk, create, update, delete, purge, leader step-down
// and peer removal; and every consumer call on it, its acknowledgements and flow-control replies.
func ciEventsCalls() []ciEventsCall {
	stream := topology.CIEventsStream
	stored := topology.CIEventsSubjectPrefix + "acme.widget.workflow_job"
	consumer := stream + ".reader"
	call := func(name string, subjects ...string) ciEventsCall { return ciEventsCall{name, subjects} }
	return []ciEventsCall{
		call("STREAM.NAMES", "$JS.API.STREAM.NAMES"),
		call("STREAM.LIST", "$JS.API.STREAM.LIST"),
		call("STREAM.INFO", "$JS.API.STREAM.INFO."+stream),
		call("STREAM.MSG.GET", "$JS.API.STREAM.MSG.GET."+stream),
		call("DIRECT.GET", "$JS.API.DIRECT.GET."+stream, "$JS.API.DIRECT.GET."+stream+"."+stored),
		call("STREAM.MSG.DELETE", "$JS.API.STREAM.MSG.DELETE."+stream),
		call("STREAM.SNAPSHOT", "$JS.API.STREAM.SNAPSHOT."+stream),
		call("SNAPSHOT.ACK", "$JS.SNAPSHOT.ACK."+stream+".chunk"),
		call("STREAM.RESTORE", "$JS.API.STREAM.RESTORE."+stream),
		call("SNAPSHOT.RESTORE", "$JS.SNAPSHOT.RESTORE."+stream+".chunk"),
		call("STREAM.CREATE", "$JS.API.STREAM.CREATE."+stream),
		call("STREAM.UPDATE", "$JS.API.STREAM.UPDATE."+stream),
		call("STREAM.DELETE", "$JS.API.STREAM.DELETE."+stream),
		call("STREAM.PURGE", "$JS.API.STREAM.PURGE."+stream),
		call("STREAM.LEADER.STEPDOWN", "$JS.API.STREAM.LEADER.STEPDOWN."+stream),
		call("STREAM.PEER.REMOVE", "$JS.API.STREAM.PEER.REMOVE."+stream),
		call("CONSUMER.NAMES", "$JS.API.CONSUMER.NAMES."+stream),
		call("CONSUMER.LIST", "$JS.API.CONSUMER.LIST."+stream),
		call("CONSUMER.INFO", "$JS.API.CONSUMER.INFO."+consumer),
		call("CONSUMER.CREATE", "$JS.API.CONSUMER.CREATE."+stream, "$JS.API.CONSUMER.CREATE."+consumer, "$JS.API.CONSUMER.CREATE."+consumer+"."+stored),
		call("CONSUMER.DURABLE.CREATE", "$JS.API.CONSUMER.DURABLE.CREATE."+consumer),
		call("CONSUMER.DELETE", "$JS.API.CONSUMER.DELETE."+consumer),
		call("CONSUMER.MSG.NEXT", "$JS.API.CONSUMER.MSG.NEXT."+consumer),
		call("CONSUMER.LEADER.STEPDOWN", "$JS.API.CONSUMER.LEADER.STEPDOWN."+consumer),
		call("CONSUMER.PAUSE", "$JS.API.CONSUMER.PAUSE."+consumer),
		call("CONSUMER.UNPIN", "$JS.API.CONSUMER.UNPIN."+consumer),
		call("ACK", "$JS.ACK."+consumer+".1.1.1.1.0"),
		call("FC", "$JS.FC."+consumer+".fc"),
	}
}

// ciEventsCallsReached are the names of the calls of ciEventsCalls that rules, one user's rendered
// publish rules, admit, as nats-server decides a publish: an allow entry matches one of the call's
// subjects, wildcards resolved, and no deny entry matches that subject.
func ciEventsCallsReached(rules core.Rules) []string {
	allowed := func(subject string) bool {
		matches := func(entry string) bool { return server.SubjectMatchesFilter(subject, entry) }
		return slices.ContainsFunc(rules.Allow, matches) && !slices.ContainsFunc(rules.Deny, matches)
	}
	var reached []string
	for _, call := range ciEventsCalls() {
		if slices.ContainsFunc(call.subjects, allowed) {
			reached = append(reached, call.name)
		}
	}
	return reached
}

// staticTopologyUser is the hub's static topology user: on a hub with no auth callout, a
// permissions user whose rules copy natsgrant.Topology() (README, "A missing bucket on each hub
// kind").
const staticTopologyUser = "example-topology"

// hubListenerUser is the hub's own listener's user, holding core.ListenerPermissions, as gcp's
// authorization renders it for the listener input.
const hubListenerUser = "example-hub-listener"

// staticHubUsers are every static user this head's hub authorization renders from natsgrant's
// sets, as gcp's authorization maps a hub's users onto core's: a host's (machineId), a listener's
// own (listenerMachineId), the webhook listener's (listenerMachineId with githubWebhook),
// Dispatch's (dispatchMachineId) and a daemon's (daemon); the hub's own listener (listener); an
// edge listener's own (core.EdgePermissions); the static topology user; the auth service's own;
// and the sessions' user, which a client presenting no credential becomes. A permissions user's
// other lists are its consumer's, not this head's: the deployment's measurement, JetStream reader
// and move users are written by the deployment repository.
func staticHubUsers(t *testing.T) []core.User {
	t.Helper()
	edge, err := core.EdgePermissions("example-edge", []string{"PRIV"})
	require.NoError(t, err)
	topologyGrant := natsgrant.Topology()
	return []core.User{
		grantedUser(t, "example-host", core.HostPermissions("example-host-a")),
		grantedUser(t, "example-listener-host", core.ListenerHostPermissions("example-listener-a")),
		grantedUser(t, "example-webhook-listener", core.WebhookListenerHostPermissions("example-webhook")),
		grantedUser(t, "example-dispatch-user", core.DispatchPermissions("example-dispatch")),
		grantedUser(t, "example-daemon-user", core.DaemonPermissions()),
		grantedUser(t, hubListenerUser, core.ListenerPermissions("example-hub")),
		grantedUser(t, "example-edge", edge),
		grantedUser(t, staticTopologyUser, core.Permissions{
			Publish:   core.Rules{Allow: topologyGrant.Publish},
			Subscribe: core.Rules{Allow: topologyGrant.Subscribe},
		}),
		authService(),
		sessions(grantedUser(t, "example-session-user", core.SessionPermissions())),
	}
}

// ciEventsUserFaults is each call on the CI events stream that a user of the rendered text reaches
// outside what it keeps, and each publish allow overlapping the CI subjects without a deny
// covering that whole family, sorted. Every user keeps no call but the static topology user,
// which keeps what the provisioning step keeps of the stream: before the cut its info, create,
// update and restore with a restore's chunks, and beside a callout once streams are operator-made
// (narrowed) its info and the chunk subject alone, which carries nothing without the restore.
func ciEventsUserFaults(t *testing.T, text string, narrowed bool) []string {
	t.Helper()
	topologyKeeps := []string{"STREAM.INFO", "STREAM.CREATE", "STREAM.UPDATE", "STREAM.RESTORE", "SNAPSHOT.RESTORE"}
	if narrowed {
		topologyKeeps = []string{"STREAM.INFO", "SNAPSHOT.RESTORE"}
	}
	var faults []string
	for name, rules := range renderedPublishRules(t, text) {
		var keeps []string
		if name == staticTopologyUser {
			keeps = topologyKeeps
		}
		for _, call := range ciEventsCallsReached(rules) {
			if !slices.Contains(keeps, call) {
				faults = append(faults, name+" reaches "+call)
			}
		}
		for _, entry := range rules.Allow {
			if server.SubjectsCollide(entry, ciSubjects) && !slices.ContainsFunc(rules.Deny, func(deny string) bool {
				return server.SubjectMatchesFilter(ciSubjects, deny)
			}) {
				faults = append(faults, name+" publishes "+entry+" without a deny covering "+ciSubjects)
			}
		}
	}
	slices.Sort(faults)
	return faults
}

// No static user of the hub reaches the CI events stream, ENVOY_CI_EVENTS on notifications.ci.>,
// but the static topology user, which keeps the provisioning step's calls: every user this head's
// hub authorization renders (staticHubUsers), rendered as nats-server reads it (core.Authorization.
// Render), with no callout and beside a callout whose streamsOperatorMade input is true, which
// narrows each user as the auth service narrows its answers. For each rendered user it resolves
// every wildcard allow and every deny against each call on the stream (ciEventsCalls) and fails on
// a call outside what the user keeps. natsgrant's
// TestNoGrantButTopologyJSReadAndBackupReachesTheCIEventsStream reads the same of every grant the
// auth service answers. The deployment's static users outside these kinds are the deployment
// repository's to hold: it takes envoy-measure out of its static users or gives it Measure's deny
// of the stream's info, and gives envoy-move the same deny, so that no static user but its JetStream
// reader reads the stream's info. Each publish allow overlapping notifications.ci.> needs a deny
// covering that entire family. The controls give the rendered listener user the stream's
// stored-message get or remove its CI publish deny; each names only that user, in each rendering.
func TestNoStaticUserOfTheHubReachesTheCIEventsStream(t *testing.T) {
	t.Parallel()
	require.Equal(t, "ENVOY_CI_EVENTS", topology.CIEventsStream)
	require.Equal(t, "notifications.ci.", topology.CIEventsSubjectPrefix)
	render := func(t *testing.T, users []core.User, narrowed bool) string {
		t.Helper()
		a := core.Authorization{Users: users, NoAuthUser: "example-session-user"}
		if narrowed {
			a.Callout = &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"}
			a.StreamsOperatorMade = true
		}
		text, err := a.Render(hubHeader)
		require.NoError(t, err)
		return text
	}
	for _, narrowed := range []bool{false, true} {
		name := "no callout"
		if narrowed {
			name = "beside a callout with the streams operator-made"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			users := staticHubUsers(t)
			text := render(t, users, narrowed)
			require.Len(t, renderedPublishRules(t, text), len(users), "the text renders not every static user")
			require.Empty(t, ciEventsUserFaults(t, text, narrowed), "a static user of the hub reaches the CI events stream")

			t.Run("control: the rendered listener user given the stream's stored-message get", func(t *testing.T) {
				t.Parallel()
				planted := staticHubUsers(t)
				at := slices.IndexFunc(planted, func(u core.User) bool { return u.Name == hubListenerUser })
				require.NotEqual(t, -1, at, "the static users hold no %s", hubListenerUser)
				publish := *planted[at].Publish
				publish.Allow = append(slices.Clone(publish.Allow), "$JS.API.STREAM.MSG.GET."+topology.CIEventsStream)
				planted[at].Publish = &publish
				require.Equal(t, []string{hubListenerUser + " reaches STREAM.MSG.GET"}, ciEventsUserFaults(t, render(t, planted, narrowed), narrowed))
			})

			t.Run("control: the rendered listener user without its CI publish deny", func(t *testing.T) {
				t.Parallel()
				planted := staticHubUsers(t)
				at := slices.IndexFunc(planted, func(u core.User) bool { return u.Name == hubListenerUser })
				require.NotEqual(t, -1, at, "the static users hold no %s", hubListenerUser)
				publish := *planted[at].Publish
				publish.Deny = withoutCIPublishDeny(publish.Deny)
				planted[at].Publish = &publish
				faults := ciEventsUserFaults(t, render(t, planted, narrowed), narrowed)
				require.Equal(t, []string{hubListenerUser + " publishes notifications.> without a deny covering notifications.ci.>"}, faults)
				t.Logf("inventory rejects the control:\n%s", strings.Join(faults, "\n"))
			})
		})
	}
}

// On one server enforcing the users this module renders, with the CI events stream made from its
// row's settings at this server's one copy and a 1 MiB byte limit the test server can hold, the
// rendered listener user's publish of a CI event is the server's permissions violation naming the
// subject, and the stream stores nothing. The control renders the same user without its CI publish
// deny: its same publish is stored, so the refusal is the deny's and not the stream's or the
// connection's.
func TestTheRenderedListenerUserCannotPublishACIEvent(t *testing.T) {
	t.Parallel()
	const event = topology.CIEventsSubjectPrefix + "acme.widget.workflow_job"
	for _, row := range []struct {
		name   string
		denied bool
	}{
		{"the rendered listener user", true},
		{"control: the rendered listener user without its CI publish deny", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			operatorSeed, operatorKey := testnats.User(t)
			listenerSeed, listenerKey := testnats.User(t)
			grant := core.ListenerPermissions("example-hub")
			if !row.denied {
				grant.Publish.Deny = withoutCIPublishDeny(grant.Publish.Deny)
			}
			everything := core.Rules{Allow: []string{">"}}
			config, err := core.Authorization{Users: []core.User{
				{Name: "example-operator", NKey: operatorKey, Publish: &everything, Subscribe: &everything, HasSeed: true},
				{Name: hubListenerUser, NKey: listenerKey, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
			}}.Render(nil)
			require.NoError(t, err)
			_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)

			_, operatorJS, _ := connectGranted(t, uri, operatorSeed, 10*time.Second)
			stores := topology.Declared()
			at := slices.IndexFunc(stores, func(store topology.Store) bool { return store.Name() == topology.CIEventsStream })
			require.NotEqual(t, -1, at, "the topology declares no %s", topology.CIEventsStream)
			streamConfig := *stores[at].Stream
			streamConfig.Replicas, streamConfig.MaxBytes = 1, 1<<20
			_, err = operatorJS.AddStream(&streamConfig)
			require.NoError(t, err, "the operator could not make %s", topology.CIEventsStream)

			listener, _, listenerErrs := connectGranted(t, uri, listenerSeed, time.Second)
			require.NoError(t, listener.Publish(event, []byte(`{"kind":"workflow_job"}`)))
			require.NoError(t, listener.Flush())
			if row.denied {
				requirePublishRefused(t, listenerErrs, event)
				info, err := operatorJS.StreamInfo(topology.CIEventsStream)
				require.NoError(t, err)
				require.Zero(t, info.State.Msgs, "%s stored the listener's refused publish", topology.CIEventsStream)
				return
			}
			require.Eventually(t, func() bool {
				info, err := operatorJS.StreamInfo(topology.CIEventsStream)
				return err == nil && info.State.Msgs == 1
			}, 10*time.Second, 50*time.Millisecond,
				"control: %s did not store the publish of a listener user without the CI deny", topology.CIEventsStream)
		})
	}
}
