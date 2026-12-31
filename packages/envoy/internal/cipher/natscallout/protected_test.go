//go:build unix

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

func protectedInventory(t testing.TB, projects, machines []string) *natsgrant.ProtectedConsumers {
	t.Helper()
	inventory, err := natsgrant.NewProtectedConsumers(projects, machines)
	require.NoError(t, err)
	return inventory
}

func fixtureInventory(t testing.TB) *natsgrant.ProtectedConsumers {
	t.Helper()
	return protectedInventory(t, []string{"INFRA", "AB2", "EXAMPLE", "SECOND", "PRIV", "PRIVA", "PRIVB", "ACME", "FIXTURE", reviewedProject},
		[]string{"example-machine", "other-machine", "example-hub", "example-webhook", "example-dispatch", "edge-a", "fixture-listener"})
}

func protectedHold(t *testing.T, phase natsgrant.OperatorPhase) *HoldView {
	t.Helper()
	signer := newHoldSigner(t)
	stub := &holdStub{}
	stub.set(rowOf(signer.reading(t, 1, phase, "example-hold")))
	return NewHoldView(stub.read, signer.HoldKeys, nil, nil)
}

func TestProtectedConsumerCalloutDeniesEachKindWhatItDoesNotOwn(t *testing.T) {
	inventory := protectedInventory(t, []string{"INFRA", "AB2"}, []string{"example-machine", "other-machine"})
	now := time.Now()
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"listed": {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
	}), legionProjects: inventory.Projects()}
	_, userKey := testnats.User(t)
	check := func(t *testing.T, req Request, decision Decision, denied, kept []string, unchanged bool) {
		t.Helper()
		req.UserNkey = userKey
		req.Received = now
		user, refused := admit(config.GlobalNATSAccount, inventory, natslevel.Newest(), req, decision, nil, now)
		require.Nil(t, refused)
		for _, subject := range denied {
			require.Contains(t, []string(user.Pub.Deny), subject)
		}
		for _, subject := range kept {
			require.NotContains(t, []string(user.Pub.Deny), subject)
		}
		require.Equal(t, decision.Grant.Publish, []string(user.Pub.Allow))
		require.Equal(t, decision.Grant.Subscribe, []string(user.Sub.Allow))
		require.Equal(t, decision.Grant.SubscribeDeny, []string(user.Sub.Deny))
		require.True(t, slices.Equal(decision.Grant.PublishDeny, []string(user.Pub.Deny)[:len(decision.Grant.PublishDeny)]))
		if unchanged {
			for _, subject := range []string(user.Pub.Deny)[len(decision.Grant.PublishDeny):] {
				require.False(t, strings.HasPrefix(subject, "$JS."), "a deny of its own call: %s", subject)
			}
		}
	}
	for _, kind := range hubServiceKinds(t) {
		if kind == config.NATSOperator {
			continue
		}
		t.Run(string(kind), func(t *testing.T) {
			entry := config.NATSService{Kind: kind, Account: inCluster(listenerAccount), AllProjects: true}
			var owner natsgrant.ConsumerOwner
			var denied, kept []string
			unchanged := true
			switch kind {
			case config.NATSListener, config.NATSWebhookListener, config.NATSEdgeListener:
				entry.MachineID = "example-machine"
				owner = natsgrant.SessionListenerOwner(entry.MachineID)
				denied = []string{
					"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake-project",
					"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake-project%2",
					"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-AB2-dispatch",
					"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-other-machine",
					"$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS.listener-example-machine",
				}
				kept = []string{"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-example-machine"}
				if kind == config.NATSEdgeListener {
					entry.AllProjects, entry.Projects = false, []string{"INFRA"}
					owner = natsgrant.ListenerPairOwner(entry.MachineID)
					denied = append(denied, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications")
				} else {
					repairs := []string{
						"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-ci-repairs",
						"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.listener-ci-repairs",
						"$JS.ACK.ENVOY_NOTIFICATIONS.listener-ci-repairs.>",
					}
					if kind == config.NATSWebhookListener {
						owner = natsgrant.WebhookListenerOwner(entry.MachineID)
						kept = append(kept, repairs...)
					} else {
						denied = append(denied, repairs...)
					}
					kept = append(kept, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications",
						"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.keep-to-max-age-g32",
						"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."+bus.NextRetentionDurable)
				}
				unchanged = false
			case config.NATSDispatch:
				entry.MachineID = "example-machine"
				owner = natsgrant.DispatchOwner(entry.MachineID)
				kept = []string{
					"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-example-machine",
					"$JS.ACK.ENVOY_NOTIFICATIONS.listener-example-machine.>",
					"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.delivery-events",
					"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.merge-bot-runner-events",
					"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.dispatch-ci",
					"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.dispatch-ci-notifications",
					"$JS.API.CONSUMER.MSG.NEXT.ENVOY_CI_COPIES.dispatch-ci",
					"$JS.ACK.ENVOY_CI_RECEIPTS.dispatch-ci-receipts.>",
				}
			case config.NATSTopology:
				owner = natsgrant.TopologyOwner()
				kept = []string{
					"$JS.API.CONSUMER.CREATE.ENVOY_CI_COPIES.dispatch-ci",
					"$JS.API.CONSUMER.CREATE.ENVOY_CI_RECEIPTS.dispatch-ci-receipts",
				}
			case config.NATSDaemon:
				owner = natsgrant.DaemonOwner()
				require.NotContains(t, serviceGrant(entry, deps.legionProjects).Publish, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.>")
				denied = []string{
					"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.dispatch-ci",
					"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-other-machine",
					"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.keep-to-max-age-g32",
					"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + bus.NextRetentionDurable,
				}
				kept = []string{"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-INFRA-dispatch"}
				unchanged = false
			case config.NATSProofFrontier:
				entry.AllProjects, entry.Projects = false, []string{"INFRA"}
				owner = natsgrant.ProofFrontierOwner(entry.Projects)
				kept = []string{
					"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-INFRA",
					"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-INFRA.notifications.dispatch.issue.INFRA.>",
				}
			case config.NATSOSSVFind:
				owner = natsgrant.OSSVFindOwner()
				kept = []string{"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ossv-find-builder", "$JS.ACK.ENVOY_NOTIFICATIONS.ossv-find-builder.>"}
			case config.NATSOSSVFindConsumers:
				owner = natsgrant.OSSVFindConsumersOwner()
				kept = []string{"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ossv-find-builder"}
			case config.NATSConsumerAge:
				// Each wake reader is a protected consumer. theorem-session's watch reader joins the
				// inventory with the watch's own grant (legion #17373). No protected form is an info, so
				// the grant issued from the decision admits each read: its allow matches it and no deny
				// does (checked after Decide below).
				kept = []string{
					"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake",
					"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-INFRA-private-wake",
					"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake-project",
					"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-AB2-wake",
					"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-AB2-private-wake",
					"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-AB2-wake-project",
					"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.theorem-session-watch-wake",
					"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
				}
			}
			decision, err := Decide(t.Context(), deps, []config.NATSService{entry}, Request{User: entry.User(), Password: "listed", Received: now})
			require.NoError(t, err)
			require.Equal(t, serviceGrant(entry, deps.legionProjects), decision.Grant)
			check(t, Request{}, decision, denied, kept, unchanged)
			require.Equal(t, owner, decision.Owner)
			if kind == config.NATSConsumerAge {
				grant := issued(inventory, decision)
				for _, read := range kept {
					require.True(t, matchesAny(grant.Publish, read, true) && !matchesAny(grant.PublishDeny, read, false), "the issued grant refuses %s", read)
				}
			}
		})
	}
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld} {
		t.Run("operator/"+string(phase), func(t *testing.T) {
			operatorDeps := deps
			operatorDeps.Hold = protectedHold(t, phase)
			entry := config.NATSService{Kind: config.NATSOperator, Account: inCluster(listenerAccount), AllProjects: true}
			decision, err := Decide(t.Context(), operatorDeps, []config.NATSService{entry}, serviceRequest("listed"))
			require.NoError(t, err)
			var denied, kept []string
			if phase != natsgrant.OperatorPhaseReleased {
				denied = append(denied, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events")
			}
			if phase == natsgrant.OperatorPhaseHeld {
				denied = append(denied, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.delivery-events",
					"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.dispatch-ci-notifications",
					"$JS.API.CONSUMER.DELETE.ENVOY_CI_COPIES.dispatch-ci", "$JS.API.CONSUMER.DELETE.ENVOY_CI_RECEIPTS.dispatch-ci-receipts")
				kept = append(kept, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.dispatch-ci")
				current, err := strconv.Atoi(strings.TrimPrefix(bus.RetentionDurable, "keep-to-max-age-g"))
				require.NoError(t, err)
				for generation := 1; generation < current; generation++ {
					kept = append(kept, fmt.Sprintf("$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.keep-to-max-age-g%d", generation))
				}
			}
			check(t, Request{}, decision, denied, kept, phase == natsgrant.OperatorPhaseReleased)
			require.Equal(t, natsgrant.OperatorOwner(phase), decision.Owner)
		})
	}
	storeOperators := newPlacementRig(t, config.NATSOperator)
	storeOperators.setPhase(t, natsgrant.OperatorPhaseHeld)
	for step, users := range storeOperatorUsers {
		for user, account := range users {
			t.Run("operator/held/"+step+"/"+user, func(t *testing.T) {
				occupant := natslayout.Occupant{Kind: natsgrant.KindOperator, User: user}
				decision, _, refused := storeOperators.placed(t, occupant, stepTags[step])
				require.Nil(t, refused)
				require.Equal(t, account, decision.Account)
				check(t, Request{}, decision, []string{
					"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.delivery-events",
					"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.catchup-retirements",
					"$JS.API.CONSUMER.DELETE.ENVOY_CATCHUP_REQUESTS.envoy-catchup",
					"$JS.API.CONSUMER.DELETE.ENVOY_CI_COPIES.dispatch-ci",
					"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + bus.RetentionDurable,
				}, []string{
					"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.dispatch-ci",
					"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.keep-to-max-age-g1",
				}, false)
				require.Equal(t, natsgrant.OperatorOwner(natsgrant.OperatorPhaseHeld), decision.Owner)
			})
		}
	}
	t.Run("session", func(t *testing.T) {
		s := newSession(t, "ses_protected", time.Hour)
		req := s.request(t, "example-nonce")
		decision, err := Decide(t.Context(), Deps{Introspect: introspector(s)}, nil, req)
		require.NoError(t, err)
		check(t, req, decision, nil, nil, true)
		require.Equal(t, natsgrant.ConsumerOwner{}, decision.Owner)
	})
	t.Run("clickhouse", func(t *testing.T) {
		issuer, public := newIssuer(t)
		token, _ := clickHouseJWT(t, issuer, now, now.Add(time.Hour))
		req := Request{User: natscred.ClickHouseUser, Password: token, Received: now}
		decision, err := Decide(t.Context(), Deps{ClickHouseIssuer: public}, nil, req)
		require.NoError(t, err)
		check(t, req, decision, nil, []string{"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.clickhouse-notifications"}, true)
		require.Equal(t, natsgrant.ClickHouseOwner(), decision.Owner)
	})
}

// The entry consumer-age/-/* reads the wake readers of each project of the hub's inventory and the
// ClickHouse copier's durables. An entry that lists projects reads the wake readers of its own
// projects, theorem-session's watch reader and the notification stream's stored messages, and
// nothing else. Both decisions run on the service's initialized path (hubDeps), and the issued grants
// are checked against subjects written out as the spec and the wire contract name them (INFRA-9380,
// R23). A list whose project builds no grant refuses the login.
func TestConsumerAgeEntriesOnTheServicesPathReadWhatTheirScopeNames(t *testing.T) {
	const allAccount = "system:serviceaccount:example-ns:consumer-age"
	const listAccount = "system:serviceaccount:example-ns:consumer-age-list"
	const badAccount = "system:serviceaccount:example-ns:consumer-age-bad"
	inventory := protectedInventory(t, []string{"INFRA", "AB2"}, []string{"example-machine"})
	services, err := config.ParseNATSServices("consumer-age/-/*="+allAccount+" consumer-age/-/INFRA="+listAccount, boot.Settings{})
	require.NoError(t, err)
	// The parser refuses a key that is not a project key, so this entry is built here to reach the
	// grant's own refusal.
	services = append(services, config.NATSService{Kind: config.NATSConsumerAge, Account: inCluster(badAccount), Projects: []string{"acme"}})
	now := time.Now()
	deps := hubDeps(Settings{Protected: inventory}, Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"all":  {account: allAccount, issued: now, expiry: now.Add(time.Hour)},
		"list": {account: listAccount, issued: now, expiry: now.Add(time.Hour)},
		"bad":  {account: badAccount, issued: now, expiry: now.Add(time.Hour)},
	})})
	readers := func(project string) []string {
		return []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-" + project + "-wake",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-" + project + "-private-wake",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-" + project + "-wake-project",
		}
	}
	const watch = "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.theorem-session-watch-wake"
	const notificationsGet = "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"
	copier := []string{
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications",
		"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci",
		"$JS.API.STREAM.MSG.GET.ENVOY_CI_EVENTS",
	}
	for _, row := range []struct {
		name, token      string
		permits, refuses []string
	}{
		{"consumer-age/-/*", "all", slices.Concat(readers("INFRA"), readers("AB2"), []string{watch, notificationsGet}, copier), nil},
		{"consumer-age/-/INFRA", "list", slices.Concat(readers("INFRA"), []string{watch, notificationsGet}), slices.Concat(readers("AB2"), copier)},
	} {
		t.Run(row.name, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, services, Request{User: natscred.ServiceUser, Password: row.token, Received: now})
			require.NoError(t, err)
			grant := issued(inventory, decision)
			for _, read := range row.permits {
				require.True(t, matchesAny(grant.Publish, read, true) && !matchesAny(grant.PublishDeny, read, false), "%s's issued grant refuses %s", row.name, read)
			}
			for _, read := range row.refuses {
				require.False(t, matchesAny(grant.Publish, read, true) && !matchesAny(grant.PublishDeny, read, false), "%s's issued grant permits %s", row.name, read)
			}
		})
	}
	_, err = Decide(t.Context(), deps, services, Request{User: natscred.ServiceUser, Password: "bad", Received: now})
	var refused *Refusal
	require.True(t, errors.As(err, &refused), "a consumer-age list whose project builds no grant was admitted: %v", err)
	require.Equal(t, labelHeldToProjects, refused.Label)
	require.ErrorContains(t, refused.Cause, `invalid daemon project "acme"`)
}

func TestProtectedConsumerCalloutRefusesToStartWithout(t *testing.T) {
	settings := serviceSettings(t, "nats://hub-b:4222/%zz", testnats.NewCalloutKeys(t))
	settings.Protected = nil
	service, err := Start(t.Context(), settings, Deps{})
	if service != nil {
		service.Close()
	}
	const order = "a start that dials before it refuses the missing inventory returns the dial's refusal of this URL"
	require.ErrorContains(t, err, "BROKER_NATS_LEGION_PROJECTS", order)
	require.ErrorContains(t, err, "BROKER_NATS_LISTENER_MACHINE_IDS", order)
}

func TestAScopedDaemonReadsEachSubjectOfItsWakesThroughItsOwnReader(t *testing.T) {
	const account = "system:serviceaccount:example-ns:daemon"
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	_, err = testnatsstream.Provision([]string{url}, testnatsstream.Settings{Environment: testnats.SeedOnly(adminSeed)})
	require.NoError(t, err)
	adminJS, err := jetstream.New(admin, testnats.RequestTimeout(t))
	require.NoError(t, err)
	stream, err := adminJS.Stream(t.Context(), bus.Stream)
	require.NoError(t, err)
	captured := stream.CachedInfo().Config
	captured.Subjects = append(captured.Subjects, "private.*.notifications.>")
	_, err = adminJS.UpdateStream(t.Context(), captured)
	require.NoError(t, err)
	settings := serviceSettings(t, url, keys)
	settings.Services, err = config.ParseNATSServices("daemon/-/-="+account, boot.Settings{})
	require.NoError(t, err)
	settings.Protected = protectedInventory(t, []string{"ACME", "BETA", "PEER"}, []string{"example-machine"})
	now := time.Now()
	startServiceWith(t, settings, Deps{
		ServiceToken:   serviceTokens(map[string]platformToken{"daemon": {account: account, issued: now, expiry: now.Add(time.Hour)}}),
		DaemonProjects: func(string, string) ([]string, bool) { return []string{"ACME", "BETA"}, true },
	}, Decide)
	daemon := connectWith(t, url, nats.UserInfo(natscred.ServiceUser, "daemon"), natsgrant.InboxPrefix(account))
	js, err := jetstream.New(daemon.Conn, testnats.RequestTimeout(t))
	require.NoError(t, err)

	type reader struct{ name, subject string }
	readersOf := func(project, token string) []reader {
		return []reader{
			{"legion-go-" + project + "-wake-project", "notifications.legion." + token + ".wake"},
			{"legion-go-" + project + "-private-wake", "private." + project + ".notifications.legion.wake"},
		}
	}
	configOf := func(name, subject string) jetstream.ConsumerConfig {
		return jetstream.ConsumerConfig{Durable: name, FilterSubject: subject, AckPolicy: jetstream.AckExplicitPolicy}
	}
	create := func(name, subject string) (string, map[string]any) {
		return "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name + "." + subject, map[string]any{"stream_name": bus.Stream, "config": configOf(name, subject)}
	}
	positions := func(readers []reader) (states []jetstream.ConsumerInfo) {
		for _, r := range readers {
			consumer, err := adminJS.Consumer(t.Context(), bus.Stream, r.name)
			require.NoError(t, err, "%s is gone", r.name)
			info := consumer.CachedInfo()
			require.False(t, info.Paused, "%s is paused", r.name)
			states = append(states, jetstream.ConsumerInfo{Name: info.Name, Created: info.Created, Config: info.Config, Delivered: info.Delivered, AckFloor: info.AckFloor})
		}
		return states
	}
	for _, own := range [][]reader{readersOf("ACME", "acme"), readersOf("BETA", "beta")} {
		for _, r := range own {
			consumer, err := js.CreateConsumer(t.Context(), bus.Stream, configOf(r.name, r.subject))
			require.NoError(t, err, "make %s on %s", r.name, r.subject)
			_, err = adminJS.Publish(t.Context(), r.subject, []byte("a wake on "+r.subject))
			require.NoError(t, err)
			message, err := consumer.Next(jetstream.FetchMaxWait(testwait.Remaining(t, time.Second)))
			require.NoError(t, err, "read %s", r.name)
			require.Equal(t, "a wake on "+r.subject, string(message.Data()))
			require.NoError(t, message.DoubleAck(t.Context()), "confirm at %s", r.name)
		}
		before := positions(own)
		for i, r := range own {
			subject, body := create(r.name, own[1-i].subject)
			daemon.refused(t, subject, body)
			subject, body = create(own[0].name+"%2", r.subject)
			daemon.refused(t, subject, body)
			for _, verb := range []string{"DELETE", "PAUSE", "RESET"} {
				daemon.refused(t, "$JS.API.CONSUMER."+verb+"."+bus.Stream+"."+r.name, nil)
			}
		}
		require.Equal(t, before, positions(own), "a refused call changed a reader")
	}
	for _, r := range readersOf("PEER", "peer") {
		_, err := adminJS.CreateConsumer(t.Context(), bus.Stream, configOf(r.name, r.subject))
		require.NoError(t, err)
		subject, body := create(r.name, r.subject)
		daemon.refused(t, subject, body)
		for _, verb := range []string{"INFO", "MSG.NEXT", "DELETE", "PAUSE", "RESET"} {
			daemon.refused(t, "$JS.API.CONSUMER."+verb+"."+bus.Stream+"."+r.name, nil)
		}
	}
}

func TestProtectedConsumerCalloutIssuesEachKindAtProductionsSize(t *testing.T) {
	projects := []string{"INFRA", "PA", "PB", "PC", "PD", "PE", "PF", "PG", "PH", "PI", "PJ", "PK", "PL", "PM", "PN", "PO"}
	machines := []string{"example-machine", "example-1", "example-2", "example-3", "example-4", "example-5"}
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	url := startPatientCallout(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	_, err = testnatsstream.Provision([]string{url}, testnatsstream.Settings{Environment: testnats.SeedOnly(adminSeed)})
	require.NoError(t, err)
	adminJS, err := jetstream.New(admin, testnats.RequestTimeout(t))
	require.NoError(t, err)
	configOf := func(name string) jetstream.ConsumerConfig {
		return jetstream.ConsumerConfig{Durable: name, FilterSubject: bus.DispatchTopicPrefix + "protected.fixture", AckPolicy: jetstream.AckExplicitPolicy}
	}
	for _, name := range []string{"legion-go-INFRA-wake-project", "delivery-events"} {
		_, err := adminJS.CreateConsumer(t.Context(), bus.Stream, configOf(name))
		require.NoError(t, err)
	}
	var services []config.NATSService
	tokens := map[string]platformToken{}
	now := time.Now()
	for _, kind := range []config.NATSServiceKind{config.NATSListener, config.NATSWebhookListener, config.NATSEdgeListener, config.NATSDispatch, config.NATSDaemon, config.NATSTopology, config.NATSOperator, config.NATSConsumerAge} {
		account := "system:serviceaccount:example-ns:" + string(kind)
		entry := config.NATSService{Kind: kind, Account: inCluster(account), AllProjects: true}
		if slices.Contains([]config.NATSServiceKind{config.NATSListener, config.NATSWebhookListener, config.NATSEdgeListener, config.NATSDispatch}, kind) {
			entry.MachineID = "example-machine"
		}
		if kind == config.NATSEdgeListener {
			entry.AllProjects, entry.Projects = false, []string{"INFRA"}
		}
		services = append(services, entry)
		tokens[string(kind)] = platformToken{account: account, issued: now, expiry: now.Add(time.Hour)}
	}
	// A consumer-age entry that lists INFRA alone, as a stack that runs only INFRA's daemon renders it.
	listed, err := config.ParseNATSServices("consumer-age/-/INFRA=system:serviceaccount:example-ns:consumer-age-list", boot.Settings{})
	require.NoError(t, err)
	services = append(services, listed...)
	tokens["consumer-age-list"] = platformToken{account: "system:serviceaccount:example-ns:consumer-age-list", issued: now, expiry: now.Add(time.Hour)}
	settings := serviceSettings(t, url, keys)
	settings.Services, settings.Protected = services, protectedInventory(t, projects, machines)
	signer := newHoldSigner(t)
	stub := &holdStub{}
	stub.set(rowOf(signer.reading(t, 1, natsgrant.OperatorPhaseReleased, "example-hold")))
	view := NewHoldView(stub.read, signer.HoldKeys, nil, nil)
	deps := Deps{ServiceToken: serviceTokens(tokens), Hold: view}
	service := startServiceWith(t, settings, deps, Decide)
	var slowest time.Duration
	connect := func(t *testing.T, kind string) *operatorConn {
		t.Helper()
		inbox := ""
		if kind == "edge-listener" {
			inbox = natsgrant.EdgeInboxPrefix("example-machine")
		} else if kind == "operator" {
			inbox = natsgrant.OperatorInbox
		} else if kind == "topology" {
			inbox = natsgrant.TopologyInbox
		} else if kind == "consumer-age" || kind == "consumer-age-list" {
			inbox = natsgrant.ConsumerAgeInbox
		}
		start := time.Now()
		client := connectWith(t, url, nats.UserInfo(natscred.ServiceUser, kind), inbox)
		slowest = max(slowest, time.Since(start))
		return client
	}
	acknowledge := func(t *testing.T, client *operatorConn, durable string) {
		t.Helper()
		js, err := jetstream.New(client.Conn, testnats.RequestTimeout(t))
		require.NoError(t, err)
		consumer, err := js.CreateOrUpdateConsumer(t.Context(), bus.Stream, configOf(durable))
		require.NoError(t, err)
		_, err = adminJS.Publish(t.Context(), bus.DispatchTopicPrefix+"protected.fixture", []byte("example message"))
		require.NoError(t, err)
		batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.Remaining(t, time.Second)))
		require.NoError(t, err)
		message, ok := <-batch.Messages()
		require.True(t, ok, "no message: %v", batch.Error())
		require.NoError(t, message.DoubleAck(t.Context()))
		info, err := adminJS.Consumer(t.Context(), bus.Stream, durable)
		require.NoError(t, err)
		state, err := info.Info(t.Context())
		require.NoError(t, err)
		require.Positive(t, state.AckFloor.Consumer)
	}
	for _, kind := range []string{"listener", "webhook-listener", "edge-listener", "dispatch"} {
		t.Run(kind, func(t *testing.T) {
			client := connect(t, kind)
			if kind != "dispatch" {
				client.refused(t, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake-project", nil)
				_, err := adminJS.Consumer(t.Context(), bus.Stream, "legion-go-INFRA-wake-project")
				require.NoError(t, err)
			}
			if kind == "dispatch" {
				inbox := nats.NewInbox()
				sub, err := client.SubscribeSync(inbox)
				require.NoError(t, err)
				defer sub.Unsubscribe()
				succeeds(t, client.Conn, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-example-machine",
					map[string]any{"stream_name": bus.Stream, "config": nats.ConsumerConfig{
						Durable: "listener-example-machine", FilterSubject: bus.DispatchTopicPrefix + "protected.dispatch",
						DeliverSubject: inbox, AckPolicy: nats.AckExplicitPolicy,
					}})
				_, err = adminJS.Publish(t.Context(), bus.DispatchTopicPrefix+"protected.dispatch", []byte("dispatch message"))
				require.NoError(t, err)
				message, err := sub.NextMsgWithContext(testnats.Context(t))
				require.NoError(t, err)
				_, err = client.RequestWithContext(testnats.Context(t), message.Reply, []byte("+ACK"))
				require.NoError(t, err)
				legacyJS, err := admin.JetStream(testnats.MaxWait(t))
				require.NoError(t, err)
				state, err := legacyJS.ConsumerInfo(bus.Stream, "listener-example-machine", nats.Context(testnats.Context(t)))
				require.NoError(t, err)
				require.Positive(t, state.AckFloor.Consumer)
			} else {
				acknowledge(t, client, "listener-example-machine")
				require.NoError(t, adminJS.DeleteConsumer(t.Context(), bus.Stream, "listener-example-machine"))
			}
			if kind == "listener" || kind == "webhook-listener" {
				js, err := jetstream.New(client.Conn, testnats.RequestTimeout(t))
				require.NoError(t, err)
				_, err = js.CreateOrUpdateConsumer(t.Context(), bus.Stream, configOf("clickhouse-notifications"))
				require.NoError(t, err)
				if kind == "listener" {
					_, err = js.CreateConsumer(t.Context(), bus.Stream, configOf("ses_protected_fixture"))
					require.NoError(t, err)
					require.NoError(t, js.DeleteConsumer(t.Context(), bus.Stream, "ses_protected_fixture"))
					client.refused(t, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.listener-ci-repairs", map[string]any{"batch": 1, "no_wait": true})
				} else {
					acknowledge(t, client, "listener-ci-repairs")
				}
			}
		})
	}
	t.Run("daemon", func(t *testing.T) {
		client := connect(t, "daemon")
		client.refused(t, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.delivery-events", map[string]any{"batch": 1, "no_wait": true})
		client.refused(t, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake-project", nil)
		acknowledge(t, client, "legion-go-INFRA-wake-project")
	})
	t.Run("topology", func(t *testing.T) {
		client := connect(t, "topology")
		js, err := jetstream.New(client.Conn, testnats.RequestTimeout(t))
		require.NoError(t, err)
		for _, row := range []struct{ stream, subjects, durable string }{
			{topology.CICopiesStream, topology.CICopiesSubjects, "dispatch-ci"},
			{topology.CIReceiptsStream, topology.CIReceiptsSubjects, "dispatch-ci-receipts"},
		} {
			_, err := adminJS.CreateStream(t.Context(), jetstream.StreamConfig{Name: row.stream, Subjects: []string{row.subjects}})
			require.NoError(t, err)
			_, err = js.CreateConsumer(t.Context(), row.stream, jetstream.ConsumerConfig{Durable: row.durable, FilterSubject: row.subjects, AckPolicy: jetstream.AckExplicitPolicy})
			require.NoError(t, err)
		}
	})
	t.Run("consumer-age", func(t *testing.T) {
		client := connect(t, "consumer-age")
		stored, err := adminJS.Publish(t.Context(), bus.DispatchTopicPrefix+"protected.fixture", []byte("a message no reader took"))
		require.NoError(t, err)
		js, err := client.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		// Each read ends at the server's refusal of its publish, if one comes, and not at the test's
		// deadline, so a grant that lacks the read fails this subtest in seconds and leaves the later
		// subtests their time.
		var reader *nats.ConsumerInfo
		client.answers(t, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake-project", func(ctx context.Context) (err error) {
			reader, err = js.ConsumerInfo(bus.Stream, "legion-go-INFRA-wake-project", nats.Context(ctx))
			return err
		})
		require.Positive(t, reader.NumPending)
		var message *nats.RawStreamMsg
		client.answers(t, "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", func(ctx context.Context) (err error) {
			message, err = js.GetMsg(bus.Stream, stored.Sequence, nats.Context(ctx))
			return err
		})
		require.Equal(t, "a message no reader took", string(message.Data))
		client.refused(t, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-INFRA-dispatch", nil)
		client.refused(t, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake-project", map[string]any{"batch": 1, "no_wait": true})
	})
	t.Run("consumer-age with a project list", func(t *testing.T) {
		client := connect(t, "consumer-age-list")
		stored, err := adminJS.Publish(t.Context(), bus.DispatchTopicPrefix+"protected.fixture", []byte("a message the listed job reads"))
		require.NoError(t, err)
		js, err := client.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		var reader *nats.ConsumerInfo
		client.answers(t, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake-project", func(ctx context.Context) (err error) {
			reader, err = js.ConsumerInfo(bus.Stream, "legion-go-INFRA-wake-project", nats.Context(ctx))
			return err
		})
		require.Equal(t, "legion-go-INFRA-wake-project", reader.Name)
		// No consumer of these names exists here, so JetStream answers each read with its not-found
		// error, which it sends only to a publish that the grant permits.
		for _, read := range []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-INFRA-private-wake",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.theorem-session-watch-wake",
		} {
			var answer apiAnswer
			client.answers(t, read, func(ctx context.Context) (err error) {
				answer, err = requestAnswer(ctx, t, client.Conn, read, nil)
				return err
			})
			require.NotNil(t, answer.Error, "%s: %s", read, answer.raw)
			require.Equal(t, 10014, answer.Error.ErrCode, "%s: %s", read, answer.raw)
		}
		var message *nats.RawStreamMsg
		client.answers(t, "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", func(ctx context.Context) (err error) {
			message, err = js.GetMsg(bus.Stream, stored.Sequence, nats.Context(ctx))
			return err
		})
		require.Equal(t, "a message the listed job reads", string(message.Data))
		client.refused(t, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-PA-wake-project", nil)
		client.refused(t, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications", nil)
		client.refused(t, "$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci", nil)
		client.refused(t, "$JS.API.STREAM.MSG.GET.ENVOY_CI_EVENTS", map[string]any{"seq": 1})
	})
	for index, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld} {
		t.Run("operator/"+string(phase), func(t *testing.T) {
			stub.set(rowOf(signer.reading(t, uint64(index+2), phase, "example-hold")))
			client := connect(t, "operator")
			if phase == natsgrant.OperatorPhasePrepare {
				client.refused(t, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-INFRA-dispatch", map[string]any{"stream_name": bus.Stream, "config": configOf("legion-go-INFRA-dispatch")})
			} else {
				client.refused(t, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.delivery-events", nil)
			}
		})
	}
	t.Logf("slowest protected-consumer client connect: %s", slowest)
	t.Run("inventory without INFRA admits the listener delete", func(t *testing.T) {
		service.Close()
		settings.Protected = protectedInventory(t, projects[1:], machines)
		startServiceWith(t, settings, deps, Decide)
		client := connect(t, "listener")
		js, err := jetstream.New(client.Conn, testnats.RequestTimeout(t))
		require.NoError(t, err)
		require.NoError(t, js.DeleteConsumer(t.Context(), bus.Stream, "legion-go-INFRA-wake-project"))
		_, err = adminJS.Consumer(t.Context(), bus.Stream, "legion-go-INFRA-wake-project")
		require.ErrorIs(t, err, jetstream.ErrConsumerNotFound)
	})
	t.Run("inventory without INFRA leaves consumer-age no read of INFRA's wake readers", func(t *testing.T) {
		// The service of the subtest before closed with it, so this subtest starts one of its own.
		settings.Protected = protectedInventory(t, projects[1:], machines)
		startServiceWith(t, settings, deps, Decide)
		client := connect(t, "consumer-age")
		client.refused(t, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake-project", nil)
		const listed = "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-PA-wake-project"
		var answer apiAnswer
		client.answers(t, listed, func(ctx context.Context) (err error) {
			answer, err = requestAnswer(ctx, t, client.Conn, listed, nil)
			return err
		})
		require.NotNil(t, answer.Error, "a listed project's reader that does not exist: %s", answer.raw)
		require.Equal(t, 10014, answer.Error.ErrCode, "a listed project's reader that does not exist: %s", answer.raw)
	})
}
