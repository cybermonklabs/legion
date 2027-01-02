package gcp

import (
	"fmt"

	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

const (
	clusteredHubNatsConf           = "nats.conf"
	clusteredHubNatsConfAnnotation = "envoy-infra.sjawhar.dev/nats-conf"

	clusteredHubConfigRead = `{{ $config := include "nats.loadMergePatch" (merge (dict "file" "config/config.yaml" "ctx" $) .Values.config) | fromYaml }}`
	clusteredHubConfigText = `{{ printf "%s\n" (include "nats.formatConfig" $config | trim) | toJson }}`

	clusteredHubNatsConfTemplate = clusteredHubConfigRead + clusteredHubConfigText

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
				pulumi.Map{"downwardAPI": pulumi.Map{"items": pulumi.Array{
					annotationFile(clusteredHubNatsConf, clusteredHubNatsConfAnnotation),
					annotationFile(clusteredHubRecoveryConf, clusteredHubRecoveryConfAnnotation),
				}}},
			}},
		}},
	}
}

func annotationFile(path, annotation string) pulumi.Map {
	return pulumi.Map{
		"path":     pulumi.String(path),
		"fieldRef": pulumi.Map{"fieldPath": pulumi.String("metadata.annotations['" + annotation + "']")},
	}
}

func clusteredHubFileMount() pulumi.Array {
	const name = "/volumeMounts/0/name"
	return pulumi.Array{
		pulumi.Map{"op": pulumi.String("test"), "path": pulumi.String(name), "value": pulumi.String("config")},
		pulumi.Map{"op": pulumi.String("replace"), "path": pulumi.String(name), "value": pulumi.String(hubfile.OwnVolume)},
	}
}
