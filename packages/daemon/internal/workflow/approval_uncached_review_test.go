package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// uncachedReviewedAt is Dispatch's time of the person's review in these tests.
var uncachedReviewedAt = time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)

// uncachedChanges and uncachedApproval are a person's review of version 4 of gatedRoot's spec,
// gateDoc, at sequence 10 of its event log: a changes request and an approval.
var (
	uncachedChanges = intake.ApprovalReview{Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path",
		Mark: record.EventMark{Seq: 10, At: uncachedReviewedAt}, Actor: approvalReviewer}
	uncachedApproval = intake.ApprovalReview{Kind: intake.DispatchArtifactApproved, Version: 4,
		Mark: record.EventMark{Seq: 10, At: uncachedReviewedAt}, Actor: approvalReviewer}
)

// uncachedRead is the approval seed's read of gatedRoot's spec, gateDoc, whose latest review is
// review, with the version a person approved: review's own version where review is an approval,
// none otherwise.
func uncachedRead(review intake.ApprovalReview) intake.ApprovalRead {
	document := intake.ApprovalDocument{Step: record.DesignStepSpec, ArtifactID: gateDoc, Review: &review}
	if review.Kind == intake.DispatchArtifactApproved {
		document.ApprovedVersion, document.Mark, document.Actor = review.Version, review.Mark, review.Actor
	}
	return intake.ApprovalRead{Root: gatedRoot, Generation: 1, Documents: []intake.ApprovalDocument{document}}
}

// seedWaitingRoot records gatedRoot waiting on a person's answer to its architect's question,
// asked at sequence 9 of its event log.
func seedWaitingRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.AwaitingPerson, Generation: 1, Status: "in_progress", Rank: "U",
		HandedOver: true, LastDispatchSeq: 1, Awaiting: &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 9}}}, phase.AwaitingPerson)
}

// A person's review of a root's spec reaches the root whether or not the record held a row of
// the spec when the review's live event arrived. Here it held none, as before a root's plan is
// given: the live event can say neither that the document is the root's design nor of which step,
// so it queues the approval seed and applies nothing else. The seed's read names the document and
// its latest review, and the review is applied then as its live event is applied to a document the
// record holds (rootDocument): it answers the root's wait on a person, whose resume names it in
// place of a notice, and where the root waits on nobody a changes request is told to the architect
// in a design-changes-requested notice, and an approval in a design-approved one. A replay of the
// read applies nothing again.
func TestAPersonsReviewOfARootDocumentNoRowHeldReachesTheRootByTheSeedsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		waiting bool
		review  intake.ApprovalReview
		// by is what answers the root's wait, "" where it waits on nobody.
		by record.Answer
		// changesTold and approvedTold are how many notices of each kind the architect is sent.
		changesTold, approvedTold int
	}{
		{name: "a changes request answers the root's wait", waiting: true, review: uncachedChanges, by: record.AnsweredByChanges},
		{name: "an approval answers the root's wait in place of design-approved", waiting: true, review: uncachedApproval,
			by: record.AnsweredByApproval},
		{name: "a changes request is told to an architect that waits on nobody", review: uncachedChanges, changesTold: 1},
		{name: "an approval is told to an architect that waits on nobody", review: uncachedApproval, approvedTold: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			apply := applyFacts(t, pool, approvalEngine([]record.DesignStep{record.DesignStepSpec}))
			if tc.waiting {
				seedWaitingRoot(t, pool)
			} else {
				seedGatedTree(t, pool)
			}

			apply("live-review", tc.review.Event(gatedRoot, gateDoc))
			if seeds := issueOutboxOf(t, pool, gatedRoot, string(record.OutboxKindApprovalSeed)); len(seeds) != 1 {
				t.Fatalf("the approval seeds after the live review = %d, want the one it queued", len(seeds))
			}
			if tc.waiting {
				if waiting := recordedRoot(t, pool).Awaiting; waiting == nil || waiting.AnsweredAt != nil {
					t.Fatalf("the wait after the live review = %+v, want it still open: no row says the document is the root's", waiting)
				}
			}

			for _, read := range []string{"read", "replayed-read"} {
				if result := apply(read, uncachedRead(tc.review)); result.Refusal != nil {
					t.Fatalf("the %s was refused: %+v", read, result.Refusal)
				}
				if tc.waiting {
					answered := recordedRoot(t, pool).Awaiting
					want := record.AnsweredDocument{Artifact: gateDoc, Step: record.DesignStepSpec, Version: tc.review.Version}
					if answered == nil || answered.AnsweredAt == nil || answered.AnsweredBy != tc.by || answered.AnsweredDocument == nil ||
						*answered.AnsweredDocument != want {
						t.Fatalf("the wait after the %s = %+v, want it answered by %s of %+v", read, answered, tc.by, want)
					}
				}
				changes := noticesOfKind(t, pool, gatedRoot, "design-changes-requested")
				if len(changes) != tc.changesTold {
					t.Fatalf("design-changes-requested notices after the %s = %#v, want %d", read, changes, tc.changesTold)
				}
				for _, told := range changes {
					if told.Version != 4 || told.Reason != tc.review.Reason || told.Review.Seq != tc.review.Mark.Seq || !told.Review.At.Equal(tc.review.Mark.At) {
						t.Fatalf("the design-changes-requested notice = %#v, want version 4 with the person's reason at the review's mark", told)
					}
				}
				if approved := noticesOfKind(t, pool, gatedRoot, "design-approved"); len(approved) != tc.approvedTold {
					t.Fatalf("design-approved notices after the %s = %#v, want %d", read, approved, tc.approvedTold)
				}
			}
		})
	}
}

// The approval seed's read can reach a root before the live event of the review it names: a read
// queued when the root's plan was given runs after the person asked for changes, and that
// request's live event is delivered after the read. The read tells the architect the changes
// request, and the live event, which now finds the document the read wrote, tells nothing more:
// each review is told once, whichever of its readers comes first.
func TestAChangesRequestTheSeedsReadToldIsNotToldAgainByItsLiveEvent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	apply := applyFacts(t, pool, approvalEngine([]record.DesignStep{record.DesignStepSpec}))
	seedGatedTree(t, pool)

	apply("read", uncachedRead(uncachedChanges))
	if told := noticesOfKind(t, pool, gatedRoot, "design-changes-requested"); len(told) != 1 {
		t.Fatalf("design-changes-requested notices after the read = %#v, want the one the read tells", told)
	}
	if spec, held := approvalsOf(t, pool, gatedRoot)[record.DesignStepSpec]; !held || spec.ArtifactID != gateDoc {
		t.Fatalf("the spec's cache row after the read = %+v, want %s", spec, gateDoc)
	}

	apply("live-review", uncachedChanges.Event(gatedRoot, gateDoc))
	if told := noticesOfKind(t, pool, gatedRoot, "design-changes-requested"); len(told) != 1 {
		t.Fatalf("design-changes-requested notices after the live review = %#v, want the read's one alone", told)
	}
}
