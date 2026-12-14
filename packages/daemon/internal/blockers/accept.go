package blockers

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// AcceptMerges records, for each issue among issues the daemon has started (startedIssues over
// slots, the project's own, and facts) and each issue of promoted, each of its blockers whose work
// rows show merged (workMerged) and whose merge no start of the issue's generation has accepted
// (record.Store.AcceptBlockers). Admission's pass calls it in its own transaction once it has
// promoted, over the judgement it promoted from, with the issues it started or resumed as
// promoted: that judgement read them before their start, and the rows it judged them by are the
// rows they started past. So an issue that starts or resumes past a merged blocker accepts that
// merge with its start, and one already running accepts a merge as the pass that reads it, with no
// second read of the project. A later pull request or reopen of that blocker, by whatever path it
// is recorded, then takes no slot from that generation of the issue (UnfinishedStarted).
func AcceptMerges(ctx context.Context, tx pgx.Tx, store record.Store, rows map[string]Row, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts, promoted []record.Issue,
) error {
	started := startedIssues(issues, slots, facts)
	accept := func(issue record.Issue) error {
		var accepted []string
		for _, blocker := range rows[issue.Key].Blockers {
			generation, already := rows[issue.Key].Accepted[blocker]
			if workMerged(rows[blocker].Merge) && (!already || generation != issue.Generation) {
				accepted = append(accepted, blocker)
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
