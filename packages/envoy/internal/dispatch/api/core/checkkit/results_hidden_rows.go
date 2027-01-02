package checkkit

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CloseRepositories learns which of the repositories that checks name in ci_repo are closed to the caller. A check in one of them
// is then compared as in a repository of which Dispatch holds nothing. A merge gate answers for no caller and never calls it.
func (c *ComparisonReader) CloseRepositories(ctx context.Context, checks []displaymodel.CheckBlock) error {
	var scopes []string
	for _, check := range checks {
		if scope := CiRepoScope(check); scope != "" && !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	if len(scopes) == 0 {
		return nil
	}
	return c.server.WithRowReader(ctx, func(q store.Queryer, reader delivery.RowReader) (err error) {
		if !reader.SeesEveryRow() {
			c.closed, err = delivery.ClosedRepositories(ctx, q, scopes, reader)
		}
		return err
	})
}

func comparedInClosed(check displaymodel.CheckBlock) comparison {
	compared := noBases(model.ReasonNoPullRequestOrBranch)
	if check.When == CheckWhenAfterMerge {
		compared = noBases(model.ReasonNotMerged)
	}
	if ReadsTheLiveDeploy(check) {
		compared.live, compared.deployReason = true, "no_deploy"
	}
	return compared
}

type namedPull struct {
	repo   string
	number int
}

func pullNamedBy(basis model.CheckBasis) namedPull {
	if basis.PullRequest == nil {
		return namedPull{}
	}
	return namedPull{repo: strings.ToLower(basis.Repo), number: *basis.PullRequest}
}

// hiddenRows is what the answers about an issue's checks name that is hidden from the caller: the pull requests that they are
// compared with, as a basis names them, and the commits that CI was read at.
type hiddenRows struct {
	pulls   map[namedPull]bool
	commits map[CiHeadKey]bool
}

func (c *ComparisonReader) hiddenRowsOf(ctx context.Context, compared []comparison) (hiddenRows, error) {
	hidden := hiddenRows{pulls: map[namedPull]bool{}, commits: map[CiHeadKey]bool{}}
	named := map[delivery.PullRequestKey]namedPull{}
	commits := map[string][]string{}
	for index := range compared {
		for at, pull := range compared[index].pulls {
			named[pull] = pullNamedBy(compared[index].bases[at])
		}
		for head := range compared[index].ci {
			if !slices.Contains(commits[head.repo], head.commit) {
				commits[head.repo] = append(commits[head.repo], head.commit)
			}
		}
	}
	if len(named) == 0 && len(commits) == 0 {
		return hidden, nil
	}
	return hidden, c.server.WithRowReader(ctx, func(q store.Queryer, reader delivery.RowReader) error {
		if reader.SeesEveryRow() {
			return nil
		}
		pulls := slices.Collect(maps.Keys(named))
		unseen, err := delivery.HiddenPullRequests(ctx, q, pulls, reader)
		if err != nil {
			return err
		}
		for index, pull := range pulls {
			if unseen[index] {
				hidden.pulls[named[pull]] = true
			}
		}
		for repo, asked := range commits {
			unseen, err := delivery.HiddenCommits(ctx, q, repo, asked, reader)
			if err != nil {
				return err
			}
			for _, commit := range asked {
				if unseen[strings.ToLower(commit)] {
					hidden.commits[CiHeadKey{repo: repo, commit: commit}] = true
				}
			}
		}
		return nil
	})
}

// derived is the results that Dispatch derived from CI at a hidden commit.
func (h hiddenRows) derived(compared comparison) map[string]bool {
	results := map[string]bool{}
	for head, ci := range compared.ci {
		if h.commits[head] && ci != nil && ci.Result != "" {
			results[ci.Result] = true
		}
	}
	return results
}

// withhold takes the hidden pull requests, and what CI said at the hidden commits, out of check. What the check answers stays.
func (h hiddenRows) withhold(check *displaymodel.CheckBlock, compared comparison) {
	if len(h.pulls) != 0 {
		hides := func(basis model.CheckBasis) bool { return h.pulls[pullNamedBy(basis)] }
		shown := slices.DeleteFunc(slices.Clone(check.ComparedWith), hides)
		if len(shown) == 0 && len(check.ComparedWith) != 0 {
			check.ComparedNothing = model.ReasonNoPullRequestOrBranch
		}
		check.ComparedWith = shown
		check.PassStands.Subjects = slices.DeleteFunc(slices.Clone(check.PassStands.Subjects), func(subject model.PassStandsSubject) bool { return hides(subject.Basis) })
		for index := range check.Results {
			if stands := check.Results[index].CommitStands; stands != nil && stands.Basis != nil && hides(*stands.Basis) {
				stands.Basis = nil
			}
		}
	}
	shown := compared
	shown.ci = maps.Clone(compared.ci)
	maps.DeleteFunc(shown.ci, func(head CiHeadKey, _ *model.CheckCI) bool { return h.commits[head] })
	if len(shown.ci) == len(compared.ci) {
		return
	}
	hides := func(ci *model.CheckCI) bool { return ci != nil && h.commits[ciHeadKeyOf(ci.Repo, ci.Commit)] }
	check.PassStands.Subjects = slices.Clone(check.PassStands.Subjects)
	for index := range check.PassStands.Subjects {
		if subject := &check.PassStands.Subjects[index]; hides(subject.CI) {
			subject.CI = nil
		}
	}
	if hides(check.CI) || check.CI != nil && check.CI.Case == ciCaseNotDerivedAt {
		check.CI = nil
	}
	check.CIUnread = ciUnread(*check, shown)
}
