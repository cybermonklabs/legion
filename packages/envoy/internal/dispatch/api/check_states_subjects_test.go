package api

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func storeHead(t *testing.T, database *store.Store, repo string, number int, sha, state, issue string, at time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
			attribution_whole_read_at)
		values ($1, $2, $3, 'legion/work', 'main', $4, nullif($5, ''), $6, $6, clock_timestamp())`, repo, number, sha, state, issue, at); err != nil {
		t.Fatalf("store the head of %s#%d: %v", repo, number, err)
	}
}

func TestAHeadThatTwoPullRequestsShareIsOneSubject(t *testing.T) {
	t.Parallel()
	t.Run("two pull requests of one repository", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, ciJobRepository, 71, eachHeadH1, "open", rig.issue)
		events := settleOwed(t, rig)
		wantEventSet(t, "#70 and #71 at H1", events, stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
		for _, event := range events {
			if !slices.Equal(event.Payload.PullRequests, []int{70, 71}) || event.Payload.Repo != ciJobRepository {
				t.Fatalf("the event %s names %s and the pull requests %v, want %s and [70 71]", event.line(), event.Payload.Repo, event.Payload.PullRequests, ciJobRepository)
			}
		}
	})
	t.Run("a mixed-case row of one repository", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, "acme/tools", 70, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, "Acme/Tools", 71, eachHeadH1, "open", rig.issue)
		events := settleOwed(t, rig)
		wantEventSet(t, "acme/tools#70 and Acme/Tools#71 at H1", events, stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
		for _, event := range events {
			if !slices.Equal(event.Payload.PullRequests, []int{70, 71}) || event.Payload.Repo != "acme/tools" {
				t.Fatalf("the event %s names %s and the pull requests %v, want acme/tools and [70 71]", event.line(), event.Payload.Repo, event.Payload.PullRequests)
			}
		}
	})
}

func TestAHeadsReadKeepsTwoRepositoriesThatShareANumberAndAHead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	storeHead(t, rig.database, "acme/widgets", 70, eachHeadH1, "open", rig.issue, at)
	storeHead(t, rig.database, "acme/gadgets", 70, eachHeadH1, "open", rig.issue, at)
	events := settleOwed(t, rig)
	for _, repo := range []string{"acme/widgets", "acme/gadgets"} {
		wantEventSet(t, repo+"#70 at H1", eventsAt(events, repo, eachHeadH1),
			stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	}
	if len(events) != 4 {
		t.Fatalf("the two repositories at H1 published %v, want four events", eventLines(events))
	}
}
