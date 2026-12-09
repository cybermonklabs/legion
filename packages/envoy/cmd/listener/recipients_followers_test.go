package main

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
)

// followersRemembered is how many sessions TestARecipientCountVisitsOnlyTheTopicsFollowers
// remembers, the topic's followers among them, and followersMachines how many machines their
// interest rows lie on.
const (
	followersRemembered = 20_000
	followersMachines   = 3
)

// TestARecipientCountVisitsOnlyTheTopicsFollowers: a publish's recipient count does work that
// follows the topic's followers, not the sessions remembered. Of 20,000 sessions, each with a
// known-session record and an interest row on one of three machines (broadTopicRecords), 50 follow
// each of broadTopics: a team topic as it is spelled and a GitHub topic through a wildcard. The
// count of a publish on either visits the record and the row of each of the 50 and of no other
// session (countVisitsKey), and its two counts equal the counts made over every record with the
// same judgment (judgmentOf), and with the session registry's state of each session counted. A
// count that walked the whole known-session copy would visit 20,000 records.
func TestARecipientCountVisitsOnlyTheTopicsFollowers(t *testing.T) {
	t.Parallel()
	now := time.Now()
	records := broadTopicRecords(followersRemembered-broadFollowers, followersMachines, now)
	deps := openFilledStores(t, testnats.URL(t), now, records)
	followers := make([]string, 0, broadFollowers)
	for i := range broadFollowers {
		followers = append(followers, fmt.Sprintf("ses_bench_follower_%02d", i))
	}
	for _, topic := range broadTopics {
		var visited []string
		ctx := context.WithValue(t.Context(), countVisitsKey{}, func(sessionID string) { visited = append(visited, sessionID) })
		recipients, connected := recipientCounts(ctx, deps, topic, broadSender, true)
		wantRecipients, wantConnected := countOverEveryRecord(deps, records, topic, broadSender)
		if recipients == nil || connected == nil || *recipients != wantRecipients || *connected != wantConnected || wantRecipients != broadFollowers {
			t.Errorf("a publish on %s counts %s recipients, %s of them connected; a count over every record counts %d and %d, and %d sessions follow it",
				topic, countText(recipients), countText(connected), wantRecipients, wantConnected, broadFollowers)
		}
		sessions := slices.Compact(slices.Sorted(slices.Values(visited)))
		if len(visited) != 2*broadFollowers || !slices.Equal(sessions, followers) {
			t.Errorf("the count of a publish on %s visited %d records of %d sessions; want the record and the row of each of its %d followers alone, of %d sessions remembered",
				topic, len(visited), len(sessions), broadFollowers, followersRemembered)
		}
	}
}

// countOverEveryRecord is the two counts of a publish on topic from sender made over every record
// of records, with no index: each session, other than sender, one of whose known-session records
// within the retention or interest rows the count's judgment keeps (judgmentOf, with no lane's
// holders, so topic is no controller notice lane), and how many of those the session registry of
// deps holds live.
func countOverEveryRecord(deps *listenerDeps, records storedRecords, topic, sender string) (recipients, connected int) {
	judged := judgmentOf(topic, nil)
	counted := map[string]bool{}
	keep := func(sessionID string, topics []string) {
		if sessionID != sender && judged.keeps(sessionID, topics) {
			counted[sessionID] = true
		}
	}
	cutoff := time.Now().Add(-session.KnownSessionRetention).UnixMilli()
	for _, record := range records.known {
		if record.LastSeen >= cutoff {
			keep(record.SessionID, record.Topics)
		}
	}
	for _, row := range records.interests {
		keep(row.SessionID, row.Topics)
	}
	for sessionID := range counted {
		if _, state := deps.sessions.Lookup(sessionID); state == session.Live {
			connected++
		}
	}
	return len(counted), connected
}
