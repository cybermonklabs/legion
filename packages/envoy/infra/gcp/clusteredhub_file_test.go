package gcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

const (
	hubFileProvider = "envoy-nats-file-kubernetes"
	hubFileResource = "envoy-nats-file"
	configMapLimit  = 1048576
)

func hubWithAccounts() *gcp.ClusteredNatsHubArgs {
	args := accountLayoutArgs()
	args.AccountLayout = string(natslayout.StepFirstHold)
	return args
}

func onGkeCluster(args *gcp.ClusteredNatsHubArgs, endpoint, ca string) *gcp.ClusteredNatsHubArgs {
	args.Kubeconfig = nil
	args.GkeCluster = &gcp.ClusteredHubGkeClusterArgs{
		Endpoint: pulumi.String(endpoint), ClusterCaCertificate: pulumi.ToSecret(pulumi.String(ca)).(pulumi.StringOutput), Name: pulumi.String(exampleGkeName),
	}
	return args
}

func resolvedAuthConf(t *testing.T, args *gcp.ClusteredNatsHubArgs) string {
	t.Helper()
	settings, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	return settings.AuthConf
}

// The auth.conf of a hub with accounts stands alone in a ConfigMap that nobody can change and whose name
// holds the hash of the text. An earlier text's object exists already when its deploy comes back, so a
// provider of its own takes that object over. No other object of the hub is taken over. Pulumi keeps the
// object of the text before, because a server can still start with it. The chart waits for the object.
func TestHubFileWithAccountsStandsInAConfigMapOfItsOwn(t *testing.T) {
	t.Parallel()
	args := hubWithAccounts()
	text := resolvedAuthConf(t, args)
	name, err := hubfile.ConfigMapName("envoy-nats", []byte(text))
	require.NoError(t, err)
	require.Contains(t, text, name, "the file names the ConfigMap that holds it")

	m, err := runClustered(t, "envoy-nats", args, nil)
	require.NoError(t, err)
	file := m.One(t, configMapType)
	require.Equal(t, hubFileResource, file.Name)
	require.Equal(t, map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap", "immutable": true,
		"metadata": map[string]any{"name": name, "namespace": "envoy"},
		"data":     map[string]any{"auth.conf": text},
	}, inputsOf(file))
	require.True(t, file.RPC.GetRetainOnDelete())
	require.Contains(t, file.RPC.GetProvider(), "::"+hubFileProvider+"::")
	require.Equal(t, true, m.Named(t, kubernetesProviderType, hubFileProvider).Inputs.Mappable()["upsertExistingObjects"])
	require.NotContains(t, m.Named(t, kubernetesProviderType, "envoy-nats-kubernetes").Inputs.Mappable(), "upsertExistingObjects")

	chart := m.One(t, chartType)
	require.True(t, strings.Contains(strings.Join(chart.RPC.GetDependencies(), "\n"), "::"+hubFileResource),
		"the chart is applied after the file: %q", chart.RPC.GetDependencies())
	values := chartValues(t, m)
	encoded, err := json.Marshal(values)
	require.NoError(t, err)
	require.Empty(t, values["configMap"], "the chart's own ConfigMap gets no auth.conf")
	require.Equal(t, 1, strings.Count(string(encoded), name), "the pod template names the ConfigMap once")
}

// The provider of the file reaches the cluster of the hub's other objects, so both take one kubeconfig: a
// caller's as a secret, and the one that the hub renders from gkeCluster plain, so that a preview can use it.
func TestHubFileIsAppliedWithTheKubeconfigOfTheHub(t *testing.T) {
	t.Parallel()
	ca := pemBase64(newGkeCA(t).cert)
	callers := hubWithAccounts()
	callers.Kubeconfig = pulumi.String(tokenKubeconfig)
	for _, row := range []struct {
		name   string
		args   *gcp.ClusteredNatsHubArgs
		want   string
		secret bool
	}{
		{"a caller's kubeconfig", callers, tokenKubeconfig, true},
		{"gkeCluster", onGkeCluster(hubWithAccounts(), exampleGkeEndpoint, ca), gcp.DispatchKubeconfig(exampleGkeEndpoint, ca, exampleGkeName), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, err := runClustered(t, "envoy-nats", row.args, nil)
			require.NoError(t, err)
			for _, provider := range []string{"envoy-nats-kubernetes", hubFileProvider} {
				value, secret := pulumitest.Plain(m.Named(t, kubernetesProviderType, provider).Inputs["kubeconfig"])
				require.Equal(t, row.want, value.StringValue(), provider)
				require.Equal(t, row.secret, secret, provider)
			}
		})
	}
}

// A hub without accounts has no object more, and its file stays in the chart's own ConfigMap.
func TestHubFileWithoutAccountsStaysInTheChartsConfigMap(t *testing.T) {
	t.Parallel()
	args := accountLayoutArgs()
	level := 1
	args.LoginLevel = &level
	m, err := runClustered(t, "envoy-nats", args, nil)
	require.NoError(t, err)
	require.NotContains(t, m.Types(), configMapType)
	m.One(t, kubernetesProviderType)
	values := chartValues(t, m)
	require.Equal(t, map[string]any{"merge": map[string]any{"data": map[string]any{"auth.conf": resolvedAuthConf(t, args)}}}, values["configMap"])
	require.NotContains(t, values["podTemplate"], "patch")
	require.NotContains(t, values["container"], "patch")
}

// The chart's own ConfigMap keeps its data from the first file with accounts on: a server whose pod was
// made before still reads it there. The setting ends that. Pulumi deletes the object in no case.
func TestHubFileLeavesTheSharedConfigMapAsItIs(t *testing.T) {
	t.Parallel()
	dropped := hubWithAccounts()
	dropped.DropSharedAuthConf = true
	for _, row := range []struct {
		name   string
		args   *gcp.ClusteredNatsHubArgs
		ignore []string
	}{
		{"without accounts", accountLayoutArgs(), []string{"metadata.labels.example"}},
		{"with accounts", hubWithAccounts(), []string{"metadata.labels.example", "data"}},
		{"with accounts and the setting", dropped, []string{"metadata.labels.example"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			transform, err := gcp.ClusteredHubChartTransformOf(row.args)
			require.NoError(t, err)
			given := []string{"metadata.labels.example"}
			got := transform(context.Background(), &pulumi.ResourceTransformArgs{
				Custom: true, Type: configMapType, Name: "envoy-nats:envoy/envoy-nats-config",
				Props: pulumi.Map{"metadata": pulumi.Map{"name": pulumi.String("envoy-nats-config")}, "data": pulumi.Map{"nats.conf": pulumi.String("")}},
				Opts:  pulumi.ResourceOptions{IgnoreChanges: given},
			})
			require.NotNil(t, got)
			require.Equal(t, row.ignore, got.Opts.IgnoreChanges)
			require.True(t, got.Opts.RetainOnDelete)
			require.Equal(t, []string{"metadata.labels.example"}, given)
		})
	}
}

// Kubernetes takes 1 MiB in one ConfigMap, over all its values together. One byte more fails while the
// component is built, so in a preview, and the error names both sizes.
func TestHubFileOverTheLimitIsRefused(t *testing.T) {
	t.Parallel()
	padded := func(text string, size int) string { return text + "#" + strings.Repeat("x", size-len(text)-1) }

	text := resolvedAuthConf(t, hubWithAccounts())
	require.NoError(t, gcp.RefuseClusteredHubFile(padded(text, configMapLimit), natsImage, natsversion.HubRule{}))
	err := gcp.RefuseClusteredHubFile(padded(text, configMapLimit+1), natsImage, natsversion.HubRule{})
	require.ErrorContains(t, err, "1048577 bytes")
	require.ErrorContains(t, err, "at most 1048576")

	large := hubWithAccounts()
	operator := large.Users[1].Permissions
	for i := range 12000 {
		operator.Publish.Allow = append(operator.Publish.Allow, fmt.Sprintf("example.%s.%d", strings.Repeat("x", 90), i))
	}
	_, err = gcp.ResolveClusteredNatsHub(large)
	require.ErrorContains(t, err, "at most 1048576", "the component asks before it makes anything")

	const natsConf = "server_name: $SERVER_NAME\ninclude auth.conf;\n"
	transform := gcp.ClusteredHubChartTransform("envoy-nats")
	for _, row := range []struct {
		name string
		size int
		want string
	}{{"at the limit", configMapLimit, ""}, {"one byte over it", configMapLimit + 1, "1048577 bytes"}} {
		t.Run("without accounts/"+row.name, func(t *testing.T) {
			require.NoError(t, newMocks().Run(func(ctx *pulumi.Context) error {
				got := transform(context.Background(), &pulumi.ResourceTransformArgs{
					Custom: true, Type: configMapType, Name: "envoy-nats:envoy/envoy-nats-config",
					Props: pulumi.Map{"metadata": pulumi.Map{"name": pulumi.String("envoy-nats-config")}, "data": pulumi.Map{
						"nats.conf": pulumi.String(natsConf), "auth.conf": pulumi.String(padded("max_closed_clients: 10000\n", row.size-len(natsConf))),
					}},
				})
				_, err := internals.UnsafeAwaitOutput(ctx.Context(), pulumi.ToOutput(got.Props["data"]))
				if row.want == "" {
					require.NoError(t, err)
					return nil
				}
				require.ErrorContains(t, err, row.want)
				require.ErrorContains(t, err, "at most 1048576")
				return nil
			}))
		})
	}
}

// NATS's own nats-server does not start with a file that declares $G. So such a file needs an image that
// our own tag or the list of natsversion vouches for, and the refusal names both ways. A file without $G
// starts with each build.
func TestHubFileWithTheGlobalAccountNeedsAnImageThatTakesIt(t *testing.T) {
	t.Parallel()
	build := natsversion.HubBuild{Version: "2.15.4", GitCommit: "abc1234"}
	other := natsversion.HubBuild{Version: "2.15.4", GitCommit: "def5678"}
	ours, without := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	unknown := "sha256:" + strings.Repeat("c", 64)
	rule := natsversion.HubRule{Patched: []natsversion.HubBuild{build, other}, Marks: []natsversion.HubBuildMark{
		{Build: build, Members: []string{natsversion.MemberGlobalAccount}, Images: []string{ours}},
		{Build: other, Members: []string{"fix-example"}, Images: []string{without}},
	}}
	require.NoError(t, rule.Invalid())
	plain := resolvedAuthConf(t, hubWithAccounts())
	global := strings.Replace(plain, "accounts {\n", "accounts {\n  \"$G\" {\n    jetstream: enabled\n  }\n", 1)
	require.NotEqual(t, plain, global)
	for _, row := range []struct {
		name, text, image string
		refused           bool
	}{
		{"$G and a listed image", global, "example.com/nats@" + ours, false},
		{"$G and NATS's own image", global, natsImage, true},
		{"$G and NATS's own image with its tag", global, "example.com/nats:2.15.6-alpine@" + unknown, true},
		{"$G and our tag beside a digest that is not listed", global, "example.com/nats:2.15.4-legion.5@" + unknown, false},
		{"$G and our tag with a further number", global, "example.com/nats:2.15.4-legion.6.1@" + unknown, false},
		{"$G and an earlier tag of ours", global, "example.com/nats:2.15.4-legion.4@" + unknown, true},
		{"$G and a digest that is not listed", global, "example.com/nats@" + unknown, true},
		{"$G and an image of a build that does not take it", global, "example.com/nats@" + without, true},
		{"no $G and NATS's own image", plain, natsImage, false},
		{"no $G and a listed image", plain, "example.com/nats@" + ours, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := gcp.RefuseClusteredHubFile(row.text, row.image, rule)
			if !row.refused {
				require.NoError(t, err)
				return
			}
			requireInputError(t, err, "natsImage")
			require.ErrorContains(t, err, row.image)
			require.ErrorContains(t, err, "$G")
			require.ErrorContains(t, err, "2.15.4-legion.5 or a later one")
			require.ErrorContains(t, err, "list the digest in natsversion")
		})
	}
}

const noAnswer = -1

type hubObjects struct {
	mounts string
	shared map[string]string
	file   string
	proofs map[string]string
	status map[string]int
	roll   func(*appsv1.StatefulSetStatus)
}

func (h hubObjects) kubeconfig(t *testing.T) string {
	t.Helper()
	objects := map[string]any{}
	configMap := func(name string, data map[string]string) {
		if data != nil {
			objects["/api/v1/namespaces/envoy/configmaps/"+name] = corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}, ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "envoy"}, Data: data}
		}
	}
	configMap("envoy-nats-config", h.shared)
	configMap(natsproof.ProofsConfigMap, h.proofs)
	volume, source := "config", corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: h.mounts}}}
	annotations := map[string]string{}
	if h.mounts != "envoy-nats-config" {
		configMap(h.mounts, map[string]string{"auth.conf": h.file})
		annotations["example.org/nats-conf"] = "include auth.conf;\n"
		volume, source = hubfile.OwnVolume, corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
			{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: h.mounts}}},
			{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{{Path: "nats.conf", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.annotations['example.org/nats-conf']"}}}}},
		}}}
	}
	servers := int32(3)
	status := appsv1.StatefulSetStatus{ObservedGeneration: 4, Replicas: servers, ReadyReplicas: servers, UpdatedReplicas: servers, CurrentRevision: "envoy-nats-now", UpdateRevision: "envoy-nats-now"}
	if h.roll != nil {
		h.roll(&status)
	}
	objects["/apis/apps/v1/namespaces/envoy/statefulsets/envoy-nats"] = appsv1.StatefulSet{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSet"}, ObjectMeta: metav1.ObjectMeta{Name: "envoy-nats", Namespace: "envoy", Generation: 4},
		Spec:   appsv1.StatefulSetSpec{Replicas: &servers, Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: annotations}, Spec: corev1.PodSpec{Volumes: []corev1.Volume{{Name: volume, VolumeSource: source}}}}},
		Status: status,
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch status := h.status[r.URL.Path]; status {
		case 0:
		case noAnswer:
			connection, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				panic(err)
			}
			_, _ = connection.Write([]byte("no answer\r\n\r\n"))
			_ = connection.Close()
			return
		default:
			http.Error(w, "example refusal", status)
			return
		}
		object, held := objects[r.URL.Path]
		if !held {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(object)
	}))
	t.Cleanup(api.Close)
	return fmt.Sprintf(`{"apiVersion": "v1", "kind": "Config", "current-context": "hub", "contexts": [{"name": "hub", "context": {"cluster": "hub", "user": "hub"}}],
		"clusters": [{"name": "hub", "cluster": {"server": %q}}], "users": [{"name": "hub", "user": {"token": "example-token"}}]}`, api.URL)
}

func TestHubFileStaysWhereTheCommandOfGkeClusterIsNotInstalled(t *testing.T) {
	// Not parallel: t.Setenv.
	t.Setenv("PATH", t.TempDir())
	for _, preview := range []bool{true, false} {
		t.Run(fmt.Sprintf("preview-%t", preview), func(t *testing.T) {
			args := onGkeCluster(hubWithAccounts(), "127.0.0.1", pemBase64(newGkeCA(t).cert))
			args.DropSharedAuthConf = true
			m := newMocks()
			m.Preview = preview
			err := m.Run(func(ctx *pulumi.Context) error {
				_, err := gcp.NewClusteredNatsHub(ctx, "envoy-nats", args)
				return err
			})
			require.ErrorContains(t, err, "dropSharedAuthConf: auth.conf stays in the ConfigMap envoy/envoy-nats-config: it could not be read")
			require.ErrorContains(t, err, "gke-gcloud-auth-plugin")
			require.NotContains(t, m.Types(), kubernetesProviderType)
		})
	}
}

// The setting takes auth.conf out of the chart's own ConfigMap, where a server whose pod was made before
// the roll still looks for it. So the deploy that takes it out needs the proof that every server runs the
// accounts of the file of now, and a StatefulSet whose every server has the pod template of now: a file can
// come back, and the proof of its earlier roll with it. It is refused in a preview and in an update, and
// changes nothing then.
// Once the text is gone, no later deploy asks again. Where the deploy keeps the file, it needs to read only
// objects whose names never change.
func TestHubFileStaysInTheSharedConfigMapUntilEveryServerHasTheNewOne(t *testing.T) {
	t.Parallel()
	text := resolvedAuthConf(t, hubWithAccounts())
	name, err := hubfile.ConfigMapName("envoy-nats", []byte(text))
	require.NoError(t, err)
	digest, err := natslayout.DeclaredGraphDigestOf([]byte(text))
	require.NoError(t, err)
	next := hubWithAccounts()
	next.AccountLayout = string(natslayout.StepContainment)
	next.Users = slices.DeleteFunc(next.Users, func(u gcp.NATSUserArgs) bool { return u.Name == "example-operator" })
	another := resolvedAuthConf(t, next)
	anotherName, err := hubfile.ConfigMapName("envoy-nats", []byte(another))
	require.NoError(t, err)
	anotherDigest, err := natslayout.DeclaredGraphDigestOf([]byte(another))
	require.NoError(t, err)
	require.NotEqual(t, digest, anotherDigest)
	sameAccounts := hubWithAccounts()
	sameAccounts.Users[1].Permissions.Publish.Allow = append(sameAccounts.Users[1].Permissions.Publish.Allow, "example.later")
	later := resolvedAuthConf(t, sameAccounts)
	laterName, err := hubfile.ConfigMapName("envoy-nats", []byte(later))
	require.NoError(t, err)
	require.NotEqual(t, name, laterName)
	laterDigest, err := natslayout.DeclaredGraphDigestOf([]byte(later))
	require.NoError(t, err)
	require.Equal(t, digest, laterDigest)
	heldAfterOne := func(status *appsv1.StatefulSetStatus) {
		status.UpdatedReplicas, status.CurrentRevision = 1, "envoy-nats-before"
	}
	flat := resolvedAuthConf(t, accountLayoutArgs())
	flatDigest, err := natslayout.DeclaredGraphDigestOf([]byte(flat))
	require.NoError(t, err)
	shared := map[string]string{"nats.conf": "include auth.conf;\n", "auth.conf": flat}
	const noComparison = "the comparison of every server's accounts with the hub's file has not passed"
	for _, row := range []struct {
		name    string
		objects hubObjects
		refused string
	}{
		{"every server is shown to run the file of now", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout": digest}}, ""},
		{"the key is missing", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout-run": "example"}}, noComparison},
		{"the ConfigMap of the key is missing", hubObjects{mounts: name, shared: shared, file: text}, noComparison},
		{"the key is of another file", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout": flatDigest}}, "was with another file"},
		{"the deploy changes the file too", hubObjects{mounts: anotherName, shared: shared, file: another, proofs: map[string]string{"layout": anotherDigest}}, ""},
		{"the key is of the file that the deploy brings", hubObjects{mounts: anotherName, shared: shared, file: another, proofs: map[string]string{"layout": digest}}, "was with another file"},
		{"the servers are still told to read the old place", hubObjects{mounts: "envoy-nats-config", shared: shared, proofs: map[string]string{"layout": flatDigest}}, "the StatefulSet still tells the servers to read it there"},
		{"a file that was proven comes back and is held after one server", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout": digest}, roll: heldAfterOne}, "2 of 3 servers do not have the StatefulSet's pod template of now"},
		{"another file with the proven accounts is held after one server", hubObjects{mounts: laterName, shared: shared, file: later, proofs: map[string]string{"layout": digest}, roll: heldAfterOne}, "2 of 3 servers do not have the StatefulSet's pod template of now"},
		{"one server still has the template of a roll that went back", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout": digest}, roll: func(status *appsv1.StatefulSetStatus) { status.UpdatedReplicas = 2 }}, "1 of 3 servers do not have"},
		{"a server beyond the declared ones still has a pod", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout": digest}, roll: func(status *appsv1.StatefulSetStatus) { status.Replicas = 4 }}, "1 of 4 servers do not have"},
		{"a declared server has no pod", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout": digest}, roll: func(status *appsv1.StatefulSetStatus) {
			status.Replicas, status.ReadyReplicas, status.UpdatedReplicas = 2, 2, 2
		}}, "1 of 3 servers do not have"},
		{"a server that restarts can get the template from before", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout": digest}, roll: func(status *appsv1.StatefulSetStatus) { status.CurrentRevision = "envoy-nats-before" }}, "the roll of the StatefulSet has not ended"},
		{"the controller has not observed the last change", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout": digest}, roll: func(status *appsv1.StatefulSetStatus) { status.ObservedGeneration = 3 }}, "has not observed its last change"},
		{"there is no StatefulSet", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout": digest}, status: map[string]int{"/apis/apps/v1/namespaces/envoy/statefulsets/envoy-nats": http.StatusNotFound}}, "the StatefulSet could not be read"},
		{"the StatefulSet cannot be read", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout": digest}, status: map[string]int{"/apis/apps/v1/namespaces/envoy/statefulsets/envoy-nats": http.StatusForbidden}}, "the StatefulSet could not be read"},
		{"the text is gone already and the key is missing", hubObjects{mounts: name, shared: map[string]string{"nats.conf": "include auth.conf;\n"}, file: text}, ""},
		{"a new hub", hubObjects{mounts: name, file: text}, ""},
		{"the old place cannot be read", hubObjects{mounts: name, shared: shared, file: text, status: map[string]int{"/api/v1/namespaces/envoy/configmaps/envoy-nats-config": http.StatusForbidden}}, "could not be read"},
		{"the key cannot be read", hubObjects{mounts: name, shared: shared, file: text, status: map[string]int{"/api/v1/namespaces/envoy/configmaps/envoy-deny-proofs": http.StatusForbidden}}, "could not be read"},
		{"the old place gives no answer", hubObjects{mounts: name, shared: shared, file: text, status: map[string]int{"/api/v1/namespaces/envoy/configmaps/envoy-nats-config": noAnswer}}, "it could not be read"},
		{"the StatefulSet gives no answer", hubObjects{mounts: name, shared: shared, file: text, status: map[string]int{"/apis/apps/v1/namespaces/envoy/statefulsets/envoy-nats": noAnswer}}, "the StatefulSet could not be read"},
		{"the key gives no answer", hubObjects{mounts: name, shared: shared, file: text, status: map[string]int{"/api/v1/namespaces/envoy/configmaps/envoy-deny-proofs": noAnswer}}, "the ConfigMap envoy-deny-proofs could not be read"},
		{"the file of now is the one that the deploy brings, and cannot be read", hubObjects{mounts: name, shared: shared, file: text, proofs: map[string]string{"layout": digest}, status: map[string]int{"/api/v1/namespaces/envoy/configmaps/" + name: http.StatusForbidden}}, ""},
		{"the file of now is another one, and cannot be read", hubObjects{mounts: anotherName, shared: shared, file: another, proofs: map[string]string{"layout": anotherDigest}, status: map[string]int{"/api/v1/namespaces/envoy/configmaps/" + anotherName: http.StatusForbidden}}, anotherName},
	} {
		for _, preview := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/preview-%t", row.name, preview), func(t *testing.T) {
				t.Parallel()
				args := hubWithAccounts()
				args.DropSharedAuthConf = true
				args.Kubeconfig = pulumi.String(row.objects.kubeconfig(t))
				m := newMocks()
				m.Preview = preview
				err := m.Run(func(ctx *pulumi.Context) error {
					_, err := gcp.NewClusteredNatsHub(ctx, "envoy-nats", args)
					return err
				})
				if row.refused == "" {
					require.NoError(t, err)
					m.One(t, chartType)
					return
				}
				require.ErrorContains(t, err, "dropSharedAuthConf: auth.conf stays in the ConfigMap envoy/envoy-nats-config")
				require.ErrorContains(t, err, row.refused)
				require.NotContains(t, err.Error(), "127.0.0.1")
				for _, typ := range m.Types() {
					require.False(t, strings.HasPrefix(typ, "kubernetes:"), "a refused deploy registers no object, and it registered a %s", typ)
				}
			})
		}
	}

	t.Run("a hub without accounts", func(t *testing.T) {
		t.Parallel()
		args := accountLayoutArgs()
		args.DropSharedAuthConf = true
		_, err := gcp.ResolveClusteredNatsHub(args)
		requireInputError(t, err, "dropSharedAuthConf")
		require.ErrorContains(t, err, "without accounts")
	})
	t.Run("a hub that does not set it", func(t *testing.T) {
		t.Parallel()
		m, err := runClustered(t, "envoy-nats", hubWithAccounts(), nil)
		require.NoError(t, err, "the component reads no cluster")
		m.One(t, chartType)
	})
}
