package gcp

import (
	"strconv"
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

	clusteredHubListenerServedGauge = "envoy_active_interests"

	clusteredHubListenerSeedMode = 0o440
)

func clusteredHubListenerEnv(l *clusteredHubListener, natsCredential corev1.EnvVarArgs) corev1.EnvVarArray {
	env := append(envVars(l.env), natsCredential)
	if c := l.credential; c != nil {
		return append(env, valueEnv("ENVOY_OIDC_ISSUER", c.issuer), valueEnv("ENVOY_OIDC_AUDIENCE", c.audience),
			valueEnv("ENVOY_OIDC_ACCOUNTS", strings.Join(c.accounts, ",")))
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

func clusteredHubListenerStartupProbe(port int) *corev1.ProbeArgs {
	script := "curl -fsS --max-time 5 http://127.0.0.1:" + strconv.Itoa(port) + "/metrics | grep -q '^" + clusteredHubListenerServedGauge + " '"
	return &corev1.ProbeArgs{
		Exec:          &corev1.ExecActionArgs{Command: pulumi.StringArray{pulumi.String("/bin/sh"), pulumi.String("-c"), pulumi.String(script)}},
		PeriodSeconds: pulumi.Int(10), TimeoutSeconds: pulumi.Int(6), FailureThreshold: pulumi.Int(60),
	}
}

func clusteredHubListenerPod(s clusteredHubSettings) corev1.PodSpecArgs {
	l := s.listener
	natsCredential, mount, volume := clusteredHubListenerNATSCredential(l)
	env := clusteredHubListenerEnv(l, natsCredential)
	mounts := corev1.VolumeMountArray{mount}
	volumes := corev1.VolumeArray{volume}
	if l.dispatchURL != "" {
		reportEnv, reportMount, reportVolume := listenerReportCredential(l.dispatchURL, l.dispatchAudience)
		env, mounts, volumes = append(env, reportEnv...), append(mounts, reportMount), append(volumes, reportVolume)
	}
	container := corev1.ContainerArgs{
		Name: pulumi.String("listener"), Image: pulumi.String(l.image),
		Env:             env,
		Resources:       resources(l.cpu, l.memory),
		VolumeMounts:    mounts,
		Lifecycle:       sleepPreStop(clusteredHubListenerPreStopSeconds),
		StartupProbe:    clusteredHubListenerStartupProbe(core.DefaultListenerPort),
		LivenessProbe:   answersProbe(core.DefaultListenerPort, 10, 6),
		ReadinessProbe:  answersProbe(core.DefaultListenerPort, 10, 3),
		SecurityContext: restrictedContainerSecurity(),
	}
	security := restrictedPodSecurity(clusteredHubTailnetUID)
	pod := corev1.PodSpecArgs{
		ServiceAccountName:            pulumi.String(clusteredHubListenerName(s.name)),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(clusteredHubListenerGraceSeconds),
		SecurityContext:               security,
		Containers:                    corev1.ContainerArray{container},
		Volumes:                       volumes,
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

func newClusteredHubListener(ctx *pulumi.Context, s clusteredHubSettings, classRead []pulumi.Resource, opts ...pulumi.ResourceOption) error {
	name := clusteredHubListenerName(s.name)
	account, err := corev1.NewServiceAccount(ctx, name, &corev1.ServiceAccountArgs{
		Metadata:                     objectMeta(name, s.namespace),
		AutomountServiceAccountToken: pulumi.Bool(false),
	}, opts...)
	if err != nil {
		return err
	}
	pods := pulumi.ToStringMap(clusteredHubListenerSelector(s.name))
	meta := objectMeta(name, s.namespace)
	strategy := dispatchStrategy{
		strategyType:  dispatchStrategyRollingUpdate,
		rollingUpdate: &dispatchRollingUpdate{maxUnavailable: 0, maxSurge: 1},
	}
	if s.listener.replaceUnderHold {
		strategy = heldReplacement(meta)
	}
	if _, err := appsv1.NewDeployment(ctx, name, &appsv1.DeploymentArgs{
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
	}, append(opts, pulumi.DependsOn(append([]pulumi.Resource{account}, classRead...)))...); err != nil {
		return err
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
		return err
	}
	var ingress networkingv1.NetworkPolicyIngressRuleArray
	if s.tailnet != nil {
		ingress = append(ingress, ingressFrom(core.DefaultListenerPort, networkingv1.NetworkPolicyPeerArray{labelPeer(clusteredHubTailnetSelector(s.name))}))
	}
	if namespaces := s.listener.clientNamespaces; len(namespaces) > 0 {
		ingress = append(ingress, ingressFrom(core.DefaultListenerPort, namespacePeers(namespaces)))
	}
	if _, err := networkPolicy(ctx, name, s.namespace, clusteredHubListenerSelector(s.name), ingress, opts...); err != nil {
		return err
	}
	_, err = policyv1.NewPodDisruptionBudget(ctx, name, &policyv1.PodDisruptionBudgetArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: &policyv1.PodDisruptionBudgetSpecArgs{
			MaxUnavailable: pulumi.Int(1),
			Selector:       &metav1.LabelSelectorArgs{MatchLabels: pods},
		},
	}, opts...)
	return err
}
