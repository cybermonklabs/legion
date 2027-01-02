//go:build unix

package natscallout

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

var (
	roleMove       = natslayout.Occupant{Kind: natsgrant.KindRoleMove, User: natscred.RoleMoveUser}
	roleMoveCensus = natslayout.Occupant{Kind: natsgrant.KindRoleMove, User: natscred.RoleMoveCensusUser}
)

// roleMoveCensusGrant is written by hand apart from natsgrant.RoleMoveCensus, which Decide answers with.
var roleMoveCensusGrant = natsgrant.Permissions{
	Publish:   []string{"$SYS.REQ.SERVER.PING.CONNZ"},
	Subscribe: []string{"_INBOX_envoy.role-move.census.>"},
}

func TestTheTwoLoginsOfTheRoleMoveArePlacedOnTodaysServersAlone(t *testing.T) {
	t.Parallel()
	for name, operatorMade := range map[string]bool{"streams-operator-made": true, "streams-made-by-programs": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSRoleMove, config.NATSRoleStorage, config.NATSConnectionCut)
			r.setPhase(t, natsgrant.OperatorPhaseReleased)
			r.deps.StreamsOperatorMade = operatorMade
			for _, row := range []struct {
				account string
				tags    []string
			}{
				{placementAccount, nil},
				{placementAccount, []string{natsgrant.PrivateProjectsServerTag}},
				{"ROLE", []string{firstHoldTag}},
				{"ROLE", []string{containmentTag}},
			} {
				require.Equal(t, row.account, r.account(t, roleMove, row.tags...), "from a server tagged %q", row.tags)
				decision, user, refused := r.placed(t, roleMoveCensus, row.tags...)
				require.Nil(t, refused, "from a server tagged %q", row.tags)
				require.Equal(t, "$SYS", user.Audience, "from a server tagged %q", row.tags)
				require.Equal(t, roleMoveCensusGrant, decision.Grant, "from a server tagged %q", row.tags)
				require.Equal(t, r.services[0].Name(), user.Name)
			}
			for _, kind := range []string{natsgrant.KindRoleStorage, natsgrant.KindConnectionCut} {
				r.refusedAs(t, "service_not_listed", natslayout.Occupant{Kind: kind, User: natscred.RoleMoveCensusUser})
			}
			r.deps.NeedsLayout = true
			for _, occupant := range []natslayout.Occupant{roleMove, roleMoveCensus} {
				r.refusedAs(t, "no_account", occupant, nativeTag)
			}
		})
	}
}

func startRoleMoveRig(t *testing.T) (url string) {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	url = testnats.StartWithCallout(t, keys)
	r := newPlacementRig(t, config.NATSRoleMove)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	settings := serviceSettings(t, url, keys)
	settings.Services = r.services
	startServiceWith(t, settings, r.deps, Decide)
	return url
}

// requireRefused has the server itself refuse each publish and each subscribe of a login.
func requireRefused(t *testing.T, login *operatorConn, publishes, subscribes []string) {
	t.Helper()
	for _, subject := range publishes {
		require.NoError(t, login.Publish(subject, nil))
		login.errs.await(t, fmt.Sprintf("Permissions Violation for Publish to %q", subject))
	}
	for _, subject := range subscribes {
		_, err := login.SubscribeSync(subject)
		require.NoError(t, err)
		login.errs.await(t, fmt.Sprintf("Permissions Violation for Subscription to %q", subject))
	}
}

func TestTheRoleMoveLoginReadsTheStateOfItsStoresAndNothingElse(t *testing.T) {
	t.Parallel()
	url := startRoleMoveRig(t)
	login, _ := natscred.RoleMove(tokenReader(string(config.NATSRoleMove) + "-token"))
	mover := connectWith(t, url, login, natsgrant.RoleMoveInbox)
	require.Equal(t, config.GlobalNATSAccount, testnats.ConnAccount(t, mover.Conn))
	const leases = "KV_envoy_role_leases"
	stores := []string{"KV_envoy_known_sessions", leases, "KV_envoy_role_succession", "KV_envoy_role_outcomes",
		"ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3"}
	for _, stream := range stores {
		answer, err := mover.RequestWithContext(testnats.Context(t), "$JS.API.STREAM.INFO."+stream, nil)
		require.NoError(t, err, stream)
		var info struct {
			Error struct {
				Code int `json:"err_code"`
			} `json:"error"`
		}
		require.NoError(t, json.Unmarshal(answer.Data, &info))
		require.Equal(t, int(server.JSStreamNotFoundErr), info.Error.Code, "%s: %s", stream, answer.Data)
	}
	var refused []string
	for _, stream := range stores {
		for _, call := range []string{"STREAM.MSG.GET.", "DIRECT.GET.", "STREAM.PURGE.", "STREAM.MSG.DELETE.", "STREAM.DELETE.", "STREAM.CREATE.", "STREAM.UPDATE.", "CONSUMER.CREATE.", "CONSUMER.LIST."} {
			refused = append(refused, "$JS.API."+call+stream)
		}
	}
	requireRefused(t, mover, append(refused,
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.INFO.ENVOY_MAILBOXES", "$JS.API.STREAM.INFO.KV_envoy_roles", "$JS.API.STREAM.INFO.KV_envoy_role_groups",
		"$JS.API.STREAM.LIST", "$JS.API.STREAM.NAMES", "$JS.API.INFO",
		"$KV.envoy_role_leases.ACME.reviewer", "$KV.envoy_role_leases.cutoff.small-0", "$KV.envoy_known_sessions.ses_a", "$KV.envoy_role_groups.group.small",
		"notifications.envoy.mailbox.role.0.ACME.reviewer.c1", "notifications.envoy.kept.cutoff.small-0", "notifications.agent.ses_a",
		"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.USER.INFO",
	), []string{"notifications.>", "$KV.envoy_role_leases.>", "_INBOX.>", "_INBOX_envoy.role-storage.service.roleleases.>", "_INBOX_envoy.role-move.census.>", "$SYS.ACCOUNT.>"})
}

func TestTheRoleMoveCensusLoginListsConnectionsAndNothingElse(t *testing.T) {
	t.Parallel()
	url := startRoleMoveRig(t)
	token := tokenReader(string(config.NATSRoleMove) + "-token")
	first, _ := natscred.RoleMove(token)
	second, _ := natscred.RoleMoveCensus(token)
	mover := connectWith(t, url, first, natsgrant.RoleMoveInbox)
	census := connectWith(t, url, second, natsgrant.RoleMoveCensusInbox)
	require.Equal(t, "$SYS", testnats.ConnAccount(t, census.Conn))
	cid, err := mover.GetClientID()
	require.NoError(t, err)

	answer, err := census.RequestWithContext(testnats.Context(t), "$SYS.REQ.SERVER.PING.CONNZ", []byte(`{"auth":true,"limit":1024}`))
	require.NoError(t, err)
	var list server.ServerAPIConnzResponse
	require.NoError(t, json.Unmarshal(answer.Data, &list))
	require.NotNil(t, list.Data, "%s", answer.Data)
	users := map[uint64]string{}
	for _, connection := range list.Data.Conns {
		users[connection.Cid] = connection.AuthorizedUser
	}
	require.Equal(t, "role-move/"+placementAccountOf(config.NATSRoleMove), users[cid], "it reads the connections of another account: %s", answer.Data)

	one := "$SYS.REQ.SERVER." + list.Server.ID + "."
	requireRefused(t, census, []string{
		one + "KICK", one + "LDM", one + "CONNZ", one + "RELOAD",
		"$SYS.REQ.SERVER.PING.ACCOUNTZ", "$SYS.REQ.SERVER.PING.JSZ", "$SYS.REQ.SERVER.PING.SUBSZ", "$SYS.REQ.SERVER.PING",
		"$SYS.REQ.ACCOUNT.$G.CONNZ", "$SYS.REQ.USER.INFO", "$JS.API.STREAM.INFO.KV_envoy_known_sessions", "notifications.example",
	}, []string{"$SYS.ACCOUNT.>", "$SYS.SERVER.>", "$SYS.>", "_INBOX.>", "_INBOX_envoy._connection_cut.>", "_INBOX_envoy._hold_census.>", "_INBOX_envoy.role-move.service.>"})
	require.True(t, mover.IsConnected(), "a refused KICK ended a connection")
}
