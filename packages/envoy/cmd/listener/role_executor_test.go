package main

import (
	"bytes"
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
	"github.com/sjawhar/envoy/internal/logging"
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
	attempt, err := client.NewAttempt(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(attempt.Close)
	cfg.client = attempt
	cfg.keepPublish = attempt.PublishStoredAckKeptFor
	cfg.executorHolder = executorHolderPolicy(attempt, cfg)
	runner := &roleturn.Runner{
		Mailbox:   listenerRoleMailbox{client: attempt},
		Writer:    "executor-test",
		Duration:  3 * time.Second,
		ReadLease: absentRoleLease,
	}
	cfg.roleTurns = runner
	return roleExecutor{cfg: cfg, turns: runner}, client
}

func TestExecutorRequiresReadableNoLeaseAuthorityBeforePayload(t *testing.T) {
	for _, authority := range []string{"absent bucket", "unreadable lease", "activating", "active", "moving", "provisioned no lease"} {
		t.Run(authority, func(t *testing.T) {
			_, uri := testnats.Start(t)
			client := setupPublishTestClientOn(t, uri)
			harness := newListenerDeliveryHarnessOn(t, client)
			cfg := harness.config
			cfg.roleTurns = listenerRoleTurns(client, "executor-authority")
			e := roleExecutor{cfg: cfg, turns: cfg.roleTurns}
			a := executorAction(t, "executor-authority", "", "authority")
			ctx := testwait.Context(t)
			if authority != "absent bucket" {
				listenertest.ProvisionRoleLease(t, uri, 1)
				kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), rolelease.LeaseBucket)
				if err != nil {
					t.Fatal(err)
				}
				stamp := rolelease.ServingStamp(1, "executor-authority-object", "11111111111111111111111111111111")
				if authority == "moving" {
					stamp = rolelease.MovingStamp(2, "executor-authority-next")
				}
				body, err := rolelease.EncodeStamp(stamp)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := kv.PutWithin(ctx, rolelease.StampKey, body); err != nil {
					t.Fatal(err)
				}
				lease := rolelease.Lease{Generation: 1, Role: a.Role}
				switch authority {
				case "unreadable lease":
					body = []byte(`{}`)
				case "activating":
					lease.Activating = &rolelease.Activating{
						ActivationID: "22222222222222222222222222222222",
						Deadline:     rolelease.RecordTime(time.Now().UTC().Add(time.Minute)),
						Mover:        rolelease.MoverOperator, Phase: rolelease.PhasePrepared,
					}
					body, err = rolelease.EncodeLease(lease)
				case "active":
					lease.Active = &rolelease.Active{Pair: rolelease.Pair{Generation: 1}, Side: rolelease.SideListener}
					body, err = rolelease.EncodeLease(lease)
				default:
					body = nil
				}
				if err != nil {
					t.Fatal(err)
				}
				if body != nil {
					key, err := rolelease.LeaseKey(1, a.Role)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := kv.PutWithin(ctx, key, body); err != nil {
						t.Fatal(err)
					}
				}
			}
			result, err := e.execute(ctx, a)
			switch authority {
			case "provisioned no lease":
				if err != nil || result.Outcome != "own_copy" || result.Copy == nil {
					t.Fatalf("provisioned no-lease execution = %+v, %v", result, err)
				}
				stored, err := client.LastStoredMessage(ctx, a.Target)
				if err != nil {
					t.Fatal(err)
				}
				if stored.Sequence != result.Copy.Sequence ||
					stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != roleturn.FenceSubject(a.Role) ||
					stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequence) == "" ||
					stored.Headers.Get(native.HeaderOriginSubject) != a.OriginSubject ||
					stored.Headers.Get(native.HeaderPublicationDigest) != a.PublicationDigest {
					t.Fatalf("explicit executor copy has no verified protection: %+v", stored)
				}
				var item contracts.Envelope
				if err := json.Unmarshal(stored.Data, &item); err != nil {
					t.Fatal(err)
				}
				if item.PayloadSummary != "listener test notification" || item.DedupeKey != "dispatch.authority" {
					t.Fatalf("explicit executor changed its recorded payload: %+v", item)
				}
				fence, err := client.LastStoredMessage(ctx, roleturn.FenceSubject(a.Role))
				if err != nil {
					t.Fatal(err)
				}
				release, err := rolelease.DecodeRoleTurn(fence.Data)
				if err != nil || release.Kind != rolelease.TurnRelease || release.Writer != "executor-authority" ||
					native.FormatSequence(release.Releases) != stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequence) {
					t.Fatalf("explicit executor did not release its payload turn: %+v, %v", release, err)
				}
				first, err := client.NextStoredMessage(ctx, roleturn.FenceSubject(a.Role), 1)
				if err != nil {
					t.Fatal(err)
				}
				if first.Sequence != release.Releases {
					t.Fatalf("executor took a nested turn: first fence %d, payload turn %d", first.Sequence, release.Releases)
				}
				between, err := client.NextStoredMessage(ctx, roleturn.FenceSubject(a.Role), first.Sequence+1)
				if err != nil || between.Sequence != fence.Sequence {
					t.Fatalf("executor wrote more than one turn and release: %+v, %v", between, err)
				}
				return
			case "activating", "active":
				if err != nil || result.Outcome != "turn_refused" {
					t.Fatalf("explicit execution under %s authority = %+v, %v", authority, result, err)
				}
			default:
				if err == nil || result.Outcome != "not_sent" {
					t.Fatalf("explicit execution under %s authority = %+v, %v; want refusal", authority, result, err)
				}
			}
			for _, subject := range []string{a.Target, roleturn.FenceSubject(a.Role), roleturn.BindingSubject(a.PublicationDigest)} {
				if _, err := client.LastStoredMessage(ctx, subject); !errors.Is(err, nats.ErrMsgNotFound) {
					t.Fatalf("explicit execution under %s authority wrote %s: %v", authority, subject, err)
				}
			}
		})
	}
}

func provisionServingRoleLease(t *testing.T, uri string) {
	t.Helper()
	listenertest.ProvisionRoleLease(t, uri, 1)
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	kv, err := bus.OpenKeyValue(ctx, conn, js, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	body, err := rolelease.EncodeStamp(rolelease.ServingStamp(1, "executor-serving-object", "11111111111111111111111111111111"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.PutWithin(ctx, rolelease.StampKey, body); err != nil {
		t.Fatal(err)
	}
}

func TestExecutorRefusesUnreadableLeaseBucketWithoutPayloadOrTurn(t *testing.T) {
	client := deniedGrantClient(t, "$JS.API.STREAM.INFO.KV_"+rolelease.LeaseBucket)
	listenertest.ProvisionRoleLease(t, client.Connection().ConnectedUrl(), 1)
	cfg := listenerDeliveryHandlerConfig{
		client: client, keepPublish: client.PublishStoredAckKeptFor, now: time.Now,
		roleTurns: listenerRoleTurns(client, "executor-unreadable"),
	}
	e := roleExecutor{cfg: cfg, turns: cfg.roleTurns}
	a := executorAction(t, "executor-unreadable", "", "unreadable")
	ctx := testwait.Context(t)
	result, err := e.execute(ctx, a)
	if !errors.Is(err, bus.ErrPublishDenied) || result.Outcome != "not_sent" {
		t.Fatalf("explicit execution without lease read permission = %+v, %v; want refusal", result, err)
	}
	for _, subject := range []string{a.Target, roleturn.FenceSubject(a.Role), roleturn.BindingSubject(a.PublicationDigest)} {
		if _, err := client.LastStoredMessage(ctx, subject); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("unreadable lease authority allowed a write to %s: %v", subject, err)
		}
	}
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
			item.HolderEpoch = new(int64(17))
			item.HolderGeneration = new(int64(3))
			item.KeptAt = new(time.Now().UnixMilli())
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

func TestExecutorInvalidExecuteReplyPublishesNothing(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	conn := e.cfg.client.Connection()
	stop, err := startRoleExecutor(ctx, "executor-invalid-reply", e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	stop = sync.OnceFunc(stop)
	defer stop()
	rows := []struct {
		name  string
		reply string
		watch string
	}{
		{"foreign", "_INBOX_envoy.executor-refusal.foreign", "_INBOX_envoy.executor-refusal.foreign"},
		{"bare_storage_prefix", natsgrant.RoleStorageInbox, natsgrant.RoleStorageInbox},
		{"empty_storage_suffix", natsgrant.RoleStorageInbox + ".", natsgrant.RoleStorageInbox + ".>"},
		{"storage_prefix_lookalike", natsgrant.RoleStorageInbox + "-foreign.reply", natsgrant.RoleStorageInbox + "-foreign.reply"},
		{"missing", "", ""},
	}
	var replies []*nats.Subscription
	var actions []native.RoleExecuteRequest
	for _, row := range rows {
		if row.watch == "" {
			continue
		}
		sub, err := conn.SubscribeSync(row.watch)
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Unsubscribe()
		replies = append(replies, sub)
	}
	completions, err := conn.SubscribeSync(native.RoleServicePrefix + native.RoleCompleteVerb + ".listener.>")
	if err != nil {
		t.Fatal(err)
	}
	defer completions.Unsubscribe()
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	before, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		action := executorAction(t, "executor-refusal-"+row.name, "", "refusal-"+row.name)
		actions = append(actions, action)
		body, err := native.EncodeRoleExecuteRequest(action)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.PublishMsg(&nats.Msg{Subject: native.RoleExecuteSubject, Reply: row.reply, Data: body}); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	dispatched := make(chan struct{})
	if err := conn.Barrier(func() { close(dispatched) }); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the executor to finish the invalid-reply callbacks", dispatched)
	stop()
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	for _, sub := range append(replies, completions) {
		count, _, err := sub.Pending()
		if err != nil || count != 0 {
			t.Errorf("invalid execution reply published to %q: pending=%d, err=%v", sub.Subject, count, err)
		}
	}
	after, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if after.State.LastSeq != before.State.LastSeq {
		t.Errorf("invalid execution reply changed stored role state: %d -> %d", before.State.LastSeq, after.State.LastSeq)
	}
	for _, action := range actions {
		for _, subject := range []string{action.Target, roleturn.FenceSubject(action.Role), roleturn.BindingSubject(action.PublicationDigest)} {
			if _, err := client.LastStoredMessage(ctx, subject); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Errorf("invalid execution reply stored %q: %v", subject, err)
			}
		}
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
	if err != nil {
		t.Fatalf("execute reply failed: %v", err)
	}
	if len(answer.Data) != 0 || answer.Header.Get("Status") != "" {
		t.Fatalf("execute reply = status=%q data=%q", answer.Header.Get("Status"), answer.Data)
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
	e.turns.ReadLease = func(readCtx context.Context, role string) (rolelease.LeaseRead, error) {
		if role == contracts.RoleClaimKey("INFRA", "executor-concurrent-slow") {
			firstOnce.Do(func() { close(firstEntered) })
			select {
			case <-releaseFirst:
			case <-readCtx.Done():
				return rolelease.LeaseRead{}, readCtx.Err()
			}
		}
		return absentRoleLease(readCtx, role)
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
	if err != nil {
		t.Fatalf("fast execution blocked behind slow execution: %v", err)
	}
	if len(fastAnswer.Data) != 0 || fastAnswer.Header.Get("Status") != "" {
		t.Fatalf("fast execution blocked behind slow execution: status=%q data=%q", fastAnswer.Header.Get("Status"), fastAnswer.Data)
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
	provisionServingRoleLease(t, server.AdminURL)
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
	plainAttempt, err := plainClient.NewAttempt(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	defer plainAttempt.Close()
	plainCfg := listenerDeliveryHandlerConfig{
		client:    plainAttempt,
		roleTurns: listenerRoleTurns(plainAttempt, bus.ListenerSpelling(machine)),
	}
	ctx := testwait.Context(t)
	stopPlain, err := startRoleExecutor(ctx, machine, plainCfg)
	if !errors.Is(err, bus.ErrSubscriptionRefused) {
		if stopPlain != nil {
			stopPlain()
		}
		t.Fatalf("refused executor subscription = %v, want permission refusal", err)
	}
	var refusedLog bytes.Buffer
	plainSupervisor := newRoleExecutorAttempts(machine, listenerDeliveryHandlerConfig{
		client: plainClient,
		logger: logging.NewWithWriter(machine, &refusedLog),
	})
	plainSupervisor.run(ctx)
	warnings := 0
	for _, line := range bytes.Split(refusedLog.Bytes(), []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var record struct {
			Level string `json:"level"`
		}
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		if record.Level == "WARN" {
			warnings++
		}
	}
	if warnings != 1 || !plainClient.Connected() {
		t.Fatalf("refused supervision logged %d warnings or ended its legacy client", warnings)
	}
	legacySubject := contracts.LegacyAgentSubject("ses_executor_legacy")
	legacyAnswers, err := owner.Connection().SubscribeSync(legacySubject)
	if err != nil {
		t.Fatal(err)
	}
	defer legacyAnswers.Unsubscribe()
	if err := owner.Connection().FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := plainClient.PublishCoreContext(ctx, legacySubject, listenerTestEnvelope(legacySubject, "legacy-after-executor-refusal")); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyAnswers.NextMsgWithContext(ctx); err != nil {
		t.Fatalf("refused executor disabled ordinary listener publication: %v", err)
	}

	grantedClient, err := bus.Connect([]string{server.URL()}, bus.WithName("granted-listener"), bus.WithEnvironment(testnats.SeedOnly(grantedSeed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(grantedClient.Close)
	grantedAttempt, err := grantedClient.NewAttempt(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer grantedAttempt.Close()
	grantedCfg := listenerDeliveryHandlerConfig{
		client:      grantedAttempt,
		keepPublish: grantedAttempt.PublishStoredAckKeptFor,
		now:         time.Now,
		roleTurns:   listenerRoleTurns(grantedAttempt, bus.ListenerSpelling(machine)),
	}
	stopGranted, err := startRoleExecutor(ctx, machine, grantedCfg)
	if err != nil {
		t.Fatalf("granted executor subscription failed: %v", err)
	}
	defer stopGranted()
	if !grantedAttempt.CoreSubOK() {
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
	if len(answer.Data) != 0 || answer.Header.Get("Status") != "" {
		t.Fatalf("granted execution failed: status=%q data=%q", answer.Header.Get("Status"), answer.Data)
	}
	stored, err := owner.LastStoredMessage(ctx, action.Target)
	if err != nil || stored.Headers.Get(native.HeaderPublicationDigest) != action.PublicationDigest {
		t.Fatalf("granted executor wrote no verified stamped copy: %+v, %v", stored, err)
	}
}
