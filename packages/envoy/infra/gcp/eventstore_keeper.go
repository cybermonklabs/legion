package gcp

import (
	"fmt"
	"strings"

	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	policyv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/policy/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/eventstore"
)

const (
	eventStoreKeeperCPURequest       = "250m"
	eventStoreKeeperCPULimit         = "1"
	eventStoreKeeperMemory           = "1Gi"
	eventStoreKeeperDiskGb           = 10
	eventStoreKeeperConfigAnnotation = "envoy-infra.sjawhar.dev/keeper-config"
	eventStoreReplicaClaim           = "replica"
)

func eventStoreKeeperName(name string) string { return name + "-keeper" }

func eventStoreKeeperSelector(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "clickhouse-keeper",
		"app.kubernetes.io/instance":  name,
		"app.kubernetes.io/component": "event-store-keeper",
	}
}

func eventStoreKeeperHosts(s eventStoreSettings) []string {
	keeper := eventStoreKeeperName(s.name)
	hosts := make([]string, eventstore.KeeperReplicas)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("%s-%d.%s", keeper, i, clusterLocal(keeper, s.namespace))
	}
	return hosts
}

func eventStoreSpread(pods map[string]string, minDomains int) corev1.TopologySpreadConstraintArray {
	spread := func(key string) corev1.TopologySpreadConstraintArgs {
		return corev1.TopologySpreadConstraintArgs{
			TopologyKey: pulumi.String(key), MaxSkew: pulumi.Int(1), WhenUnsatisfiable: pulumi.String("DoNotSchedule"),
			LabelSelector: &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(pods)},
		}
	}
	zone := spread("topology.kubernetes.io/zone")
	zone.MinDomains = pulumi.Int(minDomains)
	return corev1.TopologySpreadConstraintArray{zone, spread("kubernetes.io/hostname")}
}

func newEventStoreKeeper(ctx *pulumi.Context, s eventStoreSettings, class string, waits []pulumi.Resource, opts ...pulumi.ResourceOption) ([]pulumi.Resource, error) {
	name := eventStoreKeeperName(s.name)
	pods := eventStoreKeeperSelector(s.name)
	keeperXML := eventstore.KeeperConfigXML(s.keeperHosts)
	config, err := corev1.NewConfigMap(ctx, name, &corev1.ConfigMapArgs{
		Metadata: objectMeta(name, s.namespace),
		Data:     pulumi.StringMap{eventstore.KeeperConfigFile: pulumi.String(keeperXML)},
	}, opts...)
	if err != nil {
		return nil, err
	}
	service, err := corev1.NewService(ctx, name, &corev1.ServiceArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: &corev1.ServiceSpecArgs{
			ClusterIP:                pulumi.String("None"),
			PublishNotReadyAddresses: pulumi.Bool(true),
			Selector:                 pulumi.ToStringMap(pods),
			Ports: corev1.ServicePortArray{
				corev1.ServicePortArgs{Name: pulumi.String("client"), Port: pulumi.Int(eventstore.KeeperPort), TargetPort: pulumi.Int(eventstore.KeeperPort)},
				corev1.ServicePortArgs{Name: pulumi.String("raft"), Port: pulumi.Int(eventstore.KeeperRaftPort), TargetPort: pulumi.Int(eventstore.KeeperRaftPort)},
			},
		},
	}, opts...)
	if err != nil {
		return nil, err
	}
	if _, err := networkPolicy(ctx, name, s.namespace, pods, networkingv1.NetworkPolicyIngressRuleArray{
		ingressFrom(eventstore.KeeperPort, networkingv1.NetworkPolicyPeerArray{labelPeer(eventStoreServerSelector(s.name))}),
		ingressFrom(eventstore.KeeperRaftPort, networkingv1.NetworkPolicyPeerArray{labelPeer(pods)}),
	}, opts...); err != nil {
		return nil, err
	}
	set, err := appsv1.NewStatefulSet(ctx, name, &appsv1.StatefulSetArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: appsv1.StatefulSetSpecArgs{
			Replicas:            pulumi.Int(eventstore.KeeperReplicas),
			ServiceName:         pulumi.String(name),
			Selector:            &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(pods)},
			PodManagementPolicy: pulumi.String("Parallel"),
			Template: corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{
					Labels:      pulumi.ToStringMap(pods),
					Annotations: pulumi.StringMap{eventStoreKeeperConfigAnnotation: pulumi.String(sha256Hex(keeperXML))},
				},
				Spec: eventStoreKeeperPod(s),
			},
			VolumeClaimTemplates: corev1.PersistentVolumeClaimTypeArray{corev1.PersistentVolumeClaimTypeArgs{
				Metadata: &metav1.ObjectMetaArgs{Name: pulumi.String("raft")},
				Spec: &corev1.PersistentVolumeClaimSpecArgs{
					AccessModes:      pulumi.StringArray{pulumi.String("ReadWriteOnce")},
					StorageClassName: pulumi.String(class),
					Resources:        &corev1.VolumeResourceRequirementsArgs{Requests: pulumi.StringMap{"storage": gibibytes(eventStoreKeeperDiskGb)}},
				},
			}},
			PersistentVolumeClaimRetentionPolicy: &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicyArgs{
				WhenDeleted: pulumi.String("Retain"),
				WhenScaled:  pulumi.String("Retain"),
			},
		},
	}, append(opts, pulumi.Protect(true), pulumi.DependsOn(append([]pulumi.Resource{config, service}, waits...)))...)
	if err != nil {
		return nil, err
	}
	if _, err := policyv1.NewPodDisruptionBudget(ctx, name, &policyv1.PodDisruptionBudgetArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: &policyv1.PodDisruptionBudgetSpecArgs{
			MaxUnavailable: pulumi.Int(1),
			Selector:       &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(pods)},
		},
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{set}))...); err != nil {
		return nil, err
	}
	return []pulumi.Resource{service, set}, nil
}

func eventStoreKeeperPod(s eventStoreSettings) corev1.PodSpecArgs {
	start := fmt.Sprintf("export %s=$(( ${HOSTNAME##*-} + 1 )) && exec %s", eventstore.KeeperServerIDEnv, strings.Join(eventstore.KeeperArgs(), " "))
	ready := eventstore.KeeperReadyCommand()
	keeper := corev1.ContainerArgs{
		Name:    pulumi.String("keeper"),
		Image:   pulumi.String(s.image),
		Command: pulumi.StringArray{pulumi.String("/bin/bash"), pulumi.String("-c"), pulumi.String(start)},
		Ports: corev1.ContainerPortArray{
			corev1.ContainerPortArgs{Name: pulumi.String("client"), ContainerPort: pulumi.Int(eventstore.KeeperPort)},
			corev1.ContainerPortArgs{Name: pulumi.String("raft"), ContainerPort: pulumi.Int(eventstore.KeeperRaftPort)},
		},
		Resources: &corev1.ResourceRequirementsArgs{
			Requests: pulumi.StringMap{"cpu": pulumi.String(eventStoreKeeperCPURequest), "memory": pulumi.String(eventStoreKeeperMemory)},
			Limits:   pulumi.StringMap{"cpu": pulumi.String(eventStoreKeeperCPULimit), "memory": pulumi.String(eventStoreKeeperMemory)},
		},
		ReadinessProbe: &corev1.ProbeArgs{
			Exec:          &corev1.ExecActionArgs{Command: pulumi.ToStringArray(ready)},
			PeriodSeconds: pulumi.Int(5), TimeoutSeconds: pulumi.Int(5), FailureThreshold: pulumi.Int(3),
		},
		VolumeMounts: corev1.VolumeMountArray{
			corev1.VolumeMountArgs{Name: pulumi.String("raft"), MountPath: pulumi.String(eventstore.KeeperDataDir)},
			corev1.VolumeMountArgs{Name: pulumi.String("config"), MountPath: pulumi.String(eventstore.KeeperConfigDir), ReadOnly: pulumi.Bool(true)},
		},
		SecurityContext: restrictedContainerSecurity(),
	}
	security := restrictedPodSecurity(eventstore.ServerUID)
	security.FsGroup = pulumi.Int(eventstore.ServerUID)
	security.FsGroupChangePolicy = pulumi.String("OnRootMismatch")
	return corev1.PodSpecArgs{
		AutomountServiceAccountToken: pulumi.Bool(false),
		EnableServiceLinks:           pulumi.Bool(false),
		SecurityContext:              security,
		TopologySpreadConstraints:    eventStoreSpread(eventStoreKeeperSelector(s.name), eventstore.KeeperReplicas),
		Containers:                   corev1.ContainerArray{keeper},
		Volumes: corev1.VolumeArray{
			corev1.VolumeArgs{Name: pulumi.String("config"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: pulumi.String(eventStoreKeeperName(s.name))}},
		},
	}
}
