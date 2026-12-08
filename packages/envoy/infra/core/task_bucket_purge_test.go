package core_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/legiontasks"
)

func TestTheDaemonUserPurgesAKeyOfTheTaskBucket(t *testing.T) {
	t.Parallel()
	daemonSeed, daemonKey := testnats.User(t)
	adminSeed, adminKey := testnats.User(t)
	grant := core.DaemonPermissions()
	adminRules := core.Rules{Allow: []string{">"}}
	config, err := (core.Authorization{Users: []core.User{
		{Name: "example-admin", NKey: adminKey, Publish: &adminRules, Subscribe: &adminRules, HasSeed: true},
		{Name: "example-daemon", NKey: daemonKey, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
	}}).Render(nil)
	require.NoError(t, err)
	_, url := testnats.StartConfig(t, config, []string{"-js"}, false)
	admin, _, _ := connectGranted(t, url, adminSeed, time.Second)
	adminJS, err := jetstream.New(admin)
	require.NoError(t, err)
	_, err = adminJS.CreateKeyValue(taskContext(t), taskBucketConfig)
	require.NoError(t, err)
	adminStream, err := adminJS.Stream(taskContext(t), legiontasks.Stream)
	require.NoError(t, err)

	daemon, _, failures := connectGranted(t, url, daemonSeed, time.Second)
	js, err := jetstream.New(daemon)
	require.NoError(t, err)
	const subject = "$KV." + legiontasks.Bucket + "." + taskKey
	data, err := (legiontasks.Value{Task: 1}).Encode()
	require.NoError(t, err)
	if _, err := js.Publish(taskContext(t), subject, data); err != nil {
		select {
		case refusal := <-failures:
			t.Fatalf("the daemon user could not write %s: %v", subject, refusal)
		default:
			t.Fatalf("the daemon user could not write %s: %v", subject, err)
		}
	}
	kv, err := js.KeyValue(taskContext(t), legiontasks.Bucket)
	require.NoError(t, err)
	const other = "legion-elsewhere-infra-2-tester"
	_, err = kv.Put(taskContext(t), other, data)
	require.NoError(t, err)
	require.NoError(t, kv.Delete(taskContext(t), taskKey))
	before, err := adminStream.Info(taskContext(t), jetstream.WithSubjectFilter(">"))
	require.NoError(t, err)
	require.EqualValues(t, 1, before.State.Subjects[subject], "the delete must leave a marker before the purge")
	stream, err := js.Stream(taskContext(t), legiontasks.Stream)
	require.NoError(t, err)
	require.NoError(t, stream.Purge(taskContext(t), jetstream.WithPurgeSubject(subject), jetstream.WithPurgeSequence(before.State.LastSeq+1)))
	after, err := adminStream.Info(taskContext(t), jetstream.WithSubjectFilter(">"))
	require.NoError(t, err)
	require.NotContains(t, after.State.Subjects, subject)
	require.EqualValues(t, 1, after.State.Subjects["$KV."+legiontasks.Bucket+"."+other], "purge must leave the other key")
}
