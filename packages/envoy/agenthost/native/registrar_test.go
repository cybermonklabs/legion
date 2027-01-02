package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestNativeTopicRemovals(t *testing.T) {
	const kept, removed = "notifications.team.keep", "notifications.team.remove"
	rig := startHub(t)
	cfg := rig.config(t, newSink(), newStore(t), "native")
	cfg.Registration.Topics = []string{removed}
	inbound, stop := startFixture(t, cfg)
	defer stop()
	take(t, rig.beats)
	await(t, "the initial topic", func() bool { return slices.Contains(rig.mail.Topics(), removed) })
	registration := inbound.(abi.Registrar)
	if answer, err := registration.Follow(t.Context(), []string{"team.keep", "team.remove"}); err != nil ||
		answer.RegistrationError != "" || !slices.Equal(answer.Added, []string{kept}) || !slices.Equal(answer.Already, []string{removed}) {
		t.Fatalf("follow: %+v, %v", answer, err)
	}
	answer, err := registration.Unfollow(t.Context(), []string{removed, "notifications.agent." + testSession})
	if err != nil || answer.RegistrationError != "" || !slices.Equal(answer.Removed, []string{removed}) || !slices.Equal(answer.Kept, []string{"notifications.agent." + testSession}) {
		t.Fatalf("unfollow: %+v, %v", answer, err)
	}
	if got := rig.mail.Topics(); !slices.Equal(got, []string{kept}) {
		t.Fatalf("the read service still has topics %v, want %q", got, kept)
	}
	view, err := registration.Describe(t.Context())
	if err != nil || !slices.Equal(view.Topics, []abi.Topic{{Topic: kept, Source: "both"}}) {
		t.Fatalf("describe after removal: %+v, %v", view, err)
	}
	_, err = registration.Unfollow(t.Context(), []string{"team.>.unexpected"})
	if problem, ok := errors.AsType[*agentsocket.Error](err); !ok || problem.Code != "invalid" {
		t.Fatalf("invalid removal had %v", err)
	}
	stop()
	resumed, end := startFixture(t, cfg)
	defer end()
	registered := resumed.(abi.Registrar)
	answer, err = registered.Follow(t.Context(), []string{removed})
	if err != nil || answer.RegistrationError != "" || !slices.Equal(answer.Added, []string{removed}) {
		t.Fatalf("follow after restart: %+v, %v", answer, err)
	}
}

func TestNativeRoleMailPreservesAuthenticatedSource(t *testing.T) {
	const role = "ACME.reviewer"
	rig := startHub(t)
	world := rig.roleService(t)
	sink := newSink()
	cfg := rig.config(t, sink, newStore(t), "native")
	cfg.FixedRole = role
	inbound, stop := startFixture(t, cfg)
	defer stop()
	beat := take(t, rig.beats)
	world.Seen(testSession, beat.Presence.ClientInstanceID)
	registration := inbound.(abi.Registrar)
	if _, err := registration.Role(t.Context(), "ACME.other"); err == nil {
		t.Fatal("the native registrar let the session replace its assigned role")
	} else if problem, ok := errors.AsType[*agentsocket.Error](err); !ok || problem.Code != "role_fixed" {
		t.Fatalf("the assigned role was refused with %v", err)
	}
	if answer, err := registration.Role(t.Context(), role); err != nil || answer.Role != role {
		t.Fatalf("role claim: %+v, %v", answer, err)
	}
	if view, err := registration.Describe(t.Context()); err != nil || view.Role != role {
		t.Fatalf("describe after role claim: %+v, %v", view, err)
	}

	forged := rig.roleSend(t, "publish.forged", "dispatch", "forged role message")
	if got := forged.Header.Get(micro.ErrorCodeHeader); got != "403" {
		t.Fatalf("the role service accepted a forged source: status %q, body %s", got, forged.Data)
	}
	valid := rig.roleSend(t, "publish.valid", "agent", "valid role message")
	answer, err := native.DecodeRoleSendAnswer(valid.Data)
	if err != nil || (answer.Outcome != native.RoleSendOutcomeStored && answer.Outcome != native.RoleSendOutcomeDelivered) {
		t.Fatalf("the valid role send had %s, %v", valid.Data, err)
	}
	got := take(t, sink.messages)
	if !strings.Contains(got.msg.Text, "valid role message") || got.msg.From != "agent:ses_example_sender" {
		t.Fatalf("terminal got %#v, want authenticated role mail", got.msg)
	}
	got.settle(abi.Evidence{Status: abi.Applied})
	mailbox := rolemailbox.Name(rolelease.Role{Project: "ACME", Name: "reviewer"}.Mailbox())
	await(t, "receipt of role mail", func() bool {
		unread, err := world.Mail.Subjects(t.Context(), mailbox)
		if err != nil {
			t.Fatal(err)
		}
		return len(unread) == 0
	})
	select {
	case msg := <-sink.messages:
		t.Fatalf("unexpected role delivery %#v", msg.msg)
	default:
	}
}

type liveRoleMail struct {
	roleservice.Notices
	conn *nats.Conn
}

func (l liveRoleMail) Push(ctx context.Context, subject string, body []byte) error {
	if err := l.conn.Publish(subject, body); err != nil {
		return err
	}
	return l.Notices.Push(ctx, subject, body)
}

func (h *hub) roleService(t *testing.T) *storetest.World {
	t.Helper()
	world := storetest.NewWorldOn(time.Now)
	logger := slog.New(slog.DiscardHandler)
	registry := metrics.New()
	sends := server.NewSends(registry)
	stores := world.Stores()
	stores.Notices = liveRoleMail{stores.Notices, h.admin}
	engine := roleservice.New(stores, roleservice.Options{Now: world.Now, Logger: logger, Signals: roleservice.NewSignals(registry)})
	go engine.Run(t.Context())
	if _, err := h.admin.Subscribe(native.RoleServicePrefix+">", func(message *nats.Msg) {
		if answer := server.AnswerCall(engine, nil, logger, message.Subject, message.Reply, message.Header, message.Data); answer != nil {
			if err := message.Respond(answer); err != nil {
				t.Error(err)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	own := server.Own{Engine: func() *roleservice.Engine { return engine }, Sends: sends, Logger: logger}
	endpoint, err := server.Serve(h.admin, own, nil, sends, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = endpoint.Stop(testnats.Context(t)) })
	if err := h.admin.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return world
}

func (h *hub) roleSend(t *testing.T, publication, source, words string) *nats.Msg {
	t.Helper()
	const sender = "ses_example_sender"
	scope := native.TokenAnswer{Scope: native.RoleScopeNamed, Projects: []string{"ACME"}, BindingGeneration: 1, OnBehalfOf: "service:fixture-sender", Member: native.TokenMemberFull}
	contextID, err := scope.ContextID(sender)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.RoleSendSubject(native.RoleCallerSession, sender, contextID)
	if err != nil {
		t.Fatal(err)
	}
	prefix, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, sender, contextID)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(listenerwire.Envelope{
		Format: 1, EventID: publication, SourceEventID: publication, Source: source, SourceSession: sender,
		Topic: "notifications.role.ACME.reviewer", Payload: words, PayloadSummary: words, IssuedAt: time.Now().UnixMilli(), DedupeKey: publication, TraceID: publication,
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := native.EncodeRoleSendRequest(native.RoleSendRequest{
		PublicationID: publication, Role: "reviewer", Project: "ACME", Projects: []string{"ACME"}, Envelope: body,
		DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &scope},
	})
	if err != nil {
		t.Fatal(err)
	}
	replies, err := h.admin.SubscribeSync(fmt.Sprint(prefix, ".", publication))
	if err != nil {
		t.Fatal(err)
	}
	defer replies.Unsubscribe()
	if err := h.admin.PublishRequest(subject, replies.Subject, request); err != nil {
		t.Fatal(err)
	}
	answer, err := replies.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	return answer
}
