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
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

type revisionGoneKV struct {
	natsgo.KeyValue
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

func heldLines(logs *logtest.Buffer) []string {
	var lines []string
	for _, line := range strings.Split(logs.Lines("checks held a head"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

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
// under the claim waited on, its ID, generation and hash. The wait goes on, its claim untouched.
// The leader's record has no claim, another generation's claim, another incarnation's claim with
// the same generation, hash and clock, or a claim whose ID an older writer dropped. An answer on
// any of those records cannot authorize the cached claim.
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
			st.Claim = &SettlementClaim{ID: id.New(), Hash: st.Hash(), Generation: st.Generation, ClaimedAt: now, Verify: true}
		}},
		{"another incarnation's claim", func(st *State, _ int64) {
			st.Claim.ID = id.New()
		}},
		{"the claim ID was dropped", func(st *State, _ int64) {
			st.Claim.ID = ""
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := verifyFake()
			s, _, z, pub, writer := answeredVerifyWait(t, fake)
			// The cache stops following the bucket, so its row keeps the claim the leader's record
			// loses.
			s.StopWatch()
			st, revision := recordRunsStored(t, s)
			original := waitFor(st, fake.Now().UnixMilli())
			row.claim(&st, fake.Now().UnixMilli())
			raw, err := json.Marshal(st)
			if err != nil {
				t.Fatalf("encode the leader's record: %v", err)
			}
			if _, err := writer.kv().Update(verifyRecordKey, raw, revision); err != nil {
				t.Fatalf("write the leader's record: %v", err)
			}
			if cached, ok := s.cached(verifyRecordKey); !ok || !claimHeldFor(cached, original) {
				t.Fatalf("the row followed the leader's record with the watcher stopped: %+v", cached)
			}

			z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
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

// A requested publication gets its immutable claim ID only from the matching local wait. It
// cannot substitute the leader's own ID or authorize a call whose wait is gone or replaced.
func TestAVerifyPublicationRequiresItsMatchingWait(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*verifyWait)
	}{
		{"no wait", nil},
		{"another request", func(wait *verifyWait) { wait.requested++ }},
		{"another generation", func(wait *verifyWait) { wait.generation++ }},
		{"another snapshot", func(wait *verifyWait) { wait.hash = "another snapshot" }},
		{"another claim ID", func(wait *verifyWait) { wait.claimID = id.New() }},
		{"no claim ID", func(wait *verifyWait) { wait.claimID = "" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := verifyFake()
			_, _, z, pub, _ := answeredVerifyWait(t, fake)
			wait, held := waiting(z)
			if !held {
				t.Fatal("the answered request has no local wait")
			}
			if row.change == nil {
				z.mu.Lock()
				delete(z.verifying, verifyRecordKey)
				z.mu.Unlock()
			} else {
				replaced := wait
				row.change(&replaced)
				z.keepWait(verifyRecordKey, replaced)
			}
			outcome := z.publish(pub, logging.New("test"), verifyRecordKey, recordRunsSHA,
				wait.generation, wait.hash, wait.claimID, wait.claimedAt, wait.requested, fake.Now().UnixMilli())
			if outcome != publishRefused || pub.count() != 0 {
				t.Fatalf("the publication without its matching wait ended %v and published %d settlements; want refused and none", outcome, pub.count())
			}
		})
	}
}
