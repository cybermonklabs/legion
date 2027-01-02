package gcp_test

import (
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/testnats"
)

var upstream = resource.URN("urn:pulumi:s::p::example:index:Network::upstream")

func construct(t *testing.T, inputs map[string]property.Value, dryRun bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	m := newMocks()
	resp, err := pulumitest.Construct(t, m, hubType, "example-hub", inputs, dryRun, map[tokens.Package]p.ProviderReference{
		"gcp": {Urn: resource.URN("urn:pulumi:s::p::" + gcpProviderType + "::gcp-example"), ID: "gcp-example-id"},
	})
	return m, resp, err
}

func plainInputs() map[string]property.Value {
	return map[string]property.Value{
		"protectedConsumers": property.New(property.NewMap(map[string]property.Value{
			"projects":           stringArray("INFRA"),
			"listenerMachineIds": stringArray("example-hub", "envoy-hub", "example-dispatch", "example-host-a", "example-listener-a"),
		})),
		"users": property.New(property.NewArray([]property.Value{
			property.New(property.NewMap(map[string]property.Value{
				"name":              property.New("example-host-a"),
				"nkey":              property.New(keyA),
				"listenerMachineId": property.New("example-host-a"),
			})),
			property.New(property.NewMap(map[string]property.Value{
				"name": property.New("example-operator"),
				"nkey": property.New(keyB),
				"permissions": property.New(property.NewMap(map[string]property.Value{
					"publish": property.New(property.NewMap(map[string]property.Value{
						"allow": property.New(property.NewArray([]property.Value{property.New(">")})),
						"deny":  stringArray(core.RequiredDenySubjects()...),
					})),
					"subscribe": property.New(property.NewMap(map[string]property.Value{
						"allow": property.New(property.NewArray([]property.Value{property.New(">")})),
						"deny":  property.New(property.NewArray([]property.Value{property.New("$SYS.>")})),
					})),
				})),
			})),
			property.New(property.NewMap(map[string]property.Value{
				"name":              property.New("example-dispatch"),
				"nkey":              property.New(keyC),
				"dispatchMachineId": property.New("example-dispatch"),
			})),
			property.New(property.NewMap(map[string]property.Value{
				"name":              property.New("example-listener-a"),
				"nkey":              property.New(keyD),
				"listenerMachineId": property.New("example-listener-a"),
			})),
		})),
		"hostname":       property.New("example-hub"),
		"tailnetDnsName": property.New("example-tailnet.ts.net"),
		"tags":           property.New(property.NewArray([]property.Value{property.New("tag:example-host")})),
		"zone":           property.New("us-central1-a"),
		"natsImage":      property.New(natsImage),
		"tailscaleImage": property.New(tailscaleImage),
		"listener": property.New(property.NewMap(map[string]property.Value{
			"image":      property.New(listenerImage),
			"seedSecret": property.New(listenerSeed),
			"nkey":       property.New(keyListener),
		})),
		"sessionUser": property.New(property.NewMap(map[string]property.Value{
			"name": property.New("example-sessions"),
			"nkey": property.New(keySessions),
		})),
	}
}

func requireNatsURL(t *testing.T, resp p.ConstructResponse) {
	t.Helper()
	natsURL, ok := resp.State.GetOk("natsUrl")
	require.True(t, ok, "the hub's state holds natsUrl")
	require.False(t, natsURL.IsComputed(), "natsUrl is known: it comes from hostname alone")
	require.False(t, natsURL.Secret(), "natsUrl is no secret")
	require.Equal(t, "nats://example-hub:4222", natsURL.AsString())
}

func TestConstructTakesTheAuthKeyAndNetworkFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := plainInputs()
	inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true).WithDependencies([]resource.URN{upstream})
	inputs["network"] = property.New("example-network").WithDependencies([]resource.URN{upstream})
	inputs["subnetwork"] = property.New("example-subnetwork").WithDependencies([]resource.URN{upstream})
	m, resp, err := construct(t, inputs, false)
	require.NoError(t, err)

	requireChildren(t, m, constructURN, wantChildren(t, "example-network", "example-subnetwork"), nil)
	requireNatsURL(t, resp)
	for typ, field := range map[string]string{
		versionType:  "secretData",
		firewallType: "network",
		templateType: "networkInterfaces",
	} {
		require.Contains(t, m.One(t, typ).RPC.GetPropertyDependencies()[field].GetUrns(), string(upstream),
			"the %s's %s depends on the resource its input comes from", typ, field)
	}
}

func TestConstructTakesAnUnknownAuthKeyAndNetworkUnderPreview(t *testing.T) {
	t.Parallel()
	inputs := plainInputs()
	inputs["tailnetAuthKey"] = property.New(property.Computed).WithSecret(true).WithDependencies([]resource.URN{upstream})
	inputs["network"] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
	inputs["subnetwork"] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
	m, resp, err := construct(t, inputs, true)
	require.NoError(t, err)

	requireChildren(t, m, constructURN, wantChildren(t, "example-network", "example-subnetwork"),
		map[string][]string{firewallType: {"network"}, templateType: {"networkInterfaces"}})
	data, _ := pulumitest.Plain(m.One(t, versionType).Inputs["secretData"])
	require.True(t, data.IsComputed(), "the secret version's secretData is unknown, not %s", data.TypeString())
	requireNatsURL(t, resp)
}

func TestConstructRefusesASeedAsTheTailnetAuthKey(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for name, value := range map[string]string{
		"a seed":                  seed,
		"a lowercase seed":        strings.ToLower(seed),
		"a seed inside a tskey":   "tskey-auth-" + seed,
		"a seed split by hyphens": splitSeed(seed, "-"),
	} {
		t.Run(name, func(t *testing.T) {
			inputs := plainInputs()
			inputs["tailnetAuthKey"] = property.New(value).WithSecret(true).WithDependencies([]resource.URN{upstream})
			m, _, err := construct(t, inputs, false)
			require.ErrorContains(t, err, "envoy-infra:gcp:NatsHub example-hub: tailnetAuthKey: an nkey user seed, "+
				"which is never an input of the hub (not echoed)")
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			for _, r := range m.Registrations() {
				for _, s := range allStrings(resource.NewProperty(r.Inputs)) {
					require.NotContains(t, strings.ToUpper(s), seed, "%s %s holds the seed", r.Type, r.Name)
				}
			}
		})
	}
}

func TestConstructRefusesAUserOfAPlainMachineId(t *testing.T) {
	t.Parallel()
	for _, hub := range []string{"vm", "clustered"} {
		t.Run(hub, func(t *testing.T) {
			inputs, invoke := plainInputs(), construct
			if hub == "clustered" {
				inputs, invoke = clusteredPlainInputs(), constructClustered
				inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
			}
			inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
			inputs["users"] = property.New(property.NewArray([]property.Value{property.New(property.NewMap(map[string]property.Value{
				"name":      property.New("example-host-a"),
				"nkey":      property.New(keyA),
				"machineId": property.New("example-host-a"),
			}))}))
			m, _, err := invoke(t, inputs, false)
			require.ErrorContains(t, err, "users[0]: name listenerMachineId, for a listener's own user")
			require.ErrorContains(t, err, "a machineId selects no permission set")
			require.Empty(t, m.Types())
		})
	}
}

func TestConstructRefusesAPlainFieldFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := plainInputs()
	inputs["hostname"] = property.New("example-hub").WithDependencies([]resource.URN{upstream})
	inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
	m, _, err := construct(t, inputs, false)
	require.ErrorContains(t, err, "hostname")
	require.Empty(t, m.Types())
}

func TestProtectedConsumerHubRefusesAComputedInventory(t *testing.T) {
	t.Parallel()
	for _, hub := range []string{"vm", "clustered"} {
		t.Run(hub, func(t *testing.T) {
			inputs := plainInputs()
			invoke := construct
			if hub == "clustered" {
				inputs, invoke = clusteredPlainInputs(), constructClustered
				inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
			}
			inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
			inputs["protectedConsumers"] = inputs["protectedConsumers"].WithDependencies([]resource.URN{upstream})
			m, _, err := invoke(t, inputs, false)
			require.ErrorContains(t, err, "protectedConsumers")
			require.Empty(t, m.Types())
		})
	}
}
