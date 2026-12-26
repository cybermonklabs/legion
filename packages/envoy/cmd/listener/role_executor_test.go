package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

func executorAction(t *testing.T, name, holder, publication string) native.RoleExecuteRequest {
	t.Helper()
	role := contracts.RoleClaimKey("INFRA", name)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "executor-"+publication)
	item.Source, item.SourceSession = "dispatch", ""
	item.DedupeKey = "dispatch." + publication
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	origin := "envoy.roles.v1.send.dispatch.dispatch"
	digest, err := native.ComputePublicationDigest(native.StatedSender(body), native.MsgIDPublicationID(publication), origin)
	if err != nil {
		t.Fatal(err)
	}
	created := time.Now().UTC().Truncate(time.Millisecond)
	a := native.RoleExecuteRequest{
		AdmissionKey:      "adm.1." + strings.Repeat("a", 64),
		Generation:        1,
		PublicationID:     publication,
		Role:              role,
		Project:           "INFRA",
		OriginSubject:     origin,
		PublicationDigest: digest.String(),
		StatedSender:      native.StatedSender(body),
		SenderKind:        "dispatch",
		CreatedAt:         created,
		Deadline:          created.Add(71 * time.Hour),
		Kind:              "keep",
		Target:            bus.KeptRoleSubject(role),
		Envelope:          body,
		MessageID:         bus.KeptMsgID(bus.MsgIDKey(item).String(), role),
		DeliveryMode:      "ordinary",
	}
	if holder != "" {
		a.Kind, a.Target, a.IDForm = "forward", contracts.LegacyAgentSubject(holder), "legacy"
		a.Holder = &native.RoleActionHolder{Session: holder, Process: "process-one", HolderState: "live"}
		a.MessageID = contracts.RoleForwardDedupeKey(item, holder) + ":" + a.Target
	}
	a.MsgID = a.MessageID
	return a
}

func executorRig(t *testing.T) (roleExecutor, *bus.Client) {
	t.Helper()
	_, uri := testnats.Start(t)
	client := setupPublishTestClientOn(t, uri)
	harness := newListenerDeliveryHarnessOn(t, client)
	cfg := harness.config
	runner := &roleturn.Runner{
		Mailbox:   listenerRoleMailbox{client: client},
		Writer:    "executor-test",
		Duration:  3 * time.Second,
		ReadLease: func(context.Context, string) (*rolelease.Lease, error) { return nil, nil },
	}
	cfg.roleTurns = runner
	return roleExecutor{cfg: cfg, turns: runner}, client
}

func TestExecutorKeepsExactEndedOwnStampedLink(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	a := executorAction(t, "executor-own-ended", "", "keep-one")
	first, err := e.execute(ctx, a)
	if err != nil || first.Outcome != "own_copy" || first.Copy == nil {
		t.Fatalf("first keep = %+v, %v", first, err)
	}
	if _, err = client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(a.Role), []byte(`{"kept":`+native.FormatSequence(first.Copy.Sequence)+`}`), 0); err != nil {
		t.Fatal(err)
	}
	replay, err := e.execute(ctx, a)
	if err != nil || replay.Outcome != "own_copy" || replay.Copy == nil || replay.Copy.Sequence != first.Copy.Sequence {
		t.Fatalf("ended own link replay = %+v, %v", replay, err)
	}
	last, err := client.LastStoredMessage(ctx, a.Target)
	if err != nil || last.Sequence != first.Copy.Sequence || strings.Contains(last.MsgID, ":after:") {
		t.Fatalf("own action appended past ended link: %+v, %v", last, err)
	}
}

func TestExecutorPreservesRecordedForwardTargetAndID(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	a := executorAction(t, "executor-exact-forward", "ses_exact_holder", "forward-one")
	claimRoleWith(t, listenerDeliveryHarness{registry: e.cfg.registry, sessions: e.cfg.sessions}, "ses_new_holder", a.Role, session.SessionEntry{MachineID: "new-machine", SelfSubscribed: true})
	result, err := e.execute(ctx, a)
	if err != nil || result.Outcome != "own_copy" {
		t.Fatalf("exact forward = %+v, %v", result, err)
	}
	stored, err := client.LastStoredMessage(ctx, "notifications.agent.ses_exact_holder")
	if err != nil {
		t.Fatal(err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatal(err)
	}
	if stored.MsgID != "envoy.role.forward.dispatch.forward-one:notifications.agent.ses_exact_holder" ||
		item.DedupeKey != "envoy.role.forward.dispatch.forward-one" ||
		stored.Headers.Get(native.HeaderOriginSubject) != a.OriginSubject ||
		stored.Headers.Get(native.HeaderPublicationDigest) != a.PublicationDigest {
		t.Fatalf("immutable forward changed: %+v, %+v", stored, item)
	}
	if _, err := client.LastStoredMessage(ctx, "notifications.agent.ses_new_holder"); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("executor rerouted to current holder: %v", err)
	}
}

func TestExecutorBindsForeignDuplicateAndRecordsPreemption(t *testing.T) {
	for _, foreign := range []bool{true, false} {
		t.Run(map[bool]string{true: "foreign duplicate", false: "preemption"}[foreign], func(t *testing.T) {
			e, client := executorRig(t)
			ctx := testwait.Context(t)
			a := executorAction(t, "executor-duplicate", "ses_duplicate", "duplicate")
			item, err := executorEnvelope(a)
			if err != nil {
				t.Fatal(err)
			}
			if !foreign {
				item.Payload = "preempted content"
			}
			ack, err := client.PublishStoredAck(ctx, a.Target, item, a.MsgID)
			if err != nil {
				t.Fatal(err)
			}
			result, err := e.execute(ctx, a)
			if err != nil {
				t.Fatal(err)
			}
			if foreign {
				binding, err := rolelease.DecodeFenceBinding(result.Binding)
				if err != nil || result.Outcome != "binding" || binding.Kind != rolelease.BindingForeignDuplicate || binding.Copy.Sequence != ack.Sequence {
					t.Fatalf("foreign result = %+v, binding %+v, %v", result, binding, err)
				}
				stored, err := client.LastStoredMessage(ctx, roleturn.BindingSubject(a.PublicationDigest))
				if err != nil || stored.MsgID != "role-binding:"+a.PublicationDigest {
					t.Fatalf("binding not durable before completion: %+v, %v", stored, err)
				}
			} else {
				if result.Outcome != "preempt" || len(result.Nonce) != 32 {
					t.Fatalf("preemption = %+v", result)
				}
				if _, err := client.LastStoredMessage(ctx, roleturn.BindingSubject(a.PublicationDigest)); !errors.Is(err, nats.ErrMsgNotFound) {
					t.Fatalf("preemption bound foreign content: %v", err)
				}
			}
		})
	}
}

func TestExecutorCancellationAndExpiredActionPublishNothing(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	a := executorAction(t, "executor-cancel", "", "cancel")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := e.execute(cancelled, a); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled act = %v", err)
	}
	a.CreatedAt = time.Now().Add(-72 * time.Hour)
	a.Deadline = a.CreatedAt.Add(71 * time.Hour)
	result, err := e.execute(ctx, a)
	if err != nil || result.Outcome != "not_sent" {
		t.Fatalf("expired act = %+v, %v", result, err)
	}
	if _, err := client.LastStoredMessage(ctx, a.Target); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("cancelled or expired act stored: %v", err)
	}
}

func TestExecutorAuthenticatesCompletionAndExecuteReplyBoundary(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	machine := "executor.machine"
	id := bus.ListenerSpelling(machine)
	scope := native.CanonicalScope{Scope: "all"}
	cctx, err := native.ListenerContextID(id, scope)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.RoleCompletionSubject(id, cctx)
	if err != nil {
		t.Fatal(err)
	}
	completions := make(chan native.RoleCompletionRequest, 1)
	sub, err := client.Connection().Subscribe(subject, func(msg *nats.Msg) {
		request, err := native.DecodeRoleCompletionRequest(msg.Data)
		if err != nil {
			return
		}
		_, caller, ok := native.ParseRoleServiceSubject(msg.Subject)
		if !ok {
			return
		}
		if _, err := native.ValidateRoleAuthority(caller, request.Authority, nil); err != nil {
			return
		}
		completions <- request
		body, _ := native.EncodeRoleCompletionAnswer(native.RoleCompletionAnswer{Outcome: "accepted"})
		_ = msg.Respond(body)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	stop, err := startRoleExecutor(ctx, machine, e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	a := executorAction(t, "executor-auth-complete", "", "complete")
	body, err := native.EncodeRoleExecuteRequest(a)
	if err != nil {
		t.Fatal(err)
	}
	untrusted, err := client.Connection().RequestWithContext(ctx, native.RoleExecuteSubject, body)
	if err != nil || len(untrusted.Data) == 0 {
		t.Fatalf("untrusted execution answer = %+v, %v; want refusal", untrusted, err)
	}
	reply := natsgrant.RoleStorageInbox + ".executor-test"
	answers, err := client.Connection().SubscribeSync(reply)
	if err != nil {
		t.Fatal(err)
	}
	defer answers.Unsubscribe()
	if err := client.Connection().PublishMsg(&nats.Msg{Subject: native.RoleExecuteSubject, Reply: reply, Data: body}); err != nil {
		t.Fatal(err)
	}
	answer, err := answers.NextMsgWithContext(ctx)
	if err != nil || len(answer.Data) != 0 {
		t.Fatalf("execute reply = %q, %v", answer.Data, err)
	}
	completion := testwait.Receive(t, "authenticated completion", completions)
	if completion.Action.Target != a.Target || completion.Action.MsgID != a.MsgID || completion.Authority.Ceiling == nil || completion.Authority.Ceiling.Scope != "all" {
		t.Fatalf("completion = %+v", completion)
	}
}

func TestExecutorRunsConcurrentActionsWithoutSerializing(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	machine := "executor-concurrent"
	id := bus.ListenerSpelling(machine)
	cctx, err := native.ListenerContextID(id, native.CanonicalScope{Scope: "all"})
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.RoleCompletionSubject(id, cctx)
	if err != nil {
		t.Fatal(err)
	}

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once
	e.turns.ReadLease = func(readCtx context.Context, role string) (*rolelease.Lease, error) {
		if role == contracts.RoleClaimKey("INFRA", "executor-concurrent-slow") {
			firstOnce.Do(func() { close(firstEntered) })
			select {
			case <-releaseFirst:
			case <-readCtx.Done():
				return nil, readCtx.Err()
			}
		}
		return nil, nil
	}
	sub, err := client.Connection().Subscribe(subject, func(msg *nats.Msg) {
		body, _ := native.EncodeRoleCompletionAnswer(native.RoleCompletionAnswer{Outcome: "accepted"})
		_ = msg.Respond(body)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	stop, err := startRoleExecutor(ctx, machine, e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		close(releaseFirst)
		stop()
	}()

	slowBody, err := native.EncodeRoleExecuteRequest(executorAction(t, "executor-concurrent-slow", "", "slow"))
	if err != nil {
		t.Fatal(err)
	}
	fastBody, err := native.EncodeRoleExecuteRequest(executorAction(t, "executor-concurrent-fast", "", "fast"))
	if err != nil {
		t.Fatal(err)
	}

	slowReply := natsgrant.RoleStorageInbox + ".concurrent-slow"
	fastReply := natsgrant.RoleStorageInbox + ".concurrent-fast"
	slowSub, err := client.Connection().SubscribeSync(slowReply)
	if err != nil {
		t.Fatal(err)
	}
	defer slowSub.Unsubscribe()
	fastSub, err := client.Connection().SubscribeSync(fastReply)
	if err != nil {
		t.Fatal(err)
	}
	defer fastSub.Unsubscribe()

	if err := client.Connection().PublishMsg(&nats.Msg{Subject: native.RoleExecuteSubject, Reply: slowReply, Data: slowBody}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "slow execution to enter turn read", firstEntered)
	if err := client.Connection().PublishMsg(&nats.Msg{Subject: native.RoleExecuteSubject, Reply: fastReply, Data: fastBody}); err != nil {
		t.Fatal(err)
	}
	fastAnswer, err := fastSub.NextMsgWithContext(ctx)
	if err != nil || len(fastAnswer.Data) != 0 {
		t.Fatalf("fast execution blocked behind slow execution: %q, %v", fastAnswer.Data, err)
	}
}

func TestExecutorHandlesPermissionRefusalGracefullyAndServesWhenGranted(t *testing.T) {
	t.Parallel()
	const machine = "executor-grant-check"
	asGrant := func(p natsgrant.Permissions) testnats.Grant {
		return testnats.Grant{
			Publish:   testnats.GrantRules{Allow: p.Publish, Deny: p.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny},
		}
	}
	plain := natsgrant.Listener(machine)
	execDelta, err := natsgrant.ListenerExecutor(machine)
	if err != nil {
		t.Fatal(err)
	}
	grantedPerm := natsgrant.Permissions{
		Publish:       append(append([]string{}, plain.Publish...), execDelta.Publish...),
		Subscribe:     append(append([]string{}, plain.Subscribe...), execDelta.Subscribe...),
		PublishDeny:   append(append([]string{}, plain.PublishDeny...), execDelta.PublishDeny...),
		SubscribeDeny: append(append([]string{}, plain.SubscribeDeny...), execDelta.SubscribeDeny...),
	}
	plainSeed, plainPublic := testnats.User(t)
	grantedSeed, grantedPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: plainPublic, Grant: asGrant(plain)},
		testnats.GrantedUser{Public: grantedPublic, Grant: asGrant(grantedPerm)},
	)
	bustest.ProvisionURL(t, server.AdminURL, 1)
	listenertest.ProvisionRoleLease(t, server.AdminURL, 1)
	owner, err := bus.ConnectOwningStream([]string{server.AdminURL}, bus.WithName("executor-grant-owner"), bus.WithEnvironment(testnats.SeedOnly("")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)

	plainClient, err := bus.Connect([]string{server.URL()}, bus.WithName("plain-listener"), bus.WithEnvironment(testnats.SeedOnly(plainSeed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(plainClient.Close)
	plainCfg := listenerDeliveryHandlerConfig{
		client:    plainClient,
		roleTurns: listenerRoleTurns(plainClient, bus.ListenerSpelling(machine)),
	}
	ctx := testwait.Context(t)
	stopPlain, err := startRoleExecutor(ctx, machine, plainCfg)
	if err != nil {
		t.Fatalf("refused executor subscription should degrade like role lane, got error: %v", err)
	}
	stopPlain()

	grantedClient, err := bus.Connect([]string{server.URL()}, bus.WithName("granted-listener"), bus.WithEnvironment(testnats.SeedOnly(grantedSeed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(grantedClient.Close)
	grantedCfg := listenerDeliveryHandlerConfig{
		client:      grantedClient,
		keepPublish: grantedClient.PublishStoredAckKeptFor,
		now:         time.Now,
		roleTurns:   listenerRoleTurns(grantedClient, bus.ListenerSpelling(machine)),
	}
	stopGranted, err := startRoleExecutor(ctx, machine, grantedCfg)
	if err != nil {
		t.Fatalf("granted executor subscription failed: %v", err)
	}
	defer stopGranted()
	if !grantedClient.CoreSubOK() {
		t.Fatal("executor grant did not leave an active execution subscription")
	}
	id := bus.ListenerSpelling(machine)
	cctx, err := native.ListenerContextID(id, native.CanonicalScope{Scope: "all"})
	if err != nil {
		t.Fatal(err)
	}
	completionSubject, err := native.RoleCompletionSubject(id, cctx)
	if err != nil {
		t.Fatal(err)
	}
	completionSub, err := owner.Connection().Subscribe(completionSubject, func(msg *nats.Msg) {
		completion, decodeErr := native.DecodeRoleCompletionRequest(msg.Data)
		if decodeErr != nil {
			_ = msg.Respond([]byte(decodeErr.Error()))
			return
		}
		if completion.Outcome != "own_copy" || completion.Copy == nil {
			_ = msg.Respond([]byte("expected a real stored copy"))
			return
		}
		body, _ := native.EncodeRoleCompletionAnswer(native.RoleCompletionAnswer{Outcome: "accepted"})
		_ = msg.Respond(body)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer completionSub.Unsubscribe()
	action := executorAction(t, "executor-granted-store", "", "granted-store")
	body, err := native.EncodeRoleExecuteRequest(action)
	if err != nil {
		t.Fatal(err)
	}
	reply := natsgrant.RoleStorageInbox + ".granted-execution"
	answerSub, err := owner.Connection().SubscribeSync(reply)
	if err != nil {
		t.Fatal(err)
	}
	defer answerSub.Unsubscribe()
	if err := owner.Connection().PublishMsg(&nats.Msg{Subject: native.RoleExecuteSubject, Reply: reply, Data: body}); err != nil {
		t.Fatal(err)
	}
	answer, err := answerSub.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Data) != 0 {
		t.Fatalf("granted execution failed: %q", answer.Data)
	}
	stored, err := owner.LastStoredMessage(ctx, action.Target)
	if err != nil || stored.Headers.Get(native.HeaderPublicationDigest) != action.PublicationDigest {
		t.Fatalf("granted executor wrote no verified stamped copy: %+v, %v", stored, err)
	}
}
