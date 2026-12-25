package api

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type unprovenRow struct {
	issue  string
	repo   string
	number int
	merged bool
}

func (c *comparisonReader) resolveUnproven(ctx context.Context, checks []displaymodel.CheckBlock) {
	if c.server.deps.resultsGitHub() == nil {
		return
	}
	now := c.server.resultsNow()
	seen := map[mergeRow]bool{}
	var rows []unprovenRow
	var issues []string
	for _, check := range checks {
		if !slices.Contains(issues, check.IssueKey) {
			issues = append(issues, check.IssueKey)
		}
	}
	for _, issue := range issues {
		heads, err := c.attributedHeads(ctx, issue)
		if err != nil {
			continue
		}
		for _, head := range heads {
			repo := head.Repo
			key := mergeRowOf(repo, head.Number)
			if head.Proven || seen[key] {
				continue
			}
			seen[key] = true
			if refusedRecently(head, now) {
				c.unprovenCauses[key] = readCause{key: causeKey{dependency: dependencyPull, repo: repo, number: head.Number},
					err: earlierReadErr(errRefusedRecently, head.Incomplete)}
				continue
			}
			rows = append(rows, unprovenRow{issue: issue, repo: repo, number: head.Number, merged: !head.Open})
		}
	}
	if len(rows) == 0 {
		return
	}
	deps := c.server.deps
	read := make([]delivery.CommitPulls, len(rows))
	failed := make([]error, len(rows))
	fetched := make([]bool, len(rows))
	fetchSideBySide(ctx, c.server.callSlots(), len(rows), nil, func(fetchCtx context.Context, index int) {
		row := rows[index]
		fetched[index] = true
		if c.readOnly {
			read[index], failed[index] = deps.Attributor.ReadPullRequestHead(fetchCtx, deps.Store.Pool, deps.resultsGitHub(), &c.messages,
				row.repo, row.number, now, c.answers)
			return
		}
		failed[index] = deps.Attributor.RefreshPullRequestHead(fetchCtx, deps.Store.Pool, deps.resultsGitHub(), deps.Events, &c.messages,
			row.repo, row.number, now)
	}, nil)
	for index, row := range rows {
		if !fetched[index] {
			continue
		}
		if c.readOnly {
			c.answers.Add(read[index])
		}
		key := mergeRowOf(row.repo, row.number)
		if failed[index] != nil {
			c.log.Warn("dispatch: read again a pull request whose credit no whole read proved",
				"repo", row.repo, "number", row.number, "error", failed[index])
			c.unprovenCauses[key] = readCause{key: causeKey{dependency: dependencyPull, repo: row.repo, number: row.number}, err: failed[index]}
		} else {
			c.unprovenCauses[key] = readCause{key: causeKey{dependency: dependencyHistory, repo: row.repo, number: row.number},
				err: cmp.Or(c.messages.ReadError(row.repo, row.number), errStillUnproven)}
		}
		if row.merged {
			c.server.recordRefresh(ctx, c.fills, row.repo, row.number, failed[index])
		}
	}
	c.fills.generation++
	c.nameRefusals(ctx, rows, failed)
}

func (c *comparisonReader) nameRefusals(ctx context.Context, rows []unprovenRow, failed []error) {
	for index, row := range rows {
		if !delivery.PullRequestRefused(failed[index]) {
			continue
		}
		heads, err := c.attributedHeads(ctx, row.issue)
		if err != nil {
			continue
		}
		key := mergeRowOf(row.repo, row.number)
		for _, head := range heads {
			if head.Refused && mergeRowOf(head.Repo, head.Number) == key {
				cause := c.unprovenCauses[key]
				cause.err = earlierReadErr(failed[index], head.Incomplete)
				c.unprovenCauses[key] = cause
			}
		}
	}
}

func refusedRecently(head delivery.AttributedHead, now time.Time) bool {
	return head.Refused && head.AttributionRule >= delivery.AttributionRuleVersion &&
		now.Sub(head.Incomplete.At) < delivery.CommitPullSettledFor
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
	return basisKey{repo: strings.ToLower(repo), commit: basis.Commit, number: *basis.PullRequest}, true
}

func (c comparison) unprovenAt(repo string, basis model.CheckBasis) bool {
	key, named := basisKeyOf(repo, basis)
	return named && c.unproven[key]
}

func (c *comparisonReader) unprovenBases(heads []delivery.AttributedHead) map[basisKey]bool {
	if c.at != noCommitNamed {
		return nil
	}
	var unproven map[basisKey]bool
	for _, head := range heads {
		if head.Proven {
			continue
		}
		if unproven == nil {
			unproven = map[basisKey]bool{}
		}
		unproven[basisKey{repo: strings.ToLower(head.Repo), commit: head.HeadSHA, number: head.Number}] = true
		c.met(c.unprovenCause(head.Repo, head.Number, head.Incomplete))
	}
	return unproven
}

func (c *comparisonReader) unprovenCause(repo string, number int, stamp delivery.EarlierRead) readCause {
	if cause, held := c.unprovenCauses[mergeRowOf(repo, number)]; held {
		return cause
	}
	return readCause{key: causeKey{dependency: dependencyHistory, repo: repo, number: number}, err: earlierReadErr(errStillUnproven, stamp)}
}

// unprovenCIHeads is, by commit (ciHeadKeyOf), the unproven heads of issueKey at each commit where
// no proven head of issueKey is (CIHeadFor takes proven heads first), in a read that names no commit, and
// none in a read that names one or whose read of the heads failed.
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
			key := ciHeadKeyAt(head.Newest())
			unproven[key] = append(unproven[key], head)
		}
	}
	for _, head := range heads {
		if head.Proven {
			delete(unproven, ciHeadKeyAt(head.Newest()))
		}
	}
	return unproven
}
