package access

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestALimitedMemberMissesEveryProjectThatTheyDoNotSee: a public project that a limited member doesn't see is hidden from them
// with its role and its agent, and a full member misses nothing then. An agent that also works in a project of theirs shows,
// unless a private project that they don't see has it.
func TestALimitedMemberMissesEveryProjectThatTheyDoNotSee(t *testing.T) {
	database := seedAccess(t)
	for _, statement := range []string{
		`insert into session_projects (session_id, project_key) values ('elsewhere', 'PUB'), ('in both', 'PUB'), ('in both', 'PRIV')`,
		`insert into session_projects (session_id, project_key) values ('reached', 'PRIV'), ('used', 'PRIV')`,
		`insert into session_reached_projects (session_id, project_key) values ('reached', 'OTHER')`,
		`insert into agent_sessions (id, target_project_keys) values ('used', '{OTHER}')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	for kind, viewer := range map[string]string{
		"a limited member": `{"person": "bob@other.example", "sees": ["PRIV"], "open": false, "private": false}`,
		"a full member":    `{"person": "alice@example.com", "sees": ["PRIV"], "open": true, "private": false}`,
	} {
		var role bool
		var hidden []string
		if err := database.Pool.QueryRow(t.Context(), `select `+RoleProjectClause("'PUB'", "$1")+`, array(
			select named.id from unnest(array['elsewhere', 'in both', 'reached', 'used']) with ordinality named(id, place)
			where `+HiddenSessionClause("named.id", "$1")+` order by place)`, viewer).Scan(&role, &hidden); err != nil {
			t.Fatal(err)
		}
		want := []string{"elsewhere", "reached", "used"}
		if kind == "a full member" {
			want = want[1:]
		}
		if role != (kind == "a full member") || !slices.Equal(hidden, want) {
			t.Errorf("%s finds a role of another project: %t, and misses the agents %q, want %q", kind, role, hidden, want)
		}
	}
}

// TestEveryClauseAnswersTrueOrFalseNeverNull asks each rule as the server does, and once more as a request whose policies
// hide what its reader may not see: both get one answer. A rule whose tables are closed to requests is asked as their owner.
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
		"HiddenProjectClause over a missing key":                  HiddenProjectClause("null::text", "$1"),
		"HiddenProjectClause over a hidden key":                   HiddenProjectClause("'OTHER'", "$1"),
		"HiddenSessionClause over a missing session":              HiddenSessionClause("null::text", "$1"),
		"HiddenSessionClause over another session":                HiddenSessionClause("'session-of-nobody'", "$1"),
		"SessionLoginClause over a missing session":               SessionLoginClause("null::text", "$1"),
		"SessionLoginClause over another session":                 SessionLoginClause("'session-of-nobody'", "$1"),
		"HiddenSessionOfRequestClause over a missing session":     HiddenSessionOfRequestClause("null::text", "$1"),
		"HiddenSessionOfRequestClause over another session":       HiddenSessionOfRequestClause("'session-of-nobody'", "$1"),
		"UnfoundSessionClause over a missing session":             UnfoundSessionClause("null::text", "$1"),
		"UnfoundSessionClause over another session":               UnfoundSessionClause("'session-of-nobody'", "$1"),
		"PartyClause over no parties":                             PartyClause("null::text[]", "$1"),
		"PartyClause over another's parties":                      PartyClause("array['person:dave@example.com', 'session:session-of-nobody']", "$1"),
		"OpenClause":                                              OpenClause("$1"),
		"SeesEveryRowClause":                                      SeesEveryRowClause("$1"),
		"WorkflowWriterClause over no writer":                     WorkflowWriterClause("null::jsonb", "$1"),
		"WorkflowWriterClause over a hidden project's daemon":     WorkflowWriterClause(`'{"kind":"session","id":"legion-daemon:OTHER"}'::jsonb`, "$1"),
		"IssueProjectClause over a missing key":                   IssueProjectClause("null::text", "$1"),
		"IssueProjectClause over no issue":                        IssueProjectClause("'NOPE-1'", "$1"),
		"IssueKeyHiddenClause over a missing key":                 IssueKeyHiddenClause("null::text", "$1"),
		"IssueKeyHiddenClause over no issue":                      IssueKeyHiddenClause("'NOPE-1'", "$1"),
		"IssueKeyHiddenClause over no issue of a hidden project":  IssueKeyHiddenClause("'OTHER-1'", "$1"),
		"ProjectKeyHiddenClause over a missing key":               ProjectKeyHiddenClause("null::text", "$1"),
		"ProjectKeyHiddenClause over no project":                  ProjectKeyHiddenClause("'NOPE'", "$1"),
		"ProjectKeyHiddenClause over a hidden key":                ProjectKeyHiddenClause("'OTHER'", "$1"),
		"MissesListedProjectClause over no list":                  MissesListedProjectClause("$1"),
		"MissesListedProjectClause over a hidden key":             MissesListedProjectClause(`($1::jsonb || '{"lists": ["OTHER"]}')`),
		"ItemOwnerClause over no owner":                           ItemOwnerClause("null::text", "null::uuid", "$1"),
		"ItemOwnerClause over a missing document":                 ItemOwnerClause("null::text", "'00000000-0000-4000-8000-000000000000'::uuid", "$1"),
		"ItemClause over no owner":                                ItemClause("unowned_row", "$1"),
		"ItemClause over a missing issue":                         ItemClause("unknown_issue_row", "$1"),
		"ItemClause over a missing document":                      ItemClause("unknown_document_row", "$1"),
		"DeliveryClause over a missing target":                    DeliveryClause("null::text", "null::text", "$1"),
		"DeliveryClause over a role of a hidden project":          DeliveryClause("'role:legion-other-tester'::text", "null::text", "$1"),
		"DeliveryClause over a role of no project":                DeliveryClause("'role:reviewer'::text", "''::text", "$1"),
		"DirectEventClause over a post of no node":                DirectEventClause("'comment.created'", "'00000000-0000-4000-8000-000000000001'", "$1"),
		"DirectEventClause over a type that nobody knows":         DirectEventClause("'comment.unheard'", "'00000000-0000-4000-8000-000000000001'", "$1"),
		"DirectEventClause over no type and no post":              DirectEventClause("null::text", "null::text", "$1"),
		"DocumentClause over a document of no project or session": DocumentClause("document_row", "$1"),
		"CommentClause over a direct post no row holds":           CommentClause("comment_row", "false", "$1"),
		"PostClause over a comment on a missing issue":            PostClause("unknown_issue_comment_row", "$1"),
		"DirectPostClause over a post no row holds":               DirectPostClause("comment_row.id", "$1"),
		"DirectEventClause over a post no row holds":              DirectEventClause("'comment.delivery'", "comment_row.id::text", "$1"),
		"DirectEventClause over an event that names no post":      DirectEventClause("'comment.accepted'", "null::text", "$1"),
		"ConversationClause over a direct post no row holds":      ConversationClause("comment_row", "$1"),
		"ConversationClause over a comment on a missing issue":    ConversationClause("unknown_issue_comment_row", "$1"),
		"ResultClause over a result on missing issues":            ResultClause("result_row", "$1"),
		"StoreNodeClause over a hidden project":                   StoreNodeClause("node_of_a_hidden_project", "$1"),
		"StoreNodeClause over another's parties":                  StoreNodeClause("node_of_anothers_parties", "$1"),
		"StoreNodeClause over no project and null parties":        StoreNodeClause("unplaced_node", "$1"),
		"StoreNodeClause over no project and empty parties":       StoreNodeClause("node_of_empty_parties", "$1"),
		"StoreNodeClause over a question of no project or author": StoreNodeClause("question_row", "$1"),
	}
	const rows = ` from (select null::text as issue_key, null::uuid as artifact_id) unowned_row,
		(select 'NOPE-1'::text as issue_key, null::uuid as artifact_id) unknown_issue_row,
		(select null::text as issue_key, '00000000-0000-4000-8000-000000000000'::uuid as artifact_id) unknown_document_row,
		(select null::text as project_key, null::text as session_id) document_row,
		(select null::text as issue_key, null::uuid as artifact_id, '00000000-0000-4000-8000-000000000001'::uuid as id) comment_row,
		(select 'NOPE-1'::text as issue_key, null::uuid as artifact_id, '00000000-0000-4000-8000-000000000002'::uuid as id) unknown_issue_comment_row,
		(select 'NOPE-1'::text as issue_key, 'NOPE-2'::text as check_issue_key) result_row,
		(select 'lens' as kind, 'OTHER' as project_key, null::text[] as parties, null::jsonb as made_by) node_of_a_hidden_project,
		(select 'lens' as kind, null::text as project_key, array['person:dave@example.com', 'session:session-of-nobody'] as parties, null::jsonb as made_by) node_of_anothers_parties,
		(select 'lens' as kind, null::text as project_key, null::text[] as parties, null::jsonb as made_by) unplaced_node,
		(select 'lens' as kind, null::text as project_key, '{}'::text[] as parties, null::jsonb as made_by) node_of_empty_parties,
		(select 'interaction' as kind, null::text as project_key, null::text[] as parties, null::jsonb as made_by) question_row`
	readAsOwner := []string{"HiddenSessionClause", "UnfoundSessionClause"}
	requests := storetest.Request(t, database)
	for viewerName, viewer := range viewers {
		reader, err := ArgumentViewer([]byte(viewer))
		if err != nil {
			t.Fatal(err)
		}
		asRequest := store.WithViewer(ctx, store.Viewer{Person: reader.Person, Sees: reader.Sees, Open: reader.Open})
		for clauseName, clause := range clauses {
			for _, form := range []string{clause, "not " + clause} {
				var answer *bool
				if err := database.Pool.QueryRow(ctx, `select `+form+rows, viewer).Scan(&answer); err != nil {
					t.Fatalf("%s for %s: %v", clauseName, viewerName, err)
				}
				var asked *bool
				ask := func(q store.Queryer) error {
					return q.QueryRow(asRequest, `select `+form+rows, viewer).Scan(&asked)
				}
				var err error
				if rule, _, _ := strings.Cut(clauseName, " "); slices.Contains(readAsOwner, rule) {
					err = store.AsOwnerIn(asRequest, requests.Pool, store.OwnerReadsAccess, ask)
				} else {
					err = ask(requests.Pool)
				}
				if err != nil {
					t.Fatalf("%s for %s, asked by a request: %v", clauseName, viewerName, err)
				}
				if answer != nil && (asked == nil || *asked != *answer) {
					t.Errorf("%s for %s answers a request otherwise than the server, which gets %t from `%.20s…`", clauseName, viewerName, *answer, form)
				}
				if answer == nil {
					t.Errorf("%s for %s answers NULL as `%.20s…`: a negation of it passes no row and fails nothing", clauseName, viewerName, form)
				}
			}
		}
	}
}
