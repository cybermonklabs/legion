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
// not see. A record updated in place to name another session places that one too: a controller
// replaced, a role moved, a result's session corrected. Each record is written as SQL, so each
// trigger is the one under test, whichever build writes the record.
//
// Controls: drop the triggers of migration 20261216042556, and bob is answered none of these
// sessions; make them fire on insert alone, and bob is answered none of the updated ones.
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

	// updated is each session a record names after the updates below: the sessions those records
	// name now, which is what a fill reads.
	updated := []string{"ses_delivery"}
	for _, change := range []struct {
		what    string
		session string
		update  string
	}{
		{"the controller binding replaced in place", "ses_controller_next",
			`update project_controllers set session = 'ses_controller_next', published_session = 'ses_controller_next' where project_key = 'PRIV'`},
		{"a role claim moved to another session in place", "ses_role_next",
			`update issue_role_holders set session = 'ses_role_next' where session = 'ses_role'`},
		{"an issue's session role moved in place", "ses_role_session_next",
			`update issue_role_session_holders set session = 'ses_role_session_next' where session = 'ses_role_session'`},
		{"a check result's session corrected in place", "ses_check_next",
			`update check_results set session = 'ses_check_next' where session = 'ses_check'`},
		{"a retraction's session corrected in place", "ses_retractor_next",
			`update check_result_retractions set session = 'ses_retractor_next' where session = 'ses_retractor'`},
		{"a spec check's session corrected in place", "ses_spec_check_next",
			`update spec_check_results set session = 'ses_spec_check_next' where session = 'ses_spec_check'`},
		{"a writing check's acting session corrected in place", "ses_writing_next",
			`update writing_check_events set act_session = 'ses_writing_next' where act_session = 'ses_writing'`},
		{"a delivered pull request's sessions grown in place", "ses_delivery_next",
			`update delivery_pull_requests set sessions = sessions || 'ses_delivery_next'::text where number = 1`},
	} {
		if _, err := database.Pool.Exec(ctx, change.update); err != nil {
			t.Fatalf("write %s: %v", change.what, err)
		}
		updated = append(updated, change.session)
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
				`select `+SessionClause("$1", "$2"), change.session, viewerArg(t, viewer)).Scan(&sees); err != nil {
				t.Fatalf("read whether %s is answered the session of %s: %v", reader.who, change.what, err)
			}
			if sees != reader.sees {
				t.Errorf("after %s, the session rule answers %s the session %s: %t, want %t",
					change.what, reader.who, change.session, sees, reader.sees)
			}
		}
	}

	// A deployment whose records were stored before the triggers holds no pair for them; the test
	// empties session_projects to stand for one, and the first boot's fill places the session each
	// record names now.
	if _, err := database.Pool.Exec(ctx, `delete from session_projects; delete from session_projects_filled`); err != nil {
		t.Fatalf("empty session_projects and its marker: %v", err)
	}
	fillSessionProjects(t, database)
	viewer, err := Resolve(ctx, database.Pool, cookie(bob))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	for _, session := range updated {
		var sees bool
		if err := database.Pool.QueryRow(ctx, `select `+SessionClause("$1", "$2"), session, viewerArg(t, viewer)).Scan(&sees); err != nil {
			t.Fatalf("read whether bob is answered %s after the fill: %v", session, err)
		}
		if !sees {
			t.Errorf("after the first boot's fill, the session rule answers bob the session %s: false, want true", session)
		}
	}
}
