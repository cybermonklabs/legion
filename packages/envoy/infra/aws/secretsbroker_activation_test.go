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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/brokerstop"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
)

func TestSecretsBrokerStagesCandidateSignInAndAirlock(t *testing.T) {
	const prefix = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/"
	const activeVersion = "00000000-0000-4000-8000-000000000001"
	const nextVersion = "00000000-0000-4000-8000-000000000002"
	const credential = "synthetic-browser-oauth-client-secret"
	const clientID = "fixture-client"
	const deviceAudience = "fixture-device-client"
	const machineAudience = "fixture-machine-client"
	const machineAccount = "fixture-device@example-project.iam.gserviceaccount.com"
	const machineService = "fixture-device"
	const sessionSeconds = 1739
	workspaceDomains := []string{"staff.example.org", "research.example.org"}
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
		"secretVersion":    ref(signIn.arn, signIn.version),
		"deviceAudience":   property.New(deviceAudience),
		"workspaceDomains": brokerStrings(workspaceDomains...),
		"sessionSeconds":   property.New(float64(sessionSeconds)),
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
		"googleOidcAudience": property.New(machineAudience),
		"googleVmServices": property.New(property.NewArray([]property.Value{
			brokerObject(map[string]property.Value{"service": property.New(machineService), "account": property.New(machineAccount)}),
		})),
		"apiAccounts": brokerObject(map[string]property.Value{"listener": property.New("google:fixture-listener@example-project.iam.gserviceaccount.com")}),
	}
	m, _, err := constructBroker(t, inputs, false)
	require.NoError(t, err)
	const taskName, brokerName, initName = "agent-secrets-broker-task", "agent-secrets-broker", "agent-secrets-broker-files"
	children := brokerConstructChildren(t, m)
	broker := renderedContainerOf(t, children, taskName, brokerName)
	init := renderedContainerOf(t, children, taskName, initName)
	appEnv, initEnv := broker.env(), init.env()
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
[ "$1 $2" = 'secretsmanager get-secret-value' ]
shift 2
name= version=current query= output=
while [ "$#" -gt 0 ]; do
	case "$1" in
		--*=*) option=${1%%=*}; value=${1#*=}; shift ;;
		--*) option=$1; value=$2; shift 2 ;;
		*) exit 2 ;;
	esac
	case "$option" in
		--secret-id) name=${value##*/} ;;
		--version-id) version=$value ;;
		--query) query=$value ;;
		--output) output=$value ;;
		*) exit 2 ;;
	esac
done
if [ -z "$name" ] || [ "$query" != SecretString ] || [ "$output" != text ]; then exit 2; fi
cat "$TEST_VAULT/$name.$version"
`), 0700))
	run := func(initializer renderedContainer, destination string) ([]byte, error) {
		env := initializer.env()
		env["TEST_VAULT"], env["PATH"] = vault, dir+":/usr/bin:/bin"
		env["BROKER_FILES_DIR"], env["BROKER_PROCESS_LOCK_DIR"] = destination, locks
		env["BROKER_FILES_GID"] = strconv.Itoa(os.Getgid())
		cmd := exec.CommandContext(t.Context(), initializer.EntryPoint[0], append(slices.Clone(initializer.EntryPoint[1:]), initializer.Command...)...)
		for name, value := range env {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		return cmd.CombinedOutput()
	}
	out, err := run(init, mount)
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
	require.Empty(t, active.PolicyActivationFile)
	require.Empty(t, active.SignIn.ClientSecret)
	require.False(t, candidate.PolicyConfiguration.SignInOff)
	require.Equal(t, clientID, candidate.SignIn.ClientID)
	require.Equal(t, credential, candidate.SignIn.ClientSecret)
	requireSignInSettings := func(t *testing.T, cfg config.Config) {
		t.Helper()
		machines, ok := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
		require.True(t, ok)
		assert.Equal(t, machineAudience, machines.Audience)
		assert.Equal(t, deviceAudience, machines.PersonAudience)
		assert.Equal(t, map[string]string{machineAccount: machineService}, machines.ServicesByAccount)
		assert.Equal(t, workspaceDomains, cfg.SignInWorkspaceDomains)
		assert.Equal(t, sessionSeconds*time.Second, cfg.SignIn.SessionLifetime)
	}
	t.Run("candidate sign-in settings", func(t *testing.T) { requireSignInSettings(t, *candidate) })
	require.Empty(t, active.SignInWorkspaceDomains)
	require.Zero(t, active.SignIn.SessionLifetime)
	activeMachines, _ := boot.ConfigOf[google.Config](active.Identity, google.Kind)
	require.Empty(t, activeMachines.PersonAudience)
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
			out, err := run(init, mount)
			require.Error(t, err)
			require.Contains(t, string(out), filepath.Base(appEnv[file.setting]))
			require.NoError(t, os.WriteFile(secret, []byte(file.body+"\n"), 0600))
		})
	}

	t.Run("promoted credentials", func(t *testing.T) {
		current := filepath.Join(vault, filepath.Base(signIn.arn)+".current")
		require.NoError(t, os.WriteFile(current, []byte("a different current version\n"), 0600))
		promotedCert := payload{prefix + "promoted-cert-AbCdEf", "current", activeCert.setting, cert.body}
		promotedKey := payload{prefix + "promoted-key-AbCdEf", "current", activeKey.setting, key.body}
		for _, file := range []payload{promotedCert, promotedKey} {
			require.NoError(t, os.WriteFile(filepath.Join(vault, filepath.Base(file.arn)+"."+file.version), []byte(file.body+"\n"), 0600))
		}
		airlock["caCertificateSecretArn"] = fromUpstream(promotedCert.arn)
		airlock["caKeySecretArn"] = fromUpstream(promotedKey.arn)
		promoted := map[string]property.Value{
			"profilesSecretArn":           fromUpstream(profiles.arn),
			"profilesSecretVersionId":     fromUpstream(profiles.version),
			"signInIssuer":                candidateSignIn["issuer"],
			"signInClientId":              candidateSignIn["clientId"],
			"signInDomain":                candidateSignIn["domain"],
			"signInDeviceAudience":        candidateSignIn["deviceAudience"],
			"signInWorkspaceDomains":      candidateSignIn["workspaceDomains"],
			"signInSessionSeconds":        candidateSignIn["sessionSeconds"],
			"signInClientSecretArn":       fromUpstream(signIn.arn),
			"signInClientSecretVersionId": fromUpstream(signIn.version),
			"airlock":                     brokerObject(airlock),
			"googleOidcAudience":          inputs["googleOidcAudience"],
			"googleVmServices":            inputs["googleVmServices"],
			"apiAccounts":                 inputs["apiAccounts"],
		}
		m, response, err := constructBroker(t, promoted, false)
		require.NoError(t, err)
		require.Equal(t, promotedCert.arn, response.State.Get("airlockCaCertificateSecretArn").AsString())
		children := brokerConstructChildren(t, m)
		application := renderedContainerOf(t, children, taskName, brokerName)
		require.Empty(t, application.Secrets, "a pinned sign-in credential comes from the initializer")
		initializer := renderedContainerOf(t, children, taskName, initName)
		promotedFiles := initializer.env()["BROKER_FILES_DIR"]
		destination := t.TempDir()
		out, err := run(initializer, destination)
		require.NoError(t, err, "%s", out)
		env := application.env()
		env["BROKER_DATABASE_URL"] = appEnv["BROKER_DATABASE_URL"]
		for _, file := range []payload{signIn, promotedCert, promotedKey, activeProfiles} {
			require.Equal(t, promotedFiles, filepath.Dir(env[file.setting]), file.setting)
			env[file.setting] = filepath.Join(destination, filepath.Base(env[file.setting]))
		}
		configured, staged, err := config.LoadGenerations(func(name string) string { return env[name] }, nil)
		require.NoError(t, err)
		require.Nil(t, staged)
		require.False(t, configured.PolicyConfiguration.SignInOff)
		require.Equal(t, clientID, configured.SignIn.ClientID)
		require.Equal(t, credential, configured.SignIn.ClientSecret)
		requireSignInSettings(t, configured)
		_, stagedDigest, err := candidate.PolicyConfiguration.Descriptor()
		require.NoError(t, err)
		_, promotedDigest, err := configured.PolicyConfiguration.Descriptor()
		require.NoError(t, err)
		require.Equal(t, stagedDigest, promotedDigest)
		require.Equal(t, candidate.AccessDigest, configured.AccessDigest)
		for _, file := range []payload{promotedCert, promotedKey} {
			body, err := os.ReadFile(env[file.setting])
			require.NoError(t, err)
			require.Equal(t, file.body+"\n", string(body))
		}
	})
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
