package gcp_test

import (
	"encoding/json"
	"path"
	"strings"
	"testing"

	"github.com/blang/semver"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/integration"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/infra/provider"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	intakeType      = "envoy-infra:gcp:Intake"
	intakeReceiver  = "envoy-intake-receiver"
	intakeProcessor = "envoy-intake-processor"
	intakeHooks     = "envoy-intake-processor-hooks"
	intakeURN       = "urn:pulumi:stack::project::" + intakeType + "::example-intake"
	intakeProvider  = "urn:pulumi:s::p::" + kubernetesProviderType + "::example-kubernetes"

	intakeReceiverImage  = "example.invalid/envoy-intake-receiver@sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	intakeProcessorImage = "example.invalid/envoy-intake-processor@sha256:ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
	// intakeHookList is a hook list of one App entry, its webhook id and App id distinct, as the
	// processor's own tests write them.
	intakeHookList       = `{"hooks":[{"kind":"app","owner":"example-app","id":"1234","app_id":"5678","profile":"EXAMPLE_WEBHOOK_DELIVERIES","installations":{"example-account":9012}}]}`
	intakeNatsURL        = "nats://envoy-nats.envoy.svc.cluster.local:4222"
	intakeNatsAudience   = "example-nats-audience"
	intakeSecretsURL     = "https://secrets.internal.example"
	intakeSecretsAud     = "example-secrets-audience"
	intakeExchangeAud    = "example-secrets-exchange-audience"
	intakeReadProfile    = "EXAMPLE_GITHUB_READ"
	intakeDispatchURL    = "https://dispatch.internal.example"
	intakeVerdictApp     = "4321"
	intakeMergeWindowApp = "8765"
	// The receiver's two fake webhook secrets.
	intakeGitHubSecret = "example-github-webhook-secret"
	intakeSlackSecret  = "example-slack-signing-secret"
)

// intakeInputs are every required input of gcp:Intake, as a consumer's program sends them.
func intakeInputs() map[string]property.Value {
	return map[string]property.Value{
		"receiverImage":                property.New(intakeReceiverImage),
		"processorImage":               property.New(intakeProcessorImage),
		"githubWebhookSecret":          property.New(intakeGitHubSecret).WithSecret(true),
		"slackSigningSecret":           property.New(intakeSlackSecret).WithSecret(true),
		"hookList":                     property.New(intakeHookList),
		"natsUrls":                     stringArray(intakeNatsURL),
		"natsAudience":                 property.New(intakeNatsAudience),
		"agentSecretsUrl":              property.New(intakeSecretsURL),
		"agentSecretsAudience":         property.New(intakeSecretsAud),
		"agentSecretsExchangeAudience": property.New(intakeExchangeAud),
		"githubReadProfile":            property.New(intakeReadProfile),
		"dispatchUrl":                  property.New(intakeDispatchURL),
		"verdictAppId":                 property.New(intakeVerdictApp),
	}
}

// intakeArgs are intakeInputs as a Go program gives them to gcp.NewIntake.
func intakeArgs() *gcp.IntakeArgs {
	return &gcp.IntakeArgs{
		ReceiverImage: intakeReceiverImage, ProcessorImage: intakeProcessorImage,
		GitHubWebhookSecret: pulumi.String(intakeGitHubSecret), SlackSigningSecret: pulumi.String(intakeSlackSecret),
		HookList: pulumi.String(intakeHookList), NatsUrls: pulumi.StringArray{pulumi.String(intakeNatsURL)},
		NatsAudience: intakeNatsAudience, AgentSecretsUrl: intakeSecretsURL, AgentSecretsAudience: intakeSecretsAud,
		AgentSecretsExchangeAudience: intakeExchangeAud, GitHubReadProfile: intakeReadProfile,
		DispatchUrl: pulumi.String(intakeDispatchURL), VerdictAppId: intakeVerdictApp,
	}
}

// refusedBeforeAProvider is NewIntake's refusal of args, with no provider passed and so nothing
// registered: an input it refuses is refused before the component requires a provider.
func refusedBeforeAProvider(t *testing.T, args *gcp.IntakeArgs) (*core.InputError, error) {
	t.Helper()
	m := intakeMocks()
	err := m.Run(func(ctx *pulumi.Context) error {
		_, err := gcp.NewIntake(ctx, "example-intake", args)
		return err
	})
	var input *core.InputError
	require.ErrorAs(t, err, &input)
	require.Empty(t, m.Types())
	return input, err
}

// intakeMocks is newMocks with a ConfigMap's resourceVersion added to its state, as the API server
// sets it on every write, which the processor's pod template carries.
func intakeMocks() *pulumitest.Mocks {
	m := newMocks()
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		if args.TypeToken == configMapType {
			return "", resource.PropertyMap{"metadata": resource.NewProperty(registeredMetadataWith(args, "resourceVersion", args.Name+"-resource-version"))}
		}
		return computed(args)
	}
	return m
}

// constructIntake serves the plugin in process and constructs gcp:Intake example-intake from
// inputs, with the consumer's Kubernetes provider, as a consumer's program does.
func constructIntake(t *testing.T, inputs map[string]property.Value, preview bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	m := intakeMocks()
	m.Preview = preview
	response, err := pulumitest.Construct(t, m, intakeType, "example-intake", inputs, preview, map[tokens.Package]p.ProviderReference{
		"kubernetes": {Urn: resource.URN(intakeProvider), ID: "example-kubernetes-id"},
	})
	return m, response, err
}

// constructedIntake is gcp:Intake constructed from intakeInputs, which it takes.
func constructedIntake(t *testing.T) *pulumitest.Mocks {
	t.Helper()
	m, _, err := constructIntake(t, intakeInputs(), false)
	require.NoError(t, err)
	return m
}

// intakeContainer is the one container of a workload's pod, named after the workload.
func intakeContainer(t *testing.T, m *pulumitest.Mocks, workload string) map[string]any {
	t.Helper()
	return podContainer(t, deploymentPodTemplate(t, m, workload), workload)
}

// intakeEnv is that container's environment, by name.
func intakeEnv(t *testing.T, m *pulumitest.Mocks, workload string) map[string]any {
	t.Helper()
	return containerEnv(t, intakeContainer(t, m, workload))
}

// intakeSchemaInputs is the plugin's schema of gcp:Intake: its required inputs and each input's
// schema, as the plugin serves them.
func intakeSchemaInputs(t *testing.T) ([]string, map[string]map[string]any) {
	t.Helper()
	prov, err := provider.New()
	require.NoError(t, err)
	server, err := integration.NewServer(t.Context(), "envoy-infra", semver.MustParse("0.0.1"), integration.WithProvider(prov))
	require.NoError(t, err)
	response, err := server.GetSchema(p.GetSchemaRequest{})
	require.NoError(t, err)
	var schema struct {
		Resources map[string]struct {
			RequiredInputs  []string                  `json:"requiredInputs"`
			InputProperties map[string]map[string]any `json:"inputProperties"`
		} `json:"resources"`
	}
	require.NoError(t, json.Unmarshal([]byte(response.Schema), &schema))
	component, ok := schema.Resources[intakeType]
	require.True(t, ok, "the plugin's schema lists %s", intakeType)
	return component.RequiredInputs, component.InputProperties
}

// requireRequiredWithNoDefault holds each input to the schema's required inputs, with no default.
func requireRequiredWithNoDefault(t *testing.T, inputs ...string) {
	t.Helper()
	required, properties := intakeSchemaInputs(t)
	for _, input := range inputs {
		require.Contains(t, required, input, "%s is required", input)
		require.Contains(t, properties, input)
		require.NotContains(t, properties[input], "default", "%s has no default", input)
		require.NotContains(t, properties[input], "defaultInfo", "%s has no default", input)
	}
}

// requireRefusedBeforeRegistering holds a construct to a refusal naming input, with nothing
// registered.
func requireRefusedBeforeRegistering(t *testing.T, inputs map[string]property.Value, input string) {
	t.Helper()
	m, _, err := constructIntake(t, inputs, false)
	require.ErrorContains(t, err, input)
	require.Empty(t, m.Types(), "nothing registers once %s is refused", input)
}

func TestConstructIntake(t *testing.T) {
	t.Parallel()
	t.Run("children", func(t *testing.T) {
		t.Parallel()
		m, response, err := constructIntake(t, intakeInputs(), false)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{
			intakeType, kubeSecretType, configMapType, serviceAccountType, deploymentType, serviceAccountType, deploymentType, serviceType,
		}, m.Types())
		for _, r := range m.Registrations() {
			if r.Type == intakeType {
				continue
			}
			require.Equal(t, intakeURN, r.RPC.GetParent(), "%s %s is the component's child", r.Type, r.Name)
			require.Contains(t, r.RPC.GetProvider(), intakeProvider+"::", "%s %s is on the consumer's provider", r.Type, r.Name)
			require.Equal(t, "envoy", r.Inputs["metadata"].ObjectValue()["namespace"].StringValue(), "%s %s is in namespace envoy", r.Type, r.Name)
		}
		for output, want := range map[string]string{
			"receiverServiceName": intakeReceiver,
			"receiverUrl":         "http://envoy-intake-receiver.envoy.svc.cluster.local:8080",
		} {
			value, ok := response.State.GetOk(output)
			require.True(t, ok, output)
			require.Equal(t, want, value.AsString(), output)
		}
		for _, row := range []struct {
			workload, image, cpu, memory string
			replicas                     float64
		}{
			{intakeReceiver, intakeReceiverImage, "0.5", "512Mi", 2},
			{intakeProcessor, intakeProcessorImage, "2", "2Gi", 1},
		} {
			require.Equal(t, row.replicas, m.Named(t, deploymentType, row.workload).Inputs.Mappable()["spec"].(map[string]any)["replicas"], row.workload)
			spec := deploymentPodTemplate(t, m, row.workload)["spec"].(map[string]any)
			require.Equal(t, row.workload, spec["serviceAccountName"], row.workload)
			require.Equal(t, false, spec["automountServiceAccountToken"], row.workload)
			require.Equal(t, false, m.Named(t, serviceAccountType, row.workload).Inputs["automountServiceAccountToken"].BoolValue(), row.workload)
			container := intakeContainer(t, m, row.workload)
			require.Equal(t, row.image, container["image"], row.workload)
			values := map[string]any{"cpu": row.cpu, "memory": row.memory}
			require.Equal(t, map[string]any{"requests": values, "limits": values}, container["resources"], row.workload)
			require.Equal(t, map[string]any{"path": "/healthz", "port": 9090.0}, container["livenessProbe"].(map[string]any)["httpGet"], row.workload)
			require.Equal(t, map[string]any{"path": "/readyz", "port": 9090.0}, container["readinessProbe"].(map[string]any)["httpGet"], row.workload)
			env := containerEnv(t, container)
			require.Equal(t, intakeNatsURL, env["NATS_URLS"], row.workload)
			require.Equal(t, "/var/run/secrets/envoy/nats-token", env["NATS_SERVICE_TOKEN_FILE"], row.workload)
			require.Contains(t, spec["volumes"], map[string]any{"name": "nats-token", "projected": map[string]any{"sources": []any{
				map[string]any{"serviceAccountToken": map[string]any{"audience": intakeNatsAudience, "expirationSeconds": 3600.0, "path": "nats-token"}},
			}}}, row.workload)
			require.Equal(t, ":9090", env["ENVOY_INTAKE_METRICS_LISTEN"], row.workload)
		}
		receiver := intakeEnv(t, m, intakeReceiver)
		require.Equal(t, ":8080", receiver["ENVOY_INTAKE_LISTEN"])
		for name := range receiver {
			require.False(t, strings.HasPrefix(name, "AGENT_SECRETS_"), "the receiver holds no Cipher setting: %s", name)
		}
		processor := intakeEnv(t, m, intakeProcessor)
		require.Equal(t, intakeVerdictApp, processor["ENVOY_VERDICT_APP_ID"])
		require.Equal(t, intakeSecretsURL, processor["AGENT_SECRETS_URL"])
		require.Equal(t, "kubernetes", processor["AGENT_SECRETS_MACHINE_IDENTITY"])
		require.Equal(t, "/var/run/secrets/intake-cipher-pod/token", processor["AGENT_SECRETS_POD_TOKEN_FILE"])
		require.Equal(t, "/var/run/secrets/intake-cipher-exchange/token", processor["AGENT_SECRETS_MACHINE_TOKEN_FILE"])
		for _, name := range []string{"ENVOY_GITHUB_MENTION_TRIGGER", "ENVOY_GITHUB_REPOSITORY_RENAMES", "ENVOY_CI_VERIFY", "ENVOY_INTAKE_FAULT_REPOSITORIES"} {
			require.NotContains(t, processor, name, "an unset input renders no %s", name)
		}
		service := m.Named(t, serviceType, intakeReceiver).Inputs.Mappable()["spec"].(map[string]any)
		require.Equal(t, map[string]any{"app": intakeReceiver}, service["selector"])
		require.Equal(t, []any{map[string]any{"name": "http", "port": 8080.0, "targetPort": 8080.0}}, service["ports"])
	})
	t.Run("no Service links", func(t *testing.T) {
		t.Parallel()
		m := constructedIntake(t)
		for _, workload := range []string{intakeReceiver, intakeProcessor} {
			require.Equal(t, false, deploymentPodTemplate(t, m, workload)["spec"].(map[string]any)["enableServiceLinks"],
				"%s's pod gets no <SERVICE>_SERVICE_HOST variable for the receiver's closed settings list to refuse", workload)
		}
	})
	t.Run("replicas, resources and the processor's optional settings", func(t *testing.T) {
		t.Parallel()
		inputs := intakeInputs()
		for name, value := range map[string]property.Value{
			"receiverReplicas": property.New(3.0), "processorReplicas": property.New(2.0),
			"receiverCpu": property.New("1"), "receiverMemory": property.New("1Gi"),
			"processorCpu": property.New("4"), "processorMemory": property.New("4Gi"),
			"mentionTrigger": property.New("@example-app"), "repositoryRenames": stringArray("example/old=example/new", "example/a=example/b"),
			"ciVerify": property.New(true), "faultRepositories": stringArray("example/test", "example/other-test"),
		} {
			inputs[name] = value
		}
		m, _, err := constructIntake(t, inputs, false)
		require.NoError(t, err)
		for _, row := range []struct {
			workload, cpu, memory string
			replicas              float64
		}{{intakeReceiver, "1", "1Gi", 3}, {intakeProcessor, "4", "4Gi", 2}} {
			require.Equal(t, row.replicas, m.Named(t, deploymentType, row.workload).Inputs.Mappable()["spec"].(map[string]any)["replicas"], row.workload)
			values := map[string]any{"cpu": row.cpu, "memory": row.memory}
			require.Equal(t, map[string]any{"requests": values, "limits": values}, intakeContainer(t, m, row.workload)["resources"], row.workload)
		}
		processor := intakeEnv(t, m, intakeProcessor)
		for name, want := range map[string]string{
			"ENVOY_GITHUB_MENTION_TRIGGER":    "@example-app",
			"ENVOY_GITHUB_REPOSITORY_RENAMES": "example/old=example/new,example/a=example/b",
			"ENVOY_CI_VERIFY":                 "on",
			"ENVOY_INTAKE_FAULT_REPOSITORIES": "example/test,example/other-test",
		} {
			require.Equal(t, want, processor[name], name)
		}
	})
	t.Run("inputs from another resource", func(t *testing.T) {
		t.Parallel()
		inputs := intakeInputs()
		for _, name := range []string{"githubWebhookSecret", "slackSigningSecret", "hookList", "natsUrls", "dispatchUrl"} {
			inputs[name] = inputs[name].WithDependencies([]resource.URN{upstream})
		}
		m, _, err := constructIntake(t, inputs, false)
		require.NoError(t, err)
		for _, row := range []struct{ typ, name, field string }{
			{kubeSecretType, intakeReceiver, "stringData"}, {configMapType, intakeHooks, "data"},
			{deploymentType, intakeReceiver, "spec"}, {deploymentType, intakeProcessor, "spec"},
		} {
			require.Contains(t, m.Named(t, row.typ, row.name).RPC.GetPropertyDependencies()[row.field].GetUrns(), string(upstream), "%s %s", row.typ, row.name)
		}
	})
	t.Run("unknown inputs at preview", func(t *testing.T) {
		t.Parallel()
		inputs := intakeInputs()
		for _, name := range []string{"githubWebhookSecret", "slackSigningSecret", "hookList", "natsUrls", "dispatchUrl"} {
			inputs[name] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
		}
		m, _, err := constructIntake(t, inputs, true)
		require.NoError(t, err)
		require.True(t, m.Named(t, configMapType, intakeHooks).Inputs["data"].ContainsUnknowns())
		require.True(t, m.Named(t, kubeSecretType, intakeReceiver).Inputs["stringData"].ContainsUnknowns())
		for _, workload := range []string{intakeReceiver, intakeProcessor} {
			require.True(t, m.Named(t, deploymentType, workload).Inputs["spec"].ContainsUnknowns(), workload)
		}
	})
	t.Run("an nkey seed in a plain input", func(t *testing.T) {
		t.Parallel()
		seed, _ := testnats.User(t)
		inputs := intakeInputs()
		inputs["githubReadProfile"] = property.New(seed)
		m, _, err := constructIntake(t, inputs, false)
		require.ErrorContains(t, err, "githubReadProfile holds an nkey seed")
		require.NotContains(t, err.Error(), seed)
		require.Empty(t, m.Types())
	})
	t.Run("no Kubernetes provider", func(t *testing.T) {
		t.Parallel()
		m := intakeMocks()
		_, err := pulumitest.Construct(t, m, intakeType, "example-intake", intakeInputs(), false, nil)
		require.ErrorContains(t, err, `needs a "kubernetes" provider`)
		require.Empty(t, m.Types())
	})
}

// The receiver's Secret holds the two webhook secrets and nothing else, as secrets, and the
// receiver reads each by reference under its setting's name; the processor reads no key of it and
// holds no webhook secret.
func TestTheIntakeReceiversSecretHoldsTheTwoWebhookSecretsAlone(t *testing.T) {
	t.Parallel()
	m := constructedIntake(t)
	secret := m.One(t, kubeSecretType)
	require.Equal(t, intakeReceiver, secret.Name)
	require.NotContains(t, secret.Inputs, resource.PropertyKey("data"))
	data, wrapped := pulumitest.Plain(secret.Inputs["stringData"])
	require.ElementsMatch(t, []resource.PropertyKey{"github-webhook-secret", "slack-signing-secret"}, data.ObjectValue().StableKeys())
	for key, want := range map[resource.PropertyKey]string{"github-webhook-secret": intakeGitHubSecret, "slack-signing-secret": intakeSlackSecret} {
		value, isSecret := pulumitest.Plain(data.ObjectValue()[key])
		require.True(t, isSecret || wrapped, "%s is kept secret", key)
		require.Equal(t, want, value.StringValue(), string(key))
	}
	receiver := intakeContainer(t, m, intakeReceiver)
	require.NotContains(t, receiver, "envFrom")
	env := containerEnv(t, receiver)
	require.Equal(t, map[string]any{"name": intakeReceiver, "key": "github-webhook-secret"}, env["ENVOY_GITHUB_WEBHOOK_SECRET"])
	require.Equal(t, map[string]any{"name": intakeReceiver, "key": "slack-signing-secret"}, env["ENVOY_SLACK_SIGNING_SECRET"])
	processor := intakeContainer(t, m, intakeProcessor)
	require.NotContains(t, processor, "envFrom")
	for name, value := range containerEnv(t, processor) {
		_, fromSecret := value.(map[string]any)
		require.False(t, fromSecret, "the processor reads no Secret: %s", name)
		require.NotContains(t, []string{"ENVOY_GITHUB_WEBHOOK_SECRET", "ENVOY_SLACK_SIGNING_SECRET"}, name)
	}
}

// The processor's admin port listens on the loopback address alone, and no Service selects the
// processor's pods or publishes that port: the receiver's Service is the one Service, its public
// port alone.
func TestTheIntakeProcessorsAdminPortIsInNoService(t *testing.T) {
	t.Parallel()
	m := constructedIntake(t)
	require.Equal(t, "127.0.0.1:9091", intakeEnv(t, m, intakeProcessor)["ENVOY_INTAKE_ADMIN_LISTEN"])
	services := 0
	for _, r := range m.Registrations() {
		if r.Type != serviceType {
			continue
		}
		services++
		spec := r.Inputs.Mappable()["spec"].(map[string]any)
		require.NotEqual(t, intakeProcessor, spec["selector"].(map[string]any)["app"], "Service %s selects no processor pod", r.Name)
		for _, item := range spec["ports"].([]any) {
			port := item.(map[string]any)
			require.NotEqual(t, 9091.0, port["port"], "Service %s publishes no admin port", r.Name)
			require.NotEqual(t, 9091.0, port["targetPort"], "Service %s publishes no admin port", r.Name)
		}
	}
	require.Equal(t, 1, services, "the receiver's Service is the one Service")
}

// The receiver rolls with RollingUpdate and maxUnavailable 0, so an answer never waits on a
// rollout, and the processor is recreated, whatever the replica counts.
func TestTheIntakeComponentsDeploymentsKeepTheirStrategies(t *testing.T) {
	t.Parallel()
	for _, replicas := range []float64{1, 3} {
		inputs := intakeInputs()
		inputs["receiverReplicas"], inputs["processorReplicas"] = property.New(replicas), property.New(replicas)
		m, _, err := constructIntake(t, inputs, false)
		require.NoError(t, err)
		for workload, want := range map[string]map[string]any{
			intakeReceiver:  {"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxUnavailable": 0.0, "maxSurge": 1.0}},
			intakeProcessor: {"type": "Recreate"},
		} {
			require.Equal(t, want, m.Named(t, deploymentType, workload).Inputs.Mappable()["spec"].(map[string]any)["strategy"], "%s at %v replicas", workload, replicas)
		}
	}
}

// The hook list is the one key hooks.json of ConfigMap envoy-intake-processor-hooks in namespace
// envoy, made from hookList as given, mounted read-only at /etc/envoy-intake/hooks.json, the path
// ENVOY_INTAKE_HOOK_LIST names; a change to it recreates the processor through its
// resourceVersion on the pod template; and hookList is required, with no default.
func TestTheIntakeProcessorsHookListIsItsConfigMap(t *testing.T) {
	t.Parallel()
	m := constructedIntake(t)
	config := m.One(t, configMapType)
	require.Equal(t, intakeHooks, config.Name)
	require.Equal(t, map[string]any{"name": intakeHooks, "namespace": "envoy"}, config.Inputs.Mappable()["metadata"])
	require.Equal(t, map[string]any{"hooks.json": intakeHookList}, config.Inputs.Mappable()["data"])
	pod := deploymentPodTemplate(t, m, intakeProcessor)
	var hooks map[string]any
	for _, item := range pod["spec"].(map[string]any)["volumes"].([]any) {
		if volume := item.(map[string]any); volume["configMap"] != nil {
			require.Nil(t, hooks, "the processor mounts one ConfigMap")
			hooks = volume
		}
	}
	require.Equal(t, map[string]any{"name": intakeHooks, "items": []any{map[string]any{"key": "hooks.json", "path": "hooks.json"}}}, hooks["configMap"])
	var mounts []any
	for _, item := range intakeContainer(t, m, intakeProcessor)["volumeMounts"].([]any) {
		if mount := item.(map[string]any); mount["name"] == hooks["name"] {
			mounts = append(mounts, mount)
		}
	}
	require.Equal(t, []any{map[string]any{"name": hooks["name"], "mountPath": "/etc/envoy-intake", "readOnly": true}}, mounts)
	require.Equal(t, "/etc/envoy-intake/hooks.json", intakeEnv(t, m, intakeProcessor)["ENVOY_INTAKE_HOOK_LIST"])
	require.NotContains(t, intakeEnv(t, m, intakeReceiver), "ENVOY_INTAKE_HOOK_LIST")
	require.Equal(t, intakeHooks+"-resource-version", pod["metadata"].(map[string]any)["annotations"].(map[string]any)["checksum/"+intakeHooks])

	inputs := intakeInputs()
	delete(inputs, "hookList")
	requireRefusedBeforeRegistering(t, inputs, "hookList is required")
	requireRequiredWithNoDefault(t, "hookList")
}

// The processor takes the installation's Cipher read profile entry as
// ENVOY_INTAKE_GITHUB_READ_PROFILE and Dispatch's base URL as DISPATCH_URL, each from its own
// required input with no default, and the receiver takes neither. dispatchUrl may be another
// resource's output, unknown at preview. An absent or malformed value of either is refused naming
// its input and never quoting it, and a malformed address reaches no registered resource.
func TestTheIntakeProcessorTakesItsReadProfileAndDispatchAddress(t *testing.T) {
	t.Parallel()
	t.Run("rendered", func(t *testing.T) {
		t.Parallel()
		inputs := intakeInputs()
		inputs["dispatchUrl"] = property.New(intakeDispatchURL + "/")
		m, _, err := constructIntake(t, inputs, false)
		require.NoError(t, err)
		processor := intakeEnv(t, m, intakeProcessor)
		require.Equal(t, intakeReadProfile, processor["ENVOY_INTAKE_GITHUB_READ_PROFILE"])
		require.Equal(t, intakeDispatchURL, processor["DISPATCH_URL"], "the trailing slash is dropped")
		receiver := intakeEnv(t, m, intakeReceiver)
		require.NotContains(t, receiver, "ENVOY_INTAKE_GITHUB_READ_PROFILE")
		require.NotContains(t, receiver, "DISPATCH_URL")
	})
	t.Run("dispatchUrl from another resource", func(t *testing.T) {
		t.Parallel()
		inputs := intakeInputs()
		inputs["dispatchUrl"] = inputs["dispatchUrl"].WithDependencies([]resource.URN{upstream})
		m, _, err := constructIntake(t, inputs, false)
		require.NoError(t, err)
		require.Equal(t, intakeDispatchURL, intakeEnv(t, m, intakeProcessor)["DISPATCH_URL"])
		require.Contains(t, m.Named(t, deploymentType, intakeProcessor).RPC.GetPropertyDependencies()["spec"].GetUrns(), string(upstream))
		require.NotContains(t, m.Named(t, deploymentType, intakeReceiver).RPC.GetPropertyDependencies()["spec"].GetUrns(), string(upstream))
	})
	t.Run("dispatchUrl unknown at preview", func(t *testing.T) {
		t.Parallel()
		inputs := intakeInputs()
		inputs["dispatchUrl"] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
		m, _, err := constructIntake(t, inputs, true)
		require.NoError(t, err)
		require.True(t, m.Named(t, deploymentType, intakeProcessor).Inputs["spec"].ContainsUnknowns())
	})
	t.Run("each required with no default", func(t *testing.T) {
		t.Parallel()
		for _, input := range []string{"githubReadProfile", "dispatchUrl"} {
			inputs := intakeInputs()
			delete(inputs, input)
			requireRefusedBeforeRegistering(t, inputs, input+" is required")
		}
		requireRequiredWithNoDefault(t, "githubReadProfile", "dispatchUrl")
	})
	for name, value := range map[string]string{
		"a profile with a space":   "EXAMPLE GITHUB_READ",
		"a profile with a newline": "EXAMPLE_GITHUB_READ\n",
		"a profile with a control": "EXAMPLE_GITHUB\x00READ",
		"a blank profile":          " ",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inputs := intakeInputs()
			inputs["githubReadProfile"] = property.New(value)
			m, _, err := constructIntake(t, inputs, false)
			require.ErrorContains(t, err, "githubReadProfile")
			require.Empty(t, m.Types(), "nothing registers once githubReadProfile is refused")
			if supplied := strings.TrimSpace(value); supplied != "" {
				require.NotContains(t, err.Error(), supplied, "the refusal quotes no part of the profile")
			}
		})
	}
	for name, value := range map[string]string{
		"empty":          "",
		"no scheme":      "dispatch.internal.example",
		"another scheme": "ftp://dispatch.internal.example",
		"no host":        "https:///api",
		"userinfo":       "https://" + "example-user" + ":" + "example-cred" + "@dispatch.internal.example",
		"a query":        "https://dispatch.internal.example/?example=query",
		"a fragment":     "https://dispatch.internal.example/#example-fragment",
	} {
		t.Run("dispatchUrl with "+name, func(t *testing.T) {
			t.Parallel()
			inputs := intakeInputs()
			inputs["dispatchUrl"] = property.New(value)
			m, _, err := constructIntake(t, inputs, false)
			require.ErrorContains(t, err, "dispatchUrl")
			if value != "" {
				require.NotContains(t, err.Error(), value, "the refusal quotes no part of the URL")
			}
			for _, r := range m.Registrations() {
				require.False(t, r.Type == deploymentType && r.Name == intakeProcessor, "the processor's Deployment registers with no malformed address")
				if value == "" {
					continue
				}
				for _, s := range allStrings(resource.NewProperty(r.Inputs)) {
					require.NotContains(t, s, value, "%s %s holds the malformed address", r.Type, r.Name)
				}
			}
		})
	}
}

// mergeWindowAppId is optional with no default: given, the processor reads it as
// ENVOY_MERGE_WINDOW_APP_ID; unset, no such variable is rendered, so the processor's fold marks no
// run; the receiver never takes it; and a value that is no GitHub App id is refused.
func TestTheIntakeProcessorTakesTheMergeWindowApp(t *testing.T) {
	t.Parallel()
	inputs := intakeInputs()
	inputs["mergeWindowAppId"] = property.New(intakeMergeWindowApp)
	m, _, err := constructIntake(t, inputs, false)
	require.NoError(t, err)
	require.Equal(t, intakeMergeWindowApp, intakeEnv(t, m, intakeProcessor)["ENVOY_MERGE_WINDOW_APP_ID"])
	require.NotContains(t, intakeEnv(t, m, intakeReceiver), "ENVOY_MERGE_WINDOW_APP_ID")

	unset := constructedIntake(t)
	require.NotContains(t, intakeEnv(t, unset, intakeProcessor), "ENVOY_MERGE_WINDOW_APP_ID", "an unset mergeWindowAppId renders no variable")

	required, properties := intakeSchemaInputs(t)
	require.NotContains(t, required, "mergeWindowAppId")
	require.Contains(t, properties, "mergeWindowAppId")
	require.NotContains(t, properties["mergeWindowAppId"], "default")
	require.NotContains(t, properties["mergeWindowAppId"], "defaultInfo")

	for _, value := range []string{"0", "0123", "example-app", " "} {
		inputs := intakeInputs()
		inputs["mergeWindowAppId"] = property.New(value)
		requireRefusedBeforeRegistering(t, inputs, "mergeWindowAppId")
	}
}

// Each image is required, with no default the component chooses: unset or blank, the inputs are
// refused naming it, before the component requires a provider or registers anything.
func TestTheIntakeInputsRefuseAMissingImage(t *testing.T) {
	t.Parallel()
	for _, image := range []string{"receiverImage", "processorImage"} {
		for name, edit := range map[string]func(*gcp.IntakeArgs){
			"unset": func(a *gcp.IntakeArgs) {
				if image == "receiverImage" {
					a.ReceiverImage = ""
				} else {
					a.ProcessorImage = ""
				}
			},
			"blank": func(a *gcp.IntakeArgs) {
				if image == "receiverImage" {
					a.ReceiverImage = " "
				} else {
					a.ProcessorImage = " "
				}
			},
		} {
			t.Run(image+" "+name, func(t *testing.T) {
				t.Parallel()
				args := intakeArgs()
				edit(args)
				input, err := refusedBeforeAProvider(t, args)
				require.Equal(t, image, input.Input)
				require.ErrorContains(t, err, image+" is required")
			})
		}
		inputs := intakeInputs()
		delete(inputs, image)
		requireRefusedBeforeRegistering(t, inputs, image+" is required")
	}
	requireRequiredWithNoDefault(t, "receiverImage", "processorImage")
}

// The processor's pod carries two projected ServiceAccount tokens for the secrets broker, each
// read-only and living 3600 seconds, at the path its setting names: agentSecretsAudience's at
// AGENT_SECRETS_POD_TOKEN_FILE, which the processor enrolls and renews its enrollment with, and
// agentSecretsExchangeAudience's at AGENT_SECRETS_MACHINE_TOKEN_FILE, which its kubernetes identity
// (AGENT_SECRETS_MACHINE_IDENTITY) trades for its Dispatch credential
// (dispatch://INFRA-8421/comment/bed2f756-3306-4b29-84ff-e6cecba2d371). The receiver's pod carries
// neither token, neither volume and none of those settings, and agentSecretsExchangeAudience is
// required with no default.
func TestTheIntakeProcessorCarriesItsTwoBrokerTokens(t *testing.T) {
	t.Parallel()
	m := constructedIntake(t)
	processor := intakeEnv(t, m, intakeProcessor)
	require.Equal(t, "kubernetes", processor["AGENT_SECRETS_MACHINE_IDENTITY"])
	volumes := deploymentPodTemplate(t, m, intakeProcessor)["spec"].(map[string]any)["volumes"].([]any)
	mounts := intakeContainer(t, m, intakeProcessor)["volumeMounts"].([]any)
	var tokenVolumes []any
	for setting, audience := range map[string]string{
		"AGENT_SECRETS_POD_TOKEN_FILE":     intakeSecretsAud,
		"AGENT_SECRETS_MACHINE_TOKEN_FILE": intakeExchangeAud,
	} {
		file, ok := processor[setting].(string)
		require.True(t, ok, "the processor's pod sets %s", setting)
		var mount map[string]any
		for _, item := range mounts {
			if candidate := item.(map[string]any); candidate["mountPath"] == path.Dir(file) {
				require.Nil(t, mount, "one mount holds the file %s names", setting)
				mount = candidate
			}
		}
		require.NotNil(t, mount, "a mount holds the file %s names, %s", setting, file)
		require.Equal(t, true, mount["readOnly"], "the token %s names is mounted read-only", setting)
		var volume any
		for _, item := range volumes {
			if item.(map[string]any)["name"] == mount["name"] {
				volume = item
			}
		}
		require.Equal(t, map[string]any{"name": mount["name"], "projected": map[string]any{"sources": []any{
			map[string]any{"serviceAccountToken": map[string]any{"audience": audience, "expirationSeconds": 3600.0, "path": path.Base(file)}},
		}}}, volume, "the file %s names is the projected token for %s", setting, audience)
		tokenVolumes = append(tokenVolumes, mount["name"])
	}
	require.NotEqual(t, tokenVolumes[0], tokenVolumes[1], "each token is a volume of its own")

	receiver := intakeEnv(t, m, intakeReceiver)
	for _, setting := range []string{"AGENT_SECRETS_POD_TOKEN_FILE", "AGENT_SECRETS_MACHINE_TOKEN_FILE", "AGENT_SECRETS_MACHINE_IDENTITY"} {
		require.NotContains(t, receiver, setting, "the receiver holds no broker token")
	}
	for _, item := range deploymentPodTemplate(t, m, intakeReceiver)["spec"].(map[string]any)["volumes"].([]any) {
		volume := item.(map[string]any)
		require.NotContains(t, tokenVolumes, volume["name"], "the receiver mounts no broker token")
		projected, _ := volume["projected"].(map[string]any)
		sources, _ := projected["sources"].([]any)
		for _, source := range sources {
			token, _ := source.(map[string]any)["serviceAccountToken"].(map[string]any)
			require.NotContains(t, []any{intakeSecretsAud, intakeExchangeAud}, token["audience"], "the receiver's volume %s holds a broker token", volume["name"])
		}
	}
	requireRequiredWithNoDefault(t, "agentSecretsExchangeAudience")
}

// agentSecretsExchangeAudience is refused, before the component requires a provider or registers
// anything, as a core.InputError naming it: unset, blank, holding whitespace or a control
// character, holding an nkey seed, or equal to agentSecretsAudience or to natsAudience, since the
// broker refuses one token at its pod and exchange audiences alike and the NATS token crosses every
// CONNECT.
func TestTheIntakeInputsRefuseABadExchangeAudience(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for name, value := range map[string]string{
		"unset":                         "",
		"blank":                         " ",
		"with a space":                  "example secrets exchange audience",
		"with a newline":                "example-secrets-exchange-audience\n",
		"with a control character":      "example-secrets\x00exchange-audience",
		"holding an nkey seed":          seed,
		"equal to agentSecretsAudience": intakeSecretsAud,
		"equal to natsAudience":         intakeNatsAudience,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args := intakeArgs()
			args.AgentSecretsExchangeAudience = value
			input, err := refusedBeforeAProvider(t, args)
			require.Equal(t, "agentSecretsExchangeAudience", input.Input)
			require.ErrorContains(t, err, "agentSecretsExchangeAudience")
			require.NotContains(t, err.Error(), seed, "the refusal prints no seed")
		})
	}
	inputs := intakeInputs()
	delete(inputs, "agentSecretsExchangeAudience")
	requireRefusedBeforeRegistering(t, inputs, "agentSecretsExchangeAudience is required")
	requireRequiredWithNoDefault(t, "agentSecretsExchangeAudience")
}
