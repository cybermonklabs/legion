package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// namedMember is one member of the names read, GET /api/v1/reference-targets with
// leading_blocks=true, as a dashboard label reads it: every field the label draws from, decoded
// from the wire, so a field the member carries and the label does not expect fails the row too.
type namedMember struct {
	Ref           string          `json:"ref"`
	Kind          string          `json:"kind"`
	Name          string          `json:"name"`
	Gone          bool            `json:"gone"`
	EditedAt      *time.Time      `json:"edited_at"`
	DeletedAt     *time.Time      `json:"deleted_at"`
	DeletedBy     *model.Actor    `json:"deleted_by"`
	TextTree      json.RawMessage `json:"text_tree"`
	ArtifactKind  string          `json:"artifact_kind"`
	LatestVersion *int            `json:"latest_version"`
}

// namesRead is the names read of references as a label sends it: `leading_blocks=true` with
// Dispatch-Trees: 1, as alice, holding etag when it is set.
func namesRead(t *testing.T, handler http.Handler, references []string, etag string) *httptest.ResponseRecorder {
	t.Helper()
	return listRead(t, handler, referenceTargetsOf(references...)+"&leading_blocks=true", listReadOptions{trees: true, etag: etag})
}

// namedMembers is the answer of a names read that must succeed, one member per reference.
func namedMembers(t *testing.T, response *httptest.ResponseRecorder, references []string) []namedMember {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the names read of %d references: status=%d body=%s", len(references), response.Code, response.Body.String())
	}
	members := decodeBody[struct {
		Targets []namedMember `json:"targets"`
	}](t, response).Targets
	if len(members) != len(references) {
		t.Fatalf("the names read answered %d members for %d references: %s", len(members), len(references), response.Body.String())
	}
	return members
}

// sameMember is whether got answers every field the label draws as want does: the trees compared
// by what they hold, the times by the instant they name.
func sameMember(got, want namedMember) bool {
	return got.Ref == want.Ref && got.Kind == want.Kind && got.Name == want.Name && got.Gone == want.Gone &&
		sameInstant(got.EditedAt, want.EditedAt) && sameInstant(got.DeletedAt, want.DeletedAt) &&
		reflect.DeepEqual(got.DeletedBy, want.DeletedBy) && sameTree(got.TextTree, want.TextTree) &&
		got.ArtifactKind == want.ArtifactKind && reflect.DeepEqual(got.LatestVersion, want.LatestVersion)
}

// sameTree is whether a and b are both absent or hold the same tree, read as values so two trees
// compare by what they hold and not by their bytes.
func sameTree(a, b json.RawMessage) bool {
	absent := func(tree json.RawMessage) bool { return len(tree) == 0 || string(tree) == "null" }
	if absent(a) || absent(b) {
		return absent(a) && absent(b)
	}
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && reflect.DeepEqual(left, right)
}

// shownMember is member as its JSON, for a failure message.
func shownMember(member namedMember) string {
	shown, _ := json.Marshal(member)
	return string(shown)
}

// recordRead is the answer of GET target, a record's own read, as the dashboard sends it (as
// alice, with Dispatch-Trees: 1), which must be 200, decoded into T.
func recordRead[T any](t *testing.T, handler http.Handler, target string) T {
	t.Helper()
	response := listRead(t, handler, target, listReadOptions{trees: true})
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return decodeBody[T](t, response)
}

// labelDocument is a document as its summary gives it: an issue summary's document, or a project
// document's summary.
type labelDocument struct {
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	LatestVersion *int   `json:"latest_version"`
	Primary       bool   `json:"primary"`
}

// member is the document's member under ref: named by its own name, with its kind and latest
// version.
func (d labelDocument) member(ref string) namedMember {
	return namedMember{Ref: ref, Kind: "artifact", Name: d.Name, ArtifactKind: d.Kind, LatestVersion: d.LatestVersion}
}

// labelPost is a comment or a message as its own read gives it.
type labelPost struct {
	Body      string          `json:"body"`
	BodyTree  json.RawMessage `json:"body_tree"`
	EditedAt  *time.Time      `json:"edited_at"`
	DeletedAt *time.Time      `json:"deleted_at"`
	DeletedBy *model.Actor    `json:"deleted_by"`
}

// member is the post's member under ref: named by its body, the leading blocks of its body's
// tree (the whole tree, for a body short of 240 runes), and its marks; a deleted post keeps its
// place, named by the empty body its delete left and carrying no tree.
func (p labelPost) member(ref, kind string) namedMember {
	member := namedMember{Ref: ref, Kind: kind, Name: p.Body, EditedAt: p.EditedAt, DeletedAt: p.DeletedAt, DeletedBy: p.DeletedBy}
	if p.DeletedAt == nil {
		member.TextTree = p.BodyTree
	}
	return member
}

// blockOf is the member of a block of the post post names: gone, as a block read of it is refused
// naming the delete, with the post's marks.
func (p namedMember) blockOf(ref string) namedMember {
	return namedMember{Ref: ref, Kind: "block", Gone: true, EditedAt: p.EditedAt, DeletedAt: p.DeletedAt, DeletedBy: p.DeletedBy}
}

// The names read's inventory (INFRA-6706, G4): one row for each kind and variant of reference a
// dashboard label names (packages/dispatch/web/src/features/refs/routes.ts'
// DispatchReferenceRoute) that the reference grammar reads and that names a record, all of them
// named by one read, GET /api/v1/reference-targets?leading_blocks=true with Dispatch-Trees: 1.
// Each member carries what the record's own read gives the label today
// (features/refs/reference-target.ts' useReferenceData and useReferenceTarget):
//
//   - An issue, and each tab of its page a reference names (PLAIN_ISSUE_TABS and the
//     conversation, as `log` and as its page's segment): the issue's title, from GET
//     /api/v1/issues/{key}/summary. The Decisions tab is named as its document,
//     `artifact/decisions-md`, which the dashboard reads its page as; `dispatch://KEY/decisions`
//     is no reference either grammar reads.
//   - A document - an issue's spec, an issue's document, an issue's image, a project document and
//     an agent conversation's document, pinned to a version or not: its own name, kind and latest
//     version, as its own summary gives them (the issue summary's document, the project
//     document's summary, the agent artifact's last version), from which the label draws an image
//     document's thumbnail. A spec's label titles it by its issue's title, which the issue's own
//     member names. An issue's document or a project document whose address writes its current
//     name rather than its slug resolves to that document too (pinned or not), as the issue
//     summary (`artifactAtAddress`) and the project document summary (`resolveDocumentReference`)
//     resolve it; an issue's non-document artifact, an agent conversation's artifact (whose read
//     resolves the slug alone), and any block addressed through a document's name rather than its
//     slug are gone.
//   - A component: its title, as the project's architecture read gives it.
//   - A block of a spec, of an issue's document, of a project document, of an ask, of a comment
//     and of a message: its text and its whole text's tree, as GET /api/v1/references?to= gives
//     them; a block pinned to a version, the text and the tree that version held.
//   - An ask, a comment and a message, under an issue or on a project document: its text and the
//     leading blocks of the tree its own read answers (question_tree, body_tree), which for a
//     text short of 240 runes is the whole tree, and a post's edited and deleted marks. A deleted
//     post keeps its place, named "" with no tree, and a block of it is gone under the post's
//     marks.
//   - Each kind's missing target: gone, with no name.
//
// The session, the role and the person are named from reads the whole page shares, and the
// handoff, dashboard and threads addresses are named by no text, so none of them is a row.
func TestTheNamesReadNamesEveryLabelKind(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour, files: filestest.NewMemory()})
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "CORE")

	const firstWritten = "A pinned paragraph, as first written."
	issue := createSpecIssue(t, handler, "CORE", "First paragraph.\n\n"+firstWritten+"\n")
	issueRef, owner := "dispatch://"+issue.Key, "/api/v1/issues/"+issue.Key
	specRef := issueRef + "/spec"
	specIDs := blockIDsByText(t, handler, issue.PrimaryArtifactID)
	if specIDs["First paragraph."] == "" || specIDs[firstWritten] == "" {
		t.Fatalf("the spec's blocks are %v, want both paragraphs", specIDs)
	}
	specBlock := specRef + "#b-" + text.EncodeBlockID(specIDs["First paragraph."])
	pinnedSpecBlock := specRef + "#b-" + text.EncodeBlockID(specIDs[firstWritten]) + "@v1"
	editSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "as first written", "with": "as rewritten"}})

	uploadDocument(t, handler, owner, "notes.md", "A first note.\n")
	notes := uploadDocument(t, handler, owner, "notes.md", "A note.\n\nA second note.\n")
	notesRef := issueRef + "/artifact/" + notes.Artifact.Slug
	noteIDs := blockIDsByText(t, handler, notes.Artifact.ID)
	if noteIDs["A note."] == "" {
		t.Fatalf("the issue document's blocks are %v, want its first note", noteIDs)
	}
	uploadDocument(t, handler, owner, "draft.md", "A first renamed note.\n")
	renamedNotes := uploadDocument(t, handler, owner, "draft.md", "A renamed note.\n")
	if renamed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/artifacts/"+renamedNotes.Artifact.ID, map[string]any{
		"name": "launch-notes",
	}, "alice"); renamed.Code != http.StatusOK {
		t.Fatalf("rename the issue document: status=%d body=%s", renamed.Code, renamed.Body.String())
	}
	renamedNotesRef := issueRef + "/artifact/launch-notes"
	renamedNoteIDs := blockIDsByText(t, handler, renamedNotes.Artifact.ID)
	if renamedNoteIDs["A renamed note."] == "" {
		t.Fatalf("the renamed issue document's blocks are %v, want its paragraph", renamedNoteIDs)
	}
	image := uploadImage(t, handler, issue.Key, "diagram.png", "diagram pixels")
	imageRef := issueRef + "/artifact/" + image.Artifact.Slug
	namedImage := uploadImage(t, handler, issue.Key, "poster.png", "poster pixels")
	if _, err := database.Pool.Exec(ctx, `update artifacts set name = $1 where id = $2::uuid`, "launch-poster", namedImage.Artifact.ID); err != nil {
		t.Fatalf("give the issue image a slug-shaped name: %v", err)
	}

	guide := createProjectDocument(t, handler, "CORE", "Guide", "A guide paragraph.\n")
	created(t, "write version 2 of the guide", dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]any{
		"name": "Guide", "content": "A guide paragraph.\n\nA second guide paragraph.\n",
		"precondition": uploadBase(t, handler, guide.ID),
	}, "alice"))
	guideRef := "dispatch://CORE/artifact/" + guide.Slug
	renamedGuide := createProjectDocument(t, handler, "CORE", "handbook.md", "A first renamed guide paragraph.\n")
	created(t, "write version 2 of the renamed guide", dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]any{
		"name": "handbook.md", "content": "A renamed guide paragraph.\n",
		"precondition": uploadBase(t, handler, renamedGuide.ID),
	}, "alice"))
	if renamed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/artifacts/"+renamedGuide.ID, map[string]any{
		"name": "launch-handbook",
	}, "alice"); renamed.Code != http.StatusOK {
		t.Fatalf("rename the project document: status=%d body=%s", renamed.Code, renamed.Body.String())
	}
	renamedGuideRef := "dispatch://CORE/artifact/launch-handbook"
	renamedGuideIDs := blockIDsByText(t, handler, renamedGuide.ID)
	if renamedGuideIDs["A renamed guide paragraph."] == "" {
		t.Fatalf("the renamed project document's blocks are %v, want its paragraph", renamedGuideIDs)
	}
	guideIDs := blockIDsByText(t, handler, guide.ID)
	if guideIDs["A guide paragraph."] == "" {
		t.Fatalf("the guide's blocks are %v, want its first paragraph", guideIDs)
	}
	guideAsk := decodeBody[model.Ask](t, created(t, "ask on the guide", dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+guide.ID+"/asks", map[string]any{
		"question": "Ship the guide?",
	}, "alice")))
	guideComment := decodeBody[model.Comment](t, created(t, "comment on the guide", dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+guide.ID+"/comments", map[string]any{
		"body": "The guide reads right.",
	}, "alice")))

	shot := decodeBody[uploadedArtifact](t, created(t, "upload to the agent's conversation", multipartRequest(t, handler,
		"/api/v1/agents/"+agentSession+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", pngBytes("shot pixels"), "alice")))
	agentRef := "dispatch://agent/" + agentSession + "/artifact/" + shot.Artifact.Slug
	namedShot := decodeBody[uploadedArtifact](t, created(t, "upload a second image to the agent's conversation", multipartRequest(t, handler,
		"/api/v1/agents/"+agentSession+"/artifacts", map[string]string{"name": "other.png"}, "other.png", "image/png", pngBytes("other pixels"), "alice")))
	if _, err := database.Pool.Exec(ctx, `update artifacts set name = $1 where id = $2::uuid`, "agent-shot", namedShot.Artifact.ID); err != nil {
		t.Fatalf("give the agent image a slug-shaped name: %v", err)
	}
	if byName := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+agentSession+"/artifacts/agent-shot", nil, "alice"); byName.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/agents/%s/artifacts/agent-shot: status=%d body=%s, want 404 (slug alone)", agentSession, byName.Code, byName.Body.String())
	}

	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ('CORE', 1, 'acme/core', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (901, 'CORE', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			values ('CORE', 'web', 'Web client', '', null, 901, 1)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the component: %v\n%s", err, statement)
		}
	}

	askID := createIssueAsk(t, handler, issue.Key, "Ship it on Friday?")
	comment := createReferenceAPIComment(t, handler, issue.Key, "A comment's words.")
	editedComment := createReferenceAPIComment(t, handler, issue.Key, "A comment as first written.")
	editThreadComment(t, handler, editedComment.ID, "A comment, corrected.", "alice")
	deletedComment := createReferenceAPIComment(t, handler, issue.Key, "A comment withdrawn.")
	deleteThreadComment(t, handler, deletedComment.ID, "alice")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message's words."}, "alice")
	editedMessage := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message as first written."}, "alice")
	editIssueMessage(t, handler, editedMessage.ID, "A message, corrected.", "alice")
	deletedMessage := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message withdrawn."}, "alice")
	deleteIssueMessage(t, handler, deletedMessage.ID, "alice")

	// What each record's own read gives the label.
	summary := recordRead[struct {
		Title     string          `json:"title"`
		Documents []labelDocument `json:"documents"`
	}](t, handler, owner+"/summary")
	issueDocument := func(slug string, primary bool) labelDocument {
		t.Helper()
		for _, document := range summary.Documents {
			if (primary && document.Primary) || (!primary && document.Slug == slug) {
				return document
			}
		}
		t.Fatalf("the issue summary lists no document %q (primary %t): %#v", slug, primary, summary.Documents)
		return labelDocument{}
	}
	guideSummary := recordRead[labelDocument](t, handler, "/api/v1/projects/CORE/artifacts/"+guide.Slug+"/summary")
	renamedGuideSummary := recordRead[labelDocument](t, handler, "/api/v1/projects/CORE/artifacts/launch-handbook/summary")
	shotRead := recordRead[struct {
		Name     string `json:"name"`
		Kind     string `json:"kind"`
		Versions []struct {
			Number int `json:"number"`
		} `json:"versions"`
	}](t, handler, "/api/v1/agents/"+agentSession+"/artifacts/"+shot.Artifact.Slug)
	if len(shotRead.Versions) == 0 {
		t.Fatalf("the agent's artifact reads no version: %#v", shotRead)
	}
	shotDocument := labelDocument{Name: shotRead.Name, Kind: shotRead.Kind, LatestVersion: &shotRead.Versions[len(shotRead.Versions)-1].Number}
	architecture := recordRead[struct {
		Components []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"components"`
	}](t, handler, "/api/v1/projects/CORE/architecture")
	var componentTitle string
	for _, component := range architecture.Components {
		if component.ID == "web" {
			componentTitle = component.Title
		}
	}
	if componentTitle == "" {
		t.Fatalf("the architecture read lists no component web: %#v", architecture)
	}
	issueTitled := func(ref string) namedMember {
		return namedMember{Ref: ref, Kind: "issue", Name: summary.Title}
	}
	blockMember := func(ref string) namedMember {
		t.Helper()
		read := recordRead[struct {
			Node struct {
				Text     string          `json:"text"`
				TextTree json.RawMessage `json:"text_tree"`
				Pin      *struct {
					Text     string          `json:"text"`
					TextTree json.RawMessage `json:"text_tree"`
				} `json:"pin"`
			} `json:"node"`
		}](t, handler, "/api/v1/references?"+url.Values{"to": {ref}}.Encode())
		words, tree := read.Node.Text, read.Node.TextTree
		if pin := read.Node.Pin; pin != nil {
			words, tree = pin.Text, pin.TextTree
		}
		if len(tree) == 0 {
			t.Fatalf("the read of %s carries no tree: %#v", ref, read)
		}
		return namedMember{Ref: ref, Kind: "block", Name: words, TextTree: tree}
	}
	askMember := func(ref, id string) namedMember {
		t.Helper()
		ask := recordRead[struct {
			Ask struct {
				Question     string          `json:"question"`
				QuestionTree json.RawMessage `json:"question_tree"`
			} `json:"ask"`
		}](t, handler, "/api/v1/asks/"+id).Ask
		return namedMember{Ref: ref, Kind: "ask", Name: ask.Question, TextTree: ask.QuestionTree}
	}
	commentMember := func(ref, id string) namedMember {
		t.Helper()
		return recordRead[struct {
			Comment labelPost `json:"comment"`
		}](t, handler, "/api/v1/comments/"+id).Comment.member(ref, "comment")
	}
	messageMember := func(ref, id string) namedMember {
		t.Helper()
		return recordRead[struct {
			Message labelPost `json:"message"`
		}](t, handler, owner+"/messages/"+id).Message.member(ref, "message")
	}
	gone := func(ref, kind string) namedMember {
		return namedMember{Ref: ref, Kind: kind, Gone: true}
	}
	itemRef := func(kind, id string) string { return issueRef + "/" + kind + "/" + id }
	deletedCommentMember := commentMember(itemRef("comment", deletedComment.ID), deletedComment.ID)
	deletedMessageMember := messageMember(itemRef("message", deletedMessage.ID), deletedMessage.ID)
	const nobody = "00000000-0000-4000-8000-000000000000"

	type row struct {
		name string
		want namedMember
	}
	rows := []row{
		{"an issue", issueTitled(issueRef)},
		// The spec's own member is the spec document's, named by its own name. A spec's label
		// titles it by its issue's title, which the dashboard names from the issue's member above.
		{"its spec", issueDocument("", true).member(specRef)},
	}
	for _, tab := range []string{"verification", "plan", "steps", "activity", "children", "artifacts", "collaborators"} {
		rows = append(rows, row{"the " + tab + " tab", issueTitled(issueRef + "/" + tab)})
	}
	rows = append(rows,
		row{"the conversation, as log", issueTitled(issueRef + "/log")},
		row{"the conversation, by its page's segment", issueTitled(issueRef + "/conversation")},
		row{"an issue's document", issueDocument(notes.Artifact.Slug, false).member(notesRef)},
		row{"an issue's document pinned to a version", issueDocument(notes.Artifact.Slug, false).member(notesRef + "@v1")},
		row{"an issue's document addressed by its current name", issueDocument(renamedNotes.Artifact.Slug, false).member(renamedNotesRef)},
		row{"an issue's document addressed by its current name, pinned to a version", issueDocument(renamedNotes.Artifact.Slug, false).member(renamedNotesRef + "@v1")},
		row{"a block of an issue's document addressed through its current name", gone(renamedNotesRef+"#b-"+text.EncodeBlockID(renamedNoteIDs["A renamed note."]), "block")},
		row{"an issue's image", issueDocument(image.Artifact.Slug, false).member(imageRef)},
		row{"an issue's image addressed by its current name", gone(issueRef+"/artifact/launch-poster", "artifact")},
		row{"a project document", guideSummary.member(guideRef)},
		row{"a project document pinned to a version", guideSummary.member(guideRef + "@v1")},
		row{"a project document addressed by its current name", renamedGuideSummary.member(renamedGuideRef)},
		row{"a project document addressed by its current name, pinned to a version", renamedGuideSummary.member(renamedGuideRef + "@v1")},
		row{"a block of a project document addressed through its current name", gone(renamedGuideRef+"#b-"+text.EncodeBlockID(renamedGuideIDs["A renamed guide paragraph."]), "block")},
		row{"an agent conversation's document", shotDocument.member(agentRef)},
		row{"an agent conversation's document addressed by its current name", gone("dispatch://agent/"+agentSession+"/artifact/agent-shot", "artifact")},
		row{"a component", namedMember{Ref: "dispatch://CORE/component/web", Kind: "component", Name: componentTitle}},
		row{"a block of a spec", blockMember(specBlock)},
		row{"a block of a spec pinned to a version", blockMember(pinnedSpecBlock)},
		row{"a block of an issue's document", blockMember(notesRef + "#b-" + text.EncodeBlockID(noteIDs["A note."]))},
		row{"a block of a project document", blockMember(guideRef + "#b-" + text.EncodeBlockID(guideIDs["A guide paragraph."]))},
		row{"a block of an ask", blockMember(itemRef("ask", askID) + "#b-b1")},
		row{"a block of a comment", blockMember(itemRef("comment", comment.ID) + "#b-b1")},
		row{"a block of a message", blockMember(itemRef("message", message.ID) + "#b-b1")},
		row{"an ask", askMember(itemRef("ask", askID), askID)},
		row{"a comment", commentMember(itemRef("comment", comment.ID), comment.ID)},
		row{"an edited comment", commentMember(itemRef("comment", editedComment.ID), editedComment.ID)},
		row{"a deleted comment", deletedCommentMember},
		row{"a block of a deleted comment", deletedCommentMember.blockOf(deletedCommentMember.Ref + "#b-b1")},
		row{"a message", messageMember(itemRef("message", message.ID), message.ID)},
		row{"an edited message", messageMember(itemRef("message", editedMessage.ID), editedMessage.ID)},
		row{"a deleted message", deletedMessageMember},
		row{"a block of a deleted message", deletedMessageMember.blockOf(deletedMessageMember.Ref + "#b-b1")},
		row{"an ask on a project document", askMember(guideRef+"/ask/"+guideAsk.ID, guideAsk.ID)},
		row{"a comment on a project document", commentMember(guideRef+"/comment/"+guideComment.ID, guideComment.ID)},
		row{"a missing issue", gone("dispatch://CORE-999", "issue")},
		row{"a missing issue document", gone(issueRef+"/artifact/absent-md", "artifact")},
		row{"a missing project document", gone("dispatch://CORE/artifact/absent-md", "artifact")},
		row{"a missing agent conversation's document", gone("dispatch://agent/"+agentSession+"/artifact/absent-png", "artifact")},
		row{"a missing component", gone("dispatch://CORE/component/absent", "component")},
		row{"a missing block", gone(specRef+"#b-absent", "block")},
		row{"a missing ask", gone(itemRef("ask", nobody), "ask")},
		row{"a missing comment", gone(itemRef("comment", nobody), "comment")},
		row{"a missing message", gone(itemRef("message", nobody), "message")},
	)
	if deletedCommentMember.DeletedAt == nil || deletedMessageMember.DeletedAt == nil {
		t.Fatalf("the deleted posts' reads carry no delete mark: %s, %s", shownMember(deletedCommentMember), shownMember(deletedMessageMember))
	}

	references := make([]string, len(rows))
	for index, row := range rows {
		references[index] = row.want.Ref
	}
	members := namedMembers(t, namesRead(t, handler, references, ""), references)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if got := members[index]; !sameMember(got, row.want) {
				t.Errorf("%s answered\n\t%s\nwant what its own read gives the label\n\t%s", row.want.Ref, shownMember(got), shownMember(row.want))
			}
		})
	}
}

// INFRA-6706, G5: under leading_blocks=true, an address the reference grammar cannot read - an
// external URL, a tab no reader names, a block of a message pinned to a revision, which a message
// records none of, and a project's path that names nothing - is answered as a gone member, its
// ref as written and no kind, and so is a party, which the grammar reads and the graph holds no
// node for, under its kind: one refusal would blank the name of every label of the batch, which
// the page gathers into this one read. Every other member is named. A request without the option
// is refused 400 INVALID_REFERENCE, naming the first such address, as it always was, and so is
// one whose option is anything but `true`.
func TestTheNamesReadAnswersAnAddressItCannotReadGoneUnderTheOption(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	issueRef := "dispatch://" + issue.Key
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message."}, "alice")
	unreadable := []string{
		"https://example.com/notes",
		issueRef + "/decisions",
		issueRef + "/message/" + message.ID + "#b-b1@v1",
		"dispatch://CORE/nothing",
	}
	want := []namedMember{{Ref: issueRef, Kind: "issue", Name: issue.Title}}
	for _, ref := range unreadable {
		want = append(want, namedMember{Ref: ref, Gone: true})
	}
	want = append(want,
		namedMember{Ref: "dispatch://person/alice@example.com", Kind: "person", Gone: true},
		namedMember{Ref: "dispatch://agent/" + agentSession, Kind: "session", Gone: true},
		namedMember{Ref: "dispatch://role/legion-worker", Kind: "role", Gone: true},
		namedMember{Ref: issueRef + "/plan", Kind: "issue", Name: issue.Title},
	)
	references := make([]string, len(want))
	for index, member := range want {
		references[index] = member.Ref
	}

	members := namedMembers(t, namesRead(t, handler, references, ""), references)
	for index, member := range members {
		if !sameMember(member, want[index]) {
			t.Errorf("under the option %s answered %s, want %s", references[index], shownMember(member), shownMember(want[index]))
		}
	}

	for _, option := range []string{"", "&leading_blocks=false"} {
		refused := listRead(t, handler, referenceTargetsOf(references...)+option, listReadOptions{trees: true})
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"INVALID_REFERENCE"`) ||
			!strings.Contains(refused.Body.String(), unreadable[0]) {
			t.Errorf("the read with %q answered status=%d body=%s, want 400 INVALID_REFERENCE naming %s",
				option, refused.Code, refused.Body.String(), unreadable[0])
		}
	}
	for _, ref := range append(unreadable, "dispatch://person/alice@example.com") {
		refused := referenceTargetsRequest(t, handler, []string{issueRef, ref}, "")
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"INVALID_REFERENCE"`) {
			t.Errorf("without the option %s answered status=%d body=%s, want 400 INVALID_REFERENCE", ref, refused.Code, refused.Body.String())
		}
	}
}

// INFRA-6706, G6: under leading_blocks=true a document's member carries its latest version, from
// which a label draws an image document's thumbnail, and the answer's tag hashes it. The names
// read of an image document, sent again with its tag, is answered 304 while nothing moved, and
// 200 with the new latest_version once the document has a new version, under a new tag: a label
// holding the old tag draws the new picture. Without the option no member carries either field,
// so the tag hashes what it always did, and the same read sent again with its tag after that
// version is answered 304, as it was before the option existed: the default answer names the
// document as it did.
func TestTheNamesReadTagMovesWithADocumentsLatestVersion(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	first := uploadImage(t, handler, issue.Key, "diagram.png", "first pixels")
	ref := "dispatch://" + issue.Key + "/artifact/" + first.Artifact.Slug
	references := []string{ref}

	plain := listRead(t, handler, referenceTargetsOf(ref), listReadOptions{trees: true})
	plainTag := listETagOf(t, plain, "the read without the option")
	for _, key := range []string{"artifact_kind", "latest_version"} {
		if strings.Contains(plain.Body.String(), `"`+key+`"`) {
			t.Errorf("without the option the member carries %s: %s", key, plain.Body.String())
		}
	}

	named := namesRead(t, handler, references, "")
	member := namedMembers(t, named, references)[0]
	if member.Gone || member.Name != first.Artifact.Name || member.ArtifactKind != "image" || member.LatestVersion == nil || *member.LatestVersion != 1 {
		t.Fatalf("under the option the image answered %s, want it named, an image at version 1", shownMember(member))
	}
	tag := listETagOf(t, named, "the names read")
	if unchanged := namesRead(t, handler, references, tag); unchanged.Code != http.StatusNotModified {
		t.Fatalf("the names read sent again with its tag answered status=%d body=%s, want 304", unchanged.Code, unchanged.Body.String())
	}

	second := uploadImage(t, handler, issue.Key, "diagram.png", "second pixels")
	if second.Version.Number != 2 || second.Artifact.ID != first.Artifact.ID {
		t.Fatalf("the second upload answered %#v version %d, want version 2 of the same image", second.Artifact, second.Version.Number)
	}
	moved := namesRead(t, handler, references, tag)
	if moved.Code != http.StatusOK || moved.Header().Get("ETag") == tag {
		t.Fatalf("after the new version the names read holding the old tag answered status=%d etag=%q (was %q), want the new answer under a new tag",
			moved.Code, moved.Header().Get("ETag"), tag)
	}
	if member := namedMembers(t, moved, references)[0]; member.LatestVersion == nil || *member.LatestVersion != 2 || member.ArtifactKind != "image" {
		t.Errorf("after the new version the image answered %s, want it at version 2", shownMember(member))
	}

	if again := listRead(t, handler, referenceTargetsOf(ref), listReadOptions{trees: true, etag: plainTag}); again.Code != http.StatusNotModified {
		t.Errorf("without the option the read sent again with its tag after the new version answered status=%d body=%s, want 304",
			again.Code, again.Body.String())
	}
}

// INFRA-6706: under leading_blocks=true, documents addressed by their current name rather than
// their slug are resolved in one batched statement for all unresolved issue and project document
// addresses, under the acting reader's visibility (a document reserved for its author is named
// for its author and gone for another reader), and without leading_blocks=true nothing changes
// (they stay gone).
func TestTheNamesReadResolvesDocumentsByNameInOneBatchAndForTheReader(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _ := newTestServer(t, testServerOptions{
		store:    traced,
		identity: headerIdentity(database),
		settle:   time.Hour,
	})
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "Spec body.\n")
	owner := "/api/v1/issues/" + issue.Key

	rename := func(id, name string) {
		t.Helper()
		if res := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/artifacts/"+id, map[string]any{"name": name}, "alice"); res.Code != http.StatusOK {
			t.Fatalf("rename %s to %q: status=%d body=%s", id, name, res.Code, res.Body.String())
		}
	}
	issueDoc1 := uploadDocument(t, handler, owner, "alpha.md", "Alpha.\n")
	rename(issueDoc1.Artifact.ID, "alpha-current")
	issueDoc2 := uploadDocument(t, handler, owner, "beta.md", "Beta.\n")
	rename(issueDoc2.Artifact.ID, "beta-current")
	projectDoc1 := createProjectDocument(t, handler, "CORE", "gamma.md", "Gamma.\n")
	rename(projectDoc1.ID, "gamma-current")
	projectDoc2 := createProjectDocument(t, handler, "CORE", "delta.md", "Delta.\n")
	rename(projectDoc2.ID, "delta-current")

	refIssue1 := "dispatch://" + issue.Key + "/artifact/alpha-current"
	refIssue2 := "dispatch://" + issue.Key + "/artifact/beta-current"
	refProj1 := "dispatch://CORE/artifact/gamma-current"
	refProj2 := "dispatch://CORE/artifact/delta-current"
	allFour := []string{refIssue1, refIssue2, refProj1, refProj2}

	// Without leading_blocks=true, documents addressed by current name stay gone.
	withoutOption := namedMembers(t, listRead(t, handler, referenceTargetsOf(allFour...), listReadOptions{trees: true}), allFour)
	for _, member := range withoutOption {
		if !member.Gone || member.Name != "" || member.ArtifactKind != "" || member.LatestVersion != nil {
			t.Errorf("without leading_blocks=true %s answered %s, want gone", member.Ref, shownMember(member))
		}
	}

	// Batching: resolving one unresolved document by name and resolving four across both issues
	// and projects cost the same number of statements (+1 over an already-resolved slug read).
	countedNames := func(refs []string, login string) (*httptest.ResponseRecorder, []string) {
		t.Helper()
		counter.take()
		req := httptest.NewRequest(http.MethodGet, referenceTargetsOf(refs...)+"&leading_blocks=true", nil)
		req.Header.Set("X-Dispatch-User", login)
		req.Header.Set("Dispatch-Trees", "1")
		req = req.WithContext(context.WithValue(req.Context(), countedRead{}, true))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec, counter.take()
	}
	bySlugRec, bySlugTrips := countedNames([]string{"dispatch://" + issue.Key + "/artifact/" + issueDoc1.Artifact.Slug}, "alice")
	if bySlugRec.Code != http.StatusOK {
		t.Fatalf("by-slug names read: status=%d body=%s", bySlugRec.Code, bySlugRec.Body.String())
	}
	oneRec, oneTrips := countedNames([]string{refIssue1}, "alice")
	if oneRec.Code != http.StatusOK {
		t.Fatalf("one by-name read: status=%d body=%s", oneRec.Code, oneRec.Body.String())
	}
	fourRec, fourTrips := countedNames(allFour, "alice")
	fourMembers := namedMembers(t, fourRec, allFour)
	wantNames := []string{"alpha-current", "beta-current", "gamma-current", "delta-current"}
	for index, member := range fourMembers {
		if member.Gone || member.Name != wantNames[index] || member.ArtifactKind != "doc" || member.LatestVersion == nil || *member.LatestVersion != 1 {
			t.Errorf("by-name member %s answered %s, want name %q doc v1", member.Ref, shownMember(member), wantNames[index])
		}
	}
	if len(oneTrips) != len(bySlugTrips)+1 || len(fourTrips) != len(oneTrips) {
		t.Errorf("by-name round trips: slug=%d one=%d four=%d, want one == slug+1 and four == one",
			len(bySlugTrips), len(oneTrips), len(fourTrips))
	}

	// Visibility: documents reserved for their author are named for alice and gone for bob.
	author := model.Actor{Kind: "user", ID: "alice"}
	visibility, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(author))
	if err != nil {
		t.Fatalf("reserve the documents for their author: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin private artifact write: %v", err)
	}
	defer tx.Rollback(ctx)
	madeAt := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	if err := graphstore.Write(ctx, tx, []graphstore.Node{
		{Kind: "artifact", ID: issue.Key + "/" + issueDoc1.Artifact.Slug, Supertag: "artifact", Visibility: visibility, State: graphstore.StateLive, MadeAt: madeAt, MadeBy: author, SourceEvent: graphstore.NoEvent},
		{Kind: "artifact", ID: "CORE/" + projectDoc1.Slug, Supertag: "artifact", Visibility: visibility, State: graphstore.StateLive, MadeAt: madeAt, MadeBy: author, SourceEvent: graphstore.NoEvent},
	}, nil); err != nil {
		t.Fatalf("write private artifact nodes: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit private artifact nodes: %v", err)
	}
	privateRefs := []string{refIssue1, refProj1}
	for _, member := range namedMembers(t, func() *httptest.ResponseRecorder { rec, _ := countedNames(privateRefs, "alice"); return rec }(), privateRefs) {
		if member.Gone {
			t.Errorf("for its author alice, %s answered %s, want named", member.Ref, shownMember(member))
		}
	}
	for _, member := range namedMembers(t, func() *httptest.ResponseRecorder { rec, _ := countedNames(privateRefs, "bob"); return rec }(), privateRefs) {
		if !member.Gone || member.Name != "" || member.ArtifactKind != "" || member.LatestVersion != nil {
			t.Errorf("for another reader bob, %s answered %s, want gone", member.Ref, shownMember(member))
		}
	}
}
