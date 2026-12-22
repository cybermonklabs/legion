package api

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// results_unproven.go holds what a read that names no commit does with a head or a merge of a
// check's issue whose credit no whole read proved (delivery.AttributedHead.Proven): a row of a
// source a history can change whose marker no whole read wrote, such as a row a cut commit list
// credited, or one the release before wrote. Such a row is neither a head nor a merge to trust for
// the issue it credits. The read reads again, once, side by side (resolveUnproven), before it takes
// any basis or CI subject, the pull request of each such row that its issue's heads read lists. It
// does not read one whose stamp records a read GitHub refused within delivery.CommitPullSettledFor
// (refusedRecently), and reads none where Dispatch has no GitHub App, the issue's heads read fails,
// or the request's end or the pool guard passes it over. A writer stores what it reads, the credit
// and its marker, and a read-only caller lays it on its own request. A row a read proved is a basis
// as any other; one it moved to another issue is no longer this issue's; and one still unproven
// after it, its read incomplete, failed, refused or not made, reads not known: a head is a basis
// whose subject, and each result resultBasisAt places at it, read unknown for read_failed
// (headBases, commitStands, eachSubjectStands), a merge leaves the issue's merges unread
// (mergesIn), and a CI subject taken from such a head is unread (deriveCIResults). Every other
// issue reads such a row as unattributed, as it reads any incomplete row, since an unproven row is
// incomplete (results_comparison.go, unattributedAt). A read that names a commit (`?at=`, and the
// merge bot gate's read at a head) reads none of this: it answers from the stored rows.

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
// issue's heads read lists (attributedHeads), once for each pull request, as a merge-time refresh
// reads it (delivery.Attributor.RefreshPullRequestHead and ReadPullRequestHead, which read its
// whole history where its commits can still decide), and then lays the read-only caller's answers
// in the order of the rows, and records each merged row it read again as the read's merge-time
// refresh of it, with the read again's failure as its cause (recordRefresh), so no read of this
// request reads it again. A row fetchSideBySide passed over, its read again never begun since the
// request ended or the pool guard refused it, holds no such refresh, and an issue whose heads read
// fails lists no row. A row whose last read GitHub refused (refusedRecently) is not read again
// within delivery.CommitPullSettledFor of the stamp that read left, and reads not known for that
// refusal, naming the read. A Dispatch with no GitHub App reads nothing. Each row it passes over
// or reads keeps the cause it would stay unproven for (unprovenCauses): GitHub's refusal, naming
// the read it refused where the row holds its stamp (nameRefusals), the read's error, its history
// read's, or errStillUnproven where it holds none of these.
func (c *comparisonReader) resolveUnproven(ctx context.Context, checks []displaymodel.CheckBlock) {
	if c.server.deps.GitHub == nil {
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
			key := mergeRowOf(head.Repo, head.Number)
			if head.Proven || seen[key] {
				continue
			}
			seen[key] = true
			if refusedRecently(head, now) {
				c.unprovenCauses[key] = readCause{key: causeKey{dependency: dependencyPull, repo: head.Repo, number: head.Number},
					err: earlierReadErr(errRefusedRecently, head.Incomplete)}
				continue
			}
			rows = append(rows, unprovenRow{issue: issue, repo: head.Repo, number: head.Number, merged: !head.Open})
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
			read[index], failed[index] = deps.Attributor.ReadPullRequestHead(fetchCtx, deps.Store.Pool, deps.GitHub, &c.messages,
				row.repo, row.number, now, c.answers)
			return
		}
		failed[index] = deps.Attributor.RefreshPullRequestHead(fetchCtx, deps.Store.Pool, deps.GitHub, deps.Events, &c.messages,
			row.repo, row.number, now)
	}, nil)
	for index, row := range rows {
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
		if row.merged && fetched[index] {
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
			if head.Refused && mergeRowOf(head.Repo, head.Number) == key {
				cause := c.unprovenCauses[key]
				cause.err = earlierReadErr(failed[index], head.Incomplete)
				c.unprovenCauses[key] = cause
			}
		}
	}
}

// refusedRecently is whether head's last read GitHub refused under the current rule within
// delivery.CommitPullSettledFor of now (delivery.AttributedHead.Refused): a refresh that GitHub
// refused the pull request or its repository (delivery.MarkPullRequestHeadChecked), or its whole
// history for good (delivery.commitReadRefusedForGood), stamped its unproven row with itself.
func refusedRecently(head delivery.AttributedHead, now time.Time) bool {
	return head.Refused && head.AttributionRule >= delivery.AttributionRuleVersion &&
		now.Sub(head.Incomplete.At) < delivery.CommitPullSettledFor
}

// basisKey is one pull request head basis by the repository it names ("" for the issue's own,
// headBasis), its commit and its number, which headBases marks unproven and commitStands and
// eachSubjectStands read.
type basisKey struct {
	repo   string
	commit string
	number int
}

// basisKeyOf is basis's key, and false for a basis that names no pull request.
func basisKeyOf(basis model.CheckBasis) (basisKey, bool) {
	if basis.PullRequest == nil {
		return basisKey{}, false
	}
	return basisKey{repo: basis.Repo, commit: basis.Commit, number: *basis.PullRequest}, true
}

// unprovenAt is whether basis is a head of the comparison whose credit no whole read proved.
func (c comparison) unprovenAt(basis model.CheckBasis) bool {
	key, named := basisKeyOf(basis)
	return named && c.unproven[key]
}

// unprovenBases is the key of each of heads that is unproven, as its basis names it beside
// issueRepo (headBasis), in a read that names no commit, and none in a read that names one. Each
// such head's cause is met (unprovenCause), since its results and its subject read not known.
func (c *comparisonReader) unprovenBases(heads []delivery.AttributedHead, issueRepo *string) map[basisKey]bool {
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
		key, _ := basisKeyOf(headBasis(head, issueRepo))
		unproven[key] = true
		c.met(c.unprovenCause(head.Repo, head.Number))
	}
	return unproven
}

// unprovenCause is why pull request number of repo, whose credit no whole read proved, is not
// proven after this read (unprovenCauses): its read again failed or GitHub refused it, its history
// read left it incomplete, or GitHub refused a read of it within delivery.CommitPullSettledFor
// (refusedRecently); errStillUnproven where the read did not read it again, as a Dispatch with no
// GitHub App does not, or where its read again named no error and left it unproven.
func (c *comparisonReader) unprovenCause(repo string, number int) readCause {
	if cause, held := c.unprovenCauses[mergeRowOf(repo, number)]; held {
		return cause
	}
	return readCause{key: causeKey{dependency: dependencyHistory, repo: repo, number: number}, err: errStillUnproven}
}

// unprovenCIHeads is each head of issueKey that is unproven, by its repository as its row spells
// it and its commit (ciHeadKeyOf), in a read that names no commit, and none in a read that names
// one or whose read of the heads failed, which headBases answers.
func (c *comparisonReader) unprovenCIHeads(ctx context.Context, issueKey string) map[ciHeadKey]bool {
	if c.at != noCommitNamed {
		return nil
	}
	heads, err := c.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil
	}
	unproven := map[ciHeadKey]bool{}
	for _, head := range heads {
		if !head.Proven {
			unproven[ciHeadKeyOf(head.Repo, head.HeadSHA)] = true
		}
	}
	return unproven
}
