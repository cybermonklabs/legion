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
	native  func(context.Context, string) bool
}

var _ intake.Handler = (*Mirror)(nil)

type nativeReadingKey struct{}

// WithNativeAdmission identifies readings that use Dispatch's typed eligibility.
func WithNativeAdmission(ctx context.Context, native func(context.Context, string) bool) context.Context {
	return context.WithValue(ctx, nativeReadingKey{}, native)
}

func NewMirror(store record.Store, project string) *Mirror {
	return &Mirror{store: store, project: project}
}

// NativeAdmission identifies the readings that use Dispatch's typed eligibility when the context identifies none.
func (m *Mirror) NativeAdmission(native func(context.Context, string) bool) *Mirror {
	m.native = native
	return m
}

func (m *Mirror) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	switch fact := fact.(type) {
	case intake.DispatchIssue:
		observed := intake.IssueStatus{Key: fact.Key, Project: m.project, Status: fact.Status, Blockers: fact.Blockers,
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
				Status: record.Carry(child.Status), Parent: record.Carry(child.Parent), Blockers: record.Carry(child.BlockedBy)}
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
		if len(fact.BlockerMerges) != 0 {
			if err := m.store.PutBlockerMergeReads(ctx, tx, fact.BlockerMerges); err != nil {
				return intake.Result{}, err
			}
		}
	}
	return intake.Result{}, nil
}

func (m *Mirror) put(ctx context.Context, tx pgx.Tx, reading record.DispatchReading) error {
	native, _ := ctx.Value(nativeReadingKey{}).(func(context.Context, string) bool)
	if native == nil {
		native = m.native
	}
	if native != nil && native(ctx, reading.Key) {
		reading.Blockers = record.Carried[[]string]{}
		reading.ClearBlockers = true
	}
	return m.store.PutDispatchIssue(ctx, tx, reading)
}

func readingOf(observed intake.IssueStatus) record.DispatchReading {
	reading := record.DispatchReading{Key: observed.Key, Project: observed.Project, Seq: observed.Seq,
		Status: record.Carry(observed.Status), Parent: record.Carry(observed.Parent), Blockers: record.Carry(observed.Blockers),
		Labels: record.Carry(observed.Labels), Rank: record.Carry(observed.Rank)}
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
	return intake.IssueStatus{Key: summary.Key, Project: project, Status: summary.Status, Blockers: summary.BlockedBy,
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
