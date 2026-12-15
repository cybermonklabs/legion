package access

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheLeanSessionClausesAnswerAsTheRuleFunctions: for every session of the seed (each kind of
// pair, record, tie and reach, and sessions nobody holds) and every viewer of a matrix of viewer
// shapes (all, open and restricted, a private project or none, each set of the seed's projects
// seen, each person of the seed and an unknown one, and the viewer's own session or none), with the
// fill finished and unfinished, SessionClauseLean and SessionContentClauseLean over
// SessionFactsStatement's facts answer what SessionClause and SessionContentClause answer.
//
// Control: break one arm of SessionContentClauseLean (insiders read as outsiders) and the test
// names the sessions and viewers where the answers part.
func TestTheLeanSessionClausesAnswerAsTheRuleFunctions(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects (session_id, project_key) values ('ses_priv', 'PRIV'), ('ses_pub', 'PUB'), ('ses_both', 'PUB'), ('ses_both', 'PRIV'),
			('ses_priv_other', 'PRIV'), ('ses_priv_other', 'OTHER'), ('ses_pub_carol', 'PUB'), ('ses_reach', 'PUB');
		insert into session_owners (session_id, login) values ('ses_pub', 'alice@example.com'), ('ses_priv', 'bob@other.example'),
			('ses_pub_carol', 'carol@example.com'), ('ses_new_none', 'dave@example.com'), ('ses_neither', 'carol@example.com'),
			('ses_shared', 'alice@example.com'), ('ses_shared', 'bob@other.example'), ('ses_bob_only', 'bob@other.example');
		insert into session_reached_projects (session_id, project_key) values ('ses_reach', 'PRIV');
		insert into route_roster (answered, sessions, sent_at, expires_at) values (true,
			'[{"session_id":"ses_new_priv","projects":["PRIV"]},{"session_id":"ses_new_pub","projects":["PUB"]},{"session_id":"ses_new_mixed","projects":["PRIV","PUB"]},{"session_id":"ses_new_empty","projects":[]},{"session_id":"ses_new_none"},{"session_id":"ses_priv","projects":["PRIV"]}]',
			now(), now() + interval '1 hour');
	`); err != nil {
		t.Fatalf("seed sessions: %v", err)
	}
	sessions := []string{"ses_priv", "ses_pub", "ses_both", "ses_priv_other", "ses_pub_carol", "ses_reach", "ses_new_priv", "ses_new_pub",
		"ses_new_mixed", "ses_new_empty", "ses_new_none", "ses_neither", "ses_shared", "ses_bob_only", "ses_unknown"}
	projectSets := [][]string{{}, {"PUB"}, {"PRIV"}, {"OTHER"}, {"PUB", "PRIV"}, {"PUB", "OTHER"}, {"PRIV", "OTHER"}, {"PUB", "PRIV", "OTHER"}}
	people := []string{"alice@example.com", "bob@other.example", "carol@example.com", "dave@example.com", "nobody@example.com"}
	var viewers []model.Viewer
	viewers = append(viewers, model.Viewer{All: true, Open: true, AnyPrivate: true})
	for _, person := range people {
		for _, open := range []bool{true, false} {
			for _, private := range []bool{true, false} {
				for _, sees := range projectSets {
					for _, session := range []string{"", "ses_pub"} {
						viewers = append(viewers, model.Viewer{Person: person, Session: session, Open: open, Restricted: !open, Sees: sees, AnyPrivate: private})
					}
				}
			}
		}
	}
	statement := fmt.Sprintf(`select session, %s, %s, %s, %s from unnest($1::text[]) as session`,
		SessionClause("session", "$2"), SessionClauseLean("session", "$2", "$3"),
		SessionContentClause("session", "$2"), SessionContentClauseLean("session", "$2", "$3"))
	compared, parted := 0, 0
	for _, filled := range []bool{true, false} {
		if filled {
			if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
				t.Fatalf("finish the fill: %v", err)
			}
		} else if _, err := database.Pool.Exec(ctx, `delete from session_projects_filled`); err != nil {
			t.Fatalf("unfinish the fill: %v", err)
		}
		for _, viewer := range viewers {
			argument := viewerArg(t, viewer)
			var facts []byte
			if err := database.Pool.QueryRow(ctx, SessionFactsStatement, argument).Scan(&facts); err != nil {
				t.Fatalf("read the facts for %+v: %v", viewer, err)
			}
			rows, err := database.Pool.Query(ctx, statement, sessions, argument, facts)
			if err != nil {
				t.Fatalf("judge the sessions for %+v: %v", viewer, err)
			}
			for rows.Next() {
				var session string
				var clauseRule, clauseLean, contentRule, contentLean bool
				if err := rows.Scan(&session, &clauseRule, &clauseLean, &contentRule, &contentLean); err != nil {
					t.Fatalf("scan: %v", err)
				}
				compared++
				if clauseRule != clauseLean || contentRule != contentLean {
					parted++
					if parted <= 20 {
						t.Errorf("filled %v, viewer %s, session %s: SessionClause %v, lean %v; SessionContentClause %v, lean %v",
							filled, argument, session, clauseRule, clauseLean, contentRule, contentLean)
					}
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("judge the sessions for %+v: %v", viewer, err)
			}
		}
	}
	if compared != 2*len(viewers)*len(sessions) {
		t.Fatalf("compared %d verdicts, want %d", compared, 2*len(viewers)*len(sessions))
	}
	t.Logf("compared %d (session, viewer, fill) verdicts of each clause; %d parted", compared, parted)
	if parted > 0 {
		t.Errorf("%d of %d verdicts parted", parted, compared)
	}
}
