package streams_test

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
)

// The census keeps the records bucket's allow_msg_ttl, which its topology row declares (the
// session consumers' records carry a 30-day Nats-TTL), and still stops on allow_msg_ttl on a
// stream whose row does not declare it, and on a sealed records bucket. Run with the census that
// stops on every allow_msg_ttl, the records row fails: the census would stop on the table's own
// setting.
func TestTheCensusKeepsTheRecordsBucketsDeclaredMessageTTL(t *testing.T) {
	t.Parallel()
	info := func(config nats.StreamConfig) streamset.Info {
		return streamset.Info{StreamInfo: nats.StreamInfo{Config: config}}
	}
	records := streamset.Stream{Name: streams.RecordsStream, Protected: true}
	if stop := streams.Unswitchable(info(nats.StreamConfig{Name: streams.RecordsStream, AllowMsgTTL: true}), records); stop != "" {
		t.Errorf("the census stops on the records bucket's declared allow_msg_ttl: %q", stop)
	}
	sessions := streamset.Stream{Name: "KV_" + bus.SessionBucket, Protected: true}
	if stop := streams.Unswitchable(info(nats.StreamConfig{Name: sessions.Name, AllowMsgTTL: true}), sessions); stop != "allow_msg_ttl" {
		t.Errorf("the census's stop for allow_msg_ttl on %s, whose row declares none, is %q, want allow_msg_ttl", sessions.Name, stop)
	}
	if stop := streams.Unswitchable(info(nats.StreamConfig{Name: streams.RecordsStream, AllowMsgTTL: true, Sealed: true}), records); stop != "sealed" {
		t.Errorf("the census's stop for a sealed records bucket is %q, want sealed", stop)
	}
}
