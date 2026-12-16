package access

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestEveryProjectRecordThatNamesASessionPlacesIt: a record of PRIV that names a session places
// that session in PRIV (migration 20261216042556), so the session rule answers it to a reader of
// PRIV that is not open - bob, the restricted member PRIV names - and still not to alice, a full
// member who does not see PRIV, whose open arm refuses a session with a pair in a project she does
// not see. Each record is written as SQL, so each trigger is the one under test, whichever build
// writes the record.
//
// Control: drop the triggers of migration 20261216042556, and bob is answered none of these
// sessions.
func TestEveryProjectRecordThatNamesASessionPlacesIt(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PRIV-1', 'PRIV', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U');
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('PRIV-1', 'PRIV', 'check', 'check.md', 'doc', '{"kind":"user","id":"olga@example.com"}');
		insert into session_projects_filled default values;
	`); err != nil {
		t.Fatalf("seed PRIV's issue, its document and the fill marker: %v", err)
	}

	var placed []string
	for _, record := range []struct {
		what    string
		session string
		write   string
	}{
		{
			"the controller binding a project's daemon published", "ses_controller",
			`insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
				values ('PRIV', 'ses_controller', now(), 1, 'ses_controller')`,
		},
		{
			"a role of an issue claimed for a session", "ses_role",
			`insert into issue_role_holders (issue_key, role, session) values ('PRIV-1', 'implementer', 'ses_role')`,
		},
		{
			"a role an issue's session holds", "ses_role_session",
			`insert into issue_role_session_holders (issue_key, role, session) values ('PRIV-1', 'prover', 'ses_role_session')`,
		},
		{
			"the session that ran a check of an issue", "ses_check",
			`insert into check_results (
				issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
				role, commit_sha, verdict, session, actor)
			select 'PRIV-1', 'PRIV-1', a.id, 'block-1', 1, repeat('a', 64), 'tester', repeat('b', 40), 'pass',
				'ses_check', '{"kind":"session","id":"ses_check"}'
			from artifacts a where a.issue_key = 'PRIV-1'`,
		},
		{
			"the session that ran a spec check of a project", "ses_spec_check",
			`insert into spec_check_results (
				project_key, repository, check_id, commit_sha, procedure_digest, job, leg,
				check_run_id, run_id, attempt, verdict, attestation, session)
			values ('PRIV', 'acme/widgets', 'check-1', repeat('c', 40), 'digest', 'job', 'leg', 1, 1, 1, 'pass', '{}', 'ses_spec_check')`,
		},
		{
			"the session of a writing check of a project", "ses_writing",
			`insert into writing_check_events (route, method, actor_kind, actor_id, act_session, outcome, project)
				values ('/api/v1/issues/{key}/comments', 'POST', 'session', 'ses_writing', 'ses_writing', 'clean', 'PRIV')`,
		},
		{
			"a session a delivered pull request names", "ses_delivery",
			`insert into delivery_pull_requests (repo, number, title, url, author, issue_key, sessions)
				values ('acme/widgets', 1, 'One', 'https://example.test/1', 'olga', 'PRIV-1', array['ses_delivery'])`,
		},
		{
			"the session that retracted a check result, which is not the one that recorded it", "ses_retractor",
			`insert into check_result_retractions (result_id, reason, session, actor)
			select r.id, 'flaky', 'ses_retractor', '{"kind":"session","id":"ses_retractor"}'
			from check_results r where r.session = 'ses_check'`,
		},
	} {
		if _, err := database.Pool.Exec(ctx, record.write); err != nil {
			t.Fatalf("write %s: %v", record.what, err)
		}
		placed = append(placed, record.session)
		for _, reader := range []struct {
			who   string
			actor model.Actor
			sees  bool
		}{
			{"bob, a restricted member PRIV names", cookie(bob), true},
			{"alice, a full member who does not see PRIV", cookie(alice), false},
		} {
			viewer, err := Resolve(ctx, database.Pool, reader.actor)
			if err != nil {
				t.Fatalf("resolve %s: %v", reader.who, err)
			}
			var sees bool
			if err := database.Pool.QueryRow(ctx,
				`select `+SessionClause("$1", "$2"), record.session, viewerArg(t, viewer)).Scan(&sees); err != nil {
				t.Fatalf("read whether %s is answered the session of %s: %v", reader.who, record.what, err)
			}
			if sees != reader.sees {
				t.Errorf("after %s, the session rule answers %s the session %s: %t, want %t",
					record.what, reader.who, record.session, sees, reader.sees)
			}
		}
	}

	// The first boot's fill empties session_projects and places the pairs again: from the
	// records too, so a record stored before the triggers, or a pair a trigger placed before the
	// fill ran, is placed after it.
	if _, err := database.Pool.Exec(ctx, `delete from session_projects; delete from session_projects_filled`); err != nil {
		t.Fatalf("empty session_projects and its marker: %v", err)
	}
	fillSessionProjects(t, database)
	viewer, err := Resolve(ctx, database.Pool, cookie(bob))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	for _, session := range placed {
		var sees bool
		if err := database.Pool.QueryRow(ctx, `select `+SessionClause("$1", "$2"), session, viewerArg(t, viewer)).Scan(&sees); err != nil {
			t.Fatalf("read whether bob is answered %s after the fill: %v", session, err)
		}
		if !sees {
			t.Errorf("after the first boot's fill, the session rule answers bob the session %s: false, want true", session)
		}
	}
}
