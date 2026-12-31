package gcp_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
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
	a.PushKeySecretName, a.PushKeySecretKey = "example-push-key-1", dispatchNamedKey
	a.SignInClientSecret = nil
	a.SignInClientSecretName, a.SignInClientSecretKey = "example-sign-in-1", dispatchNamedKey
	a.ListenerSharedToken = pulumi.BoolRef(false)
}

func requireDispatchSecretNames(t *testing.T, m *pulumitest.Mocks) {
	t.Helper()
	require.Equal(t, dispatchGoldenWithout(t,
		dispatchResourceName{dispatchVAPIDKeyType, "example-dispatch-push-vapid-key"},
		dispatchResourceName{randomPasswordType, "example-dispatch-listener-token"},
		dispatchResourceName{randomPasswordType, "example-dispatch-signing-key"},
		dispatchResourceName{"kubernetes:core/v1:Secret", "example-dispatch-listener"},
	), dispatchRegistrations(m), "the component makes none of the values that it reads by name")
	require.ElementsMatch(t, []string{"DATABASE_URL", "DISPATCH_AGENT_TOKEN"}, secretDataKeys(dispatchSecretData(t, m)))
	requireDispatchSecretEnv(t, m)
}

func requireDispatchSecretEnv(t *testing.T, m *pulumitest.Mocks) {
	t.Helper()
	app := appEnv(t, m)
	require.Equal(t, dispatchSecretRef("example-signing-key-2", dispatchNamedKey), app["SIGNING_KEY_1"])
	require.Equal(t, dispatchSecretRef("example-signing-key-1", dispatchNamedKey), app["SIGNING_KEY_2"])
	require.Equal(t, "$(SIGNING_KEY_1) $(SIGNING_KEY_2)", app["DISPATCH_SIGNING_KEY"])
	require.Equal(t, dispatchSecretRef("example-push-key-1", dispatchNamedKey), app["DISPATCH_PUSH_VAPID_KEY"])
	require.Equal(t, dispatchSecretRef("example-sign-in-1", dispatchNamedKey), app["DISPATCH_SIGNIN_CLIENT_SECRET"])
	requireRightAfter(t, m, "SIGNING_KEY_1", "SIGNING_KEY_2")
	requireRightAfter(t, m, "SIGNING_KEY_2", "DISPATCH_SIGNING_KEY")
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
	inputs["pushKeySecretName"] = property.New("example-push-key-1")
	inputs["pushKeySecretKey"] = property.New(dispatchNamedKey)
	inputs["signInClientSecretName"] = property.New("example-sign-in-1")
	inputs["signInClientSecretKey"] = property.New(dispatchNamedKey)
	inputs["listenerSharedToken"] = property.New(false)
	m := newMocks()
	_, err := constructDispatchOnMocks(t, m, inputs)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"DATABASE_URL", "DISPATCH_AGENT_TOKEN"}, secretDataKeys(dispatchSecretData(t, m)))
	requireDispatchSecretEnv(t, m)
}

func TestDispatchTakesOneNamedSigningKeyWithoutAList(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	setDispatchSecretNames(args)
	args.SigningKeys = args.SigningKeys[:1]
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	app := appEnv(t, m)
	require.Equal(t, dispatchSecretRef("example-signing-key-2", dispatchNamedKey), app["DISPATCH_SIGNING_KEY"])
	require.NotContains(t, app, "SIGNING_KEY_1")
}

type secretEntry struct{ secret, key string }

func collectSecretEntries(node any, into map[secretEntry]bool) {
	switch node := node.(type) {
	case []any:
		for _, item := range node {
			collectSecretEntries(item, into)
		}
	case map[string]any:
		for field, value := range node {
			ref, isRef := value.(map[string]any)
			switch {
			case isRef && field == "secretKeyRef":
				into[secretEntry{ref["name"].(string), ref["key"].(string)}] = true
			case isRef && field == "secretRef":
				into[secretEntry{secret: ref["name"].(string)}] = true
			case isRef && field == "secret":
				name, ok := ref["secretName"].(string)
				if !ok {
					name = ref["name"].(string)
				}
				into[secretEntry{secret: name}] = true
				items, _ := ref["items"].([]any)
				for _, item := range items {
					into[secretEntry{name, item.(map[string]any)["key"].(string)}] = true
				}
			default:
				collectSecretEntries(value, into)
			}
		}
	}
}

type secretsOfAnUpdate struct {
	name    string
	pods    map[string]map[secretEntry]bool
	secrets map[string]resource.PropertyMap
}

func secretsOf(name string, m *pulumitest.Mocks) secretsOfAnUpdate {
	update := secretsOfAnUpdate{name: name, pods: map[string]map[secretEntry]bool{}, secrets: map[string]resource.PropertyMap{}}
	for _, r := range m.Registrations() {
		switch r.Type {
		case deploymentType, dispatchMigrateJobType:
			update.pods[r.Name] = map[secretEntry]bool{}
			collectSecretEntries(renderedPodTemplate(r), update.pods[r.Name])
		case "kubernetes:core/v1:Secret":
			update.secrets[r.Name] = resource.PropertyMap{}
			if data := unwrappedProperty(r.Inputs["stringData"]); data.IsObject() {
				for key, value := range data.ObjectValue() {
					update.secrets[r.Name][key] = unwrappedProperty(value)
				}
			}
		}
	}
	return update
}

func TestEveryPodCanRestartInEachUpdateOfAMoveToNamedSecrets(t *testing.T) {
	t.Parallel()
	generated := gcp.DispatchSigningKeyArgs{Generation: pulumi.IntRef(1)}
	named := gcp.DispatchSigningKeyArgs{SecretName: "example-signing-key-1", SecretKey: dispatchNamedKey}
	nameTheOthers := func(a *gcp.DispatchArgs) {
		a.SigningKeys = []gcp.DispatchSigningKeyArgs{named}
		a.PushKeySecretName, a.PushKeySecretKey = "example-push-key-1", dispatchNamedKey
		a.SignInClientSecretName, a.SignInClientSecretKey = "example-sign-in-1", dispatchNamedKey
		a.ListenerSharedToken = pulumi.BoolRef(false)
	}
	ofYourOwn := []string{"example-signing-key-1", "example-push-key-1", "example-sign-in-1"}
	pushKeyProtected := map[string]bool{}
	var updates []secretsOfAnUpdate
	for _, step := range []struct {
		name string
		edit func(*gcp.DispatchArgs)
	}{
		{"before the move", func(a *gcp.DispatchArgs) { a.SigningKeyGenerations = []int{1} }},
		{"the named key verifies", func(a *gcp.DispatchArgs) { a.SigningKeys = []gcp.DispatchSigningKeyArgs{generated, named} }},
		{"the named key signs", func(a *gcp.DispatchArgs) { a.SigningKeys = []gcp.DispatchSigningKeyArgs{named, generated} }},
		{"the replaced values stay", func(a *gcp.DispatchArgs) {
			nameTheOthers(a)
			a.SigningKeyGenerations, a.KeepGeneratedPushKey = []int{1}, true
		}},
		{"the replaced values are gone", func(a *gcp.DispatchArgs) {
			nameTheOthers(a)
			a.SignInClientSecret = nil
		}},
	} {
		args := dispatchRoleArgs()
		args.MigrateStep = true
		step.edit(args)
		m := renderDispatchRoles(t, args)
		update := secretsOf(step.name, m)
		require.ElementsMatch(t, []string{"dispatch", "dispatch-worker", "dispatch-listener", "dispatch-tailnet", "migrate-dispatch"},
			slices.Collect(maps.Keys(update.pods)), step.name)
		updates = append(updates, update)
		for _, key := range registrationsOf(m, dispatchVAPIDKeyType) {
			pushKeyProtected[step.name] = key.RPC.GetProtect()
		}
	}

	for i, own := range updates {
		for _, live := range updates[i:min(i+2, len(updates))] {
			for pod, entries := range own.pods {
				for entry := range entries {
					if slices.Contains(ofYourOwn, entry.secret) {
						continue
					}
					asked, written := own.secrets[entry.secret]
					require.True(t, written, "%s of %q asks for the Secret %s, which nobody writes", pod, own.name, entry.secret)
					// Pulumi deletes a Secret that leaves the program after the roll.
					found, stays := live.secrets[entry.secret]
					if !stays || entry.key == "" {
						continue
					}
					key := resource.PropertyKey(entry.key)
					if value, has := found[key]; !has || !value.DeepEquals(asked[key]) {
						t.Errorf("%s of %q cannot restart in %q: the Secret %s has lost or changed its %s", pod, own.name, live.name, entry.secret, entry.key)
					}
				}
			}
		}
	}
	require.ElementsMatch(t, []string{"DATABASE_URL", "DISPATCH_AGENT_TOKEN"}, secretDataKeys(updates[len(updates)-1].secrets["dispatch-dispatch"]))
	require.Equal(t, map[string]bool{
		"before the move": true, "the named key verifies": true, "the named key signs": true, "the replaced values stay": false,
	}, pushKeyProtected, "Pulumi refuses to delete a protected key, so the update before the last one takes the protection off")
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
			require.Equal(t, row.first, app["SIGNING_KEY_1"])
			require.Equal(t, row.second, app["SIGNING_KEY_2"])
			require.Equal(t, "$(SIGNING_KEY_1) $(SIGNING_KEY_2)", app["DISPATCH_SIGNING_KEY"])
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
	key := gcp.DispatchSigningKeyArgs{SecretName: "example-secret", SecretKey: dispatchNamedKey}
	generation := func(n int) gcp.DispatchSigningKeyArgs {
		return gcp.DispatchSigningKeyArgs{Generation: pulumi.IntRef(n)}
	}
	signingKeys := func(keys ...gcp.DispatchSigningKeyArgs) func(*gcp.DispatchArgs) {
		return func(a *gcp.DispatchArgs) { a.SigningKeys = keys }
	}
	for _, row := range []struct {
		name, input string
		edit        func(*gcp.DispatchArgs)
		want        string
	}{
		{"a generation beside the kept ones", "signingKeyGenerations", func(a *gcp.DispatchArgs) {
			a.SigningKeys, a.SigningKeyGenerations = []gcp.DispatchSigningKeyArgs{generation(1), key}, []int{1}
		}, "unset signingKeyGenerations now, and leave signingKeys as it is"},
		{"a repeated kept generation", "signingKeyGenerations", func(a *gcp.DispatchArgs) {
			a.SigningKeys, a.SigningKeyGenerations = []gcp.DispatchSigningKeyArgs{key}, []int{1, 1}
		}, "signingKeyGenerations[1] repeats generation 1"},
		{"an empty signing key", "signingKeys", signingKeys(key, gcp.DispatchSigningKeyArgs{}), "signingKeys[1] names no key"},
		{"a generation with a Secret", "signingKeys", signingKeys(gcp.DispatchSigningKeyArgs{
			Generation: pulumi.IntRef(0), SecretName: "example-secret", SecretKey: dispatchNamedKey,
		}), "signingKeys[0] gives a generation and a Secret"},
		{"a negative generation", "signingKeys", signingKeys(key, generation(-1)), "signingKeys[1] is generation -1"},
		{"two generations", "signingKeys", signingKeys(generation(0), key, generation(1)), "signingKeys[2] is a second generation"},
		{"a repeated signing key", "signingKeys", signingKeys(key, generation(0), key), "signingKeys[2] repeats the Secret example-secret's key value"},
		{"the component's own Secret as a signing key", "signingKeys", signingKeys(generation(0), gcp.DispatchSigningKeyArgs{
			SecretName: "example-dispatch-dispatch", SecretKey: "DISPATCH_SIGNING_KEY",
		}), `signingKeys[1].secretName "example-dispatch-dispatch" is the Secret that the component writes`},
		{"the component's own Secret as the push key", "pushKeySecretName", func(a *gcp.DispatchArgs) {
			a.PushKeySecretName, a.PushKeySecretKey = "example-dispatch-dispatch", "DISPATCH_PUSH_VAPID_KEY"
		}, `pushKeySecretName "example-dispatch-dispatch" is the Secret that the component writes`},
		{"the component's own Secret as the client secret", "signInClientSecretName", func(a *gcp.DispatchArgs) {
			a.SignInClientSecretName, a.SignInClientSecretKey = "example-dispatch-dispatch", "DISPATCH_SIGNIN_CLIENT_SECRET"
		}, `signInClientSecretName "example-dispatch-dispatch" is the Secret that the component writes`},
		{"a signing key without its key", "signingKeys", signingKeys(gcp.DispatchSigningKeyArgs{SecretName: "example-secret"}),
			"signingKeys[0].secretKey required when signingKeys[0].secretName is set"},
		{"an invalid signing key Secret", "signingKeys", signingKeys(gcp.DispatchSigningKeyArgs{SecretName: "Example_Secret", SecretKey: dispatchNamedKey}),
			`signingKeys[0].secretName "Example_Secret" must be a DNS subdomain`},
		{"an invalid signing key's key", "signingKeys", signingKeys(gcp.DispatchSigningKeyArgs{SecretName: "example-secret", SecretKey: ".."}),
			`signingKeys[0].secretKey ".." must match`},
		{"a push key name alone", "pushKeySecretKey", func(a *gcp.DispatchArgs) { a.PushKeySecretName = "example-secret" },
			"pushKeySecretKey required when pushKeySecretName is set"},
		{"a push key's key alone", "pushKeySecretName", func(a *gcp.DispatchArgs) { a.PushKeySecretKey = dispatchNamedKey },
			"pushKeySecretName required when pushKeySecretKey is set"},
		{"a client secret's name in the sandbox", "signInClientSecretName", func(a *gcp.DispatchArgs) {
			*a = *dispatchSandboxArgs()
			a.SignInClientSecretName, a.SignInClientSecretKey = "example-secret", dispatchNamedKey
		}, "signInClientSecretName configures browser sign-in"},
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
