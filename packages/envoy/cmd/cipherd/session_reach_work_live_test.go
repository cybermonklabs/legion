//go:build unix && testhooks

package main

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// newWorkStand is newReachStand with the built program of each service in the place of its package. The role service
// has its program on today's servers alone: it takes one list of servers, and its groups stand beside the log.
func newWorkStand(t *testing.T, onNewServers bool) *reachStand {
	t.Helper()
	at(t, `newWorkStand: s := newReachServers(t, cmdtest.Command{Name: "broker"}, onNewServers)`)
	s := newReachServers(t, cmdtest.Command{Name: "broker"}, onNewServers)
	at(t, `newWorkStand: s.makesReachStores(t)`)
	s.makesReachStores(t)
	at(t, `newWorkStand: s.letsIn(t, startsOnNative)`)
	s.letsIn(t, startsOnNative)
	at(t, `newWorkStand: s.startsMailPrograms(t)`)
	s.startsMailPrograms(t)
	at(t, `newWorkStand: if onNewServers {`)
	if onNewServers {
		s.servesRoles(t, slog.New(slog.DiscardHandler))
		return s
	}
	at(t, `newWorkStand: s.makesRoleStores(t)`)
	s.makesRoleStores(t)
	at(t, `newWorkStand: startsProgram(t, "role-service", "ENVOY_ROLE_LISTEN_ADDR=:", "NATS_URL`)
	startsProgram(t, "role-service", "ENVOY_ROLE_LISTEN_ADDR=:", "NATS_URLS="+strings.Join(s.todays, ","), "NATS_SERVICE_TOKEN_FILE="+s.tokenOf(t, config.NATSRoleService))
	at(t, `newWorkStand: return s`)
	return s
}

// startsMailPrograms runs the built programs of fan-out and the read service.
func (s *reachStand) startsMailPrograms(t *testing.T) {
	t.Helper()
	at(t, `startsMailPrograms: todays, sessions := strings.Join(s.todays, ","), strings.Join(s.sessio`)
	todays, sessions := strings.Join(s.todays, ","), strings.Join(s.sessions, ",")
	at(t, `startsMailPrograms: fanout := []string{"NATS_URLS=" + todays, "ENVOY_FANOUT_NATS_TOKEN_FIL`)
	fanout := []string{"NATS_URLS=" + todays, "ENVOY_FANOUT_NATS_TOKEN_FILE=" + s.tokenOf(t, config.NATSFanout)}
	at(t, `startsMailPrograms: reads := []string{"ENVOY_CATCHUP_NATS_URLS=" + todays, "ENVOY_CATCHUP_`)
	reads := []string{"ENVOY_CATCHUP_NATS_URLS=" + todays, "ENVOY_CATCHUP_NATS_TOKEN_FILE=" + s.tokenOf(t, config.NATSCatchupStore)}
	at(t, `startsMailPrograms: if s.native != nil {`)
	if s.native != nil {
		fanout, reads = append(fanout, "NATIVE_NATS_URLS="+sessions), append(reads, "ENVOY_CATCHUP_NATIVE_NATS_URLS="+sessions)
	}
	at(t, `startsMailPrograms: startsProgram(t, "fanout", "ENVOY_FANOUT_HEALTH_PORT=", fanout...)`)
	startsProgram(t, "fanout", "ENVOY_FANOUT_HEALTH_PORT=", fanout...)
	at(t, `startsMailPrograms: s.comparesLists(t)`)
	s.comparesLists(t)
	at(t, `startsMailPrograms: startsProgram(t, "catchup", "ENVOY_CATCHUP_HEALTH_PORT=", reads...)`)
	startsProgram(t, "catchup", "ENVOY_CATCHUP_HEALTH_PORT=", reads...)
}

func builtProgram(name string) cmdtest.Command { return cmdtest.Command{Name: name, Dir: "../" + name} }

// startsProgram runs a built program until the test ends, and returns once it is ready. Listens is the setting that
// takes its port.
func startsProgram(t *testing.T, name, listens string, settings ...string) {
	t.Helper()
	address := reservedAddress(t)
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(cmdtest.BuildCommand(t, builtProgram(name)))
	command.Env = append(settings, listens+port)
	p := cmdtest.Start(t, name, command)
	t.Cleanup(func() {
		if said := p.Output.String(); t.Failed() {
			t.Logf("%s said at last:\n%s", name, said[max(0, len(said)-10_000):])
		}
	})
	testwait.Until(t, name+" to be ready", func() (string, bool) {
		select {
		case <-p.Exited:
			t.Fatalf("%s has stopped", name)
		default:
		}
		answer, err := http.Get("http://" + address + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		defer answer.Body.Close()
		return answer.Status, answer.StatusCode == http.StatusOK
	})
}

// makesRoleStores makes the stores of the role service that are not there yet, and gives it every role.
func (s *reachStand) makesRoleStores(t *testing.T) {
	t.Helper()
	at(t, `makesRoleStores: maker := s.makers[""]`)
	maker := s.makers[""]
	at(t, `makesRoleStores: js, ctx := jetStreamOf(t, maker), testwait.Context(t)`)
	js, ctx := jetStreamOf(t, maker), testwait.Context(t)
	at(t, `makesRoleStores: for name, config := range rolestoretest.Configs() {`)
	for name, config := range rolestoretest.Configs() {
		switch info, err := js.StreamInfo(name, nats.Context(ctx)); {
		case errors.Is(err, nats.ErrStreamNotFound):
			config.Replicas, config.Metadata = len(s.todays), map[string]string{bus.StreamIDMetadataKey: id.New()}
			testnats.CreateStreamOn(t, maker, config)
		case err != nil:
			t.Fatalf("read the stream %s: %v", name, err)
		case name == bus.Stream && !slices.Contains(info.Config.Subjects, bus.RoleNoticeSubjects):
			info.Config.Subjects = append(info.Config.Subjects, bus.RoleNoticeSubjects)
			if _, err := js.UpdateStream(&info.Config, nats.Context(ctx)); err != nil {
				t.Fatalf("have the log take the notices of roles: %v", err)
			}
		}
	}
	at(t, `makesRoleStores: rolestoretest.Serve(t, maker, roles.Group{Side: roles.GroupService}, r`)
	rolestoretest.Serve(t, maker, roles.Group{Side: roles.GroupService}, roles.Group{Side: roles.GroupService})
}

func TestEachServiceDoesItsWorkUnderItsOwnLogin(t *testing.T) {
	t.Parallel()
	for name, onNewServers := range map[string]bool{"today's servers": false, "the new servers": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newWorkStand(t, onNewServers)
			holder, sender := s.joins(t, "ses_holder", s.sessions[0], true), s.joins(t, "ses_sender", s.sessions[0], true)
			t.Run("fan-out and the read service", func(t *testing.T) { s.requireMailRound(t, holder) })
			t.Run("the role service", func(t *testing.T) { s.requireRoleRound(t, holder, sender) })
			t.Run("an agent's pod is refused each login", s.requireNoLoginForAPod)
		})
	}
}

// requireMailRound has fan-out copy two messages from the log to the session's mailbox, and the read service list
// them until the session has confirmed them.
func (s *reachStand) requireMailRound(t *testing.T, p *reachSession) {
	t.Helper()
	at(t, `requireMailRound: const topic = "notifications.team.example.round"`)
	const topic = "notifications.team.example.round"
	at(t, `requireMailRound: p.follows(t, topic)`)
	p.follows(t, topic)
	at(t, `requireMailRound: p.requireGets(t, s.publishes(t, contracts.LegacyAgentSubject(p.name)),`)
	p.requireGets(t, s.publishes(t, contracts.LegacyAgentSubject(p.name)), s.publishes(t, topic))
	at(t, `requireMailRound: testwait.Until(t, "the read service to list no mail", func() ([]native`)
	testwait.Until(t, "the read service to list no mail", func() ([]native.SessionMailCopy, bool) {
		page := p.readsMail(t, native.SessionMailRequest{})
		return page.Copies, len(page.Copies) == 0
	})
}

// requireRoleRound has one session send to a role that the other holds.
func (s *reachStand) requireRoleRound(t *testing.T, holder, sender *reachSession) {
	t.Helper()
	at(t, `requireRoleRound: if s.native != nil {`)
	if s.native != nil {
		if answer := sender.sendsToARole(t, sender.name); answer.Outcome != native.RoleSendOutcomeDelivered {
			t.Fatalf("the role service answers %+v, want delivered", answer)
		}
		if pass := testwait.Receive(t, "the listener to get the message", s.passes); pass.Caller.Session != sender.name {
			t.Errorf("the listener gets the message from %q, want %q", pass.Caller.Session, sender.name)
		}
		return
	}
	at(t, `requireRoleRound: claim, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Ro`)
	claim, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: "reviewer", Project: project, ClientInstanceID: holder.instance, Mode: native.RoleClaimModeSoft})
	at(t, `requireRoleRound: if err != nil {`)
	if err != nil {
		t.Fatal(err)
	}
	at(t, `requireRoleRound: held := native.HeldRole{Role: "reviewer", Project: project, HolderEpoc`)
	held := native.HeldRole{Role: "reviewer", Project: project, HolderEpoch: testwait.Until(t, "the session to hold the role", func() (native.RoleClaimAnswer, bool) {
		answer, err := native.DecodeRoleClaimAnswer(holder.asksRoleService(t, native.RoleCallVerbClaim, claim))
		if err != nil {
			t.Fatal(err)
		}
		return answer, answer.Result == native.RoleClaimResultHeld
	}).HolderEpoch}
	at(t, `requireRoleRound: if answer := sender.sendsToARole(t, sender.name); answer.Outcome != na`)
	if answer := sender.sendsToARole(t, sender.name); answer.Outcome != native.RoleSendOutcomeDelivered {
		t.Fatalf("the role service answers %+v, want delivered", answer)
	}
	at(t, `requireRoleRound: request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequ`)
	request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: held})
	at(t, `requireRoleRound: if err != nil {`)
	if err != nil {
		t.Fatal(err)
	}
	at(t, `requireRoleRound: page, err := native.DecodeRoleCatchupAnswer(holder.asksRoleService(t, `)
	page, err := native.DecodeRoleCatchupAnswer(holder.asksRoleService(t, native.RoleCallVerbCatchup, request))
	at(t, `requireRoleRound: if err != nil || len(page.Copies) != 1 || !strings.Contains(page.Copie`)
	if err != nil || len(page.Copies) != 1 || !strings.Contains(page.Copies[0].Body, "read this") {
		t.Fatalf("the role's mail is %+v (%v), want the one message", page, err)
	}
	at(t, `requireRoleRound: if request, err = native.EncodeRoleReceiptRequest(native.RoleReceiptRe`)
	if request, err = native.EncodeRoleReceiptRequest(native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq}); err != nil {
		t.Fatal(err)
	}
	at(t, `requireRoleRound: if done, err := native.DecodeRoleEndAnswer(holder.asksRoleService(t, n`)
	if done, err := native.DecodeRoleEndAnswer(holder.asksRoleService(t, native.RoleCallVerbReceipt, request)); err != nil || done.Result != native.RoleEndResultDone {
		t.Errorf("the role service answers the receipt %+v (%v), want done", done, err)
	}
}

// asksRoleService sends body as the session's call of one verb to the role service.
func (p *reachSession) asksRoleService(t *testing.T, verb string, body []byte) []byte {
	t.Helper()
	subject, err := native.RoleCallSubject(verb, p.name, p.contextID)
	if err != nil {
		t.Fatal(err)
	}
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, p.name, p.contextID)
	if err != nil {
		t.Fatal(err)
	}
	return p.asks(t, subject, replies, id.New(), body)
}

// requireNoLoginForAPod asks for each program's login with the token of an agent's pod.
func (s *reachStand) requireNoLoginForAPod(t *testing.T) {
	at(t, `requireNoLoginForAPod: for _, p := range programsOnNewServers() {`)
	for _, p := range programsOnNewServers() {
		if s.native == nil {
			p.user = userOnTodaysServers(p)
		}
		if p.user == "" {
			continue
		}
		s.requireIn(t, s.sessions[0], p).Close()
		conn, err := nats.Connect(s.sessions[0], nats.UserInfo(p.user, s.platformToken(t, podAccount)), nats.CustomInboxPrefix(p.inbox), nats.NoReconnect())
		if err == nil {
			conn.Close()
		}
		if !errors.Is(err, nats.ErrAuthorization) {
			t.Errorf("an agent's pod that asks for the login of %s gets %v, want %v", p, err, nats.ErrAuthorization)
		}
	}
}
