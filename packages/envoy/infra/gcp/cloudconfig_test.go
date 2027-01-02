package gcp_test

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/natsgrant"
)

var updateHubGoldens = flag.Bool("update-hub-goldens", false, "rewrite the VM cloud-config golden")

// If this test fails because it is brittle, delete it.
func TestCloudConfigParsesBackIntoTheSameDocument(t *testing.T) {
	t.Parallel()
	doc, text, err := gcp.CloudConfigOf(exampleArgs())
	require.NoError(t, err)
	if *updateHubGoldens {
		require.NoError(t, os.WriteFile(filepath.Join("testdata", "cloud-config.golden"), []byte(text), 0o644))
	}
	golden := readGolden(t, "cloud-config.golden")
	require.True(t, strings.HasPrefix(golden, "#cloud-config\n"))

	var parsed gcp.CloudConfig
	decoder := yaml.NewDecoder(bytes.NewReader([]byte(golden)))
	decoder.KnownFields(true)
	require.NoError(t, decoder.Decode(&parsed))
	require.Equal(t, doc, parsed)
}

func fileOf(t *testing.T, doc gcp.CloudConfig, path string) string {
	t.Helper()
	for _, f := range doc.WriteFiles {
		if f.Path == path {
			return f.Content
		}
	}
	t.Fatalf("the cloud-config writes no %s", path)
	return ""
}

// If this test fails because it is brittle, delete it.
func TestCloudConfigOpensTheHostFirewallToTheHealthChecksAndTheTailnet(t *testing.T) {
	t.Parallel()
	doc, _, err := gcp.CloudConfigOf(exampleArgs())
	require.NoError(t, err)

	firewall := fileOf(t, doc, "/etc/systemd/system/nats-firewall.service")
	for _, rule := range []string{
		"INPUT -p tcp -s 130.211.0.0/22,35.191.0.0/16 --dport 8222 -j ACCEPT",
		"INPUT -i tailscale0 -p tcp --dport 4222 -j ACCEPT",
	} {
		require.Contains(t, firewall, "\nExecStart=/bin/sh -c '/sbin/iptables -w -C "+rule+" || /sbin/iptables -w -A "+rule+"'\n")
	}
	require.Equal(t, 2, strings.Count(firewall, "\nExecStart="), "the unit opens nothing else")
	nats := fileOf(t, doc, "/etc/systemd/system/nats.service")
	require.Contains(t, nats, "\nWants=network-online.target nats-firewall.service\n")
	require.Contains(t, nats, "\nAfter=docker.service network-online.target nats-firewall.service\n")
}

// If this test fails because it is brittle, delete it.
func TestCloudConfigNatsConfigurationWithUsersAlone(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	args.Listener, args.SessionUser = nil, nil
	doc, _, err := gcp.CloudConfigOf(args)
	require.NoError(t, err)

	conf := fileOf(t, doc, "/etc/nats/nats-server.conf")
	require.NotContains(t, conf, "no_auth_user")
	require.NotContains(t, conf, keyListener)
	require.Contains(t, conf, keyA)
}

// If this test fails because it is brittle, delete it.
func TestCloudConfigUnitsFollowTheHostnameTagsAndImages(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	args.Hostname = "other-hub"
	args.ProtectedConsumers.ListenerMachineIDs[0] = args.Hostname
	args.Tags = []string{"tag:example-host", "tag:example-hub"}
	args.NatsImage = strings.Replace(natsImage, "example.invalid/nats", "example.invalid/other-nats", 1)
	args.TailscaleImage = strings.Replace(tailscaleImage, "example.invalid/tailscale", "example.invalid/other-tailscale", 1)
	doc, _, err := gcp.CloudConfigOf(args)
	require.NoError(t, err)

	require.Contains(t, fileOf(t, doc, "/etc/systemd/system/fetch-tailnet-key.service"),
		"\nExecStart=/etc/envoy/fetch-secret /run/envoy/tailnet-auth-key other-hub-tailnet-auth-key\n")
	tailscaled := fileOf(t, doc, "/etc/systemd/system/tailscaled.service")
	require.Contains(t, tailscaled, " -e TS_HOSTNAME=other-hub ")
	require.Contains(t, tailscaled, " -e TS_EXTRA_ARGS=--advertise-tags=tag:example-host,tag:example-hub "+args.TailscaleImage+"\n")
	nats := fileOf(t, doc, "/etc/systemd/system/nats.service")
	require.Contains(t, nats, ":ro "+args.NatsImage+" -c /etc/nats/nats-server.conf -js --store_dir /data -m 8222 --server_name other-hub\n")
	listener := fileOf(t, doc, "/etc/systemd/system/envoy-listener.service")
	require.Contains(t, listener, " -e ENVOY_MACHINE_ID=other-hub ",
		"the listener runs as the hub's machine, whose durable and queue its user's grant names")
	require.Contains(t, listener, "\nExecStartPre=/etc/envoy/listener-seed-env /run/envoy/listener.env "+listenerSeed+"\n")
}

// If this test fails because it is brittle, delete it.
func TestCloudConfigRunsTheListenerBehindTailscaleServe(t *testing.T) {
	t.Parallel()
	doc, _, err := gcp.CloudConfigOf(exampleArgs())
	require.NoError(t, err)

	listener := fileOf(t, doc, "/etc/systemd/system/envoy-listener.service")
	require.Contains(t, listener, " --env-file /run/envoy/listener.env ")
	require.Contains(t, listener, " -e ENVOY_LISTEN_HOST=127.0.0.1 ")
	require.Contains(t, listener, " -e NATS_URLS=nats://127.0.0.1:4222 ")
	require.NotContains(t, listener, "ENVOY_ALLOW_REMOTE_NATS")
	require.NotContains(t, listener, "NATS_NKEY_SEED", "the seed reaches the listener through the env file alone")
	require.Contains(t, listener, "\nAfter=docker.service network-online.target nats.service\n")
	require.Contains(t, listener, "\nTimeoutStartSec=600\n")
	require.Equal(t, "systemctl start envoy-listener.service", doc.Runcmd[len(doc.Runcmd)-1],
		"the listener starts after NATS")

	require.JSONEq(t, `{"TCP":{"9020":{"TCPForward":"127.0.0.1:9020"}}}`, fileOf(t, doc, "/etc/tailscale-serve/serve.json"))
	tailscaled := fileOf(t, doc, "/etc/systemd/system/tailscaled.service")
	require.Contains(t, tailscaled, " -v /etc/tailscale-serve:/etc/tailscale-serve:ro ")
	require.Contains(t, tailscaled, " -e TS_SERVE_CONFIG=/etc/tailscale-serve/serve.json ")
}

// If this test fails because it is brittle, delete it.
func TestCloudConfigServesTheHubsTailnetNameAndEveryFurtherAllowedHost(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	own := core.TailnetHostName(args.Hostname, args.TailnetDnsName)
	doc, _, err := gcp.CloudConfigOf(args)
	require.NoError(t, err)
	require.Contains(t, fileOf(t, doc, "/etc/systemd/system/envoy-listener.service"),
		" -e ENVOY_ALLOWED_HOSTS="+own+" ")

	args.Listener.AllowedHosts = []string{"hub.example.com", "192.0.2.7"}
	doc, _, err = gcp.CloudConfigOf(args)
	require.NoError(t, err)
	require.Contains(t, fileOf(t, doc, "/etc/systemd/system/envoy-listener.service"),
		" -e ENVOY_ALLOWED_HOSTS="+own+",hub.example.com,192.0.2.7 ")
}

// If this test fails because it is brittle, delete it.
func TestCloudConfigRendersTheListenersBrokerCheck(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	_, unset, err := gcp.CloudConfigOf(args)
	require.NoError(t, err)
	require.Equal(t, readGolden(t, "cloud-config.golden"), unset)
	for _, name := range brokerCheckVars {
		require.NotContains(t, unset, name, "a hub that sets no broker check renders none of it")
	}

	args.Listener.AgentSecretsUrl = "https://example-broker.internal.example"
	args.Listener.AgentSecretsAudience = "example-broker-audience"
	args.Listener.PublicUrl = "http://example-hub.example-tailnet.ts.net:9020"
	doc, text, err := gcp.CloudConfigOf(args)
	require.NoError(t, err)
	rendered := " -e ENVOY_AGENT_SECRETS_URL=https://example-broker.internal.example" +
		" -e ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE=example-broker-audience" +
		" -e ENVOY_PUBLIC_URL=http://example-hub.example-tailnet.ts.net:9020"
	require.Contains(t, fileOf(t, doc, "/etc/systemd/system/envoy-listener.service"),
		" -e NATS_URLS=nats://127.0.0.1:4222"+rendered+" example.invalid/envoy@sha256:")
	require.Equal(t, readGolden(t, "cloud-config.golden"), strings.Replace(text, rendered, "", 1),
		"the broker check is all that is new in the document")
}

var brokerCheckVars = []string{"ENVOY_AGENT_SECRETS_URL", "ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE", "ENVOY_PUBLIC_URL"}

// If this test fails because it is brittle, delete it.
func TestCloudConfigWithoutAListenerClearsTailscaleServe(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	args.Listener = nil
	doc, _, err := gcp.CloudConfigOf(args)
	require.NoError(t, err)

	for _, f := range doc.WriteFiles {
		require.NotContains(t, []string{
			"/etc/systemd/system/envoy-listener.service", "/etc/envoy/listener-seed-env",
		}, f.Path)
	}
	require.NotContains(t, doc.Runcmd, "systemctl start envoy-listener.service")
	require.JSONEq(t, `{}`, fileOf(t, doc, "/etc/tailscale-serve/serve.json"))
	tailscaled := fileOf(t, doc, "/etc/systemd/system/tailscaled.service")
	require.Contains(t, tailscaled, " -v /etc/tailscale-serve:/etc/tailscale-serve:ro ")
	require.Contains(t, tailscaled, " -e TS_SERVE_CONFIG=/etc/tailscale-serve/serve.json ")
}

func TestCloudConfigNatsConfigurationIsCoresRenderingOfTheUsers(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	pc, err := natsgrant.NewProtectedConsumers(args.ProtectedConsumers.Projects, args.ProtectedConsumers.ListenerMachineIDs)
	require.NoError(t, err)
	kindGrant := func(kind core.UserKind, machineID string) core.Permissions {
		grant, ok := core.KindGrant(kind, machineID, false)
		require.True(t, ok, "%s has no grant", kind)
		return grant
	}
	users := make([]core.User, 0, len(args.Users)+2)
	for _, row := range []struct {
		user  gcp.NATSUserArgs
		grant core.Permissions
	}{
		{args.Users[0], core.WithProtectedConsumerDenies(kindGrant(core.KindHost, "example-host-a"), pc, natsgrant.ListenerPairOwner("example-host-a"))},
		{args.Users[1], core.Permissions{Publish: *args.Users[1].Permissions.Publish.Core(), Subscribe: *args.Users[1].Permissions.Subscribe.Core()}},
		{args.Users[2], core.WithProtectedConsumerDenies(kindGrant(core.KindDispatch, "example-dispatch"), pc, natsgrant.DispatchOwner("example-dispatch"))},
		{args.Users[3], core.WithProtectedConsumerDenies(kindGrant(core.KindListenerHost, "example-listener-a"), pc, natsgrant.SessionListenerOwner("example-listener-a"))},
		{args.Users[4], core.Permissions{Publish: *args.Users[4].Permissions.Publish.Core(), Subscribe: *args.Users[4].Permissions.Subscribe.Core()}},
	} {
		users = append(users, core.User{Name: row.user.Name, NKey: row.user.NKey,
			Publish: &row.grant.Publish, Subscribe: &row.grant.Subscribe, HasSeed: true})
	}
	listener := core.WithProtectedConsumerDenies(kindGrant(core.KindListener, args.Hostname), pc, natsgrant.SessionListenerOwner(args.Hostname))
	session := core.SessionPermissions()
	users = append(users,
		core.User{Name: args.Hostname, NKey: keyListener, Publish: &listener.Publish, Subscribe: &listener.Subscribe, HasSeed: true, Label: "listener"},
		core.User{Name: args.SessionUser.Name, NKey: keySessions, Publish: &session.Publish, Subscribe: &session.Subscribe, Label: "sessionUser"},
	)
	want, err := (core.Authorization{Users: users, NoAuthUser: args.SessionUser.Name, Callout: args.AuthCallout.Core()}).Render([]string{"Rendered by envoy-infra. Public keys only."})
	require.NoError(t, err)
	got, err := gcp.NatsHubAuthConf(args)
	require.NoError(t, err)
	require.Equal(t, want, got)
}
