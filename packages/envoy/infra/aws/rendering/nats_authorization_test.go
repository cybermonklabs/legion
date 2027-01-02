package rendering_test

import (
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func authServiceUser() rendering.NatsUser {
	return rendering.NatsUser{
		Name: "example-auth", NKey: "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4", HasSeed: true,
		Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
	}
}

func authCallout() *core.AuthCallout {
	return &core.AuthCallout{
		Issuer:      "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G",
		XKey:        "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL",
		ServiceUser: "example-auth",
	}
}

func TestAWSAuthorizationWithoutTheAuthServiceIsRefused(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]*rendering.NatsAuthorization{
		"no authorization":            nil,
		"an empty authorization":      {},
		"users without a callout":     {Users: []rendering.NatsUser{authServiceUser()}},
		"privateProjects, no callout": {Users: []rendering.NatsUser{authServiceUser()}, PrivateProjects: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := refused.Core()
			var refusal *core.InputError
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, "authorization", refusal.Input, "the operator renderer maps this input to --authorization-file")
			require.ErrorContains(t, err, "authorization: callout is required: a session gets its messages only through a login that the auth service gives it")
		})
	}
	for _, privateProjects := range []bool{false, true} {
		auth, err := (&rendering.NatsAuthorization{
			Users: []rendering.NatsUser{authServiceUser()}, Callout: authCallout(), PrivateProjects: privateProjects,
		}).Core()
		require.NoError(t, err, "control: the same hub with the auth service, privateProjects %t", privateProjects)
		_, err = rendering.NatsLaunch(auth, nil, []string{"--jetstream"}, "/tmp/nats-server.conf")
		require.NoError(t, err)
	}
}

func TestRenderedDaemonCannotCreateAnotherListenersDurable(t *testing.T) {
	t.Parallel()
	const rate = "notifications.envoy.github_rate._none.trial"
	const protected = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-other"
	seed, key := testnats.User(t)
	observerSeed, observerKey := testnats.User(t)
	args := rendering.NatsAuthorization{
		Users: []rendering.NatsUser{
			{Name: "trial-daemon", NKey: key, Daemon: true},
			{
				Name: "trial-observer", NKey: observerKey, HasSeed: true,
				Publish:   &core.Rules{Allow: []string{rate}},
				Subscribe: &core.Rules{Allow: []string{rate, protected}},
			},
			authServiceUser(),
		},
		Callout:            authCallout(),
		ProtectedConsumers: &rendering.NatsProtectedConsumers{Projects: []string{"INFRA"}, ListenerMachineIDs: []string{"other"}},
	}
	auth, err := args.Core()
	require.NoError(t, err)
	t.Run("the same request is admitted when the protected deny is absent", func(t *testing.T) {
		broken := *auth
		broken.Users = slices.Clone(auth.Users)
		broken.Users[0].Publish = &core.Rules{Allow: auth.Users[0].Publish.Allow}
		address := startAuthorizationServer(t, broken, observerSeed)
		observer := listenForSubjects(t, address, observerSeed, protected)
		daemon := dialWithSeed(t, address, seed)
		require.NoError(t, daemon.Publish(protected, []byte("control")))
		msg := testwait.Receive(t, "the observed control request", observer)
		require.Equal(t, protected, msg.Subject)
	})
	t.Run("the rendered grant sends rate events and refuses the protected request", func(t *testing.T) {
		address := startAuthorizationServer(t, *auth, observerSeed)
		observed := listenForSubjects(t, address, observerSeed, rate, protected)
		refusals := make(chan error, 2)
		daemon := dialWithSeed(t, address, seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			refusals <- err
		}))
		require.NoError(t, daemon.Publish(rate, []byte("control")))
		msg := testwait.Receive(t, "the daemon's allowed rate publication", observed)
		require.Equal(t, rate, msg.Subject)
		require.Equal(t, "control", string(msg.Data))

		require.NoError(t, daemon.Publish(protected, nil))
		err := testwait.Receive(t, "the server's refusal of the protected consumer request", refusals)
		require.ErrorIs(t, err, natsgo.ErrPermissionViolation)
		require.ErrorContains(t, err, protected)
	})
}

func TestEachAWSRefusalNamesTheAuthorizationKeysOfItsRemedy(t *testing.T) {
	t.Parallel()
	const hostKey = "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO"
	host := func() rendering.NatsUser {
		return rendering.NatsUser{
			Name: "example-host", NKey: hostKey, HasSeed: true,
			Publish: &core.Rules{Allow: []string{"envoy.example.>"}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
		}
	}
	beside := func(edit func(*rendering.NatsUser)) rendering.NatsUser {
		u := host()
		edit(&u)
		return u
	}
	authService, callout := authServiceUser(), authCallout()
	withAuthService := func(a rendering.NatsAuthorization) rendering.NatsAuthorization {
		a.Users, a.Callout = append(a.Users, authService), callout
		return a
	}
	private := func(service rendering.NatsUser) rendering.NatsAuthorization {
		return rendering.NatsAuthorization{Users: []rendering.NatsUser{service}, Callout: callout, PrivateProjects: true}
	}
	hooks := "example-hooks"
	hooksProtected := &rendering.NatsProtectedConsumers{Projects: []string{"INFRA"}, ListenerMachineIDs: []string{hooks}}
	for _, row := range []struct {
		name            string
		refused, remedy rendering.NatsAuthorization
		want            string
	}{
		{
			name:    "no user, where aws:Authorization takes no listener",
			refused: rendering.NatsAuthorization{Callout: callout},
			remedy:  withAuthService(rendering.NatsAuthorization{Users: []rendering.NatsUser{host()}}),
			want:    "authorization: users: at least one user is required",
		},
		{
			name: "a keyed user that selects no grant",
			refused: withAuthService(rendering.NatsAuthorization{Users: []rendering.NatsUser{beside(func(u *rendering.NatsUser) {
				u.Publish, u.Subscribe = nil, nil
			})}}),
			remedy: withAuthService(rendering.NatsAuthorization{Users: []rendering.NatsUser{host()}}),
			want: "authorization: users[0]: name machineId, for its host's permission set, listenerMachineId, for a listener's own user, " +
				"dispatchMachineId, for Dispatch's, daemon, for the daemon's, clickHouse, for the event store's reader's, or publish and subscribe",
		},
		{
			name: "a machine id beside publish",
			refused: withAuthService(rendering.NatsAuthorization{Users: []rendering.NatsUser{beside(func(u *rendering.NatsUser) {
				u.MachineID, u.Subscribe = &u.Name, nil
			})}}),
			remedy: withAuthService(rendering.NatsAuthorization{Users: []rendering.NatsUser{host()}}),
			want:   "authorization: users[0]: machineId and publish are both set; name one",
		},
		{
			name: "a machine id beside subscribe",
			refused: withAuthService(rendering.NatsAuthorization{Users: []rendering.NatsUser{beside(func(u *rendering.NatsUser) {
				u.MachineID, u.Publish = &u.Name, nil
			})}}),
			remedy: withAuthService(rendering.NatsAuthorization{Users: []rendering.NatsUser{host()}}),
			want:   "authorization: users[0]: machineId and subscribe are both set; name one",
		},
		{
			name: "githubWebhook beside publish and subscribe",
			refused: withAuthService(rendering.NatsAuthorization{ProtectedConsumers: hooksProtected, Users: []rendering.NatsUser{beside(func(u *rendering.NatsUser) {
				u.Name, u.GitHubWebhook = hooks, true
			})}}),
			remedy: withAuthService(rendering.NatsAuthorization{ProtectedConsumers: hooksProtected, Users: []rendering.NatsUser{beside(func(u *rendering.NatsUser) {
				u.Name, u.GitHubWebhook, u.Publish, u.Subscribe, u.ListenerMachineID = hooks, true, nil, nil, &hooks
			})}}),
			want: "authorization: users[0].githubWebhook is set beside publish; it names the listener that receives GitHub's webhook, so only a listenerMachineId user takes it",
		},
		{
			name: "githubWebhook on a pending user",
			refused: withAuthService(rendering.NatsAuthorization{Users: []rendering.NatsUser{
				host(), {Name: "example-pending", HasSeed: true, GitHubWebhook: true},
			}}),
			remedy: withAuthService(rendering.NatsAuthorization{Users: []rendering.NatsUser{
				host(), {Name: "example-pending", HasSeed: true},
			}}),
			want: "authorization: users[1].githubWebhook is set on a pending user (no nkey); it names the listener that receives GitHub's webhook, so only a listenerMachineId user takes it",
		},
		{
			name:    "private projects with a machineId user as the callout's service user",
			refused: private(rendering.NatsUser{Name: "example-auth", NKey: authService.NKey, HasSeed: true, MachineID: &callout.ServiceUser}),
			remedy:  private(authService),
			want: `authorization: privateProjects: callout.serviceUser "example-auth" names users[0], a machineId user, whose seed its client stores; ` +
				"the auth service connects as a user of its own that sets publish and subscribe",
		},
		{
			name:    "private projects with a pending user as the callout's service user",
			refused: private(rendering.NatsUser{Name: "example-auth", HasSeed: true}),
			remedy:  private(authService),
			want: `authorization: privateProjects: callout.serviceUser "example-auth" names users[0], a pending user (no nkey), whose seed its client stores; ` +
				"the auth service connects as a user of its own that sets publish and subscribe",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := row.refused.Core()
			require.EqualError(t, err, row.want)
			var refusal *core.InputError
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, "authorization", refusal.Input, "the operator renderer maps this input to --authorization-file")

			auth, err := row.remedy.Core()
			require.NoError(t, err, "the remedy the refusal names")
			_, err = rendering.NatsLaunch(auth, nil, []string{"--jetstream"}, "/tmp/nats-server.conf")
			require.NoError(t, err, "the remedy the refusal names renders")
		})
	}
}

func startAuthorizationServer(t *testing.T, auth core.Authorization, seed string) string {
	t.Helper()
	config, err := auth.AWSConfig(nil)
	require.NoError(t, err)
	_, address := testnats.StartConfig(t, config, nil, false, testnats.AwaitSeed(seed))
	return address
}

func listenForSubjects(t *testing.T, address, seed string, subjects ...string) <-chan *natsgo.Msg {
	t.Helper()
	observed := make(chan *natsgo.Msg, len(subjects))
	observer := dialWithSeed(t, address, seed)
	for _, subject := range subjects {
		_, err := observer.ChanSubscribe(subject, observed)
		require.NoError(t, err)
	}
	require.NoError(t, observer.FlushWithContext(testnats.Context(t)))
	return observed
}

func dialWithSeed(t *testing.T, address, seed string, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, address, seed, options...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}
