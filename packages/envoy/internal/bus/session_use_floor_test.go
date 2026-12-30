//go:build unix

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func sessionUseFloorClient(t *testing.T, urls ...string) *Client {
	t.Helper()
	if len(urls) == 0 {
		urls = []string{testnats.URL(t)}
	}
	client, err := Connect(urls)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return client
}

func sessionUseFloorBucket(t *testing.T, client *Client) nats.KeyValue {
	t.Helper()
	kv, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: PrivacyAnswerBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	return kv
}

func TestSessionUseFloorCASIsIndependentOfPrivacyAnswer(t *testing.T) {
	t.Parallel()
	client := sessionUseFloorClient(t)
	kv := sessionUseFloorBucket(t, client)
	ctx := testnats.Context(t)
	_, err := kv.PutString("answer", "restricted")
	require.NoError(t, err)
	missing, err := ReadSessionUseFloor(ctx, client)
	require.NoError(t, err)
	require.Equal(t, LeaderAbsent, missing.Kind, "the privacy answer is not a session-use floor")
	require.Zero(t, missing.Revision)
	firstValue := []byte{0, 255, '{', '}', '\n'}
	first, err := WriteSessionUseFloor(ctx, client, firstValue, 0)
	require.NoError(t, err)
	require.NotZero(t, first)
	stored, err := kv.Get("session_use_floor")
	require.NoError(t, err)
	require.Equal(t, first, stored.Revision())
	require.Equal(t, firstValue, stored.Value())
	answerRevision, err := kv.PutString("answer", "open")
	require.NoError(t, err)
	require.Greater(t, answerRevision, first)
	entry, err := ReadSessionUseFloor(ctx, client)
	require.NoError(t, err)
	require.Equal(t, LeaderPut, entry.Kind)
	require.Equal(t, first, entry.Revision)
	require.Equal(t, firstValue, entry.Value)
	secondValue := []byte("opaque floor without JSON")
	second, err := WriteSessionUseFloor(ctx, client, secondValue, first)
	require.NoError(t, err, "a privacy-answer write must not invalidate the floor revision")
	require.Greater(t, second, answerRevision)
	for _, previous := range []uint64{0, first, answerRevision} {
		revision, err := WriteSessionUseFloor(ctx, client, []byte("stale overwrite"), previous)
		require.True(t, IsCASConflict(err), "previous %d: %v", previous, err)
		require.Zero(t, revision)
		unchanged, err := ReadSessionUseFloor(ctx, client)
		require.NoError(t, err)
		require.Equal(t, second, unchanged.Revision)
		require.Equal(t, secondValue, unchanged.Value)
	}
	answer, err := kv.Get("answer")
	require.NoError(t, err)
	require.Equal(t, answerRevision, answer.Revision())
	require.Equal(t, "open", string(answer.Value()))
}

func TestSessionUseFloorZeroRevisionNeverOverwrites(t *testing.T) {
	t.Parallel()
	client := sessionUseFloorClient(t)
	kv := sessionUseFloorBucket(t, client)
	ctx := testnats.Context(t)
	first, err := WriteSessionUseFloor(ctx, client, nil, 0)
	require.NoError(t, err)
	entry, err := ReadSessionUseFloor(ctx, client)
	require.NoError(t, err)
	require.Equal(t, LeaderPut, entry.Kind, "an empty value is still a stored put")
	require.Equal(t, first, entry.Revision)
	for _, operation := range []struct {
		name string
		mark func(string, ...nats.DeleteOpt) error
	}{
		{"delete", kv.Delete},
		{"purge", kv.Purge},
	} {
		t.Run(operation.name, func(t *testing.T) {
			require.NoError(t, operation.mark("session_use_floor"))
			marker, err := ReadSessionUseFloor(ctx, client)
			require.NoError(t, err)
			require.Equal(t, LeaderMarker, marker.Kind)
			require.Greater(t, marker.Revision, first)
			require.Empty(t, marker.Value)
			revision, err := WriteSessionUseFloor(ctx, client, []byte("create over marker"), 0)
			require.True(t, IsCASConflict(err), "previous zero after %s: %v", operation.name, err)
			require.Zero(t, revision)
			unchanged, err := ReadSessionUseFloor(ctx, client)
			require.NoError(t, err)
			require.Equal(t, marker.Kind, unchanged.Kind)
			require.Equal(t, marker.Revision, unchanged.Revision)
			first, err = WriteSessionUseFloor(ctx, client, []byte("replacement"), marker.Revision)
			require.NoError(t, err)
		})
	}
}

func TestSessionUseFloorDistinguishesServerWrittenValues(t *testing.T) {
	t.Parallel()
	client := sessionUseFloorClient(t)
	kv := sessionUseFloorBucket(t, client)
	_, err := kv.PutString("source", "not a client floor")
	require.NoError(t, err)
	copied := testnats.ServerCopiesKey(t, client.Connection(), PrivacyAnswerBucket, "session_use_floor", PrivacyAnswerBucket, "source")
	entry, err := ReadSessionUseFloor(testnats.Context(t), client)
	require.NoError(t, err)
	require.Equal(t, LeaderServerWritten, entry.Kind)
	require.Equal(t, copied, entry.Revision)
	require.Empty(t, entry.Value)
	require.True(t, entry.WrittenByServer())
}

func TestSessionUseFloorNeverCreatesStorage(t *testing.T) {
	t.Parallel()
	for _, operatorMade := range []bool{false, true} {
		t.Run(fmt.Sprintf("operator-made=%t", operatorMade), func(t *testing.T) {
			client, err := Connect([]string{testnats.URL(t)}, WithEnvironment(func(name string) (string, bool) {
				if operatorMade && name == StreamsOperatorMadeEnvVar {
					return "1", true
				}
				return "", false
			}))
			require.NoError(t, err)
			t.Cleanup(client.Close)
			ctx := testnats.Context(t)
			entry, err := ReadSessionUseFloor(ctx, client)
			if operatorMade {
				require.ErrorIs(t, err, ErrStreamNotMade)
			} else {
				require.NoError(t, err)
				require.Equal(t, LeaderAbsent, entry.Kind)
			}
			require.Zero(t, entry.Revision)
			_, err = WriteSessionUseFloor(ctx, client, []byte("missing bucket"), 0)
			require.Error(t, err)
			require.False(t, IsCASConflict(err), "a missing bucket is not a stale revision")
			_, err = client.JS().StreamInfo("KV_envoy_privacy_answer")
			require.ErrorIs(t, err, nats.ErrStreamNotFound)
		})
	}
}

func TestSessionUseFloorListedButUnreadableIsNotAbsent(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	admin := sessionUseFloorClient(t, uri)
	kv := sessionUseFloorBucket(t, admin)
	stored, err := kv.PutString("session_use_floor", "retained floor")
	require.NoError(t, err)
	var fail atomic.Bool
	fail.Store(true)
	relay := testnats.StartPublishRewriteRelayOn(t, uri, "$JS.API.STREAM.MSG.GET.KV_envoy_privacy_answer", func(data []byte) ([]byte, error) {
		var request struct {
			LastFor string `json:"last_by_subj"`
		}
		if err := json.Unmarshal(data, &request); err != nil {
			return nil, err
		}
		if fail.Load() && request.LastFor == "$KV.envoy_privacy_answer.session_use_floor" {
			request.LastFor = "$KV.envoy_privacy_answer.unreadable_fixture"
			return json.Marshal(request)
		}
		return data, nil
	})
	client := sessionUseFloorClient(t, relay.URL())
	entry, err := ReadSessionUseFloor(testnats.Context(t), client)
	require.ErrorIs(t, err, ErrUnreadableSubject)
	require.NotEqual(t, LeaderPut, entry.Kind)
	fail.Store(false)
	entry, err = ReadSessionUseFloor(testnats.Context(t), client)
	require.NoError(t, err)
	require.Equal(t, stored, entry.Revision)
	require.Equal(t, "retained floor", string(entry.Value))
}

func TestSessionUseFloorUsesDedicatedRepliesForReadsAndWrites(t *testing.T) {
	t.Parallel()
	client := sessionUseFloorClient(t)
	sessionUseFloorBucket(t, client)
	conn := client.Connection()
	tap := func(subject string) *nats.Subscription {
		t.Helper()
		sub, err := conn.SubscribeSync(subject)
		require.NoError(t, err)
		t.Cleanup(func() { _ = sub.Unsubscribe() })
		return sub
	}
	gets := tap("$JS.API.STREAM.MSG.GET.KV_envoy_privacy_answer")
	infos := tap("$JS.API.STREAM.INFO.KV_envoy_privacy_answer")
	puts := tap("$KV.envoy_privacy_answer.session_use_floor")
	ctx := testnats.Context(t)
	require.NoError(t, conn.FlushWithContext(ctx))
	_, err := ReadSessionUseFloor(ctx, client)
	require.NoError(t, err)
	first, err := WriteSessionUseFloor(ctx, client, []byte("first"), 0)
	require.NoError(t, err)
	_, err = WriteSessionUseFloor(ctx, client, []byte("stale"), 0)
	require.True(t, IsCASConflict(err))
	_, err = ReadSessionUseFloor(ctx, client)
	require.NoError(t, err)
	replies := map[string]bool{}
	require.NoError(t, conn.FlushWithContext(ctx))
	for _, sub := range []*nats.Subscription{gets, infos, puts} {
		count, _, err := sub.Pending()
		require.NoError(t, err)
		require.Positive(t, count, "no request reached %s", sub.Subject)
		for range count {
			request, err := sub.NextMsgWithContext(ctx)
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(request.Reply, "_INBOX_envoy._session_use_floor."),
				"request to %s answers under %q, not the Dispatch-only floor prefix", request.Subject, request.Reply)
			require.False(t, replies[request.Reply], "requests reused reply %s", request.Reply)
			replies[request.Reply] = true
			if request.Subject == "$KV.envoy_privacy_answer.session_use_floor" {
				require.Equal(t, "0", request.Header.Get(nats.ExpectedLastSubjSeqHdr))
				require.Empty(t, request.Header["Nats-Expected-Last-Sequence"])
			}
		}
	}
	entry, err := ReadSessionUseFloor(ctx, client)
	require.NoError(t, err)
	require.Equal(t, first, entry.Revision)
	require.Equal(t, "first", string(entry.Value))
}

func TestSessionUseFloorRejectsIncompleteMessageMetadata(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{}`,
		`{"message":{}}`,
		`{"message":{"subject":"$KV.envoy_privacy_answer.session_use_floor","seq":1}}`,
		`{"message":{"subject":"$KV.envoy_privacy_answer.session_use_floor","time":"2026-12-29T00:00:00Z"}}`,
		`{"message":{"subject":"$KV.envoy_privacy_answer.answer","seq":1,"time":"2026-12-29T00:00:00Z"}}`,
		`{"message":{"subject":"$KV.envoy_privacy_answer.session_use_floor","seq":1,"time":"0001-01-01T00:00:00Z"}}`,
		`{"message":{"subject":"$KV.envoy_privacy_answer.session_use_floor","seq":0,"time":"2026-12-29T00:00:00Z"}}`,
		`{"message":{"subject":"$KV.envoy_privacy_answer.session_use_floor","seq":1,"time":"2026-12-29T00:00:00Z","hdrs":"bm90IGEgaGVhZGVy"}}`,
	} {
		t.Run(raw, func(t *testing.T) {
			entry, err := decodeSessionUseFloorEntry([]byte(raw))
			require.Error(t, err)
			require.NotEqual(t, LeaderPut, entry.Kind)
		})
	}
	_, err := decodeSessionUseFloorEntry([]byte(`{"error":{"code":403,"err_code":10039,"description":"denied"}}`))
	var api *nats.APIError
	require.ErrorAs(t, err, &api)
	require.False(t, IsCASConflict(err))
}

func TestSessionUseFloorRejectsIncompleteSubjectSnapshots(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{}`,
		`{"state":{"last_seq":0},"cluster":{"leader":"n1"}}`,
		`{"total":0,"state":{},"cluster":{"leader":"n1"}}`,
		`{"total":-1,"state":{"last_seq":0},"cluster":{"leader":"n1"}}`,
		`{"total":1,"state":{"last_seq":4},"cluster":{"leader":"n1"}}`,
		`{"total":0,"state":{"last_seq":4,"subjects":{"$KV.envoy_privacy_answer.session_use_floor":1}},"cluster":{"leader":"n1"}}`,
		`{"total":1,"state":{"last_seq":4,"subjects":{"$KV.envoy_privacy_answer.session_use_floor":0}},"cluster":{"leader":"n1"}}`,
		`{"total":1,"state":{"last_seq":0,"subjects":{"$KV.envoy_privacy_answer.session_use_floor":1}},"cluster":{"leader":"n1"}}`,
		`{"total":1,"state":{"last_seq":4,"subjects":{"$KV.envoy_privacy_answer.answer":1}},"cluster":{"leader":"n1"}}`,
		`{"total":0,"state":{"last_seq":0}}`,
		`{"total":0,"state":{"last_seq":0},"cluster":{"leader":"n1","replicas":[{"name":"n1"}]}}`,
		`{"total":2,"state":{"last_seq":4,"subjects":{"$KV.envoy_privacy_answer.session_use_floor":1}},"cluster":{"leader":"n1"}}`,
		`{"total":1,"state":{"last_seq":4,"subjects":{"$KV.envoy_privacy_answer.session_use_floor":5}},"cluster":{"leader":"n1"}}`,
		`{"total":1,"state":{"last_seq":4,"num_subjects":0,"subjects":{"$KV.envoy_privacy_answer.session_use_floor":1}},"cluster":{"leader":"n1"}}`,
	} {
		t.Run(raw, func(t *testing.T) {
			_, err := decodeSessionUseFloorListed([]byte(raw))
			require.Error(t, err)
		})
	}
	for _, row := range []struct {
		raw    string
		listed bool
	}{
		{`{"total":0,"state":{"last_seq":4,"num_subjects":1},"cluster":{"leader":"n1"}}`, false},
		{`{"total":1,"state":{"last_seq":4,"subjects":{"$KV.envoy_privacy_answer.session_use_floor":1}},"cluster":{"leader":"n1"}}`, true},
	} {
		listed, err := decodeSessionUseFloorListed([]byte(row.raw))
		require.NoError(t, err)
		require.Equal(t, row.listed, listed)
	}
}

func TestSessionUseFloorRejectsIncompleteWriteAcknowledgements(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{}`, `{"stream":"KV_envoy_privacy_answer"}`, `{"seq":1}`, `{"stream":"KV_envoy_privacy_answer","seq":0}`, `{"stream":"OTHER","seq":1}`, `not JSON`} {
		t.Run(raw, func(t *testing.T) {
			revision, err := decodeSessionUseFloorAcknowledgement([]byte(raw))
			require.Error(t, err)
			require.Zero(t, revision)
		})
	}
	moved := fmt.Errorf("wrapped: %w", &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequence})
	revision, err := decodeSessionUseFloorAcknowledgement([]byte(`{"stream":"KV_envoy_privacy_answer","seq":7}`))
	require.NoError(t, err)
	require.Equal(t, uint64(7), revision)
	revision, err = decodeSessionUseFloorAcknowledgement([]byte(`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence"}}`))
	require.Zero(t, revision)
	require.True(t, IsCASConflict(fmt.Errorf("wrapped: %w", err)))
	revision, err = decodeSessionUseFloorAcknowledgement([]byte(`{"error":{"code":403,"err_code":10039,"description":"denied"}}`))
	require.Zero(t, revision)
	require.Error(t, err)
	require.False(t, IsCASConflict(err))
	require.True(t, IsCASConflict(moved))
}

func TestSessionUseFloorRefusesDisconnectedOrCanceledCalls(t *testing.T) {
	t.Parallel()
	for _, client := range []*Client{nil, {}} {
		_, err := ReadSessionUseFloor(testnats.Context(t), client)
		require.Error(t, err)
		_, err = WriteSessionUseFloor(testnats.Context(t), client, nil, 0)
		require.Error(t, err)
	}
	client := sessionUseFloorClient(t)
	sessionUseFloorBucket(t, client)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	cancel()
	_, err := WriteSessionUseFloor(ctx, client, []byte("canceled"), 0)
	require.ErrorIs(t, err, context.Canceled)
	_, err = ReadSessionUseFloor(ctx, client)
	require.ErrorIs(t, err, context.Canceled)
	entry, err := ReadSessionUseFloor(testnats.Context(t), client)
	require.NoError(t, err)
	require.Equal(t, LeaderAbsent, entry.Kind)
	client.Close()
	ctx, cancel = context.WithTimeout(testnats.Context(t), time.Second)
	defer cancel()
	_, err = ReadSessionUseFloor(ctx, client)
	require.Error(t, err)
	require.False(t, errors.Is(err, context.DeadlineExceeded), "a closed connection must fail without waiting")
	_, err = WriteSessionUseFloor(ctx, client, nil, 0)
	require.Error(t, err)
}

func TestSessionUseFloorAcceptsOpaqueHeaderlessValues(t *testing.T) {
	t.Parallel()
	client := sessionUseFloorClient(t)
	kv := sessionUseFloorBucket(t, client)
	for _, value := range [][]byte{nil, {0, 255, 'n', 'o', 't', ' ', 'J', 'S', 'O', 'N'}} {
		revision, err := kv.Put("session_use_floor", value)
		require.NoError(t, err)
		entry, err := ReadSessionUseFloor(testnats.Context(t), client)
		require.NoError(t, err)
		require.Equal(t, LeaderPut, entry.Kind)
		require.Equal(t, revision, entry.Revision)
		require.Equal(t, string(value), string(entry.Value))
	}
}

func TestSessionUseFloorBucketDeadlineStartsBeforeTheClientLock(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]func(context.Context, *Client) error{
		"read": func(ctx context.Context, client *Client) error {
			_, err := ReadSessionUseFloor(ctx, client)
			return err
		},
		"write": func(ctx context.Context, client *Client) error {
			_, err := WriteSessionUseFloor(ctx, client, []byte("bounded"), 0)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			client, err := Connect([]string{testnats.URL(t)}, WithClock(fake), WithBucketReadTimeout(37*time.Second))
			require.NoError(t, err)
			t.Cleanup(client.Close)
			client.mu.Lock()
			defer client.mu.Unlock()
			ended := runCall(func() (struct{}, error) {
				return struct{}{}, call(context.Background(), client)
			})
			end := start.Add(37 * time.Second)
			fake.AwaitArmedAt(t, "the floor call's bucket deadline before the client lock", end)
			fake.Set(end)
			_, err = ended.await(t, "the floor call to end while the client lock is held")
			require.ErrorIs(t, err, context.DeadlineExceeded)
		})
	}
}

func TestSessionUseFloorReleasesRepliesOnCancellationAndDisconnect(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]func(context.Context, *Client) error{
		"read": func(ctx context.Context, client *Client) error {
			_, err := ReadSessionUseFloor(ctx, client)
			return err
		},
		"write": func(ctx context.Context, client *Client) error {
			_, err := WriteSessionUseFloor(ctx, client, []byte("unanswered"), 0)
			return err
		},
	} {
		for _, disconnect := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/disconnect=%t", name, disconnect), func(t *testing.T) {
				t.Parallel()
				hold := testnats.StartReplyHold(t, testnats.URL(t))
				client := sessionUseFloorClient(t, hold.URL())
				sessionUseFloorBucket(t, client)
				conn := client.Connection()
				before := conn.NumSubscriptions()
				subject := "$JS.API.STREAM.MSG.GET.KV_envoy_privacy_answer"
				if name == "write" {
					subject = "$KV.envoy_privacy_answer.session_use_floor"
				}
				held := hold.Hold(subject)
				t.Cleanup(hold.Release)
				ctx, cancel := context.WithCancel(testnats.Context(t))
				defer cancel()
				ended := runCall(func() (struct{}, error) { return struct{}{}, call(ctx, client) })
				testwait.Receive(t, "the floor reply to be withheld", held.Withheld())
				if disconnect {
					client.Close()
				} else {
					cancel()
				}
				_, err := ended.await(t, "the unanswered floor call to end")
				if disconnect {
					require.Error(t, err)
					require.False(t, errors.Is(err, context.DeadlineExceeded))
				} else {
					require.ErrorIs(t, err, context.Canceled)
				}
				testwait.Eventually(t, "the floor reply subscription to be released", func() bool {
					return conn.NumSubscriptions() <= before
				})
			})
		}
	}
}
