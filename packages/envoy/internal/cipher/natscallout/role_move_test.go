//go:build unix

package natscallout

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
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

func TestTheCensusOfTheRoleMoveIsPlacedOnTodaysServersAlone(t *testing.T) {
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
			require.Equal(t, "ROLE_MOVE", r.account(t, roleMove, nativeTag))
			r.refusedAs(t, "no_account", roleMoveCensus, nativeTag)
		})
	}
}

func startRoleMoveRig(t *testing.T) (url string, admin *nats.Conn) {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	url = testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	r := newPlacementRig(t, config.NATSRoleMove)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	settings := serviceSettings(t, url, keys)
	settings.Services = r.services
	startServiceWith(t, settings, r.deps, Decide)
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	return url, admin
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

// roleMoveStores are the streams that the mover reads, each with one record of it and the filter of its records.
var roleMoveStores = []struct{ stream, records, record string }{
	{"KV_envoy_known_sessions", "$KV.envoy_known_sessions.>", "$KV.envoy_known_sessions.ses_a"},
	{"KV_envoy_private_projects", "$KV.envoy_private_projects.>", "$KV.envoy_private_projects.PRIV"},
	{"KV_envoy_session_consumers", "$KV.envoy_session_consumers.>", "$KV.envoy_session_consumers.ses_a"},
	{"KV_envoy_roles", "$KV.envoy_roles.>", "$KV.envoy_roles.ACME.reviewer"},
	{"KV_envoy_role_groups", "$KV.envoy_role_groups.>", "$KV.envoy_role_groups.group.small"},
	{"KV_envoy_role_groups_copy", "$KV.envoy_role_groups_copy.>", "$KV.envoy_role_groups_copy.group.small"},
	{"KV_envoy_role_leases", "$KV.envoy_role_leases.>", "$KV.envoy_role_leases.ACME.reviewer"},
	{"KV_envoy_role_outcomes", "$KV.envoy_role_outcomes.>", "$KV.envoy_role_outcomes.c1"},
	{"ENVOY_ROLE_MAILBOXES_0", "notifications.envoy.mailbox.role.0.>", "notifications.envoy.mailbox.role.0.ACME.reviewer.c1"},
	{"ENVOY_ROLE_MAILBOXES_1", "notifications.envoy.mailbox.role.1.>", "notifications.envoy.mailbox.role.1.ACME.reviewer.c1"},
	{"ENVOY_ROLE_MAILBOXES_2", "notifications.envoy.mailbox.role.2.>", "notifications.envoy.mailbox.role.2.ACME.reviewer.c1"},
	{"ENVOY_ROLE_MAILBOXES_3", "notifications.envoy.mailbox.role.3.>", "notifications.envoy.mailbox.role.3.ACME.reviewer.c1"},
	{"ENVOY_NOTIFICATIONS", "notifications.envoy.kept.>", "notifications.envoy.kept.role.ACME.reviewer"},
}

type streamAnswer struct {
	Error   *server.ApiError `json:"error"`
	Stream  string           `json:"stream"`
	Purged  uint64           `json:"purged"`
	Message struct {
		Subject string `json:"subject"`
	} `json:"message"`
	State struct {
		Subjects map[string]uint64 `json:"subjects"`
	} `json:"state"`
}

func asks(t *testing.T, conn *nats.Conn, subject, body string) streamAnswer {
	t.Helper()
	raw, err := conn.RequestWithContext(testnats.Context(t), subject, []byte(body))
	require.NoError(t, err, subject)
	var answer streamAnswer
	require.NoError(t, json.Unmarshal(raw.Data, &answer), "%s: %s", subject, raw.Data)
	require.Nil(t, answer.Error, "%s: %s", subject, raw.Data)
	return answer
}

func TestTheRoleMoveLoginReadsAndWritesWhatAMoveCarriesAndNothingElse(t *testing.T) {
	t.Parallel()
	url, admin := startRoleMoveRig(t)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	makes := func(stream string, subjects ...string) {
		_, err := js.AddStream(&nats.StreamConfig{Name: stream, Subjects: subjects, Storage: nats.MemoryStorage, AllowDirect: true})
		require.NoError(t, err, stream)
	}
	for _, store := range roleMoveStores {
		subjects := []string{store.records}
		if store.stream == "ENVOY_NOTIFICATIONS" {
			subjects = append(subjects, "notifications.agent.>", "notifications.legion.>", "notifications.envoy.notice.>")
		}
		makes(store.stream, subjects...)
		_, err := js.Publish(store.record, []byte("a record"))
		require.NoError(t, err)
	}
	makes("KV_envoy_role_succession", "$KV.envoy_role_succession.>")
	makes("ENVOY_MAILBOXES", "notifications.envoy.mailbox.session.>")
	_, err = js.AddConsumer("ENVOY_NOTIFICATIONS", &nats.ConsumerConfig{Durable: "ses_a", AckPolicy: nats.AckExplicitPolicy})
	require.NoError(t, err)

	login, _ := natscred.RoleMove(tokenReader(string(config.NATSRoleMove) + "-token"))
	mover := connectWith(t, url, login, natsgrant.RoleMoveInbox)
	require.Equal(t, config.GlobalNATSAccount, testnats.ConnAccount(t, mover.Conn))
	for _, store := range roleMoveStores {
		list := asks(t, mover.Conn, "$JS.API.STREAM.INFO."+store.stream, `{"subjects_filter":"`+store.records+`"}`)
		require.Equal(t, map[string]uint64{store.record: 1}, list.State.Subjects, "the records of %s", store.stream)
		read := asks(t, mover.Conn, "$JS.API.STREAM.MSG.GET."+store.stream, `{"seq":1,"next_by_subj":"`+store.records+`"}`)
		require.Equal(t, store.record, read.Message.Subject, "the next record of %s", store.stream)
	}
	asks(t, mover.Conn, "$JS.API.STREAM.INFO.KV_envoy_role_succession", "")
	asks(t, mover.Conn, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ses_a", "")
	for subject, stream := range map[string]string{
		"$KV.envoy_roles.ACME.reviewer": "KV_envoy_roles", "$KV.envoy_roles.cutoff.small-0": "KV_envoy_roles",
		"$KV.envoy_role_leases.ACME.reviewer": "KV_envoy_role_leases", "$KV.envoy_role_leases.cutoff.small-0": "KV_envoy_role_leases",
		"$KV.envoy_role_groups.group.small": "KV_envoy_role_groups", "$KV.envoy_role_groups_copy.group.small": "KV_envoy_role_groups_copy",
		"notifications.envoy.mailbox.role.0.ACME.reviewer.c2": "ENVOY_ROLE_MAILBOXES_0", "notifications.envoy.mailbox.role.3.cutoff.small-0.n.1": "ENVOY_ROLE_MAILBOXES_3",
		"notifications.envoy.kept.role.ACME.reviewer": "ENVOY_NOTIFICATIONS", "notifications.envoy.kept.cutoff.small-0": "ENVOY_NOTIFICATIONS",
		"notifications.envoy.kept.cursor.ACME.reviewer": "ENVOY_NOTIFICATIONS", "notifications.envoy.kept.for.60.cursor.ACME.reviewer": "ENVOY_NOTIFICATIONS",
		"notifications.envoy.kept.expired.ACME.reviewer": "ENVOY_NOTIFICATIONS", "notifications.envoy.kept.daemon.ACME.ACME.reviewer": "ENVOY_NOTIFICATIONS",
		"notifications.envoy.notice.ACME.ses_a": "ENVOY_NOTIFICATIONS", "notifications.agent.ses_a": "ENVOY_NOTIFICATIONS", "notifications.legion.acme.reports": "ENVOY_NOTIFICATIONS",
	} {
		require.Equal(t, stream, asks(t, mover.Conn, subject, "a record of a move").Stream, subject)
	}
	gone := asks(t, mover.Conn, "$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_0", `{"filter":"notifications.envoy.mailbox.role.0.ACME.reviewer.c2"}`)
	require.EqualValues(t, 1, gone.Purged, "the copies of role mail that it ends")

	var refused []string
	for _, stream := range []string{"KV_envoy_role_succession", "ENVOY_MAILBOXES"} {
		refused = append(refused, "$JS.API.STREAM.MSG.GET."+stream, "$JS.API.STREAM.PURGE."+stream)
	}
	every := []string{"KV_envoy_role_succession", "ENVOY_MAILBOXES"}
	for _, store := range roleMoveStores {
		every = append(every, store.stream)
		if !strings.HasPrefix(store.stream, "ENVOY_ROLE_MAILBOXES_") {
			refused = append(refused, "$JS.API.STREAM.PURGE."+store.stream)
		}
	}
	for _, stream := range every {
		refused = append(refused, "$JS.API.DIRECT.GET."+stream, "$JS.API.CONSUMER.CREATE."+stream+".own.>", "$JS.API.CONSUMER.DURABLE.CREATE."+stream+".own")
		for _, call := range []string{"STREAM.MSG.DELETE.", "STREAM.DELETE.", "STREAM.CREATE.", "STREAM.UPDATE.", "CONSUMER.CREATE.", "CONSUMER.LIST.", "CONSUMER.NAMES."} {
			refused = append(refused, "$JS.API."+call+stream)
		}
	}
	requireRefused(t, mover, append(refused,
		"$JS.API.STREAM.INFO.ENVOY_MAILBOXES", "$JS.API.STREAM.LIST", "$JS.API.STREAM.NAMES", "$JS.API.INFO", "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.ses_a",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ses_a", "$JS.ACK.ENVOY_NOTIFICATIONS.ses_a.1.1.1.1.1",
		"$JS.API.DIRECT.GET.KV_envoy_role_succession.$KV.envoy_role_succession.wake-key", "$JS.API.DIRECT.GET.KV_envoy_role_succession.$KV.envoy_role_succession.roles.a.ses_a",
		"$KV.envoy_role_succession.wake-key", "$KV.envoy_role_succession.roles.a.ses_a", "$KV.envoy_known_sessions.ses_a",
		"$KV.envoy_private_projects.PRIV", "$KV.envoy_session_consumers.ses_a", "$KV.envoy_presence.ses_a", "$KV.envoy_role_groups.proof.pod_logins",
		"$KV.envoy_role_leases.accounts.moved", "$KV.envoy_role_leases.dropped.rebuilt.1", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_roles.hold.barrier",
		"notifications.envoy.mailbox.role.0.hold.barrier", "notifications.envoy.mailbox.session.ses_a.c.1", "notifications.envoy.kept.for.60.role.ACME.reviewer",
		"notifications.envoy.kept.unseen", "notifications.envoy.kept.fence.ACME.reviewer", "notifications.role.ACME.reviewer", "notifications.legion.wake", "notifications.legion.acme.wake",
		"envoy.live.session.ses_a.c", "_INBOX_envoy.session.ses_a.c.roles.1", "$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.USER.INFO",
	), []string{"notifications.>", "$KV.envoy_roles.>", "$KV.envoy_role_leases.>", "_INBOX.>", "_INBOX_envoy.role-storage.service.roleleases.>", "_INBOX_envoy.role-move.census.>", "$JS.EVENT.ADVISORY.>", "$SYS.ACCOUNT.>"})
}

func TestTheRoleMoveCensusLoginListsConnectionsAndNothingElse(t *testing.T) {
	t.Parallel()
	url, _ := startRoleMoveRig(t)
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
