package gcp_test

import (
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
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
		Kubeconfig:       pulumi.String(kubeconfig),
		Namespace:        "envoy",
		Name:             "envoy-nats",
		ServiceName:      "example-nats",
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
			"serviceUrl": "nats://example-nats.envoy.svc.cluster.local:4222",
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
	require.Equal(t, "1638MiB", s.GoMemLimit, "GOMEMLIMIT without streamMaxBytes: 80% of natsMemory")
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
	args.DiskSizeGb, args.MaxFileStoreGb = pulumi.IntRef(tableStoreGiB+7), pulumi.IntRef(tableStoreGiB)
	args.NatsCpu, args.NatsMemory = pulumi.StringRef("2"), pulumi.StringRef("6Gi")
	args.StorageClassName, args.PriorityClassName = pulumi.StringRef("premium-rwo"), pulumi.StringRef("envoy-critical")
	s, err = gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Equal(t, []any{tableStoreGiB + 7, tableStoreGiB, "2", "6Gi", "premium-rwo", "envoy-critical"},
		[]any{s.DiskSizeGb, s.MaxFileStoreGb, s.NatsCPU, s.NatsMemory, s.StorageClassName, s.PriorityClassName})
}

const infra546StreamMaxBytes = 44023414784

// tableStoreGiB is the file store the topology table needs, in whole GiB, where ENVOY_NOTIFICATIONS
// counts at its declared limit: ⌈2,291.59 GiB⌉ (TestClusteredNatsHubStoreHoldsTheSumOfEveryDeclaredLimit).
const tableStoreGiB = 2292

// sizedCPU is the natsCpu at which Autopilot runs the memory a hub with streamMaxBytes needs, at
// most 6.5 GiB for each CPU (TestClusteredNatsHubMemoryTakesTheMeasuredCostOfAnID).
const sizedCPU = "14"

const exampleMachineClass = "example-hub-machines"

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
		{"S = 20.3 GiB", 18839288366, nil, 2547, tableStoreGiB, "81Gi"},
		{"INFRA-546's limit", infra546StreamMaxBytes, nil, 2547, tableStoreGiB, "85Gi"},
		{"S above ENVOY_NOTIFICATIONS' declared limit raises the store", 120_000_000_000, func(a *A) { a.NatsCpu = pulumi.StringRef("16") }, 2558, 2302, "98Gi"},
		{"an explicit store at the need", infra546StreamMaxBytes, func(a *A) { a.MaxFileStoreGb = pulumi.IntRef(tableStoreGiB) }, 2547, tableStoreGiB, "85Gi"},
		{"an explicit store above the need sizes the volume", infra546StreamMaxBytes, func(a *A) { a.MaxFileStoreGb = pulumi.IntRef(2295) }, 2550, 2295, "85Gi"},
		{"an explicit volume just above the default store", infra546StreamMaxBytes, func(a *A) { a.DiskSizeGb = pulumi.IntRef(tableStoreGiB + 1) }, tableStoreGiB + 1, tableStoreGiB, "85Gi"},
		{"an explicit natsMemory above F", infra546StreamMaxBytes, func(a *A) { a.NatsMemory = pulumi.StringRef("86Gi") }, 2547, tableStoreGiB, "86Gi"},
		{"an explicit natsMemory at F rounded up to a MiB", infra546StreamMaxBytes, func(a *A) { a.NatsMemory = pulumi.StringRef("86736Mi") }, 2547, tableStoreGiB, "86736Mi"},
		{"the default natsMemory on 5 CPUs of named machines", infra546StreamMaxBytes, func(a *A) {
			a.NatsComputeClassName, a.NatsCpu = pulumi.StringRef(exampleMachineClass), pulumi.StringRef("5")
		}, 2547, tableStoreGiB, "85Gi"},
		{"an explicit natsMemory at F rounded up to a MiB on 5 CPUs of named machines", infra546StreamMaxBytes, func(a *A) {
			a.NatsComputeClassName, a.NatsCpu, a.NatsMemory = pulumi.StringRef(exampleMachineClass), pulumi.StringRef("5"), pulumi.StringRef("86736Mi")
		}, 2547, tableStoreGiB, "86736Mi"},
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

// With streamMaxBytes, GOMEMLIMIT is 70% of natsMemory less 2,271 MiB, the most memory measured
// outside nats-server's heap, so its resident memory stays at or under 70% of the container's
// limit. Every hub with streamMaxBytes refuses 32 GiB and 48 GiB, below its memory floor, so this
// reads the rule by itself.
func TestClusteredNatsHubGoMemLimitWithStreamMaxBytesHoldsResidentMemoryAt70Percent(t *testing.T) {
	t.Parallel()
	require.Equal(t, "20666MiB", gcp.ClusteredHubGoMemLimit(big.NewRat(32<<30, 1), true))
	require.Equal(t, "32135MiB", gcp.ClusteredHubGoMemLimit(big.NewRat(48<<30, 1), true))
}

// Each server's file store holds every byte limit the topology table declares, the CI state
// bucket's 16,231 MiB among them, ENVOY_NOTIFICATIONS' at the larger of streamMaxBytes and its own;
// a tenth of that sum for the Raft log; and the held raise's headroom: 3 lossy recoveries × (their
// W + P_src_max), each at R7's lower bound of 173,520 heads × (87,207 B + the 4,608-byte source
// header) while the table holds no context bucket, plus the barriers of the other 144 holds in 72
// hours on ENVOY_NOTIFICATIONS and ENVOY_MAILBOXES. Each owed term is named, so a row or an input
// that lands fails this test until it is updated. An explicit maxFileStoreGb below the need is
// refused, and one at it is not. The breaks it catches: the buckets' fixed 1 GiB in place of the
// table's limits, the headroom of one hold or of none, P_src_max without the source header, and an
// account storage limit without 3 × (the largest W + P_src_max).
func TestClusteredNatsHubStoreHoldsTheSumOfEveryDeclaredLimit(t *testing.T) {
	t.Parallel()
	const (
		notifications = 109_947_387_904
		declared      = 1_992_387_705_344
		fanout        = 157_049_421_824
		mailboxes     = 1_048_576
		control       = 618_659_840
		placeholders  = fanout - 64<<20 + mailboxes + control
		heads         = 8 * 10 * 2_169
		pSrcMax       = heads*87_207 + heads*4_608
		lossyW        = pSrcMax
		otherHolds    = 144 * 2 * (84 + 127)
		headroom      = 3*(lossyW+pSrcMax) + otherHolds
	)
	var sum int64
	limits := map[string]int64{}
	for _, store := range append(topology.Declared(), topology.SessionConsumersInput()) {
		limits[store.Name()] = store.Config().MaxBytes
		sum += max(store.Config().MaxBytes, 0)
	}
	require.EqualValues(t, declared, sum, "the topology table's byte limits")
	require.EqualValues(t, 22_723<<20, limits["KV_"+topology.CIStateBucket], "the CI state bucket's limit is among them")
	require.EqualValues(t, notifications, limits[topology.Stream])

	owed := func(counted int64) []string {
		at := func(name string, bytes int64, owners string) string {
			return fmt.Sprintf("%s at %d B, the larger of its declared byte limit and the one its stated terms give, while its input is owed to %s", name, bytes, owners)
		}
		return []string{
			at("ENVOY_NOTIFICATIONS", counted, "INFRA-7049, INFRA-8632, INFRA-8633"),
			at("ENVOY_MAILBOXES", mailboxes, "INFRA-7049, INFRA-8633"),
			at("ENVOY_CONTROL", control, "INFRA-8632, INFRA-8633"),
			at("KV_envoy_fanout", fanout, "INFRA-7049, INFRA-8633"),
			at("KV_envoy_session_consumers", 64<<20, "INFRA-7052"),
			"P_src_max at 15931738800 B, R7's lower bound: the table declares no KV_envoy_context_records row and no context source",
			"the largest W of a lossy recovery at P_src_max, 15931738800 B (R7)",
		}
	}
	for _, row := range []struct {
		name           string
		streamMaxBytes *int
		counted        int64
	}{
		{"streamMaxBytes unset", nil, notifications},
		{"streamMaxBytes below ENVOY_NOTIFICATIONS' limit", pulumi.IntRef(infra546StreamMaxBytes), notifications},
		{"streamMaxBytes above ENVOY_NOTIFICATIONS' limit", pulumi.IntRef(120_000_000_000), 120_000_000_000},
	} {
		t.Run(row.name, func(t *testing.T) {
			limits := big.NewRat(declared-notifications+row.counted+placeholders, 1)
			want := new(big.Rat).Mul(limits, big.NewRat(11, 10))
			want.Add(want, big.NewRat(headroom, 1))
			need, gotOwed, err := gcp.ClusteredHubStoreNeed(row.streamMaxBytes)
			require.NoError(t, err)
			require.Equal(t, want.FloatString(1), need.FloatString(1), "the need: 1.1 × the limits + 3 × (W + P_src_max) + the other holds' W")
			require.Equal(t, owed(row.counted), gotOwed)
		})
	}

	need, _, err := gcp.ClusteredHubStoreNeed(nil)
	require.NoError(t, err)
	require.Equal(t, "2291.59", new(big.Rat).Quo(need, big.NewRat(1<<30, 1)).FloatString(2))
	for _, store := range []int{tableStoreGiB - 1, tableStoreGiB} {
		args := clusteredArgs()
		args.MaxFileStoreGb, args.DiskSizeGb = pulumi.IntRef(store), pulumi.IntRef(tableStoreGiB+1)
		s, err := gcp.ResolveClusteredNatsHub(args)
		if store < tableStoreGiB {
			var input *core.InputError
			require.ErrorAs(t, err, &input, "maxFileStoreGb %d, a GiB below the need", store)
			require.Equal(t, "maxFileStoreGb", input.Input)
			require.ErrorContains(t, err, fmt.Sprintf("maxFileStoreGb %d is below the 2291.6 GiB the topology table needs", store))
			continue
		}
		require.NoError(t, err, "maxFileStoreGb %d, at the need", store)
		require.Equal(t, store, s.MaxFileStoreGb)
	}

	for _, args := range []*gcp.ClusteredNatsHubArgs{clusteredArgs(), calloutClusteredHub()} {
		s, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err)
		for account, limit := range accountStoreLimits(t, s.AuthConf) {
			require.GreaterOrEqual(t, limit, int64(topology.Replicas*(lossyW+pSrcMax)),
				"account %s's storage limit holds R × (the largest W + P_src_max)", account)
		}
	}
}

// With streamMaxBytes, each server's memory holds the stream's ids at the largest heap cost of a
// 127-byte id that nats-server 2.15.4 showed, 539,932,264 B over 2,064,165 ids, and the subject index of
// every declared store at its R2 count (topology.Store.SubjectCount) × the largest cost of an
// entry, 512,179,135 B over 1,600,000 entries, beside the idle memory and the 2,271 MiB outside
// the heap, over the 0.7 of natsMemory that resident memory may take.
// At production's inputs the floor is above the 32 GiB servers, and the hub is refused. The
// breaks it catches: a 36-byte id's 166.42 B back for an id, the subject index left out or counted for the
// delivery stream alone, envoy_ci_evidence left out, ENVOY_CI_EVENTS at one subject per
// message, and the 2,271 MiB left out.
func TestClusteredNatsHubMemoryTakesTheMeasuredCostOfAnID(t *testing.T) {
	t.Parallel()
	require.Equal(t, "539932264/2064165", gcp.ClusteredHubMessageIDBytes.RatString(), "the cost of an id")
	require.Zero(t, gcp.ClusteredHubSubjectEntryBytes.Cmp(big.NewRat(512179135, 1600000)), "the cost of a subject-index entry")

	counts := map[string]int64{}
	var subjects int64
	for _, store := range topology.Declared() {
		count, err := strconv.ParseInt(store.SubjectCount().Value, 10, 64)
		require.NoError(t, err)
		counts[store.Name()] = count
		subjects += count
	}
	require.EqualValues(t, 174_023_207, subjects, "the subject counts of every declared store")
	require.EqualValues(t, 15_099_203, counts["KV_"+topology.CIEvidenceBucket], "envoy_ci_evidence: its byte limit ÷ its mean message size")
	require.EqualValues(t, 12_120, counts[topology.CIEventsStream], "ENVOY_CI_EVENTS: the census model's count its row states")
	require.EqualValues(t, 151_001_859, counts["KV_"+topology.FanoutStateBucket], "envoy_fanout: the messages its stated terms count")

	floor, owed, err := gcp.ClusteredHubMemoryFloor(infra546StreamMaxBytes)
	require.NoError(t, err)
	want := new(big.Rat).Quo(big.NewRat(infra546StreamMaxBytes, 1), big.NewRat(1682300, 809))
	want.Mul(want, big.NewRat(539932264, 2064165))
	want.Add(want, new(big.Rat).Mul(big.NewRat(subjects, 1), big.NewRat(512179135, 1600000)))
	want.Add(want, big.NewRat(38486016, 1)).Add(want, big.NewRat(2271<<20, 1)).Quo(want, big.NewRat(7, 10))
	require.Equal(t, want.FloatString(1), floor.FloatString(1), "the floor: (ids × the cost of an id + subjects × the cost of an entry + idle + 2,271 MiB) ÷ 0.7")
	require.Equal(t, "90949055067.4", floor.FloatString(1))
	var owedCounts []string
	for _, entry := range owed {
		count, _, _ := strings.Cut(entry, " while")
		owedCounts = append(owedCounts, count)
	}
	require.Equal(t, []string{
		"ENVOY_MAILBOXES at 806 subjects", "ENVOY_CONTROL at 5760 subjects", "ENVOY_CI_COPIES at 0 subjects",
		"ENVOY_CI_RECEIPTS at 0 subjects", "KV_envoy_fanout at 151001859 subjects",
	}, owedCounts)

	production := clusteredArgs()
	production.StreamMaxBytes, production.NatsCpu, production.NatsMemory = pulumi.IntRef(infra546StreamMaxBytes), pulumi.StringRef("1"), pulumi.StringRef("5Gi")
	_, err = gcp.ResolveClusteredNatsHub(production)
	var input *core.InputError
	require.ErrorAs(t, err, &input, "production's 5Gi on 1 CPU")
	require.Equal(t, "natsMemory", input.Input)
	require.ErrorContains(t, err, `natsMemory "5Gi" is below the 84.71 GiB that streamMaxBytes 44023414784 and the topology table need`)
	require.ErrorContains(t, err, "above the 32 GiB each server of the clustered hub runs with")
	require.ErrorContains(t, err, "5 subject counts are owed")

	production.NatsComputeClassName = pulumi.StringRef(exampleMachineClass)
	production.NatsCpu, production.NatsMemory = pulumi.StringRef("5"), pulumi.StringRef("48Gi")
	_, err = gcp.ResolveClusteredNatsHub(production)
	require.ErrorAs(t, err, &input, "48Gi on 5 CPUs of named machines")
	require.Equal(t, "natsMemory", input.Input)
	require.ErrorContains(t, err, `natsMemory "48Gi" is below the 84.71 GiB that streamMaxBytes 44023414784 and the topology table need`)
	require.NotContains(t, err.Error(), "32 GiB", "a hub on named machines runs with their memory")
}

// accountStoreLimits is each account's JetStream file-store limit that authConf declares, under any
// of the keys nats-server takes for it.
func accountStoreLimits(t *testing.T, authConf string) map[string]int64 {
	t.Helper()
	config, err := conf.Parse(authConf)
	require.NoError(t, err)
	accounts, _ := config["accounts"].(map[string]any)
	limits := map[string]int64{}
	for name, account := range accounts {
		block, _ := account.(map[string]any)
		jetstream, _ := block["jetstream"].(map[string]any)
		for key, value := range jetstream {
			switch strings.ToLower(key) {
			case "max_store", "max_file", "max_disk", "store", "disk":
				limit, ok := value.(int64)
				require.True(t, ok, "account %s's %s is %v, a size", name, key, value)
				limits[name] = limit
			}
		}
	}
	return limits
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

// For a pod on the machines that a compute class names, GKE sets no minimum, and its maximum is the
// machine's capacity. So a hub with natsComputeClassName takes each size that Autopilot's
// general-purpose bounds refuse, and the same size without the class is still refused. The breaks it
// catches: any one of those bounds held on named machines, and any one of them dropped for a hub
// that names no class.
func TestClusteredNatsHubOnNamedMachinesIsHeldToNoGeneralPurposeBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, cpu, memory, refused string }{
		{"more than 6.5 GiB for each CPU", "5", "48Gi", "natsCpu"},
		{"less than 1 GiB for each CPU", "4", "2Gi", "natsMemory"},
		{"a CPU below the minimum", "100m", "512Mi", "natsCpu"},
		{"a CPU above the maximum", "30", "64Gi", "natsCpu"},
		{"a memory below the minimum", "400m", "256Mi", "natsMemory"},
		{"a memory above the maximum", "20", "110Gi", "natsMemory"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			args.NatsCpu, args.NatsMemory = pulumi.StringRef(row.cpu), pulumi.StringRef(row.memory)
			_, err := gcp.ResolveClusteredNatsHub(args)
			requireInputError(t, err, row.refused)

			args.NatsComputeClassName = pulumi.StringRef(exampleMachineClass)
			s, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			require.Equal(t, []string{row.cpu, row.memory}, []string{s.NatsCPU, s.NatsMemory})
		})
	}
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
