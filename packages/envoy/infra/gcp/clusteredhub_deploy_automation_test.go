//go:build gcpautomation

package gcp_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/testwait"
)

type deployedHub struct {
	stack     auto.Stack
	client    kubernetes.Interface
	image     string
	partition *int
}

func newDeployedHub(t *testing.T) *deployedHub {
	t.Helper()
	server := startKubernetes(t)
	_, err := server.client.CoreV1().Namespaces().Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "envoy"}}, metav1.CreateOptions{})
	require.NoError(t, err)
	h := &deployedHub{client: server.client}
	h.stack = newAutomationStack(t, kubernetesPluginHome(t), func(ctx *pulumi.Context) error {
		args := closedLimitHubArgs()
		args.Kubeconfig, args.NatsImage = pulumi.String(server.kubeconfig), h.image
		_, err := gcp.NewClusteredNatsHub(ctx, "hub", args, pulumi.Transforms([]pulumi.ResourceTransform{h.transform}))
		return err
	})
	return h
}

func (h *deployedHub) transform(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
	metadata, ok := args.Props["metadata"].(pulumi.Map)
	if !ok {
		return nil
	}
	props, metadata := maps.Clone(args.Props), maps.Clone(metadata)
	annotations := pulumi.Map{"pulumi.com/skipAwait": pulumi.String("true")}
	if given, ok := metadata["annotations"].(pulumi.Map); ok {
		maps.Copy(annotations, given)
	}
	metadata["annotations"], props["metadata"] = annotations, metadata
	if h.partition != nil && args.Type == "kubernetes:apps/v1:StatefulSet" {
		spec := maps.Clone(props["spec"].(pulumi.Map))
		spec["updateStrategy"] = pulumi.Map{"rollingUpdate": pulumi.Map{"partition": pulumi.Int(*h.partition)}}
		props["spec"] = spec
	}
	return &pulumi.ResourceTransformResult{Props: props, Opts: args.Opts}
}

func (h *deployedHub) deployImage(t *testing.T, digit string) error {
	t.Helper()
	h.image = "example.invalid/nats@sha256:" + strings.Repeat(digit, 64)
	_, err := h.stack.Up(t.Context())
	return err
}

func (h *deployedHub) patch(t *testing.T, writer, patch string) {
	t.Helper()
	_, err := h.client.AppsV1().StatefulSets("envoy").Patch(t.Context(), "envoy-nats", types.MergePatchType, []byte(patch), metav1.PatchOptions{FieldManager: writer})
	require.NoError(t, err)
}

func (h *deployedHub) scale(t *testing.T, servers int32) {
	t.Helper()
	sets := h.client.AppsV1().StatefulSets("envoy")
	scale, err := sets.GetScale(t.Context(), "envoy-nats", metav1.GetOptions{})
	require.NoError(t, err)
	scale.Spec.Replicas = servers
	_, err = sets.UpdateScale(t.Context(), "envoy-nats", scale, metav1.UpdateOptions{FieldManager: "kubectl"})
	require.NoError(t, err)
}

func (h *deployedHub) controlled(t *testing.T) *appsv1.StatefulSet {
	t.Helper()
	return testwait.Until(t, "the StatefulSet controller to write the newest generation to the status, after it has started and stopped servers for it", func() (*appsv1.StatefulSet, bool) {
		set, err := h.client.AppsV1().StatefulSets("envoy").Get(testwait.ReadingContext(t), "envoy-nats", metav1.GetOptions{})
		return set, err == nil && set.Status.ObservedGeneration == set.Generation
	})
}

func (h *deployedHub) servers(t *testing.T) map[string]types.UID {
	t.Helper()
	pods, err := h.client.CoreV1().Pods("envoy").List(testwait.ReadingContext(t), metav1.ListOptions{})
	require.NoError(t, err)
	servers := map[string]types.UID{}
	for _, pod := range pods.Items {
		servers[pod.Name] = pod.UID
	}
	return servers
}

func (h *deployedHub) reportReadyUntilServersAre(t *testing.T, ordinals ...int) map[string]types.UID {
	t.Helper()
	var names []string
	for _, ordinal := range ordinals {
		names = append(names, fmt.Sprintf("envoy-nats-%d", ordinal))
	}
	testwait.Until(t, fmt.Sprintf("the servers to be %v, each ready and none about to restart", names), func() (string, bool) {
		ctx := testwait.ReadingContext(t)
		pods, err := h.client.CoreV1().Pods("envoy").List(ctx, metav1.ListOptions{})
		if err != nil {
			return err.Error(), false
		}
		set := h.controlled(t)
		var got []string
		ready := true
		for _, pod := range pods.Items {
			got = append(got, pod.Name)
			if pod.Status.Phase != corev1.PodRunning {
				ready = false
				pod.Status.Phase = corev1.PodRunning
				pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
				_, _ = h.client.CoreV1().Pods("envoy").UpdateStatus(ctx, &pod, metav1.UpdateOptions{})
			}
		}
		slices.Sort(got)
		return fmt.Sprintf("%v, status %+v", got, set.Status), ready && slices.Equal(got, names) &&
			set.Status.ReadyReplicas == int32(len(names)) && set.Status.UpdatedReplicas >= int32(len(names))-partitionOf(set)
	})
	return h.servers(t)
}

func partitionOf(set *appsv1.StatefulSet) int32 {
	if set.Spec.UpdateStrategy.RollingUpdate == nil || set.Spec.UpdateStrategy.RollingUpdate.Partition == nil {
		return 0
	}
	return *set.Spec.UpdateStrategy.RollingUpdate.Partition
}

func TestADeployInARecoveryKeepsTheLiveRangeAndRestartsNoServer(t *testing.T) {
	h := newDeployedHub(t)
	require.NoError(t, h.deployImage(t, "1"))
	h.reportReadyUntilServersAre(t, 0, 1, 2)
	h.patch(t, "hub-repair", `{"spec":{"updateStrategy":{"rollingUpdate":{"partition":3}}}}`)

	for i, writer := range []string{"envoy-infra", "kubectl-patch"} {
		t.Run("a range patched by "+writer, func(t *testing.T) {
			h.patch(t, writer, `{"spec":{"replicas":2,"ordinals":{"start":1}}}`)
			h.reportReadyUntilServersAre(t, 1, 2)
			h.patch(t, writer, `{"spec":{"replicas":1}}`)
			survivor := h.reportReadyUntilServersAre(t, 1)

			require.NoError(t, h.deployImage(t, strconv.Itoa(i+2)))
			set := h.controlled(t)
			require.Equal(t, h.image, set.Spec.Template.Spec.Containers[0].Image, "the deploy's template is stored")
			require.EqualValues(t, 1, *set.Spec.Replicas)
			require.Equal(t, &appsv1.StatefulSetOrdinals{Start: 1}, set.Spec.Ordinals)
			require.EqualValues(t, 3, partitionOf(set))
			require.Equal(t, survivor, h.servers(t), "no server started, stopped or restarted")

			h.patch(t, writer, `{"spec":{"replicas":2}}`)
			h.reportReadyUntilServersAre(t, 1, 2)
			h.patch(t, writer, `{"spec":{"replicas":3,"ordinals":{"start":0}}}`)
			h.reportReadyUntilServersAre(t, 0, 1, 2)
		})
	}

	t.Run("every server stopped by kubectl scale", func(t *testing.T) {
		h.scale(t, 0)
		h.reportReadyUntilServersAre(t)
		require.NoError(t, h.deployImage(t, "4"))
		require.Zero(t, *h.controlled(t).Spec.Replicas)
		require.Empty(t, h.servers(t))
	})
}

func TestADeployThatWritesThePartitionRestartsTheServersFromItOn(t *testing.T) {
	h := newDeployedHub(t)
	require.NoError(t, h.deployImage(t, "1"))
	before := h.reportReadyUntilServersAre(t, 0, 1, 2)

	h.partition = pulumi.IntRef(2)
	require.NoError(t, h.deployImage(t, "2"))
	stepped := h.reportReadyUntilServersAre(t, 0, 1, 2)
	require.Equal(t, before["envoy-nats-0"], stepped["envoy-nats-0"])
	require.Equal(t, before["envoy-nats-1"], stepped["envoy-nats-1"])
	require.NotEqual(t, before["envoy-nats-2"], stepped["envoy-nats-2"])

	h.patch(t, "hub-repair", `{"spec":{"updateStrategy":{"rollingUpdate":{"partition":3}}}}`)
	h.partition = pulumi.IntRef(1)
	require.ErrorContains(t, h.deployImage(t, "3"), `conflict with "hub-repair"`)
	require.EqualValues(t, 3, partitionOf(h.controlled(t)))
	require.Equal(t, stepped, h.servers(t))
}
