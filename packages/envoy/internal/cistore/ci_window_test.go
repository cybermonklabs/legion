package cistore

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Another writer of the CI bucket, a second listener's store, records a check of a head after this
// store's read of the bucket made its consumer and before the read began. The bucket then holds the
// head's record, and nothing writes it into this store's copy (ciCache), which the summary loop
// schedules every settlement from and reads each head's record through. The read's scan does not
// deliver the record, since nothing was pending when its consumer was made, and every delivery
// after the scan's end is held. A read that completes at its scan's end leaves the copy without the
// record, so the summary loop does not see the head until the record is delivered. A read that
// waits, once its scan has ended, for its consumer to deliver the newest record its bucket held
// then (kvwatch's completeRead) completes only once the consumer has delivered the record, and the
// copy holds it. Every wait ends on its fact, bounded by the test binary's deadline alone
// (testwait).
func TestACIRecordAnotherWriterStoredAsTheReadStartsIsHeldOnceTheReadCompletes(t *testing.T) {
	t.Parallel()
	const owner, repo, number, sha = "example-org", "example-repo", "84", "abc0000000000000000000000000000000008444"
	conn, closeConn := connectNATS(t)
	t.Cleanup(closeConn)
	s := openStore(t, conn)
	other := openStore(t, conn)
	t.Cleanup(other.StopWatch)

	s.watcher.End(t.Context())
	kv := s.watcher.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	waits := &kvwatchtest.ReadWait{}
	s.watcher = kvwatch.New("cistore", bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), ciCache{s}, kvwatch.WithLogger(s.logger.Slog()), waits.Option())
	t.Cleanup(s.StopWatch)
	t.Cleanup(window.LetThrough)
	s.watcher.Start()

	testwait.Receive(t, "the read's consumer to be made", window.Made())
	if err := recordCheck(other, owner, repo, number, sha, "build", "8444", "https://example.test/8444", "completed", "success", "2026-12-07T00:00:00Z"); err != nil {
		t.Fatalf("record the check through the other writer's store: %v", err)
	}
	key := Key(owner, repo, number, sha)
	kvwatchtest.FinishHeldRead(t, window, waits, s.watcher)
	if _, ok := s.cachedState(key); !ok {
		t.Fatalf("this store's copy holds no record of %s once its read completed: the summary loop does not see the head", key)
	}
	if !waits.Waiting() {
		t.Fatal("this store's read completed at its scan's end without waiting for its newest record: its scan delivered the record, so the order this row forces did not hold")
	}
}
