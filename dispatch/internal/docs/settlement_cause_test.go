package docs

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
)

func TestASettlementsRetractionNamesThePersonWhoseEditItSaves(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context.\n\n:::ask{#decision multiple=\"false\" state=\"open\" urgency=\"med\"}\nWhich transport?\n\n- REST: Matches the platform\n- gRPC: Adds streaming\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	before := latestEventID(t, service.store)

	bob := model.Actor{Kind: "user", ID: "bob@example.com"}
	editAsConnectedPeer(t, service, artifactID, 1, bob, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = slices.DeleteFunc(slices.Clone(tree.Children), func(child *pmdoc.Node) bool { return child.ID() == "decision" })
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)

	var author, cause string
	if err := service.store.Pool.QueryRow(t.Context(), `
		select actor->>'id', coalesce(caused_by::text, 'nobody') from events where type = 'ask.resolved' and id > $1
	`, before).Scan(&author, &cause); err != nil {
		t.Fatalf("read the retraction's event: %v", err)
	}
	if author != SettlementActor.ID || cause != "{bob@example.com}" {
		t.Errorf("the retraction is by %s and names %s as its cause, want %s and bob", author, cause, SettlementActor.ID)
	}
}

func TestACarriedApprovalNamesThePersonWhoseEditBroughtItAbout(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.SetFormGate(formKept)
	seedServiceText(t, service, artifactID, "Context.\n")
	settleCurrentGeneration(t, service, artifactID)
	approved := latestVersionNumber(t, service, artifactID)
	approveStoredVersion(t, service.store, artifactID, approved, "alice")
	openStoredApprovalAsk(t, service.store, artifactID, approved)
	before := latestEventID(t, service.store)

	bob := model.Actor{Kind: "user", ID: "bob@example.com"}
	editAsConnectedPeer(t, service, artifactID, 1, bob, replaceRun("Context.", "Context, edited."))
	settleCurrentGeneration(t, service, artifactID)
	editAsConnectedPeer(t, service, artifactID, 2, bob, replaceRun("Context, edited.", "Context."))
	settleCurrentGeneration(t, service, artifactID)

	for _, event := range []string{"artifact.approved", "ask.answered"} {
		var approver, cause string
		if err := service.store.Pool.QueryRow(t.Context(), `
			select actor->>'id', coalesce(caused_by::text, 'nobody') from events where type = $1 and id > $2
		`, event, before).Scan(&approver, &cause); err != nil {
			t.Fatalf("read the %s event: %v", event, err)
		}
		if approver != "alice" || cause != "{bob@example.com}" {
			t.Errorf("the %s event is by %s and names %s as its cause, want alice and bob", event, approver, cause)
		}
	}
}

func TestTheEventsOfADocumentsVersionsNameTheOtherEditorsBesideTheShownOne(t *testing.T) {
	t.Parallel()
	alice, bob := model.Actor{Kind: "user", ID: "alice@example.com"}, model.Actor{Kind: "user", ID: "bob@example.com"}
	for _, test := range []struct {
		name    string
		editors []model.Actor
		cause   string
	}{
		{name: "one person's edits", editors: []model.Actor{alice, alice}, cause: "nobody"},
		{name: "the edits of two people", editors: []model.Actor{bob, alice}, cause: "{bob@example.com}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
			settleCurrentGeneration(t, service, artifactID)
			before := latestEventID(t, service.store)

			editAsConnectedPeer(t, service, artifactID, 1, test.editors[0], replaceRun("First.", "First, edited."))
			editAsConnectedPeer(t, service, artifactID, 2, test.editors[1], replaceRun("Second.", "Second, edited."))
			editAsConnectedPeer(t, service, artifactID, 3, test.editors[1], appendBlocks(t, ciCheckOf("c1", `ci_check="go-test"`)))
			settleCurrentGeneration(t, service, artifactID)
			makeEditNoticeDue(t, service.store, artifactID)
			if sent, err := service.sendDueEditNotices(t.Context()); err != nil || sent != 1 {
				t.Fatalf("the sweep sends %d edit notices (%v), want 1", sent, err)
			}

			for _, event := range []string{"artifact.version", "artifact.human_edited", "block.invalid"} {
				var editor, cause string
				if err := service.store.Pool.QueryRow(t.Context(), `
					select actor->>'id', coalesce(caused_by::text, 'nobody') from events where type = $1 and id > $2
				`, event, before).Scan(&editor, &cause); err != nil {
					t.Fatalf("read the %s event: %v", event, err)
				}
				if editor != alice.ID || cause != test.cause {
					t.Errorf("the %s event shows %s and names %s beside the editor, want alice and %s", event, editor, cause, test.cause)
				}
			}
		})
	}
}
