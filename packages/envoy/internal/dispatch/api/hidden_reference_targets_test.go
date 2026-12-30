package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (named namedReferences) blocks() []string {
	blocks := []string{}
	for _, reference := range named.Listed {
		if reference.Kind == "block" {
			_, block, _ := strings.Cut(reference.ID, "#")
			blocks = append(blocks, block)
		}
	}
	slices.Sort(blocks)
	return blocks
}

// TestAWriteNamesTheHiddenIssueThatItsTextLinks: a comment links a hidden issue, and an edit takes the link away. Both change
// the hidden issue's page, so both events name it to a member, whoever writes. A writer outside the project is told nothing.
func TestAWriteNamesTheHiddenIssueThatItsTextLinks(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	rig.seedReader(t, followerReaders[0])
	outsider := followerReaders[0].login
	hidden := rig.issue(t, privateTestProject, "Hidden issue", nil)
	issue := rig.issue(t, brokerTestProject, "Visible issue", nil)
	rig.makePrivate(t)
	for _, writer := range []string{brokerTestPerson, outsider} {
		created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": readKeys(hidden)}, writer)
		comment := createdID(t, created)
		edited := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "Read nothing."}, writer)
		requireTaken(t, writer+" takes the link away", edited, http.StatusOK)
		for eventType, answer := range map[string]string{"comment.created": created.Body.String(), "comment.edited": edited.Body.String()} {
			if strings.Contains(answer, model.ReferencesChangedKey) {
				t.Errorf("the answer to %s's write of %s says which links it changed: %s", writer, eventType, answer)
			}
			for reader, want := range map[string][]string{brokerTestPerson: {hidden}, outsider: {}} {
				if named := referencesNamedBy(t, rig, reader, "v1", issue, eventType, comment); !slices.Equal(named.issues(), want) {
					t.Errorf("%s written by %s names the issues %v to %s, want %v", eventType, writer, named.issues(), reader, want)
				}
			}
		}
	}
}

// TestASaveNamesABlockWhetherOrNotAHiddenTextCitesIt: a save changes two blocks of a public document. One is cited, by a
// hidden comment alone. While nothing is hidden, the event names the cited one. Once the comment is hidden, a name for that
// block alone would tell every reader of the document that something hidden cites it, so the event names both.
func TestASaveNamesABlockWhetherOrNotAHiddenTextCitesIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	rig.seedReader(t, followerReaders[0])
	outsider := followerReaders[0].login
	citing := rig.issue(t, privateTestProject, "Hidden notes on the rules", nil)
	requireNamed := func(when, writer string, want ...string) {
		t.Helper()
		issue := rig.issue(t, brokerTestProject, "Rules changed by "+writer+", "+when, map[string]any{
			"spec": ":::requirement{#cited}\nThe first words.\n:::\n\n:::requirement{#alone}\nThe other words.\n:::\n",
		})
		requireTaken(t, "cite a block of "+issue, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+citing+"/comments",
			map[string]any{"body": "Read " + refs.BlockRef("dispatch://"+issue+"/spec", "cited") + "."}), http.StatusCreated)
		edited := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts/spec/edits", map[string]any{"ops": []map[string]any{
			{"op": "replace", "find": "The first words.", "with": "The second words."},
			{"op": "replace", "find": "The other words.", "with": "The changed words."},
		}}, writer)
		if edited.Code != http.StatusOK && edited.Code != http.StatusCreated {
			t.Fatalf("%s, %s edits both blocks: status=%d body=%s", when, writer, edited.Code, edited.Body.String())
		}
		for _, reader := range []string{brokerTestPerson, outsider} {
			if named := referencesNamedBy(t, rig, reader, "v1", issue, "artifact.version", ""); named.Cut || !slices.Equal(named.blocks(), want) {
				t.Errorf("%s, the event of %s's save names the blocks %v to %s, want %v", when, writer, named.blocks(), reader, want)
			}
		}
	}
	requireNamed("while nothing is hidden", brokerTestPerson, "cited")
	requireNamed("while nothing is hidden", outsider, "cited")
	rig.makePrivate(t)
	requireNamed("once the citing comment is hidden", brokerTestPerson, "alone", "cited")
	requireNamed("once the citing comment is hidden", outsider, "alone", "cited")
}

// TestASaveOfMoreBlocksThanAnEventListsNamesTheirKindAlone: nobody cites a block of the document, and a save changes one more
// than an event lists.
func TestASaveOfMoreBlocksThanAnEventListsNamesTheirKindAlone(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	rig.seedReader(t, followerReaders[0])
	issue := rig.issue(t, brokerTestProject, "Many rules", nil)
	rig.makePrivate(t)
	rules := func(words string) string {
		var text strings.Builder
		for number := range refs.CountedChangeLimit + 1 {
			fmt.Fprintf(&text, ":::requirement{#rule-%d}\n%s of rule %d.\n:::\n\n", number, words, number)
		}
		return text.String()
	}
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "rules.md", rules("The first words"))
	document := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "rules.md", rules("The second words"))
	if document.Version.Number != 2 {
		t.Fatalf("the second upload is version %d, want 2", document.Version.Number)
	}
	for _, reader := range []string{brokerTestPerson, followerReaders[0].login} {
		named := referencesNamedBy(t, rig, reader, "v1", issue, "artifact.version", document.Artifact.ID)
		if !named.Cut || !slices.Equal(named.CutKinds, []string{"block"}) || len(named.blocks()) != 0 {
			t.Errorf("%s gets the kinds %v past the cap and %d blocks, want the kind block and none", reader, named.CutKinds, len(named.blocks()))
		}
	}
}
