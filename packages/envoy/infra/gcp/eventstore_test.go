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
	eventStoreServerURL  = "nats://example-nats.envoy.svc.cluster.local:4222"
	eventStoreImage      = "example.invalid/clickhouse-server@sha256:3333333333333333333333333333333333333333333333333333333333333333"
	eventStoreReaderImg  = "example.invalid/connect@sha256:4444444444444444444444444444444444444444444444444444444444444444"
	eventStoreEnvoyImg   = "example.invalid/envoy@sha256:5555555555555555555555555555555555555555555555555555555555555555"
	eventStoreURN        = "urn:pulumi:s::p::" + eventStoreType + "::example-store"
	eventStoreProviderOf = "urn:pulumi:s::p::" + eventStoreType + "$" + kubernetesProviderType + "::event-store-kubernetes::"
)

var eventStoreResolvedSeedInputs = []string{"kubeconfig", "natsUrls", "backup.bucket"}

var eventStoreKubernetesTypes = []string{
	eventStoreClassType, configMapType, configMapType, kubeSecretType, serviceType, networkPolicyType, eventStoreStateful,
	serviceAccountType, configMapType, kubeSecretType, deploymentType, networkPolicyType,
}

const eventStoreNatsAudience = "example-nats-audience"

func eventStoreArgs() *gcp.EventStoreArgs {
	return &gcp.EventStoreArgs{
		Kubeconfig:       pulumi.String(kubeconfig),
		Namespace:        "event-store",
		Image:            eventStoreImage,
		ReaderImage:      eventStoreReaderImg,
		EnvoyImage:       eventStoreEnvoyImg,
		NatsUrls:         pulumi.ToStringArray([]string{eventStoreServerURL}),
		NatsAudience:     eventStoreNatsAudience,
		ClientNamespaces: []string{"dispatch"},
	}
}

func runEventStore(t *testing.T, args *gcp.EventStoreArgs) (*pulumitest.Mocks, error) {
	t.Helper()
	return runEventStoreNamed(t, "example-store", args, newRandomProvider)
}

func runEventStoreNamed(t *testing.T, name string, args *gcp.EventStoreArgs, providers ...func(*pulumi.Context) (pulumi.ProviderResource, error)) (*pulumitest.Mocks, error) {
	t.Helper()
	m := newMocks()
	return m, runEventStoreOn(m, name, args, providers...)
}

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

func podTemplateOf(t *testing.T, m *pulumitest.Mocks, typ, name string) map[string]any {
	t.Helper()
	return normalizedProperty(m.Named(t, typ, name).Inputs["spec"].ObjectValue()["template"]).(map[string]any)
}

func requireTemplateGolden(t *testing.T, template map[string]any, golden string, files ...templateFile) {
	t.Helper()
	annotations := template["metadata"].(map[string]any)["annotations"].(map[string]any)
	digests := map[string]struct{ name, text string }{
		"envoy-infra.sjawhar.dev/config":        {"eventstore.ConfigXML()", eventstore.ConfigXML()},
		"envoy-infra.sjawhar.dev/scripts":       {"eventstore.AccessSync()", eventstore.AccessSync()},
		"envoy-infra.sjawhar.dev/reader-config": {"eventstore.ReaderTokenConfig()", eventstore.ReaderTokenConfig()},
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

type templateFile struct{ annotation, name, text string }

func TestEventStoreRegistrationsMatchTheGolden(t *testing.T) {
	t.Parallel()
	require.Equal(t, readGolden(t, "event-store-registrations.golden"), dispatchRegistrations(runDefaultEventStore(t)))
}

func TestEventStoreServerPodMatchesGolden(t *testing.T) {
	t.Parallel()
	requireTemplateGolden(t, podTemplateOf(t, runDefaultEventStore(t), eventStoreStateful, "event-store"), "event-store-server-pod.golden")
}

func TestEventStoreReaderPodMatchesGolden(t *testing.T) {
	t.Parallel()
	requireTemplateGolden(t, podTemplateOf(t, runDefaultEventStore(t), deploymentType, "event-store-reader"), "event-store-reader-pod.golden")
}

func TestEventStoreReaderSignsInWithItsServiceAccountToken(t *testing.T) {
	t.Parallel()
	m := runDefaultEventStore(t)
	template := podTemplateOf(t, m, deploymentType, "event-store-reader")
	spec := template["spec"].(map[string]any)
	require.Equal(t, "event-store-reader", spec["serviceAccountName"])
	require.Equal(t, false, spec["automountServiceAccountToken"])
	require.NotContains(t, spec["securityContext"], "fsGroup")
	var tokens []any
	for _, item := range spec["volumes"].([]any) {
		volume := item.(map[string]any)
		require.NotContains(t, volume, "secret", "volume %s mounts a Secret, and the reader mounts no seed", volume["name"])
		require.NotContains(t, volume, "csi", "volume %s mounts a CSI Secret, and the reader mounts no seed", volume["name"])
		if projected, ok := volume["projected"]; ok {
			tokens = append(tokens, projected)
		}
	}
	require.Equal(t, []any{map[string]any{"sources": []any{map[string]any{"serviceAccountToken": map[string]any{
		"audience": eventStoreNatsAudience, "expirationSeconds": 3600.0, "path": "nats-token",
	}}}}}, tokens)
	reader := podContainer(t, template, "reader")
	env := containerEnv(t, reader)
	require.Equal(t, "clickhouse", env[eventstore.ReaderNATSUserEnv])
	for name := range env {
		require.NotContains(t, name, "NKEY", "the reader's environment names no seed")
		require.NotContains(t, name, "SEED", "the reader's environment names no seed")
	}
	require.NotContains(t, env, eventstore.ReaderNATSPasswordEnv, "the start script reads the token into the password, so no object holds it")
	require.Contains(t, reader["volumeMounts"], map[string]any{"name": "nats-token", "mountPath": "/var/run/secrets/envoy", "readOnly": true})
	command := reader["command"].([]any)
	require.Equal(t, []any{"/bin/sh", "-c"}, command[:2])
	require.Contains(t, command[2], `stat -L -c %Y "$token" >"$started"`)
	require.Contains(t, command[2], `exec /redpanda-connect "$@"`)
	require.Equal(t, []any{"run", eventstore.ReaderConfigDir + "/" + eventstore.ReaderConfigFile}, reader["args"])
	live := reader["livenessProbe"].(map[string]any)
	require.NotContains(t, live, "httpGet", "the liveness probe also restarts the reader once its token is renewed")
	probe := live["exec"].(map[string]any)["command"].([]any)
	require.Equal(t, []any{"/bin/sh", "-c"}, probe[:2])
	require.Contains(t, probe[2], "token=/var/run/secrets/envoy/nats-token started=/var/run/legion-reader/token-mtime\n")
	require.Contains(t, probe[2], "http://127.0.0.1:4195/ping")

	account := m.Named(t, serviceAccountType, "event-store-reader")
	require.Equal(t, eventStoreURN, account.RPC.GetParent())
	require.Equal(t, map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "automountServiceAccountToken": false,
		"metadata": map[string]any{"name": "event-store-reader", "namespace": "event-store"}}, inputsOf(account))
	require.Contains(t, m.Named(t, deploymentType, "event-store-reader").RPC.GetDependencies(),
		"urn:pulumi:s::p::"+eventStoreType+"$"+serviceAccountType+"::event-store-reader", "the Deployment waits for its ServiceAccount")
}

func TestConstructRefusesTheRemovedEventStoreSeedInputs(t *testing.T) {
	t.Parallel()
	for input, value := range map[string]string{"natsSeedSecretName": "event-store-reader-seed", "natsSeedSecretKey": "seed"} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			inputs := eventStoreConstructInputs()
			inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
			inputs["natsUrls"] = stringArray(eventStoreServerURL)
			inputs[input] = property.New(value)
			m, _, err := constructEventStore(t, inputs, false)
			require.ErrorContains(t, err, eventStoreType+" example-store: "+input+" was removed")
			require.Empty(t, m.Types(), "nothing is registered")
		})
	}
}

func TestEventStoreObjectsHoldWhatEventstoreRenders(t *testing.T) {
	t.Parallel()
	m := runDefaultEventStore(t)
	data := func(typ, name, key string) map[string]any {
		return normalizedProperty(m.Named(t, typ, name).Inputs[resource.PropertyKey(key)]).(map[string]any)
	}
	require.Equal(t, map[string]any{"legion.xml": eventstore.ConfigXML()}, data(configMapType, "event-store-config", "data"))
	require.Equal(t, map[string]any{"access-sync.sh": eventstore.AccessSync()}, data(configMapType, "event-store-scripts", "data"))
	require.Equal(t, map[string]any{"redpanda-connect.yaml": eventstore.ReaderTokenConfig()}, data(configMapType, "event-store-reader-token", "data"))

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

// The reader's configuration for a sign-in by token stands in a ConfigMap of its own, under a Pulumi name and an
// object name that the seed-form configuration never had. Pulumi writes a ConfigMap before the Deployment that
// mounts it, so an update that rewrote the seed-form ConfigMap and stopped there would leave the running reader, still
// on its seed environment, to restart into a configuration that asks for a token it lacks. With its own name, the
// old reader restarts on its old ConfigMap until the Deployment moves, and Pulumi deletes that one after the update.
func TestEventStoreReaderTokenConfigHasAConfigMapOfItsOwn(t *testing.T) {
	t.Parallel()
	m := runDefaultEventStore(t)
	const seedForm = "event-store-reader"
	var names []string
	for _, r := range registrationsOf(m, configMapType) {
		names = append(names, r.Name)
		require.NotEqual(t, seedForm, r.Name, "a ConfigMap keeps the Pulumi name of the seed-form configuration")
		require.NotEqual(t, seedForm, inputsOf(r)["metadata"].(map[string]any)["name"], "a ConfigMap keeps the object name of the seed-form configuration")
	}
	require.Contains(t, names, "event-store-reader-token")
	config := m.Named(t, configMapType, "event-store-reader-token")
	require.Equal(t, map[string]any{"name": "event-store-reader-token", "namespace": "event-store"}, inputsOf(config)["metadata"])
	require.Equal(t, map[string]any{"redpanda-connect.yaml": eventstore.ReaderTokenConfig()}, inputsOf(config)["data"])
	var mounted []any
	for _, volume := range podTemplateOf(t, m, deploymentType, "event-store-reader")["spec"].(map[string]any)["volumes"].([]any) {
		if c, ok := volume.(map[string]any)["configMap"]; ok {
			mounted = append(mounted, c)
		}
	}
	require.Equal(t, []any{map[string]any{"name": "event-store-reader-token"}}, mounted, "the Deployment mounts the token-form ConfigMap alone")
	require.Contains(t, m.Named(t, deploymentType, "event-store-reader").RPC.GetDependencies(),
		"urn:pulumi:s::p::"+eventStoreType+"$"+configMapType+"::event-store-reader-token", "the Deployment waits for that ConfigMap")
}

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

func TestEventStoreRequiresTheRandomProviderBeforeRegistering(t *testing.T) {
	t.Parallel()
	m, err := runEventStoreNamed(t, "example-store", eventStoreArgs())
	require.ErrorContains(t, err, `envoy-infra:gcp:EventStore needs a "random" provider in its providers option`)
	require.Empty(t, m.Types())
}

type eventStoreRefusal struct {
	name  string
	edit  func(*gcp.EventStoreArgs)
	input string
	err   []string
}

func TestEventStoreResolverRefusesInvalidInputs(t *testing.T) {
	t.Parallel()
	type A = gcp.EventStoreArgs
	str := pulumi.StringRef
	const removed = "was removed: the reader signs in to NATS through the auth service with its ServiceAccount's projected token"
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
		{"no Envoy image", func(a *A) { a.EnvoyImage = "" }, "envoyImage", []string{"envoyImage is required", "envoy-infra nats-sign-in", "NATS refuses fails"}},
		{"an Envoy image without a digest", func(a *A) { a.EnvoyImage = "example.invalid/envoy:latest" }, "envoyImage", []string{`envoyImage "example.invalid/envoy:latest"`, "@sha256:"}},

		{"diskSizeGb 9", func(a *A) { a.DiskSizeGb = pulumi.IntRef(9) }, "diskSizeGb", []string{"diskSizeGb 9 must be at least 10", "pd-balanced"}},
		{"diskSizeGb 0", func(a *A) { a.DiskSizeGb = pulumi.IntRef(0) }, "diskSizeGb", []string{"diskSizeGb 0 must be at least 10"}},
		{"a negative diskSizeGb", func(a *A) { a.DiskSizeGb = pulumi.IntRef(-1) }, "diskSizeGb", []string{"diskSizeGb -1"}},

		{"a storage class with an underscore", func(a *A) { a.StorageClassName = str("pd_ssd") }, "storageClassName", []string{`storageClassName "pd_ssd" must be a DNS subdomain`}},

		{"an empty cpu", func(a *A) { a.Cpu = str("") }, "cpu", []string{"cpu is empty"}},
		{"a cpu that is no quantity", func(a *A) { a.Cpu = str("two") }, "cpu", []string{`cpu "two" is not a Kubernetes quantity`}},
		{"a memory that is no quantity", func(a *A) { a.Memory = str("lots") }, "memory", []string{`memory "lots" is not a Kubernetes quantity`}},
		{"too little memory per CPU", func(a *A) { a.Cpu, a.Memory = str("8"), str("4Gi") }, "memory", []string{"between 1 and 6.5 GiB of memory per CPU", "the access-sync sidecar's 100m and 256Mi"}},

		{"no natsAudience", func(a *A) { a.NatsAudience = "" }, "natsAudience", []string{"natsAudience is required", "BROKER_NATS_K8S_AUDIENCE"}},
		{"a natsAudience with a trailing space", func(a *A) { a.NatsAudience = eventStoreNatsAudience + " " }, "natsAudience", []string{`natsAudience "example-nats-audience "`, "whitespace or a control character"}},
		{"a natsAudience with a control character", func(a *A) { a.NatsAudience = "example\tnats" }, "natsAudience", []string{"whitespace or a control character"}},
		{"a seed Secret name", func(a *A) { a.NatsSeedSecretName = "event-store-reader-seed" }, "natsSeedSecretName", []string{"natsSeedSecretName " + removed, "unset natsSeedSecretName"}},
		{"a seed key", func(a *A) { a.NatsSeedSecretKey = "seed" }, "natsSeedSecretKey", []string{"natsSeedSecretKey " + removed, "unset natsSeedSecretKey"}},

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
		{"a bucket and a location", func(a *A) { backupOf(a).Bucket = pulumi.String("example-backups") }, "backup.location", []string{"give one of them"}},
		{"neither a bucket nor a location", func(a *A) { backupOf(a).Location = nil }, "backup.bucket", []string{"backup needs backup.bucket"}},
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
	for name, edit := range map[string]func(*A){
		"replicas 2":                     func(a *A) { a.Replicas = pulumi.IntRef(2) },
		"replicas 3":                     func(a *A) { a.Replicas = pulumi.IntRef(3) },
		"a macro":                        func(a *A) { backupOf(a).Schedule = "@daily" },
		"a bucket alone":                 func(a *A) { backupOf(a).Location, backupOf(a).Bucket = nil, pulumi.String("example-backups") },
		"a long name with an account id": func(a *A) { a.Name = str(strings.Repeat("a", 24)); backupOf(a).AccountId = str("store-backup") },
		"a prefix of two segments":       func(a *A) { backupOf(a).Prefix = str("stores/events/") },
	} {
		args := eventStoreArgs()
		edit(args)
		require.NoError(t, gcp.ResolveEventStore(args), name)
	}
}

func TestEventStoreRefusesAnInvalidInputBeforeRegistering(t *testing.T) {
	t.Parallel()
	args := eventStoreArgs()
	args.DiskSizeGb = pulumi.IntRef(5)
	m, err := runEventStore(t, args)
	require.ErrorContains(t, err, "envoy-infra:gcp:EventStore example-store: diskSizeGb 5 must be at least 10")
	require.Equal(t, []string{randomProviderType}, m.Types(), "nothing registered but the program's own provider")
}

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
		{"envoyImage", func(a *A, s string) { a.EnvoyImage = s }},
		{"storageClassName", func(a *A, s string) { a.StorageClassName = &s }},
		{"cpu", func(a *A, s string) { a.Cpu = &s }},
		{"memory", func(a *A, s string) { a.Memory = &s }},
		{"natsAudience", func(a *A, s string) { a.NatsAudience = s }},
		{"natsSeedSecretName", func(a *A, s string) { a.NatsSeedSecretName = strings.ToLower(s) }},
		{"natsSeedSecretKey", func(a *A, s string) { a.NatsSeedSecretKey = s }},
		{"clientNamespaces[1]", func(a *A, s string) { a.ClientNamespaces = []string{"dispatch", strings.ToLower(s)} }},
		{"backup.schedule", func(a *A, s string) { backupOf(a).Schedule = s }},
		{"backup.location", func(a *A, s string) { backupOf(a).Location = &s }},
		{"backup.prefix", func(a *A, s string) { backupOf(a).Prefix = &s }},
		{"backup.accountId", func(a *A, s string) { backupOf(a).AccountId = &s }},
	}
}

func backupOf(a *gcp.EventStoreArgs) *gcp.EventStoreBackupArgs {
	if a.Backup == nil {
		a.Backup = &gcp.EventStoreBackupArgs{Schedule: "25 3 * * *", Location: pulumi.StringRef("us-central1")}
	}
	return a.Backup
}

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

func eventStoreConstructInputs() map[string]property.Value {
	return map[string]property.Value{
		"namespace":        property.New("event-store"),
		"image":            property.New(eventStoreImage),
		"readerImage":      property.New(eventStoreReaderImg),
		"envoyImage":       property.New(eventStoreEnvoyImg),
		"natsAudience":     property.New(eventStoreNatsAudience),
		"clientNamespaces": stringArray("dispatch"),
	}
}

func constructEventStore(t *testing.T, inputs map[string]property.Value, dryRun bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	m := newMocks()
	resp, err := pulumitest.Construct(t, m, eventStoreType, "example-store", inputs, dryRun,
		map[tokens.Package]p.ProviderReference{"random": dispatchConstructRandom})
	return m, resp, err
}

func requireEventStoreOutputs(t *testing.T, resp p.ConstructResponse) {
	t.Helper()
	for key, value := range map[string]string{
		"namespace":            "event-store",
		"httpUrl":              "http://event-store.event-store.svc.cluster.local:8123",
		"nativeAddress":        "event-store.event-store.svc.cluster.local:9000",
		"schemaUser":           "legion_schema",
		"readerUser":           "legion_read",
		"dispatchReaderUser":   "legion_dispatch",
		"readerServiceAccount": "system:serviceaccount:event-store:event-store-reader",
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

func TestConstructTakesAnUnknownEventStoreKubeconfigAndNatsUrlsUnderPreview(t *testing.T) {
	t.Parallel()
	inputs := eventStoreConstructInputs()
	inputs["kubeconfig"] = property.New(property.Computed).WithSecret(true).WithDependencies([]resource.URN{upstream})
	inputs["natsUrls"] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
	_, resp, err := constructEventStore(t, inputs, true)
	require.NoError(t, err)
	requireEventStoreOutputs(t, resp)
}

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
