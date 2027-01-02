package gcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/integration/fake"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/logintest"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	loginType       = "envoy-infra:gcp:EnvoyLogin"
	loginHubURL     = "nats://example-nats.envoy.svc.cluster.local:4222"
	loginNativeURL  = "nats://example-mailboxes.envoy.svc.cluster.local:4222"
	loginUserKey    = "UD466L6EBCM3YY5HEGHJANNTN4LSKTSUXTH7RILHCKEQMQHTBNLHJJXT"
	loginDatabaseID = "0f5e3c52-6a0b-4e0e-9a5e-2f1c6f0f7a11"
)

func loginArgs() *gcp.EnvoyLoginArgs {
	return &gcp.EnvoyLoginArgs{
		Kubeconfig: pulumi.String(kubeconfig), Namespace: "envoy", Name: "example", Image: listenerImage,
		NatsUrls: pulumi.ToStringArray([]string{loginHubURL}), NatsAudience: clusteredNatsAudience,
		AuthCallout: nats.AuthCalloutArgs{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
		LoginUser:   gcp.NATSUserArgs{Name: "example-auth", NKey: loginUserKey},
		Cipher: &gcp.EnvoyLoginCipherArgs{
			Url: "http://example-cipher.envoy.svc.cluster.local:13380", PublicUrl: "https://cipher.example.invalid",
			Audience: "example-cipher", ExchangeAudience: "example-exchange", Accounts: []string{"system:serviceaccount:envoy:example-cipher"},
		},
		DatabaseId: loginDatabaseID, SecretName: "example-login-keys", RoutesNamespaces: []string{"envoy", "example-operator"},
		Settings: map[string]pulumi.StringInput{
			"BROKER_K8S_OIDC_AUDIENCE":         pulumi.String("example-login"),
			"BROKER_K8S_OIDC_ISSUER":           pulumi.String("https://cluster.example.invalid"),
			"BROKER_NATS_LEGION_PROJECTS":      pulumi.String("EXAMPLE"),
			"BROKER_NATS_LISTENER_MACHINE_IDS": pulumi.String("example-listener"),
			"BROKER_NATS_SERVER_NAMES":         pulumi.String("example-nats-0"),
			"BROKER_NATS_SERVICES":             pulumi.String("connection-cut/-/*=system:serviceaccount:envoy:example-login"),
		},
		ProgramRecords: &gcp.EnvoyLoginProgramRecordsArgs{ConfigMapName: "example-program-records", Key: "records.json"},
	}
}

func loginArgsWithoutCipher() *gcp.EnvoyLoginArgs {
	args := loginArgs()
	args.Cipher, args.DatabaseId, args.RoutesNamespaces = nil, "", nil
	args.SignInService = &gcp.EnvoyLoginSignInServiceArgs{Url: "https://sign-in.example.invalid", Audience: "example-sign-in"}
	delete(args.Settings, "BROKER_NATS_SERVER_NAMES")
	delete(args.Settings, "BROKER_NATS_SERVICES")
	args.ProgramRecords = nil
	return args
}

func runLogin(args *gcp.EnvoyLoginArgs) (*pulumitest.Mocks, error) {
	m := newMocks()
	return m, m.Run(func(ctx *pulumi.Context) error {
		_, err := gcp.NewEnvoyLogin(ctx, "example-login", args)
		return err
	})
}

func TestTheLoginsObjectsMatchTheGolden(t *testing.T) {
	t.Parallel()
	for golden, args := range map[string]*gcp.EnvoyLoginArgs{
		"envoy-login-objects.golden":                loginArgs(),
		"envoy-login-objects-without-cipher.golden": loginArgsWithoutCipher(),
	} {
		t.Run(golden, func(t *testing.T) {
			m, err := runLogin(args)
			require.NoError(t, err)
			objects := map[string]any{}
			for _, r := range m.Registrations() {
				if !strings.HasPrefix(r.Type, "kubernetes:") {
					continue
				}
				require.Contains(t, r.RPC.GetProvider(), "::example-login-kubernetes::", "%s runs on the component's own provider", r.Type)
				require.Equal(t, "urn:pulumi:s::p::"+loginType+"::example-login", r.RPC.GetParent(), r.Type)
				objects[r.Type+" "+r.Name] = normalizedProperty(resource.NewProperty(r.Inputs))
			}
			got, err := json.MarshalIndent(objects, "", "  ")
			require.NoError(t, err)
			require.Equal(t, readGolden(t, golden), string(got)+"\n")
		})
	}
}

func TestTheLoginOfEachGoldenIsOneThatTheProgramReads(t *testing.T) {
	t.Parallel()
	for name, args := range map[string]*gcp.EnvoyLoginArgs{"with Cipher": loginArgs(), "without Cipher": loginArgsWithoutCipher()} {
		t.Run(name, func(t *testing.T) {
			m, err := runLogin(args)
			require.NoError(t, err)
			settings := map[string]string{}
			for _, entry := range podContainer(t, deploymentPodTemplate(t, m, "example-login"), "login")["env"].([]any) {
				variable := entry.(map[string]any)
				value, plain := variable["value"].(string)
				if !plain {
					value = "postgres://example@example-login.example.invalid/example"
				}
				settings[variable["name"].(string)] = value
			}
			require.NoError(t, logintest.Refusal(t, settings))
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

func TestTheLoginTakesWhatTheOperatorNames(t *testing.T) {
	t.Parallel()
	args := loginArgs()
	args.NativeNatsUrls = pulumi.ToStringArray([]string{loginNativeURL})
	args.Replicas, args.Cpu, args.Memory = pulumi.IntRef(1), pulumi.StringRef("500m"), pulumi.StringRef("1Gi")
	args.MetricsNamespaces = []string{"example-metrics"}
	args.Settings["BROKER_NATS_SERVICES"] = pulumi.String("connection-cut/-/*=system:serviceaccount:envoy:example-login").ToStringOutput()
	m, err := runLogin(args)
	require.NoError(t, err)
	spec := normalizedProperty(m.Named(t, deploymentType, "example-login").Inputs["spec"]).(map[string]any)
	require.EqualValues(t, 1, spec["replicas"])
	container := podContainer(t, deploymentPodTemplate(t, m, "example-login"), "login")
	size := map[string]any{"cpu": "500m", "memory": "1Gi"}
	require.Equal(t, map[string]any{"requests": size, "limits": size}, container["resources"])
	env := containerEnv(t, container)
	require.Equal(t, loginNativeURL, env["BROKER_NATIVE_NATS_URLS"])
	require.Equal(t, "connection-cut/-/*=system:serviceaccount:envoy:example-login", env["BROKER_NATS_SERVICES"])
	policy := normalizedProperty(m.Named(t, networkPolicyType, "example-login").Inputs["spec"]).(map[string]any)
	require.Contains(t, policy["ingress"], map[string]any{
		"from":  []any{map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "example-metrics"}}}},
		"ports": []any{map[string]any{"port": 13392.0}},
	})
}

func TestTheLoginRefusesAWrongInputByItsName(t *testing.T) {
	t.Parallel()
	type A = gcp.EnvoyLoginArgs
	str := pulumi.StringRef
	seed, _ := testnats.User(t)
	for _, row := range []struct {
		name  string
		edit  func(*A)
		input string
		says  string
	}{
		{"no cluster", func(a *A) { a.Kubeconfig = nil }, "kubeconfig", "kubeconfig or gkeCluster is required: the login builds its own Kubernetes provider"},
		{"no servers", func(a *A) { a.NatsUrls = nil }, "natsUrls", "natsUrls is required"},
		{"a name with an uppercase letter", func(a *A) { a.Name = "Example" }, "name", `name "Example" must be a DNS-1035 label of at most 46 bytes`},
		{"a name too long for its Deployment", func(a *A) { a.Name = strings.Repeat("a", 47) }, "name", "at most 46 bytes"},
		{"no namespace", func(a *A) { a.Namespace = "" }, "namespace", `namespace "" must be a DNS label`},
		{"an image without a digest", func(a *A) { a.Image = "example.invalid/envoy:latest" }, "image", `image "example.invalid/envoy:latest" must be pinned by digest`},
		{"no Secret", func(a *A) { a.SecretName = "" }, "secretName", `secretName "" must be the name of a Secret`},
		{"no audience", func(a *A) { a.NatsAudience = "" }, "natsAudience", "natsAudience is required"},
		{"another login user", func(a *A) { a.LoginUser.Name = "example-other" }, "loginUser", `loginUser "example-other" is not authCallout.serviceUser "example-auth"`},
		{"neither Cipher nor a sign-in service", func(a *A) { a.Cipher = nil }, "cipher", "cipher or signInService is required"},
		{"Cipher without a namespace at the routes", func(a *A) { a.RoutesNamespaces = nil }, "routesNamespaces", "routesNamespaces is required with cipher"},
		{"a namespace at the routes twice", func(a *A) { a.RoutesNamespaces = []string{"example", "example"} }, "routesNamespaces", "repeats routesNamespaces[0]"},
		{"a seed as a namespace at the routes", func(a *A) { a.RoutesNamespaces = []string{strings.ToLower(seed)} }, "routesNamespaces", "routesNamespaces[0] holds an nkey seed (not echoed)"},
		{"a setting that the program does not know", func(a *A) { a.Settings["BROKER_DATABASE_URL"] = pulumi.String("example") }, "settings", "settings.BROKER_DATABASE_URL is no setting of envoy-login"},
		{"more memory than the cpu may have", func(a *A) { a.Cpu, a.Memory = str("1"), str("16Gi") }, "cpu", `cpu "1" and memory "16Gi": a copy must hold between 1 and 6.5 GiB`},
		{"program records without their ConfigMap", func(a *A) { a.ProgramRecords.ConfigMapName = "" }, "programRecords.configMapName", `programRecords.configMapName "" must be the name of a ConfigMap`},
		{"program records at a path", func(a *A) { a.ProgramRecords.Key = "example/records.json" }, "programRecords.key", `programRecords.key "example/records.json" must be the name of an entry of a ConfigMap`},
		{"no copy", func(a *A) { a.Replicas = pulumi.IntRef(0) }, "replicas", "replicas 0 must be between 1 and 10"},
		{"a metrics namespace twice", func(a *A) { a.MetricsNamespaces = []string{"example", "example"} }, "metricsNamespaces", "repeats metricsNamespaces[0]"},
		{"a seed as the Secret's name", func(a *A) { a.SecretName = strings.ToLower(seed) }, "secretName", "secretName holds an nkey seed (not echoed)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := loginArgs()
			row.edit(args)
			m, err := runLogin(args)
			require.ErrorContains(t, err, loginType+" example-login: ")
			require.ErrorContains(t, err, row.says)
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			require.Empty(t, m.Types(), "nothing is registered")
			requireInputError(t, gcp.ResolveEnvoyLogin(args), row.input)
		})
	}
}

func TestTheLoginRefusesAWrongValueBeforeItDeploys(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct {
		name string
		edit func(*gcp.EnvoyLoginArgs)
		says string
	}{
		{"a server with a credential", func(a *gcp.EnvoyLoginArgs) {
			a.NatsUrls = pulumi.ToStringArray([]string{"nats://someone:word@example.invalid:4222"})
		}, "natsUrls[0] holds whitespace, a credential"},
		{"Dispatch without the program records", func(a *gcp.EnvoyLoginArgs) {
			a.ProgramRecords = nil
			a.Settings["BROKER_NATS_SERVICES"] = pulumi.String("dispatch/example/*=system:serviceaccount:envoy:example")
		}, "programRecords is required with the entry"},
		{"the right to end a connection for another account alone", func(a *gcp.EnvoyLoginArgs) {
			a.Settings["BROKER_NATS_SERVICES"] = pulumi.String("connection-cut/-/*=system:serviceaccount:envoy:example-cipher")
		}, `settings.BROKER_NATS_SERVICES has the entry "connection-cut/-/*=system:serviceaccount:envoy:example-cipher" and none for system:serviceaccount:envoy:example-login`},
		{"a setting in which Kubernetes would put the database's address", func(a *gcp.EnvoyLoginArgs) {
			a.Settings["BROKER_NATS_LEGION_PROJECTS"] = pulumi.String("$(BROKER_NATS_LOGIN_DATABASE_URL)")
		}, "settings.BROKER_NATS_LEGION_PROJECTS holds $( or $$ (not echoed)"},
		{"an audience that Kubernetes would change", func(a *gcp.EnvoyLoginArgs) { a.NatsAudience = "example$$nats" }, "natsAudience holds $( or $$ (not echoed)"},
		{"a seed as a setting", func(a *gcp.EnvoyLoginArgs) { a.Settings["BROKER_NATS_SERVICES"] = pulumi.String(seed) }, "settings.BROKER_NATS_SERVICES holds an nkey seed (not echoed)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := loginArgs()
			row.edit(args)
			m, err := runLogin(args)
			require.ErrorContains(t, err, loginType+" example-login: "+row.says)
			require.NotContains(t, err.Error(), "word")
			require.NotContains(t, err.Error(), seed)
			require.Empty(t, registrationsOf(m, deploymentType))
		})
	}
}

func TestConstructTakesTheLoginsServersAndSettingsFromAnotherResource(t *testing.T) {
	t.Parallel()
	deps := []resource.URN{upstream}
	object := func(values map[string]property.Value) property.Value { return property.New(property.NewMap(values)) }
	settings := func(projects property.Value) property.Value {
		return object(map[string]property.Value{
			"BROKER_K8S_OIDC_AUDIENCE": property.New("example-login"), "BROKER_K8S_OIDC_ISSUER": property.New("https://cluster.example.invalid"),
			"BROKER_NATS_LEGION_PROJECTS": projects, "BROKER_NATS_LISTENER_MACHINE_IDS": property.New("example-listener"),
		})
	}
	inputs := map[string]property.Value{
		"kubeconfig": property.New(kubeconfig).WithSecret(true),
		"namespace":  property.New("envoy"), "name": property.New("example"), "image": property.New(listenerImage),
		"natsUrls": stringArray(loginHubURL).WithDependencies(deps), "natsAudience": property.New(clusteredNatsAudience),
		"authCallout": object(map[string]property.Value{
			"issuer": property.New(calloutIssuer), "xkey": property.New(calloutXKey), "serviceUser": property.New("example-auth"),
		}),
		"loginUser":     object(map[string]property.Value{"name": property.New("example-auth"), "nkey": property.New(loginUserKey)}),
		"signInService": object(map[string]property.Value{"url": property.New("https://sign-in.example.invalid"), "audience": property.New("example-sign-in")}),
		"secretName":    property.New("example-login-keys"),
		"settings":      settings(property.New("EXAMPLE").WithDependencies(deps)),
	}
	engine := &warnedEngine{Engine: pulumitest.NewEngine()}
	build := func(inputs map[string]property.Value, dryRun bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
		m := newMocks()
		resp, err := pulumitest.ConstructOn(t, engine, fake.NewResourceMonitorServer(m), loginType, "example-login", inputs, dryRun, nil)
		return m, resp, err
	}
	m, resp, err := build(inputs, false)
	require.NoError(t, err)
	account, ok := resp.State.GetOk("serviceAccount")
	require.True(t, ok)
	require.Equal(t, "system:serviceaccount:envoy:example-login", account.AsString())
	env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, "example-login"), "login"))
	require.Equal(t, loginHubURL, env["BROKER_NATS_URLS"])
	require.Equal(t, "EXAMPLE", env["BROKER_NATS_LEGION_PROJECTS"])

	unknown := property.New(property.Computed).WithDependencies(deps)
	inputs["natsUrls"], inputs["settings"] = unknown, settings(unknown)
	engine.warnings = nil
	_, _, err = build(inputs, true)
	require.NoError(t, err)
	require.Len(t, engine.warnings, 1, "the preview warns of a login that ends no connection")
	require.Contains(t, engine.warnings[0], "settings.BROKER_NATS_SERVER_NAMES is not given")

	inputs["settings"] = object(map[string]property.Value{
		"BROKER_K8S_OIDC_AUDIENCE": unknown, "BROKER_K8S_OIDC_ISSUER": unknown, "BROKER_NATS_LEGION_PROJECTS": unknown, "BROKER_NATS_LISTENER_MACHINE_IDS": unknown,
		"BROKER_NATS_SERVER_NAMES": unknown, "BROKER_NATS_SERVICES": unknown,
	})
	engine.warnings = nil
	_, _, err = build(inputs, true)
	require.NoError(t, err)
	require.Empty(t, engine.warnings, "the servers of the one list have their names")
	inputs["nativeNatsUrls"] = unknown
	_, _, err = build(inputs, true)
	require.NoError(t, err)
	require.Len(t, engine.warnings, 1, "the preview warns of a login that ends no connection at the new servers")
	require.Contains(t, engine.warnings[0], "settings.BROKER_NATIVE_NATS_SERVER_NAMES is not given")

	inputs["settings"] = object(map[string]property.Value{"BROKER_DATABASE_URL": unknown})
	_, _, err = build(inputs, true)
	require.ErrorContains(t, err, "settings.BROKER_DATABASE_URL is no setting of envoy-login", "the preview refuses a name whose value is not known yet")
}
