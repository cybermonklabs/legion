package gcp

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"

	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	"github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apiextensions"
	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	policyv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/policy/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

func newGoogleBroker(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings) error {
	var namespace []pulumi.Resource
	if !s.ExistingNamespace {
		ns, err := corev1.NewNamespace(ctx, s.logical("namespace"), &corev1.NamespaceArgs{
			Metadata: &metav1.ObjectMetaArgs{Name: pulumi.String(s.Namespace)},
		}, s.options(comp, "namespace", pulumi.Protect(true), pulumi.RetainOnDelete(true))...)
		if err != nil {
			return err
		}
		namespace = append(namespace, ns)
	}
	sa, err := corev1.NewServiceAccount(ctx, s.logical("serviceAccount"), &corev1.ServiceAccountArgs{
		Metadata: objectMeta(s.physical("serviceAccount"), s.Namespace),
	}, s.options(comp, "serviceAccount", pulumi.Protect(true), pulumi.RetainOnDelete(true), pulumi.DependsOn(namespace))...)
	if err != nil {
		return err
	}
	principal := s.principal(sa)
	grants, err := registerGoogleBrokerGrants(ctx, comp, s, principal)
	if err != nil {
		return err
	}
	key, keyWaits, err := registerGoogleBrokerKey(ctx, comp, s)
	if err != nil {
		return err
	}
	database, err := registerGoogleBrokerDatabase(ctx, comp, s, namespace)
	if err != nil {
		return err
	}
	labels := map[string]string{"app": s.physical("deployment")}
	selector := &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(labels)}
	policyWaits, err := googleBrokerPolicies(ctx, comp, s, selector, database.privateCIDR, namespace)
	if err != nil {
		return err
	}
	tls, err := googleBrokerTLSConfig(ctx, comp, s, namespace)
	if err != nil {
		return err
	}
	files, err := googleBrokerFiles(ctx, comp, s, namespace)
	if err != nil {
		return err
	}
	if database.urlDigest != nil {
		files.annotations["envoy-infra/database-url-sha256"] = database.urlDigest
	}
	if version := s.database.ExistingURLSecretVersion; version != nil {
		files.annotations["envoy-infra/database-url-secret-version"] = version
	}

	waits := slices.Concat(namespace, []pulumi.Resource{sa}, grants, keyWaits, database.waits, policyWaits, files.waits, tls.waits)
	app, err := appsv1.NewDeployment(ctx, s.logical("deployment"), &appsv1.DeploymentArgs{
		Metadata: objectMeta(s.physical("deployment"), s.Namespace),
		Spec: &appsv1.DeploymentSpecArgs{
			Replicas: pulumi.Int(s.replicas), Selector: selector, MinReadySeconds: pulumi.Int(30),
			Strategy: &appsv1.DeploymentStrategyArgs{Type: pulumi.String("RollingUpdate"), RollingUpdate: &appsv1.RollingUpdateDeploymentArgs{
				MaxSurge: pulumi.Int(1), MaxUnavailable: pulumi.Int(0),
			}},
			Template: &corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{Labels: pulumi.ToStringMap(labels), Annotations: files.annotations},
				Spec:     googleBrokerPod(s, key, database, tls, files, selector),
			},
		},
	}, s.options(comp, "deployment", pulumi.DependsOn(waits))...)
	if err != nil {
		return err
	}
	if _, err := policyv1.NewPodDisruptionBudget(ctx, s.logical("availabilityBudget"), &policyv1.PodDisruptionBudgetArgs{
		Metadata: objectMeta(s.physical("availabilityBudget"), s.Namespace),
		Spec:     &policyv1.PodDisruptionBudgetSpecArgs{MaxUnavailable: pulumi.Int(1), Selector: selector},
	}, s.options(comp, "availabilityBudget", pulumi.DependsOn(namespace))...); err != nil {
		return err
	}
	entrance, err := googleBrokerEntrance(ctx, comp, s, labels, app, tls.waits)
	if err != nil {
		return err
	}
	if err := registerGoogleBrokerMonitoring(ctx, comp, s, labels, namespace, entrance); err != nil {
		return err
	}

	comp.URL = pulumi.String(s.origin).ToStringOutput()
	comp.KeyName, comp.SecretPrefix = key, pulumi.String(s.prefix).ToStringOutput()
	comp.DatabaseInstanceName, comp.DatabaseName = database.instance, pulumi.String(s.database.DatabaseName).ToStringOutput()
	comp.WorkloadPrincipal = principal
	comp.ProxyURL = pulumi.String(files.proxyURL).ToStringOutput()
	comp.CAConfigMapName = pulumi.String(files.caConfigMapName).ToStringOutput()
	comp.CACertificate = files.caCertificate
	return nil
}

type googleBrokerMountedFiles struct {
	volumes                   corev1.VolumeArray
	mounts                    corev1.VolumeMountArray
	init                      corev1.ContainerArray
	annotations               pulumi.StringMap
	waits                     []pulumi.Resource
	proxyURL, caConfigMapName string
	caCertificate             pulumi.StringOutput
}

func (f *googleBrokerMountedFiles) add(volume *corev1.VolumeArgs, name, path string) {
	f.volumes = append(f.volumes, volume)
	f.mounts = append(f.mounts, &corev1.VolumeMountArgs{Name: pulumi.String(name), MountPath: pulumi.String(path), ReadOnly: pulumi.Bool(true)})
}

func googleBrokerFiles(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, ns []pulumi.Resource) (googleBrokerMountedFiles, error) {
	f := googleBrokerMountedFiles{annotations: pulumi.StringMap{}, caCertificate: pulumi.String("").ToStringOutput()}
	for _, mount := range s.secretManagerMounts() {
		className := s.physical(mount.class)
		selections := make([]any, 0, len(mount.files))
		for _, file := range mount.files {
			version := file.version.ToStringOutput()
			selection := version.ApplyT(func(value string) (string, error) {
				if _, err := file.secretResourceName(value); err != nil {
					return "", err
				}
				return fmt.Sprintf("- resourceName: %q\n  path: %s\n", value, file.filename), nil
			}).(pulumi.StringOutput)
			selections = append(selections, selection)
			annotation := "envoy-infra/" + mount.volume + "-version"
			if len(mount.files) > 1 {
				annotation = "envoy-infra/" + mount.volume + "-" + file.filename + "-version"
			}
			f.annotations[annotation] = version
		}
		class, err := apiextensions.NewCustomResource(ctx, s.logical(mount.class), &apiextensions.CustomResourceArgs{
			ApiVersion: pulumi.String("secrets-store.csi.x-k8s.io/v1"), Kind: pulumi.String("SecretProviderClass"),
			Metadata: objectMeta(className, s.Namespace),
			OtherFields: kubernetes.UntypedArgs{"spec": pulumi.Map{
				"provider": pulumi.String("gke"), "parameters": pulumi.Map{"secrets": pulumi.Sprintf(strings.Repeat("%s", len(selections)), selections...)},
			}},
		}, s.options(comp, mount.class, pulumi.DependsOn(ns))...)
		if err != nil {
			return f, err
		}
		f.waits = append(f.waits, class)
		f.add(&corev1.VolumeArgs{Name: pulumi.String(mount.volume), Csi: &corev1.CSIVolumeSourceArgs{
			Driver: pulumi.String("secrets-store-gke.csi.k8s.io"), ReadOnly: pulumi.Bool(true),
			VolumeAttributes: pulumi.StringMap{"secretProviderClass": pulumi.String(className)},
		}}, mount.volume, mount.dir)
	}
	profiles := s.Profiles
	if s.Airlock != nil {
		profiles = s.Airlock.Profiles
	}
	if profiles != nil {
		if err := googleBrokerProfilesFile(ctx, comp, s, profiles, &f, ns); err != nil {
			return f, err
		}
	}
	if a := s.Airlock; a != nil {
		if err := googleBrokerAirlockFiles(ctx, comp, s, a, &f, ns); err != nil {
			return f, err
		}
	}
	var tokens corev1.VolumeProjectionArray
	for _, token := range []struct{ name, audience string }{{"project-access", s.ProjectAccessAudience}, {"envoy", s.EnvoyAudience}} {
		if token.audience != "" {
			tokens = append(tokens, &corev1.VolumeProjectionArgs{ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{
				Audience: pulumi.String(token.audience), Path: pulumi.String(token.name), ExpirationSeconds: pulumi.Int(3600),
			}})
		}
	}
	if len(tokens) != 0 {
		f.add(&corev1.VolumeArgs{Name: pulumi.String("broker-tokens"), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: tokens}}, "broker-tokens", googleBrokerTokenPath)
	}
	if s.env["BROKER_AZURE_LOGIN_SECRET"] != "" {
		const volume = "azure-identity-token"
		f.add(&corev1.VolumeArgs{Name: pulumi.String(volume), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: corev1.VolumeProjectionArray{
			&corev1.VolumeProjectionArgs{ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{
				Audience: pulumi.String("api://AzureADTokenExchange"), Path: pulumi.String(volume), ExpirationSeconds: pulumi.Int(3600),
			}},
		}}}, volume, strings.TrimSuffix(secrets.DefaultAzureTokenFile, "/"+volume))
	}
	if check := s.GitHubWriteCheck; check != nil {
		googleBrokerGitHubFiles(&f, s.Image, check)
	}
	for _, mount := range s.SecretMounts {
		f.add(googleBrokerSecretVolume(mount.Name, mount.SecretName), mount.Name, mount.Path)
	}
	lockVolume := pulumi.String(googleBrokerProcessLockVolume)
	f.volumes = append(f.volumes, &corev1.VolumeArgs{Name: lockVolume, EmptyDir: &corev1.EmptyDirVolumeSourceArgs{}})
	f.mounts = append(f.mounts, &corev1.VolumeMountArgs{Name: lockVolume, MountPath: pulumi.String(googleBrokerProcessLockDir)})
	return f, nil
}

func googleBrokerProfilesFile(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, content pulumi.StringInput, f *googleBrokerMountedFiles, ns []pulumi.Resource) error {
	profilesName := s.physical("airlockProfiles")
	profiles, err := corev1.NewConfigMap(ctx, s.logical("airlockProfiles"), &corev1.ConfigMapArgs{
		Metadata: objectMeta(profilesName, s.Namespace), Data: pulumi.StringMap{"profiles.json": content},
	}, s.options(comp, "airlockProfiles", pulumi.DependsOn(ns))...)
	if err != nil {
		return err
	}
	f.waits = append(f.waits, profiles)
	f.annotations["envoy-infra/profiles-sha256"] = googleBrokerDigest(content)
	f.add(&corev1.VolumeArgs{Name: pulumi.String("profiles"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: pulumi.String(profilesName)}}, "profiles", googleBrokerProfilesDir)
	return nil
}

func googleBrokerAirlockFiles(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, a *SecretsBrokerAirlockArgs, f *googleBrokerMountedFiles, ns []pulumi.Resource) error {
	caName := cmp.Or(a.ExistingCASecret, s.physical("airlockCA"))
	checked := a.CACertificate.ToStringOutput().ApplyT(googleBrokerCertificateBundle).(pulumi.StringOutput)
	certificate := pulumi.Unsecret(checked).(pulumi.StringOutput)
	if a.CAPrivateKey != nil {
		ca, err := corev1.NewSecret(ctx, s.logical("airlockCA"), &corev1.SecretArgs{
			Metadata: objectMeta(caName, s.Namespace), Type: pulumi.String("kubernetes.io/tls"),
			StringData: pulumi.StringMap{"tls.crt": certificate, "tls.key": pulumi.ToSecret(a.CAPrivateKey).(pulumi.StringOutput)},
		}, s.options(comp, "airlockCA", pulumi.Protect(true), pulumi.DependsOn(ns))...)
		if err != nil {
			return err
		}
		f.waits = append(f.waits, ca)
	}
	caConfigMapName := s.physical("airlockPublicCA")
	caConfig, err := corev1.NewConfigMap(ctx, s.logical("airlockPublicCA"), &corev1.ConfigMapArgs{
		Metadata: objectMeta(caConfigMapName, cmp.Or(a.CAConfigNamespace, s.Namespace)),
		Data:     pulumi.StringMap{"ca.crt": certificate},
	}, s.options(comp, "airlockPublicCA", pulumi.DependsOn(ns))...)
	if err != nil {
		return err
	}
	f.waits = append(f.waits, caConfig)
	f.proxyURL, f.caConfigMapName, f.caCertificate = a.ProxyURL, caConfigMapName, certificate
	f.annotations["envoy-infra/airlock-ca-sha256"] = googleBrokerDigest(certificate)
	f.add(googleBrokerSecretVolume("airlock-ca", caName), "airlock-ca", googleBrokerCAPath)
	return nil
}

func googleBrokerGitHubFiles(f *googleBrokerMountedFiles, image string, check *SecretsBrokerGitHubWriteCheckArgs) {
	const input, rules = "github-write-check-input", "github-write-check-rules"
	f.volumes = append(f.volumes, &corev1.VolumeArgs{Name: pulumi.String(input), Secret: &corev1.SecretVolumeSourceArgs{
		SecretName: pulumi.String(check.RulesSecretName),
		Items:      corev1.KeyToPathArray{&corev1.KeyToPathArgs{Key: pulumi.String("gitleaks.toml"), Path: pulumi.String("gitleaks.toml")}},
	}})
	f.add(&corev1.VolumeArgs{Name: pulumi.String(rules), EmptyDir: &corev1.EmptyDirVolumeSourceArgs{Medium: pulumi.String("Memory")}}, rules, googleBrokerGitHubRulesPath)
	f.init = append(f.init, &corev1.ContainerArgs{
		Name: pulumi.String("stage-github-write-check"), Image: pulumi.String(image),
		Command:         pulumi.ToStringArray([]string{"/bin/sh", "-ec", "install -m 0400 /input/gitleaks.toml /rules/gitleaks.toml"}),
		SecurityContext: googleBrokerContainerSecurity(65532), Resources: googleBrokerResources("100m", "32Mi"),
		VolumeMounts: corev1.VolumeMountArray{
			&corev1.VolumeMountArgs{Name: pulumi.String(input), MountPath: pulumi.String("/input"), ReadOnly: pulumi.Bool(true)},
			&corev1.VolumeMountArgs{Name: pulumi.String(rules), MountPath: pulumi.String("/rules")},
		},
	})
	if check.RulesSecretVersion != nil {
		f.annotations["envoy-infra/github-write-check-rules-version"] = check.RulesSecretVersion
	}
}

func googleBrokerDigest(input pulumi.StringInput) pulumi.StringOutput {
	return input.ToStringOutput().ApplyT(func(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }).(pulumi.StringOutput)
}

func googleBrokerSecretVolume(name, secret string) *corev1.VolumeArgs {
	return &corev1.VolumeArgs{Name: pulumi.String(name), Secret: &corev1.SecretVolumeSourceArgs{SecretName: pulumi.String(secret)}}
}

const googleBrokerLoadExchangeAccounts = `set -eu
BROKER_EXCHANGE_ACCOUNTS=$(cat "$1")
case "$BROKER_EXCHANGE_ACCOUNTS" in
    *[![:space:]]*) ;;
    *) printf '%s\n' 'The pinned broker exchange accounts file is blank.' >&2; exit 1 ;;
esac
export BROKER_EXCHANGE_ACCOUNTS
exec envoy-broker
`

func googleBrokerPod(s googleBrokerSettings, key pulumi.StringOutput, db googleBrokerDatabase, tls googleBrokerTLSResources, f googleBrokerMountedFiles, selector *metav1.LabelSelectorArgs) *corev1.PodSpecArgs {
	env := make(corev1.EnvVarArray, 0, len(s.env)+2)
	for _, name := range slices.Sorted(maps.Keys(s.env)) {
		value := strings.ReplaceAll(s.env[name], "$", "$$")
		env = append(env, &corev1.EnvVarArgs{Name: pulumi.String(name), Value: pulumi.String(value)})
	}
	databaseEnv := secretEnv(googleBrokerDatabaseEnv, db.urlSecret, googleBrokerDatabaseEnv)
	env = append(env, &databaseEnv, &corev1.EnvVarArgs{Name: pulumi.String("BROKER_SECRETS_KMS_KEY_NAME"), Value: key})
	ports := corev1.ContainerPortArray{
		&corev1.ContainerPortArgs{Name: pulumi.String("http"), ContainerPort: pulumi.Int(googleBrokerAPI)},
		&corev1.ContainerPortArgs{Name: pulumi.String("metrics"), ContainerPort: pulumi.Int(googleBrokerMetrics)},
	}
	if s.Airlock != nil {
		port := googleBrokerProxy
		if len(s.PodTLSProxyProtocolCIDRs) != 0 {
			port = googleBrokerProxyLocal
		}
		ports = append(ports, &corev1.ContainerPortArgs{Name: pulumi.String("airlock"), ContainerPort: pulumi.Int(port)})
	}
	command := pulumi.StringArray{pulumi.String("envoy-broker")}
	if s.ExchangeAccountsSecretVersion != nil {
		command = pulumi.ToStringArray([]string{"/bin/sh", "-c", googleBrokerLoadExchangeAccounts, "broker-exchange-accounts",
			googleBrokerExchangeDir + "/" + googleBrokerExchangeFile})
	}
	const (
		preStopSeconds      = 5
		markDrainingSeconds = 10
		shutdownSeconds     = 60
		unregisterSeconds   = 15
		natsStopSeconds     = 20
	)
	grace := preStopSeconds + markDrainingSeconds + googleBrokerDrainSeconds + shutdownSeconds + unregisterSeconds
	if s.NATS != nil {
		grace += natsStopSeconds
	}
	broker := &corev1.ContainerArgs{
		Name: pulumi.String("envoy-broker"), Image: pulumi.String(s.Image), Command: command,
		Env: env, Ports: ports, VolumeMounts: f.mounts,
		StartupProbe:    googleBrokerHTTPProbe(googleBrokerLive, googleBrokerMetrics, 5, 180),
		LivenessProbe:   googleBrokerHTTPProbe(googleBrokerLive, googleBrokerMetrics, 10, 3),
		ReadinessProbe:  googleBrokerHTTPProbe(googleBrokerReady, googleBrokerAPI, 5, 2),
		Lifecycle:       &corev1.LifecycleArgs{PreStop: &corev1.LifecycleHandlerArgs{Sleep: &corev1.SleepActionArgs{Seconds: pulumi.Int(preStopSeconds)}}},
		SecurityContext: googleBrokerContainerSecurity(65532), Resources: googleBrokerResources("500m", "512Mi"),
	}
	proxy := &corev1.ContainerArgs{
		Name: pulumi.String("cloud-sql-proxy"), Image: pulumi.String(s.CloudSqlProxyImage), RestartPolicy: pulumi.String("Always"),
		Args: pulumi.StringArray{pulumi.String("--private-ip"), pulumi.String("--structured-logs"), pulumi.String("--address=127.0.0.1"), pulumi.String("--port=5432"),
			pulumi.String("--health-check"), pulumi.String("--http-address=0.0.0.0"), pulumi.String("--http-port=9801"), db.connection},
		StartupProbe:    googleBrokerHTTPProbe("/startup", 9801, 5, 60),
		SecurityContext: googleBrokerContainerSecurity(65532), Resources: googleBrokerResources("250m", "256Mi"),
	}
	init := corev1.ContainerArray{proxy}
	if tls.container != nil {
		init = append(init, tls.container)
	}
	init = append(init, f.init...)
	pod := &corev1.PodSpecArgs{
		ServiceAccountName: pulumi.String(s.physical("serviceAccount")), AutomountServiceAccountToken: pulumi.Bool(false),
		SecurityContext:               &corev1.PodSecurityContextArgs{SeccompProfile: &corev1.SeccompProfileArgs{Type: pulumi.String("RuntimeDefault")}},
		TerminationGracePeriodSeconds: pulumi.Int(grace), Containers: corev1.ContainerArray{broker}, InitContainers: init,
		Volumes: slices.Concat(f.volumes, tls.volumes),
		TopologySpreadConstraints: corev1.TopologySpreadConstraintArray{&corev1.TopologySpreadConstraintArgs{
			MaxSkew: pulumi.Int(1), TopologyKey: pulumi.String("topology.kubernetes.io/zone"),
			WhenUnsatisfiable: pulumi.String("ScheduleAnyway"), LabelSelector: selector,
		}},
	}
	if s.PriorityClassName != "" {
		pod.PriorityClassName = pulumi.String(s.PriorityClassName)
	}
	return pod
}

func googleBrokerHTTPProbe(path string, port, period, failures int) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		HttpGet:       &corev1.HTTPGetActionArgs{Path: pulumi.String(path), Port: pulumi.Int(port)},
		PeriodSeconds: pulumi.Int(period), FailureThreshold: pulumi.Int(failures), TimeoutSeconds: pulumi.Int(3),
	}
}

func googleBrokerContainerSecurity(uid int) *corev1.SecurityContextArgs {
	security := restrictedContainerSecurity()
	security.RunAsUser, security.RunAsNonRoot = pulumi.Int(uid), pulumi.Bool(true)
	return security
}

func googleBrokerResources(cpu, memory string) *corev1.ResourceRequirementsArgs {
	return &corev1.ResourceRequirementsArgs{Requests: pulumi.StringMap{"cpu": pulumi.String(cpu), "memory": pulumi.String(memory)}}
}

func googleBrokerPolicies(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, selector *metav1.LabelSelectorArgs, privateCIDR pulumi.StringInput, ns []pulumi.Resource) ([]pulumi.Resource, error) {
	peers := ipBlockPeers(slices.Concat(s.IngressCIDRs, s.PodTLSProxyProtocolCIDRs))
	if s.IngressNamespace != "" {
		peers = append(peers, namespacePeers([]string{s.IngressNamespace})...)
	}
	api := googleBrokerAPI
	if s.PodTLSImage != "" {
		api = googleBrokerTLS
	}
	ingress := networkingv1.NetworkPolicyIngressRuleArray{ingressFrom(api, peers), ingressFrom(googleBrokerMetrics, namespacePeers(s.MetricsNamespaces))}
	if s.TrustedProxy != nil {
		ingress = append(ingress, ingressFrom(googleBrokerTrustedTLS, networkingv1.NetworkPolicyPeerArray{googleBrokerPodPeer(*s.TrustedProxy)}))
	}
	if s.Airlock != nil {
		proxyPeers := ipBlockPeers(s.PodTLSProxyProtocolCIDRs)
		if len(proxyPeers) == 0 {
			proxyPeers = append(namespacePeers(s.Airlock.ClientNamespaces), ipBlockPeers(s.Airlock.ClientCIDRs)...)
			if s.TrustedProxy != nil {
				proxyPeers = append(proxyPeers, googleBrokerPodPeer(*s.TrustedProxy))
			}
		}
		if len(proxyPeers) != 0 {
			ingress = append(ingress, ingressFrom(googleBrokerProxy, proxyPeers))
		}
	}
	if s.Edge != nil {
		ingress = append(ingress, ingressFrom(googleBrokerEdgeTLS, ipBlockPeers(s.Edge.IngressCIDRs)))
	}
	in, err := networkingv1.NewNetworkPolicy(ctx, s.logical("ingressPolicy"), &networkingv1.NetworkPolicyArgs{
		Metadata: objectMeta(s.physical("ingressPolicy"), s.Namespace),
		Spec:     &networkingv1.NetworkPolicySpecArgs{PodSelector: selector, PolicyTypes: pulumi.ToStringArray([]string{"Ingress"}), Ingress: ingress},
	}, s.options(comp, "ingressPolicy", pulumi.DependsOn(ns))...)
	if err != nil {
		return nil, err
	}
	blocked := slices.Concat([]string{"10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16"}, s.BlockedCIDRs)
	if s.Airlock != nil {
		blocked = append(blocked, s.Airlock.ClusterRanges...)
	}
	publicHTTPS := networkingv1.NetworkPolicyPeerArray{&networkingv1.NetworkPolicyPeerArgs{
		IpBlock: &networkingv1.IPBlockArgs{Cidr: pulumi.String("0.0.0.0/0"), Except: pulumi.ToStringArray(blocked)},
	}}
	database := networkingv1.NetworkPolicyPeerArray{&networkingv1.NetworkPolicyPeerArgs{IpBlock: &networkingv1.IPBlockArgs{Cidr: privateCIDR}}}
	dns := append(namespacePeers([]string{"kube-system"}), ipBlockPeers(s.DNSCIDRs)...)
	egress := networkingv1.NetworkPolicyEgressRuleArray{
		googleBrokerEgress(dns, "UDP", 53), googleBrokerEgress(dns, "TCP", 53),
		googleBrokerEgress(ipBlockPeers([]string{"169.254.169.254/32"}), "TCP", 80),
		googleBrokerEgress(ipBlockPeers([]string{"169.254.169.252/32"}), "TCP", 988),
		googleBrokerEgress(database, "TCP", 3307), googleBrokerEgress(publicHTTPS, "TCP", 443),
	}
	if len(s.EgressCIDRs) != 0 {
		egress = append(egress, networkingv1.NetworkPolicyEgressRuleArgs{To: ipBlockPeers(s.EgressCIDRs)})
	}
	for _, peer := range s.EgressPeers {
		ports := make(networkingv1.NetworkPolicyPortArray, 0, len(peer.Ports))
		for _, port := range peer.Ports {
			ports = append(ports, &networkingv1.NetworkPolicyPortArgs{Protocol: pulumi.String("TCP"), Port: pulumi.Int(port)})
		}
		egress = append(egress, networkingv1.NetworkPolicyEgressRuleArgs{
			To: networkingv1.NetworkPolicyPeerArray{googleBrokerPodPeer(peer.Peer)}, Ports: ports,
		})
	}
	out, err := networkingv1.NewNetworkPolicy(ctx, s.logical("egressPolicy"), &networkingv1.NetworkPolicyArgs{
		Metadata: objectMeta(s.physical("egressPolicy"), s.Namespace),
		Spec:     &networkingv1.NetworkPolicySpecArgs{PodSelector: selector, PolicyTypes: pulumi.ToStringArray([]string{"Egress"}), Egress: egress},
	}, s.options(comp, "egressPolicy", pulumi.DependsOn(ns))...)
	if err != nil {
		return nil, err
	}
	return []pulumi.Resource{in, out}, nil
}

func googleBrokerPodPeer(peer SecretsBrokerPodPeerArgs) *networkingv1.NetworkPolicyPeerArgs {
	return &networkingv1.NetworkPolicyPeerArgs{
		NamespaceSelector: &metav1.LabelSelectorArgs{MatchLabels: pulumi.StringMap{"kubernetes.io/metadata.name": pulumi.String(peer.Namespace)}},
		PodSelector:       &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(peer.PodLabels)},
	}
}

func googleBrokerEgress(peers networkingv1.NetworkPolicyPeerArray, protocol string, port int) networkingv1.NetworkPolicyEgressRuleArgs {
	return networkingv1.NetworkPolicyEgressRuleArgs{To: peers, Ports: networkingv1.NetworkPolicyPortArray{
		&networkingv1.NetworkPolicyPortArgs{Protocol: pulumi.String(protocol), Port: pulumi.Int(port)},
	}}
}
