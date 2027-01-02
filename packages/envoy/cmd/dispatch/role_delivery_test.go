package main

import (
	"context"
	"encoding/json"
	"log/slog"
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

func TestADispatchOnNATSNeedsAMachineIDAndTakesNoOldWay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, role, session, machineID, natsDisabled string
		refusal                                      string
	}{
		{name: "no id", refusal: "ENVOY_MACHINE_ID is required"},
		{name: "a blank id", machineID: " ", refusal: "ENVOY_MACHINE_ID is required"},
		{name: "a dot in the id", machineID: "example.dispatch", refusal: "ENVOY_MACHINE_ID is no id"},
		{name: "an id", machineID: "dispatch"},
		{name: "a slash in the id", machineID: "a/b"},
		{name: "a backslash in the id", machineID: `a\b`},
		{name: "roles at the listener", role: "listener", machineID: "dispatch", refusal: `DISPATCH_ROLE_DELIVERY="listener" (expected service or unset)`},
		{name: "another case", role: "Service", machineID: "dispatch", refusal: `DISPATCH_ROLE_DELIVERY="Service" (expected service or unset)`},
		{name: "roles at the service", role: "service", machineID: "dispatch"},
		{name: "sessions through the listener", session: "listener", machineID: "dispatch", refusal: `DISPATCH_SESSION_DELIVERY="listener" (expected envoy or unset)`},
		{name: "another case for sessions", session: "Envoy", machineID: "dispatch", refusal: `DISPATCH_SESSION_DELIVERY="Envoy" (expected envoy or unset)`},
		{name: "sessions at Envoy", session: "envoy", machineID: "dispatch"},
		{name: "no NATS and no id", natsDisabled: "1"},
		{name: "no NATS and sessions at Envoy", session: "envoy", natsDisabled: "1"},
		{name: "no NATS and sessions through the listener", session: "listener", natsDisabled: "1", refusal: "DISPATCH_SESSION_DELIVERY"},
		{name: "no NATS and roles at the service", role: "service", natsDisabled: "1"},
		{name: "no NATS and roles at the listener", role: "listener", natsDisabled: "1", refusal: "DISPATCH_ROLE_DELIVERY"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				roleDeliverySetting: row.role, sessionDeliverySetting: row.session, machineIDSetting: row.machineID, "DISPATCH_NATS_DISABLED": row.natsDisabled,
			}))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("the start answered %v, want a refusal that says %q", err, row.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("the start was refused: %v", err)
			}
			if want := bus.ListenerSpelling(row.machineID); boot.RoleCaller.MachineID != want {
				t.Errorf("the server asks the role service as %q, want %q", boot.RoleCaller.MachineID, want)
			}
		})
	}
	t.Run("each command", func(t *testing.T) {
		t.Parallel()
		const unreached = "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
		withoutID := map[string]string{"DATABASE_URL": unreached, machineIDSetting: ""}
		withoutIDOrWorker := map[string]string{"DATABASE_URL": unreached, machineIDSetting: "", "DISPATCH_ROLES": "api,rooms"}
		rolesAtListener := map[string]string{"DATABASE_URL": unreached, roleDeliverySetting: "listener"}
		sessionsAtListener := map[string]string{"DATABASE_URL": unreached, sessionDeliverySetting: "listener"}
		for _, row := range []struct {
			env     map[string]string
			names   string
			command []string
		}{
			{withoutID, machineIDSetting, []string{"config", "check"}}, {withoutID, machineIDSetting, []string{"migrate"}}, {withoutID, machineIDSetting, nil},
			{withoutIDOrWorker, machineIDSetting, []string{"config", "check"}}, {withoutIDOrWorker, machineIDSetting, []string{"migrate"}},
			{rolesAtListener, roleDeliverySetting, []string{"config", "check"}}, {rolesAtListener, roleDeliverySetting, []string{"migrate"}}, {rolesAtListener, roleDeliverySetting, nil},
			{sessionsAtListener, sessionDeliverySetting, []string{"config", "check"}}, {sessionsAtListener, sessionDeliverySetting, []string{"migrate"}}, {sessionsAtListener, sessionDeliverySetting, nil},
		} {
			code, out, errOut := runReleaseCommand(t, row.env, row.command...)
			if code != 1 || !strings.Contains(out+errOut, row.names) {
				t.Errorf("envoy-dispatch %v with %v: exit %d, want 1 and an answer that names %s:\n%s%s",
					row.command, row.env, code, row.names, out, errOut)
			}
		}
	})
}

type storingRoleSender struct{}

func (storingRoleSender) Send(_ context.Context, _ roleserver.Caller, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
	return native.RoleSendAnswer{PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeStored, EventID: "evt-stored"}, nil
}

func TestASlashInTheMachineIDKeepsTheEndpointsInReach(t *testing.T) {
	t.Parallel()
	const id = "a/b"
	ctx := testwait.Context(t)
	boot := resolveWith(t, map[string]string{machineIDSetting: id})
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
			caller, spelled := resolveWith(t, map[string]string{machineIDSetting: id}).RoleCaller, bus.ListenerSpelling(id)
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
