//go:build natslive

package gcp_test

import (
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	exporterTestStream          = "LIVE_LIMITED"
	exporterTestStreamBytes     = 1 << 20
	exporterTestConsumer        = "live-daemon-consumer"
	exporterTestDescription     = "the live daemon's \"consumer\"\\description\n"
	exporterTestKeptConsumer    = "ossv-find-builder"
	exporterTestKeptDescription = "the find-index builder's \"consumer\"\\description\n"
)

var exporterTestConsumers = []struct{ name, description string }{
	{exporterTestConsumer, exporterTestDescription},
	{exporterTestKeptConsumer, exporterTestKeptDescription},
}

var exporterConsumerMetrics = []string{
	"nats_consumer_ack_floor_consumer_seq", "nats_consumer_ack_floor_stream_seq",
	"nats_consumer_delivered_consumer_seq", "nats_consumer_delivered_stream_seq",
	"nats_consumer_last_ack_seconds", "nats_consumer_last_delivery_seconds",
	"nats_consumer_num_ack_pending", "nats_consumer_num_pending",
	"nats_consumer_num_redelivered", "nats_consumer_num_waiting",
}

func TestClusteredNatsHubHealthAndMetrics(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	t.Run("TestTheHubsScrapeKeepsTheFindIndexConsumersSeriesAloneOnEveryRender", func(t *testing.T) {
		checkHubExporterScrape(t, server)
	})
	t.Run("TestClusteredNatsHubListenerAnswersLivez", func(t *testing.T) {
		checkClusteredNatsHubListenerLivez(t, uri)
	})
}

func checkHubExporterScrape(t *testing.T, server *testnats.Server) {
	t.Helper()
	exporter := hubFixturePath(t, exporterTool)
	for _, row := range []struct {
		name string
		args func() *gcp.ClusteredNatsHubArgs
	}{
		{"without privateProjects", clusteredArgs},
		{"with privateProjects", privateClusteredHub},
	} {
		t.Run(row.name, func(t *testing.T) {
			rendered := stringList(t, dig(t, renderClusteredHubArgs(t, liveHubKeys{}, row.args()).container(t, "prom-exporter"), "args"))
			require.Contains(t, rendered, "-jsz=all", "the exporter runs the chart's JetStream arguments")
			served := serveExporter(t, server, exporter, rendered)
			podMonitoring, rules := hubMetricRelabeling(t, runClusteredHub(t, row.args()))

			unrelabeled := applyRelabeling(nil, served)
			naming := seriesWhere(unrelabeled, namesConsumer)
			require.ElementsMatch(t, exporterConsumerMetrics, seriesNames(naming), "without relabeling, every consumer metric names the consumer")
			for _, s := range naming {
				require.Equal(t, exporterTestConsumer, s.labels["consumer_name"], seriesText(s))
				require.Equal(t, exporterTestDescription, s.labels["consumer_desc"], seriesText(s))
			}
			findIndex := seriesWhere(unrelabeled, ofKeptConsumer)
			require.ElementsMatch(t, exporterConsumerMetrics, seriesNames(findIndex), "without relabeling, every consumer metric names %s", exporterTestKeptConsumer)
			for _, s := range findIndex {
				require.Equal(t, exporterTestKeptDescription, s.labels["consumer_desc"], seriesText(s))
			}

			kept := applyRelabeling(rules, served)
			if leaked := seriesWhere(kept, namesConsumer); len(leaked) > 0 {
				t.Fatalf("the PodMonitoring %s keeps %d series naming the consumer %q at the hub's scrape, %s among them", podMonitoring, len(leaked), exporterTestConsumer, seriesText(leaked[0]))
			}
			keptFindIndex := seriesWhere(kept, ofKeptConsumer)
			require.Len(t, keptFindIndex, len(exporterConsumerMetrics), "the PodMonitoring %s keeps one series of each consumer metric of %s", podMonitoring, exporterTestKeptConsumer)
			require.ElementsMatch(t, exporterConsumerMetrics, seriesNames(keptFindIndex), "the PodMonitoring %s keeps every consumer metric of %s", podMonitoring, exporterTestKeptConsumer)
			for _, s := range keptFindIndex {
				require.NotContains(t, s.labels, "consumer_desc", "the PodMonitoring %s keeps the consumer's description on %s", podMonitoring, seriesText(s))
				require.NotContains(t, s.labels, "__tmp_kept_consumer", "the PodMonitoring %s leaves its mark on %s", podMonitoring, seriesText(s))
			}
			var want []promSeries
			for _, s := range served {
				switch {
				case namesConsumer(s):
				case ofKeptConsumer(s):
					want = append(want, withoutDescription(s))
				default:
					want = append(want, s)
				}
			}
			require.Equal(t, want, kept, "the scrape drops the series naming %s, keeps those of %s without consumer_desc, and keeps every other series as served", exporterTestConsumer, exporterTestKeptConsumer)
			keptNames := seriesNames(kept)
			require.Contains(t, keptNames, "nats_stream_limit_bytes", "the byte-limit alert's divisor is kept")
			require.Contains(t, keptNames, lastSeqMetric, "the under-replication alert's series is kept")
			t.Logf("the exporter, %s, served %d series; the scrape dropped %d naming the consumer (%s), kept %d of %s without its description and kept %d in all, stream series %s",
				strings.Join(rendered, " "), len(served), len(naming), strings.Join(seriesNames(naming), ", "), len(keptFindIndex), exporterTestKeptConsumer, len(kept),
				strings.Join(seriesNames(seriesWhere(kept, func(s promSeries) bool { return inTestStream(s) && s.labels["consumer_name"] == "" })), ", "))
		})
	}
}

func serveExporter(t *testing.T, server *testnats.Server, exporter string, rendered []string) []promSeries {
	t.Helper()
	conn := testnats.Connect(t, server.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.StreamInfo(exporterTestStream)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "each render must start without the previous render's stream")
	_, err = js.AddStream(&natsgo.StreamConfig{
		Name: exporterTestStream, Subjects: []string{"live.limited.>"}, Storage: natsgo.FileStorage, MaxBytes: exporterTestStreamBytes,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, js.DeleteStream(exporterTestStream)) })
	for _, consumer := range exporterTestConsumers {
		_, err = js.AddConsumer(exporterTestStream, &natsgo.ConsumerConfig{
			Durable: consumer.name, Description: consumer.description, AckPolicy: natsgo.AckExplicitPolicy,
		})
		require.NoError(t, err)
	}
	_, err = js.Publish("live.limited.one", []byte("one"))
	require.NoError(t, err)
	for _, consumer := range exporterTestConsumers {
		sub, err := js.PullSubscribe("live.limited.one", consumer.name, natsgo.Bind(exporterTestStream, consumer.name))
		require.NoError(t, err)
		messages, err := sub.Fetch(1, natsgo.MaxWait(5*time.Second))
		require.NoError(t, err)
		require.Len(t, messages, 1)
		require.NoError(t, messages[0].AckSync())
	}

	monitor, err := url.Parse(server.MonitorURL())
	require.NoError(t, err)
	var served []promSeries
	startFirstTime(t, "the exporter", func() ([]*cmdtest.Process, error) {
		port := reservePorts(t, 1)[0]
		args := podArgs(t, rendered, map[string]string{"-port=7777": fmt.Sprintf("-port=%d", port), "localhost:8222": monitor.Host})
		p, err := startReady(t, "the exporter", exec.Command(exporter, args...), func(*cmdtest.Process) error {
			series, err := scrape(port)
			if err != nil {
				return err
			}
			for _, s := range series {
				for label, value := range s.labels {
					decoded, err := strconv.Unquote(`"` + value + `"`)
					if err != nil {
						return fmt.Errorf("decode %s label %s: %w", s.name, label, err)
					}
					s.labels[label] = decoded
				}
			}
			if !slices.ContainsFunc(series, inTestStream) {
				return errors.New("no series of " + exporterTestStream + " yet")
			}
			for _, consumer := range exporterTestConsumers {
				for _, name := range []string{"nats_consumer_last_delivery_seconds", "nats_consumer_last_ack_seconds"} {
					if !slices.ContainsFunc(series, func(s promSeries) bool {
						return s.name == name && inTestStream(s) && s.labels["consumer_name"] == consumer.name && s.labels["consumer_desc"] == consumer.description
					}) {
						return fmt.Errorf("no %s of %s with the consumer's decoded labels yet", name, consumer.name)
					}
				}
			}
			served = series
			return nil
		})
		return []*cmdtest.Process{p}, err
	})
	return served
}

func inTestStream(s promSeries) bool { return s.labels["stream_name"] == exporterTestStream }

func namesConsumer(s promSeries) bool {
	for _, value := range s.labels {
		if strings.Contains(value, exporterTestConsumer) || strings.Contains(value, exporterTestDescription) {
			return true
		}
	}
	return false
}

func ofKeptConsumer(s promSeries) bool {
	return inTestStream(s) && s.labels["consumer_name"] == exporterTestKeptConsumer
}

func legionPlanted558() {
	x := 558
	x = x // planted 558
	_ = x
}
