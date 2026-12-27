package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

type prefixTestSplitRemoval struct {
	NativeRemoval
	removal NativeRemoval
}

func (r prefixTestSplitRemoval) Remove(ctx context.Context, request NativeRemovalRequest) (NativeRemovalResult, error) {
	return r.removal.Remove(ctx, request)
}

func TestAWrongInboxPrefixFailsClosed(t *testing.T) {
	program := catchuptest.StartProgram(t, cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-catchup", Dir: "../../../cmd/catchup"}), []string{removalBusIdentity}, nil)
	subject, err := listenerwire.CatchupDispatchUnfollowSubject(removalBusIdentity)
	require.NoError(t, err)
	run := func(t *testing.T, prefix string, split, noUnfollow bool) {
		t.Parallel()
		seed, public := testnats.User(t)
		readSeed, readPublic := testnats.User(t)
		grant := natsgrant.Dispatch(removalBusIdentity)
		readGrant := natsgrant.Dispatch(removalBusIdentity)
		readGrant.Subscribe = append(slices.Clone(readGrant.Subscribe), removalBusPrefix+".>")
		server := testnats.StartGranted(t,
			testnats.GrantedUser{Public: public, Grant: prefixServerGrant(grant)},
			testnats.GrantedUser{Public: readPublic, Grant: prefixServerGrant(readGrant)})
		local := testnats.Connect(t, server.AdminURL)
		remote := program.Cluster.Connect(t, 0, program.Cluster.Operator)
		forwarded := make(chan string, 16)
		_, err := local.Subscribe(subject, func(msg *nats.Msg) {
			forwarded <- msg.Reply
			if err := remote.PublishRequest(subject, msg.Reply, msg.Data); err != nil {
				t.Error(err)
			}
		})
		require.NoError(t, err)
		_, err = remote.Subscribe(prefix+".>", func(msg *nats.Msg) {
			if err := local.PublishMsg(msg); err != nil {
				t.Error(err)
			}
		})
		require.NoError(t, err)
		require.NoError(t, local.FlushWithContext(testnats.Context(t)))
		require.NoError(t, remote.FlushWithContext(testnats.Context(t)))
		registry := metrics.New()
		connect := func(seed, prefix string, registry *metrics.Registry) NativeRemoval {
			conn, err := envoybus.ConnectNativeRemoval(t.Name(), []string{server.URL()}, testnats.SeedOnly(seed), prefix)
			require.NoError(t, err)
			testcleanup.Add(t, conn.Close)
			return NewBusNativeRemoval(conn, removalBusIdentity, registry)
		}
		remover := connect(seed, prefix, registry)
		if split {
			remover = prefixTestSplitRemoval{NativeRemoval: connect(readSeed, removalBusPrefix, nil), removal: remover}
		}
		database := storetest.Open(t)
		writeTurnOnRecord(t, database)
		frame := newLatchFrameWith(t, database, database, NewLatch(database.Pool, true, true, turnOnRecordCommit, clock.Real(), nil), remover)
		for _, version := range []string{"v1", "v2"} {
			response := dispatchRequest(t, frame.handler, http.MethodDelete, "/api/"+version+"/issues/"+frame.key+"/subscribers/"+frame.session, nil, "alice")
			requireAnswer(t, "wrong-prefix DELETE", response, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
			requireRemovalPending(t, frame, database)
			require.Zero(t, countEventsOfType(t, database, "subscription.removed"))
			if noUnfollow {
				require.Contains(t, string(registry.Text("envoy_unreadable_subject_total")), `envoy_unreadable_subject_total{stream="KV_envoy_transfers",writer="dispatch"} 0`)
				require.Zero(t, countEventsOfType(t, database, "subscription.remove_legacy_done"))
				select {
				case reply := <-forwarded:
					t.Fatalf("unfollow unexpectedly sent with reply %s", reply)
				default:
				}
				require.Empty(t, frame.listener.unsubscribeCalls())
				frame.listener.mu.Lock()
				follows := len(frame.listener.interests[frame.session]) > 0
				frame.listener.mu.Unlock()
				require.True(t, follows, "a failed transfer read must leave the legacy follow in place")
				continue
			}
			reply := testwait.Receive(t, "the forwarded catch-up unfollow request", forwarded)
			require.True(t, strings.HasPrefix(reply, prefix+"."))
			if version != "v2" {
				continue
			}
			records, err := frame.served.pendingSubscriptionRemovals(t.Context(), database.Pool, issueOwner(frame.key), frame.session, nil)
			require.NoError(t, err)
			require.Len(t, records, 1)
			outcome, err := frame.served.advanceRemoval(t.Context(), TurnOnState{record: &TurnOnRecord{}}, records[0], aliceActor, removalRequestBounds)
			require.NoError(t, err)
			require.Equal(t, removalCauseTimeout, outcome.cause)
			testwait.Receive(t, "the timed-out unfollow attempt", forwarded)
		}
		logged := server.Log()
		for _, line := range strings.Split(logged, "\n") {
			t.Log(line)
		}
		if prefix == "_INBOX_outside" {
			require.Contains(t, logged, `Subscription Violation - Subject "_INBOX_outside.`)
			require.Contains(t, logged, public)
		}
	}
	t.Run("row_1", func(t *testing.T) { run(t, "_INBOX", false, false) })
	t.Run("row_2", func(t *testing.T) {
		t.Run("one_connection", func(t *testing.T) { run(t, "_INBOX_outside", false, true) })
		t.Run("removal_request", func(t *testing.T) { run(t, "_INBOX_outside", true, false) })
	})
}

func prefixServerGrant(grant natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{Publish: testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny}, Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny}}
}
