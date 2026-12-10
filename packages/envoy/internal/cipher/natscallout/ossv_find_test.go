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

// The OSS Verify find-index runner's one durable, as its grant names it
// (natsgrant.OSSVFindDurable), written out here so a change to it fails these tests, and
// ossv-find-test, a durable an earlier contract named beside it, which neither grant names, so a
// row that reaches it shows the grants hold no second durable.
const (
	ossvFindBuilder = "ossv-find-builder"
	ossvFindTest    = "ossv-find-test"
)

// The filter subjects the Job gives the runner's durable on the hub of these tests: the pushes of
// every branch of one repository, and of the main branch of two others, each a GitHub notification
// subject.
const (
	ossvFindProofsBranches = "notifications.github.example-org.oss-verify-proofs-internal.push.branch.>"
	ossvFindVerifyMain     = "notifications.github.example-org.oss-verify.push.branch.main"
	ossvFindSemanticsMain  = "notifications.github.example-org.linux-process-semantics.push.branch.main"
)

// ossvFindFilters are the three filter subjects the Job creates the durable with, in a slice of
// their own at each call.
func ossvFindFilters() []string {
	return []string{ossvFindProofsBranches, ossvFindVerifyMain, ossvFindSemanticsMain}
}

// ossvFindServices is BROKER_NATS_SERVICES listing the runner's entry and the Job's, each with
// the whole grant and no machine id, as config.ParseNATSServices reads them.
func ossvFindServices(t *testing.T) []config.NATSService {
	t.Helper()
	services, err := config.ParseNATSServices("ossv-find/-/*="+ossvFindAccount+" ossv-find-consumers/-/*="+ossvFindConsumersAccount, boot.Settings{})
	require.NoError(t, err)
	return services
}

// noWaitPull is the body of a pull of one message that the server answers at once, with a message
// or with its no-messages status, rather than holding the pull open until a message comes: so a
// pull a grant admits draws an answer, and its row fails by name (outcome) rather than at the
// binary's deadline.
const noWaitPull = `{"batch":1,"no_wait":true}`

// ossvFindCreate is the body of a create of durable on the notification stream, as a pull consumer
// with explicit acknowledgement and filters, which a row whose create the server must refuse sends.
func ossvFindCreate(durable string, filters []string) map[string]any {
	return map[string]any{
		"stream_name": bus.Stream,
		"config":      map[string]any{"durable_name": durable, "filter_subjects": filters, "ack_policy": "explicit"},
	}
}

// makesDurable creates or updates durable on the notification stream through conn's own
// JetStream, as a pull consumer with explicit acknowledgement and filters, and returns its info as
// the create answered it.
func makesDurable(t *testing.T, conn *operatorConn, durable string, filters []string) *jetstream.ConsumerInfo {
	t.Helper()
	js, err := jetstream.New(conn.Conn)
	require.NoError(t, err)
	var consumer jetstream.Consumer
	conn.answers(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+durable, func(ctx context.Context) (err error) {
		consumer, err = js.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
			Durable:        durable,
			FilterSubjects: filters,
			AckPolicy:      jetstream.AckExplicitPolicy,
		})
		return err
	})
	info := consumer.CachedInfo()
	require.Equal(t, filters, info.Config.FilterSubjects, "the filters %s's create answered", durable)
	return info
}

// readsDurable binds durable through conn's own JetStream with Consumer, which reads the
// consumer's info and not the stream's, and returns the consumer and its info as that read
// answered it.
func readsDurable(t *testing.T, conn *operatorConn, durable string) (jetstream.Consumer, *jetstream.ConsumerInfo) {
	t.Helper()
	js, err := jetstream.New(conn.Conn)
	require.NoError(t, err)
	var consumer jetstream.Consumer
	conn.answers(t, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+durable, func(ctx context.Context) (err error) {
		consumer, err = js.Consumer(ctx, bus.Stream, durable)
		return err
	})
	return consumer, consumer.CachedInfo()
}

// TestAnOSSVFindConsumersServiceMakesItsDurableThroughTheHub: on a hub behind the auth service
// whose BROKER_NATS_SERVICES lists an ossv-find and an ossv-find-consumers entry, the connection
// of the Job that makes the OSS Verify find-index runner's durable, presenting the platform token
// of the account its ossv-find-consumers entry lists, with its inbox prefix set to
// natsgrant.OSSVFindConsumersInbox, is admitted as ossv-find-consumers/<account> (/connz). Through
// nats.go's jetstream it creates ossv-find-builder with CreateOrUpdateConsumer, three filter
// subjects and explicit acknowledgement, which nats.go sends on CONSUMER.CREATE.<stream>.<durable>
// with the filters in its body; it updates the durable again with a changed filter list, which
// keeps the consumer the create made; and it reads the durable's info with the filters it set. A
// create of ossv-find-test, which the grant does not name, a pull of ossv-find-builder and its
// delete are each refused by the server, by name. The control is the same hub with both entries
// left out of BROKER_NATS_SERVICES, which refuses the Job's connection service_not_listed.
//
// Run by hand, each of these fails a row: OSSVFindConsumers() without ossv-find-builder's info (the
// info row, which names the refused publish), OSSVFindConsumers() with ossv-find-test's create (the
// row of that create, which names the answer the create drew), and OSSVFindConsumers() with
// ossv-find-builder's pull (the pull row, which names the answer the pull drew).
func TestAnOSSVFindConsumersServiceMakesItsDurableThroughTheHub(t *testing.T) {
	t.Parallel()
	listed := ossvFindServices(t)

	t.Run("listed", func(t *testing.T) {
		hub := startJSReadHub(t, listed)
		job := hub.connectsAs(t, ossvFindConsumersAccount, natsgrant.OSSVFindConsumersInbox, "ossv-find-consumers/"+ossvFindConsumersAccount)

		created := makesDurable(t, job, ossvFindBuilder, ossvFindFilters())
		require.Equal(t, jetstream.AckExplicitPolicy, created.Config.AckPolicy)
		updated := []string{ossvFindVerifyMain, ossvFindSemanticsMain}
		t.Run("the update of "+ossvFindBuilder+" with a changed filter list", func(t *testing.T) {
			info := makesDurable(t, job, ossvFindBuilder, updated)
			require.Equal(t, created.Created, info.Created, "the update made another consumer than the one the create made")
		})
		t.Run("the durable's info", func(t *testing.T) {
			_, info := readsDurable(t, job, ossvFindBuilder)
			require.Equal(t, ossvFindBuilder, info.Name)
			require.Equal(t, updated, info.Config.FilterSubjects, "%s's filters", ossvFindBuilder)
			require.Equal(t, jetstream.AckExplicitPolicy, info.Config.AckPolicy, "%s's acknowledgement policy", ossvFindBuilder)
		})

		t.Run("refused: the create of "+ossvFindTest, func(t *testing.T) {
			job.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+ossvFindTest, ossvFindCreate(ossvFindTest, ossvFindFilters()))
		})
		t.Run("refused: a pull of "+ossvFindBuilder, func(t *testing.T) {
			job.refused(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+ossvFindBuilder, []byte(noWaitPull))
		})
		t.Run("refused: the delete of "+ossvFindBuilder, func(t *testing.T) {
			job.refused(t, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+ossvFindBuilder, nil)
		})
	})

	t.Run("control: both entries left out of BROKER_NATS_SERVICES", func(t *testing.T) {
		startJSReadHub(t, nil).refusesUnlisted(t, ossvFindConsumersAccount, natsgrant.OSSVFindConsumersInbox)
	})
}

// TestAnOSSVFindServiceReadsAndAcknowledgesItsDurableThroughTheHub: on a hub behind the auth
// service whose BROKER_NATS_SERVICES lists an ossv-find and an ossv-find-consumers entry, the Job
// makes ossv-find-builder with its three filter subjects, as the deployment's apply does before
// the runner starts, and the admin stores one message on a filter subject; the message the hub
// stored at its start, on jsreadSubject, is the one no filter admits. The OSS Verify find-index
// runner's connection, presenting the platform token of the account its ossv-find entry lists,
// with its inbox prefix set to natsgrant.OSSVFindInbox, is admitted as ossv-find/<account>
// (/connz). Through nats.go's jetstream it binds ossv-find-builder with Consumer, which reads the
// consumer's info and not the stream's, which its grant does not hold; fetches the one message a
// filter admits; acknowledges it with a synchronous acknowledgement (DoubleAck), which the server
// answers once it has recorded it; and the durable's info then shows no pending and no
// acknowledgement-pending message. A create of ossv-find-builder that would widen its filters to
// notifications.> is refused by the server, by name, and the durable keeps the Job's filters; a
// pull of the durable the hub's admin made (jsreadDurable), and a pull of ossv-find-test, neither
// of which the grant names, are refused by name too. The control is the same hub with both entries
// left out of BROKER_NATS_SERVICES, which refuses the runner's connection service_not_listed.
//
// Run by hand, each of these fails a row: OSSVFind() without ossv-find-builder's acknowledgements
// (the acknowledgement, which names the refused publish of the message's reply subject), and
// OSSVFind() with ossv-find-builder's create (the create row, which names the answer: the server
// took the create and widened the durable's filters to notifications.>).
func TestAnOSSVFindServiceReadsAndAcknowledgesItsDurableThroughTheHub(t *testing.T) {
	t.Parallel()
	listed := ossvFindServices(t)

	t.Run("listed", func(t *testing.T) {
		hub := startJSReadHub(t, listed)
		job := hub.connectsAs(t, ossvFindConsumersAccount, natsgrant.OSSVFindConsumersInbox, "ossv-find-consumers/"+ossvFindConsumersAccount)
		makesDurable(t, job, ossvFindBuilder, ossvFindFilters())
		_, err := hub.js.Publish(ossvFindVerifyMain, []byte("a push of oss-verify's main"))
		require.NoError(t, err)

		runner := hub.connectsAs(t, ossvFindAccount, natsgrant.OSSVFindInbox, "ossv-find/"+ossvFindAccount)
		consumer, _ := readsDurable(t, runner, ossvFindBuilder)

		var fetched []jetstream.Msg
		runner.answers(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+ossvFindBuilder, func(ctx context.Context) error {
			batch, err := consumer.Fetch(1, jetstream.FetchContext(ctx))
			if err != nil {
				return err
			}
			for msg := range batch.Messages() {
				fetched = append(fetched, msg)
			}
			return batch.Error()
		})
		require.Len(t, fetched, 1, "the pull of %s", ossvFindBuilder)
		msg := fetched[0]
		require.Equal(t, ossvFindVerifyMain, msg.Subject())
		require.Equal(t, "a push of oss-verify's main", string(msg.Data()))

		// A synchronous acknowledgement is a request the server answers once it has recorded the
		// acknowledgement, so the info read after it shows it.
		runner.answers(t, msg.Reply(), msg.DoubleAck)
		_, info := readsDurable(t, runner, ossvFindBuilder)
		require.Zero(t, info.NumPending, "%s's pending messages after the acknowledgement", ossvFindBuilder)
		require.Zero(t, info.NumAckPending, "%s's messages pending an acknowledgement after it", ossvFindBuilder)

		t.Run("refused: a create of "+ossvFindBuilder+" that widens its filters", func(t *testing.T) {
			runner.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+ossvFindBuilder, ossvFindCreate(ossvFindBuilder, []string{"notifications.>"}))
			_, info := readsDurable(t, runner, ossvFindBuilder)
			require.Equal(t, ossvFindFilters(), info.Config.FilterSubjects, "%s's filters after the refused create", ossvFindBuilder)
		})
		t.Run("refused: a pull of a durable the admin made", func(t *testing.T) {
			runner.refused(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+jsreadDurable, []byte(noWaitPull))
		})
		t.Run("refused: a pull of "+ossvFindTest, func(t *testing.T) {
			runner.refused(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+ossvFindTest, []byte(noWaitPull))
		})
	})

	t.Run("control: both entries left out of BROKER_NATS_SERVICES", func(t *testing.T) {
		startJSReadHub(t, nil).refusesUnlisted(t, ossvFindAccount, natsgrant.OSSVFindInbox)
	})
}
