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
// credited before Dispatch read whole histories, or one the release before wrote. Such a row is
// neither a head nor a merge to trust for the issue it credits. The read reads each such row's
// pull request again, once, side by side (resolveUnproven), before it takes any basis or CI
// subject; a writer stores what it reads, the credit and its marker, and a read-only caller lays
// it on its own request. A row a read proved is a basis as any other; one it moved to another
// issue is no longer this issue's; and one still unproven after that read, its read incomplete,
// failed or refused for good, reads not known: a head is a basis whose results and subject read
// unknown for read_failed (headBases, commitStands, eachSubjectStands), a merge leaves the issue's
// merges unread (mergesIn), and a CI subject taken from such a head is unread (deriveCIResults).
// Every other issue reads such a row as unattributed, as it reads any incomplete row, since an
// unproven row is incomplete (results_comparison.go, unattributedAt). A read that names a commit
// (`?at=`, and the merge bot gate's read at a head) reads none of this: it answers from the stored
// rows as it always has.

// unprovenRow is one row resolveUnproven reads again: its repository as the row spells it, its
// number, and whether it merged.
type unprovenRow struct {
	repo   string
	number int
	merged bool
}

// resolveUnproven reads again, side by side under the read's call slots (fetchSideBySide), the
// pull request of each head and merge of the issues checks name that is unproven, once for each
// pull request, as a merge-time refresh reads it (delivery.Attributor.RefreshPullRequestHead and
// ReadPullRequestHead, which read its whole history), and then lays the read-only caller's answers
// in the order of the rows, and records each merged row as the read's merge-time refresh of it
// (mergeTimeFills), so no read of this request reads it again. A row whose read GitHub refused
// for good (refusedRecently) is not read again within delivery.CommitPullSettledFor of the stamp
// that read left, and reads not known. A Dispatch with no GitHub App reads nothing. Each row it
// passes over or reads keeps the cause it would stay unproven for (unprovenCauses): GitHub's
// refusal, the read's error, or its history read's.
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
				c.unprovenCauses[key] = readCause{key: causeKey{dependency: dependencyHistory, repo: head.Repo, number: head.Number}, err: errRefusedForGood}
				continue
			}
			rows = append(rows, unprovenRow{repo: head.Repo, number: head.Number, merged: !head.Open})
		}
	}
	if len(rows) == 0 {
		return
	}
	deps := c.server.deps
	read := make([]delivery.CommitPulls, len(rows))
	failed := make([]error, len(rows))
	fetchSideBySide(ctx, len(rows), func(fetchCtx context.Context, index int) {
		row := rows[index]
		if c.readOnly {
			read[index], failed[index] = deps.Attributor.ReadPullRequestHead(fetchCtx, deps.Store.Pool, deps.GitHub, &c.messages,
				row.repo, row.number, now, c.answers)
			return
		}
		failed[index] = deps.Attributor.RefreshPullRequestHead(fetchCtx, deps.Store.Pool, deps.GitHub, deps.Events, &c.messages,
			row.repo, row.number, now)
	})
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
		if !row.merged {
			continue
		}
		var learned refreshedMerge
		pull, found, err := delivery.MergedPullRequestOf(ctx, deps.Store.Pool, row.repo, row.number, c.answers)
		if err != nil {
			c.log.Warn("dispatch: read a merged pull request read again", "repo", row.repo, "number", row.number, "error", err)
			learned.cause = &readCause{key: causeKey{dependency: dependencyMergedPull, repo: row.repo, number: row.number}, err: err}
		} else {
			learned = refreshedMerge{pull: pull, found: found}
		}
		if c.fills.refreshed == nil {
			c.fills.refreshed = map[mergeRow]refreshedMerge{}
		}
		c.fills.refreshed[mergeRowOf(row.repo, row.number)] = learned
	}
	c.fills.generation++
}

// refusedRecently is whether head's last read GitHub refused for good within
// delivery.CommitPullSettledFor of now: an unproven row stamped read under the current rule, which
// a refresh whose whole history GitHub refused for good leaves (delivery.commitReadRefusedForGood),
// as delivery.MarkPullRequestHeadChecked does for a pull request it could not read.
func refusedRecently(head delivery.AttributedHead, now time.Time) bool {
	return head.CheckedAt != nil && head.AttributionRule >= delivery.AttributionRuleVersion &&
		now.Sub(*head.CheckedAt) < delivery.CommitPullSettledFor
}

// basisKey is one pull request head basis by its commit and number, which headBases marks
// unproven and commitStands and eachSubjectStands read.
type basisKey struct {
	commit string
	number int
}

// basisKeyOf is basis's key, and false for a basis that names no pull request.
func basisKeyOf(basis model.CheckBasis) (basisKey, bool) {
	if basis.PullRequest == nil {
		return basisKey{}, false
	}
	return basisKey{commit: basis.Commit, number: *basis.PullRequest}, true
}

// unprovenAt is whether basis is a head of the comparison whose credit no whole read proved.
func (c comparison) unprovenAt(basis model.CheckBasis) bool {
	key, named := basisKeyOf(basis)
	return named && c.unproven[key]
}

// unprovenBases is the key of each of heads that is unproven, in a read that names no commit, and
// none in a read that names one. Each such head's cause is met (unprovenCause), since its results
// and its subject read not known.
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
		unproven[basisKey{commit: head.HeadSHA, number: head.Number}] = true
		c.met(c.unprovenCause(head.Repo, head.Number))
	}
	return unproven
}

// unprovenCause is why pull request number of repo, whose credit no whole read proved, is not
// proven after this read (unprovenCauses): its read again failed, its history read left it
// incomplete, or GitHub refused its history for good a moment ago; errStillUnproven where the
// read did not read it again, as a Dispatch with no GitHub App does not.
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
