package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/accountgate"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natslayout"
)

const keyHubLink = "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5"

func oldHubLink(newServers string) *gcp.ClusteredHubLinkArgs {
	return &gcp.ClusteredHubLinkArgs{Seed: &gcp.ClusteredHubLinkSeedArgs{SecretName: "envoy-hub-link", SecretKey: "seed"}, NewServers: newServers}
}

func newHubLink() *gcp.ClusteredHubLinkArgs {
	return &gcp.ClusteredHubLinkArgs{PublicKey: keyHubLink, OldHub: &gcp.ClusteredHubLinkOldHubArgs{Namespace: "envoy-old", Name: "envoy-nats-old"}}
}

func newServersArgs() *gcp.ClusteredNatsHubArgs {
	args := accountLayoutArgs()
	args.AccountLayout, args.Users, args.SessionUser = string(natslayout.StepNative), []gcp.NATSUserArgs{authServiceUser()}, nil
	return args
}

func linkedArgs(args *gcp.ClusteredNatsHubArgs, link *gcp.ClusteredHubLinkArgs) *gcp.ClusteredNatsHubArgs {
	args.HubLink = link
	return args
}

// The seed comes first, in a deploy of its own that starts the pods again. The new servers' address then changes
// auth.conf alone, which the servers take by a reload. A login level makes that file name itself.
func TestAnOldHubTakesTheLinksSeedAndThenTheNewServers(t *testing.T) {
	t.Parallel()
	for name, level := range map[string]*int{"without a login level": nil, "with a login level": pulumi.IntRef(1)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireTheSeedAndThenTheNewServers(t, func() *gcp.ClusteredNatsHubArgs {
				args := accountLayoutArgs()
				args.LoginLevel = level
				return args
			})
		})
	}
}

func requireTheSeedAndThenTheNewServers(t *testing.T, args func() *gcp.ClusteredNatsHubArgs) {
	t.Helper()
	plain := runClusteredHub(t, args())
	seeded := runClusteredHub(t, linkedArgs(args(), oldHubLink("")))
	linked := runClusteredHub(t, linkedArgs(args(), oldHubLink("envoy-new-nats.envoy-new.svc.cluster.local:7422")))

	withSeed, withServers := chartValues(t, seeded), chartValues(t, linked)
	require.Contains(t, chartAuthConf(withServers), `"$JS.OLD.API.>": "$JS.API.>"`)
	require.Contains(t, chartAuthConf(withServers), `url: "nats-leaf://envoy-new-nats.envoy-new.svc.cluster.local:7422"`)
	require.Equal(t, withoutKeys(withSeed, authConfPath), withoutKeys(withServers, authConfPath), "the new servers' address starts the pods again")

	env := withSeed["container"].(map[string]any)["env"].(map[string]any)
	require.Equal(t, map[string]any{"valueFrom": map[string]any{"secretKeyRef": map[string]any{
		"name": "envoy-hub-link", "key": "seed", "optional": true,
	}}}, env["NATS_HUB_LINK_SEED"])
	delete(env, "NATS_HUB_LINK_SEED")
	require.Equal(t, withoutKeys(chartValues(t, plain), authConfPath), withSeed)
	require.Equal(t, clusteredPolicyRules(t, plain), clusteredPolicyRules(t, linked))
}

func TestANewHubOpensTheLinksPortToTheOldHubsPodsAlone(t *testing.T) {
	t.Parallel()
	plain := runClusteredHub(t, newServersArgs())
	linked := runClusteredHub(t, linkedArgs(newServersArgs(), newHubLink()))
	require.NotContains(t, resolvedAuthConf(t, newServersArgs()), "HUB_LINK")
	file := resolvedAuthConf(t, linkedArgs(newServersArgs(), newHubLink()))
	require.Contains(t, file, "\n  HUB_LINK {\n")
	require.Contains(t, file, "leafnodes {\n  port: 7422\n")
	without, values := chartValues(t, plain), chartValues(t, linked)
	require.Equal(t, []any{map[string]any{"op": "add", "path": "/spec/ports/-", "value": map[string]any{
		"name": "hub-link", "port": 7422.0, "targetPort": 7422.0, "appProtocol": "tcp",
	}}}, values["service"].(map[string]any)["patch"])
	hash := []string{"statefulSet", "merge", "metadata", "annotations", accountgate.ChartValuesAnnotation}
	require.Equal(t, withoutKeys(without, []string{"podTemplate"}, hash), withoutKeys(values, []string{"podTemplate"}, hash, []string{"service", "patch"}), "the input changes more than the Service's ports and the files of the pods")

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
	old, next := clusteredArgs, newServersArgs
	for name, row := range map[string]struct {
		hub         func() *gcp.ClusteredNatsHubArgs
		link        *gcp.ClusteredHubLinkArgs
		edit        func(l *gcp.ClusteredHubLinkArgs)
		input, want string
	}{
		"neither side":                {next, newHubLink(), func(l *gcp.ClusteredHubLinkArgs) { l.OldHub = nil }, "hubLink", "one side of the link"},
		"both sides":                  {next, newHubLink(), func(l *gcp.ClusteredHubLinkArgs) { l.Seed = oldHubLink("").Seed }, "hubLink", "one side of the link"},
		"a key on the old hub":        {old, oldHubLink(""), func(l *gcp.ClusteredHubLinkArgs) { l.PublicKey = keyHubLink }, "hubLink", "one side of the link"},
		"an address on the new hub":   {next, newHubLink(), func(l *gcp.ClusteredHubLinkArgs) { l.NewServers = "new:7422" }, "hubLink", "one side of the link"},
		"the old side on a new hub":   {next, oldHubLink("new:7422"), func(*gcp.ClusteredHubLinkArgs) {}, "hubLink", "are the new ones"},
		"the new side on an old hub":  {old, newHubLink(), func(*gcp.ClusteredHubLinkArgs) {}, "hubLink", "are the old ones"},
		"an address without its port": {old, oldHubLink("new"), func(*gcp.ClusteredHubLinkArgs) {}, "hubLink", "host and port"},
		"no key":                      {next, newHubLink(), func(l *gcp.ClusteredHubLinkArgs) { l.PublicKey = "" }, "hubLink.publicKey", "no public user key"},
		"a curve key":                 {next, newHubLink(), func(l *gcp.ClusteredHubLinkArgs) { l.PublicKey = calloutXKey }, "hubLink.publicKey", "no public user key"},
		"a Secret name":               {old, oldHubLink(""), func(l *gcp.ClusteredHubLinkArgs) { l.Seed.SecretName = "hub_link" }, "hubLink.seed.secretName", `"hub_link" must be a DNS subdomain`},
		"a Secret key":                {old, oldHubLink(""), func(l *gcp.ClusteredHubLinkArgs) { l.Seed.SecretKey = "a/b" }, "hubLink.seed.secretKey", `"a/b" must match`},
		"a namespace":                 {next, newHubLink(), func(l *gcp.ClusteredHubLinkArgs) { l.OldHub.Namespace = "Envoy" }, "hubLink.oldHub.namespace", `"Envoy" must be a DNS label`},
		"a hub name":                  {next, newHubLink(), func(l *gcp.ClusteredHubLinkArgs) { l.OldHub.Name = "" }, "hubLink.oldHub.name", `"" must be a DNS-1035 label`},
		"a hub of the same name":      {next, newHubLink(), func(l *gcp.ClusteredHubLinkArgs) { l.OldHub.Name = "envoy-nats" }, "hubLink.oldHub.name", "two clusters of one name"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row.edit(row.link)
			_, err := gcp.ResolveClusteredNatsHub(linkedArgs(row.hub(), row.link))
			requireInputError(t, err, row.input)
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
		"hubLink.newServers":       oldHubLink(seed),
		"hubLink.publicKey":        {PublicKey: seed, OldHub: newHubLink().OldHub},
		"hubLink.oldHub.namespace": {OldHub: &gcp.ClusteredHubLinkOldHubArgs{Namespace: strings.ToLower(seed), Name: "envoy-nats-old"}},
		"hubLink.oldHub.name":      {OldHub: &gcp.ClusteredHubLinkOldHubArgs{Namespace: "envoy", Name: strings.ToLower(seed)}},
	} {
		t.Run(strings.ReplaceAll(input, ".", "_"), func(t *testing.T) {
			t.Parallel()
			_, err := gcp.ResolveClusteredNatsHub(linkedArgs(clusteredArgs(), link))
			require.EqualError(t, err, input+" holds an nkey seed (not echoed)")
			requireInputError(t, err, input)
		})
	}
}
