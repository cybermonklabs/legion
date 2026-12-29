package api

import (
	"context"
	"regexp"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// pullRequestNamePattern finds #7, GH-7, owner/repo#7, the end of an address of a pull request and the branch of a merge
// queue (/pr-7-). GitHub serves a pull request under /issues/ too. The last group is empty where the number ends: #7f3a00
// is a colour.
var pullRequestNamePattern = regexp.MustCompile(`(?i)(?:([a-z0-9][a-z0-9-]*/[a-z0-9._-]+)(?:#|/pulls?/|/issues/)|#|\bgh-|/pull/|/pr-)([1-9][0-9]{0,8})([0-9a-z_]?)`)

// pullRequestsNamedIn is each pull request that output names. A number without a repository is one of repo.
func pullRequestsNamedIn(output, repo string) []delivery.PullRequestKey {
	var named []delivery.PullRequestKey
	for _, match := range pullRequestNamePattern.FindAllStringSubmatchIndex(output, -1) {
		// &#39; is a character of HTML.
		escaped := output[match[0]] == '#' && match[0] > 0 && output[match[0]-1] == '&'
		if match[6] != match[7] || escaped {
			continue
		}
		pull := delivery.PullRequestKey{Repo: repo}
		if match[2] >= 0 {
			pull.Repo = refs.RepoKey(output[match[2]:match[3]])
		}
		pull.Number, _ = strconv.Atoi(output[match[4]:match[5]])
		if !slices.Contains(named, pull) {
			named = append(named, pull)
		}
	}
	return named
}

// withholdCIOutput takes the output of the CI runs out of each result whose output names a pull request that the reader
// may not know, or an issue that is hidden from them. Any App can write into a run, so no stored list says what an output
// names, and a title without a number passes. Whether a number is hidden or Dispatch has never stored it, the reader gets
// the same words.
func (s *server) withholdCIOutput(ctx context.Context, proved []provedCI) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var results []*displaymodel.CheckResult
	var texts []string
	var named [][]delivery.PullRequestKey
	numbers := map[string][]int{}
	for _, p := range proved {
		for i := range p.check.Results {
			result := &p.check.Results[i]
			if result.ObservedWithoutOutput == "" || result.Observed == result.ObservedWithoutOutput {
				continue
			}
			pulls := pullRequestsNamedIn(result.Observed, refs.RepoKey(deref(result.CommitRepo)))
			for _, pull := range pulls {
				numbers[pull.Repo] = append(numbers[pull.Repo], pull.Number)
			}
			results, texts, named = append(results, result), append(texts, result.Observed), append(named, pulls)
		}
	}
	if len(results) == 0 {
		return nil
	}
	ctx, tx, viewer, err := s.beginItemRead(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	visible := make(map[string]mergeBotVisibility, len(numbers))
	for repo, asked := range numbers {
		if visible[repo], err = s.readMergeBotVisibility(ctx, tx, viewer, repo, asked); err != nil {
			return err
		}
	}
	kept := make([]*string, len(texts))
	for i := range texts {
		kept[i] = &texts[i]
	}
	if err := s.withholdRelationshipText(ctx, tx, kept...); err != nil {
		return err
	}
	for i, result := range results {
		if texts[i] == "" || slices.ContainsFunc(named[i], func(pull delivery.PullRequestKey) bool { return !visible[pull.Repo].knows([]int{pull.Number}) }) {
			result.Observed = result.ObservedWithoutOutput
		}
	}
	return nil
}
