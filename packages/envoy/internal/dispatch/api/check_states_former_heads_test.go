package api

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// check_states_former_heads_test.go holds the former heads of an issue's open pull requests
// (pull_request_former_heads) as the head writes leave them, the marks those writes add for the
// check states settler (check_states_owed), and what the settler computes and publishes at them:
// which heads a pull request's pushes record as former heads, how its close, merge and reopen end
// them, and how a rename of its repository carries them. Each write goes through the writer the
// intake, the delivery reconcile and the read-through share (delivery.UpsertPullRequestHead), as
// each of them makes it.

// The heads of the cases: whole commits in lower-case hex, none GitHub's zero commit.
var (
	formerA = strings.Repeat("a", 40)
	formerB = strings.Repeat("b", 40)
	formerC = strings.Repeat("c", 40)
	formerD = strings.Repeat("d", 40)
	formerE = strings.Repeat("e", 40)
)

// formerSecond is seconds seconds past 10:00 on 2026-11-21 in UTC: GitHub's updated_at counts
// whole seconds, so each case's seconds are the ones the lifetime rule compares.
func formerSecond(seconds int) time.Time {
	return time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC).Add(time.Duration(seconds) * time.Second)
}

// headWrite is one write of a pull request's head row: a `pull_request` event's copy of the pull
// request (opened, synchronize with the head it replaced in before, reopened, closed, merged,
// labeled), or "read", a read of GitHub such as the delivery reconcile's.
type headWrite struct {
	action, head, before string
	at                   time.Time
}

func pushOf(before, head string, at int) headWrite {
	return headWrite{"synchronize", head, before, formerSecond(at)}
}
func prEventOf(action, head string, at int) headWrite {
	return headWrite{action, head, "", formerSecond(at)}
}

// writeHead writes w for repo's pull request number, credited to issue ("" for nobody) by a read of
// every attribution source, as the writer of that kind makes it (writeHeadOf).
func (r *marksRig) writeHead(t *testing.T, repo string, number int, issue string, w headWrite) {
	t.Helper()
	writeHeadOf(t, r.database, repo, number, issue, w)
}

// writeHeadOf writes w for repo's pull request number on database, credited to issue ("" for
// nobody) by a read of every attribution source, as the writer of that kind makes it
// (delivery.UpsertPullRequestHead): an event's copy where w is an event's, carrying the `before`
// of a push and the reopen of a reopen, and a read of GitHub otherwise.
func writeHeadOf(t *testing.T, database *store.Store, repo string, number int, issue string, w headWrite) {
	t.Helper()
	at, now := w.at, time.Now()
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: w.head, HeadRef: "legion/work", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, Title: "The work", EventAt: &at, CheckedAt: &now,
		FromEvent: w.action != "read", Before: w.before, Reopened: w.action == "reopened",
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource = &issue, "title"
	}
	switch w.action {
	case "closed":
		head.State = "closed"
	case "merged":
		head.State, head.MergeCommitSHA, head.MergedAt = "merged", mergeCommit, &at
	}
	if err := delivery.UpsertPullRequestHead(context.Background(), database.Pool, nil, head); err != nil {
		t.Fatalf("write %s of %s#%d at %.7s: %v", w.action, repo, number, w.head, err)
	}
}

// newSettlingMarksRig is newMarksRig whose issues each hold marksVerification as their
// Verification document, with a settler built of the deps of a second server on its database
// (newSettlerServer), settled once, so the first settle a case runs is of its own writes.
func newSettlingMarksRig(t *testing.T, issues int) *marksRig {
	t.Helper()
	r := newMarksRig(t, issues)
	for n := 1; n <= issues; n++ {
		uploadDocument(t, r.handler, fmt.Sprintf("/api/v1/issues/%s-%d", marksProject, n), "verification.md", marksVerification)
	}
	awaitSettledDocuments(t, r.database)
	served, _ := newSettlerServer(t, r.database, settlerServerOptions{})
	callers, err := r.database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := callers.For("check states")
	if err != nil {
		t.Fatalf("reserve a lease connection for the settler: %v", err)
	}
	r.settler = newCheckStatesSettler(served.deps, leases, checkStatesTestSchedule, checkStatesHooks{})
	r.settle(t)
	return r
}

// settle runs the rig's settler until no mark is due and answers the events it published.
func (r *marksRig) settle(t *testing.T) []checkStatesEvent {
	t.Helper()
	return settleOwedBy(t, r.database, r.settler)
}

// subjects is each head a fresh compute of issue's states holds, as commit, with the pull requests
// at it or that were at it.
func (r *marksRig) subjects(t *testing.T, issue string) map[string][]int {
	t.Helper()
	computed, err := r.settler.compute(store.WithTransactionTracking(t.Context()), issue)
	if err != nil {
		t.Fatalf("compute the states of %s: %v", issue, err)
	}
	subjects := map[string][]int{}
	for _, head := range computed.heads {
		subjects[head.head] = head.pullRequests
	}
	return subjects
}

// requireSubjects fails the test unless the heads of issue a fresh compute holds are exactly
// want, each a commit of repo with its pull requests, and the settler holds a published set of
// checks at each of them and at no other head: the settle that ran last published there.
func (r *marksRig) requireSubjects(t *testing.T, step, issue, repo string, want map[string][]int) {
	t.Helper()
	got := r.subjects(t, issue)
	if !maps.EqualFunc(got, want, slices.Equal[[]int]) {
		t.Fatalf("after %s, %s's heads are %v, want %v", step, issue, abbreviatedSubjects(got), abbreviatedSubjects(want))
	}
	heads := []string{}
	for head := range want {
		heads = append(heads, repo+"@"+head)
	}
	slices.Sort(heads)
	if published := publishedHeads(t, r.database, issue); !slices.Equal(append([]string{}, published...), heads) {
		t.Fatalf("after %s, %s's published heads are %v, want %v", step, issue, published, heads)
	}
}

// abbreviatedSubjects is subjects with each commit cut to seven characters, for a failure's
// message.
func abbreviatedSubjects(subjects map[string][]int) map[string][]int {
	short := map[string][]int{}
	for head, numbers := range subjects {
		short[head[:min(7, len(head))]] = numbers
	}
	return short
}

// formerHeadsOf is the former heads of repo's pull request number, under any case of repo, each
// as its commit, in order.
func (r *marksRig) formerHeadsOf(t *testing.T, repo string, number int) []string {
	t.Helper()
	var heads []string
	for _, held := range r.formerHeads(t) {
		key, sha, _ := strings.Cut(held, "@")
		if strings.EqualFold(key, repo+"#"+strconv.Itoa(number)) {
			heads = append(heads, sha)
		}
	}
	slices.Sort(heads)
	return heads
}

// headOf is the state and head of the one row of repo's pull request number.
func (r *marksRig) headOf(t *testing.T, repo string, number int) (state, head string) {
	t.Helper()
	if err := r.database.Pool.QueryRow(context.Background(),
		`select state, head_sha from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&state, &head); err != nil {
		t.Fatalf("read the row of %s#%d: %v", repo, number, err)
	}
	return state, head
}

// requireFormerHeads fails the test unless repo's pull request number holds exactly the former
// heads want, in any order.
func (r *marksRig) requireFormerHeads(t *testing.T, step string, repo string, number int, want ...string) {
	t.Helper()
	want = slices.Clone(want)
	slices.Sort(want)
	if got := r.formerHeadsOf(t, repo, number); !slices.Equal(got, want) {
		t.Fatalf("after %s, %s#%d holds the former heads %v, want %v", step, repo, number, abbreviated(got), abbreviated(want))
	}
}

// requireHead fails the test unless repo's pull request number is in state at head.
func (r *marksRig) requireHead(t *testing.T, step string, repo string, number int, state, head string) {
	t.Helper()
	if gotState, gotHead := r.headOf(t, repo, number); gotState != state || gotHead != head {
		t.Fatalf("after %s, %s#%d is %s at %.7s, want %s at %.7s", step, repo, number, gotState, gotHead, state, head)
	}
}

// abbreviated is commits as their first seven characters, for a failure's message.
func abbreviated(commits []string) []string {
	short := make([]string, len(commits))
	for index, commit := range commits {
		short[index] = commit[:min(7, len(commit))]
	}
	return short
}

// TestAFormerHeadIsAHeadAPushEventNamed holds which heads become former heads of an open pull
// request (D2 of INFRA-7090): the head a delivered `synchronize` names as its `before`, and nothing
// else. A push records its `before` and not the head stored before it; a push delivered after the
// delivery reconcile learned a newer head records its `before` alone, and the push's own head is
// never one; a same-second force push back keeps both heads it replaced, also once the reconcile
// reads the head back; a duplicate delivery records once and marks nothing more; a head the
// reconcile learns records none; a force push back to a head leaves that head both the open head
// and one former head; and a result's commit alone makes none. Each record of a former head marks
// the pull request's issue, and the settler computes and publishes the issue's states at exactly
// the open head and the former heads, a head both being one subject. Each case runs in a rig of
// its own, so no case's heads are another's. Each fails at main, where no write records a former
// head and no settler publishes.
func TestAFormerHeadIsAHeadAPushEventNamed(t *testing.T) {
	t.Parallel()
	const repo = marksOwnRepo

	t.Run("a push records its before and not the head stored before it", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 70, "ACME-1", prEventOf("opened", formerA, 0))
		r.settle(t)
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 70, "ACME-1", pushOf(formerB, formerC, 10))
		r.requireFormerHeads(t, "a push from B to C over A", repo, 70, formerB)
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, nil)
		events := r.settle(t)
		wantEventSet(t, "a push from B to C over A", events,
			stateWant{"k1", formerB, "no", "no_result"}, stateWant{"k2", formerB, "no", "no_result"},
			stateWant{"k1", formerC, "no", "no_result"}, stateWant{"k2", formerC, "no", "no_result"})
		r.requireSubjects(t, "a push from B to C over A", "ACME-1", repo, map[string][]int{formerB: {70}, formerC: {70}})
	})

	t.Run("a late push after the reconcile learned a newer head records its before alone", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 71, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 71, "ACME-1", prEventOf("read", formerC, 20))
		r.writeHead(t, repo, 71, "ACME-1", pushOf(formerA, formerB, 10))
		r.requireFormerHeads(t, "the late push from A to B", repo, 71, formerA)
		r.requireHead(t, "the late push from A to B", repo, 71, "open", formerC)
		r.settle(t)
		r.requireSubjects(t, "the late push from A to B", "ACME-1", repo, map[string][]int{formerA: {71}, formerC: {71}})
	})

	t.Run("a same-second force push back keeps both heads it replaced", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 72, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 72, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 72, "ACME-1", pushOf(formerB, formerA, 10))
		r.requireFormerHeads(t, "the push back", repo, 72, formerA, formerB)
		r.requireHead(t, "the push back", repo, 72, "open", formerB)
		events := r.settle(t)
		if at := eventsAt(events, repo, formerB); len(at) != 2 {
			t.Fatalf("the push back published %v at B, want one event of each check: B, the open head and a former head, is one subject", eventLines(at))
		}
		r.requireSubjects(t, "the push back", "ACME-1", repo, map[string][]int{formerA: {72}, formerB: {72}})
		r.writeHead(t, repo, 72, "ACME-1", prEventOf("read", formerA, 20))
		r.requireFormerHeads(t, "the reconcile's read of A", repo, 72, formerA, formerB)
		r.requireHead(t, "the reconcile's read of A", repo, 72, "open", formerA)
		r.settle(t)
		eachHeadResult(t, r.handler, "ACME-1", "k1", "tester", "fail", formerB)
		wantEvents(t, "a tester's fail at B once the reconcile read A", r.settle(t), stateWant{"k1", formerB, "no", "fail"})
	})

	t.Run("a duplicate delivery records once and marks nothing more", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 73, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 73, "ACME-1", pushOf(formerA, formerB, 10))
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 73, "ACME-1", pushOf(formerA, formerB, 10))
		r.requireFormerHeads(t, "the push delivered twice", repo, 73, formerA)
		requireMarks(t, marksAfter(t, r.database, before), nil, []string{"ACME-1"})
	})

	t.Run("a head the reconcile learns records no former head", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 74, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 74, "ACME-1", prEventOf("read", formerC, 20))
		r.requireFormerHeads(t, "the reconcile's move from A to C", repo, 74)
		r.settle(t)
		eachHeadResult(t, r.handler, "ACME-1", "k1", "tester", "fail", formerA)
		if events := r.settle(t); len(events) != 0 {
			t.Fatalf("a result at A, which no push named, published %v, want nothing", eventLines(events))
		}
		r.requireSubjects(t, "a result at A", "ACME-1", repo, map[string][]int{formerC: {74}})
	})

	t.Run("a force push back to a head leaves it the open head and one former head", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 75, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 75, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 75, "ACME-1", pushOf(formerB, formerA, 20))
		r.requireFormerHeads(t, "the push back to A", repo, 75, formerA, formerB)
		r.requireHead(t, "the push back to A", repo, 75, "open", formerA)
		events := r.settle(t)
		wantEventSet(t, "the push back to A", eventsAt(events, repo, formerA),
			stateWant{"k1", formerA, "no", "no_result"}, stateWant{"k2", formerA, "no", "no_result"})
		r.requireSubjects(t, "the push back to A", "ACME-1", repo, map[string][]int{formerA: {75}, formerB: {75}})
	})

	t.Run("a result's commit alone makes no former head", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 76, "ACME-1", prEventOf("opened", formerD, 0))
		r.storedPass(t, "ACME-1", repo)
		if heads := r.formerHeads(t); slices.ContainsFunc(heads, func(held string) bool { return strings.HasSuffix(held, "@"+headCommit) }) {
			t.Fatalf("the former heads are %v, want none at %.7s, the commit of a result no push named", heads, headCommit)
		}
		if at := eventsAt(r.settle(t), repo, headCommit); len(at) != 0 {
			t.Fatalf("a result at a commit no event named published %v, want nothing", eventLines(at))
		}
		r.requireSubjects(t, "a result at a commit no event named", "ACME-1", repo, map[string][]int{formerD: {76}})
	})
}

// TestAPullRequestsFormerHeadsEndWithItsOpenLifetime holds the end of a pull request's former
// heads to its open lifetime (D2 of INFRA-7090): a merge and a close end them, a reopen ends those
// of the lifetime before it, and a push belongs to the lifetime only when it is strictly after the
// later of the close and the reopen, in whatever order the events arrive. A reopen that ends a
// former head another pull request's open head shares marks the issue from the reopen alone, and a
// close of a pull request an issue links marks that issue; each publishes the head's new state
// from that write alone. The settler computes and publishes states at exactly the heads each
// write leaves. Each case runs in a rig of its own. Each fails at main, where no write records a
// former head or bounds a lifetime, and no settler publishes.
func TestAPullRequestsFormerHeadsEndWithItsOpenLifetime(t *testing.T) {
	t.Parallel()
	const repo = marksOwnRepo

	t.Run("a merge ends them", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 80, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 80, "ACME-1", pushOf(formerA, formerB, 10))
		r.settle(t)
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 80, "ACME-1", prEventOf("merged", formerB, 20))
		r.requireFormerHeads(t, "the merge", repo, 80)
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, nil)
		r.settle(t)
		r.requireSubjects(t, "the merge", "ACME-1", repo, map[string][]int{})
	})

	t.Run("a close and a reopen end the old lifetime's, and a delayed push from before them restores none", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 81, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 81, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 81, "ACME-1", prEventOf("closed", formerB, 20))
		r.requireFormerHeads(t, "the close", repo, 81)
		r.writeHead(t, repo, 81, "ACME-1", prEventOf("reopened", formerB, 30))
		r.writeHead(t, repo, 81, "ACME-1", pushOf(formerB, formerC, 15))
		r.requireFormerHeads(t, "the reopen and the delayed push", repo, 81)
		r.requireHead(t, "the reopen and the delayed push", repo, 81, "open", formerB)
		r.settle(t)
		r.requireSubjects(t, "the reopen and the delayed push", "ACME-1", repo, map[string][]int{formerB: {81}})
	})

	t.Run("a reopen delivered before its close ends them and the late close leaves the pull request open", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 82, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 82, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 82, "ACME-1", prEventOf("reopened", formerB, 30))
		r.requireFormerHeads(t, "the reopen", repo, 82)
		r.writeHead(t, repo, 82, "ACME-1", prEventOf("closed", formerB, 20))
		r.requireHead(t, "the late close", repo, 82, "open", formerB)
		r.requireFormerHeads(t, "the late close", repo, 82)
		r.settle(t)
		r.requireSubjects(t, "the late close", "ACME-1", repo, map[string][]int{formerB: {82}})
	})

	t.Run("a close delivered after a later push keeps that push's former head alone", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 83, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 83, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 83, "ACME-1", pushOf(formerC, formerD, 30))
		r.writeHead(t, repo, 83, "ACME-1", prEventOf("closed", formerB, 20))
		r.requireHead(t, "the late close", repo, 83, "open", formerD)
		r.requireFormerHeads(t, "the late close", repo, 83, formerC)
		var closedAt time.Time
		if err := r.database.Pool.QueryRow(context.Background(),
			`select closed_at from pull_request_heads where repo = $1 and number = 83`, repo).Scan(&closedAt); err != nil || !closedAt.Equal(formerSecond(20)) {
			t.Fatalf("%s#83's closed_at = %v, %v; want %s, the late close's", repo, closedAt, err, formerSecond(20))
		}
		r.settle(t)
		eachHeadResult(t, r.handler, "ACME-1", "k1", "tester", "fail", formerA)
		if events := r.settle(t); len(events) != 0 {
			t.Fatalf("a result at A, of the lifetime before the close, published %v, want nothing", eventLines(events))
		}
		eachHeadResult(t, r.handler, "ACME-1", "k1", "tester", "fail", formerC)
		wantEvents(t, "a result at C", r.settle(t), stateWant{"k1", formerC, "no", "fail"})
	})

	t.Run("a reopen of an open pull request that ends a shared former head marks the issue", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 84, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 84, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 85, "ACME-1", prEventOf("opened", formerA, 0))
		r.requireFormerHeads(t, "the push of #84", repo, 84, formerA)
		r.settle(t)
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 84, "ACME-1", prEventOf("reopened", formerB, 40))
		r.requireFormerHeads(t, "the reopen of #84", repo, 84)
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, []string{"ACME-2"})
		r.settle(t)
		r.requireSubjects(t, "the reopen of #84", "ACME-1", repo, map[string][]int{formerA: {85}, formerB: {84}})
		// The state at A moves from the reopen alone where only #84's CI record proved it there:
		// TestALinkedIssuePublishesBeforeTheRenamePassRewritesTheHeadRow holds that with k3.
	})

	t.Run("a close of a linked pull request at a shared head marks the linking issue", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/86")
		r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/87")
		r.writeHead(t, marksLinkedRepo, 86, "", prEventOf("opened", formerA, 0))
		r.writeHead(t, marksLinkedRepo, 87, "", prEventOf("opened", formerA, 0))
		r.settle(t)
		r.requireSubjects(t, "the two linked pull requests at A", "ACME-2", marksLinkedRepo, map[string][]int{formerA: {86, 87}})
		before := lastMark(t, r.database)
		r.writeHead(t, marksLinkedRepo, 86, "", prEventOf("closed", formerA, 10))
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-2"}, []string{"ACME-1"})
		r.requireHead(t, "the close of #86", marksLinkedRepo, 87, "open", formerA)
		r.settle(t)
		r.requireSubjects(t, "the close of #86", "ACME-2", marksLinkedRepo, map[string][]int{formerA: {87}})
	})

	t.Run("a push after the reopen delivered before it, and a delayed push after it, keep both", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 88, "ACME-1", prEventOf("opened", formerB, 0))
		r.writeHead(t, repo, 88, "ACME-1", prEventOf("closed", formerB, 5))
		r.writeHead(t, repo, 88, "ACME-1", pushOf(formerC, formerD, 12))
		r.writeHead(t, repo, 88, "ACME-1", prEventOf("reopened", formerB, 10))
		r.writeHead(t, repo, 88, "ACME-1", pushOf(formerB, formerC, 11))
		r.writeHead(t, repo, 88, "ACME-1", pushOf(formerA, formerB, 3))
		r.requireFormerHeads(t, "the pushes after the reopen and one before the close", repo, 88, formerB, formerC)
		r.requireHead(t, "the pushes", repo, 88, "open", formerD)
		r.settle(t)
		eachHeadResult(t, r.handler, "ACME-1", "k1", "tester", "fail", formerB)
		wantEvents(t, "a result at B", r.settle(t), stateWant{"k1", formerB, "no", "fail"})
		eachHeadResult(t, r.handler, "ACME-1", "k1", "tester", "fail", formerA)
		if events := r.settle(t); len(events) != 0 {
			t.Fatalf("a result at A, the pre-close push's before, published %v, want nothing", eventLines(events))
		}
	})

	t.Run("decision B's cases", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 89, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 89, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 89, "ACME-1", prEventOf("closed", formerB, 10))
		r.writeHead(t, repo, 89, "ACME-1", prEventOf("reopened", formerB, 10))
		r.requireFormerHeads(t, "a push, the close and the reopen of one second", repo, 89)

		r.writeHead(t, repo, 90, "ACME-1", prEventOf("opened", formerB, 0))
		r.writeHead(t, repo, 90, "ACME-1", prEventOf("reopened", formerB, 10))
		r.writeHead(t, repo, 90, "ACME-1", pushOf(formerB, formerC, 10))
		r.writeHead(t, repo, 90, "ACME-1", prEventOf("closed", formerB, 10))
		r.requireFormerHeads(t, "a push in the reopen's own second", repo, 90)
		r.requireHead(t, "a push in the reopen's own second", repo, 90, "open", formerC)

		r.writeHead(t, repo, 91, "ACME-1", prEventOf("opened", formerB, 0))
		r.writeHead(t, repo, 91, "ACME-1", prEventOf("closed", formerB, 5))
		r.writeHead(t, repo, 91, "ACME-1", prEventOf("reopened", formerB, 10))
		r.writeHead(t, repo, 91, "ACME-1", pushOf(formerB, formerC, 11))
		r.requireFormerHeads(t, "a push a second after the reopen", repo, 91, formerB)

		r.writeHead(t, repo, 92, "ACME-1", prEventOf("opened", formerB, 10))
		r.writeHead(t, repo, 92, "ACME-1", pushOf(formerB, formerC, 10))
		r.requireFormerHeads(t, "opened and a push of one second", repo, 92, formerB)
		r.settle(t)
		// #89 is at B with no former head, #90 at C with none, and #91 and #92 at C with B former.
		r.requireSubjects(t, "decision B's cases", "ACME-1", repo, map[string][]int{formerB: {89, 91, 92}, formerC: {90, 91, 92}})
	})

	t.Run("a move of the pull request to another issue marks both", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 93, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 93, "ACME-1", pushOf(formerA, formerB, 10))
		r.settle(t)
		r.requireSubjects(t, "the push", "ACME-1", repo, map[string][]int{formerA: {93}, formerB: {93}})
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 93, "ACME-2", prEventOf("read", formerB, 20))
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1", "ACME-2"}, nil)
		r.requireFormerHeads(t, "the move", repo, 93, formerA)
		events := r.settle(t)
		r.requireSubjects(t, "the move", "ACME-1", repo, map[string][]int{})
		r.requireSubjects(t, "the move", "ACME-2", repo, map[string][]int{formerA: {93}, formerB: {93}})
		for _, event := range events {
			if event.Issue != "ACME-2" {
				t.Fatalf("the move published %s on %s, want ACME-2's states alone", event.line(), event.Issue)
			}
		}
	})

	t.Run("of two pull requests at one head, the one that stays open keeps it", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 94, "ACME-1", prEventOf("opened", formerE, 0))
		r.writeHead(t, repo, 94, "ACME-1", pushOf(formerE, formerA, 10))
		r.writeHead(t, repo, 95, "ACME-1", prEventOf("opened", formerA, 0))
		r.settle(t)
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 94, "ACME-1", prEventOf("closed", formerA, 20))
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, nil)
		r.requireFormerHeads(t, "the close of #94", repo, 94)
		r.requireHead(t, "the close of #94", repo, 95, "open", formerA)
		r.settle(t)
		r.requireSubjects(t, "the close of #94", "ACME-1", repo, map[string][]int{formerA: {95}})
	})

	t.Run("a reopen that ends a shared former head publishes its new state from the reopen alone", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		owner, name, _ := strings.Cut(ciJobRepository, "/")
		writeHeadOf(t, rig.database, ciJobRepository, 70, rig.issue, prEventOf("opened", eachHeadH1, 0))
		writeHeadOf(t, rig.database, ciJobRepository, 70, rig.issue, pushOf(eachHeadH1, eachHeadH2, 10))
		writeHeadOf(t, rig.database, ciJobRepository, 71, rig.issue, prEventOf("opened", eachHeadH1, 0))
		rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 700, "completed", "success", "2026-11-21T10:00:05Z")
		if at := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1); len(at) != 1 || at[0].state() != "yes" || !slices.Equal(at[0].Payload.PullRequests, []int{70, 71}) {
			t.Fatalf("k3 at H1, which #70's record alone proves, published %v, want yes naming [70 71]", eventLines(at))
		}
		writeHeadOf(t, rig.database, ciJobRepository, 70, rig.issue, prEventOf("reopened", eachHeadH2, 40))
		events := settleOwed(t, rig)
		wantEvents(t, "the reopen of #70 at H2", events, stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
		if !slices.Equal(events[0].Payload.PullRequests, []int{71}) {
			t.Fatalf("k3 at H1 after the reopen names %v, want [71]", events[0].Payload.PullRequests)
		}
	})

	t.Run("a close of a linked pull request at a shared head publishes its new state from the close alone", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		const linked = "acme/gadgets"
		for _, number := range []int{70, 71} {
			rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
				rig.issue, "https://github.com/"+linked+"/pull/"+strconv.Itoa(number))
			writeHeadOf(t, rig.database, linked, number, "", prEventOf("opened", eachHeadH1, 0))
		}
		rig.ci.webhook("acme", "gadgets", 70, eachHeadH1, checkStatesJob, 700, "completed", "success", "2026-11-21T10:00:05Z")
		if at := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1); len(at) != 1 || at[0].state() != "yes" {
			t.Fatalf("k3 at H1, which #70's record alone proves, published %v, want yes", eventLines(at))
		}
		writeHeadOf(t, rig.database, linked, 70, "", prEventOf("closed", eachHeadH1, 10))
		events := settleOwed(t, rig)
		wantEvents(t, "the close of #70 at H1", events, stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
		if events[0].Payload.Repo != linked || !slices.Equal(events[0].Payload.PullRequests, []int{71}) {
			t.Fatalf("k3 at H1 after the close names %s %v, want %s [71]", events[0].Payload.Repo, events[0].Payload.PullRequests, linked)
		}
	})
}

// wantNoStateAt fails the test where the settler still holds a published set of checks, or a
// state of any of checks, at head of repo on issue.
func wantNoStateAt(t *testing.T, what string, database *store.Store, issue, repo, head string, checks ...string) {
	t.Helper()
	if holdsPublishedSet(t, database, issue, repo, head) {
		t.Fatalf("%s: a set of checks at %.7s of %s is still published", what, head, repo)
	}
	for _, check := range checks {
		if _, held := publishedRow(t, database, issue, repo, head, check); held {
			t.Fatalf("%s: the state of %s at %.7s of %s is still published", what, check, head, repo)
		}
	}
}

// TestAFormerHeadOfAnOpenPullRequestKeepsItsStates: #70 moves from H1 to H2 while the tester tests
// H1, and the tester's results at H1 still publish its states there.
//
// In the first case the implementer passes k1 and k2 at H1, a push moves #70 to H2, and the tester
// records a fail of k2 at H1: one event, naming #70, k2 at H1 unknown for pass_and_fail, the state
// of a commit holding a pass and a fail, as at an open head. Its retraction publishes k2 at H1
// back to yes. Once #70 is closed no state of H1 or H2 is published any more, and a later result
// at H1 publishes nothing. In the second case nobody passed before the move, and the tester's
// passes of k1 and k2 at H1 after it publish yes at H1, from the tester. In the third, H1's record
// holds k3's run in progress when #70 moves; the run at H2 concludes with success, and k3 at H2 is
// published yes while k3 at H1 stays no for not_completed: a later head's result never counts at a
// former head. One pass of the CI reconcile then asks GitHub nothing about H1 and leaves its
// record as it was, since H1 is no open pull request's head. It fails at main, where no settler
// keeps a former head.
//
// With the delivery intake and the listener running, the rows after them hold the CI reconcile to
// the former head too:
//
//   - 3, with verification on: the move reaches the intake, a read request of H1 is written after
//     it, and the listener's settlement of the verified success at H2 marks ACME-1. One pass and
//     the verify passes delete the read request unread, ask neither stand-in anything about H1
//     and leave its record as it was, and k3 at H2 is yes while k3 at H1 stays no.
//   - 3b: a move that commits while a pass reads another head it listed before H1 (i), or while a
//     pass's, a read request's or a verify request's read of H1 waits on GitHub (ii), leaves H1's
//     record as it was and H1 unverified; a move that comes while the pass writes what it read of
//     H1 waits for that write to end (iii).
//   - 4: H1's record holds job A's run in progress and no run of job B, whose success only GitHub
//     holds, when #70 moves. Job A's late success at H1 is published yes, with verification off
//     (the listener's settlement marks ACME-1) and on (the verify pass marks ACME-1 and deletes the
//     request, verifying nothing), while k4 stays no, absent, with no request about H1.
//   - 5a: the record of the former head H1, published yes, expires with no other write: the mark
//     the settler scheduled at its expiry plus a second publishes k3 at H1 unknown for read_failed.
//   - 5b: #70, moved away from H1, holds k3's success there in a key that expires before the key of
//     #71, open at H1, which holds another job: the settler schedules a mark at #70's key's expiry,
//     and once it expires k3 at H1 is no longer yes.
func TestAFormerHeadOfAnOpenPullRequestKeepsItsStates(t *testing.T) {
	// Not parallel: rows 5a and 5b must read their records before ciShortTTL.
	// Every child calls t.Parallel() first and runs only beside this parent's other children.
	t.Run("a fail at the tested head after a move", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
		wantEventSet(t, "#70 opens at H1", settleOwed(t, rig),
			stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
		eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
		eachHeadResult(t, rig.handler, rig.issue, "k2", "implementer", "pass", eachHeadH1)
		wantEventSet(t, "the implementer's passes at H1", settleOwed(t, rig),
			stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k2", eachHeadH1, "yes", ""})
		pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
		wantEventSet(t, "#70 moves to H2", settleOwed(t, rig),
			stateWant{"k1", eachHeadH2, "no", "no_result"}, stateWant{"k2", eachHeadH2, "no", "no_result"})

		fail := eachHeadResult(t, rig.handler, rig.issue, "k2", "tester", "fail", eachHeadH1)
		events := settleOwed(t, rig)
		wantEvents(t, "the tester's fail of k2 at H1 after the move", events, stateWant{"k2", eachHeadH1, "unknown", "pass_and_fail"})
		if !slices.Equal(events[0].Payload.PullRequests, []int{70}) || !slices.Equal(events[0].Payload.Checks, []string{"k1", "k2"}) {
			t.Fatalf("the state of k2 at H1 names the pull requests %v and the checks %v, want [70] and [k1 k2]",
				events[0].Payload.PullRequests, events[0].Payload.Checks)
		}
		wantPublishedIsComputed(t, "the tester's fail of k2 at H1", rig, "k2", eachHeadH1)

		if retracted := retractAsPerson(t, rig.handler, fail, "The run was against the wrong build."); retracted.Code != 201 {
			t.Fatalf("retract the tester's fail: status=%d body=%s", retracted.Code, retracted.Body.String())
		}
		wantEvents(t, "the tester's fail retracted", settleOwed(t, rig), stateWant{"k2", eachHeadH1, "yes", ""})

		writeHeadOf(t, rig.database, ciJobRepository, 70, rig.issue, prEventOf("closed", eachHeadH2, 20))
		if events := settleOwed(t, rig); len(events) != 0 {
			t.Fatalf("#70 closed: the settler published %v, want nothing", eventLines(events))
		}
		wantNoStateAt(t, "#70 closed", rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1", "k2")
		wantNoStateAt(t, "#70 closed", rig.database, rig.issue, ciJobRepository, eachHeadH2, "k1", "k2")
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
		if events := settleOwed(t, rig); len(events) != 0 {
			t.Fatalf("a fail at H1 after #70 closed: the settler published %v, want nothing", eventLines(events))
		}
		wantNoStateAt(t, "a fail at H1 after #70 closed", rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1")
	})
	t.Run("passes at the tested head after a move", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
		wantEventSet(t, "#70 opens at H1", settleOwed(t, rig),
			stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
		pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
		wantEventSet(t, "#70 moves to H2", settleOwed(t, rig),
			stateWant{"k1", eachHeadH2, "no", "no_result"}, stateWant{"k2", eachHeadH2, "no", "no_result"})

		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		eachHeadResult(t, rig.handler, rig.issue, "k2", "tester", "pass", eachHeadH1)
		events := settleOwed(t, rig)
		wantEventSet(t, "the tester's passes at H1 after the move", events,
			stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k2", eachHeadH1, "yes", ""})
		for _, event := range events {
			if !slices.Equal(event.Payload.Roles, []string{"tester"}) {
				t.Fatalf("the state %s names the roles %v, want [tester]", event.line(), event.Payload.Roles)
			}
		}
	})
	t.Run("a run at the tested head that never ends after a move", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		owner, name, _ := strings.Cut(ciJobRepository, "/")
		rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 701, "in_progress", "", "")
		pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
		if at := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1); len(at) != 1 || at[0].state() != "no" || at[0].Payload.CICase != ciCaseNotCompleted {
			t.Fatalf("k3 at H1 while its run goes on: %v, want no for %s", eventLines(at), ciCaseNotCompleted)
		}
		pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
		settleOwed(t, rig)
		rig.ci.webhook(owner, name, 70, eachHeadH2, checkStatesJob, 702, "completed", "success", "2026-11-21T10:00:20Z")
		rig.owe(t, rig.issue)
		events := settleOwed(t, rig)
		wantEvents(t, "the run at H2 concludes", events, stateWant{"k3", eachHeadH2, "yes", ""})
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k3"); !held || row.state != "no" || row.ciCase != ciCaseNotCompleted {
			t.Fatalf("k3 at H1 after the run at H2 passed is %s/%s (held %v), want no for %s", row.state, row.ciCase, held, ciCaseNotCompleted)
		}

		h1 := rig.ci.revision(owner, name, 70, eachHeadH1)
		standIn, client := newReconcileStandIn(t)
		rig.reconciler(t, client, nil).Pass(t.Context())
		if asked := standIn.askedAbout(eachHeadH1); asked != 0 {
			t.Fatalf("the CI reconcile asked GitHub %d times about H1, which no open pull request is at", asked)
		}
		if after := rig.ci.revision(owner, name, 70, eachHeadH1); after != h1 {
			t.Fatalf("the CI reconcile wrote H1's record (revision %d to %d), which no open pull request is at", h1, after)
		}
		rig.owe(t, rig.issue)
		if at := eventsAt(settleOwed(t, rig), ciJobRepository, eachHeadH1); len(at) != 0 {
			t.Fatalf("after the CI reconcile's pass, H1 published %v, want nothing", eventLines(at))
		}
	})
	t.Run("3 a run at the tested head that never ends after a move, with verification on and a read request", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{ciVerify: true})
		standIn, client := newReconcileStandIn(t)
		rig.record(70, eachHeadH1, checkStatesJob, 701, "in_progress", "")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		rig.ageHead(t, 70)
		rig.startIntake(t, rig.issue)
		rig.awaitAcked(t, rig.pushed(t, 70, eachHeadH1, eachHeadH2, rig.issue, time.Now()), "the intake acknowledging the move to H2")
		settleOwed(t, rig.checkStatesRig)
		h1 := rig.ci.revision(ciSettlementOwner, ciSettlementName, 70, eachHeadH1)
		read := rig.readRequest(t, 70, eachHeadH1)
		standIn.concluded(eachHeadH2, 702, "success")
		rig.record(70, eachHeadH2, checkStatesJob, 702, "completed", "success")
		reconciler := rig.reconciler(t, client, nil)
		reconciler.Pass(t.Context())
		verifyRead(t, reconciler, standIn, eachHeadH2, 0)
		testwait.Until(t, "the read request of H1 deleted", func() (bool, bool) {
			reconciler.Verify(t.Context())
			gone := !rig.ci.holds(read)
			return gone, gone
		})
		rig.awaitSettlement(t, 70, 1)
		wantCISuccess(t, "the verified run at H2", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH2), eachHeadH2)
		if asked := standIn.askedAbout(eachHeadH1); asked != 0 {
			t.Fatalf("the reconcile's stand-in was asked %d times about H1, which no open pull request is at", asked)
		}
		if after := rig.ci.revision(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); after != h1 {
			t.Fatalf("the CI reconcile wrote H1's record (revision %d to %d), want it as it was", h1, after)
		}
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k3"); !held || row.state != "no" || row.ciCase != ciCaseNotCompleted {
			t.Fatalf("k3 at H1 is %s/%s (held %v), want no for %s", row.state, row.ciCase, held, ciCaseNotCompleted)
		}
	})
	t.Run("3b(i) a move while the pass reads a head it listed before H1", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := formerHeadsRig(t, checkStatesRigOptions{})
		writeHead(t, rig.database, ciJobRepository, 69, settledH7, "open", "")
		rig.exec(t, `update pull_request_heads set event_at = now() - interval '1 hour' where repo = $1 and number in (69, 70)`, ciJobRepository)
		arrived, release := standIn.hold(settledH7)
		done := goPass(t, rig.reconciler(t, client, nil))
		awaitClosed(t, "the pass's read of #69", arrived)
		rig.awaitAcked(t, rig.pushed(t, 70, eachHeadH1, eachHeadH2, rig.issue, time.Now()), "the intake acknowledging the move to H2")
		release()
		awaitClosed(t, "the pass to end", done)
		if asked := standIn.askedAbout(eachHeadH1); asked != 0 {
			t.Fatalf("the pass asked GitHub %d times about H1 after the move, want none", asked)
		}
		wantNoRecord(t, rig, 70, eachHeadH1)
	})
	for _, read := range []string{"the pass's", "a read request's", "a verify request's"} {
		t.Run("3b(ii) a move while "+read+" read of H1 waits on GitHub", func(t *testing.T) {
			t.Parallel()
			verify := read == "a verify request's"
			rig, standIn, client := formerHeadsRig(t, checkStatesRigOptions{ciVerify: verify})
			reconciler := rig.reconciler(t, client, nil)
			arrived, release := standIn.hold(eachHeadH1)
			var done <-chan struct{}
			switch read {
			case "the pass's":
				done = goPass(t, reconciler)
			case "a read request's":
				rig.readRequest(t, 70, eachHeadH1)
				done = goVerify(t, reconciler, arrived)
			default:
				rig.record(70, eachHeadH1, checkStatesJob, 701, "completed", "success")
				done = goVerify(t, reconciler, arrived)
			}
			awaitClosed(t, read+" read of H1", arrived)
			rig.awaitAcked(t, rig.pushed(t, 70, eachHeadH1, eachHeadH2, rig.issue, time.Now()), "the intake acknowledging the move to H2")
			release()
			awaitClosed(t, "the read to end", done)
			if !verify {
				wantNoRecord(t, rig, 70, eachHeadH1)
				return
			}
			if st := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); st.VerifiedRev != 0 || st.SettledEmitted {
				t.Fatalf("the verify read of H1 the move overtook left it verified at %d, settled %v; want neither", st.VerifiedRev, st.SettledEmitted)
			}
		})
	}
	t.Run("3b(iii) a move while the pass writes what it read of H1", func(t *testing.T) {
		t.Parallel()
		rig, _, client := formerHeadsRig(t, checkStatesRigOptions{})
		gate := &gatedWriter{entered: make(chan struct{}), release: make(chan struct{})}
		gate.letGo = sync.OnceFunc(func() { close(gate.release) })
		done := goPass(t, rig.reconciler(t, client, gate.wrap))
		testcleanup.Add(t, gate.letGo)
		awaitClosed(t, "the pass's write of H1's record", gate.entered)
		moved := rig.pushed(t, 70, eachHeadH1, eachHeadH2, rig.issue, time.Now())
		testwait.Until(t, "the move waiting on the lock of #70's head", func() (int, bool) {
			waiting := rig.countRows(t, `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory"))
			return waiting, waiting > 0
		})
		if head := rig.headOf(t, 70); head != eachHeadH1 {
			t.Fatalf("#70 is at %.7s while the pass writes what it read of H1, want H1: the move did not wait", head)
		}
		gate.letGo()
		awaitClosed(t, "the pass to end", done)
		rig.awaitAcked(t, moved, "the intake acknowledging the move to H2")
		if head := rig.headOf(t, 70); head != eachHeadH2 {
			t.Fatalf("#70 is at %.7s after the move, want H2", head)
		}
		if st := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); len(st.Checks) == 0 {
			t.Fatalf("the pass's write of H1, made before the move committed, left no record: %+v", st)
		}
	})
	for _, verify := range []bool{false, true} {
		name := "4 job A's late success at a former head, beside job B's run GitHub alone holds"
		if verify {
			name += ", with verification on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCISettlementRigWith(t, checkStatesWithTwoJobs, checkStatesRigOptions{ciVerify: verify})
			standIn, client := newReconcileStandIn(t)
			standIn.set(eachHeadH1, checkRunAnswer(eachHeadH1, checkStatesJob, 901, "completed", "success"),
				checkRunAnswer(eachHeadH1, checkStatesJobB, 902, "completed", "success"))
			rig.record(70, eachHeadH1, checkStatesJob, 901, "in_progress", "")
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			rig.ageHead(t, 70)
			rig.startIntake(t, rig.issue)
			rig.awaitAcked(t, rig.pushed(t, 70, eachHeadH1, eachHeadH2, rig.issue, time.Now()), "the intake acknowledging the move to H2")
			settleOwed(t, rig.checkStatesRig)
			rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
			if verify {
				reconciler := rig.reconciler(t, client, nil)
				verifyKey := "verify." + cistore.Key(ciSettlementOwner, ciSettlementName, "70", eachHeadH1)
				testwait.Until(t, "a verify pass marking "+rig.issue+" for the former head H1", func() (int, bool) {
					reconciler.Verify(t.Context())
					marks := dueMarksHeld(t, rig.database, rig.issue)
					return marks, marks > 0 && !rig.ci.holds(verifyKey)
				})
				if st := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); st.VerifiedRev != 0 {
					t.Fatalf("the verify pass marked the former head H1 verified at %d, want it never verified", st.VerifiedRev)
				}
			} else {
				rig.awaitSettlement(t, 70, 1)
			}
			events := settleOwed(t, rig.checkStatesRig)
			wantCISuccess(t, "job A's late success at H1", eventsOfCheck(events, "k3", eachHeadH1), eachHeadH1)
			if k4 := eventsOfCheck(events, "k4", eachHeadH1); len(k4) != 0 {
				t.Fatalf("job A's success published k4 at H1: %v, want k4 unchanged", eventLines(k4))
			}
			if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k4"); !held || row.state != "no" || row.ciCase != "absent" {
				t.Fatalf("k4 at H1 is published %+v (held %v), want no with CI case absent", row, held)
			}
			if asked := standIn.askedAbout(eachHeadH1); asked != 0 {
				t.Fatalf("the reconcile's stand-in was asked %d times about the former head H1, want none", asked)
			}
		})
	}
	t.Run("5a the record of a published former head expires with no other write", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{ciTTL: ciShortTTL})
		rig.ci.webhook(ciSettlementOwner, ciSettlementName, 70, eachHeadH1, checkStatesJob, 701, "completed", "success", ciRunCompletedAt)
		pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
		wantCISuccess(t, "k3 at H1", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)
		pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
		settleOwed(t, rig)
		wantFutureMark(t, rig, rig.ci.expiresAt(ciSettlementOwner, ciSettlementName, 70, eachHeadH1).Add(time.Second))
		wantEvents(t, "the former head H1 once its record expired", eventsOfCheck(settleWhenDue(t, rig), "k3", eachHeadH1),
			stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	})
	t.Run("5b a former pull request's key expires beside an open one's at the same head", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{ciTTL: ciShortTTL})
		rig.ci.webhook(ciSettlementOwner, ciSettlementName, 70, eachHeadH1, checkStatesJob, 701, "completed", "success", ciRunCompletedAt)
		awaitPutsApart(t, rig.ci, ciSettlementOwner, ciSettlementName, 70, eachHeadH1)
		rig.ci.webhook(ciSettlementOwner, ciSettlementName, 71, eachHeadH1, "other-job", 702, "completed", "success", ciRunCompletedAt)
		pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
		pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
		pushHead(t, rig.database, ciJobRepository, 71, "", eachHeadH1, rig.issue, formerSecond(20))
		wantCISuccess(t, "k3 at H1 from #70's key", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)
		wantFutureMark(t, rig, rig.ci.expiresAt(ciSettlementOwner, ciSettlementName, 70, eachHeadH1).Add(time.Second))
		at := eventsOfCheck(settleWhenDue(t, rig), "k3", eachHeadH1)
		if len(at) != 1 || at[0].state() == "yes" {
			t.Fatalf("k3 at H1 once #70's key expired: %v, want one event that is not yes", eventLines(at))
		}
	})
}

// TestALinkedIssuePublishesBeforeTheRenamePassRewritesTheHeadRow: acme/widgets is renamed to
// acme/tools, and the boot's rename pass has not rewritten the head rows yet. The rig's issue
// holds a pull request of acme/tools by its external link alone, the head row still under
// acme/widgets and credited to nobody.
//
//  1. With the link under either name, a tester's pass of k1 and k3's success in the record under
//     acme/widgets each mark the issue, and the settler publishes both at (acme/tools, H1), with
//     no call to GitHub; LinkedPullRequests answers the link once, under the canonical name, while
//     HeadsAttributedTo finds the row under the old one.
//  2. With a row under each name, acme/widgets#70 at H1 and acme/tools#70 at H2, only
//     (acme/tools, H2) is an open head.
//  3. The lifetime of the pull request is that of all its rows: acme/tools#70 closed and reopened
//     at T, so a former head stored under acme/widgets at T-1s is of the lifetime before, and a
//     result there publishes nothing, while one at a former head under acme/tools at T+1s
//     publishes.
//  4. A delayed reopen of acme/tools#70, already open at H2, ends the former head H1 stored under
//     acme/widgets, which alone proved k3 at H1 beside acme/tools#71: the reopen alone publishes
//     #71's new state there, and other/repo#70's former head stays.
//  5. A row inserted under the canonical name displaces the old name's row: one credited to
//     another issue takes the pull request from the issue the old row was credited to, and a
//     closed one takes it from an issue that holds the old row by its link, each publishing the
//     state #71 keeps alone at H1 from the insert alone.
//
// It fails at main, which has no settler.
func TestALinkedIssuePublishesBeforeTheRenamePassRewritesTheHeadRow(t *testing.T) {
	t.Parallel()
	pairs := []store.RepoRename{{From: "acme/widgets", To: "acme/tools"}}
	at := formerSecond(100)

	for _, link := range []string{"acme/widgets", "acme/tools"} {
		t.Run("a link under "+link+" to a row under the old name", func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{pairs: pairs})
			rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
				rig.issue, "https://github.com/"+link+"/pull/70")
			storeHead(t, rig.database, "acme/widgets", 70, eachHeadH1, "open", "", at)
			settleOwed(t, rig)
			linked, err := rig.served.deps.Attributor.LinkedPullRequests(t.Context(), rig.database.Pool, rig.issue)
			if err != nil || len(linked) != 1 || linked[0].Repo != "acme/tools" || linked[0].Number != 70 {
				t.Fatalf("the pull requests %s links are %v, %v; want acme/tools#70 alone", rig.issue, linked, err)
			}
			heads, err := rig.served.deps.Attributor.HeadsAttributedTo(t.Context(), rig.database.Pool, rig.issue, delivery.HeadAnswers{})
			if err != nil || len(heads) != 1 || heads[0].Repo != "acme/widgets" || heads[0].LinkedRepo != "acme/tools" {
				t.Fatalf("the heads of %s are %+v, %v; want the row under acme/widgets, linked as acme/tools", rig.issue, heads, err)
			}
			before := lastMark(t, rig.database)
			storedResult(t, rig, "k1", "tester", "pass", eachHeadH1, "acme/tools")
			requireMarks(t, marksAfter(t, rig.database, before), []string{rig.issue}, nil)
			rig.ci.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 710, "completed", "success", "2026-11-21T10:01:40Z")
			rig.owe(t, rig.issue)
			events := settleOwed(t, rig)
			wantEventSet(t, "a pass of k1 and k3's success at H1", events, stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k3", eachHeadH1, "yes", ""})
			for _, event := range events {
				if event.Payload.Repo != "acme/tools" {
					t.Fatalf("the event %s names %s, want acme/tools", event.line(), event.Payload.Repo)
				}
			}
		})
	}

	t.Run("a row under each name", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesTwoChecks, checkStatesRigOptions{pairs: pairs})
		rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			rig.issue, "https://github.com/acme/tools/pull/70")
		storeHead(t, rig.database, "acme/widgets", 70, eachHeadH1, "open", "", at)
		storeHead(t, rig.database, "acme/tools", 70, eachHeadH2, "open", "", at)
		events := settleOwed(t, rig)
		wantEventSet(t, "a row under each name", events, stateWant{"k1", eachHeadH2, "no", "no_result"}, stateWant{"k2", eachHeadH2, "no", "no_result"})
		if got := publishedHeads(t, rig.database, rig.issue); !slices.Equal(got, []string{"acme/tools@" + eachHeadH2}) {
			t.Fatalf("the published heads are %v, want acme/tools at H2 alone", got)
		}
	})

	t.Run("the lifetime of the pull request is that of all its rows", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesTwoChecks, checkStatesRigOptions{pairs: pairs})
		rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			rig.issue, "https://github.com/acme/tools/pull/70")
		storeHead(t, rig.database, "acme/widgets", 70, eachHeadH4, "open", "", at.Add(-time.Hour))
		storeHead(t, rig.database, "acme/tools", 70, eachHeadH3, "open", "", at.Add(time.Second))
		rig.exec(t, `update pull_request_heads set closed_at = $1, opened_at = $1 where repo = 'acme/tools' and number = 70`, at)
		rig.exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ('acme/widgets', 70, $1, $2), ('acme/tools', 70, $3, $4)`,
			eachHeadH1, at.Add(-time.Second), eachHeadH2, at.Add(time.Second))
		settleOwed(t, rig)
		storedResult(t, rig, "k1", "tester", "pass", eachHeadH1, "acme/tools")
		if events := settleOwed(t, rig); len(events) != 0 {
			t.Fatalf("a pass at H1, a former head of the lifetime before the reopen, published %v, want nothing", eventLines(events))
		}
		storedResult(t, rig, "k1", "tester", "pass", eachHeadH2, "acme/tools")
		events := settleOwed(t, rig)
		wantEvents(t, "a pass at H2, a former head after the reopen", events, stateWant{"k1", eachHeadH2, "yes", ""})
		if events[0].Payload.Repo != "acme/tools" {
			t.Fatalf("the event %s names %s, want acme/tools", events[0].line(), events[0].Payload.Repo)
		}
	})

	t.Run("a delayed reopen ends an old name's former head from the reopen alone", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{pairs: pairs})
		const otherHead = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
		storeHead(t, rig.database, "acme/widgets", 70, eachHeadH4, "open", rig.issue, formerSecond(0))
		storeHead(t, rig.database, "acme/tools", 70, eachHeadH2, "open", rig.issue, formerSecond(10))
		storeHead(t, rig.database, "acme/tools", 71, eachHeadH1, "open", rig.issue, formerSecond(0))
		storeHead(t, rig.database, "other/repo", 70, eachHeadH3, "open", "", formerSecond(0))
		rig.exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ('acme/widgets', 70, $1, $2), ('other/repo', 70, $3, $2)`,
			eachHeadH1, formerSecond(5), otherHead)
		rig.ci.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 720, "completed", "success", "2026-11-21T10:00:05Z")
		if at := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1); len(at) != 1 || at[0].state() != "yes" || !slices.Equal(at[0].Payload.PullRequests, []int{70, 71}) {
			t.Fatalf("k3 at H1, which acme/widgets#70's record alone proves, published %v, want yes naming [70 71]", eventLines(at))
		}
		writeHeadOf(t, rig.database, "acme/tools", 70, rig.issue, prEventOf("reopened", eachHeadH2, 40))
		events := settleOwed(t, rig)
		wantEvents(t, "the delayed reopen of acme/tools#70", events, stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
		if !slices.Equal(events[0].Payload.PullRequests, []int{71}) || events[0].Payload.Repo != "acme/tools" {
			t.Fatalf("k3 at H1 after the reopen names %s %v, want acme/tools [71]", events[0].Payload.Repo, events[0].Payload.PullRequests)
		}
		var kept bool
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select exists (select 1 from pull_request_former_heads where repo = 'other/repo' and number = 70 and head_sha = $1)`, otherHead).Scan(&kept); err != nil || !kept {
			t.Fatalf("other/repo#70's former head is kept: %v, %v; want it kept", kept, err)
		}
	})

	t.Run("a canonical row displaces the old name's row from an attributed and a linking issue", func(t *testing.T) {
		t.Parallel()
		t.Run("credited to another issue", func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{pairs: pairs})
			other := rig.fileIssue(t, "Another change")
			storeHead(t, rig.database, "acme/widgets", 70, eachHeadH1, "open", rig.issue, at)
			storeHead(t, rig.database, "acme/tools", 71, eachHeadH1, "open", rig.issue, at)
			rig.ci.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 730, "completed", "success", "2026-11-21T10:01:40Z")
			if at := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1); len(at) != 1 || at[0].state() != "yes" || at[0].Issue != rig.issue {
				t.Fatalf("k3 at H1 published %v, want yes on %s", eventLines(at), rig.issue)
			}
			storeHead(t, rig.database, "acme/tools", 70, eachHeadH2, "open", other, at.Add(time.Second))
			events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
			if len(events) != 1 || events[0].Issue != rig.issue || events[0].state() == "yes" || !slices.Equal(events[0].Payload.PullRequests, []int{71}) {
				t.Fatalf("after the canonical row credited to %s, k3 at H1 published %v, want one state of %s that is not yes, naming [71]", other, eventLines(events), rig.issue)
			}
		})
		t.Run("closed, beside a linking issue", func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{pairs: pairs})
			for _, url := range []string{"https://github.com/acme/widgets/pull/70", "https://github.com/acme/tools/pull/71"} {
				rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, rig.issue, url)
			}
			storeHead(t, rig.database, "acme/widgets", 70, eachHeadH1, "open", "", at)
			storeHead(t, rig.database, "acme/tools", 71, eachHeadH1, "open", "", at)
			rig.ci.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 740, "completed", "success", "2026-11-21T10:01:40Z")
			if at := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1); len(at) != 1 || at[0].state() != "yes" {
				t.Fatalf("k3 at H1 published %v, want yes", eventLines(at))
			}
			storeHead(t, rig.database, "acme/tools", 70, eachHeadH2, "closed", "", at.Add(time.Second))
			events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
			if len(events) != 1 || events[0].state() == "yes" || !slices.Equal(events[0].Payload.PullRequests, []int{71}) {
				t.Fatalf("after the closed canonical row, k3 at H1 published %v, want one state that is not yes, naming [71]", eventLines(events))
			}
		})
	})
}

// TestARepositoryChangeAloneAdmitsALinkedHead: the rig's issue links acme/gadgets#71, open at H7
// and credited to no issue, while the issue resolves to acme/gadgets, so the link makes no head of
// it (the attribution alone decides an issue's own repository's pull requests). A write that
// changes only the repository the issue resolves to, to acme/widgets, marks the issue, and the
// settler publishes its states at (acme/gadgets, H7), k3's from #71's record among them: through
// the issue's own repo, its parent, its project and its project's default repository. It fails at
// main, which has no settler.
func TestARepositoryChangeAloneAdmitsALinkedHead(t *testing.T) {
	t.Parallel()
	const linked, h7 = "acme/gadgets", "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
	for _, change := range []struct {
		name          string
		before, after func(t *testing.T, rig *checkStatesRig)
	}{
		{
			name: "its own repo",
			before: func(t *testing.T, rig *checkStatesRig) {
				rig.exec(t, `update issues set repo = $2 where key = $1`, rig.issue, linked)
			},
			after: func(t *testing.T, rig *checkStatesRig) {
				rig.exec(t, `update issues set repo = 'acme/widgets' where key = $1`, rig.issue)
			},
		},
		{
			name: "its parent",
			before: func(t *testing.T, rig *checkStatesRig) {
				gadgets, widgets := rig.fileIssue(t, "Gadgets"), rig.fileIssue(t, "Widgets")
				rig.exec(t, `update issues set repo = $2 where key = $1`, gadgets, linked)
				rig.exec(t, `update issues set repo = 'acme/widgets' where key = $1`, widgets)
				rig.exec(t, `update issues set parent_key = $2 where key = $1`, rig.issue, gadgets)
			},
			after: func(t *testing.T, rig *checkStatesRig) {
				rig.exec(t, `update issues set parent_key = (select key from issues where title = 'Widgets') where key = $1`, rig.issue)
			},
		},
		{
			name: "its project",
			before: func(t *testing.T, rig *checkStatesRig) {
				rig.exec(t, `update projects set default_repo = $1 where key = $2`, linked, ciJobProject)
				if response := dispatchRequest(t, rig.handler, "POST", "/api/v1/projects",
					map[string]string{"key": "WIDG", "name": "Widgets project"}, "alice"); response.Code != 201 {
					t.Fatalf("create project WIDG: status=%d body=%s", response.Code, response.Body.String())
				}
				rig.exec(t, `update projects set default_repo = 'acme/widgets' where key = 'WIDG'`)
			},
			after: func(t *testing.T, rig *checkStatesRig) {
				rig.exec(t, `update issues set project_key = 'WIDG' where key = $1`, rig.issue)
			},
		},
		{
			name: "its project's default repository",
			before: func(t *testing.T, rig *checkStatesRig) {
				rig.exec(t, `update projects set default_repo = $1 where key = $2`, linked, ciJobProject)
			},
			after: func(t *testing.T, rig *checkStatesRig) {
				rig.exec(t, `update projects set default_repo = 'acme/widgets' where key = $1`, ciJobProject)
			},
		},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesWithCI)
			change.before(t, rig)
			rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
				rig.issue, "https://github.com/"+linked+"/pull/71")
			storeHead(t, rig.database, linked, 71, h7, "open", "", formerSecond(0))
			rig.ci.webhook("acme", "gadgets", 71, h7, checkStatesJob, 771, "completed", "success", "2026-11-21T10:00:00Z")
			if events := eventsAt(settleOwed(t, rig), linked, h7); len(events) != 0 {
				t.Fatalf("while %s resolves to %s, the link published %v, want nothing", rig.issue, linked, eventLines(events))
			}
			before := lastMark(t, rig.database)
			change.after(t, rig)
			requireMarks(t, marksAfter(t, rig.database, before), []string{rig.issue}, nil)
			wantEventSet(t, "the change of "+change.name, eventsAt(settleOwed(t, rig), linked, h7),
				stateWant{"k1", h7, "no", "no_result"}, stateWant{"k2", h7, "no", "no_result"}, stateWant{"k3", h7, "yes", ""})
		})
	}
}

// TestARenameCarriesAFormerHeadWithItsPullRequest: a push moves acme/widgets#70 from H1 to H2,
// and the settler publishes there; then the boot's rename pass renames acme/widgets to
// acme/tools while #70 stays open, and the settler, now of a process booted with the pair,
// settles the rename. A tester's fail of k1 at H1 then publishes at (acme/tools, H1), and no state
// stays under the old name. The former head's row itself moved with its pull request's row
// (on update cascade): it is stored under acme/tools and no longer under acme/widgets. It fails at
// main, where no former head is stored and no settler publishes.
func TestARenameCarriesAFormerHeadWithItsPullRequest(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	rig.exec(t, `update projects set default_repo = 'acme/widgets' where key = $1`, ciJobProject)
	pushHead(t, rig.database, "acme/widgets", 70, "", eachHeadH1, rig.issue, formerSecond(0))
	pushHead(t, rig.database, "acme/widgets", 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
	settleOwed(t, rig)
	if got := publishedHeads(t, rig.database, rig.issue); !slices.Equal(got, []string{"acme/widgets@" + eachHeadH1, "acme/widgets@" + eachHeadH2}) {
		t.Fatalf("before the rename the published heads are %v, want acme/widgets at H1 and H2", got)
	}

	pairs := []store.RepoRename{{From: "acme/widgets", To: "acme/tools"}}
	rig.exec(t, `insert into repo_projects (repo, project, created_by, renamed_to) values ('acme/widgets', $1, '{"kind":"user","id":"alice"}', 'acme/tools')`, ciJobProject)
	if err := store.RewriteRenamedRepositories(t.Context(), rig.database.Pool, pairs).Err(); err != nil {
		t.Fatalf("the rename pass: %v", err)
	}
	renamed := rig.settler
	deps := rig.served.deps
	deps.Renames = refs.NewRenames(pairs)
	deps.Attributor = delivery.NewAttributor(deps.Renames)
	renamed = newCheckStatesSettler(deps, renamed.leases, renamed.schedule, checkStatesHooks{})
	rig.settler = renamed
	settleOwed(t, rig)
	if got := publishedHeads(t, rig.database, rig.issue); !slices.Equal(got, []string{"acme/tools@" + eachHeadH1, "acme/tools@" + eachHeadH2}) {
		t.Fatalf("after the rename the published heads are %v, want acme/tools at H1 and H2 alone", got)
	}

	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
	events := settleOwed(t, rig)
	wantEvents(t, "a fail of k1 at H1 after the rename", events, stateWant{"k1", eachHeadH1, "no", "fail"})
	if events[0].Payload.Repo != "acme/tools" {
		t.Fatalf("the event %s names %s, want acme/tools", events[0].line(), events[0].Payload.Repo)
	}
	var under []string
	rows, err := rig.database.Pool.Query(context.Background(), `select repo from pull_request_former_heads where number = 70 and head_sha = $1 order by repo`, eachHeadH1)
	if err != nil {
		t.Fatalf("read the former head H1: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var repo string
		if err := rows.Scan(&repo); err != nil {
			t.Fatalf("read the former head H1: %v", err)
		}
		under = append(under, repo)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the former heads: %v", err)
	}
	rows.Close()
	if !slices.Equal(under, []string{"acme/tools"}) {
		t.Fatalf("the former head H1 of #70 is stored under %v, want acme/tools alone", under)
	}
}
