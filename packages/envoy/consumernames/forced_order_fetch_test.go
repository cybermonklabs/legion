//go:build odatrace

package consumernames

import (
	"context"
	"os"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestForcedOrderFetchHelpersReportBatchErrors(t *testing.T) {
	const childEnv = "CONSUMERNAMES_FETCH_ERROR_CHILD"
	if helper := os.Getenv(childEnv); helper != "" {
		r := newProtocolRig(t, forcedorder.Topologies[0])
		seqs := r.publish(t, "names.fetch-error")
		const name = "batch-error"
		if _, err := r.live.js.CreateConsumer(context.Background(), testStream, jetstream.ConsumerConfig{
			Durable: name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: "names.fetch-error", MaxRequestBatch: 1,
		}); err != nil {
			t.Fatal(err)
		}
		switch helper {
		case "heldConsumer":
			r.heldConsumer(t, name, seqs)
		case "delivered":
			r.delivered(t, name, seqs)
		default:
			t.Fatalf("unknown fetch helper %q", helper)
		}
		return
	}
	for _, helper := range []string{"heldConsumer", "delivered"} {
		t.Run(helper, func(t *testing.T) {
			stdout, stderr, err := testwait.RunChild(t, os.Args[0], 0,
				"^TestForcedOrderFetchHelpersReportBatchErrors$", childEnv+"="+helper)
			output := stdout + stderr
			if err == nil {
				t.Fatalf("%s accepted the server's rejected fetch:\n%s", helper, output)
			}
			for _, want := range []string{
				"TestForcedOrderFetchHelpersReportBatchErrors",
				"nats-server " + natsserver.VERSION,
				"fetch batch-error batch: nats: Exceeded MaxRequestBatch of 1",
			} {
				if !strings.Contains(output, want) {
					t.Errorf("%s failed without reporting %q:\n%s", helper, want, output)
				}
			}
		})
	}
}
