//go:build gcpautomation

package gcp_test

import (
	"net/http/httptest"
	"testing"

	"github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	batchv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/batch/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/accountgatetest"
)

const storesJobPath = "/apis/batch/v1/namespaces/envoy/jobs/envoy-stores"

// A deploy by Pulumi, whose Job that makes the stores depends on AccountGate. While a reader delivers to a
// subject that only this Job gives to a store, the deploy fails and Pulumi writes no Job. It writes the Job in
// the next deploy, where the stores to come leave that subject alone.
func TestAccountGateReadersKeepTheJobThatMakesStoresFromStarting(t *testing.T) {
	hub, plugins := accountgatetest.Start(t), pulumiPlugins(t)
	hub.AddReader("example-reader-of-project-7", "example-kept.machine-9")
	text := hub.File(accountgatetest.Accounts)
	api := newHubAPI()
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	h := &hubStack{t: t, api: api, limit: 2 * hubAPILimit}
	h.stack = newPulumiStack(t, plugins, "hub-stores", func(ctx *pulumi.Context) error {
		var gate pulumi.CustomResourceState
		if err := ctx.RegisterResource("envoy-infra:index:AccountGate", "accounts", pulumi.Map{
			"kubeconfig": pulumi.String(hub.Kubeconfig), "namespace": pulumi.String(accountgatetest.Namespace),
			"statefulSetName": pulumi.String(accountgatetest.StatefulSet), "serviceName": pulumi.String(accountgatetest.Service),
			"accounts": pulumi.String(hub.Digest(text)), "fileConfigMapName": pulumi.String(hub.FileConfigMap(text)),
			"chartValuesHash": pulumi.String(hub.ChartValues(text)),
			"compareJob": pulumi.Map{
				"namespace": pulumi.String(accountgatetest.JobNamespace), "serviceAccountName": pulumi.String(accountgatetest.JobAccount),
				"image": pulumi.String(accountgatetest.Image), "podLabels": pulumi.ToStringMap(accountgatetest.JobPodLabels),
			},
			"storesJob": pulumi.Map{
				"namespace": pulumi.String("envoy"), "name": pulumi.String("envoy-stores"),
				"image": pulumi.String(accountgatetest.StoresImage), "hash": pulumi.String("example"),
			},
		}, &gate); err != nil {
			return err
		}
		cluster, err := kubernetes.NewProvider(ctx, "cluster", &kubernetes.ProviderArgs{Kubeconfig: pulumi.String(hubAPIKubeconfig(server.URL))})
		if err != nil {
			return err
		}
		_, err = batchv1.NewJob(ctx, "stores", &batchv1.JobArgs{
			Metadata: metav1.ObjectMetaArgs{Name: pulumi.String("envoy-stores"), Namespace: pulumi.String("envoy"), Annotations: pulumi.StringMap{"pulumi.com/skipAwait": pulumi.String("true")}},
			Spec: batchv1.JobSpecArgs{Template: corev1.PodTemplateSpecArgs{
				Metadata: metav1.ObjectMetaArgs{Annotations: pulumi.StringMap{accountgate.StoresHashAnnotation: pulumi.String("example")}},
				Spec: corev1.PodSpecArgs{RestartPolicy: pulumi.String("Never"), Containers: corev1.ContainerArray{
					corev1.ContainerArgs{Name: pulumi.String("stores"), Image: pulumi.String(accountgatetest.StoresImage)},
				}},
			}},
		}, pulumi.Provider(cluster), pulumi.DependsOn([]pulumi.Resource{&gate}))
		return err
	})

	var refused error
	require.NotContains(t, api.writesOf(func() { refused = h.upByPlugin() }), "WRITE "+storesJobPath)
	require.ErrorContains(t, refused, `store "EXAMPLE_KEPT" of account "EXAMPLE_USERS": 1, of which 1 only after the deploy`)
	require.NotContains(t, refused.Error(), "example-reader-of-project-7")

	hub.StoresList = `{"stores": [{"name": "EXAMPLE_KEPT", "subjects": ["example-other.>"]}]}`
	require.Contains(t, api.writesOf(func() { require.NoError(t, h.upByPlugin()) }), "WRITE "+storesJobPath)
}
