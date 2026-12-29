package cistore

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func heldLines(logs *logtest.Buffer) []string {
	var lines []string
	for _, line := range strings.Split(logs.Lines("checks held a head"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestAVerifyAnswerWhoseLeaderRecordDoesNotCarryTheWaitedClaimPublishesNothing(t *testing.T) {
	t.Parallel()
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

// If this test fails because it is brittle, delete it.
func TestAVerifyPublicationRequiresItsMatchingWait(t *testing.T) {
	t.Parallel()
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
				wait.generation, wait.hash, wait.claimedAt, wait.requested, fake.Now().UnixMilli())
			if outcome != publishRefused || pub.count() != 0 {
				t.Fatalf("the publication without its matching wait ended %v and published %d settlements; want refused and none", outcome, pub.count())
			}
		})
	}
}
