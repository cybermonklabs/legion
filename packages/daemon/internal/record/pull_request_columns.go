package record

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// pullRequestJSON is a pull request's columns that hold JSON, as PutPullRequest writes them
// and scanPullRequest reads them: failing and check_runs as the record holds them, a nil list as
// null; cancelled, statuses, pushes and head_moves as a list even where the record holds nil; and
// head_run, conflict_read, merge_forward and conflict_notice null where the record holds none.
type pullRequestJSON struct {
	failing, cancelled, checkRuns, statuses, pushes, moves, run, conflictRead, mergeForward, conflictNotice []byte
}

// encodePullRequestJSON is pr's JSON columns as PutPullRequest writes them.
func encodePullRequestJSON(pr PullRequest) (pullRequestJSON, error) {
	var c pullRequestJSON
	var err error
	if c.failing, err = json.Marshal(pr.Failing); err != nil {
		return c, fmt.Errorf("encode failing checks: %w", err)
	}
	if c.cancelled, err = json.Marshal(append([]string{}, pr.Cancelled...)); err != nil {
		return c, fmt.Errorf("encode cancelled checks: %w", err)
	}
	if c.checkRuns, err = json.Marshal(pr.CheckRuns); err != nil {
		return c, fmt.Errorf("encode check runs: %w", err)
	}
	if c.statuses, err = json.Marshal(append([]CommitStatus{}, pr.Statuses...)); err != nil {
		return c, fmt.Errorf("encode commit statuses: %w", err)
	}
	if c.pushes, err = json.Marshal(append([]ClassifiedPush{}, pr.Pushes...)); err != nil {
		return c, fmt.Errorf("encode pushes: %w", err)
	}
	if c.moves, err = json.Marshal(append([]Move{}, pr.Moves...)); err != nil {
		return c, fmt.Errorf("encode moves: %w", err)
	}
	// No head run is null, and so are no first conflicting read, no ask to merge forward and no
	// conflict notice.
	if pr.Run != nil {
		if c.run, err = json.Marshal(pr.Run); err != nil {
			return c, fmt.Errorf("encode the head run: %w", err)
		}
	}
	if pr.ConflictRead != nil {
		if c.conflictRead, err = json.Marshal(pr.ConflictRead); err != nil {
			return c, fmt.Errorf("encode the first conflicting read: %w", err)
		}
	}
	if pr.MergeForward != nil {
		if c.mergeForward, err = json.Marshal(pr.MergeForward); err != nil {
			return c, fmt.Errorf("encode the ask to merge forward: %w", err)
		}
	}
	if pr.ConflictNotice != nil {
		if c.conflictNotice, err = json.Marshal(pr.ConflictNotice); err != nil {
			return c, fmt.Errorf("encode the conflict notice: %w", err)
		}
	}
	return c, nil
}

// decodeInto reads c into pr as scanPullRequest does.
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
	if c.mergeForward != nil {
		if err := json.Unmarshal(c.mergeForward, &pr.MergeForward); err != nil {
			return fmt.Errorf("decode the ask to merge forward: %w", err)
		}
	}
	if c.conflictNotice != nil {
		if err := json.Unmarshal(c.conflictNotice, &pr.ConflictNotice); err != nil {
			return fmt.Errorf("decode the conflict notice: %w", err)
		}
	}
	return nil
}

// StoredPullRequest is pr as the store reads it back once PutPullRequest has written it
// (PullRequest, PullRequestByNumber, PullRequestByBranch), with no database: each column that
// holds JSON through the store's own encoding and decoding (encodePullRequestJSON, decodeInto),
// each remembered fence through its row's (fenceOfEntry, entryOfFence), in its order and nil where
// there is none, and each timestamptz column through pgx's own codec, which keeps the microsecond
// Postgres keeps and reads the time back in the location pgx reads it in. A test that holds code to
// the store's round trip and starts no database reads it, and TestStoredPullRequestIsTheStoresReadBack
// holds it to a real round trip. It refuses what the store refuses: a record a list read or a row
// read made, and two remembered fences of one head in one list.
func StoredPullRequest(pr PullRequest) (PullRequest, error) {
	if pr.readBy != "" {
		return PullRequest{}, fmt.Errorf("store pull request for %s: the record was read by %s", pr.Issue, pr.readBy)
	}
	cols, err := encodePullRequestJSON(pr)
	if err != nil {
		return PullRequest{}, fmt.Errorf("store pull request for %s: %w", pr.Issue, err)
	}
	read := PullRequest{Issue: pr.Issue, Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: pr.Base, BaseMoved: pr.BaseMoved,
		HeadSHA: pr.HeadSHA, Generation: pr.Generation, Snapshot: pr.Snapshot, ReviewSeen: ReviewOrder{ID: pr.ReviewSeen.ID},
		State: pr.State, CheckedHead: pr.CheckedHead, Mergeability: pr.Mergeability, MergeState: pr.MergeState,
		HeadChecks: pr.HeadChecks, NullMergeableReads: pr.NullMergeableReads, ConflictingHead: pr.ConflictingHead, MergeSHA: pr.MergeSHA}
	if pr.ReviewsRequested != nil {
		n := *pr.ReviewsRequested
		read.ReviewsRequested = &n
	}
	for _, column := range []struct {
		from time.Time
		to   *time.Time
	}{{pr.HeadUpdatedAt, &read.HeadUpdatedAt}, {pr.ReviewSeen.SubmittedAt, &read.ReviewSeen.SubmittedAt},
		{pr.NullMergeableSince, &read.NullMergeableSince}, {pr.EvidenceReadAt, &read.EvidenceReadAt}, {pr.StateReadAt, &read.StateReadAt}} {
		if *column.to, err = storedTimestamptz(column.from); err != nil {
			return PullRequest{}, fmt.Errorf("store pull request for %s: %w", pr.Issue, err)
		}
	}
	if err := cols.decodeInto(&read); err != nil {
		return PullRequest{}, fmt.Errorf("store pull request for %s: %w", pr.Issue, err)
	}
	if read.SettledHeads, err = storedSettledHeads(settledOfPullRequest, pr.SettledHeads); err != nil {
		return PullRequest{}, fmt.Errorf("store pull request for %s: %w", pr.Issue, err)
	}
	if read.Run != nil {
		if read.Run.Settled, err = storedSettledHeads(settledOfHeadRun, pr.Run.Settled); err != nil {
			return PullRequest{}, fmt.Errorf("store pull request for %s: %w", pr.Issue, err)
		}
	}
	return read, nil
}

// timestamptzCodec is pgx's own map of codecs, the one a connection of the store's pool reads and
// writes timestamptz with.
var timestamptzCodec = pgtype.NewMap()

// storedTimestamptz is t as a timestamptz column gives it back: pgx's binary encoding, which keeps
// the microsecond Postgres keeps, and its decoding, which reads the time in time.Local.
func storedTimestamptz(t time.Time) (time.Time, error) {
	encoded, err := timestamptzCodec.Encode(pgtype.TimestamptzOID, pgtype.BinaryFormatCode, t, nil)
	if err != nil {
		return time.Time{}, fmt.Errorf("encode the time %s: %w", t, err)
	}
	var read time.Time
	if err := timestamptzCodec.Scan(pgtype.TimestamptzOID, pgtype.BinaryFormatCode, encoded, &read); err != nil {
		return time.Time{}, fmt.Errorf("decode the time %s: %w", t, err)
	}
	return read, nil
}

// storedSettledHeads is entries, the remembered fences of one kind, as loadSettledHeads reads back
// what putSettledHeads writes: each fence through its row's column, in its order, and nil where
// there is none. The table keeps one row of each head of a kind, so two entries of one head are
// refused, as the statement refuses them.
func storedSettledHeads(kind string, entries []Settlement) ([]Settlement, error) {
	var read []Settlement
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
