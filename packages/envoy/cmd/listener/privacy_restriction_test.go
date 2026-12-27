package main

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func commitFirstRestriction(ctx context.Context, database *dispatchstore.Store, guard *privacyanswer.Guard, restricted string) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if restricted == "project" {
		_, _, err = access.SetVisibility(ctx, tx, events.NewBroker(), "PRIV", model.ProjectPrivate, model.BrowserActor("alice"), guard.Restrict)
	} else {
		_, err = access.SetMemberKind(ctx, tx, "outside@example.com", model.MemberRestricted, guard.Restrict)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func TestNoListenerDeliversAsPublicOnceTheFirstRestrictionCommits(t *testing.T) {
	t.Parallel()
	for _, restricted := range []string{"project", "person"} {
		for _, row := range []struct {
			name         string
			late         bool
			disconnected bool
		}{
			{"every read of the answer gets no reply", false, false},
			{"a read started before the store returns open nine seconds later", true, false},
			{"the answer reader disconnects before the restricting store", false, true},
		} {
			t.Run("the first "+restricted+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				hub := testnats.URL(t)
				hold := testnats.StartReplyHold(t, hub)
				proxy := testnats.StartProxy(t, hold.URL())
				reader := setupPublishTestClientOn(t, proxy.URL())
				rig := newPrivateRigWith(t, privateRigOptions{url: hold.URL(), nakDelay: time.Millisecond})
				database := migratedDispatchDatabase(t)
				if _, err := database.Pool.Exec(t.Context(), `
					insert into people(email, member_kind) values ('outside@example.com', 'full');
					insert into projects(key, name, default_assignee) values ('INFRA', 'Infra', 'alice'), ('PRIV', 'Private', 'alice');
					insert into issues(key, project_key, number, title, created_by, rank)
						values ('PRIV-1', 'PRIV', 1, 'An issue', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
					t.Fatal(err)
				}
				dispatch := setupPublishTestClientOn(t, hub)
				serveListenerAccess(t, hub, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
				verdicts := bus.NewDispatchSessionAccess(rig.harness.client)
				rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = verdicts, verdicts, verdicts

				storePrivacyAnswer(t, dispatch, bus.PrivacyAnswerOpen)
				writer, err := envoybus.ConnectPrivacyAnswer(t.Name(), []string{hub}, testnats.SeedOnly(""))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { testwait.Returns(t, "the privacy-answer writer to close", writer.Close) })
				testwait.Eventually(t, "the privacy-answer writer to connect", writer.Connected)
				fake := clocktest.New(time.Now())
				var late atomic.Bool
				captured, release := make(chan struct{}), make(chan struct{})
				answer := newPrivacyAnswer(reader, logging.New("test"))
				answer.clock = fake
				answer.read = func(ctx context.Context, client *bus.Client) (bus.LeaderEntry, error) {
					if row.disconnected && !client.Connection().IsConnected() {
						return bus.LeaderEntry{}, bus.ErrReconnecting
					}
					entry, err := bus.ReadPrivacyAnswer(ctx, client)
					if !late.CompareAndSwap(true, false) {
						return entry, err
					}
					close(captured)
					select {
					case <-release:
						return entry, err
					case <-ctx.Done():
						return bus.LeaderEntry{}, ctx.Err()
					}
				}
				answer.refresh(t.Context())
				if got := answer.current(); got != "open" {
					t.Fatalf("before the restriction the listener's answer is %q, want open", got)
				}
				attachPrivacyAnswer(rig, answer)
				receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
				token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
				requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent, privEvent), http.StatusOK, "the registration while everything is public")

				late.Store(row.late)
				pollPrivacyAnswer(t, answer)
				readAt := fake.Now().Add(privacyAnswerRefresh)
				fake.AwaitArmedAt(t, "the listener's next read of the answer", readAt)
				if row.disconnected {
					proxy.Cut()
					t.Cleanup(proxy.Restore)
					testwait.Eventually(t, "the answer reader to disconnect before the restriction", func() bool {
						return !reader.Connection().IsConnected()
					})
					fake.Advance(privacyAnswerRefresh)
					if got := answer.current(); got != "open" {
						t.Fatalf("the disconnect ended an answer only two seconds old: %q, want open", got)
					}
				} else if row.late {
					fake.Advance(privacyAnswerRefresh)
					testwait.Receive(t, "the hub to answer open to the read that returns late", captured)
					hold.Hold(privacyAnswerLeaderRead)
				} else {
					held := hold.Hold(privacyAnswerLeaderRead)
					fake.Advance(privacyAnswerRefresh)
					testwait.Receive(t, "a read of the answer to get no reply", held.Withheld())
				}

				guard := &privacyanswer.Guard{Client: writer, Clock: clocktest.TimeoutsAtGiveUp(t, fake)}
				committed := make(chan error, 1)
				go func() { committed <- commitFirstRestriction(t.Context(), database, guard, restricted) }()
				fake.AwaitArmedAt(t, "the restriction to wait out every open answer", readAt.Add(35*time.Second))
				if row.late {
					fake.Advance(9 * time.Second)
					close(release)
					testwait.Eventually(t, "the listener to take the late answer, dated from its read's start", func() bool {
						view := answer.view.Load()
						return view != nil && view.started.Equal(readAt)
					})
					if got := answer.current(); got != "open" {
						t.Fatalf("nine seconds after its read the late answer is %q, want open until its own 30 seconds end", got)
					}
					fake.Advance(26 * time.Second)
				} else {
					fake.Advance(35 * time.Second)
				}
				if err := testwait.Receive(t, "the restriction to commit", committed); err != nil {
					t.Fatalf("commit the first restriction: %v", err)
				}
				if got := answer.current(); got != "" {
					t.Fatalf("once the restriction committed the listener's answer is %q, want unknown", got)
				}
				issue := "PRIV-1"
				own := contracts.LegacyAgentSubject(privIntruder)
				item := listenerStoredMessage(t, database, own, "session:"+privIntruder, &issue)
				if _, err := rig.harness.client.JS().Publish(own, marshalListenerEnvelope(t, item)); err != nil {
					t.Fatal(err)
				}
				marker, _ := rig.storeEvent(t, infraEvent)
				receiver.noneBefore(t, marker)

				hold.Release()
				if row.disconnected {
					proxy.Restore()
					testwait.Eventually(t, "the answer reader to reconnect after the restriction commits", func() bool {
						return reader.Connection().IsConnected()
					})
					answer.refresh(t.Context())
				}
				fake.Advance(bus.RequestTimeout)
				testwait.Eventually(t, "the listener to read the restricted answer", func() bool { return answer.current() == "restricted" })
				marker, _ = rig.storeEvent(t, infraEvent)
				receiver.noneBefore(t, marker)
				if _, err := database.Pool.Exec(t.Context(), `insert into project_access(project_key, principal_kind, principal, added_by)
					values ('PRIV', 'person', 'outside@example.com', '{"kind":"user","id":"alice"}')`); err != nil {
					t.Fatal(err)
				}
				if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != item.EventID {
					t.Fatalf("once its person sees PRIV the session received %s, want the item that waited, %s", got, item.EventID)
				}
			})
		}
	}
}
