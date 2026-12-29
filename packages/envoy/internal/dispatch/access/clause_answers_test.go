package access

import (
	"context"
	"testing"
)

func TestEveryClauseAnswersTrueOrFalseNeverNull(t *testing.T) {
	database := seedAccess(t)
	ctx := context.Background()
	viewers := map[string]string{
		"the closed viewer":                   `{"sees": [], "open": false, "all": false, "private": true}`,
		"a restricted member with no session": `{"person": "bob@other.example", "sees": ["PRIV"], "open": false, "all": false, "private": true}`,
		"a listing token of no person":        `{"sees": ["PUB"], "open": false, "all": false, "private": true}`,
	}
	clauses := map[string]string{
		"ProjectClause over a missing key":                        ProjectClause("null::text", "$1"),
		"ProjectClause over a hidden key":                         ProjectClause("'OTHER'", "$1"),
		"PersonClause over a missing login":                       PersonClause("null::text", "$1"),
		"PersonClause over a stranger":                            PersonClause("'stranger@example.com'", "$1"),
		"SessionClause over a missing session":                    SessionClause("null::text", "$1"),
		"SessionClause over another session":                      SessionClause("'session-of-nobody'", "$1"),
		"SessionContentClause over a missing session":             SessionContentClause("null::text", "$1"),
		"SessionContentClause over another session":               SessionContentClause("'session-of-nobody'", "$1"),
		"RoleClause over a missing role":                          RoleClause("null::text", "$1"),
		"RoleClause over a role nobody holds":                     RoleClause("'reviewer'", "$1"),
		"RoleProjectClause over a private key":                    RoleProjectClause("'PRIV'", "$1"),
		"HiddenPrivateProjectClause over a private key":           HiddenPrivateProjectClause("'PRIV'", "$1"),
		"PartyClause over no parties":                             PartyClause("null::text[]", "$1"),
		"PartyClause over another's parties":                      PartyClause("array['person:dave@example.com', 'session:session-of-nobody']", "$1"),
		"OpenClause":                                              OpenClause("$1"),
		"ListsClause over a missing key":                          ListsClause("null::text", "$1"),
		"ListsClause over a project no list names":                ListsClause("'OTHER'", "$1"),
		"IssueProjectClause over a missing key":                   IssueProjectClause("null::text", "$1"),
		"IssueProjectClause over no issue":                        IssueProjectClause("'NOPE-1'", "$1"),
		"IssueKeyHiddenClause over a missing key":                 IssueKeyHiddenClause("null::text", "$1"),
		"IssueKeyHiddenClause over no issue":                      IssueKeyHiddenClause("'NOPE-1'", "$1"),
		"IssueKeyHiddenClause over no issue of a hidden project":  IssueKeyHiddenClause("'OTHER-1'", "$1"),
		"ItemOwnerClause over no owner":                           ItemOwnerClause("null::text", "null::uuid", "$1"),
		"ItemOwnerClause over a missing document":                 ItemOwnerClause("null::text", "'00000000-0000-4000-8000-000000000000'::uuid", "$1"),
		"ItemClause over no owner":                                ItemClause("unowned_row", "$1"),
		"ItemClause over a missing issue":                         ItemClause("unknown_issue_row", "$1"),
		"ItemClause over a missing document":                      ItemClause("unknown_document_row", "$1"),
		"StoredProjectClause over a row without keys":             StoredProjectClause("null::text", "$1"),
		"MessageClause over a message on no issue and of no node": MessageClause("message_row", "$1"),
		"MessageClause over a message to an agent of a project":   MessageClause("agent_message_row", "$1"),
		"MessageClause over a message on a missing issue":         MessageClause("missing_issue_row", "$1"),
		"EventIssueClause over an event on no issue":              EventIssueClause("message_row", "$1"),
		"EventIssueClause over an event of a missing issue":       EventIssueClause("missing_issue_row", "$1"),
		"DocumentClause over a document of no project or session": DocumentClause("document_row", "$1"),
		"ResultClause over a result on missing issues":            ResultClause("result_row", "$1"),
		"StoreNodeClause over a hidden project":                   StoreNodeClause("'OTHER'", "null::text[]", "$1"),
		"StoreNodeClause over another's parties":                  StoreNodeClause("null::text", "array['person:dave@example.com', 'session:session-of-nobody']", "$1"),
		"StoreNodeClause over no project and null parties":        StoreNodeClause("null::text", "null::text[]", "$1"),
		"StoreNodeClause over no project and empty parties":       StoreNodeClause("null::text", "'{}'::text[]", "$1"),
	}
	const rows = ` from (select null::text as issue_key, null::text as project_key, '00000000-0000-4000-8000-000000000001'::uuid as id) message_row,
		(select null::text as issue_key, 'OTHER' as project_key, '00000000-0000-4000-8000-000000000001'::uuid as id) agent_message_row,
		(select 'NOPE-1'::text as issue_key, null::text as project_key, '00000000-0000-4000-8000-000000000002'::uuid as id) missing_issue_row,
		(select null::text as subject_project, null::text[] as parties) document_row,
		(select null::text as issue_key, null::uuid as artifact_id) unowned_row,
		(select 'NOPE-1'::text as issue_key, null::uuid as artifact_id) unknown_issue_row,
		(select null::text as issue_key, '00000000-0000-4000-8000-000000000000'::uuid as artifact_id) unknown_document_row,
		(select 'NOPE-1'::text as issue_key, 'NOPE-2'::text as check_issue_key) result_row`
	for viewerName, viewer := range viewers {
		for clauseName, clause := range clauses {
			for _, form := range []string{clause, "not " + clause} {
				var answer *bool
				if err := database.Pool.QueryRow(ctx, `select `+form+rows, viewer).Scan(&answer); err != nil {
					t.Fatalf("%s for %s: %v", clauseName, viewerName, err)
				}
				if answer == nil {
					t.Errorf("%s for %s answers NULL as `%.20s…`: a negation of it passes no row and fails nothing", clauseName, viewerName, form)
				}
			}
		}
	}
}

// TestRetainedItemOwnerClauseReadsTheFilesPeople: callers that still pass an item's owner must use a conversation
// file's stored people rather than turning its session address into an access grant.
func TestRetainedItemOwnerClauseReadsTheFilesPeople(t *testing.T) {
	database := seedAccess(t)
	ctx := t.Context()
	var file string
	if err := database.Pool.QueryRow(ctx, `insert into artifacts (session_id, slug, name, kind, created_by)
		values ('retained-file-session', 'notes', 'notes.txt', 'file', '{"kind":"user","id":"bob@other.example"}')
		returning id::text`).Scan(&file); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 1, 'The owner-only notes.', '[{"kind":"user","id":"bob@other.example"}]')`, file); err != nil {
		t.Fatal(err)
	}
	for _, reader := range []struct {
		name, viewer string
		want         bool
	}{
		{"the writer", `{"person":"bob@other.example","sees":[],"open":false,"all":false,"private":true}`, true},
		{"another limited member", `{"person":"someone@example.test","sees":[],"open":false,"all":false,"private":true}`, false},
		{"the addressed session", `{"session":"retained-file-session","sees":[],"open":false,"all":false,"private":true}`, false},
		{"a full member", `{"sees":[],"open":true,"all":false,"private":true}`, true},
	} {
		var got bool
		if err := database.Pool.QueryRow(ctx, `select `+ItemOwnerClause("null::text", "$2::uuid", "$1"), reader.viewer, file).Scan(&got); err != nil {
			t.Fatalf("%s reads the item's owner: %v", reader.name, err)
		}
		if got != reader.want {
			t.Errorf("%s reads the item's owner %t, want %t", reader.name, got, reader.want)
		}
	}
}
