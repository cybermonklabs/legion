package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestATaskNoticeAfterADaemonRestartReusesTheSameKey(t *testing.T) {
	t.Parallel()
	first := newNoticeRigOf(t)
	first.pass()
	second := newNoticeRigOf(t)
	second.at = first.at.Add(time.Nanosecond)
	second.pass()
	if len(first.sent) != 1 || len(second.sent) != 1 {
		t.Fatalf("notices before/after restart = %d/%d, want one each", len(first.sent), len(second.sent))
	}
	if first.sent[0].IdempotencyKey != second.sent[0].IdempotencyKey {
		t.Fatalf("the boot sent %q after %q before the stop, want the same key",
			second.sent[0].IdempotencyKey, first.sent[0].IdempotencyKey)
	}
	t.Logf("both processes published under %q", first.sent[0].IdempotencyKey)
}

func TestTwoFailedTaskNoticePublishesAreRetriedUnderOneKey(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newNoticeRigOf(t)
		var attempts, delivered []string
		rig.notices.send = func(_ context.Context, message notify.Message) error {
			attempts = append(attempts, message.IdempotencyKey)
			if len(attempts) <= 2 {
				return errors.New("listener did not accept the publish")
			}
			delivered = append(delivered, message.IdempotencyKey)
			return nil
		}
		defer rig.run()()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if len(attempts) != 3 || len(delivered) != 1 {
			t.Fatalf("publish attempts = %d, delivered notices = %d, want 3 and 1", len(attempts), len(delivered))
		}
		for _, key := range attempts {
			if key != delivered[0] {
				t.Fatalf("publish keys = %q, want all %q", attempts, delivered[0])
			}
		}
		t.Log("two publish failures, one success, one key")
	})
}

func TestAFailedTaskNoticeLetsTheOtherLaunchHaveItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
		first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
		second := first
		second.Launch, second.BindingID = 2, "binding-2"
		rig := newTaskNoticeRig(t, givesWork, []store.SavedTaskLaunch{first, second})
		rig.authority.current = []store.SavedTaskLaunch{first, second}
		refused := true
		delivered := rig.notices.send
		rig.notices.send = func(ctx context.Context, message notify.Message) error {
			if refused && strings.Contains(message.Text, "launch 1.") {
				return errors.New("the target session is not known yet")
			}
			return delivered(ctx, message)
		}
		defer rig.run()()
		synctest.Wait()
		if len(rig.sent) != 1 || !strings.Contains(rig.sent[0].Text, "launch 2.") {
			t.Fatalf("while the first launch's notice fails, got %+v, want the second notice", rig.sent)
		}
		refused = false
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(rig.sent) != 2 || !strings.Contains(rig.sent[1].Text, "launch 1.") {
			t.Fatalf("after the failed publish succeeds, got %+v, want the first notice too", rig.sent)
		}
	})
}

func TestAFailedTaskEligibilityReadKeepsItsEventOutstanding(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newNoticeRigOf(t)
		rig.authority.err = errors.New("Dispatch did not answer")
		defer rig.run()()
		synctest.Wait()
		if rig.authority.asked != 1 || len(rig.sent) != 0 {
			t.Fatalf("failed eligibility read: %d reads, %d notices, want 1 and 0", rig.authority.asked, len(rig.sent))
		}
		rig.authority.err = nil
		time.Sleep(time.Hour)
		synctest.Wait()
		if rig.authority.asked != 2 || len(rig.sent) != 1 {
			t.Fatalf("eligibility after recovery: %d reads, %d notices, want 2 and 1", rig.authority.asked, len(rig.sent))
		}
	})
}

func TestTaskNoticeDeliveryThroughEnvoy(t *testing.T) {
	t.Parallel()
	_, natsURL := testnats.StartInProcess(t)
	testbuild.ProvisionFixtureBuckets(t, natsURL, "-private-projects-synced")
	listener := testenvoy.Start(t, testbuild.EnvoyBinary(t, "./cmd/listener"), natsURL, testenvoy.Options{})
	conn := testnats.Connect(t, natsURL)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.StreamInfo("ENVOY_NOTIFICATIONS")
	if err != nil || stream.Config.Duplicates != 72*time.Hour {
		t.Fatalf("notification stream duplicate window: %+v, %v", stream, err)
	}
	publisher := notify.New(listener.BaseURL(), listener.Token())
	for _, name := range []string{"two_lost_replies", "stop_after_publish", "stop_before_publish", "connect_after_publish"} {
		t.Run(name, func(t *testing.T) {
			session := "ses_task_notice_" + name
			register := func() {
				t.Helper()
				body, err := json.Marshal(listenerwire.SubscribeRequest{SessionID: session, Topics: []string{}, Capabilities: []string{"aside"},
					Delivery: &listenerwire.SubscribeDelivery{Consumer: true}})
				if err != nil {
					t.Fatal(err)
				}
				request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, listener.BaseURL()+"/v1/interests/subscribe", bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Authorization", "Bearer "+listener.Token())
				request.Header.Set("Content-Type", "application/json")
				response, err := http.DefaultClient.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				if response.StatusCode != http.StatusOK {
					t.Fatalf("register %s: %s\n%s", session, response.Status, listener.Output())
				}
			}
			deliveries := make(chan idleRigEnvelope, 4)
			connect := func() {
				t.Helper()
				sub, err := conn.Subscribe(idleRigDeliverSubjectPrefix+session, func(msg *nats.Msg) {
					if msg.Header.Get(idleRigProbeHeader) != "1" {
						var item idleRigEnvelope
						if err := json.Unmarshal(msg.Data, &item); err != nil {
							t.Error(err)
						} else {
							deliveries <- item
						}
					}
					_ = msg.Respond([]byte(idleRigRelayDone))
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = sub.Unsubscribe() })
				if err := conn.Flush(); err != nil {
					t.Fatal(err)
				}
			}
			register()
			if name != "connect_after_publish" {
				connect()
			}
			token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
			row := startTaskLaunchRow(token, session, startTaskGeneration)
			wantDelivery := func() {
				t.Helper()
				item := testwait.Receive(t, "the Envoy relay to deliver the task notice", deliveries)
				var payload taskWaitingNotice
				if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil || payload.Issue != startTaskIssue ||
					payload.Kind != "task-waiting" || !strings.Contains(item.PayloadSummary, "A task of "+startTaskIssue+" waits for you") {
					t.Fatalf("delivered message: %+v, payload error: %v", item, err)
				}
			}
			published := make(chan notify.Message, 4)
			attempts := make(chan notify.Message, 4)
			boot := func(ctx context.Context, lose int) {
				rig := newTaskNoticeRig(t, givesWork, []store.SavedTaskLaunch{row})
				rig.authority.current = []store.SavedTaskLaunch{row}
				rig.notices.send = func(ctx context.Context, message notify.Message) error {
					attempts <- message
					if err := publisher.Send(ctx, message); err != nil {
						return err
					}
					if lose > 0 {
						lose--
						return errors.New("the listener stored the publish but its reply was lost")
					}
					published <- message
					return nil
				}
				ctx, cancel := context.WithCancel(ctx)
				done := make(chan struct{})
				go func() { defer close(done); rig.notices.run(ctx) }()
				defer func() { cancel(); <-done }()
				if ctx.Err() == nil {
					testwait.Receive(t, "the task notice publish to succeed", published)
				}
			}
			var first string
			if name == "stop_after_publish" {
				boot(t.Context(), 0)
				first = testwait.Receive(t, "publish before the daemon stopped", attempts).IdempotencyKey
				wantDelivery()
			}
			if name == "stop_before_publish" {
				stopped, cancel := context.WithCancel(t.Context())
				cancel()
				boot(stopped, 0)
				if len(attempts) != 0 {
					t.Fatal("the stopped daemon attempted to publish")
				}
			}
			if name == "two_lost_replies" {
				boot(t.Context(), 2)
				first = testwait.Receive(t, "first lost reply", attempts).IdempotencyKey
				if got := testwait.Receive(t, "second lost reply", attempts).IdempotencyKey; got != first {
					t.Fatalf("retry key = %q, want %q", got, first)
				}
			} else {
				boot(t.Context(), 0)
			}
			last := testwait.Receive(t, "successful publish", attempts).IdempotencyKey
			if first != "" && first != last {
				t.Errorf("first and last keys differ: %q, %q", first, last)
			}
			if name == "connect_after_publish" {
				connect()
				register()
			}
			if name != "stop_after_publish" {
				wantDelivery()
			}
			subject := idleRigAgentSubjectPrefix + session
			info, err := js.StreamInfo(stream.Config.Name, &nats.StreamInfoRequest{SubjectsFilter: subject})
			if err != nil || info.State.Subjects[subject] != 1 {
				t.Fatalf("task notices stored on %s: %+v, %v; want one", subject, info, err)
			}
			t.Logf("one stored and delivered task notice on %s, key %q", subject, last)
		})
	}
}
