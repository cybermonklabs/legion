package heldstore

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/store"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The actual held command restores three-copy archives onto an authenticated three-member target
// and completes its real postcheck. The terminal-failure rows are in
// TestRestoreVerificationFailureKeepsWritersHeld, using this same surface.
func TestAHeldStorePostcheckVerifiesRealThreeCopyArchives(t *testing.T) {
	h := startHeldStore(t)
	const name = "KV_" + bus.InterestBucket
	source := testnats.StartCluster(t, 3)
	run := archivesOn(t, h.fake, map[string]int{name: 3}, source.URL(), 3)
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))
	code, stdout, stderr := h.restore(operator, run, "--probe-token-file", h.hub.ProbeTokenFile)
	d := h.journal(h.row().HoldID)
	if code != 0 || !d.Complete || !strings.Contains(stdout, `"event":"`+store.RestoreRunEvent+`"`) {
		t.Fatalf("exact three-copy archives failed the held postcheck: %d\n%s%s", code, stdout, stderr)
	}
	info := h.streamInfo(name)
	if info.Config.Replicas != 3 || info.State.LastSeq != 3 || info.State.Msgs != 3 {
		t.Fatalf("did not restore three actual copies with their records: %+v", info)
	}
}

// purgeSequenceOne physically evicts sequence 1 without updating the stream configuration or
// last_seq. KV's DenyDelete forbids DeleteMsg, so only the harness temporarily grants STREAM.PURGE.
func purgeSequenceOne(t *testing.T, member *testnats.Server, keys testnats.CalloutKeys, stream string) error {
	t.Helper()
	return withHeldStoreHarnessGrant(t, member, keys, "$JS.API.STREAM.PURGE."+stream, func(nc *nats.Conn) error {
		js, err := nc.JetStream(testnats.MaxWait(t))
		if err != nil {
			return err
		}
		return js.PurgeStream(stream, &nats.StreamPurgeRequest{Sequence: 2})
	})
}
