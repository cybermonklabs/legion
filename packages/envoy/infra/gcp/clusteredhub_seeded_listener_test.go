package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

func seededListenerHooks(t *testing.T, args *gcp.ClusteredNatsHubArgs) (configMap, statefulSet []*pulumi.ResourceHook) {
	t.Helper()
	named := func(hooks *pulumi.ResourceHookBinding) []*pulumi.ResourceHook {
		if hooks == nil {
			return nil
		}
		var found []*pulumi.ResourceHook
		for _, hook := range slices.Concat(hooks.BeforeCreate, hooks.BeforeUpdate, hooks.BeforeDelete) {
			if strings.HasSuffix(hook.Name, "::seeded-listener") {
				found = append(found, hook)
			}
		}
		return found
	}
	withChartChildren(t, args, func(of func(typ, name string, given pulumi.ResourceOptions) pulumi.ResourceOptions) {
		configMap = named(of(configMapType, hubSharedConfig, pulumi.ResourceOptions{}).Hooks)
		statefulSet = named(of(statefulSetType, hubStatefulSet, pulumi.ResourceOptions{}).Hooks)
		require.Empty(t, named(of(configMapType, "envoy-nats:envoy/example", pulumi.ResourceOptions{}).Hooks), "another ConfigMap of the chart")
	})
	return configMap, statefulSet
}

func recordedAuthConf(text string) resource.PropertyMap {
	return resource.PropertyMap{"data": resource.NewProperty(resource.PropertyMap{
		"auth.conf": resource.NewProperty(text), "nats.conf": resource.NewProperty("example"),
	})}
}

// A hub whose listener signs in with a seed does not take bucketProvisioning in the update that moves that
// listener to natsAudience. That update takes the seed's key out of auth.conf and restarts the hub's servers before
// the bucket Job signs in, and the listener's new pod waits for the Job, so a Job that the auth service refused would
// leave the hub with no listener. The chart's shared ConfigMap, which the servers read first, refuses that update
// by Pulumi's record of its old auth.conf, in a preview too, and names the setting, the listener, the two updates
// and the guide, and no key. A record whose auth.conf cannot be read is refused as well, a secret record is read, and
// a hub whose listener already signs in with its token passes. A hub without bucketProvisioning has no such hook.
func TestAHubWithBucketsRefusesToMoveASeededListenerInTheSameUpdate(t *testing.T) {
	t.Parallel()
	for _, placement := range clusteredListenerPlacements() {
		t.Run(placement.name, func(t *testing.T) {
			t.Parallel()
			seededArgs := calloutClusteredHub()
			placement.edit(seededArgs)
			seeded, err := gcp.ResolveClusteredNatsHub(seededArgs)
			require.NoError(t, err)
			require.Contains(t, seeded.AuthConf, "    # envoy-hub\n", "the seeded hub's auth.conf holds the listener's user")
			token, err := gcp.ResolveClusteredNatsHub(tokenClusteredHub(placement.edit))
			require.NoError(t, err)

			args := tokenClusteredHub(placement.edit)
			args.BucketProvisioning = &gcp.BucketProvisioningArgs{}
			hooks, statefulSet := seededListenerHooks(t, args)
			require.Len(t, hooks, 1, "the shared ConfigMap has one such hook, before its update")
			require.Empty(t, statefulSet, "the StatefulSet has none")
			call := func(record resource.PropertyMap) error {
				return hooks[0].Callback(&pulumi.ResourceHookArgs{Type: tokens.Type(configMapType), Name: hubSharedConfig, OldInputs: record})
			}

			for name, record := range map[string]resource.PropertyMap{
				"the seeded listener's record": recordedAuthConf(seeded.AuthConf),
				"the same record, as a secret": {"data": resource.MakeSecret(resource.NewProperty(recordedAuthConf(seeded.AuthConf)["data"].ObjectValue()))},
			} {
				err := call(record)
				require.Error(t, err, name)
				for _, part := range []string{
					"bucketProvisioning:", "the ConfigMap envoy/envoy-nats-config", "the hub's listener envoy-hub signing in with a seed",
					"Leave bucketProvisioning unset for this update, which moves the listener to natsAudience alone", "set bucketProvisioning: {} in the next one",
					`docs/buckets.md, "A seeded listener moves before the bucket Job"`,
				} {
					require.ErrorContains(t, err, part, name)
				}
				require.NotContains(t, err.Error(), keyListener, "the error names no key")
			}

			for name, record := range map[string]resource.PropertyMap{
				"no record":                        nil,
				"an empty record":                  {},
				"data of another type":             {"data": resource.NewProperty("example")},
				"no auth.conf":                     recordedData("nats.conf"),
				"an auth.conf that does not parse": recordedAuthConf("authorization { users: [ {nkey: "),
			} {
				err := call(record)
				require.ErrorContains(t, err, "bucketProvisioning: Pulumi's record of the ConfigMap envoy/envoy-nats-config holds no auth.conf that can be read", name)
				require.ErrorContains(t, err, "leave bucketProvisioning unset for this update", name)
			}

			require.NoError(t, call(recordedAuthConf(token.AuthConf)), "a listener that signs in with its token already")
			require.NoError(t, call(resource.PropertyMap{"data": resource.MakeSecret(resource.NewProperty(recordedAuthConf(token.AuthConf)["data"].ObjectValue()))}),
				"the same record, as a secret")

			without, _ := seededListenerHooks(t, tokenClusteredHub(placement.edit))
			require.Empty(t, without, "a hub without bucketProvisioning")
		})
	}
}
