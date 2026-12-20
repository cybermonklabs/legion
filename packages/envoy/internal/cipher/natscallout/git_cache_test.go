//go:build unix

package natscallout

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/natsgrant"
)

// git-cache-refresher-test is a durable name no git-cache grant names, so a row that reaches it
// shows the grants hold no third durable beside the two the refresher reads
// (natsgrant.GitCacheDurableDispatch and natsgrant.GitCacheDurableCentral).
const gitCacheTest = "git-cache-refresher-test"

// Two GitHub push notification subjects, the main branch of two repositories, which stand in on the
// hub of these tests for the one filter subject notifications.github.> the deployment's refresher
// reads. Two keep the durable's filter in the plural FilterSubjects field, which nats.go sends on
// the create subject with no filter token (the subject GitCacheConsumers names), rather than in the
// single FilterSubject the server stores on its own.
const (
	gitCacheVerifyMain = "notifications.github.example-org.oss-verify.push.branch.main"
	gitCacheProofsMain = "notifications.github.example-org.example-proofs.push.branch.main"
)

// gitCacheFilters are the two filter subjects the Job creates each durable with, in a slice of
// their own at each call.
func gitCacheFilters() []string {
	return []string{gitCacheVerifyMain, gitCacheProofsMain}
}

// gitCacheServices is BROKER_NATS_SERVICES listing the refresher's entry and the Job's, each with
// the whole grant and no machine id, as config.ParseNATSServices reads them.
func gitCacheServices(t *testing.T) []config.NATSService {
	t.Helper()
	services, err := config.ParseNATSServices("git-cache/-/*="+gitCacheAccount+" git-cache-consumers/-/*="+gitCacheConsumersAccount, boot.Settings{})
	require.NoError(t, err)
	return services
}

// TestAGitCacheConsumersServiceMakesItsDurablesThroughTheHub: on a hub behind the auth service whose
// BROKER_NATS_SERVICES lists a git-cache and a git-cache-consumers entry, the connection of the Job
// that makes the git cache refresher's durables, presenting the platform token of the account its
// git-cache-consumers entry lists, with its inbox prefix set to natsgrant.GitCacheConsumersInbox, is
// admitted as git-cache-consumers/<account> (/connz). Through nats.go's jetstream it creates each of
// git-cache-refresher-dispatch and git-cache-refresher-central with CreateOrUpdateConsumer, their
// filter subjects and explicit acknowledgement, which nats.go sends on CONSUMER.CREATE.<stream>.<durable>
// with the filters in its body, and reads each durable's info. A create of git-cache-refresher-test,
// which the grant does not name, a pull of a durable and its delete are each refused by the server,
// by name. The control is the same hub with both entries left out of BROKER_NATS_SERVICES, which
// refuses the Job's connection service_not_listed.
//
// Run by hand, each of these fails a row: GitCacheConsumers() without one durable's create (that
// durable's create row, which names the refused publish), GitCacheConsumers() with
// git-cache-refresher-test's create (the row of that create, which names the answer the create
// drew), and GitCacheConsumers() with a durable's pull (the pull row, which names the answer the
// pull drew).
func TestAGitCacheConsumersServiceMakesItsDurablesThroughTheHub(t *testing.T) {
	t.Parallel()
	listed := gitCacheServices(t)

	t.Run("listed", func(t *testing.T) {
		hub := startJSReadHub(t, listed)
		job := hub.connectsAs(t, gitCacheConsumersAccount, natsgrant.GitCacheConsumersInbox, "git-cache-consumers/"+gitCacheConsumersAccount)

		for _, durable := range []string{natsgrant.GitCacheDurableDispatch, natsgrant.GitCacheDurableCentral} {
			created := makesDurable(t, job, durable, gitCacheFilters())
			require.Equal(t, jetstream.AckExplicitPolicy, created.Config.AckPolicy)
			t.Run("the durable's info: "+durable, func(t *testing.T) {
				_, info := readsDurable(t, job, durable)
				require.Equal(t, durable, info.Name)
				require.Equal(t, gitCacheFilters(), info.Config.FilterSubjects, "%s's filters", durable)
				require.Equal(t, jetstream.AckExplicitPolicy, info.Config.AckPolicy, "%s's acknowledgement policy", durable)
			})
		}

		t.Run("refused: the create of "+gitCacheTest, func(t *testing.T) {
			job.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+gitCacheTest, ossvFindCreate(gitCacheTest, gitCacheFilters()))
		})
		t.Run("refused: a pull of "+natsgrant.GitCacheDurableDispatch, func(t *testing.T) {
			job.refused(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+natsgrant.GitCacheDurableDispatch, []byte(noWaitPull))
		})
		t.Run("refused: the delete of "+natsgrant.GitCacheDurableDispatch, func(t *testing.T) {
			job.refused(t, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+natsgrant.GitCacheDurableDispatch, nil)
		})
	})

	t.Run("control: both entries left out of BROKER_NATS_SERVICES", func(t *testing.T) {
		startJSReadHub(t, nil).refusesUnlisted(t, gitCacheConsumersAccount, natsgrant.GitCacheConsumersInbox)
	})
}

// TestAGitCacheServiceReadsAndAcknowledgesItsDurablesThroughTheHub: on a hub behind the auth service
// whose BROKER_NATS_SERVICES lists a git-cache and a git-cache-consumers entry, the Job makes both
// durables with their filter subjects, as the deployment's apply does before the refreshers start,
// and the admin stores one message on a filter subject; the message the hub stored at its start, on
// jsreadSubject, is the one no filter admits. The git cache refresher's connection, presenting the
// platform token of the account its git-cache entry lists, with its inbox prefix set to
// natsgrant.GitCacheRefresherInbox, is admitted as git-cache/<account> (/connz). Through nats.go's
// jetstream it binds git-cache-refresher-dispatch with Consumer, which reads the consumer's info and
// not the stream's, which its grant does not hold; fetches the one message a filter admits;
// acknowledges it with a synchronous acknowledgement (DoubleAck); and the durable's info then shows
// no pending and no acknowledgement-pending message. It also reads git-cache-refresher-central's
// info, the second durable its grant names. A create of a durable, which its grant does not hold at
// all, a pull of the durable the hub's admin made (jsreadDurable), and a pull of
// git-cache-refresher-test are each refused by name. The control is the same hub with both entries
// left out of BROKER_NATS_SERVICES, which refuses the refresher's connection service_not_listed.
//
// Run by hand, each of these fails a row: GitCache() without one durable's acknowledgements (that
// durable's acknowledgement row, which names the refused publish of the message's reply subject),
// and GitCache() with one durable's info dropped (that durable's info row, which names the refused
// bind).
func TestAGitCacheServiceReadsAndAcknowledgesItsDurablesThroughTheHub(t *testing.T) {
	t.Parallel()
	listed := gitCacheServices(t)

	t.Run("listed", func(t *testing.T) {
		hub := startJSReadHub(t, listed)
		job := hub.connectsAs(t, gitCacheConsumersAccount, natsgrant.GitCacheConsumersInbox, "git-cache-consumers/"+gitCacheConsumersAccount)
		for _, durable := range []string{natsgrant.GitCacheDurableDispatch, natsgrant.GitCacheDurableCentral} {
			makesDurable(t, job, durable, gitCacheFilters())
		}
		_, err := hub.js.Publish(gitCacheVerifyMain, []byte("a push of oss-verify's main"))
		require.NoError(t, err)

		refresher := hub.connectsAs(t, gitCacheAccount, natsgrant.GitCacheRefresherInbox, "git-cache/"+gitCacheAccount)
		consumer, _ := readsDurable(t, refresher, natsgrant.GitCacheDurableDispatch)

		var fetched []jetstream.Msg
		refresher.answers(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+natsgrant.GitCacheDurableDispatch, func(ctx context.Context) error {
			batch, err := consumer.Fetch(1, jetstream.FetchContext(ctx))
			if err != nil {
				return err
			}
			for msg := range batch.Messages() {
				fetched = append(fetched, msg)
			}
			return batch.Error()
		})
		require.Len(t, fetched, 1, "the pull of %s", natsgrant.GitCacheDurableDispatch)
		msg := fetched[0]
		require.Equal(t, gitCacheVerifyMain, msg.Subject())
		require.Equal(t, "a push of oss-verify's main", string(msg.Data()))

		// A synchronous acknowledgement is a request the server answers once it has recorded the
		// acknowledgement, so the info read after it shows it.
		refresher.answers(t, msg.Reply(), msg.DoubleAck)
		_, info := readsDurable(t, refresher, natsgrant.GitCacheDurableDispatch)
		require.Zero(t, info.NumPending, "%s's pending messages after the acknowledgement", natsgrant.GitCacheDurableDispatch)
		require.Zero(t, info.NumAckPending, "%s's messages pending an acknowledgement after it", natsgrant.GitCacheDurableDispatch)

		t.Run("the refresher reads "+natsgrant.GitCacheDurableCentral+"'s info", func(t *testing.T) {
			_, info := readsDurable(t, refresher, natsgrant.GitCacheDurableCentral)
			require.Equal(t, natsgrant.GitCacheDurableCentral, info.Name)
		})
		t.Run("refused: a create of "+natsgrant.GitCacheDurableDispatch, func(t *testing.T) {
			refresher.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+natsgrant.GitCacheDurableDispatch, ossvFindCreate(natsgrant.GitCacheDurableDispatch, []string{"notifications.>"}))
		})
		t.Run("refused: a pull of a durable the admin made", func(t *testing.T) {
			refresher.refused(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+jsreadDurable, []byte(noWaitPull))
		})
		t.Run("refused: a pull of "+gitCacheTest, func(t *testing.T) {
			refresher.refused(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+gitCacheTest, []byte(noWaitPull))
		})
	})

	t.Run("control: both entries left out of BROKER_NATS_SERVICES", func(t *testing.T) {
		startJSReadHub(t, nil).refusesUnlisted(t, gitCacheAccount, natsgrant.GitCacheRefresherInbox)
	})
}
