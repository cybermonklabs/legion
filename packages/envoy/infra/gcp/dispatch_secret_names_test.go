package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const dispatchNamedKey = "value"

func dispatchSecretRef(name, key string) map[string]any {
	return map[string]any{"name": name, "key": key}
}

func dispatchOwnSecretRef(key string) map[string]any {
	return dispatchSecretRef("example-dispatch-dispatch", key)
}

func setDispatchSecretNames(a *gcp.DispatchArgs) {
	a.SigningKeys = []gcp.DispatchSigningKeyArgs{
		{SecretName: "example-signing-key-2", SecretKey: dispatchNamedKey},
		{SecretName: "example-signing-key-1", SecretKey: dispatchNamedKey},
	}
	a.AgentTokenSecrets = []gcp.DispatchSecretKeyArgs{
		{SecretName: "example-agent-token-2", SecretKey: dispatchNamedKey},
		{SecretName: "example-agent-token-1", SecretKey: dispatchNamedKey},
	}
	a.PushKeySecretName, a.PushKeySecretKey = "example-push-key-1", dispatchNamedKey
	a.SignInClientSecret = nil
	a.SignInClientSecretName, a.SignInClientSecretKey = "example-sign-in-1", dispatchNamedKey
	a.ListenerSharedToken = pulumi.BoolRef(false)
}

func requireDispatchSecretNames(t *testing.T, m *pulumitest.Mocks) {
	t.Helper()
	require.Equal(t, dispatchGoldenWithout(t,
		dispatchAgentTokenPassword,
		dispatchResourceName{dispatchVAPIDKeyType, "example-dispatch-push-vapid-key"},
		dispatchResourceName{randomPasswordType, "example-dispatch-listener-token"},
		dispatchResourceName{randomPasswordType, "example-dispatch-signing-key"},
		dispatchResourceName{"kubernetes:core/v1:Secret", "example-dispatch-listener"},
	), dispatchRegistrations(m), "the component makes none of the values that it reads by name")
	require.Equal(t, []string{"DATABASE_URL"}, secretDataKeys(dispatchSecretData(t, m)))

	app := appEnv(t, m)
	require.Equal(t, dispatchSecretRef("example-signing-key-2", dispatchNamedKey), app["DISPATCH_SIGNING_KEY_1"])
	require.Equal(t, dispatchSecretRef("example-signing-key-1", dispatchNamedKey), app["DISPATCH_SIGNING_KEY_2"])
	require.Equal(t, "$(DISPATCH_SIGNING_KEY_1) $(DISPATCH_SIGNING_KEY_2)", app["DISPATCH_SIGNING_KEY"])
	require.Equal(t, dispatchSecretRef("example-agent-token-2", dispatchNamedKey), app["DISPATCH_AGENT_TOKEN_1"])
	require.Equal(t, dispatchSecretRef("example-agent-token-1", dispatchNamedKey), app["DISPATCH_AGENT_TOKEN_2"])
	require.Equal(t, "$(DISPATCH_AGENT_TOKEN_1) $(DISPATCH_AGENT_TOKEN_2)", app["DISPATCH_AGENT_TOKEN"])
	require.Equal(t, dispatchSecretRef("example-push-key-1", dispatchNamedKey), app["DISPATCH_PUSH_VAPID_KEY"])
	require.Equal(t, dispatchSecretRef("example-sign-in-1", dispatchNamedKey), app["DISPATCH_SIGNIN_CLIENT_SECRET"])
	for _, setting := range []string{"DISPATCH_SIGNING_KEY", "DISPATCH_AGENT_TOKEN"} {
		requireRightAfter(t, m, setting+"_1", setting+"_2")
		requireRightAfter(t, m, setting+"_2", setting)
	}
}

func TestDispatchReadsItsSecretsByName(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	setDispatchSecretNames(args)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	requireDispatchSecretNames(t, m)
}

func TestConstructReadsItsSecretsByName(t *testing.T) {
	t.Parallel()
	entry := func(name string) property.Value {
		return property.New(property.NewMap(map[string]property.Value{
			"secretName": property.New(name), "secretKey": property.New(dispatchNamedKey),
		}))
	}
	inputs := dispatchConstructBaseInputs()
	delete(inputs, "signInClientSecret")
	inputs["signingKeys"] = property.New(property.NewArray([]property.Value{entry("example-signing-key-2"), entry("example-signing-key-1")}))
	inputs["agentTokenSecrets"] = property.New(property.NewArray([]property.Value{entry("example-agent-token-2"), entry("example-agent-token-1")}))
	inputs["pushKeySecretName"] = property.New("example-push-key-1")
	inputs["pushKeySecretKey"] = property.New(dispatchNamedKey)
	inputs["signInClientSecretName"] = property.New("example-sign-in-1")
	inputs["signInClientSecretKey"] = property.New(dispatchNamedKey)
	inputs["listenerSharedToken"] = property.New(false)
	m := newMocks()
	response, err := constructDispatchOnMocks(t, m, inputs)
	require.NoError(t, err)
	require.Equal(t, []string{"DATABASE_URL"}, secretDataKeys(dispatchSecretData(t, m)))
	require.Equal(t, "$(DISPATCH_SIGNING_KEY_1) $(DISPATCH_SIGNING_KEY_2)", appEnv(t, m)["DISPATCH_SIGNING_KEY"])
	token, ok := response.State.GetOk("agentToken")
	require.True(t, ok, "agentToken is in the state")
	require.True(t, token.IsString(), "agentToken is a known string, not %s", token)
	require.Empty(t, token.AsString())
}

func TestDispatchTakesOneNamedValueWithoutAList(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	setDispatchSecretNames(args)
	args.SigningKeys, args.AgentTokenSecrets = args.SigningKeys[:1], args.AgentTokenSecrets[:1]
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	app := appEnv(t, m)
	require.Equal(t, dispatchSecretRef("example-signing-key-2", dispatchNamedKey), app["DISPATCH_SIGNING_KEY"])
	require.Equal(t, dispatchSecretRef("example-agent-token-2", dispatchNamedKey), app["DISPATCH_AGENT_TOKEN"])
	require.NotContains(t, app, "DISPATCH_SIGNING_KEY_1")
	require.NotContains(t, app, "DISPATCH_AGENT_TOKEN_1")
}

func TestDispatchHoldsAGeneratedSigningKeyBesideANamedOne(t *testing.T) {
	t.Parallel()
	generated := gcp.DispatchSigningKeyArgs{Generation: pulumi.IntRef(0)}
	named := gcp.DispatchSigningKeyArgs{SecretName: "example-signing-key-1", SecretKey: dispatchNamedKey}
	own, other := dispatchOwnSecretRef("DISPATCH_SIGNING_KEY"), dispatchSecretRef("example-signing-key-1", dispatchNamedKey)
	for _, row := range []struct {
		name          string
		keys          []gcp.DispatchSigningKeyArgs
		first, second map[string]any
	}{
		{"the generated key signs", []gcp.DispatchSigningKeyArgs{generated, named}, own, other},
		{"the named key signs", []gcp.DispatchSigningKeyArgs{named, generated}, other, own},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			args.SigningKeys = row.keys
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, readGolden(t, "dispatch-registrations.golden"), dispatchRegistrations(m), "the running deployment's key keeps its resource")
			require.Equal(t, signingKeyResults([]int{0}), dispatchSigningKey(t, m))
			app := appEnv(t, m)
			require.Equal(t, row.first, app["DISPATCH_SIGNING_KEY_1"])
			require.Equal(t, row.second, app["DISPATCH_SIGNING_KEY_2"])
			require.Equal(t, "$(DISPATCH_SIGNING_KEY_1) $(DISPATCH_SIGNING_KEY_2)", app["DISPATCH_SIGNING_KEY"])
		})
	}
}

func TestDispatchOneGenerationInSigningKeysRendersTheDefaultPod(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	args.SigningKeys = []gcp.DispatchSigningKeyArgs{{Generation: pulumi.IntRef(0)}}
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	requirePodGolden(t, m, "example-dispatch", "dispatch-pod.golden")
}

func TestDispatchListenerWithoutASharedTokenAdmitsTheAppsAccount(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	args.ListenerSharedToken = pulumi.BoolRef(false)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	listener, app := listenerEnv(t, m), appEnv(t, m)
	require.NotContains(t, listener, "ENVOY_API_TOKEN")
	require.NotContains(t, app, "ENVOY_TOKEN")
	require.NotContains(t, listener, "ENVOY_API_ALLOW_UNAUTHENTICATED")
	require.NotEmpty(t, listener["ENVOY_OIDC_ISSUER"])
	require.Equal(t, app["ENVOY_URL"], listener["ENVOY_OIDC_AUDIENCE"])
	require.Equal(t, "system:serviceaccount:dispatch:example-dispatch", listener["ENVOY_OIDC_ACCOUNTS"])
	require.NotEmpty(t, app["ENVOY_ACCOUNT_TOKEN_FILE"])
	for _, deployment := range []string{"example-dispatch", "example-dispatch-listener"} {
		annotations, _ := deploymentPodTemplate(t, m, deployment)["metadata"].(map[string]any)["annotations"].(map[string]any)
		require.NotContains(t, annotations, "checksum/example-dispatch-listener", deployment)
	}
}

func TestDispatchRefusesABadSecretName(t *testing.T) {
	t.Parallel()
	named := gcp.DispatchSecretKeyArgs{SecretName: "example-secret", SecretKey: dispatchNamedKey}
	key := gcp.DispatchSigningKeyArgs{SecretName: "example-secret", SecretKey: dispatchNamedKey}
	generation := func(n int) gcp.DispatchSigningKeyArgs {
		return gcp.DispatchSigningKeyArgs{Generation: pulumi.IntRef(n)}
	}
	signingKeys := func(keys ...gcp.DispatchSigningKeyArgs) func(*gcp.DispatchArgs) {
		return func(a *gcp.DispatchArgs) { a.SigningKeys = keys }
	}
	agentTokens := func(tokens ...gcp.DispatchSecretKeyArgs) func(*gcp.DispatchArgs) {
		return func(a *gcp.DispatchArgs) { a.AgentTokenSecrets = tokens }
	}
	for _, row := range []struct {
		name, input string
		edit        func(*gcp.DispatchArgs)
		want        string
	}{
		{"both key sets", "signingKeys", func(a *gcp.DispatchArgs) {
			a.SigningKeys, a.SigningKeyGenerations = []gcp.DispatchSigningKeyArgs{key}, []int{0}
		}, "signingKeys is set beside signingKeyGenerations"},
		{"an empty signing key", "signingKeys", signingKeys(key, gcp.DispatchSigningKeyArgs{}), "signingKeys[1] names no key"},
		{"a generation with a Secret", "signingKeys", signingKeys(gcp.DispatchSigningKeyArgs{
			Generation: pulumi.IntRef(0), SecretName: "example-secret", SecretKey: dispatchNamedKey,
		}), "signingKeys[0] gives a generation and a Secret"},
		{"a negative generation", "signingKeys", signingKeys(key, generation(-1)), "signingKeys[1] is generation -1"},
		{"two generations", "signingKeys", signingKeys(generation(0), key, generation(1)), "signingKeys[2] is a second generation"},
		{"a repeated signing key", "signingKeys", signingKeys(key, generation(0), key), "signingKeys[2] repeats the Secret example-secret's key value"},
		{"the generated key by its name", "signingKeys", signingKeys(generation(0), gcp.DispatchSigningKeyArgs{
			SecretName: "example-dispatch-dispatch", SecretKey: "DISPATCH_SIGNING_KEY",
		}), "signingKeys[1] repeats the Secret example-dispatch-dispatch's key DISPATCH_SIGNING_KEY"},
		{"a signing key without its key", "signingKeys", signingKeys(gcp.DispatchSigningKeyArgs{SecretName: "example-secret"}),
			"signingKeys[0].secretKey required when signingKeys[0].secretName is set"},
		{"an invalid signing key Secret", "signingKeys", signingKeys(gcp.DispatchSigningKeyArgs{SecretName: "Example_Secret", SecretKey: dispatchNamedKey}),
			`signingKeys[0].secretName "Example_Secret" must be a DNS subdomain`},
		{"tokens beside the generated one", "agentTokenSecrets", func(a *gcp.DispatchArgs) {
			a.AgentTokenSecrets, a.SharedAgentToken = []gcp.DispatchSecretKeyArgs{named}, pulumi.BoolRef(true)
		}, "agentTokenSecrets is set beside sharedAgentToken"},
		{"an empty token", "agentTokenSecrets", agentTokens(named, gcp.DispatchSecretKeyArgs{}), "agentTokenSecrets[1] names no Secret"},
		{"a repeated token", "agentTokenSecrets", agentTokens(named, named), "agentTokenSecrets[1] repeats the Secret example-secret's key value"},
		{"an invalid token key", "agentTokenSecrets", agentTokens(gcp.DispatchSecretKeyArgs{SecretName: "example-secret", SecretKey: ".."}),
			`agentTokenSecrets[0].secretKey ".." must match`},
		{"a push key name alone", "pushKeySecretKey", func(a *gcp.DispatchArgs) { a.PushKeySecretName = "example-secret" },
			"pushKeySecretKey required when pushKeySecretName is set"},
		{"a push key's key alone", "pushKeySecretName", func(a *gcp.DispatchArgs) { a.PushKeySecretKey = dispatchNamedKey },
			"pushKeySecretName required when pushKeySecretKey is set"},
		{"both client secrets", "signInClientSecret", func(a *gcp.DispatchArgs) {
			a.SignInClientSecretName, a.SignInClientSecretKey = "example-secret", dispatchNamedKey
		}, "signInClientSecret is set beside signInClientSecretName and signInClientSecretKey"},
		{"a client secret name alone", "signInClientSecretKey", func(a *gcp.DispatchArgs) {
			a.SignInClientSecret, a.SignInClientSecretName = nil, "example-secret"
		}, "signInClientSecretKey required when signInClientSecretName is set"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			row.edit(args)
			_, err := gcp.ResolveDispatch(args)
			require.ErrorContains(t, err, row.want)
			requireInputError(t, err, row.input)
		})
	}
}
