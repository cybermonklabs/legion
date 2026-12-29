package bus

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func TestTwoStartsOnAFreshClusterBothReadTheStreamOneOfThemCreated(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	type start struct {
		member string
		client *Client
		err    error
	}
	starts := make(chan start, 2)
	for i := range 2 {
		member, url := cluster.Name(i), cluster.Servers[i].URL()
		go func() {
			client, err := ConnectOwningStream([]string{url}, WithReplicas(3))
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
			info, err = js.StreamInfo(Stream)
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
