package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// paragraphTree is the display tree of a block whose text is one paragraph of words, as JSON
// decodes it.
func paragraphTree(words string) map[string]any {
	return map[string]any{"type": "doc", "content": []any{
		map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": words}}},
	}}
}

// seedWebComponent seeds the component CORE/web, titled "Web client", in database, with the
// architecture source and snapshot it stands in.
func seedWebComponent(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ('CORE', 1, 'acme/core', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (901, 'CORE', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			values ('CORE', 'web', 'Web client', '', null, 901, 1)`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed the component: %v\n%s", err, statement)
		}
	}
}

// INFRA-6706 R3 (G2): a request without the names read's option is answered on the same data as
// before the option existed, on /api/v1 and on /api/v2, with trees and without. One set names an
// issue, its spec, an issue's document, a project document, an agent conversation's document, a
// component, a block, a block pinned to a version since changed, a block a later version deleted,
// an ask, an ask nothing answers to, a comment, an edited comment and a message. Each member is
// its literal value, every key of it: its ref, kind, name and gone, the edit's mark on the edited
// comment, and for a caller given trees a block's tree, the pinned block's being its current
// text's; no member naming an ask, a comment, a message or a document carries a text_tree, an
// artifact_kind or a latest_version. Each answer sent again with its ETag is answered 304.
//
// It uses only helpers the package held before INFRA-6706, so it runs unchanged on the base,
// where it passes as it does here.
func TestReferenceTargetsAnswerARequestWithoutTheOptionAsTheBaseDoes(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour, files: filestest.NewMemory()})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "First paragraph.\n\nA pinned paragraph, as first written.\n\nA paragraph to delete.\n")
	issueRef, owner := "dispatch://"+issue.Key, "/api/v1/issues/"+issue.Key
	specRef := issueRef + "/spec"
	ids := blockIDsByText(t, handler, issue.PrimaryArtifactID)
	for _, words := range []string{"First paragraph.", "A pinned paragraph, as first written.", "A paragraph to delete."} {
		if ids[words] == "" {
			t.Fatalf("the spec's blocks are %v, want %q among them", ids, words)
		}
	}
	block := specRef + "#b-" + text.EncodeBlockID(ids["First paragraph."])
	pinned := specRef + "#b-" + text.EncodeBlockID(ids["A pinned paragraph, as first written."]) + "@v1"
	deleted := specRef + "#b-" + text.EncodeBlockID(ids["A paragraph to delete."])
	editSpec(t, handler, issue.Key, []map[string]any{
		{"op": "replace", "find": "as first written", "with": "as rewritten"},
		{"op": "delete", "find": "A paragraph to delete."},
	})
	notes := uploadDocument(t, handler, owner, "notes.md", "A note.\n")
	guide := createProjectDocument(t, handler, "CORE", "Guide", "A guide paragraph.\n")
	shot := decodeBody[uploadedArtifact](t, created(t, "upload to the agent's conversation", multipartRequest(t, handler,
		"/api/v1/agents/"+agentSession+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", pngBytes("shot pixels"), "alice")))
	seedWebComponent(t, database)
	askID := createIssueAsk(t, handler, issue.Key, "Ship it on Friday?")
	comment := createReferenceAPIComment(t, handler, issue.Key, "A comment's words.")
	edited := createReferenceAPIComment(t, handler, issue.Key, "A comment as first written.")
	editedAt := editThreadComment(t, handler, edited.ID, "A comment, corrected.", "alice")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message's words."}, "alice")

	named := func(ref, kind, name string) map[string]any {
		return map[string]any{"ref": ref, "kind": kind, "name": name, "gone": false}
	}
	gone := func(ref, kind string) map[string]any {
		return map[string]any{"ref": ref, "kind": kind, "name": "", "gone": true}
	}
	editedMember := named(issueRef+"/comment/"+edited.ID, "comment", "A comment, corrected.")
	editedMember["edited_at"] = editedAt.UTC().Format(time.RFC3339Nano)
	want := []map[string]any{
		named(issueRef, "issue", "Block index"),
		named(specRef, "artifact", "spec.md"),
		named(issueRef+"/artifact/"+notes.Artifact.Slug, "artifact", "notes.md"),
		named("dispatch://CORE/artifact/"+guide.Slug, "artifact", "Guide"),
		named("dispatch://agent/"+agentSession+"/artifact/"+shot.Artifact.Slug, "artifact", "shot.png"),
		named("dispatch://CORE/component/web", "component", "Web client"),
		named(block, "block", "First paragraph."),
		named(pinned, "block", "A pinned paragraph, as rewritten."),
		gone(deleted, "block"),
		named(issueRef+"/ask/"+askID, "ask", "Ship it on Friday?"),
		gone(issueRef+"/ask/00000000-0000-4000-8000-000000000000", "ask"),
		named(issueRef+"/comment/"+comment.ID, "comment", "A comment's words."),
		editedMember,
		named(issueRef+"/message/"+message.ID, "message", "A message's words."),
	}
	trees := map[string]map[string]any{block: paragraphTree("First paragraph."), pinned: paragraphTree("A pinned paragraph, as rewritten.")}
	references := make([]string, len(want))
	for index, member := range want {
		references[index] = member["ref"].(string)
	}

	for _, read := range []struct {
		name, target, list string
	}{
		{"v1", referenceTargetsOf(references...), "targets"},
		{"v2", "/api/v2/reference-targets?" + url.Values{"ref": references}.Encode(), "items"},
	} {
		for _, withTrees := range []bool{false, true} {
			what := read.name + " without trees"
			if withTrees {
				what = read.name + " with trees"
			}
			response := listRead(t, handler, read.target, listReadOptions{trees: withTrees})
			etag := listETagOf(t, response, what)
			var body map[string]json.RawMessage
			var members []map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || json.Unmarshal(body[read.list], &members) != nil {
				t.Fatalf("%s: decode %s as a list under %q: %v", what, response.Body.String(), read.list, err)
			}
			if len(members) != len(want) {
				t.Fatalf("%s answered %d members, want %d: %s", what, len(members), len(want), response.Body.String())
			}
			for index, member := range members {
				expected := maps.Clone(want[index])
				if tree, ofBlock := trees[references[index]]; ofBlock && withTrees {
					expected["text_tree"] = tree
				}
				if !sameDefaultMember(member, expected) {
					shown, _ := json.Marshal(member)
					wanted, _ := json.Marshal(expected)
					t.Errorf("%s: %s answered\n\t%s\nwant\n\t%s", what, references[index], shown, wanted)
				}
			}
			if again := listRead(t, handler, read.target, listReadOptions{trees: withTrees, etag: etag}); again.Code != http.StatusNotModified {
				t.Errorf("%s sent again with its ETag answered status=%d body=%s, want 304", what, again.Code, again.Body.String())
			}
		}
	}
}

// sameDefaultMember is whether got, a member as JSON decodes it, holds exactly want's keys with
// want's values, a time compared by the instant it names.
func sameDefaultMember(got, want map[string]any) bool {
	keys := func(member map[string]any) []string {
		return slices.Sorted(maps.Keys(member))
	}
	if !slices.Equal(keys(got), keys(want)) {
		return false
	}
	for key, value := range want {
		if key == "edited_at" {
			gotAt, gotErr := time.Parse(time.RFC3339Nano, got[key].(string))
			wantAt, wantErr := time.Parse(time.RFC3339Nano, value.(string))
			if gotErr != nil || wantErr != nil || !gotAt.Equal(wantAt) {
				return false
			}
			continue
		}
		if !reflect.DeepEqual(roundTrip(got[key]), roundTrip(value)) {
			return false
		}
	}
	return true
}

// roundTrip is value as JSON decodes its encoding, so a literal and a decoded value compare alike.
func roundTrip(value any) any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return value
	}
	var decoded any
	if json.Unmarshal(encoded, &decoded) != nil {
		return value
	}
	return decoded
}
