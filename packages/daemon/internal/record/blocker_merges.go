package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// BlockerMerge is a controller turn's evidence, not a decision. A nil planned set means Dispatch
// showed no selected plan. An empty non-nil set or a missing branch does not prove a merge.
type BlockerMerge struct {
	Issue            string        `json:"-"`
	ReadAt           time.Time     `json:"-"`
	Seq              int64         `json:"seq"`
	Repo             string        `json:"repo"`
	Partner          string        `json:"partner,omitempty"`
	Planned          []string      `json:"planned"`
	Pulls            []BlockerPull `json:"pulls"`
	HistoryKnown     bool          `json:"historyKnown"`
	ReopenedAt       time.Time     `json:"reopenedAt,omitzero"`
	LocalGeneration  *uint64       `json:"localGeneration,omitempty"`
	LocalPlanVersion *int          `json:"localPlanVersion,omitempty"`
}

type BlockerPull struct {
	Repo          string           `json:"repo"`
	HeadRepo      string           `json:"headRepo,omitempty"`
	Branch        string           `json:"branch,omitempty"`
	Base          string           `json:"base,omitempty"`
	DefaultBranch string           `json:"defaultBranch,omitempty"`
	State         PullRequestState `json:"state,omitempty"`
	MergedAt      time.Time        `json:"mergedAt,omitzero"`
}

func NewStoreWithBlockerMergeReads(project string) *Postgres {
	return &Postgres{blockerMergeProject: project}
}

func (s *Postgres) PutBlockerMergeReads(ctx context.Context, tx pgx.Tx, reads []BlockerMerge) error {
	if s.blockerMergeProject == "" {
		return nil
	}
	for _, read := range reads {
		// A failed read can invalidate a positive observation at the same sequence, but cannot
		// replace a more recent positive or negative observation with information from an older cut.
		tag, err := tx.Exec(ctx, `insert into blocker_merge_reads as held (project, issue, dispatch_seq, read_at, evidence)
			values ($1, $2, coalesce(nullif($3::bigint, 0), (select dispatch_seq from dispatch_issues where key = $2), 0), $4, $5)
			on conflict (project, issue) do update set dispatch_seq = excluded.dispatch_seq,
				read_at = excluded.read_at, evidence = excluded.evidence
			where held.dispatch_seq <= excluded.dispatch_seq and held.read_at < excluded.read_at`,
			s.blockerMergeProject, read.Issue, read.Seq, read.ReadAt, read)
		if err != nil {
			return fmt.Errorf("write merge observation for %s: %w", read.Issue, err)
		}
		noteRowsWritten(ctx, tag)
	}
	return nil
}

func (s *Postgres) AcceptBlockerMerges(ctx context.Context, tx pgx.Tx, dependent string, generation uint64, keys []string) error {
	if s.blockerMergeProject == "" || len(keys) == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `insert into blocker_merge_acceptances as held (dependent, blocker, generation)
		select $1, blocker, $2 from unnest($3::text[]) blocker
		on conflict (dependent, blocker) do update set generation = excluded.generation
		where held.generation < excluded.generation`, dependent, int64(generation), keys)
	if err != nil {
		return fmt.Errorf("accept merged blockers of %s: %w", dependent, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
