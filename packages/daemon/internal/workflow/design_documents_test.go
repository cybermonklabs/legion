package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The first approval of a root's design document tells the root architect it owns the work,
// whether a person's live approval raised the record's cache of the document or the approval
// seed's read of Dispatch found the approval.
func TestTheFirstDesignApprovedNoticeTellsTheArchitectItOwnsTheWork(t *testing.T) {
	t.Parallel()
	alice := dispatch.Actor{Kind: "user", ID: "alice"}
	for _, approval := range []struct {
		name string
		fact intake.Fact
	}{
		{name: "a person's approval of the cached document", fact: stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 7})},
		{name: "the approval seed's read that finds the approval", fact: intake.ApprovalRead{Root: gatedRoot, Generation: 1,
			Documents: []intake.ApprovalDocument{{Step: record.DesignStepSpec, ArtifactID: gateDoc, ApprovedVersion: 4, Mark: record.EventMark{Seq: 7}, Actor: alice}}}},
	} {
		t.Run(approval.name, func(t *testing.T) {
			pool := migratedPool(t)
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			seedGatedTree(t, pool)
			seedDocument(t, pool, gatedRoot, record.DesignStepSpec, gateDoc)

			if result := apply("approval", approval.fact); result.Refusal != nil {
				t.Fatalf("the approval was refused: %+v", result.Refusal)
			}

			approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
			if len(approved) != 1 || approved[0].Version != 4 || approved[0].Actor != "user:alice" || approved[0].Reason != ownsTheWork {
				t.Fatalf("design-approved notices = %#v, want one of version 4 by user:alice whose reason is %q", approved, ownsTheWork)
			}
		})
	}
}

// A person's changes request reaches the document they reviewed and no other. On the Verification
// document, with both documents approved, it tells the architect once with the version and the
// reason the person gave, and it writes nothing of either approval the record caches: a changes
// request is no approval, and a draft or a review replaces no approved version.
func TestAChangesRequestOnTheVerificationDocumentIsToldOnceAndLowersNoApproval(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	apply := applyFacts(t, pool, stepsEngine(twoSteps(), nil))
	seedGatedTree(t, pool)
	seedApproval(t, pool, gatedRoot, record.DesignStepCriteria, criteriaDoc, 2)
	seedApproval(t, pool, gatedRoot, record.DesignStepSpec, gateDoc, 4)

	apply("changes-on-the-verification-document", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: criteriaDoc,
		Kind: intake.DispatchArtifactChangesRequested, Version: 2, Reason: "tighten the criteria", Actor: approvalReviewer,
		Mark: record.EventMark{Seq: 9}})

	approvals := approvalsOf(t, pool, gatedRoot)
	for step, want := range map[record.DesignStep]int{record.DesignStepCriteria: 2, record.DesignStepSpec: 4} {
		if got := approvals[step]; got.ApprovedVersion == nil || *got.ApprovedVersion != want {
			t.Fatalf("the %s cache row after the changes request = %+v, want version %d approved still", step, got, want)
		}
	}
	// The notice carries the version and the reason of the review: the two documents stand at
	// versions of their own.
	told := noticesOfKind(t, pool, gatedRoot, "design-changes-requested")
	if len(told) != 1 || told[0].Version != 2 || told[0].Reason != "tighten the criteria" {
		t.Fatalf("design-changes-requested notices = %#v, want one of version 2 with the person's reason", told)
	}
}

// Every design decision a notice carries names the document the person reviewed, because a
// decision nobody in its tree hears is kept and relayed under that reference, newest per
// reference (the outbox's parkDecision, record.Store.AddParkedDecision): two documents of one root
// that answered to one reference would replace each other's decision. The spec keeps the
// reference it has always had, so a project that requires the spec alone keys its decisions as
// before.
func TestEachDesignDocumentsDecisionNamesItsOwnDocument(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	apply := applyFacts(t, pool, stepsEngine(twoSteps(), nil))
	seedGatedTree(t, pool)
	seedDocument(t, pool, gatedRoot, record.DesignStepCriteria, criteriaDoc)
	seedDocument(t, pool, gatedRoot, record.DesignStepSpec, gateDoc)

	apply("approve-criteria", stepApproval(gatedRoot, criteriaDoc, 3, record.EventMark{Seq: 7}))
	apply("changes-on-the-spec", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc, Kind: intake.DispatchArtifactChangesRequested,
		Version: 4, Reason: "say what it does not do", Actor: approvalReviewer, Mark: record.EventMark{Seq: 8}})

	approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
	if len(approved) != 1 || approved[0].Ref != "dispatch://"+gatedRoot+"/artifact/verification-md" {
		t.Fatalf("design-approved notices = %#v, want one naming the Verification document", approved)
	}
	changes := noticesOfKind(t, pool, gatedRoot, "design-changes-requested")
	if len(changes) != 1 || changes[0].Ref != "dispatch://"+gatedRoot+"/spec" {
		t.Fatalf("design-changes-requested notices = %#v, want one naming the spec, the reference that document has always had", changes)
	}
}

// A root that waits on a person's answer to its architect's question is answered by a person's
// review of either of its design documents, and the resume names the document the review was of.
// The answer records that document, the step whose cache row held it and the version reviewed
// (record.AnsweredDocument), so the resume asks the record's approval of that step whether the
// review is still the person's word (SupersedingApproval): it never says an approval the predicate
// holds standing no longer stands, and never says a changes request the predicate holds standing
// asks for no revision. A document the approval seed's read finds in place of the one reviewed is
// named as what the step holds now (INFRA-3136 R29): no changes request cleared the approval it
// takes the place of, and the changes request of the document before it still stands.
func TestTheResumeAsksTheReviewOfTheDocumentItWasOf(t *testing.T) {
	t.Parallel()
	changes := func(document string, version int, seq int64) intake.DispatchArtifact {
		return intake.DispatchArtifact{Key: gatedRoot, ArtifactID: document, Kind: intake.DispatchArtifactChangesRequested, Version: version,
			Reason: "name the rollback path", Actor: approvalReviewer, Mark: record.EventMark{Seq: seq}}
	}
	anotherPrimary := intake.ApprovalRead{Root: gatedRoot, Generation: 1,
		Documents: []intake.ApprovalDocument{{Step: record.DesignStepSpec, ArtifactID: "artifact-other"}}}
	const requested = `A person requested changes to your primary document on LEGION-208 at version 4: "name the rollback path"`
	for _, tc := range []struct {
		name   string
		answer intake.DispatchArtifact
		// after is applied once the wait is answered, before the resume is rendered.
		after []intake.Fact
		by    record.Answer
		// reviewed is the step whose document the answering review was of.
		reviewed record.DesignStep
		// superseded says the predicate holds the person's answering review no longer their word.
		superseded bool
		want, not  []string
	}{
		{
			name:   "the primary document's approval",
			answer: stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 10}),
			by:     record.AnsweredByApproval, reviewed: record.DesignStepSpec,
			want: []string{"Your primary document version 4 on LEGION-208 was approved.", ownsTheWork},
			not:  []string{"no longer stands", "Verification document"},
		},
		{
			name:   "the Verification document's approval",
			answer: stepApproval(gatedRoot, criteriaDoc, 6, record.EventMark{Seq: 10}),
			by:     record.AnsweredByApproval, reviewed: record.DesignStepCriteria,
			want: []string{"Your Verification document version 6 on LEGION-208 was approved.", ownsTheWork},
			not:  []string{"no longer stands", "primary document"},
		},
		{
			name:   "the primary document's changes request",
			answer: changes(gateDoc, 4, 10),
			by:     record.AnsweredByChanges, reviewed: record.DesignStepSpec,
			want: []string{requested, "revise the primary document as they ask"},
			not:  []string{"asks for no revision now", "Verification document", ownsTheWork},
		},
		{
			name:   "the primary document's changes request, the same version approved after it",
			answer: changes(gateDoc, 4, 10),
			after:  []intake.Fact{stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 11})},
			by:     record.AnsweredByChanges, reviewed: record.DesignStepSpec, superseded: true,
			want: []string{"the primary document was approved at version 4 after it, so the review asks for no revision now"},
			not:  []string{"revise the primary document"},
		},
		{
			name:   "the primary document's approval, another primary document read after it",
			answer: stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 10}),
			after:  []intake.Fact{anotherPrimary},
			by:     record.AnsweredByApproval, reviewed: record.DesignStepSpec, superseded: true,
			want: []string{"Your primary document version 4 on LEGION-208 was approved. That approval no longer stands: " +
				"another document, artifact-other, is now your primary document."},
			not: []string{"a later approval", "Verification document"},
		},
		{
			name:   "the primary document's changes request, another primary document read after it",
			answer: changes(gateDoc, 4, 10),
			after:  []intake.Fact{anotherPrimary},
			by:     record.AnsweredByChanges, reviewed: record.DesignStepSpec,
			want: []string{requested,
				"The review was of a document since replaced: another document, artifact-other, is now your primary document."},
			not: []string{"asks for no revision now"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			apply := applyFacts(t, pool, stepsEngine(twoSteps(), nil))
			seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.AwaitingPerson, Generation: 1, Status: "in_progress", Rank: "U",
				HandedOver: true, LastDispatchSeq: 1, Awaiting: &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 9}}}, phase.AwaitingPerson)
			seedDocument(t, pool, gatedRoot, record.DesignStepSpec, gateDoc)
			seedApproval(t, pool, gatedRoot, record.DesignStepCriteria, criteriaDoc, 5)

			if result := apply("answer", tc.answer); result.Refusal != nil {
				t.Fatalf("the answering review was refused: %+v", result.Refusal)
			}
			answered := recordedRoot(t, pool).Awaiting
			want := record.AnsweredDocument{Artifact: tc.answer.ArtifactID, Step: tc.reviewed, Version: tc.answer.Version}
			if answered == nil || answered.AnsweredAt == nil || answered.AnsweredBy != tc.by || answered.AnsweredDocument == nil ||
				*answered.AnsweredDocument != want {
				t.Fatalf("the wait = %+v, want it answered by %s of %+v", answered, tc.by, want)
			}
			for i, fact := range tc.after {
				if result := apply(fmt.Sprintf("after-%d", i), fact); result.Refusal != nil {
					t.Fatalf("the fact after the answer was refused: %+v", result.Refusal)
				}
			}

			var approvals map[record.DesignStep]record.DesignApproval
			var task string
			seedRecord(t, pool, func(tx pgx.Tx) error {
				var err error
				if approvals, err = record.NewStore().ApprovalsOf(t.Context(), tx, gatedRoot); err != nil {
					return err
				}
				task, err = ResumeAwaitedRootTask(t.Context(), tx, record.NewStore(), gatedRoot, *answered)
				return err
			})
			// The predicate's answer for the person's answering review is the resume's to say: it
			// may not say a review the predicate holds standing no longer stands, or the other way
			// round.
			review := Decision{Kind: record.DecisionDesignApproved, Step: tc.reviewed, Artifact: tc.answer.ArtifactID, Version: tc.answer.Version}
			if tc.by == record.AnsweredByChanges {
				review.Kind, review.Mark = record.DecisionDesignChangesRequested, answered.Since
			}
			if superseded := SupersedingApproval(approvalOfStep(approvals, tc.reviewed), review); (superseded != nil) != tc.superseded {
				t.Fatalf("SupersedingApproval(the %s row %+v, %+v) = %+v, want it superseded: %t", tc.reviewed, approvals[tc.reviewed], review,
					superseded, tc.superseded)
			}
			for _, want := range tc.want {
				if !strings.Contains(task, want) {
					t.Errorf("resume task %q, want it to name %q", task, want)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(task, not) {
					t.Errorf("resume task %q, want no %q", task, not)
				}
			}
		})
	}
}

// designDocumentLines is every line of logged that speaks of a design document, from its message
// on.
func designDocumentLines(logged *bytes.Buffer) []string {
	lines := []string{}
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if strings.Contains(line, "design document") {
			lines = append(lines, line[strings.Index(line, "msg="):])
		}
	}
	return lines
}

// A person's approval that raises the version the record caches of a root's design document writes
// one Info line naming the issue, the document's step, the document, the version and the sequence
// of the approval, so the journal says what a person approved without a read of the daemon's state.
// A changes request, a version and an approval of a version the record already holds raise
// nothing and write no such line.
func TestAPersonsApprovalOfARootsDesignDocumentLogsOneLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1",
		Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	seedDocument(t, pool, "LEGION-1", record.DesignStepSpec, "art-1")
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
	for _, step := range []struct {
		name string
		fact intake.Fact
		want []string
	}{
		{"a changes request", intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "art-1", Kind: intake.DispatchArtifactChangesRequested, Version: 2,
			Reason: "tighten it", Actor: approvalReviewer, Mark: record.EventMark{Seq: 5}}, nil},
		{"a new version", intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "art-1", Kind: intake.DispatchArtifactVersion, Version: 3,
			Mark: record.EventMark{Seq: 6}}, nil},
		{"the approval", intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "art-1", Kind: intake.DispatchArtifactApproved, Version: 3,
			Actor: approvalReviewer, Mark: record.EventMark{Seq: 7}},
			[]string{`msg="workflow: a person approved a version of a root's design document" issue=LEGION-1 step=spec artifact=art-1 version=3 seq=7`}},
		{"the same version approved again", intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "art-1", Kind: intake.DispatchArtifactApproved, Version: 3,
			Actor: approvalReviewer, Mark: record.EventMark{Seq: 8}}, nil},
	} {
		logged.Reset()
		if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", step.name, step.fact, engine, admissionStub{}); err != nil {
			t.Fatalf("apply %s: %v", step.name, err)
		}
		if got := designDocumentLines(&logged); strings.Join(got, "\n") != strings.Join(step.want, "\n") {
			t.Fatalf("%s logged %q; want %q", step.name, got, step.want)
		}
	}
}

// An approval whose transaction does not commit writes no line, and the same approval applied the
// same way in a transaction that commits writes it.
func TestADesignDocumentsApprovalThatDoesNotCommitLogsNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1",
		Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	seedDocument(t, pool, "LEGION-1", record.DesignStepSpec, "art-1")
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
	approval := intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "art-1", Kind: intake.DispatchArtifactApproved, Version: 2,
		Actor: approvalReviewer, Mark: record.EventMark{Seq: 7}}
	errRolledBack := errors.New("the test rolls the approval back")
	apply := func(end error) error {
		return store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := engine.Apply(ctx, tx, approval); err != nil {
				return fmt.Errorf("apply the approval: %w", err)
			}
			return end
		})
	}
	if err := apply(errRolledBack); !errors.Is(err, errRolledBack) {
		t.Fatalf("the approval = %v, want it rolled back", err)
	}
	if got := designDocumentLines(&logged); len(got) != 0 {
		t.Fatalf("logged %q for an approval that never committed", got)
	}

	if err := apply(nil); err != nil {
		t.Fatalf("the approval applied again = %v, want it committed", err)
	}
	if got := designDocumentLines(&logged); len(got) != 1 {
		t.Fatalf("the committed approval logged %q, want the one line of the approval", got)
	}
}
