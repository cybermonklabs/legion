package gcp

import (
	"context"
	"errors"
	"fmt"
	"slices"

	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	appsv1 "k8s.io/api/apps/v1"
	k8scorev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

const (
	clusteredHubNatsConf           = "nats.conf"
	clusteredHubNatsConfAnnotation = "envoy-infra.sjawhar.dev/nats-conf"

	clusteredHubNatsConfTemplate = `{{ $config := include "nats.loadMergePatch" (merge (dict "file" "config/config.yaml" "ctx" $) .Values.config) | fromYaml }}` +
		`{{ printf "%s\n" (include "nats.formatConfig" $config | trim) | toJson }}`

	maxConfigMapBytes = 1 << 20
)

func (s clusteredHubSettings) fileHolder() string {
	if s.fileConfigMap != "" {
		return s.fileConfigMap
	}
	return hubfile.SharedConfigMapName(s.name)
}

func refuseClusteredHubFile(s clusteredHubSettings, rule natsversion.HubRule) error {
	if s.fileConfigMap == "" {
		if s.dropSharedAuthConf {
			return core.InputErrorf("dropSharedAuthConf", "dropSharedAuthConf takes %s out of the ConfigMap %s, and the servers of a hub without accounts read it there: unset it, or set accountLayout",
				clusteredHubAuthConf, hubfile.SharedConfigMapName(s.name))
		}
		return nil
	}
	if err := refuseConfigMapSize(s.fileConfigMap, map[string]string{clusteredHubAuthConf: s.authConf}); err != nil {
		return err
	}
	graph, err := natslayout.DeclaredGraphOf([]byte(s.authConf))
	if err != nil {
		return err
	}
	if _, global := graph.Accounts[natslayout.SourceGlobal]; global && !rule.ImageCarries(s.images.nats, natsversion.MemberGlobalAccount) {
		return core.InputErrorf("natsImage", "natsImage %s: the hub's file declares the account %s, NATS's own nats-server does not start with such a file, and nothing says that this image holds a build that does: write our tag, <version>-legion.<n> or <version>-legion.<n>.<m>, beside the digest, which has to be %s or a later one, or list the digest in natsversion for a build whose mark names %s",
			s.images.nats, natslayout.SourceGlobal, natsversion.FirstTagWithGlobalAccount, natsversion.MemberGlobalAccount)
	}
	return nil
}

func refuseConfigMapSize(name string, data map[string]string) error {
	size := 0
	for _, text := range data {
		size += len(text)
	}
	if size > maxConfigMapBytes {
		return fmt.Errorf("the ConfigMap %s would hold %d bytes, and Kubernetes takes at most %d in one ConfigMap: the hub's file is too large", name, size, maxConfigMapBytes)
	}
	return nil
}

func newClusteredHubFile(ctx *pulumi.Context, comp *ClusteredNatsHub, kubeconfig pulumi.StringInput, s clusteredHubSettings) (*corev1.ConfigMap, error) {
	provider, err := kubernetes.NewProvider(ctx, s.name+"-file-kubernetes", &kubernetes.ProviderArgs{
		Kubeconfig:            kubeconfig,
		EnableServerSideApply: pulumi.Bool(true),
		UpsertExistingObjects: pulumi.Bool(true),
	}, pulumi.Parent(comp))
	if err != nil {
		return nil, err
	}
	return corev1.NewConfigMap(ctx, s.name+"-file", &corev1.ConfigMapArgs{
		Metadata:  objectMeta(s.fileConfigMap, s.namespace),
		Immutable: pulumi.Bool(true),
		Data:      pulumi.StringMap{clusteredHubAuthConf: pulumi.String(s.authConf)},
	}, pulumi.Parent(comp), pulumi.Provider(provider), pulumi.RetainOnDelete(true))
}

func clusteredHubFileVolume(s clusteredHubSettings) pulumi.Array {
	const volume = "/spec/volumes/0"
	return pulumi.Array{
		pulumi.Map{"op": pulumi.String("test"), "path": pulumi.String(volume + "/name"), "value": pulumi.String("config")},
		pulumi.Map{"op": pulumi.String("replace"), "path": pulumi.String(volume), "value": pulumi.Map{
			"name": pulumi.String(hubfile.OwnVolume),
			"projected": pulumi.Map{"sources": pulumi.Array{
				pulumi.Map{"configMap": pulumi.Map{
					"name":  pulumi.String(s.fileConfigMap),
					"items": pulumi.Array{pulumi.Map{"key": pulumi.String(clusteredHubAuthConf), "path": pulumi.String(clusteredHubAuthConf)}},
				}},
				pulumi.Map{"downwardAPI": pulumi.Map{"items": pulumi.Array{pulumi.Map{
					"path":     pulumi.String(clusteredHubNatsConf),
					"fieldRef": pulumi.Map{"fieldPath": pulumi.String("metadata.annotations['" + clusteredHubNatsConfAnnotation + "']")},
				}}}},
			}},
		}},
	}
}

func clusteredHubFileMount() pulumi.Array {
	const name = "/volumeMounts/0/name"
	return pulumi.Array{
		pulumi.Map{"op": pulumi.String("test"), "path": pulumi.String(name), "value": pulumi.String("config")},
		pulumi.Map{"op": pulumi.String("replace"), "path": pulumi.String(name), "value": pulumi.String(hubfile.OwnVolume)},
	}
}

func sharedConfigMapOptions(s clusteredHubSettings, opts pulumi.ResourceOptions) pulumi.ResourceOptions {
	opts.RetainOnDelete = true
	if s.fileConfigMap != "" && !s.dropSharedAuthConf {
		opts.IgnoreChanges = append(slices.Clone(opts.IgnoreChanges), "data")
	}
	return opts
}

func refuseEarlyDrop(ctx context.Context, kubeconfig string, s clusteredHubSettings) error {
	shared := hubfile.SharedConfigMapName(s.name)
	refusal := func(format string, args ...any) error {
		return core.InputErrorf("dropSharedAuthConf", "dropSharedAuthConf: %s stays in the ConfigMap %s/%s: %w", clusteredHubAuthConf, s.namespace, shared, fmt.Errorf(format, args...))
	}
	client, err := kubeclient.Open(kubeconfig)
	if err != nil {
		return refusal("%w", err)
	}
	configMaps := client.CoreV1().ConfigMaps(s.namespace)
	held, err := configMaps.Get(ctx, shared, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return refusal("it could not be read: %w", kubeclient.WithoutAddress(err))
	}
	if _, there := held.Data[clusteredHubAuthConf]; !there {
		return nil
	}
	hub, err := client.AppsV1().StatefulSets(s.namespace).Get(ctx, s.name, metav1.GetOptions{})
	if err != nil {
		return refusal("the StatefulSet could not be read: %w", kubeclient.WithoutAddress(err))
	}
	now, err := hubfile.Of(ctx, client, hub, &k8scorev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: s.fileConfigMap}, Data: map[string]string{clusteredHubAuthConf: s.authConf},
	})
	if err != nil {
		return refusal("%w", err)
	}
	if now.ConfigMap == shared {
		return refusal("the StatefulSet still tells the servers to read it there: apply the file with accounts first, without dropSharedAuthConf")
	}
	digest, err := natslayout.DeclaredGraphDigestOf([]byte(now.AuthConf))
	if err != nil {
		return refusal("the file in the ConfigMap %s: %w", now.ConfigMap, err)
	}
	proofs, err := configMaps.Get(ctx, natsproof.ProofsConfigMap, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return refusal("the ConfigMap %s could not be read: %w", natsproof.ProofsConfigMap, kubeclient.WithoutAddress(err))
	}
	proof := ""
	if err == nil {
		proof = proofs.Data[natsproof.LayoutKey]
	}
	switch proof {
	case digest:
		if err := unfinishedRoll(hub); err != nil {
			return refusal("%w", err)
		}
		return nil
	case "":
		return refusal("the comparison of every server's accounts with the hub's file has not passed since the last roll began: the ConfigMap %s has no key %s", natsproof.ProofsConfigMap, natsproof.LayoutKey)
	default:
		return refusal("the last comparison of every server's accounts that passed was with another file than the one in the ConfigMap %s: the key %s of the ConfigMap %s is not its digest", now.ConfigMap, natsproof.LayoutKey, natsproof.ProofsConfigMap)
	}
}

func unfinishedRoll(hub *appsv1.StatefulSet) error {
	_, declared := kubeclient.DeclaredRange(hub)
	servers := max(declared, int(hub.Status.Replicas))
	switch without := servers - int(hub.Status.UpdatedReplicas); {
	case hub.Status.ObservedGeneration != hub.Generation:
		return errors.New("the controller of the StatefulSet has not observed its last change, so nothing says which servers have its pod template")
	case without > 0:
		return fmt.Errorf("%d of %d servers do not have the StatefulSet's pod template of now, and may still read the text there", without, servers)
	case hub.Status.CurrentRevision != hub.Status.UpdateRevision:
		return errors.New("the roll of the StatefulSet has not ended, so a server that restarts can get the pod template from before")
	}
	return nil
}
