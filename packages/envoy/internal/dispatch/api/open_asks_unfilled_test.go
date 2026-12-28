package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

// TestOpenAsksListAQuestionWhoseKeysAreEmpty: a question has no project_key until the key fill reaches it, and the list
// of its project, its count and its turns hold it all the same.
func TestOpenAsksListAQuestionWhoseKeysAreEmpty(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const project = "UNFILLED"
	issue := createInteractionIssue(t, handler, project, "Questions from before the fill", "A spec")
	document := createProjectDocument(t, handler, project, "Runbook", "# Runbook\n")
	for _, owner := range []string{"/api/v1/issues/" + issue.Key, "/api/v1/artifacts/" + document.ID} {
		asked := sessionRequest(t, handler, http.MethodPost, owner+"/asks", map[string]any{"question": "Which way?", "actor": sessionActor()})
		requireTaken(t, "ask on "+owner, asked, http.StatusCreated)
	}
	requireBoth := func(when string) {
		t.Helper()
		for _, query := range []string{"project=" + project, "author_session=session-0123456789abcdef"} {
			response := sessionRequest(t, handler, http.MethodGet, "/api/v1/asks/open?since=2020-01-01T00:00:00Z&"+query, nil)
			requireTaken(t, "list the open questions of "+query, response, http.StatusOK)
			open := decodeBody[openAsksRead](t, response)
			var owners []string
			for _, ask := range open.Asks {
				if ask.Owner.Issue != nil {
					owners = append(owners, ask.Owner.Issue.Key)
				}
				if ask.Owner.Document != nil {
					owners = append(owners, ask.Owner.Document.Slug)
				}
			}
			slices.Sort(owners)
			want := []string{issue.Key, document.Slug}
			slices.Sort(want)
			if !slices.Equal(owners, want) || open.Count != 2 || open.WaitingOnHuman != 2 || open.WaitingOnAgent != 0 || !open.OpenedSince {
				t.Errorf("%s, %s lists the questions of %v: %s, want those of %v, both waiting on a person", when, query, owners, response.Body, want)
			}
		}
	}
	requireBoth("with its keys")
	keylesstest.DropConstraints(t, database.Pool)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update asks set project_key = null`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if keyed := countRows(t, database, `select count(*) from asks where project_key = $1`, project); keyed != 0 {
		t.Fatalf("the stored key still finds %d questions, want none", keyed)
	}
	requireBoth("without its keys")
}
