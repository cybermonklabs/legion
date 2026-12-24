package gcp_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const (
	clusteredHubType = "envoy-infra:gcp:ClusteredNatsHub"

	reloaderImage = "example.invalid/nats-server-config-reloader@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	exporterImage = "example.invalid/prometheus-nats-exporter@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	kubeconfig    = "apiVersion: v1\nkind: Config\n"
)

// clusteredArgs are a clustered hub serving exampleArgs' users and session user, with a tailnet
// entry whose listener takes the machine id envoy-hub by default, as the VM hub's listener named
// envoy-hub does, on placeholders.
func clusteredArgs() *gcp.ClusteredNatsHubArgs {
	return &gcp.ClusteredNatsHubArgs{
		Kubeconfig:       pulumi.String(kubeconfig),
		Namespace:        "envoy",
		Name:             "envoy-nats",
		ServiceName:      "envoy-nats",
		NatsImage:        natsImage,
		ReloaderImage:    reloaderImage,
		ExporterImage:    exporterImage,
		ClientNamespaces: []string{"envoy", "dispatch"},
		Users:            exampleArgs().Users,
		SessionUser:      &gcp.SessionUserArgs{Name: "example-sessions", NKey: keySessions},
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

// withoutTailnet is args with no tailnet entry, and so no tailnetAuthKey.
func withoutTailnet(args *gcp.ClusteredNatsHubArgs) *gcp.ClusteredNatsHubArgs {
	args.Tailnet, args.TailnetAuthKey = nil, nil
	return args
}

// runClustered constructs a clustered hub named name from args under the mocks, and returns what
// they saw and the run's error. check, when not nil, runs on the constructed hub inside the
// program.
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

// awaitAny returns the value o resolves to, nil for an output resolved to nothing.
func awaitAny(t *testing.T, o pulumi.Output) any {
	t.Helper()
	out, err := internals.UnsafeAwaitOutput(t.Context(), o)
	require.NoError(t, err)
	require.True(t, out.Known, "the output is known")
	return out.Value
}

// The outputs come from the plain inputs alone, so they are known at preview: the client
// Service's in-cluster URL, the chart's selector labels for release name, the StatefulSet's name,
// and with tailnet the Service's tailnet URLs for NATS and the listener.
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
				"serviceUrl":      awaitAny(t, h.ServiceUrl),
				"podSelector":     awaitAny(t, h.PodSelector),
				"statefulSetName": awaitAny(t, h.StatefulSetName),
				"tailnetNatsUrl":  awaitAny(t, h.TailnetNatsUrl),
				"tailnetEnvoyUrl": awaitAny(t, h.TailnetEnvoyUrl),
			}
		})
		require.NoError(t, err)
		types := clusteredHubTypes
		if !tailnet {
			types = clusteredHubBaseTypes
		}
		require.ElementsMatch(t, types, m.Types())
		want := map[string]any{
			"serviceUrl": "nats://envoy-nats.envoy.svc.cluster.local:4222",
			"podSelector": map[string]string{
				"app.kubernetes.io/name": "nats", "app.kubernetes.io/instance": "envoy-nats", "app.kubernetes.io/component": "nats",
			},
			"statefulSetName": "envoy-nats",
			"tailnetNatsUrl":  (*string)(nil),
			"tailnetEnvoyUrl": (*string)(nil),
		}
		if tailnet {
			want["tailnetNatsUrl"] = pulumi.StringRef("nats://envoy-hub.example-tailnet.ts.net:4222")
			want["tailnetEnvoyUrl"] = pulumi.StringRef("http://envoy-hub.example-tailnet.ts.net:9020")
		}
		require.Equal(t, want, outputs, "tailnet %t", tailnet)
	}
}

// The hub's auth.conf is what gcp:NatsHub renders for the same users, listener and session user:
// the one authorization both hubs call, under the same header. With machine id envoy-hub the
// listener user is the VM hub's own listener user, named after its hostname envoy-hub, so the
// restored durable listener-envoy-hub and the listener's grants carry over the move. Without
// tailnet there is no listener user, as gcp:NatsHub renders none without a listener.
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// The users that run Envoy programs owning their buckets on the clustered hub hold the update of
// each bucket's stream their program opens (INFRA-546): a start whose ENVOY_NATS_REPLICAS is above
// a bucket's copies raises it with that update, which the hub would refuse without the grant. The
// tailnet listener opens the listener's four buckets, and Dispatch's user also its redelivery
// bucket. The host user, which a host's sessions share, holds no stream's update, so its listener
// raises none and opens only the buckets it finds at the deployment's copies; the
// explicit-permissions user and the session user hold only what they name.
func TestClusteredNatsHubUsersHoldTheBucketRaise(t *testing.T) {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// The users that run Envoy programs on the clustered hub hold the update of each bucket's stream
// their program opens (INFRA-546): a start whose ENVOY_NATS_REPLICAS is above a bucket's copies
// raises it with that update, which the hub would refuse without the grant. The tailnet listener
// and a host user open the listener's four buckets, and Dispatch's user also its redelivery
// bucket; the explicit-permissions user and the session user hold only what they name.
func TestClusteredNatsHubUsersHoldTheBucketRaise(t *testing.T) {
=======
// The users that run Envoy programs on the clustered hub hold no create and no update of any
// stream: the topology's provisioning makes the notification stream and every bucket at the
// deployment's copies, and a start whose ENVOY_NATS_REPLICAS is above a bucket's copies is refused
// the raise it sends. The tailnet listener and a host user open the listener's four buckets, and
// Dispatch's user also its redelivery bucket, each user line holding the bucket's stream info and
// no create or update of it or of the notification stream; the explicit-permissions user and the
// session user hold only what they name.
func TestClusteredNatsHubUsersHoldNoBucketRaise(t *testing.T) {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
	read := func(bucket string) string { return `"$JS.API.STREAM.INFO.KV_` + bucket + `"` }
	listenerBuckets := []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.CIStateBucket}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	for _, user := range []struct{ name, nkey string }{
		{"the tailnet listener", keyListener}, {"Dispatch's user", keyC},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	for _, user := range []struct{ name, nkey string }{
		{"the tailnet listener", keyListener}, {"the host user", keyA}, {"Dispatch's user", keyC},
=======
	for _, user := range []struct {
		name, nkey string
		buckets    []string
	}{
		{"the tailnet listener", keyListener, listenerBuckets},
		{"the host user", keyA, listenerBuckets},
		{"Dispatch's user", keyC, append(slices.Clone(listenerBuckets), bus.WebhookRedeliveryBucket)},
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	} {
		line := userLine(user.nkey)
		for _, bucket := range user.buckets {
			require.Contains(t, line, read(bucket), "%s does not read %s, so its line says nothing of the bucket", user.name, bucket)
		}
		for _, call := range []string{`"$JS.API.STREAM.CREATE.`, `"$JS.API.STREAM.UPDATE.`} {
			require.NotContains(t, line, call, "%s makes or changes a stream", user.name)
		}
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	require.Contains(t, userLine(keyC), raise(bus.WebhookRedeliveryBucket), "Dispatch's user raises its redelivery bucket")
	require.Contains(t, userLine(keyA), `"$KV.`+bus.InterestBucket+`.>"`, "the host user's line is not the host's grant")
	for _, call := range []string{"$JS.API.STREAM.CREATE.", "$JS.API.STREAM.UPDATE."} {
		require.NotContains(t, userLine(keyA), call, "the host user, whose listener owns no stream, holds %s", call)
	}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	require.Contains(t, userLine(keyC), raise(bus.WebhookRedeliveryBucket), "Dispatch's user raises its redelivery bucket")
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	for _, nkey := range []string{keyB, keySessions} {
		require.NotContains(t, userLine(nkey), "$JS.API.STREAM.UPDATE.KV_", "a user whose grant names no bucket raises none")
	}
}

// tableStore is the file store, in whole GiB, that the hub takes by default for rows:
// ⌈internal/topology.FileStore(rows) ÷ 1 GiB⌉.
func tableStore(rows []topology.Store) int {
	return int((reconcile.FileStore(rows) + 1<<30 - 1) >> 30)
}

// volumeFor is the volume, in whole GiB, that the hub takes by default for a file store of store
// GiB: ⌈store ÷ 0.7⌉, the least volume of which the store is at most 70%.
func volumeFor(store int) int { return (10*store + 6) / 7 }

// By default JetStream's file store is the whole GiB that holds the topology table's byte limits
// and their Raft headroom (tableStore), each pod's volume ⌈that ÷ 0.7⌉ (volumeFor), and
// nats-server runs at 1 CPU and 2Gi; an explicit volume leaves the store the table's.
func TestClusteredNatsHubSizingDefaults(t *testing.T) {
	t.Parallel()
	store := tableStore(topology.Declared())
	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	require.Equal(t, volumeFor(store), s.DiskSizeGb)
	require.Equal(t, store, s.MaxFileStoreGb)
	require.Equal(t, "1", s.NatsCPU)
	require.Equal(t, "2Gi", s.NatsMemory)
	require.Equal(t, "", s.StorageClassName)
	require.Equal(t, "", s.PriorityClassName)

	for _, disk := range []int{volumeFor(store), volumeFor(store) + 1, 2 * volumeFor(store)} {
		args := clusteredArgs()
		args.DiskSizeGb = pulumi.IntRef(disk)
		s, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err)
		require.Equal(t, []int{disk, store}, []int{s.DiskSizeGb, s.MaxFileStoreGb}, "diskSizeGb %d", disk)
	}

	explicitStore := store + 8
	explicitDisk := volumeFor(explicitStore) + 2
	args := clusteredArgs()
	args.DiskSizeGb, args.MaxFileStoreGb = pulumi.IntRef(explicitDisk), pulumi.IntRef(explicitStore)
	args.NatsCpu, args.NatsMemory = pulumi.StringRef("2"), pulumi.StringRef("6Gi")
	args.StorageClassName, args.PriorityClassName = pulumi.StringRef("premium-rwo"), pulumi.StringRef("envoy-critical")
	s, err = gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Equal(t, []any{explicitDisk, explicitStore, "2", "6Gi", "premium-rwo", "envoy-critical"},
		[]any{s.DiskSizeGb, s.MaxFileStoreGb, s.NatsCPU, s.NatsMemory, s.StorageClassName, s.PriorityClassName})
}

// JetStream's file store holds every row of topology.Declared(), the CI evidence bucket's among
// them, at its byte limit once, with 10% above the sum for the streams' Raft logs
// (internal/topology.FileStore), so the resolver's maxFileStoreGb is ⌈that ÷ 1 GiB⌉. The controls:
// a 10 GiB stream added to the rows the resolver takes (gcp.ResolveClusteredNatsHubFor) raises the
// store by exactly its 11 GiB with its headroom; the table without the evidence row gives a
// smaller store; and the rule the hub sized its store by before, 1.1 × streamMaxBytes and a fixed
// 1 GiB for every bucket, gives another store for the notification stream's own limit, while the
// resolver given that limit as streamMaxBytes keeps the table's store.
func TestClusteredNatsHubStoreHoldsTheSumOfEveryDeclaredLimit(t *testing.T) {
	t.Parallel()
	rows := topology.Declared()
	rowOf := func(table []topology.Store, name string) int {
		i := slices.IndexFunc(table, func(row topology.Store) bool { return row.Name() == name })
		require.GreaterOrEqual(t, i, 0, "the table holds no row %s", name)
		return i
	}
	evidence := rowOf(rows, "KV_"+topology.CIEvidenceBucket)
	require.Equal(t, int64(148_805_517_312), rows[evidence].Config().MaxBytes, "the CI evidence bucket's byte limit")
	var sum int64
	for _, row := range rows {
		require.Positive(t, row.Config().MaxBytes, "%s has no byte limit", row.Name())
		sum += row.Config().MaxBytes
	}
	required := reconcile.FileStore(rows)
	require.Equal(t, sum+(sum+9)/10, required, "the table's file store is its byte limits' sum and 10% above it")
	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	require.Equal(t, int((required+1<<30-1)>>30), s.MaxFileStoreGb)
	t.Logf("%d rows: %d bytes of byte limits, %d bytes with their Raft headroom, so maxFileStoreGb %d and diskSizeGb %d",
		len(rows), sum, required, s.MaxFileStoreGb, s.DiskSizeGb)

	added := topology.Declared()
	row := added[rowOf(added, topology.MeasureStream)]
	stream := *row.Stream
	stream.Name, stream.MaxBytes = "ENVOY_ADDED", 10<<30
	row.Stream = &stream
	grown, err := gcp.ResolveClusteredNatsHubFor(clusteredArgs(), append(added, row))
	require.NoError(t, err)
	require.Equal(t, s.MaxFileStoreGb+11, grown.MaxFileStoreGb, "control: a 10 GiB stream adds 11 GiB with its headroom")
	require.Equal(t, volumeFor(grown.MaxFileStoreGb), grown.DiskSizeGb)

	without := slices.Delete(topology.Declared(), evidence, evidence+1)
	short, err := gcp.ResolveClusteredNatsHubFor(clusteredArgs(), without)
	require.NoError(t, err)
	require.Equal(t, tableStore(without), short.MaxFileStoreGb)
	require.Less(t, short.MaxFileStoreGb, s.MaxFileStoreGb, "control: the table without the CI evidence bucket needs a smaller store")

	notification := rows[rowOf(rows, topology.Stream)].Config().MaxBytes
	former := int((11*notification + 10<<30 + 10<<30 - 1) / (10 << 30))
	require.NotEqual(t, former, s.MaxFileStoreGb, "control: ⌈(1.1 × %d B + 1 GiB) ÷ 1 GiB⌉ is the table's store", notification)
	args := clusteredArgs()
	args.StreamMaxBytes = pulumi.IntRef(int(notification))
	args.NatsCpu = pulumi.StringRef("2")
	sized, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Equal(t, s.MaxFileStoreGb, sized.MaxFileStoreGb, "streamMaxBytes %d moved the store off the table's", notification)
}

// Each pod's volume keeps 30% of itself free beside JetStream's file store. By default it is
// ⌈maxFileStoreGb ÷ 0.7⌉, for the table's store and for an explicit one, exact where the store is
// a multiple of 7 GiB and rounded up a GiB above it. An explicit volume of which the store is
// exactly 70% is taken; a GiB less is refused, naming maxFileStoreGb when it was given and
// diskSizeGb when the store is the table's, each refusal with both sizes.
func TestClusteredNatsHubVolumeKeepsThirtyPercentFree(t *testing.T) {
	t.Parallel()
	type A = gcp.ClusteredNatsHubArgs
	store := tableStore(topology.Declared())
	sevenths := (store + 6) / 7 * 7 // the least multiple of 7 GiB that holds the table
	for _, row := range []struct {
		name        string
		edit        func(*A)
		disk, store int
	}{
		{"the table's store", nil, volumeFor(store), store},
		{"an explicit store of a multiple of 7 GiB", func(a *A) { a.MaxFileStoreGb = pulumi.IntRef(sevenths) }, sevenths / 7 * 10, sevenths},
		{"an explicit store a GiB above it", func(a *A) { a.MaxFileStoreGb = pulumi.IntRef(sevenths + 1) }, sevenths/7*10 + 2, sevenths + 1},
		{"an explicit pair at exactly 70%", func(a *A) {
			a.MaxFileStoreGb, a.DiskSizeGb = pulumi.IntRef(sevenths), pulumi.IntRef(sevenths/7*10)
		}, sevenths / 7 * 10, sevenths},
		{"an explicit volume that holds the table's store", func(a *A) { a.DiskSizeGb = pulumi.IntRef(volumeFor(store)) }, volumeFor(store), store},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			if row.edit != nil {
				row.edit(args)
			}
			s, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			require.Equal(t, []int{row.disk, row.store}, []int{s.DiskSizeGb, s.MaxFileStoreGb})
			require.LessOrEqual(t, 10*s.MaxFileStoreGb, 7*s.DiskSizeGb, "the store is at most 70% of the volume")
		})
	}
	for _, row := range []struct {
		name, input string
		edit        func(*A)
		err         []string
	}{
		{"an explicit pair a GiB short of 70%", "maxFileStoreGb", func(a *A) {
			a.MaxFileStoreGb, a.DiskSizeGb = pulumi.IntRef(sevenths), pulumi.IntRef(sevenths/7*10-1)
		}, []string{
			fmt.Sprintf("maxFileStoreGb %d is above 70%% of diskSizeGb %d, %d.3 GiB", sevenths, sevenths/7*10-1, sevenths-1),
			fmt.Sprintf("give diskSizeGb at least %d", sevenths/7*10),
		}},
		{"an explicit volume a GiB short of the table's store", "diskSizeGb", func(a *A) { a.DiskSizeGb = pulumi.IntRef(volumeFor(store) - 1) }, []string{
			fmt.Sprintf("diskSizeGb %d holds at most ", volumeFor(store)-1),
			fmt.Sprintf("below maxFileStoreGb %d, its default for the topology table", store),
			fmt.Sprintf("give diskSizeGb at least %d", volumeFor(store)),
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			row.edit(args)
			_, err := gcp.ResolveClusteredNatsHub(args)
			requireInputError(t, err, row.input)
			for _, want := range row.err {
				require.ErrorContains(t, err, want)
			}
			require.ErrorContains(t, err, "JetStream's file store takes at most 70% of each hub pod's volume")
		})
	}
}

// infra546StreamMaxBytes is INFRA-546's ENVOY_STREAM_MAX_BYTES, 41 GiB (sjawhar/legion#2362,
// "Sizing of ENVOY_STREAM_MAX_BYTES").
const infra546StreamMaxBytes = 44023414784

// streamMaxBytes = L sizes nats-server's memory from INFRA-546's measurement: it holds F = (L /
// (1682300/809 B) × 172.9 B + 38,486,016 B) / 0.8, ⌈F⌉ in whole Gi by default and never below 2Gi,
// and an explicit natsMemory at or above F is taken as given; the refusal rows below F
// (TestClusteredNatsHubResolverRefusesInvalidInputs) are these rows' negative controls. L sizes
// neither the file store nor the volume: each row's are the table's (tableStore, volumeFor) or
// its explicit ones, and the same arguments without streamMaxBytes give the same two.
func TestClusteredNatsHubSizingFollowsStreamMaxBytes(t *testing.T) {
	t.Parallel()
	type A = gcp.ClusteredNatsHubArgs
	store := tableStore(topology.Declared())
	for _, row := range []struct {
		name           string
		streamMaxBytes int
		edit           func(*A)
		disk, store    int
		memory         string
	}{
		// L = 19.3 GiB / 1.1, rounded down to 18,839,288,366 B: F = (L × 809 / 1682300 ≈ 9.06 M
		// messages × 172.9 B ≈ 1.46 GiB + 0.036 GiB idle) / 0.8 ≈ 1.87 GiB, so natsMemory stays at
		// its 2Gi floor.
		{"F below 2Gi", 18839288366, nil, volumeFor(store), store, "2Gi"},
		// INFRA-546's limit, 41 GiB. The message count at the limit is 44023414784 × 809 / 1682300
		// ≈ 21.17 M; × 172.9 B ≈ 3.41 GiB; + 0.036 GiB idle; / 0.8 ≈ 4.31 GiB (4409.4 MiB), so
		// natsMemory 5Gi.
		{"INFRA-546's limit", infra546StreamMaxBytes, nil, volumeFor(store), store, "5Gi"},
		{"an explicit store above the table's sizes the volume", infra546StreamMaxBytes, func(a *A) { a.MaxFileStoreGb = pulumi.IntRef(store + 8) }, volumeFor(store + 8), store + 8, "5Gi"},
		{"an explicit volume above the default store's", infra546StreamMaxBytes, func(a *A) { a.DiskSizeGb = pulumi.IntRef(volumeFor(store) + 1) }, volumeFor(store) + 1, store, "5Gi"},
		{"an explicit natsMemory above F", infra546StreamMaxBytes, func(a *A) { a.NatsMemory = pulumi.StringRef("4.5Gi") }, volumeFor(store), store, "4.5Gi"},
		{"an explicit natsMemory at F rounded up to a MiB", infra546StreamMaxBytes, func(a *A) { a.NatsMemory = pulumi.StringRef("4410Mi") }, volumeFor(store), store, "4410Mi"},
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
			args.StreamMaxBytes = nil
			without, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			require.Equal(t, []int{s.DiskSizeGb, s.MaxFileStoreGb}, []int{without.DiskSizeGb, without.MaxFileStoreGb}, "streamMaxBytes sized the store or the volume")
		})
	}
}

// The other defaults: the GMP collectors' namespaces admitted to the exporter, two tailnet hosts,
// and the listener at 500m and 1Gi.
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

// The listener runs as its machine id on every address of its own pod at the listener's port,
// serves the Service's tailnet name before the operator's further hosts, and reaches NATS through
// the in-cluster Service, which Env marks remote. ENVOY_NATS_REPLICAS, ENVOY_STREAM_MAX_BYTES and
// ENVOY_NOTIFICATIONS_RETENTION are rendered exactly when natsReplicas, streamMaxBytes and
// notificationsRetention are given. This is core.ListenerConfig.Env's whole output:
// NATS_NKEY_SEED_FILE and ENVOY_API_ALLOW_UNAUTHENTICATED are the container's, added by
// clusteredHubListenerEnv (TestClusteredNatsHubListenerEnvironment, the pod's).
func TestClusteredNatsHubResolvesTheListenerEnvironment(t *testing.T) {
	t.Parallel()
	base := []string{
		"ENVOY_MACHINE_ID=envoy-hub",
		"PORT=9020",
		"ENVOY_LISTEN_HOST=0.0.0.0",
		"ENVOY_ALLOWED_HOSTS=envoy-hub.example-tailnet.ts.net,envoy.example.com",
		"NATS_URLS=nats://envoy-nats.envoy.svc.cluster.local:4222",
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

// streamMaxBytes, unlike natsReplicas, is not the tailnet listener's alone: the hub takes it
// without tailnet.
func TestClusteredNatsHubTakesStreamMaxBytesWithoutTailnet(t *testing.T) {
	t.Parallel()
	args := withoutTailnet(clusteredArgs())
	args.StreamMaxBytes = pulumi.IntRef(1 << 30)
	s, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Nil(t, s.Tailnet)
	require.Equal(t, 1<<30, s.StreamMaxBytes)
}

// The hub's pods, its tailnet hosts and its session listener carry neither pod anti-affinity nor
// the safe-to-evict annotation, so Autopilot's CPU floor for them is 250m, not gcp:Dispatch's
// 500m: a hub pod of natsCpu 300m with its sidecars' 100m (400m) is taken as given, and the
// listener pod, whose listener container is its whole request now that it is a workload of its
// own, is taken at 250m, that floor exactly. Below it each is refused
// (TestClusteredNatsHubResolverRefusesInvalidInputs holds a hub pod of 200m and a listener pod of
// 100m, which the listener's two fixed containers covered the floor for before the split).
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

// 43 bytes is the longest name the hub takes: <name>-listener, the longest name it derives, then
// holds 52 bytes, what a Deployment's name may have for its controller-revision-hash label to
// stay a valid label value. A 44-byte name is refused
// (TestClusteredNatsHubResolverRefusesInvalidInputs).
func TestClusteredNatsHubTakesThe43ByteName(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.Name = strings.Repeat("a", 43)
	s, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Equal(t, args.Name, s.Name)
	require.Len(t, args.Name+"-listener", 52)
}

// A refused input stops the constructor, named as the component and its name, before it
// registers anything.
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

// NewClusteredNatsHub quotes the name in every refusal and registers the component under it, so a
// seed there is refused first, before anything registers, as NewNatsHub refuses one in its own
// name.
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
			// An invalid input beside it shows the name's refusal comes first.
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
