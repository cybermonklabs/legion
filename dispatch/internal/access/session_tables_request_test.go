package access

import (
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/accessrule"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func requestViewer(viewer model.Viewer) store.Viewer {
	return store.Viewer{Person: viewer.Person, Session: viewer.Session, Sees: viewer.Sees, Open: viewer.Open}
}

func TestARequestNeitherReadsNorWritesWhereSessionsWorked(t *testing.T) {
	database := seedAccess(t)
	requests := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: carol, Sees: []string{"PRIV", "PUB"}, Open: true})
	for table, column := range map[string]string{
		"session_projects": "session_id", "session_reached_projects": "session_id", "route_roster_session_projects": "projects",
	} {
		for _, statement := range []string{
			`select from ` + table,
			`insert into ` + table + ` (` + column + `) values (null)`,
			`update ` + table + ` set ` + column + ` = null`,
			`delete from ` + table,
		} {
			if _, err := requests.Pool.Exec(ctx, statement); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("a request's %q ended with %v, want insufficient_privilege", statement, err)
			}
		}
		if _, err := database.Pool.Exec(t.Context(), `select from `+table); err != nil {
			t.Errorf("control: the tables' owner reads %s: %v", table, err)
		}
	}
}

// TestAnOwnerQuestionOfSightGivesBackIdsAlone: these statements run as the tables' owner, so each answers only an id that it
// was asked about, or the place of that id in the question.
func TestAnOwnerQuestionOfSightGivesBackIdsAlone(t *testing.T) {
	ctx := t.Context()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key) values ('ses_private', 'PRIV'), ('ses_public', 'PUB');
	`); err != nil {
		t.Fatalf("place a session in each project: %v", err)
	}
	asked := []string{"ses_private", "ses_public"}
	outside := viewerArg(t, model.Viewer{Person: alice, Open: true, AnyPrivate: true, Sees: []string{"PUB"}})
	for name, question := range map[string]struct {
		statement string
		arguments []any
		want      [][]any
	}{
		"RosterSessionsSQL":               {RosterSessionsSQL, []any{asked, outside}, [][]any{{"ses_public"}}},
		"agentsOutsidePrivateProjectsSQL": {agentsOutsidePrivateProjectsSQL, []any{asked, []string{string(outside), string(outside)}}, [][]any{{int64(2)}}},
	} {
		rows, err := database.Pool.Query(ctx, question.statement, question.arguments...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) { return row.Values() })
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(got, question.want) {
			t.Errorf("%s answers the rows %v, want %v alone", name, got, question.want)
		}
	}
}

// TestARequestIsJudgedByTheReaderOfItsTransaction: the function takes its reader from the settings of a request's
// transaction, so another reader in the argument changes nothing. Without those settings each session counts as hidden.
func TestARequestIsJudgedByTheReaderOfItsTransaction(t *testing.T) {
	ctx := t.Context()
	database := seedAccess(t)
	requests := storetest.Request(t, database)
	if _, err := database.Pool.Exec(ctx, `insert into session_projects (session_id, project_key) values ('ses_private', 'PRIV')`); err != nil {
		t.Fatalf("place the session in PRIV: %v", err)
	}
	read := `select ` + HiddenSessionOfRequestClause("$2::text", "$1")
	outside := model.Viewer{Person: alice, Open: true, AnyPrivate: true, Sees: []string{"PUB"}}
	inside := model.Viewer{Person: carol, Open: true, AnyPrivate: true, Sees: []string{"PRIV", "PUB"}}
	itself := model.Viewer{Session: "ses_private", Open: true, AnyPrivate: true, Sees: []string{"PUB"}}
	for _, test := range []struct {
		name          string
		reader, named model.Viewer
		want          bool
	}{
		{"an outsider who names a member", outside, inside, true},
		{"an outsider who names the session", outside, itself, true},
		{"an outsider who names the server", outside, *model.ServerViewer, true},
		{"a member who names an outsider", inside, outside, false},
		{"the session that names an outsider", itself, outside, false},
	} {
		var hidden bool
		if err := requests.Pool.QueryRow(store.WithViewer(ctx, requestViewer(test.reader)), read, viewerArg(t, test.named), "ses_private").Scan(&hidden); err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if hidden != test.want {
			t.Errorf("%s: the session is hidden = %t, want %t", test.name, hidden, test.want)
		}
	}
	for _, session := range []string{"ses_private", "ses_unknown"} {
		var hidden bool
		if err := inTx(t, database, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role `+store.RequestRole); err != nil {
				return err
			}
			return tx.QueryRow(ctx, read, viewerArg(t, inside), session).Scan(&hidden)
		}); err != nil {
			t.Fatalf("ask about %s without a reader in the transaction: %v", session, err)
		}
		if !hidden {
			t.Errorf("a transaction without a reader finds %s, want it hidden", session)
		}
	}
}

func TestARequestRecordsAReachedProjectByItsDeclaredRuleAlone(t *testing.T) {
	database := seedAccess(t)
	requests := storetest.Request(t, database)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into session_owners (session_id, login) values ('ses_of_bob', '`+bob+`');
		delete from project_access where project_key = 'PRIV' and principal = '`+bob+`';
	`); err != nil {
		t.Fatalf("take PRIV from bob, who has a session: %v", err)
	}
	asOlga := store.WithViewer(t.Context(), store.Viewer{Person: olga, Sees: []string{"PUB"}, Open: true})
	record := func(rules ...store.OwnerRule) error {
		ctx := store.WithOwnerRules(asOlga, "PUT /example", rules)
		return pgx.BeginFunc(ctx, requests.Pool, func(tx pgx.Tx) error {
			if err := accessrule.RecordReachedProjects(ctx, tx, []string{"PRIV"}, []string{bob}); err != nil {
				return err
			}
			var role string
			if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
				return err
			}
			if role != store.RequestRole {
				t.Errorf("after the record the transaction works as %s, want %s", role, store.RequestRole)
			}
			return nil
		})
	}
	recorded := func() (pairs int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) from session_reached_projects where session_id = 'ses_of_bob' and project_key = 'PRIV'`).Scan(&pairs); err != nil {
			t.Fatalf("read the projects that bob's session reached: %v", err)
		}
		return pairs
	}
	if err := record(); !errors.Is(err, store.ErrOwnerRuleNotDeclared) || recorded() != 0 {
		t.Errorf("without the rule the record ended with %v and left %d pairs, want %v and none", err, recorded(), store.ErrOwnerRuleNotDeclared)
	}
	if err := record(store.OwnerRecordsReachedProjects); err != nil || recorded() != 1 {
		t.Errorf("with the rule the record ended with %v and left %d pairs, want one", err, recorded())
	}
}
