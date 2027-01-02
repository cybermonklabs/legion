package gcp_test

import (
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/cipher/brokerstop"
)

func TestGoogleSecretsBrokerStagesPolicyActivation(t *testing.T) {
	const oldProfiles = `{"generation":4,"profiles":[]}`
	for _, stage := range []string{"prepare", "publish"} {
		t.Run(stage, func(t *testing.T) {
			inputs := googleBrokerInputs()
			delete(inputs, "signIn")
			inputs["airlock"] = property.New(property.NewMap(map[string]property.Value{
				"profiles":         property.New(oldProfiles),
				"proxyUrl":         property.New("http://proxy.example.org:13381"),
				"caCertificate":    property.New(googleBrokerTestCertificate(t)),
				"existingCaSecret": property.New("example-ca"),
				"clusterRanges":    stringArray("10.12.0.0/16"),
			}))
			type mountedFile struct{ input, setting, version string }
			files := []mountedFile{
				{"candidateProfilesSecretVersion", "BROKER_CANDIDATE_PROFILES_FILE", "projects/fixture-policy/secrets/next-profiles/versions/5"},
				{"candidateSettingsSecretVersion", "BROKER_CANDIDATE_POLICY_SETTINGS_FILE", "projects/fixture-policy/secrets/next-settings/versions/9"},
			}
			const requestSetting = "BROKER_POLICY_ACTIVATION_FILE"
			if stage == "publish" {
				files = append(files, mountedFile{"requestSecretVersion", requestSetting, "projects/fixture-policy/secrets/activation-receipt/versions/12"})
			}
			activation := make(map[string]property.Value)
			for _, file := range files {
				activation[file.input] = property.New(file.version).WithDependencies([]resource.URN{upstream})
			}
			inputs["policyActivation"] = property.New(property.NewMap(activation))
			m, _, err := constructGoogleBroker(t, inputs)
			require.NoError(t, err)

			env := googleBrokerPlainEnvironment(t, m)
			require.NotEmpty(t, env["BROKER_CANDIDATE_PROFILES_FILE"], "the broker must mount a candidate beside its active file")
			template := googleBrokerPodTemplate(t, m)
			pod := template["spec"].(map[string]any)
			activeMount := activationTestMount(t, pod, path.Dir(env["BROKER_PROFILES_FILE"]))
			activeVolume := activationTestVolume(t, pod, activeMount["name"])
			profiles := m.Named(t, "kubernetes:core/v1:ConfigMap", "sample-broker-airlock-profiles")
			require.Equal(t, profiles.Inputs["metadata"].ObjectValue()["name"].StringValue(), activeVolume["configMap"].(map[string]any)["name"])
			profileKey := resource.PropertyKey(path.Base(env["BROKER_PROFILES_FILE"]))
			require.Equal(t, oldProfiles, profiles.Inputs["data"].ObjectValue()[profileKey].StringValue())
			if stage == "prepare" {
				require.NotContains(t, env, requestSetting)
			}

			class := m.One(t, "kubernetes:secrets-store.csi.x-k8s.io/v1:SecretProviderClass")
			className := class.Inputs["metadata"].ObjectValue()["name"].StringValue()
			parameters := class.Inputs["spec"].ObjectValue()["parameters"].ObjectValue()
			var selections []struct {
				Version string `yaml:"resourceName"`
				Path    string `yaml:"path"`
			}
			require.NoError(t, yaml.Unmarshal([]byte(parameters["secrets"].StringValue()), &selections))
			require.Len(t, selections, len(files))
			require.Contains(t, class.RPC.GetPropertyDependencies()["spec"].GetUrns(), string(upstream))

			annotations := template["metadata"].(map[string]any)["annotations"].(map[string]any)
			var mountedVersions []string
			for _, value := range annotations {
				if version, ok := value.(string); ok && strings.HasPrefix(version, "projects/fixture-policy/secrets/") {
					mountedVersions = append(mountedVersions, version)
				}
			}
			require.Len(t, mountedVersions, len(files), "changing any numbered input must roll the pods")
			for _, file := range files {
				mount := activationTestMount(t, pod, path.Dir(env[file.setting]))
				require.Equal(t, true, mount["readOnly"])
				volume := activationTestVolume(t, pod, mount["name"])
				csi := volume["csi"].(map[string]any)
				require.Equal(t, className, csi["volumeAttributes"].(map[string]any)["secretProviderClass"])
				require.Contains(t, selections, struct {
					Version string `yaml:"resourceName"`
					Path    string `yaml:"path"`
				}{file.version, path.Base(env[file.setting])})
				require.Contains(t, mountedVersions, file.version)
			}
			var grantedSecrets, wantGrants []string
			for _, registration := range m.Registrations() {
				if registration.Type == "gcp:secretmanager/secretIamMember:SecretIamMember" {
					require.Equal(t, "roles/secretmanager.secretAccessor", registration.Inputs["role"].StringValue())
					require.Contains(t, registration.RPC.GetPropertyDependencies()["secretId"].GetUrns(), string(upstream))
					grantedSecrets = append(grantedSecrets, registration.Inputs["secretId"].StringValue())
				}
			}
			for _, file := range files {
				secret, _, found := strings.Cut(file.version, "/versions/")
				require.True(t, found)
				wantGrants = append(wantGrants, secret)
			}
			require.ElementsMatch(t, wantGrants, grantedSecrets)
		})
	}
}

func TestGoogleSecretsBrokerPolicyActivationRejectsLatest(t *testing.T) {
	inputs := googleBrokerInputs()
	inputs["policyActivation"] = property.New(property.NewMap(map[string]property.Value{
		"candidateProfilesSecretVersion": property.New("projects/fixture-policy/secrets/next-profiles/versions/latest"),
	}))
	m, _, err := constructGoogleBroker(t, inputs)
	require.ErrorContains(t, err, "policyActivation.candidateProfilesSecretVersion")
	require.Empty(t, m.Types())
}

func TestGoogleSecretsBrokerPromotesPolicyWithoutAirlock(t *testing.T) {
	inputs := googleBrokerInputs()
	const promoted = `{"generation":5,"profiles":[]}`
	inputs["profiles"] = property.New(promoted).WithDependencies([]resource.URN{upstream})
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	env := googleBrokerPlainEnvironment(t, m)
	require.NotEmpty(t, env["BROKER_PROFILES_FILE"], "a workload-only broker must be able to serve the committed generation without a candidate")
	require.NotContains(t, env, "BROKER_AIRLOCK_PROXY_URL")
	require.NotContains(t, env, "BROKER_CANDIDATE_PROFILES_FILE")
	pod := googleBrokerPodTemplate(t, m)["spec"].(map[string]any)
	mount := activationTestMount(t, pod, path.Dir(env["BROKER_PROFILES_FILE"]))
	volume := activationTestVolume(t, pod, mount["name"])
	profiles := m.Named(t, "kubernetes:core/v1:ConfigMap", "sample-broker-airlock-profiles")
	require.Equal(t, profiles.Inputs["metadata"].ObjectValue()["name"].StringValue(), volume["configMap"].(map[string]any)["name"])
	configKey := resource.PropertyKey(path.Base(env["BROKER_PROFILES_FILE"]))
	require.Equal(t, promoted, profiles.Inputs["data"].ObjectValue()[configKey].StringValue())
	require.Contains(t, profiles.RPC.GetPropertyDependencies()["data"].GetUrns(), string(upstream))
}

func TestGoogleSecretsBrokerKeepsProcessLocksAcrossContainerRestarts(t *testing.T) {
	inputs := googleBrokerInputs()
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	env := googleBrokerPlainEnvironment(t, m)
	dir := env["BROKER_PROCESS_LOCK_DIR"]
	require.True(t, path.IsAbs(dir), "the broker must have a private lock directory even without a candidate")
	require.NotContains(t, env, "BROKER_POLICY_ACTIVATION_FILE")
	pod := googleBrokerPodTemplate(t, m)["spec"].(map[string]any)
	mount := activationTestMount(t, pod, dir)
	require.NotEqual(t, true, mount["readOnly"])
	volume := activationTestVolume(t, pod, mount["name"])
	require.Contains(t, volume, "emptyDir", "the same pod must keep the files across container restarts")
	containers := append(pod["containers"].([]any)[1:], pod["initContainers"].([]any)...)
	for _, raw := range containers {
		mounts, _ := raw.(map[string]any)["volumeMounts"].([]any)
		for _, other := range mounts {
			require.NotEqual(t, mount["name"], other.(map[string]any)["name"], "only the broker may write lock files")
		}
	}
}

func TestGoogleSecretsBrokerAllowsItsProcessesToRetire(t *testing.T) {
	var spare [2]float64
	for i, scenario := range []struct {
		name     string
		withNATS bool
	}{
		{"ordinary", false},
		{"nats", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			inputs := googleBrokerInputs()
			if scenario.withNATS {
				inputs["nats"] = property.New(property.NewMap(map[string]property.Value{
					"urls":              stringArray("nats://fixture-hub.example.org:4222"),
					"seedVersion":       property.New("projects/fixture-policy/secrets/nats-user/versions/1"),
					"issuerSeedVersion": property.New("projects/fixture-policy/secrets/nats-issuer/versions/2"),
					"xkeySeedVersion":   property.New("projects/fixture-policy/secrets/nats-curve/versions/3"),
				}))
				inputs["settings"] = property.New(property.NewMap(map[string]property.Value{
					"nats": property.New(property.NewMap(map[string]property.Value{
						"legionProjects": stringArray("TEST"), "listenerMachineIds": stringArray("fixture-listener"),
					})),
				}))
			}
			m, _, err := constructGoogleBroker(t, inputs)
			require.NoError(t, err)
			env := googleBrokerPlainEnvironment(t, m)
			require.Equal(t, scenario.withNATS, env["BROKER_NATS_URLS"] != "")
			drain, err := strconv.Atoi(env["BROKER_DRAIN_SECONDS"])
			require.NoError(t, err)
			pod := googleBrokerPodTemplate(t, m)["spec"].(map[string]any)
			broker := pod["containers"].([]any)[0].(map[string]any)
			lifecycle := broker["lifecycle"].(map[string]any)
			preStop := lifecycle["preStop"].(map[string]any)["sleep"].(map[string]any)["seconds"].(float64)
			require.Positive(t, preStop)
			runtime := brokerstop.For(time.Duration(drain)*time.Second, scenario.withNATS).Total().Seconds()
			grace := pod["terminationGracePeriodSeconds"].(float64)
			t.Logf("Pod grace %gs, preStop %gs, broker budget %gs", grace, preStop, runtime)
			require.Greater(t, grace-preStop, runtime, "the preStop pause must leave room for the runtime and platform margin")
			require.Equal(t, brokerstop.DefaultDrainSeconds, drain)
			spare[i] = grace - preStop - runtime
		})
	}
	require.Equal(t, spare[0], spare[1], "only callout shutdown may change the pod grace")
}

func activationTestMount(t *testing.T, pod map[string]any, directory string) map[string]any {
	t.Helper()
	broker := pod["containers"].([]any)[0].(map[string]any)
	for _, raw := range broker["volumeMounts"].([]any) {
		mount := raw.(map[string]any)
		if mount["mountPath"] == directory {
			return mount
		}
	}
	t.Fatalf("the broker has no volume mounted at %s", directory)
	return nil
}

func activationTestVolume(t *testing.T, pod map[string]any, name any) map[string]any {
	t.Helper()
	for _, raw := range pod["volumes"].([]any) {
		volume := raw.(map[string]any)
		if volume["name"] == name {
			return volume
		}
	}
	t.Fatalf("the pod does not declare a volume named %v", name)
	return nil
}
