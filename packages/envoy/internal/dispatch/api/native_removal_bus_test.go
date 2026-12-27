package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const removalBusIdentity = "removal-test"
const removalBusPrefix = "_INBOX_envoy.dispatch.removal-test"

type unfollowResponder struct {
	conn     *nats.Conn
	sub      *nats.Subscription
	mu       sync.Mutex
	requests []listenerwire.CatchupDispatchUnfollowRequest
	answer   func(*nats.Msg, listenerwire.CatchupDispatchUnfollowRequest)
}

func newUnfollowResponder(t *testing.T, uri string) *unfollowResponder {
	return newUnfollowResponderFor(t, uri, removalBusIdentity)
}

func newUnfollowResponderFor(t *testing.T, uri, identity string) *unfollowResponder {
	t.Helper()
	r := &unfollowResponder{conn: testnats.Connect(t, uri)}
	subject, err := listenerwire.CatchupDispatchUnfollowSubject(identity)
	require.NoError(t, err)
	r.sub, err = r.conn.Subscribe(subject, func(msg *nats.Msg) {
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowRequest](msg.Data)
		if err != nil {
			t.Error(err)
			return
		}
		r.mu.Lock()
		r.requests = append(r.requests, request)
		answer := r.answer
		r.mu.Unlock()
		if answer != nil {
			answer(msg, request)
			return
		}
		replyUnfollow(t, msg, request, nil)
	})
	require.NoError(t, err)
	require.NoError(t, r.conn.FlushWithContext(testnats.Context(t)))
	return r
}

func replyUnfollow(t *testing.T, msg *nats.Msg, request listenerwire.CatchupDispatchUnfollowRequest, refusal *listenerwire.CatchupRefusal) {
	t.Helper()
	answer := listenerwire.CatchupDispatchUnfollowAnswer{RequestID: request.RequestID, Refusal: refusal}
	if refusal == nil {
		seq := uint64(7)
		answer.Result = &listenerwire.CatchupDispatchUnfollowResult{Change: request.Change, Contexts: 1, Seq: &seq}
	}
	body, err := listenerwire.EncodeCatchup(answer)
	if err != nil {
		t.Error(err)
		return
	}
	if err := msg.Respond(body); err != nil {
		t.Error(err)
	}
}

func (r *unfollowResponder) sent() []listenerwire.CatchupDispatchUnfollowRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}
func (r *unfollowResponder) answering(answer func(*nats.Msg, listenerwire.CatchupDispatchUnfollowRequest)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

func busNativeRemoval(t *testing.T, uri string, registry *metrics.Registry) NativeRemoval {
	t.Helper()
	conn, err := envoybus.ConnectNativeRemoval(t.Name(), []string{uri}, func(string) (string, bool) { return "", false }, removalBusPrefix)
	require.NoError(t, err)
	testcleanup.Add(t, conn.Close)
	return NewBusNativeRemoval(conn, removalBusIdentity, registry)
}

func plainConnection(t *testing.T, uri string) *nats.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, uri, "")
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func TestBusNativeRemovalMapsTransportAndTransferAnswers(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	r := newUnfollowResponder(t, uri)
	registry := metrics.New()
	remover := busNativeRemoval(t, uri, registry)
	request := NativeRemovalRequest{SessionID: "ses_adapter", Topics: []string{"notifications.dispatch.issue.TEST-1.>"}, Change: strings.Repeat("a", 32), Asker: Asker{Kind: AskerPerson, ID: "alice"}}
	result, err := remover.Remove(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, uint64(1), result.Contexts)
	require.Equal(t, uint64(7), *result.Seq)
	require.Equal(t, request.Change, r.sent()[0].Change)
	require.Equal(t, listenerwire.CatchupAskerPerson, r.sent()[0].Asker.Kind)
	retry := uint64(23)
	r.answering(func(msg *nats.Msg, request listenerwire.CatchupDispatchUnfollowRequest) {
		replyUnfollow(t, msg, request, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry})
	})
	_, err = remover.Remove(t.Context(), request)
	var unavailable *NativeUnavailableError
	require.ErrorAs(t, err, &unavailable)
	require.Equal(t, 23*time.Millisecond, unavailable.RetryAfter)
	r.answering(func(msg *nats.Msg, request listenerwire.CatchupDispatchUnfollowRequest) {
		replyUnfollow(t, msg, request, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalNotNative})
	})
	_, err = remover.Remove(t.Context(), request)
	require.ErrorIs(t, err, ErrNotNative)
	r.answering(func(*nats.Msg, listenerwire.CatchupDispatchUnfollowRequest) {})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	_, err = remover.Remove(ctx, request)
	cancel()
	require.ErrorIs(t, err, ErrNativeTimeout)
	require.NoError(t, r.sub.Unsubscribe())
	require.NoError(t, r.conn.FlushWithContext(testnats.Context(t)))
	_, err = remover.Remove(t.Context(), request)
	require.ErrorIs(t, err, ErrNoResponders)
	state, err := remover.Transfer(t.Context(), "ses_adapter")
	require.NoError(t, err)
	require.Equal(t, TransferNoBucket, state)
	admin := testnats.Connect(t, uri)
	kv := testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: native.TransfersBucket})
	state, err = remover.Transfer(t.Context(), "ses_adapter")
	require.NoError(t, err)
	require.Equal(t, TransferAbsent, state)
	name := "envoy_unreadable_subject_total"
	require.Contains(t, string(registry.Text(name)), name+`{stream="KV_envoy_transfers",writer="dispatch"} 0`)
	key, err := native.TransferKey("ses_adapter")
	require.NoError(t, err)
	_, err = kv.Put(key, []byte("malformed"))
	require.NoError(t, err)
	for range 2 {
		_, err = remover.Transfer(t.Context(), "ses_adapter")
		require.ErrorIs(t, err, ErrTransferUnreadable)
	}
	require.Contains(t, string(registry.Text(name)), name+`{stream="KV_envoy_transfers",writer="dispatch"} 0`)
	t.Run("permission", func(t *testing.T) {
		seed, public := testnats.User(t)
		server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: []string{"unrelated"}},
			Subscribe: testnats.GrantRules{Allow: []string{removalBusPrefix + ".>"}},
		}})
		conn, err := envoybus.ConnectNativeRemoval(t.Name(), []string{server.URL()}, testnats.SeedOnly(seed), removalBusPrefix)
		require.NoError(t, err)
		testcleanup.Add(t, conn.Close)
		registry := metrics.New()
		remover := NewBusNativeRemoval(conn, removalBusIdentity, registry)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err = remover.Transfer(ctx, "ses_adapter")
		require.ErrorIs(t, err, ErrTransferUnreadable)
		require.ErrorIs(t, err, nats.ErrPermissionViolation)
		require.Contains(t, string(registry.Text(name)), name+`{stream="KV_envoy_transfers",writer="dispatch"} 0`)
	})
	t.Run("unanswered", func(t *testing.T) {
		_, uri := testnats.StartConfig(t, "", nil, true)
		admin := plainConnection(t, uri)
		heard := make(chan struct{}, 1)
		_, err := admin.Subscribe("$JS.API.STREAM.INFO.KV_envoy_transfers", func(*nats.Msg) { heard <- struct{}{} })
		require.NoError(t, err)
		require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
		registry := metrics.New()
		remover := busNativeRemoval(t, uri, registry)
		fake := clocktest.New(time.Now().Add(time.Hour))
		ctx, cancel := fake.WithTimeout(t.Context(), time.Second)
		defer cancel()
		ended := make(chan error, 1)
		go func() {
			_, err := remover.Transfer(ctx, "ses_adapter")
			ended <- err
		}()
		testwait.Receive(t, "the unanswered transfer read", heard)
		fake.Advance(time.Second)
		err = testwait.Receive(t, "the transfer read ending at its deadline", ended)
		require.ErrorIs(t, err, ErrTransferUnreadable)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Contains(t, string(registry.Text(name)), name+`{stream="KV_envoy_transfers",writer="dispatch"} 0`)
	})
	t.Run("listed_but_unreadable", func(t *testing.T) {
		_, uri := testnats.StartConfig(t, "", nil, true)
		admin := plainConnection(t, uri)
		const stream = "KV_" + native.TransfersBucket
		subject, err := native.TransferKeySubject("ses_adapter")
		require.NoError(t, err)
		_, err = admin.Subscribe("$JS.API.STREAM.INFO."+stream, func(msg *nats.Msg) {
			body, err := json.Marshal(map[string]any{
				"state":   map[string]any{"messages": 1, "subjects": map[string]uint64{subject: 1}},
				"cluster": map[string]string{"leader": "leader"},
			})
			if err != nil {
				t.Error(err)
				return
			}
			if err := msg.Respond(body); err != nil {
				t.Error(err)
			}
		})
		require.NoError(t, err)
		_, err = admin.Subscribe("$JS.API.STREAM.MSG.GET."+stream, func(msg *nats.Msg) {
			if err := msg.Respond([]byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)); err != nil {
				t.Error(err)
			}
		})
		require.NoError(t, err)
		require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
		registry := metrics.New()
		remover := busNativeRemoval(t, uri, registry)
		for count := 1; count <= 2; count++ {
			_, err := remover.Transfer(t.Context(), "ses_adapter")
			require.ErrorIs(t, err, ErrTransferUnreadable)
			want := " 1"
			if count == 2 {
				want = " 2"
			}
			require.Contains(t, string(registry.Text(name)), name+`{stream="KV_envoy_transfers",writer="dispatch"}`+want)
		}
	})
}

func TestEachRefusalCodeTheRemoverEndsARecordWithIsListed(t *testing.T) {
	t.Parallel()
	expected := []string{"OAUTH_SCOPE_REQUIRED"}
	for _, code := range listenerwire.AllCatchupRefusalCodes {
		err := nativeRemovalRefusal(&listenerwire.CatchupRefusal{Code: code})
		var refused *NativeRefusedError
		if errors.As(err, &refused) {
			require.Equal(t, string(code), refused.Code)
			expected = append(expected, string(code))
		}
		if code == listenerwire.CatchupRefusalUnavailable {
			var unavailable *NativeUnavailableError
			require.ErrorAs(t, err, &unavailable)
		}
		if code == listenerwire.CatchupRefusalNotNative {
			require.ErrorIs(t, err, ErrNotNative)
		}
	}
	require.ElementsMatch(t, expected, removalRefusedCodes)
	registry := metrics.New()
	registerRemovalMarks(registry)
	for _, code := range expected {
		require.Contains(t, string(registry.Text(removalsRefusedMetric)), removalsRefusedMetric+`{code="`+code+`"} 0`)
	}
}
