package envoybus_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const nativeRemovalIdentity = "adapter-test"
const nativeRemovalPrefix = "_INBOX_envoy.dispatch.adapter-test"
const transferStream = "KV_" + native.TransfersBucket

func nativeRemovalConnection(t *testing.T, uri, seed, prefix string) *envoybus.NativeRemovalClient {
	t.Helper()
	conn, err := envoybus.ConnectNativeRemoval(t.Name(), []string{uri}, testnats.SeedOnly(seed), prefix)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func unfollowRequest() listenerwire.CatchupDispatchUnfollowRequest {
	return listenerwire.CatchupDispatchUnfollowRequest{
		SessionID: "ses_adapter", Topics: []string{"notifications.dispatch.issue.TEST-1.>"}, Change: strings.Repeat("2", 32),
		Asker: listenerwire.CatchupDispatchAsker{Kind: listenerwire.CatchupAskerPerson, ID: "person"},
	}
}

func TestDispatchUnfollowMapsEachAnswer(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	responder := testnats.Connect(t, uri)
	subject, err := listenerwire.CatchupDispatchUnfollowSubject(nativeRemovalIdentity)
	require.NoError(t, err)
	client := nativeRemovalConnection(t, uri, "", nativeRemovalPrefix)
	retry := uint64(17)
	drawn := map[string]bool{}
	for _, row := range []struct {
		name                                       string
		refusal                                    *listenerwire.CatchupRefusal
		silent, wrongID, malformed, invalidRequest bool
		want                                       error
	}{
		{name: "result"},
		{name: "unavailable", refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry}},
		{name: "bad_request", refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}},
		{name: "not_native", refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalNotNative}},
		{name: "deadline", silent: true, want: envoybus.ErrNativeRemovalTimeout},
		{name: "wrong_request", wrongID: true},
		{name: "malformed", malformed: true},
		{name: "invalid_request_reaches_catchup", invalidRequest: true, refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}},
	} {
		t.Run(row.name, func(t *testing.T) {
			heard := make(chan listenerwire.CatchupDispatchUnfollowRequest, 1)
			sub, err := responder.Subscribe(subject, func(msg *nats.Msg) {
				var request listenerwire.CatchupDispatchUnfollowRequest
				if row.invalidRequest {
					err = json.Unmarshal(msg.Data, &request)
				} else {
					request, err = listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowRequest](msg.Data)
				}
				if err != nil {
					t.Error(err)
					return
				}
				heard <- request
				if row.silent {
					return
				}
				if row.malformed {
					_ = msg.Respond([]byte("not json"))
					return
				}
				answer := listenerwire.CatchupDispatchUnfollowAnswer{RequestID: request.RequestID, Refusal: row.refusal}
				if row.wrongID {
					answer.RequestID = strings.Repeat("3", 32)
				}
				if row.refusal == nil {
					seq := uint64(9)
					answer.Result = &listenerwire.CatchupDispatchUnfollowResult{Change: request.Change, Contexts: 2, Seq: &seq}
				}
				data, encodeErr := listenerwire.EncodeCatchup(answer)
				if encodeErr != nil {
					t.Error(encodeErr)
					return
				}
				_ = msg.Respond(data)
			})
			require.NoError(t, err)
			defer sub.Unsubscribe()
			require.NoError(t, responder.FlushWithContext(testnats.Context(t)))
			request := unfollowRequest()
			if row.invalidRequest {
				request.Change = "probe"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			answer, err := client.DispatchUnfollow(ctx, nativeRemovalIdentity, request)
			if row.want != nil {
				require.ErrorIs(t, err, row.want)
			} else if row.wrongID || row.malformed {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				if row.refusal != nil {
					require.Equal(t, row.refusal, answer.Refusal)
				} else {
					require.Equal(t, uint64(2), answer.Result.Contexts)
					require.Equal(t, uint64(9), *answer.Result.Seq)
				}
			}
			sent := testwait.Receive(t, "the unfollow request", heard)
			require.Regexp(t, "^[0-9a-f]{32}$", sent.RequestID)
			require.False(t, drawn[sent.RequestID], "two attempts share a request id")
			drawn[sent.RequestID] = true
			request.RequestID = sent.RequestID
			require.Equal(t, request, sent)
		})
	}
	require.NoError(t, responder.FlushWithContext(testnats.Context(t)))
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = client.DispatchUnfollow(ctx, nativeRemovalIdentity, unfollowRequest())
	require.ErrorIs(t, err, envoybus.ErrNoResponders)
	for _, row := range []struct {
		name, prefix       string
		publish, subscribe []string
	}{
		{"request_permission", nativeRemovalPrefix, []string{"allowed"}, []string{nativeRemovalPrefix + ".>"}},
		{"inbox_permission", "_INBOX_outside", []string{subject}, []string{nativeRemovalPrefix + ".>"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{Publish: testnats.GrantRules{Allow: row.publish}, Subscribe: testnats.GrantRules{Allow: row.subscribe}}})
			denied := nativeRemovalConnection(t, server.URL(), seed, row.prefix)
			for range 2 {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				_, err := denied.DispatchUnfollow(ctx, nativeRemovalIdentity, unfollowRequest())
				cancel()
				require.ErrorIs(t, err, envoybus.ErrNativeRemovalPermission)
			}
		})
	}
}

func transferValue(t *testing.T, sid string, state native.TransferState) []byte {
	t.Helper()
	value := native.Transfer{State: state, SessionID: sid, TransferID: strings.Repeat("1", 32), SourceStream: strings.Repeat("2", 64), Profile: native.TransferProfile{Name: native.TransferProfileNative, Version: strings.Repeat("3", 64)}}
	if state == native.TransferCommitted || state == native.TransferOpen || state == native.TransferActivated {
		value.Commit = &native.TransferCommit{Start: 1, Topics: []string{}, Transition: native.TransitionIdentity{Place: 1, Link: strings.Repeat("4", 64), At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}
	}
	if state == native.TransferOpen || state == native.TransferActivated {
		value.RoleCut = "cut"
	}
	data, err := native.EncodeTransfer(value)
	require.NoError(t, err)
	return data
}

func TestTransferStateReadsEachStateAtTheLeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	admin := testnats.Connect(t, cluster.URLs()[0])
	client := nativeRemovalConnection(t, cluster.URLs()[1], "", nativeRemovalPrefix)
	state, present, err := client.TransferState(testnats.Context(t), "ses_adapter")
	require.NoError(t, err)
	require.False(t, present)
	require.Empty(t, state)
	kv := cluster.CreateKeyValue(t, admin, &nats.KeyValueConfig{Bucket: native.TransfersBucket, Replicas: 3})
	state, present, err = client.TransferState(testnats.Context(t), "ses_adapter")
	require.NoError(t, err)
	require.True(t, present)
	require.Empty(t, state)
	for _, want := range []native.TransferState{native.TransferPrepared, native.TransferCommitted, native.TransferOpen, native.TransferActivated, native.TransferAborted} {
		t.Run(string(want), func(t *testing.T) {
			key, err := native.TransferKey("ses_adapter")
			require.NoError(t, err)
			_, err = kv.Put(key, transferValue(t, "ses_adapter", want))
			require.NoError(t, err)
			state, present, err := client.TransferState(testnats.Context(t), "ses_adapter")
			require.NoError(t, err)
			require.True(t, present)
			require.Equal(t, want, state)
		})
	}
	state, present, err = client.TransferState(testnats.Context(t), "not native")
	require.NoError(t, err)
	require.True(t, present)
	require.Empty(t, state)
	key, err := native.TransferKey("ses_adapter")
	require.NoError(t, err)
	require.NoError(t, kv.Delete(key))
	state, present, err = client.TransferState(testnats.Context(t), "ses_adapter")
	require.NoError(t, err)
	require.True(t, present)
	require.Empty(t, state)
	_, err = kv.Put(key, []byte("malformed"))
	require.NoError(t, err)
	_, _, err = client.TransferState(testnats.Context(t), "ses_adapter")
	require.Error(t, err)
	require.NotErrorIs(t, err, envoybus.ErrTransferUnreadable)
	t.Run("permission", func(t *testing.T) {
		seed, public := testnats.User(t)
		server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: []string{"unrelated"}},
			Subscribe: testnats.GrantRules{Allow: []string{nativeRemovalPrefix + ".>"}},
		}})
		client := nativeRemovalConnection(t, server.URL(), seed, nativeRemovalPrefix)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, _, err := client.TransferState(ctx, "ses_adapter")
		require.ErrorIs(t, err, nats.ErrPermissionViolation)
		require.NotErrorIs(t, err, envoybus.ErrTransferUnreadable)
	})
}

func TestTransferStateAnswersUnavailableForAKeyUnreadableOnTheLeaderOnly(t *testing.T) {
	t.Parallel()
	require.NotEqual(t, 0, os.Geteuid(), "the unreadable-leader proof needs an unprivileged process")
	cluster := testnats.StartCluster(t, 3)
	admin := testnats.Connect(t, cluster.URLs()[0])
	kv := cluster.CreateKeyValue(t, admin, &nats.KeyValueConfig{Bucket: native.TransfersBucket, Replicas: 3, MaxBytes: 100000})
	key, err := native.TransferKey("ses_adapter")
	require.NoError(t, err)
	_, err = kv.Put(key, transferValue(t, "ses_adapter", native.TransferActivated))
	require.NoError(t, err)
	var last uint64
	for range 4 {
		last, err = kv.Put("filler", make([]byte, 10000))
		require.NoError(t, err)
	}
	cluster.AwaitStreamStored(t, "$G", transferStream, 3, last)
	block := filepath.Join(cluster.Servers[2].StoreDir(), "jetstream", "$G", "streams", transferStream, "msgs", "1.blk")
	_, err = os.Stat(filepath.Join(filepath.Dir(block), "2.blk"))
	require.NoError(t, err)
	cluster.Servers[2].Stop(t)
	require.NoError(t, os.Chmod(block, 0))
	t.Cleanup(func() { require.NoError(t, os.Chmod(block, 0640)) })
	cluster.Servers[2].Start(t)
	cluster.AwaitReady(t)
	cluster.AwaitStreamStored(t, "$G", transferStream, 3, last)
	cluster.MoveStreamLeader(t, transferStream, 2)
	client := nativeRemovalConnection(t, cluster.URLs()[0], "", nativeRemovalPrefix)
	for range 2 {
		_, _, err = client.TransferState(testnats.Context(t), "ses_adapter")
		require.ErrorIs(t, err, envoybus.ErrTransferUnreadable)
	}
	require.NoError(t, os.Chmod(block, 0640))
}

func TestTransferBucketReadsTheStreamsCreationTime(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	client := nativeRemovalConnection(t, uri, "", nativeRemovalPrefix)
	created, present, err := client.TransferBucket(testnats.Context(t))
	require.NoError(t, err)
	require.False(t, present)
	require.True(t, created.IsZero())
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: native.TransfersBucket})
	info, err := js.StreamInfo(transferStream)
	require.NoError(t, err)
	created, present, err = client.TransferBucket(testnats.Context(t))
	require.NoError(t, err)
	require.True(t, present)
	require.Equal(t, info.Created, created)
	require.NoError(t, js.DeleteStream(transferStream))
	_, present, err = client.TransferBucket(testnats.Context(t))
	require.NoError(t, err)
	require.False(t, present)
}

func TestCatchupServedUsesItsInboxPrefix(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	direct := listenerwire.CatchupServedDirectGetSubject()
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{Publish: testnats.GrantRules{Allow: []string{direct}}, Subscribe: testnats.GrantRules{Allow: []string{nativeRemovalPrefix + ".>"}}}})
	admin := testnats.Connect(t, server.AdminURL)
	kv := testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: native.ContextRecordsBucket})
	_, err := kv.Create(listenerwire.CatchupServedKey, servedMarker(t))
	require.NoError(t, err)
	reader, err := envoybus.ConnectCatchupServed(t.Name(), []string{server.URL()}, testnats.SeedOnly(seed), nativeRemovalPrefix)
	require.NoError(t, err)
	defer reader.Close()
	requireServed(t, reader, envoybus.CatchupServedPresent)
	control := connectServed(t, server.URL(), seed)
	requireServedError(t, control)
	t.Log(fmt.Sprintf("prefix %s succeeds; the default inbox is refused", nativeRemovalPrefix))
}
