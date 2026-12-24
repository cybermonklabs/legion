package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestMeasureReferencesAccessShapesAtMain is the planner's measurement of INFRA-9882 at main: what the
// whole references read and the backlinks read answer alice (owner of the private project PRIV),
// bob (a full member who may not read PRIV) and carol (a restricted member of ACME and MOV) for each
// shape of INFRA-7284's map. It asserts nothing about the answers; it logs them.
func TestMeasureReferencesAccessShapesAtMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	for _, project := range []string{"ACME", "PRIV", "MOV"} {
		createReferenceAPIProject(t, handler, project)
	}
	issue := func(body map[string]any) string {
		body["force"] = true
		if body["title"] == nil {
			body["title"] = "Measured"
		}
		return createdIssue(t, fmt.Sprintf("file %v", body), dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")).Key
	}
	priv1 := issue(map[string]any{"project": "PRIV", "title": "PRIV parent of the issue read"})
	priv2 := issue(map[string]any{"project": "PRIV", "title": "PRIV parent of a citing issue"})
	priv3 := issue(map[string]any{"project": "PRIV", "title": "PRIV issue the issue read links to"})
	priv4 := issue(map[string]any{"project": "PRIV", "title": "PRIV issue whose comment cites the issue read"})
	priv5 := issue(map[string]any{"project": "PRIV", "title": "PRIV parent of an issue the issue read's comment cites"})
	acme1 := issue(map[string]any{"project": "ACME", "title": "The issue read", "parent": priv1, "blocked_by": []string{priv3}})
	acme2 := issue(map[string]any{"project": "ACME", "title": "A citing issue", "parent": priv2, "blocked_by": []string{acme1}})
	acme3 := issue(map[string]any{"project": "ACME", "title": "An issue the issue read's comment cites", "parent": priv5})
	ownComment := createReferenceAPIComment(t, handler, acme1, "Cites dispatch://"+priv3+" and dispatch://"+acme3+".")
	privComment := createReferenceAPIComment(t, handler, priv4, "Cites dispatch://"+acme1+".")
	privDoc := uploadIssueDocument(t, handler, priv4, "private-notes.md", "# Private notes\n\nThese cite dispatch://"+acme1+".\n")

	mov1 := issue(map[string]any{"project": "MOV", "title": "List A"})
	mov2 := issue(map[string]any{"project": "MOV", "title": "List B"})
	mov3 := issue(map[string]any{"project": "MOV", "title": "Where the documents move"})
	movedA := uploadIssueDocument(t, handler, mov1, "moved-a.md", "# Moved A\n\nThis cites dispatch://"+mov1+".\n")
	secret := uploadIssueDocument(t, handler, priv1, "secret.md", "# Secret\n\nThis cites dispatch://"+mov1+".\n")
	movedB := uploadIssueDocument(t, handler, mov2, "moved-b.md", "# Moved B\n\nThis cites dispatch://"+mov2+".\n")
	beside := uploadIssueDocument(t, handler, mov2, "beside-b.md", "# Beside B\n\nThis cites dispatch://"+mov2+".\n")
	if err := deps.Docs.Quiesce(ctx); err != nil {
		t.Fatalf("quiesce documents: %v", err)
	}
	citingBlock := func(artifact, target string) string {
		var node string
		if err := database.Pool.QueryRow(ctx, `select from_node from block_refs where artifact_id = $1::uuid and to_kind = 'issue' and to_id = $2 limit 1`,
			artifact, target).Scan(&node); err != nil {
			t.Fatalf("read the block of %s that cites %s: %v", artifact, target, err)
		}
		return node
	}
	movedABlock, secretBlock := citingBlock(movedA.ID, mov1), citingBlock(secret.ID, mov1)
	movedBBlock, besideBlock := citingBlock(movedB.ID, mov2), citingBlock(beside.ID, mov2)
	privDocBlock := citingBlock(privDoc.ID, acme1)
	for _, moved := range []string{movedA.ID, movedB.ID} {
		seedExec(t, database, "move a document to "+mov3, `update artifacts set issue_key = $2 where id = $1::uuid`, moved, mov3)
	}
	reserveForItsAuthor(t, database, refs.BlockNodeKind, besideBlock)

	const session = "session-measure-0001"
	var file string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'notes-md', 'notes.md', 'doc', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text`, session).Scan(&file); err != nil {
		t.Fatalf("store the conversation's file: %v", err)
	}
	const fileComment = "00000000-0000-4000-8000-000000009882"
	seedExec(t, database, "a comment on the conversation's file", `
		insert into comments (id, artifact_id, author, body) values ($1, $2::uuid, jsonb_build_object('kind', 'session', 'id', $3::text), $4)`,
		fileComment, file, session, "Cites dispatch://"+acme1+".")
	fileCommentBlock := "comment/" + fileComment + "#b0"
	seedExec(t, database, "the comment's block", `
		insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
		values ($1::uuid, 'b0', $2, 0, 'paragraph', 'sha', 'Cites the issue read.', 1, now())`, fileComment, fileCommentBlock)
	seedExec(t, database, "the block's link", `
		insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind) values ($1::uuid, 'b0', $2, 'issue', $3, 'mentions')`,
		fileComment, fileCommentBlock, acme1)
	seedExec(t, database, "the comment's own link", `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', $2)`, fileComment, acme1)
	seedExec(t, database, "place the session in PRIV", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, session)
	seedExec(t, database, "tie the session to alice", `insert into session_owners (session_id, login) values ($1, 'alice')`, session)
	seedExec(t, database, "mark the session pairs filled", `insert into session_projects_filled default values`)

	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "make PRIV private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, "PRIV", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "PRIV", model.ProjectPrivate, by)
		return err
	})
	seedMember(t, database, deps, "carol@example.com", "restricted", "ACME")
	seedMember(t, database, deps, "carol@example.com", "restricted", "MOV")

	watched := map[string]string{
		priv1: "PRIV-1(parent of read)", priv2: "PRIV-2(parent of citing)", priv3: "PRIV-3(linked to)", priv4: "PRIV-4(holds citing comment)",
		priv5: "PRIV-5(parent of cited ACME-3)", privComment.ID: "PRIV comment", privDoc.ID: "PRIV doc", privDocBlock: "PRIV doc block",
		fileComment: "conversation comment", fileCommentBlock: "conversation comment block", file: "conversation file",
		secretBlock: "PRIV secret block", besideBlock: "alice-reserved block", movedABlock: "moved A block", movedBBlock: "moved B block",
		ownComment.ID: "ACME-1 own comment",
	}
	t.Logf("seed: acme1=%s acme2=%s acme3=%s mov1=%s mov2=%s mov3=%s", acme1, acme2, acme3, mov1, mov2, mov3)
	reads := []string{
		"/api/v1/references?to=" + url.QueryEscape("dispatch://"+acme1),
		"/api/v2/references?to=" + url.QueryEscape("dispatch://"+acme1),
		"/api/v1/references?from=" + url.QueryEscape("dispatch://"+acme1),
		"/api/v2/references?from=" + url.QueryEscape("dispatch://"+acme1),
		"/api/v1/references?to=" + url.QueryEscape("dispatch://"+priv1),
		"/api/v1/references?to=" + url.QueryEscape("dispatch://"+priv4+"/comment/"+privComment.ID),
		"/api/v1/references?to=" + url.QueryEscape("dispatch://"+acme2),
		"/api/v1/references?to=" + url.QueryEscape("dispatch://"+mov1),
		"/api/v2/references?to=" + url.QueryEscape("dispatch://"+mov1),
		"/api/v1/references?to=" + url.QueryEscape("dispatch://"+mov2),
		"/api/v1/issues/" + acme1 + "/references",
		"/api/v2/issues/" + acme1 + "/references?relation=links",
		"/api/v2/issues/" + acme1 + "/references?relation=linked_from",
		"/api/v1/issues/" + acme2 + "/references",
		"/api/v1/issues/" + mov1 + "/references",
		"/api/v1/issues/" + mov2 + "/references",
	}
	for _, path := range reads {
		for _, login := range []string{"alice", "bob", "carol@example.com"} {
			response := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
			t.Logf("READ %s as %s: %d %s", path, login, response.Code, measureSummary(response.Body.Bytes(), watched))
		}
	}
}

// measureSummary is every graph node an answer names (each object with a string kind and id, and
// a project, a ref or a parent beside them), with its project, its parent and its issue key; the
// answer's total where it has one; and each watched id the answer's text holds anywhere.
func measureSummary(body []byte, watched map[string]string) string {
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return fmt.Sprintf("(not JSON) %.300s", body)
	}
	var nodes []string
	var walk func(value any)
	walk = func(value any) {
		switch typed := value.(type) {
		case map[string]any:
			kind, kindOK := typed["kind"].(string)
			id, idOK := typed["id"].(string)
			_, hasProject := typed["project"]
			_, hasRef := typed["ref"]
			if kindOK && idOK && (hasProject || hasRef) {
				line := kind + ":" + id
				if project, ok := typed["project"].(string); ok {
					line += "[" + project + "]"
				}
				if parent, ok := typed["parent"].(map[string]any); ok {
					line += fmt.Sprintf(" parent=%v:%v", parent["kind"], parent["id"])
				}
				if key, ok := typed["issue_key"].(string); ok {
					line += " issue=" + key
				}
				nodes = append(nodes, line)
			}
			keys := make([]string, 0, len(typed))
			for key := range typed {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				walk(typed[key])
			}
		case []any:
			for _, item := range typed {
				walk(item)
			}
		}
	}
	walk(decoded)
	sort.Strings(nodes)
	var found []string
	text := string(body)
	for id, name := range watched {
		if strings.Contains(text, id) {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	total := ""
	if object, ok := decoded.(map[string]any); ok {
		if value, held := object["total"]; held {
			total = fmt.Sprintf(" total=%v", value)
		}
		if code, held := object["code"]; held {
			total += fmt.Sprintf(" code=%v", code)
		}
	}
	return fmt.Sprintf("%s\n    nodes: %s\n    watched: %s", total, strings.Join(nodes, "; "), strings.Join(found, ", "))
}
