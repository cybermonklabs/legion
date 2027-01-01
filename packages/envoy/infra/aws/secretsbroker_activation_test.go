package aws_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/brokerstop"
	"github.com/sjawhar/envoy/internal/cipher/config"
)

func TestSecretsBrokerStagesCandidateSignInAndAirlock(t *testing.T) {
	const prefix = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/"
	const activeVersion = "00000000-0000-4000-8000-000000000001"
	const nextVersion = "00000000-0000-4000-8000-000000000002"
	const credential = "synthetic-browser-oauth-client-secret"
	const clientID = "fixture-client"
	ref := func(arn, version string) property.Value {
		return brokerObject(map[string]property.Value{"secretArn": fromUpstream(arn), "versionId": fromUpstream(version)})
	}
	type payload struct{ arn, version, setting, body string }
	profiles := payload{prefix + "profiles-AbCdEf", nextVersion, "BROKER_CANDIDATE_PROFILES_FILE", `{"generation":2,"profiles":[]}`}
	settings := payload{arn: prefix + "settings-AbCdEf", version: "00000000-0000-4000-8000-000000000003", setting: "BROKER_CANDIDATE_POLICY_SETTINGS_FILE"}
	signIn := payload{prefix + "oauth-AbCdEf", "00000000-0000-4000-8000-000000000004", "BROKER_SIGNIN_CLIENT_SECRET_FILE", credential}
	cert := payload{prefix + "candidate-cert-AbCdEf", "00000000-0000-4000-8000-000000000005", "BROKER_CANDIDATE_AIRLOCK_CA_CERT_FILE", "candidate certificate fixture"}
	key := payload{prefix + "candidate-key-AbCdEf", "00000000-0000-4000-8000-000000000006", "BROKER_CANDIDATE_AIRLOCK_CA_KEY_FILE", "candidate key fixture"}
	activeProfiles := payload{profiles.arn, activeVersion, "BROKER_PROFILES_FILE", `{"generation":1,"profiles":[]}`}
	airlock := brokerAirlockTestSettings()
	activeCert := payload{airlock["caCertificateSecretArn"].AsString(), "current", "BROKER_AIRLOCK_CA_CERT_FILE", "active certificate fixture"}
	activeKey := payload{airlock["caKeySecretArn"].AsString(), "current", "BROKER_AIRLOCK_CA_KEY_FILE", "active key fixture"}
	candidateSignIn := map[string]property.Value{
		"issuer": property.New("https://accounts.google.com"), "clientId": property.New(clientID), "domain": property.New("example.org"),
		"secretVersion": ref(signIn.arn, signIn.version),
	}
	candidateCA := map[string]property.Value{
		"certificateSecretVersion": ref(cert.arn, cert.version), "keySecretVersion": ref(key.arn, key.version),
	}
	activation := map[string]property.Value{
		"candidateProfiles": ref(profiles.arn, profiles.version), "candidateSettings": ref(settings.arn, settings.version),
		"candidateSignIn": brokerObject(candidateSignIn), "candidateAirlockCa": brokerObject(candidateCA),
	}
	inputs := map[string]property.Value{
		"profilesSecretArn": fromUpstream(activeProfiles.arn), "profilesSecretVersionId": fromUpstream(activeVersion),
		"airlock": brokerObject(airlock), "policyActivation": brokerObject(activation),
	}
	m, _, err := constructBroker(t, inputs, false)
	require.NoError(t, err)
	const taskName, brokerName, initName = "agent-secrets-broker-task", "agent-secrets-broker", "agent-secrets-broker-files"
	children := brokerConstructChildren(t, m)
	broker := renderedContainerOf(t, children, taskName, brokerName)
	init := renderedContainerOf(t, children, taskName, initName)
	appEnv, initEnv := broker.env(), init.env()
	require.Equal(t, "off", appEnv["BROKER_SIGNIN"])
	require.NotContains(t, appEnv, "BROKER_POLICY_ACTIVATION_FILE")
	require.Empty(t, broker.Secrets)
	require.Empty(t, init.Secrets)

	candidateSettings := make(map[string]string)
	for _, name := range config.PolicySettings() {
		candidateSettings[name] = appEnv[name]
	}
	candidateSettings["BROKER_SIGNIN"] = ""
	settingsJSON, err := json.Marshal(candidateSettings)
	require.NoError(t, err)
	settings.body = string(settingsJSON)

	dir := t.TempDir()
	vault, mount, locks := filepath.Join(dir, "vault"), filepath.Join(dir, "mount"), filepath.Join(dir, "locks")
	for _, subdir := range []string{vault, mount, locks} {
		require.NoError(t, os.Mkdir(subdir, 0700))
	}
	filesDir := initEnv["BROKER_FILES_DIR"]
	require.NotEmpty(t, filesDir)
	volumeFor := func(name string, readOnly bool) string {
		t.Helper()
		for _, container := range containerDefinitions(t, children, taskName) {
			if container["name"] != name {
				continue
			}
			for _, raw := range container["mountPoints"].([]any) {
				point := raw.(map[string]any)
				if point["containerPath"] == filesDir {
					require.Equal(t, readOnly, point["readOnly"])
					return point["sourceVolume"].(string)
				}
			}
		}
		t.Fatalf("%s has no mount at %s", name, filesDir)
		return ""
	}
	require.Equal(t, volumeFor(brokerName, true), volumeFor(initName, false))
	policy := children["agent-secrets-broker-task-read-files"].Inputs["policy"].StringValue()
	seen := map[string]bool{}
	for _, file := range []payload{activeProfiles, profiles, settings, signIn, cert, key, activeCert, activeKey} {
		require.Equal(t, filesDir, filepath.Dir(appEnv[file.setting]), file.setting)
		require.False(t, seen[appEnv[file.setting]], "the files must not overwrite each other")
		seen[appEnv[file.setting]] = true
		appEnv[file.setting] = filepath.Join(mount, filepath.Base(appEnv[file.setting]))
		require.NoError(t, os.WriteFile(filepath.Join(vault, filepath.Base(file.arn)+"."+file.version), []byte(file.body+"\n"), 0600))
		requireEventStoreGrant(t, policy, "secretsmanager:GetSecretValue", file.arn, true)
		requireEventStoreGrant(t, policy, "secretsmanager:PutSecretValue", file.arn, false)
	}
	requireEventStoreGrant(t, policy, "secretsmanager:GetSecretValue", prefix+"unrelated-AbCdEf", false)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "aws"), []byte(`#!/bin/sh
set -eu
[ "$1 $2 $3" = 'secretsmanager get-secret-value --secret-id' ]
name=${4##*/}
shift 4
version=current
case "$1" in --version-id=*) version=${1#*=}; shift ;; esac
[ "$*" = '--query SecretString --output text' ]
cat "$TEST_VAULT/$name.$version"
`), 0700))
	initEnv["TEST_VAULT"], initEnv["PATH"] = vault, dir+":/usr/bin:/bin"
	initEnv["BROKER_FILES_DIR"], initEnv["BROKER_PROCESS_LOCK_DIR"] = mount, locks
	initEnv["BROKER_FILES_GID"] = strconv.Itoa(os.Getgid())
	run := func() ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), init.EntryPoint[0], append(slices.Clone(init.EntryPoint[1:]), init.Command...)...)
		for name, value := range initEnv {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		return cmd.CombinedOutput()
	}
	out, err := run()
	require.NoError(t, err, "%s", out)
	for _, file := range []payload{cert, key, activeCert, activeKey} {
		body, err := os.ReadFile(appEnv[file.setting])
		require.NoError(t, err)
		require.Equal(t, file.body+"\n", string(body))
	}
	body, err := os.ReadFile(appEnv[settings.setting])
	require.NoError(t, err)
	var mountedSettings map[string]string
	require.NoError(t, json.Unmarshal(body, &mountedSettings))
	appEnv["BROKER_DATABASE_URL"] = "postgres://fixture:fixture@127.0.0.1:5432/fixture?sslmode=disable"
	active, candidate, err := config.LoadGenerations(func(name string) string { return appEnv[name] }, mountedSettings)
	require.NoError(t, err)
	require.NotNil(t, candidate)
	require.True(t, active.PolicyConfiguration.SignInOff)
	require.Empty(t, active.SignIn.ClientSecret)
	require.False(t, candidate.PolicyConfiguration.SignInOff)
	require.Equal(t, clientID, candidate.SignIn.ClientID)
	require.Equal(t, credential, candidate.SignIn.ClientSecret)
	require.Equal(t, appEnv[activeProfiles.setting], active.ProfilesFile)
	require.Equal(t, appEnv[profiles.setting], candidate.ProfilesFile)
	require.Equal(t, appEnv[activeCert.setting], active.AirlockCACertFile)
	require.Equal(t, appEnv[activeKey.setting], active.AirlockCAKeyFile)
	require.Equal(t, appEnv[cert.setting], candidate.AirlockCACertFile)
	require.Equal(t, appEnv[key.setting], candidate.AirlockCAKeyFile)

	for _, file := range []payload{signIn, cert, key} {
		t.Run("unavailable "+file.setting, func(t *testing.T) {
			secret := filepath.Join(vault, filepath.Base(file.arn)+"."+file.version)
			current := filepath.Join(vault, filepath.Base(file.arn)+".current")
			require.NoError(t, os.WriteFile(current, []byte("a different current version\n"), 0600))
			require.NoError(t, os.Remove(secret))
			out, err := run()
			require.Error(t, err)
			require.Contains(t, string(out), filepath.Base(appEnv[file.setting]))
			require.NoError(t, os.WriteFile(secret, []byte(file.body+"\n"), 0600))
		})
	}
}

func TestSecretsBrokerRejectsInvalidCandidateInputs(t *testing.T) {
	const arn = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"
	const version = "00000000-0000-4000-8000-000000000002"
	ref := func(arn, version string) property.Value {
		return brokerObject(map[string]property.Value{"secretArn": property.New(arn), "versionId": property.New(version)})
	}
	for _, tc := range []struct {
		name, want string
		change     func(input, activation, signIn, authority map[string]property.Value)
	}{
		{"candidate sign-in without settings", "policyActivation.candidateSettings", func(_, a, _, _ map[string]property.Value) {
			delete(a, "candidateSettings")
		}},
		{"candidate sign-in beside active sign-in", "policyActivation.candidateSignIn", func(input, _, _, _ map[string]property.Value) {
			input["signInClientId"], input["signInDomain"], input["signInClientSecretArn"] = property.New("active-client"), property.New("example.org"), property.New(arn)
		}},
		{"candidate sign-in with a version alias", "policyActivation.candidateSignIn.secretVersion.versionId", func(_, _, s, _ map[string]property.Value) {
			s["secretVersion"] = ref(arn, "AWSCURRENT")
		}},
		{"candidate Airlock without Airlock", "policyActivation.candidateAirlockCa", func(input, _, _, _ map[string]property.Value) {
			delete(input, "airlock")
		}},
		{"candidate Airlock with a wildcard ARN", "policyActivation.candidateAirlockCa.keySecretVersion.secretArn", func(_, _, _, c map[string]property.Value) {
			c["keySecretVersion"] = ref("arn:aws:secretsmanager:us-west-2:*:secret:example/key-AbCdEf", version)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := map[string]property.Value{
				"profilesSecretArn": property.New(arn), "profilesSecretVersionId": property.New(version),
				"airlock": brokerObject(brokerAirlockTestSettings()),
			}
			signIn := map[string]property.Value{
				"issuer": property.New("https://accounts.google.com"), "clientId": property.New("candidate"),
				"domain": property.New("example.org"), "secretVersion": ref(arn, version),
			}
			authority := map[string]property.Value{"certificateSecretVersion": ref(arn, version), "keySecretVersion": ref(arn, version)}
			activation := map[string]property.Value{"candidateProfiles": ref(arn, version), "candidateSettings": ref(arn, version)}
			tc.change(input, activation, signIn, authority)
			activation["candidateSignIn"], activation["candidateAirlockCa"] = brokerObject(signIn), brokerObject(authority)
			input["policyActivation"] = brokerObject(activation)
			m, _, err := constructBroker(t, input, false)
			require.ErrorContains(t, err, tc.want)
			require.Empty(t, m.Registrations())
		})
	}
}

func TestSecretsBrokerFargateStopTimeoutCoversRuntime(t *testing.T) {
	var spare [2]float64
	for i, scenario := range []struct {
		name     string
		withNATS bool
	}{
		{"ordinary", false},
		{"nats", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			inputs := map[string]property.Value{}
			if scenario.withNATS {
				const prefix = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/"
				inputs["nats"] = brokerObject(map[string]property.Value{
					"urls":          brokerStrings("nats://fixture-hub.example.org:4222"),
					"seedSecretArn": property.New(prefix + "user-AbCdEf"), "issuerSeedSecretArn": property.New(prefix + "issuer-AbCdEf"),
					"xkeySeedSecretArn": property.New(prefix + "curve-AbCdEf"),
					"legionProjects":    brokerStrings("WORK"), "listenerMachineIds": brokerStrings("fixture-listener"),
				})
			}
			m, _, err := constructBroker(t, inputs, false)
			require.NoError(t, err)
			children := brokerConstructChildren(t, m)
			const taskName, brokerName = "agent-secrets-broker-task", "agent-secrets-broker"
			env := renderedContainerOf(t, children, taskName, brokerName).env()
			require.Equal(t, scenario.withNATS, env["BROKER_NATS_URLS"] != "")
			drain, err := strconv.Atoi(env["BROKER_DRAIN_SECONDS"])
			require.NoError(t, err)
			require.Equal(t, brokerstop.DefaultDrainSeconds, drain)
			required := brokerstop.For(time.Duration(drain)*time.Second, scenario.withNATS).Total().Seconds()
			for _, c := range containerDefinitions(t, children, taskName) {
				if c["name"] != brokerName {
					continue
				}
				stop := c["stopTimeout"].(float64)
				t.Logf("Fargate stop timeout %gs, broker budget %gs", stop, required)
				require.Greater(t, stop, required, "the platform deadline must leave time past the runtime deadline")
				require.LessOrEqual(t, stop, 120.0, "Fargate refuses a stopTimeout above 120 seconds")
				spare[i] = stop - required
				return
			}
			t.Fatal("the task has no broker container")
		})
	}
	require.Equal(t, spare[0], spare[1], "only callout shutdown may change the stop timeout")
}
