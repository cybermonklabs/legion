package gcp_test

import (
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	dispatchPublicOrigin       = "https://dispatch.example.com"
	dispatchIAPAudience        = "/projects/123456789012/global/backendServices/1234567890123456789"
	dispatchPublicOriginGolden = "dispatch-pod-with-public-origin.golden"
	dispatchIAPGolden          = "dispatch-pod-with-iap.golden"
)

func dispatchPublicOriginArgs() *gcp.DispatchArgs {
	args := dispatchSandboxArgs()
	args.AllowedNamespaces = nil
	args.PublicOrigin = dispatchPublicOrigin
	for _, in := range dispatchSandboxSignInGroup {
		in.set(args)
	}
	return args
}

func dispatchIAPArgs() *gcp.DispatchArgs {
	args := dispatchSandboxArgs()
	args.AllowedNamespaces = nil
	args.PublicOrigin = dispatchPublicOrigin
	args.IapAudience = pulumi.String(dispatchIAPAudience)
	args.SignInDomain = "example.com"
	return args
}

func TestDispatchServesAtItsPublicOrigin(t *testing.T) {
	t.Parallel()
	args := dispatchPublicOriginArgs()
	settings, err := gcp.ResolveDispatch(args)
	require.NoError(t, err)
	require.Equal(t, dispatchPublicOrigin, settings.ServerURL)

	_, err = runDispatchWithProviders(t, "example-dispatch", args, newGCPProvider, newRandomProvider)
	require.NoError(t, err, "a Dispatch at publicOrigin declares no Tailscale Service, so it needs no tailscale provider")
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, dispatchSandboxGolden(t), dispatchRegistrations(m))
	requirePodGolden(t, m, "example-dispatch", dispatchPublicOriginGolden)
	env := appEnv(t, m)
	require.Equal(t, dispatchPublicOrigin, env["DISPATCH_SERVER_URL"])
	require.Equal(t, "example-client-id", env["DISPATCH_SIGNIN_CLIENT_ID"])
	require.NotContains(t, env, "DISPATCH_IDENTITY", "sign-in is Dispatch's default identity, so no mode is named")
	require.Empty(t, policyIngressRules(t, m, "example-dispatch", 0), "with no allowedNamespaces the deployment's entrance admits its own traffic")

	control := dispatchPublicOriginArgs()
	control.PublicOrigin = ""
	_, err = gcp.ResolveDispatch(control)
	require.ErrorContains(t, err, "signInClientId configures browser sign-in, which needs an https origin, the tailnet inputs' or publicOrigin")
}

func TestDispatchPublicOriginIsRenderedAsABrowserWritesIt(t *testing.T) {
	t.Parallel()
	args := dispatchPublicOriginArgs()
	args.PublicOrigin = "https://dispatch.example.com:8443/"
	settings, err := gcp.ResolveDispatch(args)
	require.NoError(t, err)
	require.Equal(t, "https://dispatch.example.com:8443", settings.ServerURL)
}

// If this test fails because it is brittle, delete it.
func TestDispatchRefusesAPublicOriginItCannotServe(t *testing.T) {
	t.Parallel()
	with := func(edit func(*gcp.DispatchArgs)) func() *gcp.DispatchArgs {
		return func() *gcp.DispatchArgs {
			args := dispatchPublicOriginArgs()
			edit(args)
			return args
		}
	}
	for _, row := range []struct {
		name, input string
		args        func() *gcp.DispatchArgs
		want        string
	}{
		{"no scheme", "publicOrigin", with(func(a *gcp.DispatchArgs) { a.PublicOrigin = "dispatch.example.com" }),
			"publicOrigin: must be an absolute http or https URL with no path, user, query or fragment, as an origin is (not echoed)"},
		{"a path", "publicOrigin", with(func(a *gcp.DispatchArgs) { a.PublicOrigin = "https://dispatch.example.com/dispatch" }),
			"publicOrigin: must be an absolute http or https URL with no path, user, query or fragment, as an origin is (not echoed)"},
		{"http", "publicOrigin", with(func(a *gcp.DispatchArgs) { a.PublicOrigin = "http://dispatch.example.com" }),
			"publicOrigin must be an https origin: Dispatch's session cookie, browser sign-in and IAP need TLS at it, as they do at the front door's name"},
		{"beside the tailnet inputs and iapAudience", "publicOrigin", func() *gcp.DispatchArgs {
			args := dispatchIAPArgs()
			setDispatchTailnetGroup(args)
			return args
		}, "publicOrigin is refused beside the tailnet inputs and iapAudience: behind the IAP door a browser reaches Dispatch through IAP alone, at publicOrigin, " +
			"and the front door would serve it at <hostname>.<tailnetDnsName> too, where no request carries IAP's signed header; unset publicOrigin and iapAudience, or unset the tailnet inputs"},
		{"an IP address with browser sign-in", "publicOrigin", with(func(a *gcp.DispatchArgs) { a.PublicOrigin = "https://10.0.0.1" }),
			"publicOrigin's host 10.0.0.1 is an IP address, which Google refuses as the host of an OAuth redirect URI, so browser sign-in at it could not complete: name the origin by a DNS name"},
		{"a single label with browser sign-in", "publicOrigin", with(func(a *gcp.DispatchArgs) { a.PublicOrigin = "https://dispatch" }),
			"publicOrigin's host dispatch is a single label, with no top-level domain on the public suffix list, which Google requires of an OAuth redirect URI's host, so browser sign-in at it could not complete"},
		{"natsInCluster unset", "natsInCluster", with(func(a *gcp.DispatchArgs) { a.NatsInCluster = nil }),
			"natsInCluster is required without the tailnet inputs: the pods reach a tailnet NATS hub only through the front door's SOCKS5 proxy, and no front door is built, so the hub must run in the cluster"},
		{"frontDoorReplicas", "frontDoorReplicas", with(func(a *gcp.DispatchArgs) { a.FrontDoorReplicas = pulumi.IntRef(2) }),
			"frontDoorReplicas sizes a front door, which is not built without the tailnet inputs: unset it, or set the tailnet inputs"},
		{"frontDoorPdbMinAvailable", "frontDoorPdbMinAvailable", with(func(a *gcp.DispatchArgs) { a.FrontDoorPdbMinAvailable = pulumi.IntRef(1) }),
			"frontDoorPdbMinAvailable covers a front door, which is not built without the tailnet inputs: unset it, or set the tailnet inputs"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := gcp.ResolveDispatch(row.args())
			require.EqualError(t, err, row.want)
			requireInputError(t, err, row.input)
		})
	}
	args := dispatchPublicOriginArgs()
	for _, in := range dispatchSandboxSignInGroup {
		switch in.input {
		case "signInClientId":
			args.SignInClientId = ""
		case "signInClientSecret":
			args.SignInClientSecret = nil
		case "signInDomain":
			args.SignInDomain = ""
		}
	}
	args.PublicOrigin = "https://10.0.0.1"
	_, err := gcp.ResolveDispatch(args)
	require.NoError(t, err)
}

func TestDispatchRendersTheIAPDoor(t *testing.T) {
	t.Parallel()
	_, err := runDispatchWithProviders(t, "example-dispatch", dispatchIAPArgs(), newGCPProvider, newRandomProvider)
	require.NoError(t, err, "the IAP door declares no Tailscale Service, so it needs no tailscale provider")
	m, err := runDispatch(t, dispatchIAPArgs(), true)
	require.NoError(t, err)
	requirePodGolden(t, m, "example-dispatch", dispatchIAPGolden)
	env := appEnv(t, m)
	require.Equal(t, "iap", env["DISPATCH_IDENTITY"])
	require.Equal(t, dispatchIAPAudience, env["DISPATCH_IAP_AUDIENCE"])
	require.Equal(t, "example.com", env["DISPATCH_SIGNIN_DOMAIN"])
	require.Equal(t, dispatchPublicOrigin, env["DISPATCH_SERVER_URL"])
	requireRightAfter(t, m, "DISPATCH_PUSH_VAPID_KEY", "DISPATCH_IDENTITY")
	requireRightAfter(t, m, "DISPATCH_IDENTITY", "DISPATCH_IAP_AUDIENCE")
	requireRightAfter(t, m, "DISPATCH_IAP_AUDIENCE", "DISPATCH_SIGNIN_DOMAIN")
	requireRightAfter(t, m, "DISPATCH_SIGNIN_DOMAIN", "DISPATCH_SERVER_URL")
	for name := range env {
		if name != "DISPATCH_SIGNIN_DOMAIN" {
			require.False(t, strings.HasPrefix(name, "DISPATCH_SIGNIN_"), "%s configures Google sign-in beside IAP", name)
		}
	}
	require.ElementsMatch(t, []string{"DATABASE_URL", "DISPATCH_AGENT_TOKEN", "DISPATCH_SIGNING_KEY", "DISPATCH_PUSH_VAPID_KEY"}, secretDataKeys(dispatchSecretData(t, m)))
	require.Equal(t, dispatchSandboxGolden(t), dispatchRegistrations(m))
}

func TestDispatchRefusesWhatTheIAPDoorCannotServe(t *testing.T) {
	t.Parallel()
	const needsOrigin = "iapAudience needs publicOrigin: IAP runs on the deployment's own load balancer, which serves Dispatch at that origin, " +
		"and no request through the tailnet front door or into the sandbox carries IAP's signed header; set publicOrigin, or unset iapAudience"
	clientRefusal := func(input string) string {
		return input + " configures Google sign-in, which iapAudience replaces: IAP signs a person in and Dispatch names them from IAP's signed header, " +
			"so it runs no sign-in of its own; unset " + input + ", or unset iapAudience"
	}
	with := func(edit func(*gcp.DispatchArgs)) func() *gcp.DispatchArgs {
		return func() *gcp.DispatchArgs {
			args := dispatchIAPArgs()
			edit(args)
			return args
		}
	}
	for _, row := range []struct {
		name, input string
		args        func() *gcp.DispatchArgs
		want        string
	}{
		{"in the sandbox", "iapAudience", func() *gcp.DispatchArgs {
			args := dispatchSandboxArgs()
			args.IapAudience = pulumi.String(dispatchIAPAudience)
			return args
		}, needsOrigin},
		{"behind the tailnet front door", "iapAudience", func() *gcp.DispatchArgs {
			args := dispatchArgs()
			args.IapAudience = pulumi.String(dispatchIAPAudience)
			return args
		}, needsOrigin},
		{"signInClientId", "signInClientId", with(func(a *gcp.DispatchArgs) { a.SignInClientId = "example-client-id" }), clientRefusal("signInClientId")},
		{"signInClientSecret", "signInClientSecret", with(func(a *gcp.DispatchArgs) { a.SignInClientSecret = pulumi.String("example-client-secret") }), clientRefusal("signInClientSecret")},
		{"signInClientSecretName", "signInClientSecretName", with(func(a *gcp.DispatchArgs) { a.SignInClientSecretName = "example-sign-in" }), clientRefusal("signInClientSecretName")},
		{"signInClientSecretKey", "signInClientSecretKey", with(func(a *gcp.DispatchArgs) { a.SignInClientSecretKey = "value" }), clientRefusal("signInClientSecretKey")},
		{"no signInDomain", "signInDomain", with(func(a *gcp.DispatchArgs) { a.SignInDomain = "" }),
			`signInDomain "" must be a lowercase DNS name with iapAudience: the Workspace domain whose accounts may use Dispatch, ` +
				"which Dispatch holds IAP's signed header's hd claim to and refuses to boot without"},
		{"an uppercase signInDomain", "signInDomain", with(func(a *gcp.DispatchArgs) { a.SignInDomain = "Example.com" }),
			`signInDomain "Example.com" must be a lowercase DNS name with iapAudience`},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := gcp.ResolveDispatch(row.args())
			require.ErrorContains(t, err, row.want)
			requireInputError(t, err, row.input)
		})
	}
	_, err := gcp.ResolveDispatch(dispatchIAPArgs())
	require.NoError(t, err, "the same door with nothing beside it")
}

func TestDispatchRefusesAnIAPAudienceOfAnotherFormOnceItResolves(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct{ name, audience, want string }{
		{"empty", "", `iapAudience "" must be the audience IAP signs for a load balancer's backend service`},
		{"an App Engine application's", "/projects/123456789012/apps/example-project", `iapAudience "/projects/123456789012/apps/example-project" must be`},
		{"a backend service by name", "/projects/123456789012/global/backendServices/example-dispatch", "must be the audience IAP signs"},
		{"a project id for its number", "/projects/example-project/global/backendServices/1234567890123456789", "must be the audience IAP signs"},
		{"a trailing slash", dispatchIAPAudience + "/", "must be the audience IAP signs"},
		{"a seed", "/projects/123456789012/global/backendServices/" + seed, "iapAudience holds an nkey seed (not echoed)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchIAPArgs()
			args.IapAudience = pulumi.String(row.audience)
			_, err := runDispatchWithProviders(t, "example-dispatch", args, newGCPProvider, newRandomProvider)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: ")
			require.ErrorContains(t, err, row.want)
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			requireInputError(t, err, "iapAudience")
		})
	}
}

func TestConstructTakesTheIAPAudienceFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := dispatchIAPConstructInputs()
	inputs["iapAudience"] = property.New(dispatchIAPAudience).WithDependencies([]resource.URN{upstream})
	m, response, err := constructDispatchWithProviders(t, inputs, false, dispatchIAPConstructProviders())
	require.NoError(t, err)
	url, ok := response.State.GetOk("url")
	require.True(t, ok)
	require.Equal(t, dispatchPublicOrigin, url.AsString())
	require.Equal(t, dispatchIAPAudience, appEnv(t, m)["DISPATCH_IAP_AUDIENCE"])
	require.Contains(t, m.Named(t, "kubernetes:apps/v1:Deployment", "example-dispatch").RPC.GetDependencies(), string(upstream),
		"the app waits for the resource the audience comes from")

	preview := dispatchIAPConstructInputs()
	preview["iapAudience"] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
	_, _, err = constructDispatchWithProviders(t, preview, true, dispatchIAPConstructProviders())
	require.NoError(t, err)
}

const dispatchIAPAudienceRemoved = "iapAudience was removed: Identity-Aware Proxy signs people in outside Dispatch, so Dispatch cannot see Google refuse their sign-in. Unset iapAudience and configure Google sign-in with signInClientId, signInClientSecret and signInDomain"

func TestDispatchRefusesTheRemovedIAPAudience(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		args func() *gcp.DispatchArgs
	}{
		{"at publicOrigin with signInDomain, where the component rendered it", dispatchIAPArgs},
		{"in the sandbox", dispatchSandboxArgs},
		{"behind the tailnet front door", dispatchArgs},
		{"under clusterOnly", dispatchClusterOnlyArgs},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := row.args()
			args.IapAudience = pulumi.String(dispatchIAPAudience)
			_, err := gcp.ResolveDispatch(args)
			require.EqualError(t, err, dispatchIAPAudienceRemoved)
			requireInputError(t, err, "iapAudience")
		})
	}
}

func TestConstructRefusesTheRemovedIAPAudienceInAPreview(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		value property.Value
	}{
		{"known", property.New(dispatchIAPAudience)},
		{"from another resource", property.New(property.Computed).WithDependencies([]resource.URN{upstream})},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchIAPConstructInputs()
			inputs["iapAudience"] = row.value
			m, _, err := constructDispatchWithProviders(t, inputs, true, dispatchIAPConstructProviders())
			require.ErrorContains(t, err, dispatchIAPAudienceRemoved)
			require.Empty(t, m.Registrations(), "nothing of Dispatch registers")
		})
	}
}

func dispatchIAPConstructInputs() map[string]property.Value {
	inputs := dispatchConstructInputs()
	for _, group := range [][]dispatchInput{dispatchSandboxTailnetGroup, dispatchSandboxSignInGroup} {
		for _, in := range group {
			delete(inputs, in.input)
		}
	}
	inputs["signInDomain"] = property.New("example.com")
	inputs["publicOrigin"] = property.New(dispatchPublicOrigin)
	inputs["natsUrl"] = property.New(inClusterNatsURL)
	inputs["natsSeedSecret"] = property.New("projects/example-project/secrets/example-nats-seed")
	return inputs
}

func dispatchIAPConstructProviders() map[tokens.Package]p.ProviderReference {
	providers := dispatchConstructProviders()
	delete(providers, "tailscale")
	return providers
}
