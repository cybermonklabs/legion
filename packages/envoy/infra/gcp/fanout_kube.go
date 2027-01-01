package gcp

import (
	"fmt"
	"strings"

	"github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	"github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apiextensions"
	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	policyv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/policy/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const fanoutHealthPortName = "health"

func (s fanoutSettings) selector() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "envoy-fanout",
		"app.kubernetes.io/instance":  s.release,
		"app.kubernetes.io/component": "fanout",
	}
}

func fanoutKubeconfig(name string, args *FanoutArgs) pulumi.StringOutput {
	component := fanoutType + " " + name
	if g := args.GkeCluster; g != nil {
		return clusteredHubGkeKubeconfig(component, g)
	}
	return refuseDispatchSeedInSecret(args.Kubeconfig, component, "kubeconfig")
}

func fanoutEnv(name string, args *FanoutArgs, s fanoutSettings) corev1.EnvVarArrayOutput {
	native := args.NativeNatsUrls
	if native == nil {
		native = pulumi.StringArray{}
	}
	return pulumi.All(args.NatsUrls, native).ApplyT(func(urls []any) ([]corev1.EnvVar, error) {
		logURLs, _ := urls[0].([]string)
		nativeURLs, _ := urls[1].([]string)
		settings, err := s.Env(logURLs, nativeURLs, natsCredentialDir+"/"+natsTokenFile)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", fanoutType, name, err)
		}
		env := make([]corev1.EnvVar, 0, len(settings))
		for _, setting := range settings {
			name, value, _ := strings.Cut(setting, "=")
			env = append(env, corev1.EnvVar{Name: name, Value: pulumi.StringRef(value)})
		}
		return env, nil
	}).(corev1.EnvVarArrayOutput)
}

func fanoutPod(s fanoutSettings, env corev1.EnvVarArrayOutput) corev1.PodSpecArgs {
	_, token := natsTokenCredential(s.natsAudience)
	return corev1.PodSpecArgs{
		ServiceAccountName:            pulumi.String(s.Name),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(s.GraceSeconds),
		SecurityContext:               restrictedPodSecurity(clusteredHubTailnetUID),
		TopologySpreadConstraints:     eventStoreSpread(s.selector(), min(s.Replicas, 3)),
		Containers: corev1.ContainerArray{corev1.ContainerArgs{
			Name: pulumi.String("fanout"), Image: pulumi.String(s.Image),
			Command: pulumi.ToStringArray([]string{"envoy-fanout"}),
			Env:     env,
			Ports: corev1.ContainerPortArray{corev1.ContainerPortArgs{
				Name: pulumi.String(fanoutHealthPortName), ContainerPort: pulumi.Int(s.HealthPort),
			}},
			Resources:       resources(s.CPU, s.Memory),
			VolumeMounts:    corev1.VolumeMountArray{natsCredentialMount(token)},
			LivenessProbe:   dispatchHTTPProbe(s.HealthPort, "/healthz", 10, 6, 6),
			ReadinessProbe:  dispatchHTTPProbe(s.HealthPort, "/readyz", 5, 6, 2),
			SecurityContext: restrictedContainerSecurity(),
		}},
		Volumes: corev1.VolumeArray{token},
	}
}

func newFanoutKubernetes(ctx *pulumi.Context, comp *Fanout, name string, args *FanoutArgs, s fanoutSettings) error {
	provider, err := kubernetes.NewProvider(ctx, s.Name+"-kubernetes", &kubernetes.ProviderArgs{
		Kubeconfig:            fanoutKubeconfig(name, args),
		EnableServerSideApply: pulumi.Bool(true),
	}, pulumi.Parent(comp))
	if err != nil {
		return err
	}
	child := []pulumi.ResourceOption{pulumi.Parent(comp), pulumi.Provider(provider)}
	account, err := corev1.NewServiceAccount(ctx, s.Name, &corev1.ServiceAccountArgs{
		Metadata:                     objectMeta(s.Name, s.namespace),
		AutomountServiceAccountToken: pulumi.Bool(false),
	}, child...)
	if err != nil {
		return err
	}
	pods := pulumi.ToStringMap(s.selector())
	if _, err := appsv1.NewDeployment(ctx, s.Name, &appsv1.DeploymentArgs{
		Metadata: objectMeta(s.Name, s.namespace),
		Spec: appsv1.DeploymentSpecArgs{
			Replicas:        pulumi.Int(s.Replicas),
			MinReadySeconds: pulumi.Int(s.SettleSeconds),
			Strategy: deploymentStrategy(dispatchStrategy{
				strategyType:  dispatchStrategyRollingUpdate,
				rollingUpdate: &dispatchRollingUpdate{maxUnavailable: s.MaxUnavailable, maxSurge: s.MaxSurge},
			}),
			Selector: &metav1.LabelSelectorArgs{MatchLabels: pods},
			Template: corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{Labels: pods},
				Spec:     fanoutPod(s, fanoutEnv(name, args, s)),
			},
		},
	}, append(child, pulumi.DependsOn([]pulumi.Resource{account}))...); err != nil {
		return err
	}
	if _, err := networkPolicy(ctx, s.Name, s.namespace, s.selector(), networkingv1.NetworkPolicyIngressRuleArray{
		ingressFrom(s.HealthPort, namespacePeers(s.metricsNamespaces)),
	}, child...); err != nil {
		return err
	}
	if _, err := policyv1.NewPodDisruptionBudget(ctx, s.Name, &policyv1.PodDisruptionBudgetArgs{
		Metadata: objectMeta(s.Name, s.namespace),
		Spec: &policyv1.PodDisruptionBudgetSpecArgs{
			MaxUnavailable: pulumi.Int(1),
			Selector:       &metav1.LabelSelectorArgs{MatchLabels: pods},
		},
	}, child...); err != nil {
		return err
	}
	_, err = apiextensions.NewCustomResource(ctx, s.Name, &apiextensions.CustomResourceArgs{
		ApiVersion: pulumi.String("monitoring.googleapis.com/v1"), Kind: pulumi.String("PodMonitoring"),
		Metadata: objectMeta(s.Name, s.namespace),
		OtherFields: kubernetes.UntypedArgs{"spec": pulumi.Map{
			"selector":  pulumi.Map{"matchLabels": pods},
			"endpoints": pulumi.Array{pulumi.Map{"port": pulumi.String(fanoutHealthPortName), "interval": pulumi.String("30s")}},
		}},
	}, child...)
	return err
}
