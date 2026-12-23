package gcp

import (
	"encoding/json"
	"errors"
	"fmt"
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

// dispatchSOCKS5Port is the port the front door's tailscaled binds its userspace SOCKS5 proxy on
// without natsInCluster, which its Service publishes, its NetworkPolicy admits, and the two
// workloads that dial the NATS hub through it name. With natsInCluster none of the four renders.
const dispatchSOCKS5Port = 1055

// agentSecretsTokenSeconds is the lifetime of the projected ServiceAccount token envoy-dispatch
// presents to the secrets broker. The broker refuses a token living longer than an hour from its
// issue, so the kubelet mints it for exactly that and rewrites it before it expires.
const agentSecretsTokenSeconds = 3600

// dispatchMergeBotRunnerAccount is the merge bot runner's ServiceAccount in the component's
// namespace. Its name is fixed rather than <hostname>-merge-bot-runner because the deployment's
// Workload Identity grant, made outside this component, names it.
const dispatchMergeBotRunnerAccount = "merge-bot-runner"

// clusterLocal is the in-cluster DNS name of Service name in namespace: what one pod calls
// another workload's Service at.
func clusterLocal(name, namespace string) string {
	return name + "." + namespace + ".svc.cluster.local"
}

// deploymentStrategy maps a resolved strategy onto a Deployment's. A Recreate strategy carries no
// rolling bounds, and so registers no rollingUpdate key at all.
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
- name: %s
  cluster:
    server: https://%s
    certificate-authority-data: %s
contexts:
- name: %s
  context:
    cluster: %s
    user: %s
current-context: %s
users:
- name: %s
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1beta1
      command: gke-gcloud-auth-plugin
      installHint: Install gke-gcloud-auth-plugin (gcloud components install gke-gcloud-auth-plugin)
      provideClusterInfo: true
      interactiveMode: Never
`, name, endpoint, ca, name, name, name, name, name)
}

// outputString is one resolved value of pulumi.All as the string it holds. A GCP output field is
// a *string, which the provider can leave nil (the cluster's WorkloadPool among them), so a nil
// or another type is an error rather than a panic inside ApplyT, which would kill the provider
// process.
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

// outputStrings is the resolved values of one pulumi.All as the strings they hold, each labelled
// by what it is: a value the provider left nil, or that is not a string, fails the apply naming
// the component and that label rather than killing the provider process. labels names the values
// in order, one label each.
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

// safeToEvictAnnotation, set to "false" on the pod template of each Dispatch Deployment that no
// PodDisruptionBudget covers, keeps the cluster autoscaler from evicting its pods to scale a node
// down; without it the autoscaler evicts a pod whenever it consolidates the pod's node. A template
// whose Deployment has a budget (appPdbMinAvailable, frontDoorPdbMinAvailable,
// listenerPdbMinAvailable) carries no annotation: the budget bounds every voluntary eviction, the
// autoscaler's among them, and lets the autoscaler move those pods as far as the budget allows.
// Autopilot honours the annotation as extended-duration protection: for up to seven days, from
// scale-down and node auto-upgrade only (node repair, maintenance and drains still evict), on a
// node of the pod's own whenever possible, and with each pod raised to at least 500m CPU and 512Mi
// memory, the floor Autopilot also holds a pod with pod anti-affinity to, which every Dispatch pod
// carries (dispatchSpread). So no pod here requests less: the resolver refuses an appCpu,
// appMemory, proxyCpu or proxyMemory that would take the app pod below that
// (newDispatchAppResources).
const safeToEvictAnnotation = "cluster-autoscaler.kubernetes.io/safe-to-evict"

// dispatchSpread keeps the pods selector matches, a Deployment's own, apart at any replica count:
// required pod anti-affinity on kubernetes.io/hostname, so a node holds one of them at most and a
// node's loss takes one pod, and a spread over topology.kubernetes.io/zone with maxSkew 1 that
// leaves a pod Pending (DoNotSchedule) rather than stacking a zone. minDomains 2 is what makes the
// zone spread hold on Autopilot: Autopilot creates nodes on demand and the scheduler counts only
// zones that already have nodes, so without it two pods could satisfy the spread in one zone.
// Old and new revisions count together (no matchLabelKeys), so a surge pod lands in another zone
// and on another node than the pods it replaces.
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

// secretChecksum is a component Secret's resourceVersion, stamped as checksum/<secret name> on the
// pod template of every Deployment whose containers read that Secret through their environment,
// which a running container never re-reads. The resourceVersion changes when the provider
// updates the Secret, so the pods roll after the update. An unchanged Secret keeps its version
// and rolls no pod. Secrets the component does not own (the NATS seed, the GitHub App key) carry
// no checksum.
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

// answersProbe is a startup or liveness probe of the HTTP server on the container's loopback port,
// and the clustered hub listener's readiness probe too (clusteredHubListenerPod): it fails only
// when the process does not answer at all. It asks /livez, which runs no dependency check:
// envoy-dispatch and envoy-listener each answer it 204 with no I/O. curl without -f exits 0
// whatever the status, so any HTTP answer passes, and neither a dependency outage nor a slow
// Postgres or NATS restarts every pod; --max-time 8 makes curl give up inside the probe's 9 s
// timeout.
func answersProbe(port, periodSeconds, failureThreshold int) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		Exec: &corev1.ExecActionArgs{Command: pulumi.StringArray{
			pulumi.String("curl"), pulumi.String("-sS"), pulumi.String("-o"), pulumi.String("/dev/null"), pulumi.String("--max-time"), pulumi.String("8"),
			pulumi.String("http://127.0.0.1:" + strconv.Itoa(port) + "/livez"),
		}},
		PeriodSeconds: pulumi.Int(periodSeconds), TimeoutSeconds: pulumi.Int(9), FailureThreshold: pulumi.Int(failureThreshold),
	}
}

// readyProbe is a readiness probe of the HTTP server on the container's loopback port: curl -f of
// its /healthz, which checks the process's dependencies, so a pod whose Postgres or NATS is
// unreachable is taken out of its Service without being restarted.
func readyProbe(port, periodSeconds, timeoutSeconds, failureThreshold int) *corev1.ProbeArgs {
	return dispatchHTTPProbe(port, "/healthz", periodSeconds, timeoutSeconds, failureThreshold)
}

func dispatchHTTPProbe(port int, path string, periodSeconds, timeoutSeconds, failureThreshold int) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		Exec:          &corev1.ExecActionArgs{Command: pulumi.StringArray{pulumi.String("curl"), pulumi.String("-fsS"), pulumi.String("http://127.0.0.1:" + strconv.Itoa(port) + path)}},
		PeriodSeconds: pulumi.Int(periodSeconds), TimeoutSeconds: pulumi.Int(timeoutSeconds), FailureThreshold: pulumi.Int(failureThreshold),
	}
}

// sleepPreStop holds a stopping container open for seconds before the kubelet signals it, while
// the pod's removal from its Service's endpoints reaches every node's proxy.
func sleepPreStop(seconds int) *corev1.LifecycleArgs {
	return &corev1.LifecycleArgs{PreStop: &corev1.LifecycleHandlerArgs{
		Exec: &corev1.ExecActionArgs{Command: pulumi.StringArray{pulumi.String("sleep"), pulumi.String(strconv.Itoa(seconds))}},
	}}
}

// Keep the app's apply wait and its startup probes on the same settings. The proxy is a native
// sidecar: its startup probe must pass before envoy-dispatch starts. Without migrateStep the app
// allows 30 minutes, because it migrates the database before listening; with it, the migrate Job
// has migrated before the app rolls, and the app's startup asks /livez for a minute.
const (
	dispatchProxyStartupPeriodSeconds  = 1
	dispatchProxyStartupTimeoutSeconds = 5
	dispatchProxyStartupFailures       = 60
	dispatchAppStartupPeriodSeconds    = 10
	dispatchAppStartupFailures         = 180
	dispatchStepStartupSeconds         = 2
	dispatchStepStartupFailures        = 30
	providerDeploymentAwaitSeconds     = 10 * 60
)

// dispatchAppAwaitSeconds is each app Deployment's Create and Update timeout. It covers the old
// pod's grace, then proxy startup, then app startup, with the provider's default ten minutes left
// for scheduling, image pulls, readiness and any minReadySeconds. In a roll above one replica the
// same margin also covers the pods after the first, which run no migration; the budget does not
// grow with the replica count. Use the longer of the proxy probe's period and timeout: 60
// attempts can each take 5 seconds, despite its 1-second period. Defaults: 35 + 300 + 1800 + 600
// = 2735 seconds, and 35 + 300 + 60 + 600 = 995 seconds with migrateStep.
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

// sizedResources is a container's equal requests and limits: its CPU and memory, and its
// ephemeral storage when one is given. Without one none is rendered and Autopilot gives the
// container its default.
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

// refuseDispatchSeed is value, a plain-typed Input of the component (the NATS seed secret's id),
// with a seed refused once it resolves: the output fails with a core.InputError naming input and
// never the value, so no child is registered with it.
func refuseDispatchSeed(value pulumi.StringInput, dispatch, input string) pulumi.StringOutput {
	return value.ToStringOutput().ApplyT(func(v string) (string, error) {
		if bus.HoldsSeed(v) {
			return "", fmt.Errorf("%s: %w", dispatch, core.InputErrorf(input, "%w", core.SeedRefusal(input)))
		}
		return v, nil
	}).(pulumi.StringOutput)
}

// iapAudienceRule is the audience IAP signs a request for when it reaches the app through a
// load balancer's backend service: /projects/<project number>/global/backendServices/<backend
// service id>, both numbers (https://cloud.google.com/iap/docs/signed-headers-howto, "Verifying
// the JWT payload", aud).
var iapAudienceRule = regexp.MustCompile(`^/projects/[0-9]+/global/backendServices/[0-9]+$`)

// dispatchIAPAudience is iapAudience as DISPATCH_IAP_AUDIENCE carries it, judged once it resolves:
// a seed is refused first, naming the input and never the value, as refuseDispatchSeed refuses
// one, and then any value of another form, naming the input and quoting the value, which is no
// secret. Dispatch holds each assertion's aud claim to this value as a string, so an audience of
// another form would admit no browser at all.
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

// dependsOnInput orders a child after the resources in's value comes from. A value used only for
// ordering reaches no input of the child, so the dependencies a consumer's output carries into the
// component would otherwise be lost; DependsOnInputs takes the dependencies of the output it is
// given, which are in's.
func dependsOnInput(in pulumi.StringInput) pulumi.ResourceOption {
	return pulumi.DependsOnInputs(in.ToStringOutput().ApplyT(func(string) []pulumi.Resource { return nil }).(pulumi.ResourceArrayOutput))
}

// refuseDispatchSecret is the one check every secret credential input of the component runs once
// it resolves (tailnetAuthKey, signInClientSecret): a blank or whitespace-only value is a
// credential that cannot work (the front door cannot join the tailnet, Dispatch refuses a blank
// sign-in secret at boot), so it is refused here, and so is one holding an nkey seed. Each
// refusal is a core.InputError naming input, and never the value.
func refuseDispatchSecret(v, dispatch, input string) error {
	if strings.TrimSpace(v) == "" {
		return fmt.Errorf("%s: %w", dispatch, core.InputErrorf(input, "%s is blank, which no credential is", input))
	}
	if bus.HoldsSeed(v) {
		return fmt.Errorf("%s: %w", dispatch, core.InputErrorf(input, "%w", core.SeedRefusal(input)))
	}
	return nil
}

// refuseDispatchSeedInSecret is value, a secret Input of the component, as a secret, with a blank
// value or one holding an nkey seed refused once it resolves: the output fails naming input and
// never the value, so no child is registered with it. ApplyT keeps value's secretness, and
// ToSecret marks the result secret whatever value's own marking.
func refuseDispatchSeedInSecret(value pulumi.StringInput, dispatch, input string) pulumi.StringOutput {
	return pulumi.ToSecret(value.ToStringOutput().ApplyT(func(v string) (string, error) {
		if err := refuseDispatchSecret(v, dispatch, input); err != nil {
			return "", err
		}
		return v, nil
	})).(pulumi.StringOutput)
}

// envVars is env, core.ListenerConfig's NAME=value rendering, as a container's environment, in
// its order.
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

// appendEnv adds the checked budget and peak pod count last, if a budget was given.
func (b dispatchConnectionBudget) appendEnv(env corev1.EnvVarArray) corev1.EnvVarArray {
	if b.budget == 0 {
		return env
	}
	return append(env, valueEnv("DISPATCH_CONNECTION_BUDGET", strconv.Itoa(b.budget)),
		valueEnv("DISPATCH_CONNECTION_PROCESSES", strconv.Itoa(b.processes)))
}

// The pod volumes of the secrets the app's pod mounts through the CSI driver beside the NATS seed,
// whose volume is natsSeedFile: the Azure embedder's key, the endpoint answerer's bearer token and
// the Legion state reader tokens. Each is the volume of its mountedSecrets entry, which names both
// the SecretProviderClass newDispatchKubernetes registers for it and the pod volume that mounts
// that class (csiVolume).
const (
	dispatchAzureKeyVolume          = "azure-embed-key"
	dispatchChatTokenVolume         = "chat-token"
	dispatchLegionStateTokensVolume = "legion-state-tokens"
)

// dispatchLegionStateTokenDir is where the app's pod mounts the Legion state reader tokens, the
// directory DISPATCH_LEGION_STATE_TOKEN_DIR names: one file per project key.
const dispatchLegionStateTokenDir = "/var/run/secrets/legion-state-tokens"

// dispatchMountedSecret is one volume of Secret Manager secrets the pods mount through the Secret
// Manager add-on's CSI driver: input is the input whose resource paths name them, which the seed
// refusal and the existingCluster lookup's refusal name, volume is the pod volume that mounts them
// (csiVolume), backed by SecretProviderClass <hostname>-<volume> (secretClassName), and files
// reads each file that class mounts, and the secret it holds, from the component's args.
type dispatchMountedSecret struct {
	input, volume string
	files         func(*DispatchArgs) []dispatchSecretFile
}

// dispatchSecretFile is one file of a mounted volume: its name, and the Secret Manager secret's
// resource path whose latest version it holds.
type dispatchSecretFile struct {
	file   string
	secret pulumi.StringInput
}

// oneFile is a volume's files function for a volume of one file, file, holding the secret input
// reads.
func oneFile(file string, input func(*DispatchArgs) pulumi.StringInput) func(*DispatchArgs) []dispatchSecretFile {
	return func(a *DispatchArgs) []dispatchSecretFile {
		return []dispatchSecretFile{{file: file, secret: input(a)}}
	}
}

// csiVolume is the pod volume that mounts m: volume m.volume, read-only through the add-on's CSI
// driver, from the SecretProviderClass newDispatchKubernetes registers for m (secretClassName), so
// the class and the volume that mounts it are named from the one entry.
func (m dispatchMountedSecret) csiVolume(s dispatchSettings) corev1.VolumeArgs {
	return corev1.VolumeArgs{Name: pulumi.String(m.volume), Csi: &corev1.CSIVolumeSourceArgs{
		Driver: pulumi.String("secrets-store-gke.csi.k8s.io"), ReadOnly: pulumi.Bool(true), VolumeAttributes: pulumi.StringMap{"secretProviderClass": pulumi.String(s.secretClassName(m.volume))},
	}}
}

// dispatchMountedSecrets is the list mountedSecrets gives, in its order.
type dispatchMountedSecrets []dispatchMountedSecret

// byVolume is the entry of secrets whose pod volume is volume, and whether secrets holds one: a
// pod mounts that volume exactly while it does, built from that entry (csiVolume).
func (secrets dispatchMountedSecrets) byVolume(volume string) (dispatchMountedSecret, bool) {
	for _, m := range secrets {
		if m.volume == volume {
			return m, true
		}
	}
	return dispatchMountedSecret{}, false
}

// mountedSecrets lists the Secret Manager secrets the pods mount through the CSI driver, in the
// order newDispatchKubernetes registers their SecretProviderClasses, one for each: natsSeedSecret
// without natsAudience, which both pods mount; azureEmbedKeySecret with the Azure embedder's key
// form; chatTokenSecret with the endpoint answerer; and legionStateTokens, one file per project,
// where it names any, the last three of which the app's pod mounts. It is the one list of them:
// newDispatchKubernetes registers a class for each entry it lists and none for any other, a pod
// mounts an entry's volume exactly while it lists that entry (byVolume), and lookupDispatchCluster
// refuses a cluster with the add-on off exactly while it lists one, naming the NATS seed without
// natsAudience, as the refusal always did, whatever else it lists, and with natsAudience each
// input it lists, in its order.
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

// secretClassName is the name of the SecretProviderClass that backs the pod volume volume, one of
// mountedSecrets': <hostname>-<volume>, which the class registers under and the volume mounts.
func (s dispatchSettings) secretClassName(volume string) string {
	return s.hostname + "-" + volume
}

// dispatchAccountUIDs are the uids of the app's and the listener's ServiceAccounts
// (dispatchServiceAccountUID), the serviceAccountUid and listenerServiceAccountUid outputs. The
// listener's is the pods' NATS credential's, "" with natsAudience, where its pods mount no seed
// and nothing reads its uid.
type dispatchAccountUIDs struct{ app, listener pulumi.StringOutput }

// newDispatchKubernetes registers the component's Kubernetes provider, built from the cluster
// half's kubeconfig, whichever cluster that is, and every Kubernetes object on it, each a child of
// the component that depends on the cluster half's waitFor: the component's own Cluster, or nothing
// for a cluster existingCluster names. It also prepares the pods' NATS credential
// (newDispatchNATSCredential): without natsAudience that registers the NATS seed's two grants by
// uid where dispatchSettings.natsSeedGrantsByUID holds, which take the app's and the listener's
// ServiceAccounts' uids and so follow those accounts, and with natsAudience nothing; and it
// registers the SecretProviderClass of each secret mountedSecrets lists, the NATS seed's among
// them without natsAudience. It answers with both accounts' uids.
func newDispatchKubernetes(ctx *pulumi.Context, comp *Dispatch, name string, args *DispatchArgs, s dispatchSettings, cloud *dispatchCluster, database *dispatchDatabase) (dispatchAccountUIDs, error) {
	dispatch := dispatchType + " " + name
	// Without mutable ConfigMaps and Secrets, Pulumi deletes a fixed-name object before
	// recreating it. Pods starting in that gap cannot mount their serve config or read credentials.
	// A serve config update needs no pod rollout (see newDispatchFrontDoor).
	// The cluster half decides when to set clusterIdentifier and why.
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
		if _, err := corev1.NewNamespace(ctx, s.namespace, &corev1.NamespaceArgs{Metadata: &metav1.ObjectMetaArgs{Name: pulumi.String(s.namespace)}}, child...); err != nil {
			return dispatchAccountUIDs{}, err
		}
	}
	// The app runs as ServiceAccount <hostname>, which Workload Identity lets mount the NATS seed,
	// or which with natsAudience the NATS auth service admits the app's projected token of, and
	// whose token the app presents (serviceAccountSubject): to the listener, which takes a send's
	// role mark from that account alone, to the secrets broker and to Entra. The listener runs as
	// <hostname>-listener, an account of its own granted the NATS seed and nothing else, or nothing
	// at all with natsAudience, and the front door's pods as <hostname>-tailnet
	// (newDispatchFrontDoor); neither can project a token naming the app's account.
	appAccount, err := corev1.NewServiceAccount(ctx, s.hostname, &corev1.ServiceAccountArgs{Metadata: metadata(s.hostname)}, child...)
	if err != nil {
		return dispatchAccountUIDs{}, err
	}
	dispatchSecretName := s.hostname + "-dispatch"
	// DATABASE_URL names the login databaseUser and the database databaseName, each dispatch when
	// its input is unset, through the proxy on loopback. The password is databasePassword, which
	// only beside existingDatabaseInstance is taken, or else the generated one. url.UserPassword
	// escapes what a URL's userinfo reserves and leaves a letter or a digit as it is, so the
	// generated password, all letters and digits, needs no escaping. The names are Postgres identifiers
	// (dispatchDatabaseIdentifier), which need no escaping.
	password := database.password.Result
	if args.DatabasePassword != nil {
		password = refuseDispatchSeedInSecret(args.DatabasePassword, dispatch, "databasePassword")
	}
	databaseURL := password.ApplyT(func(password string) string {
		return "postgres://" + url.UserPassword(s.databaseUser, password).String() + "@127.0.0.1:5432/" + s.databaseName + "?sslmode=disable"
	}).(pulumi.StringOutput)
	// auth.ParseSigningKeys reads generations in order, separated by one space. A single
	// generation must keep the existing signing bytes so a session still verifies
	// (TestDispatchDefaultSigningKeySetIsTodaysOneKey).
	results := make(pulumi.StringArray, 0, len(database.signing))
	for _, key := range database.signing {
		results = append(results, key.Result)
	}
	signingKey := results.ToStringArrayOutput().ApplyT(func(keys []string) string {
		return strings.Join(keys, " ")
	}).(pulumi.StringOutput)
	// The Web Push key has no keepers and is independent of signing key rotation:
	// replacing it would invalidate existing subscriptions.
	pushKey, err := random.NewRandomBytes(ctx, s.hostname+"-push-vapid-key", &random.RandomBytesArgs{
		Length: pulumi.Int(32),
	}, pulumi.Parent(comp), pulumi.Protect(s.deletionProtection))
	if err != nil {
		return dispatchAccountUIDs{}, err
	}
	pushVAPIDKey := pushKey.Base64.ApplyT(func(value string) string {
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
	// The sign-in client secret is one key of this Secret only where sign-in is on: without the
	// sign-in inputs signInClientSecret is nil, which refuseDispatchSeedInSecret cannot take, and
	// the app reads no such variable anyway.
	dispatchData := pulumi.StringMap{
		"DATABASE_URL":            databaseURL,
		"DISPATCH_SIGNING_KEY":    signingKey,
		"DISPATCH_PUSH_VAPID_KEY": pushVAPIDKey,
	}
	if s.sharedAgentToken {
		dispatchData["DISPATCH_AGENT_TOKEN"] = database.agentToken
	}
	if s.signInOn {
		dispatchData["DISPATCH_SIGNIN_CLIENT_SECRET"] = refuseDispatchSeedInSecret(args.SignInClientSecret, dispatch, "signInClientSecret")
	}
	if s.eventStore {
		dispatchData[dispatchEventStorePasswordKey] = dispatchEventStorePassword(args.EventStore.SchemaPassword, dispatch)
	}
	dispatchSecret, err := corev1.NewSecret(ctx, dispatchSecretName, &corev1.SecretArgs{Metadata: metadata(dispatchSecretName), StringData: dispatchData}, child...)
	if err != nil {
		return dispatchAccountUIDs{}, err
	}
	// The listener's Deployment, Service, ServiceAccount and bearer Secret share one name.
	// A separate Secret keeps DATABASE_URL, DISPATCH_SIGNING_KEY and DISPATCH_PUSH_VAPID_KEY
	// out of the listener. Its account cannot project the app's identity: dispatch_cloud.go
	// grants it only the NATS seed, and no grant with natsAudience.
	listenerName := s.hostname + "-listener"
	listenerSecret, err := corev1.NewSecret(ctx, listenerName, &corev1.SecretArgs{
		Metadata: metadata(listenerName), StringData: pulumi.StringMap{"ENVOY_API_TOKEN": database.listenerToken.Result},
	}, child...)
	if err != nil {
		return dispatchAccountUIDs{}, err
	}
	listenerAccount, err := corev1.NewServiceAccount(ctx, listenerName, &corev1.ServiceAccountArgs{Metadata: metadata(listenerName)}, child...)
	if err != nil {
		return dispatchAccountUIDs{}, err
	}
	// The app's uid is the serviceAccountUid output in either mode; the listener's comes with the
	// pods' NATS credential, which reads it only where the pods mount the seed. The NATS seed's
	// grants by uid, which take each account's uid, register with the rest of that credential, after
	// both accounts and before the seed's SecretProviderClass (newDispatchNATSCredential). secrets is
	// the one list of the secrets the pods mount through the CSI driver (mountedSecrets): the
	// classes below register from it, and each pod volume that mounts one is built from its entry.
	appUID := dispatchServiceAccountUID(ctx, dispatch, s.hostname, appAccount)
	secrets := s.mountedSecrets()
	nats, err := newDispatchNATSCredential(ctx, comp, name, args, s, secrets, cloud, database, appUID, listenerAccount)
	if err != nil {
		return dispatchAccountUIDs{}, err
	}
	uids := dispatchAccountUIDs{app: appUID, listener: nats.listenerUID}
	// The migration Job, made only with migrateStep, waits for these and for its own policy.
	migratePrerequisites := []pulumi.Resource{appAccount}

	// One SecretProviderClass for each entry mountedSecrets lists, in its order, and none for any
	// other, the classes differing in nothing else: the CSI driver reads each Secret Manager secret
	// the consumer's Input names, at its latest version, and mounts it as the file its entry names,
	// in the pod volume that names the class (csiVolume). input is that Input's own schema
	// name, which the seed refusal names (refuseDispatchSeed): a seed there fails the output, so no
	// child is registered with it. The rendered YAML is what the goldens hold, so writing it once
	// changes nothing about what is applied.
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

	// Every pod reaches the listener, and in the SOCKS5 mode the front door's proxy, over the
	// network, at their Services, since each workload runs in pods of its own and each scales by
	// its own replica count. With natsInCluster no proxy runs: the empty socks5Proxy is what leaves
	// ENVOY_NATS_SOCKS5_PROXY off both workloads, which then dial natsUrl themselves.
	tailnetName := s.hostname + "-tailnet"
	socks5Proxy := s.socks5Proxy()
	listenerURL := dispatchListenerURL(s)

	// natsURL is the one NATS URL once checked: every container reads this output rather than the
	// raw input, so envoy-dispatch's NATS_URLS is never an unchecked copy beside the listener's
	// checked environment.
	natsURL := args.NatsUrl.ToStringOutput().ApplyT(func(url string) (string, error) {
		if _, err := dispatchListenerEnv(s, nats.env, listenerName, url); err != nil {
			return "", fmt.Errorf("%s: %w", dispatch, err)
		}
		return url, nil
	}).(pulumi.StringOutput)
	// The listener verifies Dispatch's own projected service-account token, minted by this
	// cluster's issuer for the listener's own URL as its audience, admits that account alone on
	// the projected-token branch, and takes a send's role mark from it alone
	// (dispatchListenerIdentityEnv). The issuer is an Output, rendered once the cluster's project,
	// location and name resolve.
	listenerEnv := pulumi.All(natsURL, cloud.issuer).ApplyT(func(values []any) (corev1.EnvVarArray, error) {
		parts, err := outputStrings(dispatch, values, "the NATS URL", "the cluster's issuer")
		if err != nil {
			return nil, err
		}
		env, err := dispatchListenerEnv(s, nats.env, listenerName, parts[0])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dispatch, err)
		}
		return append(env, dispatchListenerIdentityEnv(s, parts[1], listenerURL)...), nil
	}).(corev1.EnvVarArrayOutput)

	// Unset, the pods name no priority class. Set, the class is read once and the workloads
	// wait on the read: Kubernetes refuses every pod naming a class that does not exist, and at
	// one replica Recreate would already have stopped the old pod, so a missing class fails the
	// preview or update instead of leaving a workload down.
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

	// deployment registers a workload and its PodDisruptionBudget
	// when pdbMinAvailable is set. A pod wears app=<its own name> alone, which its Deployment's
	// selector, its spreading (dispatchSpread) and its budget match. Service <hostname> selects
	// the only app workload serving the API. An autoscaled Deployment renders no replica count,
	// leaving it to the autoscaler. The annotations carry checksums of Secrets the pod reads and
	// safe-to-evict when no budget covers it (dispatchPodAnnotations).
	// creator is whether the workload's pods create JetStream consumers, which the app's and the
	// listener's do and the front door's do not: a creator's Deployment takes the writer hold's
	// update rule (heldReplacement) while replaceUnderHold is set, and every other Deployment keeps
	// the strategy its replica count (or the autoscaler's minimum) and maxSurge give it and is
	// waited for.
	deployment := func(name string, replicas, maxSurge int, autoscaled bool, pdbMinAvailable int, annotations pulumi.StringMap, pod corev1.PodSpecArgs, creator bool, opts ...pulumi.ResourceOption) (*appsv1.Deployment, error) {
		selector := &metav1.LabelSelectorArgs{MatchLabels: pulumi.StringMap{"app": pulumi.String(name)}}
		pod.Affinity, pod.TopologySpreadConstraints = dispatchSpread(selector)
		pod.PriorityClassName = priorityClassName
		opts = append(opts, priorityClassWait...)
		meta, strategy := metadata(name), dispatchStrategyFor(replicas, maxSurge)
		if creator && s.replaceUnderHold {
			strategy = heldReplacement(meta)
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
		// The budget covers its own Deployment's pods alone, by the label that Deployment's
		// selector matches, under the Deployment's own name. It keeps the default
		// unhealthyPodEvictionPolicy (IfHealthyBudget), so it also holds a pod that is not ready
		// while the budget is not met: envoy-dispatch reports not ready whenever Postgres is
		// briefly unreachable (a Cloud SQL failover, the proxy sidecar restarting) and
		// envoy-listener whenever NATS is, a front-door pod's own eviction in the same drain among
		// the causes, and evicting then would turn a blip into a cold restart.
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
	// serviceWith is the Service name on port, with annotations on it where there are any, and
	// service the same with none.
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
	appPeers := make(networkingv1.NetworkPolicyPeerArray, len(appPodNames), len(appPodNames)+1)
	for i, app := range appPodNames {
		appPeers[i] = podPeer(app)
	}

	// The merge window's conflict worker, only with mergeWindowImage: one pod of its own
	// (dispatchMergeWindowPod), its Service, and a policy that admits the app's pods alone, since
	// the worker's API has no authentication of its own. It holds no Dispatch secret: each request
	// carries the fetch token it needs.
	if args.MergeWindowImage != "" {
		mergeWindowName := dispatchMergeWindowName(s)
		if _, err := deployment(mergeWindowName, 1, dispatchDefaultMaxSurge, false, 0, dispatchPodAnnotations(0, nil), dispatchMergeWindowPod(args.MergeWindowImage), false); err != nil {
			return dispatchAccountUIDs{}, err
		}
		if _, err := service(mergeWindowName, dispatchMergeWindowPort); err != nil {
			return dispatchAccountUIDs{}, err
		}
		if err := policy(mergeWindowName, networkingv1.NetworkPolicyIngressRuleArray{ingressFrom(dispatchMergeWindowPort, appPeers)}); err != nil {
			return dispatchAccountUIDs{}, err
		}
	}

	// The merge bot runner's account, rendered before any runner exists so that the deployment can
	// grant it its Google account first. It automounts no token: the runner calls no Kubernetes API.
	if _, err := corev1.NewServiceAccount(ctx, s.hostname+"-"+dispatchMergeBotRunnerAccount, &corev1.ServiceAccountArgs{
		Metadata:                     googleAccountMeta(metadata(dispatchMergeBotRunnerAccount), args.MergeBotRunnerGoogleServiceAccount),
		AutomountServiceAccountToken: pulumi.Bool(false),
	}, child...); err != nil {
		return dispatchAccountUIDs{}, err
	}

	// The front door, one thing and registered as one: the Tailscale Service svc:<hostname> itself
	// (newDispatchTailscaleService), with tailnetAuthKey the Secret holding the key its pods join the
	// tailnet with, the children newDispatchFrontDoor builds and renders its pod from (its TLS
	// Secret, its Serve config, its account and that account's Role and RoleBinding),
	// frontDoorReplicas pods hosting that Service, the name every reader reaches Dispatch at, the
	// Service the app and the listener dial their SOCKS5 proxy at without natsInCluster, and the
	// policy fencing that proxy. The Deployment is recreated at one pod and rolled above it, so by
	// default a roll never leaves the name to a single pod, and only the auth key's checksum is on
	// its template, none with tailnetIdentity, which joins by a federated identity and needs no
	// Secret: a renewed certificate in its TLS Secret rolls no pod. Without the tailnet inputs none
	// of this is registered: nothing here has a value to render from, the credential and the tags
	// the front door's nodes advertise among them, and readers reach the app inside the cluster
	// instead. The two gates, the tailnet inputs and tailnetIdentity unset, are also what keep a nil
	// tailnetAuthKey away from refuseDispatchSeedInSecret, which would dial ToStringOutput on it and
	// take the provider down with it: the resolver requires the key where both pass.
	var frontDoorResources []pulumi.Resource
	if s.frontDoor {
		var checksums map[string]*corev1.Secret
		if args.TailnetIdentity == nil {
			authKeyName := s.hostname + tailnetAuthKeySuffix
			authKeySecret, err := corev1.NewSecret(ctx, authKeyName, &corev1.SecretArgs{Metadata: metadata(authKeyName), StringData: pulumi.StringMap{"TS_AUTHKEY": refuseDispatchSeedInSecret(args.TailnetAuthKey, dispatch, "tailnetAuthKey")}}, child...)
			if err != nil {
				return dispatchAccountUIDs{}, err
			}
			checksums = map[string]*corev1.Secret{authKeyName: authKeySecret}
		}
		tailscaleService, err := newDispatchTailscaleService(ctx, comp, s, database.waitFor)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		frontDoorPod, frontDoorOpts, err := newDispatchFrontDoor(ctx, s, tailscaleService, database.waitFor, args.TailnetIdentity, metadata, child)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		tailnet, err := deployment(tailnetName, s.frontDoorReplicas, dispatchDefaultMaxSurge, false, s.disruption.frontDoorPDBMinAvailable,
			dispatchPodAnnotations(s.disruption.frontDoorPDBMinAvailable, checksums), frontDoorPod, false, frontDoorOpts...)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		// Whatever reaches the proxy gets tailnet egress as a front-door node. Only the app
		// workloads and the listener that dial the hub through it may connect. With natsInCluster no
		// proxy runs and the front door admits nothing at all: the Service is not registered, and
		// port 1055 being the policy's only rule today, the policy is still created with an empty
		// Ingress, which denies every source.
		frontDoorIngress := networkingv1.NetworkPolicyIngressRuleArray{}
		if !s.natsInCluster {
			socks5Service, err := service(tailnetName, dispatchSOCKS5Port)
			if err != nil {
				return dispatchAccountUIDs{}, err
			}
			frontDoorResources = []pulumi.Resource{tailnet, socks5Service}
			frontDoorIngress = append(frontDoorIngress, ingressFrom(dispatchSOCKS5Port, append(appPeers, podPeer(listenerName))))
		}
		if err := policy(tailnetName, frontDoorIngress); err != nil {
			return dispatchAccountUIDs{}, err
		}
	}
	// In the SOCKS5 mode the listener dials the NATS hub through the front door's proxy and waits
	// for its pod and its Service; the app, which dials the same proxy, does not. envoy-listener
	// exits when its first bus connection fails (packages/envoy/cmd/listener/main.go), so a
	// listener pod started before the proxy exists never goes ready and the rollout waits it out:
	// that wait earns its keep. envoy-dispatch serves without the bus: its /healthz readiness
	// reads Postgres alone, reporting nats false meanwhile, and its bus clients connect in the
	// background once the proxy answers, so the app pod goes ready and serves either way. It
	// waited only so that it started connected, and that is now outweighed: during the cutover
	// the front door is deliberately away while the database's availability type changes, and the
	// server must come back inside that stop rather than behind the front door. Its database
	// ordering is untouched by this — database.connectionName, the component's own instance's
	// ConnectionName, is a cloud-sql-proxy argument on the app's own pod, so the pod still waits
	// for that instance; an instance existingDatabaseInstance names exists before the component
	// runs, and the pod waits only for what the consumer's value comes from. With natsInCluster
	// the listener does not wait either: the proxy was the only reason it did, the port-1055
	// Service is not registered at all, and waiting would let a front-door outage hold up a
	// listener rollout that no longer depends on it. Without a front door there is nothing to
	// wait for, and the sandbox is in-cluster NATS by the resolver's own rule.
	frontDoor := pulumi.DependsOn(frontDoorResources)
	// Without natsAudience both also mount the NATS seed, which a pod can read only once its
	// principal holds roles/secretmanager.secretAccessor on the secret, so each waits for its own
	// account's grants the component registers, by name and by uid, rather than racing IAM on the
	// first deployment: the listener here, the app below (dispatchNATSCredential's grants). With
	// natsAudience each presents its own account's projected token, and there is no grant to wait
	// for; with callerOwnsNetworkAdmissionAndSeedIam the consumer's other program holds the grants,
	// and the component registers none to wait for.
	listenerGrants := pulumi.DependsOn(nats.listenerGrants)

	// The listener runs under its own ServiceAccount, <hostname>-listener, which is what mounts
	// the NATS seed through Workload Identity, or, with natsAudience, what the projected token it
	// presents to the NATS auth service names, with listenerReplicas pods. Above one it needs an
	// envoy image whose listener holds a delivery lease: there a standby pod is Ready and serves
	// /v1 and the webhooks
	// while only the lease holder delivers, a SIGTERM hands the lease over in about a second, and a
	// killed holder's lease is taken over in about six. Readiness is /healthz, which answers within
	// 5 s, so the probe allows 6; startup and liveness only ask that the listener answers
	// (answersProbe). The pre-stop wait keeps a stopping pod answering /v1 while its removal from
	// the Service propagates, and the 40 s grace period covers those 5 s and the listener's own
	// stop of 28 s, with the margin listenerGraceMargin names. That 28 s is three hard deadlines
	// the listener sets itself and holds as constants, stopHTTPGrace, stopLaneGrace and
	// stopClientDrain, summed as stopBudget (packages/envoy/cmd/listener/main.go), whose own test
	// holds this pod's golden to that sum and that margin. They cannot overrun, so the margin
	// covers the kubelet's own latency between the pre-stop hook's return and SIGTERM, the
	// container's teardown and a late tick on a loaded node, and not a listener that runs over.
	// This pod and the clustered hub's listener pod run the same binary at the same budget, and
	// what holds the two graces equal is
	// TestDispatchAndClusteredHubListenerPodsStopInsideTheirGrace, which reads both. With the seed,
	// seed-stat runs first (seedStatContainer), on the listener's image, so the pod's log shows the
	// seed file's attributes as the listener finds them through the CSI driver.
	natsMount := natsCredentialMount(nats.volume)
	listenerContainer := corev1.ContainerArgs{
		Name: pulumi.String("envoy-listener"), Image: pulumi.String(s.images.envoy), Resources: resources("500m", "512Mi"), Env: listenerEnv, VolumeMounts: corev1.VolumeMountArray{natsMount},
		Lifecycle: sleepPreStop(5), StartupProbe: answersProbe(core.DefaultListenerPort, 5, 60), LivenessProbe: answersProbe(core.DefaultListenerPort, 10, 3), ReadinessProbe: readyProbe(core.DefaultListenerPort, 5, 6, 2),
	}
	listenerPod := corev1.PodSpecArgs{
		ServiceAccountName: pulumi.String(listenerName), TerminationGracePeriodSeconds: pulumi.Int(40), EnableServiceLinks: pulumi.Bool(false),
		Containers: corev1.ContainerArray{listenerContainer},
		Volumes:    corev1.VolumeArray{nats.volume},
	}
	if nats.seeded {
		listenerPod.InitContainers = corev1.ContainerArray{seedStatContainer(listenerContainer, natsMount)}
	}
	listenerAnnotations := dispatchPodAnnotations(s.disruption.listenerPDBMinAvailable, map[string]*corev1.Secret{listenerName: listenerSecret})
	if _, err := deployment(listenerName, s.listenerReplicas, dispatchDefaultMaxSurge, false, s.disruption.listenerPDBMinAvailable, listenerAnnotations, listenerPod, true, frontDoor, listenerGrants); err != nil {
		return dispatchAccountUIDs{}, err
	}
	if _, err := service(listenerName, core.DefaultListenerPort); err != nil {
		return dispatchAccountUIDs{}, err
	}

	// The app and its migrate Job share this environment. The listener and front door do not
	// use the broker relay, the GitHub App or the merge-group cancel's App settings.
	appEnv := corev1.EnvVarArray{valueEnv("HOME", "/home/envoy"), secretEnv("DATABASE_URL", dispatchSecretName, "DATABASE_URL")}
	if s.sharedAgentToken {
		appEnv = append(appEnv, secretEnv("DISPATCH_AGENT_TOKEN", dispatchSecretName, "DISPATCH_AGENT_TOKEN"))
	}
	appEnv = append(appEnv,
		secretEnv("DISPATCH_SIGNING_KEY", dispatchSecretName, "DISPATCH_SIGNING_KEY"),
		secretEnv("DISPATCH_PUSH_VAPID_KEY", dispatchSecretName, "DISPATCH_PUSH_VAPID_KEY"),
	)
	if args.MergeWindowImage != "" {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_WINDOW_WORKER_URL", dispatchMergeWindowURL(s)))
	}
	if len(args.MergeWindowRepos) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_WINDOW_REPOS", strings.Join(args.MergeWindowRepos, ",")))
	}
	if len(args.MergeWindowQueueCaps) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_WINDOW_QUEUE_CAPS", dispatchMergeWindowQueueCaps(args.MergeWindowQueueCaps)))
	}
	if len(args.MergeBotModes) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_BOT_MODES", dispatchMergeBotModes(args.MergeBotModes)))
	}
	if len(args.MergeBotGroupSizes) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_BOT_GROUP_SIZES", dispatchMergeBotGroupSizes(args.MergeBotGroupSizes)))
	}
	if len(args.MergeBotStacks) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_BOT_STACKS", dispatchMergeBotStacks(args.MergeBotStacks)))
	}
	// The four sign-in variables render together or not at all, in the place they always held, so
	// a deployment with sign-in on renders what it always rendered (gcp/testdata/dispatch-pod.golden)
	// and one without it names no client, no issuer and no domain. DISPATCH_SIGNIN_WORKSPACE_DOMAINS
	// follows the domain only with signInWorkspaceDomains, which needs sign-in on: the entries
	// comma-joined. The IAP door's three variables take that same place: the identity mode, the
	// audience, and the domain whose accounts may use Dispatch. DISPATCH_SERVER_URL is also the url
	// output's derivation (serverURL).
	// DISPATCH_SERVED_ORIGINS and then DISPATCH_FORMER_ORIGINS follow it, each only with a list to
	// render, then DISPATCH_TRUSTED_PROXY_RANGES, only with trustedProxyRanges, in every mode, and
	// DISPATCH_CONVERSATION_FRAME_ORIGINS, only with conversationFrameOrigins, in every mode that
	// takes it.
	// DISPATCH_PARENT_STATUS_RULE_PROJECTS comes next, only with parentStatusRuleProjects, in every
	// mode: it is no sign-in setting, and after the origins it moves none of the variables above it.
	if s.signInOn {
		appEnv = append(appEnv, secretEnv("DISPATCH_SIGNIN_CLIENT_SECRET", dispatchSecretName, "DISPATCH_SIGNIN_CLIENT_SECRET"),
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
	appEnv = append(appEnv, valueEnv("DISPATCH_SERVER_URL", s.serverURL()))
	if len(s.servedOrigins) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_SERVED_ORIGINS", strings.Join(s.servedOrigins, ",")))
	}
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
	if len(s.issueCreateOutageProjects) > 0 {
		appEnv = append(appEnv, valueEnv("DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS", strings.Join(s.issueCreateOutageProjects, " ")))
	}
	// DISPATCH_NATIVE_REMOVAL_STEP renders in every mode, on or off but never absent, so that a later
	// Dispatch build that refuses to start without it can reach a stack that already renders it.
	nativeRemovalStep := "off"
	if s.nativeRemovalStep {
		nativeRemovalStep = "on"
	}
	appEnv = append(appEnv, valueEnv("DISPATCH_LISTEN_HOST", "0.0.0.0"), valueEnv("DISPATCH_NATIVE_REMOVAL_STEP", nativeRemovalStep),
		corev1.EnvVarArgs{Name: pulumi.String("NATS_URLS"), Value: natsURL}, valueEnv("ENVOY_ALLOW_REMOTE_NATS", "1"), nats.env)
	// The proxy renders only in the SOCKS5 mode. The replica count follows it, only when set.
	// The stream's byte limit renders in the listener's environment alone (dispatchListenerEnv).
	if socks5Proxy != "" {
		appEnv = append(appEnv, valueEnv("ENVOY_NATS_SOCKS5_PROXY", socks5Proxy))
	}
	if s.natsReplicas > 0 {
		appEnv = append(appEnv, valueEnv("ENVOY_NATS_REPLICAS", strconv.Itoa(s.natsReplicas)))
	}
	// The consumer-name setting follows the replica count, only when it is set.
	// The listener's copy comes from core's Env (dispatchListenerEnv).
	if s.consumerNames != "" {
		appEnv = append(appEnv, valueEnv(core.EnvConsumerNames, s.consumerNames))
	}
	// Dispatch presents its own ServiceAccount's token to the listener, which verifies it against
	// this cluster's issuer and takes a send's role mark from that account alone
	// (dispatchListenerIdentityEnv). The kubelet mints it for the listener's URL as its audience
	// into a projected volume of its own, mounted read-only into envoy-dispatch alone, and rewrites
	// it in place before it expires; ENVOY_ACCOUNT_TOKEN_FILE names that file, which Dispatch reads
	// at every listener call, and no secret is stored for it. ENVOY_TOKEN stays beside it, the
	// listener's shared token, which Dispatch presents only on a call with no role mark that the
	// listener refused 401 on the account token twice: a listener of the release before verifies
	// no account token, and the app does not wait for the listener's rollout (a listener in the
	// SOCKS5 mode waits for the front door, which the app must not wait behind; the comment above
	// frontDoor), so a new app pod can reach an old listener pod while both roll. A send for a
	// role: route is never made on it.
	appEnv = append(appEnv, valueEnv("ENVOY_URL", listenerURL), valueEnv("ENVOY_ACCOUNT_TOKEN_FILE", dispatchAccountTokenFile), secretEnv("ENVOY_TOKEN", listenerName, "ENVOY_API_TOKEN"))
	appMounts := corev1.VolumeMountArray{natsMount}
	tokenMount, tokenVolume := dispatchAccountTokenVolume(listenerURL)
	appMounts = append(appMounts, tokenMount)
	appVolumes := corev1.VolumeArray{nats.volume}
	appVolumes = append(appVolumes, tokenVolume)
	appGrants := nats.appGrants
	if s.agentSecretsURL != "" {
		// Dispatch presents its own ServiceAccount's token to the broker, which reads the caller
		// from BROKER_API_ACCOUNTS. The kubelet mints it for the broker's audience into a projected
		// volume of its own, mounted read-only into envoy-dispatch alone, and rewrites it in place
		// before it expires; DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE names that file, which
		// Dispatch reads at call time. No secret is stored for it, so nothing waits on a grant.
		appEnv = append(appEnv, valueEnv("DISPATCH_AGENT_SECRETS_URL", s.agentSecretsURL), valueEnv("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", "/var/run/secrets/dispatch/agent-secrets-account-token"))
		appMounts = append(appMounts, corev1.VolumeMountArgs{Name: pulumi.String("agent-secrets-account-token"), MountPath: pulumi.String("/var/run/secrets/dispatch"), ReadOnly: pulumi.Bool(true)})
		appVolumes = append(appVolumes, corev1.VolumeArgs{Name: pulumi.String("agent-secrets-account-token"), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: corev1.VolumeProjectionArray{
			corev1.VolumeProjectionArgs{ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{Audience: pulumi.String(s.agentSecretsAudience), ExpirationSeconds: pulumi.Int(agentSecretsTokenSeconds), Path: pulumi.String("agent-secrets-account-token")}},
		}}})
	}
	brokerEnv, brokerMounts, brokerVolumes := s.broker.pod()
	appEnv = append(appEnv, brokerEnv...)
	appMounts = append(appMounts, brokerMounts...)
	appVolumes = append(appVolumes, brokerVolumes...)
	if s.oidcAudience != "" {
		// Dispatch verifies a caller's projected ServiceAccount token itself, which is how the
		// secrets broker's judge reads Dispatch. The issuer is this cluster's own unless
		// oidcIssuer names another, or names each cluster Dispatch trusts, so a token minted in
		// this cluster needs the audience alone; it is an Output there, rendered once the
		// cluster's project, location and name resolve. Dispatch refuses half the pair at boot
		// (oidc.PairFromEnv), so both render together.
		issuer := cloud.issuer
		if s.oidcIssuer != "" {
			issuer = pulumi.String(s.oidcIssuer).ToStringOutput()
		}
		appEnv = append(appEnv, corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_OIDC_ISSUER"), Value: issuer},
			valueEnv("DISPATCH_OIDC_AUDIENCE", s.oidcAudience))
	}
	if s.projectOwnerFallback != "" {
		appEnv = append(appEnv, valueEnv("DISPATCH_PROJECT_OWNER_FALLBACK", s.projectOwnerFallback))
	}
	if s.appClientID != "" {
		// The App key is one key of a Kubernetes Secret this component never creates: it exists at
		// run time (GKE SecretSync), so the Deployment does not wait on it.
		appEnv = append(appEnv, valueEnv("DISPATCH_APP_CLIENT_ID", s.appClientID), valueEnv("DISPATCH_APP_ID", s.appID), secretEnv("DISPATCH_APP_PEM_B64", s.appKeySecretName, s.appKeySecretKey))
		// The verdict App's id follows the App it runs under, only when given, so a deployment
		// that gives none renders what it rendered before the input.
		if s.verdictAppID != "" {
			appEnv = append(appEnv, valueEnv("DISPATCH_VERDICT_APP_ID", s.verdictAppID))
		}
	}
	if s.githubLinkClientSecretName != "" {
		// The client secret is supplied by an external sync, never read by the component.
		// settings_github.go in packages/envoy/cmd/dispatch fixes the one registered callback
		// at the canonical DISPATCH_SERVER_URL origin, regardless of where a link starts.
		appEnv = append(appEnv,
			secretEnv("DISPATCH_GITHUB_LINK_CLIENT_SECRET", s.githubLinkClientSecretName, s.githubLinkClientSecretKey),
			valueEnv("DISPATCH_GITHUB_LINK_CALLBACK_URL", s.serverURL()+"/auth/github/callback"))
	}
	if cancel := s.mergeGroupCancel; cancel.appClientID != "" {
		if len(cancel.workflows) > 0 {
			appEnv = append(appEnv, valueEnv("DISPATCH_MERGE_GROUP_CANCELS", strings.Join(cancel.workflows, ",")))
		}
		// The cancel App's key is one key of another Kubernetes Secret this component never
		// creates, so the Deployment does not wait on it either.
		appEnv = append(appEnv, valueEnv("DISPATCH_CANCEL_APP_CLIENT_ID", cancel.appClientID), valueEnv("DISPATCH_CANCEL_APP_ID", cancel.appID),
			secretEnv("DISPATCH_CANCEL_APP_PEM_B64", cancel.keySecretName, cancel.keySecretKey))
	}
	if s.azure.embedder {
		// Meaning search embeds on Azure AI Foundry. The endpoint, and the deployment when given,
		// are Inputs, rendered once they resolve, with a seed refused then.
		appEnv = append(appEnv, valueEnv("DISPATCH_EMBEDDER", "azure"),
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_AZURE_EMBED_ENDPOINT"), Value: refuseDispatchSeed(args.AzureEmbedEndpoint, dispatch, "azureEmbedEndpoint")},
			valueEnv("DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", strconv.Itoa(s.azure.tokensPerMinute)))
		if args.AzureEmbedDeployment != nil {
			appEnv = append(appEnv, corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_AZURE_EMBED_DEPLOYMENT"), Value: refuseDispatchSeed(args.AzureEmbedDeployment, dispatch, "azureEmbedDeployment")})
		}
	}
	if key, ok := secrets.byVolume(dispatchAzureKeyVolume); ok {
		// The key form: the key is read at run time from Secret Manager through its own
		// SecretProviderClass and volume, as the NATS seed is, both named from its entry in
		// secrets, which mountedSecrets lists with the key form alone, and the pods wait for its
		// grant.
		appEnv = append(appEnv, valueEnv("DISPATCH_AZURE_EMBED_KEY_FILE", "/var/run/secrets/azure-embed/key"))
		appMounts = append(appMounts, corev1.VolumeMountArgs{Name: pulumi.String(key.volume), MountPath: pulumi.String("/var/run/secrets/azure-embed"), ReadOnly: pulumi.Bool(true)})
		appVolumes = append(appVolumes, key.csiVolume(s))
		appGrants = append(appGrants, database.azureKeyAccessor)
	}
	if s.answerer.place == dispatchAnswererAzure {
		// The server generates text on an Azure AI Foundry chat deployment. The endpoint and the
		// deployment are Inputs, rendered once they resolve, with a seed refused then; the
		// api-version and the scope render only when their inputs are set, where Dispatch
		// otherwise sends no api-version and asks for the scope the embedder asks for. The sign-in
		// is the shared keyless credential below, which this form takes no API key beside.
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
		// The other form: an OpenAI-shaped service whose bearer token is read at run time from
		// Secret Manager through its own SecretProviderClass and volume, as the Azure embedder's
		// key is, and the pods wait for its grant (below).
		appEnv = append(appEnv, valueEnv("DISPATCH_ANSWERER", dispatchAnswererEndpoint),
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_CHAT_ENDPOINT"), Value: refuseDispatchSeed(args.ChatEndpoint, dispatch, "chatEndpoint")},
			valueEnv("DISPATCH_CHAT_MODEL", s.answerer.model))
	}
	if token, ok := secrets.byVolume(dispatchChatTokenVolume); ok {
		// That form's bearer token, whose class and volume are named from its entry in secrets,
		// which mountedSecrets lists with the endpoint answerer alone, so its variable follows the
		// answerer's own. DISPATCH_CHAT_TOKEN_FILE names the mounted file, which Dispatch re-reads
		// on every call; the CSI driver writes it when a pod starts and the cluster turns on no
		// Secret Manager rotation, so a rotation reaches Dispatch only when its pods restart.
		appEnv = append(appEnv, valueEnv("DISPATCH_CHAT_TOKEN_FILE", "/var/run/secrets/chat-token/token"))
		appMounts = append(appMounts, corev1.VolumeMountArgs{Name: pulumi.String(token.volume), MountPath: pulumi.String("/var/run/secrets/chat-token"), ReadOnly: pulumi.Bool(true)})
		appVolumes = append(appVolumes, token.csiVolume(s))
		appGrants = append(appGrants, database.chatTokenAccessor)
	}
	if tokens, ok := secrets.byVolume(dispatchLegionStateTokensVolume); ok {
		// The Legion state intake's read-only bearers, one file per project key in the directory
		// DISPATCH_LEGION_STATE_TOKEN_DIR names, whose class and volume are named from its entry in
		// secrets (daemon API contract entry 20261130025255), each bound to its entry's stateUrl in
		// DISPATCH_LEGION_STATE_TOKEN_URLS, the only URL Dispatch presents it to. The CSI driver
		// writes the files when a pod starts and the cluster turns on no Secret Manager rotation, so
		// a rotation reaches Dispatch only when its pods restart. The pods wait for every token's
		// grant.
		appEnv = append(appEnv, valueEnv("DISPATCH_LEGION_STATE_TOKEN_DIR", dispatchLegionStateTokenDir),
			valueEnv("DISPATCH_LEGION_STATE_TOKEN_URLS", s.legionStateTokenURLs))
		appMounts = append(appMounts, corev1.VolumeMountArgs{Name: pulumi.String(tokens.volume), MountPath: pulumi.String(dispatchLegionStateTokenDir), ReadOnly: pulumi.Bool(true)})
		appVolumes = append(appVolumes, tokens.csiVolume(s))
		for _, accessor := range database.legionStateTokenAccessors {
			appGrants = append(appGrants, accessor)
		}
	}
	if s.azure.keyless {
		// The shared sign-in, rendered whenever either feature is on Azure: the embedder in its
		// keyless form, the answerer in its only form. The kubelet projects a service-account token
		// for the federation's audience into the pod and rotates it before its hour runs out;
		// Dispatch re-reads the file on every exchange with Entra, whose federated credential
		// trusts the token's issuer and subject (the serviceAccountIssuer and
		// serviceAccountSubject outputs).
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
		// The profiler binds 127.0.0.1 inside the pod, so no Service or NetworkPolicy changes:
		// an operator reaches it through kubectl port-forward.
		appEnv = append(appEnv, valueEnv("DISPATCH_PPROF_PORT", strconv.Itoa(s.pprofPort)))
	}
	// The event store's ClickHouse, which Dispatch applies the event schema to. Only the worker
	// role's job event store migrations (telemetry.Run) reads its three settings, so they go where
	// appEnv would hold them only to a Deployment whose roles include worker (withEventStore). Its
	// password is a key of <hostname>-dispatch, whose checksum the pod carries, so a new password
	// rolls the app's pods.
	var eventStoreEnv corev1.EnvVarArray
	eventStoreAt := len(appEnv)
	if s.eventStore {
		eventStoreEnv = dispatchEventStoreEnv(args.EventStore, dispatch, dispatchSecretName)
	}
	withEventStore := func(base corev1.EnvVarArray, runsWorker bool) corev1.EnvVarArray {
		if len(eventStoreEnv) == 0 || !runsWorker {
			return base
		}
		return slices.Insert(slices.Clone(base), eventStoreAt, eventStoreEnv...)
	}
	if s.apiV1End != "" {
		// The end of /api/v1, which Dispatch holds /api/v1 requests to: a Sunset header while
		// it is ahead, 410 API_V1_ENDED once it has passed. It renders only when set, so a
		// deployment that leaves it unset renders the pod it always had.
		appEnv = append(appEnv, valueEnv("DISPATCH_API_V1_END", s.apiV1End))
	}
	const dispatchCommand = "/usr/local/bin/envoy-dispatch"
	// appContainer is an app workload's envoy-dispatch container without the probes and the
	// pre-stop hook, which the migrate Job's copy of it does not take.
	appContainer := func(cpu, memory string, env corev1.EnvVarArray) corev1.ContainerArgs {
		return corev1.ContainerArgs{
			Name: pulumi.String("envoy-dispatch"), Image: pulumi.String(s.images.envoy),
			Command:   pulumi.StringArray{pulumi.String(dispatchCommand)},
			Resources: sizedResources(cpu, memory, s.appResources.appEphemeralStorage),
			Env:       env, VolumeMounts: appMounts,
		}
	}
	// With the seed, seed-stat runs before the proxy, as on the listener pod. Every app pod and
	// the migrate Job keep that diagnostic with their container's image, resources and seed mount.
	appPod := func(container corev1.ContainerArgs) corev1.PodSpecArgs {
		var appInit corev1.ContainerArray
		if nats.seeded {
			appInit = append(appInit, seedStatContainer(container, natsMount))
		}
		return dispatchAppPod(s, &container, appInit, appVolumes, database.connectionName, priorityClassName)
	}
	// The Deployment of the entry that runs api waits for the Deployment of each other entry, so
	// the other entries register first and the entry that runs api last: an apply makes each other
	// entry's pods ready before it rolls the pods of the entry that runs api. So an apply that adds
	// a worker entry and takes worker from the entry that runs api fails, with the old pods still at
	// work, when the new worker pods do not become ready. No other entry's Deployment waits for
	// another's. Under replaceUnderHold every entry's Deployment takes heldReplacement, whose
	// skipAwaitAnnotation lets the apply go on without that readiness: the order holds, and the
	// operator's check of the running pods, not the apply, shows the replacement.
	ordered := slices.DeleteFunc(slices.Clone(s.roles), dispatchRole.hasAPI)
	if api := slices.IndexFunc(s.roles, dispatchRole.hasAPI); api >= 0 {
		ordered = append(ordered, s.roles[api])
	}
	// One container for each app Deployment, in the order they register: the single app's without
	// roles, or each entry's of ordered, so the last runs api either way.
	containers := make([]corev1.ContainerArgs, 0, max(1, len(ordered)))
	if len(ordered) == 0 {
		env := s.connectionBudgets[s.hostname].appendEnv(withEventStore(appEnv, true))
		containers = append(containers, appContainer(s.appResources.appCPU, s.appResources.appMemory, env))
	}
	for _, entry := range ordered {
		env := dispatchRoleEnv(withEventStore(appEnv, entry.runsWorker()), entry, s.connectionBudgets[entry.name])
		containers = append(containers, appContainer(entry.cpu, entry.memory, env))
	}
	// Every app workload and the migrate Job read the Dispatch Secret and ENVOY_TOKEN from the
	// listener's. Their resource versions roll every template, so a change runs the Job before
	// rolling the app.
	appSecrets := map[string]*corev1.Secret{dispatchSecretName: dispatchSecret, listenerName: listenerSecret}
	appGrantWait := pulumi.DependsOn(appGrants)
	appOpts := []pulumi.ResourceOption{appGrantWait}
	if s.migrateStep {
		jobName := "migrate-" + s.hostname
		migrate := containers[len(containers)-1]
		migrate.Command = pulumi.StringArray{pulumi.String(dispatchCommand), pulumi.String("migrate")}
		jobPod := appPod(migrate)
		jobPod.RestartPolicy = pulumi.String("OnFailure")
		// Keep the migration pod out of the app Service and PDB. Job names are auto-generated
		// so changes to the immutable pod template can replace the Job without a name collision.
		jobLabels := map[string]string{"dispatch-migrate": s.hostname}
		jobPodAnnotations := dispatchPodAnnotations(0, appSecrets)
		// The app's policy does not select the Job. Fence the proxy's health port on its pod
		// too, without blocking health checks from the node that runs it.
		jobPolicy, err := networkPolicy(ctx, jobName, s.namespace, jobLabels, nil, child...)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		migratePrerequisites = append(migratePrerequisites, jobPolicy)
		jobWait := dispatchMigrateJobWait(s.migrateDeadlineSeconds)
		jobOpts := append([]pulumi.ResourceOption{
			pulumi.Timeouts(&pulumi.CustomTimeouts{Create: jobWait, Update: jobWait}),
			pulumi.DependsOn(migratePrerequisites), pulumi.DependsOn(database.migrateWaitFor), appGrantWait,
		}, priorityClassWait...)
		job, err := batchv1.NewJob(ctx, jobName, &batchv1.JobArgs{
			Metadata: &metav1.ObjectMetaArgs{
				Namespace:   pulumi.String(s.namespace),
				Annotations: pulumi.StringMap{"pulumi.com/replaceUnready": pulumi.String("true")},
			},
			Spec: &batchv1.JobSpecArgs{
				BackoffLimit:          pulumi.Int(2),
				ActiveDeadlineSeconds: pulumi.Int(s.migrateDeadlineSeconds),
				Template: corev1.PodTemplateSpecArgs{
					Metadata: &metav1.ObjectMetaArgs{Labels: pulumi.ToStringMap(jobLabels), Annotations: jobPodAnnotations},
					Spec:     jobPod,
				},
			},
		}, append(jobOpts, child...)...)
		if err != nil {
			return dispatchAccountUIDs{}, err
		}
		appOpts = append(appOpts, pulumi.DependsOn([]pulumi.Resource{job}))
	}

	// A pod leaves routing asynchronously, and it does so alongside its own shutdown rather than
	// after it: the control plane takes the pod out of its EndpointSlice as soon as the deletion
	// timestamp appears, concurrently with the kubelet beginning graceful termination - the
	// pre-stop hook first, SIGTERM once the hook returns - and that removal then has to reach
	// every node's proxy and Tailscale Serve. envoy-dispatch closes its HTTP listener as the
	// signal arrives (packages/envoy/cmd/dispatch/shutdown.go), so the pre-stop wait runs
	// alongside the propagation and is sized to outlast it, holding the container open across that
	// window: a pod still being sent requests still answers them, and the image
	// (debian:bookworm-slim) carries /bin/sleep. The kubelet spends the hook and the signalled
	// shutdown inside the one terminationGracePeriodSeconds, so a wait is taken out of the
	// server's shutdown unless the pod's budget covers both: the wait is preStopSeconds (5 s of
	// routing window by default) and the grace period terminationGracePeriodSeconds (35 s by
	// default), which newDispatchDrain refuses under that wait plus the 30 s
	// cmd/dispatch/shutdown.go builds its shutdown for (stopGrace = 30 * time.Second, copied as
	// dispatchStopGraceSeconds). So the wait is raised only beside a grace period that covers it,
	// while a longer grace period may be set alone; a wait the grace period does not cover would
	// spend the document service's five-second reserve and kill a write still waiting on a lock
	// mid-commit.
	// The listener's container waits its own 5 s for the same reason (sleepPreStop); the front
	// door's tailscale container drains the Tailscale Service and logs its node out instead
	// (tailnetPreStop).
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
		container.Lifecycle, container.StartupProbe, container.LivenessProbe, container.ReadinessProbe = appPreStop, appStartup, appLiveness, appReady
		return appPod(container)
	}
	// The apply waits for each app rollout as long as its pod may take to start.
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
	// With networkEndpointGroupName, GKE makes a standalone network endpoint group of that name for
	// the app's Service on 8766, which the deployment's load balancer takes as its backend.
	var appAnnotations pulumi.StringMap
	if args.NetworkEndpointGroupName != "" {
		appAnnotations = pulumi.StringMap{"cloud.google.com/neg": pulumi.String(dispatchNEGAnnotation(args.NetworkEndpointGroupName))}
	}
	if _, err := serviceWith(s.hostname, 8766, appAnnotations); err != nil {
		return dispatchAccountUIDs{}, err
	}

	// An ingress rule with an empty from admits every source, so a named namespace gets a rule and
	// no named namespace gets none.
	appIngress := networkingv1.NetworkPolicyIngressRuleArray{}
	if len(args.AllowedNamespaces) > 0 {
		appIngress = append(appIngress, ingressFrom(8766, namespacePeers(args.AllowedNamespaces)))
	}
	// With publicOrigin, the deployment's load balancer reaches the app from
	// loadBalancerSourceRanges, which this same policy admits on 8766, so one policy selects the
	// app's pods; a deployment that sets none admits its entrance by a policy of its own, since
	// policies add up.
	if len(args.LoadBalancerSourceRanges) > 0 {
		appIngress = append(appIngress, ingressFrom(8766, ipBlockPeers(args.LoadBalancerSourceRanges)))
	}
	// The front door is a pod of this namespace, which no namespace selector covers, so without
	// this rule Serve reaches the app at no port at all. Without a front door there is no such pod
	// and no such rule: in the sandbox the allowedNamespaces rule is then the policy's only one,
	// which is why the resolver requires at least one namespace in that mode, and with
	// publicOrigin the entrance is admitted as above, so the namespaces are optional there.
	if s.frontDoor {
		appIngress = append(appIngress, ingressFrom(8766, networkingv1.NetworkPolicyPeerArray{podPeer(tailnetName)}))
	}
	if err := policy(s.hostname, appIngress); err != nil {
		return dispatchAccountUIDs{}, err
	}
	if err := policy(listenerName, networkingv1.NetworkPolicyIngressRuleArray{
		ingressFrom(core.DefaultListenerPort, appPeers),
	}); err != nil {
		return dispatchAccountUIDs{}, err
	}
	return uids, nil
}

// dispatchMigrateJobWait is the apply's create and update wait on the migrate Job, its deadline
// as a Pulumi duration: whole minutes as minutes and any other value as seconds, so the default
// 1800 renders "30m", the wait TestTheMigrateStepRendersAJobOfTheAppPod holds.
func dispatchMigrateJobWait(seconds int) string {
	if seconds%60 == 0 {
		return strconv.Itoa(seconds/60) + "m"
	}
	return strconv.Itoa(seconds) + "s"
}

// dispatchAppPod builds the pod spec shared by the app Deployment and the migration Job.
// The proxy's startup probe gates Dispatch on the local SQL listener. Its native sidecar
// restart policy lets the Job complete once the migration container exits.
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

// dispatchNEGAnnotation is the cloud.google.com/neg annotation that has GKE make a standalone
// network endpoint group named name for the app's Service on 8766, pre-provisioned in every zone
// of the cluster's region (`"zones":["*"]`), so a load balancer's backends can name the group in
// each zone whether or not a node runs there yet; without it GKE makes the group only in zones
// that have nodes (https://cloud.google.com/kubernetes-engine/docs/how-to/standalone-neg,
// "Pre-provisioning empty NEGs": GKE 1.36.2-gke.3104000 or later, a Preview feature). The name is
// written as JSON writes a string, though negNameRule leaves nothing in it to escape.
func dispatchNEGAnnotation(name string) string {
	value, err := json.Marshal(struct {
		ExposedPorts map[string]map[string]string `json:"exposed_ports"`
		Zones        []string                     `json:"zones"`
	}{map[string]map[string]string{"8766": {"name": name}}, []string{"*"}})
	if err != nil {
		panic(err) // a struct of strings always marshals
	}
	return string(value)
}

// objectMeta is the metadata of the object name in namespace.
func objectMeta(name, namespace string) *metav1.ObjectMetaArgs {
	return &metav1.ObjectMetaArgs{Name: pulumi.String(name), Namespace: pulumi.String(namespace)}
}
