package api

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type headProof struct {
	issue, repo, commit string
	number              int
	proven              bool
}

func (c *comparisonReader) rememberHeadProof(issue, repo, commit string, number int, proven bool) {
	if c.headProofs != nil && proven {
		c.headProofs[headProof{issue: issue, repo: strings.ToLower(repo), commit: commit, number: number, proven: proven}] = struct{}{}
	}
}

type basisKey struct {
	repo   string
	commit string
	number int
}

func basisKeyOf(repo string, basis model.CheckBasis) (basisKey, bool) {
	if basis.PullRequest == nil {
		return basisKey{}, false
	}
	if basis.HeadRepo != "" {
		repo = basis.Repo
	}
	return basisKey{repo: strings.ToLower(repo), commit: basis.Commit, number: *basis.PullRequest}, true
}

func (c comparison) unprovenAt(repo string, basis model.CheckBasis) string {
	key, named := basisKeyOf(repo, basis)
	if !named {
		return ""
	}
	return c.unproven[key]
}

func (c comparison) onlyUnprovenNonSubjects(commit string) bool {
	if slices.ContainsFunc(c.subjects, func(subject headSubject) bool { return subject.basis.Commit == commit }) {
		return false
	}
	found := false
	for index, basis := range c.bases {
		if basis.Commit != commit {
			continue
		}
		if index >= len(c.headRepos) || c.unprovenAt(c.headRepos[index], basis) == "" {
			return false
		}
		found = true
	}
	return found
}

func (c *comparisonReader) unprovenBases(heads []delivery.AttributedHead) map[basisKey]string {
	if c.at != noCommitNamed {
		return nil
	}
	var unproven map[basisKey]string
	for _, head := range heads {
		if head.Proven {
			continue
		}
		if unproven == nil {
			unproven = map[basisKey]string{}
		}
		cause := c.unprovenCause(head.RowRepo(), head.Number, head.Incomplete, head.Refused)
		c.met(cause)
		unproven[basisKey{repo: strings.ToLower(head.RowRepo()), commit: head.HeadSHA, number: head.Number}] = cmp.Or(reasonOf([]readCause{cause}), model.ReasonReadFailed)
	}
	return unproven
}

func (c *comparisonReader) unprovenCause(repo string, number int, stamp delivery.EarlierRead, refused bool) readCause {
	if refused {
		return readCause{key: causeKey{dependency: dependencyPull, repo: repo, number: number}, err: earlierReadErr(errRefused, stamp)}
	}
	return *c.pullCause(causeKey{dependency: dependencyHistory, repo: repo, number: number}, repo, number, stamp, errStillUnproven)
}

func (c *comparisonReader) unprovenCIHeads(ctx context.Context, issueKey string) map[ciHeadKey][]delivery.AttributedHead {
	if c.at != noCommitNamed {
		return nil
	}
	heads, err := c.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil
	}
	unproven := map[ciHeadKey][]delivery.AttributedHead{}
	for _, head := range heads {
		if !head.Proven {
			key := ciHeadKeyOf(head.Repo, head.HeadSHA)
			unproven[key] = append(unproven[key], head)
		}
	}
	for _, head := range heads {
		if head.Proven {
			delete(unproven, ciHeadKeyOf(head.Repo, head.HeadSHA))
		}
	}
	return unproven
}
