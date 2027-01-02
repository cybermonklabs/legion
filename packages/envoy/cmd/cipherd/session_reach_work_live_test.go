//go:build unix && testhooks

package main

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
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
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// newWorkStand is newReachStand with the built program of each service in the place of its package. The role service
// has its program on today's servers alone: it takes one list of servers, and its groups stand beside the log.
func newWorkStand(t *testing.T, onNewServers bool) *reachStand {
	t.Helper()
	s := newReachServers(t, cmdtest.Command{Name: "broker"}, onNewServers)
	s.makesReachStores(t)
	s.letsIn(t, startsOnNative)
	s.startsMailPrograms(t)
	if onNewServers {
		s.servesRoles(t, slog.New(slog.DiscardHandler))
		return s
	}
	s.makesRoleStores(t)
	startsProgram(t, "role-service", "ENVOY_ROLE_LISTEN_ADDR=:", "NATS_URLS="+strings.Join(s.todays, ","), "NATS_SERVICE_TOKEN_FILE="+s.tokenOf(t, config.NATSRoleService))
	return s
}

// startsMailPrograms runs the built programs of fan-out and the read service.
func (s *reachStand) startsMailPrograms(t *testing.T) {
	t.Helper()
	todays, sessions := strings.Join(s.todays, ","), strings.Join(s.sessions, ",")
	fanout := []string{"NATS_URLS=" + todays, "ENVOY_FANOUT_NATS_TOKEN_FILE=" + s.tokenOf(t, config.NATSFanout)}
	reads := []string{"ENVOY_CATCHUP_NATS_URLS=" + todays, "ENVOY_CATCHUP_NATS_TOKEN_FILE=" + s.tokenOf(t, config.NATSCatchupStore)}
	if s.native != nil {
		fanout, reads = append(fanout, "NATIVE_NATS_URLS="+sessions), append(reads, "ENVOY_CATCHUP_NATIVE_NATS_URLS="+sessions)
	}
	startsProgram(t, "fanout", "ENVOY_FANOUT_HEALTH_PORT=", fanout...)
	s.comparesLists(t)
	startsProgram(t, "catchup", "ENVOY_CATCHUP_HEALTH_PORT=", reads...)
}

func builtProgram(name string) cmdtest.Command { return cmdtest.Command{Name: name, Dir: "../" + name} }

// startsProgram runs a built program until the test ends, and returns once it is ready. Listens is the setting that
// takes its port, which is reserved on every address, since the program listens on all of them.
func startsProgram(t *testing.T, name, listens string, settings ...string) {
	t.Helper()
	reservation, port, err := testport.Reserve(&syscall.SockaddrInet4{})
	if err != nil {
		t.Fatalf("reserve a port for %s: %v", name, err)
	}
	t.Cleanup(func() { _ = syscall.Close(reservation) })
	command := exec.Command(cmdtest.BuildCommand(t, builtProgram(name)))
	command.Env = append(settings, listens+strconv.Itoa(port))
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
		answer, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/readyz", port))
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
	maker := s.makers[""]
	js, ctx := jetStreamOf(t, maker), testwait.Context(t)
	for name, config := range rolestoretest.Configs() {
		switch info, err := js.StreamInfo(name, nats.Context(ctx)); {
		case errors.Is(err, nats.ErrStreamNotFound):
			metadata := map[string]string{bus.StreamIDMetadataKey: id.New()}
			maps.Copy(metadata, config.Metadata)
			config.Replicas, config.Metadata = len(s.todays), metadata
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
	const topic = "notifications.team.example.round"
	p.follows(t, topic)
	p.requireGets(t, s.publishes(t, contracts.LegacyAgentSubject(p.name)), s.publishes(t, topic))
	testwait.Until(t, "the read service to list no mail", func() ([]native.SessionMailCopy, bool) {
		page := p.readsMail(t, native.SessionMailRequest{})
		return page.Copies, len(page.Copies) == 0
	})
}

// requireRoleRound has one session send to a role that the other holds.
func (s *reachStand) requireRoleRound(t *testing.T, holder, sender *reachSession) {
	t.Helper()
	if s.native != nil {
		if answer := sender.sendsToARole(t, sender.name); answer.Outcome != native.RoleSendOutcomeDelivered {
			t.Fatalf("the role service answers %+v, want delivered", answer)
		}
		if pass := testwait.Receive(t, "the listener to get the message", s.passes); pass.Caller.Session != sender.name {
			t.Errorf("the listener gets the message from %q, want %q", pass.Caller.Session, sender.name)
		}
		return
	}
	claim, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: "reviewer", Project: project, ClientInstanceID: holder.instance, Mode: native.RoleClaimModeSoft})
	if err != nil {
		t.Fatal(err)
	}
	held := native.HeldRole{Role: "reviewer", Project: project, HolderEpoch: testwait.Until(t, "the session to hold the role", func() (native.RoleClaimAnswer, bool) {
		answer, err := native.DecodeRoleClaimAnswer(holder.asksRoleService(t, native.RoleCallVerbClaim, claim))
		if err != nil {
			t.Fatal(err)
		}
		return answer, answer.Result == native.RoleClaimResultHeld
	}).HolderEpoch}
	if answer := sender.sendsToARole(t, sender.name); answer.Outcome != native.RoleSendOutcomeDelivered {
		t.Fatalf("the role service answers %+v, want delivered", answer)
	}
	request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: held})
	if err != nil {
		t.Fatal(err)
	}
	page, err := native.DecodeRoleCatchupAnswer(holder.asksRoleService(t, native.RoleCallVerbCatchup, request))
	if err != nil || len(page.Copies) != 1 || !strings.Contains(page.Copies[0].Body, "read this") {
		t.Fatalf("the role's mail is %+v (%v), want the one message", page, err)
	}
	if request, err = native.EncodeRoleReceiptRequest(native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq}); err != nil {
		t.Fatal(err)
	}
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
