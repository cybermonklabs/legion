package aws_test

import (
	"context"
	"encoding/json"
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
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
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
	const mint = "sts:GetWebIdentityToken"
	for _, audience := range []string{"dispatch-project-check", "listener-notices", "unlisted"} {
		request := map[string][]string{
			"sts:IdentityTokenAudience": {audience},
			"sts:DurationSeconds":       {"300"},
			"sts:SigningAlgorithm":      {"RS256"},
			"sts:SubjectMode":           {"AWSIdentity"},
		}
		require.Equal(t, audience != "unlisted", taskRole.allows(t, mint, "*", request), audience)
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
	nats["listenerMachineIds"] = brokerStrings()
	settings["nats"] = brokerObject(nats)
	rejected, _, err := constructBroker(t, settings, false)
	require.Error(t, err)
	require.Empty(t, rejected.Registrations())
}

func testBrokerSeedFiles(t *testing.T, files renderedContainer, broker map[string]string) {
	t.Helper()
	dir := t.TempDir()
	vault := filepath.Join(dir, "vault")
	mount := filepath.Join(dir, "mount")
	require.NoError(t, os.Mkdir(vault, 0700))
	require.NoError(t, os.Mkdir(mount, 0700))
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
	env["BROKER_FILES_DIR"] = mount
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
