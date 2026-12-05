//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// The OSS Verify find-index runner's two durables, as its grant names them
// (natsgrant.OSSVFindDurables), written out here so a change to that list fails these tests.
const (
	ossvFindBuilder = "ossv-find-builder"
	ossvFindTest    = "ossv-find-test"
)

// The filter subjects the Job gives the runner's durables on the hub of these tests: the pushes of
// every branch of one repository, and of the main branch of two others, each a GitHub notification
// subject.
const (
	ossvFindProofsBranches = "notifications.github.example-org.oss-verify-proofs-internal.push.branch.>"
	ossvFindVerifyMain     = "notifications.github.example-org.oss-verify.push.branch.main"
	ossvFindSemanticsMain  = "notifications.github.example-org.linux-process-semantics.push.branch.main"
)

// ossvFindFilters are the three filter subjects the Job creates each durable with, in a slice of
// their own at each call.
func ossvFindFilters() []string {
	return []string{ossvFindProofsBranches, ossvFindVerifyMain, ossvFindSemanticsMain}
}

// ossvFindOtherDurable is the durable consumer the admin gives the notification stream, as the
// listener and Dispatch give it theirs, which neither grant names; ossvFindOffFilter is the subject
// of a message the admin stores there that no filter of the runner's durables admits.
const (
	ossvFindOtherDurable = "example-durable"
	ossvFindOffFilter    = "notifications.slack.example.message"
)

// ossvFindServices is BROKER_NATS_SERVICES listing the runner's entry and the Job's, each with
// the whole grant and no machine id, as config.ParseNATSServices reads them.
func ossvFindServices(t *testing.T) []config.NATSService {
	t.Helper()
	services, err := config.ParseNATSServices("ossv-find/-/*=" + ossvFindAccount + " ossv-find-consumers/-/*=" + ossvFindConsumersAccount)
	require.NoError(t, err)
	return services
}

// ossvFindHub is a lone hub with JetStream behind the auth service, on which an admin static user
// made ENVOY_NOTIFICATIONS (subjects notifications.>, memory storage) and gave it one durable of
// its own (ossvFindOtherDurable), which neither grant names. js is the admin's JetStream context,
// through which a test stores the messages it reads. The auth service admits the services its
// settings list, reads every platform token without verifying it (readUnsignedToken), and counts
// its decisions in registry.
type ossvFindHub struct {
	server   *testnats.Server
	url      string
	js       nats.JetStreamContext
	registry *metrics.Registry
}

// startOSSVFindHub starts an ossvFindHub whose auth service admits services.
func startOSSVFindHub(t *testing.T, services []config.NATSService) ossvFindHub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	server, url := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	js, err := admin.JetStream()
	require.NoError(t, err)
	_, err = js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: ossvFindOtherDurable, AckPolicy: nats.AckExplicitPolicy})
	require.NoError(t, err)
	registry := metrics.New()
	settings := serviceSettings(t, url, keys)
	settings.Services = services
	startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken, Metrics: NewMetrics(registry)}, Decide)
	return ossvFindHub{server: server, url: url, js: js, registry: registry}
}

// connectsAs connects a service presenting the platform token of account, with its inbox prefix
// set to inbox, and requires the hub to have admitted it as name (/connz).
func (h ossvFindHub) connectsAs(t *testing.T, account, inbox, name string) *operatorConn {
	t.Helper()
	conn := connectService(t, h.url, hourLong(account), inbox)
	cid, err := conn.GetClientID()
	require.NoError(t, err)
	require.Equal(t, name, authorizedUser(t, h.server, cid))
	return conn
}

// refusesUnlisted requires the hub to refuse a connection presenting the platform token of
// account, with its inbox prefix set to inbox, and its auth service to count that refusal
// service_not_listed.
func (h ossvFindHub) refusesUnlisted(t *testing.T, account, inbox string) {
	t.Helper()
	option, _ := natscred.Service(hourLong(account))
	nc, err := nats.Connect(h.url, option, nats.CustomInboxPrefix(inbox), nats.NoReconnect(), nats.Timeout(5*time.Second))
	if err == nil {
		nc.Close()
	}
	require.ErrorIs(t, err, nats.ErrAuthorization, "the hub admitted %s with no entry of its kind listed", account)
	testwait.Eventually(t, account+"'s refusal counted "+labelServiceNotListed, func() bool {
		return refusedFor(t, h.registry, labelServiceNotListed) == 1
	})
}

// noWaitPull is the body of a pull of one message that the server answers at once, with a message
// or with its no-messages status, rather than holding the pull open until a message comes: so a
// pull a grant admits draws an answer, and its row fails by name (outcome) rather than at the
// binary's deadline.
const noWaitPull = `{"batch":1,"no_wait":true}`

// answers runs call, a JetStream call whose request conn publishes on subject, with a context of
// its own, and fails the test, naming subject, when call returns an error or the server refuses
// that publish first. The server drops a publish it refuses and answers nothing (nats-server's
// processInboundClientMsg), so a refused call would wait for its context alone and fail only at
// the binary's deadline; on the refusal the context is cancelled and the test fails at once,
// naming the server's errors.
func answers(t *testing.T, conn *operatorConn, subject string, call func(context.Context) error) {
	t.Helper()
	refusal := `Permissions Violation for Publish to "` + subject + `"`
	before := conn.errs.count(refusal)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- call(ctx) }()
	err := testwait.Until(t, subject+" answered or refused", func() (error, bool) {
		select {
		case err := <-done:
			return err, true
		default:
		}
		if conn.errs.count(refusal) > before {
			return fmt.Errorf("the server refused the publish: %s", conn.errs), true
		}
		return nil, false
	})
	require.NoError(t, err, "%s", subject)
}

// makesDurable creates or updates durable on the notification stream through js, conn's
// JetStream, as a pull consumer with explicit acknowledgement and filters, and returns its info as
// the create answered it.
func makesDurable(t *testing.T, conn *operatorConn, js jetstream.JetStream, durable string, filters []string) *jetstream.ConsumerInfo {
	t.Helper()
	var consumer jetstream.Consumer
	answers(t, conn, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+durable, func(ctx context.Context) (err error) {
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

// readsDurable binds durable through js, conn's JetStream, with Consumer, which reads the
// consumer's info and not the stream's, and returns the consumer and its info as that read
// answered it.
func readsDurable(t *testing.T, conn *operatorConn, js jetstream.JetStream, durable string) (jetstream.Consumer, *jetstream.ConsumerInfo) {
	t.Helper()
	var consumer jetstream.Consumer
	answers(t, conn, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+durable, func(ctx context.Context) (err error) {
		consumer, err = js.Consumer(ctx, bus.Stream, durable)
		return err
	})
	return consumer, consumer.CachedInfo()
}

// TestAnOSSVFindConsumersServiceMakesItsDurablesThroughTheHub: on a hub behind the auth service
// whose BROKER_NATS_SERVICES lists an ossv-find and an ossv-find-consumers entry, the connection
// of the Job that makes the OSS Verify find-index runner's durables, presenting the platform token
// of the account its ossv-find-consumers entry lists, with its inbox prefix set to
// natsgrant.OSSVFindConsumersInbox, is admitted as ossv-find-consumers/<account> (/connz). Through
// nats.go's jetstream it creates each durable, ossv-find-builder and ossv-find-test, with
// CreateOrUpdateConsumer, three filter subjects and explicit acknowledgement, which nats.go sends
// on CONSUMER.CREATE.<stream>.<durable> with the filters in its body; it updates ossv-find-test
// again with a changed filter list, which keeps the consumer the create made; and it reads each
// durable's info with the filters it set. A pull of ossv-find-builder and its delete are each
// refused by the server, by name. The control is the same hub with both entries left out of
// BROKER_NATS_SERVICES, which refuses the Job's connection service_not_listed.
//
// Run by hand, each of these fails a row: OSSVFindConsumers() without ossv-find-test's info (the
// info row, which names the refused publish), and OSSVFindConsumers() with ossv-find-builder's
// pull (the pull row, which names the answer the pull drew).
func TestAnOSSVFindConsumersServiceMakesItsDurablesThroughTheHub(t *testing.T) {
	t.Parallel()
	listed := ossvFindServices(t)

	t.Run("listed", func(t *testing.T) {
		hub := startOSSVFindHub(t, listed)
		job := hub.connectsAs(t, ossvFindConsumersAccount, natsgrant.OSSVFindConsumersInbox, "ossv-find-consumers/"+ossvFindConsumersAccount)
		js, err := jetstream.New(job.Conn)
		require.NoError(t, err)

		created := map[string]time.Time{}
		for _, durable := range []string{ossvFindBuilder, ossvFindTest} {
			t.Run("the create of "+durable, func(t *testing.T) {
				info := makesDurable(t, job, js, durable, ossvFindFilters())
				require.Equal(t, jetstream.AckExplicitPolicy, info.Config.AckPolicy)
				created[durable] = info.Created
			})
		}
		updated := []string{ossvFindVerifyMain, ossvFindSemanticsMain}
		t.Run("the update of "+ossvFindTest+" with a changed filter list", func(t *testing.T) {
			info := makesDurable(t, job, js, ossvFindTest, updated)
			require.Equal(t, created[ossvFindTest], info.Created, "the update made another consumer than the one the create made")
		})
		t.Run("each durable's info", func(t *testing.T) {
			for durable, filters := range map[string][]string{ossvFindBuilder: ossvFindFilters(), ossvFindTest: updated} {
				_, info := readsDurable(t, job, js, durable)
				require.Equal(t, durable, info.Name)
				require.Equal(t, filters, info.Config.FilterSubjects, "%s's filters", durable)
				require.Equal(t, jetstream.AckExplicitPolicy, info.Config.AckPolicy, "%s's acknowledgement policy", durable)
			}
		})

		t.Run("refused: a pull of "+ossvFindBuilder, func(t *testing.T) {
			job.refused(t, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ossv-find-builder", []byte(noWaitPull))
		})
		t.Run("refused: the delete of "+ossvFindBuilder, func(t *testing.T) {
			job.refused(t, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.ossv-find-builder", nil)
		})
	})

	t.Run("control: both entries left out of BROKER_NATS_SERVICES", func(t *testing.T) {
		startOSSVFindHub(t, nil).refusesUnlisted(t, ossvFindConsumersAccount, natsgrant.OSSVFindConsumersInbox)
	})
}

// TestAnOSSVFindServiceReadsAndAcknowledgesItsDurableThroughTheHub: on a hub behind the auth
// service whose BROKER_NATS_SERVICES lists an ossv-find and an ossv-find-consumers entry, the Job
// makes ossv-find-builder with its three filter subjects, as the deployment's apply does before
// the runner starts, and the admin stores one message on a filter subject and one on a subject no
// filter admits. The OSS Verify find-index runner's connection, presenting the platform token of
// the account its ossv-find entry lists, with its inbox prefix set to natsgrant.OSSVFindInbox, is
// admitted as ossv-find/<account> (/connz). Through nats.go's jetstream it binds ossv-find-builder
// with Consumer, which reads the consumer's info and not the stream's, which its grant does not
// hold; fetches the one message a filter admits; acknowledges it with a synchronous
// acknowledgement (DoubleAck), which the server answers once it has recorded it; and the durable's
// info then shows no pending and no acknowledgement-pending message. A create of ossv-find-builder
// that would widen its filters to notifications.> is refused by the server, by name, and the
// durable keeps the Job's filters; a pull of a durable the admin made, which the grant does not
// name, is refused by name too. The control is the same hub with both entries left out of
// BROKER_NATS_SERVICES, which refuses the runner's connection service_not_listed.
//
// Run by hand, each of these fails a row: OSSVFind() without ossv-find-builder's acknowledgements
// (the acknowledgement, which names the refused publish of the message's reply subject), and
// OSSVFind() with ossv-find-builder's create (the create row, which names the answer: the server
// took the create and widened the durable's filters to notifications.>).
func TestAnOSSVFindServiceReadsAndAcknowledgesItsDurableThroughTheHub(t *testing.T) {
	t.Parallel()
	listed := ossvFindServices(t)

	t.Run("listed", func(t *testing.T) {
		hub := startOSSVFindHub(t, listed)
		job := hub.connectsAs(t, ossvFindConsumersAccount, natsgrant.OSSVFindConsumersInbox, "ossv-find-consumers/"+ossvFindConsumersAccount)
		jobJS, err := jetstream.New(job.Conn)
		require.NoError(t, err)
		makesDurable(t, job, jobJS, ossvFindBuilder, ossvFindFilters())
		_, err = hub.js.Publish(ossvFindVerifyMain, []byte("a push of oss-verify's main"))
		require.NoError(t, err)
		_, err = hub.js.Publish(ossvFindOffFilter, []byte("no filter of the runner's admits this"))
		require.NoError(t, err)

		runner := hub.connectsAs(t, ossvFindAccount, natsgrant.OSSVFindInbox, "ossv-find/"+ossvFindAccount)
		js, err := jetstream.New(runner.Conn)
		require.NoError(t, err)
		consumer, _ := readsDurable(t, runner, js, ossvFindBuilder)

		var fetched []jetstream.Msg
		answers(t, runner, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+ossvFindBuilder, func(ctx context.Context) error {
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
		answers(t, runner, msg.Reply(), msg.DoubleAck)
		_, info := readsDurable(t, runner, js, ossvFindBuilder)
		require.Zero(t, info.NumPending, "%s's pending messages after the acknowledgement", ossvFindBuilder)
		require.Zero(t, info.NumAckPending, "%s's messages pending an acknowledgement after it", ossvFindBuilder)

		t.Run("refused: a create of "+ossvFindBuilder+" that widens its filters", func(t *testing.T) {
			runner.refused(t, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ossv-find-builder", map[string]any{
				"stream_name": bus.Stream,
				"config":      map[string]any{"durable_name": ossvFindBuilder, "filter_subjects": []string{"notifications.>"}, "ack_policy": "explicit"},
			})
			_, info := readsDurable(t, runner, js, ossvFindBuilder)
			require.Equal(t, ossvFindFilters(), info.Config.FilterSubjects, "%s's filters after the refused create", ossvFindBuilder)
		})
		t.Run("refused: a pull of a durable the admin made", func(t *testing.T) {
			runner.refused(t, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.example-durable", []byte(noWaitPull))
		})
	})

	t.Run("control: both entries left out of BROKER_NATS_SERVICES", func(t *testing.T) {
		startOSSVFindHub(t, nil).refusesUnlisted(t, ossvFindAccount, natsgrant.OSSVFindInbox)
	})
}
