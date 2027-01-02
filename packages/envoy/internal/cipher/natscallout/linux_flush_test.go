//go:build unix

package natscallout

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/natsgrant"
)

const linuxFlushTest = "linux-podless-flush-test"

// linuxFlushFilters are the filters of the flush's durable: the pushes to main of the five repositories
// whose boards it flushes, and the push of the tag that holds its signing registry.
func linuxFlushFilters() []string {
	return []string{
		"notifications.github.theorem-labs.linux-exp-peek-baseline.push.branch.main",
		"notifications.github.theorem-labs.linux-exp-t-fpchxf.push.branch.main",
		"notifications.github.theorem-labs.linux-exp-vlx-x86-01.push.branch.main",
		"notifications.github.theorem-labs.machcsl-riscv-minconfig-manual.push.branch.main",
		"notifications.github.theorem-labs.machcsl-riscv.push.branch.main",
		"notifications.github.theorem-labs.machcsl-linux-task.push.tag.linux-grade",
	}
}

// linuxFlushConfig is the configuration that the Job gives the flush's durable.
func linuxFlushConfig(filters []string) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:        natsgrant.LinuxFlushDurable,
		FilterSubjects: filters,
		DeliverPolicy:  jetstream.DeliverNewPolicy,
		AckPolicy:      jetstream.AckExplicitPolicy,
		AckWait:        240 * time.Second,
		MaxDeliver:     -1,
		ReplayPolicy:   jetstream.ReplayInstantPolicy,
		MaxAckPending:  -1,
	}
}

func linuxFlushServices(t *testing.T) []config.NATSService {
	t.Helper()
	services, err := config.ParseNATSServices("linux-flush/-/*="+linuxFlushAccount+" linux-flush-consumers/-/*="+linuxFlushConsumersAccount, boot.Settings{})
	require.NoError(t, err)
	return services
}

func makesLinuxFlushDurable(t *testing.T, conn *operatorConn, filters []string) *jetstream.ConsumerInfo {
	t.Helper()
	js, err := jetstream.New(conn.Conn)
	require.NoError(t, err)
	var consumer jetstream.Consumer
	conn.answers(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+natsgrant.LinuxFlushDurable, func(ctx context.Context) (err error) {
		consumer, err = js.CreateOrUpdateConsumer(ctx, bus.Stream, linuxFlushConfig(filters))
		return err
	})
	info := consumer.CachedInfo()
	require.Equal(t, filters, info.Config.FilterSubjects, "the filters %s's create answered", natsgrant.LinuxFlushDurable)
	return info
}

func TestALinuxFlushConsumersServiceMakesItsDurableThroughTheHub(t *testing.T) {
	t.Parallel()
	listed := linuxFlushServices(t)

	t.Run("listed", func(t *testing.T) {
		hub := startJSReadHub(t, listed)
		job := hub.connectsAs(t, linuxFlushConsumersAccount, natsgrant.LinuxFlushConsumersInbox, "linux-flush-consumers/"+linuxFlushConsumersAccount)

		created := makesLinuxFlushDurable(t, job, linuxFlushFilters())
		t.Run("the durable's configuration", func(t *testing.T) {
			_, info := readsDurable(t, job, natsgrant.LinuxFlushDurable)
			require.Equal(t, natsgrant.LinuxFlushDurable, info.Name)
			require.Equal(t, linuxFlushFilters(), info.Config.FilterSubjects)
			require.Equal(t, jetstream.DeliverNewPolicy, info.Config.DeliverPolicy)
			require.Equal(t, jetstream.AckExplicitPolicy, info.Config.AckPolicy)
			require.Equal(t, 240*time.Second, info.Config.AckWait)
			require.Equal(t, -1, info.Config.MaxDeliver)
			require.Equal(t, jetstream.ReplayInstantPolicy, info.Config.ReplayPolicy)
			require.Equal(t, -1, info.Config.MaxAckPending, "the flush's durable holds no limit of messages pending an acknowledgement")
			require.Zero(t, info.Config.InactiveThreshold, "the flush pulls every five minutes, so its durable never ends for want of a reader")
		})
		t.Run("the update of "+natsgrant.LinuxFlushDurable+" with a changed filter list", func(t *testing.T) {
			info := makesLinuxFlushDurable(t, job, linuxFlushFilters()[1:])
			require.Equal(t, created.Created, info.Created, "the update made another consumer than the one the create made")
		})

		t.Run("refused: the create of "+linuxFlushTest, func(t *testing.T) {
			job.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+linuxFlushTest, ossvFindCreate(linuxFlushTest, linuxFlushFilters()))
		})
		t.Run("refused: a pull of "+natsgrant.LinuxFlushDurable, func(t *testing.T) {
			job.refused(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+natsgrant.LinuxFlushDurable, []byte(noWaitPull))
		})
		t.Run("refused: the delete of "+natsgrant.LinuxFlushDurable, func(t *testing.T) {
			job.refused(t, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+natsgrant.LinuxFlushDurable, nil)
		})
		t.Run("refused: the stream's info", func(t *testing.T) {
			job.refused(t, "$JS.API.STREAM.INFO."+bus.Stream, nil)
		})
	})

	t.Run("control: both entries left out of BROKER_NATS_SERVICES", func(t *testing.T) {
		startJSReadHub(t, nil).refusesUnlisted(t, linuxFlushConsumersAccount, natsgrant.LinuxFlushConsumersInbox)
	})
}

func TestALinuxFlushServiceReadsTheStreamAndAcknowledgesItsDurableThroughTheHub(t *testing.T) {
	t.Parallel()
	listed := linuxFlushServices(t)

	t.Run("listed", func(t *testing.T) {
		hub := startJSReadHub(t, listed)
		job := hub.connectsAs(t, linuxFlushConsumersAccount, natsgrant.LinuxFlushConsumersInbox, "linux-flush-consumers/"+linuxFlushConsumersAccount)
		makesLinuxFlushDurable(t, job, linuxFlushFilters())
		// The six subjects the flush must read, written out apart from linuxFlushFilters, so a filter
		// left out of that list fails the pull below.
		reads := []string{
			"notifications.github.theorem-labs.linux-exp-peek-baseline.push.branch.main",
			"notifications.github.theorem-labs.linux-exp-t-fpchxf.push.branch.main",
			"notifications.github.theorem-labs.linux-exp-vlx-x86-01.push.branch.main",
			"notifications.github.theorem-labs.machcsl-riscv-minconfig-manual.push.branch.main",
			"notifications.github.theorem-labs.machcsl-riscv.push.branch.main",
			"notifications.github.theorem-labs.machcsl-linux-task.push.tag.linux-grade",
		}
		_, err := hub.js.Publish("notifications.github.theorem-labs.other-repository.push.branch.main", []byte("a push the durable does not filter"))
		require.NoError(t, err)
		for _, subject := range reads {
			_, err := hub.js.Publish(subject, []byte("a push the flush reads"))
			require.NoError(t, err)
		}

		flush := hub.connectsAs(t, linuxFlushAccount, natsgrant.LinuxFlushInbox, "linux-flush/"+linuxFlushAccount)
		js, err := jetstream.New(flush.Conn)
		require.NoError(t, err)
		var stream *jetstream.StreamInfo
		flush.answers(t, "$JS.API.STREAM.INFO."+bus.Stream, func(ctx context.Context) error {
			s, err := js.Stream(ctx, bus.Stream)
			if err != nil {
				return err
			}
			stream = s.CachedInfo()
			return nil
		})
		require.Equal(t, uint64(1), stream.State.FirstSeq, "the first sequence that the flush reads for a gap")
		require.Equal(t, uint64(2+len(reads)), stream.State.LastSeq, "the hub's stored message, the push the durable does not filter and the six pushes")

		consumer, _ := readsDurable(t, flush, natsgrant.LinuxFlushDurable)
		var msgs []jetstream.Msg
		flush.answers(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+natsgrant.LinuxFlushDurable, func(ctx context.Context) error {
			batch, err := consumer.Fetch(len(reads), jetstream.FetchContext(ctx))
			if err != nil {
				return err
			}
			for msg := range batch.Messages() {
				msgs = append(msgs, msg)
			}
			return batch.Error()
		})
		fetched := make([]string, 0, len(msgs))
		for _, msg := range msgs {
			fetched = append(fetched, msg.Subject())
		}
		require.Equal(t, reads, fetched, "the pull of %s", natsgrant.LinuxFlushDurable)

		for _, msg := range msgs {
			flush.answers(t, msg.Reply(), msg.DoubleAck)
		}
		_, info := readsDurable(t, flush, natsgrant.LinuxFlushDurable)
		require.Zero(t, info.NumPending, "%s's pending messages after the acknowledgements", natsgrant.LinuxFlushDurable)
		require.Zero(t, info.NumAckPending, "%s's messages pending an acknowledgement after them", natsgrant.LinuxFlushDurable)

		t.Run("refused: a create of "+natsgrant.LinuxFlushDurable+" that widens its filters", func(t *testing.T) {
			flush.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+natsgrant.LinuxFlushDurable, ossvFindCreate(natsgrant.LinuxFlushDurable, []string{"notifications.>"}))
			_, info := readsDurable(t, flush, natsgrant.LinuxFlushDurable)
			require.Equal(t, linuxFlushFilters(), info.Config.FilterSubjects, "%s's filters after the refused create", natsgrant.LinuxFlushDurable)
		})
		t.Run("refused: the delete of "+natsgrant.LinuxFlushDurable, func(t *testing.T) {
			flush.refused(t, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+natsgrant.LinuxFlushDurable, nil)
		})
		t.Run("refused: a stored message of the stream", func(t *testing.T) {
			flush.refused(t, "$JS.API.STREAM.MSG.GET."+bus.Stream, map[string]any{"seq": 1})
		})
		t.Run("refused: a pull of a durable the admin made", func(t *testing.T) {
			flush.refused(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+jsreadDurable, []byte(noWaitPull))
		})
		t.Run("refused: the info of a durable the admin made", func(t *testing.T) {
			flush.refused(t, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+jsreadDurable, nil)
		})
		t.Run("refused: a pull of "+linuxFlushTest, func(t *testing.T) {
			flush.refused(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+linuxFlushTest, []byte(noWaitPull))
		})
	})

	t.Run("control: both entries left out of BROKER_NATS_SERVICES", func(t *testing.T) {
		startJSReadHub(t, nil).refusesUnlisted(t, linuxFlushAccount, natsgrant.LinuxFlushInbox)
	})
}
