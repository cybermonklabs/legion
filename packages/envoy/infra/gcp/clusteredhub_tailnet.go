package gcp

import (
	"strconv"

	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	policyv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/policy/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

const (
	clusteredHubTailnetGraceSeconds = 60

	clusteredHubTailnetUID = 999

	clusteredHubTailnetStateMount = "/var/lib/tailnet"
	clusteredHubTailnetServeMount = "/etc/tailscale"
	clusteredHubTailnetServeFile  = "serve.json"
	clusteredHubTailnetAuthKeyKey = "TS_AUTHKEY"

	clusteredHubTailscaleCPU     = "250m"
	clusteredHubTailscaleMemory  = "512Mi"
	clusteredHubAdvertiserCPU    = "50m"
	clusteredHubAdvertiserMemory = "64Mi"
)

func clusteredHubTailnetHost(s clusteredHubSettings) tailnetServiceHost {
	host := tailnetServiceHost{
		paths:        tailnetServicePaths{mount: clusteredHubTailnetStateMount},
		name:         s.tailnet.serviceName,
		identity:     s.tailnet.identity,
		tags:         s.tailnet.tags,
		serveConfig:  clusteredHubTailnetServeMount + "/" + clusteredHubTailnetServeFile,
		graceSeconds: clusteredHubTailnetGraceSeconds,
	}
	if s.tailnet.identity == nil {
		host.authKeySecret = clusteredHubTailnetName(s.name) + "-authkey"
		host.authKeyKey = clusteredHubTailnetAuthKeyKey
	}
	return host
}

func clusteredHubServeConfig(s clusteredHubSettings) string {
	return tailnetServeTCP(s.tailnet.serviceName, []tailnetTCPForward{
		{port: natsPort, target: clusterLocal(s.serviceName, s.namespace) + ":" + strconv.Itoa(natsPort)},
		{port: core.DefaultListenerPort, target: clusterLocal(clusteredHubListenerName(s.name), s.namespace) + ":" + strconv.Itoa(core.DefaultListenerPort)},
	})
}

func clusteredHubTailnetPod(s clusteredHubSettings) corev1.PodSpecArgs {
	t := s.tailnet
	host := clusteredHubTailnetHost(s)
	name := clusteredHubTailnetName(s.name)
	hosts := clusteredHubTailnetSelector(s.name)
	stateMount := corev1.VolumeMountArgs{Name: pulumi.String("state"), MountPath: pulumi.String(host.paths.mount)}
	spread := func(key string) corev1.TopologySpreadConstraintArgs {
		return corev1.TopologySpreadConstraintArgs{
			TopologyKey: pulumi.String(key), MaxSkew: pulumi.Int(1), WhenUnsatisfiable: pulumi.String("DoNotSchedule"),
			LabelSelector: &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(hosts)},
		}
	}
	zone := spread("topology.kubernetes.io/zone")
	zone.MinDomains = pulumi.Int(min(t.replicas, 3))
	pod := corev1.PodSpecArgs{
		ServiceAccountName:            pulumi.String(name),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(clusteredHubTailnetGraceSeconds),
		SecurityContext:               restrictedPodSecurity(clusteredHubTailnetUID),
		TopologySpreadConstraints:     corev1.TopologySpreadConstraintArray{zone, spread("kubernetes.io/hostname")},
		InitContainers: corev1.ContainerArray{corev1.ContainerArgs{
			Name: pulumi.String("tailscale-state"), Image: pulumi.String(t.tailscaleImage),
			Command:         pulumi.ToStringArray([]string{"mkdir", "-p", host.paths.stateDir()}),
			Resources:       resources(clusteredHubAdvertiserCPU, clusteredHubAdvertiserMemory),
			VolumeMounts:    corev1.VolumeMountArray{stateMount},
			SecurityContext: restrictedContainerSecurity(),
		}},
		Containers: corev1.ContainerArray{
			corev1.ContainerArgs{
				Name: pulumi.String("tailscale"), Image: pulumi.String(t.tailscaleImage),
				Env:       tailnetServiceEnv(host),
				Resources: resources(clusteredHubTailscaleCPU, clusteredHubTailscaleMemory),
				VolumeMounts: corev1.VolumeMountArray{stateMount, corev1.VolumeMountArgs{
					Name: pulumi.String("serve"), MountPath: pulumi.String(clusteredHubTailnetServeMount), ReadOnly: pulumi.Bool(true),
				}},
				StartupProbe:    tailnetServiceStartup(host),
				ReadinessProbe:  tailnetServiceReadiness(host),
				LivenessProbe:   tailnetServiceLiveness(host),
				Lifecycle:       tailnetPreStop(host),
				SecurityContext: restrictedContainerSecurity(),
			},
			corev1.ContainerArgs{
				Name: pulumi.String("advertiser"), Image: pulumi.String(t.tailscaleImage),
				Command:         pulumi.ToStringArray([]string{"/bin/sh", "-c", tailnetAdvertiserScript(host)}),
				Resources:       resources(clusteredHubAdvertiserCPU, clusteredHubAdvertiserMemory),
				VolumeMounts:    corev1.VolumeMountArray{stateMount},
				SecurityContext: restrictedContainerSecurity(),
			},
		},
		Volumes: corev1.VolumeArray{
			corev1.VolumeArgs{Name: pulumi.String("state"), EmptyDir: &corev1.EmptyDirVolumeSourceArgs{}},
			corev1.VolumeArgs{Name: pulumi.String("serve"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: pulumi.String(name)}},
		},
	}
	if s.priorityClassName != "" {
		pod.PriorityClassName = pulumi.String(s.priorityClassName)
	}
	return pod
}

func newClusteredHubTailnetHosts(ctx *pulumi.Context, name string, authKey pulumi.StringInput, s clusteredHubSettings, classRead []pulumi.Resource, opts ...pulumi.ResourceOption) error {
	t := s.tailnet
	tailnetName := clusteredHubTailnetName(s.name)
	host := clusteredHubTailnetHost(s)
	dependsOn := make([]pulumi.Resource, 0, 3+len(classRead))
	if t.identity == nil {
		secret, err := corev1.NewSecret(ctx, host.authKeySecret, &corev1.SecretArgs{
			Metadata:   objectMeta(host.authKeySecret, s.namespace),
			StringData: pulumi.StringMap{host.authKeyKey: refuseClusteredHubSecret(authKey, name, "tailnetAuthKey")},
		}, opts...)
		if err != nil {
			return err
		}
		dependsOn = append(dependsOn, secret)
	}
	serve, err := corev1.NewConfigMap(ctx, tailnetName, &corev1.ConfigMapArgs{
		Metadata: objectMeta(tailnetName, s.namespace),
		Data:     pulumi.StringMap{clusteredHubTailnetServeFile: pulumi.String(clusteredHubServeConfig(s))},
	}, opts...)
	if err != nil {
		return err
	}
	account, err := corev1.NewServiceAccount(ctx, tailnetName, &corev1.ServiceAccountArgs{
		Metadata:                     tailnetIdentityAccountMeta(objectMeta(tailnetName, s.namespace), t.identity),
		AutomountServiceAccountToken: pulumi.Bool(false),
	}, opts...)
	if err != nil {
		return err
	}
	dependsOn = append(dependsOn, serve, account)
	dependsOn = append(dependsOn, classRead...)
	pods := pulumi.ToStringMap(clusteredHubTailnetSelector(s.name))
	if _, err := appsv1.NewDeployment(ctx, tailnetName, &appsv1.DeploymentArgs{
		Metadata: objectMeta(tailnetName, s.namespace),
		Spec: appsv1.DeploymentSpecArgs{
			Replicas: pulumi.Int(t.replicas),
			Strategy: deploymentStrategy(dispatchStrategy{
				strategyType:  dispatchStrategyRollingUpdate,
				rollingUpdate: &dispatchRollingUpdate{maxUnavailable: 0, maxSurge: 1},
			}),
			Selector: &metav1.LabelSelectorArgs{MatchLabels: pods},
			Template: corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{Labels: pods},
				Spec:     clusteredHubTailnetPod(s),
			},
		},
	}, append(opts, pulumi.DependsOn(dependsOn))...); err != nil {
		return err
	}
	_, err = policyv1.NewPodDisruptionBudget(ctx, tailnetName, &policyv1.PodDisruptionBudgetArgs{
		Metadata: objectMeta(tailnetName, s.namespace),
		Spec: &policyv1.PodDisruptionBudgetSpecArgs{
			MaxUnavailable: pulumi.Int(1),
			Selector:       &metav1.LabelSelectorArgs{MatchLabels: pods},
		},
	}, opts...)
	return err
}
