//go:build unix

package natscallout

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

var connectionCut = natslayout.Occupant{Kind: natsgrant.KindConnectionCut, User: natscred.ConnectionCutUser}

// connectionCutGrant is written by hand apart from natsgrant.ConnectionCut, which Decide answers with.
var connectionCutGrant = natsgrant.Permissions{
	Publish:   []string{"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.*.KICK"},
	Subscribe: []string{"_INBOX_envoy._connection_cut.>"},
}

type tokenReader string

func (r tokenReader) Read() (string, error) { return string(r), nil }

func TestTheConnectionCutLoginIsRefusedOnlyWhileTheHoldReadsHeld(t *testing.T) {
	t.Parallel()
	inPhase := func(phase natsgrant.OperatorPhase) func(*testing.T, *placementRig) {
		return func(t *testing.T, r *placementRig) { r.setPhase(t, phase) }
	}
	for name, row := range map[string]struct {
		set  func(t *testing.T, r *placementRig)
		held bool
	}{
		"released":  {set: inPhase(natsgrant.OperatorPhaseReleased)},
		"prepare":   {set: inPhase(natsgrant.OperatorPhasePrepare)},
		"no-answer": {set: func(_ *testing.T, r *placementRig) { r.hold.set(holdAnswer{err: errors.New("no answer")}) }},
		"no-row":    {set: func(_ *testing.T, r *placementRig) { r.hold.set(holdAnswer{}) }},
		"not-read":  {set: func(_ *testing.T, r *placementRig) { r.deps.Hold = nil }},
		"held":      {set: inPhase(natsgrant.OperatorPhaseHeld), held: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSConnectionCut)
			row.set(t, r)
			for _, tags := range [][]string{nil, {firstHoldTag}, {containmentTag}, {natsgrant.PrivateProjectsServerTag}} {
				if row.held {
					r.refusedAs(t, "connection_cut_held", connectionCut, tags...)
					continue
				}
				decision, user, refused := r.placed(t, connectionCut, tags...)
				require.Nil(t, refused, "from a server tagged %q", tags)
				require.Equal(t, "$SYS", user.Audience, "from a server tagged %q", tags)
				require.Equal(t, connectionCutGrant, decision.Grant, "from a server tagged %q", tags)
				require.Equal(t, r.services[0].Name(), user.Name)
			}
		})
	}
}

// On a hub with Legion projects, as the service starts it (hubDeps gives the service the projects of
// BROKER_NATS_LEGION_PROJECTS), the connection-cut login gets the grant written by hand above.
func TestTheConnectionCutLoginOnAHubWithLegionProjectsGetsItsOwnGrant(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-ns:example-connection-cut"
	services, err := config.ParseNATSServices("connection-cut/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	now := time.Now()
	deps := hubDeps(Settings{Protected: protectedInventory(t, []string{"INFRA", "AB2"}, []string{"example-machine"})},
		Deps{ServiceToken: serviceTokens(map[string]platformToken{"cut": {account: account, issued: now, expiry: now.Add(time.Hour)}})})
	require.NotEmpty(t, deps.legionProjects, "the hub has no Legion projects")
	decision, err := Decide(t.Context(), deps, services, Request{User: services[0].User(), Password: "cut", Received: now})
	require.NoError(t, err)
	require.Equal(t, connectionCutGrant, decision.Grant)
	require.Equal(t, services[0].Name(), decision.Name)
}

// The hold has no row here until the last step, so nothing but the operator and this login is let in.
func TestTheConnectionCutLoginListsAndEndsConnectionsOnAServer(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	r := newPlacementRig(t, config.NATSConnectionCut, config.NATSOperator)
	settings := serviceSettings(t, url, keys)
	settings.Services = r.services
	registry := metrics.New()
	deps := r.deps
	deps.Metrics = NewMetrics(registry)
	startServiceWith(t, settings, deps, Decide)
	login, _ := natscred.ConnectionCut(tokenReader(string(config.NATSConnectionCut) + "-token"))

	cut := connectWith(t, url, login, natsgrant.ConnectionCutInbox)
	require.Equal(t, "$SYS", testnats.ConnAccount(t, cut.Conn))
	ended := make(chan struct{})
	other, err := nats.Connect(url, nats.UserInfo(natscred.ServiceUser, string(config.NATSOperator)+"-token"),
		nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect(), nats.ClosedHandler(func(*nats.Conn) { close(ended) }))
	require.NoError(t, err)
	t.Cleanup(other.Close)
	cid, err := other.GetClientID()
	require.NoError(t, err)

	ctx := testnats.Context(t)
	answer, err := cut.RequestWithContext(ctx, "$SYS.REQ.SERVER.PING.CONNZ", []byte(`{"auth":true,"limit":1024}`))
	require.NoError(t, err)
	var list server.ServerAPIConnzResponse
	require.NoError(t, json.Unmarshal(answer.Data, &list))
	require.NotNil(t, list.Data, "%s", answer.Data)
	var listed []uint64
	for _, connection := range list.Data.Conns {
		if connection.AuthorizedUser == "operator/"+placementAccountOf(config.NATSOperator) {
			listed = append(listed, connection.Cid)
		}
	}
	require.Equal(t, []uint64{cid}, listed, "%s", answer.Data)
	_, err = cut.RequestWithContext(ctx, "$SYS.REQ.SERVER."+list.Server.ID+".KICK", fmt.Appendf(nil, `{"cid":%d}`, cid))
	require.NoError(t, err)
	testwait.Receive(t, "the connection that was ended to close", ended)

	for _, subject := range []string{"$SYS.REQ.SERVER." + list.Server.ID + ".LDM", "$SYS.REQ.SERVER.PING.ACCOUNTZ", "$SYS.REQ.SERVER.PING.JSZ", "notifications.example"} {
		require.NoError(t, cut.Publish(subject, nil))
		cut.errs.await(t, fmt.Sprintf("Permissions Violation for Publish to %q", subject))
	}
	_, err = cut.SubscribeSync("$SYS.ACCOUNT.>")
	require.NoError(t, err)
	cut.errs.await(t, `Permissions Violation for Subscription to "$SYS.ACCOUNT.>"`)

	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	again, err := nats.Connect(url, login, nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())
	if err == nil {
		again.Close()
	}
	require.ErrorIs(t, err, nats.ErrAuthorization)
	testwait.Eventually(t, "the refusal to be counted", func() bool { return refusedFor(t, registry, "connection_cut_held") == 1 })
}
