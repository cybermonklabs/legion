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

// results_unproven.go holds what a read that names no commit does with an unproven head or merge
// of a check's issue (delivery.AttributedHead.Proven). Such a row is neither a head nor a merge to
// trust for the issue it credits. A read that names a commit (`?at=`, the merge bot gate's read at
// a head) does none of this.

// unprovenRow is one row resolveUnproven reads again: the issue whose heads named it, its
// repository as the row spells it, its number, and whether it merged.
type unprovenRow struct {
	issue  string
	repo   string
	number int
	merged bool
}

// resolveUnproven reads again, side by side under the read's call slots (fetchSideBySide), the
// pull request of each head and merge of the issues checks name that is unproven and that its
// issue's heads read lists (attributedHeads), once for each pull request: a writer through
// delivery.Attributor.RefreshPullRequestHead, and a read-only caller through ReadPullRequestHead,
// whose answers it lays in the order of the rows. It records each merged row it read again as the
// read's refresh of it (recordRefresh). It reads nothing where Dispatch reads no GitHub
// (Deps.resultsGitHub), and no row whose stamp records a refusal that a read under the current
// rule made within delivery.CommitPullSettledFor (refusedRecently), whose cause is that refusal,
// naming the read that met it. Each row it read again keeps the cause it would stay unproven for
// (unprovenCauses): the read again's error, naming the read GitHub refused where the row holds its
// stamp (nameRefusals), its history read's error, or errStillUnproven. A row fetchSideBySide
// passed over keeps none (unprovenCause).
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
			// headBases answers the failed read for each check it reaches.
			continue
		}
		for _, head := range heads {
			repo := head.RowRepo()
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

// nameRefusals names, in the cause of each of rows whose read again GitHub refused
// (delivery.PullRequestRefused), the read GitHub refused, by the stamp that read left on the row
// (delivery.AttributedHead.Incomplete), as the issue's heads read after it hold it. A row the
// refusal stamped no read on, one whose attribution was complete, names none.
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
			if head.Refused && mergeRowOf(head.RowRepo(), head.Number) == key {
				cause := c.unprovenCauses[key]
				cause.err = earlierReadErr(failed[index], head.Incomplete)
				c.unprovenCauses[key] = cause
			}
		}
	}
}

// refusedRecently is whether head's stamp records a refusal (delivery.AttributedHead.Refused) that
// a read under the current rule made within delivery.CommitPullSettledFor of now.
func refusedRecently(head delivery.AttributedHead, now time.Time) bool {
	return head.Refused && head.AttributionRule >= delivery.AttributionRuleVersion &&
		now.Sub(head.Incomplete.At) < delivery.CommitPullSettledFor
}

// basisKey is one pull request head basis by the repository of its head's row, lowercased, its
// commit and its number, which headBases marks unproven and commitStands and eachSubjectStands
// read.
type basisKey struct {
	repo   string
	commit string
	number int
}

// basisKeyOf is the key of basis, the basis of a head of repo's row, and false for a basis that
// names no pull request.
func basisKeyOf(repo string, basis model.CheckBasis) (basisKey, bool) {
	if basis.PullRequest == nil {
		return basisKey{}, false
	}
	return basisKey{repo: strings.ToLower(repo), commit: basis.Commit, number: *basis.PullRequest}, true
}

// unprovenAt is whether basis, the basis of a head of repo's row, is an unproven head of the
// comparison.
func (c comparison) unprovenAt(repo string, basis model.CheckBasis) bool {
	key, named := basisKeyOf(repo, basis)
	return named && c.unproven[key]
}

// unprovenBases is the key of each of heads that is unproven, in a read that names no commit, and
// none in a read that names one. Each such head's cause is met (unprovenCause).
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
		c.met(c.unprovenCause(head.RowRepo(), head.Number, head.Incomplete))
	}
	return unproven
}

// unprovenCause is why pull request number of repo, the key of an unproven row, is not proven
// after this read: the cause resolveUnproven kept for it (unprovenCauses), and where it kept none,
// since this read did not read it again, errStillUnproven naming the read stamp names, where the
// row holds a stamp (earlierReadErr).
func (c *comparisonReader) unprovenCause(repo string, number int, stamp delivery.EarlierRead) readCause {
	if cause, held := c.unprovenCauses[mergeRowOf(repo, number)]; held {
		return cause
	}
	return readCause{key: causeKey{dependency: dependencyHistory, repo: repo, number: number}, err: earlierReadErr(errStillUnproven, stamp)}
}

// unprovenCIHeads is, by repository and commit (ciHeadKeyOf), the unproven heads of issueKey at each
// repository and commit where no proven head of issueKey is, in a read that names no commit, and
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
