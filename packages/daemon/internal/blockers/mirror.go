package blockers

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type Mirror struct {
	store   record.Store
	project string
}

var _ intake.Handler = (*Mirror)(nil)

func NewMirror(store record.Store, project string) *Mirror {
	return &Mirror{store: store, project: project}
}

func (m *Mirror) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	switch fact := fact.(type) {
	case intake.DispatchIssue:
		observed := intake.IssueStatus{Key: fact.Key, Project: m.project, Status: fact.Status, Eligible: fact.Eligible,
			Seq: fact.Seq, ClaimedBy: fact.ClaimedBy, ClaimKnown: fact.ClaimKnown, Parent: fact.Parent, Labels: fact.Labels, Rank: fact.Rank}
		reading := readingOf(observed)
		reading.Applied = true
		if err := m.put(ctx, tx, reading); err != nil {
			return intake.Result{}, err
		}
	case intake.DispatchClaim:
		if err := m.store.PutDispatchClaim(ctx, tx, fact.Key, fact.ClaimedBy, fact.Seq); err != nil {
			return intake.Result{}, err
		}
	case intake.ChildAdoption:
		for _, child := range fact.Children {
			if child.Seq == 0 {
				continue
			}
			reading := record.DispatchReading{Key: child.Issue, Project: m.project, Seq: child.Seq,
				Status: record.Carry(child.Status), Parent: record.Carry(child.Parent)}
			if child.Eligible != nil {
				reading.Eligible = record.Carry(*child.Eligible)
			}
			if err := m.put(ctx, tx, reading); err != nil {
				return intake.Result{}, fmt.Errorf("mirror the release's read of %s: %w", child.Issue, err)
			}
			if child.Writing == "" {
				continue
			}
			if err := m.store.PutDispatchStatusAt(ctx, tx, child.Issue, child.Seq, child.Writing); err != nil {
				return intake.Result{}, fmt.Errorf("mirror the release's write of %s: %w", child.Issue, err)
			}
		}
	case intake.ControllerTick:
		for _, observed := range fact.Observed {
			if err := m.put(ctx, tx, readingOf(observed)); err != nil {
				return intake.Result{}, fmt.Errorf("mirror the turn's re-read of %s: %w", observed.Key, err)
			}
		}
	case intake.DispatchEligibility:
		if err := m.noteEndedWait(ctx, tx, fact); err != nil {
			return intake.Result{}, err
		}
		if err := m.put(ctx, tx, record.DispatchReading{Key: fact.Key, Project: m.project, Seq: fact.Seq, Eligible: record.Carry(fact.Eligible)}); err != nil {
			return intake.Result{}, fmt.Errorf("mirror Dispatch's eligibility of %s: %w", fact.Key, err)
		}
	case intake.RankOrder:
		if fact.Project == m.project {
			if err := m.store.PutRankOrder(ctx, tx, fact.Project, fact.Revision, fact.Keys); err != nil {
				return intake.Result{}, err
			}
		}
	}
	return intake.Result{}, nil
}

func (m *Mirror) put(ctx context.Context, tx pgx.Tx, reading record.DispatchReading) error {
	return m.store.PutDispatchIssue(ctx, tx, reading)
}

type endedWaitsKey struct{}

type endedWaits map[string]bool

func WithEndedWaits(ctx context.Context) context.Context {
	return context.WithValue(ctx, endedWaitsKey{}, endedWaits{})
}

func EndedWait(ctx context.Context, key string) bool {
	ended, _ := ctx.Value(endedWaitsKey{}).(endedWaits)
	return ended[key]
}

func (m *Mirror) noteEndedWait(ctx context.Context, tx pgx.Tx, fact intake.DispatchEligibility) error {
	ended, noted := ctx.Value(endedWaitsKey{}).(endedWaits)
	if !noted || !fact.Eligible {
		return nil
	}
	rows, err := m.store.DispatchIssuesOf(ctx, tx, []string{fact.Key})
	if err != nil {
		return fmt.Errorf("read whether %s waited on its blockers before Dispatch's eligibility: %w", fact.Key, err)
	}
	for _, row := range rows {
		if row.Key == fact.Key && row.Eligible != nil && !*row.Eligible && row.Seq < fact.Seq {
			ended[fact.Key] = true
		}
	}
	return nil
}

func readingOf(observed intake.IssueStatus) record.DispatchReading {
	reading := record.DispatchReading{Key: observed.Key, Project: observed.Project, Seq: observed.Seq,
		Status: record.Carry(observed.Status), Parent: record.Carry(observed.Parent),
		Labels: record.Carry(observed.Labels), Rank: record.Carry(observed.Rank)}
	if observed.Eligible != nil {
		reading.Eligible = record.Carry(*observed.Eligible)
	}
	if observed.ClaimKnown {
		reading.ClaimedBy, reading.ClaimSeq = observed.ClaimedBy, observed.Seq
	}
	return reading
}

func Observed(project string, summary dispatch.IssueSummary) intake.IssueStatus {
	parent := ""
	if summary.Parent != nil {
		parent = *summary.Parent
	}
	return intake.IssueStatus{Key: summary.Key, Project: project, Status: summary.Status, Eligible: summary.Eligible,
		Seq: summary.LastSeq, ClaimedBy: summary.ClaimedBy, ClaimKnown: !summary.ClaimUnread, Parent: parent,
		Labels: summary.Labels, Rank: summary.Rank}
}

// Reconcile writes a listing of the project's issues, and Dispatch's committed order read with it
// when order is not nil, into the copy of Dispatch in tx, so that admission decides on both
// together.
func Reconcile(ctx context.Context, tx pgx.Tx, store record.Store, project string, summaries []dispatch.IssueSummary, order *intake.RankOrder) error {
	mirror := NewMirror(store, project)
	for _, summary := range summaries {
		if err := mirror.put(ctx, tx, readingOf(Observed(project, summary))); err != nil {
			return fmt.Errorf("mirror the boot listing of %s: %w", summary.Key, err)
		}
	}
	if order == nil {
		return nil
	}
	if _, err := mirror.Apply(ctx, tx, *order); err != nil {
		return fmt.Errorf("mirror Dispatch's committed order of %s at revision %d: %w", order.Project, order.Revision, err)
	}
	return nil
}
