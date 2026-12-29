package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestTheReferenceReadsTreatADirectPostAsADirectMessage: a reference read of a direct post answers
// it only to its conversation: at /api/v1/references and /api/v2/references, its node to S and to
// a person, and 404 to T and to a credential that names no session; a block of it 404 to everyone;
// and GET /api/v1/reference-targets names it gone to everyone. A carried post to a role that no
// session owns is read by the person scope alone: 200 to a person, 404 to an open viewer and to a
// session, the role's holder among them. A reference read that kept a direct post's node by its
// stored visibility alone answers it to T and to the open viewer.
func TestTheReferenceReadsTreatADirectPostAsADirectMessage(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.post(t, "v1", directSession, directText("A direct post the references read"))
	ownerless := rig.ownerlessRolePost(t, directText("A carried role post the references read"))
	var block string
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select block_id from comment_blocks where comment_id = $1 order by block_id limit 1`, post).Scan(&block); err != nil {
		t.Fatalf("read a block of the direct post %s: %v", post, err)
	}
	reference := func(id string) string { return "dispatch://" + rig.issue + "/comment/" + id }
	readers := []struct {
		name string
		read func(path string) *httptest.ResponseRecorder
	}{
		{"S", func(path string) *httptest.ResponseRecorder {
			return rig.asSession(t, rig.sessionToken(directSession, true), http.MethodGet, path, nil)
		}},
		{"a person", func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		}},
		{"T", func(path string) *httptest.ResponseRecorder {
			return rig.asSession(t, rig.sessionToken(strangerSession, true), http.MethodGet, path, nil)
		}},
		{"an open viewer", func(path string) *httptest.ResponseRecorder {
			return bearerRequest(t, rig.handler, http.MethodGet, path, nil)
		}},
	}
	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct {
			what   string
			ref    string
			admits []string
		}{
			{"the direct post", reference(post), []string{"S", "a person"}},
			{"a block of the direct post", reference(post) + "#b-" + block, nil},
			{"the carried role post no session owns", reference(ownerless), []string{"a person"}},
		} {
			path := "/api/" + version + "/references?" + url.Values{"to": {row.ref}}.Encode()
			for _, reader := range readers {
				response := reader.read(path)
				admitted := slices.Contains(row.admits, reader.name)
				switch {
				case admitted && response.Code != http.StatusOK:
					t.Errorf("%s: %s read by %s: status=%d body=%s, want 200", version, row.what, reader.name, response.Code, response.Body.String())
				case !admitted && response.Code != http.StatusNotFound:
					t.Errorf("%s: %s read by %s: status=%d body=%s, want 404", version, row.what, reader.name, response.Code, response.Body.String())
				}
			}
		}
	}
	for _, reader := range readers {
		response := reader.read("/api/v1/reference-targets?" + url.Values{"ref": {reference(post)}}.Encode())
		if response.Code != http.StatusOK {
			t.Fatalf("reference-targets read by %s: status=%d body=%s", reader.name, response.Code, response.Body.String())
		}
		var answer struct {
			Targets []struct {
				Gone bool   `json:"gone"`
				Name string `json:"name"`
			} `json:"targets"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode reference-targets: %v", err)
		}
		if len(answer.Targets) != 1 || !answer.Targets[0].Gone || strings.TrimSpace(answer.Targets[0].Name) != "" {
			t.Errorf("reference-targets read by %s names the direct post %+v, want it gone", reader.name, answer.Targets)
		}
	}
}

// TestBlockTextsLeavesOutADirectPostsBlock: the batched read of block texts holds no text of a
// direct post's block, even for a person, and holds the text of an issue comment's.
func TestBlockTextsLeavesOutADirectPostsBlock(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	ctx := context.Background()
	text := func(comment string) (string, bool) {
		t.Helper()
		var node string
		if err := rig.database.Pool.QueryRow(ctx,
			`select node_id from comment_blocks where comment_id = $1 order by block_id limit 1`, comment).Scan(&node); err != nil {
			t.Fatalf("read the node of a block of comment %s: %v", comment, err)
		}
		target := refs.Target{Kind: refs.ItemComment.BlockKind(), ID: node}
		texts, _, err := refs.BlockTexts(ctx, rig.database.Pool, model.Actor{Kind: "user", ID: "alice"}, []refs.Target{target})
		if err != nil {
			t.Fatalf("read the text of block %s: %v", node, err)
		}
		read, held := texts[target]
		return read, held
	}
	if read, held := text(rig.post(t, "v1", directSession, directText("A direct post in blocks"))); held {
		t.Errorf("the direct post's block reads %q, want no text", read)
	}
	onIssue := directText("An issue's comment in blocks")
	comment := postID(t, rig.answeredComment(t, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": onIssue}))
	if read, held := text(comment); !held || read != onIssue {
		t.Errorf("the issue comment's block reads %q (held %t), want %q", read, held, onIssue)
	}
}

// TestEveryReleaseOneCommentWriteStoresExactlyOneOwner: every comment a writer of release 1
// stores (postWriters, each driven once on the capture's rig) names exactly one of its issue, its
// document and its session (comments.issue_key, artifact_id and direct_session_id), so only a
// carried post to a role, which the bridge writes, has none. A writer that stored a
// direct post or a reply with no owner, or with two, fails its row.
func TestEveryReleaseOneCommentWriteStoresExactlyOneOwner(t *testing.T) {
	t.Parallel()
	rig := newReleaseOneRig(t)
	rig.startRelay(t)
	stored := func(t *testing.T) map[string]bool {
		t.Helper()
		var ids []string
		if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce(array_agg(id::text), '{}') from comments`).Scan(&ids); err != nil {
			t.Fatalf("read the stored comments: %v", err)
		}
		held := make(map[string]bool, len(ids))
		for _, id := range ids {
			held[id] = true
		}
		return held
	}
	for _, writer := range postWriters {
		t.Run(writer.name(), func(t *testing.T) {
			before := stored(t)
			writer.drive(t, rig)
			var added []string
			for id := range stored(t) {
				if !before[id] {
					added = append(added, id)
				}
			}
			rows, err := rig.database.Pool.Query(context.Background(), `
				select id::text, num_nonnulls(issue_key, artifact_id, direct_session_id),
				       concat_ws(' ', 'issue', issue_key, 'document', artifact_id::text, 'session', direct_session_id, 'carried', carried_role)
				from comments where id = any($1::uuid[]) order by id`, added)
			if err != nil {
				t.Fatalf("read the owners of the comments %s stored: %v", writer.name(), err)
			}
			defer rows.Close()
			for rows.Next() {
				var id, owners string
				var count int
				if err := rows.Scan(&id, &count, &owners); err != nil {
					t.Fatalf("read an owner: %v", err)
				}
				if count != 1 {
					t.Errorf("%s stored comment %s with %d owners (%s), want exactly one", writer.name(), id, count, owners)
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read the owners of the comments %s stored: %v", writer.name(), err)
			}
		})
	}
}
