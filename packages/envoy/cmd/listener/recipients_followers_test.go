package main

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const (
	followersRemembered = 20_000
	followersMachines   = 3
)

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
		emitted := map[countStore][]string{}
		ctx := context.WithValue(t.Context(), countVisitsKey{}, func(from countStore, sessionID string) {
			emitted[from] = append(emitted[from], sessionID)
		})
		recipients, connected := recipientCounts(ctx, deps, topic, broadSender, true)
		wantRecipients, wantConnected := countOverEveryRecord(deps, records, topic, broadSender)
		if recipients == nil || connected == nil || *recipients != wantRecipients || *connected != wantConnected || wantRecipients != broadFollowers {
			t.Errorf("a publish on %s counts %s recipients, %s of them connected; a count over every record counts %d and %d, and %d sessions follow it",
				topic, countText(recipients), countText(connected), wantRecipients, wantConnected, broadFollowers)
		}
		for _, matcher := range []struct {
			from    countStore
			records string
		}{
			{knownSessionRecords, "known-session records"},
			{interestRows, "interest rows"},
		} {
			ids := slices.Sorted(slices.Values(emitted[matcher.from]))
			if len(ids) != broadFollowers || !slices.Equal(ids, followers) {
				distinct := slices.Compact(slices.Clone(ids))
				others := slices.DeleteFunc(slices.Clone(distinct), func(id string) bool { return slices.Contains(followers, id) })
				t.Errorf("the count of a publish on %s was handed %d %s, of %d sessions, %d of them no follower; want exactly %d, one for each of its %d followers and none for any other of the %d sessions remembered",
					topic, len(ids), matcher.records, len(distinct), len(others), broadFollowers, broadFollowers, followersRemembered)
			}
		}
	}
}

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
