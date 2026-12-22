package gcp_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	eventStoreType       = "envoy-infra:gcp:EventStore"
	eventStoreStateful   = "kubernetes:apps/v1:StatefulSet"
	eventStoreClassType  = "kubernetes:storage.k8s.io/v1:StorageClass"
	eventStoreServerURL  = "nats://envoy-nats.envoy.svc.cluster.local:4222"
	eventStoreImage      = "example.invalid/clickhouse-server@sha256:3333333333333333333333333333333333333333333333333333333333333333"
	eventStoreReaderImg  = "example.invalid/connect@sha256:4444444444444444444444444444444444444444444444444444444444444444"
	eventStoreURN        = "urn:pulumi:s::p::" + eventStoreType + "::example-store"
	eventStoreProviderOf = "urn:pulumi:s::p::" + eventStoreType + "$" + kubernetesProviderType + "::event-store-kubernetes::"
)

// eventStoreResolvedSeedInputs are gcp:EventStore's string Inputs, which may come from another
// resource and so are checked for a seed once they resolve, not by the resolver.
var eventStoreResolvedSeedInputs = []string{"kubeconfig", "natsUrls"}

// eventStoreKubernetesTypes are what the default store registers on its own Kubernetes provider:
// its StorageClass, the config.d and scripts ConfigMaps and the users.d Secret, the headless
// Service, the server's NetworkPolicy and StatefulSet, and the reader's ConfigMap, Secret,
// Deployment and NetworkPolicy.
var eventStoreKubernetesTypes = []string{
	eventStoreClassType, configMapType, configMapType, kubeSecretType, serviceType, networkPolicyType, eventStoreStateful,
	configMapType, kubeSecretType, deploymentType, networkPolicyType,
}

func eventStoreArgs() *gcp.EventStoreArgs {
	return &gcp.EventStoreArgs{
		Kubeconfig:         pulumi.String(kubeconfig),
		Namespace:          "event-store",
		Image:              eventStoreImage,
		ReaderImage:        eventStoreReaderImg,
		NatsUrls:           pulumi.ToStringArray([]string{eventStoreServerURL}),
		NatsSeedSecretName: "event-store-reader-seed",
		NatsSeedSecretKey:  "seed",
		ClientNamespaces:   []string{"dispatch"},
	}
}

// runEventStore constructs a store named example-store from args under the mocks, with the random
// provider a consumer's program gives it.
func runEventStore(t *testing.T, args *gcp.EventStoreArgs) (*pulumitest.Mocks, error) {
	t.Helper()
	return runEventStoreNamed(t, "example-store", args, newRandomProvider)
}

func runEventStoreNamed(t *testing.T, name string, args *gcp.EventStoreArgs, providers ...func(*pulumi.Context) (pulumi.ProviderResource, error)) (*pulumitest.Mocks, error) {
	t.Helper()
	m := newMocks()
	return m, runEventStoreOn(m, name, args, providers...)
}

// runEventStoreOn is runEventStoreNamed on mocks the caller owns, so a test can change what they
// compute.
func runEventStoreOn(m *pulumitest.Mocks, name string, args *gcp.EventStoreArgs, providers ...func(*pulumi.Context) (pulumi.ProviderResource, error)) error {
	return m.Run(func(ctx *pulumi.Context) error {
		var opts []pulumi.ResourceOption
		for _, newProvider := range providers {
			provider, err := newProvider(ctx)
			if err != nil {
				return err
			}
			opts = append(opts, pulumi.Providers(provider))
		}
		_, err := gcp.NewEventStore(ctx, name, args, opts...)
		return err
	})
}

func runDefaultEventStore(t *testing.T) *pulumitest.Mocks {
	t.Helper()
	m, err := runEventStore(t, eventStoreArgs())
	require.NoError(t, err)
	return m
}

// podTemplateOf is the pod template of the workload of type typ named name, every wrapper off.
func podTemplateOf(t *testing.T, m *pulumitest.Mocks, typ, name string) map[string]any {
	t.Helper()
	return normalizedProperty(m.Named(t, typ, name).Inputs["spec"].ObjectValue()["template"]).(map[string]any)
}

// requireTemplateGolden pins a pod template whole, but for each annotation that digests a file
// package eventstore renders, which the golden names by the file and this checks against it, so a
// change to a file's text, which its own golden pins, leaves these goldens as they are.
func requireTemplateGolden(t *testing.T, template map[string]any, golden string, files ...templateFile) {
	t.Helper()
	annotations := template["metadata"].(map[string]any)["annotations"].(map[string]any)
	digests := map[string]struct{ name, text string }{
		"envoy-infra.sjawhar.dev/config":        {"eventstore.ConfigXML()", eventstore.ConfigXML()},
		"envoy-infra.sjawhar.dev/scripts":       {"eventstore.AccessSync()", eventstore.AccessSync()},
		"envoy-infra.sjawhar.dev/reader-config": {"eventstore.ReaderConfig()", eventstore.ReaderConfig()},
	}
	for _, f := range files {
		digests[f.annotation] = struct{ name, text string }{f.name, f.text}
	}
	for annotation, file := range digests {
		if digest, ok := annotations[annotation]; ok {
			sum := sha256.Sum256([]byte(file.text))
			require.Equal(t, hex.EncodeToString(sum[:]), digest, annotation)
			annotations[annotation] = "SHA-256 of " + file.name
		}
	}
	got, err := json.MarshalIndent(template, "", "  ")
	require.NoError(t, err)
	require.Equal(t, readGolden(t, golden), string(got)+"\n")
}

// templateFile is a file package eventstore renders whose SHA-256 a pod annotation holds, for
// requireTemplateGolden, beside the files every store renders.
type templateFile struct{ annotation, name, text string }

// This golden is the component's declaration: every resource the default inputs register, with
// the name and the parent each is given.
func TestEventStoreRegistrationsMatchTheGolden(t *testing.T) {
	t.Parallel()
	require.Equal(t, readGolden(t, "event-store-registrations.golden"), dispatchRegistrations(runDefaultEventStore(t)))
}

// The server's pod runs ClickHouse on the image's entrypoint beside the access-sync sidecar, both
// as the image's clickhouse user, with config.d and users.d mounted whole and the data on the
// claim; the annotations roll it on a config.d or script change.
func TestEventStoreServerPodMatchesGolden(t *testing.T) {
	t.Parallel()
	requireTemplateGolden(t, podTemplateOf(t, runDefaultEventStore(t), eventStoreStateful, "event-store"), "event-store-server-pod.golden")
}

// The reader's pod runs Redpanda Connect on telemetry's nkey configuration, with the seed mounted
// from the consumer's Secret, legion_connect's password from the component's, and no token.
func TestEventStoreReaderPodMatchesGolden(t *testing.T) {
	t.Parallel()
	requireTemplateGolden(t, podTemplateOf(t, runDefaultEventStore(t), deploymentType, "event-store-reader"), "event-store-reader-pod.golden")
}

// Each object holds what package eventstore renders, its goldens' (eventstore/testdata): config.d,
// the access-sync script and the reader's configuration as plain data, and users.d, for the
// passwords the component generated, and legion_connect's password, as secrets.
func TestEventStoreObjectsHoldWhatEventstoreRenders(t *testing.T) {
	t.Parallel()
	m := runDefaultEventStore(t)
	data := func(typ, name, key string) map[string]any {
		return normalizedProperty(m.Named(t, typ, name).Inputs[resource.PropertyKey(key)]).(map[string]any)
	}
	require.Equal(t, map[string]any{"legion.xml": eventstore.ConfigXML()}, data(configMapType, "event-store-config", "data"))
	require.Equal(t, map[string]any{"access-sync.sh": eventstore.AccessSync()}, data(configMapType, "event-store-scripts", "data"))
	require.Equal(t, map[string]any{"redpanda-connect.yaml": eventstore.ReaderConfig()}, data(configMapType, "event-store-reader", "data"))

	// The mocks give each RandomPassword the result <name>-result.
	secretValue := func(name, key string) string {
		data, secret := pulumitest.Plain(m.Named(t, kubeSecretType, name).Inputs["stringData"])
		require.True(t, secret, "%s's data is a secret", name)
		value, _ := pulumitest.Plain(data.ObjectValue()[resource.PropertyKey(key)])
		return value.StringValue()
	}
	require.Equal(t, eventstore.UsersXML(eventstore.Passwords{
		Schema: "event-store-schema-password-result", BusWriter: "event-store-connect-password-result",
		Reader: "event-store-read-password-result", DispatchReader: "event-store-dispatch-password-result",
	}), secretValue("event-store-users", "users.xml"))
	require.Equal(t, "event-store-connect-password-result", secretValue("event-store-reader", "clickhouse-password"))

	for _, r := range registrationsOf(m, randomPasswordType) {
		require.Equal(t, eventStoreURN, r.RPC.GetParent(), r.Name)
		require.EqualValues(t, 32, r.Inputs["length"].NumberValue(), r.Name)
		require.False(t, r.Inputs["special"].BoolValue(), "%s is letters and digits alone", r.Name)
	}
	require.Len(t, registrationsOf(m, randomPasswordType), 4)
}

// The StatefulSet is protected, so a change that would replace it fails the preview; it waits on
// every object its pod mounts and on the StorageClass; and its one claim, diskSizeGb on that
// class, is retained when the StatefulSet is deleted or scaled down.
func TestEventStoreStatefulSetIsProtectedAndKeepsItsClaim(t *testing.T) {
	t.Parallel()
	m := runDefaultEventStore(t)
	set := m.Named(t, eventStoreStateful, "event-store")
	require.True(t, set.RPC.GetProtect(), "the StatefulSet is protected")
	for _, r := range m.Registrations() {
		if r.Type != eventStoreStateful && r.RPC != nil {
			require.False(t, r.RPC.GetProtect(), "%s %s is not protected", r.Type, r.Name)
		}
	}
	deps := set.RPC.GetDependencies()
	for _, dep := range []string{
		"kubernetes:storage.k8s.io/v1:StorageClass::event-store", "kubernetes:core/v1:ConfigMap::event-store-config",
		"kubernetes:core/v1:ConfigMap::event-store-scripts", "kubernetes:core/v1:Secret::event-store-users",
	} {
		require.True(t, slices.ContainsFunc(deps, func(urn string) bool { return strings.HasSuffix(urn, "$"+dep) }), "the StatefulSet waits on %s: %v", dep, deps)
	}
	spec := normalizedProperty(set.Inputs["spec"]).(map[string]any)
	require.EqualValues(t, 1, spec["replicas"])
	require.Equal(t, "event-store", spec["serviceName"])
	require.Equal(t, map[string]any{"whenDeleted": "Retain", "whenScaled": "Retain"}, spec["persistentVolumeClaimRetentionPolicy"])
	require.Equal(t, []any{map[string]any{
		"metadata": map[string]any{"name": "data"},
		"spec": map[string]any{
			"accessModes":      []any{"ReadWriteOnce"},
			"storageClassName": "event-store-event-store",
			"resources":        map[string]any{"requests": map[string]any{"storage": "100Gi"}},
		},
	}}, spec["volumeClaimTemplates"])
}

// Without storageClassName the component declares its own class, pd-balanced, reclaim policy
// Retain, bound once the pod is scheduled and expandable, named for the namespace and the store,
// since a class is the cluster's; with it, the claim names that class and none is declared.
func TestEventStoreDeclaresItsOwnStorageClassOnlyWithoutOne(t *testing.T) {
	t.Parallel()
	class := inputsOf(runDefaultEventStore(t).One(t, eventStoreClassType))
	require.Equal(t, map[string]any{
		"apiVersion":           "storage.k8s.io/v1",
		"kind":                 "StorageClass",
		"metadata":             map[string]any{"name": "event-store-event-store"},
		"provisioner":          "pd.csi.storage.gke.io",
		"parameters":           map[string]any{"type": "pd-balanced"},
		"reclaimPolicy":        "Retain",
		"volumeBindingMode":    "WaitForFirstConsumer",
		"allowVolumeExpansion": true,
	}, class)

	args := eventStoreArgs()
	args.StorageClassName = pulumi.StringRef("example-ssd")
	args.DiskSizeGb = pulumi.IntRef(250)
	m, err := runEventStore(t, args)
	require.NoError(t, err)
	require.Empty(t, registrationsOf(m, eventStoreClassType))
	claim := normalizedProperty(m.Named(t, eventStoreStateful, "event-store").Inputs["spec"]).(map[string]any)["volumeClaimTemplates"].([]any)[0].(map[string]any)["spec"].(map[string]any)
	require.Equal(t, "example-ssd", claim["storageClassName"])
	require.Equal(t, map[string]any{"requests": map[string]any{"storage": "250Gi"}}, claim["resources"])
}

// The server's pods admit the HTTP and native ports from every pod of each client namespace and
// the native port from the reader alone; the reader's pods admit nothing.
func TestEventStoreNetworkPolicies(t *testing.T) {
	t.Parallel()
	args := eventStoreArgs()
	args.ClientNamespaces = []string{"dispatch", "legion"}
	m, err := runEventStore(t, args)
	require.NoError(t, err)
	namespaces := []any{
		map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "dispatch"}}},
		map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "legion"}}},
	}
	port := func(n int) []any { return []any{map[string]any{"port": float64(n)}} }
	server := normalizedProperty(m.Named(t, networkPolicyType, "event-store").Inputs["spec"]).(map[string]any)
	require.Equal(t, map[string]any{"matchLabels": map[string]any{
		"app.kubernetes.io/name": "clickhouse", "app.kubernetes.io/instance": "event-store", "app.kubernetes.io/component": "event-store",
	}}, server["podSelector"])
	require.Equal(t, []any{"Ingress"}, server["policyTypes"])
	require.Equal(t, []any{
		map[string]any{"from": namespaces, "ports": port(8123)},
		map[string]any{"from": namespaces, "ports": port(9000)},
		map[string]any{"from": []any{map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{
			"app.kubernetes.io/name": "redpanda-connect", "app.kubernetes.io/instance": "event-store", "app.kubernetes.io/component": "event-store-reader",
		}}}}, "ports": port(9000)},
	}, server["ingress"])
	reader := normalizedProperty(m.Named(t, networkPolicyType, "event-store-reader").Inputs["spec"]).(map[string]any)
	require.Equal(t, []any{"Ingress"}, reader["policyTypes"])
	require.Nil(t, reader["ingress"], "the reader admits nothing")
	require.Equal(t, podTemplateOf(t, m, deploymentType, "event-store-reader")["metadata"].(map[string]any)["labels"], reader["podSelector"].(map[string]any)["matchLabels"])
}

// The store builds its own Kubernetes provider, its child, from kubeconfig, kept secret, with
// server-side apply and mutable ConfigMaps and Secrets, and every Kubernetes child runs on it.
func TestEventStoreBuildsItsOwnKubernetesProvider(t *testing.T) {
	t.Parallel()
	m := runDefaultEventStore(t)
	provider := m.Named(t, kubernetesProviderType, "event-store-kubernetes")
	require.Equal(t, eventStoreURN, provider.RPC.GetParent())
	value, secret := pulumitest.Plain(provider.Inputs["kubeconfig"])
	require.True(t, secret, "the kubeconfig reaches the provider as a secret")
	require.Equal(t, kubeconfig, value.StringValue())
	require.True(t, provider.Inputs["enableServerSideApply"].BoolValue())
	require.True(t, provider.Inputs["enableConfigMapMutable"].BoolValue())
	require.True(t, provider.Inputs["enableSecretMutable"].BoolValue())
	var kube []string
	for _, r := range m.Registrations() {
		if !strings.HasPrefix(r.Type, "kubernetes:") {
			continue
		}
		kube = append(kube, r.Type)
		require.Equal(t, eventStoreURN, r.RPC.GetParent(), "%s %s is the store's child", r.Type, r.Name)
		require.Contains(t, r.RPC.GetProvider(), eventStoreProviderOf, "%s %s runs on the store's provider", r.Type, r.Name)
	}
	require.ElementsMatch(t, eventStoreKubernetesTypes, kube)
}

// A users.xml change is an update of the Secret event-store-users alone. pulumi-kubernetes v4.35.0
// plans a change of a Secret's data as a replacement unless its provider makes Secrets mutable
// (provider/pkg/provider/diff.go), and a replacement under the Secret's fixed name deletes it
// first, under the running server, which mounts it as users.d. So the store's provider makes them
// mutable, and neither Secret asks for a replacement of its own; new passwords, which change
// users.xml and the reader's Secret, then leave the server's StatefulSet as it was, since the
// server reloads users.d with no restart, while the reader's pod template follows its Secret's
// resourceVersion.
func TestEventStoreUpdatesItsSecretsInPlace(t *testing.T) {
	t.Parallel()
	before := runDefaultEventStore(t)
	require.True(t, before.Named(t, kubernetesProviderType, "event-store-kubernetes").Inputs["enableSecretMutable"].BoolValue(),
		"the provider updates a Secret's data in place")
	for _, name := range []string{"event-store-users", "event-store-reader"} {
		secret := before.Named(t, kubeSecretType, name)
		require.False(t, secret.RPC.GetDeleteBeforeReplace(), "%s is never deleted before a replacement", name)
		require.Empty(t, secret.RPC.GetReplaceOnChanges(), "%s asks for no replacement of its own", name)
	}

	after := newMocks()
	computed := after.Computed
	after.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(args)
		if args.TypeToken == randomPasswordType {
			out["result"] = resource.NewProperty(args.Name + "-rotated")
		}
		return id, out
	}
	require.NoError(t, runEventStoreOn(after, "example-store", eventStoreArgs(), newRandomProvider))
	users := func(m *pulumitest.Mocks) string {
		data, _ := pulumitest.Plain(m.Named(t, kubeSecretType, "event-store-users").Inputs["stringData"])
		value, _ := pulumitest.Plain(data.ObjectValue()["users.xml"])
		return value.StringValue()
	}
	require.NotEqual(t, users(before), users(after), "new passwords change users.xml")
	require.Equal(t, normalizedProperty(before.Named(t, eventStoreStateful, "event-store").Inputs["spec"]),
		normalizedProperty(after.Named(t, eventStoreStateful, "event-store").Inputs["spec"]),
		"a users.xml change leaves the server's StatefulSet as it was")
}

// The passwords are random resources, so the store requires the consumer's random provider, and
// refuses before it registers anything when none is given.
func TestEventStoreRequiresTheRandomProviderBeforeRegistering(t *testing.T) {
	t.Parallel()
	m, err := runEventStoreNamed(t, "example-store", eventStoreArgs())
	require.ErrorContains(t, err, `envoy-infra:gcp:EventStore needs a "random" provider in its providers option`)
	require.Empty(t, m.Types())
}

// eventStoreRefusal is one invalid input: edit makes it of eventStoreArgs, and the resolver
// refuses it as a core.InputError naming input, its message holding each of err.
type eventStoreRefusal struct {
	name  string
	edit  func(*gcp.EventStoreArgs)
	input string
	err   []string
}

// The resolver refuses every invalid plain input, naming it, with no engine.
func TestEventStoreResolverRefusesInvalidInputs(t *testing.T) {
	t.Parallel()
	type A = gcp.EventStoreArgs
	str := pulumi.StringRef
	// slashedKey is a key no Secret may hold.
	const slashedKey = "nats" + "/" + "seed"
	rows := []eventStoreRefusal{
		{"no kubeconfig", func(a *A) { a.Kubeconfig = nil }, "kubeconfig", []string{"kubeconfig is required"}},
		{"no natsUrls", func(a *A) { a.NatsUrls = nil }, "natsUrls", []string{"natsUrls is required"}},

		{"an empty name", func(a *A) { a.Name = str("") }, "name", []string{`name ""`, "DNS-1035 label of at most 45 bytes"}},
		{"a 46-byte name", func(a *A) { a.Name = str(strings.Repeat("a", 46)) }, "name", []string{"at most 45 bytes"}},
		{"a name with an uppercase letter", func(a *A) { a.Name = str("Event-store") }, "name", []string{`name "Event-store"`}},
		{"a name starting with a digit", func(a *A) { a.Name = str("1store") }, "name", []string{`name "1store"`}},
		{"a name ending in a hyphen", func(a *A) { a.Name = str("store-") }, "name", []string{`name "store-"`}},

		{"no namespace", func(a *A) { a.Namespace = "" }, "namespace", []string{`namespace ""`}},
		{"a namespace with an underscore", func(a *A) { a.Namespace = "event_store" }, "namespace", []string{`namespace "event_store"`}},
		{"a 64-character namespace", func(a *A) { a.Namespace = strings.Repeat("a", 64) }, "namespace", []string{"DNS label"}},

		{"an image without a digest", func(a *A) { a.Image = "clickhouse/clickhouse-server:26.8" }, "image", []string{`image "clickhouse/clickhouse-server:26.8"`, "@sha256:"}},
		{"a reader image without a digest", func(a *A) { a.ReaderImage = "redpandadata/connect:4.123.0" }, "readerImage", []string{"@sha256:"}},

		{"diskSizeGb 9", func(a *A) { a.DiskSizeGb = pulumi.IntRef(9) }, "diskSizeGb", []string{"diskSizeGb 9 must be at least 10", "pd-balanced"}},
		{"diskSizeGb 0", func(a *A) { a.DiskSizeGb = pulumi.IntRef(0) }, "diskSizeGb", []string{"diskSizeGb 0 must be at least 10"}},
		{"a negative diskSizeGb", func(a *A) { a.DiskSizeGb = pulumi.IntRef(-1) }, "diskSizeGb", []string{"diskSizeGb -1"}},

		{"a storage class with an underscore", func(a *A) { a.StorageClassName = str("pd_ssd") }, "storageClassName", []string{`storageClassName "pd_ssd" must be a DNS subdomain`}},

		{"an empty cpu", func(a *A) { a.Cpu = str("") }, "cpu", []string{"cpu is empty"}},
		{"a cpu that is no quantity", func(a *A) { a.Cpu = str("two") }, "cpu", []string{`cpu "two" is not a Kubernetes quantity`}},
		{"a memory that is no quantity", func(a *A) { a.Memory = str("lots") }, "memory", []string{`memory "lots" is not a Kubernetes quantity`}},
		{"too little memory per CPU", func(a *A) { a.Cpu, a.Memory = str("8"), str("4Gi") }, "memory", []string{"between 1 and 6.5 GiB of memory per CPU", "the access-sync sidecar's 100m and 256Mi"}},

		{"no seed Secret", func(a *A) { a.NatsSeedSecretName = "" }, "natsSeedSecretName", []string{`natsSeedSecretName ""`, "a Secret in namespace event-store"}},
		{"a seed Secret with an uppercase letter", func(a *A) { a.NatsSeedSecretName = "Reader-Seed" }, "natsSeedSecretName", []string{`natsSeedSecretName "Reader-Seed"`}},
		{"no seed key", func(a *A) { a.NatsSeedSecretKey = "" }, "natsSeedSecretKey", []string{`natsSeedSecretKey ""`, "a Secret's key"}},
		{"a seed key with a slash", func(a *A) { a.NatsSeedSecretKey = slashedKey }, "natsSeedSecretKey", []string{`natsSeedSecretKey "nats/seed"`}},

		{"no client namespaces", func(a *A) { a.ClientNamespaces = nil }, "clientNamespaces", []string{"clientNamespaces needs at least one namespace"}},
		{"an empty client namespace list", func(a *A) { a.ClientNamespaces = []string{} }, "clientNamespaces", []string{"at least one namespace"}},
		{"a client namespace with an uppercase letter", func(a *A) { a.ClientNamespaces = []string{"Dispatch"} }, "clientNamespaces", []string{`clientNamespaces[0] "Dispatch" must be a DNS label`}},
		{"a repeated client namespace", func(a *A) { a.ClientNamespaces = []string{"dispatch", "dispatch"} }, "clientNamespaces", []string{`clientNamespaces[1] "dispatch" repeats clientNamespaces[0]`}},

		{"replicas 0", func(a *A) { a.Replicas = pulumi.IntRef(0) }, "replicas", []string{"replicas 0 must be 1, 2 or 3"}},
		{"replicas 4", func(a *A) { a.Replicas = pulumi.IntRef(4) }, "replicas", []string{"replicas 4 must be 1, 2 or 3"}},

		{"a backup with no schedule", func(a *A) { backupOf(a).Schedule = "" }, "backup.schedule", []string{`backup.schedule ""`, "five fields"}},
		{"a backup schedule of four fields", func(a *A) { backupOf(a).Schedule = "25 3 * *" }, "backup.schedule", []string{`backup.schedule "25 3 * *"`}},
		{"a backup schedule with two spaces", func(a *A) { backupOf(a).Schedule = "25  3 * * *" }, "backup.schedule", []string{"single spaces"}},
		{"a backup schedule naming a time zone", func(a *A) { backupOf(a).Schedule = "CRON_TZ=UTC 25 3 * * *" }, "backup.schedule", []string{`backup.schedule "CRON_TZ=UTC 25 3 * * *"`}},
		{"an unknown macro", func(a *A) { backupOf(a).Schedule = "@fortnightly" }, "backup.schedule", []string{`backup.schedule "@fortnightly"`}},
		{"keep 0", func(a *A) { backupOf(a).Keep = pulumi.IntRef(0) }, "backup.keep", []string{"backup.keep 0 must be between 1 and 1000"}},
		{"keep 1001", func(a *A) { backupOf(a).Keep = pulumi.IntRef(1001) }, "backup.keep", []string{"backup.keep 1001"}},
		{"a bucket and a location", func(a *A) { backupOf(a).Bucket = str("example-backups") }, "backup.location", []string{"give one of them"}},
		{"neither a bucket nor a location", func(a *A) { backupOf(a).Location = nil }, "backup.bucket", []string{"backup needs backup.bucket"}},
		{"a bucket with an uppercase letter", func(a *A) { backupOf(a).Location, backupOf(a).Bucket = nil, str("Example-Backups") }, "backup.bucket", []string{`backup.bucket "Example-Backups"`}},
		{"a bucket of two characters", func(a *A) { backupOf(a).Location, backupOf(a).Bucket = nil, str("ab") }, "backup.bucket", []string{`backup.bucket "ab"`}},
		{"a location with a space", func(a *A) { backupOf(a).Location = str("us central1") }, "backup.location", []string{`backup.location "us central1"`}},
		{"a prefix without its slash", func(a *A) { backupOf(a).Prefix = str("events") }, "backup.prefix", []string{`backup.prefix "events"`}},
		{"a prefix starting with a slash", func(a *A) { backupOf(a).Prefix = str("/events/") }, "backup.prefix", []string{`backup.prefix "/events/"`}},
		{"a prefix of dots", func(a *A) { backupOf(a).Prefix = str("../") }, "backup.prefix", []string{`backup.prefix "../"`}},
		{"a prefix with a quote", func(a *A) { backupOf(a).Prefix = str("ev'ents/") }, "backup.prefix", []string{"backup.prefix"}},
		{"an account id of five characters", func(a *A) { backupOf(a).AccountId = str("store") }, "backup.accountId", []string{`backup.accountId "store"`}},
		{"a name too long for the account id", func(a *A) { a.Name = str(strings.Repeat("a", 24)); backupOf(a) }, "backup.accountId", []string{`id "` + strings.Repeat("a", 24) + `-backup"`, "set backup.accountId"}},
	}
	t.Logf("%d input(s) tried", len(rows))
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			args := eventStoreArgs()
			row.edit(args)
			err := gcp.ResolveEventStore(args)
			requireInputError(t, err, row.input)
			for _, want := range row.err {
				require.ErrorContains(t, err, want)
			}
			require.NotContains(t, err.Error(), kubeconfig)
		})
	}
	require.NoError(t, gcp.ResolveEventStore(eventStoreArgs()))
	// The remedies the refusals give resolve.
	for name, edit := range map[string]func(*A){
		"replicas 2":                     func(a *A) { a.Replicas = pulumi.IntRef(2) },
		"replicas 3":                     func(a *A) { a.Replicas = pulumi.IntRef(3) },
		"a macro":                        func(a *A) { backupOf(a).Schedule = "@daily" },
		"a bucket alone":                 func(a *A) { backupOf(a).Location, backupOf(a).Bucket = nil, str("example-backups") },
		"a long name with an account id": func(a *A) { a.Name = str(strings.Repeat("a", 24)); backupOf(a).AccountId = str("store-backup") },
		"a prefix of two segments":       func(a *A) { backupOf(a).Prefix = str("stores/events/") },
	} {
		args := eventStoreArgs()
		edit(args)
		require.NoError(t, gcp.ResolveEventStore(args), name)
	}
}

// The constructor refuses an invalid input naming the component, before it registers anything.
func TestEventStoreRefusesAnInvalidInputBeforeRegistering(t *testing.T) {
	t.Parallel()
	args := eventStoreArgs()
	args.DiskSizeGb = pulumi.IntRef(5)
	m, err := runEventStore(t, args)
	require.ErrorContains(t, err, "envoy-infra:gcp:EventStore example-store: diskSizeGb 5 must be at least 10")
	require.Equal(t, []string{randomProviderType}, m.Types(), "nothing registered but the program's own provider")
}

// NewEventStore quotes the name in every refusal and registers the component under it, so a seed
// there is refused first, before anything registers.
func TestEventStoreRefusesASeedInTheComponentName(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	args := eventStoreArgs()
	args.Namespace = "Invalid"
	m, err := runEventStoreNamed(t, "store-"+strings.ToLower(seed), args, newRandomProvider)
	require.ErrorContains(t, err, "envoy-infra:gcp:EventStore: the component's name holds an nkey seed (not echoed)")
	require.NotContains(t, err.Error(), "Invalid")
	require.NotContains(t, strings.ToUpper(err.Error()), seed)
	require.Equal(t, []string{randomProviderType}, m.Types(), "nothing registered but the program's own provider")
}

// eventStoreSeedRows are a seed in each plain string input: path names the input in the
// refusal's message, and the refusal's input is the input itself, a list by its own name.
func eventStoreSeedRows() []struct {
	path string
	edit func(*gcp.EventStoreArgs, string)
} {
	type A = gcp.EventStoreArgs
	return []struct {
		path string
		edit func(*gcp.EventStoreArgs, string)
	}{
		{"namespace", func(a *A, s string) { a.Namespace = s }},
		{"name", func(a *A, s string) { a.Name = &s }},
		{"image", func(a *A, s string) { a.Image = "example.invalid/" + s + "@sha256:" + strings.Repeat("0", 64) }},
		{"readerImage", func(a *A, s string) { a.ReaderImage = s }},
		{"storageClassName", func(a *A, s string) { a.StorageClassName = &s }},
		{"cpu", func(a *A, s string) { a.Cpu = &s }},
		{"memory", func(a *A, s string) { a.Memory = &s }},
		{"natsSeedSecretName", func(a *A, s string) { a.NatsSeedSecretName = strings.ToLower(s) }},
		{"natsSeedSecretKey", func(a *A, s string) { a.NatsSeedSecretKey = s }},
		{"clientNamespaces[1]", func(a *A, s string) { a.ClientNamespaces = []string{"dispatch", strings.ToLower(s)} }},
		{"backup.schedule", func(a *A, s string) { backupOf(a).Schedule = s }},
		{"backup.bucket", func(a *A, s string) { backupOf(a).Location, backupOf(a).Bucket = nil, &s }},
		{"backup.location", func(a *A, s string) { backupOf(a).Location = &s }},
		{"backup.prefix", func(a *A, s string) { backupOf(a).Prefix = &s }},
		{"backup.accountId", func(a *A, s string) { backupOf(a).AccountId = &s }},
	}
}

// backupOf is a's backup, made with a schedule and a location first if a has none.
func backupOf(a *gcp.EventStoreArgs) *gcp.EventStoreBackupArgs {
	if a.Backup == nil {
		a.Backup = &gcp.EventStoreBackupArgs{Schedule: "25 3 * * *", Location: pulumi.StringRef("us-central1")}
	}
	return a.Backup
}

// A seed in any plain string input is refused naming the input by its path, never its value,
// before any other refusal of that input could quote it.
func TestEventStoreRefusesASeedInAnyPlainInput(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range eventStoreSeedRows() {
		t.Run(row.path, func(t *testing.T) {
			args := eventStoreArgs()
			row.edit(args, seed)
			err := gcp.ResolveEventStore(args)
			require.EqualError(t, err, row.path+" holds an nkey seed (not echoed)")
			input, _, _ := strings.Cut(row.path, "[")
			requireInputError(t, err, input)
		})
	}
}

// Every string input has a seed row, or is an Input checked once it resolves, so a new input
// cannot go unchecked; an object input's fields each by their path.
func TestEventStoreHasASeedRowForEveryStringInput(t *testing.T) {
	t.Parallel()
	var want []string
	var fields func(typ reflect.Type, prefix string)
	fields = func(typ reflect.Type, prefix string) {
		for i := range typ.NumField() {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("pulumi"), ",")
			switch {
			case f.Type == reflect.TypeFor[*int]():
			case f.Type.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.Struct:
				fields(f.Type.Elem(), prefix+name+".")
			default:
				want = append(want, prefix+name)
			}
		}
	}
	fields(reflect.TypeFor[gcp.EventStoreArgs](), "")
	got := slices.Clone(eventStoreResolvedSeedInputs)
	for _, row := range eventStoreSeedRows() {
		input, _, _ := strings.Cut(row.path, "[")
		got = append(got, input)
	}
	slices.Sort(want)
	slices.Sort(got)
	require.Equal(t, want, got)
}

// natsUrls may come from another resource, so it is checked once it resolves: a URL the reader
// cannot take fails the update naming the component and natsUrls, never quoting the URL, and no
// reader is registered with it.
func TestEventStoreRefusesAnInvalidNatsUrlOnceItResolves(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct {
		name string
		urls []string
		want string
	}{
		{"none", []string{}, "natsUrls needs at least one URL"},
		{"a comma", []string{"nats://a:4222,nats://b:4222"}, "natsUrls[0] contains a comma"},
		{"a seed", []string{eventStoreServerURL, "nats://" + seed + "@a:4222"}, "natsUrls[1] holds an nkey seed (not echoed)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := eventStoreArgs()
			args.NatsUrls = pulumi.ToStringArray(row.urls)
			m, err := runEventStore(t, args)
			require.ErrorContains(t, err, "envoy-infra:gcp:EventStore example-store: "+row.want)
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			require.Empty(t, registrationsOf(m, deploymentType), "no reader is registered")
		})
	}
}

// eventStoreConstructInputs are eventStoreArgs' plain fields, as a consumer sends them.
func eventStoreConstructInputs() map[string]property.Value {
	return map[string]property.Value{
		"namespace":          property.New("event-store"),
		"image":              property.New(eventStoreImage),
		"readerImage":        property.New(eventStoreReaderImg),
		"natsSeedSecretName": property.New("event-store-reader-seed"),
		"natsSeedSecretKey":  property.New("seed"),
		"clientNamespaces":   stringArray("dispatch"),
	}
}

func constructEventStore(t *testing.T, inputs map[string]property.Value, dryRun bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	m := newMocks()
	resp, err := pulumitest.Construct(t, m, eventStoreType, "example-store", inputs, dryRun,
		map[tokens.Package]p.ProviderReference{"random": dispatchConstructRandom})
	return m, resp, err
}

// requireEventStoreOutputs requires Construct's state to hold the store's plain outputs, known,
// and its passwords as secrets.
func requireEventStoreOutputs(t *testing.T, resp p.ConstructResponse) {
	t.Helper()
	for key, value := range map[string]string{
		"namespace":          "event-store",
		"httpUrl":            "http://event-store.event-store.svc.cluster.local:8123",
		"nativeAddress":      "event-store.event-store.svc.cluster.local:9000",
		"schemaUser":         "legion_schema",
		"readerUser":         "legion_read",
		"dispatchReaderUser": "legion_dispatch",
	} {
		got, ok := resp.State.GetOk(key)
		require.True(t, ok, "the store's state holds %s", key)
		require.False(t, got.IsComputed(), "%s is known: it comes from plain inputs alone", key)
		require.False(t, got.Secret(), "%s is no secret", key)
		require.Equal(t, value, got.AsString(), key)
	}
	for _, key := range []string{"schemaPassword", "readerPassword", "dispatchReaderPassword"} {
		got, ok := resp.State.GetOk(key)
		require.True(t, ok, "the store's state holds %s", key)
		require.True(t, got.Secret(), "%s is a secret", key)
	}
}

// The plugin's Construct copies a consumer's inputs into EventStoreArgs. kubeconfig and natsUrls
// are the inputs a consumer takes from its own resources (the cluster's kubeconfig, the hub's
// serviceUrl), so they arrive as another resource's outputs, and reach the provider and the
// reader.
func TestConstructTakesTheEventStoreKubeconfigAndNatsUrlsFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := eventStoreConstructInputs()
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true).WithDependencies([]resource.URN{upstream})
	inputs["natsUrls"] = stringArray(eventStoreServerURL).WithDependencies([]resource.URN{upstream})
	m, resp, err := constructEventStore(t, inputs, false)
	require.NoError(t, err)
	requireEventStoreOutputs(t, resp)
	value, secret := pulumitest.Plain(m.Named(t, kubernetesProviderType, "event-store-kubernetes").Inputs["kubeconfig"])
	require.True(t, secret)
	require.Equal(t, kubeconfig, value.StringValue())
	env := podContainer(t, podTemplateOf(t, m, deploymentType, "event-store-reader"), "reader")["env"].([]any)
	require.Contains(t, env, map[string]any{"name": "LEGION_READER_NATS_URLS", "value": eventStoreServerURL})
	for _, password := range []string{"schemaPassword", "readerPassword", "dispatchReaderPassword"} {
		got, _ := resp.State.GetOk(password)
		require.NotEmpty(t, got.AsString(), password)
	}
}

// At preview kubeconfig and natsUrls may be unknown (the cluster and the hub are created in the
// same update): the resolver judges them by being set, and the plain outputs stay known.
func TestConstructTakesAnUnknownEventStoreKubeconfigAndNatsUrlsUnderPreview(t *testing.T) {
	t.Parallel()
	inputs := eventStoreConstructInputs()
	inputs["kubeconfig"] = property.New(property.Computed).WithSecret(true).WithDependencies([]resource.URN{upstream})
	inputs["natsUrls"] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
	_, resp, err := constructEventStore(t, inputs, true)
	require.NoError(t, err)
	requireEventStoreOutputs(t, resp)
}

// A plain field is for a literal: Construct refuses one whose input carries a dependency, before
// the store registers anything, the integer one too.
func TestConstructRefusesAnEventStorePlainFieldFromAnotherResource(t *testing.T) {
	t.Parallel()
	for input, value := range map[string]property.Value{
		"namespace":  property.New("event-store"),
		"diskSizeGb": property.New(100.0),
		"memory":     property.New("8Gi"),
	} {
		t.Run(input, func(t *testing.T) {
			inputs := eventStoreConstructInputs()
			inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
			inputs["natsUrls"] = stringArray(eventStoreServerURL)
			inputs[input] = value.WithDependencies([]resource.URN{upstream})
			m, _, err := constructEventStore(t, inputs, false)
			require.ErrorContains(t, err, input)
			require.Empty(t, m.Types())
		})
	}
}

// kubeconfig is read only once it resolves, through the rule gcp:Dispatch's credentials run: a
// blank kubeconfig and one holding an nkey seed fail the update naming kubeconfig and never the
// value, and no provider is built from it.
func TestConstructRefusesABlankOrSeededEventStoreKubeconfig(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct{ name, value, want string }{
		{"blank", " \n\t", "kubeconfig is blank, which no credential is"},
		{"a seed inside it", kubeconfig + "# " + strings.ToLower(seed) + "\n", "kubeconfig holds an nkey seed (not echoed)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := eventStoreConstructInputs()
			inputs["kubeconfig"] = property.New(row.value).WithSecret(true).WithDependencies([]resource.URN{upstream})
			inputs["natsUrls"] = stringArray(eventStoreServerURL)
			m, _, err := constructEventStore(t, inputs, false)
			require.ErrorContains(t, err, eventStoreType+" example-store: "+row.want)
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			require.NotContains(t, m.Types(), kubernetesProviderType, "no provider is built from it")
		})
	}
}
