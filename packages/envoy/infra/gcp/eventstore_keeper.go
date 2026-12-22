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

	"github.com/sjawhar/envoy/infra/eventstore"
)

const (
	// A Keeper server holds the coordination log of the store's parts, not the parts, and writes
	// a snapshot behind which it truncates the log, so it needs little. Its CPU limit is above its
	// request: the leader compacts its log after each snapshot holding a lock every heartbeat
	// takes, and a limit at the request can stretch that past the ensemble's election timeout.
	eventStoreKeeperCPURequest = "250m"
	eventStoreKeeperCPULimit   = "1"
	eventStoreKeeperMemory     = "1Gi"
	// eventStoreKeeperDiskGb is each Keeper server's claim: its log and snapshots, with room for a
	// log that stops being truncated while a person looks at it.
	eventStoreKeeperDiskGb = 10
	// eventStoreKeeperConfigAnnotation is the SHA-256 of the Keeper servers' configuration, which a
	// server reads only at its start.
	eventStoreKeeperConfigAnnotation = "envoy-infra.sjawhar.dev/keeper-config"
	// eventStoreReplicaClaim is the servers' claim template above one replica. One server keeps
	// its Keeper's log on its own claim, data, and its tables' metadata names that Keeper, which a
	// store of several does not run: so the servers of several take new claims, and a move between
	// one and several changes the claim template, which makes the protected StatefulSet's
	// replacement, and so its preview, fail until the operator takes the move's steps (README.md).
	eventStoreReplicaClaim = "replica"
)

// eventStoreKeeperName is the name of the Keeper ensemble's StatefulSet, headless Service,
// ConfigMap, PodDisruptionBudget and NetworkPolicy.
func eventStoreKeeperName(name string) string { return name + "-keeper" }

// eventStoreKeeperSelector is the Keeper pods' selector labels, which share no value of
// app.kubernetes.io/name or app.kubernetes.io/component with the server's or the reader's.
func eventStoreKeeperSelector(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "clickhouse-keeper",
		"app.kubernetes.io/instance":  name,
		"app.kubernetes.io/component": "event-store-keeper",
	}
}

// eventStoreKeeperHosts are the ensemble's members at the stable names the headless Service gives
// its pods, <name>-keeper-<n>.<name>-keeper.<namespace>.svc.cluster.local, in Raft id order: a
// name outlives the pod that holds it, so a replaced pod is the same member to everything that
// dials it.
func eventStoreKeeperHosts(s eventStoreSettings) []string {
	keeper := eventStoreKeeperName(s.name)
	hosts := make([]string, eventstore.KeeperReplicas)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("%s-%d.%s", keeper, i, clusterLocal(keeper, s.namespace))
	}
	return hosts
}

// eventStoreSpread spreads pods over the zones one to a zone while zones remain, held hard, up to
// minDomains, and over nodes.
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

// newEventStoreKeeper registers the Keeper ensemble of a store of several replicas, each object in
// the store's namespace under <name>-keeper: its ConfigMap, holding eventstore.KeeperConfigXML; the
// headless Service, which publishes the pods before they are ready, since a quorum forms from
// members that are not ready yet; the protected StatefulSet of three pods on claims of class,
// started together; its PodDisruptionBudget, one pod away at a time, since a quorum of three
// survives one loss; and its NetworkPolicy, admitting Keeper's client port from the servers and its
// Raft port from the members. It returns what the servers wait on.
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
	// Protected as the server's StatefulSet is: the members' claims hold the coordination state
	// every replica's tables and roles rest on.
	set, err := appsv1.NewStatefulSet(ctx, name, &appsv1.StatefulSetArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: appsv1.StatefulSetSpecArgs{
			Replicas:    pulumi.Int(eventstore.KeeperReplicas),
			ServiceName: pulumi.String(name),
			Selector:    &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(pods)},
			// Parallel: no member is ready alone, since none has a quorum until the others answer,
			// so the three start together.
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

// eventStoreKeeperPod is a Keeper member's pod: ClickHouse Keeper on the server's image
// (eventstore.KeeperArgs), its Raft id its ordinal plus one, since Raft counts from 1 and a
// StatefulSet from 0, its configuration mounted read-only and its log on its claim; ready while it
// is the quorum's leader or a follower (eventstore.KeeperReadyCommand). It calls no Kubernetes API.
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
