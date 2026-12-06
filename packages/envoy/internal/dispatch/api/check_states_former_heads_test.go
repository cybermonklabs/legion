package api

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// check_states_former_heads_test.go holds the former heads of an issue's open pull requests
// (pull_request_former_heads) as the head writes leave them, and the marks those writes add for the
// check states settler (check_states_owed): which heads a pull request's pushes record as former
// heads, and how its close, merge and reopen end them. Each write goes through the writer the
// intake, the delivery reconcile and the read-through share (delivery.UpsertPullRequestHead), as
// each of them makes it.
//
// The settler that publishes a state at each former head comes with a later part of INFRA-7090
// (W4). Each place its publication is asserted is a comment that begins "Settler (W4):", naming
// the event the settler must publish, or must not, once it is there.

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
// every attribution source, as the writer of that kind makes it (delivery.UpsertPullRequestHead):
// an event's copy where w is an event's, carrying the `before` of a push and the reopen of a
// reopen, and a read of GitHub otherwise.
func (r *marksRig) writeHead(t *testing.T, repo string, number int, issue string, w headWrite) {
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
	if err := delivery.UpsertPullRequestHead(context.Background(), r.database.Pool, nil, head); err != nil {
		t.Fatalf("write %s of %s#%d at %.7s: %v", w.action, repo, number, w.head, err)
	}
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
// reconcile learns with no push records none; a force push back to a head leaves that head both
// the open head and one former head; and a result's commit alone makes none. Each record of a
// former head marks the pull request's issue. Each fails at main, where no write records a former
// head.
func TestAFormerHeadIsAHeadAPushEventNamed(t *testing.T) {
	t.Parallel()
	r := newMarksRig(t, 1)
	const repo = marksOwnRepo

	t.Run("a push records its before and not the head stored before it", func(t *testing.T) {
		r.writeHead(t, repo, 70, "ACME-1", prEventOf("opened", formerA, 0))
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 70, "ACME-1", pushOf(formerB, formerC, 10))
		r.requireFormerHeads(t, "a push from B to C over A", repo, 70, formerB)
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, nil)
		// Settler (W4): ACME-1's checks publish at (acme/widgets, B) and (acme/widgets, C), and
		// nothing at A.
	})

	t.Run("a late push after the reconcile learned a newer head records its before alone", func(t *testing.T) {
		r.writeHead(t, repo, 71, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 71, "ACME-1", prEventOf("read", formerC, 20))
		r.writeHead(t, repo, 71, "ACME-1", pushOf(formerA, formerB, 10))
		r.requireFormerHeads(t, "the late push from A to B", repo, 71, formerA)
		r.requireHead(t, "the late push from A to B", repo, 71, "open", formerC)
		// Settler (W4): states publish at A and C, and none at B, which no delivered push names
		// as its before.
	})

	t.Run("a same-second force push back keeps both heads it replaced", func(t *testing.T) {
		r.writeHead(t, repo, 72, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 72, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 72, "ACME-1", pushOf(formerB, formerA, 10))
		r.requireFormerHeads(t, "the push back", repo, 72, formerA, formerB)
		r.requireHead(t, "the push back", repo, 72, "open", formerB)
		r.writeHead(t, repo, 72, "ACME-1", prEventOf("read", formerA, 20))
		r.requireFormerHeads(t, "the reconcile's read of A", repo, 72, formerA, formerB)
		r.requireHead(t, "the reconcile's read of A", repo, 72, "open", formerA)
		// Settler (W4): while B is the open head it is one subject; once the reconcile reads A, a
		// tester result at B publishes its state at (acme/widgets, B).
	})

	t.Run("a duplicate delivery records once and marks nothing more", func(t *testing.T) {
		r.writeHead(t, repo, 73, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 73, "ACME-1", pushOf(formerA, formerB, 10))
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 73, "ACME-1", pushOf(formerA, formerB, 10))
		r.requireFormerHeads(t, "the push delivered twice", repo, 73, formerA)
		requireMarks(t, marksAfter(t, r.database, before), nil, []string{"ACME-1"})
	})

	t.Run("a head the reconcile learns records no former head", func(t *testing.T) {
		r.writeHead(t, repo, 74, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 74, "ACME-1", prEventOf("read", formerC, 20))
		r.requireFormerHeads(t, "the reconcile's move from A to C", repo, 74)
		// Settler (W4): a result at A publishes nothing.
	})

	t.Run("a force push back to a head leaves it the open head and one former head", func(t *testing.T) {
		r.writeHead(t, repo, 75, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 75, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 75, "ACME-1", pushOf(formerB, formerA, 20))
		r.requireFormerHeads(t, "the push back to A", repo, 75, formerA, formerB)
		r.requireHead(t, "the push back to A", repo, 75, "open", formerA)
		// Settler (W4): A is one subject, its state published once.
	})

	t.Run("a result's commit alone makes no former head", func(t *testing.T) {
		r.writeHead(t, repo, 76, "ACME-1", prEventOf("opened", formerD, 0))
		r.storedPass(t, "ACME-1", repo)
		if heads := r.formerHeads(t); slices.ContainsFunc(heads, func(held string) bool { return strings.HasSuffix(held, "@"+headCommit) }) {
			t.Fatalf("the former heads are %v, want none at %.7s, the commit of a result no push named", heads, headCommit)
		}
		// Settler (W4): the result at a commit no event named publishes no state.
	})
}

// TestAPullRequestsFormerHeadsEndWithItsOpenLifetime holds the end of a pull request's former
// heads to its open lifetime (D2 of INFRA-7090): a merge and a close end them, a reopen ends those
// of the lifetime before it, and a push belongs to the lifetime only when it is strictly after the
// later of the close and the reopen, in whatever order the events arrive. A reopen that ends a
// former head another pull request's open head shares marks the issue from the reopen alone, and a
// close of a pull request an issue links marks that issue. Each fails at main, where no write
// records a former head or bounds a lifetime.
func TestAPullRequestsFormerHeadsEndWithItsOpenLifetime(t *testing.T) {
	t.Parallel()
	r := newMarksRig(t, 2)
	const repo = marksOwnRepo

	t.Run("a merge ends them", func(t *testing.T) {
		r.writeHead(t, repo, 80, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 80, "ACME-1", pushOf(formerA, formerB, 10))
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 80, "ACME-1", prEventOf("merged", formerB, 20))
		r.requireFormerHeads(t, "the merge", repo, 80)
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, nil)
		// Settler (W4): ACME-1 publishes no state at A once #80 merged.
	})

	t.Run("a close and a reopen end the old lifetime's, and a delayed push from before them restores none", func(t *testing.T) {
		r.writeHead(t, repo, 81, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 81, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 81, "ACME-1", prEventOf("closed", formerB, 20))
		r.requireFormerHeads(t, "the close", repo, 81)
		r.writeHead(t, repo, 81, "ACME-1", prEventOf("reopened", formerB, 30))
		r.writeHead(t, repo, 81, "ACME-1", pushOf(formerB, formerC, 15))
		r.requireFormerHeads(t, "the reopen and the delayed push", repo, 81)
		r.requireHead(t, "the reopen and the delayed push", repo, 81, "open", formerB)
		// Settler (W4): nothing publishes at A, nor at B as a former head.
	})

	t.Run("a reopen delivered before its close ends them and the late close leaves the pull request open", func(t *testing.T) {
		r.writeHead(t, repo, 82, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 82, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 82, "ACME-1", prEventOf("reopened", formerB, 30))
		r.requireFormerHeads(t, "the reopen", repo, 82)
		r.writeHead(t, repo, 82, "ACME-1", prEventOf("closed", formerB, 20))
		r.requireHead(t, "the late close", repo, 82, "open", formerB)
		r.requireFormerHeads(t, "the late close", repo, 82)
		// Settler (W4): nothing publishes at A.
	})

	t.Run("a close delivered after a later push keeps that push's former head alone", func(t *testing.T) {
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
		// Settler (W4): a result at A publishes nothing, and a result at C publishes.
	})

	t.Run("a reopen of an open pull request that ends a shared former head marks the issue", func(t *testing.T) {
		r.writeHead(t, repo, 84, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 84, "ACME-1", pushOf(formerA, formerB, 10))
		r.writeHead(t, repo, 85, "ACME-1", prEventOf("opened", formerA, 0))
		r.requireFormerHeads(t, "the push of #84", repo, 84, formerA)
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 84, "ACME-1", prEventOf("reopened", formerB, 40))
		r.requireFormerHeads(t, "the reopen of #84", repo, 84)
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, []string{"ACME-2"})
		// Settler (W4): the reopen alone publishes A's new state, #85's alone.
	})

	t.Run("a close of a linked pull request at a shared head marks the linking issue", func(t *testing.T) {
		r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/86")
		r.writeHead(t, marksLinkedRepo, 86, "", prEventOf("opened", formerA, 0))
		r.writeHead(t, marksLinkedRepo, 87, "", prEventOf("opened", formerA, 0))
		before := lastMark(t, r.database)
		r.writeHead(t, marksLinkedRepo, 86, "", prEventOf("closed", formerA, 10))
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-2"}, []string{"ACME-1"})
		r.requireHead(t, "the close of #86", marksLinkedRepo, 87, "open", formerA)
		// Settler (W4): the close alone publishes A's new state for ACME-2, from #87 alone.
	})

	t.Run("a push after the reopen delivered before it, and a delayed push after it, keep both", func(t *testing.T) {
		r.writeHead(t, repo, 88, "ACME-1", prEventOf("opened", formerB, 0))
		r.writeHead(t, repo, 88, "ACME-1", prEventOf("closed", formerB, 5))
		r.writeHead(t, repo, 88, "ACME-1", pushOf(formerC, formerD, 12))
		r.writeHead(t, repo, 88, "ACME-1", prEventOf("reopened", formerB, 10))
		r.writeHead(t, repo, 88, "ACME-1", pushOf(formerB, formerC, 11))
		r.writeHead(t, repo, 88, "ACME-1", pushOf(formerA, formerB, 3))
		r.requireFormerHeads(t, "the pushes after the reopen and one before the close", repo, 88, formerB, formerC)
		r.requireHead(t, "the pushes", repo, 88, "open", formerD)
		// Settler (W4): a result at B publishes, and a result at A, the pre-close push's before,
		// publishes nothing.
	})

	t.Run("decision B's cases", func(t *testing.T) {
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
		// Settler (W4): nothing publishes at #89's A; #90 publishes at C and keeps no state at B;
		// #91 and #92 publish at B.
	})

	t.Run("a move of the pull request to another issue marks both", func(t *testing.T) {
		r.writeHead(t, repo, 93, "ACME-1", prEventOf("opened", formerA, 0))
		r.writeHead(t, repo, 93, "ACME-1", pushOf(formerA, formerB, 10))
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 93, "ACME-2", prEventOf("read", formerB, 20))
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1", "ACME-2"}, nil)
		r.requireFormerHeads(t, "the move", repo, 93, formerA)
		// Settler (W4): ACME-1's states at #93's heads end and ACME-2's begin.
	})

	t.Run("of two pull requests at one head, the one that stays open keeps it", func(t *testing.T) {
		r.writeHead(t, repo, 94, "ACME-1", prEventOf("opened", formerE, 0))
		r.writeHead(t, repo, 94, "ACME-1", pushOf(formerE, formerA, 10))
		r.writeHead(t, repo, 95, "ACME-1", prEventOf("opened", formerA, 0))
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 94, "ACME-1", prEventOf("closed", formerA, 20))
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, nil)
		r.requireFormerHeads(t, "the close of #94", repo, 94)
		r.requireHead(t, "the close of #94", repo, 95, "open", formerA)
		// Settler (W4): A stays a subject of ACME-1 through #95.
	})
}
