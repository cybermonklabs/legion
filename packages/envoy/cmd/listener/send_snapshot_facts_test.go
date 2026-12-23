package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type snapshotReadGate struct {
	at      time.Time
	armed   atomic.Bool
	reads   atomic.Int32
	held    chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *snapshotReadGate) now() time.Time {
	if g.armed.Load() && g.reads.Add(1) == 2 {
		close(g.held)
		<-g.release
	}
	return g.at
}

func (g *snapshotReadGate) unblock() { g.once.Do(func() { close(g.release) }) }

func putSnapshotRecord(t *testing.T, rig *privateRig, record session.KnownSession) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(record.SessionID, encoded); err != nil {
		t.Fatalf("write the record: %v", err)
	}
	testwait.Eventually(t, "the known-session copy to receive the snapshot", func() bool {
		got, found := rig.deps.known.Get(record.SessionID)
		return found && got.Title == record.Title && got.LastSeen == record.LastSeen &&
			got.ScopeRecorded() && slices.Equal(got.ScopeProjects(), record.ScopeProjects())
	})
}

func TestRecordViewsAuthorizeTheSnapshotTheyExpose(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"list", "registry", "send"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			rows := []string{"private_to_public", "private_unchanged_control", "public_unchanged_control"}
			if route == "registry" {
				rows = append(rows, "public_to_private", "absent_to_private")
			}
			for _, order := range rows {
				t.Run(order, func(t *testing.T) {
					t.Parallel()
					const target = "ses_record_snapshot"
					rig := newPrivateRig(t)
					token := rig.namedToken(privIntruder, "INFRA")
					requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the sender's registration")
					rig.makePrivate(t, "PRIV")
					startSessionStandIn(t, rig.url, target, answerDone)
					gate := &snapshotReadGate{at: time.Now(), held: make(chan struct{}), release: make(chan struct{})}
					t.Cleanup(gate.unblock)
					// A sweep would read the same clock without taking part in the route's snapshots.
					rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Connection(), gate.now,
						session.WithKnownSessionTimers(clocktest.New(gate.at)),
						session.WithKnownSessionTouches(session.KnownSessionTouches{Ready: func(ctx context.Context) error {
							<-ctx.Done()
							return ctx.Err()
						}}))
					rig.rebuildRoutes()
					private := session.KnownSession{
						SessionID: target, Title: "private snapshot", Capabilities: []string{"aside"},
						Topics: []string{"notifications.team.snapshot"}, LastSeen: gate.at.UnixMilli(),
						Principal: "named:PRIV:owner@example.com", PrincipalRecorded: true,
						Scope: session.NewKnownScope("named:PRIV:owner@example.com", []string{"PRIV"}),
					}
					public := session.KnownSession{
						SessionID: target, Title: "public snapshot", Capabilities: []string{"btw"},
						Topics: []string{"notifications.team.snapshot"}, LastSeen: gate.at.Add(time.Minute).UnixMilli(),
						Principal: "named:PUB:owner@example.com", PrincipalRecorded: true,
						Scope: session.NewKnownScope("named:PUB:owner@example.com", []string{"PUB"}),
					}
					initial, replacement := &private, (*session.KnownSession)(nil)
					switch order {
					case "private_to_public":
						replacement = &public
					case "public_to_private":
						initial, replacement = &public, &private
					case "absent_to_private":
						initial, replacement = nil, &private
					case "public_unchanged_control":
						initial = &public
					}
					if initial != nil {
						putSnapshotRecord(t, rig, *initial)
					}
					method, path, body := http.MethodGet, "/v1/sessions?include=unresponsive&ids="+target, ""
					switch route {
					case "registry":
						path = "/v1/registry/" + target + "?include=unresponsive"
					case "send":
						method, path = http.MethodPost, sendRoute
						body = fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"check this snapshot"}`, target, privIntruder)
					}
					request := brokerTokenRequest(t, rig.caller, method, path, token, body)
					gate.armed.Store(true)
					answers := serveInBackground(rig.handler, request)
					var answer *httptest.ResponseRecorder
					select {
					case <-gate.held:
						if replacement != nil {
							putSnapshotRecord(t, rig, *replacement)
						}
						gate.unblock()
						answer = testwait.Receive(t, "the snapshot route to answer", answers)
					case answer = <-answers:
					case <-testwait.Context(t).Done():
						t.Fatal("the route neither answered nor reached the second record read")
					}
					if route == "list" {
						listed := listed(t, answer)
						info, shown := listed[target]
						if order == "private_unchanged_control" && shown {
							t.Fatalf("the unchanged private snapshot was listed: %+v", info)
						}
						if order == "public_unchanged_control" && !shown {
							t.Fatal("the unchanged public snapshot was omitted")
						}
						if shown && (info.Title != "public snapshot" || !slices.Equal(info.Capabilities, []string{"btw"}) || info.LastSeen != public.LastSeen || !info.FromRecord || info.State != session.Unresponsive) {
							t.Fatalf("the list exposed a snapshot the caller cannot read: %+v", info)
						}
						return
					}
					if answer.Code == http.StatusNotFound {
						var refusal listenerwire.NoLiveSessionRefusal
						if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
							t.Fatal(err)
						}
						if refusal.LastSeen != 0 || refusal.State != session.Gone || order == "public_unchanged_control" {
							t.Fatalf("the refusal disclosed a hidden record or refused a public one: %s", answer.Body.String())
						}
						return
					}
					requireStatus(t, answer, http.StatusOK, method+" "+path)
					if order == "private_unchanged_control" {
						t.Fatalf("the unchanged private snapshot was exposed: %s", answer.Body.String())
					}
					if route == "send" {
						info := readSendAnswer(t, answer)
						if info.LastSeen != public.LastSeen || info.State != sessionStateConnected || info.RecipientState != string(session.Unresponsive) {
							t.Fatalf("the send used a snapshot the caller cannot read: %s", answer.Body.String())
						}
						return
					}
					var info listenerwire.StoppedSessionInfo
					if err := json.Unmarshal(answer.Body.Bytes(), &info); err != nil {
						t.Fatal(err)
					}
					if info.Title != "public snapshot" || !slices.Equal(info.Capabilities, []string{"btw"}) || info.LastSeen != public.LastSeen || !info.FromRecord || info.State != string(session.Unresponsive) {
						t.Fatalf("the registry exposed a snapshot the caller cannot read: %+v", info)
					}
				})
			}
		})
	}
}

func TestRegistryPreservesAProbeLostBeforeItsBound(t *testing.T) {
	t.Parallel()
	for _, cut := range []bool{true, false} {
		name := "connection_lost_before_probe_bound"
		if !cut {
			name = "published_unanswered_control"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := keyedRig(t)
			const target = "ses_registry_probe_facts"
			rig.register(t, target, deliveryModes(nil))
			rig.stop(t, target)
			probeClient := bustest.HeldClient(t, rig.url)
			receiver := testnats.Connect(t, rig.url)
			requests := make(chan *natsgo.Msg, 1)
			if _, err := receiver.ChanSubscribe(bus.DeliverSubject(target), requests); err != nil {
				t.Fatalf("subscribe the silent probe receiver: %v", err)
			}
			if err := receiver.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush the silent receiver: %v", err)
			}
			fake := clocktest.New(time.Now())
			rig.deps.clock = fake
			rig.deps.probeRequest = probeClient.RequestCore
			captured := make(chan context.Context, 1)
			before := func(ctx context.Context) { captured <- ctx }
			beforeField := reflect.ValueOf(probeClient).Elem().FieldByName("beforeConfirmedPublish")
			beforeHook := reflect.NewAt(beforeField.Type(), unsafe.Pointer(beforeField.UnsafeAddr())).Elem().Addr().Interface().(*atomic.Pointer[func(context.Context)])
			previousBefore := beforeHook.Swap(&before)
			waiting, goOn := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(goOn) })
			wait := func() {
				close(waiting)
				<-goOn
			}
			waitField := reflect.ValueOf(probeClient).Elem().FieldByName("replyWaitBegins")
			waitHook := reflect.NewAt(waitField.Type(), unsafe.Pointer(waitField.UnsafeAddr())).Elem().Addr().Interface().(*atomic.Pointer[func()])
			previousWait := waitHook.Swap(&wait)
			requestCtx, cancelRequest := context.WithCancel(testwait.Context(t))
			request := httptest.NewRequest(http.MethodGet, "/v1/registry/"+target+"?include=unresponsive", nil).WithContext(requestCtx)
			answers := serveInBackground(rig.mux, request)
			t.Cleanup(func() {
				release()
				cancelRequest()
				beforeHook.Store(previousBefore)
				waitHook.Store(previousWait)
			})
			watched := testwait.Receive(t, "the probe's connection-bound context", captured)
			testwait.Receive(t, "the confirmed probe to reach its reply wait", waiting)
			testwait.Receive(t, "the silent receiver to receive the probe", requests)
			if cut {
				if err := probeClient.Connection().ForceReconnect(); err != nil {
					t.Fatalf("cut the probe's connection: %v", err)
				}
				testwait.Receive(t, "connection loss to cancel the probe", watched.Done())
				if !errors.Is(context.Cause(watched), bus.ErrRequestLostWithConnection) || requestCtx.Err() != nil {
					t.Fatalf("before the probe's bound: cause %v, route error %v; want connection loss with the route still open", context.Cause(watched), requestCtx.Err())
				}
			}
			fake.Advance(sendRequestBound(connectionProbeTimeout))
			release()
			answer := testwait.Receive(t, "the registry route to answer", answers)
			if requestCtx.Err() != nil {
				t.Fatalf("the route's own context ended: %v", requestCtx.Err())
			}
			if cut {
				if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" {
					t.Fatalf("the registry read after a lost probe answered %d with Retry-After %q, body %s; want retryable 503, not an absent session", answer.Code, answer.Header().Get("Retry-After"), answer.Body.String())
				}
			} else {
				requireStatus(t, answer, http.StatusNotFound, "the registry read after a published unanswered probe")
			}
		})
	}
}
