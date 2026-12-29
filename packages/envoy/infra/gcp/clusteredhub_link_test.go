package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natslayout"
)

func oldHubLink() *gcp.ClusteredHubLinkArgs {
	return &gcp.ClusteredHubLinkArgs{Seed: &gcp.ClusteredHubLinkSeedArgs{SecretName: "envoy-hub-link", SecretKey: "seed"}}
}

func newHubLink() *gcp.ClusteredHubLinkArgs {
	return &gcp.ClusteredHubLinkArgs{PublicKey: keyHubLink, OldHub: &gcp.ClusteredHubLinkOldHubArgs{Namespace: "envoy-old", Name: "envoy-nats-old"}}
}

const keyHubLink = "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5"

// newHubArgs are a hub at the containment step whose one static user is the auth service's, as the new hub
// of the move is.
func newHubArgs(link *gcp.ClusteredHubLinkArgs) *gcp.ClusteredNatsHubArgs {
	args := containmentArgs()
	args.Users, args.SessionUser, args.HubLink = []gcp.NATSUserArgs{authServiceUser()}, nil, link
	return args
}

func TestAnOldHubsPodsTakeTheLinksSeedFromASecretThatMayGo(t *testing.T) {
	t.Parallel()
	plain := runClusteredHub(t, clusteredArgs())
	args := clusteredArgs()
	args.HubLink = oldHubLink()
	linked := runClusteredHub(t, args)
	values := chartValues(t, linked)
	env := values["container"].(map[string]any)["env"].(map[string]any)
	require.Equal(t, map[string]any{"valueFrom": map[string]any{"secretKeyRef": map[string]any{
		"name": "envoy-hub-link", "key": "seed", "optional": true,
	}}}, env["NATS_HUB_LINK_SEED"])
	delete(env, "NATS_HUB_LINK_SEED")
	require.Equal(t, chartValues(t, plain), values)
	require.Equal(t, clusteredPolicyRules(t, plain), clusteredPolicyRules(t, linked))
}

func TestANewHubIsClosedAndOpensTheLinksPortToTheOldHubsPodsAlone(t *testing.T) {
	t.Parallel()
	plain := runClusteredHub(t, newHubArgs(nil))
	linked := runClusteredHub(t, newHubArgs(newHubLink()))
	open, values := chartValues(t, plain), chartValues(t, linked)
	closed, err := natslayout.CloseHub(chartAuthConf(open), keyHubLink)
	require.NoError(t, err)
	require.Equal(t, closed, chartAuthConf(values))
	opened, err := natslayout.OpenHub(chartAuthConf(values))
	require.NoError(t, err)
	require.Equal(t, chartAuthConf(open), opened)

	service := values["service"].(map[string]any)
	require.Equal(t, []any{map[string]any{"op": "add", "path": "/spec/ports/-", "value": map[string]any{
		"name": "hub-link", "port": 7422.0, "targetPort": 7422.0, "appProtocol": "tcp",
	}}}, service["patch"])
	require.Equal(t, withoutKeys(open, authConfPath), withoutKeys(values, authConfPath, []string{"service", "patch"}), "the input changes more than the Service's ports and auth.conf")

	rule := map[string]any{
		"from": []any{map[string]any{
			"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "envoy-old"}},
			"podSelector": map[string]any{"matchLabels": map[string]any{
				"app.kubernetes.io/name": "nats", "app.kubernetes.io/instance": "envoy-nats-old", "app.kubernetes.io/component": "nats",
			}},
		}},
		"ports": []any{map[string]any{"port": 7422.0}},
	}
	rules := clusteredPolicyRules(t, linked)
	require.Contains(t, rules, rule)
	require.ElementsMatch(t, append(slices.Clone(clusteredPolicyRules(t, plain)), rule), rules)
}

func TestAHubLinkIsOneSideWithNamesThatKubernetesTakes(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		edit        func(l *gcp.ClusteredHubLinkArgs)
		input, want string
	}{
		"neither side":           {func(l *gcp.ClusteredHubLinkArgs) { *l = gcp.ClusteredHubLinkArgs{PublicKey: keyHubLink} }, "hubLink", "one side of the link"},
		"both sides":             {func(l *gcp.ClusteredHubLinkArgs) { *l = *newHubLink(); l.Seed = oldHubLink().Seed }, "hubLink", "one side of the link"},
		"a key on the old hub":   {func(l *gcp.ClusteredHubLinkArgs) { *l = *oldHubLink(); l.PublicKey = keyHubLink }, "hubLink", "one side of the link"},
		"no key":                 {func(l *gcp.ClusteredHubLinkArgs) { *l = *newHubLink(); l.PublicKey = "" }, "hubLink.publicKey", "no public user key"},
		"a curve key":            {func(l *gcp.ClusteredHubLinkArgs) { *l = *newHubLink(); l.PublicKey = calloutXKey }, "hubLink.publicKey", "no public user key"},
		"a Secret name":          {func(l *gcp.ClusteredHubLinkArgs) { *l = *oldHubLink(); l.Seed.SecretName = "hub_link" }, "hubLink.seed.secretName", `"hub_link" must be a DNS subdomain`},
		"a Secret key":           {func(l *gcp.ClusteredHubLinkArgs) { *l = *oldHubLink(); l.Seed.SecretKey = "a/b" }, "hubLink.seed.secretKey", `"a/b" must match`},
		"a namespace":            {func(l *gcp.ClusteredHubLinkArgs) { *l = *newHubLink(); l.OldHub.Namespace = "Envoy" }, "hubLink.oldHub.namespace", `"Envoy" must be a DNS label`},
		"a hub name":             {func(l *gcp.ClusteredHubLinkArgs) { *l = *newHubLink(); l.OldHub.Name = "" }, "hubLink.oldHub.name", `"" must be a DNS-1035 label`},
		"a hub of the same name": {func(l *gcp.ClusteredHubLinkArgs) { *l = *newHubLink(); l.OldHub.Name = "envoy-nats" }, "hubLink.oldHub.name", "two clusters of one name"},
	} {
		t.Run(name, func(t *testing.T) {
			args := newHubArgs(&gcp.ClusteredHubLinkArgs{})
			row.edit(args.HubLink)
			_, err := gcp.ResolveClusteredNatsHub(args)
			requireInputError(t, err, row.input)
			require.ErrorContains(t, err, row.want)
		})
	}
}

func TestANewHubThatLetsAClientInTakesNoLink(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		args *gcp.ClusteredNatsHubArgs
		want string
	}{
		"static clients": {containmentArgs(), "lets a client in at accounts.CLIENTS.users[0]"},
		"no accounts":    {privateClusteredHub(), "names no layout step"},
	} {
		t.Run(name, func(t *testing.T) {
			row.args.HubLink = newHubLink()
			_, err := gcp.ResolveClusteredNatsHub(row.args)
			requireInputError(t, err, "hubLink")
			require.ErrorContains(t, err, row.want)
		})
	}
}

func TestAHubLinkRefusesASeedWithoutEchoingIt(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for input, link := range map[string]*gcp.ClusteredHubLinkArgs{
		"hubLink.seed.secretName":  {Seed: &gcp.ClusteredHubLinkSeedArgs{SecretName: strings.ToLower(seed), SecretKey: "seed"}},
		"hubLink.seed.secretKey":   {Seed: &gcp.ClusteredHubLinkSeedArgs{SecretName: "envoy-hub-link", SecretKey: seed}},
		"hubLink.publicKey":        {PublicKey: seed, OldHub: newHubLink().OldHub},
		"hubLink.oldHub.namespace": {OldHub: &gcp.ClusteredHubLinkOldHubArgs{Namespace: strings.ToLower(seed), Name: "envoy-nats-old"}},
		"hubLink.oldHub.name":      {OldHub: &gcp.ClusteredHubLinkOldHubArgs{Namespace: "envoy", Name: strings.ToLower(seed)}},
	} {
		t.Run(strings.ReplaceAll(input, ".", "_"), func(t *testing.T) {
			args := clusteredArgs()
			args.HubLink = link
			_, err := gcp.ResolveClusteredNatsHub(args)
			require.EqualError(t, err, input+" holds an nkey seed (not echoed)")
			requireInputError(t, err, input)
		})
	}
}
