package mergewindow_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
)

// A place in GitHub's merge queue holds by rank, and a fact the window did not read leaves a verdict
// Not judged, never free: #2 conflicts with #1. Where #2 ranks above #1, a queue place read at #2's
// head holds #1 though #2's issue is in Backlog, and #2 outside the queue with its issue in Backlog
// holds nobody. Where the window did not read #2's queue place, #1 is Not judged, and its line names
// the queue of #2 as the fact that decides whether #2 holds it: also where #2's issue is in Backlog,
// and also where the queue has #2 at an older commit, a place that the replay of unread facts does not
// try, and also where #2 was last read as a draft and its state is not read now either. A known draft
// whose queue place is not read holds nobody. The line still names the queue of #2 beside a third pull
// request whose unread checks decide another hold. Where #2 ranks below #1, #2 holds nothing.
func TestAHigherQueueEntryAtAnOlderCommitLeavesTheSubjectNotJudged(t *testing.T) {
	t.Parallel()
	const fact = "the queue of #2"
	placeUnread := func(p *mergewindow.PullRequest) {
		queued(p)
		p.Unread = []string{mergewindow.UnreadQueue}
	}
	atOlderHead := func(p *mergewindow.PullRequest) { p.QueueHead = "older" }
	backlog := func(p *mergewindow.PullRequest) { p.IssueBacklog = true }
	atHead := func(p *mergewindow.PullRequest) { p.QueueHead = p.Head }
	draft := func(p *mergewindow.PullRequest) { p.Draft = true }
	stateUnread := func(p *mergewindow.PullRequest) { p.Draft, p.Unread = true, append(p.Unread, mergewindow.UnreadState) }
	for _, row := range []struct {
		name   string
		change []func(*mergewindow.PullRequest)
		above  mergewindow.VerdictKind
	}{
		{"queued, read at its head, backlog", []func(*mergewindow.PullRequest){queued, backlog}, mergewindow.Held},
		{"not queued, read, backlog", []func(*mergewindow.PullRequest){backlog}, mergewindow.Free},
		{"place unread, entry at an older head, backlog", []func(*mergewindow.PullRequest){placeUnread, atOlderHead, backlog}, mergewindow.NotJudged},
		{"place unread, entry at an older head, no backlog", []func(*mergewindow.PullRequest){placeUnread, atOlderHead}, mergewindow.NotJudged},
		{"place unread, entry at its head, backlog", []func(*mergewindow.PullRequest){placeUnread, atHead, backlog}, mergewindow.NotJudged},
		{"place unread, entry at its head, last read as draft, state now unread", []func(*mergewindow.PullRequest){placeUnread, atHead, stateUnread}, mergewindow.NotJudged},
		{"place unread, entry at an older head, last read as draft, state now unread", []func(*mergewindow.PullRequest){placeUnread, atOlderHead, stateUnread}, mergewindow.NotJudged},
		{"place unread, entry at its head, a known draft", []func(*mergewindow.PullRequest){placeUnread, atHead, draft}, mergewindow.Free},
	} {
		for _, place := range []int{10, 40} {
			s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", place), row.change...))
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads, 1)
			want := mergewindow.Free
			if place < 20 {
				want = row.above
			}
			requireHolderOrFact(t, fmt.Sprintf("%s, #2 at place %d", row.name, place), h, v, want, 2, fact)
		}
	}
	s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 10), placeUnread, atOlderHead), pull(3, issueAt("ACME", 20), unreadChecks))
	edges := append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(3))...)
	h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1)
	requireHolderOrFact(t, "place unread, entry at an older head, beside #3 whose checks are unread", h, v, mergewindow.NotJudged, 2, fact)
	requireHolderOrFact(t, "place unread, entry at an older head, beside #3 whose checks are unread", h, v, mergewindow.NotJudged, 3, "the required checks of #3")
}

// A draft holds nobody, also in the merge queue, and a queued entry that is no draft holds by rank,
// so where a queued entry was last read as a draft and its state is not read now, the window cannot
// tell whether it holds: #2 conflicts with #1. Where #2 ranks above #1, queued #2 holds #1, and
// queued #2 read as a draft holds nobody. Where queued #2 was last read as a draft and the read of its
// state then failed, or a read of it is owed past GitHubReadBound, #1 is Not judged, and its line
// names #2's state as the fact that decides whether #2 holds it, also beside a third pull request
// whose unread checks decide another hold. That wait is for another pull request's GitHub read
// (PeerReadDeferred), so the held label keeps to the check. #2 outside the queue, last read as a
// draft with its state not read now, may have left draft since, so #1 is Not judged on #2's state
// there too. Where #2 ranks below #1, #2 holds nothing.
func TestAQueuedPullRequestWhoseDraftStateIsUnreadLeavesTheSubjectNotJudged(t *testing.T) {
	t.Parallel()
	const fact = "the GitHub facts of #2 at its current head and base"
	owedAt := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	owedFact := "the GitHub facts of #2, not read since " + owedAt.Format(time.RFC3339)
	draft := func(p *mergewindow.PullRequest) { p.Draft = true }
	stateUnread := func(p *mergewindow.PullRequest) { p.Draft, p.Unread = true, []string{mergewindow.UnreadState} }
	owed := func(p *mergewindow.PullRequest) { p.Draft, p.ReadOwedSince = true, &owedAt }
	for _, row := range []struct {
		name   string
		change []func(*mergewindow.PullRequest)
		above  mergewindow.VerdictKind
		fact   string
	}{
		{"queued, no draft", []func(*mergewindow.PullRequest){queued}, mergewindow.Held, fact},
		{"queued, draft read", []func(*mergewindow.PullRequest){queued, draft}, mergewindow.Free, fact},
		{"queued, last read as draft, state now unread", []func(*mergewindow.PullRequest){queued, stateUnread}, mergewindow.NotJudged, fact},
		{"queued, last read as draft, a read of it owed past the bound", []func(*mergewindow.PullRequest){queued, owed}, mergewindow.NotJudged, owedFact},
		{"not queued, last read as draft, state now unread", []func(*mergewindow.PullRequest){stateUnread}, mergewindow.NotJudged, fact},
	} {
		for _, place := range []int{10, 40} {
			s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", place), row.change...))
			a := answer(s, conflictEdges(headOf(1), headOf(2))...)
			h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			want := mergewindow.Free
			if place < 20 {
				want = row.above
			}
			label := fmt.Sprintf("%s, #2 at place %d", row.name, place)
			requireHolderOrFact(t, label, h, v, want, 2, row.fact)
			if deferred := mergewindow.PeerReadDeferred(s, a)[1]; want == mergewindow.NotJudged && !deferred {
				t.Errorf("%s: #1 does not wait for #2's read as for another pull request's GitHub read; want it to, so its held label keeps to its check", label)
			}
		}
	}
	s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 10), queued, stateUnread), pull(3, issueAt("ACME", 20), unreadChecks))
	edges := append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(3))...)
	h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1)
	requireHolderOrFact(t, "queued, last read as draft, state now unread, beside #3 whose checks are unread", h, v, mergewindow.NotJudged, 2, fact)
	requireHolderOrFact(t, "queued, last read as draft, state now unread, beside #3 whose checks are unread", h, v, mergewindow.NotJudged, 3, "the required checks of #3")
}

func requireHolderOrFact(t *testing.T, label string, h mergewindow.HeadVerdict, v mergewindow.PullRequestVerdict, want mergewindow.VerdictKind, holder int, fact string) {
	t.Helper()
	ok, wants := v.Kind == want, ""
	switch want {
	case mergewindow.Held:
		ok, wants = ok && slices.Equal(holders(v), []int{holder}), fmt.Sprintf(", held by #%d", holder)
	case mergewindow.NotJudged:
		ok = ok && slices.Contains(v.Unread, fact) && v.Asked[fact] == holder && strings.Contains(v.Line, fact)
		wants = fmt.Sprintf(", its line naming %q with #%d as the pull request it may make hold #%d", fact, holder, v.Number)
	}
	if !ok {
		t.Errorf("%s: #%d = kind %d, title %q, line %q, unread %q, asked %v; want kind %d%s",
			label, v.Number, v.Kind, h.Title, v.Line, v.Unread, v.Asked, want, wants)
	}
}
