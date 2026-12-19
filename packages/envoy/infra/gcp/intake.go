package gcp

// envoy-infra:gcp:Intake, webhook intake's two programs in the consumer's Kubernetes cluster: the
// receiver, which checks each webhook's signature and stores it before answering, and the
// processor, which processes each stored delivery to its end. Both run in the existing namespace
// envoy on the Kubernetes provider the consumer passes.

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	intakeType = "envoy-infra:gcp:Intake"
	// intakeNamespace is the namespace every child is declared in, which the component does not
	// create: the deployment's other workloads, the NATS hub's among them, run there.
	intakeNamespace = "envoy"
	// The receiver's and the processor's Deployment, ServiceAccount and pod label; the receiver's
	// Service and Secret share its name.
	intakeReceiverName  = "envoy-intake-receiver"
	intakeProcessorName = "envoy-intake-processor"
	// The two keys of the receiver's Secret, its only keys: the two webhook secrets, which the
	// receiver reads as ENVOY_GITHUB_WEBHOOK_SECRET and ENVOY_SLACK_SIGNING_SECRET.
	intakeGitHubKey = "github-webhook-secret"
	intakeSlackKey  = "slack-signing-secret"
	// The processor's hook list (R12): the one key intakeHooksKey of ConfigMap intakeHooksName,
	// mounted read-only at intakeHooksDir, so the file is intakeHookListPath, which
	// ENVOY_INTAKE_HOOK_LIST names.
	intakeHooksName    = "envoy-intake-processor-hooks"
	intakeHooksKey     = "hooks.json"
	intakeHooksDir     = "/etc/envoy-intake"
	intakeHookListPath = intakeHooksDir + "/" + intakeHooksKey
	// intakeReceiverPort is the receiver's public HTTP port (ENVOY_INTAKE_LISTEN), the one port of
	// its Service; intakeMetricsPort is each program's metrics, /healthz and /readyz port
	// (ENVOY_INTAKE_METRICS_LISTEN), which no Service publishes. Both are the programs' defaults,
	// rendered so that the Service, the probes and the programs read one number.
	intakeReceiverPort = 8080
	intakeMetricsPort  = 9090
	// intakeAdminListen is the processor's admin port, on the loopback address alone (R14), which
	// no Service publishes: an operator reaches it through a port-forward to the pod.
	intakeAdminListen = "127.0.0.1:9091"
	// Each program's drain limit plus five seconds (R15, R19): receiver.DrainLimit, 13 seconds,
	// and processor.DrainLimit, 30 seconds. The plugin does not link either program, so
	// TestTheIntakeDeploymentsGracePeriodsAreTheirDrainLimitsPlusFive reads both constants from
	// their source and holds these to them.
	intakeReceiverGraceSeconds  = 18
	intakeProcessorGraceSeconds = 35
	// The processor's two projected ServiceAccount tokens for the secrets broker, each read-only in
	// a directory of its own as the file intakeCipherTokenFile, living agentSecretsTokenSeconds
	// (dispatch://INFRA-8421/comment/bed2f756-3306-4b29-84ff-e6cecba2d371): the pod token, for
	// agentSecretsAudience, which the processor enrolls and renews with and
	// AGENT_SECRETS_POD_TOKEN_FILE names, and the exchange token, for agentSecretsExchangeAudience,
	// which it trades for its Dispatch credential and AGENT_SECRETS_MACHINE_TOKEN_FILE names. The
	// broker refuses one token at both audiences.
	intakeCipherPodTokenDir      = "/var/run/secrets/intake-cipher-pod"
	intakeCipherExchangeTokenDir = "/var/run/secrets/intake-cipher-exchange"
	intakeCipherTokenFile        = "token"
)

// IntakeArgs are gcp:Intake's inputs. A value the consumer's program knows when it runs is a plain
// field; a value another resource may produce (the two webhook secrets, the hook list, the NATS
// addresses, Dispatch's address) is a Pulumi input, judged once it resolves. hookList,
// githubReadProfile, dispatchUrl and agentSecretsExchangeAudience are required and have no default
// (R15); mergeWindowAppId is optional with no default.
type IntakeArgs struct {
	// The receiver's and the processor's released images; the component pins neither.
	ReceiverImage  string `pulumi:"receiverImage"`
	ProcessorImage string `pulumi:"processorImage"`
	// The receiver's two webhook secrets, the two keys of its Secret and nothing else:
	// ENVOY_GITHUB_WEBHOOK_SECRET and ENVOY_SLACK_SIGNING_SECRET. The processor takes neither.
	GitHubWebhookSecret pulumi.StringInput `pulumi:"githubWebhookSecret" provider:"secret"`
	SlackSigningSecret  pulumi.StringInput `pulumi:"slackSigningSecret" provider:"secret"`
	// HookList is the whole hooks.json file of the processor's hook list (R12), the one key of
	// ConfigMap envoy-intake-processor-hooks. The processor judges its entries when it starts.
	HookList pulumi.StringInput `pulumi:"hookList"`
	// NatsUrls are the NATS servers both programs dial, joined as NATS_URLS.
	NatsUrls pulumi.StringArrayInput `pulumi:"natsUrls"`
	// NatsAudience is the audience of each pod's projected ServiceAccount token, which each
	// program presents to the NATS auth service (NATS_SERVICE_TOKEN_FILE): the receiver as
	// system:serviceaccount:envoy:envoy-intake-receiver, the processor as
	// system:serviceaccount:envoy:envoy-intake-processor.
	NatsAudience string `pulumi:"natsAudience"`
	// AgentSecretsUrl is the secrets broker the processor asks its grants of (AGENT_SECRETS_URL).
	// AgentSecretsAudience is the broker's pod audience (BROKER_K8S_OIDC_AUDIENCE), that of the
	// processor's projected token AGENT_SECRETS_POD_TOKEN_FILE names, which it enrolls and renews
	// its enrollment with. AgentSecretsExchangeAudience is the broker's exchange audience
	// (BROKER_EXCHANGE_K8S_AUDIENCE), that of the token AGENT_SECRETS_MACHINE_TOKEN_FILE names,
	// which the processor's kubernetes identity (AGENT_SECRETS_MACHINE_IDENTITY) trades for its
	// Dispatch credential; it has no default, and is neither agentSecretsAudience nor natsAudience.
	AgentSecretsUrl              string `pulumi:"agentSecretsUrl"`
	AgentSecretsAudience         string `pulumi:"agentSecretsAudience"`
	AgentSecretsExchangeAudience string `pulumi:"agentSecretsExchangeAudience"`
	// GitHubReadProfile is the Cipher profile entry of the processor's GitHub read grants,
	// ENVOY_INTAKE_GITHUB_READ_PROFILE.
	GitHubReadProfile string `pulumi:"githubReadProfile"`
	// DispatchUrl is Dispatch's base URL, the processor's DISPATCH_URL, whose
	// covered-repositories route it reads; it may be gcp:Dispatch's url output.
	DispatchUrl pulumi.StringInput `pulumi:"dispatchUrl"`
	// VerdictAppId is the verdict App's id, the processor's ENVOY_VERDICT_APP_ID, which the
	// processor requires, as the listener names it.
	VerdictAppId string `pulumi:"verdictAppId"`
	// MergeWindowAppId is the App that posts the merge window's merge-window runs, the processor's
	// ENVOY_MERGE_WINDOW_APP_ID, rendered only when set.
	MergeWindowAppId string `pulumi:"mergeWindowAppId,optional"`

	// The receiver's replicas (2) and the processor's (1), and each container's CPU and memory,
	// its requests and limits alike: 0.5 and 512Mi for the receiver, 2 and 2Gi for the processor.
	ReceiverReplicas  *int    `pulumi:"receiverReplicas,optional"`
	ProcessorReplicas *int    `pulumi:"processorReplicas,optional"`
	ReceiverCpu       *string `pulumi:"receiverCpu,optional"`
	ReceiverMemory    *string `pulumi:"receiverMemory,optional"`
	ProcessorCpu      *string `pulumi:"processorCpu,optional"`
	ProcessorMemory   *string `pulumi:"processorMemory,optional"`

	// The listener's CI settings, which the processor reads under the listener's names, each
	// rendered only when set, so the processor keeps its default otherwise:
	// ENVOY_GITHUB_MENTION_TRIGGER, ENVOY_GITHUB_REPOSITORY_RENAMES (comma-joined) and
	// ENVOY_CI_VERIFY (on or off).
	MentionTrigger    *string  `pulumi:"mentionTrigger,optional"`
	RepositoryRenames []string `pulumi:"repositoryRenames,optional"`
	CiVerify          *bool    `pulumi:"ciVerify,optional"`
	// FaultRepositories are the repositories the processor's fault point may be armed for
	// (ENVOY_INTAKE_FAULT_REPOSITORIES, comma-joined), rendered only when set.
	FaultRepositories []string `pulumi:"faultRepositories,optional"`
}

// Intake is webhook intake's receiver and processor.
type Intake struct {
	pulumi.ResourceState
	// ReceiverServiceName is the receiver's Service, envoy-intake-receiver in namespace envoy, and
	// ReceiverUrl its in-cluster address, the one a deployment's entrance forwards webhooks to.
	ReceiverServiceName pulumi.StringOutput `pulumi:"receiverServiceName"`
	ReceiverUrl         pulumi.StringOutput `pulumi:"receiverUrl"`
}

// intakeSettings are gcp:Intake's plain inputs once resolveIntake has judged them, each default
// applied.
type intakeSettings struct {
	receiverReplicas, processorReplicas                        int
	receiverCPU, receiverMemory, processorCPU, processorMemory string
}

// intakeSeededInput names the first plain string input that holds an nkey seed. No input takes a
// seed: each value reaches a Kubernetes object, so a seed is refused where it enters, by its path
// and never its value.
func intakeSeededInput(args *IntakeArgs) (string, bool) {
	fields := []struct{ path, value string }{
		{"receiverImage", args.ReceiverImage}, {"processorImage", args.ProcessorImage},
		{"natsAudience", args.NatsAudience}, {"agentSecretsUrl", args.AgentSecretsUrl},
		{"agentSecretsAudience", args.AgentSecretsAudience}, {"agentSecretsExchangeAudience", args.AgentSecretsExchangeAudience},
		{"githubReadProfile", args.GitHubReadProfile},
		{"verdictAppId", args.VerdictAppId}, {"mergeWindowAppId", args.MergeWindowAppId},
	}
	for _, optional := range []struct {
		path  string
		value *string
	}{
		{"receiverCpu", args.ReceiverCpu}, {"receiverMemory", args.ReceiverMemory},
		{"processorCpu", args.ProcessorCpu}, {"processorMemory", args.ProcessorMemory},
		{"mentionTrigger", args.MentionTrigger},
	} {
		if optional.value != nil {
			fields = append(fields, struct{ path, value string }{optional.path, *optional.value})
		}
	}
	for _, list := range []struct {
		path   string
		values []string
	}{{"repositoryRenames", args.RepositoryRenames}, {"faultRepositories", args.FaultRepositories}} {
		for i, value := range list.values {
			fields = append(fields, struct{ path, value string }{fmt.Sprintf("%s[%d]", list.path, i), value})
		}
	}
	for _, f := range fields {
		if bus.HoldsSeed(f.value) {
			return f.path, true
		}
	}
	return "", false
}

// resolveIntake judges every plain input and the presence of every required Pulumi input, before
// any provider is required or anything registers: each refusal is a core.InputError naming its
// input. A Pulumi input's value is judged once it resolves (requiredIntakeString, intakeNatsURLs,
// intakeDispatchURL), so an unknown value at preview stays unknown.
func resolveIntake(args *IntakeArgs) (intakeSettings, error) {
	var s intakeSettings
	if args == nil {
		return s, core.InputErrorf("receiverImage", "receiverImage is required")
	}
	if path, seeded := intakeSeededInput(args); seeded {
		return s, core.InputErrorf(path, "%w", core.SeedRefusal(path))
	}
	for _, input := range []struct{ name, value string }{
		{"receiverImage", args.ReceiverImage}, {"processorImage", args.ProcessorImage},
		{"natsAudience", args.NatsAudience}, {"agentSecretsUrl", args.AgentSecretsUrl},
		{"agentSecretsAudience", args.AgentSecretsAudience}, {"agentSecretsExchangeAudience", args.AgentSecretsExchangeAudience},
		{"githubReadProfile", args.GitHubReadProfile}, {"verdictAppId", args.VerdictAppId},
	} {
		if strings.TrimSpace(input.value) == "" {
			return s, core.InputErrorf(input.name, "%s is required", input.name)
		}
	}
	for _, input := range []struct {
		name string
		set  bool
	}{
		{"githubWebhookSecret", args.GitHubWebhookSecret != nil}, {"slackSigningSecret", args.SlackSigningSecret != nil},
		{"hookList", args.HookList != nil}, {"natsUrls", args.NatsUrls != nil}, {"dispatchUrl", args.DispatchUrl != nil},
	} {
		if !input.set {
			return s, core.InputErrorf(input.name, "%s is required", input.name)
		}
	}
	if err := checkNatsAudience("natsAudience", args.NatsAudience); err != nil {
		return s, err
	}
	if holdsSpaceOrControl(args.AgentSecretsAudience) {
		return s, core.InputErrorf("agentSecretsAudience", "agentSecretsAudience holds whitespace or a control character, which the broker's audience holds nowhere")
	}
	// The NATS token crosses every CONNECT, so with the two audiences equal whoever reads a CONNECT
	// could present it at the broker, as refuseSharedAudiences refuses it for gcp:Dispatch.
	if args.AgentSecretsAudience == args.NatsAudience {
		return s, core.InputErrorf("natsAudience", "natsAudience is also agentSecretsAudience: the NATS token would be spendable at the secrets broker, so give natsAudience an audience of its own")
	}
	if holdsSpaceOrControl(args.AgentSecretsExchangeAudience) {
		return s, core.InputErrorf("agentSecretsExchangeAudience", "agentSecretsExchangeAudience holds whitespace or a control character, which the broker's exchange audience holds nowhere")
	}
	// The broker refuses one token at its pod audience and its exchange audience alike, and the
	// NATS token crosses every CONNECT, so the exchange token's audience is neither of the others.
	for _, other := range []struct{ input, audience string }{
		{"agentSecretsAudience", args.AgentSecretsAudience}, {"natsAudience", args.NatsAudience},
	} {
		if args.AgentSecretsExchangeAudience == other.audience {
			return s, core.InputErrorf("agentSecretsExchangeAudience", "agentSecretsExchangeAudience is also %s: one token would be spendable at both, so give the broker's exchange audience an audience of its own", other.input)
		}
	}
	if err := checkIntakeURL("agentSecretsUrl", args.AgentSecretsUrl); err != nil {
		return s, err
	}
	// The profile entry is a name the processor presents to Cipher as written, so it holds no
	// whitespace or control character anywhere; Cipher alone judges whether its policy has it.
	if holdsSpaceOrControl(args.GitHubReadProfile) {
		return s, core.InputErrorf("githubReadProfile", "githubReadProfile holds whitespace or a control character, which no Cipher profile entry's name holds (not echoed)")
	}
	for _, app := range []struct{ name, value string }{
		{"verdictAppId", args.VerdictAppId}, {"mergeWindowAppId", args.MergeWindowAppId},
	} {
		if app.value != "" && !contracts.IsGithubAppID(app.value) {
			return s, core.InputErrorf(app.name, "%s %q is not a GitHub App id: a whole number above 0, with no leading zero", app.name, app.value)
		}
	}
	if args.MentionTrigger != nil && strings.TrimSpace(*args.MentionTrigger) == "" {
		return s, core.InputErrorf("mentionTrigger", "mentionTrigger is blank, which the processor reads as its default: leave it unset for the default")
	}
	for _, list := range []struct {
		name   string
		values []string
	}{{"repositoryRenames", args.RepositoryRenames}, {"faultRepositories", args.FaultRepositories}} {
		for i, value := range list.values {
			if value == "" || strings.Contains(value, ",") || holdsSpaceOrControl(value) {
				return s, core.InputErrorf(list.name, "%s[%d] %q must be one nonblank entry with no comma, whitespace or control character: the entries are comma-joined", list.name, i, value)
			}
		}
	}
	s.receiverReplicas, s.processorReplicas = 2, 1
	for _, input := range []struct {
		name     string
		value    *int
		resolved *int
	}{
		{"receiverReplicas", args.ReceiverReplicas, &s.receiverReplicas},
		{"processorReplicas", args.ProcessorReplicas, &s.processorReplicas},
	} {
		if input.value != nil {
			if *input.value < 1 {
				return s, core.InputErrorf(input.name, "%s %d must be at least 1", input.name, *input.value)
			}
			*input.resolved = *input.value
		}
	}
	for _, input := range []struct {
		name     string
		value    *string
		fallback string
		resolved *string
	}{
		{"receiverCpu", args.ReceiverCpu, "0.5", &s.receiverCPU},
		{"receiverMemory", args.ReceiverMemory, "512Mi", &s.receiverMemory},
		{"processorCpu", args.ProcessorCpu, "2", &s.processorCPU},
		{"processorMemory", args.ProcessorMemory, "2Gi", &s.processorMemory},
	} {
		value, _, err := appQuantity(input.name, input.value, input.fallback, input.fallback)
		if err != nil {
			return s, err
		}
		*input.resolved = value
	}
	return s, nil
}

// checkIntakeURL refuses raw, the URL input names, unless it is an absolute http or https URL with
// a host, as the processor reads it, and carries no user, password, query or fragment
// (urlCarriesExtras): it is rendered as a plain environment variable, where any of the four could
// carry a credential, so no refusal quotes it.
func checkIntakeURL(input, raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return core.InputErrorf(input, "%s must be an absolute http(s) URL with a host (not echoed)", input)
	}
	if urlCarriesExtras(raw, parsed) {
		return core.InputErrorf(input, "%s must carry no user, password, query or fragment: it is rendered as a plain environment variable (not echoed)", input)
	}
	return nil
}

// requiredIntakeString is input once it resolves, refused when it is blank or holds an nkey seed,
// naming component and input and never the value.
func requiredIntakeString(component, input string, value pulumi.StringInput) pulumi.StringOutput {
	return value.ToStringOutput().ApplyT(func(v string) (string, error) {
		if strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("%s: %w", component, core.InputErrorf(input, "%s is blank", input))
		}
		if bus.HoldsSeed(v) {
			return "", fmt.Errorf("%s: %w", component, core.InputErrorf(input, "%w", core.SeedRefusal(input)))
		}
		return v, nil
	}).(pulumi.StringOutput)
}

// intakeSecret is a webhook secret once it resolves, as a secret, refused when it is blank, which
// the receiver refuses at start, naming component and input and never the value.
func intakeSecret(component, input string, value pulumi.StringInput) pulumi.StringOutput {
	return pulumi.ToSecret(value.ToStringOutput().ApplyT(func(v string) (string, error) {
		if strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("%s: %w", component, core.InputErrorf(input, "%s is blank, which no webhook secret is", input))
		}
		return v, nil
	})).(pulumi.StringOutput)
}

// intakeNatsURLs is natsUrls once it resolves, as NATS_URLS: the addresses comma-joined, refused
// when there is none, or one is blank, holds a comma or holds an nkey seed.
func intakeNatsURLs(component string, value pulumi.StringArrayInput) pulumi.StringOutput {
	return value.ToStringArrayOutput().ApplyT(func(urls []string) (string, error) {
		if len(urls) == 0 {
			return "", fmt.Errorf("%s: %w", component, core.InputErrorf("natsUrls", "natsUrls needs at least one NATS address"))
		}
		for i, address := range urls {
			path := fmt.Sprintf("natsUrls[%d]", i)
			switch {
			case bus.HoldsSeed(address):
				return "", fmt.Errorf("%s: %w", component, core.InputErrorf("natsUrls", "%w", core.SeedRefusal(path)))
			case strings.TrimSpace(address) == "" || strings.Contains(address, ","):
				return "", fmt.Errorf("%s: %w", component, core.InputErrorf("natsUrls", "%s must be one nonblank address with no comma: the addresses are comma-joined", path))
			}
		}
		return strings.Join(urls, ","), nil
	}).(pulumi.StringOutput)
}

// intakeDispatchURL is dispatchUrl once it resolves, as DISPATCH_URL: Dispatch's base URL, held to
// checkIntakeURL's rule, with trailing slashes dropped, since the processor appends its route.
func intakeDispatchURL(component string, value pulumi.StringInput) pulumi.StringOutput {
	return value.ToStringOutput().ApplyT(func(raw string) (string, error) {
		if bus.HoldsSeed(raw) {
			return "", fmt.Errorf("%s: %w", component, core.InputErrorf("dispatchUrl", "%w", core.SeedRefusal("dispatchUrl")))
		}
		if err := checkIntakeURL("dispatchUrl", raw); err != nil {
			return "", fmt.Errorf("%s: %w", component, err)
		}
		return strings.TrimRight(raw, "/"), nil
	}).(pulumi.StringOutput)
}

// intakeHealthProbe asks path on the metrics port: /healthz, which answers 200 while the program
// starts, serves or is degraded, for liveness, and /readyz, 200 only while it is healthy, for
// readiness.
func intakeHealthProbe(path string) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{HttpGet: &corev1.HTTPGetActionArgs{Path: pulumi.String(path), Port: pulumi.Int(intakeMetricsPort)}}
}

// intakePod is one program's pod: its one container, named after it, with env, its health probes
// and mounts, all read-only, and the pod's volumes and grace. The pod sets enableServiceLinks
// false, as clusteredHubListenerPod does, so Kubernetes puts no <SERVICE>_SERVICE_HOST variable in
// its environment, which the receiver would refuse, and it mounts no Kubernetes API token, since
// neither program calls the API. Neither container has a preStop wait: the receiver keeps serving
// five seconds after its first signal, inside its own drain limit.
func intakePod(name, image, cpu, memory string, grace int, env corev1.EnvVarArray, mounts corev1.VolumeMountArray, volumes corev1.VolumeArray) corev1.PodSpecArgs {
	return corev1.PodSpecArgs{
		ServiceAccountName:            pulumi.String(name),
		AutomountServiceAccountToken:  pulumi.Bool(false),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(grace),
		Containers: corev1.ContainerArray{corev1.ContainerArgs{
			Name: pulumi.String(name), Image: pulumi.String(image),
			Env:             env,
			Resources:       resources(cpu, memory),
			VolumeMounts:    mounts,
			LivenessProbe:   intakeHealthProbe("/healthz"),
			ReadinessProbe:  intakeHealthProbe("/readyz"),
			SecurityContext: restrictedContainerSecurity(),
		}},
		Volumes: volumes,
	}
}

// intakeReceiverPod is the receiver's pod, its settings in the order of its table
// (receiver.Settings): the two webhook secrets from its Secret by reference, the NATS addresses
// and its NATS credential, the projected token of the pod's own ServiceAccount for natsAudience
// (natsTokenCredential), its public port and its metrics port.
func intakeReceiverPod(args *IntakeArgs, s intakeSettings, natsURLs pulumi.StringOutput) corev1.PodSpecArgs {
	natsEnv, natsVolume := natsTokenCredential(args.NatsAudience)
	env := corev1.EnvVarArray{
		secretEnv("ENVOY_GITHUB_WEBHOOK_SECRET", intakeReceiverName, intakeGitHubKey),
		secretEnv("ENVOY_SLACK_SIGNING_SECRET", intakeReceiverName, intakeSlackKey),
		corev1.EnvVarArgs{Name: pulumi.String("NATS_URLS"), Value: natsURLs},
		natsEnv,
		valueEnv("ENVOY_INTAKE_LISTEN", ":"+strconv.Itoa(intakeReceiverPort)),
		valueEnv("ENVOY_INTAKE_METRICS_LISTEN", ":"+strconv.Itoa(intakeMetricsPort)),
	}
	return intakePod(intakeReceiverName, args.ReceiverImage, s.receiverCPU, s.receiverMemory, intakeReceiverGraceSeconds, env,
		corev1.VolumeMountArray{natsCredentialMount(natsVolume)}, corev1.VolumeArray{natsVolume})
}

// intakeProcessorPod is the processor's pod, its settings in the order of its table
// (processor.Settings), each optional one only when its input is set: its NATS credential as the
// receiver's, the hook list's ConfigMap mounted read-only at intakeHooksDir, and its two projected
// ServiceAccount tokens for the secrets broker (intakeCipherToken): the pod token for
// agentSecretsAudience, read-only at intakeCipherPodTokenDir, and the exchange token for
// agentSecretsExchangeAudience, read-only at intakeCipherExchangeTokenDir.
func intakeProcessorPod(args *IntakeArgs, s intakeSettings, natsURLs, dispatchURL pulumi.StringOutput) corev1.PodSpecArgs {
	natsEnv, natsVolume := natsTokenCredential(args.NatsAudience)
	env := corev1.EnvVarArray{valueEnv("ENVOY_INTAKE_HOOK_LIST", intakeHookListPath)}
	if len(args.FaultRepositories) > 0 {
		env = append(env, valueEnv("ENVOY_INTAKE_FAULT_REPOSITORIES", strings.Join(args.FaultRepositories, ",")))
	}
	env = append(env,
		valueEnv("ENVOY_INTAKE_ADMIN_LISTEN", intakeAdminListen),
		valueEnv("ENVOY_INTAKE_METRICS_LISTEN", ":"+strconv.Itoa(intakeMetricsPort)),
		corev1.EnvVarArgs{Name: pulumi.String("NATS_URLS"), Value: natsURLs},
		natsEnv,
		valueEnv("ENVOY_VERDICT_APP_ID", args.VerdictAppId),
	)
	if args.MentionTrigger != nil {
		env = append(env, valueEnv("ENVOY_GITHUB_MENTION_TRIGGER", *args.MentionTrigger))
	}
	if len(args.RepositoryRenames) > 0 {
		env = append(env, valueEnv("ENVOY_GITHUB_REPOSITORY_RENAMES", strings.Join(args.RepositoryRenames, ",")))
	}
	if args.CiVerify != nil {
		verify := "off"
		if *args.CiVerify {
			verify = "on"
		}
		env = append(env, valueEnv("ENVOY_CI_VERIFY", verify))
	}
	podTokenMount, podTokenVolume := intakeCipherToken("cipher-pod-token", intakeCipherPodTokenDir, args.AgentSecretsAudience)
	exchangeTokenMount, exchangeTokenVolume := intakeCipherToken("cipher-exchange-token", intakeCipherExchangeTokenDir, args.AgentSecretsExchangeAudience)
	env = append(env,
		valueEnv("AGENT_SECRETS_URL", args.AgentSecretsUrl),
		valueEnv("AGENT_SECRETS_MACHINE_IDENTITY", "kubernetes"),
		valueEnv("AGENT_SECRETS_MACHINE_TOKEN_FILE", intakeCipherExchangeTokenDir+"/"+intakeCipherTokenFile),
		valueEnv("ENVOY_INTAKE_GITHUB_READ_PROFILE", args.GitHubReadProfile),
		corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_URL"), Value: dispatchURL},
	)
	if args.MergeWindowAppId != "" {
		env = append(env, valueEnv("ENVOY_MERGE_WINDOW_APP_ID", args.MergeWindowAppId))
	}
	env = append(env, valueEnv("AGENT_SECRETS_POD_TOKEN_FILE", intakeCipherPodTokenDir+"/"+intakeCipherTokenFile))
	mounts := corev1.VolumeMountArray{
		natsCredentialMount(natsVolume),
		corev1.VolumeMountArgs{Name: pulumi.String("hooks"), MountPath: pulumi.String(intakeHooksDir), ReadOnly: pulumi.Bool(true)},
		podTokenMount,
		exchangeTokenMount,
	}
	volumes := corev1.VolumeArray{
		natsVolume,
		corev1.VolumeArgs{Name: pulumi.String("hooks"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{
			Name:  pulumi.String(intakeHooksName),
			Items: corev1.KeyToPathArray{corev1.KeyToPathArgs{Key: pulumi.String(intakeHooksKey), Path: pulumi.String(intakeHooksKey)}},
		}},
		podTokenVolume,
		exchangeTokenVolume,
	}
	return intakePod(intakeProcessorName, args.ProcessorImage, s.processorCPU, s.processorMemory, intakeProcessorGraceSeconds, env, mounts, volumes)
}

// intakeCipherToken is one of the processor's projected ServiceAccount tokens for the secrets
// broker: the volume name, holding the token for audience as the file intakeCipherTokenFile,
// living agentSecretsTokenSeconds, and its read-only mount at dir.
func intakeCipherToken(name, dir, audience string) (corev1.VolumeMountArgs, corev1.VolumeArgs) {
	return corev1.VolumeMountArgs{Name: pulumi.String(name), MountPath: pulumi.String(dir), ReadOnly: pulumi.Bool(true)},
		corev1.VolumeArgs{Name: pulumi.String(name), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: corev1.VolumeProjectionArray{
			corev1.VolumeProjectionArgs{ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{
				Audience: pulumi.String(audience), ExpirationSeconds: pulumi.Int(agentSecretsTokenSeconds), Path: pulumi.String(intakeCipherTokenFile),
			}},
		}}}
}

// NewIntake resolves its inputs (resolveIntake), requires the consumer's Kubernetes provider, and
// only then registers, each child on that provider in namespace envoy: the receiver's Secret,
// which holds the two webhook secrets alone; the processor's hook-list ConfigMap; each program's
// ServiceAccount and Deployment, the receiver's at 2 replicas with RollingUpdate and
// maxUnavailable 0, so an answer never waits on a rollout, the processor's at 1 with Recreate; and
// the receiver's Service, its public port alone. The processor's admin port is in no Service. A
// change to the Secret rolls the receiver and a change to the ConfigMap recreates the processor,
// through each object's resourceVersion on its pod template, since neither program reads its
// settings again.
func NewIntake(ctx *pulumi.Context, name string, args *IntakeArgs, opts ...pulumi.ResourceOption) (*Intake, error) {
	if bus.HoldsSeed(name) {
		return nil, fmt.Errorf("%s: %w", intakeType, core.SeedRefusal("the component's name"))
	}
	s, err := resolveIntake(args)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", intakeType, name, err)
	}
	if err := providers.Require(ctx.Context(), intakeType, "kubernetes", opts...); err != nil {
		return nil, err
	}
	comp := &Intake{}
	if err := ctx.RegisterComponentResource(intakeType, name, comp, opts...); err != nil {
		return nil, err
	}
	comp.ReceiverServiceName = pulumi.String(intakeReceiverName).ToStringOutput()
	comp.ReceiverUrl = pulumi.String("http://" + clusterLocal(intakeReceiverName, intakeNamespace) + ":" + strconv.Itoa(intakeReceiverPort)).ToStringOutput()
	child := pulumi.Parent(comp)
	component := intakeType + " " + name

	secret, err := corev1.NewSecret(ctx, intakeReceiverName, &corev1.SecretArgs{
		Metadata: objectMeta(intakeReceiverName, intakeNamespace),
		StringData: pulumi.StringMap{
			intakeGitHubKey: intakeSecret(component, "githubWebhookSecret", args.GitHubWebhookSecret),
			intakeSlackKey:  intakeSecret(component, "slackSigningSecret", args.SlackSigningSecret),
		},
	}, child)
	if err != nil {
		return nil, err
	}
	hooks, err := corev1.NewConfigMap(ctx, intakeHooksName, &corev1.ConfigMapArgs{
		Metadata: objectMeta(intakeHooksName, intakeNamespace),
		Data:     pulumi.StringMap{intakeHooksKey: requiredIntakeString(component, "hookList", args.HookList)},
	}, child)
	if err != nil {
		return nil, err
	}
	natsURLs := intakeNatsURLs(component, args.NatsUrls)
	for _, workload := range []struct {
		name     string
		replicas int
		strategy dispatchStrategy
		pod      corev1.PodSpecArgs
		// checksum is the resourceVersion of the object the pod reads its settings from, and
		// config that object, which the Deployment waits for.
		checksum pulumi.StringMap
		config   pulumi.Resource
	}{
		{
			intakeReceiverName, s.receiverReplicas,
			dispatchStrategy{strategyType: dispatchStrategyRollingUpdate, rollingUpdate: &dispatchRollingUpdate{maxUnavailable: 0, maxSurge: 1}},
			intakeReceiverPod(args, s, natsURLs),
			pulumi.StringMap{"checksum/" + intakeReceiverName: secretChecksum(secret)}, secret,
		},
		{
			intakeProcessorName, s.processorReplicas,
			dispatchStrategy{strategyType: dispatchStrategyRecreate},
			intakeProcessorPod(args, s, natsURLs, intakeDispatchURL(component, args.DispatchUrl)),
			pulumi.StringMap{"checksum/" + intakeHooksName: hooks.Metadata.ResourceVersion().Elem()}, hooks,
		},
	} {
		account, err := corev1.NewServiceAccount(ctx, workload.name, &corev1.ServiceAccountArgs{
			Metadata: objectMeta(workload.name, intakeNamespace), AutomountServiceAccountToken: pulumi.Bool(false),
		}, child)
		if err != nil {
			return nil, err
		}
		labels := pulumi.StringMap{"app": pulumi.String(workload.name)}
		if _, err := appsv1.NewDeployment(ctx, workload.name, &appsv1.DeploymentArgs{
			Metadata: objectMeta(workload.name, intakeNamespace),
			Spec: appsv1.DeploymentSpecArgs{
				Replicas: pulumi.Int(workload.replicas),
				Strategy: deploymentStrategy(workload.strategy),
				Selector: &metav1.LabelSelectorArgs{MatchLabels: labels},
				Template: corev1.PodTemplateSpecArgs{
					Metadata: &metav1.ObjectMetaArgs{Labels: labels, Annotations: workload.checksum},
					Spec:     workload.pod,
				},
			},
		}, child, pulumi.DependsOn([]pulumi.Resource{account, workload.config})); err != nil {
			return nil, err
		}
	}
	if _, err := corev1.NewService(ctx, intakeReceiverName, &corev1.ServiceArgs{
		Metadata: objectMeta(intakeReceiverName, intakeNamespace),
		Spec: &corev1.ServiceSpecArgs{
			Selector: pulumi.StringMap{"app": pulumi.String(intakeReceiverName)},
			Ports: corev1.ServicePortArray{corev1.ServicePortArgs{
				Name: pulumi.String("http"), Port: pulumi.Int(intakeReceiverPort), TargetPort: pulumi.Int(intakeReceiverPort),
			}},
		},
	}, child); err != nil {
		return nil, err
	}
	return comp, nil
}
