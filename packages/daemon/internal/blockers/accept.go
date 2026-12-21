package blockers

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// AcceptMerges records what ended each link wait when admission starts the dependent, without
// counting a window that had already closed before admission.
func AcceptMerges(ctx context.Context, tx pgx.Tx, store record.Store, rows map[string]Row, issue record.Issue) error {
	if !store.BlockerMergesEnabled() {
		return nil
	}
	_, err := acceptMerges(ctx, tx, store, rows, issue, false)
	return err
}

// AcceptStartedMerges records what ended each started issue's link waits. A provisional done
// acceptance protects a slot until current evidence either confirms a merge window or disproves
// it after reopen. The result says whether the pass must read its judgement again.
func AcceptStartedMerges(ctx context.Context, tx pgx.Tx, store record.Store, rows map[string]Row, issues []record.Issue, slots []record.Slot, facts record.LineFacts) (bool, error) {
	if !store.BlockerMergesEnabled() {
		return false, nil
	}
	changed := false
	started := startedIssues(issues, slots, facts)
	for _, issue := range issues {
		if _, ok := started[issue.Key]; !ok {
			continue
		}
		wrote, err := acceptMerges(ctx, tx, store, rows, issue, true)
		if err != nil {
			return false, err
		}
		changed = changed || wrote
	}
	return changed, nil
}

func acceptMerges(ctx context.Context, tx pgx.Tx, store record.Store, rows map[string]Row, issue record.Issue, started bool) (bool, error) {
	row := rows[issue.Key]
	var merged, done, reopened []string
	for _, key := range row.Blockers {
		kind := row.Accepted[key]
		if kind == "merge" {
			continue
		}
		blocker := rows[key]
		var merge *record.BlockerMerge
		var linked, window bool
		if started {
			merge = blocker.currentMerge()
			linkedAt, found := merge.LinkedAt(issue.Key)
			linked = found
			window = linked && merge.MergedSince(linkedAt)
		}
		switch {
		case kind == "done":
			switch {
			case window:
				merged = append(merged, key)
			case linked && merge.Known && !merge.Done && blocker.Status != record.DoneStatus:
				reopened = append(reopened, key)
			}
		case window || blocker.confirmedMerge():
			merged = append(merged, key)
		case blocker.Status == record.DoneStatus:
			done = append(done, key)
		}
	}

	changed := false
	for _, write := range []struct {
		kind string
		keys []string
	}{{"merge", merged}, {"done", done}} {
		if len(write.keys) == 0 {
			continue
		}
		written, err := store.AcceptBlockerMerges(ctx, tx, issue.Key, issue.Generation, write.kind, write.keys)
		if err != nil {
			return false, err
		}
		for _, key := range written {
			if row.Accepted == nil {
				row.Accepted = make(map[string]string, len(written))
			}
			row.Accepted[key] = write.kind
		}
		changed = changed || len(written) != 0
	}
	if len(reopened) != 0 {
		deleted, err := store.DeleteProvisionalBlockerMerges(ctx, tx, issue.Key, issue.Generation, reopened)
		if err != nil {
			return false, err
		}
		for _, key := range deleted {
			delete(row.Accepted, key)
		}
		changed = changed || len(deleted) != 0
	}
	if changed {
		if len(row.Accepted) == 0 {
			row.Accepted = nil
		}
		row.acceptedGeneration = issue.Generation
		rows[issue.Key] = row
	}
	return changed, nil
}
