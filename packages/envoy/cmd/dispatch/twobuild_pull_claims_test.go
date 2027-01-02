//go:build twobuild && testhooks

package main

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

const pullClaimsUnlikeTheWords = `
	select coalesce(string_agg(format('#%s is stored with %s, and its words give %s', i.number, i.item_claim_issue_keys, c.issue_keys), E'\n' order by i.number), '')
	from pull_request_items i cross join lateral settled_pull_request_item_claims(i.repo, i.number) c
	where (i.item_claim_issue_keys, i.item_claims_unread, i.item_own_claimed, i.item_words_unread, i.unfound_issue_keys, i.cited_addresses)
		is distinct from (c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys, c.cited_addresses)`

const pullsNotClaimedByTheirIssue = `
	select coalesce(string_agg(format('#%s by %s', named.number, named.issue), ', ' order by named.number), '')
	from unnest($2::int[], $3::text[]) named(number, issue)
	where not exists (select from pull_request_items i where i.repo = $1 and i.number = named.number and named.issue = any(i.item_claim_issue_keys))`

type pullClaimsRoll struct {
	*pullsRoll
	named             []string
	longest, slowPush time.Duration
}

func TestTwoBuildsKeepTheClaimsOfAPullRequest(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		r := &pullClaimsRoll{pullsRoll: newPullsRoll(t, earlier, time.Hour)}
		old := r.serve(r.startPrevious(t, r.env))
		old.createProject(t, "ACME", "Acme")
		r.deadlocks = rollDeadlocks(t, r.database)

		r.round(t, old)
		page := lanePage(t)
		step := startLaneMigrate(t, r.executable, r.databaseURL(t), page, nil)
		for migrating := true; migrating; {
			select {
			case <-step.Exited:
				migrating = false
			default:
			}
			r.round(t, old)
		}
		requireLaneMigrate(t, r.database, page, step)
		t.Logf("the older build took %d rounds of writes before and beside the migrations", len(r.named))
		for at, issue := range r.named {
			r.push(t, at+1, "synchronize", issue)
		}
		r.require(t, "the older build had written each pull request again after the migrations")

		current := r.serve(r.startCurrent(t, r.env))
		for _, process := range []*dispatchProcess{old, current, old, current} {
			r.round(t, process)
		}
		r.require(t, "both builds ran")

		stop(t, old)
		r.round(t, current)
		old = r.serve(r.startPrevious(t, r.env))
		stop(t, current)
		r.round(t, old)
		current = r.serve(r.startCurrent(t, r.env))
		stop(t, old)
		r.round(t, current)
		r.require(t, "the newer build came back after the older one had run alone")
		t.Logf("the longest write of an issue took %s, and the longest wait until a build had taken a push %s", r.longest, r.slowPush)
		if r.longest > rollWriteWithin {
			t.Errorf("a write of an issue took %s, want %s at most", r.longest, rollWriteWithin)
		}

		stop(t, current)
		r.requireNoErrors(t)
	})
}

func (r *pullClaimsRoll) round(t *testing.T, process *dispatchProcess) {
	t.Helper()
	number := len(r.named) + 1
	issue := fmt.Sprintf("ACME-%d", number)
	r.push(t, number, "opened", issue)
	if number > 1 {
		r.push(t, number-1, "synchronize", issue)
		r.named[number-2] = issue
	}
	r.named = append(r.named, issue)
	r.timed(func() {
		if made, _ := process.createIssueIn(t, "ACME", "The work", "The work."); made != issue {
			t.Fatalf("the new issue is %s, want %s", made, issue)
		}
	})
	changes := []map[string]string{{"repo": fmt.Sprintf("acme/elsewhere-%d", number)}}
	if number > 1 {
		changes = append(changes, map[string]string{"parent": "ACME-1"})
	}
	for _, change := range changes {
		r.timed(func() {
			process.call(t, http.MethodPatch, "/api/v1/issues/"+issue, jsonBody(t, change), http.StatusOK)
		})
	}
}

func (r *pullClaimsRoll) timed(write func()) {
	began := time.Now()
	write()
	r.longest = max(r.longest, time.Since(began))
}

func (r *pullClaimsRoll) push(t *testing.T, number int, action, issue string) {
	t.Helper()
	began := time.Now()
	r.send(t, pullEvent{number: number, action: action, head: fmt.Sprintf("%040x", r.sent+1), title: issue + ": the work", message: "the work\n\nIssue: " + issue})
	r.slowPush = max(r.slowPush, time.Since(began))
}

func (r *pullClaimsRoll) require(t *testing.T, when string) {
	t.Helper()
	if err := r.database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatalf("once %s: settle the marks: %v", when, err)
	}
	numbers := make([]int, len(r.named))
	for at := range numbers {
		numbers[at] = at + 1
	}
	var unlike, unclaimed string
	if err := r.database.Pool.QueryRow(t.Context(), pullClaimsUnlikeTheWords).Scan(&unlike); err != nil {
		t.Fatalf("once %s: compare the stored claims with the words: %v", when, err)
	}
	if err := r.database.Pool.QueryRow(t.Context(), pullsNotClaimedByTheirIssue, windowOffRepo, numbers, r.named).Scan(&unclaimed); err != nil {
		t.Fatalf("once %s: read the claims: %v", when, err)
	}
	if unlike != "" {
		t.Errorf("once %s, the stored claims are not those of the words:\n%s", when, unlike)
	}
	if unclaimed != "" {
		t.Errorf("once %s, the issue that its title names does not claim %s", when, unclaimed)
	}
}
