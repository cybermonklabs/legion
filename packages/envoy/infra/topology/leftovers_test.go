//go:build unix

package topology_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	revisions       = "ENVOY_CI_REVISIONS"
	revisionsReader = "dispatch-ci-revisions"
)

// startLeftoverHub boots servers on which the command signs in with the topology grant alone. The second
// seed file is of a login with that grant as an earlier release gives it. An apply on them may make every store.
func startLeftoverHub(t *testing.T) (*commandHub, string) {
	t.Helper()
	t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	quoted := func(subjects []string) string {
		var list []string
		for _, subject := range subjects {
			list = append(list, fmt.Sprintf("%q", subject))
		}
		return strings.Join(list, ", ")
	}
	login := func(grant natsgrant.Permissions) (user, seedFile string) {
		seed, key := testnats.User(t)
		user = fmt.Sprintf("{ nkey: %q, permissions: { publish: [%s], subscribe: [%s] } }", key, quoted(grant.Publish), quoted(grant.Subscribe))
		return user, writeFile(t, t.TempDir(), "topology.seed", seed)
	}
	grant, earlier := natsgrant.Topology(), natsgrant.Topology()
	earlier.Publish = slices.DeleteFunc(earlier.Publish, func(subject string) bool {
		return strings.Contains(subject, revisions)
	})
	require.Len(t, earlier.Publish, len(grant.Publish)-3)
	user, seedFile := login(grant)
	earlierUser, earlierSeedFile := login(earlier)
	adminSeed, adminKey := testnats.User(t)
	config := fmt.Sprintf("authorization { users: [ { nkey: %q }, %s, %s ] }\n", adminKey, user, earlierUser)
	url := testnats.LargeFileStoreLimit.StartNamedCluster(t, "envoy-test", 3, config, adminSeed).Servers[0].URL()
	conn, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return &commandHub{url: url, adminConn: conn, admin: js, seedFile: seedFile}, earlierSeedFile
}

func (h *commandHub) addRevisions(t *testing.T, readers ...string) {
	t.Helper()
	_, err := h.admin.AddStream(&nats.StreamConfig{Name: revisions, Subjects: []string{"envoy.ci.revisions.>"}, Retention: nats.InterestPolicy, Discard: nats.DiscardNew, Storage: nats.FileStorage, Replicas: 3})
	require.NoError(t, err)
	testnats.AwaitStreamCopies(t, h.admin, revisions, 3)
	for _, reader := range readers {
		_, err = h.admin.AddConsumer(revisions, &nats.ConsumerConfig{Durable: reader, AckPolicy: nats.AckExplicitPolicy, Replicas: 3})
		require.NoError(t, err)
		testnats.AwaitConsumerCopies(t, h.admin, revisions, reader, 3)
	}
}

func (h *commandHub) waitOnRevisions(t *testing.T) {
	t.Helper()
	sub, err := h.adminConn.SubscribeSync(nats.NewInbox())
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, h.adminConn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+revisions+"."+revisionsReader, sub.Subject, []byte(`{"batch":1,"expires":3600000000000}`)))
	testwait.Until(t, revisionsReader+" to hold the request", func() (string, bool) {
		info, err := h.admin.ConsumerInfo(revisions, revisionsReader, nats.Context(testwait.Context(t)))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("num_waiting %d", info.NumWaiting), info.NumWaiting == 1
	})
}

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyDeletesTheLeftoverStreamOnlyIfItWasNeverUsed(t *testing.T) {
	const (
		stream = "stream " + revisions
		stays  = stream + " is a leftover and stays: "
	)
	h, earlierSeedFile := startLeftoverHub(t)
	require.Equal(t, setRun{stdout: madeUnder(0, rowsOn(topology.LogServers))}, h.run(t, "apply"))
	h.settle(t)
	watch := h.watchWrites(t)
	leaves := func(t *testing.T, lines ...string) {
		t.Helper()
		watch.take(t)
		for _, word := range []string{"check", "apply"} {
			require.Equal(t, setRun{stdout: lines}, h.run(t, word), word)
		}
		require.Empty(t, watch.take(t))
	}
	drop := func(t *testing.T) {
		t.Helper()
		require.NoError(t, h.admin.DeleteStream(revisions, nats.Context(testwait.Context(t))))
	}

	t.Run("used_in_the_past", func(t *testing.T) {
		h.addRevisions(t, revisionsReader)
		_, err := h.admin.Publish("envoy.ci.revisions.example", []byte("{}"), nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		require.NoError(t, h.admin.PurgeStream(revisions, nats.Context(testwait.Context(t))))
		leaves(t, stays+"messages were stored in it (last_seq 1)")
		drop(t)
	})
	t.Run("a_program_waits", func(t *testing.T) {
		h.addRevisions(t, revisionsReader)
		h.waitOnRevisions(t)
		leaves(t, stays+"a program waits on its reader "+revisionsReader+" (num_waiting 1)")
		drop(t)
	})
	t.Run("it_has_another_reader", func(t *testing.T) {
		h.addRevisions(t, "other")
		leaves(t, stays+"it has a reader besides "+revisionsReader+" (consumer_count 1)")
		drop(t)
	})
	t.Run("it_has_another_reader_beside_its_own", func(t *testing.T) {
		h.addRevisions(t, revisionsReader, "other")
		leaves(t, stays+"it has a reader besides "+revisionsReader+" (consumer_count 2)")
		drop(t)
	})
	t.Run("the_auth_service_is_of_an_earlier_release", func(t *testing.T) {
		h.addRevisions(t, revisionsReader)
		watch.take(t)
		earlier := *h
		earlier.seedFile = earlierSeedFile
		for _, word := range []string{"check", "apply"} {
			got := earlier.run(t, word)
			require.Equal(t, 0, got.code, "%s: %s", word, got.stderr)
			require.Empty(t, got.stdout)
			require.Len(t, lines(got.stderr), 1, got.stderr)
			require.Contains(t, got.stderr, "$JS.API.STREAM.INFO."+revisions)
		}
		require.Empty(t, watch.take(t))
		drop(t)
	})
	t.Run("never_used", func(t *testing.T) {
		h.addRevisions(t, revisionsReader)
		watch.take(t)
		require.Equal(t, setRun{}, h.run(t, "apply", "--stores", topology.MeasureStream))
		require.Equal(t, setRun{stdout: []string{stream + " is a leftover that was never used: apply deletes it"}}, h.run(t, "check"))
		require.Empty(t, watch.take(t))
		require.Equal(t, setRun{stdout: []string{"deleted " + stream + ": a leftover that was never used"}}, h.run(t, "apply"))
		require.Equal(t, []string{"$JS.API.STREAM.DELETE." + revisions}, watch.take(t))
		require.NotContains(t, h.streams(t), revisions)
		leaves(t)
	})
}
