// check_states_subjects_test.go holds which heads the settler computes states at
// (checkStatesSettler.subjectsOf over delivery.Attributor.HeadsAttributedTo): two pull requests
// at one head are one subject under every spelling of the repository, two repositories that share
// a number and a head are two, and of two old names of one renamed repository the winning row
// alone is a head. The rig is check_states_test.go's.
package api

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storeHead stores one pull request's head row with plain SQL, its event and read times at, as a
// writer's row holds them; an empty issue is a pull request no issue is attributed.
func storeHead(t *testing.T, database *store.Store, repo string, number int, sha, state, issue string, at time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ($1, $2, $3, 'legion/work', 'main', $4, nullif($5, ''), $6, $6)`, repo, number, sha, state, issue, at); err != nil {
		t.Fatalf("store the head of %s#%d: %v", repo, number, err)
	}
}

// TestAHeadThatTwoPullRequestsShareIsOneSubject: #70 and #71 open at one head H1 are one subject,
// whose events name both: one event for each check, naming [70, 71]. With acme/widgets renamed to
// acme/tools, acme/widgets#70 and Acme/Tools#71, stored under mixed case under the new name, at
// one head are one subject too, named acme/tools. It fails at main, which has no settler.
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
	t.Run("a renamed repository and a mixed-case row of its new name", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesTwoChecks, checkStatesRigOptions{pairs: []store.RepoRename{{From: "acme/widgets", To: "acme/tools"}}})
		writeHead(t, rig.database, "acme/widgets", 70, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, "Acme/Tools", 71, eachHeadH1, "open", rig.issue)
		events := settleOwed(t, rig)
		wantEventSet(t, "acme/widgets#70 and Acme/Tools#71 at H1", events, stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
		for _, event := range events {
			if !slices.Equal(event.Payload.PullRequests, []int{70, 71}) || event.Payload.Repo != "acme/tools" {
				t.Fatalf("the event %s names %s and the pull requests %v, want acme/tools and [70 71]", event.line(), event.Payload.Repo, event.Payload.PullRequests)
			}
		}
	})
}

// TestAHeadsReadKeepsTwoRepositoriesThatShareANumberAndAHead: ACME-1 holds #70 of acme/widgets
// and #70 of acme/gadgets, open at one head with equal read and event times. The settler
// publishes the states of each repository at that head: one event for each check at each. The
// heads read's own half is delivery's test of the same name. It fails at main, which has no
// settler; without the repository in the heads read's `distinct on`, one repository publishes
// nothing.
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

// TestHeadsAttributedToPicksOneWinnerAcrossTwoOldNames: acme/a and acme/b are both old names of
// acme/tools, and no row is stored under acme/tools yet: acme/a#70 is open at one head and
// acme/b#70 at another. The settler publishes the states of acme/a's row alone, the one the CI
// reconcile and the marks read too, at (acme/tools, its head). The heads read's own half is
// delivery's test of the same name. It fails at main, which has no settler.
func TestHeadsAttributedToPicksOneWinnerAcrossTwoOldNames(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, checkStatesTwoChecks, checkStatesRigOptions{pairs: []store.RepoRename{
		{From: "acme/a", To: "acme/tools"}, {From: "acme/b", To: "acme/tools"},
	}})
	writeHead(t, rig.database, "acme/a", 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, "acme/b", 70, eachHeadH2, "open", rig.issue)
	events := settleOwed(t, rig)
	wantEventSet(t, "acme/a#70 at H1 and acme/b#70 at H2", events, stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	for _, event := range events {
		if event.Payload.Repo != "acme/tools" || !slices.Equal(event.Payload.PullRequests, []int{70}) {
			t.Fatalf("the event %s names %s and %v, want acme/tools and [70]", event.line(), event.Payload.Repo, event.Payload.PullRequests)
		}
	}
}
