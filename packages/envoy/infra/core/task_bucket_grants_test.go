package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
)

// taskKey is one claim's key in the task bucket, and taskStream the bucket's stream.
const (
	taskKey    = "legion-example-infra-1-implementer"
	taskStream = "KV_" + legiontasks.Bucket
)

// taskBucketConfig is the task bucket: one revision of each key, kept on file, with no TTL, on one
// copy, this server's replica count.
var taskBucketConfig = jetstream.KeyValueConfig{
	Bucket: legiontasks.Bucket, History: 1, Storage: jetstream.FileStorage, Replicas: 1,
}

// On one server enforcing the users this module renders, the operator makes the task bucket, as
// the topology's provisioning does.
// A writer holding the calls a writer of the task bucket makes (natsgrant.KVWrite) opens it,
// writes, reads, watches and deletes a claim's value, and the server refuses its create and update
// of the bucket's stream, which KVWrite does not hold.
// The listener's grant is refused every call on the bucket, as the session's is.
// Each refusal is the server's permissions violation naming the subject, not a timeout alone.
//
// The writer is a test-only user. DaemonPermissions names no task-bucket subject.
func TestTaskBucketGrantsOnAServer(t *testing.T) {
	t.Parallel()
	operatorSeed, operatorKey := testnats.User(t)
	writerSeed, writerKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	sessionSeed, sessionKey := testnats.User(t)
	// The writer's grant: JetStream's account info, which nats.go asks before it creates or updates
	// a bucket, then the bucket's writes, which hold no create or update of its stream, and the
	// reply inboxes the listener's user subscribes too.
	writerGrant := core.Permissions{
		Publish:   core.Rules{Allow: append([]string{"$JS.API.INFO"}, natsgrant.KVWrite(legiontasks.Bucket)...)},
		Subscribe: core.Rules{Allow: []string{natsgo.InboxPrefix + ">"}},
	}
	listenerGrant := core.ListenerPermissions("example-host-a")
	sessionGrant := core.SessionPermissions()
	everything := core.Rules{Allow: []string{">"}}
	config, err := core.Authorization{Users: []core.User{
		{Name: "example-operator", NKey: operatorKey, Publish: &everything, Subscribe: &everything, HasSeed: true},
		{Name: "example-writer", NKey: writerKey, Publish: &writerGrant.Publish, Subscribe: &writerGrant.Subscribe, HasSeed: true},
		{Name: "example-listener", NKey: listenerKey, Publish: &listenerGrant.Publish, Subscribe: &listenerGrant.Subscribe, HasSeed: true},
		{Name: "example-session", NKey: sessionKey, Publish: &sessionGrant.Publish, Subscribe: &sessionGrant.Subscribe, HasSeed: true},
	}}.Render(nil)
	require.NoError(t, err)
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)

	operator, _, _ := connectGranted(t, uri, operatorSeed, 10*time.Second)
	operatorJS, err := jetstream.New(operator)
	require.NoError(t, err)
	_, err = operatorJS.CreateKeyValue(taskContext(t), taskBucketConfig)
	require.NoError(t, err, "the operator could not make the task bucket")

	writer, writerLegacy, writerErrs := connectGranted(t, uri, writerSeed, 10*time.Second)
	writerJS, err := jetstream.New(writer)
	require.NoError(t, err)

	// The writer opens the bucket the operator made.
	kv, err := writerJS.KeyValue(taskContext(t), legiontasks.Bucket)
	require.NoError(t, err, "the writer's grant could not open the task bucket")

	value := []byte(`{"task":1}`)
	first, err := kv.Put(taskContext(t), taskKey, value)
	require.NoError(t, err, "the writer's grant could not write a claim's value")
	requireTaskValue(t, kv, writerLegacy, value, first)
	writerWatch := watchTasks(t, kv)
	requireTaskUpdate(t, writerWatch, jetstream.KeyValuePut, value, first)
	requireTaskUpdatesCaughtUp(t, writerWatch)

	listener, _, listenerErrs := connectGranted(t, uri, listenerSeed, time.Second)
	listenerJS, err := jetstream.New(listener)
	require.NoError(t, err)

	value = []byte(`{"task":2}`)
	second, err := kv.Put(taskContext(t), taskKey, value)
	require.NoError(t, err)
	requireTaskUpdate(t, writerWatch, jetstream.KeyValuePut, value, second)

	// The listener is refused the bucket's open and every call on the bucket, each by the server
	// naming the subject.
	refused := func(call func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		require.Error(t, call(ctx))
	}
	refused(func(ctx context.Context) error { _, err := listenerJS.KeyValue(ctx, legiontasks.Bucket); return err })
	requirePublishRefused(t, listenerErrs, "$JS.API.STREAM.INFO."+taskStream)
	for _, subject := range taskBucketCalls {
		require.NoError(t, listener.Publish(subject, nil))
		require.NoError(t, listener.Flush())
		requirePublishRefused(t, listenerErrs, subject)
	}
	requireTaskValue(t, kv, writerLegacy, value, second)

	// The writer's create of the bucket and update of its stream are refused too, each by the
	// server naming the subject: KVWrite holds neither.
	refused(func(ctx context.Context) error {
		_, err := writerJS.CreateKeyValue(ctx, taskBucketConfig)
		return err
	})
	requirePublishRefused(t, writerErrs, "$JS.API.STREAM.CREATE."+taskStream)
	refused(func(ctx context.Context) error {
		_, err := writerJS.UpdateKeyValue(ctx, taskBucketConfig)
		return err
	})
	requirePublishRefused(t, writerErrs, "$JS.API.STREAM.UPDATE."+taskStream)

	require.NoError(t, kv.Delete(taskContext(t), taskKey), "the writer's grant could not delete a claim's value")
	requireTaskUpdate(t, writerWatch, jetstream.KeyValueDelete, nil, 0)

	session, _, sessionErrs := connectGranted(t, uri, sessionSeed, time.Second)
	sessionJS, err := jetstream.New(session)
	require.NoError(t, err)
	refused(func(ctx context.Context) error { _, err := sessionJS.KeyValue(ctx, legiontasks.Bucket); return err })
	requirePublishRefused(t, sessionErrs, "$JS.API.STREAM.INFO."+taskStream)
	for _, subject := range append([]string{"$JS.API.INFO"}, taskBucketCalls...) {
		require.NoError(t, session.Publish(subject, nil))
		require.NoError(t, session.Flush())
		requirePublishRefused(t, sessionErrs, subject)
	}
	deliver := session.NewInbox()
	_, err = session.SubscribeSync(deliver)
	require.NoError(t, err)
	require.NoError(t, session.Flush())
	requireSubscribeRefused(t, sessionErrs, deliver)

	require.NoError(t, writer.Flush())
	require.NoError(t, listener.Flush())
	for name, errs := range map[string]<-chan error{"writer": writerErrs, "listener": listenerErrs} {
		select {
		case err := <-errs:
			t.Fatalf("the server refused the %s's grant something it should hold: %v", name, err)
		default:
		}
	}
}

// taskContext bounds one call the test expects to succeed.
func taskContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// requireTaskValue reads the claim's value through kv's direct get and through legacy's stored
// message get, which the stream's leader answers, and requires each to be want at revision.
func requireTaskValue(t *testing.T, kv jetstream.KeyValue, legacy natsgo.JetStreamContext, want []byte, revision uint64) {
	t.Helper()
	entry, err := kv.Get(taskContext(t), taskKey)
	require.NoError(t, err, "read the claim's value")
	require.Equal(t, revision, entry.Revision())
	require.Equal(t, want, entry.Value())
	stored, err := legacy.GetLastMsg(taskStream, "$KV."+legiontasks.Bucket+"."+taskKey)
	require.NoError(t, err, "read the claim's stored message")
	require.Equal(t, revision, stored.Sequence)
	require.Equal(t, entry.Value(), stored.Data)
}

// watchTasks watches every key of kv until the test ends.
func watchTasks(t *testing.T, kv jetstream.KeyValue) jetstream.KeyWatcher {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	watcher, err := kv.WatchAll(ctx)
	if err != nil {
		cancel()
	}
	require.NoError(t, err, "watch the task bucket")
	t.Cleanup(func() {
		_ = watcher.Stop()
		bus.DrainWatcher(watcher)
		cancel()
	})
	return watcher
}

// nextTaskUpdate is the watcher's next update, nil for the marker that it has delivered every key
// it found.
func nextTaskUpdate(t *testing.T, watcher jetstream.KeyWatcher) jetstream.KeyValueEntry {
	t.Helper()
	select {
	case entry, ok := <-watcher.Updates():
		require.True(t, ok, "the watch ended")
		return entry
	case <-time.After(10 * time.Second):
		t.Fatal("the watch delivered nothing within 10 s")
		return nil
	}
}

// requireTaskUpdate requires the watcher's next update to be op on the claim's key, holding want
// at revision for a put.
func requireTaskUpdate(t *testing.T, watcher jetstream.KeyWatcher, op jetstream.KeyValueOp, want []byte, revision uint64) {
	t.Helper()
	entry := nextTaskUpdate(t, watcher)
	require.NotNil(t, entry, "the watch caught up where it should deliver the claim's %s", op)
	require.Equal(t, taskKey, entry.Key())
	require.Equal(t, op, entry.Operation())
	if op == jetstream.KeyValuePut {
		require.Equal(t, revision, entry.Revision())
		require.Equal(t, want, entry.Value())
	}
}

// requireTaskUpdatesCaughtUp requires the watcher's next update to be its marker that it has
// delivered every key it found.
func requireTaskUpdatesCaughtUp(t *testing.T, watcher jetstream.KeyWatcher) {
	t.Helper()
	require.Nil(t, nextTaskUpdate(t, watcher), "the watch delivered more than the bucket held")
}

// requireSubscribeRefused waits up to 10 s for the server's permissions violation of a subscribe
// to subject among errs.
func requireSubscribeRefused(t *testing.T, errs <-chan error, subject string) {
	t.Helper()
	requireRefused(t, errs, "Subscription", subject)
}

// requirePublishRefused waits up to 10 s for the server's permissions violation of a publish to
// subject among errs.
func requirePublishRefused(t *testing.T, errs <-chan error, subject string) {
	t.Helper()
	requireRefused(t, errs, "Publish", subject)
}

// requireRefused waits up to 10 s for the server's permissions violation of call to subject among
// errs, call as the violation names it: `Publish` or `Subscription`.
func requireRefused(t *testing.T, errs <-chan error, call, subject string) {
	t.Helper()
	want := call + ` to "` + subject + `"`
	timeout := time.After(10 * time.Second)
	for {
		select {
		case err := <-errs:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), want) {
				return
			}
			t.Logf("another asynchronous error: %v", err)
		case <-timeout:
			t.Fatalf("the server reported no permissions violation naming %s", want)
		}
	}
}
