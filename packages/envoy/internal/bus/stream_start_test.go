package bus

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Two starts at once on a fresh three-server cluster, each through a member of its own, both find
// no stream and create it at three copies: one create lands, and the metadata group refuses the
// other "stream name already in use", since its configuration carries another id. The refused
// start's read of the stream then takes the first answer of any member, and while the new
// stream's group has no leader, the group's preferred member answers, and answers "stream not
// found" until it has created its copy (nats-server v2.15.1 server/jetstream_api.go,
// jsStreamInfoRequest). That start reads again until a member answers with the stream, so both
// starts succeed, and each client reads the one stream the first start created, under the id it
// was created with.
func TestTwoStartsOnAFreshClusterBothReadTheStreamOneOfThemCreated(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cluster.AwaitStatistics(t)
	type start struct {
		member string
		client *Client
		err    error
	}
	starts := make(chan start, 2)
	for i := range 2 {
		member, url := cluster.Name(i), cluster.Servers[i].URL()
		// answered samples the give-up and registers a cleanup on t (movedAtTheGiveUp), so each
		// start's options are made here, on the test goroutine, before its goroutine begins.
		options := answered(t, WithReplicas(3))
		go func() {
			client, err := ConnectOwningStream([]string{url}, options...)
			starts <- start{member, client, err}
		}()
	}
	ids := map[string]string{}
	for range 2 {
		started := testwait.Receive(t, "a start through one member to end", starts)
		if started.err != nil {
			t.Errorf("the start through %s ended at %v", started.member, started.err)
			continue
		}
		t.Cleanup(started.client.Close)
		js := started.client.JS()
		var info *nats.StreamInfo
		testwait.Until(t, "a read of the stream through "+started.member+" to answer with it", func() (error, bool) {
			var err error
			// pollWait bounds each unanswered read to RequestTimeout so this poll retries
			// rather than waiting to the test's give-up on one read.
			info, err = js.StreamInfo(Stream, pollWait(js)...)
			return err, err == nil
		})
		ids[started.member] = info.Config.Metadata[StreamIDMetadataKey]
	}
	if t.Failed() {
		return
	}
	first, second := ids[cluster.Name(0)], ids[cluster.Name(1)]
	if first == "" || first != second {
		t.Fatalf("the client through %s read the stream with id %q and the one through %s with id %q, want both the one id it was created with",
			cluster.Name(0), first, cluster.Name(1), second)
	}
}
