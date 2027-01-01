//go:build unix

package main

import (
	"maps"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func programsOnNewServers() []program {
	roleMail := []string{"ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3"}
	readService := []string{"ENVOY_MAILBOXES", "KV_envoy_session_records", "KV_envoy_fanout"}
	roleService := []string{"KV_envoy_role_leases", "KV_envoy_role_succession", "KV_envoy_role_outcomes"}
	programs := []program{
		{kind: config.NATSCatchupStore, user: "catchup-store", account: "CATCHUP_STORE", inbox: natsgrant.CatchupStoreInbox,
			right: natsgrant.CatchupStore(), describes: readService, reads: readService},
		{kind: config.NATSCatchupAnswer, user: "catchup-answer", account: "CLIENTS", inbox: natsgrant.CatchupAnswerInbox, right: natsgrant.CatchupAnswer()},
		{kind: config.NATSRoleStorage, user: "role-storage", account: "ROLE", inbox: natsgrant.RoleStorageInbox,
			right: natsgrant.RoleStorage(), describes: roleService, reads: roleService, unsaid: roleMail},
		{kind: config.NATSRoleService, user: "role-service", account: "CLIENTS", inbox: natsgrant.RoleServiceInbox, right: natsgrant.RoleService()},
		{kind: config.NATSDispatch, user: "service", account: "CLIENTS", inbox: "_INBOX_envoy.dispatch.example-hub"},
		{kind: config.NATSTopology, user: "service", account: "TOPOLOGY", inbox: natsgrant.TopologyInbox,
			right: natsgrant.Topology(), describes: []string{"KV_envoy_session_records"}},
		{kind: config.NATSStepDown, user: "stepdown", account: "STEPDOWN", inbox: natsgrant.StepDownInbox, right: natsgrant.StepDown()},
		{kind: config.NATSOperator, user: "service", account: "CLIENTS", inbox: natsgrant.OperatorInbox, right: natsgrant.HeldClientsOperator()},
	}
	for _, account := range storeAccounts() {
		word := strings.ToLower(account)
		programs = append(programs,
			program{kind: config.NATSJSRead, user: natscred.ReaderUserPrefix + word, account: "READER_" + account, inbox: natsgrant.JSReadInbox, describes: storesOf(account)},
			program{kind: config.NATSOperator, user: natscred.OperatorUserPrefix + word, account: account, inbox: natsgrant.OperatorInbox, describes: storesOf(account)})
	}
	return programs
}

func storeAccounts() []string {
	accounts := map[string]bool{}
	for _, store := range nativeStores {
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
	s.native.makeStores(t)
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
			for _, store := range nativeStores {
				for _, call := range callsOn(p.right, store) {
					if err := ask(t, conn, call, ""); err != nil {
						t.Errorf("its right names %s, and the new servers answer: %v", call, err)
					}
				}
				if slices.Contains(p.unsaid, store.stream) {
					continue
				}
				for call, want := range map[string]bool{
					"$JS.API.STREAM.INFO." + store.stream:    slices.Contains(p.describes, store.stream),
					"$JS.API.STREAM.MSG.GET." + store.stream: slices.Contains(p.reads, store.stream),
				} {
					if err := ask(t, conn, call, `{"seq":1}`); (err == nil) != want {
						t.Errorf("%s of the new servers ends with %v, and an answer is due: %t", call, err, want)
					}
				}
			}
			p.user = userOnTodaysServers(p)
			if p.user == "" {
				return
			}
			today := s.requireIn(t, s.hub, p)
			list, err := s.server.Connz()
			if err != nil {
				t.Fatal(err)
			}
			if got := accountOf(t, list.Conns, p); got != "$G" {
				t.Errorf("it stands in %s on today's servers, want the one account that they have, $G", got)
			}
			for _, stream := range p.describes {
				if err := ask(t, today, "$JS.API.STREAM.INFO."+stream, ""); err != nil {
					t.Errorf("today's servers answer its question for %s with %v", stream, err)
				}
			}
		})
	}

	heard := map[string]bool{}
	testwait.Until(t, "a report from each account with stores", func() ([]string, bool) {
		for len(reports) > 0 {
			heard[(<-reports).Subject] = true
		}
		return slices.Sorted(maps.Keys(heard)), slices.Equal(slices.Sorted(maps.Keys(heard)),
			[]string{"envoy.audit.mailboxes", "envoy.audit.roleleases", "envoy.audit.rolesuccession", "envoy.audit.store"})
	})
	for _, conn := range s.native.connections(t) {
		if conn.Account == "$G" && !strings.HasPrefix(conn.Name, "envoy-broker-callout") {
			t.Errorf("%q stands beside the auth service in $G on the new servers", conn.Name)
		}
	}
}

func userOnTodaysServers(p program) string {
	switch {
	case p.kind == config.NATSJSRead:
		return natscred.ServiceUser
	case strings.HasPrefix(p.user, natscred.OperatorUserPrefix):
		return ""
	}
	return p.user
}
