package gcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	apiextensions "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apiextensions"
	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	autoscalingv2 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/autoscaling/v2"
	batchv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/batch/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	policyv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/policy/v1"
	schedulingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/scheduling/v1"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

const dispatchSOCKS5Port = 1055

const (
	agentSecretsTokenName    = "agent-secrets-account-token"
	agentSecretsTokenDir     = "/var/run/secrets/dispatch"
	agentSecretsTokenFile    = agentSecretsTokenDir + "/" + agentSecretsTokenName
	agentSecretsTokenSeconds = 3600
)

const dispatchMergeBotRunnerAccount = "merge-bot-runner"

func agentSecretsTokenVolume(audience string) (corev1.VolumeMountArgs, corev1.VolumeArgs) {
	return corev1.VolumeMountArgs{Name: pulumi.String(agentSecretsTokenName), MountPath: pulumi.String(agentSecretsTokenDir), ReadOnly: pulumi.Bool(true)},
		corev1.VolumeArgs{Name: pulumi.String(agentSecretsTokenName), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: corev1.VolumeProjectionArray{
			corev1.VolumeProjectionArgs{ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{Audience: pulumi.String(audience), ExpirationSeconds: pulumi.Int(agentSecretsTokenSeconds), Path: pulumi.String(agentSecretsTokenName)}},
		}}}
}

func clusterLocal(name, namespace string) string {
	return name + "." + namespace + ".svc.cluster.local"
}

func deploymentStrategy(strategy dispatchStrategy) *appsv1.DeploymentStrategyArgs {
	args := &appsv1.DeploymentStrategyArgs{Type: pulumi.String(strategy.strategyType)}
	if rolling := strategy.rollingUpdate; rolling != nil {
		args.RollingUpdate = &appsv1.RollingUpdateDeploymentArgs{
			MaxUnavailable: pulumi.Int(rolling.maxUnavailable),
			MaxSurge:       pulumi.Int(rolling.maxSurge),
		}
	}
	return args
}

func renderKubeconfig(endpoint, ca, name string) string {
	return fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: %q
  cluster:
    server: https://%s
    certificate-authority-data: %s
contexts:
- name: %q
  context:
    cluster: %q
    user: %q
current-context: %q
users:
- name: %q
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1beta1
      command: gke-gcloud-auth-plugin
      installHint: Install gke-gcloud-auth-plugin (gcloud components install gke-gcloud-auth-plugin)
      provideClusterInfo: true
      interactiveMode: Never
`, name, endpoint, ca, name, name, name, name, name)
}

func outputString(value any) (string, error) {
	switch value := value.(type) {
	case string:
		return value, nil
	case *string:
		if value == nil {
			return "", errors.New("resolved to a nil *string")
		}
		return *value, nil
	}
	return "", fmt.Errorf("resolved to a %T, not a string", value)
}

func outputStrings(dispatch string, values []any, labels ...string) ([]string, error) {
	parts := make([]string, len(labels))
	for i, what := range labels {
		value, err := outputString(values[i])
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", dispatch, what, err)
		}
		parts[i] = value
	}
	return parts, nil
}

const safeToEvictAnnotation = "cluster-autoscaler.kubernetes.io/safe-to-evict"

const patchForceAnnotation = "pulumi.com/patchForce"

func dispatchSpread(selector *metav1.LabelSelectorArgs) (*corev1.AffinityArgs, corev1.TopologySpreadConstraintArray) {
	affinity := &corev1.AffinityArgs{PodAntiAffinity: &corev1.PodAntiAffinityArgs{
		RequiredDuringSchedulingIgnoredDuringExecution: corev1.PodAffinityTermArray{corev1.PodAffinityTermArgs{
			LabelSelector: selector,
			TopologyKey:   pulumi.String("kubernetes.io/hostname"),
		}},
	}}
	zones := corev1.TopologySpreadConstraintArray{corev1.TopologySpreadConstraintArgs{
		LabelSelector:     selector,
		TopologyKey:       pulumi.String("topology.kubernetes.io/zone"),
		MaxSkew:           pulumi.Int(1),
		MinDomains:        pulumi.Int(2),
		WhenUnsatisfiable: pulumi.String("DoNotSchedule"),
	}}
	return affinity, zones
}

func secretChecksum(secret *corev1.Secret) pulumi.StringOutput {
	return secret.Metadata.ResourceVersion().Elem()
}

func dispatchPodAnnotations(pdbMinAvailable int, secrets map[string]*corev1.Secret) pulumi.StringMap {
	annotations := make(pulumi.StringMap, len(secrets)+1)
	for name, secret := range secrets {
		annotations["checksum/"+name] = secretChecksum(secret)
	}
	if pdbMinAvailable == 0 {
		annotations[safeToEvictAnnotation] = pulumi.String("false")
	}
	return annotations
}

func answersProbe(port, periodSeconds, failureThreshold int) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		Exec: &corev1.ExecActionArgs{Command: pulumi.StringArray{
			pulumi.String("curl"), pulumi.String("-sS"), pulumi.String("-o"), pulumi.String("/dev/null"), pulumi.String("--max-time"), pulumi.String("8"),
			pulumi.String("http://127.0.0.1:" + strconv.Itoa(port) + "/livez"),
		}},
		PeriodSeconds: pulumi.Int(periodSeconds), TimeoutSeconds: pulumi.Int(9), FailureThreshold: pulumi.Int(failureThreshold),
	}
}

func readyProbe(port, periodSeconds, timeoutSeconds, failureThreshold int) *corev1.ProbeArgs {
	return dispatchHTTPProbe(port, "/healthz", periodSeconds, timeoutSeconds, failureThreshold)
}

func dispatchHTTPProbe(port int, path string, periodSeconds, timeoutSeconds, failureThreshold int) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		Exec:          &corev1.ExecActionArgs{Command: pulumi.StringArray{pulumi.String("curl"), pulumi.String("-fsS"), pulumi.String("http://127.0.0.1:" + strconv.Itoa(port) + path)}},
		PeriodSeconds: pulumi.Int(periodSeconds), TimeoutSeconds: pulumi.Int(timeoutSeconds), FailureThreshold: pulumi.Int(failureThreshold),
	}
}

func sleepPreStop(seconds int) *corev1.LifecycleArgs {
	return &corev1.LifecycleArgs{PreStop: &corev1.LifecycleHandlerArgs{
		Exec: &corev1.ExecActionArgs{Command: pulumi.StringArray{pulumi.String("sleep"), pulumi.String(strconv.Itoa(seconds))}},
	}}
}

const (
	dispatchProxyStartupPeriodSeconds  = 1
	dispatchProxyStartupTimeoutSeconds = 5
	dispatchProxyStartupFailures       = 60
	dispatchAppStartupPeriodSeconds    = 10
	dispatchAppStartupFailures         = core.DispatchStartupBudgetSeconds / dispatchAppStartupPeriodSeconds
	dispatchStepStartupSeconds         = 2
	dispatchStepStartupFailures        = 30
	providerDeploymentAwaitSeconds     = 10 * 60
)

func dispatchAppAwaitSeconds(graceSeconds int, migrateStep bool) int {
	appStartup := dispatchAppStartupPeriodSeconds * dispatchAppStartupFailures
	if migrateStep {
		appStartup = dispatchStepStartupSeconds * dispatchStepStartupFailures
	}
	return graceSeconds + max(dispatchProxyStartupPeriodSeconds, dispatchProxyStartupTimeoutSeconds)*dispatchProxyStartupFailures +
		appStartup + providerDeploymentAwaitSeconds
}

func resources(cpu, memory string) *corev1.ResourceRequirementsArgs {
	return sizedResources(cpu, memory, "")
}

func sizedResources(cpu, memory, ephemeralStorage string) *corev1.ResourceRequirementsArgs {
	values := pulumi.StringMap{"cpu": pulumi.String(cpu), "memory": pulumi.String(memory)}
	if ephemeralStorage != "" {
		values["ephemeral-storage"] = pulumi.String(ephemeralStorage)
	}
	return &corev1.ResourceRequirementsArgs{Requests: values, Limits: values}
}

func valueEnv(name, value string) corev1.EnvVarArgs {
	return corev1.EnvVarArgs{Name: pulumi.String(name), Value: pulumi.String(value)}
}

func secretEnv(name, secret, key string) corev1.EnvVarArgs {
	return corev1.EnvVarArgs{
		Name: pulumi.String(name),
		ValueFrom: &corev1.EnvVarSourceArgs{SecretKeyRef: &corev1.SecretKeySelectorArgs{
			Name: pulumi.String(secret), Key: pulumi.String(key),
		}},
	}
}

func refuseDispatchSeed(value pulumi.StringInput, dispatch, input string) pulumi.StringOutput {
	return value.ToStringOutput().ApplyT(func(v string) (string, error) {
		if bus.HoldsSeed(v) {
			return "", fmt.Errorf("%s: %w", dispatch, core.InputErrorf(input, "%w", core.SeedRefusal(input)))
		}
		return v, nil
	}).(pulumi.StringOutput)
}

var iapAudienceRule = regexp.MustCompile(`^/projects/[0-9]+/global/backendServices/[0-9]+$`)

func dispatchIAPAudience(value pulumi.StringInput, dispatch string) pulumi.StringOutput {
	return value.ToStringOutput().ApplyT(func(v string) (string, error) {
		if bus.HoldsSeed(v) {
			return "", fmt.Errorf("%s: %w", dispatch, core.InputErrorf("iapAudience", "%w", core.SeedRefusal("iapAudience")))
		}
		if !iapAudienceRule.MatchString(v) {
			return "", fmt.Errorf("%s: %w", dispatch, core.InputErrorf("iapAudience",
				"iapAudience %q must be the audience IAP signs for a load balancer's backend service, /projects/<project number>/global/backendServices/<backend service id>", v))
		}
		return v, nil
	}).(pulumi.StringOutput)
}

func dependsOnInput(in pulumi.StringInput) pulumi.ResourceOption {
	return pulumi.DependsOnInputs(in.ToStringOutput().ApplyT(func(string) []pulumi.Resource { return nil }).(pulumi.ResourceArrayOutput))
}

func refuseDispatchSecret(v, dispatch, input string) error {
	if strings.TrimSpace(v) == "" {
		return fmt.Errorf("%s: %w", dispatch, core.InputErrorf(input, "%s is blank, which no credential is", input))
	}
	if bus.HoldsSeed(v) {
		return fmt.Errorf("%s: %w", dispatch, core.InputErrorf(input, "%w", core.SeedRefusal(input)))
	}
	return nil
}

func refuseDispatchSeedInSecret(value pulumi.StringInput, dispatch, input string) pulumi.StringOutput {
	return pulumi.ToSecret(value.ToStringOutput().ApplyT(func(v string) (string, error) {
		if err := refuseDispatchSecret(v, dispatch, input); err != nil {
			return "", err
		}
		return v, nil
	})).(pulumi.StringOutput)
}

func envVars(env []string) corev1.EnvVarArray {
	values := make(corev1.EnvVarArray, 0, len(env))
	for _, item := range env {
		name, value, _ := strings.Cut(item, "=")
		values = append(values, valueEnv(name, value))
	}
	return values
}

func dispatchRoleEnv(base corev1.EnvVarArray, entry dispatchRole, budget dispatchConnectionBudget) corev1.EnvVarArray {
	capacity := len(base) + 1
	if entry.poolSizes != nil {
		capacity += len(dispatchPoolTable)
	}
	if budget.budget > 0 {
		capacity += 2
	}
	env := make(corev1.EnvVarArray, len(base), capacity)
	copy(env, base)
	env = append(env, valueEnv("DISPATCH_ROLES", entry.roles.String()))
	if entry.poolSizes != nil {
		for _, row := range &dispatchPoolTable {
			if size := row.override(entry.poolSizes); size != nil {
				env = append(env, valueEnv(row.setting, strconv.Itoa(*size)))
			}
		}
	}
	return budget.appendEnv(env)
}

func (b dispatchConnectionBudget) appendEnv(env corev1.EnvVarArray) corev1.EnvVarArray {
	if b.budget == 0 {
		return env
	}
	return append(env, valueEnv("DISPATCH_CONNECTION_BUDGET", strconv.Itoa(b.budget)),
		valueEnv("DISPATCH_CONNECTION_PROCESSES", strconv.Itoa(b.processes)))
}

const (
	dispatchAzureKeyVolume          = "azure-embed-key"
	dispatchChatTokenVolume         = "chat-token"
	dispatchLegionStateTokensVolume = "legion-state-tokens"
)

const dispatchLegionStateTokenDir = "/var/run/secrets/legion-state-tokens"

type dispatchMountedSecret struct {
	input, volume string
	files         func(*DispatchArgs) []dispatchSecretFile
}

type dispatchSecretFile struct {
	file   string
	secret pulumi.StringInput
}

func oneFile(file string, input func(*DispatchArgs) pulumi.StringInput) func(*DispatchArgs) []dispatchSecretFile {
	return func(a *DispatchArgs) []dispatchSecretFile {
		return []dispatchSecretFile{{file: file, secret: input(a)}}
	}
}

func (m dispatchMountedSecret) csiVolume(s dispatchSettings) corev1.VolumeArgs {
	return corev1.VolumeArgs{Name: pulumi.String(m.volume), Csi: &corev1.CSIVolumeSourceArgs{
		Driver: pulumi.String("secrets-store-gke.csi.k8s.io"), ReadOnly: pulumi.Bool(true), VolumeAttributes: pulumi.StringMap{"secretProviderClass": pulumi.String(s.secretClassName(m.volume))},
	}}
}

type dispatchMountedSecrets []dispatchMountedSecret

func (secrets dispatchMountedSecrets) byVolume(volume string) (dispatchMountedSecret, bool) {
	for _, m := range secrets {
		if m.volume == volume {
			return m, true
		}
	}
	return dispatchMountedSecret{}, false
}

func (s dispatchSettings) mountedSecrets() dispatchMountedSecrets {
	var mounted dispatchMountedSecrets
	if s.natsAudience == "" {
		mounted = append(mounted, dispatchMountedSecret{input: "natsSeedSecret", volume: natsSeedFile,
			files: oneFile(natsSeedFile, func(a *DispatchArgs) pulumi.StringInput { return a.NatsSeedSecret })})
	}
	if s.azure.key {
		mounted = append(mounted, dispatchMountedSecret{input: "azureEmbedKeySecret", volume: dispatchAzureKeyVolume,
			files: oneFile("key", func(a *DispatchArgs) pulumi.StringInput { return a.AzureEmbedKeySecret })})
	}
	if s.answerer.place == dispatchAnswererEndpoint {
		mounted = append(mounted, dispatchMountedSecret{input: "chatTokenSecret", volume: dispatchChatTokenVolume,
			files: oneFile("token", func(a *DispatchArgs) pulumi.StringInput { return a.ChatTokenSecret })})
	}
	if s.webSearch.key {
		mounted = append(mounted, dispatchMountedSecret{input: "webSearchKeySecret", volume: dispatchWebSearchKeyVolume,
			files: oneFile(dispatchWebSearchKeyFile, func(a *DispatchArgs) pulumi.StringInput { return a.WebSearchKeySecret })})
	}
	if len(s.legionStateTokens) > 0 {
		mounted = append(mounted, dispatchMountedSecret{input: "legionStateTokens", volume: dispatchLegionStateTokensVolume,
			files: func(a *DispatchArgs) []dispatchSecretFile {
				files := make([]dispatchSecretFile, len(a.LegionStateTokens))
				for i, token := range a.LegionStateTokens {
					files[i] = dispatchSecretFile{file: token.Project, secret: token.Secret}
				}
				return files
			}})
	}
	return mounted
}

func (s dispatchSettings) secretClassName(volume string) string {
	return s.hostname + "-" + volume
}

type dispatchAccountUIDs struct {
	app, listener                                  pulumi.StringOutput
	signInFrontendService, signInFrontendClusterIP pulumi.StringOutput
	signInFrontendPort                             pulumi.IntOutput
}

func newDispatchKubernetes(ctx *pulumi.Context, comp *Dispatch, name string, args *DispatchArgs, s dispatchSettings, cloud *dispatchCluster, database *dispatchDatabase) (dispatchAccountUIDs, error) {
	dispatch := dispatchType + " " + name
	provider, err := kubernetes.NewProvider(ctx, s.hostname+"-kubernetes", &kubernetes.ProviderArgs{
		Kubeconfig:             cloud.kubeconfig,
		ClusterIdentifier:      cloud.clusterIdentifier,
		EnableServerSideApply:  pulumi.Bool(true),
		EnableConfigMapMutable: pulumi.Bool(true),
		EnableSecretMutable:    pulumi.Bool(true),
	}, pulumi.Parent(comp))
	if err != nil {
		return dispatchAccountUIDs{}, err
	}
	child := []pulumi.ResourceOption{pulumi.Parent(comp), pulumi.Provider(provider), pulumi.DependsOn(cloud.waitFor)}
	metadata := func(name string) *metav1.ObjectMetaArgs {
		return objectMeta(name, s.namespace)
	}
	if !s.existingNamespace {
		namespace, err := corev1.NewNamespace(ctx, s.namespace, &corev1.NamespaceArgs{Metadata: &metav1.ObjectMetaArgs{Name: pulumi.String(s.namespace)}}, child...)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		child = append(child, pulumi.DependsOn([]pulumi.Resource{namespace}))
	}
	appAccount, err := corev1.NewServiceAccount(ctx, s.hostname, &corev1.ServiceAccountArgs{Metadata: metadata(s.hostname)}, child...)
	if err != nil {
		return dispatchAccountUIDs{}, err
	}
	dispatchSecretName := s.dispatchSecretName()
	password := database.password.Result
	if args.DatabasePassword != nil {
		password = refuseDispatchSeedInSecret(args.DatabasePassword, dispatch, "databasePassword")
	}
	databaseURL := password.ApplyT(func(password string) string {
		return "postgres://" + url.UserPassword(s.databaseUser, password).String() + "@127.0.0.1:5432/" + s.databaseName + "?sslmode=disable"
	}).(pulumi.StringOutput)
	dispatchData := pulumi.StringMap{"DATABASE_URL": databaseURL}
	if len(database.signing) > 0 {
		results := make(pulumi.StringArray, 0, len(database.signing))
		for _, key := range database.signing {
			results = append(results, key.Result)
		}
		dispatchData["DISPATCH_SIGNING_KEY"] = results.ToStringArrayOutput().ApplyT(func(keys []string) string {
			return strings.Join(keys, " ")
		}).(pulumi.StringOutput)
	}
	if s.generatedPushKey {
		pushKey, err := random.NewRandomBytes(ctx, s.hostname+"-push-vapid-key", &random.RandomBytesArgs{
			Length: pulumi.Int(32),
		}, pulumi.Parent(comp), pulumi.Protect(s.deletionProtection && args.PushKeySecretName == ""))
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		dispatchData["DISPATCH_PUSH_VAPID_KEY"] = pushKey.Base64.ApplyT(func(value string) string {
			return strings.Map(func(r rune) rune {
				switch r {
				case '+':
					return '-'
				case '/':
					return '_'
				case '=':
					return -1
				default:
					return r
				}
			}, value)
		}).(pulumi.StringOutput)
	}
	if s.sharedAgentToken {
		dispatchData["DISPATCH_AGENT_TOKEN"] = database.agentToken
	}
	if s.signInOn && args.SignInClientSecret != nil {
		dispatchData["DISPATCH_SIGNIN_CLIENT_SECRET"] = refuseDispatchSeedInSecret(args.SignInClientSecret, dispatch, "signInClientSecret")
	}
	if s.signInFrontend != nil && args.SignInFrontend.ClientSecret != nil {
		dispatchData[dispatchSignInFrontendSecretKey] = refuseDispatchSeedInSecret(args.SignInFrontend.ClientSecret, dispatch, "signInFrontend.clientSecret")
	}
	if s.eventStore {
		maps.Copy(dispatchData, dispatchEventStoreSecretData(args.EventStore, dispatch))
	}
	dispatchSecret, err := corev1.NewSecret(ctx, dispatchSecretName, &corev1.SecretArgs{Metadata: metadata(dispatchSecretName), StringData: dispatchData}, child...)
	if err != nil {
		return dispatchAccountUIDs{}, err
	}
	listenerName := s.hostname + "-listener"
	appSecrets := map[string]*corev1.Secret{dispatchSecretName: dispatchSecret}
	listenerSecrets := map[string]*corev1.Secret{}
	if s.listenerSharedToken {
		listenerSecret, err := corev1.NewSecret(ctx, listenerName, &corev1.SecretArgs{
			Metadata: metadata(listenerName), StringData: pulumi.StringMap{"ENVOY_API_TOKEN": database.listenerToken.Result},
		}, child...)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		appSecrets[listenerName], listenerSecrets[listenerName] = listenerSecret, listenerSecret
	}
	listenerAccount, err := corev1.NewServiceAccount(ctx, listenerName, &corev1.ServiceAccountArgs{Metadata: metadata(listenerName)}, child...)
	if err != nil {
		return dispatchAccountUIDs{}, err
	}
	appUID := dispatchServiceAccountUID(ctx, dispatch, s.hostname, appAccount)
	secrets := s.mountedSecrets()
	nats, err := newDispatchNATSCredential(ctx, comp, name, args, s, secrets, cloud, database, appUID, listenerAccount)
	if err != nil {
		return dispatchAccountUIDs{}, err
	}
	noFrontend := pulumi.String("").ToStringOutput()
	uids := dispatchAccountUIDs{
		app: appUID, listener: nats.listenerUID,
		signInFrontendService: noFrontend, signInFrontendClusterIP: noFrontend, signInFrontendPort: pulumi.Int(0).ToIntOutput(),
	}
	migratePrerequisites := []pulumi.Resource{appAccount}

	for _, mounted := range secrets {
		var lines []any
		for _, file := range mounted.files(args) {
			lines = append(lines, refuseDispatchSeed(file.secret, dispatch, mounted.input).ApplyT(func(resource string) string {
				return "- resourceName: " + strings.TrimSuffix(resource, "/") + "/versions/latest\n  path: " + file.file + "\n"
			}).(pulumi.StringOutput))
		}
		secretsYAML := pulumi.All(lines...).ApplyT(func(rendered []any) string {
			var joined strings.Builder
			for _, line := range rendered {
				joined.WriteString(line.(string))
			}
			return joined.String()
		}).(pulumi.StringOutput)
		className := s.secretClassName(mounted.volume)
		class, err := apiextensions.NewCustomResource(ctx, className, &apiextensions.CustomResourceArgs{
			ApiVersion: pulumi.String("secrets-store.csi.x-k8s.io/v1"), Kind: pulumi.String("SecretProviderClass"), Metadata: metadata(className),
			OtherFields: kubernetes.UntypedArgs{"spec": pulumi.Map{"provider": pulumi.String("gke"), "parameters": pulumi.Map{"secrets": secretsYAML}}},
		}, child...)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		migratePrerequisites = append(migratePrerequisites, class)
	}

	tailnetName := s.hostname + "-tailnet"
	socks5Proxy := s.socks5Proxy()
	listenerURL := dispatchListenerURL(s)

	natsURL := args.NatsUrl.ToStringOutput().ApplyT(func(url string) (string, error) {
		if _, err := dispatchListenerEnv(s, nats.env, listenerName, url); err != nil {
			return "", fmt.Errorf("%s: %w", dispatch, err)
		}
		return url, nil
	}).(pulumi.StringOutput)
	listenerEnv := pulumi.All(natsURL, cloud.issuer).ApplyT(func(values []any) (corev1.EnvVarArray, error) {
		parts, err := outputStrings(dispatch, values, "the NATS URL", "the cluster's issuer")
		if err != nil {
			return nil, err
		}
		env, err := dispatchListenerEnv(s, nats.env, listenerName, parts[0])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dispatch, err)
		}
		env = append(env, dispatchListenerIdentityEnv(s, parts[1], listenerURL)...)
		if s.listenerAsksServiceEnds {
			env = append(env, dispatchListenerServiceEndsEnv(s)...)
		}
		return env, nil
	}).(corev1.EnvVarArrayOutput)

	var priorityClassName pulumi.StringPtrInput
	var priorityClassWait []pulumi.ResourceOption
	if s.disruption.priorityClass != "" {
		class, err := schedulingv1.GetPriorityClass(ctx, s.hostname+"-priority-class", pulumi.ID(s.disruption.priorityClass), nil, child...)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		priorityClassName = pulumi.String(s.disruption.priorityClass)
		priorityClassWait = []pulumi.ResourceOption{pulumi.DependsOn([]pulumi.Resource{class})}
	}

	deployment := func(name string, replicas, maxSurge int, autoscaled bool, pdbMinAvailable int, annotations pulumi.StringMap, pod corev1.PodSpecArgs, creator bool, opts ...pulumi.ResourceOption) (*appsv1.Deployment, error) {
		selector := &metav1.LabelSelectorArgs{MatchLabels: pulumi.StringMap{"app": pulumi.String(name)}}
		pod.Affinity, pod.TopologySpreadConstraints = dispatchSpread(selector)
		pod.PriorityClassName = priorityClassName
		opts = append(opts, priorityClassWait...)
		meta, strategy := metadata(name), dispatchStrategyFor(replicas, maxSurge)
		if creator && s.replaceUnderHold {
			strategy = heldReplacement(meta)
		}
		if slices.ContainsFunc(s.roles, func(entry dispatchRole) bool { return entry.name == name }) {
			annotations, _ := meta.Annotations.(pulumi.StringMap)
			forced := pulumi.StringMap{patchForceAnnotation: pulumi.String("true")}
			maps.Copy(forced, annotations)
			meta.Annotations = forced
		}
		var replicaCount pulumi.IntPtrInput
		if !autoscaled {
			replicaCount = pulumi.Int(replicas)
		}
		workload, err := appsv1.NewDeployment(ctx, name, &appsv1.DeploymentArgs{
			Metadata: meta,
			Spec: appsv1.DeploymentSpecArgs{
				Replicas: replicaCount,
				Strategy: deploymentStrategy(strategy),
				Selector: selector,
				Template: corev1.PodTemplateSpecArgs{
					Metadata: &metav1.ObjectMetaArgs{Labels: pulumi.StringMap{"app": pulumi.String(name)}, Annotations: annotations},
					Spec:     pod,
				},
			},
		}, append(opts, child...)...)
		if err != nil {
			return nil, err
		}
		if pdbMinAvailable > 0 {
			if _, err := policyv1.NewPodDisruptionBudget(ctx, name, &policyv1.PodDisruptionBudgetArgs{
				Metadata: metadata(name),
				Spec:     &policyv1.PodDisruptionBudgetSpecArgs{MinAvailable: pulumi.Int(pdbMinAvailable), Selector: selector},
			}, child...); err != nil {
				return nil, err
			}
		}
		return workload, nil
	}
	serviceWith := func(name string, port int, annotations pulumi.StringMap) (*corev1.Service, error) {
		meta := metadata(name)
		if len(annotations) > 0 {
			meta.Annotations = annotations
		}
		return corev1.NewService(ctx, name, &corev1.ServiceArgs{
			Metadata: meta,
			Spec: &corev1.ServiceSpecArgs{
				Selector: pulumi.StringMap{"app": pulumi.String(name)},
				Ports:    corev1.ServicePortArray{corev1.ServicePortArgs{Port: pulumi.Int(port), TargetPort: pulumi.Int(port)}},
			},
		}, child...)
	}
	service := func(name string, port int) (*corev1.Service, error) {
		return serviceWith(name, port, nil)
	}

	podPeer := func(app string) networkingv1.NetworkPolicyPeerArgs {
		return labelPeer(map[string]string{"app": app})
	}
	policy := func(name string, ingress networkingv1.NetworkPolicyIngressRuleArray) error {
		_, err := networkPolicy(ctx, name, s.namespace, map[string]string{"app": name}, ingress, child...)
		return err
	}

	appPodNames := []string{s.hostname}
	if len(s.roles) > 0 {
		appPodNames = make([]string, len(s.roles))
		for i, entry := range s.roles {
			appPodNames[i] = entry.name
		}
	}
	appPeers := make(networkingv1.NetworkPolicyPeerArray, len(appPodNames), len(appPodNames)+2)
	for i, app := range appPodNames {
		appPeers[i] = podPeer(app)
	}
	if f := s.signInFrontend; f != nil {
		appPeers = append(appPeers, podPeer(f.name))
	}

	natsMount := natsCredentialMount(nats.volume)
	registerCompanions := func(after ...pulumi.ResourceOption) error {
		if args.MergeWindowImage != "" {
			mergeWindowName := dispatchMergeWindowName(s)
			if _, err := deployment(mergeWindowName, 1, dispatchDefaultMaxSurge, false, 0, dispatchPodAnnotations(0, nil), dispatchMergeWindowPod(args.MergeWindowImage), false, after...); err != nil {
				return err
			}
			if _, err := service(mergeWindowName, dispatchMergeWindowPort); err != nil {
				return err
			}
			if err := policy(mergeWindowName, networkingv1.NetworkPolicyIngressRuleArray{ingressFrom(dispatchMergeWindowPort, appPeers)}); err != nil {
				return err
			}
		}

		if _, err := corev1.NewServiceAccount(ctx, s.hostname+"-"+dispatchMergeBotRunnerAccount, &corev1.ServiceAccountArgs{
			Metadata:                     googleAccountMeta(metadata(dispatchMergeBotRunnerAccount), args.MergeBotRunnerGoogleServiceAccount),
			AutomountServiceAccountToken: pulumi.Bool(false),
		}, child...); err != nil {
			return err
		}

		var frontDoorResources []pulumi.Resource
		if s.frontDoor {
			var checksums map[string]*corev1.Secret
			if args.TailnetIdentity == nil {
				authKeyName := s.hostname + tailnetAuthKeySuffix
				authKeySecret, err := corev1.NewSecret(ctx, authKeyName, &corev1.SecretArgs{Metadata: metadata(authKeyName), StringData: pulumi.StringMap{"TS_AUTHKEY": refuseDispatchSeedInSecret(args.TailnetAuthKey, dispatch, "tailnetAuthKey")}}, child...)
				if err != nil {
					return err
				}
				checksums = map[string]*corev1.Secret{authKeyName: authKeySecret}
			}
			tailscaleService, err := newDispatchTailscaleService(ctx, comp, s, database.waitFor)
			if err != nil {
				return err
			}
			frontDoorPod, frontDoorOpts, err := newDispatchFrontDoor(ctx, s, tailscaleService, database.waitFor, args.TailnetIdentity, metadata, child)
			if err != nil {
				return err
			}
			tailnet, err := deployment(tailnetName, s.frontDoorReplicas, dispatchDefaultMaxSurge, false, s.disruption.frontDoorPDBMinAvailable,
				dispatchPodAnnotations(s.disruption.frontDoorPDBMinAvailable, checksums), frontDoorPod, false, append(frontDoorOpts, after...)...)
			if err != nil {
				return err
			}
			frontDoorIngress := networkingv1.NetworkPolicyIngressRuleArray{}
			if !s.natsInCluster {
				socks5Service, err := service(tailnetName, dispatchSOCKS5Port)
				if err != nil {
					return err
				}
				frontDoorResources = []pulumi.Resource{tailnet, socks5Service}
				frontDoorIngress = append(frontDoorIngress, ingressFrom(dispatchSOCKS5Port, append(appPeers, podPeer(listenerName))))
			}
			if err := policy(tailnetName, frontDoorIngress); err != nil {
				return err
			}
		}
		frontDoor := pulumi.DependsOn(frontDoorResources)
		listenerGrants := pulumi.DependsOn(nats.listenerGrants)

		listenerMounts, listenerVolumes := corev1.VolumeMountArray{natsMount}, corev1.VolumeArray{nats.volume}
		if s.listenerAsksServiceEnds {
			mount, volume := agentSecretsTokenVolume(s.agentSecretsAudience)
			listenerMounts, listenerVolumes = append(listenerMounts, mount), append(listenerVolumes, volume)
		}
		listenerContainer := corev1.ContainerArgs{
			Name: pulumi.String("envoy-listener"), Image: pulumi.String(s.images.envoy), Resources: resources("500m", "512Mi"), Env: listenerEnv, VolumeMounts: listenerMounts,
			Lifecycle: sleepPreStop(5), StartupProbe: answersProbe(core.DefaultListenerPort, 5, 60), LivenessProbe: answersProbe(core.DefaultListenerPort, 10, 3), ReadinessProbe: readyProbe(core.DefaultListenerPort, 5, 6, 2),
		}
		listenerPod := corev1.PodSpecArgs{
			ServiceAccountName: pulumi.String(listenerName), TerminationGracePeriodSeconds: pulumi.Int(40), EnableServiceLinks: pulumi.Bool(false),
			Containers: corev1.ContainerArray{listenerContainer},
			Volumes:    listenerVolumes,
		}
		if nats.seeded {
			listenerPod.InitContainers = corev1.ContainerArray{seedStatContainer(listenerContainer, natsMount)}
		}
		listenerAnnotations := dispatchPodAnnotations(s.disruption.listenerPDBMinAvailable, listenerSecrets)
		alarmWaits, err := newListenerAlarms(ctx, comp, args.ListenerAlarms, listenerAlarmWorkload{
			namespace: s.namespace, deployment: listenerName, container: "envoy-listener", labels: map[string]string{"app": listenerName},
		})
		if err != nil {
			return err
		}
		listenerWaits := []pulumi.ResourceOption{frontDoor, listenerGrants}
		if len(alarmWaits) != 0 {
			listenerWaits = append(listenerWaits, pulumi.DependsOn(alarmWaits))
		}
		if _, err := deployment(listenerName, s.listenerReplicas, dispatchDefaultMaxSurge, false, s.disruption.listenerPDBMinAvailable, listenerAnnotations, listenerPod, true, append(listenerWaits, after...)...); err != nil {
			return err
		}
		_, err = service(listenerName, core.DefaultListenerPort)
		return err
	}
	companionsWaitForJob := len(s.roles) > 0 && s.migrateStep
	if !companionsWaitForJob {
		if err := registerCompanions(); err != nil {
			return dispatchAccountUIDs{}, err
		}
	}

	appEnv := corev1.EnvVarArray{valueEnv("HOME", "/home/envoy"), secretEnv("DATABASE_URL", dispatchSecretName, "DATABASE_URL")}
	if s.sharedAgentToken {
		appEnv = append(appEnv, secretEnv("DISPATCH_AGENT_TOKEN", dispatchSecretName, "DISPATCH_AGENT_TOKEN"))
	}
	appEnv = append(appEnv, secretListEnv("DISPATCH_SIGNING_KEY", s.signingKeys)...)
	appEnv = append(appEnv, secretEnv("DISPATCH_PUSH_VAPID_KEY", s.pushKey.name, s.pushKey.key))
	if args.MergeWindowImage != "" {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_WINDOW_WORKER_URL", dispatchMergeWindowURL(s)))
	}
	if len(args.MergeWindowRepos) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_WINDOW_REPOS", strings.Join(args.MergeWindowRepos, ",")))
	}
	if len(args.MergeWindowQueueCaps) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_WINDOW_QUEUE_CAPS", dispatchMergeWindowQueueCaps(args.MergeWindowQueueCaps)))
	}
	if len(args.MergeWindowRunningHolderLimits) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS", dispatchMergeWindowRunningHolderLimits(args.MergeWindowRunningHolderLimits)))
	}
	if len(args.MergeBotModes) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_BOT_MODES", dispatchMergeBotModes(args.MergeBotModes)))
	}
	if len(args.MergeBotGroupSizes) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_BOT_GROUP_SIZES", dispatchMergeBotGroupSizes(args.MergeBotGroupSizes)))
	}
	if len(args.MergeBotStacks) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_BOT_STACKS", dispatchRepositoryList(args.MergeBotStacks)))
	}
	if len(args.MergeBotProfiles) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_BOT_PROFILES", dispatchMergeBotProfiles(args.MergeBotProfiles)))
	}
	if len(args.MergeWindowCIGateRepos) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_WINDOW_CI_GATE", dispatchRepositoryList(args.MergeWindowCIGateRepos)))
	}
	signInFrom := len(appEnv)
	if s.signInOn {
		appEnv = append(appEnv, secretEnv("DISPATCH_SIGNIN_CLIENT_SECRET", s.signInClientSecret.name, s.signInClientSecret.key),
			valueEnv("DISPATCH_SIGNIN_ISSUER", "https://accounts.google.com"), valueEnv("DISPATCH_SIGNIN_CLIENT_ID", s.signIn.clientID), valueEnv("DISPATCH_SIGNIN_DOMAIN", s.signIn.domain))
		if len(s.signInWorkspaceDomains) > 0 {
			appEnv = append(appEnv, valueEnv("DISPATCH_SIGNIN_WORKSPACE_DOMAINS", strings.Join(s.signInWorkspaceDomains, ",")))
		}
	}
	if s.iap {
		appEnv = append(appEnv, valueEnv("DISPATCH_IDENTITY", "iap"),
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_IAP_AUDIENCE"), Value: dispatchIAPAudience(args.IapAudience, dispatch)},
			valueEnv("DISPATCH_SIGNIN_DOMAIN", s.signIn.domain))
	}
	signInTo := len(appEnv)
	appEnv = append(appEnv, valueEnv(core.EnvDispatchServerURL, s.serverURL()))
	servedFrom := len(appEnv)
	if len(s.servedOrigins) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_SERVED_ORIGINS", strings.Join(s.servedOrigins, ",")))
	}
	servedTo := len(appEnv)
	if len(s.formerOrigins) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_FORMER_ORIGINS", strings.Join(s.formerOrigins, ",")))
	}
	if len(s.trustedProxyRanges) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_TRUSTED_PROXY_RANGES", strings.Join(s.trustedProxyRanges, ",")))
	}
	if len(s.conversationFrameOrigins) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_CONVERSATION_FRAME_ORIGINS", strings.Join(s.conversationFrameOrigins, ",")))
	}
	if len(s.parentStatusRuleProjects) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_PARENT_STATUS_RULE_PROJECTS", strings.Join(s.parentStatusRuleProjects, ",")))
	}
	if s.migrateStep {
		appEnv = append(appEnv, valueEnv("DISPATCH_MIGRATE_STEP", "on"))
	}
	if s.issueCreateScope {
		appEnv = append(appEnv, valueEnv("DISPATCH_ISSUE_CREATE_SCOPE", "on"))
	}
	if s.requireOutsideTaskArchitectSession {
		appEnv = append(appEnv, valueEnv("DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION", "on"))
	}
	if s.forwardMergeManualResults {
		appEnv = append(appEnv, valueEnv("DISPATCH_FORWARD_MERGE_MANUAL_RESULTS", "on"))
	}
	if len(s.issueCreateOutageProjects) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS", strings.Join(s.issueCreateOutageProjects, " ")))
	}
	if s.meaningGraphBuildMemory != nil {
		appEnv = append(appEnv, valueEnv("DISPATCH_MEANING_GRAPH_BUILD_MEMORY", *s.meaningGraphBuildMemory))
	}
	if s.meaningGraphBuildCPUs != nil {
		appEnv = append(appEnv, valueEnv("DISPATCH_MEANING_GRAPH_BUILD_CPUS", strconv.Itoa(*s.meaningGraphBuildCPUs)))
	}
	if s.meaningGraphBuildWorkers != nil {
		appEnv = append(appEnv, valueEnv("DISPATCH_MEANING_GRAPH_BUILD_WORKERS", strconv.Itoa(*s.meaningGraphBuildWorkers)))
	}
	if s.meaningVectorArms != nil {
		arms := "off"
		if *s.meaningVectorArms {
			arms = "on"
		}
		appEnv = append(appEnv, valueEnv("DISPATCH_MEANING_VECTOR_ARMS", arms))
	}
	if s.meaningSlots != nil {
		appEnv = append(appEnv, valueEnv("DISPATCH_MEANING_SLOTS", strconv.Itoa(*s.meaningSlots)))
	}
	if s.meaningPrewarmScope != nil {
		appEnv = append(appEnv, valueEnv("DISPATCH_MEANING_PREWARM_SCOPE", *s.meaningPrewarmScope))
	}
	if s.meaningPrewarmSessions != nil {
		appEnv = append(appEnv, valueEnv("DISPATCH_MEANING_PREWARM_SESSIONS", strconv.Itoa(*s.meaningPrewarmSessions)))
	}
	appEnv = append(appEnv, valueEnv("DISPATCH_LISTEN_HOST", "0.0.0.0"),
		corev1.EnvVarArgs{Name: pulumi.String(core.EnvNATSURLs), Value: natsURL}, valueEnv("ENVOY_ALLOW_REMOTE_NATS", "1"), nats.env)
	if s.nativeNATSURLs != "" {
		appEnv = append(appEnv, valueEnv(core.EnvDispatchNativeNATSURLs, s.nativeNATSURLs))
	}
	if s.ownReplyInbox {
		appEnv = append(appEnv, valueEnv("ENVOY_MACHINE_ID", s.hostname))
	}
	if s.roleService {
		appEnv = append(appEnv, valueEnv("DISPATCH_ROLE_DELIVERY", "service"))
	}
	if s.sessionsOverEnvoy {
		appEnv = append(appEnv, valueEnv("DISPATCH_SESSION_DELIVERY", "envoy"))
	}
	if socks5Proxy != "" {
		appEnv = append(appEnv, valueEnv("ENVOY_NATS_SOCKS5_PROXY", socks5Proxy))
	}
	if s.natsReplicas > 0 {
		appEnv = append(appEnv, valueEnv("ENVOY_NATS_REPLICAS", strconv.Itoa(s.natsReplicas)))
	}
	if s.streamsOperatorMade {
		appEnv = append(appEnv, valueEnv(bus.StreamsOperatorMadeEnvVar, "1"))
	}
	if s.consumerNames != "" {
		appEnv = append(appEnv, valueEnv(core.EnvConsumerNames, s.consumerNames))
	}
	appEnv = append(appEnv, valueEnv("ENVOY_URL", listenerURL), valueEnv("ENVOY_ACCOUNT_TOKEN_FILE", dispatchAccountTokenFile))
	if s.listenerSharedToken {
		appEnv = append(appEnv, secretEnv("ENVOY_TOKEN", listenerName, "ENVOY_API_TOKEN"))
	}
	appMounts := corev1.VolumeMountArray{natsMount}
	tokenMount, tokenVolume := dispatchAccountTokenVolume(listenerURL)
	appMounts = append(appMounts, tokenMount)
	appVolumes := corev1.VolumeArray{nats.volume}
	appVolumes = append(appVolumes, tokenVolume)
	appGrants := nats.appGrants
	if s.agentSecretsURL != "" {
		appEnv = append(appEnv, valueEnv("DISPATCH_AGENT_SECRETS_URL", s.agentSecretsURL), valueEnv("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", agentSecretsTokenFile))
		mount, volume := agentSecretsTokenVolume(s.agentSecretsAudience)
		appMounts, appVolumes = append(appMounts, mount), append(appVolumes, volume)
	}
	brokerEnv, brokerMounts, brokerVolumes := s.broker.pod()
	appEnv = append(appEnv, brokerEnv...)
	appMounts = append(appMounts, brokerMounts...)
	appVolumes = append(appVolumes, brokerVolumes...)
	if s.oidcAudience != "" {
		issuer := cloud.issuer
		if s.oidcIssuer != "" {
			issuer = pulumi.String(s.oidcIssuer).ToStringOutput()
		}
		appEnv = append(appEnv, corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_OIDC_ISSUER"), Value: issuer},
			valueEnv("DISPATCH_OIDC_AUDIENCE", s.oidcAudience))
	}
	if s.sessionMoveConsumers != "" {
		appEnv = append(appEnv, valueEnv("DISPATCH_SESSION_MOVE_CONSUMERS", s.sessionMoveConsumers))
	}
	if s.projectOwnerFallback != "" {
		appEnv = append(appEnv, valueEnv(core.EnvDispatchProjectOwnerFallback, s.projectOwnerFallback))
	}
	if s.appClientID != "" {
		appEnv = append(appEnv, valueEnv("DISPATCH_APP_CLIENT_ID", s.appClientID), valueEnv("DISPATCH_APP_ID", s.appID), secretEnv("DISPATCH_APP_PEM_B64", s.appKeySecretName, s.appKeySecretKey))
	}
	if s.verdictAppID != "" && s.githubRead.profile == "" {
		appEnv = append(appEnv, valueEnv("DISPATCH_VERDICT_APP_ID", s.verdictAppID))
	}
	if s.githubLinkClientSecretName != "" {
		appEnv = append(appEnv,
			secretEnv("DISPATCH_GITHUB_LINK_CLIENT_SECRET", s.githubLinkClientSecretName, s.githubLinkClientSecretKey),
			valueEnv("DISPATCH_GITHUB_LINK_CALLBACK_URL", s.serverURL()+"/auth/github/callback"))
	}
	if cancel := s.mergeGroupCancel; cancel.appClientID != "" {
		if len(cancel.workflows) > 0 {
			appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_GROUP_CANCELS", strings.Join(cancel.workflows, ",")))
		}
		appEnv = append(appEnv, valueEnv("DISPATCH_CANCEL_APP_CLIENT_ID", cancel.appClientID), valueEnv("DISPATCH_CANCEL_APP_ID", cancel.appID),
			secretEnv("DISPATCH_CANCEL_APP_PEM_B64", cancel.keySecretName, cancel.keySecretKey))
	}
	if s.azure.embedder {
		appEnv = append(appEnv, valueEnv("DISPATCH_EMBEDDER", "azure"),
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_AZURE_EMBED_ENDPOINT"), Value: refuseDispatchSeed(args.AzureEmbedEndpoint, dispatch, "azureEmbedEndpoint")},
			valueEnv("DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", strconv.Itoa(s.azure.tokensPerMinute)))
		if args.AzureEmbedDeployment != nil {
			appEnv = append(appEnv, corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_AZURE_EMBED_DEPLOYMENT"), Value: refuseDispatchSeed(args.AzureEmbedDeployment, dispatch, "azureEmbedDeployment")})
		}
		if args.AzureEmbedHedgeDeployment != nil {
			appEnv = append(appEnv, corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT"), Value: refuseDispatchSeed(args.AzureEmbedHedgeDeployment, dispatch, "azureEmbedHedgeDeployment")})
		}
		if s.azure.keepWarmInterval != "" {
			appEnv = append(appEnv, valueEnv("DISPATCH_EMBED_KEEP_WARM_INTERVAL", s.azure.keepWarmInterval))
		}
		if args.AzureEmbedKeepWarmDeployment != nil {
			appEnv = append(appEnv, corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT"), Value: refuseDispatchSeed(args.AzureEmbedKeepWarmDeployment, dispatch, "azureEmbedKeepWarmDeployment")})
		}
	}
	if s.azure.rerankTimeout > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_RERANKER", "azure"),
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_AZURE_RERANK_ENDPOINT"), Value: refuseDispatchSeed(args.AzureRerankEndpoint, dispatch, "azureRerankEndpoint")},
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_AZURE_RERANK_DEPLOYMENT"), Value: refuseDispatchSeed(args.AzureRerankDeployment, dispatch, "azureRerankDeployment")},
			valueEnv("DISPATCH_RERANK_TIMEOUT", s.azure.rerankTimeout.String()))
		if s.azure.rerankEvery != nil {
			every := "off"
			if *s.azure.rerankEvery {
				every = "on"
			}
			appEnv = append(appEnv, valueEnv("DISPATCH_RERANK_EVERY_SEARCH", every))
		}
	}
	if key, ok := secrets.byVolume(dispatchAzureKeyVolume); ok {
		appEnv = append(appEnv, valueEnv("DISPATCH_AZURE_EMBED_KEY_FILE", "/var/run/secrets/azure-embed/key"))
		appMounts = append(appMounts, corev1.VolumeMountArgs{Name: pulumi.String(key.volume), MountPath: pulumi.String("/var/run/secrets/azure-embed"), ReadOnly: pulumi.Bool(true)})
		appVolumes = append(appVolumes, key.csiVolume(s))
		appGrants = append(appGrants, database.azureKeyAccessor)
	}
	if s.answerer.place == dispatchAnswererAzure {
		appEnv = append(appEnv, valueEnv("DISPATCH_ANSWERER", dispatchAnswererAzure),
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_AZURE_CHAT_ENDPOINT"), Value: refuseDispatchSeed(args.AzureChatEndpoint, dispatch, "azureChatEndpoint")},
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_AZURE_CHAT_DEPLOYMENT"), Value: refuseDispatchSeed(args.AzureChatDeployment, dispatch, "azureChatDeployment")},
			valueEnv("DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", strconv.Itoa(s.answerer.tokensPerMinute)))
		if s.answerer.apiVersion != "" {
			appEnv = append(appEnv, valueEnv("DISPATCH_AZURE_CHAT_API_VERSION", s.answerer.apiVersion))
		}
		if s.answerer.scope != "" {
			appEnv = append(appEnv, valueEnv("DISPATCH_AZURE_CHAT_SCOPE", s.answerer.scope))
		}
	}
	if s.answerer.place == dispatchAnswererEndpoint {
		appEnv = append(appEnv, valueEnv("DISPATCH_ANSWERER", dispatchAnswererEndpoint),
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_CHAT_ENDPOINT"), Value: refuseDispatchSeed(args.ChatEndpoint, dispatch, "chatEndpoint")},
			valueEnv("DISPATCH_CHAT_MODEL", s.answerer.model))
	}
	if token, ok := secrets.byVolume(dispatchChatTokenVolume); ok {
		appEnv = append(appEnv, valueEnv("DISPATCH_CHAT_TOKEN_FILE", "/var/run/secrets/chat-token/token"))
		appMounts = append(appMounts, corev1.VolumeMountArgs{Name: pulumi.String(token.volume), MountPath: pulumi.String("/var/run/secrets/chat-token"), ReadOnly: pulumi.Bool(true)})
		appVolumes = append(appVolumes, token.csiVolume(s))
		appGrants = append(appGrants, database.chatTokenAccessor)
	}
	if s.webSearch.kind != "" {
		appEnv = append(appEnv, valueEnv("DISPATCH_WEB_SEARCH_KIND", s.webSearch.kind))
		if args.WebSearchEndpoint != nil {
			appEnv = append(appEnv, corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_WEB_SEARCH_ENDPOINT"), Value: refuseDispatchSeed(args.WebSearchEndpoint, dispatch, "webSearchEndpoint")})
		}
	}
	if key, ok := secrets.byVolume(dispatchWebSearchKeyVolume); ok {
		appEnv = append(appEnv, valueEnv("DISPATCH_WEB_SEARCH_KEY_FILE", dispatchWebSearchKeyDir+"/"+dispatchWebSearchKeyFile))
		appMounts = append(appMounts, corev1.VolumeMountArgs{Name: pulumi.String(key.volume), MountPath: pulumi.String(dispatchWebSearchKeyDir), ReadOnly: pulumi.Bool(true)})
		appVolumes = append(appVolumes, key.csiVolume(s))
		appGrants = append(appGrants, database.webSearchKeyAccessor)
	}
	if tokens, ok := secrets.byVolume(dispatchLegionStateTokensVolume); ok {
		appEnv = append(appEnv, valueEnv("DISPATCH_LEGION_STATE_TOKEN_DIR", dispatchLegionStateTokenDir),
			valueEnv("DISPATCH_LEGION_STATE_TOKEN_URLS", s.legionStateTokenURLs))
		appMounts = append(appMounts, corev1.VolumeMountArgs{Name: pulumi.String(tokens.volume), MountPath: pulumi.String(dispatchLegionStateTokenDir), ReadOnly: pulumi.Bool(true)})
		appVolumes = append(appVolumes, tokens.csiVolume(s))
		for _, accessor := range database.legionStateTokenAccessors {
			appGrants = append(appGrants, accessor)
		}
	}
	if s.azure.keyless {
		appEnv = append(appEnv,
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_AZURE_TENANT_ID"), Value: refuseDispatchSeed(args.AzureTenantId, dispatch, "azureTenantId")},
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_AZURE_CLIENT_ID"), Value: refuseDispatchSeed(args.AzureClientId, dispatch, "azureClientId")},
			valueEnv("DISPATCH_AZURE_FEDERATED_TOKEN_FILE", "/var/run/secrets/azure-federation/token"))
		appMounts = append(appMounts, corev1.VolumeMountArgs{Name: pulumi.String("azure-federation"), MountPath: pulumi.String("/var/run/secrets/azure-federation"), ReadOnly: pulumi.Bool(true)})
		appVolumes = append(appVolumes, corev1.VolumeArgs{Name: pulumi.String("azure-federation"), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: corev1.VolumeProjectionArray{corev1.VolumeProjectionArgs{
			ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{Audience: pulumi.String(s.azure.audience), ExpirationSeconds: pulumi.Int(3600), Path: pulumi.String("token")},
		}}}})
	}
	if s.pprofPort != 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_PPROF_PORT", strconv.Itoa(s.pprofPort)))
	}
	eventStoreAt := len(appEnv)
	withEventStore := func(base corev1.EnvVarArray, runsAPI, runsWorker bool) corev1.EnvVarArray {
		if !s.eventStore {
			return base
		}
		eventStoreEnv := dispatchEventStoreEnv(args.EventStore, dispatch, dispatchSecretName, runsAPI, runsWorker)
		if len(eventStoreEnv) == 0 {
			return base
		}
		return slices.Insert(slices.Clone(base), eventStoreAt, eventStoreEnv...)
	}
	const dispatchCommand = "/usr/local/bin/envoy-dispatch"
	appContainer := func(cpu, memory string, env corev1.EnvVarArray) corev1.ContainerArgs {
		return corev1.ContainerArgs{
			Name: pulumi.String("envoy-dispatch"), Image: pulumi.String(s.images.envoy),
			Command:   pulumi.StringArray{pulumi.String(dispatchCommand)},
			Resources: sizedResources(cpu, memory, s.appResources.appEphemeralStorage),
			Env:       env, VolumeMounts: appMounts,
		}
	}
	appPod := func(container corev1.ContainerArgs) corev1.PodSpecArgs {
		var appInit corev1.ContainerArray
		if nats.seeded {
			appInit = append(appInit, seedStatContainer(container, natsMount))
		}
		return dispatchAppPod(s, &container, appInit, appVolumes, database.connectionName, priorityClassName)
	}
	ordered := slices.DeleteFunc(slices.Clone(s.roles), dispatchRole.hasAPI)
	if api := slices.IndexFunc(s.roles, dispatchRole.hasAPI); api >= 0 {
		ordered = append(ordered, s.roles[api])
	}
	containers := make([]corev1.ContainerArgs, 0, max(1, len(ordered)))
	if len(ordered) == 0 {
		env := s.connectionBudgets[s.hostname].appendEnv(withEventStore(appEnv, true, true))
		containers = append(containers, appContainer(s.appResources.appCPU, s.appResources.appMemory, env))
	}
	for _, entry := range ordered {
		env := dispatchRoleEnv(withEventStore(appEnv, entry.hasAPI(), entry.runsWorker()), entry, s.connectionBudgets[entry.name])
		containers = append(containers, appContainer(entry.cpu, entry.memory, env))
	}
	appGrantWait := pulumi.DependsOn(appGrants)
	appOpts := []pulumi.ResourceOption{appGrantWait}
	if s.migrateStep {
		jobName := dispatchMigrateJobName(s)
		migrate := containers[len(containers)-1]
		migrate.Command = pulumi.StringArray{pulumi.String(dispatchCommand), pulumi.String("migrate")}
		jobPod := appPod(migrate)
		jobPod.RestartPolicy = pulumi.String("OnFailure")
		jobLabels := map[string]string{"dispatch-migrate": s.hostname}
		jobPodAnnotations := dispatchPodAnnotations(0, appSecrets)
		jobPolicy, err := networkPolicy(ctx, jobName, s.namespace, jobLabels, nil, child...)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		migratePrerequisites = append(migratePrerequisites, jobPolicy)
		jobOpts := append([]pulumi.ResourceOption{
			pulumi.DependsOn(migratePrerequisites), pulumi.DependsOn(database.migrateWaitFor), appGrantWait,
		}, priorityClassWait...)
		job, err := newDispatchMigrateJob(ctx, jobName, s.namespace, s.migrateDeadlineSeconds, corev1.PodTemplateSpecArgs{
			Metadata: &metav1.ObjectMetaArgs{Labels: pulumi.ToStringMap(jobLabels), Annotations: jobPodAnnotations},
			Spec:     jobPod,
		}, append(jobOpts, child...)...)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		jobDone := pulumi.DependsOn([]pulumi.Resource{job})
		appOpts = append(appOpts, jobDone)
		if companionsWaitForJob {
			if err := registerCompanions(jobDone); err != nil {
				return dispatchAccountUIDs{}, err
			}
		}
	}

	appPreStop := sleepPreStop(s.preStopSeconds)
	appLiveness := answersProbe(8766, 10, 3)
	var appStartup, appReady *corev1.ProbeArgs
	if s.migrateStep {
		appReady = dispatchHTTPProbe(8766, "/readyz", 5, 2, 3)
		appReady.InitialDelaySeconds = pulumi.Int(2)
		appStartup = dispatchHTTPProbe(8766, "/livez", dispatchStepStartupSeconds, dispatchStepStartupSeconds, dispatchStepStartupFailures)
	} else {
		appReady = readyProbe(8766, 10, 3, 3)
		appReady.InitialDelaySeconds = pulumi.Int(5)
		appStartup = answersProbe(8766, dispatchAppStartupPeriodSeconds, dispatchAppStartupFailures)
	}
	servingPod := func(container corev1.ContainerArgs) corev1.PodSpecArgs {
		if s.broker.serviceAccount != "" {
			container.Env = append(slices.Clone(container.Env.(corev1.EnvVarArray)), valueEnv("DISPATCH_BROKER_SERVICE_ACCOUNT", s.broker.serviceAccount))
		}
		if readerEnv := s.githubRead.env(); len(readerEnv) > 0 {
			if s.verdictAppID != "" {
				readerEnv = append(readerEnv, valueEnv("DISPATCH_VERDICT_APP_ID", s.verdictAppID))
			}
			container.Env = append(slices.Clone(container.Env.(corev1.EnvVarArray)), readerEnv...)
		}
		container.Lifecycle, container.StartupProbe, container.LivenessProbe, container.ReadinessProbe = appPreStop, appStartup, appLiveness, appReady
		return appPod(container)
	}
	appWait := (time.Duration(dispatchAppAwaitSeconds(s.graceSeconds, s.migrateStep)) * time.Second).String()
	appOpts = append(appOpts, pulumi.Timeouts(&pulumi.CustomTimeouts{Create: appWait, Update: appWait}))
	if len(s.roles) == 0 {
		if _, err := deployment(s.hostname, s.replicas, dispatchDefaultMaxSurge, false, s.disruption.appPDBMinAvailable,
			dispatchPodAnnotations(s.disruption.appPDBMinAvailable, appSecrets), servingPod(containers[0]), true, appOpts...); err != nil {
			return dispatchAccountUIDs{}, err
		}
	}
	var others []pulumi.Resource
	for i, entry := range ordered {
		opts := slices.Clip(appOpts)
		if entry.hasAPI() {
			opts = append(opts, pulumi.DependsOn(others))
		}
		workload, err := deployment(entry.name, entry.strategyReplicas, entry.maxSurge, entry.autoscaler != nil, entry.pdbMinAvailable,
			dispatchPodAnnotations(entry.pdbMinAvailable, appSecrets), servingPod(containers[i]), true, opts...)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		if a := entry.autoscaler; a != nil {
			if _, err := autoscalingv2.NewHorizontalPodAutoscaler(ctx, entry.name, &autoscalingv2.HorizontalPodAutoscalerArgs{
				Metadata: metadata(entry.name),
				Spec: autoscalingv2.HorizontalPodAutoscalerSpecArgs{
					ScaleTargetRef: autoscalingv2.CrossVersionObjectReferenceArgs{
						ApiVersion: pulumi.String("apps/v1"), Kind: pulumi.String("Deployment"), Name: pulumi.String(entry.name),
					},
					MinReplicas: pulumi.Int(a.MinReplicas),
					MaxReplicas: pulumi.Int(a.MaxReplicas),
					Metrics: autoscalingv2.MetricSpecArray{autoscalingv2.MetricSpecArgs{
						Type: pulumi.String("Resource"),
						Resource: &autoscalingv2.ResourceMetricSourceArgs{
							Name: pulumi.String("cpu"),
							Target: autoscalingv2.MetricTargetArgs{
								Type: pulumi.String("Utilization"), AverageUtilization: pulumi.Int(a.TargetCpuUtilization),
							},
						},
					}},
				},
			}, append([]pulumi.ResourceOption{pulumi.DependsOn([]pulumi.Resource{workload})}, child...)...); err != nil {
				return dispatchAccountUIDs{}, err
			}
		}
		if !entry.hasAPI() {
			others = append(others, workload)
			if err := policy(entry.name, networkingv1.NetworkPolicyIngressRuleArray{}); err != nil {
				return dispatchAccountUIDs{}, err
			}
		}
	}
	if f := s.signInFrontend; f != nil {
		api := s.roles[slices.IndexFunc(s.roles, dispatchRole.hasAPI)]
		env, err := f.env(withEventStore(appEnv, true, false), [2]int{signInFrom, signInTo}, [2]int{servedFrom, servedTo}, s.connectionBudgets[f.name])
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		pod := servingPod(appContainer(api.cpu, api.memory, env))
		tls, tlsVolume := f.tls()
		pod.Containers = append(slices.Clone(pod.Containers.(corev1.ContainerArray)), tls)
		pod.Volumes = append(slices.Clone(pod.Volumes.(corev1.VolumeArray)), tlsVolume)
		if _, err := deployment(f.name, f.replicas, dispatchDefaultMaxSurge, false, 0, dispatchPodAnnotations(0, appSecrets), pod, true,
			append(slices.Clip(appOpts), pulumi.DependsOn(others))...); err != nil {
			return dispatchAccountUIDs{}, err
		}
		frontend, err := corev1.NewService(ctx, f.name, &corev1.ServiceArgs{
			Metadata: metadata(f.name),
			Spec: &corev1.ServiceSpecArgs{
				Selector: pulumi.StringMap{"app": pulumi.String(f.name)},
				Ports: corev1.ServicePortArray{corev1.ServicePortArgs{
					Name: pulumi.String("https"), Port: pulumi.Int(dispatchSignInFrontendPort), TargetPort: pulumi.Int(dispatchSignInFrontendTLSPort),
				}},
			},
		}, child...)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		if err := policy(f.name, networkingv1.NetworkPolicyIngressRuleArray{
			ingressFrom(dispatchSignInFrontendTLSPort, namespacePeers(f.allowNamespaces)),
		}); err != nil {
			return dispatchAccountUIDs{}, err
		}
		uids.signInFrontendService = pulumi.String(f.name).ToStringOutput()
		uids.signInFrontendPort = pulumi.Int(dispatchSignInFrontendPort).ToIntOutput()
		uids.signInFrontendClusterIP = frontend.Spec.ClusterIP().Elem()
	}
	var appAnnotations pulumi.StringMap
	if args.NetworkEndpointGroupName != "" {
		appAnnotations = pulumi.StringMap{"cloud.google.com/neg": pulumi.String(dispatchNEGAnnotation(args.NetworkEndpointGroupName))}
	}
	if _, err := serviceWith(s.hostname, 8766, appAnnotations); err != nil {
		return dispatchAccountUIDs{}, err
	}

	appIngress := networkingv1.NetworkPolicyIngressRuleArray{}
	if len(args.AllowedNamespaces) > 0 {
		appIngress = append(appIngress, ingressFrom(8766, namespacePeers(args.AllowedNamespaces)))
	}
	if len(args.LoadBalancerSourceRanges) > 0 {
		appIngress = append(appIngress, ingressFrom(8766, ipBlockPeers(args.LoadBalancerSourceRanges)))
	}
	if s.frontDoor {
		appIngress = append(appIngress, ingressFrom(8766, networkingv1.NetworkPolicyPeerArray{podPeer(tailnetName)}))
	}
	if err := policy(s.hostname, appIngress); err != nil {
		return dispatchAccountUIDs{}, err
	}
	listenerPeers := appPeers
	if s.listenerAsksServiceEnds {
		listenerPeers = append(slices.Clip(listenerPeers), podPeer(listenerName))
	}
	if err := policy(listenerName, networkingv1.NetworkPolicyIngressRuleArray{
		ingressFrom(core.DefaultListenerPort, listenerPeers),
	}); err != nil {
		return dispatchAccountUIDs{}, err
	}
	return uids, nil
}

func dispatchMigrateJobName(s dispatchSettings) string {
	return "migrate-" + s.hostname
}

func newDispatchMigrateJob(ctx *pulumi.Context, name, namespace string, deadlineSeconds int, template corev1.PodTemplateSpecArgs, opts ...pulumi.ResourceOption) (*batchv1.Job, error) {
	wait := dispatchMigrateJobWait(deadlineSeconds)
	return batchv1.NewJob(ctx, name, &batchv1.JobArgs{
		Metadata: &metav1.ObjectMetaArgs{
			Namespace:   pulumi.String(namespace),
			Annotations: pulumi.StringMap{"pulumi.com/replaceUnready": pulumi.String("true")},
		},
		Spec: &batchv1.JobSpecArgs{
			BackoffLimit:          pulumi.Int(2),
			ActiveDeadlineSeconds: pulumi.Int(deadlineSeconds),
			Template:              template,
		},
	}, append([]pulumi.ResourceOption{
		pulumi.Timeouts(&pulumi.CustomTimeouts{Create: wait, Update: wait}),
		pulumi.ReplaceOnChanges([]string{"*"}),
	}, opts...)...)
}

func dispatchMigrateJobWait(seconds int) string {
	if seconds%60 == 0 {
		return strconv.Itoa(seconds/60) + "m"
	}
	return strconv.Itoa(seconds) + "s"
}

func dispatchAppPod(s dispatchSettings, container *corev1.ContainerArgs, initContainers corev1.ContainerArray, volumes corev1.VolumeArray, connectionName pulumi.StringInput, priorityClassName pulumi.StringPtrInput) corev1.PodSpecArgs {
	return corev1.PodSpecArgs{
		ServiceAccountName: pulumi.String(s.hostname), TerminationGracePeriodSeconds: pulumi.Int(s.graceSeconds), EnableServiceLinks: pulumi.Bool(false),
		PriorityClassName: priorityClassName,
		Containers:        corev1.ContainerArray{container},
		InitContainers: append(initContainers,
			corev1.ContainerArgs{
				Name: pulumi.String("cloud-sql-proxy"), Image: pulumi.String(s.images.proxy), RestartPolicy: pulumi.String("Always"),
				Args:      pulumi.StringArray{pulumi.String("--private-ip"), pulumi.String("--structured-logs"), pulumi.String("--address=127.0.0.1"), pulumi.String("--port=5432"), pulumi.String("--health-check"), pulumi.String("--http-address=0.0.0.0"), pulumi.String("--http-port=9801"), connectionName},
				Resources: sizedResources(s.appResources.proxyCPU, s.appResources.proxyMemory, s.appResources.proxyEphemeralStorage), SecurityContext: &corev1.SecurityContextArgs{RunAsNonRoot: pulumi.Bool(true)},
				StartupProbe: &corev1.ProbeArgs{
					HttpGet:       &corev1.HTTPGetActionArgs{Path: pulumi.String("/startup"), Port: pulumi.Int(9801)},
					PeriodSeconds: pulumi.Int(dispatchProxyStartupPeriodSeconds), TimeoutSeconds: pulumi.Int(dispatchProxyStartupTimeoutSeconds), FailureThreshold: pulumi.Int(dispatchProxyStartupFailures),
				},
				LivenessProbe: &corev1.ProbeArgs{
					HttpGet:       &corev1.HTTPGetActionArgs{Path: pulumi.String("/liveness"), Port: pulumi.Int(9801)},
					PeriodSeconds: pulumi.Int(10), TimeoutSeconds: pulumi.Int(5), FailureThreshold: pulumi.Int(3),
				},
			},
		),
		Volumes: volumes,
	}
}

func dispatchNEGAnnotation(name string) string {
	value, err := json.Marshal(struct {
		ExposedPorts map[string]map[string]string `json:"exposed_ports"`
		Zones        []string                     `json:"zones"`
	}{map[string]map[string]string{"8766": {"name": name}}, []string{"*"}})
	if err != nil {
		panic(err)
	}
	return string(value)
}

func objectMeta(name, namespace string) *metav1.ObjectMetaArgs {
	return &metav1.ObjectMetaArgs{Name: pulumi.String(name), Namespace: pulumi.String(namespace)}
}
