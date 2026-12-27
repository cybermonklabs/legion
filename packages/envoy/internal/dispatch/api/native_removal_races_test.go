package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type removalSchedulePoint struct {
	name    string
	release chan struct{}
}

func removalInterleavings() [][]string {
	var orders [][]string
	var add func([]string, int, int)
	add = func(order []string, a, b int) {
		if a == 3 && b == 3 {
			orders = append(orders, append([]string{}, order...))
			return
		}
		if a < 3 {
			add(append(order, fmt.Sprintf("client_%d", a)), a+1, b)
		}
		if b < 3 {
			add(append(order, fmt.Sprintf("sweep_%d", b)), a, b+1)
		}
	}
	add(nil, 0, 0)
	return orders
}

func TestAClientRetryAndASweepPassCompleteARemovalOnce(t *testing.T) {
	t.Parallel()
	for _, activated := range []bool{false, true} {
		name := "legacy_done"
		if activated {
			name = "activated"
		}
		t.Run(name, func(t *testing.T) {
			for index, order := range removalInterleavings() {
				t.Run(fmt.Sprintf("order_%02d", index), func(t *testing.T) {
					fake := clocktest.New(time.Now().Add(time.Hour))
					frame := newRemovalFrame(t, removalFrameOptions{stepOn: true, clock: fake})
					sweep := newRemovalFrame(t, removalFrameOptions{database: frame.database, key: frame.key, clock: fake})
					_, uri := testnats.Start(t)
					const session = "ses_race"
					record := frame.seedRequest(t, session, aliceActor, !activated)
					if activated {
						admin := testnats.Connect(t, uri)
						kv := testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: native.TransfersBucket})
						key, err := native.TransferKey(session)
						require.NoError(t, err)
						data, err := native.EncodeTransfer(native.Transfer{State: native.TransferActivated, SessionID: session, TransferID: strings.Repeat("1", 32), SourceStream: strings.Repeat("2", 64), Profile: native.TransferProfile{Name: native.TransferProfileNative, Version: strings.Repeat("3", 64)}, Commit: &native.TransferCommit{Start: 1, Topics: []string{}, Transition: native.TransitionIdentity{Place: 1, Link: strings.Repeat("4", 64), At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}, RoleCut: "cut"})
						require.NoError(t, err)
						_, err = kv.Put(key, data)
						require.NoError(t, err)
						frame.follow(session)
						sweep.follow(session)
					}
					points := make(chan removalSchedulePoint, 8)
					gate := func(name string) {
						point := removalSchedulePoint{name, make(chan struct{})}
						points <- point
						select {
						case <-point.release:
						case <-t.Context().Done():
						}
					}
					var answersMu sync.Mutex
					answeredBy := map[string]bool{}
					for _, lane := range []struct {
						name  string
						frame removalFrame
					}{{"client", frame}, {"sweep", sweep}} {
						lane.frame.served.removalHooks.afterRead = func(context.Context, pendingRemoval, bool) { gate(lane.name + "_0") }
						lane.frame.served.removalHooks.beforeCompletion = func(context.Context, pendingRemoval) {
							answersMu.Lock()
							answered := answeredBy[lane.name]
							answersMu.Unlock()
							if !answered {
								t.Error("completion before this attempt's catch-up result")
							}
							gate(lane.name + "_2")
						}
						conn, err := envoybus.ConnectNativeRemoval(t.Name()+lane.name, []string{uri}, func(string) (string, bool) { return "", false }, "_INBOX_envoy.dispatch."+lane.name)
						require.NoError(t, err)
						testcleanup.Add(t, conn.Close)
						lane.frame.served.deps.NativeRemoval = NewBusNativeRemoval(conn, lane.name, lane.frame.registry)
						responder := newUnfollowResponderFor(t, uri, lane.name)
						responder.answering(func(msg *nats.Msg, request listenerwire.CatchupDispatchUnfollowRequest) {
							if request.Change != record.change() {
								t.Errorf("catch-up change = %s, want %s", request.Change, record.change())
							}
							gate(lane.name + "_1")
							answersMu.Lock()
							answeredBy[lane.name] = true
							answersMu.Unlock()
							replyUnfollow(t, msg, request, nil)
						})
					}
					clientDone := make(chan int, 1)
					sweepDone := make(chan struct{}, 1)
					go func() {
						response := frame.remove(t, "v1", session)
						points <- removalSchedulePoint{name: "client_ended"}
						clientDone <- response.Code
					}()
					go func() {
						sweep.sweep(t)
						points <- removalSchedulePoint{name: "sweep_ended"}
						sweepDone <- struct{}{}
					}()
					reached := map[string]chan struct{}{}
					await := func(lane, step string) {
						t.Helper()
						for {
							if _, ok := reached[lane+"_"+step]; ok {
								return
							}
							require.NotContains(t, reached, lane+"_ended", "the attempt ended before its step %s\nclient:\n%s\nsweep:\n%s", step, frame.logs, sweep.logs)
							point := testwait.Receive(t, "a removal schedule point", points)
							if strings.HasPrefix(point.name, lane+"_") {
								require.Equal(t, lane+"_"+step, point.name, "the attempt left its order of steps\nclient:\n%s\nsweep:\n%s", frame.logs, sweep.logs)
							}
							reached[point.name] = point.release
						}
					}
					following := map[string]string{"0": "1", "1": "2", "2": "ended"}
					await("client", "0")
					await("sweep", "0")
					answered := false
					for _, next := range order {
						if !answered {
							require.Zero(t, frame.count(t, "subscription.removed"), "completion before a catch-up result")
						}
						lane, step, _ := strings.Cut(next, "_")
						answered = answered || step == "1"
						close(reached[next])
						await(lane, following[step])
					}
					require.Equal(t, http.StatusNoContent, testwait.Receive(t, "the client retry", clientDone))
					testwait.Receive(t, "the sweep pass", sweepDone)
					require.Equal(t, 1, frame.count(t, "subscription.removed"))
					require.Empty(t, frame.open(t, session))
					if activated {
						require.Zero(t, frame.count(t, "subscription.remove_legacy_done"))
						require.Empty(t, frame.listener.unsubscribeCalls())
						require.Empty(t, sweep.listener.unsubscribeCalls())
					}
				})
			}
		})
	}
}
