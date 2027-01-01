package daemon

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

func TestTheDaemonReadsALongListWholeAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	const pastOnePage = 204
	ctx := context.Background()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	conn, err := pgx.Connect(ctx, d.database)
	if err != nil {
		t.Fatalf("seed: connect to the scratch Dispatch's database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := dispatch.New(d.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.token, transport))

	issue := createScratchDispatchIssue(t, d.base)
	if _, err := client.UploadArtifact(ctx, issue, "notes.md", "The first draft.\n", "legion-whole-lists-notes"); err != nil {
		t.Fatalf("seed: upload notes.md onto %s: %v", issue, err)
	}
	before, err := client.Artifacts(ctx, issue)
	if err != nil {
		t.Fatalf("seed: read the documents of %s: %v", issue, err)
	}
	notes := ""
	for _, document := range before {
		if document.Slug == "notes-md" {
			notes = document.ID
		}
	}
	if notes == "" {
		t.Fatalf("seed: the documents of %s = %+v; want notes.md among them", issue, before)
	}
	review := func(version int, state string) {
		t.Helper()
		dispatchCall(t, d.base, http.MethodPost, "/api/v2/artifacts/"+notes+"/reviews",
			map[string]any{"version": version, "state": state, "reason": "Round 0"}, nil)
	}
	review(1, "approved")
	var first struct {
		Token string `json:"token"`
	}
	dispatchCall(t, d.base, http.MethodGet, "/api/v1/artifacts/"+notes+"/text", nil, &first)
	dispatchCall(t, d.base, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": "notes.md", "content": "The second draft.\n", "precondition": map[string]string{"document": first.Token},
	}, nil)
	review(2, "changes_requested")

	seed := func(what, statement string, args ...any) {
		t.Helper()
		if tag, err := conn.Exec(ctx, statement, args...); err != nil || tag.RowsAffected() != pastOnePage {
			t.Fatalf("seed: %s = %d rows, %v; want %d", what, tag.RowsAffected(), err, pastOnePage)
		}
	}
	seed("the later reviews of notes.md", `
		insert into artifact_reviews (artifact_id, version, state, actor, reason, created_at, event_seq, kind, carries_version)
		select artifact_id, version, state, actor, 'Round ' || n, created_at + n * interval '1 second', event_seq + n, kind, carries_version
		from artifact_reviews, generate_series(1, $2::int) n
		where artifact_id = $1 and version = 2`, notes, pastOnePage)
	seed("the older documents of the issue", `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		select issue_key, project_key, 'older-' || n, 'older-' || n || '.md', kind, created_by, created_at - n * interval '1 second'
		from artifacts, generate_series(1, $2::int) n
		where id = $1`, notes, pastOnePage)

	reviews, err := client.Reviews(ctx, notes)
	if err != nil {
		t.Fatalf("read the reviews of a document with %d: %v", pastOnePage+2, err)
	}
	read := map[string]int{}
	for _, review := range reviews {
		read[fmt.Sprintf("version %d: %s", review.Version, review.Reason)]++
	}
	if len(reviews) != pastOnePage+2 || len(read) != pastOnePage+2 {
		t.Errorf("the reviews read are %d, %d of them different; want each of %d once", len(reviews), len(read), pastOnePage+2)
	}
	if version, _, err := client.ApprovedVersionBefore(ctx, notes, 2); err != nil || version != 1 {
		t.Errorf("the approved version before 2 = %d, %v; want 1, whose review is the oldest", version, err)
	}

	documents, err := client.Artifacts(ctx, issue)
	if err != nil {
		t.Fatalf("read the documents of an issue with %d: %v", len(before)+pastOnePage, err)
	}
	slugs := map[string]bool{}
	for _, document := range documents {
		slugs[document.Slug] = true
	}
	if want := len(before) + pastOnePage; len(documents) != want || len(slugs) != want || !slugs["notes-md"] {
		t.Errorf("the documents read are %d, %d of them different, notes.md among them %t; want each of %d once", len(documents), len(slugs), slugs["notes-md"], want)
	}
}
