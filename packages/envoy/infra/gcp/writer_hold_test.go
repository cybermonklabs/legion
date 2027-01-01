package gcp_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func renderedObjects(m *pulumitest.Mocks) map[string]any {
	objects := map[string]any{}
	for _, r := range m.Registrations() {
		objects[r.Type+"::"+r.Name] = normalizedProperty(resource.NewObjectProperty(r.Inputs))
	}
	return objects
}

func heldDeployment(t *testing.T, rendered any) map[string]any {
	t.Helper()
	held := maps.Clone(rendered.(map[string]any))
	metadata := maps.Clone(held["metadata"].(map[string]any))
	require.NotContains(t, metadata, "annotations", "the Deployment carried no annotation before the hold")
	metadata["annotations"] = map[string]any{"pulumi.com/skipAwait": "true"}
	held["metadata"] = metadata
	spec := maps.Clone(held["spec"].(map[string]any))
	spec["strategy"] = map[string]any{"type": "Recreate"}
	held["spec"] = spec
	return held
}

func requireRecreatedWithNoRollingUpdate(t *testing.T, rendered map[string]any, key string) {
	t.Helper()
	strategy := rendered[key].(map[string]any)["spec"].(map[string]any)["strategy"].(map[string]any)
	require.Equal(t, "Recreate", strategy["type"], key)
	require.NotContains(t, strategy, "rollingUpdate", "%s renders no rollingUpdate under Recreate", key)
}

var clusteredListenerPlaces = []struct {
	path string
	at   func(*gcp.ClusteredNatsHubArgs) *gcp.ClusteredHubListenerArgs
}{
	{"tailnet.listener", listener},
	{"listener", ownListener},
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerReplaceUnderHold(t *testing.T) {
	t.Parallel()
	listenerKey := deploymentType + "::" + clusteredListenerName
	for _, place := range clusteredListenerPlaces {
		args := clusteredArgs()
		place.at(args)
		base := renderedObjects(runClusteredHub(t, args))
		require.Contains(t, base, listenerKey)
		require.Equal(t, map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxUnavailable": 0.0, "maxSurge": 1.0}},
			base[listenerKey].(map[string]any)["spec"].(map[string]any)["strategy"], "the listener rolls outside the hold")
		t.Run(place.path+" held", func(t *testing.T) {
			args := clusteredArgs()
			place.at(args).ReplaceUnderHold = true
			held := renderedObjects(runClusteredHub(t, args))
			want := maps.Clone(base)
			want[listenerKey] = heldDeployment(t, base[listenerKey])
			require.Equal(t, want, held)
			requireRecreatedWithNoRollingUpdate(t, held, listenerKey)
		})
		t.Run(place.path+" not held", func(t *testing.T) {
			args := clusteredArgs()
			place.at(args).ReplaceUnderHold = false
			require.Equal(t, base, renderedObjects(runClusteredHub(t, args)))
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestDispatchReplaceUnderHold(t *testing.T) {
	t.Parallel()
	creators := []string{deploymentType + "::example-dispatch", deploymentType + "::example-dispatch-listener"}
	for _, row := range []struct {
		name     string
		replicas int
	}{{"at one replica", 1}, {"at two replicas", 2}} {
		scaled := func() *gcp.DispatchArgs {
			args := dispatchArgs()
			args.Replicas, args.ListenerReplicas = pulumi.IntRef(row.replicas), pulumi.IntRef(row.replicas)
			return args
		}
		baseMocks, err := runDispatch(t, scaled(), true)
		require.NoError(t, err)
		base := renderedObjects(baseMocks)
		t.Run(row.name+" held", func(t *testing.T) {
			args := scaled()
			args.ReplaceUnderHold = true
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			want := maps.Clone(base)
			for _, key := range creators {
				require.Contains(t, base, key)
				want[key] = heldDeployment(t, base[key])
			}
			held := renderedObjects(m)
			require.Equal(t, want, held)
			for _, key := range creators {
				requireRecreatedWithNoRollingUpdate(t, held, key)
			}
			requireAppAwaitCoversItsStart(t, m)
		})
		t.Run(row.name+" not held", func(t *testing.T) {
			args := scaled()
			args.ReplaceUnderHold = false
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, base, renderedObjects(m))
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestProductionRenderTakesTheHoldInputsThroughConstruct(t *testing.T) {
	t.Parallel()
	base := prodRenderDocument(t, prodRenderShapes())
	with := func(hold bool) []prodRenderShape {
		shapes := prodRenderShapes()
		for _, shape := range shapes {
			switch {
			case shape.typ == "envoy-infra:gcp:Dispatch":
				shape.inputs["replaceUnderHold"] = property.New(hold)
			case shape.typ == "envoy-infra:gcp:ClusteredNatsHub" && shape.inputs["tailnet"].IsMap():
				tailnet := shape.inputs["tailnet"].AsMap().AsMap()
				listener := tailnet["listener"].AsMap().AsMap()
				listener["replaceUnderHold"] = property.New(hold)
				tailnet["listener"] = prodRenderObject(listener)
				shape.inputs["tailnet"] = prodRenderObject(tailnet)
			}
		}
		return shapes
	}
	require.Equal(t, string(base), string(prodRenderDocument(t, with(false))), "the inputs at their defaults change nothing")
	changed := string(prodRenderDocument(t, with(true)))
	require.NotEqual(t, string(base), changed)
	for _, want := range []string{`"pulumi.com/skipAwait"`, `"Recreate"`} {
		require.Less(t, strings.Count(string(base), want), strings.Count(changed, want), "%s is rendered", want)
	}
}
