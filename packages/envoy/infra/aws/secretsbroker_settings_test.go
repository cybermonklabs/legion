package aws_test

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/cipher/brokerstop"
	"github.com/sjawhar/envoy/internal/cipher/config"
)

func brokerObject(fields map[string]property.Value) property.Value {
	return property.New(property.NewMap(fields))
}

func brokerStrings(values ...string) property.Value {
	list := make([]property.Value, len(values))
	for i, s := range values {
		list[i] = property.New(s)
	}
	return property.New(property.NewArray(list))
}

func TestSecretsBrokerRefusesInvalidPlainSettingsBeforeRegistering(t *testing.T) {
	const pod = "system:serviceaccount:work:worker"
	const registrar = "system:serviceaccount:work:launcher"
	for _, tc := range []struct {
		name, field string
		bad, good   property.Value
	}{
		{"machine login URL", "machineLoginUrl", property.New("not-a-url"), property.New("https://dispatch.example/credentials/machine")},
		{"pod registration audience overlaps the API audience", "podRegistrationAudience", property.New("agent-secrets"), property.New("register-work-pod")},
		{"wildcard partition", "profilesSecretArn", property.New("arn:aws-*:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"), property.New("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf")},
		{"wildcard region", "profilesSecretArn", property.New("arn:aws:secretsmanager:*:123456789012:secret:example/profiles-AbCdEf"), property.New("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf")},
		{"wildcard account", "profilesSecretArn", property.New("arn:aws:secretsmanager:us-west-2:*:secret:example/profiles-AbCdEf"), property.New("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf")},
		{"unknown partition", "profilesSecretArn", property.New("arn:aws-other:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"), property.New("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf")},
		{"partition does not own region", "profilesSecretArn", property.New("arn:aws:secretsmanager:cn-north-1:123456789012:secret:example/profiles-AbCdEf"), property.New("arn:aws-cn:secretsmanager:cn-north-1:123456789012:secret:example/profiles-AbCdEf")},
		{"nondecimal account", "profilesSecretArn", property.New("arn:aws:secretsmanager:us-west-2:account:secret:example/profiles-AbCdEf"), property.New("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf")},
		{"issuer name", "apiAccounts", brokerObject(map[string]property.Value{"listener": property.New(pod + "=missing")}), brokerObject(map[string]property.Value{"listener": property.New(pod + "=primary")})},
		{"pod registrar", "podRegistrars", property.New(property.NewArray([]property.Value{
			brokerObject(map[string]property.Value{"registrar": property.New("not-a-pod-account"), "pod": property.New(pod)}),
		})), property.New(property.NewArray([]property.Value{
			brokerObject(map[string]property.Value{"registrar": property.New(registrar), "pod": property.New(pod)}),
		}))},
		{"enroller must have a service login", "serviceEnrollers", property.New(property.NewArray([]property.Value{
			brokerObject(map[string]property.Value{"enroller": property.New("other"), "service": property.New("worker")}),
		})), property.New(property.NewArray([]property.Value{
			brokerObject(map[string]property.Value{"enroller": property.New("launcher"), "service": property.New("worker")}),
		}))},
		{"machine role", "awsMachineRoles", property.New(property.NewArray([]property.Value{
			brokerObject(map[string]property.Value{"service": property.New("worker"), "roleArn": property.New("arn:aws:iam::123456789012:role/work/*")}),
		})), property.New(property.NewArray([]property.Value{
			brokerObject(map[string]property.Value{"service": property.New("worker"), "roleArn": property.New("arn:aws:iam::123456789012:role/work/worker")}),
		}))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := inputs(t, *certificateBrokerArgs(), fromUpstream)
			in["eksOidcIssuerUrl"] = property.New("primary=https://eks.example/issuer")
			in["awsOidcIssuer"] = unknownFromUpstream("")
			in["awsOidcAudience"] = property.New("broker-aws")
			in["podRegistrationAudience"] = property.New("register-work-pod")
			in["services"] = brokerObject(map[string]property.Value{"worker": property.New(pod)})
			in["serviceLogins"] = brokerObject(map[string]property.Value{registrar: property.New("launcher")})
			construct := func(value property.Value) (*pulumitest.Mocks, error) {
				in[tc.field] = value
				m := newBrokerConstructMocks(t)
				_, err := pulumitest.Construct(t, m, secretsBrokerType, "agent-secrets", in, true,
					map[tokens.Package]provider.ProviderReference{
						"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
						"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
					})
				return m, err
			}
			bad, err := construct(tc.bad)
			require.Error(t, err)
			require.Empty(t, bad.Registrations(), "invalid plain settings must fail before registration")
			good, err := construct(tc.good)
			require.NoError(t, err)
			require.True(t, brokerConstructChildren(t, good)["agent-secrets-broker-task"].Inputs["containerDefinitions"].ContainsUnknowns(),
				"the control must register a task whose inputs still depend on an unknown issuer")
		})
	}
}

func TestSecretsBrokerFileGrantKeepsExactAWSARNSyntax(t *testing.T) {
	const suffix = ":123456789012:secret:example/ca+name_=@.pem-AbCdEf"
	for _, arn := range []string{
		"arn:aws:secretsmanager:us-west-2" + suffix,
		"arn:aws-cn:secretsmanager:cn-north-1" + suffix,
		"arn:aws-us-gov:secretsmanager:us-gov-west-1" + suffix,
		"arn:aws-eusc:secretsmanager:eusc-de-east-1" + suffix,
		"arn:aws-iso:secretsmanager:us-iso-east-1" + suffix,
		"arn:aws-iso-b:secretsmanager:us-isob-east-1" + suffix,
		"arn:aws-iso-e:secretsmanager:eu-isoe-west-1" + suffix,
		"arn:aws-iso-f:secretsmanager:us-isof-south-1" + suffix,
	} {
		t.Run(arn, func(t *testing.T) {
			m, _, err := constructBroker(t, map[string]property.Value{"profilesSecretArn": fromUpstream(arn)}, false)
			require.NoError(t, err)
			children := brokerConstructChildren(t, m)
			policy := children["agent-secrets-broker-task-read-files"]
			require.NotNil(t, policy.RPC)
			requireEventStoreGrant(t, policy.Inputs["policy"].StringValue(), "secretsmanager:GetSecretValue", arn, true)
			requireEventStoreGrant(t, policy.Inputs["policy"].StringValue(), "secretsmanager:GetSecretValue",
				strings.Replace(arn, "123456789012", "123456789013", 1), false)
		})
	}
	m, _, err := constructBroker(t, map[string]property.Value{
		"profilesSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:*:secret:example/profiles-AbCdEf"),
	}, false)
	require.Error(t, err)
	for _, registration := range m.Registrations() {
		require.NotEqual(t, "agent-secrets-broker-task-read-files", registration.Name)
	}
}

func TestSecretsBrokerStagesPinnedCandidateWithoutAnActivationRequest(t *testing.T) {
	const profiles = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"
	m, _, err := constructBroker(t, map[string]property.Value{
		"profilesSecretArn":       fromUpstream(profiles),
		"profilesSecretVersionId": fromUpstream("00000000-0000-4000-8000-000000000001"),
		"policyActivation": brokerObject(map[string]property.Value{
			"candidateProfiles": brokerObject(map[string]property.Value{
				"secretArn": fromUpstream(profiles),
				"versionId": fromUpstream("00000000-0000-4000-8000-000000000002"),
			}),
		}),
	}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	broker := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker")
	env := broker.env()
	require.Equal(t, "/run/broker-files/profiles.json", env["BROKER_PROFILES_FILE"])
	require.True(t, filepath.IsAbs(env["BROKER_CANDIDATE_PROFILES_FILE"]), "the candidate needs its own mounted file")
	require.NotEqual(t, env["BROKER_PROFILES_FILE"], env["BROKER_CANDIDATE_PROFILES_FILE"])
	require.NotContains(t, env, "BROKER_POLICY_ACTIVATION_FILE")
	policy := children["agent-secrets-broker-task-read-files"].Inputs["policy"].StringValue()
	var grant struct {
		Statement []struct{ Resource []string }
	}
	require.NoError(t, json.Unmarshal([]byte(policy), &grant))
	require.Len(t, grant.Statement, 1)
	require.Equal(t, []string{profiles}, grant.Statement[0].Resource,
		"two pinned versions of one secret need only the existing resource grant")
}

func TestSecretsBrokerKeepsPreviousPolicyFilesReadableForRollback(t *testing.T) {
	const (
		active   = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/active-AbCdEf"
		previous = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/request-AbCdEf"
		key      = "arn:aws:kms:us-west-2:123456789012:key/01234567-89ab-cdef-0123-456789abcdef"
	)
	m, _, err := constructBroker(t, map[string]property.Value{
		"profilesSecretArn":        fromUpstream(active),
		"profilesSecretVersionId":  fromUpstream("00000000-0000-4000-8000-000000000001"),
		"rollbackPolicySecretArns": property.New([]property.Value{fromUpstream(previous)}),
		"fileKmsKeyArns":           property.New([]property.Value{fromUpstream(key)}),
	}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	broker := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker")
	require.NotContains(t, broker.env(), "BROKER_POLICY_ACTIVATION_FILE")
	init := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker-files")
	for _, value := range init.env() {
		require.NotEqual(t, previous, value, "only the previous task reads its former request")
	}
	require.JSONEq(t, `{"Version":"2012-10-17","Statement":[
		{"Effect":"Allow","Action":["secretsmanager:GetSecretValue"],"Resource":["`+active+`","`+previous+`"]},
		{"Effect":"Allow","Action":"kms:Decrypt","Resource":["`+key+`"],"Condition":{"StringEquals":{
			"kms:ViaService":"secretsmanager.us-west-2.amazonaws.com",
			"kms:EncryptionContext:SecretARN":["`+active+`","`+previous+`"]
		}}}
	]}`, children["agent-secrets-broker-task-read-files"].Inputs["policy"].StringValue())
}

func TestSecretsBrokerRendersAProcessLockForEveryTask(t *testing.T) {
	const (
		taskName   = "agent-secrets-broker-task"
		brokerName = "agent-secrets-broker"
		initName   = "agent-secrets-broker-files"
		profiles   = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"
	)
	for _, tc := range []struct {
		name   string
		inputs map[string]property.Value
	}{
		{name: "no profiles"},
		{name: "unpinned profiles", inputs: map[string]property.Value{"profilesSecretArn": fromUpstream(profiles)}},
		{name: "pinned profiles", inputs: map[string]property.Value{
			"profilesSecretArn":       fromUpstream(profiles),
			"profilesSecretVersionId": fromUpstream("00000000-0000-4000-8000-000000000001"),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, err := constructBroker(t, tc.inputs, true)
			require.NoError(t, err)
			children := brokerConstructChildren(t, m)
			broker := renderedContainerOf(t, children, taskName, brokerName)
			init := renderedContainerOf(t, children, taskName, initName)
			processDir := broker.env()["BROKER_PROCESS_LOCK_DIR"]
			require.True(t, filepath.IsAbs(processDir), "the broker must have a task-local lock directory")
			require.Equal(t, processDir, init.env()["BROKER_PROCESS_LOCK_DIR"])
			user, group, ok := strings.Cut(broker.User, ":")
			require.True(t, ok, "the broker must run in the group that the initializer assigns")
			require.NotEmpty(t, user)
			require.NotContains(t, []string{"0", "root"}, user)
			require.NotEmpty(t, group)
			require.Equal(t, init.env()["BROKER_FILES_GID"], group)

			definitions := make(map[string]map[string]any)
			for _, c := range containerDefinitions(t, children, taskName) {
				definitions[c["name"].(string)] = c
			}
			lockVolume := func(name string) string {
				mounts, ok := definitions[name]["mountPoints"].([]any)
				require.True(t, ok, "container %s must mount the lock directory", name)
				for _, raw := range mounts {
					mount := raw.(map[string]any)
					if mount["containerPath"] == processDir {
						require.NotEqual(t, true, mount["readOnly"])
						return mount["sourceVolume"].(string)
					}
				}
				t.Fatalf("container %s does not mount %s", name, processDir)
				return ""
			}
			volume := lockVolume(brokerName)
			require.NotEmpty(t, volume)
			require.Equal(t, volume, lockVolume(initName), "the two containers must share the task's lock files")
			require.Contains(t, inputsOf(t, children, taskName)["volumes"], map[string]any{"name": volume})
			restart, ok := definitions[brokerName]["restartPolicy"].(map[string]any)
			require.True(t, ok && restart["enabled"] == true, "the broker must be able to restart in the same task")
			require.Contains(t, definitions[brokerName]["dependsOn"], map[string]any{"containerName": initName, "condition": "SUCCESS"})
		})
	}
}

func TestSecretsBrokerInitializesTheLockWithoutProfileFiles(t *testing.T) {
	m, _, err := constructBroker(t, nil, false)
	require.NoError(t, err)
	init := renderedContainerOf(t, brokerConstructChildren(t, m), "agent-secrets-broker-task", "agent-secrets-broker-files")
	env := init.env()
	require.NotContains(t, env, "BROKER_FILES_DIR")
	require.Equal(t, "10000", env["BROKER_FILES_GID"])

	dir := t.TempDir()
	process := filepath.Join(dir, "process")
	require.NoError(t, os.Mkdir(process, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "aws"), []byte("#!/bin/sh\nexit 81\n"), 0700))
	peer := filepath.Join(process, "peer")
	require.NoError(t, os.WriteFile(peer, nil, 0600))
	before, err := os.Stat(peer)
	require.NoError(t, err)
	env["PATH"] = dir + ":/usr/bin:/bin"
	env["BROKER_FILES_GID"] = strconv.Itoa(os.Getgid())
	env["BROKER_PROCESS_LOCK_DIR"] = process
	cmd := exec.CommandContext(t.Context(), init.EntryPoint[0], append(slices.Clone(init.EntryPoint[1:]), init.Command...)...)
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	info, err := os.Stat(process)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0770), info.Mode().Perm())
	after, err := os.Stat(peer)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after), "initialization preserves the previous process's lock file")
}

func TestSecretsBrokerRunsVersionedPolicyFileInit(t *testing.T) {
	const (
		prefix           = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/"
		profilesARN      = prefix + "profiles-AbCdEf"
		settingsARN      = prefix + "settings-AbCdEf"
		requestARN       = prefix + "request-AbCdEf"
		activeVersion    = "00000000-0000-4000-8000-000000000001"
		candidateVersion = "00000000-0000-4000-8000-000000000002"
		settingsVersion  = "00000000-0000-4000-8000-000000000003"
		requestVersion   = "00000000-0000-4000-8000-000000000004"
		wrongVersion     = "00000000-0000-4000-8000-000000000005"
		taskName         = "agent-secrets-broker-task"
		brokerName       = "agent-secrets-broker"
		initName         = "agent-secrets-broker-files"
	)
	ref := func(arn, version string) property.Value {
		return brokerObject(map[string]property.Value{"secretArn": fromUpstream(arn), "versionId": fromUpstream(version)})
	}
	m, _, err := constructBroker(t, map[string]property.Value{
		"profilesSecretArn":       fromUpstream(profilesARN),
		"profilesSecretVersionId": fromUpstream(activeVersion),
		"policyActivation": brokerObject(map[string]property.Value{
			"candidateProfiles": ref(profilesARN, candidateVersion),
			"candidateSettings": ref(settingsARN, settingsVersion),
			"request":           ref(requestARN, requestVersion),
		}),
	}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	broker := renderedContainerOf(t, children, taskName, brokerName)
	init := renderedContainerOf(t, children, taskName, initName)
	require.Equal(t, "envoy:10000", broker.User)
	require.Empty(t, init.Secrets)
	require.Empty(t, broker.Secrets)
	policy := children["agent-secrets-broker-task-read-files"].Inputs["policy"].StringValue()
	for _, arn := range []string{profilesARN, settingsARN, requestARN} {
		requireEventStoreGrant(t, policy, "secretsmanager:GetSecretValue", arn, true)
		requireEventStoreGrant(t, policy, "secretsmanager:PutSecretValue", arn, false)
	}
	requireEventStoreGrant(t, policy, "secretsmanager:GetSecretValue", prefix+"unrelated-AbCdEf", false)

	appEnv, initEnv := broker.env(), init.env()
	const filesDir, processDir = "/run/broker-files", "/run/broker-process"
	require.Equal(t, processDir, appEnv["BROKER_PROCESS_LOCK_DIR"])
	require.Equal(t, processDir, initEnv["BROKER_PROCESS_LOCK_DIR"])
	require.Contains(t, inputsOf(t, children, taskName)["volumes"], map[string]any{"name": "broker-process"})
	for _, container := range containerDefinitions(t, children, taskName) {
		switch container["name"] {
		case brokerName, initName:
			require.Contains(t, container["mountPoints"], map[string]any{
				"containerPath": filesDir, "sourceVolume": "broker-files", "readOnly": container["name"] == brokerName,
			})
			require.Contains(t, container["mountPoints"], map[string]any{
				"containerPath": processDir, "sourceVolume": "broker-process", "readOnly": false,
			})
		}
		if container["name"] == brokerName {
			require.Contains(t, container["dependsOn"], map[string]any{"containerName": initName, "condition": "SUCCESS"})
			require.Equal(t, map[string]any{"enabled": true, "restartAttemptPeriod": float64(60)}, container["restartPolicy"])
			drain, err := strconv.Atoi(appEnv["BROKER_DRAIN_SECONDS"])
			require.NoError(t, err)
			require.GreaterOrEqual(t, time.Duration(container["stopTimeout"].(float64))*time.Second, brokerstop.For(time.Duration(drain)*time.Second, false).Total())
		} else {
			require.NotContains(t, container, "restartPolicy")
		}
	}

	dir := t.TempDir()
	vault, files, process := filepath.Join(dir, "vault"), filepath.Join(dir, "files"), filepath.Join(dir, "process")
	for _, directory := range []string{vault, files, process} {
		require.NoError(t, os.Mkdir(directory, 0700))
	}
	payloads := []struct {
		secret, version, setting, file, body string
	}{
		{"profiles", activeVersion, "BROKER_PROFILES_FILE", "profiles.json", "{\"generation\":1,\"profiles\":[]}\n\n"},
		{"profiles", candidateVersion, "BROKER_CANDIDATE_PROFILES_FILE", "candidate-profiles.json", "{\"generation\":2,\"profiles\":[]}\n"},
		{"settings", settingsVersion, "BROKER_CANDIDATE_POLICY_SETTINGS_FILE", "candidate-policy-settings.json", "{}"},
		{"request", requestVersion, "BROKER_POLICY_ACTIVATION_FILE", "policy-activation.json", "{\"activate\":2}\n"},
	}
	for _, p := range payloads {
		require.Equal(t, filepath.Join(filesDir, p.file), appEnv[p.setting])
		require.NoError(t, os.WriteFile(filepath.Join(vault, p.secret+"."+p.version), []byte(p.body), 0600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "aws"), []byte(`#!/bin/sh
set -eu
[ "$# $1 $2 $3" = '9 secretsmanager get-secret-value --secret-id' ]
case "$4" in
    "$TEST_PROFILES_ARN") name=profiles ;;
    "$TEST_SETTINGS_ARN") name=settings ;;
    "$TEST_REQUEST_ARN") name=request ;;
    *) exit 81 ;;
esac
case "$5" in
    --version-id=*) version=${5#*=} ;;
    *) exit 82 ;;
esac
[ "$6 $7 $8 $9" = '--query SecretString --output text' ]
cat "$TEST_VAULT/$name.$version"
printf '\n'
`), 0700))
	initEnv["TEST_PROFILES_ARN"], initEnv["TEST_SETTINGS_ARN"], initEnv["TEST_REQUEST_ARN"] = profilesARN, settingsARN, requestARN
	initEnv["TEST_VAULT"], initEnv["PATH"] = vault, dir+":"+os.Getenv("PATH")
	initEnv["BROKER_FILES_DIR"], initEnv["BROKER_PROCESS_LOCK_DIR"] = files, process
	initEnv["BROKER_FILES_GID"] = strconv.Itoa(os.Getgid())
	var candidateVersionInput string
	for name, value := range initEnv {
		if value == candidateVersion {
			candidateVersionInput = name
		}
	}
	require.NotEmpty(t, candidateVersionInput)
	run := func() ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), init.EntryPoint[0], append(slices.Clone(init.EntryPoint[1:]), init.Command...)...)
		for k, v := range initEnv {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		return cmd.CombinedOutput()
	}
	initEnv[candidateVersionInput] = wrongVersion
	out, err := run()
	require.Error(t, err)
	require.Contains(t, string(out), "could not read the pinned version for candidate-profiles.json")
	require.NotContains(t, string(out), wrongVersion)
	written, err := os.ReadDir(files)
	require.NoError(t, err)
	require.Len(t, written, 1, "a failed read leaves neither a candidate nor a temporary file")
	require.Equal(t, "profiles.json", written[0].Name())

	initEnv[candidateVersionInput] = candidateVersion
	out, err = run()
	require.NoError(t, err, "%s", out)
	require.Empty(t, out)
	for _, p := range payloads {
		file := filepath.Join(files, p.file)
		body, err := os.ReadFile(file)
		require.NoError(t, err)
		require.Equal(t, p.body+"\n", string(body), p.setting)
		info, err := os.Stat(file)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0440), info.Mode().Perm())
	}
	info, err := os.Stat(process)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0770), info.Mode().Perm())
}

func TestSecretsBrokerPinnedLauncherExportsTheFullTaskARN(t *testing.T) {
	const taskName, brokerName = "agent-secrets-broker-task", "agent-secrets-broker"
	const taskARN = "arn:aws:ecs:us-west-2:123456789012:task/trial/0123456789abcdef0123456789abcdef"
	pinned, _, err := constructBroker(t, map[string]property.Value{
		"profilesSecretArn":       fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"),
		"profilesSecretVersionId": fromUpstream("00000000-0000-4000-8000-000000000001"),
	}, true)
	require.NoError(t, err)
	broker := renderedContainerOf(t, brokerConstructChildren(t, pinned), taskName, brokerName)
	require.Equal(t, "envoy:10000", broker.User)
	for _, setting := range []string{"BROKER_CANDIDATE_PROFILES_FILE", "BROKER_CANDIDATE_POLICY_SETTINGS_FILE", "BROKER_POLICY_ACTIVATION_FILE"} {
		require.NotContains(t, broker.env(), setting)
	}
	require.Len(t, broker.Command, 1)
	dir := t.TempDir()
	for name, body := range map[string]string{
		"envoy-infra": `#!/bin/sh
[ "$# $1" = "1 ecs-task-arn" ] || exit 81
[ -n "$TEST_TASK_ARN" ] || exit 82
printf '%s\n' "$TEST_TASK_ARN"
`,
		"broker": "#!/bin/sh\nprintf '%s\\n' \"$HOSTNAME\"\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0700))
	}
	program := strings.Replace(broker.Command[0], "/usr/local/bin/envoy-broker", `"$TEST_BROKER"`, 1)
	run := func(value string) ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), broker.EntryPoint[0], append(slices.Clone(broker.EntryPoint[1:]), program)...)
		cmd.Env = []string{
			"PATH=" + dir + ":" + os.Getenv("PATH"), "HOSTNAME=ecs-default-hostname",
			"TEST_TASK_ARN=" + value, "TEST_BROKER=" + filepath.Join(dir, "broker"),
		}
		return cmd.CombinedOutput()
	}
	out, err := run("")
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	require.Equal(t, 82, exit.ExitCode())
	require.Empty(t, out)
	out, err = run(taskARN)
	require.NoError(t, err, "%s", out)
	require.Equal(t, taskARN+"\n", string(out))
}

func TestSecretsBrokerUnpinnedLauncherKeepsOldImagesAndRequiresSupportedMetadata(t *testing.T) {
	const taskName, brokerName = "agent-secrets-broker-task", "agent-secrets-broker"
	const taskARN = "arn:aws:ecs:us-west-2:123456789012:task/trial/0123456789abcdef0123456789abcdef"
	m, _, err := constructBroker(t, map[string]property.Value{
		"profilesSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"),
	}, true)
	require.NoError(t, err)
	broker := renderedContainerOf(t, brokerConstructChildren(t, m), taskName, brokerName)
	require.Len(t, broker.Command, 1)
	program := strings.Replace(broker.Command[0], "/usr/local/bin/envoy-broker", `"$TEST_BROKER"`, 1)
	const supported = `#!/bin/sh
case "$*" in
    "ecs-task-arn --help") printf '%s\n' checked > "$TEST_HELP";;
    "ecs-task-arn")
        [ -s "$TEST_HELP" ] || exit 81
        [ -n "$TEST_TASK_ARN" ] || exit 1
        printf '%s\n' "$TEST_TASK_ARN";;
    *) exit 82;;
esac
`
	for _, tc := range []struct {
		name, helper, taskARN, want string
		exit                        int
	}{
		{name: "supported metadata", helper: supported, taskARN: taskARN, want: taskARN},
		{name: "metadata failure", helper: supported, exit: 1},
		{name: "older operator", helper: "#!/bin/sh\nexit 2\n", want: "ecs-default-hostname"},
		{name: "no operator", want: "ecs-default-hostname"},
		{name: "operator probe fails", helper: "#!/bin/sh\nexit 1\n", exit: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.helper != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "envoy-infra"), []byte(tc.helper), 0700))
			}
			app := filepath.Join(dir, "broker")
			require.NoError(t, os.WriteFile(app, []byte("#!/bin/sh\nprintf '%s\\n' \"$HOSTNAME\"\n"), 0700))
			cmd := exec.CommandContext(t.Context(), broker.EntryPoint[0], append(slices.Clone(broker.EntryPoint[1:]), program)...)
			cmd.Env = []string{
				"PATH=" + dir, "HOSTNAME=ecs-default-hostname", "TEST_HELP=" + filepath.Join(dir, "help"),
				"TEST_TASK_ARN=" + tc.taskARN, "TEST_BROKER=" + app,
			}
			out, err := cmd.Output()
			if tc.exit != 0 {
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit)
				require.Equal(t, tc.exit, exit.ExitCode())
				require.Empty(t, out)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want+"\n", string(out))
		})
	}
}

func TestSecretsBrokerRefusesIncompleteOrInvalidPolicySecretReferences(t *testing.T) {
	const (
		arn     = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"
		version = "00000000-0000-4000-8000-000000000001"
		private = "fixture-private-value"
	)
	candidate := func(arn, version property.Value) property.Value {
		return brokerObject(map[string]property.Value{
			"candidateProfiles": brokerObject(map[string]property.Value{"secretArn": arn, "versionId": version}),
		})
	}
	for _, tc := range []struct {
		name, field string
		overrides   map[string]property.Value
		resolved    bool
	}{
		{"stage without active version", "profilesSecretVersionId", map[string]property.Value{
			"profilesSecretArn": property.New(arn), "policyActivation": candidate(property.New(arn), property.New(version)),
		}, false},
		{"active version without ARN", "profilesSecretArn", map[string]property.Value{
			"profilesSecretVersionId": property.New(version),
		}, false},
		{"malformed active version", "profilesSecretVersionId", map[string]property.Value{
			"profilesSecretArn": property.New(arn), "profilesSecretVersionId": property.New(private),
		}, false},
		{"file URI in active version", "profilesSecretVersionId", map[string]property.Value{
			"profilesSecretArn": property.New(arn), "profilesSecretVersionId": property.New("file:///tmp/test-fixture/" + private),
		}, false},
		{"malformed candidate ARN", "policyActivation.candidateProfiles.secretArn", map[string]property.Value{
			"profilesSecretArn": property.New(arn), "profilesSecretVersionId": property.New(version),
			"policyActivation": candidate(fromUpstream(private), property.New(version)),
		}, true},
		{"empty candidate version", "policyActivation.candidateProfiles.versionId", map[string]property.Value{
			"profilesSecretArn": property.New(arn), "profilesSecretVersionId": property.New(version),
			"policyActivation": candidate(property.New(arn), fromUpstream("")),
		}, true},
		{"wildcard rollback ARN", "rollbackPolicySecretArns", map[string]property.Value{
			"profilesSecretArn":        property.New(arn),
			"profilesSecretVersionId":  property.New(version),
			"rollbackPolicySecretArns": property.New([]property.Value{fromUpstream(arn + "*")}),
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, err := constructBroker(t, tc.overrides, false)
			require.ErrorContains(t, err, tc.field)
			require.NotContains(t, err.Error(), private)
			if !tc.resolved {
				require.Empty(t, m.Registrations())
			}
			for _, r := range m.Registrations() {
				require.NotContains(t, []string{"agent-secrets-broker-task-read-files", "agent-secrets-broker-task"}, r.Name)
			}
		})
	}
}

func loadRenderedBroker(env map[string]string) (config.Config, error) {
	return config.Load(func(name string) string {
		if name == "BROKER_DATABASE_URL" {
			return "postgres://example@127.0.0.1/example?sslmode=disable"
		}
		return env[name]
	})
}

func TestSecretsBrokerRendersAccountsAndExchangeForCipherd(t *testing.T) {
	m, _, err := constructBroker(t, map[string]property.Value{
		"eksOidcIssuerUrl":   fromUpstream("https://eks.example.com/issuer"),
		"googleOidcAudience": property.New("broker-google"),
		"apiAccounts": brokerObject(map[string]property.Value{
			"dispatch": property.New("system:serviceaccount:system:dispatch"),
		}),
		"apiAccountBindings": property.New(property.NewArray([]property.Value{
			brokerObject(map[string]property.Value{
				"caller": property.New("listener"), "account": property.New("system:serviceaccount:system:listener"),
			}),
			brokerObject(map[string]property.Value{
				"caller": property.New("listener"), "account": property.New("google:listener@example-project.iam.gserviceaccount.com"),
			}),
		})),
		"exchange": brokerObject(map[string]property.Value{
			"audience": property.New("dispatch-trade"),
			"accounts": property.New(property.NewArray([]property.Value{
				brokerObject(map[string]property.Value{
					"account": property.New("system:serviceaccount:work:worker"), "project": property.New("WORK"), "person": property.New("ada@example.com"),
				}),
			})),
		}),
		"services":      brokerObject(map[string]property.Value{"worker": property.New("system:serviceaccount:work:worker")}),
		"serviceLogins": brokerObject(map[string]property.Value{"system:serviceaccount:system:launcher": property.New("launcher")}),
		"podRegistrars": property.New(property.NewArray([]property.Value{
			brokerObject(map[string]property.Value{
				"registrar": property.New("system:serviceaccount:system:launcher"), "pod": property.New("system:serviceaccount:work:worker"),
			}),
		})),
		"podRegistrationAudience": property.New("register-work-pod"),
		"serviceEnrollers": property.New(property.NewArray([]property.Value{
			brokerObject(map[string]property.Value{"enroller": property.New("launcher"), "service": property.New("worker")}),
		})),
		"dispatchSignIn":  property.New(true),
		"machineLoginUrl": property.New("https://dispatch.example.com/credentials/machine"),
	}, false)
	require.NoError(t, err)
	broker := renderedContainerOf(t, brokerConstructChildren(t, m), "agent-secrets-broker-task", "agent-secrets-broker")
	env := broker.env()
	require.ElementsMatch(t, []string{
		"dispatch=system:serviceaccount:system:dispatch",
		"listener=system:serviceaccount:system:listener",
		"listener=google:listener@example-project.iam.gserviceaccount.com",
	}, strings.Fields(env["BROKER_API_ACCOUNTS"]))
	for name, want := range map[string]string{
		"BROKER_EXCHANGE_K8S_AUDIENCE":     "dispatch-trade",
		"BROKER_EXCHANGE_ACCOUNTS":         "system:serviceaccount:work:worker=WORK=ada@example.com",
		"BROKER_POD_REGISTRARS":            "system:serviceaccount:system:launcher=system:serviceaccount:work:worker",
		"BROKER_POD_REGISTRATION_AUDIENCE": "register-work-pod",
		"BROKER_SERVICE_ENROLLERS":         "launcher=worker",
		"BROKER_DISPATCH_SIGNIN":           "on",
	} {
		require.Equal(t, want, env[name], name)
	}
	loaded, err := loadRenderedBroker(env)
	require.NoError(t, err)
	require.Len(t, loaded.APIAccounts, 3)
}

func TestSecretsBrokerValidatesCallerAndKeepsAWSAndGoogleVerificationSeparate(t *testing.T) {
	t.Run("unknown caller", func(t *testing.T) {
		m, _, err := constructBroker(t, map[string]property.Value{
			"eksOidcIssuerUrl": fromUpstream("https://eks.example.com/issuer"),
			"apiAccounts":      brokerObject(map[string]property.Value{"listner": property.New("system:serviceaccount:system:listener")}),
		}, false)
		require.Error(t, err)
		require.Empty(t, m.Registrations())
	})
	t.Run("named issuer suffix", func(t *testing.T) {
		m, _, err := constructBroker(t, map[string]property.Value{
			"eksOidcIssuerUrl": fromUpstream("old=https://eks.example.com/original,new=https://eks.example.com/replacement"),
			"apiAccounts":      brokerObject(map[string]property.Value{"listener": property.New("system:serviceaccount:system:listener=new")}),
		}, false)
		require.NoError(t, err)
		env := renderedContainerOf(t, brokerConstructChildren(t, m), "agent-secrets-broker-task", "agent-secrets-broker").env()
		loaded, err := loadRenderedBroker(env)
		require.NoError(t, err)
		require.Len(t, loaded.APIAccounts, 1)
		for _, caller := range loaded.APIAccounts {
			require.Equal(t, []string{"new"}, caller.Issuers)
		}
	})
	t.Run("account issuer is separate", func(t *testing.T) {
		m, _, err := constructBroker(t, map[string]property.Value{
			"awsOidcIssuer":   fromUpstream("https://oidc.example.com/123456789012"),
			"awsOidcAudience": property.New("aws-broker-api"),
			"apiAccountBindings": property.New(property.NewArray([]property.Value{
				brokerObject(map[string]property.Value{
					"caller": property.New("listener"), "account": property.New("arn:aws:iam::123456789012:role/agents/workloads/listener"),
				}),
			})),
		}, false)
		require.NoError(t, err)
		env := renderedContainerOf(t, brokerConstructChildren(t, m), "agent-secrets-broker-task", "agent-secrets-broker").env()
		require.Equal(t, "https://oidc.example.com/123456789012", env["BROKER_AWS_OIDC_ISSUER"])
		require.Equal(t, "aws-broker-api", env["BROKER_AWS_OIDC_AUDIENCE"])
		require.Equal(t, "listener=arn:aws:iam::123456789012:role/agents/workloads/listener", env["BROKER_API_ACCOUNTS"])
		require.NotContains(t, env, "BROKER_K8S_OIDC_ISSUER")
		require.NotContains(t, env, "BROKER_GOOGLE_OIDC_AUDIENCE")
	})
}

func TestSecretsBrokerUsesSeparateOutgoingAudienceBoundTokenFiles(t *testing.T) {
	m, _, err := constructBroker(t, map[string]property.Value{
		"projectAccessUrl":      fromUpstream("https://dispatch.example.com"),
		"projectAccessAudience": property.New("dispatch-project-check"),
		"envoyUrl":              fromUpstream("https://listener.example.com"),
		"envoyAudience":         property.New("listener-notices"),
	}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	env := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker").env()
	require.Equal(t, "https://dispatch.example.com", env["BROKER_PROJECT_ACCESS_URL"])
	require.Equal(t, "https://listener.example.com", env["BROKER_ENVOY_URL"])
	require.NotEmpty(t, env["BROKER_PROJECT_ACCESS_TOKEN_FILE"])
	require.NotEmpty(t, env["BROKER_ENVOY_ACCOUNT_TOKEN_FILE"])
	require.NotEqual(t, env["BROKER_PROJECT_ACCESS_TOKEN_FILE"], env["BROKER_ENVOY_ACCOUNT_TOKEN_FILE"])
	require.NotContains(t, env, "BROKER_AWS_OIDC_ISSUER")
	byName := map[string]map[string]any{}
	for _, container := range containerDefinitions(t, children, "agent-secrets-broker-task") {
		byName[container["name"].(string)] = container
	}
	app := byName["agent-secrets-broker"]
	for _, flight := range []struct{ setting, audience string }{
		{"BROKER_PROJECT_ACCESS_TOKEN_FILE", "dispatch-project-check"},
		{"BROKER_ENVOY_ACCOUNT_TOKEN_FILE", "listener-notices"},
	} {
		file := env[flight.setting]
		var volume string
		for _, entry := range app["mountPoints"].([]any) {
			mount := entry.(map[string]any)
			if mount["containerPath"] == filepath.Dir(file) {
				require.Equal(t, true, mount["readOnly"])
				volume = mount["sourceVolume"].(string)
			}
		}
		require.NotEmpty(t, volume)
		writer := byName[volume]
		requireRoleTokenWriter(t, app, writer, file, flight.audience)
		require.Contains(t, writer["mountPoints"], map[string]any{
			"containerPath": filepath.Dir(file), "sourceVolume": volume, "readOnly": false,
		})
	}
	rejected, _, err := constructBroker(t, map[string]property.Value{"projectAccessUrl": property.New("https://dispatch.example.com")}, false)
	require.Error(t, err)
	require.Empty(t, rejected.Registrations())
	task := children["agent-secrets-broker-task"]
	taskRole := rolePoliciesForTask(t, children, task, "taskRoleArn")
	execution := rolePoliciesForTask(t, children, task, "executionRoleArn")
	const mint = "sts:GetWebIdentityToken"
	for _, audience := range []string{"dispatch-project-check", "listener-notices", "unlisted"} {
		request := map[string][]string{
			"sts:IdentityTokenAudience": {audience},
			"sts:DurationSeconds":       {"300"},
			"sts:SigningAlgorithm":      {"RS256"},
			"sts:SubjectMode":           {"AWSIdentity"},
		}
		require.Equal(t, audience != "unlisted", taskRole.allows(t, mint, "*", request), audience)
		assert.False(t, execution.allows(t, mint, "*", request), "execution role mint for %s at 300 seconds", audience)
		request["sts:DurationSeconds"] = []string{"3600"}
		assert.Equal(t, audience != "unlisted", taskRole.allows(t, mint, "*", request), "full-hour mint for %s", audience)
		assert.False(t, execution.allows(t, mint, "*", request), "execution role mint for %s at 3600 seconds", audience)
		request["sts:DurationSeconds"] = []string{"3601"}
		assert.False(t, taskRole.allows(t, mint, "*", request), "mint past one hour for %s", audience)
	}
}

func TestSecretsBrokerReportsAbsentExpiredAndRenewedRoleTokens(t *testing.T) {
	m, _, err := constructBroker(t, map[string]property.Value{
		"projectAccessUrl":      property.New("https://dispatch.example.com"),
		"projectAccessAudience": property.New("dispatch-project-check"),
		"envoyUrl":              property.New("https://listener.example.com"),
		"envoyAudience":         property.New("listener-notices"),
		"environment":           property.New(`fixture "production"`),
		"metricNamespace":       property.New("fixture/broker"),
	}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	app := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker").env()
	monitor := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-role-token-monitor")
	require.Len(t, monitor.Command, 4)
	require.ElementsMatch(t, []string{app["BROKER_PROJECT_ACCESS_TOKEN_FILE"], app["BROKER_ENVOY_ACCOUNT_TOKEN_FILE"]}, monitor.Command[2:])

	dir := t.TempDir()
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	reference := filepath.Join(dir, "reference")
	require.NoError(t, os.WriteFile(reference, nil, 0600))
	stamp := time.Date(2010, time.January, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(reference, stamp, stamp))
	for name, program := range map[string]string{
		"envoy-infra": `#!/bin/sh
[ "$# $1 $2 $3" = "4 aws-role-token --check --file" ] || exit 82
[ -s "$4" ] && [ "$4" -nt "$REFERENCE" ]
`,
		"sleep": `#!/bin/sh
set -eu
case "$(cat "$PHASE")" in
    0)
        printf 'first-private-fixture' > "$FIRST"
        printf 'second-private-fixture' > "$SECOND"
        touch -t 203001010000 "$FIRST" "$SECOND"
        printf '1' > "$PHASE" ;;
    1)
        touch -t 200001010000 "$SECOND"
        printf '2' > "$PHASE" ;;
    2)
        touch -t 203001010000 "$SECOND"
        printf '3' > "$PHASE" ;;
    3) exit 42 ;;
esac
`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(program), 0700))
	}
	phase := filepath.Join(dir, "phase")
	require.NoError(t, os.WriteFile(phase, []byte("0"), 0600))
	monitor.Command[2], monitor.Command[3] = first, second
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, monitor.EntryPoint[0], append(slices.Clone(monitor.EntryPoint[1:]), monitor.Command...)...)
	env := monitor.env()
	env["PATH"], env["PHASE"], env["REFERENCE"] = dir+":"+os.Getenv("PATH"), phase, reference
	env["FIRST"], env["SECOND"] = first, second
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	require.Equal(t, 42, exit.ExitCode(), "%s", output)
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	require.Len(t, lines, 4)
	for i, want := range []float64{0, 1, 0, 1} {
		var sample map[string]any
		require.NoError(t, json.Unmarshal([]byte(lines[i]), &sample))
		require.Equal(t, want, sample["RoleTokenFresh"], "sample %d", i)
		require.Equal(t, `fixture "production"`, sample["Environment"])
		require.NotContains(t, lines[i], "private-fixture")
	}
}

func TestSecretsBrokerRunsCalloutWithFileOnlySeeds(t *testing.T) {
	nats := map[string]property.Value{
		"urls":                brokerStrings("nats://hub.example.com:4222"),
		"seedSecretArn":       fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/user-AbCdEf"),
		"issuerSeedSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/issuer-AbCdEf"),
		"xkeySeedSecretArn":   fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/curve-AbCdEf"),
		"k8sAudience":         property.New("nats-login"),
		"services":            brokerStrings("listener/listener-fixture/*=system:serviceaccount:work:listener"),
		"legionProjects":      brokerStrings("WORK"),
		"listenerMachineIds":  brokerStrings("listener-fixture"),
		"programRecords":      property.New(brokerProgramRecords),
	}
	settings := map[string]property.Value{"eksOidcIssuerUrl": fromUpstream("https://eks.example.com/issuer"), "nats": brokerObject(nats)}
	m, _, err := constructBroker(t, settings, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	broker := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker")
	env := broker.env()
	for name, want := range map[string]string{
		"BROKER_NATS_URLS": "nats://hub.example.com:4222", "BROKER_NATS_K8S_AUDIENCE": "nats-login",
		"BROKER_NATS_SERVICES": "listener/listener-fixture/*=system:serviceaccount:work:listener", "BROKER_NATS_LEGION_PROJECTS": "WORK",
		"BROKER_NATS_LISTENER_MACHINE_IDS": `json=["listener-fixture"]`,
	} {
		require.Equal(t, want, env[name], name)
	}
	files := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker-files")
	require.Empty(t, files.Secrets, "AWS writes the seeds to files without injecting them into any environment")
	require.Empty(t, broker.Secrets)
	for _, name := range []string{"BROKER_NATS_SEED_FILE", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_XKEY_SEED_FILE"} {
		require.True(t, filepath.IsAbs(env[name]))
		require.NotContains(t, env[name], "AbCdEf")
	}
	testBrokerSeedFiles(t, files, env)
	for _, row := range []struct {
		input, says string
		wrong       property.Value
	}{
		{"listenerMachineIds", "listener machine IDs", brokerStrings()},
		{"programRecords", "nats.programRecords", property.New(`["everyone"]`)},
	} {
		refused := maps.Clone(nats)
		refused[row.input] = row.wrong
		settings["nats"] = brokerObject(refused)
		rejected, _, err := constructBroker(t, settings, false)
		require.ErrorContains(t, err, row.says)
		require.Empty(t, rejected.Registrations())
	}
	delete(nats, "programRecords")
	settings["nats"] = brokerObject(nats)
	m, _, err = constructBroker(t, settings, false)
	require.NoError(t, err)
	broker = renderedContainerOf(t, brokerConstructChildren(t, m), "agent-secrets-broker-task", "agent-secrets-broker")
	require.NotContains(t, broker.env(), "BROKER_NATS_PROGRAM_RECORDS_FILE")
}

const brokerProgramRecords = `{"dispatch":{"follow":["notifications.it's > \"all\""]}}`

func testBrokerSeedFiles(t *testing.T, files renderedContainer, broker map[string]string) {
	t.Helper()
	dir := t.TempDir()
	vault := filepath.Join(dir, "vault")
	mount := filepath.Join(dir, "mount")
	locks := filepath.Join(dir, "locks")
	require.NoError(t, os.Mkdir(vault, 0700))
	require.NoError(t, os.Mkdir(mount, 0700))
	require.NoError(t, os.Mkdir(locks, 0700))
	for _, seed := range []struct {
		secret, setting string
		key             func() (nkeys.KeyPair, error)
	}{
		{"user", "BROKER_NATS_SEED_FILE", nkeys.CreateUser},
		{"issuer", "BROKER_NATS_ISSUER_SEED_FILE", nkeys.CreateAccount},
		{"curve", "BROKER_NATS_XKEY_SEED_FILE", nkeys.CreateCurveKeys},
	} {
		pair, err := seed.key()
		require.NoError(t, err)
		value, err := pair.Seed()
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(vault, seed.secret), value, 0600))
		broker[seed.setting] = filepath.Join(mount, filepath.Base(broker[seed.setting]))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "aws"), []byte(`#!/bin/sh
set -eu
[ "$1 $2 $3" = 'secretsmanager get-secret-value --secret-id' ]
case "$4" in
    *:secret:example/user-AbCdEf) name=user ;;
    *:secret:example/issuer-AbCdEf) name=issuer ;;
    *:secret:example/curve-AbCdEf) name=curve ;;
    *) exit 81 ;;
esac
shift 4
[ "$*" = '--query SecretString --output text' ]
cat "$BROKER_TEST_VAULT/$name"
`), 0700))
	env := files.env()
	require.Equal(t, broker["BROKER_PROCESS_LOCK_DIR"], env["BROKER_PROCESS_LOCK_DIR"])
	require.NotEmpty(t, env["BROKER_PROCESS_LOCK_DIR"])
	env["BROKER_FILES_DIR"] = mount
	env["BROKER_PROCESS_LOCK_DIR"] = locks
	env["BROKER_FILES_GID"] = strconv.Itoa(os.Getgid())
	env["BROKER_TEST_VAULT"] = vault
	env["PATH"] = dir + ":" + os.Getenv("PATH")
	run := func() ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), files.EntryPoint[0], append(slices.Clone(files.EntryPoint[1:]), files.Command...)...)
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		return cmd.Output()
	}
	out, err := run()
	require.NoError(t, err)
	require.Empty(t, out)
	loaded, err := loadRenderedBroker(broker)
	require.NoError(t, err)
	require.True(t, loaded.NATS.Enabled())
	for _, name := range []string{"BROKER_NATS_SEED_FILE", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_XKEY_SEED_FILE"} {
		file, err := os.Stat(broker[name])
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0440), file.Mode().Perm())
	}
	require.Equal(t, "/run/broker-files/program-records.json", broker["BROKER_NATS_PROGRAM_RECORDS_FILE"])
	records, err := os.ReadFile(filepath.Join(mount, "program-records.json"))
	require.NoError(t, err)
	require.Equal(t, brokerProgramRecords, string(records))
	require.NoError(t, os.Remove(filepath.Join(vault, "curve")))
	out, err = run()
	require.Error(t, err, "a task with an unreadable curve seed must fail before starting the broker")
	require.Empty(t, out)
}

func TestSecretsBrokerMakesAirlockAvailableOnlyOnItsPrivateProxy(t *testing.T) {
	const ca = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/ca-AbCdEf"
	m, response, err := constructBroker(t, map[string]property.Value{
		"profilesSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"),
		"airlock": brokerObject(map[string]property.Value{
			"caCertificateSecretArn": fromUpstream(ca),
			"caKeySecretArn":         fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/ca-key-AbCdEf"),
			"certificateArn":         fromUpstream("arn:aws:acm:us-west-2:123456789012:certificate/example-proxy"),
			"hostname":               property.New("proxy.internal.example"),
			"privateZoneId":          fromUpstream("ZEXAMPLE"),
			"clientSecurityGroupIds": property.New(property.NewArray([]property.Value{fromUpstream("sg-dispatch")})),
		}),
	}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	broker := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker")
	env := broker.env()
	require.Equal(t, "https://proxy.internal.example:13381", env["BROKER_AIRLOCK_PROXY_URL"])
	require.Equal(t, "https://proxy.internal.example:13381", response.State.Get("airlockProxyUrl").AsString())
	require.Equal(t, ca, response.State.Get("airlockCaCertificateSecretArn").AsString())
	for _, setting := range []string{"BROKER_AIRLOCK_CA_CERT_FILE", "BROKER_AIRLOCK_CA_KEY_FILE", "BROKER_PROFILES_FILE"} {
		require.True(t, filepath.IsAbs(env[setting]), "%s", setting)
	}
	require.NotEqual(t, env["BROKER_AIRLOCK_CA_CERT_FILE"], env["BROKER_AIRLOCK_CA_KEY_FILE"])
	lb := children["agent-secrets-airlock-nlb"].Inputs
	require.True(t, lb["internal"].BoolValue())
	require.NotEmpty(t, lb["securityGroups"].ArrayValue())
	require.Equal(t, "TLS", children["agent-secrets-airlock-listener"].Inputs["protocol"].StringValue())
	require.Equal(t, "sg-dispatch", children["agent-secrets-airlock-ingress-0"].Inputs["sourceSecurityGroupId"].StringValue())
	file := filepath.Join(t.TempDir(), "profiles.json")
	require.NoError(t, os.WriteFile(file, []byte(`{"profiles":[]}`), 0600))
	env["BROKER_PROFILES_FILE"] = file
	_, err = loadRenderedBroker(env)
	require.NoError(t, err)
}
