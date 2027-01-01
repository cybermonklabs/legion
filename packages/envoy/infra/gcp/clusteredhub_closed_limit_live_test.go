//go:build natslive

package gcp_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/conf"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func renderedConfigMap(t *testing.T, manifests []map[string]any, release string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, manifest := range manifests {
		if manifest["kind"] == "ConfigMap" && dig(t, manifest, "metadata", "name") == release+"-config" {
			found = append(found, manifest)
		}
	}
	require.Len(t, found, 1, "the rendering holds one ConfigMap %s-config", release)
	return found[0]
}

func closedLimitCheck(t *testing.T, args *gcp.ClusteredNatsHubArgs, release string, configMap map[string]any) error {
	t.Helper()
	transform, err := gcp.ClusteredHubChartTransformOf(args)
	require.NoError(t, err)
	data := pulumi.Map{}
	for key, value := range configMap["data"].(map[string]any) {
		data[key] = pulumi.String(value.(string))
	}
	var checked error
	require.NoError(t, newMocks().Run(func(ctx *pulumi.Context) error {
		got := transform(context.Background(), &pulumi.ResourceTransformArgs{
			Custom: true, Type: configMapType, Name: release + "-config",
			Props: pulumi.Map{"metadata": pulumi.Map{"name": pulumi.String(release + "-config")}, "data": data},
		})
		require.NotNil(t, got)
		_, checked = internals.UnsafeAwaitOutput(ctx.Context(), pulumi.ToOutput(got.Props["data"]))
		return nil
	}))
	return checked
}

func parseFromDir(t *testing.T, dir string, env map[string]string, text string) map[string]any {
	t.Helper()
	t.Chdir(dir)
	for name, value := range env {
		t.Setenv(name, value)
	}
	parsed, err := conf.Parse(text)
	require.NoError(t, err, "%s", text)
	return parsed
}

// TestClusteredHubChartPassesTheClosedLimitCheck renders each clustered variant through the
// bundled chart with real helm template and the values the hub registers, and runs the ConfigMap
// transform's own check on the rendered nats.conf and auth.conf: each passes, and each rendered
// again with max_closed_clients 9999 merged through the chart's config.merge is refused naming
// 9999. For each chart output, natslayout.PrepareConf takes it with the check's allowance, and
// nats-server reads what PrepareConf returns, from an empty directory with the pod's variables set
// to other values, as it reads the chart's nats.conf beside its auth.conf with those variables set
// to the allowance's literals. An auth.conf with accounts names itself, by the ConfigMap that holds it.
//
//nolint:paralleltest // parseFromDir's t.Chdir and t.Setenv change the test binary's directory and environment.
func TestClusteredHubChartPassesTheClosedLimitCheck(t *testing.T) {
	keys := newLiveHubKeys(t)
	withRoute := func(stage string) func() *gcp.ClusteredNatsHubArgs {
		return func() *gcp.ClusteredNatsHubArgs {
			args := liveHubArgs(keys)
			args.RouteAuthorization = routeAuthorization(stage)
			return args
		}
	}
	for _, variant := range []struct {
		name string
		args func() *gcp.ClusteredNatsHubArgs
	}{
		{"tailnet and listener", func() *gcp.ClusteredNatsHubArgs { return liveHubArgs(keys) }},
		{"route stage env", withRoute("env")},
		{"route stage routes", withRoute("routes")},
		{"route stage authorization", withRoute("authorization")},
		{"callout without tailnet", func() *gcp.ClusteredNatsHubArgs {
			args := withoutTailnet(liveHubArgs(keys))
			args.Users = append(args.Users, authServiceUser())
			args.AuthCallout = authCallout()
			return args
		}},
		{"websocket", func() *gcp.ClusteredNatsHubArgs {
			args := calloutClusteredHub()
			args.Websocket = &gcp.ClusteredHubWebsocketArgs{Hostname: "nats.internal.example", TLSSecretName: "nats-websocket-tls"}
			return args
		}},
		{"private projects", privateClusteredHub},
		{"layout step", func() *gcp.ClusteredNatsHubArgs {
			args := accountLayoutArgs()
			args.AccountLayout = string(natslayout.StepFirstHold)
			return args
		}},
	} {
		t.Run(variant.name, func(t *testing.T) {
			r := renderClusteredHubArgs(t, keys, variant.args())
			require.NoError(t, closedLimitCheck(t, variant.args(), r.release, r.one(t, "ConfigMap", r.release+"-config")), "nats.conf:\n%s\nauth.conf:\n%s", r.natsConf, r.authConf)
			entry, _ := natslayout.FileEntryOf([]byte(r.authConf))
			require.Equal(t, strings.Contains(r.authConf, "accounts {\n"), strings.HasPrefix(entry, r.configMap+" "), "%q", entry)

			values := chartValues(t, runClusteredHub(t, variant.args()))
			values["config"].(map[string]any)["merge"].(map[string]any)["max_closed_clients"] = 9999
			unsafe := renderedConfigMap(t, helmTemplate(t, r.archive, r.release, r.namespace, values), r.release)
			unsafeConf := dig(t, unsafe, "data", "nats.conf").(string)
			requireServerDrainBounds(t, r.natsConf, r.authConf)
			require.Contains(t, strings.Join(strings.Fields(unsafeConf), ""), `"max_closed_clients":9999`, "the merge reaches nats.conf:\n%s", unsafeConf)
			err := closedLimitCheck(t, variant.args(), r.release, unsafe)
			var fault *core.RenderedHubConfigError
			require.ErrorAs(t, err, &fault)
			require.Equal(t, "9999", fault.Value, "%v", err)
			require.NoError(t, fault.Unreadable)

			allow := core.HubConfigAllowance(map[string]string{clusteredHubAuthConfKey: r.authConf})
			prepared, err := natslayout.PrepareConf([]byte(r.natsConf), allow)
			require.NoError(t, err, "nats.conf:\n%s", r.natsConf)
			chartDir, emptyDir := t.TempDir(), t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(chartDir, clusteredHubAuthConfKey), []byte(r.authConf), 0o600))
			bound, unbound := map[string]string{}, map[string]string{}
			for _, variable := range allow.Variables {
				bound[variable.Name], unbound[variable.Name] = variable.Value, `"unbound"`
			}
			var chart, read map[string]any
			t.Run("nats-server reads the chart's text", func(t *testing.T) { chart = parseFromDir(t, chartDir, bound, r.natsConf) })
			t.Run("nats-server reads what PrepareConf returns", func(t *testing.T) { read = parseFromDir(t, emptyDir, unbound, string(prepared)) })
			require.NotEmpty(t, chart)
			require.Equal(t, chart, read)
		})
	}
}

func requireServerDrainBounds(t *testing.T, natsConf, authConf string) {
	t.Helper()
	prepared, err := natslayout.PrepareConf([]byte(natsConf), core.HubConfigAllowance(map[string]string{clusteredHubAuthConfKey: authConf}))
	require.NoError(t, err)
	parsed, err := conf.Parse(string(prepared))
	require.NoError(t, err)
	drain := map[string]any{}
	for _, key := range []string{"max_pending", "write_deadline"} {
		if value, set := parsed[key]; set {
			drain[key] = value
		}
	}
	limits, err := json.Marshal(drain)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "nats.conf")
	require.NoError(t, os.WriteFile(path, limits, 0o600))
	options, err := natsserver.ProcessConfigFile(path)
	require.NoError(t, err)
	server, err := natsserver.NewServer(options)
	require.NoError(t, err)
	t.Cleanup(server.Shutdown)
	varz, err := server.Varz(nil)
	require.NoError(t, err)
	require.LessOrEqual(t, varz.MaxPending, int64(64*1024*1024))
	require.LessOrEqual(t, varz.WriteDeadline, 10*time.Second)
}
