package main

import (
	"context"
	"errors"
	"fmt"
)

func (j *mergeProofsJob) reconcilePending(ctx context.Context, source mergeProofSource, pairs []mergePair, latest map[string]mergeProofStoreRow, journal *mergeProofJournal, inputKey string) (int, map[string]bool, error) {
	pending := journal.Pending
	if pending.Source != source || pending.Quorum != j.store.quorum {
		return 0, nil, errors.New("the pending batch belongs to a different binding or insert quorum")
	}
	rows, err := decodeMergeProofBatch(pending.Payload)
	if err != nil {
		return 0, nil, fmt.Errorf("decode the pending proof batch: %w", err)
	}
	if err := checkPendingProofBatch(source, pairs, rows, journal); err != nil {
		return 0, nil, err
	}
	confirmed, err := comparePendingProofs(rows, latest)
	if err != nil {
		return 0, nil, err
	}
	recovered := make(map[string]bool, len(rows))
	replayedNew := 0
	for _, row := range rows {
		recovered[row.SHA] = true
		if _, exists := latest[row.SHA]; !exists {
			replayedNew++
		}
	}
	if !confirmed {
		for _, row := range rows {
			attempt := pending.Attempts[row.SHA]
			if row.Evidence != noProofSources && attempt.Count > 0 && attempt.Input != inputKey {
				return 0, nil, fmt.Errorf("pending proof batch used different pinned inputs for %s; reconcile it with the original pins", row.SHA)
			}
		}
		if err := journal.syncDirectory(); err != nil {
			return 0, nil, fmt.Errorf("sync the saved pending proof batch: %w", err)
		}
		if err := j.insertAndConfirm(ctx, source, latest, rows, journal); err != nil {
			return 0, nil, err
		}
		return replayedNew, recovered, nil
	}
	if err := journal.commitPending(); err != nil {
		return 0, nil, fmt.Errorf("commit the confirmed proof journal: %w", err)
	}
	return 0, recovered, nil
}

func checkPendingProofBatch(source mergeProofSource, pairs []mergePair, rows []mergeProofStoreRow, journal *mergeProofJournal) error {
	positions := make(map[string]int, len(pairs))
	for i, pair := range pairs {
		positions[pair.SHA] = i
	}
	previous := -1
	keys := make(map[string]bool, len(rows))
	for _, row := range rows {
		if err := row.validate(source); err != nil {
			return err
		}
		at, present := positions[row.SHA]
		if !present || row.FirstParent != pairs[at].FirstParent || (previous >= 0 && at != previous+1) {
			return fmt.Errorf("the pending proof batch is not a contiguous part of the authorized first-parent range at %s", row.SHA)
		}
		previous = at
		keys[row.SHA] = true
	}
	for sha, attempt := range journal.Pending.Attempts {
		if !keys[sha] || attempt.Count != journal.Attempts[sha].countForInput(attempt.Input)+1 || attempt.Count > mergeProofAttemptLimit {
			return fmt.Errorf("the pending proof batch has an invalid attempt increment for %s", sha)
		}
	}
	return nil
}

func comparePendingProofs(rows []mergeProofStoreRow, latest map[string]mergeProofStoreRow) (bool, error) {
	confirmed := true
	for _, row := range rows {
		actual, present := latest[row.SHA]
		if !present || actual.RunAt < row.RunAt {
			confirmed = false
			continue
		}
		if actual.RunAt > row.RunAt || !sameMergeProofContent(actual, row) {
			return false, fmt.Errorf("single-writer invariant violated for %s: sequential FINAL has a competing proof version (%s, pending %s)", row.SHA, actual.RunAt, row.RunAt)
		}
	}
	return confirmed, nil
}

func (j *mergeProofsJob) publishProofBatch(ctx context.Context, source mergeProofSource, latest map[string]mergeProofStoreRow, rows []mergeProofStoreRow, attempts map[string]mergeProofAttempt, journal *mergeProofJournal) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, row := range rows {
		if err := row.validate(source); err != nil {
			return err
		}
		if previous, known := latest[row.SHA]; known && row.RunAt <= previous.RunAt {
			return fmt.Errorf("proof row %s at %s must be strictly later than the committed version %s", row.SHA, row.RunAt, previous.RunAt)
		}
	}
	journal.Pending = &mergeProofPending{Source: source, Quorum: j.store.quorum, Payload: rowsBody(rows), Attempts: attempts}
	if err := journal.save(); err != nil {
		return fmt.Errorf("save the pending proof batch before insert: %w", err)
	}
	return j.insertAndConfirm(ctx, source, latest, rows, journal)
}

func (j *mergeProofsJob) insertAndConfirm(ctx context.Context, source mergeProofSource, latest map[string]mergeProofStoreRow, rows []mergeProofStoreRow, journal *mergeProofJournal) error {
	if err := j.store.insertProofs(ctx, journal.Pending.Payload); err != nil {
		return err
	}
	observed, err := j.store.proofRows(ctx, source)
	if err != nil {
		return err
	}
	confirmed, err := comparePendingProofs(rows, observed)
	if err != nil {
		return err
	}
	if !confirmed {
		return errors.New("insert returned success before sequential FINAL confirmed the pending proof batch")
	}
	if err := journal.commitPending(); err != nil {
		return fmt.Errorf("commit the confirmed proof journal: %w", err)
	}
	for _, row := range rows {
		latest[row.SHA] = observed[row.SHA]
	}
	return nil
}
