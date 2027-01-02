//go:build natslive

package logmove

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	moveAccount     = "system:serviceaccount:envoy:envoy-log-move"
	moveToken       = "the-token-of-the-job"
	storesAccount   = "system:serviceaccount:envoy:envoy-log-stores"
	storesToken     = "the-token-of-the-service"
	operatorAccount = "system:serviceaccount:envoy:operator"
	operatorToken   = "the-token-of-the-operator"
)

type renderedHubs struct {
	old, new  *testnats.Cluster
	adminSeed string
}

func startRenderedHubs(t *testing.T) *renderedHubs {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	render := func(step natslayout.Step, link *core.HubLink, users ...core.User) string {
		auth := core.Authorization{
			Users: append(users, core.User{
				Name: "auth", NKey: keys.ServicePublic, HasSeed: true, Kind: core.KindPermissions,
				Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
			}),
			Callout: &core.AuthCallout{Issuer: keys.IssuerPublic, XKey: keys.XKeyPublic, ServiceUser: "auth"},
			Layout:  step, Link: link,
		}
		text, err := auth.Render(nil)
		require.NoError(t, err)
		return text
	}
	replaced := func(text, was, is string) string {
		require.Equal(t, 1, strings.Count(text, was), "%q in the rendered file", was)
		return strings.Replace(text, was, is, 1)
	}
	linkSeed, linkKey := testnats.User(t)
	t.Setenv(natslayout.HubLinkSeedVariable, linkSeed)
	h := &renderedHubs{}

	startSeed, startKey := testnats.User(t)
	text := render(natslayout.StepNative, &core.HubLink{Key: linkKey})
	text = replaced(text, fmt.Sprintf("  port: %d\n", natslayout.HubLinkPort), "  port: -1\n")
	text = replaced(text, "\n  "+natslayout.JetStreamAccount+" {\n", fmt.Sprintf("\n  %s {\n    users: [{nkey: %s}]\n", natslayout.JetStreamAccount, startKey))
	text = replaced(text, "    auth_users: [", fmt.Sprintf("    auth_users: [%q, ", startKey))
	h.new = storeRoom.StartNamedCluster(t, "new-native", 3, text, startSeed)

	adminSeed, adminKey := testnats.User(t)
	h.adminSeed = adminSeed
	h.old = storeRoom.StartNamedCluster(t, "old", 3, render(natslayout.StepNone,
		&core.HubLink{NewServers: net.JoinHostPort("127.0.0.1", strconv.Itoa(varz(t, h.new.Servers[0]).LeafNode.Port))},
		core.User{
			Name: "admin", NKey: adminKey, HasSeed: true, Kind: core.KindPermissions,
			Publish: &core.Rules{Allow: []string{">"}}, Subscribe: &core.Rules{Allow: []string{nats.InboxPrefix + ">"}},
		}), adminSeed)
	awaitLinks(t, h.old)

	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: filepath.Join("..", ".."), Target: "./internal/testnats/cmd/calloutd"})
	seeds, tokens := t.TempDir(), t.TempDir()
	require.NoError(t, keys.WriteSeeds(seeds))
	for account, token := range map[string]string{moveAccount: moveToken, storesAccount: storesToken, operatorAccount: operatorToken} {
		require.NoError(t, os.WriteFile(filepath.Join(tokens, account), []byte(token), 0o600))
	}
	for set, native := range map[*testnats.Cluster]bool{h.old: false, h.new: true} {
		process := cmdtest.Start(t, "calloutd", exec.CommandContext(testwait.Context(t), binary, "-keys", seeds, "-nats", set.URL(), "-account", "$G", "-native="+strconv.FormatBool(native),
			"-streams-operator-made", "-service-tokens", tokens, "-services", "log-move/-/*="+moveAccount+" connection-cut/-/*="+moveAccount+" log-stores/-/*="+storesAccount+" operator/-/*="+operatorAccount))
		process.WaitForOutput(t, "calloutd: ready")
	}
	return h
}

func (h *renderedHubs) admin(t *testing.T, options ...nats.Option) Conn {
	t.Helper()
	return dial(t, h.old, append(options, testnats.SeedOption(t, h.adminSeed))...)
}

func (h *renderedHubs) operator(t *testing.T, stream string) Conn {
	t.Helper()
	return dial(t, h.new, nats.UserInfo(natslayout.OperatorUser(accountOf(stream)), operatorToken), nats.CustomInboxPrefix(natsgrant.OperatorInbox))
}

func dial(t *testing.T, to *testnats.Cluster, options ...nats.Option) Conn {
	t.Helper()
	conn, err := nats.Connect(to.URL(), append([]nats.Option{nats.MaxReconnects(-1), nats.ReconnectWait(50 * time.Millisecond)}, options...)...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return Conn{conn}
}
