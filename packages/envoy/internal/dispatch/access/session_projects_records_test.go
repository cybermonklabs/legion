package access

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// recordWrite is one write of a project record, as SQL, made in a transaction of its own;
// rolesProven sets legion.role_holders_proven for it, as api's putIssueRoleHolders does for a
// write whose credential proved its daemon.
type recordWrite struct {
	what        string
	session     string
	write       string
	rolesProven bool
}

// writeRecord makes write in a transaction of its own and commits it.
func writeRecord(t *testing.T, database *store.Store, write recordWrite) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", write.what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if write.rolesProven {
		if _, err := tx.Exec(ctx, `select set_config('legion.role_holders_proven', 'on', true)`); err != nil {
			t.Fatalf("mark %s proven: %v", write.what, err)
		}
	}
	if _, err := tx.Exec(ctx, write.write); err != nil {
		t.Fatalf("write %s: %v", write.what, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", write.what, err)
	}
}

// placedIn is whether session_projects places session in project.
func placedIn(t *testing.T, database *store.Store, session, project string) bool {
	t.Helper()
	var placed bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from session_projects where session_id = $1 and project_key = $2)
	`, session, project).Scan(&placed); err != nil {
		t.Fatalf("read whether %s is placed in %s: %v", session, project, err)
	}
	return placed
}

// answered is whether the session rule answers session to reader.
func answered(t *testing.T, database *store.Store, reader model.Actor, session string) bool {
	t.Helper()
	ctx := context.Background()
	viewer, err := Resolve(ctx, database.Pool, reader)
	if err != nil {
		t.Fatalf("resolve %v: %v", reader, err)
	}
	var sees bool
	if err := database.Pool.QueryRow(ctx, `select `+SessionClause("$1", "$2"), session, viewerArg(t, viewer)).Scan(&sees); err != nil {
		t.Fatalf("read whether %v is answered %s: %v", reader, session, err)
	}
	return sees
}

// TestOnlyAProjectRecordOfAProvenSessionPlacesIt: a record of PRIV that names a session a
// credential proved places that session in PRIV (migration 20261216042556), so the session rule
// answers it to a reader of PRIV that is not open - bob, the restricted member PRIV names - and
// still not to alice, a full member who does not see PRIV. Those are the controller binding the
// project's proven daemon published, a role holder a proven daemon's write named, a check result
// and a retraction whose stored actor is the session and carries the proven mark, and a spec check.
// A record updated in place to name another session places that one too. A record whose session
// nothing proved places nothing: a role holder a shared token's write named, a check result and a
// retraction whose actor carries no proven mark, a writing check whose act_session a personal
// token's `?session=` named, and a delivered pull request whose commits' trailers name a session.
// The first boot's fill places the stored records' sessions by the same rule. Each record is
// written as SQL, so each trigger is the one under test, whichever build writes the record.
//
// Controls: a place_session_project that writes nothing, and bob is answered none of the proven
// sessions; triggers that fire on insert alone, and bob is answered none of the updated ones; a
// trigger or a fill that places every session a record names, and the unproven ones are placed.
func TestOnlyAProjectRecordOfAProvenSessionPlacesIt(t *testing.T) {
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
	checkResult := func(session, actor string) string {
		return `insert into check_results (
				issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
				role, commit_sha, verdict, session, actor)
			select 'PRIV-1', 'PRIV-1', a.id, 'block-1', 1, repeat('a', 64), 'tester', repeat('b', 40), 'pass',
				'` + session + `', '` + actor + `'
			from artifacts a where a.issue_key = 'PRIV-1'`
	}
	retraction := func(session, actor, of string) string {
		return `insert into check_result_retractions (result_id, reason, session, actor)
			select r.id, 'flaky', '` + session + `', '` + actor + `'
			from check_results r where r.session = '` + of + `'`
	}

	proven := []recordWrite{
		{what: "the controller binding a project's proven daemon published", session: "ses_controller",
			write: `insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
				values ('PRIV', 'ses_controller', now(), 1, 'ses_controller')`},
		{what: "a role holder a proven daemon's write named", session: "ses_role", rolesProven: true,
			write: `insert into issue_role_holders (issue_key, role, session) values ('PRIV-1', 'implementer', 'ses_role')`},
		{what: "a session role holder a proven daemon's write named", session: "ses_role_session", rolesProven: true,
			write: `insert into issue_role_session_holders (issue_key, role, session) values ('PRIV-1', 'prover', 'ses_role_session')`},
		{what: "a check result its proven session recorded", session: "ses_check",
			write: checkResult("ses_check", `{"kind":"session","id":"ses_check","proven":true}`)},
		{what: "a retraction its proven session made, of a result another session recorded", session: "ses_retractor",
			write: retraction("ses_retractor", `{"kind":"session","id":"ses_retractor","proven":true}`, "ses_check")},
		{what: "a spec check a results token's session recorded", session: "ses_spec_check",
			write: `insert into spec_check_results (
				project_key, repository, check_id, commit_sha, procedure_digest, job, leg,
				check_run_id, run_id, attempt, verdict, attestation, session)
			values ('PRIV', 'acme/widgets', 'check-1', repeat('c', 40), 'digest', 'job', 'leg', 1, 1, 1, 'pass', '{}', 'ses_spec_check')`},
	}
	unproven := []recordWrite{
		{what: "a role holder a shared token's write named", session: "ses_role_named",
			write: `insert into issue_role_session_holders (issue_key, role, session) values ('PRIV-1', 'prover', 'ses_role_named')`},
		{what: "a check result whose actor carries no proven mark", session: "ses_check_named",
			write: checkResult("ses_check_named", `{"kind":"session","id":"ses_check_named"}`)},
		{what: "a check result whose proven actor is another session", session: "ses_check_other",
			write: checkResult("ses_check_other", `{"kind":"session","id":"ses_someone","proven":true}`)},
		{what: "a retraction whose actor carries no proven mark", session: "ses_retractor_named",
			write: retraction("ses_retractor_named", `{"kind":"session","id":"ses_retractor_named"}`, "ses_check_named")},
		{what: "a writing check whose act_session a personal token's ?session= named", session: "ses_rewrite_named",
			write: `insert into writing_check_events (route, method, actor_kind, actor_id, act_session, outcome, project)
				values ('/api/v1/asks/{id}/rewrites', 'POST', 'user', 'carol@example.com', 'ses_rewrite_named', 'rewrite_requested', 'PRIV')`},
		{what: "a delivered pull request whose commits' trailers name a session", session: "ses_trailer",
			write: `insert into delivery_pull_requests (repo, number, title, url, author, issue_key, sessions)
				values ('acme/widgets', 1, 'One', 'https://example.test/1', 'olga', 'PRIV-1', array['ses_trailer'])`},
	}
	checkPlaced := func(when string, writes []recordWrite, want bool) {
		t.Helper()
		for _, write := range writes {
			if got := placedIn(t, database, write.session, "PRIV"); got != want {
				t.Errorf("%s, %s (%s) is placed in PRIV: %t, want %t", when, write.what, write.session, got, want)
			}
			if got := answered(t, database, cookie(bob), write.session); got != want {
				t.Errorf("%s, the session rule answers bob, a restricted member of PRIV, %s (%s): %t, want %t",
					when, write.what, write.session, got, want)
			}
			if answered(t, database, cookie(alice), write.session) {
				t.Errorf("%s, the session rule answers alice, who does not see PRIV, %s (%s)", when, write.what, write.session)
			}
		}
	}
	for _, write := range append(slices.Clone(proven), unproven...) {
		writeRecord(t, database, write)
	}
	checkPlaced("after its write", proven, true)
	checkPlaced("after its write", unproven, false)

	updated := []recordWrite{
		{what: "the controller binding replaced in place", session: "ses_controller_next",
			write: `update project_controllers set session = 'ses_controller_next', published_session = 'ses_controller_next' where project_key = 'PRIV'`},
		{what: "a role holder moved in place by a proven daemon", session: "ses_role_next", rolesProven: true,
			write: `update issue_role_holders set session = 'ses_role_next' where session = 'ses_role'`},
		{what: "a session role holder moved in place by a proven daemon", session: "ses_role_session_next", rolesProven: true,
			write: `update issue_role_session_holders set session = 'ses_role_session_next' where session = 'ses_role_session'`},
		{what: "a check result's proven session corrected in place", session: "ses_check_next",
			write: `update check_results set session = 'ses_check_next', actor = '{"kind":"session","id":"ses_check_next","proven":true}'
				where session = 'ses_check'`},
		{what: "a retraction's proven session corrected in place", session: "ses_retractor_next",
			write: `update check_result_retractions set session = 'ses_retractor_next', actor = '{"kind":"session","id":"ses_retractor_next","proven":true}'
				where session = 'ses_retractor'`},
		{what: "a spec check's session corrected in place", session: "ses_spec_check_next",
			write: `update spec_check_results set session = 'ses_spec_check_next' where session = 'ses_spec_check'`},
	}
	for _, write := range updated {
		writeRecord(t, database, write)
	}
	checkPlaced("after its update in place", updated, true)

	// A deployment whose records were stored before the triggers holds no pair for them: the test
	// empties session_projects to stand for one, and the first boot's fill places the session each
	// record names now where a credential proved it. No stored row records how a role holder was
	// written, so the fill places no role holder.
	if _, err := database.Pool.Exec(ctx, `delete from session_projects; delete from session_projects_filled`); err != nil {
		t.Fatalf("empty session_projects and its marker: %v", err)
	}
	fillSessionProjects(t, database)
	var filled, notFilled []recordWrite
	for _, write := range updated {
		if write.rolesProven {
			notFilled = append(notFilled, write)
		} else {
			filled = append(filled, write)
		}
	}
	checkPlaced("after the first boot's fill", filled, true)
	checkPlaced("after the first boot's fill", append(notFilled, unproven...), false)
}
