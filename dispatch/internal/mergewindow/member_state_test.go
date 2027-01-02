package mergewindow_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
)

// A member of a group that the merge bot tests or merges holds at any rank, and a draft holds
// nobody, so where a member was last read as a draft and its state is not read now, the window
// cannot tell whether it holds: #2 conflicts with #1, which the bot takes. Above or below #1, member
// #2 holds #1, and member #2 read as a draft holds nobody. Where member #2 was last read as a draft
// and the read of its state then failed, or a read of it is owed past GitHubReadBound, #1 is Not
// judged, and its line names #2's state as the fact that decides whether #2 holds it. That wait is
// for another pull request's GitHub read, as a member's unread state that is no draft is
// (PeerReadDeferred), so the held label keeps to the check. It stays so beside a third pull request
// whose unread checks decide another hold, and beside three such pull requests, more facts than
// the replay of unread facts tries. A member last read as no draft holds on that read while its
// state is not read now. #2 outside every group, last read as a draft with its state not read now,
// may have left draft since, so where it ranks above #1, #1 is Not judged on #2's state; below #1,
// it holds nothing.
func TestAMemberWhoseDraftStateIsUnreadLeavesTheSubjectNotJudged(t *testing.T) {
	t.Parallel()
	const fact = "the GitHub facts of #2 at its current head and base"
	owedAt := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	owedFact := "the GitHub facts of #2, not read since " + owedAt.Format(time.RFC3339)
	draft := func(p *mergewindow.PullRequest) { p.Draft = true }
	stateUnread := func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadState) }
	owed := func(p *mergewindow.PullRequest) { p.ReadOwedSince = &owedAt }
	bot := func(s *mergewindow.Snapshot, member bool) {
		s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}}
		if member {
			s.Bot.InFlight = []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}}
		}
	}
	for _, row := range []struct {
		name   string
		member bool
		change []func(*mergewindow.PullRequest)
		want   mergewindow.VerdictKind
		fact   string
	}{
		{"a member, no draft", true, nil, mergewindow.Held, fact},
		{"a member read as a draft", true, []func(*mergewindow.PullRequest){draft}, mergewindow.Free, fact},
		{"a member last read as a draft, its state now unread", true, []func(*mergewindow.PullRequest){draft, stateUnread}, mergewindow.NotJudged, fact},
		{"a member last read as a draft, a read of it owed past the bound", true, []func(*mergewindow.PullRequest){draft, owed}, mergewindow.NotJudged, owedFact},
		{"a member last read as no draft, its state now unread", true, []func(*mergewindow.PullRequest){stateUnread}, mergewindow.Held, fact},
		{"no member, last read as a draft, its state now unread", false, []func(*mergewindow.PullRequest){draft, stateUnread}, mergewindow.NotJudged, fact},
		{"no member, last read as a draft, a read of it owed past the bound", false, []func(*mergewindow.PullRequest){draft, owed}, mergewindow.NotJudged, owedFact},
	} {
		for _, place := range []int{10, 40} {
			s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", place), row.change...))
			bot(&s, row.member)
			a := answer(s, conflictEdges(headOf(1), headOf(2))...)
			label := fmt.Sprintf("%s, #2 at place %d", row.name, place)
			h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			want := row.want
			if !row.member && place > 20 {
				want = mergewindow.Free
			}
			requireHolderOrFact(t, label, h, v, want, 2, row.fact)
			if deferred := mergewindow.PeerReadDeferred(s, a)[1]; want == mergewindow.NotJudged && !deferred {
				t.Errorf("%s: #1 does not wait for #2's read as for another pull request's GitHub read; want it to, so its held label keeps to its check", label)
			}
		}
	}
	for _, place := range []int{10, 40} {
		s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", place), draft, stateUnread), pull(3, issueAt("ACME", 20), unreadChecks))
		bot(&s, true)
		edges := append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(3))...)
		h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1)
		label := fmt.Sprintf("a member last read as a draft, its state now unread, at place %d, beside #3 whose checks are unread", place)
		requireHolderOrFact(t, label, h, v, mergewindow.NotJudged, 2, fact)
		requireHolderOrFact(t, label, h, v, mergewindow.NotJudged, 3, "the required checks of #3")
	}
	for _, place := range []int{10, 60} {
		s := window(pull(1, issueAt("ACME", 50)), pull(2, issueAt("ACME", place), draft, stateUnread),
			pull(3, issueAt("ACME", 20), unreadChecks), pull(4, issueAt("ACME", 30), unreadChecks), pull(5, issueAt("ACME", 40), unreadChecks))
		bot(&s, true)
		var edges []edge
		for n := 2; n <= 5; n++ {
			edges = append(edges, conflictEdges(headOf(1), headOf(n))...)
		}
		h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1)
		label := fmt.Sprintf("a member last read as a draft, its state now unread, at place %d, beside #3, #4 and #5 whose checks are unread", place)
		requireHolderOrFact(t, label, h, v, mergewindow.NotJudged, 2, fact)
		for n := 3; n <= 5; n++ {
			requireHolderOrFact(t, label, h, v, mergewindow.NotJudged, n, fmt.Sprintf("the required checks of #%d", n))
		}
	}
}
