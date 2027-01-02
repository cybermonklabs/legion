package gcp

import (
	"strings"

	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	policyv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/policy/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	clusteredHubListenerPreStopSeconds  = 5
	clusteredHubListenerShutdownSeconds = 10 + 5 + 13
	clusteredHubListenerGraceSeconds    = clusteredHubListenerPreStopSeconds + clusteredHubListenerShutdownSeconds + 7

	clusteredHubListenerSeedMode = 0o440
)

func clusteredHubListenerEnv(l *clusteredHubListener, natsCredential corev1.EnvVarArgs) corev1.EnvVarArray {
	env := append(envVars(l.env), natsCredential)
	if c := l.credential; c != nil {
		env = append(env, valueEnv("ENVOY_OIDC_ISSUER", c.issuer), valueEnv("ENVOY_OIDC_AUDIENCE", c.audience),
			valueEnv("ENVOY_OIDC_ACCOUNTS", strings.Join(c.accounts, ",")))
		return append(env, envVars(c.roleFront)...)
	}
	return append(env, valueEnv("ENVOY_API_ALLOW_UNAUTHENTICATED", "1"))
}

func clusteredHubListenerNATSCredential(l *clusteredHubListener) (corev1.EnvVarArgs, corev1.VolumeMountArgs, corev1.VolumeArgs) {
	var env corev1.EnvVarArgs
	var volume corev1.VolumeArgs
	if l.natsAudience != "" {
		env, volume = natsTokenCredential(l.natsAudience)
	} else {
		env = natsSeedEnv()
		volume = corev1.VolumeArgs{Name: pulumi.String(natsSeedFile), Secret: &corev1.SecretVolumeSourceArgs{
			SecretName:  pulumi.String(l.seedSecretName),
			DefaultMode: pulumi.Int(clusteredHubListenerSeedMode),
			Items: corev1.KeyToPathArray{corev1.KeyToPathArgs{
				Key: pulumi.String(l.seedSecretKey), Path: pulumi.String(natsSeedFile),
			}},
		}}
	}
	return env, natsCredentialMount(volume), volume
}

func clusteredHubListenerSelector(release string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "nats-listener",
		"app.kubernetes.io/instance":  release,
		"app.kubernetes.io/component": "listener",
	}
}

func clusteredHubListenerName(release string) string {
	return release + "-listener"
}

func clusteredHubListenerPod(s clusteredHubSettings) corev1.PodSpecArgs {
	l := s.listener
	natsCredential, mount, volume := clusteredHubListenerNATSCredential(l)
	container := corev1.ContainerArgs{
		Name: pulumi.String("listener"), Image: pulumi.String(l.image),
		Env:             clusteredHubListenerEnv(l, natsCredential),
		Resources:       resources(l.cpu, l.memory),
		VolumeMounts:    corev1.VolumeMountArray{mount},
		Lifecycle:       sleepPreStop(clusteredHubListenerPreStopSeconds),
		StartupProbe:    answersProbe(core.DefaultListenerPort, 5, 24),
		LivenessProbe:   answersProbe(core.DefaultListenerPort, 10, 6),
		ReadinessProbe:  readyProbe(core.DefaultListenerPort, 5, 6, 2),
		SecurityContext: restrictedContainerSecurity(),
	}
	security := restrictedPodSecurity(clusteredHubTailnetUID)
	pod := corev1.PodSpecArgs{
		ServiceAccountName:            pulumi.String(clusteredHubListenerName(s.name)),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(clusteredHubListenerGraceSeconds),
		SecurityContext:               security,
		Containers:                    corev1.ContainerArray{container},
		Volumes:                       corev1.VolumeArray{volume},
	}
	if l.natsAudience == "" {
		security.FsGroup = pulumi.Int(clusteredHubTailnetUID)
		pod.InitContainers = corev1.ContainerArray{seedStatContainer(container, mount)}
	}
	if s.priorityClassName != "" {
		pod.PriorityClassName = pulumi.String(s.priorityClassName)
	}
	return pod
}

func newClusteredHubListener(ctx *pulumi.Context, comp *ClusteredNatsHub, s clusteredHubSettings, waits []pulumi.Resource, opts ...pulumi.ResourceOption) (*appsv1.Deployment, error) {
	name := clusteredHubListenerName(s.name)
	labels := clusteredHubListenerSelector(s.name)
	alarmWaits, err := newListenerAlarms(ctx, comp, s.listenerAlarms, listenerAlarmWorkload{
		namespace: s.namespace, deployment: name, container: "listener", labels: labels,
	})
	if err != nil {
		return nil, err
	}
	account, err := corev1.NewServiceAccount(ctx, name, &corev1.ServiceAccountArgs{
		Metadata:                     objectMeta(name, s.namespace),
		AutomountServiceAccountToken: pulumi.Bool(false),
	}, opts...)
	if err != nil {
		return nil, err
	}
	pods := pulumi.ToStringMap(labels)
	meta := objectMeta(name, s.namespace)
	strategy := dispatchStrategy{
		strategyType:  dispatchStrategyRollingUpdate,
		rollingUpdate: &dispatchRollingUpdate{maxUnavailable: 0, maxSurge: 1},
	}
	if s.listener.replaceUnderHold {
		strategy = heldReplacement(meta)
	}
	waits = append([]pulumi.Resource{account}, waits...)
	waits = append(waits, alarmWaits...)
	deployment, err := appsv1.NewDeployment(ctx, name, &appsv1.DeploymentArgs{
		Metadata: meta,
		Spec: appsv1.DeploymentSpecArgs{
			Replicas: pulumi.Int(1),
			Strategy: deploymentStrategy(strategy),
			Selector: &metav1.LabelSelectorArgs{MatchLabels: pods},
			Template: corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{Labels: pods},
				Spec:     clusteredHubListenerPod(s),
			},
		},
	}, append(opts, pulumi.DependsOn(waits))...)
	if err != nil {
		return nil, err
	}
	if _, err := corev1.NewService(ctx, name, &corev1.ServiceArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: &corev1.ServiceSpecArgs{
			Selector: pods,
			Ports: corev1.ServicePortArray{corev1.ServicePortArgs{
				Port: pulumi.Int(core.DefaultListenerPort), TargetPort: pulumi.Int(core.DefaultListenerPort),
			}},
		},
	}, opts...); err != nil {
		return nil, err
	}
	if _, err := networkPolicy(ctx, name, s.namespace, clusteredHubListenerSelector(s.name), clusteredHubListenerIngress(s), opts...); err != nil {
		return nil, err
	}
	_, err = policyv1.NewPodDisruptionBudget(ctx, name, &policyv1.PodDisruptionBudgetArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: &policyv1.PodDisruptionBudgetSpecArgs{
			MaxUnavailable: pulumi.Int(0),
			Selector:       &metav1.LabelSelectorArgs{MatchLabels: pods},
		},
	}, opts...)
	return deployment, err
}

func clusteredHubListenerIngress(s clusteredHubSettings) networkingv1.NetworkPolicyIngressRuleArray {
	var ingress networkingv1.NetworkPolicyIngressRuleArray
	c := s.listener.credential
	if c == nil || !c.enforce {
		if s.tailnet != nil {
			ingress = append(ingress, ingressFrom(core.DefaultListenerPort, networkingv1.NetworkPolicyPeerArray{labelPeer(clusteredHubTailnetSelector(s.name))}))
		}
		if namespaces := s.listener.clientNamespaces; len(namespaces) > 0 {
			ingress = append(ingress, ingressFrom(core.DefaultListenerPort, namespacePeers(namespaces)))
		}
	}
	if c != nil && c.frontPods != nil {
		front := namespacePeers([]string{c.frontNamespace})[0].(networkingv1.NetworkPolicyPeerArgs)
		front.PodSelector = labelPeer(c.frontPods).PodSelector
		ingress = append(ingress, ingressFrom(core.DefaultListenerPort, networkingv1.NetworkPolicyPeerArray{front}))
	}
	return ingress
}
