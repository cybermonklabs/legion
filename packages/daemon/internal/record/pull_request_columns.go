package record

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

type pullRequestJSON struct {
	failing, cancelled, checkRuns, statuses, pushes, moves, run []byte
	conflictRead, forwardRead, conflictNotice                   []byte
	reviewDecision, directReview, reviewFences                  []byte
}

func jsonList[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func encodePullRequestJSON(pr PullRequest, describe string) (pullRequestJSON, error) {
	var c pullRequestJSON
	var err error
	if c.failing, err = json.Marshal(pr.Failing); err != nil {
		return c, fmt.Errorf("%s: encode failing checks: %w", describe, err)
	}
	if c.cancelled, err = json.Marshal(jsonList(pr.Cancelled)); err != nil {
		return c, fmt.Errorf("%s: encode cancelled checks: %w", describe, err)
	}
	if c.checkRuns, err = json.Marshal(pr.CheckRuns); err != nil {
		return c, fmt.Errorf("%s: encode check runs: %w", describe, err)
	}
	if c.statuses, err = json.Marshal(jsonList(pr.Statuses)); err != nil {
		return c, fmt.Errorf("%s: encode commit statuses: %w", describe, err)
	}
	if c.pushes, err = json.Marshal(jsonList(pr.Pushes)); err != nil {
		return c, fmt.Errorf("%s: encode pushes: %w", describe, err)
	}
	if c.moves, err = json.Marshal(jsonList(pr.Moves)); err != nil {
		return c, fmt.Errorf("%s: encode moves: %w", describe, err)
	}
	if pr.Run != nil {
		if c.run, err = json.Marshal(pr.Run); err != nil {
			return c, fmt.Errorf("%s: encode the head run: %w", describe, err)
		}
	}
	if pr.ConflictRead != nil {
		if c.conflictRead, err = json.Marshal(pr.ConflictRead); err != nil {
			return c, fmt.Errorf("%s: encode the first conflicting read: %w", describe, err)
		}
	}
	if pr.ForwardRead != nil {
		if c.forwardRead, err = json.Marshal(pr.ForwardRead); err != nil {
			return c, fmt.Errorf("put pull request for %s: encode the forward-merge read: %w", pr.Issue, err)
		}
	}
	if pr.ConflictNotice != nil {
		if c.conflictNotice, err = json.Marshal(pr.ConflictNotice); err != nil {
			return c, fmt.Errorf("%s: encode the conflict notice: %w", describe, err)
		}
	}
	if pr.ReviewDecision != nil {
		if c.reviewDecision, err = json.Marshal(pr.ReviewDecision); err != nil {
			return c, fmt.Errorf("%s: encode the review decision: %w", describe, err)
		}
	}
	if pr.DirectReview != nil {
		if c.directReview, err = json.Marshal(pr.DirectReview); err != nil {
			return c, fmt.Errorf("%s: encode the direct review: %w", describe, err)
		}
	}
	if len(pr.ReviewFences) > 0 {
		if c.reviewFences, err = json.Marshal(pr.ReviewFences); err != nil {
			return c, fmt.Errorf("%s: encode the review fences: %w", describe, err)
		}
	}
	return c, nil
}

func (c pullRequestJSON) decodeInto(pr *PullRequest) error {
	if err := json.Unmarshal(c.failing, &pr.Failing); err != nil {
		return fmt.Errorf("decode failing checks: %w", err)
	}
	if err := json.Unmarshal(c.cancelled, &pr.Cancelled); err != nil {
		return fmt.Errorf("decode cancelled checks: %w", err)
	}
	if err := json.Unmarshal(c.checkRuns, &pr.CheckRuns); err != nil {
		return fmt.Errorf("decode check runs: %w", err)
	}
	if err := json.Unmarshal(c.statuses, &pr.Statuses); err != nil {
		return fmt.Errorf("decode commit statuses: %w", err)
	}
	if err := json.Unmarshal(c.pushes, &pr.Pushes); err != nil {
		return fmt.Errorf("decode pushes: %w", err)
	}
	if err := json.Unmarshal(c.moves, &pr.Moves); err != nil {
		return fmt.Errorf("decode moves: %w", err)
	}
	if c.run != nil {
		if err := json.Unmarshal(c.run, &pr.Run); err != nil {
			return fmt.Errorf("decode the head run: %w", err)
		}
	}
	if c.conflictRead != nil {
		if err := json.Unmarshal(c.conflictRead, &pr.ConflictRead); err != nil {
			return fmt.Errorf("decode the first conflicting read: %w", err)
		}
	}
	if c.forwardRead != nil {
		if err := json.Unmarshal(c.forwardRead, &pr.ForwardRead); err != nil {
			return fmt.Errorf("decode the forward-merge read: %w", err)
		}
	}
	if c.conflictNotice != nil {
		if err := json.Unmarshal(c.conflictNotice, &pr.ConflictNotice); err != nil {
			return fmt.Errorf("decode the conflict notice: %w", err)
		}
	}
	if c.reviewDecision != nil {
		if err := json.Unmarshal(c.reviewDecision, &pr.ReviewDecision); err != nil {
			return fmt.Errorf("decode the review decision: %w", err)
		}
	}
	if c.directReview != nil {
		if err := json.Unmarshal(c.directReview, &pr.DirectReview); err != nil {
			return fmt.Errorf("decode the direct review: %w", err)
		}
	}
	if c.reviewFences != nil {
		if err := json.Unmarshal(c.reviewFences, &pr.ReviewFences); err != nil {
			return fmt.Errorf("decode the review fences: %w", err)
		}
	}
	return nil
}

// StoredPullRequest reads back what PutPullRequest writes to a fresh row, without a database.
// It has no plan, link, draft observation or prior merge-read fence to read.
func StoredPullRequest(pr PullRequest) (PullRequest, error) {
	describe := fmt.Sprintf("store pull request %s#%d of %s", pr.Repo, pr.Number, pr.Issue)
	if pr.readBy != "" {
		return PullRequest{}, fmt.Errorf("%s: the record was read by %s", describe, pr.readBy)
	}
	cols, err := encodePullRequestJSON(pr, describe)
	if err != nil {
		return PullRequest{}, err
	}
	read := PullRequest{Issue: pr.Issue, Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: pr.Base, BaseMoved: pr.BaseMoved,
		HeadSHA: pr.HeadSHA, Generation: pr.Generation, Snapshot: pr.Snapshot, ReviewSeen: ReviewOrder{ID: pr.ReviewSeen.ID},
		ReviewApplied: ReviewOrder{ID: pr.ReviewApplied.ID}, ReviewAppliedHead: pr.ReviewAppliedHead,
		State: pr.State, CheckedHead: pr.CheckedHead, Mergeability: pr.Mergeability, MergeState: pr.MergeState,
		HeadChecks: pr.HeadChecks, NullMergeableReads: pr.NullMergeableReads, ConflictingHead: pr.ConflictingHead,
		MergeSHA: pr.MergeSHA, MergedAsOwn: pr.MergedAsOwn}
	if len(pr.DismissedReviewIDs) != 0 {
		read.DismissedReviewIDs = slices.Clone(pr.DismissedReviewIDs)
	}
	if pr.ReviewsRequested != nil {
		n := *pr.ReviewsRequested
		read.ReviewsRequested = &n
	}
	for _, column := range []struct {
		from time.Time
		to   *time.Time
	}{{pr.HeadUpdatedAt, &read.HeadUpdatedAt}, {pr.ReviewSeen.SubmittedAt, &read.ReviewSeen.SubmittedAt},
		{pr.NullMergeableSince, &read.NullMergeableSince}, {pr.EvidenceReadAt, &read.EvidenceReadAt}, {pr.StateReadAt, &read.StateReadAt},
		{pr.ReviewApplied.SubmittedAt, &read.ReviewApplied.SubmittedAt}, {time.Time{}, &read.MergeReadFence}} {
		if *column.to, err = storedTimestamptz(column.from); err != nil {
			return PullRequest{}, fmt.Errorf("%s: %w", describe, err)
		}
	}
	if !pr.MergedAt.IsZero() {
		if read.MergedAt, err = storedTimestamptz(pr.MergedAt); err != nil {
			return PullRequest{}, fmt.Errorf("%s: %w", describe, err)
		}
	}
	if err := cols.decodeInto(&read); err != nil {
		return PullRequest{}, fmt.Errorf("%s: %w", describe, err)
	}
	if read.SettledHeads, err = storedSettledHeads(settledOfPullRequest, pr.SettledHeads); err != nil {
		return PullRequest{}, fmt.Errorf("%s: %w", describe, err)
	}
	if read.Run != nil {
		if read.Run.Settled, err = storedSettledHeads(settledOfHeadRun, pr.Run.Settled); err != nil {
			return PullRequest{}, fmt.Errorf("%s: %w", describe, err)
		}
	}
	return read, nil
}

func storedTimestamptz(t time.Time) (time.Time, error) {
	codec := pgtype.TimestamptzCodec{}
	from := pgtype.Timestamptz{Time: t, Valid: true}
	var buf [8]byte
	encoded, err := codec.PlanEncode(nil, pgtype.TimestamptzOID, pgtype.BinaryFormatCode, from).Encode(from, buf[:0])
	if err != nil {
		return time.Time{}, fmt.Errorf("encode the time %s: %w", t, err)
	}
	var to pgtype.Timestamptz
	if err := codec.PlanScan(nil, pgtype.TimestamptzOID, pgtype.BinaryFormatCode, &to).Scan(encoded, &to); err != nil {
		return time.Time{}, fmt.Errorf("decode the time %s: %w", t, err)
	}
	return to.Time, nil
}

func storedSettledHeads(kind string, entries []Settlement) ([]Settlement, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	read := make([]Settlement, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if seen[entry.Head] {
			return nil, fmt.Errorf("write the settled heads: two %s entries of head %s", kind, entry.Head)
		}
		seen[entry.Head] = true
		fence, err := json.Marshal(fenceOfEntry(entry))
		if err != nil {
			return nil, fmt.Errorf("encode the settled heads: %w", err)
		}
		got, err := entryOfFence(entry.Head, fence)
		if err != nil {
			return nil, err
		}
		read = append(read, got)
	}
	return read, nil
}
