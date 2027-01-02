package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	roleserver "github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestTheRoleServiceNeedsAMachineID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, delivery, machineID string
		refusal                   string
	}{
		{"service without an id", "service", "", "ENVOY_MACHINE_ID is required"},
		{"service with an empty id", "service", " ", "ENVOY_MACHINE_ID is required"},
		{"service with a dot in the id", "service", "example.dispatch", "ENVOY_MACHINE_ID is no id"},
		{"service with an id", "service", "dispatch", ""},
		{"service with a slash in the id", "service", "a/b", ""},
		{"service with a backslash in the id", "service", `a\b`, ""},
		{"listener with an id", "listener", "dispatch", ""},
		{"listener without an id", "listener", "", ""},
		{"listener with a dot in the id", "listener", "example.dispatch", ""},
		{"no setting", "", "", ""},
		{"an unknown value", "Service", "dispatch", "DISPATCH_ROLE_DELIVERY"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{roleDeliverySetting: row.delivery, machineIDSetting: row.machineID}))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("the start answered %v, want a refusal that says %q", err, row.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("the start was refused: %v", err)
			}
			want, id := deliveryListener, bus.ListenerSpelling(row.machineID)
			if row.delivery == roleDeliveryService {
				want = roleDeliveryService
			}
			if boot.RoleDelivery != want || boot.RoleCaller.MachineID != id {
				t.Errorf("the server delivers by %q as %q, want %q as %q", boot.RoleDelivery, boot.RoleCaller.MachineID, want, id)
			}
		})
	}
	for _, row := range []struct{ name, delivery, machineID, refusal string }{
		{"sessions at envoy without an id", "envoy", "", "ENVOY_MACHINE_ID is required at DISPATCH_SESSION_DELIVERY=envoy"},
		{"sessions at envoy with a dot in the id", "envoy", "example.dispatch", "ENVOY_MACHINE_ID is no id for DISPATCH_SESSION_DELIVERY=envoy"},
		{"sessions at envoy with a slash in the id", "envoy", "a/b", ""},
		{"sessions at envoy with an id", "envoy", "dispatch", ""},
		{"sessions at the listener without an id", "listener", "", ""},
		{"sessions at the role service's word", "service", "dispatch", `DISPATCH_SESSION_DELIVERY="service" (expected listener, envoy or unset)`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{sessionDeliverySetting: row.delivery, machineIDSetting: row.machineID}))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("the start answered %v, want a refusal that says %q", err, row.refusal)
				}
				return
			}
			if err != nil || boot.SessionDelivery != row.delivery || boot.RoleDelivery != deliveryListener {
				t.Errorf("the start answered %v, with sessions at %q and roles at %q, want %q and %q", err, boot.SessionDelivery, boot.RoleDelivery, row.delivery, deliveryListener)
			}
		})
	}
	t.Run("each command without an id", func(t *testing.T) {
		t.Parallel()
		env := map[string]string{
			"DATABASE_URL":      "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1",
			roleDeliverySetting: roleDeliveryService,
		}
		workerless := maps.Clone(env)
		workerless["DISPATCH_ROLES"] = "api,rooms"
		sessions := maps.Clone(env)
		delete(sessions, roleDeliverySetting)
		sessions[sessionDeliverySetting] = sessionDeliveryEnvoy
		for _, row := range []struct {
			env     map[string]string
			command []string
		}{
			{env, []string{"config", "check"}}, {env, []string{"migrate"}}, {env, nil},
			{workerless, []string{"config", "check"}}, {workerless, []string{"migrate"}},
			{sessions, []string{"config", "check"}}, {sessions, []string{"migrate"}}, {sessions, nil},
		} {
			code, out, errOut := runReleaseCommand(t, row.env, row.command...)
			if code != 1 || !strings.Contains(out+errOut, machineIDSetting) {
				t.Errorf("envoy-dispatch %v with DISPATCH_ROLES=%q: exit %d, want 1 and an answer that names %s:\n%s%s",
					row.command, row.env["DISPATCH_ROLES"], code, machineIDSetting, out, errOut)
			}
		}
	})
}

// A process that serves the API alone has no role sender. Its replies are still judged by the setting
// (answeredBy in internal/dispatch/api/conversations).
func TestAProcessThatServesTheAPIAloneKnowsHowRolesAreSentTo(t *testing.T) {
	t.Parallel()
	for _, delivery := range []string{roleDeliveryService, deliveryListener} {
		boot, err := resolveBootConfig(bootEnvironment(map[string]string{
			roleDeliverySetting: delivery, machineIDSetting: "dispatch", "DISPATCH_ROLES": "api",
		}))
		if err != nil {
			t.Fatalf("the start at %s was refused: %v", delivery, err)
		}
		deps := (&startupState{boot: boot}).postsDeps()
		if want := delivery == roleDeliveryService; deps.RolesAtService != want || deps.RoleSender != nil {
			t.Errorf("at %s the API of a process without the worker reads roles at the service: %t, with a sender: %t, want %t and none",
				delivery, deps.RolesAtService, deps.RoleSender != nil, want)
		}
		if recipients := (&startupState{boot: boot}).roleHolderDeps(nil); recipients.RolesAtService != (delivery == roleDeliveryService) || recipients.RoleSender != nil {
			t.Errorf("at %s a write names its recipients as at the service: %t, with a sender: %t, want the setting's own answer and none",
				delivery, recipients.RolesAtService, recipients.RoleSender != nil)
		}
	}
}

type storingRoleSender struct{}

func (storingRoleSender) Send(_ context.Context, _ roleserver.Caller, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
	return native.RoleSendAnswer{PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeStored, EventID: "evt-stored"}, nil
}

func TestASlashInTheMachineIDKeepsTheEndpointsInReach(t *testing.T) {
	t.Parallel()
	const id = "a/b"
	ctx := testwait.Context(t)
	boot := resolveWith(t, map[string]string{sessionDeliverySetting: sessionDeliveryEnvoy, machineIDSetting: id})
	seed, public := testnats.User(t)
	listenerSeed, listenerPublic := testnats.User(t)
	hub := testnats.StartGranted(t, grantedBy(public, natsgrant.Dispatch(id, natslayout.StoreAccountWords())),
		grantedBy(listenerPublic, natsgrant.DispatchListener(id, natslayout.StoreAccountWords())))
	listener, err := testnats.ConnectSeed(t, hub.URL(), listenerSeed)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	subject, err := native.DispatchEndpointSubject(native.DispatchEndpointInterestsList, bus.ListenerSpelling(id))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := listener.QueueSubscribe(subject, bus.DispatchEndpointsQueue, func(asked *natsgo.Msg) {
		answer, _ := json.Marshal(listenerwire.InterestsListAnswer{
			RequestID: listenerwire.ReadDispatchRequestNames(asked.Data).RequestID, Outcome: listenerwire.DispatchOutcomeInterests, Interests: []listenerwire.InterestRow{},
		})
		_ = asked.Respond(answer)
	}); err != nil {
		t.Fatal(err)
	}
	if err := listener.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	sessions, sends, err := connectSessions(boot.MachineID, []string{hub.URL()}, testnats.SeedOnly(seed), natscred.EnvironmentCredential(testnats.SeedOnly(seed)), bus.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatalf("connect Dispatch to the endpoints: %v", err)
	}
	t.Cleanup(sessions.Close)
	t.Cleanup(sends.Close)
	if _, err := sessions.Follows(ctx, "INFRA-1"); err != nil {
		t.Errorf("Dispatch asked the endpoints as %q and got %v", id, err)
	}
}

func grantedBy(public string, permissions ...natsgrant.Permissions) testnats.GrantedUser {
	user := testnats.GrantedUser{Public: public}
	for _, granted := range permissions {
		user.Grant.Publish.Allow = append(user.Grant.Publish.Allow, granted.Publish...)
		user.Grant.Publish.Deny = append(user.Grant.Publish.Deny, granted.PublishDeny...)
		user.Grant.Subscribe.Allow = append(user.Grant.Subscribe.Allow, granted.Subscribe...)
		user.Grant.Subscribe.Deny = append(user.Grant.Subscribe.Deny, granted.SubscribeDeny...)
	}
	return user
}

func TestARoleSendGetsItsAnswerUnderItsReplyPrefix(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"dispatch", "a/b"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			caller, spelled := resolveWith(t, map[string]string{roleDeliverySetting: roleDeliveryService, machineIDSetting: id}).RoleCaller, bus.ListenerSpelling(id)
			sends, err := natsgrant.RoleDispatch(id)
			if err != nil {
				t.Fatal(err)
			}
			seed, public := testnats.User(t)
			serviceSeed, servicePublic := testnats.User(t)
			hub := testnats.StartGranted(t, grantedBy(public, natsgrant.Dispatch(id, natslayout.StoreAccountWords()), sends), grantedBy(servicePublic, natsgrant.RoleService()))

			serving, err := envoybustest.Dial("envoy-role-service", []string{hub.URL()}, testnats.SeedOnly(serviceSeed), envoybustest.WithInboxPrefix(natsgrant.RoleServiceInbox))
			if err != nil {
				t.Fatalf("connect the role service: %v", err)
			}
			t.Cleanup(serving.Close)
			lease, err := native.EncodeRoleLeaseRead(native.RoleLeaseRead{
				Result: native.LeaseResultLease, HolderEpoch: 3, Holder: &native.RoleLeaseHolder{Session: "ses_reviewer", HolderState: native.HolderLive},
			})
			if err != nil {
				t.Fatal(err)
			}
			service := native.RoleGroupState{Side: native.RoleGroupSideService, Number: 1}
			page, err := native.EncodeRoleHoldersAnswer(native.RoleHoldersAnswer{
				Result: native.RoleHoldersResultPage, Small: service, Rest: service,
				Holders: []native.RoleHeldBy{{HeldRole: native.HeldRole{Role: "reviewer", Project: "INFRA", HolderEpoch: 3}, Session: "ses_reviewer"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			for verb, answer := range map[string][]byte{native.RoleCallVerbRead: lease, native.RoleHoldersVerb: page} {
				if _, err := serving.QueueSubscribe(native.RoleServicePrefix+verb+".>", native.RoleServiceName, func(request *natsgo.Msg) {
					if _, by, ok := native.ParseRoleServiceSubject(request.Subject); ok && native.ValidRoleServiceReply(request.Reply, by) {
						_ = request.Respond(answer)
					}
				}); err != nil {
					t.Fatalf("answer the %s calls: %v", verb, err)
				}
			}
			var served logtest.Buffer
			endpoint, err := roleserver.Serve(serving, storingRoleSender{}, nil, roleserver.NewSends(metrics.New()), slog.New(slog.NewJSONHandler(&served, nil)))
			if err != nil {
				t.Fatalf("serve the role service: %v", err)
			}
			t.Cleanup(func() { _ = endpoint.Stop(ctx) })
			if err := serving.FlushWithContext(ctx); err != nil {
				t.Fatal(err)
			}
			admin := testnats.Connect(t, hub.AdminURL)
			requests, err := admin.SubscribeSync(caller.Subject)
			if err != nil {
				t.Fatal(err)
			}
			if err := admin.FlushWithContext(ctx); err != nil {
				t.Fatal(err)
			}

			client, err := connectRoleService(caller, []string{hub.URL()}, testnats.SeedOnly(seed), natscred.EnvironmentCredential(testnats.SeedOnly(seed)))
			if err != nil {
				t.Fatalf("connect Dispatch to the role service: %v", err)
			}
			t.Cleanup(client.Close)
			sender := dispatchenvoy.NewRoleSender(caller, client, clock.Real(), slog.New(slog.DiscardHandler))
			const role, key = "INFRA.reviewer", "publish.a-post"
			message := contracts.Message{Source: "dispatch", Text: "look at this"}
			answer := sender.Send(ctx, rolesend.Request{
				Role: role, PublicationID: key, Projects: []string{"INFRA"},
				Envelope: contracts.MessageEnvelope(message, contracts.RoleTopicPrefix+role, key),
			})
			if want := (rolesend.Answer{Outcome: rolesend.Stored, EventID: "evt-stored"}); answer != want {
				state, words := client.ReplyState()
				t.Fatalf("the send answered %+v, want %+v; the replies are %s %s; the role service logged %s", answer, want, state, words, served.String())
			}
			request, err := requests.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatalf("read Dispatch's request: %v", err)
			}
			if prefix := "_INBOX_envoy.dispatch." + spelled + ".roles."; !strings.HasPrefix(request.Reply, prefix) {
				t.Errorf("Dispatch takes its answer on %s, want it under %s", request.Reply, prefix)
			}
			reader := dispatchenvoy.NewRoleReader(caller, client, clock.Real(), slog.New(slog.DiscardHandler))
			if holder, err := reader.Holder(ctx, role); err != nil || holder != (dispatchenvoy.RoleHolder{SessionID: "ses_reviewer", Epoch: 3}) {
				t.Errorf("the read of %s answered %+v (%v), want ses_reviewer under claim 3", role, holder, err)
			}
			if held, err := reader.Holders(ctx); err != nil || held.Holders[contracts.RoleClaimKey("INFRA", "reviewer")] != "ses_reviewer" {
				t.Errorf("the read of the holders answered %+v (%v), want ses_reviewer for %s", held, err, role)
			}

			for _, foreign := range []string{"_INBOX.example", "_INBOX_envoy.dispatch." + spelled + ".outbox.example"} {
				answers, err := admin.SubscribeSync(foreign)
				if err != nil {
					t.Fatal(err)
				}
				if err := admin.PublishMsg(&natsgo.Msg{Subject: request.Subject, Reply: foreign, Data: request.Data}); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "the role service to drop the same request with its reply on "+foreign, func() bool {
					return strings.Contains(served.String(), `"reply":"`+foreign+`"`)
				})
				for _, conn := range []*natsgo.Conn{serving, admin} {
					if err := conn.FlushWithContext(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if pending, _, err := answers.Pending(); err != nil || pending != 0 {
					t.Errorf("%d answers came on %s (%v), want none", pending, foreign, err)
				}
			}
		})
	}
}
