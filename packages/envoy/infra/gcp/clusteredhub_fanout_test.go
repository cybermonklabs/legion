package gcp_test

import (
	"slices"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// fanoutDenies deny a static user each call that changes what fan-out keeps or takes a message from it.
func fanoutDenies() []string {
	var denies []string
	for _, call := range natsgrant.FanoutCalls() {
		denies = append(denies, call.Subject)
	}
	return denies
}

// usersOfEachInput are a hub's users by the input that chooses their kind. The first user of permissions
// publishes every subject but those that each step refuses to it for another reason than fan-out. The
// second one has the rules of the login that moves a leader, which repairs a hub, and no deny: a step that
// refused it would take that login from the hub.
func usersOfEachInput(t *testing.T) map[string][]gcp.NATSUserArgs {
	t.Helper()
	user := func(name string, choose func(u *gcp.NATSUserArgs)) gcp.NATSUserArgs {
		_, key := testnats.User(t)
		u := gcp.NATSUserArgs{Name: name, NKey: key}
		choose(&u)
		return u
	}
	return map[string][]gcp.NATSUserArgs{
		"machineId": {user("static-host", func(u *gcp.NATSUserArgs) { u.MachineID = pulumi.StringRef(u.Name) })},
		"listenerMachineId": {
			user("static-listener", func(u *gcp.NATSUserArgs) { u.ListenerMachineID = pulumi.StringRef(u.Name) }),
			user("static-webhook", func(u *gcp.NATSUserArgs) { u.ListenerMachineID, u.GitHubWebhook = pulumi.StringRef(u.Name), true }),
		},
		"dispatchMachineId": {user("static-dispatch", func(u *gcp.NATSUserArgs) { u.DispatchMachineID = pulumi.StringRef(u.Name) })},
		"daemon":            {user("static-daemon", func(u *gcp.NATSUserArgs) { u.Daemon = true })},
		"clickHouse":        {user("static-clickhouse", func(u *gcp.NATSUserArgs) { u.ClickHouse = true })},
		"permissions": {
			user("static-everything", func(u *gcp.NATSUserArgs) {
				u.Permissions = &gcp.PermissionsArgs{
					Publish: nats.RulesArgs{Allow: []string{">"}, Deny: append(core.RequiredDenySubjects(),
						bus.CatchupSessionSubjects, "$JS.API.CONSUMER.CREATE.*", "$JS.API.CONSUMER.DURABLE.CREATE.>")},
					Subscribe: nats.RulesArgs{Allow: []string{"_INBOX.>"}},
				}
			}),
			user("static-step-down", func(u *gcp.NATSUserArgs) {
				rules := natsgrant.StepDown()
				u.Permissions = &gcp.PermissionsArgs{Publish: nats.RulesArgs{Allow: rules.Publish}, Subscribe: nats.RulesArgs{Allow: rules.Subscribe}}
			}),
		},
	}
}

// At each step, no static user of a hub that the component renders can change one of fan-out's stores or
// readers, or take a message from a reader, whichever input chooses its kind. A user whose own rules let
// it is refused by name, and passes with the denies in its rules or in staticPublishDeny. A clickHouse
// user is refused at each step. The logins of the auth service are judged in natscallout
// (TestNoLoginReachesFanoutButItsOwners).
func TestNoStaticUserReachesFanout(t *testing.T) {
	t.Parallel()
	byInput := usersOfEachInput(t)
	var users []gcp.NATSUserArgs
	for _, input := range gcp.UserInputs() {
		require.NotEmpty(t, byInput[input], "the test has no static user of the input %s", input)
		if input != "clickHouse" {
			users = append(users, byInput[input]...)
		}
	}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		render := func(change func(args *gcp.ClusteredNatsHubArgs)) ([]core.ConfUser, error) {
			args := clusteredArgs()
			args.Users, args.AuthCallout = append(slices.Clone(users), authServiceUser()), authCallout()
			for _, u := range users {
				args.ProtectedConsumers.ListenerMachineIDs = append(args.ProtectedConsumers.ListenerMachineIDs, u.Name)
			}
			args.AccountLayout = string(step)
			change(args)
			hub, err := gcp.ResolveClusteredNatsHub(args)
			if err != nil {
				return nil, err
			}
			return core.ConfUsers([]byte(hub.AuthConf))
		}
		withOwnDenies := func(args *gcp.ClusteredNatsHubArgs) {
			for i, u := range args.Users {
				if u.Name == "static-everything" {
					rules := *u.Permissions
					rules.Publish.Deny = append(slices.Clone(rules.Publish.Deny), fanoutDenies()...)
					args.Users[i].Permissions = &rules
				}
			}
		}
		for name, change := range map[string]func(args *gcp.ClusteredNatsHubArgs){
			"denies in the user's rules":  withOwnDenies,
			"denies in staticPublishDeny": func(args *gcp.ClusteredNatsHubArgs) { args.StaticPublishDeny = fanoutDenies() },
		} {
			t.Run(string(step)+"/"+name, func(t *testing.T) {
				t.Parallel()
				rendered, err := render(change)
				require.NoError(t, err)
				require.Len(t, rendered, len(users)+3, "the users above, the auth service's, the session user and the hub's own listener")
				for _, u := range rendered {
					require.NotNil(t, u.Publish, u.Name)
					require.Empty(t, natsgrant.FanoutCallsOf(natsgrant.Permissions{Publish: u.Publish.Allow, PublishDeny: u.Publish.Deny}), "the static user %s reaches what fan-out keeps", u.Name)
				}
				t.Logf("%s: %d static users", step, len(rendered))
			})
		}
		t.Run(string(step)+"/no denies", func(t *testing.T) {
			t.Parallel()
			_, err := render(func(*gcp.ClusteredNatsHubArgs) {})
			requireInputError(t, err, "accountLayout")
			require.ErrorContains(t, err, "fanout-static-user: CLIENTS: static/static-everything: ")
			require.ErrorContains(t, err, "staticPublishDeny")
			require.NotContains(t, err.Error(), "static-step-down")
		})
		t.Run(string(step)+"/clickHouse", func(t *testing.T) {
			t.Parallel()
			_, err := render(func(args *gcp.ClusteredNatsHubArgs) {
				withOwnDenies(args)
				args.Users = append(args.Users, byInput["clickHouse"]...)
			})
			require.ErrorContains(t, err, "is a static clickHouse user, which no layout step places")
		})
	}
}
