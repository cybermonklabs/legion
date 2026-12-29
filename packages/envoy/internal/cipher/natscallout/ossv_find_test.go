//go:build unix

package natscallout

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const (
	ossvFindBuilder = "ossv-find-builder"
	ossvFindTest    = "ossv-find-test"
)

const (
	ossvFindProofsBranches = "notifications.github.example-org.example-proofs.push.branch.>"
	ossvFindVerifyMain     = "notifications.github.example-org.oss-verify.push.branch.main"
	ossvFindSemanticsMain  = "notifications.github.example-org.linux-process-semantics.push.branch.main"
)

func ossvFindFilters() []string {
	return []string{ossvFindProofsBranches, ossvFindVerifyMain, ossvFindSemanticsMain}
}

func ossvFindServices(t *testing.T) []config.NATSService {
	t.Helper()
	services, err := config.ParseNATSServices("ossv-find/-/*="+ossvFindAccount+" ossv-find-consumers/-/*="+ossvFindConsumersAccount, boot.Settings{})
	require.NoError(t, err)
	return services
}

const noWaitPull = `{"batch":1,"no_wait":true}`

func ossvFindCreate(durable string, filters []string) map[string]any {
	return map[string]any{
		"stream_name": bus.Stream,
		"config":      map[string]any{"durable_name": durable, "filter_subjects": filters, "ack_policy": "explicit"},
	}
}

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
