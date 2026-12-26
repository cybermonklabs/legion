package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAColdCommentPageBoundsAncestryThroughManyDocumentlessAsks(t *testing.T) {
	t.Parallel()
	_, handler, database, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "CHECKPOINT", "A documentless ask at every ancestry step", "A spec that is not selected.\n")
	notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "ending-notes.md", "The terminal document.\n").Artifact
	nearer := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "nearer-notes.md", "The nearer document.\n").Artifact
	execNamed(t, database.Pool, "leave the issue without a spec", `update artifacts set is_primary = false where issue_key = $1`, issue.Key)
	root := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "The root resolves against the terminal notes.", "anchor": map[string]any{"artifact": notes.ID, "quote": "terminal document"},
	}, "alice")
	const depth = 32
	parent := root.ID
	asks := make([]string, depth)
	for index := range depth {
		asks[index] = uuid.NewString()
		execNamed(t, database.Pool, "write a documentless ask", `insert into asks (id, issue_key, author, question)
			values ($1, $2, '{"kind":"user","id":"alice"}', 'Which document?')`, asks[index], issue.Key)
		id := uuid.NewString()
		execNamed(t, database.Pool, "write a reply through one more documentless ask", `insert into comments (id, issue_key, author, body, reply_to, ask_id, created_at)
			values ($1, $2, '{"kind":"user","id":"alice"}', 'A checkpoint reply.', $3, $4, $5)`, id, issue.Key, parent, asks[index], time.Now().Add(time.Duration(index+1)*time.Minute))
		parent = id
	}
	rig := newRecordedRig(t, database, testServerOptions{}, nil)
	for _, step := range []struct {
		name   string
		change func()
		want   string
	}{
		{name: "every ask is documentless", want: notes.ID},
		{"a nearer ask gains a document", func() {
			execNamed(t, database.Pool, "give the nearest ask a document", `update asks set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, asks[len(asks)-1], nearer.ID)
		}, nearer.ID},
		{"a still-nearer ask loses its document", func() {
			execNamed(t, database.Pool, "remove the nearest ask's document", `update asks set anchor = null where id = $1`, asks[len(asks)-1])
		}, notes.ID},
	} {
		if step.change != nil {
			step.change()
		}
		target := fmt.Sprintf("/api/v2/issues/%s/comments?limit=1&offset=%d", issue.Key, depth)
		response, reads := rig.read(t, target, "alice")
		wantStatus(t, step.name, response, http.StatusOK)
		page := decodeBody[struct {
			Items []struct {
				ID               string  `json:"id"`
				QuestionDocument *string `json:"question_document"`
			} `json:"items"`
		}](t, response)
		if len(page.Items) != 1 || page.Items[0].ID != parent || page.Items[0].QuestionDocument == nil || *page.Items[0].QuestionDocument != step.want {
			t.Fatalf("%s: page %+v, want the leaf %s scoped against %s", step.name, page.Items, parent, step.want)
		}
		reads.log(t, step.name)
		for index, plan := range reads.plans() {
			if got := plan.reads.scans("asks"); got != 0 {
				t.Errorf("%s: the page with no ask-block quote made %d ask scans/probes on its %s, want none, including unsuccessful and index-only ancestry probes", step.name, got, plan.name)
			}
			if got := plan.reads.scans(commentsTable); got > 3 {
				t.Errorf("%s: the one-row page made %d comment scans/probes on its %s, want only the count, ID selection and selected-row lookup, without recursive source probes", step.name, got, plan.name)
			}
			commentStatements := 0
			for _, statement := range reads.statements {
				measured := statement.custom
				if index == 1 {
					measured = statement.generic
				}
				if measured[commentsTable] != nil {
					commentStatements++
				}
			}
			if commentStatements != 1 {
				t.Errorf("%s: %d statements read comments on the %s, want only the initial page selection, with no ancestry reread", step.name, commentStatements, plan.name)
			}
		}
		requireCommentHydrationBudget(t, reads, step.name, 1, 0, 0, 0, true)
		requireLiveCommentScopeWalkFailsBudget(t, rig, issueOwner(issue.Key), depth, 1)
		requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), step.name)
	}
}
