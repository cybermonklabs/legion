package gcp_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// dispatchMergeBotRunnerGoogleAccount stands for the Google account a deployment binds the merge
// bot runner's ServiceAccount to.
const dispatchMergeBotRunnerGoogleAccount = "runner@example.iam.gserviceaccount.com"

// mergeBotRunnerFaults names each way registrations break the runner's account rule: exactly one
// ServiceAccount merge-bot-runner, in namespace, with annotations as its only annotations and its
// token not mounted; no other object named for the runner, such as a StatefulSet, Service,
// NetworkPolicy or volume claim, since no runner image is given; and no workload whose pods run as
// the account.
func mergeBotRunnerFaults(registrations []pulumitest.Registration, namespace string, annotations map[string]any) []string {
	var faults []string
	accounts := 0
	for _, r := range registrations {
		inputs := r.Inputs.Mappable()
		metadata, _ := inputs["metadata"].(map[string]any)
		name, _ := metadata["name"].(string)
		switch {
		case r.Type == "kubernetes:core/v1:ServiceAccount" && name == "merge-bot-runner":
			accounts++
			want := map[string]any{"name": "merge-bot-runner", "namespace": namespace}
			if annotations != nil {
				want["annotations"] = annotations
			}
			if !reflect.DeepEqual(want, metadata) {
				faults = append(faults, fmt.Sprintf("the runner's account's metadata is %v, want %v", metadata, want))
			}
			if inputs["automountServiceAccountToken"] != false {
				faults = append(faults, fmt.Sprintf("the runner's account mounts its token: automountServiceAccountToken is %v", inputs["automountServiceAccountToken"]))
			}
		case strings.Contains(r.Name, "merge-bot-runner") || strings.Contains(name, "merge-bot-runner"):
			faults = append(faults, fmt.Sprintf("%s %s is a runner object, and no runner image is given", r.Type, r.Name))
		}
		spec, _ := inputs["spec"].(map[string]any)
		template, _ := spec["template"].(map[string]any)
		pod, _ := template["spec"].(map[string]any)
		if pod["serviceAccountName"] == "merge-bot-runner" {
			faults = append(faults, fmt.Sprintf("%s %s runs its pods as the runner's account", r.Type, r.Name))
		}
	}
	if accounts != 1 {
		faults = append(faults, fmt.Sprintf("%d ServiceAccounts merge-bot-runner, want 1", accounts))
	}
	return faults
}

// Every Dispatch renders the merge bot runner's ServiceAccount merge-bot-runner in its own
// namespace, with no runner image, so that a deployment can bind it to a Google account before any
// runner runs; it is the only runner object, it mounts no token, and no pod of the component runs
// as it. With mergeBotRunnerGoogleServiceAccount it carries GKE's annotation naming that account,
// and without it none. The controls: the render less the account, the render with a runner
// StatefulSet added, and the render with a workload whose pods run as the account added, each fail
// the rule.
func TestDispatchRendersTheMergeBotRunnerAccountAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, namespace, account string
		annotations              map[string]any
	}{
		{name: "without a Google account", namespace: "dispatch"},
		{name: "with a Google account", namespace: "dispatch", account: dispatchMergeBotRunnerGoogleAccount,
			annotations: map[string]any{"iam.gke.io/gcp-service-account": dispatchMergeBotRunnerGoogleAccount}},
		{name: "in a namespace of the consumer's", namespace: "example-namespace"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := dispatchConstructBaseInputs()
			if row.account != "" {
				inputs["mergeBotRunnerGoogleServiceAccount"] = property.New(row.account)
			}
			if row.namespace != "dispatch" {
				inputs["namespace"] = property.New(row.namespace)
			}
			m, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			registrations := m.Registrations()
			require.Empty(t, mergeBotRunnerFaults(registrations, row.namespace, row.annotations))

			var withoutAccount []pulumitest.Registration
			for _, r := range registrations {
				if r.Type != "kubernetes:core/v1:ServiceAccount" || r.Inputs.Mappable()["metadata"].(map[string]any)["name"] != "merge-bot-runner" {
					withoutAccount = append(withoutAccount, r)
				}
			}
			require.NotEmpty(t, mergeBotRunnerFaults(withoutAccount, row.namespace, row.annotations), "control: a render without the account")
			statefulSet := pulumitest.Registration{Type: "kubernetes:apps/v1:StatefulSet", Name: "example-dispatch-merge-bot-runner", Inputs: resource.NewPropertyMapFromMap(map[string]any{
				"metadata": map[string]any{"name": "merge-bot-runner", "namespace": row.namespace},
			})}
			require.NotEmpty(t, mergeBotRunnerFaults(slices.Concat(registrations, []pulumitest.Registration{statefulSet}), row.namespace, row.annotations), "control: a render with a runner StatefulSet")
			workload := pulumitest.Registration{Type: "kubernetes:apps/v1:Deployment", Name: "example-dispatch-worker", Inputs: resource.NewPropertyMapFromMap(map[string]any{
				"metadata": map[string]any{"name": "example-dispatch-worker", "namespace": row.namespace},
				"spec":     map[string]any{"template": map[string]any{"spec": map[string]any{"serviceAccountName": "merge-bot-runner"}}},
			})}
			require.NotEmpty(t, mergeBotRunnerFaults(slices.Concat(registrations, []pulumitest.Registration{workload}), row.namespace, row.annotations), "control: a render with a workload whose pods run as the account")
		})
	}
}

// A deployment can adopt the runner account before it upgrades the Dispatch image and model.
// Both supported legacy answerers must still reach the app pod when that account is configured.
func TestDispatchRunnerRetainsLegacyChatInputs(t *testing.T) {
	t.Parallel()
	const account = "runner@example.iam.gserviceaccount.com"
	const secret = "projects/example-project/secrets/dispatch-chat"
	for _, tc := range []struct {
		name     string
		settings map[string]property.Value
		env      map[string]string
	}{
		{
			name: "Azure chat",
			settings: map[string]property.Value{
				"azureChatEndpoint":        property.New("https://example.services.ai.azure.com/models"),
				"azureChatDeployment":      property.New("test-chat"),
				"azureChatTokensPerMinute": property.New(120000.0),
				"azureChatApiVersion":      property.New("2024-05-01-preview"),
				"azureChatScope":           property.New("https://cognitiveservices.azure.com/.default"),
				"azureTenantId":            property.New("12345678-1234-1234-1234-123456789012"),
				"azureClientId":            property.New("23456789-1234-1234-1234-123456789012"),
			},
			env: map[string]string{
				"DISPATCH_ANSWERER":                     "azure",
				"DISPATCH_AZURE_CHAT_ENDPOINT":          "https://example.services.ai.azure.com/models",
				"DISPATCH_AZURE_CHAT_DEPLOYMENT":        "test-chat",
				"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": "120000",
				"DISPATCH_AZURE_CHAT_API_VERSION":       "2024-05-01-preview",
				"DISPATCH_AZURE_CHAT_SCOPE":             "https://cognitiveservices.azure.com/.default",
				"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":   "/var/run/secrets/azure-federation/token",
			},
		},
		{
			name: "OpenAI-shaped chat",
			settings: map[string]property.Value{
				"chatEndpoint":    property.New("https://example.invalid/v1"),
				"chatModel":       property.New("test-model"),
				"chatTokenSecret": property.New(secret),
			},
			env: map[string]string{
				"DISPATCH_ANSWERER":        "endpoint",
				"DISPATCH_CHAT_ENDPOINT":   "https://example.invalid/v1",
				"DISPATCH_CHAT_MODEL":      "test-model",
				"DISPATCH_CHAT_TOKEN_FILE": "/var/run/secrets/chat-token/token",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inputs := dispatchConstructBaseInputs()
			inputs["mergeBotRunnerGoogleServiceAccount"] = property.New(account)
			for name, value := range tc.settings {
				inputs[name] = value
			}
			m, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			require.Empty(t, mergeBotRunnerFaults(m.Registrations(), "dispatch", map[string]any{"iam.gke.io/gcp-service-account": account}))
			env := appEnv(t, m)
			for name, value := range tc.env {
				require.Equal(t, value, env[name], name)
			}
			if tc.name == "OpenAI-shaped chat" {
				grant := m.Named(t, "gcp:secretmanager/secretIamMember:SecretIamMember", "example-dispatch-chat-token-accessor")
				require.Equal(t, secret, grant.Inputs.Mappable()["secretId"])
			}
		})
	}
}
