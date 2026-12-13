package store

import (
	"context"
	"reflect"
	"testing"
)

// mergeForwardOwnVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const mergeForwardOwnVersion = 20261205150818

// mergeForwardOwnRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const mergeForwardOwnRelease = "the release that marks an ask made at the task's implementation step"

// 20261205150818 marks each ask to merge forward that the release before recorded in implementing
// as made at the task's implementation step (record.MergeForward.Own): that release asked the
// implementer alone, and in implementing it asked it at its own step, so the ask covers that step
// alone, and the move on from it asks again. An ask it recorded in another phase stays unmarked, as
// does a pull request that holds no ask. The way back first deletes each queued row this release
// writes that the release before refuses at every attempt: a merge_forward ask or withdrawal to a
// role none of Legion's six, and a phase_ended row whose dropped merge forward names such a role;
// it keeps every other queued row of those kinds, a hold to such a role among them, which that
// release delivers while the record holds an ask of its head and ends undelivered once the clear
// took it ("the record holds no merge forward"). It then clears the ask of a role none of Legion's
// six that a pull request records of its head, neither landed nor withdrawn, on a pull request
// open or closed, which the release before queues again at each ready of that role's claim and
// refuses once the pull request is open, and for which it holds a worker and asks nobody else. It
// keeps such a role's landed, withdrawn and older head's asks, which that release neither asks
// again nor refuses, the ask of a pull request that merged, which it never reopens, and the
// implementer's, whether it names its role or none. Each fixture of a kept ask of such a role
// stands apart from a cleared one by one clause of the clear alone: the landed and the withdrawn
// ask are of the head their pull request stands at, and the merged pull request's is neither
// landed nor withdrawn. It then deletes the migration's version row alone: the release before
// reads the record leniently and drops the mark at its next write of the ask, so the roll forward
// marks again each ask in implementing that release wrote in between.
func TestAnAskTheReleaseBeforeMadeInImplementingIsMarkedAsMadeAtTheImplementationStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, mergeForwardOwnVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'asked in implementing', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-209', 'LEGION-209', 'LEGION', 'asked in testing', 'testing', 1, 'testing', 'B', 1),
		('LEGION-210', 'LEGION-210', 'LEGION', 'asked nothing', 'testing', 1, 'testing', 'C', 1)`)
	// The pull requests as the release before wrote them: its ask names no mark at all.
	exec(`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts,
		blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head,
		required_workflows, required_workflows_head, mergeability, merge_state, base, base_moved, conflicting_head, merge_forward)
		values ('LEGION-208', 'acme/widgets', 208, 'legion/LEGION-208', 'h1', now(), '[]', '[]', 0, 0, '[]', 1, 'h1-1', '', false, 0,
		'open', 'h1', '[]', '', 'CONFLICTING', 'dirty', 'main', '', 'h1',
		'{"head": "h1", "base": "main", "phase": "implementing", "why": "required-check-not-green", "askedAt": "2026-11-22T00:00:00Z"}'),
		('LEGION-209', 'acme/widgets', 209, 'legion/LEGION-209', 'h1', now(), '[]', '[]', 0, 0, '[]', 1, 'h1-1', '', false, 0,
		'open', 'h1', '[]', '', 'CONFLICTING', 'dirty', 'main', '', 'h1',
		'{"head": "h1", "base": "main", "phase": "testing", "why": "required-check-not-green", "askedAt": "2026-11-22T00:00:00Z"}'),
		('LEGION-210', 'acme/widgets', 210, 'legion/LEGION-210', 'h1', now(), '[]', '[]', 0, 0, '[]', 1, 'h1-1', '', false, 0,
		'open', 'h1', '[]', '', 'MERGEABLE', 'clean', 'main', '', '', null)`)

	const marks = `select issue || ' ' || coalesce(merge_forward->>'own', 'unmarked') from pull_requests order by issue`
	want := []string{"LEGION-208 true", "LEGION-209 unmarked", "LEGION-210 unmarked"}
	if got := rowsAsText(t, store, marks); !reflect.DeepEqual(got, []string{"LEGION-208 unmarked", "LEGION-209 unmarked", "LEGION-210 unmarked"}) {
		t.Fatalf("the marks before the migration = %v, want none: the fixture is not what the release before wrote", got)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the mark of an ask made at the implementation step: %v", err)
	}
	if got := rowsAsText(t, store, marks); !reflect.DeepEqual(got, want) {
		t.Fatalf("the marks after the migration = %v, want %v: the ask in implementing alone is made at its agent's own step", got, want)
	}

	// The asks this release records of the agent of a task's implementation step: coder's, made at
	// its own step under a role the plan defines, and the implementer's, made in testing, which names
	// its role.
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-211', 'LEGION-211', 'LEGION', 'coder asked at its step', 'step', 1, 'in_progress', 'D', 1),
		('LEGION-212', 'LEGION-212', 'LEGION', 'the implementer asked in testing', 'testing', 1, 'testing', 'E', 1)`)
	exec(`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts,
		blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head,
		required_workflows, required_workflows_head, mergeability, merge_state, base, base_moved, conflicting_head, merge_forward)
		values ('LEGION-211', 'acme/widgets', 211, 'legion/LEGION-211', 'h1', now(), '[]', '[]', 0, 0, '[]', 1, 'h1-1', '', false, 0,
		'open', 'h1', '[]', '', 'CONFLICTING', 'dirty', 'main', '', 'h1',
		'{"head": "h1", "base": "main", "role": "coder", "phase": "step", "own": true, "why": "required-check-not-green", "askedAt": "2026-12-05T00:00:00Z"}'),
		('LEGION-212', 'acme/widgets', 212, 'legion/LEGION-212', 'h1', now(), '[]', '[]', 0, 0, '[]', 1, 'h1-1', '', false, 0,
		'open', 'h1', '[]', '', 'CONFLICTING', 'dirty', 'main', '', 'h1',
		'{"head": "h1", "base": "main", "role": "implementer", "phase": "testing", "why": "required-check-not-green", "askedAt": "2026-12-05T00:00:00Z"}')`)
	// The asks of a role of a plan the release before neither asks again nor refuses: one that
	// landed, one withdrawn, each of the head its pull request stands at, and one of a head the pull
	// request no longer stands at.
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-213', 'LEGION-213', 'LEGION', 'coder asked, then landed', 'step', 1, 'in_progress', 'F', 1),
		('LEGION-214', 'LEGION-214', 'LEGION', 'coder asked, then withdrawn', 'testing', 1, 'testing', 'G', 1),
		('LEGION-215', 'LEGION-215', 'LEGION', 'coder asked of an older head', 'step', 1, 'in_progress', 'H', 1)`)
	exec(`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts,
		blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head,
		required_workflows, required_workflows_head, mergeability, merge_state, base, base_moved, conflicting_head, merge_forward)
		values ('LEGION-213', 'acme/widgets', 213, 'legion/LEGION-213', 'h2', now(), '[]', '[]', 0, 0, '[]', 1, 'h2-1', '', false, 0,
		'open', 'h2', '[]', '', 'MERGEABLE', 'clean', 'main', '', '',
		'{"head": "h2", "base": "main", "role": "coder", "phase": "step", "why": "required-check-not-green", "askedAt": "2026-12-05T00:00:00Z", "landed": "h3"}'),
		('LEGION-214', 'acme/widgets', 214, 'legion/LEGION-214', 'h1', now(), '[]', '[]', 0, 0, '[]', 1, 'h1-1', '', false, 0,
		'open', 'h1', '[]', '', 'CONFLICTING', 'dirty', 'main', '', 'h1',
		'{"head": "h1", "base": "main", "role": "coder", "phase": "testing", "why": "required-check-not-green", "askedAt": "2026-12-05T00:00:00Z", "withdrawn": true}'),
		('LEGION-215', 'acme/widgets', 215, 'legion/LEGION-215', 'h1', now(), '[]', '[]', 0, 0, '[]', 1, 'h1-1', '', false, 0,
		'open', 'h1', '[]', '', 'CONFLICTING', 'dirty', 'main', '', 'h1',
		'{"head": "h0", "base": "main", "role": "coder", "phase": "step", "why": "required-check-not-green", "askedAt": "2026-12-05T00:00:00Z"}')`)
	// The asks of the head of a pull request, neither landed nor withdrawn, of one that closed, which
	// the release before reads as owed again once it reopens, and of one that merged, which it never
	// reopens.
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-216', 'LEGION-216', 'LEGION', 'coder asked, then the pull request closed', 'step', 1, 'in_progress', 'I', 1),
		('LEGION-217', 'LEGION-217', 'LEGION', 'coder asked, then the pull request merged', 'step', 1, 'in_progress', 'J', 1)`)
	exec(`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts,
		blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head,
		required_workflows, required_workflows_head, mergeability, merge_state, base, base_moved, conflicting_head, merge_forward)
		values ('LEGION-216', 'acme/widgets', 216, 'legion/LEGION-216', 'h1', now(), '[]', '[]', 0, 0, '[]', 1, 'h1-1', '', false, 0,
		'closed', 'h1', '[]', '', 'CONFLICTING', 'dirty', 'main', '', 'h1',
		'{"head": "h1", "base": "main", "role": "coder", "phase": "step", "why": "required-check-not-green", "askedAt": "2026-12-05T00:00:00Z"}'),
		('LEGION-217', 'acme/widgets', 217, 'legion/LEGION-217', 'h1', now(), '[]', '[]', 0, 0, '[]', 1, 'h1-1', '', false, 0,
		'merged', 'h1', '[]', '', 'CONFLICTING', 'dirty', 'main', '', 'h1',
		'{"head": "h1", "base": "main", "role": "coder", "phase": "step", "why": "required-check-not-green", "askedAt": "2026-12-05T00:00:00Z"}')`)
	const asked = `select issue || ' ' || case when merge_forward is null then 'holds no ask' else coalesce(merge_forward->>'role', 'asks no role') end
		from pull_requests order by issue`
	if got, want := rowsAsText(t, store, asked), []string{"LEGION-208 asks no role", "LEGION-209 asks no role", "LEGION-210 holds no ask",
		"LEGION-211 coder", "LEGION-212 implementer", "LEGION-213 coder", "LEGION-214 coder", "LEGION-215 coder", "LEGION-216 coder",
		"LEGION-217 coder"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the asks the pull requests record before the way back = %v, want %v", got, want)
	}

	// The rows this release queues for a merge forward and a phase's end, each named by its kind,
	// its step and its role, or the role of the merge forward a phase's end drops.
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at) values
		('merge_forward', 'LEGION-208', '{"role": "coder", "step": "ask", "head": "h1", "base": "main", "phase": "step", "pullRequest": 208}', 0, now(), '', now()),
		('merge_forward', 'LEGION-208', '{"role": "coder", "step": "withdrawn", "head": "h1", "base": "main", "phase": "merging", "pullRequest": 208}', 0, now(), '', now()),
		('merge_forward', 'LEGION-208', '{"role": "implementer", "step": "ask", "head": "h1", "base": "main", "phase": "implementing", "pullRequest": 208}', 0, now(), '', now()),
		('merge_forward', 'LEGION-208', '{"role": "implementer", "step": "withdrawn", "head": "h1", "base": "main", "phase": "merging", "pullRequest": 208}', 0, now(), '', now()),
		('merge_forward', 'LEGION-208', '{"role": "coder", "step": "hold", "head": "h1", "base": "main", "phase": "step", "pullRequest": 208}', 0, now(), '', now()),
		('phase_ended', 'LEGION-208', '{"role": "tester", "from": "testing", "to": "awaiting_children", "reason": "LEGION-211 is open.", "mergeForward": {"head": "h1", "base": "main", "role": "coder"}}', 0, now(), '', now()),
		('phase_ended', 'LEGION-208', '{"role": "tester", "from": "testing", "to": "awaiting_children", "reason": "LEGION-211 is open.", "mergeForward": {"head": "h1", "base": "main", "role": "merger"}}', 0, now(), '', now()),
		('phase_ended', 'LEGION-208', '{"role": "tester", "from": "testing", "to": "awaiting_children", "reason": "LEGION-211 is open."}', 0, now(), '', now())`)
	const queued = `select kind || ' ' || coalesce(payload->>'step' || ' ' || (payload->>'role'), 'drops ' || (payload->'mergeForward'->>'role'), 'drops none')
		from outbox where kind in ('merge_forward', 'phase_ended') order by id`
	if got := rowsAsText(t, store, queued); len(got) != 8 {
		t.Fatalf("the queued rows of a merge forward and a phase's end before the way back = %v, want the eight just queued", got)
	}
	exec(wayBackOf(t, mergeForwardOwnVersion, mergeForwardOwnRelease))
	kept := []string{"merge_forward ask implementer", "merge_forward withdrawn implementer", "merge_forward hold coder", "phase_ended drops merger", "phase_ended drops none"}
	if got := rowsAsText(t, store, queued); !reflect.DeepEqual(got, kept) {
		t.Fatalf("the queued rows of a merge forward and a phase's end after the way back = %v, want %v: the release before refuses an ask or a withdrawal to a role none of Legion's six, and a phase's end that drops one, and takes every other", got, kept)
	}
	if got, want := rowsAsText(t, store, asked), []string{"LEGION-208 asks no role", "LEGION-209 asks no role", "LEGION-210 holds no ask",
		"LEGION-211 holds no ask", "LEGION-212 implementer", "LEGION-213 coder", "LEGION-214 coder", "LEGION-215 coder",
		"LEGION-216 holds no ask", "LEGION-217 coder"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the asks the pull requests record after the way back = %v, want %v: the release before refuses to send again an open ask of a role none of Legion's six, of a pull request open or reopened, sends the implementer's, neither sends again nor refuses a landed, withdrawn or older head's ask, and never reopens a merged pull request", got, want)
	}
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = 20261205150818`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the version rows of the migration after the way back = %v, want none", got)
	}
	// The release before's next write of the ask, which names no mark.
	exec(`update pull_requests set merge_forward = merge_forward - 'own' where merge_forward is not null`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if got, want := rowsAsText(t, store, marks), append(want, "LEGION-211 unmarked", "LEGION-212 unmarked", "LEGION-213 unmarked", "LEGION-214 unmarked", "LEGION-215 unmarked",
		"LEGION-216 unmarked", "LEGION-217 unmarked"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the marks after the roll forward = %v, want %v", got, want)
	}
}
