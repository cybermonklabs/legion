package gcp_test

import (
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

const (
	dispatchPublicOrigin       = "https://dispatch.example.com"
	dispatchIAPAudience        = "/projects/123456789012/global/backendServices/1234567890123456789"
	dispatchPublicOriginGolden = "dispatch-pod-with-public-origin.golden"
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

const dispatchIAPAudienceRemoved = "iapAudience was removed: the component rendered it as DISPATCH_IDENTITY=iap and DISPATCH_IAP_AUDIENCE, " +
	"which the Dispatch server refuses at boot, so the app's pods would never start: under Identity-Aware Proxy Dispatch keeps no Google refresh token, " +
	"so it cannot see Google refuse a person's sign-in; unset iapAudience, and sign people in with Google through signInClientId, signInClientSecret and signInDomain"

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
			require.Empty(t, m.Registrations(), "nothing of Dispatch's registers")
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
