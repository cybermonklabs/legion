package blockers

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// WithMergeRule selects whether blocker merges end waits. Off, every row reads with no merge and
// no acceptance, marked MergeRuleOff, through the mirror read that builds neither
// (record.Store.DispatchIssueRowsOf), and the stored facts stay as they are. On, each row's planned
// merges read with their partners under renames, the deployment's repository renames
// (WithPartners), so the judgement takes a pull request in either name of a renamed repository as
// one in it; with no rename configured the rows read as the store answers them.
func WithMergeRule(records record.Store, enabled bool, renames ghrepo.Renames) record.Store {
	switch {
	case !enabled:
		return doneOnlyRecords{Store: records}
	case renames.IsZero():
		return records
	}
	return renamedRecords{Store: records, renames: renames}
}

// WithPartners gives each of planned its repository's other name under renames
// (record.PlannedMerge.Partner, ghrepo.Renames.Partner), in place, and answers planned. The
// judgement holds no renames, so the reader that holds them names the pair this way.
func WithPartners(planned []record.PlannedMerge, renames ghrepo.Renames) []record.PlannedMerge {
	for i := range planned {
		if partner, paired := renames.Partner(planned[i].Repo); paired {
			planned[i].Partner = partner.String()
		}
	}
	return planned
}

// renamedRecords reads each mirrored row's planned merges with their partners (WithPartners).
type renamedRecords struct {
	record.Store
	renames ghrepo.Renames
}

func (s renamedRecords) DispatchIssuesOf(ctx context.Context, tx pgx.Tx, keys []string) ([]record.DispatchIssueRow, error) {
	rows, err := s.Store.DispatchIssuesOf(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Merge != nil {
			WithPartners(row.Merge.Planned, s.renames)
		}
	}
	return rows, nil
}

type doneOnlyRecords struct {
	record.Store
}

func (s doneOnlyRecords) DispatchIssuesOf(ctx context.Context, tx pgx.Tx, keys []string) ([]record.DispatchIssueRow, error) {
	rows, err := s.Store.DispatchIssueRowsOf(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].MergeRuleOff = true
	}
	return rows, nil
}
