//go:build unix

package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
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
)

func programsOnNewServers() []program {
	roleMail := []string{"ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3"}
	readService := []string{"ENVOY_MAILBOXES", "KV_envoy_session_records", "KV_envoy_fanout"}
	roleService := []string{"KV_envoy_role_leases", "KV_envoy_role_succession", "KV_envoy_role_outcomes"}
	fanout := []string{"ENVOY_MAILBOXES", "KV_envoy_session_records", "KV_envoy_fanout", "KV_envoy_fanout_liveness"}
	moveTool := []string{"KV_envoy_session_records", "KV_envoy_fanout"}
	copied := slices.Concat(readService, []string{"KV_envoy_role_succession"}, roleMail)
	programs := []program{
		{kind: config.NATSCatchupStore, user: "catchup-store", account: "CATCHUP_STORE", inbox: natsgrant.CatchupStoreInbox,
			right: natsgrant.CatchupStore(), describes: readService, reads: readService},
		{kind: config.NATSCatchupAnswer, user: "catchup-answer", account: "CLIENTS", inbox: natsgrant.CatchupAnswerInbox, right: natsgrant.CatchupAnswer()},
		{kind: config.NATSRoleStorage, user: "role-storage", account: "ROLE", inbox: natsgrant.RoleStorageInbox,
			right: natsgrant.RoleStorage(), describes: roleService, reads: roleService, unsaid: roleMail},
		{kind: config.NATSRoleMove, user: "role-move", account: "ROLE_MOVE", inbox: natsgrant.RoleMoveInbox,
			right: natsgrant.RoleMove(), describes: roleService, reads: []string{"KV_envoy_role_leases", "KV_envoy_role_outcomes"}, unsaid: roleMail},
		{kind: config.NATSRoleService, user: "role-service", account: "CLIENTS", inbox: natsgrant.RoleServiceInbox, right: natsgrant.RoleService()},
		{kind: config.NATSDispatch, user: "service", account: "CLIENTS", inbox: "_INBOX_envoy.dispatch.example-hub"},
		{kind: config.NATSSessionMove, user: "service", account: "MOVETOOL", inbox: natsgrant.SessionMoveInbox,
			right: natsgrant.SessionMove(), describes: moveTool, reads: moveTool},
		{kind: config.NATSTopology, user: "service", account: "TOPOLOGY", inbox: natsgrant.TopologyInbox,
			right: natsgrant.Topology(), describes: slices.Concat(fanout, roleService, roleMail)},
		{kind: config.NATSFanout, user: natscred.FanoutUser, account: "FANOUT", inbox: natsgrant.FanoutInbox,
			right: natsgrant.Fanout(), describes: fanout, reads: fanout},
		{kind: config.NATSFanoutAnswer, user: natscred.FanoutAnswerUser, account: "CLIENTS", inbox: "_INBOX_test", right: natsgrant.FanoutAnswer()},
		{kind: config.NATSStepDown, user: "stepdown", account: "STEPDOWN", inbox: natsgrant.StepDownInbox, right: natsgrant.StepDown()},
		{kind: config.NATSOperator, user: "service", account: "CLIENTS", inbox: natsgrant.OperatorInbox,
			right: operatorWithoutLeadMoves(), reads: []string{"ENVOY_MAILBOXES"}},
		{kind: config.NATSBackup, user: natscred.BackupUser, account: "BACKUP", inbox: natsgrant.BackupInbox,
			right: natsgrant.Backup(), describes: copied, reads: copied},
	}
	for _, account := range storeAccounts() {
		word := strings.ToLower(account)
		programs = append(programs,
			program{kind: config.NATSJSRead, user: natscred.ReaderUserPrefix + word, account: "READER_" + account, inbox: natsgrant.JSReadInbox, describes: storesOf(account)},
			program{kind: config.NATSOperator, user: natscred.OperatorUserPrefix + word, account: account, inbox: natsgrant.OperatorInbox, describes: storesOf(account)})
	}
	return programs
}

func operatorWithoutLeadMoves() natsgrant.Permissions {
	right, moves := natsgrant.HeldClientsOperator(), natsgrant.StepDown().Publish
	right.Publish = slices.DeleteFunc(right.Publish, func(call string) bool { return slices.Contains(moves, call) })
	return right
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
				[]string{"envoy.audit.mailboxes", "envoy.audit.roleleases", "envoy.audit.rolesuccession", "envoy.audit.store"})
		})
	})
	s.requireOnlyTheAuthServiceInG(t)
}

func TestTheDiagnosticLoginGetsNoStoredMessage(t *testing.T) {
	t.Parallel()
	const known = "a known test message"
	s := newSetsStand(t)
	s.native.makeStores(t)
	subjects := map[string]string{}
	s.native.asOwners(t, func(store nativeStore, conn *nats.Conn) {
		subjects[store.stream] = strings.NewReplacer("*", "x", ">", "x").Replace(store.subjects)
		js, err := conn.JetStream()
		if err == nil {
			_, err = js.Publish(subjects[store.stream], []byte(known))
		}
		if err != nil {
			t.Fatalf("store a message in %s: %v", store.stream, err)
		}
	})
	s.native.start(t)
	s.start(t, s.onBothSets())
	s.awaitIn(t, s.native.url(), dispatcher)
	stored := base64.StdEncoding.EncodeToString([]byte(known))

	for _, p := range programsOnNewServers() {
		if p.kind != config.NATSBackup {
			continue
		}
		conn := s.requireIn(t, s.native.url(), p)
		for _, stream := range p.reads {
			answer, err := conn.Request("$JS.API.STREAM.MSG.GET."+stream, []byte(`{"seq":1}`), 10*time.Second)
			if err != nil || !strings.Contains(string(answer.Data), stored) {
				t.Errorf("%s asks for the message in %s and gets %v, want the message", p, stream, err)
			}
		}
	}

	for _, account := range storeAccounts() {
		word := strings.ToLower(account)
		p := program{kind: config.NATSJSRead, user: natscred.ReaderUserPrefix + word, inbox: natsgrant.JSReadInbox}
		t.Run(p.user, func(t *testing.T) {
			conn := s.requireIn(t, s.native.url(), p)
			heard, err := conn.SubscribeSync(natsgrant.JSReadInbox + ".>")
			if err != nil {
				t.Fatal(err)
			}
			for _, stream := range storesOf(account) {
				info, err := conn.Request("$JS.API.STREAM.INFO."+stream, nil, 10*time.Second)
				var told struct{ State struct{ Messages int } }
				if err != nil || json.Unmarshal(info.Data, &told) != nil || told.State.Messages != 1 {
					t.Errorf("it asks what %s holds and gets %v, %s, want one message", stream, err, info.Data)
				}
				read := "$JS.API.STREAM.MSG.GET." + stream
				calls := map[string]string{
					read:                           `{"seq":1}`,
					"$JS.API.DIRECT.GET." + stream: `{"seq":1}`,
					"$JS.API.DIRECT.GET." + stream + "." + subjects[stream]: "",
					"$JS.API.CONSUMER.CREATE." + stream:                     `{"stream_name":"` + stream + `","config":{"deliver_subject":"` + natsgrant.JSReadInbox + `.pushed","ack_policy":"none"}}`,
					"$JS.API.STREAM.SNAPSHOT." + stream:                     `{"deliver_subject":"` + natsgrant.JSReadInbox + `.copied"}`,
				}
				for subject, body := range calls {
					if err := ask(t, conn, subject, body); !errors.Is(err, nats.ErrPermissionViolation) {
						t.Errorf("%s ends with %v, want the server's refusal", subject, err)
					}
				}
				for _, answers := range []string{natsgrant.JSReadInbox + ".aimed", natsgrant.BackupInbox + ".aimed"} {
					if err := conn.PublishRequest(read, answers, []byte(`{"seq":1}`)); err != nil {
						t.Fatal(err)
					}
				}
				for _, allowed := range []string{"$JS.API.STREAM.INFO." + stream, "$JS.API.CONSUMER.LIST." + stream} {
					if err := conn.PublishRequest(allowed, read, nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			testwait.Span(t, 2*time.Second, "an answer that comes at all comes as fast as the ones above")
			for {
				m, err := heard.NextMsg(10 * time.Millisecond)
				if err != nil {
					break
				}
				if strings.Contains(string(m.Data), stored) || strings.Contains(string(m.Data), known) {
					t.Errorf("it hears a stored message on %s", m.Subject)
				}
			}
			backup, err := nats.Connect(s.native.url(), nats.UserInfo(natscred.BackupUser, s.platformToken(t, programAccount(config.NATSJSRead))),
				nats.NoReconnect(), nats.Timeout(10*time.Second))
			if err == nil {
				backup.Close()
			}
			if !errors.Is(err, nats.ErrAuthorization) {
				t.Errorf("its account signs in as %s and gets %v, want a refusal", natscred.BackupUser, err)
			}
		})
	}
}

func userOnTodaysServers(p program) string {
	switch {
	case p.kind == config.NATSJSRead:
		return natscred.ServiceUser
	case p.kind == config.NATSBackup, strings.HasPrefix(p.user, natscred.OperatorUserPrefix):
		return ""
	}
	return p.user
}

// placedOnNewServers are the programs that have an account on the new servers.
func placedOnNewServers() map[string]bool {
	placed := map[string]bool{}
	for _, p := range append(programsOnNewServers(), program{kind: config.NATSAuditRead, user: "service"}) {
		placed[p.String()] = true
	}
	return placed
}

func TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone(t *testing.T) {
	t.Parallel()
	s := newSetsStand(t)
	s.native.start(t)
	s.start(t, s.onBothSets())
	s.awaitIn(t, s.native.url(), program{kind: config.NATSRoleService, user: "role-service", inbox: natsgrant.RoleServiceInbox})
	placed, refused := placedOnNewServers(), []config.NATSServiceKind{}
	for _, p := range everyProgramAs() {
		if placed[p.String()] {
			s.requireIn(t, s.native.url(), p)
			continue
		}
		refused = append(refused, p.kind)
		s.requireRefusedOnNewServers(t, p, "no_account")
		s.requireIn(t, s.hub, p)
	}
	for _, kind := range []config.NATSServiceKind{config.NATSListener, config.NATSDaemon, config.NATSJSRead, config.NATSSessionWatch} {
		if !slices.Contains(refused, kind) {
			t.Errorf("no %s was refused, so this test says nothing about it", kind)
		}
	}
	s.requireOneMoreRefusal(t, onNewServersLabel, "program", "a program that follows topics", "no_credential", "on the new servers", func() (*nats.Conn, error) {
		token := s.platformToken(t, "system:serviceaccount:billing:billing-watch")
		return nats.Connect(s.native.url(), nats.UserInfo(natscred.ProgramUser, token), nats.NoReconnect(), nats.Timeout(10*time.Second))
	})
	s.requireOnlyTheAuthServiceInG(t)
}

func TestTheBackupSignsInOnTheNewServersAlone(t *testing.T) {
	t.Parallel()
	backup := func(user string) program {
		return program{kind: config.NATSBackup, user: user, inbox: natsgrant.BackupInbox}
	}
	t.Run("with an entry", func(t *testing.T) {
		t.Parallel()
		s := newSetsStand(t)
		s.native.start(t)
		s.start(t, s.onBothSets())
		s.awaitIn(t, s.native.url(), dispatcher)
		s.requireIn(t, s.native.url(), backup(natscred.BackupUser))
		s.requireRefused(t, s.hub, "", backup(natscred.BackupUser), "no_account", "on today's servers")
		s.requireRefused(t, s.hub, "", backup(natscred.ServiceUser), "service_not_listed", "on today's servers")
		s.requireRefusedOnNewServers(t, backup(natscred.ServiceUser), "service_not_listed")
	})
	t.Run("without an entry", func(t *testing.T) {
		t.Parallel()
		s := newSetsStand(t)
		s.native.start(t)
		others := slices.DeleteFunc(strings.Fields(everyProgram()), func(entry string) bool { return strings.HasPrefix(entry, "backup/") })
		s.start(t, append(s.onBothSets(), "BROKER_NATS_SERVICES="+strings.Join(others, " ")))
		s.awaitIn(t, s.native.url(), dispatcher)
		for _, user := range []string{natscred.ServiceUser, natscred.BackupUser} {
			s.requireRefused(t, s.hub, "", backup(user), "service_not_listed", "on today's servers")
			s.requireRefusedOnNewServers(t, backup(user), "service_not_listed")
		}
	})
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
