//go:build unix

package natscallout

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

func TestEarlyFamilyCallout(t *testing.T) {
	families := []string{
		"notifications.envoy.mailbox.>", "notifications.envoy.agentinput.cut", "notifications.envoy.context.>",
		"notifications.envoy.retire.>", "notifications.envoy.list.>", "notifications.envoy.fanout.>", "notifications.envoy.authority.>",
		"notifications.envoy.deadletter.*.*", "notifications.envoy.deadletter.r.*.*",
		"notifications.envoy.catchup.witness", "notifications.envoy.catchup.visibility",
		"notifications.envoy.control.>", "notifications.envoy.hold.barrier", "notifications.envoy.brokerwake.>",
		"notifications.envoy.mark.*.*", "notifications.envoy.mark.owner.>", "notifications.envoy.ownerwake.>",
		"notifications.envoy.kept.session.>", "notifications.envoy.kept.daemon.>",
	}
	listenerWritten := []string{
		"notifications.envoy.kept.fence.>", "notifications.envoy.notice.>",
		"notifications.legion.*.wake", "private.*.notifications.legion.*.wake",
	}
	now := time.Now()
	inventory := fixtureInventory(t)
	_, userKey := testnats.User(t)
	issue := func(t *testing.T, deps Deps, services []config.NATSService, req Request) []string {
		t.Helper()
		req.Received = now
		decision, err := Decide(t.Context(), deps, services, req)
		require.NoError(t, err)
		req.UserNkey = userKey
		user, refused := admit(config.GlobalNATSAccount, inventory, natslevel.Newest(), req, decision, nil, now, nil)
		require.Nil(t, refused)
		return deniedPublishes(user)
	}
	for _, kind := range config.NATSServiceKinds() {
		phases := []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased}
		if kind == config.NATSOperator {
			phases = append(phases, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld)
		}
		for _, phase := range phases {
			t.Run(string(kind)+"/"+string(phase), func(t *testing.T) {
				entry := config.NATSService{Kind: kind, Account: inCluster(listenerAccount), AllProjects: true}
				switch kind {
				case config.NATSListener, config.NATSWebhookListener, config.NATSDispatch, config.NATSDispatchListener:
					entry.MachineID = "example-machine"
				case config.NATSEdgeListener:
					entry.MachineID, entry.AllProjects, entry.Projects = "example-machine", false, []string{"INFRA"}
				case config.NATSProofFrontier:
					entry.AllProjects, entry.Projects = false, []string{"INFRA"}
				}
				req := Request{User: entry.User(), Password: "listed", Received: now}
				if kind == config.NATSSessionWatch {
					req.ServerTags = []string{firstHoldTag}
				}
				denied := issue(t, Deps{
					Hold: protectedHold(t, phase),
					ServiceToken: serviceTokens(map[string]platformToken{
						"listed": {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
					}),
				}, []config.NATSService{entry}, req)
				switch kind {
				case config.NATSListener, config.NATSWebhookListener, config.NATSDispatch, config.NATSDispatchListener:
					require.Subset(t, denied, families)
				default:
					var own []string
					if kind == config.NATSEdgeListener {
						own = []string{"notifications.envoy.hold.barrier"}
					}
					for _, family := range families {
						require.Equal(t, slices.Contains(own, family), slices.Contains(denied, family), "%s's deny of %s", kind, family)
					}
				}
				for _, family := range listenerWritten {
					require.NotContains(t, denied, family)
				}
			})
		}
	}
	t.Run("session and ClickHouse", func(t *testing.T) {
		s := newSession(t, "ses_family", time.Hour)
		require.Empty(t, issue(t, Deps{Introspect: introspector(s)}, nil, s.request(t, "example-nonce")))
		issuer, public := newIssuer(t)
		token, _ := clickHouseJWT(t, issuer, now, now.Add(time.Hour))
		require.Empty(t, issue(t, Deps{ClickHouseIssuer: public}, nil, Request{User: natscred.ClickHouseUser, Password: token, Received: now}))
	})
}

func deniedPublishes(user *jwt.UserClaims) []string { return user.Pub.Deny }
