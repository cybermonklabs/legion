package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func TestAModelRecordTakesTheProjectOfItsIssueOrDocumentWhereTheRowHasNoKey(t *testing.T) {
	t.Parallel()
	database := openStoreWithEmptyRowKeys(t)
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: database})
	createPlainIssue(t, handler, "VAULT")
	issue := createPlainIssue(t, handler, "OPEN")
	issueDocument := createIssueDocument(t, handler, issue, "Issue notes", "# Issue notes\n").ID
	projectDocument := createProjectDocument(t, handler, "OPEN", "Project notes", "# Project notes\n").ID
	var conversationFile string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by, last_seq)
		values ($1, 'notes-png', 'notes.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text), 1)
		returning id::text
	`, conversationSession).Scan(&conversationFile); err != nil {
		t.Fatal(err)
	}
	askOn := func(document string) string {
		t.Helper()
		var ask string
		if err := database.Pool.QueryRow(t.Context(), `
			insert into asks (artifact_id, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Which notes?') returning id::text
		`, document).Scan(&ask); err != nil {
			t.Fatal(err)
		}
		return ask
	}
	issueAsk, projectlessAsk := openAskAs(t, handler, issue, "session-asker", "Which build?"), askOn(conversationFile)
	makeMessageProjectPrivate(t, deps)

	for _, tc := range []struct {
		name, ask, document, want string
	}{
		{"a question of an issue", issueAsk, "", "OPEN"},
		{"a question of a project's document", askOn(projectDocument), "", "OPEN"},
		{"a document of an issue", "", issueDocument, "OPEN"},
		{"a document of a project", "", projectDocument, "OPEN"},
		{"a question of a conversation's file", projectlessAsk, "", ""},
		{"a conversation's file", "", conversationFile, ""},
	} {
		if got, err := modelRecordProject(t.Context(), database.Pool, reviewer.Subject{AskID: tc.ask, DocumentID: tc.document}); err != nil || got != tc.want {
			t.Errorf("%s has the project %q (%v), want %q", tc.name, got, err, tc.want)
		}
	}

	subject, err := reviewer.AskSubject(t.Context(), database, issueAsk)
	if err != nil {
		t.Fatal(err)
	}
	if record, err := served.backgroundModelRecord(t.Context(), subject); err != nil || record.IssueKey != issue || record.IssueTitle != "Issue" {
		t.Errorf("the record of an old question is %+v (%v), want its issue %s", record, err, issue)
	}
	if subject, err = reviewer.AskSubject(t.Context(), database, projectlessAsk); err != nil {
		t.Fatal(err)
	}
	if _, err := served.backgroundModelRecord(t.Context(), subject); err == nil || err.Error() != "the model context's subject has no project" {
		t.Errorf("the record of a question with no project answers %v, want the refusal that it has none", err)
	}
}
