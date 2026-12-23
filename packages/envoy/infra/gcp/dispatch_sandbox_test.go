package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
)

func dispatchSandboxArgs() *gcp.DispatchArgs {
	args := &gcp.DispatchArgs{
		Region:             "us-central1",
		Hostname:           "example-dispatch",
		EnvoyImage:         dispatchEnvoyImage,
		CloudSqlProxyImage: dispatchProxyImage,
		NatsSeedSecret:     pulumi.String("projects/example-project/secrets/example-nats-seed"),
		AllowedNamespaces:  []string{"legion"},
	}
	setInClusterNats(args)
	return args
}

const dispatchSandboxURL = "http://example-dispatch.dispatch.svc.cluster.local:8766"

var dispatchSandboxFrontDoor = []string{
	"tailscale:index/service:Service example-dispatch",
	"kubernetes:apps/v1:Deployment example-dispatch-tailnet",
	"kubernetes:core/v1:Service example-dispatch-tailnet",
	"kubernetes:networking.k8s.io/v1:NetworkPolicy example-dispatch-tailnet",
	"kubernetes:core/v1:ServiceAccount example-dispatch-tailnet",
	"kubernetes:core/v1:Secret example-dispatch-tailnet-auth-key",
	"kubernetes:core/v1:Secret example-dispatch-tailnet-tls",
	"kubernetes:rbac.authorization.k8s.io/v1:Role example-dispatch-tailnet-tls",
	"kubernetes:rbac.authorization.k8s.io/v1:RoleBinding example-dispatch-tailnet-tls",
	"kubernetes:core/v1:ConfigMap example-dispatch-serve",
}

func dispatchSandboxGolden(t *testing.T) string {
	t.Helper()
	var kept, dropped []string
	for _, line := range strings.Split(readGolden(t, "dispatch-registrations.golden"), "\n") {
		if line == "" {
			continue
		}
		registration, _, ok := strings.Cut(line, " parent=")
		require.True(t, ok, "%q names the parent it was registered under", line)
		if slices.Contains(dispatchSandboxFrontDoor, registration) {
			dropped = append(dropped, registration)
			continue
		}
		kept = append(kept, line+"\n")
	}
	require.ElementsMatch(t, dispatchSandboxFrontDoor, dropped, "the golden holds every front-door resource under the name this file names")
	return strings.Join(kept, "")
}

func TestDispatchSandboxRegistrations(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchSandboxArgs(), true)
	require.NoError(t, err)
	require.Equal(t, dispatchSandboxGolden(t), dispatchRegistrations(m))
}

func TestDispatchSandboxServesInTheCluster(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchSandboxArgs(), true)
	require.NoError(t, err)

	require.Equal(t, dispatchSandboxURL, appEnv(t, m)["DISPATCH_SERVER_URL"])
}

func TestDispatchSandboxRendersNoSignIn(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchSandboxArgs(), true)
	require.NoError(t, err)

	for name := range appEnv(t, m) {
		require.False(t, strings.HasPrefix(name, "DISPATCH_SIGNIN_"), "%s configures browser sign-in", name)
	}
	require.ElementsMatch(t, []string{"DATABASE_URL", "DISPATCH_AGENT_TOKEN", "DISPATCH_SIGNING_KEY", "DISPATCH_PUSH_VAPID_KEY"},
		secretDataKeys(dispatchSecretData(t, m)))
}

func dispatchTailnetWithoutSignInArgs() *gcp.DispatchArgs {
	args := dispatchArgs()
	args.SignInClientId = ""
	args.SignInClientSecret = nil
	args.SignInDomain = ""
	return args
}

func TestDispatchSandboxSignInGroupUnsetKeepsTheFrontDoor(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchTailnetWithoutSignInArgs(), true)
	require.NoError(t, err)

	require.Equal(t, readGolden(t, "dispatch-registrations.golden"), dispatchRegistrations(m))
	for name := range appEnv(t, m) {
		require.False(t, strings.HasPrefix(name, "DISPATCH_SIGNIN_"), "%s configures browser sign-in", name)
	}
	require.NotContains(t, secretDataKeys(dispatchSecretData(t, m)), "DISPATCH_SIGNIN_CLIENT_SECRET",
		"the Secret holds an OAuth credential the deployment never got")
}

func TestDispatchSandboxDialsTheInClusterHub(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchSandboxArgs(), true)
	require.NoError(t, err)

	for container, env := range dispatchNatsEnvs(t, m) {
		require.Equal(t, inClusterNatsURL, env["NATS_URLS"], container)
		require.NotContains(t, env, "ENVOY_NATS_SOCKS5_PROXY", "%s dials the hub itself", container)
	}
}

func TestDispatchSandboxAdmitsOnlyTheAllowedNamespaces(t *testing.T) {
	t.Parallel()
	args := dispatchSandboxArgs()
	args.AllowedNamespaces = []string{"envoy", "legion"}
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)

	rule := policyIngressRules(t, m, "example-dispatch", 1)[0].(map[string]any)
	ports := rule["ports"].([]any)
	require.Len(t, ports, 1)
	require.EqualValues(t, 8766, ports[0].(map[string]any)["port"])
	from := rule["from"].([]any)
	namespaces := make([]string, 0, len(from))
	for _, peer := range from {
		fields := peer.(map[string]any)
		require.NotContains(t, fields, "podSelector", "no front-door pod exists to admit")
		require.NotContains(t, fields, "ipBlock")
		namespaces = append(namespaces, fields["namespaceSelector"].(map[string]any)["matchLabels"].(map[string]any)["kubernetes.io/metadata.name"].(string))
	}
	require.Equal(t, args.AllowedNamespaces, namespaces)
}

func TestDispatchSandboxRefusesWhatItDoesNotBuild(t *testing.T) {
	t.Parallel()
	type refusal struct {
		name, input string
		set         func(*gcp.DispatchArgs)
	}
	rows := []refusal{
		{"natsInCluster unset", "natsInCluster", func(a *gcp.DispatchArgs) { a.NatsInCluster = nil }},
		{"natsInCluster false", "natsInCluster", func(a *gcp.DispatchArgs) { a.NatsInCluster = pulumi.BoolRef(false) }},
		{"allowedNamespaces empty", "allowedNamespaces", func(a *gcp.DispatchArgs) { a.AllowedNamespaces = nil }},
		{"frontDoorReplicas", "frontDoorReplicas", func(a *gcp.DispatchArgs) { a.FrontDoorReplicas = pulumi.IntRef(2) }},
		{"frontDoorPdbMinAvailable", "frontDoorPdbMinAvailable", func(a *gcp.DispatchArgs) { a.FrontDoorPdbMinAvailable = pulumi.IntRef(1) }},
	}
	for _, row := range dispatchSandboxSignInGroup {
		rows = append(rows, refusal{row.input, row.input, row.set})
	}
	rows = append(rows, refusal{"tailnetIdentity", "tailnetDnsName", func(a *gcp.DispatchArgs) { a.TailnetIdentity = dispatchTailnetIdentity() }})
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchSandboxArgs()
			row.set(args)
			_, err := gcp.ResolveDispatch(args)
			require.ErrorContains(t, err, row.input)
			requireInputError(t, err, row.input)
		})
	}
	_, err := gcp.ResolveDispatch(dispatchSandboxArgs())
	require.NoError(t, err)
}

var dispatchSandboxTailnetGroup = []dispatchInput{
	{"tailnetDnsName", func(a *gcp.DispatchArgs) { a.TailnetDnsName = "example-tailnet.ts.net" }},
	{"tags", func(a *gcp.DispatchArgs) { a.Tags = []string{"tag:example-dispatch"} }},
	{"tailnetAuthKey", func(a *gcp.DispatchArgs) { a.TailnetAuthKey = pulumi.String("tskey-auth-example-0123456789") }},
	{"tailnetIdentity", func(a *gcp.DispatchArgs) { a.TailnetIdentity = dispatchTailnetIdentity() }},
	{"tailscaleImage", func(a *gcp.DispatchArgs) { a.TailscaleImage = dispatchTailscaleImage }},
	{"frontDoorToolsImage", func(a *gcp.DispatchArgs) { a.FrontDoorToolsImage = dispatchToolsImage }},
}

var dispatchSandboxSignInGroup = []dispatchInput{
	{"signInClientId", func(a *gcp.DispatchArgs) { a.SignInClientId = "example-client-id" }},
	{"signInClientSecret", func(a *gcp.DispatchArgs) { a.SignInClientSecret = pulumi.String("example-client-secret") }},
	{"signInDomain", func(a *gcp.DispatchArgs) { a.SignInDomain = "example.com" }},
}

func setDispatchTailnetGroup(args *gcp.DispatchArgs) {
	for _, in := range dispatchSandboxTailnetGroup {
		if in.input == "tailnetIdentity" {
			continue
		}
		in.set(args)
	}
}

func TestDispatchPartialTailnetGroupNamesEveryMissingInput(t *testing.T) {
	t.Parallel()
	missingName := func(input string) string {
		switch input {
		case "tailnetAuthKey", "tailnetIdentity":
			return "tailnetAuthKey or tailnetIdentity"
		default:
			return input
		}
	}
	requireMissing := func(t *testing.T, err error, inputs []dispatchInput, set ...string) {
		t.Helper()
		var missing []string
		for _, in := range inputs {
			name := missingName(in.input)
			if !slices.Contains(missing, name) && !slices.ContainsFunc(set, func(input string) bool {
				return missingName(input) == name
			}) {
				missing = append(missing, name)
			}
		}
		require.ErrorContains(t, err, "unset: "+strings.Join(missing, ", ")+")")
	}
	for _, group := range []struct {
		name   string
		rest   func(*gcp.DispatchArgs)
		inputs []dispatchInput
	}{
		{"tailnet", nil, dispatchSandboxTailnetGroup},
		{"sign-in", setDispatchTailnetGroup, dispatchSandboxSignInGroup},
	} {
		for _, in := range group.inputs {
			t.Run(group.name+" "+in.input, func(t *testing.T) {
				args := dispatchSandboxArgs()
				if group.rest != nil {
					group.rest(args)
				}
				in.set(args)
				_, err := gcp.ResolveDispatch(args)
				require.Error(t, err)
				requireMissing(t, err, group.inputs, in.input)
				var refused *core.InputError
				require.ErrorAs(t, err, &refused)
				require.True(t, slices.ContainsFunc(group.inputs, func(other dispatchInput) bool {
					return other.input == refused.Input && missingName(other.input) != missingName(in.input)
				}), "the refusal is a core.InputError naming an input of the group still unset, not %s", refused.Input)
			})
		}
	}
	for _, row := range []struct {
		name  string
		input string
		group []dispatchInput
		setup func(*gcp.DispatchArgs)
		sets  []string
		want  string
	}{
		{
			name:  "tailnet tailnetDnsName malformed",
			input: "tailnetDnsName",
			group: dispatchSandboxTailnetGroup,
			setup: func(a *gcp.DispatchArgs) { a.TailnetDnsName = "example-tailnet.example.com" },
			sets:  []string{"tailnetDnsName"},
			want:  `tailnetDnsName "example-tailnet.example.com" must match`,
		},
		{
			name:  "tailnet tags malformed",
			input: "tags",
			group: dispatchSandboxTailnetGroup,
			setup: func(a *gcp.DispatchArgs) {
				a.TailnetDnsName = "example-tailnet.ts.net"
				a.Tags = []string{"example-dispatch"}
			},
			sets: []string{"tailnetDnsName", "tags"},
			want: `tags[0] "example-dispatch" must match`,
		},
		{
			name:  "tailnet tailscaleImage malformed",
			input: "tailscaleImage",
			group: dispatchSandboxTailnetGroup,
			setup: func(a *gcp.DispatchArgs) {
				a.TailnetDnsName = "example-tailnet.ts.net"
				a.Tags = []string{"tag:example-dispatch"}
				a.TailscaleImage = "example.invalid/tailscale:latest"
			},
			sets: []string{"tailnetDnsName", "tags", "tailscaleImage"},
			want: `tailscaleImage "example.invalid/tailscale:latest" must be pinned by digest`,
		},
		{
			name:  "tailnet frontDoorToolsImage malformed",
			input: "frontDoorToolsImage",
			group: dispatchSandboxTailnetGroup,
			setup: func(a *gcp.DispatchArgs) {
				a.TailnetDnsName = "example-tailnet.ts.net"
				a.Tags = []string{"tag:example-dispatch"}
				a.TailscaleImage = dispatchTailscaleImage
				a.FrontDoorToolsImage = "example.invalid/envoy:latest"
			},
			sets: []string{"tailnetDnsName", "tags", "tailscaleImage", "frontDoorToolsImage"},
			want: `frontDoorToolsImage "example.invalid/envoy:latest" must be pinned by digest`,
		},
		{
			name:  "sign-in signInDomain malformed",
			input: "signInDomain",
			group: dispatchSandboxSignInGroup,
			setup: func(a *gcp.DispatchArgs) {
				setDispatchTailnetGroup(a)
				a.SignInClientId = "example-client-id"
				a.SignInDomain = "Example.com"
			},
			sets: []string{"signInClientId", "signInDomain"},
			want: `signInDomain "Example.com" must be a lowercase DNS name`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchSandboxArgs()
			row.setup(args)
			_, err := gcp.ResolveDispatch(args)
			require.ErrorContains(t, err, row.want, "the refusal the value earns")
			requireInputError(t, err, row.input)
			requireMissing(t, err, row.group, row.sets...)
		})
	}
}
