package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
)

const (
	clusteredHubType = "envoy-infra:gcp:ClusteredNatsHub"

	reloaderImage = "example.invalid/nats-server-config-reloader@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	exporterImage = "example.invalid/prometheus-nats-exporter@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	kubeconfig    = "apiVersion: v1\nkind: Config\n"
)

func clusteredArgs() *gcp.ClusteredNatsHubArgs {
	return &gcp.ClusteredNatsHubArgs{
		Kubeconfig:         pulumi.String(kubeconfig),
		Namespace:          "envoy",
		Name:               "envoy-nats",
		ServiceName:        "example-nats",
		NatsImage:          natsImage,
		ReloaderImage:      reloaderImage,
		ExporterImage:      exporterImage,
		ClientNamespaces:   []string{"envoy", "dispatch"},
		Users:              exampleArgs().Users,
		ProtectedConsumers: exampleArgs().ProtectedConsumers,
		SessionUser:        &gcp.SessionUserArgs{Name: "example-sessions", NKey: keySessions},
		Tailnet: &gcp.ClusteredHubTailnetArgs{
			ServiceName:    "envoy-hub",
			TailnetDnsName: "example-tailnet.ts.net",
			Tags:           []string{"tag:envoy-hub-host"},
			TailscaleImage: tailscaleImage,
			Listener: &gcp.ClusteredHubListenerArgs{
				Image: listenerImage, NKey: keyListener, SeedSecretName: "envoy-hub-listener-seed", SeedSecretKey: "seed",
			},
		},
		TailnetAuthKey: pulumi.String(authKey),
	}
}

func withoutTailnet(args *gcp.ClusteredNatsHubArgs) *gcp.ClusteredNatsHubArgs {
	args.Tailnet, args.TailnetAuthKey = nil, nil
	return args
}

func runClustered(t *testing.T, name string, args *gcp.ClusteredNatsHubArgs, check func(*gcp.ClusteredNatsHub)) (*pulumitest.Mocks, error) {
	t.Helper()
	m := newMocks()
	err := m.Run(func(ctx *pulumi.Context) error {
		hub, err := gcp.NewClusteredNatsHub(ctx, name, args)
		if err != nil {
			return err
		}
		if check != nil {
			check(hub)
		}
		return nil
	})
	return m, err
}

func awaitAny(t *testing.T, o pulumi.Output) any {
	t.Helper()
	out, err := internals.UnsafeAwaitOutput(t.Context(), o)
	require.NoError(t, err)
	require.True(t, out.Known, "the output is known")
	return out.Value
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubOutputs(t *testing.T) {
	t.Parallel()
	for _, tailnet := range []bool{true, false} {
		args := clusteredArgs()
		if !tailnet {
			withoutTailnet(args)
		}
		var outputs map[string]any
		m, err := runClustered(t, "example-clustered-hub", args, func(h *gcp.ClusteredNatsHub) {
			outputs = map[string]any{
				"serviceUrl":        awaitAny(t, h.ServiceUrl),
				"podSelector":       awaitAny(t, h.PodSelector),
				"statefulSetName":   awaitAny(t, h.StatefulSetName),
				"tailnetNatsUrl":    awaitAny(t, h.TailnetNatsUrl),
				"tailnetEnvoyUrl":   awaitAny(t, h.TailnetEnvoyUrl),
				"accounts":          awaitAny(t, h.Accounts),
				"fileConfigMapName": awaitAny(t, h.FileConfigMapName),
				"chartValuesHash":   awaitAny(t, h.ChartValuesHash),
			}
		})
		require.NoError(t, err)
		types := clusteredHubTypes
		if !tailnet {
			types = clusteredHubBaseTypes
		}
		require.ElementsMatch(t, types, m.Types())
		want := map[string]any{
			"serviceUrl": "nats://example-nats.envoy.svc.cluster.local:4222",
			"podSelector": map[string]string{
				"app.kubernetes.io/name": "nats", "app.kubernetes.io/instance": "envoy-nats", "app.kubernetes.io/component": "nats",
			},
			"statefulSetName":   "envoy-nats",
			"tailnetNatsUrl":    (*string)(nil),
			"tailnetEnvoyUrl":   (*string)(nil),
			"accounts":          "none",
			"fileConfigMapName": "envoy-nats-config",
			"chartValuesHash":   (*string)(nil),
		}
		if tailnet {
			want["tailnetNatsUrl"] = pulumi.StringRef("nats://envoy-hub.example-tailnet.ts.net:4222")
			want["tailnetEnvoyUrl"] = pulumi.StringRef("http://envoy-hub.example-tailnet.ts.net:9020")
		}
		require.Equal(t, want, outputs, "tailnet %t", tailnet)
	}
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubRendersTheVMHubsAuthorization(t *testing.T) {
	t.Parallel()
	hub := exampleArgs()
	hub.Hostname = "envoy-hub"
	want, err := gcp.NatsHubAuthConf(hub)
	require.NoError(t, err)
	require.Contains(t, want, keyListener, "the VM hub renders its listener's user")

	t.Run("the default machine id", func(t *testing.T) {
		s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
		require.NoError(t, err)
		require.Equal(t, "envoy-hub", s.Listener.MachineID)
		require.Equal(t, want, s.AuthConf)
	})
	t.Run("an explicit machine id", func(t *testing.T) {
		args := clusteredArgs()
		args.Tailnet.ServiceName = "envoy-nats-tailnet"
		args.Tailnet.Listener.MachineID = pulumi.StringRef("envoy-hub")
		s, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err)
		require.Equal(t, want, s.AuthConf)
	})
	t.Run("another machine id renders another listener user", func(t *testing.T) {
		args := clusteredArgs()
		args.Tailnet.Listener.MachineID = pulumi.StringRef("envoy-hub-b")
		args.ProtectedConsumers.ListenerMachineIDs = append(args.ProtectedConsumers.ListenerMachineIDs, "envoy-hub-b")
		s, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err)
		require.NotEqual(t, want, s.AuthConf)
	})
	t.Run("without tailnet", func(t *testing.T) {
		hub.Listener = nil
		want, err := gcp.NatsHubAuthConf(hub)
		require.NoError(t, err)
		s, err := gcp.ResolveClusteredNatsHub(withoutTailnet(clusteredArgs()))
		require.NoError(t, err)
		require.Nil(t, s.Tailnet)
		require.Equal(t, want, s.AuthConf)
		require.NotContains(t, s.AuthConf, keyListener)
	})
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubUsersHoldTheBucketRaise(t *testing.T) {
	t.Parallel()
	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	userLine := func(nkey string) string {
		for line := range strings.Lines(s.AuthConf) {
			if strings.Contains(line, `"nkey": "`+nkey+`"`) {
				return line
			}
		}
		t.Fatalf("auth.conf has no user with nkey %s:\n%s", nkey, s.AuthConf)
		return ""
	}
	raise := func(bucket string) string { return `"$JS.API.STREAM.UPDATE.KV_` + bucket + `"` }
	listenerBuckets := []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.CIStateBucket}
	for _, user := range []struct{ name, nkey string }{
		{"the tailnet listener", keyListener}, {"Dispatch's user", keyC},
	} {
		for _, bucket := range listenerBuckets {
			require.Contains(t, userLine(user.nkey), raise(bucket), "%s raises %s", user.name, bucket)
		}
	}
	require.Contains(t, userLine(keyC), raise(bus.WebhookRedeliveryBucket), "Dispatch's user raises its redelivery bucket")
	require.Contains(t, userLine(keyA), `"$KV.`+bus.InterestBucket+`.>"`, "the host user's line is not the host's grant")
	for _, call := range []string{"$JS.API.STREAM.CREATE.", "$JS.API.STREAM.UPDATE."} {
		require.NotContains(t, userLine(keyA), call, "the host user, whose listener owns no stream, holds %s", call)
	}
	for _, nkey := range []string{keyB, keySessions} {
		require.NotContains(t, userLine(nkey), "$JS.API.STREAM.UPDATE.KV_", "a user whose grant names no bucket raises none")
	}
}

func TestClusteredNatsHubSizingDefaults(t *testing.T) {
	t.Parallel()
	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	require.Equal(t, 10, s.DiskSizeGb)
	require.Equal(t, 9, s.MaxFileStoreGb)
	require.Equal(t, "1", s.NatsCPU)
	require.Equal(t, "2Gi", s.NatsMemory)
	require.Equal(t, "", s.StorageClassName)
	require.Equal(t, "", s.PriorityClassName)

	for disk, store := range map[int]int{2: 1, 11: 9, 19: 17, 20: 18, 100: 90} {
		args := clusteredArgs()
		args.DiskSizeGb = pulumi.IntRef(disk)
		s, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err)
		require.Equal(t, store, s.MaxFileStoreGb, "diskSizeGb %d", disk)
	}

	args := clusteredArgs()
	args.DiskSizeGb, args.MaxFileStoreGb = pulumi.IntRef(24), pulumi.IntRef(21)
	args.NatsCpu, args.NatsMemory = pulumi.StringRef("2"), pulumi.StringRef("6Gi")
	args.StorageClassName, args.PriorityClassName = pulumi.StringRef("premium-rwo"), pulumi.StringRef("envoy-critical")
	s, err = gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Equal(t, []any{24, 21, "2", "6Gi", "premium-rwo", "envoy-critical"},
		[]any{s.DiskSizeGb, s.MaxFileStoreGb, s.NatsCPU, s.NatsMemory, s.StorageClassName, s.PriorityClassName})
}

const infra546StreamMaxBytes = 44023414784

func TestClusteredNatsHubSizingFollowsStreamMaxBytes(t *testing.T) {
	t.Parallel()
	type A = gcp.ClusteredNatsHubArgs
	for _, row := range []struct {
		name           string
		streamMaxBytes int
		edit           func(*A)
		disk, store    int
		memory         string
	}{
		{"S = 20.3 GiB", 18839288366, nil, 24, 21, "2Gi"},
		{"INFRA-546's limit", infra546StreamMaxBytes, nil, 53, 47, "5Gi"},
		{"an explicit store at ⌈S⌉", infra546StreamMaxBytes, func(a *A) { a.MaxFileStoreGb = pulumi.IntRef(47) }, 53, 47, "5Gi"},
		{"an explicit store above S sizes the volume", infra546StreamMaxBytes, func(a *A) { a.MaxFileStoreGb = pulumi.IntRef(50) }, 56, 50, "5Gi"},
		{"an explicit volume just above the default store", infra546StreamMaxBytes, func(a *A) { a.DiskSizeGb = pulumi.IntRef(48) }, 48, 47, "5Gi"},
		{"a preallocated volume stays at its configured size", infra546StreamMaxBytes, func(a *A) { a.DiskSizeGb = pulumi.IntRef(90) }, 90, 47, "5Gi"},
		{"an explicit natsMemory above F", infra546StreamMaxBytes, func(a *A) { a.NatsMemory = pulumi.StringRef("4.5Gi") }, 53, 47, "4.5Gi"},
		{"an explicit natsMemory at F rounded up to a MiB", infra546StreamMaxBytes, func(a *A) { a.NatsMemory = pulumi.StringRef("4410Mi") }, 53, 47, "4410Mi"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			args.StreamMaxBytes = pulumi.IntRef(row.streamMaxBytes)
			if row.edit != nil {
				row.edit(args)
			}
			s, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			require.Equal(t, []any{row.disk, row.store, "1", row.memory},
				[]any{s.DiskSizeGb, s.MaxFileStoreGb, s.NatsCPU, s.NatsMemory})
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubDefaults(t *testing.T) {
	t.Parallel()
	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	require.Equal(t, []string{"gmp-system", "gke-gmp-system"}, s.MetricsNamespaces)
	require.Empty(t, s.MonitorNamespaces)
	require.Equal(t, []string{"envoy", "dispatch"}, s.ClientNamespaces)
	require.Equal(t, 2, s.Tailnet.Replicas)
	require.Equal(t, "500m", s.Listener.CPU)
	require.Equal(t, "1Gi", s.Listener.Memory)

	args := clusteredArgs()
	args.MetricsNamespaces = []string{"monitoring"}
	args.MonitorNamespaces = []string{"ops"}
	args.Tailnet.Replicas = pulumi.IntRef(3)
	args.Tailnet.Listener.Cpu, args.Tailnet.Listener.Memory = pulumi.StringRef("250m"), pulumi.StringRef("512Mi")
	s, err = gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Equal(t, []string{"monitoring"}, s.MetricsNamespaces)
	require.Equal(t, []string{"ops"}, s.MonitorNamespaces)
	require.Equal(t, 3, s.Tailnet.Replicas)
	require.Equal(t, "250m", s.Listener.CPU)
	require.Equal(t, "512Mi", s.Listener.Memory)
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubResolvesTheListenerEnvironment(t *testing.T) {
	t.Parallel()
	base := []string{
		"ENVOY_MACHINE_ID=envoy-hub",
		"PORT=9020",
		"ENVOY_LISTEN_HOST=0.0.0.0",
		"ENVOY_ALLOWED_HOSTS=envoy-hub.example-tailnet.ts.net,envoy.example.com",
		"NATS_URLS=nats://example-nats.envoy.svc.cluster.local:4222",
		"ENVOY_ALLOW_REMOTE_NATS=1",
	}
	for _, row := range []struct {
		name                         string
		natsReplicas, streamMaxBytes *int
		notificationsRetention       *string
		want                         []string
	}{
		{"none", nil, nil, nil, nil},
		{"natsReplicas", pulumi.IntRef(3), nil, nil, []string{"ENVOY_NATS_REPLICAS=3"}},
		{"streamMaxBytes", nil, pulumi.IntRef(1 << 30), nil, []string{"ENVOY_STREAM_MAX_BYTES=1073741824"}},
		{"notificationsRetention limits", nil, nil, pulumi.StringRef("limits"), []string{"ENVOY_NOTIFICATIONS_RETENTION=limits"}},
		{"notificationsRetention interest", nil, nil, pulumi.StringRef("interest"), []string{"ENVOY_NOTIFICATIONS_RETENTION=interest"}},
		{"all three", pulumi.IntRef(1), pulumi.IntRef(5), pulumi.StringRef("interest"), []string{"ENVOY_NATS_REPLICAS=1", "ENVOY_STREAM_MAX_BYTES=5", "ENVOY_NOTIFICATIONS_RETENTION=interest"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			args.Tailnet.Listener.AllowedHosts = []string{"envoy.example.com"}
			args.NatsReplicas, args.StreamMaxBytes, args.NotificationsRetention = row.natsReplicas, row.streamMaxBytes, row.notificationsRetention
			s, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			env := s.Listener.Env
			require.ElementsMatch(t, append(slices.Clone(base), row.want...), env)
			for _, name := range []string{"ENVOY_NATS_REPLICAS=", "ENVOY_STREAM_MAX_BYTES=", "ENVOY_NOTIFICATIONS_RETENTION=", "ENVOY_API_TOKEN="} {
				present := slices.ContainsFunc(row.want, func(e string) bool { return strings.HasPrefix(e, name) })
				require.Equal(t, present, slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, name) }), name)
			}
			require.Equal(t, row.natsReplicas != nil, s.NatsReplicas > 0)
			require.Equal(t, row.streamMaxBytes != nil, s.StreamMaxBytes > 0)
		})
	}
}

func TestClusteredNatsHubTakesStreamMaxBytesWithoutTailnet(t *testing.T) {
	t.Parallel()
	args := withoutTailnet(clusteredArgs())
	args.StreamMaxBytes = pulumi.IntRef(1 << 30)
	s, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Nil(t, s.Tailnet)
	require.Equal(t, 1<<30, s.StreamMaxBytes)
}

func TestClusteredNatsHubTakesPodsAboveTheirOwnAutopilotFloor(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.NatsCpu = pulumi.StringRef("300m")
	listener(args).Cpu = pulumi.StringRef("250m")
	s, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Equal(t, "300m", s.NatsCPU)
	require.Equal(t, "250m", s.Listener.CPU)
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubTakesThe43ByteName(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.Name = strings.Repeat("a", 43)
	s, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Equal(t, args.Name, s.Name)
	require.Len(t, args.Name+"-listener", 52)
}

func TestClusteredNatsHubRefusesAnInvalidInputBeforeRegistering(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.NatsReplicas = pulumi.IntRef(4)
	m, err := runClustered(t, "example-clustered-hub", args, nil)
	require.ErrorContains(t, err, "envoy-infra:gcp:ClusteredNatsHub example-clustered-hub: natsReplicas 4 must be from 1 to 3")
	require.Empty(t, m.Types(), "nothing registered")

	m, err = runClustered(t, "example-clustered-hub", clusteredArgs(), nil)
	require.NoError(t, err)
	require.ElementsMatch(t, clusteredHubTypes, m.Types())
}

func TestClusteredNatsHubRefusesASeedInTheComponentName(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct{ name, hub string }{
		{"a whole seed", seed},
		{"a seed inside a longer name", "hub-" + seed},
		{"a lowercase seed", strings.ToLower(seed)},
		{"a seed split by a hyphen", splitSeed(seed, "-")},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			args.Name = "Invalid"
			m, err := runClustered(t, row.hub, args, nil)
			require.ErrorContains(t, err, "envoy-infra:gcp:ClusteredNatsHub: the component's name holds an nkey seed (not echoed)")
			require.NotContains(t, err.Error(), "name \"Invalid\"")
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			require.Empty(t, m.Types(), "nothing registered")
		})
	}
}
