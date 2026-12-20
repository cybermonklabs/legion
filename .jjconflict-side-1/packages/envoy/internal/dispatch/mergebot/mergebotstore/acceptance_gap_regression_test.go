package mergebotstore_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// An empty queue observation before the first entry is not a removal of that entry.
// A stable, deduplicated proposal may precede the most recent such observation.
func TestAcceptanceStableProposalSurvivesLaterEmptyQueueRead(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		name := "control empty read before proposal"
		if late {
			name = "empty read after stable proposal"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, pool := openStore(t)
			repo := "cybermonklabs/legion"
			proposalAt := day.Add(time.Hour)
			ready := group(t, pool, repo, proposalAt)
			ready.Members = []mergebot.Member{{Number: 3, Head: "head3"}}
			ready.LeftOut = nil
			record(t, s, ready)
			missingAt := day.Add(30 * time.Minute)
			if late {
				missingAt = day.Add(2 * time.Hour)
			}
			if _, err := pool.Exec(t.Context(), `insert into merge_bot_queue_reads(repo,read_at,groups) values($1,$2,'[]')`, repo, missingAt); err != nil {
				t.Fatal(err)
			}
			gap := group(t, pool, repo, day.Add(3*time.Hour))
			gap.Members = nil
			gap.LeftOut = []mergebot.LeftOut{{Number: 3, Reason: mergebot.LeftOutFactNotRead, Fact: "queue"}}
			record(t, s, gap)
			observedAt := day.Add(4 * time.Hour)
			if _, err := pool.Exec(t.Context(), `insert into merge_bot_queue_reads(repo,read_at,groups) values($1,$2,'[{"group_sha":"group3","entries":[{"number":3,"head":"head3","position":1}]}]')`, repo, observedAt); err != nil {
				t.Fatal(err)
			}
			entryAt, after, found, ambiguous, err := s.QueueEntryStart(t.Context(), repo, 3, "head3", observedAt)
			if err != nil || !found || ambiguous {
				t.Fatalf("entry unread: %v %t ambiguous=%t", err, found, ambiguous)
			}
			got, found, err := s.GroupAtOrBefore(t.Context(), repo, entryAt, after, []int{3})
			if err != nil || !found || got.ID != ready.ID {
				t.Fatalf("stable ready proposal lost across an empty observation: got %+v found=%t err=%v; want %s, not gap %s", got, found, err, ready.ID, gap.ID)
			}
		})
	}
}
