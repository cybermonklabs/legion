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

type nativeReadingKey struct{}

// WithNativeAdmission identifies readings that use Dispatch's typed eligibility.
func WithNativeAdmission(ctx context.Context, native func(context.Context, string) bool) context.Context {
	return context.WithValue(ctx, nativeReadingKey{}, native)
}

func NewMirror(store record.Store, project string) *Mirror {
	return &Mirror{store: store, project: project}
}

func (m *Mirror) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	switch fact := fact.(type) {
	case intake.DispatchIssue:
		if fact.Seq > 0 && fact.Status == "todo" && (fact.StatusChanged || fact.StatusMoveSeq == fact.Seq) &&
			(fact.PersonActor != "" || fact.ControllerMove()) {
			before, err := m.store.DispatchIssueApplied(ctx, tx, fact.Key)
			if err != nil {
				return intake.Result{}, err
			}
			record.NoteDispatchEvent(ctx, fact.Key, fact.Seq, before)
		}
		observed := intake.IssueStatus{Key: fact.Key, Project: m.project, Status: fact.Status, Blockers: fact.Blockers,
			Seq: fact.Seq, ClaimedBy: fact.ClaimedBy, ClaimKnown: fact.ClaimKnown, Parent: fact.Parent, Labels: fact.Labels, Rank: fact.Rank,
			CancelledCloseSeq: fact.CancelledCloseSeq}
		reading := readingOf(observed)
		reading.Applied = true
		if err := m.put(ctx, tx, reading); err != nil {
			return intake.Result{}, err
		}
	case intake.TreeLeave:
		if fact.Issue.Parent == "" && !fact.Issue.ParentKnown {
			break
		}
		reading := record.DispatchReading{Key: fact.Issue.Key, Project: m.project, Seq: fact.Issue.Seq, Parent: record.Carry(fact.Issue.Parent)}
		if err := m.store.PutDispatchIssue(ctx, tx, reading); err != nil {
			return intake.Result{}, fmt.Errorf("mirror the Dispatch parent of %s at %d: %w", fact.Issue.Key, fact.Issue.Seq, err)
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
			reading := readingOf(observed)
			reading.Current = true
			if err := m.put(ctx, tx, reading); err != nil {
				return intake.Result{}, fmt.Errorf("mirror the turn's re-read of %s: %w", observed.Key, err)
			}
		}
	}
	return intake.Result{}, nil
}

func (m *Mirror) put(ctx context.Context, tx pgx.Tx, reading record.DispatchReading) error {
	return m.store.PutDispatchIssue(ctx, tx, nativeAdmissionReading(ctx, reading))
}

func nativeAdmissionReading(ctx context.Context, reading record.DispatchReading) record.DispatchReading {
	if native, _ := ctx.Value(nativeReadingKey{}).(func(context.Context, string) bool); native != nil && native(ctx, reading.Key) {
		reading.Blockers = record.Carried[[]string]{}
		reading.ClearBlockers = true
	}
	return reading
}

func readingOf(observed intake.IssueStatus) record.DispatchReading {
	reading := record.DispatchReading{Key: observed.Key, Project: observed.Project, Seq: observed.Seq,
		Status: record.Carry(observed.Status), Parent: record.Carry(observed.Parent), Blockers: record.Carry(observed.Blockers),
		Labels: record.Carry(observed.Labels), Rank: record.Carry(observed.Rank)}
	reading.CancelledCloseSeq = observed.CancelledCloseSeq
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
		Labels: summary.Labels, Rank: summary.Rank, CancelledCloseSeq: summary.CancelledCloseSeq}
}

func Reconcile(ctx context.Context, tx pgx.Tx, store record.Store, project string, summaries []dispatch.IssueSummary) error {
	if err := store.PutDispatchIssues(ctx, tx, listingReadings(ctx, project, summaries)); err != nil {
		return fmt.Errorf("mirror the Dispatch listing: %w", err)
	}
	return nil
}

func StageRecovery(ctx context.Context, tx pgx.Tx, store record.Store, generation int64, project string, summaries []dispatch.IssueSummary) error {
	return store.StageDispatchRecovery(ctx, tx, generation, listingReadings(ctx, project, summaries))
}

func listingReadings(ctx context.Context, project string, summaries []dispatch.IssueSummary) []record.DispatchReading {
	readings := make([]record.DispatchReading, 0, len(summaries))
	for _, summary := range summaries {
		readings = append(readings, nativeAdmissionReading(ctx, readingOf(Observed(project, summary))))
	}
	return readings
}
