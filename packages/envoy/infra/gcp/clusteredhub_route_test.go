package gcp_test

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

func routeAuthorization(stage string) *gcp.ClusteredHubRouteAuthorizationArgs {
	return &gcp.ClusteredHubRouteAuthorizationArgs{SecretName: "envoy-nats-route", SecretKey: "route", Stage: stage}
}

func wantRouteEnv() map[string]any {
	return map[string]any{
		"GOMEMLIMIT": "1638MiB",
		"NATS_ROUTE_PASSWORD": map[string]any{"valueFrom": map[string]any{"secretKeyRef": map[string]any{
			"name": "envoy-nats-route", "key": "route",
		}}},
		"NATS_ROUTE_URLS": "[nats://route:$(NATS_ROUTE_PASSWORD)@envoy-nats-0.envoy-nats-headless.envoy.svc.cluster.local.:6222, " +
			"nats://route:$(NATS_ROUTE_PASSWORD)@envoy-nats-1.envoy-nats-headless.envoy.svc.cluster.local.:6222, " +
			"nats://route:$(NATS_ROUTE_PASSWORD)@envoy-nats-2.envoy-nats-headless.envoy.svc.cluster.local.:6222]",
	}
}

func TestClusteredNatsHubRouteStagesRenderInOrder(t *testing.T) {
	t.Parallel()
	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	require.Equal(t, wantChartValues(s.AuthConf), chartValues(t, runClusteredHub(t, clusteredArgs())),
		"control: without routeAuthorization the values are as before")
	require.Equal(t, []string{"env", "routes", "authorization"}, gcp.ClusteredHubRouteStages)

	merges := map[string]map[string]any{
		"env":    nil,
		"routes": {"routes": "<< $NATS_ROUTE_URLS >>"},
		"authorization": {
			"routes":        "<< $NATS_ROUTE_URLS >>",
			"authorization": map[string]any{"user": "route", "password": "<< $NATS_ROUTE_PASSWORD >>"},
		},
	}
	for _, stage := range gcp.ClusteredHubRouteStages {
		t.Run(stage, func(t *testing.T) {
			args := clusteredArgs()
			args.RouteAuthorization = routeAuthorization(stage)
			resolved, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			require.Equal(t, []string{"envoy-nats-route", "route", stage},
				[]string{resolved.RouteSecretName, resolved.RouteSecretKey, resolved.RouteStage})
			require.Equal(t, s.AuthConf, resolved.AuthConf, "the route credential is no user of auth.conf")

			want := wantChartValues(s.AuthConf)
			want["container"].(map[string]any)["env"] = wantRouteEnv()
			if merge := merges[stage]; merge != nil {
				want["config"].(map[string]any)["cluster"].(map[string]any)["merge"] = merge
			}
			require.Equal(t, want, chartValues(t, runClusteredHub(t, args)))
		})
	}
}

func TestClusteredNatsHubRouteAuthorizationKeepsTheCalloutsRoutePing(t *testing.T) {
	t.Parallel()
	args := withoutTailnet(clusteredArgs())
	args.Users = append(args.Users, authServiceUser())
	args.AuthCallout = authCallout()
	args.RouteAuthorization = routeAuthorization("authorization")
	cluster := chartValues(t, runClusteredHub(t, args))["config"].(map[string]any)["cluster"].(map[string]any)
	require.Equal(t, map[string]any{
		"ping_interval": "30s", "ping_max": 2.0,
		"routes":        "<< $NATS_ROUTE_URLS >>",
		"authorization": map[string]any{"user": "route", "password": "<< $NATS_ROUTE_PASSWORD >>"},
	}, cluster["merge"])
}

func TestClusteredNatsHubRouteURLsNameTheStatefulSetsPods(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.ServiceName = "envoy-hub-client"
	args.RouteAuthorization = routeAuthorization("env")
	env := chartValues(t, runClusteredHub(t, args))["container"].(map[string]any)["env"].(map[string]any)
	require.Equal(t, wantRouteEnv()["NATS_ROUTE_URLS"], env["NATS_ROUTE_URLS"])
	require.NotContains(t, env["NATS_ROUTE_URLS"], "envoy-hub-client", "the URLs name no pod of the client Service's name")
}

func TestClusteredNatsHubRouteURLsAreAbsolute(t *testing.T) {
	t.Parallel()
	for _, namespace := range []string{"envoy", "hubs"} {
		t.Run(namespace, func(t *testing.T) {
			args := clusteredArgs()
			args.Namespace = namespace
			args.RouteAuthorization = routeAuthorization("env")
			env := chartValues(t, runClusteredHub(t, args))["container"].(map[string]any)["env"].(map[string]any)
			list := strings.TrimSuffix(strings.TrimPrefix(env["NATS_ROUTE_URLS"].(string), "["), "]")
			urls := strings.Split(list, ", ")
			require.Len(t, urls, 3)
			for i, raw := range urls {
				u, err := url.Parse(strings.ReplaceAll(raw, "$(NATS_ROUTE_PASSWORD)", "password"))
				require.NoError(t, err)
				require.Equal(t, fmt.Sprintf("envoy-nats-%d.envoy-nats-headless.%s.svc.cluster.local.", i, namespace), u.Hostname(), "route URL %d: %s", i, raw)
				require.Equal(t, "6222", u.Port())
			}
		})
	}
}

func TestClusteredNatsHubRouteEnvKeepsThePasswordFirst(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.RouteAuthorization = routeAuthorization("env")
	env := chartValues(t, runClusteredHub(t, args))["container"].(map[string]any)["env"].(map[string]any)
	var password, urls string
	for name, value := range env {
		switch value := value.(type) {
		case map[string]any:
			if from, ok := value["valueFrom"].(map[string]any); ok && from["secretKeyRef"] != nil {
				require.Empty(t, password, "one variable holds the password")
				password = name
			}
		case string:
			if strings.Contains(value, "nats://") {
				require.Empty(t, urls, "one variable holds the route URLs")
				urls = name
			}
		}
	}
	require.NotEmpty(t, password, "a variable holds the password: %v", env)
	require.NotEmpty(t, urls, "a variable holds the route URLs: %v", env)
	names := slices.Sorted(maps.Keys(env))
	require.Less(t, slices.Index(names, password), slices.Index(names, urls), "the password's variable %s sorts before the URLs' %s: %v", password, urls, names)
	value := env[urls].(string)
	require.Equal(t, 3, strings.Count(value, "$("+password+")"), "each route URL references the password's variable: %s", value)
	require.Equal(t, 3, strings.Count(value, "$("), "the URLs reference no other variable: %s", value)
}
