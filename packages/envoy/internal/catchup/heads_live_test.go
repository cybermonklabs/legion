//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAQuietStoredHeadSyncsAfterItsSourcedRecordLeavesTheStream(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	cid := contextIDOf(t, rigSession, 0)
	revision := r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0)
	seq := r.writer.Landed(rigSession, cid, revision)
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteMsg(testnats.Context(t), seq); err != nil {
		t.Fatal(err)
	}
	landed, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, cid)
	if err != nil || stale || landed != 0 {
		t.Fatalf("quiet head landing = %d, stale %v, %v; want expired and proved landed by sync", landed, stale, err)
	}
}
