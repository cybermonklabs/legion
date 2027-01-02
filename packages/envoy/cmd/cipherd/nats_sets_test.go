//go:build unix

package main

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func programsOnNewServers() []program {
	roleMail := []string{"ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3"}
	readService := []string{"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "KV_envoy_session_records", "KV_envoy_fanout", "KV_envoy_presence",
		"KV_envoy_private_projects", "KV_envoy_transfers"}
	roleService := []string{"KV_envoy_role_leases", "KV_envoy_role_succession", "KV_envoy_role_outcomes", "KV_envoy_role_groups",
		"KV_envoy_role_groups_copy", "KV_envoy_presence", "KV_envoy_private_projects"}
	dispatch := []string{"ENVOY_NOTIFICATIONS", "KV_envoy_ci_state", "KV_envoy_merge_state", "KV_envoy_private_projects",
		"KV_envoy_webhook_redelivery", "KV_envoy_presence", "KV_envoy_transfers"}
	besideDispatch := []string{"ENVOY_NOTIFICATIONS", "KV_legion_agents", "KV_envoy_private_projects", "KV_envoy_presence", "KV_envoy_transfers"}
	fanout := []string{"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "KV_envoy_session_records", "KV_envoy_fanout", "KV_envoy_fanout_liveness",
		"KV_envoy_presence", "KV_envoy_private_projects", "KV_legion_agents"}
	groupsMoved := []string{"ENVOY_NOTIFICATIONS", "KV_envoy_role_leases", "KV_envoy_role_outcomes", "KV_envoy_role_groups", "KV_envoy_role_groups_copy", "KV_envoy_private_projects"}
	backedUp := append([]string{"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "ENVOY_CI_EVENTS", "KV_envoy_session_records", "KV_envoy_fanout", "KV_envoy_transfers",
		"KV_envoy_role_succession", "KV_envoy_ci_state", "KV_envoy_webhook_redelivery", "KV_envoy_ci_evidence"}, roleMail...)
	moveTool := []string{"ENVOY_NOTIFICATIONS", "KV_envoy_session_records", "KV_envoy_fanout", "KV_envoy_transfers"}
	programs := []program{
		{kind: config.NATSCatchupStore, user: "catchup-store", account: "CATCHUP_STORE", inbox: natsgrant.CatchupStoreInbox,
			right: natsgrant.CatchupStore(), describes: readService, reads: append(slices.Clone(readService), "ENVOY_CI_COPIES")},
		{kind: config.NATSCatchupAnswer, user: "catchup-answer", account: "CLIENTS", inbox: natsgrant.CatchupAnswerInbox, right: natsgrant.CatchupAnswer()},
		{kind: config.NATSRoleStorage, user: "role-storage", account: "ROLE", inbox: natsgrant.RoleStorageInbox,
			right: natsgrant.RoleStorage(), describes: append(slices.Clone(roleService), "ENVOY_NOTIFICATIONS"), reads: roleService, unsaid: roleMail},
		{kind: config.NATSRoleMove, user: "role-move", account: "ROLE_MOVE", inbox: natsgrant.RoleMoveInbox,
			right: natsgrant.RoleMove(), describes: append(slices.Clone(groupsMoved), "KV_envoy_role_succession"), reads: groupsMoved, unsaid: roleMail},
		{kind: config.NATSRoleService, user: "role-service", account: "CLIENTS", inbox: natsgrant.RoleServiceInbox, right: natsgrant.RoleService()},
		{kind: config.NATSDispatch, user: "service", account: "CLIENTS", inbox: "_INBOX_envoy.dispatch.example-hub",
			describes: append(slices.Clone(dispatch), "ENVOY_CI_COPIES", "ENVOY_CI_RECEIPTS"), reads: dispatch},
		{kind: config.NATSDispatchListener, user: "service", account: "CLIENTS", inbox: "_INBOX",
			describes: append(slices.Clone(besideDispatch), "KV_envoy_listener", "KV_envoy_ci_state", "KV_envoy_merge_state", "KV_envoy_dpop_proofs"), reads: besideDispatch},
		{kind: config.NATSSessionMove, user: "service", account: "MOVETOOL", inbox: natsgrant.SessionMoveInbox,
			right: natsgrant.SessionMove(), describes: moveTool, reads: moveTool},
		{kind: config.NATSTopology, user: "service", account: "TOPOLOGY", inbox: natsgrant.TopologyInbox,
			right: natsgrant.Topology(), describes: slices.Concat(roleService, roleMail, []string{"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "ENVOY_CI_COPIES", "ENVOY_CI_RECEIPTS", "ENVOY_CI_EVENTS",
				"KV_envoy_session_records", "KV_envoy_fanout", "KV_envoy_fanout_liveness", "KV_envoy_presence", "KV_envoy_private_projects",
				"KV_envoy_merge_state", "KV_envoy_webhook_redelivery", "KV_envoy_webhook_handled", "KV_envoy_listener", "KV_envoy_transfers"}), reads: []string{"KV_envoy_role_groups", "KV_envoy_role_groups_copy"}},
		{kind: config.NATSFanout, user: natscred.FanoutUser, account: "FANOUT", inbox: natsgrant.FanoutInbox,
			right: natsgrant.Fanout(), describes: fanout, reads: fanout},
		{kind: config.NATSFanoutAnswer, user: natscred.FanoutAnswerUser, account: "CLIENTS", inbox: "_INBOX_test", right: natsgrant.FanoutAnswer()},
		{kind: config.NATSStepDown, user: "stepdown", account: "STEPDOWN", inbox: natsgrant.StepDownInbox, right: natsgrant.StepDown()},
		{kind: config.NATSOperator, user: "service", account: "CLIENTS", inbox: natsgrant.OperatorInbox,
			right: natslayout.OperatorAtNative(), describes: []string{"ENVOY_NOTIFICATIONS", "ENVOY_CI_COPIES", "KV_envoy_ci_state"}, reads: []string{"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES"}},
	}
	for _, account := range storeAccounts() {
		word := natslayout.AccountWord(account)
		copied := slices.DeleteFunc(storesOf(account), func(stream string) bool {
			return !slices.Contains(backedUp, stream)
		})
		backup := natsgrant.Backup()
		backup.Publish = slices.DeleteFunc(backup.Publish, func(call string) bool {
			return !slices.ContainsFunc(copied, func(stream string) bool { return strings.HasSuffix(call, "."+stream) })
		})
		programs = append(programs,
			program{kind: config.NATSBackup, user: natscred.BackupUserPrefix + word, account: "READER_" + account, inbox: natsgrant.BackupInbox,
				right: backup, describes: copied, reads: copied},
			program{kind: config.NATSJSRead, user: natscred.ReaderUserPrefix + word, account: "READER_" + account, inbox: natsgrant.JSReadInbox, describes: storesOf(account)},
			program{kind: config.NATSOperator, user: natscred.OperatorUserPrefix + word, account: account, inbox: natsgrant.OperatorInbox, describes: storesOf(account)})
	}
	return programs
}

func storeAccounts() []string {
	accounts := map[string]bool{}
	for _, store := range nativeStores() {
		accounts[store.account] = true
	}
	return slices.Sorted(maps.Keys(accounts))
}

func accountOf(t *testing.T, connections []*natsserver.ConnInfo, p program) string {
	t.Helper()
	for _, conn := range connections {
		if conn.Name == p.String() {
			return conn.Account
		}
	}
	t.Fatalf("the server lists no connection of %s", p)
	return ""
}

func TestProgramsSignInOnBothSets(t *testing.T) {
	t.Parallel()
	s := newSetsStand(t)
	s.makeStores(t)
	s.native.start(t)
	s.start(t, s.onBothSets())

	auditor := program{kind: config.NATSAuditRead, user: "service", account: "CLIENTS", inbox: natsgrant.AuditReadInbox}
	listening := s.awaitIn(t, s.native.url(), auditor)
	reports := make(chan *nats.Msg, 4096)
	if _, err := listening.ChanSubscribe(natsgrant.AuditAccountSubjects, reports); err != nil {
		t.Fatal(err)
	}
	if err := listening.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := accountOf(t, s.native.connections(t), auditor); got != auditor.account {
		t.Errorf("%s stands in %s on the new servers, want %s", auditor, got, auditor.account)
	}

	for _, p := range programsOnNewServers() {
		t.Run(p.String(), func(t *testing.T) {
			conn := s.requireIn(t, s.native.url(), p)
			if got := accountOf(t, s.native.connections(t), p); got != p.account {
				t.Errorf("it stands in %s on the new servers, want %s", got, p.account)
			}
			for _, store := range nativeStores() {
				for _, call := range callsOn(p.right, store) {
					body := ""
					if strings.Contains(call, ".MSG.NEXT.") {
						body = `{"no_wait":true}`
					}
					if err := ask(t, conn, call, body); err != nil {
						t.Errorf("its right names %s, and the new servers answer: %v", call, err)
					}
				}
				if slices.Contains(p.unsaid, store.stream) {
					continue
				}
				for _, call := range []struct {
					subject, body string
					due           bool
				}{
					{"$JS.API.STREAM.INFO." + store.stream, "", slices.Contains(p.describes, store.stream)},
					{"$JS.API.STREAM.MSG.GET." + store.stream, `{"seq":1}`, slices.Contains(p.reads, store.stream)},
				} {
					if err := ask(t, conn, call.subject, call.body); (err == nil) != call.due {
						t.Errorf("%s of the new servers ends with %v, and an answer is due: %t", call.subject, err, call.due)
					}
				}
			}
			p.user = userOnTodaysServers(p)
			if p.user == "" {
				return
			}
			today := s.requireIn(t, s.hub, p)
			if got := accountOf(t, s.connectionsOfToday(t), p); got != "$G" {
				t.Errorf("it stands in %s on today's servers, want the one account that they have, $G", got)
			}
			for _, stream := range p.describes {
				if err := ask(t, today, "$JS.API.STREAM.INFO."+stream, ""); err != nil {
					t.Errorf("today's servers answer its question for %s with %v", stream, err)
				}
			}
		})
	}

	t.Run("a report from each account with stores", func(t *testing.T) {
		heard := map[string]bool{}
		testwait.Until(t, "a report from each account with stores", func() ([]string, bool) {
			for len(reports) > 0 {
				heard[(<-reports).Subject] = true
			}
			return slices.Sorted(maps.Keys(heard)), slices.Equal(slices.Sorted(maps.Keys(heard)),
				[]string{"envoy.audit.cistate", "envoy.audit.mailboxes", "envoy.audit.notifications", "envoy.audit.roleleases", "envoy.audit.rolesuccession", "envoy.audit.store"})
		})
	})
	s.requireOnlyTheAuthServiceInG(t)
}

func userOnTodaysServers(p program) string {
	switch {
	case p.kind == config.NATSJSRead, p.kind == config.NATSBackup:
		return natscred.ServiceUser
	case strings.HasPrefix(p.user, natscred.OperatorUserPrefix):
		return ""
	}
	return p.user
}

func TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone(t *testing.T) {
	t.Parallel()
	s := newSetsStand(t)
	s.native.start(t)
	s.start(t, s.onBothSets())
	s.awaitIn(t, s.native.url(), program{kind: config.NATSRoleService, user: "role-service", inbox: natsgrant.RoleServiceInbox})
	without := []config.NATSServiceKind{
		config.NATSBackup, config.NATSBrokerWake, config.NATSEdgeListener, config.NATSIntakeReceiver, config.NATSJSRead,
		config.NATSMeasure, config.NATSOSSVFind, config.NATSOSSVFindConsumers, config.NATSProbe, config.NATSProofFrontier,
	}
	for _, p := range everyProgramAs() {
		if !slices.Contains(without, p.kind) {
			s.requireIn(t, s.native.url(), p)
			continue
		}
		s.requireRefusedOnNewServers(t, p, "no_account")
		s.requireIn(t, s.hub, p)
	}
	s.requireOneMoreRefusal(t, onNewServersLabel, "program", "a program that follows topics", "no_credential", "on the new servers", func() (*nats.Conn, error) {
		token := s.platformToken(t, "system:serviceaccount:billing:billing-watch")
		return nats.Connect(s.native.url(), nats.UserInfo(natscred.ProgramUser, token), nats.NoReconnect(), nats.Timeout(10*time.Second))
	})
	s.requireOnlyTheAuthServiceInG(t)
}

func TestANewServerWithoutALayoutLetsNobodyIn(t *testing.T) {
	t.Parallel()
	s := newSetsStand(t)
	s.native.startOn(t, replaceOnce(t, s.native.file, `server_tags: ["envoy-layout-native"]`, ""))
	s.start(t, s.onBothSets())
	testwait.Until(t, "the new servers to take the auth service", func() (float64, bool) {
		level, _ := s.levelOnNewServers(t)
		return level, level >= 0
	})
	for _, p := range everyProgramAs() {
		s.requireRefusedOnNewServers(t, p, "layout_unknown")
		s.requireIn(t, s.hub, p)
	}
	s.requireOnlyTheAuthServiceInG(t)
}

func TestWithoutTheSettingTheBrokerHasOneSet(t *testing.T) {
	t.Parallel()
	s := newSetsStand(t)
	s.start(t, nil)
	for _, p := range everyProgramAs() {
		s.requireIn(t, s.hub, p)
	}
	services := 0
	for _, conn := range s.connectionsOfToday(t) {
		if strings.HasPrefix(conn.Name, "envoy-broker-callout") {
			services++
		}
	}
	if services != 1 {
		t.Errorf("the broker has %d connections of an auth service, want 1", services)
	}
	for _, metric := range []string{"broker_nats_callout_login_level", "broker_nats_callout_login_refused", "broker_nats_callout_hold_unknown",
		"broker_nats_callout_decisions_total", "broker_nats_callout_dropped_total"} {
		for labels := range scrapeMetric(t, s.brokers[0].MetricsAddr(t), metric) {
			if strings.Contains(labels, "hub=") {
				t.Errorf("a broker with one set shows %s{%s}", metric, labels)
			}
		}
	}
}

// dispatcher signs in on both sets with one user.
var dispatcher = program{kind: config.NATSDispatch, user: "service", account: "CLIENTS", inbox: "_INBOX_envoy.dispatch.example-hub"}

func TestEachSetHasItsOwnLevel(t *testing.T) {
	t.Parallel()
	const level = "envoy-auth-4"
	for _, row := range []struct {
		name          string
		today, native float64
	}{
		{"todays servers without one", 0, 4},
		{"the new servers without one", 4, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newSetsStand(t)
			file := s.native.file
			if row.native > 0 {
				file = s.native.withQueue(t, level)
			} else {
				s.server.Restart(t, loginHub{keys: s.keys}.at(level, s.keys.ServicePublic))
			}
			s.native.startOn(t, file)
			s.start(t, s.onBothSets())
			s.awaitIn(t, s.native.url(), dispatcher)
			s.requireIn(t, s.hub, dispatcher)
			if got := s.scrape(t, "broker_nats_callout_login_level", ""); got != row.today {
				t.Errorf("the level on today's servers is %v, want %v", got, row.today)
			}
			if got, _ := s.levelOnNewServers(t); got != row.native {
				t.Errorf("the level on the new servers is %v, want %v", got, row.native)
			}
		})
	}
}

func TestOneSetAwayStopsNothingOnTheOther(t *testing.T) {
	t.Parallel()
	health := func(t *testing.T, broker *brokerProcess) int {
		t.Helper()
		status, _ := healthz(t, broker.Addr)
		return status
	}
	t.Run("the new servers at the start", func(t *testing.T) {
		t.Parallel()
		s := newSetsStand(t)
		broker := s.begin(t, s.onBothSets()...)
		began := loginBegan(t, broker)
		testwait.Until(t, "the broker to be ready", func() (int, bool) {
			status := health(t, broker)
			return status, status == http.StatusOK
		})
		if waited := testwait.Now().Sub(began); waited >= loginPending {
			t.Errorf("the broker was ready %s after its start, so it waited for the new servers", waited)
		}
		s.awaitIn(t, s.hub, dispatcher)
		if level, _ := s.levelOnNewServers(t); level != -1 {
			t.Errorf("the level on the new servers is %v while they are away, want -1", level)
		}
		s.native.start(t)
		s.awaitIn(t, s.native.url(), dispatcher)
	})
	t.Run("todays servers at the start", func(t *testing.T) {
		t.Parallel()
		s := newSetsStand(t)
		s.native.start(t)
		s.server.Stop(t)
		broker := s.begin(t, s.onBothSets()...)
		s.awaitIn(t, s.native.url(), dispatcher)
		if waited := testwait.Now().Sub(loginBegan(t, broker)); waited < loginPending-2*time.Second {
			if status := health(t, broker); status != http.StatusServiceUnavailable {
				t.Errorf("%s after its start the broker answers %d, and it waits for today's servers", waited, status)
			}
		}
		s.server.Start(t)
		s.awaitIn(t, s.hub, dispatcher)
		s.requireIn(t, s.native.url(), dispatcher)
	})
	for _, name := range []string{"the new servers later", "todays servers later"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSetsStand(t)
			s.native.start(t)
			s.start(t, s.onBothSets())
			s.awaitIn(t, s.native.url(), dispatcher)
			away, other := s.native.url(), s.hub
			stop, start := func() { s.native.stop(t) }, func() { s.native.start(t) }
			if name == "todays servers later" {
				away, other = s.hub, s.native.url()
				stop, start = func() { s.server.Stop(t) }, func() { s.server.Start(t) }
			}
			s.requireIn(t, away, dispatcher)
			stop()
			for range 3 {
				s.requireIn(t, other, dispatcher)
			}
			if status := health(t, s.brokers[0]); status != http.StatusOK {
				t.Errorf("the broker answers %d while one set is away, want %d", status, http.StatusOK)
			}
			start()
			s.awaitIn(t, away, dispatcher)
			s.requireIn(t, other, dispatcher)
		})
	}
}

// TestTodaysStopStopsNobodyOnTheNewServers reads today's stop in two states that refuse programs there: with no
// record of it, and while it is set. The reader of a stop's connections shows that it is set, since a stop alone
// lets it in. It has no account on the new servers, where every place that is not named is the auth service's own.
func TestTodaysStopStopsNobodyOnTheNewServers(t *testing.T) {
	t.Parallel()
	s := newSetsStand(t)
	s.native.start(t)
	key, text := holdKeyText(t)
	s.begin(t, append(s.onBothSets(), "BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS="+text)...)
	operator := program{kind: config.NATSOperator, user: "service", inbox: natsgrant.OperatorInbox}
	s.awaitIn(t, s.native.url(), dispatcher)
	s.requireIn(t, s.native.url(), operator)
	s.awaitIn(t, s.hub, operator)
	s.requireRefused(t, s.hub, "", dispatcher, "hold_unknown", "on today's servers while their stop cannot be read")
	s.holdWriters(t, key)
	census := program{kind: config.NATSOperator, user: natscred.HoldCensusUser, inbox: natsgrant.HoldCensusInbox}
	s.awaitIn(t, s.hub, census)
	s.requireIn(t, s.native.url(), dispatcher)
	s.requireIn(t, s.native.url(), operator)
	s.requireRefusedOnNewServers(t, census, "operator_user_not_held")
}

func TestNewServersThatRefuseTheServiceKeepNoPodOut(t *testing.T) {
	t.Parallel()
	for name, file := range map[string]func(t *testing.T, h *nativeHub, keys testnats.CalloutKeys) string{
		"its key": func(t *testing.T, h *nativeHub, keys testnats.CalloutKeys) string {
			_, other := testnats.User(t)
			return strings.ReplaceAll(h.file, keys.ServicePublic, other)
		},
		"each level": func(t *testing.T, h *nativeHub, _ testnats.CalloutKeys) string {
			return h.withQueue(t, "envoy-auth-1000")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSetsStand(t)
			s.native.startOn(t, file(t, s.native, s.keys))
			s.start(t, s.onBothSets())
			broker := s.brokers[0]
			testwait.Until(t, "the new servers to refuse the auth service", func() (float64, bool) {
				_, refused := s.levelOnNewServers(t)
				return refused, refused == 1
			})
			awaitLogin(t, broker, "while the new servers refuse it", loginView{health: "200", livez: http.StatusOK, refusals: 1, answering: true})
			if lines := recordsWith(broker.Log(), loginRefused, map[string]any{"severity": "ERROR", "hub": "native"}); len(lines) != 1 {
				t.Errorf("the log has %d lines at ERROR on the refusal of the new servers, want 1:\n%s", len(lines), broker.Log())
			}
			if level, _ := s.levelOnNewServers(t); level != -1 {
				t.Errorf("the level on the new servers that refuse the service is %v, want -1", level)
			}
			s.requireIn(t, s.hub, dispatcher)
		})
	}
}
