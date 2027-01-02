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

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	envoyLoginRoutesPortName = "routes"
	envoyLoginHealthPortName = "health"
	envoyLoginSeedDir        = "/var/run/secrets/envoy-login"
	envoyLoginSeedMode       = 0o440
	envoyLoginRecordsDir     = "/etc/envoy-login"
	envoyLoginRecordsFile    = "program-records.json"
)

func (s envoyLoginSettings) selector() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "envoy-login",
		"app.kubernetes.io/instance":  s.release,
		"app.kubernetes.io/component": "login",
	}
}

func envoyLoginKubeconfig(name string, args *EnvoyLoginArgs) pulumi.StringOutput {
	component := envoyLoginType + " " + name
	if g := args.GkeCluster; g != nil {
		return clusteredHubGkeKubeconfig(component, g)
	}
	return refuseDispatchSeedInSecret(args.Kubeconfig, component, "kubeconfig")
}

func envoyLoginEnv(name string, args *EnvoyLoginArgs, s envoyLoginSettings) corev1.EnvVarArrayOutput {
	native := args.NativeNatsUrls
	if native == nil {
		native = pulumi.StringArray{}
	}
	return pulumi.All(args.NatsUrls, native, pulumi.StringMap(args.Settings)).ApplyT(func(values []any) ([]corev1.EnvVar, error) {
		natsURLs, _ := values[0].([]string)
		nativeURLs, _ := values[1].([]string)
		settings, _ := values[2].(map[string]string)
		files := core.EnvoyLoginFiles{
			SeedDir:   envoyLoginSeedDir,
			TokenPath: func(token core.EnvoyLoginToken) string { return natsCredentialDir + "/" + token.File },
		}
		if s.programRecords != nil {
			files.ProgramRecords = envoyLoginRecordsDir + "/" + envoyLoginRecordsFile
		}
		env, err := s.Env(natsURLs, nativeURLs, settings, files)
		if err == nil {
			err = s.checkOwnCut(settings["BROKER_NATS_SERVICES"])
		}
		if err == nil {
			err = s.refuseEnvExpansion(env)
		}
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", envoyLoginType, name, err)
		}
		return s.envVars(env), nil
	}).(corev1.EnvVarArrayOutput)
}

func (s envoyLoginSettings) checkOwnCut(services string) error {
	var other string
	for _, entry := range strings.Fields(services) {
		if !strings.HasPrefix(entry, natsgrant.KindConnectionCut+"/") {
			continue
		}
		_, named, _ := strings.Cut(entry, "=")
		account, _, _ := strings.Cut(named, "=")
		if account == s.account() {
			return nil
		}
		other = entry
	}
	if other == "" {
		return nil
	}
	return core.InputErrorf("settings", "settings.BROKER_NATS_SERVICES has the entry %q and none for %s: the login ends connections with this account, and only such an entry gives it that right", other, s.account())
}

func (s envoyLoginSettings) refuseEnvExpansion(env []core.EnvoyLoginSetting) error {
	for _, setting := range env {
		if strings.Contains(setting.Value, "$(") || strings.Contains(setting.Value, "$$") {
			name := s.Input(setting.Name)
			input, _, _ := strings.Cut(name, ".")
			return core.InputErrorf(input, "%s holds $( or $$ (not echoed), which Kubernetes replaces in the settings of a pod", name)
		}
	}
	return nil
}

func (s envoyLoginSettings) envVars(settings []core.EnvoyLoginSetting) []corev1.EnvVar {
	env := make([]corev1.EnvVar, 0, len(settings))
	for _, setting := range settings {
		variable := corev1.EnvVar{Name: setting.Name}
		if setting.SecretEntry != "" {
			variable.ValueFrom = &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
				Name: pulumi.StringRef(s.secretName), Key: setting.SecretEntry,
			}}
		} else {
			variable.Value = pulumi.StringRef(setting.Value)
		}
		env = append(env, variable)
	}
	return env
}

func (s envoyLoginSettings) volumes() corev1.VolumeArray {
	tokens := make(corev1.VolumeProjectionArray, 0, len(s.Tokens))
	for _, token := range s.Tokens {
		tokens = append(tokens, corev1.VolumeProjectionArgs{ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{
			Audience: pulumi.String(token.Audience), ExpirationSeconds: pulumi.Int(natsTokenSeconds), Path: pulumi.String(token.File),
		}})
	}
	var seeds corev1.KeyToPathArray
	for _, entry := range core.EnvoyLoginSeedFiles() {
		seeds = append(seeds, corev1.KeyToPathArgs{Key: pulumi.String(entry), Path: pulumi.String(entry)})
	}
	volumes := corev1.VolumeArray{
		corev1.VolumeArgs{Name: pulumi.String("tokens"), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: tokens}},
		corev1.VolumeArgs{Name: pulumi.String("seeds"), Secret: &corev1.SecretVolumeSourceArgs{
			SecretName: pulumi.String(s.secretName), DefaultMode: pulumi.Int(envoyLoginSeedMode), Items: seeds,
		}},
	}
	if r := s.programRecords; r != nil {
		volumes = append(volumes, corev1.VolumeArgs{Name: pulumi.String("program-records"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{
			Name:  pulumi.String(r.ConfigMapName),
			Items: corev1.KeyToPathArray{corev1.KeyToPathArgs{Key: pulumi.String(r.Key), Path: pulumi.String(envoyLoginRecordsFile)}},
		}})
	}
	return volumes
}

func (s envoyLoginSettings) volumeMounts() corev1.VolumeMountArray {
	mounts := corev1.VolumeMountArray{
		corev1.VolumeMountArgs{Name: pulumi.String("tokens"), MountPath: pulumi.String(natsCredentialDir), ReadOnly: pulumi.Bool(true)},
		corev1.VolumeMountArgs{Name: pulumi.String("seeds"), MountPath: pulumi.String(envoyLoginSeedDir), ReadOnly: pulumi.Bool(true)},
	}
	if s.programRecords != nil {
		mounts = append(mounts, corev1.VolumeMountArgs{Name: pulumi.String("program-records"), MountPath: pulumi.String(envoyLoginRecordsDir), ReadOnly: pulumi.Bool(true)})
	}
	return mounts
}

func envoyLoginPod(s envoyLoginSettings, env corev1.EnvVarArrayOutput) corev1.PodSpecArgs {
	security := restrictedPodSecurity(clusteredHubTailnetUID)
	security.FsGroup = pulumi.Int(clusteredHubTailnetUID)
	pod := corev1.PodSpecArgs{
		ServiceAccountName:            pulumi.String(s.Name),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(s.GraceSeconds),
		SecurityContext:               security,
		TopologySpreadConstraints:     eventStoreSpread(s.selector(), min(s.Replicas, 3)),
		Containers: corev1.ContainerArray{corev1.ContainerArgs{
			Name: pulumi.String("login"), Image: pulumi.String(s.Image),
			Command: pulumi.ToStringArray(s.Command),
			Env:     env,
			Ports: corev1.ContainerPortArray{
				corev1.ContainerPortArgs{Name: pulumi.String(envoyLoginRoutesPortName), ContainerPort: pulumi.Int(s.RoutesPort)},
				corev1.ContainerPortArgs{Name: pulumi.String(envoyLoginHealthPortName), ContainerPort: pulumi.Int(s.HealthPort)},
			},
			Resources:       resources(s.CPU, s.Memory),
			VolumeMounts:    s.volumeMounts(),
			LivenessProbe:   dispatchHTTPProbe(s.HealthPort, "/livez", 10, 6, 6),
			ReadinessProbe:  dispatchHTTPProbe(s.HealthPort, "/readyz", 5, 6, 2),
			SecurityContext: restrictedContainerSecurity(),
		}},
		Volumes: s.volumes(),
	}
	if command, settings := s.Migration(); command != nil {
		migrate := make(corev1.EnvVarArray, 0, len(settings))
		for _, setting := range settings {
			migrate = append(migrate, secretEnv(setting.Name, s.secretName, setting.SecretEntry))
		}
		pod.InitContainers = corev1.ContainerArray{corev1.ContainerArgs{
			Name: pulumi.String("migrate"), Image: pulumi.String(s.Image),
			Command: pulumi.ToStringArray(command), Env: migrate,
			Resources: resources(s.CPU, s.Memory), SecurityContext: restrictedContainerSecurity(),
		}}
	}
	return pod
}

func newEnvoyLoginKubernetes(ctx *pulumi.Context, comp *EnvoyLogin, name string, args *EnvoyLoginArgs, s envoyLoginSettings) error {
	provider, err := kubernetes.NewProvider(ctx, s.Name+"-kubernetes", &kubernetes.ProviderArgs{
		Kubeconfig:            envoyLoginKubeconfig(name, args),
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
				Spec:     envoyLoginPod(s, envoyLoginEnv(name, args, s)),
			},
		},
	}, append(child, pulumi.DependsOn([]pulumi.Resource{account}))...); err != nil {
		return err
	}
	if _, err := corev1.NewService(ctx, s.Name, &corev1.ServiceArgs{
		Metadata: objectMeta(s.Name, s.namespace),
		Spec: &corev1.ServiceSpecArgs{
			Selector: pods,
			Ports: corev1.ServicePortArray{corev1.ServicePortArgs{
				Name: pulumi.String(envoyLoginRoutesPortName), Port: pulumi.Int(s.RoutesPort), TargetPort: pulumi.Int(s.RoutesPort),
			}},
		},
	}, child...); err != nil {
		return err
	}
	ingress := networkingv1.NetworkPolicyIngressRuleArray{ingressFrom(s.HealthPort, namespacePeers(s.metricsNamespaces))}
	if len(s.routesNamespaces) > 0 {
		ingress = append(ingress, ingressFrom(s.RoutesPort, namespacePeers(s.routesNamespaces)))
	}
	if _, err := networkPolicy(ctx, s.Name, s.namespace, s.selector(), ingress, child...); err != nil {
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
			"endpoints": pulumi.Array{pulumi.Map{"port": pulumi.String(envoyLoginHealthPortName), "interval": pulumi.String("30s")}},
		}},
	}, child...)
	return err
}
