package record

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// BlockerMerge is what one controller read saw of a blocker: one Dispatch read at the blocker's
// sequence and the GitHub reads of its pull requests. Only a complete read can prove a merge.
type BlockerMerge struct {
	Issue           string    `json:"-"`
	ReadAt          time.Time `json:"-"`
	Seq             int64     `json:"seq"`
	Known           bool      `json:"known"`
	Repo            string    `json:"repo"`
	Partner         string    `json:"partner,omitempty"`
	LegionRun       bool      `json:"legionRun"`
	LocalGeneration uint64    `json:"localGeneration"`
	// GenerationObserved says whether Dispatch has a generation report from the daemon's current run.
	GenerationObserved  bool                `json:"generationObserved"`
	GenerationClearedAt time.Time           `json:"generationClearedAt,omitzero"`
	CreatedAt           time.Time           `json:"createdAt,omitzero"`
	Reopened            []time.Time         `json:"reopened,omitempty"`
	Generations         []BlockerGeneration `json:"generations"`
	Plans               []BlockerPlan       `json:"plans,omitempty"`
	Merges              []BlockerTaskMerge  `json:"merges,omitempty"`
	Pulls               []BlockerPull       `json:"pulls,omitempty"`
	Dependents          []BlockerDependent  `json:"dependents,omitempty"`
}

// BlockerGeneration records the first observation or step start, whichever came earlier.
type BlockerGeneration struct {
	Generation uint64    `json:"generation"`
	StartedAt  time.Time `json:"startedAt"`
}

// BlockerPlan is one version of a blocker's plan as Dispatch holds it, in force from MadeAt.
type BlockerPlan struct {
	Generation uint64    `json:"generation"`
	MadeAt     time.Time `json:"madeAt"`
	Merging    []string  `json:"merging"`
	NeedsKnown bool      `json:"needsKnown"`
}

// BlockerTaskMerge is a merge step Dispatch records for a task of a blocker's plan, with the pull
// request it merges.
type BlockerTaskMerge struct {
	Generation uint64    `json:"generation"`
	Task       string    `json:"task"`
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	StartedAt  time.Time `json:"startedAt"`
}

// BlockerPull is one pull request a read of a blocker saw. A zero field was not read.
type BlockerPull struct {
	Repo          string           `json:"repo"`
	Number        int              `json:"number,omitempty"`
	Attributed    bool             `json:"attributed,omitempty"` // Includes explicit links; not branch-only candidates.
	HeadRepo      string           `json:"headRepo,omitempty"`
	Branch        string           `json:"branch,omitempty"`
	Base          string           `json:"base,omitempty"`
	DefaultBranch string           `json:"defaultBranch,omitempty"`
	State         PullRequestState `json:"state,omitempty"`
	CreatedAt     time.Time        `json:"createdAt,omitzero"`
	MergedAt      time.Time        `json:"mergedAt,omitzero"`
	ClosedAt      time.Time        `json:"closedAt,omitzero"`
}

// BlockerDependent is an issue whose blocked_by link names the blocker, and when Dispatch made
// that link.
type BlockerDependent struct {
	Key      string    `json:"key"`
	LinkedAt time.Time `json:"linkedAt"`
}

// RequiresPlan reports whether merge evidence has to satisfy a plan in force.
func (m *BlockerMerge) RequiresPlan() bool { return m.LegionRun || len(m.Plans) > 0 }

// CurrentGenerationUnknown reports when the daemon cannot rule out a newer run with no step starts.
func (m *BlockerMerge) CurrentGenerationUnknown() bool {
	return m.LegionRun && m.LocalGeneration == 0 && !m.GenerationObserved
}

// MergedAt reports whether the evidence proves the blocker's work merged at at.
func (m *BlockerMerge) MergedAt(at time.Time) bool {
	if m == nil || !m.Known {
		return false
	}
	floor := m.CreatedAt
	for _, reopened := range m.Reopened {
		if reopened.After(floor) && !reopened.After(at) {
			floor = reopened
		}
	}
	if !m.RequiresPlan() {
		return m.unplannedMergedAt(at, floor)
	}
	p := m.planAt(at)
	if p == nil || !p.NeedsKnown || len(p.Merging) == 0 {
		return false
	}
	for _, task := range p.Merging {
		merge := m.taskMergeAt(at, p.Generation, task)
		if merge == nil {
			return false
		}
		pull := m.pullOf(merge)
		if pull == nil || !m.matchesRepo(pull.Repo) || !pull.mergedBetween(floor, at) {
			return false
		}
		for i := range m.Pulls {
			candidate := &m.Pulls[i]
			if (candidate.HeadRepo == "" || m.matchesRepo(candidate.HeadRepo)) &&
				(candidate.Branch == "" || candidate.Branch == pull.Branch) && candidate.openAt(at) {
				return false
			}
		}
	}
	return true
}

func (m *BlockerMerge) planAt(at time.Time) *BlockerPlan {
	// A clear invalidates the current report, not merge windows before it.
	if m.CurrentGenerationUnknown() && (m.GenerationClearedAt.IsZero() || !at.Before(m.GenerationClearedAt)) {
		return nil
	}
	var selected *BlockerPlan
	for i := range m.Plans {
		p := &m.Plans[i]
		if !p.MadeAt.IsZero() && !p.MadeAt.After(at) && (selected == nil ||
			p.Generation > selected.Generation || p.Generation == selected.Generation && p.MadeAt.After(selected.MadeAt)) {
			selected = p
		}
	}
	if selected != nil {
		for _, generation := range m.Generations {
			if generation.Generation > selected.Generation && !generation.StartedAt.IsZero() && !generation.StartedAt.After(at) {
				return nil
			}
		}
	}
	return selected
}

func (m *BlockerMerge) taskMergeAt(at time.Time, generation uint64, task string) *BlockerTaskMerge {
	var selected *BlockerTaskMerge
	for i := range m.Merges {
		step := &m.Merges[i]
		if step.Generation == generation && step.Task == task && step.Repo != "" && step.Number > 0 &&
			!step.StartedAt.IsZero() && !step.StartedAt.After(at) &&
			(selected == nil || step.StartedAt.After(selected.StartedAt)) {
			selected = step
		}
	}
	return selected
}

func (m *BlockerMerge) matchesRepo(repo string) bool {
	return repo != "" && (strings.EqualFold(repo, m.Repo) || strings.EqualFold(repo, m.Partner))
}

func (m *BlockerMerge) pullOf(step *BlockerTaskMerge) *BlockerPull {
	for i := range m.Pulls {
		pull := &m.Pulls[i]
		if pull.Number == step.Number && (strings.EqualFold(pull.Repo, step.Repo) ||
			m.matchesRepo(pull.Repo) && m.matchesRepo(step.Repo)) {
			return pull
		}
	}
	return nil
}

func (m *BlockerMerge) unplannedMergedAt(at, floor time.Time) bool {
	merged := false
	for i := range m.Pulls {
		pull := &m.Pulls[i]
		if !pull.Attributed {
			continue
		}
		if pull.openAt(at) {
			return false
		}
		if pull.State != PullRequestMerged {
			continue
		}
		if pull.Repo == "" || pull.HeadRepo == "" || pull.Branch == "" || pull.Base == "" ||
			pull.DefaultBranch == "" || pull.MergedAt.IsZero() {
			return false
		}
		merged = merged || pull.mergedBetween(floor, at)
	}
	return merged
}

func (p *BlockerPull) mergedBetween(floor, at time.Time) bool {
	return p.State == PullRequestMerged && p.Repo != "" && strings.EqualFold(p.Repo, p.HeadRepo) &&
		p.Branch != "" && p.Base != "" && p.Base == p.DefaultBranch &&
		!p.CreatedAt.IsZero() && !p.CreatedAt.After(at) && !p.MergedAt.IsZero() &&
		!p.MergedAt.Before(floor) && !p.MergedAt.After(at)
}

func (p *BlockerPull) openAt(at time.Time) bool {
	if p.CreatedAt.IsZero() {
		return true
	}
	if p.CreatedAt.After(at) {
		return false
	}
	switch p.State {
	case PullRequestOpen, PullRequestMerged, PullRequestClosed:
		return p.ClosedAt.IsZero() || p.ClosedAt.After(at)
	default:
		return true
	}
}

// MergedSince reports whether a merge window was open at any moment from since through ReadAt.
func (m *BlockerMerge) MergedSince(since time.Time) bool {
	if m == nil || !m.Known || since.After(m.ReadAt) {
		return false
	}
	if m.MergedAt(since) {
		return true
	}
	hasMergedPull := false
	for i := range m.Pulls {
		if pull := &m.Pulls[i]; pull.State == PullRequestMerged && !pull.MergedAt.IsZero() {
			hasMergedPull = true
			break
		}
	}
	if !hasMergedPull {
		return false
	}
	mergedAtBoundary := func(at time.Time) bool {
		return at.After(since) && !at.After(m.ReadAt) && m.MergedAt(at)
	}
	for _, reopened := range m.Reopened {
		if mergedAtBoundary(reopened) {
			return true
		}
	}
	for i := range m.Plans {
		if mergedAtBoundary(m.Plans[i].MadeAt) {
			return true
		}
	}
	for i := range m.Merges {
		if mergedAtBoundary(m.Merges[i].StartedAt) {
			return true
		}
	}
	for i := range m.Pulls {
		pull := &m.Pulls[i]
		if mergedAtBoundary(pull.CreatedAt) || mergedAtBoundary(pull.MergedAt) || mergedAtBoundary(pull.ClosedAt) {
			return true
		}
	}
	return false
}

// LinkedAt returns when Dispatch made the dependent's current link, if the read lists it.
func (m *BlockerMerge) LinkedAt(dependent string) (time.Time, bool) {
	if m != nil {
		for _, link := range m.Dependents {
			if link.Key == dependent {
				return link.LinkedAt, !link.LinkedAt.IsZero()
			}
		}
	}
	return time.Time{}, false
}

// NewStoreWithBlockerMerges turns on merge-ended waits for project and limits evidence to maxAge
// on the caller's clock.
func NewStoreWithBlockerMerges(project string, maxAge time.Duration, now func() time.Time) *Postgres {
	return &Postgres{blockerMergeProject: project, blockerMergeMaxAge: maxAge, blockerMergeNow: now}
}

// BlockerMergesEnabled says whether the store reads and writes merge evidence and acceptances.
func (s *Postgres) BlockerMergesEnabled() bool { return s.blockerMergeProject != "" }

// BlockerMergeReadOrder puts never-read and least recently attempted keys first, even if their
// evidence is too old to judge a merge. This lets the next tick use its budget on skipped keys.
func (s *Postgres) BlockerMergeReadOrder(ctx context.Context, tx pgx.Tx, keys []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select key from unnest($1::text[]) as keys(key)
		left join blocker_merge_reads m on m.project = $2 and m.issue = key
		order by m.read_at nulls first, key`, keys, s.blockerMergeProject)
	if err != nil {
		return nil, fmt.Errorf("order blocker merge reads: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// PutBlockerMergeReads keeps the newest observation of each blocker for the configured project.
func (s *Postgres) PutBlockerMergeReads(ctx context.Context, tx pgx.Tx, reads []BlockerMerge) error {
	if s.blockerMergeProject == "" {
		return nil
	}
	for _, read := range reads {
		// If Dispatch did not answer, there is no sequence to fence the failed read with.
		// Let it invalidate older evidence without moving the sequence fence backwards.
		tag, err := tx.Exec(ctx, `insert into blocker_merge_reads as held (project, issue, dispatch_seq, read_at, evidence)
			values ($1, $2, coalesce(nullif($3::bigint, 0), (select dispatch_seq from dispatch_issues where key = $2), 0), $4, $5)
			on conflict (project, issue) do update set dispatch_seq = greatest(held.dispatch_seq, excluded.dispatch_seq),
				read_at = excluded.read_at, evidence = excluded.evidence
			where ($3 = 0 or held.dispatch_seq <= excluded.dispatch_seq) and held.read_at < excluded.read_at`,
			s.blockerMergeProject, read.Issue, read.Seq, read.ReadAt, read)
		if err != nil {
			return fmt.Errorf("write merge observation for %s: %w", read.Issue, err)
		}
		noteRowsWritten(ctx, tag)
	}
	return nil
}

// AcceptBlockerMerges records a provisional done or final merge acceptance for each key and
// returns the keys it changed. A final acceptance stands until the dependent starts a new
// generation.
func (s *Postgres) AcceptBlockerMerges(ctx context.Context, tx pgx.Tx, dependent string, generation uint64, kind string, keys []string) ([]string, error) {
	if !s.BlockerMergesEnabled() || len(keys) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `insert into blocker_merge_acceptances as held (dependent, blocker, generation, kind)
		select $1::text, blocker, $2::bigint, $3::text from unnest($4::text[]) blocker
		on conflict (dependent, blocker) do update set generation = excluded.generation, kind = excluded.kind, reopen_seen_at = null
		where held.generation < excluded.generation
			or (held.generation = excluded.generation and held.kind = 'done' and excluded.kind = 'merge')
		returning blocker`, dependent, int64(generation), kind, keys)
	if err != nil {
		return nil, fmt.Errorf("accept blockers of %s: %w", dependent, err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("accept blockers of %s: %w", dependent, err)
	}
	if len(written) != 0 {
		noteRecordWrite(ctx)
	}
	return written, nil
}

// ReconcileProvisionalBlockerMerges remembers when this generation first saw an unread blocker
// open, clears that time when it sees the blocker done, and returns the provisional acceptances
// it deleted because the mirror lacked the blocker, a current read refuted them, or the evidence
// age bound elapsed.
func (s *Postgres) ReconcileProvisionalBlockerMerges(ctx context.Context, tx pgx.Tx, dependent string, generation uint64, now time.Time, refuted, unread, done []string) ([]string, error) {
	if !s.BlockerMergesEnabled() || len(refuted)+len(unread)+len(done) == 0 {
		return nil, nil
	}
	// The update and delete touch disjoint rows: an unread blocker either has no clock yet
	// or has an expired clock, and the pass puts each blocker in only one list.
	rows, err := tx.Query(ctx, `with remembered as (
		update blocker_merge_acceptances
		set reopen_seen_at = case when blocker = any($5::text[]) then $3::timestamptz end
		where dependent = $1 and generation = $2 and kind = 'done'
			and ((reopen_seen_at is null and blocker = any($5::text[]))
				or (reopen_seen_at is not null and blocker = any($6::text[])))
	)
	delete from blocker_merge_acceptances
	where dependent = $1 and generation = $2 and kind = 'done'
		and (blocker = any($4::text[]) or (reopen_seen_at < $7 and blocker = any($5::text[])))
	returning blocker`, dependent, int64(generation), now, refuted, unread, done, now.Add(-s.blockerMergeMaxAge))
	if err != nil {
		return nil, fmt.Errorf("reconcile provisional blockers of %s: %w", dependent, err)
	}
	deleted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reconcile provisional blockers of %s: %w", dependent, err)
	}
	if len(deleted) != 0 {
		noteRecordWrite(ctx)
	}
	return deleted, nil
}
