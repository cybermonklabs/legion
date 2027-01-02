package gcp_test

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	signInFrontendName         = "dispatch-test-person"
	signInFrontendIssuer       = "https://test-person-issuer.example.com/realms/dispatch-test"
	signInFrontendClientID     = "dispatch-test-person"
	signInFrontendGroup        = "dispatch-test-people"
	signInFrontendOrigin       = "https://dispatch-test-person.example.com"
	signInFrontendSecretName   = "dispatch-test-person-signin"
	signInFrontendSecretKey    = "client-secret"
	signInFrontendTLSSecret    = "dispatch-test-person-tls"
	signInFrontendTLSImage     = "example.invalid/ghostunnel@sha256:7e7bb3177fb734bcab67f3926f857dd5ea8b8e09236ba383b20c9151c3e62668"
	signInFrontendMoverSpace   = "person-move"
	signInFrontendInlineSecret = "example-frontend-client-secret"
	signInFrontendClusterIP    = "192.0.2.43"
)

func signInFrontendInput() *gcp.DispatchSignInFrontendArgs {
	return &gcp.DispatchSignInFrontendArgs{
		Name: signInFrontendName, StagingOnly: true, Issuer: signInFrontendIssuer, ClientId: signInFrontendClientID,
		ClientSecretName: signInFrontendSecretName, ClientSecretKey: signInFrontendSecretKey, Group: signInFrontendGroup,
		Origin: signInFrontendOrigin, TlsSecretName: signInFrontendTLSSecret, TlsImage: signInFrontendTLSImage,
		AllowNamespaces: []string{signInFrontendMoverSpace},
	}
}

func signInFrontendArgs() *gcp.DispatchArgs {
	args := dispatchRoleArgs()
	args.SignInFrontend = signInFrontendInput()
	return args
}

func signInFrontendArgsWith(edit func(*gcp.DispatchArgs)) func() *gcp.DispatchArgs {
	return func() *gcp.DispatchArgs {
		args := signInFrontendArgs()
		edit(args)
		return args
	}
}

func signInFrontendEnvNames(t *testing.T, container map[string]any) []string {
	t.Helper()
	var names []string
	for _, item := range container["env"].([]any) {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	return names
}

func TestDispatchSignInFrontendRendersTheAPIEntrysPodWithItsOwnSignIn(t *testing.T) {
	t.Parallel()
	args := signInFrontendArgs()
	args.ServedOrigins = []string{dispatchServedOrigin}
	args.SignInWorkspaceDomains = []string{"example.net"}
	m := renderDispatchRoles(t, args)
	require.ElementsMatch(t, []string{roleDispatchName, roleDispatchWorker, signInFrontendName, "dispatch-listener", "dispatch-tailnet"},
		registrationNames(registrationsOf(m, deploymentType)))

	apiPod, frontendPod := deploymentPodTemplate(t, m, roleDispatchName), deploymentPodTemplate(t, m, signInFrontendName)
	apiSpec, frontendSpec := apiPod["spec"].(map[string]any), frontendPod["spec"].(map[string]any)
	require.Equal(t, map[string]any{"app": signInFrontendName}, frontendPod["metadata"].(map[string]any)["labels"])
	require.Equal(t, roleDispatchName, frontendSpec["serviceAccountName"], "the sign-in frontend runs as the api entry's ServiceAccount")
	for _, field := range []string{"serviceAccountName", "terminationGracePeriodSeconds", "enableServiceLinks", "initContainers"} {
		require.Equal(t, apiSpec[field], frontendSpec[field], field)
	}
	require.Equal(t, append(slices.Clone(apiSpec["volumes"].([]any)), map[string]any{
		"name": "signin-frontend-tls",
		"secret": map[string]any{"secretName": signInFrontendTLSSecret, "items": []any{
			map[string]any{"key": "tls.crt", "path": "tls.crt"},
			map[string]any{"key": "tls.key", "path": "tls.key"},
		}},
	}), frontendSpec["volumes"], "the api entry's volumes and the TLS Secret")
	require.Len(t, frontendSpec["containers"].([]any), 2)

	api, frontend := podContainer(t, apiPod, "envoy-dispatch"), podContainer(t, frontendPod, "envoy-dispatch")
	for _, field := range []string{"image", "command", "resources", "volumeMounts", "lifecycle", "startupProbe", "livenessProbe", "readinessProbe"} {
		require.Equal(t, api[field], frontend[field], field)
	}
	want := containerEnv(t, api)
	for _, name := range []string{"DISPATCH_SIGNIN_DOMAIN", "DISPATCH_SIGNIN_WORKSPACE_DOMAINS"} {
		require.Contains(t, want, name, "the api entry renders %s, which the sign-in frontend drops", name)
		delete(want, name)
	}
	require.Equal(t, dispatchServedOrigin, want["DISPATCH_SERVED_ORIGINS"])
	maps.Copy(want, map[string]any{
		"DISPATCH_SIGNIN_CLIENT_SECRET": map[string]any{"name": signInFrontendSecretName, "key": signInFrontendSecretKey},
		"DISPATCH_SIGNIN_ISSUER":        signInFrontendIssuer,
		"DISPATCH_SIGNIN_CLIENT_ID":     signInFrontendClientID,
		"DISPATCH_SIGNIN_GROUP":         signInFrontendGroup,
		"DISPATCH_SIGNIN_SECONDARY":     "true",
		"DISPATCH_SERVED_ORIGINS":       signInFrontendOrigin,
		"DISPATCH_ROLES":                "api",
	})
	got := containerEnv(t, frontend)
	require.Equal(t, want, got, "the api entry's environment with the sign-in, served origins and roles replaced")
	require.NotContains(t, got, "DISPATCH_INSECURE_COOKIE")
	require.NotContains(t, got, "DISPATCH_DEV_SIGNIN", "dev sign-in signs in any loopback peer, and every request at the frontend comes from its TLS container on loopback")
	require.Equal(t, "https://dispatch.example-tailnet.ts.net", got[core.EnvDispatchServerURL], "the canonical address stays the api entry's")

	names := signInFrontendEnvNames(t, frontend)
	server := slices.Index(names, core.EnvDispatchServerURL)
	require.Equal(t, []string{"DISPATCH_SIGNIN_CLIENT_SECRET", "DISPATCH_SIGNIN_ISSUER", "DISPATCH_SIGNIN_CLIENT_ID", "DISPATCH_SIGNIN_GROUP", "DISPATCH_SIGNIN_SECONDARY", core.EnvDispatchServerURL, "DISPATCH_SERVED_ORIGINS"},
		names[server-5:server+2], "the sign-in settings sit where the api entry's do, the secondary frontend's binding after them, and the served origin right after the canonical address")
	require.Equal(t, "true", got["DISPATCH_SIGNIN_SECONDARY"], "the frontend binds its sign-ins to its own issuer, so it and the api entry each refuse the other's")
	apiNames := signInFrontendEnvNames(t, api)
	require.NotContains(t, apiNames, "DISPATCH_SIGNIN_SECONDARY", "the api entry is the primary frontend")
	require.Equal(t, apiNames[:slices.Index(apiNames, "DISPATCH_SIGNIN_CLIENT_SECRET")], names[:server-5], "every setting before the sign-in is the api entry's, in its order")

	tls := podContainer(t, frontendPod, "tls")
	require.Equal(t, signInFrontendTLSImage, tls["image"])
	require.NotContains(t, tls, "command", "the image's own entrypoint, ghostunnel, runs")
	require.Equal(t, []any{
		"server", "--listen=0.0.0.0:8443", "--target=127.0.0.1:8766",
		"--cert=/var/run/secrets/signin-frontend-tls/tls.crt", "--key=/var/run/secrets/signin-frontend-tls/tls.key",
		"--disable-authentication", "--timed-reload=5m", "--status=http://0.0.0.0:8444",
	}, tls["args"])
	require.Equal(t, []any{map[string]any{"name": "https", "containerPort": float64(8443)}}, tls["ports"])
	require.Equal(t, []any{map[string]any{"name": "signin-frontend-tls", "mountPath": "/var/run/secrets/signin-frontend-tls", "readOnly": true}}, tls["volumeMounts"])
	require.Equal(t, map[string]any{
		"runAsNonRoot": true, "allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true,
		"capabilities": map[string]any{"drop": []any{"ALL"}},
	}, tls["securityContext"])
	require.Equal(t, map[string]any{
		"httpGet":       map[string]any{"path": "/_status", "port": float64(8444)},
		"periodSeconds": float64(5), "timeoutSeconds": float64(3), "failureThreshold": float64(3),
	}, tls["readinessProbe"])
	require.NotContains(t, tls, "env", "the TLS container holds no setting of Dispatch's")

	deployment := m.Named(t, deploymentType, signInFrontendName).Inputs.Mappable()
	spec := deployment["spec"].(map[string]any)
	require.Equal(t, float64(1), spec["replicas"])
	require.Equal(t, "Recreate", spec["strategy"].(map[string]any)["type"])
	require.Equal(t, map[string]any{"matchLabels": map[string]any{"app": signInFrontendName}}, spec["selector"])
	annotations := frontendPod["metadata"].(map[string]any)["annotations"].(map[string]any)
	require.Contains(t, annotations, "checksum/dispatch-dispatch", "a change of the component's Secret rolls the sign-in frontend as it rolls the api entry")
	require.Contains(t, m.Named(t, deploymentType, signInFrontendName).RPC.GetDependencies(),
		"urn:pulumi:s::p::"+dispatchType+"$"+deploymentType+"::"+roleDispatchWorker, "the sign-in frontend rolls after the worker, as the api entry does")
}

func TestDispatchSignInFrontendRendersNoSettingOfTheChangePlanner(t *testing.T) {
	t.Parallel()
	kept := []string{"DISPATCH_REWRITE_DEFINE_MODEL_KIND", "DISPATCH_ASK_COMPARE_MODEL_KIND", core.EnvDispatchServerURL}
	want := []string{"DISPATCH_SIGNIN_CLIENT_SECRET", "DISPATCH_SIGNIN_ISSUER", "DISPATCH_SIGNIN_CLIENT_ID", "DISPATCH_SIGNIN_GROUP", "DISPATCH_SIGNIN_SECONDARY",
		"DISPATCH_REWRITE_DEFINE_MODEL_KIND", "DISPATCH_ASK_COMPARE_MODEL_KIND", core.EnvDispatchServerURL, "DISPATCH_SERVED_ORIGINS", "DISPATCH_ROLES"}
	got, err := gcp.SignInFrontendEnvNames(kept)
	require.NoError(t, err)
	require.Equal(t, want, got, "the frontend renders the api entry's other settings, the model groups of a person's own requests among them")
	for _, setting := range []string{
		"DISPATCH_COMMAND_BAR_MODEL_KIND",
		"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT",
		"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT",
		"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE",
		"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE",
		"DISPATCH_DECISION_MODEL",
		"DISPATCH_DECISION_MODEL_ENDPOINT",
		"DISPATCH_DECISION_MODEL_TOKEN_FILE",
	} {
		t.Run(setting, func(t *testing.T) {
			t.Parallel()
			got, err := gcp.SignInFrontendEnvNames(slices.Insert(slices.Clone(kept), 1, setting))
			require.NoError(t, err)
			require.Equal(t, want, got, "the change planner runs where the command bar's model group and the decision model are both set, and it confirms the sign-in of any person whose command-bar run it claims with the process's own issuer: the frontend renders neither")
		})
	}
}

func TestDispatchSignInFrontendIsReachedOnlyFromItsNamespacesOverHTTPS(t *testing.T) {
	t.Parallel()
	m := renderDispatchRoles(t, signInFrontendArgs())
	var types []string
	for _, r := range m.Registrations() {
		if r.Name == signInFrontendName {
			types = append(types, r.Type)
		}
	}
	require.ElementsMatch(t, []string{deploymentType, serviceType, networkPolicyType}, types,
		"a Deployment, its Service and its NetworkPolicy: no Ingress, Gateway, route or disruption budget")

	service := m.Named(t, serviceType, signInFrontendName).Inputs.Mappable()["spec"].(map[string]any)
	require.Equal(t, map[string]any{"app": signInFrontendName}, service["selector"])
	require.Equal(t, []any{map[string]any{"name": "https", "port": float64(443), "targetPort": float64(8443)}}, service["ports"])
	require.NotContains(t, service, "type", "a ClusterIP Service")

	rules := policyIngressRules(t, m, signInFrontendName, 1)
	rule := rules[0].(map[string]any)
	require.Equal(t, []any{map[string]any{"port": float64(8443)}}, rule["ports"], "the TLS port alone, never Dispatch's own 8766")
	require.Equal(t, []any{map[string]any{"namespaceSelector": map[string]any{
		"matchLabels": map[string]any{"kubernetes.io/metadata.name": signInFrontendMoverSpace},
	}}}, rule["from"])

	require.Equal(t, []string{"dispatch-tailnet"}, policyIngressPods(t, m, roleDispatchName, 8766), "the api entry admits no more than before")
	require.Contains(t, policyIngressPods(t, m, "dispatch-listener", core.DefaultListenerPort), signInFrontendName)
	require.Contains(t, policyIngressPods(t, m, "dispatch-tailnet", 1055), signInFrontendName, "the sign-in frontend reaches NATS through the front door's proxy, as the api entry does")
}

func TestDispatchSignInFrontendTakesItsClientSecretInline(t *testing.T) {
	t.Parallel()
	args := signInFrontendArgs()
	args.SignInFrontend.ClientSecretName, args.SignInFrontend.ClientSecretKey = "", ""
	args.SignInFrontend.ClientSecret = pulumi.String(signInFrontendInlineSecret)
	m := renderDispatchRoles(t, args)
	secret := m.Named(t, "kubernetes:core/v1:Secret", "dispatch-dispatch")
	data := unwrappedProperty(secret.Inputs["stringData"]).ObjectValue()
	require.Equal(t, signInFrontendInlineSecret, unwrappedProperty(data["DISPATCH_SIGNIN_FRONTEND_CLIENT_SECRET"]).StringValue())
	env := dispatchRoleEnv(t, m, signInFrontendName)
	require.Equal(t, map[string]any{"name": "dispatch-dispatch", "key": "DISPATCH_SIGNIN_FRONTEND_CLIENT_SECRET"}, env["DISPATCH_SIGNIN_CLIENT_SECRET"])
	require.Equal(t, map[string]any{"name": "dispatch-dispatch", "key": "DISPATCH_SIGNIN_CLIENT_SECRET"}, dispatchRoleEnv(t, m, roleDispatchName)["DISPATCH_SIGNIN_CLIENT_SECRET"],
		"the api entry keeps its own client secret")

	seed, _ := testnats.User(t)
	args.SignInFrontend.ClientSecret = pulumi.String(seed)
	_, err := runDispatchNamed(t, args.Hostname, args, true)
	require.ErrorContains(t, err, "signInFrontend.clientSecret holds an nkey seed (not echoed)")
	require.NotContains(t, strings.ToUpper(err.Error()), seed)
}

func TestDispatchSignInFrontendRendersNothingWhenUnset(t *testing.T) {
	t.Parallel()
	m := renderDispatchRoles(t, dispatchRoleArgs())
	for _, r := range m.Registrations() {
		require.NotEqual(t, signInFrontendName, r.Name)
	}
	for _, name := range []string{roleDispatchName, roleDispatchWorker} {
		env := dispatchRoleEnv(t, m, name)
		require.NotContains(t, env, "DISPATCH_SIGNIN_GROUP", name)
		require.Len(t, deploymentPodTemplate(t, m, name)["spec"].(map[string]any)["containers"].([]any), 1, name)
	}
}

func TestDispatchSignInFrontendCountsInTheConnectionBudget(t *testing.T) {
	t.Parallel()
	budget := func(args *gcp.DispatchArgs, previous map[string]int) *gcp.DispatchConnectionBudgetArgs {
		const ample = 1 << 20
		args.ConnectionBudget = &gcp.DispatchConnectionBudgetArgs{
			MaxConnections: 4 * ample, Roles: map[string]int{"server": ample, roleDispatchWorker: ample, signInFrontendName: ample}, PreviousReplicas: previous,
		}
		terms, total, err := gcp.DispatchRoleConnections(args)
		require.NoError(t, err)
		for _, term := range terms {
			key := term.Name
			if key == args.Hostname {
				key = "server"
			}
			args.ConnectionBudget.Roles[key] = int(term.PodsAtOneTime)*term.ConnectionsPerPod + 2*term.MigrateJobConnections
		}
		args.ConnectionBudget.MaxConnections = total + 3
		return args.ConnectionBudget
	}

	args := signInFrontendArgs()
	terms, _, err := gcp.DispatchRoleConnections(args)
	require.NoError(t, err)
	var frontend gcp.DispatchRoleConnectionTerm
	for _, term := range terms {
		if term.Name == signInFrontendName {
			frontend = term
		}
	}
	require.Equal(t, signInFrontendName, frontend.Name, "the sign-in frontend is a workload of the budget")
	require.Equal(t, uint64(1), frontend.PodsAtOneTime)
	require.Zero(t, frontend.MigrateJobConnections, "the migrate Job runs the api entry's container alone")
	require.Positive(t, frontend.ConnectionsPerPod)

	args.ConnectionBudget = budget(args, nil)
	m := renderDispatchRoles(t, args)
	env := dispatchRoleEnv(t, m, signInFrontendName)
	require.Equal(t, strconv.Itoa(args.ConnectionBudget.Roles[signInFrontendName]), env["DISPATCH_CONNECTION_BUDGET"])
	require.Equal(t, "1", env["DISPATCH_CONNECTION_PROCESSES"])

	missing := signInFrontendArgs()
	missing.ConnectionBudget = budget(missing, nil)
	delete(missing.ConnectionBudget.Roles, signInFrontendName)
	_, err = gcp.ResolveDispatch(missing)
	require.EqualError(t, err, `connectionBudget.roles.dispatch-test-person is required for signInFrontend "dispatch-test-person"`)
	requireInputError(t, err, "connectionBudget.roles")

	held := signInFrontendArgs()
	held.ConnectionBudget = budget(held, map[string]int{signInFrontendName: 2})
	m = renderDispatchRoles(t, held)
	require.Equal(t, "2", dispatchRoleEnv(t, m, signInFrontendName)["DISPATCH_CONNECTION_PROCESSES"], "previousReplicas takes the sign-in frontend's name")
}

func TestDispatchSignInFrontendRefusesEachWrongInput(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, input, want string
		edit              func(*gcp.DispatchArgs)
	}{
		{"stagingOnly unset", "signInFrontend.stagingOnly", "signInFrontend.stagingOnly must be true: signInFrontend is for a staging deployment's test persons only",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.StagingOnly = false }},
		{"no roles", "signInFrontend", "signInFrontend needs roles", func(a *gcp.DispatchArgs) {
			a.Hostname, a.Roles = "example-dispatch", nil
		}},
		{"the IAP door", "signInFrontend", "signInFrontend is refused beside iapAudience", func(a *gcp.DispatchArgs) {
			iap := dispatchIAPArgs()
			iap.Roles = []gcp.DispatchRoleArgs{{Name: iap.Hostname, Roles: []string{"all"}, Replicas: pulumi.IntRef(1)}}
			iap.SignInFrontend = a.SignInFrontend
			*a = *iap
		}},
		{"a name that is no DNS label", "signInFrontend.name", `signInFrontend.name "Dispatch_B" must be a DNS label`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Name = "Dispatch_B" }},
		{"the hostname as the name", "signInFrontend.name", `signInFrontend.name "dispatch" is the name of another workload of the component`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Name = roleDispatchName }},
		{"a role entry's name", "signInFrontend.name", `signInFrontend.name "dispatch-worker" is the name of another workload`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Name = roleDispatchWorker }},
		{"the listener's name", "signInFrontend.name", `signInFrontend.name "dispatch-listener" is the name of another workload`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Name = "dispatch-listener" }},
		{"the front door's name", "signInFrontend.name", `signInFrontend.name "dispatch-tailnet" is the name of another workload`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Name = "dispatch-tailnet" }},
		{"the migrate Job's name", "signInFrontend.name", `signInFrontend.name "migrate-dispatch" is the name of another workload`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Name = "migrate-dispatch" }},
		{"Google's issuer, the api entry's", "signInFrontend.issuer", `signInFrontend.issuer "https://accounts.google.com" is Google's, the issuer the api entry signs people in with`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Issuer = "https://accounts.google.com" }},
		{"Google's issuer spelt otherwise", "signInFrontend.issuer", `signInFrontend.issuer "https://Accounts.Google.com/" is Google's`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Issuer = "https://Accounts.Google.com/" }},
		{"a GKE workload issuer", "signInFrontend.issuer", "is one of Google's workload issuers, whose tokens name service accounts and pods",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Issuer = azureIssuer }},
		{"an oidcIssuer entry's host", "signInFrontend.issuer", "is on the host of oidcIssuer, whose tokens name agents, pods or service accounts",
			func(a *gcp.DispatchArgs) {
				a.OidcAudience, a.OidcIssuer = dispatchOidcAudience, "other=https://issuer.cluster.example/one"
				a.SignInFrontend.Issuer = "https://issuer.cluster.example/realms/dispatch-test"
			}},
		{"the broker's host", "signInFrontend.issuer", "is on the host of agentSecretsUrl",
			func(a *gcp.DispatchArgs) {
				a.AgentSecretsUrl, a.AgentSecretsAudience = "https://example-broker.internal.example", "example-broker-audience"
				a.OidcAudience = dispatchOidcAudience
				setApp(a)
				a.SignInFrontend.Issuer = "https://example-broker.internal.example/realms/dispatch-test"
			}},
		{"the merge bot broker's host", "signInFrontend.issuer", "is on the host of brokerUrl",
			func(a *gcp.DispatchArgs) {
				a.BrokerUrl, a.BrokerProxyUrl, a.BrokerCaConfigMap = dispatchBrokerURL, dispatchBrokerProxyURL, dispatchBrokerConfigMap
				account := dispatchBrokerAccount
				a.BrokerServiceAccount = &account
				a.SignInFrontend.Issuer = dispatchBrokerURL + "/realms/dispatch-test"
			}},
		{"an http issuer", "signInFrontend.issuer", `signInFrontend.issuer "http://test-person-issuer.example.com/realms/dispatch-test" must be an https URL`,
			func(a *gcp.DispatchArgs) {
				a.SignInFrontend.Issuer = "http://test-person-issuer.example.com/realms/dispatch-test"
			}},
		{"an issuer with a query", "signInFrontend.issuer", "must be an https URL with a host and no user, query or fragment",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Issuer = signInFrontendIssuer + "?x=1" }},
		{"an issuer with a user", "signInFrontend.issuer", "must be an https URL with a host and no user, query or fragment",
			func(a *gcp.DispatchArgs) {
				a.SignInFrontend.Issuer = "https://user@test-person-issuer.example.com/realms/dispatch-test"
			}},
		{"no issuer", "signInFrontend.issuer", `signInFrontend.issuer "" must be an https URL`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Issuer = "" }},
		{"no client id", "signInFrontend.clientId", "signInFrontend.clientId is required",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.ClientId = " " }},
		{"no group", "signInFrontend.group", "signInFrontend.group is required",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Group = "" }},
		{"no client secret", "signInFrontend.clientSecret", "signInFrontend.clientSecret is required",
			func(a *gcp.DispatchArgs) {
				a.SignInFrontend.ClientSecretName, a.SignInFrontend.ClientSecretKey = "", ""
			}},
		{"both client secrets", "signInFrontend.clientSecret", "signInFrontend.clientSecret cannot be set beside signInFrontend.clientSecretName",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.ClientSecret = pulumi.String(signInFrontendInlineSecret) }},
		{"a secret name without a key", "signInFrontend.clientSecretKey", "signInFrontend.clientSecretKey required when signInFrontend.clientSecretName is set",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.ClientSecretKey = "" }},
		{"the component's own Secret", "signInFrontend.clientSecretName", `signInFrontend.clientSecretName "dispatch-dispatch" is the Secret that the component writes`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.ClientSecretName = "dispatch-dispatch" }},
		{"an http origin", "signInFrontend.origin", "signInFrontend.origin must be an https origin",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Origin = "http://dispatch-test-person.example.com" }},
		{"an origin with a path", "signInFrontend.origin", "signInFrontend.origin: ",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Origin = signInFrontendOrigin + "/app" }},
		{"the front door's host", "signInFrontend.origin", "signInFrontend.origin's host dispatch.example-tailnet.ts.net is the front door's",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Origin = "https://dispatch.example-tailnet.ts.net:8443" }},
		{"publicOrigin's host", "signInFrontend.origin", "signInFrontend.origin's host dispatch.example.com is publicOrigin's",
			func(a *gcp.DispatchArgs) {
				a.PublicOrigin = dispatchPublicOrigin
				a.SignInFrontend.Origin = dispatchPublicOrigin
			}},
		{"a served address's host", "signInFrontend.origin", "signInFrontend.origin's host b.example.com is servedOrigins[0]'s",
			func(a *gcp.DispatchArgs) {
				a.ServedOrigins = []string{dispatchServedOrigin}
				a.SignInFrontend.Origin = dispatchServedOrigin
			}},
		{"a former address's host", "signInFrontend.origin", "signInFrontend.origin's host old.example.test is formerOrigins[0]'s",
			func(a *gcp.DispatchArgs) {
				a.FormerOrigins = []string{dispatchFormerOrigin}
				a.SignInFrontend.Origin = dispatchFormerOrigin
			}},
		{"no TLS Secret", "signInFrontend.tlsSecretName", `signInFrontend.tlsSecretName "" must be a DNS subdomain`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.TlsSecretName = "" }},
		{"the component's Secret as the TLS Secret", "signInFrontend.tlsSecretName", `signInFrontend.tlsSecretName "dispatch-dispatch" is the Secret that the component writes`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.TlsSecretName = "dispatch-dispatch" }},
		{"a TLS image by tag", "signInFrontend.tlsImage", `signInFrontend.tlsImage "ghostunnel/ghostunnel:v1.12.1-distroless" must be pinned by digest`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.TlsImage = "ghostunnel/ghostunnel:v1.12.1-distroless" }},
		{"no namespace", "signInFrontend.allowNamespaces", "signInFrontend.allowNamespaces must name at least one namespace",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.AllowNamespaces = nil }},
		{"a namespace that is no DNS label", "signInFrontend.allowNamespaces", `signInFrontend.allowNamespaces[1] "Person_Move" must be a DNS label`,
			func(a *gcp.DispatchArgs) { a.SignInFrontend.AllowNamespaces = []string{"person-move", "Person_Move"} }},
		{"no replica", "signInFrontend.replicas", "signInFrontend.replicas 0 must be at least 1",
			func(a *gcp.DispatchArgs) { a.SignInFrontend.Replicas = pulumi.IntRef(0) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := signInFrontendArgsWith(row.edit)()
			_, err := gcp.ResolveDispatch(args)
			require.ErrorContains(t, err, row.want)
			requireInputError(t, err, row.input)
			m, err := runDispatchNamed(t, args.Hostname, args, true)
			require.ErrorContains(t, err, row.want)
			require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "nothing registered beyond the test's providers")
		})
	}
}

func TestDispatchSignInFrontendTakesEachOriginAndIssuerOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, edit := range []func(*gcp.DispatchArgs){
		func(a *gcp.DispatchArgs) {},
		func(a *gcp.DispatchArgs) { a.PublicOrigin = dispatchPublicOrigin },
		func(a *gcp.DispatchArgs) { a.SignInFrontend.Origin = "https://dispatch-test-person.example.com:8443" },
		func(a *gcp.DispatchArgs) {
			a.SignInFrontend.Issuer = "https://test-person-issuer.example.com/realms/dispatch-test/"
		},
		func(a *gcp.DispatchArgs) { a.SignInFrontend.Replicas = pulumi.IntRef(2) },
		func(a *gcp.DispatchArgs) {
			a.SignInFrontend.AllowNamespaces = []string{"person-move", "person-move-two"}
		},
	} {
		_, err := gcp.ResolveDispatch(signInFrontendArgsWith(edit)())
		require.NoError(t, err)
	}
}

func signInFrontendConstructInputs() map[string]property.Value {
	inputs := dispatchConstructBaseInputs()
	inputs["roles"] = property.New(property.NewArray([]property.Value{
		prodRenderObject(map[string]property.Value{
			"name": property.New("example-dispatch"), "roles": prodRenderStrings("all"), "replicas": prodRenderInt(1),
		}),
	}))
	inputs["signInFrontend"] = prodRenderObject(map[string]property.Value{
		"name": property.New(signInFrontendName), "stagingOnly": property.New(true), "issuer": property.New(signInFrontendIssuer),
		"clientId": property.New(signInFrontendClientID), "clientSecret": property.New(signInFrontendInlineSecret).WithSecret(true),
		"group": property.New(signInFrontendGroup), "origin": property.New(signInFrontendOrigin),
		"tlsSecretName": property.New(signInFrontendTLSSecret), "tlsImage": property.New(signInFrontendTLSImage),
		"allowNamespaces": prodRenderStrings(signInFrontendMoverSpace),
	})
	return inputs
}

func TestConstructOutputsTheSignInFrontendsService(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		inputs  map[string]property.Value
		service string
		port    float64
		ip      string
	}{
		{"set", signInFrontendConstructInputs(), signInFrontendName, 443, signInFrontendClusterIP},
		{"unset", dispatchConstructBaseInputs(), "", 0, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := newMocks()
			computed := m.Computed
			m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
				id, out := computed(args)
				if args.TypeToken == serviceType && args.Name == signInFrontendName {
					out["spec"] = resource.NewProperty(resource.PropertyMap{"clusterIP": resource.NewProperty(signInFrontendClusterIP)})
				}
				return id, out
			}
			response, err := constructDispatchOnMocks(t, m, row.inputs)
			require.NoError(t, err)
			for output, want := range map[string]any{"signInFrontendService": row.service, "signInFrontendPort": row.port, "signInFrontendClusterIp": row.ip} {
				value, ok := response.State.GetOk(output)
				require.True(t, ok, "%s is in the state", output)
				require.False(t, value.Secret(), output)
				if port, isPort := want.(float64); isPort {
					require.Equal(t, port, value.AsNumber(), output)
					continue
				}
				require.Equal(t, want, value.AsString(), output)
			}
			if row.service != "" {
				require.Equal(t, []string{signInFrontendName}, registrationNames(slices.DeleteFunc(registrationsOf(m, serviceType), func(r pulumitest.Registration) bool {
					return r.Name != signInFrontendName
				})))
			}
		})
	}
}
