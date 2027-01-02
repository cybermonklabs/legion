package gcp_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	topologycommand "github.com/sjawhar/envoy/infra/topology"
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
	require.Equal(t, "1638MiB", s.GoMemLimit, "GOMEMLIMIT without streamMaxBytes and maxFileStoreGb: 80% of natsMemory")
	require.Equal(t, "", s.StorageClassName)
	require.Equal(t, "", s.PriorityClassName)

	for disk, store := range map[int]int{2: 1, 11: 9, 19: 17, 20: 18, 100: 90} {
		args := clusteredArgs()
		args.DiskSizeGb = pulumi.IntRef(disk)
		s, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err)
		require.Equal(t, store, s.MaxFileStoreGb, "diskSizeGb %d", disk)
	}

	for _, set := range []string{"today", "native", "one"} {
		args := clusteredArgs()
		args.TopologySet, args.DiskSizeGb, args.NatsMemory = &set, pulumi.IntRef(10), pulumi.StringRef("960Mi")
		s, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err, "topologySet %s: a small hub whose stores the topology Job caps", set)
		require.Equal(t, []any{9, "960Mi", "768MiB"}, []any{s.MaxFileStoreGb, s.NatsMemory, s.GoMemLimit}, "topologySet %s", set)
	}

	args := clusteredArgs()
	args.DiskSizeGb, args.MaxFileStoreGb = pulumi.IntRef(tableStoreGiB+7), pulumi.IntRef(tableStoreGiB)
	args.NatsCpu, args.NatsMemory = pulumi.StringRef(sizedCPU), pulumi.StringRef("45Gi")
	args.StorageClassName, args.PriorityClassName = pulumi.StringRef("premium-rwo"), pulumi.StringRef("envoy-critical")
	s, err = gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Equal(t, []any{tableStoreGiB + 7, tableStoreGiB, sizedCPU, "45Gi", "premium-rwo", "envoy-critical"},
		[]any{s.DiskSizeGb, s.MaxFileStoreGb, s.NatsCPU, s.NatsMemory, s.StorageClassName, s.PriorityClassName})
}

const infra546StreamMaxBytes = 44023414784

// tableStoreGiB is the file store the topology table needs, in whole GiB, where ENVOY_NOTIFICATIONS
// counts at its declared limit, and tableDiskGiB the volume a hub takes for it by default.
var (
	tableStoreGiB = int((reconcile.FileStore(topology.Declared(), topology.Retired()) + 1<<30 - 1) >> 30)
	tableDiskGiB  = (10*tableStoreGiB + 8) / 9
)

// sizedCPU is the natsCpu at which Autopilot runs the memory a hub with streamMaxBytes or
// maxFileStoreGb needs, at most 6.5 GiB for each CPU
// (TestClusteredNatsHubMemoryTakesTheMeasuredCostOfAnID).
const sizedCPU = "7"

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
		{"S = 20.3 GiB", 18839288366, nil, tableDiskGiB, tableStoreGiB, "43Gi"},
		{"INFRA-546's limit", infra546StreamMaxBytes, nil, tableDiskGiB, tableStoreGiB, "43Gi"},
		{"an explicit store at the need", infra546StreamMaxBytes, func(a *A) { a.MaxFileStoreGb = pulumi.IntRef(tableStoreGiB) }, tableDiskGiB, tableStoreGiB, "43Gi"},
		{"an explicit store above the need sizes the volume", infra546StreamMaxBytes, func(a *A) { a.MaxFileStoreGb = pulumi.IntRef(3460) }, 3845, 3460, "43Gi"},
		{"an explicit volume just above the default store", infra546StreamMaxBytes, func(a *A) { a.DiskSizeGb = pulumi.IntRef(tableStoreGiB + 1) }, tableStoreGiB + 1, tableStoreGiB, "43Gi"},
		{"a preallocated volume stays at its configured size", infra546StreamMaxBytes, func(a *A) { a.DiskSizeGb = pulumi.IntRef(4000) }, 4000, tableStoreGiB, "43Gi"},
		{"an explicit natsMemory above F", infra546StreamMaxBytes, func(a *A) { a.NatsMemory = pulumi.StringRef("45100Mi") }, tableDiskGiB, tableStoreGiB, "45100Mi"},
		{"an explicit natsMemory at F rounded up to a MiB", infra546StreamMaxBytes, func(a *A) { a.NatsMemory = pulumi.StringRef("43334Mi") }, tableDiskGiB, tableStoreGiB, "43334Mi"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			args.StreamMaxBytes, args.NatsCpu = pulumi.IntRef(row.streamMaxBytes), pulumi.StringRef(sizedCPU)
			if row.edit != nil {
				row.edit(args)
			}
			cpu := *args.NatsCpu
			s, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			require.Equal(t, []any{row.disk, row.store, cpu, row.memory},
				[]any{s.DiskSizeGb, s.MaxFileStoreGb, s.NatsCPU, s.NatsMemory})
		})
	}
}

// With streamMaxBytes or maxFileStoreGb, GOMEMLIMIT is 70% of natsMemory less 2,271 MiB, the most
// memory measured outside nats-server's heap, so its resident memory stays at or under 70% of the
// container's limit, at every size. Such a hub refuses each of these sizes but 48 GiB, below its memory
// floor, so this reads the rule by itself.
func TestClusteredNatsHubGoMemLimitWithStreamMaxBytesHoldsResidentMemoryAt70Percent(t *testing.T) {
	t.Parallel()
	for mebibytes, want := range map[int64]string{32 << 10: "20666MiB", 48 << 10: "32135MiB", 6489: "2271MiB", 6488: "2270MiB"} {
		require.Equal(t, want, gcp.ClusteredHubGoMemLimit(big.NewRat(mebibytes<<20, 1), true), "%d MiB", mebibytes)
	}
}

// agent-infra stops passing streamMaxBytes at a stack's cut to the streams operator and keeps
// maxFileStoreGb, so a GOMEMLIMIT that followed streamMaxBytes alone would change at the cut and
// restart every server.
func TestClusteredNatsHubKeepsItsGoMemLimitWithoutStreamMaxBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, cpu, memory string
		streamMaxBytes    *int
		want              string
	}{
		{"45Gi with streamMaxBytes", sizedCPU, "45Gi", pulumi.IntRef(infra546StreamMaxBytes), "29985MiB"},
		{"45Gi without it", sizedCPU, "45Gi", nil, "29985MiB"},
		{"64Gi with streamMaxBytes", "10", "64Gi", pulumi.IntRef(infra546StreamMaxBytes), "43604MiB"},
		{"64Gi without it", "10", "64Gi", nil, "43604MiB"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			args.DiskSizeGb, args.MaxFileStoreGb = pulumi.IntRef(tableStoreGiB+7), pulumi.IntRef(tableStoreGiB)
			args.NatsCpu, args.NatsMemory, args.StreamMaxBytes = &row.cpu, &row.memory, row.streamMaxBytes
			s, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			require.Equal(t, row.want, s.GoMemLimit)
		})
	}
}

// Each server's file store holds every byte limit the topology table declares, ENVOY_NOTIFICATIONS' at
// the larger of streamMaxBytes and its own, the last limit of each retired stream, which a hub can still
// hold, and a tenth of that sum for the Raft log: the fileStore that `envoy-infra topology list --set one
// --webhook-intake` prints. Each owed term is named. An explicit maxFileStoreGb below the need is refused,
// and one at it is not. The breaks it catches: a store or a retired stream left out, streamMaxBytes counted
// where the declared limit is larger, and no room for the Raft log.
func TestClusteredNatsHubStoreHoldsTheSumOfEveryDeclaredLimit(t *testing.T) {
	t.Parallel()
	at := func(name string, bytes int64, numbers int) string {
		return fmt.Sprintf("%s at %d B, the larger of its declared byte limit and the one its stated terms give, while %d numbers of its input are not known", name, bytes, numbers)
	}
	owed := []string{
		at("KV_envoy_presence", 64<<20, 1),
		at("KV_envoy_listener", 192<<20, 6),
	}
	for _, row := range []struct {
		name           string
		streamMaxBytes *int
		raised         int64
	}{
		{"streamMaxBytes unset", nil, 0},
		{"streamMaxBytes below ENVOY_NOTIFICATIONS' limit", pulumi.IntRef(infra546StreamMaxBytes), 0},
		{"streamMaxBytes above ENVOY_NOTIFICATIONS' limit", pulumi.IntRef(120_000_000_000), 120_000_000_000},
	} {
		t.Run(row.name, func(t *testing.T) {
			rows := topology.Declared()
			i := slices.IndexFunc(rows, func(store topology.Store) bool { return store.Name() == topology.Stream })
			rows[i].Stream.MaxBytes = max(rows[i].Stream.MaxBytes, row.raised)
			need, gotOwed, err := gcp.ClusteredHubStoreNeed(row.streamMaxBytes)
			require.NoError(t, err)
			whole := new(big.Int).Div(new(big.Int).Add(need.Num(), new(big.Int).Sub(need.Denom(), big.NewInt(1))), need.Denom())
			require.Equal(t, reconcile.FileStore(rows, topology.Retired()), whole.Int64())
			require.Equal(t, owed, gotOwed)
		})
	}

	for _, store := range []int{tableStoreGiB - 1, tableStoreGiB} {
		args := clusteredArgs()
		args.MaxFileStoreGb, args.DiskSizeGb, args.NatsCpu = pulumi.IntRef(store), pulumi.IntRef(tableStoreGiB+1), pulumi.StringRef(sizedCPU)
		s, err := gcp.ResolveClusteredNatsHub(args)
		if store < tableStoreGiB {
			var input *core.InputError
			require.ErrorAs(t, err, &input, "maxFileStoreGb %d, a GiB below the need", store)
			require.Equal(t, "maxFileStoreGb", input.Input)
			require.ErrorContains(t, err, fmt.Sprintf("maxFileStoreGb %d is below the ", store))
			continue
		}
		require.NoError(t, err, "maxFileStoreGb %d, at the need", store)
		require.Equal(t, store, s.MaxFileStoreGb)
	}
}

// With streamMaxBytes or maxFileStoreGb, each server's memory holds the ids of ENVOY_NOTIFICATIONS
// at the larger of streamMaxBytes and its declared limit, at the largest heap cost of a 127-byte id
// that nats-server 2.15.4 showed, 539,932,264 B over 2,064,165 ids; the ids of each stream whose row
// states them, those its busiest duplicate window holds at ten times, at that cost or, where they
// have at most 36 bytes, at such an id's, 343,525,786 B over as many; and the subject index of every
// declared store but envoy_webhook_handled, which a hub holds only with the webhook intake, at its R2
// count (topology.Store.SubjectCount) × the largest cost of an entry, 512,179,135 B over 1,600,000 entries, beside the idle memory and the 2,271 MiB outside the heap,
// over the 0.7 of natsMemory that resident memory may take.
// A refusal names which of the two limits counted, the 48 GiB servers where the floor is above them,
// and the largest owed count where it takes a GiB of the floor. The breaks it catches: a hub without
// streamMaxBytes that has no floor, a streamMaxBytes below the declared limit counted in its place,
// a 36-byte id's 166.42 B back for the stream's ids, the CI streams' ids left out, counted at one
// cost or over their whole age, the subject index left out or counted for the delivery stream alone,
// envoy_ci_evidence left out, ENVOY_CI_EVENTS at one subject per message, and the 2,271 MiB left out.
func TestClusteredNatsHubMemoryTakesTheMeasuredCostOfAnID(t *testing.T) {
	t.Parallel()
	require.Equal(t, "539932264/2064165", gcp.ClusteredHubMessageIDBytes.RatString(), "the cost of an id")
	require.Equal(t, "343525786/2064165", gcp.ClusteredHubShortMessageIDBytes.RatString(), "the cost of an id of at most 36 bytes")
	require.Zero(t, gcp.ClusteredHubSubjectEntryBytes.Cmp(big.NewRat(512179135, 1600000)), "the cost of a subject-index entry")

	counts := map[string]int64{}
	var subjects int64
	for _, store := range topology.Declared() {
		subjectCount, _ := store.SubjectCount()
		count, err := strconv.ParseInt(subjectCount.Value, 10, 64)
		require.NoError(t, err)
		counts[store.Name()] = count
		if store.Name() != "KV_"+topology.WebhookHandledBucket {
			subjects += count
		}
	}
	require.EqualValues(t, 21_671_704, subjects, "the subject counts of every declared store but envoy_webhook_handled")
	require.EqualValues(t, 15_099_203, counts["KV_"+topology.CIEvidenceBucket], "envoy_ci_evidence: its byte limit ÷ its mean message size")
	require.EqualValues(t, 12_120, counts[topology.CIEventsStream], "ENVOY_CI_EVENTS: the census model's count its row states")
	require.EqualValues(t, 255_686, counts["KV_"+topology.FanoutStateBucket], "envoy_fanout: one for each key its terms count")

	floorAt := func(notifications int64) *big.Rat {
		want := new(big.Rat).Quo(big.NewRat(notifications, 1), big.NewRat(1682300, 809))
		want.Mul(want, big.NewRat(539932264, 2064165))
		want.Add(want, new(big.Rat).Mul(big.NewRat(18_683_902, 1), big.NewRat(343525786, 2064165)))
		want.Add(want, new(big.Rat).Mul(big.NewRat(21_065_083, 1), big.NewRat(539932264, 2064165)))
		want.Add(want, new(big.Rat).Mul(big.NewRat(subjects, 1), big.NewRat(512179135, 1600000)))
		return want.Add(want, big.NewRat(38486016, 1)).Add(want, big.NewRat(2271<<20, 1)).Quo(want, big.NewRat(7, 10))
	}
	const declared = 109_947_387_904
	require.Negative(t, floorAt(infra546StreamMaxBytes).Cmp(big.NewRat(33<<30, 1)), "33 GiB hold the ids that streamMaxBytes %d alone gives", infra546StreamMaxBytes)
	for _, row := range []struct {
		name           string
		streamMaxBytes *int
		notifications  int64
		floor, refusal string
		above48        bool
	}{
		{"streamMaxBytes unset", nil, declared, "45438261885.3", "42.32 GiB that ENVOY_NOTIFICATIONS at its declared limit of 109947387904 B", false},
		{"streamMaxBytes below ENVOY_NOTIFICATIONS' limit", pulumi.IntRef(infra546StreamMaxBytes), declared, "45438261885.3", "42.32 GiB that ENVOY_NOTIFICATIONS at its declared limit of 109947387904 B", false},
		{"streamMaxBytes above ENVOY_NOTIFICATIONS' limit", pulumi.IntRef(150_000_000_000), 150_000_000_000, "52635614017.2", "49.03 GiB that ENVOY_NOTIFICATIONS at streamMaxBytes 150000000000", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			floor, owed, err := gcp.ClusteredHubMemoryFloor(row.streamMaxBytes)
			require.NoError(t, err)
			require.Equal(t, floorAt(row.notifications).FloatString(1), floor.FloatString(1), "the floor: (each stream's ids × the cost of one + subjects × the cost of an entry + idle + 2,271 MiB) ÷ 0.7")
			require.Equal(t, row.floor, floor.FloatString(1))
			var owedCounts []string
			for _, entry := range owed {
				count, _, _ := strings.Cut(entry, " while")
				owedCounts = append(owedCounts, count)
			}
			require.Equal(t, []string{
				"ENVOY_CI_COPIES at 0 subjects", "ENVOY_CI_RECEIPTS at 0 subjects",
				"KV_envoy_presence at 0 subjects", "KV_envoy_listener at 84780 subjects",
			}, owedCounts)

			for memory, cpu := range map[string]string{"5Gi": "1", "33Gi": sizedCPU} {
				args := clusteredArgs()
				args.DiskSizeGb, args.MaxFileStoreGb = pulumi.IntRef(tableStoreGiB+400), pulumi.IntRef(tableStoreGiB+100)
				args.StreamMaxBytes, args.NatsCpu, args.NatsMemory = row.streamMaxBytes, &cpu, &memory
				_, err = gcp.ResolveClusteredNatsHub(args)
				var input *core.InputError
				require.ErrorAs(t, err, &input, memory)
				require.Equal(t, "natsMemory", input.Input)
				require.ErrorContains(t, err, fmt.Sprintf("natsMemory %q is below the %s and the rest of the topology table need", memory, row.refusal))
				require.ErrorContains(t, err, "the ids in the duplicate windows of ENVOY_CI_EVENTS (18683902 ids at 166.42 B each), ENVOY_CI_COPIES (21065083 ids at 261.57 B each), ENVOY_CI_RECEIPTS (0 ids at 166.42 B each)")
				require.Equal(t, row.above48, strings.Contains(err.Error(), "above the 48 GiB each server of the clustered hub runs with: before you give a server more, make sure that its node can hold it, or lower streamMaxBytes where that is the limit counted"), err)
				require.NotContains(t, err.Error(), "of the floor is for")
				require.ErrorContains(t, err, "4 subject counts are owed")
			}
		})
	}

	refusal := gcp.ClusteredHubMemoryRefusal("5Gi", infra546StreamMaxBytes, "KV_owed", 151_001_859)
	require.ErrorContains(t, refusal, "64.31 GiB of the floor is for KV_owed alone: its 151001859 subjects are a placeholder")
	require.NotContains(t, refusal.Error(), "above the 48 GiB", "a floor of 31.39 GiB")
}

// A hub that is one of two sets of servers holds the rows of that set alone, and is sized by them: the fileStore
// that `envoy-infra topology list --set` prints for it, and a memory floor without the other set's ids and subjects.
// The breaks it catches: a hub for the mail refused for the log's byte limits, and a hub for the log that pays for
// the mail.
func TestClusteredNatsHubIsSizedByTheRowsOfItsSetOfServers(t *testing.T) {
	t.Parallel()
	gib := func(set string, intake ...string) int {
		var stdout, stderr bytes.Buffer
		require.Zero(t, topologycommand.Command(t.Context(), append([]string{"list", "--set", set, "--json"}, intake...), &stdout, &stderr), stderr.String())
		var listing struct {
			FileStore int64 `json:"fileStore"`
		}
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &listing))
		return int((listing.FileStore + 1<<30 - 1) >> 30)
	}
	resolve := func(set *string, store, disk int, memory *string) error {
		args := clusteredArgs()
		args.TopologySet, args.MaxFileStoreGb, args.DiskSizeGb = set, pulumi.IntRef(store), pulumi.IntRef(disk)
		args.NatsCpu, args.NatsMemory = pulumi.StringRef(sizedCPU), memory
		_, err := gcp.ResolveClusteredNatsHub(args)
		return err
	}
	memory := pulumi.StringRef("45Gi")
	native, today, one := pulumi.StringRef("native"), pulumi.StringRef("today"), pulumi.StringRef("one")
	require.NoError(t, resolve(native, 315, 450, memory))
	require.NoError(t, resolve(today, 3460, 3845, memory))
	for _, row := range []struct {
		name string
		set  *string
		need int
	}{
		{"native", native, gib("native")},
		{"today", today, gib("today", "--webhook-intake")},
		{"one", one, tableStoreGiB},
		{"unset", nil, tableStoreGiB},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.NoError(t, resolve(row.set, row.need, row.need+400, memory), "maxFileStoreGb %d, at the need", row.need)
			var input *core.InputError
			require.ErrorAs(t, resolve(row.set, row.need-1, row.need+400, memory), &input)
			require.Equal(t, "maxFileStoreGb", input.Input)
		})
	}

	var input *core.InputError
	require.ErrorAs(t, resolve(pulumi.StringRef("mail"), 315, 450, memory), &input)
	require.Equal(t, "topologySet", input.Input)
	require.ErrorAs(t, resolve(native, 315, 450, pulumi.StringRef("2Gi")), &input)
	require.Equal(t, "natsMemory", input.Input)
	require.NotContains(t, input.Error(), "ENVOY_NOTIFICATIONS")
	args := clusteredArgs()
	args.TopologySet, args.StreamMaxBytes, args.NatsCpu = native, pulumi.IntRef(infra546StreamMaxBytes), pulumi.StringRef(sizedCPU)
	_, err := gcp.ResolveClusteredNatsHub(args)
	require.ErrorAs(t, err, &input)
	require.Equal(t, "streamMaxBytes", input.Input)
}

// The memory floor counts each store that the topology command makes without --webhook-intake, and leaves
// out exactly the one that the flag adds, envoy_webhook_handled.
func TestClusteredNatsHubMemoryLeavesOutOnlyTheStoreOfTheWebhookIntake(t *testing.T) {
	t.Parallel()
	listed := func(flags ...string) []string {
		var stdout, stderr bytes.Buffer
		require.Zero(t, topologycommand.Command(t.Context(), append([]string{"list", "--set", "one", "--json"}, flags...), &stdout, &stderr), stderr.String())
		var listing struct {
			Stores []struct {
				Name string `json:"name"`
			} `json:"stores"`
		}
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &listing))
		names := make([]string, 0, len(listing.Stores))
		for _, store := range listing.Stores {
			names = append(names, store.Name)
		}
		return names
	}
	var counted []string
	for _, store := range gcp.ClusteredHubMemoryStores(topology.Declared()) {
		counted = append(counted, store.Name())
	}
	require.ElementsMatch(t, listed(), counted)
	require.ElementsMatch(t, listed("--webhook-intake"), append(counted, "KV_"+topology.WebhookHandledBucket))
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
			if row.streamMaxBytes != nil {
				args.NatsCpu = pulumi.StringRef(sizedCPU)
			}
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
	args.StreamMaxBytes, args.NatsCpu = pulumi.IntRef(1<<30), pulumi.StringRef(sizedCPU)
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
