package workflow

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type overdueScopeStore struct {
	record.Store
	issue    record.Issue
	pulls    []record.PullRequest
	read     record.CheckRead
	receipts map[[2]string]bool
	queued   []record.OutboxRow
}

func (s *overdueScopeStore) TreeIssues(_ context.Context, _ pgx.Tx, tree string) ([]record.Issue, error) {
	if s.issue.Tree == tree {
		return []record.Issue{s.issue}, nil
	}
	return nil, nil
}

func (s *overdueScopeStore) NewestCheckRead(_ context.Context, _ pgx.Tx, issue string) (*record.CheckRead, error) {
	if s.issue.Key == issue {
		return &s.read, nil
	}
	return nil, nil
}

func (*overdueScopeStore) ProductionChecksOf(context.Context, pgx.Tx, string, uint64) ([]record.ProductionCheck, error) {
	return nil, nil
}

func (*overdueScopeStore) OpenDefects(context.Context, pgx.Tx, string) ([]record.Defect, error) {
	return nil, nil
}

func (s *overdueScopeStore) PullRequestLinksOf(_ context.Context, _ pgx.Tx, issue string) ([]record.PullRequestLink, error) {
	var links []record.PullRequestLink
	for _, pull := range s.pulls {
		if pull.Issue == issue && pull.Linked {
			links = append(links, record.PullRequestLink{Issue: issue, Repo: pull.Repo, Number: pull.Number})
		}
	}
	return links, nil
}

func (s *overdueScopeStore) PullRequestRowByNumber(_ context.Context, _ pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	for i := range s.pulls {
		if pull := &s.pulls[i]; pull.Repo == repo && pull.Number == number {
			return pull, nil
		}
	}
	return nil, nil
}

func (s *overdueScopeStore) PullRequestSetsOf(_ context.Context, _ pgx.Tx, issues []string) (map[string][]record.PullRequest, error) {
	sets := make(map[string][]record.PullRequest, len(issues))
	for _, issue := range issues {
		if issue == s.issue.Key {
			sets[issue] = s.pulls
		}
	}
	return sets, nil
}

func (*overdueScopeStore) CloseCheckMergeRenames(context.Context, pgx.Tx, string) ([]record.CloseCheckMergeRename, error) {
	return nil, nil
}

func (s *overdueScopeStore) MarkProcessed(_ context.Context, _ pgx.Tx, source, id string) (bool, error) {
	key := [2]string{source, id}
	fresh := !s.receipts[key]
	s.receipts[key] = true
	return fresh, nil
}

func (s *overdueScopeStore) Enqueue(_ context.Context, _ pgx.Tx, row record.OutboxRow) error {
	s.queued = append(s.queued, row)
	return nil
}

func TestAnOpenLinkedPullCannotSpendAnotherRepositorysOverdueReceipt(t *testing.T) {
	t.Parallel()
	const (
		key     = "LEGION-5"
		oldRepo = "acme/widgets"
		newRepo = "acme/gizmos"
		commit  = "6666666666666666666666666666666666666666"
		source  = "post-merge-check-overdue:LEGION"
	)
	newReceipt := [2]string{source, key + ":acme/gizmos#43:" + commit}
	oldReceipt := [2]string{source, key + ":acme/widgets#43:" + commit}
	mergedAt := waitMergedAt
	oldLink := record.PullRequest{Issue: key, Linked: true, Repo: oldRepo, Number: 46, Base: "trunk", Branch: "fix/widget", HeadSHA: "9999999999999999999999999999999999999999", State: record.PullRequestOpen}
	ownMerge := record.Merge{Repo: newRepo, Number: 43, Base: "main", Head: "5555555555555555555555555555555555555555", SHA: commit, MergedAt: mergedAt}
	linkedMerge := oldLink
	linkedMerge.Number, linkedMerge.MergeSHA, linkedMerge.MergedAt, linkedMerge.State = 43, commit, mergedAt, record.PullRequestMerged
	pair := ghrepo.MustRenames(ghrepo.MustRename(oldRepo, newRepo))

	scopedNoPass := func(id, scope, repo, branch, merge string) dispatch.CheckBlock {
		block := noResult(id, merge)
		block.When, block.CIRepo = dispatch.CheckDefaultBranch, scope
		block.ComparedWith[0].Repo, block.ComparedWith[0].Branch = repo, branch
		return block
	}
	foreign := scopedNoPass("reused-trunk", oldRepo, oldRepo, "trunk", "")
	own := scopedNoPass("own-main", newRepo, newRepo, "main", commit)
	linked := scopedNoPass("linked-trunk", oldRepo, oldRepo, "trunk", commit)
	foreignBasis := foreign
	foreignBasis.CIRepo = newRepo
	for _, tc := range []struct {
		name                      string
		pair                      ghrepo.Renames
		pulls                     []record.PullRequest
		moved                     bool
		first, next               []dispatch.CheckBlock
		firstNotices, nextNotices []string
	}{
		{name: "retained pair with an open link", pair: pair, pulls: []record.PullRequest{oldLink}, first: []dispatch.CheckBlock{foreign}, next: []dispatch.CheckBlock{own}, nextNotices: []string{"acme/gizmos#43", "own-main"}},
		{name: "absent pair with an open link", pulls: []record.PullRequest{oldLink}, first: []dispatch.CheckBlock{foreign}, next: []dispatch.CheckBlock{own}, nextNotices: []string{"acme/gizmos#43", "own-main"}},
		{name: "completed rename with the receipt moved", pair: pair, moved: true, first: []dispatch.CheckBlock{own}, next: []dispatch.CheckBlock{own}},
		{name: "own scope with a foreign basis", pair: pair, pulls: []record.PullRequest{oldLink}, first: []dispatch.CheckBlock{foreignBasis}, next: []dispatch.CheckBlock{own}, nextNotices: []string{"acme/gizmos#43", "own-main"}},
		{name: "two merges without the pair", pulls: []record.PullRequest{linkedMerge}, first: []dispatch.CheckBlock{linked}, next: []dispatch.CheckBlock{own}, firstNotices: []string{"acme/widgets#43", "linked-trunk"}, nextNotices: []string{"acme/gizmos#43", "own-main"}},
		{name: "two merges with the pair retained", pair: pair, pulls: []record.PullRequest{linkedMerge}, first: []dispatch.CheckBlock{linked}, next: []dispatch.CheckBlock{own}, firstNotices: []string{"acme/widgets#43", "linked-trunk"}, nextNotices: []string{"acme/gizmos#43", "own-main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &overdueScopeStore{
				issue: record.Issue{Key: key, Tree: key, Project: "LEGION", Repo: newRepo, Generation: 1, Merge: ownMerge},
				pulls: tc.pulls, receipts: make(map[[2]string]bool),
			}
			wantReceipts := make(map[[2]string]bool)
			if tc.moved {
				store.receipts[newReceipt], wantReceipts[newReceipt] = true, true
			}
			now := mergedAt.Add(24 * time.Hour)
			engine := &Engine{store: store, cfg: Config{Project: "LEGION", RepositoryRenames: tc.pair, Clock: func() time.Time { return now }}}
			wait := record.StoredWait{Entered: mergedAt.Add(time.Minute), EnteredGeneration: 1}
			read := func(checks []dispatch.CheckBlock) []record.Notice {
				t.Helper()
				answer := answerOf(key, nil, checks...)
				approveOverdueChecks(&answer)
				encoded, err := json.Marshal(answer)
				if err != nil {
					t.Fatal(err)
				}
				store.read = record.CheckRead{Issue: key, Generation: 1, ReadAt: now, Answer: encoded}
				view, err := engine.closeWaitFrom(t.Context(), nil, store.issue, wait)
				if err != nil {
					t.Fatal(err)
				}
				if len(tc.pulls) > 0 && tc.pulls[0].State == record.PullRequestOpen &&
					(len(view.wait.PullRequests) != 1 || view.wait.PullRequests[0] != (record.HeldPullRequest{Repo: oldRepo, Number: 46, Hold: record.PullRequestHoldOpen})) {
					t.Fatalf("premise: open linked pull request not in the close wait: %+v", view.wait.PullRequests)
				}
				before := len(store.queued)
				if err := engine.tellOverduePostMergeCheck(t.Context(), nil, store.issue, view); err != nil {
					t.Fatal(err)
				}
				var notices []record.Notice
				for _, row := range store.queued[before:] {
					var notice record.Notice
					if err := json.Unmarshal(row.Payload, &notice); err != nil {
						t.Fatal(err)
					}
					notices = append(notices, notice)
				}
				return notices
			}
			assert := func(when string, got []record.Notice, want []string) {
				t.Helper()
				t.Logf("%s: %d notices %+v; receipts %v", when, len(got), got, store.receipts)
				if len(want) == 0 {
					if len(got) != 0 {
						t.Errorf("%s: queued %d notices, want zero", when, len(got))
					}
				} else if len(got) != 1 || got[0].Kind != record.PostMergeCheckOverdueNotice || got[0].Role != claim.RoleArchitect ||
					!strings.Contains(got[0].Reason, "merge of "+want[0]+".") || !strings.Contains(got[0].Reason, "\n- "+want[1]+":") || strings.Count(got[0].Reason, "\n- ") != 1 {
					t.Errorf("%s: want one architect notice for %s listing only %s; got %+v", when, want[0], want[1], got)
				}
				if !maps.Equal(store.receipts, wantReceipts) {
					t.Errorf("%s: receipts = %v, want %v", when, store.receipts, wantReceipts)
				}
			}
			if len(tc.firstNotices) > 0 {
				wantReceipts[oldReceipt] = true
			}
			assert("first read", read(tc.first), tc.firstNotices)
			now = now.Add(time.Second)
			wantReceipts[newReceipt] = true
			assert("genuine read", read(tc.next), tc.nextNotices)
		})
	}
}
