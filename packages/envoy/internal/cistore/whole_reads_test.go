package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// revisionGoneKV is the CI bucket with one fault planted in the leader's read of a revision
// (bus.LeaderRevisionReads): once armed, the next such read of key runs before, which a test uses to
// land a later write first, and then answers err; every other read is the bucket's own.
type revisionGoneKV struct {
	natsgo.KeyValue
	// leader is the bucket's own handle, which an unarmed read goes through, as the store's does.
	leader bus.KeyValue
	key    string

	mu     sync.Mutex
	armed  bool
	before func()
	err    error
	served int
}

func (kv *revisionGoneKV) arm(before func(), err error) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	kv.armed, kv.before, kv.err = true, before, err
}

func (kv *revisionGoneKV) refused() int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.served
}

func (kv *revisionGoneKV) RevisionFromLeader(ctx context.Context, key string, revision uint64) (natsgo.KeyValueEntry, error) {
	kv.mu.Lock()
	gone := key == kv.key && kv.armed
	before, err := kv.before, kv.err
	if gone {
		kv.armed, kv.before, kv.err = false, nil, nil
		kv.served++
	}
	kv.mu.Unlock()
	if !gone {
		return kv.leader.GetRevisionFromLeader(ctx, key, revision)
	}
	if before != nil {
		before()
	}
	return nil, err
}

// stuckHead records a head whose one check run is still running, with its last event past
// heldAfter, so a summary pass files it stuck and owes its held line, and wraps the store's bucket
// in a revisionGoneKV.
func stuckHead(t *testing.T) (*Store, *revisionGoneKV, head) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s := openStore(t, conn)
	h := head{owner: "example-org", repo: "example-repo", number: "77", sha: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "901", "https://example.test/901", "in_progress", "", "2026-11-22T00:05:00Z"); err != nil {
		t.Fatalf("record the running check: %v", err)
	}
	waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, 1)
	setLastEventAt(t, s, h.owner, h.repo, h.number, h.sha, time.Now().Add(-heldAfter-time.Minute).UnixMilli())
	gone := &revisionGoneKV{KeyValue: s.watcher.KV().Legacy(), leader: s.watcher.KV(), key: h.key()}
	useKV(t, s, gone)
	return s, gone, h
}

// heldLines is each `checks held a head` line logged so far.
func heldLines(logs *logtest.Buffer) []string {
	var lines []string
	for _, line := range strings.Split(logs.Lines("checks held a head"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// A held line whose record read fails is logged from the row at WARN, naming the error, and keeps
// its mark, so the same snapshot is not owed again at every pass.
func TestAHeldLineWhoseRecordReadFailsIsLoggedFromTheRowNamingTheError(t *testing.T) {
	s, gone, h := stuckHead(t)
	failed := errors.New("the stream's leader did not answer")
	gone.arm(nil, failed)
	logs := &logtest.Buffer{}
	runSummaryTick(s, &recPub{}, time.Second, logging.NewWithWriter("test", logs))
	if gone.refused() != 1 {
		t.Fatalf("the held line's read was refused %d times, want once", gone.refused())
	}
	lines := heldLines(logs)
	if len(lines) != 1 {
		t.Fatalf("logged %d held lines, want one from the row:\n%s", len(lines), logs.String())
	}
	var line struct {
		Level        string `json:"level"`
		SHA          string `json:"sha"`
		RecordUnread string `json:"record_unread"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &line); err != nil {
		t.Fatalf("decode the held line %q: %v", lines[0], err)
	}
	if line.Level != "WARN" || line.SHA != h.sha || !strings.Contains(line.RecordUnread, failed.Error()) {
		t.Fatalf("the held line is %s, want a WARN for %s naming the read's %q", lines[0], h.sha, failed)
	}
	z := testSummarizer(s, time.Second)
	z.mu.Lock()
	_, kept := z.heldLogged[h.key()]
	z.mu.Unlock()
	if !kept {
		t.Fatal("the line logged from the row left no mark, so the same snapshot would be owed again")
	}
}

// A held line whose record the leader no longer holds at its revision, because a later write
// replaced it, which the cache has taken, logs nothing, and the later record's filing logs the line
// once, read whole.
func TestAHeldLineWhoseRevisionALaterWriteReplacedIsLoggedOnceFromTheLaterRecord(t *testing.T) {
	s, gone, h := stuckHead(t)
	gone.arm(func() {
		setLastEventAt(t, s, h.owner, h.repo, h.number, h.sha, time.Now().Add(-heldAfter-2*time.Minute).UnixMilli())
	}, natsgo.ErrKeyNotFound)
	logs := &logtest.Buffer{}
	logger := logging.NewWithWriter("test", logs)
	runSummaryTick(s, &recPub{}, time.Second, logger)
	if gone.refused() != 1 {
		t.Fatalf("the held line's read was refused %d times, want once", gone.refused())
	}
	if lines := heldLines(logs); len(lines) != 0 {
		t.Fatalf("logged %d held lines for a revision a later write replaced, want none:\n%s", len(lines), logs.String())
	}
	runSummaryTick(s, &recPub{}, time.Second, logger)
	lines := heldLines(logs)
	if len(lines) != 1 || strings.Contains(lines[0], "record_unread") || !strings.Contains(lines[0], `"running":["build:in_progress"]`) {
		t.Fatalf("the later record logged %d held lines, want one read whole naming the running check:\n%s", len(lines), logs.String())
	}
}

// A verify answer whose record the stream leader holds without the claim waited on, while the
// cache's row still carries it, publishes nothing: the settlement is the leader's record, and only
// under the claim waited on, its generation and hash. The wait goes on, its claim untouched. Two
// rows: the leader's record has no claim, and the leader's record carries another generation's
// claim, as another listener's claim after a reclaim does, whose own claim and answer would
// authorize it: only the waited claim's generation and hash refuse that one.
func TestAVerifyAnswerWhoseLeaderRecordDoesNotCarryTheWaitedClaimPublishesNothing(t *testing.T) {
	for _, row := range []struct {
		name  string
		claim func(st *State, now int64)
	}{
		{"the claim is gone", func(st *State, _ int64) {
			st.Generation++
			st.Claim = nil
		}},
		{"another generation's claim", func(st *State, now int64) {
			st.Generation++
			st.Claim = &SettlementClaim{Hash: st.Hash(), Generation: st.Generation, ClaimedAt: now, Verify: true}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := verifyFake()
			s, _, z, pub, writer := answeredVerifyWait(t, fake)
			// The cache stops following the bucket, so its row keeps the claim the leader's record
			// loses.
			s.StopWatch()
			st, revision := recordRunsStored(t, s)
			row.claim(&st, fake.Now().UnixMilli())
			raw, err := json.Marshal(st)
			if err != nil {
				t.Fatalf("encode the leader's record: %v", err)
			}
			if _, err := writer.kv().Update(verifyRecordKey, raw, revision); err != nil {
				t.Fatalf("write the leader's record: %v", err)
			}
			if cached, ok := s.cached(verifyRecordKey); !ok || cached.Claim == nil || cached.Generation == st.Generation {
				t.Fatalf("the row followed the leader's record with the watcher stopped: %+v", cached)
			}

			z.pass(pub, logging.New("test"), fake.Now().UnixMilli())
			if pub.count() != 0 {
				t.Fatalf("published %d settlements from a leader record that does not carry the claim waited on", pub.count())
			}
			wait, ok := waiting(z)
			if !ok || wait.retryAt != 0 {
				t.Fatalf("the wait is %+v (held %t), want it kept as for no answer, with no authorization retry", wait, ok)
			}
		})
	}
}
