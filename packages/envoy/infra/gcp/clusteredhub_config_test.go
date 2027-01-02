package gcp_test

import (
	"context"
	"errors"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
)

func TestFinalConfigTransformResolvesDataAndPreservesOtherProperties(t *testing.T) {
	t.Parallel()
	transform := gcp.ClusteredHubChartTransform("envoy-nats")

	t.Run("statefulset-remains-protected", func(t *testing.T) {
		props := pulumi.Map{"metadata": pulumi.Map{"name": pulumi.String("envoy-nats")}}
		got := transform(context.Background(), &pulumi.ResourceTransformArgs{
			Custom: true, Type: "kubernetes:apps/v1:StatefulSet", Name: "envoy-nats:envoy/envoy-nats", Props: props,
			Opts: pulumi.ResourceOptions{IgnoreChanges: []string{"example"}},
		})
		require.NotNil(t, got)
		require.True(t, got.Opts.Protect)
		require.Equal(t, &pulumi.CustomTimeouts{Create: "1h40m0s", Update: "1h40m0s"}, got.Opts.CustomTimeouts)
		require.Equal(t, props, got.Props)
		require.Equal(t, []string{"example"}, got.Opts.IgnoreChanges)
	})

	t.Run("unrelated-configmap-untouched", func(t *testing.T) {
		props := pulumi.Map{"data": pulumi.Map{"other.txt": pulumi.String("value")}}
		got := transform(context.Background(), &pulumi.ResourceTransformArgs{
			Custom: true, Type: configMapType, Name: "envoy-nats:envoy/envoy-nats-other", Props: props,
		})
		require.Nil(t, got)
	})

	for _, row := range []struct {
		name     string
		natsConf string
		authConf string
		wantErr  string
	}{
		{"safe", "server_name: $SERVER_NAME\ninclude auth.conf;\n", "max_closed_clients: 10000\n", ""},
		{"unsafe-auth-conf", "server_name: $SERVER_NAME\ninclude auth.conf;\n", "max_closed_clients: 9999\n", "9999"},
		{"unsafe-nats-conf", "server_name: $SERVER_NAME\nmax_closed_clients: 9999\ninclude auth.conf;\n", "authorization {users: []}\n", "9999"},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := newMocks()
			require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
				metadata := pulumi.Map{"name": pulumi.String("envoy-nats-config"), "namespace": pulumi.String("envoy"), "labels": pulumi.StringMap{"fixture": pulumi.String("unchanged")}}
				data := pulumi.Map{"nats.conf": pulumi.String(row.natsConf), "auth.conf": pulumi.String(row.authConf), "recovery.conf": pulumi.String("port: 4322\n"), "unrelated": pulumi.String("unchanged")}
				props := pulumi.Map{"metadata": metadata, "data": data, "immutable": pulumi.Bool(false)}
				args := &pulumi.ResourceTransformArgs{Custom: true, Type: configMapType, Name: "envoy-nats:envoy/envoy-nats-config", Props: props, Opts: pulumi.ResourceOptions{IgnoreChanges: []string{"metadata.labels.example"}}}
				got := transform(context.Background(), args)
				require.NotNil(t, got)
				require.Equal(t, metadata, got.Props["metadata"])
				require.Equal(t, pulumi.Bool(false), got.Props["immutable"])
				require.Equal(t, args.Opts, got.Opts)
				require.Equal(t, data, props["data"], "the transform must not mutate its input")
				resolved, err := internals.UnsafeAwaitOutput(ctx.Context(), pulumi.ToOutput(got.Props["data"]))
				if row.wantErr == "" {
					require.NoError(t, err)
					require.Equal(t, map[string]any{"nats.conf": row.natsConf, "auth.conf": row.authConf, "recovery.conf": "port: 4322\n", "unrelated": "unchanged"}, resolved.Value)
					return nil
				}
				require.ErrorContains(t, err, row.wantErr)
				var fault *core.RenderedHubConfigError
				require.ErrorAs(t, err, &fault)
				var input *core.InputError
				require.False(t, errors.As(gcp.AuthorizationRefusal(err, "", false), &input))
				return nil
			}))
		})
	}

	t.Run("unsafe-file-of-a-hub-with-accounts", func(t *testing.T) {
		require.NoError(t, newMocks().Run(func(ctx *pulumi.Context) error {
			got := gcp.ClusteredHubChartTransformWithFile("envoy-nats", "max_closed_clients: 9999\n")(context.Background(), &pulumi.ResourceTransformArgs{
				Custom: true, Type: configMapType, Name: "envoy-nats:envoy/envoy-nats-config",
				Props: pulumi.Map{"data": pulumi.Map{
					"nats.conf": pulumi.String("server_name: $SERVER_NAME\ninclude auth.conf;\n"), "auth.conf": pulumi.String("max_closed_clients: 10000\n"),
				}},
			})
			require.NotNil(t, got)
			_, err := internals.UnsafeAwaitOutput(ctx.Context(), pulumi.ToOutput(got.Props["data"]))
			var fault *core.RenderedHubConfigError
			require.ErrorAs(t, err, &fault)
			require.ErrorContains(t, err, "9999")
			return nil
		}))
	})

	for _, missing := range []string{"nats.conf", "auth.conf", "recovery.conf"} {
		t.Run("data-without-"+missing, func(t *testing.T) {
			require.NoError(t, newMocks().Run(func(ctx *pulumi.Context) error {
				data := pulumi.Map{"nats.conf": pulumi.String("server_name: $SERVER_NAME\ninclude auth.conf;\n"), "auth.conf": pulumi.String(""), "recovery.conf": pulumi.String("port: 4322\n")}
				delete(data, missing)
				got := transform(context.Background(), &pulumi.ResourceTransformArgs{Custom: true, Type: configMapType, Name: "envoy-nats:envoy/envoy-nats-config", Props: pulumi.Map{"data": data}})
				require.NotNil(t, got)
				_, err := internals.UnsafeAwaitOutput(ctx.Context(), pulumi.ToOutput(got.Props["data"]))
				var fault *core.RenderedHubConfigError
				require.ErrorAs(t, err, &fault)
				require.ErrorContains(t, err, "generated hub configuration is unreadable: the chart's ConfigMap data holds no "+missing+" text")
				require.NotContains(t, err.Error(), "max_closed_clients")
				return nil
			}))
		})
	}
}
