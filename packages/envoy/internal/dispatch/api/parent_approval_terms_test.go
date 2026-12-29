package api

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	parentTermsRequirement = "\n## Requirements\n\n:::requirement{#read-title}\nRead the title of an archive entry.\n:::\n"
	parentTermsContext     = "\n## Context\n\nThe title is read once.\n"
)

func TestParentApprovalRequiresAPersonToChangeTermDefinitions(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	lease := termLine("lease", leaseDefinition)
	checks := "\n## Checks\n\n" + f.check("read-speed", "The read is fast.")
	verification := func(definition string) string {
		return "# Verification\n\n## Terms\n\n- " + termLine("fast", definition) + "\n" + checks
	}
	for _, test := range []struct {
		name, next   string
		verification bool
		allowed      bool
	}{
		{name: "changed", next: specWithTerms(termLine("lease", otherLease)) + parentTermsRequirement},
		{name: "added", next: specWithTerms(lease, termLine("session", sessionDefinition)) + parentTermsRequirement},
		{name: "removed", next: "# Spec\n" + parentTermsRequirement},
		{name: "unchanged", next: specWithTerms(lease) + parentTermsRequirement + parentTermsContext, allowed: true},
		{name: "Verification changed", verification: true, next: verification("Under 10 s.") + parentTermsContext},
		{name: "Verification unchanged", verification: true, next: verification("Under 100 ms.") + parentTermsContext, allowed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			child := asOfIssue(t, f.rig.handler, map[string]any{
				"project": brokerTestProject, "parent": f.parent.Key, "assignee": "alice",
				"title": "Read the archive title", "spec": specWithTerms(lease) + parentTermsRequirement,
			})
			name, field, artifactID := "spec.md", "spec_version", child.PrimaryArtifactID
			if test.verification {
				name, field = "verification.md", "verification_version"
				artifactID = f.verification(t, child.Key, verification("Under 100 ms.")).Artifact.ID
			}
			person := reviewDocument(t, f.rig.handler, artifactID, "alice", "approved", "")
			if person.Kind != "person" || person.State != "approved" || person.Version != 1 || person.Actor.Kind != "user" || person.Actor.ID != "alice" {
				t.Fatalf("initial %s review = %+v, want Alice's approval of v1", name, person)
			}
			next := uploadDocument(t, f.rig.handler, "/api/v1/issues/"+child.Key, name, test.next)
			if next.Artifact.ID != artifactID || next.Version.Number != 2 {
				t.Fatalf("child %s upload = %s v%d, want %s v2", name, next.Artifact.ID, next.Version.Number, artifactID)
			}

			response := f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{field: 2})
			reviews := listReviews(t, f.rig.handler, artifactID)
			f.requireNoAsk(t, child.Key)
			if test.allowed {
				requireTaken(t, "approve v2 with the same definition", response, http.StatusCreated)
				if len(reviews) != 2 || reviews[0].Version != 2 || reviews[0].Kind != "parent_owner" || reviews[0].State != "approved" || reviews[1].ID != person.ID {
					t.Fatalf("reviews = %+v, want Alice's v1 and a parent approval of v2", reviews)
				}
				return
			}
			if response.Code != http.StatusConflict {
				t.Errorf("parent approval (%s): status=%d body=%s, want 409", test.name, response.Code, response.Body)
			} else if code, _ := refusalOf(t, response); code != "PARENT_APPROVAL_NEEDS_PERSON" {
				t.Errorf("parent approval refusal = %q, want PARENT_APPROVAL_NEEDS_PERSON", code)
			}
			if len(reviews) != 1 || reviews[0].ID != person.ID {
				t.Errorf("reviews = %+v, want only Alice's review %s", reviews, person.ID)
			}
		})
	}
}

func TestOnlyPersonApprovalsSupplyGoverningSpecTerms(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	level := createFormIssue(t, tree.handler, tree.root, "Another parent", "# Work\n")
	text := specWithTerms(termLine("lease", leaseDefinition)) + parentTermsRequirement
	child := createFormIssue(t, tree.handler, tree.root, "Defines lease", text)
	seedLegacyParentTermReview(t, tree, child, tree.root, 1)

	t.Run("current parent only", func(t *testing.T) {
		requireTerms(t, tree.handler, child.PrimaryArtifactID)
	})
	reparentFormIssue(t, tree.handler, child.Key, level.Key)
	t.Run("former parent only", func(t *testing.T) {
		requireTerms(t, tree.handler, child.PrimaryArtifactID)
	})

	approveFormDocument(t, tree.handler, child.PrimaryArtifactID)
	want := specFormTerm{Term: "lease", Definition: leaseDefinition, Document: "spec.md", Version: 1, Issue: child.Key}
	requireTerms(t, tree.handler, child.PrimaryArtifactID, want)
	next := uploadDocument(t, tree.handler, "/api/v1/issues/"+child.Key, "spec.md", text+parentTermsContext)
	if next.Artifact.ID != child.PrimaryArtifactID || next.Version.Number != 2 {
		t.Fatalf("child spec upload = %s v%d, want %s v2", next.Artifact.ID, next.Version.Number, child.PrimaryArtifactID)
	}
	seedLegacyParentTermReview(t, tree, child, level.Key, 2)
	t.Run("newer parent approval with the same definition", func(t *testing.T) {
		requireTerms(t, tree.handler, child.PrimaryArtifactID, want)
	})
	reparentFormIssue(t, tree.handler, child.Key, tree.root)
	t.Run("person approval after a move", func(t *testing.T) {
		requireTerms(t, tree.handler, child.PrimaryArtifactID, want)
	})
}

func TestOnlyPersonApprovalsOrderGoverningSpecTerms(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	group := createFormIssue(t, tree.handler, tree.outside, "Archive work", "# Work\n")
	text := specWithTerms(termLine("lease", otherLease)) + parentTermsRequirement
	child := createFormIssue(t, tree.handler, group.Key, "Defines lease with an earlier parent review", text)
	seedLegacyParentTermReview(t, tree, child, group.Key, 1)
	first := createFormIssue(t, tree.handler, group.Key, "First person-approved definition", specWithTerms(termLine("lease", leaseDefinition)))
	approveFormDocument(t, tree.handler, first.PrimaryArtifactID)
	next := uploadDocument(t, tree.handler, "/api/v1/issues/"+child.Key, "spec.md", text+parentTermsContext)
	if next.Artifact.ID != child.PrimaryArtifactID || next.Version.Number != 2 {
		t.Fatalf("child spec upload = %s v%d, want %s v2", next.Artifact.ID, next.Version.Number, child.PrimaryArtifactID)
	}
	approveFormDocument(t, tree.handler, child.PrimaryArtifactID)

	// Both definitions enter the root in the same move, so their review order decides which governs.
	reparentFormIssue(t, tree.handler, group.Key, tree.root)
	t.Run("first person approval governs", func(t *testing.T) {
		requireTerms(t, tree.handler, child.PrimaryArtifactID,
			specFormTerm{Term: "lease", Definition: leaseDefinition, Document: "spec.md", Version: 1, Issue: first.Key})
	})
	reparentFormIssue(t, tree.handler, first.Key, tree.outside)
	requireTerms(t, tree.handler, child.PrimaryArtifactID,
		specFormTerm{Term: "lease", Definition: otherLease, Document: "spec.md", Version: 2, Issue: child.Key})
}

// The ledger writes the same review and event as the parent route, including for definitions
// that the route no longer lets a parent approve.
func seedLegacyParentTermReview(t *testing.T, tree specFormTree, child formIssue, parent string, version int) {
	t.Helper()
	ctx := t.Context()
	tx, err := tree.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if current, err := lockIssueOwners(ctx, tx, child.Key, parent); err != nil || current == nil || *current != parent {
		t.Fatalf("lock child %s with parent %s: parent=%v err=%v", child.Key, parent, current, err)
	}
	artifact, err := loadArtifactRowByID(ctx, tx, child.PrimaryArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, ledger := tree.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	actor := model.Actor{Kind: "session", ID: brokerTestSession, Proven: true}
	var review model.ArtifactReview
	if err := ledger.PlanParentReview(ctx, tree.deps.Events, artifact, version, parent, actor,
		"Approved by the parent architect.", func(written model.ArtifactReview, _ model.Event) { review = written }); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if review.EventSeq == nil || review.ContentSHA256 == nil {
		t.Fatalf("seeded review lacks its event sequence or content hash: %+v", review)
	}
}
