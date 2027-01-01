package checkkit

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type GateOpenHeads struct {
	Repo   string `json:"-" dispatch:"private"`
	Number int    `json:"-" dispatch:"private"`
}

func (g *GateOpenHeads) forIssue(ctx context.Context, s *core.Server, issue string, broad []delivery.AttributedHead) ([]delivery.AttributedHead, error) {
	var broadOpen []int
	for _, h := range broad {
		if h.Open && strings.EqualFold(h.Repo, g.Repo) {
			broadOpen = append(broadOpen, h.Number)
		}
	}
	return delivery.MergeBotClaimedHeads(ctx, s.Deps.Store.Pool, g.Repo, issue, g.Number, broadOpen)
}

func (g *GateOpenHeads) Heads(ctx context.Context, s *core.Server, issue string, broad []delivery.AttributedHead) ([]delivery.AttributedHead, error) {
	claimed, err := g.forIssue(ctx, s, issue, broad)
	if err != nil {
		return nil, err
	}
	// A claimed parent's pull request the issue's own heads also hold at the same head is that row:
	// it keeps the row's link (LinkedRepo), which the claim read does not carry, so the gate tells a
	// linked parent's pull request from the issue's attributed one as the results route does
	// (parentReadThroughOwn).
	for index := range claimed {
		row := &claimed[index]
		if strings.EqualFold(row.CommitRepo(), row.Repo) {
			continue
		}
		if at := slices.IndexFunc(broad, func(h delivery.AttributedHead) bool {
			return h.Open && h.Number == row.Number && strings.EqualFold(h.Repo, row.Repo) && h.HeadSHA == row.HeadSHA
		}); at >= 0 {
			row.LinkedRepo = broad[at].LinkedRepo
		}
	}
	broad = slices.DeleteFunc(broad, func(h delivery.AttributedHead) bool {
		return h.Open && strings.EqualFold(h.Repo, g.Repo)
	})
	return append(broad, claimed...), nil
}

func (c *ComparisonReader) attributedHeads(ctx context.Context, issueKey string) ([]delivery.AttributedHead, error) {
	if c.headGeneration != c.Fills.Generation {
		c.clearHeadComparisons()
	}
	if heads, held := c.issueHeads[issueKey]; held {
		return heads, nil
	}
	heads, err := c.server.Deps.Attributor.HeadsAttributedTo(ctx, c.server.Deps.Store.Pool, issueKey, c.Answers, nil, nil)
	if err == nil && c.gateHeads != nil {
		heads, err = c.gateHeads.Heads(ctx, c.server, issueKey, heads)
	}
	if err == nil {
		c.issueHeads[issueKey] = heads
	}
	return heads, err
}

func (c *ComparisonReader) headBases(ctx context.Context, check displaymodel.CheckBlock, scope string) comparison {
	issueKey := check.IssueKey
	heads, err := c.attributedHeads(ctx, issueKey)
	if err != nil {
		slog.Warn("dispatch: read the pull request heads of a check's issue", append([]any{"issue", issueKey}, apirefusal.LogFields(err)...)...)
		compared := noBases(model.ReasonReadFailed)
		compared.headReadErr = err
		return compared
	}
	unread := ""
	if c.discoveryFailedFor(issueKey, scope) {
		unread = model.ReasonReadFailed
	}
	if _, valid := checkapply.RepoScope(check.CIRepo); !valid {
		return c.noHeadBases(ctx, issueKey, unread)
	}
	if scope != "" {
		heads = repositoryHeads(heads, scope)
		if len(heads) == 0 {
			return c.noHeadBases(ctx, issueKey, unread)
		}
	}
	hadHeads := len(heads) != 0
	if scope == "" {
		heads = slices.Clone(heads)
	}
	heads = slices.DeleteFunc(heads, func(head delivery.AttributedHead) bool {
		return !slices.Contains(c.appliesTo(issueKey, head.Repo, head.HeadRepo, head.ApplicabilityBranch(), head.HeadRef), check.BlockID)
	})
	if len(heads) == 0 && unread == "" && (len(check.Branches) != 0 || hadHeads) {
		return noBases(model.ReasonNoPullRequestOnBranches)
	}
	if len(heads) == 0 {
		return c.noHeadBases(ctx, issueKey, unread)
	}
	issueRepo, _ := c.RepositoryOf(ctx, issueKey)
	open := slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool { return head.Open })
	ordered := open || c.mergedInOrderAsMain(ctx, heads, scope)
	bases, subjects := pullRequestBases(heads, issueRepo, open, ordered)
	if len(bases) == 0 {
		return c.noHeadBases(ctx, issueKey, unread)
	}
	compared := comparison{bases: bases, unread: unread, subjects: subjects, unordered: !ordered}
	if scope != "" {
		compared.mainListings = c.mainScopedListings(ctx, heads, scope)
	}
	return compared
}

// mainScopedListings is, for a check scoped to repository scope, the listings main made at the same
// rows: main matched a scope by the repository it named a row by (mainMatches), where this read also
// matches a row by its head's repository (repositoryHeads), such as an installed parent's open pull
// request whose head is the fork's commit. Main's subjects were the open rows it matched, else the
// newest merged one, as pullRequestBases chooses, and, in a read at a named commit, each of those
// rows at that commit (issueCIHeads' withNamedCommit) where main had an order. It is nil where both
// reads match the same rows, as the read's own listings are main's there. A read lists a repository
// by these listings only where the listener holds no whole record of it (DeriveCIResults), so it
// asks GitHub no more than main.
func (c *ComparisonReader) mainScopedListings(ctx context.Context, heads []delivery.AttributedHead, scope string) ciListings {
	own := slices.DeleteFunc(slices.Clone(heads), func(head delivery.AttributedHead) bool {
		return !mainMatches(head, scope)
	})
	if len(own) == len(heads) || len(own) == 0 {
		return nil
	}
	open := slices.ContainsFunc(own, func(head delivery.AttributedHead) bool { return head.Open })
	ordered := open || c.mergedInOrder(ctx, own)
	_, subjects := pullRequestBases(own, nil, open, ordered)
	_, listings := ciHeadsOf(subjects)
	if ordered && c.at != NoCommitNamed {
		for _, row := range own {
			if row.HeadSHA == c.at {
				listings.add(row.Newest(), ciOrdinaryRepo(row))
			}
		}
	}
	return listings
}

// mainMatches is whether main's read scoped to repository scope, or naming none (""), matched row:
// main held only the rows its read of the issue's heads returned (AttributedHead.OutsideMain), and
// named a row by its read_via, else its own repository (HeadsAttributedTo's coalesce(read_via,
// repo)), and kept the fork's row of a pull request whose CI repair names the fork alone under the
// fork. Both are the row's ordinary CI repository (ciOrdinaryRepo). Example: a parent's merged pull
// request read through the fork (read_via acme/widgets) was main's row of acme/widgets where the
// issue holds it, and no row of main's where the issue only links it.
func mainMatches(row delivery.AttributedHead, scope string) bool {
	return !row.OutsideMain && (scope == "" || strings.EqualFold(ciOrdinaryRepo(row), scope))
}

func (c *ComparisonReader) noHeadBases(ctx context.Context, issueKey, unread string) comparison {
	if unread == "" {
		return noBases(c.nothingReason(ctx, issueKey))
	}
	compared := noBases(unread)
	compared.unread = unread
	return compared
}

func comparisonKeyFor(check displaymodel.CheckBlock, scope string) comparisonKey {
	key := comparisonKey{issue: check.IssueKey, when: check.When, repo: scope}
	if check.When == docs.CheckWhenBeforeMerge {
		key.branches = strings.Join(check.Branches, " ")
	}
	return key
}

func (c *ComparisonReader) mergedInOrder(ctx context.Context, heads []delivery.AttributedHead) bool {
	rows := make([]delivery.MergeTime, len(heads))
	for index, head := range heads {
		rows[index] = head.MergeTime()
	}
	// A read of an issue's pull request heads orders them as they are stored, under any name; it walks
	// no merge to a landing and crosses no name, so a refresh asks for each row under its own name
	// and reads it as stored (mergeRepository{}).
	return Of(c.server).fillMergeTimes(ctx, &c.Fills, rows, mergeRepository{})
}

// mergedInOrderAsMain is mergedInOrder for a read scoped to repository scope, or naming none ("").
// Main matched a scope by the repository it named a row by, and held only the rows its read of the
// issue's heads returned (mainMatches), and refreshed the merge times of those rows only where it
// matched two or more. A row this read adds by its head's repository (repositoryHeads), such as a
// closed parent's pull request whose head is the fork's commit, a row main did not hold, such as a
// parent's pull request read through the fork that the issue only links, and a row main matched
// alone, are ordered by the merge time the row holds or one this read already refreshed, and are not
// refreshed here: where neither holds one, the rows are not in order. So the read asks GitHub for no
// merge time main did not ask for.
func (c *ComparisonReader) mergedInOrderAsMain(ctx context.Context, heads []delivery.AttributedHead, scope string) bool {
	if len(heads) < 2 {
		return c.mergedInOrder(ctx, heads)
	}
	mainRows := 0
	for _, head := range heads {
		if mainMatches(head, scope) {
			mainRows++
		}
	}
	for _, head := range heads {
		if mainRows >= 2 && mainMatches(head, scope) {
			continue
		}
		row := head.MergeTime()
		if row.MergedAt != nil {
			continue
		}
		if learned, refreshed := c.Fills.Refreshed[mergeRowOf(row.Repo, row.Number)]; !refreshed || learned.Pull.MergedAt == nil {
			return false
		}
	}
	return c.mergedInOrder(ctx, heads)
}

func repositoryHeads(heads []delivery.AttributedHead, repo string) []delivery.AttributedHead {
	var own []delivery.AttributedHead
	for _, head := range heads {
		if head.Names(repo) {
			own = append(own, head)
		}
	}
	return own
}

func newestMergedHead(heads []delivery.AttributedHead) int {
	newest := -1
	for index, head := range heads {
		if !head.Open && (newest < 0 || head.MergeRank < heads[newest].MergeRank) {
			newest = index
		}
	}
	return newest
}

func pullRequestBases(heads []delivery.AttributedHead, issueRepo *string, open, ordered bool) ([]model.CheckBasis, []headSubject) {
	bases := make([]model.CheckBasis, 0, len(heads))
	var subjects []headSubject
	for _, head := range heads {
		basis := headBasis(head, issueRepo)
		bases = append(bases, basis)
		if open && head.Open {
			subjects = append(subjects, headSubject{basis: basis, repo: head.CommitRepo(), listing: ciOrdinaryRepo(head), outsideMain: head.OutsideMain})
		}
	}
	if !open && ordered {
		if newest := newestMergedHead(heads); newest >= 0 {
			subjects = append(subjects, headSubject{basis: bases[newest], repo: heads[newest].CommitRepo(), listing: ciOrdinaryRepo(heads[newest]),
				outsideMain: heads[newest].OutsideMain})
		}
	}
	return bases, subjects
}

func headBasis(head delivery.AttributedHead, issueRepo *string) model.CheckBasis {
	number := head.Number
	basis := model.CheckBasis{Kind: model.CheckBasisPullRequest, Commit: head.HeadSHA, PullRequest: &number, Merged: !head.Open}
	switch {
	case head.LinkedRepo != "":
		basis.Repo = head.LinkedRepo
	case head.HeadRepo != "" && !strings.EqualFold(head.HeadRepo, head.Repo),
		issueRepo != nil && !strings.EqualFold(head.Repo, *issueRepo):
		basis.Repo = head.Repo
	}
	if head.HeadRepo != "" && !strings.EqualFold(head.HeadRepo, head.Repo) {
		basis.HeadRepo = head.HeadRepo
	}
	switch {
	case head.EventAt != nil && (head.CheckedAt == nil || head.EventAt.After(*head.CheckedAt)):
		basis.LearnedAt = &model.BasisLearnedAt{At: *head.EventAt, Kind: model.BasisLearnedUpdatedAt}
	case head.CheckedAt != nil:
		basis.LearnedAt = &model.BasisLearnedAt{At: *head.CheckedAt, Kind: model.BasisLearnedReadAt}
	}
	return basis
}
