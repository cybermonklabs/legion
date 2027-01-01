package main

import (
	"net/http"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestAStartedServerHasNoJobConsumer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	js, err := testnats.Connect(t, natsURL).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	if _, err := js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable: consumernames.DispatchJobDurable, DeliverSubject: natsgo.NewInbox(),
		FilterSubject: "notifications.github.*.*.job.>", DeliverPolicy: natsgo.DeliverNewPolicy, AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("make the job consumer as an older build does: %v", err)
	}
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}})

	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, SkipProvision: true, Env: env})
	process.waitHealthy(t)
	testwait.Until(t, "the stream to list the delivery intake's consumer and no job consumer", func() (withOutput[[]string], bool) {
		var consumers []string
		for name := range js.ConsumerNames(testnatsstream.NotificationsStream) {
			consumers = append(consumers, name)
		}
		return readWith(consumers, process.Output),
			slices.Contains(consumers, consumernames.DispatchDeliveryDurable) && !slices.Contains(consumers, consumernames.DispatchJobDurable)
	})
}
