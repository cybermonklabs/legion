package gcp_test

import (
	"slices"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
)

func recordedData(keys ...string) resource.PropertyMap {
	data := map[string]any{}
	for _, key := range keys {
		data[key] = "example"
	}
	return resource.PropertyMap{"data": resource.MakeSecret(resource.NewProperty(resource.NewPropertyMapFromMap(data)))}
}

func recordedVolumes(names ...string) resource.PropertyMap {
	volumes := []any{}
	for _, name := range names {
		volumes = append(volumes, map[string]any{"name": name})
	}
	return resource.NewPropertyMapFromMap(map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"volumes": volumes}}}})
}

// A hub has its accounts from its first start or never. So an update of the StatefulSet, or of the ConfigMap
// that the chart writes before it, fails where Pulumi's record of that object is of the other form, and also
// where the record does not show the form. The error names the case, the setting and the object, and no line of
// a file, and names the section of the guide that says what comes next. A hub that got its accounts while it ran
// looks in that record like one without them, so the error says for which of the two accountLayout stays set. A hub
// that keeps its form passes, and so does one of whose record a value is a secret.
func TestAHubKeepsTheFormOfItsFirstStart(t *testing.T) {
	t.Parallel()
	const without, with, neither = "shows this hub without accounts", "runs with accounts", "does not show whether"
	for name, hub := range map[string]struct {
		args *gcp.ClusteredNatsHubArgs
		form string
	}{"without accounts": {accountLayoutArgs(), without}, "with accounts": {firstHoldArgs(), with}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withChartChildren(t, hub.args, func(of func(typ, name string, given pulumi.ResourceOptions) pulumi.ResourceOptions) {
				for _, object := range []struct {
					typ, name, called string
					records           map[string][]resource.PropertyMap
				}{
					{configMapType, hubSharedConfig, "ConfigMap envoy/envoy-nats-config", map[string][]resource.PropertyMap{
						without: {recordedData("auth.conf", "nats.conf")},
						with:    {recordedData("nats.conf")},
						neither: {nil, {}, {"data": resource.NewProperty("example")}},
					}},
					{statefulSetType, hubStatefulSet, "StatefulSet envoy/envoy-nats", map[string][]resource.PropertyMap{
						without: {recordedVolumes("config", "pid")},
						with:    {recordedVolumes("hub-file", "pid"), recordedVolumes("pid", "hub-file")},
						neither: {nil, {}, {"spec": resource.NewProperty("example")}},
					}},
				} {
					hooks := of(object.typ, object.name, pulumi.ResourceOptions{}).Hooks
					require.NotNil(t, hooks, object.called)
					for form, records := range object.records {
						for _, record := range records {
							err := hooks.BeforeUpdate[0].Callback(&pulumi.ResourceHookArgs{Type: tokens.Type(object.typ), Name: object.name, OldInputs: record})
							if form == hub.form {
								require.NoError(t, err, "%s: %v", object.called, record)
								continue
							}
							require.ErrorContains(t, err, form, object.called)
							require.ErrorContains(t, err, object.called)
							require.ErrorContains(t, err, "accountLayout")
							if form == without {
								require.ErrorContains(t, err, "only where this hub's servers run without accounts")
								require.ErrorContains(t, err, "envoy-nats-config still holds auth.conf, do not unset it")
							}
							require.ErrorContains(t, err, `docs/nats-hub.md, "A file with accounts comes by a restart"`)
							require.NotContains(t, err.Error(), "example")
						}
					}
				}
			})
		})
	}
}

// Pulumi takes one hook of each name in a deploy. So two hubs of one name, in two clusters or in one, have hooks
// of their own: the stack gives them parents of different types, and nothing else tells them apart.
func TestTwoHubsOfOneNameHaveHooksOfTheirOwn(t *testing.T) {
	t.Parallel()
	var names []string
	m := newMocks()
	m.RegistrationError = func(registered pulumi.MockResourceArgs) error {
		if registered.TypeToken == chartType {
			for _, hook := range chartChild(registered, statefulSetType, hubStatefulSet, pulumi.ResourceOptions{}).Hooks.BeforeUpdate {
				names = append(names, hook.Name)
			}
		}
		return nil
	}
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		for _, typ := range []string{"example:index:First", "example:index:Second"} {
			parent := &pulumi.ResourceState{}
			if err := ctx.RegisterComponentResource(typ, "example", parent); err != nil {
				return err
			}
			if _, err := gcp.NewClusteredNatsHub(ctx, "example-clustered-hub", firstHoldArgs(), pulumi.Parent(parent)); err != nil {
				return err
			}
		}
		return nil
	}))
	slices.Sort(names)
	require.Len(t, names, 4)
	require.Len(t, slices.Compact(names), 4)
}

// The hook on the hub's form stands on the two objects that it has to guard, and comes before each other hook
// of theirs. The hooks that a stack gives the StatefulSet itself stay, on a hub with accounts and on one without.
func TestAHubKeepsTheHooksOfItsStack(t *testing.T) {
	t.Parallel()
	for name, args := range map[string]*gcp.ClusteredNatsHubArgs{"without accounts": accountLayoutArgs(), "with accounts": firstHoldArgs()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withChartChildren(t, args, func(of func(typ, name string, given pulumi.ResourceOptions) pulumi.ResourceOptions) {
				form := of(configMapType, hubSharedConfig, pulumi.ResourceOptions{}).Hooks.BeforeUpdate
				require.Len(t, form, 1)
				require.Nil(t, of(configMapType, "envoy-nats:envoy/example", pulumi.ResourceOptions{}).Hooks)

				create, update, after := &pulumi.ResourceHook{Name: "create"}, &pulumi.ResourceHook{Name: "update"}, &pulumi.ResourceHook{Name: "after"}
				given := pulumi.ResourceHookBinding{BeforeCreate: []*pulumi.ResourceHook{create}, BeforeUpdate: []*pulumi.ResourceHook{update}, AfterUpdate: []*pulumi.ResourceHook{after}}
				hooks := of(statefulSetType, hubStatefulSet, pulumi.ResourceOptions{Hooks: &given}).Hooks
				require.Same(t, form[0], hooks.BeforeUpdate[0])
				require.Contains(t, hooks.BeforeCreate, create)
				require.Contains(t, hooks.BeforeUpdate, update)
				require.Equal(t, given.AfterUpdate, hooks.AfterUpdate)
				require.Equal(t, []*pulumi.ResourceHook{create}, given.BeforeCreate)
				require.Equal(t, []*pulumi.ResourceHook{update}, given.BeforeUpdate)
			})
		})
	}
}
