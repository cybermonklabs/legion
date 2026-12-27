package envoybus

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPrivateProjectConnectionUsesItsConfiguredInbox(t *testing.T) {
	t.Parallel()
	const prefix = "_INBOX_envoy.dispatch.host%2Eexample"
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{prefix + ".>"}},
	}})
	admin := testnats.Connect(t, hub.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	require.NoError(t, bustest.ProvisionPrivateProjects(js, 1))
	writer, err := ConnectPrivateProjects(t.Name(), []string{hub.URL()}, testnats.SeedOnly(seed), prefix)
	require.NoError(t, err)
	defer writer.Close()
	testwait.Eventually(t, "the writer connection", writer.Connected)
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
	defer cancel()
	_, err = writer.Sync(ctx, func(context.Context) ([]string, error) { return []string{"PRIV"}, nil })
	require.NoError(t, err)
	kv, err := js.KeyValue(bus.PrivateProjectsBucket)
	require.NoError(t, err)
	_, err = kv.Get("PRIV")
	require.NoError(t, err)
	control, err := ConnectPrivateProjects(t.Name()+"/control", []string{hub.URL()}, testnats.SeedOnly(seed), "")
	require.NoError(t, err)
	defer control.Close()
	testwait.Eventually(t, "the control connection", control.Connected)
	request, done := context.WithTimeout(testwait.Context(t), 100*time.Millisecond)
	defer done()
	_, err = control.Sync(request, func(context.Context) ([]string, error) { return []string{"OTHER"}, nil })
	require.Error(t, err)
}
