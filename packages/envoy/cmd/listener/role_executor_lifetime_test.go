package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

func TestExecutorAcceptedWorkEndsWithListenerConnectionLife(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		name := "physical_disconnect_payload"
		if replacement {
			name = "closed_connection_binding"
		}
		t.Run(name, func(t *testing.T) {
			const machine = "executor-lifetime"
			ctx := testwait.Context(t)
			permissions := natsgrant.Listener(machine)
			delta, err := natsgrant.ListenerExecutor(machine)
			if err != nil {
				t.Fatal(err)
			}
			permissions.Publish = append(permissions.Publish, delta.Publish...)
			permissions.Subscribe = append(permissions.Subscribe, delta.Subscribe...)
			permissions.PublishDeny = append(permissions.PublishDeny, delta.PublishDeny...)
			permissions.SubscribeDeny = append(permissions.SubscribeDeny, delta.SubscribeDeny...)
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: permissions.Publish, Deny: permissions.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: permissions.Subscribe, Deny: permissions.SubscribeDeny},
			}})
			bustest.ProvisionURL(t, server.AdminURL, 1)
			listenertest.ProvisionRoleLease(t, server.AdminURL, 1)
			owner := setupPublishTestClientOn(t, server.AdminURL, bus.WithEnvironment(testnats.SeedOnly("")))
			observer := testnats.Connect(t, server.AdminURL)
			defer observer.Close()
			hold := testnats.StartReplyHold(t, server.URL())
			defer hold.Restore()
			client, err := bus.Connect([]string{hold.URL()}, bus.WithName(machine),
				bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			old := executorAction(t, "executor-lifetime-old", "", "lifetime-old")
			var foreign bus.StoredAck
			if replacement {
				old = executorAction(t, "executor-lifetime-old", "ses_lifetime_old", "lifetime-old")
				item, err := executorEnvelope(old)
				if err != nil {
					t.Fatal(err)
				}
				foreign, err = owner.PublishStoredAck(ctx, old.Target, item, old.MsgID)
				if err != nil {
					t.Fatal(err)
				}
			}
			shutdown := executorAction(t, "executor-lifetime-shutdown", "", "lifetime-shutdown")
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			letGo := sync.OnceFunc(func() { close(release) })
			shutdownEntered := make(chan context.Context, 1)
			shutdownReadEnded := make(chan struct{})
			cfg := listenerDeliveryHandlerConfig{
				client: client, now: time.Now, logger: logging.NewWithWriter(machine, io.Discard),
			}
			supervisor := newRoleExecutorAttempts(machine, cfg)
			retryClock := clocktest.New(time.Now())
			supervisor.clock = retryClock
			configure := supervisor.configure
			configured := make(chan *bus.Client, 2)
			supervisor.configure = func(attempt *bus.Client) listenerDeliveryHandlerConfig {
				cfg := configure(attempt)
				readLease := cfg.roleTurns.ReadLease
				cfg.roleTurns.ReadLease = func(readCtx context.Context, role string) (rolelease.LeaseRead, error) {
					lease, err := readLease(readCtx, role)
					if err != nil && !errors.Is(err, roleturn.ErrNoStamp) {
						return rolelease.LeaseRead{}, err
					}
					switch role {
					case old.Role:
						entered <- readCtx
						<-release
					case shutdown.Role:
						shutdownEntered <- readCtx
						<-readCtx.Done()
						defer close(shutdownReadEnded)
					}
					if ended := readCtx.Err(); ended != nil {
						return rolelease.LeaseRead{}, ended
					}
					return lease, err
				}
				configured <- attempt
				return cfg
			}
			completionSubject := native.RoleServicePrefix + native.RoleCompleteVerb + ".listener.>"
			completions, err := observer.SubscribeSync(completionSubject)
			if err != nil {
				t.Fatal(err)
			}
			defer completions.Unsubscribe()
			responder, err := observer.Subscribe(completionSubject, func(msg *nats.Msg) {
				completion, err := native.DecodeRoleCompletionRequest(msg.Data)
				if err != nil {
					_ = msg.Respond([]byte(err.Error()))
					return
				}
				_, caller, ok := native.ParseRoleServiceSubject(msg.Subject)
				if !ok {
					return
				}
				if _, err := native.ValidateRoleAuthority(caller, completion.Authority, nil); err != nil {
					_ = msg.Respond([]byte(err.Error()))
					return
				}
				body, err := native.EncodeRoleCompletionAnswer(native.RoleCompletionAnswer{Outcome: "accepted"})
				if err == nil {
					_ = msg.Respond(body)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			defer responder.Unsubscribe()
			stop := supervisor.start(ctx)
			defer func() {
				letGo()
				stop()
			}()
			firstAttempt := testwait.Receive(t, "the executor's first attempt client", configured)
			testwait.Until(t, "the first attempt's execution subscription", func() (bool, bool) {
				ready := firstAttempt.CoreSubOK()
				return ready, ready
			})
			if err := firstAttempt.Connection().FlushWithContext(ctx); err != nil {
				t.Fatal(err)
			}
			send := func(action native.RoleExecuteRequest, suffix string) *nats.Subscription {
				t.Helper()
				reply := natsgrant.RoleStorageInbox + ".executor-lifetime-" + suffix
				answers, err := observer.SubscribeSync(reply)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = answers.Unsubscribe() })
				if err := observer.FlushWithContext(ctx); err != nil {
					t.Fatal(err)
				}
				body, err := native.EncodeRoleExecuteRequest(action)
				if err != nil {
					t.Fatal(err)
				}
				if err := observer.PublishMsg(&nats.Msg{Subject: native.RoleExecuteSubject, Reply: reply, Data: body}); err != nil {
					t.Fatal(err)
				}
				if err := observer.FlushWithContext(ctx); err != nil {
					t.Fatal(err)
				}
				return answers
			}

			oldAnswers := send(old, "old")
			oldRead := testwait.Receive(t, "the accepted action's provisioned lease read", entered)
			before := firstAttempt.Connection()
			life := bus.CurrentLife(before)
			if replacement {
				before.Close()
			} else {
				hold.Cut()
			}
			testwait.Receive(t, "the accepted action's physical connection life to end", life)
			hold.Restore()
			if errors.Is(oldRead.Err(), context.DeadlineExceeded) {
				t.Fatal("the held action exhausted its attempt window before recovery")
			}
			letGo()
			testwait.Receive(t, "the old execution's turn context to end", oldRead.Done())
			if errors.Is(oldRead.Err(), context.DeadlineExceeded) {
				t.Fatal("the old execution ended only at its attempt deadline")
			}
			retryClock.AwaitArmed(t, "executor redial backoff", 1)
			retryClock.Advance(time.Second)
			nextAttempt := testwait.Receive(t, "a freshly constructed executor attempt", configured)
			testwait.Until(t, "the replacement attempt's execution subscription", func() (bool, bool) {
				ready := nextAttempt.CoreSubOK()
				return ready, ready
			})
			after := nextAttempt.Connection()
			if after == before || !before.IsClosed() || before.Stats().Reconnects != 0 {
				t.Fatal("the executor reused or reconnected its ended physical connection")
			}
			if !after.IsConnected() || after.Opts.AllowReconnect || after.Opts.ReconnectBufSize >= 0 {
				t.Fatal("the fresh executor attempt is not a live non-reconnecting connection")
			}
			if err := after.FlushWithContext(ctx); err != nil {
				t.Fatal(err)
			}

			fresh := executorAction(t, "executor-lifetime-fresh", "", "lifetime-fresh")
			freshAnswers := send(fresh, "fresh")
			answer, err := freshAnswers.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatalf("a fresh execution after recovery received no terminal answer: %v", err)
			}
			if len(answer.Data) != 0 || answer.Header.Get("Status") != "" {
				t.Fatalf("a fresh execution after recovery was refused: status=%q data=%q", answer.Header.Get("Status"), answer.Data)
			}
			stored, err := owner.LastStoredMessage(ctx, fresh.Target)
			if err != nil {
				t.Fatalf("a fresh execution after recovery stored no payload: %v", err)
			}
			if stored.Headers.Get(native.HeaderPublicationDigest) != fresh.PublicationDigest ||
				stored.Headers.Get(native.HeaderOriginSubject) != fresh.OriginSubject ||
				stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != roleturn.FenceSubject(fresh.Role) ||
				stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequence) == "" {
				t.Fatalf("the fresh execution stored no stamped, fenced copy: %+v", stored)
			}
			streamID, err := owner.StreamID(ctx)
			if err != nil {
				t.Fatal(err)
			}

			send(shutdown, "shutdown")
			shutdownRead := testwait.Receive(t, "ordinary shutdown work to enter its real lease read", shutdownEntered)
			stop()
			select {
			case <-shutdownReadEnded:
			default:
				t.Error("executor shutdown returned before its accepted lease callback exited")
			}
			if !errors.Is(shutdownRead.Err(), context.Canceled) {
				t.Errorf("executor shutdown did not cancel its accepted work: %v", shutdownRead.Err())
			}

			mark := natsgrant.RoleStorageInbox + ".executor-lifetime-mark"
			marks, err := observer.SubscribeSync(mark)
			if err != nil {
				t.Fatal(err)
			}
			defer marks.Unsubscribe()
			if err := observer.FlushWithContext(ctx); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "ordinary listener recovery for the final message barrier", func() (bool, bool) {
				connected := client.Connected()
				return connected, connected
			})
			if err := client.Connection().Publish(mark, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := marks.NextMsgWithContext(ctx); err != nil {
				t.Fatal(err)
			}
			if current, err := owner.LastStoredMessage(ctx, old.Target); foreign.Sequence == 0 {
				if !errors.Is(err, nats.ErrMsgNotFound) {
					t.Errorf("old execution wrote payload after listener connection loss: sequence=%d, err=%v", current.Sequence, err)
				}
			} else if err != nil || current.Sequence != foreign.Sequence {
				t.Errorf("old execution changed the recorded foreign copy after listener connection loss: sequence=%d, want=%d, err=%v", current.Sequence, foreign.Sequence, err)
			}
			for _, subject := range []string{roleturn.FenceSubject(old.Role), roleturn.BindingSubject(old.PublicationDigest)} {
				if _, err := owner.LastStoredMessage(ctx, subject); !errors.Is(err, nats.ErrMsgNotFound) {
					t.Errorf("old execution wrote %q after listener connection loss: %v", subject, err)
				}
			}
			if count, _, err := oldAnswers.Pending(); err != nil || count != 0 {
				t.Errorf("old execution sent a terminal reply after listener connection loss: pending=%d, err=%v", count, err)
			}
			count, _, err := completions.Pending()
			if err != nil {
				t.Fatal(err)
			}
			freshCompletions := 0
			for range count {
				msg, err := completions.NextMsgWithContext(ctx)
				if err != nil {
					t.Fatal(err)
				}
				completion, err := native.DecodeRoleCompletionRequest(msg.Data)
				if err != nil {
					t.Fatal(err)
				}
				switch completion.Action.PublicationDigest {
				case old.PublicationDigest:
					t.Errorf("old execution published completion after listener connection loss: outcome=%s", completion.Outcome)
				case fresh.PublicationDigest:
					freshCompletions++
					if completion.Outcome != "own_copy" || completion.Copy == nil {
						t.Errorf("fresh execution completion has no stored-copy evidence: %+v", completion)
					} else if completion.Copy.StreamID != streamID || completion.Copy.Sequence != stored.Sequence ||
						!completion.Copy.StoredAt.Equal(stored.Time) || completion.Copy.KeepUntil.Before(stored.Time) {
						t.Errorf("fresh completion evidence differs from the actual stored copy: %+v, stored=%+v", completion.Copy, stored)
					}
				}
			}
			if freshCompletions != 1 {
				t.Errorf("fresh execution published %d completions, want one backed by its stored copy", freshCompletions)
			}
		})
	}
}
