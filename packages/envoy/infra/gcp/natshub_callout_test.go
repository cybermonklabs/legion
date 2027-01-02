package gcp_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func calloutNatsHub() *gcp.NatsHubArgs {
	args := exampleArgs()
	args.Listener = nil
	return args
}

func calloutClusteredHub() *gcp.ClusteredNatsHubArgs { return withoutTailnet(clusteredArgs()) }

func calloutBlock(keys ...string) string {
	return "  auth_callout {\n" +
		`    issuer: "` + calloutIssuer + `"` + "\n" +
		`    auth_users: ["` + strings.Join(keys, `", "`) + `"]` + "\n" +
		`    xkey: "` + calloutXKey + `"` + "\n" +
		"  }\n"
}

const calloutPingLines = "# a replica of the auth service that answers nothing is dropped from the callout's queue group within 80 s\n" +
	"ping_interval: \"20s\"\n" +
	"ping_max: 2\n"

const privateProjectsTagLines = "# this hub is rendered with privateProjects: nats-server names this tag in each authorization request it sends the auth service\n" +
	`server_tags: ["envoy-private-projects"]` + "\n"

func otherXKey(t *testing.T) string {
	t.Helper()
	curve, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	key, err := curve.PublicKey()
	require.NoError(t, err)
	return key
}

// If this test fails because it is brittle, delete it.
func TestTheHubsRenderTheCalloutBlock(t *testing.T) {
	t.Parallel()
	conf, err := gcp.NatsHubAuthConf(calloutNatsHub())
	require.NoError(t, err)
	block := calloutBlock(keyA, keyB, keyC, keyD, keyAuth, keySessions)
	require.Contains(t, conf, "  ]\n"+block+"  timeout: 2\n}\n", "the callout and reloadable timeout follow the users inside the authorization block")
	require.Equal(t, 1, strings.Count(conf, "auth_callout"))

	s, err := gcp.ResolveClusteredNatsHub(calloutClusteredHub())
	require.NoError(t, err)
	require.Equal(t, conf, s.AuthConf, "the clustered hub renders the VM hub's authorization for the same users")
}

// A session gets its messages only through a login that the auth service gives it, so each hub that
// names no auth service is refused before it registers anything, whatever else it sets, and the
// refusal names the input that is missing. Each row's hub with its authCallout is taken.
func TestAHubWithoutTheAuthServiceIsRefused(t *testing.T) {
	t.Parallel()
	const want = "authCallout is required: a session gets its messages only through a login that the auth service gives it"
	for name, args := range map[string]*gcp.NatsHubArgs{
		"with a listener": exampleArgs(), "without a listener": calloutNatsHub(), "with privateProjects": privateNatsHub(),
	} {
		t.Run("gcp:NatsHub/"+name, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, gcp.ResolveNatsHub(args), "the same hub with the auth service")
			args.AuthCallout = nil
			err := gcp.ResolveNatsHub(args)
			requireInputError(t, err, "authCallout")
			require.ErrorContains(t, err, want)
			m, err := run(t, args, nil, true)
			require.ErrorContains(t, err, want)
			require.Equal(t, []string{gcpProviderType}, m.Types(), "nothing registered beyond the test's provider")
		})
	}
	setting := func(edit func(a *gcp.ClusteredNatsHubArgs)) *gcp.ClusteredNatsHubArgs {
		args := accountLayoutArgs()
		edit(args)
		return args
	}
	for name, args := range map[string]*gcp.ClusteredNatsHubArgs{
		"with a tailnet listener":    clusteredArgs(),
		"with no listener":           calloutClusteredHub(),
		"with a token listener":      tokenClusteredHub(clusteredListenerPlacements()[0].edit),
		"with privateProjects":       privateClusteredHub(),
		"with privateProjectsDaemon": privateHubWithDaemons(t),
		"with a websocket": setting(func(a *gcp.ClusteredNatsHubArgs) {
			a.Websocket = &gcp.ClusteredHubWebsocketArgs{Hostname: "nats.internal.example", TLSSecretName: "nats-websocket-tls"}
		}),
		"with streamsOperatorMade": setting(func(a *gcp.ClusteredNatsHubArgs) { a.StreamsOperatorMade = pulumi.BoolRef(true) }),
		"with accountLayout":       setting(func(a *gcp.ClusteredNatsHubArgs) { a.AccountLayout = string(natslayout.StepFirstHold) }),
		"with loginLevel":          setting(func(a *gcp.ClusteredNatsHubArgs) { a.LoginLevel = pulumi.IntRef(1) }),
	} {
		t.Run("gcp:ClusteredNatsHub/"+name, func(t *testing.T) {
			t.Parallel()
			_, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err, "the same hub with the auth service")
			args.AuthCallout = nil
			_, err = gcp.ResolveClusteredNatsHub(args)
			requireInputError(t, err, "authCallout")
			require.ErrorContains(t, err, want)
			m, err := runClustered(t, "example-clustered-hub", args, nil)
			require.ErrorContains(t, err, want)
			require.Empty(t, m.Registrations(), "nothing registered")
		})
	}
	for _, dryRun := range []bool{true, false} {
		t.Run(fmt.Sprintf("through the provider/preview=%t", dryRun), func(t *testing.T) {
			t.Parallel()
			inputs := plainInputs()
			inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
			delete(inputs, "authCallout")
			m, _, err := construct(t, inputs, dryRun)
			require.ErrorContains(t, err, hubType+" example-hub: "+want)
			require.Empty(t, m.Types())

			inputs = clusteredPlainInputs()
			delete(inputs, "tailnet")
			inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
			delete(inputs, "authCallout")
			m, _, err = constructClustered(t, inputs, dryRun)
			require.ErrorContains(t, err, clusteredHubType+" example-clustered-hub: "+want)
			require.Empty(t, m.Types())
		})
	}
}

func clusteredListenerPlacements() []struct {
	name string
	edit func(a *gcp.ClusteredNatsHubArgs)
} {
	return []struct {
		name string
		edit func(a *gcp.ClusteredNatsHubArgs)
	}{
		{"gcp:ClusteredNatsHub's tailnet.listener", func(a *gcp.ClusteredNatsHubArgs) {
			full := clusteredArgs()
			a.Tailnet, a.TailnetAuthKey = full.Tailnet, full.TailnetAuthKey
		}},
		{"gcp:ClusteredNatsHub's own listener", func(a *gcp.ClusteredNatsHubArgs) {
			full := clusteredArgs()
			standaloneListener(full)
			a.Listener = full.Listener
		}},
	}
}

// If this test fails because it is brittle, delete it.
func TestAHubBehindTheAuthServiceKeepsItsSeededListener(t *testing.T) {
	t.Parallel()
	block := calloutBlock(keyA, keyB, keyC, keyD, keyAuth, keyListener, keySessions)
	t.Run("gcp:NatsHub", func(t *testing.T) {
		args := calloutNatsHub()
		args.Listener = exampleArgs().Listener
		conf, err := gcp.NatsHubAuthConf(args)
		require.NoError(t, err)
		require.Contains(t, conf, "  ]\n"+block+"  timeout: 2\n}\n", "the listener's key is in auth_users, after the users' and before the session user's")
		m, err := run(t, args, nil, true)
		require.NoError(t, err)
		require.Contains(t, m.Types(), hubType)
	})
	for _, placement := range clusteredListenerPlacements() {
		t.Run(placement.name, func(t *testing.T) {
			args := calloutClusteredHub()
			placement.edit(args)
			s, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			require.Contains(t, s.AuthConf, "  ]\n"+block+"  timeout: 2\n}\n", "the listener's key is in auth_users, after the users' and before the session user's")
			m, err := runClustered(t, "example-clustered-hub", args, nil)
			require.NoError(t, err)
			require.Contains(t, m.Types(), clusteredHubType)
			sum := sha256.Sum256([]byte(block + calloutPingLines))
			require.Equal(t, hex.EncodeToString(sum[:]), podAnnotations(chartValues(t, m))["envoy-infra.sjawhar.dev/auth-callout"],
				"the pods' callout annotation is the digest of the callout's lines, the listener's key among them")
		})
	}
}

func renderedKeys(conf string) []string {
	var keys []string
	for _, line := range strings.Split(conf, "\n") {
		if _, rest, found := strings.Cut(line, `{"nkey": "`); found {
			key, _, _ := strings.Cut(rest, `"`)
			keys = append(keys, key)
		}
	}
	return keys
}

// The clustered hub narrows its static users only while streamsOperatorMade is true
// (core.Authorization.StreamsOperatorMade). Unset or false, auth.conf's users are byte for byte the
// same, and Dispatch's user keeps its stream creates; the VM hub, which has no such input, renders
// that text too (TestTheHubsRenderTheCalloutBlock). True, every static user but the auth service's
// renders natsgrant.ForCallout of its rules, and Dispatch's user holds no stream create. That holds
// wherever the session listener is declared (clusteredListenerPlacements), and on a hub with no
// session listener, which takes the input for its static users alone.
//
// Controls: core's renderedPublish narrowing whenever a callout is present; the unset rows fail on
// Dispatch's user. The hub leaving the input out of its authorization (newClusteredHubSettings); the
// true rows fail on the first narrowed user. The refusal of the input without a session listener;
// the hub with no listener fails on it.
func TestAClusteredHubNarrowsItsStaticUsersOnlyWithStreamsOperatorMade(t *testing.T) {
	t.Parallel()
	usersOf := func(t *testing.T, conf string) string {
		t.Helper()
		users, _, found := strings.Cut(conf, "\n  ]\n")
		require.True(t, found, "no users list in %q", conf)
		return users
	}
	streamCreate := func(entry string) bool { return strings.HasPrefix(entry, "$JS.API.STREAM.CREATE.") }
	placements := append(clusteredListenerPlacements(), struct {
		name string
		edit func(a *gcp.ClusteredNatsHubArgs)
	}{"no session listener", func(*gcp.ClusteredNatsHubArgs) {}})
	for _, placement := range placements {
		t.Run(placement.name, func(t *testing.T) {
			authConf := func(t *testing.T, made *bool) string {
				t.Helper()
				args := calloutClusteredHub()
				placement.edit(args)
				args.StreamsOperatorMade = made
				s, err := gcp.ResolveClusteredNatsHub(args)
				require.NoError(t, err)
				return s.AuthConf
			}
			unset := authConf(t, nil)
			require.Equal(t, usersOf(t, unset), usersOf(t, authConf(t, pulumi.BoolRef(false))),
				"streamsOperatorMade false renders other static users than unset")
			require.True(t, slices.ContainsFunc(renderedPublish(t, unset, keyC).Allow, streamCreate),
				"streamsOperatorMade unset narrowed Dispatch's user beside the callout")

			made := authConf(t, pulumi.BoolRef(true))
			keys := renderedKeys(unset)
			require.Equal(t, keys, renderedKeys(made))
			require.Contains(t, keys, keyAuth)
			for _, key := range keys {
				want := renderedPublish(t, unset, key)
				if key != keyAuth {
					narrowed := natsgrant.ForCallout(natsgrant.Permissions{Publish: want.Allow, PublishDeny: want.Deny})
					want = core.Rules{Allow: narrowed.Publish, Deny: narrowed.PublishDeny}
				}
				require.Equal(t, want, renderedPublish(t, made, key), "the user of key %s with streamsOperatorMade true", key)
			}
			require.False(t, slices.ContainsFunc(renderedPublish(t, made, keyC).Allow, streamCreate),
				"Dispatch's user holds a stream create with streamsOperatorMade true")
		})
	}
}

func TestAHubRefusesACalloutCoreRefuses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(c *nats.AuthCalloutArgs)
		want string
	}{
		{"an issuer that is a user key", func(c *nats.AuthCalloutArgs) { c.Issuer = keyA }, "authCallout: callout.issuer is not an account public key"},
		{"an xkey that is an account key", func(c *nats.AuthCalloutArgs) { c.XKey = calloutIssuer }, "authCallout: callout.xkey is not a curve public key"},
		{"no xkey", func(c *nats.AuthCalloutArgs) { c.XKey = "" }, "authCallout: callout.xkey is required: without it nats-server sends each connecting client's token to the auth service unsealed"},
		{"a service user naming nobody", func(c *nats.AuthCalloutArgs) { c.ServiceUser = "example-nobody" }, `authCallout: callout.serviceUser "example-nobody" names no keyed user`},
		{"the session user as the service user", func(c *nats.AuthCalloutArgs) { c.ServiceUser = "example-sessions" }, `authCallout: callout.serviceUser "example-sessions" is noAuthUser`},
	} {
		t.Run(row.name, func(t *testing.T) {
			vm := calloutNatsHub()
			row.edit(vm.AuthCallout)
			clustered := calloutClusteredHub()
			row.edit(clustered.AuthCallout)
			_, clusteredErr := gcp.ResolveClusteredNatsHub(clustered)
			for _, err := range []error{gcp.ResolveNatsHub(vm), clusteredErr} {
				var input *core.InputError
				require.ErrorAs(t, err, &input)
				require.Equal(t, "authCallout", input.Input, "%v", err)
				require.ErrorContains(t, err, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubRollsThePodsForACalloutChange(t *testing.T) {
	t.Parallel()
	annotation := func(t *testing.T, args *gcp.ClusteredNatsHubArgs) any {
		t.Helper()
		return podAnnotations(chartValues(t, runClusteredHub(t, args)))["envoy-infra.sjawhar.dev/auth-callout"]
	}
	digest := func(lines string) string {
		sum := sha256.Sum256([]byte(lines))
		return hex.EncodeToString(sum[:])
	}
	before := annotation(t, calloutClusteredHub())
	block := calloutBlock(keyA, keyB, keyC, keyD, keyAuth, keySessions)
	require.Equal(t, digest(block+calloutPingLines), before)
	require.NotEqual(t, digest(block), before,
		"the ping lines are in the digest, so a hub whose auth.conf had the callout without them rolls its pods to take them")

	args := calloutClusteredHub()
	args.AuthCallout.XKey = otherXKey(t)
	require.NotEqual(t, before, annotation(t, args), "another xkey rolls the pods")

	_, added := testnats.User(t)
	args = calloutClusteredHub()
	args.Users = append(args.Users, gcp.NATSUserArgs{Name: "example-host-b", NKey: added, MachineID: pulumi.StringRef("example-host-b")})
	require.Equal(t, digest(calloutBlock(keyA, keyB, keyC, keyD, keyAuth, added, keySessions)+calloutPingLines), annotation(t, args),
		"an added user's key in auth_users rolls the pods")

	args = calloutClusteredHub()
	args.Users[1].Permissions.Publish.Allow = []string{"notifications.>"}
	require.Equal(t, before, annotation(t, args), "a grant change alone leaves the callout's lines, and the pods, as they were")

	public := privateClusteredHub()
	public.PrivateProjects = false
	untagged := annotation(t, public)
	tagged := annotation(t, privateClusteredHub())
	require.Equal(t, digest(calloutBlock(keyAuth)+calloutPingLines+privateProjectsTagLines), tagged,
		"setting privateProjects rolls the pods to take the server tag")
	require.NotEqual(t, untagged, tagged, "privateProjects leaves the pods' annotation as it was, so the tag would reach no running server")
	require.Equal(t, digest(calloutBlock(keyAuth)+calloutPingLines), untagged,
		"removing privateProjects rolls the pods back to the untagged lines")
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubPinsTheRoutesPingBesideACallout(t *testing.T) {
	t.Parallel()
	cluster := chartValues(t, runClusteredHub(t, calloutClusteredHub()))["config"].(map[string]any)["cluster"].(map[string]any)
	require.Equal(t, map[string]any{"ping_interval": "30s", "ping_max": 2.0}, cluster["merge"])
}
