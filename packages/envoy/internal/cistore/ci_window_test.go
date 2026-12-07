package cistore

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Another writer of the CI bucket, a second listener's store, records a check of a head after this
// store's read of the bucket made its consumer and before the read began. The bucket then holds the
// head's record, and nothing writes it into this store's copy (ciCache), which the summary loop
// schedules every settlement from and reads each head's record through. The read's scan does not
// deliver the record, since nothing was pending when its consumer was made, and every delivery
// after the scan's end is held. A read that completes at its scan's end leaves the copy without the
// record, so the summary loop does not see the head until the record is delivered. A read that
// waits for its own consumer to pass a barrier completes only once the consumer has delivered the
// record, and the copy holds it. Every wait ends on its fact, bounded by the test binary's deadline
// alone (testwait).
func TestACIRecordAnotherWriterStoredAsTheReadStartsIsHeldOnceTheReadCompletes(t *testing.T) {
	const owner, repo, number, sha = "example-org", "example-repo", "84", "abc0000000000000000000000000000000008444"
	conn, closeConn := connectNATS(t)
	t.Cleanup(closeConn)
	s := openStore(t, conn)
	other := openStore(t, conn)
	t.Cleanup(other.StopWatch)

	s.watcher.End(t.Context())
	kv := s.watcher.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	s.watcher = kvwatch.New("cistore", bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), ciCache{s}, kvwatch.WithLogger(s.logger.Slog()))
	t.Cleanup(s.StopWatch)
	t.Cleanup(window.LetThrough)
	s.watcher.Start()

	testwait.Receive(t, "the read's consumer to be made", window.Made())
	if err := recordCheck(other, owner, repo, number, sha, "build", "8444", "https://example.test/8444", "completed", "success", "2026-12-07T00:00:00Z"); err != nil {
		t.Fatalf("record the check through the other writer's store: %v", err)
	}
	key := Key(owner, repo, number, sha)
	if _, held := s.cached(key); held {
		t.Fatal("this store's copy holds the other writer's record before its read began: the order this row forces did not hold")
	}
	lastSeq := func() uint64 {
		state, err := kv.ReadStreamState(t.Context())
		if err != nil {
			t.Fatalf("read the CI bucket's stream: %v", err)
		}
		return state.LastSeq
	}
	recorded := lastSeq()
	window.Release()

	// The read either follows its bucket at its scan's end, or stores its barrier after the
	// record and waits for its consumer to deliver both.
	testwait.Until(t, "the read to follow its bucket or store its barrier", func() (bool, bool) {
		ok := s.watcher.Following() || lastSeq() > recorded
		return ok, ok
	})
	if !s.watcher.Following() {
		window.LetThrough()
		testwait.Until(t, "the read to complete past its barrier", func() (bool, bool) {
			ok := s.watcher.Following()
			return ok, ok
		})
	}
	st, ok := s.cachedState(key)
	if !ok {
		t.Fatalf("this store's copy holds no record of %s once its read completed: the summary loop does not see the head", key)
	}
	if check := st.Checks["build"]; check.CheckRunID != 8444 || check.Status != "completed" || check.Conclusion != "success" {
		t.Fatalf("this store's copy holds %s with check build %+v once its read completed, want run 8444 completed success, as the other writer recorded it", key, check)
	}
}
