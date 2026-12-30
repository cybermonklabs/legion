//go:build unix

package envoybus_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

type sessionUseFloorHub struct {
	server *testnats.Granted
	admin  nats.JetStreamContext
	bucket nats.KeyValue
	seeds  map[string]string
}

func startSessionUseFloorHub(t *testing.T, provision bool) sessionUseFloorHub {
	t.Helper()
	const machine = "session-use-floor"
	dispatch := natsgrant.Dispatch(machine)
	noWrite := natsgrant.Dispatch(machine)
	noWrite.PublishDeny = append(noWrite.PublishDeny, "$KV.envoy_privacy_answer.session_use_floor")
	noRead := natsgrant.Dispatch(machine)
	noRead.PublishDeny = append(noRead.PublishDeny,
		"$JS.API.STREAM.MSG.GET.KV_envoy_privacy_answer", "$JS.API.STREAM.INFO.KV_envoy_privacy_answer")
	hub := sessionUseFloorHub{seeds: map[string]string{}}
	var users []testnats.GrantedUser
	for name, grant := range map[string]natsgrant.Permissions{
		"dispatch": dispatch,
		"no write": noWrite,
		"no read":  noRead,
		"listener": natsgrant.Listener(machine),
	} {
		seed, public := testnats.User(t)
		hub.seeds[name] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}})
	}
	hub.server = testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, hub.server.AdminURL)
	t.Cleanup(admin.Close)
	var err error
	hub.admin, err = admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = hub.admin.AddStream(&nats.StreamConfig{
		Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage,
	})
	require.NoError(t, err)
	if provision {
		hub.bucket, err = hub.admin.CreateKeyValue(&nats.KeyValueConfig{Bucket: "envoy_privacy_answer", Storage: nats.MemoryStorage})
		require.NoError(t, err)
	}
	return hub
}

func (h sessionUseFloorHub) client(t *testing.T, name string) *envoybus.SessionUseFloor {
	t.Helper()
	seed := h.seeds[name]
	require.NotEmpty(t, seed)
	client, err := envoybus.ConnectSessionUseFloor(name, []string{h.server.URL()}, func(key string) (string, bool) {
		switch key {
		case "NATS_NKEY_SEED":
			return seed, true
		case "ENVOY_STREAMS_OPERATOR_MADE":
			return "1", true
		default:
			return "", false
		}
	})
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return client
}

func sessionUseFloorAfterConnect[T any](t *testing.T, call func() (T, error)) (T, error) {
	t.Helper()
	type answer struct {
		value T
		err   error
	}
	got := testwait.Until(t, "the floor operation to answer after its background connection", func() (answer, bool) {
		value, err := call()
		return answer{value: value, err: err}, !errors.Is(err, envoybus.ErrReconnecting)
	})
	return got.value, got.err
}

func sessionUseFloorRead(t *testing.T, client *envoybus.SessionUseFloor) envoybus.SessionUseFloorEntry {
	t.Helper()
	entry, err := sessionUseFloorAfterConnect(t, func() (envoybus.SessionUseFloorEntry, error) {
		return client.Read(testnats.Context(t))
	})
	require.NoError(t, err)
	return entry
}

func TestSessionUseFloorPublicDispatchGrantPreservesOpaqueValuesAndCAS(t *testing.T) {
	t.Parallel()
	hub := startSessionUseFloorHub(t, true)
	client := hub.client(t, "dispatch")
	answerRevision, err := hub.bucket.PutString("answer", "restricted")
	require.NoError(t, err)
	entry := sessionUseFloorRead(t, client)
	require.Equal(t, envoybus.PrivacyAnswerAbsent, entry.Kind)
	require.Zero(t, entry.Revision)
	value := []byte{0, 255, '{', '}', '\n'}
	first, err := client.Write(testnats.Context(t), value, 0)
	require.NoError(t, err)
	require.Greater(t, first, answerRevision)
	stored, err := hub.bucket.Get("session_use_floor")
	require.NoError(t, err)
	require.Equal(t, first, stored.Revision())
	require.Equal(t, value, stored.Value())
	answerRevision, err = hub.bucket.PutString("answer", "open")
	require.NoError(t, err)
	secondValue := []byte("opaque, not a session-use document")
	second, err := client.Write(testnats.Context(t), secondValue, first)
	require.NoError(t, err, "a privacy-answer write must not invalidate the floor revision")
	require.Greater(t, second, answerRevision)
	for _, previous := range []uint64{0, first, answerRevision} {
		revision, err := client.Write(testnats.Context(t), []byte("stale"), previous)
		require.Zero(t, revision)
		require.True(t, envoybus.SessionUseFloorMoved(fmt.Errorf("wrapped: %w", err)), "previous %d: %v", previous, err)
		entry := sessionUseFloorRead(t, client)
		require.Equal(t, envoybus.PrivacyAnswerPut, entry.Kind)
		require.Equal(t, second, entry.Revision)
		require.Equal(t, secondValue, entry.Value)
	}
	answer, err := hub.bucket.Get("answer")
	require.NoError(t, err)
	require.Equal(t, answerRevision, answer.Revision())
	require.Equal(t, "open", string(answer.Value()))
	require.False(t, envoybus.SessionUseFloorMoved(nil))
	require.False(t, envoybus.SessionUseFloorMoved(context.Canceled))
	client.Close()
	_, err = client.Read(testnats.Context(t))
	require.Error(t, err)
	_, err = client.Write(testnats.Context(t), []byte("closed"), second)
	require.Error(t, err)
	stored, err = hub.bucket.Get("session_use_floor")
	require.NoError(t, err)
	require.Equal(t, second, stored.Revision())
	require.Equal(t, secondValue, stored.Value())
}

func TestSessionUseFloorPublicZeroRevisionCannotReplaceMarkers(t *testing.T) {
	t.Parallel()
	hub := startSessionUseFloorHub(t, true)
	client := hub.client(t, "dispatch")
	sessionUseFloorRead(t, client)
	revision, err := client.Write(testnats.Context(t), nil, 0)
	require.NoError(t, err)
	entry := sessionUseFloorRead(t, client)
	require.Equal(t, envoybus.PrivacyAnswerPut, entry.Kind)
	require.Equal(t, revision, entry.Revision)
	require.Empty(t, entry.Value)
	for _, mark := range []struct {
		name string
		call func(string, ...nats.DeleteOpt) error
	}{{"delete", hub.bucket.Delete}, {"purge", hub.bucket.Purge}} {
		t.Run(mark.name, func(t *testing.T) {
			require.NoError(t, mark.call("session_use_floor"))
			entry := sessionUseFloorRead(t, client)
			require.Equal(t, envoybus.PrivacyAnswerMarker, entry.Kind)
			require.Greater(t, entry.Revision, revision)
			require.Empty(t, entry.Value)
			refused, err := client.Write(testnats.Context(t), []byte("create over marker"), 0)
			require.Zero(t, refused)
			require.True(t, envoybus.SessionUseFloorMoved(err), "%v", err)
			require.Equal(t, entry, sessionUseFloorRead(t, client))
			revision, err = client.Write(testnats.Context(t), []byte("replace marker"), entry.Revision)
			require.NoError(t, err)
		})
	}
}

func TestSessionUseFloorPublicRefusesWrongGrants(t *testing.T) {
	t.Parallel()
	hub := startSessionUseFloorHub(t, true)
	writer := hub.client(t, "dispatch")
	sessionUseFloorRead(t, writer)
	value := []byte("unchanged")
	revision, err := writer.Write(testnats.Context(t), value, 0)
	require.NoError(t, err)
	for _, name := range []string{"no write", "listener"} {
		t.Run(name, func(t *testing.T) {
			client := hub.client(t, name)
			refused, err := sessionUseFloorAfterConnect(t, func() (uint64, error) {
				return client.Write(testnats.Context(t), []byte("not Dispatch's floor"), revision)
			})
			require.Zero(t, refused)
			require.ErrorIs(t, err, envoybus.ErrRefused)
			require.False(t, envoybus.SessionUseFloorMoved(err))
			stored, err := hub.bucket.Get("session_use_floor")
			require.NoError(t, err)
			require.Equal(t, revision, stored.Revision())
			require.Equal(t, value, stored.Value())
		})
	}
	reader := hub.client(t, "no read")
	entry, err := sessionUseFloorAfterConnect(t, func() (envoybus.SessionUseFloorEntry, error) {
		return reader.Read(testnats.Context(t))
	})
	require.ErrorIs(t, err, envoybus.ErrRefused)
	require.Zero(t, entry.Revision)
	require.Empty(t, entry.Value)
	require.False(t, envoybus.SessionUseFloorMoved(err))
}

func TestSessionUseFloorPublicNeverCreatesMissingStorage(t *testing.T) {
	t.Parallel()
	hub := startSessionUseFloorHub(t, false)
	client := hub.client(t, "dispatch")
	entry, err := sessionUseFloorAfterConnect(t, func() (envoybus.SessionUseFloorEntry, error) {
		return client.Read(testnats.Context(t))
	})
	require.Error(t, err)
	require.Zero(t, entry.Revision)
	_, err = client.Write(testnats.Context(t), []byte("missing"), 0)
	require.Error(t, err)
	require.False(t, envoybus.SessionUseFloorMoved(err))
	_, err = hub.admin.StreamInfo("KV_envoy_privacy_answer")
	require.ErrorIs(t, err, nats.ErrStreamNotFound)
}

func TestSessionUseFloorPublicReadsHeaderlessAndServerWrittenValues(t *testing.T) {
	t.Parallel()
	hub := startSessionUseFloorHub(t, true)
	client := hub.client(t, "dispatch")
	value := []byte{0, 255, 'o', 'p', 'a', 'q', 'u', 'e'}
	revision, err := hub.bucket.Put("session_use_floor", value)
	require.NoError(t, err)
	entry := sessionUseFloorRead(t, client)
	require.Equal(t, envoybus.PrivacyAnswerPut, entry.Kind)
	require.Equal(t, revision, entry.Revision)
	require.True(t, bytes.Equal(value, entry.Value))
	_, err = hub.bucket.PutString("source", "server copy is not authoritative")
	require.NoError(t, err)
	admin := testnats.Connect(t, hub.server.AdminURL)
	defer admin.Close()
	copied := testnats.ServerCopiesKey(t, admin, "envoy_privacy_answer", "session_use_floor", "envoy_privacy_answer", "source")
	entry = sessionUseFloorRead(t, client)
	require.Equal(t, envoybus.PrivacyAnswerServerWritten, entry.Kind)
	require.Equal(t, copied, entry.Revision)
	require.Empty(t, entry.Value)
}
