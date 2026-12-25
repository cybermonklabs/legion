package blockers

import (
	"context"
	"fmt"
	"slices"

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
		observed := intake.IssueStatus{Key: fact.Key, Project: m.project, Status: fact.Status, Unmet: fact.Unmet, UnmetKnown: fact.UnmetKnown,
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
			if child.UnmetKnown {
				reading.Unmet = record.Carry(child.Unmet)
			}
			if err := m.put(ctx, tx, reading); err != nil {
				return intake.Result{}, fmt.Errorf("mirror the release's read of %s: %w", child.Issue, err)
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
		if err := m.put(ctx, tx, record.DispatchReading{Key: fact.Key, Project: m.project, Seq: fact.Seq, Unmet: record.Carry(fact.Unmet)}); err != nil {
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

type endedWaits map[string][]string

func WithEndedWaits(ctx context.Context) context.Context {
	return context.WithValue(ctx, endedWaitsKey{}, endedWaits{})
}

func EndedWait(ctx context.Context, key string) []string {
	ended, _ := ctx.Value(endedWaitsKey{}).(endedWaits)
	return ended[key]
}

func (m *Mirror) noteEndedWait(ctx context.Context, tx pgx.Tx, fact intake.DispatchEligibility) error {
	ended, noted := ctx.Value(endedWaitsKey{}).(endedWaits)
	if !noted || len(fact.Unmet) != 0 {
		return nil
	}
	rows, err := m.store.DispatchIssuesOf(ctx, tx, []string{fact.Key})
	if err != nil {
		return fmt.Errorf("read the unmet blockers of %s before Dispatch's eligibility: %w", fact.Key, err)
	}
	for _, row := range rows {
		if row.Key == fact.Key && row.UnmetKnown && len(row.Unmet) > 0 && row.Seq < fact.Seq {
			ended[fact.Key] = slices.Clone(row.Unmet)
		}
	}
	return nil
}

func readingOf(observed intake.IssueStatus) record.DispatchReading {
	reading := record.DispatchReading{Key: observed.Key, Project: observed.Project, Seq: observed.Seq,
		Status: record.Carry(observed.Status), Parent: record.Carry(observed.Parent),
		Labels: record.Carry(observed.Labels), Rank: record.Carry(observed.Rank)}
	if observed.UnmetKnown {
		reading.Unmet = record.Carry(observed.Unmet)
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
	return intake.IssueStatus{Key: summary.Key, Project: project, Status: summary.Status, Unmet: summary.UnmetBlockers, UnmetKnown: summary.UnmetKnown,
		Seq: summary.LastSeq, RankRevision: summary.RankRevision, ClaimedBy: summary.ClaimedBy, ClaimKnown: !summary.ClaimUnread, Parent: parent,
		Labels: summary.Labels, Rank: summary.Rank}
}

func Reconcile(ctx context.Context, tx pgx.Tx, store record.Store, project string, summaries []dispatch.IssueSummary) error {
	mirror := NewMirror(store, project)
	for _, summary := range summaries {
		if err := mirror.put(ctx, tx, readingOf(Observed(project, summary))); err != nil {
			return fmt.Errorf("mirror the boot listing of %s: %w", summary.Key, err)
		}
	}
	return nil
}
