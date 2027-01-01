package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type AdmissionBlock struct {
	Cap       int            `json:"cap"`
	P0Holders int            `json:"p0Holders"`
	Active    []string       `json:"active"`
	Waiting   []string       `json:"waiting"`
	Trees     []string       `json:"trees"`
	Blocked   []BlockedIssue `json:"blocked"`
	Held      []HeldIssue    `json:"held"`
	Rank      AdmissionRank  `json:"rank"`
}

func (b AdmissionBlock) MarshalJSON() ([]byte, error) {
	type wire AdmissionBlock
	out := wire(b)
	if out.Active == nil {
		out.Active = []string{}
	}
	if out.Waiting == nil {
		out.Waiting = []string{}
	}
	if out.Trees == nil {
		out.Trees = []string{}
	}
	if out.Blocked == nil {
		out.Blocked = []BlockedIssue{}
	}
	if out.Held == nil {
		out.Held = []HeldIssue{}
	}
	return json.Marshal(out)
}

func (s *Postgres) QueueAdmissionBlock(ctx context.Context, tx pgx.Tx, project string, block AdmissionBlock) (bool, error) {
	state := s.state.Load()
	if state == nil {
		return false, fmt.Errorf("queue the admission block of %s: the state events are off (PublishState), and the caller reads StatePublished before it judges a block", project)
	}
	encoded, err := json.Marshal(block)
	if err != nil {
		return false, fmt.Errorf("queue the admission block of %s: encode it: %w", project, err)
	}
	row, err := NewOutboxRow(project, StateAdmission{Project: project, Run: state.run, Admission: encoded}, time.Time{})
	if err != nil {
		return false, fmt.Errorf("queue the admission block of %s: %w", project, err)
	}
	err = tx.QueryRow(ctx, `insert into state_admission_blocks as stored (project, block) values ($1, $2::jsonb)
		on conflict (project) do update set block = excluded.block
			where stored.block is distinct from excluded.block
		returning now()`, project, string(encoded)).Scan(&row.NextAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("queue the admission block of %s: %w", project, err)
	}
	if err := s.Enqueue(ctx, tx, row); err != nil {
		return false, fmt.Errorf("queue the admission block of %s: %w", project, err)
	}
	state.queued(ctx)
	return true, nil
}

// VisibleBlockers is the unfinished blockers Dispatch showed of one issue in the answer that says
// whether the issue can take a slot, at that answer's revision. It serves the display alone:
// Dispatch can refuse an issue for a blocker it does not show, so neither a named blocker nor an
// empty list says whether the issue can start.
//
// An entry with no keys still marks the issue as one Dispatch's typed answer decides, so the display
// names no blocker of it. An issue with no entry is shown by the daemon's own copy of its links,
// which can be older, so an empty entry must be kept.
type VisibleBlockers struct {
	Revision              int64    `json:"revision"`
	Keys                  []string `json:"keys"`
	ReadyTaskWork         bool     `json:"readyTaskWork,omitempty"`
	BoundParent           string   `json:"boundParent,omitempty"`
	ClosedWithoutDelivery []string `json:"closed_without_delivery,omitempty"`
}

// MatchesTaskReturn checks whether a native task's bound issue still owns the returning work.
func MatchesTaskReturn(issue Issue, boundParent string) bool {
	if issue.Status == "todo" {
		return false
	}
	if issue.Key == issue.Tree {
		return boundParent == "" && issue.HandedOver
	}
	return boundParent != "" && issue.Parent != nil && *issue.Parent == boundParent
}

// ShowsReadyTaskWork uses the admission pass's observed readiness for display at a current issue revision.
func (b VisibleBlockers) ShowsReadyTaskWork(issue Issue) bool {
	return b.ReadyTaskWork && b.Revision >= issue.LastDispatchSeq && issue.StoppedBy == "" &&
		InWorkflow(issue) && MatchesTaskReturn(issue, b.BoundParent)
}

// VisibleBlockersOf answers what Dispatch showed of issue, and whether that answer is new enough to
// name. One older than the issue's latest move to todo is not: Dispatch can have dropped the links
// it names before that move. ReadmittedSeq alone would miss a move that re-admits nothing and a
// child its architect restarted, and TodoMoveSeq is 0 once the issue leaves todo.
func (f LineFacts) VisibleBlockersOf(issue Issue) (VisibleBlockers, bool) {
	seen, kept := f.VisibleBlockers[issue.Key]
	return seen, kept && seen.Revision >= max(issue.ReadmittedSeq, issue.TodoMoveSeq)
}

// VisibleBlockers answers, by issue, the blockers PutVisibleBlockers last kept for project.
func (s *Postgres) VisibleBlockers(ctx context.Context, tx pgx.Tx, project string) (map[string]VisibleBlockers, error) {
	var seen map[string]VisibleBlockers
	err := tx.QueryRow(ctx, `select observed from admission_blockers where project = $1`, project).Scan(&seen)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the blockers Dispatch showed of the issues of %s: %w", project, err)
	}
	return seen, nil
}

// VisibleBlockersForIssue reads the display blockers last kept for one issue.
func (s *Postgres) VisibleBlockersForIssue(ctx context.Context, tx pgx.Tx, project, issue string) (VisibleBlockers, error) {
	var seen VisibleBlockers
	err := tx.QueryRow(ctx, `select coalesce(observed -> $2::text, '{}'::jsonb) from admission_blockers where project = $1`, project, issue).Scan(&seen)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return VisibleBlockers{}, fmt.Errorf("read the blockers Dispatch showed of %s in %s: %w", issue, project, err)
	}
	return seen, nil
}

// PutVisibleBlockers replaces the blockers kept for project. The caller holds the admission lock,
// so no other pass's answers are lost between its read and this write.
func (s *Postgres) PutVisibleBlockers(ctx context.Context, tx pgx.Tx, project string, seen map[string]VisibleBlockers) error {
	tag, err := tx.Exec(ctx, `insert into admission_blockers (project, observed) values ($1, $2)
		on conflict (project) do update set observed = excluded.observed`, project, seen)
	if err != nil {
		return fmt.Errorf("keep the blockers Dispatch showed of the issues of %s: %w", project, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
