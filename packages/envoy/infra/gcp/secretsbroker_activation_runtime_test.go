package gcp_test

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/cipher/config"
)

func TestGoogleSecretsBrokerStagesBrowserSignInWhileServingOff(t *testing.T) {
	inputs := googleBrokerInputs()
	signIn := inputs["signIn"]
	delete(inputs, "signIn")
	inputs["existingKmsKey"] = property.New("projects/sample-secrets/locations/global/keyRings/fixture/cryptoKeys/fixture")
	inputs["runtimeEnvironment"] = property.New(property.NewMap(map[string]property.Value{
		"BROKER_SIGNIN_SESSION_SECONDS": property.New("3600"),
	}))
	activation := map[string]property.Value{
		"candidateProfilesSecretVersion": property.New("projects/fixture-policy/secrets/next-profiles/versions/2"),
		"candidateSettingsSecretVersion": property.New("projects/fixture-policy/secrets/next-settings/versions/3"),
		"candidateSignIn":                signIn,
	}
	inputs["policyActivation"] = property.New(property.NewMap(activation))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	env := googleBrokerPlainEnvironment(t, m)
	require.Equal(t, "off", env["BROKER_SIGNIN"], "staging OAuth credentials must preserve the serving policy")
	settings := signIn.AsMap().AsMap()
	version := settings["secretVersion"].AsString()
	const clientSecretSetting = "BROKER_SIGNIN_CLIENT_SECRET_FILE"
	require.NotEmpty(t, env[clientSecretSetting], "the candidate must receive a mounted OAuth credential")
	requireGoogleBrokerMountedPolicyFile(t, m, env[clientSecretSetting], version)

	const credential = "synthetic-browser-oauth-client-secret"
	fixture := filepath.Join(t.TempDir(), "client-secret")
	require.NoError(t, os.WriteFile(fixture, []byte(credential), 0o600))
	env[clientSecretSetting] = fixture
	env["BROKER_DATABASE_URL"] = "postgres://fixture:fixture@127.0.0.1:5432/fixture?sslmode=disable"
	active, candidate, err := config.LoadGenerations(func(name string) string { return env[name] }, map[string]string{"BROKER_SIGNIN": ""})
	require.NoError(t, err)
	require.NotNil(t, candidate)
	require.True(t, active.PolicyConfiguration.SignInOff)
	require.Empty(t, active.SignIn.ClientSecret)
	require.False(t, candidate.PolicyConfiguration.SignInOff)
	require.Equal(t, settings["clientId"].AsString(), candidate.SignIn.ClientID)
	require.Equal(t, credential, candidate.SignIn.ClientSecret)
	require.Equal(t, time.Hour, candidate.SignIn.SessionLifetime)

	delete(activation, "candidateSettingsSecretVersion")
	inputs["policyActivation"] = property.New(property.NewMap(activation))
	m, _, err = constructGoogleBroker(t, inputs)
	require.ErrorContains(t, err, "candidateSettingsSecretVersion")
	require.Empty(t, m.Types())
}

func TestGoogleSecretsBrokerStagesIndependentAirlockAuthority(t *testing.T) {
	inputs := googleBrokerInputs()
	delete(inputs, "signIn")
	inputs["existingKmsKey"] = property.New("projects/sample-secrets/locations/global/keyRings/fixture/cryptoKeys/fixture")
	inputs["airlock"] = property.New(property.NewMap(map[string]property.Value{
		"profiles":         property.New(`{"generation":1,"profiles":[]}`),
		"proxyUrl":         property.New("http://proxy.example.org:13381"),
		"caCertificate":    property.New(googleBrokerTestCertificate(t)),
		"existingCaSecret": property.New("current-airlock"),
		"clusterRanges":    stringArray("10.12.0.0/16"),
	}))
	const certVersion = "projects/fixture-policy/secrets/next-ca/versions/2"
	const keyVersion = "projects/fixture-policy/secrets/next-key/versions/7"
	activation := property.New(property.NewMap(map[string]property.Value{
		"candidateProfilesSecretVersion": property.New("projects/fixture-policy/secrets/next-profiles/versions/2"),
		"candidateAirlockCa": property.New(property.NewMap(map[string]property.Value{
			"certificateSecretVersion": property.New(certVersion).WithDependencies([]resource.URN{upstream}),
			"keySecretVersion":         property.New(keyVersion).WithDependencies([]resource.URN{upstream}),
		})),
	}))
	inputs["policyActivation"] = activation
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	env := googleBrokerPlainEnvironment(t, m)
	const certSetting = "BROKER_CANDIDATE_AIRLOCK_CA_CERT_FILE"
	const keySetting = "BROKER_CANDIDATE_AIRLOCK_CA_KEY_FILE"
	require.NotEmpty(t, env[certSetting], "a candidate that changes bound hosts needs a separate certificate")
	require.NotEmpty(t, env[keySetting])
	require.NotEqual(t, env[certSetting], env[keySetting])
	requireGoogleBrokerMountedPolicyFile(t, m, env[certSetting], certVersion)
	requireGoogleBrokerMountedPolicyFile(t, m, env[keySetting], keyVersion)

	env["BROKER_DATABASE_URL"] = "postgres://fixture:fixture@127.0.0.1:5432/fixture?sslmode=disable"
	active, candidate, err := config.LoadGenerations(func(name string) string { return env[name] }, nil)
	require.NoError(t, err)
	require.NotNil(t, candidate)
	require.Equal(t, env["BROKER_AIRLOCK_CA_CERT_FILE"], active.AirlockCACertFile)
	require.Equal(t, env["BROKER_AIRLOCK_CA_KEY_FILE"], active.AirlockCAKeyFile)
	pod := googleBrokerPodTemplate(t, m)["spec"].(map[string]any)
	for _, activeFile := range []string{active.AirlockCACertFile, active.AirlockCAKeyFile} {
		mount := activationTestMount(t, pod, path.Dir(activeFile))
		require.Equal(t, true, mount["readOnly"])
		volume := activationTestVolume(t, pod, mount["name"])
		require.Equal(t, inputs["airlock"].AsMap().AsMap()["existingCaSecret"].AsString(), volume["secret"].(map[string]any)["secretName"])
	}
	require.Equal(t, env[certSetting], candidate.AirlockCACertFile)
	require.Equal(t, env[keySetting], candidate.AirlockCAKeyFile)
	require.NotEqual(t, active.AirlockCACertFile, candidate.AirlockCACertFile)
	require.NotEqual(t, active.AirlockCAKeyFile, candidate.AirlockCAKeyFile)

	delete(inputs, "airlock")
	m, _, err = constructGoogleBroker(t, inputs)
	require.ErrorContains(t, err, "candidateAirlockCa")
	require.Empty(t, m.Types())
}

func TestGoogleSecretsBrokerRefusesASeedInPlainInputs(t *testing.T) {
	key, err := nkeys.CreateUser()
	require.NoError(t, err)
	defer key.Wipe()
	seed, err := key.Seed()
	require.NoError(t, err)
	for _, test := range []struct{ name, key, value string }{
		{"value", "example.org/example", string(seed)},
		{"key", "example.org/" + string(seed), "test"},
	} {
		t.Run(test.name, func(t *testing.T) {
			inputs := googleBrokerInputs()
			inputs["ingressAnnotations"] = property.New(property.NewMap(map[string]property.Value{test.key: property.New(test.value)}))
			m, _, err := constructGoogleBroker(t, inputs)
			require.Error(t, err, "a seed in an annotation must fail before any registration")
			if strings.Contains(err.Error(), string(seed)) {
				t.Fatal("the refusal contains the generated fixture seed")
			}
			require.ErrorContains(t, err, "ingressAnnotations")
			require.ErrorContains(t, err, "nkey seed")
			require.Empty(t, m.Types())
		})
	}
}

func requireGoogleBrokerMountedPolicyFile(t *testing.T, m *pulumitest.Mocks, file, version string) {
	t.Helper()
	pod := googleBrokerPodTemplate(t, m)["spec"].(map[string]any)
	mount := activationTestMount(t, pod, path.Dir(file))
	require.Equal(t, true, mount["readOnly"])
	volume := activationTestVolume(t, pod, mount["name"])
	csi := volume["csi"].(map[string]any)
	className := csi["volumeAttributes"].(map[string]any)["secretProviderClass"]
	const classType = "kubernetes:secrets-store.csi.x-k8s.io/v1:SecretProviderClass"
	for _, row := range m.Registrations() {
		if row.Type != classType || row.Inputs["metadata"].ObjectValue()["name"].StringValue() != className {
			continue
		}
		parameters := row.Inputs["spec"].ObjectValue()["parameters"].ObjectValue()
		var mounted []map[string]string
		require.NoError(t, yaml.Unmarshal([]byte(parameters["secrets"].StringValue()), &mounted))
		require.Contains(t, mounted, map[string]string{"resourceName": version, "path": path.Base(file)})
		return
	}
	t.Fatalf("the broker's volume references missing SecretProviderClass %v", className)
}
