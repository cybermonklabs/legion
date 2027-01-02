package aws_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/integration/fake"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/emptypb"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/logintest"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	envoynats "github.com/sjawhar/envoy/infra/nats"
	identityaws "github.com/sjawhar/envoy/internal/cipher/identity/aws"
)

const (
	loginType      = "envoy-infra:aws:EnvoyLogin"
	loginIssuer    = "https://example-issuer.tokens.sts.global.api.aws"
	loginRDS       = "example.cluster-example.example-region-9.rds.amazonaws.com"
	loginTLS       = "sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem"
	loginDatabase  = "postgres://envoy_login@" + loginRDS + ":5432/envoy_login?" + loginTLS
	loginRecords   = `{"everyone":{"follow":["notifications.>"]}}`
	loginSecretArn = "arn:aws:secretsmanager:example-region-9:000000000000:secret:example/login/"
	loginKeyArn    = "arn:aws:kms:example-region-9:000000000000:key/00000000-0000-0000-0000-000000000000"
)

func loginArgs() envoyaws.EnvoyLoginArgs {
	return envoyaws.EnvoyLoginArgs{
		Image: exampleDispatchImage, NatsUrls: pulumi.ToStringArray([]string{hubServiceNATS}), NatsAudience: "fixture-nats-login",
		AwsOidcIssuer: loginIssuer,
		AuthCallout:   envoynats.AuthCalloutArgs{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
		LoginUser:     authServiceUser(),
		SignInService: envoyaws.EnvoyLoginSignInServiceArgs{Url: "https://sign-in.example.invalid", Audience: "fixture-sign-in"},
		DatabaseUrl:   pulumi.String(loginDatabase), DatabaseResourceId: pulumi.String("cluster-EXAMPLE0RESOURCE"),
		SeedSecretArn:       pulumi.String(loginSecretArn + "user-AbCdEf"),
		IssuerSeedSecretArn: pulumi.String(loginSecretArn + "issuer-AbCdEf"),
		XkeySeedSecretArn:   pulumi.String(loginSecretArn + "xkey-AbCdEf"),
		Settings: map[string]pulumi.StringInput{
			"BROKER_NATS_LEGION_PROJECTS": pulumi.String("EXAMPLE"), "BROKER_NATS_LISTENER_MACHINE_IDS": pulumi.String("example-listener"),
		},
		ClusterArn: pulumi.String("arn:aws:ecs:us-west-2:000000000000:cluster/example"), SubnetIds: pulumi.ToStringArray([]string{"subnet-a", "subnet-b"}),
		SecurityGroupId: pulumi.String("sg-example"), NamePrefix: "trial-", IamPath: "/envoy/", PermissionsBoundaryArn: pulumi.String(hubServiceBoundary),
	}
}

func loginArgsWith(settings map[string]string) envoyaws.EnvoyLoginArgs {
	args := loginArgs()
	for name, value := range settings {
		args.Settings[name] = pulumi.String(value)
	}
	return args
}

func loginArgsWithEveryInput() envoyaws.EnvoyLoginArgs {
	args := loginArgs()
	args.NativeNatsUrls = pulumi.ToStringArray([]string{"nats://example-mailboxes.internal.example:4222"})
	args.DatabaseId = "0f5e3c52-6a0b-4e0e-9a5e-2f1c6f0f7a11"
	args.SecretKmsKeyArns = pulumi.ToStringArray([]string{loginKeyArn})
	args.ProgramRecords = loginRecords
	args.Settings["BROKER_NATS_SERVICES"] = pulumi.String("dispatch/example-dispatch/*=arn:aws:iam::000000000000:role/envoy/example-dispatch")
	args.Settings["BROKER_NATS_LISTENER_MACHINE_IDS"] = pulumi.String("example-listener,example-dispatch")
	return args
}

func loginContainers(t *testing.T, args envoyaws.EnvoyLoginArgs) (containers map[string]listenerTaskContainer, children map[string]pulumitest.Registration) {
	t.Helper()
	m, _, err := construct(t, loginType, "login", inputs(t, args, fromUpstream), false)
	require.NoError(t, err)
	children = childrenOf(t, m)
	var decoded []listenerTaskContainer
	require.NoError(t, json.Unmarshal([]byte(children["login-task"].Inputs["containerDefinitions"].StringValue()), &decoded))
	containers = map[string]listenerTaskContainer{}
	for _, c := range decoded {
		containers[c.Name] = c
	}
	require.Len(t, containers, len(decoded))
	return containers, children
}

func loginRefusal(t *testing.T, env map[string]string) error {
	t.Helper()
	settings := maps.Clone(env)
	settings["BROKER_NATS_LOGIN_DATABASE_URL"] = "postgres://example@db.example.invalid/example"
	return logintest.Refusal(t, settings)
}

func TestTheLoginGetsTheSettingsOfItsInputs(t *testing.T) {
	ofKubernetes := map[string]string{
		"BROKER_NATS_K8S_AUDIENCE": "fixture-nats-login-of-pods", "BROKER_K8S_OIDC_ISSUER": "https://pods.example.invalid",
		"BROKER_K8S_OIDC_AUDIENCE": "https://login.example.invalid",
	}
	for what, row := range map[string]struct {
		args envoyaws.EnvoyLoginArgs
		more map[string]string
	}{
		"no service is an AWS role":      {loginArgs(), nil},
		"services of Kubernetes sign in": {loginArgsWith(ofKubernetes), ofKubernetes},
		"every input": {loginArgsWithEveryInput(), map[string]string{
			"BROKER_NATIVE_NATS_URLS":          "nats://example-mailboxes.internal.example:4222",
			"BROKER_NATS_SERVICES":             "dispatch/example-dispatch/*=arn:aws:iam::000000000000:role/envoy/example-dispatch",
			"BROKER_NATS_LISTENER_MACHINE_IDS": "example-listener,example-dispatch",
			"ENVOY_LOGIN_DATABASE_ID":          "0f5e3c52-6a0b-4e0e-9a5e-2f1c6f0f7a11",
			"BROKER_NATS_PROGRAM_RECORDS_FILE": "/var/run/envoy-program-records/records.json",
		}},
	} {
		t.Run(what, func(t *testing.T) {
			containers, _ := loginContainers(t, row.args)
			program := containers["login"]
			want := map[string]string{
				"ENVOY_LOGIN_MODE": "answer", "ENVOY_LOGIN_WITHOUT_CIPHER": "true", "ENVOY_LOGIN_WITHOUT_CUT": "true",
				"ENVOY_LOGIN_LISTEN_ADDR": "0.0.0.0:13390", "ENVOY_LOGIN_METRICS_LISTEN_ADDR": "0.0.0.0:13392",
				"ENVOY_LOGIN_HUB_KEYS":   "user=" + keyAuth + ",issuer=" + calloutIssuer + ",xkey=" + calloutXKey,
				"ENVOY_LOGIN_CIPHER_URL": "https://sign-in.example.invalid", "ENVOY_LOGIN_CIPHER_TOKEN_FILE": "/var/run/secrets/envoy-sign-in/token",
				"BROKER_NATS_URLS": hubServiceNATS, "NATS_SERVICE_TOKEN_FILE": "/var/run/secrets/envoy-nats/token",
				"BROKER_NATS_AWS_AUDIENCE": "fixture-nats-login", "BROKER_AWS_OIDC_ISSUER": loginIssuer,
				"BROKER_NATS_SEED_FILE":          "/var/run/secrets/envoy-login/callout.nk",
				"BROKER_NATS_ISSUER_SEED_FILE":   "/var/run/secrets/envoy-login/account.nk",
				"BROKER_NATS_XKEY_SEED_FILE":     "/var/run/secrets/envoy-login/xkey.nk",
				"BROKER_NATS_LOGIN_DATABASE_URL": loginDatabase, "AWS_REGION": providerRegion,
				"BROKER_NATS_LEGION_PROJECTS": "EXAMPLE", "BROKER_NATS_LISTENER_MACHINE_IDS": "example-listener",
			}
			maps.Copy(want, row.more)
			env := program.env(t)
			require.Equal(t, want, env)
			require.NoError(t, loginRefusal(t, env))

			identity, err := identityaws.LoadConfig(func(name string) string { return env[name] })
			require.NoError(t, err)
			require.Equal(t, identityaws.Config{Issuer: loginIssuer, NATSAudience: "fixture-nats-login"}, identity)

			mounted := map[string]bool{}
			for _, mount := range program.MountPoints {
				require.True(t, mount.ReadOnly, mount.ContainerPath)
				mounted[mount.ContainerPath] = true
			}
			for name, value := range env {
				if strings.HasSuffix(name, "_FILE") {
					require.True(t, mounted[path.Dir(value)], "%s names %s, where no volume is mounted", name, value)
				}
			}
		})
	}
}

func TestTheLoginCutsConnectionsAsItsOwnTaskRole(t *testing.T) {
	const names, daemon = "example-nats,example-nats-1,example-nats-2", "daemon/-/*=arn:aws:iam::000000000000:role/example-daemon"
	environment := func(settings map[string]string) (map[string]string, string) {
		m, resp, err := construct(t, loginType, "login", inputs(t, loginArgsWith(settings), fromUpstream), false)
		require.NoError(t, err)
		var containers []listenerTaskContainer
		require.NoError(t, json.Unmarshal([]byte(childrenOf(t, m)["login-task"].Inputs["containerDefinitions"].StringValue()), &containers))
		return containers[0].env(t), resp.State.Get("taskRoleArn").AsString()
	}
	for what, given := range map[string]string{"beside another entry": daemon, "alone": ""} {
		t.Run(what, func(t *testing.T) {
			settings := map[string]string{}
			if given != "" {
				settings["BROKER_NATS_SERVICES"] = given
			}
			want, _ := environment(settings)
			settings["BROKER_NATS_SERVER_NAMES"] = names
			got, role := environment(settings)
			delete(want, "ENVOY_LOGIN_WITHOUT_CUT")
			want["BROKER_NATS_SERVER_NAMES"] = names
			want["BROKER_NATS_SERVICES"] = strings.TrimSpace(given + " connection-cut/-/*=" + role)
			require.Equal(t, want, got)

			const arn = "arn:aws:iam::000000000000:role/envoy/trial-login-task-role"
			got["BROKER_NATS_SERVICES"] = strings.Replace(got["BROKER_NATS_SERVICES"], role, arn, 1)
			require.NoError(t, loginRefusal(t, got))
		})
	}
}

type warnedEngine struct {
	pulumitest.Engine
	mu       sync.Mutex
	warnings []string
}

func (e *warnedEngine) Log(_ context.Context, request *pulumirpc.LogRequest) (*emptypb.Empty, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if request.GetSeverity() == pulumirpc.LogSeverity_WARNING {
		e.warnings = append(e.warnings, request.GetMessage())
	}
	return &emptypb.Empty{}, nil
}

func TestThePreviewWarnsOfAListOfServersWithoutItsNames(t *testing.T) {
	const first, second = "BROKER_NATS_SERVER_NAMES", "BROKER_NATIVE_NATS_SERVER_NAMES"
	for what, row := range map[string]struct {
		native   bool
		settings map[string]string
		want     string
	}{
		"no names":                     {false, nil, first},
		"the names of the one list":    {false, map[string]string{first: "example-nats"}, ""},
		"no names for the second list": {true, map[string]string{first: "example-nats"}, second},
		"the names of both lists":      {true, map[string]string{first: "example-nats", second: "example-mailboxes"}, ""},
	} {
		t.Run(what, func(t *testing.T) {
			args := loginArgsWith(row.settings)
			if row.native {
				args.NativeNatsUrls = pulumi.ToStringArray([]string{"nats://example-mailboxes.internal.example:4222"})
			}
			engine := &warnedEngine{Engine: pulumitest.NewEngine()}
			_, err := pulumitest.ConstructOn(t, engine, fake.NewResourceMonitorServer(newMocks()), loginType, "login",
				inputs(t, args, unknownFromUpstream), true, map[tokens.Package]p.ProviderReference{"aws": {Urn: resource.URN(providerURN), ID: "example-aws-id"}})
			require.NoError(t, err)
			if row.want == "" {
				require.Empty(t, engine.warnings)
				return
			}
			require.Len(t, engine.warnings, 1)
			require.Contains(t, engine.warnings[0], "settings."+row.want+" is not given")
		})
	}
}

func TestTheLoginStartsAfterItsSeedsAndItsTables(t *testing.T) {
	m, _, err := construct(t, loginType, "login", inputs(t, loginArgs(), fromUpstream), false)
	require.NoError(t, err)
	definitions := containerDefinitions(t, childrenOf(t, m), "login-task")
	after := func(container, condition string) map[string]any {
		return map[string]any{"containerName": container, "condition": condition}
	}
	require.ElementsMatch(t, []any{
		after("login-nats-token", "HEALTHY"), after("login-sign-in-token", "HEALTHY"), after("login-seeds", "SUCCESS"), after("login-migrate", "SUCCESS"),
	}, definitions[0]["dependsOn"])
	require.Equal(t, "envoy:10000", definitions[0]["user"], "the seeds are for the group 10000")

	containers, _ := loginContainers(t, loginArgs())
	require.Equal(t, []string{"--audience", "fixture-sign-in", "--file", "/var/run/secrets/envoy-sign-in/token"}, containers["login-sign-in-token"].Command[:4])
	require.False(t, containers["login-seeds"].Essential)
	migrate := containers["login-migrate"]
	require.False(t, migrate.Essential)
	require.Equal(t, exampleDispatchImage, migrate.Image)
	require.Equal(t, []string{"/usr/local/bin/envoy-login", "migrate"}, migrate.EntryPoint)
	require.Equal(t, map[string]string{"BROKER_NATS_LOGIN_DATABASE_URL": loginDatabase, "AWS_REGION": providerRegion}, migrate.env(t))
	require.Empty(t, migrate.MountPoints, "the tables need no seed")
}

func TestTheLoginsSeedsBecomeFilesForItsGroupAlone(t *testing.T) {
	containers, _ := loginContainers(t, loginArgsWithEveryInput())
	files := containers["login-seeds"]
	require.Len(t, files.MountPoints, 1)
	require.Equal(t, containers["login"].MountPoints[len(containers["login"].MountPoints)-1].SourceVolume, files.MountPoints[0].SourceVolume)
	require.Equal(t, files.env(t)["LOGIN_SEED_DIR"], files.MountPoints[0].ContainerPath)

	run := func(issuerSecret string) (string, string, error) {
		bin, dir := t.TempDir(), filepath.Join(t.TempDir(), "seeds")
		require.NoError(t, os.Mkdir(dir, 0o700))
		fake := func(name, body string) {
			require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700))
		}
		fake("aws", `[ "$1 $2 $3 $5 $6 $7 $8" = "secretsmanager get-secret-value --secret-id --query SecretString --output text" ] || exit 64
case "$4" in *login/issuer-*) `+issuerSecret+` ;; *) echo "seed of $4" ;; esac`)
		fake("chgrp", `echo "$*" >> "`+filepath.Join(bin, "groups")+`"`)
		cmd := exec.CommandContext(t.Context(), files.EntryPoint[0], append(slices.Clone(files.EntryPoint[1:]), files.Command...)...)
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
		for name, value := range files.env(t) {
			cmd.Env = append(cmd.Env, name+"="+strings.ReplaceAll(value, files.MountPoints[0].ContainerPath, dir))
		}
		out, err := cmd.CombinedOutput()
		require.NotContains(t, string(out), "seed of", "no seed stands in the log")
		groups, readErr := os.ReadFile(filepath.Join(bin, "groups"))
		require.NoError(t, readErr)
		return dir, string(groups), err
	}

	dir, groups, err := run(`echo "seed of $4"`)
	require.NoError(t, err)
	env := containers["login"].env(t)
	for setting, text := range map[string]string{
		"BROKER_NATS_SEED_FILE":        "seed of " + loginSecretArn + "user-AbCdEf",
		"BROKER_NATS_ISSUER_SEED_FILE": "seed of " + loginSecretArn + "issuer-AbCdEf",
		"BROKER_NATS_XKEY_SEED_FILE":   "seed of " + loginSecretArn + "xkey-AbCdEf",
	} {
		file := filepath.Join(dir, path.Base(env[setting]))
		got, err := os.ReadFile(file)
		require.NoError(t, err, setting)
		require.Equal(t, text+"\n", string(got), setting)
		info, err := os.Stat(file)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o440), info.Mode().Perm(), setting)
		require.Contains(t, groups, "10000 "+file+"\n")
	}
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o750), info.Mode().Perm())
	require.Contains(t, groups, "10000 "+dir+"\n")

	for what, issuerSecret := range map[string]string{"denied": "exit 254", "binary": "echo None", "empty": "echo"} {
		_, _, err := run(issuerSecret)
		require.Error(t, err, "a secret that is %s keeps the program from starting", what)
	}
}

func TestTheLoginGetsItsProgramRecordsAsAFile(t *testing.T) {
	m, _, err := construct(t, loginType, "login", inputs(t, loginArgsWithEveryInput(), fromUpstream), false)
	require.NoError(t, err)
	require.Contains(t, containerDefinitions(t, childrenOf(t, m), "login-task")[0]["dependsOn"],
		map[string]any{"containerName": "login-program-records", "condition": "SUCCESS"})
	containers, _ := loginContainers(t, loginArgsWithEveryInput())
	require.Equal(t, loginRecords, containers["login-program-records"].env(t)["PROGRAM_RECORDS"])
	containers, _ = loginContainers(t, loginArgs())
	require.NotContains(t, containers, "login-program-records")
}

func TestAChangeOfTheLoginReplacesItsTasksTogetherOnceTheNewOnesServe(t *testing.T) {
	m, _, err := construct(t, loginType, "login", inputs(t, loginArgs(), fromUpstream), false)
	require.NoError(t, err)
	service := inputsOf(t, childrenOf(t, m), "login-service")
	require.InDelta(t, 3, service["desiredCount"], 0)
	require.InDelta(t, 200, service["deploymentMaximumPercent"], 0, "every new task starts beside the old ones")
	require.InDelta(t, 100, service["deploymentMinimumHealthyPercent"], 0, "no old task stops before a new one serves")
}

func TestTheLoginsRoleMayDoWhatItNeedsAndNoMore(t *testing.T) {
	type statement struct {
		Effect   string
		Action   any
		Resource any
	}
	policies := func(args envoyaws.EnvoyLoginArgs) map[string][]statement {
		_, children := loginContainers(t, args)
		found := map[string][]statement{}
		for name, child := range children {
			if child.Type != "aws:iam/rolePolicy:RolePolicy" {
				continue
			}
			var document struct{ Statement []statement }
			require.NoError(t, json.Unmarshal([]byte(child.Inputs["policy"].StringValue()), &document))
			found[name] = document.Statement
			requireWaitsFor(t, children, "login-task", name)
		}
		require.Contains(t, children["login-task-mint-role-tokens"].Inputs["policy"].StringValue(), `"sts:IdentityTokenAudience": ["fixture-nats-login", "fixture-sign-in"]`)
		return found
	}
	secrets := []any{loginSecretArn + "user-AbCdEf", loginSecretArn + "issuer-AbCdEf", loginSecretArn + "xkey-AbCdEf"}
	want := map[string][]statement{
		"login-task-mint-role-tokens": {{"Allow", "sts:GetWebIdentityToken", "*"}},
		"login-task-read-seeds":       {{"Allow", "secretsmanager:GetSecretValue", secrets}},
		"login-task-database-connect": {{"Allow", "rds-db:connect", "arn:aws:rds-db:" + providerRegion + ":" + mockAccount + ":dbuser:cluster-EXAMPLE0RESOURCE/envoy_login"}},
	}
	require.Equal(t, want, policies(loginArgs()))
	want["login-task-read-seeds"] = append(want["login-task-read-seeds"], statement{"Allow", "kms:Decrypt", []any{loginKeyArn}})
	require.Equal(t, want, policies(loginArgsWithEveryInput()))
}

func TestTheLoginRingsWhereNoTaskAnswersTheHub(t *testing.T) {
	m, resp, err := construct(t, loginType, "login", inputs(t, loginArgs(), fromUpstream), false)
	require.NoError(t, err)
	children := childrenOf(t, m)
	alarm := inputsOf(t, children, "login-login-level")
	require.Equal(t, "LessThanThreshold", alarm["comparisonOperator"])
	require.InDelta(t, 0, alarm["threshold"], 0)
	require.Equal(t, "Maximum", alarm["statistic"], "one task that answers is enough")
	require.InDelta(t, 300, alarm["period"].(float64)*alarm["datapointsToAlarm"].(float64), 0)
	require.Equal(t, alarm["evaluationPeriods"], alarm["datapointsToAlarm"])
	require.Equal(t, "breaching", alarm["treatMissingData"])
	require.Equal(t, []any{resp.State.Get("alarmTopicArn").AsString()}, alarm["alarmActions"])
	requireWaitsFor(t, children, "login-login-level", "login-service")

	containers, _ := loginContainers(t, loginArgs())
	level := containers["login-level"]
	require.False(t, level.Essential)
	require.Equal(t, "http://127.0.0.1:13392/metrics", level.env(t)["LOGIN_METRICS_URL"])
	require.NotContains(t, containerDefinitions(t, children, "login-task")[0]["dependsOn"], map[string]any{"containerName": "login-level", "condition": "SUCCESS"})
	published := func(metrics string) string {
		program := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, metrics) }))
		defer program.Close()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "sleep"), []byte("#!/bin/sh\nkill -TERM \"$PPID\"\n"), 0o700))
		cmd := exec.CommandContext(t.Context(), level.EntryPoint[0], level.EntryPoint[1:]...)
		cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "LOGIN_METRICS_URL=" + program.URL, "LOGIN_SERVICE=" + level.env(t)["LOGIN_SERVICE"]}
		out, err := cmd.Output()
		require.NoError(t, err, "the container ends at once when its task stops")
		return string(out)
	}
	for metrics, want := range map[string]float64{
		"broker_nats_callout_login_level -1\n":                                                      -1,
		"broker_nats_callout_login_level 2\nbroker_nats_callout_login_level{hub=\"native\"} 3\n":    2,
		"broker_nats_callout_login_level 2\nbroker_nats_callout_login_level{hub=\"native\"} -1\n":   -1,
		"broker_nats_callout_login_level_old -1\nbroker_nats_callout_login_level{hub=\"native\"} 0": 0,
	} {
		var line map[string]any
		require.NoError(t, json.Unmarshal([]byte(published(metrics)), &line), metrics)
		require.InDelta(t, want, line["LoginLevel"], 0, metrics)
		measured := line["_aws"].(map[string]any)["CloudWatchMetrics"].([]any)[0].(map[string]any)
		require.Equal(t, alarm["namespace"], measured["Namespace"])
		require.Equal(t, alarm["metricName"], measured["Metrics"].([]any)[0].(map[string]any)["Name"])
		require.Equal(t, []any{[]any{"Service"}}, measured["Dimensions"])
		require.Equal(t, map[string]any{"Service": line["Service"]}, alarm["dimensions"])
	}
	require.Empty(t, published("# nothing yet\n"), "a task that has not measured its level counts as missing")
}

func TestTheLoginRingsWhereAnEndedConnectionStays(t *testing.T) {
	_, children := loginContainers(t, loginArgs())
	require.NotContains(t, children, "login-cut-overdue", "a login that cuts nothing")

	containers, children := loginContainers(t, loginArgsWith(map[string]string{"BROKER_NATS_SERVER_NAMES": "example-nats"}))
	alarm := inputsOf(t, children, "login-cut-overdue")
	require.Equal(t, "GreaterThanThreshold", alarm["comparisonOperator"])
	require.InDelta(t, 0, alarm["threshold"], 0)
	require.InDelta(t, 1, alarm["datapointsToAlarm"], 0, "one minute with a rise is enough")
	require.Equal(t, "notBreaching", alarm["treatMissingData"], "the alarm of the level tells when no task answers")
	require.Equal(t, inputsOf(t, children, "login-login-level")["alarmActions"], alarm["alarmActions"])

	const level = "broker_nats_callout_login_level 2\n"
	silent, stays := "broker_nats_cut_overdue_total{reason=\"server_silent\"} ", "broker_nats_cut_overdue_total{reason=\"connection_stays\"} "
	rounds := []string{level + silent + "0\n" + stays + "0\n", level + silent + "1\n" + stays + "2\n", "# nothing\n", level + silent + "1\n" + stays + "2\n", level + silent + "2\n" + stays + "2\n"}
	var asked atomic.Int32
	program := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, rounds[asked.Add(1)-1])
	}))
	defer program.Close()
	dir, script := t.TempDir(), containers["login-level"]
	sleep := fmt.Sprintf("#!/bin/sh\necho >> %[1]s/rounds\n[ $(wc -l < %[1]s/rounds) -lt %[2]d ] || kill -TERM \"$PPID\"\n", dir, len(rounds))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sleep"), []byte(sleep), 0o700))
	cmd := exec.CommandContext(t.Context(), script.EntryPoint[0], script.EntryPoint[1:]...)
	cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "LOGIN_METRICS_URL=" + program.URL, "LOGIN_SERVICE=" + script.env(t)["LOGIN_SERVICE"]}
	out, err := cmd.Output()
	require.NoError(t, err)
	var rises []float64
	for text := range strings.Lines(string(out)) {
		var line map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &line), text)
		rises = append(rises, line[alarm["metricName"].(string)].(float64))
		measured := line["_aws"].(map[string]any)["CloudWatchMetrics"].([]any)[0].(map[string]any)
		require.Equal(t, alarm["namespace"], measured["Namespace"])
		require.Contains(t, measured["Metrics"], map[string]any{"Name": alarm["metricName"]})
		require.Equal(t, map[string]any{"Service": line["Service"]}, alarm["dimensions"])
	}
	require.Equal(t, []float64{0, 3, 0, 1}, rises, "each rise counts once, also over a round without an answer")
}

func TestTheLoginNamesThePortOfItsRoutesAndOpensNone(t *testing.T) {
	m, resp, err := construct(t, loginType, "login", inputs(t, loginArgs(), fromUpstream), false)
	require.NoError(t, err)
	require.InDelta(t, 13390, resp.State.Get("routesPort").AsNumber(), 0)
	children := childrenOf(t, m)
	require.NotContains(t, containerDefinitions(t, children, "login-task")[0], "portMappings")
	require.NotContains(t, inputsOf(t, children, "login-service"), "loadBalancers")
}

func TestTheLoginsRoutesAnswerBehindTheTargetGroupThatTheOperatorNames(t *testing.T) {
	const targets = "arn:aws:elasticloadbalancing:example-region-9:000000000000:targetgroup/example-login/0123456789abcdef"
	args := loginArgs()
	args.RoutesTargetGroupArn = pulumi.String(targets)
	m, _, err := construct(t, loginType, "login", inputs(t, args, fromUpstream), false)
	require.NoError(t, err)
	children := childrenOf(t, m)
	require.Equal(t, []any{map[string]any{"containerPort": 13390.0, "protocol": "tcp"}}, containerDefinitions(t, children, "login-task")[0]["portMappings"])
	service := inputsOf(t, children, "login-service")
	require.Equal(t, []any{map[string]any{"targetGroupArn": targets, "containerName": "login", "containerPort": 13390.0}}, service["loadBalancers"])
	require.InDelta(t, 300, service["healthCheckGracePeriodSeconds"], 0, "the load balancer waits as long as the task's own check")
}

func TestTheLoginRefusesAnInputItCannotRunWith(t *testing.T) {
	type in = map[string]property.Value
	with := func(object property.Value, name string, value property.Value) property.Value {
		return property.New(object.AsMap().Set(name, value))
	}
	setting := func(name, value string) func(in) {
		return func(i in) { i["settings"] = with(i["settings"], name, property.New(value)) }
	}
	set := func(name, value string) func(in) { return func(i in) { i[name] = property.New(value) } }
	without := func(name string) func(in) { return func(i in) { delete(i, name) } }
	for what, row := range map[string]struct {
		edit func(in)
		want string
	}{
		"no service to ask about tokens": {without("signInService"), "signInService"},
		"one audience for two services": {func(i in) {
			i["signInService"] = with(i["signInService"], "audience", property.New("fixture-nats-login"))
		}, "signInService.audience is natsAudience too"},
		"no issuer":                           {without("awsOidcIssuer"), "awsOidcIssuer"},
		"no resource id":                      {without("databaseResourceId"), "databaseResourceId"},
		"the name of the cluster":             {set("databaseResourceId", "example"), "databaseResourceId must be the resource id"},
		"a password":                          {set("databaseUrl", strings.Replace(loginDatabase, "@", ":planted-password@", 1)), "databaseUrl holds a password"},
		"a password among the parameters":     {set("databaseUrl", loginDatabase+"&password=planted-password"), "databaseUrl must have exactly"},
		"a password that ends the host":       {set("databaseUrl", strings.Replace(loginDatabase, "@", ":/planted-password@", 1)), "databaseUrl does not name one host"},
		"another user among the parameters":   {set("databaseUrl", loginDatabase+"&user=planted-password"), "databaseUrl must have exactly"},
		"a database without TLS":              {set("databaseUrl", strings.Replace(loginDatabase, "verify-full", "require", 1)), "databaseUrl must have exactly"},
		"a database outside RDS":              {set("databaseUrl", strings.Replace(loginDatabase, loginRDS, "db.example.invalid", 1)), "databaseUrl does not name one host"},
		"two hosts":                           {set("databaseUrl", strings.Replace(loginDatabase, "@", "@db.example.invalid,", 1)), "databaseUrl"},
		"every user":                          {set("databaseUrl", strings.Replace(loginDatabase, "envoy_login@", "*@", 1)), "databaseUrl names no user"},
		"a secret by its name":                {set("issuerSeedSecretArn", "example/login/issuer"), "issuerSeedSecretArn must be the full"},
		"a key by its alias":                  {func(i in) { i["secretKmsKeyArns"] = property.New([]property.Value{property.New("alias/example")}) }, "secretKmsKeyArns must hold"},
		"no server to cut at":                 {setting("BROKER_NATS_SERVER_NAMES", " "), "settings.BROKER_NATS_SERVER_NAMES is empty"},
		"only native servers to cut at":       {setting("BROKER_NATIVE_NATS_SERVER_NAMES", "example-mailboxes"), "settings.BROKER_NATIVE_NATS_SERVER_NAMES needs nativeNatsUrls and settings.BROKER_NATS_SERVER_NAMES too"},
		"another account for the cut":         {setting("BROKER_NATS_SERVICES", "connection-cut/-/*=arn:aws:iam::000000000000:role/example-other"), "settings.BROKER_NATS_SERVICES has a connection-cut entry"},
		"an unknown setting":                  {setting("EXAMPLE_SETTING", "x"), "settings.EXAMPLE_SETTING is no setting"},
		"a setting of the component":          {setting("ENVOY_LOGIN_MODE", "judge"), "settings.ENVOY_LOGIN_MODE: the component writes this setting itself"},
		"the file of the records":             {setting("BROKER_NATS_PROGRAM_RECORDS_FILE", "/etc/example.json"), "settings.BROKER_NATS_PROGRAM_RECORDS_FILE: the component writes this setting from programRecords"},
		"Dispatch without records":            {setting("BROKER_NATS_SERVICES", "daemon/-/*=a dispatch/example/*=b"), "programRecords is required"},
		"the path of the records":             {set("programRecords", "/etc/example.json"), "programRecords must be the JSON object"},
		"a setting without a value":           {func(i in) { i["settings"] = with(i["settings"], "BROKER_NATS_SERVICES", property.Value{}) }, "settings.BROKER_NATS_SERVICES has no value"},
		"a seed in a setting":                 {setting("BROKER_NATS_SERVICES", testSeed), "settings[BROKER_NATS_SERVICES]"},
		"another user than the callout names": {func(i in) { i["loginUser"] = with(i["loginUser"], "name", property.New("example-other")) }, "loginUser"},
		"eleven copies":                       {func(i in) { i["replicas"] = property.New(11.0) }, "replicas 11"},
	} {
		t.Run(what, func(t *testing.T) {
			given := inputs(t, loginArgs(), fromUpstream)
			row.edit(given)
			_, _, err := construct(t, loginType, "login", given, false)
			require.ErrorContains(t, err, row.want)
			require.NotContains(t, err.Error(), "planted-password")
			require.False(t, holdsTestSeed(err.Error()))
		})
	}
}

func TestTheLoginRendersBeforeItsInputsAreKnown(t *testing.T) {
	for _, settings := range []map[string]string{nil, {"BROKER_NATS_SERVER_NAMES": "example-nats"}} {
		_, _, err := construct(t, loginType, "login", inputs(t, loginArgsWith(settings), unknownFromUpstream), true)
		require.NoError(t, err)
	}
}
