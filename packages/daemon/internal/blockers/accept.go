package blockers

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// AcceptMerges accepts each merged blocker of each issue promoted or started, and cuts each other done one.
func AcceptMerges(ctx context.Context, tx pgx.Tx, store record.Store, rows map[string]Row, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts, promoted []record.Issue,
) error {
	started := startedIssues(issues, slots, facts)
	accept := func(issue record.Issue) error {
		if rows[issue.Key].MergeRuleOff {
			return nil
		}
		var accepted []string
		for _, blocker := range rows[issue.Key].Blockers {
			if generation, already := rows[issue.Key].Accepted[blocker]; already && generation == issue.Generation {
				continue
			}
			held := rows[blocker]
			switch {
			case workMerged(held.Merge):
				accepted = append(accepted, blocker)
			case held.Status == doneStatus:
				cut := record.BlockerCut{Dependent: issue.Key, Blocker: blocker, Generation: issue.Generation, Seq: held.Seq}
				if err := store.PutBlockerCut(ctx, tx, cut); err != nil {
					return err
				}
			}
		}
		return store.AcceptBlockers(ctx, tx, issue.Key, issue.Generation, accepted)
	}
	for _, issue := range promoted {
		if err := accept(issue); err != nil {
			return err
		}
		delete(started, issue.Key)
	}
	for _, issue := range issues {
		if _, begun := started[issue.Key]; !begun {
			continue
		}
		if err := accept(issue); err != nil {
			return err
		}
	}
	return nil
}
