package core_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/natsgrant"
)

var streamConfigurationCalls = []string{
	"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>", "$JS.API.STREAM.RESTORE.>",
}

func grantedUser(t *testing.T, name string, permissions core.Permissions) core.User {
	t.Helper()
	pair, err := nkeys.CreateUser()
	require.NoError(t, err)
	key, err := pair.PublicKey()
	require.NoError(t, err)
	publish, subscribe := permissions.Publish, permissions.Subscribe
	return core.User{Name: name, NKey: key, Publish: &publish, Subscribe: &subscribe, HasSeed: true}
}

func sessions(u core.User) core.User {
	u.HasSeed = false
	return u
}

func realGrants(t *testing.T) []core.User {
	t.Helper()
	protected, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{"example-hub", "example-dispatch"})
	require.NoError(t, err)
	user := func(name string, kind core.UserKind, machineID string, owner natsgrant.ConsumerOwner) core.User {
		grant, built := core.KindGrant(kind, machineID, false)
		require.True(t, built, "no builder makes the grant of %s", kind)
		return grantedUser(t, name, core.WithProtectedConsumerDenies(grant, protected, owner))
	}
	return []core.User{
		user("example-listener", core.KindListenerHost, "example-hub", natsgrant.SessionListenerOwner("example-hub")),
		user("example-dispatch-user", core.KindDispatch, "example-dispatch", natsgrant.DispatchOwner("example-dispatch")),
		user("example-host", core.KindHost, "example-host-a", natsgrant.ListenerPairOwner("example-host-a")),
		sessions(user("example-session-user", core.KindSession, "", natsgrant.ConsumerOwner{})),
		user("example-daemon-user", core.KindDaemon, "", natsgrant.DaemonOwner()),
	}
}

func renderedPublish(t *testing.T, text string) map[string][]string {
	t.Helper()
	users := map[string][]string{}
	for name, rules := range renderedPublishRules(t, text) {
		users[name] = rules.Allow
	}
	return users
}

func renderedPublishRules(t *testing.T, text string) map[string]core.Rules {
	t.Helper()
	users := map[string]core.Rules{}
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		name, isUser := strings.CutPrefix(line, "    # ")
		if !isUser || index+1 >= len(lines) {
			continue
		}
		var rendered struct {
			Permissions struct {
				Publish core.Rules `json:"publish"`
			} `json:"permissions"`
		}
		require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(lines[index+1])), &rendered), "user %s", name)
		users[name] = rendered.Permissions.Publish
	}
	require.NotEmpty(t, users, "the text renders no user, so the rule below reads nothing")
	return users
}

func streamWriters(users map[string]core.Rules) []string {
	var writers []string
	for name, rules := range users {
		for _, entry := range rules.Allow {
			if slices.ContainsFunc(streamConfigurationCalls, func(call string) bool {
				return server.SubjectsCollide(entry, call) && !slices.ContainsFunc(rules.Deny, func(deny string) bool { return server.SubjectMatchesFilter(call, deny) })
			}) {
				writers = append(writers, name+": "+entry)
			}
		}
	}
	slices.Sort(writers)
	return writers
}

func operatorMade() core.Authorization {
	a := withCallout()
	a.StreamsOperatorMade = true
	return a
}

// Beside a callout, once the hub's streamsOperatorMade input is true, no rendered static user can
// make, change or remove a stream: the auth service whose broker's BROKER_NATS_STREAMS_OPERATOR_MADE
// is true answers no client but the operator and the topology service with one
// (natsgrant.ForCallout), and a static user beside it, which names no kind, is narrowed as every
// other client is, so the callout golden's placeholder users and a hub's users built from
// natsgrant's sets each render no stream create, update, delete or restore, every other entry and
// every deny kept. Control: renderedPublish narrowing no user; the first assertion fails naming
// example-dispatch's $JS.API.>.
func TestNoRenderedStaticUserCreatesOrChangesAStream(t *testing.T) {
	t.Parallel()
	text, err := operatorMade().Render(hubHeader)
	require.NoError(t, err)
	placeholders := renderedPublishRules(t, text)
	require.Empty(t, streamWriters(placeholders), "a static user rendered beside a callout may make, change or remove a stream")
	require.Equal(t, core.Rules{
		Allow: []string{"notifications.dispatch.>", "$JS.API.>"},
		Deny:  []string{"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>", "$JS.API.STREAM.RESTORE.>"},
	}, placeholders["example-dispatch"], "a wide entry beside a callout is kept beside a deny of each stream call")

	real := operatorMade()
	grants := realGrants(t)
	real.Users = append(slices.Clone(grants), authService())
	real.NoAuthUser = "example-session-user"
	text, err = real.Render(hubHeader)
	require.NoError(t, err)
	rules := renderedPublishRules(t, text)
	require.Empty(t, streamWriters(rules), "a static user rendered beside a callout may make, change or remove a stream")
	for _, user := range grants {
		require.ElementsMatch(t, user.Publish.Deny, rules[user.Name].Deny, "%s's denies changed as its stream calls were taken out", user.Name)
	}
	require.Contains(t, rules["example-listener"].Deny, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.delivery-events")
	users := renderedPublish(t, text)
	require.Equal(t, natsgrant.ForCallout(natsgrant.ListenerHost("example-hub")).Publish, users["example-listener"],
		"the listener's rendered list beside a callout is not its grant less its stream calls")
	require.Equal(t, []string{"$SYS._INBOX.>"}, users["example-auth"], "the auth service's own user was changed")
}

// A static user that would hold nothing to publish once narrowed is refused, naming it: nats-server
// reads an empty allow list as every subject. With streamsOperatorMade unset no user is narrowed,
// so the same user renders the rules it holds and is not refused. Control: the narrowing applied
// whenever a callout is present; the subtest fails on the refusal.
func TestAStaticUserThatHoldsOnlyStreamWritesIsRefusedBesideACallout(t *testing.T) {
	t.Parallel()
	mover := grantedUser(t, "example-mover", core.Permissions{
		Publish:   core.Rules{Allow: []string{"$JS.API.STREAM.UPDATE.*", "$JS.API.STREAM.DELETE.*"}},
		Subscribe: core.Rules{Allow: []string{"_INBOX.>"}},
	})
	a := operatorMade()
	a.Users = append(a.Users, mover)
	_, err := a.Render(hubHeader)
	require.ErrorContains(t, err, "example-mover")

	t.Run("with streamsOperatorMade unset it renders unchanged", func(t *testing.T) {
		a := withCallout()
		a.Users = append(a.Users, mover)
		text, err := a.Render(hubHeader)
		require.NoError(t, err, "a static user beside a callout was refused with streamsOperatorMade unset")
		require.Equal(t, *mover.Publish, renderedPublishRules(t, text)["example-mover"])
	})
}

// Without a callout a static listener renders natsgrant's own set, with no stream right narrowed
// away: a hub with no auth service keeps its programs making their own streams. A hub beside a
// callout whose streamsOperatorMade input is unset renders the same users with the same publish
// rules as without the callout, and the callout golden is main's. Control: the narrowing applied
// whenever a callout is present; the callout case fails on example-listener's rules.
func TestTheStaticGrantSetsAreUnchanged(t *testing.T) {
	t.Parallel()
	grants := realGrants(t)
	static := core.Authorization{Users: grants, NoAuthUser: "example-session-user"}
	text, err := static.Render(hubHeader)
	require.NoError(t, err)
	want := renderedPublishRules(t, text)
	require.Equal(t, natsgrant.ListenerHost("example-hub").Publish, want["example-listener"].Allow, "a static listener was narrowed with no callout")

	beside := withCallout()
	beside.Users = append(slices.Clone(grants), authService())
	beside.NoAuthUser = "example-session-user"
	text, err = beside.Render(hubHeader)
	require.NoError(t, err)
	got := renderedPublishRules(t, text)
	require.Equal(t, natsgrant.ListenerHost("example-hub").Publish, got["example-listener"].Allow,
		"a static listener beside a callout was narrowed with streamsOperatorMade unset")
	want["example-auth"] = *authService().Publish
	require.Equal(t, want, got, "a static user beside a callout renders other rules than without one, with streamsOperatorMade unset")

	text, err = withCallout().Render(hubHeader)
	require.NoError(t, err)
	requireSameText(t, golden(t, "authorization-callout.golden"), text)
}

// The file takes the stream calls out of a grant that has its denies already, the auth service out of
// one that gets them afterwards. Dispatch's login may write the list of private projects, which the
// file's user may not, so the login alone holds the denies of that store's barrier keys.
func TestTheFileAndTheLoginDenyTheSameWhereTheOperatorMakesTheStreams(t *testing.T) {
	t.Parallel()
	protected, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{"example-hub", "example-dispatch"})
	require.NoError(t, err)
	account := identity.Account{Kind: kubernetes.Kind, Address: "system:serviceaccount:example:program"}
	now := time.Now()
	deps := natscallout.Deps{StreamsOperatorMade: true, ServiceToken: func(context.Context, string) (identity.Caller, error) {
		return identity.Caller{Account: account, IssuedAt: now, Expiry: now.Add(time.Hour)}, nil
	}}
	for _, row := range []struct {
		kind       core.UserKind
		service    config.NATSServiceKind
		machine    string
		owner      natsgrant.ConsumerOwner
		loginAlone []string
	}{
		{core.KindListener, config.NATSListener, "example-hub", natsgrant.SessionListenerOwner("example-hub"), nil},
		{core.KindDispatch, config.NATSDispatch, "example-dispatch", natsgrant.DispatchOwner("example-dispatch"),
			[]string{"$KV.envoy_private_projects.hold.barrier", "$KV.envoy_private_projects.hold.barrier.*"}},
	} {
		t.Run(string(row.service), func(t *testing.T) {
			entry := config.NATSService{Kind: row.service, Account: account, MachineID: row.machine, AllProjects: true}
			decision, err := natscallout.Decide(t.Context(), deps, []config.NATSService{entry}, natscallout.Request{User: entry.User(), Password: "example-token", Received: now})
			require.NoError(t, err)
			login := natsgrant.FamilyDeny(protected.Deny(decision.Grant, decision.Owner), decision.Families)
			require.Contains(t, login.PublishDeny, "notifications.envoy.mailbox.>")

			grant, built := core.KindGrant(row.kind, row.machine, false)
			require.True(t, built)
			hub := operatorMade()
			hub.Users = []core.User{grantedUser(t, "example-user", core.WithProtectedConsumerDenies(grant, protected, row.owner)), authService()}
			hub.NoAuthUser = ""
			text, err := hub.Render(hubHeader)
			require.NoError(t, err)
			file := renderedPublishRules(t, text)["example-user"]
			require.ElementsMatch(t, login.PublishDeny, slices.Concat(file.Deny, row.loginAlone))
		})
	}
}
